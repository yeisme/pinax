package index

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yeisme/cli-kit/sqlitegorm"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/index/model"
	"gorm.io/gorm"
)

var indexTemplateDB = sqlitegorm.NewTemplateDB(indexUserVersion, migrate)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newTemplateRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	pinaxDir := filepath.Join(root, ".pinax")
	must(t, os.MkdirAll(pinaxDir, 0o755))
	_, err := indexTemplateDB.CloneTo(pinaxDir, "index.sqlite")
	must(t, err)
	return root
}

func openTestDB(t *testing.T, root string) *gorm.DB {
	t.Helper()
	db, err := open(root)
	must(t, err)
	return db
}

func mustRebuild(t *testing.T, root string, notes []domain.Note) Counts {
	t.Helper()
	counts, err := Rebuild(root, notes)
	must(t, err)
	return counts
}

func writeIndexFixture(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(content), 0o644))
}

type legacyNoteRecord struct {
	Path   string `gorm:"primaryKey"`
	NoteID string `gorm:"index"`
	Title  string
}

func (legacyNoteRecord) TableName() string { return "note_records" }

type legacyTagRecord struct {
	ID       uint `gorm:"primaryKey"`
	NotePath string
	Tag      string
}

func (legacyTagRecord) TableName() string { return "tag_records" }

type legacyPropertyValueRecord struct {
	ID       uint `gorm:"primaryKey"`
	NotePath string
	Name     string
	Value    string
}

func (legacyPropertyValueRecord) TableName() string { return "property_value_records" }

func TestPromptAssetModelsAutoMigrate(t *testing.T) {
	t.Parallel()
	db, _, err := indexTemplateDB.OpenClone(t.TempDir())
	must(t, err)
	m := db.Migrator()
	for _, tbl := range []any{&model.PromptAssetRecord{}, &model.PromptAssetVersionRecord{}, &model.PromptAssetSourceRefRecord{}, &model.PromptUsageFeedbackRecord{}} {
		if !m.HasTable(tbl) {
			t.Fatalf("missing migrated table for %T", tbl)
		}
	}
	for _, col := range []string{"prompt_asset_id", "schema_version", "domain", "lifecycle", "permission", "current_version_id"} {
		if !m.HasColumn(&model.PromptAssetRecord{}, col) {
			t.Fatalf("prompt asset table missing column %s", col)
		}
	}
	if !m.HasColumn(&model.PromptUsageFeedbackRecord{}, "artifact_refs_json") {
		t.Fatal("prompt usage feedback table missing artifact_refs_json column")
	}
}

func TestSchemaV2ObjectIDAndDuplicateRejection(t *testing.T) {
	t.Parallel()
	root := newTemplateRoot(t)
	objectID := "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101"
	note := domain.Note{ID: objectID, Title: "Alpha", Path: "notes/alpha.md", Tags: []string{"project/alpha"}, Body: "priority:: 2\n- [ ] Task\n[[Alpha]]"}
	mustRebuild(t, root, []domain.Note{note})
	db := openTestDB(t, root)
	for mdl, cols := range map[any][]string{
		&NoteRecord{}:          {"object_id", "path", "filename", "stem", "object_kind", "managed_status"},
		&NoteTextRecord{}:      {"object_id"},
		&TagRecord{}:           {"object_id"},
		&LinkRecord{}:          {"source_object_id", "target_object_id"},
		&SearchTokenRecord{}:   {"object_id"},
		&AttachmentRecord{}:    {"object_id"},
		&PropertyValueRecord{}: {"object_id"},
		&TaskRecord{}:          {"object_id"},
	} {
		for _, col := range cols {
			if !db.Migrator().HasColumn(mdl, col) {
				t.Fatalf("%T missing %s", mdl, col)
			}
		}
	}
	var noteRecord NoteRecord
	must(t, db.First(&noteRecord, "object_id = ?", objectID).Error)
	if noteRecord.ObjectID != objectID || noteRecord.Path != note.Path || noteRecord.NoteID != objectID || noteRecord.Filename != "alpha.md" || noteRecord.Stem != "alpha" || noteRecord.ObjectKind != string(domain.VaultObjectKindNote) || noteRecord.ManagedStatus != string(domain.ManagedStatusRegistered) {
		t.Fatalf("note record = %#v", noteRecord)
	}
	var tag TagRecord
	if err := db.First(&tag).Error; err != nil || tag.ObjectID != objectID || tag.NotePath != note.Path {
		t.Fatalf("tag = %#v err=%v", tag, err)
	}
	var prop PropertyValueRecord
	if err := db.First(&prop).Error; err != nil || prop.ObjectID != objectID || prop.NotePath != note.Path {
		t.Fatalf("property = %#v err=%v", prop, err)
	}
	if _, err := Rebuild(newTemplateRoot(t), []domain.Note{
		{ID: objectID, Title: "Alpha", Path: "notes/alpha.md"},
		{ID: objectID, Title: "Beta", Path: "notes/beta.md"},
	}); err == nil {
		t.Fatal("duplicate object id rebuild succeeded")
	}
}

