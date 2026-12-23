package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/pinax/internal/app/syncdaemon"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/pkg/localsession"
)

type OperationAccess struct {
	PrincipalDigest, ScopeDigest string
	OwnerLocal                   bool
}
type OperationRequest struct {
	VaultPath, OperationID string
	Access                 OperationAccess
}
type RecoverySession struct {
	mu              sync.Mutex
	sessionID, root string
	binding         localsession.RecoveryLookupContext
	files           map[string]os.FileInfo
	grants          map[string]localsession.RecoveryLookupGrant
	revoked         bool
	now             func() time.Time
}

func (s *Service) OperationShow(ctx context.Context, request OperationRequest) (domain.Projection, error) {
	row, err := loadOperation(ctx, request)
	if err != nil {
		return operationErrorProjection("operation.show", err)
	}
	return operationProjection("operation.show", operation.ViewFromRow(row)), nil
}
func (s *Service) OperationReconcile(ctx context.Context, request OperationRequest) (domain.Projection, error) {
	row, err := loadOperation(ctx, request)
	if err != nil {
		return operationErrorProjection("operation.reconcile", err)
	}
	needsLock := isSyncOperation(row.CapabilityID) || row.CapabilityID == writerDailyApplyCapability || row.CapabilityID == writerDailyEditCapability || row.CapabilityID == writerTagsApplyCapability || row.CapabilityID == "writer.tags.item" || row.CapabilityID == "writer.apply"
	if needsLock && !operation.StatusTerminal(row.Status) {
		if err := collaborationSafePath(request.VaultPath, ".pinax/sync/operation.lock"); err != nil {
			return operationErrorProjection("operation.reconcile", err)
		}
		lock, err := syncdaemon.AcquireOperationLock(request.VaultPath, "writer.daily.reconcile")
		if err != nil {
			var lockErr *domain.CommandError
			if row.CapabilityID == "writer.apply" && errors.As(err, &lockErr) && lockErr.Code == "lock_held" {
				return domain.NewErrorProjection("operation.reconcile", lockErr), lockErr
			}
			return operationErrorProjection("operation.reconcile", err)
		}
		defer lock.Release()
		if row, err = loadOperation(ctx, request); err != nil {
			return operationErrorProjection("operation.reconcile", err)
		}
	}
	if operation.StatusTerminal(row.Status) {
		return operationProjection("operation.reconcile", operation.ViewFromRow(row)), nil
	}
	evidence, err := s.inboxReconcileEvidence(ctx, request.VaultPath, row)
	if err == nil {
		switch {
		case row.CapabilityID == writerDailyApplyCapability:
			evidence, err = s.dailyReconcileEvidence(ctx, request.VaultPath, row)
		case row.CapabilityID == writerDailyEditCapability:
			evidence, err = s.dailyEditReconcileEvidence(ctx, request.VaultPath, row)
		case row.CapabilityID == "writer.apply":
			evidence, err = s.editorEditReconcileEvidence(ctx, request.VaultPath, row)
		case isSyncOperation(row.CapabilityID):
			evidence, err = syncReconcileEvidence(request.VaultPath, row)
		case row.CapabilityID == folderRenameCapabilityID:
			evidence, err = s.folderReconcileEvidence(ctx, request.VaultPath, row)
		}
	}
	if err != nil {
		return operationErrorProjection("operation.reconcile", err)
	}
	decision, err := operation.DecideReconcile(row, evidence)
	if err != nil {
		return operationErrorProjection("operation.reconcile", err)
	}
	store, err := operation.OpenExisting(request.VaultPath)
	if err != nil {
		return operationErrorProjection("operation.reconcile", err)
	}
	defer func() { _ = store.Close() }()
	if row, err = store.ApplyReconcileDecision(ctx, request.OperationID, decision); err != nil {
		return operationErrorProjection("operation.reconcile", err)
	}
	proj := operationProjection("operation.reconcile", operation.ViewFromRow(row))
	if decision.NextAction != "" {
		proj.Actions = append(proj.Actions, act("inspect_evidence", "pinax operation show "+request.OperationID+" --json"))
	}
	return proj, nil
}
func loadOperation(ctx context.Context, request OperationRequest) (operation.OperationRow, error) {
	if strings.TrimSpace(request.VaultPath) == "" || strings.TrimSpace(request.OperationID) == "" {
		return operation.OperationRow{}, &operation.Error{Code: operation.CodeNotFound, Message: "Operation was not found"}
	}
	if err := ctx.Err(); err != nil {
		return operation.OperationRow{}, err
	}
	store, cleanup, err := operation.OpenReadSnapshot(request.VaultPath)
	if err != nil {
		return operation.OperationRow{}, err
	}
	defer cleanup()
	if request.Access.OwnerLocal {
		return store.Get(ctx, request.OperationID)
	}
	if request.Access.PrincipalDigest == "" || request.Access.ScopeDigest == "" {
		return operation.OperationRow{}, &operation.Error{Code: operation.CodeNotFound, Message: "Operation was not found"}
	}
	return store.GetAuthorized(ctx, request.OperationID, request.Access.PrincipalDigest, request.Access.ScopeDigest)
}
func operationProjection(command string, view operation.View) domain.Projection {
	p, _ := okProj(command, "Operation status is "+string(view.Status)+".", map[string]any{"operation": view},
		"schema_version", view.SchemaVersion, "operation_id", view.OperationID, "capability_id", view.CapabilityID, "binding_id", view.BindingID,
		"operation_status", string(view.Status), "retryable", boolFact(view.Retryable), "replay_safe", boolFact(view.ReplaySafe),
		"reconcile_required", boolFact(view.ReconcileRequired), "receipt_ref", view.ReceiptRef, "resource_ref", view.ResourceRef,
		"revision_before", view.RevisionBefore, "revision_after", view.RevisionAfter)
	p.Status = "success"
	return p
}

