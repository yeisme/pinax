package sdkruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yeisme/agentkit/mcpux"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/inputrequests"
	"github.com/yeisme/pinax/internal/mcpserver"
)

var canonicalMCPToolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

var forbiddenInputSchemaKeywords = []string{"$ref", "$defs", "anyOf", "oneOf"}

// startRuntimeWithInput mirrors startRuntime while attaching an isolated
// inputrequests.Service on the same initialized temp vault.
func startRuntimeWithInput(t *testing.T, options mcpserver.ServerOptions) (*mcp.ClientSession, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	root := t.TempDir()
	svc := app.NewService()
	if _, err := svc.InitVault(ctx, app.InitVaultRequest{VaultPath: root, Title: "Interop Vault"}); err != nil {
		t.Fatalf("init vault: %v", err)
	}
	input, closeInput, err := inputrequests.Open(root, "http://127.0.0.1:9", svc)
	if err != nil {
		t.Fatalf("open input: %v", err)
	}
	t.Cleanup(closeInput)
	options.Input = input

	server := New(svc, root, options)
	t1, t2 := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(ctx, t1) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "sdkruntime-interop-gate", Version: "v0.0.1"}, nil)
	session, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, root
}

// TestMCPInteroperabilityGateToolNamesAndSchemas is a permanent gate enforcing
// strict MCP client interoperability across every server mode:
//   - Every advertised tool name matches ^[a-z][a-z0-9_]{0,63}$ (no dots, <=64 chars).
//   - Every tool's serialized inputSchema uses only single-string "type" values
//     (never array types like ["null","integer"]) and contains no "$ref",
//     "$defs", "anyOf", or "oneOf" anywhere in the schema tree.
func TestMCPInteroperabilityGateToolNamesAndSchemas(t *testing.T) {
	t.Parallel()

	modes := []struct {
		name      string
		options   mcpserver.ServerOptions
		withInput bool
		wantTool  string
	}{
		{
			name:     "default",
			options:  mcpserver.ServerOptions{},
			wantTool: "pinax_search",
		},
		{
			name:     "collaboration-readonly",
			options:  mcpserver.ServerOptions{Collaboration: true},
			wantTool: "pinax_interaction_search",
		},
		{
			name: "collaboration-readwrite",
			options: mcpserver.ServerOptions{
				Collaboration: true,
				NotePolicy:    app.CollaborationPolicy{AllowBody: true, AllowWrite: true},
			},
			wantTool: "pinax_interaction_apply",
		},
		{
			name:     "note-proposals",
			options:  mcpserver.ServerOptions{NoteProposals: true},
			wantTool: "pinax_agent_propose_note_draft",
		},
		{
			name:      "input-intake",
			options:   mcpserver.ServerOptions{},
			withInput: true,
			wantTool:  "pinax_input_attachment_reconcile",
		},
		{
			name: "all-modes-enabled",
			options: mcpserver.ServerOptions{
				NoteProposals: true,
				Collaboration: true,
				NotePolicy:    app.CollaborationPolicy{AllowBody: true, AllowWrite: true},
			},
			withInput: true,
			wantTool:  "pinax_input_prepare",
		},
	}

	for _, mode := range modes {
		mode := mode
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			var session *mcp.ClientSession
			if mode.withInput {
				session, _ = startRuntimeWithInput(t, mode.options)
			} else {
				session, _ = startRuntime(t, mode.options)
			}
			listed, err := session.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("tools/list: %v", err)
			}
			if len(listed.Tools) == 0 {
				t.Fatal("tools/list returned no tools")
			}
			seen := make(map[string]bool, len(listed.Tools))
			for _, tool := range listed.Tools {
				if !canonicalMCPToolNamePattern.MatchString(tool.Name) {
					t.Errorf("tool name %q (len=%d) violates ^[a-z][a-z0-9_]{0,63}$", tool.Name, len(tool.Name))
				}
				if seen[tool.Name] {
					t.Errorf("duplicate tool name %q in tools/list", tool.Name)
				}
				seen[tool.Name] = true

				schemaDoc, err := remarshalSchemaObject(tool.InputSchema)
				if err != nil {
					t.Errorf("tool %q inputSchema marshal/decode failed: %v", tool.Name, err)
					continue
				}
				if typ, ok := schemaDoc["type"].(string); !ok || typ != "object" {
					t.Errorf("tool %q root inputSchema type = %#v, want \"object\"", tool.Name, schemaDoc["type"])
				}
				if err := validateStrictInteropSchema("$", schemaDoc); err != nil {
					t.Errorf("tool %q inputSchema failed strict interop validation: %v", tool.Name, err)
				}
			}
			if !seen[mode.wantTool] {
				t.Fatalf("expected tool %q to be registered in mode %s", mode.wantTool, mode.name)
			}
		})
	}
}

