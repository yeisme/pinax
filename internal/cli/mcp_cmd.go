package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/yeisme/agentkit/mcpux"
	"github.com/yeisme/agentkit/selfupdate"
	"github.com/yeisme/pinax/internal/api"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/inputrequests"
	"github.com/yeisme/pinax/internal/mcpserver"
	"github.com/yeisme/pinax/internal/mcpserver/sdkruntime"
)

func addMCPCommands(root *cobra.Command, ctx commandBuildContext) {
	mcpCmd := &cobra.Command{Use: "mcp", Short: "Start or manage the Pinax MCP surface"}
	var inputListen, inputBase string
	var collaboration, allowBody, allowWrite, allowProposals bool
	var useStdio bool
	var httpAddr string
	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the MCP server over stdio (default, read-only) or Streamable HTTP (--http <addr>)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if (allowBody || allowWrite) && !collaboration {
				return errors.New("note permissions require --collaboration")
			}
			if allowWrite && !allowBody {
				return errors.New("--allow-note-write requires --allow-note-body for review")
			}
			if strings.TrimSpace(httpAddr) != "" {
				host, portStr, splitErr := net.SplitHostPort(strings.TrimSpace(httpAddr))
				if splitErr != nil {
					return fmt.Errorf("invalid --http address %q: %w", httpAddr, splitErr)
				}
				if host != "" && host != "127.0.0.1" && host != "localhost" && host != "::1" {
					return fmt.Errorf("mcp serve --http only supports loopback addresses; use pinax api serve for managed auth")
				}
				var port int
				if _, scanErr := fmt.Sscanf(portStr, "%d", &port); scanErr != nil {
					return fmt.Errorf("invalid --http port %q: %w", portStr, scanErr)
				}
				apiOpts := api.ServerOptions{
					AllowWrite: allowWrite,
					AuthMode:   api.AuthModeTemp,
					Manifest:   TransportManifestProjection,
					MCPOptions: mcpserver.ServerOptions{
						NoteProposals: allowProposals,
						Collaboration: collaboration,
						NotePolicy:    app.CollaborationPolicy{AllowBody: allowBody, AllowWrite: allowWrite},
						Manifest:      TransportManifestProjection,
						Diagnostics:   cmd.ErrOrStderr(),
					},
				}
				return api.ListenAndServe(cmd.Context(), ctx.svc, *ctx.vaultPath, port, func(format string, a ...any) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", a...)
				}, apiOpts)
			}
			_ = useStdio
			var input *inputrequests.Service
			if inputListen != "" || inputBase != "" {
				if !cmd.Flags().Changed("input-listen") || inputBase == "" {
					return errors.New("both --input-listen and --input-base-url are required")
				}
				parsed, err := url.Parse(inputBase)
				if err != nil || parsed.Host == "" {
					return errors.New("invalid input base URL")
				}
				service, close, err := inputrequests.Open(*ctx.vaultPath, inputBase, ctx.svc)
				if err != nil {
					return err
				}
				defer close()
				input = service
				listener, err := net.Listen("tcp", inputListen)
				if err != nil {
					return err
				}
				httpServer := &http.Server{Handler: input, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
				go func() { _ = httpServer.Serve(listener) }()
				defer func() {
					shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = httpServer.Shutdown(shutdown)
				}()
			}
			options := mcpserver.ServerOptions{
				NoteProposals: allowProposals,
				Input:         input,
				Manifest:      TransportManifestProjection,
				Diagnostics:   cmd.ErrOrStderr(),
				Collaboration: collaboration,
				NotePolicy:    app.CollaborationPolicy{AllowBody: allowBody, AllowWrite: allowWrite},
			}
			// 默认 runtime 为官方 SDK；legacy 手写实现保留为兼容窗口内的回退路径
			// （pinax-mcp-official-sdk-v1 4.4：真实客户端验收完成后切换默认，
			// 兼容窗口内可用 PINAX_MCP_RUNTIME=legacy 显式回退）。
			switch runtimeName := strings.TrimSpace(os.Getenv("PINAX_MCP_RUNTIME")); runtimeName {
			case sdkruntime.RuntimeName, "":
				return sdkruntime.Serve(cmd.Context(), ctx.svc, *ctx.vaultPath, os.Stdin, cmd.OutOrStdout(), options)
			case "legacy":
				return mcpserver.ServeWithOptions(cmd.Context(), ctx.svc, *ctx.vaultPath, os.Stdin, cmd.OutOrStdout(), options)
			default:
				return fmt.Errorf("unknown PINAX_MCP_RUNTIME %q: want %q or %q", runtimeName, sdkruntime.RuntimeName, "legacy")
			}
		},
	}
	serve.Flags().BoolVar(&useStdio, "stdio", true, "Serve MCP over stdio (default)")
	serve.Flags().StringVar(&httpAddr, "http", "", "Serve Streamable HTTP MCP (/mcp) on a loopback address (e.g. 127.0.0.1:8787)")
	serve.Flags().StringVar(&inputListen, "input-listen", "", "Explicit address for the restricted input HTTP listener")
	serve.Flags().StringVar(&inputBase, "input-base-url", "", "Reachable owner URL for one-time input links")
	serve.Flags().BoolVar(&collaboration, "collaboration", false, "Enable Markdown note interaction tools")
	serve.Flags().BoolVar(&allowBody, "allow-note-body", false, "Allow explicit single-note body reads through collaboration tools")
	serve.Flags().BoolVar(&allowWrite, "allow-note-write", false, "Allow preview-bound daily note writes through collaboration tools")
	serve.Flags().BoolVar(&allowProposals, "allow-note-proposals", false, "Enable experimental proof-bound note proposals; edits still require local owner approval")

	doctorCmd := &cobra.Command{
		Use:   "doctor",
		Short: "Validate MCP tool catalog interoperability, docs resources, and PATH shadows",
		RunE: func(cmd *cobra.Command, args []string) error {
			tools, resources, err := inspectLocalPinaxMCPCatalog(cmd.Context(), ctx.svc)
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "mcp.doctor", "mcp_doctor_failed", err.Error(), "Run pinax docs mcp-guide")
			}
			violations := mcpux.ValidateTools(tools)
			shadows, _ := selfupdate.DetectPathShadows("pinax", os.Getenv("PATH"))
			if shadows == nil {
				shadows = []selfupdate.PathShadow{}
			}
			docsResources := 0
			for _, r := range resources {
				if strings.HasPrefix(r.URI, "pinax://docs/") {
					docsResources++
				}
			}
			interopOK := len(violations) == 0
			p := domain.NewProjection("mcp.doctor", fmt.Sprintf("MCP catalog checked: %d tools, %d resources (%d docs), interop_ok=%t, shadows=%d", len(tools), len(resources), docsResources, interopOK, len(shadows)))
			p.Facts["version"] = ctx.version
			p.Facts["tool_count"] = fmt.Sprint(len(tools))
			p.Facts["resource_count"] = fmt.Sprint(len(resources))
			p.Facts["docs_resources"] = fmt.Sprint(docsResources)
			p.Facts["interop_ok"] = fmt.Sprint(interopOK)
			p.Facts["path_shadows"] = fmt.Sprint(len(shadows))
			p.Data = map[string]any{
				"version":          ctx.version,
				"transports":       []string{"stdio", "streamable_http"},
				"tool_count":       len(tools),
				"resource_count":   len(resources),
				"docs_resources":   docsResources,
				"interop_ok":       interopOK,
				"violations":       violations,
				"path_shadows":     shadows,
				"recommended_next": "pinax mcp install --client claude --mode stdio --dry-run",
			}
			p.Actions = []domain.Action{{Name: "next", Command: "pinax mcp install --client claude --mode stdio --dry-run"}}
			if !interopOK {
				err := &domain.CommandError{Code: "mcp_interop_failed", Message: mcpux.FormatViolations(violations).Error(), Hint: "Run pinax docs mcp-guide"}
				p.Error = err
				p.Status = "failed"
				return ctx.renderProjection(cmd, p, err)
			}
			return ctx.renderProjection(cmd, p, nil)
		},
	}

	capCmd := &cobra.Command{
		Use:   "capabilities",
		Short: "List all Pinax MCP tools, resources, and supported transports",
		RunE: func(cmd *cobra.Command, args []string) error {
			tools, resources, err := inspectLocalPinaxMCPCatalog(cmd.Context(), ctx.svc)
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "mcp.capabilities", "mcp_capabilities_failed", err.Error(), "Run pinax docs mcp-guide")
			}
			toolNames := make([]string, 0, len(tools))
			for _, t := range tools {
				toolNames = append(toolNames, t.Name)
			}
			resURIs := make([]string, 0, len(resources))
			for _, r := range resources {
				resURIs = append(resURIs, r.URI)
			}
			p := domain.NewProjection("mcp.capabilities", fmt.Sprintf("Pinax MCP exposes %d tools and %d resources", len(tools), len(resources)))
			p.Facts["version"] = ctx.version
			p.Facts["tools"] = fmt.Sprint(len(tools))
			p.Facts["resources"] = fmt.Sprint(len(resources))
			p.Data = map[string]any{
				"version":    ctx.version,
				"transports": []string{"stdio", "streamable_http"},
				"tools":      toolNames,
				"resources":  resURIs,
			}
			return ctx.renderProjection(cmd, p, nil)
		},
	}

	var (
		installClient    string
		installMode      string
		installEndpoint  string
		installTokenEnv  string
		installTokenFile string
		installTarget    string
		installDryRun    bool
		installWrite     bool
	)
	installCmd := &cobra.Command{
		Use:   "install",
		Short: "Generate or write secret-free MCP client configuration (claude|codex|cursor|antigravity)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(installClient) == "" {
				return renderCommandError(cmd, ctx.outputMode(), "mcp.install", "invalid_args", "--client is required (claude|codex|cursor|antigravity)", "pinax mcp install --client claude --mode stdio --dry-run")
			}
			mode := mcpux.Mode(installMode)
			if mode == "" {
				mode = mcpux.ModeStdio
			}
			endpoint := strings.TrimSpace(installEndpoint)
			if mode == mcpux.ModeHTTP && endpoint == "" {
				endpoint = "http://127.0.0.1:8787/mcp"
			}
			opts := mcpux.InstallOptions{
				ServerName:  "pinax",
				Command:     "pinax",
				Args:        []string{"mcp", "serve"},
				Endpoint:    endpoint,
				TokenEnvVar: installTokenEnv,
				TokenFile:   installTokenFile,
				TargetPath:  installTarget,
			}
			if mode == mcpux.ModeGateway {
				opts.ServerName = ""
			}
			cfg, err := mcpux.BuildClientConfig(mcpux.Client(installClient), mode, opts)
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "mcp.install", "mcp_install_failed", err.Error(), "Run pinax docs mcp-guide")
			}
			doWrite := installWrite && !installDryRun
			res, err := mcpux.ApplyClientConfig(cfg, mcpux.ApplyOptions{
				TargetPath: installTarget,
				Write:      doWrite,
			})
			if err != nil {
				return renderCommandError(cmd, ctx.outputMode(), "mcp.install", "mcp_install_failed", err.Error(), "Run pinax docs mcp-guide")
			}
			// SECURITY: Emit ONLY the secret-free cfg.Snippet + safe metadata.
			// NEVER include res.Preview (which contains the entire merged host config
			// and may echo unrelated user credentials from ~/.codex/config.toml etc.).
			applyMeta := map[string]any{
				"target_path": res.TargetPath,
				"dry_run":     res.DryRun,
				"changed":     res.Changed,
				"format":      res.Format,
			}
			if res.BackupPath != "" {
				applyMeta["backup_path"] = res.BackupPath
			}
			action := "dry-run preview"
			if !res.DryRun {
				action = "written"
			}
			summary := fmt.Sprintf("pinax mcp install (%s, %s, %s) -> %s\n\n%s", cfg.Client, cfg.Mode, action, res.TargetPath, cfg.Snippet)
			if len(cfg.CLICommands) > 0 {
				summary += "\n\nCLI alternative:\n  " + strings.Join(cfg.CLICommands, "\n  ")
			}
			if len(cfg.Notes) > 0 {
				summary += "\n\nNotes:\n- " + strings.Join(cfg.Notes, "\n- ")
			}
			p := domain.NewProjection("mcp.install", summary)
			p.Facts["client"] = string(cfg.Client)
			p.Facts["mode"] = string(cfg.Mode)
			p.Facts["dry_run"] = fmt.Sprint(res.DryRun)
			p.Facts["changed"] = fmt.Sprint(res.Changed)
			p.Facts["target_path"] = res.TargetPath
			if res.BackupPath != "" {
				p.Facts["backup_path"] = res.BackupPath
			}
			p.Data = map[string]any{
				"config": map[string]any{
					"client":       cfg.Client,
					"mode":         cfg.Mode,
					"format":       cfg.Format,
					"target_path":  cfg.TargetPath,
					"snippet":      cfg.Snippet,
					"cli_commands": cfg.CLICommands,
					"notes":        cfg.Notes,
				},
				"apply": applyMeta,
			}
			return ctx.renderProjection(cmd, p, nil)
		},
	}
	installCmd.Flags().StringVar(&installClient, "client", "", "Target MCP host: claude|codex|cursor|antigravity")
	installCmd.Flags().StringVar(&installMode, "mode", "stdio", "Transport mode: stdio|http|gateway")
	installCmd.Flags().StringVar(&installEndpoint, "endpoint", "", "Streamable HTTP MCP endpoint URL (http/gateway modes)")
	installCmd.Flags().StringVar(&installTokenEnv, "token-env", "", "Environment variable NAME holding bearer token (never a plaintext secret)")
	installCmd.Flags().StringVar(&installTokenFile, "token-file", "", "Path to owner-only (0600) token file")
	installCmd.Flags().StringVar(&installTarget, "target", "", "Override target client configuration file path")
	installCmd.Flags().BoolVar(&installDryRun, "dry-run", false, "Preview snippet without writing (default when --write is omitted)")
	installCmd.Flags().BoolVar(&installWrite, "write", false, "Atomically write merged configuration with backup")

	mcpCmd.AddCommand(serve, doctorCmd, capCmd, installCmd)
	root.AddCommand(mcpCmd)
}

func inspectLocalPinaxMCPCatalog(ctx context.Context, svc *app.Service) ([]*mcp.Tool, []*mcp.Resource, error) {
	if svc == nil {
		svc = app.NewService()
	}
	tmpVault, err := os.MkdirTemp("", "pinax-mcp-inspect-*")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(tmpVault) }()

	server := sdkruntime.New(svc, tmpVault, mcpserver.ServerOptions{
		Manifest: TransportManifestProjection,
	})
	ct, st := mcp.NewInMemoryTransports()
	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	srvDone := make(chan error, 1)
	go func() { srvDone <- server.Run(srvCtx, st) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "pinax-mcp-doctor", Version: "dev"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		cancel()
		<-srvDone
		return nil, nil, err
	}
	defer func() {
		_ = sess.Close()
		cancel()
		<-srvDone
	}()

	tRes, err := sess.ListTools(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	rRes, err := sess.ListResources(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	return tRes.Tools, rRes.Resources, nil
}
