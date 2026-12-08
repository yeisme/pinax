package embeddeddocs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

const outputSpecVersion = "1.0"

// CommandOption customizes NewDocsCommand behavior.
type CommandOption func(*commandConfig)

type commandConfig struct {
	isTTY   func(io.Writer) bool
	noColor func() bool
}

// WithTTYDetector overrides TTY detection for testing or custom terminal wrappers.
func WithTTYDetector(fn func(io.Writer) bool) CommandOption {
	return func(c *commandConfig) {
		if fn != nil {
			c.isTTY = fn
		}
	}
}

// WithNoColorFunc overrides NO_COLOR detection for testing.
func WithNoColorFunc(fn func() bool) CommandOption {
	return func(c *commandConfig) {
		if fn != nil {
			c.noColor = fn
		}
	}
}

type cliEnvelope struct {
	SpecVersion string      `json:"spec_version"`
	Mode        string      `json:"mode"`
	Command     string      `json:"command"`
	Status      string      `json:"status"`
	Summary     string      `json:"summary,omitempty"`
	Facts       any         `json:"facts,omitempty"`
	Actions     []cliAction `json:"actions,omitempty"`
	Data        any         `json:"data,omitempty"`
	Error       *cliError   `json:"error,omitempty"`
}

type cliAction struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

