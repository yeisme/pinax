package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/yeisme/pinax/internal/domain"
	noteindex "github.com/yeisme/pinax/internal/index"
	"github.com/yeisme/pinax/internal/promptasset"
	"github.com/yeisme/pinax/internal/templateengine"
)

func (s *Service) InitTemplates(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("template.init", req.VaultPath, true, func(root string) (domain.Projection, error) {
		created, builtins := 0, builtInTemplates()
		for name, body := range builtins {
			path := filepath.Join(root, ".pinax", "templates", name+".md")
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				checkErr(os.MkdirAll(filepath.Dir(path), 0o755))
				checkErr(os.WriteFile(path, []byte(body), 0o644))
				created++
			}
		}
		appendEventWarned(root, "template.init", "success", map[string]string{"created": intFact(created)})
		return projWith("template.init", "Built-in templates initialized.", nil, []string{".pinax/templates"}, nil, "templates", intFact(len(builtins)), "created", intFact(created))
	})
}
func (s *Service) ListTemplates(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("template.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		templates := must1(listTemplates(root))
		return okProj("template.list", "Template list read.", map[string]any{"templates": templates}, "templates", intFact(len(templates)))
	})
}
func (s *Service) ListTemplateCatalog(_ context.Context, req TemplateRequest) (domain.Projection, error) {
	return runVault("template.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		items := filterTemplateCatalog(templateCatalogItems(root), req.Pack, req.UseCase)
		return okProj("template.list", "Template list read.", map[string]any{"templates": items}, "templates", intFact(len(items)), "filter.pack", req.Pack, "filter.use_case", req.UseCase)
	})
}
func (s *Service) RecommendTemplate(_ context.Context, req TemplateRequest) (domain.Projection, error) {
	return runVault("template.recommend", req.VaultPath, false, func(root string) (domain.Projection, error) {
		items := templateCatalogItems(root)
		primary := recommendTemplate(items, req.Intent)
		recs := workflowRecommendations(items, primary, req.Intent, root)
		actions := acts("preview", fmt.Sprintf("pinax template preview %s --vault %s --json", shellQuote(primary.Name), shellQuote(root)))
		if len(recs) > 0 && recs[0].CreateCommand != "" {
			actions = acts("use", recs[0].CreateCommand)
		}
		p, _ := projWith("template.recommend", "Template recommendations generated.", map[string]any{"primary": primary, "templates": items, "recommendations": recs}, nil, actions, "primary", primary.Name, "templates", intFact(len(items)), "scenario_id", primary.ScenarioID, "maturity", primary.Maturity, "pack", primary.Pack.ID)
		p.Facts["intent"] = strings.TrimSpace(req.Intent)
		return p, nil
	})
}
func (s *Service) ShowTemplate(_ context.Context, req TemplateRequest) (domain.Projection, error) {
	return runVault("template.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		return okProj("template.show", "Template read.", map[string]any{"template": req.Name, "body": must1(loadTemplate(root, req.Name))}, "template", req.Name)
	})
}
func (s *Service) RenderTemplate(ctx context.Context, req TemplateRequest) (domain.Projection, error) {
	return s.renderTemplateProjection(ctx, req, "template.render", "Template rendered.")
}
func (s *Service) PreviewTemplate(ctx context.Context, req TemplateRequest) (domain.Projection, error) {
	return s.renderTemplateProjection(ctx, req, "template.preview", "Template preview generated.")
}
func (s *Service) renderTemplateProjection(ctx context.Context, req TemplateRequest, command, summary string) (domain.Projection, error) {
	return runVault(command, req.VaultPath, false, func(root string) (domain.Projection, error) {
		if req.Run != "" {
			args, run := must2(loadTemplateRunArgs(root, req.Name, req.Run))
			req = applyTemplateRunArgs(req, args)
			req.Run = trimmedOr(run.Name, run.RunID)
		}
		body, err := s.renderTemplateBody(ctx, root, req, command != "template.preview")
		if err != nil {
			p := errorProjection(command, err)
			var ce *domain.CommandError
			if errors.As(err, &ce) && ce.Code == "template_index_required" {
				p.Actions = acts("index_rebuild", fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(root)))
			} else if errors.As(err, &ce) && ce.Code == "template_variable_missing" {
				p.Actions = acts("rerun", missingTemplateVariableCommand(root, req, command))
			}
			return p, err
		}
		doc, _ := parseTemplateForProjection(root, req.Name)
		meta, source := templateProjectionMetadata(root, req.Name, doc.Metadata)
		tags := cleanTags(req.Tags)
		var savedRun *renderRunReceipt
		runSaved, runID, runName := "", "", ""
		if req.SaveRun != "" {
			run := must1(saveTemplateRenderRun(root, req, body))
			savedRun, runSaved, runID, runName = &run, "true", run.RunID, run.Name
		}
		nextCmd := fmt.Sprintf("pinax note add %s --template %s --vault %s --json", shellQuote(defaultString(req.Title, meta.Title)), shellQuote(req.Name), shellQuote(root))
		p, _ := projWith(command, summary, map[string]any{"template": req.Name, "body": body, "engine": doc.Engine, "tags": tags, "render_run": savedRun, "workflow": meta, "variable_schema": meta.VariableSchema, "required_variables": requiredTemplateVariables(meta), "missing_variables": missingTemplateVariables(meta, req.Vars), "output_policy": meta.OutputPolicy, "proof_gate": meta.ProofGate, "body_exposure": "preview_body", "write_impact": map[string]any{"writes": false, "target_policy": meta.OutputPolicy, "source": source}, "next_command": nextCmd}, nil, acts("create", nextCmd), "template", req.Name, "bytes", intFact(len(body)), "read_only", boolFact(command == "template.preview"), "writes", "false", "query_count", intFact(len(doc.Metadata.Queries)), "source", source, "scenario_id", meta.ScenarioID, "maturity", meta.Maturity, "lifecycle", meta.Lifecycle, "pack", meta.Pack.ID, "tags", strings.Join(tags, ","), "engine", doc.Engine, "run", req.Run, "run_saved", runSaved, "run_id", runID, "run_name", runName)
		p.Facts["title"] = req.Title
		return p, nil
	})
}
func (s *Service) InspectTemplate(ctx context.Context, req TemplateRequest) (domain.Projection, error) {
	return runVault("template.inspect", req.VaultPath, false, func(root string) (domain.Projection, error) {
		doc := must1(parseTemplateForProjection(root, req.Name))
		meta, source := templateProjectionMetadata(root, req.Name, doc.Metadata)
		issues := validateTemplateContent(doc.Body, TemplateRequest{Name: req.Name, Vars: req.Vars})
		queryExplain := map[string]domain.Projection{}
		if len(doc.Metadata.Queries) > 0 {
			queryExplain = s.explainTemplateQueries(ctx, doc.Metadata.Queries)
		}
		renderRuns := []renderRunReceipt{}
		if req.Runs {
			renderRuns = must1(listTemplateRenderRuns(root, req.Name))
		}
		p, _ := okProj("template.inspect", "Template inspection completed.", map[string]any{"template": req.Name, "engine": doc.Engine, "metadata": meta, "workflow": meta, "source": source, "variable_schema": meta.VariableSchema, "output_policy": meta.OutputPolicy, "proof_gate": meta.ProofGate, "after_create_actions": meta.AfterCreateActions, "issues": issues, "query_explain": queryExplain, "render_runs": renderRuns}, "template", req.Name, "engine", doc.Engine, "issues", intFact(len(issues)), "source", source, "scenario_id", meta.ScenarioID, "template_kind", meta.TemplateKind, "maturity", meta.Maturity, "lifecycle", meta.Lifecycle, "pack", meta.Pack.ID)
		if doc.Metadata.SchemaVersion != "" {
			setNonEmptyFacts(p.Facts, "schema_version", doc.Metadata.SchemaVersion, "kind", doc.Metadata.Kind, "title", doc.Metadata.Title)
			if doc.Metadata.Output.PathPattern != "" {
				setNonEmptyFacts(p.Facts, "path_pattern", doc.Metadata.Output.PathPattern, "use_cases", strings.Join(doc.Metadata.UseCases, ","), "aliases", strings.Join(doc.Metadata.Aliases, ","), "difficulty", doc.Metadata.Difficulty)
				if doc.Metadata.Starter != nil {
					p.Facts["starter"] = boolFact(*doc.Metadata.Starter)
				}
			}
			p.Facts["refreshable"] = "false"
			if blocks, err := templateengine.InspectManagedBlocks(doc.Body); err == nil {
				p.Facts["managed_blocks"], p.Facts["refreshable"] = intFact(len(blocks)), boolFact(len(blocks) > 0)
			}
			p.Actions = templateInspectActions(root, req.Name, meta)
			p.Facts["after_create_action_count"] = intFact(len(p.Actions))
		}
		setIf(p.Facts, len(doc.Metadata.Queries) > 0, "queries", intFact(len(doc.Metadata.Queries)))
		setIf(p.Facts, req.Runs, "runs", intFact(len(renderRuns)))
		partialIf(&p, len(issues) > 0)
		return p, nil
	})
}
func templateInspectActions(root, name string, meta templateengine.Metadata) []domain.Action {
	switch meta.Kind {
	case "journal_template":
		period := "daily"
		if p, ok := strings.CutPrefix(name, "journal."); ok && p != "" {
			period = p
		}
		return acts("create", fmt.Sprintf("pinax journal %s show --template %s --vault %s --json", period, shellQuote(name), shellQuote(root)))
	case "index_template":
		page := "home"
		if p, ok := strings.CutPrefix(name, "index."); ok && p != "" {
			page = p
		}
		return acts("preview", fmt.Sprintf("pinax index page preview %s --template %s --vault %s --json", shellQuote(page), shellQuote(name), shellQuote(root)))
	case "note_template":
		return acts("create", fmt.Sprintf("pinax note add %s --template %s --vault %s --json", shellQuote(trimmedOr(meta.Title, "Untitled")), shellQuote(name), shellQuote(root)))
	default:
		return acts("preview", fmt.Sprintf("pinax template preview %s --vault %s --json", shellQuote(name), shellQuote(root)))
	}
}
func templateMetadataActions(actions []templateengine.TemplateActionMetadata) []domain.Action {
	out := make([]domain.Action, 0, len(actions))
	for _, a := range actions {
		appendIf(&out, strings.TrimSpace(a.Name) != "" && strings.TrimSpace(a.Command) != "", act(a.Name, a.Command))
	}
	return out
}
func (s *Service) CreateTemplate(_ context.Context, req TemplateRequest) (domain.Projection, error) {
	return runVault("template.create", req.VaultPath, true, func(root string) (domain.Projection, error) {
		name := must1(cleanTemplateName(req.Name))
		body := must1(templateBodyWithRequestedEngine(must1(templateSourceBody(req, name)), req.Engine))
		path := must1(templatePath(root, name))
		if _, err := os.Stat(path); err == nil && !req.Overwrite {
			bailErr("template_conflict", "Template already exists", "Use --overwrite or choose another template name")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			checkErr(err)
		}
		checkErr(os.MkdirAll(filepath.Dir(path), 0o755))
		checkErr(os.WriteFile(path, []byte(body), 0o644))
		appendEventWarned(root, "template.create", "success", map[string]string{"template": name})
		rel, kind := filepath.ToSlash(filepath.Join(".pinax", "templates", name+".md")), ""
		if templateHasDesignFrontmatter(body) {
			kind = "template_design"
		}
		return projWith("template.create", "Template created.", map[string]any{"template": name, "path": rel}, nil, acts("render", fmt.Sprintf("pinax template render %s --vault %s", shellQuote(name), shellQuote(root))), "template", name, "path", rel, "kind", kind)
	})
}
func (s *Service) ValidateTemplate(_ context.Context, req TemplateRequest) (domain.Projection, error) {
	return runVault("template.validate", req.VaultPath, false, func(root string) (domain.Projection, error) {
		name := must1(cleanTemplateName(req.Name))
		body := must1(loadTemplate(root, name))
		issues := validateTemplateContent(body, req)
		p, _ := okProj("template.validate", "Template validation completed.", map[string]any{"issues": issues}, "template", name, "issues", intFact(len(issues)))
		p.Facts["variables"] = strings.Join(templateVariables(body), ",")
		partialIf(&p, len(issues) > 0)
		appendEventWarned(root, "template.validate", p.Status, map[string]string{"template": name, "issues": intFact(len(issues))})
		return p, nil
	})
}
func (s *Service) DeleteTemplate(_ context.Context, req TemplateRequest) (domain.Projection, error) {
	return runVault("template.delete", req.VaultPath, false, func(root string) (domain.Projection, error) {
		name := must1(cleanTemplateName(req.Name))
		if !req.Yes {
			bailErr("approval_required", "template delete requires --yes", "Add --yes after confirming")
		} else if _, ok := builtInTemplates()[name]; ok {
			bailErr("builtin_template_protected", "Built-in template is protected", "Copy it as a custom template before modifying or deleting")
		}
		if err := os.Remove(must1(templatePath(root, name))); errors.Is(err, os.ErrNotExist) {
			bailErr("template_not_found", "Template not found", "Run pinax template list to view templates")
		} else {
			checkErr(err)
		}
		appendEventWarned(root, "template.delete", "success", map[string]string{"template": name})
		return projWith("template.delete", "Template deleted.", nil, []string{".pinax/events.jsonl"}, nil, "template", name)
	})
}

