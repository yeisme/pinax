package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/app/searchops"
	"github.com/yeisme/pinax/internal/domain"
)

func TestSQLParserSchemaQueryAndDataviewContracts(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()

	t.Run("sql_parser_and_explain", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		ast, err := searchops.ParseSQL(`SELECT status, COUNT(*) AS total, MIN(priority) AS min_priority, MAX(updated_at) AS newest FROM notes WHERE status IN ("active", "done") AND priority >= 2 AND due IS NOT EMPTY GROUP BY status ORDER BY total DESC LIMIT 10`)
		tc.want(err == nil && ast.Limit == 10 && len(ast.Groups) == 1 && len(ast.Select) == 4 && ast.Select[1].Aggregate == domain.QueryAggregateCount && ast.Filters[0].Operator == domain.QueryOperatorIn && ast.Filters[2].Operator == domain.QueryOperatorIsNotEmpty, "ast=%#v err=%v", ast, err)
		for _, src := range []domain.QuerySource{domain.QuerySourceTasks, domain.QuerySourceLinks, domain.QuerySourceBacklinks, domain.QuerySourceAssets} {
			a, err := searchops.ParseSQL(`SELECT title FROM ` + string(src) + ` WHERE EXISTS target LIMIT 5`)
			tc.want(err == nil && a.Source == src && a.Filters[0].Operator == domain.QueryOperatorExists, "src=%s err=%v", src, err)
		}
		for _, c := range []struct{ sql, code string }{
			{`SELECT env(secret) FROM notes`, "sql_forbidden_function"},
			{`SELECT title FROM notes JOIN tasks ON tasks.note_id = notes.note_id`, "sql_unsupported_clause"},
			{`SELECT title FROM files`, "sql_unsupported_source"},
		} {
			_, err := searchops.ParseSQL(c.sql)
			tc.errCode(err, c.code)
		}
		p := tc.check("columns", "title,status", "limit", "10")(svc.QueryExplain(t.Context(), QueryRequest{SQL: `SELECT title, status FROM notes WHERE status = "active" LIMIT 10`}))
		tc.want(p.Command == "query.explain", "cmd=%s", p.Command)
	})

	t.Run("database_schema_contracts", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		writeFile(t, filepath.Join(root, "notes", "typed.md"), noteMD("note_typed", "Typed", "status: active\npublished: maybe\nhomepage: not a url\ntopics: pinax,work", "rating:: 4\n"))
		for _, c := range []struct {
			req  DatabaseSchemaRequest
			code string
		}{
			{DatabaseSchemaRequest{VaultPath: root, Name: "status", Type: "select", Values: []string{"bad]"}}, "invalid_tag"},
			{DatabaseSchemaRequest{VaultPath: root, Name: "published", Type: "object"}, "property_type_unsupported"},
		} {
			tc.fail(c.code)(svc.DatabaseSchemaSet(ctx, c.req))
			tc.want(!fileExistsApp(filepath.Join(root, ".pinax", "schema-overrides.json")), "wrote schema on error")
		}
		tc.check("validation_status", "warnings", "invalid_values", "1")(svc.DatabaseSchemaSet(ctx, DatabaseSchemaRequest{VaultPath: root, Name: "published", Type: "checkbox"}))
		tc.proj(svc.DatabaseSchemaSet(ctx, DatabaseSchemaRequest{VaultPath: root, Name: "topics", Type: "multi_select", Values: []string{"pinax", "work"}}))
		tc.proj(svc.DatabaseSchemaSet(ctx, DatabaseSchemaRequest{VaultPath: root, Name: "homepage", Type: "url"}))
		var reg map[string]any
		tc.ok(json.Unmarshal([]byte(readFile(t, filepath.Join(root, ".pinax", "schema-overrides.json"))), &reg))
		tc.want(len(reg["properties"].(map[string]any)) == 3, "reg=%#v", reg)
		tc.check("properties", "3")(svc.DatabaseSchemaList(ctx, VaultRequest{VaultPath: root}))
		tc.check("type", "url", "validation_status", "warnings")(svc.DatabaseSchemaShow(ctx, DatabaseSchemaRequest{VaultPath: root, Name: "homepage"}))
		tc.fail("property_schema_not_found")(svc.DatabaseSchemaShow(ctx, DatabaseSchemaRequest{VaultPath: root, Name: "missing"}))
	})

	t.Run("query_run_views_and_object_identity", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Active", Body: "priority:: 2\ndue:: 2026-06-21\nsecret:: hidden\n", Status: "active", Tags: []string{"pinax"}}))
		tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Done", Body: "priority:: 1\ndue:: 2026-06-22\n", Status: "done", Tags: []string{"other"}}))
		_ = os.Remove(filepath.Join(root, ".pinax", "index.sqlite"))
		tc.fail("index_required")(svc.QueryRun(ctx, QueryRequest{VaultPath: root, SQL: `SELECT title FROM notes`}))
		tc.check("rows", "1", "index_loaded", "lazy_rebuild")(svc.QueryRun(ctx, QueryRequest{VaultPath: root, SQL: `SELECT title, status FROM notes WHERE status = "active" AND tags CONTAINS "pinax" LIMIT 5`, LazyIndex: true}))
		p1 := tc.check("has_more", "true", "next_cursor", "*")(svc.QueryRun(ctx, QueryRequest{VaultPath: root, SQL: `SELECT title FROM notes ORDER BY title ASC LIMIT 1`}))
		row1 := p1.Data.(map[string]any)["result"].(domain.TableResult).Rows[0]
		tc.want(row1.Note.Body == "" && row1.Values["secret"].String() == "", "leaked: %#v", row1)
		tc.check("has_more", "false")(svc.QueryRun(ctx, QueryRequest{VaultPath: root, SQL: `SELECT title FROM notes ORDER BY title ASC LIMIT 1`, Cursor: p1.Facts["next_cursor"]}))
		for _, v := range []ViewRequest{
			{VaultPath: root, Name: "table-v", Kind: "table", Query: `SELECT title, status, due FROM notes LIMIT 10`, Columns: []string{"title", "status", "due"}},
			{VaultPath: root, Name: "list-v", Display: "list", Query: `SELECT title, status FROM notes LIMIT 10`},
			{VaultPath: root, Name: "board-v", Kind: "board", Query: `SELECT title, status FROM notes LIMIT 10`, BoardColumn: "status"},
			{VaultPath: root, Name: "cal-v", Kind: "calendar", Query: `SELECT title, due FROM notes LIMIT 10`, CalendarField: "due"},
		} {
			tc.proj(svc.SaveDatabaseView(ctx, v))
			rp := tc.check("rows", "2", "database_tab.view", v.Name)(svc.RenderDatabaseView(ctx, ViewRequest{VaultPath: root, Name: v.Name}))
			r := rp.Data.(map[string]any)["render"].(domain.DatabaseViewRender)
			tc.want(rp.Command == "database.view.render" && (v.Kind != "board" || len(r.Board.Columns) == 2) && (v.Kind != "calendar" || len(r.Calendar.Events) == 2), "render %s=%#v", v.Name, r)
		}
		_, _ = svc.SaveDatabaseView(ctx, ViewRequest{VaultPath: root, Name: "bad-cal", Kind: "calendar", Query: `SELECT title FROM notes`})
		tc.fail("calendar_field_required")(svc.RenderDatabaseView(ctx, ViewRequest{VaultPath: root, Name: "bad-cal"}))

		root2 := t.TempDir()
		srcID, tgtID := "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101", "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0102"
		writeFile(t, filepath.Join(root2, "notes", "source.md"), noteMD(srcID, "Source", "tags: [pinax]\nkind: reference", "[[Target]]\n"))
		writeFile(t, filepath.Join(root2, "notes", "target.md"), noteMD(tgtID, "Target", "kind: reference", "# Target\n"))
		for _, p := range []domain.Projection{
			tc.proj(svc.QueryRun(ctx, QueryRequest{VaultPath: root2, SQL: `SELECT object_id, note_id, path FROM notes WHERE title = "Source"`, LazyIndex: true})),
			tc.proj(svc.DataviewRun(ctx, DataviewRequest{VaultPath: root2, Query: "TABLE object_id, note_id, path FROM #pinax", LazyIndex: true})),
		} {
			row := p.Data.(map[string]any)["result"].(domain.TableResult).Rows[0]
			tc.want(row.Values["object_id"].String() == srcID && row.Values["path"].String() == "notes/source.md", "row=%#v", row)
		}
		relRow := tc.proj(svc.QueryRun(ctx, QueryRequest{VaultPath: root2, SQL: "SELECT source_object_id, target_object_id FROM relations", LazyIndex: true})).Data.(map[string]any)["result"].(domain.TableResult).Rows[0]
		tc.want(relRow.Values["source_object_id"].String() == srcID && relRow.Values["target_object_id"].String() == tgtID, "rel=%#v", relRow)
	})
}

