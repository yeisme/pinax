package cli

import (
	"context"
	"fmt"
	"github.com/spf13/cobra"
	"github.com/yeisme/pinax/internal/app"
	pinaxconfig "github.com/yeisme/pinax/internal/config"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/vaultregistry"
	"os"
	"sort"
	"strings"
)

func addVaultCommands(root *cobra.Command, ctx commandBuildContext) {
	statsFn := func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.VaultStats(cmd.Context(), app.VaultStatsRequest{VaultPath: *ctx.vaultPath})
	}
	validateFn := func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.ValidateVault(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
	}
	doctorCmd := func(_ bool, hidden bool) *cobra.Command {
		c := ctx.cmd("doctor", "Check local Markdown vault health", nil, strFlag(ctx.staleAfter, "stale-after", "90d", "Stale note threshold, such as 90d or 2160h"))
		c.Hidden = hidden
		c.RunE = func(cmd *cobra.Command, _ []string) error {
			dur, err := parseDurationDays(*ctx.staleAfter)
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "vault.doctor", "invalid_stale_after", err.Error(), "Use a value such as 90d or 2160h")
			}
			p, err := ctx.svc.VaultDoctor(cmd.Context(), app.VaultDoctorRequest{VaultPath: *ctx.vaultPath, StaleAfter: dur})
			return ctx.renderProjection(cmd, p, err)
		}
		return c
	}

	var regName string
	var regDefault bool
	root.AddCommand(
		ctx.cmd("stats", "Show local Markdown vault statistics", statsFn, withHidden()),
		doctorCmd(false, true),
		groupCmd("vault", "Manage vault-level commands",
			ctx.cmd("stats", "Show local Markdown vault statistics", statsFn),
			ctx.cmd("validate", "Validate the local Pinax vault", validateFn),
			doctorCmd(false, false),
			groupCmd("ignore", "Inspect and repair Pinax/Git ignore configuration",
				ctx.cmd("status", "Show Pinax content ignore status", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
					return ctx.svc.VaultIgnoreStatus(cmd.Context(), app.VaultIgnoreRequest{VaultPath: *ctx.vaultPath})
				}),
				ctx.cmd("plan", "Plan Pinax ignore configuration changes", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
					return ctx.svc.VaultIgnorePlan(cmd.Context(), app.VaultIgnoreRequest{VaultPath: *ctx.vaultPath})
				}),
				ctx.cmd("apply", "Apply Pinax ignore configuration changes", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
					return ctx.svc.VaultIgnoreApply(cmd.Context(), app.VaultIgnoreRequest{VaultPath: *ctx.vaultPath, Yes: *ctx.yes})
				}, boolFlagOpt(ctx.yes, "yes", false, "Confirm writing ignore configuration")),
			),
			ctx.cmd("register <path>", "Register a named local vault for selection and completion", nil, withArgs(cobra.ExactArgs(1)), strFlag(&regName, "name", "", "Vault alias name"), boolFlagOpt(&regDefault, "default", false, "Select this vault as the default"), func(c *cobra.Command) {
				c.RunE = func(cmd *cobra.Command, args []string) error {
					name := strings.TrimSpace(regName)
					if name == "" {
						return renderCommandError(cmd, ctx.outputMode(), "vault.register", "vault_name_required", "vault register requires --name", "pinax vault register <path> --name <alias>")
					}
					if p, err := ctx.svc.ValidateVault(cmd.Context(), app.VaultRequest{VaultPath: args[0]}); err != nil {
						p.Command = "vault.register"
						return ctx.renderProjection(cmd, p, err)
					}
					if err := vaultregistry.RegisterLocal(vaultregistry.DefaultPaths(), name, args[0], regDefault); err != nil {
						return renderCommandError(cmd, ctx.outputMode(), "vault.register", "vault_register_failed", err.Error(), "Use a simple alias such as work or personal")
					}
					reg, _ := vaultregistry.LoadRegistry(vaultregistry.DefaultPaths())
					item := reg.Locals[name]
					out := domain.NewProjection("vault.register", "Vault registered.")
					out.Facts["name"], out.Facts["path"], out.Facts["default"] = name, item.Path, fmt.Sprint(reg.Default == name)
					out.Data = map[string]any{"name": name, "path": item.Path, "default": reg.Default == name}
					return ctx.renderProjection(cmd, out, nil)
				}
			}),
			&cobra.Command{Use: "use <alias>", Short: "Select the default registered vault", Args: cobra.ExactArgs(1), ValidArgsFunction: localVaultAliasCompletion, RunE: func(cmd *cobra.Command, args []string) error {
				if err := vaultregistry.UseDefault(vaultregistry.DefaultPaths(), args[0]); err != nil {
					return renderCommandError(cmd, ctx.outputMode(), "vault.use", "vault_alias_unknown", err.Error(), "Run pinax vault list to inspect registered vaults")
				}
				p := domain.NewProjection("vault.use", "Default vault selected.")
				p.Facts["default"], p.Data = args[0], map[string]string{"default": args[0]}
				return ctx.renderProjection(cmd, p, nil)
			}},
			&cobra.Command{Use: "list", Short: "List registered local vault selectors", RunE: func(cmd *cobra.Command, _ []string) error {
				reg, err := vaultregistry.LoadRegistry(vaultregistry.DefaultPaths())
				if err != nil {
					return renderCommandError(cmd, ctx.outputMode(), "vault.list", "vault_registry_read_failed", err.Error(), "Check the user vault registry file")
				}
				p := domain.NewProjection("vault.list", "Vault selectors listed.")
				p.Facts["default"], p.Facts["local_vaults"] = reg.Default, fmt.Sprint(len(reg.Locals))
				p.Data = vaultregistry.MarshalRegistryForData(reg)
				return ctx.renderProjection(cmd, p, nil)
			}},
			doctorCmd(false, false),
		),
		ctx.cmd("init [vault]", "Initialize a local Pinax Markdown vault", nil,
			withLong("Initialize a local Pinax Markdown vault. If no vault argument is provided, use the path from --vault; the default is the current directory."),
			withExample("pinax init\npinax init ./my-notes --title \"My Knowledge Base\""),
			strFlag(ctx.title, "title", "", "Vault title"),
			func(c *cobra.Command) {
				c.RunE = func(cmd *cobra.Command, args []string) error {
					if len(args) > 1 {
						return renderCommandError(cmd, ctx.outputMode(), "vault.init", "too_many_arguments", "init accepts at most one vault path", "Run pinax init --help for usage")
					}
					target := *ctx.vaultPath
					if len(args) == 1 {
						target = args[0]
					}
					p, err := ctx.svc.InitVault(cmd.Context(), app.InitVaultRequest{VaultPath: target, Title: *ctx.title})
					return ctx.renderProjection(cmd, p, err)
				}
			},
		),
		ctx.cmd("validate", "Validate the local Pinax vault", validateFn, withHidden()),
	)
}

