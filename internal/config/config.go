package config

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/yeisme/cli-kit/cfgkit"
	"github.com/yeisme/cli-kit/safeio"
	"go.yaml.in/yaml/v3"
)

const (
	JudgmentModeOff    = "off"
	JudgmentModeShadow = "shadow"
	JudgmentModeAssist = "assist"
)

type Config struct {
	Vault    string         `mapstructure:"vault" yaml:"vault" json:"vault,omitempty"`
	Identity string         `mapstructure:"identity" yaml:"identity" json:"identity,omitempty"`
	Remote   RemoteConfig   `mapstructure:"remote" yaml:"remote" json:"remote"`
	Output   OutputConfig   `mapstructure:"output" yaml:"output" json:"output"`
	Editor   EditorConfig   `mapstructure:"editor" yaml:"editor" json:"editor"`
	Note     NoteConfig     `mapstructure:"note" yaml:"note" json:"note"`
	Search   SearchConfig   `mapstructure:"search" yaml:"search" json:"search"`
	Storage  StorageConfig  `mapstructure:"storage" yaml:"storage" json:"storage"`
	Themes   ThemeSet       `mapstructure:"themes" yaml:"themes" json:"themes"`
	Markdown MarkdownConfig `mapstructure:"markdown" yaml:"markdown" json:"markdown"`
	Judgment JudgmentConfig `mapstructure:"judgment" yaml:"judgment" json:"judgment"`
}
type JudgmentConfig struct {
	Enabled bool   `mapstructure:"enabled" yaml:"enabled" json:"enabled"`
	Mode    string `mapstructure:"mode" yaml:"mode" json:"mode"`
}
type RemoteConfig struct {
	APIURL string `mapstructure:"api_url" yaml:"api_url" json:"api_url,omitempty"`
	Mode   string `mapstructure:"mode" yaml:"mode" json:"mode,omitempty"`
}
type OutputConfig struct {
	Style    string         `mapstructure:"style" yaml:"style" json:"style"`
	Color    string         `mapstructure:"color" yaml:"color" json:"color"`
	Theme    string         `mapstructure:"theme" yaml:"theme" json:"theme"`
	Width    int            `mapstructure:"width" yaml:"width" json:"width"`
	Markdown MarkdownConfig `mapstructure:"markdown" yaml:"markdown" json:"markdown"`
}
type MarkdownConfig struct {
	Enabled bool   `mapstructure:"enabled" yaml:"enabled" json:"enabled"`
	Style   string `mapstructure:"style" yaml:"style" json:"style"`
	Pager   string `mapstructure:"pager" yaml:"pager" json:"pager,omitempty"`
}
type ThemeSet struct {
	Custom map[string]string `mapstructure:"custom" yaml:"custom" json:"custom,omitempty"`
}
type EditorConfig struct {
	Command string `mapstructure:"command" yaml:"command" json:"command,omitempty"`
}
type NoteConfig struct {
	Status string `mapstructure:"status" yaml:"status" json:"status,omitempty"`
	Kind   string `mapstructure:"kind" yaml:"kind" json:"kind,omitempty"`
}
type SearchConfig struct {
	Limit      int  `mapstructure:"limit" yaml:"limit" json:"limit"`
	AllowStale bool `mapstructure:"allow_stale" yaml:"allow_stale" json:"allow_stale"`
}
type StorageConfig struct {
	Backend  string `mapstructure:"backend" yaml:"backend" json:"backend,omitempty"`
	Bucket   string `mapstructure:"bucket" yaml:"bucket" json:"bucket,omitempty"`
	Region   string `mapstructure:"region" yaml:"region" json:"region,omitempty"`
	Prefix   string `mapstructure:"prefix" yaml:"prefix" json:"prefix,omitempty"`
	Endpoint string `mapstructure:"endpoint" yaml:"endpoint" json:"endpoint,omitempty"`
	Profile  string `mapstructure:"profile" yaml:"profile" json:"profile,omitempty"`
	Token    string `mapstructure:"token" yaml:"token" json:"-"`
}
type SourceSet struct {
	UserConfig    string   `json:"user_config,omitempty"`
	ProjectConfig string   `json:"project_config,omitempty"`
	EnvKeys       []string `json:"env_keys,omitempty"`
	FlagKeys      []string `json:"flag_keys,omitempty"`
}

