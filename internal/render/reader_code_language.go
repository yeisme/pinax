package render

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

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

// inferReaderCodeLanguage examines a bounded prefix of unlabeled code. An
// explicit fence label always wins and unrecognized snippets remain unlabeled.
func inferReaderCodeLanguage(source string) string {
	prefix := strings.TrimSpace(source[:min(len(source), 2048)])
	if strings.HasPrefix(prefix, "#!") {
		line, _, _ := strings.Cut(prefix[2:], "\n")
		fields := strings.Fields(line)
		if len(fields) > 0 {
			command := path.Base(fields[0])
			if command == "env" && len(fields) > 1 {
				command = fields[1]
			}
			switch command {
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
	for _, signature := range readerCodeSignatures {
		if signature.match.MatchString(prefix) {
			return signature.language
		}
	}
	return ""
}
