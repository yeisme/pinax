package pinaxclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

const (
	ReaderSourceSchemaV1Alpha1        = catalogschema.ReaderSourceV1Alpha1
	ReaderDocumentSchemaV1Alpha1      = catalogschema.ReaderDocumentV1Alpha1
	ReaderNoteListSchemaV1Alpha1      = catalogschema.ReaderNoteListV1Alpha1
	ReaderSearchResultsSchemaV1Alpha1 = catalogschema.ReaderSearchResultsV1Alpha1
	ReaderLinkPageSchemaV1Alpha1      = catalogschema.ReaderLinkPageV1Alpha1
	ReaderAssetRefSchemaV1Alpha1      = catalogschema.ReaderAssetRefV1Alpha1
	ReaderSourceExportSchemaV1Alpha1  = catalogschema.ReaderSourceExportV1Alpha1
	ReaderTagsSchemaV1Alpha1          = catalogschema.ReaderTagsV1Alpha1
	ReaderGraphSchemaV1Alpha1         = catalogschema.ReaderGraphV1Alpha1
	ReaderDailySchemaV1Alpha1         = catalogschema.ReaderDailyV1Alpha1
)

type ReaderLimits struct {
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

type ReaderIndexState struct {
	Status     string `json:"status"`
	Watermark  string `json:"watermark"`
	Generation int64  `json:"generation"`
}

type ReaderSourceDescriptor struct {
	SchemaVersion string           `json:"schema_version"`
	SessionID     string           `json:"session_id"`
	BindingID     string           `json:"binding_id"`
	DisplayName   string           `json:"display_name"`
	Capabilities  []string         `json:"capabilities"`
	Limits        ReaderLimits     `json:"limits"`
	IndexState    ReaderIndexState `json:"index_state"`
	ObservedAt    string           `json:"observed_at"`
}

type ReaderNoteCard struct {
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

type ReaderNoteList struct {
	Items          []ReaderNoteCard `json:"items"`
	NextCursor     string           `json:"next_cursor,omitempty"`
	ObservedAt     string           `json:"observed_at"`
	IndexWatermark string           `json:"index_watermark"`
	IndexState     ReaderIndexState `json:"index_state"`
}

type ReaderSearchSnippet struct {
	ObjectID string `json:"object_id"`
	Snippet  string `json:"snippet"`
}

type ReaderSearchResults struct {
	Items          []ReaderNoteCard      `json:"items"`
	Snippets       []ReaderSearchSnippet `json:"snippets"`
	NextCursor     string                `json:"next_cursor,omitempty"`
	ObservedAt     string                `json:"observed_at"`
	IndexWatermark string                `json:"index_watermark"`
	IndexState     ReaderIndexState      `json:"index_state"`
}

type ReaderOutlineEntry struct {
	PositionRatio *float64 `json:"position_ratio,omitempty"`
	Anchor        string   `json:"anchor"`
	Title         string   `json:"title"`
	Level         int      `json:"level"`
}

type ReaderDocumentNode struct {
	SpanStart        *int                 `json:"span_start,omitempty"`
	SpanEnd          *int                 `json:"span_end,omitempty"`
	SpanHeaderIndex  *int                 `json:"span_header_index,omitempty"`
	Type             string               `json:"type"`
	InferredLanguage string               `json:"inferred_language,omitempty"`
	Anchor           string               `json:"anchor"`
	Text             string               `json:"text,omitempty"`
	Children         []ReaderDocumentNode `json:"children,omitempty"`
	Ref              string               `json:"ref,omitempty"`
	Language         string               `json:"language,omitempty"`
	Alt              string               `json:"alt,omitempty"`
	BlockAnchor      string               `json:"block_anchor,omitempty"`
	FragmentIndex    int                  `json:"fragment_index,omitempty"`
	LastFragment     bool                 `json:"last_fragment,omitempty"`
	OriginalType     string               `json:"original_type,omitempty"`
	Header           []string             `json:"header,omitempty"`
	Fence            string               `json:"fence,omitempty"`
	Payload          json.RawMessage      `json:"payload,omitempty"`
	ErrorCode        string               `json:"error_code,omitempty"`
	NextAction       string               `json:"next_action,omitempty"`
}

type ReaderDocumentWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type ReaderDocumentPage struct {
	Stats           *ReaderStats            `json:"stats,omitempty"`
	SchemaVersion   string                  `json:"schema_version"`
	ObjectID        string                  `json:"object_id"`
	Revision        string                  `json:"revision"`
	CurrentRevision string                  `json:"current_revision"`
	URI             string                  `json:"uri"`
	Nodes           []ReaderDocumentNode    `json:"nodes"`
	Outline         []ReaderOutlineEntry    `json:"outline"`
	OutlineCursor   string                  `json:"outline_cursor,omitempty"`
	NextCursor      string                  `json:"next_cursor,omitempty"`
	Complete        bool                    `json:"complete"`
	ContentBytes    int                     `json:"content_bytes"`
	ObservedAt      string                  `json:"observed_at"`
	Warnings        []ReaderDocumentWarning `json:"warnings,omitempty"`
}

type ReaderLinkItem struct {
	ObjectID string `json:"object_id"`
	Revision string `json:"revision,omitempty"`
	Anchor   string `json:"anchor,omitempty"`
}

type ReaderLinkPage struct {
	ObjectID           string           `json:"object_id"`
	Revision           string           `json:"revision"`
	Direction          string           `json:"direction"`
	Items              []ReaderLinkItem `json:"items"`
	NextCursor         string           `json:"next_cursor,omitempty"`
	RelationsWatermark string           `json:"relations_watermark"`
	ObservedAt         string           `json:"observed_at"`
}

type ReaderAssetRef struct {
	AssetRef     string `json:"asset_ref"`
	Mime         string `json:"mime"`
	SizeBytes    int64  `json:"size_bytes"`
	Digest       string `json:"digest"`
	Availability string `json:"availability"`
}

type ReaderSourceExportDescriptor struct {
	ObjectID     string `json:"object_id"`
	Revision     string `json:"revision"`
	MediaType    string `json:"media_type"`
	SizeBytes    int64  `json:"size_bytes"`
	Digest       string `json:"digest"`
	ContentRange string `json:"-"`
}

type ReaderStats struct {
	WordCount            int `json:"word_count"`
	CJKCharCount         int `json:"cjk_char_count"`
	LatinWordCount       int `json:"latin_word_count"`
	CharCount            int `json:"char_count"`
	CodeLineCount        int `json:"code_line_count"`
	EstimatedReadMinutes int `json:"estimated_read_minutes"`
}

type ReaderMeta struct {
	SchemaVersion string      `json:"schema_version"`
	ObjectID      string      `json:"object_id"`
	Revision      string      `json:"revision"`
	Title         string      `json:"title"`
	CreatedAt     string      `json:"created_at"`
	UpdatedAt     string      `json:"updated_at"`
	ProjectID     *string     `json:"project_id"`
	Tags          []string    `json:"tags"`
	OutgoingCount int         `json:"outgoing_count"`
	BacklinkCount int         `json:"backlink_count"`
	Stats         ReaderStats `json:"stats"`
}

type ReaderNavigationCoverage struct {
	PageComplete   bool `json:"page_complete"`
	CorpusComplete bool `json:"corpus_complete"`
}

type ReaderNavigationNote struct {
	ObjectID string `json:"object_id"`
	Revision string `json:"revision"`
	Title    string `json:"title"`
}

type ReaderTag struct {
	TagID           string `json:"tag_id"`
	Path            string `json:"path"`
	ParentID        string `json:"parent_id"`
	Virtual         bool   `json:"virtual"`
	DirectCount     int    `json:"direct_count"`
	DescendantCount int    `json:"descendant_count"`
}

type ReaderTagsPage struct {
	SchemaVersion string                   `json:"schema_version"`
	BindingID     string                   `json:"binding_id"`
	Items         []ReaderTag              `json:"items"`
	NextCursor    string                   `json:"next_cursor,omitempty"`
	Watermark     string                   `json:"watermark"`
	ObservedAt    string                   `json:"observed_at"`
	TotalTags     int                      `json:"total_tags"`
	Coverage      ReaderNavigationCoverage `json:"coverage"`
}

type ReaderGraphEdge struct {
	SourceID string `json:"source_id"`
	TargetID string `json:"target_id"`
}

type ReaderGraphPage struct {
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

type ReaderDaily struct {
	SchemaVersion string                `json:"schema_version"`
	BindingID     string                `json:"binding_id"`
	Date          string                `json:"date"`
	Timezone      string                `json:"timezone"`
	Status        string                `json:"status"`
	Note          *ReaderNavigationNote `json:"note"`
	Watermark     string                `json:"watermark"`
	ObservedAt    string                `json:"observed_at"`
}

type ReaderRichAnnotation struct {
	Anchor      string   `json:"anchor"`
	PageAnchors []string `json:"page_anchors"`
	Kind        string   `json:"kind"`
	Source      string   `json:"source,omitempty"`
	CalloutKind string   `json:"callout_kind,omitempty"`
	Title       string   `json:"title,omitempty"`
	Fold        string   `json:"fold,omitempty"`
}

type ReaderRichDocumentPage struct {
	SchemaVersion string                 `json:"schema_version"`
	Document      ReaderDocumentPage     `json:"document"`
	Annotations   []ReaderRichAnnotation `json:"annotations"`
}

type ReaderEmbedTarget struct {
	ObjectID string `json:"object_id"`
	Revision string `json:"revision"`
	Anchor   string `json:"anchor,omitempty"`
}

type ReaderEmbed struct {
	EmbedID       string             `json:"embed_id"`
	ParentEmbedID string             `json:"parent_embed_id"`
	SourceAnchor  string             `json:"source_anchor"`
	PageAnchors   []string           `json:"page_anchors"`
	Depth         int                `json:"depth"`
	Status        string             `json:"status"`
	Target        *ReaderEmbedTarget `json:"target,omitempty"`
}

type ReaderNodeOrigin struct {
	PageAnchor   string `json:"page_anchor"`
	EmbedID      string `json:"embed_id"`
	SourceAnchor string `json:"source_anchor"`
}

type ReaderComposedDocumentPage struct {
	SchemaVersion string                 `json:"schema_version"`
	RichDocument  ReaderRichDocumentPage `json:"rich_document"`
	Embeds        []ReaderEmbed          `json:"embeds"`
	Origins       []ReaderNodeOrigin     `json:"origins"`
}

type ReaderPageQuery struct {
	ProjectID, Status, Sort, Cursor string
	Tags                            []string
	Limit                           int
}

type ReaderDocumentRequest struct {
	NodeProfile, ObjectID, Revision, Cursor, Anchor, OutlineCursor string
}

type ReaderByteRange struct {
	Start, End int64
	Set        bool
}

type ReaderAssetContent struct {
	Descriptor   ReaderAssetRef
	Body         []byte
	ContentRange string
}

type ReaderGraphRequest struct {
	Mode, ObjectID, Revision, Cursor string
	Hops, Limit                      int
}

type ReaderDailyDocumentRequest struct {
	Date, Timezone string
	Document       ReaderDocumentRequest
}

type ReaderRecoveryHandle struct {
	OperationID, CapabilityID, BindingID, RequestDigest string
}

func (r ReaderByteRange) header() (string, error) {
	if !r.Set {
		return "", nil
	}
	if r.Start < 0 || r.End < r.Start {
		return "", fmt.Errorf("the byte range %d-%d is not a valid inclusive window", r.Start, r.End)
	}
	return fmt.Sprintf("bytes=%d-%d", r.Start, r.End), nil
}

func (c *Client) ReaderSource(ctx context.Context) (ReaderSourceDescriptor, error) {
	src, err := getField[ReaderSourceDescriptor](c, ctx, "/v1/reader/source", nil, "source")
	if err != nil {
		return ReaderSourceDescriptor{}, err
	}
	if src.SchemaVersion != ReaderSourceSchemaV1Alpha1 {
		return ReaderSourceDescriptor{}, newError(CodeUpstreamInvalidResponse, "Pinax reader source schema version is unsupported", nil)
	}
	return src, nil
}

func (c *Client) ReaderNotes(ctx context.Context, query ReaderPageQuery) (ReaderNoteList, error) {
	return getField[ReaderNoteList](c, ctx, "/v1/reader/notes", readerQueryValues(query), "notes")
}

func (c *Client) ReaderSearch(ctx context.Context, queryText string, query ReaderPageQuery) (ReaderSearchResults, error) {
	trimmed := strings.TrimSpace(queryText)
	if trimmed == "" || len([]rune(trimmed)) > catalogschema.ReaderQueryMaxChars {
		return ReaderSearchResults{}, newError(CodeRequestInvalid, "Pinax reader search query must be 1-512 characters after trimming", nil)
	}
	values := readerQueryValues(query)
	values.Set("q", trimmed)
	return getField[ReaderSearchResults](c, ctx, "/v1/reader/search", values, "search")
}

func (c *Client) ReaderDocument(ctx context.Context, req ReaderDocumentRequest) (ReaderDocumentPage, error) {
	if strings.TrimSpace(req.ObjectID) == "" || (req.Cursor != "" && req.Anchor != "") || (req.NodeProfile != "" && req.NodeProfile != "editor") {
		return ReaderDocumentPage{}, newError(CodeRequestInvalid, "Pinax reader document request is invalid", nil)
	}
	values := url.Values{}
	readerSetIfPresent(values, "node_profile", req.NodeProfile)
	readerSetIfPresent(values, "revision", req.Revision)
	readerSetIfPresent(values, "cursor", req.Cursor)
	readerSetIfPresent(values, "anchor", req.Anchor)
	readerSetIfPresent(values, "outline_cursor", req.OutlineCursor)
	doc, err := getField[ReaderDocumentPage](c, ctx, "/v1/reader/notes/"+url.PathEscape(req.ObjectID)+"/document", values, "document")
	if err != nil {
		return ReaderDocumentPage{}, err
	}
	if doc.SchemaVersion != ReaderDocumentSchemaV1Alpha1 {
		return ReaderDocumentPage{}, newError(CodeUpstreamInvalidResponse, "Pinax reader document schema version is unsupported", nil)
	}
	return doc, nil
}

func (c *Client) ReaderLinks(ctx context.Context, objectID, revision, direction string, query ReaderPageQuery) (ReaderLinkPage, error) {
	if strings.TrimSpace(objectID) == "" || strings.TrimSpace(revision) == "" {
		return ReaderLinkPage{}, newError(CodeRequestInvalid, "Pinax reader links require an object id and revision", nil)
	}
	values := readerQueryValues(query)
	values.Set("revision", revision)
	readerSetIfPresent(values, "direction", direction)
	return getField[ReaderLinkPage](c, ctx, "/v1/reader/notes/"+url.PathEscape(objectID)+"/links", values, "links")
}

func (c *Client) ReaderAsset(ctx context.Context, assetRef, noteID, noteRevision string) (ReaderAssetContent, error) {
	return c.ReaderAssetRange(ctx, assetRef, noteID, noteRevision, ReaderByteRange{})
}

func (c *Client) ReaderAssetRange(ctx context.Context, assetRef, noteID, noteRevision string, rng ReaderByteRange) (ReaderAssetContent, error) {
	if strings.TrimSpace(assetRef) == "" || strings.TrimSpace(noteID) == "" || strings.TrimSpace(noteRevision) == "" {
		return ReaderAssetContent{}, newError(CodeRequestInvalid, "Pinax reader asset requires asset ref, note id and note revision", nil)
	}
	body, ct, cr, total, digest, err := c.getReaderBytes(ctx, "/v1/reader/assets/"+url.PathEscape(assetRef)+"/content", url.Values{"note_id": {noteID}, "note_revision": {noteRevision}}, rng)
	if err != nil {
		return ReaderAssetContent{}, err
	}
	return ReaderAssetContent{
		Descriptor:   ReaderAssetRef{AssetRef: assetRef, Mime: ct, SizeBytes: total, Digest: digest, Availability: "available"},
		Body:         body,
		ContentRange: cr,
	}, nil
}

func (c *Client) ReaderSourceExport(ctx context.Context, objectID, revision string) (ReaderSourceExportDescriptor, []byte, error) {
	return c.ReaderSourceExportRange(ctx, objectID, revision, ReaderByteRange{})
}

func (c *Client) ReaderSourceExportRange(ctx context.Context, objectID, revision string, rng ReaderByteRange) (ReaderSourceExportDescriptor, []byte, error) {
	if strings.TrimSpace(objectID) == "" || strings.TrimSpace(revision) == "" {
		return ReaderSourceExportDescriptor{}, nil, newError(CodeRequestInvalid, "Pinax reader source export requires an object id and revision", nil)
	}
	body, ct, cr, total, digest, err := c.getReaderBytes(ctx, "/v1/reader/notes/"+url.PathEscape(objectID)+"/source", url.Values{"revision": {revision}}, rng)
	if err != nil {
		return ReaderSourceExportDescriptor{}, nil, err
	}
	return ReaderSourceExportDescriptor{ObjectID: objectID, Revision: revision, MediaType: ct, SizeBytes: total, Digest: digest, ContentRange: cr}, body, nil
}

func (c *Client) ReaderMeta(ctx context.Context, objectID, revision string) (ReaderMeta, error) {
	if !validObjectID(objectID) || (revision != "" && !validSHA256Digest(revision)) {
		return ReaderMeta{}, newError(CodeRequestInvalid, "Document metadata requires a valid note identity", nil)
	}
	q := url.Values{}
	readerSetIfPresent(q, "revision", revision)
	p, err := c.getReaderProjection(ctx, "/v1/reader/notes/"+url.PathEscape(objectID)+"/meta", q)
	if err != nil {
		return ReaderMeta{}, err
	}
	var raw struct {
		Meta map[string]any `json:"meta"`
	}
	var data struct {
		Meta ReaderMeta `json:"meta"`
	}
	if p.Command != "reader.meta" || json.Unmarshal(p.Data, &raw) != nil || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.ReaderMetaV1Alpha1, raw.Meta) != nil || json.Unmarshal(p.Data, &data) != nil || data.Meta.ObjectID != objectID || (revision != "" && data.Meta.Revision != revision) {
		return ReaderMeta{}, newError(CodeUpstreamInvalidResponse, "Document metadata has an invalid schema or identity", nil)
	}
	return data.Meta, nil
}

func (c *Client) ReaderTags(ctx context.Context, limit int, cursor string) (ReaderTagsPage, error) {
	var page ReaderTagsPage
	values := url.Values{}
	if limit != 0 {
		values.Set("limit", strconv.Itoa(limit))
	}
	readerSetIfPresent(values, "cursor", cursor)
	if err := c.getNavigation(ctx, "/v1/reader/tags", catalogschema.ReaderTagsRequestV1Alpha1, catalogschema.ReaderTagsV1Alpha1, values, &page); err != nil {
		return ReaderTagsPage{}, err
	}
	seen := map[string]bool{}
	for _, tag := range page.Items {
		if seen[tag.TagID] || tag.Virtual != (tag.DirectCount == 0) {
			return ReaderTagsPage{}, newError(CodeUpstreamInvalidResponse, "Tag page contains inconsistent identities or counts", nil)
		}
		seen[tag.TagID] = true
	}
	if page.Coverage.PageComplete != (page.NextCursor == "") || page.TotalTags < len(page.Items) {
		return ReaderTagsPage{}, newError(CodeUpstreamInvalidResponse, "Tag page coverage is inconsistent", nil)
	}
	return page, nil
}

func (c *Client) ReaderGraph(ctx context.Context, req ReaderGraphRequest) (ReaderGraphPage, error) {
	var page ReaderGraphPage
	if req.Mode == "source" && (req.ObjectID != "" || req.Revision != "" || req.Hops != 0) || req.Mode == "local" && (req.ObjectID == "" || req.Revision == "") {
		return page, newError(CodeRequestInvalid, "Graph center is required only in local mode", nil)
	}
	values := url.Values{"mode": {req.Mode}}
	readerSetIfPresent(values, "object_id", req.ObjectID)
	readerSetIfPresent(values, "revision", req.Revision)
	readerSetIfPresent(values, "cursor", req.Cursor)
	if req.Hops != 0 {
		values.Set("hops", strconv.Itoa(req.Hops))
	}
	if req.Limit != 0 {
		values.Set("limit", strconv.Itoa(req.Limit))
	}
	if err := c.getNavigation(ctx, "/v1/reader/graph", catalogschema.ReaderGraphRequestV1Alpha1, catalogschema.ReaderGraphV1Alpha1, values, &page); err != nil {
		return ReaderGraphPage{}, err
	}
	hops := req.Hops
	if req.Mode == "local" && hops == 0 {
		hops = 1
	}
	if page.Mode != req.Mode || page.ObjectID != req.ObjectID || page.Revision != req.Revision || page.Hops != hops || page.Coverage.PageComplete != (page.NextCursor == "") || page.TotalNodes < len(page.Nodes) || page.TotalEdges < len(page.Edges) {
		return ReaderGraphPage{}, newError(CodeUpstreamInvalidResponse, "Graph response identity or coverage did not match", nil)
	}
	seen := map[string]bool{}
	for _, n := range page.Nodes {
		if seen[n.ObjectID] {
			return ReaderGraphPage{}, newError(CodeUpstreamInvalidResponse, "Graph page repeats a node identity", nil)
		}
		seen[n.ObjectID] = true
	}
	edges := map[[2]string]bool{}
	for _, e := range page.Edges {
		k := [2]string{e.SourceID, e.TargetID}
		if !seen[e.SourceID] || !seen[e.TargetID] || edges[k] {
			return ReaderGraphPage{}, newError(CodeUpstreamInvalidResponse, "Graph page has a missing endpoint or duplicate edge", nil)
		}
		edges[k] = true
	}
	return page, nil
}

func (c *Client) ReaderDaily(ctx context.Context, date, timezone string) (ReaderDaily, error) {
	var page ReaderDaily
	if err := c.getNavigation(ctx, "/v1/reader/journals/daily", catalogschema.ReaderDailyRequestV1Alpha1, catalogschema.ReaderDailyV1Alpha1, url.Values{"date": {date}, "timezone": {timezone}}, &page); err != nil {
		return ReaderDaily{}, err
	}
	if page.Date != date || page.Timezone != timezone || (page.Status == "found") != (page.Note != nil) {
		return ReaderDaily{}, newError(CodeUpstreamInvalidResponse, "Daily lookup identity or state did not match", nil)
	}
	return page, nil
}

func (c *Client) ReaderDailyDocument(ctx context.Context, req ReaderDailyDocumentRequest) (ReaderDocumentPage, error) {
	var empty ReaderDocumentPage
	doc := req.Document
	if doc.Cursor != "" && doc.Anchor != "" {
		return empty, newError(CodeRequestInvalid, "Daily cursor and anchor are mutually exclusive", nil)
	}
	values := url.Values{"date": {req.Date}, "timezone": {req.Timezone}, "object_id": {doc.ObjectID}, "revision": {doc.Revision}}
	readerSetIfPresent(values, "cursor", doc.Cursor)
	readerSetIfPresent(values, "anchor", doc.Anchor)
	readerSetIfPresent(values, "outline_cursor", doc.OutlineCursor)
	if catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.ReaderDailyDocumentRequestV1Alpha1, valuesToMap(values)) != nil {
		return empty, newError(CodeRequestInvalid, "Daily document request violated its schema", nil)
	}
	p, err := c.getReaderProjection(ctx, "/v1/reader/journals/daily/document", values)
	if err != nil {
		return empty, err
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(p.Data, &data) != nil || len(data) != 1 {
		return empty, newError(CodeUpstreamInvalidResponse, "Daily document envelope is invalid", nil)
	}
	var raw any
	if json.Unmarshal(data["document"], &raw) != nil || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.ReaderDocumentV1Alpha1, raw) != nil {
		return empty, newError(CodeUpstreamInvalidResponse, "Daily document violated its schema", nil)
	}
	var page ReaderDocumentPage
	if json.Unmarshal(data["document"], &page) != nil || page.ObjectID != doc.ObjectID || page.Revision != doc.Revision || page.CurrentRevision != doc.Revision || page.URI != "pinax://note/"+doc.ObjectID+"?v="+doc.Revision {
		return empty, newError(CodeUpstreamInvalidResponse, "Daily document identity or revision did not match", nil)
	}
	return page, nil
}

func (c *Client) ReaderRecoveryLookup(ctx context.Context, orig ReaderRecoveryHandle) (Operation, error) {
	var empty Operation
	validCap := orig.CapabilityID == "writer.apply" || orig.CapabilityID == "writer.daily.apply" || orig.CapabilityID == "writer.daily.edit" || orig.CapabilityID == "writer.tags.apply"
	if !validCap || orig.BindingID != "rest."+orig.CapabilityID || !validSHA256Digest(orig.RequestDigest) || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.ReaderRecoveryLookupRequestV1Alpha1, map[string]any{"operation_id": orig.OperationID}) != nil {
		return empty, newError(CodeRequestInvalid, "Recovery requires the original fixed operation handle", nil)
	}
	bounded := c.withMaxResponseBytes(128 * 1024)
	p, err := bounded.getReaderProjection(ctx, "/v1/reader/recovery/operation", url.Values{"operation_id": {orig.OperationID}})
	if err != nil {
		return empty, err
	}
	bad := func() (Operation, error) {
		return empty, newError(CodeUpstreamInvalidResponse, "Recovery evidence identity, state or budget is inconsistent", nil)
	}
	var raw map[string]any
	if p.Command != "reader.recovery.lookup" || json.Unmarshal(p.Data, &raw) != nil || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.OperationV1, raw) != nil {
		return bad()
	}
	if _, exists := raw["idempotency_key"]; exists {
		return bad()
	}
	var view Operation
	if json.Unmarshal(p.Data, &view) != nil || view.OperationID != orig.OperationID || view.CapabilityID != orig.CapabilityID || view.BindingID != orig.BindingID || view.RequestDigest != orig.RequestDigest || !validRecoveryView(view) {
		return bad()
	}
	return view, nil
}

