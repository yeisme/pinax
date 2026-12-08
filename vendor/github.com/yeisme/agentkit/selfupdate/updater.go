package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultCatalogURL is the anonymous public yeisme-dist catalog projection.
	DefaultCatalogURL = "https://raw.githubusercontent.com/yeisme/yeisme-dist/main/catalog.json"

	// DefaultDistRepo is the public GitHub repository hosting mirrored releases.
	DefaultDistRepo = "yeisme/yeisme-dist"

	// DefaultCacheTTL is the 24-hour refresh window for ~/.<app>/update-state.json.
	DefaultCacheTTL = 24 * time.Hour

	// DefaultNoticeCooldown suppresses repeated human notices for the same version.
	DefaultNoticeCooldown = 24 * time.Hour

	// DefaultStaleLimit hides specific cached target versions when offline for >7 days.
	DefaultStaleLimit = 7 * 24 * time.Hour

	// DefaultHTTPTimeout bounds catalog/download requests when ctx has no deadline.
	DefaultHTTPTimeout = 10 * time.Second

	// DefaultSmokeTimeout bounds candidate binary --version verification.
	DefaultSmokeTimeout = 5 * time.Second

	maxCatalogBytes    = 16 << 20  // 16 MiB
	maxExtractBinBytes = 512 << 20 // 512 MiB safety cap against zip bombs
)

// ErrChecksumMismatch is returned when an artifact's SHA-256 does not match.
var ErrChecksumMismatch = errors.New("selfupdate: sha256 checksum mismatch")

// ErrSmokeFailed is returned when candidate binary --version verification fails.
var ErrSmokeFailed = errors.New("selfupdate: candidate binary --version smoke check failed")

// Catalog matches the public yeisme-dist catalog.json schema.
type Catalog struct {
	SchemaVersion int              `json:"schema_version"`
	GeneratedAt   string           `json:"generated_at,omitempty"`
	DistRepo      string           `json:"dist_repo,omitempty"`
	Products      []CatalogProduct `json:"products"`
}

// CatalogProduct represents a single mirrored product entry in catalog.json.
type CatalogProduct struct {
	Name           string           `json:"name"`
	SourceRepo     string           `json:"source_repo,omitempty"`
	Latest         string           `json:"latest,omitempty"`
	VerifiedLatest string           `json:"verified_latest,omitempty"`
	ReleaseCount   int              `json:"release_count,omitempty"`
	Releases       []CatalogRelease `json:"releases,omitempty"`
}

// CatalogRelease describes one mirrored release in catalog.json.
type CatalogRelease struct {
	Tag           string               `json:"tag"`
	Version       string               `json:"version"`
	PublishedAt   string               `json:"published_at,omitempty"`
	Prerelease    bool                 `json:"prerelease,omitempty"`
	AssetCount    int                  `json:"asset_count,omitempty"`
	Assets        []string             `json:"assets,omitempty"`
	AssetDigests  map[string]string    `json:"asset_digests,omitempty"`
	Receipt       string               `json:"receipt,omitempty"`
	ReceiptSHA256 string               `json:"receipt_sha256,omitempty"`
	Verification  *ReleaseVerification `json:"verification,omitempty"`
}

// ReleaseVerification holds optional release verification metadata.
type ReleaseVerification struct {
	Status               string `json:"status,omitempty"`
	Channel              string `json:"channel,omitempty"`
	UpstreamTag          string `json:"upstream_tag,omitempty"`
	SourceRevision       string `json:"source_revision,omitempty"`
	HandoffSHA256        string `json:"handoff_sha256,omitempty"`
	DistributionRevision int    `json:"distribution_revision,omitempty"`
}

// UpdateStatus enumerates typed update evaluation outcomes.
type UpdateStatus string

const (
	StatusUpToDate                   UpdateStatus = "up_to_date"
	StatusUpdateAvailable            UpdateStatus = "update_available"
	StatusReleasePendingDistribution UpdateStatus = "release_pending_distribution"
	StatusManualRequired             UpdateStatus = "manual_required"
	StatusAssetUnavailable           UpdateStatus = "asset_unavailable"
	StatusSourceAuthRequired         UpdateStatus = "source_auth_required"
	StatusCacheStale                 UpdateStatus = "cache_stale"
	StatusDevelopmentBuild           UpdateStatus = "development_build"
)

// InstallMethod classifies how the current CLI binary was installed.
type InstallMethod string

const (
	InstallMethodDirectManaged InstallMethod = "direct-managed"
	InstallMethodHomebrew      InstallMethod = "homebrew"
	InstallMethodScoop         InstallMethod = "scoop"
	InstallMethodPackage       InstallMethod = "package"
	InstallMethodSource        InstallMethod = "source"
	InstallMethodUnknown       InstallMethod = "unknown"
)

// TriState reports release availability across the three independent axes:
// published (upstream release exists), mirrored (in yeisme-dist), and
// installable (verified upgrade path exists for this OS/arch/install method).
type TriState struct {
	Published   bool `json:"published"`
	Mirrored    bool `json:"mirrored"`
	Installable bool `json:"installable"`
}

