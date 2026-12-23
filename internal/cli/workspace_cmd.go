package cli

import (
	"context"
	"github.com/spf13/cobra"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"strings"
)

func addProjectCommands(root *cobra.Command, ctx commandBuildContext) {
	vfn := ctx.vaultFn()
	projComp, projSubComp := projectSlugCompletion(vfn), projectThenSubprojectCompletion(vfn)
	var subTitle, subTemplate string

	root.AddCommand(groupCmd("project", "Manage projects in the vault",
		ctx.cmdN("create <slug>", "Create a vault project", 1, "project.create", "project create requires a slug", "pinax project create <slug> --name <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.CreateProject(cmd.Context(), app.ProjectRequest{VaultPath: *ctx.vaultPath, Slug: args[0], Name: *ctx.projectName, Description: *ctx.projectDescription, NotesPrefix: *ctx.projectNotesPrefix})
		}, strFlag(ctx.projectName, "name", "", "Project name"), strFlag(ctx.projectDescription, "description", "", "Project description"), strFlag(ctx.projectNotesPrefix, "notes-prefix", "", "Project note path prefix")),
		ctx.cmdN("delete <slug>", "Move a project to trash", 1, "project.delete", "project delete requires a slug", "pinax project delete <slug> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.ProjectDelete(cmd.Context(), app.ProjectDeleteRequest{VaultPath: *ctx.vaultPath, Project: args[0], Yes: *ctx.yes})
		}, withValidArgs(projComp), boolFlagOpt(ctx.yes, "yes", false, "Confirm moving the project to trash")),
		ctx.vReq("list", "List vault projects", ctx.svc.ListProjects),
		ctx.cmdN("show <slug>", "Show a vault project", 1, "project.show", "project show requires a slug", "pinax project show <slug> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.ProjectShow(cmd.Context(), app.ProjectRequest{VaultPath: *ctx.vaultPath, Slug: args[0]})
		}, withValidArgs(projComp)),
		groupCmd("subproject", "Manage project subproject workspaces",
			ctx.cmdN("create <project> <slug>", "Create a project subproject workspace", 2, "project.subproject.create", "project subproject create requires project and slug", "pinax project subproject create <project> <slug> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.ProjectSubprojectCreate(cmd.Context(), app.ProjectWorkspaceRequest{VaultPath: *ctx.vaultPath, Project: args[0], Subproject: args[1], Title: subTitle, Template: subTemplate})
			}, withValidArgs(projComp), strFlag(&subTitle, "title", "", "Subproject title"), strFlag(&subTemplate, "template", "scenario", "Workspace template: scenario")),
			ctx.cmd("list [project]", "List project subproject workspaces", nil, func(c *cobra.Command) {
				c.RunE = func(cmd *cobra.Command, args []string) error {
					if len(args) > 1 {
						return renderCommandError(cmd, ctx.outputMode(), "project.subproject.list", "argument_required", "project subproject list accepts at most one project", "pinax project subproject list [project] --vault <vault>")
					}
					p, err := ctx.svc.ProjectSubprojectList(cmd.Context(), app.ProjectWorkspaceRequest{VaultPath: *ctx.vaultPath, Project: optArg(args, 0)})
					return ctx.renderProjection(cmd, p, err)
				}
			}, withValidArgs(projComp)),
			ctx.cmdN("show <project> <slug>", "Show a project subproject workspace", 2, "project.subproject.show", "project subproject show requires project and slug", "pinax project subproject show <project> <slug> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.ProjectSubprojectShow(cmd.Context(), app.ProjectWorkspaceRequest{VaultPath: *ctx.vaultPath, Project: args[0], Subproject: args[1]})
			}, withValidArgs(projSubComp)),
			ctx.cmdN("delete <project> <slug>", "Move a project subproject workspace to trash", 2, "project.subproject.delete", "project subproject delete requires project and slug", "pinax project subproject delete <project> <slug> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.ProjectSubprojectDelete(cmd.Context(), app.ProjectSubprojectDeleteRequest{VaultPath: *ctx.vaultPath, Project: args[0], Subproject: args[1], Yes: *ctx.yes})
			}, withValidArgs(projSubComp), boolFlagOpt(ctx.yes, "yes", false, "Confirm moving the subproject workspace to trash")),
		),
		ctx.cmdN("switch <slug>", "Switch the current vault project", 1, "project.switch", "project switch requires a slug", "pinax project switch <slug> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.SwitchProject(cmd.Context(), app.ProjectRequest{VaultPath: *ctx.vaultPath, Slug: args[0]})
		}, withValidArgs(projComp)),
	))
}

