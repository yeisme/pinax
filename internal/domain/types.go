package domain

type Action struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

const AgentContextSchemaVersion = "pinax.agent_context.v1"

type AgentContext struct {
	SchemaVersion string                `json:"schema_version"`
	ContextID     string                `json:"context_id"`
	SourceKind    string                `json:"source_kind"`
	DisplayTitle  string                `json:"display_title"`
	Refs          []AgentContextRef     `json:"refs"`
	Snippets      []AgentContextSnippet `json:"snippets"`
	Evidence      []string              `json:"evidence"`
	BodyExposure  string                `json:"body_exposure"`
	Actions       []Action              `json:"actions"`
}
type AgentContextRef struct {
	Kind  string `json:"kind"`
	ID    string `json:"id,omitempty"`
	Path  string `json:"path,omitempty"`
	Title string `json:"title,omitempty"`
}
type AgentContextSnippet struct {
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

type StableErrorCode = string

const (
	ErrorCodeVaultObjectRefAmbiguous        StableErrorCode = "vault_object_ref_ambiguous"
	ErrorCodeVersionReadUnavailable         StableErrorCode = "version_read_unavailable"
	ErrorCodeVersionChangedPathsUnavailable StableErrorCode = "version_changed_paths_unavailable"
	ErrorCodeAssetNotFound                  StableErrorCode = "asset_not_found"
	ErrorCodeAssetRefAmbiguous              StableErrorCode = "asset_ref_ambiguous"
	ErrorCodeAssetPayloadForbidden          StableErrorCode = "asset_payload_forbidden"
)

type CommandError struct {
	Field   string `json:"field,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *CommandError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code + ": " + e.Message
}

type Projection struct {
	AllRows        bool                `json:"-"`
	SpecVersion    string              `json:"spec_version"`
	Mode           string              `json:"mode"`
	Command        string              `json:"command"`
	Status         string              `json:"status"`
	Summary        string              `json:"summary,omitempty"`
	Facts          map[string]string   `json:"facts,omitempty"`
	Actions        []Action            `json:"actions,omitempty"`
	Evidence       []string            `json:"evidence,omitempty"`
	Data           any                 `json:"data,omitempty"`
	Warnings       []ProjectionWarning `json:"warnings,omitempty"`
	Error          *CommandError       `json:"error,omitempty"`
	PipelineStages []PipelineStage     `json:"pipeline_stages,omitempty"`
}
type ProjectionWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}
type VaultObjectKind = string

const (
	VaultObjectKindNote  VaultObjectKind = "note"
	VaultObjectKindAsset VaultObjectKind = "asset"
	VaultObjectKindFile  VaultObjectKind = "file"
)

type ManagedStatus = string

const (
	ManagedStatusRegistered ManagedStatus = "registered"
	ManagedStatusAdoptable  ManagedStatus = "adoptable"
	ManagedStatusManaged    ManagedStatus = "managed"
	ManagedStatusUnmanaged  ManagedStatus = "unmanaged"
	ManagedStatusMissing    ManagedStatus = "missing"
)

type MatchField = string

const (
	MatchFieldNoteID   MatchField = "note_id"
	MatchFieldAssetID  MatchField = "asset_id"
	MatchFieldPath     MatchField = "path"
	MatchFieldFilename MatchField = "filename"
	MatchFieldStem     MatchField = "stem"
	MatchFieldTitle    MatchField = "title"
	MatchFieldAlias    MatchField = "alias"
	MatchFieldContent  MatchField = "content"
	MatchFieldSHA256   MatchField = "sha256"
)

type VaultObjectCandidate struct {
	ObjectKind    VaultObjectKind `json:"object_kind"`
	Path          string          `json:"path"`
	Title         string          `json:"title,omitempty"`
	NoteID        string          `json:"note_id,omitempty"`
	AssetID       string          `json:"asset_id,omitempty"`
	ManagedStatus ManagedStatus   `json:"managed_status"`
	MatchFields   []MatchField    `json:"match_fields"`
	Score         int             `json:"score"`
	MediaType     string          `json:"media_type,omitempty"`
	IndexStatus   string          `json:"index_status,omitempty"`
}
type ResolverFacts struct {
	Query       string     `json:"query,omitempty"`
	Scope       string     `json:"scope,omitempty"`
	Kind        string     `json:"kind,omitempty"`
	Candidates  int        `json:"candidates,omitempty"`
	MatchField  MatchField `json:"match_field,omitempty"`
	Ambiguous   bool       `json:"ambiguous,omitempty"`
	IndexStatus string     `json:"index_status,omitempty"`
}
type VersionCapabilities struct {
	SnapshotSupported     bool `json:"snapshot_supported"`
	ChangedPathsSupported bool `json:"changed_paths_supported"`
	ReadAtRevision        bool `json:"read_at_revision_supported"`
	DiffSupported         bool `json:"diff_supported"`
}
type VersionStatus struct {
	Backend         string              `json:"backend"`
	Capabilities    VersionCapabilities `json:"capabilities"`
	WorktreeState   string              `json:"worktree_state"`
	CurrentRevision string              `json:"current_revision,omitempty"`
	LastSnapshotID  string              `json:"last_snapshot_id,omitempty"`
	LastSnapshotAt  string              `json:"last_snapshot_at,omitempty"`
}
type VersionSnapshot struct {
	SnapshotID  string        `json:"snapshot_id"`
	Backend     string        `json:"backend"`
	Message     string        `json:"message"`
	CreatedAt   string        `json:"created_at"`
	Files       int           `json:"files"`
	Bytes       int64         `json:"bytes"`
	ContentHash string        `json:"content_hash"`
	LedgerSeq   uint64        `json:"ledger_seq,omitempty"`
	IndexEpoch  uint64        `json:"index_epoch,omitempty"`
	FileFacts   []ChangedPath `json:"file_facts,omitempty"`
	Evidence    []string      `json:"evidence"`
}
type ChangedPath struct {
	Path         string          `json:"path"`
	ChangeKind   string          `json:"change_kind,omitempty"`
	ModifiedUnix int64           `json:"modified_unix,omitempty"`
	ObjectKind   VaultObjectKind `json:"object_kind,omitempty"`
	ContentHash  string          `json:"content_hash,omitempty"`
	SizeBytes    int64           `json:"size_bytes,omitempty"`
	Evidence     []string        `json:"evidence,omitempty"`
}
type DiffSummary struct {
	BaseRevision   string        `json:"base_revision"`
	TargetRevision string        `json:"target_revision"`
	FilesChanged   int           `json:"files_changed"`
	Additions      int           `json:"additions,omitempty"`
	Deletions      int           `json:"deletions,omitempty"`
	ChangedPaths   []ChangedPath `json:"changed_paths,omitempty"`
}
type VersionedFile struct {
	Path        string   `json:"path"`
	Revision    string   `json:"revision"`
	Backend     string   `json:"backend"`
	ContentHash string   `json:"content_hash,omitempty"`
	SizeBytes   int64    `json:"size_bytes,omitempty"`
	Content     string   `json:"content,omitempty"`
	Evidence    []string `json:"evidence,omitempty"`
}
type Asset struct {
	ObjectID      string               `json:"object_id,omitempty"`
	ID            string               `json:"id"`
	Path          string               `json:"path"`
	Filename      string               `json:"filename"`
	Stem          string               `json:"stem"`
	Extension     string               `json:"extension"`
	MediaType     string               `json:"media_type"`
	Size          int64                `json:"size"`
	ModifiedUnix  int64                `json:"modified_unix,omitempty"`
	Width         int                  `json:"width,omitempty"`
	Height        int                  `json:"height,omitempty"`
	SHA256        string               `json:"sha256"`
	ManagedStatus ManagedStatus        `json:"managed_status"`
	CreatedAt     string               `json:"created_at"`
	UpdatedAt     string               `json:"updated_at"`
	DisplayPath   string               `json:"display_path,omitempty"`
	Drivebridge   *DrivebridgeAssetRef `json:"drivebridge,omitempty"`
}
type DrivebridgeAssetRef struct {
	URI     string `json:"uri"`
	FileID  string `json:"file_id"`
	Version string `json:"version"`
	SHA256  string `json:"sha256,omitempty"`
	Space   string `json:"space,omitempty"`
}
type AssetManifest struct {
	SchemaVersion string  `json:"schema_version"`
	Assets        []Asset `json:"assets"`
}
type AssetLink struct {
	AssetID      string `json:"asset_id,omitempty"`
	AssetPath    string `json:"asset_path"`
	SourceNoteID string `json:"source_note_id,omitempty"`
	SourcePath   string `json:"source_path"`
	RawReference string `json:"raw_reference"`
	LinkStyle    string `json:"link_style"`
	LinkKind     string `json:"link_kind"`
	Line         int    `json:"line,omitempty"`
	Status       string `json:"status"`
}
type AssetVerification struct {
	Asset  Asset  `json:"asset"`
	Status string `json:"status"`
	SHA256 string `json:"sha256,omitempty"`
}
type AssetVerifyResult struct {
	Verified  int                 `json:"verified"`
	Missing   int                 `json:"missing"`
	Changed   int                 `json:"changed"`
	Unmanaged int                 `json:"unmanaged"`
	Orphan    int                 `json:"orphan"`
	Failed    int                 `json:"failed"`
	Results   []AssetVerification `json:"results"`
}
type AssetOperationPlan struct {
	PlanID           string          `json:"plan_id"`
	AssetID          string          `json:"asset_id,omitempty"`
	Path             string          `json:"path"`
	Operation        string          `json:"operation"`
	Risk             string          `json:"risk"`
	RequiresSnapshot bool            `json:"requires_snapshot"`
	Operations       []PlanOperation `json:"operations,omitempty"`
}
type Note struct {
	ID               string            `json:"id,omitempty"`
	ContentDigest    string            `json:"-"`
	ReaderSourceBody string            `json:"-"`
	RawSizeBytes     int64             `json:"-"`
	OversizedSource  bool              `json:"-"`
	Title            string            `json:"title"`
	Path             string            `json:"path"`
	Tags             []string          `json:"tags,omitempty"`
	Labels           []string          `json:"labels,omitempty"`
	Body             string            `json:"body,omitempty"`
	Frontmatter      map[string]string `json:"-"`
	Trust            *TrustSignals     `json:"-"`
	Project          string            `json:"project,omitempty"`
	Subproject       string            `json:"subproject,omitempty"`
	Folder           string            `json:"folder,omitempty"`
	Kind             string            `json:"kind,omitempty"`
	Status           string            `json:"status,omitempty"`
	BoardColumn      string            `json:"board_column,omitempty"`
	Milestone        string            `json:"milestone,omitempty"`
	Priority         string            `json:"priority,omitempty"`
	Due              string            `json:"due,omitempty"`
	DueAt            string            `json:"due_at,omitempty"`
	BlockedBy        []string          `json:"blocked_by,omitempty"`
	CreatedAt        string            `json:"created_at,omitempty"`
	UpdatedAt        string            `json:"updated_at,omitempty"`
}

const ProjectWorkspaceSchemaVersion = "pinax.project_workspace.v1"
const CurrentWorkspaceSchemaVersion = "pinax.current_workspace.v1"

type ProjectWorkspaceDirectory struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Status string `json:"status"`
}
type ProjectWorkspace struct {
	ObjectID        string                      `json:"object_id,omitempty"`
	ProjectObjectID string                      `json:"project_object_id,omitempty"`
	SchemaVersion   string                      `json:"schema_version"`
	Project         string                      `json:"project"`
	Subproject      string                      `json:"subproject"`
	Title           string                      `json:"title"`
	Template        string                      `json:"template"`
	WorkspacePath   string                      `json:"workspace_path"`
	Directories     []ProjectWorkspaceDirectory `json:"directories"`
	Status          string                      `json:"status"`
	CreatedAt       string                      `json:"created_at"`
	UpdatedAt       string                      `json:"updated_at"`
}
type CurrentWorkspace struct {
	SchemaVersion string `json:"schema_version"`
	Project       string `json:"project"`
	Subproject    string `json:"subproject"`
	WorkspacePath string `json:"workspace_path"`
	UpdatedAt     string `json:"updated_at"`
}
type Issue struct {
	Code    string `json:"code"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}
type PlanOperation struct {
	ObjectID                string          `json:"object_id,omitempty"`
	ObjectKind              string          `json:"object_kind,omitempty"`
	ObservedPath            string          `json:"observed_path,omitempty"`
	ExpectedRecordVersion   uint64          `json:"expected_record_version,omitempty"`
	ExpectedContentRevision ContentRevision `json:"expected_content_revision,omitempty"`
	Kind                    string          `json:"kind"`
	Path                    string          `json:"path"`
	Target                  string          `json:"target,omitempty"`
	Reason                  string          `json:"reason"`
	Status                  string          `json:"status"`
	Evidence                []string        `json:"evidence,omitempty"`
}
type RepairPlan struct {
	SchemaVersion      string            `json:"schema_version"`
	PlanID             string            `json:"plan_id"`
	CreatedAt          string            `json:"created_at"`
	ExpiresAt          string            `json:"expires_at"`
	VaultRoot          string            `json:"vault_root"`
	SourceCommand      string            `json:"source_command"`
	SourceFacts        map[string]string `json:"source_facts"`
	IssueSnapshot      []VaultIssue      `json:"issue_snapshot"`
	Operations         []RepairOperation `json:"operations"`
	SkippedIssues      []VaultIssue      `json:"skipped_issues,omitempty"`
	Status             string            `json:"status"`
	ScanDurationMillis int64             `json:"scan_duration_ms"`
	SavedPath          string            `json:"saved_path,omitempty"`
}
type RepairOperation struct {
	OperationID             string          `json:"operation_id"`
	ObjectID                string          `json:"object_id,omitempty"`
	ObjectKind              string          `json:"object_kind,omitempty"`
	ObservedPath            string          `json:"observed_path,omitempty"`
	ExpectedRecordVersion   uint64          `json:"expected_record_version,omitempty"`
	ExpectedContentRevision ContentRevision `json:"expected_content_revision,omitempty"`
	Kind                    string          `json:"kind"`
	Mode                    string          `json:"mode"`
	Risk                    string          `json:"risk"`
	Path                    string          `json:"path,omitempty"`
	Target                  string          `json:"target,omitempty"`
	NoteID                  string          `json:"note_id,omitempty"`
	IssueCode               string          `json:"issue_code"`
	Reason                  string          `json:"reason"`
	Status                  string          `json:"status"`
	Evidence                []string        `json:"evidence,omitempty"`
}
type MetadataPlan struct {
	SchemaVersion string            `json:"schema_version"`
	PlanID        string            `json:"plan_id"`
	CreatedAt     string            `json:"created_at"`
	ExpiresAt     string            `json:"expires_at"`
	VaultRoot     string            `json:"vault_root"`
	SourceCommand string            `json:"source_command"`
	SourceFacts   map[string]string `json:"source_facts"`
	Query         string            `json:"query,omitempty"`
	Operations    []PlanOperation   `json:"operations"`
	Status        string            `json:"status"`
	SavedPath     string            `json:"saved_path,omitempty"`
}
type RestorePlan struct {
	SchemaVersion  string        `json:"schema_version"`
	PlanID         string        `json:"plan_id"`
	CreatedAt      string        `json:"created_at"`
	ExpiresAt      string        `json:"expires_at"`
	VaultRoot      string        `json:"vault_root"`
	VaultHash      string        `json:"vault_hash"`
	Path           string        `json:"path"`
	Revision       string        `json:"revision"`
	GitCommit      string        `json:"git_commit,omitempty"`
	VersionBackend string        `json:"version_backend"`
	SnapshotID     string        `json:"snapshot_id,omitempty"`
	ContentHash    string        `json:"content_hash,omitempty"`
	Operation      PlanOperation `json:"operation"`
	SavedPath      string        `json:"saved_path,omitempty"`
}
type OrganizePlan struct {
	Selection        []OrganizeSelection       `json:"selection,omitempty"`
	SnapshotID       string                    `json:"snapshot_id,omitempty"`
	OperationResults []OrganizeOperationResult `json:"operation_results,omitempty"`
	SchemaVersion    string                    `json:"schema_version"`
	PlanID           string                    `json:"plan_id"`
	CreatedAt        string                    `json:"created_at"`
	ExpiresAt        string                    `json:"expires_at"`
	VaultRoot        string                    `json:"vault_root"`
	SourceCommand    string                    `json:"source_command"`
	SourceFacts      map[string]string         `json:"source_facts"`
	Operations       []OrganizeOperation       `json:"operations"`
	Status           string                    `json:"status"`
	SavedPath        string                    `json:"saved_path,omitempty"`
}
type OrganizeOperation struct {
	OperationID             string            `json:"operation_id"`
	ObjectID                string            `json:"object_id,omitempty"`
	ObjectKind              string            `json:"object_kind,omitempty"`
	ObservedPath            string            `json:"observed_path,omitempty"`
	ExpectedRecordVersion   uint64            `json:"expected_record_version,omitempty"`
	ExpectedContentRevision ContentRevision   `json:"expected_content_revision,omitempty"`
	Kind                    string            `json:"kind"`
	Mode                    string            `json:"mode"`
	Risk                    string            `json:"risk"`
	Path                    string            `json:"path,omitempty"`
	Target                  string            `json:"target,omitempty"`
	Before                  map[string]string `json:"before,omitempty"`
	After                   map[string]string `json:"after,omitempty"`
	Reason                  string            `json:"reason"`
	Evidence                []string          `json:"evidence,omitempty"`
	Status                  string            `json:"status"`
}
type OrganizePlanSummary struct {
	PlanID     string `json:"plan_id"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at"`
	Status     string `json:"status"`
	Operations int    `json:"operations"`
	SavedPath  string `json:"saved_path"`
}
type Project struct {
	ObjectID    string `json:"object_id,omitempty"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	NotesPrefix string `json:"notes_prefix"`
	CreatedAt   string `json:"created_at"`
}
type ProjectRegistry struct {
	SchemaVersion  string    `json:"schema_version"`
	CurrentProject string    `json:"current_project,omitempty"`
	Projects       []Project `json:"projects"`
}
type SavedView struct {
	ID            string            `json:"id,omitempty"`
	Name          string            `json:"name"`
	Tags          []string          `json:"tags,omitempty"`
	Group         string            `json:"group,omitempty"`
	Folder        string            `json:"folder,omitempty"`
	Kind          string            `json:"kind,omitempty"`
	Status        string            `json:"status,omitempty"`
	Sort          string            `json:"sort,omitempty"`
	Sorts         []string          `json:"sorts,omitempty"`
	Language      string            `json:"language,omitempty"`
	Query         string            `json:"query,omitempty"`
	Columns       []string          `json:"columns,omitempty"`
	GroupBy       string            `json:"group_by,omitempty"`
	CalendarField string            `json:"calendar_field,omitempty"`
	BoardColumn   string            `json:"board_column,omitempty"`
	Filters       map[string]string `json:"filters,omitempty"`
	Display       map[string]string `json:"display,omitempty"`
	Limit         int               `json:"limit,omitempty"`
	CreatedAfter  string            `json:"created_after,omitempty"`
	UpdatedBefore string            `json:"updated_before,omitempty"`
	UpdatedAt     string            `json:"updated_at"`
}
type SavedViewRegistry struct {
	SchemaVersion string      `json:"schema_version"`
	Views         []SavedView `json:"views"`
}
type FolderPurpose string

const (
	FolderPurposeNotes   FolderPurpose = "notes"
	FolderPurposeAssets  FolderPurpose = "assets"
	FolderPurposeGeneric FolderPurpose = "generic"
)

type FolderRecord struct {
	Path          string        `json:"path"`
	Purpose       FolderPurpose `json:"purpose"`
	ManagedStatus ManagedStatus `json:"managed_status"`
	CreatedAt     string        `json:"created_at,omitempty"`
	UpdatedAt     string        `json:"updated_at,omitempty"`
}
type FolderRegistry struct {
	SchemaVersion string         `json:"schema_version"`
	Folders       []FolderRecord `json:"folders"`
}
type FolderInfo struct {
	Path          string        `json:"path"`
	Purpose       FolderPurpose `json:"purpose"`
	ManagedStatus ManagedStatus `json:"managed_status"`
	Exists        bool          `json:"exists"`
	Empty         bool          `json:"empty"`
	Depth         int           `json:"depth"`
	NoteCount     int           `json:"note_count"`
	AssetCount    int           `json:"asset_count"`
	CreatedAt     string        `json:"created_at,omitempty"`
	UpdatedAt     string        `json:"updated_at,omitempty"`
}
type FolderOperationPlan struct {
	Operation string          `json:"operation"`
	Path      string          `json:"path"`
	Target    string          `json:"target,omitempty"`
	Purpose   FolderPurpose   `json:"purpose,omitempty"`
	DryRun    bool            `json:"dry_run"`
	Writes    bool            `json:"writes"`
	Effects   []PlanOperation `json:"effects,omitempty"`
}
type StorageProfile struct {
	SchemaVersion string        `json:"schema_version"`
	Backend       string        `json:"backend"`
	Local         *LocalStorage `json:"local,omitempty"`
	S3            *S3Storage    `json:"s3,omitempty"`
}
type LocalStorage struct {
	Root string `json:"root"`
}
type S3Storage struct {
	Bucket   string `json:"bucket"`
	Region   string `json:"region"`
	Prefix   string `json:"prefix,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Profile  string `json:"profile,omitempty"`
}
type DrivebridgeAttach struct {
	SchemaVersion  string              `json:"schema_version" yaml:"schema_version"`
	Consumer       string              `json:"consumer" yaml:"consumer"`
	Space          string              `json:"space" yaml:"space"`
	Kind           string              `json:"kind" yaml:"kind"`       // local | s3 | onedrive | gdrive
	Purpose        string              `json:"purpose" yaml:"purpose"` // vault
	Location       DrivebridgeLocation `json:"location" yaml:"location"`
	ConnectionID   string              `json:"connection_id,omitempty" yaml:"connection_id,omitempty"`
	IdempotencyKey string              `json:"idempotency_key" yaml:"idempotency_key"`
	ContentMode    string              `json:"content_mode" yaml:"content_mode"` // adopt_local | adopt_s3 | provider-plaintext
	AttachedAt     string              `json:"attached_at" yaml:"attached_at"`
}
type DrivebridgeLocation struct {
	Root   string `json:"root,omitempty" yaml:"root,omitempty"`
	Bucket string `json:"bucket,omitempty" yaml:"bucket,omitempty"`
	Prefix string `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	Remote string `json:"remote,omitempty" yaml:"remote,omitempty"`
}

func NewProjection(command, summary string) Projection {
	return Projection{
		SpecVersion: "1.0",
		Command:     command,
		Status:      "success",
		Summary:     summary,
		Facts:       map[string]string{},
	}
}
func NewErrorProjection(command string, err *CommandError) Projection {
	return Projection{
		SpecVersion: "1.0",
		Command:     command,
		Status:      "failed",
		Summary:     err.Message,
		Error:       err,
		Facts:       map[string]string{},
	}
}

type VaultStats struct {
	VaultPath           string         `json:"vault_path"`
	NoteCount           int            `json:"note_count"`
	TagCount            int            `json:"tag_count"`
	DirectoryCounts     map[string]int `json:"directory_counts"`
	FrontmatterCoverage int            `json:"frontmatter_coverage"`
	RecentUpdates       int            `json:"recent_updates"`
	ScanDurationMillis  int64          `json:"scan_duration_ms"`
	IndexStatus         string         `json:"index_status"`
	IndexPath           string         `json:"index_path,omitempty"`
	Notes               []NoteStat     `json:"notes,omitempty"`
}
type NoteStat struct {
	ID             string   `json:"id,omitempty"`
	Title          string   `json:"title"`
	Path           string   `json:"path"`
	Tags           []string `json:"tags,omitempty"`
	HasFrontmatter bool     `json:"has_frontmatter"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
	SizeBytes      int64    `json:"size_bytes"`
}
type DimensionCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}
type LinkKind string