// Evaluation is the structured result of evaluating a product's update state.
type Evaluation struct {
	App            string        `json:"app"`
	Package        string        `json:"package,omitempty"`
	CurrentVersion string        `json:"current_version"`
	LatestVersion  string        `json:"latest_version,omitempty"`
	LatestTag      string        `json:"latest_tag,omitempty"`
	Status         UpdateStatus  `json:"status"`
	TriState       TriState      `json:"tri_state"`
	InstallMethod  InstallMethod `json:"install_method"`
	OS             string        `json:"os"`
	Arch           string        `json:"arch"`
	AssetName      string        `json:"asset_name,omitempty"`
	AssetSHA256    string        `json:"asset_sha256,omitempty"`
	DownloadURL    string        `json:"download_url,omitempty"`
	ActionHint     string        `json:"action_hint,omitempty"`
	CheckedAt      time.Time     `json:"checked_at,omitempty"`
	FromCache      bool          `json:"from_cache,omitempty"`
	Stale          bool          `json:"stale,omitempty"`
}

// ClientConfig configures the yeisme-dist catalog HTTP client.
type ClientConfig struct {
	CatalogURL      string
	DownloadBaseURL string
	HTTPClient      *http.Client
	UserAgent       string
	Now             func() time.Time
}

// Client fetches catalog metadata and release artifacts from yeisme-dist.
type Client struct {
	catalogURL      string
	downloadBaseURL string
	httpClient      *http.Client
	userAgent       string
	nowFn           func() time.Time
}

