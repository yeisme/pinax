package cli

import (
	"context"
	"fmt"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/api"
	"github.com/yeisme/pinax/internal/app"
	pinaxconfig "github.com/yeisme/pinax/internal/config"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/output"
	"github.com/yeisme/pinax/internal/vaultregistry"
	"golang.org/x/term"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Deps struct {
	Service        *app.Service
	ServiceFactory func() *app.Service
	Version        string
	Commit         string
	BuiltAt        string
}

const (
	rootHelpGroupAnnotation      = "pinax.help.group"
	rootHelpVisibilityAnnotation = "pinax.help.visibility"
	rootHelpVisibilityCore       = "core"
	rootHelpVisibilityAdvanced   = "advanced"
)

type helpCommandGroup struct {
	Title    string
	Commands []*cobra.Command
}

const pinaxHelpTemplate = `{{with (or .Long .Short)}}Summary
  {{.}}

{{end}}{{if or .Runnable .HasSubCommands}}Usage
  {{.UseLine}}

{{end}}{{if .HasAvailableSubCommands}}{{if groupedCommandHelp .}}Available Commands
{{range groupedCommandHelp .}}{{.Title}}
{{range .Commands}}  {{rpad .Name $.NamePadding }} {{.Short}}
{{end}}
{{end}}{{else}}Available Commands
{{range .Commands}}{{if (or .IsAvailableCommand (eq .Name "help"))}}  {{rpad .Name .NamePadding }} {{.Short}}
{{end}}{{end}}
{{end}}{{end}}{{with helpLocalFlagUsages .}}Flags
{{. | trimTrailingWhitespaces}}

{{end}}{{with helpInheritedFlagUsages .}}Global Flags
{{. | trimTrailingWhitespaces}}

{{end}}{{if .HasExample}}Examples
{{.Example}}

{{end}}{{if .HasSubCommands}}Use "{{.CommandPath}} [command] --help" for more information about a command.
{{if eq .CommandPath "pinax"}}Run "pinax commands" to see the complete command catalog.
{{end}}{{end}}
Docs: pinax docs quickstart | pinax docs search <keyword>
`

var enableCommandSortingOnce sync.Once

type commandBuilder func(*cobra.Command, commandBuildContext)

// NewRootCommandForArgs constructs the full Pinax V5 CLI command tree.
func NewRootCommandForArgs(deps Deps, _ []string) *cobra.Command {
	return buildRootCommand(deps)
}

func newCommandBuildContext(svc *app.Service, version string) commandBuildContext {
	cfg := pinaxconfig.LoadResult{Config: pinaxconfig.DefaultConfig()}
	return commandBuildContext{
		svc: svc, version: version, configResult: &cfg, renderOptions: new(output.RenderOptions),
		jsonMode: new(bool), agentMode: new(bool), eventsMode: new(bool), explainMode: new(bool),
		vaultPath: new(string), apiURL: new(string), connectionMode: new(string), apiToken: new(string), apiTokenFile: new(string),
		colorMode: new(string), outputStyle: new(string), themeName: new(string), renderWidth: new(int), markdownStyle: new(string),
		yes: new(bool), snapshotMessage: new(string), title: new(string),
		projectName: new(string), projectDescription: new(string), projectNotesPrefix: new(string), storageRoot: new(string),
		s3Bucket: new(string), s3Region: new(string), s3Prefix: new(string), s3Endpoint: new(string), s3Profile: new(string), s3AddressingStyle: new(string),
		noteProject: new(string), noteGroup: new(string), noteFolder: new(string), noteKind: new(string), noteTags: new(string),
		noteTemplate: new(string), noteBody: new(string), noteFrom: new(string), noteDir: new(string), noteSlug: new(string), noteStatus: new(string),
		noteUseStdin: new(bool), noteDryRun: new(bool), noteOpen: new(bool), noteView: new(string), noteDisplay: new(string),
		noteRefreshRendered: new(bool), noteSnapshot: new(string), noteRuns: new(bool),
		noteListTag: new(string), noteListProject: new(string), noteListStatus: new(string), noteListSort: new(string), noteListPathPrefix: new(string),
		noteListProperties: new([]string), noteVerifyActor: new(string), noteVerifyNote: new(string),
		metadataTrustFields: new(bool), metadataTrustStaleAfter: new(string), searchTrust: new(string), searchStale: new(string), searchFacets: new(bool),
		noteStrictProperties: new(bool), noteListCreatedAfter: new(string), noteListUpdatedBefore: new(string),
		noteRecent: new(bool), noteLimit: new(int), noteEditor: new(string), noteHard: new(bool),
		journalDate: new(string), journalPrev: new(bool), journalNext: new(bool),
		templateSourcePath: new(string), templateBody: new(string), templateUseStdin: new(bool), templateOverwrite: new(bool),
		templateEngine: new(string), templateSaveRun: new(string), templateRun: new(string), templateRuns: new(bool),
		renderKeep: new(int), renderDryRun: new(bool), templateVars: new([]string),
		queryLazyIndex: new(bool), queryCursor: new(string),
		databaseViewQuery: new(string), databaseViewColumns: new([]string), databaseViewLanguage: new(string),
		databaseViewDisplay: new(string), databaseViewGroupBy: new(string), databaseViewCalendar: new(string), databaseViewBoardColumn: new(string),
		databaseSchemaType: new(string), databaseSchemaValues: new(string),
		syncTarget: new(string), syncDryRun: new(bool), syncBaseRevision: new(string), syncRemoteRevision: new(string),
		syncPreview: new(string), syncLimit: new(int), syncLimitSet: new(bool), syncContentDiff: new(bool), syncProgress: new(string),
		cloudEndpoint: new(string), cloudWorkspace: new(string), cloudDevice: new(string), cloudSecretRef: new(string), cloudEncryptionSecretRef: new(string),
		staleAfter: new(string), repairSave: new(bool), repairPlanID: new(string), organizeSave: new(bool),
		searchLinkTarget: new(string), searchHasAttachment: new(bool), searchCreatedAfter: new(string), searchUpdatedAfter: new(string),
		searchAllowStale: new(bool), searchEngine: new(string), searchLazyIndex: new(string), searchAt: new(string),
		searchChangedSince: new(string), searchRevision: new(string), searchIncludeDirty: new(bool),
		importConflict: new(string), importDryRun: new(bool),
	}
}

func buildRootCommand(deps Deps) *cobra.Command {
	enableCommandSortingOnce.Do(func() { cobra.EnableCommandSorting = false })
	svc := deps.Service
	if svc == nil {
		if deps.ServiceFactory != nil {
			svc = deps.ServiceFactory()
		} else {
			svc = app.NewService()
		}
	}
	ver, commit, builtAt := deps.Version, deps.Commit, deps.BuiltAt
	if ver == "" || ver == "dev" {
		ver = uxkit.CanonicalVersion
	}
	if commit == "" {
		commit = "unknown"
	}
	if builtAt == "" {
		builtAt = "unknown"
	}
	ctx := newCommandBuildContext(svc, ver)
	ctx.commit, ctx.builtAt = commit, builtAt

	cmd := &cobra.Command{
		Use: "pinax", Version: ver, Short: "Personal local knowledge CLI for Markdown",
		Long:          "Pinax helps one person capture, find, organize, and protect a local Markdown knowledge base. Run pinax commands when you need optional advanced integrations.",
		SilenceErrors: true, SilenceUsage: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if strings.HasPrefix(cmd.Name(), "__complete") {
				cmd.Root().SetErr(io.Discard)
				return nil
			}
			if cmd.Name() == "help" || cmd.CommandPath() == "pinax completion" {
				return nil
			}
			if err := validateOutputMode(cmd, *ctx.jsonMode, *ctx.agentMode, *ctx.eventsMode, *ctx.explainMode); err != nil {
				return err
			}
			if shouldSkipConfigLoad(cmd) {
				*ctx.renderOptions = output.RenderOptions{Style: "table", ColorMode: "auto", IsTerminal: isTerminalIO(cmd)}
				return nil
			}
			return loadCommandConfig(cmd, &ctx)
		},
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.CompletionOptions.HiddenDefaultCmd = true
	pf := cmd.PersistentFlags()
	pf.BoolVar(ctx.jsonMode, "json", false, "Emit a JSON envelope")
	pf.BoolVar(ctx.agentMode, "agent", false, "Emit agent key=value output")
	pf.BoolVar(ctx.eventsMode, "events", false, "Emit an NDJSON event stream")
	pf.BoolVar(ctx.explainMode, "explain", false, "Emit an English reviewable explanation")
	pf.StringVar(ctx.vaultPath, "vault", ".", "Pinax vault path")
	pf.StringVar(ctx.apiURL, "api-url", "", "Remote Pinax API URL; also PINAX_API_URL")
	pf.StringVar(ctx.connectionMode, "connection-mode", "", "Connection owner mode: local-vault, remote-service, or self-hosted-service")
	pf.StringVar(ctx.apiToken, "api-token", "", "Remote Pinax API bearer token; prefer PINAX_API_TOKEN or --api-token-file")
	pf.StringVar(ctx.apiTokenFile, "api-token-file", "", "Read remote Pinax API bearer token from a file")
	pf.StringVar(ctx.colorMode, "color", "", "Human output color mode: auto, always, or never")
	pf.StringVar(ctx.outputStyle, "output-style", "", "Human output layout: table or compact")
	pf.StringVar(ctx.themeName, "theme", "", "Human output theme: pinax, mono, high-contrast, or custom")
	pf.IntVar(ctx.renderWidth, "width", 0, "Human output width; 0 uses the configured default")
	pf.StringVar(ctx.markdownStyle, "markdown-style", "", "Markdown render style: auto, ascii, dark, light, or notty")
	_ = cmd.RegisterFlagCompletionFunc("vault", vaultFlagCompletion)
	for name, vals := range map[string][]string{
		"color": {"auto", "always", "never"}, "output-style": {"table", "compact"},
		"theme": {"pinax", "mono", "high-contrast", "custom"}, "markdown-style": {"auto", "ascii", "dark", "light", "notty"},
		"connection-mode": {"local-vault", "remote-service", "self-hosted-service"},
	} {
		_ = cmd.RegisterFlagCompletionFunc(name, staticCompletion(name, vals...))
	}
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		if cmd.Name() == "serve" && cmd.Parent() != nil && cmd.Parent().Name() == "api" && rawArgsEnableSupervisedSession(cmd, os.Args[1:]) {
			return sessionPreRunError(cmd, "flag_error", "The command line arguments could not be parsed", cmd.CommandPath()+" --help", err)
		}
		return renderCommandError(cmd, ctx.outputMode(), "cli.flag", "flag_error", err.Error(), cmd.CommandPath()+" --help")
	})

	for _, add := range []commandBuilder{
		addConfigCommands, addOperationCommands, addVersionCommands, addBackupCommands, addAssetCommands,
		addPromptCommands, addGraphCommands, addVaultCommands, addRecordCommands, addJournalCommands,
		addInboxCommands, addDraftCommands, addDimensionRootCommands, addViewCommands, addFolderCommands,
		addNoteCommands, addSearchCommand, addBrowseCommand, addQueryCommands, addDataviewCommands,
		addDatabaseCommands, addImportExportCommands, addProjectCommands,
		addTrashCommands, addStorageCommands, addAPICommands, addTemplateCommands,
		addIndexCommands, addCapsaCommands, addSyncCommands, addMetadataRepairOrganizeCommands,
		addBackendCommands, addMCPCommands, addCommandsCommand,
	} {
		add(cmd, ctx)
	}
	registerV5OpCLI(cmd, ctx)
	annotateRootHelpGroups(cmd)
	annotateRootHelpVisibility(cmd)
	applyHelpTemplate(cmd)
	return cmd
}

