package redaction

import (
	"regexp"
	"sync"

	"github.com/yeisme/cli-kit/redact"
)

type cloudRegexes struct {
	authorization, token, path, secretRef       *regexp.Regexp
	accessKeyID, secretAccessKey, password, api *regexp.Regexp
}

var getCloudRegexes = sync.OnceValue(func() cloudRegexes {
	return cloudRegexes{
		authorization:   regexp.MustCompile(`(?i)Authorization:\s*Bearer\s+[^\s]+`),
		token:           regexp.MustCompile(`(?i)(token=)[^\s&]+`),
		path:            regexp.MustCompile(`(?i)(path=)[^\s]+\.md`),
		secretRef:       regexp.MustCompile(`(?i)(secret_ref=)(op://|keychain://|env://)[^\s]+`),
		accessKeyID:     regexp.MustCompile(`(?i)(access_key_id=)[^\s&]+`),
		secretAccessKey: regexp.MustCompile(`(?i)(secret_access_key=)[^\s&]+`),
		password:        regexp.MustCompile(`(?i)(password=)[^\s&]+`),
		api:             regexp.MustCompile(`(?i)(api_key=)[^\s&]+`),
	}
})

func Cloud(input string) string {
	p := getCloudRegexes()
	out := p.authorization.ReplaceAllString(input, "Authorization: Bearer [REDACTED]")
	out = p.token.ReplaceAllString(out, "${1}[REDACTED]")
	out = p.path.ReplaceAllString(out, "${1}[REDACTED_PATH]")
	out = p.secretRef.ReplaceAllString(out, "${1}[REDACTED_SECRET_REF]")
	out = p.accessKeyID.ReplaceAllString(out, "${1}[REDACTED]")
	out = p.secretAccessKey.ReplaceAllString(out, "${1}[REDACTED]")
	out = p.password.ReplaceAllString(out, "${1}[REDACTED]")
	out = p.api.ReplaceAllString(out, "${1}[REDACTED]")
	return out
}

// Credentials redacts standard credential shapes and any exact secret values
// already known to the caller. It is intended for diagnostics and evidence,
// never as a substitute for keeping secrets out of those surfaces entirely.
func Credentials(input string, secrets ...string) string {
	out := Cloud(input)
	if len(secrets) == 0 {
		return redact.Default().Text(out)
	}
	return redact.New(redact.Config{
		RedactDeliveryCapability: true,
		ExtraLiterals:            secrets,
	}).Text(out)
}
