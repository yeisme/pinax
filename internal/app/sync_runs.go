package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/app/syncdaemon"
	"github.com/yeisme/pinax/internal/app/syncops"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	pinaxcloud "github.com/yeisme/pinax/internal/remote"
	syncplan "github.com/yeisme/pinax/internal/sync"
)

const (
	syncRunSchemaVersion   = "pinax.sync_run.v1"
	syncStateSchemaVersion = "pinax.sync_state.v1"
	syncClaimSchemaVersion = "pinax.sync_claim.v1"
	syncClaimStaleAfter    = time.Hour
	SyncCancelledErrorCode = "sync_cancelled"
)

type SyncEvent struct {
	Type           string            `json:"type"`
	Phase          string            `json:"phase"`
	Direction      string            `json:"direction,omitempty"`
	RunID          string            `json:"run_id,omitempty"`
	Completed      int               `json:"completed,omitempty"`
	Total          int               `json:"total,omitempty"`
	BytesCompleted int64             `json:"bytes_completed,omitempty"`
	BytesTotal     int64             `json:"bytes_total,omitempty"`
	Operation      string            `json:"operation,omitempty"`
	ChangeCode     string            `json:"change_code,omitempty"`
	Path           string            `json:"path,omitempty"`
	PathHash       string            `json:"path_hash,omitempty"`
	Status         string            `json:"status,omitempty"`
	RevisionID     string            `json:"revision_id,omitempty"`
	RemoteWrite    bool              `json:"remote_write"`
	LocalWrite     bool              `json:"local_write"`
	Facts          map[string]string `json:"facts,omitempty"`
}
type SyncEventSink func(SyncEvent)
type SyncRunReceipt struct {
	OperationID          string               `json:"operation_id,omitempty"`
	SchemaVersion        string               `json:"schema_version"`
	RunID                string               `json:"run_id"`
	Command              string               `json:"command"`
	Target               string               `json:"target"`
	Direction            string               `json:"direction"`
	Status               string               `json:"status"`
	RemoteWrite          bool                 `json:"remote_write"`
	LocalWrite           bool                 `json:"local_write"`
	BackendKind          string               `json:"backend_kind"`
	Transport            string               `json:"transport"`
	WorkspaceID          string               `json:"workspace_id"`
	VaultID              string               `json:"vault_id"`
	DeviceID             string               `json:"device_id"`
	RequestID            string               `json:"request_id"`
	BaseRevision         string               `json:"base_revision"`
	RemoteRevisionBefore string               `json:"remote_revision_before"`
	RevisionID           string               `json:"revision_id"`
	ManifestBlobID       string               `json:"manifest_blob_id"`
	Counts               map[string]int       `json:"counts"`
	TimingsMS            map[string]int64     `json:"timings_ms"`
	Error                *domain.CommandError `json:"error"`
	Actions              []domain.Action      `json:"actions"`
	Redaction            SyncRunRedaction     `json:"redaction"`
	Operations           []syncplan.Operation `json:"operations,omitempty"`
	CreatedAt            string               `json:"created_at"`
}
type SyncRunRedaction struct {
	PathPolicy   string `json:"path_policy"`
	SecretPolicy string `json:"secret_policy"`
}
type currentSyncState struct {
	SchemaVersion      string `json:"schema_version"`
	Target             string `json:"target"`
	BackendKind        string `json:"backend_kind"`
	Endpoint           string `json:"endpoint"`
	WorkspaceID        string `json:"workspace_id"`
	VaultID            string `json:"vault_id"`
	DeviceID           string `json:"device_id"`
	LastSyncedRevision string `json:"last_synced_revision,omitempty"`
	LastManifestBlobID string `json:"last_manifest_blob_id,omitempty"`
	LastManifestCache  string `json:"last_manifest_cache,omitempty"`
	LastKeyID          string `json:"last_key_id,omitempty"`
	LastSyncRunID      string `json:"last_sync_run_id"`
	LastDirection      string `json:"last_direction"`
	LastStatus         string `json:"last_status"`
	UpdatedAt          string `json:"updated_at"`
}
type syncRunRecord struct {
	Receipt SyncRunReceipt `json:"receipt"`
	Path    string         `json:"path"`
}
type syncScopeClaim struct {
	SchemaVersion string `json:"schema_version"`
	Scope         string `json:"scope"`
	RunID         string `json:"run_id"`
	Command       string `json:"command"`
	PID           int    `json:"pid"`
	Host          string `json:"host"`
	StartedAt     string `json:"started_at"`
}
type syncJobControl struct {
	root, runID, command, direction, backend, policy string
	sink                                             SyncEventSink
	liveFileEvents                                   bool
	itemsCompleted, itemsTotal                       int
}
type SyncConflictsListRequest struct{ VaultPath string }
type SyncConflictFileRequest struct{ VaultPath, File string }
type SyncConflictResolveRequest struct {
	Operation                  RemoteOperationIdentity
	operationID                string
	VaultPath, File            string
	KeepLocal, KeepRemote, Yes bool
	MergedPath                 string
}
type SyncStatusRequest struct{ VaultPath string }

