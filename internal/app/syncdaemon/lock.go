package syncdaemon

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yeisme/pinax/internal/domain"
)

// Lock is a lightweight advisory lock file for vault mutation serialization.
type Lock struct {
	path string
}

// AcquireOperationLock acquires an exclusive lock file under .pinax/sync/operation.lock.
func AcquireOperationLock(root, owner string) (Lock, error) {
	lockPath := filepath.Join(root, ".pinax", "sync", "operation.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return Lock{}, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return Lock{}, &domain.CommandError{
				Code:    "lock_held",
				Message: "Another operation currently holds the vault lock",
				Hint:    "Retry after the active operation finishes",
			}
		}
		return Lock{}, err
	}
	_, _ = fmt.Fprintf(f, "owner=%s\npid=%d\ncreated_at=%s\n", owner, os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	_ = f.Close()
	return Lock{path: lockPath}, nil
}

// Release removes the acquired lock file.
func (l Lock) Release() {
	if l.path == "" {
		return
	}
	_ = os.Remove(l.path)
}