func TestSchemaV2BackfillsObjectIdentityAndDetectsConsistencyDrift(t *testing.T) {
	t.Parallel()
	objectID := "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101"
	db := openTestDB(t, t.TempDir())
	must(t, db.AutoMigrate(&legacyNoteRecord{}, &legacyTagRecord{}, &legacyPropertyValueRecord{}))
	must(t, db.Create(&legacyNoteRecord{Path: "notes/a.md", NoteID: objectID, Title: "A"}).Error)
	must(t, db.Create(&legacyTagRecord{NotePath: "notes/a.md", Tag: "alpha"}).Error)
	must(t, db.Create(&legacyPropertyValueRecord{NotePath: "notes/a.md", Name: "priority", Value: "1"}).Error)
	must(t, migrate(db))

	var note NoteRecord
	var tag TagRecord
	var prop PropertyValueRecord
	must(t, db.First(&note, "path = ?", "notes/a.md").Error)
	must(t, db.First(&tag).Error)
	must(t, db.First(&prop).Error)
	if note.ObjectID != objectID || tag.ObjectID != objectID || prop.ObjectID != objectID {
		t.Fatalf("backfill note=%#v tag=%#v property=%#v", note, tag, prop)
	}

	driftRoot := newTemplateRoot(t)
	notes := []domain.Note{{ID: objectID, Title: "A", Path: "notes/a.md", Tags: []string{"alpha"}}}
	mustRebuild(t, driftRoot, notes)
	must(t, openTestDB(t, driftRoot).Model(&TagRecord{}).Where("note_path = ?", "notes/a.md").Update("object_id", "wrong").Error)
	status, err := Inspect(driftRoot, notes)
	if err != nil || status.Status != "stale" || !slices.Contains(status.Evidence, "identity_consistency=failed") {
		t.Fatalf("status = %#v err=%v", status, err)
	}
}

func TestMigrateRebuildsLegacyPrimaryKeyAndSurfacesEvidence(t *testing.T) {
	t.Parallel()
	objectID := "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101"
	root := t.TempDir()
	db := openTestDB(t, root)
	must(t, db.AutoMigrate(&legacyNoteRecord{}, &legacyTagRecord{}, &legacyPropertyValueRecord{}))
	must(t, db.Create(&legacyNoteRecord{Path: "notes/a.md", NoteID: objectID, Title: "A"}).Error)
	must(t, migrate(db))

	repair, ok := latestSchemaPrimaryKeyRepair(db)
	if !ok || len(repair.Tables) != 1 || repair.Tables[0] != "note_records" || repair.At == "" {
		t.Fatalf("repair = %#v ok=%v", repair, ok)
	}
	now := "2026-09-16T00:00:00Z"
	must(t, upsertMeta(db, "schema_version", SchemaVersion, now))
	must(t, upsertMeta(db, "property_schema_version", PropertySchemaVersion, now))
	report, err := Diagnose(root, []domain.Note{{ID: objectID, Title: "A", Path: "notes/a.md"}})
	must(t, err)
	if !slices.ContainsFunc(report.Status.Evidence, func(e string) bool { return strings.HasPrefix(e, "schema_pk_repair=note_records@") }) {
		t.Fatalf("evidence = %#v", report.Status.Evidence)
	}
	res, err := UpdateNote(root, NoteUpdate{Note: domain.Note{ID: objectID, Title: "A v2", Path: "notes/a.md", Body: "updated body"}, ModifiedUnix: 10, Size: 42})
	if err != nil || res.Skipped {
		t.Fatalf("UpdateNote on legacy index: res=%#v err=%v", res, err)
	}
	var stored NoteRecord
	if err := db.First(&stored, "path = ?", "notes/a.md").Error; err != nil || stored.ObjectID != objectID || stored.Title != "A v2" {
		t.Fatalf("stored = %#v err=%v", stored, err)
	}

	healthyRoot := newTemplateRoot(t)
	healthyNotes := []domain.Note{{ID: objectID, Title: "A", Path: "notes/a.md"}}
	mustRebuild(t, healthyRoot, healthyNotes)
	healthyReport, err := Diagnose(healthyRoot, healthyNotes)
	must(t, err)
	if slices.ContainsFunc(healthyReport.Status.Evidence, func(e string) bool { return strings.HasPrefix(e, "schema_pk_repair=") }) {
		t.Fatalf("unexpected repair evidence on healthy index: %#v", healthyReport.Status.Evidence)
	}
}
