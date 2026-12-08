package selfupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ErrNoRollbackTarget is returned when no previous release is available for Rollback.
var ErrNoRollbackTarget = errors.New("selfupdate: no previous release available for rollback")

var (
	reValidAppName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	reValidVersion = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,63}$`)
)

// SlotManager manages the single-authoritative-slot installation layout:
//   - Releases: ~/.local/share/yeisme/releases/<app>/<version>/<app>
//   - Authoritative slot symlink: ~/.local/share/yeisme/bin/<app>
//   - User PATH symlink: ~/.local/bin/<app> -> ~/.local/share/yeisme/bin/<app>
type SlotManager struct {
	HomeDir     string
	ShareDir    string
	UserBinDir  string
	SyncUserBin bool
	Now         func() time.Time
}

// NewSlotManager creates a SlotManager rooted at homeDir (or os.UserHomeDir() when empty).
func NewSlotManager(homeDir string) (*SlotManager, error) {
	if strings.TrimSpace(homeDir) == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("selfupdate: resolve user home dir: %w", err)
		}
	}
	cleanHome := filepath.Clean(homeDir)
	return &SlotManager{
		HomeDir:     cleanHome,
		ShareDir:    filepath.Join(cleanHome, ".local", "share", "yeisme"),
		UserBinDir:  filepath.Join(cleanHome, ".local", "bin"),
		SyncUserBin: true,
		Now:         time.Now,
	}, nil
}

// ReleaseBinaryPath returns ~/.local/share/yeisme/releases/<app>/<version>/<app>.
func (m *SlotManager) ReleaseBinaryPath(app, version string) (string, error) {
	if err := validateAppName(app); err != nil {
		return "", err
	}
	ver, err := normalizeAndValidateReleaseVersion(app, version)
	if err != nil {
		return "", err
	}
	return filepath.Join(m.ShareDir, "releases", app, ver, binaryFileName(app)), nil
}

// SlotPath returns the authoritative slot symlink ~/.local/share/yeisme/bin/<app>.
func (m *SlotManager) SlotPath(app string) (string, error) {
	if err := validateAppName(app); err != nil {
		return "", err
	}
	return filepath.Join(m.ShareDir, "bin", binaryFileName(app)), nil
}

// UserBinPath returns the synced user PATH symlink ~/.local/bin/<app>.
func (m *SlotManager) UserBinPath(app string) (string, error) {
	if err := validateAppName(app); err != nil {
		return "", err
	}
	return filepath.Join(m.UserBinDir, binaryFileName(app)), nil
}

// slotState tracks active and previous release versions for one-command rollback.
type slotState struct {
	SchemaVersion   int       `json:"schema_version"`
	App             string    `json:"app"`
	CurrentVersion  string    `json:"current_version"`
	PreviousVersion string    `json:"previous_version,omitempty"`
	History         []string  `json:"history,omitempty"`
	SHA256          string    `json:"sha256,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// InstallOptions configures an atomic release installation into the authoritative slot.
type InstallOptions struct {
	App            string
	Version        string
	SourcePath     string
	ExpectedSHA256 string
	SkipSmokeCheck bool
	ExpectedSmoke  string
	SmokeTimeout   time.Duration
	VerifySmoke    func(ctx context.Context, binaryPath, expectedVersion string) (string, error)
}

// InstallResult describes a completed atomic slot cutover.
type InstallResult struct {
	App             string `json:"app"`
	Version         string `json:"version"`
	PreviousVersion string `json:"previous_version,omitempty"`
	ReleasePath     string `json:"release_path"`
	SlotPath        string `json:"slot_path"`
	UserBinPath     string `json:"user_bin_path,omitempty"`
	SHA256          string `json:"sha256"`
	SmokeOutput     string `json:"smoke_output,omitempty"`
}

