package mcpux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Client identifies a supported MCP host configuration format.
type Client string

const (
	ClientClaude      Client = "claude"
	ClientCodex       Client = "codex"
	ClientCursor      Client = "cursor"
	ClientAntigravity Client = "antigravity"
)

// Mode identifies how the MCP client connects to the server.
type Mode string

const (
	ModeStdio   Mode = "stdio"
	ModeHTTP    Mode = "http"
	ModeGateway Mode = "gateway"
)

const (
	// DefaultGatewayServerName is the canonical server key for gateway mode.
	DefaultGatewayServerName = "yeisme-gateway"
	// DefaultGatewayEndpoint is the canonical local personal MCP Gateway endpoint.
	DefaultGatewayEndpoint = "http://127.0.0.1:18800/mcp"
	// DefaultGatewayTokenEnvVar is the canonical bearer token env var name for gateway mode.
	DefaultGatewayTokenEnvVar = "MCP_GATEWAY_TOKEN"
)

var (
	// ErrUnsupportedClient is returned when an unknown MCP client is requested.
	ErrUnsupportedClient = errors.New("mcpux: unsupported client")
	// ErrUnsupportedMode is returned when an unknown transport mode is requested.
	ErrUnsupportedMode = errors.New("mcpux: unsupported mode")
	// ErrPlaintextSecret is returned whenever raw secret material is supplied instead of an env var or 0600 file ref.
	ErrPlaintextSecret = errors.New("mcpux: plaintext secret refused (use an env var name or a 0600 token file path)")
	// ErrInsecureTokenFile is returned when an existing token file has group or world permissions.
	ErrInsecureTokenFile = errors.New("mcpux: token file requires owner-only permissions (0600)")
)

var (
	envVarNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	serverNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	tomlBareKey  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	envRefExact  = regexp.MustCompile(`^\$\{(?:env:)?[A-Z][A-Z0-9_]{1,63}\}$`)
	bearerEnvRef = regexp.MustCompile(`^Bearer\s+\$\{(?:env:)?[A-Z][A-Z0-9_]{1,63}\}$`)
	jwtPatternRe = regexp.MustCompile(`^eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}$`)

	knownSecretPrefixes = []string{
		"sk-",
		"sk_live_",
		"sk_test_",
		"rk_live_",
		"ghp_",
		"gho_",
		"ghu_",
		"ghs_",
		"github_pat_",
		"xoxb-",
		"xoxp-",
		"xoxa-",
		"AIza",
		"AKIA",
		"ASIA",
		"-----BEGIN ",
		"Bearer ",
		"bearer ",
		"Basic ",
	}

	sensitiveHeaderNames = map[string]struct{}{
		"authorization":       {},
		"proxy-authorization": {},
		"x-api-key":           {},
		"api-key":             {},
		"x-auth-token":        {},
		"x-access-token":      {},
		"cookie":              {},
	}

	sensitiveFlagNames = map[string]struct{}{
		"--token":        {},
		"--bearer":       {},
		"--bearer-token": {},
		"--api-key":      {},
		"--apikey":       {},
		"--secret":       {},
		"--password":     {},
		"--access-key":   {},
		"--auth-token":   {},
	}

	sensitiveQueryParams = map[string]struct{}{
		"token":        {},
		"access_token": {},
		"api_key":      {},
		"apikey":       {},
		"key":          {},
		"secret":       {},
		"password":     {},
		"auth":         {},
	}
)

// InstallOptions configures BuildClientConfig.
type InstallOptions struct {
	// ServerName is the entry key inside mcpServers / [mcp_servers.<name>].
	// Defaults to DefaultGatewayServerName in gateway mode.
	ServerName string

	// Command is the executable name or path for stdio mode (defaults to ServerName).
	Command string

	// Args overrides stdio arguments (defaults to ["mcp", "serve", "--stdio"]).
	Args []string

	// Endpoint is the Streamable HTTP URL for http or gateway mode.
	// In gateway mode, defaults to DefaultGatewayEndpoint when omitted.
	Endpoint string

	// TokenEnvVar is the environment variable NAME (e.g. "ANATOMIA_TOKEN"), NEVER the secret value.
	TokenEnvVar string

	// TokenFile is the path to an owner-only (0600) token file. Its contents are never read or embedded.
	TokenFile string

	// TokenFileEnv, when set in stdio mode, passes TokenFile via this env var name instead of CLI args.
	TokenFileEnv string

	// TokenFileFlag customizes the CLI flag used to pass TokenFile in stdio mode (default "--token-file").
	TokenFileFlag string

	// DisableAuth omits the default gateway token env var in gateway mode (e.g. unauthenticated loopback).
	DisableAuth bool

	// ExtraEnv adds non-secret environment variables in stdio mode. Secret literals are rejected.
	ExtraEnv map[string]string

	// Headers adds non-secret HTTP headers in http/gateway mode. Literal auth headers are rejected.
	Headers map[string]string

	// TargetPath overrides the default client configuration file path.
	TargetPath string

	// RequireExistingTokenFile fails if TokenFile does not exist on disk during BuildClientConfig.
	// Even when false, if TokenFile already exists its mode must be 0600/0400.
	RequireExistingTokenFile bool
}

