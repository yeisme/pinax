package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/yeisme/cli-kit/opcli"
	"github.com/yeisme/cli-kit/providerkit"
	"github.com/yeisme/cli-kit/sqlitegorm"
	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/vaultregistry"
	"gorm.io/gorm"
)

// ExitCode maps an error to a POSIX process exit code.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ce *domain.CommandError
	if errors.As(err, &ce) {
		switch ce.Code {
		case "flag_error", "argument_required", "too_many_arguments", "argument_invalid", "invalid_output_mode":
			return 2
		}
	}
	return 1
}

func registerV5OpCLI(root *cobra.Command, ctx commandBuildContext) {
	// Capture the vault init command if vault commands were registered so
	// `pinax init --vault <dir>` remains 100% compatible alongside `opcli`'s
	// provider onboarding wizard.
	var vaultInitRunE func(*cobra.Command, []string) error
	for _, c := range root.Commands() {
		if c.Name() == "init" {
			vaultInitRunE = c.RunE
			break
		}
	}
	if vaultInitRunE == nil {
		vaultInitRunE = func(cmd *cobra.Command, _ []string) error {
			p, err := ctx.svc.InitVault(cmd.Context(), app.InitVaultRequest{
				VaultPath: *ctx.vaultPath,
				Title:     *ctx.title,
			})
			return ctx.renderProjection(cmd, p, err)
		}
	}

	ver := ctx.version
	if ver == "" || ver == "dev" {
		ver = uxkit.CanonicalVersion
	}

	opcli.Register(root, opcli.RuntimeDeps{
		App:             "pinax",
		Version:         ver,
		DefaultModality: providerkit.ModalityMultimodal,
		DB: func(_ context.Context) (*gorm.DB, error) {
			return openPinaxDoctorDB(*ctx.vaultPath)
		},
	})

	// Wrap `pinax init` so `--vault <dir>` (without provider onboarding flags)
	// initializes a local-first Markdown vault, while provider flags or
	// interactive onboarding run the unified V5 opcli wizard.
	for _, c := range root.Commands() {
		if c.Name() == "init" {
			opInitRunE := c.RunE
			c.Use = "init [vault]"
			c.Args = cobra.MaximumNArgs(1)
			c.Flags().StringVar(ctx.title, "title", "", "Vault title when initializing a local Markdown vault")
			c.Short = "Initialize a local Markdown vault ([vault] / --vault) or run provider onboarding wizard"
			c.RunE = func(cmd *cobra.Command, args []string) error {
				vaultIntent := len(args) > 0 || cmd.Flags().Changed("vault") || cmd.Root().PersistentFlags().Changed("vault") || cmd.Flags().Changed("title")
				providerMode := cmd.Flags().Changed("mode") || cmd.Flags().Changed("protocol") || cmd.Flags().Changed("id") || cmd.Flags().Changed("key-ref") || cmd.Flags().Changed("base-url")
				if vaultIntent && !providerMode {
					return vaultInitRunE(cmd, args)
				}
				return opInitRunE(cmd, args)
			}
			break
		}
	}
}

func openPinaxDoctorDB(vaultPath string) (*gorm.DB, error) {
	if candidate := resolveSQLiteIndexPath(vaultPath); candidate != "" {
		return sqlitegorm.Open(candidate, sqlitegorm.Options{ReadOnly: true})
	}
	// Fall back to an in-memory SQLite handle so `pinax doctor --json` verifies
	// the pure-Go GORM SQLite engine cleanly even outside a vault directory.
	return sqlitegorm.Open(":memory:", sqlitegorm.Options{})
}

func resolveSQLiteIndexPath(vaultPath string) string {
	candidates := []string{}
	if v := strings.TrimSpace(vaultPath); v != "" && v != "." {
		candidates = append(candidates, filepath.Join(v, ".pinax", "index.sqlite"))
	} else {
		candidates = append(candidates, filepath.Join(".", ".pinax", "index.sqlite"))
	}
	if reg, err := vaultregistry.LoadRegistry(vaultregistry.DefaultPaths()); err == nil && reg.Default != "" {
		if item, ok := reg.Locals[reg.Default]; ok && item.Path != "" {
			candidates = append(candidates, filepath.Join(item.Path, ".pinax", "index.sqlite"))
		}
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p
		}
	}
	return ""
}