// NewClient constructs a yeisme-dist Client with safe defaults.
func NewClient(cfg ClientConfig) *Client {
	url := strings.TrimSpace(cfg.CatalogURL)
	if url == "" {
		url = DefaultCatalogURL
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	ua := strings.TrimSpace(cfg.UserAgent)
	if ua == "" {
		ua = "yeisme-agentkit-selfupdate/1"
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Client{
		catalogURL:      url,
		downloadBaseURL: strings.TrimRight(strings.TrimSpace(cfg.DownloadBaseURL), "/"),
		httpClient:      httpClient,
		userAgent:       ua,
		nowFn:           nowFn,
	}
}

// FetchCatalog retrieves catalog.json, supporting HTTP ETag conditional requests.
// When the server responds 304 Not Modified, notModified is true and catalog is nil.
func (c *Client) FetchCatalog(ctx context.Context, etag string) (catalog *Catalog, newETag string, notModified bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.catalogURL, nil)
	if err != nil {
		return nil, "", false, fmt.Errorf("selfupdate: build catalog request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if strings.TrimSpace(etag) != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", false, fmt.Errorf("selfupdate: fetch catalog: %w", err)
	}
	defer resp.Body.Close()

	newETag = strings.TrimSpace(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		return nil, newETag, true, nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, newETag, false, fmt.Errorf("selfupdate: catalog auth required (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newETag, false, fmt.Errorf("selfupdate: catalog returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if err != nil {
		return nil, newETag, false, fmt.Errorf("selfupdate: read catalog body: %w", err)
	}
	if len(body) > maxCatalogBytes {
		return nil, newETag, false, fmt.Errorf("selfupdate: catalog exceeds maximum size (%d bytes)", maxCatalogBytes)
	}

	var parsed Catalog
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, newETag, false, fmt.Errorf("selfupdate: parse catalog json: %w", err)
	}
	return &parsed, newETag, false, nil
}

// DownloadBaseURL returns the configured download base URL (if any).
func (c *Client) DownloadBaseURL() string {
	if c == nil {
		return ""
	}
	return c.downloadBaseURL
}

// EvaluateRequest holds all inputs needed for tri-state update classification.
type EvaluateRequest struct {
	App                   string
	Package               string // optional archive prefix alias (e.g. "scaena-api"); defaults to App
	CurrentVersion        string
	UpstreamLatestVersion string // optional canonical GitHub Release version when known
	Catalog               *Catalog
	OS                    string
	Arch                  string
	InstallMethod         InstallMethod
	IncludePrerelease     bool
	DownloadBaseURL       string
	Now                   time.Time
}

// Evaluate computes the published/mirrored/installable tri-state classification
// for a product against catalog.json and optional upstream version info.
func Evaluate(req EvaluateRequest) Evaluation {
	app := strings.TrimSpace(req.App)
	pkg := strings.TrimSpace(req.Package)
	if pkg == "" {
		pkg = app
	}
	osName := strings.TrimSpace(req.OS)
	if osName == "" {
		osName = runtime.GOOS
	}
	archName := strings.TrimSpace(req.Arch)
	if archName == "" {
		archName = runtime.GOARCH
	}
	method := req.InstallMethod
	if method == "" {
		method = InstallMethodDirectManaged
	}
	checkedAt := req.Now
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}

	ev := Evaluation{
		App:            app,
		Package:        pkg,
		CurrentVersion: strings.TrimSpace(req.CurrentVersion),
		InstallMethod:  method,
		OS:             osName,
		Arch:           archName,
		CheckedAt:      checkedAt.UTC(),
	}

	var (
		product    *CatalogProduct
		mirrored   *CatalogRelease
		distRepo   = DefaultDistRepo
		hasCatalog = req.Catalog != nil
	)
	if hasCatalog {
		if strings.TrimSpace(req.Catalog.DistRepo) != "" {
			distRepo = strings.TrimSpace(req.Catalog.DistRepo)
		}
		product = findCatalogProduct(req.Catalog, app)
		if product != nil {
			mirrored = selectLatestRelease(product, req.IncludePrerelease)
		}
	}

	upstreamVer := NormalizeVersion(req.UpstreamLatestVersion)
	mirroredVer := ""
	if mirrored != nil {
		mirroredVer = NormalizeVersion(mirrored.Version)
		if mirroredVer == "" {
			mirroredVer = NormalizeVersion(mirrored.Tag)
		}
	}

	// Determine published & mirrored flags independently.
	hasUpstream := upstreamVer != "" && !IsDevVersion(upstreamVer)
	hasMirrored := mirrored != nil && mirroredVer != ""

	upstreamAheadOfMirror := false
	if hasUpstream {
		if !hasMirrored {
			upstreamAheadOfMirror = true
		} else if cmp, err := CompareVersions(upstreamVer, mirroredVer); err == nil && cmp > 0 {
			upstreamAheadOfMirror = true
		}
	}

	ev.TriState.Published = hasUpstream || hasMirrored
	ev.TriState.Mirrored = hasMirrored && !upstreamAheadOfMirror

	if upstreamAheadOfMirror {
		ev.LatestVersion = upstreamVer
	} else if hasMirrored {
		ev.LatestVersion = mirroredVer
		ev.LatestTag = mirrored.Tag
	}

	// Development / dirty builds never claim installable auto-updates.
	if IsDevVersion(ev.CurrentVersion) {
		ev.Status = StatusDevelopmentBuild
		ev.TriState.Installable = false
		return ev
	}

	if !ev.TriState.Published {
		ev.Status = StatusAssetUnavailable
		ev.TriState.Installable = false
		return ev
	}

	// Compare target latest version against current version.
	cmpTarget, cmpErr := CompareVersions(ev.LatestVersion, ev.CurrentVersion)
	if cmpErr != nil {
		ev.Status = StatusManualRequired
		ev.TriState.Installable = false
		return ev
	}
	if cmpTarget <= 0 {
		ev.Status = StatusUpToDate
		ev.TriState.Installable = false
		return ev
	}

	// A newer version exists upstream, but is not yet mirrored into yeisme-dist.
	if !ev.TriState.Mirrored {
		ev.Status = StatusReleasePendingDistribution
		ev.TriState.Installable = false
		return ev
	}

	// Newer version is mirrored: check platform asset & install method path.
	assetName, assetDigest, assetOK := SelectAsset(pkg, osName, archName, *mirrored)
	if !assetOK {
		ev.Status = StatusAssetUnavailable
		ev.TriState.Installable = false
		return ev
	}
	ev.AssetName = assetName
	ev.AssetSHA256 = assetDigest
	ev.DownloadURL = buildAssetDownloadURL(req.DownloadBaseURL, distRepo, mirrored.Tag, assetName)

	switch method {
	case InstallMethodDirectManaged:
		hasChecksum := assetDigest != "" || hasAssetNamed(mirrored.Assets, "checksums.txt")
		if !hasChecksum {
			ev.Status = StatusManualRequired
			ev.TriState.Installable = false
			ev.ActionHint = fmt.Sprintf("Verify release checksums manually before installing %s %s", pkg, ev.LatestVersion)
			return ev
		}
		ev.Status = StatusUpdateAvailable
		ev.TriState.Installable = true
		ev.ActionHint = fmt.Sprintf("%s update", pkg)
		return ev

	case InstallMethodHomebrew:
		ev.Status = StatusUpdateAvailable
		ev.TriState.Installable = true
		ev.ActionHint = fmt.Sprintf("brew upgrade %s", pkg)
		return ev

	case InstallMethodScoop:
		ev.Status = StatusUpdateAvailable
		ev.TriState.Installable = true
		ev.ActionHint = fmt.Sprintf("scoop update %s", pkg)
		return ev

	default:
		// package / source / unknown require explicit operator action.
		ev.Status = StatusManualRequired
		ev.TriState.Installable = false
		ev.ActionHint = fmt.Sprintf("Download %s from %s", assetName, ev.DownloadURL)
		return ev
	}
}

// SelectAsset picks the matching archive asset for (app, osName, archName) from a
// CatalogRelease while rejecting installers, SBOMs, Linux packages, source tarballs,
// and sibling sub-package prefixes (e.g. "anatomia-server_" when selecting "anatomia").
func SelectAsset(app, osName, archName string, rel CatalogRelease) (assetName string, sha256Hex string, ok bool) {
	prefix := strings.ToLower(strings.TrimSpace(app)) + "_"
	osTokens := osMatchTokens(osName)
	archTokens := archMatchTokens(archName)
	if len(osTokens) == 0 || len(archTokens) == 0 {
		return "", "", false
	}

	for _, name := range rel.Assets {
		lower := strings.ToLower(strings.TrimSpace(name))
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		if isIgnoredAsset(lower) {
			continue
		}
		if !hasSupportedArchiveExt(lower) {
			continue
		}
		if !containsAnyToken(lower, osTokens) || !containsAnyToken(lower, archTokens) {
			continue
		}
		digest := ""
		if rel.AssetDigests != nil {
			if raw, exists := rel.AssetDigests[name]; exists {
				digest = normalizeSHA256(raw)
			}
		}
		return name, digest, true
	}
	return "", "", false
}

// DetectInstallMethod infers how binaryPath was installed.
func DetectInstallMethod(app, binaryPath, homeDir string) InstallMethod {
	if strings.TrimSpace(binaryPath) == "" {
		return InstallMethodUnknown
	}
	resolved := binaryPath
	if real, err := filepath.EvalSymlinks(binaryPath); err == nil {
		resolved = real
	}
	clean := filepath.ToSlash(filepath.Clean(resolved))
	lower := strings.ToLower(clean)

	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if homeDir != "" {
		sharePrefix := filepath.ToSlash(filepath.Join(homeDir, ".local", "share", "yeisme"))
		legacyPrefix := filepath.ToSlash(filepath.Join(homeDir, ".yeisme", "bin"))
		localBinPrefix := filepath.ToSlash(filepath.Join(homeDir, ".local", "bin"))
		if strings.HasPrefix(clean, sharePrefix+"/") || strings.HasPrefix(clean, legacyPrefix+"/") {
			return InstallMethodDirectManaged
		}
		// Check original symlink path for direct-managed ~/.local/bin/<app>.
		origClean := filepath.ToSlash(filepath.Clean(binaryPath))
		if strings.HasPrefix(origClean, sharePrefix+"/") || strings.HasPrefix(origClean, localBinPrefix+"/") {
			return InstallMethodDirectManaged
		}
		if strings.Contains(lower, "/go/bin/") {
			return InstallMethodSource
		}
	}

	if strings.Contains(lower, "/homebrew/") || strings.Contains(lower, "/cellar/") || strings.Contains(lower, "/linuxbrew/") {
		return InstallMethodHomebrew
	}
	if strings.Contains(lower, "/scoop/") {
		return InstallMethodScoop
	}
	if strings.HasPrefix(lower, "/usr/bin/") || strings.HasPrefix(lower, "/bin/") {
		return InstallMethodPackage
	}
	return InstallMethodUnknown
}

// UpdateState is the persisted JSON cache stored at ~/.<app>/update-state.json.
// It never stores credentials, tokens, or signed URLs.
type UpdateState struct {
	SchemaVersion  int         `json:"schema_version"`
	App            string      `json:"app"`
	CheckedAt      time.Time   `json:"checked_at"`
	LastNotifiedAt time.Time   `json:"last_notified_at,omitempty"`
	LastNotified   string      `json:"last_notified_version,omitempty"`
	ETag           string      `json:"etag,omitempty"`
	LastError      string      `json:"last_error,omitempty"`
	Evaluation     *Evaluation `json:"evaluation,omitempty"`
}

// StatePath returns the standard per-product cache file path ~/.<app>/update-state.json.
func StatePath(homeDir, app string) string {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return filepath.Join(homeDir, "."+strings.TrimSpace(app), "update-state.json")
}

// LoadState reads ~/.<app>/update-state.json. Returns (nil, os.ErrNotExist) if absent.
func LoadState(path string) (*UpdateState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st UpdateState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("selfupdate: parse update state: %w", err)
	}
	return &st, nil
}

// SaveState atomically persists update-state.json with 0600 permissions.
func SaveState(path string, st *UpdateState) error {
	if st == nil {
		return errors.New("selfupdate: nil update state")
	}
	cp := *st
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = 1
	}
	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return fmt.Errorf("selfupdate: marshal update state: %w", err)
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data, 0o600, 0o700)
}

