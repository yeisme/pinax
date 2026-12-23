package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/yeisme/cli-kit/httpkit"
	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/mcpserver"
)

type ManifestProvider func() (domain.Projection, error)

type Server struct {
	service                  *app.Service
	vault, tempSecret        string
	allowWrite               bool
	authMode                 AuthMode
	tokenStore               TokenStore
	auditLogger              *AuditLogger
	logger                   *zap.Logger
	exposeGroups, hideGroups []string
	manifest                 ManifestProvider
	readerSessions           *ReaderSessionStore
	readerRootPinned         os.FileInfo
	tokenFileErr             error
	mcpOptions               mcpserver.ServerOptions
	mcpHandler               http.Handler
}

type ServerOptions struct {
	AllowWrite               bool
	AuthMode                 AuthMode
	TokenStore, TokenFile    string
	ExposeGroups, HideGroups []string
	Logger                   *zap.Logger
	Manifest                 ManifestProvider
	ReaderSessions           *ReaderSessionStore
	MCPOptions               mcpserver.ServerOptions
}

type HTTPRPCRequest struct {
	ID     string         `json:"id,omitempty"`
	Method string         `json:"method"`
	Params map[string]any `json:"params,omitempty"`
}

const maxRPCBodyBytes int64 = 1 << 20

func NewServer(service *app.Service, vault string) *Server {
	return NewServerWithOptions(service, vault, ServerOptions{})
}

