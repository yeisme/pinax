package embeddeddocs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	// SourceEmbedded indicates a document loaded from the binary's embedded filesystem.
	SourceEmbedded = "embedded"
	// SourceOverride indicates a document loaded from the local hot-override directory.
	SourceOverride = "override"

	defaultAppName     = "app"
	defaultCategory    = "general"
	defaultSearchLimit = 5
	maxOverrideBytes   = 512 * 1024 // 512 KiB safety cap per override markdown file
)

var (
	docIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	appSchemePattern = regexp.MustCompile(`^[a-z][a-z0-9+.-]*$`)
	reservedDocIDs   = map[string]struct{}{
		"index":  {},
		"list":   {},
		"search": {},
	}
	preferredCategoryOrder = map[string]int{
		"getting-started": 10,
		"quickstart":      10,
		"guides":          20,
		"workflows":       25,
		"mcp":             30,
		"security":        35,
		"auth":            35,
		"operations":      40,
		"reference":       50,
		"troubleshooting": 60,
		"general":         90,
	}
)

// Doc represents a single built-in or locally overridden Markdown document.
type Doc struct {
	ID              string   `yaml:"id" json:"id"`
	Title           string   `yaml:"title" json:"title"`
	Summary         string   `yaml:"summary" json:"summary"`
	Keywords        []string `yaml:"keywords" json:"keywords,omitempty"`
	Category        string   `yaml:"category" json:"category,omitempty"`
	RelatedCommands []string `yaml:"related_commands" json:"related_commands,omitempty"`
	ErrorCodes      []string `yaml:"error_codes" json:"error_codes,omitempty"`
	Order           int      `yaml:"order" json:"order,omitempty"`

	URI     string `yaml:"-" json:"uri"`
	Command string `yaml:"-" json:"command"`
	Source  string `yaml:"-" json:"source"`
	SHA256  string `yaml:"-" json:"sha256"`
	Body    string `yaml:"-" json:"body,omitempty"`
	Raw     string `yaml:"-" json:"-"`
}

// Ref returns a concise structured DocRef suitable for error recovery, Next hints, and MCP pointers.
func (d Doc) Ref() DocRef {
	return DocRef{
		ID:      d.ID,
		URI:     d.URI,
		Command: d.Command,
		Title:   d.Title,
		Summary: d.Summary,
	}
}

// SummaryOnly returns a low-token copy of Doc with Body and Raw omitted.
func (d Doc) SummaryOnly() Doc {
	cp := d
	cp.Body = ""
	cp.Raw = ""
	return cp
}

