package hotreload

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultDebounce is the default settle window before file changes trigger a reload.
const DefaultDebounce = 200 * time.Millisecond

// DefaultPollInterval is the default stat/hash poll interval when watching files.
const DefaultPollInterval = 50 * time.Millisecond

// ErrNilSnapshot is returned when a reload loader returns a nil snapshot without an error.
var ErrNilSnapshot = errors.New("hotreload: loader returned nil snapshot")

// Trigger describes why a reload attempt was initiated.
type Trigger string

const (
	TriggerInitial    Trigger = "initial"
	TriggerFileChange Trigger = "file_change"
	TriggerSIGHUP     Trigger = "sighup"
	TriggerManual     Trigger = "manual"
)

// ReloadEvent reports the redacted outcome of a single reload attempt.
// Plaintext secrets are never included in ReloadEvent fields.
type ReloadEvent struct {
	Timestamp time.Time     `json:"timestamp"`
	Trigger   Trigger       `json:"trigger"`
	Success   bool          `json:"success"`
	Preserved bool          `json:"preserved"`
	Revision  uint64        `json:"revision"`
	Duration  time.Duration `json:"duration"`
	Paths     []string      `json:"paths,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// WatchOptions configures file/signal watching for AtomicSnapshot.
type WatchOptions struct {
	// PollInterval controls how often watched paths are inspected.
	// When <= 0, defaults to min(DefaultPollInterval, Debounce/2) clamped to [10ms, 100ms].
	PollInterval time.Duration

	// Debounce controls how long file changes must settle before loader executes.
	// Defaults to DefaultDebounce (200ms) when <= 0.
	Debounce time.Duration

	// DisableSIGHUP disables registering a Unix SIGHUP reload handler.
	DisableSIGHUP bool

	// LoadOnStart runs loader synchronously before WatchFiles returns.
	// If it fails and the snapshot already contains a valid value, that value is
	// preserved and a failure event is emitted; if the snapshot is empty, the
	// error is returned to the caller.
	LoadOnStart bool

	// OnEvent receives redacted reload notifications on every attempt.
	OnEvent func(ReloadEvent)

	// Now overrides time.Now for deterministic testing.
	Now func() time.Time
}

// AtomicSnapshot stores an immutable value behind an atomic.Pointer[T] for
// lock-free reads and atomic replacement during hot reloads.
type AtomicSnapshot[T any] struct {
	ptr       atomic.Pointer[T]
	revision  atomic.Uint64
	updatedAt atomic.Int64
	writeMu   sync.Mutex
}

// NewAtomicSnapshot creates a new AtomicSnapshot seeded with initial if non-nil.
func NewAtomicSnapshot[T any](initial *T) *AtomicSnapshot[T] {
	s := &AtomicSnapshot[T]{}
	if initial != nil {
		s.Update(initial)
	}
	return s
}

// Load returns the current snapshot pointer without taking any lock.
func (s *AtomicSnapshot[T]) Load() *T {
	if s == nil {
		return nil
	}
	return s.ptr.Load()
}

// Update atomically replaces the snapshot with next and increments Revision.
// If next is nil, Update is a no-op so a valid snapshot cannot be cleared to nil.
func (s *AtomicSnapshot[T]) Update(next *T) uint64 {
	if s == nil {
		return 0
	}
	if next == nil {
		return s.revision.Load()
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.ptr.Store(next)
	s.updatedAt.Store(time.Now().UTC().UnixNano())
	return s.revision.Add(1)
}

// Revision returns the monotonically increasing snapshot generation counter.
func (s *AtomicSnapshot[T]) Revision() uint64 {
	if s == nil {
		return 0
	}
	return s.revision.Load()
}

// UpdatedAt returns the UTC timestamp of the last successful Update, or zero time.
func (s *AtomicSnapshot[T]) UpdatedAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	ns := s.updatedAt.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

// Watcher coordinates debounced file polling, SIGHUP reloads, and manual ReloadNow
// calls for an AtomicSnapshot.
type Watcher[T any] struct {
	snapshot *AtomicSnapshot[T]
	paths    []string
	opts     WatchOptions
	loader   func(context.Context) (*T, error)

	nowFn func() time.Time

	reloadMu   sync.Mutex
	fpMu       sync.Mutex
	lastApply  string
	lastSeen   string
	pending    bool
	lastChange time.Time

	cancel context.CancelFunc
	done   chan struct{}
}

// WatchFiles starts a pure-Go debounced watcher for paths and optional SIGHUP
// handling that reloads s using loader. When loader fails, the previous valid
// snapshot is always preserved and a redacted ReloadEvent is emitted.
func (s *AtomicSnapshot[T]) WatchFiles(
	ctx context.Context,
	paths []string,
	opts WatchOptions,
	loader func(context.Context) (*T, error),
) (*Watcher[T], error) {
	if s == nil {
		return nil, errors.New("hotreload: nil snapshot")
	}
	if loader == nil {
		return nil, errors.New("hotreload: nil loader")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	resolved := opts
	if resolved.Debounce <= 0 {
		resolved.Debounce = DefaultDebounce
	}
	if resolved.PollInterval <= 0 {
		poll := resolved.Debounce / 2
		if poll < 10*time.Millisecond {
			poll = 10 * time.Millisecond
		}
		if poll > 100*time.Millisecond {
			poll = 100 * time.Millisecond
		}
		resolved.PollInterval = poll
	}
	nowFn := resolved.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p != "" {
			cleanPaths = append(cleanPaths, filepath.Clean(p))
		}
	}

	watchCtx, cancel := context.WithCancel(ctx)
	w := &Watcher[T]{
		snapshot: s,
		paths:    cleanPaths,
		opts:     resolved,
		loader:   loader,
		nowFn:    nowFn,
		cancel:   cancel,
		done:     make(chan struct{}),
	}

	initialFP := fingerprintPaths(cleanPaths)
	w.lastApply = initialFP
	w.lastSeen = initialFP

	if resolved.LoadOnStart {
		if err := w.executeReload(watchCtx, TriggerInitial); err != nil {
			if s.Load() == nil {
				cancel()
				close(w.done)
				return nil, err
			}
		}
	}

	var sigCh <-chan os.Signal
	stopSig := func() {}
	if !resolved.DisableSIGHUP {
		sigCh, stopSig = notifySIGHUP()
	}

	go w.loop(watchCtx, sigCh, stopSig)
	return w, nil
}

// WatchFiles is a package-level helper equivalent to snapshot.WatchFiles.
func WatchFiles[T any](
	ctx context.Context,
	snapshot *AtomicSnapshot[T],
	paths []string,
	opts WatchOptions,
	loader func(context.Context) (*T, error),
) (*Watcher[T], error) {
	return snapshot.WatchFiles(ctx, paths, opts, loader)
}

// Snapshot returns the underlying AtomicSnapshot managed by this watcher.
func (w *Watcher[T]) Snapshot() *AtomicSnapshot[T] {
	return w.snapshot
}

// ReloadNow immediately triggers a synchronous reload attempt, serialized with
// file and SIGHUP reloads. If loader fails, the previous snapshot is preserved.
func (w *Watcher[T]) ReloadNow(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return w.executeReload(ctx, TriggerManual)
}

// Stop stops background polling and signal listeners and waits for the loop to exit.
func (w *Watcher[T]) Stop() {
	if w == nil {
		return
	}
	w.cancel()
	<-w.done
}

// Done returns a channel closed when the watcher loop has exited.
func (w *Watcher[T]) Done() <-chan struct{} {
	return w.done
}

func (w *Watcher[T]) loop(ctx context.Context, sigCh <-chan os.Signal, stopSig func()) {
	defer close(w.done)
	defer stopSig()

	ticker := time.NewTicker(w.opts.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sigCh:
			_ = w.executeReload(ctx, TriggerSIGHUP)
		case <-ticker.C:
			if w.pollAndShouldReload() {
				_ = w.executeReload(ctx, TriggerFileChange)
			}
		}
	}
}

func (w *Watcher[T]) pollAndShouldReload() bool {
	if len(w.paths) == 0 {
		return false
	}
	curr := fingerprintPaths(w.paths)
	now := w.nowFn()

	w.fpMu.Lock()
	defer w.fpMu.Unlock()

	if curr != w.lastSeen {
		w.lastSeen = curr
		if curr != w.lastApply {
			w.pending = true
			w.lastChange = now
		} else {
			w.pending = false
		}
		return false
	}

	if w.pending && now.Sub(w.lastChange) >= w.opts.Debounce {
		w.pending = false
		w.lastApply = curr
		return true
	}
	return false
}

func (w *Watcher[T]) executeReload(ctx context.Context, trigger Trigger) error {
	w.reloadMu.Lock()
	defer w.reloadMu.Unlock()

	start := w.nowFn()
	// Snapshot the file fingerprint observed at reload start so polling does not
	// re-fire for the exact same file state (including when a malformed file fails).
	if len(w.paths) > 0 {
		fp := fingerprintPaths(w.paths)
		w.fpMu.Lock()
		w.lastApply = fp
		w.lastSeen = fp
		w.pending = false
		w.fpMu.Unlock()
	}

	hadPrevious := w.snapshot.Load() != nil
	next, err := w.loader(ctx)
	if err == nil && next == nil {
		err = ErrNilSnapshot
	}

	dur := w.nowFn().Sub(start)
	ev := ReloadEvent{
		Timestamp: w.nowFn().UTC(),
		Trigger:   trigger,
		Duration:  dur,
		Paths:     append([]string(nil), w.paths...),
	}

	if err != nil {
		ev.Success = false
		ev.Preserved = hadPrevious
		ev.Revision = w.snapshot.Revision()
		ev.Error = RedactString(err.Error())
		w.emit(ev)
		return err
	}

	rev := w.snapshot.Update(next)
	ev.Success = true
	ev.Preserved = false
	ev.Revision = rev
	w.emit(ev)
	return nil
}

func (w *Watcher[T]) emit(ev ReloadEvent) {
	if w.opts.OnEvent != nil {
		w.opts.OnEvent(ev)
	}
}

// fingerprintPaths computes a deterministic combined fingerprint over stat
// metadata (existence, mode, size, mtime) and content SHA-256 for files and
// directories. Hashing content guarantees edits within the same filesystem
// mtime tick are never missed.
func fingerprintPaths(paths []string) string {
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "path:%s\x00", p)
		info, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(h, "err:%v\x00", errors.Is(err, os.ErrNotExist))
			continue
		}
		if info.IsDir() {
			fingerprintDir(h, p)
			continue
		}
		fingerprintFile(h, p, info)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func fingerprintDir(h io.Writer, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Fprintf(h, "direrr\x00")
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	fmt.Fprintf(h, "dir:%d\x00", len(names))
	for _, name := range names {
		full := filepath.Join(dir, name)
		info, err := os.Stat(full)
		if err != nil {
			fmt.Fprintf(h, "entry:%s:missing\x00", name)
			continue
		}
		if info.IsDir() {
			fmt.Fprintf(h, "subdir:%s:%d\x00", name, info.ModTime().UnixNano())
			continue
		}
		fmt.Fprintf(h, "entry:%s:", name)
		fingerprintFile(h, full, info)
	}
}

func fingerprintFile(h io.Writer, path string, info os.FileInfo) {
	fmt.Fprintf(h, "file:%d:%d:%d:", info.Mode(), info.Size(), info.ModTime().UnixNano())
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(h, "openerr\x00")
		return
	}
	defer f.Close()
	fh := sha256.New()
	if _, err := io.Copy(fh, f); err != nil {
		fmt.Fprintf(h, "readerr\x00")
		return
	}
	fmt.Fprintf(h, "%x\x00", fh.Sum(nil))
}

var (
	reBearerSecret = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	reKeyValueSec  = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?key|token|secret|password|passwd|authorization)\s*([:=])\s*["']?([^\s"',;}{]{6,})["']?`)
	rePrefixedSec  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{12,}|yk_[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9_]{16,}|ak_[A-Za-z0-9_-]{12,})`)
)

// RedactString scrubs common bearer tokens, prefixed keys, and key=value secrets
// from text before logging or emitting reload events.
func RedactString(s string) string {
	if s == "" {
		return ""
	}
	out := reBearerSecret.ReplaceAllString(s, "$1 [REDACTED]")
	out = reKeyValueSec.ReplaceAllString(out, "$1$2[REDACTED]")
	out = rePrefixedSec.ReplaceAllString(out, "[REDACTED]")
	return out
}

// AccessKeyEntry describes a single hashed access key record stored in a key ledger.
// Plaintext keys MUST never appear in this structure.
type AccessKeyEntry struct {
	ID        string            `json:"id"`
	Subject   string            `json:"subject,omitempty"`
	SHA256    string            `json:"sha256"`
	Scopes    []string          `json:"scopes,omitempty"`
	Revoked   bool              `json:"revoked,omitempty"`
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
	CreatedAt *time.Time        `json:"created_at,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// KeyLedgerDocument is the JSON file schema for an on-disk hashed key ledger.
