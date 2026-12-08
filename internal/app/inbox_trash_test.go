package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/records"
)

func TestInboxAndDraftDiscardsShareRestorableLedger(t *testing.T) {
	for _, command := range []string{"draft.discard", "inbox.discard", "inbox.triage", "draft.promote", "inbox.promote"} {
		t.Run(command, func(t *testing.T) {
			ctx, root, svc := initTestEnv(t)
			id, rel := "note_inbox_1", "inbox/inbox-item-1.md"
			if strings.HasPrefix(command, "draft.") {
				id, rel = "note_draft_1", "drafts/draft-item-1.md"
			}
			original := readFile(t, filepath.Join(root, rel))
			apply := func(yes, dry bool) (domain.Projection, error) {
				r := NoteMutationRequest{VaultPath: root, NoteRef: id, Yes: yes, DryRun: dry}
				switch command {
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
			ledger := records.NewService(root)
			before, err := ledger.HistoryReadOnly(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := apply(false, false); !hasCommandCode(err, "approval_required") {
				t.Fatalf("missing approval: %v", err)
			}
			preview, err := apply(false, true)
			if err != nil || preview.Facts["writes"] != "false" || !strings.HasPrefix(preview.Facts["planned_path"], ".pinax/trash/") {
				t.Fatalf("dry run: %#v %v", preview, err)
			}
			after, err := ledger.HistoryReadOnly(ctx)
			if err != nil || len(after) != len(before) {
				t.Fatalf("preview/denial changed ledger: %d -> %d (%v)", len(before), len(after), err)
			}
			if _, err := os.Stat(filepath.Join(root, preview.Facts["planned_path"])); !os.IsNotExist(err) {
				t.Fatalf("unexpected preview backup: %v", err)
			}
			for range 2 {
				p, err := apply(true, false)
				if err != nil {
					t.Fatal(err)
				}
				if p.Command != command || p.Facts["record_event"] != string(domain.RecordEventNoteTrashed) || p.Facts["index_updated"] != "true" {
					t.Fatalf("discard facts: %#v", p)
				}
				stones, err := loadTrashTombstones(root)
				if err != nil {
					t.Fatal(err)
				}
				stone := stones[id]
				if stone.OldPath != rel || stone.TrashPath != p.Facts["trash_path"] || readFile(t, filepath.Join(root, stone.TrashPath)) != original {
					t.Fatalf("invalid trash entry %#v", stone)
				}
				if _, err := os.Stat(filepath.Join(root, rel)); !os.IsNotExist(err) {
					t.Fatalf("original still present: %v", err)
				}
				if _, err := svc.TrashRestore(ctx, TrashRequest{VaultPath: root, ObjectRef: id}); err != nil {
					t.Fatal(err)
				}
				if got := readFile(t, filepath.Join(root, rel)); got != original {
					t.Fatal("restore changed the original bytes")
				}
				state, err := ledger.ReplayReadOnly(ctx)
				if err != nil || state.Records[id].Lifecycle != domain.NoteLifecycleActive || state.Tombstones[id].TrashPath != "" {
					t.Fatalf("restore ledger state: %#v %v", state, err)
				}
			}
		})
	}
}

func TestTriageRecordsMoveAndAbortsOnBrokenLedger(t *testing.T) {
	ctx, root, svc := initTestEnv(t)
	r := InboxTriageRequest{VaultPath: root, NoteRef: "note_inbox_1", Group: "work", Folder: "ideas", Status: "active"}
	p, err := svc.InboxTriage(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	state, err := records.NewService(root).ReplayReadOnly(ctx)
	if err != nil || state.Records[r.NoteRef].Path != p.Facts["path"] || p.Facts["record_event"] != string(domain.RecordEventNoteMoved) {
		t.Fatalf("triage did not move record: %#v %v", p, err)
	}
	path := filepath.Join(root, p.Facts["path"])
	original := readFile(t, path)
	writeAppFixture(t, filepath.Join(root, ".pinax", "records", "events.jsonl"), "broken ledger\n")
	if _, err := svc.InboxDiscard(ctx, NoteMutationRequest{VaultPath: root, NoteRef: r.NoteRef, Yes: true}); err == nil {
		t.Fatal("discard succeeded despite corrupt ledger")
	}
	if got := readFile(t, path); got != original {
		t.Fatal("discard lost source after ledger failure")
	}
}

func TestDiscardKeepsProjectTrashRestorable(t *testing.T) {
	ctx, root, svc := initTestEnv(t)
	if _, err := svc.CreateProject(ctx, ProjectRequest{VaultPath: root, Slug: "history", Name: "History", NotesPrefix: "notes/history"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ProjectDelete(ctx, ProjectDeleteRequest{VaultPath: root, Project: "history", Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DraftDiscard(ctx, NoteMutationRequest{VaultPath: root, NoteRef: "note_draft_1", Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TrashRestore(ctx, TrashRequest{VaultPath: root, ObjectRef: "project/history"}); err != nil {
		t.Fatalf("discard orphaned project backup: %v", err)
	}
}

func TestDiscardRefusesUnreadableTrashRegistry(t *testing.T) {
	ctx, root, svc := initTestEnv(t)
	path := filepath.Join(root, "drafts", "draft-item-1.md")
	original := readFile(t, path)
	writeAppFixture(t, filepath.Join(root, tombstonesRel), "invalid json")
	if _, err := svc.DraftDiscard(ctx, NoteMutationRequest{VaultPath: root, NoteRef: "note_draft_1", Yes: true}); err == nil {
		t.Fatal("discard succeeded without a readable trash registry")
	}
	if got := readFile(t, path); got != original {
		t.Fatal("discard changed original with an unreadable trash registry")
	}
}
