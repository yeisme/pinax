package render

import (
	"fmt"
	"strings"
	"testing"
)

func TestReaderDocumentCoreAndBudgets(t *testing.T) {
	t.Parallel()

	t.Run("keeps_paths_code_tables_html_and_legacy_redacts", func(t *testing.T) {
		t.Parallel()
		body := "# 概述\n\nParagraph with /Users/yeisme/secret/path and `code` inline.\n\n```go\nfunc main() { println(1) }\n```\n\n| Col A | Col B |\n| --- | --- |\n| 一 | 二 |\n| 三 | 四 |\n\n> quote text\n\n<script>alert(1)</script>\n\n- [x] done\n- [ ] todo\n\n![alt](img.png)\n\n![](noalt.png)\n"
		doc, err := BuildReaderDocument(body)
		if err != nil {
			t.Fatal(err)
		}
		txt := collectAllText(doc.Blocks)
		for _, want := range []string{"概述", "/Users/yeisme/secret/path", "func main() { println(1) }", "一", "四", "quote text"} {
			if !strings.Contains(txt, want) {
				t.Fatalf("missing %q", want)
			}
		}
		if strings.Contains(txt, "[REDACTED]") || len(doc.Outline) != 1 || doc.Outline[0].Title != "概述" {
			t.Fatalf("unexpected redaction or outline: %+v", doc.Outline)
		}
		types := map[string]bool{}
		for _, b := range doc.Blocks {
			types[b.Type] = true
		}
		for _, want := range []string{"heading", "paragraph", "code", "table", "quote", "unsupported", "list"} {
			if !types[want] {
				t.Errorf("missing block type %q", want)
			}
		}
		if !strings.Contains(Text(Build(Inputs{Body: "path /Users/x/y", Display: "body"})), "[REDACTED]") {
			t.Fatal("legacy agent view stopped redacting")
		}
	})

	t.Run("budget_errors_and_outline_paging", func(t *testing.T) {
		t.Parallel()
		if _, err := BuildReaderDocument(strings.Repeat("a", 8*1024*1024+1)); err == nil || err.(*ReaderBudgetError).Code != "document_too_large" {
			t.Fatalf("oversized source err = %v", err)
		}
		if _, err := BuildReaderDocument(strings.Repeat("- item\n", 70000)); err == nil || err.(*ReaderBudgetError).Code != "document_budget_exceeded" {
			t.Fatalf("node budget err = %v", err)
		}
		var b strings.Builder
		for i := range 600 {
			fmt.Fprintf(&b, "## Heading %s\n\ntext\n\n", strings.Repeat("h", i%7+1))
		}
		doc, err := BuildReaderDocument(b.String())
		if err != nil {
			t.Fatal(err)
		}
		p1, next := ReaderOutlinePage(doc, 0)
		p2, next2 := ReaderOutlinePage(doc, next)
		if len(p1) != ReaderOutlinePageSize || len(p2) != 88 || next2 != 0 || LocateReaderAnchor(doc, p1[0].Anchor) < 0 || LocateReaderAnchor(doc, "missing") != -1 {
			t.Fatalf("outline paging failed: %d/%d next2=%d", len(p1), len(p2), next2)
		}
	})

	t.Run("owner_fences_and_truncation", func(t *testing.T) {
		t.Parallel()
		fences := map[string]func(string) FenceResult{
			"pinax-fake": func(arg string) FenceResult {
				if arg == "fail" {
					return FenceResult{ErrorCode: "fake_unavailable", NextAction: "pinax fake repair"}
				}
				return FenceResult{Payload: map[string]any{"count": 2, "rows": []any{"a", "b"}}}
			},
			"pinax-big": func(string) FenceResult { return FenceResult{Payload: make([]any, 150)} },
		}
		okDoc, err := BuildReaderDocumentWithFences("```pinax-fake\nok\n```\n", fences)
		if err != nil || okDoc.Blocks[0].Type != "fence" || okDoc.Blocks[0].Fence != "pinax-fake" {
			t.Fatalf("fence ok failed: err=%v node=%+v", err, okDoc.Blocks)
		}
		failDoc, err := BuildReaderDocumentWithFences("```pinax-fake\nfail\n```\n", fences)
		if err != nil || failDoc.Blocks[0].Type != "fence_failed" || failDoc.Blocks[0].ErrorCode != "fake_unavailable" {
			t.Fatalf("fence fail: err=%v node=%+v", err, failDoc.Blocks)
		}
		rawDoc, err := BuildReaderDocumentWithFences("```text\nplain\n```\n", fences)
		if err != nil || rawDoc.Blocks[0].Type != "code" {
			t.Fatalf("unregistered fence changed: %+v", rawDoc.Blocks)
		}
		bigDoc, err := BuildReaderDocumentWithFences("```pinax-big\nx\n```\n", fences)
		if err != nil {
			t.Fatal(err)
		}
		page := PaginateReaderDocument(bigDoc, ReaderPagePosition{})
		if page.Complete || len(page.Warnings) == 0 {
			t.Fatalf("truncated fence reported complete: %+v", page)
		}
	})
}