type KeyLedgerDocument struct {
	SchemaVersion int              `json:"schema_version,omitempty"`
	Keys          []AccessKeyEntry `json:"keys"`
}

type compiledKeyEntry struct {
	entry  AccessKeyEntry
	digest [sha256.Size]byte
}

// KeyLedger is an immutable set of hashed access keys designed to be stored in
// an AtomicSnapshot[KeyLedger] and verified in constant time.
type KeyLedger struct {
	entries []compiledKeyEntry
}

// HashAccessKey computes the canonical hashed ledger representation ("sha256:<hex>")
// of a plaintext access key.
func HashAccessKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// VerifyAccessKeyHash checks plaintext against an expected SHA-256 hex digest
// (accepting either "sha256:<hex>" or raw 64-character hex) in constant time.
func VerifyAccessKeyHash(plaintext, expectedHash string) bool {
	if plaintext == "" {
		return false
	}
	expected, err := decodeSHA256Digest(expectedHash)
	if err != nil {
		return false
	}
	actual := sha256.Sum256([]byte(plaintext))
	return subtle.ConstantTimeCompare(actual[:], expected[:]) == 1
}

// NewKeyLedger validates entries and builds an immutable KeyLedger.
// Entries must have unique IDs and valid 64-hex SHA-256 digests.
func NewKeyLedger(entries []AccessKeyEntry) (*KeyLedger, error) {
	seenIDs := make(map[string]struct{}, len(entries))
	compiled := make([]compiledKeyEntry, 0, len(entries))
	for i, e := range entries {
		id := strings.TrimSpace(e.ID)
		if id == "" {
			return nil, fmt.Errorf("hotreload: key ledger entry %d missing id", i)
		}
		if _, dup := seenIDs[id]; dup {
			return nil, fmt.Errorf("hotreload: duplicate key ledger entry id %q", id)
		}
		seenIDs[id] = struct{}{}

		digest, err := decodeSHA256Digest(e.SHA256)
		if err != nil {
			return nil, fmt.Errorf("hotreload: key ledger entry %q has invalid sha256 digest: %w", id, err)
		}

		cp := cloneAccessKeyEntry(e)
		cp.ID = id
		cp.SHA256 = "sha256:" + hex.EncodeToString(digest[:])
		compiled = append(compiled, compiledKeyEntry{
			entry:  cp,
			digest: digest,
		})
	}
	return &KeyLedger{entries: compiled}, nil
}

