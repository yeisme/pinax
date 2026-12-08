package app

import (
	"bytes"
	"context"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/yeisme/pinax/internal/app/searchops"
	pinaxassets "github.com/yeisme/pinax/internal/assets"
	"github.com/yeisme/pinax/internal/domain"
	noteindex "github.com/yeisme/pinax/internal/index"
	"github.com/yeisme/pinax/internal/render"
	"github.com/yuin/goldmark/ast"
	markdownast "github.com/yuin/goldmark/extension/ast"
)

type readerSearchDSL struct {
	text    string
	tags    []string
	folders []string
	updated []readerSearchPeriod
	words   []readerSearchWordFilter
	content readerSearchContent
}

type readerSearchPeriod struct {
	start time.Time
	end   time.Time
}

type readerSearchWordFilter struct {
	operator string
	count    int
}

type readerSearchContent uint8

const (
	readerSearchHasImage readerSearchContent = 1 << iota
	readerSearchHasCode
	readerSearchHasFormula
	readerSearchHasTable
	readerSearchTaskOpen
	readerSearchTaskDone
)

func (q readerSearchDSL) hasFilters() bool {
	return len(q.tags) != 0 || len(q.folders) != 0 || len(q.updated) != 0 || q.needsText()
}

func (q readerSearchDSL) needsText() bool {
	return len(q.words) != 0 || q.content != 0
}

// parseReaderSearchDSL preserves the original text byte-for-byte when no DSL
// filter appears. Unknown prefixes likewise remain searchable literal text.
func parseReaderSearchDSL(input string, now time.Time) (readerSearchDSL, *domain.CommandError) {
	var dsl readerSearchDSL
	var freeText []string
	for _, token := range strings.Fields(input) {
		key, value, separated := strings.Cut(token, ":")
		if !separated {
			freeText = append(freeText, token)
			continue
		}
		switch key {
		case "$tag", "$in", "$updated", "$words", "$has", "$task":
			if !dsl.addFilter(key, value, now) {
				return readerSearchDSL{}, ReaderError("reader_request_invalid", "Invalid reader search filter", "Use a supported search filter and value")
			}
		default:
			freeText = append(freeText, token)
		}
	}
	dsl.text = input
	if dsl.hasFilters() {
		dsl.text = strings.Join(freeText, " ")
	}
	return dsl, nil
}

func (q *readerSearchDSL) addFilter(key, value string, now time.Time) bool {
	switch key {
	case "$tag":
		tag, ok := canonicalReaderTag(value)
		if !ok {
			return false
		}
		q.tags = append(q.tags, tag)
	case "$in":
		if !validReaderSearchLocation(value) {
			return false
		}
		q.folders = append(q.folders, value)
	case "$updated":
		period, ok := parseReaderSearchPeriod(value, now)
		if !ok {
			return false
		}
		q.updated = append(q.updated, period)
	case "$words":
		words, ok := parseReaderSearchWords(value)
		if !ok {
			return false
		}
		q.words = append(q.words, words)
	case "$has":
		feature, found := map[string]readerSearchContent{
			"image": readerSearchHasImage, "code": readerSearchHasCode,
			"formula": readerSearchHasFormula, "table": readerSearchHasTable,
		}[value]
		if !found {
			return false
		}
		q.content |= feature
	case "$task":
		switch value {
		case "open":
			q.content |= readerSearchTaskOpen
		case "done":
			q.content |= readerSearchTaskDone
		default:
			return false
		}
	}
	return true
}