// ClientConfig is the secret-free, client-ready MCP configuration returned by BuildClientConfig.
type ClientConfig struct {
	Client      Client         `json:"client"`
	Mode        Mode           `json:"mode"`
	ServerName  string         `json:"server_name"`
	Format      string         `json:"format"`      // "json" or "toml"
	TargetPath  string         `json:"target_path"` // recommended config file path
	Snippet     string         `json:"snippet"`     // formatted JSON or TOML snippet
	Config      map[string]any `json:"config"`      // structured entry representation
	CLICommands []string       `json:"cli_commands,omitempty"`
	Notes       []string       `json:"notes,omitempty"`
}

// ApplyOptions controls ApplyClientConfig preview and write behavior.
type ApplyOptions struct {
	// TargetPath overrides cfg.TargetPath.
	TargetPath string
	// Write must be explicitly set to true to write to disk. When false (default),
	// ApplyClientConfig runs in safe --dry-run preview mode without modifying any files.
	Write bool
	// BackupTimestamp overrides the backup suffix timestamp for deterministic testing.
	BackupTimestamp time.Time
}

// ApplyResult describes the outcome of ApplyClientConfig (either dry-run preview or atomic write).
type ApplyResult struct {
	TargetPath string `json:"target_path"`
	BackupPath string `json:"backup_path,omitempty"`
	DryRun     bool   `json:"dry_run"`
	Changed    bool   `json:"changed"`
	Format     string `json:"format"`
	Preview    string `json:"preview"`
}

// NormalizeClient parses and normalizes a client identifier (claude|codex|cursor|antigravity).
func NormalizeClient(raw Client) (Client, error) {
	switch strings.ToLower(strings.TrimSpace(string(raw))) {
	case "claude", "claude-code":
		return ClientClaude, nil
	case "codex":
		return ClientCodex, nil
	case "cursor":
		return ClientCursor, nil
	case "antigravity", "agy":
		return ClientAntigravity, nil
	default:
		return "", fmt.Errorf("%w %q (supported: claude, codex, cursor, antigravity)", ErrUnsupportedClient, raw)
	}
}

// NormalizeMode parses and normalizes a transport mode (stdio|http|gateway).
func NormalizeMode(raw Mode) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(string(raw))) {
	case "stdio":
		return ModeStdio, nil
	case "http", "streamable-http":
		return ModeHTTP, nil
	case "gateway":
		return ModeGateway, nil
	default:
		return "", fmt.Errorf("%w %q (supported: stdio, http, gateway)", ErrUnsupportedMode, raw)
	}
}

// DefaultClientConfigPath returns the standard user-level configuration file path for client.
func DefaultClientConfigPath(client Client) string {
	norm, err := NormalizeClient(client)
	if err != nil {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = "~"
	}
	switch norm {
	case ClientClaude:
		return filepath.Join(home, ".claude.json")
	case ClientCodex:
		return filepath.Join(home, ".codex", "config.toml")
	case ClientCursor:
		return filepath.Join(home, ".cursor", "mcp.json")
	case ClientAntigravity:
		return filepath.Join(home, ".gemini", "config", "mcp_config.json")
	default:
		return ""
	}
}