// CheckOptions controls cached and synchronous update checks.
type CheckOptions struct {
	App                   string
	Package               string
	CurrentVersion        string
	UpstreamLatestVersion string
	OS                    string
	Arch                  string
	InstallMethod         InstallMethod
	IncludePrerelease     bool
	StatePath             string
	HomeDir               string
	CacheTTL              time.Duration
	StaleLimit            time.Duration
	Now                   func() time.Time
}

// CachedResult describes the local cache state without performing network I/O.
type CachedResult struct {
	Evaluation   *Evaluation
	State        *UpdateState
	Fresh        bool
	NeedsRefresh bool
	Stale        bool
}

// CheckCached reads ~/.<app>/update-state.json without making any network call.
// Normal CLI commands should call CheckCached and trigger RefreshAsync if
// NeedsRefresh is true so the main command is never blocked by network latency.
func CheckCached(opts CheckOptions) CachedResult {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	staleLimit := opts.StaleLimit
	if staleLimit <= 0 {
		staleLimit = DefaultStaleLimit
	}

	path := resolveStatePath(opts)
	st, err := LoadState(path)
	if err != nil || st == nil || st.Evaluation == nil {
		return CachedResult{
			State:        st,
			Fresh:        false,
			NeedsRefresh: true,
		}
	}

	evCopy := *st.Evaluation
	evCopy.FromCache = true
	if opts.CurrentVersion != "" && evCopy.CurrentVersion != opts.CurrentVersion {
		// Binary version changed since cache was written; refresh is required.
		return CachedResult{
			State:        st,
			Fresh:        false,
			NeedsRefresh: true,
		}
	}

	age := now.Sub(st.CheckedAt)
	if age < 0 {
		age = 0
	}
	if age >= staleLimit {
		// Per update-notification spec: hide specific target version once >7d stale.
		evCopy.Status = StatusCacheStale
		evCopy.LatestVersion = ""
		evCopy.LatestTag = ""
		evCopy.AssetName = ""
		evCopy.AssetSHA256 = ""
		evCopy.DownloadURL = ""
		evCopy.ActionHint = ""
		evCopy.TriState.Installable = false
		evCopy.Stale = true
		return CachedResult{
			Evaluation:   &evCopy,
			State:        st,
			Fresh:        false,
			NeedsRefresh: true,
			Stale:        true,
		}
	}

	fresh := age < ttl
	return CachedResult{
		Evaluation:   &evCopy,
		State:        st,
		Fresh:        fresh,
		NeedsRefresh: !fresh,
		Stale:        false,
	}
}