func localVaultAliasCompletion(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	reg, err := vaultregistry.LoadRegistry(vaultregistry.DefaultPaths())
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var items []string
	for alias, local := range reg.Locals {
		desc := "local vault " + local.Path
		if alias == reg.Default {
			desc += " default"
		}
		items = append(items, alias+"\t"+desc)
	}
	sort.Strings(items)
	return filterCompletionItems(items, toComplete), cobra.ShellCompDirectiveNoFileComp
}

func addBackupCommands(root *cobra.Command, ctx commandBuildContext) {
	var historyLimit int
	var restoreRev, restoreApplyPlan string
	var restorePlan, restoreApplyYes bool
	renderBackup := func(cmd *cobra.Command, p domain.Projection, err error, command string) error {
		p.Command = command
		p.Summary = strings.NewReplacer("Version backend", "Local backup", "Version snapshot", "Local backup", "Version restore", "Backup restore").Replace(p.Summary)
		for i := range p.Actions {
			p.Actions[i].Command = strings.ReplaceAll(p.Actions[i].Command, "pinax version snapshot", "pinax backup create")
		}
		if p.Error != nil {
			cp := *p.Error
			rep := strings.NewReplacer("version snapshot", "backup create", "Version snapshot", "Backup create", "version restore", "backup restore", "Version restore", "Backup restore")
			cp.Message, cp.Hint = rep.Replace(cp.Message), rep.Replace(cp.Hint)
			p.Error, err = &cp, &cp
		}
		return ctx.renderProjection(cmd, p, err)
	}
	bRun := func(command string, fn func(*cobra.Command, []string) (domain.Projection, error)) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			p, err := fn(cmd, args)
			return renderBackup(cmd, p, err, command)
		}
	}
	statusRun := bRun("backup.status", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.VersionStatus(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
	})
	restoreCmd := ctx.cmd("restore <path>", "Generate a read-only local restore plan", nil, withArgs(cobra.ExactArgs(1)),
		strFlag(&restoreRev, "revision", "", "Revision to restore"), boolFlagOpt(&restorePlan, "plan", false, "Only generate the restore plan; do not write the vault"))
	restoreCmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !restorePlan {
			e := &domain.CommandError{Code: "approval_required", Message: "backup restore requires generating a plan first", Hint: "Rerun with --plan"}
			return ctx.renderProjection(cmd, domain.NewErrorProjection("backup.restore", e), e)
		}
		p, err := ctx.svc.VersionRestorePlan(cmd.Context(), app.VersionRestorePlanRequest{VaultPath: *ctx.vaultPath, Path: args[0], Revision: restoreRev})
		return renderBackup(cmd, p, err, "backup.restore")
	}
	applyCmd := ctx.cmd("apply", "Apply a saved local restore plan", nil, strFlag(&restoreApplyPlan, "plan", "", "Saved restore plan id or path"), boolFlagOpt(&restoreApplyYes, "yes", false, "Approve writing the restored content to local Markdown"))
	applyCmd.RunE = bRun("backup.restore.apply", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.VersionRestoreApply(cmd.Context(), app.VersionRestoreApplyRequest{VaultPath: *ctx.vaultPath, PlanID: restoreApplyPlan, Yes: restoreApplyYes})
	})
	restoreCmd.AddCommand(applyCmd)

	createCmd := ctx.cmd("create", "Create a local versioned backup", nil, strFlag(ctx.snapshotMessage, "message", "", "Backup message"))
	createCmd.RunE = bRun("backup.create", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.VersionSnapshot(cmd.Context(), app.SnapshotRequest{VaultPath: *ctx.vaultPath, Message: *ctx.snapshotMessage})
	})
	historyCmd := ctx.cmd("history", "List local backup history", nil, intFlagOpt(&historyLimit, "limit", 20, "Maximum number of backups to return"))
	historyCmd.RunE = bRun("backup.history", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.VersionHistory(cmd.Context(), app.VersionHistoryRequest{VaultPath: *ctx.vaultPath, Limit: historyLimit})
	})
	backupCmd := groupCmd("backup", "Protect the local vault with versioned backups", &cobra.Command{Use: "status", Short: "Check local backup status", RunE: statusRun}, createCmd, historyCmd, restoreCmd)
	backupCmd.Long = "Protect a personal vault with local version/Git snapshots. This command stays local and does not contact remote services."
	backupCmd.Example = "pinax backup --vault ./my-notes\npinax backup create --message \"daily checkpoint\" --vault ./my-notes\npinax backup history --vault ./my-notes --json\npinax backup restore notes/a.md --revision HEAD --plan --vault ./my-notes --json"
	backupCmd.RunE = statusRun
	root.AddCommand(backupCmd)
}

