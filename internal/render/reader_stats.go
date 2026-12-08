package render

import (
	"bufio"
	"bytes"
	"html"
	"strings"
	"unicode"

	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/clipperhouse/uax29/v2/words"
	"github.com/yuin/goldmark/ast"
	goldmarkhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

// ReaderStats measures the Markdown body of one revision, independent of pagination.
type ReaderStats struct {
	WordCount            int `json:"word_count"`
	CJKCharCount         int `json:"cjk_char_count"`
	LatinWordCount       int `json:"latin_word_count"`
	CharCount            int `json:"char_count"`
	CodeLineCount        int `json:"code_line_count"`
	EstimatedReadMinutes int `json:"estimated_read_minutes"`
}

// MeasureReaderBody measures prose and code in a Markdown body with the same
// parser used for workspace documents. The caller supplies the body without
// frontmatter and enforces its source-size budget.
func MeasureReaderBody(body string) ReaderStats {
	source := []byte(body)
	return MeasureReaderMarkdown(ParseReaderMarkdown(source), source)
}

// ParseReaderMarkdown parses source for workspace statistics and search filters.
func ParseReaderMarkdown(source []byte) ast.Node {
	return workspaceMarkdown.Parser().Parse(text.NewReader(source))
}

// MeasureReaderMarkdown lets callers that already classified a document reuse
// the AST from ParseReaderMarkdown.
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
			appendReaderProse(&prose, n.Value(source))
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
	stats.countReaderProse(prose.String())
	return stats
}

func appendReaderProse(prose *strings.Builder, value []byte) {
	if !bytes.ContainsAny(value, "&\\\x00") {
		prose.Write(value)
		return
	}
	// Goldmark resolves Markdown escapes and character references in one
	// pass. Decode its HTML escaping once to recover the visible text.
	var encoded strings.Builder
	buffer := bufio.NewWriterSize(&encoded, 128)
	goldmarkhtml.DefaultWriter.Write(buffer, value)
	_ = buffer.Flush()
	prose.WriteString(html.UnescapeString(encoded.String()))
}

func (s *ReaderStats) countReaderProse(prose string) {
	wordIterator := words.FromString(prose)
	for wordIterator.Next() {
		word := wordIterator.Value()
		if strings.ContainsFunc(word, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			s.WordCount++
			if strings.ContainsFunc(word, func(r rune) bool { return unicode.Is(unicode.Latin, r) && unicode.IsLetter(r) }) {
				s.LatinWordCount++
			}
		}
	}
	graphemeIterator := graphemes.FromString(prose)
	for graphemeIterator.Next() {
		cluster := graphemeIterator.Value()
		if strings.TrimSpace(cluster) != "" {
			s.CharCount++
			if strings.ContainsFunc(cluster, readerCJKLetter) {
				s.CJKCharCount++
			}
		}
	}
	const wordsPerMinute = 200
	s.EstimatedReadMinutes = (s.WordCount + wordsPerMinute - 1) / wordsPerMinute
}

func readerCJKLetter(r rune) bool {
	return unicode.IsLetter(r) && unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo)
}