// Install atomically stages a candidate binary into
// ~/.local/share/yeisme/releases/<app>/<version>/<app>, verifies SHA-256 (when
// provided) and runs --version smoke verification BEFORE switching symlinks.
// If verification fails, the staged candidate is cleaned up and the active slot
// remains completely untouched.
func (m *SlotManager) Install(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	if err := validateAppName(opts.App); err != nil {
		return nil, err
	}
	ver, err := normalizeAndValidateReleaseVersion(opts.App, opts.Version)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.SourcePath) == "" {
		return nil, errors.New("selfupdate: source binary path is required")
	}

	if strings.TrimSpace(opts.ExpectedSHA256) != "" {
		if err := VerifyFileSHA256(opts.SourcePath, opts.ExpectedSHA256); err != nil {
			return nil, err
		}
	}

	actualHash, err := ComputeFileSHA256(opts.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: hash candidate binary: %w", err)
	}

	releasePath, err := m.ReleaseBinaryPath(opts.App, ver)
	if err != nil {
		return nil, err
	}
	slotPath, err := m.SlotPath(opts.App)
	if err != nil {
		return nil, err
	}
	userBinPath, err := m.UserBinPath(opts.App)
	if err != nil {
		return nil, err
	}

	// Stage release binary atomically with executable permissions.
	if err := copyFileAtomic(opts.SourcePath, releasePath, 0o755); err != nil {
		return nil, fmt.Errorf("selfupdate: stage release binary: %w", err)
	}

	// Verify candidate binary with --version BEFORE touching any active symlink.
	var smokeOut string
	if !opts.SkipSmokeCheck {
		smokeFn := opts.VerifySmoke
		if smokeFn == nil {
			smokeFn = VerifyBinarySmoke
		}
		smokeCtx := ctx
		if smokeCtx == nil {
			smokeCtx = context.Background()
		}
		if opts.SmokeTimeout > 0 {
			var cancel context.CancelFunc
			smokeCtx, cancel = context.WithTimeout(smokeCtx, opts.SmokeTimeout)
			defer cancel()
		}
		expectedSmoke := opts.ExpectedSmoke
		if expectedSmoke == "" {
			expectedSmoke = ver
		}
		smokeOut, err = smokeFn(smokeCtx, releasePath, expectedSmoke)
		if err != nil {
			// Clean up failed candidate so broken releases never linger.
			_ = os.Remove(releasePath)
			_ = os.Remove(filepath.Dir(releasePath))
			return nil, err
		}
	}

	// Capture currently active version for rollback tracking.
	prevState, _ := m.loadSlotState(opts.App)
	prevVersion := m.detectActiveVersion(opts.App, prevState)
	if prevVersion == ver && prevState != nil {
		prevVersion = prevState.PreviousVersion
	}

	// Atomically switch authoritative slot symlink.
	if err := atomicSymlink(releasePath, slotPath); err != nil {
		return nil, fmt.Errorf("selfupdate: switch authoritative slot symlink: %w", err)
	}

	syncedUserBin := ""
	if m.SyncUserBin {
		if err := atomicSymlink(slotPath, userBinPath); err != nil {
			return nil, fmt.Errorf("selfupdate: sync user bin symlink: %w", err)
		}
		syncedUserBin = userBinPath
	}

	nowFn := m.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nextState := &slotState{
		SchemaVersion:   1,
		App:             opts.App,
		CurrentVersion:  ver,
		PreviousVersion: prevVersion,
		History:         appendHistory(prevState, prevVersion, ver),
		SHA256:          actualHash,
		UpdatedAt:       nowFn().UTC(),
	}
	if err := m.saveSlotState(opts.App, nextState); err != nil {
		return nil, fmt.Errorf("selfupdate: persist slot state: %w", err)
	}

	return &InstallResult{
		App:             opts.App,
		Version:         ver,
		PreviousVersion: prevVersion,
		ReleasePath:     releasePath,
		SlotPath:        slotPath,
		UserBinPath:     syncedUserBin,
		SHA256:          actualHash,
		SmokeOutput:     smokeOut,
	}, nil
}

