package cli

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeisme/pinax"
)

func TestPinaxVersionFlagAndLazyJSON(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "broken-xdg"))
	// Write a deliberately malformed config file to prove `version` bypasses loadCommandConfig.
	cfgDir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "pinax")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(":::invalid:::yaml:::["), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. --version flag works via NewRootCommandForArgs
	vCmd := NewRootCommandForArgs(Deps{Version: "1.2.3", Commit: "abc1234", BuiltAt: "2026-12-07T00:00:00Z"}, []string{"--version"})
	var vOut, vErr bytes.Buffer
	vCmd.SetOut(&vOut)
	vCmd.SetErr(&vErr)
	vCmd.SetArgs([]string{"--version"})
	if err := vCmd.Execute(); err != nil {
		t.Fatalf("pinax --version failed: %v (stderr=%s)", err, vErr.String())
	}
	if !strings.Contains(vOut.String(), "1.2.3") {
		t.Fatalf("pinax --version output = %q, want 1.2.3", vOut.String())
	}
	if strings.TrimSpace(vErr.String()) != "" {
		t.Fatalf("pinax --version stderr = %q, want empty", vErr.String())
	}

	// 2. version --json bypasses loadCommandConfig and returns full build/install metadata
	jCmd := NewRootCommandForArgs(Deps{Version: "1.2.3", Commit: "abc1234", BuiltAt: "2026-12-07T00:00:00Z"}, []string{"version", "--json"})
	var jOut, jErr bytes.Buffer
	jCmd.SetOut(&jOut)
	jCmd.SetErr(&jErr)
	jCmd.SetArgs([]string{"version", "--json"})
	if err := jCmd.Execute(); err != nil {
		t.Fatalf("pinax version --json failed: %v (stderr=%s)", err, jErr.String())
	}
	var env map[string]any
	if err := json.Unmarshal(jOut.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal version --json: %v\n%s", err, jOut.String())
	}
	data, _ := env["data"].(map[string]any)
	for _, field := range []string{"version", "commit", "built_at", "install_method", "binary_path"} {
		if _, ok := data[field]; !ok {
			t.Fatalf("version --json missing data.%s: %#v", field, data)
		}
	}
	if data["version"] != "1.2.3" || data["commit"] != "abc1234" || data["built_at"] != "2026-12-07T00:00:00Z" {
		t.Fatalf("unexpected version data: %#v", data)
	}
}

func TestPinaxEmbeddedDocsAndHelpFooter(t *testing.T) {
	var totalBytes int64
	var docCount int
	err := fs.WalkDir(pinax.EmbeddedDocs, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".md") {
			return walkErr
		}
		b, readErr := fs.ReadFile(pinax.EmbeddedDocs, path)
		if readErr != nil {
			return readErr
		}
		totalBytes += int64(len(b))
		docCount++
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded docs: %v", err)
	}
	if docCount != 6 {
		t.Fatalf("embedded docs count = %d, want 6", docCount)
	}
	if totalBytes >= 64*1024 {
		t.Fatalf("embedded docs total bytes = %d, want <64KB", totalBytes)
	}

	// pinax --help includes 2-line docs footer
	hCmd := NewRootCommandForArgs(Deps{Version: "1.2.3"}, []string{"--help"})
	var hOut bytes.Buffer
	hCmd.SetOut(&hOut)
	hCmd.SetArgs([]string{"--help"})
	if err := hCmd.Execute(); err != nil {
		t.Fatalf("pinax --help: %v", err)
	}
	if !strings.Contains(hOut.String(), "Docs: pinax docs quickstart | pinax docs search <keyword>") {
		t.Fatalf("help output missing docs footer:\n%s", hOut.String())
	}

	// pinax docs quickstart
	dCmd := NewRootCommandForArgs(Deps{Version: "1.2.3"}, []string{"docs", "quickstart"})
	var dOut bytes.Buffer
	dCmd.SetOut(&dOut)
	dCmd.SetArgs([]string{"docs", "quickstart"})
	if err := dCmd.Execute(); err != nil {
		t.Fatalf("pinax docs quickstart: %v", err)
	}
	if !strings.Contains(dOut.String(), "Pinax Quickstart") {
		t.Fatalf("docs quickstart unexpected output:\n%s", dOut.String())
	}

	// pinax docs search mcp
	sCmd := NewRootCommandForArgs(Deps{Version: "1.2.3"}, []string{"docs", "search", "mcp"})
	var sOut bytes.Buffer
	sCmd.SetOut(&sOut)
	sCmd.SetArgs([]string{"docs", "search", "mcp"})
	if err := sCmd.Execute(); err != nil {
		t.Fatalf("pinax docs search mcp: %v", err)
	}
	if !strings.Contains(sOut.String(), "mcp-guide") {
		t.Fatalf("docs search mcp missing mcp-guide:\n%s", sOut.String())
	}
}

