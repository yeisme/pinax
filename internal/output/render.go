package output

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/domain"
	noterender "github.com/yeisme/pinax/internal/render"
)

type Mode string

const (
	ModeSummary Mode = "summary"
	ModeAgent   Mode = "agent"
	ModeJSON    Mode = "json"
	ModeEvents  Mode = "events"
	ModeExplain Mode = "explain"
)

type RenderOptions struct {
	Style        string
	ColorMode    string
	ThemeName    string
	ThemeRoles   map[string]string
	Width        int
	Markdown     MarkdownOptions
	IsTerminal   bool
	JSONIndent   string
	SyncPreview  string
	SyncLimit    int
	SyncLimitSet bool
	ContentDiff  bool
}

type MarkdownOptions struct {
	Enabled bool
	Style   string
	Pager   string
}

// Render renders p in mode with default options.
func Render(w io.Writer, mode Mode, p domain.Projection) error {
	return RenderWithOptions(w, mode, p, RenderOptions{})
}

// RenderWithOptions redacts and renders p in the selected output mode.
// --json, --agent, and --events emit pure machine-readable output with zero ANSI.
// Default human summary uses shared/cli-kit/uxkit (Badge, Table, RenderKV, ErrorWithHint).
func RenderWithOptions(w io.Writer, mode Mode, p domain.Projection, opts RenderOptions) error {
	if p.SpecVersion == "" {
		p.SpecVersion = "1.0"
	}
	if mode == "" {
		mode = ModeSummary
	}
	p.Mode = string(mode)
	ApplyProjectionRedaction(&p)

	switch mode {
	case ModeJSON:
		return renderJSON(w, p, opts)
	case ModeAgent:
		return renderAgent(w, p)
	case ModeEvents:
		return renderEvents(w, p)
	case ModeExplain:
		return renderExplain(w, p, opts)
	default:
		return renderSummary(w, p, opts)
	}
}

func renderJSON(w io.Writer, p domain.Projection, opts RenderOptions) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	indent := opts.JSONIndent
	if indent == "" {
		indent = "  "
	}
	enc.SetIndent("", indent)
	return enc.Encode(p)
}

func renderAgent(w io.Writer, p domain.Projection) error {
	writeKV := func(k, v string) error {
		v = strings.ReplaceAll(strings.ReplaceAll(v, "\r", " "), "\n", " ")
		_, err := fmt.Fprintf(w, "%s=%s\n", k, v)
		return err
	}
	for _, pair := range [][2]string{
		{"spec_version", p.SpecVersion},
		{"mode", "agent"},
		{"command", p.Command},
		{"status", p.Status},
		{"summary", p.Summary},
	} {
		if pair[1] != "" {
			if err := writeKV(pair[0], pair[1]); err != nil {
				return err
			}
		}
	}
	keys := make([]string, 0, len(p.Facts))
	for k := range p.Facts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := writeKV("fact."+k, p.Facts[k]); err != nil {
			return err
		}
	}
	for i, warn := range p.Warnings {
		if err := writeKV(fmt.Sprintf("warning.%d.code", i+1), warn.Code); err != nil {
			return err
		}
		if warn.Message != "" {
			if err := writeKV(fmt.Sprintf("warning.%d.message", i+1), warn.Message); err != nil {
				return err
			}
		}
	}
	for i, act := range p.Actions {
		if err := writeKV(fmt.Sprintf("action.%d.name", i+1), act.Name); err != nil {
			return err
		}
		if act.Command != "" {
			if err := writeKV(fmt.Sprintf("action.%d.command", i+1), act.Command); err != nil {
				return err
			}
		}
	}
	if p.Error != nil {
		if err := writeKV("error.code", p.Error.Code); err != nil {
			return err
		}
		if err := writeKV("error.message", p.Error.Message); err != nil {
			return err
		}
		if p.Error.Hint != "" {
			if err := writeKV("error.hint", p.Error.Hint); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderEvents(w io.Writer, p domain.Projection) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{
		"type":    "start",
		"command": p.Command,
		"status":  "running",
	}); err != nil {
		return err
	}
	for _, st := range p.PipelineStages {
		if err := enc.Encode(st); err != nil {
			return err
		}
	}
	endType := "end"
	if p.Status == "failed" || p.Error != nil {
		endType = "error"
	}
	payload := map[string]any{
		"type":    endType,
		"command": p.Command,
		"status":  p.Status,
		"summary": p.Summary,
		"facts":   p.Facts,
	}
	if p.Error != nil {
		payload["error"] = p.Error
	}
	return enc.Encode(payload)
}

