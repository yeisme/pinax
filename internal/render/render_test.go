package render

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func paginateAll(t *testing.T, doc ReaderDocument, maxPages int) ([]ReaderPage, []ReaderDocumentNode) {
	t.Helper()
	var pages []ReaderPage
	var nodes []ReaderDocumentNode
	pos := ReaderPagePosition{}
	for {
		p := PaginateReaderDocument(doc, pos)
		pages = append(pages, p)
		if len(pages) > maxPages {
			t.Fatalf("pagination did not terminate within %d pages", maxPages)
		}
		if p.ContentBytes > ReaderPageMaxTextBytes || p.NodeCount > ReaderPageMaxNodes {
			t.Fatalf("page %d exceeded budget: bytes=%d nodes=%d", len(pages), p.ContentBytes, p.NodeCount)
		}
		nodes = append(nodes, p.Nodes...)
		if p.Next == nil {
			break
		}
		pos = *p.Next
	}
	return pages, nodes
}

func collectAllText(nodes []ReaderDocumentNode) string {
	var b strings.Builder
	var walk func([]ReaderDocumentNode)
	walk = func(ns []ReaderDocumentNode) {
		for _, n := range ns {
			b.WriteString(n.Text)
			b.WriteByte(' ')
			walk(n.Children)
		}
	}
	walk(nodes)
	return b.String()
}

func TestRenderedViewAndRedaction(t *testing.T) {
	t.Parallel()

	t.Run("envelope_display_redline_fences", func(t *testing.T) {
		t.Parallel()
		body := "# 同名\n\n" + strings.Repeat("正文", 600) + "\n\n# 同名\n\n[[Known]] [[Missing]]\n\n```pinax-board\nmissing\n```\n\n```unknown\nplain code\n```\n\n/home/private/file\n"
		in := Inputs{
			Body: body, Display: "context",
			Ref:   Reference{ObjectID: "note-1", Status: "resolved"},
			Badge: Badge{ObjectID: "note-1", Revision: "sha256:abc"},
			Resolve: func(target, _ string) Reference {
				if target == "Known" {
					return Reference{ObjectID: "note-2", URI: "pinax://note/note-2", Status: "resolved"}
				}
				return Reference{Status: "broken"}
			},
			Fences: map[string]func(string) FenceResult{"pinax-board": func(string) FenceResult {
				return FenceResult{ErrorCode: "board_not_found", NextAction: "pinax project list"}
			}},
		}
		a, b := Build(in), Build(in)
		if !reflect.DeepEqual(a, b) || a.SchemaVersion != SchemaVersion || a.Tree[0].Anchor == a.Tree[2].Anchor || !a.Truncated || a.DroppedUnsafe == 0 {
			t.Fatalf("envelope/determinism/redline failure: %+v", a)
		}
		raw, _ := json.Marshal(a)
		if strings.Contains(string(raw), "/home/private") || strings.Contains(string(raw), strings.Repeat("正文", 600)) || !strings.Contains(string(raw), "fence_failed") || !strings.Contains(string(raw), "broken") {
			t.Fatal("bounded or failure semantics violated")
		}
		in.Display = "card"
		if card, _ := json.Marshal(Build(in)); strings.Contains(string(card), "正文") || strings.Contains(string(card), "plain code") {
			t.Fatal("card leaked body")
		}
		in.Display = "body"
		if full, _ := json.Marshal(Build(in)); !strings.Contains(string(full), strings.Repeat("正文", 600)) || !strings.Contains(string(full), "plain code") {
			t.Fatal("body lost content")
		}
		if strings.Contains(HTML(Build(Inputs{Body: "<script>alert(1)</script>", Display: "body"})), "<script>") {
			t.Fatal("HTML export allows script injection")
		}
	})

	t.Run("backlinks_and_proof_redline", func(t *testing.T) {
		t.Parallel()
		refs := slices.Repeat([]Reference{{ObjectID: "note-safe", Title: "title", Status: "resolved"}}, 70)
		refs = append(refs, Reference{ObjectID: "token-value", Title: "hidden"})
		p := Build(Inputs{Body: "# Title", Backlinks: refs}).Panels["backlinks"]
		if len(p.Entities) != 50 || !p.Truncated || p.DroppedUnsafe != 1 {
			t.Fatalf("backlinks bounds: %#v", p)
		}
		dropped, truncated := 0, false
		raw, _ := json.Marshal(BoundPayload(map[string]any{"path": "notes/secret.md", "body": "hidden", "unsafe": "Bearer fixture-value", "rows": make([]int, 120)}, &dropped, &truncated))
		if strings.Contains(string(raw), "secret.md") || strings.Contains(string(raw), "fixture-value") || dropped != 1 || !truncated {
			t.Fatal("payload redaction failed")
		}
		v := Build(Inputs{Body: "# Safe", Ref: Reference{ObjectID: "/home/private", URI: "https://example.invalid/f?X-Amz-Signature=fv"}, Badge: Badge{ObjectID: "cookie-id", Revision: "token=fv", RenderedAt: "/tmp/private"}})
		vb, _ := json.Marshal(v)
		if strings.Contains(string(vb), "fv") || strings.Contains(string(vb), "/home/") || strings.Contains(string(vb), "/tmp/") || strings.Contains(string(vb), "cookie-id") || v.DroppedUnsafe < 4 {
			t.Fatal("proof facts leaked")
		}
	})
}

func TestMeasureReaderBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       ReaderStats
	}{
		{"mixed", "## 你好 Cafe\u0301 can't 3.14 👩‍💻\n\n[visible](https://hidden.invalid) ![图](asset.png) `skip me`\n\n- [x] fin\n\n~~~go\npackage main\n\nfunc main() {}\n~~~\n\n    x\n\n    y", ReaderStats{WordCount: 8, CJKCharCount: 3, LatinWordCount: 4, CharCount: 27, CodeLineCount: 6, EstimatedReadMinutes: 1}},
		{"cjk", "中文日本語 か\u3099 カ\u3099 한 ㄅ", ReaderStats{WordCount: 9, CJKCharCount: 9, CharCount: 9, EstimatedReadMinutes: 1}},
		{"unicode_markup", "don&#39;t co**op**erate\r\n\n| a | b |\n| - | - |\n| c | d |", ReaderStats{WordCount: 6, LatinWordCount: 6, CharCount: 18, EstimatedReadMinutes: 1}},
		{"escapes", "a\\&eacute;b a&#xE9;b a&amp;amp;b", ReaderStats{WordCount: 7, LatinWordCount: 7, CharCount: 20, EstimatedReadMinutes: 1}},
		{"formula", "Before $x+y$ after.\n\n$$\\frac{1}{2}$$\n\n~~~typst\nsqrt(4)\n~~~", ReaderStats{WordCount: 2, LatinWordCount: 2, CharCount: 12, EstimatedReadMinutes: 1}},
		{"fences", "~~~\r\n~~~\r\n\r\n~~~go\r\n// comment\r\n\r\nfmt.Println()", ReaderStats{CodeLineCount: 3}},
		{"punct", " \t\n\n！ 😊", ReaderStats{CharCount: 2}},
		{"empty", "", ReaderStats{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := MeasureReaderBody(tc.body); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	for _, want := range []int{1, 2} {
		if got := MeasureReaderBody(strings.Repeat("book ", 199+want)); got.EstimatedReadMinutes != want {
			t.Errorf("minutes=%d want=%d", got.EstimatedReadMinutes, want)
		}
	}
}

func TestReaderBlockRefsRichAndEmbeds(t *testing.T) {
	t.Parallel()

	t.Run("block_refs", func(t *testing.T) {
		t.Parallel()
		body := "# Heading\n\nExact **paragraph** ^stable-1\n\nSecond line\ncontinues ^two\n\n`literal ^code`\n\n```text\nfence ^fenced\n```\n\n> quote ^nested\n\n- item ^listed\n\nEscaped \\^escaped\n\nRepeated ^dup\n\nOther ^dup\n\nLink [label ^link](https://example.invalid)\n\nUnicode ^中文\n"
		doc, err := BuildReaderDocument(body)
		if err != nil || len(doc.Outline) != 1 {
			t.Fatalf("err=%v outline=%v", err, doc.Outline)
		}
		for _, id := range []string{"stable-1", "two"} {
			if a := doc.BlockRefs[id]; a == "" || LocateReaderAnchor(doc, a) < 0 {
				t.Fatalf("missing block ref %q", id)
			}
		}
		for _, id := range []string{"code", "fenced", "nested", "listed", "escaped", "dup", "link", "中文"} {
			if doc.BlockRefs[id] != "" {
				t.Fatalf("unsafe marker resolved: %s", id)
			}
		}
		for _, tc := range []struct {
			src, id string
			valid   bool
		}{
			{"Text ^A-09", "A-09", true}, {"Text ^" + strings.Repeat("x", 64), strings.Repeat("x", 64), true},
			{"Text ^" + strings.Repeat("x", 65), strings.Repeat("x", 65), false}, {"Text ^a_b", "a_b", false},
			{"Text ^a trailing", "a", false}, {"Text^joined", "joined", false}, {"Text `^code`", "code", false},
			{"# Heading ^heading", "heading", false}, {"Text ^terminal  ", "terminal", true},
		} {
			d, err := BuildReaderDocument(tc.src)
			if err != nil || (d.BlockRefs[tc.id] != "") != tc.valid {
				t.Errorf("grammar %q err=%v refs=%v", tc.src, err, d.BlockRefs)
			}
		}
		big := strings.Repeat("长", ReaderPageMaxTextBytes/2) + " ^large"
		d, err := BuildReaderDocument("Before\n\n" + big + "\n\nAfter\n")
		if err != nil {
			t.Fatal(err)
		}
		anchor := d.BlockRefs["large"]
		idx := LocateReaderAnchor(d, anchor)
		if idx != 1 {
			t.Fatalf("idx=%d", idx)
		}
		var restored strings.Builder
		pos := ReaderPagePosition{BlockIndex: idx}
		pages := 0
		for {
			p := PaginateReaderDocument(d, pos)
			pages++
			for _, n := range p.Nodes {
				if n.Anchor == anchor || n.BlockAnchor == anchor {
					restored.WriteString(n.Text)
				}
			}
			if p.Next == nil {
				break
			}
			pos = *p.Next
		}
		if pages < 2 || restored.String() != big {
			t.Fatal("fragmented block ref reconstruction failed")
		}
	})

	t.Run("rich_annotations_and_math", func(t *testing.T) {
		t.Parallel()
		body := "# Heading\n\n```mermaid\ngraph TD\n A-->B\n click A \"https://example.invalid\"\n```\n\n```math\n\\frac{a}{b} + \\href{javascript:alert(1)}{x}\n```\n\n> [!WARNING]- Plain title\n> Body <script>bad()</script>\n\n> [!note]\n> Second body\n"
		leg, err := BuildReaderDocument(body)
		if err != nil {
			t.Fatal(err)
		}
		rich, err := BuildReaderRichDocument(body)
		if err != nil || !reflect.DeepEqual(leg, rich.Document) || len(rich.Annotations) != 4 {
			t.Fatalf("rich mismatch err=%v anns=%#v", err, rich.Annotations)
		}
		if rich.Annotations[0].Kind != "mermaid" || rich.Annotations[1].Kind != "math" || rich.Annotations[2].CalloutKind != "warning" || rich.Annotations[2].Fold != "collapsed" || rich.Annotations[3].Fold != "fixed" {
			t.Fatalf("unexpected annotations: %#v", rich.Annotations)
		}
		for _, tc := range []struct{ body, src string }{
			{"$$ x+y $$\n", " x+y "}, {"$$\n\\frac{a_1}{b_2} + \\text{中文}\n$$\n", "\n\\frac{a_1}{b_2} + \\text{中文}\n"},
			{"$$\r\na+b  \r\n$$\r\n", "\r\na+b  \r\n"}, {"$$\\text{price \\$5}$$", "\\text{price \\$5}"},
		} {
			r, err := BuildReaderRichDocument(tc.body)
			if err != nil || len(r.Annotations) != 1 || r.Annotations[0].Kind != "math" || r.Annotations[0].Source != tc.src {
				t.Errorf("display math %q: err=%v anns=%#v", tc.body, err, r.Annotations)
			}
		}
		for _, lit := range []string{
			"> \\[!note] escaped\n", "> `[!note]` code\n", "> [!unknown] title\n", "```mermaid extra\ngraph TD\n```\n",
			"```dataview\nTABLE password\n```\n", "$5 and $10", "before $$x$$", "$$unclosed", "`$$x$$`", "> $$x$$", "$$<script>x</script>$$",
		} {
			if r, err := BuildReaderRichDocument(lit); err != nil || len(r.Annotations) != 0 {
				t.Errorf("literal %q accepted: err=%v anns=%#v", lit, err, r.Annotations)
			}
		}
		nested, err := BuildReaderRichDocument("> [!tip]+ Title\n>\n> > [!warning] Nested\n> > Body\n\n```dataview\nTABLE secret\n```\n")
		if err != nil || len(nested.Annotations) != 2 || nested.Document.Blocks[len(nested.Document.Blocks)-1].Type != "code" {
			t.Fatalf("nested callout error: %v %#v", err, nested.Annotations)
		}
		for _, over := range []string{
			"```mermaid\n" + strings.Repeat("x", readerRichMaxPayloadBytes+1) + "\n```",
			strings.Repeat("```math\nx\n```\n\n", readerRichMaxAnnotations+1),
			"$$" + strings.Repeat("字", 23000) + "$$",
		} {
			if _, err := BuildReaderRichDocument(over); err == nil {
				t.Errorf("budget bypassed for len=%d", len(over))
			}
		}
	})

	t.Run("embed_candidates", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"![[Target]]", "![[notes/目标.md#标题|显示名]]", "![[#^block-id]]", "![[attachments/image.png]]"} {
			body := "# Source\n\n" + raw + "\r\n"
			rich, err := BuildReaderRichDocument(body)
			plain, err2 := BuildReaderDocument(body)
			if err != nil || err2 != nil || !reflect.DeepEqual(rich.Document, plain) || len(rich.Embeds) != 1 || rich.Embeds[0].Raw != raw || len(rich.Annotations) != 0 {
				t.Errorf("embed %q failed: err=%v embeds=%+v", raw, err, rich.Embeds)
			}
		}
		for _, lit := range []string{"`![[Target]]`", "\\![[Target]]", "before ![[Target]]", "![[A]] ![[B]]", "> ![[Target]]", "# ![[Target]]", "![[ ]]"} {
			if r, err := BuildReaderRichDocument(lit); err != nil || len(r.Embeds) != 0 {
				t.Errorf("embed literal %q accepted", lit)
			}
		}
		if _, err := BuildReaderRichDocument(strings.Repeat("![[Target]]\n\n", 32)); err != nil {
			t.Fatal(err)
		}
		if _, err := BuildReaderRichDocument(strings.Repeat("![[Target]]\n\n", 33)); err == nil {
			t.Fatal("embed budget ignored")
		}
	})
}

