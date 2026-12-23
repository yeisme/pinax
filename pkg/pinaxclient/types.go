package pinaxclient

import (
	"encoding/json"
	"fmt"
)

const (
	ProjectionSpecVersion       = "1.0"
	TransportManifestSchemaV1   = "pinax.transport_manifest.v1"
	ConnectionReadinessSchemaV1 = "pinax.connection_readiness.v1"
	OperationSchemaV1           = "pinax.operation.v1"

	ReadinessLayerContract         = "contract"
	ReadinessLayerTransport        = "transport"
	ReadinessLayerAuth             = "auth"
	ReadinessLayerOwner            = "owner"
	ReadinessLayerMutationRecovery = "mutation_recovery"
	ReadinessLayerProduction       = "production"

	CodeInvalidConfig           = "invalid_config"
	CodeRequestInvalid          = "request_invalid"
	CodeRequestFailed           = "request_failed"
	CodeRedirectRejected        = "redirect_rejected"
	CodeResponseTooLarge        = "response_too_large"
	CodeTokenFileInvalid        = "token_file_invalid"
	CodeTokenFileTooLarge       = "token_file_too_large"
	CodeTokenFileUnsafe         = "token_file_unsafe"
	CodeTokenFileUnreadable     = "token_file_unreadable"
	CodeUpstreamInvalidResponse = "upstream_invalid_response"
	CodeMutationOutcomeUnknown  = "mutation_outcome_unknown"
	CodeReconcileRequired       = "reconcile_required"
)

var requiredReadinessLayers = []string{
	ReadinessLayerContract, ReadinessLayerTransport, ReadinessLayerAuth,
	ReadinessLayerOwner, ReadinessLayerMutationRecovery, ReadinessLayerProduction,
}

func ReadinessLayerNames() []string { return append([]string(nil), requiredReadinessLayers...) }