func addIndexCommands(root *cobra.Command, ctx commandBuildContext) {
	var lookupScope, lookupKind, refreshChangedSince, repairKind, pageTemplate string
	var repairDryRun, repairYes bool
	pageSub := func(use, short string, fn func(context.Context, app.IndexPageRequest) (domain.Projection, error)) *cobra.Command {
		return ctx.cmd(use, short, func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return fn(cmd.Context(), app.IndexPageRequest{VaultPath: *ctx.vaultPath, Name: args[0], Template: pageTemplate})
		}, withArgs(cobra.ExactArgs(1)), strFlag(&pageTemplate, "template", "", "Index page template name"), withFlagComp("template", templateNameCompletion(ctx.vaultFn(), "index_template", true)))
	}
	indexCmd := ctx.vReq("index", "Manage the local SQLite index", ctx.svc.IndexSummary,
		withLong("Manage the Pinax local SQLite index projection. The bare command shows a read-only status summary and recommends the next refresh, diagnosis, repair, or rebuild step. refresh is the normal low-cost maintenance action; rebuild is a full reset action."),
		withExample("pinax index --vault ./my-notes\npinax index lookup diagram --scope all --vault ./my-notes --json\npinax index refresh --vault ./my-notes\npinax index refresh --changed-since rev_1 --vault ./my-notes --json\npinax index doctor --vault ./my-notes\npinax index rebuild --vault ./my-notes"))
	indexCmd.AddCommand(
		ctx.vReq("status", "Check local index status", ctx.svc.IndexStatus),
		ctx.cmd("refresh", "Low-cost maintenance for the local index projection", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.IndexRefresh(cmd.Context(), app.IndexRefreshRequest{VaultPath: *ctx.vaultPath, ChangedSince: refreshChangedSince})
		}, withLong("Scan registered Pinax notes and incrementally maintain the local index projection. Prefer this command for ordinary missing or stale indexes."),
			strFlag(&refreshChangedSince, "changed-since", "", "Refresh only candidates changed after the specified revision through the version backend")),
		ctx.vReq("doctor", "Diagnose local index freshness and structural issues", ctx.svc.IndexDoctor, withLong("Read-only diagnosis for missing, stale, schema-incompatible, corrupt, or unreadable local index issues, with safe next steps.")),
		ctx.vReq("rebuild", "Fully reset and rebuild the local index projection", ctx.svc.RebuildIndex),
		ctx.vReq("sync", "Sync external changes into the local index projection", ctx.svc.SyncIndex),
		ctx.cmd("repair", "Run projection-safe index repair", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.IndexRepair(cmd.Context(), app.IndexRepairRequest{VaultPath: *ctx.vaultPath, Kind: repairKind, DryRun: repairDryRun, Yes: repairYes})
		}, withLong("Only repairs rebuildable projection-layer index data. Defaults to dry-run; writing requires explicit --yes."),
			strFlag(&repairKind, "kind", "recreate", "Repair kind: recreate"), boolFlagOpt(&repairDryRun, "dry-run", false, "Preview the repair plan only; do not write"), boolFlagOpt(&repairYes, "yes", false, "Confirm projection-safe writes")),
		ctx.cmd("lookup <query>", "Look up note, asset, and adoptable vault file candidates", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.IndexLookup(cmd.Context(), app.IndexLookupRequest{VaultPath: *ctx.vaultPath, Query: args[0], Scope: lookupScope, Kind: lookupKind})
		}, withLong("Read-only lookup for vault object candidates. The default scope is registered; use --scope all or --kind asset when unmanaged Markdown or assets are needed."),
			withArgs(cobra.ExactArgs(1)), strFlag(&lookupScope, "scope", "registered", "Lookup scope: registered, adoptable, assets, registered_or_adoptable, or all"), strFlag(&lookupKind, "kind", "all", "Object kind: note, asset, file, or all")),
		groupCmd("page", "Generate and refresh index pages",
			pageSub("preview <name>", "Preview an index page without writing files", ctx.svc.PreviewIndexPage),
			pageSub("create <name>", "Create an index page", ctx.svc.CreateIndexPage),
			pageSub("refresh <name>", "Refresh index page managed blocks", ctx.svc.RefreshIndexPage)),
		ctx.vReq("explain", "Explain local index projection status and safe next steps", ctx.svc.IndexExplain),
		ctx.vReq("init", "Initialize the local index database", ctx.svc.InitIndex),
	)
	root.AddCommand(indexCmd)
}