func annotateRootHelpGroups(cmd *cobra.Command) {
	groups := map[string]string{}
	for g, names := range map[string][]string{
		"Start here":                    {"init", "vault", "docs"},
		"Find and organize":             {"project", "search"},
		"Local vault":                   {"trash", "task", "record"},
		"Capture and write":             {"note", "journal", "inbox"},
		"Note workflows":                {"draft", "template", "import", "export"},
		"Organization and search":       {"memory", "brain", "agent", "continue", "review", "graph", "dataview", "proof", "view", "folder", "query", "database", "organize", "metadata", "repair", "pipeline"},
		"Automation and integrations":   {"knowledge", "plan", "prompt", "collection", "briefing", "capsa", "sync", "backend", "cloud", "publish", "share", "plugin", "api", "token", "profile", "mcp", "git"},
		"Configuration and maintenance": {"activity", "config", "connection", "monitor", "storage", "index", "asset", "version", "update", "completion"},
		"Local safety":                  {"backup"},
		"More commands":                 {"commands"},
	} {
		for _, n := range names {
			groups[n] = g
		}
	}
	for _, ch := range cmd.Commands() {
		if g, ok := groups[ch.Name()]; ok {
			if ch.Annotations == nil {
				ch.Annotations = map[string]string{}
			}
			ch.Annotations[rootHelpGroupAnnotation] = g
		}
	}
}

