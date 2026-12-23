package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/pinax/internal/app/searchops"
	"github.com/yeisme/pinax/internal/app/templateops"
	pinaxassets "github.com/yeisme/pinax/internal/assets"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
	noteindex "github.com/yeisme/pinax/internal/index"
	notesearch "github.com/yeisme/pinax/internal/search"
	"github.com/yeisme/pinax/internal/templateengine"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

type Service struct {
	versionBackend    pinaxversion.VersionBackend
	identityAllocator *identity.Allocator
	now               func() time.Time
}

func NewService() *Service { return NewServiceWithVersionBackend(pinaxversion.NewLocalBackend()) }
func NewServiceWithVersionBackend(backend pinaxversion.VersionBackend) *Service {
	if backend == nil {
		backend = pinaxversion.NewLocalBackend()
	}
	return &Service{versionBackend: backend, identityAllocator: identity.NewAllocator(), now: func() time.Time { return time.Now().UTC() }}
}
func (s *Service) WithNowFunc(now func() time.Time) *Service {
	if now != nil {
		s.now = now
	}
	return s
}
func (s *Service) currentTimeUTC() time.Time {
	if s.now == nil {
		return time.Now().UTC()
	}
	return s.now().UTC()
}

type noteTemplateResolution struct {
	doc         templateengine.TemplateDocument
	pathPattern string
	overrides   []string
	meta        templateengine.Metadata
	source      string
	hasDefaults bool
}

func resolveNoteTemplate(root string, req *CreateNoteRequest) (string, noteTemplateResolution, error) {
	templateName := strings.TrimSpace(req.Template)
	var res noteTemplateResolution
	if templateName == "" {
		return "", res, nil
	}
	doc, err := parseTemplateForProjection(root, templateName)
	if err != nil {
		return templateName, res, err
	} else if templateDocumentIsDesignDraft(doc) {
		return templateName, res, cmdErr("template_design_not_executable", "Template is still a draft and cannot be used for note creation", "Publish the draft as an executable schema_version: pinax.template.v2 template first")
	}
	res.doc, res.pathPattern, res.hasDefaults = doc, doc.Metadata.Output.PathPattern, len(doc.Metadata.Defaults) > 0
	res.meta, res.source = templateProjectionMetadata(root, templateName, doc.Metadata)
	defaults := doc.Metadata.Defaults
	for _, kv := range []struct {
		dst *string
		key string
	}{{&req.Kind, "kind"}, {&req.Status, "status"}} {
		if d := defaults[kv.key]; d != "" {
			if *kv.dst == "" {
				*kv.dst = d
			} else if *kv.dst != d {
				res.overrides = append(res.overrides, kv.key)
			}
		}
	}
	if req.Dir != "" || req.Folder != "" || req.Slug != "" || req.Project != "" {
		res.overrides = append(res.overrides, "path")
	}
	if defaults["tags"] != "" {
		if len(req.Tags) == 0 {
			var tagErr *domain.CommandError
			if req.Tags, tagErr = normalizeTagsForWrite(splitCommaValues(defaults["tags"])); tagErr != nil {
				return templateName, res, tagErr
			}
		} else {
			res.overrides = append(res.overrides, "tags")
		}
	}
	return templateName, res, nil
}
func resolveNewNotePath(root string, req CreateNoteRequest, templateDoc templateengine.TemplateDocument, templatePathPattern string) (string, error) {
	if templatePathPattern != "" && req.Dir == "" && req.Folder == "" && req.Slug == "" && req.Project == "" {
		rel, err := renderTemplateOutputPath(templateDoc, req)
		if err != nil {
			return "", err
		}
		return nextNotePath(root, rel)
	}
	prefix, err := noteCreatePrefix(root, req)
	if err != nil {
		return "", err
	}
	slug := firstNonEmpty(req.Slug, slugify(req.Title), deterministicShortID(req.Title))
	if err := validateNoteSlug(slug); err != nil {
		return "", err
	}
	return nextNotePath(root, filepath.ToSlash(filepath.Join(prefix, slug+".md")))
}
func (s *Service) allocateObjectID(kind identity.ObjectKind, root, locator string) (string, error) {
	if !kind.Valid() {
		return "", fmt.Errorf("invalid object kind %q", kind)
	}
	if s.identityAllocator == nil {
		s.identityAllocator = identity.NewAllocator()
	}
	id, err := s.identityAllocator.Allocate(string(kind) + ":create:" + root + ":" + filepath.ToSlash(locator))
	return id.String(), err
}

type noteLinkGraph struct {
	notes              []domain.Note
	outgoing, incoming map[string][]domain.NoteLink
}

