package render

import (
	"bufio"
	"bytes"
	"encoding/json"
	"html"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/clipperhouse/uax29/v2/words"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	goldmarkhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

const (
	readerRichMaxAnnotations    = 512
	readerRichMaxPayloadBytes   = 64 * 1024
	readerRichTotalPayloadBytes = 256 * 1024
)

type ReaderRichAnnotation struct {
	Anchor      string
	Kind        string
	Source      string
	CalloutKind string
	Title       string
	Fold        string
}

type ReaderEmbedCandidate struct {
	Anchor string
	Raw    string
}

type ReaderRichDocument struct {
	Document    ReaderDocument
	Annotations []ReaderRichAnnotation
	Embeds      []ReaderEmbedCandidate
}

func BuildReaderRichDocument(body string) (ReaderRichDocument, error) {
	res := ReaderRichDocument{Annotations: []ReaderRichAnnotation{}, Embeds: []ReaderEmbedCandidate{}}
	doc, err := buildReaderDocument(body, nil, &res.Annotations, &res.Embeds, readerDocumentOptions{})
	if err != nil {
		return ReaderRichDocument{}, err
	}
	res.Document = doc
	total := 0
	for _, a := range res.Annotations {
		size := len(a.Source) + len(a.Title)
		if size > readerRichMaxPayloadBytes || size > readerRichTotalPayloadBytes-total {
			return ReaderRichDocument{}, &ReaderBudgetError{Code: "document_budget_exceeded"}
		}
		total += size
	}
	return res, nil
}

var validCalloutKinds = map[string]bool{
	"note": true, "abstract": true, "summary": true, "tldr": true, "info": true, "todo": true,
	"tip": true, "hint": true, "important": true, "success": true, "check": true, "done": true,
	"question": true, "help": true, "faq": true, "warning": true, "caution": true, "attention": true,
	"failure": true, "fail": true, "missing": true, "danger": true, "error": true, "bug": true,
	"example": true, "quote": true, "cite": true,
}

func readerRichAnnotation(node ast.Node, source []byte, anchor string) (ReaderRichAnnotation, bool) {
	res := ReaderRichAnnotation{Anchor: anchor}
	switch t := node.(type) {
	case *ast.Paragraph:
		if m, ok := readerDisplayMath(t, source); ok {
			res.Kind, res.Source = "math", m
			return res, true
		}
	case *ast.FencedCodeBlock:
		if t.Info != nil {
			if lang := strings.TrimSpace(string(t.Info.Value(source))); lang == "mermaid" || lang == "math" {
				res.Kind, res.Source = lang, string(t.Lines().Value(source))
				return res, true
			}
		}
	case *ast.Blockquote:
		p, ok := t.FirstChild().(*ast.Paragraph)
		if !ok || p.Lines().Len() == 0 {
			return res, false
		}
		for c := p.FirstChild(); c != nil; c = c.NextSibling() {
			part, ok := c.(*ast.Text)
			if !ok {
				return res, false
			}
			if part.SoftLineBreak() || part.HardLineBreak() {
				break
			}
		}
		seg := p.Lines().At(0)
		line := strings.TrimRight(string(seg.Value(source)), "\r\n")
		if !strings.HasPrefix(line, "[!") {
			return res, false
		}
		end := strings.IndexByte(line, ']')
		if end < 3 {
			return res, false
		}
		kind := strings.ToLower(line[2:end])
		if !validCalloutKinds[kind] {
			return res, false
		}
		rest, fold := line[end+1:], "fixed"
		if strings.HasPrefix(rest, "+") {
			fold, rest = "expanded", rest[1:]
		} else if strings.HasPrefix(rest, "-") {
			fold, rest = "collapsed", rest[1:]
		}
		if rest != "" && rest[0] != ' ' && rest[0] != '\t' && rest[0] != '\r' {
			return res, false
		}
		title := strings.TrimSpace(rest)
		if len(title) > 512 || !utf8.ValidString(title) || strings.ContainsRune(title, 0) {
			return res, false
		}
		res.Kind, res.CalloutKind, res.Title, res.Fold = "callout", kind, title, fold
		return res, true
	}
	return res, false
}

func readerEmbedCandidate(node ast.Node, source []byte, anchor string) (ReaderEmbedCandidate, bool) {
	p, ok := node.(*ast.Paragraph)
	if !ok || p.Parent() == nil || p.Parent().Kind() != ast.KindDocument || p.Lines().Len() != 1 {
		return ReaderEmbedCandidate{}, false
	}
	for c := p.FirstChild(); c != nil; c = c.NextSibling() {
		if _, ok := c.(*ast.Text); !ok {
			return ReaderEmbedCandidate{}, false
		}
	}
	raw := strings.Trim(string(p.Lines().Value(source)), " \t\r\n")
	if !strings.HasPrefix(raw, "![[") || !strings.HasSuffix(raw, "]]") {
		return ReaderEmbedCandidate{}, false
	}
	inner := raw[3 : len(raw)-2]
	if strings.TrimSpace(inner) == "" || !utf8.ValidString(inner) || strings.ContainsAny(inner, "[]\\") || strings.ContainsFunc(inner, unicode.IsControl) {
		return ReaderEmbedCandidate{}, false
	}
	return ReaderEmbedCandidate{Anchor: anchor, Raw: raw}, true
}

func readerParagraphBlockID(node ast.Node, source []byte) string {
	p, ok := node.(*ast.Paragraph)
	if !ok || p.Parent() == nil || p.Parent().Kind() != ast.KindDocument {
		return ""
	}
	tail, ok := p.LastChild().(*ast.Text)
	if !ok {
		return ""
	}
	raw := strings.TrimRight(string(tail.Segment.Value(source)), " \t\r\n")
	caret := strings.LastIndexByte(raw, '^')
	if caret < 1 || (raw[caret-1] != ' ' && raw[caret-1] != '\t' && raw[caret-1] != '\n') {
		return ""
	}
	id := raw[caret+1:]
	if len(id) == 0 || len(id) > 64 {
		return ""
	}
	for _, ch := range id {
		if (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') && ch != '-' {
			return ""
		}
	}
	return id
}

func readerDisplayMath(p *ast.Paragraph, source []byte) (string, bool) {
	if p.Parent() == nil || p.Parent().Kind() != ast.KindDocument || p.Lines().Len() == 0 {
		return "", false
	}
	first := p.Lines().At(0)
	if !bytes.HasPrefix(first.Value(source), []byte("$$")) {
		return "", false
	}
	safe := true
	_ = ast.Walk(p, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			switch n.(type) {
			case *ast.Link, *ast.Image, *ast.AutoLink, *ast.CodeSpan, *ast.RawHTML:
				safe = false
			}
		}
		return ast.WalkContinue, nil
	})
	if !safe {
		return "", false
	}
	raw := strings.TrimSuffix(strings.TrimSuffix(string(p.Lines().Value(source)), "\n"), "\r")
	if len(raw) < 5 || !strings.HasPrefix(raw, "$$") || !strings.HasSuffix(raw, "$$") {
		return "", false
	}
	body := raw[2 : len(raw)-2]
	if strings.TrimSpace(body) == "" {
		return "", false
	}
	slashes := 0
	for _, ch := range body {
		if ch == '\\' {
			slashes++
			continue
		}
		if ch == '$' && slashes%2 == 0 {
			return "", false
		}
		slashes = 0
	}
	if slashes%2 != 0 {
		return "", false
	}
	return body, true
}