var (
	templateVariablePattern     = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_:-]*)\s*\}\}`) })
	templateVariableNamePattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_:-]*$`) })
)

func cleanTemplateName(name string) (string, error) {
	if name = strings.TrimSpace(name); !isTemplateNameSafe(name) {
		return "", cmdErr("invalid_template_name", "template name may only contain letters, numbers, -, _, and .", "For example, pinax template create meeting or index.home")
	}
	return name, nil
}
func isTemplateNameSafe(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !(i > 0 && (r == '-' || r == '_' || r == '.')) {
			return false
		}
	}
	return true
}
func templatePath(root, name string) (string, error) {
	return safeJoin(root, filepath.ToSlash(filepath.Join(".pinax", "templates", name+".md")))
}
func templateBodyWithRequestedEngine(body, engine string) (string, error) {
	if engine = strings.TrimSpace(engine); engine == "" {
		return body, nil
	} else if engine != templateengine.EngineSimple && engine != templateengine.EngineGoTemplate {
		return "", cmdErr("template_engine_invalid", "template engine is unsupported", "Use simple or go-template")
	} else if strings.HasPrefix(body, "---\n") || engine == templateengine.EngineSimple {
		return body, nil
	}
	return "---\nschema_version: pinax.template.v2\nengine: " + engine + "\nkind: note\n---\n\n" + body, nil
}
func parseTemplateForProjection(root, name string) (templateengine.TemplateDocument, error) {
	if body, err := loadTemplate(root, name); err != nil {
		return templateengine.TemplateDocument{}, err
	} else if doc, err := templateengine.ParseDocument(name, body); err != nil {
		return templateengine.TemplateDocument{}, templateEngineCommandError(err)
	} else {
		return doc, nil
	}
}
func templateProjectionMetadata(root, name string, meta templateengine.Metadata) (templateengine.Metadata, string) {
	source := templateSource(root, name)
	workflow := templateWorkflowMetadata(name, source, meta)
	if source == "vault-local" {
		if _, ok := builtInTemplates()[name]; ok {
			workflow.Lifecycle = "overridden"
		}
	}
	return workflow, source
}
func templateSource(root, name string) string {
	if path, err := templatePath(root, name); err == nil {
		if _, err := os.Stat(path); err == nil {
			return "vault-local"
		}
	}
	if _, ok := builtInTemplates()[name]; ok {
		return "builtin"
	}
	return "unknown"
}
func requiredTemplateVariables(meta templateengine.Metadata) []string {
	vars := make([]string, 0, len(meta.VariableSchema))
	for k, v := range meta.VariableSchema {
		appendIf(&vars, v.Required, k)
	}
	sort.Strings(vars)
	return vars
}
func missingTemplateVariables(meta templateengine.Metadata, values map[string]string) []string {
	missing := make([]string, 0)
	for _, k := range requiredTemplateVariables(meta) {
		appendIf(&missing, values == nil || strings.TrimSpace(values[k]) == "", k)
	}
	return missing
}
func templateSourceBody(req TemplateRequest, name string) (string, error) {
	sources := 0
	for _, set := range []bool{req.SourcePath != "", req.Body != "", req.UseStdin} {
		if set {
			sources++
		}
	}
	if sources == 0 {
		return fmt.Sprintf("---\nschema_version: pinax.template_design.v1\nkind: template_design\ntitle: %s\n---\n\n## Template Body\n\n# {{title}}\n", name), nil
	} else if sources > 1 {
		return "", cmdErr("template_source_conflict", "template create can use only one template source", "Keep only one of --from, --body, or --stdin")
	} else if req.SourcePath != "" {
		b, err := os.ReadFile(req.SourcePath)
		return string(b), err
	}
	return req.Body, nil
}
func templateHasDesignFrontmatter(body string) bool {
	return strings.Contains(body, "schema_version: pinax.template_design.v1") && strings.Contains(body, "kind: template_design")
}
func validateTemplateVars(vars map[string]string) error {
	nameRe := templateVariableNamePattern()
	for k := range vars {
		if !nameRe.MatchString(k) {
			return cmdErr("template_variable_invalid", "template variable key is invalid", "Use --var key=value; key may only contain letters, numbers, _, :, or -, and cannot start with a number")
		}
	}
	return nil
}
func templateVariables(body string) []string {
	seen := map[string]bool{}
	for _, m := range templateVariablePattern().FindAllStringSubmatch(body, -1) {
		if len(m) > 1 {
			seen[m[1]] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
func validateTemplateContent(body string, req TemplateRequest) []domain.Issue {
	issues := make([]domain.Issue, 0)
	appendIf(&issues, strings.TrimSpace(body) == "", domain.Issue{Code: "template_empty", Message: "Template is empty"})
	doc, err := templateengine.ParseDocument(req.Name, body)
	if err != nil {
		issues = append(issues, domain.Issue{Code: templateengine.ErrorCode(err), Message: err.Error()})
	}
	for _, issue := range doc.Issues {
		issues = append(issues, domain.Issue{Code: issue.Code, Message: issue.Message})
	}
	fenceOpen := false
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenceOpen = !fenceOpen
		}
	}
	appendIf(&issues, fenceOpen, domain.Issue{Code: "template_fence_unclosed", Message: "Markdown code fence is unclosed"})
	if err := validateTemplateVars(req.Vars); err != nil {
		issues = append(issues, domain.Issue{Code: "template_variable_invalid", Message: err.Error()})
	}
	if doc.Engine != templateengine.EngineGoTemplate {
		nameRe := templateVariableNamePattern()
		for _, k := range templateVariables(body) {
			appendIf(&issues, !nameRe.MatchString(k), domain.Issue{Code: "template_variable_invalid", Message: "template variable key is invalid: " + k})
		}
	}
	return issues
}
func listTemplates(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, ".pinax", "templates"))
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	} else if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		appendIf(&names, !e.IsDir() && filepath.Ext(e.Name()) == ".md", strings.TrimSuffix(e.Name(), ".md"))
	}
	sort.Strings(names)
	return names, nil
}
func loadTemplate(root, name string) (string, error) {
	name, err := cleanTemplateName(trimmedOr(name, "note"))
	if err != nil {
		return "", err
	} else if path, err := templatePath(root, name); err != nil {
		return "", err
	} else if b, err := os.ReadFile(path); errors.Is(err, os.ErrNotExist) {
		if body, ok := builtInTemplates()[name]; ok {
			return body, nil
		}
		return "", cmdErr("template_not_found", "Template not found", "Run pinax template init to initialize built-in templates")
	} else {
		return string(b), err
	}
}
func (s *Service) renderTemplateBody(ctx context.Context, root string, req TemplateRequest, lazyIndex bool) (string, error) {
	body, err := loadTemplate(root, req.Name)
	if err != nil {
		return "", err
	}
	for _, issue := range validateTemplateContent(body, TemplateRequest{Name: req.Name, Vars: req.Vars}) {
		switch issue.Code {
		case "template_variable_invalid":
			return "", cmdErr(issue.Code, issue.Message, "Use --var key=value; key may only contain letters, numbers, _, :, or -, and cannot start with a number")
		case "template_frontmatter_unclosed", "template_fence_unclosed", "template_schema_invalid":
			return "", cmdErr("template_invalid", issue.Message, "Run pinax template validate <name> first to fix the template")
		}
	}
	doc, err := templateengine.ParseDocument(req.Name, body)
	if err != nil {
		return "", templateEngineCommandError(err)
	} else if templateDocumentIsDesignDraft(doc) {
		return "", cmdErr("template_design_not_executable", "Template is still a draft and cannot be used for preview, render, or note creation", "Publish the draft as an executable schema_version: pinax.template.v2 template first")
	}
	renderCtx := templateEngineContext(applyTemplateExample(req, doc.Metadata))
	if renderCtx.Queries, err = s.executeTemplateQueries(ctx, root, doc.Metadata.Queries, lazyIndex); err != nil {
		return "", err
	} else if rendered, err := templateengine.New().Render(doc, renderCtx); err != nil {
		return "", templateEngineCommandError(err)
	} else {
		return rendered.Body, nil
	}
}
func templateDocumentIsDesignDraft(doc templateengine.TemplateDocument) bool {
	return doc.Metadata.SchemaVersion == "pinax.template_design.v1" || doc.Metadata.Kind == "template_design" || doc.Metadata.Lifecycle == "draft_design" || slices.ContainsFunc(doc.Issues, func(i templateengine.Issue) bool { return i.Code == "template_design_legacy" })
}
func missingTemplateVariableCommand(root string, req TemplateRequest, command string) string {
	variable, verb := "key", "render"
	if doc, err := parseTemplateForProjection(root, req.Name); err == nil {
		for k, meta := range doc.Metadata.Variables {
			if meta.Required && (req.Vars == nil || req.Vars[k] == "") {
				variable = k
				break
			}
		}
	}
	if command == "template.preview" {
		verb = "preview"
	}
	return fmt.Sprintf("pinax template %s %s --var %s=... --vault %s --json", verb, shellQuote(req.Name), variable, shellQuote(root))
}
func renderTemplateOutputPath(doc templateengine.TemplateDocument, req CreateNoteRequest) (rel string, err error) {
	err = runErr(func() error {
		pattern := must1(mustNonEmpty(doc.Metadata.Output.PathPattern, "template_output_path_invalid", "Template is missing output.path_pattern", "Check template metadata"))
		rendered, rErr := templateengine.New().Render(templateengine.TemplateDocument{Name: doc.Name + ":output", Engine: doc.Engine, Body: pattern}, templateengine.Context{Title: req.Title, Project: req.Project, Tags: req.Tags, Vars: req.Vars})
		if rErr != nil {
			return templateEngineCommandError(rErr)
		}
		rel = must1(mustNonEmpty(rendered.Body, "template_output_path_invalid", "Template output.path_pattern generated an empty path", "Check template output.path_pattern"))
		if filepath.Ext(rel) == "" {
			rel += ".md"
		}
		rel = filepath.ToSlash(filepath.Clean(rel))
		bailIf(templateOutputPathForbidden(rel), "template_output_path_invalid", "Template output path is outside allowed vault content areas", "Use a root-relative Markdown path like inbox/{{ .Title }}.md")
		return nil
	})
	return rel, err
}
func templateOutputPathForbidden(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	return rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) || filepath.Ext(rel) != ".md" || slices.Contains([]string{".pinax", ".git", "attachments", "temp", "dist", "node_modules", "vendor"}, first)
}
func (s *Service) explainTemplateQueries(ctx context.Context, queries map[string]templateengine.TemplateQueryDeclaration) map[string]domain.Projection {
	if len(queries) == 0 {
		return nil
	}
	explained := make(map[string]domain.Projection, len(queries))
	for name, q := range queries {
		p, err := s.QueryExplain(ctx, QueryRequest{SQL: q.SQL})
		if err != nil {
			p = domain.NewErrorProjection("query.explain", templateQueryCommandError(name, err))
		}
		explained[name] = p
	}
	return explained
}
func (s *Service) executeTemplateQueries(ctx context.Context, root string, queries map[string]templateengine.TemplateQueryDeclaration, lazyIndex bool) (map[string]templateengine.QueryResult, error) {
	if len(queries) == 0 {
		return nil, nil
	}
	if !lazyIndex {
		if notes, err := scanNotes(root); err != nil {
			return nil, err
		} else if status, _ := noteindex.Inspect(root, ordinaryNotes(notes)); status.Status != "fresh" {
			return nil, cmdErr("template_index_required", "Template preview query requires a fresh local index", "Run pinax index rebuild --vault "+shellQuote(root))
		}
	}
	results := make(map[string]templateengine.QueryResult, len(queries))
	for name, q := range queries {
		limit := pick(q.MaxRows <= 0, 50, q.MaxRows)
		if p, err := s.QueryRun(ctx, QueryRequest{VaultPath: root, SQL: q.SQL, Limit: limit, LazyIndex: lazyIndex}); err != nil {
			if q.Required {
				return nil, templateQueryCommandError(name, err)
			}
		} else {
			results[name] = templateQueryResultFromProjection(p)
		}
	}
	return results, nil
}
func applyTemplateExample(req TemplateRequest, meta templateengine.Metadata) TemplateRequest {
	req.Title, req.Project = trimmedOr(req.Title, meta.Example.Title), trimmedOr(req.Project, meta.Example.Project)
	if len(req.Tags) == 0 && len(meta.Example.Tags) > 0 {
		req.Tags = slices.Clone(meta.Example.Tags)
	}
	if len(meta.Example.Vars) > 0 {
		merged := maps.Clone(meta.Example.Vars)
		maps.Copy(merged, req.Vars)
		req.Vars = merged
	}
	return req
}
func templateQueryCommandError(name string, err error) *domain.CommandError {
	msg := "Template query failed: " + name
	if err != nil && err.Error() != "" {
		msg += ": " + err.Error()
	}
	return cmdErr("template_query_execute_failed", msg, "Run pinax query explain <sql> --vault <vault> to check the query, or run pinax index sync --vault <vault> and retry")
}
func templateQueryResultFromProjection(p domain.Projection) templateengine.QueryResult {
	data, ok := p.Data.(map[string]any)
	if !ok {
		return templateengine.QueryResult{}
	}
	res, ok := data["result"].(domain.TableResult)
	if !ok {
		return templateengine.QueryResult{}
	}
	out := templateengine.QueryResult{Columns: res.Columns, Rows: make([]map[string]string, len(res.Rows))}
	for i, row := range res.Rows {
		base := map[string]string{"title": row.Note.Title, "path": row.Note.Path, "id": row.Note.ID, "project": row.Note.Project, "group": row.Note.Project, "kind": row.Note.Kind, "status": row.Note.Status, "tags": strings.Join(row.Note.Tags, ", ")}
		values := make(map[string]string, len(res.Columns))
		for _, col := range res.Columns {
			if v, ok := base[col]; ok {
				values[col] = v
			} else if v, ok := row.Values[col]; ok {
				values[col] = v.String()
			}
		}
		out.Rows[i] = values
	}
	return out
}
func templateEngineContext(req TemplateRequest) templateengine.Context {
	now := time.Now().UTC()
	return templateengine.Context{Title: trimmedOr(req.Title, "Untitled"), Date: now.Format("2006-01-02"), DateTime: now.Format(time.RFC3339), Project: req.Project, Tags: cleanTags(req.Tags), Vars: req.Vars}
}
func templateEngineCommandError(err error) error {
	switch code := templateengine.ErrorCode(err); code {
	case "template_variable_missing":
		return cmdErr(code, err.Error(), "Use --var key=value to provide the missing variable")
	case "template_parse_failed", "template_schema_invalid", "template_frontmatter_unclosed":
		return cmdErr(code, err.Error(), "Fix the template and retry")
	case "template_render_failed":
		return cmdErr(code, err.Error(), "Check template context and function arguments")
	default:
		return err
	}
}
func builtInTemplates() map[string]string {
	templates := map[string]string{
		"daily":           "# {{date}}\n\n## Notes\n\n- \n",
		"note":            "# {{title}}\n\n",
		"journal.daily":   strings.Join([]string{"---", "schema_version: pinax.template.v2", "kind: journal_template", "name: journal.daily", "title: Daily Note", "engine: go-template", "output:", "  path_pattern: daily/{{ .Date }}.md", "defaults:", "  kind: daily", "  status: active", "---", "# {{ .Date }}", "", "## Today's Focus", "", "- ", "", "## Notes", "", "- ", "", "## Daily Task Review", "<!-- pinax:managed name=daily-task-review -->", "", "<!-- /pinax:managed -->", "", "## Pinax Captures", "<!-- pinax:managed name=daily-captures -->", "", "<!-- /pinax:managed -->", "", "## Review", ""}, "\n"),
		"journal.weekly":  strings.Join([]string{"---", "schema_version: pinax.template.v2", "kind: journal_template", "name: journal.weekly", "title: Weekly Note", "engine: go-template", "output:", "  path_pattern: weekly/{{ .Week }}.md", "defaults:", "  kind: weekly", "  status: active", "---", "# {{ .Date }}", "", "## Weekly Focus", "", "- ", "", "## Pinax Captures", "<!-- pinax:managed name=weekly-captures -->", "", "<!-- /pinax:managed -->", "", "## Review", ""}, "\n"),
		"journal.monthly": strings.Join([]string{"---", "schema_version: pinax.template.v2", "kind: journal_template", "name: journal.monthly", "title: Monthly Note", "engine: go-template", "output:", "  path_pattern: monthly/{{ .Month }}.md", "defaults:", "  kind: monthly", "  status: active", "---", "# {{ .Date }}", "", "## Monthly Themes", "", "- ", "", "## Pinax Captures", "<!-- pinax:managed name=monthly-captures -->", "", "<!-- /pinax:managed -->", "", "## Review", ""}, "\n"),
		"index.home":      strings.Join([]string{"---", "schema_version: pinax.template.v2", "kind: index_template", "name: index.home", "title: Home Index", "engine: go-template", "output:", "  path_pattern: index/home.md", "defaults:", "  kind: index", "  status: system", "---", "# Home Index", "", "Users can write their own navigation notes outside managed blocks.", "", "<!-- pinax:managed name=recent -->", "No index results yet.", "<!-- /pinax:managed -->", ""}, "\n"),
		"project":         "# {{title}}\n\nproject: {{project}}\ntags: {{tags}}\n\n## Goals\n\n## Progress\n",
		"yaml":            "```yaml\ntitle: {{title}}\nproject: {{project}}\ntags: [{{tags}}]\nupdated_at: {{datetime}}\n```\n",
		"mermaid":         "# {{title}}\n\n```mermaid\nflowchart TD\n    A[{{title}}] --> B[{{project}}]\n```\n",
	}
	maps.Copy(templates, builtInIndexTemplates())
	maps.Copy(templates, builtInNoteTemplates())
	return templates
}
func builtInIndexTemplates() map[string]string {
	specs := [][6]string{
		{"index.decisions", "Decision Index", "index/decisions.md", "recent-decisions", "recent_decisions", "SELECT title, path, updated_at FROM notes WHERE kind = 'decision' ORDER BY updated_at DESC LIMIT 20"},
		{"index.learning", "Learning Index", "index/learning.md", "recent-learning", "recent_learning", "SELECT title, path, updated_at FROM notes WHERE kind = 'learning' ORDER BY updated_at DESC LIMIT 20"},
		{"index.meetings", "Meeting Index", "index/meetings.md", "recent-meetings", "recent_meetings", "SELECT title, path, updated_at FROM notes WHERE kind = 'meeting' ORDER BY updated_at DESC LIMIT 20"},
		{"index.research", "Research Index", "index/research.md", "recent-research", "recent_research", "SELECT title, path, updated_at FROM notes WHERE kind = 'research' ORDER BY updated_at DESC LIMIT 20"},
		{"index.ideas", "Ideas Index", "index/ideas.md", "parked-ideas", "parked_ideas", "SELECT title, path, updated_at FROM notes WHERE kind = 'idea' AND status = 'parked' ORDER BY updated_at DESC LIMIT 50"},
		{"index.inbox", "Inbox Index", "index/inbox.md", "inbox-queue", "inbox_queue", "SELECT title, path, updated_at FROM notes WHERE status = 'inbox' ORDER BY updated_at DESC LIMIT 20"},
		{"index.drafts", "Drafts Index", "index/drafts.md", "drafts-queue", "drafts_queue", "SELECT title, path, updated_at FROM notes WHERE status = 'draft' ORDER BY updated_at DESC LIMIT 20"},
	}
	out := make(map[string]string, len(specs))
	for _, s := range specs {
		lines := []string{"---", "schema_version: pinax.template.v2", "kind: index_template", "name: " + s[0], "title: " + s[1], "engine: go-template", "output:", "  path_pattern: " + s[2], "defaults:", "  kind: index", "  status: system", "queries:", "  " + s[4] + ":", "    language: sql", "    kind: table", "    max_rows: 20", "    sql: |"}
		for _, line := range strings.Split(s[5], "\n") {
			lines = append(lines, "      "+line)
		}
		out[s[0]] = strings.Join(append(lines, "---", "# "+s[1], "", "<!-- pinax:managed name="+s[3]+" -->", "No index results yet.", "<!-- /pinax:managed -->", ""), "\n")
	}
	return out
}
func builtInNoteTemplates() map[string]string {
	return map[string]string{
		"note.quick":                   builtInNoteTemplate("note.quick", "Quick Note", []string{"Quick Capture", "Scratch Idea"}, []string{"quick", "scratch"}, "starter", true, "{{ .Title }}.md", map[string]string{"kind": "note", "status": "active"}, []string{"# {{ .Title }}", "", "## Notes", "", "- ", "", "## Next Steps", "", "- "}),
		"inbox.capture":                builtInNoteTemplate("inbox.capture", "Inbox Capture", []string{"Inbox", "Triage Later"}, []string{"inbox", "capture"}, "starter", true, "inbox/{{ .Title }}.md", map[string]string{"kind": "inbox", "status": "inbox"}, []string{"# {{ .Title }}", "", "## Capture", "", "- ", "", "## Source", "", "- "}),
		"sticky.capture":               builtInNoteTemplate("sticky.capture", "便签", []string{"便签", "短文档", "快速记录", "Sticky Note"}, []string{"sticky", "便签", "短文档", "capture"}, "starter", true, "inbox/sticky/{{ .Title | slug }}.md", map[string]string{"kind": "sticky", "status": "inbox", "tags": "sticky,capture"}, []string{"# {{ .Title }}", "", "## 记录", "", "- ", "", "## 上下文", "", "- 时间：{{ date \"2006-01-02\" }}", "- 项目：{{ .Project }}", "", "## 分拣提示", "", "- "}),
		"sticky.quote":                 builtInNoteTemplate("sticky.quote", "摘录便签", []string{"摘录", "引用", "短文档", "Quote Sticky"}, []string{"sticky", "quote", "摘录", "引用", "便签"}, "starter", true, "inbox/sticky/quotes/{{ .Title | slug }}.md", map[string]string{"kind": "sticky", "status": "inbox", "tags": "sticky,quote"}, []string{"# {{ .Title }}", "", "## 摘录", "", "> ", "", "## 来源", "", "- ", "", "## 为什么留下", "", "- "}),
		"sticky.link":                  builtInNoteTemplate("sticky.link", "链接便签", []string{"链接", "网页", "资料线索", "Link Sticky"}, []string{"sticky", "link", "链接", "网页", "资料", "便签"}, "starter", true, "inbox/sticky/links/{{ .Title | slug }}.md", map[string]string{"kind": "sticky", "status": "inbox", "tags": "sticky,link"}, []string{"# {{ .Title }}", "", "Link: {{ default \"<paste link>\" (index .Vars \"url\") }}", "", "## 为什么收藏", "", "- ", "", "## 可能归档到", "", "- "}),
		"sticky.question":              builtInNoteTemplate("sticky.question", "问题便签", []string{"问题", "待查", "疑问", "Question Sticky"}, []string{"sticky", "question", "问题", "待查", "疑问", "便签"}, "starter", true, "inbox/sticky/questions/{{ .Title | slug }}.md", map[string]string{"kind": "sticky", "status": "inbox", "tags": "sticky,question"}, []string{"# {{ .Title }}", "", "## 问题", "", "- ", "", "## 已知线索", "", "- ", "", "## 需要补充", "", "- "}),
		"sticky.term":                  builtInNoteTemplate("sticky.term", "术语便签", []string{"术语", "概念", "名词", "Term Sticky"}, []string{"sticky", "term", "术语", "概念", "名词", "便签"}, "starter", true, "inbox/sticky/terms/{{ .Title | slug }}.md", map[string]string{"kind": "sticky", "status": "inbox", "tags": "sticky,term"}, []string{"# {{ .Title }}", "", "## 初步理解", "", "- ", "", "## 出现场景", "", "- ", "", "## 相关词", "", "- "}),
		"sticky.person_signal":         builtInNoteTemplate("sticky.person_signal", "人物线索便签", []string{"人物线索", "人名", "组织线索", "Person Signal"}, []string{"sticky", "person", "people", "人物", "人名", "组织", "便签"}, "starter", true, "inbox/sticky/people/{{ .Title | slug }}.md", map[string]string{"kind": "sticky", "status": "inbox", "tags": "sticky,person"}, []string{"# {{ .Title }}", "", "## 是谁", "", "- ", "", "## 出现在哪里", "", "- ", "", "## 后续关联", "", "- "}),
		"sticky.project_signal":        builtInNoteTemplate("sticky.project_signal", "项目线索便签", []string{"项目线索", "子项目看板线索", "看板上下文", "Project Signal"}, []string{"sticky", "project", "subproject", "board", "项目", "子项目", "看板", "线索", "便签"}, "starter", true, "inbox/sticky/projects/{{ .Title | slug }}.md", map[string]string{"kind": "sticky", "status": "inbox", "tags": "sticky,project-signal"}, []string{"# {{ .Title }}", "", "## 线索", "", "- ", "", "## 项目上下文", "", "- 项目：{{ .Project }}", "- 子项目/看板：{{ default \"<workspace or board hint>\" (index .Vars \"target\") }}", "", "## 分拣建议", "", "- 如需成为受控看板项，使用 `pinax project item add` 创建。"}),
		"meeting.notes":                builtInNoteTemplate("meeting.notes", "Meeting Notes", []string{"Meeting", "Sync"}, []string{"meeting", "notes"}, "focused", false, "meetings/{{ .Title }}.md", map[string]string{"kind": "meeting", "status": "active"}, []string{"# {{ .Title }}", "", "## 议题", "", "- ", "", "## 决议", "", "- ", "", "## 行动项", "", "- "}),
		"decision.record":              builtInNoteTemplate("decision.record", "Decision Record", []string{"Decision", "Tradeoffs"}, []string{"decision", "record"}, "focused", false, "decisions/{{ .Title }}.md", map[string]string{"kind": "decision", "status": "active"}, []string{"# {{ .Title }}", "", "## Background", "", "## Decision", "", "## Tradeoffs", "", "## Follow-up Check", ""}),
		"project.brief":                builtInNoteTemplate("project.brief", "Project Brief", []string{"Project", "Plan"}, []string{"project", "brief"}, "focused", false, "projects/{{ .Title }}.md", map[string]string{"kind": "project", "status": "active"}, []string{"# {{ .Title }}", "", "## Goals", "", "## Scope", "", "## Risks", "", "## Next Steps", ""}),
		"learning.video":               builtInNoteTemplate("learning.video", "视频笔记", []string{"视频学习", "课程笔记", "Video Learning", "视频"}, []string{"video", "learning", "视频", "课程"}, "starter", true, "learning/videos/{{ .Title | slug }}.md", map[string]string{"kind": "learning", "status": "active", "tags": "learning,video"}, []string{"# {{ .Title }}", "", "## 来源信息", "", "- 链接：{{ .Vars.url }}", "- 作者/频道：", "- 发布时间：", "- 观看时间：", "", "## 一句话结论", "", "## 关键观点", "", "- ", "", "## 证据或例子", "", "- ", "", "## 可复用片段", "", "- ", "", "## 待查问题", "", "- ", "", "## 相关笔记", "", "- "}, requiredURLVariable("原视频或课程 URL")),
		"learning.book":                builtInNoteTemplate("learning.book", "书籍长文阅读", []string{"书籍阅读", "长文阅读", "Learning", "Reading"}, []string{"book", "reading", "书籍", "长文", "阅读"}, "starter", true, "learning/books/{{ .Title | slug }}.md", map[string]string{"kind": "learning", "status": "active", "tags": "learning,book"}, []string{"# {{ .Title }}", "", "## 书籍信息", "", "- 作者：", "- 版本/来源：", "- 阅读时间：", "", "## 章节脉络", "", "## 关键观点", "", "- ", "", "## 摘录", "", "- ", "", "## 可以实践的地方", "", "- ", "", "## 反对意见或疑问", "", "- ", "", "## 相关笔记", "", "- "}),
		"learning.term":                builtInNoteTemplate("learning.term", "术语卡", []string{"术语卡", "概念卡", "Learning Term"}, []string{"learning", "term", "术语", "概念", "名词"}, "starter", true, "learning/terms/{{ .Title | slug }}.md", map[string]string{"kind": "learning", "status": "active", "tags": "learning,term"}, []string{"# {{ .Title }}", "", "## 定义", "", "- ", "", "## 使用场景", "", "- ", "", "## 常见误解", "", "- ", "", "## 来源", "", "- ", "", "## 相关术语", "", "- "}),
		"learning.source":              builtInNoteTemplate("learning.source", "学习资料来源", []string{"资料来源", "课程来源", "Learning Source"}, []string{"learning", "source", "资料", "来源", "课程"}, "starter", true, "learning/sources/{{ .Title | slug }}.md", map[string]string{"kind": "reference", "status": "active", "tags": "learning,source"}, []string{"# {{ .Title }}", "", "## 来源信息", "", "- 链接：{{ .Vars.url }}", "- 作者/机构：", "- 发布时间：", "- 记录时间：{{ date \"2006-01-02\" }}", "", "## 可信度", "", "- ", "", "## 关键内容", "", "- ", "", "## 待核验", "", "- "}, requiredURLVariable("学习资料来源 URL")),
		"learning.practice_log":        builtInNoteTemplate("learning.practice_log", "练习记录", []string{"练习记录", "实践记录", "Learning Practice"}, []string{"learning", "practice", "练习", "实践", "记录"}, "focused", false, "learning/practice/{{ .Title | slug }}.md", map[string]string{"kind": "learning", "status": "active", "tags": "learning,practice"}, []string{"# {{ .Title }}", "", "## 练习目标", "", "## 方法", "", "- ", "", "## 结果", "", "- ", "", "## 错误", "", "- ", "", "## 下次调整", "", "- "}),
		"learning.weekly_review":       builtInNoteTemplate("learning.weekly_review", "学习周复盘", []string{"周复盘", "学习复盘", "Weekly Learning Review"}, []string{"learning", "weekly", "review", "周复盘", "复盘"}, "focused", false, "learning/reviews/{{ .Title | slug }}.md", map[string]string{"kind": "review", "status": "active", "tags": "learning,weekly-review"}, []string{"# {{ .Title }}", "", "## 本周学习", "", "- ", "", "## 已掌握", "", "- ", "", "## 仍然模糊", "", "- ", "", "## 错误与修正", "", "- ", "", "## 下周动作", "", "- "}),
		"learning.case_review":         builtInNoteTemplate("learning.case_review", "学习案例复盘", []string{"案例复盘", "案例学习", "Learning Case Review"}, []string{"learning", "case", "review", "案例", "复盘"}, "focused", false, "learning/cases/{{ .Title | slug }}.md", map[string]string{"kind": "case_review", "status": "active", "tags": "learning,case-review"}, []string{"# {{ .Title }}", "", "## 案例背景", "", "## 观察", "", "- ", "", "## 当时判断", "", "- ", "", "## 结果", "", "- ", "", "## 学到什么", "", "- ", "", "## 后续问题", "", "- "}),
		"learning.stock.term":          builtInNoteTemplate("learning.stock.term", "股票术语卡", []string{"股票术语", "交易术语", "Stock Term"}, []string{"stock", "股票", "炒股", "交易", "术语", "概念"}, "starter", true, "learning/stock/terms/{{ .Title | slug }}.md", map[string]string{"kind": "learning", "status": "active", "tags": "learning,stock,term"}, []string{"# {{ .Title }}", "", "## 定义", "", "- ", "", "## 在股票学习中的作用", "", "- ", "", "## 容易误解的点", "", "- ", "", "## 来源", "", "- ", "", "## 边界", "", "仅用于学习和复盘，不构成投资建议。"}),
		"learning.stock.indicator":     builtInNoteTemplate("learning.stock.indicator", "股票指标笔记", []string{"股票指标", "K线指标", "技术分析学习"}, []string{"stock", "股票", "炒股", "K线", "成交量", "指标", "技术分析"}, "starter", true, "learning/stock/indicators/{{ .Title | slug }}.md", map[string]string{"kind": "learning", "status": "active", "tags": "learning,stock,indicator"}, []string{"# {{ .Title }}", "", "## 指标定义", "", "- ", "", "## 观察维度", "", "- ", "", "## 常见误读", "", "- ", "", "## 历史案例", "", "- ", "", "## 边界", "", "仅用于学习、历史观察和模拟练习，不构成投资建议或自动交易决策。"}),
		"learning.stock.case_review":   builtInNoteTemplate("learning.stock.case_review", "股票案例复盘", []string{"股票案例", "行情复盘", "Stock Case Review"}, []string{"stock", "股票", "炒股", "案例", "行情", "复盘"}, "focused", false, "learning/stock/cases/{{ .Title | slug }}.md", map[string]string{"kind": "case_review", "status": "active", "tags": "learning,stock,case-review"}, []string{"# {{ .Title }}", "", "## 案例背景", "", "## 当时可见信息", "", "- ", "", "## 走势记录", "", "- ", "", "## 事后复盘", "", "- ", "", "## 错误清单", "", "- ", "", "## 边界", "", "仅用于历史案例学习，不构成投资建议。"}),
		"learning.stock.trade_journal": builtInNoteTemplate("learning.stock.trade_journal", "模拟交易日志", []string{"模拟交易", "交易日志", "Paper Trade Journal"}, []string{"stock", "股票", "炒股", "模拟", "交易日志", "复盘"}, "focused", false, "learning/stock/journal/{{ .Title | slug }}.md", map[string]string{"kind": "journal", "status": "active", "tags": "learning,stock,paper-trade"}, []string{"# {{ .Title }}", "", "## 模拟场景", "", "- ", "", "## 计划", "", "- ", "", "## 执行记录", "", "- ", "", "## 结果", "", "- ", "", "## 复盘", "", "- ", "", "## 边界", "", "仅用于模拟练习和学习复盘，不构成实际交易建议。"}),
		"learning.stock.risk_rule":     builtInNoteTemplate("learning.stock.risk_rule", "股票风险规则", []string{"风险规则", "交易纪律", "Stock Risk Rule"}, []string{"stock", "股票", "炒股", "风险", "规则", "纪律", "止损"}, "focused", false, "learning/stock/risk/{{ .Title | slug }}.md", map[string]string{"kind": "rule", "status": "active", "tags": "learning,stock,risk-rule"}, []string{"# {{ .Title }}", "", "## 规则", "", "- ", "", "## 触发条件", "", "- ", "", "## 为什么需要", "", "- ", "", "## 违反后的复盘", "", "- ", "", "## 边界", "", "仅用于风险教育和自我约束记录，不构成投资建议。"}),
		"learning.stock.weekly_review": builtInNoteTemplate("learning.stock.weekly_review", "股票学习周复盘", []string{"股票学习复盘", "炒股周复盘", "Stock Weekly Review"}, []string{"stock", "股票", "炒股", "周复盘", "复盘", "学习"}, "focused", false, "learning/stock/reviews/{{ .Title | slug }}.md", map[string]string{"kind": "review", "status": "active", "tags": "learning,stock,weekly-review"}, []string{"# {{ .Title }}", "", "## 本周学习", "", "- ", "", "## 新增术语", "", "- ", "", "## 案例复盘", "", "- ", "", "## 错误与风险", "", "- ", "", "## 下周动作", "", "- ", "", "## 边界", "", "仅用于学习复盘，不构成投资建议。"}),
		"research.topic":               builtInNoteTemplate("research.topic", "研究主题", []string{"研究主题", "资料整理", "Research", "Reference Curation"}, []string{"research", "topic", "研究", "资料"}, "focused", false, "research/{{ .Title | slug }}.md", map[string]string{"kind": "research", "status": "active", "tags": "research,topic"}, []string{"# {{ .Title }}", "", "## 研究问题", "", "## 范围", "", "## 已有线索", "", "- ", "", "## 证据表", "", "- 来源：", "- 结论：", "- 可信度：", "", "## 暂定判断", "", "## 反例或不确定点", "", "- ", "", "## 下一轮问题", "", "- ", "", "## 相关笔记", "", "- "}),
		"idea.research_seed":           builtInNoteTemplate("idea.research_seed", "想法研究种子", []string{"想法", "研究种子", "日后调查", "Idea", "Research Seed"}, []string{"idea", "research-seed", "想法", "调查", "日后"}, "starter", true, "ideas/research/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,research-seed"}, []string{"# {{ .Title }}", "", "## 触发点", "", "## 为什么值得查", "", "## 核心问题", "", "- ", "", "## 已有线索", "", "- ", "", "## 相关笔记", "", "- "}),
		"idea.drama_watch":             builtInNoteTemplate("idea.drama_watch", "看剧想法", []string{"看剧", "剧集", "影视想法", "Drama"}, []string{"drama", "series", "看剧", "电视剧", "影视"}, "starter", true, "ideas/drama/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,media,drama"}, []string{"# {{ .Title }}", "", "## 触发点", "", "## 想观察什么", "", "## 剧情线索", "", "- ", "", "## 人物线索", "", "- ", "", "## 可能关联", "", "- ", "", "## 日后问题", "", "- "}),
		"idea.anime_watch":             builtInNoteTemplate("idea.anime_watch", "动漫想法", []string{"动漫", "动画", "番剧", "Anime"}, []string{"anime", "animation", "动漫", "动画", "番剧"}, "starter", true, "ideas/anime/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,media,anime"}, []string{"# {{ .Title }}", "", "## 触发点", "", "## 设定兴趣", "", "## 角色线索", "", "- ", "", "## 演出线索", "", "- ", "", "## 可借鉴点", "", "- ", "", "## 相关笔记", "", "- "}),
		"idea.game_explore":            builtInNoteTemplate("idea.game_explore", "游戏探索想法", []string{"游戏", "玩法研究", "Game"}, []string{"game", "play", "游戏", "玩法"}, "starter", true, "ideas/games/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,game"}, []string{"# {{ .Title }}", "", "## 触发点", "", "## 想体验或研究", "", "## 玩法线索", "", "- ", "", "## 美术或叙事线索", "", "- ", "", "## 待查问题", "", "- "}),
		"idea.paper_read":              builtInNoteTemplate("idea.paper_read", "论文阅读想法", []string{"论文", "论文阅读", "Paper"}, []string{"paper", "论文", "阅读", "研究"}, "starter", true, "ideas/papers/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,research,paper"}, []string{"# {{ .Title }}", "", "## 为什么要读", "", "## 要回答的问题", "", "- ", "", "## 关键词", "", "- ", "", "## 来源线索", "", "- ", "", "## 相关主题", "", "- "}),
		"idea.novel_read":              builtInNoteTemplate("idea.novel_read", "小说阅读想法", []string{"小说阅读", "阅读想法", "Novel"}, []string{"novel", "reading", "小说", "阅读"}, "starter", true, "ideas/novels/reading/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,reading,novel"}, []string{"# {{ .Title }}", "", "## 想读原因", "", "## 想观察的技法", "", "- ", "", "## 作者或作品线索", "", "- ", "", "## 相关笔记", "", "- "}),
		"idea.novel_write":             builtInNoteTemplate("idea.novel_write", "小说创作想法", []string{"写小说", "小说创作", "Novel Writing"}, []string{"novel", "writing", "写小说", "创作", "小说"}, "starter", true, "ideas/novels/writing/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,writing,novel"}, []string{"# {{ .Title }}", "", "## 灵感", "", "## 核心冲突", "", "## 人物种子", "", "- ", "", "## 世界规则", "", "- ", "", "## 不确定点", "", "- "}),
		"idea.video_note":              builtInNoteTemplate("idea.video_note", "视频笔记想法", []string{"视频", "视频笔记", "Video"}, []string{"video", "视频", "收藏", "笔记"}, "starter", true, "ideas/videos/{{ .Title | slug }}.md", map[string]string{"kind": "idea", "status": "parked", "tags": "idea,video"}, []string{"# {{ .Title }}", "", "## 为什么收藏", "", "## 想提炼什么", "", "## 来源线索", "", "- ", "", "## 关键词", "", "- ", "", "## 相关笔记", "", "- "}),
		"media.drama":                  builtInNoteTemplate("media.drama", "剧集笔记", []string{"看剧", "剧集复盘", "Drama"}, []string{"drama", "series", "看剧", "电视剧", "影视"}, "focused", false, "media/drama/{{ .Title | slug }}.md", map[string]string{"kind": "media", "status": "active", "tags": "media,drama"}, []string{"# {{ .Title }}", "", "## 基本信息", "", "- 类型：", "- 年份/平台：", "- 观看进度：", "", "## 观看背景", "", "## 人物关系", "", "## 剧情结构", "", "## 主题与情绪", "", "## 桥段记录", "", "- ", "", "## 复盘问题", "", "- ", "", "## 相关笔记", "", "- "}),
		"media.anime":                  builtInNoteTemplate("media.anime", "动漫笔记", []string{"动漫", "动画复盘", "Anime"}, []string{"anime", "animation", "动漫", "动画", "番剧"}, "focused", false, "media/anime/{{ .Title | slug }}.md", map[string]string{"kind": "media", "status": "active", "tags": "media,anime"}, []string{"# {{ .Title }}", "", "## 基本信息", "", "- 类型：", "- 年份/制作：", "- 观看进度：", "", "## 设定与世界观", "", "## 角色弧线", "", "## 分镜与演出", "", "## 主题表达", "", "## 可借鉴点", "", "- ", "", "## 相关笔记", "", "- "}),
		"game.playlog":                 builtInNoteTemplate("game.playlog", "游戏体验笔记", []string{"游戏", "游戏体验", "玩法复盘", "Game"}, []string{"game", "playlog", "游戏", "玩法"}, "focused", false, "games/{{ .Title | slug }}.md", map[string]string{"kind": "game", "status": "active", "tags": "game,playlog"}, []string{"# {{ .Title }}", "", "## 基本信息", "", "- 平台：", "- 类型：", "- 体验进度：", "", "## 核心循环", "", "## 系统与数值", "", "## 关卡体验", "", "## 叙事与美术", "", "## 可借鉴点", "", "- ", "", "## 复盘问题", "", "- "}),
		"reading.paper":                builtInNoteTemplate("reading.paper", "论文阅读笔记", []string{"论文阅读", "Paper Reading", "研究"}, []string{"paper", "论文", "阅读", "研究"}, "focused", false, "reading/papers/{{ .Title | slug }}.md", map[string]string{"kind": "research", "status": "active", "tags": "research,paper"}, []string{"# {{ .Title }}", "", "## 论文信息", "", "- 作者：", "- 来源：", "- 年份：", "", "## 研究问题", "", "## 方法", "", "## 核心结论", "", "## 证据质量", "", "## 局限", "", "## 可引用句", "", "- ", "", "## 相关笔记", "", "- "}),
		"reading.novel":                builtInNoteTemplate("reading.novel", "小说阅读笔记", []string{"小说阅读", "Novel Reading", "阅读"}, []string{"novel", "reading", "小说", "阅读"}, "focused", false, "reading/novels/{{ .Title | slug }}.md", map[string]string{"kind": "reading", "status": "active", "tags": "reading,novel"}, []string{"# {{ .Title }}", "", "## 作品信息", "", "- 作者：", "- 类型：", "- 阅读进度：", "", "## 阅读动机", "", "## 人物关系", "", "## 叙事结构", "", "## 主题", "", "## 技法摘录", "", "- ", "", "## 阅读感受", "", "## 相关笔记", "", "- "}),
		"writing.novel":                builtInNoteTemplate("writing.novel", "小说创作笔记", []string{"写小说", "小说创作", "Novel Writing"}, []string{"novel", "writing", "写小说", "创作", "小说"}, "focused", false, "writing/novels/{{ .Title | slug }}.md", map[string]string{"kind": "writing", "status": "active", "tags": "writing,novel"}, []string{"# {{ .Title }}", "", "## 核心概念", "", "## 主题承诺", "", "## 主角与欲望", "", "## 冲突", "", "## 世界规则", "", "## 章节骨架", "", "## 素材线索", "", "- ", "", "## 风险问题", "", "- "}),
		"source.github":                builtInNoteTemplate("source.github", "GitHub Source", []string{"External Source", "GitHub Repository", "Reference Curation"}, []string{"source", "github", "repo"}, "focused", false, "sources/github/{{ .Title | slug }}.md", map[string]string{"kind": "source", "status": "active", "tags": "source/github,reference/source"}, []string{"# {{ .Title }}", "", "Source: {{ .Vars.url }}", "", "## 一句话", "", "", "## Source facts", "", "- Repository: {{ .Vars.url }}", "- Maintainer:", "- License:", "- Last checked:", "", "## Canonical URLs", "", "- README: {{ .Vars.url }}", "- License:", "- Documentation:", "- Related repositories:", "", "## Use decision", "", "- Decision: review before production use", "- Allowed use:", "- Avoid:", "", "## Risk and boundary", "", "- Stability:", "- Legal/license:", "- Supply chain:", "", "## Verification", "", "- [ ] Recheck repository availability", "- [ ] Review license and usage boundary", "- [ ] Test only with explicit user approval", "", "## Related notes", "", "- ", "", "## Next actions", "", "- [ ] Decide whether this source belongs in a project workflow"}, requiredURLVariable("GitHub repository URL")),
		"person.profile":               builtInNoteTemplate("person.profile", "Person Profile", []string{"Person", "Relationship Follow-up"}, []string{"person", "profile"}, "focused", false, "people/{{ .Title }}.md", map[string]string{"kind": "person", "status": "active"}, []string{"# {{ .Title }}", "", "## Relationship", "", "## Context", "", "## Follow-up", "", "- "}),
	}
}
func builtInNoteTemplate(name, title string, useCases, aliases []string, difficulty string, starter bool, pathPattern string, defaults map[string]string, body []string, variableSets ...map[string]templateengine.VariableMetadata) string {
	scenarioID, maturity := workflowScenarioID(name), workflowMaturity(name, templateengine.Metadata{Kind: "note_template"})
	lines := []string{"---", "schema_version: pinax.template.v2", "kind: note_template", "template_kind: note_template", "name: " + name, "title: " + title, "engine: go-template", "scenario_id: " + scenarioID, "maturity: " + maturity, "lifecycle: published_executable", "pack:", "  id: " + difficulty, "  source: builtin", "  readiness: " + maturity}
	appendList := func(header string, items []string) {
		lines = append(lines, header)
		for _, item := range items {
			lines = append(lines, "  - "+item)
		}
	}
	appendList("intents:", append(slices.Clone(useCases), aliases...))
	appendList("use_cases:", useCases)
	appendList("aliases:", aliases)
	lines = append(lines, "difficulty: "+difficulty, "starter: "+boolFact(starter), "output:", "  path_pattern: \""+pathPattern+"\"", "output_policy:", "  path_pattern: \""+pathPattern+"\"", "  allow_override: true", "  write_boundary: vault-content", "  legacy_compatible: true", "proof_gate:", "  status: review_optional", "  manual_review: "+boolFact(name == "meeting.notes" || name == "decision.record"), "  snapshot_required: false", "  receipt_required: false", "after_create_actions:", "  - name: proof_review", "    command: \"pinax proof loop run --vault <vault> --json\"")
	variables := map[string]templateengine.VariableMetadata{}
	for _, vs := range variableSets {
		maps.Copy(variables, vs)
	}
	if len(variables) > 0 {
		lines = append(lines, "variables:")
		for _, k := range slices.Sorted(maps.Keys(variables)) {
			v := variables[k]
			lines = append(lines, "  "+k+":")
			appendIf(&lines, v.Required, "    required: true")
			appendIf(&lines, v.Description != "", "    description: "+v.Description)
			appendIf(&lines, v.Default != "", "    default: "+v.Default)
		}
	}
	lines = append(lines, "defaults:")
	for _, k := range slices.Sorted(maps.Keys(defaults)) {
		lines = append(lines, "  "+k+": "+defaults[k])
	}
	return strings.Join(append(append(append(lines, "---"), body...), ""), "\n")
}
func requiredURLVariable(description string) map[string]templateengine.VariableMetadata {
	return map[string]templateengine.VariableMetadata{"url": {Required: true, Description: description}}
}
func walkVaultTemplates(root string, includeBuiltins, includeLocal bool, fn func(name, body, source string)) {
	if includeBuiltins {
		for name, body := range builtInTemplates() {
			fn(name, body, "builtin")
		}
	}
	if includeLocal {
		if names, err := listTemplates(root); err == nil {
			for _, name := range names {
				if body, err := loadTemplate(root, name); err == nil {
					fn(name, body, "local")
				}
			}
		}
	}
}

