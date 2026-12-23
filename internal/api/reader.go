package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
	"github.com/yeisme/pinax/pkg/localsession"
)

type ReaderSession struct {
	SessionID, BindingID, Nonce string
	Scopes                      []string
	ExpiresAt, CreatedAt        time.Time
}

func (s *ReaderSession) HasScope(scope string) bool { return slices.Contains(s.Scopes, scope) }
func (s *ReaderSession) Expired() bool {
	return !s.ExpiresAt.IsZero() && !time.Now().UTC().Before(s.ExpiresAt)
}

type ReaderSessionStore struct {
	mu         sync.RWMutex
	sessions   map[string]*ReaderSession
	byID       map[string]string
	secret     []byte
	recoveries map[string]*app.RecoverySession
}

func NewReaderSessionStore() (*ReaderSessionStore, error) {
	bearer, err := app.GenerateReaderBearer()
	if err != nil {
		return nil, err
	}
	return &ReaderSessionStore{sessions: map[string]*ReaderSession{}, byID: map[string]string{}, secret: []byte(bearer), recoveries: map[string]*app.RecoverySession{}}, nil
}

func readerBearerDigest(bearer string) string {
	sum := sha256.Sum256([]byte(bearer))
	return hex.EncodeToString(sum[:])
}
func recoveryRegistryDenied() error                { return errors.New("recovery_lookup_denied") }
func (s *ReaderSessionStore) CursorSecret() []byte { return s.secret }
func (s *ReaderSessionStore) Revoke(id string)     { s.mu.Lock(); defer s.mu.Unlock(); s.revokeLocked(id) }

func (s *ReaderSessionStore) Create(session ReaderSession, bearer string) error {
	if strings.TrimSpace(bearer) == "" {
		return fmt.Errorf("reader bearer is required")
	}
	digest := readerBearerDigest(bearer)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byID[session.SessionID]; exists {
		return fmt.Errorf("reader session %q already exists", session.SessionID)
	}
	if _, exists := s.sessions[digest]; exists {
		return fmt.Errorf("reader bearer is already registered")
	}
	session.Scopes = append([]string(nil), session.Scopes...)
	s.sessions[digest], s.byID[session.SessionID] = &session, digest
	return nil
}

func (s *ReaderSessionStore) Verify(bearer string) (*ReaderSession, error) {
	digest := readerBearerDigest(bearer)
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[digest]
	if !ok {
		return nil, fmt.Errorf("invalid reader session")
	}
	if sess.Expired() {
		s.revokeLocked(sess.SessionID)
		return nil, fmt.Errorf("reader session expired")
	}
	cp := *sess
	cp.Scopes = append([]string(nil), sess.Scopes...)
	return &cp, nil
}

func (s *ReaderSessionStore) revokeLocked(id string) {
	if rec := s.recoveries[id]; rec != nil {
		rec.Revoke()
		delete(s.recoveries, id)
	}
	if digest, ok := s.byID[id]; ok {
		delete(s.sessions, digest)
		delete(s.byID, id)
	}
}

func (s *ReaderSessionStore) liveRecoverySessionLocked(id string) *ReaderSession {
	digest, ok := s.byID[id]
	if !ok {
		return nil
	}
	sess := s.sessions[digest]
	if sess == nil || sess.SessionID != id {
		return nil
	}
	if sess.Expired() {
		s.revokeLocked(id)
		return nil
	}
	return sess
}

func (s *ReaderSessionStore) PrepareRecovery(sessionID, root string) (localsession.RecoveryLookupContext, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.liveRecoverySessionLocked(sessionID)
	if sess == nil || s.recoveries[sessionID] != nil {
		return localsession.RecoveryLookupContext{}, recoveryRegistryDenied()
	}
	rec, err := app.NewRecoverySession(root, sess.SessionID, sess.Nonce, sess.BindingID)
	if err != nil {
		return localsession.RecoveryLookupContext{}, err
	}
	if sess.Expired() {
		rec.Revoke()
		s.revokeLocked(sessionID)
		return localsession.RecoveryLookupContext{}, recoveryRegistryDenied()
	}
	s.recoveries[sessionID] = rec
	return rec.LookupContext(), nil
}

