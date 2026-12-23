package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/yeisme/cli-kit/mcpcore"
	"github.com/yeisme/cli-kit/opkit"
	"github.com/yeisme/pinax/internal/app"
)

func TestFiveToolFlatSchemaAndInterop(t *testing.T) {
	t.Parallel()
	vault := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(context.Background(), app.InitVaultRequest{VaultPath: vault}); err != nil {
		t.Fatalf("InitVault: %v", err)
	}
	srv, err := NewServer(svc, vault)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	tools := srv.Tools()
	if len(tools) != 5 {
		t.Fatalf("expected 5 tools, got %d", len(tools))
	}
	gotNames := make([]string, len(tools))
	for i, tool := range tools {
		gotNames[i] = tool.Name
	}
	wantNames := []string{"pinax_search", "pinax_note", "pinax_status", "pinax_asset", "pinax_config"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("tool names = %v, want %v", gotNames, wantNames)
	}
	if err := mcpcore.ValidateToolInterop(tools); err != nil {
		t.Fatalf("ValidateToolInterop: %v", err)
	}

	raw, err := json.Marshal(tools)
	if err != nil {
		t.Fatalf("marshal tools: %v", err)
	}
	for _, forbidden := range []string{"$ref", "$defs", "anyOf", "oneOf", "allOf"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("schema wire JSON contains forbidden keyword %q: %s", forbidden, string(raw))
		}
	}
}

func TestHTTPAndStdioRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	vault := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(ctx, app.InitVaultRequest{VaultPath: vault}); err != nil {
		t.Fatalf("InitVault: %v", err)
	}
	if _, err := svc.CreateNote(ctx, app.CreateNoteRequest{
		VaultPath: vault,
		Title:     "V5 Alpha Note",
		Body:      "Local-first Markdown vault content",
		Tags:      []string{"v5"},
	}); err != nil {
		t.Fatalf("CreateNote: %v", err)
	}

	srv, err := NewServer(svc, vault)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// HTTP tools/list
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Result struct {
			Tools []opkit.MCPToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 5 {
		t.Fatalf("expected 5 HTTP tools, got %d", len(listResp.Result.Tools))
	}

	// Read-only server must reject write action
	writeReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pinax_note","arguments":{"action":"create","title":"Blocked"}}}`))
	writeRec := httptest.NewRecorder()
	srv.ServeHTTP(writeRec, writeReq)
	var callResp struct {
		Result mcpcore.CallToolResult `json:"result"`
	}
	if err := json.Unmarshal(writeRec.Body.Bytes(), &callResp); err != nil {
		t.Fatalf("decode write call: %v", err)
	}
	if !callResp.Result.IsError {
		t.Fatalf("expected read-only write call to return isError=true")
	}

	// Stdio initialize + pinax_search + pinax_config(health)
	in := strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}` + "\n" +
			`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pinax_search","arguments":{"query":"Alpha"}}}` + "\n" +
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pinax_config","arguments":{"action":"health"}}}` + "\n",
	)
	var out bytes.Buffer
	if err := srv.ServeStdio(ctx, in, &out); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 stdio responses, got %d: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[2], `"driver":"sqlite"`) && !strings.Contains(lines[2], `\"driver\":\"sqlite\"`) {
		t.Fatalf("expected health response to contain sqlite driver: %s", lines[2])
	}
}
