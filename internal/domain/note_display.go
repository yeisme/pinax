package domain

type NoteDisplayKind string

const (
	NoteDisplayCard    NoteDisplayKind = "card"
	NoteDisplayDetail  NoteDisplayKind = "detail"
	NoteDisplayContext NoteDisplayKind = "context"
	NoteDisplayBody    NoteDisplayKind = "body"
)

type NoteExposure string

const (
	NoteExposurePublic      NoteExposure = "public"
	NoteExposureAgent       NoteExposure = "agent"
	NoteExposureLocalDetail NoteExposure = "local_detail"
	NoteExposureLocalBody   NoteExposure = "local_body"
)

type NoteDisplay struct {
	NoteID            string          `json:"note_id,omitempty"`
	Title             string          `json:"title,omitempty"`
	Path              string          `json:"path,omitempty"`
	Display           NoteDisplayKind `json:"display"`
	Exposure          NoteExposure    `json:"exposure"`
	Project           string          `json:"project,omitempty"`
	Subproject        string          `json:"subproject,omitempty"`
	WorkspacePath     string          `json:"workspace_path,omitempty"`
	BoardColumn       string          `json:"board_column,omitempty"`
	Kind              string          `json:"kind,omitempty"`
	Status            string          `json:"status,omitempty"`
	Tags              []string        `json:"tags,omitempty"`
	Labels            []string        `json:"labels,omitempty"`
	Milestone         string          `json:"milestone,omitempty"`
	Priority          string          `json:"priority,omitempty"`
	DueAt             string          `json:"due_at,omitempty"`
	BlockedBy         []string        `json:"blocked_by,omitempty"`
	UpdatedAt         string          `json:"updated_at,omitempty"`
	Excerpt           string          `json:"excerpt,omitempty"`
	Body              string          `json:"body,omitempty"`
	RedactionWarnings []string        `json:"redaction_warnings,omitempty"`
}
