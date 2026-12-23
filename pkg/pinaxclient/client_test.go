package pinaxclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/api"
	"github.com/yeisme/pinax/internal/app"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := New(cfg)
	must(t, err)
	return c
}

func assertClientErr(t *testing.T, err error, code string) *Error {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) || (code != "" && ce.Code != code) {
		t.Fatalf("err = %#v, want code %q", err, code)
	}
	return ce
}

func writeTestProjection(t *testing.T, w http.ResponseWriter, command string, data any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	must(t, json.NewEncoder(w).Encode(map[string]any{"spec_version": ProjectionSpecVersion, "command": command, "status": "success", "data": data}))
}

func writeTestErrorProjection(t *testing.T, w http.ResponseWriter, command, code, message, hint string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	must(t, json.NewEncoder(w).Encode(map[string]any{"spec_version": ProjectionSpecVersion, "command": command, "status": "failed", "error": map[string]any{"code": code, "message": message, "hint": hint}}))
}

func newRealVaultServer(t *testing.T, initVault bool, files map[string]string, scopes ...string) (*httptest.Server, string, string, *api.ReaderSessionStore, *app.Service) {
	t.Helper()
	root, svc := t.TempDir(), app.NewService()
	if initVault {
		_, err := svc.InitVault(context.Background(), app.InitVaultRequest{VaultPath: root, Title: "Test Vault"})
		must(t, err)
	}
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		must(t, os.MkdirAll(filepath.Dir(full), 0o755))
		must(t, os.WriteFile(full, []byte(content), 0o644))
	}
	if len(files) > 0 {
		_, err := svc.IndexRefresh(context.Background(), app.IndexRefreshRequest{VaultPath: root})
		must(t, err)
	}
	sessions, err := api.NewReaderSessionStore()
	must(t, err)
	bearer, err := app.GenerateReaderBearer()
	must(t, err)
	must(t, sessions.Create(api.ReaderSession{SessionID: "sess-test", BindingID: "binding-client", Scopes: scopes, ExpiresAt: time.Now().UTC().Add(time.Hour)}, bearer))
	srv := httptest.NewServer(api.NewServerWithOptions(svc, root, api.ServerOptions{ReaderSessions: sessions}).Handler())
	t.Cleanup(srv.Close)
	return srv, bearer, root, sessions, svc
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientCoreEndpointsAndSync(t *testing.T) {
	t.Parallel()
	const opID = "op_01JTEST"
	var rpcSeen []RPCRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/manifest":
			writeTestProjection(t, w, "api.manifest", map[string]any{"manifest": Manifest{SchemaVersion: TransportManifestSchemaV1, Digest: "sha256:" + strings.Repeat("a", 64), Capabilities: []ManifestCapability{{ID: "note.read", Command: "note.show", RequestSchema: "pinax.note.read.request.v1", ResponseSchema: "pinax.projection.v1", Stability: "legacy"}}}})
		case "/v1/readiness":
			layers := map[string]Readiness{}
			for _, name := range ReadinessLayerNames() {
				layers[name] = Readiness{Status: "not_applicable", Maturity: "exploratory"}
			}
			layers["contract"] = Readiness{Status: "ready", Maturity: "first-support"}
			layers["production"] = Readiness{Status: "future_extension", Maturity: "exploratory"}
			writeTestProjection(t, w, "connection.readiness", map[string]any{"readiness": ConnectionReadiness{SchemaVersion: ConnectionReadinessSchemaV1, Overall: Readiness{Status: "future_overall", Maturity: "exploratory"}, Layers: layers}})
		case "/v1/operations/" + opID:
			writeTestProjection(t, w, "operation.show", map[string]any{"operation": Operation{SchemaVersion: OperationSchemaV1, OperationID: opID, CapabilityID: "inbox.capture", BindingID: "rest.inbox.capture", Status: "succeeded", ReplaySafe: true, CreatedAt: "2026-08-25T00:00:00Z", UpdatedAt: "2026-08-25T00:00:01Z", AcceptedAt: "2026-08-25T00:00:00Z"}})
		case "/v1/operations/op_bad":
			writeTestProjection(t, w, "operation.show", map[string]any{"operation": Operation{SchemaVersion: OperationSchemaV1, OperationID: "different", CapabilityID: "inbox.capture", Status: "succeeded"}})
		case "/v1/operations/" + opID + ":reconcile":
			writeTestProjection(t, w, "operation.reconcile", map[string]any{"operation": Operation{SchemaVersion: OperationSchemaV1, OperationID: opID, CapabilityID: "folder.rename", BindingID: "rest.folder.rename", Status: "reconcile_required", ReconcileRequired: true, RequiredAction: "inspect_and_reconcile", CreatedAt: "2026-08-25T00:00:00Z", UpdatedAt: "2026-08-25T00:00:01Z", AcceptedAt: "2026-08-25T00:00:00Z"}})
		case "/v1/rpc":
			var req RPCRequest
			must(t, json.NewDecoder(r.Body).Decode(&req))
			rpcSeen = append(rpcSeen, req)
			writeTestProjection(t, w, req.Method, map[string]any{"ok": true})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c, ctx := mustClient(t, Config{BaseURL: srv.URL}), context.Background()
	if m, err := c.Manifest(ctx); err != nil || m.SchemaVersion != TransportManifestSchemaV1 || len(m.Capabilities) != 1 {
		t.Fatalf("manifest=%#v err=%v", m, err)
	}
	if r, err := c.Readiness(ctx); err != nil || !r.Layers["contract"].IsReady() || r.Overall.StatusKnown() || r.Overall.IsReady() || r.Layers["production"].IsReady() {
		t.Fatalf("readiness=%#v err=%v", r, err)
	}
	if op, err := c.Operation(ctx, opID); err != nil || op.OperationID != opID {
		t.Fatalf("op=%#v err=%v", op, err)
	}
	if op, err := c.OperationGet(ctx, opID); err != nil || op.OperationID != opID {
		t.Fatalf("opGet=%#v err=%v", op, err)
	}
	if op, err := c.ReconcileOperation(ctx, opID); err != nil || !op.ReconcileRequired {
		t.Fatalf("reconcile=%#v err=%v", op, err)
	}
	if op, err := c.OperationReconcile(ctx, opID); err != nil || !op.ReconcileRequired {
		t.Fatalf("opReconcile=%#v err=%v", op, err)
	}
	_, err := c.Operation(ctx, "op_bad")
	if ce := assertClientErr(t, err, CodeUpstreamInvalidResponse); ce.OperationRef != "op_bad" || !ce.ReconcileRequired {
		t.Fatalf("malformed op=%#v", ce)
	}
	if p, err := c.CallRPC(ctx, RPCRequest{Method: "Pinax.Note.Read", Params: map[string]any{"ref": "note-1"}}); err != nil || p.Command != "Pinax.Note.Read" {
		t.Fatalf("rpc=%#v err=%v", p, err)
	}
	_, err = c.SyncStatus(ctx)
	must(t, err)
	_, err = c.SyncDiff(ctx, SyncRequest{ContentDiff: true})
	must(t, err)
	if len(rpcSeen) != 3 || rpcSeen[1].Method != "Pinax.Sync.Status" || rpcSeen[2].Method != "Pinax.Sync.Diff" || rpcSeen[2].Params["target"] != "capsa" {
		t.Fatalf("rpcSeen=%#v", rpcSeen)
	}
	id1, err := NewMutationIdentity()
	id2, err2 := NewMutationIdentity()
	if err != nil || err2 != nil || !operationIDPattern.MatchString(id1.OperationID) || id1.OperationID == id1.IdempotencyKey || id1 == id2 {
		t.Fatalf("identities %#v %#v", id1, id2)
	}
}

