// Package mcpserver implements Pinax's V5 5-tool flat-schema MCP server
// (pinax_search, pinax_note, pinax_status, pinax_asset, pinax_config) over
// both Streamable HTTP (/mcp) and stdio JSON-RPC 2.0, validated at startup
// against shared/cli-kit/mcpcore cross-host interoperability rules.
package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/yeisme/cli-kit/mcpcore"
	"github.com/yeisme/cli-kit/opkit"
	"github.com/yeisme/cli-kit/redact"
	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/vaultregistry"
)

// ToolNames lists the canonical 5 V5 flat-schema Pinax MCP tools.
var ToolNames = []string{
	"pinax_search",
	"pinax_note",
	"pinax_status",
	"pinax_asset",
	"pinax_config",
}

// ServerOptions configures the V5 Pinax MCP server.
type ServerOptions struct {
	AllowWrite   bool
	AllowBody    bool
	Version      string
	Instructions string
	MaxBodyBytes int64
}

// SearchInput is the flat input schema for pinax_search.
type SearchInput struct {
	Query   string `json:"query,omitempty" desc:"Search query text."`
	Kind    string `json:"kind,omitempty" enum:"note,folder,all" desc:"Resource kind to search."`
	Tag     string `json:"tag,omitempty" desc:"Optional tag filter."`
	Project string `json:"project,omitempty" desc:"Optional project slug filter."`
	Limit   int    `json:"limit,omitempty" desc:"Maximum number of results to return."`
}

// NoteInput is the flat input schema for pinax_note.
type NoteInput struct {
	Action  string   `json:"action" required:"true" enum:"get,list,create,inbox,links,backlinks" desc:"Note operation to perform."`
	Ref     string   `json:"ref,omitempty" desc:"Note ID, path, or title reference."`
	Title   string   `json:"title,omitempty" desc:"Note title for create or inbox capture."`
	Body    string   `json:"body,omitempty" desc:"Markdown note body (requires allow_write)."`
	Folder  string   `json:"folder,omitempty" desc:"Optional target folder."`
	Project string   `json:"project,omitempty" desc:"Optional project slug."`
	Tags    []string `json:"tags,omitempty" desc:"Optional tags."`
	Display string   `json:"display,omitempty" enum:"card,detail,body" desc:"Display level for get (body requires allow_body)."`
	Limit   int      `json:"limit,omitempty" desc:"Maximum number of items to return."`
}

// StatusInput is the flat input schema for pinax_status.
type StatusInput struct {
	Action string `json:"action,omitempty" enum:"vault,stats,doctor,index,sync,graph" default:"vault" desc:"Vault status check to execute."`
}

// AssetInput is the flat input schema for pinax_asset.
type AssetInput struct {
	Action string `json:"action" required:"true" enum:"list,verify,orphans,missing,templates,prompts" desc:"Asset, template, or prompt inspection action."`
	Query  string `json:"query,omitempty" desc:"Optional filter query for prompts."`
	Limit  int    `json:"limit,omitempty" desc:"Maximum number of entries to return."`
}

// ConfigInput is the flat input schema for pinax_config.
type ConfigInput struct {
	Action string `json:"action" required:"true" enum:"health,vaults,projects,folders" desc:"Configuration or workspace inspection action."`
}

type registeredTool struct {
	def  opkit.MCPToolDef
	call func(ctx context.Context, args json.RawMessage) (any, error)
}

// Server serves the 5 canonical Pinax MCP tools over Streamable HTTP and stdio.
type Server struct {
	service      *app.Service
	vault        string
	allowWrite   bool
	allowBody    bool
	version      string
	instructions string
	maxBodyBytes int64
	tools        []registeredTool
	byName       map[string]registeredTool
}

// NewServer constructs a read-only V5 5-tool MCP Server.
func NewServer(service *app.Service, vault string) (*Server, error) {
	return NewServerWithOptions(service, vault, ServerOptions{})
}