func validRecoveryView(v Operation) bool {
	if len(v.Result) > 64*1024 || len(v.Receipt) > 16*1024 || len(v.ReceiptRef) > 512 || len(v.ResourceRef) > 512 {
		return false
	}
	if v.Error != nil && (len(v.Error.Code) > 128 || len(v.Error.Message) > 512 || v.Error.Hint != "") {
		return false
	}
	for _, rev := range []string{v.RevisionBefore, v.RevisionAfter} {
		if rev != "" && !validSHA256Digest(rev) {
			return false
		}
	}
	if !validTimestamps([]string{v.CreatedAt, v.UpdatedAt, v.AcceptedAt}, []string{v.ApplyingAt, v.CompletedAt}) {
		return false
	}
	needsReconcile := v.Status == "applying" || v.Status == "reconcile_required"
	if v.ReconcileRequired != needsReconcile || (needsReconcile && v.RequiredAction != "inspect_and_reconcile") || (!needsReconcile && v.RequiredAction != "") {
		return false
	}
	switch v.Status {
	case "accepted":
		return v.ApplyingAt == "" && v.CompletedAt == "" && !v.Retryable && !v.ReplaySafe
	case "applying", "reconcile_required":
		return v.ApplyingAt != "" && v.CompletedAt == "" && !v.Retryable && !v.ReplaySafe
	case "succeeded":
		return v.ApplyingAt != "" && v.CompletedAt != "" && v.Error == nil && !v.Retryable && !v.ReplaySafe
	case "failed":
		return v.ApplyingAt != "" && v.CompletedAt != ""
	}
	return false
}