func writeReceipt(root, kind string, payload map[string]any) (string, error) {
	now := time.Now().UTC()
	rel := filepath.ToSlash(filepath.Join(".pinax", "receipts", fmt.Sprintf("%s-%s.json", kind, now.Format("20060102T150405Z"))))
	payload["schema_version"], payload["kind"], payload["created_at"] = "pinax.receipt.v1", kind, now.Format(time.RFC3339)
	return rel, writeJSONAsset(filepath.Join(root, filepath.FromSlash(rel)), payload)
}
func copyFileContents(source, target string) error {
	b, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, b, 0o644)
}
func (s *Service) ListNotes(ctx context.Context, req VaultRequest) (domain.Projection, error) {
	return s.ListNotesQuery(ctx, NoteListRequest{VaultPath: req.VaultPath})
}
func (s *Service) ListNotesQuery(_ context.Context, req NoteListRequest) (domain.Projection, error) {
	return runVault("note.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		if periodAfter := must1(noteListPeriodUpdatedAfter(s.currentTimeUTC(), req.Period, req.UpdatedAfter)); periodAfter != "" {
			req.UpdatedAfter = periodAfter
		}
		facts := must1(scanNoteFacts(root))
		notes := make([]domain.Note, 0, len(facts))
		for _, f := range ordinaryNoteFacts(facts) {
			appendIf(&notes, (req.Status == "discarded" || f.note.Status != "discarded") && noteMatchesQuery(f.note, req), f.note)
		}
		sortNotes(notes, req)
		total := len(notes)
		if req.Limit > 0 && len(notes) > req.Limit {
			notes = notes[:req.Limit]
		}
		properties := must1(selectedNoteProperties(notes, req.Properties, req.StrictProperties))
		sortFact := pick(req.Recent || req.Sort == "" || req.Sort == "updated", "updated", req.Sort)
		data := map[string]any{"notes": notes, "filters": req, "total": total, "returned": len(notes)}
		if len(req.Properties) > 0 {
			data["properties"] = properties
		}
		p, _ := okProj("note.list", "Local notes listed.", data, "notes", intFact(len(notes)), "count", intFact(len(notes)), "total", intFact(total), "returned", intFact(len(notes)), "sort", sortFact, "filter.tag", strings.Join(req.Tags, ","), "filter.project", req.Project, "filter.group", req.Group, "filter.folder", req.Folder, "filter.kind", req.Kind, "filter.status", req.Status, "filter.created_after", req.CreatedAfter, "filter.updated_after", req.UpdatedAfter, "filter.updated_before", req.UpdatedBefore, "filter.period", req.Period, "filter.path_prefix", req.PathPrefix, "properties", strings.Join(req.Properties, ","))
		setIf(p.Facts, req.Recent, "recent", "true")
		return p, nil
	})
}
func noteListPeriodUpdatedAfter(now time.Time, period, explicitUpdatedAfter string) (string, error) {
	if period = strings.TrimSpace(period); period == "" {
		return strings.TrimSpace(explicitUpdatedAfter), nil
	} else if strings.TrimSpace(explicitUpdatedAfter) != "" {
		return "", cmdErr("note_list_period_conflict", "--period and --updated-after cannot be used together", "Use either pinax note list --period daily or pinax note list --updated-after <date>")
	}
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case "5h":
		return now.Add(-5 * time.Hour).Format(time.RFC3339), nil
	case "daily", "day", "today":
		return dayStart.Format(time.RFC3339), nil
	case "weekly", "week", "this-week":
		return dayStart.AddDate(0, 0, -((int(now.Weekday()) + 6) % 7)).Format(time.RFC3339), nil
	case "monthly", "month", "this-month":
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339), nil
	default:
		return "", cmdErr("note_list_period_invalid", "Invalid note list period: "+period, "Use one of: 5h, daily, weekly, monthly")
	}
}
func selectedNoteProperties(notes []domain.Note, names []string, strict bool) (map[string]map[string]domain.PropertyValue, error) {
	cleaned := make([]string, 0, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			cleaned = append(cleaned, n)
		}
	}
	if len(cleaned) == 0 {
		return nil, nil
	}
	found, out := map[string]bool{}, map[string]map[string]domain.PropertyValue{}
	for _, note := range notes {
		values, sel := noteindex.ExtractProperties(note), map[string]domain.PropertyValue{}
		for _, n := range cleaned {
			if v, ok := values[n]; ok {
				sel[n], found[n] = v, true
			}
		}
		out[note.Path] = sel
	}
	if strict {
		var missing []string
		for _, n := range cleaned {
			appendIf(&missing, !found[n], n)
		}
		if len(missing) > 0 {
			return nil, cmdErr("property_not_found", "Property not found: "+strings.Join(missing, ","), "Run pinax database schema infer --vault <vault> to view available properties")
		}
	}
	return out, nil
}
func (s *Service) ListDimension(_ context.Context, req VaultRequest, dimension string) (domain.Projection, error) {
	cmd := dimension + ".list"
	return runVault(cmd, req.VaultPath, false, func(root string) (domain.Projection, error) {
		notes, counts := must1(scanNotes(root)), map[string]int{}
		for _, note := range notes {
			for _, v := range noteDimensionValues(note, dimension) {
				counts[v]++
			}
		}
		items := make([]domain.DimensionCount, 0, len(counts))
		for v, c := range counts {
			items = append(items, domain.DimensionCount{Value: v, Count: c})
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].Count == items[j].Count {
				return items[i].Value < items[j].Value
			}
			return items[i].Count > items[j].Count
		})
		return okProj(cmd, "Organize views listed.", map[string]any{"dimension": dimension, "items": items}, "dimension", dimension, "dimensions", intFact(len(items)), "notes", intFact(len(notes)))
	})
}
func (s *Service) SaveView(_ context.Context, req ViewRequest) (domain.Projection, error) {
	return runVault("view.save", req.VaultPath, false, func(root string) (domain.Projection, error) {
		name := must1(mustNonEmpty(req.Name, "view_name_required", "view save requires a name", "pinax view save <name> --vault <vault>"))
		registry := must1(loadSavedViews(root))
		view := domain.SavedView{Name: name, Tags: cleanTags(req.Tags), Group: strings.TrimSpace(req.Group), Folder: strings.TrimSpace(req.Folder), Kind: strings.TrimSpace(req.Kind), Status: strings.TrimSpace(req.Status), Sort: normalizedListSort(req.Sort), Limit: req.Limit, CreatedAfter: req.CreatedAfter, UpdatedBefore: req.UpdatedBefore, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
		upsertSavedView(&registry, view)
		checkErr(saveSavedViews(root, registry))
		return projWith("view.save", "View saved.", map[string]any{"view": view}, []string{".pinax/views.json"}, nil, "view", name, "views", intFact(len(registry.Views)))
	})
}
func (s *Service) ListViews(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("view.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		registry := must1(loadSavedViews(root))
		return okProj("view.list", "Views listed.", registry, "views", intFact(len(registry.Views)))
	})
}
func (s *Service) ShowView(ctx context.Context, req ViewRequest) (domain.Projection, error) {
	return runVault("view.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		v, ok := findSavedView(must1(loadSavedViews(root)), req.Name)
		bailIf(!ok, "view_not_found", "Saved view not found", "pinax view list --vault <vault>")
		p, err := s.ListNotesQuery(ctx, NoteListRequest{VaultPath: root, Tags: v.Tags, Group: v.Group, Folder: v.Folder, Kind: v.Kind, Status: v.Status, CreatedAfter: v.CreatedAfter, UpdatedBefore: v.UpdatedBefore, Sort: v.Sort, Limit: v.Limit})
		p.Command, p.Summary, p.Facts["view"], p.Data = "view.show", "View queried.", v.Name, map[string]any{"view": v, "result": p.Data}
		return p, err
	})
}
func (s *Service) DeleteView(_ context.Context, req ViewRequest) (domain.Projection, error) {
	return runVault("view.delete", req.VaultPath, false, func(root string) (domain.Projection, error) {
		bailIf(!req.Yes, "approval_required", "view delete requires --yes", "Add --yes after confirming")
		registry := must1(loadSavedViews(root))
		idx := slices.IndexFunc(registry.Views, func(v domain.SavedView) bool { return v.Name == strings.TrimSpace(req.Name) })
		removed := idx >= 0
		if removed {
			registry.Views = slices.Delete(registry.Views, idx, idx+1)
		}
		checkErr(saveSavedViews(root, registry))
		return projWith("view.delete", "View deleted.", nil, []string{".pinax/views.json"}, nil, "view", req.Name, "removed", boolFact(removed), "views", intFact(len(registry.Views)))
	})
}
func noteDimensionValues(note domain.Note, dimension string) []string {
	switch dimension {
	case "tag":
		return cleanTags(noteAllTags(note))
	case "folder":
		if strings.TrimSpace(note.Folder) != "" {
			return []string{note.Folder}
		}
		if dir := filepath.ToSlash(filepath.Dir(note.Path)); dir != "." {
			return []string{strings.TrimPrefix(dir, "notes/")}
		}
	case "kind":
		return []string{strings.TrimSpace(note.Kind)}
	case "group":
		return []string{strings.TrimSpace(note.Project)}
	}
	return []string{""}
}
func loadSavedViews(root string) (domain.SavedViewRegistry, error) {
	fallback := domain.SavedViewRegistry{SchemaVersion: "pinax.views.v1", Views: []domain.SavedView{}}
	reg, ok, err := readJSONFileOptional(filepath.Join(root, ".pinax", "views.json"), fallback)
	if err != nil || !ok {
		return fallback, err
	}
	reg.SchemaVersion = trimmedOr(reg.SchemaVersion, "pinax.views.v1")
	if reg.Views == nil {
		reg.Views = []domain.SavedView{}
	}
	return reg, nil
}
func saveSavedViews(root string, reg domain.SavedViewRegistry) error {
	reg.SchemaVersion = trimmedOr(reg.SchemaVersion, "pinax.views.v1")
	if reg.Views == nil {
		reg.Views = []domain.SavedView{}
	}
	sort.Slice(reg.Views, func(i, j int) bool { return reg.Views[i].Name < reg.Views[j].Name })
	return writeJSONAsset(filepath.Join(root, ".pinax", "views.json"), reg)
}
func upsertSavedView(reg *domain.SavedViewRegistry, view domain.SavedView) {
	if idx := slices.IndexFunc(reg.Views, func(v domain.SavedView) bool { return v.Name == view.Name }); idx >= 0 {
		reg.Views[idx] = view
		return
	}
	reg.Views = append(reg.Views, view)
}
func findSavedView(reg domain.SavedViewRegistry, name string) (domain.SavedView, bool) {
	if idx := slices.IndexFunc(reg.Views, func(v domain.SavedView) bool { return v.Name == strings.TrimSpace(name) }); idx >= 0 {
		return reg.Views[idx], true
	}
	return domain.SavedView{}, false
}
func normalizedListSort(sortMode string) string {
	switch s := strings.TrimSpace(sortMode); s {
	case "path", "title":
		return s
	default:
		return "updated"
	}
}
func (s *Service) CreateNote(ctx context.Context, req CreateNoteRequest) (domain.Projection, error) {
	return runVault("note.new", req.VaultPath, false, func(root string) (domain.Projection, error) {
		req.Title = must1(mustNonEmpty(req.Title, "title_required", "note new requires a title", "pinax note new <title> --vault <vault>"))
		safeTags, tagErr := normalizeTagsForWrite(req.Tags)
		checkCmdErr(tagErr)
		req.Tags = safeTags
		templateName, tmpl := must2(resolveNoteTemplate(root, &req))
		body, folder, kind := must1(noteBodyFromRequest(req)), must1(validateOptionalNoteFolder(req.Folder)), strings.TrimSpace(req.Kind)
		rel := must1(resolveNewNotePath(root, req, tmpl.doc, tmpl.pathPattern))
		if planned := filepath.ToSlash(strings.TrimSpace(req.PlannedPath)); planned != "" {
			bailIf(filepath.Ext(planned) != ".md", "note_path_invalid", "Planned note path must use the .md extension", "")
			mustNotExist(must1(safeJoin(root, planned)), "note_path_conflict", "Planned note path already exists", "Reconcile the original operation before creating a new identity")
			rel = planned
		}
		if body == "" {
			body = "# " + req.Title + "\n"
		}
		if strings.TrimSpace(req.Template) != "" && req.Body == "" && req.SourcePath == "" && req.StdinBody == "" {
			body = must1(s.renderTemplateBody(ctx, root, TemplateRequest{VaultPath: root, Name: req.Template, Title: req.Title, Project: req.Project, Tags: req.Tags, Vars: req.Vars}, true))
		}
		noteID := strings.TrimSpace(req.ObjectID)
		if noteID != "" {
			if _, err := identity.ParseObjectID(noteID); err != nil {
				bailErr("note_id_invalid", "Planned note identity is invalid", "")
			}
		} else {
			noteID = must1(s.allocateObjectID(identity.KindNote, root, rel))
		}
		now, tags := time.Now().UTC().Format(time.RFC3339), cleanTags(req.Tags)
		content := buildNoteContentWithObjectID(noteID, req.Title, req.Project, folder, kind, tags, req.Status, now, body)
		note := domain.Note{ID: noteID, Title: req.Title, Path: rel, Tags: tags, Body: strings.TrimSpace(body), Project: req.Project, Folder: folder, Kind: kind, Status: req.Status, CreatedAt: now, UpdatedAt: now}
		data := map[string]any{"note": note, "planned_path": rel, "frontmatter_preview": strings.SplitN(content, "---\n\n", 2)[0] + "---", "body_preview": strings.TrimSpace(body)}
		p, _ := projWith("note.new", "Note created.", data, nil, acts("show", fmt.Sprintf("pinax note show %s --vault %s", shellQuote(noteID), shellQuote(root)), "open", fmt.Sprintf("pinax note open %s --vault %s", shellQuote(noteID), shellQuote(root))), "path", rel, "planned_path", rel, "title", req.Title, "note_id", noteID, "project", req.Project, "group", req.Project, "folder", folder, "kind", kind, "status", req.Status)
		p.Facts["tags"] = strings.Join(tags, ",")
		if templateName != "" {
			p.Facts["template"], p.Facts["template_use_id"], p.Facts["effective_path"] = templateName, deterministicShortID(templateName+":"+rel), rel
			setNonEmptyFacts(p.Facts, "scenario_id", tmpl.meta.ScenarioID, "template_pack", tmpl.meta.Pack.ID, "proof_gate.status", tmpl.meta.ProofGate.Status, "template.path_pattern", tmpl.pathPattern, "template.overrides", strings.Join(tmpl.overrides, ","))
			setIf(p.Facts, tmpl.hasDefaults, "template.defaults_source", templateName)
			nextActions := append(templateMetadataActions(tmpl.meta.AfterCreateActions), p.Actions...)
			data["template_use"], p.Actions = map[string]any{"template_use_id": p.Facts["template_use_id"], "template": templateName, "template_pack": tmpl.meta.Pack.ID, "scenario_id": tmpl.meta.ScenarioID, "effective_path": rel, "source": tmpl.source, "proof_gate": tmpl.meta.ProofGate, "next_actions": nextActions, "after_create_actions": tmpl.meta.AfterCreateActions}, nextActions
		}
		if req.DryRun {
			p.Summary, p.Facts["ledger_status"], p.Facts["record_event"], p.Facts["version_backend"] = "Note create plan generated.", "preview", string(domain.RecordEventNoteCreated), "none"
			return p, nil
		}
		checkErr(ensureVaultAssets(root))
		path := must1(safeJoin(root, rel))
		checkErr(os.MkdirAll(filepath.Dir(path), 0o755))
		checkErr(atomicWriteFile(path, []byte(content), 0o644))
		p.Facts["writes"], p.Facts["readback_status"] = "true", "unknown"
		if saved, readErr := os.ReadFile(path); readErr != nil || string(saved) != content {
			e := cmdErr("note_readback_failed", "Note write completed but readback could not be verified", "Inspect the returned note_id before creating another note")
			return savedNoteFailure(p, e), e
		}
		p.Facts["readback_status"] = "verified"
		dailyIndexRel, dailyErr := appendDailyIndex(root, domain.Note{ID: noteID, Title: req.Title, Path: rel, Tags: tags, Project: req.Project, Folder: folder, Kind: kind, Status: req.Status}, s.currentTimeUTC())
		if dailyErr != nil {
			if code := templateengine.ErrorCode(dailyErr); strings.HasPrefix(code, "managed_block_") {
				p.Status, p.Facts["daily_index"], p.Facts["daily_index_status"] = "partial", dailyIndexRel, code
				p.Actions = append(p.Actions, act("upgrade_daily_template", fmt.Sprintf("pinax journal daily show --template journal.daily --vault %s --json", shellQuote(root))))
			} else {
				return savedNoteFailure(p, dailyErr), dailyErr
			}
		} else if dailyIndexRel != "" {
			p.Facts["daily_index"], p.Facts["daily_index_status"] = dailyIndexRel, "updated"
		}
		if err := refreshNoteIndex(root, note); err != nil {
			return savedNoteFailure(p, err), err
		}
		p.Facts["index_updated"], p.Evidence = "true", []string{dailyIndexRel, ".pinax/index.sqlite"}
		recordEvent, err := appendNoteRecordEvent(ctx, root, domain.RecordEventNoteCreated, trimmedOr(req.RecordIdempotencyKey, "note.new:"+note.ID+":"+rel), note, "", func(event *domain.RecordEvent) {
			for _, ev := range req.RecordEvidence {
				if v := strings.TrimSpace(ev); v != "" {
					event.Evidence = append(event.Evidence, v)
				}
			}
		})
		if err != nil {
			return savedNoteFailure(p, err), err
		}
		applyRecordEventFacts(&p, recordEvent)
		eventFacts := map[string]string{"path": rel, "title": req.Title}
		if templateName != "" {
			eventFacts["template"], eventFacts["template_use_id"], eventFacts["scenario_id"] = templateName, p.Facts["template_use_id"], tmpl.meta.ScenarioID
		}
		appendEventWarned(root, "note.new", "success", eventFacts)
		return p, nil
	})
}
func savedNoteFailure(saved domain.Projection, err error) domain.Projection {
	failed := errorProjection("note.new", err)
	failed.Summary, failed.Facts, failed.Actions, failed.Evidence = "Note saved; follow-up incomplete. Inspect this note before retrying.", saved.Facts, saved.Actions, []string{saved.Facts["path"]}
	return failed
}