// NewServerWithOptions constructs a V5 5-tool MCP Server and immediately runs
// mcpcore interoperability self-checks.
func NewServerWithOptions(service *app.Service, vault string, opts ServerOptions) (*Server, error) {
	if service == nil {
		service = app.NewService()
	}
	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = uxkit.CanonicalVersion
	}
	instr := strings.TrimSpace(opts.Instructions)
	if instr == "" {
		instr = "Pinax V5 local-first Markdown vault MCP server. 5 flat-schema tools: pinax_search, pinax_note, pinax_status, pinax_asset, pinax_config."
	}
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = mcpcore.DefaultMaxBodyBytes
	}

	s := &Server{
		service:      service,
		vault:        vault,
		allowWrite:   opts.AllowWrite,
		allowBody:    opts.AllowBody,
		version:      ver,
		instructions: instr,
		maxBodyBytes: maxBody,
		byName:       make(map[string]registeredTool, 5),
	}

	if err := registerTool(s, "pinax_search", "Search notes or folders in the local Pinax Markdown vault.", s.handleSearch); err != nil {
		return nil, err
	}
	if err := registerTool(s, "pinax_note", "Inspect, list, link-query, or (when write-enabled) create notes and inbox captures.", s.handleNote); err != nil {
		return nil, err
	}
	if err := registerTool(s, "pinax_status", "Inspect vault validation, stats, doctor, SQLite index, sync, or link graph status.", s.handleStatus); err != nil {
		return nil, err
	}
	if err := registerTool(s, "pinax_asset", "Inspect vault assets, verification/orphans/missing status, templates, and prompts.", s.handleAsset); err != nil {
		return nil, err
	}
	if err := registerTool(s, "pinax_config", "Inspect Pinax health, registered vaults, projects, and folders.", s.handleConfig); err != nil {
		return nil, err
	}

	if err := s.SelfCheck(); err != nil {
		return nil, fmt.Errorf("pinax mcpserver: self-check failed: %w", err)
	}
	return s, nil
}

func registerTool[In any](s *Server, name, desc string, fn func(ctx context.Context, in In) (any, error)) error {
	var zero In
	schema, err := opkit.BuildFlatSchema(reflect.TypeOf(zero))
	if err != nil {
		return fmt.Errorf("build schema for %q: %w", name, err)
	}
	rt := registeredTool{
		def: opkit.MCPToolDef{
			Name:        name,
			Description: desc,
			InputSchema: schema,
		},
		call: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in In
			if trimmed := bytes.TrimSpace(args); len(trimmed) > 0 && string(trimmed) != "null" {
				if err := json.Unmarshal(trimmed, &in); err != nil {
					return nil, fmt.Errorf("invalid arguments for %s: %w", name, err)
				}
			}
			return fn(ctx, in)
		},
	}
	s.tools = append(s.tools, rt)
	s.byName[name] = rt
	return nil
}

// Tools returns copies of all 5 canonical MCP tool definitions.
func (s *Server) Tools() []opkit.MCPToolDef {
	out := make([]opkit.MCPToolDef, 0, len(s.tools))
	for _, rt := range s.tools {
		out = append(out, rt.def)
	}
	return out
}

// SelfCheck validates every tool against cross-host MCP interoperability rules
// including a JSON wire round-trip.
func (s *Server) SelfCheck() error {
	tools := s.Tools()
	if err := mcpcore.ValidateToolInterop(tools); err != nil {
		return err
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		return fmt.Errorf("marshal tools/list wire check: %w", err)
	}
	var roundTripped []opkit.MCPToolDef
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		return fmt.Errorf("unmarshal tools/list wire check: %w", err)
	}
	return mcpcore.ValidateToolInterop(roundTripped)
}

