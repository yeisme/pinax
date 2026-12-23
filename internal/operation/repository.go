package operation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/cli-kit/sqlitegorm"
	"github.com/yeisme/pinax/internal/sqlitedsn"
	"gorm.io/gorm"
)

const (
	SchemaVersion   = "pinax.operation.v1"
	MaxResultBytes  = 64 << 10
	MaxReceiptBytes = 16 << 10
)

type Status string
type ErrorCode string

const (
	StatusAccepted          Status = "accepted"
	StatusApplying          Status = "applying"
	StatusSucceeded         Status = "succeeded"
	StatusFailed            Status = "failed"
	StatusReconcileRequired Status = "reconcile_required"

	CodeIdentityRequired    ErrorCode = "operation_identity_required"
	CodeIdempotencyConflict ErrorCode = "idempotency_conflict"
	CodeStoreUnavailable    ErrorCode = "operation_store_unavailable"
	CodeNotFound            ErrorCode = "operation_not_found"
	CodeIllegalTransition   ErrorCode = "operation_transition_invalid"
	CodePayloadInvalid      ErrorCode = "operation_payload_invalid"
	CodePayloadTooLarge     ErrorCode = "operation_payload_too_large"
	CodeReconcileRequired   ErrorCode = "reconcile_required"
	CodeEvidenceConflict    ErrorCode = "reconcile_evidence_conflict"
)

type Error struct {
	Code    ErrorCode
	Message string
	Cause   error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}
func (e *Error) Unwrap() error { return e.Cause }
func IsCode(err error, code ErrorCode) bool {
	var opErr *Error
	return errors.As(err, &opErr) && opErr.Code == code
}
func opErr(code ErrorCode, msg string, cause error) error {
	return &Error{Code: code, Message: msg, Cause: cause}
}

func CanTransition(from, to Status, retryable, replaySafe bool) bool {
	switch from {
	case StatusAccepted:
		return to == StatusApplying
	case StatusApplying, StatusReconcileRequired:
		return to == StatusSucceeded || to == StatusFailed || to == StatusReconcileRequired
	case StatusFailed:
		return to == StatusApplying && retryable && replaySafe
	default:
		return false
	}
}
func StatusKnown(s Status) bool {
	return s == StatusAccepted || s == StatusApplying || s == StatusSucceeded || s == StatusFailed || s == StatusReconcileRequired
}
func StatusTerminal(s Status) bool { return s == StatusSucceeded || s == StatusFailed }

type OperationRow struct {
	OperationID     string `gorm:"primaryKey;size:128"`
	CapabilityID    string `gorm:"size:128;not null;index"`
	BindingID       string `gorm:"size:160;not null;index"`
	PrincipalDigest string `gorm:"size:80;not null;index:idx_operation_scope,priority:1"`
	ScopeDigest     string `gorm:"size:80;not null;index:idx_operation_scope,priority:2"`
	RequestDigest   string `gorm:"size:80;not null"`
	Status          Status `gorm:"size:32;not null;index"`
	ReplaySafe      bool
	Retryable       bool
	ResultJSON      []byte `gorm:"type:blob"`
	ReceiptJSON     []byte `gorm:"type:blob"`
	ReceiptRef      string `gorm:"size:512"`
	ResourceRef     string `gorm:"size:512"`
	RevisionBefore  string `gorm:"size:160"`
	RevisionAfter   string `gorm:"size:160"`
	ErrorCode       string `gorm:"size:128"`
	ErrorMessage    string `gorm:"size:512"`
	ReconcileCount  uint
	CreatedAt       time.Time
	UpdatedAt       time.Time
	AcceptedAt      time.Time
	ApplyingAt      *time.Time
	CompletedAt     *time.Time
}

func (OperationRow) TableName() string { return "api_operations" }

type IdempotencyRow struct {
	ID              uint   `gorm:"primaryKey"`
	PrincipalDigest string `gorm:"size:80;not null;uniqueIndex:idx_operation_idempotency_binding,priority:1"`
	ScopeDigest     string `gorm:"size:80;not null;uniqueIndex:idx_operation_idempotency_binding,priority:2"`
	IdempotencyKey  string `gorm:"size:128;not null;uniqueIndex:idx_operation_idempotency_binding,priority:3"`
	CapabilityID    string `gorm:"size:128;not null"`
	BindingID       string `gorm:"size:160;not null"`
	OperationID     string `gorm:"size:128;not null;uniqueIndex"`
	RequestDigest   string `gorm:"size:80;not null"`
	CreatedAt       time.Time
}

