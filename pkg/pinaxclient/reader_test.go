package pinaxclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/api"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
	"github.com/yeisme/pinax/pkg/localsession"
)

var readerBaseNotes = map[string]string{
	"notes/alpha.md": "---\nschema_version: pinax.note.v1\nnote_id: note_alpha\ntitle: Alpha\nstatus: active\nupdated_at: 2026-09-10T10:00:00+00:00\n---\n\n# Heading\n\nAlpha body zq-client-marker.\n\nLinks [[note_beta]].\n",
	"notes/beta.md":  "---\nschema_version: pinax.note.v1\nnote_id: note_beta\ntitle: Beta\nstatus: active\n---\n\nBeta body.\n",
	"notes/win.md":   "---\nschema_version: pinax.note.v1\nnote_id: note_win\ntitle: Win\nstatus: active\n---\n\n0123456789",
}

func TestReaderCoreMetaRangeAndStaleState(t *testing.T) {
	t.Parallel()
	srv, bearer, root, _, _ := newRealVaultServer(t, false, readerBaseNotes, app.ReaderScopeMetadata, app.ReaderScopeBody, app.ReaderScopeRelations)
	c, ctx := mustClient(t, Config{BaseURL: srv.URL, Token: bearer, MaxResponseBytes: 2 << 20}), context.Background()

	src, err := c.ReaderSource(ctx)
	if err != nil || src.SchemaVersion != ReaderSourceSchemaV1Alpha1 || src.Limits.ListMaxLimit != 200 {
		t.Fatalf("source=%#v err=%v", src, err)
	}
	manifest, err := c.Manifest(ctx)
	must(t, err)
	readerCaps := 0
	for _, cap := range manifest.Capabilities {
		if strings.HasPrefix(cap.ID, "reader.") && len(cap.AvailableSurfaces) == 1 && cap.AvailableSurfaces[0] == "rest" {
			readerCaps++
		}
	}
	if readerCaps != 15 {
		t.Fatalf("reader REST caps=%d want 15", readerCaps)
	}
	notes, err := c.ReaderNotes(ctx, ReaderPageQuery{Limit: 10})
	if err != nil || len(notes.Items) != 3 || notes.IndexState.Status != "ready" {
		t.Fatalf("notes=%#v err=%v", notes, err)
	}
	var alpha, win ReaderNoteCard
	for _, it := range notes.Items {
		if it.ObjectID == "note_alpha" {
			alpha = it
		}
		if it.ObjectID == "note_win" {
			win = it
		}
	}
	if sr, err := c.ReaderSearch(ctx, "zq-client-marker", ReaderPageQuery{}); err != nil || len(sr.Items) != 1 {
		t.Fatalf("search=%#v err=%v", sr, err)
	}
	doc, err := c.ReaderDocument(ctx, ReaderDocumentRequest{ObjectID: "note_alpha", NodeProfile: "editor"})
	if err != nil || len(doc.Outline) != 1 || doc.Outline[0].PositionRatio == nil {
		t.Fatalf("doc=%#v err=%v", doc, err)
	}
	meta, err := c.ReaderMeta(ctx, "note_alpha", doc.Revision)
	if err != nil || doc.Stats == nil || *doc.Stats != meta.Stats || meta.OutgoingCount != 1 {
		t.Fatalf("meta=%#v err=%v", meta, err)
	}
	if _, err := c.ReaderMeta(ctx, "../alpha", ""); err == nil {
		t.Fatal("invalid meta ID accepted")
	}
	if links, err := c.ReaderLinks(ctx, "note_alpha", alpha.Revision, "outgoing", ReaderPageQuery{}); err != nil || len(links.Items) != 1 {
		t.Fatalf("links=%#v err=%v", links, err)
	}
	desc, body, err := c.ReaderSourceExport(ctx, "note_alpha", alpha.Revision)
	if err != nil || !strings.Contains(string(body), "zq-client-marker") || !strings.HasPrefix(desc.MediaType, "text/markdown") {
		t.Fatalf("export=%q err=%v", body, err)
	}
	_, err = c.ReaderDocument(ctx, ReaderDocumentRequest{ObjectID: "note_missing"})
	assertClientErr(t, err, "reader_object_not_found")

	d0, b0, err := c.ReaderSourceExportRange(ctx, "note_win", win.Revision, ReaderByteRange{Start: 0, End: 0, Set: true})
	fullDigest := sha256.Sum256([]byte("0123456789"))
	if err != nil || string(b0) != "0" || d0.SizeBytes != 10 || d0.Digest != "sha256:"+hex.EncodeToString(fullDigest[:]) {
		t.Fatalf("window0=%q desc=%#v err=%v", b0, d0, err)
	}
	for _, bad := range []ReaderByteRange{{Start: -1, End: 10, Set: true}, {Start: 10, End: 5, Set: true}} {
		_, _, err := c.ReaderSourceExportRange(ctx, "note_win", win.Revision, bad)
		assertClientErr(t, err, "request_invalid")
	}
	must(t, os.WriteFile(filepath.Join(root, "notes", "beta.md"), []byte("---\nschema_version: pinax.note.v1\nnote_id: note_beta\ntitle: Beta\nstatus: active\n---\n\nEdited.\n"), 0o644))
	if stale, err := c.ReaderNotes(ctx, ReaderPageQuery{}); err != nil || stale.IndexState.Status != "stale" {
		t.Fatalf("stale=%#v err=%v", stale, err)
	}

	metaSrv, metaTok, _, _, _ := newRealVaultServer(t, false, readerBaseNotes, app.ReaderScopeMetadata)
	_, err = mustClient(t, Config{BaseURL: metaSrv.URL, Token: metaTok}).ReaderSearch(ctx, "x", ReaderPageQuery{})
	assertClientErr(t, err, "insufficient_scope")
}