func TestClientSecurityLimitsAndTypedErrorRedaction(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://127.0.0.1:8080", "http://localhost:8080/", "http://[::1]:8080", "https://example.com/pinax"} {
		_, err := New(Config{BaseURL: raw})
		must(t, err)
	}
	for _, raw := range []string{"", "/rel", "file:///tmp/x", "http://example.com", "http://192.168.1.10:8080", "http://u:p@127.0.0.1:8080", "https://example.com?t=1", "https://example.com/a/../b"} {
		_, err := New(Config{BaseURL: raw, Token: "never-send"})
		assertClientErr(t, err, CodeInvalidConfig)
	}
	for _, d := range []time.Duration{-time.Second, maxClientTimeout + time.Second} {
		_, err := New(Config{BaseURL: "https://example.com", Timeout: d})
		assertClientErr(t, err, CodeInvalidConfig)
	}

	const secret = "pinax-secret-value"
	var redirectHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirectHits.Add(1) }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Mode") {
		case "redirect":
			http.Redirect(w, r, target.URL+"/v1/manifest", http.StatusTemporaryRedirect)
		case "large":
			_, _ = w.Write([]byte(strings.Repeat("x", 512)))
		case "slow":
			time.Sleep(80 * time.Millisecond)
			writeTestProjection(t, w, "api.manifest", map[string]any{})
		case "malformed":
			_, _ = w.Write([]byte(`{"status":"success","data":{"token":"do-not-copy"}}`))
		case "503":
			w.Header().Set("X-Request-ID", "req-123")
			w.WriteHeader(http.StatusServiceUnavailable)
			writeTestErrorProjection(t, w, "note.show", "owner_unavailable", "Owner is unavailable", "Retry later")
		}
	}))
	defer srv.Close()

	withMode := func(mode string, cfg Config) *Client {
		cfg.BaseURL = srv.URL
		cfg.HTTPClient = &http.Client{Timeout: cfg.Timeout, Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req.Header.Set("X-Mode", mode)
			return http.DefaultTransport.RoundTrip(req)
		})}
		cfg.Timeout = 0
		return mustClient(t, cfg)
	}
	_, err := withMode("redirect", Config{Token: secret}).Manifest(context.Background())
	assertClientErr(t, err, CodeRedirectRejected)
	if redirectHits.Load() != 0 {
		t.Fatal("redirect target was called")
	}
	_, err = withMode("large", Config{MaxResponseBytes: 128}).Manifest(context.Background())
	assertClientErr(t, err, CodeResponseTooLarge)
	_, err = withMode("slow", Config{Timeout: 10 * time.Millisecond}).Manifest(context.Background())
	if ce := assertClientErr(t, err, CodeRequestFailed); !ce.Retryable {
		t.Fatalf("timeout not retryable: %#v", ce)
	}
	_, err = withMode("malformed", Config{MaxRequestBytes: 32}).Manifest(context.Background())
	if ce := assertClientErr(t, err, CodeUpstreamInvalidResponse); strings.Contains(ce.Error(), "do-not-copy") {
		t.Fatalf("leaked malformed body: %s", ce)
	}
	_, err = withMode("malformed", Config{MaxRequestBytes: 32}).CallRPC(context.Background(), RPCRequest{Method: "Pinax.Test", Params: map[string]any{"large": strings.Repeat("x", 128)}})
	assertClientErr(t, err, CodeRequestInvalid)
	_, err = withMode("503", Config{Token: secret}).CallRPC(context.Background(), RPCRequest{Method: "Pinax.Note.Read", Params: map[string]any{"secret": secret}})
	ce := assertClientErr(t, err, "owner_unavailable")
	enc, _ := json.Marshal(ce)
	if !ce.Retryable || ce.RequestID != "req-123" || strings.Contains(string(enc)+ce.Error(), secret) {
		t.Fatalf("typed error=%#v", ce)
	}
}