func NewServerWithOptions(service *app.Service, vault string, options ServerOptions) *Server {
	if abs, err := filepath.Abs(vault); err == nil {
		vault = abs
	}
	s := &Server{service: service, vault: vault, allowWrite: options.AllowWrite, authMode: options.AuthMode, exposeGroups: options.ExposeGroups, hideGroups: options.HideGroups, logger: options.Logger, manifest: options.Manifest, readerSessions: options.ReaderSessions}
	if s.manifest == nil {
		s.manifest = defaultManifestProjection
	}
	s.mcpOptions = options.MCPOptions
	if mcpSrv, err := mcpserver.NewServerWithOptions(s.service, s.vault, s.mcpOptions); err == nil {
		s.mcpHandler = mcpSrv
	}
	if info, err := os.Stat(vault); err == nil {
		s.readerRootPinned = info
	}
	switch options.AuthMode {
	case AuthModeTemp:
		store, scope := NewMemoryTokenStore(), map[TokenScope]ScopeTarget{ScopeRead: {}}
		if options.AllowWrite || s.mcpOptions.AllowWrite {
			scope[ScopeWrite] = ScopeTarget{}
		}
		rec, secret := GenerateTokenRecord("temp", scope, "", "auto")
		_ = store.Create(rec)
		s.tokenStore, s.tempSecret = store, secret
	case AuthModeTokenStore:
		if options.TokenStore != "" && options.TokenFile != "" {
			s.tokenFileErr = fmt.Errorf("token store sources conflict")
		} else if store, err := NewFileTokenStore(defaultStr(options.TokenStore, options.TokenFile)); err != nil {
			s.tokenFileErr = err
		} else {
			s.tokenStore = store
		}
	case AuthModeNone:
	default:
		s.authMode = 0
	}
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if s.isGroupExposed("mcp") && s.mcpHandler != nil {
		mux.Handle("/mcp", s.mcpHandler)
	}
	mux.HandleFunc("/v1/rpc", s.handleRPC)
	for _, grp := range []struct {
		g string
		m map[string]http.HandlerFunc
	}{
		{"capabilities", map[string]http.HandlerFunc{
			"/": s.handleRoot, "/healthz": s.handleHealth, "/v1/health": s.handleHealth, "/v1/manifest": s.handleSimple,
			"/v1/readiness": s.handleSimple, "/v1/capabilities": s.handleSimple, "/v1/workbench/status": s.handleSimple,
		}},
		{"operations", map[string]http.HandlerFunc{"/v1/operations/": s.handleOperations}},
		{"sync", map[string]http.HandlerFunc{
			"/v1/sync/status": s.handleSync, "/v1/sync:diff": s.handleSync, "/v1/sync:push": s.handleSync, "/v1/sync:pull": s.handleSync,
			"/v1/sync/conflicts": s.handleSync, "/v1/sync/conflicts:diff": s.handleSync, "/v1/sync/conflicts:resolve": s.handleSync,
		}},
		{"folders", map[string]http.HandlerFunc{"/v1/folders:repair-plan": s.handleSimple, "/v1/folders": s.handleFolders, "/v1/folders/": s.handleFolders}},
		{"inbox", map[string]http.HandlerFunc{"/v1/inbox:capture": s.handleSimple, "/v1/inbox": s.handleSimple, "/v1/inbox/": s.handleInboxItem}},
		{"drafts", map[string]http.HandlerFunc{"/v1/drafts": s.handleDrafts, "/v1/drafts/": s.handleDraftItem}},
		{"notes", map[string]http.HandlerFunc{"/v1/notes/": s.handleSimple}},
		{"projects", map[string]http.HandlerFunc{"/v1/projects": s.handleProjects, "/v1/projects/": s.handleProjects}},
		{"database", map[string]http.HandlerFunc{"/v1/database/views/": s.handleSimple}},
		{"graph", map[string]http.HandlerFunc{"/v1/graph/summary": s.handleSimple}},
		{"reader", map[string]http.HandlerFunc{
			"/v1/reader/recovery/operation": s.handleReaderRecoveryLookup, "/v1/reader/tags": s.handleReaderTags, "/v1/reader/graph": s.handleReaderGraph,
			"/v1/reader/journals/daily/document": s.handleReaderDailyDocument, "/v1/reader/journals/daily": s.handleReaderDaily, "/v1/reader/source": s.handleReaderSource,
			"/v1/reader/notes": s.handleReaderNotes, "/v1/reader/notes/": s.handleReaderNoteItem, "/v1/reader/search": s.handleReaderSearch, "/v1/reader/assets/": s.handleReaderAssetContent,
		}},
		{"writer", map[string]http.HandlerFunc{
			"/v1/writer/journals/daily/editor-source": s.handleWriterDailyEditorSource, "/v1/writer/journals/daily/edit:propose": s.handleWriterDailyEditPropose,
			"/v1/writer/journals/daily/edit:apply": s.handleWriterDailyEditApply, "/v1/writer/tags:plan": s.handleWriterTagsPlan,
			"/v1/writer/tags:apply": s.handleWriterTagsApply, "/v1/writer/tags:lookup": s.handleWriterTagsLookup,
			"/v1/writer/journals/daily:propose": s.handleWriterDailyPropose, "/v1/writer/journals/daily:apply": s.handleWriterDailyApply,
			"/v1/writer/notes/": s.handleWriterEditorSource, "/v1/writer/capture": s.handleWriterCapture, "/v1/writer/proposals": s.handleWriterPropose,
			"/v1/writer/proposals:apply": s.handleWriterApply, "/v1/writer/organize/plan": s.handleWriterOrganizePlan, "/v1/writer/organize/apply": s.handleWriterOrganizeApply,
		}},
	} {
		if s.isGroupExposed(grp.g) {
			for p, h := range grp.m {
				mux.HandleFunc(p, h)
			}
		}
	}
	return s.accessLogMiddleware(s.authMiddleware(s.cacheMiddleware(mux)))
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	spec := map[string][4]string{
		"/v1/sync/status":            {"GET", "sync.status", "Sync status only supports GET", ""},
		"/v1/sync:diff":              {"POST", "sync.diff", "Sync diff only supports POST", ""},
		"/v1/sync:push":              {"POST", "sync.push", "Sync push only supports POST", "W"},
		"/v1/sync:pull":              {"POST", "sync.pull", "Sync pull only supports POST", "W"},
		"/v1/sync/conflicts":         {"GET", "sync.conflicts.list", "Conflict listing only supports GET", ""},
		"/v1/sync/conflicts:diff":    {"GET", "sync.conflicts.diff", "Conflict diff only supports GET", ""},
		"/v1/sync/conflicts:resolve": {"POST", "sync.conflicts.resolve", "Conflict resolution only supports POST", "W"},
	}[r.URL.Path]
	if !requireMethod(w, r, spec[0], spec[1], spec[2]) || (spec[3] == "W" && !s.requireWriteGate(w, r, spec[1], false)) {
		return
	}
	ctx, q := r.Context(), r.URL.Query()
	var p domain.Projection
	var err error
	switch r.URL.Path {
	case "/v1/sync/status":
		p, err = s.service.SyncStatus(ctx, app.SyncStatusRequest{VaultPath: s.vault})
	case "/v1/sync:diff":
		req := s.syncReq(r)
		req.DryRun = true
		p, err = s.service.SyncDiff(ctx, req)
	case "/v1/sync:push", "/v1/sync:pull":
		req := s.syncReq(r)
		req.Yes, req.Operation = true, opIdentity(r, "rest."+spec[1])
		if r.URL.Path == "/v1/sync:push" {
			p, err = s.service.SyncPush(ctx, req)
		} else {
			p, err = s.service.SyncPull(ctx, req)
		}
	case "/v1/sync/conflicts":
		p, err = s.service.SyncConflictsList(ctx, app.SyncConflictsListRequest{VaultPath: s.vault})
	case "/v1/sync/conflicts:diff":
		p, err = s.service.SyncConflictsDiff(ctx, app.SyncConflictFileRequest{VaultPath: s.vault, File: q.Get("file")})
	case "/v1/sync/conflicts:resolve":
		p, err = s.service.SyncConflictsResolve(ctx, app.SyncConflictResolveRequest{Operation: opIdentity(r, "rest.sync.conflicts.resolve"), VaultPath: s.vault, File: q.Get("file"), KeepLocal: boolQuery(q, "keep_local"), KeepRemote: boolQuery(q, "keep_remote"), MergedPath: q.Get("merged_path"), Yes: true})
	}
	writeProjection(w, p, err)
}