// CheckNow fetches catalog.json synchronously, evaluates tri-state status, and
// atomically updates ~/.<app>/update-state.json.
func CheckNow(ctx context.Context, client *Client, opts CheckOptions) (*Evaluation, error) {
	if client == nil {
		client = NewClient(ClientConfig{})
	}
	if ctx == nil {
		ctx = context.Background()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	path := resolveStatePath(opts)
	prevState, _ := LoadState(path)
	prevETag := ""
	if prevState != nil {
		prevETag = prevState.ETag
	}

	catalog, newETag, notModified, err := client.FetchCatalog(ctx, prevETag)
	if err != nil {
		if prevState != nil {
			prevState.LastError = err.Error()
			_ = SaveState(path, prevState)
		}
		return nil, err
	}

	var eval Evaluation
	if notModified && prevState != nil && prevState.Evaluation != nil &&
		(opts.CurrentVersion == "" || prevState.Evaluation.CurrentVersion == opts.CurrentVersion) {
		eval = *prevState.Evaluation
		eval.CheckedAt = now
		eval.FromCache = false
		eval.Stale = false
	} else {
		if notModified {
			// Server returned 304 without usable local evaluation; refetch without ETag.
			catalog, newETag, _, err = client.FetchCatalog(ctx, "")
			if err != nil {
				return nil, err
			}
		}
		eval = Evaluate(EvaluateRequest{
			App:                   opts.App,
			Package:               opts.Package,
			CurrentVersion:        opts.CurrentVersion,
			UpstreamLatestVersion: opts.UpstreamLatestVersion,
			Catalog:               catalog,
			OS:                    opts.OS,
			Arch:                  opts.Arch,
			InstallMethod:         opts.InstallMethod,
			IncludePrerelease:     opts.IncludePrerelease,
			DownloadBaseURL:       client.DownloadBaseURL(),
			Now:                   now,
		})
	}

	nextState := &UpdateState{
		SchemaVersion: 1,
		App:           opts.App,
		CheckedAt:     now,
		ETag:          newETag,
		Evaluation:    &eval,
	}
	if nextState.ETag == "" && prevState != nil {
		nextState.ETag = prevState.ETag
	}
	if prevState != nil {
		nextState.LastNotifiedAt = prevState.LastNotifiedAt
		nextState.LastNotified = prevState.LastNotified
	}
	if saveErr := SaveState(path, nextState); saveErr != nil {
		return &eval, saveErr
	}
	return &eval, nil
}

// RefreshAsync launches a non-blocking background refresh of update-state.json.
// It never writes to stdout or stderr. Callers may ignore the returned channel
// or await it in tests.
func RefreshAsync(ctx context.Context, client *Client, opts CheckOptions) <-chan error {
	done := make(chan error, 1)
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		bgCtx, cancel := context.WithTimeout(ctx, DefaultHTTPTimeout)
		defer cancel()
		_, err := CheckNow(bgCtx, client, opts)
		done <- err
		close(done)
	}()
	return done
}

// NoticeOptions configures stderr update notice rendering and auto-silencing.
type NoticeOptions struct {
	App            string
	CurrentVersion string
	Stderr         io.Writer
	IsTTY          *bool
	EnvLookup      func(string) string
	CommandName    string
	MachineMode    bool
	Now            func() time.Time
	Cooldown       time.Duration
	StatePath      string
}

var ciEnvVars = []string{
	"CI",
	"GITHUB_ACTIONS",
	"GITLAB_CI",
	"BUILDKITE",
	"CIRCLECI",
	"JENKINS_URL",
	"TF_BUILD",
}

var suppressedCommands = map[string]struct{}{
	"update":     {},
	"version":    {},
	"commands":   {},
	"completion": {},
	"mcp":        {},
}

// ShouldSuppressNotice reports whether a human stderr update notice must be
// silenced along with a machine-readable reason string.
func ShouldSuppressNotice(eval *Evaluation, state *UpdateState, opts NoticeOptions) (bool, string) {
	if eval == nil {
		return true, "no_evaluation"
	}
	if opts.MachineMode {
		return true, "machine_mode"
	}
	curVer := strings.TrimSpace(opts.CurrentVersion)
	if curVer == "" {
		curVer = eval.CurrentVersion
	}
	if IsDevVersion(curVer) {
		return true, "development_build"
	}
	if eval.Stale || eval.Status != StatusUpdateAvailable || !eval.TriState.Installable {
		return true, "not_installable"
	}

	cmd := strings.ToLower(strings.TrimSpace(opts.CommandName))
	if _, skip := suppressedCommands[cmd]; skip {
		return true, "suppressed_command"
	}

	envLookup := opts.EnvLookup
	if envLookup == nil {
		envLookup = os.Getenv
	}
	for _, key := range ciEnvVars {
		if isTruthyEnv(envLookup(key)) {
			return true, "ci_environment"
		}
	}

	appKey := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(opts.App), "-", "_"))
	if appKey != "" && isTruthyEnv(envLookup(appKey+"_NO_UPDATE_NOTIFIER")) {
		return true, "env_opt_out"
	}
	if isTruthyEnv(envLookup("YEISME_NO_UPDATE_NOTIFIER")) || isTruthyEnv(envLookup("NO_UPDATE_NOTIFIER")) {
		return true, "env_opt_out"
	}

	isTTY := false
	if opts.IsTTY != nil {
		isTTY = *opts.IsTTY
	} else {
		w := opts.Stderr
		if w == nil {
			w = os.Stderr
		}
		isTTY = isTerminalWriter(w)
	}
	if !isTTY {
		return true, "non_tty"
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	cooldown := opts.Cooldown
	if cooldown <= 0 {
		cooldown = DefaultNoticeCooldown
	}
	if state != nil && state.LastNotified != "" && state.LastNotified == eval.LatestVersion {
		if nowFn().UTC().Sub(state.LastNotifiedAt) < cooldown {
			return true, "cooldown_active"
		}
	}

	return false, ""
}

