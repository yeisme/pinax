package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
)

type operationAccessContextKey struct{}

// AuthMode defines the authentication mode for the API server.
type AuthMode int

const (
	AuthModeUnset      AuthMode = iota // zero value: no auth (tests)
	AuthModeTemp                       // default: temp token in memory
	AuthModeTokenStore                 // --token-store: hashed long-lived token registry
	AuthModeNone                       // --no-auth: no auth, loopback only
)

// AuthModeTokenFile is the deprecated compatibility name for
// AuthModeTokenStore. The value and behavior are intentionally identical.
const AuthModeTokenFile = AuthModeTokenStore

// RouteInfo describes a route's group and method for scope checking.
type RouteInfo struct {
	Group    string
	Method   string
	Action   string
	Readonly bool
}

// routeGroupMap maps URL path patterns to route groups.
var routeGroupMap = map[string]RouteInfo{
	"/":                          {Group: "capabilities", Method: "GET", Readonly: true},
	"/workbench":                 {Group: "capabilities", Method: "GET", Action: "workbench.ui", Readonly: true},
	"/v1/capabilities":           {Group: "capabilities", Method: "GET", Readonly: true},
	"/v1/manifest":               {Group: "capabilities", Method: "GET", Action: "transport.manifest", Readonly: true},
	"/v1/readiness":              {Group: "capabilities", Method: "GET", Action: "connection.readiness", Readonly: true},
	"/v1/operations/":            {Group: "operations", Method: "GET", Action: "operation.show", Readonly: true},
	"/v1/workbench/status":       {Group: "capabilities", Method: "GET", Action: "workbench.status", Readonly: true},
	"/v1/workbench/activity":     {Group: "capabilities", Method: "GET", Action: "activity.list", Readonly: true},
	"/v1/workbench/activity/":    {Group: "capabilities", Method: "GET", Action: "activity.show", Readonly: true},
	"/v1/sync/status":            {Group: "sync", Method: "GET", Action: "sync.status", Readonly: true},
	"/v1/sync:diff":              {Group: "sync", Method: "POST", Action: "sync.diff", Readonly: true},
	"/v1/sync:push":              {Group: "sync", Method: "POST", Action: "sync.push", Readonly: false},
	"/v1/sync:pull":              {Group: "sync", Method: "POST", Action: "sync.pull", Readonly: false},
	"/v1/sync/conflicts":         {Group: "sync", Method: "GET", Action: "sync.conflicts.list", Readonly: true},
	"/v1/sync/conflicts:diff":    {Group: "sync", Method: "GET", Action: "sync.conflicts.diff", Readonly: true},
	"/v1/sync/conflicts:resolve": {Group: "sync", Method: "POST", Action: "sync.conflicts.resolve", Readonly: false},
	"/v1/monitor/runs":           {Group: "capabilities", Method: "GET", Action: "monitor.runs", Readonly: true},
	"/v1/monitor/runs/":          {Group: "capabilities", Method: "GET", Action: "monitor.show", Readonly: true},
	"/v1/monitor/summary":        {Group: "capabilities", Method: "GET", Action: "monitor.summary", Readonly: true},
	"/v1/folders":                {Group: "folders", Method: "GET", Readonly: true},
	"/v1/folders/":               {Group: "folders", Method: "GET", Readonly: false},
	"/v1/folders:repair-plan":    {Group: "folders", Method: "POST", Action: "folder.repair", Readonly: true},
	"/v1/inbox":                  {Group: "inbox", Method: "GET", Readonly: true},
	"/v1/inbox:capture":          {Group: "inbox", Method: "POST", Action: "inbox.capture", Readonly: false},
	"/v1/inbox:judgment":         {Group: "inbox", Method: "POST", Action: "inbox.judgment", Readonly: false},
	"/v1/inbox/":                 {Group: "inbox", Method: "GET", Readonly: false},
	"/v1/drafts":                 {Group: "drafts", Method: "GET", Readonly: true},
	"/v1/drafts/":                {Group: "drafts", Method: "GET", Readonly: false},
	"/v1/notes/":                 {Group: "notes", Method: "GET", Readonly: true},
	"/v1/project-items/":         {Group: "projects", Method: "POST", Readonly: true},
	"/v1/tasks/":                 {Group: "tasks", Method: "POST", Action: "task.adopt", Readonly: true},
	"/v1/database/views/":        {Group: "database", Method: "GET", Action: "database.view.render", Readonly: true},
	"/v1/graph/summary":          {Group: "graph", Method: "GET", Action: "graph.summary", Readonly: true},
	"/v1/memory":                 {Group: "memory", Method: "GET", Action: "memory.list", Readonly: true},
	"/v1/memory:capture":         {Group: "memory", Method: "POST", Action: "memory.capture", Readonly: false},
	"/v1/memory:recall":          {Group: "memory", Method: "GET", Action: "memory.recall", Readonly: true},
	"/v1/memory:context":         {Group: "memory", Method: "GET", Action: "memory.context", Readonly: true},
	"/v1/memory:stats":           {Group: "memory", Method: "GET", Action: "memory.stats", Readonly: true},
	"/v1/projects/":              {Group: "projects", Method: "GET", Readonly: true},
}

type auditStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *auditStatusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *auditStatusRecorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(data)
}

func (s *Server) lookupRequestRouteInfo(r *http.Request) (RouteInfo, bool) {
	if r.URL.Path == "/v1/rpc" {
		return s.lookupRPCRequestRouteInfo(r)
	}
	if r.URL.Path == "/mcp" {
		return s.lookupMCPRequestRouteInfo(r)
	}
	return lookupRouteInfo(r.URL.Path, r.Method)
}

const maxMCPInspectBytes int64 = 4 << 20

var mcpWriteTools = map[string]struct{}{
	"pinax_interaction_apply":        {},
	"pinax_agent_propose_note_draft": {},
	"pinax_agent_propose_note_edit":  {},
	"pinax_input_prepare":            {},
	"pinax_input_renew":              {},
	"pinax_input_abort":              {},
	"pinax_input_preview":            {},
	"pinax_input_apply":              {},
	"pinax_input_attachment_apply":   {},
}

func (s *Server) lookupMCPRequestRouteInfo(r *http.Request) (RouteInfo, bool) {
	info := RouteInfo{Group: "mcp", Method: r.Method, Action: "mcp", Readonly: true}
	if r.Method != http.MethodPost || r.Body == nil {
		return info, true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxMCPInspectBytes+1))
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil || int64(len(body)) > maxMCPInspectBytes {
		return info, true
	}
	if action, writeReq := inspectMCPWriteToolCall(body); writeReq {
		info.Readonly = false
		info.Action = action
	}
	return info, true
}

func inspectMCPWriteToolCall(body []byte) (string, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "", false
	}
	checkOne := func(raw []byte) (string, bool) {
		var msg struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &msg) != nil || msg.Method != "tools/call" || msg.Params.Name == "" {
			return "", false
		}
		canonical := strings.ReplaceAll(strings.TrimSpace(msg.Params.Name), ".", "_")
		if _, isWrite := mcpWriteTools[canonical]; isWrite {
			return canonical, true
		}
		return "", false
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(trimmed, &batch) != nil {
			return "", false
		}
		for _, item := range batch {
			if action, ok := checkOne(item); ok {
				return action, true
			}
		}
		return "", false
	}
	return checkOne(trimmed)
}

func (s *Server) lookupRPCRequestRouteInfo(r *http.Request) (RouteInfo, bool) {
	info := RouteInfo{Group: "rpc", Method: http.MethodPost, Readonly: true}
	if r.Method != http.MethodPost || r.Body == nil {
		return info, true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRPCBodyBytes+1))
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil || int64(len(body)) > maxRPCBodyBytes {
		return info, true
	}
	var req HTTPRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return info, true
	}
	route, ok := app.FindRemoteRPCMethod(req.Method)
	if !ok {
		return info, true
	}
	return RouteInfo{Group: rpcRouteGroup(route), Method: http.MethodPost, Action: route.Command, Readonly: route.Readonly}, true
}

