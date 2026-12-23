package index

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/index/model"
	"github.com/yeisme/pinax/internal/sqlitedsn"
	"gorm.io/gorm"
)

func Diagnose(root string, notes []domain.Note) (DoctorReport, error) {
	indexPath := filepath.Join(root, ".pinax", "index.sqlite")
	if _, err := os.Stat(indexPath); err != nil {
		if os.IsNotExist(err) {
			status := Status{Status: "missing", Path: indexRelPath()}
			return doctorReport(status, []Issue{indexIssue("index_missing", "warning", status.Path, "本地索引缺失", []string{"index_status=missing"})}), nil
		}
		status := Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}
		return doctorReport(status, []Issue{indexIssue("index_unreadable", "error", status.Path, "本地索引不可读", status.Evidence)}), nil
	}
	// 先校验主文件头：WAL 模式下所有页（含头页）可能都滞留在未 checkpoint 的
	// -wal 里，主文件被覆盖为垃圾时 SQLite 仍能从热 WAL 读出"正常"数据。
	// 头校验保证损坏的主文件无论 sidecar 状态如何都会被识别为不可读。
	if err := verifySQLiteHeader(indexPath); err != nil {
		status := Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}
		return doctorReport(status, []Issue{indexIssue("index_unreadable", "error", status.Path, "本地索引不可读", status.Evidence)}), nil
	}
	db, err := open(root)
	if err != nil {
		status := Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}
		return doctorReport(status, []Issue{indexIssue("index_unreadable", "error", status.Path, "本地索引不可读", status.Evidence)}), nil
	}
	if schemaIssues := indexStorageSchemaIssues(db); len(schemaIssues) > 0 {
		if err := indexSchemaReadError(db); err != nil {
			status := Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}
			return doctorReport(status, []Issue{indexIssue("index_unreadable", "error", status.Path, "本地索引不可读", status.Evidence)}), nil
		}
		status := Status{Status: "stale", Path: indexRelPath(), Notes: len(notes), Evidence: issueEvidence(schemaIssues)}
		if !schemaIssuesContainEvidence(schemaIssues, "missing_table=index_meta_records") {
			status.SchemaVersion = metaValue(db, "schema_version")
		}
		return doctorReport(status, schemaIssues), nil
	}
	if err := migrate(db); err != nil {
		status := Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}
		return doctorReport(status, []Issue{indexIssue("index_unreadable", "error", status.Path, "本地索引不可读", status.Evidence)}), nil
	}
	schema := metaValue(db, "schema_version")
	if schema == "" {
		status := Status{Status: "stale", Path: indexRelPath(), Evidence: []string{"schema_version=missing"}}
		return doctorReport(status, []Issue{indexIssue("index_schema_mismatch", "warning", status.Path, "索引 schema 缺失", status.Evidence)}), nil
	}
	if schema != SchemaVersion {
		status := Status{Status: "stale", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{"schema_version=" + schema}}
		return doctorReport(status, []Issue{indexIssue("index_schema_mismatch", "warning", status.Path, "索引 schema 版本不匹配", status.Evidence)}), nil
	}
	propertySchema := metaValue(db, "property_schema_version")
	if propertySchema != PropertySchemaVersion {
		if propertySchema == "" {
			propertySchema = "missing"
		}
		status := Status{Status: "stale", Path: indexRelPath(), SchemaVersion: schema, Notes: len(notes), Evidence: []string{"property_schema_version=" + propertySchema}}
		return doctorReport(status, []Issue{indexIssue("index_schema_mismatch", "warning", status.Path, "属性索引 schema 版本不匹配", status.Evidence)}), nil
	}
	ctx := context.Background()
	var records []*model.NoteRecord
	if err := db.WithContext(ctx).Find(&records).Error; err != nil {
		status := Status{Status: "unreadable", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{err.Error()}}
		return doctorReport(status, []Issue{indexIssue("index_unreadable", "error", status.Path, "本地索引不可读", status.Evidence)}), nil
	}
	byPath := map[string]*model.NoteRecord{}
	for _, record := range records {
		byPath[record.Path] = record
	}
	notePaths := map[string]bool{}
	issues := []Issue{}
	for _, note := range notes {
		if isSystemJournalNotePath(note.Path) || isSystemIndexNotePath(note.Path) {
			continue
		}
		notePaths[note.Path] = true
		record, ok := byPath[note.Path]
		if !ok {
			issues = append(issues, indexIssue("index_stale", "warning", indexRelPath(), "索引缺少 vault note projection", []string{"missing_note=" + note.Path}))
			continue
		}
		if record.SourceHash != noteSourceHash(note) {
			issues = append(issues, indexIssue("index_stale", "warning", indexRelPath(), "索引 note projection 已过期", []string{"changed_note=" + note.Path}))
		}
	}
	for _, record := range records {
		if isSystemJournalNotePath(record.Path) || isSystemIndexNotePath(record.Path) {
			continue
		}
		if !notePaths[record.Path] {
			issues = append(issues, indexIssue("index_stale", "warning", indexRelPath(), "索引包含 vault 中不存在 of note projection", []string{"extra_note=" + record.Path}))
		}
		var textRows int64
		if countErr := db.WithContext(ctx).Model(&model.NoteTextRecord{}).Where("note_path = ?", record.Path).Count(&textRows).Error; countErr != nil {
			status := Status{Status: "unreadable", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{countErr.Error()}}
			return doctorReport(status, []Issue{indexIssue("index_unreadable", "error", status.Path, "本地索引不可读", status.Evidence)}), nil
		}
		if textRows == 0 {
			issues = append(issues, indexIssue("index_row_consistency", "warning", indexRelPath(), "索引 note/text projection 不一致", []string{"missing_note_text=" + record.Path}))
		}
	}
	issues = append(issues, objectIdentityConsistencyIssues(db, records)...)
	statusName := "fresh"
	if len(issues) > 0 {
		statusName = "partial"

		for _, issue := range issues {
			if issue.Code == "index_stale" || issue.Code == "index_schema_mismatch" || issue.Code == "index_identity_consistency" {
				statusName = "stale"
				break
			}
		}
	}
	evidence := issueEvidence(issues)
	// 主键漂移自愈是纯投影修复，不改变 status，只在 evidence 留最近一次修复痕迹。
	if repair, ok := latestSchemaPrimaryKeyRepair(db); ok {
		evidence = append(evidence, "schema_pk_repair="+strings.Join(repair.Tables, ",")+"@"+repair.At)
	}
	status := Status{Status: statusName, Path: indexRelPath(), SchemaVersion: schema, Notes: len(records), Evidence: evidence}
	return doctorReport(status, issues), nil
}

