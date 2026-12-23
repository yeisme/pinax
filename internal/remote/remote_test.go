package remote

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	SetKeyDerivationIterationsForTesting(1000)
	os.Exit(m.Run())
}

func TestCryptoAndKeyDerivation(t *testing.T) {
	t.Parallel()

	t.Run("blob_and_manifest_roundtrip", func(t *testing.T) {
		t.Parallel()
		key, err := DeriveKeyV2("passphrase:alpha-secret")
		if err != nil {
			t.Fatal(err)
		}
		keys, err := DeriveKeychain("passphrase:alpha-secret")
		if err != nil {
			t.Fatal(err)
		}
		plain := []byte("sensitive vault content")
		env, err := EncryptBlob(key, plain, []byte("aad-1"))
		if err != nil || strings.Contains(env.Ciphertext, "sensitive") {
			t.Fatalf("EncryptBlob err=%v", err)
		}
		got, err := DecryptBlob(keys, env, []byte("aad-1"))
		if err != nil || string(got) != string(plain) {
			t.Fatalf("DecryptBlob err=%v got=%q", err, got)
		}
		if _, err := DecryptBlob(keys, env, []byte("wrong-aad")); err == nil {
			t.Fatal("wrong AAD decrypted")
		}
		legKey, err := DeriveKeyLegacy("passphrase:alpha-secret")
		if err != nil {
			t.Fatal(err)
		}
		legEnv, err := EncryptBlob(legKey, plain, []byte("aad-leg"))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := DecryptBlob(keys, legEnv, []byte("aad-leg")); err != nil || string(got) != string(plain) {
			t.Fatalf("keychain failed legacy decrypt: err=%v", err)
		}
		m := Manifest{SchemaVersion: ManifestSchemaVersion, Entries: []ManifestEntry{{Path: "notes/a.md", BlobID: "b1", SHA256: "h1"}}}
		mEnv, err := EncryptManifest(key, m)
		if err != nil {
			t.Fatal(err)
		}
		mGot, err := DecryptManifest(keys, mEnv)
		if err != nil || len(mGot.Entries) != 1 || mGot.Entries[0].Path != "notes/a.md" {
			t.Fatalf("DecryptManifest err=%v got=%+v", err, mGot)
		}
	})

	t.Run("key_id_and_unresolvable_ref", func(t *testing.T) {
		t.Parallel()
		if _, err := DeriveKey(""); err == nil {
			t.Fatal("empty secret ref succeeded")
		}
		if KeyID("") != "" {
			t.Fatal("KeyID non-empty on error")
		}
		k, err := DeriveKey("bare-secret-value")
		if err != nil || KeyID("bare-secret-value") != k.KeyID {
			t.Fatalf("KeyID mismatch: err=%v", err)
		}
	})
}

func TestManifestAndV2Contracts(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, rel := range []string{"notes/alpha.md", "notes/alpha.20260822094247.conflict.md", ".pinax/env.enc"} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# "+rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := BuildManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if PathHash("notes/alpha.md") != PathHash("notes/alpha.md") || PathHash("notes/alpha.md") == "" {
		t.Fatal("PathHash unstable")
	}
	for _, e := range m.Entries {
		if strings.Contains(e.Path, "env.enc") {
			t.Fatalf("env secret leaked into manifest: %+v", e)
		}
	}
}

func TestStoreS3AndStateContracts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("file_backend_and_traversal", func(t *testing.T) {
		t.Parallel()
		b, err := NewFileBackend(filepath.Join(t.TempDir(), "store"))
		if err != nil {
			t.Fatal(err)
		}
		r1, err := b.Put(ctx, "manifest.json", []byte("v1"), "")
		if err != nil {
			t.Fatal(err)
		}
		r2, err := b.Put(ctx, "manifest.json", []byte("v2"), r1)
		if err != nil || r2 == r1 {
			t.Fatalf("Put v2 err=%v r2=%s", err, r2)
		}
		if _, err := b.Put(ctx, "manifest.json", []byte("v3"), r1); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected ErrConflict, got %v", err)
		}
		if data, _, err := b.Get(ctx, "manifest.json"); err != nil || string(data) != "v2" {
			t.Fatalf("Get err=%v data=%q", err, data)
		}
		if _, err := b.Put(ctx, "../escape.txt", []byte("x"), ""); err == nil {
			t.Fatal("Put accepted traversal")
		}
		if _, _, err := b.Get(ctx, "../escape.txt"); err == nil {
			t.Fatal("Get accepted traversal")
		}
		if err := b.Delete(ctx, "a/../../escape.txt"); err == nil {
			t.Fatal("Delete accepted traversal")
		}
		if store, err := NewStore(ctx, "https://cloud.example.test"); err == nil {
			if _, err := store.Put(ctx, "h.json", []byte("{}"), ""); err == nil {
				t.Fatal("unimplemented transport returned writable store")
			}
		}
	})

	t.Run("s3_endpoint_and_credentials", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			uri       string
			wantStyle bool
		}{
			{"s3://pinax-test/prefix?endpoint=http%3A%2F%2F10.10.1.102%3A9010&region=us-east-1&path_style=true&profile=minio", true},
			{"s3://pinax-test/prefix?endpoint=http%3A%2F%2F10.10.1.102%3A9010", true},
			{"s3://pinax-note-1322128555/pinax-sync?endpoint=https%3A%2F%2Fcos.ap-guangzhou.myqcloud.com&region=ap-guangzhou", false},
			{"s3://pinax-test/prefix?endpoint=http%3A%2F%2F10.10.1.102%3A9010&addressing_style=virtual-hosted", false},
		} {
			_, _, opts, err := parseS3Endpoint(tc.uri)
			if err != nil || opts.PathStyle != tc.wantStyle {
				t.Errorf("parseS3Endpoint(%q) err=%v pathStyle=%v want=%v", tc.uri, err, opts.PathStyle, tc.wantStyle)
			}
		}
	})

	t.Run("cloud_state_lifecycle", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if _, err := Load(root); !IsNotConfigured(err) {
			t.Fatalf("expected not configured, got %v", err)
		}
		st, err := Login(root, LoginRequest{
			Endpoint: "file://" + filepath.Join(t.TempDir(), "remote"), WorkspaceID: "personal", DeviceID: "dev-1",
			EncryptionSecretRef: "passphrase:test-secret",
		})
		if err != nil || st.Config.WorkspaceID != "personal" {
			t.Fatalf("Login err=%v st=%+v", err, st)
		}
		loaded, err := Load(root)
		if err != nil || loaded.Config.WorkspaceID != "personal" {
			t.Fatalf("Load err=%v", err)
		}
		if raw, _ := json.Marshal(RedactedData(loaded)); strings.Contains(string(raw), "test-secret") {
			t.Fatalf("RedactedData leaked secret: %s", raw)
		}
		if err := Logout(root); err != nil {
			t.Fatal(err)
		}
	})
}