func resolveTheme(w io.Writer, opts RenderOptions) uxkit.Theme {
	switch strings.ToLower(strings.TrimSpace(opts.ColorMode)) {
	case "never", "off", "false":
		return uxkit.Theme{Color: false, Unicode: false}
	case "always", "on", "true":
		return uxkit.Theme{Color: true, Unicode: true}
	}
	if opts.IsTerminal {
		return uxkit.Theme{Color: true, Unicode: true}
	}
	return uxkit.DefaultTheme(w)
}

func renderExplain(w io.Writer, p domain.Projection, opts RenderOptions) error {
	theme := resolveTheme(w, opts)
	items := []uxkit.KVItem{
		{Key: "command", Value: p.Command},
		{Key: "status", Value: theme.Badge(uxkit.BadgeForState(p.Status), p.Status)},
		{Key: "summary", Value: p.Summary},
	}
	keys := make([]string, 0, len(p.Facts))
	for k := range p.Facts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		items = append(items, uxkit.KVItem{Key: k, Value: p.Facts[k]})
	}
	if len(p.Evidence) > 0 {
		items = append(items, uxkit.KVItem{Key: "evidence", Value: strings.Join(p.Evidence, ", ")})
	}
	return uxkit.RenderKV(w, theme, "Explain: "+p.Command, items)
}

func renderSummary(w io.Writer, p domain.Projection, opts RenderOptions) error {
	theme := resolveTheme(w, opts)

	if p.Error != nil {
		return uxkit.ErrorWithHint(w, theme, p.Error, p.Error.Hint, firstActionCommand(p.Actions))
	}

	if rv, ok := p.Data.(noterender.View); ok {
		_, err := io.WriteString(w, noterender.Text(rv))
		return err
	}

	badge := theme.Badge(uxkit.BadgeForState(p.Status), p.Status)
	header := strings.TrimSpace(p.Summary)
	if header == "" {
		header = p.Command
	}
	if _, err := fmt.Fprintf(w, "%s  %s\n", badge, theme.Bold(header)); err != nil {
		return err
	}

	if rendered := renderKnownTables(w, theme, p.Data); !rendered && len(p.Facts) > 0 {
		keys := make([]string, 0, len(p.Facts))
		for k := range p.Facts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make([]uxkit.KVItem, 0, len(keys))
		for _, k := range keys {
			if strings.TrimSpace(p.Facts[k]) != "" {
				items = append(items, uxkit.KVItem{Key: k, Value: p.Facts[k]})
			}
		}
		if len(items) > 0 {
			if err := uxkit.RenderKV(w, theme, "", items); err != nil {
				return err
			}
		}
	}

	for _, warn := range p.Warnings {
		if _, err := fmt.Fprintf(w, "  %s %s\n", theme.Badge(uxkit.BadgeWarn, warn.Code), warn.Message); err != nil {
			return err
		}
	}
	if next := firstActionCommand(p.Actions); next != "" {
		if _, err := fmt.Fprintf(w, "  %s %s\n", theme.Cyan("next:"), theme.Code(next)); err != nil {
			return err
		}
	}
	return nil
}

func renderKnownTables(w io.Writer, theme uxkit.Theme, data any) bool {
	m, ok := data.(map[string]any)
	if !ok {
		return false
	}
	if notes, ok := m["notes"].([]domain.Note); ok && len(notes) > 0 {
		tb := uxkit.NewTableColumns(theme,
			uxkit.Column{Header: "ID", MaxWidth: 20},
			uxkit.Column{Header: "Title", MaxWidth: 40},
			uxkit.Column{Header: "Status", MaxWidth: 12},
			uxkit.Column{Header: "Path", MaxWidth: 48},
		)
		for _, n := range notes[:min(len(notes), 30)] {
			tb.AddRow(n.ID, n.Title, n.Status, n.Path)
		}
		_ = tb.Render(w)
		return true
	}
	if projects, ok := m["projects"].([]domain.Project); ok && len(projects) > 0 {
		tb := uxkit.NewTableColumns(theme,
			uxkit.Column{Header: "Slug", MaxWidth: 24},
			uxkit.Column{Header: "Name", MaxWidth: 32},
			uxkit.Column{Header: "Prefix", MaxWidth: 36},
		)
		for _, pr := range projects {
			tb.AddRow(pr.Slug, pr.Name, pr.NotesPrefix)
		}
		_ = tb.Render(w)
		return true
	}
	return false
}

func firstActionCommand(actions []domain.Action) string {
	idx := slices.IndexFunc(actions, func(a domain.Action) bool { return strings.TrimSpace(a.Command) != "" })
	if idx < 0 {
		return ""
	}
	return actions[idx].Command
}
