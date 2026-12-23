package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pinaxassets "github.com/yeisme/pinax/internal/assets"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
	"github.com/yeisme/pinax/internal/remote"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

const (
	boundObjectID = "01982d84-2b48-7000-8000-000000000041"
	otherObjectID = "01982d84-2b48-7000-8000-000000000042"
)

func TestMain(m *testing.M) {
	if os.Getenv("XDG_CONFIG_HOME") == "" {
		if dir, err := os.MkdirTemp("", "pinax-app-test-xdg-"); err == nil {
			_ = os.Setenv("XDG_CONFIG_HOME", dir)
			defer func() { _ = os.RemoveAll(dir) }()
		}
	}
	remote.SetKeyDerivationIterationsForTesting(1000)
	os.Exit(m.Run())
}

func writeAppFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func fileExistsApp(path string) bool { _, err := os.Stat(path); return err == nil }

func hasCommandCode(err error, code string) bool {
	var ce *domain.CommandError
	return errors.As(err, &ce) && ce.Code == code
}

func writeFile(t *testing.T, path, content string) { t.Helper(); writeAppFixture(t, path, content) }

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

type testCtx struct{ *testing.T }

func newTC(t *testing.T) testCtx { return testCtx{t} }

func (tc testCtx) ok(err error) {
	tc.Helper()
	if err != nil {
		tc.Fatalf("unexpected error: %v", err)
	}
}

func (tc testCtx) proj(p domain.Projection, err error) domain.Projection {
	tc.Helper()
	tc.ok(err)
	return p
}

func (tc testCtx) check(pairs ...string) func(domain.Projection, error) domain.Projection {
	return func(p domain.Projection, err error) domain.Projection {
		tc.Helper()
		tc.ok(err)
		mustFacts(tc.T, p, pairs...)
		return p
	}
}

func (tc testCtx) fail(code string) func(domain.Projection, error) {
	return func(_ domain.Projection, err error) { tc.Helper(); tc.errCode(err, code) }
}

func (tc testCtx) code(_ domain.Projection, err error, code string) {
	tc.Helper()
	tc.errCode(err, code)
}

func (tc testCtx) errCode(err error, code string) {
	tc.Helper()
	if !hasCommandCode(err, code) {
		tc.Fatalf("expected code %q, got %v", code, err)
	}
}

func (tc testCtx) has(s string, subs ...string) {
	tc.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			tc.Fatalf("expected %q in %q", sub, s)
		}
	}
}

func (tc testCtx) lacks(s string, subs ...string) {
	tc.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			tc.Fatalf("unexpected %q in %q", sub, s)
		}
	}
}

func (tc testCtx) want(cond bool, msg string, args ...any) {
	tc.Helper()
	if !cond {
		tc.Fatalf(msg, args...)
	}
}

func mustFact(t *testing.T, p domain.Projection, key, want string) {
	t.Helper()
	mustFacts(t, p, key, want)
}

func mustFacts(t *testing.T, p domain.Projection, pairs ...string) {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		k, want, got := pairs[i], pairs[i+1], p.Facts[pairs[i]]
		switch {
		case want == "*":
			if got == "" {
				t.Fatalf("fact %s empty (facts=%#v)", k, p.Facts)
			}
		case strings.HasPrefix(want, "~"):
			if !strings.Contains(got, want[1:]) {
				t.Fatalf("fact %s = %q, want substr %q (facts=%#v)", k, got, want[1:], p.Facts)
			}
		case strings.HasPrefix(want, "!"):
			if got == want[1:] {
				t.Fatalf("fact %s = %q, want != %q (facts=%#v)", k, got, want[1:], p.Facts)
			}
		case got != want:
			t.Fatalf("fact %s = %q, want %q (facts=%#v)", k, got, want, p.Facts)
		}
	}
}

func newTestVault(t *testing.T, svc *Service) string {
	t.Helper()
	root := t.TempDir()
	newTC(t).proj(svc.InitVault(context.Background(), InitVaultRequest{VaultPath: root, Title: "Test"}))
	return root
}

func noteMD(id, title, extraFM, body string) string {
	fm := "---\nschema_version: pinax.note.v1\nnote_id: " + id + "\ntitle: " + title + "\n"
	if extraFM != "" {
		fm += extraFM + "\n"
	}
	return fm + "---\n\n" + body
}

func boundNoteFixture(objectID, title string) string {
	return noteMD(objectID, title, "kind: reference", "# "+title+"\n")
}