func (s SourceSet) Contains(v string) bool {
	return s.UserConfig == v || s.ProjectConfig == v || slices.Contains(s.EnvKeys, v) || slices.Contains(s.FlagKeys, v)
}

type LoadResult struct {
	Config   Config              `json:"config"`
	Sources  SourceSet           `json:"sources"`
	Settings []SettingProjection `json:"settings,omitempty"`
}
type SettingProjection struct {
	Key               string   `json:"key"`
	Value             string   `json:"value"`
	Source            string   `json:"source"`
	Writable          bool     `json:"writable"`
	WriteScope        string   `json:"write_scope"`
	WritableScopes    []string `json:"writable_scopes,omitempty"`
	NextAction        string   `json:"next_action,omitempty"`
	SecretRefBoundary string   `json:"secret_ref_boundary,omitempty"`
}
type LoadOptions struct {
	VaultPath, UserConfigPath, ProjectConfigPath string
	ExplicitFlags                                map[string]string
	Env                                          func(string) (string, bool)
}
type PathOptions struct{ HomeDir, XDGConfigHome, VaultPath string }
type Paths struct {
	User    string `json:"user"`
	Project string `json:"project"`
}
type Error struct {
	Code, Message string
	Err           error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func ErrorCode(err error) string {
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}
func DefaultConfig() Config {
	return Config{
		Output:   OutputConfig{Style: "table", Color: "auto", Theme: "pinax", Width: 100, Markdown: MarkdownConfig{Enabled: true, Style: "auto"}},
		Note:     NoteConfig{Status: "active"},
		Search:   SearchConfig{Limit: 20},
		Storage:  StorageConfig{Backend: "local"},
		Themes:   ThemeSet{Custom: map[string]string{}},
		Judgment: JudgmentConfig{Mode: JudgmentModeOff},
	}
}
func ResolvePaths(opts PathOptions) Paths {
	xdg := strings.TrimSpace(opts.XDGConfigHome)
	if xdg == "" {
		home := strings.TrimSpace(opts.HomeDir)
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		xdg = filepath.Join(home, ".config")
	}
	vault := strings.TrimSpace(opts.VaultPath)
	if vault == "" {
		vault = "."
	}
	return Paths{User: filepath.Join(xdg, "pinax", "config.yaml"), Project: filepath.Join(vault, ".pinax", "config.yaml")}
}

var (
	projectedKeys = []string{
		"vault", "identity", "remote.api_url", "remote.mode",
		"output.color", "output.style", "output.theme", "output.width",
		"output.markdown.enabled", "output.markdown.style", "output.markdown.pager",
		"editor.command", "note.status", "note.kind", "search.limit", "search.allow_stale",
		"storage.backend", "storage.bucket", "storage.region", "storage.prefix", "storage.endpoint", "storage.profile",
		"judgment.enabled", "judgment.mode",
	}
	envBindings = [][2]string{
		{"PINAX_VAULT", "vault"}, {"PINAX_IDENTITY", "identity"}, {"PINAX_API_URL", "remote.api_url"}, {"PINAX_CONNECTION_MODE", "remote.mode"},
		{"PINAX_OUTPUT_COLOR", "output.color"}, {"PINAX_OUTPUT_STYLE", "output.style"}, {"PINAX_OUTPUT_THEME", "output.theme"},
		{"PINAX_OUTPUT_WIDTH", "output.width"}, {"PINAX_OUTPUT_MARKDOWN_ENABLED", "output.markdown.enabled"},
		{"PINAX_OUTPUT_MARKDOWN_STYLE", "output.markdown.style"}, {"PINAX_EDITOR_COMMAND", "editor.command"},
		{"PINAX_SEARCH_LIMIT", "search.limit"}, {"PINAX_SEARCH_ALLOW_STALE", "search.allow_stale"},
		{"PINAX_JUDGMENT_ENABLED", "judgment.enabled"}, {"PINAX_JUDGMENT_MODE", "judgment.mode"},
	}
)

func cfgBindings(c *Config) (map[string]*string, map[string]*int, map[string]*bool) {
	return map[string]*string{
			"vault": &c.Vault, "identity": &c.Identity, "remote.api_url": &c.Remote.APIURL, "remote.mode": &c.Remote.Mode,
			"output.color": &c.Output.Color, "output.style": &c.Output.Style, "output.theme": &c.Output.Theme,
			"output.markdown.style": &c.Output.Markdown.Style, "output.markdown.pager": &c.Output.Markdown.Pager,
			"editor.command": &c.Editor.Command, "note.status": &c.Note.Status, "note.kind": &c.Note.Kind,
			"storage.backend": &c.Storage.Backend, "storage.bucket": &c.Storage.Bucket, "storage.region": &c.Storage.Region,
			"storage.prefix": &c.Storage.Prefix, "storage.endpoint": &c.Storage.Endpoint, "storage.profile": &c.Storage.Profile,
			"storage.token": &c.Storage.Token, "judgment.mode": &c.Judgment.Mode,
		},
		map[string]*int{"output.width": &c.Output.Width, "search.limit": &c.Search.Limit},
		map[string]*bool{"output.markdown.enabled": &c.Output.Markdown.Enabled, "search.allow_stale": &c.Search.AllowStale, "judgment.enabled": &c.Judgment.Enabled}
}
func setFieldStr(c *Config, key, val string) {
	sp, ip, bp := cfgBindings(c)
	if p, ok := sp[key]; ok {
		*p = val
	} else if p, ok := ip[key]; ok {
		if n, err := strconv.Atoi(val); err == nil {
			*p = n
		}
	} else if p, ok := bp[key]; ok {
		*p = parseBool(val)
	}
}
func Load(opts LoadOptions) (LoadResult, error) {
	cfg := DefaultConfig()
	if opts.VaultPath != "" {
		cfg.Vault = opts.VaultPath
	}
	res, sources := LoadResult{Config: cfg}, make(map[string]string, len(projectedKeys))
	for _, k := range projectedKeys {
		sources[k] = "default"
	}
	if opts.Env == nil {
		opts.Env = os.LookupEnv
	}
	sp, ip, bp := cfgBindings(&cfg)
	loadFile := func(path, scope string) error {
		if path == "" {
			return nil
		}
		if scope == "project" && !projectConfigInsideVault(opts.VaultPath, path) {
			return &Error{Code: "config_path_outside_vault", Message: "项目配置路径必须位于 vault 的 .pinax/config.yaml 内"}
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		layer := cfgkit.LayerUser
		if scope == "project" {
			layer = cfgkit.LayerProject
		}
		doc, err := cfgkit.LoadDocument(path, layer)
		if err != nil {
			return err
		}
		rawSettings, err := doc.ToMap()
		if err != nil {
			return err
		}
		if err := rejectSecretLikeSettings(rawSettings, nil); err != nil {
			return err
		}
		for k, p := range sp {
			if v, ok := doc.GetString(k); ok {
				if (k != "vault" && k != "identity") || v != "" {
					*p = v
				}
				if k != "storage.token" {
					sources[k] = scope
				}
			}
		}
		for k, p := range ip {
			if v, ok := doc.GetInt(k); ok {
				*p, sources[k] = v, scope
			}
		}
		for k, p := range bp {
			if v, ok := doc.GetBool(k); ok {
				*p, sources[k] = v, scope
			}
		}
		if m, ok := doc.GetStringMap("themes.custom"); ok {
			if len(m) > 0 {
				cfg.Themes.Custom = maps.Clone(m)
			} else {
				cfg.Themes.Custom = map[string]string{}
			}
		}
		if scope == "user" {
			res.Sources.UserConfig = path
		} else {
			res.Sources.ProjectConfig = path
		}
		return nil
	}
	if err := loadFile(opts.UserConfigPath, "user"); err != nil {
		return LoadResult{}, err
	}
	if err := loadFile(opts.ProjectConfigPath, "project"); err != nil {
		return LoadResult{}, err
	}
	for _, b := range envBindings {
		if v, ok := opts.Env(b[0]); ok && strings.TrimSpace(v) != "" {
			setFieldStr(&cfg, b[1], v)
			res.Sources.EnvKeys = append(res.Sources.EnvKeys, b[0])
			sources[b[1]] = "env"
		}
	}
	if v, ok := opts.Env("NO_COLOR"); ok && strings.TrimSpace(v) != "" {
		cfg.Output.Color, sources["output.color"] = "never", "env"
		res.Sources.EnvKeys = append(res.Sources.EnvKeys, "NO_COLOR")
	}
	if cfg.Editor.Command == "" {
		if v, ok := opts.Env("EDITOR"); ok && strings.TrimSpace(v) != "" {
			cfg.Editor.Command, sources["editor.command"] = v, "env"
			res.Sources.EnvKeys = append(res.Sources.EnvKeys, "EDITOR")
		}
	}
	for k, v := range opts.ExplicitFlags {
		if strings.TrimSpace(v) == "" {
			continue
		}
		res.Sources.FlagKeys = append(res.Sources.FlagKeys, k)
		setFieldStr(&cfg, k, v)
		if _, ok := sources[k]; ok {
			sources[k] = "flag"
		}
	}
	if err := cfg.Validate(); err != nil {
		return LoadResult{}, err
	}
	res.Config = cfg
	for _, k := range projectedKeys {
		val, _ := Value(cfg, k)
		src := sources[k]
		if src == "" {
			src = "default"
		}
		item := SettingProjection{Key: k, Value: val, Source: src, WriteScope: src, SecretRefBoundary: "no_plaintext_secret_values"}
		if src != "env" {
			item.Writable, item.WritableScopes, item.WriteScope = true, []string{"user", "project"}, "user"
			if src == "project" {
				item.WriteScope = "project"
			}
			item.NextAction = "pinax config set " + k + " <value> --scope " + item.WriteScope
		}
		res.Settings = append(res.Settings, item)
	}
	return res, nil
}
func projectConfigInsideVault(vaultPath, configPath string) bool {
	if strings.TrimSpace(vaultPath) == "" || strings.TrimSpace(configPath) == "" {
		return true
	}
	vAbs, e1 := filepath.Abs(vaultPath)
	cAbs, e2 := filepath.Abs(configPath)
	if e1 != nil || e2 != nil {
		return false
	}
	rel, err := filepath.Rel(vAbs, cAbs)
	return err == nil && rel == filepath.Join(".pinax", "config.yaml")
}
func (cfg Config) Validate() error {
	for _, c := range []struct {
		key, val string
		allowed  []string
	}{
		{"output.style", cfg.Output.Style, []string{"table", "compact"}},
		{"output.color", cfg.Output.Color, []string{"auto", "always", "never"}},
		{"output.theme", cfg.Output.Theme, []string{"pinax", "mono", "high-contrast", "custom"}},
		{"output.markdown.style", cfg.Output.Markdown.Style, []string{"auto", "ascii", "dark", "light", "notty"}},
		{"output.markdown.pager", cfg.Output.Markdown.Pager, []string{"", "never", "auto", "always"}},
		{"remote.mode", cfg.Remote.Mode, []string{"", "local-vault", "remote-service", "self-hosted-service"}},
		{"storage.backend", cfg.Storage.Backend, []string{"", "local", "s3", "rclone"}},
	} {
		if !slices.Contains(c.allowed, c.val) {
			return configInvalid(c.key, c.val)
		}
	}
	if cfg.Output.Width < 20 || cfg.Output.Width > 300 {
		return configInvalid("output.width", fmt.Sprint(cfg.Output.Width))
	}
	if cfg.Remote.APIURL != "" {
		if p, err := url.Parse(cfg.Remote.APIURL); err != nil || p.Host == "" || (p.Scheme != "http" && p.Scheme != "https") {
			return configInvalid("remote.api_url", cfg.Remote.APIURL)
		}
	}
	if cfg.Remote.APIURL == "" && (cfg.Remote.Mode == "remote-service" || cfg.Remote.Mode == "self-hosted-service") {
		return configInvalid("remote.mode", cfg.Remote.Mode)
	}
	if cfg.Search.Limit < 0 {
		return configInvalid("search.limit", fmt.Sprint(cfg.Search.Limit))
	}
	if cfg.Storage.Backend == "s3" {
		if strings.TrimSpace(cfg.Storage.Bucket) == "" {
			return configInvalid("storage.bucket", "")
		}
		if strings.TrimSpace(cfg.Storage.Region) == "" {
			return configInvalid("storage.region", "")
		}
	}
	if cfg.Storage.Token != "" {
		return &Error{Code: "config_secret_rejected", Message: "配置包含 secret-like 字段 storage.token"}
	}
	for role, col := range cfg.Themes.Custom {
		if !slices.Contains([]string{"accent", "muted", "rule", "success", "warning", "danger", "key", "value", "path", "link", "code", "heading"}, role) || !validColorValue(col) {
			return configInvalid("themes.custom."+role, col)
		}
	}
	if cfg.Judgment.Mode != "" && cfg.Judgment.Mode != JudgmentModeOff && (!(cfg.Judgment.Mode == JudgmentModeShadow || cfg.Judgment.Mode == JudgmentModeAssist) || !cfg.Judgment.Enabled) {
		return configInvalid("judgment.mode", cfg.Judgment.Mode)
	}
	return nil
}
func configInvalid(key, val string) error {
	return &Error{Code: "config_invalid", Message: key + " 不合法: " + val}
}
func JudgmentEffectiveMode(mode string) string {
	if strings.TrimSpace(mode) == "" {
		return JudgmentModeOff
	}
	return mode
}
func parseBool(v string) bool {
	return slices.Contains([]string{"1", "true", "yes", "on"}, strings.ToLower(strings.TrimSpace(v)))
}
func rejectSecretLikeSettings(value any, path []string) error {
	switch typed := value.(type) {
	case map[string]any:
		for k, child := range typed {
			cp := append(path, k)
			if secretLikeKey(k) {
				return &Error{Code: "config_secret_rejected", Message: "配置包含 secret-like 字段 " + strings.Join(cp, ".")}
			}
			if err := rejectSecretLikeSettings(child, cp); err != nil {
				return err
			}
		}
	case string:
		if secretLikeValue(typed) {
			return &Error{Code: "config_secret_rejected", Message: "配置包含疑似 secret 的值 " + strings.Join(path, ".")}
		}
	case []any:
		for _, child := range typed {
			if err := rejectSecretLikeSettings(child, path); err != nil {
				return err
			}
		}
	}
	return nil
}
func containsAny(s string, needles ...string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}
func secretLikeKey(k string) bool {
	return containsAny(k, "token", "secret", "password", "cookie", "authorization", "webhook")
}
func secretLikeValue(v string) bool {
	return containsAny(v, "bearer ", "authorization:", "token=", "secret=", "password=", "cookie=", "/webhook/", "webhook_url")
}

func validColorValue(v string) bool {
	v = strings.TrimSpace(strings.ToLower(v))
	if v == "" {
		return false
	}
	if (len(v) == 4 || len(v) == 7) && v[0] == '#' {
		for _, r := range v[1:] {
			if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
				return false
			}
		}
		return true
	}
	if _, err := strconv.Atoi(v); err == nil {
		return true
	}
	return slices.Contains([]string{
		"black", "red", "green", "yellow", "blue", "magenta", "cyan", "white",
		"bright-black", "bright-red", "bright-green", "bright-yellow", "bright-blue", "bright-magenta", "bright-cyan", "bright-white",
	}, v)
}
func Value(cfg Config, key string) (string, bool) {
	if key == "storage.token" {
		return "", false
	}
	if key == "judgment.mode" {
		return JudgmentEffectiveMode(cfg.Judgment.Mode), true
	}
	sp, ip, bp := cfgBindings(&cfg)
	if p, ok := sp[key]; ok {
		return *p, true
	}
	if p, ok := ip[key]; ok {
		return strconv.Itoa(*p), true
	}
	if p, ok := bp[key]; ok {
		return strconv.FormatBool(*p), true
	}
	if role, ok := strings.CutPrefix(key, "themes.custom."); ok {
		v, exists := cfg.Themes.Custom[role]
		return v, exists
	}
	return "", false
}
func readYAMLMap(path string) (map[string]any, error) {
	data := map[string]any{}
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || len(strings.TrimSpace(string(body))) == 0 {
		return data, nil
	}
	if err != nil {
		return nil, err
	}
	return data, yaml.Unmarshal(body, &data)
}
func SetValue(path, key, value string) error {
	if secretLikeKey(key) || secretLikeValue(value) {
		return &Error{Code: "config_secret_rejected", Message: "配置 key/value 疑似包含 secret"}
	}
	data, err := readYAMLMap(path)
	if err != nil {
		return err
	}
	parsed, err := parseConfigValue(key, value)
	if err != nil {
		return err
	}
	cur := data
	parts := strings.Split(key, ".")
	for _, p := range parts[:len(parts)-1] {
		child, _ := cur[p].(map[string]any)
		if child == nil {
			child = map[string]any{}
			cur[p] = child
		}
		cur = child
	}
	cur[parts[len(parts)-1]] = parsed
	return safeio.WriteYAMLAtomic(path, data, 0o644)
}
func UnsetValue(path, key string) error {
	data, err := readYAMLMap(path)
	if err != nil {
		return err
	}
	var del func(map[string]any, []string) bool
	del = func(m map[string]any, parts []string) bool {
		if len(parts) == 1 {
			delete(m, parts[0])
			return len(m) == 0
		}
		if child, _ := m[parts[0]].(map[string]any); child != nil && del(child, parts[1:]) {
			delete(m, parts[0])
		}
		return len(m) == 0
	}
	del(data, strings.Split(key, "."))
	return safeio.WriteYAMLAtomic(path, data, 0o644)
}
func parseConfigValue(key, value string) (any, error) {
	switch key {
	case "output.width", "search.limit":
		n, err := strconv.Atoi(value)
		if err != nil {
			return nil, configInvalid(key, value)
		}
		return n, nil
	case "output.markdown.enabled", "search.allow_stale", "judgment.enabled":
		low := strings.ToLower(strings.TrimSpace(value))
		if slices.Contains([]string{"1", "true", "yes", "on"}, low) {
			return true, nil
		}
		if slices.Contains([]string{"0", "false", "no", "off"}, low) {
			return false, nil
		}
		return nil, configInvalid(key, value)
	default:
		if _, ok := Value(DefaultConfig(), key); ok || strings.HasPrefix(key, "themes.custom.") {
			return value, nil
		}
		return nil, configInvalid(key, value)
	}
}