func defaultManifestProjection() (domain.Projection, error) {
	readerCaps := []string{
		"reader.asset", "reader.composed_document", "reader.daily", "reader.daily.document",
		"reader.document", "reader.graph", "reader.links", "reader.meta", "reader.notes",
		"reader.recovery.lookup", "reader.rich_document", "reader.search", "reader.source",
		"reader.source_export", "reader.tags",
	}
	caps := make([]map[string]any, 0, len(readerCaps))
	for _, id := range readerCaps {
		caps = append(caps, map[string]any{
			"id":                 id,
			"readonly":           true,
			"execution_location": "vault_owner",
			"write_strategy":     "readonly",
			"available_surfaces": []string{"rest"},
		})
	}
	raw, _ := json.Marshal(caps)
	sum := sha256.Sum256(raw)
	manifest := map[string]any{
		"schema_version": "pinax.transport_manifest.v1",
		"digest":         "sha256:" + hex.EncodeToString(sum[:]),
		"app":            "pinax",
		"version":        uxkit.CanonicalVersion,
		"mcp_tools":      mcpserver.ToolNames,
		"capabilities":   caps,
	}
	p := domain.NewProjection("transport.manifest", "Pinax V5 transport manifest.")
	p.Data = map[string]any{"manifest": manifest}
	return p, nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet, "api.health", "Health endpoint only supports GET") {
		return
	}
	dbHealthy := s.service != nil
	if dbHealthy && strings.TrimSpace(s.vault) != "" {
		if _, err := os.Stat(s.vault); err != nil {
			dbHealthy = false
		}
	}
	status := "ok"
	if !dbHealthy {
		status = "degraded"
	}
	_ = uxkit.WriteHealthJSON(w, uxkit.HealthPayload{
		App:           "pinax",
		Version:       uxkit.CanonicalVersion,
		Status:        status,
		ConfigVersion: 1,
		DB: uxkit.HealthDB{
			Driver:  "sqlite",
			Schema:  "pinax",
			Healthy: dbHealthy,
		},
		MCPTools: append([]string(nil), mcpserver.ToolNames...),
	})
}