func TestReaderErrorsFencesAnd413Recovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/reader/source":
			writeTestProjection(t, w, "reader.source", map[string]any{"source": map[string]any{"schema_version": "pinax.reader.source.v999", "session_id": "s", "binding_id": "b", "display_name": "n", "capabilities": []string{}, "limits": map[string]any{}, "index_state": map[string]any{"status": "fresh"}, "observed_at": "2026-10-01T00:00:00Z"}})
		case "/v1/reader/notes/o/document":
			writeTestProjection(t, w, "reader.document", map[string]any{"document": map[string]any{
				"schema_version": ReaderDocumentSchemaV1Alpha1, "object_id": "o", "revision": "r", "current_revision": "r", "uri": "u",
				"nodes": []any{
					map[string]any{"type": "fence", "anchor": "f-1", "fence": "pinax-graph", "payload": map[string]any{"row_count": 3}},
					map[string]any{"type": "fence_failed", "anchor": "f-2", "fence": "pinax-timeline", "error_code": "timeline_unavailable", "next_action": "cmd"},
				},
				"outline": []any{}, "complete": true, "content_bytes": 1, "observed_at": "2026-10-02T00:00:00Z",
			}})
		}
	}))
	defer mockSrv.Close()
	mc := mustClient(t, Config{BaseURL: mockSrv.URL, Token: "t"})
	_, err := mc.ReaderSource(ctx)
	assertClientErr(t, err, CodeUpstreamInvalidResponse)
	if page, err := mc.ReaderDocument(ctx, ReaderDocumentRequest{ObjectID: "o"}); err != nil || len(page.Nodes) != 2 || page.Nodes[1].ErrorCode != "timeline_unavailable" {
		t.Fatalf("fence page=%#v err=%v", page, err)
	}

	floodRaw := "---\nschema_version: pinax.note.v1\nnote_id: note_flood\ntitle: Flood\nstatus: active\n---\n\n" + strings.Repeat("- item\n", 70000)
	bigBody := strings.Repeat("abcdefgh", 1100000)
	srv, bearer, root, _, svc := newRealVaultServer(t, true, map[string]string{
		"notes/huge.md":  "---\nschema_version: pinax.note.v1\nnote_id: note_huge\ntitle: Huge\nstatus: active\n---\n\n" + bigBody,
		"notes/flood.md": floodRaw,
	}, app.ReaderScopeMetadata, app.ReaderScopeBody)
	c := mustClient(t, Config{BaseURL: srv.URL, Token: bearer, MaxResponseBytes: 2 << 20})

	_, err = c.ReaderDocument(ctx, ReaderDocumentRequest{ObjectID: "note_huge"})
	ce := assertClientErr(t, err, "document_too_large")
	rev := ce.Facts["revision"]
	_, _, err = c.ReaderSourceExport(ctx, "note_huge", rev)
	assertClientErr(t, err, "reader_range_invalid")
	desc, chunk, err := c.ReaderSourceExportRange(ctx, "note_huge", rev, ReaderByteRange{Start: 0, End: 4095, Set: true})
	if err != nil || len(chunk) != 4096 || !strings.Contains(desc.ContentRange, fmt.Sprintf("/%d", len(bigBody))) {
		t.Fatalf("ranged recovery=%d %q err=%v", len(chunk), desc.ContentRange, err)
	}

	floodSum := sha256.Sum256([]byte(floodRaw))
	pinnedRev := "sha256:" + hex.EncodeToString(floodSum[:])
	_, err = svc.VersionSnapshot(ctx, app.SnapshotRequest{VaultPath: root, Message: "flood"})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(root, "notes", "flood.md"), []byte("---\nschema_version: pinax.note.v1\nnote_id: note_flood\ntitle: Flood2\nstatus: active\n---\n\ntiny"), 0o644))
	_, err = svc.IndexRefresh(ctx, app.IndexRefreshRequest{VaultPath: root})
	must(t, err)
	_, err = c.ReaderDocument(ctx, ReaderDocumentRequest{ObjectID: "note_flood", Revision: pinnedRev})
	assertClientErr(t, err, "document_budget_exceeded")
	_, firstChunk, err := c.ReaderSourceExportRange(ctx, "note_flood", pinnedRev, ReaderByteRange{Start: 0, End: 1023, Set: true})
	if err != nil || !strings.HasPrefix(string(firstChunk), "- item\n") || strings.Contains(string(firstChunk), "tiny") {
		t.Fatalf("pinned export failed: %v", err)
	}
}

func TestReaderNavigationDailyRichComposedAndRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	writeNote := func(root, id, body string) string {
		raw := "---\nschema_version: pinax.note.v1\nnote_id: " + id + "\ntitle: " + id + "\n---\n\n" + body
		p := filepath.Join(root, "notes", id+".md")
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte(raw), 0o600)
		sum := sha256.Sum256([]byte(raw))
		return "sha256:" + hex.EncodeToString(sum[:])
	}

	dailyContent := "---\nschema_version: pinax.note.v1\nnote_id: daily-http\ntitle: Day\nkind: daily\nstatus: active\n---\n\n# Heading\n\n" + strings.Repeat("Synthetic daily paragraph.\n\n", 15000)
	srv, bearer, root, sessions, svc := newRealVaultServer(t, false, map[string]string{
		"notes/alpha.md":      readerBaseNotes["notes/alpha.md"],
		"notes/beta.md":       readerBaseNotes["notes/beta.md"],
		"daily/2026-08-20.md": dailyContent,
	}, app.ReaderScopeMetadata, app.ReaderScopeBody, app.ReaderScopeRelations)
	richRev := writeNote(root, "note_rich", "```math\nx+y\n```\n\n"+strings.Repeat("paragraph\n\n", 650)+"> [!note]+ Title\n> Context\n\n$$\n\\frac{a_1}{b_2}\n$$\n")
	compRev := writeNote(root, "note_comp", "![[note_child]]\n")
	writeNote(root, "note_child", strings.Repeat("child\n\n", 650)+"![[note_leaf]]\n\n![[note_comp]]\n")
	writeNote(root, "note_leaf", "```math\nx+y\n```\n\n![[note_four]]\n")
	c := mustClient(t, Config{BaseURL: srv.URL, Token: bearer})

	// Tags, Graph, Daily + Daily Document pagination & HTTP contract.
	if tags, err := c.ReaderTags(ctx, 1, ""); err != nil || !tags.Coverage.PageComplete {
		t.Fatalf("tags=%#v err=%v", tags, err)
	}
	graph, err := c.ReaderGraph(ctx, ReaderGraphRequest{Mode: "source", Limit: 2})
	if err != nil || len(graph.Edges) != 1 {
		t.Fatalf("graph=%#v err=%v", graph, err)
	}
	daily, err := c.ReaderDaily(ctx, "2026-08-20", "UTC")
	if err != nil || daily.Note == nil {
		t.Fatalf("daily=%#v err=%v", daily, err)
	}
	dReq := ReaderDailyDocumentRequest{Date: "2026-08-20", Timezone: "UTC", Document: ReaderDocumentRequest{ObjectID: daily.Note.ObjectID, Revision: daily.Note.Revision}}
	dp1, err := c.ReaderDailyDocument(ctx, dReq)
	if err != nil || dp1.NextCursor == "" {
		t.Fatalf("daily doc p1 err=%v", err)
	}
	dReq.Document.Cursor = dp1.NextCursor
	if dp2, err := c.ReaderDailyDocument(ctx, dReq); err != nil || len(dp2.Nodes) == 0 {
		t.Fatalf("daily doc p2 err=%v", err)
	}
	q := url.Values{"date": {"2026-08-20"}, "timezone": {"UTC"}, "object_id": {daily.Note.ObjectID}, "revision": {daily.Note.Revision}}.Encode()
	for _, tc := range []struct {
		m, s, tok string
		want      int
	}{{"GET", "", bearer, 200}, {"GET", "", "", 401}, {"POST", "", bearer, 405}, {"GET", "&allow_system=true", bearer, 400}} {
		req, _ := http.NewRequest(tc.m, srv.URL+"/v1/reader/journals/daily/document?"+q+tc.s, nil)
		if tc.tok != "" {
			req.Header.Set("Authorization", "Bearer "+tc.tok)
		}
		resp, err := srv.Client().Do(req)
		must(t, err)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("daily http %s %s=%d want %d", tc.m, tc.s, resp.StatusCode, tc.want)
		}
	}

	// Rich & Composed document pagination, cursor domain isolation, pinned snapshot, stale target.
	rReq := ReaderDocumentRequest{ObjectID: "note_rich", Revision: richRev}
	rp1, err := c.ReaderRichDocument(ctx, rReq)
	if err != nil || rp1.Document.NextCursor == "" {
		t.Fatalf("rich p1 err=%v", err)
	}
	rReq.Cursor = rp1.Document.NextCursor
	if rp2, err := c.ReaderRichDocument(ctx, rReq); err != nil || !rp2.Document.Complete || len(rp2.Annotations) != 2 {
		t.Fatalf("rich p2 err=%v", err)
	}
	if _, err := c.ReaderDocument(ctx, rReq); err == nil {
		t.Fatal("rich cursor crossed domain")
	}
	_, err = svc.VersionSnapshot(ctx, app.SnapshotRequest{VaultPath: root, Message: "rich"})
	must(t, err)
	writeNote(root, "note_rich", "```math\nnew\n```\n")
	rReq.Cursor, rReq.Anchor = "", rp1.Annotations[0].Anchor
	if pinned, err := c.ReaderRichDocument(ctx, rReq); err != nil || pinned.Annotations[0].Source != "x+y\n" {
		t.Fatalf("rich pinned err=%v", err)
	}

	cReq := ReaderDocumentRequest{ObjectID: "note_comp", Revision: compRev}
	cp1, err := c.ReaderComposedDocument(ctx, cReq)
	if err != nil || cp1.RichDocument.Document.NextCursor == "" {
		t.Fatalf("comp p1 err=%v", err)
	}
	cReq.Cursor = cp1.RichDocument.Document.NextCursor
	if cp2, err := c.ReaderComposedDocument(ctx, cReq); err != nil || !cp2.RichDocument.Document.Complete || len(cp2.Embeds) != 4 {
		t.Fatalf("comp p2 err=%v", err)
	}
	if _, err := c.ReaderRichDocument(ctx, cReq); err == nil {
		t.Fatal("composed cursor crossed domain")
	}
	writeNote(root, "note_child", "changed")
	if _, err := c.ReaderComposedDocument(ctx, cReq); err == nil {
		t.Fatal("stale composed target accepted")
	}

	// Session recovery lookup over real HTTP.
	ledger, err := operation.Open(root)
	must(t, err)
	opReq := operation.CreateRequest{OperationID: "op-sdk", IdempotencyKey: "key-sdk", CapabilityID: "writer.daily.edit", BindingID: "rest.writer.daily.edit", PrincipalDigest: operation.IdentityDigest("old"), ScopeDigest: operation.IdentityDigest("old-s"), RequestDigest: operation.IdentityDigest("req")}
	_, err = ledger.CreateAccepted(ctx, opReq)
	must(t, err)
	_ = ledger.Close()
	recTok := strings.Repeat("b", 64)
	_ = sessions.Create(api.ReaderSession{SessionID: "rec-sess", Nonce: strings.Repeat("n", 32), BindingID: "binding", Scopes: []string{"reader.metadata"}}, recTok)
	binding, err := sessions.PrepareRecovery("rec-sess", root)
	must(t, err)
	rc := mustClient(t, Config{BaseURL: srv.URL, Token: recTok})
	handle := ReaderRecoveryHandle{OperationID: opReq.OperationID, CapabilityID: opReq.CapabilityID, BindingID: opReq.BindingID, RequestDigest: opReq.RequestDigest}
	if _, err := rc.ReaderRecoveryLookup(ctx, handle); err == nil {
		t.Fatal("unapproved recovery succeeded")
	}
	now := time.Now().UTC()
	grantRaw, _ := json.Marshal(localsession.RecoveryLookupGrant{SchemaVersion: localsession.RecoveryGrantVersion, SessionNonce: binding.SessionNonce, BindingID: binding.BindingID, VaultIdentityDigest: binding.VaultIdentityDigest, OperationID: opReq.OperationID, CapabilityID: opReq.CapabilityID, OperationBindingID: opReq.BindingID, PrincipalDigest: opReq.PrincipalDigest, ScopeDigest: opReq.ScopeDigest, RequestDigest: opReq.RequestDigest, Action: "lookup", IssuedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano)})
	must(t, sessions.AuthorizeRecovery("rec-sess", grantRaw))
	if v, err := rc.ReaderRecoveryLookup(ctx, handle); err != nil || v.Status != "accepted" {
		t.Fatalf("recovery accepted=%#v err=%v", v, err)
	}
	sessions.Revoke("rec-sess")
	if _, err := rc.ReaderRecoveryLookup(ctx, handle); err == nil {
		t.Fatal("revoked recovery accepted")
	}

	// Local input validation & unsafe response rejection (rich, composed, recovery).
	var badCalls atomic.Int32
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { badCalls.Add(1); w.WriteHeader(500) }))
	defer badSrv.Close()
	lc := mustClient(t, Config{BaseURL: badSrv.URL, Token: "t"})
	if _, err := lc.ReaderTags(ctx, -1, ""); err == nil {
		t.Fatal("bad limit accepted")
	}
	if _, err := lc.ReaderGraph(ctx, ReaderGraphRequest{Mode: "wrong"}); err == nil {
		t.Fatal("bad graph accepted")
	}
	if _, err := lc.ReaderDaily(ctx, "not-a-date", "UTC"); err == nil || badCalls.Load() != 0 {
		t.Fatal("invalid request reached transport")
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, mode := range []string{"valid", "wrong-op", "extra", "503"} {
		stamp := "2026-10-06T00:00:00Z"
		v := Operation{SchemaVersion: OperationSchemaV1, OperationID: "op-1", CapabilityID: "writer.daily.edit", BindingID: "rest.writer.daily.edit", RequestDigest: digest, Status: "accepted", CreatedAt: stamp, UpdatedAt: stamp, AcceptedAt: stamp}
		h := ReaderRecoveryHandle{OperationID: v.OperationID, CapabilityID: v.CapabilityID, BindingID: v.BindingID, RequestDigest: digest}
		if mode == "wrong-op" {
			v.OperationID = "other"
		}
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mode == "503" {
				w.WriteHeader(503)
				return
			}
			raw, _ := json.Marshal(v)
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			if mode == "extra" {
				m["principal_digest"] = "private"
			}
			p := domain.NewProjection("reader.recovery.lookup", "ok")
			p.Data = m
			_ = json.NewEncoder(w).Encode(p)
		}))
		_, err := mustClient(t, Config{BaseURL: s.URL, Token: "t"}).ReaderRecoveryLookup(ctx, h)
		s.Close()
		if (err == nil) != (mode == "valid") {
			t.Fatalf("recovery mode=%s err=%v", mode, err)
		}
	}
	// Unsafe rich/composed provenance rejection.
	for _, mode := range []string{"valid", "missing-origin", "depth", "extra"} {
		rich := ReaderRichDocumentPage{SchemaVersion: catalogschema.ReaderRichDocumentV1Alpha1, Document: ReaderDocumentPage{SchemaVersion: ReaderDocumentSchemaV1Alpha1, ObjectID: "note_rich", Revision: digest, CurrentRevision: digest, URI: "pinax://note/note_rich?v=" + digest, Nodes: []ReaderDocumentNode{{Type: "code", Anchor: "e1", Language: "math", Text: "x"}}, Outline: []ReaderOutlineEntry{}, Complete: true, ContentBytes: 1, ObservedAt: "2026-10-06T00:00:00Z"}, Annotations: []ReaderRichAnnotation{{Anchor: "e1", PageAnchors: []string{"e1"}, Kind: "math", Source: "x"}}}
		comp := ReaderComposedDocumentPage{SchemaVersion: catalogschema.ReaderComposedDocumentV1Alpha1, RichDocument: rich, Embeds: []ReaderEmbed{{EmbedID: "embed-1", SourceAnchor: "b1", PageAnchors: []string{"e1"}, Depth: 1, Status: "expanded", Target: &ReaderEmbedTarget{ObjectID: "note_child", Revision: digest}}}, Origins: []ReaderNodeOrigin{{PageAnchor: "e1", EmbedID: "embed-1", SourceAnchor: "c1"}}}
		switch mode {
		case "missing-origin":
			comp.Origins = nil
		case "depth":
			comp.Embeds[0].Depth = 2
		}
		raw, _ := json.Marshal(comp)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if mode == "extra" {
			m["execute"] = true
		}
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeTestProjection(t, w, "reader.composed_document", m) }))
		_, err := mustClient(t, Config{BaseURL: s.URL, Token: "t"}).ReaderComposedDocument(ctx, ReaderDocumentRequest{ObjectID: "note_rich", Revision: digest})
		s.Close()
		if (err == nil) != (mode == "valid") {
			t.Fatalf("composed mode=%s err=%v", mode, err)
		}
	}
}
