package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/app"
)

func TestTokenRecordAndStores(t *testing.T) {
	t.Parallel()
	rec, secret := GenerateTokenRecord("tok-1", map[TokenScope]ScopeTarget{
		ScopeRead:  {Groups: []string{"notes"}},
		ScopeWrite: {Groups: []string{"drafts"}, Actions: []string{"draft.promote"}},
	}, "", "test")
	if rec.ID == "" || !VerifySecret(rec, secret) || VerifySecret(rec, "wrong") {
		t.Fatalf("token record/verify failed: %#v", rec)
	}
	if _, secret2 := GenerateTokenRecord("tok-2", nil, "", "test"); secret2 == secret {
		t.Fatal("duplicate secrets generated")
	}
	if IsExpired(rec) {
		t.Fatal("empty expiry treated as expired")
	}
	rec.ExpiresAt = time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	if IsExpired(rec) {
		t.Fatal("future expiry treated as expired")
	}
	rec.ExpiresAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if !IsExpired(rec) {
		t.Fatal("past expiry not expired")
	}
	rec.ExpiresAt = ""
	if !HasScopeForAction(rec, ScopeRead, "notes", "") || HasScopeForAction(rec, ScopeRead, "folders", "") || !HasScopeForAction(rec, ScopeWrite, "drafts", "draft.promote") || HasScopeForAction(rec, ScopeWrite, "drafts", "draft.discard") {
		t.Fatalf("HasScopeForAction mismatch: %#v", rec)
	}
	wide, _ := GenerateTokenRecord("wide", map[TokenScope]ScopeTarget{ScopeRead: {}}, "", "test")
	if !HasScopeForAction(wide, ScopeRead, "anything", "any.action") || HasScopeForAction(wide, ScopeWrite, "anything", "") {
		t.Fatal("empty target group scope mismatch")
	}

	// MemoryTokenStore and FileTokenStore CRUD + expiry + persistence.
	storePath := filepath.Join(t.TempDir(), "tokens.json")
	fileStore, err := NewFileTokenStore(storePath)
	if err != nil {
		t.Fatalf("NewFileTokenStore: %v", err)
	}
	stores := []TokenStore{NewMemoryTokenStore(), fileStore}
	for i, st := range stores {
		r, sec := GenerateTokenRecord("crud", map[TokenScope]ScopeTarget{ScopeRead: {}}, "", "test")
		if err := st.Create(r); err != nil {
			t.Fatalf("store %d create: %v", i, err)
		}
		if got, err := st.Verify(sec); err != nil || got.ID != r.ID {
			t.Fatalf("store %d verify: %#v %v", i, got, err)
		}
		if got, err := st.Get(r.ID); err != nil || got.Label != "crud" {
			t.Fatalf("store %d get: %#v %v", i, got, err)
		}
		if _, err := st.Get("missing"); err == nil {
			t.Fatalf("store %d missing get succeeded", i)
		}
		expRec, expSec := GenerateTokenRecord("exp", map[TokenScope]ScopeTarget{ScopeRead: {}}, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339), "test")
		_ = st.Create(expRec)
		if _, err := st.Verify(expSec); err == nil {
			t.Fatalf("store %d verified expired token", i)
		}
		if err := st.Delete(r.ID); err != nil {
			t.Fatalf("store %d delete: %v", i, err)
		}
		if _, err := st.Verify(sec); err == nil {
			t.Fatalf("store %d verified deleted token", i)
		}
	}
	// FileTokenStore persistence across instances.
	st2, err := NewFileTokenStore(storePath)
	if err != nil {
		t.Fatalf("reload NewFileTokenStore: %v", err)
	}
	if list, err := st2.List(); err != nil || len(list) == 0 {
		t.Fatalf("file store reload: %#v %v", list, err)
	}
}

