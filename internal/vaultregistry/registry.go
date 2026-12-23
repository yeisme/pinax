package vaultregistry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const RegistrySchemaVersion = "pinax.vault_registry.v1"

type Paths struct {
	ConfigDir string
}

type Registry struct {
	SchemaVersion string                `yaml:"schema_version" json:"schema_version"`
	Default       string                `yaml:"default,omitempty" json:"default,omitempty"`
	Locals        map[string]LocalVault `yaml:"locals,omitempty" json:"locals,omitempty"`
}

type LocalVault struct {
	Path      string    `yaml:"path" json:"path"`
	Name      string    `yaml:"name,omitempty" json:"name,omitempty"`
	CreatedAt time.Time `yaml:"created_at,omitempty" json:"created_at,omitempty"`
	UpdatedAt time.Time `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`
}

type ResolveInfo struct {
	Kind string
	Name string
}

func DefaultPaths() Paths {
	return Paths{ConfigDir: defaultConfigDir()}
}

func defaultConfigDir() string {
	if dir := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); dir != "" {
		return filepath.Join(dir, "pinax")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, ".pinax")
	}
	return filepath.Join(home, ".config", "pinax")
}

func RegistryPath(paths Paths) string {
	dir := strings.TrimSpace(paths.ConfigDir)
	if dir == "" {
		dir = defaultConfigDir()
	}
	return filepath.Join(dir, "vaults.yaml")
}

func LoadRegistry(paths Paths) (Registry, error) {
	reg := newRegistry()
	raw, err := os.ReadFile(RegistryPath(paths))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return reg, nil
		}
		return reg, err
	}
	if err := yaml.Unmarshal(raw, &reg); err != nil {
		return newRegistry(), fmt.Errorf("parse vault registry: %w", err)
	}
	if reg.SchemaVersion == "" {
		reg.SchemaVersion = RegistrySchemaVersion
	}
	if reg.Locals == nil {
		reg.Locals = map[string]LocalVault{}
	}
	return reg, nil
}

func SaveRegistry(paths Paths, registry Registry) error {
	if registry.SchemaVersion == "" {
		registry.SchemaVersion = RegistrySchemaVersion
	}
	if registry.Locals == nil {
		registry.Locals = map[string]LocalVault{}
	}
	target := RegistryPath(paths)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	raw, err := yaml.Marshal(registry)
	if err != nil {
		return err
	}
	return os.WriteFile(target, raw, 0o600)
}

func RegisterLocal(paths Paths, alias, vaultPath string, makeDefault bool) error {
	if err := validateAlias(alias); err != nil {
		return err
	}
	abs, err := filepath.Abs(strings.TrimSpace(vaultPath))
	if err != nil {
		return err
	}
	reg, err := LoadRegistry(paths)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	entry := reg.Locals[alias]
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	entry.Name, entry.Path, entry.UpdatedAt = alias, abs, now
	reg.Locals[alias] = entry
	if makeDefault || reg.Default == "" {
		reg.Default = alias
	}
	return SaveRegistry(paths, reg)
}

func UseDefault(paths Paths, alias string) error {
	alias = strings.TrimSpace(alias)
	reg, err := LoadRegistry(paths)
	if err != nil {
		return err
	}
	if _, ok := reg.Locals[alias]; !ok {
		return fmt.Errorf("unknown vault alias %q", alias)
	}
	reg.Default = alias
	return SaveRegistry(paths, reg)
}

func ResolveSelector(paths Paths, selector string) (string, ResolveInfo, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" || isPathLike(selector) {
		return selector, ResolveInfo{Kind: "path", Name: selector}, nil
	}
	reg, err := LoadRegistry(paths)
	if err != nil {
		return selector, ResolveInfo{Kind: "path", Name: selector}, nil
	}
	if entry, ok := reg.Locals[selector]; ok && strings.TrimSpace(entry.Path) != "" {
		return entry.Path, ResolveInfo{Kind: "alias", Name: selector}, nil
	}
	return selector, ResolveInfo{Kind: "path", Name: selector}, nil
}

func DefaultAlias(paths Paths) string {
	reg, err := LoadRegistry(paths)
	if err != nil {
		return ""
	}
	if entry, ok := reg.Locals[reg.Default]; ok && strings.TrimSpace(entry.Path) != "" {
		return entry.Path
	}
	return ""
}

func MarshalRegistryForData(registry Registry) map[string]any {
	return map[string]any{
		"schema_version": registry.SchemaVersion,
		"default":        registry.Default,
		"locals":         registry.Locals,
	}
}

func validateAlias(alias string) error {
	alias = strings.TrimSpace(alias)
	if alias == "" || strings.ContainsAny(alias, "/\\:@ \t\n\r") || alias == "." || alias == ".." {
		return fmt.Errorf("invalid vault alias %q", alias)
	}
	return nil
}

func isPathLike(selector string) bool {
	return selector == "." || selector == ".." || strings.HasPrefix(selector, "./") || strings.HasPrefix(selector, "../") || strings.HasPrefix(selector, "~/") || strings.ContainsAny(selector, "/\\")
}

func newRegistry() Registry {
	return Registry{SchemaVersion: RegistrySchemaVersion, Locals: map[string]LocalVault{}}
}
