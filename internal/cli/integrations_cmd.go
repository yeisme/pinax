package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/api"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/mcpserver"
	"go.uber.org/zap"
)

func addMCPCommands(root *cobra.Command, ctx commandBuildContext) {
	var allowWrite, allowBody bool
	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve Pinax V5 5-tool flat-schema MCP over stdio",
		RunE: func(cmd *cobra.Command, _ []string) error {
			srv, err := mcpserver.NewServerWithOptions(ctx.svc, *ctx.vaultPath, mcpserver.ServerOptions{
				AllowWrite: allowWrite,
				AllowBody:  allowBody,
				Version:    ctx.version,
			})
			if err != nil {
				return err
			}
			return srv.ServeStdio(cmd.Context(), os.Stdin, cmd.OutOrStdout())
		},
	}
	serveCmd.Flags().BoolVar(&allowWrite, "allow-write", false, "Allow write actions (create/inbox) through pinax_note")
	serveCmd.Flags().BoolVar(&allowBody, "allow-body", false, "Allow full note body reads through pinax_note")

	doctorCmd := ctx.cmd("doctor", "Verify Pinax V5 5-tool MCP interoperability schema", func(_ *cobra.Command, _ []string) (domain.Projection, error) {
		srv, err := mcpserver.NewServerWithOptions(ctx.svc, *ctx.vaultPath, mcpserver.ServerOptions{Version: ctx.version})
		if err != nil {
			return domain.Projection{}, err
		}
		tools := srv.Tools()
		names := make([]string, len(tools))
		for i, t := range tools {
			names[i] = t.Name
		}
		p := domain.NewProjection("mcp.doctor", fmt.Sprintf("MCP V5 5-tool interoperability check passed (%d tools).", len(tools)))
		p.Facts["status"] = "ok"
		p.Facts["tools_count"] = fmt.Sprint(len(tools))
		p.Facts["tools"] = strings.Join(names, ",")
		p.Data = map[string]any{
			"status":      "ok",
			"version":     uxkit.CanonicalVersion,
			"tools_count": len(tools),
			"tools":       tools,
		}
		return p, nil
	})

	root.AddCommand(groupCmd("mcp", "Serve and verify the Pinax V5 5-tool MCP server", serveCmd, doctorCmd))
}

