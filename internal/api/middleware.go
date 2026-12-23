package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/cli-kit/httpkit"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
)

type (
	operationAccessContextKey struct{}
	AuthMode                  int
	TokenScope                string
)

const (
	AuthModeUnset AuthMode = iota
	AuthModeTemp
	AuthModeTokenStore
	AuthModeNone
	AuthModeTokenFile = AuthModeTokenStore

	ScopeRead  TokenScope = "read"
	ScopeWrite TokenScope = "write"
	ScopeAdmin TokenScope = "admin"

	maxMCPInspectBytes int64 = 4 << 20
)

type ScopeTarget struct {
	Groups  []string `json:"groups,omitempty"`
	Actions []string `json:"actions,omitempty"`
}

type TokenRecord struct {
	ID          string                     `json:"id"`
	SecretHash  string                     `json:"secret_hash"`
	Salt        string                     `json:"salt"`
	Scope       map[TokenScope]ScopeTarget `json:"scope"`
	Label       string                     `json:"label,omitempty"`
	CreatedAt   string                     `json:"created_at"`
	ExpiresAt   string                     `json:"expires_at,omitempty"`
	LastUsedAt  string                     `json:"last_used_at,omitempty"`
	RotatedFrom string                     `json:"rotated_from,omitempty"`
	CreatedBy   string                     `json:"created_by"`
}

type TokenStore interface {
	Verify(secret string) (*TokenRecord, error)
	Create(record *TokenRecord) error
	Get(id string) (*TokenRecord, error)
	List() ([]*TokenRecord, error)
	Delete(id string) error
	Update(record *TokenRecord) error
}

type MemoryTokenStore struct {
	sync.RWMutex
	records map[string]*TokenRecord
}

func NewMemoryTokenStore() *MemoryTokenStore {
	return &MemoryTokenStore{records: map[string]*TokenRecord{}}
}
func (m *MemoryTokenStore) Create(r *TokenRecord) error {
	m.Lock()
	defer m.Unlock()
	m.records[r.ID] = r
	return nil
}
func (m *MemoryTokenStore) Update(r *TokenRecord) error { return m.Create(r) }
func (m *MemoryTokenStore) Delete(id string) error {
	m.Lock()
	defer m.Unlock()
	delete(m.records, id)
	return nil
}
func (m *MemoryTokenStore) Verify(secret string) (*TokenRecord, error) {
	m.RLock()
	defer m.RUnlock()
	return verifyTokenMap(m.records, secret)
}
func (m *MemoryTokenStore) List() ([]*TokenRecord, error) {
	m.RLock()
	defer m.RUnlock()
	return listTokenMap(m.records), nil
}
func (m *MemoryTokenStore) Get(id string) (*TokenRecord, error) {
	m.RLock()
	defer m.RUnlock()
	if rec, ok := m.records[id]; ok {
		return rec, nil
	}
	return nil, fmt.Errorf("token not found: %s", id)
}

type FileTokenStore struct {
	mu   sync.Mutex
	path string
}

func NewFileTokenStore(path string) (*FileTokenStore, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create token dir: %w", err)
	}
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: token file %s has overly broad permissions; recommended mode is 0600\n", path)
	}
	return &FileTokenStore{path: path}, nil
}

func (f *FileTokenStore) load() (map[string]*TokenRecord, error) {
	data, err := os.ReadFile(f.path)
	if os.IsNotExist(err) {
		return map[string]*TokenRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	var records map[string]*TokenRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("parse token file: %w", err)
	}
	return records, nil
}

func (f *FileTokenStore) save(records map[string]*TokenRecord) error {
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".tokens-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err = tmp.Chmod(0o600); err == nil {
		if _, err = tmp.Write(data); err == nil {
			err = tmp.Sync()
		}
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmpPath, f.path)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
	}
	return err
}

func (f *FileTokenStore) withMap(write bool, fn func(map[string]*TokenRecord) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return err
	}
	if err := fn(m); err != nil {
		return err
	}
	if write {
		return f.save(m)
	}
	return nil
}

