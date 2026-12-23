package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/app/syncops"
	"github.com/yeisme/pinax/internal/cloudsync"
	"github.com/yeisme/pinax/internal/domain"
	pinaxcloud "github.com/yeisme/pinax/internal/remote"
	syncplan "github.com/yeisme/pinax/internal/sync"
)

const (
	syncOutputViewSchemaVersion = "pinax.sync.output.v1"
	syncContentDiffFileLimit    = 10
	syncContentDiffFileBytes    = 64 * 1024
	syncContentDiffRunBytes     = 256 * 1024
)

var sensitiveDiffLine = regexp.MustCompile(`(?i)(password|passphrase|secret|token|authorization|access[_-]?key|private[_-]?key)\s*[:=]`)

type directPullResult struct {
	FilesApplied, DeletesApplied int
	RevisionID, ManifestBlobID   string
	Manifest                     pinaxcloud.Manifest
	Conflicts                    []domain.SyncConflictEntry
}
type cloudRemoteSnapshot struct {
	Transport                                 cloudsync.Transport
	Keys                                      pinaxcloud.CryptoKeys
	Manifest                                  pinaxcloud.Manifest
	RevisionID, ManifestBlobID, ManifestKeyID string
}
type cloudUploadStats struct{ Blobs, Bytes int64 }
type remoteReadBack interface {
	CurrentHead(ctx context.Context, vaultID string) (cloudsync.Head, error)
	GetManifest(ctx context.Context, blobID string) (cloudsync.Envelope, error)
}
type cloudRebasePlan struct {
	commit                      func(baseRevision string) (cloudsync.CommitResult, error)
	pull                        func() (cloudRemoteSnapshot, error)
	localManifest, baseManifest pinaxcloud.Manifest
	baseRevision                string
	yes                         bool
}
type cloudPushRebaseResult struct {
	Commit    cloudsync.CommitResult
	Conflicts []syncplan.Operation
	Rebased   bool
}
type cloudSyncRun struct {
	ctx                                                   context.Context
	command, root, outputTarget, pathPolicy, baseRevision string
	req                                                   SyncRequest
	direction                                             syncplan.Direction
	state                                                 pinaxcloud.State
	receipt                                               SyncRunReceipt
	started                                               time.Time
	localManifest, baseManifest                           pinaxcloud.Manifest
	remoteSnapshot                                        cloudRemoteSnapshot
	remoteLoaded, claimed                                 bool
	plan, localDiffPlan                                   syncplan.Plan
	planErr                                               error
	ctrl                                                  *syncJobControl
}
type syncOutputViewOptions struct{ Scope, Result, RemoteAfter, LocalAfter, PathPolicy string }
type syncOutputView struct {
	SchemaVersion string              `json:"schema_version"`
	Direction     string              `json:"direction"`
	Scope         string              `json:"scope"`
	Result        string              `json:"result"`
	Revisions     syncOutputRevisions `json:"revisions"`
	Counts        syncOutputCounts    `json:"counts"`
	Bytes         syncOutputBytes     `json:"bytes"`
	Changes       []syncOutputChange  `json:"changes,omitempty"`
	Shown         int                 `json:"shown"`
	Total         int                 `json:"total"`
	Truncated     bool                `json:"truncated"`
}
type syncOutputRevisions struct {
	Base         string `json:"base,omitempty"`
	RemoteBefore string `json:"remote_before,omitempty"`
	RemoteAfter  string `json:"remote_after,omitempty"`
	LocalAfter   string `json:"local_after,omitempty"`
}
type syncOutputCounts struct {
	Added     int `json:"added"`
	Modified  int `json:"modified"`
	Deleted   int `json:"deleted"`
	Renamed   int `json:"renamed"`
	Conflicts int `json:"conflicts"`
	Unchanged int `json:"unchanged"`
	Total     int `json:"total"`
}
type syncOutputBytes struct {
	Uploaded   int64 `json:"uploaded"`
	Downloaded int64 `json:"downloaded"`
}
type syncOutputChange struct {
	Code      string `json:"code"`
	State     string `json:"state"`
	Operation string `json:"operation"`
	Side      string `json:"side"`
	Path      string `json:"path,omitempty"`
	FromPath  string `json:"from_path,omitempty"`
	ToPath    string `json:"to_path,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}
type syncOutputManifestEntry struct {
	Key, Path, ObjectID, BlobID, RevisionID string
	Size                                    int64
}
type syncContentDiffPayload struct {
	SchemaVersion string                `json:"schema_version"`
	Files         []syncContentDiffFile `json:"files,omitempty"`
	FileCount     int                   `json:"file_count"`
	Shown         int                   `json:"shown"`
	TotalLines    int                   `json:"total_lines"`
	TotalBytes    int                   `json:"total_bytes"`
	Truncated     bool                  `json:"truncated"`
}
type syncContentDiffFile struct {
	Path      string   `json:"path,omitempty"`
	Hunks     []string `json:"hunks,omitempty"`
	Added     int      `json:"added"`
	Removed   int      `json:"removed"`
	LineCount int      `json:"line_count"`
	Bytes     int      `json:"bytes"`
	Truncated bool     `json:"truncated"`
}

func cloudStateForSync(root string, req SyncRequest) (pinaxcloud.State, error) {
	if strings.TrimSpace(req.Endpoint) == "" {
		return pinaxcloud.Load(root)
	}
	return pinaxcloud.State{
		Config:  pinaxcloud.Config{SchemaVersion: pinaxcloud.ConfigSchemaVersion, Endpoint: strings.TrimRight(strings.TrimSpace(req.Endpoint), "/"), WorkspaceID: strings.TrimSpace(req.WorkspaceID), DeviceID: strings.TrimSpace(req.DeviceID), SecretRef: strings.TrimSpace(req.SecretRef)},
		Session: pinaxcloud.DeviceSession{SchemaVersion: pinaxcloud.SessionSchemaVersion, DeviceID: strings.TrimSpace(req.DeviceID), Status: "profile"},
	}, nil
}
func commandErrorFromError(err error) *domain.CommandError {
	var ce *domain.CommandError
	if errors.As(err, &ce) {
		return ce
	}
	raw, msg := err.Error(), syncops.SanitizeString(err.Error())
	switch {
	case strings.Contains(strings.ToLower(raw), "key id mismatch"):
		return cmdErr("encryption_key_mismatch", "remote data was encrypted with a different sync key", "Restore the previous encryption secret; do not push or rotate keys until the remote state is verified")
	case strings.Contains(raw, "lock_held"):
		return cmdErr("lock_held", msg, "Retry after the current Capsa sync finishes")
	case strings.Contains(raw, "transport_unavailable"), strings.Contains(raw, "rclone ") && strings.Contains(raw, " failed"):
		return cmdErr("transport_unavailable", msg, "Check the configured Capsa transport before retrying")
	case errors.Is(err, cloudsync.ErrRevisionConflict):
		return cmdErr("REVISION_CONFLICT", msg, "Another device pushed a newer revision; rerun pinax sync push --yes to auto-rebase, or pull first")
	default:
		return cmdErr("cloud_sync_failed", msg, "Run pinax capsa doctor --vault <vault> --json")
	}
}
func directBackendKind(s pinaxcloud.State) string {
	return trimmedOr(s.Config.BackendKind, scPick(strings.HasPrefix(s.Config.Endpoint, "file://"), "embedded", scPick(strings.HasPrefix(s.Config.Endpoint, "s3://"), "s3-direct", scPick(strings.HasPrefix(s.Config.Endpoint, "rclone://"), "rclone-direct", "direct"))))
}
func isExecutableCloudState(state pinaxcloud.State) bool {
	ep, bk := strings.TrimSpace(state.Config.Endpoint), state.Config.BackendKind
	return strings.HasPrefix(ep, "http://") || strings.HasPrefix(ep, "https://") || strings.HasPrefix(ep, "file://") || strings.HasPrefix(ep, "s3://") || strings.HasPrefix(ep, "rclone://") || bk == "server" || bk == "s3-direct" || bk == "rclone-direct"
}
func cloudTransportForState(ctx context.Context, state pinaxcloud.State) (t cloudsync.Transport, err error) {
	defer scCatch(&err)
	ep := strings.TrimSpace(state.Config.Endpoint)
	if strings.HasPrefix(ep, "http://") || strings.HasPrefix(ep, "https://") || state.Config.BackendKind == "server" {
		return nil, cmdErr("unsupported_backend", "HTTP cloud server sync is not enabled in this build", "Configure an s3://, file://, or rclone:// sync backend")
	}
	return cloudsync.NewObjectStoreTransport(scVal(state.GetStore(ctx)), cloudsync.Layout{WorkspaceID: state.Config.WorkspaceID, VaultID: state.Config.WorkspaceID}), nil
}
func loadCloudRemoteSnapshot(ctx context.Context, root string, state pinaxcloud.State) (cloudRemoteSnapshot, error) {
	tr, err := cloudTransportForState(ctx, state)
	if err != nil {
		return cloudRemoteSnapshot{}, err
	}
	return loadCloudRemoteSnapshotViaTransport(ctx, state, tr)
}
func loadCloudRemoteSnapshotViaTransport(ctx context.Context, state pinaxcloud.State, tr cloudsync.Transport) (snap cloudRemoteSnapshot, err error) {
	defer scCatch(&err)
	head := scVal(tr.CurrentHead(ctx, state.Config.WorkspaceID))
	if strings.TrimSpace(head.CurrentRevision) == "" || strings.TrimSpace(head.ManifestBlobID) == "" {
		return cloudRemoteSnapshot{}, nil
	}
	keys := scVal(pinaxcloud.DeriveKeychain(pinaxcloud.EncryptionSecretRef(state.Config)))
	env := scVal(tr.GetManifest(ctx, head.ManifestBlobID))
	manifest := scVal(pinaxcloud.DecryptManifest(keys, pinaxcloud.EncryptedEnvelope{SchemaVersion: env.SchemaVersion, Alg: env.Alg, KeyID: env.KeyID, Nonce: env.Nonce, Ciphertext: env.Ciphertext, PlainSHA256: env.PlainSHA256}))
	return cloudRemoteSnapshot{Transport: tr, Keys: keys, Manifest: manifest, RevisionID: head.CurrentRevision, ManifestBlobID: head.ManifestBlobID, ManifestKeyID: env.KeyID}, nil
}
func executeCloudPull(ctx context.Context, root string, state pinaxcloud.State, plan syncplan.Plan, snapshot cloudRemoteSnapshot, ctrl *syncJobControl) (res directPullResult, err error) {
	defer scCatch(&err)
	scGuard(strings.TrimSpace(snapshot.RevisionID) != "" && strings.TrimSpace(snapshot.ManifestBlobID) != "", "cloud_empty_remote", "Capsa backend has no committed revision", "Run pinax sync push --target capsa --yes from a device with notes first")
	if snapshot.Transport == nil {
		snapshot = scVal(loadCloudRemoteSnapshot(ctx, root, state))
		scGuard(strings.TrimSpace(snapshot.RevisionID) != "" && strings.TrimSpace(snapshot.ManifestBlobID) != "", "cloud_empty_remote", "Capsa backend has no committed revision", "Run pinax sync push --target capsa --yes from a device with notes first")
	}
	tr, keys, manifest := snapshot.Transport, snapshot.Keys, snapshot.Manifest
	filesApplied, deletesApplied, conflicts := 0, 0, []domain.SyncConflictEntry{}
	for _, dm := range manifest.Deletes {
		if ctrl.cancelled() {
			return directPullResult{FilesApplied: filesApplied, DeletesApplied: deletesApplied, Conflicts: conflicts}, ctrl.cancelledError()
		}
		dr := scVal(applyRemoteTrashDelete(root, remoteTrashDeleteMarker{ObjectKind: dm.ObjectKind, ObjectID: dm.ObjectID, TombstoneID: dm.TombstoneID, DeletedAt: dm.DeletedAt}))
		if dr.Applied {
			deletesApplied++
			ctrl.emitItem("delete_local", "", dm.PathHash, "D", "applied")
		}
		if dr.Conflict != nil {
			conflicts = append(conflicts, *dr.Conflict)
		}
	}
	byPath, byObj := make(map[string]pinaxcloud.ManifestEntry, len(manifest.Entries)), make(map[string]pinaxcloud.ManifestEntry, len(manifest.Entries))
	for _, e := range manifest.Entries {
		byPath[e.Path] = e
		if strings.TrimSpace(e.ObjectID) != "" {
			byObj[e.ObjectID] = e
		}
	}
	lookup := func(op syncplan.Operation) (pinaxcloud.ManifestEntry, bool) {
		if op.ObjectID != "" {
			e, ok := byObj[op.ObjectID]
			return e, ok
		}
		e, ok := byPath[op.Path]
		return e, ok
	}
	for _, op := range plan.Operations {
		if ctrl.cancelled() {
			return directPullResult{FilesApplied: filesApplied, DeletesApplied: deletesApplied, Conflicts: conflicts}, ctrl.cancelledError()
		}
		switch op.Kind {
		case "download_blob":
			entry, ok := lookup(op)
			if !ok {
				continue
			}
			applied, nc, aerr := applyRemoteManifestEntryWithPolicy(ctx, root, tr, keys, entry, !op.FastForward || localFileDriftedFromBlob(root, entry.Path, op.LocalBlobID))
			scOK(aerr)
			if applied {
				filesApplied++
				ctrl.emitItem(op.Kind, op.Path, op.PathHash, syncRunOperationChangeCode(op), "applied")
				scOK(recordRemoteManifestEntry(ctx, root, entry, ""))
			}
			conflicts = append(conflicts, nc...)
		case "delete_local":
			path := scVal(safeCloudSyncPath(root, localManifestObjectPath(root, op.ObjectID, op.Path)))
			if err := os.Remove(path); err == nil {
				filesApplied++
				ctrl.emitItem(op.Kind, op.Path, op.PathHash, syncRunOperationChangeCode(op), "applied")
			} else if !os.IsNotExist(err) {
				scOK(err)
			}
		case "move":
			entry, ok := byObj[op.ObjectID]
			if !ok {
				continue
			}
			moved := scVal(moveLocalManifestObject(root, op.ObjectID, entry.Path))
			applied, nc, aerr := applyRemoteManifestEntryWithPolicy(ctx, root, tr, keys, entry, op.BaseRevision == "" || op.LocalRevision != op.BaseRevision)
			scOK(aerr)
			if moved {
				filesApplied++
			}
			if applied {
				filesApplied++
			}
			if moved || applied {
				ctrl.emitItem(op.Kind, op.Path, op.PathHash, syncRunOperationChangeCode(op), "applied")
				scOK(recordRemoteManifestEntry(ctx, root, entry, op.FromPath))
			}
			conflicts = append(conflicts, nc...)
		case "conflict", "revision_conflict":
			if entry, ok := lookup(op); ok {
				applied, nc, aerr := applyRemoteManifestEntryWithPolicy(ctx, root, tr, keys, entry, true)
				scOK(aerr)
				if applied {
					filesApplied++
					ctrl.emitItem(op.Kind, op.Path, op.PathHash, syncRunOperationChangeCode(op), "applied")
				}
				conflicts = append(conflicts, nc...)
			} else if c := scVal(preserveLocalConflict(root, op.Path, time.Now().UTC())); c != nil {
				conflicts = append(conflicts, *c)
				ctrl.emitItem(op.Kind, op.Path, op.PathHash, syncRunOperationChangeCode(op), "conflict")
			}
		}
	}
	return directPullResult{FilesApplied: filesApplied, DeletesApplied: deletesApplied, RevisionID: snapshot.RevisionID, ManifestBlobID: snapshot.ManifestBlobID, Manifest: manifest, Conflicts: conflicts}, nil
}
func localManifestObjectPath(root, objectID, fallback string) string {
	if strings.TrimSpace(objectID) != "" {
		if notes, err := scanNotes(root); err == nil {
			for _, n := range notes {
				if n.ID == objectID {
					return n.Path
				}
			}
		}
	}
	return fallback
}
func moveLocalManifestObject(root, objectID, targetRel string) (moved bool, err error) {
	defer scCatch(&err)
	curRel := localManifestObjectPath(root, objectID, "")
	if curRel == "" || curRel == targetRel {
		return false, nil
	}
	cur, dst := scVal(safeCloudSyncPath(root, curRel)), scVal(safeCloudSyncPath(root, targetRel))
	if _, err := os.Stat(cur); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else {
		scOK(err)
	}
	if _, err := os.Stat(dst); err == nil {
		return false, cmdErr("sync_path_collision", "remote object path is occupied by another local file", "Review sync conflicts before retrying")
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	scOK(os.MkdirAll(filepath.Dir(dst), 0o700))
	return true, os.Rename(cur, dst)
}
func localFileDriftedFromBlob(root, rel, lastSyncedBlobID string) bool {
	if strings.TrimSpace(lastSyncedBlobID) == "" {
		return true
	}
	path, err := safeCloudSyncPath(root, rel)
	if err != nil {
		return true
	}
	raw, err := os.ReadFile(path)
	return err != nil || pinaxcloud.BlobID(raw) != lastSyncedBlobID
}
func applyRemoteManifestEntryWithPolicy(ctx context.Context, root string, tr cloudsync.Transport, keys pinaxcloud.CryptoKeys, entry pinaxcloud.ManifestEntry, preserveConflict bool) (applied bool, conflicts []domain.SyncConflictEntry, err error) {
	defer scCatch(&err)
	env := scVal(tr.GetBlob(ctx, entry.BlobID))
	content := scVal(pinaxcloud.DecryptBlob(keys, pinaxcloud.EncryptedEnvelope{SchemaVersion: env.SchemaVersion, Alg: env.Alg, KeyID: env.KeyID, Nonce: env.Nonce, Ciphertext: env.Ciphertext, PlainSHA256: env.PlainSHA256}, []byte(entry.BlobID)))
	path := scVal(safeCloudSyncPath(root, entry.Path))
	mode := scPick(os.FileMode(entry.Mode&0o777) == 0, os.FileMode(0o600), os.FileMode(entry.Mode&0o777))
	conflicts = []domain.SyncConflictEntry{}
	if existing, rerr := os.ReadFile(path); rerr == nil {
		if bytes.Equal(existing, content) {
			if info, serr := os.Stat(path); serr == nil && info.Mode().Perm() != mode {
				scOK(os.Chmod(path, mode))
				return true, nil, nil
			}
			return false, nil, nil
		}
		if preserveConflict {
			if c := scVal(writeConflictCopy(root, path, existing, mode, time.Now().UTC())); c != nil {
				conflicts = append(conflicts, *c)
			}
		}
	}
	scOK(os.MkdirAll(filepath.Dir(path), 0o700))
	scOK(atomicWriteFile(path, content, mode))
	return true, conflicts, nil
}
func recordRemoteManifestEntry(ctx context.Context, root string, entry pinaxcloud.ManifestEntry, oldPath string) (err error) {
	defer scCatch(&err)
	if entry.ObjectKind != "note" || strings.TrimSpace(entry.ObjectID) == "" {
		return nil
	}
	note := parseNote(entry.Path, string(scVal(os.ReadFile(scVal(safeCloudSyncPath(root, entry.Path))))))
	if note.ID == "" {
		note.ID = entry.ObjectID
	}
	kind, idem := domain.RecordEventNoteMetadataUpdated, "sync.pull.update:"+note.ID+":"+entry.RevisionID
	if op := filepath.ToSlash(oldPath); strings.TrimSpace(oldPath) != "" && op != entry.Path {
		kind, idem = domain.RecordEventNoteMoved, "sync.pull.move:"+note.ID+":"+op+":"+entry.Path+":"+entry.RevisionID
	}
	_, err = appendNoteRecordEvent(ctx, root, kind, idem, note, filepath.ToSlash(oldPath))
	return err
}
func preserveLocalConflict(root, rel string, now time.Time) (*domain.SyncConflictEntry, error) {
	path, err := safeCloudSyncPath(root, rel)
	if err != nil {
		return nil, err
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return nil, scPick(os.IsNotExist(err), nil, err)
	}
	mode := os.FileMode(0o600)
	if info, serr := os.Stat(path); serr == nil {
		mode = info.Mode().Perm()
	}
	return writeConflictCopy(root, path, existing, mode, now)
}
func writeConflictCopy(root, path string, content []byte, mode os.FileMode, now time.Time) (c *domain.SyncConflictEntry, err error) {
	defer scCatch(&err)
	cp := scPick(filepath.Ext(path) == ".md", strings.TrimSuffix(path, ".md"), path) + "." + now.Format("20060102150405") + ".conflict.md"
	scOK(atomicWriteFile(cp, content, mode))
	conflictRel := filepath.ToSlash(scVal(filepath.Rel(root, cp)))
	return &domain.SyncConflictEntry{File: conflictRel, MainPath: scVal(mainPathForSyncConflict(conflictRel))}, nil
}
func safeCloudSyncPath(root, rel string) (string, error) {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
	if clean == "" || clean == "." || clean == ".." || filepath.IsAbs(rel) || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, ".pinax/") || strings.HasPrefix(clean, ".git/") {
		return "", cmdErr("unsafe_cloud_path", "cloud manifest path is outside the vault", "Inspect the remote manifest and retry after removing unsafe entries")
	}
	return filepath.Join(root, filepath.FromSlash(clean)), nil
}
func readCachedCloudManifest(root string, cloudState pinaxcloud.State) (pinaxcloud.Manifest, string, error) {
	empty := pinaxcloud.Manifest{SchemaVersion: pinaxcloud.ManifestSchemaVersion}
	state, err := readCurrentSyncState(root)
	if err != nil {
		return scPick(os.IsNotExist(err), empty, pinaxcloud.Manifest{}), "", scPick(os.IsNotExist(err), nil, err)
	}
	if !isCapsaSyncTarget(state.Target) || state.BackendKind != directBackendKind(cloudState) || state.WorkspaceID != cloudState.Config.WorkspaceID || state.Endpoint != cloudState.Config.Endpoint || strings.TrimSpace(state.LastSyncedRevision) == "" {
		return empty, "", nil
	}
	rev := strings.TrimSpace(state.LastSyncedRevision)
	cachePath, err := safeSyncManifestCachePath(root, trimmedOr(state.LastManifestCache, syncManifestCacheRel(rev)))
	if err != nil {
		return pinaxcloud.Manifest{}, "", err
	}
	b, err := os.ReadFile(cachePath)
	if err != nil {
		return scPick(os.IsNotExist(err), empty, pinaxcloud.Manifest{}), scPick(os.IsNotExist(err), rev, ""), scPick(os.IsNotExist(err), nil, err)
	}
	var m pinaxcloud.Manifest
	return m, rev, json.Unmarshal(b, &m)
}
func syncManifestCacheRel(revision string) string {
	trimmed := strings.TrimSpace(revision)
	name := "unknown"
	if trimmed != "" {
		var b strings.Builder
		for _, r := range trimmed {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
				b.WriteRune(r)
			} else {
				b.WriteByte('_')
			}
		}
		n := strings.Trim(b.String(), ".")
		name = scPick(n == "" || strings.Contains(n, ".."), "revision", n)
	}
	return filepath.ToSlash(filepath.Join(".pinax", "cloud", "manifest-cache", name+".json"))
}
func safeSyncManifestCachePath(root, rel string) (string, error) {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
	bad := cmdErr("sync_manifest_cache_invalid", "local sync manifest cache path is invalid", "Run pinax sync diff --target capsa --json to rebuild sync state")
	if clean == "" || clean == "." || filepath.IsAbs(rel) || strings.HasPrefix(clean, "../") || !strings.HasPrefix(clean, ".pinax/cloud/manifest-cache/") || filepath.Ext(clean) != ".json" {
		return "", bad
	}
	path := filepath.Clean(filepath.Join(root, filepath.FromSlash(clean)))
	if path != root && !strings.HasPrefix(path, root+string(os.PathSeparator)) {
		return "", bad
	}
	return path, nil
}
func executeCloudPush(ctx context.Context, root string, state pinaxcloud.State, manifest, baseManifest pinaxcloud.Manifest, baseRevision string, stats *cloudUploadStats, ctrl *syncJobControl) (res cloudsync.CommitResult, err error) {
	defer scCatch(&err)
	if stats == nil {
		stats = &cloudUploadStats{}
	}
	tr, terr := cloudTransportForState(ctx, state)
	scOK(terr)
	if strings.TrimSpace(baseRevision) == "" {
		if st, rerr := readCurrentSyncState(root); rerr == nil && isCapsaSyncTarget(st.Target) && st.BackendKind == directBackendKind(state) && st.WorkspaceID == state.Config.WorkspaceID && st.Endpoint == state.Config.Endpoint {
			baseRevision = strings.TrimSpace(st.LastSyncedRevision)
		}
	}
	key := scVal(pinaxcloud.DeriveKeychain(pinaxcloud.EncryptionSecretRef(state.Config))).Active
	blobIDs := make([]string, 0, len(manifest.Entries)+len(manifest.Deletes))
	objectRefs := make([]cloudsync.ObjectRef, 0, len(manifest.Entries)+len(manifest.Deletes)*2)
	for _, e := range manifest.Entries {
		blobIDs = append(blobIDs, e.BlobID)
		objectRefs = append(objectRefs, cloudsync.ObjectRef{PathHash: e.PathHash, BlobID: e.BlobID, BlobHash: e.SHA256, Size: e.Size})
	}
	for _, dm := range manifest.Deletes {
		if strings.HasPrefix(dm.TrashBlobID, "blob_") {
			blobIDs = append(blobIDs, dm.TrashBlobID)
			objectRefs = append(objectRefs, cloudsync.ObjectRef{PathHash: dm.PathHash, BlobID: dm.TrashBlobID})
		}
		objectRefs = append(objectRefs, cloudsync.ObjectRef{PathHash: dm.PathHash, BlobID: dm.TrashBlobID, Deleted: true})
	}
	missing := scVal(tr.BatchCheck(ctx, blobIDs))
	missingSet, presentFacts, baseBlobs := make(map[string]struct{}, len(missing.MissingBlobIDs)), make(map[string]cloudsync.BlobFact, len(missing.Present)), make(map[string]bool, len(baseManifest.Entries))
	for _, id := range missing.MissingBlobIDs {
		missingSet[id] = struct{}{}
	}
	for _, f := range missing.Present {
		presentFacts[f.BlobID] = f
	}
	for _, e := range baseManifest.Entries {
		baseBlobs[e.Path] = true
	}
	toCloud := func(e pinaxcloud.EncryptedEnvelope) cloudsync.Envelope {
		return cloudsync.Envelope{SchemaVersion: e.SchemaVersion, Alg: e.Alg, KeyID: e.KeyID, Nonce: e.Nonce, Ciphertext: e.Ciphertext, PlainSHA256: e.PlainSHA256}
	}
	uploadOne := func(i int, blobID, path, pathHash, code string, countStats bool) {
		if ctrl.cancelled() {
			scOK(ctrl.cancelledError())
		}
		if _, ok := missingSet[blobID]; !ok && scVal(remoteBlobMatchesKey(ctx, tr, blobID, key.KeyID)) {
			if fact, ok := presentFacts[blobID]; ok {
				objectRefs[i].BlobHash, objectRefs[i].Size = fact.BlobHash, fact.Size
			}
			return
		}
		content := scVal(os.ReadFile(filepath.Join(root, ".pinax", "cloud", "blob-cache", blobID)))
		cloudBlob := toCloud(scVal(pinaxcloud.EncryptBlob(key, content, []byte(blobID))))
		if mw, ok := tr.(interface {
			PutBlobWithEnvelopeMetadata(context.Context, string, cloudsync.Envelope) (string, int64, error)
		}); ok {
			h, sz, merr := mw.PutBlobWithEnvelopeMetadata(ctx, blobID, cloudBlob)
			scOK(merr)
			objectRefs[i].BlobHash, objectRefs[i].Size = h, sz
			ctrl.emitItem("upload_blob", path, pathHash, code, "applied")
			return
		}
		scOK(tr.PutBlob(ctx, blobID, cloudBlob))
		if countStats {
			stats.Blobs++
			stats.Bytes += int64(len(content))
		}
		ctrl.emitItem("upload_blob", path, pathHash, code, "applied")
	}
	for i, e := range manifest.Entries {
		uploadOne(i, e.BlobID, e.Path, e.PathHash, scPick(baseBlobs[e.Path], "M", "A"), true)
	}
	for i := len(manifest.Entries); i < len(objectRefs); i++ {
		if ctrl.cancelled() {
			return cloudsync.CommitResult{}, ctrl.cancelledError()
		}
		if ref := objectRefs[i]; !ref.Deleted && strings.HasPrefix(ref.BlobID, "blob_") {
			uploadOne(i, ref.BlobID, "", ref.PathHash, "D", false)
		}
	}
	if ctrl.cancelled() {
		return cloudsync.CommitResult{}, ctrl.cancelledError()
	}
	manifestEnv := scVal(pinaxcloud.EncryptManifest(key, manifest))
	manifestBlobID := "manifest_" + strings.TrimPrefix(pinaxcloud.BlobID(scVal(json.Marshal(manifest))), "blob_")
	scOK(tr.PutManifest(ctx, manifestBlobID, toCloud(manifestEnv)))
	now := time.Now().UTC().Format("20060102150405.000000000")
	result := scVal(tr.CommitRevision(ctx, cloudsync.CommitRequest{BaseRevision: baseRevision, RevisionID: "rev_" + now, ManifestBlobID: manifestBlobID, BlobIDs: blobIDs, ObjectRefs: objectRefs, DeviceID: state.Config.DeviceID, RequestID: "pinax-" + now}))
	if !verifyDurableCommit(ctx, tr, state.Config.WorkspaceID, result) {
		return cloudsync.CommitResult{RevisionID: result.RevisionID, ManifestBlobID: result.ManifestBlobID, RemoteWrite: false}, nil
	}
	return result, nil
}
func verifyDurableCommit(ctx context.Context, transport remoteReadBack, workspaceID string, result cloudsync.CommitResult) bool {
	head, err := transport.CurrentHead(ctx, workspaceID)
	if err != nil || strings.TrimSpace(head.CurrentRevision) == "" || head.CurrentRevision != result.RevisionID {
		return false
	}
	_, err = transport.GetManifest(ctx, result.ManifestBlobID)
	return err == nil
}
func runCloudPushRebase(plan cloudRebasePlan) (cloudPushRebaseResult, error) {
	commit, err := plan.commit(plan.baseRevision)
	if err == nil {
		return cloudPushRebaseResult{Commit: commit}, nil
	}
	if !plan.yes || !errors.Is(err, cloudsync.ErrRevisionConflict) {
		return cloudPushRebaseResult{}, err
	}
	snap, perr := plan.pull()
	if perr != nil {
		return cloudPushRebaseResult{}, err
	}
	diffPlan, _ := syncplan.BuildPlan(syncplan.Request{Direction: syncplan.DirectionDiff, Target: "cloud", LocalManifest: plan.localManifest, BaseManifest: plan.baseManifest, RemoteManifest: snap.Manifest, BaseRevision: snap.RevisionID, RemoteRevision: snap.RevisionID, DryRun: true, Yes: true})
	var conflicts []syncplan.Operation
	for _, op := range diffPlan.Operations {
		if op.Kind == "conflict" {
			conflicts = append(conflicts, op)
		}
	}
	if len(conflicts) > 0 {
		return cloudPushRebaseResult{Conflicts: conflicts}, nil
	}
	retried, rerr := plan.commit(snap.RevisionID)
	if rerr != nil {
		return cloudPushRebaseResult{}, err
	}
	return cloudPushRebaseResult{Commit: retried, Rebased: true}, nil
}
func remoteBlobMatchesKey(ctx context.Context, tr cloudsync.Transport, blobID, keyID string) (bool, error) {
	env, err := tr.GetBlob(ctx, blobID)
	if errors.Is(err, cloudsync.ErrObjectNotFound) {
		return false, nil
	}
	return err == nil && env.KeyID == keyID, err
}
func cloudSyncNotConfiguredProjection(root, target string) domain.Projection {
	ot := syncOutputTarget(target)
	p := domain.NewProjection("sync.diff", "Capsa sync requires configuring a backend first.")
	p.Status = "partial"
	setNonEmptyFacts(p.Facts, "target", ot, "backend_required", "true", "configured", "false", "remote_write", "false")
	data := map[string]any{"target": ot, "remote_write": false, "plan": map[string]any{"target": ot, "status": "backend_required"}}
	attachSyncOutputView(p.Facts, data, buildSyncOutputView(syncplan.Plan{Direction: syncplan.DirectionDiff, Target: ot}, pinaxcloud.Manifest{}, pinaxcloud.Manifest{}, pinaxcloud.Manifest{}, syncOutputViewOptions{Scope: "cached", Result: "partial"}))
	p.Data, p.Actions = data, acts("login", fmt.Sprintf("pinax %s login --vault %s --endpoint <url> --workspace <id> --device <id> --secret-ref <ref>", syncConfigCommand(target), shellQuote(root)))
	addCapsaBridgeFacts(&p, target)
	return p
}
func isCommandErrorCode(err error, code string) bool {
	var ce *domain.CommandError
	return errors.As(err, &ce) && ce.Code == code
}
func addCloudSyncFacts(p *domain.Projection, state pinaxcloud.State, plan syncplan.Plan) {
	p.Facts["target"], p.Facts["workspace_id"], p.Facts["device_id"] = syncOutputTarget(plan.Target), state.Config.WorkspaceID, state.Config.DeviceID
	p.Facts["backend_kind"], p.Facts["dry_run"], p.Facts["remote_write"] = directBackendKind(state), boolFact(plan.DryRun), boolFact(plan.RemoteWrite)
	p.Facts["operations"], p.Facts["base_revision"], p.Facts["remote_revision"], p.Facts["conflicts"] = intFact(len(plan.Operations)), plan.BaseRevision, plan.RemoteRevision, intFact(len(plan.ConflictQueue))
}
func cloudManifestContentEqual(a, b pinaxcloud.Manifest) bool {
	if len(a.Entries) != len(b.Entries) || len(a.Deletes) != len(b.Deletes) {
		return false
	}
	m := make(map[string]string, len(a.Entries)+len(a.Deletes))
	for _, e := range a.Entries {
		m["e:"+e.PathHash] = e.BlobID + "\x00" + e.ObjectKind + "\x00" + fmt.Sprint(e.Mode)
	}
	for _, d := range a.Deletes {
		m["d:"+d.PathHash] = d.ObjectKind + "\x00" + d.TombstoneID + "\x00" + d.TrashBlobID
	}
	for _, e := range b.Entries {
		if m["e:"+e.PathHash] != e.BlobID+"\x00"+e.ObjectKind+"\x00"+fmt.Sprint(e.Mode) {
			return false
		}
		delete(m, "e:"+e.PathHash)
	}
	for _, d := range b.Deletes {
		if m["d:"+d.PathHash] != d.ObjectKind+"\x00"+d.TombstoneID+"\x00"+d.TrashBlobID {
			return false
		}
		delete(m, "d:"+d.PathHash)
	}
	return len(m) == 0
}
func addCloudContentFacts(p *domain.Projection, m pinaxcloud.Manifest) {
	var totalBytes int64
	scripts, binaries, trash := 0, 0, 0
	for _, e := range m.Entries {
		totalBytes += e.Size
		if strings.HasPrefix(e.Path, "scripts/") || e.Mode&0o111 != 0 || strings.HasSuffix(strings.ToLower(e.Path), ".sh") {
			scripts++
		} else if !isManifestText(e.Path) {
			binaries++
		}
	}
	for _, d := range m.Deletes {
		if strings.TrimSpace(d.TrashBlobID) != "" {
			trash++
		}
	}
	p.Facts["content_files"], p.Facts["content_bytes"] = intFact(len(m.Entries)), fmt.Sprint(totalBytes)
	p.Facts["script_files"], p.Facts["binary_files"] = intFact(scripts), intFact(binaries)
	p.Facts["delete_markers"], p.Facts["trash_backup_blobs"] = intFact(len(m.Deletes)), intFact(trash)
}
func isManifestText(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".txt", ".yaml", ".yml", ".json", ".jsonl", ".toml", ".csv", ".gitignore", ".pinaxignore", ".sh", ".bash", ".zsh", ".fish", ".py", ".js", ".ts":
		return true
	}
	base := filepath.Base(path)
	return base == ".gitignore" || base == ".pinaxignore"
}
func remoteSnapshotFullyUnderKey(ctx context.Context, snap cloudRemoteSnapshot, keyID string) bool {
	if snap.ManifestKeyID != keyID {
		return false
	}
	for _, e := range snap.Manifest.Entries {
		if ok, err := remoteBlobMatchesKey(ctx, snap.Transport, e.BlobID, keyID); err != nil || !ok {
			return false
		}
	}
	for _, d := range snap.Manifest.Deletes {
		if strings.HasPrefix(d.TrashBlobID, "blob_") {
			if ok, err := remoteBlobMatchesKey(ctx, snap.Transport, d.TrashBlobID, keyID); err != nil || !ok {
				return false
			}
		}
	}
	return true
}
func buildCloudSyncProjection(ctx context.Context, command, root string, req SyncRequest, direction syncplan.Direction) (domain.Projection, error) {
	r, p, err := newCloudSyncRun(ctx, command, root, req, direction)
	if err != nil {
		return p, err
	}
	if errors.Is(r.planErr, syncplan.ErrRevisionConflict) {
		ce := cmdErr("REVISION_CONFLICT", "cloud revision conflict", "Review the conflict queue and resolve manually, then retry sync")
		return r.finishFailed(r.plan, ce, append(syncConflictActions(r.root, nil), act("logs", fmt.Sprintf("pinax sync logs show %s --vault %s --json", r.receipt.RunID, shellQuote(r.root)))), scPick(r.remoteLoaded, "remote-aware", "cached"), true, true, nil, nil)
	}
	if r.planErr != nil {
		return errProj(r.command, r.planErr)
	}
	if (r.direction == syncplan.DirectionPush || r.direction == syncplan.DirectionPull) && r.req.Yes && !r.req.DryRun && isExecutableCloudState(r.state) {
		if err := claimSyncScope(r.root, r.outputTarget, r.receipt.RunID, r.command); err != nil {
			ce := commandErrorFromError(err)
			p := domain.NewErrorProjection(r.command, ce)
			setNonEmptyFacts(p.Facts, "run_id", r.receipt.RunID, "remote_write", "false", "local_write", "false")
			p.Actions = acts("logs", fmt.Sprintf("pinax sync logs list --vault %s --json", shellQuote(r.root)))
			rec, rpath, rerr := finishSyncRunWithFileEvents(r.root, r.receipt, r.plan, "failed", ce, p.Actions, r.pathPolicy, r.started, true)
			r.receipt = rec
			if rerr != nil {
				return errProj(r.command, rerr)
			}
			p.Evidence, p.Data = []string{rpath}, map[string]any{"receipt": r.receipt}
			return p, ce
		}
		defer releaseSyncScope(r.root, r.outputTarget, r.receipt.RunID)
		if r.direction == syncplan.DirectionPush {
			return r.executeCloudPush()
		}
		return r.executeCloudPull()
	}
	return r.projectPlanOnly()
}
func (r *cloudSyncRun) projectCancelled(summary string, extraFacts map[string]string) (domain.Projection, error) {
	ce := cmdErr(SyncCancelledErrorCode, "sync run was cancelled at an item boundary", "Completed items and their receipt are preserved; rerun the sync command to continue")
	p := domain.NewProjection(r.command, summary)
	p.Status = "partial"
	setNonEmptyFacts(p.Facts, "run_id", r.receipt.RunID, "cancelled", "true", "remote_write", "false", "local_write", boolFact(r.receipt.LocalWrite), "completed_items", intFact(r.ctrl.itemsCompleted), "total_items", intFact(r.ctrl.itemsTotal))
	for k, v := range extraFacts {
		p.Facts[k] = v
	}
	p.Actions = acts("status", fmt.Sprintf("pinax sync logs status %s --vault %s --json", r.receipt.RunID, shellQuote(r.root)), "retry", fmt.Sprintf("pinax sync %s --target %s --vault %s --yes", strings.ToLower(strings.TrimPrefix(r.command, "sync.")), r.outputTarget, shellQuote(r.root)))
	rec, rpath, rerr := finishSyncRunWithFileEvents(r.root, r.receipt, r.plan, "cancelled", ce, p.Actions, r.pathPolicy, r.started, !r.ctrl.liveFileEvents)
	r.receipt = rec
	if rerr != nil {
		return errProj(r.command, rerr)
	}
	if err := writeCurrentSyncState(r.root, r.state, r.receipt, ""); err != nil {
		warnPersistFailure("sync state", err)
	}
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "done", Direction: string(r.direction), RunID: r.receipt.RunID, Status: "cancelled", RemoteWrite: false, LocalWrite: r.receipt.LocalWrite})
	p.Evidence, p.Data = []string{rpath}, map[string]any{"receipt": r.receipt, "completed_items": r.ctrl.itemsCompleted, "total_items": r.ctrl.itemsTotal}
	return p, nil
}
func newCloudSyncRun(ctx context.Context, command, root string, req SyncRequest, direction syncplan.Direction) (*cloudSyncRun, domain.Projection, error) {
	r := &cloudSyncRun{ctx: ctx, command: command, root: root, req: req, direction: direction, started: time.Now(), outputTarget: syncOutputTarget(req.Target), pathPolicy: syncops.NormalizePathPolicy(req.PathPolicy)}
	state, err := cloudStateForSync(root, req)
	if err != nil {
		p, pe := cloudStateErrorProjection(command, root, err)
		return nil, p, pe
	}
	r.state = state
	if gateErr := syncCapabilityGate(root); gateErr != nil {
		p := errorProjection(command, gateErr)
		p.Facts["remote_write"] = "false"
		return nil, p, gateErr
	}
	r.receipt = syncRunStart(command, direction, r.state, r.pathPolicy, r.outputTarget)
	if req.operationID != "" {
		r.receipt.OperationID, r.receipt.RunID = req.operationID, syncOperationRunID(req.operationID)
		r.receipt.RequestID = r.receipt.RunID
	}
	r.ctrl = newSyncJobControl(root, r.receipt, r.pathPolicy, req.LiveEvents)
	r.ctrl.emitAccepted(false)
	emitSyncEvent(req.LiveEvents, SyncEvent{Type: "progress", Phase: "scan", Direction: string(direction), RunID: r.receipt.RunID, Status: "running", RemoteWrite: false})
	if r.localManifest, err = buildLocalCloudManifest(root, r.state); err != nil {
		return nil, errorProjection(command, err), err
	}
	baseManifest, cachedRev, cacheErr := readCachedCloudManifest(root, r.state)
	if cacheErr != nil {
		return nil, errorProjection(command, cacheErr), cacheErr
	}
	r.baseManifest, r.baseRevision = baseManifest, trimmedOr(req.BaseRevision, cachedRev)
	if cachedRev != r.baseRevision {
		r.baseManifest = pinaxcloud.Manifest{SchemaVersion: pinaxcloud.ManifestSchemaVersion}
	}
	if isExecutableCloudState(r.state) && (direction == syncplan.DirectionPull && req.Yes && !req.DryRun || direction == syncplan.DirectionDiff || direction == syncplan.DirectionPush && req.DryRun) {
		emitSyncEvent(req.LiveEvents, SyncEvent{Type: "progress", Phase: "remote_head", Direction: string(direction), RunID: r.receipt.RunID, Status: "running"})
		if snap, serr := loadCloudRemoteSnapshot(ctx, root, r.state); serr != nil {
			if direction == syncplan.DirectionPull && req.Yes && !req.DryRun {
				return nil, errorProjection(command, serr), serr
			}
		} else {
			r.remoteSnapshot, r.remoteLoaded = snap, true
		}
	}
	remoteRev := firstNonEmpty(req.RemoteRevision, r.remoteSnapshot.RevisionID, r.baseRevision)
	if err := negotiateSyncManifestCapability(r.localManifest, r.remoteSnapshot.Manifest); err != nil {
		p := errorProjection(command, err)
		addCloudSyncFacts(&p, r.state, syncplan.Plan{})
		p.Facts["local_manifest_version"], p.Facts["remote_manifest_version"] = r.localManifest.SchemaVersion, r.remoteSnapshot.Manifest.SchemaVersion
		return nil, p, err
	}
	if r.localManifest.SchemaVersion != "" && r.baseManifest.SchemaVersion != r.localManifest.SchemaVersion {
		r.baseManifest = pinaxcloud.Manifest{SchemaVersion: r.localManifest.SchemaVersion}
	}
	r.plan, r.planErr = syncplan.BuildPlan(syncplan.Request{Direction: direction, Target: r.outputTarget, LocalManifest: r.localManifest, BaseManifest: r.baseManifest, RemoteManifest: r.remoteSnapshot.Manifest, BaseRevision: r.baseRevision, RemoteRevision: remoteRev, DryRun: req.DryRun, Yes: req.Yes})
	r.ctrl.itemsTotal = len(r.plan.Operations)
	emitSyncEvent(req.LiveEvents, SyncEvent{Type: "progress", Phase: "plan", Direction: string(direction), RunID: r.receipt.RunID, Completed: 0, Total: len(r.plan.Operations), Status: "planned", Facts: map[string]string{"scope": scPick(r.remoteLoaded, "remote-aware", "cached")}})
	localDiffPlan, localDiffErr := syncplan.BuildPlan(syncplan.Request{Direction: syncplan.DirectionDiff, Target: r.outputTarget, LocalManifest: r.localManifest, BaseManifest: r.baseManifest, RemoteManifest: r.remoteSnapshot.Manifest, BaseRevision: r.baseRevision, RemoteRevision: remoteRev, DryRun: true, Yes: true})
	r.localDiffPlan = localDiffPlan
	if localDiffErr != nil && r.planErr == nil {
		r.planErr = localDiffErr
	}
	return r, domain.Projection{}, nil
}
func (r *cloudSyncRun) attachViewAndDiff(p *domain.Projection, data map[string]any, plan syncplan.Plan, remoteManifest pinaxcloud.Manifest, opts syncOutputViewOptions) {
	opts.PathPolicy = r.pathPolicy
	attachSyncOutputView(p.Facts, data, buildSyncOutputView(plan, r.baseManifest, r.localManifest, remoteManifest, opts))
	if strings.EqualFold(strings.TrimSpace(r.req.Preview), "diff") {
		data["metadata_diff"] = buildSyncMetadataDiff(buildSyncOutputView(plan, r.baseManifest, r.localManifest, remoteManifest, syncOutputViewOptions{Scope: scPick(r.remoteLoaded, "remote-aware", "cached"), Result: "planned", PathPolicy: r.pathPolicy}))
	}
	if r.req.ContentDiff {
		data["content_diff"] = buildSyncContentDiff(r.root, plan, r.baseManifest, r.localManifest, remoteManifest, r.pathPolicy)
	}
	p.Data = data
}
func (r *cloudSyncRun) finishFailed(plan syncplan.Plan, ce *domain.CommandError, actions []domain.Action, scope string, addCloudFacts, addContentFacts bool, extraFacts map[string]string, extraData map[string]any) (domain.Projection, error) {
	p := domain.NewErrorProjection(r.command, ce)
	p.Actions = actions
	rec, rpath, rerr := finishSyncRun(r.root, r.receipt, plan, "failed", ce, p.Actions, r.pathPolicy, r.started)
	r.receipt = rec
	if rerr == nil {
		if err := writeCurrentSyncState(r.root, r.state, r.receipt, ""); err != nil {
			warnPersistFailure("sync state", err)
		}
		p.Facts["run_id"], p.Evidence = r.receipt.RunID, []string{rpath}
	}
	if addCloudFacts {
		addCloudSyncFacts(&p, r.state, plan)
		addCapsaBridgeFacts(&p, r.req.Target)
	}
	if addContentFacts {
		addCloudContentFacts(&p, r.localManifest)
	}
	for k, v := range extraFacts {
		p.Facts[k] = v
	}
	data := map[string]any{"plan": syncops.SanitizePlan(plan, r.pathPolicy), "receipt": r.receipt}
	for k, v := range extraData {
		data[k] = v
	}
	r.attachViewAndDiff(&p, data, plan, r.remoteSnapshot.Manifest, syncOutputViewOptions{Scope: scope, Result: "failed"})
	return p, ce
}
func (r *cloudSyncRun) finishApplied(summary, revisionID string, cacheManifest pinaxcloud.Manifest, actions []domain.Action, result string, data map[string]any) (domain.Projection, error) {
	p := domain.NewProjection(r.command, summary)
	p.Actions = actions
	if strings.TrimSpace(revisionID) != "" {
		if err := writeJSONAsset(filepath.Join(r.root, filepath.FromSlash(syncManifestCacheRel(revisionID))), cacheManifest); err != nil {
			return errProj(r.command, err)
		}
	}
	rec, rpath, rerr := finishSyncRunWithFileEvents(r.root, r.receipt, r.plan, "success", nil, p.Actions, r.pathPolicy, r.started, !r.ctrl.liveFileEvents)
	r.receipt = rec
	if rerr != nil {
		return errProj(r.command, rerr)
	}
	if err := writeCurrentSyncState(r.root, r.state, r.receipt, revisionID); err != nil {
		return errProj(r.command, err)
	}
	addCloudSyncFacts(&p, r.state, r.plan)
	addCapsaBridgeFacts(&p, r.req.Target)
	setNonEmptyFacts(p.Facts, "remote_checked", "true", "diff_scope", "remote-aware", "run_id", r.receipt.RunID, "revision_id", revisionID)
	p.Evidence = []string{rpath}
	data["plan"], data["receipt"] = syncops.SanitizePlan(r.plan, r.pathPolicy), r.receipt
	r.attachViewAndDiff(&p, data, r.plan, cacheManifest, syncOutputViewOptions{Scope: "remote-aware", Result: result, RemoteAfter: revisionID, LocalAfter: revisionID})
	return p, nil
}
func (r *cloudSyncRun) executeCloudPush() (domain.Projection, error) {
	if gateErr := syncManifestRemoteWriteGate(r.root); gateErr != nil {
		p := errorProjection(r.command, gateErr)
		p.Facts["remote_write"], p.Facts["local_write"] = "false", "false"
		p.Actions = acts("manifest_status", fmt.Sprintf("pinax sync manifest audit --vault %s --json", shellQuote(r.root)))
		return p, gateErr
	}
	if snap, uerr := loadCloudRemoteSnapshot(r.ctx, r.root, r.state); uerr == nil && cloudManifestContentEqual(r.localManifest, snap.Manifest) {
		if keys, kerr := pinaxcloud.DeriveKeychain(pinaxcloud.EncryptionSecretRef(r.state.Config)); kerr == nil && remoteSnapshotFullyUnderKey(r.ctx, snap, keys.Active.KeyID) {
			p := domain.NewProjection(r.command, "Remote is already up to date; nothing to push.")
			p.Actions = acts("diff", fmt.Sprintf("pinax sync diff --target %s --vault %s --json", r.outputTarget, shellQuote(r.root)))
			rec, _, rerr := finishSyncRun(r.root, r.receipt, r.plan, "success", nil, p.Actions, r.pathPolicy, r.started)
			r.receipt = rec
			if rerr != nil {
				return errProj(r.command, rerr)
			}
			if err := writeCurrentSyncState(r.root, r.state, r.receipt, snap.RevisionID); err != nil {
				return errProj(r.command, err)
			}
			emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "done", Direction: string(r.direction), RunID: r.receipt.RunID, Status: "up_to_date", RevisionID: snap.RevisionID})
			addCloudSyncFacts(&p, r.state, r.plan)
			addCapsaBridgeFacts(&p, r.req.Target)
			addCloudContentFacts(&p, r.localManifest)
			setNonEmptyFacts(p.Facts, "up_to_date", "true", "remote_checked", "true", "remote_write", "false", "run_id", r.receipt.RunID)
			r.attachViewAndDiff(&p, map[string]any{"plan": syncops.SanitizePlan(r.plan, r.pathPolicy), "up_to_date": true, "receipt": r.receipt}, r.plan, snap.Manifest, syncOutputViewOptions{Scope: "remote-aware", Result: "up_to_date", RemoteAfter: snap.RevisionID, LocalAfter: snap.RevisionID})
			return p, nil
		}
	}
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "transfer", Direction: string(r.direction), RunID: r.receipt.RunID, Total: len(r.plan.Operations), Status: "running", RemoteWrite: true})
	uploadStats := &cloudUploadStats{}
	rebaseResult, execErr := runCloudPushRebase(cloudRebasePlan{
		commit: func(base string) (cloudsync.CommitResult, error) {
			return executeCloudPush(r.ctx, r.root, r.state, r.localManifest, r.baseManifest, base, uploadStats, r.ctrl)
		},
		pull: func() (cloudRemoteSnapshot, error) {
			return loadCloudRemoteSnapshot(r.ctx, r.root, r.state)
		},
		localManifest: r.localManifest, baseManifest: r.baseManifest, baseRevision: r.baseRevision, yes: r.req.Yes,
	})
	if isCommandErrorCode(execErr, SyncCancelledErrorCode) {
		r.plan.RemoteWrite = false
		r.receipt.Counts["upload_blobs"] += int(uploadStats.Blobs)
		r.receipt.Counts["bytes_uploaded"] += int(uploadStats.Bytes)
		return r.projectCancelled("Sync push cancelled at an item boundary; uploaded blobs are recorded and reusable.", map[string]string{"upload_blobs": intFact(r.receipt.Counts["upload_blobs"]), "bytes_uploaded": intFact(r.receipt.Counts["bytes_uploaded"])})
	}
	if len(rebaseResult.Conflicts) > 0 {
		r.plan.RemoteWrite = false
		conflicts := make([]domain.SyncConflictEntry, 0, len(rebaseResult.Conflicts))
		for _, op := range rebaseResult.Conflicts {
			conflicts = append(conflicts, domain.SyncConflictEntry{File: op.Path, MainPath: op.Path})
		}
		ce := cmdErr("conflict_required", "sync push hit a content conflict after auto-rebase", fmt.Sprintf("Resolve conflicts with pinax sync conflicts list --vault %s, then rerun pinax sync push --yes", shellQuote(r.root)))
		return r.finishFailed(r.plan, ce, syncConflictActions(r.root, conflicts), "remote-aware", true, true, map[string]string{"conflicts": intFact(len(conflicts))}, map[string]any{"conflicts": conflicts})
	}
	if execErr != nil {
		r.plan.RemoteWrite = false
		return r.finishFailed(r.plan, commandErrorFromError(execErr), acts("doctor", fmt.Sprintf("pinax %s doctor --vault %s --json", syncConfigCommand(r.req.Target), shellQuote(r.root))), scPick(r.remoteLoaded, "remote-aware", "cached"), false, false, nil, nil)
	}
	commit := rebaseResult.Commit
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "commit", Direction: string(r.direction), RunID: r.receipt.RunID, Status: "running", RevisionID: commit.RevisionID, RemoteWrite: commit.RemoteWrite})
	r.plan.RemoteWrite, r.receipt.RemoteWrite, r.receipt.RevisionID, r.receipt.ManifestBlobID = commit.RemoteWrite, commit.RemoteWrite, commit.RevisionID, commit.ManifestBlobID
	if r.localManifest.SchemaVersion == pinaxcloud.ManifestSchemaVersionV2 && commit.RemoteWrite {
		if err := recordFirstV2RemoteRevision(r.root, commit.RevisionID); err != nil {
			return errProj(r.command, err)
		}
	}
	trashCount := 0
	for _, d := range r.localManifest.Deletes {
		if strings.TrimSpace(d.TrashBlobID) != "" {
			trashCount++
		}
	}
	r.receipt.Counts["blobs"], r.receipt.Counts["delete_markers"], r.receipt.Counts["trash_backup_blobs"] = len(r.localManifest.Entries)+trashCount, len(r.localManifest.Deletes), trashCount
	r.receipt.Counts["upload_blobs"] += int(uploadStats.Blobs)
	r.receipt.Counts["bytes_uploaded"] += int(uploadStats.Bytes)
	p, err := r.finishApplied("Capsa sync push completed through configured backend.", commit.RevisionID, r.localManifest, acts("logs", fmt.Sprintf("pinax sync logs show %s --vault %s --json", r.receipt.RunID, shellQuote(r.root))), "applied",
		map[string]any{"remote_write": commit.RemoteWrite, "revision_id": commit.RevisionID, "manifest_blob_id": commit.ManifestBlobID})
	if err != nil {
		return p, err
	}
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "done", Direction: string(r.direction), RunID: r.receipt.RunID, Status: "success", RevisionID: commit.RevisionID, RemoteWrite: r.receipt.RemoteWrite})
	addCloudContentFacts(&p, r.localManifest)
	if commit.RemoteWrite {
		p.Facts["durable_commit"] = "true"
	}
	p.Facts["local_write"] = "false"
	return p, nil
}
func (r *cloudSyncRun) executeCloudPull() (domain.Projection, error) {
	unpushed := 0
	for _, op := range r.localDiffPlan.Operations {
		if op.Kind == "delete_remote" {
			unpushed++
		}
	}
	if r.command == "sync.pull" && unpushed > 0 {
		ce := cmdErr("LOCAL_UNPUSHED_CHANGES", "local changes have not been pushed", fmt.Sprintf("Run pinax sync --target %s --yes to merge and push local moves before pulling again", r.outputTarget))
		return r.finishFailed(r.localDiffPlan, ce, acts("sync", fmt.Sprintf("pinax sync --target %s --vault %s --yes", r.outputTarget, shellQuote(r.root)), "diff", fmt.Sprintf("pinax sync diff --target %s --vault %s --json", r.outputTarget, shellQuote(r.root))), scPick(r.remoteLoaded, "remote-aware", "cached"), true, false, map[string]string{"local_unpushed_changes": intFact(unpushed)}, nil)
	}
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "transfer", Direction: string(r.direction), RunID: r.receipt.RunID, Total: len(r.plan.Operations), Status: "running"})
	pr, execErr := executeCloudPull(r.ctx, r.root, r.state, r.plan, r.remoteSnapshot, r.ctrl)
	if isCommandErrorCode(execErr, SyncCancelledErrorCode) {
		r.receipt.LocalWrite = pr.FilesApplied > 0 || pr.DeletesApplied > 0
		r.receipt.Counts["files_applied"], r.receipt.Counts["delete_markers_applied"] = pr.FilesApplied, pr.DeletesApplied
		return r.projectCancelled("Sync pull cancelled at an item boundary; applied files are preserved on disk.", map[string]string{"files_applied": intFact(pr.FilesApplied), "delete_markers_applied": intFact(pr.DeletesApplied)})
	}
	if execErr != nil {
		return r.finishFailed(r.plan, commandErrorFromError(execErr), acts("doctor", fmt.Sprintf("pinax %s doctor --vault %s --json", syncConfigCommand(r.req.Target), shellQuote(r.root))), scPick(r.remoteLoaded, "remote-aware", "cached"), false, false, nil, nil)
	}
	r.receipt.LocalWrite = pr.FilesApplied > 0 || pr.DeletesApplied > 0
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "apply", Direction: string(r.direction), RunID: r.receipt.RunID, Completed: pr.FilesApplied + pr.DeletesApplied, Total: len(r.plan.Operations), Status: "running", LocalWrite: r.receipt.LocalWrite})
	r.receipt.RevisionID, r.receipt.ManifestBlobID = pr.RevisionID, pr.ManifestBlobID
	r.receipt.Counts["files_applied"], r.receipt.Counts["delete_markers_applied"], r.receipt.Counts["conflicts"] = pr.FilesApplied, pr.DeletesApplied, len(pr.Conflicts)
	actions := acts("logs", fmt.Sprintf("pinax sync logs show %s --vault %s --json", r.receipt.RunID, shellQuote(r.root)))
	if len(pr.Conflicts) > 0 {
		actions = append(actions, syncConflictActions(r.root, pr.Conflicts)...)
	}
	upToDate := pr.FilesApplied == 0 && pr.DeletesApplied == 0 && len(pr.Conflicts) == 0 && cloudManifestContentEqual(r.localManifest, pr.Manifest)
	p, err := r.finishApplied(scPick(upToDate, "Remote is already up to date; nothing to pull.", "Capsa sync pull completed through configured backend."), pr.RevisionID, pr.Manifest, actions, scPick(upToDate, "up_to_date", "applied"),
		map[string]any{"remote_write": false, "files_applied": pr.FilesApplied, "delete_markers_applied": pr.DeletesApplied, "revision_id": pr.RevisionID, "manifest_blob_id": pr.ManifestBlobID, "conflicts": pr.Conflicts})
	if err != nil {
		return p, err
	}
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "verify", Direction: string(r.direction), RunID: r.receipt.RunID, Status: "success", RevisionID: pr.RevisionID, LocalWrite: r.receipt.LocalWrite})
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "done", Direction: string(r.direction), RunID: r.receipt.RunID, Status: "success", RevisionID: pr.RevisionID, LocalWrite: r.receipt.LocalWrite})
	setNonEmptyFacts(p.Facts, "files_applied", intFact(pr.FilesApplied), "delete_markers_applied", intFact(pr.DeletesApplied), "conflicts", intFact(len(pr.Conflicts)), "local_write", boolFact(r.receipt.LocalWrite), "up_to_date", scPick(upToDate, "true", ""))
	addSyncConflictFacts(&p, pr.Conflicts)
	return p, nil
}
func (r *cloudSyncRun) projectPlanOnly() (domain.Projection, error) {
	p, status := domain.NewProjection(r.command, "Capsa sync plan generated; real remote writes are not wired yet."), "success"
	if r.plan.RequiresApproval {
		status, p.Status = "approval_required", "failed"
	}
	if r.direction == syncplan.DirectionPush && r.req.Yes && !r.req.DryRun {
		r.plan.RemoteWrite, status, p.Status, p.Facts["blocked_by"] = false, "partial", "partial", "cloud_api_unimplemented"
		p.Actions = acts("handoff", fmt.Sprintf("pinax sync diff --target %s --vault %s --json", r.outputTarget, shellQuote(r.root)))
	}
	if len(p.Actions) == 0 {
		p.Actions = acts("logs", fmt.Sprintf("pinax sync logs list --vault %s --json", shellQuote(r.root)))
	}
	var ce *domain.CommandError
	if status == "approval_required" {
		ce = cmdErr("approval_required", "sync requires approval", "Rerun with --yes or --dry-run")
	}
	rec, rpath, rerr := finishSyncRun(r.root, r.receipt, r.plan, status, ce, p.Actions, r.pathPolicy, r.started)
	r.receipt = rec
	if rerr != nil {
		return errProj(r.command, rerr)
	}
	if err := writeCurrentSyncState(r.root, r.state, r.receipt, ""); err != nil {
		warnPersistFailure("sync state", err)
	}
	emitSyncEvent(r.req.LiveEvents, SyncEvent{Type: "progress", Phase: "done", Direction: string(r.direction), RunID: r.receipt.RunID, Status: status, RemoteWrite: r.receipt.RemoteWrite, LocalWrite: r.receipt.LocalWrite})
	addCloudSyncFacts(&p, r.state, r.plan)
	addCapsaBridgeFacts(&p, r.req.Target)
	addCloudContentFacts(&p, r.localManifest)
	setNonEmptyFacts(p.Facts, "remote_checked", boolFact(r.remoteLoaded), "diff_scope", scPick(r.remoteLoaded, "remote-aware", "cached"), "run_id", r.receipt.RunID)
	p.Evidence = []string{rpath}
	r.attachViewAndDiff(&p, map[string]any{"plan": syncops.SanitizePlan(r.plan, r.pathPolicy), "blocked_by": p.Facts["blocked_by"], "receipt": r.receipt}, r.plan, r.remoteSnapshot.Manifest, syncOutputViewOptions{Scope: scPick(r.remoteLoaded, "remote-aware", "cached"), Result: scPick(status == "partial", "partial", scPick(status == "failed", "failed", "planned"))})
	return p, nil
}
func buildSyncOutputView(plan syncplan.Plan, base, local, remote pinaxcloud.Manifest, opts syncOutputViewOptions) syncOutputView {
	view := syncOutputView{
		SchemaVersion: syncOutputViewSchemaVersion, Direction: string(plan.Direction), Scope: trimmedOr(opts.Scope, "cached"), Result: trimmedOr(opts.Result, "planned"),
		Revisions: syncOutputRevisions{Base: plan.BaseRevision, RemoteBefore: plan.RemoteRevision, RemoteAfter: opts.RemoteAfter, LocalAfter: opts.LocalAfter},
	}
	toMap := func(m pinaxcloud.Manifest) map[string]syncOutputManifestEntry {
		out := make(map[string]syncOutputManifestEntry, len(m.Entries))
		for _, e := range m.Entries {
			if k := firstNonEmpty(e.ObjectID, e.PathHash, e.Path); k != "" {
				out[k] = syncOutputManifestEntry{Key: k, Path: e.Path, ObjectID: e.ObjectID, BlobID: e.BlobID, RevisionID: e.RevisionID, Size: e.Size}
			}
		}
		return out
	}
	baseE, localE, remoteE := toMap(base), toMap(local), toMap(remote)
	findEntry := func(op syncplan.Operation) syncOutputManifestEntry {
		if op.ObjectID != "" {
			if e, ok := localE[op.ObjectID]; ok {
				return e
			}
			if e, ok := remoteE[op.ObjectID]; ok {
				return e
			}
		}
		for _, m := range []map[string]syncOutputManifestEntry{localE, remoteE} {
			for _, e := range m {
				if e.Path == op.Path || e.Path == op.ToPath || e.Path == op.FromPath {
					return e
				}
			}
		}
		return syncOutputManifestEntry{}
	}
	changes, changedKeys := make([]syncOutputChange, 0, len(plan.Operations)), make(map[string]struct{})
	for _, op := range plan.Operations {
		if op.Kind == "upload_manifest" || op.Kind == "download_manifest" {
			continue
		}
		entry := findEntry(op)
		ek := firstNonEmpty(op.ObjectID, entry.Key, op.Path)
		var code, side string
		switch op.Kind {
		case "move":
			code, side = "R", "both"
		case "conflict", "revision_conflict", "path_collision":
			code, side = "C", "both"
		case "delete_local", "delete_remote":
			code, side = "D", scPick(op.Kind == "delete_remote", "local", "remote")
		case "upload_blob", "download_blob":
			_, inBase := baseE[ek]
			code, side = scPick(inBase, "M", "A"), scPick(op.Kind == "upload_blob", "local", "remote")
		default:
			continue
		}
		state := scPick(code == "C" || view.Result == "conflict", "conflict", scPick(view.Result == "applied" || view.Result == "up_to_date", "applied", scPick(view.Result == "failed" || view.Result == "partial", "failed", "planned")))
		changes = append(changes, syncOutputChange{Code: code, State: state, Operation: op.Kind, Side: side, Path: syncops.RedactPath(scPick(op.Path == "", op.ToPath, op.Path), opts.PathPolicy), FromPath: syncops.RedactPath(op.FromPath, opts.PathPolicy), ToPath: syncops.RedactPath(op.ToPath, opts.PathPolicy), SizeBytes: entry.Size})
		changedKeys[ek] = struct{}{}
		*map[string]*int{"A": &view.Counts.Added, "M": &view.Counts.Modified, "D": &view.Counts.Deleted, "R": &view.Counts.Renamed, "C": &view.Counts.Conflicts}[code]++
		if op.Kind == "upload_blob" {
			view.Bytes.Uploaded += entry.Size
		} else if op.Kind == "download_blob" {
			view.Bytes.Downloaded += entry.Size
		}
	}
	unchanged := 0
	for k, l := range localE {
		if r, ok := remoteE[k]; ok && l.BlobID == r.BlobID && l.RevisionID == r.RevisionID {
			if _, c := changedKeys[k]; !c {
				unchanged++
			}
		}
	}
	view.Counts.Unchanged = scPick(unchanged > 0, unchanged, scPick(len(remoteE) == 0 && len(localE) == 0, len(baseE), 0))
	view.Counts.Total = len(changes) + view.Counts.Unchanged
	sort.SliceStable(changes, func(i, j int) bool {
		l, r := firstNonEmpty(changes[i].Path, changes[i].ToPath, changes[i].FromPath), firstNonEmpty(changes[j].Path, changes[j].ToPath, changes[j].FromPath)
		return scPick(l == r, changes[i].Code < changes[j].Code, l < r)
	})
	view.Changes, view.Total, view.Shown = changes, len(changes), len(changes)
	return view
}
func attachSyncOutputView(facts map[string]string, data map[string]any, view syncOutputView) {
	facts["sync.result"], facts["sync.scope"] = view.Result, view.Scope
	facts["sync.added"], facts["sync.modified"], facts["sync.deleted"] = intFact(view.Counts.Added), intFact(view.Counts.Modified), intFact(view.Counts.Deleted)
	facts["sync.renamed"], facts["sync.conflicts"], facts["sync.unchanged"], facts["sync.total"] = intFact(view.Counts.Renamed), intFact(view.Counts.Conflicts), intFact(view.Counts.Unchanged), intFact(view.Counts.Total)
	facts["sync.bytes_uploaded"], facts["sync.bytes_downloaded"] = fmt.Sprint(view.Bytes.Uploaded), fmt.Sprint(view.Bytes.Downloaded)
	data["sync_view"] = view
}
func buildSyncMetadataDiff(view syncOutputView) map[string]any {
	return map[string]any{
		"format":       "unified",
		"lines":        []string{"--- local/base", "+++ remote/head", "- revision: " + firstNonEmpty(view.Revisions.Base, "(none)"), "+ revision: " + firstNonEmpty(view.Revisions.RemoteAfter, view.Revisions.RemoteBefore, "(none)"), fmt.Sprintf("@@ changes %d @@", len(view.Changes))},
		"change_count": len(view.Changes),
	}
}
func buildSyncContentDiff(root string, plan syncplan.Plan, base, local, remote pinaxcloud.Manifest, pathPolicy string) syncContentDiffPayload {
	readBlob := func(m pinaxcloud.Manifest, p string) []byte {
		for _, e := range m.Entries {
			if (e.Path == p || e.PathHash == p) && e.BlobID != "" {
				b, _ := os.ReadFile(filepath.Join(root, ".pinax", "cloud", "blob-cache", e.BlobID))
				return b
			}
		}
		return nil
	}
	readLocal := func(m pinaxcloud.Manifest, p string) []byte {
		if tp := strings.TrimSpace(p); tp != "" {
			if full, err := safeJoin(root, tp); err == nil {
				if b, err := os.ReadFile(full); err == nil {
					return b
				}
			}
		}
		return readBlob(m, p)
	}
	dBytes := func(ls []string) (n int) {
		for _, l := range ls {
			n += len(l) + 1
		}
		return n
	}
	truncLines := func(ls []string, lim int) []string {
		if lim <= 0 {
			return nil
		}
		tot, out := 0, make([]string, 0, len(ls))
		for _, l := range ls {
			if tot+len(l)+1 > lim {
				break
			}
			out, tot = append(out, l), tot+len(l)+1
		}
		return scPick(len(out) == 0, []string{fmt.Sprintf("... diff truncated at %d bytes", lim)}, out)
	}
	splitRedact := func(raw []byte) []string {
		sc, ls := bufio.NewScanner(bytes.NewReader(raw)), make([]string, 0)
		for sc.Scan() {
			ls = append(ls, scPick(sensitiveDiffLine.MatchString(sc.Text()), "[REDACTED]", sc.Text()))
		}
		if len(ls) == 0 && len(raw) > 0 {
			ls = []string{scPick(sensitiveDiffLine.MatchString(string(raw)), "[REDACTED]", string(raw))}
		}
		return ls
	}
	payload := syncContentDiffPayload{SchemaVersion: "pinax.sync.content-diff.v1"}
	for _, op := range plan.Operations {
		if op.Kind == "upload_manifest" || op.Kind == "download_manifest" {
			continue
		}
		if len(payload.Files) >= syncContentDiffFileLimit {
			payload.Truncated = true
			continue
		}
		p := scPick(op.Path == "", op.ToPath, op.Path)
		var before, after []byte
		switch op.Kind {
		case "move":
			before, after = readLocal(base, op.FromPath), readLocal(local, op.ToPath)
		case "delete_remote":
			before = readLocal(local, p)
		case "delete_local", "download_blob":
			before, after = readLocal(local, p), readBlob(remote, p)
		case "upload_blob", "conflict", "revision_conflict", "path_collision":
			before, after = readBlob(base, p), readLocal(local, p)
		}
		if bytes.Equal(before, after) {
			continue
		}
		dp := scPick(op.FromPath != "" && op.ToPath != "", op.FromPath+" -> "+op.ToPath, p)
		dp = scPick(strings.EqualFold(strings.TrimSpace(pathPolicy), "omitted"), "", scPick(strings.EqualFold(strings.TrimSpace(pathPolicy), "hash"), syncops.RedactPath(dp, pathPolicy), dp))
		before, after = before[:min(len(before), syncContentDiffFileBytes)], after[:min(len(after), syncContentDiffFileBytes)]
		ol, nl := splitRedact(before), splitRedact(after)
		hunks := make([]string, 1, 1+len(ol)+len(nl))
		hunks[0] = "@@"
		for _, l := range ol {
			hunks = append(hunks, "-"+l)
		}
		for _, l := range nl {
			hunks = append(hunks, "+"+l)
		}
		trunc := len(before) >= syncContentDiffFileBytes || len(after) >= syncContentDiffFileBytes
		if dBytes(hunks) > syncContentDiffFileBytes {
			hunks, trunc = truncLines(hunks, syncContentDiffFileBytes), true
		}
		f := syncContentDiffFile{Path: dp, Hunks: hunks, Added: len(nl), Removed: len(ol), LineCount: len(hunks), Bytes: dBytes(hunks), Truncated: trunc}
		if f.Bytes == 0 && len(f.Hunks) == 0 {
			continue
		}
		if rem := syncContentDiffRunBytes - payload.TotalBytes; rem <= 0 {
			payload.Truncated = true
			break
		} else if f.Bytes > rem {
			f.Hunks = truncLines(f.Hunks, rem)
			f.Bytes, f.Truncated, payload.Truncated = dBytes(f.Hunks), true, true
		}
		payload.Files, payload.TotalBytes, payload.TotalLines = append(payload.Files, f), payload.TotalBytes+f.Bytes, payload.TotalLines+f.LineCount
	}
	payload.FileCount, payload.Shown = len(payload.Files), len(payload.Files)
	return payload
}