func shouldSkipConfigLoad(cmd *cobra.Command) bool {
	p := cmd.CommandPath()
	for _, prefix := range []string{
		"pinax version", "pinax provider", "pinax channel", "pinax model",
		"pinax doctor", "pinax completion", "pinax mcp doctor",
	} {
		if p == prefix || strings.HasPrefix(p, prefix+" ") {
			return true
		}
	}
	return false
}

func annotateRootHelpVisibility(cmd *cobra.Command) {
	core := map[string]bool{"init": true, "vault": true, "note": true, "inbox": true, "journal": true, "search": true, "project": true, "backup": true, "commands": true}
	for _, ch := range cmd.Commands() {
		if ch.Annotations == nil {
			ch.Annotations = map[string]string{}
		}
		if core[ch.Name()] {
			ch.Annotations[rootHelpVisibilityAnnotation] = rootHelpVisibilityCore
		} else {
			ch.Annotations[rootHelpVisibilityAnnotation] = rootHelpVisibilityAdvanced
		}
	}
}

func groupedCommandHelp(cmd *cobra.Command) []helpCommandGroup {
	if cmd.CommandPath() != "pinax" {
		return nil
	}
	order := []string{"Start here", "Capture and write", "Find and organize", "Local safety", "More commands", "Other"}
	groups := map[string][]*cobra.Command{}
	for _, ch := range cmd.Commands() {
		if !ch.IsAvailableCommand() || ch.Annotations[rootHelpVisibilityAnnotation] != rootHelpVisibilityCore {
			continue
		}
		g := ch.Annotations[rootHelpGroupAnnotation]
		if g == "" && ch.Name() == "completion" {
			g = "Configuration and maintenance"
		}
		if g == "" {
			g = "Other"
		}
		groups[g] = append(groups[g], ch)
	}
	var out []helpCommandGroup
	for _, t := range order {
		if len(groups[t]) > 0 {
			out = append(out, helpCommandGroup{Title: t, Commands: groups[t]})
		}
	}
	return out
}