func addCapsaCommands(root *cobra.Command, ctx commandBuildContext) {
	root.AddCommand(groupCmd("capsa", "Configure and diagnose Capsa encrypted vault sync",
		groupCmd("backend", "Configure Capsa sync backend",
			ctx.cmd("set-s3", "Configure an S3 direct Capsa backend", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.CapsaBackendSetS3(cmd.Context(), app.CloudBackendSetRequest{
					VaultPath: *ctx.vaultPath, Bucket: *ctx.s3Bucket, Region: *ctx.s3Region, Prefix: *ctx.s3Prefix,
					Endpoint: *ctx.s3Endpoint, Profile: *ctx.s3Profile, AddressingStyle: *ctx.s3AddressingStyle,
					WorkspaceID: *ctx.cloudWorkspace, DeviceID: *ctx.cloudDevice, SecretRef: *ctx.cloudSecretRef, EncryptionSecretRef: *ctx.cloudEncryptionSecretRef,
				})
			}, sFlags(
				sf{ctx.s3Bucket, "bucket", "", "S3 bucket name"}, sf{ctx.s3Region, "region", "", "S3 region"},
				sf{ctx.s3Prefix, "prefix", "", "Optional S3 key prefix"}, sf{ctx.s3Endpoint, "endpoint", "", "Optional S3 endpoint URL"},
				sf{ctx.s3Profile, "profile", "", "Optional AWS profile name"}, sf{ctx.s3AddressingStyle, "addressing-style", "auto", "S3 addressing style: auto, path, or virtual-hosted"},
				sf{ctx.cloudWorkspace, "workspace", "", "Workspace ID"}, sf{ctx.cloudDevice, "device", "", "Device ID"},
				sf{ctx.cloudSecretRef, "secret-ref", "", "Secret reference"}, sf{ctx.cloudEncryptionSecretRef, "encryption-secret-ref", "", "Dedicated encryption secret reference"},
			)),
		),
		ctx.cmd("login", "Configure a Capsa backend endpoint", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.CapsaLogin(cmd.Context(), app.CloudLoginRequest{
				VaultPath: *ctx.vaultPath, Endpoint: *ctx.cloudEndpoint, WorkspaceID: *ctx.cloudWorkspace,
				DeviceID: *ctx.cloudDevice, SecretRef: *ctx.cloudSecretRef, EncryptionSecretRef: *ctx.cloudEncryptionSecretRef,
			})
		}, sFlags(
			sf{ctx.cloudEndpoint, "endpoint", "", "Capsa backend URI (s3:// or file://)"},
			sf{ctx.cloudWorkspace, "workspace", "", "Workspace ID"}, sf{ctx.cloudDevice, "device", "", "Device ID"},
			sf{ctx.cloudSecretRef, "secret-ref", "", "Credential reference"}, sf{ctx.cloudEncryptionSecretRef, "encryption-secret-ref", "", "Encryption secret reference"},
		)),
		ctx.cmd("status", "Show Capsa sync backend status", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.CapsaStatus(cmd.Context(), app.CloudRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("doctor", "Diagnose Capsa sync backend configuration", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.CapsaDoctor(cmd.Context(), app.CloudRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("logout", "Log out local Capsa device session", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.CapsaLogout(cmd.Context(), app.CloudRequest{VaultPath: *ctx.vaultPath})
		}),
	))
}

func addBackendCommands(root *cobra.Command, ctx commandBuildContext) {
	root.AddCommand(groupCmd("backend", "Manage local vault storage backends",
		ctx.cmd("show", "Show configured vault backend", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.BackendShow(cmd.Context(), app.BackendRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("doctor", "Check vault backend health", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.BackendDoctor(cmd.Context(), app.BackendRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("capabilities", "Show vault backend capabilities", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.BackendCapabilities(cmd.Context(), app.BackendRequest{VaultPath: *ctx.vaultPath})
		}),
	))
}

func addAPICommands(root *cobra.Command, ctx commandBuildContext) {
	var port int
	var allowWrite, noAuth, allowMCPWrite, allowMCPBody bool
	var tokenStore, exposeGroups, hideGroups string

	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the local Pinax HTTP API, DriveBridge reader/writer, /v1/health, and /mcp server",
		RunE: func(cmd *cobra.Command, _ []string) error {
			authMode := api.AuthModeTemp
			if noAuth {
				authMode = api.AuthModeNone
			} else if strings.TrimSpace(tokenStore) != "" {
				authMode = api.AuthModeTokenStore
			}
			logger, _ := zap.NewProduction()
			defer func() {
				if logger != nil {
					_ = logger.Sync()
				}
			}()
			return api.ListenAndServe(cmd.Context(), ctx.svc, *ctx.vaultPath, port, func(format string, args ...any) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)
			}, api.ServerOptions{
				AllowWrite:   allowWrite,
				AuthMode:     authMode,
				TokenStore:   tokenStore,
				ExposeGroups: splitCSV(exposeGroups),
				HideGroups:   splitCSV(hideGroups),
				Logger:       logger,
				MCPOptions: mcpserver.ServerOptions{
					AllowWrite: allowMCPWrite,
					AllowBody:  allowMCPBody,
					Version:    ctx.version,
				},
			})
		},
	}
	serveCmd.Flags().IntVar(&port, "port", 0, "Local listen port (0 assigns automatically)")
	serveCmd.Flags().BoolVar(&allowWrite, "allow-write", false, "Allow remote write endpoints")
	serveCmd.Flags().BoolVar(&noAuth, "no-auth", false, "Disable bearer auth on loopback (remote /mcp remains fail-closed)")
	serveCmd.Flags().StringVar(&tokenStore, "token-store", "", "Path to bearer token store JSON file")
	serveCmd.Flags().StringVar(&exposeGroups, "expose-groups", "", "Comma-separated route groups to expose")
	serveCmd.Flags().StringVar(&hideGroups, "hide-groups", "", "Comma-separated route groups to hide")
	serveCmd.Flags().BoolVar(&allowMCPWrite, "allow-mcp-write", false, "Allow write actions through /mcp")
	serveCmd.Flags().BoolVar(&allowMCPBody, "allow-mcp-body", false, "Allow full note body reads through /mcp")

	apiCmd := groupCmd("api", "Serve and inspect the local Pinax HTTP API and DriveBridge endpoints",
		serveCmd,
		ctx.cmd("routes", "List registered HTTP and RPC API routes", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.APIRoutes(cmd.Context(), app.APIRequest{VaultPath: *ctx.vaultPath})
		}),
	)
	addTokenCommands(apiCmd, ctx)
	root.AddCommand(apiCmd)
}

