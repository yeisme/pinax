package templateengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	pathpkg "path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

const (
	EngineGoTemplate = "go-template"
	EngineSimple     = "simple"
	SchemaVersionV2  = "pinax.template.v2"
)

type (
	Engine           struct{}
	TemplateDocument struct {
		Name, Engine, Body string
		Metadata           Metadata
		Issues             []Issue
	}
	Context struct {
		Title, Date, DateTime, Project string
		Tags                           []string
		Vars, Defaults                 map[string]string
		Queries                        map[string]QueryResult
	}
	QueryResult struct {
		Columns []string
		Rows    []map[string]string
	}
	RenderResult struct {
		Body   string
		Issues []Issue
	}
	Issue struct{ Code, Message string }
	Error struct {
		Code, Message string
		Err           error
	}
)

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func New() *Engine { return &Engine{} }
func ErrorCode(err error) string {
	var te *Error
	if errors.As(err, &te) {
		return te.Code
	}
	return ""
}

type Metadata struct {
	SchemaVersion      string                              `yaml:"schema_version" json:"schema_version"`
	Name               string                              `yaml:"name" json:"name,omitempty"`
	Title              string                              `yaml:"title" json:"title,omitempty"`
	TemplateKind       string                              `yaml:"template_kind" json:"template_kind,omitempty"`
	ScenarioID         string                              `yaml:"scenario_id" json:"scenario_id,omitempty"`
	Intents            []string                            `yaml:"intents" json:"intents,omitempty"`
	UseCases           []string                            `yaml:"use_cases" json:"use_cases,omitempty"`
	Aliases            []string                            `yaml:"aliases" json:"aliases,omitempty"`
	Difficulty         string                              `yaml:"difficulty" json:"difficulty,omitempty"`
	Starter            *bool                               `yaml:"starter" json:"starter,omitempty"`
	Engine             string                              `yaml:"engine" json:"engine,omitempty"`
	Kind               string                              `yaml:"kind" json:"kind,omitempty"`
	Output             TemplateOutputMetadata              `yaml:"output" json:"output,omitempty"`
	OutputPolicy       TemplateOutputPolicy                `yaml:"output_policy" json:"output_policy,omitempty"`
	Variables          map[string]VariableMetadata         `yaml:"variables" json:"variables,omitempty"`
	VariableSchema     map[string]VariableMetadata         `yaml:"variable_schema" json:"variable_schema,omitempty"`
	Defaults           map[string]string                   `yaml:"defaults" json:"defaults,omitempty"`
	Example            Example                             `yaml:"example" json:"example,omitempty"`
	Queries            map[string]TemplateQueryDeclaration `yaml:"queries" json:"queries,omitempty"`
	AfterCreateActions []TemplateActionMetadata            `yaml:"after_create_actions" json:"after_create_actions,omitempty"`
	Maturity           string                              `yaml:"maturity" json:"maturity,omitempty"`
	ProofGate          TemplateProofGate                   `yaml:"proof_gate" json:"proof_gate,omitempty"`
	Pack               TemplatePackMetadata                `yaml:"pack" json:"pack,omitempty"`
	Lifecycle          string                              `yaml:"lifecycle" json:"lifecycle,omitempty"`
	Replacement        string                              `yaml:"replacement" json:"replacement,omitempty"`
	Metrics            map[string]string                   `yaml:"metrics" json:"metrics,omitempty"`
}