func remarshalSchemaObject(schema any) (map[string]any, error) {
	if schema == nil {
		return nil, errors.New("inputSchema is nil")
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	if decoded == nil {
		return nil, errors.New("inputSchema decoded to nil")
	}
	return decoded, nil
}

func validateStrictInteropSchema(path string, value any) error {
	switch node := value.(type) {
	case map[string]any:
		for _, forbidden := range forbiddenInputSchemaKeywords {
			if _, present := node[forbidden]; present {
				return fmt.Errorf("forbidden keyword %q at %s", forbidden, path)
			}
		}
		if rawType, present := node["type"]; present {
			if _, ok := rawType.(string); !ok {
				return fmt.Errorf("non-string \"type\" (%T: %#v) at %s", rawType, rawType, path)
			}
		}
		for key, child := range node {
			if err := validateStrictInteropSchema(path+"/"+key, child); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range node {
			if err := validateStrictInteropSchema(fmt.Sprintf("%s/%d", path, i), item); err != nil {
				return err
			}
		}
	}
	return nil
}

// TestMCPInteroperabilityGateLegacyDottedAliases verifies that deprecated
// dotted tool names continue to route transparently on tools/call when their
// canonical underscore equivalent is registered on the server, while unknown
// or disabled-mode dotted names fail closed.
func TestMCPInteroperabilityGateLegacyDottedAliases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("default mode routes registered dotted aliases and fails closed on unknown or disabled", func(t *testing.T) {
		t.Parallel()
		session, root := startRuntime(t, mcpserver.ServerOptions{})
		writeFixture(t, root, "notes/interop.md", "---\nschema_version: pinax.note.v1\nnote_id: note_interop\ntitle: Interop\n---\n\nLegacy alias body.\n")

		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.search",
			Arguments: map[string]any{"query": "Interop"},
		})
		if err != nil || res.IsError {
			t.Fatalf("legacy pinax.search failed: err=%v result=%#v", err, res)
		}

		res, err = session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.render_note",
			Arguments: map[string]any{"note_ref": "note_interop"},
		})
		if err != nil || res.IsError {
			t.Fatalf("legacy pinax.render_note failed: err=%v result=%#v", err, res)
		}

		res, err = session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.git.snapshot_plan",
			Arguments: map[string]any{},
		})
		if err != nil || res.IsError {
			t.Fatalf("legacy pinax.git.snapshot_plan failed: err=%v result=%#v", err, res)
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
			_, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: denied, Arguments: map[string]any{}})
			assertSDKUnknownToolError(t, denied, callErr)
		}
	})

	t.Run("collaboration mode routes enabled dotted aliases and fails closed on disabled write tools", func(t *testing.T) {
		t.Parallel()
		readonlySession, root := startRuntime(t, mcpserver.ServerOptions{Collaboration: true})
		writeFixture(t, root, "notes/collab.md", "---\nschema_version: pinax.note.v1\nnote_id: note_collab\ntitle: Collab\n---\n\nCollab alias fixture.\n")

		res, err := readonlySession.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.interaction.search",
			Arguments: map[string]any{"query": "Collab"},
		})
		if err != nil || res.IsError {
			t.Fatalf("legacy pinax.interaction.search failed: err=%v result=%#v", err, res)
		}

		for _, denied := range []string{"pinax.interaction.preview", "pinax.interaction.apply"} {
			_, callErr := readonlySession.CallTool(ctx, &mcp.CallToolParams{Name: denied, Arguments: map[string]any{}})
			assertSDKUnknownToolError(t, denied, callErr)
		}

		writeSession, _ := startRuntime(t, mcpserver.ServerOptions{
			Collaboration: true,
			NotePolicy:    app.CollaborationPolicy{AllowBody: true, AllowWrite: true},
		})
		res, err = writeSession.CallTool(ctx, &mcp.CallToolParams{
			Name: "pinax.interaction.preview",
			Arguments: map[string]any{
				"change": map[string]any{"action": "create", "title": "Alias Preview", "body": "# Alias Preview\n"},
			},
		})
		if err != nil || res.IsError {
			t.Fatalf("legacy pinax.interaction.preview failed: err=%v result=%#v", err, res)
		}
	})

	t.Run("note proposals mode routes legacy dotted proposal alias", func(t *testing.T) {
		t.Parallel()
		session, _ := startRuntime(t, mcpserver.ServerOptions{NoteProposals: true})
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.agent.propose_note_draft",
			Arguments: map[string]any{"title": "Alias Draft", "body": "Draft content"},
		})
		if err != nil || res.IsError {
			t.Fatalf("legacy pinax.agent.propose_note_draft failed: err=%v result=%#v", err, res)
		}
	})

	t.Run("input intake mode routes legacy dotted input and attachment aliases", func(t *testing.T) {
		t.Parallel()
		session, _ := startRuntimeWithInput(t, mcpserver.ServerOptions{})
		prepared, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.input.prepare",
			Arguments: map[string]any{"purpose": "markdown", "idempotency_key": "interop-alias-key"},
		})
		if err != nil || prepared.IsError {
			t.Fatalf("legacy pinax.input.prepare failed: err=%v result=%#v", err, prepared)
		}
		structured, _ := prepared.StructuredContent.(map[string]any)
		reqID, _ := structured["input_request_id"].(string)
		if reqID == "" {
			t.Fatalf("legacy pinax.input.prepare missing input_request_id: %#v", prepared.StructuredContent)
		}
		status, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.input.status",
			Arguments: map[string]any{"input_request_id": reqID},
		})
		if err != nil || status.IsError {
			t.Fatalf("legacy pinax.input.status failed: err=%v result=%#v", err, status)
		}

		// Attachment tool alias must route past SDK tool lookup (returning domain
		// input_rejected -32000 for unknown operation_id, never unknown tool -32602).
		_, attachErr := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.input.attachment.status",
			Arguments: map[string]any{"operation_id": "nonexistent-op-id"},
		})
		var wire *jsonrpc.Error
		if !errors.As(attachErr, &wire) || wire.Code == -32602 {
			t.Fatalf("legacy pinax.input.attachment.status did not route to handler: %v", attachErr)
		}

		_, unknownErr := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "pinax.input.unknown",
			Arguments: map[string]any{},
		})
		assertSDKUnknownToolError(t, "pinax.input.unknown", unknownErr)
	})
}