func addMetadataRepairOrganizeCommands(root *cobra.Command, ctx commandBuildContext) {
	var allowStale, metadataSave bool
	var metadataPlanID string
	var organizeNotes []string
	root.AddCommand(
		groupCmd("metadata", "Plan and apply note metadata",
			ctx.cmd("plan [query]", "Preview a metadata backfill plan", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.PlanMetadata(cmd.Context(), app.MetadataPlanRequest{VaultPath: *ctx.vaultPath, Query: optArg(args, 0), Save: metadataSave, TrustFields: *ctx.metadataTrustFields, StaleAfter: *ctx.metadataTrustStaleAfter})
			}, withLong("Preview a metadata backfill plan. This command is read-only by default; with --save, the service writes .pinax/metadata-plans/<plan_id>.json so apply --plan can consume the exact reviewed plan."),
				withArgs(cobra.MaximumNArgs(1)), boolFlagOpt(&metadataSave, "save", false, "Save the metadata plan to .pinax/metadata-plans"),
				boolFlagOpt(ctx.metadataTrustFields, "trust-fields", false, "Include trust_fields backfill operations (generated, and stale_after with --stale-after)"),
				strFlag(ctx.metadataTrustStaleAfter, "stale-after", "", "Backfill stale_after on notes missing it; RFC3339 with UTC offset, for example 2026-12-01T00:00:00+00:00")),
			ctx.cmd("apply", "Apply a metadata backfill plan", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.ApplyMetadata(cmd.Context(), app.ApplyRequest{VaultPath: *ctx.vaultPath, PlanID: metadataPlanID, Yes: *ctx.yes, AllowStale: allowStale, TrustFields: *ctx.metadataTrustFields, StaleAfter: *ctx.metadataTrustStaleAfter, AgentVersion: ctx.version})
			}, withLong("Apply a metadata backfill plan. This command writes local Markdown frontmatter and requires explicit --yes. Run pinax metadata plan first to review the plan; with --plan, a saved plan is applied and rejected as plan_stale when the vault changed since planning (pass --allow-stale to apply anyway)."),
				withExample("pinax metadata plan --vault ./my-notes --save --json\npinax metadata apply --vault ./my-notes --plan metadata-abc123 --yes\npinax metadata apply --vault ./my-notes --yes"),
				sFlags(sf{&metadataPlanID, "plan", "", "Metadata plan id or relative path under .pinax/metadata-plans"}, sf{ctx.metadataTrustStaleAfter, "stale-after", "", "Backfill stale_after on notes missing it; RFC3339 with UTC offset, for example 2026-12-01T00:00:00+00:00"}),
				bFlags(bf{ctx.yes, "yes", false, "Confirm local writes"}, bf{&allowStale, "allow-stale", false, "Apply a saved plan even when vault facts changed after planning"}, bf{ctx.metadataTrustFields, "trust-fields", false, "Apply trust_fields backfill operations (generated, and stale_after with --stale-after)"})),
		),
		groupCmd("repair", "Plan and apply vault maintenance actions",
			ctx.cmd("plan", "Generate a maintenance plan from doctor issues", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.PlanRepair(cmd.Context(), app.RepairPlanRequest{VaultPath: *ctx.vaultPath, Save: *ctx.repairSave})
			}, withLong("Generate a reviewable repair plan from vault doctor issues. By default this only outputs a plan and does not write Markdown or .pinax assets; with --save, the service writes .pinax/repair-plans/<plan_id>.json."),
				withExample("pinax repair plan --vault ./my-notes --json\npinax repair plan --vault ./my-notes --save --json"), boolFlagOpt(ctx.repairSave, "save", false, "Save the repair plan to .pinax/repair-plans")),
			ctx.vReq("list", "List saved repair plans", ctx.svc.ListRepairPlans),
			ctx.cmd("apply", "Apply a protected low-risk repair plan", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.ApplyRepair(cmd.Context(), app.RepairApplyRequest{VaultPath: *ctx.vaultPath, PlanID: *ctx.repairPlanID, Yes: *ctx.yes, SnapshotMessage: *ctx.snapshotMessage, AllowStale: allowStale})
			}, withLong("Apply a saved repair plan. This command writes the local vault, requires explicit --yes, and needs version snapshot protection or --snapshot-message to create a snapshot first. A saved plan whose facts no longer match the vault is rejected as plan_stale; pass --allow-stale to apply anyway."),
				withExample("pinax repair plan --vault ./my-notes --save --json\npinax version snapshot --vault ./my-notes --message \"Pre-repair snapshot\"\npinax repair apply --vault ./my-notes --plan repair-abc123 --yes"),
				strFlag(ctx.repairPlanID, "plan", "", "Repair plan id or relative path under .pinax/repair-plans"), boolFlagOpt(ctx.yes, "yes", false, "Confirm local writes"),
				strFlag(ctx.snapshotMessage, "snapshot-message", "", "Message for an automatic version snapshot before apply"), boolFlagOpt(&allowStale, "allow-stale", false, "Apply a saved plan even when vault facts changed after planning")),
		),
		groupCmd("organize", "Plan and apply note structure organization",
			ctx.cmd("suggest", "Generate an agent-reviewable organization suggestion plan", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				if cmd.Flags().Changed("note") {
					return ctx.svc.PlanScopedOrganize(cmd.Context(), app.ScopedOrganizeRequest{VaultPath: *ctx.vaultPath, NoteRefs: organizeNotes, Save: *ctx.organizeSave})
				}
				return ctx.svc.SuggestOrganize(cmd.Context(), app.OrganizeSuggestRequest{VaultPath: *ctx.vaultPath, Save: *ctx.organizeSave})
			}, withHidden(), withLong("Generate an agent-reviewable organization suggestion plan. By default this only outputs a plan and does not write Markdown or .pinax assets; with --save, the service writes .pinax/organize-plans/<plan_id>.json."),
				withExample("pinax organize suggest --vault ./my-notes --json\npinax organize suggest --vault ./my-notes --save --agent"),
				strArrFlag(&organizeNotes, "note", "Limit organization to an exact note ID or vault-relative path; repeat for up to 20 objects"), boolFlagOpt(ctx.organizeSave, "save", false, "Save the organize plan to .pinax/organize-plans")),
			ctx.vReq("list", "List saved organize plans", ctx.svc.ListOrganizePlans),
			ctx.cmd("plan", "Preview a structure organization plan", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				if cmd.Flags().Changed("note") {
					return ctx.svc.PlanScopedOrganize(cmd.Context(), app.ScopedOrganizeRequest{VaultPath: *ctx.vaultPath, NoteRefs: organizeNotes, Save: *ctx.organizeSave})
				}
				if *ctx.organizeSave {
					return ctx.svc.SuggestOrganize(cmd.Context(), app.OrganizeSuggestRequest{VaultPath: *ctx.vaultPath, Save: true})
				}
				return ctx.svc.PlanOrganize(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
			}, strArrFlag(&organizeNotes, "note", "Limit organization to an exact note ID or vault-relative path; repeat for up to 20 objects"), boolFlagOpt(ctx.organizeSave, "save", false, "Save the organize plan to .pinax/organize-plans")),
			ctx.cmd("apply", "Apply a structure organization plan", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.ApplyOrganize(cmd.Context(), app.ApplyRequest{VaultPath: *ctx.vaultPath, PlanID: *ctx.repairPlanID, Yes: *ctx.yes, SnapshotMessage: *ctx.snapshotMessage, AllowStale: allowStale})
			}, withLong("Apply a structure organization plan. This command moves local note files, requires explicit --yes, and requires a saved and reviewed plan from pinax organize plan --save. A version snapshot must exist before applying, or use --snapshot-message so Pinax creates one first. A saved plan whose facts no longer match the vault is rejected as plan_stale; pass --allow-stale to apply anyway."),
				withExample("pinax organize plan --vault ./my-notes --save --json\npinax version snapshot --vault ./my-notes --message \"Pre-organization snapshot\"\npinax organize apply --vault ./my-notes --plan organize-abc123 --yes"),
				strFlag(ctx.repairPlanID, "plan", "", "Organize plan id or relative path under .pinax/organize-plans"), boolFlagOpt(ctx.yes, "yes", false, "Confirm local writes"),
				strFlag(ctx.snapshotMessage, "snapshot-message", "", "Message for an automatic version snapshot before apply"), boolFlagOpt(&allowStale, "allow-stale", false, "Apply a saved plan even when vault facts changed after planning")),
		),
	)
}