type TemplateOutputMetadata struct {
	PathPattern string `yaml:"path_pattern" json:"path_pattern,omitempty"`
}
type TemplateOutputPolicy struct {
	PathPattern      string `yaml:"path_pattern" json:"path_pattern,omitempty"`
	AllowOverride    bool   `yaml:"allow_override" json:"allow_override,omitempty"`
	WriteBoundary    string `yaml:"write_boundary" json:"write_boundary,omitempty"`
	LegacyCompatible bool   `yaml:"legacy_compatible" json:"legacy_compatible,omitempty"`
}
type VariableMetadata struct {
	Required    bool   `yaml:"required" json:"required,omitempty"`
	Description string `yaml:"description" json:"description,omitempty"`
	Default     string `yaml:"default" json:"default,omitempty"`
}
type Example struct {
	Title   string            `yaml:"title" json:"title,omitempty"`
	Project string            `yaml:"project" json:"project,omitempty"`
	Tags    []string          `yaml:"tags" json:"tags,omitempty"`
	Vars    map[string]string `yaml:"vars" json:"vars,omitempty"`
}
type TemplateQueryDeclaration struct {
	Language string `yaml:"language" json:"language,omitempty"`
	SQL      string `yaml:"sql" json:"sql,omitempty"`
	Kind     string `yaml:"kind" json:"kind,omitempty"`
	MaxRows  int    `yaml:"max_rows" json:"max_rows,omitempty"`
	Required bool   `yaml:"required" json:"required,omitempty"`
}
type TemplateActionMetadata struct {
	Name    string `yaml:"name" json:"name,omitempty"`
	Command string `yaml:"command" json:"command,omitempty"`
}
type TemplateProofGate struct {
	Status           string `yaml:"status" json:"status,omitempty"`
	ManualReview     bool   `yaml:"manual_review" json:"manual_review,omitempty"`
	SnapshotRequired bool   `yaml:"snapshot_required" json:"snapshot_required,omitempty"`
	ReceiptRequired  bool   `yaml:"receipt_required" json:"receipt_required,omitempty"`
	RestoreHint      string `yaml:"restore_hint" json:"restore_hint,omitempty"`
}
type TemplatePackMetadata struct {
	ID        string `yaml:"id" json:"id,omitempty"`
	Source    string `yaml:"source" json:"source,omitempty"`
	Version   string `yaml:"version" json:"version,omitempty"`
	Readiness string `yaml:"readiness" json:"readiness,omitempty"`
}
type ManagedBlock struct {
	Name         string `json:"name"`
	Start        int    `json:"start"`
	End          int    `json:"end"`
	ContentStart int    `json:"-"`
	ContentEnd   int    `json:"-"`
}