func addPromptCommands(root *cobra.Command, ctx commandBuildContext) {
	promptComp := promptAssetCompletion(ctx.vaultFn())
	var fromPath, dom, tag, lifecycle, lifecycleTo, lifecycleReason string
	var limit int

	promptCmd := groupCmd("prompt", "Manage reusable prompt assets",
		ctx.cmd("create --from <file>", "Create a prompt asset from a schema file", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.PromptCreate(cmd.Context(), app.PromptAssetRequest{VaultPath: *ctx.vaultPath, From: fromPath})
		}, strFlag(&fromPath, "from", "", "Prompt asset YAML file to create from")),
		ctx.cmd("import --from <file>", "Import a prompt asset schema file", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.PromptImport(cmd.Context(), app.PromptAssetRequest{VaultPath: *ctx.vaultPath, From: fromPath})
		}, strFlag(&fromPath, "from", "", "Prompt asset YAML file to import")),
		ctx.cmd("search [query]", "Search prompt assets", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.PromptSearch(cmd.Context(), app.PromptAssetRequest{VaultPath: *ctx.vaultPath, Query: optArg(args, 0), Domain: dom, Tag: tag, Lifecycle: lifecycle, Limit: limit})
		}, withArgs(cobra.MaximumNArgs(1)), strFlag(&dom, "domain", "", "Filter prompt assets by domain"), strFlag(&tag, "tag", "", "Filter prompt assets by tag"),
			strFlag(&lifecycle, "lifecycle", "", "Filter prompt assets by lifecycle"), intFlagOpt(&limit, "limit", 20, "Maximum prompt assets to return; 0 returns all"),
			withStaticFlagComp("lifecycle", "lifecycle", "draft", "tested", "accepted", "promoted", "retired")),
		ctx.cmd("show <id>", "Show prompt asset details", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.PromptShow(cmd.Context(), app.PromptAssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0]})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(promptComp)),
		ctx.cmd("resolve <uri-or-id>", "Resolve a prompt asset URI for agent use", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.PromptResolve(cmd.Context(), app.PromptAssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0]})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(promptComp)),
		ctx.cmd("lifecycle <id>", "Update a prompt asset lifecycle with an explicit reason", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.PromptLifecycle(cmd.Context(), app.PromptAssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0], To: lifecycleTo, Reason: lifecycleReason})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(promptComp), strFlag(&lifecycleTo, "to", "", "Target lifecycle: draft, tested, accepted, promoted, or retired"), strFlag(&lifecycleReason, "reason", "", "Reason for the lifecycle update"), withStaticFlagComp("to", "lifecycle", "draft", "tested", "accepted", "promoted", "retired")),
		groupCmd("feedback", "Import prompt usage feedback",
			ctx.cmd("import --from <file>", "Import Eikona-style prompt usage feedback", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.PromptFeedbackImport(cmd.Context(), app.PromptAssetRequest{VaultPath: *ctx.vaultPath, From: fromPath})
			}, strFlag(&fromPath, "from", "", "Prompt usage feedback JSON file to import"))),
	)
	promptCmd.Long = "Manage reusable yeisme.prompt_asset.v1 records in the local Pinax vault. Prompt asset metadata is written by Pinax commands and resolved through CLI contracts."
	promptCmd.Example = "pinax prompt import --from ./prompt.yaml --vault ./my-notes --json\npinax prompt search portrait --domain visual_generation --vault ./my-notes --json\npinax prompt resolve pinax://prompt/novel_character_portrait_v1 --vault ./my-notes --agent"
	root.AddCommand(promptCmd)
}

