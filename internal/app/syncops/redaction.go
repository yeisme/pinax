package syncops

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/yeisme/pinax/internal/redaction"
	syncplan "github.com/yeisme/pinax/internal/sync"
)

func NormalizePathPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "hash", "hashed":
		return "hash"
	case "omit", "omitted", "none":
		return "omitted"
	default:
		return "default"
	}
}
func SanitizeOperations(ops []syncplan.Operation, policy string) []syncplan.Operation {
	if len(ops) == 0 {
		return nil
	}
	policy, out := NormalizePathPolicy(policy), make([]syncplan.Operation, len(ops))
	for i, op := range ops {
		op.Path, op.FromPath, op.ToPath = RedactPath(op.Path, policy), RedactPath(op.FromPath, policy), RedactPath(op.ToPath, policy)
		if policy == "hash" && op.PathHash == "" && op.Path != "" {
			op.PathHash = op.Path
		} else if policy == "omitted" {
			op.PathHash = ""
		}
		out[i] = op
	}
	return out
}
func SanitizePlan(plan syncplan.Plan, policy string) syncplan.Plan {
	plan.Operations = SanitizeOperations(plan.Operations, policy)
	return plan
}
func RedactPath(p, policy string) string {
	if p = filepath.ToSlash(strings.TrimSpace(p)); p == "" {
		return ""
	}
	switch NormalizePathPolicy(policy) {
	case "hash":
		sum := sha256.Sum256([]byte(p))
		return "path_sha256:" + hex.EncodeToString(sum[:])
	case "omitted":
		return ""
	default:
		return SanitizeString(p)
	}
}
func SanitizeString(v string) string {
	v = redaction.Cloud(v)
	for _, m := range []string{"Authorization", "Cookie", "provider payload", "provider stderr", "NOTICE:", "CRITICAL:", "rclone copyto failed"} {
		v = strings.ReplaceAll(v, m, "[REDACTED]")
	}
	return v
}