var helpTemplateFuncsOnce sync.Once

func applyHelpTemplate(cmd *cobra.Command) {
	helpTemplateFuncsOnce.Do(func() {
		cobra.AddTemplateFunc("groupedCommandHelp", groupedCommandHelp)
		cobra.AddTemplateFunc("helpLocalFlagUsages", func(c *cobra.Command) string {
			if c.CommandPath() == "pinax" {
				return personalFlagUsages(c.LocalFlags())
			}
			return c.LocalFlags().FlagUsages()
		})
		cobra.AddTemplateFunc("helpInheritedFlagUsages", func(c *cobra.Command) string {
			if isPersonalHelpCommand(c) {
				return personalFlagUsages(c.InheritedFlags())
			}
			return c.InheritedFlags().FlagUsages()
		})
	})
	var set func(*cobra.Command)
	set = func(c *cobra.Command) {
		c.SetHelpTemplate(pinaxHelpTemplate)
		for _, ch := range c.Commands() {
			set(ch)
		}
	}
	set(cmd)
}

func isPersonalHelpCommand(cmd *cobra.Command) bool {
	if cmd == nil || cmd.CommandPath() == "pinax" {
		return true
	}
	top := cmd
	for top.Parent() != nil && top.Parent() != cmd.Root() {
		top = top.Parent()
	}
	return top.Annotations[rootHelpVisibilityAnnotation] == rootHelpVisibilityCore
}

