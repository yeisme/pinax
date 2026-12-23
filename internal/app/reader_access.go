package app

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yeisme/pinax/internal/app/searchops"
	"github.com/yeisme/pinax/internal/app/syncdaemon"
	pinaxassets "github.com/yeisme/pinax/internal/assets"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
	noteindex "github.com/yeisme/pinax/internal/index"
	"github.com/yeisme/pinax/internal/markdownnote"
	"github.com/yeisme/pinax/internal/notelinks"
	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/internal/records"
	"github.com/yeisme/pinax/internal/render"
	"github.com/yeisme/pinax/internal/templateengine"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
	pinaxversion "github.com/yeisme/pinax/internal/version"
	goldmark "github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	markdownast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"io"
	"io/fs"
	"maps"
	"net/mail"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"
)

const (
	ReaderScopeMetadata        = catalogschema.ReaderScopeMetadata
	ReaderScopeBody            = catalogschema.ReaderScopeBody
	ReaderScopeRelations       = catalogschema.ReaderScopeRelations
	ReaderScopeAssets          = catalogschema.ReaderScopeAssets
	readerExportHeadBytes      = 128 * 1024
	WriterScopeCapture         = catalogschema.WriterScopeCapture
	WriterScopeEditor          = catalogschema.WriterScopeEditor
	WriterScopeOrganizer       = catalogschema.WriterScopeOrganizer
	writerCaptureBindingID     = "rest.writer.capture"
	writerTagsApplyCapability  = "writer.tags.apply"
	writerTagsSourceBudget     = 1024 * 1024
	writerDailyApplyCapability = "writer.daily.apply"
	writerDailyEditCapability  = "writer.daily.edit"
	dailyApplyWireMaxBytes     = 128 * 1024
	writerEditorPayloadReserve = 128
	editorRecoveryBase         = ".pinax/editor-recovery"
	searchShowRefLimit         = 5
)
const (
	readerSearchHasImage readerSearchContent = 1 << iota
	readerSearchHasCode
	readerSearchHasFormula
	readerSearchHasTable
	readerSearchTaskOpen
	readerSearchTaskDone
)

var (
	readerNoteStatuses   = map[string]bool{"active": true, "inbox": true, "draft": true, "parked": true, "archived": true}
	readerSnippetEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")
	readerSearchHasFlags = map[string]readerSearchContent{"image": readerSearchHasImage, "code": readerSearchHasCode, "formula": readerSearchHasFormula, "table": readerSearchHasTable}
	readerReqSchemas     = map[string]string{
		"reader.recovery.lookup": catalogschema.ReaderRecoveryLookupRequestV1Alpha1, "reader.composed_document": catalogschema.ReaderComposedRequestV1Alpha1, "reader.rich_document": catalogschema.ReaderRichDocumentRequestV1Alpha1,
		"reader.daily.document": catalogschema.ReaderDailyDocumentRequestV1Alpha1, "reader.tags": catalogschema.ReaderTagsRequestV1Alpha1, "reader.graph": catalogschema.ReaderGraphRequestV1Alpha1,
		"reader.daily": catalogschema.ReaderDailyRequestV1Alpha1, "reader.source": catalogschema.ReaderSourceRequestV1Alpha1, "reader.notes": catalogschema.ReaderNotesRequestV1Alpha1,
		"reader.search": catalogschema.ReaderSearchRequestV1Alpha1, "reader.meta": catalogschema.ReaderMetaRequestV1Alpha1, "reader.document": catalogschema.ReaderDocumentRequestV1Alpha1,
		"reader.links": catalogschema.ReaderLinksRequestV1Alpha1, "reader.asset": catalogschema.ReaderAssetContentRequestV1Alpha1,
	}
	readerWikiAssetPattern        = regexp.MustCompile(`!?\[\[([^]|]+)(?:\|[^\]]*)?\]\]`)
	readerWikiNotePattern         = regexp.MustCompile(`(!?)\[\[([^|\]]+)(?:\|([^\]]+))?\]\]`)
	WriterOrganizePersistTerminal = saveOrganizePlan
	exploreScriptBlockPattern     = regexp.MustCompile(`(?is)<script\b([^>]*)>.*?</script\s*>`)
	exploreStyleBlockPattern      = regexp.MustCompile(`(?is)<style\b([^>]*)>.*?</style\s*>`)
	exploreExternalAttrPattern    = regexp.MustCompile(`(?is)\b(src|href)\s*=\s*["']([^"']*)["']`)
	exploreExternalURLPattern     = regexp.MustCompile(`(?i)^(https?:)?//|://`)
	allowedDatabasePropertyTypes  = map[string]domain.PropertyType{
		"text": domain.PropertyTypeText, "string": domain.PropertyTypeString, "number": domain.PropertyTypeNumber, "checkbox": domain.PropertyTypeCheckbox, "boolean": domain.PropertyTypeBoolean, "date": domain.PropertyTypeDate, "select": domain.PropertyTypeSelect, "multi_select": domain.PropertyTypeMultiSelect,
		"list": domain.PropertyTypeList, "url": domain.PropertyTypeURL, "email": domain.PropertyTypeEmail, "person_text": domain.PropertyTypePersonText, "relation": domain.PropertyTypeRelation, "link": domain.PropertyTypeLink, "rollup": domain.PropertyTypeRollup, "formula": domain.PropertyTypeFormula,
	}
)

type (
	ReaderSessionInfo struct {
		SessionID, BindingID string
		Scopes               []string
	}
	ReaderLimits struct {
		ListDefaultLimit          int `json:"list_default_limit"`
		ListMaxLimit              int `json:"list_max_limit"`
		SnippetMaxChars           int `json:"snippet_max_chars"`
		OutlinePageMaxEntries     int `json:"outline_page_max_entries"`
		DocumentPageMaxTextBytes  int `json:"document_page_max_text_bytes"`
		DocumentPageMaxNodes      int `json:"document_page_max_nodes"`
		DocumentResponseMaxBytes  int `json:"document_response_max_bytes"`
		DocumentSourceMaxBytes    int `json:"document_source_max_bytes"`
		DocumentTotalMaxNodes     int `json:"document_total_max_nodes"`
		AssetRangeMaxBytes        int `json:"asset_range_max_bytes"`
		SourceExportRangeMaxBytes int `json:"source_export_range_max_bytes"`
	}
	ReaderSourceDescriptor struct {
		SchemaVersion string           `json:"schema_version"`
		SessionID     string           `json:"session_id"`
		BindingID     string           `json:"binding_id"`
		DisplayName   string           `json:"display_name"`
		Capabilities  []string         `json:"capabilities"`
		Limits        ReaderLimits     `json:"limits"`
		IndexState    ReaderIndexState `json:"index_state"`
		ObservedAt    string           `json:"observed_at"`
	}
	ReaderIndexState struct {
		Status     string `json:"status"`
		Watermark  string `json:"watermark"`
		Generation int64  `json:"generation"`
	}
	ReaderNoteCard struct {
		ObjectID   string   `json:"object_id"`
		Title      string   `json:"title"`
		TitleState string   `json:"title_state,omitempty"`
		Revision   string   `json:"revision"`
		URI        string   `json:"uri"`
		Status     string   `json:"status"`
		ProjectID  *string  `json:"project_id"`
		Tags       []string `json:"tags"`
		UpdatedAt  string   `json:"updated_at"`
	}
	ReaderNoteList struct {
		Items          []ReaderNoteCard `json:"items"`
		NextCursor     string           `json:"next_cursor,omitempty"`
		ObservedAt     string           `json:"observed_at"`
		IndexWatermark string           `json:"index_watermark"`
		IndexState     ReaderIndexState `json:"index_state"`
	}
	ReaderSearchSnippet struct {
		ObjectID string `json:"object_id"`
		Snippet  string `json:"snippet"`
	}
	ReaderSearchResults struct {
		Items          []ReaderNoteCard      `json:"items"`
		Snippets       []ReaderSearchSnippet `json:"snippets"`
		NextCursor     string                `json:"next_cursor,omitempty"`
		ObservedAt     string                `json:"observed_at"`
		IndexWatermark string                `json:"index_watermark"`
		IndexState     ReaderIndexState      `json:"index_state"`
	}
	ReaderPageQuery struct {
		ProjectID, Status, Sort, Cursor string
		Tags                            []string
		Limit                           int
	}
	ReaderSourceRequest struct {
		VaultPath string
		Session   ReaderSessionInfo
	}
	ReaderNotesRequest struct {
		VaultPath    string
		Session      ReaderSessionInfo
		Query        ReaderPageQuery
		CursorSecret []byte
	}
	ReaderSearchRequest struct {
		VaultPath, QueryText string
		Session              ReaderSessionInfo
		Query                ReaderPageQuery
		CursorSecret         []byte
	}
	readerCursor struct {
		Version       int    `json:"v"`
		SessionDigest string `json:"session"`
		QueryDigest   string `json:"query"`
		Watermark     string `json:"watermark"`
		LastSortValue string `json:"last_sort"`
		LastObjectID  string `json:"last_id"`
	}
	readerSearchHit struct {
		note  domain.Note
		score int
	}
	readerSearchDSL struct {
		text          string
		tags, folders []string
		updated       []readerSearchPeriod
		words         []readerSearchWordFilter
		content       readerSearchContent
	}
	readerSearchPeriod     struct{ start, end time.Time }
	readerSearchWordFilter struct {
		operator string
		count    int
	}
	readerSearchContent      uint8
	ReaderNavigationCoverage struct {
		PageComplete   bool `json:"page_complete"`
		CorpusComplete bool `json:"corpus_complete"`
	}
	ReaderNavigationNote struct {
		ObjectID string `json:"object_id"`
		Revision string `json:"revision"`
		Title    string `json:"title"`
	}
	ReaderTag struct {
		TagID           string `json:"tag_id"`
		Path            string `json:"path"`
		ParentID        string `json:"parent_id"`
		Virtual         bool   `json:"virtual"`
		DirectCount     int    `json:"direct_count"`
		DescendantCount int    `json:"descendant_count"`
	}
	ReaderTagsPage struct {
		SchemaVersion string                   `json:"schema_version"`
		BindingID     string                   `json:"binding_id"`
		Items         []ReaderTag              `json:"items"`
		NextCursor    string                   `json:"next_cursor,omitempty"`
		Watermark     string                   `json:"watermark"`
		ObservedAt    string                   `json:"observed_at"`
		TotalTags     int                      `json:"total_tags"`
		Coverage      ReaderNavigationCoverage `json:"coverage"`
	}
	ReaderTagsRequest struct {
		VaultPath, Cursor string
		Session           ReaderSessionInfo
		Limit             int
		CursorSecret      []byte
	}
	ReaderGraphEdge struct {
		SourceID string `json:"source_id"`
		TargetID string `json:"target_id"`
	}
	ReaderGraphRequest struct {
		VaultPath, Mode, ObjectID, Revision, Cursor string
		Session                                     ReaderSessionInfo
		Hops, Limit                                 int
		CursorSecret                                []byte
	}
	ReaderGraphPage struct {
		SchemaVersion string                   `json:"schema_version"`
		BindingID     string                   `json:"binding_id"`
		Mode          string                   `json:"mode"`
		ObjectID      string                   `json:"object_id"`
		Revision      string                   `json:"revision"`
		Hops          int                      `json:"hops"`
		Nodes         []ReaderNavigationNote   `json:"nodes"`
		Edges         []ReaderGraphEdge        `json:"edges"`
		NextCursor    string                   `json:"next_cursor,omitempty"`
		Watermark     string                   `json:"watermark"`
		ObservedAt    string                   `json:"observed_at"`
		TotalNodes    int                      `json:"total_nodes"`
		TotalEdges    int                      `json:"total_edges"`
		Coverage      ReaderNavigationCoverage `json:"coverage"`
	}
	ReaderMeta struct {
		SchemaVersion string             `json:"schema_version"`
		ObjectID      string             `json:"object_id"`
		Revision      string             `json:"revision"`
		Title         string             `json:"title"`
		CreatedAt     string             `json:"created_at"`
		UpdatedAt     string             `json:"updated_at"`
		ProjectID     *string            `json:"project_id"`
		Tags          []string           `json:"tags"`
		OutgoingCount int                `json:"outgoing_count"`
		BacklinkCount int                `json:"backlink_count"`
		Stats         render.ReaderStats `json:"stats"`
	}
	ReaderDailyRequest struct {
		VaultPath, Date, Timezone string
		Session                   ReaderSessionInfo
	}
	ReaderDaily struct {
		SchemaVersion string                `json:"schema_version"`
		BindingID     string                `json:"binding_id"`
		Date          string                `json:"date"`
		Timezone      string                `json:"timezone"`
		Status        string                `json:"status"`
		Note          *ReaderNavigationNote `json:"note"`
		Watermark     string                `json:"watermark"`
		ObservedAt    string                `json:"observed_at"`
	}
	ReaderDailyDocumentRequest struct {
		Document       ReaderDocumentRequest
		Date, Timezone string
	}
	ReaderDocumentRequest struct {
		NodeProfile, VaultPath, ObjectID, Revision, Cursor, Anchor, OutlineCursor string
		workspaceDocument                                                         bool
		Session                                                                   ReaderSessionInfo
		CursorSecret                                                              []byte
	}
	ReaderDocumentPage struct {
		Stats           *render.ReaderStats         `json:"stats,omitempty"`
		SchemaVersion   string                      `json:"schema_version"`
		ObjectID        string                      `json:"object_id"`
		Revision        string                      `json:"revision"`
		CurrentRevision string                      `json:"current_revision"`
		URI             string                      `json:"uri"`
		Nodes           []render.ReaderDocumentNode `json:"nodes"`
		Outline         []render.ReaderOutlineEntry `json:"outline"`
		OutlineCursor   string                      `json:"outline_cursor,omitempty"`
		NextCursor      string                      `json:"next_cursor,omitempty"`
		Complete        bool                        `json:"complete"`
		ContentBytes    int                         `json:"content_bytes"`
		ObservedAt      string                      `json:"observed_at"`
		Warnings        []map[string]string         `json:"warnings,omitempty"`
	}
	readerDocumentCursor struct {
		Version       int    `json:"v"`
		SessionDigest string `json:"session"`
		Revision      string `json:"revision"`
		BlockIndex    int    `json:"block"`
		DroppedBlocks int    `json:"dropped"`
		Path          string `json:"path"`
	}
	ReaderRichAnnotation struct {
		Anchor      string   `json:"anchor"`
		PageAnchors []string `json:"page_anchors"`
		Kind        string   `json:"kind"`
		Source      string   `json:"source,omitempty"`
		CalloutKind string   `json:"callout_kind,omitempty"`
		Title       string   `json:"title,omitempty"`
		Fold        string   `json:"fold,omitempty"`
	}
	ReaderRichDocumentPage struct {
		SchemaVersion string                 `json:"schema_version"`
		Document      ReaderDocumentPage     `json:"document"`
		Annotations   []ReaderRichAnnotation `json:"annotations"`
	}
	ReaderEmbedTarget struct {
		ObjectID string `json:"object_id"`
		Revision string `json:"revision"`
		Anchor   string `json:"anchor,omitempty"`
	}
	ReaderEmbed struct {
		EmbedID       string             `json:"embed_id"`
		ParentEmbedID string             `json:"parent_embed_id"`
		SourceAnchor  string             `json:"source_anchor"`
		PageAnchors   []string           `json:"page_anchors"`
		Depth         int                `json:"depth"`
		Status        string             `json:"status"`
		Target        *ReaderEmbedTarget `json:"target,omitempty"`
	}
	ReaderNodeOrigin struct {
		PageAnchor   string `json:"page_anchor"`
		EmbedID      string `json:"embed_id"`
		SourceAnchor string `json:"source_anchor"`
	}
	ReaderComposedDocumentPage struct {
		SchemaVersion string                 `json:"schema_version"`
		RichDocument  ReaderRichDocumentPage `json:"rich_document"`
		Embeds        []ReaderEmbed          `json:"embeds"`
		Origins       []ReaderNodeOrigin     `json:"origins"`
	}
	readerHeadingRefs struct {
		outlines           map[string][]render.ReaderOutlineEntry
		blocks             map[string]map[string]string
		sourceBytes, nodes int
	}
	readerComposition struct {
		ctx                context.Context
		root               string
		notes              []domain.Note
		snapshot           notelinks.ResolverSnapshot
		embeds             []ReaderEmbed
		origins            map[string]ReaderNodeOrigin
		placeholders       map[string]string
		sourceBytes, nodes int
		headingRefs        readerHeadingRefs
	}
	ReaderLinkItem struct {
		ObjectID string `json:"object_id"`
		Revision string `json:"revision,omitempty"`
		Anchor   string `json:"anchor,omitempty"`
	}
	ReaderLinkPage struct {
		ObjectID           string           `json:"object_id"`
		Revision           string           `json:"revision"`
		Direction          string           `json:"direction"`
		Items              []ReaderLinkItem `json:"items"`
		NextCursor         string           `json:"next_cursor,omitempty"`
		RelationsWatermark string           `json:"relations_watermark"`
		ObservedAt         string           `json:"observed_at"`
	}
	ReaderLinksRequest struct {
		VaultPath, ObjectID, Revision, Direction, Cursor string
		Session                                          ReaderSessionInfo
		Limit                                            int
		CursorSecret                                     []byte
	}
	ReaderAssetRequest struct {
		VaultPath, AssetRef, NoteID, NoteRevision string
		Session                                   ReaderSessionInfo
	}
	ReaderAssetContent struct {
		AssetRef   string        `json:"asset_ref"`
		Mime       string        `json:"mime"`
		SizeBytes  int64         `json:"size_bytes"`
		Digest     string        `json:"digest"`
		Path       string        `json:"-"`
		ReadSeeker io.ReadSeeker `json:"-"`
	}
	ReaderSourceExportRequest struct {
		VaultPath, ObjectID, Revision string
		Session                       ReaderSessionInfo
	}
	ReaderSourceExport struct {
		ObjectID   string        `json:"object_id"`
		Revision   string        `json:"revision"`
		MediaType  string        `json:"media_type"`
		SizeBytes  int64         `json:"size_bytes"`
		Digest     string        `json:"digest"`
		ReadSeeker io.ReadSeeker `json:"-"`
	}
	readerExportTarget struct {
		note               domain.Note
		path, digest       string
		bodyStart, bodyEnd int64
	}
	readerFileStream struct {
		section *io.SectionReader
		file    *os.File
	}
	rwTryErr             struct{ err error }
	WriterCaptureRequest struct {
		VaultPath, Title, Body, Slug, Dir string
		Tags                              []string
	}
	WriterProposal  = CollaborationPreview
	WriterTagTarget struct {
		ObjectID string `json:"object_id"`
		Revision string `json:"revision"`
	}
	WriterTagsRequest struct {
		VaultPath, OperationID string
		Session                ReaderSessionInfo
		PreviewSecret          []byte
	}
	WriterTagsPlanRequest struct {
		Writer                    WriterTagsRequest
		Operation, OldTag, NewTag string
		Targets                   []WriterTagTarget
	}
	WriterTagPlanItem struct {
		ObjectID string   `json:"object_id"`
		Revision string   `json:"revision"`
		Path     string   `json:"path"`
		Before   []string `json:"before"`
		After    []string `json:"after"`
	}
	WriterTagsPlan struct {
		SchemaVersion string              `json:"schema_version"`
		OperationID   string              `json:"operation_id"`
		Operation     string              `json:"operation"`
		OldTag        string              `json:"old_tag"`
		OldTagID      string              `json:"old_tag_id"`
		NewTag        string              `json:"new_tag"`
		NewTagID      string              `json:"new_tag_id"`
		Items         []WriterTagPlanItem `json:"items"`
		Digest        string              `json:"preview_digest"`
	}
	WriterTagsLookupRequest struct {
		VaultPath, OperationID string
		Session                ReaderSessionInfo
	}
	writerTagsItemResult struct {
		ObjectID      string `json:"object_id"`
		OperationID   string `json:"operation_id"`
		Status        string `json:"status"`
		RevisionAfter string `json:"revision_after,omitempty"`
	}
	WriterDailyProposal struct {
		SchemaVersion        string `json:"schema_version"`
		OperationID          string `json:"operation_id"`
		Date                 string `json:"date"`
		Timezone             string `json:"timezone"`
		ObjectID             string `json:"object_id"`
		Path                 string `json:"path"`
		Title                string `json:"title"`
		Before               string `json:"before"`
		After                string `json:"after"`
		TemplateDigest       string `json:"template_digest"`
		PreviewDigest        string `json:"preview_digest"`
		CreatedAt            string `json:"created_at"`
		BindingID            string `json:"binding_id"`
		FrontmatterProtected bool   `json:"frontmatter_protected"`
	}
	WriterDailyRequest struct {
		VaultPath, OperationID, Date, Timezone string
		Session                                ReaderSessionInfo
		PreviewSecret                          []byte
	}
	WriterDailyEditorSourceRequest struct {
		Source         WriterEditorSourceRequest
		Date, Timezone string
	}
	WriterDailyEditRequest struct {
		Daily                    WriterDailyRequest
		ObjectID, Revision, Body string
	}
	WriterDailyEditProposal struct {
		SchemaVersion string               `json:"schema_version"`
		Date          string               `json:"date"`
		Timezone      string               `json:"timezone"`
		ObjectID      string               `json:"object_id"`
		Preview       CollaborationPreview `json:"preview"`
		Digest        string               `json:"preview_digest"`
	}
	dailyOperationResult struct {
		Date          string `json:"date"`
		Timezone      string `json:"timezone"`
		NoteID        string `json:"note_id"`
		Path          string `json:"path"`
		ContentDigest string `json:"content_digest"`
		RecordEventID string `json:"record_event_id,omitempty"`
	}
	dailyEditResult struct {
		NoteID        string `json:"note_id"`
		Path          string `json:"path"`
		ContentDigest string `json:"content_digest"`
		RecordDigest  string `json:"record_digest"`
	}
	WriterEditorSourceRequest struct {
		VaultPath, ObjectID, Revision string
		Session                       ReaderSessionInfo
	}
	WriterEditorMetadata struct {
		NoteID string   `json:"note_id"`
		Title  string   `json:"title"`
		Tags   []string `json:"tags"`
		Status string   `json:"status"`
		Kind   string   `json:"kind"`
	}
	WriterEditorBudget struct {
		MaxSourceBytes int `json:"max_source_bytes"`
		MaxBodyBytes   int `json:"max_body_bytes"`
		SourceBytes    int `json:"source_bytes"`
		BodyBytes      int `json:"body_bytes"`
	}
	WriterEditorSource struct {
		SchemaVersion        string               `json:"schema_version"`
		ObjectID             string               `json:"object_id"`
		Revision             string               `json:"revision"`
		Body                 string               `json:"body"`
		BodyDigest           string               `json:"body_digest"`
		Editable             bool                 `json:"editable"`
		ReadonlyReason       string               `json:"readonly_reason"`
		FrontmatterProtected bool                 `json:"frontmatter_protected"`
		ProtectedMetadata    WriterEditorMetadata `json:"protected_metadata"`
		Budget               WriterEditorBudget   `json:"budget"`
	}
	writerEditorSelection struct {
		WriterEditorSource
		path, raw string
	}
	editorEditProof struct {
		DesktopEdit   bool   `json:"desktop_edit"`
		NoteID        string `json:"note_id"`
		Path          string `json:"path"`
		ContentDigest string `json:"content_digest"`
		RecordDigest  string `json:"record_digest"`
		Conflict      string `json:"current_revision,omitempty"`
	}
	WriterEditorEditRequest struct {
		Source               WriterEditorSourceRequest
		IdempotencyKey, Body string
		PreviewSecret        []byte
	}
	WriterEditorEditProposal struct {
		SchemaVersion    string `json:"schema_version"`
		ObjectID         string `json:"object_id"`
		ExpectedRevision string `json:"expected_revision"`
		IdempotencyKey   string `json:"idempotency_key"`
		Path             string `json:"path"`
		Before           string `json:"before"`
		After            string `json:"after"`
		PreviewDigest    string `json:"preview_digest"`
	}
	WriterRevisionConflict struct {
		*domain.CommandError
		CurrentRevision string
		OperationID     string
	}
	editorPublishRecovery struct{ conflict *WriterRevisionConflict }
	BrowseRequest         struct{ VaultPath, Path, LazyIndex string }
	BrowseSubfolder       struct {
		Path      string `json:"path"`
		NoteCount int    `json:"note_count"`
	}
	BrowseItem struct {
		Title       string `json:"title"`
		Path        string `json:"path"`
		Kind        string `json:"kind,omitempty"`
		UpdatedAt   string `json:"updated_at,omitempty"`
		Trust       string `json:"trust"`
		Fresh       string `json:"fresh"`
		Description string `json:"description,omitempty"`
	}
	BrowseResult struct {
		Path       string            `json:"path"`
		Notes      int               `json:"notes"`
		Subfolders []BrowseSubfolder `json:"subfolders,omitempty"`
		Items      []BrowseItem      `json:"items,omitempty"`
	}
	SearchShowRequest struct{ VaultPath, NoteRef string }
	SearchShowTrust   struct {
		Tier             string `json:"tier"`
		GeneratedBy      string `json:"generated_by,omitempty"`
		GeneratedAt      string `json:"generated_at,omitempty"`
		VerifiedCount    int    `json:"verified_count"`
		VerifiedAtLatest string `json:"verified_at_latest,omitempty"`
		LatestHumanBy    string `json:"latest_human_by,omitempty"`
		LatestHumanAt    string `json:"latest_human_at,omitempty"`
		StaleAfter       string `json:"stale_after,omitempty"`
	}
	SearchShowRef struct {
		Path   string `json:"path"`
		Title  string `json:"title,omitempty"`
		Status string `json:"status,omitempty"`
	}
	SearchShowLinks struct {
		Outgoing     int             `json:"outgoing"`
		OutgoingRefs []SearchShowRef `json:"outgoing_refs,omitempty"`
		Incoming     int             `json:"incoming"`
		IncomingRefs []SearchShowRef `json:"incoming_refs,omitempty"`
	}
	SearchShowResult struct {
		Title     string          `json:"title"`
		Path      string          `json:"path"`
		NoteID    string          `json:"note_id,omitempty"`
		Kind      string          `json:"kind,omitempty"`
		Status    string          `json:"status,omitempty"`
		UpdatedAt string          `json:"updated_at,omitempty"`
		Tags      []string        `json:"tags,omitempty"`
		Trust     SearchShowTrust `json:"trust"`
		Fresh     string          `json:"fresh"`
		Snippet   string          `json:"snippet,omitempty"`
		Links     SearchShowLinks `json:"links"`
		Neighbors []SearchShowRef `json:"neighbors,omitempty"`
	}
	indexPageRender struct {
		Root, Name, Template, Path, Title, Body string
		ManagedBlocks                           []templateengine.ManagedBlock
		QueryCount                              int
	}
	propertySchemaValidation struct {
		Status        string   `json:"status"`
		CheckedValues int      `json:"checked_values"`
		InvalidValues int      `json:"invalid_values"`
		Warnings      []string `json:"warnings,omitempty"`
	}
	NoteLinkGraphRequest struct {
		VaultPath, NoteRef, Kind, Status string
		All, BrokenOnly, IncludeIgnored  bool
		Limit                            int
	}
	NoteBacklinkGraphRequest struct {
		VaultPath, NoteRef string
		IncludeBroken      bool
		Limit              int
	}
	NoteOrphansRequest struct{ VaultPath, Mode, ExcludeKind string }
)