// InspectReadOnly reports the index status WITHOUT ever repairing it: the
// database is inspected through a bounded private read-only snapshot. No migration, schema repair,
// identity backfill or any other write runs. Reader surfaces use this path
// so a read request can never persist changes to the owner's index. Status
// semantics mirror Diagnose: an index whose schema needs migration or whose
// projections drifted reports stale/partial instead of being fixed.
func InspectReadOnly(root string, notes []domain.Note) (Status, error) {
	db, cleanup, status := openIndexInspection(root)
	if db == nil {
		return status, nil
	}
	defer cleanup()
	status, _ = inspectIndexSnapshot(context.Background(), db, notes)
	return status, nil
}

// openIndexInspection keeps the owner database untouched even when a WAL
// exists. Every caller closes the private snapshot and its connection pool.
func openIndexInspection(root string) (*gorm.DB, func(), Status) {
	indexPath := filepath.Join(root, ".pinax", "index.sqlite")
	if _, err := os.Stat(indexPath); err != nil {
		if os.IsNotExist(err) {
			return nil, nil, Status{Status: "missing", Path: indexRelPath()}
		}
		return nil, nil, unreadableIndexInspection(err)
	}
	if err := verifySQLiteHeader(indexPath); err != nil {
		return nil, nil, unreadableIndexInspection(err)
	}
	db, cleanup, err := sqlitedsn.OpenReadSnapshot(indexPath)
	if err != nil {
		return nil, nil, unreadableIndexInspection(err)
	}
	return db, cleanup, Status{}
}