type cliError struct {
	Code       string         `json:"code"`
	Message    string         `json:"message"`
	Suggestion string         `json:"suggestion,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
}

// NewDocsCommand returns a ready-to-use Cobra command implementing:
//   - <cli> docs                 (grouped directory + summary)
//   - <cli> docs list            (explicit alias for directory)
//   - <cli> docs <topic>         (TTY-formatted guide or raw Markdown when piped)
//   - <cli> docs search <query>  (bilingual Chinese/English weighted search)
//
// It supports --json, --agent, and --raw flags and seamlessly respects parent
// persistent --json / --agent flags when mounted on a root command.
func NewDocsCommand(appName string, store *Store, opts ...CommandOption) *cobra.Command {
	cfg := commandConfig{
		isTTY:   defaultIsTTY,
		noColor: defaultNoColor,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	cliName := strings.TrimSpace(appName)
	if cliName == "" && store != nil {
		cliName = store.CLIName()
	}
	if cliName == "" {
		cliName = defaultAppName
	}

	var asJSON bool
	var asAgent bool
	var asRaw bool

	resolveFlags := func(cmd *cobra.Command) (bool, bool) {
		j := asJSON || flagBoolTrue(cmd, "json")
		a := asAgent || flagBoolTrue(cmd, "agent")
		return j, a
	}

	docsCmd := &cobra.Command{
		Use:   "docs [topic]",
		Short: "Browse, read, and search built-in offline documentation",
		Long: fmt.Sprintf(
			"Browse, read, and search built-in offline documentation for %s.\n\n"+
				"Examples:\n"+
				"  %s docs\n"+
				"  %s docs quickstart\n"+
				"  %s docs search \"hot reload\"",
			cliName, cliName, cliName, cliName,
		),
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		ValidArgsFunction: func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if store == nil || len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			prefix := strings.ToLower(strings.TrimSpace(toComplete))
			docs := store.List()
			out := make([]string, 0, len(docs))
			for _, d := range docs {
				if prefix == "" || strings.HasPrefix(strings.ToLower(d.ID), prefix) {
					if d.Summary != "" {
						out = append(out, fmt.Sprintf("%s\t%s", d.ID, d.Summary))
					} else {
						out = append(out, d.ID)
					}
				}
			}
			return out, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			j, a := resolveFlags(cmd)
			if store == nil {
				return emitDocsError(cmd.OutOrStdout(), j, a, "docs.list", "DOCS_UNAVAILABLE", "documentation store is not initialized", "", nil)
			}
			if len(args) == 0 {
				return runDocsList(cmd.OutOrStdout(), cliName, store, j, a)
			}
			return runDocsRead(cmd.OutOrStdout(), cliName, store, args[0], j, a, asRaw, cfg)
		},
	}

	docsCmd.PersistentFlags().BoolVar(&asJSON, "json", false, "Emit machine-readable JSON envelope (spec_version=1.0)")
	docsCmd.PersistentFlags().BoolVar(&asAgent, "agent", false, "Emit compact key=value projection for agents (spec_version=1.0)")
	docsCmd.Flags().BoolVar(&asRaw, "raw", false, "Emit raw Markdown without TTY formatting")

	listCmd := &cobra.Command{
		Use:           "list",
		Short:         "List all built-in documentation topics grouped by category",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			j, a := resolveFlags(cmd)
			if store == nil {
				return emitDocsError(cmd.OutOrStdout(), j, a, "docs.list", "DOCS_UNAVAILABLE", "documentation store is not initialized", "", nil)
			}
			return runDocsList(cmd.OutOrStdout(), cliName, store, j, a)
		},
	}

	var searchLimit int
	searchCmd := &cobra.Command{
		Use:           "search <query>",
		Short:         "Search built-in documentation (supports English and Chinese)",
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			j, a := resolveFlags(cmd)
			if store == nil {
				return emitDocsError(cmd.OutOrStdout(), j, a, "docs.search", "DOCS_UNAVAILABLE", "documentation store is not initialized", "", nil)
			}
			query := strings.TrimSpace(strings.Join(args, " "))
			if query == "" {
				return emitDocsError(cmd.OutOrStdout(), j, a, "docs.search", "MISSING_QUERY", "search query is required", fmt.Sprintf("%s docs search <keyword>", cliName), nil)
			}
			return runDocsSearch(cmd.OutOrStdout(), cliName, store, query, searchLimit, j, a)
		},
	}
	searchCmd.Flags().IntVar(&searchLimit, "limit", defaultSearchLimit, "Maximum number of matching documents to return")

	docsCmd.AddCommand(listCmd, searchCmd)
	return docsCmd
}

func runDocsList(w io.Writer, cliName string, store *Store, asJSON, asAgent bool) error {
	groups := store.Categories()
	docs := store.List()

	nextCmd := fmt.Sprintf("%s docs search <keyword>", cliName)
	if len(docs) > 0 {
		nextCmd = fmt.Sprintf("%s docs %s", cliName, docs[0].ID)
	}
	actions := []cliAction{
		{Name: "read", Command: nextCmd},
		{Name: "search", Command: fmt.Sprintf("%s docs search <keyword>", cliName)},
	}

	if asJSON {
		return writeJSONEnvelope(w, cliEnvelope{
			SpecVersion: outputSpecVersion,
			Mode:        "json",
			Command:     "docs.list",
			Status:      "success",
			Summary:     fmt.Sprintf("%d built-in documentation topic(s) available for %s", len(docs), cliName),
			Facts: map[string]any{
				"app":   store.AppName(),
				"count": len(docs),
			},
			Actions: actions,
			Data: map[string]any{
				"app":        store.AppName(),
				"cli":        cliName,
				"index_uri":  fmt.Sprintf("%s://docs/index", store.AppName()),
				"count":      len(docs),
				"categories": groups,
				"docs":       docs,
			},
		})
	}

	if asAgent {
		ids := make([]string, 0, len(docs))
		for _, d := range docs {
			ids = append(ids, d.ID)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "spec_version=%s\n", outputSpecVersion)
		fmt.Fprintf(&b, "mode=agent\n")
		fmt.Fprintf(&b, "command=docs.list\n")
		fmt.Fprintf(&b, "status=success\n")
		fmt.Fprintf(&b, "fact.app=%s\n", store.AppName())
		fmt.Fprintf(&b, "fact.index_uri=%s://docs/index\n", store.AppName())
		fmt.Fprintf(&b, "fact.docs_count=%d\n", len(docs))
		fmt.Fprintf(&b, "fact.docs=%s\n", strings.Join(ids, ","))
		for i, d := range docs {
			fmt.Fprintf(&b, "fact.doc.%d.id=%s\n", i, d.ID)
			fmt.Fprintf(&b, "fact.doc.%d.category=%s\n", i, sanitizeAgentVal(d.Category))
			fmt.Fprintf(&b, "fact.doc.%d.uri=%s\n", i, d.URI)
			fmt.Fprintf(&b, "fact.doc.%d.source=%s\n", i, d.Source)
		}
		fmt.Fprintf(&b, "action.read=%q\n", nextCmd)
		fmt.Fprintf(&b, "action.search=%q\n", fmt.Sprintf("%s docs search <keyword>", cliName))
		_, err := io.WriteString(w, b.String())
		return err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s documentation (%d topics)\n\n", cliName, len(docs))
	if len(groups) == 0 {
		b.WriteString("No documentation topics are available.\n")
		_, err := io.WriteString(w, b.String())
		return err
	}

	maxIDLen := 0
	for _, d := range docs {
		if len(d.ID) > maxIDLen {
			maxIDLen = len(d.ID)
		}
	}
	if maxIDLen < 12 {
		maxIDLen = 12
	}

	for _, g := range groups {
		fmt.Fprintf(&b, "[%s]\n", g.Category)
		for _, d := range g.Docs {
			summary := d.Summary
			if summary == "" {
				summary = d.Title
			}
			overrideTag := ""
			if d.Source == SourceOverride {
				overrideTag = " [override]"
			}
			fmt.Fprintf(&b, "  %-*s  %s%s\n", maxIDLen, d.ID, summary, overrideTag)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "Next: %s | %s docs search <keyword>\n", nextCmd, cliName)
	_, err := io.WriteString(w, b.String())
	return err
}

func runDocsRead(w io.Writer, cliName string, store *Store, topic string, asJSON, asAgent, asRaw bool, cfg commandConfig) error {
	doc, ok := store.Get(topic)
	if !ok {
		docs := store.List()
		known := make([]string, 0, len(docs))
		for _, d := range docs {
			known = append(known, d.ID)
		}
		suggestion := fmt.Sprintf("%s docs search %q", cliName, topic)
		details := map[string]any{
			"topic":     topic,
			"known_ids": known,
		}
		if matches := store.SearchTop(topic, 3); len(matches) > 0 {
			details["suggestions"] = matches
			suggestion = fmt.Sprintf("%s docs %s", cliName, matches[0].Doc.ID)
		}
		return emitDocsError(w, asJSON, asAgent, "docs.read", "DOC_NOT_FOUND", fmt.Sprintf("documentation topic %q not found", topic), suggestion, details)
	}

	actions := []cliAction{
		{Name: "list", Command: fmt.Sprintf("%s docs", cliName)},
		{Name: "search", Command: fmt.Sprintf("%s docs search <keyword>", cliName)},
	}

	if asJSON {
		return writeJSONEnvelope(w, cliEnvelope{
			SpecVersion: outputSpecVersion,
			Mode:        "json",
			Command:     "docs.read",
			Status:      "success",
			Summary:     doc.Summary,
			Facts: map[string]any{
				"id":     doc.ID,
				"uri":    doc.URI,
				"source": doc.Source,
				"sha256": doc.SHA256,
			},
			Actions: actions,
			Data: map[string]any{
				"doc": doc,
			},
		})
	}

	if asAgent {
		var b strings.Builder
		fmt.Fprintf(&b, "spec_version=%s\n", outputSpecVersion)
		fmt.Fprintf(&b, "mode=agent\n")
		fmt.Fprintf(&b, "command=docs.read\n")
		fmt.Fprintf(&b, "status=success\n")
		fmt.Fprintf(&b, "fact.id=%s\n", doc.ID)
		fmt.Fprintf(&b, "fact.category=%s\n", sanitizeAgentVal(doc.Category))
		fmt.Fprintf(&b, "fact.uri=%s\n", doc.URI)
		fmt.Fprintf(&b, "fact.source=%s\n", doc.Source)
		fmt.Fprintf(&b, "fact.sha256=%s\n", doc.SHA256)
		fmt.Fprintf(&b, "fact.body_ref=%s\n", doc.URI)
		if len(doc.RelatedCommands) > 0 {
			fmt.Fprintf(&b, "fact.related_commands=%s\n", sanitizeAgentVal(strings.Join(doc.RelatedCommands, ",")))
		}
		if len(doc.ErrorCodes) > 0 {
			fmt.Fprintf(&b, "fact.error_codes=%s\n", sanitizeAgentVal(strings.Join(doc.ErrorCodes, ",")))
		}
		fmt.Fprintf(&b, "action.read_raw=%q\n", fmt.Sprintf("%s docs %s --raw", cliName, doc.ID))
		fmt.Fprintf(&b, "action.list=%q\n", fmt.Sprintf("%s docs", cliName))
		_, err := io.WriteString(w, b.String())
		return err
	}

	// Non-TTY (piped/redirected) or explicit --raw emits clean raw Markdown body.
	if asRaw || !cfg.isTTY(w) {
		out := doc.Body
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		_, err := io.WriteString(w, out)
		return err
	}

	// TTY human rendering (respecting NO_COLOR).
	rendered := renderMarkdownTTY(doc, !cfg.noColor())
	_, err := io.WriteString(w, rendered)
	return err
}

func runDocsSearch(w io.Writer, cliName string, store *Store, query string, limit int, asJSON, asAgent bool) error {
	results := store.SearchTop(query, limit)

	var actions []cliAction
	if len(results) > 0 {
		actions = append(actions, cliAction{Name: "read", Command: results[0].Doc.Command})
	}
	actions = append(actions, cliAction{Name: "list", Command: fmt.Sprintf("%s docs", cliName)})

	if asJSON {
		return writeJSONEnvelope(w, cliEnvelope{
			SpecVersion: outputSpecVersion,
			Mode:        "json",
			Command:     "docs.search",
			Status:      "success",
			Summary:     fmt.Sprintf("%d match(es) for %q", len(results), query),
			Facts: map[string]any{
				"query": query,
				"count": len(results),
			},
			Actions: actions,
			Data: map[string]any{
				"query":   query,
				"count":   len(results),
				"results": results,
			},
		})
	}

	if asAgent {
		ids := make([]string, 0, len(results))
		for _, r := range results {
			ids = append(ids, r.Doc.ID)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "spec_version=%s\n", outputSpecVersion)
		fmt.Fprintf(&b, "mode=agent\n")
		fmt.Fprintf(&b, "command=docs.search\n")
		fmt.Fprintf(&b, "status=success\n")
		fmt.Fprintf(&b, "fact.query=%q\n", sanitizeAgentVal(query))
		fmt.Fprintf(&b, "fact.results_count=%d\n", len(results))
		fmt.Fprintf(&b, "fact.results=%s\n", strings.Join(ids, ","))
		for i, r := range results {
			fmt.Fprintf(&b, "fact.result.%d.id=%s\n", i, r.Doc.ID)
			fmt.Fprintf(&b, "fact.result.%d.uri=%s\n", i, r.Doc.URI)
			fmt.Fprintf(&b, "fact.result.%d.score=%d\n", i, r.Score)
			fmt.Fprintf(&b, "fact.result.%d.command=%q\n", i, r.Doc.Command)
		}
		if len(results) > 0 {
			fmt.Fprintf(&b, "action.read=%q\n", results[0].Doc.Command)
		}
		fmt.Fprintf(&b, "action.list=%q\n", fmt.Sprintf("%s docs", cliName))
		_, err := io.WriteString(w, b.String())
		return err
	}

	var b strings.Builder
	if len(results) == 0 {
		fmt.Fprintf(&b, "No documentation matches for %q.\n", query)
		fmt.Fprintf(&b, "See: %s docs\n", cliName)
		_, err := io.WriteString(w, b.String())
		return err
	}

	fmt.Fprintf(&b, "Matches for %q (%d):\n\n", query, len(results))
	for i, r := range results {
		fmt.Fprintf(&b, "%d. %s — %s [%s]\n", i+1, r.Doc.ID, r.Doc.Title, r.Category)
		if r.Snippet != "" {
			fmt.Fprintf(&b, "   %s\n", r.Snippet)
		}
		fmt.Fprintf(&b, "   Read: %s\n", r.Doc.Command)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func emitDocsError(w io.Writer, asJSON, asAgent bool, command, code, message, suggestion string, details map[string]any) error {
	errVal := errors.New(message)
	if asJSON {
		_ = writeJSONEnvelope(w, cliEnvelope{
			SpecVersion: outputSpecVersion,
			Mode:        "json",
			Command:     command,
			Status:      "failed",
			Error: &cliError{
				Code:       code,
				Message:    message,
				Suggestion: suggestion,
				Details:    details,
			},
		})
		return errVal
	}
	if asAgent {
		var b strings.Builder
		fmt.Fprintf(&b, "spec_version=%s\n", outputSpecVersion)
		fmt.Fprintf(&b, "mode=agent\n")
		fmt.Fprintf(&b, "command=%s\n", command)
		fmt.Fprintf(&b, "status=failed\n")
		fmt.Fprintf(&b, "error.code=%s\n", code)
		fmt.Fprintf(&b, "error.message=%q\n", sanitizeAgentVal(message))
		if suggestion != "" {
			fmt.Fprintf(&b, "action.suggest=%q\n", sanitizeAgentVal(suggestion))
		}
		_, _ = io.WriteString(w, b.String())
		return errVal
	}
	fmt.Fprintf(w, "Error [%s]: %s\n", code, message)
	if suggestion != "" {
		fmt.Fprintf(w, "See: %s\n", suggestion)
	}
	return errVal
}

func writeJSONEnvelope(w io.Writer, env cliEnvelope) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(env)
}

func flagBoolTrue(cmd *cobra.Command, name string) bool {
	if cmd == nil {
		return false
	}
	if f := cmd.Flags().Lookup(name); f != nil && strings.EqualFold(f.Value.String(), "true") {
		return true
	}
	if f := cmd.InheritedFlags().Lookup(name); f != nil && strings.EqualFold(f.Value.String(), "true") {
		return true
	}
	return false
}

func sanitizeAgentVal(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func defaultIsTTY(w io.Writer) bool {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

func defaultNoColor() bool {
	_, set := os.LookupEnv("NO_COLOR")
	return set
}

// renderMarkdownTTY renders Markdown cleanly for interactive terminals.
// When useColor is false (NO_COLOR), it preserves clean structure without ANSI escape codes.
func renderMarkdownTTY(doc Doc, useColor bool) string {
	const (
		ansiReset  = "\x1b[0m"
		ansiBold   = "\x1b[1m"
		ansiDim    = "\x1b[2m"
		ansiCyan   = "\x1b[36m"
		ansiYellow = "\x1b[33m"
	)

	style := func(code, text string) string {
		if !useColor {
			return text
		}
		return code + text + ansiReset
	}

	var b strings.Builder
	lines := strings.Split(strings.ReplaceAll(doc.Body, "\r\n", "\n"), "\n")
	inCode := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			if inCode {
				lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				if lang != "" {
					b.WriteString(style(ansiDim, "  ┌─ "+lang) + "\n")
				} else {
					b.WriteString(style(ansiDim, "  ┌─") + "\n")
				}
			} else {
				b.WriteString(style(ansiDim, "  └─") + "\n")
			}
			continue
		}

		if inCode {
			b.WriteString(style(ansiDim, "  │ ") + line + "\n")
			continue
		}

		switch {
		case strings.HasPrefix(trimmed, "# "):
			heading := strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			b.WriteString(style(ansiBold+ansiCyan, heading) + "\n")
			b.WriteString(style(ansiDim, strings.Repeat("─", minInt(maxInt(len([]rune(heading)), 12), 64))) + "\n")
		case strings.HasPrefix(trimmed, "## "):
			heading := strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			b.WriteString("\n" + style(ansiBold, heading) + "\n")
		case strings.HasPrefix(trimmed, "### "):
			heading := strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
			b.WriteString(style(ansiBold, heading) + "\n")
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* "):
			item := strings.TrimSpace(trimmed[2:])
			b.WriteString("  • " + formatInlineTTY(item, useColor, ansiBold, ansiYellow, ansiReset) + "\n")
		case trimmed == "---" || trimmed == "***":
			b.WriteString(style(ansiDim, strings.Repeat("─", 48)) + "\n")
		default:
			b.WriteString(formatInlineTTY(line, useColor, ansiBold, ansiYellow, ansiReset) + "\n")
		}
	}

	b.WriteString("\n" + style(ansiDim, strings.Repeat("─", 48)) + "\n")
	fmt.Fprintf(&b, "%s\n", style(ansiDim, fmt.Sprintf("URI: %s | Source: %s", doc.URI, doc.Source)))
	if len(doc.RelatedCommands) > 0 {
		fmt.Fprintf(&b, "%s\n", style(ansiDim, "Related: "+strings.Join(doc.RelatedCommands, ", ")))
	}
	return b.String()
}

var (
	inlineCodePattern = regexp.MustCompile("`([^`]+)`")
	inlineBoldPattern = regexp.MustCompile(`\*\*([^*]+)\*\*`)
)

func formatInlineTTY(line string, useColor bool, boldCode, codeColor, reset string) string {
	if !useColor {
		s := inlineBoldPattern.ReplaceAllString(line, "$1")
		return s
	}
	s := inlineCodePattern.ReplaceAllString(line, codeColor+"$1"+reset)
	s = inlineBoldPattern.ReplaceAllString(s, boldCode+"$1"+reset)
	return s
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// --- Proactive Guidance Helpers ---

// HelpFooter returns the concise 2-line guide intended for the bottom of --help output.
func HelpFooter(cliName string) string {
	cli := strings.TrimSpace(cliName)
	if cli == "" {
		cli = defaultAppName
	}
	return fmt.Sprintf(
		"Docs: %s docs quickstart | %s docs search <keyword>\nBrowse all offline guides: %s docs",
		cli, cli, cli,
	)
}

// AttachHelpFooter appends the 2-line offline documentation guide to a Cobra command's --help output.
func AttachHelpFooter(cmd *cobra.Command, cliName string) {
	if cmd == nil {
		return
	}
	footer := HelpFooter(cliName)
	orig := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		orig(c, args)
		_, _ = fmt.Fprintf(c.OutOrStdout(), "\n%s\n", footer)
	})
}

// FirstRunGuide returns the concise 3-line guide shown when no workspace or local configuration is detected.
func FirstRunGuide(cliName string) string {
	cli := strings.TrimSpace(cliName)
	if cli == "" {
		cli = defaultAppName
	}
	return fmt.Sprintf(
		"Welcome to %s! No workspace or local configuration was detected yet.\n"+
			"Get started in 30 seconds: %s docs quickstart\n"+
			"Check setup or browse guides: %s doctor | %s docs",
		cli, cli, cli, cli,
	)
}

// ErrorRecoveryLine formats the human-readable error recovery hint ("See: <cli> docs <id>").
// Returns "" if ref has no command.
func ErrorRecoveryLine(ref DocRef) string {
	cmd := strings.TrimSpace(ref.Command)
	if cmd == "" {
		return ""
	}
	return "See: " + cmd
}

// ErrorRecoveryForCode looks up a typed error code in store and returns its DocRef and "See: ..." line.
func ErrorRecoveryForCode(store *Store, code string) (DocRef, string, bool) {
	if store == nil {
		return DocRef{}, "", false
	}
	ref, ok := store.ForError(code)
	if !ok {
		return DocRef{}, "", false
	}
	return ref, ErrorRecoveryLine(ref), true
}

// NextTopicForCommand resolves a CLI command path to a contextual Next guide DocRef and hint line.
func NextTopicForCommand(store *Store, cmdPath string) (DocRef, string, bool) {
	if store == nil {
		return DocRef{}, "", false
	}
	ref, ok := store.ForCommand(cmdPath)
	if !ok {
		return DocRef{}, "", false
	}
	return ref, "Guide: " + ref.Command, true
}

// --- MCP Resource Bridge (compatible with shared/agentkit/mcpskills) ---

// MCPResourceSpec describes a documentation MCP resource exported from Store.
type MCPResourceSpec struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MIMEType    string `json:"mime_type"`
	DocID       string `json:"doc_id,omitempty"`
}