func lookupRouteInfo(path string, method string) (RouteInfo, bool) {
	// Exact match first
	if info, ok := routeGroupMap[path]; ok {
		if path == "/v1/drafts" && method == http.MethodPost {
			info.Readonly = false
			info.Action = "draft.create"
		}
		return info, true
	}
	// Try prefix matches for parameterized routes
	if strings.HasPrefix(path, "/v1/inbox/") {
		info := routeGroupMap["/v1/inbox/"]
		info.Readonly = method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
		info.Action = inboxRouteAction(path)
		return info, true
	}
	if strings.HasPrefix(path, "/v1/operations/") {
		info := routeGroupMap["/v1/operations/"]
		if strings.HasSuffix(path, ":reconcile") {
			info.Action = "operation.reconcile"
		}
		return info, true
	}
	if strings.HasPrefix(path, "/v1/drafts/") {
		info := routeGroupMap["/v1/drafts/"]
		info.Readonly = method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
		info.Action = draftRouteAction(path)
		return info, true
	}
	if strings.HasPrefix(path, "/v1/project-items/") {
		return routeGroupMap["/v1/project-items/"], true
	}
	if strings.HasPrefix(path, "/v1/tasks/") {
		return routeGroupMap["/v1/tasks/"], true
	}
	if strings.HasPrefix(path, "/v1/database/views/") {
		return routeGroupMap["/v1/database/views/"], true
	}
	if strings.HasPrefix(path, "/v1/workbench/activity/") {
		return routeGroupMap["/v1/workbench/activity/"], true
	}
	if strings.HasPrefix(path, "/v1/sync/conflicts") {
		if strings.HasPrefix(path, "/v1/sync/conflicts:resolve") {
			return routeGroupMap["/v1/sync/conflicts:resolve"], true
		}
		if strings.HasPrefix(path, "/v1/sync/conflicts:diff") {
			return routeGroupMap["/v1/sync/conflicts:diff"], true
		}
		return routeGroupMap["/v1/sync/conflicts"], true
	}
	if strings.HasPrefix(path, "/v1/sync:") {
		if strings.HasPrefix(path, "/v1/sync:push") {
			return routeGroupMap["/v1/sync:push"], true
		}
		if strings.HasPrefix(path, "/v1/sync:pull") {
			return routeGroupMap["/v1/sync:pull"], true
		}
		return routeGroupMap["/v1/sync:diff"], true
	}
	if strings.HasPrefix(path, "/v1/monitor/runs/") {
		return routeGroupMap["/v1/monitor/runs/"], true
	}
	if strings.HasPrefix(path, "/v1/projects/") {
		return routeGroupMap["/v1/projects/"], true
	}
	if strings.HasPrefix(path, "/v1/folders/") {
		return routeGroupMap["/v1/folders/"], true
	}
	if strings.HasPrefix(path, "/v1/notes/") {
		return routeGroupMap["/v1/notes/"], true
	}
	return RouteInfo{}, false
}

func inboxRouteAction(path string) string {
	if _, action, ok := strings.Cut(strings.TrimPrefix(path, "/v1/inbox/"), ":"); ok {
		return "inbox." + action
	}
	return ""
}

func draftRouteAction(path string) string {
	if _, action, ok := strings.Cut(strings.TrimPrefix(path, "/v1/drafts/"), ":"); ok {
		return "draft." + action
	}
	return ""
}

func lookupRouteGroup(path string) string {
	info, ok := lookupRouteInfo(path, http.MethodGet)
	if !ok {
		return ""
	}
	return info.Group
}

func requiredScopeForMethod(method string) TokenScope {
	return requiredScopeForRoute(method, RouteInfo{})
}

func requiredScopeForRoute(method string, route RouteInfo) TokenScope {
	if route.Readonly {
		return ScopeRead
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return ScopeRead
	default:
		return ScopeWrite
	}
}