func addSearchCommand(root *cobra.Command, ctx commandBuildContext) {
	searchCmd := ctx.cmdN("search <query>", "Search local notes", 1, "note.search", "search requires a query", "pinax search <query> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
		trustAware := cmd.Flags().Changed("trust") || cmd.Flags().Changed("stale") || cmd.Flags().Changed("facets")
		return ctx.svc.SearchProjection(cmd.Context(), app.SearchRequest{VaultPath: *ctx.vaultPath, Query: args[0], Tags: splitCSV(*ctx.noteTags), Group: *ctx.noteGroup, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Status: *ctx.noteStatus, CreatedAfter: *ctx.searchCreatedAfter, UpdatedAfter: *ctx.searchUpdatedAfter, LinkTarget: *ctx.searchLinkTarget, HasAttachment: *ctx.searchHasAttachment, Limit: *ctx.noteLimit, Sort: *ctx.noteListSort, AllowStale: *ctx.searchAllowStale, Engine: *ctx.searchEngine, LazyIndex: *ctx.searchLazyIndex, At: *ctx.searchAt, IncludeDirty: *ctx.searchIncludeDirty, ChangedSince: *ctx.searchChangedSince, Revision: *ctx.searchRevision, Trust: *ctx.searchTrust, Stale: *ctx.searchStale, Facets: *ctx.searchFacets, TrustAware: trustAware})
	}, withExample(`pinax search "project retrospective" --vault ./my-notes`),
		sFlags(sf{ctx.searchEngine, "engine", "auto", "Search engine: auto, index, or native"}, sf{ctx.searchLazyIndex, "lazy-index", "auto", "Search-time index loading: auto, off, or sync"}, sf{ctx.noteTags, "tag", "", "Filter by tag"}, sf{ctx.noteGroup, "group", "", "Filter by group"}, sf{ctx.noteFolder, "folder", "", "Filter by folder"}, sf{ctx.noteKind, "kind", "", "Filter by kind"}, sf{ctx.noteStatus, "status", "", "Filter by status"}, sf{ctx.searchCreatedAfter, "created-after", "", "Filter by minimum creation date; format YYYY-MM-DD or RFC3339"}, sf{ctx.searchUpdatedAfter, "updated-after", "", "Filter by minimum update date; format YYYY-MM-DD or RFC3339"}, sf{ctx.searchLinkTarget, "link-target", "", "Filter by link target"}, sf{ctx.searchAt, "at", "", "Read the specified projection through the version backend; currently supports HEAD"}, sf{ctx.searchChangedSince, "changed-since", "", "Filter to notes changed after the revision"}, sf{ctx.searchRevision, "revision", "", "Read the historical projection for the specified revision"}, sf{ctx.noteListSort, "sort", "", "Sort: relevance, updated, created, title, or path"}, sf{ctx.searchTrust, "trust", "", "Filter by derived trust tier: unverified, machine, or human"}, sf{ctx.searchStale, "stale", "include", "Freshness filter: include, only, or exclude stale notes"}),
		bFlags(bf{ctx.searchHasAttachment, "has-attachment", false, "Return only notes with attachment references"}, bf{ctx.searchAllowStale, "allow-stale", false, "Allow stale index partial results"}, bf{ctx.searchIncludeDirty, "include-dirty", false, "Include dirty worktree content in version-aware search"}, bf{ctx.searchFacets, "facets", false, "Synthesize facet counts (tag, kind, status, folder, trust, fresh) from the full match set"}),
		intFlagOpt(ctx.noteLimit, "limit", 0, "Limit the number of results"),
		withStaticFlagComp("engine", "engine", "auto", "index", "native"), withStaticFlagComp("lazy-index", "lazy-index", "auto", "off", "sync"), withStaticFlagComp("sort", "sort", "relevance", "updated", "created", "title", "path"), withStaticFlagComp("trust", "trust", "unverified", "machine", "human"), withStaticFlagComp("stale", "stale", "include", "only", "exclude"))
	searchCmd.AddCommand(ctx.cmdN("show <ref>", "Show a one-stop bounded result detail card", 1, "search.show", "search show requires a note reference", "pinax search show <ref> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
		return ctx.svc.SearchShow(cmd.Context(), app.SearchShowRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0]})
	}, withExample("pinax search show auth-design --vault ./my-notes"), withValidArgs(noteRefCompletion(ctx.vaultFn()))))
	root.AddCommand(searchCmd)
}

func addQueryCommands(root *cobra.Command, ctx commandBuildContext) {
	c := groupCmd("query", "Query the local notes database",
		ctx.cmdN("run <sql>", "Run a Pinax SQL query", 1, "query.run", "query run requires SQL", "pinax query run 'SELECT title FROM notes LIMIT 20' --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.QueryRun(cmd.Context(), app.QueryRequest{VaultPath: *ctx.vaultPath, SQL: args[0], LazyIndex: *ctx.queryLazyIndex, Limit: *ctx.noteLimit, Sort: *ctx.noteListSort, Cursor: *ctx.queryCursor})
		}, strFlag(ctx.noteListSort, "sort", "", "Sort by property"), intFlagOpt(ctx.noteLimit, "limit", 0, "Limit the number of results"), strFlag(ctx.queryCursor, "cursor", "", "Pagination cursor"), boolFlagOpt(ctx.queryLazyIndex, "lazy-index", false, "Allow explicit lazy index loading"), withStaticFlagComp("sort", "property", "title", "updated_at", "created_at", "status", "path")),
		ctx.cmdN("explain <sql>", "Explain the Pinax SQL query plan", 1, "query.explain", "query explain requires SQL", "pinax query explain 'SELECT title FROM notes LIMIT 20' --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.QueryExplain(cmd.Context(), app.QueryRequest{VaultPath: *ctx.vaultPath, SQL: args[0]})
		}),
	)
	c.Long = "Query the local notes database. Common workflow: pinax index status --vault ./my-notes, pinax query explain 'SELECT title FROM notes LIMIT 20' --vault ./my-notes, pinax query run 'SELECT title FROM notes LIMIT 20' --vault ./my-notes, pinax database view save active --query 'SELECT title FROM notes' --vault ./my-notes."
	root.AddCommand(c)
}

