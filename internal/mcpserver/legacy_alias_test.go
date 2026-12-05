package mcpserver

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/inputrequests"
)

func TestLegacyDottedToolAliasesRouteWhenRegisteredAndFailClosedOtherwise(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(ctx, app.InitVaultRequest{VaultPath: root, Title: "Alias Vault"}); err != nil {
		t.Fatalf("init vault: %v", err)
	}
	writeMCPFixture(t, root, "notes/alias.md", "# Alias Fixture\n\nLegacy dotted compatibility test.\n")

	t.Run("default server routes registered dotted aliases and rejects disabled or unknown", func(t *testing.T) {
		server := NewServer(svc, root)

		params := map[string]any{"name": "pinax.search", "arguments": map[string]any{"query": "compatibility"}}
		resp, err := server.Handle(ctx, Request{ID: 1, Method: "tools/call", Params: params})
		if err != nil {
			t.Fatalf("legacy pinax.search failed: %v", err)
		}
		if resp.Result["status"] != "success" {
			t.Fatalf("legacy pinax.search result = %#v", resp.Result)
		}
		if params["name"] != "pinax.search" {
			t.Fatalf("caller params map was mutated: %#v", params)
		}

		for _, dotted := range []string{"pinax.git.snapshot_plan", "pinax.agent.context", "pinax.agent.note_proposals"} {
			r, callErr := server.Handle(ctx, Request{ID: 2, Method: "tools/call", Params: map[string]any{"name": dotted, "arguments": map[string]any{}}})
			if callErr != nil {
				t.Fatalf("legacy %s failed: %v", dotted, callErr)
			}
			if r.Result["isError"] != false {
				t.Fatalf("legacy %s returned error result: %#v", dotted, r.Result)
			}
		}

		for _, denied := range []string{
			"pinax.organize.apply",
			"pinax.unknown.tool",
			"pinax.search.extra",
			"pinax.interaction.search",
			"pinax.agent.propose_note_draft",
			"pinax.input.prepare",
			"pinax.input.attachment.preview",
		} {
			if _, callErr := server.Handle(ctx, Request{ID: 3, Method: "tools/call", Params: map[string]any{"name": denied, "arguments": map[string]any{}}}); callErr == nil {
				t.Fatalf("unregistered dotted tool %q unexpectedly succeeded", denied)
			}
		}
	})

	t.Run("collaboration and note proposal dotted aliases respect mode gates", func(t *testing.T) {
		readonlyCollab := NewServerWithOptions(svc, root, ServerOptions{Collaboration: true})
		resp, err := readonlyCollab.Handle(ctx, Request{ID: 1, Method: "tools/call", Params: map[string]any{
			"name":      "pinax.interaction.search",
			"arguments": map[string]any{"query": "compatibility"},
		}})
		if err != nil || resp.Result["isError"] == true {
			t.Fatalf("legacy pinax.interaction.search failed: err=%v result=%#v", err, resp.Result)
		}
		if _, err := readonlyCollab.Handle(ctx, Request{ID: 2, Method: "tools/call", Params: map[string]any{
			"name":      "pinax.interaction.apply",
			"arguments": map[string]any{},
		}}); err == nil {
			t.Fatalf("unregistered pinax.interaction.apply unexpectedly succeeded without write policy")
		}

		proposalServer := NewServerWithOptions(svc, root, ServerOptions{NoteProposals: true})
		resp, err = proposalServer.Handle(ctx, Request{ID: 3, Method: "tools/call", Params: map[string]any{
			"name":      "pinax.agent.propose_note_draft",
			"arguments": map[string]any{"title": "Legacy Draft", "body": "Draft body"},
		}})
		if err != nil || resp.Result["isError"] == true {
			t.Fatalf("legacy pinax.agent.propose_note_draft failed: err=%v result=%#v", err, resp.Result)
		}
	})

	t.Run("input intake dotted aliases route when enabled", func(t *testing.T) {
		httpServer := httptest.NewUnstartedServer(nil)
		base := "http://" + httpServer.Listener.Addr().String()
		inputSvc, closeInput, err := inputrequests.Open(root, base, svc)
		if err != nil {
			t.Fatalf("open input: %v", err)
		}
		defer closeInput()
		httpServer.Config.Handler = inputSvc
		httpServer.Start()
		defer httpServer.Close()

		server := NewServerWithOptions(svc, root, ServerOptions{Input: inputSvc})
		resp, err := server.Handle(ctx, Request{ID: 1, Method: "tools/call", Params: map[string]any{
			"name":      "pinax.input.prepare",
			"arguments": map[string]any{"purpose": "markdown", "idempotency_key": "legacy-alias-key"},
		}})
		if err != nil || resp.Result["isError"] == true {
			t.Fatalf("legacy pinax.input.prepare failed: err=%v result=%#v", err, resp.Result)
		}
		if _, err := server.Handle(ctx, Request{ID: 2, Method: "tools/call", Params: map[string]any{
			"name":      "pinax.input.nonexistent",
			"arguments": map[string]any{},
		}}); err == nil {
			t.Fatalf("unknown dotted input tool unexpectedly succeeded")
		}
	})
}