func personalFlagUsages(flags *pflag.FlagSet) string {
	allowed := map[string]bool{"agent": true, "events": true, "explain": true, "help": true, "json": true, "output-style": true, "vault": true}
	filtered := pflag.NewFlagSet("personal-help", pflag.ContinueOnError)
	flags.VisitAll(func(f *pflag.Flag) {
		if allowed[f.Name] {
			filtered.AddFlag(f)
		}
	})
	return filtered.FlagUsages()
}

func loadCommandConfig(cmd *cobra.Command, ctx *commandBuildContext) error {
	regPaths := vaultregistry.DefaultPaths()
	flags := explicitConfigFlags(cmd)
	initUsesCurrent := cmd.CommandPath() == "pinax init" && flags["vault"] == ""
	if _, explicit := flags["vault"]; !initUsesCurrent && !explicit && strings.TrimSpace(os.Getenv("PINAX_VAULT")) == "" && strings.TrimSpace(*ctx.vaultPath) == "." {
		userPaths := pinaxconfig.ResolvePaths(pinaxconfig.PathOptions{XDGConfigHome: os.Getenv("XDG_CONFIG_HOME")})
		if u, err := pinaxconfig.Load(pinaxconfig.LoadOptions{UserConfigPath: userPaths.User}); err == nil && strings.TrimSpace(u.Config.Vault) != "" {
			*ctx.vaultPath = u.Config.Vault
		} else if alias := vaultregistry.DefaultAlias(regPaths); alias != "" {
			*ctx.vaultPath = alias
		}
	}
	if resolved, _, err := vaultregistry.ResolveSelector(regPaths, *ctx.vaultPath); err == nil {
		*ctx.vaultPath = resolved
	}
	paths := pinaxconfig.ResolvePaths(pinaxconfig.PathOptions{VaultPath: *ctx.vaultPath, XDGConfigHome: os.Getenv("XDG_CONFIG_HOME")})
	result, err := pinaxconfig.Load(pinaxconfig.LoadOptions{VaultPath: *ctx.vaultPath, UserConfigPath: paths.User, ProjectConfigPath: paths.Project, ExplicitFlags: flags})
	if err != nil {
		if isSupervisedSessionCmd(cmd) {
			code := pinaxconfig.ErrorCode(err)
			if code == "" {
				code = "config_error"
			}
			return sessionPreRunError(cmd, code, "The command configuration could not be loaded", "Fix the reported configuration field and retry", err)
		}
		return renderConfigError(cmd, ctx.outputMode(), err)
	}
	if initUsesCurrent {
		result.Config.Vault = *ctx.vaultPath
	}
	if resolved, _, err := vaultregistry.ResolveSelector(regPaths, result.Config.Vault); err == nil {
		result.Config.Vault = resolved
	}
	*ctx.configResult = result
	if result.Config.Vault != "" {
		*ctx.vaultPath = result.Config.Vault
	}
	syncPreview := strings.TrimSpace(*ctx.syncPreview)
	if syncPreview == "" {
		syncPreview = "status"
	}
	*ctx.renderOptions = output.RenderOptions{Style: result.Config.Output.Style, ColorMode: result.Config.Output.Color, ThemeName: result.Config.Output.Theme, ThemeRoles: result.Config.Themes.Custom, Width: result.Config.Output.Width, Markdown: output.MarkdownOptions{Enabled: result.Config.Output.Markdown.Enabled, Style: result.Config.Output.Markdown.Style, Pager: result.Config.Output.Markdown.Pager}, IsTerminal: isTerminalIO(cmd), SyncPreview: syncPreview, SyncLimit: *ctx.syncLimit, SyncLimitSet: *ctx.syncLimitSet, ContentDiff: *ctx.syncContentDiff}
	return nil
}

func explicitConfigFlags(cmd *cobra.Command) map[string]string {
	flags := map[string]string{}
	for _, pair := range [][2]string{
		{"vault", "vault"}, {"api-url", "remote.api_url"}, {"connection-mode", "remote.mode"},
		{"color", "output.color"}, {"output-style", "output.style"}, {"theme", "output.theme"},
		{"width", "output.width"}, {"markdown-style", "output.markdown.style"},
	} {
		if pair[0] == "theme" && cmd.CommandPath() == "pinax publish profile init" {
			continue
		}
		f := cmd.Flags().Lookup(pair[0])
		if f == nil {
			f = cmd.InheritedFlags().Lookup(pair[0])
		}
		if f != nil && f.Changed {
			flags[pair[1]] = f.Value.String()
		}
	}
	return flags
}