func TestSearchFastPathAndLinkGraphContracts(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()

	t.Run("search_fast_path_equivalence", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		notesDir := filepath.Join(root, "notes", "index")
		writeFile(t, filepath.Join(notesDir, "alpha.md"), noteMD("note_alpha", "Alpha Architecture", "tags: [arch, go]\nstatus: active\nkind: reference", "Fast path keyword quantum_7.\n"))
		writeFile(t, filepath.Join(notesDir, "beta.md"), noteMD("note_beta", "Beta Notes", "tags: [go]\nstatus: active\nkind: fleeting", "Mentioning quantum_7 and sqlite.\n"))
		writeFile(t, filepath.Join(notesDir, "gamma.md"), noteMD("note_gamma", "Gamma Draft", "tags: [draft]\nstatus: archived\nkind: fleeting", "Unrelated.\n"))
		tc.proj(svc.RebuildIndex(ctx, VaultRequest{VaultPath: root}))
		for _, req := range []SearchRequest{
			{VaultPath: root, Query: "quantum_7", LazyIndex: "off"},
			{VaultPath: root, Query: "quantum_7", Tags: []string{"arch"}, LazyIndex: "off"},
			{VaultPath: root, Status: "active", Sort: "title", LazyIndex: "off"},
			{VaultPath: root, Query: "sqlite", Limit: 5, LazyIndex: "off"},
		} {
			fastRes, err := svc.SearchNotes(ctx, req)
			tc.ok(err)
			idxReq := req
			idxReq.Engine = "index"
			idxRes, err := svc.SearchNotes(ctx, idxReq)
			tc.ok(err)
			tc.want(fastRes.Total == idxRes.Total && fastRes.Returned == idxRes.Returned && reflect.DeepEqual(fastRes.Notes, idxRes.Notes) && fastRes.Engine == "index" && fastRes.IndexStatus == "fresh", "mismatch")
		}
		target := filepath.Join(notesDir, "gamma.md")
		writeFile(t, target, noteMD("note_gamma", "Gamma Draft", "tags: [draft]\nstatus: archived\nkind: fleeting", "Newly edited nebula_99 token.\n"))
		later := time.Now().Add(2 * time.Second)
		_ = os.Chtimes(target, later, later)
		edited, err := svc.SearchNotes(ctx, SearchRequest{VaultPath: root, Query: "nebula_99"})
		tc.want(err == nil && edited.Returned == 1 && edited.Notes[0].ID == "note_gamma", "edited=%#v err=%v", edited, err)
	})

	t.Run("linkgraph_contracts_and_rewrite_plan", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), newTestVault(t, svc)
		srcID, tgtID := "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101", "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0102"
		writeFile(t, filepath.Join(root, "notes", "source.md"), noteMD(srcID, "Source", "kind: reference", "See [[Target|Alias]], [[Target#Details]], [[Missing]], and [[Duplicate]].\n"))
		writeFile(t, filepath.Join(root, "notes", "target.md"), noteMD(tgtID, "Target", "aliases: [T]\nkind: reference", "# Target\n"))
		writeFile(t, filepath.Join(root, "notes", "dup-a.md"), noteMD("note_dup_a", "Duplicate", "kind: reference", "# Dup A\n"))
		writeFile(t, filepath.Join(root, "notes", "dup-b.md"), noteMD("note_dup_b", "Duplicate", "kind: reference", "# Dup B\n"))
		writeFile(t, filepath.Join(root, "notes", "orphan.md"), noteMD("note_orphan", "Orphan", "kind: reference", "# Orphan\n"))
		links := tc.check("ambiguous", "1", "broken", "1", "compat.wikilink", "supported", "repair_mode", "plan_only", "engine", "*")(svc.NoteLinks(ctx, NoteLinkRequest{VaultPath: root, NoteRef: srcID}))
		tc.want(links.Status == "partial" && len(links.Actions) > 0, "links=%#v", links)
		tc.has(links.Actions[0].Command, "pinax repair plan")
		for _, l := range links.Data.(map[string]any)["links"].([]domain.NoteLink) {
			tc.want(l.SourceObjectID == srcID && (l.Target != "Target" || l.TargetObjectID == tgtID) && (l.Target != "Duplicate" || (l.Status == string(domain.LinkStatusAmbiguous) && l.TargetObjectID == "")), "link=%#v", l)
		}
		tc.check("links", "1", "resolved", "0")(svc.QueryOutgoingLinks(ctx, NoteLinkGraphRequest{VaultPath: root, NoteRef: srcID, BrokenOnly: true}))
		tc.check("links", "0")(svc.QueryOutgoingLinks(ctx, NoteLinkGraphRequest{VaultPath: root, NoteRef: srcID, Kind: "markdown"}))
		tc.check("compat.backlink", "supported", "backlinks", "!0")(svc.NoteBacklinks(ctx, NoteLinkRequest{VaultPath: root, NoteRef: "Target"}))
		for _, c := range []struct{ mode, want string }{{"full", "3"}, {"no-incoming", "4"}, {"no-outgoing", "4"}} {
			tc.check("orphans", c.want)(svc.QueryOrphans(ctx, NoteOrphansRequest{VaultPath: root, Mode: c.mode}))
		}
		sum, err := svc.GraphSummary(ctx, root)
		tc.want(err == nil && sum.TotalNotes == 5 && sum.Broken == 1 && sum.Ambiguous == 1 && sum.Facts["compat.graph"] == "supported", "sum=%#v err=%v", sum, err)

		root2 := t.TempDir()
		srcPath := filepath.Join(root2, "notes", "source.md")
		writeFile(t, srcPath, noteMD(srcID, "Source", "kind: reference", "[[Target]]\n"))
		writeFile(t, filepath.Join(root2, "notes", "target.md"), noteMD(tgtID, "Target", "kind: reference", "# Target\n"))
		tc.proj(svc.IndexRefresh(ctx, IndexRefreshRequest{VaultPath: root2}))
		tc.check("link_rewrite_operations", "1")(svc.RenameNote(ctx, NoteMutationRequest{VaultPath: root2, NoteRef: tgtID, Title: "Renamed"}))
		b := tc.proj(svc.QueryBacklinks(ctx, NoteBacklinkGraphRequest{VaultPath: root2, NoteRef: tgtID})).Data.(map[string]any)["backlinks"].([]domain.NoteLink)
		tc.want(len(b) == 1 && b[0].TargetPath == "notes/renamed.md", "b=%#v", b)
		tc.check("link_rewrite_operations", "1")(svc.MoveNote(ctx, NoteMutationRequest{VaultPath: root2, NoteRef: tgtID, TargetDir: "archive"}))
		b = tc.proj(svc.QueryBacklinks(ctx, NoteBacklinkGraphRequest{VaultPath: root2, NoteRef: tgtID})).Data.(map[string]any)["backlinks"].([]domain.NoteLink)
		tc.want(b[0].TargetPath == "notes/archive/renamed.md", "b=%#v", b)
		tc.has(readFile(t, srcPath), "[[Target]]")

		root3 := t.TempDir()
		writeFile(t, filepath.Join(root3, "notes", "source.md"), noteMD(srcID, "Source", "kind: reference", "[[Target]]\n"))
		writeFile(t, filepath.Join(root3, "notes", "target.md"), noteMD(tgtID, "Target", "kind: reference", "# Target\n"))
		ops := tc.proj(svc.RenameNote(ctx, NoteMutationRequest{VaultPath: root3, NoteRef: tgtID, Title: "!!!"})).Data.(map[string]any)["link_rewrite_operations"].([]domain.PlanOperation)
		tc.want(len(ops) == 1 && ops[0].Target == filepath.ToSlash(filepath.Join("notes", deterministicShortID("!!!")+".md")), "ops=%#v", ops)
	})
}

func BenchmarkQueryPlannerPagination(b *testing.B) {
	ctx, root, svc := context.Background(), b.TempDir(), NewService()
	_, _ = svc.InitVault(ctx, InitVaultRequest{VaultPath: root, Title: "Vault"})
	for i := range 200 {
		status := "done"
		if i%2 == 0 {
			status = "active"
		}
		_, _ = svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: fmt.Sprintf("Note %d", i), Body: fmt.Sprintf("priority:: %d", i%5), Status: status})
	}
	_, _ = svc.RebuildIndex(ctx, VaultRequest{VaultPath: root})
	req := QueryRequest{VaultPath: root, SQL: `SELECT title, priority FROM notes WHERE status = "active" ORDER BY title ASC LIMIT 20`}
	b.ResetTimer()
	for range b.N {
		if _, err := svc.QueryRun(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}
