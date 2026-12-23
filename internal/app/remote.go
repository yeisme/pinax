package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
)

type APIRequest struct{ VaultPath, Format, WriteMode string }

var (
	releaseCoreIDs          = map[string]bool{"vault.init": true, "vault.validate": true, "vault.stats": true, "vault.doctor": true, "api.routes": true, "transport.manifest": true, "connection.readiness": true, "operation.show": true, "operation.reconcile": true, "mcp.serve": true, "note.add": true, "inbox.capture": true, "journal.daily.append": true, "import.markdown": true, "index.refresh": true, "note.search": true, "note.read": true, "note.list": true, "graph.summary": true, "database.view.render": true, "folder.list": true, "folder.show": true, "inbox.list": true, "inbox.show": true, "proof.loop.run": true, "asset.doctor": true, "repair.plan": true, "organize.plan": true, "folder.repair": true, "version.snapshot": true, "version.restore": true, "repair.apply": true, "organize.apply": true}
	surfaceMap              = map[byte]string{'c': "cli", 'r': "rest", 'p': "rpc", 'm': "mcp", 'd': "dashboard"}
	uiGroupPrefixes         = [][2]string{{"database.", "search.view"}, {"graph.", "graph.view"}, {"sync.", "settings.control"}, {"folder.", "editor.note"}, {"inbox.", "editor.note"}, {"draft.", "editor.note"}, {"note.", "editor.note"}}
	readyCapabilityEvidence = map[string][]string{inboxCaptureCapabilityID: {"test:inbox.capture.dry_run_no_ledger", "test:inbox.capture.idempotent_replay", "test:inbox.capture.reconcile_without_replay"}, folderRenameCapabilityID: {"test:folder.rename.expected_revision", "test:folder.rename.idempotent_replay", "test:folder.rename.reconcile_without_replay"}}
)