func renderConfigError(cmd *cobra.Command, mode output.Mode, err error) error {
	code := pinaxconfig.ErrorCode(err)
	if code == "" {
		code = "config_error"
	}
	return renderCommandError(cmd, mode, "config.load", code, err.Error(), "Run pinax config doctor --vault <vault> to inspect config sources")
}

func parseDurationDays(value string) (time.Duration, error) {
	if value = strings.TrimSpace(value); value == "" {
		return 90 * 24 * time.Hour, nil
	}
	if days, ok := strings.CutSuffix(value, "d"); ok {
		d, err := time.ParseDuration(days + "h")
		return d * 24, err
	}
	return time.ParseDuration(value)
}

func selectedMode(jsonMode, agentMode, eventsMode, explainMode bool) output.Mode {
	switch {
	case jsonMode:
		return output.ModeJSON
	case agentMode:
		return output.ModeAgent
	case eventsMode:
		return output.ModeEvents
	case explainMode:
		return output.ModeExplain
	default:
		return output.ModeSummary
	}
}

func isSupervisedSessionCmd(cmd *cobra.Command) bool {
	if cmd.Name() != "serve" || cmd.Parent() == nil || cmd.Parent().Name() != "api" {
		return false
	}
	if enabled, err := cmd.Flags().GetBool("session-stdin"); err == nil && cmd.Flags().Changed("session-stdin") {
		return enabled
	}
	return rawArgsEnableSupervisedSession(cmd, os.Args[1:])
}

func rawArgsEnableSupervisedSession(cmd *cobra.Command, args []string) bool {
	consumesValue := map[string]bool{}
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Value.Type() != "bool" {
			consumesValue["--"+f.Name] = true
		}
	})
	enabled := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "--") {
			continue
		}
		name, inline, hasInline := strings.Cut(arg, "=")
		if name == "--session-stdin" {
			if hasInline {
				if v, err := strconv.ParseBool(inline); err == nil {
					enabled = v
				}
			} else {
				enabled = true
			}
			continue
		}
		if consumesValue[name] && !hasInline {
			i++
		}
	}
	return enabled
}

func sessionPreRunError(cmd *cobra.Command, code, message, hint string, detail error) error {
	_ = api.WriteSessionError(cmd.OutOrStdout(), code, message)
	if detail != nil {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s (%v); %s\n", code, message, detail, hint)
	} else {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s; %s\n", code, message, hint)
	}
	return &domain.CommandError{Code: code, Message: message, Hint: hint}
}

func validateOutputMode(cmd *cobra.Command, jsonMode, agentMode, eventsMode, explainMode bool) error {
	selected := 0
	for _, on := range []bool{jsonMode, agentMode, eventsMode, explainMode} {
		if on {
			selected++
		}
	}
	if selected <= 1 {
		return nil
	}
	const msg, hint = "Choose only one output mode", "Keep only one output mode: --json, --agent, --events, or --explain"
	if isSupervisedSessionCmd(cmd) {
		return sessionPreRunError(cmd, "output_mode_conflict", msg, hint, nil)
	}
	return renderCommandError(cmd, selectedMode(jsonMode, agentMode, eventsMode, explainMode), "cli.output_mode", "output_mode_conflict", msg, hint)
}

func renderCommandError(cmd *cobra.Command, mode output.Mode, command, code, message, hint string) error {
	err := &domain.CommandError{Code: code, Message: message, Hint: hint}
	p := domain.NewErrorProjection(command, err)
	p.Actions = []domain.Action{{Name: "help", Command: hint}}
	return renderProjection(cmd.OutOrStdout(), mode, p, err)
}

