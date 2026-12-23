package cli

import (
	"github.com/spf13/cobra"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
)

func syncTargetCompletion(_ *cobra.Command, _ []string, tc string) ([]string, cobra.ShellCompDirective) {
	return filterCompletionItems([]string{
		"capsa\tCapsa encrypted sync backend",
		"s3\tS3-compatible direct backend",
		"git\tGit backend",
	}, tc), cobra.ShellCompDirectiveNoFileComp
}

func addSyncCommands(root *cobra.Command, ctx commandBuildContext) {
	var conflictFile, mergedPath string
	var keepLocal, keepRemote bool

	makeReq := func(cmd *cobra.Command) app.SyncRequest {
		return app.SyncRequest{
			VaultPath:      *ctx.vaultPath,
			Target:         *ctx.syncTarget,
			BaseRevision:   *ctx.syncBaseRevision,
			RemoteRevision: *ctx.syncRemoteRevision,
			Preview:        *ctx.syncPreview,
			Limit:          *ctx.syncLimit,
			Progress:       *ctx.syncProgress,
			Yes:            *ctx.yes,
			DryRun:         *ctx.syncDryRun,
			ContentDiff:    *ctx.syncContentDiff,
		}
	}

	syncFlags := []cmdOpt{
		sFlags(
			sf{ctx.syncTarget, "target", "capsa", "Sync target: capsa, s3, or git"},
			sf{ctx.syncBaseRevision, "base-revision", "", "Expected base revision"},
			sf{ctx.syncRemoteRevision, "remote-revision", "", "Expected remote revision"},
			sf{ctx.syncPreview, "preview", "", "Preview mode: summary or full"},
			sf{ctx.syncProgress, "progress", "", "Progress mode: auto, on, or off"},
		),
		bFlags(
			bf{ctx.yes, "yes", false, "Confirm sync write"},
			bf{ctx.syncDryRun, "dry-run", false, "Preview sync operations without writing"},
			bf{ctx.syncContentDiff, "content-diff", false, "Include bounded content diff"},
		),
		intFlagOpt(ctx.syncLimit, "limit", 0, "Maximum operations to display"),
		withFlagComp("target", syncTargetCompletion),
	}

	conflictsCmd := groupCmd("conflicts", "Inspect and resolve vault sync conflicts",
		ctx.cmd("list", "List active sync conflict files", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.SyncConflictsList(cmd.Context(), app.SyncConflictsListRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmdN("show <file>", "Show one sync conflict file", 1, "sync.conflicts.show", "conflict file is required", "pinax sync conflicts show <file> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.SyncConflictsShow(cmd.Context(), app.SyncConflictFileRequest{VaultPath: *ctx.vaultPath, File: args[0]})
		}),
		ctx.cmdN("diff <file>", "Diff one sync conflict file", 1, "sync.conflicts.diff", "conflict file is required", "pinax sync conflicts diff <file> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.SyncConflictsDiff(cmd.Context(), app.SyncConflictFileRequest{VaultPath: *ctx.vaultPath, File: args[0]})
		}),
		ctx.cmd("resolve [file]", "Resolve a sync conflict file", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			f := optArg(args, 0)
			if f == "" {
				f = conflictFile
			}
			return ctx.svc.SyncConflictsResolve(cmd.Context(), app.SyncConflictResolveRequest{
				VaultPath:  *ctx.vaultPath,
				File:       f,
				KeepLocal:  keepLocal,
				KeepRemote: keepRemote,
				MergedPath: mergedPath,
				Yes:        *ctx.yes,
			})
		}, sFlags(sf{&conflictFile, "file", "", "Conflict file path"}, sf{&mergedPath, "merged-path", "", "Path to merged file"}),
			bFlags(bf{&keepLocal, "keep-local", false, "Keep local version"}, bf{&keepRemote, "keep-remote", false, "Keep remote version"}, bf{ctx.yes, "yes", false, "Confirm conflict resolution"})),
	)

	root.AddCommand(groupCmd("sync", "Synchronize the local Markdown vault with encrypted Capsa/S3/file/rclone storage",
		ctx.cmd("status", "Show local vault sync status", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.SyncStatus(cmd.Context(), app.SyncStatusRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("diff", "Preview pending vault sync changes", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			req := makeReq(cmd)
			req.DryRun = true
			return ctx.svc.SyncDiff(cmd.Context(), req)
		}, syncFlags...),
		ctx.cmd("push", "Push local vault changes to configured sync backend", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.SyncPush(cmd.Context(), makeReq(cmd))
		}, syncFlags...),
		ctx.cmd("pull", "Pull remote vault changes into local vault", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.SyncPull(cmd.Context(), makeReq(cmd))
		}, syncFlags...),
		conflictsCmd,
	))
}
