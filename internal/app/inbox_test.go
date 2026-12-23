package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/app/searchops"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/internal/records"
)

func initDraftInboxVault(t *testing.T) (context.Context, string, *Service) {
	t.Helper()
	ctx, svc := context.Background(), NewService()
	root := newTestVault(t, svc)
	writeFile(t, filepath.Join(root, "inbox", "inbox-item-1.md"), noteMD("note_inbox_1", "Inbox Item 1", "status: inbox\nkind: inbox", "# Inbox Item 1\nbody inbox\n"))
	writeFile(t, filepath.Join(root, "drafts", "draft-item-1.md"), noteMD("note_draft_1", "Draft Item 1", "status: draft\nkind: draft", "# Draft Item 1\nbody draft\n"))
	writeFile(t, filepath.Join(root, "notes", "active-item-1.md"), noteMD("note_active_1", "Active Item 1", "status: active\nkind: reference", "# Active Item 1\nbody active\n"))
	writeFile(t, filepath.Join(root, "notes", "discarded-item-1.md"), noteMD("note_discarded_1", "Discarded Item 1", "status: discarded\nkind: reference", "# Discarded Item 1\nbody discarded\n"))
	_, _ = svc.RebuildIndex(ctx, VaultRequest{VaultPath: root})
	return ctx, root, svc
}

func testRemoteOpID(root, opID, binding string) RemoteOperationIdentity {
	return RemoteOperationIdentity{
		OperationID: opID, IdempotencyKey: "idem-" + opID, BindingID: binding,
		Access: OperationAccess{PrincipalDigest: operation.IdentityDigest("principal", "test"), ScopeDigest: operation.IdentityDigest("pinax-vault", filepath.Clean(root))},
	}
}