func (s *Server) handleSimple(w http.ResponseWriter, r *http.Request) {
	ctx, q, path := r.Context(), r.URL.Query(), r.URL.Path
	cutColon := func(prefix, want, cmd, code, msg string) (string, bool) {
		id, action, ok := strings.Cut(strings.Trim(strings.TrimPrefix(path, prefix), "/"), ":")
		if !ok || action != want || id == "" {
			s.handleRouteNotFound(w, r)
			return "", false
		}
		id, err := url.PathUnescape(id)
		if err != nil {
			writeErr(w, cmd, code, msg, "", 400)
			return "", false
		}
		return id, true
	}
	var p domain.Projection
	var err error
	switch {
	case path == "/v1/manifest":
		if !requireMethod(w, r, "GET", "api.manifest", "Transport manifest only supports GET") {
			return
		}
		p, err = s.manifest()
	case path == "/v1/readiness":
		if !requireMethod(w, r, "GET", "connection.readiness", "Connection readiness only supports GET") {
			return
		}
		p = app.ConnectionReadinessProjection(app.ConnectionReadinessOptions{Mode: "local-vault", Transport: "loopback-http", AuthMode: authModeLabel(s.authMode), OwnerAvailable: s.service != nil})
	case path == "/v1/folders:repair-plan":
		if !requireMethod(w, r, "POST", "", "") {
			return
		}
		p, err = s.service.RepairFolders(ctx, app.FolderRepairRequest{VaultPath: s.vault, Plan: true})
	case path == "/v1/inbox:capture":
		if !requireMethod(w, r, "POST", "", "") || !s.requireWriteGate(w, r, "inbox.capture", true) {
			return
		}
		p, err = s.service.InboxCaptureRemote(ctx, app.CreateNoteRequest{VaultPath: s.vault, Title: q.Get("title"), Body: q.Get("body"), Tags: strings.FieldsFunc(q.Get("tags"), func(c rune) bool { return c == ',' }), Slug: q.Get("slug"), DryRun: boolQuery(q, "dry_run")}, opIdentity(r, "rest.inbox.capture"))
	default:
		if !requireMethod(w, r, "GET", "", "") {
			return
		}
		switch {
		case path == "/v1/capabilities":
			p, err = s.service.APIRoutes(ctx, app.APIRequest{VaultPath: s.vault})
		case path == "/v1/workbench/status":
			p, err = s.service.WorkbenchStatus(ctx, app.APIRequest{VaultPath: s.vault, WriteMode: map[bool]string{false: "remote_readonly", true: "remote_allow_write"}[s.allowWrite]})
		case path == "/v1/inbox":
			p, err = s.service.InboxList(ctx, app.VaultRequest{VaultPath: s.vault})
		case strings.HasPrefix(path, "/v1/notes/"):
			p, err = s.service.ShowNoteProjection(ctx, app.ShowNoteRequest{VaultPath: s.vault, NoteRef: strings.Trim(strings.TrimPrefix(path, "/v1/notes/"), "/"), Display: defaultStr(q.Get("display"), "card")})
		case strings.HasPrefix(path, "/v1/database/views/"):
			if id, ok := cutColon("/v1/database/views/", "render", "database.view.render", "invalid_view_name", "database view name cannot be resolved"); ok {
				p, err = s.service.RenderDatabaseView(ctx, app.ViewRequest{VaultPath: s.vault, Name: id})
			} else {
				return
			}
		case path == "/v1/graph/summary":
			p, err = s.service.GraphSummaryProjection(ctx, s.vault)
		}
	}
	writeProjection(w, p, err)
}

func (s *Server) isGroupExposed(group string) bool {
	if len(s.exposeGroups) > 0 {
		return slices.Contains(s.exposeGroups, group)
	}
	return !slices.Contains(s.hideGroups, group)
}
func (s *Server) writeAudit(tokenID, method, path, scope, group string, status int) {
	if s.auditLogger != nil {
		_ = s.auditLogger.Log(AuditEntry{TokenID: tokenID, Method: method, Path: path, Scope: scope, Group: group, Status: status})
	}
}
func writeErr(w http.ResponseWriter, cmd, code, msg, hint string, status int) {
	writeProjectionStatus(w, domain.NewErrorProjection(cmd, &domain.CommandError{Code: code, Message: msg, Hint: hint}), status)
}
func requireMethod(w http.ResponseWriter, r *http.Request, method, cmd, msg string) bool {
	if r.Method != method {
		writeErr(w, defaultStr(cmd, "api.route"), "method_not_allowed", defaultStr(msg, "API route does not support this HTTP method"), "", 405)
		return false
	}
	return true
}
func (s *Server) requireWriteGate(w http.ResponseWriter, r *http.Request, cmd string, allowDryRun bool) bool {
	if !s.allowWrite {
		writeErr(w, cmd, "write_disabled", "Remote writes are not enabled", "Use pinax api serve --allow-write", 403)
		return false
	}
	if q := r.URL.Query(); !boolQuery(q, "yes") && (!allowDryRun || !boolQuery(q, "dry_run")) {
		writeErr(w, cmd, "approval_required", "Write confirmation is required", "Pass yes=true to confirm", 400)
		return false
	}
	return true
}
func (s *Server) requireWriteAction(w http.ResponseWriter, r *http.Request, cmd string) bool {
	return requireMethod(w, r, "POST", "", "") && s.requireWriteGate(w, r, cmd, false)
}
func opIdentity(r *http.Request, binding string) app.RemoteOperationIdentity {
	return app.RemoteOperationIdentity{OperationID: r.Header.Get("X-Pinax-Operation-ID"), IdempotencyKey: r.Header.Get("Idempotency-Key"), BindingID: binding, Access: operationAccessFromRequest(r)}
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		s.handleRouteNotFound(w, r)
		return
	}
	if !requireMethod(w, r, "GET", "api.root", "API root only supports GET") {
		return
	}
	p := domain.NewProjection("api.root", "Pinax local API is running.")
	p.Facts["capabilities_url"], p.Facts["manifest_url"], p.Facts["readiness_url"], p.Facts["routes_command"] = "/v1/capabilities", "/v1/manifest", "/v1/readiness", "pinax api routes --vault <vault> --json"
	p.Actions = []domain.Action{{Name: "list-routes", Command: p.Facts["routes_command"]}}
	p.Data = map[string]any{"service": "pinax.local_api", "capabilities_url": "/v1/capabilities", "manifest_url": "/v1/manifest", "readiness_url": "/v1/readiness", "routes_command": p.Facts["routes_command"], "schema_command": "pinax api schema export --format openapi --vault <vault> --json"}
	writeProjectionStatus(w, p, 200)
}