func (f *FileTokenStore) Create(r *TokenRecord) error {
	return f.withMap(true, func(m map[string]*TokenRecord) error { m[r.ID] = r; return nil })
}
func (f *FileTokenStore) Update(r *TokenRecord) error { return f.Create(r) }
func (f *FileTokenStore) Delete(id string) error {
	return f.withMap(true, func(m map[string]*TokenRecord) error { delete(m, id); return nil })
}
func (f *FileTokenStore) Verify(secret string) (*TokenRecord, error) {
	var rec *TokenRecord
	return rec, f.withMap(false, func(m map[string]*TokenRecord) error {
		var err error
		if rec, err = verifyTokenMap(m, secret); err != nil {
			return err
		}
		rec.LastUsedAt = time.Now().UTC().Format(time.RFC3339)
		m[rec.ID] = rec
		_ = f.save(m)
		return nil
	})
}
func (f *FileTokenStore) Get(id string) (*TokenRecord, error) {
	var rec *TokenRecord
	return rec, f.withMap(false, func(m map[string]*TokenRecord) error {
		if r, ok := m[id]; ok {
			rec = r
			return nil
		}
		return fmt.Errorf("token not found: %s", id)
	})
}
func (f *FileTokenStore) List() ([]*TokenRecord, error) {
	var out []*TokenRecord
	return out, f.withMap(false, func(m map[string]*TokenRecord) error { out = listTokenMap(m); return nil })
}
func verifyTokenMap(m map[string]*TokenRecord, secret string) (*TokenRecord, error) {
	for _, rec := range m {
		if VerifySecret(rec, secret) {
			if IsExpired(rec) {
				return nil, fmt.Errorf("token expired")
			}
			return rec, nil
		}
	}
	return nil, fmt.Errorf("invalid token")
}
func listTokenMap(m map[string]*TokenRecord) []*TokenRecord {
	out := make([]*TokenRecord, 0, len(m))
	for _, rec := range m {
		out = append(out, rec)
	}
	return out
}
func randHex(n int) string   { b := make([]byte, n); _, _ = rand.Read(b); return hex.EncodeToString(b) }
func GenerateSecret() string { return randHex(16) }
func hashSecret(salt, secret string) string {
	h := sha256.Sum256([]byte(salt + secret))
	return hex.EncodeToString(h[:])
}
func VerifySecret(r *TokenRecord, secret string) bool {
	return hashSecret(r.Salt, secret) == r.SecretHash
}
func GenerateTokenRecord(label string, scope map[TokenScope]ScopeTarget, expiresAt, createdBy string) (*TokenRecord, string) {
	secret, salt := GenerateSecret(), randHex(8)
	return &TokenRecord{ID: "pt_" + randHex(8), SecretHash: hashSecret(salt, secret), Salt: salt, Scope: scope, Label: label, CreatedAt: time.Now().UTC().Format(time.RFC3339), ExpiresAt: expiresAt, CreatedBy: createdBy}, secret
}
func IsExpired(r *TokenRecord) bool {
	if r.ExpiresAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, r.ExpiresAt)
	return err == nil && time.Now().UTC().After(t)
}
func HasScopeForAction(r *TokenRecord, req TokenScope, group, action string) bool {
	target, ok := r.Scope[req]
	return ok && (len(target.Groups) == 0 || slices.Contains(target.Groups, group)) && (len(target.Actions) == 0 || action == "" || slices.Contains(target.Actions, action))
}

type RouteInfo struct {
	Group, Method, Action string
	Readonly              bool
}