func assertSDKUnknownToolError(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("unregistered dotted tool %q unexpectedly succeeded", name)
	}
	var wire *jsonrpc.Error
	if !errors.As(err, &wire) {
		t.Fatalf("tool %q error type = %T (%v), want *jsonrpc.Error", name, err, err)
	}
	if wire.Code != -32602 || !strings.Contains(wire.Message, "unknown tool") {
		t.Fatalf("tool %q error = code %d (%q), want -32602 unknown tool", name, wire.Code, wire.Message)
	}
}

func TestMCPInteroperabilityGateWithAgentkitValidateToolsAndDocs(t *testing.T) {
	t.Parallel()
	session, _ := startRuntimeWithInput(t, mcpserver.ServerOptions{
		NoteProposals: true,
		Collaboration: true,
		NotePolicy:    app.CollaborationPolicy{AllowBody: true, AllowWrite: true},
	})
	ctx := context.Background()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if violations := mcpux.ValidateTools(listed.Tools); len(violations) > 0 {
		t.Fatalf("mcpux.ValidateTools failed: %v", mcpux.FormatViolations(violations))
	}

	resources, err := session.ListResources(ctx, nil)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	uris := resourceURIs(resources.Resources)
	for _, want := range []string{
		"pinax://docs/index",
		"pinax://docs/quickstart",
		"pinax://docs/workflows",
		"pinax://docs/mcp-guide",
		"pinax://docs/auth-and-keys",
		"pinax://docs/troubleshooting",
		"pinax://docs/hot-reload",
	} {
		if !uris[want] {
			t.Fatalf("missing embedded doc resource %s in %#v", want, uris)
		}
	}

	readRes, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "pinax://docs/quickstart"})
	if err != nil {
		t.Fatalf("read pinax://docs/quickstart: %v", err)
	}
	if len(readRes.Contents) == 0 || !strings.Contains(readRes.Contents[0].Text, "Pinax Quickstart") {
		t.Fatalf("unexpected pinax://docs/quickstart contents: %#v", readRes.Contents)
	}
}
