package remote

import (
	"encoding/json"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/syncwire"
	"github.com/yeisme/pinax/internal/vaultignore"
)

const (
	ManifestSchemaVersionV1 = syncwire.ManifestSchemaVersionV1
	ManifestSchemaVersionV2 = syncwire.ManifestSchemaVersionV2
	ManifestSchemaVersion   = syncwire.ManifestSchemaVersion
	MaxManifestFileBytes    = 100 * 1024 * 1024
)

type (
	Manifest       = syncwire.Manifest
	ManifestEntry  = syncwire.ManifestEntry
	ManifestDelete = syncwire.ManifestDelete
)

func BuildManifest(root string) (Manifest, error) {
	root, err := cleanRoot(root)
	if err != nil {
		return Manifest{}, err
	}
	matcher, err := vaultignore.Load(root)
	if err != nil {
		return Manifest{}, err
	}
	entries := make([]ManifestEntry, 0)
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if matcher.Ignored(rel, true) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || matcher.Ignored(rel, false) {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		if info.Size() > MaxManifestFileBytes {
			return &ManifestFileTooLargeError{Path: rel, Size: info.Size(), Limit: MaxManifestFileBytes}
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		blobID := BlobID(b)
		if err := writeBlobCache(root, blobID, b); err != nil {
			return err
		}
		entries = append(entries, ManifestEntry{
			Path: rel, PathHash: PathHash(rel), BlobID: blobID, Size: int64(len(b)), SHA256: computeRev(b),
			ObjectKind: manifestObjectKind(rel), Mode: uint32(info.Mode().Perm()), MediaType: mediaType(rel),
			UpdatedAt: info.ModTime().UTC().Format(time.RFC3339Nano),
		})
		return nil
	}); err != nil {
		return Manifest{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].PathHash < entries[j].PathHash })
	deletes, err := buildManifestDeletes(root)
	if err != nil {
		return Manifest{}, err
	}
	return Manifest{SchemaVersion: ManifestSchemaVersion, GeneratedAt: time.Now().UTC().Format(time.RFC3339), EntryCount: len(entries), Entries: entries, Deletes: deletes}, nil
}

type ManifestFileTooLargeError struct {
	Path  string
	Size  int64
	Limit int64
}

func (e *ManifestFileTooLargeError) Error() string { return "content_file_too_large: " + e.Path }

func PathHash(p string) string {
	norm := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.ReplaceAll(p, "\\", "/"))), "./"))
	return "path_" + computeRev([]byte(norm))
}

func BlobID(content []byte) string { return "blob_" + computeRev(content) }

func manifestObjectKind(rel string) string {
	if strings.HasSuffix(strings.ToLower(rel), ".md") {
		return "note"
	}
	if strings.HasPrefix(rel, "assets/") || strings.HasPrefix(rel, "attachments/") {
		return "asset"
	}
	return "file"
}

func mediaType(rel string) string {
	if mt := mime.TypeByExtension(strings.ToLower(filepath.Ext(rel))); mt != "" {
		return mt
	}
	return "application/octet-stream"
}

func buildManifestDeletes(root string) ([]ManifestDelete, error) {
	payload, err := os.ReadFile(filepath.Join(root, ".pinax", "records", "tombstones.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tombstones := map[string]struct {
		ObjectKind  string `json:"object_kind"`
		ObjectID    string `json:"object_id"`
		TombstoneID string `json:"tombstone_id"`
		OldPath     string `json:"old_path"`
		TrashPath   string `json:"trash_path"`
		DeletedAt   string `json:"deleted_at"`
	}{}
	if err := json.Unmarshal(payload, &tombstones); err != nil {
		return nil, err
	}
	deletes := make([]ManifestDelete, 0, len(tombstones))
	for key, t := range tombstones {
		objID := firstNonEmpty(t.ObjectID, key)
		objKind := firstNonEmpty(t.ObjectKind, "note")
		tombID := strings.TrimSpace(t.TombstoneID)
		if tombID == "" {
			tombID = "trash_" + strings.TrimPrefix(PathHash(objID), "path_")[:12]
		}
		pathSrc := objID
		if strings.TrimSpace(t.OldPath) != "" && objKind == "note" {
			pathSrc = t.OldPath
		}
		dm := ManifestDelete{PathHash: PathHash(pathSrc), ObjectKind: objKind, ObjectID: objID, TombstoneID: tombID, DeletedAt: t.DeletedAt}
		if strings.TrimSpace(t.TrashPath) != "" {
			tp, err := safeManifestJoin(root, t.TrashPath)
			if err != nil {
				return nil, err
			}
			if info, statErr := os.Stat(tp); statErr == nil {
				if info.IsDir() {
					dm.TrashBlobID = PathHash(t.TrashPath)
				} else {
					content, err := os.ReadFile(tp)
					if err != nil {
						return nil, err
					}
					dm.TrashBlobID = BlobID(content)
					if err := writeBlobCache(root, dm.TrashBlobID, content); err != nil {
						return nil, err
					}
				}
			}
		}
		deletes = append(deletes, dm)
	}
	sort.Slice(deletes, func(i, j int) bool { return deletes[i].PathHash < deletes[j].PathHash })
	return deletes, nil
}

func safeManifestJoin(root, rel string) (string, error) {
	slash := filepath.ToSlash(rel)
	if filepath.IsAbs(rel) || strings.Contains(slash, "../") || strings.HasPrefix(slash, "..") {
		return "", &ManifestUnsafePathError{Path: rel}
	}
	p := filepath.Clean(filepath.Join(root, filepath.FromSlash(rel)))
	if p != root && !strings.HasPrefix(p, root+string(os.PathSeparator)) {
		return "", &ManifestUnsafePathError{Path: rel}
	}
	return p, nil
}

type ManifestUnsafePathError struct{ Path string }

func (e *ManifestUnsafePathError) Error() string { return "unsafe_manifest_path: " + e.Path }

func writeBlobCache(root, blobID string, content []byte) error {
	p := filepath.Join(root, ".pinax", "cloud", "blob-cache", blobID)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, content, 0o600)
}