type TemplateCatalogItem struct {
	Name               string                                     `json:"name"`
	Source             string                                     `json:"source"`
	Kind               string                                     `json:"kind"`
	Title              string                                     `json:"title,omitempty"`
	UseCases           []string                                   `json:"use_cases,omitempty"`
	Aliases            []string                                   `json:"aliases,omitempty"`
	Difficulty         string                                     `json:"difficulty,omitempty"`
	Starter            bool                                       `json:"starter"`
	ScenarioID         string                                     `json:"scenario_id,omitempty"`
	TemplateKind       string                                     `json:"template_kind,omitempty"`
	Intents            []string                                   `json:"intents,omitempty"`
	VariableSchema     map[string]templateengine.VariableMetadata `json:"variable_schema,omitempty"`
	OutputPolicy       templateengine.TemplateOutputPolicy        `json:"output_policy,omitempty"`
	AfterCreateActions []templateengine.TemplateActionMetadata    `json:"after_create_actions,omitempty"`
	Maturity           string                                     `json:"maturity,omitempty"`
	ProofGate          templateengine.TemplateProofGate           `json:"proof_gate,omitempty"`
	Pack               TemplatePack                               `json:"pack,omitempty"`
	Lifecycle          string                                     `json:"lifecycle,omitempty"`
	Replacement        string                                     `json:"replacement,omitempty"`
	Metrics            map[string]string                          `json:"metrics,omitempty"`
}
type TemplatePack struct {
	ID        string `json:"id,omitempty"`
	Source    string `json:"source,omitempty"`
	Version   string `json:"version,omitempty"`
	Readiness string `json:"readiness,omitempty"`
}
type WorkflowRecommendation struct {
	Template           string                                  `json:"template"`
	ScenarioID         string                                  `json:"scenario_id,omitempty"`
	Maturity           string                                  `json:"maturity,omitempty"`
	Pack               TemplatePack                            `json:"pack,omitempty"`
	FitReason          string                                  `json:"fit_reason,omitempty"`
	PreviewCommand     string                                  `json:"preview_command,omitempty"`
	CreateCommand      string                                  `json:"create_command,omitempty"`
	EvidencePath       string                                  `json:"evidence_path,omitempty"`
	ProofGate          templateengine.TemplateProofGate        `json:"proof_gate,omitempty"`
	AfterCreateActions []templateengine.TemplateActionMetadata `json:"after_create_actions,omitempty"`
	Lifecycle          string                                  `json:"lifecycle,omitempty"`
	Executable         bool                                    `json:"executable"`
	Replacement        string                                  `json:"replacement,omitempty"`
}

