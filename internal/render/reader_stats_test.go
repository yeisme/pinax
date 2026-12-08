package render

import (
	"strings"
	"testing"
)

func TestMeasureReaderBody(t *testing.T) {
	tests := []struct {
		name string
		body string
		want ReaderStats
	}{
		{
			name: "mixed Markdown prose and code",
			body: "## 你好 Cafe\u0301 can't 3.14 👩‍💻\n\n" +
				"[visible](https://hidden.invalid) ![图](asset.png) `skip me`\n\n" +
				"- [x] fin\n\n~~~go\npackage main\n\nfunc main() {}\n~~~\n\n    x\n\n    y",
			want: ReaderStats{WordCount: 8, CJKCharCount: 3, LatinWordCount: 4, CharCount: 27, CodeLineCount: 6, EstimatedReadMinutes: 1},
		},
		{
			name: "mixed CJK scripts and combining marks",
			body: "中文日本語 か\u3099 カ\u3099 한 ㄅ",
			want: ReaderStats{WordCount: 9, CJKCharCount: 9, CharCount: 9, EstimatedReadMinutes: 1},
		},
		{
			name: "preserve Unicode word boundaries across markup",
			body: "don&#39;t co**op**erate\r\n\n| a | b |\n| - | - |\n| c | d |",
			want: ReaderStats{WordCount: 6, LatinWordCount: 6, CharCount: 18, EstimatedReadMinutes: 1},
		},
		{
			name: "resolve references and Markdown escapes once",
			body: "a\\&eacute;b a&#xE9;b a&amp;amp;b",
			want: ReaderStats{WordCount: 7, LatinWordCount: 7, CharCount: 20, EstimatedReadMinutes: 1},
		},
		{
			name: "formula syntax excluded",
			body: "Before $x+y$ after.\n\n$$\\frac{1}{2}$$\n\n~~~typst\nsqrt(4)\n~~~",
			want: ReaderStats{WordCount: 2, LatinWordCount: 2, CharCount: 12, EstimatedReadMinutes: 1},
		},
		{
			name: "empty and unclosed code fences",
			body: "~~~\r\n~~~\r\n\r\n~~~go\r\n// comment\r\n\r\nfmt.Println()",
			want: ReaderStats{CodeLineCount: 3},
		},
		{
			name: "whitespace and punctuation",
			body: " \t\n\n！ 😊",
			want: ReaderStats{CharCount: 2},
		},
		{
			name: "empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MeasureReaderBody(tt.body); got != tt.want {
				t.Errorf("MeasureReaderBody(%q) = %+v, want %+v", tt.body, got, tt.want)
			}
		})
	}
}

func TestMeasureReaderBodyReadingMinutesRoundUp(t *testing.T) {
	for _, want := range []int{1, 2} {
		wordCount := 199 + want
		if got := MeasureReaderBody(strings.Repeat("book ", wordCount)); got.EstimatedReadMinutes != want {
			t.Errorf("estimated minutes for %d words = %d, want %d", wordCount, got.EstimatedReadMinutes, want)
		}
	}
}
