package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/internal/records"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

func editorRecordEvidence(requestDigest string) string {
	return "writer.editor.request_digest=" + requestDigest
}

func matchesEditorRecord(event domain.RecordEvent, id, requestDigest string, proof editorEditProof) bool {
	return event.EventID != "" && event.Seq != 0 && event.IdempotencyKey == id && event.Kind == domain.RecordEventNoteMetadataUpdated &&
		event.NoteID == proof.NoteID && event.ObjectID == proof.NoteID && event.ObjectKind == "note" &&
		filepath.ToSlash(event.Path) == proof.Path && filepath.ToSlash(event.CurrentPath) == proof.Path && event.ContentRevision.Hash == proof.RecordDigest &&
		slices.Contains(event.Evidence, editorRecordEvidence(requestDigest))
}

func (s *Service) editorEditReconcileEvidence(ctx context.Context, root string, row operation.OperationRow) (operation.ReconcileEvidence, error) {
	var empty operation.ReconcileEvidence
	var proof editorEditProof
	if json.Unmarshal(row.ResultJSON, &proof) != nil || !proof.DesktopEdit || proof.NoteID == "" || !readerDailyVisiblePath(proof.Path) || proof.Conflict != "" || !strings.HasPrefix(row.ReceiptRef, "snapshot:") {
		return empty, nil
	}
	if err := dailyStorageSafe(ctx, root); err != nil {
		return empty, err
	}
	if err := collaborationSafePath(root, editorRecoveryBase); err != nil {
		return empty, err
	}
	// A preserved displacement is never silently hidden by a success receipt.
	if _, err := os.Lstat(filepath.Join(root, editorRecoveryPath(row.OperationID))); !errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	backup, err := s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: proof.Path, Revision: strings.TrimPrefix(row.ReceiptRef, "snapshot:")})
	if err != nil || collaborationRevision(backup.Content) != row.RevisionBefore || parseNote(proof.Path, backup.Content).ID != proof.NoteID {
		return empty, nil
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		return empty, err
	}
	defer func() { _ = opened.Close() }()
	current, err := editorLiveRevision(opened, proof.Path, WriterEditorEditProposal{ObjectID: proof.NoteID})
	if err != nil || current != proof.ContentDigest {
		return empty, nil
	}
	event, found, err := records.NewService(root).FindEventByIdempotency(ctx, row.OperationID)
	if err != nil {
		return empty, err
	}
	if !found || !matchesEditorRecord(event, row.OperationID, row.RequestDigest, proof) {
		return empty, nil
	}
	receipt, _ := json.Marshal(map[string]string{"operation_id": row.OperationID, "snapshot": row.ReceiptRef, "record_event_id": event.EventID})
	return operation.ReconcileEvidence{
		Applied: true, ProofRef: "record:" + event.EventID, ReceiptRef: row.ReceiptRef,
		Result: row.ResultJSON, Receipt: receipt, ResourceRef: "pinax://note/" + proof.NoteID, RevisionAfter: proof.ContentDigest,
	}, nil
}