func validReaderSearchLocation(value string) bool {
	if value == "" || strings.ContainsAny(value, "\\:") || strings.ContainsFunc(value, unicode.IsControl) {
		return false
	}
	for part := range strings.SplitSeq(value, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func parseReaderSearchPeriod(value string, now time.Time) (readerSearchPeriod, bool) {
	// Query time is UTC. The upper bound excludes future updates from a
	// rolling window while allowing an update observed at exactly now.
	switch value {
	case "7d":
		return readerSearchPeriod{start: now.Add(-7 * 24 * time.Hour), end: now.Add(time.Nanosecond)}, true
	case "30d":
		return readerSearchPeriod{start: now.Add(-30 * 24 * time.Hour), end: now.Add(time.Nanosecond)}, true
	}
	if start, err := time.Parse("2006-01", value); err == nil {
		return readerSearchPeriod{start: start, end: start.AddDate(0, 1, 0)}, true
	}
	if start, err := time.Parse(time.DateOnly, value); err == nil {
		return readerSearchPeriod{start: start, end: start.AddDate(0, 0, 1)}, true
	}
	return readerSearchPeriod{}, false
}

func parseReaderSearchWords(value string) (readerSearchWordFilter, bool) {
	for _, op := range []string{">=", ">", "<"} {
		if rest, found := strings.CutPrefix(value, op); found {
			n, err := strconv.Atoi(rest)
			if err != nil || strings.HasPrefix(rest, "+") || strings.HasPrefix(rest, "-") {
				return readerSearchWordFilter{}, false
			}
			return readerSearchWordFilter{operator: op, count: n}, true
		}
	}
	return readerSearchWordFilter{}, false
}

func (q readerSearchDSL) filter(ctx context.Context, notes []domain.Note, indexed map[string]noteindex.ReaderSearchProjection) ([]domain.Note, error) {
	matches := make([]domain.Note, 0, len(notes))
	for _, note := range notes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		projection, ok := indexed[note.Path]
		if ok && q.matches(note, projection) {
			matches = append(matches, note)
		}
	}
	return matches, nil
}

func (q readerSearchDSL) matches(note domain.Note, projection noteindex.ReaderSearchProjection) bool {
	for _, tag := range q.tags {
		if !noteHasTag(domain.Note{Tags: projection.Tags}, tag) {
			return false
		}
	}
	for _, folder := range q.folders {
		if !readerSearchWithin(folder, note.Path, projection) {
			return false
		}
	}
	if !q.matchesUpdated(projection.Updated) {
		return false
	}
	if !q.needsText() {
		return true
	}
	if projection.Text == nil {
		return false
	}
	// The validated index text is the legacy trimmed projection. Restore
	// boundary whitespace from the same authorized note when it changes
	// Markdown syntax (notably first-line indented code).
	body := projection.Text.BodyText
	if note.ReaderSourceBody != "" {
		body = note.ReaderSourceBody
	}
	source := []byte(body)
	parsed := render.ParseReaderMarkdown(source)
	if len(q.words) != 0 && !q.matchesWords(render.MeasureReaderMarkdown(parsed, source).WordCount) {
		return false
	}
	return q.content == 0 || readerSearchFeatures(note.Path, parsed, source, q.content)&q.content == q.content
}

func readerSearchWithin(location, notePath string, projection noteindex.ReaderSearchProjection) bool {
	if matchesReaderSearchFolder(location, projection.Folder) || strings.EqualFold(location, projection.Project) {
		return true
	}
	dir := path.Dir(notePath)
	return matchesReaderSearchFolder(location, dir) || matchesReaderSearchFolder(location, strings.TrimPrefix(dir, "notes/"))
}

func matchesReaderSearchFolder(location, folder string) bool {
	location, folder = strings.ToLower(location), strings.ToLower(folder)
	return location == folder || strings.HasPrefix(folder, location+"/")
}

func (q readerSearchDSL) matchesUpdated(value string) bool {
	if len(q.updated) == 0 {
		return true
	}
	updated, err := searchops.ParseUserDate(value)
	if err != nil {
		return false
	}
	for _, period := range q.updated {
		if updated.Before(period.start) || !updated.Before(period.end) {
			return false
		}
	}
	return true
}

func (q readerSearchDSL) matchesWords(count int) bool {
	for _, f := range q.words {
		switch f.operator {
		case ">=":
			if count < f.count {
				return false
			}
		case ">":
			if count <= f.count {
				return false
			}
		case "<":
			if count >= f.count {
				return false
			}
		}
	}
	return true
}

func readerSearchFeatures(notePath string, parsed ast.Node, source []byte, wanted readerSearchContent) readerSearchContent {
	var found readerSearchContent
	_ = ast.Walk(parsed, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		feature, skip := readerSearchNodeFeature(node, source, notePath, wanted&^found)
		found |= feature
		if found&wanted == wanted {
			return ast.WalkStop, nil
		}
		if skip {
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return found
}

func readerSearchNodeFeature(node ast.Node, source []byte, notePath string, wanted readerSearchContent) (readerSearchContent, bool) {
	if wanted&(readerSearchHasCode|readerSearchHasFormula) != 0 && render.IsReaderMath(node, source) {
		return readerSearchHasFormula, true
	}
	switch n := node.(type) {
	case *ast.Image:
		return readerSearchHasImage, true
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		return readerSearchHasCode, true
	case *ast.CodeSpan, *ast.RawHTML, *ast.HTMLBlock:
		return 0, true
	case *markdownast.Table:
		return readerSearchHasTable, false
	case *markdownast.TaskCheckBox:
		if n.IsChecked {
			return readerSearchTaskDone, false
		}
		return readerSearchTaskOpen, false
	case *ast.Text:
		if wanted&readerSearchHasImage != 0 && readerSearchWikiImage(notePath, readerSearchTextRun(n, source)) {
			return readerSearchHasImage, false
		}
	}
	return 0, false
}

// Goldmark may split a wiki embed across adjacent text nodes at bracket
// delimiters. Rejoin only contiguous sibling source spans, preserving escape
// characters and keeping code, links and other parsed nodes out of the run.
func readerSearchTextRun(first *ast.Text, source []byte) []byte {
	previous, ok := first.PreviousSibling().(*ast.Text)
	if ok && previous.Segment.Stop == first.Segment.Start {
		return nil
	}
	end := first.Segment.Stop
	for next := first.NextSibling(); next != nil; next = next.NextSibling() {
		candidate, ok := next.(*ast.Text)
		if !ok || candidate.Segment.Start != end {
			break
		}
		end = candidate.Segment.Stop
	}
	return source[first.Segment.Start:end]
}

func readerSearchWikiImage(notePath string, raw []byte) bool {
	if !bytes.Contains(raw, []byte("![[")) {
		return false
	}
	for _, match := range readerWikiAssetPattern.FindAllSubmatchIndex(raw, -1) {
		start := match[0]
		if raw[start] != '!' || readerSearchEscaped(raw, start) {
			continue
		}
		links := pinaxassets.ExtractLinks(pinaxassets.LinkExtractionRequest{SourcePath: notePath, Body: string(raw[start:match[1]])})
		for _, link := range links {
			if link.LinkStyle != "wiki" || link.LinkKind != "embed" {
				continue
			}
			switch strings.ToLower(path.Ext(link.AssetPath)) {
			case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg", ".avif":
				return true
			}
		}
	}
	return false
}

func readerSearchEscaped(raw []byte, position int) bool {
	start := position
	for start > 0 && raw[start-1] == '\\' {
		start--
	}
	return (position-start)%2 != 0
}
