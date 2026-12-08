package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/app/syncdaemon"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/internal/records"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

const writerEditorPayloadReserve = 128

type editorEditProof struct {
	DesktopEdit   bool   `json:"desktop_edit"`
	NoteID        string `json:"note_id"`
	Path          string `json:"path"`
	ContentDigest string `json:"content_digest"`
	RecordDigest  string `json:"record_digest"`
	Conflict      string `json:"current_revision,omitempty"`
}

type WriterEditorEditRequest struct {
	Source         WriterEditorSourceRequest
	IdempotencyKey string
	Body           string
	PreviewSecret  []byte
}

type WriterEditorEditProposal struct {
	SchemaVersion    string `json:"schema_version"`
	ObjectID         string `json:"object_id"`
	ExpectedRevision string `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	Path             string `json:"path"`
	Before           string `json:"before"`
	After            string `json:"after"`
	PreviewDigest    string `json:"preview_digest"`
}

// WriterRevisionConflict reports only the digest of the authorized current source.
type WriterRevisionConflict struct {
	*domain.CommandError
	CurrentRevision string
	OperationID     string // non-empty when the original operation requires reconciliation
}

func (err *WriterRevisionConflict) Unwrap() error { return err.CommandError }

func writerRevisionConflict(current string) *WriterRevisionConflict {
	return &WriterRevisionConflict{
		CommandError:    &domain.CommandError{Code: "revision_conflict", Message: "The note revision changed; reopen it and review a new proposal"},
		CurrentRevision: current,
	}
}

func editorEditDigest(root string, session ReaderSessionInfo, secret []byte, p WriterEditorEditProposal) string {
	p.PreviewDigest = ""
	wire, _ := json.Marshal([]any{"pinax.writer.editor_edit.v1", root, session.SessionID, session.BindingID, session.scopeDigest(), p})
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(wire)
	return "sha256:" + hex.EncodeToString(mac.Sum(nil))
}

func editorEditAccess(source WriterEditorSourceRequest, secret []byte) error {
	if !source.Session.HasScope(WriterScopeEditor) || !source.Session.HasScope(ReaderScopeBody) {
		return collaborationError("insufficient_scope", "Desktop editing requires writer.editor and reader.body")
	}
	if source.Session.SessionID == "" || source.Session.BindingID == "" || len(secret) == 0 {
		return collaborationError("operation_identity_required", "Desktop editing requires the supervised session identity")
	}
	return nil
}

func editorEditOperation(session ReaderSessionInfo, p WriterEditorEditProposal) operation.CreateRequest {
	access := WriterOperationAccess(session.SessionID, session.BindingID, session.Scopes).Access
	return operation.CreateRequest{
		OperationID: p.IdempotencyKey, IdempotencyKey: p.IdempotencyKey,
		CapabilityID: "writer.apply", BindingID: "rest.writer.apply",
		PrincipalDigest: access.PrincipalDigest, ScopeDigest: access.ScopeDigest,
		RequestDigest: p.PreviewDigest, RevisionBefore: p.ExpectedRevision,
	}
}

func (s *Service) WriterEditorEditPropose(ctx context.Context, req WriterEditorEditRequest) (WriterEditorEditProposal, error) {
	var empty WriterEditorEditProposal
	if err := editorEditAccess(req.Source, req.PreviewSecret); err != nil {
		return empty, err
	}
	if catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterEditorEditProposeRequestV1Alpha1, map[string]any{
		"object_id": req.Source.ObjectID, "expected_revision": req.Source.Revision, "idempotency_key": req.IdempotencyKey, "body": req.Body,
	}) != nil {
		return empty, collaborationError("writer_request_invalid", "Desktop edit requires the note identity, revision, idempotency key and body")
	}
	if err := validateCollaborationChange(CollaborationChange{Action: "replace", NoteRef: req.Source.ObjectID, Body: req.Body}); err != nil {
		return empty, err
	}
	root, err := cleanVaultPath(req.Source.VaultPath)
	if err != nil {
		return empty, err
	}
	selected, err := s.selectWriterEditorSource(ctx, req.Source, ordinaryEditorNote)
	if err != nil {
		return empty, err
	}
	if !readerDailyVisiblePath(selected.path) || len(selected.path) > 512 {
		return empty, collaborationError("unsafe_path", "Editor source is not a supported relative path")
	}
	if _, err = buildEditorReplacement(selected, req.Body, s.currentTimeUTC()); err != nil {
		return empty, err
	}
	proposal := WriterEditorEditProposal{
		SchemaVersion: catalogschema.WriterEditorEditProposalV1Alpha1,
		ObjectID:      selected.ObjectID, ExpectedRevision: selected.Revision, IdempotencyKey: req.IdempotencyKey,
		Path: selected.path, Before: selected.Body, After: req.Body,
	}
	proposal.PreviewDigest = editorEditDigest(root, req.Source.Session, req.PreviewSecret, proposal)
	if err := operation.ValidateCreateRequest(editorEditOperation(req.Source.Session, proposal)); err != nil {
		return empty, err
	}
	wire, err := json.Marshal(proposal)
	if err != nil || len(wire) > 128*1024-writerEditorPayloadReserve {
		return empty, collaborationError("body_too_large", "The edit proposal exceeds its apply request budget")
	}
	return proposal, nil
}

func buildEditorReplacement(selected writerEditorSelection, body string, now time.Time) (string, error) {
	if !selected.Editable {
		return "", collaborationError("frontmatter_unsupported", "Editor frontmatter cannot be edited losslessly")
	}
	frontmatter := strings.TrimSuffix(selected.raw, selected.Body)
	patched, err := patchSingleLineMetadata(frontmatter, map[string]string{"updated_at": now.UTC().Format(time.RFC3339)})
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(patched, "\n") {
		patched += "\n"
	}
	if len(patched)+len(body) > CollaborationMaxBodyBytes {
		return "", collaborationError("body_too_large", "The updated source exceeds the 64 KiB editor budget")
	}
	if selected.Body == body {
		return selected.raw, nil
	}
	return patched + body, nil
}

// WriterEditorEditApply uses the shared vault lock, operation ledger, snapshot
// backend and record gate. The proposal is scoped to the original session.
func (s *Service) WriterEditorEditApply(ctx context.Context, source WriterEditorSourceRequest, secret []byte, p WriterEditorEditProposal, authorization string) (operation.View, error) {
	var empty operation.View
	if err := editorEditAccess(source, secret); err != nil {
		return empty, err
	}
	if authorization != "explicit_instruction" && authorization != "reviewed_proposal" {
		return empty, collaborationError("authorization_required", "Editor apply requires an explicit caller assertion")
	}
	root, err := cleanVaultPath(source.VaultPath)
	if err != nil {
		return empty, err
	}
	if p.SchemaVersion != catalogschema.WriterEditorEditProposalV1Alpha1 || !hmac.Equal([]byte(p.PreviewDigest), []byte(editorEditDigest(root, source.Session, secret, p))) {
		return empty, collaborationError("preview_mismatch", "Editor apply requires the unchanged proposal and original session")
	}
	request := editorEditOperation(source.Session, p)
	if err := operation.ValidateCreateRequest(request); err != nil {
		return empty, err
	}
	if err := dailyStorageSafe(ctx, root); err != nil {
		return empty, err
	}
	if err := collaborationSafePath(root, editorRecoveryBase); err != nil {
		return empty, err
	}
	if err := collaborationSafePath(root, ".pinax/sync/operation.lock"); err != nil {
		return empty, err
	}
	lock, err := syncdaemon.AcquireOperationLock(root, "writer.apply")
	if err != nil {
		return empty, err
	}
	defer lock.Release()
	store, err := operation.Open(root)
	if err != nil {
		return empty, err
	}
	defer func() { _ = store.Close() }()
	if replay, found, err := store.FindReplay(ctx, request); err != nil {
		return empty, err
	} else if found {
		return replayEditorEdit(operation.ViewFromRow(replay.Operation))
	}
	if err := checkEditorRecordKey(ctx, root, p.IdempotencyKey); err != nil {
		return empty, err
	}
	source.ObjectID, source.Revision = p.ObjectID, p.ExpectedRevision
	selected, err := s.selectWriterEditorSource(ctx, source, ordinaryEditorNote)
	if err != nil {
		return empty, err
	}
	if selected.path != p.Path || selected.Body != p.Before {
		return empty, collaborationError("source_changed", "The original editor target changed")
	}
	updated, err := buildEditorReplacement(selected, p.After, s.currentTimeUTC())
	if err != nil {
		return empty, err
	}
	created, err := store.CreateAccepted(ctx, request)
	if err != nil {
		return empty, err
	}
	if created.Replay {
		return replayEditorEdit(operation.ViewFromRow(created.Operation))
	}
	if _, err := store.StartApplying(ctx, request.OperationID); err != nil {
		return empty, err
	}
	return s.saveEditorEdit(ctx, root, source, selected, updated, p, store)
}

func (s *Service) saveEditorEdit(ctx context.Context, root string, source WriterEditorSourceRequest, selected writerEditorSelection, updated string, p WriterEditorEditProposal, store *operation.Store) (operation.View, error) {
	id := p.IdempotencyKey
	outcome := operation.Outcome{ResourceRef: "pinax://note/" + p.ObjectID}
	snapshot, err := s.VersionSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: "Before desktop edit " + id})
	if err != nil {
		return failEditorEdit(store, id, outcome, collaborationError("snapshot_required", "The editor could not create a recovery snapshot"))
	}
	snapshotID := snapshot.Facts["snapshot_id"]
	if snapshotID != "" {
		outcome.ReceiptRef = "snapshot:" + snapshotID
	}
	latest, err := s.selectWriterEditorSource(ctx, source, ordinaryEditorNote)
	if err != nil {
		return failEditorEdit(store, id, outcome, err)
	}
	if latest.path != p.Path {
		return failEditorEdit(store, id, outcome, collaborationError("source_changed", "The original editor target moved"))
	}
	if snapshotID == "" {
		return failEditorEdit(store, id, outcome, collaborationError("snapshot_required", "The editor snapshot has no recovery identity"))
	}
	backup, err := s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: p.Path, Revision: snapshotID})
	if err != nil || backup.Content != selected.raw {
		return failEditorEdit(store, id, outcome, collaborationError("snapshot_required", "The editor snapshot does not contain the original revision"))
	}
	note := parseNote(p.Path, updated)
	note.Body = p.After
	expectedAfter := collaborationRevision(updated)
	proof := editorEditProof{DesktopEdit: true, NoteID: p.ObjectID, Path: p.Path, ContentDigest: expectedAfter, RecordDigest: hashString(note.Title + "\x00" + p.After)}
	outcome.Result, _ = json.Marshal(proof)
	if err := store.CheckpointApplying(ctx, id, outcome); err != nil {
		return s.collaborationFailed(store, id, outcome, err)
	}
	if err := checkEditorRecordKey(ctx, root, id); err != nil {
		return failEditorEdit(store, id, outcome, err)
	}
	committed := false
	if selected.raw != updated {
		finish, publishErr := publishEditorReplacement(ctx, root, p, updated, nil)
		if publishErr != nil {
			var recovery *editorPublishRecovery
			if errors.As(publishErr, &recovery) {
				return s.editorEditUnknown(store, id, outcome, proof, recovery.conflict)
			}
			return failEditorEdit(store, id, outcome, publishErr)
		}
		defer func() { finish(committed) }()
	}
	event, err := appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, id, note, "", func(event *domain.RecordEvent) {
		event.Evidence = append(event.Evidence, editorRecordEvidence(p.PreviewDigest))
	})
	if err != nil || !matchesEditorRecord(event, id, p.PreviewDigest, proof) {
		return s.collaborationFailed(store, id, outcome, err)
	}
	_ = refreshIndex(root)
	source.Revision = expectedAfter
	if latest, err := s.selectWriterEditorSource(ctx, source, ordinaryEditorNote); err != nil || latest.path != p.Path {
		var conflict *WriterRevisionConflict
		_ = errors.As(err, &conflict)
		return s.editorEditUnknown(store, id, outcome, proof, conflict)
	}
	outcome.RevisionAfter = expectedAfter
	outcome.Receipt, _ = json.Marshal(map[string]string{"operation_id": id, "snapshot": outcome.ReceiptRef, "record_event_id": event.EventID})
	row, err := store.CompleteSucceeded(ctx, id, outcome)
	if err != nil {
		return s.collaborationFailed(store, id, outcome, err)
	}
	committed = true
	return operation.ViewFromRow(row), nil
}

func checkEditorRecordKey(ctx context.Context, root, id string) error {
	_, found, err := records.NewService(root).FindEventByIdempotency(ctx, id)
	if err != nil {
		return collaborationError("operation_store_unavailable", "The original editor record identity could not be verified")
	}
	if found {
		return collaborationError("idempotency_conflict", "The editor operation identity is already in use in the note record ledger")
	}
	return nil
}

func (s *Service) editorEditUnknown(store *operation.Store, id string, outcome operation.Outcome, proof editorEditProof, conflict *WriterRevisionConflict) (operation.View, error) {
	if conflict != nil {
		proof.Conflict = conflict.CurrentRevision
		outcome.Result, _ = json.Marshal(proof)
	}
	view, err := s.collaborationFailed(store, id, outcome, conflict)
	if conflict != nil && err == nil {
		return operation.View{}, &WriterRevisionConflict{CommandError: conflict.CommandError, CurrentRevision: conflict.CurrentRevision, OperationID: id}
	}
	return view, err
}

func failEditorEdit(store *operation.Store, id string, outcome operation.Outcome, err error) (operation.View, error) {
	outcome.ErrorCode, outcome.ErrorMessage = CollaborationErrorCode(err), CollaborationSafeError(err)
	var conflict *WriterRevisionConflict
	if errors.As(err, &conflict) {
		outcome.Result, _ = json.Marshal(map[string]string{"current_revision": conflict.CurrentRevision})
	} else {
		outcome.Result = nil
	}
	if _, writeErr := store.CompleteFailed(context.Background(), id, outcome); writeErr != nil {
		return operation.View{}, collaborationError("outcome_unknown", "The operation status could not be recorded; inspect the original identity")
	}
	return operation.View{}, err
}

func replayEditorEdit(view operation.View) (operation.View, error) {
	if view.Status == operation.StatusReconcileRequired {
		var result editorEditProof
		if json.Unmarshal(view.Result, &result) == nil && result.Conflict != "" {
			conflict := writerRevisionConflict(result.Conflict)
			conflict.OperationID = view.OperationID
			return operation.View{}, conflict
		}
	}
	if view.Status == operation.StatusFailed && view.Error != nil {
		if view.Error.Code == "revision_conflict" {
			var result struct {
				CurrentRevision string `json:"current_revision"`
			}
			if json.Unmarshal(view.Result, &result) == nil && result.CurrentRevision != "" {
				return operation.View{}, writerRevisionConflict(result.CurrentRevision)
			}
		}
		return operation.View{}, collaborationError(view.Error.Code, view.Error.Message)
	}
	return view, nil
}