func addDataviewCommands(root *cobra.Command, ctx commandBuildContext) {
	c := groupCmd("dataview", "Run safe Dataview-compatible queries",
		ctx.cmdN("run <query>", "Run a Dataview-compatible query", 1, "dataview.run", "dataview run requires a query", "pinax dataview run 'TABLE title FROM #pinax LIMIT 5' --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DataviewRun(cmd.Context(), app.DataviewRequest{VaultPath: *ctx.vaultPath, Query: args[0], LazyIndex: *ctx.queryLazyIndex, Limit: *ctx.noteLimit, Sort: *ctx.noteListSort, Cursor: *ctx.queryCursor})
		}, strFlag(ctx.noteListSort, "sort", "", "Sort by property"), intFlagOpt(ctx.noteLimit, "limit", 0, "Limit the number of results"), strFlag(ctx.queryCursor, "cursor", "", "Pagination cursor"), boolFlagOpt(ctx.queryLazyIndex, "lazy-index", false, "Allow explicit lazy index loading")),
		ctx.cmdN("explain <query>", "Explain a Dataview-compatible query plan", 1, "dataview.explain", "dataview explain requires a query", "pinax dataview explain 'LIST FROM #pinax LIMIT 5' --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DataviewExplain(cmd.Context(), app.DataviewRequest{VaultPath: *ctx.vaultPath, Query: args[0]})
		}),
	)
	c.Long = "Run safe Dataview-compatible queries. Supported forms: TABLE, LIST, and TASK with FROM, WHERE, SORT, GROUP BY, and LIMIT."
	root.AddCommand(c)
}