var readerInlineMathKind = ast.NewNodeKind("ReaderInlineMath")

type readerInlineMath struct {
	ast.BaseInline
	segment text.Segment
}

func (*readerInlineMath) Kind() ast.NodeKind              { return readerInlineMathKind }
func (n *readerInlineMath) Dump(source []byte, level int) { ast.DumpHelper(n, source, level, nil, nil) }
func (n *readerInlineMath) source(source []byte) string {
	return string(source[n.segment.Start+1 : n.segment.Stop-1])
}

type readerMathParser struct{}

func ReaderMathParser() parser.InlineParser { return readerMathParser{} }
func (readerMathParser) Trigger() []byte    { return []byte{'$'} }

func (readerMathParser) Parse(_ ast.Node, block text.Reader, _ parser.Context) ast.Node {
	line, seg := block.PeekLine()
	if len(line) < 3 || line[0] != '$' || line[1] == '$' || block.PrecendingCharacter() == '$' {
		return nil
	}
	if first, _ := utf8.DecodeRune(line[1:]); unicode.IsSpace(first) {
		return nil
	}
	escaped := false
	for i := 1; i < min(len(line), readerRichMaxPayloadBytes); i++ {
		if line[i] == '$' && !escaped {
			if !readerInlineMathClose(line, i) {
				return nil
			}
			block.Advance(i + 1)
			return &readerInlineMath{segment: seg.WithStop(seg.Start + i + 1)}
		}
		escaped = !escaped && line[i] == '\\'
	}
	return nil
}

