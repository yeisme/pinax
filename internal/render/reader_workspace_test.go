package render

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestReaderWorkspaceOutlinePosition(t *testing.T) {
	body := "# First\r\n\r\n" + strings.Repeat("中", 1000) + "\r\n\r\n> ### Nested\r\n\r\nLast\r\n----\r\n\r\nEnd\r\n"
	doc, err := BuildReaderDocumentForWorkspace(body, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		title string
		level int
		line  string
	}{{"First", 1, "# First"}, {"Nested", 3, "> ### Nested"}, {"Last", 2, "Last"}}
	if len(doc.Outline) != len(want) {
		t.Fatalf("outline = %#v", doc.Outline)
	}
	for i, row := range doc.Outline {
		ratio := float64(strings.Index(body, want[i].line)) / float64(len(body))
		if row.Title != want[i].title || row.Level != want[i].level || row.PositionRatio == nil || *row.PositionRatio != ratio || LocateReaderAnchor(doc, row.Anchor) < 0 {
			t.Fatalf("outline row %d = %#v, want ratio %v and a valid anchor", i, row, ratio)
		}
	}
	encoded, err := json.Marshal(doc.Outline[0])
	if err != nil || !strings.Contains(string(encoded), `"position_ratio":0`) {
		t.Fatalf("first outline row in JSON = %s (%v)", encoded, err)
	}
	legacy, err := BuildReaderDocument(body)
	if err != nil || legacy.Outline[0].PositionRatio != nil || !reflect.DeepEqual(legacy.Blocks, doc.Blocks) {
		t.Fatalf("legacy projection drift: %v", err)
	}
}

func TestReaderWorkspaceEditorNodes(t *testing.T) {
	body := "# $a*b*c$\n\n" +
		"Read $a_1+\\frac{中}{2}$ with code `$x$`, a price $5.99, and an escaped \\$x$.\n\n" +
		"$$\r\n\\frac{a_1}{b_2}  \r\n$$\r\n\r\n" +
		"```typst\nsum_(k=1)^n k\n```\n\n" +
		"```\npackage main\nfunc main() {}\n```\n\n" +
		"```custom option\npackage main\n```\n\n" +
		"    def greet():\n        return 'hi'\n"
	doc, err := BuildReaderDocumentForWorkspace(body, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Blocks) != 7 {
		t.Fatalf("blocks = %#v", doc.Blocks)
	}
	legacy, err := BuildReaderDocumentForWorkspace(body, nil, false)
	if err != nil || legacy.Outline[0].Anchor != doc.Outline[0].Anchor || legacy.Blocks[2].Type != "paragraph" || legacy.Blocks[3].Type != "code" || legacy.Blocks[4].InferredLanguage != "" {
		t.Fatalf("legacy projection drift: %v", err)
	}
	paragraph := doc.Blocks[1]
	if !strings.Contains(paragraph.Text, "$a_1+\\frac{中}{2}$") || len(paragraph.Children) != 1 {
		t.Fatalf("paragraph = %#v", paragraph)
	}
	inline := paragraph.Children[0]
	if inline.Type != "math_inline" || inline.Language != "tex" || inline.Text != "a_1+\\frac{中}{2}" || LocateReaderAnchor(doc, inline.Anchor) != 1 {
		t.Fatalf("inline formula = %#v", inline)
	}
	if n := doc.Blocks[2]; n.Type != "math_block" || n.Language != "tex" || n.Text != "\r\n\\frac{a_1}{b_2}  \r\n" {
		t.Fatalf("TeX display formula = %#v", n)
	}
	if n := doc.Blocks[3]; n.Type != "math_block" || n.Language != "typst" || n.Text != "sum_(k=1)^n k\n" {
		t.Fatalf("Typst formula = %#v", n)
	}
	for i, want := range []struct{ declared, inferred string }{{"", "go"}, {"custom", ""}, {"", "python"}} {
		n := doc.Blocks[i+4]
		if n.Type != "code" || n.Language != want.declared || n.InferredLanguage != want.inferred {
			t.Fatalf("code %d = %#v", i, n)
		}
	}
}

