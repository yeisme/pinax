package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yeisme/cli-kit/mcpcore"
	"github.com/yeisme/cli-kit/opkit"
	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/mcpserver"
)

func postPinaxMCP(t *testing.T, h http.Handler, token, payload string) *httptest.ResponseRecorder {
	t.Helper()
	return doHTTP(t, h, http.MethodPost, "/mcp", token, payload)
}

func TestV5HealthAndStreamableHTTPMCPContract(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(context.Background(), app.InitVaultRequest{VaultPath: root, Title: "MCP HTTP"}); err != nil {
		t.Fatal(err)
	}
	writeAPIFixture(t, filepath.Join(root, "notes", "hello.md"), "---\nschema_version: pinax.note.v1\nnote_id: note_http_mcp\ntitle: HTTP MCP Note\n---\n\nStreamable HTTP MCP fixture.\n")

	srv := NewServerWithOptions(svc, root, ServerOptions{AuthMode: AuthModeTemp})
	h, tok := srv.Handler(), srv.tempSecret

	// 1. /v1/health returns canonical uxkit.HealthPayload without requiring auth.
	healthRec := doHTTP(t, h, http.MethodGet, "/v1/health", "", "")
	if healthRec.Code != http.StatusOK {
		t.Fatalf("/v1/health status=%d body=%s", healthRec.Code, healthRec.Body.String())
	}
	var hp uxkit.HealthPayload
	if err := json.Unmarshal(healthRec.Body.Bytes(), &hp); err != nil {
		t.Fatalf("decode /v1/health: %v", err)
	}
	if hp.App != "pinax" || hp.Version != "v5.0.0" || hp.DB.Driver != "sqlite" || !hp.DB.Healthy {
		t.Fatalf("unexpected /v1/health payload: %+v", hp)
	}
	if !slices.Equal(hp.MCPTools, mcpserver.ToolNames) {
		t.Fatalf("/v1/health mcp_tools=%v want %v", hp.MCPTools, mcpserver.ToolNames)
	}

	// 2. Bearer auth enforced on /mcp (missing & invalid -> 401).
	for _, tc := range [][2]string{
		{"", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`},
		{"wrong", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`},
	} {
		if r := postPinaxMCP(t, h, tc[0], tc[1]); r.Code != http.StatusUnauthorized {
			t.Fatalf("auth check code=%d want 401", r.Code)
		}
	}

	// 3. Fail-closed auth on remote HTTP /mcp even when server AuthMode is None.
	noAuthSrv := NewServerWithOptions(svc, root, ServerOptions{AuthMode: AuthModeNone})
	remoteReq := httptest.NewRequest(http.MethodPost, "http://10.10.1.101:18970/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	remoteReq.RemoteAddr = "10.10.1.202:54321"
	remoteRec := httptest.NewRecorder()
	noAuthSrv.Handler().ServeHTTP(remoteRec, remoteReq)
	if remoteRec.Code != http.StatusUnauthorized {
		t.Fatalf("remote unauth /mcp code=%d want 401", remoteRec.Code)
	}

	// 4. Authed tools/list returns exact 5 flat V5 tools passing mcpcore.ValidateToolInterop.
	listRec := postPinaxMCP(t, h, tok, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if listRec.Code != http.StatusOK {
		t.Fatalf("tools/list=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Result struct {
			Tools []opkit.MCPToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 5 {
		t.Fatalf("expected 5 tools, got %d", len(listResp.Result.Tools))
	}
	if err := mcpcore.ValidateToolInterop(listResp.Result.Tools); err != nil {
		t.Fatalf("ValidateToolInterop failed: %v", err)
	}

	// 5. pinax_search succeeds; write call with RO token returns 403.
	searchRec := postPinaxMCP(t, h, tok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"pinax_search","arguments":{"query":"HTTP MCP Note"}}}`)
	if searchRec.Code != http.StatusOK || !strings.Contains(searchRec.Body.String(), "note_http_mcp") {
		t.Fatalf("pinax_search failed: %d %s", searchRec.Code, searchRec.Body.String())
	}
	writeRec := postPinaxMCP(t, h, tok, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"pinax_note","arguments":{"action":"create","title":"Blocked"}}}`)
	if writeRec.Code != http.StatusForbidden {
		t.Fatalf("ro pinax_note create code=%d want 403", writeRec.Code)
	}

	// 6. ExposeGroups isolation (reader-only server hides /mcp -> 404).
	roGroup := NewServerWithOptions(svc, root, ServerOptions{AuthMode: AuthModeTemp, ExposeGroups: []string{"reader"}})
	if r := postPinaxMCP(t, roGroup.Handler(), roGroup.tempSecret, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); r.Code != http.StatusNotFound {
		t.Fatalf("reader-only /mcp=%d want 404", r.Code)
	}
}