func TestVaultInitIgnoreProjectsStorageStatsAndLayout(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()

	t.Run("init_validate_and_reject_reinit", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		tc.check("title", "Test Vault")(svc.InitVault(ctx, InitVaultRequest{VaultPath: root, Title: "Test Vault"}))
		tc.fail("vault_already_initialized")(svc.InitVault(ctx, InitVaultRequest{VaultPath: root}))
		tc.check("issues", "0")(svc.ValidateVault(ctx, VaultRequest{VaultPath: root}))
	})

	t.Run("vault_ignore_status_plan_apply", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		tc.check("pinaxignore", "missing")(svc.VaultIgnoreStatus(ctx, VaultIgnoreRequest{VaultPath: root}))
		tc.check("operations", "2")(svc.VaultIgnorePlan(ctx, VaultIgnoreRequest{VaultPath: root}))
		tc.fail("approval_required")(svc.VaultIgnoreApply(ctx, VaultIgnoreRequest{VaultPath: root}))
		tc.proj(svc.VaultIgnoreApply(ctx, VaultIgnoreRequest{VaultPath: root, Yes: true}))
		tc.check("pinaxignore", "present", "git_metadata_only", "present")(svc.VaultIgnoreStatus(ctx, VaultIgnoreRequest{VaultPath: root}))
	})

	t.Run("project_registry_and_validation", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		tc.proj(svc.CreateProject(ctx, ProjectRequest{VaultPath: root, Slug: "alpha", Name: "Alpha"}))
		tc.fail("project_conflict")(svc.CreateProject(ctx, ProjectRequest{VaultPath: root, Slug: "alpha", Name: "Conflict"}))
		tc.fail("unsafe_project_prefix")(svc.CreateProject(ctx, ProjectRequest{VaultPath: root, Slug: "bad", NotesPrefix: "../escape"}))
		tc.proj(svc.CreateProject(ctx, ProjectRequest{VaultPath: root, Slug: "beta", Name: "Beta"}))
		tc.check("project", "beta")(svc.SwitchProject(ctx, ProjectRequest{VaultPath: root, Slug: "beta"}))
		tc.check("projects", "2", "current_project", "beta")(svc.ListProjects(ctx, VaultRequest{VaultPath: root}))
	})

	t.Run("storage_s3_and_doctor", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		tc.fail("s3_config_incomplete")(svc.SetS3Storage(ctx, StorageRequest{VaultPath: root, Bucket: "only-bucket"}))
		tc.check("backend", "s3")(svc.SetS3Storage(ctx, StorageRequest{VaultPath: root, Bucket: "bkt", Region: "ap-shanghai", Prefix: "vault"}))
		tc.check("issues", "0")(svc.StorageDoctor(ctx, VaultRequest{VaultPath: root}))
	})

	t.Run("stats_doctor_and_repair_plan", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		writeFile(t, filepath.Join(root, "notes", "a.md"), noteMD("note_a", "A", "tags: []", "See [[Missing]].\n"))
		tc.check("notes", "1")(svc.VaultStats(ctx, VaultStatsRequest{VaultPath: root}))
		tc.check("issues.total", "!0")(svc.VaultDoctor(ctx, VaultDoctorRequest{VaultPath: root}))
		tc.check("plan_id", "*")(svc.PlanRepair(ctx, RepairPlanRequest{VaultPath: root, Save: true}))
	})

	t.Run("root_content_layout_and_legacy_daily_compat", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		tc.check("planned_path", "demo.md")(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Demo", Slug: "demo", Body: "body", DryRun: true}))
		tc.check("path", "demo.md")(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Demo", Slug: "demo", Body: "body"}))
		tc.want(fileExistsApp(filepath.Join(root, "demo.md")) && !fileExistsApp(filepath.Join(root, "notes", "demo.md")), "expected root demo.md")
		tc.check("path", "daily/2026-06-08.md")(svc.DailyShow(ctx, DailyRequest{VaultPath: root, Date: "2026-06-08"}))
		tc.want(fileExistsApp(filepath.Join(root, "daily", "2026-06-08.md")), "missing daily")
		tc.check("path", "index/home.md")(svc.CreateIndexPage(ctx, IndexPageRequest{VaultPath: root, Name: "home"}))
		tc.want(fileExistsApp(filepath.Join(root, "index", "home.md")), "missing index")

		root2 := newTestVault(t, svc)
		legacyPath := filepath.Join(root2, "notes", "daily", "2026-06-08.md")
		legacyBody := noteMD("note_legacy_daily", "Legacy Daily", "tags: []\nfolder: daily\nkind: daily", "# Legacy Daily\n\n用户旧内容\n")
		writeFile(t, legacyPath, legacyBody)
		tc.check("path", "notes/daily/2026-06-08.md")(svc.DailyShow(ctx, DailyRequest{VaultPath: root2, Date: "2026-06-08"}))
		tc.want(!fileExistsApp(filepath.Join(root2, "daily", "2026-06-08.md")) && readFile(t, legacyPath) == legacyBody, "legacy daily modified")
	})
}

