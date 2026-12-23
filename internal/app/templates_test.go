package app

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
	"github.com/yeisme/pinax/internal/templateengine"
)

func journalTestSvc(t *testing.T) (*Service, string) {
	t.Helper()
	svc := NewService().WithNowFunc(func() time.Time { return time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC) })
	return svc, newTestVault(t, svc)
}

func TestBuiltInTemplatesInspectCatalogAndLifecycle(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()

	t.Run("inspect_blocks_catalog_and_recommend", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		for _, c := range []struct{ name, engine, kind string }{
			{"note", templateengine.EngineSimple, ""},
			{"journal.daily", templateengine.EngineGoTemplate, "journal_template"},
			{"decision.record", templateengine.EngineGoTemplate, "note_template"},
			{"index.home", templateengine.EngineGoTemplate, "index_template"},
		} {
			p := tc.check("engine", c.engine)(svc.InspectTemplate(ctx, TemplateRequest{VaultPath: root, Name: c.name}))
			if c.kind != "" {
				mustFact(t, p, "kind", c.kind)
			}
		}
		body, err := loadTemplate(root, "journal.daily")
		tc.ok(err)
		blocks, err := templateengine.InspectManagedBlocks(body)
		tc.want(err == nil && len(blocks) >= 2 && slices.ContainsFunc(blocks, func(b templateengine.ManagedBlock) bool { return b.Name == "daily-captures" }), "blocks=%#v err=%v", blocks, err)
		for _, name := range []string{"decision.record", "meeting.notes", "learning.video", "index.home", "index.decisions", "index.learning", "index.meetings", "index.research"} {
			tc.check("scenario_id", "*", "pack", "*")(svc.InspectTemplate(ctx, TemplateRequest{VaultPath: root, Name: name}))
		}
		lv := tc.proj(svc.InspectTemplate(ctx, TemplateRequest{VaultPath: root, Name: "learning.video"}))
		tc.want(lv.Data.(map[string]any)["metadata"].(templateengine.Metadata).VariableSchema["url"].Required, "learning.video must require url")
		tc.check("templates", "!0")(svc.ListTemplateCatalog(ctx, TemplateRequest{VaultPath: root}))
		tc.check("filter.pack", "engineering")(svc.ListTemplateCatalog(ctx, TemplateRequest{VaultPath: root, Pack: "engineering"}))
		rec := tc.check("primary", "*")(svc.RecommendTemplate(ctx, TemplateRequest{VaultPath: root, Intent: "architecture decision adr"}))
		tc.want(len(rec.Actions) > 0, "recommend missing actions")
		tc.check("primary", "*")(svc.RecommendTemplate(ctx, TemplateRequest{VaultPath: root, Intent: "unmatched random intent xyz"}))
	})

	t.Run("create_override_preview_and_system_index_exclusion", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		p := tc.check("template", "decision.record", "template_use_id", "*", "scenario_id", "*")(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Use SQLite", Template: "decision.record"}))
		tc.want(fileExistsApp(filepath.Join(root, filepath.FromSlash(p.Facts["path"]))), "created note missing")

		tc.proj(svc.CreateTemplate(ctx, TemplateRequest{VaultPath: root, Name: "decision.record", Body: "---\nschema_version: pinax.template.v2\nengine: go-template\nkind: note_template\ntitle: Custom ADR\n---\n\n# {{ .Title }}\n", Overwrite: true}))
		tc.check("source", "vault-local", "lifecycle", "*")(svc.InspectTemplate(ctx, TemplateRequest{VaultPath: root, Name: "decision.record"}))

		root2 := newTestVault(t, svc)
		tc.check("read_only", "true")(svc.PreviewTemplate(ctx, TemplateRequest{VaultPath: root2, Name: "journal.daily"}))
		tc.fail("template_index_required")(svc.PreviewTemplate(ctx, TemplateRequest{VaultPath: root2, Name: "index.decisions"}))
		tc.want(!fileExistsApp(filepath.Join(root2, ".pinax", "index.sqlite")), "read-only preview wrote index.sqlite")
		tc.proj(svc.RebuildIndex(ctx, VaultRequest{VaultPath: root2}))
		for _, idxTmpl := range []string{"index.home", "index.decisions", "index.learning", "index.meetings", "index.research"} {
			tc.check("writes", "false")(svc.PreviewTemplate(ctx, TemplateRequest{VaultPath: root2, Name: idxTmpl}))
		}

		root3 := t.TempDir()
		writeFile(t, filepath.Join(root3, "index", "home.md"), noteMD("note_idx", "Home", "kind: index\ntags: [index]", "# Home\n"))
		writeFile(t, filepath.Join(root3, "notes", "real.md"), noteMD("note_real", "Real", "kind: note\ntags: [work]", "# Real\n"))
		tc.check("notes", "1")(svc.ListNotes(ctx, VaultRequest{VaultPath: root3}))
	})

	t.Run("durable_source_detection_and_plans", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		noteBody := noteMD("note_gh", "owner/repo", "tags: [github]", "See https://github.com/yeisme/pinax for details.\n")
		writeFile(t, filepath.Join(root, "notes", "repo.md"), noteBody)
		info, ok := durableSourceInfo(parseNote("notes/repo.md", noteBody))
		tc.want(ok && info.Owner == "yeisme" && info.Repo == "pinax", "info=%#v ok=%v", info, ok)
		metaOps := tc.proj(svc.PlanMetadata(ctx, MetadataPlanRequest{VaultPath: root})).Data.(map[string]any)["operations"].([]domain.PlanOperation)
		tc.want(slices.ContainsFunc(metaOps, func(op domain.PlanOperation) bool { return op.Kind == "source_metadata" }), "missing source_metadata")
		orgOps := tc.proj(svc.PlanOrganize(ctx, VaultRequest{VaultPath: root})).Data.(map[string]any)["operations"].([]domain.PlanOperation)
		tc.want(slices.ContainsFunc(orgOps, func(op domain.PlanOperation) bool {
			return op.Kind == "source_move" && strings.HasPrefix(op.Target, "sources/github/")
		}) &&
			slices.ContainsFunc(orgOps, func(op domain.PlanOperation) bool { return op.Kind == "source_review" }), "missing source_move/source_review")
	})
}

