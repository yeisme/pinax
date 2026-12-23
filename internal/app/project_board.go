package app

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yeisme/pinax/internal/app/searchops"
	"github.com/yeisme/pinax/internal/assets"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
	"github.com/yeisme/pinax/internal/notelinks"
	"github.com/yeisme/pinax/internal/records"
	noterender "github.com/yeisme/pinax/internal/render"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

type ProjectWorkspaceRequest struct {
	VaultPath, Project, Subproject, Title, Template string
	DryRun                                          bool
}

var defaultProjectWorkspaceDirs = []string{"charter", "inbox", "sources", "runs", "outputs", "retros", "tool-candidates"}

func boardSnapshotRequired(command, root, msg, snapMsg string) (domain.Projection, error) {
	e := cmdErr("snapshot_required", msg, fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote(snapMsg)))
	proj := domain.NewErrorProjection(command, e)
	proj.Actions = acts("snapshot", e.Hint)
	return proj, e
}
func hasVersionSnapshot(root string) bool {
	snapshots, err := loadVersionSnapshots(root, 1)
	return err == nil && len(snapshots) > 0
}
func validateProjectBoardAssets(_ string) []domain.Issue { return nil }
func firstBoardNonEmpty(values ...string) string         { return firstNonEmpty(values...) }
func buildNoteDisplay(note domain.Note, display domain.NoteDisplayKind, exposure domain.NoteExposure) domain.NoteDisplay {
	display, exposure = pick(display == "", domain.NoteDisplayCard, display), pick(exposure == "", domain.NoteExposureAgent, exposure)
	out := domain.NoteDisplay{
		NoteID: note.ID, Title: note.Title, Path: note.Path, Display: display, Exposure: exposure,
		Project: note.Project, Subproject: note.Subproject, WorkspacePath: note.Frontmatter["workspace_path"],
		BoardColumn: strings.TrimSpace(note.BoardColumn), Kind: note.Kind, Status: note.Status,
		Tags: note.Tags, Labels: note.Labels, Milestone: note.Milestone, Priority: note.Priority,
		DueAt: firstBoardNonEmpty(note.DueAt, note.Due), BlockedBy: note.BlockedBy,
		UpdatedAt: note.UpdatedAt, Excerpt: noteExcerpt(note.Body),
	}
	if display == domain.NoteDisplayBody {
		out.Exposure, out.Body = domain.NoteExposureLocalBody, note.Body
	} else if note.Body != "" {
		out.RedactionWarnings = []string{"body_omitted"}
	}
	return out
}
func parseNoteDisplayKind(value string) (domain.NoteDisplayKind, *domain.CommandError) {
	d := domain.NoteDisplayKind(trimmedOr(value, string(domain.NoteDisplayCard)))
	if slices.Contains([]domain.NoteDisplayKind{domain.NoteDisplayCard, domain.NoteDisplayDetail, domain.NoteDisplayContext, domain.NoteDisplayBody}, d) {
		return d, nil
	}
	return "", cmdErr("invalid_note_display", "note display only supports card, detail, context, or body", "Use --note-display card or --display card")
}
func noteExcerpt(body string) string {
	clean := strings.Join(strings.Fields(body), " ")
	limit := min(96, len(clean)/2)
	for limit > 0 && !utf8.RuneStart(clean[limit]) {
		limit--
	}
	return pick(limit == 0, "", strings.TrimSpace(clean[:limit])+"…")
}
func (s *Service) ProjectSubprojectCreate(_ context.Context, req ProjectWorkspaceRequest) (domain.Projection, error) {
	return tryProj("project.subproject.create", func() (domain.Projection, error) {
		root, project, sub := tryV3(validateProjectWorkspaceRequest(req))
		wsPath := filepath.ToSlash(filepath.Join("notes", "projects", project.Slug, sub))
		tryOK(validateProjectPrefix(wsPath))
		now := time.Now().UTC().Format(time.RFC3339)
		objectID, createdAt := tryV(s.allocateObjectID(identity.KindSubproject, root, project.Slug+":"+sub)), now
		if existing, err := loadProjectWorkspace(root, project.Slug, sub); err == nil {
			createdAt, objectID = existing.CreatedAt, trimmedOr(existing.ObjectID, objectID)
		}
		ws := domain.ProjectWorkspace{ObjectID: objectID, ProjectObjectID: project.ObjectID, SchemaVersion: domain.ProjectWorkspaceSchemaVersion, Project: project.Slug, Subproject: sub, Title: trimmedOr(req.Title, sub), Template: trimmedOr(req.Template, "scenario"), WorkspacePath: wsPath, Directories: workspaceDirectoryStatuses(root, wsPath), Status: "active", CreatedAt: createdAt, UpdatedAt: now}
		if req.DryRun {
			ops := []domain.PlanOperation{{Kind: "write_project_workspace", Path: projectWorkspaceRegistryRel(ws.Project, ws.Subproject), Reason: "Register project subproject workspace", Status: "planned"}}
			for _, d := range ws.Directories {
				ops = append(ops, domain.PlanOperation{Kind: "mkdir", Path: d.Path, Reason: "Create workspace directory", Status: "planned"})
			}
			proj := projectWorkspaceProjection(root, "project.subproject.create", "Project subproject workspace creation planned.", ws)
			setNonEmptyFacts(proj.Facts, "dry_run", "true", "writes", "false")
			proj.Data = map[string]any{"workspace": ws, "dry_run": true, "operations": ops, "vault_root": root, "workspace_full_path": filepath.Join(root, filepath.FromSlash(ws.WorkspacePath))}
			return proj, nil
		}
		for _, d := range ws.Directories {
			tryOK(os.MkdirAll(filepath.Join(root, filepath.FromSlash(d.Path)), 0o755))
		}
		ws.Directories = workspaceDirectoryStatuses(root, ws.WorkspacePath)
		tryOK(saveProjectWorkspace(root, ws))
		appendEventWarned(root, "project.subproject.create", "success", map[string]string{"project": project.Slug, "subproject": sub, "workspace_path": ws.WorkspacePath})
		proj := projectWorkspaceProjection(root, "project.subproject.create", "Project subproject workspace created.", ws)
		setNonEmptyFacts(proj.Facts, "dry_run", "false", "writes", "true")
		proj.Evidence, proj.Actions = []string{projectWorkspaceRegistryRel(project.Slug, sub), ".pinax/events.jsonl"}, acts("board_show", fmt.Sprintf("pinax project board show %s --subproject %s --vault %s", shellQuote(project.Slug), shellQuote(sub), shellQuote(root)))
		return proj, nil
	})
}
func (s *Service) ProjectSubprojectList(_ context.Context, req ProjectWorkspaceRequest) (domain.Projection, error) {
	return tryVault("project.subproject.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		slug := strings.TrimSpace(req.Project)
		if slug == "" {
			slug = tryV(loadProjectRegistry(root)).CurrentProject
			tryCheck(slug == "", "current_project_missing", "Current project is not set", "Run pinax project subproject list <project> --vault <vault> or pinax project switch <project> --vault <vault>")
		}
		project := tryV(findProject(root, slug))
		workspaces := tryV(listProjectWorkspaces(root, project.Slug))
		p, _ := projWith("project.subproject.list", "Project subprojects listed.", map[string]any{"project": project, "subprojects": workspaces}, nil, acts("create", fmt.Sprintf("pinax project subproject create %s <slug> --vault %s --json", shellQuote(project.Slug), shellQuote(root))), "project", project.Slug, "subprojects", intFact(len(workspaces)))
		for i, ws := range workspaces {
			setNonEmptyFacts(p.Facts, fmt.Sprintf("subproject.%d", i+1), ws.Subproject, fmt.Sprintf("workspace.%d", i+1), ws.WorkspacePath)
		}
		return p, nil
	})
}
func (s *Service) ProjectSubprojectShow(_ context.Context, req ProjectWorkspaceRequest) (domain.Projection, error) {
	return tryProj("project.subproject.show", func() (domain.Projection, error) {
		root, project, sub := tryV3(validateProjectWorkspaceRequest(req))
		ws := tryV(loadProjectWorkspace(root, project.Slug, sub))
		ws.Directories = workspaceDirectoryStatuses(root, ws.WorkspacePath)
		proj := projectWorkspaceProjection(root, "project.subproject.show", "Project subproject workspace read.", ws)
		proj.Actions = acts("board_show", fmt.Sprintf("pinax project board show %s --subproject %s --vault %s", shellQuote(project.Slug), shellQuote(sub), shellQuote(root)))
		return proj, nil
	})
}
func validateProjectWorkspaceRequest(req ProjectWorkspaceRequest) (string, domain.Project, string, error) {
	return tryErrV3(func() (string, domain.Project, string) {
		root := tryV(cleanVaultPath(req.VaultPath))
		project := tryV(findProject(root, req.Project))
		sub, cErr := validateSubprojectSlug(req.Subproject)
		tryCmdOK(cErr)
		return root, project, sub
	})
}
func validateSubprojectSlug(slug string) (string, *domain.CommandError) {
	value := strings.TrimSpace(slug)
	if err := validateProjectSlug(value); err != nil {
		if ce, ok := err.(*domain.CommandError); ok {
			return "", ce
		}
		return "", cmdErr("invalid_subproject_slug", err.Error(), "")
	}
	if slices.Contains([]string{"temp", "dist", "node_modules", "vendor"}, value) {
		return "", cmdErr("reserved_subproject_slug", "Subproject slug is reserved", "Choose a workspace slug that is not temp, dist, node_modules, or vendor")
	}
	return value, nil
}
func workspaceDirectoryStatuses(root, wsPath string) []domain.ProjectWorkspaceDirectory {
	dirs := make([]domain.ProjectWorkspaceDirectory, 0, len(defaultProjectWorkspaceDirs))
	for _, name := range defaultProjectWorkspaceDirs {
		rel := filepath.ToSlash(filepath.Join(wsPath, name))
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		dirs = append(dirs, domain.ProjectWorkspaceDirectory{Name: name, Path: rel, Status: pick(err == nil && info.IsDir(), "ok", "missing")})
	}
	return dirs
}
func saveProjectWorkspace(root string, ws domain.ProjectWorkspace) error {
	ws.SchemaVersion, ws.Directories = domain.ProjectWorkspaceSchemaVersion, workspaceDirectoryStatuses(root, ws.WorkspacePath)
	if err := writeJSONAsset(filepath.Join(root, filepath.FromSlash(projectWorkspaceRegistryRel(ws.Project, ws.Subproject))), ws); err != nil {
		return err
	}
	return writeJSONAsset(filepath.Join(root, ".pinax", "workspaces", "current.json"), domain.CurrentWorkspace{SchemaVersion: domain.CurrentWorkspaceSchemaVersion, Project: ws.Project, Subproject: ws.Subproject, WorkspacePath: ws.WorkspacePath, UpdatedAt: ws.UpdatedAt})
}
func loadProjectWorkspace(root, project, sub string) (domain.ProjectWorkspace, error) {
	ws, err := readJSONFile[domain.ProjectWorkspace](filepath.Join(root, filepath.FromSlash(projectWorkspaceRegistryRel(project, sub))), cmdErr("subproject_not_found", "Project subproject not found", "Run pinax project subproject list <project> --vault <vault>"))
	ws.SchemaVersion = trimmedOr(ws.SchemaVersion, domain.ProjectWorkspaceSchemaVersion)
	return ws, err
}
func listProjectWorkspaces(root, project string) ([]domain.ProjectWorkspace, error) {
	return tryErrV(func() []domain.ProjectWorkspace {
		entries, err := os.ReadDir(filepath.Join(root, ".pinax", "project-workspaces", project))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		tryOK(err)
		type item struct {
			ws      domain.ProjectWorkspace
			modTime time.Time
		}
		listed := make([]item, 0, len(entries))
		for _, e := range entries {
			if !e.IsDir() && filepath.Ext(e.Name()) == ".json" {
				ws := tryV(loadProjectWorkspace(root, project, strings.TrimSuffix(e.Name(), ".json")))
				ws.Directories = workspaceDirectoryStatuses(root, ws.WorkspacePath)
				listed = append(listed, item{ws, tryV(e.Info()).ModTime()})
			}
		}
		slices.SortStableFunc(listed, func(a, b item) int {
			return cmp.Or(a.modTime.Compare(b.modTime), cmp.Compare(a.ws.CreatedAt, b.ws.CreatedAt), cmp.Compare(a.ws.Subproject, b.ws.Subproject))
		})
		out := make([]domain.ProjectWorkspace, len(listed))
		for i, it := range listed {
			out[i] = it.ws
		}
		return out
	})
}
func projectWorkspaceProjection(root, command, summary string, ws domain.ProjectWorkspace) domain.Projection {
	fullPath := filepath.Join(root, filepath.FromSlash(ws.WorkspacePath))
	p, _ := okProj(command, summary, map[string]any{"workspace": ws, "vault_root": root, "workspace_full_path": fullPath}, "project", ws.Project, "subproject", ws.Subproject, "title", ws.Title, "template", ws.Template, "vault_root", root, "workspace_path", ws.WorkspacePath, "workspace.project", ws.Project, "workspace.subproject", ws.Subproject, "workspace.path", ws.WorkspacePath, "workspace.full_path", fullPath, "directories", intFact(len(ws.Directories)), "status", ws.Status)
	return p
}
func projectWorkspaceRegistryRel(project, subproject string) string {
	return filepath.ToSlash(filepath.Join(".pinax", "project-workspaces", project, subproject+".json"))
}

