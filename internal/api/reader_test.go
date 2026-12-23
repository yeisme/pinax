package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/pkg/localsession"
)

func TestReaderEndpointsNavigationRichComposedAndScopes(t *testing.T) {
	t.Parallel()
	rawRich := "---\nschema_version: pinax.note.v1\nnote_id: note_rich\ntitle: Rich\nstatus: active\ntags:\n  - alpha\n---\n\n# Heading\n\n```math\nx+y\n```\n\nAlpha zq-reader-marker links [[note_beta]].\n"
	richSum := sha256.Sum256([]byte(rawRich))
	richRev := "sha256:" + hex.EncodeToString(richSum[:])
	rawComp := "---\nschema_version: pinax.note.v1\nnote_id: note_comp\ntitle: Comp\nstatus: active\n---\n\n![[note_beta]]\n"
	compSum := sha256.Sum256([]byte(rawComp))
	compRev := "sha256:" + hex.EncodeToString(compSum[:])

	files := map[string]string{
		"notes/rich.md":       rawRich,
		"notes/comp.md":       rawComp,
		"notes/beta.md":       "---\nschema_version: pinax.note.v1\nnote_id: note_beta\ntitle: Beta\nstatus: active\n---\n\nBeta body.\n",
		"daily/2026-08-20.md": "---\nschema_version: pinax.note.v1\nnote_id: daily_1\ntitle: Day\nkind: daily\nstatus: active\n---\n\n# Day\n\nDaily text.\n",
	}
	srv, bearer, _, sessions := newSessionServer(t, false, files, app.ReaderScopeMetadata, app.ReaderScopeBody, app.ReaderScopeRelations)
	h := srv.Handler()

	// Core reader endpoints: source, notes, search (with DSL), document, meta, links, export + range, tags, graph, daily, rich, composed.
	for _, tc := range []struct {
		name, path, wantSub string
	}{
		{"source", "/v1/reader/source", `"binding_id":"binding-test"`},
		{"notes", "/v1/reader/notes?limit=10", `"note_rich"`},
		{"search", "/v1/reader/search?q=zq-reader-marker", `"note_rich"`},
		{"search-dsl", "/v1/reader/search?q=Heading&tag=alpha", `"note_rich"`},
		{"document", "/v1/reader/notes/note_rich/document?node_profile=editor", `"Heading"`},
		{"meta", "/v1/reader/notes/note_rich/meta?revision=" + richRev, `"outgoing_count":1`},
		{"links", "/v1/reader/notes/note_rich/links?direction=outgoing&revision=" + richRev, `"note_beta"`},
		{"tags", "/v1/reader/tags", `"alpha"`},
		{"graph", "/v1/reader/graph?mode=source", `"note_beta"`},
		{"daily", "/v1/reader/journals/daily?date=2026-08-20&timezone=UTC", `"daily_1"`},
		{"rich", "/v1/reader/notes/note_rich/rich-document?revision=" + richRev, `"math"`},
		{"composed", "/v1/reader/notes/note_comp/composed-document?revision=" + compRev, `"embed-1"`},
	} {
		r := doHTTP(t, h, "GET", tc.path, bearer, "")
		if r.Code != 200 || !strings.Contains(r.Body.String(), tc.wantSub) || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("%s: code=%d cc=%q body=%s", tc.name, r.Code, r.Header().Get("Cache-Control"), r.Body.String())
		}
	}

	// Source export & ranged byte window.
	betaSum := sha256.Sum256([]byte(files["notes/beta.md"]))
	betaRev := "sha256:" + hex.EncodeToString(betaSum[:])
	expR := doHTTP(t, h, "GET", "/v1/reader/notes/note_beta/source?revision="+betaRev, bearer, "", [2]string{"Range", "bytes=0-3"})
	if expR.Code != http.StatusPartialContent || expR.Body.String() != "Beta" {
		t.Fatalf("ranged export=%d %q", expR.Code, expR.Body.String())
	}

	// Daily document route contract.
	dailyEnv := decodeJSONMap(t, doHTTP(t, h, "GET", "/v1/reader/journals/daily?date=2026-08-20&timezone=UTC", bearer, "").Body.Bytes())
	dailyRev := dailyEnv["data"].(map[string]any)["note"].(map[string]any)["revision"].(string)
	dq := url.Values{"date": {"2026-08-20"}, "timezone": {"UTC"}, "object_id": {"daily_1"}, "revision": {dailyRev}}.Encode()
	if r := doHTTP(t, h, "GET", "/v1/reader/journals/daily/document?"+dq, bearer, ""); r.Code != 200 {
		t.Fatalf("daily document=%d %s", r.Code, r.Body.String())
	}

	// Auth & scope enforcement: anonymous 401, metadata-only 403 on body, revoked 401.
	if r := doHTTP(t, h, "GET", "/v1/reader/source", "", ""); r.Code != 401 {
		t.Fatalf("anonymous=%d want 401", r.Code)
	}
	metaOnlyTok, _ := app.GenerateReaderBearer()
	_ = sessions.Create(ReaderSession{SessionID: "meta-only", BindingID: "b", Scopes: []string{app.ReaderScopeMetadata}, ExpiresAt: time.Now().UTC().Add(time.Hour)}, metaOnlyTok)
	if r := doHTTP(t, h, "GET", "/v1/reader/notes/note_rich/document", metaOnlyTok, ""); r.Code != 403 || !strings.Contains(r.Body.String(), "insufficient_scope") {
		t.Fatalf("meta-only doc=%d %s", r.Code, r.Body.String())
	}
	sessions.Revoke("sess-test")
	if r := doHTTP(t, h, "GET", "/v1/reader/source", bearer, ""); r.Code != 401 {
		t.Fatalf("revoked=%d want 401", r.Code)
	}
}