var opErrorMap = map[operation.ErrorCode][3]string{
	operation.CodeIdentityRequired:    {"operation_identity_required", "Operation identity and idempotency key are required", "Provide both operation_id and idempotency_key"},
	operation.CodeIdempotencyConflict: {"idempotency_conflict", "Idempotency identity conflicts with an existing operation", "Reuse the original request or create a fresh operation identity"},
	operation.CodeNotFound:            {"operation_not_found", "Operation was not found", "Check the operation ID and authenticated owner scope"},
	operation.CodeIllegalTransition:   {"reconcile_required", "Operation cannot be reconciled from its current state", "Inspect the operation status before retrying reconciliation"},
	operation.CodeEvidenceConflict:    {"reconcile_required", "Operation reconciliation evidence conflicts", "Inspect receipt and revision evidence without replaying the mutation"},
}

func operationErrorProjection(command string, err error) (domain.Projection, error) {
	spec := [3]string{"operation_store_unavailable", "Operation store is unavailable", "Retry after the owner operation store is available"}
	var opErr *operation.Error
	if errors.As(err, &opErr) {
		if mapped, ok := opErrorMap[opErr.Code]; ok {
			spec = mapped
		}
	}
	return cmdErrProj(command, spec[0], spec[1], spec[2])
}
func boolString(value bool) string { return boolFact(value) }
func recoveryDenied() error        { return errors.New("recovery_lookup_denied") }
func NewRecoverySession(root, sessionID, nonce, binding string) (*RecoverySession, error) {
	abs, err := filepath.Abs(root)
	if root == "" || !filepath.IsAbs(root) || sessionID == "" || len(sessionID) > 256 || err != nil {
		return nil, recoveryDenied()
	}
	root = filepath.Clean(abs)
	var paths []string
	for p := root; ; p = filepath.Dir(p) {
		paths = append(paths, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	paths = append(paths, filepath.Join(root, ".pinax"), filepath.Join(root, ".pinax/api"), filepath.Join(root, ".pinax/api/operations.sqlite"))
	files := make(map[string]os.FileInfo, len(paths))
	for i, p := range paths {
		info, err := os.Lstat(p)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (i == len(paths)-1 && !info.Mode().IsRegular()) || (i != len(paths)-1 && !info.IsDir()) {
			return nil, recoveryDenied()
		}
		files[p] = info
	}
	entropy := make([]byte, 32)
	if _, err := rand.Read(entropy); err != nil {
		return nil, recoveryDenied()
	}
	vid := "sha256:" + hex.EncodeToString(entropy)
	state := &RecoverySession{sessionID: sessionID, root: root, files: files, now: time.Now, binding: localsession.RecoveryLookupContext{SessionNonce: nonce, BindingID: binding, VaultIdentityDigest: vid}, grants: map[string]localsession.RecoveryLookupGrant{}}
	now := state.now().UTC()
	probe := localsession.RecoveryLookupGrant{
		SchemaVersion: localsession.RecoveryGrantVersion, SessionNonce: nonce, BindingID: binding, VaultIdentityDigest: vid,
		OperationID: "probe", CapabilityID: "writer.apply", OperationBindingID: "rest.writer.apply",
		PrincipalDigest: vid, ScopeDigest: vid, RequestDigest: vid, Action: "lookup",
		IssuedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano),
	}
	if !probe.ValidFor(state.binding, now) {
		return nil, recoveryDenied()
	}
	return state, nil
}
func (s *RecoverySession) revokeLocked() { s.revoked = true; clear(s.grants) }
func (s *RecoverySession) Revoke()       { s.mu.Lock(); defer s.mu.Unlock(); s.revokeLocked() }
func (s *RecoverySession) LookupContext() localsession.RecoveryLookupContext {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked || s.now == nil {
		return localsession.RecoveryLookupContext{}
	}
	return s.binding
}
func (s *RecoverySession) current() bool {
	if s.revoked || s.now == nil || len(s.files) == 0 {
		return false
	}
	for path, before := range s.files {
		if after, err := os.Lstat(path); err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, after) {
			s.revokeLocked()
			return false
		}
	}
	return true
}
func (s *RecoverySession) AuthorizeLookup(frame []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.current() {
		return recoveryDenied()
	}
	g, err := localsession.DecodeRecoveryLookupGrant(frame, s.binding, s.now())
	if err != nil {
		return recoveryDenied()
	}
	if _, exists := s.grants[g.OperationID]; exists || len(s.grants) >= 32 {
		return recoveryDenied()
	}
	s.grants[g.OperationID] = g
	return nil
}
func (s *RecoverySession) Lookup(ctx context.Context, sessionID, operationID string) (operation.View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var empty operation.View
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	g, ok := s.grants[operationID]
	if sessionID != s.sessionID || !s.current() || !ok {
		return empty, recoveryDenied()
	}
	if !g.ValidFor(s.binding, s.now()) {
		s.revokeLocked()
		return empty, recoveryDenied()
	}
	store, cleanup, err := operation.OpenReadSnapshot(s.root)
	if err != nil {
		return empty, err
	}
	defer cleanup()
	row, err := store.GetAuthorized(ctx, g.OperationID, g.PrincipalDigest, g.ScopeDigest)
	if err != nil {
		return empty, err
	}
	if row.OperationID != g.OperationID || row.CapabilityID != g.CapabilityID || row.BindingID != g.OperationBindingID || row.RequestDigest != g.RequestDigest {
		return empty, recoveryDenied()
	}
	if !s.current() || !g.ValidFor(s.binding, s.now()) {
		s.revokeLocked()
		return empty, recoveryDenied()
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return operation.ViewFromRow(row), nil
}