func TestNoteLifecycleTagsPropertiesViewsSearchAndHardening(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()

	t.Run("create_show_tag_property_rename_move_archive_delete", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		tc.fail("invalid_tag")(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Bad", Tags: []string{"bad tag!"}}))
		noteID := tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Design Spec", Tags: []string{"arch"}, Body: "# Design Spec\n\nBody text.\n"})).Facts["note_id"]
		tc.fail("invalid_tag")(svc.TagNote(ctx, NoteTagRequest{VaultPath: root, NoteRef: noteID, Operation: "add", Tags: []string{"bad tag!"}}))
		tc.check("tags", "~go", "index_updated", "true")(svc.TagNote(ctx, NoteTagRequest{VaultPath: root, NoteRef: noteID, Operation: "add", Tags: []string{"go"}}))
		tc.check("value", "high")(svc.PatchNoteProperty(ctx, NotePropertyRequest{VaultPath: root, NoteRef: noteID, Operation: "set", Key: "priority", Value: "high"}))
		tc.check("properties", "priority")(svc.ListNotesQuery(ctx, NoteListRequest{VaultPath: root, Properties: []string{"priority"}, StrictProperties: true}))
		tc.fail("property_not_found")(svc.ListNotesQuery(ctx, NoteListRequest{VaultPath: root, Properties: []string{"missing_prop"}, StrictProperties: true}))
		tc.proj(svc.RenameNote(ctx, NoteMutationRequest{VaultPath: root, NoteRef: noteID, Title: "Design Spec V2"}))
		tc.proj(svc.MoveNote(ctx, NoteMutationRequest{VaultPath: root, NoteRef: noteID, TargetDir: "work"}))
		tc.check("status", "archived")(svc.ArchiveNote(ctx, NoteMutationRequest{VaultPath: root, NoteRef: noteID}))
		tc.fail("approval_required")(svc.DeleteNote(ctx, NoteDeleteRequest{VaultPath: root, NoteRef: noteID}))
		tc.check("trash_path", "*")(svc.DeleteNote(ctx, NoteDeleteRequest{VaultPath: root, NoteRef: noteID, Yes: true}))
	})

	t.Run("saved_views_and_lazy_search_index", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		writeFile(t, filepath.Join(root, "notes", "s.md"), noteMD("note_s", "Searchable", "tags: [work]", "# Searchable\n\nneedle token\n"))
		tc.proj(svc.SaveView(ctx, ViewRequest{VaultPath: root, Name: "work", Tags: []string{"work"}}))
		tc.check("notes", "1")(svc.ShowView(ctx, ViewRequest{VaultPath: root, Name: "work"}))
		res, err := svc.SearchNotes(ctx, SearchRequest{VaultPath: root, Query: "needle", Engine: "auto"})
		tc.want(err == nil && len(res.Notes) == 1, "search: err=%v notes=%d", err, len(res.Notes))
		tc.proj(svc.DeleteView(ctx, ViewRequest{VaultPath: root, Name: "work", Yes: true}))
	})

	t.Run("editor_parser_frontmatter_patch_and_symlink_escape", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		ed, err := parseEditorCommand(`code --wait -r`)
		tc.want(err == nil && ed.Executable == "code" && len(ed.Args) == 2, "parseEditorCommand=%#v err=%v", ed, err)
		_, err = parseEditorCommand(`code "unterminated`)
		tc.errCode(err, "editor_parse_failed")
		patched, _ := patchFrontmatterFields("---\nschema_version: pinax.note.v1\ncustom: keep\ntitle: Old\n---\n\nBody\n", map[string]string{"title": "New"})
		tc.has(patched, "custom: keep", "title: New")
		root, outside := t.TempDir(), t.TempDir()
		extFile := filepath.Join(outside, "secret.md")
		writeFile(t, extFile, noteMD("ext", "Ext", "tags: []", "secret\n"))
		_ = os.Symlink(extFile, filepath.Join(root, "escape.md"))
		notes, err := scanNotes(root)
		tc.want(err == nil && len(notes) == 0, "expected 0 notes from escaped symlink, got %d err=%v", len(notes), err)
	})
}