type Error struct {
	Code              string            `json:"code"`
	Message           string            `json:"message"`
	HTTPStatus        int               `json:"http_status,omitempty"`
	Retryable         bool              `json:"retryable"`
	RequiredAction    string            `json:"required_action,omitempty"`
	RequestID         string            `json:"request_id,omitempty"`
	OperationRef      string            `json:"operation_ref,omitempty"`
	ReconcileRequired bool              `json:"reconcile_required"`
	Facts             map[string]string `json:"facts,omitempty"`
	Actions           []Action          `json:"actions,omitempty"`
	cause             error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.HTTPStatus > 0 {
		return fmt.Sprintf("%s: %s (HTTP %d)", e.Code, e.Message, e.HTTPStatus)
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func newError(code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

type Action struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

type CommandError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type Projection struct {
	SpecVersion string            `json:"spec_version"`
	Mode        string            `json:"mode,omitempty"`
	Command     string            `json:"command"`
	Status      string            `json:"status"`
	Summary     string            `json:"summary,omitempty"`
	Facts       map[string]string `json:"facts,omitempty"`
	Actions     []Action          `json:"actions,omitempty"`
	Evidence    []string          `json:"evidence,omitempty"`
	Data        json.RawMessage   `json:"data,omitempty"`
	Warnings    []Warning         `json:"warnings,omitempty"`
	Error       *CommandError     `json:"error,omitempty"`
	Interaction json.RawMessage   `json:"interaction,omitempty"`
}

type Manifest struct {
	SchemaVersion string               `json:"schema_version"`
	Digest        string               `json:"digest"`
	Capabilities  []ManifestCapability `json:"capabilities"`
}

type ManifestCapability struct {
	ID                  string             `json:"id"`
	Command             string             `json:"command"`
	ReleaseCore         bool               `json:"release_core"`
	Readonly            bool               `json:"readonly"`
	BodyAllowed         bool               `json:"body_allowed"`
	ApprovalRequired    bool               `json:"approval_required"`
	SnapshotRequired    bool               `json:"snapshot_required"`
	UIGroup             string             `json:"ui_group,omitempty"`
	BodyExposureDefault string             `json:"body_exposure_default,omitempty"`
	WriteGate           string             `json:"write_gate,omitempty"`
	CopyCommand         string             `json:"copy_command,omitempty"`
	LocalOnlyReason     string             `json:"local_only_reason,omitempty"`
	ExecutionLocation   string             `json:"execution_location,omitempty"`
	WriteStrategy       string             `json:"write_strategy,omitempty"`
	Recovery            *RecoveryContract  `json:"recovery,omitempty"`
	OwnerAction         *OwnerAction       `json:"owner_action,omitempty"`
	RequestSchema       string             `json:"request_schema"`
	ResponseSchema      string             `json:"response_schema"`
	Errors              []string           `json:"errors,omitempty"`
	Stability           string             `json:"stability"`
	DeclaredSurfaces    []string           `json:"declared_surfaces,omitempty"`
	AvailableSurfaces   []string           `json:"available_surfaces,omitempty"`
	Bindings            []TransportBinding `json:"bindings,omitempty"`
}

type TransportBinding struct {
	ID                string     `json:"id"`
	CapabilityID      string     `json:"capability_id"`
	Transport         string     `json:"transport"`
	Availability      string     `json:"availability"`
	BackingRef        string     `json:"backing_ref,omitempty"`
	Method            string     `json:"method,omitempty"`
	Path              string     `json:"path,omitempty"`
	ProtocolName      string     `json:"protocol_name,omitempty"`
	Readonly          bool       `json:"readonly"`
	WriteGate         string     `json:"write_gate,omitempty"`
	ExecutionLocation string     `json:"execution_location,omitempty"`
	RequestSchema     string     `json:"request_schema"`
	ResponseSchema    string     `json:"response_schema"`
	Blockers          []string   `json:"blockers,omitempty"`
	Readiness         *Readiness `json:"readiness,omitempty"`
}

type RecoveryContract struct {
	IdentityRequired bool   `json:"identity_required,omitempty"`
	StatusCommand    string `json:"status_command,omitempty"`
	ReconcileCommand string `json:"reconcile_command,omitempty"`
}

type OwnerAction struct {
	ExecutionLocation string `json:"execution_location"`
	Command           string `json:"command,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

type Readiness struct {
	Status       string   `json:"status"`
	Maturity     string   `json:"maturity"`
	Blockers     []string `json:"blockers,omitempty"`
	NextActions  []string `json:"next_actions,omitempty"`
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
}

func (r Readiness) IsReady() bool { return r.Status == "ready" }

func (r Readiness) StatusKnown() bool {
	switch r.Status {
	case "ready", "degraded", "blocked", "not_configured", "not_applicable":
		return true
	}
	return false
}

type ConnectionReadiness struct {
	SchemaVersion string               `json:"schema_version"`
	Overall       Readiness            `json:"overall"`
	Layers        map[string]Readiness `json:"layers"`
}

type Operation struct {
	SchemaVersion     string          `json:"schema_version"`
	OperationID       string          `json:"operation_id"`
	CapabilityID      string          `json:"capability_id"`
	BindingID         string          `json:"binding_id"`
	IdempotencyKey    string          `json:"idempotency_key,omitempty"`
	RequestDigest     string          `json:"request_digest,omitempty"`
	Status            string          `json:"status"`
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
	Error             *CommandError   `json:"error,omitempty"`
	CreatedAt         string          `json:"created_at"`
	UpdatedAt         string          `json:"updated_at"`
	AcceptedAt        string          `json:"accepted_at"`
	ApplyingAt        string          `json:"applying_at,omitempty"`
	CompletedAt       string          `json:"completed_at,omitempty"`
}

type RPCRequest struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params,omitempty"`
}

type MutationIdentity struct {
	OperationID    string `json:"operation_id"`
	IdempotencyKey string `json:"idempotency_key"`
}
