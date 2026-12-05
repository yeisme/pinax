package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/mcpserver"
)

var canonicalPinaxMCPToolPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func initMCPTestVault(t *testing.T) (*app.Service, string) {
	t.Helper()
	root := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(context.Background(), app.InitVaultRequest{VaultPath: root, Title: "MCP HTTP Vault"}); err != nil {
		t.Fatalf("init vault: %v", err)
	}
	notePath := filepath.Join(root, "notes", "hello.md")
	if err := os.MkdirAll(filepath.Dir(notePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notePath, []byte("---\nschema_version: pinax.note.v1\nnote_id: note_http_mcp\ntitle: HTTP MCP Note\n---\n\nStreamable HTTP MCP fixture.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return svc, root
}

func postPinaxMCP(t *testing.T, handler http.Handler, token, accept, payload string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func validateStrictOpenAPI30Schema(t *testing.T, toolName, path string, node any) {
	t.Helper()
	switch value := node.(type) {
	case map[string]any:
		for key, child := range value {
			switch key {
			case "$ref", "$defs", "anyOf", "oneOf":
				t.Fatalf("tool %q inputSchema at %s contains forbidden keyword %q", toolName, path, key)
			case "type":
				if typ, ok := child.(string); !ok || strings.TrimSpace(typ) == "" {
					t.Fatalf("tool %q inputSchema at %s has non-string or empty type: %#v", toolName, path, child)
				}
			}
			validateStrictOpenAPI30Schema(t, toolName, path+"."+key, child)
		}
	case []any:
		for i, elem := range value {
			validateStrictOpenAPI30Schema(t, toolName, fmt.Sprintf("%s[%d]", path, i), elem)
		}
	}
}

func TestStreamableHTTPMCPAuthInteropNotificationsAndReadOnlyDefault(t *testing.T) {
	t.Parallel()
	svc, root := initMCPTestVault(t)
	srv := NewServerWithOptions(svc, root, ServerOptions{AuthMode: AuthModeTemp})
	handler := srv.Handler()
	token := srv.tempSecret
	acceptBoth := "application/json, text/event-stream"

	// 1. Bearer auth is strictly enforced on /mcp (missing & invalid tokens -> 401).
	for _, tc := range []struct {
		name   string
		token  string
		accept string
		body   string
	}{
		{"missing token on initialize", "", acceptBoth, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`},
		{"invalid token on tools/list", "wrong-bearer-secret", acceptBoth, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`},
		{"missing token on notification", "", "application/json", `{"jsonrpc":"2.0","method":"notifications/initialized"}`},
	} {
		rec := postPinaxMCP(t, handler, tc.token, tc.accept, tc.body)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401: %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 2. initialize returns stateless JSON response.
	initRec := postPinaxMCP(t, handler, token, acceptBoth, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"pinax-http-test","version":"1"}}}`)
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize status = %d, want 200: %s", initRec.Code, initRec.Body.String())
	}
	if !strings.Contains(initRec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("initialize Content-Type = %q, want application/json", initRec.Header().Get("Content-Type"))
	}
	var initResp map[string]any
	if err := json.Unmarshal(initRec.Body.Bytes(), &initResp); err != nil || initResp["error"] != nil {
		t.Fatalf("initialize invalid: err=%v body=%s", err, initRec.Body.String())
	}

	// 3. Notifications return HTTP 202 Accepted even when Accept omits text/event-stream.
	for _, method := range []string{
		"notifications/roots/list_changed",
		"notifications/initialized",
		"notifications/cancelled",
	} {
		for _, accept := range []string{"application/json", "", acceptBoth} {
			rec := postPinaxMCP(t, handler, token, accept, fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":{}}`, method))
			if rec.Code != http.StatusAccepted {
				t.Fatalf("notification %s (Accept=%q) status = %d, want 202: %s", method, accept, rec.Code, rec.Body.String())
			}
		}
	}
	batchRec := postPinaxMCP(t, handler, token, "application/json", `[{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}]`)
	if batchRec.Code != http.StatusAccepted {
		t.Fatalf("notification batch status = %d, want 202", batchRec.Code)
	}

	// 4. tools/list enforces canonical underscore naming, strict OpenAPI 3.0 schemas, and read-only default.
	listRec := postPinaxMCP(t, handler, token, acceptBoth, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if listRec.Code != http.StatusOK {
		t.Fatalf("tools/list status = %d, want 200: %s", listRec.Code, listRec.Body.String())
	}
	var listResp map[string]any
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || listResp["error"] != nil {
		t.Fatalf("tools/list invalid: err=%v body=%s", err, listRec.Body.String())
	}
	rawTools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(rawTools) != len(mcpserver.ToolInventory()) {
		t.Fatalf("default read-only tools count = %d, want %d", len(rawTools), len(mcpserver.ToolInventory()))
	}
	seen := make(map[string]bool, len(rawTools))
	for _, entry := range rawTools {
		tool := entry.(map[string]any)
		name := tool["name"].(string)
		if !canonicalPinaxMCPToolPattern.MatchString(name) {
			t.Fatalf("tool name %q violates ^[a-z][a-z0-9_]{0,63}$", name)
		}
		if strings.Contains(name, ".") {
			t.Fatalf("tools/list advertised legacy dotted name %q", name)
		}
		seen[name] = true
		ann, ok := tool["annotations"].(map[string]any)
		if !ok || ann == nil || ann["readOnlyHint"] != true {
			t.Fatalf("default tool %q must have annotations.readOnlyHint=true, got %#v", name, tool["annotations"])
		}
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Fatalf("tool %q root inputSchema must be object, got %#v", name, tool["inputSchema"])
		}
		validateStrictOpenAPI30Schema(t, name, "$", schema)
	}
	if !seen["pinax_search"] {
		t.Fatalf("missing default tool pinax_search")
	}
	for _, forbiddenDefault := range []string{
		"pinax_agent_propose_note_draft",
		"pinax_agent_propose_note_edit",
		"pinax_interaction_apply",
		"pinax_interaction_preview",
		"pinax_input_prepare",
	} {
		if seen[forbiddenDefault] {
			t.Fatalf("read-only default unexpectedly advertised %q", forbiddenDefault)
		}
	}

	// 5. Read-only tool calls (canonical and legacy dotted alias) succeed with default read-only token.
	for _, toolName := range []string{"pinax_search", "pinax.search"} {
		callRec := postPinaxMCP(t, handler, token, acceptBoth, fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":%q,"arguments":{"query":"HTTP MCP Note"}}}`, toolName))
		if callRec.Code != http.StatusOK || !strings.Contains(callRec.Body.String(), "note_http_mcp") {
			t.Fatalf("readonly tool %s failed: status=%d body=%s", toolName, callRec.Code, callRec.Body.String())
		}
	}

	// 6. Write/proposal tool calls are rejected fail-closed under default read-only mode.
	for _, denied := range []string{"pinax_agent_propose_note_draft", "pinax.agent.propose_note_draft", "pinax_interaction_apply"} {
		denyRec := postPinaxMCP(t, handler, token, acceptBoth, fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, denied))
		if denyRec.Code != http.StatusForbidden {
			t.Fatalf("default readonly token calling write tool %s: status = %d, want 403: %s", denied, denyRec.Code, denyRec.Body.String())
		}
	}

	// Even when REST AllowWrite is enabled without explicit MCP write/proposals flags,
	// /mcp stays strictly read-only and rejects unregistered write tools fail-closed.
	restWriteOnly := NewServerWithOptions(svc, root, ServerOptions{
		AuthMode:   AuthModeTemp,
		AllowWrite: true,
	})
	denyUnreg := postPinaxMCP(t, restWriteOnly.Handler(), restWriteOnly.tempSecret, acceptBoth, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"pinax_agent_propose_note_draft","arguments":{"title":"Blocked","body":"No proposals flag"}}}`)
	if denyUnreg.Code != http.StatusOK || !strings.Contains(denyUnreg.Body.String(), "unknown tool") {
		t.Fatalf("unenabled proposal tool must fail closed as unknown tool, got status=%d body=%s", denyUnreg.Code, denyUnreg.Body.String())
	}
}

func TestStreamableHTTPMCPExplicitModeGatingAndGroupIsolation(t *testing.T) {
	t.Parallel()
	svc, root := initMCPTestVault(t)
	acceptBoth := "application/json, text/event-stream"

	// Explicitly opting into NoteProposals exposes proposal tools (with strict OpenAPI 3.0 schemas)
	// while still enforcing bearer write scope on proposal calls.
	store := NewMemoryTokenStore()
	roRec, roSecret := GenerateTokenRecord("ro", map[TokenScope]ScopeTarget{ScopeRead: {}}, "", "test")
	rwRec, rwSecret := GenerateTokenRecord("rw", map[TokenScope]ScopeTarget{ScopeRead: {}, ScopeWrite: {}}, "", "test")
	_ = store.Create(roRec)
	_ = store.Create(rwRec)

	srv := NewServerWithOptions(svc, root, ServerOptions{
		AuthMode: AuthModeTemp,
		MCPOptions: mcpserver.ServerOptions{
			NoteProposals: true,
		},
	})
	srv.tokenStore = store
	handler := srv.Handler()

	// tools/list includes pinax_agent_propose_note_draft and keeps strict schemas.
	listRec := postPinaxMCP(t, handler, roSecret, acceptBoth, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "pinax_agent_propose_note_draft") {
		t.Fatalf("explicit NoteProposals tools/list missing proposal tool: status=%d body=%s", listRec.Code, listRec.Body.String())
	}

	// Read-only bearer token is still denied when calling the proposal write tool (403).
	roProposal := postPinaxMCP(t, handler, roSecret, acceptBoth, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pinax_agent_propose_note_draft","arguments":{"title":"Draft","body":"Body"}}}`)
	if roProposal.Code != http.StatusForbidden {
		t.Fatalf("read-only token calling proposal tool: status = %d, want 403: %s", roProposal.Code, roProposal.Body.String())
	}

	// Write-scoped bearer token succeeds on the explicitly enabled proposal tool.
	rwProposal := postPinaxMCP(t, handler, rwSecret, acceptBoth, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pinax_agent_propose_note_draft","arguments":{"title":"Draft","body":"Body"}}}`)
	if rwProposal.Code != http.StatusOK || strings.Contains(rwProposal.Body.String(), `"error"`) {
		t.Fatalf("write-scoped token calling enabled proposal tool failed: status=%d body=%s", rwProposal.Code, rwProposal.Body.String())
	}

	// Supervised reader / group-restricted servers do not expose /mcp.
	readerOnly := NewServerWithOptions(svc, root, ServerOptions{
		AuthMode:     AuthModeTemp,
		ExposeGroups: []string{"reader"},
	})
	hiddenRec := postPinaxMCP(t, readerOnly.Handler(), readerOnly.tempSecret, acceptBoth, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if hiddenRec.Code != http.StatusNotFound {
		t.Fatalf("reader-only server exposed /mcp: status=%d body=%s", hiddenRec.Code, hiddenRec.Body.String())
	}
}
