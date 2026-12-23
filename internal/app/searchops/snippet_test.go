package searchops

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFirstSnippetUnicode(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, body, query, contains string }{
		{"multibyte_edges", strings.Repeat("旧资料", 20) + "xPinax" + strings.Repeat("新判断", 30), "pinax", "Pinax"},
		{"prefix_without_match", "x" + strings.Repeat("证据🙂", 50), "missing", "证据🙂"},
		{"prefix_without_query", "x" + strings.Repeat("证据🙂", 50), "", "证据🙂"},
		{"case_mapping_offsets", strings.Repeat("K", 40) + "TARGET" + strings.Repeat("结论", 40), "target", "TARGET"},
		{"case_mapping_query", strings.Repeat("x", 40) + "K" + strings.Repeat("证据", 40), "k", "K"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := FirstSnippet(tt.body, tt.query)
			if !utf8.ValidString(got) || !strings.Contains(tt.body, got) || !strings.Contains(got, tt.contains) || utf8.RuneCountInString(got) > 120+utf8.RuneCountInString(tt.query) {
				t.Fatalf("snippet = %q", got)
			}
		})
	}
	if FirstSnippet("  ordinary evidence  ", "evidence") != "ordinary evidence" || FirstSnippet(" \n ", "question") != "" {
		t.Fatal("basic ASCII/empty snippet failed")
	}
}