func TestAuthMiddlewareModesScopesAndAudit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(ctx, app.InitVaultRequest{VaultPath: root, Title: "Auth"}); err != nil {
		t.Fatal(err)
	}
	writeAPIFixture(t, filepath.Join(root, "inbox", "i1.md"), "---\nschema_version: pinax.note.v1\nnote_id: note_i1\ntitle: I1\nstatus: inbox\nkind: inbox\n---\n\nbody\n")
	writeAPIFixture(t, filepath.Join(root, "drafts", "d1.md"), "---\nschema_version: pinax.note.v1\nnote_id: note_d1\ntitle: D1\nstatus: draft\nkind: draft\n---\n\nbody\n")
	_, _ = svc.RebuildIndex(ctx, app.VaultRequest{VaultPath: root})

	// Zero mode passes through; None mode allows loopback and blocks non-loopback.
	sZero := NewServerWithOptions(svc, root, ServerOptions{AuthMode: 0})
	if r := doHTTP(t, sZero.Handler(), http.MethodGet, "/v1/capabilities", "", ""); r.Code != 200 {
		t.Fatalf("zero mode=%d", r.Code)
	}
	sNone := NewServerWithOptions(svc, root, ServerOptions{AuthMode: AuthModeNone})
	reqLoop := httptest.NewRequest(http.MethodGet, "/v1/capabilities", nil)
	reqLoop.RemoteAddr, reqLoop.Host = "127.0.0.1:1234", "127.0.0.1"
	recLoop := httptest.NewRecorder()
	sNone.Handler().ServeHTTP(recLoop, reqLoop)
	if recLoop.Code != 200 {
		t.Fatalf("none loopback=%d", recLoop.Code)
	}
	reqExt := httptest.NewRequest(http.MethodGet, "/v1/capabilities", nil)
	reqExt.RemoteAddr = "10.0.0.1:1234"
	recExt := httptest.NewRecorder()
	sNone.Handler().ServeHTTP(recExt, reqExt)
	if recExt.Code != 403 || !strings.Contains(recExt.Body.String(), "loopback_required") {
		t.Fatalf("none external=%d %s", recExt.Code, recExt.Body.String())
	}

	// Temp mode + audit logger + custom scoped/expired tokens.
	auditPath := filepath.Join(t.TempDir(), "sub", "audit.jsonl")
	logger, err := NewAuditLogger(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logger.Close() }()
	sTemp := NewServerWithOptions(svc, root, ServerOptions{AuthMode: AuthModeTemp, AllowWrite: true})
	sTemp.auditLogger = logger
	store := NewMemoryTokenStore()
	roRec, roSec := GenerateTokenRecord("ro", map[TokenScope]ScopeTarget{ScopeRead: {}}, "", "test")
	capOnly, capSec := GenerateTokenRecord("cap", map[TokenScope]ScopeTarget{ScopeRead: {Groups: []string{"capabilities"}}}, "", "test")
	actRec, actSec := GenerateTokenRecord("act", map[TokenScope]ScopeTarget{ScopeWrite: {Groups: []string{"drafts"}, Actions: []string{"draft.promote"}}}, "", "test")
	expRec, expSec := GenerateTokenRecord("exp", map[TokenScope]ScopeTarget{ScopeRead: {}}, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), "test")
	for _, rec := range []*TokenRecord{roRec, capOnly, actRec, expRec} {
		_ = store.Create(rec)
	}
	sTemp.tokenStore = store

	for _, tc := range []struct {
		name, method, path, tok, wantSub string
		wantCode                         int
	}{
		{"no token", "GET", "/v1/capabilities", "", "token_required", 401},
		{"bad token", "GET", "/v1/capabilities", "wrong", "invalid_token", 401},
		{"expired token", "GET", "/v1/capabilities", expSec, "token_expired", 401},
		{"valid read", "GET", "/v1/capabilities", roSec, "", 200},
		{"ro post readonly route", "POST", "/v1/folders:repair-plan", roSec, "", 200},
		{"ro inbox item get", "GET", "/v1/inbox/note_i1", roSec, "", 200},
		{"ro draft item get", "GET", "/v1/drafts/note_d1", roSec, "", 200},
		{"ro write blocked", "POST", "/v1/inbox:capture?title=N&body=B", roSec, "insufficient_scope", 403},
		{"group scope ok", "GET", "/v1/capabilities", capSec, "", 200},
		{"group scope denied", "GET", "/v1/folders", capSec, "insufficient_scope", 403},
		{"action scope denied", "POST", "/v1/drafts/note_d1:discard?yes=true", actSec, "insufficient_scope", 403},
	} {
		r := doHTTP(t, sTemp.Handler(), tc.method, tc.path, tc.tok, "")
		if r.Code != tc.wantCode || (tc.wantSub != "" && !strings.Contains(r.Body.String(), tc.wantSub)) {
			t.Fatalf("%s: status=%d body=%s", tc.name, r.Code, r.Body.String())
		}
	}

	// TokenStore + TokenFile conflict fails closed with 503.
	sConflict := NewServerWithOptions(svc, root, ServerOptions{AuthMode: AuthModeTokenStore, TokenStore: "/a.json", TokenFile: "/b.json"})
	if r := doHTTP(t, sConflict.Handler(), "GET", "/v1/capabilities", "", ""); r.Code != 503 || !strings.Contains(r.Body.String(), "token_store_unavailable") {
		t.Fatalf("conflict=%d %s", r.Code, r.Body.String())
	}

	// Audit log recorded entries with JSONL format; nil logger is safe.
	_ = logger.Log(AuditEntry{Timestamp: "2026-01-01T00:00:00Z", Method: "GET", Path: "/custom", Status: 200})
	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawAudit)), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected audit lines, got %d", len(lines))
	}
	var entry AuditEntry
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &entry); err != nil || entry.Timestamp != "2026-01-01T00:00:00Z" {
		t.Fatalf("audit entry=%#v err=%v", entry, err)
	}
	(&Server{}).writeAudit("tok", "GET", "/x", "read", "ok", 200)
}

func TestCacheMiddlewareAndPolicy(t *testing.T) {
	t.Parallel()
	s := NewServer(app.NewService(), t.TempDir())
	h := s.cacheMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/plain" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("plain"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))

	// GET JSON gets Cache-Control & ETag; conditional If-None-Match returns 304.
	r1 := doHTTP(t, h, "GET", "/v1/capabilities", "", "")
	etag := r1.Header().Get("ETag")
	if r1.Code != 200 || etag == "" || !strings.Contains(r1.Header().Get("Cache-Control"), "max-age=") {
		t.Fatalf("cache headers: code=%d cc=%q etag=%q", r1.Code, r1.Header().Get("Cache-Control"), etag)
	}
	r304 := doHTTP(t, h, "GET", "/v1/capabilities", "", "", [2]string{"If-None-Match", etag})
	if r304.Code != http.StatusNotModified {
		t.Fatalf("conditional=%d want 304", r304.Code)
	}
	// POST and non-JSON are not cached.
	if rPost := doHTTP(t, h, "POST", "/v1/capabilities", "", ""); rPost.Header().Get("ETag") != "" {
		t.Fatal("POST got ETag")
	}
	if rPlain := doHTTP(t, h, "GET", "/v1/plain", "", ""); rPlain.Header().Get("ETag") != "" {
		t.Fatal("non-JSON got ETag")
	}
	if p := lookupCachePolicy("/v1/capabilities"); p.MaxAge <= 0 {
		t.Fatalf("lookupCachePolicy(/v1/capabilities)=%#v", p)
	}
}