const (
	remoteCapabilitySpecTable = `workbench.status|crp|R|err=index_unavailable;project.list|crpm|R|err=project_registry_invalid;project.show|crpm|R|err=project_not_found;project.subproject.list|crpm|R|req=pinax.project_subproject.list.request.v1|err=project_not_found;project.subproject.show|crpm|R|req=pinax.project_subproject.show.request.v1|err=project_not_found,subproject_not_found;project.subproject.create|crp|A|req=pinax.project_subproject.create.request.v1|err=write_disabled,approval_required,project_not_found,invalid_subproject_slug,reserved_subproject_slug;note.read|crpm|RB|cmd=note.show|err=note_not_found,invalid_note_display;note.list|cpm|R|err=property_not_found,invalid_date;database.view.render|crpm|R|req=pinax.database_view.render.request.v1|err=view_not_found,database_view_result_unavailable,calendar_field_required;graph.summary|crpm|R|err=index_unavailable;folder.list|crpm|R|err=invalid_folder_purpose;folder.show|crpm|R|err=folder_not_found,unsafe_folder_path;folder.create|crpm|A|err=write_disabled,approval_required,unsafe_folder_path,invalid_folder_purpose,folder_path_conflict;folder.rename|crpm|AS|err=write_disabled,approval_required,snapshot_required,expected_revision_required,revision_conflict,unsafe_folder_path,folder_not_found,folder_path_conflict,invalid_folder_target,operation_identity_required,idempotency_conflict,operation_store_unavailable,reconcile_required;folder.move|crpm|AS|err=write_disabled,approval_required,unsafe_folder_path,folder_not_found,folder_path_conflict,invalid_folder_target;folder.delete|crpm|AS|err=write_disabled,approval_required,unsafe_folder_path,folder_not_found,folder_not_empty,empty_only_required;folder.adopt|crpm|A|err=write_disabled,approval_required,unsafe_folder_path,folder_not_found,invalid_folder_purpose;folder.repair|crpm|R|err=plan_required;inbox.list|crpm|R|err=index_unavailable;inbox.show|crpm|R|err=note_not_found;inbox.capture|crp|BA|err=write_disabled,approval_required,operation_identity_required,idempotency_conflict,operation_store_unavailable,reconcile_required;inbox.promote|crp|A|err=write_disabled,approval_required,note_not_found,invalid_lifecycle_transition,note_path_conflict;inbox.discard|crp|A|err=write_disabled,approval_required,note_not_found,invalid_lifecycle_transition;draft.list|crpm|R|err=index_unavailable;draft.show|crpm|R|err=note_not_found;draft.create|crp|BA|err=write_disabled,approval_required;draft.promote|crp|A|err=write_disabled,approval_required,note_not_found,invalid_lifecycle_transition;draft.archive|crp|A|err=write_disabled,approval_required,note_not_found,invalid_lifecycle_transition;draft.discard|crp|A|err=write_disabled,approval_required,note_not_found,invalid_lifecycle_transition;sync.status|crp|R|ui=sync.status|err=cloud_not_configured,transport_unavailable;sync.diff|crp|R|ui=sync.plan|err=cloud_not_configured,revision_conflict;sync.push|crp|A|ui=sync.apply|err=write_disabled,approval_required,cloud_not_configured,revision_conflict,reconcile_required,operation_identity_required,idempotency_conflict,operation_store_unavailable;sync.pull|crp|A|ui=sync.apply|err=write_disabled,approval_required,cloud_not_configured,revision_conflict,reconcile_required,operation_identity_required,idempotency_conflict,operation_store_unavailable;sync.conflicts.list|crp|R|ui=sync.conflicts|err=vault_not_initialized;sync.conflicts.diff|crp|R|ui=sync.conflicts|err=conflict_not_found,invalid_conflict_file;sync.conflicts.resolve|crp|A|ui=sync.conflicts|err=approval_required,conflict_not_found,invalid_conflict_file,reconcile_required,operation_identity_required,idempotency_conflict,operation_store_unavailable;vault.init|c||ui=vault.bootstrap|cc=pinax init --vault <vault> --json|lo=cli-proof-loop|err=vault_already_initialized,invalid_vault_path;vault.validate|c|R|ui=vault.bootstrap|lo=cli-proof-loop|err=vault_not_initialized,index_unavailable;vault.stats|c|R|ui=vault.bootstrap|lo=cli-proof-loop|err=vault_not_initialized;vault.doctor|c|R|ui=vault.health|lo=cli-proof-loop|err=vault_not_initialized,index_unavailable;asset.doctor|c|R|ui=vault.health|lo=cli-proof-loop|err=vault_not_initialized;note.add|c|B|ui=editor.note|cc=pinax note add <title> --body <body> --vault <vault> --json|lo=cli-proof-loop|err=note_path_conflict,invalid_note_body;journal.daily.append|c|B|cmd=daily.append|ui=editor.note|cc=pinax journal daily append --body <body> --vault <vault> --json|lo=cli-proof-loop|err=vault_not_initialized;import.markdown|c|A|ui=editor.note|cc=pinax import markdown <path> --vault <vault> --dry-run --json|lo=cli-proof-loop|err=write_disabled,approval_required,unsafe_import_path;index.refresh|c||ui=search.view|lo=cli-proof-loop|err=vault_not_initialized,index_unavailable;note.search|cm|R|ui=search.view|cc=pinax search <query> --vault <vault> --json|lo=cli-proof-loop|err=index_unavailable;proof.loop.run|c|R|ui=proof.gate|lo=cli-proof-loop|err=vault_not_initialized,index_unavailable;repair.plan|cm|R|ui=proof.gate|cc=pinax repair plan --vault <vault> --save --json|lo=cli-proof-loop|err=vault_not_initialized,plan_save_failed;organize.plan|cm|R|ui=proof.gate|cc=pinax organize plan --vault <vault> --save --json|lo=cli-proof-loop|err=vault_not_initialized,plan_save_failed;repair.apply|c|AS|ui=proof.gate|cc=pinax repair apply --vault <vault> --plan <plan-id> --yes --json|lo=cli-proof-loop|err=write_disabled,approval_required,snapshot_required,plan_not_found,plan_stale;organize.apply|c|AS|ui=proof.gate|cc=pinax organize apply --vault <vault> --plan <plan-id> --yes --json|lo=cli-proof-loop|err=write_disabled,approval_required,snapshot_required,plan_not_found,plan_stale;version.snapshot|c||ui=proof.gate|cc=pinax version snapshot --vault <vault> --message <message> --json|lo=cli-proof-loop|err=vault_not_initialized,version_backend_unavailable;version.restore|c|R|ui=proof.gate|cc=pinax version restore <path> --revision HEAD --plan --vault <vault> --json|lo=cli-proof-loop|err=revision_not_found,path_not_found;api.routes|c|R|ui=workbench.status|lo=cli-discovery;transport.manifest|crpm|R|cmd=api.manifest|ui=workbench.status|cc=pinax api manifest --json|req=pinax.transport_manifest.request.v1|res=pinax.transport_manifest.v1;connection.readiness|crpm|R|ui=workbench.status|cc=pinax connection readiness --json|req=pinax.connection_readiness.request.v1|res=pinax.connection_readiness.v1;operation.show|crp|R|ui=workbench.status|cc=pinax operation show <operation-id> --json|res=pinax.operation.v1|err=operation_not_found,operation_store_unavailable;operation.reconcile|crp|R|ui=workbench.status|wg=reconcile_only|cc=pinax operation reconcile <operation-id> --json|res=pinax.operation.v1|err=operation_not_found,operation_store_unavailable,reconcile_required;mcp.serve|c|R|ui=workbench.status|cc=pinax mcp serve --vault <vault>|lo=cli-discovery`
	remoteRESTSpecTable       = `transport.manifest GET /v1/manifest;connection.readiness GET /v1/readiness;operation.show GET /v1/operations/{operation_id};operation.reconcile POST /v1/operations/{operation_id}:reconcile;workbench.status GET /v1/workbench/status;sync.status GET /v1/sync/status;sync.diff POST /v1/sync:diff;sync.push POST /v1/sync:push;sync.pull POST /v1/sync:pull;sync.conflicts.list GET /v1/sync/conflicts;sync.conflicts.diff GET /v1/sync/conflicts:diff;sync.conflicts.resolve POST /v1/sync/conflicts:resolve;project.list GET /v1/projects;project.show GET /v1/projects/{project};project.subproject.list GET /v1/projects/{project}/subprojects;project.subproject.show GET /v1/projects/{project}/subprojects/{subproject};project.subproject.create POST /v1/projects/{project}/subprojects;note.read GET /v1/notes/{ref};database.view.render GET /v1/database/views/{name}:render;graph.summary GET /v1/graph/summary;folder.list GET /v1/folders;folder.show GET /v1/folders/{path};folder.create POST /v1/folders;folder.rename POST /v1/folders/{path}:rename;folder.move POST /v1/folders/{path}:move;folder.delete POST /v1/folders/{path}:delete;folder.adopt POST /v1/folders/{path}:adopt;folder.repair POST /v1/folders:repair-plan;inbox.list GET /v1/inbox;inbox.show GET /v1/inbox/{ref};inbox.capture POST /v1/inbox:capture;inbox.promote POST /v1/inbox/{ref}:promote;inbox.discard POST /v1/inbox/{ref}:discard;draft.list GET /v1/drafts;draft.show GET /v1/drafts/{ref};draft.create POST /v1/drafts;draft.promote POST /v1/drafts/{ref}:promote;draft.archive POST /v1/drafts/{ref}:archive;draft.discard POST /v1/drafts/{ref}:discard`
	remoteRPCSpecTable        = `transport.manifest Pinax.Transport.Manifest;connection.readiness Pinax.Connection.Readiness;operation.show Pinax.Operation.Get;operation.reconcile Pinax.Operation.Reconcile;workbench.status Pinax.Workbench.Status;project.subproject.list Pinax.Project.Subproject.List;project.subproject.show Pinax.Project.Subproject.Show;project.subproject.create Pinax.Project.Subproject.Create;note.read Pinax.Note.Read;note.list Pinax.Note.List;database.view.render Pinax.DatabaseView.Render;graph.summary Pinax.Graph.Summary;folder.list Pinax.Folder.List;folder.show Pinax.Folder.Show;folder.create Pinax.Folder.Create;folder.rename Pinax.Folder.Rename;folder.move Pinax.Folder.Move;folder.delete Pinax.Folder.Delete;folder.adopt Pinax.Folder.Adopt;folder.repair Pinax.Folder.RepairPlan;inbox.list Pinax.Inbox.List;inbox.show Pinax.Inbox.Show;inbox.capture Pinax.Inbox.Capture;inbox.promote Pinax.Inbox.Promote;inbox.discard Pinax.Inbox.Discard;draft.list Pinax.Draft.List;draft.show Pinax.Draft.Show;draft.create Pinax.Draft.Create;draft.promote Pinax.Draft.Promote;draft.archive Pinax.Draft.Archive;draft.discard Pinax.Draft.Discard;sync.push Pinax.Sync.Push;sync.pull Pinax.Sync.Pull;sync.status Pinax.Sync.Status;sync.diff Pinax.Sync.Diff;sync.conflicts.list Pinax.Sync.Conflicts.List;sync.conflicts.diff Pinax.Sync.Conflicts.Diff;sync.conflicts.resolve Pinax.Sync.Conflicts.Resolve`
)