func (s *ReaderSessionStore) AuthorizeRecovery(sessionID string, frame []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveRecoverySessionLocked(sessionID) == nil || s.recoveries[sessionID] == nil {
		return recoveryRegistryDenied()
	}
	return s.recoveries[sessionID].AuthorizeLookup(frame)
}
func (s *ReaderSessionStore) LookupRecovery(ctx context.Context, bearer, opID string) (operation.View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return operation.View{}, err
	}
	sess := s.sessions[readerBearerDigest(bearer)]
	if sess == nil || s.liveRecoverySessionLocked(sess.SessionID) == nil || s.recoveries[sess.SessionID] == nil {
		return operation.View{}, recoveryRegistryDenied()
	}
	view, err := s.recoveries[sess.SessionID].Lookup(ctx, sess.SessionID, opID)
	if sess.Expired() {
		s.revokeLocked(sess.SessionID)
		return operation.View{}, recoveryRegistryDenied()
	}
	return view, err
}

type readerSessionContextKey struct{}

func withReaderSession(ctx context.Context, s *ReaderSession) context.Context {
	return context.WithValue(ctx, readerSessionContextKey{}, s)
}
func (s *Server) readerSessionFromRequest(r *http.Request) *ReaderSession {
	sess, _ := r.Context().Value(readerSessionContextKey{}).(*ReaderSession)
	return sess
}
func (s *Server) readerSessionInfo(r *http.Request) app.ReaderSessionInfo {
	if sess := s.readerSessionFromRequest(r); sess != nil {
		return app.ReaderSessionInfo{SessionID: sess.SessionID, BindingID: sess.BindingID, Scopes: append([]string(nil), sess.Scopes...)}
	}
	return app.ReaderSessionInfo{}
}
func (s *Server) readerCursorSecret() []byte {
	if s.readerSessions == nil {
		return nil
	}
	return s.readerSessions.CursorSecret()
}

func (s *Server) supervisedAuth(w http.ResponseWriter, r *http.Request, disabledCode, disabledMsg, loopbackMsg, changedCmd string) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.readerSessions == nil {
		writeAuthError(w, disabledCode, disabledMsg, http.StatusForbidden)
		return false
	}
	secret := extractBearerToken(r)
	if secret == "" {
		writeAuthError(w, "token_required", "Authorization Bearer session token is required", http.StatusUnauthorized)
		return false
	}
	sess, err := s.readerSessions.Verify(secret)
	if err != nil {
		writeAuthError(w, "invalid_token", "Session authentication failed", http.StatusUnauthorized)
		return false
	}
	if !isLoopback(r) {
		writeAuthError(w, "loopback_required", loopbackMsg, http.StatusForbidden)
		return false
	}
	if s.readerRootPinned != nil {
		if cur, err := os.Stat(s.vault); err != nil || !os.SameFile(cur, s.readerRootPinned) {
			writeReaderError(w, r, changedCmd, app.ReaderError("source_changed", "The authorized vault root changed; re-bind the session", "Restart the supervised session against the intended vault"), http.StatusConflict)
			return false
		}
	}
	*r = *r.WithContext(withReaderSession(r.Context(), sess))
	return true
}

func (s *Server) readerAuth(w http.ResponseWriter, r *http.Request) bool {
	return s.supervisedAuth(w, r, "reader_disabled", "The human reading surface is not enabled on this server", "Reader routes only allow local access", "reader.notes")
}
func (s *Server) requireReaderScopes(w http.ResponseWriter, r *http.Request, scopes ...string) bool {
	sess := s.readerSessionFromRequest(r)
	if sess == nil {
		writeReaderError(w, r, "reader.notes", app.ReaderError("insufficient_scope", "reader surface requires an authorized human reader session", ""), http.StatusForbidden)
		return false
	}
	for _, sc := range scopes {
		if !sess.HasScope(sc) {
			writeReaderError(w, r, "reader.notes", app.ReaderError("insufficient_scope", "this reader endpoint requires the "+sc+" scope", ""), http.StatusForbidden)
			return false
		}
	}
	return true
}
func requireReaderGET(w http.ResponseWriter, r *http.Request, cmd string) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeReaderError(w, r, cmd, app.ReaderError("reader_request_invalid", "reader routes only support GET", ""), http.StatusMethodNotAllowed)
		return false
	}
	return true
}
func writeReaderError(w http.ResponseWriter, _ *http.Request, cmd string, err *domain.CommandError, status int) {
	w.Header().Set("Cache-Control", "private, no-store")
	writeProjectionStatus(w, domain.NewErrorProjection(cmd, err), status)
}