func (s *Server) handleSearch(ctx context.Context, in SearchInput) (any, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "folder" {
		return s.service.ListFolders(ctx, app.FolderListRequest{VaultPath: s.vault, IncludeEmpty: true})
	}
	var tags []string
	if t := strings.TrimSpace(in.Tag); t != "" {
		tags = []string{t}
	}
	if strings.TrimSpace(in.Query) == "" {
		return s.service.ListNotesQuery(ctx, app.NoteListRequest{
			VaultPath: s.vault,
			Tags:      tags,
			Project:   strings.TrimSpace(in.Project),
			Limit:     limit,
		})
	}
	res, err := s.service.SearchNotes(ctx, app.SearchRequest{
		VaultPath: s.vault,
		Query:     strings.TrimSpace(in.Query),
		Tags:      tags,
		Group:     strings.TrimSpace(in.Project),
		Limit:     limit,
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Server) handleNote(ctx context.Context, in NoteInput) (any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "get":
		if strings.TrimSpace(in.Ref) == "" {
			return nil, errors.New("ref is required for action=get")
		}
		display := strings.ToLower(strings.TrimSpace(in.Display))
		if display == "" {
			display = "card"
		}
		if display == "body" && !s.allowBody {
			return nil, errors.New("body display is disabled on this read-only MCP server")
		}
		return s.service.ShowNoteProjection(ctx, app.ShowNoteRequest{
			VaultPath: s.vault,
			NoteRef:   strings.TrimSpace(in.Ref),
			Display:   display,
		})
	case "list":
		limit := in.Limit
		if limit <= 0 {
			limit = 25
		}
		return s.service.ListNotesQuery(ctx, app.NoteListRequest{
			VaultPath: s.vault,
			Project:   strings.TrimSpace(in.Project),
			Tags:      in.Tags,
			Limit:     limit,
		})
	case "create":
		if !s.allowWrite {
			return nil, errors.New("write operations are disabled on this MCP server")
		}
		if strings.TrimSpace(in.Title) == "" {
			return nil, errors.New("title is required for action=create")
		}
		return s.service.CreateNote(ctx, app.CreateNoteRequest{
			VaultPath: s.vault,
			Title:     strings.TrimSpace(in.Title),
			Body:      in.Body,
			Folder:    strings.TrimSpace(in.Folder),
			Project:   strings.TrimSpace(in.Project),
			Tags:      in.Tags,
		})
	case "inbox":
		if !s.allowWrite {
			return nil, errors.New("write operations are disabled on this MCP server")
		}
		if strings.TrimSpace(in.Title) == "" {
			return nil, errors.New("title is required for action=inbox")
		}
		return s.service.InboxCapture(ctx, app.CreateNoteRequest{
			VaultPath: s.vault,
			Title:     strings.TrimSpace(in.Title),
			Body:      in.Body,
			Tags:      in.Tags,
		})
	case "links":
		return s.service.QueryOutgoingLinks(ctx, app.NoteLinkGraphRequest{
			VaultPath: s.vault,
			NoteRef:   strings.TrimSpace(in.Ref),
			All:       strings.TrimSpace(in.Ref) == "",
			Limit:     in.Limit,
		})
	case "backlinks":
		if strings.TrimSpace(in.Ref) == "" {
			return nil, errors.New("ref is required for action=backlinks")
		}
		return s.service.QueryBacklinks(ctx, app.NoteBacklinkGraphRequest{
			VaultPath: s.vault,
			NoteRef:   strings.TrimSpace(in.Ref),
			Limit:     in.Limit,
		})
	default:
		return nil, fmt.Errorf("unsupported pinax_note action %q", in.Action)
	}
}

func (s *Server) handleStatus(ctx context.Context, in StatusInput) (any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "" {
		action = "vault"
	}
	switch action {
	case "vault":
		return s.service.ValidateVault(ctx, app.VaultRequest{VaultPath: s.vault})
	case "stats":
		return s.service.VaultStats(ctx, app.VaultStatsRequest{VaultPath: s.vault})
	case "doctor":
		return s.service.VaultDoctor(ctx, app.VaultDoctorRequest{VaultPath: s.vault})
	case "index":
		return s.service.IndexStatus(ctx, app.VaultRequest{VaultPath: s.vault})
	case "sync":
		return s.service.SyncStatus(ctx, app.SyncStatusRequest{VaultPath: s.vault})
	case "graph":
		return s.service.GraphSummaryProjection(ctx, s.vault)
	default:
		return nil, fmt.Errorf("unsupported pinax_status action %q", in.Action)
	}
}

func (s *Server) handleAsset(ctx context.Context, in AssetInput) (any, error) {
	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "list":
		return s.service.AssetList(ctx, app.VaultRequest{VaultPath: s.vault})
	case "verify":
		return s.service.AssetVerify(ctx, app.VaultRequest{VaultPath: s.vault})
	case "orphans":
		return s.service.AssetOrphans(ctx, app.VaultRequest{VaultPath: s.vault})
	case "missing":
		return s.service.AssetMissing(ctx, app.VaultRequest{VaultPath: s.vault})
	case "templates":
		return s.service.ListTemplates(ctx, app.VaultRequest{VaultPath: s.vault})
	case "prompts":
		return s.service.PromptSearch(ctx, app.PromptAssetRequest{
			VaultPath: s.vault,
			Query:     strings.TrimSpace(in.Query),
		})
	default:
		return nil, fmt.Errorf("unsupported pinax_asset action %q", in.Action)
	}
}

