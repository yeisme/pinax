package app

import (
	"crypto/sha256"
	"encoding/hex"

	pinaxcloud "github.com/yeisme/pinax/internal/remote"
)

type syncManifestIdentityAudit struct {
	Eligible bool
}

func buildLocalCloudManifest(root string, _ pinaxcloud.State) (pinaxcloud.Manifest, error) {
	return pinaxcloud.BuildManifest(root)
}

func negotiateSyncManifestCapability(_, _ pinaxcloud.Manifest) error { return nil }
func syncManifestRemoteWriteGate(_ string) error                     { return nil }
func recordFirstV2RemoteRevision(_, _ string) error                  { return nil }

func shortSyncManifestDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

func buildSyncManifestIdentityAudit(_, _ string) (syncManifestIdentityAudit, error) {
	return syncManifestIdentityAudit{Eligible: true}, nil
}