var readerErrorStatusMap = map[string]int{
	"index_unavailable": 503, "reader_unavailable": 503, "reader_cursor_invalid": 400, "reader_request_invalid": 400,
	"reader_cursor_expired": 410, "insufficient_scope": 403, "reader_disabled": 403, "revision_unavailable": 409,
	"source_changed": 409, "reader_object_not_found": 404, "document_too_large": 413, "document_budget_exceeded": 413,
	"reader_range_invalid": 416, "reader_unsupported": 422,
}

func writeReaderProjection(w http.ResponseWriter, cmd string, p domain.Projection, err error, errorStatus int) {
	w.Header().Set("Cache-Control", "private, no-store")
	if err == nil {
		writeProjection(w, p, nil)
		return
	}
	if ce, ok := err.(*domain.CommandError); ok {
		status := errorStatus
		if mapped, found := readerErrorStatusMap[ce.Code]; found {
			status = mapped
		}
		if p.Error != nil && p.Command == cmd {
			writeProjectionStatus(w, p, status)
		} else {
			writeProjectionStatus(w, domain.NewErrorProjection(cmd, ce), status)
		}
		return
	}
	writeProjectionStatus(w, domain.NewErrorProjection(cmd, &domain.CommandError{Code: "reader_unavailable", Message: "Reader request failed"}), 503)
}

func (s *Server) handleReaderSource(w http.ResponseWriter, r *http.Request) {
	if requireReaderGET(w, r, "reader.source") && s.requireReaderScopes(w, r, app.ReaderScopeMetadata) {
		p, err := s.service.ReaderSource(r.Context(), app.ReaderSourceRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r)})
		writeReaderProjection(w, "reader.source", p, err, 400)
	}
}
func (s *Server) handleReaderNotes(w http.ResponseWriter, r *http.Request) {
	if !requireReaderGET(w, r, "reader.notes") || !s.requireReaderScopes(w, r, app.ReaderScopeMetadata) {
		return
	}
	pq, qerr := parseReaderPageQuery(r.URL.Query(), []string{"updated_desc", "created_desc", "title_asc"}, "updated_desc")
	if qerr != nil {
		writeReaderError(w, r, "reader.notes", qerr, 400)
		return
	}
	p, err := s.service.ReaderNotes(r.Context(), app.ReaderNotesRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), Query: pq, CursorSecret: s.readerCursorSecret()})
	writeReaderProjection(w, "reader.notes", p, err, 400)
}
func (s *Server) handleReaderSearch(w http.ResponseWriter, r *http.Request) {
	if !requireReaderGET(w, r, "reader.search") || !s.requireReaderScopes(w, r, app.ReaderScopeBody) {
		return
	}
	q := r.URL.Query()
	pq, qerr := parseReaderPageQuery(q, []string{"relevance_desc"}, "relevance_desc")
	if qerr != nil {
		writeReaderError(w, r, "reader.search", qerr, 400)
		return
	}
	p, err := s.service.ReaderSearch(r.Context(), app.ReaderSearchRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), QueryText: strings.TrimSpace(q.Get("q")), Query: pq, CursorSecret: s.readerCursorSecret()})
	writeReaderProjection(w, "reader.search", p, err, 400)
}

func parseReaderPageQuery(q url.Values, allowedSorts []string, defaultSort string) (app.ReaderPageQuery, *domain.CommandError) {
	page := app.ReaderPageQuery{ProjectID: q.Get("project_id"), Status: q.Get("status"), Sort: q.Get("sort"), Cursor: q.Get("cursor"), Tags: q["tag"]}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			return page, app.ReaderError("reader_request_invalid", "limit must be an integer", "")
		}
		if limit < 1 || limit > 200 {
			return page, app.ReaderError("reader_request_invalid", "limit must be between 1 and 200", "")
		}
		page.Limit = limit
	}
	return app.NormalizeReaderPageQuery(page, allowedSorts, defaultSort)
}

type readerRange struct{ Start, End int64 }