func addDatabaseCommands(root *cobra.Command, ctx commandBuildContext) {
	viewComp := savedViewCompletion(ctx.vaultFn())
	c := groupCmd("database", "Manage local notes database views",
		groupCmd("view", "Manage database views",
			ctx.cmdN("save <name>", "Save a database view", 1, "database.view.save", "database view save requires a name", "pinax database view save <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				if strings.TrimSpace(*ctx.databaseViewQuery) != "" {
					return ctx.svc.SaveDatabaseView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0], Kind: *ctx.noteKind, Display: *ctx.databaseViewDisplay, Language: *ctx.databaseViewLanguage, Query: *ctx.databaseViewQuery, Columns: *ctx.databaseViewColumns, GroupBy: *ctx.databaseViewGroupBy, CalendarField: *ctx.databaseViewCalendar, BoardColumn: *ctx.databaseViewBoardColumn, Limit: *ctx.noteLimit})
				}
				p, err := ctx.svc.SaveView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0], Tags: splitCSV(*ctx.noteListTag), Group: *ctx.noteGroup, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Status: *ctx.noteListStatus, Sort: *ctx.noteListSort, Limit: *ctx.noteLimit, CreatedAfter: *ctx.noteListCreatedAfter, UpdatedBefore: *ctx.noteListUpdatedBefore})
				p.Command = "database.view.save"
				return p, err
			}, sFlags(sf{ctx.noteListTag, "tag", "", "Filter by tags; comma-separated values are allowed"}, sf{ctx.noteGroup, "group", "", "Filter by group"}, sf{ctx.noteFolder, "folder", "", "Filter by folder"}, sf{ctx.noteKind, "kind", "", "Filter by kind"}, sf{ctx.noteListStatus, "status", "", "Filter by status"}, sf{ctx.noteListCreatedAfter, "created-after", "", "Filter by minimum creation date; format YYYY-MM-DD or RFC3339"}, sf{ctx.noteListUpdatedBefore, "updated-before", "", "Filter by maximum update date; format YYYY-MM-DD or RFC3339"}, sf{ctx.noteListSort, "sort", "", "Sort: updated, path, or title"}, sf{ctx.databaseViewQuery, "query", "", "Pinax SQL query"}, sf{ctx.databaseViewLanguage, "language", "sql", "Query language: sql or dataview"}, sf{ctx.databaseViewDisplay, "display", "", "Display mode: table, board, list, or calendar"}, sf{ctx.databaseViewGroupBy, "group-by", "", "Group rows by property"}, sf{ctx.databaseViewCalendar, "calendar-field", "", "Calendar date property"}, sf{ctx.databaseViewBoardColumn, "board-column", "", "Board column property"}),
				strArrFlag(ctx.databaseViewColumns, "column", "Display columns; repeatable"), intFlagOpt(ctx.noteLimit, "limit", 0, "Limit the number of results"),
				withStaticFlagComp("language", "language", "sql", "dataview"), withStaticFlagComp("display", "display", "table", "board", "list", "calendar")),
			ctx.cmd("list", "List database views", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				p, err := ctx.svc.ListViews(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
				p.Command = "database.view.list"
				return p, err
			}),
			ctx.cmdN("show <name>", "Show a database view", 1, "database.view.show", "database view show requires a name", "pinax database view show <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				p, err := ctx.svc.ShowDatabaseView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0]})
				p.Command = "database.view.show"
				return p, err
			}, withValidArgs(viewComp)),
			ctx.cmdN("render <name>", "Render a database view", 1, "database.view.render", "database view render requires a name", "pinax database view render <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.RenderDatabaseView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0]})
			}, withValidArgs(viewComp)),
			ctx.cmdN("delete <name>", "Delete a database view", 1, "database.view.delete", "database view delete requires a name", "pinax database view delete <name> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				p, err := ctx.svc.DeleteView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0], Yes: *ctx.yes})
				p.Command = "database.view.delete"
				return p, err
			}, boolFlagOpt(ctx.yes, "yes", false, "Confirm database view deletion")),
		),
		groupCmd("schema", "Manage database property schema",
			ctx.vReq("infer", "Infer property schema", ctx.svc.DatabaseSchemaInfer),
			ctx.vReq("list", "List property schema overrides", ctx.svc.DatabaseSchemaList),
			ctx.cmdN("show <property>", "Show a property schema override", 1, "database.schema.show", "database schema show requires a property name", "pinax database schema show <property> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.DatabaseSchemaShow(cmd.Context(), app.DatabaseSchemaRequest{VaultPath: *ctx.vaultPath, Name: args[0]})
			}),
			ctx.cmdN("set <property>", "Set a property type", 1, "database.schema.set", "database schema set requires a property name", "pinax database schema set status --type select --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.DatabaseSchemaSet(cmd.Context(), app.DatabaseSchemaRequest{VaultPath: *ctx.vaultPath, Name: args[0], Type: *ctx.databaseSchemaType, Values: splitCSV(*ctx.databaseSchemaValues)})
			}, strFlag(ctx.databaseSchemaType, "type", "", "Property type"), strFlag(ctx.databaseSchemaValues, "values", "", "Allowed select/list values, comma-separated"),
				withStaticFlagComp("type", "type", "text", "string", "number", "checkbox", "boolean", "date", "select", "multi_select", "list", "url", "email", "person_text", "relation", "link", "rollup", "formula")),
		),
	)
	c.Long = "Manage local notes database views. Common workflow: pinax index status --vault ./my-notes, pinax query explain 'SELECT title FROM notes LIMIT 20' --vault ./my-notes, pinax query run 'SELECT title FROM notes LIMIT 20' --vault ./my-notes, pinax database view save active --query 'SELECT title FROM notes' --vault ./my-notes."
	root.AddCommand(c)
}

func addImportExportCommands(root *cobra.Command, ctx commandBuildContext) {
	root.AddCommand(
		groupCmd("import", "Import local Markdown content",
			ctx.cmdN("markdown <source>", "Import a local Markdown file or directory", 1, "import.markdown", "import markdown requires a source file or directory", "pinax import markdown <source> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.ImportMarkdown(cmd.Context(), app.ImportMarkdownRequest{VaultPath: *ctx.vaultPath, Source: args[0], Group: *ctx.noteGroup, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Status: *ctx.noteStatus, Tags: splitCSV(*ctx.noteTags), Conflict: *ctx.importConflict, DryRun: *ctx.importDryRun, Yes: *ctx.yes})
			}, strFlag(ctx.noteGroup, "group", "", "Import target group"), strFlag(ctx.noteFolder, "folder", "", "Import target folder"), strFlag(ctx.noteKind, "kind", "", "Import note kind"),
				strFlag(ctx.noteStatus, "status", "", "Import note status"), strFlag(ctx.noteTags, "tags", "", "Import note tags, comma-separated"), strFlag(ctx.importConflict, "conflict", "skip", "Conflict strategy: skip, rename, or overwrite"),
				boolFlagOpt(ctx.importDryRun, "dry-run", false, "Only output the import plan; do not write the vault"), boolFlagOpt(ctx.yes, "yes", false, "Confirm import writes")),
		),
		groupCmd("export", "Export local Markdown content",
			ctx.cmdN("markdown <output-dir>", "Export a Markdown bundle", 1, "export.markdown", "export markdown requires an output directory", "pinax export markdown <output-dir> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.ExportMarkdown(cmd.Context(), app.ExportMarkdownRequest{VaultPath: *ctx.vaultPath, OutputDir: args[0], Tags: splitCSV(*ctx.noteListTag), Group: *ctx.noteGroup, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Status: *ctx.noteStatus})
			}, strFlag(ctx.noteListTag, "tag", "", "Filter by tag"), strFlag(ctx.noteGroup, "group", "", "Filter by group"), strFlag(ctx.noteFolder, "folder", "", "Filter by folder"), strFlag(ctx.noteKind, "kind", "", "Filter by kind"), strFlag(ctx.noteStatus, "status", "", "Filter by status")),
		),
	)
}

