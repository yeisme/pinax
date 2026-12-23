package index

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/sqlitedsn"
)

func assertDiagnosis(t *testing.T, report DoctorReport, status, code string) {
	t.Helper()
	if report.Status.Status != status || !slices.ContainsFunc(report.Issues, func(i Issue) bool { return i.Code == code }) {
		t.Fatalf("status=%q want=%q code=%q report=%#v", report.Status.Status, status, code, report)
	}
}

func indexFileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestIndexDiagnoseClassifiesStatusAndHotWAL(t *testing.T) {
	t.Parallel()
	notes := []domain.Note{{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\n"}}

	missing, err := Diagnose(t.TempDir(), notes)
	must(t, err)
	assertDiagnosis(t, missing, "missing", "index_missing")

	freshRoot := newTemplateRoot(t)
	mustRebuild(t, freshRoot, notes)
	if fresh, err := Diagnose(freshRoot, notes); err != nil || fresh.Status.Status != "fresh" || len(fresh.Issues) != 0 {
		t.Fatalf("fresh = %#v err=%v", fresh, err)
	}

	schemaRoot := newTemplateRoot(t)
	_, err = Init(schemaRoot)
	must(t, err)
	schemaReport, err := Diagnose(schemaRoot, notes)
	must(t, err)
	assertDiagnosis(t, schemaReport, "stale", "index_schema_mismatch")

	dropRoot := newTemplateRoot(t)
	mustRebuild(t, dropRoot, notes)
	must(t, openTestDB(t, dropRoot).Migrator().DropTable(&AssetLinkRecord{}))
	dropReport, err := Diagnose(dropRoot, notes)
	must(t, err)
	assertDiagnosis(t, dropReport, "stale", "index_schema_mismatch")

	staleRoot := newTemplateRoot(t)
	mustRebuild(t, staleRoot, notes)
	staleReport, err := Diagnose(staleRoot, []domain.Note{{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\nchanged\n"}})
	must(t, err)
	assertDiagnosis(t, staleReport, "stale", "index_stale")

	partialRoot := newTemplateRoot(t)
	mustRebuild(t, partialRoot, notes)
	must(t, openTestDB(t, partialRoot).Where("note_path = ?", "notes/a.md").Delete(&NoteTextRecord{}).Error)
	partialReport, err := Diagnose(partialRoot, notes)
	must(t, err)
	assertDiagnosis(t, partialReport, "partial", "index_row_consistency")

	corruptRoot := newTemplateRoot(t)
	mustRebuild(t, corruptRoot, notes)
	must(t, os.WriteFile(filepath.Join(corruptRoot, ".pinax", "index.sqlite"), []byte("not sqlite"), 0o644))
	corruptReport, err := Diagnose(corruptRoot, notes)
	must(t, err)
	assertDiagnosis(t, corruptReport, "unreadable", "index_unreadable")
}

func TestInspectReadOnlyNeverMigratesOrRepairs(t *testing.T) {
	t.Parallel()
	notes := []domain.Note{{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\n", Tags: []string{"t1"}}}
	root := newTemplateRoot(t)
	mustRebuild(t, root, notes)
	baitDB := openTestDB(t, root)
	must(t, baitDB.Exec(`UPDATE tag_records SET object_id = ''`).Error)
	must(t, baitDB.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error)
	if sqlDB, err := baitDB.DB(); err == nil {
		_ = sqlDB.Close()
	}
	for _, sc := range []string{"index.sqlite-wal", "index.sqlite-shm"} {
		_ = os.Remove(filepath.Join(root, ".pinax", sc))
	}
	indexPath := filepath.Join(root, ".pinax", "index.sqlite")
	before := indexFileDigest(t, indexPath)
	if status, err := InspectReadOnly(root, notes); err != nil || status.Status != "stale" || indexFileDigest(t, indexPath) != before {
		t.Fatalf("baited inspect = %#v err=%v", status, err)
	}
	for _, sc := range []string{"index.sqlite-wal", "index.sqlite-shm"} {
		if _, err := os.Lstat(filepath.Join(root, ".pinax", sc)); !os.IsNotExist(err) {
			t.Fatal("read-only inspection created a source sidecar")
		}
	}

	healthy := newTemplateRoot(t)
	mustRebuild(t, healthy, notes)
	hPath := filepath.Join(healthy, ".pinax", "index.sqlite")
	hBefore := indexFileDigest(t, hPath)
	if st, err := InspectReadOnly(healthy, notes); err != nil || st.Status != "fresh" || indexFileDigest(t, hPath) != hBefore {
		t.Fatalf("healthy inspect = %#v err=%v", st, err)
	}
}

func TestInspectReadOnlyReportsPartialAndReleasesHandles(t *testing.T) {
	// Sequential on purpose: measures global sqlitedsn.OpenPoolCount().
	notes := []domain.Note{{ID: "note_p", Title: "P", Path: "notes/p.md", Body: "# P\n"}}
	root := newTemplateRoot(t)
	mustRebuild(t, root, notes)
	must(t, RemoveNoteTextForTest(root, "notes/p.md"))
	if status, err := InspectReadOnly(root, notes); err != nil || status.Status != "partial" {
		t.Fatalf("partial status = %#v err=%v", status, err)
	}
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("/proc/self/fd unavailable")
	}
	target := filepath.Join(root, ".pinax", "index.sqlite")
	countFds := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		must(t, err)
		n := 0
		for _, e := range entries {
			if link, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name())); err == nil && (link == target || strings.HasPrefix(link, target+"-")) {
				n++
			}
		}
		return n
	}
	_, err := InspectReadOnly(root, notes)
	must(t, err)
	runtime.GC()
	beforeFds, beforePools := countFds(), sqlitedsn.OpenPoolCount()
	for i := 0; i < 50; i++ {
		_, err = InspectReadOnly(root, notes)
		must(t, err)
	}
	runtime.GC()
	if afterFds := countFds(); afterFds > beforeFds {
		t.Fatalf("leaked fds: %d -> %d", beforeFds, afterFds)
	}
	if afterPools := sqlitedsn.OpenPoolCount(); afterPools > beforePools {
		t.Fatalf("leaked pools: %d -> %d", beforePools, afterPools)
	}
}

func TestInspectFastMatchesInspectAcrossLifecycle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	notePath := filepath.Join(root, "notes", "a.md")
	writeIndexFixture(t, notePath, "---\nschema_version: pinax.note.v1\nnote_id: note_a\ntitle: A\n---\n\nhello\n")
	notes := []domain.Note{{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "hello"}}

	fast, err := InspectFast(root)
	full, err2 := Inspect(root, notes)
	if err != nil || err2 != nil || fast.Status != "missing" || full.Status != "missing" {
		t.Fatalf("missing mismatch: fast=%#v full=%#v", fast, full)
	}
	mustRebuild(t, root, notes)
	fast, err = InspectFast(root)
	full, err2 = Inspect(root, notes)
	if err != nil || err2 != nil || fast.Status != "fresh" || full.Status != "fresh" || fast.Notes != full.Notes {
		t.Fatalf("fresh mismatch: fast=%#v full=%#v", fast, full)
	}
	later := time.Now().Add(2 * time.Second)
	writeIndexFixture(t, notePath, "---\nschema_version: pinax.note.v1\nnote_id: note_a\ntitle: A\n---\n\nhello updated\n")
	_ = os.Chtimes(notePath, later, later)
	if fast, err = InspectFast(root); err != nil || fast.Status == "fresh" {
		t.Fatalf("InspectFast should invalidate on file edit: %#v err=%v", fast, err)
	}
	notes[0].Body = "hello updated"
	mustRebuild(t, root, notes)
	must(t, RemoveNoteTextForTest(root, "notes/a.md"))
	if fast, err = InspectFast(root); err != nil || fast.Status == "fresh" {
		t.Fatalf("InspectFast should detect missing note_text_records: %#v err=%v", fast, err)
	}
}