func TestTokenFilePolicyAndRedaction(t *testing.T) {
	t.Parallel()
	secureFixture := func(contents string) string {
		dir := t.TempDir()
		_ = os.Chmod(dir, 0o700)
		p := filepath.Join(dir, "token")
		must(t, os.WriteFile(p, []byte(contents), 0o600))
		_ = os.Chmod(p, 0o600)
		return p
	}
	const secret = "pinax-owner-token-file-secret"
	tokenPath := secureFixture(secret + "\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Errorf("auth=%q", r.Header.Get("Authorization"))
		}
		writeTestProjection(t, w, "api.manifest", map[string]any{"manifest": Manifest{SchemaVersion: TransportManifestSchemaV1, Digest: "sha256:" + strings.Repeat("a", 64)}})
	}))
	defer srv.Close()
	_, err := mustClient(t, Config{BaseURL: srv.URL, TokenFile: tokenPath}).Manifest(context.Background())
	must(t, err)

	permissive := secureFixture("valid")
	_ = os.Chmod(permissive, 0o640)
	symlink := filepath.Join(t.TempDir(), "link")
	_ = os.Symlink(tokenPath, symlink)
	unsafeParent := filepath.Join(t.TempDir(), "shared")
	_ = os.Mkdir(unsafeParent, 0o770)
	_ = os.Chmod(unsafeParent, 0o770)
	unsafeAnc := filepath.Join(unsafeParent, "token")
	_ = os.WriteFile(unsafeAnc, []byte("valid"), 0o600)

	for _, tc := range []struct{ name, path, code string }{
		{"relative", filepath.Base(tokenPath), CodeTokenFileUnsafe},
		{"unclean", filepath.Dir(tokenPath) + "/./" + filepath.Base(tokenPath), CodeTokenFileUnsafe},
		{"dir", t.TempDir(), CodeTokenFileUnsafe},
		{"symlink", symlink, CodeTokenFileUnsafe},
		{"perm", permissive, CodeTokenFileUnsafe},
		{"unsafe-ancestor", unsafeAnc, CodeTokenFileUnsafe},
		{"too-large", secureFixture(strings.Repeat("x", int(maxTokenFileBytes)+1)), CodeTokenFileTooLarge},
		{"empty", secureFixture(" \n"), CodeTokenFileInvalid},
		{"multi", secureFixture("a b"), CodeTokenFileInvalid},
	} {
		_, err := LoadTokenFile(tc.path)
		ce := assertClientErr(t, err, tc.code)
		if filepath.IsAbs(tc.path) && strings.Contains(ce.Error(), tc.path) {
			t.Fatalf("leaked path: %s", ce)
		}
	}
	replacePath := secureFixture("first")
	_, err = loadTokenFile(replacePath, func(p string) (*os.File, error) {
		_ = os.Rename(p, p+".old")
		_ = os.WriteFile(p, []byte("second"), 0o600)
		return os.Open(p)
	})
	assertClientErr(t, err, CodeTokenFileUnsafe)

	_, err = New(Config{BaseURL: "https://example.com", Token: "inline", TokenFile: tokenPath})
	ce := assertClientErr(t, err, CodeInvalidConfig)
	enc, _ := json.Marshal(ce)
	if strings.Contains(ce.Error()+string(enc), secret) || strings.Contains(ce.Error()+string(enc), tokenPath) {
		t.Fatalf("leaked secret/path: %s", ce)
	}
}