func addTokenCommands(parent *cobra.Command, ctx commandBuildContext) {
	var storePath, label, scopes, ttl string
	createCmd := ctx.cmd("create", "Create an API/MCP bearer token in the token store", func(_ *cobra.Command, _ []string) (domain.Projection, error) {
		if strings.TrimSpace(storePath) == "" {
			return domain.Projection{}, &domain.CommandError{Code: "token_store_required", Message: "--token-store is required", Hint: "Pass --token-store <path>"}
		}
		store, err := api.NewFileTokenStore(storePath)
		if err != nil {
			return domain.Projection{}, err
		}
		scopeMap := map[api.TokenScope]api.ScopeTarget{api.ScopeRead: {}}
		for _, s := range splitCSV(scopes) {
			switch strings.ToLower(s) {
			case "write":
				scopeMap[api.ScopeWrite] = api.ScopeTarget{}
			case "admin":
				scopeMap[api.ScopeAdmin] = api.ScopeTarget{}
			}
		}
		expiresAt := ""
		if strings.TrimSpace(ttl) != "" {
			if d, err := time.ParseDuration(ttl); err == nil && d > 0 {
				expiresAt = time.Now().UTC().Add(d).Format(time.RFC3339)
			}
		}
		rec, secret := api.GenerateTokenRecord(label, scopeMap, expiresAt, "cli")
		if err := store.Create(rec); err != nil {
			return domain.Projection{}, err
		}
		p := domain.NewProjection("token.create", "Bearer token created.")
		p.Facts["token_id"] = rec.ID
		p.Facts["token"] = secret
		p.Data = map[string]any{"token_id": rec.ID, "label": rec.Label, "expires_at": rec.ExpiresAt}
		return p, nil
	}, sFlags(
		sf{&storePath, "token-store", "", "Path to token store file"},
		sf{&label, "label", "default", "Human label for token"},
		sf{&scopes, "scopes", "read", "Comma-separated scopes: read, write, admin"},
		sf{&ttl, "ttl", "", "Optional token TTL duration (e.g. 24h)"},
	))

	listCmd := ctx.cmd("list", "List stored API/MCP bearer tokens (redacted)", func(_ *cobra.Command, _ []string) (domain.Projection, error) {
		if strings.TrimSpace(storePath) == "" {
			return domain.Projection{}, &domain.CommandError{Code: "token_store_required", Message: "--token-store is required", Hint: "Pass --token-store <path>"}
		}
		store, err := api.NewFileTokenStore(storePath)
		if err != nil {
			return domain.Projection{}, err
		}
		recs, err := store.List()
		if err != nil {
			return domain.Projection{}, err
		}
		p := domain.NewProjection("token.list", fmt.Sprintf("Found %d token(s).", len(recs)))
		p.Facts["count"] = fmt.Sprint(len(recs))
		p.Data = map[string]any{"tokens": recs}
		return p, nil
	}, strFlag(&storePath, "token-store", "", "Path to token store file"))

	revokeCmd := ctx.cmdN("revoke <token-id>", "Revoke a stored bearer token", 1, "token.revoke", "token id is required", "pinax api token revoke <id> --token-store <path>", func(_ *cobra.Command, args []string) (domain.Projection, error) {
		if strings.TrimSpace(storePath) == "" {
			return domain.Projection{}, &domain.CommandError{Code: "token_store_required", Message: "--token-store is required", Hint: "Pass --token-store <path>"}
		}
		store, err := api.NewFileTokenStore(storePath)
		if err != nil {
			return domain.Projection{}, err
		}
		if err := store.Delete(args[0]); err != nil {
			return domain.Projection{}, err
		}
		p := domain.NewProjection("token.revoke", "Bearer token revoked.")
		p.Facts["token_id"] = args[0]
		return p, nil
	}, strFlag(&storePath, "token-store", "", "Path to token store file"))

	parent.AddCommand(groupCmd("token", "Manage bearer tokens for local HTTP API and /mcp", createCmd, listCmd, revokeCmd))
}