func (c *Client) ReaderRichDocument(ctx context.Context, req ReaderDocumentRequest) (ReaderRichDocumentPage, error) {
	var page ReaderRichDocumentPage
	p, err := c.getBoundedDocument(ctx, req, catalogschema.ReaderRichDocumentRequestV1Alpha1, "/rich-document", "Rich document requires a fixed identity and valid position")
	if err != nil {
		return page, err
	}
	if p.Command != "reader.rich_document" || decodeValidatedProjection(p, catalogschema.ReaderRichDocumentV1Alpha1, &page) != nil || !validRichClientPage(page, req) {
		return ReaderRichDocumentPage{}, newError(CodeUpstreamInvalidResponse, "Rich document identity, annotations or budgets are inconsistent", nil)
	}
	return page, nil
}

func (c *Client) ReaderComposedDocument(ctx context.Context, req ReaderDocumentRequest) (ReaderComposedDocumentPage, error) {
	var page ReaderComposedDocumentPage
	p, err := c.getBoundedDocument(ctx, req, catalogschema.ReaderComposedRequestV1Alpha1, "/composed-document", "Composed document requires a fixed identity and valid position")
	if err != nil {
		return page, err
	}
	if p.Command != "reader.composed_document" || decodeValidatedProjection(p, catalogschema.ReaderComposedDocumentV1Alpha1, &page) != nil || !validRichClientPage(page.RichDocument, req) || !validComposedClientPage(page) {
		return ReaderComposedDocumentPage{}, newError(CodeUpstreamInvalidResponse, "Composed document provenance or budget is inconsistent", nil)
	}
	return page, nil
}