func unreadableIndexInspection(err error) Status {
	return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}
}

func inspectIndexSnapshot(ctx context.Context, db *gorm.DB, notes []domain.Note) (Status, []*model.NoteRecord) {
	if schemaIssues := indexStorageSchemaIssues(db); len(schemaIssues) > 0 {
		// A schema the write path would migrate is reported stale here:
		// the reader never migrates, it only observes.
		status := Status{Status: "stale", Path: indexRelPath(), Notes: len(notes), Evidence: issueEvidence(schemaIssues)}
		if !schemaIssuesContainEvidence(schemaIssues, "missing_table=index_meta_records") {
			status.SchemaVersion = metaValue(db, "schema_version")
		}
		return status, nil
	}
	schema := metaValue(db, "schema_version")
	if schema == "" {
		return Status{Status: "stale", Path: indexRelPath(), Evidence: []string{"schema_version=missing"}}, nil
	}
	if schema != SchemaVersion {
		return Status{Status: "stale", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{"schema_version=" + schema}}, nil
	}
	propertySchema := metaValue(db, "property_schema_version")
	if propertySchema != PropertySchemaVersion {
		if propertySchema == "" {
			propertySchema = "missing"
		}
		return Status{Status: "stale", Path: indexRelPath(), SchemaVersion: schema, Notes: len(notes), Evidence: []string{"property_schema_version=" + propertySchema}}, nil
	}
	var records []*model.NoteRecord
	if err := db.WithContext(ctx).Find(&records).Error; err != nil {
		return Status{Status: "unreadable", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{err.Error()}}, nil
	}
	byPath := map[string]*model.NoteRecord{}
	for _, record := range records {
		byPath[record.Path] = record
	}
	notePaths := map[string]bool{}
	issues := []Issue{}
	for _, note := range notes {
		if isSystemJournalNotePath(note.Path) || isSystemIndexNotePath(note.Path) {
			continue
		}
		notePaths[note.Path] = true
		record, ok := byPath[note.Path]
		if !ok {
			issues = append(issues, indexIssue("index_stale", "warning", indexRelPath(), "索引缺少 vault note projection", []string{"missing_note=" + note.Path}))
			continue
		}
		if record.SourceHash != noteSourceHash(note) {
			issues = append(issues, indexIssue("index_stale", "warning", indexRelPath(), "索引 note projection 已过期", []string{"changed_note=" + note.Path}))
		}
	}
	for _, record := range records {
		if isSystemJournalNotePath(record.Path) || isSystemIndexNotePath(record.Path) {
			continue
		}
		if !notePaths[record.Path] {
			issues = append(issues, indexIssue("index_stale", "warning", indexRelPath(), "索引包含 vault 中不存在 of note projection", []string{"extra_note=" + record.Path}))
		}
		var textRows int64
		if countErr := db.WithContext(ctx).Model(&model.NoteTextRecord{}).Where("note_path = ?", record.Path).Count(&textRows).Error; countErr != nil {
			return Status{Status: "unreadable", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{countErr.Error()}}, nil
		}
		if textRows == 0 {
			issues = append(issues, indexIssue("index_row_consistency", "warning", indexRelPath(), "索引 note/text projection 不一致", []string{"missing_note_text=" + record.Path}))
		}
	}
	// Identity gaps are DETECTED (they surface as stale evidence) but never
	// repaired here.
	issues = append(issues, objectIdentityConsistencyIssues(db, records)...)
	statusName := "fresh"
	if len(issues) > 0 {
		statusName = "partial"
		for _, issue := range issues {
			if issue.Code == "index_stale" || issue.Code == "index_schema_mismatch" || issue.Code == "index_identity_consistency" {
				statusName = "stale"
				break
			}
		}
	}
	return Status{Status: statusName, Path: indexRelPath(), SchemaVersion: schema, Notes: len(records), Evidence: issueEvidence(issues)}, records
}