// BuildClientConfig generates a secret-free MCP client configuration for the requested
// client (claude|codex|cursor|antigravity) and mode (stdio|http|gateway).
//
// Any raw secret literal supplied in options is strictly rejected in favor of an environment
// variable name (TokenEnvVar) or an owner-only 0600 file path (TokenFile).
func BuildClientConfig(client Client, mode Mode, opts InstallOptions) (ClientConfig, error) {
	normClient, err := NormalizeClient(client)
	if err != nil {
		return ClientConfig{}, err
	}
	normMode, err := NormalizeMode(mode)
	if err != nil {
		return ClientConfig{}, err
	}

	serverName := strings.TrimSpace(opts.ServerName)
	if serverName == "" {
		if normMode == ModeGateway {
			serverName = DefaultGatewayServerName
		} else {
			serverName = strings.TrimSpace(filepath.Base(strings.TrimSpace(opts.Command)))
			if serverName == "." || serverName == string(filepath.Separator) {
				serverName = ""
			}
		}
	}
	if serverName == "" {
		return ClientConfig{}, fmt.Errorf("mcpux: server_name is required")
	}
	if !serverNameRe.MatchString(serverName) {
		return ClientConfig{}, fmt.Errorf("mcpux: invalid server_name %q (must match %s)", serverName, serverNameRe.String())
	}

	var notes []string

	tokenEnv := strings.TrimSpace(opts.TokenEnvVar)
	if tokenEnv != "" {
		if err := validateEnvVarName("token_env_var", tokenEnv); err != nil {
			return ClientConfig{}, err
		}
	}

	tokenFile := strings.TrimSpace(opts.TokenFile)
	if tokenFile != "" {
		fileNote, err := validateTokenFile(tokenFile, opts.RequireExistingTokenFile)
		if err != nil {
			return ClientConfig{}, err
		}
		if fileNote != "" {
			notes = append(notes, fileNote)
		}
	}

	if err := validateExtraEnv(opts.ExtraEnv); err != nil {
		return ClientConfig{}, err
	}
	if err := validateHeaders(opts.Headers); err != nil {
		return ClientConfig{}, err
	}
	if err := validateArgs(opts.Args); err != nil {
		return ClientConfig{}, err
	}

	targetPath := strings.TrimSpace(opts.TargetPath)
	if targetPath == "" {
		targetPath = DefaultClientConfigPath(normClient)
	}

	switch normMode {
	case ModeStdio:
		return buildStdioConfig(normClient, serverName, targetPath, tokenEnv, tokenFile, notes, opts)
	case ModeHTTP, ModeGateway:
		return buildRemoteConfig(normClient, normMode, serverName, targetPath, tokenEnv, tokenFile, notes, opts)
	default:
		return ClientConfig{}, fmt.Errorf("%w %q", ErrUnsupportedMode, mode)
	}
}

func buildStdioConfig(client Client, serverName, targetPath, tokenEnv, tokenFile string, notes []string, opts InstallOptions) (ClientConfig, error) {
	command := strings.TrimSpace(opts.Command)
	if command == "" {
		command = serverName
	}
	if looksLikeSecretLiteral(command) {
		return ClientConfig{}, fmt.Errorf("%w: command contains secret-like value", ErrPlaintextSecret)
	}

	var args []string
	if len(opts.Args) > 0 {
		args = append([]string(nil), opts.Args...)
	} else {
		args = []string{"mcp", "serve", "--stdio"}
	}

	envMap := make(map[string]string)
	for k, v := range opts.ExtraEnv {
		envMap[k] = v
	}

	if tokenFile != "" {
		if tfEnv := strings.TrimSpace(opts.TokenFileEnv); tfEnv != "" {
			if err := validateEnvVarName("token_file_env", tfEnv); err != nil {
				return ClientConfig{}, err
			}
			envMap[tfEnv] = tokenFile
		} else {
			flagName := strings.TrimSpace(opts.TokenFileFlag)
			if flagName == "" {
				flagName = "--token-file"
			}
			if !strings.HasPrefix(flagName, "-") || looksLikeSecretLiteral(flagName) {
				return ClientConfig{}, fmt.Errorf("mcpux: invalid token_file_flag %q", flagName)
			}
			args = append(args, flagName, tokenFile)
		}
	}

	if tokenEnv != "" {
		notes = append(notes, fmt.Sprintf("Export %s in your shell or client environment before launching %s; do not place token values in config files.", tokenEnv, serverName))
	}

	entry := map[string]any{
		"command": command,
		"args":    args,
	}
	if client == ClientClaude {
		entry["type"] = "stdio"
	}
	if len(envMap) > 0 {
		entry["env"] = envMap
	}

	var (
		format   string
		cfgObj   map[string]any
		snippet  string
		cliCmds  []string
		buildErr error
	)

	if client == ClientCodex {
		format = "toml"
		cfgObj = map[string]any{
			"mcp_servers": map[string]any{
				serverName: entry,
			},
		}
		snippet = renderCodexStdioTOML(serverName, command, args, envMap)
		cmdParts := append([]string{"codex", "mcp", "add", serverName, "--", command}, args...)
		cliCmds = []string{strings.Join(cmdParts, " ")}
	} else {
		format = "json"
		cfgObj = map[string]any{
			"mcpServers": map[string]any{
				serverName: entry,
			},
		}
		snippet, buildErr = marshalPrettyJSON(cfgObj)
		if buildErr != nil {
			return ClientConfig{}, buildErr
		}
		if client == ClientClaude {
			cmdParts := append([]string{"claude", "mcp", "add", "--transport", "stdio", serverName, "--", command}, args...)
			cliCmds = []string{strings.Join(cmdParts, " ")}
		}
	}

	if err := auditRenderedText(snippet); err != nil {
		return ClientConfig{}, err
	}

	return ClientConfig{
		Client:      client,
		Mode:        ModeStdio,
		ServerName:  serverName,
		Format:      format,
		TargetPath:  targetPath,
		Snippet:     snippet,
		Config:      cfgObj,
		CLICommands: cliCmds,
		Notes:       notes,
	}, nil
}

