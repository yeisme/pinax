package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
)

type RPCRequest struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params,omitempty"`
}

type RPCDispatcher struct {
	service         *app.Service
	vault           string
	allowWrite      bool
	manifest        ManifestProvider
	readiness       app.ConnectionReadinessOptions
	operationAccess app.OperationAccess
}

type DispatcherOptions struct {
	AllowWrite      bool
	Manifest        ManifestProvider
	Readiness       app.ConnectionReadinessOptions
	OperationAccess app.OperationAccess
}

func NewRPCDispatcherWithOptions(service *app.Service, vault string, options DispatcherOptions) *RPCDispatcher {
	manifest := options.Manifest
	if manifest == nil {
		manifest = defaultManifestProjection
	}
	readiness := options.Readiness
	if readiness.Transport == "" {
		readiness = app.ConnectionReadinessOptions{Mode: "local-vault", Transport: "loopback-http", OwnerAvailable: service != nil}
	}
	access := options.OperationAccess
	if access.PrincipalDigest == "" && access.ScopeDigest == "" {
		access.OwnerLocal = true
	}
	return &RPCDispatcher{service: service, vault: vault, allowWrite: options.AllowWrite, manifest: manifest, readiness: readiness, operationAccess: access}
}

func (d *RPCDispatcher) Call(ctx context.Context, req RPCRequest) (p domain.Projection, err error) {
	defer func() { p.Mode = "json" }()
	pm := req.Params
	str := func(k string) string { return stringParam(pm, k) }
	bl := func(k string) bool { return boolParam(pm, k) }
	in := func(k string) int { return intParam(pm, k) }
	ss := func(k string) []string { return stringSliceParam(pm, k) }
	opID := func(binding string) app.RemoteOperationIdentity {
		return app.RemoteOperationIdentity{OperationID: str("operation_id"), IdempotencyKey: str("idempotency_key"), BindingID: binding, Access: d.operationAccess}
	}
	writeCmds := map[string]string{
		"Pinax.Project.Subproject.Create": "project.subproject.create",
		"Pinax.Folder.Create":             "folder.create", "Pinax.Folder.Rename": "folder.rename", "Pinax.Folder.Move": "folder.move",
		"Pinax.Folder.Delete": "folder.delete", "Pinax.Folder.Adopt": "folder.adopt",
		"Pinax.Inbox.Capture": "inbox.capture", "Pinax.Inbox.Promote": "inbox.promote", "Pinax.Inbox.Discard": "inbox.discard",
		"Pinax.Draft.Create": "draft.create", "Pinax.Draft.Promote": "draft.promote", "Pinax.Draft.Archive": "draft.archive", "Pinax.Draft.Discard": "draft.discard",
		"Pinax.Sync.Push": "sync.push", "Pinax.Sync.Pull": "sync.pull", "Pinax.Sync.Conflicts.Resolve": "sync.conflicts.resolve",
	}
	if cmd, ok := writeCmds[req.Method]; ok {
		if wp, werr := d.ensureWriteAllowed(cmd, pm); werr != nil {
			return wp, werr
		}
	}

	switch req.Method {
	case "Pinax.Transport.Manifest":
		return d.manifest()
	case "Pinax.Connection.Readiness":
		return app.ConnectionReadinessProjection(d.readiness), nil
	case "Pinax.Operation.Get":
		return d.service.OperationShow(ctx, app.OperationRequest{VaultPath: d.vault, OperationID: str("operation_id"), Access: d.operationAccess})
	case "Pinax.Operation.Reconcile":
		return d.service.OperationReconcile(ctx, app.OperationRequest{VaultPath: d.vault, OperationID: str("operation_id"), Access: d.operationAccess})
	case "Pinax.Workbench.Status":
		return d.service.WorkbenchStatus(ctx, app.APIRequest{VaultPath: d.vault, WriteMode: map[bool]string{false: "remote_readonly", true: "remote_allow_write"}[d.allowWrite]})
	case "Pinax.Project.Subproject.List":
		return d.service.ProjectSubprojectList(ctx, app.ProjectWorkspaceRequest{VaultPath: d.vault, Project: str("project")})
	case "Pinax.Project.Subproject.Show":
		return d.service.ProjectSubprojectShow(ctx, app.ProjectWorkspaceRequest{VaultPath: d.vault, Project: str("project"), Subproject: str("subproject")})
	case "Pinax.Project.Subproject.Create":
		return d.service.ProjectSubprojectCreate(ctx, app.ProjectWorkspaceRequest{VaultPath: d.vault, Project: str("project"), Subproject: str("subproject"), Title: str("title"), Template: str("template"), DryRun: bl("dry_run")})
	case "Pinax.Note.List":
		return d.service.ListNotesQuery(ctx, app.NoteListRequest{VaultPath: d.vault, Tags: ss("tags"), Project: str("project"), Group: str("group"), Folder: str("folder"), Kind: str("kind"), Status: str("status"), CreatedAfter: str("created_after"), UpdatedBefore: str("updated_before"), Recent: bl("recent"), Limit: in("limit"), Sort: str("sort"), PathPrefix: str("path_prefix"), Properties: ss("properties"), StrictProperties: bl("strict_properties")})
	case "Pinax.Note.Read":
		return d.service.ShowNoteProjection(ctx, app.ShowNoteRequest{VaultPath: d.vault, NoteRef: str("ref"), Display: defaultStr(strings.TrimSpace(str("display")), "card")})
	case "Pinax.DatabaseView.Render":
		return d.service.RenderDatabaseView(ctx, app.ViewRequest{VaultPath: d.vault, Name: str("name")})
	case "Pinax.Graph.Summary":
		return d.service.GraphSummaryProjection(ctx, d.vault)
	case "Pinax.Folder.List":
		return d.service.ListFolders(ctx, app.FolderListRequest{VaultPath: d.vault, Purpose: str("purpose"), Under: str("under"), IncludeEmpty: bl("include_empty"), Depth: in("depth")})
	case "Pinax.Folder.Show":
		return d.service.ShowFolder(ctx, app.FolderRequest{VaultPath: d.vault, Path: str("path")})
	case "Pinax.Folder.Create":
		return d.service.CreateFolder(ctx, app.FolderOperationRequest{VaultPath: d.vault, Path: str("path"), Purpose: str("purpose"), DryRun: bl("dry_run"), Yes: bl("yes")})
	case "Pinax.Folder.Rename":
		return d.service.RenameFolderRemote(ctx, app.FolderOperationRequest{VaultPath: d.vault, Path: str("path"), TargetPath: str("target_path"), DryRun: bl("dry_run"), Yes: bl("yes"), RequireSnapshot: true, ExpectedRevision: str("expected_revision")}, opID("rpc.folder.rename"))
	case "Pinax.Folder.Move":
		return d.service.MoveFolder(ctx, app.FolderOperationRequest{VaultPath: d.vault, Path: str("path"), TargetParent: str("target_parent"), DryRun: bl("dry_run"), Yes: bl("yes"), RequireSnapshot: true})
	case "Pinax.Folder.Delete":
		return d.service.DeleteFolder(ctx, app.FolderOperationRequest{VaultPath: d.vault, Path: str("path"), EmptyOnly: bl("empty_only"), DryRun: bl("dry_run"), Yes: bl("yes"), RequireSnapshot: true})
	case "Pinax.Folder.Adopt":
		return d.service.AdoptFolder(ctx, app.FolderOperationRequest{VaultPath: d.vault, Path: str("path"), Purpose: str("purpose"), DryRun: bl("dry_run"), Yes: bl("yes")})
	case "Pinax.Folder.RepairPlan":
		return d.service.RepairFolders(ctx, app.FolderRepairRequest{VaultPath: d.vault, Plan: true})
	case "Pinax.Inbox.List":
		return d.service.InboxList(ctx, app.VaultRequest{VaultPath: d.vault})
	case "Pinax.Inbox.Show":
		return d.service.InboxShow(ctx, app.ShowNoteRequest{VaultPath: d.vault, NoteRef: str("ref")})
	case "Pinax.Inbox.Capture":
		return d.service.InboxCaptureRemote(ctx, app.CreateNoteRequest{VaultPath: d.vault, Title: str("title"), Body: str("body"), Tags: ss("tags"), Slug: str("slug"), DryRun: bl("dry_run")}, opID("rpc.inbox.capture"))
	case "Pinax.Inbox.Promote":
		return d.service.InboxPromote(ctx, app.InboxPromoteRequest{VaultPath: d.vault, NoteRef: str("ref"), To: defaultStr(str("to"), "active"), Group: str("group"), Folder: str("folder"), Kind: str("kind"), Yes: bl("yes"), DryRun: bl("dry_run")})
	case "Pinax.Inbox.Discard":
		return d.service.InboxDiscard(ctx, app.NoteMutationRequest{VaultPath: d.vault, NoteRef: str("ref"), Yes: bl("yes"), DryRun: bl("dry_run")})
	case "Pinax.Draft.List":
		return d.service.DraftList(ctx, app.VaultRequest{VaultPath: d.vault})
	case "Pinax.Draft.Show":
		return d.service.DraftShow(ctx, app.ShowNoteRequest{VaultPath: d.vault, NoteRef: str("ref")})
	case "Pinax.Draft.Create":
		return d.service.DraftCreate(ctx, app.CreateNoteRequest{VaultPath: d.vault, Title: str("title"), Body: str("body"), DryRun: bl("dry_run")})
	case "Pinax.Draft.Promote":
		return d.service.DraftPromote(ctx, app.DraftPromoteRequest{VaultPath: d.vault, NoteRef: str("ref"), Status: defaultStr(str("status"), "active"), Folder: str("folder"), Kind: str("kind"), Yes: bl("yes"), DryRun: bl("dry_run")})
	case "Pinax.Draft.Archive":
		return d.service.DraftArchive(ctx, app.NoteMutationRequest{VaultPath: d.vault, NoteRef: str("ref"), Yes: bl("yes"), DryRun: bl("dry_run")})
	case "Pinax.Draft.Discard":
		return d.service.DraftDiscard(ctx, app.NoteMutationRequest{VaultPath: d.vault, NoteRef: str("ref"), Yes: bl("yes"), DryRun: bl("dry_run")})
	case "Pinax.Sync.Push":
		return d.service.SyncPush(ctx, app.SyncRequest{Operation: opID("rpc.sync.push"), VaultPath: d.vault, Target: str("target"), Yes: bl("yes"), DryRun: bl("dry_run"), BaseRevision: str("base_revision"), RemoteRevision: str("remote_revision")})
	case "Pinax.Sync.Pull":
		return d.service.SyncPull(ctx, app.SyncRequest{Operation: opID("rpc.sync.pull"), VaultPath: d.vault, Target: str("target"), Yes: bl("yes"), DryRun: bl("dry_run"), BaseRevision: str("base_revision"), RemoteRevision: str("remote_revision")})
	case "Pinax.Sync.Status":
		return d.service.SyncStatus(ctx, app.SyncStatusRequest{VaultPath: d.vault})
	case "Pinax.Sync.Diff":
		return d.service.SyncDiff(ctx, app.SyncRequest{VaultPath: d.vault, Target: str("target"), DryRun: true, BaseRevision: str("base_revision"), RemoteRevision: str("remote_revision"), ContentDiff: bl("content_diff")})
	case "Pinax.Sync.Conflicts.List":
		return d.service.SyncConflictsList(ctx, app.SyncConflictsListRequest{VaultPath: d.vault})
	case "Pinax.Sync.Conflicts.Diff":
		return d.service.SyncConflictsDiff(ctx, app.SyncConflictFileRequest{VaultPath: d.vault, File: str("file")})
	case "Pinax.Sync.Conflicts.Resolve":
		return d.service.SyncConflictsResolve(ctx, app.SyncConflictResolveRequest{Operation: opID("rpc.sync.conflicts.resolve"), VaultPath: d.vault, File: str("file"), KeepLocal: bl("keep_local"), KeepRemote: bl("keep_remote"), MergedPath: str("merged_path"), Yes: true})
	default:
		cerr := &domain.CommandError{Code: "rpc_method_not_found", Message: "RPC method not found", Hint: fmt.Sprintf("Check whether pinax api routes includes %s", req.Method)}
		return domain.NewErrorProjection("api.rpc", cerr), cerr
	}
}