func TestReaderSessionBootstrapLifecycleAndRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	makeFrame := func(root string, readonly bool, scopes ...string) string {
		sc, _ := json.Marshal(scopes)
		vr, _ := json.Marshal(root)
		ro := "true"
		if !readonly {
			ro = "false"
		}
		return `{"schema_version":"pinax.local_session.bootstrap.v1alpha1","session_nonce":"nonce-0123456789abcdef","bearer":"3q2-7AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","binding_id":"binding-sess","vault_root":` + string(vr) + `,"scopes":` + string(sc) + `,"readonly":` + ro + `}`
	}

	// Bootstrap validation: valid reader, writer, mixed; invalid frames rejected.
	for _, valid := range []string{
		makeFrame("/tmp/v", true, app.ReaderScopeMetadata),
		makeFrame("/tmp/v", false, app.WriterScopeCapture),
		makeFrame("/tmp/v", false, app.ReaderScopeBody, app.WriterScopeEditor),
	} {
		if _, err := ReadSessionBootstrap(strings.NewReader(valid)); err != nil {
			t.Fatalf("valid frame rejected: %v", err)
		}
	}
	for _, bad := range []string{
		"",
		`{"schema_version":"pinax.local_session.bootstrap.v2","session_nonce":"nonce-0123456789abcdef","bearer":"3q2-7AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","binding_id":"b","vault_root":"/v","scopes":["reader.metadata"],"readonly":true}`,
		makeFrame("/v", false, app.ReaderScopeMetadata),
		makeFrame("/v", true, app.WriterScopeCapture),
		makeFrame("/v", true, "reader.write"),
		makeFrame("/v", true),
		makeFrame("/v", true, app.ReaderScopeMetadata) + " trailing",
	} {
		if _, err := ReadSessionBootstrap(strings.NewReader(bad)); err == nil {
			t.Fatalf("bad frame accepted: %s", bad)
		}
	}

	// Supervised session lifecycle: ready event redacts bearer, serves reader, drains on stdin EOF.
	root := t.TempDir()
	writeAPIFixture(t, filepath.Join(root, "notes", "a.md"), "---\nschema_version: pinax.note.v1\nnote_id: note_a\ntitle: A\nstatus: active\n---\n\nBody.\n")
	_, _ = app.NewService().IndexRefresh(ctx, app.IndexRefreshRequest{VaultPath: root})
	frame := makeFrame(root, true, app.ReaderScopeMetadata, app.ReaderScopeBody)
	outR, outW, _ := os.Pipe()
	inR, inW, _ := os.Pipe()
	go func() { _, _ = inW.Write([]byte(frame + "\n")) }()
	parsed, err := ReadSessionBootstrap(inR)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- ServeSupervisedSession(ctx, ServeSupervisedSessionOptions{Service: app.NewService(), Frame: parsed, Stdin: inR, Stdout: outW, Stderr: io.Discard})
	}()
	sc := bufio.NewScanner(outR)
	if !sc.Scan() {
		t.Fatalf("no ready event: %v", sc.Err())
	}
	var ready SessionEvent
	if err := json.Unmarshal([]byte(sc.Text()), &ready); err != nil || ready.Type != "ready" || strings.Contains(sc.Text(), parsed.Bearer) {
		t.Fatalf("ready event=%q err=%v", sc.Text(), err)
	}
	req, _ := http.NewRequest("GET", ready.Address+"/v1/reader/source", nil)
	req.Header.Set("Authorization", "Bearer "+parsed.Bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("supervised GET=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()
	_ = inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("supervised shutdown err=%v", err)
	}
	_ = outR.Close()
	_ = outW.Close()

	// Reader recovery handshake & HTTP lookup.
	rSrv, rTok, rRoot, rSess := newSessionServer(t, false, nil, app.ReaderScopeMetadata)
	ledger, err := operation.Open(rRoot)
	if err != nil {
		t.Fatal(err)
	}
	opReq := operation.CreateRequest{OperationID: "op-rec-1", IdempotencyKey: "key-rec-1", CapabilityID: "writer.daily.edit", BindingID: "rest.writer.daily.edit", PrincipalDigest: operation.IdentityDigest("old"), ScopeDigest: operation.IdentityDigest("old-s"), RequestDigest: operation.IdentityDigest("req")}
	_, _ = ledger.CreateAccepted(ctx, opReq)
	_ = ledger.Close()
	if r := doHTTP(t, rSrv.Handler(), "GET", "/v1/reader/recovery/operation?operation_id=op-rec-1", rTok, ""); r.Code != 403 {
		t.Fatalf("unapproved recovery=%d want 403", r.Code)
	}
	binding, err := rSess.PrepareRecovery("sess-test", rRoot)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	grantRaw, _ := json.Marshal(localsession.RecoveryLookupGrant{SchemaVersion: localsession.RecoveryGrantVersion, SessionNonce: binding.SessionNonce, BindingID: binding.BindingID, VaultIdentityDigest: binding.VaultIdentityDigest, OperationID: opReq.OperationID, CapabilityID: opReq.CapabilityID, OperationBindingID: opReq.BindingID, PrincipalDigest: opReq.PrincipalDigest, ScopeDigest: opReq.ScopeDigest, RequestDigest: opReq.RequestDigest, Action: "lookup", IssuedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano)})
	if err := rSess.AuthorizeRecovery("sess-test", grantRaw); err != nil {
		t.Fatal(err)
	}
	if r := doHTTP(t, rSrv.Handler(), "GET", "/v1/reader/recovery/operation?operation_id=op-rec-1", rTok, ""); r.Code != 200 || !strings.Contains(r.Body.String(), `"status":"accepted"`) {
		t.Fatalf("approved recovery=%d %s", r.Code, r.Body.String())
	}
}

func TestReaderSessionBootstrapDeadline(t *testing.T) {
	orig := sessionBootstrapDeadline
	sessionBootstrapDeadline = 40 * time.Millisecond
	defer func() { sessionBootstrapDeadline = orig }()
	blocked, _ := io.Pipe()
	if _, err := ReadSessionBootstrapWithDeadline(context.Background(), blocked); err == nil || !strings.Contains(err.Error(), "did not arrive") {
		t.Fatalf("deadline err=%v", err)
	}
}