var (
	routeGroupMap = map[string]RouteInfo{
		"/": {"capabilities", "GET", "", true}, "/healthz": {"capabilities", "GET", "health", true}, "/v1/health": {"capabilities", "GET", "health", true},
		"/v1/capabilities": {"capabilities", "GET", "", true}, "/v1/manifest": {"capabilities", "GET", "transport.manifest", true},
		"/v1/readiness": {"capabilities", "GET", "connection.readiness", true}, "/v1/operations/": {"operations", "GET", "operation.show", true}, "/v1/workbench/status": {"capabilities", "GET", "workbench.status", true},
		"/v1/sync/status": {"sync", "GET", "sync.status", true}, "/v1/sync:diff": {"sync", "POST", "sync.diff", true}, "/v1/sync:push": {"sync", "POST", "sync.push", false},
		"/v1/sync:pull": {"sync", "POST", "sync.pull", false}, "/v1/sync/conflicts": {"sync", "GET", "sync.conflicts.list", true}, "/v1/sync/conflicts:diff": {"sync", "GET", "sync.conflicts.diff", true}, "/v1/sync/conflicts:resolve": {"sync", "POST", "sync.conflicts.resolve", false},
		"/v1/folders": {"folders", "GET", "", true}, "/v1/folders/": {"folders", "GET", "", false}, "/v1/folders:repair-plan": {"folders", "POST", "folder.repair", true},
		"/v1/inbox": {"inbox", "GET", "", true}, "/v1/inbox:capture": {"inbox", "POST", "inbox.capture", false}, "/v1/inbox/": {"inbox", "GET", "", false},
		"/v1/drafts": {"drafts", "GET", "", true}, "/v1/drafts/": {"drafts", "GET", "", false},
		"/v1/notes/": {"notes", "GET", "", true}, "/v1/database/views/": {"database", "GET", "database.view.render", true},
		"/v1/graph/summary": {"graph", "GET", "graph.summary", true}, "/v1/projects/": {"projects", "GET", "", true},
	}
	mcpWriteNoteActions = map[string]struct{}{
		"create": {}, "inbox": {},
	}
	defaultCachePolicies = map[string]CachePolicy{
		"/v1/capabilities": {300, "public"},
		"/v1/folders":      {60, "private"}, "/v1/folders/": {60, "private"}, "/v1/notes/": {30, "private"}, "/v1/inbox": {10, "private"},
		"/v1/inbox/": {10, "private"}, "/v1/drafts": {10, "private"}, "/v1/drafts/": {10, "private"}, "/v1/projects/": {30, "private"},
	}
)

type auditStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *auditStatusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}
func (r *auditStatusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	return r.ResponseWriter.Write(b)
}

func peekBody(r *http.Request, maxBytes int64) ([]byte, bool) {
	if r.Method != "POST" || r.Body == nil {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	r.Body = io.NopCloser(bytes.NewReader(body))
	return body, err == nil && int64(len(body)) <= maxBytes
}

func (s *Server) lookupRequestRouteInfo(r *http.Request) (RouteInfo, bool) {
	switch r.URL.Path {
	case "/v1/rpc":
		if body, ok := peekBody(r, maxRPCBodyBytes); ok {
			var req HTTPRPCRequest
			if json.Unmarshal(body, &req) == nil {
				if rt, ok := app.FindRemoteRPCMethod(req.Method); ok {
					return RouteInfo{rpcRouteGroup(rt), "POST", rt.Command, rt.Readonly}, true
				}
			}
		}
		return RouteInfo{"rpc", "POST", "", true}, true
	case "/mcp":
		info := RouteInfo{"mcp", r.Method, "mcp", true}
		if body, ok := peekBody(r, maxMCPInspectBytes); ok {
			if action, writeReq := inspectMCPWriteToolCall(body); writeReq {
				info.Readonly, info.Action = false, action
			}
		}
		return info, true
	}
	return lookupRouteInfo(r.URL.Path, r.Method)
}

func inspectMCPWriteToolCall(body []byte) (string, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "", false
	}
	check := func(raw []byte) (string, bool) {
		var msg struct {
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &msg) != nil || msg.Method != "tools/call" || msg.Params.Name == "" {
			return "", false
		}
		c := strings.ReplaceAll(strings.TrimSpace(msg.Params.Name), ".", "_")
		if c == "pinax_note" {
			act, _ := msg.Params.Arguments["action"].(string)
			if _, ok := mcpWriteNoteActions[strings.ToLower(strings.TrimSpace(act))]; ok {
				return c + "." + strings.ToLower(strings.TrimSpace(act)), true
			}
		}
		return c, false
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(trimmed, &batch) == nil {
			for _, item := range batch {
				if action, ok := check(item); ok {
					return action, true
				}
			}
		}
		return "", false
	}
	return check(trimmed)
}