// MCPRegisterOptions controls optional MCP tool exposure alongside documentation resources.
type MCPRegisterOptions struct {
	// RegisterTools registers read-only "<prefix>_docs_read" and "<prefix>_docs_search" tools
	// in addition to MCP Resources. Leave false for compact servers that expose docs as resources only.
	RegisterTools bool
	// ToolPrefix overrides the sanitized snake_case tool prefix (defaults to store.AppName()).
	ToolPrefix string
}

// ExportMCPResources returns deterministic MCP resource descriptors for "<app>://docs/index"
// and every "<app>://docs/<id>" document in store.
func ExportMCPResources(store *Store) []MCPResourceSpec {
	if store == nil {
		return nil
	}
	app := store.AppName()
	docs := store.List()
	out := make([]MCPResourceSpec, 0, 1+len(docs))
	out = append(out, MCPResourceSpec{
		URI:         fmt.Sprintf("%s://docs/index", app),
		Name:        "docs-index",
		Description: fmt.Sprintf("Index of all built-in %s documentation topics and URIs", app),
		MIMEType:    "text/markdown",
	})
	for _, d := range docs {
		desc := d.Summary
		if desc == "" {
			desc = d.Title
		}
		out = append(out, MCPResourceSpec{
			URI:         d.URI,
			Name:        d.ID,
			Description: desc,
			MIMEType:    "text/markdown",
			DocID:       d.ID,
		})
	}
	return out
}