func templateCatalogItems(root string) []TemplateCatalogItem {
	items := []TemplateCatalogItem{}
	walkVaultTemplates(root, true, true, func(name, body, source string) {
		if doc, err := templateengine.ParseDocument(name, body); err == nil {
			meta := templateWorkflowMetadata(name, source, doc.Metadata)
			items = append(items, TemplateCatalogItem{Name: name, Source: source, Kind: trimmedOr(doc.Metadata.Kind, "template"), Title: doc.Metadata.Title, UseCases: doc.Metadata.UseCases, Aliases: doc.Metadata.Aliases, Difficulty: doc.Metadata.Difficulty, Starter: doc.Metadata.Starter != nil && *doc.Metadata.Starter, ScenarioID: meta.ScenarioID, TemplateKind: meta.TemplateKind, Intents: meta.Intents, VariableSchema: meta.VariableSchema, OutputPolicy: meta.OutputPolicy, AfterCreateActions: meta.AfterCreateActions, Maturity: meta.Maturity, ProofGate: meta.ProofGate, Pack: TemplatePack{ID: meta.Pack.ID, Source: meta.Pack.Source, Version: meta.Pack.Version, Readiness: meta.Pack.Readiness}, Lifecycle: meta.Lifecycle, Replacement: meta.Replacement, Metrics: meta.Metrics})
		}
	})
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}
func filterTemplateCatalog(items []TemplateCatalogItem, pack, useCase string) []TemplateCatalogItem {
	pack, useCase = strings.ToLower(strings.TrimSpace(pack)), strings.ToLower(strings.TrimSpace(useCase))
	filtered := make([]TemplateCatalogItem, 0, len(items))
	for _, item := range items {
		appendIf(&filtered, (pack == "" || pack == strings.ToLower(item.Pack.ID) || (pack == "starter" && item.Starter)) && (useCase == "" || templateCatalogMatches(item, useCase)), item)
	}
	return filtered
}
func recommendTemplate(items []TemplateCatalogItem, intent string) TemplateCatalogItem {
	needle := strings.ToLower(strings.TrimSpace(intent))
	find := func(match func(TemplateCatalogItem) bool) (TemplateCatalogItem, bool) {
		if idx := slices.IndexFunc(items, match); idx >= 0 {
			return items[idx], true
		}
		return TemplateCatalogItem{}, false
	}
	if needle != "" {
		if item, ok := find(func(it TemplateCatalogItem) bool {
			return it.Kind == "note_template" && templateCatalogExecutable(it) && templateCatalogMatches(it, needle)
		}); ok {
			return item
		}
		if item, ok := find(func(it TemplateCatalogItem) bool {
			return templateCatalogExecutable(it) && templateCatalogMatches(it, needle)
		}); ok {
			return item
		}
	}
	for _, fb := range []string{"note.quick", "inbox.capture"} {
		if item, ok := find(func(it TemplateCatalogItem) bool { return it.Name == fb && templateCatalogExecutable(it) }); ok {
			return item
		}
	}
	if item, ok := find(templateCatalogExecutable); ok {
		return item
	}
	if len(items) > 0 {
		return items[0]
	}
	return TemplateCatalogItem{Name: "note.quick", Source: "builtin", Kind: "note_template", Starter: true, Lifecycle: "published_executable", Pack: TemplatePack{ID: "starter", Source: "builtin", Readiness: "mature"}}
}
func templateCatalogMatches(item TemplateCatalogItem, needle string) bool {
	values := append(append(append([]string{item.Name, item.Title, item.Kind, item.Difficulty, item.TemplateKind, item.Pack.ID, item.Maturity, item.Lifecycle}, item.UseCases...), item.Aliases...), item.Intents...)
	return slices.ContainsFunc(values, func(v string) bool { return strings.Contains(strings.ToLower(v), needle) })
}
func templateCatalogExecutable(item TemplateCatalogItem) bool {
	lc := strings.ToLower(strings.TrimSpace(item.Lifecycle))
	return lc != "draft_design" && lc != "deprecated"
}
func workflowRecommendations(items []TemplateCatalogItem, primary TemplateCatalogItem, intent, root string) []WorkflowRecommendation {
	recs, needle := []WorkflowRecommendation{}, strings.ToLower(strings.TrimSpace(intent))
	appendIf(&recs, primary.Name != "", workflowRecommendation(primary, intent, root, true))
	for _, item := range items {
		if len(recs) >= 4 {
			break
		}
		appendIf(&recs, item.Name != primary.Name && (needle == "" || templateCatalogMatches(item, needle)), workflowRecommendation(item, intent, root, false))
	}
	return recs
}
func workflowRecommendation(item TemplateCatalogItem, intent, root string, primary bool) WorkflowRecommendation {
	fit := "metadata match"
	if strings.TrimSpace(intent) == "" {
		fit = "fallback: no intent provided"
	} else if !templateCatalogMatches(item, strings.ToLower(strings.TrimSpace(intent))) {
		fit = "fallback: conservative capture workflow"
	}
	switch {
	case item.Lifecycle == "draft_design":
		fit = "design-only draft; not executable"
	case item.Lifecycle == "deprecated":
		fit = "deprecated; use replacement when available"
	case primary:
		fit = "primary local metadata match"
	}
	exec, create := templateCatalogExecutable(item), ""
	if exec {
		create = fmt.Sprintf("pinax note add <title> --template %s --vault %s --json", shellQuote(item.Name), shellQuote(root))
	}
	return WorkflowRecommendation{Template: item.Name, ScenarioID: item.ScenarioID, Maturity: item.Maturity, Pack: item.Pack, FitReason: fit, PreviewCommand: fmt.Sprintf("pinax template preview %s --vault %s --json", shellQuote(item.Name), shellQuote(root)), CreateCommand: create, EvidencePath: "command stdout JSON envelope", ProofGate: item.ProofGate, AfterCreateActions: item.AfterCreateActions, Lifecycle: item.Lifecycle, Executable: exec, Replacement: item.Replacement}
}
func templateWorkflowMetadata(name, source string, meta templateengine.Metadata) templateengine.Metadata {
	meta.TemplateKind, meta.ScenarioID = firstNonEmpty(meta.TemplateKind, meta.Kind, "template"), trimmedOr(meta.ScenarioID, workflowScenarioID(name))
	if len(meta.Intents) == 0 {
		meta.Intents = append(slices.Clone(meta.UseCases), meta.Aliases...)
	}
	if len(meta.VariableSchema) == 0 && len(meta.Variables) > 0 {
		meta.VariableSchema = meta.Variables
	}
	meta.Maturity, meta.Lifecycle, meta.Pack.ID = trimmedOr(meta.Maturity, workflowMaturity(name, meta)), trimmedOr(meta.Lifecycle, "published_executable"), trimmedOr(meta.Pack.ID, workflowPackID(meta))
	if meta.Pack.Source == "" {
		if source == "local" {
			meta.Pack.Source = "vault-local"
		} else {
			meta.Pack.Source = source
		}
	}
	meta.Pack.Readiness, meta.ProofGate.Status = trimmedOr(meta.Pack.Readiness, meta.Maturity), trimmedOr(meta.ProofGate.Status, "review_optional")
	meta.OutputPolicy.PathPattern, meta.OutputPolicy.WriteBoundary, meta.OutputPolicy.LegacyCompatible = trimmedOr(meta.OutputPolicy.PathPattern, meta.Output.PathPattern), trimmedOr(meta.OutputPolicy.WriteBoundary, "vault-content"), true
	if len(meta.AfterCreateActions) == 0 && meta.Kind == "note_template" {
		meta.AfterCreateActions = []templateengine.TemplateActionMetadata{{Name: "proof_review", Command: "pinax proof loop run --vault <vault> --json"}}
	}
	return meta
}
func workflowScenarioID(name string) string {
	switch {
	case name == "meeting.notes" || name == "decision.record":
		return "meeting-decision"
	case strings.HasPrefix(name, "sticky."):
		return "capture-sticky"
	case strings.HasPrefix(name, "idea."):
		return "idea-research-seed"
	case strings.HasPrefix(name, "learning.stock."):
		return "stock-learning"
	case strings.HasPrefix(name, "learning."):
		return "learning-pack"
	case strings.HasPrefix(name, "index."):
		return "index-page"
	default:
		return strings.ReplaceAll(name, ".", "-")
	}
}
func workflowMaturity(name string, meta templateengine.Metadata) string {
	switch {
	case strings.HasPrefix(name, "learning.stock."):
		return "exploratory"
	case strings.HasPrefix(name, "idea."), strings.HasPrefix(name, "learning."), meta.Kind == "template", meta.Kind == "":
		return "first-support"
	default:
		return "mature"
	}
}
func workflowPackID(meta templateengine.Metadata) string {
	return firstNonEmpty(meta.Difficulty, pick(meta.Kind == "" || meta.Kind == "template", "legacy", strings.TrimSuffix(meta.Kind, "_template")))
}