func lookupRouteInfo(path, method string) (RouteInfo, bool) {
	if info, ok := routeGroupMap[path]; ok {
		if path == "/v1/drafts" && method == "POST" {
			info.Readonly, info.Action = false, "draft.create"
		}
		return info, true
	}
	isRead := method == "GET" || method == "HEAD" || method == "OPTIONS"
	for _, p := range []struct{ prefix, ns string }{{"/v1/inbox/", "inbox"}, {"/v1/drafts/", "draft"}} {
		if strings.HasPrefix(path, p.prefix) {
			info := routeGroupMap[p.prefix]
			info.Readonly = isRead
			if _, action, ok := strings.Cut(strings.TrimPrefix(path, p.prefix), ":"); ok {
				info.Action = p.ns + "." + action
			}
			return info, true
		}
	}
	if strings.HasPrefix(path, "/v1/operations/") {
		info := routeGroupMap["/v1/operations/"]
		if strings.HasSuffix(path, ":reconcile") {
			info.Action = "operation.reconcile"
		}
		return info, true
	}
	for _, prefix := range []string{"/v1/sync/conflicts:resolve", "/v1/sync/conflicts:diff", "/v1/sync/conflicts", "/v1/sync:push", "/v1/sync:pull", "/v1/sync:", "/v1/project-items/", "/v1/tasks/", "/v1/database/views/", "/v1/workbench/activity/", "/v1/monitor/runs/", "/v1/projects/", "/v1/folders/", "/v1/notes/"} {
		if strings.HasPrefix(path, prefix) {
			if prefix == "/v1/sync:" {
				return routeGroupMap["/v1/sync:diff"], true
			}
			return routeGroupMap[prefix], true
		}
	}
	return RouteInfo{}, false
}

func lookupRouteGroup(path string) string { info, _ := lookupRouteInfo(path, "GET"); return info.Group }
func requiredScopeForRoute(method string, route RouteInfo) TokenScope {
	if route.Readonly || method == "GET" || method == "HEAD" || method == "OPTIONS" {
		return ScopeRead
	}
	return ScopeWrite
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.tokenFileErr != nil {
			writeAuthError(w, "token_store_unavailable", "The configured token store could not be loaded; refusing requests instead of downgrading authentication", 503)
			return
		}
		if r.URL.Path == "/v1/health" || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/reader/") {
			if s.readerAuth(w, r) {
				next.ServeHTTP(w, r)
			}
			return
		}
		info, known := s.lookupRequestRouteInfo(r)
		group := info.Group
		if known && !s.isGroupExposed(group) {
			s.handleRouteNotFound(w, r)
			return
		}
		// Fail-closed auth on remote HTTP /mcp: non-loopback requests always require a valid Bearer token.
		if r.URL.Path == "/mcp" && (!isLoopback(r) || !isLocalHostHeader(r.Host)) {
			if s.authMode == AuthModeUnset || s.authMode == AuthModeNone || s.tokenStore == nil {
				writeAuthError(w, "token_required", "Remote /mcp requires bearer authentication", 401)
				return
			}
		}
		if s.authMode == AuthModeUnset {
			next.ServeHTTP(w, s.withOperationAccess(r, "auth-unset"))
			return
		}
		serveAudited := func(tokenID, scope, principal string) {
			rec := &auditStatusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, s.withOperationAccess(r, principal))
			if rec.status == 0 {
				rec.status = 200
			}
			s.writeAudit(tokenID, r.Method, r.URL.Path, scope, group, rec.status)
		}
		deny := func(tokenID, scope, code, msg string, status int) {
			s.writeAudit(tokenID, r.Method, r.URL.Path, scope, group, status)
			writeAuthError(w, code, msg, status)
		}
		if s.authMode == AuthModeNone {
			if !isLoopback(r) || !isLocalHostHeader(r.Host) {
				deny("no-auth", "", "loopback_required", "No-auth mode only allows local access", 403)
				return
			}
			serveAudited("no-auth", "", "no-auth-loopback")
			return
		}
		secret := extractBearerToken(r)
		if secret == "" {
			deny("", "", "token_required", "Authorization Bearer token is required", 401)
			return
		}
		record, err := s.tokenStore.Verify(secret)
		if err != nil {
			code := "invalid_token"
			if strings.Contains(err.Error(), "expired") {
				code = "token_expired"
			}
			deny("", "", code, "Authentication failed: "+err.Error(), 401)
			return
		}
		reqScope := requiredScopeForRoute(r.Method, info)
		if !HasScopeForAction(record, reqScope, group, info.Action) {
			deny(record.ID, string(reqScope), "insufficient_scope", "token scope is insufficient: requires "+string(reqScope)+" for "+group, 403)
			return
		}
		serveAudited(record.ID, string(reqScope), record.ID)
	})
}