// RegisterMCP exposes "<app>://docs/index" and "<app>://docs/<id>" MCP Resources (plus a dynamic
// "<app>://docs/{id}" template for hot-overridden topics) on srv, designed to coexist cleanly with
// shared/agentkit/mcpskills.Register on the same *mcp.Server.
func RegisterMCP(srv *mcp.Server, store *Store, options ...MCPRegisterOptions) ([]MCPResourceSpec, error) {
	if srv == nil {
		return nil, fmt.Errorf("embeddeddocs: mcp server is required")
	}
	if store == nil {
		return nil, fmt.Errorf("embeddeddocs: doc store is required")
	}
	if len(options) > 1 {
		return nil, fmt.Errorf("embeddeddocs: expected at most one MCPRegisterOptions")
	}

	var opt MCPRegisterOptions
	if len(options) == 1 {
		opt = options[0]
	}

	app := store.AppName()
	specs := ExportMCPResources(store)

	// 1. Register "<app>://docs/index" dynamically backed by store.
	indexURI := fmt.Sprintf("%s://docs/index", app)
	srv.AddResource(&mcp.Resource{
		URI:         indexURI,
		Name:        "docs-index",
		Description: fmt.Sprintf("Index of all built-in %s documentation topics and URIs", app),
		MIMEType:    "text/markdown",
	}, func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: indexURI, MIMEType: "text/markdown", Text: store.IndexMarkdown()},
			},
		}, nil
	})

	// 2. Register each currently known topic as an explicit resource so resources/list advertises it.
	for _, spec := range specs[1:] {
		id := spec.DocID
		uri := spec.URI
		srv.AddResource(&mcp.Resource{
			URI:         uri,
			Name:        spec.Name,
			Description: spec.Description,
			MIMEType:    spec.MIMEType,
		}, func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			doc, ok := store.Get(id)
			if !ok {
				return nil, fmt.Errorf("documentation topic %q not found", id)
			}
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{
					{URI: doc.URI, MIMEType: "text/markdown", Text: doc.Body},
				},
			}, nil
		})
	}

	// 3. Register URI template so newly hot-added override topics are readable without restart.
	uriPrefix := fmt.Sprintf("%s://docs/", app)
	srv.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: uriPrefix + "{id}",
		Name:        "docs-topic",
		Description: fmt.Sprintf("Read any %s documentation topic by id", app),
		MIMEType:    "text/markdown",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if req == nil || req.Params == nil {
			return nil, fmt.Errorf("missing resource URI")
		}
		id := strings.TrimPrefix(req.Params.URI, uriPrefix)
		if id == "index" {
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{
					{URI: indexURI, MIMEType: "text/markdown", Text: store.IndexMarkdown()},
				},
			}, nil
		}
		doc, ok := store.Get(id)
		if !ok {
			return nil, fmt.Errorf("documentation topic %q not found", id)
		}
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: doc.URI, MIMEType: "text/markdown", Text: doc.Body},
			},
		}, nil
	})

	if opt.RegisterTools {
		if err := registerMCPDocTools(srv, store, opt.ToolPrefix); err != nil {
			return nil, err
		}
	}

	return specs, nil
}

