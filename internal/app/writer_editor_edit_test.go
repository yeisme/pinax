package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

type editorSnapshotBackend struct {
	pinaxversion.LocalBackend
	after func()
}

func (b editorSnapshotBackend) Snapshot(ctx context.Context, req pinaxversion.SnapshotRequest) (pinaxversion.Snapshot, error) {
	snapshot, err := b.LocalBackend.Snapshot(ctx, req)
	if err == nil {
		b.after()
	}
	return snapshot, err
}

func requireEditorConflict(t *testing.T, err error, wantRevision string) {
	t.Helper()
	var conflict *WriterRevisionConflict
	if !errors.As(err, &conflict) || conflict.CurrentRevision != wantRevision {
		t.Fatalf("expected current revision %q on conflict, got %v", wantRevision, err)
	}
}

func TestWriterEditDesktopSnapshotDrift(t *testing.T) {
	root := t.TempDir()
	body := "\noriginal\n"
	path := "notes/edit.md"
	content := editorSourceFixture(t, root, path, "note_editor", body)
	changed := strings.Replace(content, body, "\noutside snapshot drift\n", 1)
	backend := editorSnapshotBackend{after: func() {
		if err := os.WriteFile(filepath.Join(root, path), []byte(changed), 0o600); err != nil {
			t.Error(err)
		}
	}}
	s := NewServiceWithVersionBackend(backend)
	req := WriterEditorEditRequest{Source: editorSourceRequest(root, "note_editor", content), IdempotencyKey: "edit-snapshot-drift", Body: "replacement", PreviewSecret: []byte("fixture-only")}
	proposal, err := s.WriterEditorEditPropose(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err := s.WriterEditorEditApply(t.Context(), req.Source, req.PreviewSecret, proposal, "reviewed_proposal")
		requireEditorConflict(t, err, collaborationRevision(changed))
	}
	actual, err := os.ReadFile(filepath.Join(root, path))
	if err != nil || string(actual) != changed {
		t.Fatalf("snapshot drift was overwritten, %v", err)
	}
	store, cleanup, err := operation.OpenReadSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	row, err := store.Get(t.Context(), req.IdempotencyKey)
	if err != nil || row.Status != operation.StatusFailed || row.ErrorCode != "revision_conflict" || row.RevisionAfter != "" || !strings.HasPrefix(row.ReceiptRef, "snapshot:") {
		t.Fatalf("late drift ledger status=%s code=%s: %v", row.Status, row.ErrorCode, err)
	}
}

func TestWriterEditDesktopSnapshotRequired(t *testing.T) {
	root := t.TempDir()
	content := editorSourceFixture(t, root, "edit.md", "note_editor", "before")
	s := NewServiceWithVersionBackend(pinaxversion.NewNoneBackend())
	req := WriterEditorEditRequest{Source: editorSourceRequest(root, "note_editor", content), IdempotencyKey: "snapshot-required", Body: "after", PreviewSecret: []byte("fixture-only")}
	proposal, err := s.WriterEditorEditPropose(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.WriterEditorEditApply(t.Context(), req.Source, req.PreviewSecret, proposal, "reviewed_proposal")
	requireEditorSourceError(t, err, "snapshot_required")
	live, err := os.ReadFile(filepath.Join(root, "edit.md"))
	if err != nil || string(live) != content {
		t.Fatal("a failed snapshot changed the note")
	}
}

func TestWriterEditDesktopPublishBoundary(t *testing.T) {
	for _, displaced := range []bool{false, true} {
		name := "drift before displacement"
		if displaced {
			name = "competitor recreates destination after displacement"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := "notes/edit.md"
			original := editorSourceFixture(t, root, path, "note_editor", "original")
			proposal := WriterEditorEditProposal{ObjectID: "note_editor", ExpectedRevision: collaborationRevision(original), Path: path, IdempotencyKey: "publish-boundary"}
			changed := strings.TrimSuffix(original, "original") + "external bytes"
			_, err := publishEditorReplacement(t.Context(), root, proposal, original+" editor bytes", func(atDisplacement bool) {
				if atDisplacement != displaced {
					return
				}
				if err := os.WriteFile(filepath.Join(root, path), []byte(changed), 0o600); err != nil {
					t.Fatal(err)
				}
			})
			if displaced {
				var recovery *editorPublishRecovery
				if !errors.As(err, &recovery) || recovery.conflict == nil {
					t.Fatalf("expected recoverable conflict, got %v", err)
				}
				requireEditorConflict(t, recovery.conflict, collaborationRevision(changed))
				saved, err := os.ReadFile(filepath.Join(root, editorRecoveryPath(proposal.IdempotencyKey), "previous"))
				if err != nil || string(saved) != original {
					t.Fatal("the displaced original was not preserved")
				}
			} else {
				requireEditorConflict(t, err, collaborationRevision(changed))
				if _, err := os.Stat(filepath.Join(root, editorRecoveryPath(proposal.IdempotencyKey))); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("the restored source left an unnecessary recovery directory")
				}
			}
			live, err := os.ReadFile(filepath.Join(root, path))
			if err != nil || string(live) != changed {
				t.Fatal("the competitor's latest bytes were overwritten")
			}
		})
	}
}

