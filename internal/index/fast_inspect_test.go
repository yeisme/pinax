package index

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/domain"
)

func TestInspectFastMatchesInspectAcrossLifecycle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(root, "notes", "a.md")
	if err := os.WriteFile(notePath, []byte("---\nschema_version: pinax.note.v1\nnote_id: note_a\ntitle: A\n---\n\nhello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	notes := []domain.Note{{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "hello"}}

	// 1. Missing before rebuild.
	fast, err := InspectFast(root)
	if err != nil {
		t.Fatal(err)
	}
	full, err := Inspect(root, notes)
	if err != nil {
		t.Fatal(err)
	}
	if fast.Status != "missing" || fast.Status != full.Status {
		t.Fatalf("missing mismatch: fast=%q full=%q", fast.Status, full.Status)
	}

	// 2. Fresh after rebuild.
	if _, err := Rebuild(root, notes); err != nil {
		t.Fatal(err)
	}
	fast, err = InspectFast(root)
	if err != nil {
		t.Fatal(err)
	}
	full, err = Inspect(root, notes)
	if err != nil {
		t.Fatal(err)
	}
	if fast.Status != "fresh" || full.Status != "fresh" || fast.Notes != full.Notes {
		t.Fatalf("fresh mismatch: fast=%#v full=%#v", fast, full)
	}

	// 3. Invalidated when .md file is modified on disk.
	later := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(notePath, []byte("---\nschema_version: pinax.note.v1\nnote_id: note_a\ntitle: A\n---\n\nhello updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(notePath, later, later)
	fast, err = InspectFast(root)
	if err != nil {
		t.Fatal(err)
	}
	if fast.Status == "fresh" {
		t.Fatalf("InspectFast should not return fresh after file edit: %#v", fast)
	}

	// 4. Fresh again after rebuild, then partial detection via RemoveNoteTextForTest.
	notes[0].Body = "hello updated"
	if _, err := Rebuild(root, notes); err != nil {
		t.Fatal(err)
	}
	if err := RemoveNoteTextForTest(root, "notes/a.md"); err != nil {
		t.Fatal(err)
	}
	fast, err = InspectFast(root)
	if err != nil {
		t.Fatal(err)
	}
	if fast.Status == "fresh" {
		t.Fatalf("InspectFast should not return fresh when note_text_records row is missing: %#v", fast)
	}
}