func buildRemoteConfig(client Client, mode Mode, serverName, targetPath, tokenEnv, tokenFile string, notes []string, opts InstallOptions) (ClientConfig, error) {
	rawEndpoint := strings.TrimSpace(opts.Endpoint)
	if rawEndpoint == "" && mode == ModeGateway {
		rawEndpoint = DefaultGatewayEndpoint
	}
	endpoint, err := normalizeMCPEndpoint(rawEndpoint)
	if err != nil {
		return ClientConfig{}, err
	}

	if mode == ModeGateway && tokenEnv == "" && !opts.DisableAuth {
		tokenEnv = DefaultGatewayTokenEnvVar
	}
	if tokenEnv == "" && tokenFile != "" {
		tokenEnv = deriveEnvVarName(serverName)
	}
	if tokenFile != "" && tokenEnv != "" {
		notes = append(notes, fmt.Sprintf("Load the 0600 token file into the client environment without storing plaintext in config: export %s=\"$(tr -d '\\r\\n' < %s)\"", tokenEnv, tokenFile))
	} else if tokenEnv != "" {
		notes = append(notes, fmt.Sprintf("Keep %s in your client environment; never embed literal bearer tokens in config files.", tokenEnv))
	}
	if mode == ModeGateway {
		notes = append(notes, "Gateway mode routes through the unified Streamable HTTP MCP Gateway endpoint.")
	}

	headers := make(map[string]string, len(opts.Headers)+1)
	for k, v := range opts.Headers {
		headers[k] = v
	}

	var (
		format   string
		cfgObj   map[string]any
		snippet  string
		cliCmds  []string
		buildErr error
	)

	switch client {
	case ClientCodex:
		format = "toml"
		entry := map[string]any{
			"url": endpoint,
		}
		if tokenEnv != "" {
			entry["bearer_token_env_var"] = tokenEnv
		}
		if len(headers) > 0 {
			entry["http_headers"] = headers
		}
		cfgObj = map[string]any{
			"mcp_servers": map[string]any{
				serverName: entry,
			},
		}
		snippet = renderCodexRemoteTOML(serverName, endpoint, tokenEnv, headers)
		if tokenEnv != "" {
			cliCmds = []string{fmt.Sprintf("codex mcp add %s --url %s --bearer-token-env-var %s", serverName, endpoint, tokenEnv)}
		} else {
			cliCmds = []string{fmt.Sprintf("codex mcp add %s --url %s", serverName, endpoint)}
		}

	case ClientClaude:
		format = "json"
		if tokenEnv != "" {
			headers["Authorization"] = fmt.Sprintf("Bearer ${%s}", tokenEnv)
		}
		entry := map[string]any{
			"type": "http",
			"url":  endpoint,
		}
		if len(headers) > 0 {
			entry["headers"] = headers
		}
		cfgObj = map[string]any{
			"mcpServers": map[string]any{
				serverName: entry,
			},
		}
		snippet, buildErr = marshalPrettyJSON(cfgObj)
		if buildErr != nil {
			return ClientConfig{}, buildErr
		}
		if tokenEnv != "" {
			cliCmds = []string{fmt.Sprintf("claude mcp add --transport http %s %s --header 'Authorization: Bearer ${%s}'", serverName, endpoint, tokenEnv)}
		} else {
			cliCmds = []string{fmt.Sprintf("claude mcp add --transport http %s %s", serverName, endpoint)}
		}

	case ClientCursor:
		format = "json"
		if tokenEnv != "" {
			headers["Authorization"] = fmt.Sprintf("Bearer ${env:%s}", tokenEnv)
		}
		entry := map[string]any{
			"url": endpoint,
		}
		if len(headers) > 0 {
			entry["headers"] = headers
		}
		cfgObj = map[string]any{
			"mcpServers": map[string]any{
				serverName: entry,
			},
		}
		snippet, buildErr = marshalPrettyJSON(cfgObj)
		if buildErr != nil {
			return ClientConfig{}, buildErr
		}

	case ClientAntigravity:
		format = "json"
		if tokenEnv != "" {
			headers["Authorization"] = fmt.Sprintf("Bearer ${%s}", tokenEnv)
		}
		entry := map[string]any{
			"url": endpoint,
		}
		if len(headers) > 0 {
			entry["headers"] = headers
		}
		cfgObj = map[string]any{
			"mcpServers": map[string]any{
				serverName: entry,
			},
		}
		snippet, buildErr = marshalPrettyJSON(cfgObj)
		if buildErr != nil {
			return ClientConfig{}, buildErr
		}
	}

	if err := auditRenderedText(snippet); err != nil {
		return ClientConfig{}, err
	}

	return ClientConfig{
		Client:      client,
		Mode:        mode,
		ServerName:  serverName,
		Format:      format,
		TargetPath:  targetPath,
		Snippet:     snippet,
		Config:      cfgObj,
		CLICommands: cliCmds,
		Notes:       notes,
	}, nil
}