func (s *Server) accessLogMiddleware(next http.Handler) http.Handler {
	if s.logger == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, rec := time.Now(), &auditStatusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = 200
		}
		fields := []zap.Field{zap.String("method", r.Method), zap.String("path", r.URL.Path), zap.Int("status", rec.status), zap.Duration("duration", time.Since(start))}
		if group := lookupRouteGroup(r.URL.Path); group != "" {
			fields = append(fields, zap.String("group", group))
		}
		s.logger.Info("api.request", fields...)
	})
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.URL.Path == "/v1/folders" || r.URL.Path == "/v1/folders/" {
		if r.Method == "GET" {
			p, err := s.service.ListFolders(r.Context(), app.FolderListRequest{VaultPath: s.vault, Purpose: q.Get("purpose"), Under: q.Get("under"), IncludeEmpty: boolQuery(q, "include_empty"), Depth: intQuery(q, "depth")})
			writeProjection(w, p, err)
		} else if r.Method == "POST" {
			if s.requireWriteGate(w, r, "folder.create", true) {
				p, err := s.service.CreateFolder(r.Context(), app.FolderOperationRequest{VaultPath: s.vault, Path: q.Get("path"), Purpose: q.Get("purpose"), DryRun: boolQuery(q, "dry_run"), Yes: boolQuery(q, "yes")})
				writeProjection(w, p, err)
			}
		} else {
			requireMethod(w, r, "GET", "", "")
		}
		return
	}
	pathPart, action, _ := strings.Cut(strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/folders/"), "/"), ":")
	folderPath, err := url.PathUnescape(pathPart)
	if err != nil {
		writeErr(w, "folder.show", "unsafe_folder_path", "folder path cannot be resolved", "", 400)
		return
	}
	if action == "" && r.Method == "GET" {
		p, err := s.service.ShowFolder(r.Context(), app.FolderRequest{VaultPath: s.vault, Path: folderPath})
		writeProjection(w, p, err)
		return
	}
	if !requireMethod(w, r, "POST", "", "") {
		return
	}
	if !slices.Contains([]string{"rename", "move", "delete", "adopt"}, action) {
		s.handleRouteNotFound(w, r)
		return
	}
	if !s.requireWriteGate(w, r, "folder."+action, true) {
		return
	}
	req := app.FolderOperationRequest{VaultPath: s.vault, Path: folderPath, TargetPath: q.Get("target_path"), TargetParent: q.Get("target_parent"), Purpose: q.Get("purpose"), EmptyOnly: boolQuery(q, "empty_only"), DryRun: boolQuery(q, "dry_run"), Yes: boolQuery(q, "yes"), RequireSnapshot: action != "adopt", ExpectedRevision: q.Get("expected_revision")}
	fns := map[string]func() (domain.Projection, error){
		"rename": func() (domain.Projection, error) {
			return s.service.RenameFolderRemote(r.Context(), req, opIdentity(r, "rest.folder.rename"))
		},
		"move":   func() (domain.Projection, error) { return s.service.MoveFolder(r.Context(), req) },
		"delete": func() (domain.Projection, error) { return s.service.DeleteFolder(r.Context(), req) },
		"adopt":  func() (domain.Projection, error) { return s.service.AdoptFolder(r.Context(), req) },
	}
	p, err := fns[action]()
	writeProjection(w, p, err)
}

