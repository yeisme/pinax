package templateengine

import (
	"context"
	"strings"
	"testing"
)

func TestRenderTemplateEngine(t *testing.T) {
	t.Parallel()
	eng := New()

	cases := []struct {
		name     string
		doc      TemplateDocument
		ctx      Context
		wants    []string
		wantCode string
	}{
		{
			name:  "go_features",
			doc:   TemplateDocument{Name: "b", Engine: EngineGoTemplate, Body: "# {{ .Title | upper }}\n{{ if .Vars.url }}link: {{ .Vars.url }}{{ end }}\n{{ range .Tags }}- {{ . }}\n{{ end }}"},
			ctx:   Context{Title: "weekly", Tags: []string{"pinax", "sync"}, Vars: map[string]string{"url": "https://example.test"}},
			wants: []string{"# WEEKLY", "link: https://example.test", "- pinax", "- sync"},
		},
		{
			name:  "pure_helpers",
			doc:   TemplateDocument{Name: "h", Engine: EngineGoTemplate, Body: "slug={{ slug .Title }}\ndate={{ date \"2006-01-02\" }}\nyaml={{ yaml .Vars }}\njson={{ json .Vars }}\nquote={{ quote .Title }}"},
			ctx:   Context{Title: "Go 模板学习", Vars: map[string]string{"client": "Acme"}},
			wants: []string{"slug=go-模板学习", "date=20", "client: Acme", `"client":"Acme"`, `quote="Go 模板学习"`},
		},
		{
			name:  "simple_legacy",
			doc:   TemplateDocument{Name: "s", Engine: EngineSimple, Body: "# {{title}}\n{{date}} {{project}} {{tags}} {{client}}"},
			ctx:   Context{Title: "客户会议", Date: "2026-06-08", Project: "research", Tags: []string{"pinax", "sync"}, Vars: map[string]string{"client": "Acme"}},
			wants: []string{"# 客户会议", "2026-06-08 research pinax, sync Acme"},
		},
		{name: "go_missing_key", doc: TemplateDocument{Name: "m", Engine: EngineGoTemplate, Body: "{{ .Vars.client }}"}, ctx: Context{Vars: map[string]string{}}, wantCode: "template_variable_missing"},
		{name: "simple_missing_var", doc: TemplateDocument{Name: "sm", Engine: EngineSimple, Body: "{{client}}"}, ctx: Context{Vars: map[string]string{}}, wantCode: "template_variable_missing"},
		{name: "unsafe_func", doc: TemplateDocument{Name: "u", Engine: EngineGoTemplate, Body: `{{ env "HOME" }}`}, wantCode: "template_parse_failed"},
		{name: "dynamic_query_func", doc: TemplateDocument{Name: "q", Engine: EngineGoTemplate, Body: `{{ query "SELECT 1" }}`}, wantCode: "template_parse_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := eng.Render(tc.doc, tc.ctx)
			if tc.wantCode != "" {
				if ErrorCode(err) != tc.wantCode {
					t.Fatalf("code=%q want %q (err=%v)", ErrorCode(err), tc.wantCode, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			for _, w := range tc.wants {
				if !strings.Contains(res.Body, w) {
					t.Fatalf("missing %q in %q", w, res.Body)
				}
			}
		})
	}
}

func TestDailyBoundedTemplate(t *testing.T) {
	t.Parallel()
	eng := New()
	vals := Context{Date: "2026-02-03", Title: "Daily", Vars: map[string]string{"many": strings.Repeat("字", 40)}}
	for _, tc := range []struct {
		name, body, engine string
		budget             int
		valid              bool
	}{
		{"fixed_date", `{{date "2006-01-02"}} {{.Date}}`, EngineGoTemplate, 64, true},
		{"output_cap", strings.Repeat("{{.Vars.many}}", 10), EngineGoTemplate, 256, false},
		{"input_cap", strings.Repeat("a", 300), EngineSimple, 256, false},
		{"simple_output_cap", strings.Repeat("{{many}}", 10), EngineSimple, 256, false},
		{"simple_valid", "# {{date}}", EngineSimple, 256, true},
		{"huge_printf", `{{printf "%1000000000s" ""}}`, EngineGoTemplate, 256, false},
		{"recursive", `{{define "l"}}{{template "l"}}{{end}}{{template "l"}}`, EngineGoTemplate, 256, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := eng.RenderBounded(context.Background(), TemplateDocument{Name: "daily", Body: tc.body, Engine: tc.engine}, vals, tc.budget)
			if tc.valid {
				if err != nil || len(res.Body) > tc.budget {
					t.Fatalf("RenderBounded: %v", err)
				}
				if tc.name == "fixed_date" && res.Body != "2026-02-03 2026-02-03" {
					t.Fatalf("got %q", res.Body)
				}
			} else if err == nil {
				t.Fatal("expected error")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := eng.RenderBounded(ctx, TemplateDocument{Name: "daily", Engine: EngineGoTemplate, Body: "hello"}, vals, 64); err == nil {
		t.Fatal("expected cancel error")
	}
}

func TestTemplateMetadataQueriesAndManagedBlocks(t *testing.T) {
	t.Parallel()
	doc, err := ParseDocument("query", "---\nschema_version: pinax.template.v2\nname: note.quick\ntitle: Quick\nengine: go-template\nkind: note_template\nuse_cases: [quick, scratch]\naliases: [q]\ndifficulty: starter\nstarter: true\noutput:\n  path_pattern: daily/{{ .Date }}.md\nvariables:\n  client:\n    required: true\n    description: 客户\ndefaults:\n  owner: Pinax\nqueries:\n  active:\n    language: sql\n    sql: SELECT title FROM notes LIMIT 5\n    max_rows: 5\n    required: true\n---\n# {{ .Title }}\n```pinax-sql recent\nSELECT title FROM notes LIMIT 3\n```\n{{ table .Queries.active }}\n{{ list .Queries.active \"title\" }}")
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	if doc.Engine != EngineGoTemplate || doc.Metadata.Output.PathPattern != "daily/{{ .Date }}.md" || doc.Metadata.Starter == nil || !*doc.Metadata.Starter || len(doc.Metadata.Queries) != 2 || strings.Contains(doc.Body, "pinax-sql") {
		t.Fatalf("unexpected doc: %#v", doc)
	}
	qRes := QueryResult{Columns: []string{"title", "status"}, Rows: []map[string]string{{"title": "A", "status": "active"}}}
	rendered, err := New().Render(doc, Context{Title: "Hi", Queries: map[string]QueryResult{"active": qRes}})
	if err != nil || !strings.Contains(rendered.Body, "| title | status |") || !strings.Contains(rendered.Body, "- A") {
		t.Fatalf("render query helpers: %v %q", err, rendered.Body)
	}
	legacy, err := ParseDocument("design", "---\nschema_version: pinax.template_design.v1\n---\n# {{title}}")
	if err != nil || legacy.Engine != EngineSimple || len(legacy.Issues) != 1 || legacy.Issues[0].Code != "template_design_legacy" {
		t.Fatalf("legacy = %#v err=%v", legacy, err)
	}
	if _, err := ParseDocument("bad", "---\nschema_version: pinax.template.v2\nengine: shell\n---\nbody"); ErrorCode(err) != "template_schema_invalid" {
		t.Fatalf("bad schema err=%v", err)
	}
	for _, pat := range []string{"/abs.md", "../out.md", ".pinax/a.md", ".git/a", "attachments/a.md", "vendor/a.md"} {
		if _, err := ParseDocument("bad", "---\nschema_version: pinax.template.v2\noutput:\n  path_pattern: "+pat+"\n---\nb"); ErrorCode(err) != "template_output_path_invalid" {
			t.Fatalf("pattern %q err=%v", pat, err)
		}
	}

	body := "before\n<!-- pinax:managed name=recent -->\nold\n<!-- /pinax:managed -->\nafter"
	if blocks, err := InspectManagedBlocks(body); err != nil || len(blocks) != 1 || blocks[0].Name != "recent" {
		t.Fatalf("InspectManagedBlocks: %v %#v", err, blocks)
	}
	patched, err := ReplaceManagedBlock(body, "recent", "new")
	if err != nil || !strings.Contains(patched, "new") || strings.Contains(patched, "old") {
		t.Fatalf("ReplaceManagedBlock: %v %q", err, patched)
	}
	if _, err := ReplaceManagedBlock("# none", "recent", "x"); ErrorCode(err) != "managed_block_missing" {
		t.Fatalf("missing err=%v", err)
	}
	if _, err := InspectManagedBlocks("<!-- pinax:managed name=r -->\na\n<!-- /pinax:managed -->\n<!-- pinax:managed name=r -->\nb\n<!-- /pinax:managed -->"); ErrorCode(err) != "managed_block_ambiguous" {
		t.Fatalf("ambiguous err=%v", err)
	}
	if _, err := InspectManagedBlocks("<!-- pinax:managed name=r -->\na"); ErrorCode(err) != "managed_block_unclosed" {
		t.Fatalf("unclosed err=%v", err)
	}
}