// ApplyClientConfig merges cfg into the target client configuration file.
//
// By default (opts.Write == false), it runs in safe --dry-run mode and returns the exact
// merged Preview without touching the filesystem. When opts.Write == true and the content
// changes, it first writes an owner-only backup of any existing file before atomically
// replacing the target via temp-file + fsync + rename.
func ApplyClientConfig(cfg ClientConfig, opts ApplyOptions) (*ApplyResult, error) {
	if strings.TrimSpace(cfg.ServerName) == "" || !serverNameRe.MatchString(cfg.ServerName) {
		return nil, fmt.Errorf("mcpux: invalid server_name %q in ClientConfig", cfg.ServerName)
	}
	if err := auditRenderedText(cfg.Snippet); err != nil {
		return nil, err
	}

	target := strings.TrimSpace(opts.TargetPath)
	if target == "" {
		target = strings.TrimSpace(cfg.TargetPath)
	}
	if target == "" {
		return nil, fmt.Errorf("mcpux: target_path is required")
	}

	var existing []byte
	var existingMode os.FileMode = 0o600
	fileExists := false

	if info, err := os.Stat(target); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("mcpux: target path %q is not a regular file", target)
		}
		existingMode = info.Mode().Perm()
		existing, err = os.ReadFile(target)
		if err != nil {
			return nil, fmt.Errorf("mcpux: read existing config %q: %w", target, err)
		}
		fileExists = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("mcpux: stat target config %q: %w", target, err)
	}

	var merged string
	var err error
	switch cfg.Format {
	case "json":
		merged, err = mergeJSONConfig(existing, cfg)
	case "toml":
		merged, err = mergeCodexTOMLConfig(string(existing), cfg)
	default:
		return nil, fmt.Errorf("mcpux: unsupported config format %q", cfg.Format)
	}
	if err != nil {
		return nil, err
	}

	changed := !fileExists || string(existing) != merged
	res := &ApplyResult{
		TargetPath: target,
		DryRun:     !opts.Write,
		Changed:    changed,
		Format:     cfg.Format,
		Preview:    merged,
	}
	if !opts.Write || !changed {
		return res, nil
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("mcpux: create config directory %q: %w", dir, err)
	}

	if fileExists {
		ts := opts.BackupTimestamp
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		backupPath, err := writeBackupFile(target, existing, ts)
		if err != nil {
			return nil, err
		}
		res.BackupPath = backupPath
	}

	if err := atomicWriteFile(target, []byte(merged), existingMode); err != nil {
		return nil, err
	}
	return res, nil
}