func TestMetadataTrustOrganizeTemplatesPlanningAndAssets(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()

	t.Run("metadata_trust_fields_plan_apply_and_saved_plan_seam", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		writeFile(t, filepath.Join(root, "notes", "a.md"), noteMD("note_a", "A", "tags: [auth]\ncreated_at: 2026-08-01T08:00:00+00:00\nupdated_at: 2026-08-01T08:00:00+00:00", "# A\n"))
		writeFile(t, filepath.Join(root, "notes", "b.md"), noteMD("note_b", "B", "tags: [auth]\ngenerated:\n  by: agent:pinax/0.8.0\n  at: 2026-08-01T08:00:00+00:00\ncreated_at: 2026-08-02T08:00:00+00:00\nupdated_at: 2026-08-02T08:00:00+00:00", "# B\n"))
		for _, req := range []MetadataPlanRequest{{VaultPath: root}, {VaultPath: root, TrustFields: true, StaleAfter: "2026-12-01"}} {
			pl := tc.proj(svc.PlanMetadata(ctx, req))
			for _, op := range pl.Data.(map[string]any)["operations"].([]domain.PlanOperation) {
				tc.want(op.Kind != "trust_fields", "unexpected trust_fields op: %#v", op)
			}
		}
		tc.fail("approval_required")(svc.ApplyMetadata(ctx, ApplyRequest{VaultPath: root, TrustFields: true}))
		tc.check("trust_fields_updates", "2")(svc.ApplyMetadata(ctx, ApplyRequest{VaultPath: root, Yes: true, TrustFields: true, StaleAfter: "2026-12-01T00:00:00+00:00", AgentVersion: "0.9.0"}))
		tc.check("trust_fields_updates", "0")(svc.ApplyMetadata(ctx, ApplyRequest{VaultPath: root, Yes: true, TrustFields: true, StaleAfter: "2026-12-01T00:00:00+00:00"}))

		// Saved plan seam: stale_after comes from saved plan without passing it to ApplyMetadata.
		root2 := t.TempDir()
		notePath := filepath.Join(root2, "notes", "auth.md")
		writeFile(t, notePath, noteMD("note_auth", "Auth", "", "body\n"))
		pl := tc.check("plan_id", "*")(svc.PlanMetadata(ctx, MetadataPlanRequest{VaultPath: root2, Save: true, TrustFields: true, StaleAfter: "2030-01-01T00:00:00+00:00"}))
		found := false
		for _, op := range pl.Data.(map[string]any)["operations"].([]domain.PlanOperation) {
			if op.Kind == "trust_fields" {
				tc.want(op.Target == "2030-01-01T00:00:00+00:00", "target=%q", op.Target)
				found = true
			}
		}
		tc.want(found, "trust_fields op missing")
		tc.check("applied_updates", "2")(svc.ApplyMetadata(ctx, ApplyRequest{VaultPath: root2, PlanID: pl.Facts["plan_id"], Yes: true}))
		tc.has(readFile(t, notePath), "generated:", `stale_after: "2030-01-01T00:00:00+00:00"`, "body\n")
	})

	t.Run("organize_requires_snapshot_and_moves_root_note", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		writeFile(t, filepath.Join(root, "loose.md"), noteMD("note_loose", "Loose Note", "tags: [work]", "# Loose\n"))
		tc.fail("snapshot_required")(svc.ApplyOrganize(ctx, ApplyRequest{VaultPath: root, Yes: true}))
		tc.check("applied_moves", "1")(svc.ApplyOrganize(ctx, ApplyRequest{VaultPath: root, Yes: true, SnapshotMessage: "before organize"}))
		tc.want(fileExistsApp(filepath.Join(root, "notes", "loose-note.md")), "moved note missing")
	})

	t.Run("template_authoring_design_draft_and_rendered_refresh", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		tc.proj(svc.CreateTemplate(ctx, TemplateRequest{VaultPath: root, Name: "draft_only"}))
		tc.fail("template_design_not_executable")(svc.RenderTemplate(ctx, TemplateRequest{VaultPath: root, Name: "draft_only"}))
		tc.proj(svc.CreateTemplate(ctx, TemplateRequest{VaultPath: root, Name: "custom", Body: "# {{title}} by {{author}}\n"}))
		r := tc.proj(svc.RenderTemplate(ctx, TemplateRequest{VaultPath: root, Name: "custom", Title: "Hello", Vars: map[string]string{"author": "Ada"}}))
		tc.has(r.Data.(map[string]any)["body"].(string), "Hello by Ada")
		tc.proj(svc.DeleteTemplate(ctx, TemplateRequest{VaultPath: root, Name: "custom", Yes: true}))
		tc.fail("builtin_template_protected")(svc.DeleteTemplate(ctx, TemplateRequest{VaultPath: root, Name: "note", Yes: true}))
	})

	t.Run("assets", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		src := filepath.Join(t.TempDir(), "doc.txt")
		writeFile(t, src, "asset payload")
		added := tc.proj(svc.AssetAdd(ctx, AssetRequest{VaultPath: root, Source: src}))
		tc.proj(svc.RebuildIndex(ctx, VaultRequest{VaultPath: root}))
		tc.check("writes", "false")(svc.AssetMovePlan(ctx, AssetRequest{VaultPath: root, Ref: added.Facts["asset_path"], Target: "assets/moved.txt"}))
		tc.check("verified", "1")(svc.AssetVerify(ctx, VaultRequest{VaultPath: root}))
	})
}