// EmitNotice writes at most two concise update lines to stderr when allowed by
// ShouldSuppressNotice, and returns true if a notice was emitted.
func EmitNotice(eval *Evaluation, state *UpdateState, opts NoticeOptions) bool {
	if suppress, _ := ShouldSuppressNotice(eval, state, opts); suppress {
		return false
	}

	w := opts.Stderr
	if w == nil {
		w = os.Stderr
	}
	app := strings.TrimSpace(opts.App)
	if app == "" {
		app = eval.App
	}
	cur := strings.TrimSpace(opts.CurrentVersion)
	if cur == "" {
		cur = eval.CurrentVersion
	}
	hint := strings.TrimSpace(eval.ActionHint)
	if hint == "" {
		hint = fmt.Sprintf("%s update", app)
	}

	_, err := fmt.Fprintf(w, "Update available: %s %s -> %s\nRun: %s\n", app, cur, eval.LatestVersion, hint)
	if err != nil {
		return false
	}

	if opts.StatePath != "" {
		nowFn := opts.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		var st UpdateState
		if state != nil {
			st = *state
		} else if loaded, err := LoadState(opts.StatePath); err == nil && loaded != nil {
			st = *loaded
		} else {
			st = UpdateState{SchemaVersion: 1, App: app, Evaluation: eval}
		}
		st.LastNotifiedAt = nowFn().UTC()
		st.LastNotified = eval.LatestVersion
		_ = SaveState(opts.StatePath, &st)
	}

	return true
}

// ComputeFileSHA256 computes the lowercase 64-char hex SHA-256 digest of path.
func ComputeFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFileSHA256 verifies that path matches expectedDigest (either "sha256:<hex>"
// or raw 64-char hex) using constant-time comparison.
func VerifyFileSHA256(path, expectedDigest string) error {
	expected := normalizeSHA256(expectedDigest)
	if len(expected) != sha256.Size*2 {
		return fmt.Errorf("%w: invalid expected digest format", ErrChecksumMismatch)
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return fmt.Errorf("%w: invalid expected digest hex: %v", ErrChecksumMismatch, err)
	}

	actual, err := ComputeFileSHA256(path)
	if err != nil {
		return fmt.Errorf("selfupdate: hash %s: %w", path, err)
	}
	if subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		return fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, expected, actual)
	}
	return nil
}

// ParseChecksumsTxt parses GNU sha256sum format ("<hex>  <filename>" or "<hex> *<filename>").
func ParseChecksumsTxt(r io.Reader) (map[string]string, error) {
	out := make(map[string]string)
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		digest := normalizeSHA256(fields[0])
		if len(digest) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(digest); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(name)
		out[name] = digest
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DownloadAndVerify downloads url to a temporary file beside destPath, verifies
// its SHA-256 digest before atomically moving it to destPath, and returns the
// verified lowercase hex digest.
func DownloadAndVerify(ctx context.Context, httpClient *http.Client, url, destPath, expectedSHA256 string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	expected := normalizeSHA256(expectedSHA256)
	if len(expected) != sha256.Size*2 {
		return "", fmt.Errorf("%w: expected SHA-256 is required before downloading", ErrChecksumMismatch)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("selfupdate: build download request: %w", err)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("selfupdate: download artifact: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("selfupdate: download returned HTTP %d", resp.StatusCode)
	}

	cleanDest := filepath.Clean(destPath)
	dir := filepath.Dir(cleanDest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("selfupdate: create download dir: %w", err)
	}

	tmpPath, f, err := createTempFileInDir(dir, "."+filepath.Base(cleanDest)+".dl.", 0o600)
	if err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("selfupdate: write download: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("selfupdate: sync download: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("selfupdate: close download: %w", err)
	}

	actual := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) != 1 {
		return "", fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, expected, actual)
	}

	if err := os.Rename(tmpPath, cleanDest); err != nil {
		return "", fmt.Errorf("selfupdate: move verified download: %w", err)
	}
	cleanup = false
	return actual, nil
}

// ExtractBinary extracts the executable named appName (or appName.exe) from a
// .tar.gz/.tgz or .zip archive into destPath with mode 0755.
func ExtractBinary(archivePath, appName, destPath string) error {
	targetName := binaryFileName(appName)
	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		return extractFromTarGz(archivePath, targetName, destPath)
	case strings.HasSuffix(lower, ".zip"):
		return extractFromZip(archivePath, targetName, destPath)
	default:
		return copyFileAtomic(archivePath, destPath, 0o755)
	}
}