func (s *Server) handleOperations(w http.ResponseWriter, r *http.Request) {
	val := strings.TrimPrefix(r.URL.Path, "/v1/operations/")
	reconcile, opID := strings.HasSuffix(val, ":reconcile"), strings.TrimSuffix(val, ":reconcile")
	if opID == "" || strings.Contains(opID, "/") {
		writeErr(w, "operation.show", "operation_not_found", "Operation was not found", "", 404)
		return
	}
	req := app.OperationRequest{VaultPath: s.vault, OperationID: opID, Access: operationAccessFromRequest(r)}
	if reconcile && requireMethod(w, r, "POST", "operation.reconcile", "Operation reconciliation only supports POST") {
		p, err := s.service.OperationReconcile(r.Context(), req)
		writeProjection(w, p, err)
	} else if !reconcile && requireMethod(w, r, "GET", "operation.show", "Operation status only supports GET") {
		p, err := s.service.OperationShow(r.Context(), req)
		writeProjection(w, p, err)
	}
}

func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/projects" || r.URL.Path == "/v1/projects/" {
		if requireMethod(w, r, "GET", "", "") {
			p, err := s.service.ListProjects(r.Context(), app.VaultRequest{VaultPath: s.vault})
			writeProjection(w, p, err)
		}
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/projects/"), "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		s.handleRouteNotFound(w, r)
		return
	}
	project, q := parts[0], r.URL.Query()
	if len(parts) == 2 && parts[1] == "subprojects" && r.Method == "POST" {
		if s.requireWriteGate(w, r, "project.subproject.create", true) {
			p, err := s.service.ProjectSubprojectCreate(r.Context(), app.ProjectWorkspaceRequest{VaultPath: s.vault, Project: project, Subproject: q.Get("subproject"), Title: q.Get("title"), Template: q.Get("template"), DryRun: boolQuery(q, "dry_run")})
			writeProjection(w, p, err)
		}
		return
	}
	if len(parts) > 3 || (len(parts) >= 2 && parts[1] != "subprojects") {
		s.handleRouteNotFound(w, r)
		return
	}
	if !requireMethod(w, r, "GET", "", "") {
		return
	}
	var p domain.Projection
	var err error
	switch {
	case len(parts) == 1:
		p, err = s.service.ProjectShow(r.Context(), app.ProjectRequest{VaultPath: s.vault, Slug: project})
	case len(parts) == 2:
		p, err = s.service.ProjectSubprojectList(r.Context(), app.ProjectWorkspaceRequest{VaultPath: s.vault, Project: project})
	default:
		p, err = s.service.ProjectSubprojectShow(r.Context(), app.ProjectWorkspaceRequest{VaultPath: s.vault, Project: project, Subproject: parts[2]})
	}
	writeProjection(w, p, err)
}

func (s *Server) handleInboxItem(w http.ResponseWriter, r *http.Request) {
	ref, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/inbox/"), ":")
	q, ctx := r.URL.Query(), r.Context()
	if cmd, ok := map[string]string{"promote": "inbox.promote", "discard": "inbox.discard"}[action]; ok {
		if !s.requireWriteAction(w, r, cmd) {
			return
		}
	} else if !requireMethod(w, r, "GET", "", "") {
		return
	}
	var p domain.Projection
	var err error
	switch action {
	case "promote":
		p, err = s.service.InboxPromote(ctx, app.InboxPromoteRequest{VaultPath: s.vault, NoteRef: ref, To: defaultStr(q.Get("to"), "active"), Group: q.Get("group"), Folder: q.Get("folder"), Kind: q.Get("kind"), Yes: true, DryRun: boolQuery(q, "dry_run")})
	case "discard":
		p, err = s.service.InboxDiscard(ctx, app.NoteMutationRequest{VaultPath: s.vault, NoteRef: ref, Yes: true, DryRun: boolQuery(q, "dry_run")})
	default:
		p, err = s.service.InboxShow(ctx, app.ShowNoteRequest{VaultPath: s.vault, NoteRef: ref})
	}
	writeProjection(w, p, err)
}
func (s *Server) handleDrafts(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		p, err := s.service.DraftList(r.Context(), app.VaultRequest{VaultPath: s.vault})
		writeProjection(w, p, err)
	} else if r.Method == "POST" {
		if s.requireWriteGate(w, r, "draft.create", false) {
			q := r.URL.Query()
			p, err := s.service.DraftCreate(r.Context(), app.CreateNoteRequest{VaultPath: s.vault, Title: q.Get("title"), Body: q.Get("body")})
			writeProjection(w, p, err)
		}
	} else {
		requireMethod(w, r, "GET", "", "")
	}
}
func (s *Server) handleDraftItem(w http.ResponseWriter, r *http.Request) {
	ref, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/drafts/"), ":")
	q, ctx := r.URL.Query(), r.Context()
	if cmd, ok := map[string]string{"promote": "draft.promote", "archive": "draft.archive", "discard": "draft.discard"}[action]; ok {
		if !s.requireWriteAction(w, r, cmd) {
			return
		}
	} else if !requireMethod(w, r, "GET", "", "") {
		return
	}
	var p domain.Projection
	var err error
	switch action {
	case "promote":
		p, err = s.service.DraftPromote(ctx, app.DraftPromoteRequest{VaultPath: s.vault, NoteRef: ref, Status: defaultStr(q.Get("status"), "active"), Folder: q.Get("folder"), Kind: q.Get("kind"), Yes: true, DryRun: boolQuery(q, "dry_run")})
	case "archive":
		p, err = s.service.DraftArchive(ctx, app.NoteMutationRequest{VaultPath: s.vault, NoteRef: ref, Yes: true, DryRun: boolQuery(q, "dry_run")})
	case "discard":
		p, err = s.service.DraftDiscard(ctx, app.NoteMutationRequest{VaultPath: s.vault, NoteRef: ref, Yes: true, DryRun: boolQuery(q, "dry_run")})
	default:
		p, err = s.service.DraftShow(ctx, app.ShowNoteRequest{VaultPath: s.vault, NoteRef: ref})
	}
	writeProjection(w, p, err)
}

