package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/internal/records"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

const (
	inboxCaptureCapabilityID    = "inbox.capture"
	folderRenameCapabilityID    = "folder.rename"
	InboxJudgmentCommand        = "inbox.judgment"
	JudgmentEnvProfile          = "PINAX_JUDGMENT_PROFILE"
	JudgmentEnvProfileRevision  = "PINAX_JUDGMENT_PROFILE_REVISION"
	JudgmentEnvProvider         = "PINAX_JUDGMENT_PROVIDER"
	JudgmentEnvModel            = "PINAX_JUDGMENT_MODEL"
	JudgmentEnvCredentialSource = "PINAX_JUDGMENT_CREDENTIAL_SOURCE"
	JudgmentEnvCredentialRef    = "PINAX_JUDGMENT_CREDENTIAL_REF"
	JudgmentEnvCredentialEnv    = "PINAX_JUDGMENT_CREDENTIAL_ENV"
	JudgmentEnvProject          = "PINAX_JUDGMENT_PROJECT"
	JudgmentEnvAttempt          = "PINAX_JUDGMENT_ATTEMPT"
)

type InboxReviewRequest struct {
	VaultPath, After string
	Limit            int
}
type InboxReviewItem struct {
	NoteID  string          `json:"note_id,omitempty"`
	Path    string          `json:"path"`
	Title   string          `json:"title"`
	Source  string          `json:"source"`
	Status  string          `json:"status,omitempty"`
	Snippet string          `json:"snippet,omitempty"`
	Reason  string          `json:"reason"`
	Related []SearchShowRef `json:"related,omitempty"`
	Actions []domain.Action `json:"actions"`
}
type InboxReviewResult struct {
	Items     []InboxReviewItem `json:"items"`
	Total     int               `json:"total"`
	Remaining int               `json:"remaining"`
	NextAfter string            `json:"next_after,omitempty"`
}
type DraftPromoteRequest struct {
	VaultPath, NoteRef, Status, Folder, Kind string
	Yes, DryRun                              bool
}
type InboxPromoteRequest struct {
	VaultPath, NoteRef, To, Group, Folder, Kind string
	Yes, DryRun                                 bool
}
type RemoteOperationIdentity struct {
	OperationID, IdempotencyKey, BindingID string
	Access                                 OperationAccess
}
type inboxOperationResult struct {
	Path          string `json:"path,omitempty"`
	PlannedPath   string `json:"planned_path,omitempty"`
	NoteID        string `json:"note_id,omitempty"`
	RecordEventID string `json:"record_event_id,omitempty"`
	LedgerSeq     string `json:"ledger_seq,omitempty"`
}
type inboxOperationReceipt struct {
	NoteID        string `json:"note_id"`
	Path          string `json:"path"`
	RecordEventID string `json:"record_event_id,omitempty"`
	Proof         string `json:"proof"`
}
type folderOperationResult struct {
	SourcePath     string `json:"source_path"`
	TargetPath     string `json:"target_path"`
	SnapshotID     string `json:"snapshot_id"`
	RevisionBefore string `json:"revision_before"`
	RevisionAfter  string `json:"revision_after,omitempty"`
	UpdatedNotes   string `json:"updated_notes,omitempty"`
}
type folderOperationReceipt struct {
	SourcePath     string `json:"source_path"`
	TargetPath     string `json:"target_path"`
	SnapshotID     string `json:"snapshot_id"`
	RevisionBefore string `json:"revision_before"`
	RevisionAfter  string `json:"revision_after"`
	Proof          string `json:"proof"`
}
type remoteOpHooks struct {
	capabilityID, failMsg, preflightMsg, applyMsg, completeMsg string
	preflight                                                  func() (domain.Projection, error)
	marshalPrepared                                            func(domain.Projection) ([]byte, error)
	apply                                                      func(domain.Projection) (domain.Projection, error)
	buildOutcome                                               func(domain.Projection) (operation.Outcome, bool)
	fromRow                                                    func(operation.OperationRow, bool) (domain.Projection, error)
	retryableErr                                               func(error) bool
}

