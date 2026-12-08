package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"github.com/yeisme/agentkit/selfupdate"
	"github.com/yeisme/pinax/internal/domain"
)

func addUpdateCommands(root *cobra.Command, ctx commandBuildContext) {
	var (
		checkOnly  bool
		dryRun     bool
		yes        bool
		catalogURL string
		prerelease bool
	)

	updateCmd := &cobra.Command{
		Use:   "update",
		Short: "Check for updates, install into the authoritative release slot, or roll back",
		RunE: func(cmd *cobra.Command, args []string) error {
			home, _ := os.UserHomeDir()
			binPath, _ := os.Executable()
			method := selfupdate.DetectInstallMethod("pinax", binPath, home)

			client := selfupdate.NewClient(selfupdate.ClientConfig{
				CatalogURL: catalogURL,
			})
			eval, err := selfupdate.CheckNow(cmd.Context(), client, selfupdate.CheckOptions{
				App:               "pinax",
				CurrentVersion:    ctx.version,
				OS:                runtime.GOOS,
				Arch:              runtime.GOARCH,
				InstallMethod:     method,
				IncludePrerelease: prerelease,
				HomeDir:           home,
			})
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update", "update_check_failed", err.Error(), "Run pinax update status or pinax docs hot-reload")
			}

			if checkOnly || dryRun || !yes {
				modeLabel := "check"
				if dryRun {
					modeLabel = "dry_run"
				}
				p := domain.NewProjection("update", fmt.Sprintf("pinax update (%s): current=%s latest=%s status=%s", modeLabel, eval.CurrentVersion, eval.LatestVersion, eval.Status))
				p.Facts["mode"] = modeLabel
				p.Facts["status"] = string(eval.Status)
				p.Facts["current_version"] = eval.CurrentVersion
				p.Facts["latest_version"] = eval.LatestVersion
				p.Facts["installable"] = fmt.Sprint(eval.TriState.Installable)
				p.Data = map[string]any{
					"mode":       modeLabel,
					"evaluation": eval,
				}
				if eval.ActionHint != "" {
					p.Actions = []domain.Action{{Name: "next", Command: eval.ActionHint}}
				}
				return ctx.renderProjection(cmd, p, nil)
			}

			if eval.Status != selfupdate.StatusUpdateAvailable {
				p := domain.NewProjection("update", fmt.Sprintf("pinax %s: status=%s (latest=%s)", eval.CurrentVersion, eval.Status, eval.LatestVersion))
				p.Facts["status"] = string(eval.Status)
				p.Facts["current_version"] = eval.CurrentVersion
				p.Facts["latest_version"] = eval.LatestVersion
				p.Data = eval
				return ctx.renderProjection(cmd, p, nil)
			}
			if eval.DownloadURL == "" || eval.AssetSHA256 == "" {
				return renderCommandError(cmd, ctx.outputMode(), "update", "update_not_installable",
					fmt.Sprintf("latest release %s has no verifiable download artifact for %s/%s", eval.LatestVersion, eval.OS, eval.Arch),
					"Run pinax docs hot-reload")
			}

			tmpDir, err := os.MkdirTemp("", "pinax-update-*")
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update", "update_install_failed", err.Error(), "Check temporary directory permissions")
			}
			defer func() { _ = os.RemoveAll(tmpDir) }()

			archiveName := eval.AssetName
			if archiveName == "" {
				archiveName = "pinax.tar.gz"
			}
			archivePath := filepath.Join(tmpDir, archiveName)
			if _, err := selfupdate.DownloadAndVerify(cmd.Context(), nil, eval.DownloadURL, archivePath, eval.AssetSHA256); err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update", "update_checksum_failed", err.Error(), "Retry pinax update --check")
			}
			extractedBin := filepath.Join(tmpDir, "pinax")
			if runtime.GOOS == "windows" {
				extractedBin += ".exe"
			}
			if err := selfupdate.ExtractBinary(archivePath, "pinax", extractedBin); err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update", "update_extract_failed", err.Error(), "Retry pinax update --check")
			}
			mgr, err := selfupdate.NewSlotManager(home)
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update", "update_slot_error", err.Error(), "Check ~/.local/share/yeisme permissions")
			}
			res, err := mgr.Install(cmd.Context(), selfupdate.InstallOptions{
				App:           "pinax",
				Version:       eval.LatestVersion,
				SourcePath:    extractedBin,
				ExpectedSmoke: eval.LatestVersion,
			})
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update", "update_install_failed", err.Error(), "Run pinax update status")
			}
			p := domain.NewProjection("update", fmt.Sprintf("installed pinax %s -> %s", res.Version, res.SlotPath))
			p.Facts["status"] = "installed"
			p.Facts["version"] = res.Version
			p.Facts["slot_path"] = res.SlotPath
			p.Data = res
			return ctx.renderProjection(cmd, p, nil)
		},
	}

	updateCmd.Flags().BoolVar(&checkOnly, "check", false, "Check for available updates without installing")
	updateCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview update plan without modifying disk")
	updateCmd.Flags().BoolVar(&yes, "yes", false, "Download, verify SHA-256, smoke-test, and atomically switch release slot")
	updateCmd.Flags().StringVar(&catalogURL, "catalog-url", "", "Override yeisme-dist catalog.json URL")
	updateCmd.Flags().BoolVar(&prerelease, "prerelease", false, "Include prerelease versions")

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Inspect cached update state, authoritative release slot, and PATH shadows",
		RunE: func(cmd *cobra.Command, args []string) error {
			home, _ := os.UserHomeDir()
			statePath := selfupdate.StatePath(home, "pinax")
			cached := selfupdate.CheckCached(selfupdate.CheckOptions{
				App:            "pinax",
				CurrentVersion: ctx.version,
				HomeDir:        home,
				StatePath:      statePath,
			})
			var slotStatus *selfupdate.SlotStatus
			if mgr, err := selfupdate.NewSlotManager(home); err == nil {
				slotStatus, _ = mgr.Current("pinax")
			}
			shadows, _ := selfupdate.DetectPathShadows("pinax", os.Getenv("PATH"))
			if shadows == nil {
				shadows = []selfupdate.PathShadow{}
			}
			slotVer := "unmanaged"
			if slotStatus != nil && slotStatus.CurrentVersion != "" {
				slotVer = slotStatus.CurrentVersion
			}
			cachedStatus := "uncached"
			cachedLatest := ""
			if cached.Evaluation != nil {
				cachedStatus = string(cached.Evaluation.Status)
				cachedLatest = cached.Evaluation.LatestVersion
			}
			p := domain.NewProjection("update.status", fmt.Sprintf("pinax %s (cached=%s, slot=%s, shadows=%d)", ctx.version, cachedStatus, slotVer, len(shadows)))
			p.Facts["current_version"] = ctx.version
			p.Facts["cached_status"] = cachedStatus
			p.Facts["cached_latest"] = cachedLatest
			p.Facts["slot_version"] = slotVer
			p.Facts["path_shadows"] = fmt.Sprint(len(shadows))
			p.Data = map[string]any{
				"current_version": ctx.version,
				"evaluation":      cached.Evaluation,
				"needs_refresh":   cached.NeedsRefresh,
				"state_path":      statePath,
				"slot":            slotStatus,
				"path_shadows":    shadows,
			}
			return ctx.renderProjection(cmd, p, nil)
		},
	}

	rollbackCmd := &cobra.Command{
		Use:   "rollback",
		Short: "Atomically roll back the authoritative slot to the previous installed release",
		RunE: func(cmd *cobra.Command, args []string) error {
			home, _ := os.UserHomeDir()
			mgr, err := selfupdate.NewSlotManager(home)
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update.rollback", "update_slot_error", err.Error(), "Check ~/.local/share/yeisme permissions")
			}
			res, err := mgr.Rollback(cmd.Context(), "pinax")
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "update.rollback", "update_rollback_failed", err.Error(), "Run pinax update status")
			}
			p := domain.NewProjection("update.rollback", fmt.Sprintf("rolled back pinax %s -> %s (%s)", strings.TrimSpace(res.FromVersion), res.ToVersion, res.SlotPath))
			p.Facts["from_version"] = res.FromVersion
			p.Facts["to_version"] = res.ToVersion
			p.Facts["slot_path"] = res.SlotPath
			p.Data = res
			return ctx.renderProjection(cmd, p, nil)
		},
	}

	updateCmd.AddCommand(statusCmd, rollbackCmd)
	root.AddCommand(updateCmd)
}