type fakeVersionBackend struct {
	changed []pinaxversion.ChangedPath
	file    pinaxversion.VersionedFile
}

func (f fakeVersionBackend) Name() string { return "fake" }
func (f fakeVersionBackend) Status(context.Context, pinaxversion.StatusRequest) (pinaxversion.Status, error) {
	return pinaxversion.Status{Backend: "fake", WorktreeState: "clean"}, nil
}
func (f fakeVersionBackend) Snapshot(context.Context, pinaxversion.SnapshotRequest) (pinaxversion.Snapshot, error) {
	return pinaxversion.Snapshot{SnapshotID: "snap_1", Backend: "fake", Message: "m"}, nil
}
func (f fakeVersionBackend) ChangedSince(context.Context, pinaxversion.ChangedSinceRequest) ([]pinaxversion.ChangedPath, error) {
	return f.changed, nil
}
func (f fakeVersionBackend) ReadFile(context.Context, pinaxversion.ReadFileRequest) (pinaxversion.VersionedFile, error) {
	return f.file, nil
}
func (f fakeVersionBackend) DiffSummary(context.Context, pinaxversion.DiffSummaryRequest) (pinaxversion.DiffSummary, error) {
	return pinaxversion.DiffSummary{BaseRevision: "r1", TargetRevision: "r2", FilesChanged: 1}, nil
}

func TestVersionServicesAndIndexChangedSince(t *testing.T) {
	t.Parallel()
	tc, ctx, root := newTC(t), context.Background(), t.TempDir()
	writeFile(t, filepath.Join(root, "notes", "a.md"), noteMD("note_a", "A", "tags: [v]", "# A\n"))
	svc := NewServiceWithVersionBackend(fakeVersionBackend{
		changed: []pinaxversion.ChangedPath{{Path: "notes/a.md", ChangeKind: "modified"}},
		file:    pinaxversion.VersionedFile{Path: "notes/a.md", Revision: "r1", Backend: "fake", Content: "# Old\n", SizeBytes: 6, ContentHash: "h1"},
	}).WithNowFunc(func() time.Time { return time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC) })
	tc.check("changed", "1")(svc.VersionChanged(ctx, VersionChangedRequest{VaultPath: root, SinceRevision: "r1"}))
	tc.check("version_backend", "fake")(svc.VersionShow(ctx, VersionShowRequest{VaultPath: root, Path: "notes/a.md", Revision: "r1"}))
	tc.check("writes", "false")(svc.VersionRestorePlan(ctx, VersionRestorePlanRequest{VaultPath: root, Path: "notes/a.md", Revision: "r1"}))
	tc.check("changed_candidates", "1")(svc.IndexRefresh(ctx, IndexRefreshRequest{VaultPath: root, ChangedSince: "r1"}))
}

func TestReadinessCapsaReceiptAndCompatibility(t *testing.T) {
	t.Parallel()
	t.Run("readiness_layers_and_fail_safe", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		r := BuildConnectionReadiness(ConnectionReadinessOptions{Mode: "local-vault", Transport: "loopback-http", AuthMode: "token-store", OwnerAvailable: true})
		tc.want(r.SchemaVersion == ConnectionReadinessSchemaV1 && len(r.Layers) == 6 && r.Overall.Status == "degraded" && r.Layers[ReadinessLayerMutationRecovery].Status == "blocked" && r.Layers[ReadinessLayerProduction].Status == "not_applicable", "readiness=%#v", r)
		for _, tr := range []string{"embedded", "stdio", "loopback-http"} {
			tc.want(BuildConnectionReadiness(ConnectionReadinessOptions{Mode: "local-vault", Transport: tr, AuthMode: "none", OwnerAvailable: true, MutationRecoveryReady: true}).Layers[ReadinessLayerProduction].Status != "ready", "%s synthesized production ready", tr)
		}
		e := BuildConnectionReadiness(ConnectionReadinessOptions{Mode: "local-vault", Transport: "embedded", OwnerAvailable: true})
		c := e.Layers[ReadinessLayerContract]
		c.Status = "future_ready_extension"
		e.Layers[ReadinessLayerContract] = c
		tc.want(SummarizeConnectionReadiness(e.Layers).Status == "blocked", "unknown status did not fail safe")
	})

	t.Run("capsa_rebrand_and_apply_receipt", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		p := domain.NewProjection("cloud.status", "Cloud backend status read. Vault: Cloud Notes at s3://cloud-storage-bucket")
		p.Error = &domain.CommandError{Message: "provider said cloud token scope insufficient"}
		rewriteProjectionCommands(&p, syncTargetCloud, syncTargetCapsa)
		tc.has(p.Summary, "Capsa backend status read", "Vault: Cloud Notes")
		tc.lacks(p.Error.Message, "Capsa token")

		writeFile(t, filepath.Join(root, "notes", "alpha.md"), noteMD("01982d84-2b48-7000-8000-000000000051", "Alpha", "", "# Alpha\n\nSECRET_BODY_SENTINEL\n"))
		ap := tc.proj(NewService().ApplyMetadata(context.Background(), ApplyRequest{VaultPath: root, Yes: true}))
		raw := readFile(t, filepath.Join(root, filepath.FromSlash(ap.Data.(map[string]any)["receipt"].(domain.ApplyReceipt).SavedPath)))
		tc.lacks(raw, "SECRET_BODY_SENTINEL")
		var dec domain.ApplyReceipt
		tc.ok(json.Unmarshal([]byte(raw), &dec))
		tc.want(dec.SyncReady && len(dec.Objects) == 1, "decoded=%#v", dec)
	})

}