const (
	LinkKindWiki     LinkKind = "wiki"
	LinkKindMarkdown LinkKind = "markdown"
)

type LinkStatus string

const (
	LinkStatusResolved  LinkStatus = "resolved"
	LinkStatusBroken    LinkStatus = "broken"
	LinkStatusAmbiguous LinkStatus = "ambiguous"
	LinkStatusExternal  LinkStatus = "external"
	LinkStatusIgnored   LinkStatus = "ignored"
)

func ValidLinkStatuses() []LinkStatus {
	return []LinkStatus{LinkStatusResolved, LinkStatusBroken, LinkStatusAmbiguous, LinkStatusExternal, LinkStatusIgnored}
}
func IsValidLinkStatus(status string) bool {
	for _, s := range ValidLinkStatuses() {
		if string(s) == status {
			return true
		}
	}
	return false
}

type NoteLink struct {
	SourcePath     string              `json:"source_path"`
	SourceTitle    string              `json:"source_title"`
	Target         string              `json:"target"`
	TargetPath     string              `json:"target_path,omitempty"`
	TargetTitle    string              `json:"target_title,omitempty"`
	Kind           string              `json:"kind"`
	Broken         bool                `json:"broken"`
	SourceObjectID string              `json:"source_object_id,omitempty"`
	TargetObjectID string              `json:"target_object_id,omitempty"`
	SourceNoteID   string              `json:"source_note_id,omitempty"`
	TargetNoteID   string              `json:"target_note_id,omitempty"`
	TargetRaw      string              `json:"target_raw,omitempty"`
	TargetAlias    string              `json:"target_alias,omitempty"`
	TargetHeading  string              `json:"target_heading,omitempty"`
	Status         string              `json:"status,omitempty"`
	Line           int                 `json:"line,omitempty"`
	Evidence       string              `json:"evidence,omitempty"`
	Candidates     []NoteLinkCandidate `json:"candidates,omitempty"`
}
type NoteLinkCandidate struct {
	ObjectID string `json:"object_id,omitempty"`
	Path     string `json:"path"`
	Title    string `json:"title"`
	NoteID   string `json:"note_id,omitempty"`
}
type NoteGraphProjection struct {
	Engine      string            `json:"engine"`
	IndexStatus string            `json:"index_status,omitempty"`
	TotalNotes  int               `json:"total_notes"`
	TotalLinks  int               `json:"total_links"`
	Resolved    int               `json:"resolved"`
	Broken      int               `json:"broken"`
	Ambiguous   int               `json:"ambiguous"`
	Ignored     int               `json:"ignored"`
	Orphans     int               `json:"orphans"`
	Facts       map[string]string `json:"facts,omitempty"`
	NextActions []Action          `json:"next_actions,omitempty"`
}
type NoteAttachment struct {
	NotePath      string `json:"note_path"`
	ReferenceText string `json:"reference_text"`
	TargetPath    string `json:"target_path"`
	Path          string `json:"path,omitempty"`
	DisplayPath   string `json:"display_path,omitempty"`
	MediaType     string `json:"media_type"`
	Exists        bool   `json:"exists"`
}
type ImportPlan struct {
	SourcePath string `json:"source_path"`
	TargetPath string `json:"target_path"`
	Status     string `json:"status"`
	Conflict   string `json:"conflict,omitempty"`
}
type VaultDoctorReport struct {
	VaultPath string         `json:"vault_path"`
	Issues    []VaultIssue   `json:"issues"`
	Counts    map[string]int `json:"counts"`
	Stats     VaultStats     `json:"stats"`
}
type VaultIssue struct {
	Code        string   `json:"issue_code"`
	Severity    string   `json:"severity"`
	Path        string   `json:"path,omitempty"`
	NoteID      string   `json:"note_id,omitempty"`
	Message     string   `json:"message"`
	Evidence    []string `json:"evidence,omitempty"`
	NextActions []Action `json:"next_actions,omitempty"`
}
type BackendKind string