func (c *Client) getBoundedDocument(ctx context.Context, req ReaderDocumentRequest, reqSchema, suffix, invalidMsg string) (Projection, error) {
	values := url.Values{"revision": {req.Revision}}
	readerSetIfPresent(values, "cursor", req.Cursor)
	readerSetIfPresent(values, "anchor", req.Anchor)
	readerSetIfPresent(values, "outline_cursor", req.OutlineCursor)
	payload := valuesToMap(values)
	payload["object_id"] = req.ObjectID
	if catalogschema.ValidatePayload(catalogschema.Default(), reqSchema, payload) != nil || (req.Cursor != "" && req.Anchor != "") || !validObjectID(req.ObjectID) {
		return Projection{}, newError(CodeRequestInvalid, invalidMsg, nil)
	}
	return c.withMaxResponseBytes(catalogschema.ReaderDocumentResponseMaxBytes).getReaderProjection(ctx, "/v1/reader/notes/"+url.PathEscape(req.ObjectID)+suffix, values)
}

func validRichClientPage(page ReaderRichDocumentPage, req ReaderDocumentRequest) bool {
	doc := page.Document
	if doc.ObjectID != req.ObjectID || doc.Revision != req.Revision || !validSHA256Digest(doc.CurrentRevision) || doc.URI != "pinax://note/"+req.ObjectID+"?v="+req.Revision || (doc.Complete && doc.NextCursor != "") {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, doc.ObservedAt); err != nil {
		return false
	}
	nodes, count, textBytes := map[string]bool{}, 0, 0
	var walk func([]ReaderDocumentNode) bool
	walk = func(items []ReaderDocumentNode) bool {
		for _, n := range items {
			count++
			if count > catalogschema.ReaderDocumentPageMaxNodes || n.Anchor == "" || nodes[n.Anchor] || n.Type == "fence" || n.Type == "fence_failed" || n.Fence != "" || len(n.Payload) > 0 {
				return false
			}
			nodes[n.Anchor] = true
			for _, text := range append([]string{n.Text, n.Alt}, n.Header...) {
				if !utf8.ValidString(text) {
					return false
				}
				textBytes += len(text)
			}
			if textBytes > catalogschema.ReaderDocumentPageMaxTextBytes || !walk(n.Children) {
				return false
			}
		}
		return true
	}
	if !walk(doc.Nodes) || doc.ContentBytes < 0 || doc.ContentBytes > catalogschema.ReaderDocumentPageMaxTextBytes {
		return false
	}
	seen, total := map[string]bool{}, 0
	for _, a := range page.Annotations {
		if seen[a.Anchor] || !utf8.ValidString(a.Source) || !utf8.ValidString(a.Title) {
			return false
		}
		seen[a.Anchor] = true
		size := len(a.Source) + len(a.Title)
		if size > catalogschema.ReaderRichMaxPayloadBytes || size > catalogschema.ReaderRichTotalPayloadBytes-total || len(a.Title) > 512 {
			return false
		}
		total += size
		for _, anchor := range a.PageAnchors {
			if !nodes[anchor] {
				return false
			}
		}
	}
	return true
}

