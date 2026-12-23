// Package sqlitedsn provides Pinax's unified SQLite DSN, GORM opening, and
// process-exit connection pool lifecycle delegated to shared/cli-kit/sqlitegorm.
package sqlitedsn

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/glebarez/sqlite"
	"github.com/yeisme/cli-kit/sqlitegorm"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/logger"
)

const (
	busyTimeoutMillis = sqlitegorm.DefaultBusyTimeoutMS
	MaxOpenConns      = sqlitegorm.DefaultMaxOpenConns
	MaxIdleConns      = sqlitegorm.DefaultMaxIdleConns
)

// DSN returns the tuned read-write SQLite DSN (WAL + synchronous=NORMAL + busy_timeout + cache/mmap).
func DSN(path string) string {
	return sqlitegorm.BuildDSN(path, false)
}

// ReadOnlyDSN returns the tuned read-only SQLite DSN (mode=ro + busy_timeout + cache/mmap).
func ReadOnlyDSN(path string) string {
	return sqlitegorm.BuildDSN(path, true)
}

// Open opens a tuned GORM SQLite connection (SkipDefaultTransaction + PrepareStmt).
func Open(path string) (*gorm.DB, error) {
	return openWithOpts(path, sqlitegorm.Options{
		MaxOpenConns: MaxOpenConns,
		MaxIdleConns: MaxIdleConns,
	})
}

// OpenWithSchema opens a tuned GORM SQLite connection and runs EnsureSchemaVersion.
func OpenWithSchema(path string, schemaVersion uint32, migrate func(*gorm.DB) error) (*gorm.DB, error) {
	return openWithOpts(path, sqlitegorm.Options{
		MaxOpenConns:  MaxOpenConns,
		MaxIdleConns:  MaxIdleConns,
		SchemaVersion: schemaVersion,
		Migrate:       migrate,
	})
}

// OpenReadOnly opens a read-only GORM SQLite connection without creating missing files.
func OpenReadOnly(path string) (*gorm.DB, error) {
	return openWithOpts(path, sqlitegorm.Options{
		ReadOnly:     true,
		MaxOpenConns: MaxOpenConns,
		MaxIdleConns: MaxIdleConns,
	})
}

// EnsureSchemaVersion fast-skips GORM AutoMigrate via PRAGMA user_version.
func EnsureSchemaVersion(db *gorm.DB, want uint32, migrate func(*gorm.DB) error) error {
	return sqlitegorm.EnsureSchemaVersion(db, want, migrate)
}

type poolCacheKey struct {
	path     string
	readOnly bool
}

type cachedPool struct {
	db  *gorm.DB
	ino uint64
}

var (
	reusePools atomic.Bool
	poolMu     sync.Mutex
	poolCache  = map[poolCacheKey]cachedPool{}
)

// SetReusePools enables process-wide SQLite connection pool reuse by path
// (used by microd so repeated requests reuse prepared statements and page cache).
func SetReusePools(enabled bool) {
	reusePools.Store(enabled)
}

func fileInode(path string) uint64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

func openWithOpts(path string, opts sqlitegorm.Options) (*gorm.DB, error) {
	if reusePools.Load() && path != ":memory:" && opts.Migrate == nil {
		clean := filepath.Clean(path)
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
		key := poolCacheKey{path: clean, readOnly: opts.ReadOnly}
		ino := fileInode(clean)
		poolMu.Lock()
		if cached, ok := poolCache[key]; ok && (ino == 0 || cached.ino == ino) {
			poolMu.Unlock()
			return cached.db, nil
		}
		poolMu.Unlock()

		db, err := sqlitegorm.Open(clean, opts)
		if err != nil {
			return nil, fmt.Errorf("open sqlite via unified dsn: %w", err)
		}
		sqlDB, err := db.DB()
		if err != nil {
			return nil, err
		}
		registerForExitClose(sqlDB)
		poolMu.Lock()
		poolCache[key] = cachedPool{db: db, ino: fileInode(clean)}
		poolMu.Unlock()
		return db, nil
	}
	db, err := sqlitegorm.Open(path, opts)
	if err != nil {
		return nil, fmt.Errorf("open sqlite via unified dsn: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	registerForExitClose(sqlDB)
	return db, nil
}

var (
	exitCloseMu sync.Mutex
	openDBs     []*sql.DB
)

func registerForExitClose(db *sql.DB) {
	exitCloseMu.Lock()
	openDBs = append(openDBs, db)
	exitCloseMu.Unlock()
}

// CloseAndRelease closes db and removes it from the process-exit registry.
func CloseAndRelease(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	exitCloseMu.Lock()
	for i, registered := range openDBs {
		if registered == sqlDB {
			openDBs = append(openDBs[:i], openDBs[i+1:]...)
			break
		}
	}
	exitCloseMu.Unlock()
	return sqlDB.Close()
}

// OpenPoolCount returns the number of registered connection pools.
func OpenPoolCount() int {
	exitCloseMu.Lock()
	defer exitCloseMu.Unlock()
	return len(openDBs)
}

// Checkpoint runs a non-blocking PASSIVE WAL checkpoint.
func Checkpoint(db *gorm.DB) error {
	return sqlitegorm.CheckpointPassive(db)
}

// CloseAll closes all registered SQLite connection pools on process exit.
func CloseAll() {
	poolMu.Lock()
	clear(poolCache)
	poolMu.Unlock()
	exitCloseMu.Lock()
	dbs := openDBs
	openDBs = nil
	exitCloseMu.Unlock()
	for _, db := range dbs {
		_ = db.Close()
	}
}

type noReturningDialector struct {
	sqlite.Dialector
}

func (d noReturningDialector) Initialize(db *gorm.DB) error {
	if err := d.Dialector.Initialize(db); err != nil {
		return err
	}
	return db.Callback().Create().Replace("gorm:create", callbacks.Create(&callbacks.Config{
		CreateClauses:        []string{"INSERT", "VALUES", "ON CONFLICT"},
		LastInsertIDReversed: true,
	}))
}

// OpenBulkTx wraps an existing GORM transaction with a silent, prepared-statement
// session whose Create callback omits RETURNING so bulk CreateInBatches avoids
// per-row QueryContext/Scan overhead.
func OpenBulkTx(tx *gorm.DB) (*gorm.DB, error) {
	return gorm.Open(noReturningDialector{sqlite.Dialector{Conn: tx.Statement.ConnPool}}, &gorm.Config{
		Logger:                   logger.Default.LogMode(logger.Silent),
		SkipDefaultTransaction:   true,
		PrepareStmt:              true,
		DisableNestedTransaction: true,
	})
}
