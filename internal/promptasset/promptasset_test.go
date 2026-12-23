package promptasset

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPromptRepositoryAndValidation(t *testing.T) {
	t.Parallel()
	load := func(name string) Asset {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		a, err := Load(b)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	valid := load("valid.yaml")
	if err := Validate(valid); err != nil || valid.SchemaVersion != SchemaVersion || len(valid.SourceRefs) != 1 {
		t.Fatalf("valid fixture: %#v err=%v", valid, err)
	}
	if _, err := Load([]byte("schema_version: [broken\n")); err == nil {
		t.Fatal("malformed YAML accepted")
	}
	for _, tc := range [][2]string{{"missing_permission.yaml", "permission"}, {"missing_prompt_template.yaml", "prompt_template"}, {"invalid_lifecycle.yaml", "lifecycle"}, {"invalid_permission.yaml", "permission"}, {"invalid_variables.yaml", "variables"}, {"invalid_source_refs.yaml", "source_refs[0].uri"}} {
		if err := Validate(load(tc[0])); err == nil || !strings.Contains(err.Error(), tc[1]) {
			t.Fatalf("Validate(%s)=%v want %q", tc[0], err, tc[1])
		}
	}
	repo, err := OpenVaultRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo.now = func() time.Time { return time.Date(2026, 6, 18, 4, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	created, err := repo.Create(ctx, valid)
	if err != nil || created.PromptAssetID != valid.ID || created.CurrentVersionID == "" {
		t.Fatalf("create=%#v err=%v", created, err)
	}
	if res, err := repo.Resolve(ctx, "pinax://prompt/"+valid.ID); err != nil || res.Permission != "internal" {
		t.Fatalf("resolve=%#v err=%v", res, err)
	}
	if upd, err := repo.UpdateLifecycle(ctx, valid.ID, "tested"); err != nil || upd.Lifecycle != "tested" {
		t.Fatalf("lifecycle=%#v err=%v", upd, err)
	}
	if res, err := repo.Search(ctx, SearchRequest{Query: "portrait", Domain: "visual_generation", Tag: "character", Lifecycle: "tested"}); err != nil || len(res) != 1 {
		t.Fatalf("search=%#v err=%v", res, err)
	}
	if det, err := repo.Details(ctx, valid.ID); err != nil || det.Version.VersionID != created.CurrentVersionID || len(det.SourceRefs) != 1 {
		t.Fatalf("details=%#v err=%v", det, err)
	}
	fb := Feedback{FeedbackID: "fb_001", PromptAssetID: valid.ID, VersionID: created.CurrentVersionID, PromptTemplateHash: created.PromptTemplateHash, ExternalRunRef: "eikona://run/001", Decision: "accepted", ArtifactRefs: []string{"eikona://artifact/001"}}
	if r1, err := repo.ImportFeedback(ctx, fb); err != nil || !r1.Imported {
		t.Fatalf("fb1=%#v err=%v", r1, err)
	}
	if r2, err := repo.ImportFeedback(ctx, fb); err != nil || r2.Imported {
		t.Fatalf("fb2=%#v err=%v", r2, err)
	}
	if _, err := repo.UpdateLifecycle(ctx, "missing", "production"); err == nil || !strings.Contains(err.Error(), "lifecycle") {
		t.Fatalf("invalid lifecycle=%v", err)
	}
}