func validComposedClientPage(page ReaderComposedDocumentPage) bool {
	nodes := map[string]bool{}
	var walk func([]ReaderDocumentNode)
	walk = func(ns []ReaderDocumentNode) {
		for _, n := range ns {
			nodes[n.Anchor] = true
			walk(n.Children)
		}
	}
	walk(page.RichDocument.Document.Nodes)
	origins := map[string]ReaderNodeOrigin{}
	for _, o := range page.Origins {
		if !nodes[o.PageAnchor] || !utf8.ValidString(o.SourceAnchor) || strings.ContainsRune(o.SourceAnchor, 0) {
			return false
		}
		if _, dup := origins[o.PageAnchor]; dup {
			return false
		}
		origins[o.PageAnchor] = o
	}
	if len(origins) != len(nodes) {
		return false
	}
	edges := map[string]ReaderEmbed{}
	for _, e := range page.Embeds {
		if _, dup := edges[e.EmbedID]; dup {
			return false
		}
		edges[e.EmbedID] = e
		if e.Target != nil && (!validSHA256Digest(e.Target.Revision) || !validObjectID(e.Target.ObjectID)) {
			return false
		}
	}
	for _, e := range page.Embeds {
		if e.ParentEmbedID == "" {
			if e.Depth != 1 {
				return false
			}
		} else if p, ok := edges[e.ParentEmbedID]; !ok || p.Status != "expanded" || e.Depth != p.Depth+1 {
			return false
		}
		if e.Target != nil {
			cyclic, rev, parent := e.Target.ObjectID == page.RichDocument.Document.ObjectID, page.RichDocument.Document.Revision, e.ParentEmbedID
			for hops := 0; parent != ""; hops++ {
				p, ok := edges[parent]
				if hops >= 2 || !ok || p.Target == nil {
					return false
				}
				if p.Target.ObjectID == e.Target.ObjectID {
					cyclic, rev = true, p.Target.Revision
				}
				parent = p.ParentEmbedID
			}
			if (e.Status == "cycle") != cyclic || (cyclic && e.Target.Revision != rev) {
				return false
			}
		}
		for _, a := range e.PageAnchors {
			o, ok := origins[a]
			if !ok {
				return false
			}
			belongs := o.EmbedID == e.ParentEmbedID && o.SourceAnchor == e.SourceAnchor
			for id, hops := o.EmbedID, 0; id != ""; hops++ {
				if hops >= 3 {
					return false
				}
				if id == e.EmbedID {
					belongs = true
					break
				}
				p, ok := edges[id]
				if !ok {
					return false
				}
				id = p.ParentEmbedID
			}
			if !belongs {
				return false
			}
		}
	}
	for _, o := range origins {
		if o.EmbedID == "" {
			continue
		}
		if e, ok := edges[o.EmbedID]; !ok || e.Status != "expanded" {
			return false
		}
		for id, hops := o.EmbedID, 0; id != ""; hops++ {
			e, ok := edges[id]
			if hops >= 2 || !ok {
				return false
			}
			found := false
			for _, a := range e.PageAnchors {
				found = found || a == o.PageAnchor
			}
			if !found {
				return false
			}
			id = e.ParentEmbedID
		}
	}
	return true
}

