package app

import (
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/render"
)

func TestReaderAccessSearchDSLParser(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 3, 9, 10, 0, 0, 0, time.UTC)
	query, err := parseReaderSearchDSL("needle $tag:#docs/api $updated:7d detail $in:docs $words:>=2 $words:<3 $has:formula $task:open", now)
	if err != nil || query.text != "needle detail" || len(query.tags) != 1 || query.tags[0] != "docs/api" || len(query.folders) != 1 || query.folders[0] != "docs" {
		t.Fatalf("parsed query = %+v, error = %v", query, err)
	}
	if !query.matchesWords(2) || query.matchesWords(1) || query.matchesWords(3) || query.content != readerSearchHasFormula|readerSearchTaskOpen {
		t.Fatalf("incorrect filter constraints: %+v", query)
	}
	if !query.matchesUpdated("2030-03-02T10:00:00Z") || !query.matchesUpdated("2030-03-09T10:00:00Z") || query.matchesUpdated("2030-03-02T09:59:59Z") || query.matchesUpdated("2030-03-09T10:00:01Z") {
		t.Fatal("incorrect rolling time bounds")
	}
	calendar, err := parseReaderSearchDSL("$updated:2028-02 $updated:2028-02-29", now)
	if err != nil || !calendar.matchesUpdated("2028-03-01T00:30:00+01:00") || calendar.matchesUpdated("2028-03-01T00:00:00Z") || calendar.matchesUpdated("2028-02-28T23:59:59Z") {
		t.Fatalf("incorrect UTC calendar bounds: %+v, error = %v", calendar, err)
	}
	literal := "total   $unknown:status $tag $50"
	plain, err := parseReaderSearchDSL(literal, now)
	if err != nil || plain.hasFilters() || plain.text != literal {
		t.Fatalf("literal query = %+v, error = %v", plain, err)
	}
	for _, invalid := range []string{
		"$tag:", "$tag:docs//api", "$in:../hidden", "$in:/docs", "$in:docs/.pinax",
		"$updated:7", "$updated:2027-02-29", "$updated:2030-04-31", "$updated:2030-2",
		"$words:2", "$words:<=2", "$words:>=-2", "$words:>+2", "$words:>9999999999999999999999999",
		"$has:pdf", "$task:closed",
	} {
		if _, err := parseReaderSearchDSL(invalid, now); err == nil || err.Code != "reader_request_invalid" {
			t.Errorf("invalid filter %q error = %v", invalid, err)
		}
	}
}

func TestReaderAccessSearchDSLContentSyntax(t *testing.T) {
	t.Parallel()
	const all = readerSearchHasImage | readerSearchHasCode | readerSearchHasFormula | readerSearchHasTable | readerSearchTaskOpen | readerSearchTaskDone
	for _, test := range []struct {
		body string
		want readerSearchContent
	}{
		{body: "![alt](https://example.invalid/pixel)\n![[assets/pixel.png]]", want: readerSearchHasImage},
		{body: "![[assets/pixel.png]]", want: readerSearchHasImage},
		{body: "See [an image](image.png) or ![[page.md]]."},
		{body: "\\![alt](image.png) and \\![[image.png]]"},
		{body: "Buy for $5 or $10. \\$x$ is escaped."},
		{body: "\x60\x60\x60example\n- [ ] fake\n![fake](image.png)\n$x^2$\n\x60\x60\x60", want: readerSearchHasCode},
		{body: "\x60![fake](image.png) $x^2$\x60"},
		{body: "\x60\x60\x60typst\nx^2\n\x60\x60\x60", want: readerSearchHasFormula},
		{body: "Formula $x^2$", want: readerSearchHasFormula},
		{body: "$$\\frac{a}{b}$$", want: readerSearchHasFormula},
		{body: "intro\n\n    sample code\n", want: readerSearchHasCode},
		{body: "- [ ] Todo\n  - [X] Nested done\n", want: readerSearchTaskOpen | readerSearchTaskDone},
		{body: "a | b\n--- | ---\nx | y", want: readerSearchHasTable},
	} {
		source := []byte(test.body)
		parsed := render.ParseReaderMarkdown(source)
		if got := readerSearchFeatures("notes/alpha.md", parsed, source, all); got != test.want {
			t.Errorf("features of %q = %06b, want %06b", test.body, got, test.want)
		}
	}
}