const promptIndexEvidence = ".pinax/index.sqlite"

type promptFeedbackPayload struct {
	FeedbackID         string   `json:"feedback_id"`
	PromptAssetID      string   `json:"prompt_asset_id"`
	VersionID          string   `json:"version_id"`
	PromptTemplateHash string   `json:"prompt_template_hash"`
	ExternalRunRef     string   `json:"external_run_ref"`
	Decision           string   `json:"decision"`
	Reason             string   `json:"reason"`
	ArtifactRefs       []string `json:"artifact_refs"`
}

func withPromptRepo(cmd, vaultPath string, fn func(string, *promptasset.Repository) (domain.Projection, error)) (domain.Projection, error) {
	return runVault(cmd, vaultPath, false, func(root string) (domain.Projection, error) {
		repo := must1(promptasset.OpenVaultRepository(root))
		return fn(root, repo)
	})
}

func (s *Service) PromptImport(ctx context.Context, req PromptAssetRequest) (domain.Projection, error) {
	return s.promptImport(ctx, req, "prompt.import")
}
func (s *Service) PromptCreate(ctx context.Context, req PromptAssetRequest) (domain.Projection, error) {
	return s.promptImport(ctx, req, "prompt.create")
}
func (s *Service) PromptShow(ctx context.Context, req PromptAssetRequest) (domain.Projection, error) {
	return s.promptDetails(ctx, req, "prompt.show")
}
func (s *Service) PromptResolve(ctx context.Context, req PromptAssetRequest) (domain.Projection, error) {
	return s.promptDetails(ctx, req, "prompt.resolve")
}
func (s *Service) PromptSearch(ctx context.Context, req PromptAssetRequest) (domain.Projection, error) {
	return withPromptRepo("prompt.search", req.VaultPath, func(_ string, repo *promptasset.Repository) (domain.Projection, error) {
		assets := must1(repo.Search(ctx, promptasset.SearchRequest{Query: req.Query, Domain: req.Domain, Tag: req.Tag, Lifecycle: req.Lifecycle, Limit: req.Limit}))
		p, _ := projWith("prompt.search", "Prompt asset search completed.", map[string]any{"prompt_assets": assets}, []string{promptIndexEvidence}, nil, "results", intFact(len(assets)), "query", req.Query, "domain", req.Domain)
		for i, a := range assets {
			px := fmt.Sprintf("prompt_asset.%d.", i+1)
			p.Facts[px+"id"], p.Facts[px+"lifecycle"], p.Facts[px+"permission"] = a.PromptAssetID, a.Lifecycle, a.Permission
		}
		return p, nil
	})
}
func (s *Service) PromptLifecycle(ctx context.Context, req PromptAssetRequest) (domain.Projection, error) {
	return runVault("prompt.lifecycle", req.VaultPath, false, func(root string) (domain.Projection, error) {
		if strings.TrimSpace(req.Ref) == "" || strings.TrimSpace(req.To) == "" {
			bailErr("argument_required", "prompt lifecycle requires an asset id and --to", "pinax prompt lifecycle <id> --to tested --reason <reason> --vault <vault> --json")
		} else if strings.TrimSpace(req.Reason) == "" {
			bailErr("reason_required", "prompt lifecycle requires --reason", "Record why Pinax changed the lifecycle")
		}
		repo := must1(promptasset.OpenVaultRepository(root))
		record, err := repo.UpdateLifecycle(ctx, req.Ref, req.To)
		if err != nil {
			bailIf(promptasset.IsNotFound(err), "prompt_asset_not_found", "Prompt asset not found", fmt.Sprintf("pinax prompt search %s --vault %s --json", shellQuote(req.Ref), shellQuote(root)))
			bailErr("prompt_lifecycle_invalid", err.Error(), "Use draft, tested, accepted, promoted, or retired")
		}
		feedbackID := lifecycleFeedbackID(record.PromptAssetID, req.To, req.Reason)
		_, _ = repo.ImportFeedback(ctx, promptasset.Feedback{FeedbackID: feedbackID, PromptAssetID: record.PromptAssetID, VersionID: record.CurrentVersionID, PromptTemplateHash: record.PromptTemplateHash, ExternalRunRef: "pinax://prompt/lifecycle", Decision: req.To, Reason: req.Reason})
		p, _ := projWith("prompt.lifecycle", "Prompt asset lifecycle updated.", map[string]any{"prompt_asset": record, "feedback_id": feedbackID}, []string{promptIndexEvidence}, nil, "reason_recorded", "true")
		promptAssetFacts(&p, record)
		return p, nil
	})
}
func (s *Service) PromptFeedbackImport(ctx context.Context, req PromptAssetRequest) (domain.Projection, error) {
	return runVault("prompt.feedback.import", req.VaultPath, false, func(root string) (domain.Projection, error) {
		bailIf(strings.TrimSpace(req.From) == "", "argument_required", "prompt feedback import requires --from", "pinax prompt feedback import --from <file> --vault <vault> --json")
		content, err := os.ReadFile(req.From)
		bailIf(err != nil, "prompt_feedback_source_unreadable", "Prompt feedback source cannot be read", "Check the --from file path and retry")
		var payload promptFeedbackPayload
		if err := json.Unmarshal(content, &payload); err != nil {
			bailErr("prompt_feedback_invalid", err.Error(), "Provide a valid Eikona prompt usage feedback JSON file")
		} else if strings.TrimSpace(payload.FeedbackID) == "" {
			bailErr("prompt_feedback_invalid", "feedback_id is required", "Add feedback_id to the feedback record")
		} else if strings.TrimSpace(payload.PromptAssetID) == "" {
			bailErr("prompt_feedback_invalid", "prompt_asset_id is required", "Add prompt_asset_id to the feedback record")
		}
		feedback := promptasset.Feedback{FeedbackID: payload.FeedbackID, PromptAssetID: payload.PromptAssetID, VersionID: payload.VersionID, PromptTemplateHash: payload.PromptTemplateHash, ExternalRunRef: payload.ExternalRunRef, Decision: payload.Decision, Reason: payload.Reason, ArtifactRefs: payload.ArtifactRefs}
		repo := must1(promptasset.OpenVaultRepository(root))
		if _, err := repo.Resolve(ctx, feedback.PromptAssetID); err != nil {
			bailIf(promptasset.IsNotFound(err), "prompt_asset_not_found", "Prompt asset not found", fmt.Sprintf("pinax prompt import --from <asset-file> --vault %s --json", shellQuote(root)))
			checkErr(err)
		}
		res := must1(repo.ImportFeedback(ctx, feedback))
		var actions []domain.Action
		if res.Record.Decision != "" {
			actions = acts("lifecycle", fmt.Sprintf("pinax prompt lifecycle %s --to %s --reason <reason> --json", shellQuote(res.Record.PromptAssetID), shellQuote(res.Record.Decision)))
		}
		p, _ := projWith("prompt.feedback.import", "Prompt usage feedback imported.", map[string]any{"feedback": res.Record, "imported": res.Imported}, []string{promptIndexEvidence}, actions, "prompt_asset_id", res.Record.PromptAssetID, "feedback_id", res.Record.FeedbackID, "imported", boolFact(res.Imported))
		p.Facts["decision"] = res.Record.Decision
		return p, nil
	})
}
func (s *Service) promptImport(ctx context.Context, req PromptAssetRequest, cmd string) (domain.Projection, error) {
	return runVault(cmd, req.VaultPath, false, func(root string) (domain.Projection, error) {
		if strings.TrimSpace(req.From) == "" {
			verb := strings.TrimPrefix(cmd, "prompt.")
			bailErr("argument_required", "prompt "+verb+" requires --from", "pinax prompt "+verb+" --from <file> --vault <vault> --json")
		}
		content, err := os.ReadFile(req.From)
		bailIf(err != nil, "prompt_asset_source_unreadable", "Prompt asset source cannot be read", "Check the --from file path and retry")
		asset, err := promptasset.Load(content)
		if err != nil {
			bailErr("prompt_asset_invalid", err.Error(), "Provide a valid yeisme.prompt_asset.v1 YAML file")
		} else if err := promptasset.Validate(asset); err != nil {
			bailErr("prompt_asset_invalid", err.Error(), "Fix required prompt asset fields and retry")
		}
		record := must1(must1(promptasset.OpenVaultRepository(root)).Create(ctx, asset))
		summary := pick(cmd == "prompt.create", "Prompt asset created.", "Prompt asset imported.")
		p, _ := projWith(cmd, summary, map[string]any{"prompt_asset": record}, []string{promptIndexEvidence}, acts("resolve", fmt.Sprintf("pinax prompt resolve pinax://prompt/%s --agent", shellQuote(record.PromptAssetID))))
		promptAssetFacts(&p, record)
		return p, nil
	})
}
func (s *Service) promptDetails(ctx context.Context, req PromptAssetRequest, cmd string) (domain.Projection, error) {
	return runVault(cmd, req.VaultPath, false, func(root string) (domain.Projection, error) {
		if strings.TrimSpace(req.Ref) == "" {
			hint := pick(cmd == "prompt.resolve", "pinax prompt resolve pinax://prompt/<id> --vault <vault> --agent", "pinax prompt show <id> --vault <vault> --json")
			bailErr("argument_required", cmd+" requires a prompt asset id or URI", hint)
		}
		details, err := must1(promptasset.OpenVaultRepository(root)).Details(ctx, req.Ref)
		if err != nil {
			bailIf(promptasset.IsNotFound(err), "prompt_asset_not_found", "Prompt asset not found", fmt.Sprintf("pinax prompt search %s --vault %s --json", shellQuote(req.Ref), shellQuote(root)))
			checkErr(err)
		}
		summary := pick(cmd == "prompt.resolve", "Prompt asset resolved.", "Prompt asset details read.")
		p, _ := projWith(cmd, summary, map[string]any{"prompt_asset": details.Asset, "version": details.Version, "source_refs": details.SourceRefs}, []string{promptIndexEvidence}, acts("resolve", fmt.Sprintf("pinax prompt resolve pinax://prompt/%s --agent", shellQuote(details.Asset.PromptAssetID))))
		promptAssetFacts(&p, details.Asset)
		return p, nil
	})
}
func promptAssetFacts(p *domain.Projection, asset noteindex.PromptAssetRecord) {
	p.Facts["prompt_asset_id"], p.Facts["version"], p.Facts["lifecycle"], p.Facts["permission"], p.Facts["domain"] = asset.PromptAssetID, asset.CurrentVersionID, asset.Lifecycle, asset.Permission, asset.Domain
	setNonEmptyFacts(p.Facts, "owner_project", asset.OwnerProject)
}