func TestCreationStorageImportAndAtomicReplace(t *testing.T) {
	t.Parallel()
	t.Run("import_uuidv7_and_identity", func(t *testing.T) {
		t.Parallel()
		tc, ctx, svc, root := newTC(t), t.Context(), NewService(), t.TempDir()
		src := filepath.Join(t.TempDir(), "idea.md")
		writeFile(t, src, "---\nnote_id: note_foreign\ntitle: Idea\n---\nfirst draft")
		req := ImportMarkdownRequest{VaultPath: root, Source: src, DryRun: true}
		tc.proj(svc.ImportMarkdown(ctx, req))
		req.DryRun = false
		tc.fail("approval_required")(svc.ImportMarkdown(ctx, req))
		req.Yes = true
		apply := func(target string) string {
			t.Helper()
			tc.proj(svc.ImportMarkdown(ctx, req))
			note := parseNote(target, readFile(t, filepath.Join(root, "notes", target)))
			_, err := identity.ParseObjectID(note.ID)
			tc.ok(err)
			return note.ID
		}
		first := apply("idea.md")
		req.Conflict = "rename"
		tc.want(apply("idea-2.md") != first, "renamed import reused identity")
		req.Conflict = "overwrite"
		tc.want(apply("idea.md") == first, "overwrite changed identity")
		_ = os.Remove(filepath.Join(root, "notes", "idea.md"))
		tc.want(apply("idea.md") != first, "reused path inherited old ID")
	})

	t.Run("atomic_replace_preserves_perms_and_body", func(t *testing.T) {
		t.Parallel()
		tc, svc, root := newTC(t), NewService(), t.TempDir()
		plan := domain.MetadataPlan{PlanID: "metadata-atomic", SchemaVersion: pipelineMetadataPlanSchemaVersion, Status: "planned"}
		tc.ok(saveMetadataPlan(root, &plan))
		check := func(p string, fn func() error) {
			t.Helper()
			_ = os.Chmod(p, 0o600)
			orig, link := readFile(t, p), filepath.Join(root, "orig-"+filepath.Base(p))
			tc.ok(os.Link(p, link))
			tc.ok(fn())
			tc.want(readFile(t, link) == orig && readFile(t, p) != orig, "replace not atomic")
			info, err := os.Stat(p)
			tc.want(err == nil && info.Mode().Perm() == 0o600, "permissions changed")
		}
		check(filepath.Join(root, plan.SavedPath), func() error { plan.Status = "applied"; return saveMetadataPlan(root, &plan) })
		md := filepath.Join(root, "idea.md")
		writeFile(t, md, "# Idea\nprivate prose\n")
		check(md, func() error {
			_, err := svc.applyMetadataPlanOperation(t.Context(), root, domain.PlanOperation{Kind: "metadata_update", Path: "idea.md"})
			return err
		})
		tc.has(readFile(t, md), "private prose")
		_ = os.Mkdir(filepath.Join(root, "blocked"), 0o700)
		tc.want(writeMetadataFile(filepath.Join(root, "blocked"), []byte("x")) != nil, "expected error writing over dir")
	})
}

