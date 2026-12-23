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
	"github.com/yeisme/pinax/internal/operation"
)

func writeAPIFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newAPITestVault(t *testing.T, ctx context.Context) (string, *app.Service, string, string) {
	t.Helper()
	root := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(ctx, app.InitVaultRequest{VaultPath: root, Title: "Vault"}); err != nil {
		t.Fatalf("init vault: %v", err)
	}
	if _, err := svc.CreateProject(ctx, app.ProjectRequest{VaultPath: root, Slug: "research", Name: "Research", NotesPrefix: "research"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := svc.ProjectSubprojectCreate(ctx, app.ProjectWorkspaceRequest{VaultPath: root, Project: "research", Subproject: "stock-learning", Title: "Stock Learning", Template: "scenario"}); err != nil {
		t.Fatalf("create subproject: %v", err)
	}
	created, err := svc.CreateNote(ctx, app.CreateNoteRequest{VaultPath: root, Project: "research", Title: "API Item", Body: "secret body"})
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	noteRef := created.Facts["note_id"]
	return root, svc, noteRef, noteRef
}

func addAPIDatabaseViewFixture(t *testing.T, ctx context.Context, root string, svc *app.Service) string {
	t.Helper()
	if _, err := svc.SaveDatabaseView(ctx, app.ViewRequest{VaultPath: root, Name: "api-active", Display: "list", Query: `SELECT title, status FROM notes WHERE status = "active" LIMIT 10`}); err != nil {
		t.Fatalf("save db view: %v", err)
	}
	return "api-active"
}

func doHTTP(t *testing.T, h http.Handler, method, target, token, body string, headers ...[2]string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for _, kv := range headers {
		req.Header.Set(kv[0], kv[1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeJSONMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, string(body))
	}
	return m
}

func newSessionServer(t *testing.T, initVault bool, files map[string]string, scopes ...string) (*Server, string, string, *ReaderSessionStore) {
	t.Helper()
	root := t.TempDir()
	svc := app.NewService()
	if initVault {
		if _, err := svc.InitVault(context.Background(), app.InitVaultRequest{VaultPath: root, Title: "Session Vault"}); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range files {
		writeAPIFixture(t, filepath.Join(root, filepath.FromSlash(rel)), content)
	}
	if len(files) > 0 {
		if _, err := svc.IndexRefresh(context.Background(), app.IndexRefreshRequest{VaultPath: root}); err != nil {
			t.Fatal(err)
		}
	}
	sessions, err := NewReaderSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	bearer, err := app.GenerateReaderBearer()
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.Create(ReaderSession{
		SessionID: "sess-test", Nonce: strings.Repeat("n", 32), BindingID: "binding-test",
		Scopes: scopes, ExpiresAt: time.Now().UTC().Add(time.Hour),
	}, bearer); err != nil {
		t.Fatal(err)
	}
	return NewServerWithOptions(svc, root, ServerOptions{ReaderSessions: sessions}), bearer, root, sessions
}

func seedAPIOperation(t *testing.T, ctx context.Context, root, operationID, principalDigest, scopeDigest string) {
	t.Helper()
	digest, err := operation.CanonicalDigest(map[string]any{"title": "API operation fixture"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := operation.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if _, err := store.CreateAccepted(ctx, operation.CreateRequest{
		OperationID: operationID, IdempotencyKey: "idem-" + operationID,
		CapabilityID: "inbox.capture", BindingID: "rest.inbox.capture",
		PrincipalDigest: principalDigest, ScopeDigest: scopeDigest, RequestDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.StartApplying(ctx, operationID); err != nil {
		t.Fatal(err)
	}
}
