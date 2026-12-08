package render

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

var readerInlineMathKind = ast.NewNodeKind("ReaderInlineMath")

type readerInlineMath struct {
	ast.BaseInline
	segment text.Segment // complete source, including the two dollar delimiters
}

func (*readerInlineMath) Kind() ast.NodeKind { return readerInlineMathKind }

func (n *readerInlineMath) Dump(source []byte, level int) {
	ast.DumpHelper(n, source, level, nil, nil)
}

func (n *readerInlineMath) source(source []byte) string {
	return string(source[n.segment.Start+1 : n.segment.Stop-1])
}

type readerMathParser struct{}

// ReaderMathParser recognizes the workspace's single-line TeX spans in a
// Goldmark parse. Escapes and verbatim regions stay with the Markdown parser.
func ReaderMathParser() parser.InlineParser { return readerMathParser{} }

func (readerMathParser) Trigger() []byte { return []byte{'$'} }

func (readerMathParser) Parse(_ ast.Node, block text.Reader, _ parser.Context) ast.Node {
	line, segment := block.PeekLine()
	if len(line) < 3 || line[0] != '$' || line[1] == '$' || block.PrecendingCharacter() == '$' {
		return nil
	}
	first, _ := utf8.DecodeRune(line[1:])
	if unicode.IsSpace(first) {
		return nil
	}
	// A span is kept whole during pagination. Longer input stays literal
	// prose, so formula syntax cannot create an unpageable inline token.
	escaped := false
	for i := 1; i < min(len(line), readerRichMaxPayloadBytes); i++ {
		if line[i] == '$' && !escaped {
			if !readerInlineMathClose(line, i) {
				return nil
			}
			block.Advance(i + 1)
			return &readerInlineMath{segment: segment.WithStop(segment.Start + i + 1)}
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
	return readerNumericMath(body)
}

func readerNumericMath(body string) bool {
	// A dollar plus a number is also currency. When the numeric prefix
	// ends in whitespace, only an operator or TeX command makes it a
	// formula; this keeps prose after a price out of a math span.
	for offset, ch := range body {
		if unicode.IsSpace(ch) {
			rest := strings.TrimLeftFunc(body[offset:], unicode.IsSpace)
			next, width := utf8.DecodeRuneInString(rest)
			// A TeX command starts with a backslash followed by a
			// letter. A literal escaped dollar is not a command.
			if next == '\\' {
				command, _ := utf8.DecodeRuneInString(rest[width:])
				return unicode.IsLetter(command)
			}
			return strings.ContainsRune("+-*/=<>^_×÷−≤≥", next)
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
		// Goldmark adds a synthetic newline for code ending at EOF. Keep
		// the original formula bytes and its Markdown container indentation.
		line.ForceNewline = false
		raw.Write(line.Value(source))
	}
	return raw.String()
}

// IsReaderMath is the shared syntax classification for the workspace and
// index-backed search. Parse with ReaderMathParser to detect inline math.
func IsReaderMath(node ast.Node, source []byte) bool {
	switch typed := node.(type) {
	case *readerInlineMath:
		return true
	case *ast.Paragraph:
		_, ok := readerDisplayMath(typed, source)
		return ok
	case *ast.FencedCodeBlock:
		return typed.Info != nil && readerFencedMathLanguage(firstField(string(typed.Info.Value(source)))) != ""
	default:
		return false
	}
}