type resolverNoteAmbiguousError struct {
	*domain.CommandError
	Result ResolverResult
}

func (e *resolverNoteAmbiguousError) Unwrap() error { return e.CommandError }
func strongestResolverResult(result ResolverResult) ResolverResult {
	if len(result.Candidates) <= 1 {
		return result
	}
	best := result.Candidates[0].Score
	for _, c := range result.Candidates[1:] {
		best = max(best, c.Score)
	}
	strongest := make([]domain.VaultObjectCandidate, 0, len(result.Candidates))
	for _, c := range result.Candidates {
		appendIf(&strongest, c.Score == best, c)
	}
	result.Candidates, result.Facts.Candidates, result.Facts.Ambiguous, result.Facts.MatchField = strongest, len(strongest), len(strongest) > 1, ""
	if len(strongest) > 0 && len(strongest[0].MatchFields) > 0 {
		result.Facts.MatchField = strongest[0].MatchFields[0]
	}
	return result
}
func (s *Service) ResolveNote(ctx context.Context, req ShowNoteRequest) (domain.Note, error) {
	note, _, err := s.ResolveNoteWithResolver(ctx, req)
	return note, err
}
func (s *Service) ResolveNoteWithResolver(ctx context.Context, req ShowNoteRequest) (note domain.Note, result ResolverResult, err error) {
	err = runErr(func() error {
		root := must1(cleanVaultPath(req.VaultPath))
		result = strongestResolverResult(must1(s.ResolveVaultObject(ctx, ResolverRequest{VaultPath: root, Query: req.NoteRef, Scope: "registered", Kind: "note"})))
		if len(result.Candidates) > 1 {
			return &resolverNoteAmbiguousError{CommandError: cmdErr("note_ref_ambiguous", "Note reference has multiple candidates", "Retry with a note_id or full path"), Result: result}
		}
		bailIf(len(result.Candidates) == 0, "note_not_found", "Note not found", "Run pinax note list to view available notes")
		notes := must1(scanNotes(root))
		idx := slices.IndexFunc(notes, func(n domain.Note) bool { return n.Path == result.Candidates[0].Path })
		bailIf(idx < 0, "note_not_found", "Note not found", "Run pinax index refresh, then retry")
		note = notes[idx]
		return nil
	})
	return note, result, err
}
func (s *Service) ShowNote(ctx context.Context, req ShowNoteRequest) (domain.Note, error) {
	return s.ResolveNote(ctx, req)
}
func (s *Service) ShowNoteProjection(ctx context.Context, req ShowNoteRequest) (domain.Projection, error) {
	return runVault("note.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		note, res, err := s.ResolveNoteWithResolver(ctx, req)
		if err != nil {
			p := errorProjection("note.show", err)
			if amb, ok := err.(*resolverNoteAmbiguousError); ok {
				p.Data, p.Facts["candidates"] = map[string]any{"candidates": amb.Result.Candidates}, intFact(len(amb.Result.Candidates))
			}
			return p, err
		}
		view := trimmedOr(req.View, "source")
		display, displayErr := parseNoteDisplayKind(req.Display)
		checkCmdErr(displayErr)
		body, queryCount, snapshotRunID := note.Body, 0, ""
		queryFacts, renderRuns, embeddedAssets, databaseTabs := map[string]map[string]string{}, []renderRunReceipt{}, []pinaxassets.EmbeddedAssetPreview{}, []domain.DatabaseTab{}
		if req.Runs {
			renderRuns = must1(listNoteRenderRuns(root, note.Path))
		}
		if view == "rendered" {
			if req.Snapshot != "" {
				snapshot, run := must2(loadNoteRenderedSnapshot(root, note.Path, req.Snapshot))
				body, snapshotRunID = snapshot, run.RunID
			} else {
				rendered, facts := must2(s.renderNoteQueryBlocks(ctx, root, note.Body))
				body, queryCount, queryFacts, databaseTabs = rendered.Body, rendered.QueryCount, facts, rendered.DatabaseTabs
			}
			if req.EmbedAttachments != "" {
				preview := must1(pinaxassets.RenderEmbeddedPreview(pinaxassets.RenderPreviewRequest{Root: root, SourcePath: note.Path, Body: body, Mode: req.EmbedAttachments, MaxDepth: req.MaxEmbedDepth, MaxBytes: req.MaxEmbedBytes}))
				body, embeddedAssets = preview.Body, preview.EmbeddedAssets
			}
		} else if view != "source" {
			bailErr("note_view_invalid", "note show --view only supports source or rendered", "Use --view source or --view rendered")
		}
		displayNote, exposure := buildNoteDisplay(note, display, domain.NoteExposureLocalDetail), "bounded_projection"
		if display == domain.NoteDisplayBody {
			displayNote.Body, exposure = body, "full"
		}
		data := map[string]any{"note": displayNote, "view": view, "query_facts": queryFacts, "render_runs": renderRuns}
		if len(embeddedAssets) > 0 {
			data["embedded_assets"] = embeddedAssets
		}
		if len(databaseTabs) > 0 {
			data["database_tabs"] = databaseTabs
		}
		p, _ := okProj("note.show", "Local note read.", data, "path", note.Path, "title", note.Title, "note_id", note.ID, "object_id", note.ID, "object_kind", "note", "view", view, "resolver.candidates", intFact(res.Facts.Candidates), "tags", strings.Join(cleanTags(note.Tags), ","), "query_count", intFact(queryCount), "display", string(display), "body_exposure", exposure, "snapshot", req.Snapshot, "run_id", snapshotRunID, "embed_attachments", req.EmbedAttachments)
		p.Facts["resolver.match_field"] = string(res.Facts.MatchField)
		setIf(p.Facts, req.Runs, "runs", intFact(len(renderRuns)))
		setIf(p.Facts, req.EmbedAttachments != "", "embedded_assets", intFact(len(embeddedAssets)))
		setIf(p.Facts, len(queryFacts) > 0, "queries", intFact(len(queryFacts)))
		setIf(p.Facts, len(databaseTabs) > 0, "database_tabs", intFact(len(databaseTabs)))
		return p, nil
	})
}
func (s *Service) RefreshNoteRendered(ctx context.Context, req NoteRefreshRequest) (domain.Projection, error) {
	return runVault("note.refresh", req.VaultPath, false, func(root string) (domain.Projection, error) {
		bailIf(!req.Yes, "approval_required", "Writing back rendered managed blocks requires --yes", "Add --yes after confirming")
		note := must1(s.ResolveNote(ctx, ShowNoteRequest{VaultPath: root, NoteRef: req.NoteRef}))
		rendered, facts := must2(s.renderNoteQueryBlocks(ctx, root, note.Body))
		if req.Snapshot != "" {
			snapshot, run := must2(loadNoteRenderedSnapshot(root, note.Path, req.Snapshot))
			rendered, facts = renderedNoteBody{Body: snapshot, ByName: map[string]string{"active": snapshot}}, map[string]map[string]string{"snapshot": {"run_id": run.RunID}}
		}
		bailIf(rendered.QueryCount == 0, "render_query_not_found", "No pinax-sql query block found in the note", "Add a ```pinax-sql <name> query block, then retry")
		updatedBody, changed := replaceManagedRenderBlocks(note.Body, rendered.ByName)
		bailIf(changed == 0, "render_block_not_found", "No writable pinax render managed block found", "Add <!-- pinax:render <name> start --> and end marker")
		path := must1(safeJoin(root, note.Path))
		content := string(must1(os.ReadFile(path)))
		newContent := strings.Replace(content, note.Body, updatedBody, 1)
		bailIf(newContent == content, "render_refresh_failed", "Cannot locate the rendered block to write back in the note body", "Check whether note frontmatter and body were modified externally")
		checkErr(os.WriteFile(path, []byte(newContent), 0o644))
		_ = refreshIndex(root)
		var savedRun *renderRunReceipt
		runSaved, runID, runName := "", "", ""
		if req.SaveRun != "" {
			run := must1(saveNoteRenderRun(root, note.Path, req.SaveRun, rendered.Body))
			savedRun, runSaved, runID, runName = &run, "true", run.RunID, run.Name
		}
		return projWith("note.refresh", "Rendered managed block refreshed.", map[string]any{"path": note.Path, "changed_blocks": changed, "query_facts": facts, "render_run": savedRun}, []string{note.Path}, nil, "path", note.Path, "view", "rendered", "changed_blocks", intFact(changed), "query_count", intFact(rendered.QueryCount), "run_saved", runSaved, "run_id", runID, "run_name", runName)
	})
}