func addBrowseCommand(root *cobra.Command, ctx commandBuildContext) {
	var lazyIndex string
	root.AddCommand(ctx.cmd("browse [path]", "Browse a synthesized read-only directory view", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
		return ctx.svc.Browse(cmd.Context(), app.BrowseRequest{VaultPath: *ctx.vaultPath, Path: optArg(args, 0), LazyIndex: lazyIndex})
	}, withLong("Browse a synthesized read-only directory view of vault notes with trust and freshness badges. browse never writes index.md or .pinax/index.sqlite."),
		withExample("pinax browse notes/architecture --vault ./my-notes"), withArgs(cobra.MaximumNArgs(1)),
		strFlag(&lazyIndex, "lazy-index", "auto", "Accepted for symmetry with search; browse never writes the index regardless of this value"),
		withStaticFlagComp("lazy-index", "lazy-index", "auto", "off", "sync")))
}

func addOperationCommands(root *cobra.Command, ctx commandBuildContext) {
	opReq := func(id string) app.OperationRequest {
		return app.OperationRequest{VaultPath: *ctx.vaultPath, OperationID: id, Access: app.OperationAccess{OwnerLocal: true}}
	}
	root.AddCommand(groupCmd("operation", "Inspect and reconcile remote mutation operations",
		ctx.cmd("show <operation-id>", "Show one operation without replaying its mutation", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.OperationShow(cmd.Context(), opReq(args[0]))
		}, withArgs(cobra.ExactArgs(1))),
		ctx.cmd("reconcile <operation-id>", "Reconcile one operation from owner evidence without replaying it", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.OperationReconcile(cmd.Context(), opReq(args[0]))
		}, withArgs(cobra.ExactArgs(1))),
	))
}

func addTrashCommands(root *cobra.Command, ctx commandBuildContext) {
	var purgeDryRun, purgeHard bool
	root.AddCommand(groupCmd("trash", "Inspect and restore vault trash",
		ctx.cmd("list", "List trash entries", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.TrashList(cmd.Context(), app.TrashRequest{VaultPath: *ctx.vaultPath})
		}, withExample("pinax trash list --vault ./my-notes --json\npinax trash list --vault ./my-notes --agent")),
		ctx.cmdN("restore <object>", "Restore a trash entry", 1, "trash.restore", "trash restore requires an object", "pinax trash restore <object> --vault <vault> --json", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.TrashRestore(cmd.Context(), app.TrashRequest{VaultPath: *ctx.vaultPath, ObjectRef: args[0]})
		}, withExample("pinax trash restore project/history --vault ./my-notes --json")),
		ctx.cmdN("purge <object>", "Permanently remove a trash entry", 1, "trash.purge", "trash purge requires an object", "pinax trash purge <object> --dry-run --vault <vault> --json", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.TrashPurge(cmd.Context(), app.TrashRequest{VaultPath: *ctx.vaultPath, ObjectRef: args[0], DryRun: purgeDryRun, Hard: purgeHard, Yes: *ctx.yes})
		}, withExample("pinax trash purge project/history --dry-run --vault ./my-notes --json\npinax trash purge project/history --hard --yes --vault ./my-notes --json"),
			boolFlagOpt(&purgeDryRun, "dry-run", false, "Preview purge without deleting trash data"),
			boolFlagOpt(&purgeHard, "hard", false, "Permanently delete the trash entry"),
			boolFlagOpt(ctx.yes, "yes", false, "Confirm permanent purge")),
	))
}

