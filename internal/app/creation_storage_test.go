package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
)

func TestImportCreatesUUIDv7AndKeepsDestinationIdentity(t *testing.T) {
	ctx, svc, root := t.Context(), NewService(), t.TempDir()
	source := filepath.Join(t.TempDir(), "idea.md")
	writeAppFixture(t, source, "---\nnote_id: note_foreign\ntitle: Idea\n---\nfirst draft")
	req := ImportMarkdownRequest{VaultPath: root, Source: source, DryRun: true}
	if _, err := svc.ImportMarkdown(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.DryRun = false
	if _, err := svc.ImportMarkdown(ctx, req); !hasCommandCode(err, "approval_required") {
		t.Fatalf("unapproved import: %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("preview or refused import wrote files: %v, %v", entries, err)
	}
	req.Yes = true
	apply := func(target string) string {
		t.Helper()
		if _, err := svc.ImportMarkdown(ctx, req); err != nil {
			t.Fatal(err)
		}
		note := parseNote(target, readFile(t, filepath.Join(root, "notes", target)))
		if _, err := identity.ParseObjectID(note.ID); err != nil {
			t.Fatalf("imported %s: %v", target, err)
		}
		return note.ID
	}
	first := apply("idea.md")
	req.Conflict = "rename"
	if second := apply("idea-2.md"); second == first {
		t.Fatalf("renamed import reused identity %s", first)
	}
	req.Conflict = "overwrite"
	if id := apply("idea.md"); id != first {
		t.Fatalf("overwrite changed %s to %s", first, id)
	}
	if err := os.Remove(filepath.Join(root, "notes", "idea.md")); err != nil {
		t.Fatal(err)
	}
	if id := apply("idea.md"); id == first {
		t.Fatal("new object at reused path inherited the previous ID")
	}
}

func TestMetadataReplacesPlanAndMarkdownAtomically(t *testing.T) {
	svc, root := NewService(), t.TempDir()
	plan := domain.MetadataPlan{PlanID: "metadata-atomic", SchemaVersion: pipelineMetadataPlanSchemaVersion, Status: "planned"}
	if err := saveMetadataPlan(root, &plan); err != nil {
		t.Fatal(err)
	}
	checkReplace := func(path string, update func() error) {
		t.Helper()
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		original := readFile(t, path)
		link := filepath.Join(root, "original-"+filepath.Base(path))
		if err := os.Link(path, link); err != nil {
			t.Fatal(err)
		}
		if err := update(); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, link); got != original {
			t.Fatal("original inode was overwritten in place")
		}
		if got := readFile(t, path); got == original {
			t.Fatal("update did not replace destination")
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("replacement permissions: %v %v", info, err)
		}
	}
	checkReplace(filepath.Join(root, plan.SavedPath), func() error {
		plan.Status = "applied"
		return saveMetadataPlan(root, &plan)
	})
	path := filepath.Join(root, "idea.md")
	writeAppFixture(t, path, "# Idea\nprivate prose\n")
	checkReplace(path, func() error {
		_, err := svc.applyMetadataPlanOperation(t.Context(), root, domain.PlanOperation{Kind: "metadata_update", Path: "idea.md"})
		return err
	})
	if !strings.Contains(readFile(t, path), "private prose") {
		t.Fatal("metadata apply lost Markdown body")
	}
	if err := os.Mkdir(filepath.Join(root, "blocked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeMetadataFile(filepath.Join(root, "blocked"), []byte("replacement")); err == nil {
		t.Fatal("writing over a directory succeeded")
	}
	if files, err := filepath.Glob(filepath.Join(root, "blocked.tmp-*")); err != nil || len(files) != 0 {
		t.Fatalf("staged files after rename failure: %v %v", files, err)
	}
}
