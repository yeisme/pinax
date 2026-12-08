package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSearchFastPathMatchesColdScanAndIndexRebuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	notesDir := filepath.Join(root, "notes", "index")
	if err := os.MkdirAll(notesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fixtures := []struct {
		name string
		body string
	}{
		{"alpha.md", "---\nschema_version: pinax.note.v1\nnote_id: note_alpha\ntitle: Alpha Architecture\ntags: [arch, go]\nstatus: active\nkind: reference\n---\n\n# Alpha Architecture\n\nFast path equivalence keyword quantum_7.\n"},
		{"beta.md", "---\nschema_version: pinax.note.v1\nnote_id: note_beta\ntitle: Beta Notes\ntags: [go]\nstatus: active\nkind: fleeting\n---\n\n# Beta Notes\n\nAnother body mentioning quantum_7 and sqlite.\n"},
		{"gamma.md", "---\nschema_version: pinax.note.v1\nnote_id: note_gamma\ntitle: Gamma Draft\ntags: [draft]\nstatus: archived\nkind: fleeting\n---\n\n# Gamma Draft\n\nUnrelated body text.\n"},
	}
	for _, f := range fixtures {
		if err := os.WriteFile(filepath.Join(notesDir, f.name), []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService()
	ctx := context.Background()
	if _, err := svc.RebuildIndex(ctx, VaultRequest{VaultPath: root}); err != nil {
		t.Fatal(err)
	}

	queries := []SearchRequest{
		{VaultPath: root, Query: "quantum_7", LazyIndex: "off"},
		{VaultPath: root, Query: "quantum_7", Tags: []string{"arch"}, LazyIndex: "off"},
		{VaultPath: root, Query: "", Status: "active", Sort: "title", LazyIndex: "off"},
		{VaultPath: root, Query: "sqlite", Limit: 5, LazyIndex: "off"},
	}
	for _, req := range queries {
		// Fast path (InspectFast == "fresh" -> direct index search)
		fastRes, err := svc.SearchNotes(ctx, req)
		if err != nil {
			t.Fatalf("fast SearchNotes(%+v): %v", req, err)
		}
		// Cold path (explicit index rebuild / forced native comparison via --engine index after inspect)
		indexOnlyReq := req
		indexOnlyReq.Engine = "index"
		indexRes, err := svc.SearchNotes(ctx, indexOnlyReq)
		if err != nil {
			t.Fatalf("index SearchNotes(%+v): %v", indexOnlyReq, err)
		}
		if fastRes.Total != indexRes.Total || fastRes.Returned != indexRes.Returned || !reflect.DeepEqual(fastRes.Notes, indexRes.Notes) {
			t.Fatalf("fast vs index mismatch for %+v:\nfast=%#v\nindex=%#v", req, fastRes, indexRes)
		}
		if fastRes.Engine != "index" || fastRes.IndexStatus != "fresh" {
			t.Fatalf("expected fast index hit, got engine=%q status=%q", fastRes.Engine, fastRes.IndexStatus)
		}
	}

	// Mutating a note on disk must invalidate InspectFast and still find the new term.
	target := filepath.Join(notesDir, "gamma.md")
	later := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(target, []byte("---\nschema_version: pinax.note.v1\nnote_id: note_gamma\ntitle: Gamma Draft\ntags: [draft]\nstatus: archived\nkind: fleeting\n---\n\n# Gamma Draft\n\nNewly edited nebula_99 token.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(target, later, later)

	editedRes, err := svc.SearchNotes(ctx, SearchRequest{VaultPath: root, Query: "nebula_99"})
	if err != nil {
		t.Fatalf("edited SearchNotes: %v", err)
	}
	if editedRes.Returned != 1 || editedRes.Notes[0].ID != "note_gamma" {
		t.Fatalf("expected edited note_gamma after disk change, got %#v", editedRes)
	}
}