func parseReaderRange(header string, size, maxWindow int64) (*readerRange, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return nil, true
	}
	if !strings.HasPrefix(header, "bytes=") {
		return nil, false
	}
	startPart, endPart, hasEnd := strings.Cut(strings.TrimSpace(strings.TrimPrefix(header, "bytes=")), "-")
	start, err := strconv.ParseInt(strings.TrimSpace(startPart), 10, 64)
	if strings.TrimSpace(startPart) == "" || err != nil || start < 0 || start >= size {
		return nil, false
	}
	end := size - 1
	if hasEnd && strings.TrimSpace(endPart) != "" {
		if end, err = strconv.ParseInt(strings.TrimSpace(endPart), 10, 64); err != nil || end < start || end >= size {
			return nil, false
		}
	}
	if end-start+1 > maxWindow {
		return nil, false
	}
	return &readerRange{start, end}, true
}

var readerDangerousMime = map[string]bool{
	"text/html": true, "application/xhtml+xml": true, "image/svg+xml": true, "application/xml": true, "text/xml": true,
	"application/javascript": true, "text/javascript": true, "application/ecmascript": true, "application/x-httpd-php": true, "text/css": true,
}

func streamReaderContent(w http.ResponseWriter, r *http.Request, cmd string, content io.ReadSeeker, mime string, size int64, digest string, maxWindow int64) {
	window, ok := parseReaderRange(r.Header.Get("Range"), size, maxWindow)
	if !ok {
		writeReaderError(w, r, cmd, app.ReaderError("reader_range_invalid", "The requested range is out of bounds or exceeds the per-request byte budget", fmt.Sprintf("total_size=%d", size)), 416)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if digest != "" {
		w.Header().Set("ETag", digest)
	}
	if readerDangerousMime[strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))] {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment")
	} else {
		w.Header().Set("Content-Type", mime)
	}
	if window == nil {
		if size > maxWindow {
			writeReaderError(w, r, cmd, app.ReaderError("reader_range_invalid", "Content larger than the per-request budget requires a Range request", fmt.Sprintf("total_size=%d", size)), 416)
			return
		}
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(200)
		_, _ = io.Copy(w, content)
		return
	}
	if _, err := content.Seek(window.Start, io.SeekStart); err != nil {
		writeReaderError(w, r, cmd, app.ReaderError("reader_unavailable", "The content could not be read", ""), 503)
		return
	}
	length := window.End - window.Start + 1
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", window.Start, window.End, size))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusPartialContent)
	_, _ = io.Copy(w, io.LimitReader(content, length))
}

func (s *Server) handleReaderNoteItem(w http.ResponseWriter, r *http.Request) {
	objectID, action, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/reader/notes/"), "/")
	if !ok || objectID == "" {
		writeReaderError(w, r, "reader.notes", app.ReaderError("reader_request_invalid", "Unknown reader note route", ""), 404)
		return
	}
	switch action {
	case "composed-document", "rich-document":
		s.handleReaderRichPage(w, r, objectID, action == "composed-document")
	case "meta":
		s.handleReaderMeta(w, r, objectID)
	case "document":
		s.handleReaderDocument(w, r, objectID)
	case "links":
		s.handleReaderLinks(w, r, objectID)
	case "source":
		s.handleReaderSourceExport(w, r, objectID)
	default:
		writeReaderError(w, r, "reader.notes", app.ReaderError("reader_request_invalid", "Unknown reader note route", ""), 404)
	}
}

