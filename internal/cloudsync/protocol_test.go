package cloudsync

import (
	"strings"
	"testing"
)

func TestObjectKeysNeverContainPlaintextPath(t *testing.T) {
	t.Parallel()
	layout := Layout{Prefix: "pinax-sync/", WorkspaceID: "personal", VaultID: "vault_abc"}
	blobKey := layout.BlobKey("blob_7af3deadbeef")
	manifestKey := layout.ManifestKey("manifest_429cdeadbeef")
	for _, key := range []string{blobKey, manifestKey, layout.HeadKey(), layout.LockKey()} {
		if !strings.HasPrefix(key, "pinax-sync/workspaces/personal/vaults/vault_abc/") && key != "pinax-sync/protocol.json" {
			t.Fatalf("key missing namespace: %s", key)
		}
		for _, leaked := range []string{"notes/", "alpha.md", "Authorization", "token"} {
			if strings.Contains(key, leaked) {
				t.Fatalf("key leaked %q: %s", leaked, key)
			}
		}
	}
	if got := layout.ProtocolKey(); got != "pinax-sync/protocol.json" {
		t.Fatalf("protocol key = %s", got)
	}
}

func TestEnvelopeValidationRejectsPlaintextAndMissingCiphertext(t *testing.T) {
	t.Parallel()
	valid := Envelope{SchemaVersion: EnvelopeSchemaVersion, Alg: "AES-256-GCM", KeyID: "key_1", Nonce: "nonce", Ciphertext: "cipher", PlainSHA256: "sha"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid envelope rejected: %v", err)
	}
	invalid := valid
	invalid.Ciphertext = ""
	if err := invalid.Validate(); err == nil {
		t.Fatalf("missing ciphertext accepted")
	}
	invalid = valid
	invalid.Metadata = map[string]string{"path": "notes/alpha.md"}
	if err := invalid.Validate(); err == nil {
		t.Fatalf("plaintext path metadata accepted")
	}
}
func TestManifestConflictDomainTypesRejectPlaintextMetadata(t *testing.T) {
	t.Parallel()
	manifest := Manifest{SchemaVersion: ManifestSchemaVersion, Entries: []ManifestEntry{{Path: "notes/alpha.md", BlobID: "blob_abcd", SHA256: "sha", Size: 12, UpdatedAt: "2026-06-12T00:00:00Z"}}}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	if got := manifest.BlobIDs(); len(got) != 1 || got[0] != "blob_abcd" {
		t.Fatalf("manifest blob ids = %#v", got)
	}
	invalid := manifest
	invalid.Entries[0].BlobID = "notes/alpha.md"
	if err := invalid.Validate(); err == nil {
		t.Fatalf("manifest accepted plaintext path as blob id")
	}
	conflict := Conflict{SchemaVersion: ConflictSchemaVersion, PathHash: "pathhash_abc", LocalBlobID: "blob_local", RemoteBlobID: "blob_remote", BaseRevisionID: "rev_base", RemoteRevisionID: "rev_remote"}
	if err := conflict.Validate(); err != nil {
		t.Fatalf("valid conflict rejected: %v", err)
	}
	conflict.PathHash = "notes/alpha.md"
	if err := conflict.Validate(); err == nil {
		t.Fatalf("conflict accepted plaintext path hash")
	}
}