func readerInlineMathClose(line []byte, end int) bool {
	if end <= 1 {
		return false
	}
	prev, _ := utf8.DecodeLastRune(line[1:end])
	next, _ := utf8.DecodeRune(line[end+1:])
	if unicode.IsSpace(prev) || unicode.IsDigit(next) || next == '$' {
		return false
	}
	body := string(line[1:end])
	first, _ := utf8.DecodeRuneInString(body)
	if !unicode.IsDigit(first) {
		return true
	}
	for off, ch := range body {
		if unicode.IsSpace(ch) {
			rest := strings.TrimLeftFunc(body[off:], unicode.IsSpace)
			nx, w := utf8.DecodeRuneInString(rest)
			if nx == '\\' {
				cmd, _ := utf8.DecodeRuneInString(rest[w:])
				return unicode.IsLetter(cmd)
			}
			return strings.ContainsRune("+-*/=<>^_×÷−≤≥", nx)
		}
		if !unicode.IsDigit(ch) && ch != '.' && ch != ',' {
			return true
		}
	}
	return false
}

func readerFencedMathLanguage(name string) string {
	switch name {
	case "math", "tex", "latex":
		return "tex"
	case "typst":
		return "typst"
	default:
		return ""
	}
}

func readerFencedMathSource(block *ast.FencedCodeBlock, source []byte) string {
	var raw strings.Builder
	for i := 0; i < block.Lines().Len(); i++ {
		line := block.Lines().At(i)
		line.ForceNewline = false
		raw.Write(line.Value(source))
	}
	return raw.String()
}

func IsReaderMath(node ast.Node, source []byte) bool {
	switch t := node.(type) {
	case *readerInlineMath:
		return true
	case *ast.Paragraph:
		_, ok := readerDisplayMath(t, source)
		return ok
	case *ast.FencedCodeBlock:
		return t.Info != nil && readerFencedMathLanguage(firstField(string(t.Info.Value(source)))) != ""
	default:
		return false
	}
}

var readerCodeSignatures = []struct {
	language string
	match    *regexp.Regexp
}{
	{"go", regexp.MustCompile(`(?m)^[ \t]*(?:package[ \t]+[a-zA-Z_]\w*[ \t]*\r?$|func[ \t]+(?:[a-zA-Z_]\w*|\([^\r\n]+\)[ \t]+[a-zA-Z_]\w*)\s*\()`)},
	{"rust", regexp.MustCompile(`(?m)^[ \t]*(?:(?:pub[ \t]+)?(?:async[ \t]+)?fn[ \t]+[a-zA-Z_]\w*\s*\(|use[ \t]+[a-zA-Z_]\w*::)`)},
	{"python", regexp.MustCompile(`(?m)^[ \t]*(?:(?:async[ \t]+)?def[ \t]+[a-zA-Z_]\w*\([^\r\n]*\)[ \t]*:|from[ \t]+[a-zA-Z_][\w.]*[ \t]+import[ \t]+)`)},
	{"typescript", regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(?:interface[ \t]+[a-zA-Z_$][\w$]*\s*\{|type[ \t]+[a-zA-Z_$][\w$]*\s*=)`)},
	{"javascript", regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(?:(?:const|let|var)[ \t]+[a-zA-Z_$][\w$]*\s*=|(?:async[ \t]+)?function[ \t]+[a-zA-Z_$][\w$]*\s*\()`)},
}