// DocRef is the lightweight structured reference returned by ForError, ForCommand, and Search.
type DocRef struct {
	ID      string `json:"id"`
	URI     string `json:"uri"`
	Command string `json:"command"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// CategoryGroup groups sorted document summaries under a category heading.
type CategoryGroup struct {
	Category string `json:"category"`
	Docs     []Doc  `json:"docs"`
}

// SearchResult is a ranked search match returned by Store.Search.
type SearchResult struct {
	Doc           DocRef   `json:"doc"`
	Category      string   `json:"category,omitempty"`
	Score         int      `json:"score"`
	MatchedFields []string `json:"matched_fields,omitempty"`
	Snippet       string   `json:"snippet,omitempty"`
}

// OverrideWarning records a non-fatal, redacted issue encountered while loading a local override file.
type OverrideWarning struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

type frontmatter struct {
	ID              string   `yaml:"id"`
	Title           string   `yaml:"title"`
	Summary         string   `yaml:"summary"`
	Keywords        []string `yaml:"keywords"`
	Category        string   `yaml:"category"`
	RelatedCommands []string `yaml:"related_commands"`
	ErrorCodes      []string `yaml:"error_codes"`
	Order           int      `yaml:"order"`
}

type storeConfig struct {
	appName            string
	cliName            string
	overrideDir        string
	useDefaultOverride bool
	defaultSearchLimit int
	onOverrideError    func(file string, err error)
}

// Option customizes NewStore behavior.
type Option func(*storeConfig)

// WithAppName sets the application URI scheme name (used in "<app>://docs/<id>").
// Unless WithCLIName is also supplied, it also sets the CLI command prefix.
func WithAppName(name string) Option {
	return func(c *storeConfig) {
		c.appName = strings.ToLower(strings.TrimSpace(name))
	}
}

// WithCLIName sets the CLI binary name used in DocRef.Command ("<cli> docs <id>").
func WithCLIName(name string) Option {
	return func(c *storeConfig) {
		c.cliName = strings.TrimSpace(name)
	}
}

// WithOverrideDir sets an optional local directory whose *.md files override embedded docs.
func WithOverrideDir(dir string) Option {
	return func(c *storeConfig) {
		c.overrideDir = strings.TrimSpace(dir)
		c.useDefaultOverride = false
	}
}

// WithDefaultOverrideDir enables hot overrides from DefaultOverrideDir(appName) ("~/.<app>/docs").
func WithDefaultOverrideDir() Option {
	return func(c *storeConfig) {
		c.useDefaultOverride = true
	}
}

// WithOnOverrideError registers a callback invoked when a local override file is malformed or unreadable.
// The Store always preserves embedded baseline docs and never crashes on invalid override files.
func WithOnOverrideError(fn func(file string, err error)) Option {
	return func(c *storeConfig) {
		c.onOverrideError = fn
	}
}

// WithDefaultSearchLimit sets the default maximum number of results returned by Search.
func WithDefaultSearchLimit(limit int) Option {
	return func(c *storeConfig) {
		if limit > 0 {
			c.defaultSearchLimit = limit
		}
	}
}

// DefaultOverrideDir returns the canonical per-app local override directory ("~/.<app>/docs").
func DefaultOverrideDir(appName string) string {
	app := strings.ToLower(strings.TrimSpace(appName))
	if app == "" {
		app = defaultAppName
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, "."+app, "docs")
}

type storeSnapshot struct {
	docs        map[string]Doc
	ordered     []Doc
	warnings    []OverrideWarning
	fingerprint string
}

// Store provides lock-free reads, bilingual weighted search, error/command routing,
// and safe local hot-override reloading over embedded Markdown documentation.
type Store struct {
	appName            string
	cliName            string
	overrideDir        string
	defaultSearchLimit int
	onOverrideError    func(file string, err error)

	baseline map[string]Doc
	reloadMu sync.Mutex
	snap     atomic.Pointer[storeSnapshot]
}

// NewStore loads embedded Markdown docs with YAML frontmatter from embedFS and applies
// any valid local overrides from the configured override directory.
func NewStore(embedFS fs.FS, opts ...Option) (*Store, error) {
	cfg := storeConfig{
		appName:            defaultAppName,
		defaultSearchLimit: defaultSearchLimit,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.appName == "" {
		cfg.appName = defaultAppName
	}
	if !appSchemePattern.MatchString(cfg.appName) {
		return nil, fmt.Errorf("embeddeddocs: invalid app name %q (must match %s)", cfg.appName, appSchemePattern.String())
	}
	if cfg.cliName == "" {
		cfg.cliName = cfg.appName
	}
	if cfg.useDefaultOverride {
		cfg.overrideDir = DefaultOverrideDir(cfg.appName)
	}

	baseline := make(map[string]Doc)
	if embedFS != nil {
		err := fs.WalkDir(embedFS, ".", func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
				return nil
			}
			raw, err := fs.ReadFile(embedFS, p)
			if err != nil {
				return fmt.Errorf("read %s: %w", p, err)
			}
			doc, err := parseDoc(path.Base(p), raw, cfg.appName, cfg.cliName, SourceEmbedded)
			if err != nil {
				return fmt.Errorf("parse embedded doc %s: %w", p, err)
			}
			if _, exists := baseline[doc.ID]; exists {
				return fmt.Errorf("duplicate embedded doc id %q (from %s)", doc.ID, p)
			}
			baseline[doc.ID] = doc
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("embeddeddocs: load embedded fs: %w", err)
		}
	}

	s := &Store{
		appName:            cfg.appName,
		cliName:            cfg.cliName,
		overrideDir:        cfg.overrideDir,
		defaultSearchLimit: cfg.defaultSearchLimit,
		onOverrideError:    cfg.onOverrideError,
		baseline:           baseline,
	}
	s.snap.Store(buildSnapshot(baseline, nil, ""))

	// Perform initial override load without failing store creation on malformed local files.
	_ = s.Reload()
	return s, nil
}

// AppName returns the normalized URI scheme name ("<app>://docs/<id>").
func (s *Store) AppName() string { return s.appName }

// CLIName returns the CLI command prefix ("<cli> docs <id>").
func (s *Store) CLIName() string { return s.cliName }

// OverrideDir returns the configured local override directory, or "" if disabled.
func (s *Store) OverrideDir() string { return s.overrideDir }

// Reload re-reads the configured override directory and atomically swaps the active snapshot.
// Invalid or unreadable override files never crash Reload or drop embedded baseline documents;
// instead they fall back to the embedded baseline and record a redacted OverrideWarning.
func (s *Store) Reload() error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	merged := make(map[string]Doc, len(s.baseline))
	for id, doc := range s.baseline {
		merged[id] = doc
	}

	if s.overrideDir == "" {
		s.snap.Store(buildSnapshot(merged, nil, ""))
		return nil
	}

	entries, err := os.ReadDir(s.overrideDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.snap.Store(buildSnapshot(merged, nil, ""))
			return nil
		}
		warn := OverrideWarning{File: filepath.Base(s.overrideDir), Reason: "override directory unreadable"}
		s.notifyOverrideError(s.overrideDir, err)
		s.snap.Store(buildSnapshot(merged, []OverrideWarning{warn}, ""))
		return nil
	}

	root, err := os.OpenRoot(s.overrideDir)
	if err != nil {
		warn := OverrideWarning{File: filepath.Base(s.overrideDir), Reason: "override directory inaccessible"}
		s.notifyOverrideError(s.overrideDir, err)
		s.snap.Store(buildSnapshot(merged, []OverrideWarning{warn}, ""))
		return nil
	}
	defer root.Close()

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	var warnings []OverrideWarning
	fpHash := sha256.New()

	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || entry.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".md") {
			continue
		}
		if !filepath.IsLocal(name) {
			warnings = append(warnings, OverrideWarning{File: name, Reason: "unsafe filename"})
			s.notifyOverrideError(name, fmt.Errorf("unsafe override filename %q", name))
			continue
		}

		info, statErr := root.Stat(name)
		if statErr != nil {
			warnings = append(warnings, OverrideWarning{File: name, Reason: "unreadable override file"})
			s.notifyOverrideError(name, statErr)
			continue
		}
		if !info.Mode().IsRegular() {
			warnings = append(warnings, OverrideWarning{File: name, Reason: "override entry is not a regular file"})
			s.notifyOverrideError(name, fmt.Errorf("override %q is not a regular file", name))
			continue
		}
		if info.Size() > maxOverrideBytes {
			warnings = append(warnings, OverrideWarning{File: name, Reason: "override file exceeds size limit"})
			s.notifyOverrideError(name, fmt.Errorf("override %q exceeds %d bytes", name, maxOverrideBytes))
			continue
		}

		raw, readErr := root.ReadFile(name)
		if readErr != nil {
			warnings = append(warnings, OverrideWarning{File: name, Reason: "failed to read override file"})
			s.notifyOverrideError(name, readErr)
			continue
		}
		if !utf8.Valid(raw) {
			warnings = append(warnings, OverrideWarning{File: name, Reason: "invalid UTF-8 encoding"})
			s.notifyOverrideError(name, fmt.Errorf("override %q is not valid UTF-8", name))
			continue
		}

		sum := sha256.Sum256(raw)
		fmt.Fprintf(fpHash, "%s:%x\n", name, sum)

		doc, parseErr := parseDoc(name, raw, s.appName, s.cliName, SourceOverride)
		if parseErr != nil {
			warnings = append(warnings, OverrideWarning{File: name, Reason: sanitizeParseReason(parseErr)})
			s.notifyOverrideError(name, parseErr)
			continue
		}

		// Preserve baseline routing metadata when an override file omits optional frontmatter fields.
		if base, hasBase := s.baseline[doc.ID]; hasBase {
			if doc.Category == defaultCategory && base.Category != "" && !hasExplicitCategory(raw) {
				doc.Category = base.Category
			}
			if len(doc.Keywords) == 0 && len(base.Keywords) > 0 {
				doc.Keywords = append([]string(nil), base.Keywords...)
			}
			if len(doc.RelatedCommands) == 0 && len(base.RelatedCommands) > 0 {
				doc.RelatedCommands = append([]string(nil), base.RelatedCommands...)
			}
			if len(doc.ErrorCodes) == 0 && len(base.ErrorCodes) > 0 {
				doc.ErrorCodes = append([]string(nil), base.ErrorCodes...)
			}
			if doc.Order == 0 && base.Order != 0 {
				doc.Order = base.Order
			}
		}

		merged[doc.ID] = doc
	}

	fingerprint := hex.EncodeToString(fpHash.Sum(nil))
	s.snap.Store(buildSnapshot(merged, warnings, fingerprint))
	return nil
}

// Watch polls the override directory at the given interval (defaulting to 200ms) and reloads
// atomically whenever files are added, modified, or removed. It stops when ctx is cancelled.
func (s *Store) Watch(ctx context.Context, interval time.Duration) error {
	if s.overrideDir == "" {
		<-ctx.Done()
		return ctx.Err()
	}
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	lastStatSig := s.dirStatSignature()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			sig := s.dirStatSignature()
			if sig != lastStatSig {
				lastStatSig = sig
				_ = s.Reload()
			}
		}
	}
}

func (s *Store) dirStatSignature() string {
	if s.overrideDir == "" {
		return ""
	}
	entries, err := os.ReadDir(s.overrideDir)
	if err != nil {
		return "err:" + err.Error()
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var b strings.Builder
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || entry.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".md") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			fmt.Fprintf(&b, "%s:err\n", name)
			continue
		}
		fmt.Fprintf(&b, "%s:%d:%d\n", name, info.Size(), info.ModTime().UnixNano())
	}
	return b.String()
}

func (s *Store) notifyOverrideError(file string, err error) {
	if s.onOverrideError != nil {
		s.onOverrideError(file, err)
	}
}

// Warnings returns redacted warnings recorded during the latest override reload.
func (s *Store) Warnings() []OverrideWarning {
	snap := s.snap.Load()
	if snap == nil || len(snap.warnings) == 0 {
		return nil
	}
	out := make([]OverrideWarning, len(snap.warnings))
	copy(out, snap.warnings)
	return out
}

// List returns sorted low-token document summaries (without Body/Raw).
func (s *Store) List() []Doc {
	snap := s.snap.Load()
	if snap == nil || len(snap.ordered) == 0 {
		return nil
	}
	out := make([]Doc, 0, len(snap.ordered))
	for _, doc := range snap.ordered {
		out = append(out, doc.SummaryOnly())
	}
	return out
}

// Categories returns sorted document summaries grouped by category.
func (s *Store) Categories() []CategoryGroup {
	docs := s.List()
	if len(docs) == 0 {
		return nil
	}
	byCat := make(map[string][]Doc)
	var catNames []string
	for _, d := range docs {
		cat := d.Category
		if cat == "" {
			cat = defaultCategory
		}
		if _, exists := byCat[cat]; !exists {
			catNames = append(catNames, cat)
		}
		byCat[cat] = append(byCat[cat], d)
	}
	sort.Slice(catNames, func(i, j int) bool {
		oi, oki := preferredCategoryOrder[strings.ToLower(catNames[i])]
		oj, okj := preferredCategoryOrder[strings.ToLower(catNames[j])]
		if oki && okj && oi != oj {
			return oi < oj
		}
		if oki != okj {
			return oki
		}
		return catNames[i] < catNames[j]
	})

	groups := make([]CategoryGroup, 0, len(catNames))
	for _, cat := range catNames {
		groups = append(groups, CategoryGroup{
			Category: cat,
			Docs:     byCat[cat],
		})
	}
	return groups
}

// Get returns a full document by ID.
func (s *Store) Get(id string) (Doc, bool) {
	snap := s.snap.Load()
	if snap == nil {
		return Doc{}, false
	}
	norm := strings.ToLower(strings.TrimSpace(id))
	if norm == "" {
		return Doc{}, false
	}
	doc, ok := snap.docs[norm]
	return doc, ok
}

// ForError resolves a structured error code to the matching document reference.
// Exact matches (case-insensitive) take precedence over wildcard prefix matches (e.g. "HANDOFF_*").
func (s *Store) ForError(code string) (DocRef, bool) {
	snap := s.snap.Load()
	if snap == nil {
		return DocRef{}, false
	}
	target := strings.ToUpper(strings.TrimSpace(code))
	if target == "" {
		return DocRef{}, false
	}

	var prefixMatch *Doc
	bestPrefixLen := -1
	for i := range snap.ordered {
		doc := &snap.ordered[i]
		for _, ec := range doc.ErrorCodes {
			norm := strings.ToUpper(strings.TrimSpace(ec))
			if norm == "" {
				continue
			}
			if norm == target {
				return doc.Ref(), true
			}
			if strings.HasSuffix(norm, "*") {
				prefix := strings.TrimSuffix(norm, "*")
				if strings.HasPrefix(target, prefix) && len(prefix) > bestPrefixLen {
					bestPrefixLen = len(prefix)
					prefixMatch = doc
				}
			}
		}
	}
	if prefixMatch != nil {
		return prefixMatch.Ref(), true
	}
	return DocRef{}, false
}

// ForCommand resolves a CLI command path (e.g. "mcp doctor", "anatomia mcp doctor", or "mcp.doctor")
// to the most specific matching document reference.
func (s *Store) ForCommand(cmdPath string) (DocRef, bool) {
	snap := s.snap.Load()
	if snap == nil {
		return DocRef{}, false
	}
	target := normalizeCommandPath(cmdPath, s.appName, s.cliName)
	if target == "" {
		return DocRef{}, false
	}

	var bestPrefix *Doc
	bestPrefixLen := -1
	for i := range snap.ordered {
		doc := &snap.ordered[i]
		for _, rc := range doc.RelatedCommands {
			norm := normalizeCommandPath(rc, s.appName, s.cliName)
			if norm == "" {
				continue
			}
			if norm == target {
				return doc.Ref(), true
			}
			if strings.HasPrefix(target, norm+" ") && len(norm) > bestPrefixLen {
				bestPrefixLen = len(norm)
				bestPrefix = doc
			}
		}
	}
	if bestPrefix != nil {
		return bestPrefix.Ref(), true
	}
	return DocRef{}, false
}

// Search executes a bilingual Chinese/English weighted search and returns up to the default limit (5).
// Ranking strictly weights: title > keywords > related_commands > summary > body snippet.
func (s *Store) Search(query string) []SearchResult {
	return s.SearchTop(query, s.defaultSearchLimit)
}

// SearchTop executes a bilingual Chinese/English weighted search returning up to limit matches.
func (s *Store) SearchTop(query string, limit int) []SearchResult {
	snap := s.snap.Load()
	if snap == nil {
		return nil
	}
	normQuery := strings.ToLower(strings.TrimSpace(query))
	if normQuery == "" {
		return nil
	}
	if limit <= 0 {
		limit = s.defaultSearchLimit
	}

	primaryTerms, cjkBigrams := tokenizeQuery(normQuery)
	if len(primaryTerms) == 0 && len(cjkBigrams) == 0 {
		return nil
	}

	results := make([]SearchResult, 0, len(snap.ordered))
	for _, doc := range snap.ordered {
		score, fields := scoreDoc(doc, normQuery, primaryTerms, cjkBigrams)
		if score <= 0 {
			continue
		}
		snippet := extractSnippet(doc.Body, doc.Summary, normQuery, primaryTerms, cjkBigrams, 140)
		results = append(results, SearchResult{
			Doc:           doc.Ref(),
			Category:      doc.Category,
			Score:         score,
			MatchedFields: fields,
			Snippet:       snippet,
		})
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return results[i].Doc.ID < results[j].Doc.ID
	})

	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

// IndexMarkdown renders a deterministic Markdown index suitable for "<app>://docs/index".
func (s *Store) IndexMarkdown() string {
	groups := s.Categories()
	var b strings.Builder
	fmt.Fprintf(&b, "# %s Built-in Documentation Index\n\n", s.appName)
	fmt.Fprintf(&b, "- CLI browse: `%s docs`\n", s.cliName)
	fmt.Fprintf(&b, "- CLI search: `%s docs search \"<query>\"`\n", s.cliName)
	fmt.Fprintf(&b, "- Resource URI pattern: `%s://docs/<id>`\n\n", s.appName)

	if len(groups) == 0 {
		b.WriteString("No documentation topics are currently loaded.\n")
		return b.String()
	}

	for _, g := range groups {
		fmt.Fprintf(&b, "## %s\n\n", g.Category)
		for _, d := range g.Docs {
			fmt.Fprintf(&b, "- **`%s`** — %s\n", d.ID, d.Title)
			if d.Summary != "" {
				fmt.Fprintf(&b, "  - Summary: %s\n", d.Summary)
			}
			fmt.Fprintf(&b, "  - URI: `%s` | CLI: `%s`\n", d.URI, d.Command)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func buildSnapshot(docs map[string]Doc, warnings []OverrideWarning, fingerprint string) *storeSnapshot {
	ordered := make([]Doc, 0, len(docs))
	for _, doc := range docs {
		ordered = append(ordered, doc)
	}
	sort.Slice(ordered, func(i, j int) bool {
		ci := preferredOrder(ordered[i].Category)
		cj := preferredOrder(ordered[j].Category)
		if ci != cj {
			return ci < cj
		}
		if ordered[i].Category != ordered[j].Category {
			return ordered[i].Category < ordered[j].Category
		}
		if ordered[i].Order != ordered[j].Order {
			if ordered[i].Order == 0 {
				return false
			}
			if ordered[j].Order == 0 {
				return true
			}
			return ordered[i].Order < ordered[j].Order
		}
		return ordered[i].ID < ordered[j].ID
	})
	return &storeSnapshot{
		docs:        docs,
		ordered:     ordered,
		warnings:    warnings,
		fingerprint: fingerprint,
	}
}

func preferredOrder(category string) int {
	if o, ok := preferredCategoryOrder[strings.ToLower(strings.TrimSpace(category))]; ok {
		return o
	}
	return 80
}

func parseDoc(filename string, rawBytes []byte, appName, cliName, source string) (Doc, error) {
	raw := strings.TrimPrefix(string(rawBytes), "\xef\xbb\xbf")
	if strings.TrimSpace(raw) == "" {
		return Doc{}, fmt.Errorf("empty markdown document")
	}

	fm, body, err := splitFrontmatter(raw)
	if err != nil {
		return Doc{}, err
	}

	id := strings.ToLower(strings.TrimSpace(fm.ID))
	if id == "" {
		base := strings.TrimSuffix(filename, path.Ext(filename))
		id = strings.ToLower(strings.TrimSpace(base))
	}
	if !docIDPattern.MatchString(id) {
		return Doc{}, fmt.Errorf("invalid doc id %q (must match %s)", id, docIDPattern.String())
	}
	if _, reserved := reservedDocIDs[id]; reserved {
		return Doc{}, fmt.Errorf("reserved doc id %q", id)
	}

	cleanBody := strings.TrimLeft(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	title := strings.TrimSpace(fm.Title)
	if title == "" {
		title = extractFirstHeading(cleanBody)
	}
	if title == "" {
		title = id
	}

	summary := strings.TrimSpace(fm.Summary)
	if summary == "" {
		summary = extractFirstParagraph(cleanBody, 160)
	}

	category := strings.TrimSpace(fm.Category)
	if category == "" {
		category = defaultCategory
	}

	sum := sha256.Sum256(rawBytes)
	return Doc{
		ID:              id,
		Title:           title,
		Summary:         summary,
		Keywords:        cleanStringList(fm.Keywords),
		Category:        category,
		RelatedCommands: cleanStringList(fm.RelatedCommands),
		ErrorCodes:      cleanStringList(fm.ErrorCodes),
		Order:           fm.Order,
		URI:             fmt.Sprintf("%s://docs/%s", appName, id),
		Command:         fmt.Sprintf("%s docs %s", cliName, id),
		Source:          source,
		SHA256:          hex.EncodeToString(sum[:]),
		Body:            cleanBody,
		Raw:             raw,
	}, nil
}

func splitFrontmatter(md string) (frontmatter, string, error) {
	line, rest, hasNewline := strings.Cut(md, "\n")
	if strings.TrimRight(line, " \t\r") != "---" {
		return frontmatter{}, md, nil
	}
	if !hasNewline {
		return frontmatter{}, "", fmt.Errorf("unterminated YAML frontmatter")
	}

	var header strings.Builder
	for {
		var found bool
		line, rest, found = strings.Cut(rest, "\n")
		trimmed := strings.TrimRight(line, " \t\r")
		if trimmed == "---" || trimmed == "..." {
			var fm frontmatter
			if strings.TrimSpace(header.String()) != "" {
				if err := yaml.Unmarshal([]byte(header.String()), &fm); err != nil {
					return frontmatter{}, "", fmt.Errorf("invalid YAML frontmatter: %w", err)
				}
			}
			return fm, rest, nil
		}
		header.WriteString(line)
		header.WriteByte('\n')
		if !found {
			return frontmatter{}, "", fmt.Errorf("unterminated YAML frontmatter")
		}
	}
}

func hasExplicitCategory(rawBytes []byte) bool {
	fm, _, err := splitFrontmatter(strings.TrimPrefix(string(rawBytes), "\xef\xbb\xbf"))
	return err == nil && strings.TrimSpace(fm.Category) != ""
}

func sanitizeParseReason(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unterminated YAML frontmatter"):
		return "unterminated YAML frontmatter"
	case strings.Contains(msg, "invalid YAML frontmatter"):
		return "invalid YAML frontmatter"
	case strings.Contains(msg, "invalid doc id"):
		return "invalid doc id"
	case strings.Contains(msg, "reserved doc id"):
		return "reserved doc id"
	case strings.Contains(msg, "empty markdown"):
		return "empty markdown document"
	default:
		return "invalid markdown override"
	}
}

func extractFirstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(t, "# "))
		}
	}
	return ""
}