func TestJournalTemplatesDailyAndIndexPages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("daily_create_preserve_and_capture_blocks", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root := journalTestSvc(t)
		tc.check("path", "daily/2026-06-08.md", "template", "journal.daily")(svc.DailyShow(ctx, DailyRequest{VaultPath: root, Date: "2026-06-08", Template: "journal.daily"}))
		path := filepath.Join(root, "daily", "2026-06-08.md")
		body := readFile(t, path)
		tc.has(body, "title: Daily-2026-06-08", "## Today's Focus", "<!-- pinax:managed name=daily-captures -->")
		mod := body + "\n用户手写内容\n"
		writeFile(t, path, mod)
		tc.proj(svc.DailyShow(ctx, DailyRequest{VaultPath: root, Date: "2026-06-08", Template: "journal.daily"}))
		tc.want(readFile(t, path) == mod, "existing daily rewritten")

		svc2, root2 := journalTestSvc(t)
		tc.check("daily_index_status", "updated")(svc2.CreateNote(ctx, CreateNoteRequest{VaultPath: root2, Title: "Capture", Slug: "capture", Body: "body", Tags: []string{"pinax"}}))
		svc3, root3 := journalTestSvc(t)
		writeFile(t, filepath.Join(root3, "daily", "2026-06-08.md"), noteMD("note_daily", "Daily", "tags: []\nfolder: daily\nkind: daily", "# Daily\n"))
		p := tc.check("daily_index_status", "managed_block_missing")(svc3.CreateNote(ctx, CreateNoteRequest{VaultPath: root3, Title: "Capture", Slug: "capture", Body: "body"}))
		tc.want(p.Status == "partial", "status=%s", p.Status)
	})

	t.Run("index_page_preview_create_refresh_and_canonical_id", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root := journalTestSvc(t)
		tc.check("writes", "false")(svc.PreviewIndexPage(ctx, IndexPageRequest{VaultPath: root, Name: "home", Template: "index.home"}))
		tc.want(!fileExistsApp(filepath.Join(root, "index", "home.md")), "preview created file")
		tc.check("path", "index/home.md", "managed_blocks", "*")(svc.CreateIndexPage(ctx, IndexPageRequest{VaultPath: root, Name: "home", Template: "index.home"}))
		path := filepath.Join(root, "index", "home.md")
		writeFile(t, path, readFile(t, path)+"\n用户备注\n")
		tc.proj(svc.RefreshIndexPage(ctx, IndexPageRequest{VaultPath: root, Name: "home", Template: "index.home"}))
		tc.has(readFile(t, path), "用户备注", "<!-- pinax:managed name=recent -->")

		root4 := t.TempDir()
		_, rel4, _, err := ensureJournalNote(root4, DailyRequest{Date: "2026-07-10"})
		tc.ok(err)
		tc.want(identity.Classify(parseNote(rel4, readFile(t, filepath.Join(root4, filepath.FromSlash(rel4)))).ID) == identity.IDClassCanonical, "non-canonical id")
	})
}