func TestReaderDocumentPaginationAndContinuations(t *testing.T) {
	t.Parallel()

	t.Run("multi_page_anchors_unique_and_complete", func(t *testing.T) {
		t.Parallel()
		body := "# Title\n\n" + strings.Repeat("Paragraph "+strings.Repeat("段", 40)+"\n\n", 1200)
		doc, err := BuildReaderDocument(body)
		if err != nil {
			t.Fatal(err)
		}
		pages, nodes := paginateAll(t, doc, 200)
		seen := map[string]bool{}
		for _, n := range nodes {
			if seen[n.Anchor] {
				t.Fatalf("duplicate anchor %q", n.Anchor)
			}
			seen[n.Anchor] = true
		}
		if len(pages) < 2 || !pages[len(pages)-1].Complete || len(seen) != len(doc.Blocks) {
			t.Fatalf("pages=%d seen=%d blocks=%d", len(pages), len(seen), len(doc.Blocks))
		}
	})

	t.Run("oversized_code_block_reassembles", func(t *testing.T) {
		t.Parallel()
		src := strings.Repeat("字", 300*1024)
		doc, err := BuildReaderDocument("leading paragraph\n\n```text\n" + src + "\n```\n\ntrailing paragraph\n")
		if err != nil {
			t.Fatal(err)
		}
		pages, nodes := paginateAll(t, doc, 50)
		var out strings.Builder
		var sawLead, sawTrail, sawLast bool
		for _, n := range nodes {
			switch {
			case n.Type == "continuation":
				if n.BlockAnchor != doc.Blocks[1].Anchor {
					t.Fatalf("bad block anchor %q", n.BlockAnchor)
				}
				out.WriteString(n.Text)
				if n.LastFragment {
					sawLast = true
				}
			case n.Text == "leading paragraph":
				sawLead = true
			case n.Text == "trailing paragraph":
				sawTrail = true
			}
		}
		if !pages[len(pages)-1].Complete || !sawLead || !sawTrail || !sawLast || out.String() != src+"\n" {
			t.Fatalf("reassembly failed: lead=%v trail=%v last=%v len=%d/%d", sawLead, sawTrail, sawLast, out.Len(), len(src)+1)
		}
	})

	t.Run("normal_and_structural_blocks_move_whole", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, tail, wantType string
		}{
			{"paragraph", "abcdefghij\n", "paragraph"},
			{"quote", "> first\n> second\n", "quote"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				doc, err := BuildReaderDocument(strings.Repeat("a", 262140) + "\n\n" + tc.tail)
				if err != nil {
					t.Fatal(err)
				}
				pages, nodes := paginateAll(t, doc, 10)
				found := false
				for _, n := range nodes {
					if n.Type == tc.wantType && (tc.wantType != "paragraph" || n.Text == "abcdefghij") {
						found = true
					}
					if n.Type == "continuation" && n.OriginalType == tc.wantType {
						t.Fatalf("small %s was fragmented", tc.wantType)
					}
				}
				if !pages[len(pages)-1].Complete || !found {
					t.Fatalf("tail %s lost", tc.wantType)
				}
			})
		}
	})

	t.Run("edge_cases_terminate_within_budget", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			body string
		}{
			{"large_list", strings.Repeat("- list item text\n", 800)},
			{"oversized_list_item", "- " + strings.Repeat("项", 120*1024) + "\n- tail\n"},
			{"table_continuation", "| " + strings.Repeat("H", 200) + " | B |\n| --- | --- |\n" + strings.Repeat("| "+strings.Repeat("c", 1000)+" | x |\n", 400)},
			{"header_only_table", "| Col A | Col B |\n| --- | --- |\n"},
			{"ref_flood", strings.Repeat("[link](https://example.invalid/p) ", 600)},
			{"oversized_ref", "[" + strings.Repeat("r", 300*1024) + "](https://example.invalid)"},
			{"entities_and_amps", strings.Repeat("a &amp; &#x1F600; &#12345; & b ", 12000)},
			{"inline_code_boundary", strings.Repeat("a ", 131060) + "`indivisible_code_token_here` tail"},
			{"nested_task_and_image", "- parent\n  - [x] child ![alt](a.png)\n\n| ![h](h.png) | B |\n| --- | --- |\n| ![c](c.png) | d |\n"},
			{"heading_anchors_unicode", "# 同名标题\n\n# 同名标题\n\n> ## 嵌套标题\n"},
			{"multiline_html", "<div>\nline 1\nline 2\n</div>\n"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				doc, err := BuildReaderDocument(tc.body)
				if err != nil {
					t.Fatalf("BuildReaderDocument: %v", err)
				}
				pages, nodes := paginateAll(t, doc, 100)
				if len(nodes) == 0 || (tc.name != "oversized_ref" && !pages[len(pages)-1].Complete) {
					t.Fatalf("%s incomplete: pages=%d nodes=%d", tc.name, len(pages), len(nodes))
				}
			})
		}
	})
}
