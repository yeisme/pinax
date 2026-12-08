package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/yeisme/agentkit/selfupdate"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
)

func addVersionCommands(root *cobra.Command, ctx commandBuildContext) {
	var historyLimit int
	var changedSince string
	var diffBase string
	var diffTarget string
	var showRevision string
	var restoreRevision string
	var restorePlan bool
	var restoreApplyPlan string
	var restoreApplyYes bool

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Manage vault version evidence",
		Long:  "Manage local version evidence for a Pinax vault. Git is only an optional backend; the main user path uses version status, version snapshot, version history, version diff, version show, version restore, version changed, and version backends.",
		Example: "pinax version status --vault ./my-notes\n" +
			"pinax version snapshot --vault ./my-notes --message \"Pre-organization snapshot\"\n" +
			"pinax version history --vault ./my-notes --json\n" +
			"pinax version restore notes/a.md --revision rev_1 --plan --vault ./my-notes --json\n" +
			"pinax version backends --vault ./my-notes --agent",
		RunE: func(cmd *cobra.Command, args []string) error {
			binPath, _ := os.Executable()
			home, _ := os.UserHomeDir()
			method := string(selfupdate.DetectInstallMethod("pinax", binPath, home))
			commitVal := ctx.commit
			if commitVal == "" {
				commitVal = "unknown"
			}
			builtAtVal := ctx.builtAt
			if builtAtVal == "" {
				builtAtVal = "unknown"
			}
			projection := domain.NewProjection("system.version", fmt.Sprintf("pinax %s", ctx.version))
			projection.Facts["version"] = ctx.version
			projection.Facts["commit"] = commitVal
			projection.Facts["built_at"] = builtAtVal
			projection.Facts["install_method"] = method
			projection.Facts["binary_path"] = binPath
			projection.Data = map[string]any{
				"version":        ctx.version,
				"commit":         commitVal,
				"built_at":       builtAtVal,
				"install_method": method,
				"binary_path":    binPath,
			}
			return ctx.renderProjection(cmd, projection, nil)
		},
	}
	versionCmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Check current vault version backend status",
		RunE: func(cmd *cobra.Command, args []string) error {
			projection, err := ctx.svc.VersionStatus(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
			return ctx.renderProjection(cmd, projection, err)
		},
	})
	snapshotCmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Create local version snapshot evidence",
		RunE: func(cmd *cobra.Command, args []string) error {
			projection, err := ctx.svc.VersionSnapshot(cmd.Context(), app.SnapshotRequest{VaultPath: *ctx.vaultPath, Message: *ctx.snapshotMessage})
			return ctx.renderProjection(cmd, projection, err)
		},
	}
	snapshotCmd.Flags().StringVar(ctx.snapshotMessage, "message", "", "Version snapshot message")
	versionCmd.AddCommand(snapshotCmd)

	historyCmd := &cobra.Command{
		Use:   "history",
		Short: "List local version snapshot history",
		RunE: func(cmd *cobra.Command, args []string) error {
			projection, err := ctx.svc.VersionHistory(cmd.Context(), app.VersionHistoryRequest{VaultPath: *ctx.vaultPath, Limit: historyLimit})
			return ctx.renderProjection(cmd, projection, err)
		},
	}
	historyCmd.Flags().IntVar(&historyLimit, "limit", 20, "Maximum number of snapshots to return")
	versionCmd.AddCommand(historyCmd)

	diffCmd := &cobra.Command{
		Use:   "diff",
		Short: "Read the version diff summary between two revisions",
		RunE: func(cmd *cobra.Command, args []string) error {
			projection, err := ctx.svc.VersionDiff(cmd.Context(), app.VersionDiffRequest{VaultPath: *ctx.vaultPath, BaseRevision: diffBase, TargetRevision: diffTarget})
			return ctx.renderProjection(cmd, projection, err)
		},
	}
	diffCmd.Flags().StringVar(&diffBase, "base", "", "base revision")
	diffCmd.Flags().StringVar(&diffTarget, "target", "", "target revision")
	versionCmd.AddCommand(diffCmd)

	showCmd := &cobra.Command{
		Use:   "show <path>",
		Short: "Read vault file content evidence by revision",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projection, err := ctx.svc.VersionShow(cmd.Context(), app.VersionShowRequest{VaultPath: *ctx.vaultPath, Path: args[0], Revision: showRevision})
			return ctx.renderProjection(cmd, projection, err)
		},
	}
	showCmd.Flags().StringVar(&showRevision, "revision", "", "Revision to read")
	versionCmd.AddCommand(showCmd)

	restoreCmd := &cobra.Command{
		Use:   "restore <path>",
		Short: "Generate a read-only plan to restore a vault file by revision",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !restorePlan {
				err := &domain.CommandError{Code: "approval_required", Message: "version restore requires generating a plan first", Hint: "Rerun with --plan"}
				return ctx.renderProjection(cmd, domain.NewErrorProjection("version.restore", err), err)
			}
			projection, err := ctx.svc.VersionRestorePlan(cmd.Context(), app.VersionRestorePlanRequest{VaultPath: *ctx.vaultPath, Path: args[0], Revision: restoreRevision})
			return ctx.renderProjection(cmd, projection, err)
		},
	}
	restoreCmd.Flags().StringVar(&restoreRevision, "revision", "", "Revision to restore")
	restoreCmd.Flags().BoolVar(&restorePlan, "plan", false, "Only generate the restore plan; do not write the vault")

	// restore apply 把已生成的 restore plan 安全写回本地 Markdown，是 proof loop 可逆 apply 的恢复路径。
	var restoreAllowStale bool
	restoreApplyCmd := &cobra.Command{
		Use:   "apply",
		Short: "Apply a saved version restore plan to local Markdown",
		Long:  "Apply a saved version restore plan to local Markdown. The plan is rejected as restore_plan_stale when the vault changed after planning; pass --allow-stale to apply anyway.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			projection, err := ctx.svc.VersionRestoreApply(cmd.Context(), app.VersionRestoreApplyRequest{VaultPath: *ctx.vaultPath, PlanID: restoreApplyPlan, Yes: restoreApplyYes, AllowStale: restoreAllowStale})
			return ctx.renderProjection(cmd, projection, err)
		},
	}
	restoreApplyCmd.Flags().StringVar(&restoreApplyPlan, "plan", "", "Saved restore plan id or path")
	restoreApplyCmd.Flags().BoolVar(&restoreApplyYes, "yes", false, "Approve writing the restored content to local Markdown")
	restoreApplyCmd.Flags().BoolVar(&restoreAllowStale, "allow-stale", false, "Apply a saved plan even when the vault changed after planning")
	restoreCmd.AddCommand(restoreApplyCmd)
	versionCmd.AddCommand(restoreCmd)

	changedCmd := &cobra.Command{
		Use:   "changed",
		Short: "Read changed path candidates after a revision",
		RunE: func(cmd *cobra.Command, args []string) error {
			projection, err := ctx.svc.VersionChanged(cmd.Context(), app.VersionChangedRequest{VaultPath: *ctx.vaultPath, SinceRevision: changedSince})
			return ctx.renderProjection(cmd, projection, err)
		},
	}
	changedCmd.Flags().StringVar(&changedSince, "since", "", "Starting revision")
	versionCmd.AddCommand(changedCmd)

	versionCmd.AddCommand(&cobra.Command{
		Use:   "backends",
		Short: "List available version backends",
		RunE: func(cmd *cobra.Command, args []string) error {
			projection, err := ctx.svc.VersionBackends(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
			return ctx.renderProjection(cmd, projection, err)
		},
	})
	root.AddCommand(versionCmd)
}