func writeBoundedJSON(w http.ResponseWriter, r *http.Request, cmd string, p domain.Projection, maxBytes int, overErr *domain.CommandError, overStatus int) {
	encoded, err := json.Marshal(p)
	if err != nil || len(encoded) > maxBytes {
		writeReaderError(w, r, cmd, overErr, overStatus)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(encoded)
}

func writeReaderBoundedDoc(w http.ResponseWriter, cmd, objectID string, p domain.Projection) {
	encoded, err := json.Marshal(p)
	if err != nil || len(encoded) > catalogschema.ReaderDocumentResponseMaxBytes {
		ep := domain.NewErrorProjection(cmd, app.ReaderError("document_budget_exceeded", "The document page exceeds the 1 MiB response budget", "Use the explicit source export with ranged windows"))
		rev := defaultStr(p.Facts["revision"], p.Facts["current_revision"])
		ep.Facts["revision"], ep.Facts["source_size_bytes"] = rev, p.Facts["source_size_bytes"]
		if objectID != "" {
			ep.Actions = []domain.Action{{Name: "source_export", Command: "GET /v1/reader/notes/" + objectID + "/source?revision=" + rev}}
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeProjectionStatus(w, ep, 413)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(encoded)
}

func (s *Server) handleReaderDocument(w http.ResponseWriter, r *http.Request, objectID string) {
	if !requireReaderGET(w, r, "reader.document") || !s.requireReaderScopes(w, r, app.ReaderScopeBody) {
		return
	}
	q := r.URL.Query()
	if profiles, ok := q["node_profile"]; ok && (len(profiles) != 1 || profiles[0] != "editor") {
		writeReaderError(w, r, "reader.document", app.ReaderError("reader_request_invalid", "Unknown or repeated document node profile", ""), 400)
		return
	}
	p, err := s.service.ReaderDocument(r.Context(), app.ReaderDocumentRequest{NodeProfile: q.Get("node_profile"), VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: objectID, Revision: q.Get("revision"), Cursor: q.Get("cursor"), Anchor: q.Get("anchor"), OutlineCursor: q.Get("outline_cursor"), CursorSecret: s.readerCursorSecret()})
	if err != nil {
		writeReaderProjection(w, "reader.document", p, err, 400)
		return
	}
	writeReaderBoundedDoc(w, "reader.document", objectID, p)
}

func (s *Server) handleReaderLinks(w http.ResponseWriter, r *http.Request, objectID string) {
	if !requireReaderGET(w, r, "reader.links") || !s.requireReaderScopes(w, r, app.ReaderScopeRelations) {
		return
	}
	q, limit := r.URL.Query(), 0
	if raw := q.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err != nil || n < 1 || n > 200 {
			limit = -1
		} else {
			limit = n
		}
	}
	p, err := s.service.ReaderLinks(r.Context(), app.ReaderLinksRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: objectID, Revision: q.Get("revision"), Direction: q.Get("direction"), Limit: limit, Cursor: q.Get("cursor"), CursorSecret: s.readerCursorSecret()})
	writeReaderProjection(w, "reader.links", p, err, 400)
}

func serveReaderStream(w http.ResponseWriter, r *http.Request, cmd string, p domain.Projection, rs io.ReadSeeker, mime string, size int64, digest string, maxWindow int64, err error) {
	if cl, ok := rs.(io.Closer); ok && rs != nil {
		defer func() { _ = cl.Close() }()
	}
	if err != nil {
		writeReaderProjection(w, cmd, p, err, 400)
		return
	}
	streamReaderContent(w, r, cmd, rs, mime, size, digest, maxWindow)
}

func (s *Server) handleReaderSourceExport(w http.ResponseWriter, r *http.Request, objectID string) {
	if requireReaderGET(w, r, "reader.source_export") && s.requireReaderScopes(w, r, app.ReaderScopeBody) {
		p, c, err := s.service.ReaderSourceExport(r.Context(), app.ReaderSourceExportRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: objectID, Revision: r.URL.Query().Get("revision")})
		serveReaderStream(w, r, "reader.source_export", p, c.ReadSeeker, c.MediaType, c.SizeBytes, c.Digest, int64(catalogschema.ReaderSourceExportRangeMaxBytes), err)
	}
}

func (s *Server) handleReaderAssetContent(w http.ResponseWriter, r *http.Request) {
	if !requireReaderGET(w, r, "reader.asset") || !s.requireReaderScopes(w, r, app.ReaderScopeAssets) {
		return
	}
	assetRef := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/reader/assets/"), "/content")
	if assetRef == "" {
		writeReaderError(w, r, "reader.asset", app.ReaderError("reader_request_invalid", "asset_ref is required", ""), 400)
		return
	}
	q := r.URL.Query()
	p, c, err := s.service.ReaderAsset(r.Context(), app.ReaderAssetRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), AssetRef: assetRef, NoteID: q.Get("note_id"), NoteRevision: q.Get("note_revision")})
	serveReaderStream(w, r, "reader.asset", p, c.ReadSeeker, c.Mime, c.SizeBytes, c.Digest, int64(catalogschema.ReaderAssetRangeMaxBytes), err)
}

