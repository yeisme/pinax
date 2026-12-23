package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yeisme/cli-kit/mcpcore"
	"github.com/yeisme/cli-kit/opkit"
	"github.com/yeisme/cli-kit/uxkit"
)

func execCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	root := newRootCommandForArgs(args)
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

func TestV5UnifiedCLIAndVaultWorkflow(t *testing.T) {
	t.Parallel()
	vault := t.TempDir()

	// 1. Version reports canonical v5.0.0 in pure JSON and agent modes.
	out, _, err := execCLI(t, "version", "--json")
	if err != nil {
		t.Fatalf("version --json: %v", err)
	}
	if !strings.Contains(out, uxkit.CanonicalVersion) || strings.Contains(out, "\x1b[") {
		t.Fatalf("unexpected version --json: %s", out)
	}
	agentOut, _, err := execCLI(t, "version", "--agent")
	if err != nil || !strings.Contains(agentOut, "fact.version="+uxkit.CanonicalVersion) || strings.Contains(agentOut, "\x1b[") {
		t.Fatalf("unexpected version --agent: err=%v out=%s", err, agentOut)
	}

	// 2. Unified opcli commands: provider list, doctor --json, completion bash.
	provOut, _, err := execCLI(t, "provider", "list", "--json")
	if err != nil || !strings.Contains(provOut, "openai_v1") {
		t.Fatalf("provider list --json: err=%v out=%s", err, provOut)
	}
	docOut, _, err := execCLI(t, "doctor", "--json")
	if err != nil {
		t.Fatalf("doctor --json: err=%v out=%s", err, docOut)
	}
	var docReport map[string]any
	if err := json.Unmarshal([]byte(docOut), &docReport); err != nil {
		t.Fatalf("doctor --json invalid JSON: %v\n%s", err, docOut)
	}
	if docReport["app"] != "pinax" {
		t.Fatalf("doctor app=%v want pinax", docReport["app"])
	}
	compOut, _, err := execCLI(t, "completion", "bash")
	if err != nil || !strings.Contains(compOut, "pinax") {
		t.Fatalf("completion bash: err=%v", err)
	}

	// 3. Local-first Markdown vault init (--vault), note add, search, inbox, templates, assets.
	if out, _, err := execCLI(t, "init", "--vault", vault, "--json"); err != nil || !strings.Contains(out, `"status": "success"`) {
		t.Fatalf("init --vault: err=%v out=%s", err, out)
	}
	if out, _, err := execCLI(t, "note", "add", "Architecture Note", "--body", "Local Markdown vault with SQLite index", "--tags", "v5,vault", "--vault", vault, "--json"); err != nil || !strings.Contains(out, "Architecture Note") {
		t.Fatalf("note add: err=%v out=%s", err, out)
	}
	if out, _, err := execCLI(t, "search", "SQLite", "--vault", vault, "--json"); err != nil || !strings.Contains(out, "Architecture Note") {
		t.Fatalf("search: err=%v out=%s", err, out)
	}
	if out, _, err := execCLI(t, "inbox", "capture", "Quick Thought", "--body", "capture body", "--vault", vault, "--json"); err != nil || !strings.Contains(out, "Quick Thought") {
		t.Fatalf("inbox capture: err=%v out=%s", err, out)
	}
	if out, _, err := execCLI(t, "template", "list", "--vault", vault, "--json"); err != nil || !strings.Contains(out, `"status": "success"`) {
		t.Fatalf("template list: err=%v out=%s", err, out)
	}

	// 4. V5 5-tool MCP doctor schema compliance.
	mcpOut, _, err := execCLI(t, "mcp", "doctor", "--vault", vault, "--json")
	if err != nil {
		t.Fatalf("mcp doctor: err=%v out=%s", err, mcpOut)
	}
	var mcpEnv struct {
		Data struct {
			Tools []opkit.MCPToolDef `json:"tools"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(mcpOut), &mcpEnv); err != nil {
		t.Fatalf("decode mcp doctor: %v", err)
	}
	if len(mcpEnv.Data.Tools) != 5 {
		t.Fatalf("mcp tools=%d want 5", len(mcpEnv.Data.Tools))
	}
	if err := mcpcore.ValidateToolInterop(mcpEnv.Data.Tools); err != nil {
		t.Fatalf("mcp interop failed: %v", err)
	}
}