func TestWriterEditDesktopSerializesContenders(t *testing.T) {
	root := t.TempDir()
	original := editorSourceFixture(t, root, "edit.md", "note_editor", "before")
	entered := make(chan struct{})
	unblock := make(chan struct{})
	s := NewServiceWithVersionBackend(editorSnapshotBackend{after: func() {
		close(entered)
		<-unblock
	}})
	req := WriterEditorEditRequest{Source: editorSourceRequest(root, "note_editor", original), IdempotencyKey: "editor-first", Body: "first writer", PreviewSecret: []byte("fixture-only")}
	first, err := s.WriterEditorEditPropose(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey, req.Body = "editor-second", "second writer"
	second, err := s.WriterEditorEditPropose(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		view operation.View
		err  error
	}
	done := make(chan result, 1)
	go func() {
		view, err := s.WriterEditorEditApply(t.Context(), req.Source, req.PreviewSecret, first, "reviewed_proposal")
		done <- result{view, err}
	}()
	select {
	case <-entered:
	case result := <-done:
		t.Fatalf("first contender exited before snapshot: %v", result.err)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	_, err = s.WriterEditorEditApply(t.Context(), req.Source, req.PreviewSecret, second, "reviewed_proposal")
	_, reconcileErr := s.OperationReconcile(t.Context(), OperationRequest{VaultPath: root, OperationID: first.IdempotencyKey, Access: OperationAccess{OwnerLocal: true}})
	close(unblock)
	requireEditorSourceError(t, err, "lock_held")
	requireEditorSourceError(t, reconcileErr, "lock_held")
	firstResult := <-done
	if firstResult.err != nil || firstResult.view.Status != operation.StatusSucceeded {
		t.Fatalf("first writer failed: %v", firstResult.err)
	}
	_, err = s.WriterEditorEditApply(t.Context(), req.Source, req.PreviewSecret, second, "reviewed_proposal")
	requireEditorConflict(t, err, firstResult.view.RevisionAfter)
}

func TestWriterEditDesktopRejectsCLIRecordKeyBeforeSnapshot(t *testing.T) {
	root := t.TempDir()
	original := editorSourceFixture(t, root, "edit.md", "note_editor", "before")
	other := editorSourceFixture(t, root, "other.md", "note_other", "unrelated CLI note")
	const collision = "cli-record-id"
	if _, err := appendNoteRecordEvent(t.Context(), root, domain.RecordEventNoteMetadataUpdated, collision, parseNote("other.md", other), ""); err != nil {
		t.Fatal(err)
	}
	snapshots := 0
	s := NewServiceWithVersionBackend(editorSnapshotBackend{after: func() { snapshots++ }})
	req := WriterEditorEditRequest{Source: editorSourceRequest(root, "note_editor", original), IdempotencyKey: collision, Body: "after", PreviewSecret: []byte("fixture-only")}
	proposal, err := s.WriterEditorEditPropose(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.WriterEditorEditApply(t.Context(), req.Source, req.PreviewSecret, proposal, "reviewed_proposal")
	requireEditorSourceError(t, err, "idempotency_conflict")
	if snapshots != 0 {
		t.Fatal("record collision reached snapshot")
	}
	actual, err := os.ReadFile(filepath.Join(root, "edit.md"))
	if err != nil || string(actual) != original {
		t.Fatal("record collision changed the note")
	}
	store, cleanup, err := operation.OpenReadSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := store.Get(t.Context(), collision); !operation.IsCode(err, operation.CodeNotFound) {
		t.Fatalf("record collision created an operation: %v", err)
	}
}

func TestWriterEditDesktopRecordProofMatchesOriginalOperation(t *testing.T) {
	proof := editorEditProof{NoteID: "note_editor", Path: "notes/edit.md", RecordDigest: hashString("body")}
	const id = "desktop-op"
	digest := hashString("original request")
	event := domain.RecordEvent{EventID: "record_fixture", Seq: 1, IdempotencyKey: id, Kind: domain.RecordEventNoteMetadataUpdated,
		NoteID: proof.NoteID, ObjectID: proof.NoteID, ObjectKind: "note", Path: proof.Path, CurrentPath: proof.Path,
		ContentRevision: domain.ContentRevision{Hash: proof.RecordDigest}, Evidence: []string{editorRecordEvidence(digest)}}
	if !matchesEditorRecord(event, id, digest, proof) {
		t.Fatal("matching record rejected")
	}
	for name, corrupt := range map[string]func(*domain.RecordEvent){
		"operation identity": func(e *domain.RecordEvent) { e.IdempotencyKey = "different-op" },
		"event type":         func(e *domain.RecordEvent) { e.Kind = domain.RecordEventNoteCreated },
		"object":             func(e *domain.RecordEvent) { e.ObjectID = "note_other" },
		"path":               func(e *domain.RecordEvent) { e.CurrentPath = "wrong.md" },
		"content revision":   func(e *domain.RecordEvent) { e.ContentRevision.Hash = hashString("different revision") },
		"request digest":     func(e *domain.RecordEvent) { e.Evidence[0] = editorRecordEvidence(hashString("different request")) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := event
			bad.Evidence = slices.Clone(event.Evidence)
			corrupt(&bad)
			if matchesEditorRecord(bad, id, digest, proof) {
				t.Fatal("unrelated record was accepted as save proof")
			}
		})
	}
}
