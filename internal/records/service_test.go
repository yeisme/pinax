package records

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
)

func TestLedgerLifecycleErrorsAndConcurrency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("lifecycle_and_migration", func(t *testing.T) {
		t.Parallel()
		root, oid := t.TempDir(), "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101"
		svc := NewService(root)
		create := domain.RecordEvent{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "c1", ObjectID: oid, CurrentPath: "notes/a.md", Title: "A", LegacyAliases: []string{"note_legacy"}, ContentRevision: domain.ContentRevision{Hash: "h1", Size: 12}}
		if e1, err := svc.AppendEvent(ctx, create); err != nil || e1.Seq != 1 {
			t.Fatalf("create: %v %v", e1, err)
		}
		if e2, err := svc.AppendEvent(ctx, create); err != nil || e2.Seq != 1 {
			t.Fatalf("idemp: %v %v", e2, err)
		}
		for _, ev := range []domain.RecordEvent{
			{Kind: domain.RecordEventNoteMetadataUpdated, IdempotencyKey: "m1", ObjectID: oid, CurrentPath: "notes/a.md", ContentRevision: domain.ContentRevision{Hash: "h2", Size: 16}},
			{Kind: domain.RecordEventNoteRenamed, IdempotencyKey: "r1", ObjectID: oid, OldPath: "notes/a.md", CurrentPath: "notes/b.md", Title: "B"},
			{Kind: domain.RecordEventNoteTrashed, IdempotencyKey: "t1", ObjectID: oid, CurrentPath: "notes/b.md", TrashPath: ".pinax/trash/notes/b.md"},
		} {
			if _, err := svc.AppendEvent(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		if st, err := svc.Replay(ctx); err != nil || st.Records[oid].Lifecycle != domain.NoteLifecycleTrashed || st.Records[oid].RecordVersion != 4 || st.Tombstones[oid].TrashPath == "" {
			t.Fatalf("state=%#v err=%v", st, err)
		}
		if raw, err := os.ReadFile(filepath.Join(root, ".pinax", "records", "events.jsonl")); err != nil || bytes.Count(raw, []byte("\n")) != 4 {
			t.Fatalf("lines=%d err=%v", bytes.Count(raw, []byte("\n")), err)
		}
		svc2 := NewService(t.TempDir())
		_, _ = svc2.AppendEvent(ctx, domain.RecordEvent{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "lc", ObjectID: "note_legacy", CurrentPath: "notes/a.md"})
		_, _ = svc2.AppendEvent(ctx, domain.RecordEvent{Kind: domain.RecordEventNoteIdentityMigrated, IdempotencyKey: "lm", ObjectID: oid, CurrentPath: "notes/a.md", LegacyAliases: []string{"note_legacy"}})
		if st2, err := svc2.ReplayReadOnly(ctx); err != nil || st2.Records["note_legacy"].ObjectID != "" || len(st2.Records[oid].LegacyAliases) != 1 {
			t.Fatalf("migrated=%#v err=%v", st2, err)
		}
		roRoot := t.TempDir()
		if st3, err := NewService(roRoot).ReplayReadOnly(ctx); err != nil || len(st3.Records) != 0 {
			t.Fatalf("readonly=%#v err=%v", st3, err)
		}
		if _, err := os.Stat(filepath.Join(roRoot, ".pinax")); !os.IsNotExist(err) {
			t.Fatal("readonly initialized .pinax")
		}
	})
	for _, tc := range []struct {
		name  string
		setup []domain.RecordEvent
		bad   domain.RecordEvent
		code  string
	}{
		{"illegal_transition", []domain.RecordEvent{{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "1", NoteID: "n1", Path: "notes/a.md"}, {Kind: domain.RecordEventNoteDeleted, IdempotencyKey: "2", NoteID: "n1", Path: "notes/a.md"}}, domain.RecordEvent{Kind: domain.RecordEventNoteArchived, IdempotencyKey: "3", NoteID: "n1", Path: "notes/a.md"}, "record_lifecycle_invalid"},
		{"duplicate_create", []domain.RecordEvent{{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "1", ObjectID: "o1", CurrentPath: "notes/a.md"}}, domain.RecordEvent{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "2", ObjectID: "o1", CurrentPath: "notes/b.md"}, "record_object_id_duplicate"},
		{"path_collision", []domain.RecordEvent{{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "1", ObjectID: "o1", CurrentPath: "notes/s.md"}}, domain.RecordEvent{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "2", ObjectID: "o2", CurrentPath: "notes/s.md"}, "record_path_collision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := NewService(t.TempDir())
			for _, ev := range tc.setup {
				_, _ = svc.AppendEvent(ctx, ev)
			}
			if _, err := svc.AppendEvent(ctx, tc.bad); domain.ErrorCode(err) != tc.code {
				t.Fatalf("err=%v want=%s", err, tc.code)
			}
		})
	}
	t.Run("corrupt_and_concurrent", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		svc := NewService(root)
		_ = svc.Init(ctx)
		_ = os.WriteFile(filepath.Join(root, ".pinax", "records", "events.jsonl"), []byte("{bad\n"), 0o644)
		if _, err := svc.Replay(ctx); domain.ErrorCode(err) != "record_event_log_corrupt" {
			t.Fatalf("corrupt err=%v", err)
		}
		svc2, wg := NewService(t.TempDir()), sync.WaitGroup{}
		for i := range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				id := fmt.Sprintf("note_%c", 'a'+i)
				_, _ = svc2.AppendEvent(ctx, domain.RecordEvent{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "c:" + id, NoteID: id, Path: "notes/" + id + ".md"})
			}()
		}
		wg.Wait()
		if st, err := svc2.Replay(ctx); err != nil || len(st.Records) != 16 || st.Version.LastSeq != 16 {
			t.Fatalf("concurrent=%#v err=%v", st, err)
		}
	})
}
func BenchmarkIdentityLedgerReplay10K(b *testing.B) {
	root := b.TempDir()
	p := filepath.Join(root, ".pinax", "records", "events.jsonl")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	f, _ := os.Create(p)
	w := bufio.NewWriter(f)
	for i := range 10_000 {
		oid := fmt.Sprintf("01982d84-%04x-7000-8000-%012x", i&0xffff, i)
		payload, _ := json.Marshal(domain.RecordEvent{SchemaVersion: EventSchemaVersion, EventID: fmt.Sprintf("event-%d", i), Seq: uint64(i + 1), IdempotencyKey: fmt.Sprintf("create-%d", i), Kind: domain.RecordEventNoteCreated, ObjectID: oid, ObjectKind: "note", NoteID: oid, Path: fmt.Sprintf("notes/%05d.md", i), CurrentPath: fmt.Sprintf("notes/%05d.md", i)})
		_, _ = w.Write(append(payload, '\n'))
	}
	_ = w.Flush()
	_ = f.Close()
	svc := NewService(root)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if st, err := svc.ReplayReadOnly(context.Background()); err != nil || len(st.Records) != 10_000 {
			b.Fatalf("records=%d err=%v", len(st.Records), err)
		}
	}
}