// VerifyBinarySmoke runs "<binaryPath> --version" under a bounded timeout and
// verifies exit code 0, non-empty output, and (when expectedVersion != "") that
// the normalized version appears in stdout/stderr before allowing cutover.
func VerifyBinarySmoke(ctx context.Context, binaryPath, expectedVersion string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultSmokeTimeout)
		defer cancel()
	}

	cmd := exec.CommandContext(ctx, binaryPath, "--version")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return strings.TrimSpace(buf.String()), fmt.Errorf("%w: %v", ErrSmokeFailed, err)
	}

	out := strings.TrimSpace(buf.String())
	if out == "" {
		return "", fmt.Errorf("%w: empty --version output", ErrSmokeFailed)
	}

	want := NormalizeVersion(expectedVersion)
	if want != "" {
		bare := strings.TrimPrefix(want, "v")
		if !strings.Contains(out, want) && !strings.Contains(out, bare) {
			return out, fmt.Errorf("%w: output %q does not contain expected version %q", ErrSmokeFailed, out, want)
		}
	}
	return out, nil
}

// NormalizeVersion strips any "<product>/" prefix from a tag and ensures a
// leading "v" for valid semver strings.
func NormalizeVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = strings.TrimSpace(s[idx+1:])
	}
	if s == "" {
		return ""
	}
	if _, err := parseSemver(s); err == nil {
		if !strings.HasPrefix(s, "v") && !strings.HasPrefix(s, "V") {
			return "v" + s
		}
		return "v" + s[1:]
	}
	return s
}

// IsDevVersion reports whether v represents a local, dirty, or non-release build.
func IsDevVersion(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" || s == "dev" || s == "devel" || s == "unknown" || s == "snapshot" || s == "local" {
		return true
	}
	if strings.Contains(s, "-dirty") || strings.Contains(s, "+dirty") || strings.Contains(s, "-dev") {
		return true
	}
	_, err := parseSemver(NormalizeVersion(s))
	return err != nil
}

type semver struct {
	major int
	minor int
	patch int
	pre   []string
}

func parseSemver(raw string) (semver, error) {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if plus := strings.IndexByte(s, '+'); plus >= 0 {
		s = s[:plus]
	}
	var pre []string
	if dash := strings.IndexByte(s, '-'); dash >= 0 {
		prePart := s[dash+1:]
		if prePart == "" {
			return semver{}, fmt.Errorf("invalid prerelease in %q", raw)
		}
		pre = strings.Split(prePart, ".")
		s = s[:dash]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return semver{}, fmt.Errorf("invalid semver %q", raw)
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil || maj < 0 {
		return semver{}, fmt.Errorf("invalid major version in %q", raw)
	}
	min, err := strconv.Atoi(parts[1])
	if err != nil || min < 0 {
		return semver{}, fmt.Errorf("invalid minor version in %q", raw)
	}
	pat, err := strconv.Atoi(parts[2])
	if err != nil || pat < 0 {
		return semver{}, fmt.Errorf("invalid patch version in %q", raw)
	}
	return semver{major: maj, minor: min, patch: pat, pre: pre}, nil
}

// CompareVersions compares two semantic versions (accepting tags like "scaena/v0.3.3").
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareVersions(a, b string) (int, error) {
	sa, err := parseSemver(a)
	if err != nil {
		return 0, err
	}
	sb, err := parseSemver(b)
	if err != nil {
		return 0, err
	}
	if sa.major != sb.major {
		return cmpInt(sa.major, sb.major), nil
	}
	if sa.minor != sb.minor {
		return cmpInt(sa.minor, sb.minor), nil
	}
	if sa.patch != sb.patch {
		return cmpInt(sa.patch, sb.patch), nil
	}
	switch {
	case len(sa.pre) == 0 && len(sb.pre) == 0:
		return 0, nil
	case len(sa.pre) == 0:
		return 1, nil
	case len(sb.pre) == 0:
		return -1, nil
	}
	n := len(sa.pre)
	if len(sb.pre) < n {
		n = len(sb.pre)
	}
	for i := 0; i < n; i++ {
		if sa.pre[i] == sb.pre[i] {
			continue
		}
		ai, aErr := strconv.Atoi(sa.pre[i])
		bi, bErr := strconv.Atoi(sb.pre[i])
		switch {
		case aErr == nil && bErr == nil:
			return cmpInt(ai, bi), nil
		case aErr == nil:
			return -1, nil
		case bErr == nil:
			return 1, nil
		default:
			if sa.pre[i] < sb.pre[i] {
				return -1, nil
			}
			return 1, nil
		}
	}
	return cmpInt(len(sa.pre), len(sb.pre)), nil
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func findCatalogProduct(cat *Catalog, app string) *CatalogProduct {
	target := strings.ToLower(strings.TrimSpace(app))
	for i := range cat.Products {
		if strings.ToLower(strings.TrimSpace(cat.Products[i].Name)) == target {
			return &cat.Products[i]
		}
	}
	return nil
}

func selectLatestRelease(prod *CatalogProduct, includePrerelease bool) *CatalogRelease {
	if prod == nil || len(prod.Releases) == 0 {
		return nil
	}
	if !includePrerelease && strings.TrimSpace(prod.Latest) != "" {
		for i := range prod.Releases {
			r := &prod.Releases[i]
			if r.Tag == prod.Latest && !r.Prerelease {
				return r
			}
		}
	}
	var best *CatalogRelease
	for i := range prod.Releases {
		r := &prod.Releases[i]
		if r.Prerelease && !includePrerelease {
			continue
		}
		if best == nil {
			best = r
			continue
		}
		rv := r.Version
		if rv == "" {
			rv = r.Tag
		}
		bv := best.Version
		if bv == "" {
			bv = best.Tag
		}
		if cmp, err := CompareVersions(rv, bv); err == nil && cmp > 0 {
			best = r
		}
	}
	return best
}

func osMatchTokens(osName string) []string {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "linux":
		return []string{"_linux_", "-linux-", "_linux.", "-linux."}
	case "darwin", "macos":
		return []string{"_darwin_", "-darwin-", "_macos_", "-macos-"}
	case "windows":
		return []string{"_windows_", "-windows-"}
	default:
		return nil
	}
}

func archMatchTokens(archName string) []string {
	switch strings.ToLower(strings.TrimSpace(archName)) {
	case "amd64", "x86_64":
		return []string{"_amd64.", "-amd64.", "_x86_64.", "-x86_64."}
	case "arm64", "aarch64":
		return []string{"_arm64.", "-arm64.", "_aarch64.", "-aarch64."}
	default:
		return nil
	}
}

func isIgnoredAsset(lower string) bool {
	if strings.HasSuffix(lower, ".spdx.json") || strings.HasSuffix(lower, ".sbom.json") ||
		strings.HasSuffix(lower, ".sig") || strings.HasSuffix(lower, ".pem") ||
		strings.HasSuffix(lower, ".deb") || strings.HasSuffix(lower, ".rpm") ||
		strings.HasSuffix(lower, ".apk") || strings.HasSuffix(lower, ".json") {
		return true
	}
	if strings.Contains(lower, "_source.") || strings.Contains(lower, "-installer_") ||
		strings.Contains(lower, "-skills_") {
		return true
	}
	return false
}

func hasSupportedArchiveExt(lower string) bool {
	return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".zip")
}