type renderedNoteBody struct {
	Body         string
	ByName       map[string]string
	QueryCount   int
	DatabaseTabs []domain.DatabaseTab
}

var (
	noteQueryFencePattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile("(?ms)^```(pinax-sql|pinax-dataview)(?:[ \\t]+(?:name=)?([A-Za-z_][A-Za-z0-9_:-]*))?[ \\t]*\\n(.*?)\\n```[ \\t]*(?:\\n|$)")
	})
	noteDatabaseViewFencePattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile("(?ms)^```pinax-database-view(?:[ \\t]+([A-Za-z_][A-Za-z0-9_:-]*))?[ \\t]*\\n(?:([A-Za-z_][A-Za-z0-9_:-]*)[ \\t]*\\n)?```[ \\t]*(?:\\n|$)")
	})
	managedRenderBlockPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile("(?ms)<!-- pinax:render ([A-Za-z_][A-Za-z0-9_:-]*) start -->.*?<!-- pinax:render ([A-Za-z_][A-Za-z0-9_:-]*) end -->")
	})
	managedDataviewBlockPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile("(?ms)<!-- pinax:managed name=([A-Za-z_][A-Za-z0-9_:-]*) -->.*?<!-- /pinax:managed -->")
	})
)

func (s *Service) renderNoteQueryBlocks(ctx context.Context, root, body string) (renderedNoteBody, map[string]map[string]string, error) {
	byName, facts, databaseTabs, count := map[string]string{}, map[string]map[string]string{}, []domain.DatabaseTab{}, 0
	var firstErr error
	queryRe := noteQueryFencePattern()
	rendered := queryRe.ReplaceAllStringFunc(body, func(block string) string {
		if firstErr != nil {
			return block
		}
		m := queryRe.FindStringSubmatch(block)
		if len(m) < 4 {
			return block
		}
		kind, name, query := strings.TrimSpace(m[1]), trimmedOr(m[2], fmt.Sprintf("query%d", count+1)), strings.TrimSpace(m[3])
		var p domain.Projection
		var err error
		if kind == "pinax-dataview" {
			p, err = s.DataviewRun(ctx, DataviewRequest{VaultPath: root, Query: query, Limit: 50, LazyIndex: true})
		} else {
			p, err = s.QueryRun(ctx, QueryRequest{VaultPath: root, SQL: query, Limit: 50, LazyIndex: true})
		}
		if err != nil {
			firstErr = templateQueryCommandError(name, err)
			return block
		}
		md := templateops.QueryResultMarkdown(templateQueryResultFromProjection(p))
		byName[name], facts[name], count = md, p.Facts, count+1
		return md + "\n"
	})
	viewRe := noteDatabaseViewFencePattern()
	rendered = viewRe.ReplaceAllStringFunc(rendered, func(block string) string {
		if firstErr != nil {
			return block
		}
		m := viewRe.FindStringSubmatch(block)
		if len(m) < 3 {
			return block
		}
		name := trimmedOr(m[1], m[2])
		if name == "" {
			firstErr = cmdErr("database_tab_view_required", "pinax-database-view fence requires a saved view name", "Use ```pinax-database-view <name>")
			return block
		}
		p, err := s.RenderDatabaseView(ctx, ViewRequest{VaultPath: root, Name: name})
		if err != nil {
			firstErr = databaseTabCommandError(name, err)
			return block
		}
		tab := databaseTabFromProjection(name, p)
		md := databaseTabMarkdown(tab)
		databaseTabs, byName[name], facts[name], count = append(databaseTabs, tab), md, p.Facts, count+1
		return md + "\n"
	})
	if firstErr != nil {
		return renderedNoteBody{}, nil, firstErr
	}
	return renderedNoteBody{Body: rendered, ByName: byName, QueryCount: count, DatabaseTabs: databaseTabs}, facts, nil
}
func databaseTabCommandError(name string, err error) *domain.CommandError {
	var ce *domain.CommandError
	if errors.As(err, &ce) && ce.Code == "view_not_found" {
		return cmdErr("database_tab_view_not_found", "Database tab saved view not found: "+name, "Run pinax database view list --vault <vault>")
	}
	msg := "Database tab render failed: " + name
	if err != nil && err.Error() != "" {
		msg += ": " + err.Error()
	}
	return cmdErr("database_tab_render_failed", msg, "Run pinax database view render "+shellQuote(name)+" --vault <vault> --json")
}
func databaseTabFromProjection(name string, p domain.Projection) domain.DatabaseTab {
	data, _ := p.Data.(map[string]any)
	if tab, ok := data["database_tab"].(domain.DatabaseTab); ok {
		return tab
	}
	render, _ := data["render"].(domain.DatabaseViewRender)
	return domain.DatabaseTab{Name: name, View: p.Facts["view"], Display: trimmedOr(p.Facts["display"], render.Display), Rows: render.RowCount, Render: render, Facts: p.Facts}
}
func databaseTabMarkdown(tab domain.DatabaseTab) string {
	var b strings.Builder
	b.WriteString("### " + tab.Name + "\n\n")
	switch tab.Display {
	case "table":
		if tab.Render.Table != nil {
			b.WriteString(tableResultMarkdown(*tab.Render.Table))
		}
	case "list":
		for _, item := range tab.Render.List {
			b.WriteString("- " + item.Title)
			if item.Path != "" {
				b.WriteString(" (" + item.Path + ")")
			}
			b.WriteByte('\n')
		}
	case "board":
		for _, col := range tab.Render.Board.Columns {
			b.WriteString("#### " + col.ID + "\n")
			for _, item := range col.Items {
				b.WriteString("- " + item.Title + "\n")
			}
			b.WriteByte('\n')
		}
	case "calendar":
		for _, ev := range tab.Render.Calendar.Events {
			b.WriteString("- " + ev.Date + " - " + ev.Title + "\n")
		}
	}
	return strings.TrimSpace(b.String())
}
func buildNoteContentWithStatus(title, rel, project, folder, kind string, tags []string, status, now, body string) string {
	return buildNoteContentWithObjectID(legacyNoteIDForPath(rel), title, project, folder, kind, tags, status, now, body)
}
func tableResultMarkdown(res domain.TableResult) string {
	out := templateengine.QueryResult{Columns: res.Columns, Rows: make([]map[string]string, len(res.Rows))}
	for i, row := range res.Rows {
		values, base := make(map[string]string, len(res.Columns)), map[string]string{"title": row.Note.Title, "path": row.Note.Path, "status": row.Note.Status}
		for _, col := range res.Columns {
			if v, ok := row.Values[col]; ok {
				values[col] = v.String()
			} else if v, ok := base[col]; ok {
				values[col] = v
			}
		}
		out.Rows[i] = values
	}
	return templateops.QueryResultMarkdown(out)
}
func replaceManagedRenderBlocks(body string, rendered map[string]string) (string, int) {
	changed := 0
	replace := func(re *regexp.Regexp, src string, checkPair bool, tmpl string) string {
		return re.ReplaceAllStringFunc(src, func(block string) string {
			m := re.FindStringSubmatch(block)
			if len(m) < 2 || (checkPair && (len(m) < 3 || m[1] != m[2])) {
				return block
			}
			content, ok := rendered[m[1]]
			if !ok {
				return block
			}
			changed++
			if checkPair {
				return fmt.Sprintf(tmpl, m[1], strings.TrimSpace(content), m[1])
			}
			return fmt.Sprintf(tmpl, m[1], strings.TrimSpace(content))
		})
	}
	return replace(managedDataviewBlockPattern(), replace(managedRenderBlockPattern(), body, true, "<!-- pinax:render %s start -->\n%s\n<!-- pinax:render %s end -->"), false, "<!-- pinax:managed name=%s -->\n%s\n<!-- /pinax:managed -->"), changed
}
func (s *Service) SearchNotes(ctx context.Context, req SearchRequest) (result SearchResult, err error) {
	err = runErr(func() error {
		searchReq := toSearchOpsRequest(req)
		root := must1(cleanVaultPath(req.VaultPath))
		searchReq.VaultPath = root
		for _, fn := range []func(searchops.Request) error{searchops.ValidateVersionAware, searchops.ValidateDateFilters, searchops.ValidateTrustFilters} {
			checkErr(fn(searchReq))
		}
		engine := searchops.NormalizedEngine(searchReq.Engine)
		if engine != "native" && req.LinkTarget == "" {
			if _, res, ok, sErr := noteindex.SearchIfFastFresh(root, searchops.BuildIndexRequest(searchReq, searchops.LinkTargetFilter{})); sErr == nil && ok && (res.Returned > 0 || strings.TrimSpace(req.Query) == "") {
				result = searchops.ResultFromIndex(searchReq, "", res, searchops.LinkTargetFilter{})
				return nil
			}
		}
		monitorFacts := monitorQueryFacts("query", req.Query)
		monitorFacts["engine_requested"], monitorFacts["lazy_index"], monitorFacts["limit"] = engine, searchops.NormalizedLazyIndex(req.LazyIndex), intFact(req.Limit)
		var rec *monitorRecorder
		if searchops.NormalizedLazyIndex(searchReq.LazyIndex) != "off" {
			rec = startMonitorRun(root, "note.search", monitorFacts)
		}
		defer func() { rec.Finish("", err) }()
		rec.BeginStep("search.validate", nil)(nil)
		var notes []domain.Note
		mustStep(rec, "notes.scan", nil, func() (e error) { notes, e = scanNotes(root); notes = ordinaryNotes(notes); return })
		var linkFilter searchops.LinkTargetFilter
		mustStep(rec, "link_filter.build", map[string]string{"active": boolFact(strings.TrimSpace(req.LinkTarget) != "")}, func() (e error) {
			linkFilter, e = searchops.BuildLinkTargetFilter(notes, req.LinkTarget, func(ns []domain.Note) map[string][]domain.NoteLink { out, _ := BuildEnhancedLinkGraph(ns); return out })
			return
		})
		var status noteindex.Status
		inspectErr := monitoredStep(rec, "index.inspect", nil, func() (e error) { status, e = noteindex.Inspect(root, notes); return })
		indexLoaded := ""
		if inspectErr == nil && engine == "auto" && searchops.LazyIndexAllowed(searchReq, status, notes) {
			checkErr(ctx.Err())
			if monitoredStep(rec, "index.lazy_rebuild", map[string]string{"index_status": status.Status}, func() error { _, e := noteindex.Rebuild(root, notes); return e }) == nil {
				_ = monitoredStep(rec, "index.inspect_after_lazy_rebuild", nil, func() error {
					if rebuilt, e := noteindex.Inspect(root, notes); e == nil {
						status, indexLoaded = rebuilt, "lazy_rebuild"
					}
					return nil
				})
			}
		}
		indexStatus := "missing"
		if inspectErr == nil && status.Status != "" {
			indexStatus = status.Status
		}
		if engine == "native" {
			var res notesearch.Result
			_ = monitoredStep(rec, "native.search", nil, func() error { res = notesearch.Notes(ctx, root, req.Query, notes); return nil })
			result = searchops.ResultFromFallback(searchReq, res.Engine, res.Notes, indexStatus, linkFilter)
			return nil
		} else if engine == "index" && (inspectErr != nil || (status.Status != "fresh" && (status.Status != "stale" || !req.AllowStale))) {
			bailErr("search_index_unavailable", "Search index is not available for --engine index: "+indexStatus, fmt.Sprintf("pinax index refresh --vault %s --json", shellQuote(root)))
		}
		if inspectErr == nil && (status.Status == "fresh" || (status.Status == "stale" && req.AllowStale)) {
			var res noteindex.SearchResult
			if monitoredStep(rec, "index.search", map[string]string{"index_status": status.Status}, func() (e error) {
				res, e = noteindex.Search(root, searchops.BuildIndexRequest(searchReq, linkFilter))
				return
			}) == nil && (res.Returned > 0 || strings.TrimSpace(req.Query) == "") {
				res.IndexStatus = status.Status
				result = searchops.ResultFromIndex(searchReq, indexLoaded, res, linkFilter)
				return nil
			}
		}
		var nativeRes notesearch.Result
		_ = monitoredStep(rec, "native.search", map[string]string{"fallback": "true"}, func() error { nativeRes = notesearch.Notes(ctx, root, req.Query, notes); return nil })
		result = searchops.ResultFromFallback(searchReq, nativeRes.Engine, nativeRes.Notes, indexStatus, linkFilter)
		return nil
	})
	return result, err
}

