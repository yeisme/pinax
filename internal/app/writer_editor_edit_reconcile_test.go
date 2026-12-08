package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
)

func TestWriterEditDesktopReconcileNeedsOriginalProof(t *testing.T) {
	for _, scenario := range []string{"missing record", "unrelated matching payload", "retained displacement", "matched proof"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			s := NewService()
			const path, objectID, id = "notes/edit.md", "note_editor", "desktop-recovery"
			original := editorSourceFixture(t, root, path, objectID, "before")
			snapshot, err := s.VersionSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: "Desktop reconcile fixture"})
			if err != nil {
				t.Fatal(err)
			}
			current := editorSourceFixture(t, root, path, objectID, "after")
			note := parseNote(path, current)
			proof := editorEditProof{DesktopEdit: true, NoteID: objectID, Path: path, ContentDigest: collaborationRevision(current), RecordDigest: hashString(note.Title + "\x00" + note.Body)}
			encoded, err := json.Marshal(proof)
			if err != nil {
				t.Fatal(err)
			}
			store, err := operation.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			req := editorSourceRequest(root, objectID, original)
			request := editorEditOperation(req.Session, WriterEditorEditProposal{IdempotencyKey: id, ExpectedRevision: req.Revision, PreviewDigest: collaborationRevision("preview-fixture")})
			if _, err := store.CreateAccepted(ctx, request); err != nil {
				t.Fatal(err)
			}
			if _, err := store.StartApplying(ctx, id); err != nil {
				t.Fatal(err)
			}
			if err := store.CheckpointApplying(ctx, id, operation.Outcome{Result: encoded, ReceiptRef: "snapshot:" + snapshot.Facts["snapshot_id"]}); err != nil {
				t.Fatal(err)
			}
			if scenario != "missing record" {
				if _, err := appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, id, note, "", func(event *domain.RecordEvent) {
					if scenario != "unrelated matching payload" {
						event.Evidence = append(event.Evidence, editorRecordEvidence(request.RequestDigest))
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "retained displacement" {
				recovery := filepath.Join(root, editorRecoveryPath(id))
				if err := os.MkdirAll(recovery, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(recovery, "previous"), []byte(original), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err = s.OperationReconcile(ctx, OperationRequest{VaultPath: root, OperationID: id, Access: OperationAccess{OwnerLocal: true}})
			if err != nil {
				t.Fatal(err)
			}
			row, err := store.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "matched proof" {
				if row.Status != operation.StatusSucceeded || row.RevisionAfter != proof.ContentDigest || len(row.ReceiptJSON) == 0 {
					t.Fatalf("verified row did not receive the original proof: %+v", operation.ViewFromRow(row))
				}
			} else if row.Status != operation.StatusReconcileRequired || row.RevisionAfter != "" || len(row.ReceiptJSON) > 0 {
				t.Fatalf("unverified row received a success-fact: %+v", operation.ViewFromRow(row))
			}
			live, err := os.ReadFile(filepath.Join(root, path))
			if err != nil || string(live) != current {
				t.Fatal("reconcile modified source Markdown")
			}
		})
	}
}