func (IdempotencyRow) TableName() string { return "api_operation_idempotency" }

type CreateRequest struct {
	OperationID, IdempotencyKey, CapabilityID, BindingID string
	PrincipalDigest, ScopeDigest, RequestDigest          string
	RevisionBefore                                       string
}
type CreateResult struct {
	Operation            OperationRow
	Replay, RetryClaimed bool
}

func RetryableReplay(r OperationRow) bool {
	return r.Status == StatusFailed && r.Retryable && r.ReplaySafe
}

type Outcome struct {
	Result, Receipt                                                 json.RawMessage
	ReceiptRef, ResourceRef, RevisionAfter, ErrorCode, ErrorMessage string
	Retryable, ReplaySafe                                           bool
}
type ViewError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type View struct {
	SchemaVersion     string          `json:"schema_version"`
	OperationID       string          `json:"operation_id"`
	CapabilityID      string          `json:"capability_id"`
	BindingID         string          `json:"binding_id"`
	RequestDigest     string          `json:"request_digest,omitempty"`
	Status            Status          `json:"status"`
	Retryable         bool            `json:"retryable"`
	ReplaySafe        bool            `json:"replay_safe"`
	ReconcileRequired bool            `json:"reconcile_required"`
	RequiredAction    string          `json:"required_action,omitempty"`
	Result            json.RawMessage `json:"result,omitempty"`
	Receipt           json.RawMessage `json:"receipt,omitempty"`
	ReceiptRef        string          `json:"receipt_ref,omitempty"`
	ResourceRef       string          `json:"resource_ref,omitempty"`
	RevisionBefore    string          `json:"revision_before,omitempty"`
	RevisionAfter     string          `json:"revision_after,omitempty"`
	Error             *ViewError      `json:"error,omitempty"`
	CreatedAt         string          `json:"created_at"`
	UpdatedAt         string          `json:"updated_at"`
	AcceptedAt        string          `json:"accepted_at"`
	ApplyingAt        string          `json:"applying_at,omitempty"`
	CompletedAt       string          `json:"completed_at,omitempty"`
}

func ViewFromRow(row OperationRow) View {
	v := View{
		SchemaVersion: SchemaVersion, OperationID: row.OperationID, CapabilityID: row.CapabilityID, BindingID: row.BindingID,
		RequestDigest: row.RequestDigest, Status: row.Status, Retryable: row.Retryable, ReplaySafe: row.ReplaySafe,
		ReconcileRequired: row.Status == StatusApplying || row.Status == StatusReconcileRequired,
		Result:            append(json.RawMessage(nil), row.ResultJSON...), Receipt: append(json.RawMessage(nil), row.ReceiptJSON...),
		ReceiptRef: row.ReceiptRef, ResourceRef: row.ResourceRef, RevisionBefore: row.RevisionBefore, RevisionAfter: row.RevisionAfter,
		CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339Nano), AcceptedAt: row.AcceptedAt.UTC().Format(time.RFC3339Nano),
	}
	if v.ReconcileRequired {
		v.RequiredAction = "inspect_and_reconcile"
	}
	if row.ApplyingAt != nil {
		v.ApplyingAt = row.ApplyingAt.UTC().Format(time.RFC3339Nano)
	}
	if row.CompletedAt != nil {
		v.CompletedAt = row.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	if row.ErrorCode != "" || row.ErrorMessage != "" {
		v.Error = &ViewError{Code: row.ErrorCode, Message: row.ErrorMessage}
	}
	return v
}

type ReconcileEvidence struct {
	Applied, NotApplied                              bool
	ProofRef, ReceiptRef, ResourceRef, RevisionAfter string
	Result, Receipt                                  json.RawMessage
	ErrorCode, ErrorMessage                          string
	Retryable, ReplaySafe                            bool
}
type ReconcileDecision struct {
	Status     Status
	Outcome    Outcome
	NextAction string
}