func addViewCommands(root *cobra.Command, ctx commandBuildContext) {
	root.AddCommand(groupCmd("view", "Manage saved note search views",
		ctx.cmdN("save <name>", "Save a set of note search filters", 1, "view.save", "view save requires a name", "pinax view save <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.SaveView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0], Tags: splitCSV(*ctx.noteListTag), Group: *ctx.noteGroup, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Status: *ctx.noteListStatus, Sort: *ctx.noteListSort, Limit: *ctx.noteLimit, CreatedAfter: *ctx.noteListCreatedAfter, UpdatedBefore: *ctx.noteListUpdatedBefore})
		}, strFlag(ctx.noteListTag, "tag", "", "Filter by tags; comma-separated values are allowed"), strFlag(ctx.noteGroup, "group", "", "Filter by group"),
			strFlag(ctx.noteFolder, "folder", "", "Filter by folder"), strFlag(ctx.noteKind, "kind", "", "Filter by kind"),
			strFlag(ctx.noteListStatus, "status", "", "Filter by status"), strFlag(ctx.noteListCreatedAfter, "created-after", "", "Filter by minimum creation date; format YYYY-MM-DD or RFC3339"),
			strFlag(ctx.noteListUpdatedBefore, "updated-before", "", "Filter by maximum update date; format YYYY-MM-DD or RFC3339"),
			strFlag(ctx.noteListSort, "sort", "", "Sort: updated, path, or title"), intFlagOpt(ctx.noteLimit, "limit", 0, "Limit the number of results")),
		ctx.vReq("list", "List saved views", ctx.svc.ListViews),
		ctx.cmdN("show <name>", "Search notes by saved view", 1, "view.show", "view show requires a name", "pinax view show <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.ShowView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0]})
		}, withValidArgs(savedViewCompletion(ctx.vaultFn()))),
		ctx.cmdN("delete <name>", "Delete a saved view", 1, "view.delete", "view delete requires a name", "pinax view delete <name> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DeleteView(cmd.Context(), app.ViewRequest{VaultPath: *ctx.vaultPath, Name: args[0], Yes: *ctx.yes})
		}, boolFlagOpt(ctx.yes, "yes", false, "Confirm saved view deletion")),
	))
}

func addRecordCommands(root *cobra.Command, ctx commandBuildContext) {
	var adoptPlan bool
	root.AddCommand(groupCmd("record", "Manage the vault record ledger",
		ctx.cmd("init", "Initialize the record ledger", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.RecordInit(cmd.Context(), app.RecordRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("status", "Show record ledger status", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.RecordStatus(cmd.Context(), app.RecordRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("adopt [query]", "Register existing Markdown notes in the record ledger", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.RecordAdopt(cmd.Context(), app.RecordRequest{VaultPath: *ctx.vaultPath, NoteRef: optArg(args, 0), Plan: adoptPlan})
		}, withArgs(cobra.MaximumNArgs(1)), boolFlagOpt(&adoptPlan, "plan", false, "Only output the adoption plan; do not write the record ledger")),
		ctx.cmd("history <query>", "Show the current history summary for one record by note ref", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.RecordHistory(cmd.Context(), app.RecordRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0]})
		}, withArgs(cobra.ExactArgs(1))),
	))
}

func addStorageCommands(root *cobra.Command, ctx commandBuildContext) {
	var attachSpace, attachRemote, bindProvider, bindSpace, hydrateSpace string
	attachCmd := ctx.cmd("attach-drivebridge", "Attach DriveBridge to the existing storage location (zero copy)", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.AttachDrivebridge(cmd.Context(), app.DrivebridgeAttachRequest{VaultPath: *ctx.vaultPath, Space: attachSpace, Remote: attachRemote})
	}, strFlag(&attachSpace, "space", "", "DriveBridge space identifier"), strFlag(&attachRemote, "remote", "", "Existing rclone S3 remote for kind=s3 adopt (default: derived from the bucket)"))
	_ = attachCmd.MarkFlagRequired("space")

	bindCmd := ctx.cmd("bind-working-copy", "Opt in to a plaintext OneDrive/Google Drive working copy", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.BindWorkingCopy(cmd.Context(), app.DrivebridgeBindWorkingCopyRequest{VaultPath: *ctx.vaultPath, Provider: bindProvider, Space: bindSpace})
	}, strFlag(&bindProvider, "provider", "", "Provider kind: onedrive or gdrive"), strFlag(&bindSpace, "space", "", "DriveBridge space identifier"), withStaticFlagComp("provider", "provider", "onedrive", "gdrive"))
	_ = bindCmd.MarkFlagRequired("provider")
	_ = bindCmd.MarkFlagRequired("space")

	root.AddCommand(groupCmd("storage", "Configure the vault storage backend",
		groupCmd("set", "Configure storage backend",
			ctx.cmd("local", "Configure a local storage backend", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.SetLocalStorage(cmd.Context(), app.StorageRequest{VaultPath: *ctx.vaultPath, Root: *ctx.storageRoot})
			}, strFlag(ctx.storageRoot, "root", "", "Local storage root directory")),
			ctx.cmd("s3", "Configure an S3 storage backend", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.SetS3Storage(cmd.Context(), app.StorageRequest{VaultPath: *ctx.vaultPath, Bucket: *ctx.s3Bucket, Region: *ctx.s3Region, Prefix: *ctx.s3Prefix, Endpoint: *ctx.s3Endpoint, Profile: *ctx.s3Profile})
			}, strFlag(ctx.s3Bucket, "bucket", "", "S3 bucket name"), strFlag(ctx.s3Region, "region", "", "S3 region"), strFlag(ctx.s3Prefix, "prefix", "", "S3 object key prefix"), strFlag(ctx.s3Endpoint, "endpoint", "", "S3-compatible endpoint URL"), strFlag(ctx.s3Profile, "profile", "", "S3 credential profile name; do not save the secret")),
		),
		ctx.vReq("status", "Show storage backend status", ctx.svc.StorageStatus),
		ctx.vReq("doctor", "Diagnose storage backend configuration", ctx.svc.StorageDoctor),
		attachCmd,
		ctx.cmd("detach-drivebridge", "Remove the DriveBridge attach record; storage profile and notes stay untouched", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.DetachDrivebridge(cmd.Context(), app.DrivebridgeDetachRequest{VaultPath: *ctx.vaultPath})
		}),
		bindCmd,
		ctx.cmd("hydrate", "Rebuild the working copy from the attached DriveBridge space on this device", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.StorageHydrate(cmd.Context(), app.DrivebridgeHydrateRequest{VaultPath: *ctx.vaultPath, Space: hydrateSpace})
		}, strFlag(&hydrateSpace, "space", "", "DriveBridge space identifier (default: attached space)")),
	))
}