func (s *Server) handleConfig(ctx context.Context, in ConfigInput) (any, error) {
	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "health":
		healthy := true
		if _, err := s.service.ValidateVault(ctx, app.VaultRequest{VaultPath: s.vault}); err != nil {
			healthy = false
		}
		return uxkit.NormalizeHealthPayload(uxkit.HealthPayload{
			App:     "pinax",
			Version: s.version,
			DB: uxkit.HealthDB{
				Driver:  "sqlite",
				Schema:  "pinax",
				Healthy: healthy,
			},
			MCPTools: append([]string(nil), ToolNames...),
		}), nil
	case "vaults":
		reg, err := vaultregistry.LoadRegistry(vaultregistry.DefaultPaths())
		if err != nil {
			return nil, err
		}
		return reg, nil
	case "projects":
		return s.service.ListProjects(ctx, app.VaultRequest{VaultPath: s.vault})
	case "folders":
		return s.service.ListFolders(ctx, app.FolderListRequest{VaultPath: s.vault, IncludeEmpty: true})
	default:
		return nil, fmt.Errorf("unsupported pinax_config action %q", in.Action)
	}
}

// JSON-RPC 2.0 wire types.

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// ServeHTTP implements Streamable HTTP MCP transport on /mcp.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "POST, DELETE")
		writeRPCJSON(w, http.StatusMethodNotAllowed, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: mcpcore.CodeInvalidRequest, Message: "only POST and DELETE are supported on /mcp"},
		})
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBodyBytes))
	if err != nil {
		writeRPCJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: mcpcore.CodeParseError, Message: fmt.Sprintf("read body failed: %v", err)},
		})
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeRPCJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: mcpcore.CodeInvalidRequest, Message: "empty JSON-RPC request body"},
		})
		return
	}

	if trimmed[0] == '[' {
		var reqs []rpcRequest
		if err := json.Unmarshal(trimmed, &reqs); err != nil || len(reqs) == 0 {
			writeRPCJSON(w, http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: mcpcore.CodeParseError, Message: "invalid JSON-RPC batch payload"},
			})
			return
		}
		var resps []rpcResponse
		for _, req := range reqs {
			resp, isNotif, isInit := s.handleRequest(r.Context(), req)
			if isInit && w.Header().Get("Mcp-Session-Id") == "" {
				w.Header().Set("Mcp-Session-Id", newSessionID(r.Header.Get("Mcp-Session-Id")))
			}
			if !isNotif {
				resps = append(resps, resp)
			}
		}
		if len(resps) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resps)
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeRPCJSON(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: mcpcore.CodeParseError, Message: fmt.Sprintf("invalid JSON: %v", err)},
		})
		return
	}
	resp, isNotif, isInit := s.handleRequest(r.Context(), req)
	if isInit {
		w.Header().Set("Mcp-Session-Id", newSessionID(r.Header.Get("Mcp-Session-Id")))
	} else if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	if isNotif {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeRPCJSON(w, http.StatusOK, resp)
}