const renderRunSchemaVersion = "pinax.render_run.v1"

type RenderNoteRequest struct{ VaultPath, NoteRef, Display, ResolvedRevision string }
type NoteRefRequest struct {
	VaultPath, NoteRef, ResolvedRevision string
	Floating                             bool
	Pick                                 int
}
type NoteRefResult struct {
	Ref              noterender.Reference   `json:"ref"`
	ResolvedRevision string                 `json:"resolved_revision,omitempty"`
	CurrentRevision  string                 `json:"current_revision,omitempty"`
	ResolvedAt       string                 `json:"resolved_at"`
	Stale            bool                   `json:"stale"`
	Candidates       []noterender.Reference `json:"candidates,omitempty"`
	Markdown         string                 `json:"markdown,omitempty"`
	Wikilink         string                 `json:"wikilink,omitempty"`
}
type RenderRunRequest struct {
	VaultPath, Template, NoteRef string
	Keep                         int
	DryRun, Yes                  bool
}
type renderRunReceipt struct {
	SchemaVersion string            `json:"schema_version"`
	RunID         string            `json:"run_id"`
	Name          string            `json:"name,omitempty"`
	CreatedAt     string            `json:"created_at"`
	Command       string            `json:"command"`
	Template      string            `json:"template,omitempty"`
	TargetNote    string            `json:"target_note,omitempty"`
	Args          map[string]string `json:"args,omitempty"`
	RenderedHash  string            `json:"rendered_hash"`
	RenderedPath  string            `json:"rendered_markdown"`
	RowCount      string            `json:"row_count,omitempty"`
}
type renderRunIndex struct {
	SchemaVersion string             `json:"schema_version"`
	Latest        string             `json:"latest,omitempty"`
	Aliases       map[string]string  `json:"aliases,omitempty"`
	Runs          []renderRunReceipt `json:"runs,omitempty"`
}

