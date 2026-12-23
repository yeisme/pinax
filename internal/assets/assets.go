package assets

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"maps"
	"mime"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/fsutil"
	"github.com/yeisme/pinax/internal/identity"
)

const ManifestSchemaVersion = "pinax.assets.v1"

type (
	Asset        = domain.Asset
	Manifest     = domain.AssetManifest
	Verification = domain.AssetVerification
	VerifyResult = domain.AssetVerifyResult
	AssetLink    = domain.AssetLink
	AddMode      string
)

const (
	AddModeCopy     AddMode = "copy"
	AddModeRegister AddMode = "register"
)

type AddOptions struct {
	Mode        AddMode
	ObjectID    string
	Drivebridge *domain.DrivebridgeAssetRef
}

func Add(root, source string) (Asset, error) {
	return AddWithOptions(root, source, AddOptions{Mode: AddModeCopy})
}

func AddWithOptions(root, source string, opts AddOptions) (Asset, error) {
	mode := opts.Mode
	if mode == "" {
		mode = AddModeCopy
	}
	if mode != AddModeCopy && mode != AddModeRegister {
		return Asset{}, fmt.Errorf("unsupported asset add mode %q", mode)
	}
	manifest, err := Load(root)
	if err != nil {
		return Asset{}, err
	}
	info, err := os.Stat(source)
	if err != nil {
		return Asset{}, err
	}
	if info.IsDir() {
		return Asset{}, fmt.Errorf("asset source is a directory")
	}
	var rel, target string
	if mode == AddModeRegister {
		var inside bool
		if rel, inside, err = vaultRelativePath(root, source); err != nil {
			return Asset{}, err
		}
		if !inside || strings.HasPrefix(rel, ".pinax/") {
			return Asset{}, fmt.Errorf("asset source must be inside vault for register mode")
		}
		target = filepath.Join(root, filepath.FromSlash(rel))
	} else {
		rel = uniqueAssetPath(root, manifest, filepath.ToSlash(filepath.Join("assets", filepath.Base(source))))
		target = filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return Asset{}, err
		}
		if err := fsutil.CopyFile(target, source); err != nil {
			return Asset{}, err
		}
		if info, err = os.Stat(target); err != nil {
			return Asset{}, err
		}
	}
	sha, size, err := hashFile(target)
	if err != nil {
		return Asset{}, err
	}
	width, height, err := detectImageDimensions(target)
	if err != nil {
		return Asset{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var existing Asset
	for _, c := range manifest.Assets {
		if c.Path == rel {
			existing = c
			break
		}
	}
	objectID := strings.TrimSpace(opts.ObjectID)
	if objectID == "" {
		if mode == AddModeRegister && strings.TrimSpace(existing.ObjectID) != "" {
			objectID = existing.ObjectID
		} else if allocated, err := identity.NewObjectID(); err != nil {
			return Asset{}, err
		} else {
			objectID = allocated.String()
		}
	}
	if _, err := identity.ParseObjectID(objectID); err != nil {
		return Asset{}, fmt.Errorf("invalid asset object id: %w", err)
	}
	createdAt := now
	if strings.TrimSpace(existing.CreatedAt) != "" {
		createdAt = existing.CreatedAt
	}
	base, ext := filepath.Base(rel), filepath.Ext(rel)
	asset := Asset{
		ObjectID: objectID, ID: "asset_" + sha[:12], Path: rel, Filename: base,
		Stem: strings.TrimSuffix(base, ext), Extension: strings.TrimPrefix(strings.ToLower(ext), "."),
		MediaType: mediaType(rel), Size: size, ModifiedUnix: info.ModTime().Unix(),
		Width: width, Height: height, SHA256: sha, ManagedStatus: "managed",
		CreatedAt: createdAt, UpdatedAt: now, Drivebridge: opts.Drivebridge,
	}
	if asset.Drivebridge == nil && existing.Drivebridge != nil {
		asset.Drivebridge = existing.Drivebridge
	}
	out := make([]Asset, 0, len(manifest.Assets)+1)
	for _, a := range manifest.Assets {
		if a.Path != asset.Path {
			out = append(out, a)
		}
	}
	manifest.Assets = append(out, asset)
	return asset, Save(root, manifest)
}
func Load(root string) (Manifest, error) {
	payload, err := os.ReadFile(filepath.Join(root, ".pinax", "assets", "manifest.json"))
	if os.IsNotExist(err) {
		return Manifest{SchemaVersion: ManifestSchemaVersion, Assets: []Asset{}}, nil
	}
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(payload, &m); err != nil {
		return Manifest{}, err
	}
	if m.SchemaVersion == "" {
		m.SchemaVersion = ManifestSchemaVersion
	}
	if m.Assets == nil {
		m.Assets = []Asset{}
	}
	return m, Validate(m)
}
func Save(root string, m Manifest) error {
	m.SchemaVersion = ManifestSchemaVersion
	if m.Assets == nil {
		m.Assets = []Asset{}
	}
	if err := Validate(m); err != nil {
		return err
	}
	p := filepath.Join(root, ".pinax", "assets", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, payload, 0o644)
}
func Validate(m Manifest) error {
	if m.SchemaVersion != "" && m.SchemaVersion != ManifestSchemaVersion {
		return fmt.Errorf("unsupported asset manifest schema %q", m.SchemaVersion)
	}
	for i, a := range m.Assets {
		if strings.TrimSpace(a.ID) == "" {
			return fmt.Errorf("asset manifest entry %d missing id", i)
		}
		clean := pathpkg.Clean(strings.TrimSpace(filepath.ToSlash(a.Path)))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, ".pinax/") || filepath.IsAbs(clean) {
			return fmt.Errorf("asset manifest entry %d has unsafe path %q", i, a.Path)
		}
		if strings.TrimSpace(a.SHA256) == "" {
			return fmt.Errorf("asset manifest entry %d missing sha256", i)
		}
	}
	return nil
}
func Find(root, ref string) (Asset, error) {
	m, err := Load(root)
	if err != nil {
		return Asset{}, err
	}
	ref = strings.TrimSpace(filepath.ToSlash(ref))
	for _, a := range m.Assets {
		if a.ID == ref || a.Path == ref || a.Filename == ref || a.Stem == ref {
			return a, nil
		}
	}
	return Asset{}, os.ErrNotExist
}
func Verify(root string) (VerifyResult, error) {
	m, err := Load(root)
	if err != nil {
		return VerifyResult{}, err
	}
	res, managed := VerifyResult{Results: []Verification{}}, make(map[string]bool, len(m.Assets))
	for _, a := range m.Assets {
		managed[a.Path] = true
		sha, _, err := hashFile(filepath.Join(root, filepath.FromSlash(a.Path)))
		switch {
		case os.IsNotExist(err):
			res.Missing, res.Orphan = res.Missing+1, res.Orphan+1
			res.Results = append(res.Results, Verification{Asset: a, Status: "missing"})
		case err != nil:
			res.Failed++
			res.Results = append(res.Results, Verification{Asset: a, Status: "failed"})
		case sha != a.SHA256:
			res.Changed++
			res.Results = append(res.Results, Verification{Asset: a, Status: "changed", SHA256: sha})
		default:
			res.Verified++
			res.Results = append(res.Results, Verification{Asset: a, Status: "verified", SHA256: sha})
		}
	}
	for _, base := range []string{"assets", "attachments"} {
		start := filepath.Join(root, base)
		if _, err := os.Stat(start); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return VerifyResult{}, err
		}
		if err := filepath.WalkDir(start, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if managed[rel] {
				return nil
			}
			b, e := filepath.Base(rel), filepath.Ext(rel)
			a := Asset{Path: rel, Filename: b, Stem: strings.TrimSuffix(b, e), Extension: strings.TrimPrefix(strings.ToLower(e), "."), MediaType: mediaType(rel), ManagedStatus: domain.ManagedStatusUnmanaged}
			sha, size, err := hashFile(path)
			if err != nil {
				res.Failed++
				res.Results = append(res.Results, Verification{Asset: a, Status: "failed"})
				return nil
			}
			a.Size, a.SHA256 = size, sha
			res.Unmanaged++
			res.Results = append(res.Results, Verification{Asset: a, Status: "unmanaged", SHA256: sha})
			return nil
		}); err != nil {
			return VerifyResult{}, err
		}
	}
	return res, nil
}
func uniqueAssetPath(root string, m Manifest, rel string) string {
	used := make(map[string]bool, len(m.Assets))
	for _, a := range m.Assets {
		used[a.Path] = true
	}
	ext := filepath.Ext(rel)
	base, cand := strings.TrimSuffix(rel, ext), rel
	for i := 2; used[cand] || func() bool { _, e := os.Stat(filepath.Join(root, filepath.FromSlash(cand))); return e == nil }(); i++ {
		cand = filepath.ToSlash(fmt.Sprintf("%s-%d%s", base, i, ext))
	}
	return cand
}
func vaultRelativePath(root, target string) (string, bool, error) {
	absRoot, e1 := filepath.Abs(root)
	absTarget, e2 := filepath.Abs(target)
	if e1 != nil || e2 != nil {
		return "", false, fmt.Errorf("resolve path: %v %v", e1, e2)
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return "", false, err
	}
	rel = filepath.ToSlash(rel)
	return rel, rel != "." && rel != ".." && !strings.HasPrefix(rel, "../"), nil
}
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}
func detectImageDimensions(path string) (int, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	if cfg, _, err := image.DecodeConfig(f); err == nil {
		return cfg.Width, cfg.Height, nil
	}
	return 0, 0, nil
}
func mediaType(path string) string {
	if mt := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); mt != "" {
		return strings.Split(mt, ";")[0]
	}
	return "application/octet-stream"
}