// ServeStdio serves newline-delimited JSON-RPC 2.0 MCP traffic until EOF or ctx cancel.
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var mu sync.Mutex
	writeResp := func(resp rpcResponse) error {
		raw, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		mu.Lock()
		defer mu.Unlock()
		_, err = w.Write(raw)
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readLineLimited(br, s.maxBodyBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(trimmed, &req); err != nil {
			if werr := writeResp(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: mcpcore.CodeParseError, Message: fmt.Sprintf("invalid JSON: %v", err)},
			}); werr != nil {
				return werr
			}
			continue
		}
		resp, isNotif, _ := s.handleRequest(ctx, req)
		if isNotif {
			continue
		}
		if werr := writeResp(resp); werr != nil {
			return werr
		}
	}
}

func (s *Server) handleRequest(ctx context.Context, req rpcRequest) (resp rpcResponse, isNotif bool, isInit bool) {
	isNotif = len(bytes.TrimSpace(req.ID)) == 0
	id := req.ID
	if isNotif {
		id = json.RawMessage("null")
	}
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: mcpcore.CodeInvalidRequest, Message: fmt.Sprintf("unsupported jsonrpc version %q", req.JSONRPC)},
		}, false, false
	}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(bytes.TrimSpace(req.Params)) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		proto := strings.TrimSpace(params.ProtocolVersion)
		if proto == "" {
			proto = mcpcore.DefaultProtocolVersion
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": "pinax", "version": s.version},
				"instructions":    s.instructions,
			},
		}, isNotif, true
	case "notifications/initialized", "notifications/cancelled":
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{}}, true, false
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{}}, isNotif, false
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  map[string]any{"tools": s.Tools()},
		}, isNotif, false
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &rpcError{Code: mcpcore.CodeInvalidParams, Message: fmt.Sprintf("invalid tools/call params: %v", err)},
			}, isNotif, false
		}
		rt, ok := s.byName[strings.TrimSpace(params.Name)]
		if !ok {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &rpcError{Code: mcpcore.CodeInvalidParams, Message: fmt.Sprintf("unknown tool %q", params.Name)},
			}, isNotif, false
		}
		out, err := rt.call(ctx, params.Arguments)
		if err != nil {
			rawErr, _ := json.Marshal(map[string]any{"error": redact.Text(err.Error())})
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result: mcpcore.CallToolResult{
					Content: []mcpcore.ContentBlock{{Type: "text", Text: string(rawErr)}},
					IsError: true,
				},
			}, isNotif, false
		}
		text := "{}"
		if out != nil {
			if str, ok := out.(string); ok {
				text = str
			} else if raw, err := json.Marshal(out); err == nil {
				text = string(raw)
			}
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: mcpcore.CallToolResult{
				Content: []mcpcore.ContentBlock{{Type: "text", Text: text}},
			},
		}, isNotif, false
	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{}}, true, false
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: mcpcore.CodeMethodNotFound, Message: fmt.Sprintf("method %q not found", req.Method)},
		}, isNotif, false
	}
}

func writeRPCJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func newSessionID(existing string) string {
	if s := strings.TrimSpace(existing); s != "" {
		return s
	}
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "mcp_" + hex.EncodeToString(b[:])
}

func readLineLimited(br *bufio.Reader, maxBytes int64) ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) && buf.Len() > 0 {
				return buf.Bytes(), nil
			}
			return nil, err
		}
		if int64(buf.Len()+len(chunk)) > maxBytes {
			return nil, fmt.Errorf("JSON-RPC line exceeds max size of %d bytes", maxBytes)
		}
		buf.Write(chunk)
		if !isPrefix {
			return buf.Bytes(), nil
		}
	}
}