func (c *Client) withMaxResponseBytes(limit int64) *Client {
	cp := *c
	if cp.maxResponseBytes > limit {
		cp.maxResponseBytes = limit
	}
	return &cp
}

func (c *Client) getNavigation(ctx context.Context, path, reqSchema, respSchema string, values url.Values, target any) error {
	payload := map[string]any{}
	for k, list := range values {
		if k == "limit" || k == "hops" {
			v, err := strconv.Atoi(list[0])
			if err != nil {
				return newError(CodeRequestInvalid, "Reader navigation requires integer limits", nil)
			}
			payload[k] = float64(v)
		} else {
			payload[k] = list[0]
		}
	}
	if catalogschema.ValidatePayload(catalogschema.Default(), reqSchema, payload) != nil {
		return newError(CodeRequestInvalid, "Reader navigation request violated its schema", nil)
	}
	p, err := c.getReaderProjection(ctx, path, values)
	if err != nil {
		return err
	}
	return decodeValidatedProjection(p, respSchema, target)
}

func (c *Client) getReaderBytes(ctx context.Context, endpointPath string, values url.Values, rng ReaderByteRange) ([]byte, string, string, int64, string, error) {
	header, err := rng.header()
	if err != nil {
		return nil, "", "", 0, "", newError(CodeRequestInvalid, "The byte range is invalid", err)
	}
	var headers map[string]string
	if header != "" {
		headers = map[string]string{"Range": header}
	}
	resp, encoded, err := c.doRaw(ctx, http.MethodGet, endpointPath, values, nil, "", headers)
	if err != nil {
		return nil, "", "", 0, "", err
	}
	ct, cr, digest := resp.Header.Get("Content-Type"), resp.Header.Get("Content-Range"), resp.Header.Get("ETag")
	total := int64(len(encoded))
	if t, perr := parseContentRangeTotal(cr); perr == nil {
		total = t
	} else if l, cerr := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); cerr == nil && l > 0 {
		total = l
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var p Projection
		if json.Unmarshal(encoded, &p) == nil && p.Command != "" {
			return nil, "", "", 0, "", projectionClientError(p, resp)
		}
		return nil, "", "", 0, "", &Error{Code: CodeUpstreamInvalidResponse, Message: fmt.Sprintf("Pinax reader byte request failed with HTTP %d", resp.StatusCode), HTTPStatus: resp.StatusCode}
	}
	return encoded, ct, cr, total, digest, nil
}

func parseContentRangeTotal(cr string) (int64, error) {
	slash := strings.LastIndex(cr, "/")
	if slash < 0 || slash == len(cr)-1 {
		return 0, fmt.Errorf("invalid content range")
	}
	return strconv.ParseInt(cr[slash+1:], 10, 64)
}

func readerQueryValues(q ReaderPageQuery) url.Values {
	v := url.Values{}
	readerSetIfPresent(v, "project_id", q.ProjectID)
	for _, tag := range q.Tags {
		if strings.TrimSpace(tag) != "" {
			v.Add("tag", tag)
		}
	}
	readerSetIfPresent(v, "status", q.Status)
	readerSetIfPresent(v, "sort", q.Sort)
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	readerSetIfPresent(v, "cursor", q.Cursor)
	return v
}

func readerSetIfPresent(values url.Values, key, value string) {
	if strings.TrimSpace(value) != "" {
		values.Set(key, value)
	}
}

func valuesToMap(values url.Values) map[string]any {
	m := make(map[string]any, len(values))
	for k, list := range values {
		m[k] = list[0]
	}
	return m
}