func addFolderCommands(root *cobra.Command, ctx commandBuildContext) {
	folderComp := folderPathCompletion(ctx.vaultFn())
	purposeComp := withStaticFlagComp("purpose", "purpose", "notes", "assets", "generic")
	var (
		listReq                                                               app.FolderListRequest
		createPurpose, adoptPurpose, renameRev, renameOpID, renameIdempKey    string
		createDry, createYes, renameDry, renameYes, moveDry, moveYes          bool
		deleteDry, deleteYes, deleteEmptyOnly, adoptDry, adoptYes, repairPlan bool
	)
	root.AddCommand(groupCmd("folder", "Manage vault folders",
		ctx.cmd("list", "List vault folders", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			r := listReq
			r.VaultPath = *ctx.vaultPath
			return ctx.svc.ListFolders(cmd.Context(), r)
		}, strFlag(&listReq.Purpose, "purpose", "all", "Folder purpose: notes, assets, generic, or all"),
			strFlag(&listReq.Under, "under", "", "Only list this folder and its descendants"),
			boolFlagOpt(&listReq.IncludeEmpty, "include-empty", false, "Include empty folders and registry-only folders"),
			intFlagOpt(&listReq.Depth, "depth", 0, "Maximum folder depth; 0 means unlimited"),
			withStaticFlagComp("purpose", "purpose", "notes", "assets", "generic", "all"), withFlagComp("under", folderComp),
			withFlagComp("depth", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
				return []string{"1", "2", "3"}, cobra.ShellCompDirectiveNoFileComp
			})),
		ctx.cmdN("show <path>", "Show vault folder details", 1, "folder.show", "folder show requires a folder path", "pinax folder show <path> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.ShowFolder(cmd.Context(), app.FolderRequest{VaultPath: *ctx.vaultPath, Path: args[0]})
		}, withValidArgs(folderComp)),
		ctx.cmdN("create <path>", "Create and register a vault folder", 1, "folder.create", "folder create requires a folder path", "pinax folder create <path> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.CreateFolder(cmd.Context(), app.FolderOperationRequest{VaultPath: *ctx.vaultPath, Path: args[0], Purpose: createPurpose, DryRun: createDry, Yes: createYes})
		}, strFlag(&createPurpose, "purpose", "generic", "Folder purpose: notes, assets, or generic"), boolFlagOpt(&createDry, "dry-run", false, "Preview the plan only; do not write files or the registry"), boolFlagOpt(&createYes, "yes", false, "Confirm remote folder creation when using --api-url"), purposeComp),
		ctx.cmd("rename <old> <new>", "Rename a vault folder", nil, withValidArgs(folderComp),
			boolFlagOpt(&renameDry, "dry-run", false, "Preview the plan only; do not write folders or the registry"), boolFlagOpt(&renameYes, "yes", false, "Confirm folder rename"),
			strFlag(&renameRev, "expected-revision", "", "Require the current remote folder revision"), strFlag(&renameOpID, "operation-id", "", "Reuse an operation ID for a remote mutation retry"), strFlag(&renameIdempKey, "idempotency-key", "", "Reuse an idempotency key for a remote mutation retry"),
			func(c *cobra.Command) {
				c.RunE = func(cmd *cobra.Command, args []string) error {
					if len(args) != 2 {
						return renderCommandError(cmd, ctx.outputMode(), "folder.rename", "argument_required", "folder rename requires old and new folder paths", "pinax folder rename <old> <new> --vault <vault> --yes")
					}
					if renameOpID != "" || renameIdempKey != "" {
						return renderCommandError(cmd, ctx.outputMode(), "folder.rename", "remote_only_flag", "--operation-id/--idempotency-key require a remote mutation (--api-url); local rename has no operation ledger", "pinax folder rename <old> <new> --vault <vault> --api-url <url> --operation-id <id>")
					}
					p, err := ctx.svc.RenameFolder(cmd.Context(), app.FolderOperationRequest{VaultPath: *ctx.vaultPath, Path: args[0], TargetPath: args[1], DryRun: renameDry, Yes: renameYes, ExpectedRevision: renameRev})
					return ctx.renderProjection(cmd, p, err)
				}
			}),
		ctx.cmdN("move <path> <target-parent>", "Move a vault folder to the target parent folder", 2, "folder.move", "folder move requires path and target-parent", "pinax folder move <path> <target-parent> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.MoveFolder(cmd.Context(), app.FolderOperationRequest{VaultPath: *ctx.vaultPath, Path: args[0], TargetParent: args[1], DryRun: moveDry, Yes: moveYes})
		}, withValidArgs(folderComp), boolFlagOpt(&moveDry, "dry-run", false, "Preview the plan only; do not write folders or the registry"), boolFlagOpt(&moveYes, "yes", false, "Confirm folder move")),
		ctx.cmdN("delete <path>", "Delete an empty vault folder", 1, "folder.delete", "folder delete requires a folder path", "pinax folder delete <path> --empty-only --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DeleteFolder(cmd.Context(), app.FolderOperationRequest{VaultPath: *ctx.vaultPath, Path: args[0], EmptyOnly: deleteEmptyOnly, DryRun: deleteDry, Yes: deleteYes})
		}, withValidArgs(folderComp), boolFlagOpt(&deleteEmptyOnly, "empty-only", false, "Allow deleting only empty folders"), boolFlagOpt(&deleteDry, "dry-run", false, "Preview the plan only; do not delete folders or the registry"), boolFlagOpt(&deleteYes, "yes", false, "Confirm empty folder deletion")),
		ctx.cmdN("adopt <path>", "Adopt an existing vault folder", 1, "folder.adopt", "folder adopt requires a folder path", "pinax folder adopt <path> --purpose notes --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AdoptFolder(cmd.Context(), app.FolderOperationRequest{VaultPath: *ctx.vaultPath, Path: args[0], Purpose: adoptPurpose, DryRun: adoptDry, Yes: adoptYes})
		}, strFlag(&adoptPurpose, "purpose", "generic", "Folder purpose: notes, assets, or generic"), boolFlagOpt(&adoptDry, "dry-run", false, "Preview the plan only; do not write the registry"), boolFlagOpt(&adoptYes, "yes", false, "Confirm folder adoption"), purposeComp),
		ctx.cmd("repair", "Generate a vault folder repair plan", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.RepairFolders(cmd.Context(), app.FolderRepairRequest{VaultPath: *ctx.vaultPath, Plan: repairPlan})
		}, boolFlagOpt(&repairPlan, "plan", false, "Only generate the repair plan; do not write the vault")),
	))
}