func TestPinaxUpdateStatusAndDoctorPathShadows(t *testing.T) {
	cmd := NewRootCommandForArgs(Deps{Version: "0.9.0"}, []string{"update", "status", "--json"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"update", "status", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("pinax update status --json: %v\n%s", err, out.String())
	}
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal update status: %v\n%s", err, out.String())
	}
	data, _ := env["data"].(map[string]any)
	if _, ok := data["path_shadows"]; !ok {
		t.Fatalf("update status missing path_shadows: %#v", data)
	}

	// Verify doctor includes path_shadows fact
	vault := t.TempDir()
	initCmd := NewRootCommand("0.9.0")
	initCmd.SetOut(&bytes.Buffer{})
	initCmd.SetArgs([]string{"init", vault, "--json"})
	if err := initCmd.Execute(); err != nil {
		t.Fatalf("init vault: %v", err)
	}
	docCmd := NewRootCommand("0.9.0")
	var docOut bytes.Buffer
	docCmd.SetOut(&docOut)
	docCmd.SetArgs([]string{"doctor", "--vault", vault, "--json"})
	if err := docCmd.Execute(); err != nil {
		t.Fatalf("pinax doctor --json: %v\n%s", err, docOut.String())
	}
	if !strings.Contains(docOut.String(), `"path_shadows"`) {
		t.Fatalf("doctor --json missing path_shadows:\n%s", docOut.String())
	}
}

func TestPinaxMCPDoctorCapabilitiesInstallNoSecretLeak(t *testing.T) {
	// 1. mcp doctor --json
	docCmd := NewRootCommandForArgs(Deps{Version: "1.2.3"}, []string{"mcp", "doctor", "--json"})
	var docOut bytes.Buffer
	docCmd.SetOut(&docOut)
	docCmd.SetArgs([]string{"mcp", "doctor", "--json"})
	if err := docCmd.Execute(); err != nil {
		t.Fatalf("mcp doctor --json: %v\n%s", err, docOut.String())
	}
	var docEnv map[string]any
	if err := json.Unmarshal(docOut.Bytes(), &docEnv); err != nil {
		t.Fatalf("unmarshal mcp doctor: %v", err)
	}
	docData, _ := docEnv["data"].(map[string]any)
	if docData["interop_ok"] != true {
		t.Fatalf("mcp doctor interop_ok = %v, want true (data=%#v)", docData["interop_ok"], docData)
	}
	if docsRes, _ := docData["docs_resources"].(float64); docsRes < 7 {
		t.Fatalf("mcp doctor docs_resources = %v, want >=7", docData["docs_resources"])
	}

	// 2. mcp capabilities --json
	capCmd := NewRootCommandForArgs(Deps{Version: "1.2.3"}, []string{"mcp", "capabilities", "--json"})
	var capOut bytes.Buffer
	capCmd.SetOut(&capOut)
	capCmd.SetArgs([]string{"mcp", "capabilities", "--json"})
	if err := capCmd.Execute(); err != nil {
		t.Fatalf("mcp capabilities --json: %v\n%s", err, capOut.String())
	}
	if !strings.Contains(capOut.String(), "pinax://docs/index") || !strings.Contains(capOut.String(), "pinax_search") {
		t.Fatalf("mcp capabilities missing expected entries:\n%s", capOut.String())
	}

	// 3. Security regression (#28/#30): mcp install --dry-run MUST NEVER echo unrelated host secrets
	const unrelatedSecret = "sk-unrelated-host-secret-never-echo-987654321"
	hostCfgPath := filepath.Join(t.TempDir(), "config.toml")
	existingHostCfg := "[mcp_servers.other_tool]\ncommand = \"other\"\n[mcp_servers.other_tool.env]\nAPI_KEY = \"" + unrelatedSecret + "\"\n"
	if err := os.WriteFile(hostCfgPath, []byte(existingHostCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, modeArgs := range [][]string{
		{"mcp", "install", "--client", "codex", "--mode", "stdio", "--target", hostCfgPath, "--dry-run"},
		{"mcp", "install", "--client", "codex", "--mode", "stdio", "--target", hostCfgPath, "--dry-run", "--json"},
		{"mcp", "install", "--client", "codex", "--mode", "stdio", "--target", hostCfgPath, "--dry-run", "--agent"},
	} {
		icmd := NewRootCommandForArgs(Deps{Version: "1.2.3"}, modeArgs)
		var out bytes.Buffer
		icmd.SetOut(&out)
		icmd.SetArgs(modeArgs)
		if err := icmd.Execute(); err != nil {
			t.Fatalf("mcp install %v failed: %v\n%s", modeArgs, err, out.String())
		}
		text := out.String()
		if strings.Contains(text, unrelatedSecret) {
			t.Fatalf("SECURITY LEAK: mcp install %v echoed unrelated host secret!", modeArgs)
		}
		if strings.Contains(strings.ToLower(text), `"preview"`) {
			t.Fatalf("SECURITY REGRESSION: mcp install %v serialized Preview field:\n%s", modeArgs, text)
		}
	}
}