func TestDraftInboxLifecycleDiscardTrashAndRemote(t *testing.T) {
	t.Parallel()

	t.Run("lifecycle_and_filters", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		ctx, root, svc := initDraftInboxVault(t)
		tc.check("status", "draft")(svc.DraftCreate(ctx, CreateNoteRequest{VaultPath: root, Title: "New Draft Idea", Body: "Body"}))
		tc.check("fact.filter.status", "draft")(svc.DraftList(ctx, VaultRequest{VaultPath: root}))
		tc.check("note_id", "note_draft_1")(svc.DraftShow(ctx, ShowNoteRequest{VaultPath: root, NoteRef: "note_draft_1"}))
		tc.check("writes", "false")(svc.DraftPromote(ctx, DraftPromoteRequest{VaultPath: root, NoteRef: "note_draft_1", Status: "active", Folder: "research", DryRun: true}))
		tc.fail("invalid_lifecycle_transition")(svc.DraftPromote(ctx, DraftPromoteRequest{VaultPath: root, NoteRef: "note_draft_1", Status: "inbox", Yes: true}))
		tc.check("status", "active")(svc.DraftPromote(ctx, DraftPromoteRequest{VaultPath: root, NoteRef: "note_draft_1", Status: "active", Folder: "research", Kind: "reference", Yes: true}))
		tc.check("status", "archived")(svc.DraftArchive(ctx, NoteMutationRequest{VaultPath: root, NoteRef: "note_draft_1", Yes: true}))
		tc.check("note_id", "note_inbox_1")(svc.InboxShow(ctx, ShowNoteRequest{VaultPath: root, NoteRef: "note_inbox_1"}))
		tc.check("path", "~notes/work/ideas/inbox-item-1.md")(svc.InboxPromote(ctx, InboxPromoteRequest{VaultPath: root, NoteRef: "note_inbox_1", To: "active", Group: "work", Folder: "ideas", Kind: "reference", Yes: true}))
		for _, n := range tc.proj(svc.ListNotesQuery(ctx, NoteListRequest{VaultPath: root})).Data.(map[string]any)["notes"].([]domain.Note) {
			tc.want(n.Status != "discarded", "discarded leaked")
		}
		tc.want(len(searchops.FilterNotes([]domain.Note{{Status: "active"}, {Status: "discarded"}}, searchops.Request{})) == 1 &&
			len(searchops.FilterNotes([]domain.Note{{Status: "active"}, {Status: "discarded"}}, searchops.Request{Status: "discarded"})) == 1, "searchops filter")
	})

	for _, cmd := range []string{"draft.discard", "inbox.discard", "inbox.triage", "draft.promote", "inbox.promote"} {
		t.Run("discard_"+cmd, func(t *testing.T) {
			t.Parallel()
			tc := newTC(t)
			ctx, root, svc := initDraftInboxVault(t)
			id, rel := "note_inbox_1", "inbox/inbox-item-1.md"
			if strings.HasPrefix(cmd, "draft.") {
				id, rel = "note_draft_1", "drafts/draft-item-1.md"
			}
			orig := readFile(t, filepath.Join(root, rel))
			apply := func(yes, dry bool) (domain.Projection, error) {
				r := NoteMutationRequest{VaultPath: root, NoteRef: id, Yes: yes, DryRun: dry}
				switch cmd {
				case "draft.discard":
					return svc.DraftDiscard(ctx, r)
				case "inbox.discard":
					return svc.InboxDiscard(ctx, r)
				case "inbox.triage":
					return svc.InboxTriage(ctx, InboxTriageRequest{VaultPath: root, NoteRef: id, Status: "discarded", Yes: yes, DryRun: dry})
				case "draft.promote":
					return svc.DraftPromote(ctx, DraftPromoteRequest{VaultPath: root, NoteRef: id, Status: "discarded", Yes: yes, DryRun: dry})
				default:
					return svc.InboxPromote(ctx, InboxPromoteRequest{VaultPath: root, NoteRef: id, To: "discarded", Yes: yes, DryRun: dry})
				}
			}
			tc.fail("approval_required")(apply(false, false))
			p := tc.check("writes", "false")(apply(false, true))
			tc.want(strings.HasPrefix(p.Facts["planned_path"], ".pinax/trash/"), "planned=%s", p.Facts["planned_path"])
			for range 2 {
				tc.check("record_event", string(domain.RecordEventNoteTrashed))(apply(true, false))
				tc.proj(svc.TrashRestore(ctx, TrashRequest{VaultPath: root, ObjectRef: id}))
				tc.want(readFile(t, filepath.Join(root, rel)) == orig, "restore altered bytes")
				state, err := records.NewService(root).ReplayReadOnly(ctx)
				tc.want(err == nil && state.Records[id].Lifecycle == domain.NoteLifecycleActive, "state=%#v %v", state, err)
			}
		})
	}

	t.Run("project_trash_and_remote_ops", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		ctx, root, svc := initDraftInboxVault(t)
		tc.proj(svc.CreateProject(ctx, ProjectRequest{VaultPath: root, Slug: "history", Name: "History", NotesPrefix: "notes/history"}))
		writeFile(t, filepath.Join(root, "notes", "history", "index.md"), noteMD("note_history", "History", "", "# History\n"))
		tc.proj(svc.ProjectDelete(ctx, ProjectDeleteRequest{VaultPath: root, Project: "history", Yes: true}))
		tc.fail("trash_object_required")(svc.TrashRestore(ctx, TrashRequest{VaultPath: root, ObjectRef: "../history"}))
		tc.proj(svc.TrashRestore(ctx, TrashRequest{VaultPath: root, ObjectRef: "project/history"}))
		tc.check("trash_path", "~-2")(svc.ProjectDelete(ctx, ProjectDeleteRequest{VaultPath: root, Project: "history", Yes: true}))
		tc.check("local_write", "false")(svc.TrashPurge(ctx, TrashRequest{VaultPath: root, ObjectRef: "project/history", DryRun: true}))
		tc.proj(svc.TrashPurge(ctx, TrashRequest{VaultPath: root, ObjectRef: "project/history", Hard: true, Yes: true}))

		// Remote inbox capture + folder rename + reconcile
		r1 := t.TempDir()
		id := testRemoteOpID(r1, "op-inbox-1", "rpc.inbox.capture")
		req := CreateNoteRequest{VaultPath: r1, Title: "Idem", Body: "private body", Tags: []string{"capture"}}
		tc.check("operation_status", "planned")(svc.InboxCaptureRemote(ctx, CreateNoteRequest{VaultPath: r1, Title: "Pre", DryRun: true}, id))
		tc.check("operation_status", "succeeded")(svc.InboxCaptureRemote(ctx, req, id))
		tc.check("idempotent_replay", "true")(svc.InboxCaptureRemote(ctx, req, id))
		conflict := req
		conflict.Body = "other"
		p, err := svc.InboxCaptureRemote(ctx, conflict, id)
		tc.want(err != nil && p.Error.Code == "idempotency_conflict", "conflict=%v", err)
		partial := testRemoteOpID(r1, "op-inbox-partial", "rpc.inbox.capture")
		partial.IdempotencyKey = ""
		p, err = svc.InboxCaptureRemote(ctx, req, partial)
		tc.want(err != nil && p.Error.Code == "operation_identity_required", "partial=%v", err)

		r2 := t.TempDir()
		tc.proj(svc.CreateFolder(ctx, FolderOperationRequest{VaultPath: r2, Path: "spaces/source", Purpose: "notes"}))
		writeFile(t, filepath.Join(r2, "spaces", "source", "note.md"), "# fix\n")
		tc.proj(svc.VersionSnapshot(ctx, SnapshotRequest{VaultPath: r2, Message: "snap"}))
		prev := tc.check("revision_before", "*")(svc.RenameFolder(ctx, FolderOperationRequest{VaultPath: r2, Path: "spaces/source", TargetPath: "spaces/target", DryRun: true, RequireSnapshot: true}))
		fid := testRemoteOpID(r2, "op-folder-1", "rpc.folder.rename")
		freq := FolderOperationRequest{VaultPath: r2, Path: "spaces/source", TargetPath: "spaces/target", Yes: true, RequireSnapshot: true, ExpectedRevision: prev.Facts["revision_before"]}
		tc.check("operation_status", "succeeded")(svc.RenameFolderRemote(ctx, freq, fid))
		tc.check("idempotent_replay", "true")(svc.RenameFolderRemote(ctx, freq, fid))

		r3 := t.TempDir()
		tc.proj(svc.CreateFolder(ctx, FolderOperationRequest{VaultPath: r3, Path: "spaces/s", Purpose: "notes"}))
		writeFile(t, filepath.Join(r3, "spaces", "s", "n.md"), "# n\n")
		tc.proj(svc.VersionSnapshot(ctx, SnapshotRequest{VaultPath: r3, Message: "snap"}))
		pre2 := tc.proj(svc.RenameFolder(ctx, FolderOperationRequest{VaultPath: r3, Path: "spaces/s", TargetPath: "spaces/t", DryRun: true, RequireSnapshot: true}))
		prep := folderResultFromProjection(pre2)
		prepJSON, _ := json.Marshal(prep)
		fid2 := testRemoteOpID(r3, "op-folder-rec", "rpc.folder.rename")
		dig, _ := operation.CanonicalDigest(map[string]any{"capability_id": folderRenameCapabilityID, "binding_id": fid2.BindingID, "source_path": prep.SourcePath, "target_path": prep.TargetPath, "expected_revision": prep.RevisionBefore})
		st, _ := operation.Open(r3)
		_, _ = st.CreateAccepted(ctx, operation.CreateRequest{OperationID: fid2.OperationID, IdempotencyKey: fid2.IdempotencyKey, CapabilityID: folderRenameCapabilityID, BindingID: fid2.BindingID, PrincipalDigest: fid2.Access.PrincipalDigest, ScopeDigest: fid2.Access.ScopeDigest, RequestDigest: dig, RevisionBefore: prep.RevisionBefore})
		_, _ = st.StartApplyingWithOutcome(ctx, fid2.OperationID, operation.Outcome{Result: prepJSON})
		_ = st.Close()
		tc.proj(svc.RenameFolder(ctx, FolderOperationRequest{VaultPath: r3, Path: prep.SourcePath, TargetPath: prep.TargetPath, Yes: true, RequireSnapshot: true, ExpectedRevision: prep.RevisionBefore}))
		tc.check("operation_status", "succeeded")(svc.OperationReconcile(ctx, OperationRequest{VaultPath: r3, OperationID: fid2.OperationID, Access: OperationAccess{OwnerLocal: true}}))
	})
}