func addConfigCommands(root *cobra.Command, ctx commandBuildContext) {
	var scope string
	paths := func() pinaxconfig.Paths {
		return pinaxconfig.ResolvePaths(pinaxconfig.PathOptions{VaultPath: *ctx.vaultPath, XDGConfigHome: os.Getenv("XDG_CONFIG_HOME")})
	}
	mutateCmd := func(use, short, command, summary string, args cobra.PositionalArgs, apply func(path string, args []string) error) *cobra.Command {
		return ctx.cmd(use, short, nil, withArgs(args), strFlag(&scope, "scope", "", "Write scope: user or project"), func(c *cobra.Command) {
			c.RunE = func(cmd *cobra.Command, a []string) error {
				ps := paths()
				var path string
				switch scope {
				case "user":
					path = ps.User
				case "project":
					path = ps.Project
				default:
					return renderCommandError(cmd, ctx.outputMode(), command, "config_scope_required", "config set/unset requires explicit --scope user or --scope project", "pinax config set output.theme mono --scope user")
				}
				if err := apply(path, a); err != nil {
					return renderConfigError(cmd, ctx.outputMode(), err)
				}
				p := domain.NewProjection(command, summary)
				p.Facts["key"], p.Facts["scope"], p.Facts["path"] = a[0], scope, path
				return ctx.renderProjection(cmd, p, nil)
			}
		})
	}
	findSetting := func(key string) (pinaxconfig.SettingProjection, bool) {
		for _, s := range ctx.configResult.Settings {
			if s.Key == key {
				return s, true
			}
		}
		return pinaxconfig.SettingProjection{}, false
	}
	root.AddCommand(groupCmd("config", "View and modify Pinax configuration",
		ctx.cmd("path", "Show user-level and project-level config paths", func(_ *cobra.Command, _ []string) (domain.Projection, error) {
			ps := paths()
			p := domain.NewProjection("config.path", "Resolved Pinax configuration paths.")
			p.Facts["user_config"], p.Facts["project_config"], p.Data = ps.User, ps.Project, ps
			return p, nil
		}),
		&cobra.Command{Use: "get <key>", Short: "Read the merged effective config value", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			key := strings.TrimSpace(args[0])
			val, ok := pinaxconfig.Value(ctx.configResult.Config, key)
			if !ok {
				return renderCommandError(cmd, ctx.outputMode(), "config.get", "config_key_unknown", "Unknown config key "+key, "Run pinax config doctor to inspect valid config keys")
			}
			p := domain.NewProjection("config.get", fmt.Sprintf("%s = %s", key, val))
			p.Facts["key"], p.Facts["value"], p.Data = key, val, map[string]any{"key": key, "value": val}
			if s, ok := findSetting(key); ok {
				p.Facts["source"], p.Facts["writable"], p.Facts["write_scope"] = s.Source, fmt.Sprint(s.Writable), s.WriteScope
				if len(s.WritableScopes) > 0 {
					p.Facts["write_scopes"] = strings.Join(s.WritableScopes, ",")
				}
				p.Data = map[string]any{"key": key, "value": val, "setting": s}
				if s.NextAction != "" {
					p.Actions = []domain.Action{{Name: "set", Command: s.NextAction}}
				}
			}
			return ctx.renderProjection(cmd, p, nil)
		}},
		ctx.cmd("doctor", "Check config sources and overrides", func(_ *cobra.Command, _ []string) (domain.Projection, error) {
			ps := paths()
			p := domain.NewProjection("config.doctor", "Configuration check passed.")
			p.Facts["user_config"], p.Facts["project_config"] = ps.User, ps.Project
			p.Facts["output.color"], p.Facts["output.theme"], p.Facts["output.width"] = ctx.configResult.Config.Output.Color, ctx.configResult.Config.Output.Theme, fmt.Sprint(ctx.configResult.Config.Output.Width)
			apiStatus, apiSrc := "configured", "unknown"
			if strings.TrimSpace(ctx.configResult.Config.Remote.APIURL) == "" {
				apiStatus = "not_configured"
			}
			if s, ok := findSetting("remote.api_url"); ok {
				apiSrc = s.Source
			}
			jMode := pinaxconfig.JudgmentEffectiveMode(ctx.configResult.Config.Judgment.Mode)
			jStatus := "experimental_" + jMode
			if jMode == pinaxconfig.JudgmentModeOff {
				jStatus = "experimental_off"
			}
			diag := map[string]string{
				"local_api_status": apiStatus, "remote_api_source": apiSrc, "write_mode": "local_config_write_requires_scope",
				"redaction_status": "enabled", "profile_status": "not_inspected", "token_status": "not_inspected",
				"secret_ref_boundary": "no_plaintext_secret_values", "body_exposure_default": "none", "judgment_status": jStatus,
			}
			for k, v := range diag {
				p.Facts[k] = v
			}
			p.Data = map[string]any{"config": ctx.configResult.Config, "sources": ctx.configResult.Sources, "paths": ps, "settings": ctx.configResult.Settings, "diagnostics": diag}
			return p, nil
		}),
		mutateCmd("set <key> <value>", "Write user-level or project-level config", "config.set", "Configuration written.", cobra.ExactArgs(2), func(path string, a []string) error { return pinaxconfig.SetValue(path, a[0], a[1]) }),
		mutateCmd("unset <key>", "Delete a user-level or project-level config item", "config.unset", "Configuration item deleted.", cobra.ExactArgs(1), func(path string, a []string) error { return pinaxconfig.UnsetValue(path, a[0]) }),
	))
}