func TestReaderWorkspaceContinuationKeepsNodeMetadata(t *testing.T) {
	for _, tc := range []struct {
		fence, firstLine, kind, language, inferred string
	}{{"typst", "sum_(k=1)^n k\n", "math_block", "typst", ""}, {"", "package main\n", "code", "", "go"}} {
		t.Run(tc.kind, func(t *testing.T) {
			payload := tc.firstLine + strings.Repeat("数", ReaderPageMaxTextBytes/2) + "\n"
			doc, err := BuildReaderDocumentForWorkspace("```"+tc.fence+"\n"+payload+"```\n", nil, true)
			if err != nil {
				t.Fatal(err)
			}
			var recovered strings.Builder
			position := ReaderPagePosition{}
			for i := 1; ; i++ {
				page := PaginateReaderDocument(doc, position)
				if i > 10 || len(page.Nodes) != 1 || page.ContentBytes > ReaderPageMaxTextBytes {
					t.Fatalf("invalid page %d: %d nodes, %d bytes", i, len(page.Nodes), page.ContentBytes)
				}
				fragment := page.Nodes[0]
				if fragment.Type != "continuation" || fragment.OriginalType != tc.kind || fragment.Language != tc.language || fragment.InferredLanguage != tc.inferred || fragment.FragmentIndex != i || fragment.LastFragment != (page.Next == nil) {
					t.Fatalf("unexpected fragment %d: type=%s original_type=%s language=%s inferred_language=%s last=%v", i, fragment.Type, fragment.OriginalType, fragment.Language, fragment.InferredLanguage, fragment.LastFragment)
				}
				recovered.WriteString(fragment.Text)
				if page.Next == nil {
					if !page.Complete || recovered.String() != payload {
						t.Fatalf("formula/code lost bytes across pages, reconstructed %d of %d", recovered.Len(), len(payload))
					}
					break
				}
				position = *page.Next
			}
		})
	}
}