func splitKeyValueVars(values []string) (map[string]string, *domain.CommandError) {
	vars := map[string]string{}
	for _, v := range values {
		k, val, ok := strings.Cut(v, "=")
		if k = strings.TrimSpace(k); !ok || k == "" {
			return nil, &domain.CommandError{Code: "template_variable_invalid", Message: "Template variables must use key=value", Hint: "Use --var client=Acme"}
		}
		vars[k] = val
	}
	return vars, nil
}

func splitCSV(value string) []string {
	var out []string
	for _, p := range strings.Split(value, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (ctx commandBuildContext) renderProjection(cmd *cobra.Command, p domain.Projection, err error) error {
	return renderProjectionWithOptions(cmd.OutOrStdout(), ctx.outputMode(), *ctx.renderOptions, p, err)
}

func renderProjection(w io.Writer, mode output.Mode, p domain.Projection, err error) error {
	return renderProjectionWithOptions(w, mode, output.RenderOptions{}, p, err)
}

func stringFlag(cmd *cobra.Command, name string) string {
	if f := cmd.Flags().Lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
}
func boolFlag(cmd *cobra.Command, name string) bool { return stringFlag(cmd, name) == "true" }

func renderProjectionWithOptions(w io.Writer, mode output.Mode, opts output.RenderOptions, p domain.Projection, err error) error {
	if rErr := output.RenderWithOptions(w, mode, p, opts); rErr != nil {
		return rErr
	}
	return err
}

func isTerminalIO(cmd *cobra.Command) bool {
	in, inOK := cmd.InOrStdin().(*os.File)
	out, outOK := cmd.OutOrStdout().(*os.File)
	return inOK && outOK && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd()))
}

type commandBuildContext struct {
	svc                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                *app.Service
	version, commit, builtAt                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           string
	configResult                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       *pinaxconfig.LoadResult
	renderOptions                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      *output.RenderOptions
	jsonMode, agentMode, eventsMode, explainMode, yes, noteUseStdin, noteDryRun, noteOpen, noteRefreshRendered, noteRuns, metadataTrustFields, searchFacets, noteStrictProperties, noteRecent, noteHard, journalPrev, journalNext, templateUseStdin, templateOverwrite, templateRuns, renderDryRun, queryLazyIndex, syncDryRun, syncLimitSet, syncContentDiff, repairSave, organizeSave, searchHasAttachment, searchAllowStale, searchIncludeDirty, importDryRun                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       *bool
	vaultPath, apiURL, connectionMode, apiToken, apiTokenFile, colorMode, outputStyle, themeName, markdownStyle, snapshotMessage, title, projectName, projectDescription, projectNotesPrefix, storageRoot, s3Bucket, s3Region, s3Prefix, s3Endpoint, s3Profile, s3AddressingStyle, noteProject, noteGroup, noteFolder, noteKind, noteTags, noteTemplate, noteBody, noteFrom, noteDir, noteSlug, noteStatus, noteView, noteDisplay, noteSnapshot, noteListTag, noteListProject, noteListStatus, noteListSort, noteListPathPrefix, noteVerifyActor, noteVerifyNote, metadataTrustStaleAfter, searchTrust, searchStale, noteListCreatedAfter, noteListUpdatedBefore, noteEditor, journalDate, templateSourcePath, templateBody, templateEngine, templateSaveRun, templateRun, queryCursor, databaseViewQuery, databaseViewLanguage, databaseViewDisplay, databaseViewGroupBy, databaseViewCalendar, databaseViewBoardColumn, databaseSchemaType, databaseSchemaValues, syncTarget, syncBaseRevision, syncRemoteRevision, syncPreview, syncProgress, cloudEndpoint, cloudWorkspace, cloudDevice, cloudSecretRef, cloudEncryptionSecretRef, staleAfter, repairPlanID, searchLinkTarget, searchCreatedAfter, searchUpdatedAfter, searchEngine, searchLazyIndex, searchAt, searchChangedSince, searchRevision, importConflict *string
	renderWidth, noteLimit, renderKeep, syncLimit                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      *int
	noteListProperties, templateVars, databaseViewColumns                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              *[]string
}

type cmdOpt func(*cobra.Command)
type sf struct {
	p       *string
	n, d, u string
}
type bf struct {
	p *bool
	n string
	d bool
	u string
}

