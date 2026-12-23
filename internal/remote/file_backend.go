package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

func init() {
	Register("file", func(_ context.Context, endpoint string) (BlobStore, error) {
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, err
		}
		p := u.Path
		if u.Host != "" && u.Host != "localhost" {
			p = filepath.Join(u.Host, p)
		}
		return NewFileBackend(p)
	})
}

type FileBackend struct{ baseDir string }

func NewFileBackend(baseDir string) (*FileBackend, error) {
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	return &FileBackend{baseDir: abs}, nil
}

func (b *FileBackend) SupportsConditionalWrites() bool { return true }

func (b *FileBackend) Get(_ context.Context, key string) ([]byte, string, error) {
	p, err := b.objectPath(key)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", ErrObjectNotFound
		}
		return nil, "", err
	}
	return data, computeRev(data), nil
}

func (b *FileBackend) Put(_ context.Context, key string, data []byte, baseRev string) (string, error) {
	p, err := b.objectPath(key)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	lockPath := p + ".lock"
	if err := acquireLock(lockPath); err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(lockPath) }()
	if baseRev != "" {
		existing, err := os.ReadFile(p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if baseRev == CreateIfAbsentRevision {
			if err == nil {
				return "", ErrConflict
			}
		} else if cur := func() string {
			if err == nil {
				return computeRev(existing)
			}
			return ""
		}(); cur != baseRev {
			return "", ErrConflict
		}
	}
	tmpPath := p + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, p); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return computeRev(data), nil
}

func (b *FileBackend) Stat(ctx context.Context, key string) (string, error) {
	_, rev, err := b.Get(ctx, key)
	return rev, err
}

func (b *FileBackend) Delete(_ context.Context, key string) error {
	p, err := b.objectPath(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (b *FileBackend) List(_ context.Context, prefix string) ([]ObjectInfo, error) {
	dir, err := b.objectPath(prefix)
	if err != nil {
		return nil, err
	}
	var objects []ObjectInfo
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(b.baseDir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		objects = append(objects, ObjectInfo{Key: rel, Size: info.Size(), LastModified: info.ModTime()})
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return objects, nil
}

func (b *FileBackend) Exists(_ context.Context, key string) (bool, error) {
	_, err := os.Stat(filepath.Join(b.baseDir, key))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (b *FileBackend) BatchStat(ctx context.Context, keys []string) (map[string]string, error) {
	res := make(map[string]string, len(keys))
	for _, k := range keys {
		if rev, err := b.Stat(ctx, k); err == nil {
			res[k] = rev
		}
	}
	return res, nil
}

func validateObjectKey(key string) error {
	if strings.ContainsRune(key, '\x00') || filepath.IsAbs(key) {
		return fmt.Errorf("unsafe object key: %q", key)
	}
	slashKey := strings.ReplaceAll(key, "\\", "/")
	if path.IsAbs(slashKey) {
		return fmt.Errorf("unsafe object key: %q", key)
	}
	cleaned := path.Clean(slashKey)
	if cleaned == "." {
		cleaned = ""
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return fmt.Errorf("unsafe object key: %q", key)
	}
	return nil
}

func (b *FileBackend) objectPath(key string) (string, error) {
	if err := validateObjectKey(key); err != nil {
		return "", err
	}
	cleaned := path.Clean(strings.ReplaceAll(key, "\\", "/"))
	if cleaned == "." {
		cleaned = ""
	}
	full := filepath.Join(b.baseDir, filepath.FromSlash(cleaned))
	rel, err := filepath.Rel(b.baseDir, full)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe object key: %q", key)
	}
	return full, nil
}

func computeRev(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func acquireLock(p string) error {
	for range 50 {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("timeout acquiring lock %s", p)
}