func (s *Server) syncReq(r *http.Request) app.SyncRequest {
	q := r.URL.Query()
	return app.SyncRequest{VaultPath: s.vault, Target: defaultStr(strings.TrimSpace(q.Get("target")), "capsa"), Yes: boolQuery(q, "yes"), DryRun: boolQuery(q, "dry_run"), BaseRevision: q.Get("base_revision"), RemoteRevision: q.Get("remote_revision"), ContentDiff: boolQuery(q, "content_diff")}
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	fail := func(req HTTPRPCRequest, rt domain.RemoteRoute, cmd, code, msg, hint string, status int) {
		p := domain.NewErrorProjection(cmd, &domain.CommandError{Code: code, Message: msg, Hint: hint})
		writeProjectionStatus(w, p, status)
		s.logRPCRequest(start, req, rt, status, p)
	}
	var req HTTPRPCRequest
	switch {
	case r.Method != "POST":
		fail(req, domain.RemoteRoute{}, "api.rpc", "method_not_allowed", "RPC endpoint only supports POST", "", 405)
		return
	case httpkit.DecodeInto(w, r, &req, httpkit.WithMaxBodyBytes(maxRPCBodyBytes), httpkit.WithAllowUnknownFields(), httpkit.WithAllowTrailingData()) != nil:
		fail(req, domain.RemoteRoute{}, "api.rpc", "invalid_rpc_request", "RPC request body must be valid JSON", "", 400)
		return
	case strings.TrimSpace(req.Method) == "":
		fail(req, domain.RemoteRoute{}, "api.rpc", "rpc_method_required", "RPC method is required", "", 400)
		return
	}
	route, ok := app.FindRemoteRPCMethod(req.Method)
	switch {
	case !ok:
		fail(req, domain.RemoteRoute{}, "api.rpc", "rpc_method_not_found", "RPC method not found", fmt.Sprintf("Check whether pinax api routes includes %s", req.Method), 404)
		return
	case !s.isGroupExposed(rpcRouteGroup(route)):
		fail(req, route, "api.route", "route_not_found", "API route not found", "", 404)
		return
	case !route.Readonly && !s.allowWrite:
		fail(req, route, route.Command, "write_disabled", "API server is currently read-only", "Start with pinax api serve --allow-write and retry", 403)
		return
	case !route.Readonly && !boolParam(req.Params, "yes") && !boolParam(req.Params, "dry_run"):
		fail(req, route, route.Command, "approval_required", "Remote RPC writes require yes=true", "Preview with dry_run=true first, then include yes=true to confirm", 400)
		return
	}
	p, err := NewRPCDispatcherWithOptions(s.service, s.vault, DispatcherOptions{
		AllowWrite: s.allowWrite, Manifest: s.manifest,
		Readiness:       app.ConnectionReadinessOptions{Mode: "local-vault", Transport: "loopback-http", AuthMode: authModeLabel(s.authMode), OwnerAvailable: s.service != nil},
		OperationAccess: operationAccessFromRequest(r),
	}).Call(r.Context(), RPCRequest{Method: req.Method, Params: req.Params})
	status := projectionHTTPStatus(p, err)
	writeProjectionStatus(w, p, status)
	s.logRPCRequest(start, req, route, status, p)
}