func DecideReconcile(cur OperationRow, ev ReconcileEvidence) (ReconcileDecision, error) {
	if StatusTerminal(cur.Status) {
		return ReconcileDecision{Status: cur.Status}, nil
	}
	if cur.Status != StatusApplying && cur.Status != StatusReconcileRequired {
		return ReconcileDecision{}, opErr(CodeIllegalTransition, "Operation is not ready for reconciliation", nil)
	}
	if ev.Applied && ev.NotApplied {
		return ReconcileDecision{}, opErr(CodeEvidenceConflict, "Reconcile evidence is contradictory", nil)
	}
	proof := strings.TrimSpace(ev.ProofRef) != "" || strings.TrimSpace(ev.ReceiptRef) != "" || strings.TrimSpace(ev.ResourceRef) != "" || strings.TrimSpace(ev.RevisionAfter) != "" || len(ev.Receipt) > 0
	if ev.Applied && proof {
		return ReconcileDecision{Status: StatusSucceeded, Outcome: Outcome{Result: ev.Result, Receipt: ev.Receipt, ReceiptRef: ev.ReceiptRef, ResourceRef: ev.ResourceRef, RevisionAfter: ev.RevisionAfter}}, nil
	}
	if ev.NotApplied && proof {
		return ReconcileDecision{Status: StatusFailed, Outcome: Outcome{ErrorCode: ev.ErrorCode, ErrorMessage: ev.ErrorMessage, Retryable: ev.Retryable, ReplaySafe: ev.ReplaySafe}}, nil
	}
	return ReconcileDecision{
		Status: StatusReconcileRequired, Outcome: Outcome{ErrorCode: string(CodeReconcileRequired), ErrorMessage: "Operation outcome still requires reconciliation"},
		NextAction: "Inspect the original receipt, resource identity, and revision evidence; do not replay the mutation",
	}, nil
}

var (
	opaqueRefPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	digestPattern          = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	windowsAbsPattern      = regexp.MustCompile(`(?i)^[a-z]:[\\/]`)
	absPathFragmentPattern = regexp.MustCompile(`(?i)(^|[[:space:]])(/[[:graph:]]+|[a-z]:[\\/][[:graph:]]*)`)
	errReplay              = errors.New("operation replay")
)

type Store struct {
	db      *gorm.DB
	now     func() time.Time
	writeMu sync.Mutex
}