func TestPlanObjectBindingAndRebase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("organize_rebases_moved_and_rejects_path_reuse", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		oldPath, newPath := "notes/alpha.md", "projects/alpha.md"
		writeFile(t, filepath.Join(root, oldPath), boundNoteFixture(boundObjectID, "Alpha"))
		plan := domain.OrganizePlan{Operations: []domain.OrganizeOperation{{OperationID: "op-1", Kind: "tag_patch", Path: oldPath}}}
		tc.ok(bindOrganizePlanObjects(ctx, root, &plan))
		tc.want(plan.Operations[0].ObjectID == boundObjectID && plan.Operations[0].ExpectedContentRevision.Hash != "", "op=%#v", plan.Operations[0])
		tc.ok(os.MkdirAll(filepath.Join(root, "projects"), 0o755))
		tc.ok(os.Rename(filepath.Join(root, oldPath), filepath.Join(root, newPath)))
		bound, err := rebaseOrganizePlanObjects(ctx, root, &plan)
		tc.want(err == nil && bound && plan.Operations[0].Path == newPath, "bound=%v op=%#v err=%v", bound, plan.Operations[0], err)

		// Observed path reuse must fail as plan_stale.
		plan2 := domain.OrganizePlan{Operations: []domain.OrganizeOperation{{OperationID: "op-1", Kind: "tag_patch", Path: oldPath, ObjectID: boundObjectID, ObservedPath: oldPath, ExpectedContentRevision: plan.Operations[0].ExpectedContentRevision}}}
		writeFile(t, filepath.Join(root, oldPath), boundNoteFixture(otherObjectID, "Other"))
		_, err = rebaseOrganizePlanObjects(ctx, root, &plan2)
		tc.want(domain.ErrorCode(err) == "plan_stale", "err=%v", err)
	})

	t.Run("repair_rejects_revision_drift", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		path := "notes/alpha.md"
		writeFile(t, filepath.Join(root, path), boundNoteFixture(boundObjectID, "Alpha"))
		plan := domain.RepairPlan{Operations: []domain.RepairOperation{{OperationID: "op-1", Kind: "metadata_patch", Path: path}}}
		tc.ok(bindRepairPlanObjects(ctx, root, &plan))
		writeFile(t, filepath.Join(root, path), boundNoteFixture(boundObjectID, "Changed"))
		_, err := rebaseRepairPlanObjects(ctx, root, &plan)
		tc.want(domain.ErrorCode(err) == "plan_stale", "err=%v", err)
	})
}