func (s *Server) logRPCRequest(start time.Time, req HTTPRPCRequest, route domain.RemoteRoute, status int, p domain.Projection) {
	if s.logger == nil {
		return
	}
	fields := []zap.Field{zap.String("rpc_method", req.Method), zap.Int("status", status), zap.Duration("duration", time.Since(start))}
	if req.ID != "" {
		fields = append(fields, zap.String("rpc_id", req.ID))
	}
	if route.Command != "" {
		fields = append(fields, zap.String("command", route.Command), zap.String("group", rpcRouteGroup(route)), zap.Bool("readonly", route.Readonly))
	} else if p.Command != "" {
		fields = append(fields, zap.String("command", p.Command))
	}
	if p.Error != nil {
		fields = append(fields, zap.String("error_code", p.Error.Code))
	}
	s.logger.Info("api.rpc", fields...)
}

var projectionErrorStatus = map[string]int{
	"write_disabled": 403, "insufficient_scope": 403,
	"rpc_method_not_found": 404, "route_not_found": 404, "note_not_found": 404, "folder_not_found": 404, "operation_not_found": 404,
	"revision_conflict": 409, "lock_held": 409, "folder_path_conflict": 409, "note_path_conflict": 409, "idempotency_conflict": 409,
	"backend_unavailable": 503, "transport_unavailable": 503, "cloud_backend_unavailable": 503, "operation_store_unavailable": 503,
	"internal_error": 500,
}

func projectionHTTPStatus(p domain.Projection, err error) int {
	if err == nil {
		return 200
	}
	if p.Error != nil {
		if st, ok := projectionErrorStatus[p.Error.Code]; ok {
			return st
		}
	}
	return 400
}

func rpcRouteGroup(route domain.RemoteRoute) string {
	first, _, _ := strings.Cut(route.CapabilityID, ".")
	if mapped, ok := map[string]string{"project": "projects", "folder": "folders", "note": "notes", "draft": "drafts", "task": "tasks", "transport": "capabilities", "connection": "capabilities", "monitor": "capabilities", "activity": "capabilities", "workbench": "capabilities", "operation": "operations"}[first]; ok {
		return mapped
	}
	return first
}

func (s *Server) handleRouteNotFound(w http.ResponseWriter, _ *http.Request) {
	writeErr(w, "api.route", "route_not_found", "API route not found", "", 404)
}
func writeProjection(w http.ResponseWriter, p domain.Projection, err error) {
	writeProjectionStatus(w, p, projectionHTTPStatus(p, err))
}

func writeProjectionStatus(w http.ResponseWriter, p domain.Projection, status int) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	p.Mode = "json"
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(p)
}

func ListenAndServe(ctx context.Context, service *app.Service, vault string, port int, logf func(string, ...any), options ...ServerOptions) error {
	var opts ServerOptions
	if len(options) > 0 {
		opts = options[0]
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	srv := NewServerWithOptions(service, vault, opts)
	if srv.authMode != AuthModeNone {
		if al, err := NewAuditLogger(filepath.Join(vault, ".pinax", "events", "api-audit.jsonl")); err == nil {
			srv.auditLogger = al
			defer func() { _ = al.Close() }()
		}
	}
	apiURL := "http://" + listener.Addr().String()
	if srv.logger != nil {
		srv.logger.Info("pinax api ready", zap.String("url", apiURL), zap.String("vault", vault), zap.Bool("allow_write", srv.allowWrite), zap.String("auth_mode", authModeLabel(srv.authMode)))
		if srv.tempSecret != "" {
			fmt.Fprintf(os.Stderr, "Temp token: %s\n", srv.tempSecret)
		}
	} else if logf != nil {
		logf("Pinax local API: %s", apiURL)
		if srv.tempSecret != "" {
			logf("Temp token: %s", srv.tempSecret)
		}
	}
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()
	if err = httpSrv.Serve(listener); err == http.ErrServerClosed {
		return nil
	}
	return err
}

func authModeLabel(mode AuthMode) string {
	return map[AuthMode]string{AuthModeTemp: "temp-token", AuthModeTokenStore: "token-store", AuthModeNone: "none", AuthModeUnset: "unset"}[mode]
}
func defaultStr(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}
func boolQuery(v url.Values, key string) bool {
	s := strings.ToLower(strings.TrimSpace(v.Get(key)))
	return s == "true" || s == "1" || s == "yes"
}
func intQuery(v url.Values, key string) int {
	if n, err := strconv.Atoi(strings.TrimSpace(v.Get(key))); err == nil && n >= 0 {
		return n
	}
	return 0
}
