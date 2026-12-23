package domain

const ApplyReceiptSchemaVersion = "pinax.apply_receipt.v1"

type ApplyReceipt struct {
	OperationResults []OrganizeOperationResult `json:"operation_results,omitempty"`
	SchemaVersion    string                    `json:"schema_version"`
	ReceiptID        string                    `json:"receipt_id"`
	Command          string                    `json:"command"`
	PlanID           string                    `json:"plan_id,omitempty"`
	Status           string                    `json:"status"`
	SnapshotID       string                    `json:"snapshot_id,omitempty"`
	LedgerSeq        uint64                    `json:"ledger_seq"`
	ChangedPaths     []string                  `json:"changed_paths,omitempty"`
	Objects          []ApplyReceiptObject      `json:"objects,omitempty"`
	SyncReady        bool                      `json:"sync_ready"`
	SyncReason       string                    `json:"sync_reason"`
	SavedPath        string                    `json:"saved_path"`
	CreatedAt        string                    `json:"created_at"`
}
type ApplyReceiptObject struct {
	ObjectID              string          `json:"object_id"`
	ObjectKind            string          `json:"object_kind"`
	BeforePath            string          `json:"before_path,omitempty"`
	AfterPath             string          `json:"after_path,omitempty"`
	ExpectedRecordVersion uint64          `json:"expected_record_version,omitempty"`
	AfterRecordVersion    uint64          `json:"after_record_version,omitempty"`
	BeforeRevision        ContentRevision `json:"before_revision,omitempty"`
	AfterRevision         ContentRevision `json:"after_revision,omitempty"`
}

const ScopedOrganizePlanSchema = "pinax.organize_plan.scoped.v1"

type OrganizeSelection struct {
	ObjectID                string          `json:"object_id"`
	ObservedPath            string          `json:"observed_path"`
	ExpectedRecordVersion   uint64          `json:"expected_record_version,omitempty"`
	ExpectedContentRevision ContentRevision `json:"expected_content_revision"`
}
type OrganizeOperationResult struct {
	OperationID string `json:"operation_id"`
	ObjectID    string `json:"object_id"`
	Status      string `json:"status"`
	ErrorCode   string `json:"error_code,omitempty"`
}

const (
	PipelinePlanSchemaVersion  = "pinax.plan.v1"
	PipelineStageSchemaVersion = "pinax.pipeline.stage.v1"
)
const (
	PipelineKindOrganize  = "organize"
	PipelineKindMetadata  = "metadata"
	PipelineKindRepair    = "repair"
	PipelineKindRestore   = "restore"
	PipelineKindSync      = "sync"
	PipelineKindPublish   = "publish"
	PipelineKindProofLoop = "proof_loop"
)
const (
	PipelineStageStarted   = "stage.started"
	PipelineStageCompleted = "stage.completed"
	PipelineStageFailed    = "stage.failed"
)

type PipelineStage struct {
	SchemaVersion string         `json:"schema_version"`
	Type          string         `json:"type"`
	Pipeline      string         `json:"pipeline"`
	Stage         string         `json:"stage"`
	PlanID        string         `json:"plan_id,omitempty"`
	RunID         string         `json:"run_id,omitempty"`
	Counts        map[string]int `json:"counts,omitempty"`
	Reason        string         `json:"reason,omitempty"`
}

const RemoteCapabilitySchemaVersion = "pinax.remote.capability.v1"

type RemoteRecoveryContract struct {
	IdentityRequired bool   `json:"identity_required,omitempty"`
	StatusCommand    string `json:"status_command,omitempty"`
	ReconcileCommand string `json:"reconcile_command,omitempty"`
}
type RemoteOwnerAction struct {
	ExecutionLocation string `json:"execution_location"`
	Command           string `json:"command,omitempty"`
	Reason            string `json:"reason,omitempty"`
}
type RemoteCapability struct {
	SchemaVersion       string                  `json:"schema_version"`
	ID                  string                  `json:"id"`
	Surfaces            []string                `json:"surfaces"`
	Command             string                  `json:"command"`
	ReleaseCore         bool                    `json:"release_core"`
	Readonly            bool                    `json:"readonly"`
	BodyAllowed         bool                    `json:"body_allowed"`
	ApprovalRequired    bool                    `json:"approval_required"`
	SnapshotRequired    bool                    `json:"snapshot_required"`
	UIGroup             string                  `json:"ui_group,omitempty"`
	BodyExposureDefault string                  `json:"body_exposure_default,omitempty"`
	WriteGate           string                  `json:"write_gate,omitempty"`
	CopyCommand         string                  `json:"copy_command,omitempty"`
	LocalOnlyReason     string                  `json:"local_only_reason,omitempty"`
	ExecutionLocation   string                  `json:"execution_location,omitempty"`
	WriteStrategy       string                  `json:"write_strategy,omitempty"`
	Recovery            *RemoteRecoveryContract `json:"recovery,omitempty"`
	OwnerAction         *RemoteOwnerAction      `json:"owner_action,omitempty"`
	RequestSchema       string                  `json:"request_schema"`
	ResponseSchema      string                  `json:"response_schema"`
	Errors              []string                `json:"errors,omitempty"`
}
type RemoteRoute struct {
	RouteID             string                  `json:"route_id"`
	Surface             string                  `json:"surface"`
	Method              string                  `json:"method"`
	Path                string                  `json:"path,omitempty"`
	RPCMethod           string                  `json:"rpc_method,omitempty"`
	Command             string                  `json:"command"`
	CapabilityID        string                  `json:"capability_id"`
	SchemaVersion       string                  `json:"schema_version"`
	ReleaseCore         bool                    `json:"release_core"`
	Readonly            bool                    `json:"readonly"`
	BodyAllowed         bool                    `json:"body_allowed"`
	ApprovalRequired    bool                    `json:"approval_required"`
	SnapshotRequired    bool                    `json:"snapshot_required"`
	UIGroup             string                  `json:"ui_group,omitempty"`
	BodyExposureDefault string                  `json:"body_exposure_default,omitempty"`
	WriteGate           string                  `json:"write_gate,omitempty"`
	CopyCommand         string                  `json:"copy_command,omitempty"`
	LocalOnlyReason     string                  `json:"local_only_reason,omitempty"`
	ExecutionLocation   string                  `json:"execution_location,omitempty"`
	WriteStrategy       string                  `json:"write_strategy,omitempty"`
	Recovery            *RemoteRecoveryContract `json:"recovery,omitempty"`
	OwnerAction         *RemoteOwnerAction      `json:"owner_action,omitempty"`
	Errors              []string                `json:"errors,omitempty"`
}
