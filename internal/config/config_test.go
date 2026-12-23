package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeYAML(t *testing.T, path, body string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mapEnv(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestConfigPrecedencePathsAndDefaults(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	if _, ok := Value(cfg, "kb.sidecar.executable"); ok || cfg.Output.Style != "table" || cfg.Judgment.Enabled || cfg.Judgment.Mode != JudgmentModeOff {
		t.Fatalf("unexpected defaults: %#v", cfg)
	}
	home, xdg := filepath.Join(t.TempDir(), "home"), filepath.Join(t.TempDir(), "xdg")
	p := ResolvePaths(PathOptions{HomeDir: home, XDGConfigHome: xdg, VaultPath: filepath.Join(home, "vault")})
	if p.User != filepath.Join(xdg, "pinax", "config.yaml") || p.Project != filepath.Join(home, "vault", ".pinax", "config.yaml") {
		t.Fatalf("paths=%#v", p)
	}

	root := t.TempDir()
	user, project := filepath.Join(root, "user.yaml"), filepath.Join(root, "vault", ".pinax", "config.yaml")
	writeYAML(t, user, "output:\n  theme: mono\n  color: never\nsearch:\n  limit: 33\nremote:\n  api_url: https://user.example.test\n  mode: remote-service\njudgment:\n  enabled: true\n  mode: shadow\n")
	writeYAML(t, project, "output:\n  width: 120\n  markdown:\n    enabled: false\neditor:\n  command: code --wait\nremote:\n  mode: self-hosted-service\njudgment:\n  mode: assist\n")

	res, err := Load(LoadOptions{
		VaultPath: filepath.Join(root, "vault"), UserConfigPath: user, ProjectConfigPath: project,
		Env:           mapEnv(map[string]string{"PINAX_OUTPUT_COLOR": "auto", "PINAX_SEARCH_LIMIT": "25", "EDITOR": "vim", "PINAX_API_URL": "https://env.example.test", "PINAX_CONNECTION_MODE": "remote-service", "PINAX_JUDGMENT_ENABLED": "true"}),
		ExplicitFlags: map[string]string{"output.color": "always", "output.theme": "", "remote.api_url": "https://flag.example.test", "remote.mode": "self-hosted-service", "judgment.mode": "shadow"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := res.Config
	if c.Output.Color != "always" || c.Output.Theme != "mono" || c.Output.Width != 120 || c.Output.Markdown.Enabled || c.Search.Limit != 25 || c.Editor.Command != "code --wait" || c.Remote.APIURL != "https://flag.example.test" || c.Remote.Mode != "self-hosted-service" || !c.Judgment.Enabled || c.Judgment.Mode != JudgmentModeShadow {
		t.Fatalf("merged=%#v", c)
	}
	for _, want := range []string{user, project, "PINAX_OUTPUT_COLOR", "PINAX_SEARCH_LIMIT", "output.color", "remote.api_url"} {
		if !res.Sources.Contains(want) {
			t.Fatalf("sources missing %q: %#v", want, res.Sources)
		}
	}
	// Env off disables enabled judgment; missing markdown.enabled keeps default true.
	res2, err := Load(LoadOptions{VaultPath: root, UserConfigPath: user, Env: mapEnv(map[string]string{"PINAX_JUDGMENT_MODE": "off"})})
	if err != nil || !res2.Config.Output.Markdown.Enabled || JudgmentEffectiveMode(res2.Config.Judgment.Mode) != JudgmentModeOff {
		t.Fatalf("res2=%#v err=%v", res2.Config, err)
	}
	// Outside project config rejected.
	outside := filepath.Join(root, "outside", "config.yaml")
	writeYAML(t, outside, "output:\n  theme: mono\n")
	if _, err := Load(LoadOptions{VaultPath: filepath.Join(root, "vault"), ProjectConfigPath: outside, Env: mapEnv(nil)}); ErrorCode(err) != "config_path_outside_vault" {
		t.Fatalf("outside err=%v", err)
	}
}

func TestConfigValidationAndSetUnset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, code string
		env              map[string]string
	}{
		{"invalid_color", "output:\n  color: sometimes\n", "config_invalid", nil},
		{"invalid_custom_color", "output:\n  theme: custom\nthemes:\n  custom:\n    success: greenish\n", "config_invalid", nil},
		{"invalid_url", "remote:\n  api_url: ftp://example.test\n", "config_invalid", nil},
		{"remote_without_url", "remote:\n  mode: remote-service\n", "config_invalid", nil},
		{"s3_missing_bucket", "storage:\n  backend: s3\n  region: us-east-1\n", "config_invalid", nil},
		{"secret_token", "storage:\n  token: raw-secret\n", "config_secret_rejected", nil},
		{"secret_key", "provider:\n  authorization: Bearer abc\n", "config_secret_rejected", nil},
		{"secret_value", "storage:\n  backend: s3\n  bucket: n\n  region: r\n  endpoint: https://ex.com/webhook/a\n", "config_secret_rejected", nil},
		{"judgment_shadow_disabled", "judgment:\n  mode: shadow\n", "config_invalid", nil},
		{"judgment_unknown", "judgment:\n  enabled: true\n  mode: auto\n", "config_invalid", nil},
		{"judgment_env_disabled", "judgment:\n  enabled: true\n  mode: assist\n", "config_invalid", map[string]string{"PINAX_JUDGMENT_ENABLED": "false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			user := filepath.Join(root, "config.yaml")
			writeYAML(t, user, tc.body)
			if _, err := Load(LoadOptions{VaultPath: root, UserConfigPath: user, Env: mapEnv(tc.env)}); ErrorCode(err) != tc.code {
				t.Fatalf("got code=%q want=%q err=%v", ErrorCode(err), tc.code, err)
			}
		})
	}
	// Valid S3 + custom theme + SetValue/UnsetValue roundtrip.
	root := t.TempDir()
	user := filepath.Join(root, "config.yaml")
	writeYAML(t, user, "output:\n  theme: custom\nthemes:\n  custom:\n    success: '#00ff66'\n    danger: bright-red\n    rule: '8'\nstorage:\n  backend: s3\n  bucket: notes\n  region: us-east-1\n  profile: work\n")
	if res, err := Load(LoadOptions{VaultPath: root, UserConfigPath: user, Env: mapEnv(nil)}); err != nil || res.Config.Themes.Custom["success"] != "#00ff66" || res.Config.Storage.Profile != "work" {
		t.Fatalf("s3/theme=%#v err=%v", res.Config, err)
	}
	if err := SetValue(user, "judgment.enabled", "true"); err != nil {
		t.Fatal(err)
	}
	if err := SetValue(user, "judgment.enabled", "maybe"); ErrorCode(err) != "config_invalid" {
		t.Fatalf("invalid bool err=%v", err)
	}
	if err := SetValue(user, "storage.token", "x"); ErrorCode(err) != "config_secret_rejected" {
		t.Fatalf("secret set err=%v", err)
	}
	if err := UnsetValue(user, "judgment.enabled"); err != nil {
		t.Fatal(err)
	}
}