// RemoveNoteTextForTest deletes one note-text projection row so tests can
// build the real partial index shape (note record present, text projection
// missing) that reader surfaces must report as index_state=partial. The
// typed DAO is used (never raw SQL); the write pool is closed before
// returning.
func RemoveNoteTextForTest(root, notePath string) error {
	db, err := open(root)
	if err != nil {
		return err
	}
	if err := db.WithContext(context.Background()).Where("note_path = ?", notePath).Delete(&model.NoteTextRecord{}).Error; err != nil {
		if sqlDB, dbErr := db.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
		return err
	}
	if err := sqlitedsn.Checkpoint(db); err != nil {
		if sqlDB, dbErr := db.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
		return err
	}
	if sqlDB, dbErr := db.DB(); dbErr == nil {
		_ = sqlDB.Close()
	}
	for _, sidecar := range []string{"index.sqlite-wal", "index.sqlite-shm"} {
		_ = os.Remove(filepath.Join(root, ".pinax", sidecar))
	}
	return nil
}

// sqliteHeaderMagic 是 SQLite 数据库文件头的前 16 字节。
var sqliteHeaderMagic = []byte("SQLite format 3\x00")

// verifySQLiteHeader 校验索引主文件是否是 SQLite 数据库文件。
//
// 统一 WAL DSN（pinax-local-async-substrate-v1）下，未 checkpoint 的 -wal
// 可能包含全部数据页（含头页）：主文件被截断或覆盖为垃圾时，SQLite 仍会
// 经热 WAL 读出"正常"数据，损坏被掩盖。进程退出路径（sqlitedsn.CloseAll）
// 保证正常命令间不残留 sidecar，这里再对主文件做独立头校验，使损坏检测
// 不依赖 sidecar 状态（覆盖残留 sidecar 的崩溃/被杀场景）。
func verifySQLiteHeader(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	header := make([]byte, len(sqliteHeaderMagic))
	read, err := io.ReadFull(file, header)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("index file is not a SQLite database (short header: %d bytes)", read)
		}
		return err
	}
	if !bytes.Equal(header, sqliteHeaderMagic) {
		return errors.New("index file is not a SQLite database (invalid header)")
	}
	return nil
}

func objectIdentityConsistencyIssues(db *gorm.DB, notes []*model.NoteRecord) []Issue {
	byPath := map[string]string{}
	for _, note := range notes {
		byPath[note.Path] = note.ObjectID
		if note.ObjectID == "" || note.ObjectID != note.NoteID {
			return []Issue{indexIssue("index_identity_consistency", "error", indexRelPath(), "索引 object/path projection 不一致", []string{"identity_consistency=failed", "note_path=" + note.Path})}
		}
	}
	ctx := context.Background()
	var tags []model.TagRecord
	if err := db.WithContext(ctx).Find(&tags).Error; err != nil {
		return []Issue{indexIssue("index_identity_consistency", "error", indexRelPath(), "索引 identity consistency 不可读", []string{"identity_consistency=failed"})}
	}
	for _, row := range tags {
		if row.ObjectID != byPath[row.NotePath] {
			return []Issue{indexIssue("index_identity_consistency", "error", indexRelPath(), "Tag projection object identity 不一致", []string{"identity_consistency=failed", "note_path=" + row.NotePath})}
		}
	}
	var properties []model.PropertyValueRecord
	if err := db.WithContext(ctx).Find(&properties).Error; err != nil {
		return []Issue{indexIssue("index_identity_consistency", "error", indexRelPath(), "索引 identity consistency 不可读", []string{"identity_consistency=failed"})}
	}
	for _, row := range properties {
		if row.ObjectID != byPath[row.NotePath] {
			return []Issue{indexIssue("index_identity_consistency", "error", indexRelPath(), "Property projection object identity 不一致", []string{"identity_consistency=failed", "note_path=" + row.NotePath})}
		}
	}
	return nil
}