func addVersionCommands(root *cobra.Command, ctx commandBuildContext) {
	var (
		historyLimit                                                           int
		changedSince, diffBase, diffTarget, showRev, restoreRev, restorePlanID string
		restorePlan, restoreYes, restoreAllowStale                             bool
	)
	restoreCmd := ctx.cmd("restore <path>", "Generate a read-only plan to restore a vault file by revision", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
		if !restorePlan {
			e := &domain.CommandError{Code: "approval_required", Message: "version restore requires generating a plan first", Hint: "Rerun with --plan"}
			return domain.NewErrorProjection("version.restore", e), e
		}
		return ctx.svc.VersionRestorePlan(cmd.Context(), app.VersionRestorePlanRequest{VaultPath: *ctx.vaultPath, Path: args[0], Revision: restoreRev})
	}, withArgs(cobra.ExactArgs(1)), strFlag(&restoreRev, "revision", "", "Revision to restore"), boolFlagOpt(&restorePlan, "plan", false, "Only generate the restore plan; do not write the vault"))
	restoreCmd.AddCommand(ctx.cmd("apply", "Apply a saved version restore plan to local Markdown", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		return ctx.svc.VersionRestoreApply(cmd.Context(), app.VersionRestoreApplyRequest{VaultPath: *ctx.vaultPath, PlanID: restorePlanID, Yes: restoreYes, AllowStale: restoreAllowStale})
	}, withLong("Apply a saved version restore plan to local Markdown. The plan is rejected as restore_plan_stale when the vault changed after planning; pass --allow-stale to apply anyway."),
		strFlag(&restorePlanID, "plan", "", "Saved restore plan id or path"), boolFlagOpt(&restoreYes, "yes", false, "Approve writing the restored content to local Markdown"), boolFlagOpt(&restoreAllowStale, "allow-stale", false, "Apply a saved plan even when the vault changed after planning")))

	versionCmd := ctx.cmd("version", "Show Pinax version or manage vault version evidence", func(_ *cobra.Command, _ []string) (domain.Projection, error) {
		binPath, _ := os.Executable()
		commitVal, builtAtVal := ctx.commit, ctx.builtAt
		if commitVal == "" {
			commitVal = "unknown"
		}
		if builtAtVal == "" {
			builtAtVal = "unknown"
		}
		p := domain.NewProjection("system.version", fmt.Sprintf("pinax %s", ctx.version))
		p.Facts["version"], p.Facts["commit"], p.Facts["built_at"], p.Facts["binary_path"] = ctx.version, commitVal, builtAtVal, binPath
		p.Data = map[string]any{"version": ctx.version, "commit": commitVal, "built_at": builtAtVal, "binary_path": binPath}
		return p, nil
	}, withLong("Manage local version evidence for a Pinax vault. Git is only an optional backend; the main user path uses version status, version snapshot, version history, version diff, version show, version restore, version changed, and version backends."),
		withExample("pinax version status --vault ./my-notes\npinax version snapshot --vault ./my-notes --message \"Pre-organization snapshot\"\npinax version history --vault ./my-notes --json\npinax version restore notes/a.md --revision rev_1 --plan --vault ./my-notes --json\npinax version backends --vault ./my-notes --agent"))

	versionCmd.AddCommand(
		ctx.vReq("status", "Check current vault version backend status", ctx.svc.VersionStatus),
		ctx.cmd("snapshot", "Create local version snapshot evidence", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.VersionSnapshot(cmd.Context(), app.SnapshotRequest{VaultPath: *ctx.vaultPath, Message: *ctx.snapshotMessage})
		}, strFlag(ctx.snapshotMessage, "message", "", "Version snapshot message")),
		ctx.cmd("history", "List local version snapshot history", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.VersionHistory(cmd.Context(), app.VersionHistoryRequest{VaultPath: *ctx.vaultPath, Limit: historyLimit})
		}, intFlagOpt(&historyLimit, "limit", 20, "Maximum number of snapshots to return")),
		ctx.cmd("diff", "Read the version diff summary between two revisions", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.VersionDiff(cmd.Context(), app.VersionDiffRequest{VaultPath: *ctx.vaultPath, BaseRevision: diffBase, TargetRevision: diffTarget})
		}, strFlag(&diffBase, "base", "", "base revision"), strFlag(&diffTarget, "target", "", "target revision")),
		ctx.cmd("show <path>", "Read vault file content evidence by revision", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.VersionShow(cmd.Context(), app.VersionShowRequest{VaultPath: *ctx.vaultPath, Path: args[0], Revision: showRev})
		}, withArgs(cobra.ExactArgs(1)), strFlag(&showRev, "revision", "", "Revision to read")),
		restoreCmd,
		ctx.cmd("changed", "Read changed path candidates after a revision", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.VersionChanged(cmd.Context(), app.VersionChangedRequest{VaultPath: *ctx.vaultPath, SinceRevision: changedSince})
		}, strFlag(&changedSince, "since", "", "Starting revision")),
		ctx.vReq("backends", "List available version backends", ctx.svc.VersionBackends),
	)
	root.AddCommand(versionCmd)
}