type docsReadToolInput struct {
	ID string `json:"id" jsonschema:"Documentation topic ID (e.g. quickstart, workflows, mcp-guide, troubleshooting, or index)"`
}

type docsSearchToolInput struct {
	Query string `json:"query" jsonschema:"Search query in English or Chinese"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of matches to return (1-20, default 5)"`
}

var mcpToolNameSanitizer = regexp.MustCompile(`[^a-z0-9_]+`)
var mcpValidToolName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func sanitizeToolPrefix(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = mcpToolNameSanitizer.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_")
	if s == "" || !mcpValidToolName.MatchString(s+"_docs_search") {
		return "", fmt.Errorf("embeddeddocs: invalid MCP tool prefix %q", raw)
	}
	return s, nil
}

func registerMCPDocTools(srv *mcp.Server, store *Store, prefixOverride string) error {
	rawPrefix := strings.TrimSpace(prefixOverride)
	if rawPrefix == "" {
		rawPrefix = store.AppName()
	}
	prefix, err := sanitizeToolPrefix(rawPrefix)
	if err != nil {
		return err
	}

	readSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id": map[string]any{
				"type":        "string",
				"description": "Documentation topic ID (e.g. quickstart, workflows, mcp-guide, troubleshooting, or index)",
			},
		},
		"required": []string{"id"},
	}

	mcp.AddTool(srv, &mcp.Tool{
		Name:        prefix + "_docs_read",
		Description: fmt.Sprintf("Read a built-in %s documentation topic by id (or 'index' for the full catalog).", store.AppName()),
		InputSchema: readSchema,
	}, func(_ context.Context, _ *mcp.CallToolRequest, in docsReadToolInput) (*mcp.CallToolResult, any, error) {
		id := strings.ToLower(strings.TrimSpace(in.ID))
		if id == "" || id == "index" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: store.IndexMarkdown()}},
			}, nil, nil
		}
		doc, ok := store.Get(id)
		if !ok {
			return nil, nil, fmt.Errorf("documentation topic %q not found", id)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: doc.Body}},
		}, nil, nil
	})

	searchSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Search query in English or Chinese",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of results to return (default 5)",
			},
		},
		"required": []string{"query"},
	}

	mcp.AddTool(srv, &mcp.Tool{
		Name:        prefix + "_docs_search",
		Description: fmt.Sprintf("Search built-in %s documentation in English or Chinese.", store.AppName()),
		InputSchema: searchSchema,
	}, func(_ context.Context, _ *mcp.CallToolRequest, in docsSearchToolInput) (*mcp.CallToolResult, any, error) {
		limit := in.Limit
		if limit <= 0 {
			limit = defaultSearchLimit
		}
		if limit > 20 {
			limit = 20
		}
		matches := store.SearchTop(in.Query, limit)
		payload := map[string]any{
			"query":   in.Query,
			"count":   len(matches),
			"results": matches,
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		}, nil, nil
	})

	return nil
}