func (ctx commandBuildContext) outputMode() output.Mode {
	return selectedMode(*ctx.jsonMode, *ctx.agentMode, *ctx.eventsMode, *ctx.explainMode)
}
func (ctx commandBuildContext) vault() string          { return *ctx.vaultPath }
func (ctx commandBuildContext) vaultFn() func() string { return ctx.vault }

func withArgs(a cobra.PositionalArgs) cmdOpt { return func(c *cobra.Command) { c.Args = a } }
func withLong(s string) cmdOpt               { return func(c *cobra.Command) { c.Long = s } }
func withExample(s string) cmdOpt            { return func(c *cobra.Command) { c.Example = s } }
func withHidden() cmdOpt                     { return func(c *cobra.Command) { c.Hidden = true } }
func withValidArgs(fn cobra.CompletionFunc) cmdOpt {
	return func(c *cobra.Command) { c.ValidArgsFunction = fn }
}
func withFlagComp(name string, fn cobra.CompletionFunc) cmdOpt {
	return func(c *cobra.Command) { _ = c.RegisterFlagCompletionFunc(name, fn) }
}
func withStaticFlagComp(name, desc string, vals ...string) cmdOpt {
	return withFlagComp(name, staticCompletion(desc, vals...))
}
func strFlag(dst *string, name, def, usage string) cmdOpt {
	return func(c *cobra.Command) { c.Flags().StringVar(dst, name, def, usage) }
}
func boolFlagOpt(dst *bool, name string, def bool, usage string) cmdOpt {
	return func(c *cobra.Command) { c.Flags().BoolVar(dst, name, def, usage) }
}
func intFlagOpt(dst *int, name string, def int, usage string) cmdOpt {
	return func(c *cobra.Command) { c.Flags().IntVar(dst, name, def, usage) }
}
func strArrFlag(dst *[]string, name, usage string) cmdOpt {
	return func(c *cobra.Command) { c.Flags().StringArrayVar(dst, name, nil, usage) }
}
func sFlags(fs ...sf) cmdOpt {
	return func(c *cobra.Command) {
		for _, f := range fs {
			c.Flags().StringVar(f.p, f.n, f.d, f.u)
		}
	}
}
func bFlags(fs ...bf) cmdOpt {
	return func(c *cobra.Command) {
		for _, f := range fs {
			c.Flags().BoolVar(f.p, f.n, f.d, f.u)
		}
	}
}

func (ctx commandBuildContext) run(fn func(*cobra.Command, []string) (domain.Projection, error)) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		p, err := fn(cmd, args)
		return ctx.renderProjection(cmd, p, err)
	}
}

func (ctx commandBuildContext) cmd(use, short string, fn func(*cobra.Command, []string) (domain.Projection, error), opts ...cmdOpt) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short}
	if fn != nil {
		c.RunE = ctx.run(fn)
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func (ctx commandBuildContext) vaultCmd(use, short string, fn func(context.Context, string) (domain.Projection, error), opts ...cmdOpt) *cobra.Command {
	return ctx.cmd(use, short, func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return fn(cmd.Context(), *ctx.vaultPath)
	}, opts...)
}

func (ctx commandBuildContext) vReq(use, short string, fn func(context.Context, app.VaultRequest) (domain.Projection, error), opts ...cmdOpt) *cobra.Command {
	return ctx.cmd(use, short, func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return fn(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
	}, opts...)
}

func groupCmd(use, short string, children ...*cobra.Command) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short}
	c.AddCommand(children...)
	return c
}

func optArg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

func setNonEmptyFacts(dst map[string]string, kv ...string) {
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			dst[kv[i]] = kv[i+1]
		}
	}
}

func (ctx commandBuildContext) cmdN(use, short string, n int, command, msg, hint string, fn func(*cobra.Command, []string) (domain.Projection, error), opts ...cmdOpt) *cobra.Command {
	return ctx.cmd(use, short, nil, append(opts, func(c *cobra.Command) {
		c.RunE = func(cmd *cobra.Command, args []string) error {
			if len(args) != n {
				return renderCommandError(cmd, ctx.outputMode(), command, "argument_required", msg, hint)
			}
			p, err := fn(cmd, args)
			return ctx.renderProjection(cmd, p, err)
		}
	})...)
}