// LoadKeyLedgerFile parses and validates a JSON key ledger file containing either
// a KeyLedgerDocument object ({"keys": [...]}) or a bare JSON array of entries.
// Unknown fields (such as accidentally persisted plaintext "secret"/"token" fields)
// are strictly rejected so invalid files cannot replace a good snapshot.
func LoadKeyLedgerFile(path string) (*KeyLedger, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("hotreload: read key ledger: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("hotreload: key ledger file is empty")
	}

	var entries []AccessKeyEntry
	if trimmed[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&entries); err != nil {
			return nil, fmt.Errorf("hotreload: decode key ledger array: %w", err)
		}
	} else {
		var doc KeyLedgerDocument
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&doc); err != nil {
			return nil, fmt.Errorf("hotreload: decode key ledger document: %w", err)
		}
		entries = doc.Keys
	}
	return NewKeyLedger(entries)
}

// Verify checks plaintext against every entry in the ledger using constant-time
// SHA-256 comparison without short-circuiting on index. It returns a copy of the
// matched AccessKeyEntry (which contains only the hash and metadata) if valid,
// non-revoked, and not expired at now.
func (l *KeyLedger) Verify(plaintext string, now time.Time) (AccessKeyEntry, bool) {
	if l == nil || plaintext == "" || len(l.entries) == 0 {
		return AccessKeyEntry{}, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	actual := sha256.Sum256([]byte(plaintext))
	matchedIdx := -1
	for i := range l.entries {
		if subtle.ConstantTimeCompare(actual[:], l.entries[i].digest[:]) == 1 {
			matchedIdx = i
		}
	}
	if matchedIdx < 0 {
		return AccessKeyEntry{}, false
	}

	candidate := l.entries[matchedIdx].entry
	if candidate.Revoked {
		return AccessKeyEntry{}, false
	}
	if candidate.ExpiresAt != nil && !now.Before(*candidate.ExpiresAt) {
		return AccessKeyEntry{}, false
	}
	return cloneAccessKeyEntry(candidate), true
}

// Len returns the number of entries in the ledger (including revoked entries).
func (l *KeyLedger) Len() int {
	if l == nil {
		return 0
	}
	return len(l.entries)
}

// Entries returns deep copies of all entries in the ledger (hashes only).
func (l *KeyLedger) Entries() []AccessKeyEntry {
	if l == nil {
		return nil
	}
	out := make([]AccessKeyEntry, len(l.entries))
	for i := range l.entries {
		out[i] = cloneAccessKeyEntry(l.entries[i].entry)
	}
	return out
}

// GenerateAccessKey generates a cryptographically random access key and its
// canonical SHA-256 ledger digest. Callers must persist the plaintext ONLY to
// a 0600 private file (e.g. via WriteSecretFile) and never log it.
func GenerateAccessKey(prefix string) (plaintext string, digest string, err error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", "", fmt.Errorf("hotreload: generate random key: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(buf[:])
	cleanPrefix := strings.TrimRight(strings.TrimSpace(prefix), "_")
	if cleanPrefix == "" {
		cleanPrefix = "yk"
	}
	plaintext = cleanPrefix + "_" + encoded
	return plaintext, HashAccessKey(plaintext), nil
}

// WriteSecretFile atomically writes sensitive bytes to path with strict 0600
// file permissions (and 0700 parent directory if created).
func WriteSecretFile(path string, content []byte) error {
	cleanPath := filepath.Clean(path)
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("hotreload: create secret dir: %w", err)
	}

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Errorf("hotreload: temp secret name: %w", err)
	}
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp.%x", filepath.Base(cleanPath), suffix[:]))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("hotreload: create temp secret file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("hotreload: chmod secret file: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return fmt.Errorf("hotreload: write secret file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("hotreload: sync secret file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("hotreload: close secret file: %w", err)
	}
	if err := os.Rename(tmpPath, cleanPath); err != nil {
		return fmt.Errorf("hotreload: rename secret file: %w", err)
	}
	cleanup = false
	return nil
}

func decodeSHA256Digest(raw string) ([sha256.Size]byte, error) {
	var out [sha256.Size]byte
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "sha256:") {
		s = s[len("sha256:"):]
	}
	if len(s) != sha256.Size*2 {
		return out, fmt.Errorf("expected 64 hex chars, got %d", len(s))
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, err
	}
	copy(out[:], b)
	return out, nil
}

func cloneAccessKeyEntry(in AccessKeyEntry) AccessKeyEntry {
	cp := in
	if in.Scopes != nil {
		cp.Scopes = append([]string(nil), in.Scopes...)
	}
	if in.ExpiresAt != nil {
		t := *in.ExpiresAt
		cp.ExpiresAt = &t
	}
	if in.CreatedAt != nil {
		t := *in.CreatedAt
		cp.CreatedAt = &t
	}
	if in.Metadata != nil {
		cp.Metadata = make(map[string]string, len(in.Metadata))
		for k, v := range in.Metadata {
			cp.Metadata[k] = v
		}
	}
	return cp
}