type commandCatalogEntry struct {
	Name       string `json:"name"`
	Summary    string `json:"summary"`
	Group      string `json:"group"`
	Visibility string `json:"visibility"`
}

func addCommandsCommand(root *cobra.Command, ctx commandBuildContext) {
	root.AddCommand(ctx.cmd("commands", "List the complete command catalog", func(_ *cobra.Command, _ []string) (domain.Projection, error) {
		var entries []commandCatalogEntry
		coreCount := 0
		for _, ch := range root.Commands() {
			if !ch.IsAvailableCommand() {
				continue
			}
			vis, grp := ch.Annotations[rootHelpVisibilityAnnotation], ch.Annotations[rootHelpGroupAnnotation]
			if vis == "" {
				vis = rootHelpVisibilityAdvanced
			}
			if grp == "" {
				grp = "Other"
			}
			if vis == rootHelpVisibilityCore {
				coreCount++
			}
			entries = append(entries, commandCatalogEntry{Name: ch.Name(), Summary: ch.Short, Group: grp, Visibility: vis})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].Visibility != entries[j].Visibility {
				return entries[i].Visibility == rootHelpVisibilityCore
			}
			return entries[i].Name < entries[j].Name
		})
		p := domain.NewProjection("commands.list", "Complete command catalog listed.")
		p.Facts["commands.total"], p.Facts["commands.core"], p.Facts["commands.advanced"] = fmt.Sprint(len(entries)), fmt.Sprint(coreCount), fmt.Sprint(len(entries)-coreCount)
		p.Data = map[string]any{"commands": entries}
		return p, nil
	}, withLong("List every supported top-level Pinax command.")))
}