func TestMutationRPCRecoveryAndTypedRemoteWrites(t *testing.T) {
	t.Parallel()
	makeOp := func(id, status string, retryable, replaySafe bool) Operation {
		return Operation{SchemaVersion: OperationSchemaV1, OperationID: id, CapabilityID: "inbox.capture", BindingID: "rpc.inbox.capture", Status: status, Retryable: retryable, ReplaySafe: replaySafe, ReconcileRequired: status == "applying" || status == "reconcile_required", Result: json.RawMessage(`{"path":"inbox/r.md"}`), ReceiptRef: "record:1", ResourceRef: "pinax://note/n1", CreatedAt: "2026-08-25T00:00:00Z", UpdatedAt: "2026-08-25T00:00:01Z", AcceptedAt: "2026-08-25T00:00:00Z"}
	}
	for _, mode := range []string{"hijack", "5xx-reconcile", "timeout", "not-replay-safe", "not-visible", "replay-safe"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			id := MutationIdentity{OperationID: "op_" + strings.ReplaceAll(mode, "-", "_"), IdempotencyKey: "idem_" + strings.ReplaceAll(mode, "-", "_")}
			req := RPCRequest{Method: "Pinax.Inbox.Capture", Params: map[string]any{"title": "r", "yes": true, "operation_id": id.OperationID, "idempotency_key": id.IdempotencyKey}}
			var mu sync.Mutex
			rpcN, statN, recN := 0, 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				switch r.URL.Path {
				case "/v1/rpc":
					rpcN++
					n := rpcN
					mu.Unlock()
					switch mode {
					case "hijack":
						if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
							_ = c.Close()
						}
					case "5xx-reconcile":
						w.WriteHeader(503)
						writeTestErrorProjection(t, w, "inbox.capture", "owner_unavailable", "err", "inspect")
					case "timeout":
						time.Sleep(35 * time.Millisecond)
						writeTestProjection(t, w, "inbox.capture", map[string]any{"operation_id": id.OperationID})
					case "replay-safe":
						if n == 1 {
							_, _ = w.Write([]byte("{"))
							return
						}
						writeTestProjection(t, w, "inbox.capture", map[string]any{"operation_id": id.OperationID})
					default:
						_, _ = w.Write([]byte("{"))
					}
				case "/v1/operations/" + id.OperationID:
					statN++
					mu.Unlock()
					switch mode {
					case "5xx-reconcile":
						writeTestProjection(t, w, "operation.show", map[string]any{"operation": makeOp(id.OperationID, "applying", false, false)})
					case "not-replay-safe":
						op := makeOp(id.OperationID, "failed", true, false)
						op.Error = &CommandError{Code: "apply_failed", Message: "unsafe"}
						writeTestProjection(t, w, "operation.show", map[string]any{"operation": op})
					case "not-visible":
						w.WriteHeader(404)
						writeTestErrorProjection(t, w, "operation.show", "operation_not_found", "missing", "check")
					case "replay-safe":
						writeTestProjection(t, w, "operation.show", map[string]any{"operation": makeOp(id.OperationID, "failed", true, true)})
					default:
						writeTestProjection(t, w, "operation.show", map[string]any{"operation": makeOp(id.OperationID, "succeeded", false, false)})
					}
				case "/v1/operations/" + id.OperationID + ":reconcile":
					recN++
					mu.Unlock()
					writeTestProjection(t, w, "operation.reconcile", map[string]any{"operation": makeOp(id.OperationID, "succeeded", false, false)})
				default:
					mu.Unlock()
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg := Config{BaseURL: srv.URL}
			if mode == "timeout" {
				cfg.HTTPClient = &http.Client{Timeout: 10 * time.Millisecond}
			}
			proj, err := mustClient(t, cfg).CallMutationRPC(context.Background(), req, id)
			mu.Lock()
			defer mu.Unlock()
			switch mode {
			case "hijack", "timeout":
				if err != nil || proj.Facts["operation_status"] != "succeeded" || rpcN != 1 || statN != 1 {
					t.Fatalf("proj=%#v err=%v", proj, err)
				}
			case "5xx-reconcile":
				if err != nil || proj.Facts["operation_status"] != "succeeded" || rpcN != 1 || recN != 1 {
					t.Fatalf("proj=%#v err=%v", proj, err)
				}
			case "not-replay-safe":
				if err == nil || proj.Error == nil || proj.Error.Code != "apply_failed" || rpcN != 1 {
					t.Fatalf("proj=%#v err=%v", proj, err)
				}
			case "not-visible":
				if ce := assertClientErr(t, err, CodeMutationOutcomeUnknown); ce.OperationRef != id.OperationID || !ce.ReconcileRequired || rpcN != 1 {
					t.Fatalf("err=%#v", ce)
				}
			case "replay-safe":
				if err != nil || proj.Command != "inbox.capture" || rpcN != 2 {
					t.Fatalf("proj=%#v err=%v rpc=%d", proj, err, rpcN)
				}
			}
		})
	}

	id := MutationIdentity{OperationID: "op_typed_write", IdempotencyKey: "idem_typed_write"}
	var seen []RPCRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, req)
		writeTestProjection(t, w, req.Method, map[string]any{"operation_id": id.OperationID})
	}))
	defer srv.Close()
	c := mustClient(t, Config{BaseURL: srv.URL})
	_, err := c.InboxCapture(context.Background(), InboxCaptureRequest{Title: "Idea", Body: "body", Yes: true}, id)
	must(t, err)
	_, err = c.FolderRename(context.Background(), FolderRenameRequest{Path: "notes/old", TargetPath: "notes/new", ExpectedRevision: "sha256:rev", Yes: true}, id)
	must(t, err)
	if len(seen) != 2 || seen[0].Method != "Pinax.Inbox.Capture" || seen[1].Method != "Pinax.Folder.Rename" || seen[1].Params["expected_revision"] != "sha256:rev" {
		t.Fatalf("typed writes=%#v", seen)
	}
}