const (
	BackendLocal      BackendKind = "local"
	BackendS3         BackendKind = "s3"
	BackendRclone     BackendKind = "rclone"
	BackendOneDrive   BackendKind = "onedrive"
	BackendPinaxCloud BackendKind = "pinax-cloud"
)

type BackendProfile struct {
	Name             string      `json:"name"`
	Kind             BackendKind `json:"kind"`
	Root             string      `json:"root,omitempty"`
	Bucket           string      `json:"bucket,omitempty"`
	Region           string      `json:"region,omitempty"`
	Prefix           string      `json:"prefix,omitempty"`
	Endpoint         string      `json:"endpoint,omitempty"`
	Profile          string      `json:"profile,omitempty"`
	Remote           string      `json:"remote,omitempty"`
	CredentialSource string      `json:"credential_source,omitempty"`
	Capabilities     []string    `json:"capabilities"`
	CreatedAt        string      `json:"created_at"`
	UpdatedAt        string      `json:"updated_at"`
}
type BackendRegistry struct {
	SchemaVersion  string           `json:"schema_version"`
	DefaultBackend string           `json:"default_backend,omitempty"`
	Backends       []BackendProfile `json:"backends"`
}
type BackendCapability struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Supported   bool   `json:"supported"`
}
type BackendDiffItem struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"` // create, update, delete, conflict
	Size     int64  `json:"size,omitempty"`
	Modified string `json:"modified,omitempty"`
}
type SyncConflictEntry struct {
	File     string `json:"file"`
	MainPath string `json:"main_path"`
	Size     int64  `json:"size,omitempty"`
	Modified string `json:"modified,omitempty"`
}
type SyncConflictResolutionReceipt struct {
	OperationID   string `json:"operation_id,omitempty"`
	SchemaVersion string `json:"schema_version"`
	Command       string `json:"command"`
	Status        string `json:"status"`
	ConflictFile  string `json:"conflict_file"`
	MainPath      string `json:"main_path"`
	Resolution    string `json:"resolution"`
	ReceiptPath   string `json:"receipt_path"`
	CreatedAt     string `json:"created_at"`
}