func (s *Server) withOperationAccess(r *http.Request, principalID string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), operationAccessContextKey{}, app.OperationAccess{PrincipalDigest: operation.IdentityDigest("api-principal", principalID), ScopeDigest: operation.IdentityDigest("pinax-vault", filepath.Clean(s.vault))}))
}
func operationAccessFromRequest(r *http.Request) app.OperationAccess {
	if r == nil {
		return app.OperationAccess{}
	}
	a, _ := r.Context().Value(operationAccessContextKey{}).(app.OperationAccess)
	return a
}
func extractBearerToken(r *http.Request) string {
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer ") {
		return strings.TrimPrefix(a, "Bearer ")
	}
	return ""
}
func isLoopback(r *http.Request) bool {
	if r.RemoteAddr == "" {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return host == "127.0.0.1" || host == "::1" || host == "[::1]"
}
func isLocalHostHeader(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return slices.Contains([]string{"", "localhost", "127.0.0.1", "::1", "[::1]"}, strings.ToLower(strings.TrimSpace(host)))
}
func writeAuthError(w http.ResponseWriter, code, message string, status int) {
	httpkit.WriteJSON(w, status, domain.NewErrorProjection("api.auth", &domain.CommandError{Code: code, Message: message}))
}

type AuditEntry struct {
	Timestamp string `json:"ts"`
	TokenID   string `json:"token_id"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Scope     string `json:"scope,omitempty"`
	Group     string `json:"group,omitempty"`
	Status    int    `json:"status"`
}

type AuditLogger struct {
	mu   sync.Mutex
	file *os.File
	enc  *json.Encoder
}

func NewAuditLogger(path string) (*AuditLogger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &AuditLogger{file: f, enc: json.NewEncoder(f)}, nil
}

func (l *AuditLogger) Log(entry AuditEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if err := l.enc.Encode(entry); err != nil {
		return err
	}
	return l.file.Sync()
}
func (l *AuditLogger) Close() error { return l.file.Close() }

type CachePolicy struct {
	MaxAge int
	Scope  string
}

func (s *Server) cacheMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || strings.HasPrefix(r.URL.Path, "/v1/reader/") || r.URL.Path == "/mcp" {
			next.ServeHTTP(w, r)
			return
		}
		cw := &captureWriter{ResponseWriter: w}
		next.ServeHTTP(cw, r)
		if cw.etag != "" {
			if r.Header.Get("If-None-Match") == cw.etag {
				w.Header().Set("ETag", cw.etag)
				w.WriteHeader(304)
				return
			}
			if p := lookupCachePolicy(r.URL.Path); p != nil {
				w.Header().Set("Cache-Control", p.Scope+", max-age="+strconv.Itoa(p.MaxAge))
				w.Header().Set("ETag", cw.etag)
			}
		}
		if cw.statusCode != 0 {
			w.WriteHeader(cw.statusCode)
		}
		if len(cw.body) > 0 {
			_, _ = w.Write(cw.body)
		}
	})
}

type captureWriter struct {
	http.ResponseWriter
	statusCode int
	body       []byte
	etag       string
}

func (w *captureWriter) WriteHeader(code int) { w.statusCode = code }
func (w *captureWriter) Write(b []byte) (int, error) {
	if w.statusCode == 0 {
		w.statusCode = 200
	}
	if strings.Contains(w.Header().Get("Content-Type"), "application/json") {
		w.body = append(w.body, b...)
		h := sha256.Sum256(w.body)
		w.etag = `"` + hex.EncodeToString(h[:]) + `"`
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func lookupCachePolicy(path string) *CachePolicy {
	if p, ok := defaultCachePolicies[path]; ok {
		return &p
	}
	for pat, p := range defaultCachePolicies {
		if strings.HasSuffix(pat, "/") && strings.HasPrefix(path, pat) {
			return &p
		}
	}
	return nil
}