func addGraphCommands(root *cobra.Command, ctx commandBuildContext) {
	c := groupCmd("graph", "Summarize the local note link graph",
		ctx.vaultCmd("summary", "Summarize the local note link graph", ctx.svc.GraphSummaryProjection),
	)
	root.AddCommand(c)
}

func addJournalCommands(root *cobra.Command, ctx commandBuildContext) {
	vfn := ctx.vaultFn()
	req := func() app.DailyRequest {
		return app.DailyRequest{VaultPath: *ctx.vaultPath, Editor: *ctx.noteEditor, Body: *ctx.noteBody, Date: *ctx.journalDate, Prev: *ctx.journalPrev, Next: *ctx.journalNext, Template: *ctx.noteTemplate}
	}
	jOpts := func(period string, extra ...cmdOpt) []cmdOpt {
		return append([]cmdOpt{
			strFlag(ctx.journalDate, "date", "", "Target date, format YYYY-MM-DD"), withFlagComp("date", journalDateCompletion(period, vfn)),
			boolFlagOpt(ctx.journalPrev, "prev", false, "Read the previous day"), boolFlagOpt(ctx.journalNext, "next", false, "Read the next day"),
			strFlag(ctx.noteTemplate, "template", "", "Journal template name"), withFlagComp("template", templateNameCompletion(vfn, "journal_template", true)),
		}, extra...)
	}
	jRoot := groupCmd("journal", "Manage daily/weekly/monthly journals")
	for _, j := range []struct {
		name, short        string
		open, show, append func(context.Context, app.DailyRequest) (domain.Projection, error)
	}{
		{"daily", "Manage daily note workflows", ctx.svc.DailyOpen, ctx.svc.DailyShow, ctx.svc.DailyAppend},
		{"weekly", "Manage weekly note workflows", ctx.svc.WeeklyOpen, ctx.svc.WeeklyShow, ctx.svc.WeeklyAppend},
		{"monthly", "Manage monthly note workflows", ctx.svc.MonthlyOpen, ctx.svc.MonthlyShow, ctx.svc.MonthlyAppend},
	} {
		for _, hidden := range []bool{true, false} {
			c := groupCmd(j.name, j.short,
				ctx.cmd("open", "Create or open "+j.name+" note", func(cmd *cobra.Command, _ []string) (domain.Projection, error) { return j.open(cmd.Context(), req()) }, jOpts(j.name, strFlag(ctx.noteEditor, "editor", "", "Editor command; defaults to EDITOR"))...),
				ctx.cmd("show", "Read "+j.name+" note", func(cmd *cobra.Command, _ []string) (domain.Projection, error) { return j.show(cmd.Context(), req()) }, jOpts(j.name)...),
				ctx.cmd("append", "Append content to "+j.name+" note", func(cmd *cobra.Command, _ []string) (domain.Projection, error) { return j.append(cmd.Context(), req()) }, jOpts(j.name, strFlag(ctx.noteBody, "body", "", "Append body"))...),
			)
			c.Hidden = hidden
			if hidden {
				root.AddCommand(c)
			} else {
				jRoot.AddCommand(c)
			}
		}
	}
	root.AddCommand(jRoot)
}
