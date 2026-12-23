package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/index/model"
	"gorm.io/gorm"
)

const vaultFingerprintMetaKey = "vault_md_fingerprint"
const migrationVersionMetaKey = "migration_version"

type mdFileStat struct {
	rel     string
	modNano int64
	size    int64
}

// ComputeVaultMarkdownFingerprint hashes (relPath, mtime_ns, size) across all
// non-hidden, non-escaping Markdown files in root without reading file bodies.
func ComputeVaultMarkdownFingerprint(root string) (string, int, error) {
	cleanRoot, err := filepath.Abs(root)
	if err != nil {
		return "", 0, err
	}
	cleanRoot = filepath.Clean(cleanRoot)
	evalRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		evalRoot = cleanRoot
	}
	stats := make([]mdFileStat, 0, 64)
	err = filepath.WalkDir(cleanRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != cleanRoot && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "dist" || fingerprintWalkEscapes(evalRoot, path, entry)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".md") || fingerprintWalkEscapes(evalRoot, path, entry) {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		rel, relErr := filepath.Rel(cleanRoot, path)
		if relErr != nil {
			return relErr
		}
		stats = append(stats, mdFileStat{
			rel:     filepath.ToSlash(rel),
			modNano: info.ModTime().UnixNano(),
			size:    info.Size(),
		})
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	sort.Slice(stats, func(i, j int) bool { return stats[i].rel < stats[j].rel })
	h := sha256.New()
	_, _ = h.Write([]byte(SchemaVersion))
	_, _ = h.Write([]byte{'\x00'})
	_, _ = h.Write([]byte(PropertySchemaVersion))
	_, _ = h.Write([]byte{'\n'})
	var buf [64]byte
	for _, item := range stats {
		_, _ = h.Write([]byte(item.rel))
		_, _ = h.Write([]byte{'\x00'})
		b := strconv.AppendInt(buf[:0], item.modNano, 10)
		_, _ = h.Write(b)
		_, _ = h.Write([]byte{'\x00'})
		b = strconv.AppendInt(buf[:0], item.size, 10)
		_, _ = h.Write(b)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), len(stats), nil
}

func fingerprintWalkEscapes(evalRoot, path string, entry fs.DirEntry) bool {
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return true
	}
	target = filepath.Clean(target)
	return target != evalRoot && !strings.HasPrefix(target, evalRoot+string(os.PathSeparator))
}

// InspectFast verifies whether the SQLite index is fresh using a directory/file
// mtime+size fingerprint and lightweight row-count checks, avoiding full .md
// file parsing on hot read paths. Returns Status{Status: "unknown"} when a full
// Inspect is needed.
func InspectFast(root string) (Status, error) {
	status, _, err := openAndInspectFast(root)
	return status, err
}

func openAndInspectFast(root string) (Status, *gorm.DB, error) {
	indexPath := filepath.Join(root, ".pinax", "index.sqlite")
	if _, err := os.Stat(indexPath); err != nil {
		if os.IsNotExist(err) {
			return Status{Status: "missing", Path: indexRelPath()}, nil, nil
		}
		return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, nil, nil
	}
	if err := verifySQLiteHeader(indexPath); err != nil {
		return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, nil, nil
	}
	db, err := open(root)
	if err != nil {
		return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, nil, nil
	}
	return inspectFastWithDB(db, root), db, nil
}

func inspectFastWithDB(db *gorm.DB, root string) Status {
	ctx := context.Background()
	var metaRows []model.IndexMetaRecord
	if err := db.WithContext(ctx).Find(&metaRows).Error; err != nil {
		return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}
	}
	meta := make(map[string]string, len(metaRows))
	for _, row := range metaRows {
		meta[row.Key] = row.Value
	}
	schema := meta["schema_version"]
	if schema == "" {
		return Status{Status: "stale", Path: indexRelPath(), Evidence: []string{"schema_version=missing"}}
	}
	if schema != SchemaVersion {
		return Status{Status: "stale", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{"schema_version=" + schema}}
	}
	if propSchema := meta["property_schema_version"]; propSchema != PropertySchemaVersion {
		if propSchema == "" {
			propSchema = "missing"
		}
		return Status{Status: "stale", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{"property_schema_version=" + propSchema}}
	}
	savedFP := meta[vaultFingerprintMetaKey]
	if savedFP == "" {
		return Status{Status: "unknown", Path: indexRelPath(), SchemaVersion: schema}
	}
	currentFP, mdCount, err := ComputeVaultMarkdownFingerprint(root)
	if err != nil || currentFP != savedFP {
		return Status{Status: "unknown", Path: indexRelPath(), SchemaVersion: schema}
	}
	var noteCount int64
	if err := db.WithContext(ctx).Model(&model.NoteRecord{}).Count(&noteCount).Error; err != nil {
		return Status{Status: "unknown", Path: indexRelPath(), SchemaVersion: schema}
	}
	if noteCount > 0 && mdCount == 0 {
		return Status{Status: "unknown", Path: indexRelPath(), SchemaVersion: schema}
	}
	var textCount int64
	if err := db.WithContext(ctx).Model(&model.NoteTextRecord{}).Count(&textCount).Error; err != nil || textCount != noteCount {
		return Status{Status: "unknown", Path: indexRelPath(), SchemaVersion: schema}
	}
	return Status{Status: "fresh", Path: indexRelPath(), SchemaVersion: schema, Notes: int(noteCount)}
}

// SearchIfFastFresh checks index freshness via InspectFast and executes the
// indexed search on the same SQLite handle when fresh, avoiding double-open.
func SearchIfFastFresh(root string, req SearchRequest) (Status, SearchResult, bool, error) {
	status, db, err := openAndInspectFast(root)
	if err != nil || db == nil || status.Status != "fresh" {
		return status, SearchResult{}, false, err
	}
	res, searchErr := searchWithDB(db, req)
	if searchErr != nil {
		return status, SearchResult{}, false, searchErr
	}
	res.IndexStatus = status.Status
	return status, res, true, nil
}

func indexSchemaReadyFast(db *gorm.DB) bool {
	return metaValue(db, "schema_version") == SchemaVersion &&
		metaValue(db, "property_schema_version") == PropertySchemaVersion
}

func updateVaultFingerprintMeta(tx *gorm.DB, root, now string) error {
	fp, _, err := ComputeVaultMarkdownFingerprint(root)
	if err != nil {
		// Synthetic in-memory tests may pass a non-existent or empty dir; keep best-effort.
		return nil
	}
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339)
	}
	return upsertMeta(tx, vaultFingerprintMetaKey, fp, now)
}