func (s *Server) handleReaderMeta(w http.ResponseWriter, r *http.Request, objectID string) {
	const cmd = "reader.meta"
	if !requireReaderGET(w, r, cmd) || !s.requireReaderScopes(w, r, app.ReaderScopeMetadata, app.ReaderScopeBody, app.ReaderScopeRelations) {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || (len(q) > 0 && (len(q) != 1 || len(q["revision"]) != 1 || q.Get("revision") == "" || len(q.Get("revision")) > catalogschema.ReaderRevisionMaxLength)) {
		writeReaderError(w, r, cmd, app.ReaderError("reader_request_invalid", "Document metadata accepts one optional revision", ""), 400)
		return
	}
	p, err := s.service.ReaderMeta(r.Context(), s.vault, s.readerSessionInfo(r), objectID, q.Get("revision"))
	writeReaderProjection(w, cmd, p, err, 400)
}

func (s *Server) handleReaderRichPage(w http.ResponseWriter, r *http.Request, objectID string, composed bool) {
	cmd, reqSchema, read := "reader.rich_document", catalogschema.ReaderRichDocumentRequestV1Alpha1, s.service.ReaderRichDocument
	if composed {
		cmd, reqSchema, read = "reader.composed_document", catalogschema.ReaderComposedRequestV1Alpha1, s.service.ReaderComposedDocument
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !requireReaderGET(w, r, cmd) {
		return
	}
	if sess := s.readerSessionFromRequest(r); sess == nil || !sess.HasScope(app.ReaderScopeBody) {
		writeReaderError(w, r, cmd, app.ReaderError("insufficient_scope", "Rich documents require reader.body", ""), 403)
		return
	}
	q, ok := validateClosedReaderQuery(w, r, cmd, reqSchema, 8192, objectID)
	if !ok {
		return
	}
	p, err := read(r.Context(), app.ReaderDocumentRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: objectID, Revision: q.Get("revision"), Cursor: q.Get("cursor"), Anchor: q.Get("anchor"), OutlineCursor: q.Get("outline_cursor"), CursorSecret: s.readerCursorSecret()})
	if err != nil {
		writeReaderProjection(w, cmd, p, err, 400)
		return
	}
	writeBoundedJSON(w, r, cmd, p, catalogschema.ReaderDocumentResponseMaxBytes, app.ReaderError("document_budget_exceeded", "Rich response exceeds its wire budget", ""), 413)
}

func validateClosedReaderQuery(w http.ResponseWriter, r *http.Request, cmd, schemaID string, maxLen int, objectID string) (url.Values, bool) {
	fail := func() (url.Values, bool) {
		writeReaderError(w, r, cmd, app.ReaderError("reader_request_invalid", "Query violates its closed schema", ""), 400)
		return nil, false
	}
	if len(r.URL.RawQuery) > maxLen || (objectID != "" && !utf8.ValidString(objectID)) {
		return fail()
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return fail()
	}
	payload := map[string]any{}
	if objectID != "" {
		payload["object_id"] = objectID
	}
	for k, vals := range q {
		if (objectID != "" && k == "object_id") || len(vals) != 1 || !utf8.ValidString(vals[0]) {
			return fail()
		}
		if k == "limit" || k == "hops" {
			n, err := strconv.Atoi(vals[0])
			if err != nil {
				return fail()
			}
			payload[k] = float64(n)
		} else {
			payload[k] = vals[0]
		}
	}
	if catalogschema.ValidatePayload(catalogschema.Default(), schemaID, payload) != nil {
		return fail()
	}
	return q, true
}

func (s *Server) handleReaderNav(w http.ResponseWriter, r *http.Request, cmd, summary, schemaID string, scopes []string, fn func(url.Values) (any, error)) {
	if !s.requireReaderScopes(w, r, scopes...) || !requireReaderGET(w, r, cmd) {
		return
	}
	q, ok := validateClosedReaderQuery(w, r, cmd, schemaID, 8192, "")
	if !ok {
		return
	}
	data, err := fn(q)
	p := domain.NewProjection(cmd, summary)
	p.Data = data
	writeReaderProjection(w, cmd, p, err, 400)
}

func (s *Server) handleReaderTags(w http.ResponseWriter, r *http.Request) {
	s.handleReaderNav(w, r, "reader.tags", "Reader tag page composed.", catalogschema.ReaderTagsRequestV1Alpha1, []string{app.ReaderScopeMetadata}, func(q url.Values) (any, error) {
		limit, _ := strconv.Atoi(q.Get("limit"))
		return s.service.ReaderTags(r.Context(), app.ReaderTagsRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), Limit: limit, Cursor: q.Get("cursor"), CursorSecret: s.readerCursorSecret()})
	})
}
func (s *Server) handleReaderGraph(w http.ResponseWriter, r *http.Request) {
	s.handleReaderNav(w, r, "reader.graph", "Reader graph page composed.", catalogschema.ReaderGraphRequestV1Alpha1, []string{app.ReaderScopeMetadata, app.ReaderScopeRelations}, func(q url.Values) (any, error) {
		limit, _ := strconv.Atoi(q.Get("limit"))
		hops, _ := strconv.Atoi(q.Get("hops"))
		return s.service.ReaderGraph(r.Context(), app.ReaderGraphRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), Mode: q.Get("mode"), ObjectID: q.Get("object_id"), Revision: q.Get("revision"), Hops: hops, Limit: limit, Cursor: q.Get("cursor"), CursorSecret: s.readerCursorSecret()})
	})
}
func (s *Server) handleReaderDaily(w http.ResponseWriter, r *http.Request) {
	s.handleReaderNav(w, r, "reader.daily", "Daily journal lookup completed without mutation.", catalogschema.ReaderDailyRequestV1Alpha1, []string{app.ReaderScopeMetadata}, func(q url.Values) (any, error) {
		return s.service.ReaderDaily(r.Context(), app.ReaderDailyRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), Date: q.Get("date"), Timezone: q.Get("timezone")})
	})
}