type AttachmentPlacementPolicy string

const (
	AttachmentPlacementPerNote     AttachmentPlacementPolicy = "per-note"
	AttachmentPlacementVaultFolder AttachmentPlacementPolicy = "vault-folder"
	AttachmentPlacementNoteFolder  AttachmentPlacementPolicy = "note-folder"
)

type AttachmentPlacementRequest struct {
	Root, NoteID, NotePath, Filename string
	Policy                           AttachmentPlacementPolicy
}

func PlaceAttachment(req AttachmentPlacementRequest) (string, error) {
	if req.Policy == "" {
		req.Policy = AttachmentPlacementPerNote
	}
	filename := filepath.Base(strings.TrimSpace(req.Filename))
	if filename == "" || filename == "." || filename == string(os.PathSeparator) {
		return "", &domain.CommandError{Code: "attachment_filename_invalid", Message: "附件文件名无效", Hint: "传入带文件名的源文件路径"}
	}
	var base string
	var err error
	switch req.Policy {
	case AttachmentPlacementPerNote:
		owner := strings.TrimSpace(req.NoteID)
		if owner == "" {
			sum := sha1.Sum([]byte(filepath.ToSlash(req.NotePath)))
			owner = "note_" + hex.EncodeToString(sum[:])[:12]
		}
		base, err = safeAttachmentRel(filepath.ToSlash(filepath.Join("attachments", owner)))
	case AttachmentPlacementVaultFolder:
		base, err = safeAttachmentRel("attachments")
	case AttachmentPlacementNoteFolder:
		if np, e := safeAttachmentRel(req.NotePath); e != nil {
			err = e
		} else {
			base, err = safeAttachmentRel(filepath.ToSlash(filepath.Join(pathpkg.Dir(np), "assets")))
		}
	default:
		return "", &domain.CommandError{Code: "attachment_placement_invalid", Message: "附件目录策略无效", Hint: "使用 per-note、vault-folder 或 note-folder"}
	}
	if err != nil {
		return "", err
	}
	ext, stem := filepath.Ext(filename), strings.TrimSuffix(filename, filepath.Ext(filename))
	for i := range 1000 {
		cand := filename
		if i > 0 {
			cand = fmt.Sprintf("%s-%d%s", stem, i+1, ext)
		}
		rel, err := safeAttachmentRel(filepath.ToSlash(filepath.Join(base, cand)))
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(filepath.Join(req.Root, filepath.FromSlash(rel))); os.IsNotExist(err) {
			return rel, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", &domain.CommandError{Code: "attachment_name_conflict", Message: "附件文件名冲突过多", Hint: "换一个源文件名后重试"}
}
func safeAttachmentRel(rel string) (string, error) {
	clean := pathpkg.Clean(filepath.ToSlash(strings.TrimSpace(rel)))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, ".pinax/") || pathpkg.IsAbs(clean) {
		return "", &domain.CommandError{Code: "attachment_path_unsafe", Message: "附件路径越过 vault 边界", Hint: "选择 vault 内的附件路径"}
	}
	return clean, nil
}

type PathDisplayStyle string

const (
	PathStyleVaultRelative PathDisplayStyle = "vault-relative"
	PathStyleNoteRelative  PathDisplayStyle = "note-relative"
	PathStyleAbsolute      PathDisplayStyle = "absolute"
	PathStyleMarkdown      PathDisplayStyle = "markdown"
	PathStyleWiki          PathDisplayStyle = "wiki"
)

type PathDisplayRequest struct {
	Root, AssetPath, ContextNotePath, MediaType, Label string
	Style                                              PathDisplayStyle
}

func DisplayPath(req PathDisplayRequest) (string, error) {
	style := req.Style
	if style == "" {
		style = PathStyleVaultRelative
	}
	ap, err := safeAttachmentRel(req.AssetPath)
	if err != nil {
		return "", err
	}
	img := strings.HasPrefix(req.MediaType, "image/") || req.MediaType == "image" || strings.Contains(".png.jpg.jpeg.gif.webp.bmp.svg", strings.ToLower(filepath.Ext(ap))+".") && filepath.Ext(ap) != ""
	switch style {
	case PathStyleVaultRelative:
		return ap, nil
	case PathStyleAbsolute:
		absRoot, err := filepath.Abs(req.Root)
		if err != nil {
			return "", err
		}
		absTarget := filepath.Join(absRoot, filepath.FromSlash(ap))
		if rel, err := filepath.Rel(absRoot, absTarget); err != nil || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") || filepath.IsAbs(rel) {
			return "", &domain.CommandError{Code: "asset_path_unsafe", Message: "附件路径越过 vault 边界", Hint: "选择 vault 内的附件路径"}
		}
		return absTarget, nil
	case PathStyleNoteRelative, PathStyleMarkdown:
		ctxPath, err := safeAttachmentRel(req.ContextNotePath)
		if err != nil || ctxPath == "" {
			return "", &domain.CommandError{Code: "path_context_required", Message: "路径展示样式需要 context note", Hint: "提供 --context-note <note>"}
		}
		absRoot, err := filepath.Abs(req.Root)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(filepath.Dir(filepath.Join(absRoot, filepath.FromSlash(ctxPath))), filepath.Join(absRoot, filepath.FromSlash(ap)))
		if err != nil {
			return "", err
		}
		rel = filepath.ToSlash(rel)
		if style == PathStyleNoteRelative {
			return rel, nil
		}
		label := strings.TrimSpace(req.Label)
		if label == "" {
			label = filepath.Base(ap)
		}
		if img {
			return fmt.Sprintf("![%s](%s)", label, rel), nil
		}
		return fmt.Sprintf("[%s](%s)", label, rel), nil
	case PathStyleWiki:
		if img {
			return "![[" + ap + "]]", nil
		}
		return "[[" + ap + "]]", nil
	default:
		return "", &domain.CommandError{Code: "path_style_invalid", Message: "附件路径展示样式无效", Hint: "使用 vault-relative、note-relative、absolute、markdown 或 wiki"}
	}
}