func validRenderRevision(value string) bool {
	hexPart, ok := strings.CutPrefix(value, "sha256:")
	b, err := hex.DecodeString(hexPart)
	return ok && err == nil && len(b) == 32
}
func parseRenderRef(value string) (string, string, error) {
	u, err := url.Parse(value)
	id := strings.TrimPrefix(u.Path, "/")
	if err != nil || u.Scheme != "pinax" || u.Host != "note" || u.User != nil || u.Fragment != "" || !noterender.SafeID(id) {
		return "", "", noteProposalError("reference_invalid", "Use pinax://note/<object-id>?v=<content-revision>")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) > 1 || (len(q) == 1 && (len(q["v"]) != 1 || !validRenderRevision(q.Get("v")))) {
		return "", "", noteProposalError("reference_invalid", "Reference revision must be a pinned SHA-256 content revision")
	}
	return id, q.Get("v"), nil
}
func newResolvedRef(id, title, revision string, version uint64) noterender.Reference {
	safe := noterender.SafeText(title)
	return noterender.Reference{ObjectID: id, Title: pick(safe, title, "[REDACTED]"), Unsafe: !safe, Version: version, Revision: revision, URI: noterender.NoteURI(id, revision), Status: "resolved"}
}
func renderReference(ctx context.Context, root string, note domain.Note) (noterender.Reference, error) {
	return tryErrV(func() noterender.Reference {
		if !noterender.SafeID(note.ID) {
			panic(tryBail{noteProposalError("identity_required", "Note requires a safe stable object ID")})
		}
		tryOK(collaborationSafePath(root, note.Path))
		return tryV(renderReferenceContent(ctx, root, note, string(tryV(os.ReadFile(filepath.Join(root, note.Path))))))
	})
}
func renderReferenceContent(ctx context.Context, root string, note domain.Note, content string) (noterender.Reference, error) {
	return tryErrV(func() noterender.Reference {
		actual := parseNote(note.Path, content)
		if actual.ID != note.ID {
			panic(tryBail{noteProposalError("plan_stale", "Note identity changed while reading; read the current card again")})
		}
		return newResolvedRef(actual.ID, actual.Title, collaborationRevision(content), tryV(records.NewService(root).ReplayReadOnly(ctx)).Records[actual.ID].RecordVersion)
	})
}
func (s *Service) resolveRenderVersion(ctx context.Context, root, id, revision string) (domain.Note, noterender.Reference, error) {
	return tryErrV2(func() (domain.Note, noterender.Reference) {
		if n, err := readRenderNote(root, id); err == nil {
			tryOK(collaborationSafePath(root, n.Path))
			content := string(tryV(os.ReadFile(filepath.Join(root, n.Path))))
			r := tryV(renderReferenceContent(ctx, root, n, content))
			if revision == "" || r.Revision == revision {
				return parseNote(n.Path, content), r
			}
		}
		if revision == "" {
			return domain.Note{}, noterender.Reference{ObjectID: id, Status: "unresolved"}
		}
		for _, rel := range []string{".pinax/version/snapshots", ".pinax/version/objects"} {
			tryOK(collaborationSafePath(root, rel))
		}
		for _, snapshot := range tryV(loadVersionSnapshots(root, 0)) {
			tryOK(ctx.Err())
			for _, fact := range snapshot.FileFacts {
				if "sha256:"+fact.ContentHash != revision {
					continue
				}
				file := tryV(s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: fact.Path, Revision: snapshot.SnapshotID}))
				note := parseNote(fact.Path, file.Content)
				if note.ID != id || collaborationRevision(file.Content) != revision {
					continue
				}
				var version uint64
				for _, e := range tryV(records.NewService(root).HistoryReadOnly(ctx)) {
					if e.Seq <= snapshot.LedgerSeq && e.ObjectID == id {
						version++
					}
				}
				return note, newResolvedRef(id, note.Title, revision, version)
			}
		}
		return domain.Note{}, noterender.Reference{ObjectID: id, Revision: revision, URI: noterender.NoteURI(id, revision), Status: "unresolved"}
	})
}
func (s *Service) NoteReference(ctx context.Context, req NoteRefRequest) (domain.Projection, error) {
	command := pick(strings.HasPrefix(req.NoteRef, "pinax:"), "note.ref.resolve", "note.ref")
	return tryVault(command, req.VaultPath, false, func(root string) (domain.Projection, error) {
		result := NoteRefResult{ResolvedAt: s.currentTimeUTC().Format(time.RFC3339Nano)}
		if strings.HasPrefix(req.NoteRef, "pinax:") {
			id, revision := tryV2(parseRenderRef(req.NoteRef))
			if req.ResolvedRevision != "" && (!validRenderRevision(req.ResolvedRevision) || revision != "") {
				return errProj(command, noteProposalError("reference_invalid", "Pass resolved_revision only for a floating reference"))
			}
			_, current := tryV2(s.resolveRenderVersion(ctx, root, id, ""))
			result.CurrentRevision = current.Revision
			_, result.Ref = tryV2(s.resolveRenderVersion(ctx, root, id, trimmedOr(revision, req.ResolvedRevision)))
			result.ResolvedRevision, result.Stale = result.Ref.Revision, req.ResolvedRevision != "" && result.CurrentRevision != req.ResolvedRevision
		} else {
			candidates := tryV(s.resolveVaultObjectFallback(root, req.NoteRef, "registered", "note", "not_checked"))
			slices.SortStableFunc(candidates, func(a, b domain.VaultObjectCandidate) int {
				return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Path, b.Path))
			})
			lookup := strongestResolverResult(ResolverResult{Candidates: candidates})
			if len(lookup.Candidates) > 1 && req.Pick == 0 {
				result.Ref.Status = "ambiguous"
				for _, c := range lookup.Candidates[:min(len(lookup.Candidates), 20)] {
					if noterender.SafeID(c.NoteID) {
						result.Candidates = append(result.Candidates, tryV(renderReference(ctx, root, tryV(readRenderNote(root, c.NoteID)))))
					}
				}
			} else {
				idx := max(req.Pick-1, 0)
				if req.Pick < 0 || idx >= len(lookup.Candidates) {
					return errProj(command, noteProposalError("note_not_found", "Select a listed candidate or run pinax search"))
				}
				note := tryV(readRenderNote(root, lookup.Candidates[idx].NoteID))
				result.Ref = tryV(renderReference(ctx, root, note))
				result.ResolvedRevision, result.CurrentRevision = result.Ref.Revision, result.Ref.Revision
				result.Ref.URI = pick(req.Floating, noterender.NoteURI(note.ID, ""), result.Ref.URI)
			}
		}
		if result.Ref.Status == "resolved" {
			result.Markdown = "[" + strings.NewReplacer("[", "\\[", "]", "\\]", "\n", " ").Replace(result.Ref.Title) + "](" + result.Ref.URI + ")"
			result.Wikilink = "[[" + result.Ref.URI + "|" + strings.ReplaceAll(result.Ref.Title, "|", " ") + "]]"
		}
		p := domain.NewProjection(command, "Stable note reference read.")
		p.Facts["reference_status"], p.Facts["resolved_revision"], p.Facts["current_revision"], p.Facts["stale"], p.Facts["local_write"], p.Facts["remote_write"], p.Facts["markdown_link"], p.Facts["wikilink"], p.Facts["uri"] = result.Ref.Status, result.ResolvedRevision, result.CurrentRevision, boolFact(result.Stale), "false", "false", result.Markdown, result.Wikilink, result.Ref.URI
		p.Data = result
		if result.Ref.Status != "resolved" || result.Stale {
			p.Status, p.Actions = "partial", acts("read_current", "pinax note ref "+shellQuote(result.Ref.ObjectID))
		}
		return p, nil
	})
}
func readRenderNote(root, id string) (domain.Note, error) {
	return tryErrV(func() domain.Note {
		var found *domain.Note
		notes := tryV(scanNotes(root))
		for i := range notes {
			if notes[i].ID == id && id != "" {
				if found != nil {
					panic(tryBail{noteProposalError("note_ref_ambiguous", "Object identity is ambiguous; inspect the record ledger")})
				}
				found = &notes[i]
			}
		}
		if found == nil {
			panic(tryBail{noteProposalError("note_not_found", "Note identity is unresolved")})
		}
		return *found
	})
}
func (s *Service) RenderNote(ctx context.Context, req RenderNoteRequest) (domain.Projection, error) {
	const command = "note.preview.rendered"
	return tryVault(command, req.VaultPath, false, func(root string) (domain.Projection, error) {
		req.Display = trimmedOr(req.Display, "card")
		if !slices.Contains([]string{"card", "context", "body"}, req.Display) {
			return errProj(command, noteProposalError("display_invalid", "Use card, context, or explicit body depth"))
		}
		refProj := tryV(s.NoteReference(ctx, NoteRefRequest{VaultPath: root, NoteRef: req.NoteRef, ResolvedRevision: req.ResolvedRevision}))
		resolved := refProj.Data.(NoteRefResult)
		if resolved.Ref.Status != "resolved" {
			refProj.Command = command
			return refProj, nil
		}
		note, ref := tryV2(s.resolveRenderVersion(ctx, root, resolved.Ref.ObjectID, resolved.ResolvedRevision))
		if ref.Status != "resolved" {
			refProj.Command, refProj.Status, refProj.Facts["reference_status"], refProj.Data = command, "partial", "unresolved", NoteRefResult{Ref: ref, ResolvedRevision: resolved.ResolvedRevision, CurrentRevision: resolved.CurrentRevision, Stale: true}
			return refProj, nil
		}
		notes := tryV(scanNotes(root))
		snapshot := notelinks.BuildResolverSnapshot(notes)
		_, incoming := notelinks.BuildGraph(notes)
		byPath := make(map[string]domain.Note, len(notes))
		for _, n := range notes {
			byPath[n.Path] = n
		}
		backlinks := []noterender.Reference{}
		for _, link := range incoming[note.Path] {
			if n, ok := byPath[link.SourcePath]; ok {
				backlinks = append(backlinks, tryV(renderReference(ctx, root, n)))
			}
		}
		manifest := tryV(assets.Load(root))
		resolve := func(target, label string) noterender.Reference {
			if strings.HasPrefix(target, "drivebridge://file/") {
				return noterender.Reference{URI: target, Title: label, Status: "external"}
			}
			if strings.HasPrefix(target, "pinax:") {
				if id, rev, err := parseRenderRef(target); err == nil {
					if _, r, err := s.resolveRenderVersion(ctx, root, id, rev); err == nil {
						return r
					}
				}
				return noterender.Reference{Status: "unresolved"}
			}
			assetPath := path.Clean(path.Join(path.Dir(note.Path), target))
			for _, a := range manifest.Assets {
				if a.Path == assetPath || a.Path == target || "pinax-asset://"+a.ObjectID == target {
					return noterender.Reference{URI: "pinax-asset://" + a.ObjectID, ObjectID: a.ObjectID, Mime: a.MediaType, Title: label, Status: "resolved"}
				}
			}
			if u, err := url.Parse(target); err == nil && u.Scheme != "" {
				return noterender.Reference{URI: target, Title: label, Status: "literal"}
			}
			raw := notelinks.RawLink{Kind: pick(strings.HasSuffix(strings.Split(target, "#")[0], ".md"), "markdown", "wiki"), Raw: target, Target: target, Alias: label}
			raw.Target, raw.Alias, raw.Heading = notelinks.SplitWikiLinkParts(target + "|" + label)
			if link := notelinks.ResolveLinkTarget(note, raw, snapshot).Link; link.Status == "resolved" {
				if n, ok := byPath[link.TargetPath]; ok {
					if r, err := renderReference(ctx, root, n); err == nil {
						return r
					}
				}
			}
			return noterender.Reference{Title: label, Status: "broken"}
		}
		view := noterender.Build(noterender.Inputs{Body: note.Body, Ref: ref, Display: req.Display, Badge: noterender.Badge{ObjectID: ref.ObjectID, Version: ref.Version, Revision: ref.Revision, RenderedAt: s.currentTimeUTC().Format(time.RFC3339Nano)}, Backlinks: backlinks, Resolve: resolve, Fences: s.buildFenceHandlers(ctx, root, note, notes)})
		p, _ := okProj(command, "Bounded rendered note projection assembled.", view, "schema_version", noterender.SchemaVersion, "display", req.Display, "body_requested", boolFact(req.Display == "body"), "relations_source", "current_vault", "local_write", "false", "remote_write", "false", "object_id", ref.ObjectID, "version", fmt.Sprint(ref.Version), "revision", ref.Revision, "truncated", boolFact(view.Truncated), "dropped_unsafe", intFact(view.DroppedUnsafe), "stale", boolFact(resolved.Stale))
		p.Status = pick(view.Truncated || len(view.Warnings) > 0 || resolved.Stale, "partial", p.Status)
		return p, nil
	})
}
func (s *Service) renderDatabaseFence(root, name string, notes []domain.Note) noterender.FenceResult {
	registry, err := loadSavedViews(root)
	if err != nil {
		return noterender.FenceResult{ErrorCode: "view_unavailable", NextAction: "pinax database view list"}
	}
	view, ok := findSavedView(registry, name)
	if !ok {
		return noterender.FenceResult{ErrorCode: "view_not_found", NextAction: "pinax database view list"}
	}
	var result domain.TableResult
	if view.Query != "" {
		query, err := pick(view.Language == "dataview", searchops.ParseDataview, searchops.ParseSQL)(view.Query)
		if err != nil {
			return noterender.FenceResult{ErrorCode: "view_query_invalid", NextAction: "pinax database view show <name>"}
		}
		result = searchops.ExecuteQuery(ordinaryNotes(notes), query, searchops.QueryRequest{Limit: 20})
	} else {
		p, err := s.ShowView(context.Background(), ViewRequest{VaultPath: root, Name: name, Limit: 20})
		if err != nil {
			return noterender.FenceResult{ErrorCode: "view_query_failed", NextAction: "pinax database view show <name>"}
		}
		resData, _ := p.Data.(map[string]any)["result"].(map[string]any)
		if result, ok = resData["result"].(domain.TableResult); !ok {
			if nested, ok2 := resData["result"].(map[string]any); ok2 {
				result, ok = nested["result"].(domain.TableResult)
			}
		}
		if !ok {
			return noterender.FenceResult{ErrorCode: "view_query_failed", NextAction: "pinax database view show <name>"}
		}
	}
	render, err := buildDatabaseViewRender(view, result, trimmedOr(view.Kind, "table"))
	if err != nil {
		return noterender.FenceResult{ErrorCode: "view_render_failed", NextAction: "pinax database view show <name>"}
	}
	return noterender.FenceResult{Payload: render, Truncated: result.Page.HasMore}
}
func renderGraphFence(ctx context.Context, root string, note domain.Note, notes []domain.Note, arg string) noterender.FenceResult {
	hops := 1
	if s := strings.TrimSpace(arg); s != "" {
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(s, "hops=")))
		if err != nil || n < 1 || n > 2 {
			return noterender.FenceResult{ErrorCode: "graph_depth_invalid", NextAction: "Use pinax-graph hops=1 or hops=2"}
		}
		hops = n
	}
	out, incoming := notelinks.BuildGraph(notes)
	seen, edgeSeen, frontier, edges, truncated := map[string]bool{note.Path: true}, map[string]bool{}, []string{note.Path}, []map[string]string{}, false
	for depth := 0; depth < hops; depth++ {
		next := []string{}
		for _, source := range frontier {
			for _, link := range append(append([]domain.NoteLink{}, out[source]...), incoming[source]...) {
				if link.Status != "resolved" {
					continue
				}
				a, b := link.SourcePath, link.TargetPath
				for _, c := range []string{a, b} {
					if !seen[c] {
						if len(seen) == 50 {
							truncated = true
						} else {
							seen[c], next = true, append(next, c)
						}
					}
				}
				if seen[a] && seen[b] && !edgeSeen[a+"\x00"+b] {
					edgeSeen[a+"\x00"+b] = true
					if len(edges) < 100 {
						edges = append(edges, map[string]string{"source": link.SourceNoteID, "target": link.TargetNoteID})
					} else {
						truncated = true
					}
				}
			}
		}
		sort.Strings(next)
		frontier = next
	}
	nodes := []noterender.Reference{}
	for _, n := range notes {
		if seen[n.Path] {
			r, err := renderReference(ctx, root, n)
			if err != nil {
				return noterender.FenceResult{ErrorCode: "graph_unavailable", NextAction: "pinax vault doctor"}
			}
			nodes = append(nodes, r)
		}
	}
	return noterender.FenceResult{Payload: map[string]any{"hops": hops, "nodes": nodes, "edges": edges}, Truncated: truncated}
}

