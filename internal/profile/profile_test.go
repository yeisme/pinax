package profile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoredAndEnvSecretRefs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PINAX_TEST_SECRET", "top-secret")

	if got, err := ResolveSecretRef("env://PINAX_TEST_SECRET"); err != nil || got != "top-secret" {
		t.Fatalf("ResolveSecretRef(env) = %q, %v", got, err)
	}
	ref, err := EnsureStoredSecret("sync-test")
	if err != nil || ref != "stored://sync-test" {
		t.Fatalf("EnsureStoredSecret = %q, %v", ref, err)
	}
	val1, err := ResolveSecretRef(ref)
	if err != nil || val1 == "" {
		t.Fatalf("ResolveSecretRef(stored) = %q, %v", val1, err)
	}
	if ref2, err := EnsureStoredSecret("sync-test"); err != nil || ref2 != ref {
		t.Fatalf("EnsureStoredSecret second = %q, %v", ref2, err)
	}
	if val2, err := ResolveSecretRef(ref); err != nil || val2 != val1 {
		t.Fatalf("stored secret not stable: %q != %q", val2, val1)
	}

	credFile := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(credFile, []byte("[work]\naws_access_key_id=AKTEST\naws_secret_access_key=SKTEST\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credFile)
	if got, err := ResolveSecretRef("profile://work"); err != nil || got != "SKTEST" {
		t.Fatalf("ResolveSecretRef(profile) = %q, %v", got, err)
	}
}