func Open(root string) (*Store, error) {
	dir := filepath.Join(root, ".pinax", "api")
	dbPath := filepath.Join(dir, "operations.sqlite")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	db, err := sqlitedsn.Open(dbPath)
	if err != nil {
		return nil, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	if err := os.Chmod(dbPath, 0o600); err != nil {
		if sqlDB, e := db.DB(); e == nil {
			_ = sqlDB.Close()
		}
		return nil, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	return OpenDB(db)
}
func OpenExisting(root string) (*Store, error) {
	dbPath := filepath.Join(root, ".pinax", "api", "operations.sqlite")
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return nil, opErr(CodeNotFound, "Operation was not found", nil)
	} else if err != nil {
		return nil, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	db, err := sqlitedsn.Open(dbPath)
	if err != nil {
		return nil, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	return OpenDB(db)
}
func OpenReadSnapshot(root string) (*Store, func(), error) {
	path := root
	for _, part := range []string{".pinax", "api", "operations.sqlite"} {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return nil, nil, opErr(CodeNotFound, "Operation ledger was not found", nil)
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (part != "operations.sqlite" && !info.IsDir()) || (part == "operations.sqlite" && !info.Mode().IsRegular()) {
			return nil, nil, opErr(CodeStoreUnavailable, "Operation ledger is unavailable", nil)
		}
	}
	db, cleanup, err := sqlitedsn.OpenReadSnapshot(path)
	if err != nil {
		return nil, nil, opErr(CodeStoreUnavailable, "Operation ledger snapshot is unavailable", nil)
	}
	return &Store{db: db}, cleanup, nil
}
func OpenDB(db *gorm.DB) (*Store, error) {
	if db == nil {
		return nil, opErr(CodeStoreUnavailable, "Operation store is unavailable", nil)
	}
	s := &Store{db: db, now: func() time.Time { return time.Now().UTC() }}
	return s, s.Migrate(context.Background())
}
func (s *Store) Migrate(ctx context.Context) error {
	if s == nil || s.db == nil {
		return opErr(CodeStoreUnavailable, "Operation store is unavailable", nil)
	}
	if err := sqlitedsn.EnsureSchemaVersion(s.db.WithContext(ctx), 1, func(db *gorm.DB) error {
		return db.AutoMigrate(&OperationRow{}, &IdempotencyRow{})
	}); err != nil {
		return opErr(CodeStoreUnavailable, "Operation store migration failed", err)
	}
	return nil
}
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
func (s *Store) CreateAccepted(ctx context.Context, req CreateRequest) (CreateResult, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := ValidateCreateRequest(req); err != nil {
		return CreateResult{}, err
	}
	var created OperationRow
	retryClaimed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		existing, found, err := findBinding(ctx, tx, req)
		if err != nil {
			return err
		}
		if found {
			if !sameBinding(existing, req) {
				return opErr(CodeIdempotencyConflict, "Idempotency binding conflicts with an existing operation", nil)
			}
			if err := tx.WithContext(ctx).First(&created, "operation_id = ?", existing.OperationID).Error; err != nil {
				return err
			}
			if RetryableReplay(created) {
				now := s.now()
				res := tx.WithContext(ctx).Model(&OperationRow{}).Where("operation_id = ? AND status = ?", created.OperationID, StatusFailed).Updates(map[string]any{
					"status": StatusApplying, "updated_at": now, "applying_at": now, "completed_at": nil,
					"error_code": "", "error_message": "", "retryable": false, "replay_safe": false,
				})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 1 {
					created.Status, created.UpdatedAt, retryClaimed = StatusApplying, now, true
					return nil
				}
				if err := tx.WithContext(ctx).First(&created, "operation_id = ?", created.OperationID).Error; err != nil {
					return err
				}
			}
			return errReplay
		}
		now := s.now()
		created = OperationRow{
			OperationID: req.OperationID, CapabilityID: req.CapabilityID, BindingID: req.BindingID,
			PrincipalDigest: req.PrincipalDigest, ScopeDigest: req.ScopeDigest, RequestDigest: req.RequestDigest,
			Status: StatusAccepted, RevisionBefore: strings.TrimSpace(req.RevisionBefore), AcceptedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := tx.WithContext(ctx).Create(&created).Error; err != nil {
			return err
		}
		return tx.WithContext(ctx).Create(&IdempotencyRow{
			PrincipalDigest: req.PrincipalDigest, ScopeDigest: req.ScopeDigest, IdempotencyKey: req.IdempotencyKey,
			CapabilityID: req.CapabilityID, BindingID: req.BindingID, OperationID: req.OperationID, RequestDigest: req.RequestDigest, CreatedAt: now,
		}).Error
	})
	if errors.Is(err, errReplay) {
		return CreateResult{Operation: created, Replay: true, RetryClaimed: retryClaimed}, nil
	}
	if err == nil {
		return CreateResult{Operation: created, Replay: retryClaimed, RetryClaimed: retryClaimed}, nil
	}
	if IsCode(err, CodeIdempotencyConflict) {
		return CreateResult{}, err
	}
	if replay, found, replayErr := s.FindReplay(ctx, req); replayErr == nil && found {
		return replay, nil
	} else if IsCode(replayErr, CodeIdempotencyConflict) {
		return CreateResult{}, replayErr
	}
	return CreateResult{}, opErr(CodeStoreUnavailable, "Operation store could not persist the accepted record", err)
}
func (s *Store) FindReplay(ctx context.Context, req CreateRequest) (CreateResult, bool, error) {
	if err := ValidateCreateRequest(req); err != nil {
		return CreateResult{}, false, err
	}
	binding, found, err := findBinding(ctx, s.db, req)
	if err != nil {
		return CreateResult{}, false, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	if !found {
		var byOp OperationRow
		if err := s.db.WithContext(ctx).First(&byOp, "operation_id = ?", req.OperationID).Error; err == nil {
			return CreateResult{}, false, opErr(CodeIdempotencyConflict, "Operation identity conflicts with an existing operation", nil)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return CreateResult{}, false, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
		}
		return CreateResult{}, false, nil
	}
	if !sameBinding(binding, req) {
		return CreateResult{}, false, opErr(CodeIdempotencyConflict, "Idempotency binding conflicts with an existing operation", nil)
	}
	var row OperationRow
	if err := s.db.WithContext(ctx).First(&row, "operation_id = ?", binding.OperationID).Error; err != nil {
		return CreateResult{}, false, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	return CreateResult{Operation: row, Replay: true}, true, nil
}
func (s *Store) Get(ctx context.Context, id string) (OperationRow, error) {
	if !opaqueRefPattern.MatchString(id) {
		return OperationRow{}, opErr(CodeNotFound, "Operation was not found", nil)
	}
	var op OperationRow
	if err := s.db.WithContext(ctx).First(&op, "operation_id = ?", id).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return OperationRow{}, opErr(CodeNotFound, "Operation was not found", nil)
	} else if err != nil {
		return OperationRow{}, opErr(CodeStoreUnavailable, "Operation store is unavailable", err)
	}
	return op, nil
}
func (s *Store) ListCapability(ctx context.Context, capabilityID, afterID string, limit int) ([]OperationRow, error) {
	if capabilityID == "" || limit < 1 || limit > 200 {
		return nil, opErr(CodePayloadInvalid, "Operation page is invalid", nil)
	}
	rows := make([]OperationRow, 0)
	if err := s.db.WithContext(ctx).Where("capability_id = ? AND operation_id > ?", capabilityID, afterID).Order("operation_id ASC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, opErr(CodeStoreUnavailable, "Operation ledger could not be inspected", err)
	}
	return rows, nil
}
func (s *Store) GetAuthorized(ctx context.Context, id, principalDigest, scopeDigest string) (OperationRow, error) {
	op, err := s.Get(ctx, id)
	if err != nil || op.PrincipalDigest != principalDigest || op.ScopeDigest != scopeDigest {
		if err != nil {
			return OperationRow{}, err
		}
		return OperationRow{}, opErr(CodeNotFound, "Operation was not found", nil)
	}
	return op, nil
}
func (s *Store) StartApplying(ctx context.Context, id string) (OperationRow, error) {
	return s.transition(ctx, id, StatusApplying, Outcome{})
}
func (s *Store) StartApplyingWithOutcome(ctx context.Context, id string, o Outcome) (OperationRow, error) {
	return s.transition(ctx, id, StatusApplying, o)
}
func (s *Store) RetryApplying(ctx context.Context, id string) (OperationRow, error) {
	return s.transition(ctx, id, StatusApplying, Outcome{})
}
func (s *Store) CompleteSucceeded(ctx context.Context, id string, o Outcome) (OperationRow, error) {
	return s.transition(ctx, id, StatusSucceeded, o)
}
func (s *Store) CompleteFailed(ctx context.Context, id string, o Outcome) (OperationRow, error) {
	return s.transition(ctx, id, StatusFailed, o)
}
func (s *Store) RequireReconcile(ctx context.Context, id string, o Outcome) (OperationRow, error) {
	return s.transition(ctx, id, StatusReconcileRequired, o)
}

func (s *Store) CheckpointApplying(ctx context.Context, id string, o Outcome) error {
	if err := validateOutcome(o); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res := s.db.WithContext(ctx).Model(&OperationRow{}).Where("operation_id = ? AND status = ?", id, StatusApplying).
		Updates(map[string]any{"result_json": []byte(o.Result), "receipt_json": []byte(o.Receipt), "receipt_ref": o.ReceiptRef, "resource_ref": o.ResourceRef, "updated_at": s.now()})
	if res.Error != nil {
		return opErr(CodeStoreUnavailable, "Operation checkpoint failed", res.Error)
	}
	if res.RowsAffected != 1 {
		return opErr(CodeIllegalTransition, "Operation is not applying", nil)
	}
	return nil
}
func (s *Store) ApplyReconcileDecision(ctx context.Context, id string, d ReconcileDecision) (OperationRow, error) {
	if d.Status == StatusSucceeded || d.Status == StatusFailed || d.Status == StatusReconcileRequired {
		return s.transition(ctx, id, d.Status, d.Outcome)
	}
	return OperationRow{}, opErr(CodeIllegalTransition, "Reconcile decision status is invalid", nil)
}
func (s *Store) transition(ctx context.Context, id string, target Status, o Outcome) (OperationRow, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	cur, err := s.Get(ctx, id)
	if err != nil {
		return OperationRow{}, err
	}
	if !CanTransition(cur.Status, target, cur.Retryable, cur.ReplaySafe) {
		return OperationRow{}, opErr(CodeIllegalTransition, "Operation state transition is not allowed", nil)
	}
	result, err := boundedJSON(o.Result, MaxResultBytes)
	if err != nil {
		return OperationRow{}, err
	}
	receipt, err := boundedJSON(o.Receipt, MaxReceiptBytes)
	if err != nil {
		return OperationRow{}, err
	}
	if err := validateOutcome(o); err != nil {
		return OperationRow{}, err
	}
	now := s.now()
	updates := map[string]any{"status": target, "updated_at": now}
	if len(result) > 0 {
		updates["result_json"] = result
	}
	if len(receipt) > 0 {
		updates["receipt_json"] = receipt
	}
	for k, v := range map[string]string{"receipt_ref": o.ReceiptRef, "resource_ref": o.ResourceRef, "revision_after": o.RevisionAfter, "error_code": o.ErrorCode, "error_message": o.ErrorMessage} {
		if t := strings.TrimSpace(v); t != "" {
			updates[k] = t
		}
	}
	switch target {
	case StatusSucceeded:
		updates["error_code"], updates["error_message"], updates["retryable"], updates["replay_safe"] = "", "", false, false
	case StatusFailed:
		updates["retryable"], updates["replay_safe"] = o.Retryable, o.ReplaySafe
	case StatusApplying:
		updates["applying_at"], updates["completed_at"], updates["error_code"], updates["error_message"], updates["retryable"], updates["replay_safe"] = now, nil, "", "", false, false
	case StatusReconcileRequired:
		updates["reconcile_count"] = gorm.Expr("reconcile_count + ?", 1)
	}
	if StatusTerminal(target) {
		updates["completed_at"] = now
	}
	res := s.db.WithContext(ctx).Model(&OperationRow{}).Where("operation_id = ? AND status = ?", id, cur.Status).Updates(updates)
	if res.Error != nil {
		return OperationRow{}, opErr(CodeStoreUnavailable, "Operation state could not be persisted", res.Error)
	}
	if res.RowsAffected != 1 {
		return OperationRow{}, opErr(CodeIllegalTransition, "Operation state changed concurrently", nil)
	}
	return s.Get(ctx, id)
}
func findBinding(ctx context.Context, db *gorm.DB, req CreateRequest) (IdempotencyRow, bool, error) {
	return sqlitegorm.FindOne[IdempotencyRow](db.WithContext(ctx), "principal_digest = ? AND scope_digest = ? AND idempotency_key = ?", req.PrincipalDigest, req.ScopeDigest, req.IdempotencyKey)
}
func sameBinding(b IdempotencyRow, req CreateRequest) bool {
	return b.CapabilityID == req.CapabilityID && b.BindingID == req.BindingID && b.OperationID == req.OperationID && b.RequestDigest == req.RequestDigest
}
func ValidateCreateRequest(req CreateRequest) error {
	if !opaqueRefPattern.MatchString(req.OperationID) || !opaqueRefPattern.MatchString(req.IdempotencyKey) || strings.TrimSpace(req.CapabilityID) == "" || strings.TrimSpace(req.BindingID) == "" || !digestPattern.MatchString(req.PrincipalDigest) || !digestPattern.MatchString(req.ScopeDigest) || !digestPattern.MatchString(req.RequestDigest) {
		return opErr(CodeIdentityRequired, "Operation identity, capability, binding, and digests are required", nil)
	}
	return validateLedgerRef(req.RevisionBefore, 160)
}
func boundedJSON(value json.RawMessage, limit int) ([]byte, error) {
	if len(value) == 0 {
		return nil, nil
	}
	if len(value) > limit {
		return nil, opErr(CodePayloadTooLarge, "Operation result or receipt exceeds the bounded ledger limit", nil)
	}
	var compact bytes.Buffer
	if !json.Valid(value) || json.Compact(&compact, value) != nil {
		return nil, opErr(CodePayloadInvalid, "Operation result or receipt is invalid JSON", nil)
	}
	if compact.Len() > limit {
		return nil, opErr(CodePayloadTooLarge, "Operation result or receipt exceeds the bounded ledger limit", nil)
	}
	return compact.Bytes(), nil
}
func validateOutcome(o Outcome) error {
	for _, c := range []struct {
		v string
		n int
	}{{o.ReceiptRef, 512}, {o.ResourceRef, 512}, {o.RevisionAfter, 160}, {o.ErrorCode, 128}, {o.ErrorMessage, 512}} {
		if err := validateLedgerRef(c.v, c.n); err != nil {
			return err
		}
	}
	return nil
}
func validateLedgerRef(v string, limit int) error {
	if v = strings.TrimSpace(v); v == "" {
		return nil
	}
	if len(v) > limit {
		return opErr(CodePayloadTooLarge, "Operation reference exceeds the bounded ledger limit", nil)
	}
	if strings.ContainsAny(v, "\x00\r\n") || filepath.IsAbs(v) || windowsAbsPattern.MatchString(v) || absPathFragmentPattern.MatchString(v) || strings.Contains(v, `\\`) {
		return opErr(CodePayloadInvalid, "Operation reference is not safe for the ledger", nil)
	}
	return nil
}
func CanonicalDigest(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", opErr(CodePayloadInvalid, "Operation request cannot be canonicalized", err)
	}
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return "", opErr(CodePayloadInvalid, "Operation request cannot be canonicalized", err)
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return "", opErr(CodePayloadInvalid, "Operation request cannot be canonicalized", err)
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
func IdentityDigest(parts ...string) string {
	h := sha256.New()
	var n [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(p))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
