package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
)

func TestRenderModesPureAndRedacted(t *testing.T) {
	t.Parallel()
	p := domain.NewProjection("vault.stats", "Vault scanned.")
	p.Facts["notes"] = "12"
	p.Facts["token"] = "Bearer sk-secret-123456"

	// JSON mode must be pure JSON with zero ANSI and redacted secret.
	var jsonBuf bytes.Buffer
	if err := RenderWithOptions(&jsonBuf, ModeJSON, p, RenderOptions{ColorMode: "always"}); err != nil {
		t.Fatalf("ModeJSON: %v", err)
	}
	if strings.Contains(jsonBuf.String(), "\x1b[") {
		t.Fatalf("ModeJSON leaked ANSI: %q", jsonBuf.String())
	}
	if strings.Contains(jsonBuf.String(), "sk-secret-123456") {
		t.Fatalf("ModeJSON leaked secret: %q", jsonBuf.String())
	}
	var decoded domain.Projection
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// Agent mode must be pure k=v lines with zero ANSI.
	var agentBuf bytes.Buffer
	if err := RenderWithOptions(&agentBuf, ModeAgent, p, RenderOptions{ColorMode: "always"}); err != nil {
		t.Fatalf("ModeAgent: %v", err)
	}
	if strings.Contains(agentBuf.String(), "\x1b[") {
		t.Fatalf("ModeAgent leaked ANSI: %q", agentBuf.String())
	}
	if !strings.Contains(agentBuf.String(), "fact.notes=12\n") {
		t.Fatalf("ModeAgent missing fact.notes: %q", agentBuf.String())
	}

	// Human summary uses uxkit Badge / RenderKV and redacts secrets.
	var humanBuf bytes.Buffer
	if err := RenderWithOptions(&humanBuf, ModeSummary, p, RenderOptions{ColorMode: "never"}); err != nil {
		t.Fatalf("ModeSummary: %v", err)
	}
	if !strings.Contains(humanBuf.String(), "Vault scanned.") {
		t.Fatalf("ModeSummary missing summary: %q", humanBuf.String())
	}
	if strings.Contains(humanBuf.String(), "sk-secret-123456") {
		t.Fatalf("ModeSummary leaked secret: %q", humanBuf.String())
	}
}