// authMiddleware validates tokens and enforces scope requirements.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.tokenFileErr != nil {
			writeAuthError(w, "token_store_unavailable", "The configured token store could not be loaded; refusing requests instead of downgrading authentication", http.StatusServiceUnavailable)
			return
		}
		// Human reading surface: dedicated reader session registry. Legacy
		// tokens never upgrade into reader scopes and reader bearers never
		// widen legacy scopes, so this branch stays outside the scope map.
		if strings.HasPrefix(r.URL.Path, "/v1/reader/") {
			if !s.readerAuth(w, r) {
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		info, knownRoute := s.lookupRequestRouteInfo(r)
		group := info.Group
		if knownRoute && !s.isGroupExposed(group) {
			s.handleRouteNotFound(w, r)
			return
		}
		// No auth configured (AuthModeUnset, used by tests): pass through
		if s.authMode == AuthModeUnset {
			next.ServeHTTP(w, s.withOperationAccess(r, "auth-unset"))
			return
		}

		// No-auth mode: only check loopback + Host (DNS-rebinding defense: a
		// remote page that rebinds to 127.0.0.1 would pass the loopback check
		// but cannot control its Host header to match the local origin).
		if s.authMode == AuthModeNone {
			if !isLoopback(r) || !isLocalHostHeader(r.Host) {
				s.writeAudit("no-auth", r.Method, r.URL.Path, "", group, http.StatusForbidden)
				writeAuthError(w, "loopback_required", "No-auth mode only allows local access", http.StatusForbidden)
				return
			}
			recorder := &auditStatusRecorder{ResponseWriter: w}
			next.ServeHTTP(recorder, s.withOperationAccess(r, "no-auth-loopback"))
			status := recorder.status
			if status == 0 {
				status = http.StatusOK
			}
			s.writeAudit("no-auth", r.Method, r.URL.Path, "", group, status)
			return
		}

		// Extract Bearer token
		secret := extractBearerToken(r)
		if secret == "" {
			s.writeAudit("", r.Method, r.URL.Path, "", group, http.StatusUnauthorized)
			writeAuthError(w, "token_required", "Authorization Bearer token is required", http.StatusUnauthorized)
			return
		}

		// Verify token
		record, err := s.tokenStore.Verify(secret)
		if err != nil {
			code := "invalid_token"
			status := http.StatusUnauthorized
			if strings.Contains(err.Error(), "expired") {
				code = "token_expired"
			}
			s.writeAudit("", r.Method, r.URL.Path, "", group, status)
			writeAuthError(w, code, "Authentication failed: "+err.Error(), status)
			return
		}

		// Check scope
		required := requiredScopeForRoute(r.Method, info)
		if !HasScopeForAction(record, required, group, info.Action) {
			s.writeAudit(record.ID, r.Method, r.URL.Path, string(required), group, http.StatusForbidden)
			writeAuthError(w, "insufficient_scope", "token scope is insufficient: requires "+string(required)+" for "+group, http.StatusForbidden)
			return
		}

		recorder := &auditStatusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, s.withOperationAccess(r, record.ID))
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		s.writeAudit(record.ID, r.Method, r.URL.Path, string(required), group, status)
	})
}

func (s *Server) withOperationAccess(r *http.Request, principalID string) *http.Request {
	access := app.OperationAccess{
		PrincipalDigest: operation.IdentityDigest("api-principal", principalID),
		ScopeDigest:     operation.IdentityDigest("pinax-vault", filepath.Clean(s.vault)),
	}
	return r.WithContext(context.WithValue(r.Context(), operationAccessContextKey{}, access))
}

func operationAccessFromRequest(r *http.Request) app.OperationAccess {
	if r == nil {
		return app.OperationAccess{}
	}
	access, _ := r.Context().Value(operationAccessContextKey{}).(app.OperationAccess)
	return access
}

// extractBearerToken extracts the token from the Authorization header.
func extractBearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return ""
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		return ""
	}
	return strings.TrimPrefix(auth, prefix)
}

// isLoopback checks if the request comes from a loopback address.
func isLoopback(r *http.Request) bool {
	if r.RemoteAddr == "" {
		return true // httptest recorder, treat as loopback
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return host == "127.0.0.1" || host == "::1" || host == "[::1]"
}

// isLocalHostHeader defends against DNS rebinding: a browser page whose DNS
// resolves to 127.0.0.1 passes isLoopback but still sends its attacker-
// controlled hostname in the Host header.
func isLocalHostHeader(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	default:
		return false
	}
}

// writeAuthError writes a JSON error response for auth failures.
func writeAuthError(w http.ResponseWriter, code, message string, status int) {
	proj := domain.NewErrorProjection("api.auth", &domain.CommandError{
		Code:    code,
		Message: message,
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(proj)
}