func extractFirstParagraph(body string, maxRunes int) string {
	inCodeBlock := false
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") {
			inCodeBlock = !inCodeBlock
			continue
		}
		if inCodeBlock || t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "---") {
			continue
		}
		t = strings.TrimLeft(t, "-*> ")
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		return truncateRunes(t, maxRunes)
	}
	return ""
}

func cleanStringList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		t := strings.TrimSpace(item)
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}
	return out
}

func normalizeCommandPath(raw, appName, cliName string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, ".", " ")
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	appLow := strings.ToLower(strings.TrimSpace(appName))
	cliLow := strings.ToLower(strings.TrimSpace(cliName))
	if len(fields) > 1 && (fields[0] == appLow || fields[0] == cliLow) {
		fields = fields[1:]
	}
	return strings.Join(fields, " ")
}

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func tokenizeQuery(normQuery string) (primary []string, cjkBigrams []string) {
	seenPrimary := make(map[string]struct{})
	seenBigram := make(map[string]struct{})

	addPrimary := func(tok string) {
		tok = strings.Trim(tok, "-_")
		if tok == "" {
			return
		}
		if _, ok := seenPrimary[tok]; ok {
			return
		}
		seenPrimary[tok] = struct{}{}
		primary = append(primary, tok)
	}
	addBigram := func(bg string) {
		if bg == "" {
			return
		}
		if _, ok := seenPrimary[bg]; ok {
			return
		}
		if _, ok := seenBigram[bg]; ok {
			return
		}
		seenBigram[bg] = struct{}{}
		cjkBigrams = append(cjkBigrams, bg)
	}

	var asciiBuf []rune
	var cjkBuf []rune

	flushASCII := func() {
		if len(asciiBuf) == 0 {
			return
		}
		tok := string(asciiBuf)
		asciiBuf = asciiBuf[:0]
		addPrimary(tok)
		if strings.ContainsAny(tok, "-_") {
			parts := strings.FieldsFunc(tok, func(r rune) bool { return r == '-' || r == '_' })
			for _, p := range parts {
				if len(p) >= 2 {
					addPrimary(p)
				}
			}
		}
	}

	flushCJK := func() {
		if len(cjkBuf) == 0 {
			return
		}
		run := append([]rune(nil), cjkBuf...)
		cjkBuf = cjkBuf[:0]
		addPrimary(string(run))
		if len(run) >= 2 {
			for i := 0; i < len(run)-1; i++ {
				addBigram(string(run[i : i+2]))
			}
		}
	}

	for _, r := range normQuery {
		switch {
		case isCJK(r):
			flushASCII()
			cjkBuf = append(cjkBuf, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
			flushCJK()
			asciiBuf = append(asciiBuf, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return primary, cjkBigrams
}

func scoreDoc(doc Doc, normQuery string, primaryTerms, cjkBigrams []string) (int, []string) {
	idLow := strings.ToLower(doc.ID)
	titleLow := strings.ToLower(doc.Title)
	summaryLow := strings.ToLower(doc.Summary)
	bodyLow := strings.ToLower(doc.Body)

	keywordsLow := make([]string, len(doc.Keywords))
	for i, kw := range doc.Keywords {
		keywordsLow[i] = strings.ToLower(kw)
	}
	cmdsLow := make([]string, 0, len(doc.RelatedCommands)+len(doc.ErrorCodes))
	for _, rc := range doc.RelatedCommands {
		cmdsLow = append(cmdsLow, strings.ToLower(rc))
	}
	for _, ec := range doc.ErrorCodes {
		cmdsLow = append(cmdsLow, strings.ToLower(ec))
	}

	score := 0
	matched := make(map[string]bool)

	// 1. Exact / full-query bonuses (strictly preserving title > keywords > related_commands > summary > body).
	if idLow == normQuery {
		score += 150
		matched["id"] = true
	} else if strings.Contains(idLow, normQuery) {
		score += 95
		matched["id"] = true
	}

	titleExact := strings.Contains(titleLow, normQuery)
	if titleExact {
		score += 100
		matched["title"] = true
	}

	kwExact := false
	for _, kw := range keywordsLow {
		if kw == normQuery {
			score += 90
			matched["keywords"] = true
			kwExact = true
			break
		}
		if strings.Contains(kw, normQuery) {
			score += 75
			matched["keywords"] = true
			kwExact = true
			break
		}
	}

	cmdExact := false
	for _, cmd := range cmdsLow {
		if cmd == normQuery || strings.Contains(cmd, normQuery) {
			score += 60
			matched["related_commands"] = true
			cmdExact = true
			break
		}
	}

	if strings.Contains(summaryLow, normQuery) {
		score += 45
		matched["summary"] = true
	}
	if strings.Contains(bodyLow, normQuery) {
		score += 25
		matched["body"] = true
	}

	// 2. Primary token weighted scoring.
	for _, term := range primaryTerms {
		if strings.Contains(idLow, term) {
			score += 45
			matched["id"] = true
		}
		if containsTerm(titleLow, term) {
			if isWholeWord(titleLow, term) {
				score += 40
			} else {
				score += 34
			}
			matched["title"] = true
		}
		if sliceContainsTerm(keywordsLow, term) {
			if sliceHasExact(keywordsLow, term) {
				score += 30
			} else {
				score += 25
			}
			matched["keywords"] = true
		}
		if sliceContainsTerm(cmdsLow, term) {
			if sliceHasExact(cmdsLow, term) {
				score += 22
			} else {
				score += 18
			}
			matched["related_commands"] = true
		}
		if containsTerm(summaryLow, term) {
			score += 15
			matched["summary"] = true
		}
		if containsTerm(bodyLow, term) {
			score += 8
			matched["body"] = true
		}
	}

	// 3. CJK bigram fallback scoring for partial Chinese compound matches.
	for _, bg := range cjkBigrams {
		if !titleExact && strings.Contains(titleLow, bg) {
			score += 14
			matched["title"] = true
		}
		if !kwExact && sliceContainsTerm(keywordsLow, bg) {
			score += 11
			matched["keywords"] = true
		}
		if !cmdExact && sliceContainsTerm(cmdsLow, bg) {
			score += 8
			matched["related_commands"] = true
		}
		if strings.Contains(summaryLow, bg) {
			score += 6
			matched["summary"] = true
		}
		if strings.Contains(bodyLow, bg) {
			score += 3
			matched["body"] = true
		}
	}

	if score == 0 {
		return 0, nil
	}

	fieldOrder := []string{"id", "title", "keywords", "related_commands", "summary", "body"}
	outFields := make([]string, 0, len(matched))
	for _, f := range fieldOrder {
		if matched[f] {
			outFields = append(outFields, f)
		}
	}
	return score, outFields
}

func containsTerm(haystack, term string) bool {
	return term != "" && strings.Contains(haystack, term)
}

func sliceContainsTerm(items []string, term string) bool {
	for _, it := range items {
		if strings.Contains(it, term) {
			return true
		}
	}
	return false
}

func sliceHasExact(items []string, term string) bool {
	for _, it := range items {
		if it == term {
			return true
		}
	}
	return false
}

func isWholeWord(haystack, term string) bool {
	if term == "" {
		return false
	}
	// CJK terms are treated as whole-word matches directly.
	for _, r := range term {
		if isCJK(r) {
			return strings.Contains(haystack, term)
		}
	}
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], term)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(term)
		leftOK := start == 0
		if !leftOK {
			r, _ := utf8.DecodeLastRuneInString(haystack[:start])
			leftOK = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		rightOK := end == len(haystack)
		if !rightOK {
			r, _ := utf8.DecodeRuneInString(haystack[end:])
			rightOK = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
}

func extractSnippet(body, summary, normQuery string, primaryTerms, cjkBigrams []string, maxRunes int) string {
	clean := collapseWhitespace(body)
	if clean == "" {
		return truncateRunes(collapseWhitespace(summary), maxRunes)
	}

	origRunes := []rune(clean)
	lowerRunes := make([]rune, len(origRunes))
	for i, r := range origRunes {
		lowerRunes[i] = unicode.ToLower(r)
	}

	candidates := make([]string, 0, 1+len(primaryTerms)+len(cjkBigrams))
	candidates = append(candidates, normQuery)
	candidates = append(candidates, primaryTerms...)
	candidates = append(candidates, cjkBigrams...)

	matchIdx := -1
	for _, cand := range candidates {
		candRunes := []rune(cand)
		if len(candRunes) == 0 {
			continue
		}
		if idx := indexRunes(lowerRunes, candRunes); idx >= 0 {
			matchIdx = idx
			break
		}
	}

	if matchIdx < 0 {
		if summary != "" {
			return truncateRunes(collapseWhitespace(summary), maxRunes)
		}
		return truncateRunes(clean, maxRunes)
	}

	if len(origRunes) <= maxRunes {
		return clean
	}

	start := matchIdx - maxRunes/3
	if start < 0 {
		start = 0
	}
	end := start + maxRunes
	if end > len(origRunes) {
		end = len(origRunes)
		start = end - maxRunes
		if start < 0 {
			start = 0
		}
	}

	var b strings.Builder
	if start > 0 {
		b.WriteString("...")
	}
	b.WriteString(strings.TrimSpace(string(origRunes[start:end])))
	if end < len(origRunes) {
		b.WriteString("...")
	}
	return b.String()
}

func indexRunes(haystack, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	limit := len(haystack) - len(needle)
	for i := 0; i <= limit; i++ {
		ok := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func collapseWhitespace(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}