func TestReaderWorkspaceMathLiteralBoundaries(t *testing.T) {
	for _, body := range []string{
		"Cost $5 and $10",
		"Price $5.99, followed by $6.99",
		"Buy for $5 or $10. \\$x$ is escaped.",
		"Escaped \\$x$ and `$x$`",
		"[a](https://example.invalid/$x$) ![b](https://example.invalid/$x$)",
		"<span data-equation=\"$x$\"></span>",
		"$$[link](https://example.invalid)$$",
		"$" + strings.Repeat("x", readerRichMaxPayloadBytes) + "$",
		"$x\ny$",
	} {
		t.Run(body[:min(60, len(body))], func(t *testing.T) {
			doc, err := BuildReaderDocumentForWorkspace(body, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range doc.Blocks {
				if node.Type == "math_block" {
					t.Fatalf("literal became block math")
				}
				for _, child := range node.Children {
					if child.Type == "math_inline" {
						t.Fatalf("literal became inline math: %#v", child)
					}
				}
			}
		})
	}
}

func TestReaderWorkspaceMathSpansDisambiguateIdenticalText(t *testing.T) {
	for _, tc := range []struct{ body, preceding string }{
		{"价 $x$ then `$x$`", "价 "},
		{"价 `$x$` then $x$", "价 $x$ then "},
	} {
		doc, err := BuildReaderDocumentForWorkspace(tc.body, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		parent := doc.Blocks[0]
		if parent.Text != "价 $x$ then $x$" || len(parent.Children) != 1 {
			t.Fatalf("parent: %#v", parent)
		}
		requireReaderMathSpan(t, parent.Children[0], parent.Text, len(tc.preceding), nil)
	}
	doc, err := BuildReaderDocumentForWorkspace("$x$", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(doc.Blocks[0].Children[0])
	if err != nil || !strings.Contains(string(encoded), `"span_start":0`) || !strings.Contains(string(encoded), `"span_end":3`) {
		t.Fatalf("zero start missing from wire: %s (%v)", encoded, err)
	}
}

func TestReaderWorkspaceMathSpansInTasksAndTables(t *testing.T) {
	doc, err := BuildReaderDocumentForWorkspace("- [x] 中 $task$\n\n| Label | $col$ |\n| --- | --- |\n| one | $first$ |\n| 两 | $second$ |\n", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	task := doc.Blocks[0].Children[0].Children[0]
	if task.Text != "[x] 中 $task$" || len(task.Children) != 1 {
		t.Fatalf("task: %#v", task)
	}
	requireReaderMathSpan(t, task.Children[0], task.Text, len("[x] 中 "), nil)
	table := doc.Blocks[1]
	if len(table.Children) != 3 || len(table.Header) != 2 || table.Text != "one\t$first$\n两\t$second$" {
		t.Fatalf("table: %#v", table)
	}
	columnIndex := 1
	requireReaderMathSpan(t, table.Children[0], table.Header[columnIndex], 0, &columnIndex)
	requireReaderMathSpan(t, table.Children[1], table.Text, len("one\t"), nil)
	requireReaderMathSpan(t, table.Children[2], table.Text, len("one\t$first$\n两\t"), nil)
}

func TestReaderWorkspaceMathSpansAcrossPages(t *testing.T) {
	prefix := strings.Repeat("中 ", ReaderPageMaxTextBytes/2)
	body := prefix + "`$x$` then $x$"
	doc, err := BuildReaderDocumentForWorkspace(body, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var reassembled strings.Builder
	var formulas []ReaderDocumentNode
	position := ReaderPagePosition{}
	for i := 0; ; i++ {
		page := PaginateReaderDocument(doc, position)
		if i > 10 || len(page.Nodes) != 1 || page.Nodes[0].OriginalType != "paragraph" {
			t.Fatalf("invalid continuation page %d", i)
		}
		fragment := page.Nodes[0]
		reassembled.WriteString(fragment.Text)
		formulas = append(formulas, fragment.Children...)
		if page.Next == nil {
			if !page.Complete || i == 0 {
				t.Fatalf("unexpected termination after page %d", i)
			}
			break
		}
		position = *page.Next
	}
	if len(formulas) != 1 || reassembled.String() != prefix+"$x$ then $x$" {
		t.Fatal("continuation did not preserve parent text and exactly one formula")
	}
	requireReaderMathSpan(t, formulas[0], reassembled.String(), len(prefix+"$x$ then "), nil)
}

func requireReaderMathSpan(t *testing.T, node ReaderDocumentNode, parentText string, start int, headerIndex *int) {
	t.Helper()
	want := "$" + node.Text + "$"
	if node.Type != "math_inline" || node.SpanStart == nil || node.SpanEnd == nil || *node.SpanStart != start || *node.SpanEnd != start+len(want) || *node.SpanEnd > len(parentText) || parentText[*node.SpanStart:*node.SpanEnd] != want || !reflect.DeepEqual(node.SpanHeaderIndex, headerIndex) {
		t.Fatalf("wrong span for %q at %d, header index %v: %#v", want, start, headerIndex, node)
	}
}

func TestReaderWorkspaceMathFenceIsInertAndPreservesEOF(t *testing.T) {
	calls := 0
	registry := map[string]func(string) FenceResult{"math": func(string) FenceResult {
		calls++
		return FenceResult{}
	}}
	doc, err := BuildReaderDocumentForWorkspace("```math\r\n\\href{https://example.invalid}{x}", registry, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Blocks) != 1 || calls != 0 || doc.Blocks[0].Type != "math_block" || doc.Blocks[0].Text != "\\href{https://example.invalid}{x}" {
		t.Fatalf("formula fence did not stay inert and byte-exact: %#v (calls=%d)", doc.Blocks, calls)
	}
}

func TestReaderCodeLanguageSignatures(t *testing.T) {
	for _, test := range []struct{ source, want string }{
		{"package main\nfunc main() {}", "go"},
		{"pub fn main() {}", "rust"},
		{"def f():\n    return None", "python"},
		{"#!/usr/bin/env bash\nprintf '%s' x", "bash"},
		{"export interface ID { n: number }\nconst n = 1", "typescript"},
		{"function f(x) { return x * x; }", "javascript"},
		{"{\"id\":42}", "json"},
		{"plain text", ""},
		{strings.Repeat(" ", 2048) + "package main", ""},
	} {
		if got := inferReaderCodeLanguage(test.source); got != test.want {
			t.Errorf("infer %q = %q, want %q", test.source[:min(80, len(test.source))], got, test.want)
		}
	}
}