func (s *Server) handleReaderDailyDocument(w http.ResponseWriter, r *http.Request) {
	const cmd = "reader.daily.document"
	if !s.requireReaderScopes(w, r, app.ReaderScopeMetadata, app.ReaderScopeBody) || !requireReaderGET(w, r, cmd) {
		return
	}
	q, ok := validateClosedReaderQuery(w, r, cmd, catalogschema.ReaderDailyDocumentRequestV1Alpha1, 8192, "")
	if !ok {
		return
	}
	p, err := s.service.ReaderDailyDocument(r.Context(), app.ReaderDailyDocumentRequest{
		Date: q.Get("date"), Timezone: q.Get("timezone"),
		Document: app.ReaderDocumentRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: q.Get("object_id"), Revision: q.Get("revision"), Cursor: q.Get("cursor"), Anchor: q.Get("anchor"), OutlineCursor: q.Get("outline_cursor"), CursorSecret: s.readerCursorSecret()},
	})
	if err != nil {
		writeReaderProjection(w, cmd, p, err, 400)
		return
	}
	writeReaderBoundedDoc(w, cmd, "", p)
}

func (s *Server) handleReaderRecoveryLookup(w http.ResponseWriter, r *http.Request) {
	const cmd = "reader.recovery.lookup"
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !requireReaderGET(w, r, cmd) {
		return
	}
	if s.readerSessions == nil || s.readerSessionFromRequest(r) == nil {
		writeReaderError(w, r, cmd, app.ReaderError("insufficient_scope", "Recovery requires a current supervised session", ""), 403)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		writeReaderError(w, r, cmd, app.ReaderError("reader_request_invalid", "Recovery lookup requires only one operation_id", ""), 400)
		return
	}
	q, ok := validateClosedReaderQuery(w, r, cmd, catalogschema.ReaderRecoveryLookupRequestV1Alpha1, 2048, "")
	if !ok {
		return
	}
	view, err := s.readerSessions.LookupRecovery(r.Context(), extractBearerToken(r), q.Get("operation_id"))
	if err != nil {
		writeReaderError(w, r, cmd, app.ReaderError("recovery_lookup_unavailable", "Original operation could not be read under the current recovery authorization", ""), 403)
		return
	}
	p := domain.NewProjection(cmd, "Original operation evidence; lookup does not execute or confirm a mutation.")
	p.Data = view
	writeBoundedJSON(w, r, cmd, p, 128*1024, app.ReaderError("reader_unavailable", "Recovery response exceeds its wire budget", ""), 503)
}