func (d *RPCDispatcher) ensureWriteAllowed(cmd string, params map[string]any) (domain.Projection, error) {
	if !d.allowWrite {
		err := &domain.CommandError{Code: "write_disabled", Message: "RPC dispatcher is currently read-only", Hint: "Start the API server in allow-write mode and retry"}
		return domain.NewErrorProjection(cmd, err), err
	}
	if !boolParam(params, "dry_run") && !boolParam(params, "yes") {
		err := &domain.CommandError{Code: "approval_required", Message: "Remote writes require yes=true", Hint: "Preview with dry_run=true first, then append yes=true to confirm"}
		return domain.NewErrorProjection(cmd, err), err
	}
	return domain.Projection{}, nil
}
func stringParam(p map[string]any, k string) string { v, _ := p[k].(string); return v }
func boolParam(p map[string]any, k string) bool {
	if b, ok := p[k].(bool); ok {
		return b
	}
	return p[k] == "true"
}
func stringSliceParam(p map[string]any, k string) []string {
	switch t := p[k].(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if t != "" {
			return []string{t}
		}
	}
	return nil
}
func intParam(p map[string]any, k string) int {
	switch t := p[k].(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		var n int
		_, _ = fmt.Sscanf(t, "%d", &n)
		return n
	}
	return 0
}