var (
	simpleVariablePattern    = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_:-]*)\s*\}\}`)
	fencedQueryPattern       = regexp.MustCompile("(?ms)^```pinax-sql[ \t]+([A-Za-z_][A-Za-z0-9_:-]*)[ \t]*\n(.*?)\n```[ \t]*(?:\n|$)")
	managedBlockOpenPattern  = regexp.MustCompile(`<!--\s*pinax:managed\s+name=([A-Za-z0-9_.:-]+)\s*-->`)
	managedBlockClosePattern = regexp.MustCompile(`<!--\s*/pinax:managed\s*-->`)
	reservedOutputDirs       = []string{".pinax", ".git", "attachments", "temp", "dist", "node_modules", "vendor"}
)

func (e *Engine) Render(doc TemplateDocument, ctx Context) (RenderResult, error) {
	if strings.TrimSpace(doc.Engine) != EngineGoTemplate {
		return renderSimple(doc.Body, ctx)
	}
	tmpl, err := template.New(doc.Name).Option("missingkey=error").Funcs(safeFuncMap()).Parse(doc.Body)
	if err != nil {
		return RenderResult{}, &Error{Code: "template_parse_failed", Message: "模板解析失败", Err: err}
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, ctx.withDefaults(doc.Metadata)); err != nil {
		code, msg := "template_render_failed", "模板渲染失败"
		if strings.Contains(err.Error(), "map has no entry for key") || strings.Contains(err.Error(), "can't evaluate field") {
			code, msg = "template_variable_missing", "缺少模板变量"
		}
		return RenderResult{}, &Error{Code: code, Message: msg, Err: err}
	}
	return RenderResult{Body: out.String()}, nil
}

func (e *Engine) RenderBounded(ctx context.Context, doc TemplateDocument, values Context, maxBytes int) (RenderResult, error) {
	if err := ctx.Err(); err != nil {
		return RenderResult{}, err
	}
	if maxBytes < 1 || len(doc.Body) > maxBytes {
		return RenderResult{}, &Error{Code: "template_budget_exceeded", Message: "Template exceeds the interactive budget"}
	}
	out := &boundedTemplateWriter{ctx: ctx, remaining: maxBytes}
	if doc.Engine != EngineGoTemplate {
		vars, pos := simpleContext(values), 0
		for _, m := range simpleVariablePattern.FindAllStringSubmatchIndex(doc.Body, -1) {
			val, ok := vars[doc.Body[m[2]:m[3]]]
			if !ok {
				return RenderResult{}, &Error{Code: "template_variable_missing", Message: "Template variable is unavailable"}
			}
			if _, err := out.Write([]byte(doc.Body[pos:m[0]] + val)); err != nil {
				return RenderResult{}, err
			}
			pos = m[1]
		}
		if _, err := out.Write([]byte(doc.Body[pos:])); err != nil {
			return RenderResult{}, err
		}
		return RenderResult{Body: out.String()}, nil
	}
	dateVal, err := time.Parse("2006-01-02", values.Date)
	if err != nil {
		return RenderResult{}, &Error{Code: "template_variable_missing", Message: "Bounded template requires a calendar date"}
	}
	fns := safeFuncMap()
	fns["date"] = func(layout string) string {
		if layout == "" {
			layout = "2006-01-02"
		}
		return dateVal.Format(layout)
	}
	tmpl, err := template.New(doc.Name).Option("missingkey=error").Funcs(fns).Parse(doc.Body)
	if err != nil {
		return RenderResult{}, &Error{Code: "template_parse_failed", Message: "Template could not be parsed"}
	}
	if !boundedTemplateSyntax(tmpl) {
		return RenderResult{}, &Error{Code: "template_unsupported", Message: "Interactive templates support scalar fields and date() only"}
	}
	if err := tmpl.Execute(out, values.withDefaults(doc.Metadata)); err != nil {
		return RenderResult{}, &Error{Code: "template_render_failed", Message: "Template exceeded its budget or could not be rendered", Err: err}
	}
	return RenderResult{Body: out.String()}, nil
}

func boundedTemplateSyntax(tmpl *template.Template) bool {
	if len(tmpl.Templates()) != 1 {
		return false
	}
	for _, n := range tmpl.Root.Nodes {
		if _, isText := n.(*parse.TextNode); isText {
			continue
		}
		node, ok := n.(*parse.ActionNode)
		if !ok || len(node.Pipe.Decl) != 0 || len(node.Pipe.Cmds) != 1 {
			return false
		}
		args := node.Pipe.Cmds[0].Args
		if len(args) == 1 {
			f, ok := args[0].(*parse.FieldNode)
			if !ok || (len(f.Ident) == 1 && !slices.Contains([]string{"Title", "Date", "DateTime", "Project"}, f.Ident[0])) ||
				(len(f.Ident) != 1 && (len(f.Ident) != 2 || (f.Ident[0] != "Vars" && f.Ident[0] != "Defaults"))) {
				return false
			}
		} else if len(args) == 2 {
			fn, ok1 := args[0].(*parse.IdentifierNode)
			lit, ok2 := args[1].(*parse.StringNode)
			if !ok1 || fn.Ident != "date" || !ok2 || len(lit.Text) > 64 {
				return false
			}
		} else {
			return false
		}
	}
	return true
}

type boundedTemplateWriter struct {
	bytes.Buffer
	ctx       context.Context
	remaining int
}

func (w *boundedTemplateWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > w.remaining {
		return 0, &Error{Code: "template_budget_exceeded", Message: "Template result exceeds the interactive budget"}
	}
	w.remaining -= len(p)
	return w.Buffer.Write(p)
}

func renderSimple(body string, ctx Context) (RenderResult, error) {
	vals, seen, missing := simpleContext(ctx), map[string]bool{}, []string(nil)
	for _, m := range simpleVariablePattern.FindAllStringSubmatch(body, -1) {
		if len(m) >= 2 && !seen[m[1]] {
			if _, ok := vals[m[1]]; !ok {
				missing, seen[m[1]] = append(missing, m[1]), true
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return RenderResult{}, &Error{Code: "template_variable_missing", Message: "缺少模板变量: " + strings.Join(missing, ",")}
	}
	rendered := simpleVariablePattern.ReplaceAllStringFunc(body, func(tok string) string {
		if m := simpleVariablePattern.FindStringSubmatch(tok); len(m) >= 2 {
			return vals[m[1]]
		}
		return tok
	})
	return RenderResult{Body: rendered}, nil
}

func simpleContext(ctx Context) map[string]string {
	vals := map[string]string{"title": ctx.Title, "date": ctx.Date, "datetime": ctx.DateTime, "project": ctx.Project, "tags": strings.Join(ctx.Tags, ", ")}
	maps.Copy(vals, ctx.Defaults)
	maps.Copy(vals, ctx.Vars)
	return vals
}

func (ctx Context) withDefaults(meta Metadata) Context {
	merged := make(map[string]string, len(meta.Defaults)+len(meta.Variables)+len(ctx.Defaults)+len(ctx.Vars))
	maps.Copy(merged, meta.Defaults)
	for k, v := range meta.Variables {
		if v.Default != "" {
			merged[k] = v.Default
		}
	}
	maps.Copy(merged, ctx.Defaults)
	maps.Copy(merged, ctx.Vars)
	ctx.Vars = merged
	return ctx
}

func safeFuncMap() template.FuncMap {
	return template.FuncMap{
		"upper": strings.ToUpper, "lower": strings.ToLower, "quote": strconv.Quote,
		"join":  func(sep string, vals []string) string { return strings.Join(vals, sep) },
		"table": renderQueryTable, "list": renderQueryList, "slug": slug,
		"title": func(v string) string {
			w := strings.Fields(strings.ToLower(v))
			for i, s := range w {
				w[i] = strings.ToUpper(s[:1]) + s[1:]
			}
			return strings.Join(w, " ")
		},
		"default": func(fb, v any) any {
			if v == nil {
				return fb
			}
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				return fb
			}
			return v
		},
		"date": func(layout string) string {
			if strings.TrimSpace(layout) == "" {
				layout = "2006-01-02"
			}
			return time.Now().UTC().Format(layout)
		},
		"yaml": func(v any) string { out, _ := yaml.Marshal(v); return strings.TrimSpace(string(out)) },
		"json": func(v any) string { out, _ := json.Marshal(v); return string(out) },
	}
}

func slug(value string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteRune('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func renderQueryTable(res QueryResult) string {
	if len(res.Columns) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("| " + strings.Join(res.Columns, " | ") + " |\n| " + strings.Join(slices.Repeat([]string{"---"}, len(res.Columns)), " | ") + " |\n")
	for _, row := range res.Rows {
		cells := make([]string, len(res.Columns))
		for i, col := range res.Columns {
			cells[i] = strings.ReplaceAll(strings.ReplaceAll(row[col], "\n", " "), "|", "\\|")
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func renderQueryList(res QueryResult, col string) string {
	if col = strings.TrimSpace(col); col == "" && len(res.Columns) > 0 {
		col = res.Columns[0]
	}
	var items []string
	for _, row := range res.Rows {
		if v := strings.TrimSpace(row[col]); col != "" && v != "" {
			items = append(items, "- "+v)
		}
	}
	return strings.Join(items, "\n")
}

func ParseDocument(name, content string) (TemplateDocument, error) {
	metaRaw, body, hasFM, closed := splitYAMLFrontmatter(content)
	body, fenced := extractFencedQueries(body)
	if hasFM && !closed {
		return TemplateDocument{}, &Error{Code: "template_frontmatter_unclosed", Message: "frontmatter 未闭合"}
	}
	doc := TemplateDocument{Name: name, Engine: EngineSimple, Body: body}
	if len(fenced) > 0 {
		doc.Metadata.Queries = fenced
	}
	if !hasFM {
		return doc, nil
	}
	var meta Metadata
	if err := yaml.Unmarshal([]byte(metaRaw), &meta); err != nil {
		return TemplateDocument{}, &Error{Code: "template_schema_invalid", Message: "模板 metadata 无法解析", Err: err}
	}
	switch strings.TrimSpace(meta.SchemaVersion) {
	case "pinax.template_design.v1":
		doc.Issues = append(doc.Issues, Issue{Code: "template_design_legacy", Message: "模板仍是设计稿 metadata"})
		return doc, nil
	case SchemaVersionV2:
	default:
		return doc, nil
	}
	if err := validateMetadata(meta); err != nil {
		return TemplateDocument{}, err
	}
	if meta.Engine == "" {
		meta.Engine = EngineSimple
	}
	if len(meta.Queries) > 0 || len(fenced) > 0 {
		merged := make(map[string]TemplateQueryDeclaration, len(meta.Queries)+len(fenced))
		for k, q := range meta.Queries {
			if q.Language == "" {
				q.Language = "sql"
			}
			merged[k] = q
		}
		maps.Copy(merged, fenced)
		meta.Queries = merged
	}
	doc.Engine, doc.Metadata = meta.Engine, meta
	return doc, nil
}

func splitYAMLFrontmatter(content string) (string, string, bool, bool) {
	if !strings.HasPrefix(content, "---\n") {
		return "", content, false, false
	}
	lines := strings.Split(content[4:], "\n")
	if i := slices.Index(lines, "---"); i >= 0 {
		return strings.Join(lines[:i], "\n"), strings.TrimPrefix(strings.Join(lines[i+1:], "\n"), "\n"), true, true
	}
	return "", content, true, false
}

func validateMetadata(meta Metadata) error {
	schemaErr := func(msg string) error { return &Error{Code: "template_schema_invalid", Message: msg} }
	if meta.Engine != "" && meta.Engine != EngineSimple && meta.Engine != EngineGoTemplate {
		return schemaErr("模板 engine 不受支持")
	}
	if pat := strings.TrimSpace(strings.ReplaceAll(meta.Output.PathPattern, "\\", "/")); pat != "" {
		clean := pathpkg.Clean(pat)
		first, _, _ := strings.Cut(clean, "/")
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(pat, "/") || strings.HasPrefix(pat, "~/") || slices.Contains(reservedOutputDirs, first) {
			return &Error{Code: "template_output_path_invalid", Message: "模板输出路径非法: " + pat}
		}
	}
	checkKey := func(k, label string) error {
		if !simpleVariablePattern.MatchString("{{" + k + "}}") {
			return schemaErr(label + " key 非法: " + k)
		}
		return nil
	}
	for k := range meta.Variables {
		if err := checkKey(k, "模板变量"); err != nil {
			return err
		}
	}
	for k := range meta.Defaults {
		if err := checkKey(k, "默认变量"); err != nil {
			return err
		}
	}
	for name, q := range meta.Queries {
		if err := checkKey(name, "模板查询"); err != nil {
			return err
		}
		if lang := strings.TrimSpace(q.Language); lang != "" && lang != "sql" {
			return schemaErr("模板查询 language 不受支持: " + name)
		}
		if strings.TrimSpace(q.SQL) == "" {
			return schemaErr("模板查询 SQL 不能为空: " + name)
		}
	}
	return nil
}

func extractFencedQueries(body string) (string, map[string]TemplateQueryDeclaration) {
	queries := map[string]TemplateQueryDeclaration{}
	rewritten := fencedQueryPattern.ReplaceAllStringFunc(body, func(block string) string {
		if m := fencedQueryPattern.FindStringSubmatch(block); len(m) >= 3 {
			queries[m[1]] = TemplateQueryDeclaration{Language: "sql", SQL: strings.TrimSpace(m[2])}
			return ""
		}
		return block
	})
	if len(queries) == 0 {
		return body, nil
	}
	return strings.TrimLeft(rewritten, "\n"), queries
}

func InspectManagedBlocks(body string) ([]ManagedBlock, error) {
	blocks, seen, pos := []ManagedBlock{}, map[string]bool{}, 0
	for {
		open := managedBlockOpenPattern.FindStringSubmatchIndex(body[pos:])
		if open == nil {
			return blocks, nil
		}
		start, cStart, name := pos+open[0], pos+open[1], body[pos+open[2]:pos+open[3]]
		close := managedBlockClosePattern.FindStringIndex(body[cStart:])
		if close == nil {
			return nil, &Error{Code: "managed_block_unclosed", Message: "托管区块缺少结束标记"}
		}
		if seen[name] {
			return nil, &Error{Code: "managed_block_ambiguous", Message: "托管区块名称重复: " + name}
		}
		seen[name] = true
		blocks = append(blocks, ManagedBlock{Name: name, Start: start, End: cStart + close[1], ContentStart: cStart, ContentEnd: cStart + close[0]})
		pos = cStart + close[1]
	}
}

func ReplaceManagedBlock(body, name, replacement string) (string, error) {
	blocks, err := InspectManagedBlocks(body)
	if err != nil {
		return "", err
	}
	for _, b := range blocks {
		if b.Name == name {
			if trimmed := strings.Trim(replacement, "\n"); trimmed != "" {
				return body[:b.ContentStart] + "\n" + trimmed + "\n" + body[b.ContentEnd:], nil
			}
			return body[:b.ContentStart] + "\n" + body[b.ContentEnd:], nil
		}
	}
	return "", &Error{Code: "managed_block_missing", Message: "未找到托管区块: " + name}
}