type SearchResult = searchops.Result

func (s *Service) SearchProjection(ctx context.Context, req SearchRequest) (domain.Projection, error) {
	return runProj("note.search", func() (domain.Projection, error) {
		return searchops.Projection(toSearchOpsRequest(req), must1(s.SearchNotes(ctx, req)), shellQuote), nil
	})
}
func parseUserDate(value string) (time.Time, error) {
	if value = strings.TrimSpace(value); value != "" {
		if t, err := time.Parse(time.RFC3339, value); err == nil {
			return t, nil
		}
	}
	return time.Parse("2006-01-02", value)
}

type VaultObjectCandidate = domain.VaultObjectCandidate
type InitVaultRequest struct{ VaultPath, Title string }
type VaultRequest struct{ VaultPath, Query string }
type VaultIgnoreRequest struct {
	VaultPath string
	Yes       bool
}
type IndexRefreshRequest struct{ VaultPath, ChangedSince string }
type IndexLookupRequest struct{ VaultPath, Query, Scope, Kind string }
type AssetRequest struct {
	VaultPath, Source, Ref, Target, PathStyle, ContextNote, PreviewAs, DrivebridgeRef, DrivebridgeSHA256 string
	IncludePaths, Register                                                                               bool
	MaxPreviewBytes                                                                                      int
}
type PromptAssetRequest struct {
	VaultPath, From, Ref, Query, Domain, Tag, Lifecycle, To, Reason string
	Limit                                                           int
}
type IndexRepairRequest struct {
	VaultPath, Kind string
	DryRun, Yes     bool
}
type VaultStatsRequest struct{ VaultPath string }
type VaultDoctorRequest struct {
	VaultPath  string
	StaleAfter time.Duration
}
type RepairPlanRequest struct {
	VaultPath string
	Save      bool
}
type RepairApplyRequest struct {
	VaultPath, PlanID, SnapshotMessage string
	Yes, AllowStale                    bool
}
type OrganizeSuggestRequest struct {
	VaultPath string
	Save      bool
}
type DailyRequest struct {
	VaultPath, Editor, Body, Date, Template string
	Prev, Next                              bool
}
type InboxTriageRequest struct {
	VaultPath, NoteRef, PathStyle, Group, Folder, Kind, Status string
	Yes, DryRun, IncludePaths                                  bool
}
type ViewRequest struct {
	VaultPath, Name, Group, Folder, Kind, Status, Sort, CreatedAfter, UpdatedBefore, Language, Query, Display, GroupBy, CalendarField, BoardColumn string
	Tags, Columns                                                                                                                                  []string
	Limit                                                                                                                                          int
	Yes                                                                                                                                            bool
}
type DatabaseSchemaRequest struct {
	VaultPath, Name, Type string
	Values                []string
}
type QueryRequest struct {
	VaultPath, SQL, Sort, Cursor string
	LazyIndex                    bool
	Limit                        int
}
type DataviewRequest struct {
	VaultPath, Query, Sort, Cursor string
	LazyIndex                      bool
	Limit                          int
}
type SearchRequest struct {
	VaultPath, Query, Group, Folder, Kind, Status, CreatedAfter, UpdatedAfter, LinkTarget, Sort, Engine, LazyIndex, At, ChangedSince, Revision, Trust, Stale string
	Tags                                                                                                                                                     []string
	HasAttachment, AllowStale, IncludeDirty, Facets, TrustAware                                                                                              bool
	Limit                                                                                                                                                    int
}
type CreateNoteRequest struct {
	VaultPath, Title, Project, Folder, Kind, Template, Body, SourcePath, StdinBody, Dir, Slug, Status, PlannedPath, ObjectID, RecordIdempotencyKey string
	Tags, RecordEvidence                                                                                                                           []string
	Vars                                                                                                                                           map[string]string
	DryRun                                                                                                                                         bool
}
type TemplateRequest struct {
	VaultPath, Name, Title, Project, SourcePath, Body, Engine, SaveRun, Run, Pack, UseCase, Intent string
	Tags                                                                                           []string
	Vars                                                                                           map[string]string
	UseStdin, Yes, Overwrite, Runs                                                                 bool
}
type IndexPageRequest struct{ VaultPath, Name, Template string }
type ShowNoteRequest struct {
	VaultPath, NoteRef, View, Display, Snapshot, EmbedAttachments string
	Runs                                                          bool
	MaxEmbedDepth, MaxEmbedBytes, MaxPreviewBytes                 int
}
type NoteRefreshRequest struct {
	VaultPath, NoteRef, SaveRun, Snapshot string
	Rendered, Yes                         bool
}
type NoteLinkRequest struct {
	VaultPath, NoteRef, PathStyle, Kind, Status   string
	IncludePaths, All, BrokenOnly, IncludeIgnored bool
	Limit                                         int
}
type NoteAttachRequest struct {
	VaultPath, NoteRef, SourcePath, Placement, LinkStyle, Mode, Rename string
	Embed, Yes                                                         bool
}
type ImportMarkdownRequest struct {
	VaultPath, Source, Group, Folder, Kind, Status, Conflict string
	Tags                                                     []string
	DryRun, Yes                                              bool
}
type ExportMarkdownRequest struct {
	VaultPath, OutputDir, Group, Folder, Kind, Status string
	Tags                                              []string
}
type NoteListRequest struct {
	VaultPath, Project, Group, Folder, Kind, Status, CreatedAfter, UpdatedAfter, UpdatedBefore, Period, Sort, PathPrefix string
	Tags, Properties                                                                                                     []string
	Recent, StrictProperties                                                                                             bool
	Limit                                                                                                                int
}
type NoteMutationRequest struct {
	ExpectedRevision, VaultPath, NoteRef, Title, TargetDir string
	Yes, DryRun                                            bool
}
type NoteDeleteRequest struct {
	VaultPath, NoteRef string
	Yes, Hard          bool
}
type NoteTagRequest struct {
	ExpectedRevision, VaultPath, NoteRef, Operation string
	Tags                                            []string
}
type NoteVerifyRequest struct{ VaultPath, NoteRef, Actor, Note string }
type NotePropertyRequest struct{ VaultPath, NoteRef, Operation, Key, Value string }
type NoteTagBulkRequest struct {
	VaultPath, Operation, OldTag, NewTag string
	DryRun, Yes                          bool
}
type NoteFolderBulkRequest struct {
	VaultPath, Operation, OldFolder, NewFolder string
	DryRun, Yes                                bool
}
type NoteEditRequest struct{ VaultPath, NoteRef, Editor string }
type ProjectRequest struct{ VaultPath, Slug, Name, Description, NotesPrefix string }
type StorageRequest struct{ VaultPath, Root, Bucket, Region, Prefix, Endpoint, Profile string }
type DrivebridgeAttachRequest struct{ VaultPath, Space, Remote string }
type DrivebridgeDetachRequest struct{ VaultPath string }
type DrivebridgeBindWorkingCopyRequest struct{ VaultPath, Provider, Space string }
type DrivebridgeHydrateRequest struct{ VaultPath, Space string }
type ApplyRequest struct {
	VaultPath, PlanID, SnapshotMessage, StaleAfter, AgentVersion string
	Yes, TrustFields, AllowStale                                 bool
}
type SyncRequest struct {
	Operation                                                                                   RemoteOperationIdentity
	operationID                                                                                 string
	VaultPath, Target, BaseRevision, RemoteRevision, Endpoint, WorkspaceID, DeviceID, SecretRef string
	PathPolicy, Preview, Progress                                                               string
	Yes, DryRun, ContentDiff                                                                    bool
	Limit                                                                                       int
	LiveEvents                                                                                  SyncEventSink
}
type CloudLoginRequest struct{ VaultPath, Endpoint, WorkspaceID, DeviceID, SecretRef, EncryptionSecretRef string }
type CloudBackendSetRequest struct{ VaultPath, Kind, Bucket, Region, Prefix, Endpoint, Profile, AddressingStyle, Remote, WorkspaceID, DeviceID, SecretRef, EncryptionSecretRef string }
type CloudRequest struct{ VaultPath string }

func toSearchOpsRequest(r SearchRequest) searchops.Request {
	return searchops.Request{VaultPath: r.VaultPath, Query: r.Query, Tags: r.Tags, Group: r.Group, Folder: r.Folder, Kind: r.Kind, Status: r.Status, CreatedAfter: r.CreatedAfter, UpdatedAfter: r.UpdatedAfter, LinkTarget: r.LinkTarget, HasAttachment: r.HasAttachment, Limit: r.Limit, Sort: r.Sort, AllowStale: r.AllowStale, Engine: r.Engine, LazyIndex: r.LazyIndex, At: r.At, IncludeDirty: r.IncludeDirty, ChangedSince: r.ChangedSince, Revision: r.Revision, Trust: r.Trust, Stale: r.Stale, Facets: r.Facets, TrustAware: r.TrustAware}
}