func mergeJSONConfig(existing []byte, cfg ClientConfig) (string, error) {
	root := make(map[string]any)
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, &root); err != nil {
			return "", fmt.Errorf("mcpux: existing JSON config is invalid (refusing to overwrite): %w", err)
		}
	}

	var servers map[string]any
	if rawServers, ok := root["mcpServers"]; ok && rawServers != nil {
		existingMap, ok := rawServers.(map[string]any)
		if !ok {
			return "", fmt.Errorf("mcpux: existing mcpServers field is not a JSON object")
		}
		servers = existingMap
	} else {
		servers = make(map[string]any)
	}

	entry, err := extractServerEntry(cfg, "mcpServers")
	if err != nil {
		return "", err
	}
	entryJSON, err := marshalPrettyJSON(entry)
	if err != nil {
		return "", err
	}
	if err := auditRenderedText(entryJSON); err != nil {
		return "", err
	}
	servers[cfg.ServerName] = entry
	root["mcpServers"] = servers

	return marshalPrettyJSON(root)
}

func extractServerEntry(cfg ClientConfig, topKey string) (any, error) {
	if cfg.Config != nil {
		if m, ok := cfg.Config[topKey].(map[string]any); ok {
			if entry, exists := m[cfg.ServerName]; exists {
				return entry, nil
			}
		}
	}
	// Fallback: parse cfg.Snippet.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(cfg.Snippet), &parsed); err != nil {
		return nil, fmt.Errorf("mcpux: invalid JSON snippet: %w", err)
	}
	m, ok := parsed[topKey].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("mcpux: snippet missing %q object", topKey)
	}
	entry, exists := m[cfg.ServerName]
	if !exists {
		return nil, fmt.Errorf("mcpux: snippet missing server %q", cfg.ServerName)
	}
	return entry, nil
}

func mergeCodexTOMLConfig(existing string, cfg ClientConfig) (string, error) {
	snippet := strings.TrimSpace(cfg.Snippet)
	if snippet == "" {
		return "", fmt.Errorf("mcpux: empty TOML snippet")
	}
	if strings.TrimSpace(existing) == "" {
		return snippet + "\n", nil
	}

	lines := strings.Split(strings.ReplaceAll(existing, "\r\n", "\n"), "\n")
	// Drop single trailing empty split element so line joining doesn't duplicate blank lines.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var out []string
	skipping := false
	inserted := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if isTOMLSectionHeader(trimmed) {
			if matchesCodexServerSection(trimmed, cfg.ServerName) {
				if !inserted {
					if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
						out = append(out, "")
					}
					out = append(out, snippet)
					inserted = true
				}
				skipping = true
				continue
			}
			if skipping {
				skipping = false
				if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
					out = append(out, "")
				}
			}
		}
		if skipping {
			continue
		}
		out = append(out, line)
	}

	if !inserted {
		for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
			out = out[:len(out)-1]
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, snippet)
	}

	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n", nil
}

func isTOMLSectionHeader(trimmed string) bool {
	return strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")
}

func matchesCodexServerSection(header, serverName string) bool {
	// Strip outer [ ... ] (or [[ ... ]]).
	inner := strings.TrimSpace(header)
	if strings.HasPrefix(inner, "[[") && strings.HasSuffix(inner, "]]") {
		inner = strings.TrimSpace(inner[2 : len(inner)-2])
	} else if strings.HasPrefix(inner, "[") && strings.HasSuffix(inner, "]") {
		inner = strings.TrimSpace(inner[1 : len(inner)-1])
	} else {
		return false
	}

	barePrefix := "mcp_servers." + serverName
	quotedPrefix := "mcp_servers." + strconv.Quote(serverName)
	for _, pref := range []string{barePrefix, quotedPrefix} {
		if inner == pref || strings.HasPrefix(inner, pref+".") {
			return true
		}
	}
	return false
}

func renderCodexStdioTOML(serverName, command string, args []string, env map[string]string) string {
	key := formatTOMLKey(serverName)
	var b strings.Builder
	fmt.Fprintf(&b, "[mcp_servers.%s]\n", key)
	fmt.Fprintf(&b, "command = %s\n", strconv.Quote(command))
	if len(args) > 0 {
		quotedArgs := make([]string, len(args))
		for i, a := range args {
			quotedArgs[i] = strconv.Quote(a)
		}
		fmt.Fprintf(&b, "args = [%s]\n", strings.Join(quotedArgs, ", "))
	}
	if len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintf(&b, "\n[mcp_servers.%s.env]\n", key)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s = %s\n", formatTOMLKey(k), strconv.Quote(env[k]))
		}
	}
	return b.String()
}