type LinkExtractionRequest struct{ SourceNoteID, SourcePath, Body string }

var (
	mdRefRe   = regexp.MustCompile(`!?\[[^\]]*\]\((<[^>]+>|[^)]+)\)`)
	wikiRefRe = regexp.MustCompile(`!?\[\[([^\]]+)\]\]`)
)

func ExtractLinks(req LinkExtractionRequest) []AssetLink { return extractLinks(req, false) }

func extractLinks(req LinkExtractionRequest, previewOnly bool) []AssetLink {
	out := make([]AssetLink, 0)
	for i, line := range strings.Split(req.Body, "\n") {
		for _, spec := range []struct {
			re          *regexp.Regexp
			style, pref string
			norm        func(string) string
		}{
			{mdRefRe, "markdown", "![", normalizeMDTarget},
			{wikiRefRe, "wiki", "![[", normalizeWikiTarget},
		} {
			for _, m := range spec.re.FindAllStringSubmatch(line, -1) {
				if len(m) < 2 {
					continue
				}
				isEmbed := strings.HasPrefix(m[0], spec.pref)
				if previewOnly && !isEmbed {
					continue
				}
				ap, ok := resolveRef(req.SourcePath, spec.norm(m[1]), previewOnly)
				if !ok {
					continue
				}
				kind, status := "link", "unresolved"
				if isEmbed {
					kind = "embed"
				}
				if previewOnly {
					status = ""
				}
				out = append(out, AssetLink{AssetPath: ap, SourceNoteID: req.SourceNoteID, SourcePath: req.SourcePath, RawReference: m[0], LinkStyle: spec.style, LinkKind: kind, Line: i + 1, Status: status})
			}
		}
	}
	return out
}
func normalizeMDTarget(t string) string {
	t = strings.TrimSpace(t)
	if strings.HasPrefix(t, "<") {
		if end := strings.Index(t, ">"); end > 1 {
			t = strings.TrimSpace(t[1:end])
			goto strip
		}
	}
	if idx := strings.IndexAny(t, "\"'"); idx > 0 && (t[idx-1] == ' ' || t[idx-1] == '\t') {
		t = strings.TrimSpace(t[:idx])
	}
	if strings.HasPrefix(t, "<") && strings.HasSuffix(t, ">") {
		t = strings.TrimSpace(t[1 : len(t)-1])
	}
strip:
	t, _, _ = strings.Cut(t, "#")
	t, _, _ = strings.Cut(t, "?")
	return strings.TrimSpace(t)
}
func normalizeWikiTarget(t string) string {
	t, _, _ = strings.Cut(strings.TrimSpace(t), "|")
	t, _, _ = strings.Cut(t, "#")
	return strings.TrimSpace(t)
}
func resolveRef(sourcePath, target string, allowMD bool) (string, bool) {
	isExt := func(s string) bool {
		l := strings.ToLower(strings.TrimSpace(s))
		if strings.HasPrefix(l, "//") || strings.HasPrefix(l, "#") {
			return true
		}
		p, err := url.Parse(l)
		return err == nil && p.Scheme != ""
	}
	target = strings.TrimSpace(filepath.ToSlash(target))
	if target == "" || isExt(target) {
		return "", false
	}
	dec := target
	if !allowMD {
		var err error
		if dec, err = url.PathUnescape(target); err != nil {
			return "", false
		}
		dec = filepath.ToSlash(strings.TrimSpace(dec))
		if dec == "" || isExt(dec) || strings.EqualFold(pathpkg.Ext(dec), ".md") {
			return "", false
		}
	}
	if pathpkg.Ext(dec) == "" {
		return "", false
	}
	dec = strings.TrimLeft(dec, "/")
	clean := pathpkg.Clean(pathpkg.Join(pathpkg.Dir(filepath.ToSlash(sourcePath)), dec))
	if strings.HasPrefix(dec, "attachments/") || strings.HasPrefix(dec, "assets/") || strings.HasPrefix(dec, "notes/") {
		clean = pathpkg.Clean(dec)
	}
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, ".pinax/") || strings.HasPrefix(clean, "//") {
		return "", false
	}
	if !allowMD && strings.Contains(dec, "..") && !strings.HasPrefix(clean, "assets/") && !strings.HasPrefix(clean, "attachments/") && !strings.HasPrefix(clean, "notes/") {
		return "", false
	}
	return clean, true
}