func (s ReaderSessionInfo) HasScope(scope string) bool { return slices.Contains(s.Scopes, scope) }
func (s ReaderSessionInfo) scopeDigest() string {
	scopes := append([]string(nil), s.Scopes...)
	sort.Strings(scopes)
	sum := sha256.Sum256([]byte(s.SessionID + "\x00" + strings.Join(scopes, ",")))
	return hex.EncodeToString(sum[:8])
}
func ReaderError(code, message, hint string) *domain.CommandError { return cmdErr(code, message, hint) }
func readerErr(command string, err error) (domain.Projection, error) {
	if ce, ok := err.(*domain.CommandError); ok {
		return domain.NewErrorProjection(command, ce), err
	}
	return errorProjection(command, err), err
}
func walkVisibleMarkdown(root string, skipWalkErr bool, fn func(p, rel string, entry fs.DirEntry) error) error {
	return filepath.WalkDir(root, func(p string, entry fs.DirEntry, walkErr error) error {
		switch {
		case walkErr != nil:
			return rwPick[error](skipWalkErr, nil, walkErr)
		case entry.IsDir():
			return rwPick[error](strings.HasPrefix(entry.Name(), "."), filepath.SkipDir, nil)
		case strings.HasPrefix(entry.Name(), ".") || !strings.EqualFold(filepath.Ext(p), ".md") || !entry.Type().IsRegular():
			return nil
		}
		if rel, err := filepath.Rel(root, p); err != nil {
			return rwPick[error](skipWalkErr, nil, err)
		} else {
			return fn(p, filepath.ToSlash(rel), entry)
		}
	})
}
func probeFrontmatterHead(file *os.File, fullFallback bool) ([]byte, map[string]string, string, bool) {
	head, err := io.ReadAll(io.LimitReader(file, readerExportHeadBytes+1))
	if err != nil {
		return nil, nil, "", false
	}
	truncated := int64(len(head)) > readerExportHeadBytes
	if truncated {
		if cut := bytes.LastIndexByte(head, '\n'); cut >= 0 {
			head = head[:cut+1]
		} else {
			head = nil
		}
	}
	meta, body, diags := markdownnote.ParseFrontmatter(head)
	if truncated && (bytes.HasPrefix(head, []byte("---\n")) || bytes.HasPrefix(head, []byte("---\r\n"))) && slices.ContainsFunc(diags, func(d markdownnote.Diagnostic) bool { return d.Code == "frontmatter_unclosed" }) {
		if fullFallback {
			if _, err = file.Seek(0, io.SeekStart); err != nil {
				return nil, nil, "", false
			} else if head, err = io.ReadAll(file); err != nil {
				return nil, nil, "", false
			}
			meta, body, _ = markdownnote.ParseFrontmatter(head)
		} else if len(meta) == 0 {
			closed := append(append([]byte{}, head...), []byte("\n---\n\n")...)
			if cm, _, _ := markdownnote.ParseFrontmatter(closed); len(cm) > 0 {
				return closed, cm, "", true
			}
		}
	}
	return head, meta, body, true
}
func readerScanNotes(root string) (notes []domain.Note, err error) {
	defer rwCatch(&err)
	root, notes = rwVal(cleanVaultPath(root)), make([]domain.Note, 0)
	rwOK(walkVisibleMarkdown(root, false, func(p, rel string, entry fs.DirEntry) error {
		info, iErr := entry.Info()
		if iErr != nil {
			return nil
		}
		if info.Size() > int64(catalogschema.ReaderDocumentSourceMaxBytes) {
			file, oErr := os.Open(p)
			if oErr != nil {
				return nil
			}
			defer func() { _ = file.Close() }()
			identity, meta, _, ok := probeFrontmatterHead(file, false)
			if !ok || !isPinaxNoteFrontmatter(meta) {
				return nil
			}
			note := parseNote(rel, string(identity))
			if isSystemIndexNote(note) {
				return nil
			}
			if signals, tErr := domain.ParseTrustSignals(identity); tErr == nil {
				note.Trust = &signals
			}
			h := sha256.New()
			if _, sErr := file.Seek(0, io.SeekStart); sErr == nil {
				if _, cErr := io.Copy(h, file); cErr == nil {
					note.Body, note.ContentDigest, note.RawSizeBytes, note.OversizedSource = "", "sha256:"+hex.EncodeToString(h.Sum(nil)), info.Size(), true
					notes = append(notes, note)
				}
			}
			return nil
		}
		content, rErr := os.ReadFile(p)
		if rErr != nil {
			return rErr
		}
		meta, body, _ := markdownnote.ParseFrontmatter(content)
		if !isPinaxNoteFrontmatter(meta) {
			return nil
		}
		note := parseNote(rel, string(content))
		retainReaderBody(&note, body)
		note.ContentDigest, note.RawSizeBytes = collaborationRevision(string(content)), int64(len(content))
		if !isSystemIndexNote(note) {
			if signals, tErr := domain.ParseTrustSignals(content); tErr == nil {
				note.Trust = &signals
				notes = append(notes, note)
			}
		}
		return nil
	}))
	sort.Slice(notes, func(i, j int) bool { return notes[i].Path < notes[j].Path })
	return notes, nil
}
func readerValidateProjectFilter(root, projectID string) *domain.CommandError {
	if projectID != "" {
		if reg, err := loadProjectRegistry(root); err == nil {
			if !slices.ContainsFunc(reg.Projects, func(p domain.Project) bool { return p.Slug == projectID }) {
				return ReaderError("reader_request_invalid", "unknown project_id filter", "Use one of the registered project slugs")
			}
		}
	}
	return nil
}
func readerQueryDigest(query ReaderPageQuery, mode, queryText string) string {
	tags := append([]string(nil), query.Tags...)
	sort.Strings(tags)
	sum := sha256.Sum256([]byte(strings.Join([]string{mode, strings.ToLower(strings.TrimSpace(query.ProjectID)), strings.Join(tags, "\x00"), strings.ToLower(strings.TrimSpace(query.Status)), strings.ToLower(strings.TrimSpace(query.Sort)), strings.ToLower(strings.TrimSpace(queryText))}, "\x1f")))
	return hex.EncodeToString(sum[:12])
}
func readerCursorMAC(payload, secret []byte, session ReaderSessionInfo) []byte {
	kmac := hmac.New(sha256.New, secret)
	_, _ = kmac.Write([]byte(session.scopeDigest()))
	mac := hmac.New(sha256.New, kmac.Sum(nil))
	_, _ = mac.Write(payload)
	return mac.Sum(nil)
}
func encodeReaderCursor(cursor readerCursor, secret []byte, session ReaderSessionInfo) (string, error) {
	payload, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(readerCursorMAC(payload, secret, session)), nil
}
func decodeReaderCursor(encoded string, secret []byte, session ReaderSessionInfo, queryDigest, watermark string) (cursor readerCursor, err error) {
	defer rwCatch(&err)
	pPart, sPart, ok := strings.Cut(encoded, ".")
	rwGuard(ok, "reader_cursor_invalid", "Reader cursor is malformed or bound to another session or query", "Restart the listing from the first page")
	payload, err1 := base64.RawURLEncoding.DecodeString(pPart)
	sig, err2 := base64.RawURLEncoding.DecodeString(sPart)
	rwGuard(err1 == nil && err2 == nil && hmac.Equal(sig, readerCursorMAC(payload, secret, session)) && json.Unmarshal(payload, &cursor) == nil && cursor.Version == 1 && cursor.SessionDigest == session.scopeDigest() && cursor.QueryDigest == queryDigest, "reader_cursor_invalid", "Reader cursor is malformed or bound to another session or query", "Restart the listing from the first page")
	rwGuard(cursor.Watermark == watermark, "reader_cursor_expired", "Index generation changed since this cursor was issued", "Re-run the query from the first page")
	return cursor, nil
}
func readerIndexGate(root string, notes []domain.Note) (noteindex.Status, error) {
	status, err := noteindex.InspectReadOnly(root, notes)
	if err != nil {
		return status, ReaderError("index_unavailable", "Reader requests require a readable local index", "Run pinax index refresh --vault <vault> as the owner")
	} else if statusErr := readerIndexStatusError(status); statusErr != nil {
		return status, statusErr
	}
	return status, nil
}
func readerIndexStatusError(status noteindex.Status) *domain.CommandError {
	if status.Status == "fresh" || status.Status == "stale" || status.Status == "partial" {
		return nil
	}
	return ReaderError("index_unavailable", "Reader requests require an existing local index", "Run pinax index refresh --vault <vault> as the owner")
}
func readerWatermark(status noteindex.Status, notes []domain.Note) string {
	ids := make([]string, 0, len(notes))
	for _, n := range notes {
		tags := append([]string(nil), n.Tags...)
		sort.Strings(tags)
		ids = append(ids, strings.Join([]string{n.ID, readerNoteRevision(n), n.Title, n.Status, n.Project, strings.Join(tags, ","), strings.TrimSpace(n.UpdatedAt), strings.TrimSpace(n.CreatedAt)}, "\x1f"))
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(status.Status + "\x00" + status.SchemaVersion + "\x00" + strings.Join(ids, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:12])
}
func readerObservedAt(now time.Time) string { return now.UTC().Format(time.RFC3339) }
func readerIndexState(status noteindex.Status, watermark string) ReaderIndexState {
	return ReaderIndexState{Status: trimmedOr(map[string]string{"fresh": "ready", "partial": "partial", "stale": "stale"}[status.Status], "index_unavailable"), Watermark: watermark, Generation: int64(status.Notes)}
}
func (s *Service) ReaderSource(_ context.Context, req ReaderSourceRequest) (domain.Projection, error) {
	return rwVault("reader.source", req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(req.Session.HasScope(ReaderScopeMetadata), "insufficient_scope", "reader.source requires the "+ReaderScopeMetadata+" scope", "")
		ordinary := ordinaryNotes(rwVal(readerScanNotes(root)))
		status, gateErr := readerIndexGate(root, ordinary)
		caps := slices.DeleteFunc([]string{ReaderScopeMetadata, ReaderScopeBody, ReaderScopeRelations, ReaderScopeAssets}, func(sc string) bool { return !req.Session.HasScope(sc) })
		name := strings.TrimSpace(filepath.Base(strings.TrimSpace(root)))
		name = rwPick(name == "" || name == "." || name == "/", "Pinax vault", name)
		desc := ReaderSourceDescriptor{catalogschema.ReaderSourceV1Alpha1, req.Session.SessionID, req.Session.BindingID, name, caps, ReaderLimits{catalogschema.ReaderListDefaultLimit, catalogschema.ReaderListMaxLimit, catalogschema.ReaderSnippetMaxChars, catalogschema.ReaderOutlinePageMaxEntries, catalogschema.ReaderDocumentPageMaxTextBytes, catalogschema.ReaderDocumentPageMaxNodes, catalogschema.ReaderDocumentResponseMaxBytes, catalogschema.ReaderDocumentSourceMaxBytes, catalogschema.ReaderDocumentTotalMaxNodes, catalogschema.ReaderAssetRangeMaxBytes, catalogschema.ReaderSourceExportRangeMaxBytes}, readerIndexState(status, readerWatermark(status, ordinary)), readerObservedAt(s.currentTimeUTC())}
		if gateErr != nil {
			p := domain.NewErrorProjection("reader.source", gateErr.(*domain.CommandError))
			p.Data = map[string]any{"source": desc}
			return p, gateErr
		}
		return okProj("reader.source", "Reader source descriptor composed.", map[string]any{"source": desc}, "session_id", req.Session.SessionID, "binding_id", req.Session.BindingID, "index_status", status.Status)
	})
}
func (s *Service) ReaderNotes(_ context.Context, req ReaderNotesRequest) (domain.Projection, error) {
	return rwVault("reader.notes", req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(req.Session.HasScope(ReaderScopeMetadata), "insufficient_scope", "reader.notes requires the "+ReaderScopeMetadata+" scope", "")
		query, qErr := NormalizeReaderPageQuery(req.Query, []string{"updated_desc", "created_desc", "title_asc"}, "updated_desc")
		if qErr != nil {
			return readerErr("reader.notes", qErr)
		} else if pErr := readerValidateProjectFilter(root, query.ProjectID); pErr != nil {
			return readerErr("reader.notes", pErr)
		}
		notes := ordinaryNotes(rwVal(readerScanNotes(root)))
		status := rwVal(readerIndexGate(root, notes))
		wm, qDig := readerWatermark(status, notes), readerQueryDigest(query, "notes", "")
		notes = filterReaderNotes(notes, query)
		sort.SliceStable(notes, func(i, j int) bool {
			l, r := notes[i], notes[j]
			if query.Sort == "title_asc" {
				if lt, rt := strings.ToLower(l.Title), strings.ToLower(r.Title); lt != rt {
					return lt < rt
				}
			} else if li, rj := readerTimeValue(readerSortValue(l, query.Sort)), readerTimeValue(readerSortValue(r, query.Sort)); li != rj {
				return li > rj
			}
			return l.ID < r.ID
		})
		start := 0
		if query.Cursor != "" {
			cursor := rwVal(decodeReaderCursor(query.Cursor, req.CursorSecret, req.Session, qDig, wm))
			if cursor.LastObjectID != "" {
				start = len(notes)
				for i, n := range notes {
					after := n.ID > cursor.LastObjectID
					if query.Sort == "title_asc" {
						if v := strings.ToLower(n.Title); v != cursor.LastSortValue {
							after = v > cursor.LastSortValue
						}
					} else if item, anchor := readerTimeValue(readerSortValue(n, query.Sort)), readerTimeValue(cursor.LastSortValue); item != anchor {
						after = item < anchor
					}
					if after {
						start = i
						break
					}
				}
			}
		}
		page := rwPick[[]domain.Note](start >= len(notes), nil, notes[start:min(start+query.Limit, len(notes))])
		items := make([]ReaderNoteCard, len(page))
		for i, n := range page {
			items[i] = readerNoteCard(n)
		}
		list := ReaderNoteList{Items: items, ObservedAt: readerObservedAt(s.currentTimeUTC()), IndexWatermark: wm, IndexState: readerIndexState(status, wm)}
		if len(page) == query.Limit && len(notes) > 0 {
			last := page[len(page)-1]
			list.NextCursor = rwVal(encodeReaderCursor(readerCursor{1, req.Session.scopeDigest(), qDig, wm, readerSortValue(last, query.Sort), last.ID}, req.CursorSecret, req.Session))
		}
		return okProj("reader.notes", "Reader note page composed.", map[string]any{"notes": list}, "items", intFact(len(list.Items)), "index_watermark", wm, "sort", query.Sort)
	})
}
func (s *Service) ReaderSearch(ctx context.Context, req ReaderSearchRequest) (domain.Projection, error) {
	return rwVault("reader.search", req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(req.Session.HasScope(ReaderScopeBody), "insufficient_scope", "reader.search requires the "+ReaderScopeBody+" scope", "")
		queryText, now := strings.TrimSpace(req.QueryText), s.currentTimeUTC()
		rwGuard(queryText != "" && len([]rune(queryText)) <= catalogschema.ReaderQueryMaxChars, "reader_request_invalid", "search query must be 1-512 characters after trimming", "")
		dsl, freeText := readerSearchDSL{}, []string(nil)
		for _, token := range strings.Fields(queryText) {
			key, value, sep := strings.Cut(token, ":")
			if !sep || !slices.Contains([]string{"$tag", "$in", "$updated", "$words", "$has", "$task"}, key) {
				freeText = append(freeText, token)
				continue
			}
			ok := false
			switch key {
			case "$tag":
				var tag string
				if tag, ok = canonicalReaderTag(value); ok {
					dsl.tags = append(dsl.tags, tag)
				}
			case "$in":
				if value != "" && !strings.ContainsAny(value, "\\:") && !strings.ContainsFunc(value, unicode.IsControl) && !slices.ContainsFunc(strings.Split(value, "/"), func(p string) bool { return p == "" || strings.HasPrefix(p, ".") }) {
					dsl.folders, ok = append(dsl.folders, value), true
				}
			case "$updated":
				if value == "7d" || value == "30d" {
					dsl.updated, ok = append(dsl.updated, readerSearchPeriod{now.Add(-time.Duration(rwPick(value == "7d", 7, 30)) * 24 * time.Hour), now.Add(time.Nanosecond)}), true
				} else if st, e := time.Parse("2006-01", value); e == nil {
					dsl.updated, ok = append(dsl.updated, readerSearchPeriod{st, st.AddDate(0, 1, 0)}), true
				} else if st, e := time.Parse(time.DateOnly, value); e == nil {
					dsl.updated, ok = append(dsl.updated, readerSearchPeriod{st, st.AddDate(0, 0, 1)}), true
				}
			case "$words":
				for _, op := range []string{">=", ">", "<"} {
					if rest, cut := strings.CutPrefix(value, op); cut {
						if n, e := strconv.Atoi(rest); e == nil && !strings.HasPrefix(rest, "+") && !strings.HasPrefix(rest, "-") {
							dsl.words, ok = append(dsl.words, readerSearchWordFilter{op, n}), true
						}
						break
					}
				}
			case "$has":
				if f, hit := readerSearchHasFlags[value]; hit {
					dsl.content, ok = dsl.content|f, true
				}
			case "$task":
				if value == "open" || value == "done" {
					dsl.content, ok = dsl.content|rwPick(value == "open", readerSearchTaskOpen, readerSearchTaskDone), true
				}
			}
			rwGuard(ok, "reader_request_invalid", "Invalid reader search filter", "Use a supported search filter and value")
		}
		dsl.text = rwPick(dsl.hasFilters(), strings.Join(freeText, " "), queryText)
		req.Query.Sort = "relevance_desc"
		query, qErr := NormalizeReaderPageQuery(req.Query, []string{"relevance_desc"}, "relevance_desc")
		if qErr != nil {
			return readerErr("reader.search", qErr)
		} else if pErr := readerValidateProjectFilter(root, query.ProjectID); pErr != nil {
			return readerErr("reader.search", pErr)
		}
		notes, qDig := ordinaryNotes(rwVal(readerScanNotes(root))), readerQueryDigest(query, "search", queryText)
		var status noteindex.Status
		var wm, cursorWM string
		if dsl.hasFilters() {
			var indexed map[string]noteindex.ReaderSearchProjection
			status, indexed = noteindex.ReadReaderSearchProjections(ctx, root, notes, len(dsl.tags) != 0, dsl.needsText())
			if gErr := readerIndexStatusError(status); gErr != nil {
				return readerErr("reader.search", gErr)
			}
			wm = readerWatermark(status, notes)
			notes = rwVal(dsl.filter(ctx, filterReaderNotes(notes, query), indexed))
			cursorWM, qDig = readerNavigationDigest([]string{wm, readerWatermark(status, notes)}), readerNavigationDigest([]string{qDig, queryText})
		} else {
			status = rwVal(readerIndexGate(root, notes))
			wm = readerWatermark(status, notes)
			cursorWM, notes = wm, filterReaderNotes(notes, query)
		}
		needle, hits := strings.ToLower(dsl.text), make([]readerSearchHit, 0)
		for _, n := range notes {
			score := rwPick(needle == "", 0, rwPick(strings.Contains(strings.ToLower(n.Title), needle), 10, 0)+rwPick(slices.ContainsFunc(n.Tags, func(t string) bool { return strings.Contains(strings.ToLower(t), needle) }), 5, 0)+rwPick(strings.Contains(strings.ToLower(n.Body), needle), 1, 0))
			if needle == "" || score > 0 {
				hits = append(hits, readerSearchHit{n, score})
			}
		}
		sort.SliceStable(hits, func(i, j int) bool {
			return rwPick(hits[i].score != hits[j].score, hits[i].score > hits[j].score, hits[i].note.ID < hits[j].note.ID)
		})
		start := 0
		if query.Cursor != "" {
			cursor := rwVal(decodeReaderCursor(query.Cursor, req.CursorSecret, req.Session, qDig, cursorWM))
			if cursor.LastObjectID != "" {
				anchorScore, _ := strconv.Atoi(cursor.LastSortValue)
				start = len(hits)
				for i, h := range hits {
					if h.score < anchorScore || (h.score == anchorScore && h.note.ID > cursor.LastObjectID) {
						start = i
						break
					}
				}
			}
		}
		page := rwPick[[]readerSearchHit](start >= len(hits), nil, hits[start:min(start+query.Limit+1, len(hits))])
		more := len(page) > query.Limit
		if more {
			page = page[:query.Limit]
		}
		items, snippets := make([]ReaderNoteCard, len(page)), make([]ReaderSearchSnippet, len(page))
		for i, h := range page {
			raw := searchops.FirstSnippet(h.note.Body, dsl.text)
			if v := searchShowSnippet(h.note); v != "" && strings.Contains(strings.ToLower(v), strings.ToLower(dsl.text)) {
				raw = v
			}
			raw = strings.TrimSpace(strings.ReplaceAll(raw, "\n", " "))
			if runes := []rune(raw); len(runes) > catalogschema.ReaderSnippetMaxChars*5 {
				raw = string(runes[:catalogschema.ReaderSnippetMaxChars*5])
			}
			var b strings.Builder
			for _, r := range raw {
				if esc := readerSnippetEscaper.Replace(string(r)); len([]rune(esc)) <= catalogschema.ReaderSnippetMaxChars-len([]rune(b.String())) {
					b.WriteString(esc)
				} else {
					break
				}
			}
			items[i], snippets[i] = readerNoteCard(h.note), ReaderSearchSnippet{h.note.ID, b.String()}
		}
		results := ReaderSearchResults{Items: items, Snippets: snippets, ObservedAt: readerObservedAt(now), IndexWatermark: wm, IndexState: readerIndexState(status, wm)}
		if more {
			last := page[len(page)-1]
			results.NextCursor = rwVal(encodeReaderCursor(readerCursor{1, req.Session.scopeDigest(), qDig, cursorWM, strconv.Itoa(last.score), last.note.ID}, req.CursorSecret, req.Session))
		}
		return okProj("reader.search", "Reader search page composed.", map[string]any{"search": results}, "items", intFact(len(results.Items)), "index_watermark", wm)
	})
}
func NormalizeReaderPageQuery(query ReaderPageQuery, allowedSorts []string, defaultSort string) (ReaderPageQuery, *domain.CommandError) {
	inv := func(m string) *domain.CommandError { return ReaderError("reader_request_invalid", m, "") }
	query.Sort, query.Limit, query.Status, query.ProjectID, query.Cursor = trimmedOr(query.Sort, defaultSort), rwPick(query.Limit == 0, catalogschema.ReaderListDefaultLimit, query.Limit), strings.TrimSpace(query.Status), strings.TrimSpace(query.ProjectID), strings.TrimSpace(query.Cursor)
	switch {
	case slices.ContainsFunc(query.Tags, func(t string) bool { return strings.TrimSpace(t) == "" }):
		return query, inv("tag filters must be non-empty")
	case len(query.Tags) > 16:
		return query, inv("at most 16 tag filters are allowed")
	case query.Status != "" && !readerNoteStatuses[query.Status]:
		return query, inv("unknown note status filter")
	case !slices.Contains(allowedSorts, query.Sort):
		return query, inv("unsupported sort")
	case query.Limit < 1 || query.Limit > catalogschema.ReaderListMaxLimit:
		return query, inv("limit must be between 1 and 200")
	}
	return query, nil
}
func filterReaderNotes(notes []domain.Note, q ReaderPageQuery) []domain.Note {
	return slices.DeleteFunc(slices.Clone(notes), func(n domain.Note) bool {
		return (q.Status != "" && n.Status != q.Status) || (q.ProjectID != "" && n.Project != q.ProjectID) || slices.ContainsFunc(q.Tags, func(t string) bool { return !noteHasTag(n, t) })
	})
}
func noteHasTag(note domain.Note, tag string) bool {
	want := strings.TrimSpace(tag)
	return slices.ContainsFunc(note.Tags, func(c string) bool { return strings.EqualFold(strings.TrimSpace(c), want) })
}
func readerTimeValue(v string) int64 {
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(v)); err == nil {
		return t.Unix()
	}
	return 0
}
func readerSortValue(note domain.Note, sortKey string) string {
	if sortKey == "created_desc" {
		return strings.TrimSpace(note.CreatedAt)
	} else if sortKey == "title_asc" {
		return strings.ToLower(note.Title)
	}
	return strings.TrimSpace(note.UpdatedAt)
}
func readerNoteCard(note domain.Note) ReaderNoteCard {
	rev := readerNoteRevision(note)
	card := ReaderNoteCard{ObjectID: note.ID, Title: note.Title, TitleState: rwPick(strings.TrimSpace(note.Title) == "", "unavailable", "present"), Revision: rev, URI: "pinax://note/" + note.ID + "?v=" + rev, Status: note.Status, Tags: append([]string{}, note.Tags...), UpdatedAt: strings.TrimSpace(note.UpdatedAt)}
	if note.Project != "" {
		p := note.Project
		card.ProjectID = &p
	}
	return card
}
func readerNoteRevision(note domain.Note) string {
	return rwPick(note.ContentDigest != "", note.ContentDigest, hashString(note.Body))
}
func GenerateReaderBearer() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
func (q readerSearchDSL) hasFilters() bool {
	return len(q.tags) != 0 || len(q.folders) != 0 || len(q.updated) != 0 || q.needsText()
}
func (q readerSearchDSL) needsText() bool { return len(q.words) != 0 || q.content != 0 }
func (q readerSearchDSL) filter(ctx context.Context, notes []domain.Note, indexed map[string]noteindex.ReaderSearchProjection) ([]domain.Note, error) {
	out := make([]domain.Note, 0, len(notes))
	for _, note := range notes {
		if err := ctx.Err(); err != nil {
			return nil, err
		} else if proj, ok := indexed[note.Path]; ok && q.matches(note, proj) {
			out = append(out, note)
		}
	}
	return out, nil
}
func (q readerSearchDSL) matches(note domain.Note, proj noteindex.ReaderSearchProjection) bool {
	dir := path.Dir(note.Path)
	if slices.ContainsFunc(q.tags, func(t string) bool { return !noteHasTag(domain.Note{Tags: proj.Tags}, t) }) ||
		slices.ContainsFunc(q.folders, func(loc string) bool {
			return !matchesReaderSearchFolder(loc, proj.Folder) && !strings.EqualFold(loc, proj.Project) && !matchesReaderSearchFolder(loc, dir) && !matchesReaderSearchFolder(loc, strings.TrimPrefix(dir, "notes/"))
		}) {
		return false
	}
	if len(q.updated) > 0 {
		if updated, err := searchops.ParseUserDate(proj.Updated); err != nil || slices.ContainsFunc(q.updated, func(p readerSearchPeriod) bool { return updated.Before(p.start) || !updated.Before(p.end) }) {
			return false
		}
	}
	if !q.needsText() {
		return true
	} else if proj.Text == nil {
		return false
	}
	source := []byte(rwPick(note.ReaderSourceBody != "", note.ReaderSourceBody, trimmedOr(note.ReaderSourceBody, proj.Text.BodyText)))
	parsed := render.ParseReaderMarkdown(source)
	if len(q.words) != 0 {
		wc := render.MeasureReaderMarkdown(parsed, source).WordCount
		if slices.ContainsFunc(q.words, func(f readerSearchWordFilter) bool {
			return (f.operator == ">=" && wc < f.count) || (f.operator == ">" && wc <= f.count) || (f.operator == "<" && wc >= f.count)
		}) {
			return false
		}
	}
	if q.content == 0 {
		return true
	}
	var found readerSearchContent
	_ = ast.Walk(parsed, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		rem, feat, skip := q.content&^found, readerSearchContent(0), false
		if rem&(readerSearchHasCode|readerSearchHasFormula) != 0 && render.IsReaderMath(node, source) {
			feat, skip = readerSearchHasFormula, true
		} else {
			switch n := node.(type) {
			case *ast.Image:
				feat, skip = readerSearchHasImage, true
			case *ast.FencedCodeBlock, *ast.CodeBlock:
				feat, skip = readerSearchHasCode, true
			case *ast.CodeSpan, *ast.RawHTML, *ast.HTMLBlock:
				skip = true
			case *markdownast.Table:
				feat = readerSearchHasTable
			case *markdownast.TaskCheckBox:
				feat = rwPick(n.IsChecked, readerSearchTaskDone, readerSearchTaskOpen)
			case *ast.Text:
				if rem&readerSearchHasImage != 0 {
					if prev, ok := n.PreviousSibling().(*ast.Text); !ok || prev.Segment.Stop != n.Segment.Start {
						end := n.Segment.Stop
						for next := n.NextSibling(); next != nil; next = next.NextSibling() {
							if cand, ok := next.(*ast.Text); !ok || cand.Segment.Start != end {
								break
							} else {
								end = cand.Segment.Stop
							}
						}
						if raw := source[n.Segment.Start:end]; bytes.Contains(raw, []byte("![[")) {
							for _, m := range readerWikiAssetPattern.FindAllSubmatchIndex(raw, -1) {
								bs := m[0]
								for bs > 0 && raw[bs-1] == '\\' {
									bs--
								}
								if raw[m[0]] == '!' && (m[0]-bs)%2 == 0 && slices.ContainsFunc(pinaxassets.ExtractLinks(pinaxassets.LinkExtractionRequest{SourcePath: note.Path, Body: string(raw[m[0]:m[1]])}), func(l pinaxassets.AssetLink) bool {
									return l.LinkStyle == "wiki" && l.LinkKind == "embed" && slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg", ".avif"}, strings.ToLower(path.Ext(l.AssetPath)))
								}) {
									feat = readerSearchHasImage
									break
								}
							}
						}
					}
				}
			}
		}
		found |= feat
		if found&q.content == q.content {
			return ast.WalkStop, nil
		}
		return rwPick(skip, ast.WalkSkipChildren, ast.WalkContinue), nil
	})
	return found&q.content == q.content
}
func matchesReaderSearchFolder(location, folder string) bool {
	location, folder = strings.ToLower(location), strings.ToLower(folder)
	return location == folder || strings.HasPrefix(folder, location+"/")
}
func (s *Service) ReaderMeta(ctx context.Context, vault string, session ReaderSessionInfo, objectID, revision string) (domain.Projection, error) {
	return rwVault("reader.meta", vault, false, func(root string) (domain.Projection, error) {
		rwGuard(hasAllScopes(session, ReaderScopeMetadata, ReaderScopeRelations, ReaderScopeBody), "insufficient_scope", "Document metadata requires reader.metadata, reader.body and reader.relations", "")
		notes, _, _, err := navigationSnapshot(ctx, root, false, false)
		rwOK(err)
		note, found := findNoteByObjectID(notes, objectID)
		rwGuard(found, "reader_object_not_found", "The requested note is not visible", "")
		card := readerNoteCard(note)
		rwGuard(revision == "" || revision == card.Revision, "revision_unavailable", "The current revision differs from the requested revision", "Reopen the note at its current revision")
		if note.OversizedSource {
			e := ReaderError("document_too_large", "The document exceeds the interactive reading budget", "")
			return readerBudgetErrorProjection("reader.meta", e, objectID, card.Revision, int(note.RawSizeBytes)), e
		}
		forward, _ := readerRelationEdges(notes, note, "outgoing")
		back, _ := readerRelationEdges(notes, note, "backlinks")
		return okProj("reader.meta", "Reader document metadata observed.", map[string]any{"meta": ReaderMeta{catalogschema.ReaderMetaV1Alpha1, objectID, card.Revision, card.Title, note.CreatedAt, card.UpdatedAt, card.ProjectID, card.Tags, len(forward), len(back), render.MeasureReaderBody(readerMarkdownBody(note))}})
	})
}
func retainReaderBody(note *domain.Note, body string) {
	body = strings.Trim(body, "\r\n")
	note.Body = strings.TrimSpace(body)
	if body != note.Body {
		note.ReaderSourceBody = body
	}
}
func readerMarkdownBody(note domain.Note) string {
	return rwPick(note.ReaderSourceBody != "", note.ReaderSourceBody, note.Body)
}
func navigationSnapshot(ctx context.Context, root string, includeJournals, requireIndex bool) (notes []domain.Note, rev string, complete bool, err error) {
	defer rwCatch(&err)
	before, sErr := os.Stat(root)
	rwGuard(sErr == nil, "reader_unavailable", "The authorized source is unavailable", "")
	rwOK(ctx.Err())
	notes, sErr = readerScanNotes(root)
	rwGuard(sErr == nil, "reader_unavailable", "The source could not be inspected", "")
	if !includeJournals {
		notes = ordinaryNotes(notes)
	}
	seen, paths := make(map[string]bool, len(notes)), make([]string, 0, len(notes))
	complete = true
	for _, n := range notes {
		rwGuard(n.ID != "" && !seen[n.ID], "reader_unsupported", "Source note identities must be unique before navigation", "Repair object identities with the owner")
		seen[n.ID], paths, complete = true, append(paths, n.ID+"\x00"+n.Path+"\x00"+readerNoteRevision(n)), complete && !n.OversizedSource
	}
	if requireIndex {
		_, err = readerIndexGate(root, ordinaryNotes(notes))
		rwOK(err)
	}
	after, aErr := os.Stat(root)
	rwGuard(aErr == nil && os.SameFile(before, after), "source_changed", "The authorized source changed", "Rebind the source")
	rwOK(ctx.Err())
	sort.Strings(paths)
	return notes, collaborationRevision(string(rwVal(json.Marshal([]any{root, before.ModTime().UTC(), paths})))), complete, nil
}
func readerNavigationDigest(v any) string {
	b, _ := json.Marshal(v)
	return collaborationRevision(string(b))
}
func readerNavigationCursor(cursor string, secret []byte, session ReaderSessionInfo, digest, wm string) (c readerCursor, err error) {
	defer rwCatch(&err)
	rwGuard(len(secret) >= 16 && session.SessionID != "" && session.BindingID != "", "reader_unavailable", "Navigation requires a supervised session and cursor key", "")
	rwGuard(len(cursor) <= catalogschema.ReaderCursorMaxLength, "reader_cursor_invalid", "Reader cursor exceeds its budget", "")
	if cursor == "" {
		return readerCursor{}, nil
	}
	return decodeReaderCursor(cursor, secret, session, readerNavigationDigest([]string{digest, session.BindingID}), wm)
}
func readerNavigationNext(secret []byte, session ReaderSessionInfo, digest, wm, pos string) (string, error) {
	return encodeReaderCursor(readerCursor{1, session.scopeDigest(), readerNavigationDigest([]string{digest, session.BindingID}), wm, pos, ""}, secret, session)
}
func canonicalReaderTag(raw string) (string, bool) {
	tags, err := normalizeTagsForWrite([]string{raw})
	if err != nil || len(tags) != 1 || len(tags[0]) > 512 || slices.Contains(strings.Split(tags[0], "/"), "") {
		return "", false
	}
	return tags[0], true
}
func readerTagID(p string) string {
	return "tag-v1:" + strings.TrimPrefix(collaborationRevision(p), "sha256:")
}
func (s *Service) ReaderTags(ctx context.Context, req ReaderTagsRequest) (page ReaderTagsPage, err error) {
	defer rwCatch(&err)
	rwGuard(req.Session.HasScope(ReaderScopeMetadata), "insufficient_scope", "Tags require reader.metadata", "")
	query, qErr := NormalizeReaderPageQuery(ReaderPageQuery{Limit: req.Limit, Cursor: req.Cursor}, []string{"path_asc"}, "path_asc")
	if qErr != nil {
		return ReaderTagsPage{}, qErr
	}
	root, rErr := cleanVaultPath(req.VaultPath)
	rwGuard(rErr == nil, "reader_unavailable", "The source is unavailable", "")
	notes, wm, complete, nErr := navigationSnapshot(ctx, root, false, true)
	rwOK(nErr)
	digest := readerNavigationDigest([]any{"reader.tags", query.Limit})
	cursor := rwVal(readerNavigationCursor(query.Cursor, req.CursorSecret, req.Session, digest, wm))
	type counts struct{ direct, desc map[string]bool }
	all := map[string]*counts{}
	for _, n := range notes {
		for _, raw := range n.Tags {
			p, ok := canonicalReaderTag(raw)
			if !ok {
				complete = false
				continue
			}
			parts := strings.Split(p, "/")
			for i := range parts {
				key := strings.Join(parts[:i+1], "/")
				if all[key] == nil {
					all[key] = &counts{map[string]bool{}, map[string]bool{}}
				}
				if i == len(parts)-1 {
					all[key].direct[n.ID] = true
				} else {
					all[key].desc[n.ID] = true
				}
			}
		}
	}
	paths := slices.Sorted(maps.Keys(all))
	res := ReaderTagsPage{catalogschema.ReaderTagsV1Alpha1, req.Session.BindingID, []ReaderTag{}, "", wm, readerObservedAt(s.currentTimeUTC()), len(paths), ReaderNavigationCoverage{CorpusComplete: complete}}
	for _, p := range paths {
		if p <= cursor.LastSortValue {
			continue
		} else if len(res.Items) == query.Limit {
			break
		}
		parentID, c := "", all[p]
		if idx := strings.LastIndex(p, "/"); idx >= 0 {
			parentID = readerTagID(p[:idx])
		}
		res.Items = append(res.Items, ReaderTag{readerTagID(p), p, parentID, len(c.direct) == 0, len(c.direct), len(c.desc)})
	}
	if len(res.Items) > 0 && res.Items[len(res.Items)-1].Path != paths[len(paths)-1] {
		res.NextCursor = rwVal(readerNavigationNext(req.CursorSecret, req.Session, digest, wm, res.Items[len(res.Items)-1].Path))
	}
	res.Coverage.PageComplete = res.NextCursor == ""
	return res, nil
}
func (s *Service) ReaderGraph(ctx context.Context, req ReaderGraphRequest) (page ReaderGraphPage, err error) {
	defer rwCatch(&err)
	rwGuard(hasAllScopes(req.Session, ReaderScopeMetadata, ReaderScopeRelations), "insufficient_scope", "Graph requires reader.metadata and reader.relations", "")
	req.Limit, req.Hops = rwPick(req.Limit == 0, catalogschema.ReaderGraphMaxNodes, req.Limit), rwPick(req.Mode == "local" && req.Hops == 0, 1, req.Hops)
	rwGuard((req.Mode == "source" || req.Mode == "local") && req.Limit >= 2 && req.Limit <= catalogschema.ReaderGraphMaxNodes &&
		!(req.Mode == "source" && (req.ObjectID != "" || req.Revision != "" || req.Hops != 0)) &&
		!(req.Mode == "local" && (req.Hops < 1 || req.Hops > 2 || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterEditorSourceRequestV1Alpha1, map[string]any{"object_id": req.ObjectID, "revision": req.Revision}) != nil)),
		"reader_request_invalid", "Graph requires source mode or a fixed local object/revision with 1-2 hops", "")
	root, rErr := cleanVaultPath(req.VaultPath)
	rwGuard(rErr == nil, "reader_unavailable", "The source is unavailable", "")
	notes, wm, complete, nErr := navigationSnapshot(ctx, root, false, true)
	rwOK(nErr)
	byID := make(map[string]domain.Note, len(notes))
	for _, n := range notes {
		byID[n.ID] = n
	}
	if req.Mode == "local" {
		n, ok := byID[req.ObjectID]
		rwGuard(ok, "reader_object_not_found", "The graph center is not visible", "")
		rwGuard(readerNoteRevision(n) == req.Revision, "revision_unavailable", "The graph center revision changed", "Reopen the current revision")
	}
	digest := readerNavigationDigest([]any{"reader.graph", req.Mode, req.ObjectID, req.Revision, req.Hops, req.Limit})
	cursor := rwVal(readerNavigationCursor(req.Cursor, req.CursorSecret, req.Session, digest, wm))
	outgoing, _ := BuildEnhancedLinkGraph(notes)
	edges, seen, adj := []ReaderGraphEdge{}, map[string]bool{}, map[string][]string{}
	for _, links := range outgoing {
		for _, e := range links {
			key := e.SourceObjectID + "\x00" + e.TargetObjectID
			if e.Status == string(domain.LinkStatusResolved) && byID[e.SourceObjectID].ID != "" && byID[e.TargetObjectID].ID != "" && !seen[key] {
				seen[key], edges = true, append(edges, ReaderGraphEdge{e.SourceObjectID, e.TargetObjectID})
				adj[e.SourceObjectID], adj[e.TargetObjectID] = append(adj[e.SourceObjectID], e.TargetObjectID), append(adj[e.TargetObjectID], e.SourceObjectID)
			}
		}
	}
	selected := map[string]bool{}
	if req.Mode == "source" {
		for id := range byID {
			selected[id] = true
		}
	} else {
		selected[req.ObjectID] = true
		for depth, frontier := 0, []string{req.ObjectID}; depth < req.Hops; depth++ {
			next := []string{}
			for _, id := range frontier {
				for _, nb := range adj[id] {
					if !selected[nb] {
						selected[nb], next = true, append(next, nb)
					}
				}
			}
			frontier = next
		}
	}
	filtered, connected := edges[:0], map[string]bool{}
	for _, e := range edges {
		if selected[e.SourceID] && selected[e.TargetID] {
			filtered, connected[e.SourceID], connected[e.TargetID] = append(filtered, e), true, true
		}
	}
	edges = filtered
	sort.Slice(edges, func(i, j int) bool {
		return rwPick(edges[i].SourceID != edges[j].SourceID, edges[i].SourceID < edges[j].SourceID, edges[i].TargetID < edges[j].TargetID)
	})
	isolated := slices.DeleteFunc(slices.Sorted(maps.Keys(selected)), func(id string) bool { return connected[id] })
	offset := 0
	if req.Cursor != "" {
		o, oErr := strconv.Atoi(cursor.LastSortValue)
		rwGuard(oErr == nil && o >= 0 && o < len(edges)+len(isolated), "reader_cursor_invalid", "Graph cursor position is invalid", "")
		offset = o
	}
	res := ReaderGraphPage{catalogschema.ReaderGraphV1Alpha1, req.Session.BindingID, req.Mode, req.ObjectID, req.Revision, req.Hops, []ReaderNavigationNote{}, []ReaderGraphEdge{}, "", wm, readerObservedAt(s.currentTimeUTC()), len(selected), len(edges), ReaderNavigationCoverage{CorpusComplete: complete}}
	pageIDs := map[string]bool{}
	for offset < len(edges) {
		e := edges[offset]
		add := rwPick(!pageIDs[e.SourceID], 1, 0) + rwPick(e.TargetID != e.SourceID && !pageIDs[e.TargetID], 1, 0)
		if len(pageIDs)+add > req.Limit || len(res.Edges) >= catalogschema.ReaderGraphMaxEdges {
			break
		}
		pageIDs[e.SourceID], pageIDs[e.TargetID], res.Edges, offset = true, true, append(res.Edges, e), offset+1
	}
	for offset >= len(edges) && offset < len(edges)+len(isolated) && len(pageIDs) < req.Limit {
		pageIDs[isolated[offset-len(edges)]], offset = true, offset+1
	}
	for _, id := range slices.Sorted(maps.Keys(pageIDs)) {
		n := byID[id]
		res.Nodes = append(res.Nodes, ReaderNavigationNote{id, readerNoteRevision(n), n.Title})
	}
	if offset < len(edges)+len(isolated) {
		res.NextCursor = rwVal(readerNavigationNext(req.CursorSecret, req.Session, digest, wm, strconv.Itoa(offset)))
	}
	res.Coverage.PageComplete = res.NextCursor == ""
	rwOK(ctx.Err())
	return res, nil
}
func (s *Service) ReaderDaily(ctx context.Context, req ReaderDailyRequest) (page ReaderDaily, err error) {
	defer rwCatch(&err)
	rwGuard(req.Session.HasScope(ReaderScopeMetadata), "insufficient_scope", "Daily lookup requires reader.metadata", "")
	rwGuard(req.Session.BindingID != "" && req.Timezone != "Local" && req.Timezone != "" && !strings.HasPrefix(req.Timezone, "/") && !strings.Contains(req.Timezone, "..") && len(req.Timezone) <= 128, "reader_request_invalid", "Daily lookup requires YYYY-MM-DD and an IANA timezone", "")
	zone, zErr := time.LoadLocation(req.Timezone)
	rwGuard(zErr == nil, "reader_request_invalid", "Daily lookup requires YYYY-MM-DD and an IANA timezone", "")
	date, dErr := time.Parse("2006-01-02", req.Date)
	rwGuard(dErr == nil && date.Format("2006-01-02") == req.Date && time.Date(date.Year(), date.Month(), date.Day(), 12, 0, 0, 0, zone).Format("2006-01-02") == req.Date, "reader_request_invalid", "Daily lookup requires YYYY-MM-DD and an IANA timezone", "")
	root, rErr := cleanVaultPath(req.VaultPath)
	rwGuard(rErr == nil, "reader_unavailable", "The source is unavailable", "")
	template := rwVal(readerDailyTemplate(root))
	document, pErr := templateengine.ParseDocument("journal.daily", template)
	rwGuard(pErr == nil, "reader_unsupported", "The daily template metadata is invalid", "Repair the template with the owner")
	rel := journalPathFromPattern(document.Metadata.Output.PathPattern, "daily", req.Date)
	rwGuard(readerDailyVisiblePath(rel), "reader_unsupported", "The daily template output is not a visible note path", "")
	notes, watermark, _, nErr := navigationSnapshot(ctx, root, true, false)
	rwOK(nErr)
	recordedID := ""
	if store, cleanup, oErr := operation.OpenReadSnapshot(root); !operation.IsCode(oErr, operation.CodeNotFound) {
		rwGuard(oErr == nil, "reader_unavailable", "Daily identity history is unavailable", "")
		defer cleanup()
		for count, after := 0, ""; ; {
			rows, lErr := store.ListCapability(ctx, writerDailyApplyCapability, after, 200)
			rwGuard(lErr == nil, "reader_unavailable", "Daily identity history could not be read", "")
			count += len(rows)
			rwGuard(count <= 1000, "reader_unsupported", "Daily identity history exceeds its lookup budget", "")
			for _, row := range rows {
				if row.Status == operation.StatusFailed {
					continue
				}
				var r dailyOperationResult
				rwGuard(json.Unmarshal(row.ResultJSON, &r) == nil && r.Date != "", "reader_unavailable", "An earlier daily operation needs owner recovery", "")
				if r.Date == req.Date {
					rwGuard(row.Status == operation.StatusSucceeded && r.NoteID != "" && r.RecordEventID != "" && r.ContentDigest != "" && row.RevisionAfter == r.ContentDigest, "reader_unavailable", "The daily identity lacks a completed owner receipt", "")
					rwGuard(recordedID == "" || recordedID == r.NoteID, "reader_unsupported", "Multiple daily identities match this date", "")
					recordedID = r.NoteID
				}
			}
			if len(rows) < 200 {
				break
			}
			after = rows[len(rows)-1].OperationID
		}
	}
	res := ReaderDaily{catalogschema.ReaderDailyV1Alpha1, req.Session.BindingID, req.Date, req.Timezone, "missing", nil, readerNavigationDigest([]string{watermark, collaborationRevision(template), req.Date, req.Timezone, recordedID}), readerObservedAt(s.currentTimeUTC())}
	candidates := map[string]bool{rel: true, filepath.ToSlash(filepath.Join("notes", "daily", req.Date+".md")): true}
	for _, note := range notes {
		if (!candidates[note.Path] && note.ID != recordedID) || note.Kind != "daily" {
			continue
		}
		rwGuard(res.Note == nil && (recordedID == "" || note.ID == recordedID), "reader_unsupported", "Multiple daily journals match this calendar date", "Resolve the duplicate with the owner")
		res.Note, res.Status = &ReaderNavigationNote{note.ID, readerNoteRevision(note), note.Title}, "found"
	}
	return res, nil
}
func (s *Service) ReaderDailyDocument(ctx context.Context, req ReaderDailyDocumentRequest) (domain.Projection, error) {
	const command = "reader.daily.document"
	doc := req.Document
	return rwVault(command, doc.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(hasAllScopes(doc.Session, ReaderScopeBody, ReaderScopeMetadata), "insufficient_scope", "Daily document requires reader.body and reader.metadata", "")
		hash, hErr := hex.DecodeString(strings.TrimPrefix(doc.Revision, "sha256:"))
		rwGuard(hErr == nil && len(hash) == 32 && strings.HasPrefix(doc.Revision, "sha256:") && doc.ObjectID != "" && (doc.Cursor == "" || doc.Anchor == ""), "reader_request_invalid", "Daily document requires an exact object and revision", "")
		daily := ReaderDailyRequest{doc.VaultPath, req.Date, req.Timezone, doc.Session}
		before := rwVal(s.ReaderDaily(ctx, daily))
		rwGuard(before.Note != nil && before.Note.ObjectID == doc.ObjectID, "reader_object_not_found", "The requested daily object is not visible", "")
		rwGuard(before.Note.Revision == doc.Revision, "revision_unavailable", "The daily revision changed; reopen the original object", "")
		notes, _, _, nErr := navigationSnapshot(ctx, root, true, false)
		rwOK(nErr)
		note, found := findNoteByObjectID(notes, doc.ObjectID)
		rwGuard(found && note.Kind == "daily" && !isSystemIndexNote(note), "reader_object_not_found", "The daily object is unavailable", "")
		rwGuard(readerNoteRevision(note) == doc.Revision, "revision_unavailable", "The daily source changed while opening", "")
		p, err := s.readerDocumentSelected(ctx, doc, root, note, ordinaryNotes(notes))
		if err != nil {
			p.Actions, p.Command = nil, command
			return p, err
		}
		after := rwVal(s.ReaderDaily(ctx, daily))
		rwGuard(after.Note != nil && after.Note.ObjectID == doc.ObjectID && after.Note.Revision == doc.Revision && after.Watermark == before.Watermark, "source_changed", "Daily identity or source changed during reading", "")
		p.Command = command
		return p, nil
	})
}
func readerDailyVisiblePath(p string) bool {
	return p != "" && !filepath.IsAbs(p) && !strings.Contains(p, "\\") && !strings.ContainsAny(p, "{}\x00:") && filepath.ToSlash(filepath.Clean(p)) == p && strings.EqualFold(filepath.Ext(p), ".md") &&
		!slices.ContainsFunc(strings.Split(p, "/"), func(part string) bool { return part == "" || strings.HasPrefix(part, ".") })
}
func readerDailyTemplate(rootPath string) (res string, err error) {
	defer rwCatch(&err)
	root, oErr := os.OpenRoot(rootPath)
	rwGuard(oErr == nil, "reader_unavailable", "The source is unavailable", "")
	defer func() { _ = root.Close() }()
	parts := []string{".pinax", "templates", "journal.daily.md"}
	var selected os.FileInfo
	for i := range parts {
		info, lErr := root.Lstat(filepath.Join(parts[:i+1]...))
		if errors.Is(lErr, os.ErrNotExist) {
			return builtInTemplates()["journal.daily"], nil
		}
		rwGuard(lErr == nil, "reader_unavailable", "Daily template could not be inspected", "")
		rwGuard(info.Mode()&os.ModeSymlink == 0 && (i == len(parts)-1 || info.IsDir()) && (i < len(parts)-1 || info.Mode().IsRegular()), "reader_unsupported", "Daily template must be a regular owner file", "")
		selected = info
	}
	file, fErr := root.Open(filepath.Join(parts...))
	rwGuard(fErr == nil, "reader_unavailable", "Daily template could not be read", "")
	defer func() { _ = file.Close() }()
	opened, sErr := file.Stat()
	rwGuard(sErr == nil && os.SameFile(selected, opened) && opened.Mode().IsRegular(), "source_changed", "Daily template changed while opening", "")
	body, rErr := io.ReadAll(io.LimitReader(file, int64(catalogschema.WriterMaxBodyBytes)+1))
	rwGuard(rErr == nil, "reader_unavailable", "Daily template could not be read", "")
	rwGuard(len(body) <= catalogschema.WriterMaxBodyBytes, "reader_unsupported", "Daily template exceeds its inspection budget", "")
	current, lErr := root.Lstat(filepath.Join(parts...))
	rwGuard(lErr == nil && os.SameFile(opened, current) && opened.Size() == current.Size() && opened.ModTime().Equal(current.ModTime()), "source_changed", "Daily template changed while reading", "")
	return string(body), nil
}
func (s *readerFileStream) Read(p []byte) (int, error)           { return s.section.Read(p) }
func (s *readerFileStream) Seek(off int64, w int) (int64, error) { return s.section.Seek(off, w) }
func (s *readerFileStream) Close() error                         { return s.file.Close() }
func decodeReaderDocumentCursor(encoded string, secret []byte, session ReaderSessionInfo, revision string) (c readerDocumentCursor, err error) {
	defer rwCatch(&err)
	base, dErr := decodeReaderCursor(encoded, secret, session, fmt.Sprintf("document:%s:%s", session.scopeDigest(), revision), revision)
	if ce, ok := dErr.(*domain.CommandError); ok && ce.Code == "reader_cursor_expired" {
		return c, ReaderError("revision_unavailable", "The pinned revision changed; re-open the document at its current revision", "")
	}
	rwOK(dErr)
	parts := strings.SplitN(base.LastSortValue, "\x1f", 3)
	rwGuard(len(parts) == 3, "reader_cursor_invalid", "Reader document cursor position is malformed", "")
	blockIdx, e1 := strconv.Atoi(parts[0])
	dropped, e2 := strconv.Atoi(parts[1])
	rwGuard(e1 == nil && e2 == nil && blockIdx >= 0 && dropped >= 0, "reader_cursor_invalid", "Reader document cursor position is malformed", "")
	return readerDocumentCursor{1, base.SessionDigest, revision, blockIdx, dropped, parts[2]}, nil
}
func (s *Service) readerNoteAtRevision(ctx context.Context, root string, live domain.Note, revision string) (domain.Note, bool) {
	if revision == "" || readerNoteRevision(live) == revision {
		return live, true
	}
	snapshots, err := loadVersionSnapshots(root, 0)
	if err != nil {
		return domain.Note{}, false
	}
	for _, snap := range snapshots {
		if ctx.Err() != nil {
			return domain.Note{}, false
		}
		for _, fact := range snap.FileFacts {
			if fact.Path == live.Path {
				if file, rErr := s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: fact.Path, Revision: snap.SnapshotID}); rErr == nil {
					pinned := parseNote(fact.Path, file.Content)
					_, body, _ := markdownnote.ParseFrontmatter([]byte(file.Content))
					retainReaderBody(&pinned, body)
					pinned.ContentDigest = collaborationRevision(file.Content)
					if pinned.ID == live.ID && readerNoteRevision(pinned) == revision {
						return pinned, true
					}
				}
			}
		}
	}
	return domain.Note{}, false
}
func (s *Service) ReaderDocument(ctx context.Context, req ReaderDocumentRequest) (domain.Projection, error) {
	return rwVault("reader.document", req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(req.Session.HasScope(ReaderScopeBody), "insufficient_scope", "reader.document requires the "+ReaderScopeBody+" scope", "")
		objectID := strings.TrimSpace(req.ObjectID)
		rwGuard(objectID != "" && (req.Cursor == "" || req.Anchor == ""), "reader_request_invalid", "object_id is required and cursor/anchor are mutually exclusive", "")
		notes := rwVal(readerScanNotes(root))
		note, found := findNoteByObjectID(ordinaryNotes(notes), objectID)
		rwGuard(found, "reader_object_not_found", "The requested note is not visible", "")
		req.workspaceDocument = true
		if req.NodeProfile != "" {
			rwGuard(req.NodeProfile == "editor", "reader_request_invalid", "Unknown document node profile", "")
			req.CursorSecret = []byte(readerNavigationDigest([]any{"reader.document.editor", req.CursorSecret, objectID}))
		}
		return s.readerDocumentSelected(ctx, req, root, note, notes)
	})
}
func (s *Service) readerDocumentSelected(ctx context.Context, req ReaderDocumentRequest, root string, note domain.Note, notes []domain.Note) (p domain.Projection, err error) {
	const command = "reader.document"
	defer func() {
		if err != nil && p.Command == "" {
			p, err = readerErr(command, err)
		}
	}()
	defer rwCatch(&err)
	objectID, currentRev := note.ID, readerNoteRevision(note)
	if note.OversizedSource && (req.Revision == "" || req.Revision == currentRev) {
		ce := ReaderError("document_too_large", "The document exceeds the interactive reading budget; use the explicit source export instead", "")
		return readerBudgetErrorProjection(command, ce, objectID, currentRev, int(note.RawSizeBytes)), ce
	}
	pinnedNote, servingRev := note, trimmedOr(req.Revision, currentRev)
	var pos render.ReaderPagePosition
	if req.Cursor != "" {
		cursor := rwVal(decodeReaderDocumentCursor(req.Cursor, req.CursorSecret, req.Session, req.Revision))
		servingRev, pos = cursor.Revision, render.ReaderPagePosition{BlockIndex: cursor.BlockIndex, Path: cursor.Path, DroppedBlocks: cursor.DroppedBlocks}
		if cursor.Revision != currentRev {
			snap, ok := s.readerNoteAtRevision(ctx, root, note, cursor.Revision)
			rwGuard(ok, "revision_unavailable", "The pinned revision changed and is not recoverable from snapshots; re-open the document at its current revision", "")
			pinnedNote = snap
		}
	} else {
		if rev := strings.TrimSpace(req.Revision); rev != "" && rev != currentRev {
			snap, ok := s.readerNoteAtRevision(ctx, root, note, rev)
			rwGuard(ok, "revision_unavailable", "The requested revision is no longer available", "Re-open the note at its current revision")
			pinnedNote = snap
		}
		if req.Anchor != "" {
			doc, docErr := s.buildReaderDocumentForSession(ctx, root, pinnedNote, notes, req)
			if docErr != nil {
				return readerDocumentBudgetProjection(command, docErr, objectID, servingRev, len(pinnedNote.Body))
			}
			block := render.LocateReaderAnchor(doc, req.Anchor)
			rwGuard(block >= 0, "reader_request_invalid", "unknown anchor for this revision", "")
			pos.BlockIndex = block
		}
	}
	doc, docErr := s.buildReaderDocumentForSession(ctx, req.VaultPath, pinnedNote, notes, req)
	if docErr != nil {
		return readerDocumentBudgetProjection(command, docErr, objectID, servingRev, len(pinnedNote.Body))
	}
	page := rwVal(s.paginateReaderPage(doc, pinnedNote.ID, servingRev, currentRev, req, req.CursorSecret, pos))
	if req.workspaceDocument {
		stats := render.MeasureReaderBody(readerMarkdownBody(pinnedNote))
		page.Stats = &stats
	}
	return okProj(command, "Reader document page composed.", map[string]any{"document": page}, "object_id", page.ObjectID, "revision", page.Revision, "current_revision", page.CurrentRevision, "complete", boolFact(page.Complete), "content_bytes", intFact(page.ContentBytes), "source_size_bytes", intFact(len(pinnedNote.Body)))
}
func (s *Service) paginateReaderPage(doc render.ReaderDocument, objectID, revision, liveRev string, req ReaderDocumentRequest, secret []byte, pos render.ReaderPagePosition) (page ReaderDocumentPage, err error) {
	defer rwCatch(&err)
	rendered := render.PaginateReaderDocument(doc, pos)
	var warnings []map[string]string
	for _, w := range rendered.Warnings {
		warnings = append(warnings, map[string]string{"code": w, "message": w})
	}
	res := ReaderDocumentPage{SchemaVersion: "pinax.reader.document.v1alpha1", ObjectID: objectID, Revision: revision, CurrentRevision: liveRev, URI: "pinax://note/" + objectID + "?v=" + revision, Nodes: rwPick(rendered.Nodes != nil, rendered.Nodes, []render.ReaderDocumentNode{}), Complete: rendered.Complete, ContentBytes: rendered.ContentBytes, ObservedAt: readerObservedAt(s.currentTimeUTC()), Warnings: warnings}
	if rendered.Next != nil {
		res.NextCursor = rwVal(encodeReaderCursor(readerCursor{1, req.Session.scopeDigest(), fmt.Sprintf("document:%s:%s", req.Session.scopeDigest(), revision), revision, fmt.Sprintf("%d\x1f%d\x1f%s", rendered.Next.BlockIndex, rendered.Next.DroppedBlocks, rendered.Next.Path), ""}, secret, req.Session))
	}
	offset := 0
	if req.OutlineCursor != "" {
		base, dErr := decodeReaderCursor(req.OutlineCursor, secret, req.Session, "outline:"+revision, revision)
		rwGuard(dErr == nil, "reader_cursor_invalid", "outline cursor is malformed or bound to another session or revision", "Restart the outline from its first page")
		o, pErr := strconv.Atoi(strings.TrimSpace(base.LastSortValue))
		rwGuard(pErr == nil && o >= 0, "reader_cursor_invalid", "outline cursor is malformed or bound to another session or revision", "Restart the outline from its first page")
		offset = o
	}
	entries, next := render.ReaderOutlinePage(doc, offset)
	res.Outline = rwPick(entries != nil, entries, []render.ReaderOutlineEntry{})
	if next > 0 {
		res.OutlineCursor = rwVal(encodeReaderCursor(readerCursor{1, req.Session.scopeDigest(), "outline:" + revision, revision, strconv.Itoa(next), ""}, secret, req.Session))
	}
	return res, nil
}
func readerDocumentBudgetProjection(command string, err error, objectID, revision string, sourceSizeBytes int) (domain.Projection, error) {
	if bErr, ok := err.(*render.ReaderBudgetError); ok {
		ce := ReaderError(rwPick(bErr.Code == "document_too_large", "document_too_large", "document_budget_exceeded"), "The document exceeds the interactive reading budget; use the explicit source export instead", "")
		return readerBudgetErrorProjection(command, ce, objectID, revision, sourceSizeBytes), ce
	}
	return domain.NewErrorProjection(command, &domain.CommandError{Code: "reader_unavailable", Message: "Reader document failed"}), err
}
func readerBudgetErrorProjection(command string, ce *domain.CommandError, objectID, revision string, sourceSizeBytes int) domain.Projection {
	p := domain.NewErrorProjection(command, ce)
	p.Facts["revision"], p.Facts["source_size_bytes"], p.Actions = revision, strconv.Itoa(sourceSizeBytes), acts("source_export", "GET /v1/reader/notes/"+objectID+"/source?revision="+revision)
	return p
}
func findNoteByObjectID(notes []domain.Note, objectID string) (domain.Note, bool) {
	for _, n := range notes {
		if n.ID == objectID {
			return n, true
		}
	}
	return domain.Note{}, false
}
func (s *Service) buildReaderDocumentForSession(ctx context.Context, root string, note domain.Note, notes []domain.Note, req ReaderDocumentRequest) (doc render.ReaderDocument, err error) {
	fences := s.buildScopedFenceHandlers(ctx, root, note, notes, req.Session.Scopes)
	if req.workspaceDocument {
		doc, err = render.BuildReaderDocumentForWorkspace(rwPick(req.NodeProfile == "editor", readerMarkdownBody(note), note.Body), fences, req.NodeProfile == "editor")
	} else {
		doc, err = render.BuildReaderDocumentWithFences(note.Body, fences)
	}
	if err != nil {
		return doc, err
	}
	for _, perr := range []error{resolveReaderAssetRefs(root, note, &doc), resolveReaderNoteRefs(note, notes, &doc)} {
		if _, ok := perr.(*render.ReaderBudgetError); ok {
			return doc, perr
		}
	}
	return doc, nil
}
func claimReaderAnchor(doc *render.ReaderDocument, base string, topIndex int) string {
	for anchor, suffix := base, 2; ; anchor, suffix = fmt.Sprintf("%s-%d", base, suffix), suffix+1 {
		if _, exists := doc.AnchorIndex[anchor]; !exists {
			doc.AnchorIndex[anchor] = topIndex
			return anchor
		}
	}
}
func isReaderTextContext(n *render.ReaderDocumentNode) bool {
	return n.Type == "paragraph" || n.Type == "heading" || n.Type == "table" || (n.Type == "continuation" && n.OriginalType == "table")
}
func resolveReaderNoteRefs(source domain.Note, notes []domain.Note, doc *render.ReaderDocument) error {
	return resolveReaderNoteRefsWithBudget(source, notes, doc, &readerHeadingRefs{})
}
func resolveReaderNoteRefsWithBudget(source domain.Note, notes []domain.Note, doc *render.ReaderDocument, headingRefs *readerHeadingRefs) error {
	snapshot, resErr := notelinks.BuildResolverSnapshot(notes), error(nil)
	resolvedTarget := func(raw notelinks.RawLink) (domain.Note, bool) {
		if raw.Target == "" && raw.Heading != "" {
			return source, true
		}
		res := notelinks.ResolveLinkTarget(source, raw, snapshot)
		if res.Link.Status != string(domain.LinkStatusResolved) || res.Link.TargetObjectID == "" {
			return domain.Note{}, false
		} else if res.Link.TargetObjectID == source.ID && raw.Heading != "" {
			return source, true
		}
		for _, c := range notes {
			if c.ID == res.Link.TargetObjectID && c.ID != source.ID {
				return c, true
			}
		}
		return domain.Note{}, false
	}
	var walk func(n *render.ReaderDocumentNode, top int) bool
	walk = func(n *render.ReaderDocumentNode, top int) bool {
		if n.Type == "link" && n.Ref != "" {
			cleanTarget, heading := notelinks.NormalizeMarkdownLinkTarget(n.Ref)
			heading = rwPick(strings.HasPrefix(n.Ref, "#"), strings.TrimPrefix(n.Ref, "#"), heading)
			if target, ok := resolvedTarget(notelinks.RawLink{Kind: "markdown", Target: cleanTarget, Heading: heading}); ok {
				if uri, found, err := headingRefs.uri(target, heading); err != nil {
					resErr = err
					return false
				} else if found {
					n.Ref = uri
				} else if heading != "" {
					n.Type, n.Ref = "unsupported", ""
				}
			}
		}
		origLen := len(n.Children)
		if isReaderTextContext(n) && n.Text != "" {
			for _, m := range readerWikiNotePattern.FindAllStringSubmatchIndex(n.Text, -1) {
				var g [4]string
				g[0] = n.Text[m[0]:m[1]]
				for i := 1; i < len(m)/2; i++ {
					if m[i*2] >= 0 {
						g[i] = n.Text[m[i*2]:m[i*2+1]]
					}
				}
				if g[1] == "!" || slices.ContainsFunc(n.Tokens, func(t [2]int) bool { return t[0] <= m[4] && m[4] < t[1] }) {
					continue
				}
				wt, wa, wh := notelinks.SplitWikiLinkParts(rwPick(g[3] != "", g[2]+"|"+g[3], g[2]))
				if target, ok := resolvedTarget(notelinks.RawLink{Kind: "wiki", Raw: g[0], Target: wt, Alias: wa, Heading: wh}); ok {
					if uri, found, err := headingRefs.uri(target, wh); err != nil {
						resErr = err
						return false
					} else if found {
						if doc.NodeCount++; doc.NodeCount >= render.ReaderTotalMaxNodes {
							return false
						}
						n.Children = append(n.Children, render.ReaderDocumentNode{Type: "link", Anchor: claimReaderAnchor(doc, fmt.Sprintf("%s-noteref-%d", n.Anchor, len(n.Children)+1), top), Text: trimmedOr(wa, target.Title), Ref: uri})
					}
				}
			}
		}
		for i := 0; i < origLen; i++ {
			if !walk(&n.Children[i], top) {
				return false
			}
		}
		return true
	}
	for i := range doc.Blocks {
		if !walk(&doc.Blocks[i], i) {
			return rwPick[error](resErr != nil, resErr, composedBudget())
		}
	}
	return nil
}
func resolveReaderAssetRefs(root string, note domain.Note, doc *render.ReaderDocument) error {
	manifest, err := pinaxassets.Load(root)
	if err != nil {
		return nil
	}
	byPath, cache, overBudget := make(map[string]pinaxassets.Asset, len(manifest.Assets)), map[string]string{}, false
	for _, a := range manifest.Assets {
		byPath[strings.ToLower(strings.TrimSpace(strings.ReplaceAll(a.Path, "\\", "/")))] = a
	}
	assetRef := func(target string) string {
		if ref, ok := cache[target]; ok {
			return ref
		}
		ref := ""
		if resolved, ok := resolveAssetDestination(note, target); ok {
			if a, found := byPath[strings.ToLower(resolved)]; found {
				ref = "pinax-asset://" + a.ID
			}
		}
		cache[target] = ref
		return ref
	}
	var process func(n *render.ReaderDocumentNode, top int)
	process = func(n *render.ReaderDocumentNode, top int) {
		if overBudget {
			return
		}
		if (n.Type == "image" || n.Type == "link") && n.Ref != "" && !strings.HasPrefix(n.Ref, "pinax-asset://") && !strings.HasPrefix(n.Ref, "pinax://note/") {
			if ref := assetRef(n.Ref); ref != "" {
				n.Ref = ref
			}
		}
		if isReaderTextContext(n) && n.Text != "" {
			for _, m := range readerWikiAssetPattern.FindAllStringSubmatchIndex(n.Text, -1) {
				target := strings.TrimSpace(strings.SplitN(n.Text[m[2]:m[3]], "#", 2)[0])
				if slices.ContainsFunc(n.Tokens, func(t [2]int) bool { return t[0] <= m[2] && m[2] < t[1] }) || target == "" || strings.HasSuffix(strings.ToLower(target), ".md") {
					continue
				}
				if ref := assetRef(target); ref != "" {
					if doc.NodeCount++; doc.NodeCount >= render.ReaderTotalMaxNodes {
						overBudget = true
						return
					}
					n.Children = append(n.Children, render.ReaderDocumentNode{Type: "image", Anchor: claimReaderAnchor(doc, fmt.Sprintf("%s-asset-%d", n.Anchor, len(n.Children)+1), top), Ref: ref})
				}
			}
		}
		for i := range n.Children {
			process(&n.Children[i], top)
		}
	}
	for i := range doc.Blocks {
		if process(&doc.Blocks[i], i); overBudget {
			break
		}
	}
	return errIf(overBudget || doc.NodeCount >= render.ReaderTotalMaxNodes, composedBudget())
}
func resolveAssetDestination(note domain.Note, target string) (string, bool) {
	if links := pinaxassets.ExtractLinks(pinaxassets.LinkExtractionRequest{SourceNoteID: note.ID, SourcePath: note.Path, Body: "![](<" + target + ">)"}); len(links) > 0 && links[0].AssetPath != "" {
		return links[0].AssetPath, true
	}
	return "", false
}
func validateJSONSchema(schemaID string, v any) error {
	raw, err := json.Marshal(v)
	var decoded any
	if err != nil || func() error { err = json.Unmarshal(raw, &decoded); return err }() != nil {
		return err
	}
	return catalogschema.ValidatePayload(catalogschema.Default(), schemaID, decoded)
}
func walkReaderNodes(ns []render.ReaderDocumentNode, fn func(*render.ReaderDocumentNode) error) error {
	for i := range ns {
		if err := rwFirstErr(fn(&ns[i]), walkReaderNodes(ns[i].Children, fn)); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) ReaderRichDocument(ctx context.Context, req ReaderDocumentRequest) (domain.Projection, error) {
	return s.readerRichDocument(ctx, req, false)
}
func (s *Service) ReaderComposedDocument(ctx context.Context, req ReaderDocumentRequest) (domain.Projection, error) {
	return s.readerRichDocument(ctx, req, true)
}
func (s *Service) readerRichDocument(ctx context.Context, req ReaderDocumentRequest, composed bool) (domain.Projection, error) {
	command := rwPick(composed, "reader.composed_document", "reader.rich_document")
	return rwVault(command, req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwOK(ctx.Err())
		rwGuard(req.Session.HasScope(ReaderScopeBody), "insufficient_scope", "Rich documents require reader.body", "")
		rwGuard(req.Session.SessionID != "" && req.Session.BindingID != "" && len(req.CursorSecret) >= 16, "reader_unavailable", "Rich documents require a supervised session and cursor key", "")
		rwGuard(req.ObjectID != "" && len(req.ObjectID) <= 256 && strings.TrimSpace(req.ObjectID) == req.ObjectID && validRenderRevision(req.Revision) && strings.ToLower(req.Revision) == req.Revision && len(req.Cursor) <= 2048 && len(req.OutlineCursor) <= 2048 && len(req.Anchor) <= 512 && (req.Cursor == "" || req.Anchor == ""), "reader_request_invalid", "Rich documents require a fixed object, revision and valid position", "")
		notes, wm, _, err := navigationSnapshot(ctx, root, false, false)
		rwOK(err)
		live, found := findNoteByObjectID(notes, req.ObjectID)
		rwGuard(found, "reader_object_not_found", "The requested note is not visible", "")
		rwGuard(!(live.OversizedSource && readerNoteRevision(live) == req.Revision), "document_too_large", "Source exceeds the interactive document budget", "")
		note, readable := s.readerNoteAtRevision(ctx, root, live, req.Revision)
		rwGuard(readable, "revision_unavailable", "The requested revision is not available", "")
		var rich render.ReaderRichDocument
		var comp *readerComposition
		if composed {
			comp = &readerComposition{ctx: ctx, root: root, notes: notes, snapshot: notelinks.BuildResolverSnapshot(notes), origins: map[string]ReaderNodeOrigin{}, placeholders: map[string]string{}}
			rich, _, err = comp.build(note, "", map[string]domain.Note{note.ID: note}, "")
		} else if rich, err = render.BuildReaderRichDocument(note.Body); err == nil {
			err = rwFirstErr(resolveReaderAssetRefs(root, note, &rich.Document), resolveReaderNoteRefs(note, notes, &rich.Document))
		}
		if err != nil {
			return readerDocumentBudgetProjection(command, err, req.ObjectID, req.Revision, len(note.Body))
		}
		payloadBytes := 0
		for _, a := range rich.Annotations {
			payloadBytes += len(a.Source) + len(a.Title)
		}
		rwGuard(len(rich.Annotations) <= catalogschema.ReaderRichMaxAnnotations && payloadBytes <= catalogschema.ReaderRichTotalPayloadBytes, "document_budget_exceeded", "Composed annotations exceed the document budget", "")
		keySeed := []byte(readerNavigationDigest([]any{req.CursorSecret, wm}))
		if composed {
			keySeed = []byte(readerNavigationDigest([]any{"composed-document.v1", keySeed}))
		}
		mac := hmac.New(sha256.New, keySeed)
		_, _ = mac.Write([]byte("pinax.rich-document.v1\x00" + req.Session.BindingID + "\x00" + req.ObjectID))
		secret := mac.Sum(nil)
		var pos render.ReaderPagePosition
		if req.Cursor != "" {
			cursor := rwVal(decodeReaderDocumentCursor(req.Cursor, secret, req.Session, req.Revision))
			pos = render.ReaderPagePosition{BlockIndex: cursor.BlockIndex, Path: cursor.Path, DroppedBlocks: cursor.DroppedBlocks}
		} else if req.Anchor != "" {
			idx := render.LocateReaderAnchor(rich.Document, req.Anchor)
			rwGuard(idx >= 0, "reader_request_invalid", "Unknown anchor for the fixed revision", "")
			pos.BlockIndex = idx
		}
		page := rwVal(s.paginateReaderPage(rich.Document, req.ObjectID, req.Revision, readerNoteRevision(live), req, secret, pos))
		result := ReaderRichDocumentPage{catalogschema.ReaderRichDocumentV1Alpha1, page, []ReaderRichAnnotation{}}
		for _, a := range rich.Annotations {
			owned, pageAnchors := map[string]bool{}, []string{}
			var desc func([]render.ReaderDocumentNode, bool)
			desc = func(ns []render.ReaderDocumentNode, in bool) {
				for _, n := range ns {
					act := in || n.Anchor == a.Anchor
					if act {
						owned[n.Anchor] = true
					}
					desc(n.Children, act)
				}
			}
			desc(rich.Document.Blocks, false)
			_ = walkReaderNodes(page.Nodes, func(n *render.ReaderDocumentNode) error {
				if owned[n.Anchor] || (n.BlockAnchor != "" && owned[n.BlockAnchor]) {
					pageAnchors = append(pageAnchors, n.Anchor)
				}
				return nil
			})
			sort.Strings(pageAnchors)
			if len(pageAnchors) > 0 {
				result.Annotations = append(result.Annotations, ReaderRichAnnotation{a.Anchor, pageAnchors, a.Kind, a.Source, a.CalloutKind, a.Title, a.Fold})
			}
		}
		rwGuard(validateJSONSchema(catalogschema.ReaderRichDocumentV1Alpha1, result) == nil, "reader_unavailable", "Rich document projection violated its contract", "")
		pageNodes, pageCount := map[string]bool{}, 0
		rwGuard(walkReaderNodes(result.Document.Nodes, func(n *render.ReaderDocumentNode) error {
			pageCount++
			if pageCount > catalogschema.ReaderDocumentPageMaxNodes || pageNodes[n.Anchor] {
				return fmt.Errorf("invalid")
			}
			pageNodes[n.Anchor] = true
			return nil
		}) == nil, "reader_unavailable", "Rich document projection violated its contract", "")
		seenAnn, annTotal := map[string]bool{}, 0
		for _, a := range result.Annotations {
			sz := len(a.Source) + len(a.Title)
			rwGuard(!seenAnn[a.Anchor] && utf8.ValidString(a.Source) && utf8.ValidString(a.Title) && sz <= catalogschema.ReaderRichMaxPayloadBytes && sz <= catalogschema.ReaderRichTotalPayloadBytes-annTotal && len(a.Title) <= 512 && !slices.ContainsFunc(a.PageAnchors, func(anchor string) bool { return !pageNodes[anchor] }), "reader_unavailable", "Rich document projection violated its contract", "")
			seenAnn[a.Anchor], annTotal = true, annTotal+sz
		}
		p := domain.NewProjection(command, "Fixed rich document page composed without executing fences.")
		p.Data = result
		if comp != nil {
			cp, cErr := comp.page(result)
			rwGuard(cErr == nil, "reader_unavailable", "Composed projection violated its contract", "")
			p.Data = cp
		}
		encoded, mErr := json.Marshal(p)
		rwGuard(mErr == nil && len(encoded) <= 1024*1024, "document_budget_exceeded", "Rich document response exceeds the wire budget", "")
		_, curWM, _, nErr := navigationSnapshot(ctx, root, false, false)
		rwOK(nErr)
		rwGuard(curWM == wm, "source_changed", "Visible source changed while composing the rich page", "")
		rwOK(ctx.Err())
		return p, nil
	})
}
func (r *readerHeadingRefs) uri(note domain.Note, heading string) (string, bool, error) {
	base := "pinax://note/" + note.ID + "?v=" + readerNoteRevision(note)
	if heading == "" {
		return base, true, nil
	}
	decoded, err := url.PathUnescape(heading)
	if len(heading) > 512 || err != nil {
		return "", false, nil
	}
	if r.outlines == nil {
		r.outlines, r.blocks = map[string][]render.ReaderOutlineEntry{}, map[string]map[string]string{}
	}
	key := note.ID + "\x00" + readerNoteRevision(note)
	outline, exists := r.outlines[key]
	if !exists {
		if note.OversizedSource || len(r.outlines) >= 32 || len(note.Body) > render.ReaderSourceMaxBytes-r.sourceBytes {
			return "", false, composedBudget()
		}
		doc, dErr := render.BuildReaderDocument(note.Body)
		if dErr != nil {
			return "", false, dErr
		}
		r.sourceBytes, r.nodes = r.sourceBytes+len(note.Body), r.nodes+doc.NodeCount
		if r.nodes >= render.ReaderTotalMaxNodes {
			return "", false, composedBudget()
		}
		outline, r.outlines[key], r.blocks[key] = doc.Outline, doc.Outline, doc.BlockRefs
	}
	if anchor, _ := resolveFragmentAnchor(outline, r.blocks[key], decoded); anchor != "" {
		return base + "&anchor=" + url.QueryEscape(anchor), true, nil
	}
	return "", false, nil
}
func resolveFragmentAnchor(outline []render.ReaderOutlineEntry, blockRefs map[string]string, decoded string) (string, int) {
	if blockID, ok := strings.CutPrefix(decoded, "^"); ok {
		return blockRefs[blockID], 0
	}
	anchor, level, count := "", 0, 0
	for _, e := range outline {
		if e.Title == decoded {
			count, anchor, level = count+1, e.Anchor, e.Level
		}
	}
	if count > 1 {
		return "", 0
	} else if count == 0 {
		for _, e := range outline {
			if e.Anchor == decoded {
				return e.Anchor, e.Level
			}
		}
	}
	return anchor, level
}
func composedBudget() error { return &render.ReaderBudgetError{Code: "document_budget_exceeded"} }
func (c *readerComposition) build(note domain.Note, occurrence string, ancestors map[string]domain.Note, fragment string) (rich render.ReaderRichDocument, sel string, err error) {
	defer rwCatch(&err)
	rwOK(c.ctx.Err())
	rwOK(errIf(note.OversizedSource || len(note.Body) > render.ReaderSourceMaxBytes-c.sourceBytes-c.headingRefs.sourceBytes, composedBudget()))
	c.sourceBytes += len(note.Body)
	rich = rwVal(render.BuildReaderRichDocument(note.Body))
	rwOK(rwFirstErr(resolveReaderAssetRefs(c.root, note, &rich.Document), resolveReaderNoteRefsWithBudget(note, c.notes, &rich.Document, &c.headingRefs)))
	c.nodes += rich.Document.NodeCount
	rwOK(errIf(c.nodes+c.headingRefs.nodes >= render.ReaderTotalMaxNodes || c.sourceBytes+c.headingRefs.sourceBytes > render.ReaderSourceMaxBytes, composedBudget()))
	selected, selection := rich.Document.Blocks, ""
	if fragment != "" {
		decoded, dErr := url.PathUnescape(fragment)
		if dErr != nil || len(decoded) > 512 {
			return render.ReaderRichDocument{}, "", nil
		}
		anchor, level := resolveFragmentAnchor(rich.Document.Outline, rich.Document.BlockRefs, decoded)
		start, ok := rich.Document.AnchorIndex[anchor]
		if anchor == "" || !ok {
			return render.ReaderRichDocument{}, "", nil
		}
		end := rwPick(level > 0, len(rich.Document.Blocks), start+1)
		if level > 0 {
			for _, e := range rich.Document.Outline {
				if idx := rich.Document.AnchorIndex[e.Anchor]; idx > start && e.Level <= level && idx < end {
					end = idx
				}
			}
		}
		selected, selection = rich.Document.Blocks[start:end], anchor
	}
	allowed, embeds := map[string]bool{}, map[string]render.ReaderEmbedCandidate{}
	_ = walkReaderNodes(selected, func(n *render.ReaderDocumentNode) error { allowed[n.Anchor] = true; return nil })
	for _, e := range rich.Embeds {
		if allowed[e.Anchor] {
			embeds[e.Anchor] = e
		}
	}
	prefix := trimmedOr(occurrence, "root") + "-"
	remap := func(a string) string { return prefix + a }
	annotations, outline, blocks := []render.ReaderRichAnnotation{}, []render.ReaderOutlineEntry{}, []render.ReaderDocumentNode{}
	for _, a := range rich.Annotations {
		if allowed[a.Anchor] {
			a.Anchor = remap(a.Anchor)
			annotations = append(annotations, a)
		}
	}
	for _, e := range rich.Document.Outline {
		if allowed[e.Anchor] {
			e.Anchor = remap(e.Anchor)
			outline = append(outline, e)
		}
	}
	for _, node := range selected {
		orig := node.Anchor
		blocks = append(blocks, node)
		top := &blocks[len(blocks)-1]
		_ = walkReaderNodes(blocks[len(blocks)-1:], func(n *render.ReaderDocumentNode) error {
			o := n.Anchor
			n.Anchor, n.BlockAnchor = remap(o), rwPick(n.BlockAnchor != "", remap(n.BlockAnchor), "")
			c.origins[n.Anchor] = ReaderNodeOrigin{n.Anchor, occurrence, o}
			return nil
		})
		node = *top
		cand, ok := embeds[orig]
		if !ok || slices.ContainsFunc(node.Children, func(ch render.ReaderDocumentNode) bool { return strings.HasPrefix(ch.Ref, "pinax-asset://") }) {
			continue
		}
		rwOK(errIf(len(c.embeds) >= catalogschema.ReaderComposedMaxEmbeds, composedBudget()))
		rawTarget, alias, heading := notelinks.SplitWikiLinkParts(cand.Raw[3 : len(cand.Raw)-2])
		depth, id, idx := len(ancestors), fmt.Sprintf("embed-%d", len(c.embeds)+1), len(c.embeds)
		c.embeds, c.placeholders[node.Anchor] = append(c.embeds, ReaderEmbed{EmbedID: id, ParentEmbedID: occurrence, SourceAnchor: orig, Depth: depth, Status: "unavailable", PageAnchors: []string{}}), id
		if depth > 2 {
			c.embeds[idx].Status = "depth_limit"
			continue
		}
		target, ok := domain.Note{}, false
		if rawTarget == "" && heading != "" {
			target, ok = note, true
		} else if res := notelinks.ResolveLinkTarget(note, notelinks.RawLink{Kind: "wiki", Raw: cand.Raw, Target: rawTarget, Alias: alias, Heading: heading}, c.snapshot); res.Link.Status == string(domain.LinkStatusResolved) {
			target, ok = findNoteByObjectID(c.notes, res.Link.TargetObjectID)
			target = rwPick(target.ID == note.ID, note, target)
		}
		if !ok {
			continue
		}
		if anc, cyclic := ancestors[target.ID]; cyclic {
			target, anchor := anc, ""
			if heading != "" {
				uri, found, e := c.headingRefs.uri(target, heading)
				rwOK(e)
				if !found {
					continue
				}
				rwOK(errIf(c.nodes+c.headingRefs.nodes >= render.ReaderTotalMaxNodes || c.sourceBytes+c.headingRefs.sourceBytes > render.ReaderSourceMaxBytes, composedBudget()))
				parsed, _ := url.Parse(uri)
				anchor = parsed.Query().Get("anchor")
			}
			c.embeds[idx].Status, c.embeds[idx].Target = "cycle", &ReaderEmbedTarget{target.ID, readerNoteRevision(target), anchor}
			continue
		}
		chain := maps.Clone(ancestors)
		chain[target.ID] = target
		child, anchor, e := c.build(target, id, chain, heading)
		rwOK(e)
		if heading == "" || anchor != "" {
			c.embeds[idx].Status, c.embeds[idx].Target = "expanded", &ReaderEmbedTarget{target.ID, readerNoteRevision(target), anchor}
			blocks, outline, annotations = append(blocks, child.Document.Blocks...), append(outline, child.Document.Outline...), append(annotations, child.Annotations...)
		}
	}
	rich.Document.Blocks, rich.Document.Outline, rich.Annotations, rich.Document.AnchorIndex = blocks, outline, annotations, map[string]int{}
	for i := range blocks {
		_ = walkReaderNodes(blocks[i:i+1], func(n *render.ReaderDocumentNode) error { rich.Document.AnchorIndex[n.Anchor] = i; return nil })
	}
	sort.SliceStable(rich.Document.Outline, func(i, j int) bool {
		return rich.Document.AnchorIndex[rich.Document.Outline[i].Anchor] < rich.Document.AnchorIndex[rich.Document.Outline[j].Anchor]
	})
	return rich, selection, nil
}
func (c *readerComposition) page(rich ReaderRichDocumentPage) (res ReaderComposedDocumentPage, err error) {
	defer rwCatch(&err)
	res = ReaderComposedDocumentPage{catalogschema.ReaderComposedDocumentV1Alpha1, rich, []ReaderEmbed{}, []ReaderNodeOrigin{}}
	byID, anchors := make(map[string]ReaderEmbed, len(c.embeds)), map[string]map[string]bool{}
	for _, e := range c.embeds {
		byID[e.EmbedID] = e
	}
	add := func(id, anchor string) {
		for e, ok := byID[id]; id != "" && ok; id, e, ok = e.ParentEmbedID, byID[e.ParentEmbedID], byID[e.ParentEmbedID].EmbedID != "" {
			if anchors[id] == nil {
				anchors[id] = map[string]bool{}
			}
			anchors[id][anchor] = true
		}
	}
	rwOK(walkReaderNodes(rich.Document.Nodes, func(n *render.ReaderDocumentNode) error {
		orig := trimmedOr(n.BlockAnchor, n.Anchor)
		origin, ok := c.origins[orig]
		if !ok {
			return fmt.Errorf("missing node origin")
		}
		origin.PageAnchor = n.Anchor
		res.Origins = append(res.Origins, origin)
		add(origin.EmbedID, n.Anchor)
		if id := c.placeholders[orig]; id != "" {
			add(id, n.Anchor)
		}
		return nil
	}))
	for _, e := range c.embeds {
		if len(anchors[e.EmbedID]) > 0 {
			e.PageAnchors = slices.Sorted(maps.Keys(anchors[e.EmbedID]))
			res.Embeds = append(res.Embeds, e)
		}
	}
	rwOK(validateJSONSchema(catalogschema.ReaderComposedDocumentV1Alpha1, res))
	nodes, edges, seen := map[string]bool{}, map[string]ReaderEmbed{}, map[string]bool{}
	_ = walkReaderNodes(res.RichDocument.Document.Nodes, func(n *render.ReaderDocumentNode) error { nodes[n.Anchor] = true; return nil })
	for _, e := range res.Embeds {
		rwOK(errIf(edges[e.EmbedID].EmbedID != "", fmt.Errorf("duplicate embed")))
		edges[e.EmbedID] = e
	}
	for _, e := range res.Embeds {
		p, ok := edges[e.ParentEmbedID]
		rwOK(errIf((e.ParentEmbedID == "" && e.Depth != 1) || (e.ParentEmbedID != "" && (!ok || p.Status != "expanded" || e.Depth != p.Depth+1)) || slices.ContainsFunc(e.PageAnchors, func(a string) bool { return !nodes[a] }), fmt.Errorf("invalid embed")))
	}
	for _, o := range res.Origins {
		edge, ok := edges[o.EmbedID]
		rwOK(errIf(!nodes[o.PageAnchor] || seen[o.PageAnchor] || (o.EmbedID != "" && (!ok || edge.Status != "expanded")), fmt.Errorf("invalid origin")))
		seen[o.PageAnchor] = true
	}
	return res, errIf(len(seen) != len(nodes), fmt.Errorf("missing origin"))
}
func probeReaderNoteForExport(p, rel, objectID string) (readerExportTarget, bool) {
	file, err := os.Open(p)
	if err != nil {
		return readerExportTarget{}, false
	}
	defer func() { _ = file.Close() }()
	head, meta, body, ok := probeFrontmatterHead(file, true)
	note := parseNote(rel, string(head))
	if !ok || !isPinaxNoteFrontmatter(meta) || isSystemIndexNote(note) || isSystemJournalNote(note) || note.ID != objectID {
		return readerExportTarget{}, false
	} else if _, tErr := domain.ParseTrustSignals(head); tErr != nil {
		return readerExportTarget{}, false
	}
	info, err := file.Stat()
	if err != nil {
		return readerExportTarget{}, false
	}
	frontLen := int64(len(head) - len(body))
	rr, off, start, lastEnd, started := bufio.NewReader(io.NewSectionReader(file, frontLen, max(info.Size()-frontLen, 0))), frontLen, info.Size(), frontLen, false
	for r, n, rErr := rr.ReadRune(); rErr == nil; r, n, rErr = rr.ReadRune() {
		if !unicode.IsSpace(r) {
			if !started {
				start, started = off, true
			}
			lastEnd = off + int64(n)
		}
		off += int64(n)
	}
	if !started {
		start, lastEnd = info.Size(), info.Size()
	}
	h := sha256.New()
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return readerExportTarget{}, false
	} else if _, err = io.Copy(h, file); err != nil {
		return readerExportTarget{}, false
	}
	return readerExportTarget{note, p, "sha256:" + hex.EncodeToString(h.Sum(nil)), start, lastEnd}, true
}
func (s *Service) ReaderLinks(_ context.Context, req ReaderLinksRequest) (domain.Projection, error) {
	return rwVault("reader.links", req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(req.Session.HasScope(ReaderScopeRelations), "insufficient_scope", "reader.links requires the "+ReaderScopeRelations+" scope", "")
		objectID, revision, direction := strings.TrimSpace(req.ObjectID), strings.TrimSpace(req.Revision), trimmedOr(req.Direction, "outgoing")
		rwGuard(objectID != "" && revision != "", "reader_request_invalid", "object_id and revision are required", "")
		rwGuard(direction == "outgoing" || direction == "backlinks", "reader_request_invalid", "direction must be outgoing or backlinks", "")
		norm, qErr := NormalizeReaderPageQuery(ReaderPageQuery{Limit: req.Limit, Cursor: req.Cursor, Sort: "relations"}, []string{"relations"}, "relations")
		if qErr != nil {
			return readerErr("reader.links", qErr)
		}
		notes := ordinaryNotes(rwVal(readerScanNotes(root)))
		note, found := findNoteByObjectID(notes, objectID)
		rwGuard(found, "reader_object_not_found", "The requested note is not visible", "")
		rwGuard(revision == readerNoteRevision(note), "revision_unavailable", "The requested revision is no longer available", "Re-open the note at its current revision")
		items, wm := readerRelationEdges(notes, note, direction)
		qDig, start := readerQueryDigest(ReaderPageQuery{Sort: "relations"}, "links:"+direction+":"+objectID, ""), 0
		if norm.Cursor != "" {
			cursor := rwVal(decodeReaderCursor(norm.Cursor, req.CursorSecret, req.Session, qDig, wm))
			start = len(items)
			for i, item := range items {
				if item.ObjectID+"\x00"+item.Anchor > cursor.LastSortValue {
					start = i
					break
				}
			}
		}
		start, end := min(start, len(items)), min(min(start, len(items))+norm.Limit, len(items))
		page := ReaderLinkPage{objectID, revision, direction, items[start:end], "", wm, readerObservedAt(s.currentTimeUTC())}
		if len(page.Items) == norm.Limit && end < len(items) && len(page.Items) > 0 {
			last := page.Items[len(page.Items)-1]
			page.NextCursor = rwVal(encodeReaderCursor(readerCursor{1, req.Session.scopeDigest(), qDig, wm, last.ObjectID + "\x00" + last.Anchor, last.ObjectID}, req.CursorSecret, req.Session))
		}
		return okProj("reader.links", "Reader link page composed.", map[string]any{"links": page}, "items", intFact(len(page.Items)), "direction", direction, "relations_watermark", wm)
	})
}
func readerRelationEdges(notes []domain.Note, source domain.Note, direction string) ([]ReaderLinkItem, string) {
	outgoing, incoming := BuildEnhancedLinkGraph(notes)
	edges, byID := rwPick(direction == "backlinks", incoming[source.Path], outgoing[source.Path]), make(map[string]domain.Note, len(notes))
	for _, n := range notes {
		byID[n.ID] = n
	}
	items, wm, seen := make([]ReaderLinkItem, 0, len(edges)), make([]string, 0, len(edges)), make(map[string]bool, len(edges))
	for _, e := range edges {
		cpPath, cpID := rwPick(direction == "backlinks", e.SourcePath, e.TargetPath), rwPick(direction == "backlinks", e.SourceObjectID, e.TargetObjectID)
		cpID = rwPick(cpID != "", cpID, byID[cpPath].ID)
		idKey := cpID + "\x00" + e.TargetHeading
		if _, vis := byID[cpID]; cpID != "" && vis && !seen[idKey] {
			seen[idKey] = true
			items = append(items, ReaderLinkItem{cpID, readerNoteRevision(byID[cpID]), e.TargetHeading})
			wm = append(wm, strings.Join([]string{e.SourcePath, e.TargetPath, cpID, e.TargetHeading, e.Kind, e.Status}, "\x1f"))
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return rwPick(items[i].ObjectID != items[j].ObjectID, items[i].ObjectID < items[j].ObjectID, items[i].Anchor < items[j].Anchor)
	})
	sort.Strings(wm)
	sum := sha256.Sum256([]byte(strings.Join(wm, "\n")))
	return items, "sha256:" + hex.EncodeToString(sum[:12])
}
func (s *Service) ReaderAsset(ctx context.Context, req ReaderAssetRequest) (p domain.Projection, content ReaderAssetContent, err error) {
	p, err = rwVault("reader.asset", req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(req.Session.HasScope(ReaderScopeAssets), "insufficient_scope", "reader.asset requires the "+ReaderScopeAssets+" scope", "")
		assetRef, noteID, noteRev := strings.TrimSpace(req.AssetRef), strings.TrimSpace(req.NoteID), strings.TrimSpace(req.NoteRevision)
		rwGuard(assetRef != "" && noteID != "" && noteRev != "", "reader_request_invalid", "asset_ref, note_id and note_revision are required", "")
		manifest, mErr := pinaxassets.Load(root)
		rwGuard(mErr == nil, "reader_unavailable", "The asset manifest is not readable", "")
		idx := slices.IndexFunc(manifest.Assets, func(c domain.Asset) bool { return c.ID == assetRef })
		rwGuard(idx >= 0, "reader_object_not_found", "The requested asset is not visible", "")
		asset := manifest.Assets[idx]
		note, ok := findNoteByObjectID(ordinaryNotes(rwVal(readerScanNotes(root))), noteID)
		rwGuard(ok, "reader_object_not_found", "The requested note is not visible", "")
		if noteRev != readerNoteRevision(note) {
			pinned, readable := s.readerNoteAtRevision(ctx, root, note, noteRev)
			rwGuard(readable, "revision_unavailable", "The note revision does not match its current content", "")
			note = pinned
		}
		want := strings.TrimSpace(asset.Path)
		referenced := slices.ContainsFunc(pinaxassets.ExtractLinks(pinaxassets.LinkExtractionRequest{SourceNoteID: note.ID, SourcePath: note.Path, Body: note.Body}), func(l pinaxassets.AssetLink) bool {
			return l.LinkStyle == "wiki" && strings.EqualFold(strings.TrimSpace(l.AssetPath), want)
		})
		if !referenced {
			src := []byte(note.Body)
			_ = ast.Walk(goldmark.New(goldmark.WithExtensions(extension.Table, extension.TaskList)).Parser().Parse(text.NewReader(src)), func(node ast.Node, entering bool) (ast.WalkStatus, error) {
				if !entering || referenced {
					return ast.WalkContinue, nil
				}
				var dest string
				switch t := node.(type) {
				case *ast.Link:
					dest = string(t.Destination)
				case *ast.Image:
					dest = string(t.Destination)
				case *ast.AutoLink:
					dest = string(t.URL(src))
				}
				if resolved, ok := resolveAssetDestination(note, dest); dest != "" && ok && strings.EqualFold(strings.TrimSpace(resolved), want) {
					referenced = true
					return ast.WalkStop, nil
				}
				return ast.WalkContinue, nil
			})
		}
		rwGuard(referenced, "reader_object_not_found", "The asset does not belong to this note at this revision", "")
		clean := filepath.ToSlash(filepath.Clean(want))
		rwGuard(clean != "" && !strings.HasPrefix(clean, "../") && !strings.HasPrefix(clean, "/") && !strings.HasPrefix(clean, ".pinax/") && !slices.ContainsFunc(strings.Split(clean, "/"), func(seg string) bool { return strings.HasPrefix(seg, ".") || seg == "" }), "reader_object_not_found", "The asset content is unavailable", "")
		abs := filepath.Join(root, filepath.FromSlash(clean))
		resolvedRoot, rErr := filepath.EvalSymlinks(root)
		resolvedRoot = rwPick(rErr == nil, resolvedRoot, root)
		info, lErr := os.Lstat(abs)
		resolved, eErr := filepath.EvalSymlinks(filepath.Dir(abs))
		rwGuard(lErr == nil && info.Mode()&os.ModeSymlink == 0 && eErr == nil && (resolved == resolvedRoot || strings.HasPrefix(resolved+string(filepath.Separator), resolvedRoot+string(filepath.Separator))), "reader_object_not_found", "The asset content is unavailable", "")
		file, oErr := os.Open(abs)
		rwGuard(oErr == nil, "reader_object_not_found", "The asset content is unavailable", "")
		stat, sErr := file.Stat()
		if sErr != nil || stat.IsDir() || !stat.Mode().IsRegular() {
			_ = file.Close()
			rwGuard(false, "reader_object_not_found", "The asset content is unavailable", "")
		}
		size, hasher := stat.Size(), sha256.New()
		if readSize, hErr := io.Copy(hasher, file); hErr != nil || readSize != size || !strings.EqualFold(hex.EncodeToString(hasher.Sum(nil)), strings.TrimPrefix(strings.TrimSpace(asset.SHA256), "sha256:")) {
			_ = file.Close()
			rwGuard(false, "reader_object_not_found", "The asset content identity no longer matches", "")
		} else if _, sErr := file.Seek(0, io.SeekStart); sErr != nil {
			_ = file.Close()
			rwGuard(false, "reader_object_not_found", "The asset content is unavailable", "")
		}
		content = ReaderAssetContent{asset.ID, trimmedOr(asset.MediaType, "application/octet-stream"), size, "sha256:" + asset.SHA256, asset.Path, file}
		return okProj("reader.asset", "Reader asset resolved.", map[string]any{"asset": map[string]any{"asset_ref": asset.ID, "mime": content.Mime, "size_bytes": size, "digest": content.Digest, "availability": "available"}}, "asset_ref", asset.ID, "size_bytes", fmt.Sprint(size))
	})
	return
}
func (s *Service) ReaderSourceExport(ctx context.Context, req ReaderSourceExportRequest) (p domain.Projection, content ReaderSourceExport, err error) {
	p, err = rwVault("reader.source_export", req.VaultPath, false, func(root string) (domain.Projection, error) {
		rwGuard(req.Session.HasScope(ReaderScopeBody), "insufficient_scope", "reader.source_export requires the "+ReaderScopeBody+" scope", "")
		objectID, revision := strings.TrimSpace(req.ObjectID), strings.TrimSpace(req.Revision)
		rwGuard(objectID != "" && revision != "" && !strings.ContainsAny(objectID+revision, "/") && !strings.Contains(objectID, "..") && !strings.Contains(revision, ".."), "reader_request_invalid", "object_id and revision are required and cannot be paths", "")
		var target readerExportTarget
		found := false
		_ = walkVisibleMarkdown(root, true, func(p, rel string, _ fs.DirEntry) error {
			if !found {
				if cand, ok := probeReaderNoteForExport(p, rel, objectID); ok {
					target, found = cand, true
				}
			}
			return rwPick[error](found, filepath.SkipAll, nil)
		})
		rwGuard(found, "reader_object_not_found", "The requested note is not visible", "")
		content = ReaderSourceExport{ObjectID: objectID, Revision: revision, MediaType: "text/markdown; charset=utf-8"}
		if revision != target.digest {
			live := target.note
			live.ContentDigest = target.digest
			pinned, readable := s.readerNoteAtRevision(ctx, root, live, revision)
			rwGuard(readable, "revision_unavailable", "The requested revision is no longer available", "Re-open the note at its current revision")
			content.SizeBytes, content.Digest, content.ReadSeeker = int64(len(pinned.Body)), hashString(pinned.Body), strings.NewReader(pinned.Body)
		} else {
			file, oErr := os.Open(target.path)
			rwGuard(oErr == nil, "reader_unavailable", "The requested note could not be read", "")
			fh, bh, bodyLen := sha256.New(), sha256.New(), max(target.bodyEnd-target.bodyStart, 0)
			if _, e1 := io.Copy(fh, file); e1 != nil || "sha256:"+hex.EncodeToString(fh.Sum(nil)) != target.digest {
				_ = file.Close()
				rwGuard(false, "reader_unavailable", "The requested note could not be read", "")
			} else if _, e2 := file.Seek(target.bodyStart, io.SeekStart); e2 != nil {
				_ = file.Close()
				rwGuard(false, "reader_unavailable", "The requested note could not be read", "")
			} else if _, e3 := io.CopyN(bh, file, bodyLen); e3 != nil && e3 != io.EOF {
				_ = file.Close()
				rwGuard(false, "reader_unavailable", "The requested note could not be read", "")
			}
			content.SizeBytes, content.Digest, content.ReadSeeker = bodyLen, "sha256:"+hex.EncodeToString(bh.Sum(nil)), &readerFileStream{io.NewSectionReader(file, target.bodyStart, bodyLen), file}
		}
		_ = catalogschema.ReaderSourceExportRangeMaxBytes
		return okProj("reader.source_export", "Reader source export resolved.", map[string]any{"export": map[string]any{"object_id": objectID, "revision": revision, "media_type": content.MediaType, "size_bytes": content.SizeBytes, "digest": content.Digest}}, "object_id", objectID, "revision", revision, "size_bytes", fmt.Sprint(content.SizeBytes))
	})
	return
}
func (err *WriterRevisionConflict) Unwrap() error { return err.CommandError }
func (*editorPublishRecovery) Error() string      { return "Editor replacement requires owner recovery" }
func rwOK(err error) {
	if hasErr(err) {
		panic(rwTryErr{err})
	}
}
func rwVal[T any](v T, err error) T { rwOK(err); return v }
func rwGuard(ok bool, code, msg, hint string) {
	if !ok {
		panic(rwTryErr{cmdErr(code, msg, hint)})
	}
}
func rwCatch(errp *error) {
	if r := recover(); r != nil {
		if te, ok := r.(rwTryErr); ok {
			*errp = te.err
			return
		}
		panic(r)
	}
}
func rwPick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func rwVault(cmd, vaultPath string, ensure bool, fn func(root string) (domain.Projection, error)) (domain.Projection, error) {
	return withVault(cmd, vaultPath, ensure, func(root string) (p domain.Projection, e error) {
		defer func() {
			if e != nil && p.Command == "" {
				p, e = errProj(cmd, e)
			}
		}()
		defer rwCatch(&e)
		return fn(root)
	})
}
func (s *Service) rwCollabRun(store *operation.Store, opID string, outcome *operation.Outcome, fn func() (operation.View, error)) (v operation.View, e error) {
	defer func() {
		if e != nil && v.OperationID == "" {
			v, e = s.collaborationFailed(store, opID, *outcome, e)
		}
	}()
	defer rwCatch(&e)
	return fn()
}
func IsWriterScope(scope string) bool {
	return scope == WriterScopeCapture || scope == WriterScopeEditor || scope == WriterScopeOrganizer
}
func writerPolicy() CollaborationPolicy {
	return CollaborationPolicy{AllowBody: true, AllowWrite: true}
}
func errIf(cond bool, err error) error { return rwPick[error](cond, err, nil) }
func rwFirstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
func hasAllScopes(s ReaderSessionInfo, scopes ...string) bool {
	return !slices.ContainsFunc(scopes, func(sc string) bool { return !s.HasScope(sc) })
}
func checkWriterAuth(auth, msg string) error {
	return errIf(auth != "reviewed_proposal" && auth != "explicit_instruction", collaborationError("authorization_required", msg))
}
func writerHMACDigest(tag, root string, session ReaderSessionInfo, secret []byte, payload any) string {
	encoded, _ := json.Marshal([]any{tag, root, session.SessionID, session.BindingID, session.scopeDigest(), payload})
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(encoded)
	return "sha256:" + hex.EncodeToString(mac.Sum(nil))
}
func openWriterOpStore(ctx context.Context, root, capID string, extraSafe ...string) (lock syncdaemon.Lock, store *operation.Store, err error) {
	defer rwCatch(&err)
	rwOK(dailyStorageSafe(ctx, root))
	for _, rel := range append([]string{".pinax/sync/operation.lock"}, extraSafe...) {
		rwOK(collaborationSafePath(root, rel))
	}
	lock = rwVal(syncdaemon.AcquireOperationLock(root, capID))
	if store, err = operation.Open(root); err != nil {
		lock.Release()
		return syncdaemon.Lock{}, nil, err
	}
	return lock, store, nil
}
func reconcileNoteRecord(ctx context.Context, root, relPath, noteID, expectedDigest string, maxBytes int, wantKind, idemKey string, wantEventKind domain.RecordEventKind, wantRecordHash string) (domain.RecordEvent, bool, error) {
	opened, err := os.OpenRoot(root)
	if err != nil {
		return domain.RecordEvent{}, false, err
	}
	defer func() { _ = opened.Close() }()
	raw, err := readWriterEditorCandidate(opened, relPath)
	if err != nil || len(raw) > maxBytes || collaborationRevision(string(raw)) != expectedDigest {
		return domain.RecordEvent{}, false, nil
	}
	note := parseNote(relPath, string(raw))
	if note.ID != noteID || (wantKind != "" && note.Kind != wantKind) {
		return domain.RecordEvent{}, false, nil
	}
	wantRecordHash = rwPick(wantRecordHash != "", wantRecordHash, hashString(note.Title+"\x00"+note.Body))
	event, found, err := records.NewService(root).FindEventByIdempotency(ctx, idemKey)
	if err != nil || !found || event.Kind != wantEventKind || event.NoteID != noteID || filepath.ToSlash(event.Path) != relPath || event.ContentRevision.Hash != wantRecordHash {
		return domain.RecordEvent{}, false, err
	}
	return event, true, nil
}
func (s *Service) WriterCapture(ctx context.Context, req WriterCaptureRequest, identity RemoteOperationIdentity) (domain.Projection, error) {
	const command = "writer.capture"
	title, opID, idemKey := strings.TrimSpace(req.Title), strings.TrimSpace(identity.OperationID), strings.TrimSpace(identity.IdempotencyKey)
	switch {
	case len(title) > catalogschema.WriterTitleMaxBytes || strings.ContainsAny(title, "\r\n\x00"):
		return cmdErrProj(command, "title_invalid", "Writer capture title must be a single line of at most 512 bytes", "")
	case len(req.Body) > catalogschema.WriterMaxBodyBytes || !utf8.ValidString(req.Body) || strings.ContainsRune(req.Body, 0):
		return cmdErrProj(command, "body_invalid", "Writer capture body must be valid UTF-8 text of at most 64 KiB", "")
	case opID == "" || idemKey == "":
		return cmdErrProj(command, "operation_identity_required", "Writer capture requires X-Pinax-Operation-ID and Idempotency-Key", "Reuse the same identity to recover the receipt after a timeout; never retry with a fresh identity")
	}
	identity.OperationID, identity.IdempotencyKey, identity.BindingID = opID, idemKey, trimmedOr(identity.BindingID, writerCaptureBindingID)
	p, err := s.InboxCaptureRemote(ctx, CreateNoteRequest{VaultPath: req.VaultPath, Title: title, Body: req.Body, Tags: req.Tags, Slug: req.Slug, Dir: req.Dir}, identity)
	p.Command = rwPick(p.Command == "inbox.capture", command, p.Command)
	return p, err
}
func WriterOperationAccess(sessionID, bindingID string, scopes []string) RemoteOperationIdentity {
	granted := slices.DeleteFunc(slices.Clone(scopes), func(sc string) bool { return !IsWriterScope(sc) })
	return RemoteOperationIdentity{BindingID: writerCaptureBindingID, Access: OperationAccess{PrincipalDigest: operation.IdentityDigest("pinax-writer-session", sessionID, bindingID), ScopeDigest: operation.IdentityDigest(append([]string{"pinax-writer-scopes"}, granted...)...)}}
}
func (s *Service) WriterPropose(ctx context.Context, root string, change CollaborationChange) (WriterProposal, error) {
	return s.CollaborationPreview(ctx, root, change, writerPolicy())
}
func (s *Service) WriterApply(ctx context.Context, root string, change CollaborationChange, digest, authorization string, identity RemoteOperationIdentity) (operation.View, error) {
	opID, pDig, sDig := strings.TrimSpace(change.OperationID), strings.TrimSpace(identity.Access.PrincipalDigest), strings.TrimSpace(identity.Access.ScopeDigest)
	if opID == "" || pDig == "" || sDig == "" {
		return operation.View{}, collaborationError("operation_identity_required", "Writer apply requires change.operation_id and supervised session identity")
	}
	return s.collaborationApplyWithRequest(ctx, root, change, digest, authorization, writerPolicy(), operation.CreateRequest{OperationID: opID, IdempotencyKey: opID, CapabilityID: "writer.apply", BindingID: "rest.writer.apply", PrincipalDigest: pDig, ScopeDigest: sDig, RequestDigest: digest, RevisionBefore: change.ExpectedRevision})
}
func (s *Service) WriterOrganizePlan(ctx context.Context, root string, noteRefs []string) (domain.Projection, error) {
	refs := make([]string, 0, len(noteRefs))
	for _, ref := range noteRefs {
		if trimmed := strings.TrimSpace(ref); trimmed == "" {
			return errProj("writer.organize.plan", scopedOrganizeError("organize_selection_invalid"))
		} else {
			refs = append(refs, trimmed)
		}
	}
	if len(refs) > 0 {
		return s.PlanScopedOrganize(ctx, ScopedOrganizeRequest{VaultPath: root, NoteRefs: refs, Save: true})
	}
	return s.SuggestOrganize(ctx, OrganizeSuggestRequest{VaultPath: root, Save: true})
}
func (s *Service) WriterOrganizeApply(ctx context.Context, root, planID, snapshotMessage string, allowStale bool) (p domain.Projection, err error) {
	const command = "writer.organize.apply"
	if planID = strings.TrimSpace(planID); planID == "" {
		return errProj(command, scopedOrganizeError("plan_not_found"))
	}
	load := func(hint string) (domain.OrganizePlan, error) {
		plan, lErr := loadOrganizePlan(root, planID)
		if errors.Is(lErr, fs.ErrNotExist) {
			return plan, cmdErr("plan_not_found", "Organize plan was not found", hint)
		}
		return plan, lErr
	}
	plan, err := load("Plan with the given id is not saved under .pinax/organize-plans")
	if err != nil {
		return errProj(command, err)
	}
	snapshotMessage = trimmedOr(snapshotMessage, "Before writer organize "+planID)
	if plan.SchemaVersion == domain.ScopedOrganizePlanSchema {
		p, err = s.ApplyOrganize(ctx, ApplyRequest{VaultPath: root, PlanID: planID, Yes: true, SnapshotMessage: snapshotMessage, AllowStale: allowStale})
		p.Command = rwPick(p.Command == "organize.apply", command, p.Command)
		return p, err
	}
	lock, err := syncdaemon.AcquireOperationLock(root, "organize.apply")
	if err != nil {
		return errProj(command, err)
	}
	defer lock.Release()
	if plan, err = load(""); err != nil {
		return errProj(command, err)
	} else if plan.Status != "planned" {
		consumed := scopedOrganizeError("organize_plan_not_planned")
		p = errorProjection(command, consumed)
		p.Data = map[string]any{"plan_id": plan.PlanID, "status": plan.Status}
		return p, consumed
	}
	plan.Status = "applying"
	if saveOrganizePlan(root, &plan) != nil {
		return cmdErrProj(command, "plan_save_failed", "Writer organize could not persist the applying state", "No writes were performed; inspect the plan file and re-issue the same plan id")
	}
	p, err = s.ApplyOrganize(ctx, ApplyRequest{VaultPath: root, PlanID: planID, Yes: true, SnapshotMessage: snapshotMessage, AllowStale: allowStale})
	applied, _ := strconv.Atoi(p.Facts["applied"])
	plan.Status, p.Command = rwPick(err == nil, "applied", rwPick(applied > 0, "partial", "failed")), rwPick(p.Command == "organize.apply", command, p.Command)
	if WriterOrganizePersistTerminal(root, &plan) != nil {
		reconcile := cmdErr("reconcile_required", "Writer organize finished but the plan consumption state could not be persisted", "Inspect the plan id and the apply receipt before any re-issue; never re-issue blindly")
		p.Facts["plan_consumption"], p.Facts["plan_status_intended"], p.Error = "unconfirmed", plan.Status, reconcile
		return p, reconcile
	}
	return p, err
}
func writerTagsOperationAccess(session ReaderSessionInfo) RemoteOperationIdentity {
	access, scopes := WriterOperationAccess(session.SessionID, session.BindingID, session.Scopes), append([]string(nil), session.Scopes...)
	sort.Strings(scopes)
	access.Access.ScopeDigest = operation.IdentityDigest(append([]string{"pinax-writer-tags-scopes-v1"}, scopes...)...)
	return access
}
func writerTagsOperation(req WriterTagsRequest, digest string) operation.CreateRequest {
	a := writerTagsOperationAccess(req.Session).Access
	return operation.CreateRequest{OperationID: req.OperationID, IdempotencyKey: req.OperationID, CapabilityID: writerTagsApplyCapability, BindingID: "rest.writer.tags.apply", PrincipalDigest: a.PrincipalDigest, ScopeDigest: a.ScopeDigest, RequestDigest: digest}
}
func writerTagsIdentityGate(req WriterTagsRequest, needSecret bool) error {
	return rwFirstErr(
		errIf(!hasAllScopes(req.Session, WriterScopeEditor, ReaderScopeBody, ReaderScopeMetadata), collaborationError("insufficient_scope", "Tag plans require writer.editor, reader.body and reader.metadata")),
		errIf(req.Session.SessionID == "" || req.Session.BindingID == "", collaborationError("writer_unavailable", "Tag operations require a supervised session")),
		operation.ValidateCreateRequest(writerTagsOperation(req, collaborationRevision("tag-plan-validation"))),
		errIf(needSecret && len(req.PreviewSecret) < 16, collaborationError("writer_unavailable", "Tag plans require a supervised preview key")),
	)
}
func writerTagsPlanDigest(root string, req WriterTagsRequest, plan WriterTagsPlan) string {
	plan.Digest = ""
	return writerHMACDigest("pinax.writer.tags.plan.v1", root, req.Session, req.PreviewSecret, plan)
}
func (s *Service) WriterTagsPlan(ctx context.Context, req WriterTagsPlanRequest) (res WriterTagsPlan, err error) {
	defer rwCatch(&err)
	rwOK(writerTagsIdentityGate(req.Writer, true))
	old, ok := canonicalReaderTag(req.OldTag)
	rwGuard(ok && old == req.OldTag && len(req.Targets) > 0 && len(req.Targets) <= 32, "writer_request_invalid", "Select 1 to 32 fixed objects and a canonical tag path", "")
	next := ""
	switch req.Operation {
	case "rename":
		next, ok = canonicalReaderTag(req.NewTag)
		rwGuard(ok && next == req.NewTag && next != old, "writer_request_invalid", "Rename requires a different canonical tag path", "")
	case "delete":
		rwGuard(req.NewTag == "", "writer_request_invalid", "Delete does not accept a new tag", "")
	default:
		rwGuard(false, "writer_request_invalid", "Tag plan operation must be rename or delete", "")
	}
	targets := append([]WriterTagTarget(nil), req.Targets...)
	sort.Slice(targets, func(i, j int) bool { return targets[i].ObjectID < targets[j].ObjectID })
	for i, t := range targets {
		rwGuard(t.ObjectID != "" && t.Revision != "" && (i == 0 || targets[i-1].ObjectID != t.ObjectID), "writer_request_invalid", "Targets require unique identities and fixed revisions", "")
	}
	root := rwVal(cleanVaultPath(req.Writer.VaultPath))
	notes, _, _, nErr := navigationSnapshot(ctx, root, false, false)
	rwOK(nErr)
	opened, oErr := os.OpenRoot(root)
	rwGuard(oErr == nil, "writer_unavailable", "The authorized vault is unavailable", "")
	defer func() { _ = opened.Close() }()
	rootID, sErr := opened.Stat(".")
	rwGuard(sErr == nil, "writer_unavailable", "The authorized vault is unavailable", "")
	plan := WriterTagsPlan{catalogschema.WriterTagsPlanV1Alpha1, req.Writer.OperationID, req.Operation, old, readerTagID(old), next, rwPick(next != "", readerTagID(next), ""), make([]WriterTagPlanItem, 0, len(targets)), ""}
	total := 0
	for _, target := range targets {
		rwOK(ctx.Err())
		src := rwVal(s.WriterEditorSource(ctx, WriterEditorSourceRequest{root, target.ObjectID, target.Revision, req.Writer.Session}))
		rwGuard(src.ProtectedMetadata.Kind != "daily", "note_not_found", "Daily objects require their dedicated owner workflow", "")
		rwGuard(src.Editable, "frontmatter_unsupported", "Selected metadata cannot be edited losslessly", "")
		note, found := findNoteByObjectID(notes, target.ObjectID)
		rwGuard(found && readerNoteRevision(note) == target.Revision, "revision_conflict", "Selected source changed during planning", "")
		raw := rwVal(readWriterEditorCandidate(opened, note.Path))
		rwGuard(len(raw) <= CollaborationMaxBodyBytes && len(raw) <= writerTagsSourceBudget-total, "body_too_large", "Selected sources exceed the tag plan byte budget", "")
		total += len(raw)
		rwGuard(collaborationRevision(string(raw)) == target.Revision, "revision_conflict", "Selected source changed during planning", "")
		before := rwVal(normalizeTagsForWrite(src.ProtectedMetadata.Tags))
		rwGuard(len(before) <= 32 && containsString(before, old), "writer_request_invalid", "Every selected note must contain the exact source tag within the tag budget", "")
		for _, tag := range before {
			norm, valid := canonicalReaderTag(tag)
			rwGuard(valid && norm == tag, "frontmatter_unsupported", "Existing tags must be canonical before planning", "")
		}
		after := removeTags(before, []string{old})
		if next != "" {
			after = mergeTags(after, []string{next})
		}
		after = rwPick(after != nil, after, []string{})
		_ = rwVal(patchTagMetadata(string(raw), formatTags(after), "2000-01-01T00:00:00Z"))
		meta, _ := splitFrontmatter(string(raw))
		rwGuard(meta["note_id"] == target.ObjectID && strings.Join(parseTags(meta["tags"]), "\x00") == strings.Join(src.ProtectedMetadata.Tags, "\x00"), "frontmatter_unsupported", "Source metadata parsers disagree", "")
		plan.Items = append(plan.Items, WriterTagPlanItem{target.ObjectID, target.Revision, note.Path, before, after})
	}
	for _, item := range plan.Items {
		rwOK(ctx.Err())
		rwGuard(collaborationRevision(string(rwVal(readWriterEditorCandidate(opened, item.Path)))) == item.Revision, "revision_conflict", "Selected source changed before the plan was returned", "")
	}
	curRoot, cErr := os.Stat(root)
	rwGuard(cErr == nil && os.SameFile(rootID, curRoot), "source_changed", "The authorized vault changed during planning", "")
	plan.Digest = writerTagsPlanDigest(root, req.Writer, plan)
	wire, mErr := json.Marshal(plan)
	rwGuard(mErr == nil && len(wire) <= 128*1024, "body_too_large", "Tag plan exceeds its preview budget", "")
	rwGuard(validateJSONSchema(catalogschema.WriterTagsPlanV1Alpha1, plan) == nil, "writer_request_invalid", "Tag plan cannot be represented by the public contract", "")
	return plan, nil
}
func (s *Service) WriterTagsApply(ctx context.Context, req WriterTagsRequest, plan WriterTagsPlan, authorization string) (view operation.View, err error) {
	defer rwCatch(&err)
	rwOK(writerTagsIdentityGate(req, true))
	rwOK(checkWriterAuth(authorization, "Tag apply requires a caller assertion; host approval still applies"))
	root := rwVal(cleanVaultPath(req.VaultPath))
	req.VaultPath = root
	rwGuard(plan.OperationID == req.OperationID && len(plan.Items) >= 1 && len(plan.Items) <= 32 && hmac.Equal([]byte(plan.Digest), []byte(writerTagsPlanDigest(root, req, plan))), "preview_mismatch", "Apply requires the unchanged tag plan and supervised session", "")
	parent := writerTagsOperation(req, plan.Digest)
	if ro, cleanup, rErr := operation.OpenReadSnapshot(root); rErr == nil {
		replay, found, fErr := ro.FindReplay(ctx, parent)
		cleanup()
		rwOK(fErr)
		if found {
			return operation.ViewFromRow(replay.Operation), nil
		}
	} else if varErr := new(operation.Error); !errors.As(rErr, &varErr) || varErr.Code != operation.CodeNotFound {
		return view, rErr
	}
	lock, store, oErr := openWriterOpStore(ctx, root, writerTagsApplyCapability)
	rwOK(oErr)
	defer lock.Release()
	defer func() { _ = store.Close() }()
	if replay, found, fErr := store.FindReplay(ctx, parent); fErr != nil || found {
		return operation.ViewFromRow(replay.Operation), fErr
	}
	targets := make([]WriterTagTarget, len(plan.Items))
	for i, item := range plan.Items {
		targets[i] = WriterTagTarget{item.ObjectID, item.Revision}
	}
	checked := rwVal(s.WriterTagsPlan(ctx, WriterTagsPlanRequest{req, plan.Operation, plan.OldTag, plan.NewTag, targets}))
	rwGuard(hmac.Equal([]byte(plan.Digest), []byte(checked.Digest)), "preview_mismatch", "Selected tag plan changed before acceptance", "")
	if created := rwVal(store.CreateAccepted(ctx, parent)); created.Replay {
		return operation.ViewFromRow(created.Operation), nil
	}
	items, outcome := make([]writerTagsItemResult, len(plan.Items)), operation.Outcome{}
	for i, item := range plan.Items {
		items[i] = writerTagsItemResult{item.ObjectID, "tag-item-" + strings.TrimPrefix(collaborationRevision(req.OperationID+"\x00"+item.ObjectID), "sha256:"), "not_started", ""}
	}
	return s.rwCollabRun(store, req.OperationID, &outcome, func() (operation.View, error) {
		cp := func() {
			outcome.Result, _ = json.Marshal(map[string]any{"items": items})
			rwOK(store.CheckpointApplying(ctx, req.OperationID, outcome))
		}
		_ = rwVal(store.StartApplying(ctx, req.OperationID))
		cp()
		for i, item := range plan.Items {
			items[i].Status = "unknown"
			rwOK(ctx.Err())
			cp()
			change := CollaborationChange{OperationID: items[i].OperationID, Action: "tags", NoteRef: item.Path, ExpectedRevision: item.Revision, TagOperation: "set", Tags: item.After}
			digest, child := collaborationDigest(root, change), parent
			child.OperationID, child.IdempotencyKey, child.CapabilityID, child.BindingID, child.RequestDigest, child.RevisionBefore = change.OperationID, change.OperationID, "writer.tags.item", "rest.writer.tags.item", readerNavigationDigest([]string{plan.Digest, digest}), item.Revision
			rwOK(errors.Join(validateCollaborationChange(change), operation.ValidateCreateRequest(child)))
			iv := rwVal(s.collaborationApplyStored(ctx, root, change, digest, authorization, writerPolicy(), child, func() (gErr error) {
				defer rwCatch(&gErr)
				src := rwVal(s.WriterEditorSource(ctx, WriterEditorSourceRequest{req.VaultPath, item.ObjectID, item.Revision, req.Session}))
				rwGuard(src.Editable && src.ProtectedMetadata.Kind != "daily", "frontmatter_unsupported", "Selected tag source is not editable", "")
				opened := rwVal(os.OpenRoot(req.VaultPath))
				defer func() { _ = opened.Close() }()
				raw := rwVal(readWriterEditorCandidate(opened, item.Path))
				meta, _ := splitFrontmatter(string(raw))
				rwGuard(meta["note_id"] == item.ObjectID && collaborationRevision(string(raw)) == item.Revision, "revision_conflict", "Selected tag source changed", "")
				_, gErr = patchTagMetadata(string(raw), formatTags(item.After), "2000-01-01T00:00:00Z")
				return gErr
			}, store))
			items[i].Status, items[i].RevisionAfter = string(iv.Status), iv.RevisionAfter
			cp()
			rwGuard(iv.Status == operation.StatusSucceeded, "outcome_unknown", "Inspect the original tag item operation", "")
		}
		outcome.Receipt, _ = json.Marshal(map[string]any{"items": items})
		return operation.ViewFromRow(rwVal(store.CompleteSucceeded(ctx, req.OperationID, outcome))), nil
	})
}
func (s *Service) WriterTagsLookup(ctx context.Context, req WriterTagsLookupRequest) (view operation.View, err error) {
	defer rwCatch(&err)
	rwOK(ctx.Err())
	rwOK(writerTagsIdentityGate(WriterTagsRequest{Session: req.Session, OperationID: req.OperationID}, false))
	root := rwVal(cleanVaultPath(req.VaultPath))
	before, sErr := os.Stat(root)
	rwGuard(sErr == nil, "writer_unavailable", "The authorized vault is unavailable", "")
	store, cleanup, oErr := operation.OpenReadSnapshot(root)
	rwOK(oErr)
	defer cleanup()
	a := writerTagsOperationAccess(req.Session).Access
	row := rwVal(store.GetAuthorized(ctx, req.OperationID, a.PrincipalDigest, a.ScopeDigest))
	if row.CapabilityID != writerTagsApplyCapability || row.BindingID != "rest.writer.tags.apply" {
		return view, &operation.Error{Code: operation.CodeNotFound, Message: "Operation was not found"}
	}
	after, aErr := os.Stat(root)
	rwGuard(aErr == nil && os.SameFile(before, after), "source_changed", "The authorized vault changed during lookup", "")
	rwOK(ctx.Err())
	return operation.ViewFromRow(row), nil
}
func dailyWriterGate(req WriterDailyRequest) error {
	return rwFirstErr(
		errIf(!hasAllScopes(req.Session, WriterScopeEditor, ReaderScopeBody, ReaderScopeMetadata), collaborationError("insufficient_scope", "Daily creation requires writer.editor, reader.body and reader.metadata")),
		errIf(len(req.PreviewSecret) < 16 || req.Session.SessionID == "" || req.Session.BindingID == "", collaborationError("writer_unavailable", "Daily creation requires a supervised session")),
		errIf(catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterDailyProposeRequestV1Alpha1, map[string]any{"operation_id": req.OperationID, "date": req.Date, "timezone": req.Timezone}) != nil, collaborationError("writer_request_invalid", "Daily creation requires a date, timezone and original operation identity")),
	)
}
func dailyProposalDigest(root string, session ReaderSessionInfo, p WriterDailyProposal, secret []byte) string {
	p.PreviewDigest = ""
	return writerHMACDigest("pinax.writer.daily.proposal.v1", root, session, secret, p)
}
func dailyEditDigest(root string, req WriterDailyRequest, p WriterDailyEditProposal) string {
	p.Digest = ""
	return writerHMACDigest("pinax.writer.daily.edit.v1", root, req.Session, req.PreviewSecret, p)
}
func dailyProposalContent(p WriterDailyProposal) string {
	return buildNoteContentWithObjectID(p.ObjectID, p.Title, "", "daily", "daily", []string{"daily"}, "journal", p.CreatedAt, p.After)
}
func (s *Service) WriterDailyPropose(ctx context.Context, req WriterDailyRequest) (res WriterDailyProposal, err error) {
	defer rwCatch(&err)
	rwOK(dailyWriterGate(req))
	root, rErr := cleanVaultPath(req.VaultPath)
	rwGuard(rErr == nil, "writer_unavailable", "The authorized vault is unavailable", "")
	rwGuard(rwVal(s.ReaderDaily(ctx, ReaderDailyRequest{root, req.Date, req.Timezone, req.Session})).Note == nil, "daily_exists", "The daily journal already exists; open its current revision", "")
	template := rwVal(readerDailyTemplate(root))
	rwGuard(!strings.HasPrefix(template, "---\r\n") && !strings.HasPrefix(template, "\ufeff"), "template_unsupported", "Daily template frontmatter must use supported LF encoding", "")
	doc, pErr := templateengine.ParseDocument("journal.daily", template)
	rwGuard(pErr == nil && (!strings.HasPrefix(template, "---\n") || doc.Metadata.SchemaVersion == templateengine.SchemaVersionV2) && len(doc.Metadata.Queries) == 0 && len(doc.Metadata.AfterCreateActions) == 0 && len(doc.Issues) == 0, "template_unsupported", "Daily creation requires a bounded template without executable queries", "")
	rel := journalPathFromPattern(doc.Metadata.Output.PathPattern, "daily", req.Date)
	rwGuard(readerDailyVisiblePath(rel) && len(rel) <= 512, "template_unsupported", "Daily template destination is unsupported", "")
	rwOK(dailyTargetAbsent(root, rel))
	title := journalTitle("daily", req.Date)
	rendered, reErr := templateengine.New().RenderBounded(ctx, doc, templateengine.Context{Title: title, Date: req.Date, Vars: map[string]string{"date": req.Date}}, catalogschema.WriterMaxBodyBytes)
	rwGuard(reErr == nil, "template_unsupported", "Daily template could not be rendered within its budget", "")
	id, iErr := s.allocateObjectID(identity.KindNote, root, "writer.daily:"+rel+":"+rand.Text())
	rwGuard(iErr == nil, "writer_unavailable", "Daily identity could not be allocated", "")
	p := WriterDailyProposal{catalogschema.WriterDailyProposalV1Alpha1, req.OperationID, req.Date, req.Timezone, id, rel, title, "", "\n" + strings.TrimSpace(rendered.Body) + "\n", collaborationRevision(template), "", s.currentTimeUTC().Format(time.RFC3339), req.Session.BindingID, true}
	content := dailyProposalContent(p)
	_, p.After = splitFrontmatter(content)
	rwGuard(len(content) <= catalogschema.WriterMaxBodyBytes && utf8.ValidString(content) && !strings.ContainsRune(content, 0), "body_too_large", "Daily source exceeds the 64 KiB interactive budget", "")
	p.PreviewDigest = dailyProposalDigest(root, req.Session, p, req.PreviewSecret)
	encoded, mErr := json.Marshal(struct {
		Proposal      WriterDailyProposal `json:"proposal"`
		Authorization string              `json:"authorization"`
	}{p, "explicit_instruction"})
	rwGuard(mErr == nil && len(encoded) <= dailyApplyWireMaxBytes, "body_too_large", "Daily proposal exceeds the 128 KiB JSON transport budget", "")
	return p, nil
}
func dailyTargetAbsent(root, relative string) (err error) {
	defer rwCatch(&err)
	rwOK(collaborationSafePath(root, relative))
	p, sErr := safeJoin(root, relative)
	rwGuard(sErr == nil, "unsafe_path", "Daily destination is invalid", "")
	_, lErr := os.Lstat(p)
	rwGuard(lErr != nil, "daily_exists", "Daily destination already exists", "")
	rwGuard(errors.Is(lErr, os.ErrNotExist), "writer_unavailable", "Daily destination could not be inspected", "")
	return nil
}
func (s *Service) WriterDailyApply(ctx context.Context, req WriterDailyRequest, p WriterDailyProposal, authorization string) (view operation.View, err error) {
	defer rwCatch(&err)
	rwOK(dailyWriterGate(req))
	rwOK(checkWriterAuth(authorization, "Daily creation requires a reviewed proposal or explicit instruction assertion"))
	root := rwVal(cleanVaultPath(req.VaultPath))
	rwGuard(p.OperationID == req.OperationID && p.Date == req.Date && p.Timezone == req.Timezone && p.BindingID == req.Session.BindingID && p.SchemaVersion == catalogschema.WriterDailyProposalV1Alpha1 && p.FrontmatterProtected && readerDailyVisiblePath(p.Path) && p.Before == "" && hmac.Equal([]byte(p.PreviewDigest), []byte(dailyProposalDigest(root, req.Session, p, req.PreviewSecret))), "preview_mismatch", "Apply requires the unchanged proposal from this supervised session", "")
	_, idErr := identity.ParseObjectID(p.ObjectID)
	rwGuard(idErr == nil, "preview_mismatch", "Daily object identity is invalid", "")
	content := dailyProposalContent(p)
	rwGuard(len(content) <= catalogschema.WriterMaxBodyBytes && utf8.ValidString(content) && !strings.ContainsRune(content, 0), "body_too_large", "Daily source exceeds its budget", "")
	a := WriterOperationAccess(req.Session.SessionID, req.Session.BindingID, req.Session.Scopes).Access
	request := operation.CreateRequest{OperationID: p.OperationID, IdempotencyKey: p.OperationID, CapabilityID: writerDailyApplyCapability, BindingID: "rest.writer.daily.apply", PrincipalDigest: a.PrincipalDigest, ScopeDigest: a.ScopeDigest, RequestDigest: p.PreviewDigest}
	rwOK(operation.ValidateCreateRequest(request))
	lock, store, oErr := openWriterOpStore(ctx, root, writerDailyApplyCapability, p.Path)
	rwOK(oErr)
	defer lock.Release()
	defer func() { _ = store.Close() }()
	if replay, found, fErr := store.FindReplay(ctx, request); fErr != nil || found {
		return operation.ViewFromRow(replay.Operation), fErr
	}
	for after := ""; ; {
		rows := rwVal(store.ListCapability(ctx, writerDailyApplyCapability, after, 200))
		for _, row := range rows {
			if row.Status == operation.StatusFailed {
				continue
			}
			var res dailyOperationResult
			rwGuard(json.Unmarshal(row.ResultJSON, &res) == nil && res.Date != "", "reconcile_required", "An earlier daily operation needs owner inspection", "")
			if res.Date == p.Date {
				rwGuard(row.Status != operation.StatusSucceeded, "daily_exists", "A daily journal was already created for this calendar date; locate the original object", "")
				rwGuard(false, "reconcile_required", "The original daily operation must be inspected before another creation", "")
			}
		}
		if len(rows) < 200 {
			break
		}
		after = rows[len(rows)-1].OperationID
	}
	rwGuard(rwVal(s.ReaderDaily(ctx, ReaderDailyRequest{root, p.Date, p.Timezone, req.Session})).Note == nil, "daily_exists", "The daily journal was created after preview", "")
	rwGuard(collaborationRevision(rwVal(readerDailyTemplate(root))) == p.TemplateDigest, "preview_mismatch", "The daily template changed; review a new proposal", "")
	rwOK(dailyTargetAbsent(root, p.Path))
	if created := rwVal(store.CreateAccepted(ctx, request)); created.Replay {
		return operation.ViewFromRow(created.Operation), nil
	}
	result := dailyOperationResult{p.Date, p.Timezone, p.ObjectID, p.Path, collaborationRevision(content), ""}
	outcome := operation.Outcome{ResourceRef: "pinax://note/" + p.ObjectID}
	outcome.Result, _ = json.Marshal(result)
	return s.rwCollabRun(store, p.OperationID, &outcome, func() (operation.View, error) {
		_ = rwVal(store.StartApplyingWithOutcome(ctx, p.OperationID, outcome))
		snap := rwVal(s.VersionSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: "Before daily journal " + p.OperationID}))
		outcome.ReceiptRef = "snapshot:" + snap.Facts["snapshot_id"]
		rwOK(errors.Join(store.CheckpointApplying(ctx, p.OperationID, outcome), ctx.Err()))
		if collaborationRevision(rwVal(readerDailyTemplate(root))) != p.TemplateDigest {
			outcome.ErrorCode, outcome.ErrorMessage = "preview_mismatch", "Daily template changed before publication"
			return operation.ViewFromRow(rwVal(store.CompleteFailed(ctx, p.OperationID, outcome))), nil
		}
		if pubErr := publishDailyWithoutReplace(root, p.Path, []byte(content)); errors.Is(pubErr, os.ErrExist) {
			outcome.ErrorCode, outcome.ErrorMessage = "daily_exists", "Daily destination already exists"
			row, saveErr := store.CompleteFailed(ctx, p.OperationID, outcome)
			return operation.ViewFromRow(row), saveErr
		} else {
			rwOK(pubErr)
		}
		rwOK(dailyStorageSafe(ctx, root))
		event := rwVal(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteCreated, "writer.daily:"+p.OperationID, parseNote(p.Path, content), ""))
		result.RecordEventID, outcome.RevisionAfter = event.EventID, result.ContentDigest
		outcome.Result, _ = json.Marshal(result)
		outcome.Receipt, _ = json.Marshal(map[string]string{"operation_id": p.OperationID, "snapshot": outcome.ReceiptRef, "record_event_id": event.EventID})
		rwOK(refreshIndex(root))
		return operation.ViewFromRow(rwVal(store.CompleteSucceeded(ctx, p.OperationID, outcome))), nil
	})
}
func publishDailyWithoutReplace(rootPath, relative string, body []byte) (err error) {
	defer rwCatch(&err)
	rwOK(collaborationSafePath(rootPath, relative))
	root := rwVal(os.OpenRoot(rootPath))
	defer func() { _ = root.Close() }()
	dir := filepath.Dir(relative)
	stage := filepath.Join(dir, ".daily-stage-"+rand.Text())
	rwOK(root.MkdirAll(dir, 0o700))
	rwOK(collaborationSafePath(rootPath, relative))
	file := rwVal(root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600))
	defer func() { _ = root.Remove(stage) }()
	_, wErr := file.Write(body)
	return rwFirstErr(errors.Join(wErr, file.Sync(), file.Close()), collaborationSafePath(rootPath, relative), root.Link(stage, relative))
}
func dailyStorageSafe(ctx context.Context, root string) error {
	for _, rel := range []string{".pinax/events.jsonl", ".pinax/last_snapshot", ".pinax/index.sqlite", ".pinax/index.sqlite-wal", ".pinax/index.sqlite-shm", ".pinax/records", ".pinax/version", ".pinax/api"} {
		if err := rwFirstErr(collaborationSafePath(root, rel), filepath.WalkDir(filepath.Join(root, rel), func(_ string, entry fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, os.ErrNotExist):
				return nil
			case err != nil:
				return collaborationError("writer_unavailable", "Daily metadata could not be inspected")
			case ctx.Err() != nil:
				return ctx.Err()
			case !entry.IsDir() && !entry.Type().IsRegular():
				return collaborationError("unsafe_path", "Daily metadata must not contain symlinks or special files")
			}
			return nil
		})); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) WriterDailyEditorSource(ctx context.Context, req WriterDailyEditorSourceRequest) (res WriterEditorSource, err error) {
	defer rwCatch(&err)
	src := req.Source
	rwGuard(hasAllScopes(src.Session, WriterScopeEditor, ReaderScopeBody, ReaderScopeMetadata), "insufficient_scope", "Daily editor source requires writer.editor, reader.body and reader.metadata", "")
	daily := ReaderDailyRequest{src.VaultPath, req.Date, req.Timezone, src.Session}
	before := rwVal(s.ReaderDaily(ctx, daily))
	rwGuard(before.Note != nil && before.Note.ObjectID == src.ObjectID, "note_not_found", "The requested daily object is not visible", "")
	rwGuard(before.Note.Revision == src.Revision, "revision_conflict", "The daily revision changed; reopen the original object", "")
	out := rwVal(s.writerEditorSourceSelected(ctx, src, func(n domain.Note) bool { return n.Kind == "daily" && !isSystemIndexNote(n) }))
	after := rwVal(s.ReaderDaily(ctx, daily))
	rwGuard(after.Note != nil && after.Note.ObjectID == src.ObjectID && after.Note.Revision == src.Revision && after.Watermark == before.Watermark, "revision_conflict", "Daily identity or source changed during reading", "")
	return out, nil
}
func (s *Service) WriterDailyEditPropose(ctx context.Context, req WriterDailyEditRequest) (res WriterDailyEditProposal, err error) {
	defer rwCatch(&err)
	rwOK(dailyWriterGate(req.Daily))
	src := rwVal(s.WriterDailyEditorSource(ctx, WriterDailyEditorSourceRequest{WriterEditorSourceRequest{req.Daily.VaultPath, req.ObjectID, req.Revision, req.Daily.Session}, req.Daily.Date, req.Daily.Timezone}))
	rwGuard(src.Editable, "frontmatter_unsupported", "Daily frontmatter cannot be edited losslessly", "")
	root := rwVal(cleanVaultPath(req.Daily.VaultPath))
	notes, _, _, nErr := navigationSnapshot(ctx, root, true, false)
	rwOK(nErr)
	note, found := findNoteByObjectID(notes, req.ObjectID)
	rwGuard(found && note.Kind == "daily" && readerNoteRevision(note) == req.Revision, "revision_conflict", "Daily source changed during preview", "")
	change := CollaborationChange{OperationID: req.Daily.OperationID, Action: "replace", NoteRef: note.Path, ExpectedRevision: req.Revision, Body: req.Body}
	preview := CollaborationPreview{Change: change, Path: note.Path, Before: src.Body, After: req.Body, State: "preview", Digest: collaborationDigest(root, change)}
	p := WriterDailyEditProposal{catalogschema.WriterDailyEditProposalV1Alpha1, req.Daily.Date, req.Daily.Timezone, req.ObjectID, preview, ""}
	rwOK(rwFirstErr(validateCollaborationChange(change), operation.ValidateCreateRequest(collaborationOperation(root, change, preview.Digest)), errIf(preview.Before != src.Body || src.Budget.SourceBytes-src.Budget.BodyBytes+len(preview.After) > CollaborationMaxBodyBytes, collaborationError("body_too_large", "Daily source cannot be replaced within the interactive budget")), s.dailyEditGuard(ctx, req.Daily, p)))
	p.Digest = dailyEditDigest(root, req.Daily, p)
	wire, mErr := json.Marshal(p)
	rwGuard(mErr == nil && len(wire) <= dailyApplyWireMaxBytes-1024, "body_too_large", "Daily edit proposal exceeds its transport budget", "")
	return p, nil
}
func (s *Service) dailyEditGuard(ctx context.Context, req WriterDailyRequest, p WriterDailyEditProposal) (err error) {
	defer rwCatch(&err)
	src := rwVal(s.WriterDailyEditorSource(ctx, WriterDailyEditorSourceRequest{WriterEditorSourceRequest{req.VaultPath, p.ObjectID, p.Preview.Change.ExpectedRevision, req.Session}, req.Date, req.Timezone}))
	rwGuard(src.Editable && src.Body == p.Preview.Before, "revision_conflict", "Daily editor source changed", "")
	rwOK(dailyStorageSafe(ctx, req.VaultPath))
	opened, oErr := os.OpenRoot(req.VaultPath)
	rwGuard(oErr == nil, "writer_unavailable", "Daily source is unavailable", "")
	defer func() { _ = opened.Close() }()
	raw := rwVal(readWriterEditorCandidate(opened, p.Preview.Path))
	rwGuard(len(raw) <= CollaborationMaxBodyBytes && collaborationRevision(string(raw)) == p.Preview.Change.ExpectedRevision && parseNote(p.Preview.Path, string(raw)).ID == p.ObjectID, "revision_conflict", "Daily destination changed", "")
	return ctx.Err()
}
func (s *Service) WriterDailyEditApply(ctx context.Context, req WriterDailyRequest, p WriterDailyEditProposal, authorization string) (view operation.View, err error) {
	defer rwCatch(&err)
	ch := p.Preview.Change
	rwOK(dailyWriterGate(req))
	root := rwVal(cleanVaultPath(req.VaultPath))
	req.VaultPath = root
	rwGuard(req.Date == p.Date && req.Timezone == p.Timezone && req.OperationID == ch.OperationID && ch.Action == "replace" && ch.NoteRef == p.Preview.Path && p.ObjectID != "" && hmac.Equal([]byte(p.Digest), []byte(dailyEditDigest(root, req, p))), "preview_mismatch", "Apply requires the unchanged daily edit proposal and session", "")
	rwOK(dailyStorageSafe(ctx, root))
	a := WriterOperationAccess(req.Session.SessionID, req.Session.BindingID, req.Session.Scopes).Access
	return s.collaborationApplyGuarded(ctx, root, ch, p.Preview.Digest, authorization, writerPolicy(), operation.CreateRequest{OperationID: req.OperationID, IdempotencyKey: req.OperationID, CapabilityID: writerDailyEditCapability, BindingID: "rest.writer.daily.edit", PrincipalDigest: a.PrincipalDigest, ScopeDigest: a.ScopeDigest, RequestDigest: p.Digest, RevisionBefore: ch.ExpectedRevision}, func() error { return s.dailyEditGuard(ctx, req, p) })
}
func (s *Service) dailyReconcileEvidence(ctx context.Context, root string, row operation.OperationRow) (empty operation.ReconcileEvidence, err error) {
	var res dailyOperationResult
	if row.CapabilityID != writerDailyApplyCapability || func() bool { err = dailyStorageSafe(ctx, root); return err != nil }() || json.Unmarshal(row.ResultJSON, &res) != nil || res.NoteID == "" || !readerDailyVisiblePath(res.Path) || res.ContentDigest == "" {
		return
	}
	if event, ok, rErr := reconcileNoteRecord(ctx, root, res.Path, res.NoteID, res.ContentDigest, catalogschema.WriterMaxBodyBytes, "", "writer.daily:"+row.OperationID, domain.RecordEventNoteCreated, ""); rErr != nil || !ok {
		return empty, rErr
	} else {
		res.RecordEventID = event.EventID
		encoded, _ := json.Marshal(res)
		receipt, _ := json.Marshal(map[string]string{"record_event_id": event.EventID, "proof": "record_and_content"})
		return operation.ReconcileEvidence{Applied: true, ProofRef: "record:" + event.EventID, Result: encoded, Receipt: receipt, ReceiptRef: row.ReceiptRef, ResourceRef: "pinax://note/" + res.NoteID, RevisionAfter: res.ContentDigest}, nil
	}
}
func (s *Service) dailyEditReconcileEvidence(ctx context.Context, root string, row operation.OperationRow) (empty operation.ReconcileEvidence, err error) {
	var proof dailyEditResult
	if row.CapabilityID != writerDailyEditCapability || func() bool { err = dailyStorageSafe(ctx, root); return err != nil }() || json.Unmarshal(row.ResultJSON, &proof) != nil || proof.NoteID == "" || !readerDailyVisiblePath(proof.Path) || !strings.HasPrefix(row.ReceiptRef, "snapshot:") || !validRenderRevision(proof.ContentDigest) || proof.RecordDigest == "" {
		return
	}
	if event, ok, rErr := reconcileNoteRecord(ctx, root, proof.Path, proof.NoteID, proof.ContentDigest, CollaborationMaxBodyBytes, "daily", row.OperationID, domain.RecordEventNoteMetadataUpdated, proof.RecordDigest); rErr != nil || !ok {
		return empty, rErr
	} else {
		result, _ := json.Marshal(proof)
		receipt, _ := json.Marshal(map[string]string{"operation_id": row.OperationID, "snapshot": row.ReceiptRef, "record_event_id": event.EventID, "proof": "fixed_source_and_original_record"})
		return operation.ReconcileEvidence{Applied: true, ProofRef: "record:" + event.EventID, Result: result, Receipt: receipt, ReceiptRef: row.ReceiptRef, ResourceRef: "pinax://note/" + proof.NoteID, RevisionAfter: proof.ContentDigest}, nil
	}
}
func writerRevisionConflict(current string) *WriterRevisionConflict {
	return &WriterRevisionConflict{CommandError: &domain.CommandError{Code: "revision_conflict", Message: "The note revision changed; reopen it and review a new proposal"}, CurrentRevision: current}
}
func ordinaryEditorNote(n domain.Note) bool { return !isSystemIndexNote(n) && !isSystemJournalNote(n) }
func (s *Service) WriterEditorSource(ctx context.Context, req WriterEditorSourceRequest) (WriterEditorSource, error) {
	return s.writerEditorSourceSelected(ctx, req, ordinaryEditorNote)
}
func (s *Service) writerEditorSourceSelected(ctx context.Context, req WriterEditorSourceRequest, visible func(domain.Note) bool) (WriterEditorSource, error) {
	sel, err := s.selectWriterEditorSource(ctx, req, visible)
	return sel.WriterEditorSource, err
}
func (s *Service) selectWriterEditorSource(ctx context.Context, req WriterEditorSourceRequest, visible func(domain.Note) bool) (sel writerEditorSelection, err error) {
	defer rwCatch(&err)
	rwGuard(hasAllScopes(req.Session, WriterScopeEditor, ReaderScopeBody), "insufficient_scope", "Editor source requires writer.editor and reader.body", "")
	rwGuard(catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterEditorSourceRequestV1Alpha1, map[string]any{"object_id": req.ObjectID, "revision": req.Revision}) == nil, "writer_request_invalid", "Editor source requires an object id and exact sha256 revision", "")
	rootPath := rwVal(cleanVaultPath(req.VaultPath))
	root, oErr := os.OpenRoot(rootPath)
	rwGuard(oErr == nil, "writer_unavailable", "The authorized source is unavailable", "")
	defer func() { _ = root.Close() }()
	var selected []byte
	var selectedMeta map[string]string
	var selectedBody, selectedPath string
	matches := 0
	rwOK(fs.WalkDir(root.FS(), ".", func(p string, entry fs.DirEntry, walkErr error) error {
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case walkErr != nil:
			return collaborationError("writer_unavailable", "Source coverage could not be verified")
		case p == "." || (entry.IsDir() && !strings.HasPrefix(entry.Name(), ".")):
			return nil
		case strings.HasPrefix(entry.Name(), "."):
			return rwPick[error](entry.IsDir(), fs.SkipDir, nil)
		case !entry.Type().IsRegular() || !strings.EqualFold(filepath.Ext(p), ".md"):
			return nil
		}
		raw, rErr := readWriterEditorCandidate(root, p)
		if rErr != nil {
			return rErr
		}
		meta, body, diags := markdownnote.ParseFrontmatter(raw)
		if _, tErr := domain.ParseTrustSignals(raw); len(diags) != 0 || !isPinaxNoteFrontmatter(meta) || meta["note_id"] != req.ObjectID || !visible(domain.Note{Path: p, Kind: meta["kind"]}) || tErr != nil {
			return nil
		} else if matches++; matches > 1 {
			return collaborationError("note_identity_ambiguous", "The object identity is not unique; repair it with the owner before editing")
		}
		selected, selectedMeta, selectedBody, selectedPath = raw, meta, body, p
		return nil
	}))
	rev := collaborationRevision(string(selected))
	rwGuard(matches > 0, "note_not_found", "The requested note is not visible", "")
	rwGuard(len(selected) <= catalogschema.WriterMaxBodyBytes, "body_too_large", "The source exceeds the 64 KiB editor budget; continue in read-only mode", "")
	rwGuard(utf8.Valid(selected) && !strings.ContainsRune(string(selected), 0), "body_invalid", "Editor source must be valid UTF-8 without NUL", "")
	if rev != req.Revision {
		return sel, writerRevisionConflict(rev)
	}
	current := rwVal(readWriterEditorCandidate(root, selectedPath))
	if curRev := collaborationRevision(string(current)); curRev != rev {
		curMeta, _, diags := markdownnote.ParseFrontmatter(current)
		_, trustErr := domain.ParseTrustSignals(current)
		rwGuard(len(current) <= catalogschema.WriterMaxBodyBytes && len(diags) == 0 && trustErr == nil && curMeta["note_id"] == req.ObjectID && isPinaxNoteFrontmatter(curMeta) && visible(domain.Note{Path: selectedPath, Kind: curMeta["kind"]}), "source_changed", "Editor source identity changed", "")
		return sel, writerRevisionConflict(curRev)
	}
	legacyMeta, legacyBody := splitFrontmatter(string(selected))
	editable, tags := legacyMeta["note_id"] == req.ObjectID && legacyBody == selectedBody, parseTags(selectedMeta["tags"])
	tags = rwPick(tags != nil, tags, []string{})
	return writerEditorSelection{WriterEditorSource{catalogschema.WriterEditorSourceV1Alpha1, req.ObjectID, rev, selectedBody, collaborationRevision(selectedBody), editable, rwPick(editable, "none", "frontmatter_unsupported"), true, WriterEditorMetadata{req.ObjectID, selectedMeta["title"], tags, selectedMeta["status"], selectedMeta["kind"]}, WriterEditorBudget{catalogschema.WriterMaxBodyBytes, catalogschema.WriterMaxBodyBytes, len(selected), len(selectedBody)}}, selectedPath, string(selected)}, nil
}
func readWriterEditorCandidate(root *os.Root, p string) (raw []byte, err error) {
	defer rwCatch(&err)
	before := rwVal(writerEditorSafeFile(root, p))
	file, oErr := root.Open(p)
	rwGuard(oErr == nil, "writer_unavailable", "Source could not be read", "")
	defer func() { _ = file.Close() }()
	opened, sErr := file.Stat()
	rwGuard(sErr == nil && opened.Mode().IsRegular() && os.SameFile(before, opened), "source_changed", "The selected source changed", "")
	body, rErr := io.ReadAll(io.LimitReader(file, int64(catalogschema.WriterMaxBodyBytes)+1))
	rwGuard(rErr == nil, "writer_unavailable", "Source could not be read", "")
	after := rwVal(writerEditorSafeFile(root, p))
	rwGuard(os.SameFile(opened, after) && opened.Size() == after.Size() && opened.ModTime().Equal(after.ModTime()), "source_changed", "The selected source changed", "")
	return body, nil
}
func writerEditorSafeFile(root *os.Root, p string) (info fs.FileInfo, err error) {
	defer rwCatch(&err)
	prefix, parts := "", strings.Split(filepath.ToSlash(p), "/")
	for i, part := range parts {
		rwGuard(part != "" && !strings.HasPrefix(part, "."), "unsafe_path", "Editor source is not a visible regular file", "")
		prefix = filepath.Join(prefix, part)
		lInfo, lErr := root.Lstat(prefix)
		rwGuard(lErr == nil && lInfo.Mode()&os.ModeSymlink == 0, "source_changed", "Editor source ancestry changed", "")
		rwGuard((i == len(parts)-1 || lInfo.IsDir()) && (i < len(parts)-1 || lInfo.Mode().IsRegular()), "unsafe_path", "Editor source is not a regular file", "")
		info = lInfo
	}
	return info, nil
}
func editorEditDigest(root string, session ReaderSessionInfo, secret []byte, p WriterEditorEditProposal) string {
	p.PreviewDigest = ""
	return writerHMACDigest("pinax.writer.editor_edit.v1", root, session, secret, p)
}
func editorEditAccess(source WriterEditorSourceRequest, secret []byte) error {
	return rwFirstErr(
		errIf(!hasAllScopes(source.Session, WriterScopeEditor, ReaderScopeBody), collaborationError("insufficient_scope", "Desktop editing requires writer.editor and reader.body")),
		errIf(source.Session.SessionID == "" || source.Session.BindingID == "" || len(secret) == 0, collaborationError("operation_identity_required", "Desktop editing requires the supervised session identity")),
	)
}
func editorEditOperation(session ReaderSessionInfo, p WriterEditorEditProposal) operation.CreateRequest {
	a := WriterOperationAccess(session.SessionID, session.BindingID, session.Scopes).Access
	return operation.CreateRequest{OperationID: p.IdempotencyKey, IdempotencyKey: p.IdempotencyKey, CapabilityID: "writer.apply", BindingID: "rest.writer.apply", PrincipalDigest: a.PrincipalDigest, ScopeDigest: a.ScopeDigest, RequestDigest: p.PreviewDigest, RevisionBefore: p.ExpectedRevision}
}
func (s *Service) WriterEditorEditPropose(ctx context.Context, req WriterEditorEditRequest) (res WriterEditorEditProposal, err error) {
	defer rwCatch(&err)
	rwOK(editorEditAccess(req.Source, req.PreviewSecret))
	rwGuard(catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterEditorEditProposeRequestV1Alpha1, map[string]any{"object_id": req.Source.ObjectID, "expected_revision": req.Source.Revision, "idempotency_key": req.IdempotencyKey, "body": req.Body}) == nil, "writer_request_invalid", "Desktop edit requires the note identity, revision, idempotency key and body", "")
	rwOK(validateCollaborationChange(CollaborationChange{Action: "replace", NoteRef: req.Source.ObjectID, Body: req.Body}))
	root, selected := rwVal(cleanVaultPath(req.Source.VaultPath)), rwVal(s.selectWriterEditorSource(ctx, req.Source, ordinaryEditorNote))
	rwGuard(readerDailyVisiblePath(selected.path) && len(selected.path) <= 512, "unsafe_path", "Editor source is not a supported relative path", "")
	_ = rwVal(buildEditorReplacement(selected, req.Body, s.currentTimeUTC()))
	p := WriterEditorEditProposal{catalogschema.WriterEditorEditProposalV1Alpha1, selected.ObjectID, selected.Revision, req.IdempotencyKey, selected.path, selected.Body, req.Body, ""}
	p.PreviewDigest = editorEditDigest(root, req.Source.Session, req.PreviewSecret, p)
	rwOK(operation.ValidateCreateRequest(editorEditOperation(req.Source.Session, p)))
	wire, mErr := json.Marshal(p)
	rwGuard(mErr == nil && len(wire) <= 128*1024-writerEditorPayloadReserve, "body_too_large", "The edit proposal exceeds its apply request budget", "")
	return p, nil
}
func buildEditorReplacement(selected writerEditorSelection, body string, now time.Time) (res string, err error) {
	defer rwCatch(&err)
	rwGuard(selected.Editable, "frontmatter_unsupported", "Editor frontmatter cannot be edited losslessly", "")
	patched := rwVal(patchSingleLineMetadata(strings.TrimSuffix(selected.raw, selected.Body), map[string]string{"updated_at": now.UTC().Format(time.RFC3339)}))
	patched = rwPick(strings.HasSuffix(patched, "\n"), patched, patched+"\n")
	rwGuard(len(patched)+len(body) <= CollaborationMaxBodyBytes, "body_too_large", "The updated source exceeds the 64 KiB editor budget", "")
	return rwPick(selected.Body == body, selected.raw, patched+body), nil
}
func (s *Service) WriterEditorEditApply(ctx context.Context, source WriterEditorSourceRequest, secret []byte, p WriterEditorEditProposal, authorization string) (view operation.View, err error) {
	defer rwCatch(&err)
	rwOK(editorEditAccess(source, secret))
	rwOK(checkWriterAuth(authorization, "Editor apply requires an explicit caller assertion"))
	root := rwVal(cleanVaultPath(source.VaultPath))
	rwGuard(p.SchemaVersion == catalogschema.WriterEditorEditProposalV1Alpha1 && hmac.Equal([]byte(p.PreviewDigest), []byte(editorEditDigest(root, source.Session, secret, p))), "preview_mismatch", "Editor apply requires the unchanged proposal and original session", "")
	request := editorEditOperation(source.Session, p)
	rwOK(operation.ValidateCreateRequest(request))
	lock, store, oErr := openWriterOpStore(ctx, root, "writer.apply", editorRecoveryBase)
	rwOK(oErr)
	defer lock.Release()
	defer func() { _ = store.Close() }()
	if replay, found, fErr := store.FindReplay(ctx, request); fErr != nil || found {
		rwOK(fErr)
		return replayEditorEdit(operation.ViewFromRow(replay.Operation))
	}
	rwOK(checkEditorRecordKey(ctx, root, p.IdempotencyKey))
	source.ObjectID, source.Revision = p.ObjectID, p.ExpectedRevision
	selected := rwVal(s.selectWriterEditorSource(ctx, source, ordinaryEditorNote))
	rwGuard(selected.path == p.Path && selected.Body == p.Before, "source_changed", "The original editor target changed", "")
	updated := rwVal(buildEditorReplacement(selected, p.After, s.currentTimeUTC()))
	if created := rwVal(store.CreateAccepted(ctx, request)); created.Replay {
		return replayEditorEdit(operation.ViewFromRow(created.Operation))
	}
	_ = rwVal(store.StartApplying(ctx, request.OperationID))
	id, outcome := p.IdempotencyKey, operation.Outcome{ResourceRef: "pinax://note/" + p.ObjectID}
	fail := func(fErr error) (operation.View, error) {
		outcome.ErrorCode, outcome.ErrorMessage, outcome.Result = CollaborationErrorCode(fErr), CollaborationSafeError(fErr), nil
		var conflict *WriterRevisionConflict
		if errors.As(fErr, &conflict) {
			outcome.Result, _ = json.Marshal(map[string]string{"current_revision": conflict.CurrentRevision})
		}
		if _, writeErr := store.CompleteFailed(context.Background(), id, outcome); writeErr != nil {
			return operation.View{}, collaborationError("outcome_unknown", "The operation status could not be recorded; inspect the original identity")
		}
		return operation.View{}, fErr
	}
	snap, sErr := s.VersionSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: "Before desktop edit " + id})
	if sErr != nil {
		return fail(collaborationError("snapshot_required", "The editor could not create a recovery snapshot"))
	}
	snapID := snap.Facts["snapshot_id"]
	if snapID != "" {
		outcome.ReceiptRef = "snapshot:" + snapID
	}
	if latest, lErr := s.selectWriterEditorSource(ctx, source, ordinaryEditorNote); lErr != nil {
		return fail(lErr)
	} else if latest.path != p.Path {
		return fail(collaborationError("source_changed", "The original editor target moved"))
	} else if snapID == "" {
		return fail(collaborationError("snapshot_required", "The editor snapshot has no recovery identity"))
	} else if backup, bErr := s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: p.Path, Revision: snapID}); bErr != nil || backup.Content != selected.raw {
		return fail(collaborationError("snapshot_required", "The editor snapshot does not contain the original revision"))
	}
	note, expectedAfter := parseNote(p.Path, updated), collaborationRevision(updated)
	note.Body = p.After
	proof := editorEditProof{true, p.ObjectID, p.Path, expectedAfter, hashString(note.Title + "\x00" + p.After), ""}
	outcome.Result, _ = json.Marshal(proof)
	if cErr := store.CheckpointApplying(ctx, id, outcome); cErr != nil {
		return s.collaborationFailed(store, id, outcome, cErr)
	} else if kErr := checkEditorRecordKey(ctx, root, id); kErr != nil {
		return fail(kErr)
	}
	committed := false
	if selected.raw != updated {
		if finish, pubErr := publishEditorReplacement(ctx, root, p, updated, nil); pubErr != nil {
			var rec *editorPublishRecovery
			if errors.As(pubErr, &rec) {
				return s.editorEditUnknown(store, id, outcome, proof, rec.conflict)
			}
			return fail(pubErr)
		} else {
			defer func() { finish(committed) }()
		}
	}
	return s.rwCollabRun(store, id, &outcome, func() (operation.View, error) {
		event := rwVal(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, id, note, "", func(e *domain.RecordEvent) { e.Evidence = append(e.Evidence, editorRecordEvidence(p.PreviewDigest)) }))
		if !matchesEditorRecord(event, id, p.PreviewDigest, proof) {
			return s.collaborationFailed(store, id, outcome, nil)
		}
		_ = refreshIndex(root)
		source.Revision = expectedAfter
		if latest, lErr := s.selectWriterEditorSource(ctx, source, ordinaryEditorNote); lErr != nil || latest.path != p.Path {
			var conflict *WriterRevisionConflict
			_ = errors.As(lErr, &conflict)
			return s.editorEditUnknown(store, id, outcome, proof, conflict)
		}
		outcome.RevisionAfter = expectedAfter
		outcome.Receipt, _ = json.Marshal(map[string]string{"operation_id": id, "snapshot": outcome.ReceiptRef, "record_event_id": event.EventID})
		row := rwVal(store.CompleteSucceeded(ctx, id, outcome))
		committed = true
		return operation.ViewFromRow(row), nil
	})
}
func checkEditorRecordKey(ctx context.Context, root, id string) error {
	if _, found, err := records.NewService(root).FindEventByIdempotency(ctx, id); err != nil {
		return collaborationError("operation_store_unavailable", "The original editor record identity could not be verified")
	} else if found {
		return collaborationError("idempotency_conflict", "The editor operation identity is already in use in the note record ledger")
	}
	return nil
}
func (s *Service) editorEditUnknown(store *operation.Store, id string, outcome operation.Outcome, proof editorEditProof, conflict *WriterRevisionConflict) (operation.View, error) {
	if conflict != nil {
		proof.Conflict = conflict.CurrentRevision
		outcome.Result, _ = json.Marshal(proof)
	}
	view, err := s.collaborationFailed(store, id, outcome, conflict)
	if conflict != nil && err == nil {
		return operation.View{}, &WriterRevisionConflict{conflict.CommandError, conflict.CurrentRevision, id}
	}
	return view, err
}
func replayEditorEdit(view operation.View) (operation.View, error) {
	var res editorEditProof
	_ = json.Unmarshal(view.Result, &res)
	if view.Status == operation.StatusReconcileRequired && res.Conflict != "" {
		c := writerRevisionConflict(res.Conflict)
		c.OperationID = view.OperationID
		return operation.View{}, c
	} else if view.Status == operation.StatusFailed && view.Error != nil {
		if view.Error.Code == "revision_conflict" && res.Conflict != "" {
			return operation.View{}, writerRevisionConflict(res.Conflict)
		}
		return operation.View{}, collaborationError(view.Error.Code, view.Error.Message)
	}
	return view, nil
}
func editorRecoveryPath(id string) string {
	return filepath.Join(editorRecoveryBase, strings.TrimPrefix(collaborationRevision(id), "sha256:"))
}
func editorLiveRevision(root *os.Root, name string, p WriterEditorEditProposal) (string, error) {
	current, err := readWriterEditorCandidate(root, name)
	if err != nil {
		return "", err
	}
	meta, _, diags := markdownnote.ParseFrontmatter(current)
	_, trustErr := domain.ParseTrustSignals(current)
	if len(current) > CollaborationMaxBodyBytes || len(diags) != 0 || meta["note_id"] != p.ObjectID || !isPinaxNoteFrontmatter(meta) || !ordinaryEditorNote(domain.Note{Path: p.Path, Kind: meta["kind"]}) || trustErr != nil {
		return "", collaborationError("source_changed", "The original editor target changed")
	}
	return collaborationRevision(string(current)), nil
}
func syncEditorDirectory(root *os.Root, p string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := root.Open(p)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	err = dir.Sync()
	return errIf(!errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) && !errors.Is(err, syscall.EBADF), err)
}
func publishEditorReplacement(ctx context.Context, rootPath string, p WriterEditorEditProposal, updated string, boundary func(displaced bool)) (cleanup func(committed bool), err error) {
	defer rwCatch(&err)
	root, oErr := os.OpenRoot(rootPath)
	rwGuard(oErr == nil, "writer_unavailable", "Editor source root could not be opened", "")
	defer func() {
		if cleanup == nil {
			_ = root.Close()
		}
	}()
	before := rwVal(writerEditorSafeFile(root, p.Path))
	rwOK(collaborationSafePath(rootPath, editorRecoveryBase))
	rwGuard(root.MkdirAll(editorRecoveryBase, 0o700) == nil, "writer_unavailable", "The editor recovery directory could not be opened", "")
	recovery := editorRecoveryPath(p.IdempotencyKey)
	if root.Mkdir(recovery, 0o700) != nil {
		return nil, &editorPublishRecovery{}
	}
	retain := false
	defer func() {
		if !retain {
			_ = root.RemoveAll(recovery)
		}
	}()
	staged, previous, probe := filepath.Join(recovery, "staged"), filepath.Join(recovery, "previous"), filepath.Join(recovery, "link-probe")
	stage, sErr := root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, before.Mode().Perm())
	rwGuard(sErr == nil, "writer_unavailable", "The editor could not stage the replacement", "")
	_, wErr := stage.WriteString(updated)
	rwGuard(errors.Join(wErr, stage.Chmod(before.Mode().Perm()), stage.Sync(), stage.Close()) == nil, "writer_unavailable", "The editor could not stage the replacement", "")
	rwGuard(root.Link(p.Path, probe) == nil, "writer_unavailable", "The editor requires recoverable no-replace filesystem operations", "")
	rwGuard(root.Remove(probe) == nil, "writer_unavailable", "The editor could not remove its link probe", "")
	for _, dir := range []string{recovery, editorRecoveryBase, ".pinax"} {
		rwGuard(syncEditorDirectory(root, dir) == nil, "writer_unavailable", "The editor could not durably stage the replacement", "")
	}
	rwOK(ctx.Err())
	if cur := rwVal(editorLiveRevision(root, p.Path, p)); cur != p.ExpectedRevision {
		return nil, writerRevisionConflict(cur)
	}
	if boundary != nil {
		boundary(false)
	}
	rwGuard(root.Rename(p.Path, previous) == nil, "source_changed", "The editor could not secure the previous source", "")
	targetDir := filepath.Dir(p.Path)
	recErr := func() error {
		retain = true
		if cur, lErr := editorLiveRevision(root, p.Path, p); lErr == nil {
			return &editorPublishRecovery{conflict: writerRevisionConflict(cur)}
		}
		return &editorPublishRecovery{}
	}
	restore := func(cause error) error {
		if root.Link(previous, p.Path) == nil && syncEditorDirectory(root, targetDir) == nil {
			return cause
		}
		return recErr()
	}
	if errors.Join(syncEditorDirectory(root, recovery), syncEditorDirectory(root, targetDir)) != nil {
		return nil, restore(collaborationError("writer_unavailable", "The editor could not durably retain the previous source"))
	}
	if boundary != nil {
		boundary(true)
	}
	private, pErr := root.OpenRoot(recovery)
	if pErr != nil {
		retain = true
		return nil, &editorPublishRecovery{}
	}
	defer func() { _ = private.Close() }()
	if cur, lErr := editorLiveRevision(private, "previous", p); lErr != nil {
		return nil, restore(lErr)
	} else if cur != p.ExpectedRevision {
		return nil, restore(writerRevisionConflict(cur))
	} else if err = ctx.Err(); err != nil {
		return nil, restore(err)
	} else if root.Link(staged, p.Path) != nil {
		return nil, restore(collaborationError("source_changed", "The editor destination changed before publishing"))
	} else if syncEditorDirectory(root, targetDir) != nil {
		retain = true
		return nil, &editorPublishRecovery{}
	} else if cur, lErr := editorLiveRevision(private, "previous", p); lErr != nil || cur != p.ExpectedRevision {
		return nil, recErr()
	}
	retain = true
	return func(committed bool) {
		defer func() { _ = root.Close() }()
		if priv, oErr := root.OpenRoot(recovery); committed && oErr == nil {
			cur, lErr := editorLiveRevision(priv, "previous", p)
			_ = priv.Close()
			if lErr == nil && cur == p.ExpectedRevision {
				_ = root.RemoveAll(recovery)
				_ = syncEditorDirectory(root, editorRecoveryBase)
			}
		}
	}, nil
}
func editorRecordEvidence(requestDigest string) string {
	return "writer.editor.request_digest=" + requestDigest
}
func matchesEditorRecord(event domain.RecordEvent, id, requestDigest string, proof editorEditProof) bool {
	return event.EventID != "" && event.Seq != 0 && event.IdempotencyKey == id && event.Kind == domain.RecordEventNoteMetadataUpdated && event.NoteID == proof.NoteID && event.ObjectID == proof.NoteID && event.ObjectKind == "note" && filepath.ToSlash(event.Path) == proof.Path && filepath.ToSlash(event.CurrentPath) == proof.Path && event.ContentRevision.Hash == proof.RecordDigest && slices.Contains(event.Evidence, editorRecordEvidence(requestDigest))
}
func (s *Service) editorEditReconcileEvidence(ctx context.Context, root string, row operation.OperationRow) (empty operation.ReconcileEvidence, err error) {
	var proof editorEditProof
	if json.Unmarshal(row.ResultJSON, &proof) != nil || !proof.DesktopEdit || proof.NoteID == "" || !readerDailyVisiblePath(proof.Path) || proof.Conflict != "" || !strings.HasPrefix(row.ReceiptRef, "snapshot:") {
		return
	} else if err = rwFirstErr(dailyStorageSafe(ctx, root), collaborationSafePath(root, editorRecoveryBase)); err != nil {
		return
	} else if _, sErr := os.Lstat(filepath.Join(root, editorRecoveryPath(row.OperationID))); !errors.Is(sErr, os.ErrNotExist) {
		return
	} else if backup, bErr := s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: proof.Path, Revision: strings.TrimPrefix(row.ReceiptRef, "snapshot:")}); bErr != nil || collaborationRevision(backup.Content) != row.RevisionBefore || parseNote(proof.Path, backup.Content).ID != proof.NoteID {
		return
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer func() { _ = opened.Close() }()
	if cur, lErr := editorLiveRevision(opened, proof.Path, WriterEditorEditProposal{ObjectID: proof.NoteID}); lErr != nil || cur != proof.ContentDigest {
		return
	} else if event, found, fErr := records.NewService(root).FindEventByIdempotency(ctx, row.OperationID); fErr != nil || !found || !matchesEditorRecord(event, row.OperationID, row.RequestDigest, proof) {
		return empty, fErr
	} else {
		receipt, _ := json.Marshal(map[string]string{"operation_id": row.OperationID, "snapshot": row.ReceiptRef, "record_event_id": event.EventID})
		return operation.ReconcileEvidence{Applied: true, ProofRef: "record:" + event.EventID, ReceiptRef: row.ReceiptRef, Result: row.ResultJSON, Receipt: receipt, ResourceRef: "pinax://note/" + proof.NoteID, RevisionAfter: proof.ContentDigest}, nil
	}
}
func (s *Service) Browse(_ context.Context, req BrowseRequest) (domain.Projection, error) {
	return rwVault("browse", req.VaultPath, false, func(root string) (domain.Projection, error) {
		notes, requested := rwVal(scanNotes(root)), strings.Trim(strings.TrimSpace(strings.ReplaceAll(req.Path, "\\", "/")), "/")
		requested = rwPick(requested == ".", "", requested)
		dirNotes, dirs := map[string][]domain.Note{}, map[string]bool{"": true}
		for _, note := range ordinaryNotes(notes) {
			dir := filepath.ToSlash(filepath.Dir(filepath.ToSlash(note.Path)))
			dir = rwPick(dir == "." || dir == "/", "", dir)
			dirs[dir], dirNotes[dir] = true, append(dirNotes[dir], note)
		}
		if !dirs[requested] {
			top := slices.DeleteFunc(slices.Sorted(maps.Keys(dirs)), func(d string) bool { return d == "" })
			return cmdErrProj("browse", "browse_path_not_found", "browse path has no notes: "+requested, "Available folders: "+rwPick(len(top) > 0, strings.Join(top[:min(len(top), 8)], ", "), "(none)"))
		}
		layer, now := dirNotes[requested], s.currentTimeUTC()
		items := make([]BrowseItem, len(layer))
		for i, n := range layer {
			items[i] = BrowseItem{n.Title, n.Path, n.Kind, n.UpdatedAt, domain.TrustTierOf(n.Trust), domain.FreshnessOf(n.Trust, now), boundedSnippet(firstNonEmpty(n.Frontmatter["description"], n.Frontmatter["summary"]))}
		}
		slices.SortStableFunc(items, func(a, b BrowseItem) int {
			return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(a.Path, b.Path))
		})
		counts, prefix := map[string]int{}, rwPick(requested != "", requested+"/", "")
		for dir, ns := range dirNotes {
			if dir != "" && strings.HasPrefix(dir+"/", prefix) && dir+"/" != prefix {
				child, _, _ := strings.Cut(strings.TrimPrefix(dir, prefix), "/")
				counts[prefix+child] += len(ns)
			}
		}
		folders := make([]BrowseSubfolder, 0, len(counts))
		for _, p := range slices.Sorted(maps.Keys(counts)) {
			folders = append(folders, BrowseSubfolder{p, counts[p]})
		}
		var actions []domain.Action
		if len(folders) > 0 {
			actions = append(actions, act("open_folder", fmt.Sprintf("pinax browse %s --vault %s", shellQuote(folders[0].Path), shellQuote(root))))
		}
		if len(items) > 0 {
			actions = append(actions, act("show", fmt.Sprintf("pinax search show %s --vault %s", shellQuote(items[0].Path), shellQuote(root))))
		}
		p, _ := projWith("browse", "Directory view composed.", BrowseResult{requested, len(layer), folders, items}, nil, actions, "notes", intFact(len(layer)), "subfolders", intFact(len(folders)), "writes", "false", "index_writes", "false", "lazy_index", req.LazyIndex)
		p.Facts["path"] = requested
		return p, nil
	})
}
func (s *Service) SearchShow(_ context.Context, req SearchShowRequest) (domain.Projection, error) {
	return rwVault("search.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		notes := ordinaryNotes(rwVal(scanNotes(root)))
		note := rwVal(resolveNoteRef(notes, req.NoteRef))
		outgoing, incoming := BuildEnhancedLinkGraph(notes)
		noteByPath := make(map[string]domain.Note, len(notes))
		for _, c := range notes {
			noteByPath[c.Path] = c
		}
		result := SearchShowResult{note.Title, note.Path, note.ID, note.Kind, note.Status, note.UpdatedAt, note.Tags, SearchShowTrust{Tier: domain.TrustTierOf(note.Trust)}, domain.FreshnessOf(note.Trust, s.currentTimeUTC()), searchShowSnippet(note), SearchShowLinks{}, searchShowNeighbors(notes, note)}
		if note.Trust != nil {
			result.Trust.GeneratedBy, result.Trust.GeneratedAt, result.Trust.VerifiedCount, result.Trust.VerifiedAtLatest, result.Trust.StaleAfter = note.Trust.Generated.By, note.Trust.Generated.At, len(note.Trust.Verified), note.Trust.LatestVerifiedAt(), note.Trust.StaleAfter
			if ev, ok := note.Trust.LatestHumanVerified(); ok {
				result.Trust.LatestHumanBy, result.Trust.LatestHumanAt = ev.By, ev.At
			}
		}
		for _, l := range outgoing[note.Path] {
			if result.Links.Outgoing++; len(result.Links.OutgoingRefs) < searchShowRefLimit {
				t, ok := noteByPath[l.TargetPath]
				result.Links.OutgoingRefs = append(result.Links.OutgoingRefs, rwPick(ok, SearchShowRef{t.Path, t.Title, t.Status}, SearchShowRef{l.TargetPath, l.TargetTitle, strings.TrimSpace(string(l.Status))}))
			}
		}
		for _, l := range incoming[note.Path] {
			if result.Links.Incoming++; len(result.Links.IncomingRefs) < searchShowRefLimit {
				if src, ok := noteByPath[l.SourcePath]; ok {
					result.Links.IncomingRefs = append(result.Links.IncomingRefs, SearchShowRef{src.Path, src.Title, src.Status})
				}
			}
		}
		qRef, qRoot := shellQuote(stableNoteRef(note)), shellQuote(root)
		actions := acts("read", fmt.Sprintf("pinax note show %s --vault %s", qRef, qRoot), "backlinks", fmt.Sprintf("pinax note backlinks %s --vault %s", qRef, qRoot), "preview", fmt.Sprintf("pinax note preview %s --vault %s", qRef, qRoot), "open", fmt.Sprintf("pinax note open %s --vault %s", qRef, qRoot))
		if result.Fresh == domain.FreshnessStale {
			actions = append(actions, act("verify", fmt.Sprintf("pinax note verify %s --vault %s", shellQuote(note.Path), qRoot)))
		}
		p, _ := projWith("search.show", "Search result detail card composed.", result, []string{note.Path}, actions, "path", note.Path, "trust", result.Trust.Tier, "fresh", result.Fresh, "links_out", intFact(result.Links.Outgoing), "links_in", intFact(result.Links.Incoming), "neighbors", intFact(len(result.Neighbors)), "writes", "false")
		p.Facts["note_id"] = note.ID
		return p, nil
	})
}
func searchShowSnippet(note domain.Note) string {
	return boundedSnippet(firstNonEmpty(note.Frontmatter["description"], note.Frontmatter["summary"], searchops.FirstSnippet(note.Body, "")))
}
func boundedSnippet(value string) string {
	value = strings.TrimSpace(strings.ReplaceAll(value, "\n", " "))
	if len(value) <= 200 {
		return value
	}
	end := 200
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}
func stableNoteRef(note domain.Note) string { return cmp.Or(note.ID, note.Path) }
func searchShowNeighbors(notes []domain.Note, note domain.Note) []SearchShowRef {
	tags := map[string]bool{}
	for _, t := range note.Tags {
		tags[strings.TrimSpace(t)] = true
	}
	if len(tags) == 0 {
		return nil
	}
	neighbors := make([]SearchShowRef, 0)
	for _, c := range notes {
		if c.Path != note.Path && slices.ContainsFunc(c.Tags, func(t string) bool { return tags[strings.TrimSpace(t)] }) {
			if neighbors = append(neighbors, SearchShowRef{c.Path, c.Title, c.Status}); len(neighbors) >= searchShowRefLimit {
				break
			}
		}
	}
	slices.SortFunc(neighbors, func(a, b SearchShowRef) int { return cmp.Compare(a.Path, b.Path) })
	return neighbors
}
func (s *Service) PreviewIndexPage(ctx context.Context, req IndexPageRequest) (domain.Projection, error) {
	return rwVault("index.page.preview", req.VaultPath, false, func(_ string) (domain.Projection, error) {
		r := rwVal(s.prepareIndexPage(ctx, req, false))
		return okProj("index.page.preview", "Index page preview generated.", map[string]any{"path": r.Path, "body": r.Body, "managed_blocks": r.ManagedBlocks}, "path", r.Path, "template", r.Template, "name", r.Name, "managed_blocks", intFact(len(r.ManagedBlocks)), "query_count", intFact(r.QueryCount), "writes", "false")
	})
}
func (s *Service) CreateIndexPage(ctx context.Context, req IndexPageRequest) (domain.Projection, error) {
	return s.writeIndexPage(ctx, req, "index.page.create", false)
}
func (s *Service) RefreshIndexPage(ctx context.Context, req IndexPageRequest) (domain.Projection, error) {
	return s.writeIndexPage(ctx, req, "index.page.refresh", true)
}
func (s *Service) writeIndexPage(ctx context.Context, req IndexPageRequest, cmd string, refresh bool) (domain.Projection, error) {
	return rwVault(cmd, req.VaultPath, true, func(_ string) (domain.Projection, error) {
		r := rwVal(s.prepareIndexPage(ctx, req, true))
		path, created, summary, writes := rwVal(safeJoin(r.Root, r.Path)), false, rwPick(refresh, "Index page managed block refreshed.", "Index page created."), "true"
		if refresh {
			body := string(rwVal(os.ReadFile(path)))
			for _, block := range r.ManagedBlocks {
				var bErr error
				if body, bErr = templateengine.ReplaceManagedBlock(body, block.Name, r.Body[block.ContentStart:block.ContentEnd]); bErr != nil {
					rwOK(templateEngineCommandError(bErr))
				}
			}
			rwOK(os.WriteFile(path, []byte(body), 0o644))
		} else if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
			rwOK(os.MkdirAll(filepath.Dir(path), 0o755))
			rwOK(os.WriteFile(path, []byte(buildNoteContentWithStatus(r.Title, r.Path, "", "index", "index", []string{"index"}, "system", time.Now().UTC().Format(time.RFC3339), r.Body)), 0o644))
			created = true
		} else {
			rwOK(statErr)
		}
		rwOK(refreshIndex(r.Root))
		ev, extra := map[string]string{"path": r.Path, "template": r.Template}, ""
		if !refresh {
			writes, ev["created"], extra = boolFact(created), boolFact(created), boolFact(created)
		}
		appendEventWarned(r.Root, cmd, "success", ev)
		return projWith(cmd, summary, nil, []string{r.Path, ".pinax/index.sqlite"}, nil, "path", r.Path, "template", r.Template, "name", r.Name, "managed_blocks", intFact(len(r.ManagedBlocks)), "query_count", intFact(r.QueryCount), "writes", writes, "created", extra)
	})
}
func (s *Service) prepareIndexPage(ctx context.Context, req IndexPageRequest, ensureAssets bool) (r indexPageRender, err error) {
	defer rwCatch(&err)
	root := rwVal(cleanVaultPath(req.VaultPath))
	if ensureAssets {
		rwOK(ensureVaultAssets(root))
	}
	name := trimmedOr(req.Name, "home")
	rwGuard(!strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\") && !strings.ContainsFunc(name, func(ch rune) bool {
		return !unicode.IsLetter(ch) && !unicode.IsNumber(ch) && ch != '-' && ch != '_' && ch != '.'
	}), "invalid_index_page_name", "Index page name must be one safe name", "For example, home or project-board")
	tplName := trimmedOr(req.Template, "index."+name)
	doc, dErr := templateengine.ParseDocument(tplName, rwVal(loadTemplate(root, tplName)))
	if dErr != nil {
		return r, templateEngineCommandError(dErr)
	}
	queries, now := rwVal(s.executeTemplateQueries(ctx, root, doc.Metadata.Queries, true)), time.Now().UTC()
	title := rwPick(strings.TrimSpace(doc.Metadata.Title) == "" && name == "home", "Home Index", trimmedOr(doc.Metadata.Title, name+" Index"))
	rendered, rErr := templateengine.New().Render(doc, templateengine.Context{Title: title, Date: now.Format("2006-01-02"), DateTime: now.Format(time.RFC3339), Vars: map[string]string{"name": name}, Queries: queries})
	if rErr != nil {
		return r, templateEngineCommandError(rErr)
	}
	blocks, bErr := templateengine.InspectManagedBlocks(rendered.Body)
	if bErr != nil {
		return r, templateEngineCommandError(bErr)
	}
	rel := filepath.ToSlash(filepath.Join("index", name+".md"))
	if pat := strings.TrimSpace(doc.Metadata.Output.PathPattern); pat != "" {
		for _, tok := range []string{"{{ .Name }}", "{{.Name}}", "{{ name }}", "{{name}}"} {
			pat = strings.ReplaceAll(pat, tok, name)
		}
		rel = filepath.ToSlash(pat)
	}
	_ = rwVal(safeJoin(root, rel))
	return indexPageRender{root, name, tplName, rel, title, rendered.Body, blocks, len(doc.Metadata.Queries)}, nil
}
func (s *Service) DatabaseSchemaInfer(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return rwVault("database.schema.infer", req.VaultPath, false, func(root string) (domain.Projection, error) {
		notes := ordinaryNotes(rwVal(scanNotes(root)))
		defs := noteindex.InferPropertyDefinitions(noteindex.ExtractPropertyRows(notes))
		return okProj("database.schema.infer", "Database property schema inferred.", map[string]any{"properties": defs}, "properties", intFact(len(defs)), "notes", intFact(len(notes)))
	})
}
func (s *Service) DatabaseSchemaSet(_ context.Context, req DatabaseSchemaRequest) (domain.Projection, error) {
	return rwVault("database.schema.set", req.VaultPath, false, func(root string) (domain.Projection, error) {
		_, reg, err := loadSchemaForVault(root)
		rwOK(err)
		name := rwVal(normalizePropertyKey(req.Name))
		rwGuard(name != "", "property_required", "database schema set requires a property name", "pinax database schema set status --type select --vault <vault>")
		rawType := strings.TrimSpace(req.Type)
		rwGuard(rawType != "", "property_type_required", "database schema set requires --type", "Use --type string|number|boolean|date|select|list|link")
		propType, ok := allowedDatabasePropertyTypes[rawType]
		rwGuard(ok, "property_type_unsupported", "Unsupported database property type", "Use text, number, checkbox, date, select, multi_select, url, email, person_text, relation, rollup, or formula")
		values := rwVal(normalizeTagsForWrite(req.Values))
		reg.Properties[name] = domain.PropertySchemaOverride{Type: propType, Values: values, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
		rwOK(writeJSONAsset(filepath.Join(root, ".pinax", "schema-overrides.json"), reg))
		v := validatePropertySchemaAgainstVault(root, name, propType, values)
		appendEventWarned(root, "database.schema.set", "success", map[string]string{"property": name, "type": string(propType)})
		return projWith("database.schema.set", "Database property schema saved.", map[string]any{"registry": reg, "property": reg.Properties[name], "validation": v}, []string{".pinax/schema-overrides.json"}, nil, "property", name, "type", string(propType), "validation_status", v.Status, "checked_values", intFact(v.CheckedValues), "invalid_values", intFact(v.InvalidValues), "warnings", intFact(len(v.Warnings)), "path", ".pinax/schema-overrides.json")
	})
}
func (s *Service) DatabaseSchemaList(_ context.Context, req VaultRequest) (domain.Projection, error) {
	_, reg, err := loadSchemaForVault(req.VaultPath)
	if err != nil {
		return errProj("database.schema.list", err)
	}
	props := make([]map[string]any, 0, len(reg.Properties))
	for _, name := range slices.Sorted(maps.Keys(reg.Properties)) {
		prop := reg.Properties[name]
		props = append(props, map[string]any{"name": name, "type": prop.Type, "values": prop.Values, "updated_at": prop.UpdatedAt})
	}
	return okProj("database.schema.list", "Database property schema listed.", map[string]any{"properties": props, "registry": reg}, "properties", intFact(len(props)), "schema_version", reg.SchemaVersion)
}
func (s *Service) DatabaseSchemaShow(_ context.Context, req DatabaseSchemaRequest) (domain.Projection, error) {
	return rwVault("database.schema.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		_, reg, err := loadSchemaForVault(root)
		rwOK(err)
		name := rwVal(normalizePropertyKey(req.Name))
		prop, ok := reg.Properties[name]
		rwGuard(ok, "property_schema_not_found", "Property schema override not found", "Run pinax database schema list --vault <vault>")
		v := validatePropertySchemaAgainstVault(root, name, prop.Type, prop.Values)
		p, _ := okProj("database.schema.show", "Database property schema read.", map[string]any{"property": prop, "validation": v}, "property", name, "type", string(prop.Type), "validation_status", v.Status, "checked_values", intFact(v.CheckedValues), "invalid_values", intFact(v.InvalidValues), "warnings", intFact(len(v.Warnings)), "schema_version", reg.SchemaVersion)
		p.Facts["values"] = strings.Join(prop.Values, ",")
		return p, nil
	})
}
func loadSchemaForVault(vaultPath string) (string, domain.PropertySchemaOverrideRegistry, error) {
	root, err := cleanVaultPath(vaultPath)
	if err != nil {
		return "", domain.PropertySchemaOverrideRegistry{}, err
	}
	reg := domain.PropertySchemaOverrideRegistry{SchemaVersion: domain.PropertySchemaOverridesVersion, Properties: map[string]domain.PropertySchemaOverride{}}
	if payload, rErr := os.ReadFile(filepath.Join(root, ".pinax", "schema-overrides.json")); rErr == nil {
		err = json.Unmarshal(payload, &reg)
	} else if !os.IsNotExist(rErr) {
		err = rErr
	}
	reg.SchemaVersion = cmp.Or(reg.SchemaVersion, domain.PropertySchemaOverridesVersion)
	if reg.Properties == nil {
		reg.Properties = map[string]domain.PropertySchemaOverride{}
	}
	return root, reg, err
}
func validatePropertySchemaAgainstVault(root, name string, typ domain.PropertyType, allowed []string) propertySchemaValidation {
	notes, err := scanNotes(root)
	if err != nil {
		return propertySchemaValidation{Status: "warnings", Warnings: []string{"scan_failed"}}
	}
	v := propertySchemaValidation{Status: "ok"}
	for _, row := range noteindex.ExtractPropertyRows(ordinaryNotes(notes)) {
		s := strings.TrimSpace(row.Values[name].String())
		if s == "" {
			continue
		}
		v.CheckedValues++
		ok := true
		switch typ {
		case domain.PropertyTypeNumber:
			_, e := strconv.ParseFloat(s, 64)
			ok = e == nil
		case domain.PropertyTypeCheckbox, domain.PropertyTypeBoolean:
			_, e := strconv.ParseBool(strings.ToLower(s))
			ok = e == nil
		case domain.PropertyTypeDate:
			_, e := searchops.ParseUserDate(s)
			ok = e == nil
		case domain.PropertyTypeSelect:
			ok = len(allowed) == 0 || slices.Contains(allowed, s)
		case domain.PropertyTypeMultiSelect, domain.PropertyTypeList:
			ok = len(allowed) == 0 || !slices.ContainsFunc(strings.Split(s, ","), func(p string) bool {
				item := strings.TrimSpace(p)
				return item != "" && !slices.Contains(allowed, item)
			})
		case domain.PropertyTypeURL:
			u, e := url.Parse(s)
			ok = e == nil && u.Scheme != "" && u.Host != ""
		case domain.PropertyTypeEmail:
			_, e := mail.ParseAddress(s)
			ok = e == nil
		}
		if !ok {
			v.InvalidValues++
		}
	}
	if v.InvalidValues > 0 {
		v.Status, v.Warnings = "warnings", []string{"property_value_type_mismatch"}
	}
	return v
}
func (s *Service) SaveDatabaseView(_ context.Context, req ViewRequest) (domain.Projection, error) {
	return rwVault("database.view.save", req.VaultPath, false, func(root string) (domain.Projection, error) {
		reg, lang, display := rwVal(loadSavedViews(root)), trimmedOr(req.Language, "sql"), trimmedOr(req.Display, trimmedOr(req.Kind, "table"))
		rwGuard(lang == "sql" || lang == "dataview", "view_language_unsupported", "database view language is unsupported", "Use --language sql or --language dataview")
		rwGuard(slices.Contains([]string{"table", "board", "list", "calendar"}, display), "database_view_display_unsupported", "Database view display is unsupported", "Use --display table|board|list|calendar")
		reg.SchemaVersion = "pinax.views.v3"
		name := strings.TrimSpace(req.Name)
		clean := strings.ReplaceAll(strings.ToLower(name), " ", "-")
		view := domain.SavedView{ID: rwPick(clean != "", "view_"+clean, "view"), Name: name, Kind: display, Language: lang, Query: strings.TrimSpace(req.Query), Columns: req.Columns, GroupBy: strings.TrimSpace(req.GroupBy), CalendarField: strings.TrimSpace(req.CalendarField), BoardColumn: strings.TrimSpace(req.BoardColumn), Display: map[string]string{"mode": display, "tab": name}, Limit: req.Limit, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
		upsertSavedView(&reg, view)
		rwOK(saveSavedViews(root, reg))
		return projWith("database.view.save", "Database view saved.", map[string]any{"view": view}, []string{".pinax/views.json"}, nil, "view", view.Name, "schema_version", reg.SchemaVersion, "language", view.Language, "display", view.Kind, "views", intFact(len(reg.Views)))
	})
}
func (s *Service) ShowDatabaseView(ctx context.Context, req ViewRequest) (domain.Projection, error) {
	return rwVault("database.view.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		view, ok := findSavedView(rwVal(loadSavedViews(root)), req.Name)
		rwGuard(ok, "view_not_found", "Saved view not found", "pinax database view list --vault <vault>")
		if strings.TrimSpace(view.Query) == "" {
			p, err := s.ShowView(ctx, req)
			p.Command = "database.view.show"
			return p, err
		}
		var p domain.Projection
		var err error
		if view.Language == "dataview" {
			p, err = s.DataviewRun(ctx, DataviewRequest{VaultPath: root, Query: view.Query, Limit: view.Limit, LazyIndex: true})
		} else {
			p, err = s.QueryRun(ctx, QueryRequest{VaultPath: root, SQL: view.Query, Limit: view.Limit, LazyIndex: true})
		}
		p.Command, p.Summary, p.Facts["view"], p.Data = "database.view.show", "Database view queried.", view.Name, map[string]any{"view": view, "result": p.Data}
		return p, err
	})
}
func (s *Service) RenderDatabaseView(ctx context.Context, req ViewRequest) (p domain.Projection, err error) {
	if root, cleanErr := cleanVaultPath(req.VaultPath); cleanErr == nil {
		rec := startMonitorRun(root, "database.view.render", map[string]string{"view": req.Name})
		defer func() { runID, ev := rec.Finish(p.Status, err); addMonitorProjectionFacts(&p, runID, ev) }()
	}
	if p, err = s.ShowDatabaseView(ctx, req); err != nil {
		p.Command = "database.view.render"
		return p, err
	}
	p.Command, p.Summary = "database.view.render", "Database view rendered."
	data, _ := p.Data.(map[string]any)
	view, _ := data["view"].(domain.SavedView)
	rd, _ := data["result"].(map[string]any)
	result, ok := rd["result"].(domain.TableResult)
	if nested, ok2 := rd["result"].(map[string]any); !ok && ok2 {
		result, ok = nested["result"].(domain.TableResult)
	}
	if !ok {
		return cmdErrProj("database.view.render", "database_view_result_unavailable", "Database view result is unavailable", "Run pinax database view show <name> --vault <vault> --json")
	}
	display := trimmedOr(view.Kind, "table")
	render, renderErr := buildDatabaseViewRender(view, result, display)
	if renderErr != nil {
		ep := domain.NewErrorProjection("database.view.render", renderErr)
		ep.Facts["view"], ep.Facts["display"] = view.Name, display
		ep.Actions = acts("edit_view", fmt.Sprintf("pinax database view save %s --display %s --calendar-field <date-property> --vault %s --json", shellQuote(view.Name), shellQuote(display), shellQuote(req.VaultPath)))
		return ep, renderErr
	}
	rowsStr := intFact(render.RowCount)
	setNonEmptyFacts(p.Facts, "view", view.Name, "display", display, "rows", rowsStr, "database.view", view.Name, "database.display", display, "database.rows", rowsStr, "database_tab.name", view.Name, "database_tab.view", view.Name, "database_tab.display", display)
	if render.Table != nil {
		p.Facts["columns"] = strings.Join(render.Table.Columns, ",")
	}
	if len(render.Board.Columns) > 0 {
		p.Facts["board_columns"], p.Facts["board_column"] = intFact(len(render.Board.Columns)), render.Board.GroupBy
	}
	if len(render.Calendar.Events) > 0 || render.Calendar.DateField != "" {
		p.Facts["calendar_events"], p.Facts["calendar_field"] = intFact(len(render.Calendar.Events)), render.Calendar.DateField
	}
	p.Data = map[string]any{"view": view, "render": render, "database_view": view, "database_tab": domain.DatabaseTab{Name: view.Name, View: view.Name, Display: display, Rows: render.RowCount, Render: render, Facts: p.Facts}}
	return p, nil
}
func databaseViewRowValue(row domain.DatabaseRow, name string) string {
	if v, ok := row.Values[name]; ok {
		return v.String()
	}
	return map[string]string{"title": row.Note.Title, "path": row.Note.Path, "status": row.Note.Status}[name]
}
func buildDatabaseViewRender(view domain.SavedView, result domain.TableResult, display string) (domain.DatabaseViewRender, *domain.CommandError) {
	render := domain.DatabaseViewRender{Display: display, RowCount: result.RowCount()}
	toItem := func(row domain.DatabaseRow) domain.DatabaseViewListItem {
		vals := map[string]string{}
		for name, v := range row.Values {
			vals[name] = v.String()
		}
		setNonEmptyFacts(vals, "title", row.Note.Title, "path", row.Note.Path, "status", row.Note.Status)
		return domain.DatabaseViewListItem{Title: trimmedOr(databaseViewRowValue(row, "title"), row.Note.Title), Path: row.Note.Path, Values: vals}
	}
	switch display {
	case "table":
		render.Table = &result
	case "list":
		render.List = make([]domain.DatabaseViewListItem, len(result.Rows))
		for i, row := range result.Rows {
			render.List[i] = toItem(row)
		}
	case "board":
		groupBy, groups := trimmedOr(firstBoardNonEmpty(view.BoardColumn, view.GroupBy), "status"), map[string][]domain.DatabaseViewListItem{}
		for _, row := range result.Rows {
			k := trimmedOr(databaseViewRowValue(row, groupBy), "empty")
			groups[k] = append(groups[k], toItem(row))
		}
		cols := make([]domain.DatabaseViewBoardColumn, 0, len(groups))
		for _, k := range slices.Sorted(maps.Keys(groups)) {
			cols = append(cols, domain.DatabaseViewBoardColumn{ID: k, Count: len(groups[k]), Items: groups[k]})
		}
		render.Board = domain.DatabaseViewBoardRender{GroupBy: groupBy, Columns: cols}
	case "calendar":
		dateField := strings.TrimSpace(view.CalendarField)
		if dateField == "" {
			return render, cmdErr("calendar_field_required", "Calendar database view requires a date property", "Save the view with --calendar-field <date-property>")
		}
		events := []domain.DatabaseViewCalendarEvent{}
		for _, row := range result.Rows {
			if d := databaseViewRowValue(row, dateField); d != "" {
				events = append(events, domain.DatabaseViewCalendarEvent{Date: d[:min(len(d), 10)], Title: trimmedOr(databaseViewRowValue(row, "title"), row.Note.Title), Path: row.Note.Path, Status: databaseViewRowValue(row, "status")})
			}
		}
		slices.SortFunc(events, func(a, b domain.DatabaseViewCalendarEvent) int {
			return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(a.Title, b.Title))
		})
		render.Calendar = domain.DatabaseViewCalendarRender{DateField: dateField, Events: events}
	default:
		return render, cmdErr("database_view_display_unsupported", "Database view display is unsupported", "Use table, board, list, or calendar")
	}
	return render, nil
}
func (s *Service) QueryRun(ctx context.Context, req QueryRequest) (domain.Projection, error) {
	return s.runParsedQuery(ctx, "query.run", "Query executed.", "query.parse", req.VaultPath, req.SQL, req.LazyIndex, req.Limit, req.Sort, req.Cursor, searchops.ParseSQL)
}
func (s *Service) DataviewRun(ctx context.Context, req DataviewRequest) (domain.Projection, error) {
	return s.runParsedQuery(ctx, "dataview.run", "Dataview query executed.", "dataview.parse", req.VaultPath, req.Query, req.LazyIndex, req.Limit, req.Sort, req.Cursor, searchops.ParseDataview)
}
func (s *Service) runParsedQuery(ctx context.Context, command, summary, parseStep, vaultPath, source string, lazyIndex bool, limit int, sortMode, cursor string, parse func(string) (domain.QueryAST, error)) (domain.Projection, error) {
	return rwVault(command, vaultPath, false, func(root string) (p domain.Projection, err error) {
		facts := monitorQueryFacts("source", source)
		facts["lazy_index"], facts["limit"] = boolFact(lazyIndex), intFact(limit)
		rec := startMonitorRun(root, command, facts)
		defer func() {
			r := recover()
			if te, ok := r.(rwTryErr); ok {
				err = te.err
			}
			runID, ev := rec.Finish(p.Status, err)
			addMonitorProjectionFacts(&p, runID, ev)
			if r != nil {
				panic(r)
			}
		}()
		step := func(name string, attrs map[string]string, fn func() error) {
			end := rec.BeginStep(name, attrs)
			e := fn()
			end(e)
			rwOK(e)
		}
		var ast domain.QueryAST
		var notes []domain.Note
		var status noteindex.Status
		step(parseStep, nil, func() (e error) { ast, e = parse(source); return })
		step("notes.scan", nil, func() (e error) { notes, e = scanNotes(root); return })
		notes = ordinaryNotes(notes)
		step("index.inspect", nil, func() error { status, _ = noteindex.Inspect(root, notes); return nil })
		indexLoaded := ""
		if status.Status != "fresh" {
			rwGuard(lazyIndex, rwPick(status.Status == "missing", "index_required", "property_index_stale"), rwPick(status.Status == "missing", "Query requires building the local index first", "Query index is not fresh"), "Run pinax index rebuild --vault "+shellQuote(root)+", or add --lazy-index explicitly")
			rwOK(ctx.Err())
			step("index.lazy_rebuild", map[string]string{"index_status": status.Status}, func() error { _, e := noteindex.Rebuild(root, notes); return e })
			step("index.inspect_after_lazy_rebuild", nil, func() error { status, _ = noteindex.Inspect(root, notes); return nil })
			indexLoaded = "lazy_rebuild"
		}
		end := rec.BeginStep("query.execute", map[string]string{"source": string(ast.Source)})
		result := searchops.ExecuteQuery(notes, ast, searchops.QueryRequest{Limit: limit, Sort: sortMode, Cursor: cursor})
		end(nil)
		p, _ = okProj(command, summary, map[string]any{"result": result, "ast": ast, "warnings": []string{}}, "engine", "planner", "index_status", status.Status, "rows", intFact(result.RowCount()), "returned", intFact(result.RowCount()), "limit", intFact(result.Page.Limit), "has_more", boolFact(result.Page.HasMore), "next_cursor", result.Page.NextCursor, "index_loaded", indexLoaded)
		p.Facts["columns"] = strings.Join(result.Columns, ",")
		return p, nil
	})
}
func (s *Service) QueryExplain(_ context.Context, req QueryRequest) (domain.Projection, error) {
	return explainParsedQuery("query.explain", "Query plan parsed.", req.SQL, searchops.ParseSQL)
}
func (s *Service) DataviewExplain(_ context.Context, req DataviewRequest) (domain.Projection, error) {
	return explainParsedQuery("dataview.explain", "Dataview query plan parsed.", req.Query, searchops.ParseDataview)
}
func explainParsedQuery(command, summary, source string, parse func(string) (domain.QueryAST, error)) (domain.Projection, error) {
	ast, err := parse(source)
	if err != nil {
		return errProj(command, err)
	}
	p, _ := okProj(command, summary, map[string]any{"ast": ast, "warnings": []string{}}, "source", string(ast.Source), "filters", intFact(len(ast.Filters)), "sorts", intFact(len(ast.Sorts)), "groups", intFact(len(ast.Groups)), "limit", intFact(ast.Limit))
	p.Facts["columns"] = searchops.QuerySelectColumns(ast.Select)
	return p, nil
}
func BuildEnhancedLinkGraph(notes []domain.Note) (map[string][]domain.NoteLink, map[string][]domain.NoteLink) {
	return notelinks.BuildGraph(notes)
}
func loadLinkGraph(vaultPath string) (root string, notes []domain.Note, out, in map[string][]domain.NoteLink, engine, idxStatus string, err error) {
	defer rwCatch(&err)
	root = rwVal(cleanVaultPath(vaultPath))
	notes = rwVal(scanNotes(root))
	out, in = BuildEnhancedLinkGraph(notes)
	engine, idxStatus = "scan", "missing"
	if _, statErr := os.Stat(filepath.Join(root, ".pinax", "index.sqlite")); statErr == nil {
		if r, lErr := noteindex.Lookup(root, noteindex.LookupRequest{}); lErr == nil && r.Status.Status == "fresh" {
			engine, idxStatus = "index", "fresh"
		} else {
			idxStatus = "stale"
		}
	}
	return
}
func (s *Service) QueryOutgoingLinks(ctx context.Context, req NoteLinkGraphRequest) (domain.Projection, error) {
	return rwVault("note.links", req.VaultPath, false, func(_ string) (domain.Projection, error) {
		k, st := strings.TrimSpace(req.Kind), strings.TrimSpace(req.Status)
		rwGuard(k == "" || k == "wiki" || k == "markdown", "invalid_link_kind", "Link kind must be wiki or markdown", "Use --kind wiki or --kind markdown")
		rwGuard(st == "" || domain.IsValidLinkStatus(st), "invalid_link_status", "Link status is not supported", "Use --status resolved, broken, ambiguous, external, or ignored")
		root, notes, outgoing, _, engine, indexStatus, err := loadLinkGraph(req.VaultPath)
		rwOK(err)
		filter := func(src []domain.NoteLink) []domain.NoteLink {
			return slices.DeleteFunc(slices.Clone(src), func(l domain.NoteLink) bool {
				return (req.BrokenOnly && l.Status != string(domain.LinkStatusBroken) && !l.Broken) || (req.Status != "" && l.Status != req.Status && !(req.Status == "broken" && l.Broken && l.Status == "")) || (req.Status == "" && !req.IncludeIgnored && (l.Status == string(domain.LinkStatusIgnored) || l.Status == string(domain.LinkStatusExternal))) || (req.Kind != "" && l.Kind != req.Kind)
			})
		}
		var links []domain.NoteLink
		var note domain.Note
		if req.All {
			links = make([]domain.NoteLink, 0)
			for _, n := range notes {
				links = append(links, filter(outgoing[n.Path])...)
			}
			notelinks.SortNoteLinks(links)
		} else {
			note = rwVal(s.ResolveNote(ctx, ShowNoteRequest{VaultPath: root, NoteRef: req.NoteRef}))
			links = filter(outgoing[note.Path])
		}
		if req.Limit > 0 && len(links) > req.Limit {
			links = links[:req.Limit]
		}
		broken, ambig := countLinksWithStatus(links, "broken"), countLinksWithStatus(links, "ambiguous")
		data := rwPick(req.All, map[string]any{"links": links}, map[string]any{"note": noteGraphNoteSummary(note), "links": links})
		p, _ := okProj("note.links", rwPick(req.All, "Vault note links listed.", "Note links listed."), data, "links", intFact(len(links)), "resolved", intFact(countLinksWithStatus(links, "resolved")), "broken", intFact(broken), "ambiguous", intFact(ambig), "engine", engine, "index_status", indexStatus, "kind", req.Kind, "status_filter", req.Status)
		if req.All {
			p.Facts["all"], p.Facts["notes"] = "true", intFact(len(notes))
		} else {
			p.Facts["path"], p.Facts["note_id"] = note.Path, note.ID
		}
		addLinkCompatibilityFacts(p.Facts)
		if broken > 0 || ambig > 0 {
			qRoot := shellQuote(root)
			p.Status, p.Actions = "partial", acts("repair_plan", "pinax repair plan --vault "+qRoot, "wiki_ambiguous", "pinax note links --all --kind wiki --status ambiguous --vault "+qRoot+" --json", "wiki_broken", "pinax note links --all --kind wiki --status broken --vault "+qRoot+" --json")
		}
		return p, nil
	})
}
func (s *Service) QueryBacklinks(ctx context.Context, req NoteBacklinkGraphRequest) (domain.Projection, error) {
	return rwVault("note.backlinks", req.VaultPath, false, func(_ string) (domain.Projection, error) {
		root, notes, _, incoming, engine, indexStatus, err := loadLinkGraph(req.VaultPath)
		rwOK(err)
		note := rwVal(s.ResolveNote(ctx, ShowNoteRequest{VaultPath: root, NoteRef: req.NoteRef}))
		backlinks := incoming[note.Path]
		if engine == "index" && strings.TrimSpace(note.ID) != "" {
			if rows, idxErr := noteindex.LinksByTargetObjectID(root, note.ID); idxErr == nil {
				byID := make(map[string]string, len(notes))
				for _, n := range notes {
					byID[n.ID] = n.Title
				}
				backlinks = make([]domain.NoteLink, len(rows))
				for i, r := range rows {
					backlinks[i] = domain.NoteLink{SourceObjectID: r.SourceObjectID, TargetObjectID: r.TargetObjectID, SourceNoteID: r.SourceNoteID, TargetNoteID: r.TargetNoteID, SourcePath: r.NotePath, SourceTitle: byID[r.SourceObjectID], Target: r.Target, TargetPath: r.TargetPath, TargetTitle: r.TargetTitle, TargetRaw: r.TargetRaw, TargetAlias: r.TargetAlias, TargetHeading: r.TargetHeading, Kind: r.Kind, Broken: r.Broken, Status: r.Status, Line: r.Line, Evidence: r.Evidence}
				}
				notelinks.SortNoteLinks(backlinks)
			}
		}
		if !req.IncludeBroken {
			backlinks = slices.DeleteFunc(slices.Clone(backlinks), func(l domain.NoteLink) bool { return l.Status == "broken" || l.Broken })
		}
		if req.Limit > 0 && len(backlinks) > req.Limit {
			backlinks = backlinks[:req.Limit]
		}
		p, _ := okProj("note.backlinks", "Note backlinks listed.", map[string]any{"note": noteGraphNoteSummary(note), "backlinks": backlinks}, "path", note.Path, "backlinks", intFact(len(backlinks)), "unresolved", intFact(countLinksWithStatus(backlinks, "broken")), "engine", engine, "index_status", indexStatus)
		p.Facts["note_id"] = note.ID
		addLinkCompatibilityFacts(p.Facts)
		return p, nil
	})
}
func (s *Service) QueryOrphans(_ context.Context, req NoteOrphansRequest) (domain.Projection, error) {
	_, notes, outgoing, incoming, engine, indexStatus, err := loadLinkGraph(req.VaultPath)
	if err != nil {
		return errProj("note.orphans", err)
	}
	mode, summaries := trimmedOr(req.Mode, "full"), make([]domain.Note, 0)
	for _, n := range notes {
		outC, inC := len(outgoing[n.Path]), len(incoming[n.Path])
		if (req.ExcludeKind == "" || n.Kind != req.ExcludeKind) && ((mode == "no-incoming" && inC == 0) || (mode == "no-outgoing" && outC == 0) || (mode != "no-incoming" && mode != "no-outgoing" && outC == 0 && inC == 0)) {
			summaries = append(summaries, noteGraphNoteSummary(n))
		}
	}
	return okProj("note.orphans", "Orphan notes listed.", map[string]any{"orphans": summaries}, "notes", intFact(len(notes)), "orphans", intFact(len(summaries)), "mode", mode, "engine", engine, "index_status", indexStatus)
}
func (s *Service) GraphSummary(_ context.Context, vaultPath string) (domain.NoteGraphProjection, error) {
	root, notes, outgoing, incoming, engine, indexStatus, err := loadLinkGraph(vaultPath)
	if err != nil {
		return domain.NoteGraphProjection{}, err
	}
	sum := domain.NoteGraphProjection{Engine: engine, IndexStatus: indexStatus, TotalNotes: len(notes), Facts: map[string]string{"vault": root}}
	for _, links := range outgoing {
		sum.TotalLinks += len(links)
		sum.Resolved += countLinksWithStatus(links, string(domain.LinkStatusResolved))
		sum.Broken += countLinksWithStatus(links, string(domain.LinkStatusBroken))
		sum.Ambiguous += countLinksWithStatus(links, string(domain.LinkStatusAmbiguous))
		sum.Ignored += countLinksWithStatus(links, string(domain.LinkStatusIgnored)) + countLinksWithStatus(links, string(domain.LinkStatusExternal))
	}
	for _, n := range notes {
		if len(outgoing[n.Path]) == 0 && len(incoming[n.Path]) == 0 {
			sum.Orphans++
		}
	}
	addLinkCompatibilityFacts(sum.Facts)
	if sum.Broken > 0 || sum.Ambiguous > 0 {
		sum.NextActions = acts("rebuild_index", fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(root)))
	}
	return sum, nil
}
func addLinkCompatibilityFacts(facts map[string]string) {
	for _, k := range []string{"compat.wikilink", "compat.alias", "compat.heading", "compat.markdown_relative", "compat.backlink", "compat.graph"} {
		facts[k] = "supported"
	}
	facts["compat.ambiguous_repair"], facts["repair_mode"] = "manual_review", "plan_only"
}
func noteGraphNoteSummary(n domain.Note) domain.Note {
	return domain.Note{ID: n.ID, Title: n.Title, Path: n.Path, Tags: n.Tags, Project: n.Project, Folder: n.Folder, Kind: n.Kind, Status: n.Status, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt}
}
func countLinksWithStatus(links []domain.NoteLink, status string) (n int) {
	for _, l := range links {
		if l.Status == status || (l.Status == "" && ((status == "broken" && l.Broken) || (status == "resolved" && !l.Broken))) {
			n++
		}
	}
	return
}
