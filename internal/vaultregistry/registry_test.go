package vaultregistry

import (
	"path/filepath"
	"testing"
)

func TestRegisterUseAndResolveLocalVault(t *testing.T) {
	paths := Paths{ConfigDir: t.TempDir()}
	vaultDir := filepath.Join(t.TempDir(), "notes")
	if err := RegisterLocal(paths, "work", vaultDir, true); err != nil {
		t.Fatalf("RegisterLocal: %v", err)
	}
	got, info, err := ResolveSelector(paths, "work")
	if err != nil || got != vaultDir || info.Kind != "alias" {
		t.Fatalf("ResolveSelector = %q %#v %v", got, info, err)
	}
	if def := DefaultAlias(paths); def != vaultDir {
		t.Fatalf("DefaultAlias = %q, want %q", def, vaultDir)
	}
	if err := UseDefault(paths, "missing"); err == nil {
		t.Fatalf("expected error for unknown alias")
	}
}
