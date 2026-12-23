package searchops

import (
	"testing"

	"github.com/yeisme/pinax/internal/domain"
)

func TestExecuteQueryMatrix(t *testing.T) {
	t.Parallel()
	t.Run("aggregates_groups_pagination", func(t *testing.T) {
		t.Parallel()
		notes := []domain.Note{
			{Title: "A", Path: "notes/a.md", Status: "active", Body: "priority:: 2\ndue:: 2026-06-20\nSECRET"},
			{Title: "B", Path: "notes/b.md", Status: "active", Body: "priority:: 5\ndue:: 2026-06-21\nSECRET"},
			{Title: "C", Path: "notes/c.md", Status: "done", Body: "priority:: 3\ndue:: 2026-06-22\nSECRET"},
		}
		ast, err := ParseSQL(`SELECT status, COUNT(*) AS total, MIN(priority) AS min_priority, MAX(priority) AS max_priority FROM notes WHERE priority >= 2 AND status IN ("active", "done") GROUP BY status ORDER BY total DESC LIMIT 1`)
		if err != nil {
			t.Fatal(err)
		}
		p1 := ExecuteQuery(notes, ast, QueryRequest{})
		if p1.RowCount() != 1 || !p1.Page.HasMore || p1.Rows[0].Note.Body != "" || p1.Rows[0].Values["total"].String() != "2" || p1.Rows[0].Values["min_priority"].String() != "2" || p1.Rows[0].Values["max_priority"].String() != "5" {
			t.Fatalf("page1 = %#v", p1)
		}
		p2 := ExecuteQuery(notes, ast, QueryRequest{Cursor: p1.Page.NextCursor})
		if p2.RowCount() != 1 || p2.Page.HasMore || p2.Rows[0].Values["status"].String() != "done" {
			t.Fatalf("page2 = %#v", p2)
		}
	})
	t.Run("typed_filters_and_tasks", func(t *testing.T) {
		t.Parallel()
		notes := []domain.Note{
			{ID: "note_a", Title: "A", Path: "notes/projects/a.md", Folder: "projects", Status: "active", Body: "priority:: 2\npublished:: true\ndue:: 2026-06-20\n- [ ] Draft #pinax due:: 2026-06-20 priority:: high ^task-a\n- [x] Done #pinax"},
			{ID: "note_b", Title: "B", Path: "notes/other/b.md", Folder: "other", Status: "done", Body: "priority:: 1\npublished:: false\n- [ ] Other #pinax"},
		}
		ast, err := ParseSQL(`SELECT title FROM notes WHERE priority > 1 AND published = true AND due IS NOT EMPTY`)
		if err != nil {
			t.Fatal(err)
		}
		if res := ExecuteQuery(notes, ast, QueryRequest{}); res.RowCount() != 1 || res.Rows[0].Values["title"].String() != "A" {
			t.Fatalf("typed = %#v", res)
		}
		taskAST, err := ParseSQL(`SELECT text, completed, due, priority, block_id FROM tasks WHERE folder = "projects" AND completed = false AND tags CONTAINS "pinax" LIMIT 5`)
		if err != nil {
			t.Fatal(err)
		}
		res := ExecuteQuery(notes, taskAST, QueryRequest{})
		if res.RowCount() != 1 || res.Rows[0].Note.Body != "" || res.Rows[0].Values["due"].String() != "2026-06-20" || res.Rows[0].Values["block_id"].String() != "task-a" {
			t.Fatalf("tasks = %#v", res)
		}
	})
	t.Run("links_backlinks_assets_relations_rollup", func(t *testing.T) {
		t.Parallel()
		notes := []domain.Note{
			{ID: "note_a", Title: "Alpha", Path: "notes/alpha.md", Status: "active", UpdatedAt: "2026-06-21", Body: "See [[Target]], [[Missing]], [[Dup]], ![Diagram](../assets/diagram.png)."},
			{ID: "note_t", Title: "Target", Path: "notes/target.md", Status: "active", UpdatedAt: "2026-06-22", Body: "Target."},
			{ID: "note_d1", Title: "Dup", Path: "notes/dup-a.md", Status: "done", UpdatedAt: "2026-06-20"},
			{ID: "note_d2", Title: "Dup", Path: "notes/dup-b.md", Status: "done", UpdatedAt: "2026-06-19"},
		}
		for _, tc := range []struct {
			sql      string
			wantRows int
			col, val string
		}{
			{`SELECT source_path, target, status FROM links WHERE target = "Target" LIMIT 5`, 1, "status", "resolved"},
			{`SELECT source_path FROM backlinks WHERE target_path = "notes/target.md" LIMIT 5`, 1, "source_path", "notes/alpha.md"},
			{`SELECT path, media_type, linked_notes FROM assets WHERE media_type = "image" LIMIT 5`, 1, "path", "assets/diagram.png"},
			{`SELECT source_path, target, status FROM relations WHERE source_path = "notes/alpha.md" ORDER BY target ASC LIMIT 10`, 3, "status", "ambiguous"},
			{`SELECT status, COUNT(*) AS total, LATEST(updated_at) AS latest_updated FROM notes GROUP BY status ORDER BY status ASC LIMIT 10`, 2, "latest_updated", "2026-06-22"},
			{`SELECT STATUS_SUMMARY(status) AS status_summary FROM notes LIMIT 10`, 1, "status_summary", "active:2,done:2"},
		} {
			ast, err := ParseSQL(tc.sql)
			if err != nil {
				t.Fatalf("%s: %v", tc.sql, err)
			}
			res := ExecuteQuery(notes, ast, QueryRequest{})
			if res.RowCount() != tc.wantRows || res.Rows[0].Values[tc.col].String() != tc.val {
				t.Fatalf("%s => %#v", tc.sql, res)
			}
		}
	})
}

func TestParseDataviewMatrix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		query  string
		source domain.QuerySource
		limit  int
	}{
		{`TABLE title, status FROM #pinax WHERE contains(tags, "project") SORT updated_at DESC GROUP BY status LIMIT 5`, domain.QuerySourceNotes, 5},
		{"TABLE title, status\nFROM #pinax\nWHERE contains(tags, \"project\")\nSORT updated_at DESC\nGROUP BY status\nLIMIT 5", domain.QuerySourceNotes, 5},
		{`TASK FROM "projects" WHERE status = "active" LIMIT 3`, domain.QuerySourceTasks, 3},
		{"TASK\nFROM \"projects\"\nWHERE status = \"active\"\nLIMIT 3", domain.QuerySourceTasks, 3},
		{`LIST FROM #idea LIMIT 2`, domain.QuerySourceNotes, 2},
	} {
		ast, err := ParseDataview(tc.query)
		if err != nil || ast.Source != tc.source || ast.Limit != tc.limit {
			t.Fatalf("ParseDataview(%q) = (%#v, %v)", tc.query, ast, err)
		}
	}
	for _, bad := range []string{`DATAVIEWJS console.log("x")`, `TABLE env(secret) FROM #pinax`, `TABLE title FROM #pinax FLATTEN tags`} {
		if _, err := ParseDataview(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