func TestReaderWorkspaceAndLanguageInference(t *testing.T) {
	t.Parallel()

	t.Run("outline_and_editor_nodes", func(t *testing.T) {
		t.Parallel()
		body := "# First\r\n\r\n" + strings.Repeat("中", 1000) + "\r\n\r\n> ### Nested\r\n\r\nLast\r\n----\r\n\r\nEnd\r\n"
		doc, err := BuildReaderDocumentForWorkspace(body, nil, false)
		if err != nil || len(doc.Outline) != 3 || doc.Outline[0].PositionRatio == nil || *doc.Outline[0].PositionRatio != 0 {
			t.Fatalf("outline=%#v err=%v", doc.Outline, err)
		}
		if enc, _ := json.Marshal(doc.Outline[0]); !strings.Contains(string(enc), `"position_ratio":0`) {
			t.Fatalf("missing zero position_ratio: %s", enc)
		}

		edBody := "# $a*b*c$\n\nRead $a_1+\\frac{中}{2}$ with `$x$`, $5.99, \\$x$.\n\n$$\r\n\\frac{a_1}{b_2}  \r\n$$\r\n\r\n```typst\nsum_(k=1)^n k\n```\n\n```\npackage main\nfunc main() {}\n```\n\n```custom opt\npackage main\n```\n\n    def greet():\n        return 'hi'\n"
		ed, err := BuildReaderDocumentForWorkspace(edBody, nil, true)
		if err != nil || len(ed.Blocks) != 7 || len(ed.Blocks[1].Children) != 1 || ed.Blocks[1].Children[0].Type != "math_inline" || ed.Blocks[2].Type != "math_block" || ed.Blocks[3].Language != "typst" || ed.Blocks[4].InferredLanguage != "go" || ed.Blocks[5].InferredLanguage != "" || ed.Blocks[6].InferredLanguage != "python" {
			t.Fatalf("editor nodes drift: err=%v blocks=%#v", err, ed.Blocks)
		}
		calls := 0
		inert, err := BuildReaderDocumentForWorkspace("```math\r\n\\href{https://example.invalid}{x}", map[string]func(string) FenceResult{"math": func(string) FenceResult { calls++; return FenceResult{} }}, true)
		if err != nil || calls != 0 || inert.Blocks[0].Type != "math_block" {
			t.Fatalf("math fence not inert: err=%v calls=%d", err, calls)
		}
	})

	t.Run("math_spans_and_continuation", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ body, pre string }{{"价 $x$ then `$x$`", "价 "}, {"价 `$x$` then $x$", "价 $x$ then "}} {
			doc, err := BuildReaderDocumentForWorkspace(tc.body, nil, true)
			if err != nil || len(doc.Blocks[0].Children) != 1 || *doc.Blocks[0].Children[0].SpanStart != len(tc.pre) {
				t.Fatalf("span mismatch for %q: err=%v", tc.body, err)
			}
		}
		ttDoc, err := BuildReaderDocumentForWorkspace("- [x] 中 $task$\n\n| Label | $col$ |\n| --- | --- |\n| one | $first$ |\n| 两 | $second$ |\n", nil, true)
		if err != nil || len(ttDoc.Blocks[0].Children[0].Children[0].Children) != 1 || len(ttDoc.Blocks[1].Children) != 3 {
			t.Fatalf("task/table math spans failed: err=%v", err)
		}
		payload := "sum_(k=1)^n k\n" + strings.Repeat("数", ReaderPageMaxTextBytes/2) + "\n"
		cDoc, err := BuildReaderDocumentForWorkspace("```typst\n"+payload+"```\n", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		pages, nodes := paginateAll(t, cDoc, 10)
		var out strings.Builder
		for _, n := range nodes {
			if n.Type != "continuation" || n.OriginalType != "math_block" || n.Language != "typst" {
				t.Fatalf("bad continuation metadata: %+v", n)
			}
			out.WriteString(n.Text)
		}
		if len(pages) < 2 || out.String() != payload {
			t.Fatal("continuation lost bytes")
		}
	})

	t.Run("code_language_signatures", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ src, want string }{
			{"package main\nfunc main() {}", "go"}, {"pub fn main() {}", "rust"}, {"def f():\n    return None", "python"},
			{"#!/usr/bin/env bash\nprintf '%s' x", "bash"}, {"export interface ID { n: number }\nconst n = 1", "typescript"},
			{"function f(x) { return x * x; }", "javascript"}, {"{\"id\":42}", "json"}, {"plain text", ""}, {strings.Repeat(" ", 2048) + "package main", ""},
		} {
			if got := inferReaderCodeLanguage(tc.src); got != tc.want {
				t.Errorf("infer(%q) = %q, want %q", tc.src[:min(40, len(tc.src))], got, tc.want)
			}
		}
	})
}