func isSystemJournalNotePath(path string) bool {
	p := filepath.ToSlash(path)
	return strings.HasPrefix(p, "daily/") || strings.HasPrefix(p, "notes/daily/") ||
		strings.HasPrefix(p, "weekly/") || strings.HasPrefix(p, "notes/weekly/") ||
		strings.HasPrefix(p, "monthly/") || strings.HasPrefix(p, "notes/monthly/")
}

func isSystemIndexNotePath(path string) bool {
	p := filepath.ToSlash(path)
	return strings.HasPrefix(p, "index/") || strings.HasPrefix(p, "notes/index/")
}

func indexIssue(code, severity, path, message string, evidence []string) Issue {
	return Issue{Code: code, Severity: severity, Path: path, Message: message, Evidence: evidence}
}

func doctorReport(status Status, issues []Issue) DoctorReport {
	return DoctorReport{Status: status, Issues: issues, Counts: issueSeverityCounts(issues)}
}

func issueSeverityCounts(issues []Issue) map[string]int {
	counts := map[string]int{"warning": 0, "error": 0}
	for _, issue := range issues {
		if issue.Severity == "" {
			continue
		}
		counts[issue.Severity]++
	}
	return counts
}

func issueEvidence(issues []Issue) []string {
	evidence := []string{}
	seen := map[string]bool{}
	for _, issue := range issues {
		for _, item := range issue.Evidence {
			if item == "" || seen[item] {
				continue
			}
			seen[item] = true
			evidence = append(evidence, item)
		}
	}
	return evidence
}

func indexStorageSchemaIssues(db *gorm.DB) []Issue {
	requirements := []struct {
		model   any
		table   string
		columns []string
	}{
		{model: &IndexMetaRecord{}, table: "index_meta_records", columns: []string{"key", "value", "updated_at"}},
		{model: &NoteRecord{}, table: "note_records", columns: []string{"path", "note_id", "filename", "stem", "object_kind", "managed_status", "source_hash"}},
		{model: &AssetRecord{}, table: "asset_records", columns: []string{"path", "asset_id", "filename", "stem", "media_type", "managed_status", "sha256"}},
		{model: &AssetLinkRecord{}, table: "asset_link_records", columns: []string{"asset_path", "source_path", "raw_reference", "link_style", "link_kind", "status", "media_type"}},
		{model: &VaultFileRecord{}, table: "vault_file_records", columns: []string{"path", "filename", "stem", "object_kind", "managed_status"}},
		{model: &FolderRecord{}, table: "folder_records", columns: []string{"path", "purpose", "managed_status", "note_count", "asset_count"}},
		{model: &PropertyDefinitionRecord{}, table: "property_definition_records", columns: []string{"name", "type", "source"}},
		{model: &PropertyValueRecord{}, table: "property_value_records", columns: []string{"note_path", "name", "type", "value", "source"}},
	}
	issues := []Issue{}
	for _, requirement := range requirements {
		if !db.Migrator().HasTable(requirement.model) {
			issues = append(issues, indexIssue("index_schema_mismatch", "warning", indexRelPath(), "索引 projection 表缺失", []string{"missing_table=" + requirement.table}))
			continue
		}
		for _, column := range requirement.columns {
			if !db.Migrator().HasColumn(requirement.model, column) {
				issues = append(issues, indexIssue("index_schema_mismatch", "warning", indexRelPath(), "索引 projection 字段缺失", []string{"missing_column=" + requirement.table + "." + column}))
			}
		}
	}
	return issues
}

func schemaIssuesContainEvidence(issues []Issue, evidence string) bool {
	for _, issue := range issues {
		for _, item := range issue.Evidence {
			if item == evidence {
				return true
			}
		}
	}
	return false
}