func TestDailyKnowledgeAndResolver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("daily_knowledge_dedup_saved_failure_and_eligibility", func(t *testing.T) {
		t.Parallel()
		tc, svc := newTC(t), NewService()
		root := newTestVault(t, svc)
		for _, name := range []string{"a", "b"} {
			writeFile(t, filepath.Join(root, "notes", "index", name+".md"), boundNoteFixture(boundObjectID, "Same"))
		}
		tc.check("total", "1")(svc.InboxReview(ctx, InboxReviewRequest{VaultPath: root, Limit: 5}))
		idx := filepath.Join(root, ".pinax", "index.sqlite")
		_ = os.Remove(idx)
		tc.ok(os.Mkdir(idx, 0o755))
		got, err := svc.InboxCapture(ctx, CreateNoteRequest{VaultPath: root, Title: "Saved", Body: "retained original"})
		tc.want(err != nil && got.Facts["note_id"] != "" && got.Facts["readback_status"] == "verified" && got.Facts["writes"] == "true", "saved failure=%+v err=%v", got.Facts, err)
		tc.has(readFile(t, filepath.Join(root, got.Facts["path"])), "retained original")

		for _, c := range []struct {
			note domain.Note
			want bool
		}{
			{domain.Note{Status: "inbox", Path: "notes/inbox/a.md"}, true},
			{domain.Note{Status: "active", Path: "notes/index/a.md"}, true},
			{domain.Note{Status: "active", Path: "notes/index/a.md", Project: "research"}, false},
			{domain.Note{Status: "archived", Path: "notes/index/a.md"}, false},
			{domain.Note{Status: "discarded", Path: "notes/index/a.md"}, false},
			{domain.Note{Status: "system", Path: "notes/index/a.md"}, false},
			{domain.Note{Status: "active", Path: "notes/index-other/a.md"}, false},
		} {
			tc.want(isDailyIntakeNote(c.note) == c.want, "%+v: got %v want %v", c.note, !c.want, c.want)
		}
	})

	t.Run("resolver_scopes_fallback_and_write_guards", func(t *testing.T) {
		t.Parallel()
		tc, svc := newTC(t), NewService()
		root := newTestVault(t, svc)
		tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Shared", Slug: "shared", Body: "registered"}))
		writeFile(t, filepath.Join(root, "notes", "shared-draft.md"), "# Shared Draft\n")
		writeFile(t, filepath.Join(root, "assets", "shared.png"), "png")
		tc.ok(pinaxassets.Save(root, pinaxassets.Manifest{Assets: []pinaxassets.Asset{{ID: "asset_shared", Path: "assets/shared.png", Filename: "shared.png", Stem: "shared", Extension: "png", MediaType: "image/png", SHA256: "abc123", ManagedStatus: domain.ManagedStatusManaged}}}))
		tc.proj(svc.IndexRefresh(ctx, IndexRefreshRequest{VaultPath: root}))
		for _, c := range []struct {
			scope, kind string
			want        []domain.VaultObjectKind
		}{
			{"registered", "all", []domain.VaultObjectKind{domain.VaultObjectKindNote}},
			{"adoptable", "all", []domain.VaultObjectKind{domain.VaultObjectKindFile}},
			{"assets", "all", []domain.VaultObjectKind{domain.VaultObjectKindAsset}},
			{"registered_or_adoptable", "all", []domain.VaultObjectKind{domain.VaultObjectKindNote, domain.VaultObjectKindFile}},
			{"all", "all", []domain.VaultObjectKind{domain.VaultObjectKindAsset, domain.VaultObjectKindFile, domain.VaultObjectKindNote}},
			{"all", "note", []domain.VaultObjectKind{domain.VaultObjectKindNote}},
		} {
			res, err := svc.ResolveVaultObject(ctx, ResolverRequest{VaultPath: root, Query: "shared", Scope: c.scope, Kind: c.kind})
			tc.ok(err)
			got := make([]domain.VaultObjectKind, len(res.Candidates))
			for i, cand := range res.Candidates {
				got[i] = cand.ObjectKind
			}
			slices.Sort(got)
			slices.Sort(c.want)
			tc.want(slices.Equal(got, c.want), "scope=%s kind=%s got=%v want=%v", c.scope, c.kind, got, c.want)
		}
		proj := tc.check("candidates", "3", "ambiguous", "true", "index_status", "fresh")(svc.ResolveVaultObjectProjection(ctx, ResolverRequest{VaultPath: root, Query: "shared", Scope: "all", Kind: "all"}))
		tc.want(proj.Status == "partial", "status=%s", proj.Status)
		for _, want := range []string{"pinax note show", "pinax asset show", "pinax record adopt"} {
			tc.want(slices.ContainsFunc(proj.Actions, func(a domain.Action) bool { return strings.Contains(a.Command, want) }), "missing %q", want)
		}
		_ = os.Remove(filepath.Join(root, ".pinax", "index.sqlite"))
		for _, c := range []struct {
			scope, kind string
			wantKind    domain.VaultObjectKind
		}{
			{"registered", "note", domain.VaultObjectKindNote},
			{"assets", "asset", domain.VaultObjectKindAsset},
			{"adoptable", "file", domain.VaultObjectKindFile},
		} {
			res, err := svc.ResolveVaultObject(ctx, ResolverRequest{VaultPath: root, Query: "shared", Scope: c.scope, Kind: c.kind})
			tc.want(err == nil && res.Facts.IndexStatus == "missing" && len(res.Candidates) == 1 && res.Candidates[0].ObjectKind == c.wantKind, "fallback %+v => (%#v, %v)", c, res, err)
		}

		// Write and mutation guards (fresh vault: CreateNote above legitimately wrote the ledger).
		root = newTestVault(t, svc)
		writeFile(t, filepath.Join(root, "notes", "target-a.md"), "# Target A\n")
		writeFile(t, filepath.Join(root, "notes", "target-b.md"), "# Target B\n")
		res, err := svc.ResolveVaultObjectForWrite(ctx, ResolverRequest{VaultPath: root, Query: "target", Scope: "registered_or_adoptable", Kind: "all"})
		tc.errCode(err, domain.ErrorCodeVaultObjectRefAmbiguous)
		tc.want(len(res.Candidates) == 2, "candidates=%d", len(res.Candidates))
		ep := resolverWriteGuardErrorProjection("record.adopt", res, err)
		tc.want(ep.Status == "failed" && ep.Facts["candidates"] == "2", "ep=%#v", ep)
		tc.want(!fileExistsApp(filepath.Join(root, ".pinax", "records", "events.jsonl")), "write guard wrote ledger")
		writeFile(t, filepath.Join(root, "notes", "path-only.md"), "---\nschema_version: pinax.note.v1\ntitle: Path Only\n---\n\n# Path Only\n")
		res, err = svc.ResolveManagedObjectForMutation(ctx, ResolverRequest{VaultPath: root, Query: "notes/path-only.md", Scope: "registered", Kind: "note"})
		tc.want(domain.ErrorCode(err) == "identity_migration_required" && len(res.Candidates) == 1, "mutation guard=(%#v, %v)", res, err)
	})
}