func inferReaderCodeLanguage(source string) string {
	prefix := strings.TrimSpace(source[:min(len(source), 2048)])
	if strings.HasPrefix(prefix, "#!") {
		line, _, _ := strings.Cut(prefix[2:], "\n")
		if fields := strings.Fields(line); len(fields) > 0 {
			cmd := path.Base(fields[0])
			if cmd == "env" && len(fields) > 1 {
				cmd = fields[1]
			}
			switch cmd {
			case "sh", "bash", "zsh":
				return "bash"
			case "python", "python2", "python3":
				return "python"
			case "node", "nodejs":
				return "javascript"
			}
		}
	}
	if len(source) <= 2048 && (strings.HasPrefix(prefix, "{") || strings.HasPrefix(prefix, "[")) && json.Valid([]byte(prefix)) {
		return "json"
	}
	for _, sig := range readerCodeSignatures {
		if sig.match.MatchString(prefix) {
			return sig.language
		}
	}
	return ""
}

type ReaderStats struct {
	WordCount            int `json:"word_count"`
	CJKCharCount         int `json:"cjk_char_count"`
	LatinWordCount       int `json:"latin_word_count"`
	CharCount            int `json:"char_count"`
	CodeLineCount        int `json:"code_line_count"`
	EstimatedReadMinutes int `json:"estimated_read_minutes"`
}

func MeasureReaderBody(body string) ReaderStats {
	source := []byte(body)
	return MeasureReaderMarkdown(ParseReaderMarkdown(source), source)
}

func ParseReaderMarkdown(source []byte) ast.Node {
	return workspaceMarkdown.Parser().Parse(text.NewReader(source))
}

func MeasureReaderMarkdown(parsed ast.Node, source []byte) ReaderStats {
	var stats ReaderStats
	var prose strings.Builder
	_ = ast.Walk(parsed, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if node.Type() == ast.TypeBlock {
				prose.WriteByte('\n')
			}
			return ast.WalkContinue, nil
		}
		if IsReaderMath(node, source) {
			prose.WriteByte('\n')
			return ast.WalkSkipChildren, nil
		}
		switch n := node.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			stats.CodeLineCount += node.Lines().Len()
			return ast.WalkSkipChildren, nil
		case *ast.CodeSpan:
			prose.WriteByte('\n')
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			val := n.Value(source)
			if !bytes.ContainsAny(val, "&\\\x00") {
				prose.Write(val)
			} else {
				var enc strings.Builder
				buf := bufio.NewWriterSize(&enc, 128)
				goldmarkhtml.DefaultWriter.Write(buf, val)
				_ = buf.Flush()
				prose.WriteString(html.UnescapeString(enc.String()))
			}
			if n.SoftLineBreak() || n.HardLineBreak() {
				prose.WriteByte('\n')
			}
		case *ast.String:
			prose.Write(n.Value)
		case *ast.AutoLink:
			prose.Write(n.Label(source))
		}
		return ast.WalkContinue, nil
	})
	text := prose.String()
	for wi := words.FromString(text); wi.Next(); {
		w := wi.Value()
		if strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			stats.WordCount++
			if strings.ContainsFunc(w, func(r rune) bool { return unicode.Is(unicode.Latin, r) && unicode.IsLetter(r) }) {
				stats.LatinWordCount++
			}
		}
	}
	for gi := graphemes.FromString(text); gi.Next(); {
		if c := gi.Value(); strings.TrimSpace(c) != "" {
			stats.CharCount++
			if strings.ContainsFunc(c, func(r rune) bool {
				return unicode.IsLetter(r) && unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo)
			}) {
				stats.CJKCharCount++
			}
		}
	}
	stats.EstimatedReadMinutes = (stats.WordCount + 199) / 200
	return stats
}