type EmbeddedAssetPreview struct {
	Path       string `json:"path"`
	MediaType  string `json:"media_type"`
	RenderMode string `json:"render_mode"`
	ByteCount  int    `json:"byte_count"`
	Status     string `json:"status"`
	Truncated  bool   `json:"truncated,omitempty"`
	Warning    string `json:"warning,omitempty"`
}
type RenderPreviewRequest struct {
	Root, SourcePath, Body, Mode string
	MaxDepth, MaxBytes           int
}
type RenderPreviewResult struct {
	Body           string
	EmbeddedAssets []EmbeddedAssetPreview
}

func RenderEmbeddedPreview(req RenderPreviewRequest) (RenderPreviewResult, error) {
	mode := strings.TrimSpace(req.Mode)
	if mode == "" || mode == "none" {
		return RenderPreviewResult{Body: req.Body}, nil
	}
	if mode != "markdown" && mode != "text" {
		return RenderPreviewResult{}, &domain.CommandError{Code: "attachment_embed_mode_invalid", Message: "附件内联模式无效", Hint: "使用 markdown、text 或 none"}
	}
	maxD, maxB := req.MaxDepth, req.MaxBytes
	if maxD <= 0 {
		maxD = 3
	}
	if maxB <= 0 {
		maxB = 8192
	}
	src := filepath.ToSlash(req.SourcePath)
	body, emb, err := renderPreviewBody(req.Root, src, req.Body, mode, maxD, maxB, 0, map[string]bool{src: true})
	return RenderPreviewResult{Body: body, EmbeddedAssets: emb}, err
}
func renderPreviewBody(root, sourcePath, body, mode string, maxD, maxB, depth int, seen map[string]bool) (string, []EmbeddedAssetPreview, error) {
	links := extractLinks(LinkExtractionRequest{SourcePath: sourcePath, Body: body}, true)
	if len(links) == 0 {
		return body, nil, nil
	}
	mtMap := map[string]string{".md": "text/markdown", ".txt": "text/plain", ".text": "text/plain", ".log": "text/plain", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif"}
	placeholder := func(e EmbeddedAssetPreview) string {
		r := e.Warning
		if r == "" {
			r = "binary_placeholder"
		}
		return fmt.Sprintf("\n\n> [!asset] %s (%s, %s)\n> pinax asset show %s --vault <vault> --json", e.Path, e.MediaType, r, filepath.Base(e.Path))
	}
	out, emb := body, make([]EmbeddedAssetPreview, 0, len(links))
	for _, l := range links {
		ext := strings.ToLower(filepath.Ext(l.AssetPath))
		mt := mtMap[ext]
		if mt == "" {
			mt = "application/octet-stream"
		}
		e := EmbeddedAssetPreview{Path: l.AssetPath, MediaType: mt, RenderMode: mode, Status: "placeholder"}
		readable := (mode == "markdown" && ext == ".md") || ext == ".txt" || ext == ".text" || ext == ".log" || ext == ".csv" || ext == ".json" || ext == ".yaml" || ext == ".yml"
		switch {
		case seen[l.AssetPath]:
			e.Warning = "attachment_embed_cycle"
			out += placeholder(e)
		case depth >= maxD:
			e.Warning = "attachment_embed_depth"
			out += placeholder(e)
		case !readable:
			out += placeholder(e)
		default:
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(l.AssetPath)))
			if err != nil {
				e.Status, e.Warning = "missing", "attachment_missing"
				out += placeholder(e)
			} else {
				if len(b) > maxB {
					b, e.Truncated = b[:maxB], true
				}
				content := string(b)
				e.Status, e.ByteCount = "embedded", len(b)
				if ext == ".md" {
					cs := maps.Clone(seen)
					cs[l.AssetPath] = true
					cb, ce, err := renderPreviewBody(root, l.AssetPath, content, mode, maxD, maxB, depth+1, cs)
					if err != nil {
						return "", nil, err
					}
					content, emb = cb, append(emb, ce...)
				}
				out += fmt.Sprintf("\n\n<!-- pinax-embedded-asset path=%s -->\n\n%s", l.AssetPath, content)
			}
		}
		emb = append(emb, e)
	}
	return out, emb, nil
}
