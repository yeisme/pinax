package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/yeisme/pinax/internal/app"
)

func TestLocalRESTAndRPCCoreRoutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, svc, _, noteRef := newAPITestVault(t, ctx)
	writeAPIFixture(t, filepath.Join(root, "inbox", "inbox-1.md"), "---\nschema_version: pinax.note.v1\nnote_id: note_inbox_1\ntitle: Inbox\nstatus: inbox\nkind: inbox\n---\n\ninbox body\n")
	writeAPIFixture(t, filepath.Join(root, "drafts", "draft-1.md"), "---\nschema_version: pinax.note.v1\nnote_id: note_draft_1\ntitle: Draft\nstatus: draft\nkind: draft\n---\n\ndraft body\n")
	if _, err := svc.RebuildIndex(ctx, app.VaultRequest{VaultPath: root}); err != nil {
		t.Fatal(err)
	}
	viewName := addAPIDatabaseViewFixture(t, ctx, root, svc)

	srv := NewServer(svc, root)
	h := srv.Handler()
	restCases := []struct {
		method, path string
		wantStatus   int
	}{
		{"GET", "/v1/health", 200},
		{"GET", "/healthz", 200},
		{"GET", "/v1/manifest", 200},
		{"GET", "/v1/readiness", 200},
		{"GET", "/v1/capabilities", 200},
		{"GET", "/v1/workbench/status", 200},
		{"GET", "/v1/projects", 200},
		{"GET", "/v1/projects/research", 200},
		{"GET", "/v1/projects/research/subprojects", 200},
		{"GET", "/v1/projects/research/subprojects/stock-learning", 200},
		{"GET", "/v1/notes/" + noteRef + "?display=card", 200},
		{"GET", "/v1/database/views/" + viewName + ":render", 200},
		{"GET", "/v1/graph/summary", 200},
		{"GET", "/v1/folders", 200},
		{"GET", "/v1/inbox", 200},
		{"GET", "/v1/inbox/note_inbox_1", 200},
		{"POST", "/v1/inbox:capture", 403},
		{"GET", "/v1/drafts", 200},
		{"GET", "/v1/drafts/note_draft_1", 200},
		{"POST", "/v1/sync:diff", 200},
		{"POST", "/v1/sync:push?yes=true", 403},
		{"GET", "/v1/operations/op-missing", 404},
	}
	for _, tc := range restCases {
		rec := doHTTP(t, h, tc.method, tc.path, "", "")
		if rec.Code != tc.wantStatus {
			t.Errorf("%s %s = %d want %d (body=%s)", tc.method, tc.path, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}

	// Core RPC methods
	for _, m := range []string{
		"Pinax.Transport.Manifest",
		"Pinax.Connection.Readiness",
		"Pinax.Note.List",
		"Pinax.Graph.Summary",
		"Pinax.Folder.List",
		"Pinax.Inbox.List",
		"Pinax.Draft.List",
	} {
		payload, _ := json.Marshal(HTTPRPCRequest{Method: m})
		rec := doHTTP(t, h, http.MethodPost, "/v1/rpc", "", string(payload))
		if rec.Code != http.StatusOK {
			t.Errorf("RPC %s = %d body=%s", m, rec.Code, rec.Body.String())
		}
	}
}
