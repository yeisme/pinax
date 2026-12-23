package app

import (
	"context"
	"path/filepath"
	"testing"
)

func TestCapsaFileBackendSyncRoundTrip(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()
	remoteDir := filepath.ToSlash(t.TempDir())

	// Vault A: init, add note, configure file:// Capsa backend, diff & push.
	vaultA := newTestVault(t, svc)
	if _, err := svc.CreateNote(ctx, CreateNoteRequest{VaultPath: vaultA, Title: "Sync Note", Body: "Encrypted sync body"}); err != nil {
		t.Fatalf("CreateNote: %v", err)
	}
	if _, err := svc.CapsaLogin(ctx, CloudLoginRequest{
		VaultPath:   vaultA,
		Endpoint:    "file://" + remoteDir,
		WorkspaceID: "ws-sync-test",
		DeviceID:    "dev-a",
		SecretRef:   "literal://test-sync-passphrase-1234",
	}); err != nil {
		t.Fatalf("CapsaLogin A: %v", err)
	}
	if _, err := svc.SyncStatus(ctx, SyncStatusRequest{VaultPath: vaultA}); err != nil {
		t.Fatalf("SyncStatus A: %v", err)
	}
	if _, err := svc.SyncDiff(ctx, SyncRequest{VaultPath: vaultA, Target: "capsa", DryRun: true}); err != nil {
		t.Fatalf("SyncDiff A: %v", err)
	}
	if _, err := svc.SyncPush(ctx, SyncRequest{VaultPath: vaultA, Target: "capsa", Yes: true}); err != nil {
		t.Fatalf("SyncPush A: %v", err)
	}

	// Vault B: init, point to same file:// backend, pull and verify note arrives.
	vaultB := newTestVault(t, svc)
	if _, err := svc.CapsaLogin(ctx, CloudLoginRequest{
		VaultPath:   vaultB,
		Endpoint:    "file://" + remoteDir,
		WorkspaceID: "ws-sync-test",
		DeviceID:    "dev-b",
		SecretRef:   "literal://test-sync-passphrase-1234",
	}); err != nil {
		t.Fatalf("CapsaLogin B: %v", err)
	}
	if _, err := svc.SyncPull(ctx, SyncRequest{VaultPath: vaultB, Target: "capsa", Yes: true}); err != nil {
		t.Fatalf("SyncPull B: %v", err)
	}
	res, err := svc.SearchNotes(ctx, SearchRequest{VaultPath: vaultB, Query: "Sync Note"})
	if err != nil || len(res.Results) == 0 {
		t.Fatalf("expected pulled note in vaultB: err=%v results=%d", err, len(res.Results))
	}
}