var fenceHandlerScopes = map[string]string{"pinax-graph": ReaderScopeRelations, "pinax-board": ReaderScopeMetadata, "pinax-timeline": ReaderScopeMetadata, "pinax-database-view": ReaderScopeMetadata}

func (s *Service) buildFenceHandlers(ctx context.Context, root string, note domain.Note, notes []domain.Note) map[string]func(string) noterender.FenceResult {
	return map[string]func(string) noterender.FenceResult{
		"pinax-database-view": func(arg string) noterender.FenceResult { return s.renderDatabaseFence(root, arg, notes) },
		"pinax-graph":         func(arg string) noterender.FenceResult { return renderGraphFence(ctx, root, note, notes, arg) },
		"pinax-board": func(_ string) noterender.FenceResult {
			return noterender.FenceResult{ErrorCode: "board_not_found", NextAction: "pinax project list"}
		},
		"pinax-timeline": func(_ string) noterender.FenceResult {
			events, err := records.NewService(root).HistoryReadOnly(ctx)
			if err != nil {
				return noterender.FenceResult{ErrorCode: "timeline_unavailable", NextAction: "pinax record history <object-id>"}
			}
			rows := []map[string]any{}
			for _, e := range events {
				appendIf(&rows, e.ObjectID == note.ID, map[string]any{"op": e.Kind, "ref": note.ID, "revision": e.ContentRevision.Hash, "time": e.CreatedAt})
			}
			truncated := len(rows) > 100
			return noterender.FenceResult{Payload: pick(truncated, rows[max(len(rows)-100, 0):], rows), Truncated: truncated}
		},
	}
}
func (s *Service) buildScopedFenceHandlers(ctx context.Context, root string, note domain.Note, notes []domain.Note, scopes []string) map[string]func(string) noterender.FenceResult {
	allowed := map[string]func(string) noterender.FenceResult{}
	for name, h := range s.buildFenceHandlers(ctx, root, note, notes) {
		req, ok := fenceHandlerScopes[name]
		setIf(allowed, !ok || slices.Contains(scopes, req), name, h)
	}
	return allowed
}
func (s *Service) PruneTemplateRuns(_ context.Context, req RenderRunRequest) (domain.Projection, error) {
	return tryVault("template.runs.prune", req.VaultPath, false, func(root string) (domain.Projection, error) {
		name := tryV(cleanTemplateName(req.Template))
		scope := tryV(templateRenderRunScope(root, name))
		idx, _ := readJSONFile[renderRunIndex](filepath.Join(scope, "index.json"), nil)
		runs := append([]renderRunReceipt(nil), idx.Runs...)
		sort.SliceStable(runs, func(i, j int) bool { return runs[i].CreatedAt > runs[j].CreatedAt })
		keep := max(req.Keep, 0)
		del := pick(len(runs) > keep, runs[min(keep, len(runs)):], []renderRunReceipt{})
		p, _ := okProj("template.runs.prune", "Render run prune plan generated.", map[string]any{"delete_candidates": del}, "template", name, "keep", intFact(keep), "dry_run", boolFact(req.DryRun || !req.Yes), "delete_candidates", intFact(len(del)))
		if req.DryRun || !req.Yes {
			return p, nil
		}
		for _, r := range del {
			_ = os.RemoveAll(filepath.Join(scope, r.RunID))
		}
		rem, allowed, aliases := runs[:min(keep, len(runs))], map[string]bool{}, map[string]string{}
		for _, r := range rem {
			allowed[r.RunID] = true
		}
		for k, id := range idx.Aliases {
			setIf(aliases, allowed[id], k, id)
		}
		idx.Runs, idx.Aliases, idx.Latest = rem, aliases, ""
		if len(rem) > 0 {
			idx.Latest = rem[0].RunID
		}
		tryOK(writeJSONAsset(filepath.Join(scope, "index.json"), idx))
		p.Summary, p.Facts["dry_run"] = "Render run pruned.", "false"
		return p, nil
	})
}
func (s *Service) RepairTemplateRuns(_ context.Context, req RenderRunRequest) (domain.Projection, error) {
	return tryVault("template.runs.repair", req.VaultPath, false, func(root string) (domain.Projection, error) {
		base, repaired := filepath.Join(root, ".pinax", "renders", "templates"), 0
		_ = filepath.WalkDir(base, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || !d.IsDir() || p == base {
				return nil
			}
			entries, err := os.ReadDir(p)
			if err != nil {
				return filepath.SkipDir
			}
			runs := []renderRunReceipt{}
			for _, e := range entries {
				if e.IsDir() {
					if r, err := readJSONFile[renderRunReceipt](filepath.Join(p, e.Name(), "receipt.json"), nil); err == nil {
						runs = append(runs, r)
					}
				}
			}
			if len(runs) > 0 {
				sort.SliceStable(runs, func(i, j int) bool { return runs[i].CreatedAt > runs[j].CreatedAt })
				idx := renderRunIndex{SchemaVersion: renderRunSchemaVersion, Latest: runs[0].RunID, Aliases: map[string]string{}, Runs: runs}
				for _, r := range runs {
					setIf(idx.Aliases, r.Name != "", r.Name, r.RunID)
				}
				if writeJSONAsset(filepath.Join(p, "index.json"), idx) == nil {
					repaired++
				}
			}
			return filepath.SkipDir
		})
		return okProj("template.runs.repair", "Render run index repaired.", nil, "scopes", intFact(repaired))
	})
}
func saveTemplateRenderRun(root string, req TemplateRequest, body string) (renderRunReceipt, error) {
	return tryErrV(func() renderRunReceipt {
		name := tryV(cleanTemplateName(req.Name))
		args := map[string]string{}
		setNonEmptyFacts(args, "title", req.Title, "project", req.Project, "tags", strings.Join(req.Tags, ","))
		for k, v := range req.Vars {
			args["var."+k] = v
		}
		return tryV(saveRenderRun(tryV(templateRenderRunScope(root, name)), renderRunReceipt{Command: "template.render", Template: name, Name: req.SaveRun, Args: args}, body))
	})
}
func saveNoteRenderRun(root, notePath, name, body string) (renderRunReceipt, error) {
	return tryErrV(func() renderRunReceipt {
		return tryV(saveRenderRun(tryV(noteRenderRunScope(root, notePath)), renderRunReceipt{Command: "note.refresh", TargetNote: notePath, Name: name}, body))
	})
}
func loadTemplateRunArgs(root, templateName, ref string) (map[string]string, renderRunReceipt, error) {
	return tryErrV2(func() (map[string]string, renderRunReceipt) {
		run := tryV(resolveRenderRun(tryV(templateRenderRunScope(root, templateName)), ref))
		return run.Args, run
	})
}
func loadNoteRenderedSnapshot(root, notePath, ref string) (string, renderRunReceipt, error) {
	return tryErrV2(func() (string, renderRunReceipt) {
		scope := tryV(noteRenderRunScope(root, notePath))
		run := tryV(resolveRenderRun(scope, ref))
		out := string(tryV(os.ReadFile(filepath.Join(scope, run.RunID, "rendered.md"))))
		tryCheck(hashString(out) != run.RenderedHash, "render_snapshot_corrupt", "Rendered snapshot hash does not match", "Run template runs repair to check the render run index")
		return out, run
	})
}
func listScopeRenderRuns(scope string, err error) ([]renderRunReceipt, error) {
	if err != nil {
		return nil, err
	}
	idx, err := readJSONFile[renderRunIndex](filepath.Join(scope, "index.json"), nil)
	if errors.Is(err, os.ErrNotExist) {
		return []renderRunReceipt{}, nil
	}
	return idx.Runs, err
}
func listTemplateRenderRuns(root, templateName string) ([]renderRunReceipt, error) {
	return listScopeRenderRuns(templateRenderRunScope(root, templateName))
}
func listNoteRenderRuns(root, notePath string) ([]renderRunReceipt, error) {
	return listScopeRenderRuns(noteRenderRunScope(root, notePath))
}
func saveRenderRun(scope string, r renderRunReceipt, body string) (renderRunReceipt, error) {
	return tryErrV(func() renderRunReceipt {
		now := time.Now().UTC()
		sum := sha256.Sum256([]byte(now.Format(time.RFC3339Nano) + r.Name + r.Command + body))
		r.SchemaVersion, r.CreatedAt, r.RenderedPath, r.RenderedHash, r.RunID = renderRunSchemaVersion, now.Format(time.RFC3339), "rendered.md", hashString(body), "run_"+now.Format("20060102T150405Z")+"_"+hex.EncodeToString(sum[:])[:8]
		out := pick(len(r.Args) > 0, make(map[string]string, len(r.Args)), map[string]string(nil))
		for k, v := range r.Args {
			lo := strings.ToLower(k)
			out[k] = pick(strings.Contains(lo, "token") || strings.Contains(lo, "secret") || strings.Contains(lo, "password") || strings.Contains(lo, "authorization") || strings.Contains(lo, "cookie"), "[REDACTED]", v)
		}
		r.Args = out
		dir := filepath.Join(scope, r.RunID)
		tryOK(os.MkdirAll(dir, 0o755))
		tryOK(os.WriteFile(filepath.Join(dir, "rendered.md"), []byte(body), 0o644))
		tryOK(writeJSONAsset(filepath.Join(dir, "receipt.json"), r))
		idx, _ := readJSONFile[renderRunIndex](filepath.Join(scope, "index.json"), nil)
		idx.SchemaVersion, idx.Latest, idx.Runs = trimmedOr(idx.SchemaVersion, renderRunSchemaVersion), r.RunID, append([]renderRunReceipt{r}, idx.Runs...)
		if idx.Aliases == nil {
			idx.Aliases = map[string]string{}
		}
		setIf(idx.Aliases, r.Name != "", r.Name, r.RunID)
		tryOK(writeJSONAsset(filepath.Join(scope, "index.json"), idx))
		return r
	})
}
func resolveRenderRun(scope, ref string) (renderRunReceipt, error) {
	return tryErrV(func() renderRunReceipt {
		idx := tryV(readJSONFile[renderRunIndex](filepath.Join(scope, "index.json"), nil))
		needle := strings.TrimSpace(ref)
		needle = pick(needle == "" || needle == "latest", idx.Latest, trimmedOr(idx.Aliases[needle], needle))
		for _, r := range idx.Runs {
			if r.RunID == needle || r.Name == needle {
				return r
			}
		}
		panic(tryBail{cmdErr("render_run_not_found", "Render run not found", "Use template inspect --runs or note show --runs to view available runs")})
	})
}
func templateRenderRunScope(root, templateName string) (string, error) {
	return tryErrV(func() string {
		return tryV(safeJoin(root, filepath.ToSlash(filepath.Join(".pinax", "renders", "templates", tryV(cleanTemplateName(templateName))))))
	})
}
func noteRenderRunScope(root, notePath string) (string, error) {
	mirror := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(notePath), "notes/"), filepath.Ext(notePath))
	if mirror == "" || strings.HasPrefix(mirror, "../") || strings.Contains(mirror, "/../") {
		return "", cmdErr("render_scope_invalid", "Render run note scope is invalid", "Use a note path inside the vault")
	}
	return safeJoin(root, filepath.ToSlash(filepath.Join(".pinax", "renders", mirror)))
}
func applyTemplateRunArgs(req TemplateRequest, args map[string]string) TemplateRequest {
	req.Title, req.Project = trimmedOr(req.Title, args["title"]), trimmedOr(req.Project, args["project"])
	if len(req.Tags) == 0 && args["tags"] != "" {
		req.Tags = strings.Split(args["tags"], ",")
	}
	if req.Vars == nil {
		req.Vars = map[string]string{}
	}
	for k, v := range args {
		if name, ok := strings.CutPrefix(k, "var."); ok && req.Vars[name] == "" {
			req.Vars[name] = v
		}
	}
	return req
}
func hashString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:])
}