func emitSyncEvent(sink SyncEventSink, event SyncEvent) {
	if sink != nil {
		sink(event)
	}
}
func syncVaultID(state pinaxcloud.State) string {
	if strings.TrimSpace(state.Config.WorkspaceID) != "" {
		return syncops.SanitizeString(state.Config.WorkspaceID)
	}
	sum := sha256.Sum256([]byte(state.Config.Endpoint + "|" + state.Config.WorkspaceID))
	return "vault_" + hex.EncodeToString(sum[:])[:16]
}
func syncRunStart(command string, direction syncplan.Direction, state pinaxcloud.State, pathPolicy, target string) SyncRunReceipt {
	now, ot := time.Now().UTC(), syncOutputTarget(target)
	ts, ep := now.Format("20060102T150405.000000000"), strings.TrimSpace(state.Config.Endpoint)
	tr := scPick(strings.HasPrefix(ep, "file://"), "file", scPick(strings.HasPrefix(ep, "s3://") || state.Config.BackendKind == "s3-direct", "s3", scPick(strings.HasPrefix(ep, "rclone://") || state.Config.BackendKind == "rclone-direct", "rclone", "server")))
	return SyncRunReceipt{
		SchemaVersion: syncRunSchemaVersion, RunID: "sync_" + ts, Command: command, Target: ot, Direction: string(direction),
		Status: "success", BackendKind: directBackendKind(state), Transport: tr,
		WorkspaceID: syncops.SanitizeString(state.Config.WorkspaceID), VaultID: syncVaultID(state),
		DeviceID: syncops.SanitizeString(state.Config.DeviceID), RequestID: "pinax-" + ts,
		Counts: map[string]int{}, TimingsMS: map[string]int64{}, Actions: []domain.Action{},
		Redaction: SyncRunRedaction{PathPolicy: syncops.NormalizePathPolicy(pathPolicy), SecretPolicy: ot}, CreatedAt: now.Format(time.RFC3339),
	}
}
func writeSyncRunReceipt(root string, r SyncRunReceipt) (string, error) {
	r.WorkspaceID, r.DeviceID, r.RequestID = syncops.SanitizeString(r.WorkspaceID), syncops.SanitizeString(r.DeviceID), syncops.SanitizeString(r.RequestID)
	if r.Counts == nil {
		r.Counts = map[string]int{}
	}
	if r.TimingsMS == nil {
		r.TimingsMS = map[string]int64{}
	}
	t, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		t = time.Now().UTC()
	}
	path := filepath.Join(root, ".pinax", "sync-runs", t.Format("2006"), t.Format("01"), r.RunID+".json")
	return filepath.ToSlash(strings.TrimPrefix(path, root+string(os.PathSeparator))), writeJSONAsset(path, r)
}
func writeCurrentSyncState(root string, state pinaxcloud.State, r SyncRunReceipt, syncedRevision string) error {
	prev, _ := readCurrentSyncState(root)
	syncedRevision, manifestBlobID, manifestCache := trimmedOr(syncedRevision, prev.LastSyncedRevision), trimmedOr(r.ManifestBlobID, prev.LastManifestBlobID), prev.LastManifestCache
	if strings.TrimSpace(syncedRevision) != "" {
		if cand := syncManifestCacheRel(syncedRevision); func() bool { _, err := os.Stat(filepath.Join(root, filepath.FromSlash(cand))); return err == nil }() {
			manifestCache = cand
		}
	}
	return writeJSONAsset(filepath.Join(root, ".pinax", "sync-state.json"), currentSyncState{
		SchemaVersion: syncStateSchemaVersion, Target: syncOutputTarget(r.Target), BackendKind: directBackendKind(state),
		Endpoint: syncops.SanitizeString(state.Config.Endpoint), WorkspaceID: syncops.SanitizeString(state.Config.WorkspaceID),
		VaultID: syncVaultID(state), DeviceID: syncops.SanitizeString(state.Config.DeviceID),
		LastSyncedRevision: syncops.SanitizeString(syncedRevision), LastManifestBlobID: syncops.SanitizeString(manifestBlobID),
		LastManifestCache: syncops.SanitizeString(manifestCache), LastKeyID: syncops.SanitizeString(pinaxcloud.KeyID(pinaxcloud.EncryptionSecretRef(state.Config))),
		LastSyncRunID: r.RunID, LastDirection: r.Direction, LastStatus: r.Status, UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	})
}
func readCurrentSyncState(root string) (currentSyncState, error) {
	b, err := os.ReadFile(filepath.Join(root, ".pinax", "sync-state.json"))
	if err != nil {
		return currentSyncState{}, err
	}
	var st currentSyncState
	return st, json.Unmarshal(b, &st)
}
func finishSyncRun(root string, r SyncRunReceipt, plan syncplan.Plan, status string, ce *domain.CommandError, actions []domain.Action, pathPolicy string, started time.Time) (SyncRunReceipt, string, error) {
	return finishSyncRunWithFileEvents(root, r, plan, status, ce, actions, pathPolicy, started, true)
}
func finishSyncRunWithFileEvents(root string, r SyncRunReceipt, plan syncplan.Plan, status string, ce *domain.CommandError, actions []domain.Action, pathPolicy string, started time.Time, includeFileEvents bool) (SyncRunReceipt, string, error) {
	r.Status, r.BaseRevision, r.RemoteRevisionBefore, r.RemoteWrite = status, syncops.SanitizeString(plan.BaseRevision), syncops.SanitizeString(plan.RemoteRevision), plan.RemoteWrite
	counts := map[string]int{}
	for k, v := range r.Counts {
		counts[k] = v
	}
	counts["operations"], counts["conflicts"] = len(plan.Operations), len(plan.ConflictQueue)
	for _, k := range []string{"added", "modified", "deleted", "renamed", "bytes_uploaded", "bytes_downloaded"} {
		if _, ok := counts[k]; !ok {
			counts[k] = 0
		}
	}
	for _, op := range plan.Operations {
		switch op.Kind {
		case "upload_blob", "download_blob":
			counts[scPick(op.Kind == "upload_blob", "upload_blobs", "download_blobs")]++
			counts[scPick(op.BaseRevision == "", "added", "modified")]++
		case "delete_local", "delete_remote":
			counts["deleted"]++
		case "move":
			counts["renamed"]++
		case "conflict":
			counts["conflicts"]++
		}
	}
	r.Counts, r.TimingsMS["total"] = counts, time.Since(started).Milliseconds()
	if ce != nil {
		r.Error = cmdErr(syncops.SanitizeString(ce.Code), syncops.SanitizeString(ce.Message), syncops.SanitizeString(ce.Hint))
	} else {
		r.Error = nil
	}
	r.Actions = make([]domain.Action, 0, len(actions))
	for _, a := range actions {
		r.Actions = append(r.Actions, act(syncops.SanitizeString(a.Name), syncops.SanitizeString(a.Command)))
	}
	r.Operations = syncops.SanitizeOperations(plan.Operations, pathPolicy)
	path, err := writeSyncRunReceipt(root, r)
	if err != nil {
		return r, path, err
	}
	return r, path, appendSyncRunEvents(root, r, includeFileEvents)
}
func appendSyncRunEvents(root string, r SyncRunReceipt, includeFileEvents bool) error {
	if includeFileEvents {
		for _, op := range r.Operations {
			if op.Kind == "upload_manifest" || op.Kind == "download_manifest" {
				continue
			}
			st := scPick(op.Status == "conflict" || r.Status == "conflict", "conflict", scPick(r.Status == "success", "applied", scPick(r.Status == "failed" || r.Status == "partial", "failed", "planned")))
			facts := map[string]string{"run_id": r.RunID, "command": r.Command, "direction": r.Direction, "backend_kind": r.BackendKind, "kind": op.Kind, "operation_status": op.Status, "change_state": st}
			setNonEmptyFacts(facts, "path", op.Path, "path_hash", op.PathHash, "from_path", op.FromPath, "to_path", op.ToPath, "object_kind", op.ObjectKind, "change_code", syncRunOperationChangeCode(op))
			if err := appendEvent(root, "sync.file", r.Status, facts); err != nil {
				return err
			}
		}
	}
	facts := map[string]string{"run_id": r.RunID, "command": r.Command, "direction": r.Direction, "backend_kind": r.BackendKind, "remote_write": boolFact(r.RemoteWrite), "conflicts": intFact(r.Counts["conflicts"])}
	setNonEmptyFacts(facts, "revision_id", r.RevisionID)
	if r.Error != nil {
		facts["error_code"] = r.Error.Code
	}
	return appendEvent(root, "sync.run", r.Status, facts)
}
func syncRunOperationChangeCode(op syncplan.Operation) string {
	switch op.Kind {
	case "upload_blob", "download_blob":
		return scPick(op.BaseRevision == "", "A", "M")
	case "delete_local", "delete_remote":
		return "D"
	case "move":
		return "R"
	case "conflict", "revision_conflict", "path_collision":
		return "C"
	default:
		return ""
	}
}
func writeApprovalRequiredSyncRun(root string, req SyncRequest, command string, direction syncplan.Direction, ce *domain.CommandError, p *domain.Projection) (err error) {
	defer scCatch(&err)
	state := scVal(cloudStateForSync(root, req))
	started, policy, ot := time.Now(), syncops.NormalizePathPolicy(req.PathPolicy), syncOutputTarget(req.Target)
	plan := syncplan.Plan{SchemaVersion: syncplan.PlanSchemaVersion, Status: "approval_required", Direction: direction, Target: ot, DryRun: req.DryRun, RequiresApproval: true}
	if p.Actions == nil {
		p.Actions = acts("dry_run", fmt.Sprintf("pinax %s --target %s --dry-run --vault %s --json", strings.ReplaceAll(command, ".", " "), ot, shellQuote(root)))
	}
	rec, rpath, ferr := finishSyncRun(root, syncRunStart(command, direction, state, policy, ot), plan, "approval_required", ce, p.Actions, policy, started)
	scOK(ferr)
	if err := writeCurrentSyncState(root, state, rec, ""); err != nil {
		warnPersistFailure("sync state", err)
	}
	setNonEmptyFacts(p.Facts, "run_id", rec.RunID, "remote_write", "false", "target", ot)
	addCapsaBridgeFacts(p, req.Target)
	p.Evidence, p.Data = []string{rpath}, map[string]any{"receipt": rec}
	return nil
}
func readSyncRunReceipts(root string) ([]syncRunRecord, error) {
	base, records := filepath.Join(root, ".pinax", "sync-runs"), []syncRunRecord{}
	if _, err := os.Stat(base); err != nil {
		return scPick(os.IsNotExist(err), records, nil), scPick(os.IsNotExist(err), nil, err)
	}
	if err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".json" {
			return err
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		var rec SyncRunReceipt
		if err := json.Unmarshal(b, &rec); err != nil {
			return err
		}
		if rec.SchemaVersion == syncRunSchemaVersion {
			records = append(records, syncRunRecord{Receipt: rec, Path: path})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Receipt.CreatedAt > records[j].Receipt.CreatedAt })
	return records, nil
}
func findSyncRunReceipt(root, runID string) (syncRunRecord, error) {
	records, err := readSyncRunReceipts(root)
	if err != nil {
		return syncRunRecord{}, err
	}
	for _, rec := range records {
		if rec.Receipt.RunID == runID {
			return rec, nil
		}
	}
	return syncRunRecord{}, cmdErr("sync_run_not_found", "sync run receipt was not found", "Run pinax sync status --json")
}
func syncScopeClaimPath(root, scope string) string {
	return filepath.Join(root, ".pinax", "sync-jobs", "claims", syncops.SanitizeString(scope)+".json")
}
func claimSyncScope(root, scope, runID, command string) error {
	if scope = strings.TrimSpace(scope); scope == "" {
		return nil
	}
	path := syncScopeClaimPath(root, scope)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) <= syncClaimStaleAfter {
		return cmdErr("sync_scope_busy", fmt.Sprintf("sync scope %q is already claimed", scope), "Wait for the active sync run to finish")
	}
	claim := syncScopeClaim{SchemaVersion: syncClaimSchemaVersion, Scope: syncops.SanitizeString(scope), RunID: syncops.SanitizeString(runID), Command: syncops.SanitizeString(command), PID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339)}
	return writeJSONAsset(path, claim)
}
func releaseSyncScope(root, scope, _ string) {
	if scope = strings.TrimSpace(scope); scope != "" {
		_ = os.Remove(syncScopeClaimPath(root, scope))
	}
}
func newSyncJobControl(root string, r SyncRunReceipt, policy string, sink SyncEventSink) *syncJobControl {
	return &syncJobControl{root: root, runID: r.RunID, command: r.Command, direction: r.Direction, backend: r.BackendKind, policy: syncops.NormalizePathPolicy(policy), sink: sink}
}
func (c *syncJobControl) cancelled() bool { return false }
func (c *syncJobControl) cancelledError() error {
	return cmdErr(SyncCancelledErrorCode, "sync run was cancelled at an item boundary", "Completed items and their receipt are preserved; rerun the sync command to continue")
}
func (c *syncJobControl) emitItem(kind, path, pathHash, changeCode, changeState string) {
	if c == nil {
		return
	}
	c.itemsCompleted++
	c.liveFileEvents = true
	redacted, hash := syncops.RedactPath(path, c.policy), syncops.RedactPath(pathHash, c.policy)
	facts := map[string]string{"run_id": c.runID, "command": c.command, "direction": c.direction, "backend_kind": c.backend, "kind": kind, "operation_status": "applied", "change_state": changeState}
	setNonEmptyFacts(facts, "path", redacted, "path_hash", hash, "change_code", changeCode)
	appendEventWarned(c.root, "sync.file", "running", facts)
	emitSyncEvent(c.sink, SyncEvent{Type: "progress", Phase: "item", Direction: c.direction, RunID: c.runID, Completed: c.itemsCompleted, Total: c.itemsTotal, Operation: kind, ChangeCode: changeCode, Path: redacted, PathHash: hash, Status: "applied", RemoteWrite: c.direction == string(syncplan.DirectionPush), LocalWrite: c.direction == string(syncplan.DirectionPull)})
}
func (c *syncJobControl) emitAccepted(remoteWrite bool) {
	if c != nil {
		appendEventWarned(c.root, "sync.run", "running", map[string]string{"run_id": c.runID, "command": c.command, "direction": c.direction, "backend_kind": c.backend, "remote_write": boolFact(remoteWrite)})
	}
}
func (s *Service) syncOperationLocked(ctx context.Context, root, command string, identity RemoteOperationIdentity, input any, apply func(string) (domain.Projection, error)) (domain.Projection, error) {
	if identity.OperationID == "" && identity.IdempotencyKey == "" {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return operationErrorProjection(command, err)
		}
		identity.OperationID = "sync_" + hex.EncodeToString(nonce[:])
		identity.IdempotencyKey = identity.OperationID
	}
	if identity.BindingID == "" {
		identity.BindingID, identity.Access.OwnerLocal = "cli."+command, true
	}
	if identity.Access.OwnerLocal {
		identity.Access.PrincipalDigest, identity.Access.ScopeDigest = operation.IdentityDigest("pinax-owner", "local"), operation.IdentityDigest("pinax-vault", root)
	}
	digest, err := operation.CanonicalDigest(input)
	if err != nil {
		return operationErrorProjection(command, err)
	}
	req := operation.CreateRequest{OperationID: identity.OperationID, IdempotencyKey: identity.IdempotencyKey, CapabilityID: command, BindingID: identity.BindingID, RequestDigest: digest, PrincipalDigest: identity.Access.PrincipalDigest, ScopeDigest: identity.Access.ScopeDigest}
	if err := runSteps(func() error { return operation.ValidateCreateRequest(req) }, func() error { return collaborationSafePath(root, ".pinax/api/operations.sqlite") }); err != nil {
		return operationErrorProjection(command, err)
	}
	store, err := operation.Open(root)
	if err != nil {
		return operationErrorProjection(command, err)
	}
	defer func() { _ = store.Close() }()
	created, err := store.CreateAccepted(ctx, req)
	if err != nil {
		return operationErrorProjection(command, err)
	}
	if created.Replay && created.Operation.Status != operation.StatusAccepted {
		row := created.Operation
		p := domain.NewProjection(row.CapabilityID, "Sync operation is "+string(row.Status)+".")
		if len(row.ResultJSON) > 0 {
			_ = json.Unmarshal(row.ResultJSON, &p.Facts)
		}
		if p.Facts == nil {
			p.Facts = map[string]string{}
		}
		addOperationFacts(&p, row, true)
		if row.Status != operation.StatusSucceeded {
			ce := cmdErr("reconcile_required", "Sync outcome requires inspection", "Use operation.show or operation.reconcile with the original operation ID; do not replay")
			p.Status, p.Error = "failed", ce
			return p, ce
		}
		return p, nil
	}
	if _, err := store.StartApplying(ctx, req.OperationID); err != nil {
		return operationErrorProjection(command, err)
	}
	p, applyErr := apply(req.OperationID)
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	opFacts := map[string]string{}
	for _, k := range []string{"run_id", "target", "revision_id", "base_revision", "remote_revision", "remote_write", "local_write", "resolved", "resolution", "up_to_date", "reconcile_required"} {
		if v, ok := p.Facts[k]; ok {
			opFacts[k] = v
		}
	}
	result, _ := json.Marshal(opFacts)
	outcome := operation.Outcome{Result: result, RevisionAfter: p.Facts["revision_id"]}
	if runID := p.Facts["run_id"]; runID != "" {
		outcome.ReceiptRef = "sync:" + runID
	} else if p.Facts["resolved"] == "true" {
		outcome.ReceiptRef = "sync-conflict:" + req.OperationID
	}
	var row operation.OperationRow
	if applyErr == nil && p.Status == "success" && p.Facts["reconcile_required"] != "true" {
		row, err = store.CompleteSucceeded(finishCtx, req.OperationID, outcome)
	} else {
		outcome.ErrorCode, outcome.ErrorMessage = "reconcile_required", "Inspect the original sync receipt; do not replay the mutation"
		row, err = store.RequireReconcile(finishCtx, req.OperationID, outcome)
	}
	if err != nil {
		return operationStoreFailureProjection(command, p, req.OperationID)
	}
	addOperationFacts(&p, row, false)
	return p, applyErr
}
func syncOperationRunID(operationID string) string {
	return "sync_op_" + strings.TrimPrefix(operation.IdentityDigest(operationID), "sha256:")
}
func isSyncOperation(command string) bool {
	return command == "sync.push" || command == "sync.pull" || command == "sync.conflicts.resolve"
}
func syncReconcileEvidence(root string, row operation.OperationRow) (operation.ReconcileEvidence, error) {
	if row.CapabilityID == "sync.conflicts.resolve" {
		rel := ".pinax/sync-conflicts/receipts/" + syncOperationRunID(row.OperationID) + ".json"
		if err := collaborationSafePath(root, rel); err != nil {
			return operation.ReconcileEvidence{}, err
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return operation.ReconcileEvidence{}, scPick(errors.Is(err, os.ErrNotExist), nil, err)
		}
		var rec domain.SyncConflictResolutionReceipt
		if err := json.Unmarshal(raw, &rec); err != nil || rec.OperationID != row.OperationID || rec.Status != "resolved" || rec.Command != row.CapabilityID {
			return operation.ReconcileEvidence{}, err
		}
		res, _ := json.Marshal(map[string]string{"resolved": "true", "resolution": rec.Resolution, "remote_write": "false"})
		return operation.ReconcileEvidence{Applied: true, ReceiptRef: "sync-conflict:" + row.OperationID, Result: res}, nil
	}
	rec, err := findSyncRunReceipt(root, syncOperationRunID(row.OperationID))
	if err != nil {
		return operation.ReconcileEvidence{}, scPick(domain.ErrorCode(err) == "sync_run_not_found", nil, err)
	}
	r := rec.Receipt
	if r.OperationID != row.OperationID || r.Command != row.CapabilityID || r.Status != "success" || r.Error != nil {
		return operation.ReconcileEvidence{}, nil
	}
	res, _ := json.Marshal(map[string]string{"run_id": r.RunID, "target": r.Target, "revision_id": r.RevisionID, "remote_write": boolString(r.RemoteWrite), "local_write": boolString(r.LocalWrite)})
	return operation.ReconcileEvidence{Applied: true, ReceiptRef: "sync:" + r.RunID, Result: res, RevisionAfter: r.RevisionID}, nil
}
func (s *Service) SyncConflictsList(_ context.Context, req SyncConflictsListRequest) (domain.Projection, error) {
	return scVault("sync.conflicts.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		conflicts := []domain.SyncConflictEntry{}
		scOK(filepath.WalkDir(root, func(path string, entry os.DirEntry, werr error) error {
			if werr != nil || entry.IsDir() {
				return werr
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if rel = filepath.ToSlash(rel); !strings.HasSuffix(rel, ".conflict.md") {
				return nil
			}
			mainRel, err := mainPathForSyncConflict(rel)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			conflicts = append(conflicts, domain.SyncConflictEntry{File: rel, MainPath: mainRel, Size: info.Size(), Modified: info.ModTime().UTC().Format(time.RFC3339)})
			return nil
		}))
		sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].File < conflicts[j].File })
		p, _ := projWith("sync.conflicts.list", "Sync conflict queue scanned.", map[string]any{"conflicts": conflicts}, nil, syncConflictActions(root, conflicts), "conflicts", intFact(len(conflicts)))
		addSyncConflictFacts(&p, conflicts)
		return p, nil
	})
}
func (s *Service) SyncConflictsShow(_ context.Context, req SyncConflictFileRequest) (domain.Projection, error) {
	return s.syncConflictInspect("sync.conflicts.show", req, true)
}
func (s *Service) SyncConflictsDiff(_ context.Context, req SyncConflictFileRequest) (domain.Projection, error) {
	return s.syncConflictInspect("sync.conflicts.diff", req, false)
}
func (s *Service) syncConflictInspect(command string, req SyncConflictFileRequest, includeBodies bool) (domain.Projection, error) {
	return scVault(command, req.VaultPath, false, func(root string) (domain.Projection, error) {
		entry := scVal(resolveSyncConflictEntry(root, req.File))
		conflictBody := scVal(os.ReadFile(scVal(safeJoin(root, entry.File))))
		mainBody, merr := os.ReadFile(scVal(safeJoin(root, entry.MainPath)))
		if merr != nil && !os.IsNotExist(merr) {
			scOK(merr)
		}
		data := map[string]any{"conflict": entry, "diff": buildSyncConflictDiff(entry.MainPath, entry.File, mainBody, conflictBody)}
		if includeBodies {
			data = map[string]any{"conflict": entry, "main_body": string(mainBody), "body": string(conflictBody)}
		}
		actions := syncConflictActions(root, []domain.SyncConflictEntry{entry})
		if includeBodies && len(actions) == 3 {
			actions = []domain.Action{actions[1], actions[2], actions[0]}
		}
		return projWith(command, "Sync conflict inspected.", data, nil, actions, "conflict_file", entry.File, "main_path", entry.MainPath, "conflicts", "1")
	})
}
func (s *Service) SyncConflictsResolve(ctx context.Context, req SyncConflictResolveRequest) (domain.Projection, error) {
	if !req.Yes {
		return s.syncConflictsResolveLocked(req)
	}
	root, err := cleanVaultPath(req.VaultPath)
	if err != nil {
		return errProj("sync.conflicts.resolve", err)
	}
	lock, err := syncdaemon.AcquireOperationLock(root, "sync.conflicts.resolve")
	if err != nil {
		return commandErrorProjection("sync.conflicts.resolve", err)
	}
	defer lock.Release()
	return s.syncOperationLocked(ctx, root, "sync.conflicts.resolve", req.Operation, map[string]any{"file": req.File, "keep_local": req.KeepLocal, "keep_remote": req.KeepRemote, "merged_path": req.MergedPath}, func(opID string) (domain.Projection, error) {
		req.operationID = opID
		return s.syncConflictsResolveLocked(req)
	})
}
func (s *Service) syncConflictsResolveLocked(req SyncConflictResolveRequest) (domain.Projection, error) {
	const cmd = "sync.conflicts.resolve"
	return scVault(cmd, req.VaultPath, false, func(root string) (domain.Projection, error) {
		entry := scVal(resolveSyncConflictEntry(root, req.File))
		errWithEntry := func(ce *domain.CommandError) (domain.Projection, error) {
			p := domain.NewErrorProjection(cmd, ce)
			setNonEmptyFacts(p.Facts, "conflict_file", entry.File, "main_path", entry.MainPath)
			p.Actions = syncConflictActions(root, []domain.SyncConflictEntry{entry})
			return p, ce
		}
		if !req.Yes {
			return errWithEntry(cmdErr("approval_required", "sync conflict resolve requires --yes", "Review pinax sync conflicts diff "+shellQuote(entry.File)+" first, then rerun resolve with --yes"))
		}
		n, res := 0, ""
		if req.KeepLocal {
			n, res = n+1, "keep_local"
		}
		if req.KeepRemote {
			n, res = n+1, "keep_remote"
		}
		if strings.TrimSpace(req.MergedPath) != "" {
			n, res = n+1, "merged"
		}
		if n == 0 {
			return errWithEntry(cmdErr("conflict_resolution_required", "choose exactly one conflict resolution strategy", "Use --keep-local, --keep-remote, or --merged <file> with --yes"))
		}
		if n > 1 {
			return errWithEntry(cmdErr("conflict_resolution_conflict", "only one conflict resolution strategy is allowed", "Choose one of --keep-local, --keep-remote, or --merged <file>"))
		}
		cp, mp := scVal(safeJoin(root, entry.File)), scVal(safeJoin(root, entry.MainPath))
		switch res {
		case "keep_local":
			scOK(os.MkdirAll(filepath.Dir(mp), 0o755))
			scOK(os.Rename(cp, mp))
		case "keep_remote":
			scOK(os.Remove(cp))
		case "merged":
			merged := scVal(os.ReadFile(req.MergedPath))
			scOK(os.MkdirAll(filepath.Dir(mp), 0o755))
			scOK(os.WriteFile(mp, merged, 0o644))
			scOK(os.Remove(cp))
		}
		rel := scPick(req.operationID != "", ".pinax/sync-conflicts/receipts/"+syncOperationRunID(req.operationID)+".json", filepath.ToSlash(filepath.Join(".pinax", "sync-conflicts", "receipts", time.Now().UTC().Format("20060102150405.000000000")+".json")))
		rec := domain.SyncConflictResolutionReceipt{OperationID: req.operationID, SchemaVersion: "pinax.sync_conflict_resolution.v1", Command: cmd, Status: "resolved", ConflictFile: entry.File, MainPath: entry.MainPath, Resolution: res, ReceiptPath: rel, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
		scOK(writeJSONAsset(filepath.Join(root, filepath.FromSlash(rel)), rec))
		appendEventWarned(root, "sync.conflict.resolve", "success", map[string]string{"conflict_file": entry.File, "main_path": entry.MainPath, "resolution": res, "receipt_path": rec.ReceiptPath})
		return projWith(cmd, "Sync conflict resolved.", map[string]any{"receipt": rec}, []string{rec.ReceiptPath, filepath.ToSlash(filepath.Join(".pinax", "events.jsonl"))},
			acts("list", fmt.Sprintf("pinax sync conflicts list --vault %s --json", shellQuote(root))),
			"conflict_file", entry.File, "main_path", entry.MainPath, "resolution", res, "resolved", "true", "receipt_path", rec.ReceiptPath)
	})
}
func resolveSyncConflictEntry(root, file string) (entry domain.SyncConflictEntry, err error) {
	defer scCatch(&err)
	hint, rel := "Run pinax sync conflicts list --vault "+shellQuote(root)+" --json", filepath.ToSlash(filepath.Clean(strings.TrimSpace(file)))
	scGuard(rel != "" && rel != ".", "conflict_file_required", "sync conflict file is required", hint)
	scGuard(strings.HasSuffix(rel, ".conflict.md"), "invalid_conflict_file", "sync conflict file must end with .conflict.md", hint)
	mainRel := scVal(mainPathForSyncConflict(rel))
	info, serr := os.Stat(scVal(safeJoin(root, rel)))
	if serr != nil {
		scGuard(!os.IsNotExist(serr), "conflict_not_found", "sync conflict file not found", hint)
		scOK(serr)
	}
	scGuard(!info.IsDir(), "invalid_conflict_file", "sync conflict path is a directory", hint)
	return domain.SyncConflictEntry{File: rel, MainPath: mainRel, Size: info.Size(), Modified: info.ModTime().UTC().Format(time.RFC3339)}, nil
}
func mainPathForSyncConflict(rel string) (string, error) {
	rel = filepath.ToSlash(filepath.Clean(strings.TrimSpace(rel)))
	if rel == "" || rel == "." || filepath.IsAbs(rel) || strings.HasPrefix(rel, "../") || rel == ".." {
		return "", cmdErr("unsafe_path", "Path escapes the vault boundary", "")
	}
	if !strings.HasSuffix(rel, ".conflict.md") {
		return "", cmdErr("invalid_conflict_file", "sync conflict file must end with .conflict.md", "")
	}
	stem := strings.TrimSuffix(rel, ".conflict.md")
	idx := strings.LastIndex(stem, ".")
	if idx <= strings.LastIndex(stem, "/") {
		return "", cmdErr("invalid_conflict_file", "sync conflict file is missing the timestamp segment", "")
	}
	base := stem[:idx]
	return scPick(filepath.Ext(base) != "", base, base+".md"), nil
}
func buildSyncConflictDiff(mainRel, conflictRel string, mainBody, conflictBody []byte) string {
	split := func(raw []byte) []string {
		ls := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
		return scPick(len(ls) == 1 && ls[0] == "", nil, ls)
	}
	ml, cl := split(mainBody), split(conflictBody)
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", mainRel, conflictRel)
	for i := 0; i < max(len(ml), len(cl)); i++ {
		switch {
		case i >= len(ml):
			fmt.Fprintf(&b, "+ %s\n", cl[i])
		case i >= len(cl):
			fmt.Fprintf(&b, "- %s\n", ml[i])
		case ml[i] == cl[i]:
			fmt.Fprintf(&b, "  %s\n", ml[i])
		default:
			fmt.Fprintf(&b, "- %s\n+ %s\n", ml[i], cl[i])
		}
	}
	return b.String()
}
func addSyncConflictFacts(p *domain.Projection, conflicts []domain.SyncConflictEntry) {
	for i, c := range conflicts {
		pref := fmt.Sprintf("conflict.%d.", i+1)
		p.Facts[pref+"file"], p.Facts[pref+"main_path"] = c.File, c.MainPath
	}
}
func syncConflictActions(root string, conflicts []domain.SyncConflictEntry) []domain.Action {
	actions := acts("list", fmt.Sprintf("pinax sync conflicts list --vault %s --json", shellQuote(root)))
	file := "<file>"
	if len(conflicts) > 0 && strings.TrimSpace(conflicts[0].File) != "" {
		file = conflicts[0].File
	}
	if file != "<file>" && !strings.HasSuffix(file, ".conflict.md") {
		actions = append(actions, act("trash_list", fmt.Sprintf("pinax trash list --vault %s --json", shellQuote(root))))
		if len(conflicts) > 0 && (strings.HasPrefix(conflicts[0].MainPath, "project/") || strings.HasPrefix(conflicts[0].MainPath, "subproject/")) {
			actions = append(actions, act("restore", fmt.Sprintf("pinax trash restore %s --vault %s --json", shellQuote(conflicts[0].MainPath), shellQuote(root))))
		}
		return actions
	}
	qf := scPick(file == "<file>", file, shellQuote(file))
	return append(actions, act("diff", fmt.Sprintf("pinax sync conflicts diff %s --vault %s", qf, shellQuote(root))), act("resolve", fmt.Sprintf("pinax sync conflicts resolve %s --keep-remote --vault %s --yes", qf, shellQuote(root))))
}
func (s *Service) SyncDiff(ctx context.Context, req SyncRequest) (domain.Projection, error) {
	root, target, err := cleanSyncRequest(req)
	if err != nil {
		return errProj("sync.diff", err)
	}
	req.Target = target
	if isCapsaSyncTarget(target) {
		p, cerr := buildCloudSyncProjection(ctx, "sync.diff", root, req, syncplan.DirectionDiff)
		if cerr != nil && (pinaxcloud.IsNotConfigured(cerr) || isCommandErrorCode(cerr, "cloud_not_configured")) {
			return cloudSyncNotConfiguredProjection(root, target), nil
		}
		return p, cerr
	}
	notes, err := scanNotes(root)
	if err != nil {
		return errProj("sync.diff", err)
	}
	profile, _ := loadStorageProfile(root)
	plan := map[string]any{"target": target, "remote_write": false, "steps": []string{"scan_vault", "compare_manifest", "write_receipt"}}
	if target == "s3" {
		plan["storage"], plan["adapter_status"] = profile, "planned"
	}
	data := map[string]any{"target": target, "plan": plan, "remote_write": false}
	p, _ := projWith("sync.diff", "Sync plan generated.", data, nil, acts("push", fmt.Sprintf("pinax sync push --target %s --vault %s --yes", target, shellQuote(root))), "target", target, "notes", intFact(len(notes)), "backend_required", "false")
	view := buildSyncOutputView(syncplan.Plan{Direction: syncplan.DirectionDiff, Target: target}, pinaxcloud.Manifest{}, pinaxcloud.Manifest{}, pinaxcloud.Manifest{}, syncOutputViewOptions{Scope: "cached", Result: "planned", PathPolicy: req.PathPolicy})
	attachSyncOutputView(p.Facts, data, view)
	if strings.EqualFold(strings.TrimSpace(req.Preview), "diff") {
		data["metadata_diff"] = buildSyncMetadataDiff(view)
	}
	return p, nil
}
func (s *Service) SyncPush(ctx context.Context, req SyncRequest) (domain.Projection, error) {
	return s.syncTransfer(ctx, req, syncplan.DirectionPush)
}
func (s *Service) SyncPull(ctx context.Context, req SyncRequest) (domain.Projection, error) {
	return s.syncTransfer(ctx, req, syncplan.DirectionPull)
}
func (s *Service) syncTransfer(ctx context.Context, req SyncRequest, direction syncplan.Direction) (domain.Projection, error) {
	verb, cmd := string(direction), "sync."+string(direction)
	root, target, err := cleanSyncRequest(req)
	if err != nil {
		return errProj(cmd, err)
	}
	req.Target = target
	lock, err := syncdaemon.AcquireOperationLock(root, cmd)
	if err != nil {
		return commandErrorProjection(cmd, err)
	}
	defer lock.Release()
	tracker := newPipelineStageTracker(domain.PipelineKindSync, "", "", verb)
	run := func(r SyncRequest) (domain.Projection, error) {
		if isCapsaSyncTarget(target) {
			if !r.Yes && !r.DryRun {
				ce := cmdErr("approval_required", fmt.Sprintf("sync %s requires --yes or --dry-run", verb), fmt.Sprintf("Review the plan first with pinax sync %s --target %s --dry-run, then add --yes after confirming", verb, syncOutputTarget(target)))
				p := domain.NewErrorProjection(cmd, ce)
				_ = writeApprovalRequiredSyncRun(root, r, cmd, direction, ce, &p)
				return p, ce
			}
			if r.Yes && !r.DryRun {
				tracker.begin()
			}
			return buildCloudSyncProjection(ctx, cmd, root, r, direction)
		}
		if !r.Yes {
			return cmdErrProj(cmd, "approval_required", fmt.Sprintf("sync %s requires --yes", verb), "Review the plan first with pinax sync diff, then add --yes after confirming")
		}
		return writeSyncState(root, target, verb, r.LiveEvents)
	}
	var p domain.Projection
	if req.Yes && !req.DryRun {
		p, err = s.syncOperationLocked(ctx, root, cmd, req.Operation, map[string]any{"target": target, "base_revision": req.BaseRevision, "remote_revision": req.RemoteRevision, "endpoint": req.Endpoint, "workspace_id": req.WorkspaceID, "device_id": req.DeviceID}, func(opID string) (domain.Projection, error) {
			req.operationID = opID
			return run(req)
		})
	} else {
		p, err = run(req)
	}
	tracker.setRunID(p.Facts["run_id"])
	tracker.finish(&p, err, pipelineStageCounts(p, "operations"))
	return p, err
}
func cleanSyncRequest(req SyncRequest) (string, string, error) {
	root, err := cleanVaultPath(req.VaultPath)
	if err != nil {
		return "", "", err
	}
	target := trimmedOr(req.Target, syncTargetCapsa)
	switch target {
	case "git", "s3", syncTargetCapsa, syncTargetCloud, syncTargetPinaxCloud:
		return root, target, nil
	default:
		return "", "", cmdErr("invalid_sync_target", "sync target only supports git, s3, capsa, cloud, or pinax-cloud", "pinax sync diff --target capsa")
	}
}
func writeSyncState(root, target, direction string, sink SyncEventSink) (domain.Projection, error) {
	emitSyncEvent(sink, SyncEvent{Type: "progress", Phase: "scan", Direction: direction, Status: "running"})
	state := map[string]any{"schema_version": syncStateSchemaVersion, "target": target, "direction": direction, "remote_write": false, "updated_at": time.Now().UTC().Format(time.RFC3339), "status": "planned_only"}
	if err := writeJSONAsset(filepath.Join(root, ".pinax", "sync-state.json"), state); err != nil {
		return errProj("sync."+direction, err)
	}
	appendEventWarned(root, "sync."+direction, "partial", map[string]string{"target": target, "remote_write": "false"})
	emitSyncEvent(sink, SyncEvent{Type: "progress", Phase: "done", Direction: direction, Status: "partial", RemoteWrite: false})
	p, _ := projWith("sync."+direction, "Sync status recorded; remote writes have not executed.", state, []string{filepath.ToSlash(filepath.Join(".pinax", "sync-state.json"))}, nil, "target", target, "remote_write", "false")
	p.Status = "partial"
	attachSyncOutputView(p.Facts, state, buildSyncOutputView(syncplan.Plan{Direction: syncplan.Direction(direction), Target: target}, pinaxcloud.Manifest{}, pinaxcloud.Manifest{}, pinaxcloud.Manifest{}, syncOutputViewOptions{Scope: "cached", Result: "planned"}))
	return p, nil
}
func (s *Service) SyncStatus(ctx context.Context, req SyncStatusRequest) (domain.Projection, error) {
	return scVault("sync.status", req.VaultPath, false, func(root string) (domain.Projection, error) {
		state, err := pinaxcloud.Load(root)
		if err != nil {
			return cloudStateErrorProjection("sync.status", root, err)
		}
		cur, _ := readCurrentSyncState(root)
		records, _ := readSyncRunReceipts(root)
		var latest *SyncRunReceipt
		if len(records) > 0 {
			latest = &records[0].Receipt
		}
		status, remoteRev := "configured", ""
		if latest != nil && latest.Status == "failed" {
			status = "last_failed"
		}
		if latest != nil && latest.Counts["conflicts"] > 0 {
			status = "conflicted"
		}
		if isExecutableCloudState(state) {
			if tr, terr := cloudTransportForState(ctx, state); terr != nil {
				status = "transport_unavailable"
			} else if head, herr := tr.CurrentHead(ctx, state.Config.WorkspaceID); herr != nil {
				status = "transport_unavailable"
			} else {
				remoteRev = strings.TrimSpace(head.CurrentRevision)
				if cur.LastSyncedRevision != "" && remoteRev != "" && cur.LastSyncedRevision != remoteRev && status == "configured" {
					status = "stale"
				}
			}
		}
		p, _ := okProj("sync.status", "Capsa sync status read.", map[string]any{"state": cur, "latest_run": latest, "remote_revision": remoteRev, "status": status},
			"target", syncTargetCapsa, "configured", "true", "sync_status", status, "backend_kind", directBackendKind(state), "workspace_id", state.Config.WorkspaceID, "device_id", state.Config.DeviceID, "remote_revision", remoteRev)
		p.Facts["last_synced_revision"], p.Facts["last_status"], p.Facts["last_direction"], p.Facts["last_sync_run_id"] = cur.LastSyncedRevision, cur.LastStatus, cur.LastDirection, cur.LastSyncRunID
		addCapsaBridgeFacts(&p, syncTargetCapsa)
		if latest != nil {
			p.Facts["run_id"] = latest.RunID
			p.Actions = append(p.Actions, act("logs", fmt.Sprintf("pinax sync logs show %s --vault %s --json", latest.RunID, shellQuote(root))))
		}
		switch status {
		case "conflicted":
			p.Actions = append(p.Actions, act("conflicts", fmt.Sprintf("pinax sync conflicts list --vault %s --json", shellQuote(root))))
		case "stale":
			p.Actions = append(p.Actions, act("diff", fmt.Sprintf("pinax sync diff --target capsa --vault %s --json", shellQuote(root))))
		case "transport_unavailable":
			p.Actions = append(p.Actions, act("doctor", fmt.Sprintf("pinax capsa doctor --vault %s --json", shellQuote(root))))
		}
		return p, nil
	})
}