func RemoteCapabilities() []domain.RemoteCapability {
	rows := strings.Split(remoteCapabilitySpecTable, ";")
	caps := make([]domain.RemoteCapability, 0, len(rows))
	for _, row := range rows {
		parts := strings.Split(row, "|")
		surfs := make([]string, len(parts[1]))
		for i := range parts[1] {
			surfs[i] = surfaceMap[parts[1][i]]
		}
		flags := parts[2]
		c := domain.RemoteCapability{ID: parts[0], Surfaces: surfs, SchemaVersion: domain.RemoteCapabilitySchemaVersion, Readonly: strings.ContainsRune(flags, 'R'), BodyAllowed: strings.ContainsRune(flags, 'B'), ApprovalRequired: strings.ContainsRune(flags, 'A'), SnapshotRequired: strings.ContainsRune(flags, 'S'), ReleaseCore: releaseCoreIDs[parts[0]]}
		for _, kv := range parts[3:] {
			k, v, _ := strings.Cut(kv, "=")
			if f, ok := map[string]*string{"cmd": &c.Command, "ui": &c.UIGroup, "wg": &c.WriteGate, "cc": &c.CopyCommand, "lo": &c.LocalOnlyReason, "req": &c.RequestSchema, "res": &c.ResponseSchema}[k]; ok {
				*f = v
			} else if k == "err" {
				c.Errors = strings.Split(v, ",")
			}
		}
		c.Command, c.RequestSchema, c.ResponseSchema = trimmedOr(c.Command, c.ID), trimmedOr(c.RequestSchema, "pinax."+c.ID+".request.v1"), trimmedOr(c.ResponseSchema, "pinax.projection.v1")
		if c.UIGroup == "" {
			for _, p := range uiGroupPrefixes {
				if strings.HasPrefix(c.ID, p[0]) {
					c.UIGroup = p[1]
					break
				}
			}
			c.UIGroup = trimmedOr(c.UIGroup, scPick(strings.Contains(c.Command, "provider"), "provider.status", "workbench.status"))
		}
		c.BodyExposureDefault = scPick(c.BodyAllowed, "explicit", "none")
		c.WriteGate = trimmedOr(c.WriteGate, scPick(c.ApprovalRequired && c.SnapshotRequired, "approval_and_snapshot", scPick(c.ApprovalRequired, "approval", scPick(c.Readonly, "readonly", "write"))))
		c.CopyCommand = trimmedOr(c.CopyCommand, "pinax "+strings.ReplaceAll(c.Command, ".", " ")+" --vault <vault> --json")
		c.ExecutionLocation = scPick(c.LocalOnlyReason != "", "client_local", scPick(slices.Contains(c.Surfaces, "rest") || slices.Contains(c.Surfaces, "rpc"), "remote_service", scPick(slices.Contains(c.Surfaces, "mcp"), "vault_owner", "client_local")))
		c.WriteStrategy = scPick(c.Readonly, "readonly", scPick(strings.HasPrefix(c.ID, "writer.") && strings.Contains(c.ID, ".apply"), "proposal_then_apply", scPick(c.SnapshotRequired, "snapshot_then_apply", "dry_run_then_apply")))
		if slices.Contains(c.Errors, "reconcile_required") || slices.Contains(c.Errors, "outcome_unknown") || slices.Contains(c.Errors, "operation_identity_required") {
			c.Recovery = &domain.RemoteRecoveryContract{IdentityRequired: true, StatusCommand: "pinax operation show <operation-id> --json", ReconcileCommand: "pinax operation reconcile <operation-id> --json"}
		}
		if c.LocalOnlyReason != "" {
			c.OwnerAction = &domain.RemoteOwnerAction{ExecutionLocation: "client_local", Command: c.CopyCommand, Reason: c.LocalOnlyReason}
		}
		caps = append(caps, c)
	}
	return caps
}
func remoteCapByID() map[string]domain.RemoteCapability {
	caps := RemoteCapabilities()
	byID := make(map[string]domain.RemoteCapability, len(caps))
	for _, c := range caps {
		byID[c.ID] = c
	}
	return byID
}
func RemoteRoutes() []domain.RemoteRoute {
	byID, routes := remoteCapByID(), make([]domain.RemoteRoute, 0, 80)
	mk := func(id, surf, method, path, rpc, capID string) domain.RemoteRoute {
		c := byID[capID]
		return domain.RemoteRoute{RouteID: id, Surface: surf, Method: method, Path: path, RPCMethod: rpc, Command: c.Command, CapabilityID: c.ID, SchemaVersion: c.SchemaVersion, ReleaseCore: c.ReleaseCore, Readonly: c.Readonly, BodyAllowed: c.BodyAllowed, ApprovalRequired: c.ApprovalRequired, SnapshotRequired: c.SnapshotRequired, UIGroup: c.UIGroup, BodyExposureDefault: c.BodyExposureDefault, WriteGate: c.WriteGate, CopyCommand: c.CopyCommand, LocalOnlyReason: c.LocalOnlyReason, ExecutionLocation: c.ExecutionLocation, WriteStrategy: c.WriteStrategy, Recovery: c.Recovery, OwnerAction: c.OwnerAction, Errors: c.Errors}
	}
	for _, row := range strings.Split(remoteRESTSpecTable, ";") {
		f := strings.Fields(row)
		routes = append(routes, mk("rest."+f[0], "rest", f[1], f[2], "", scPick(len(f) > 3, f[min(3, len(f)-1)], f[0])))
	}
	for _, row := range strings.Split(remoteRPCSpecTable, ";") {
		f := strings.Fields(row)
		routes = append(routes, mk("rpc."+f[0], "rpc", "CALL", "", f[1], f[0]))
	}
	return routes
}
func FindRemoteRPCMethod(method string) (domain.RemoteRoute, bool) {
	for _, r := range RemoteRoutes() {
		if r.Surface == "rpc" && r.RPCMethod == method {
			return r, true
		}
	}
	return domain.RemoteRoute{}, false
}
func (s *Service) WorkbenchStatus(ctx context.Context, req APIRequest) (domain.Projection, error) {
	return scVault("workbench.status", req.VaultPath, false, func(root string) (domain.Projection, error) {
		idx, wm := scVal(s.IndexStatus(ctx, VaultRequest{VaultPath: root})), trimmedOr(req.WriteMode, "local_cli")
		st := idx.Facts["index_status"]
		var actions []domain.Action
		if idx.Status != "success" || st != "fresh" {
			actions = acts("index_refresh", fmt.Sprintf("pinax index refresh --vault %s --json", shellQuote(root)))
		}
		proj, _ := projWith("workbench.status", "Workbench status read.", map[string]any{"workbench": map[string]any{"vault_root": root, "index_status": st, "write_mode": wm, "body_exposure_default": "none", "profile_status": "not_inspected", "token_status": "not_inspected"}}, idx.Evidence, actions, "ui_group", "workbench.status", "vault_root", root, "index_status", st, "write_mode", wm, "body_exposure_default", "none", "profile_status", "not_inspected", "token_status", "not_inspected")
		if len(actions) > 0 {
			proj.Status = "partial"
		}
		return proj, nil
	})
}
func (s *Service) APIRoutes(_ context.Context, req APIRequest) (domain.Projection, error) {
	routes, caps, core := RemoteRoutes(), RemoteCapabilities(), 0
	for _, c := range caps {
		if c.ReleaseCore {
			core++
		}
	}
	ev := make([]string, len(routes))
	for i, r := range routes {
		ev[i] = fmt.Sprintf("%s %s -> %s", r.Method, trimmedOr(r.Path, r.RPCMethod), r.Command)
	}
	return projWith("api.routes", "API capabilities listed.", map[string]any{"routes": routes, "capabilities": caps}, ev, nil, "routes", intFact(len(routes)), "capabilities", intFact(len(caps)), "release_core", intFact(core), "schema_version", domain.RemoteCapabilitySchemaVersion)
}
func (s *Service) GraphSummaryProjection(ctx context.Context, vaultPath string) (domain.Projection, error) {
	sum, err := s.GraphSummary(ctx, vaultPath)
	if err != nil {
		return errProj("graph.summary", err)
	}
	proj, _ := projWith("graph.summary", "Vault link graph summary generated.", sum, nil, sum.NextActions, "engine", sum.Engine, "index_status", sum.IndexStatus, "total_notes", intFact(sum.TotalNotes), "total_links", intFact(sum.TotalLinks), "resolved", intFact(sum.Resolved), "broken", intFact(sum.Broken), "ambiguous", intFact(sum.Ambiguous), "orphans", intFact(sum.Orphans))
	if sum.Broken > 0 || sum.Ambiguous > 0 || sum.Orphans > 0 {
		proj.Status = "partial"
	}
	return proj, nil
}