func renderCodexRemoteTOML(serverName, endpoint, tokenEnv string, headers map[string]string) string {
	key := formatTOMLKey(serverName)
	var b strings.Builder
	fmt.Fprintf(&b, "[mcp_servers.%s]\n", key)
	fmt.Fprintf(&b, "url = %s\n", strconv.Quote(endpoint))
	if tokenEnv != "" {
		fmt.Fprintf(&b, "bearer_token_env_var = %s\n", strconv.Quote(tokenEnv))
	}
	if len(headers) > 0 {
		keys := make([]string, 0, len(headers))
		for k := range headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintf(&b, "\n[mcp_servers.%s.http_headers]\n", key)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s = %s\n", formatTOMLKey(k), strconv.Quote(headers[k]))
		}
	}
	return b.String()
}

func formatTOMLKey(k string) string {
	if tomlBareKey.MatchString(k) {
		return k
	}
	return strconv.Quote(k)
}

func marshalPrettyJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func writeBackupFile(target string, data []byte, ts time.Time) (string, error) {
	base := fmt.Sprintf("%s.bak-%s", target, ts.UTC().Format("20060102-150405"))
	for i := 0; i < 100; i++ {
		cand := base
		if i > 0 {
			cand = fmt.Sprintf("%s-%d", base, i)
		}
		f, err := os.OpenFile(cand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", fmt.Errorf("mcpux: create backup file %q: %w", cand, err)
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			_ = os.Remove(cand)
			return "", fmt.Errorf("mcpux: write backup file %q: %w", cand, err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			_ = os.Remove(cand)
			return "", fmt.Errorf("mcpux: sync backup file %q: %w", cand, err)
		}
		if err := f.Close(); err != nil {
			return "", fmt.Errorf("mcpux: close backup file %q: %w", cand, err)
		}
		return cand, nil
	}
	return "", fmt.Errorf("mcpux: unable to allocate unique backup path for %q", target)
}

func atomicWriteFile(target string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".mcpux-config-*.tmp")
	if err != nil {
		return fmt.Errorf("mcpux: create temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("mcpux: chmod temp config file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("mcpux: write temp config file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("mcpux: sync temp config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("mcpux: close temp config file: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("mcpux: atomically replace %q: %w", target, err)
	}
	cleanup = false
	return nil
}

// --- Secret-Safety Validators ---

func validateEnvVarName(field, val string) error {
	if looksLikeSecretLiteral(val) {
		return fmt.Errorf("%w: %s must be an environment variable name (e.g. MY_APP_TOKEN), not a secret literal", ErrPlaintextSecret, field)
	}
	if !envVarNameRe.MatchString(val) {
		return fmt.Errorf("%w: %s %q is not a valid env var name matching %s", ErrPlaintextSecret, field, val, envVarNameRe.String())
	}
	return nil
}

func validateTokenFile(path string, requireExisting bool) (string, error) {
	if strings.ContainsAny(path, "\r\n") || looksLikeSecretLiteral(path) {
		return "", fmt.Errorf("%w: token_file must be a 0600 file path, not a raw secret value", ErrPlaintextSecret)
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if requireExisting {
				return "", fmt.Errorf("mcpux: token file %q does not exist", path)
			}
			return fmt.Sprintf("Ensure %s is created with owner-only permissions (chmod 600 %s) before use.", path, path), nil
		}
		return "", fmt.Errorf("mcpux: stat token file %q: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%w: %s has mode %04o (run chmod 600 %s)", ErrInsecureTokenFile, path, info.Mode().Perm(), path)
	}
	return "", nil
}

func validateExtraEnv(env map[string]string) error {
	for k, v := range env {
		key := strings.TrimSpace(k)
		if key == "" {
			return fmt.Errorf("mcpux: extra_env contains an empty key")
		}
		val := strings.TrimSpace(v)
		if looksLikeSecretLiteral(val) {
			return fmt.Errorf("%w: extra_env[%q] contains a secret-like literal", ErrPlaintextSecret, key)
		}
		if isSensitiveEnvKey(key) && !envRefExact.MatchString(val) {
			return fmt.Errorf("%w: extra_env[%q] must reference an env var (${VAR}) or use a *_FILE path variable instead of a literal value", ErrPlaintextSecret, key)
		}
	}
	return nil
}

func validateHeaders(headers map[string]string) error {
	for k, v := range headers {
		key := strings.TrimSpace(k)
		if key == "" {
			return fmt.Errorf("mcpux: headers contains an empty header name")
		}
		val := strings.TrimSpace(v)
		_, isSensitive := sensitiveHeaderNames[strings.ToLower(key)]
		if isSensitive {
			if !bearerEnvRef.MatchString(val) && !envRefExact.MatchString(val) {
				return fmt.Errorf("%w: header %q must use an env var placeholder (e.g. Bearer ${TOKEN_VAR}), never a raw secret", ErrPlaintextSecret, key)
			}
			continue
		}
		if looksLikeSecretLiteral(val) {
			return fmt.Errorf("%w: header %q contains a secret-like literal", ErrPlaintextSecret, key)
		}
	}
	return nil
}

func validateArgs(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "" {
			continue
		}
		if looksLikeSecretLiteral(arg) {
			return fmt.Errorf("%w: stdio arg %d contains a secret-like literal", ErrPlaintextSecret, i)
		}
		flagName, eqVal, hasEq := strings.Cut(arg, "=")
		lowerFlag := strings.ToLower(flagName)
		if lowerFlag == "--token-file" {
			var filePath string
			if hasEq {
				filePath = strings.TrimSpace(eqVal)
			} else if i+1 < len(args) {
				filePath = strings.TrimSpace(args[i+1])
			}
			if filePath != "" {
				if _, err := validateTokenFile(filePath, false); err != nil {
					return err
				}
			}
			continue
		}
		if _, sensitive := sensitiveFlagNames[lowerFlag]; sensitive {
			if hasEq && !envRefExact.MatchString(strings.TrimSpace(eqVal)) {
				return fmt.Errorf("%w: flag %q cannot carry a plaintext secret in client config (use --token-file or an env var)", ErrPlaintextSecret, flagName)
			}
			if !hasEq && i+1 < len(args) && !envRefExact.MatchString(strings.TrimSpace(args[i+1])) {
				return fmt.Errorf("%w: flag %q cannot carry a plaintext secret in client config (use --token-file or an env var)", ErrPlaintextSecret, flagName)
			}
		}
	}
	return nil
}

func normalizeMCPEndpoint(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("mcpux: endpoint URL is required for http/gateway mode")
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("mcpux: endpoint %q must be an absolute http(s) URL", trimmed)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: endpoint URL must not contain embedded userinfo credentials", ErrPlaintextSecret)
	}
	for param := range u.Query() {
		if _, sensitive := sensitiveQueryParams[strings.ToLower(param)]; sensitive {
			return "", fmt.Errorf("%w: endpoint URL query parameter %q must not carry credentials", ErrPlaintextSecret, param)
		}
	}
	if !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/mcp") {
		u = u.JoinPath("mcp")
	} else {
		u.Path = strings.TrimRight(u.Path, "/")
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	return u.String(), nil
}

func isSensitiveEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	for _, safeSuffix := range []string{"_FILE", "_PATH", "_ENV", "_ENV_VAR", "_VAR", "_NAME", "_REF"} {
		if strings.HasSuffix(upper, safeSuffix) {
			return false
		}
	}
	for _, sensitivePart := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "ACCESS_KEY", "PRIVATE_KEY", "CREDENTIAL", "AUTHORIZATION", "COOKIE"} {
		if strings.Contains(upper, sensitivePart) {
			return true
		}
	}
	return false
}

func looksLikeSecretLiteral(val string) bool {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return false
	}
	if envRefExact.MatchString(trimmed) || bearerEnvRef.MatchString(trimmed) {
		return false
	}
	for _, pref := range knownSecretPrefixes {
		if strings.HasPrefix(trimmed, pref) {
			return true
		}
	}
	if jwtPatternRe.MatchString(trimmed) {
		return true
	}
	return false
}

func auditRenderedText(text string) error {
	for _, line := range strings.Split(text, "\n") {
		if idx := strings.Index(line, "Bearer "); idx >= 0 {
			rest := line[idx:]
			if q := strings.IndexAny(rest, "\"'\r\n"); q >= 0 {
				rest = rest[:q]
			}
			rest = strings.TrimSpace(rest)
			if !bearerEnvRef.MatchString(rest) {
				return fmt.Errorf("%w: rendered config contains a literal Bearer token", ErrPlaintextSecret)
			}
		}
		for _, tok := range []string{"sk_live_", "sk_test_", "ghp_", "github_pat_", "xoxb-", "-----BEGIN ", `"sk-`, `=sk-`, ` sk-`} {
			if strings.Contains(line, tok) {
				return fmt.Errorf("%w: rendered config contains a secret-like token prefix", ErrPlaintextSecret)
			}
		}
	}
	return nil
}

func deriveEnvVarName(serverName string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(serverName) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" || (out[0] >= '0' && out[0] <= '9') {
		out = "MCP_" + out
	}
	return out + "_TOKEN"
}