func containsAnyToken(s string, tokens []string) bool {
	for _, tok := range tokens {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

func hasAssetNamed(assets []string, target string) bool {
	for _, a := range assets {
		if strings.EqualFold(strings.TrimSpace(a), target) {
			return true
		}
	}
	return false
}

func buildAssetDownloadURL(downloadBaseURL, distRepo, tag, assetName string) string {
	if assetName == "" || tag == "" {
		return ""
	}
	if downloadBaseURL != "" {
		return fmt.Sprintf("%s/%s/%s", downloadBaseURL, tag, assetName)
	}
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", distRepo, tag, assetName)
}

func normalizeSHA256(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.TrimPrefix(s, "sha256:")
}

func resolveStatePath(opts CheckOptions) string {
	if strings.TrimSpace(opts.StatePath) != "" {
		return opts.StatePath
	}
	return StatePath(opts.HomeDir, opts.App)
}

func isTruthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

func isTerminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func binaryFileName(app string) string {
	name := strings.TrimSpace(app)
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		return name + ".exe"
	}
	return name
}

func extractFromTarGz(archivePath, targetBase, destPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("selfupdate: open gzip: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("selfupdate: read tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := filepath.Clean(hdr.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			continue
		}
		if filepath.Base(clean) != targetBase {
			continue
		}
		return writeStreamAtomic(destPath, io.LimitReader(tr, maxExtractBinBytes), 0o755, 0o755)
	}
	return fmt.Errorf("selfupdate: binary %q not found in %s", targetBase, filepath.Base(archivePath))
}

func extractFromZip(archivePath, targetBase, destPath string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("selfupdate: open zip: %w", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := filepath.Clean(f.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			continue
		}
		if filepath.Base(clean) != targetBase {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		writeErr := writeStreamAtomic(destPath, io.LimitReader(rc, maxExtractBinBytes), 0o755, 0o755)
		_ = rc.Close()
		return writeErr
	}
	return fmt.Errorf("selfupdate: binary %q not found in %s", targetBase, filepath.Base(archivePath))
}

func writeFileAtomic(path string, content []byte, fileMode, dirMode os.FileMode) error {
	return writeStreamAtomic(path, bytes.NewReader(content), fileMode, dirMode)
}

func copyFileAtomic(srcPath, destPath string, fileMode os.FileMode) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeStreamAtomic(destPath, in, fileMode, 0o755)
}

func writeStreamAtomic(destPath string, r io.Reader, fileMode, dirMode os.FileMode) error {
	cleanDest := filepath.Clean(destPath)
	dir := filepath.Dir(cleanDest)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("selfupdate: create dir %s: %w", dir, err)
	}

	tmpPath, f, err := createTempFileInDir(dir, "."+filepath.Base(cleanDest)+".tmp.", fileMode)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := f.Chmod(fileMode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, cleanDest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func createTempFileInDir(dir, prefix string, perm os.FileMode) (string, *os.File, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", nil, err
	}
	tmpPath := filepath.Join(dir, prefix+hex.EncodeToString(suffix[:]))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return "", nil, err
	}
	return tmpPath, f, nil
}