func (s *Service) InboxReview(_ context.Context, req InboxReviewRequest) (domain.Projection, error) {
	const command = "inbox.review"
	if req.Limit < 1 || req.Limit > 20 {
		return cmdErrProj(command, "invalid_limit", "Review batch size must be between 1 and 20", "Use --limit 5")
	}
	return runVault(command, req.VaultPath, false, func(root string) (domain.Projection, error) {
		if info, statErr := os.Stat(filepath.Join(root, ".pinax", "config.yaml")); statErr != nil || !info.Mode().IsRegular() {
			return cmdErrProj(command, "vault_not_initialized", "Review requires an initialized local vault", "Run pinax vault list --agent and select the intended local vault with --vault")
		}
		notes := ordinaryNotes(must1(scanNotes(root)))
		sort.Slice(notes, func(i, j int) bool { return notes[i].Path < notes[j].Path })
		pending, seen := []domain.Note{}, map[string]bool{}
		for _, note := range notes {
			if ref := stableNoteRef(note); isDailyIntakeNote(note) && !seen[ref] {
				seen[ref], pending = true, append(pending, note)
			}
		}
		start := 0
		if req.After != "" {
			cursor, resolveErr := resolveNoteRef(pending, req.After)
			if resolveErr != nil {
				return cmdErrProj(command, "review_cursor_stale", "The review cursor is missing or ambiguous in the pending list", "Run pinax inbox review again without --after; no notes were changed")
			}
			for i, note := range pending {
				if note.Path == cursor.Path {
					start = i + 1
					break
				}
			}
		}
		end := min(start+req.Limit, len(pending))
		result := InboxReviewResult{Items: []InboxReviewItem{}, Total: len(pending), Remaining: len(pending) - end}
		proj, _ := okProj(command, "Pending notes ready for review; nothing changed.", nil,
			"writes", "false", "total", intFact(result.Total), "returned", intFact(end-start), "remaining", intFact(result.Remaining), "suggestion_basis", "shared_tags_only")
		refs := make([]string, 0, end-start)
		for i, note := range pending[start:end] {
			source := map[bool]string{true: "inbox", false: "index"}[note.Status == "inbox"]
			ref, related, snippet := stableNoteRef(note), searchShowNeighbors(notes, note), searchShowSnippet(note)
			reason := map[bool]string{true: "Related notes share tags; review them before choosing a destination.", false: "No tag-based destination evidence; read before choosing a folder."}[len(related) > 0]
			actions := acts("inspect", fmt.Sprintf("pinax search show %s --vault %s", shellQuote(ref), shellQuote(root)), "open", fmt.Sprintf("pinax note open %s --vault %s", shellQuote(ref), shellQuote(root)))
			result.Items, refs = append(result.Items, InboxReviewItem{NoteID: note.ID, Path: note.Path, Title: note.Title, Source: source, Status: note.Status, Snippet: snippet, Reason: reason, Related: related, Actions: actions}), append(refs, note.ID)
			p := fmt.Sprintf("item.%d.", i+1)
			setNonEmptyFacts(proj.Facts, p+"ref", ref, p+"title", note.Title, p+"source", source, p+"snippet", snippet, p+"reason", reason)
			proj.Actions = append(proj.Actions, act(fmt.Sprintf("inspect_%d", i+1), actions[0].Command))
		}
		if result.Remaining > 0 {
			result.NextAfter = stableNoteRef(pending[end-1])
			proj.Actions = append(proj.Actions, act("next", fmt.Sprintf("pinax inbox review --after %s --limit %d --vault %s", shellQuote(result.NextAfter), req.Limit, shellQuote(root))))
		}
		if selected, err := selectedOrganizeNotes(root, refs); err == nil {
			var cmdBuf strings.Builder
			cmdBuf.WriteString("pinax organize plan --vault " + shellQuote(root))
			for _, n := range selected {
				cmdBuf.WriteString(" --note " + shellQuote(n.ID))
			}
			proj.Actions = append(proj.Actions, act("organize_preview", cmdBuf.String()))
		}
		proj.Data = result
		return proj, nil
	})
}
func isDailyIntakeNote(note domain.Note) bool {
	if note.Status == "archived" || note.Status == "discarded" || note.Status == "system" {
		return false
	}
	return note.Status == "inbox" || (strings.HasPrefix(note.Path, "notes/index/") && note.Project == "")
}
func isValidTransition(from, to string) bool {
	from, to = strings.ToLower(strings.TrimSpace(from)), strings.ToLower(strings.TrimSpace(to))
	if from == to {
		return true
	}
	switch from {
	case "inbox":
		return to == "draft" || to == "active" || to == "archived" || to == "discarded"
	case "draft":
		return to == "active" || to == "archived" || to == "discarded"
	case "active":
		return to == "archived" || to == "discarded"
	}
	return false
}
func inferLifecycleStatus(status, path, kind string) string {
	switch s := strings.ToLower(strings.TrimSpace(status)); s {
	case "inbox", "draft", "active", "archived", "discarded", "system":
		return s
	}
	if rel := strings.ToLower(path); strings.HasPrefix(rel, "inbox/") || kind == "inbox" {
		return "inbox"
	} else if strings.HasPrefix(rel, "drafts/") || kind == "draft" {
		return "draft"
	}
	return "active"
}
func (s *Service) transitionNoteLifecycle(ctx context.Context, vaultPath, noteRef, toStatus, group, folder, kind string, yes, dryRun bool, command, successSummary string) (domain.Projection, error) {
	return runProj(command, func() (domain.Projection, error) {
		root, note, path, content, meta, err := s.loadMutableNoteForWrite(ctx, vaultPath, noteRef)
		checkErr(err)
		toStatus = strings.ToLower(strings.TrimSpace(toStatus))
		fromStatus := inferLifecycleStatus(note.Status, note.Path, note.Kind)
		if !isValidTransition(fromStatus, toStatus) {
			return cmdErrProj(command, "invalid_lifecycle_transition", fmt.Sprintf("Invalid status transition: %s -> %s", fromStatus, toStatus), "Confirm this lifecycle stage allows the operation")
		}
		if !dryRun && !yes {
			return cmdErrProj(command, "approval_required", "Operation requires confirmation", fmt.Sprintf("Add --yes or yes=true to confirm this %s operation", command))
		}
		targetRel := note.Path
		switch {
		case toStatus == "discarded":
			targetRel = must1(uniqueTrashRel(root, note.Path, time.Now().UTC()))
		case group != "" || folder != "":
			folder = must1(validateOptionalNoteFolder(folder))
			prefix := "notes"
			if group != "" {
				checkErr(validateProjectSlug(group))
				prefix = filepath.ToSlash(filepath.Join("notes", group))
				if project, err := findProject(root, group); err == nil && strings.TrimSpace(project.NotesPrefix) != "" {
					prefix = project.NotesPrefix
				}
			}
			targetRel = filepath.ToSlash(filepath.Join(prefix, folder, filepath.Base(note.Path)))
		case fromStatus == "inbox" && toStatus == "draft" && strings.HasPrefix(note.Path, "inbox/"):
			targetRel = filepath.ToSlash(filepath.Join("drafts", filepath.Base(note.Path)))
		}
		targetPath := must1(safeJoin(root, targetRel))
		if targetRel != note.Path {
			if _, err := os.Stat(targetPath); err == nil {
				return cmdErrProj(command, "note_path_conflict", "Target note path already exists", "Choose another folder or handle the existing file first")
			} else if !errors.Is(err, os.ErrNotExist) {
				return errProj(command, err)
			}
		}
		if dryRun {
			return okProj(command, "Dry-run status transition preview generated.", nil, "writes", "false", "old_status", fromStatus, "new_status", toStatus, "path", note.Path, "planned_path", targetRel, "approval_required", boolFact(!yes), "index_update_expectation", "true")
		}
		if toStatus == "discarded" {
			proj, _ := okProj(command, successSummary, map[string]any{"path": note.Path, "trash_path": targetRel}, "writes", "true", "deleted", "false", "note_id", note.ID, "title", note.Title, "path", note.Path, "old_status", fromStatus, "new_status", toStatus, "status", toStatus)
			return moveNoteToTrash(ctx, root, note, path, targetRel, proj)
		}
		meta["status"], meta["updated_at"] = toStatus, time.Now().UTC().Format(time.RFC3339)
		for k, v := range map[string]string{"kind": kind, "project": group, "folder": folder} {
			if v != "" {
				meta[k] = v
			}
		}
		updated, _ := patchFrontmatterFields(content, meta)
		checkErr(commitNoteContent(path, targetPath, updated))
		recordKind := domain.RecordEventNoteMetadataUpdated
		if toStatus == "archived" {
			recordKind = domain.RecordEventNoteArchived
		} else if targetRel != note.Path {
			recordKind = domain.RecordEventNoteMoved
		}
		event := must1(recordLifecycleChange(ctx, root, command, recordKind, parseNote(targetRel, updated), note.Path, "", func() error { return commitNoteContent(targetPath, path, content) }))
		appendEventWarned(root, command, "success", map[string]string{"from": note.Path, "to": targetRel, "status": toStatus})
		proj := noteMutationProjection(command, successSummary, targetRel, meta)
		applyRecordEventFacts(&proj, event)
		setNonEmptyFacts(proj.Facts, "writes", "true", "status", toStatus, "old_status", fromStatus, "new_status", toStatus, "path", targetRel)
		proj.Evidence = []string{targetRel, ".pinax/index.sqlite"}
		return finalizeNoteMutationIndex(root, proj), nil
	})
}
func (s *Service) showLifecycleNote(ctx context.Context, req ShowNoteRequest, command string, actions []domain.Action) (domain.Projection, error) {
	proj, err := s.ShowNoteProjection(ctx, req)
	if err != nil {
		return proj, err
	}
	proj.Command = command
	var status, path, kind string
	if dm, ok := proj.Data.(map[string]any); ok {
		switch n := dm["note"].(type) {
		case domain.Note:
			status, path, kind = n.Status, n.Path, n.Kind
		case domain.NoteDisplay:
			status, path, kind = n.Status, n.Path, n.Kind
		}
	}
	proj.Facts["status"], proj.Facts["lifecycle_status"], proj.Actions = status, inferLifecycleStatus(status, path, kind), actions
	return proj, nil
}
func (s *Service) DraftCreate(ctx context.Context, req CreateNoteRequest) (domain.Projection, error) {
	if req.Folder == "" && req.Dir == "" {
		req.Folder = "drafts"
	}
	req.Status = "draft"
	proj, err := s.CreateNote(ctx, req)
	if err != nil {
		return errProj("draft.create", err)
	}
	proj.Command, proj.Summary = "draft.create", "Draft note created."
	return proj, nil
}
func (s *Service) DraftList(ctx context.Context, req VaultRequest) (domain.Projection, error) {
	proj, err := s.ListNotesQuery(ctx, NoteListRequest{VaultPath: req.VaultPath, Status: "draft", Sort: "updated"})
	if err != nil {
		return errProj("draft.list", err)
	}
	proj.Command, proj.Summary = "draft.list", "Draft notes listed."
	if proj.Facts == nil {
		proj.Facts = map[string]string{}
	}
	proj.Facts["fact.returned"], proj.Facts["fact.total"], proj.Facts["fact.filter.status"] = proj.Facts["returned"], proj.Facts["total"], "draft"
	proj.Actions = []domain.Action{act("Promote draft", "pinax draft promote <note_id>")}
	return proj, nil
}
func (s *Service) DraftShow(ctx context.Context, req ShowNoteRequest) (domain.Projection, error) {
	return s.showLifecycleNote(ctx, req, "draft.show", acts("Promote draft", "pinax draft promote <note_id>", "Discard draft", "pinax draft discard <note_id>"))
}
func (s *Service) DraftPromote(ctx context.Context, req DraftPromoteRequest) (domain.Projection, error) {
	return s.transitionNoteLifecycle(ctx, req.VaultPath, req.NoteRef, trimmedOr(req.Status, "active"), "", req.Folder, req.Kind, req.Yes, req.DryRun, "draft.promote", "Draft note promoted.")
}
func (s *Service) DraftArchive(ctx context.Context, req NoteMutationRequest) (domain.Projection, error) {
	return s.transitionNoteLifecycle(ctx, req.VaultPath, req.NoteRef, "archived", "", "", "", req.Yes, req.DryRun, "draft.archive", "Draft note archived.")
}
func (s *Service) DraftDiscard(ctx context.Context, req NoteMutationRequest) (domain.Projection, error) {
	return s.transitionNoteLifecycle(ctx, req.VaultPath, req.NoteRef, "discarded", "", "", "", req.Yes, req.DryRun, "draft.discard", "Draft note discarded.")
}
func (s *Service) InboxShow(ctx context.Context, req ShowNoteRequest) (domain.Projection, error) {
	return s.showLifecycleNote(ctx, req, "inbox.show", acts("Triage/promote", "pinax inbox promote <note_id> --to <active|draft>", "Discard inbox item", "pinax inbox discard <note_id>"))
}
func (s *Service) InboxPromote(ctx context.Context, req InboxPromoteRequest) (domain.Projection, error) {
	return s.transitionNoteLifecycle(ctx, req.VaultPath, req.NoteRef, trimmedOr(req.To, "active"), req.Group, req.Folder, req.Kind, req.Yes, req.DryRun, "inbox.promote", "Inbox note promoted.")
}
func (s *Service) InboxDiscard(ctx context.Context, req NoteMutationRequest) (domain.Projection, error) {
	return s.transitionNoteLifecycle(ctx, req.VaultPath, req.NoteRef, "discarded", "", "", "", req.Yes, req.DryRun, "inbox.discard", "Inbox note discarded.")
}
func runRemoteOp(ctx context.Context, root string, createReq operation.CreateRequest, h remoteOpHooks) (domain.Projection, error) {
	store, err := operation.Open(root)
	if err != nil {
		return operationErrorProjection(h.capabilityID, err)
	}
	defer func() { _ = store.Close() }()
	created, err := store.CreateAccepted(ctx, createReq)
	if err != nil {
		return operationErrorProjection(h.capabilityID, err)
	}
	if created.Replay && !created.RetryClaimed && created.Operation.Status != operation.StatusAccepted {
		return h.fromRow(created.Operation, true)
	}
	opID := createReq.OperationID
	plan, planErr := h.preflight()
	if planErr != nil {
		if !created.RetryClaimed {
			if _, aErr := store.StartApplying(ctx, opID); aErr != nil {
				if cur, gErr := store.Get(ctx, opID); gErr == nil {
					return h.fromRow(cur, true)
				}
				return operationErrorProjection(h.capabilityID, aErr)
			}
		}
		if row, cErr := store.CompleteFailed(ctx, opID, operation.Outcome{ErrorCode: domain.ErrorCode(planErr), ErrorMessage: h.preflightMsg, Retryable: h.retryableErr != nil && h.retryableErr(planErr), ReplaySafe: true}); cErr == nil {
			addOperationFacts(&plan, row, false)
		}
		return plan, planErr
	}
	preparedJSON, err := h.marshalPrepared(plan)
	if err != nil {
		return operationErrorProjection(h.capabilityID, err)
	}
	applying := created.Operation
	if !created.RetryClaimed {
		if applying, err = store.StartApplyingWithOutcome(ctx, opID, operation.Outcome{Result: preparedJSON}); err != nil {
			if operation.IsCode(err, operation.CodeIllegalTransition) {
				if cur, gErr := store.Get(ctx, opID); gErr == nil {
					return h.fromRow(cur, true)
				}
			}
			return operationErrorProjection(h.capabilityID, err)
		}
	}
	markReconcile := func(proj *domain.Projection, outcome operation.Outcome) {
		if row, rErr := store.RequireReconcile(ctx, opID, outcome); rErr == nil {
			addOperationFacts(proj, row, false)
		} else {
			addOperationFacts(proj, applying, false)
		}
	}
	proj, applyErr := h.apply(plan)
	if applyErr != nil {
		if h.retryableErr != nil && h.retryableErr(applyErr) {
			if row, cErr := store.CompleteFailed(ctx, opID, operation.Outcome{Result: preparedJSON, ErrorCode: domain.ErrorCode(applyErr), ErrorMessage: h.failMsg, Retryable: true, ReplaySafe: true}); cErr == nil {
				addOperationFacts(&proj, row, false)
			}
		} else {
			markReconcile(&proj, operation.Outcome{Result: preparedJSON, ErrorCode: string(operation.CodeReconcileRequired), ErrorMessage: h.applyMsg})
		}
		return proj, applyErr
	}
	outcome, ok := h.buildOutcome(proj)
	if !ok {
		markReconcile(&proj, operation.Outcome{Result: preparedJSON, ErrorCode: string(operation.CodeReconcileRequired), ErrorMessage: h.completeMsg})
		return proj, nil
	}
	completed, err := store.CompleteSucceeded(ctx, opID, outcome)
	if err != nil {
		outcome.ErrorCode, outcome.ErrorMessage = string(operation.CodeReconcileRequired), h.completeMsg
		markReconcile(&proj, outcome)
		return operationStoreFailureProjection(h.capabilityID, proj, opID)
	}
	addOperationFacts(&proj, completed, false)
	return proj, nil
}
func buildRemoteCreateReq(root, capID, revBefore string, id RemoteOperationIdentity, digestPayload map[string]any) (operation.CreateRequest, error) {
	pDig, sDig := strings.TrimSpace(id.Access.PrincipalDigest), strings.TrimSpace(id.Access.ScopeDigest)
	if id.Access.OwnerLocal {
		pDig, sDig = operation.IdentityDigest("pinax-owner", "local"), operation.IdentityDigest("pinax-vault", root)
	}
	reqDig, err := operation.CanonicalDigest(digestPayload)
	if err != nil {
		return operation.CreateRequest{}, err
	}
	cr := operation.CreateRequest{OperationID: strings.TrimSpace(id.OperationID), IdempotencyKey: strings.TrimSpace(id.IdempotencyKey), CapabilityID: capID, BindingID: strings.TrimSpace(id.BindingID), PrincipalDigest: pDig, ScopeDigest: sDig, RequestDigest: reqDig, RevisionBefore: strings.TrimSpace(revBefore)}
	return cr, operation.ValidateCreateRequest(cr)
}
func (s *Service) InboxCaptureRemote(ctx context.Context, req CreateNoteRequest, id RemoteOperationIdentity) (domain.Projection, error) {
	if req.DryRun {
		proj, err := s.InboxCapture(ctx, req)
		setNonEmptyFacts(proj.Facts, "operation_status", "planned", "remote_write", "false", "idempotent_replay", "false")
		return proj, err
	}
	if strings.TrimSpace(id.OperationID) == "" && strings.TrimSpace(id.IdempotencyKey) == "" {
		return s.InboxCapture(ctx, req)
	}
	root, err := cleanVaultPath(req.VaultPath)
	if err != nil {
		return errProj(inboxCaptureCapabilityID, err)
	}
	req.VaultPath = root
	cr, err := buildRemoteCreateReq(root, inboxCaptureCapabilityID, "", id, map[string]any{"capability_id": inboxCaptureCapabilityID, "binding_id": strings.TrimSpace(id.BindingID), "title": strings.TrimSpace(req.Title), "body": req.Body, "tags": append([]string(nil), req.Tags...), "slug": strings.TrimSpace(req.Slug)})
	if err != nil {
		return operationErrorProjection(inboxCaptureCapabilityID, err)
	}
	resOf := func(p domain.Projection) inboxOperationResult {
		return inboxOperationResult{Path: trimmedOr(p.Facts["path"], p.Facts["planned_path"]), PlannedPath: trimmedOr(p.Facts["planned_path"], p.Facts["path"]), NoteID: p.Facts["note_id"], RecordEventID: p.Facts["record_event_id"], LedgerSeq: p.Facts["ledger_seq"]}
	}
	return runRemoteOp(ctx, root, cr, remoteOpHooks{
		capabilityID: inboxCaptureCapabilityID, preflightMsg: "Inbox capture validation failed", applyMsg: "Inbox capture outcome requires evidence inspection", completeMsg: "Inbox capture completion requires reconciliation",
		preflight:       func() (domain.Projection, error) { r := req; r.DryRun = true; return s.InboxCapture(ctx, r) },
		marshalPrepared: func(p domain.Projection) ([]byte, error) { return json.Marshal(resOf(p)) },
		apply: func(p domain.Projection) (domain.Projection, error) {
			prep, r := resOf(p), req
			r.PlannedPath, r.ObjectID, r.RecordIdempotencyKey, r.RecordEvidence = prep.PlannedPath, prep.NoteID, "operation:"+strings.TrimSpace(cr.OperationID), []string{"operation_id=" + cr.OperationID}
			return s.InboxCapture(ctx, r)
		},
		buildOutcome: func(p domain.Projection) (operation.Outcome, bool) {
			res := resOf(p)
			rj, _ := json.Marshal(res)
			rcj, _ := json.Marshal(inboxOperationReceipt{NoteID: res.NoteID, Path: res.Path, RecordEventID: res.RecordEventID, Proof: "record_event"})
			return operation.Outcome{Result: rj, Receipt: rcj, ReceiptRef: "record:" + res.RecordEventID, ResourceRef: "pinax://note/" + res.NoteID, RevisionAfter: "record:" + res.RecordEventID}, true
		},
		fromRow: func(row operation.OperationRow, replay bool) (domain.Projection, error) {
			var r inboxOperationResult
			_ = json.Unmarshal(row.ResultJSON, &r)
			return operationRowProjection(inboxCaptureCapabilityID, "Inbox capture", row, replay, "path", r.Path, "planned_path", r.PlannedPath, "note_id", r.NoteID, "record_event_id", r.RecordEventID, "ledger_seq", r.LedgerSeq)
		},
	})
}
func (s *Service) RenameFolderRemote(ctx context.Context, req FolderOperationRequest, id RemoteOperationIdentity) (domain.Projection, error) {
	if req.DryRun {
		proj, err := s.RenameFolder(ctx, req)
		setNonEmptyFacts(proj.Facts, "operation_status", "planned", "remote_write", "false", "idempotent_replay", "false")
		return proj, err
	}
	if strings.TrimSpace(id.OperationID) == "" && strings.TrimSpace(id.IdempotencyKey) == "" {
		return s.RenameFolder(ctx, req)
	}
	root, err := cleanVaultPath(req.VaultPath)
	if err != nil {
		return errProj(folderRenameCapabilityID, err)
	}
	req.VaultPath = root
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return cmdErrProj(folderRenameCapabilityID, "expected_revision_required", "Remote folder rename requires expected_revision", "Run folder rename with --dry-run and reuse revision_before")
	}
	src, pErr := validateVaultFolderPath(req.Path)
	if pErr != nil {
		return errProj(folderRenameCapabilityID, pErr)
	}
	dst, pErr := validateVaultFolderPath(req.TargetPath)
	if pErr != nil {
		return errProj(folderRenameCapabilityID, pErr)
	}
	req.Path, req.TargetPath = src, dst
	cr, err := buildRemoteCreateReq(root, folderRenameCapabilityID, req.ExpectedRevision, id, map[string]any{"capability_id": folderRenameCapabilityID, "binding_id": strings.TrimSpace(id.BindingID), "source_path": src, "target_path": dst, "expected_revision": strings.TrimSpace(req.ExpectedRevision)})
	if err != nil {
		return operationErrorProjection(folderRenameCapabilityID, err)
	}
	fromRow := func(row operation.OperationRow, replay bool) (domain.Projection, error) {
		var r folderOperationResult
		_ = json.Unmarshal(row.ResultJSON, &r)
		return operationRowProjection(folderRenameCapabilityID, "Folder rename", row, replay, "folder_path", r.SourcePath, "target_path", r.TargetPath, "snapshot_id", r.SnapshotID, "revision_before", r.RevisionBefore, "revision_after", r.RevisionAfter, "updated_notes", r.UpdatedNotes)
	}
	if existingStore, eErr := operation.OpenExisting(root); eErr == nil {
		ex, found, fErr := existingStore.FindReplay(ctx, cr)
		_ = existingStore.Close()
		if fErr != nil {
			return operationErrorProjection(folderRenameCapabilityID, fErr)
		}
		if found && !operation.RetryableReplay(ex.Operation) && ex.Operation.Status != operation.StatusAccepted {
			return fromRow(ex.Operation, true)
		}
	} else if !operation.IsCode(eErr, operation.CodeNotFound) {
		return operationErrorProjection(folderRenameCapabilityID, eErr)
	}
	snapID := latestVersionSnapshotID(root)
	if snapID == "" {
		return folderSnapshotRequiredProjection(folderRenameCapabilityID, root)
	}
	if fresh, _, err := pinaxversion.InspectSnapshotFreshness(ctx, root, snapID); err != nil {
		return errProj(folderRenameCapabilityID, err)
	} else if !fresh {
		return cmdErrProj(folderRenameCapabilityID, "snapshot_required", "Remote folder rename requires a fresh version snapshot matching current vault content", fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote("fresh snapshot before remote folder rename")))
	}
	return runRemoteOp(ctx, root, cr, remoteOpHooks{
		capabilityID: folderRenameCapabilityID, failMsg: "Folder rename revision changed before apply", preflightMsg: "Folder rename preflight failed", applyMsg: "Folder rename outcome requires evidence inspection", completeMsg: "Folder rename completion requires reconciliation",
		preflight: func() (domain.Projection, error) {
			r := req
			r.DryRun, r.Yes = true, false
			return s.RenameFolder(ctx, r)
		},
		marshalPrepared: func(p domain.Projection) ([]byte, error) { return json.Marshal(folderResultFromProjection(p)) },
		apply:           func(domain.Projection) (domain.Projection, error) { return s.RenameFolder(ctx, req) },
		retryableErr:    func(e error) bool { return domain.ErrorCode(e) == "revision_conflict" },
		buildOutcome: func(p domain.Projection) (operation.Outcome, bool) {
			res := folderResultFromProjection(p)
			if res.RevisionAfter == "" {
				return operation.Outcome{}, false
			}
			rj, _ := json.Marshal(res)
			rcj, _ := json.Marshal(folderOperationReceipt{SourcePath: res.SourcePath, TargetPath: res.TargetPath, SnapshotID: res.SnapshotID, RevisionBefore: res.RevisionBefore, RevisionAfter: res.RevisionAfter, Proof: "filesystem_and_registry"})
			return operation.Outcome{Result: rj, Receipt: rcj, ReceiptRef: "folder-revision:" + strings.TrimPrefix(strings.TrimSpace(res.RevisionAfter), "sha256:"), ResourceRef: "pinax://folder/" + res.TargetPath, RevisionAfter: res.RevisionAfter}, true
		},
		fromRow: fromRow,
	})
}
func folderRenameRevision(root, sourcePath, targetPath string) (string, string, error) {
	vh, err := versionVaultHash(root)
	if err != nil {
		return "", "", err
	}
	reg, err := loadFolderRegistry(root)
	if err != nil {
		return "", "", err
	}
	snapID := latestVersionSnapshotID(root)
	dig, err := operation.CanonicalDigest(map[string]any{"capability_id": folderRenameCapabilityID, "source_path": sourcePath, "target_path": targetPath, "snapshot_id": snapID, "vault_hash": vh, "folder_registry": reg})
	return dig, snapID, err
}
func folderResultFromProjection(p domain.Projection) folderOperationResult {
	return folderOperationResult{SourcePath: p.Facts["folder_path"], TargetPath: p.Facts["target_path"], SnapshotID: p.Facts["snapshot_id"], RevisionBefore: p.Facts["revision_before"], RevisionAfter: p.Facts["revision_after"], UpdatedNotes: p.Facts["updated_notes"]}
}
func operationStoreFailureProjection(command string, existing domain.Projection, opID string) (domain.Projection, error) {
	e := cmdErr("operation_store_unavailable", "Operation completion could not be persisted", "Run pinax operation reconcile "+opID+" --json; do not repeat the mutation")
	existing.Command, existing.Status, existing.Error = command, "failed", e
	setNonEmptyFacts(existing.Facts, "operation_id", opID, "reconcile_required", "true")
	return existing, e
}
func operationRowProjection(capID, label string, row operation.OperationRow, replay bool, factPairs ...string) (domain.Projection, error) {
	proj, _ := okProj(capID, label+" operation is "+string(row.Status)+".", map[string]any{"operation": operation.ViewFromRow(row)}, factPairs...)
	addOperationFacts(&proj, row, replay)
	if row.Status == operation.StatusFailed {
		e := cmdErr(trimmedOr(row.ErrorCode, "operation_failed"), label+" operation failed", "Inspect the operation before creating a new operation identity")
		proj.Status, proj.Error = "failed", e
		return proj, e
	}
	return proj, nil
}
func addOperationFacts(proj *domain.Projection, row operation.OperationRow, replay bool) {
	if proj == nil {
		return
	}
	setNonEmptyFacts(proj.Facts, "operation_id", row.OperationID, "operation_status", string(row.Status), "idempotent_replay", boolFact(replay), "reconcile_required", boolFact(row.Status == operation.StatusApplying || row.Status == operation.StatusReconcileRequired), "receipt_ref", row.ReceiptRef, "resource_ref", row.ResourceRef)
	data, ok := proj.Data.(map[string]any)
	if !ok || data == nil {
		data = map[string]any{}
	}
	data["operation"] = operation.ViewFromRow(row)
	proj.Data = data
}
func (s *Service) inboxReconcileEvidence(ctx context.Context, root string, row operation.OperationRow) (operation.ReconcileEvidence, error) {
	var p inboxOperationResult
	if row.CapabilityID != inboxCaptureCapabilityID || len(row.ResultJSON) == 0 || json.Unmarshal(row.ResultJSON, &p) != nil || p.NoteID == "" || p.PlannedPath == "" {
		return operation.ReconcileEvidence{}, nil
	}
	if ev, found, err := records.NewService(root).FindEventByIdempotency(ctx, "operation:"+strings.TrimSpace(row.OperationID)); err != nil {
		return operation.ReconcileEvidence{}, err
	} else if found && ev.NoteID == p.NoteID && filepath.ToSlash(ev.Path) == filepath.ToSlash(p.PlannedPath) {
		rj, _ := json.Marshal(inboxOperationResult{Path: ev.Path, PlannedPath: ev.Path, NoteID: ev.NoteID, RecordEventID: ev.EventID, LedgerSeq: fmt.Sprint(ev.Seq)})
		rcj, _ := json.Marshal(inboxOperationReceipt{NoteID: ev.NoteID, Path: ev.Path, RecordEventID: ev.EventID, Proof: "record_event"})
		return operation.ReconcileEvidence{Applied: true, ProofRef: "record:" + ev.EventID, Result: rj, Receipt: rcj, ReceiptRef: "record:" + ev.EventID, ResourceRef: "pinax://note/" + ev.NoteID, RevisionAfter: "record:" + ev.EventID}, nil
	}
	path, err := safeJoin(root, p.PlannedPath)
	if err != nil {
		return operation.ReconcileEvidence{}, err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return operation.ReconcileEvidence{}, nil
	}
	if err != nil || parseNote(p.PlannedPath, string(content)).ID != p.NoteID {
		return operation.ReconcileEvidence{}, err
	}
	rev := hashString(string(content))
	rj, _ := json.Marshal(inboxOperationResult{Path: p.PlannedPath, PlannedPath: p.PlannedPath, NoteID: p.NoteID})
	rcj, _ := json.Marshal(inboxOperationReceipt{NoteID: p.NoteID, Path: p.PlannedPath, Proof: "frontmatter_object_id"})
	return operation.ReconcileEvidence{Applied: true, ProofRef: rev, Result: rj, Receipt: rcj, ReceiptRef: "content:" + strings.TrimPrefix(rev, "sha256:"), ResourceRef: "pinax://note/" + p.NoteID, RevisionAfter: rev}, nil
}
func (s *Service) folderReconcileEvidence(_ context.Context, root string, row operation.OperationRow) (operation.ReconcileEvidence, error) {
	var p folderOperationResult
	if row.CapabilityID != folderRenameCapabilityID || len(row.ResultJSON) == 0 || json.Unmarshal(row.ResultJSON, &p) != nil || p.SourcePath == "" || p.TargetPath == "" || p.SnapshotID == "" || p.RevisionBefore == "" {
		return operation.ReconcileEvidence{}, nil
	}
	src, sErr := safeJoin(root, p.SourcePath)
	dst, dErr := safeJoin(root, p.TargetPath)
	if err := errors.Join(sErr, dErr); err != nil {
		return operation.ReconcileEvidence{}, err
	}
	_, sStatErr := os.Stat(src)
	if tInfo, tErr := os.Stat(dst); !errors.Is(sStatErr, os.ErrNotExist) || tErr != nil || !tInfo.IsDir() {
		return operation.ReconcileEvidence{}, nil
	}
	reg, err := loadFolderRegistry(root)
	if err != nil {
		return operation.ReconcileEvidence{}, err
	}
	tReg, sReg := false, false
	for _, r := range reg.Folders {
		tReg = tReg || r.Path == p.TargetPath || strings.HasPrefix(r.Path, p.TargetPath+"/")
		sReg = sReg || r.Path == p.SourcePath || strings.HasPrefix(r.Path, p.SourcePath+"/")
	}
	if !tReg || sReg {
		return operation.ReconcileEvidence{}, nil
	}
	revAfter, _, err := folderRenameRevision(root, p.SourcePath, p.TargetPath)
	if err != nil {
		return operation.ReconcileEvidence{}, err
	}
	p.RevisionAfter = revAfter
	rj, _ := json.Marshal(p)
	rcj, _ := json.Marshal(folderOperationReceipt{SourcePath: p.SourcePath, TargetPath: p.TargetPath, SnapshotID: p.SnapshotID, RevisionBefore: p.RevisionBefore, RevisionAfter: revAfter, Proof: "filesystem_and_registry"})
	return operation.ReconcileEvidence{Applied: true, ProofRef: revAfter, Result: rj, Receipt: rcj, ReceiptRef: "folder-revision:" + strings.TrimPrefix(strings.TrimSpace(revAfter), "sha256:"), ResourceRef: "pinax://folder/" + p.TargetPath, RevisionAfter: revAfter}, nil
}