// RollbackResult describes a completed slot rollback.
type RollbackResult struct {
	App         string `json:"app"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
	ReleasePath string `json:"release_path"`
	SlotPath    string `json:"slot_path"`
	UserBinPath string `json:"user_bin_path,omitempty"`
}

// Rollback atomically switches ~/.local/share/yeisme/bin/<app> (and ~/.local/bin/<app>)
// back to the previous installed release version.
func (m *SlotManager) Rollback(ctx context.Context, app string) (*RollbackResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if err := validateAppName(app); err != nil {
		return nil, err
	}

	st, err := m.loadSlotState(app)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	fromVer := m.detectActiveVersion(app, st)
	targetVer := ""
	if st != nil && st.PreviousVersion != "" && st.PreviousVersion != fromVer {
		targetVer = st.PreviousVersion
	}
	if targetVer == "" {
		// Fall back to inspecting installed release history when state lacks PreviousVersion.
		targetVer = m.findFallbackPreviousVersion(app, fromVer, st)
	}
	if targetVer == "" {
		return nil, fmt.Errorf("%w for %s", ErrNoRollbackTarget, app)
	}

	releasePath, err := m.ReleaseBinaryPath(app, targetVer)
	if err != nil {
		return nil, err
	}
	if !isExecutableFile(releasePath) {
		return nil, fmt.Errorf("%w: release binary missing or not executable at %s", ErrNoRollbackTarget, releasePath)
	}

	slotPath, err := m.SlotPath(app)
	if err != nil {
		return nil, err
	}
	userBinPath, err := m.UserBinPath(app)
	if err != nil {
		return nil, err
	}

	if err := atomicSymlink(releasePath, slotPath); err != nil {
		return nil, fmt.Errorf("selfupdate: rollback slot symlink: %w", err)
	}

	syncedUserBin := ""
	if m.SyncUserBin {
		if err := atomicSymlink(slotPath, userBinPath); err != nil {
			return nil, fmt.Errorf("selfupdate: sync user bin symlink during rollback: %w", err)
		}
		syncedUserBin = userBinPath
	}

	nowFn := m.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	hash, _ := ComputeFileSHA256(releasePath)
	nextState := &slotState{
		SchemaVersion:   1,
		App:             app,
		CurrentVersion:  targetVer,
		PreviousVersion: fromVer,
		History:         appendHistory(st, fromVer, targetVer),
		SHA256:          hash,
		UpdatedAt:       nowFn().UTC(),
	}
	if err := m.saveSlotState(app, nextState); err != nil {
		return nil, fmt.Errorf("selfupdate: save slot state after rollback: %w", err)
	}

	return &RollbackResult{
		App:         app,
		FromVersion: fromVer,
		ToVersion:   targetVer,
		ReleasePath: releasePath,
		SlotPath:    slotPath,
		UserBinPath: syncedUserBin,
	}, nil
}

// SlotStatus summarizes the current state of an app's authoritative slot.
type SlotStatus struct {
	App               string   `json:"app"`
	CurrentVersion    string   `json:"current_version,omitempty"`
	PreviousVersion   string   `json:"previous_version,omitempty"`
	SlotPath          string   `json:"slot_path"`
	ResolvedPath      string   `json:"resolved_path,omitempty"`
	UserBinPath       string   `json:"user_bin_path"`
	UserBinSynced     bool     `json:"user_bin_synced"`
	InstalledVersions []string `json:"installed_versions,omitempty"`
}

// Current inspects the authoritative slot and installed releases for app.
func (m *SlotManager) Current(app string) (*SlotStatus, error) {
	if err := validateAppName(app); err != nil {
		return nil, err
	}
	slotPath, err := m.SlotPath(app)
	if err != nil {
		return nil, err
	}
	userBinPath, err := m.UserBinPath(app)
	if err != nil {
		return nil, err
	}

	st, _ := m.loadSlotState(app)
	resolvedSlot, _ := filepath.EvalSymlinks(slotPath)
	resolvedUserBin, _ := filepath.EvalSymlinks(userBinPath)
	synced := resolvedSlot != "" && resolvedUserBin == resolvedSlot

	versions, _ := m.ListReleases(app)
	status := &SlotStatus{
		App:               app,
		CurrentVersion:    m.detectActiveVersion(app, st),
		SlotPath:          slotPath,
		ResolvedPath:      resolvedSlot,
		UserBinPath:       userBinPath,
		UserBinSynced:     synced,
		InstalledVersions: versions,
	}
	if st != nil {
		status.PreviousVersion = st.PreviousVersion
	}
	return status, nil
}

// ListReleases returns all installed version directory names under
// ~/.local/share/yeisme/releases/<app>/.
func (m *SlotManager) ListReleases(app string) ([]string, error) {
	if err := validateAppName(app); err != nil {
		return nil, err
	}
	dir := filepath.Join(m.ShareDir, "releases", app)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		bin := filepath.Join(dir, e.Name(), binaryFileName(app))
		if info, err := os.Stat(bin); err == nil && !info.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if cmp, err := CompareVersions(out[i], out[j]); err == nil && cmp != 0 {
			return cmp < 0
		}
		return out[i] < out[j]
	})
	return out, nil
}

// PathShadow describes a conflicting binary discovered on PATH that does not
// resolve to the authoritative Yeisme slot.
type PathShadow struct {
	Path                  string `json:"path"`
	ResolvedPath          string `json:"resolved_path"`
	PATHIndex             int    `json:"path_index"`
	Source                string `json:"source"`
	PrecedesAuthoritative bool   `json:"precedes_authoritative"`
	CleanupHint           string `json:"cleanup_hint"`
}

// DetectPathShadows scans envPath for conflicting copies of app (such as stale
// Homebrew, go/bin, or legacy ~/.yeisme/bin binaries) relative to the current
// user's authoritative slot ~/.local/share/yeisme/bin/<app>.
func DetectPathShadows(app, envPath string) ([]PathShadow, error) {
	mgr, err := NewSlotManager("")
	if err != nil {
		return nil, err
	}
	return mgr.DetectPathShadows(app, envPath)
}

// DetectPathShadows scans envPath for conflicting copies of app relative to
// this SlotManager's authoritative slot.
func (m *SlotManager) DetectPathShadows(app, envPath string) ([]PathShadow, error) {
	if err := validateAppName(app); err != nil {
		return nil, err
	}
	slotPath, err := m.SlotPath(app)
	if err != nil {
		return nil, err
	}
	authResolved := ""
	if real, err := filepath.EvalSymlinks(slotPath); err == nil {
		authResolved = filepath.Clean(real)
	}

	type foundBin struct {
		path     string
		resolved string
		idx      int
		isAuth   bool
	}

	binName := binaryFileName(app)
	seenDirs := make(map[string]struct{})
	var found []foundBin
	firstAuthIdx := -1

	for idx, rawDir := range filepath.SplitList(envPath) {
		dir := strings.TrimSpace(rawDir)
		if dir == "" {
			continue
		}
		cleanDir := filepath.Clean(dir)
		if _, dup := seenDirs[cleanDir]; dup {
			continue
		}
		seenDirs[cleanDir] = struct{}{}

		candidate := filepath.Join(cleanDir, binName)
		if !isExecutableFile(candidate) {
			continue
		}
		resolved := filepath.Clean(candidate)
		if real, err := filepath.EvalSymlinks(candidate); err == nil {
			resolved = filepath.Clean(real)
		}

		isAuth := authResolved != "" && resolved == authResolved
		if isAuth && firstAuthIdx < 0 {
			firstAuthIdx = idx
		}
		found = append(found, foundBin{
			path:     candidate,
			resolved: resolved,
			idx:      idx,
			isAuth:   isAuth,
		})
	}

	// If no authoritative slot exists yet, only report shadows when multiple
	// distinct binaries exist on PATH (treating the first PATH hit as active).
	var shadows []PathShadow
	if authResolved == "" {
		if len(found) <= 1 {
			return nil, nil
		}
		primaryResolved := found[0].resolved
		for _, cand := range found[1:] {
			if cand.resolved == primaryResolved {
				continue
			}
			source, hint := classifyShadowSource(app, cand.path, cand.resolved, found[0].path, m.HomeDir)
			shadows = append(shadows, PathShadow{
				Path:                  cand.path,
				ResolvedPath:          cand.resolved,
				PATHIndex:             cand.idx,
				Source:                source,
				PrecedesAuthoritative: false,
				CleanupHint:           hint,
			})
		}
		return shadows, nil
	}

	for _, cand := range found {
		if cand.isAuth {
			continue
		}
		precedes := firstAuthIdx < 0 || cand.idx < firstAuthIdx
		source, hint := classifyShadowSource(app, cand.path, cand.resolved, slotPath, m.HomeDir)
		shadows = append(shadows, PathShadow{
			Path:                  cand.path,
			ResolvedPath:          cand.resolved,
			PATHIndex:             cand.idx,
			Source:                source,
			PrecedesAuthoritative: precedes,
			CleanupHint:           hint,
		})
	}
	return shadows, nil
}

func classifyShadowSource(app, candidatePath, resolvedPath, authSlot, homeDir string) (source, hint string) {
	cSlash := strings.ToLower(filepath.ToSlash(candidatePath))
	rSlash := strings.ToLower(filepath.ToSlash(resolvedPath))
	combined := cSlash + " " + rSlash

	switch {
	case strings.Contains(combined, "/homebrew/") || strings.Contains(combined, "/cellar/") || strings.Contains(combined, "/linuxbrew/"):
		return "homebrew", fmt.Sprintf("brew uninstall %s  # or ensure %s precedes Homebrew on PATH", app, filepath.Dir(authSlot))
	case strings.Contains(combined, "/go/bin/"):
		return "go-bin", fmt.Sprintf("rm -f %s  # remove stale go install binary shadowed against %s", candidatePath, authSlot)
	case strings.Contains(combined, "/.yeisme/bin/"):
		return "legacy-yeisme-bin", fmt.Sprintf("rm -f %s  # superseded by authoritative slot %s", candidatePath, authSlot)
	case strings.Contains(combined, "/.cargo/bin/"):
		return "cargo-bin", fmt.Sprintf("rm -f %s  # remove stale cargo binary shadowed against %s", candidatePath, authSlot)
	case strings.Contains(combined, "/scoop/"):
		return "scoop", fmt.Sprintf("scoop uninstall %s  # or remove conflicting Scoop shim", app)
	case homeDir != "" && strings.HasPrefix(filepath.ToSlash(candidatePath), filepath.ToSlash(filepath.Join(homeDir, ".local", "bin"))+"/"):
		return "stale-local-bin", fmt.Sprintf("ln -sfn %s %s  # repoint ~/.local/bin to authoritative slot", authSlot, candidatePath)
	default:
		return "path-conflict", fmt.Sprintf("remove or reorder %s so authoritative slot %s takes precedence", candidatePath, authSlot)
	}
}

func (m *SlotManager) slotStatePath(app string) string {
	return filepath.Join(m.ShareDir, "releases", app, ".slot-state.json")
}

func (m *SlotManager) loadSlotState(app string) (*slotState, error) {
	raw, err := os.ReadFile(m.slotStatePath(app))
	if err != nil {
		return nil, err
	}
	var st slotState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (m *SlotManager) saveSlotState(app string, st *slotState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(m.slotStatePath(app), data, 0o600, 0o755)
}

func (m *SlotManager) detectActiveVersion(app string, st *slotState) string {
	slotPath, err := m.SlotPath(app)
	if err == nil {
		if target, err := filepath.EvalSymlinks(slotPath); err == nil {
			releasesDir := filepath.Clean(filepath.Join(m.ShareDir, "releases", app))
			rel, err := filepath.Rel(releasesDir, filepath.Clean(target))
			if err == nil && !strings.HasPrefix(rel, "..") {
				parts := strings.Split(filepath.ToSlash(rel), "/")
				if len(parts) >= 1 && parts[0] != "" && parts[0] != "." {
					return parts[0]
				}
			}
		}
	}
	if st != nil {
		return st.CurrentVersion
	}
	return ""
}

func (m *SlotManager) findFallbackPreviousVersion(app, currentVer string, st *slotState) string {
	if st != nil {
		for i := len(st.History) - 1; i >= 0; i-- {
			v := st.History[i]
			if v != "" && v != currentVer {
				if p, err := m.ReleaseBinaryPath(app, v); err == nil {
					if info, err := os.Stat(p); err == nil && !info.IsDir() {
						return v
					}
				}
			}
		}
	}
	versions, err := m.ListReleases(app)
	if err != nil {
		return ""
	}
	for i := len(versions) - 1; i >= 0; i-- {
		if versions[i] != currentVer {
			return versions[i]
		}
	}
	return ""
}

func appendHistory(prev *slotState, prevVer, curVer string) []string {
	var hist []string
	if prev != nil {
		hist = append(hist, prev.History...)
	}
	if prevVer != "" && (len(hist) == 0 || hist[len(hist)-1] != prevVer) {
		hist = append(hist, prevVer)
	}
	if curVer != "" && (len(hist) == 0 || hist[len(hist)-1] != curVer) {
		hist = append(hist, curVer)
	}
	if len(hist) > 20 {
		hist = hist[len(hist)-20:]
	}
	return hist
}

func atomicSymlink(target, linkPath string) error {
	cleanLink := filepath.Clean(linkPath)
	dir := filepath.Dir(cleanLink)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Never overwrite a directory with a symlink.
	if info, err := os.Lstat(cleanLink); err == nil && info.IsDir() {
		return fmt.Errorf("selfupdate: cannot replace directory %s with symlink", cleanLink)
	}

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmpLink := filepath.Join(dir, "."+filepath.Base(cleanLink)+".link."+hex.EncodeToString(suffix[:]))
	if err := os.Symlink(target, tmpLink); err != nil {
		return err
	}
	if err := os.Rename(tmpLink, cleanLink); err != nil {
		_ = os.Remove(tmpLink)
		return err
	}
	return nil
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

func validateAppName(app string) error {
	if !reValidAppName.MatchString(app) || strings.Contains(app, "..") {
		return fmt.Errorf("selfupdate: invalid app name %q", app)
	}
	return nil
}

func normalizeAndValidateReleaseVersion(app, rawVersion string) (string, error) {
	raw := strings.TrimSpace(rawVersion)
	if raw == "" || strings.Contains(raw, "..") || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("selfupdate: invalid version %q", rawVersion)
	}
	if strings.Contains(raw, "/") {
		// Allow only an exact "<app>/<version>" release tag prefix.
		prefix := app + "/"
		if !strings.HasPrefix(raw, prefix) {
			return "", fmt.Errorf("selfupdate: invalid version %q", rawVersion)
		}
		raw = strings.TrimPrefix(raw, prefix)
		if strings.Contains(raw, "/") {
			return "", fmt.Errorf("selfupdate: invalid version %q", rawVersion)
		}
	}
	ver := NormalizeVersion(raw)
	if err := validateVersion(ver); err != nil {
		return "", err
	}
	return ver, nil
}

func validateVersion(version string) error {
	if !reValidVersion.MatchString(version) || strings.Contains(version, "..") {
		return fmt.Errorf("selfupdate: invalid version %q", version)
	}
	return nil
}
