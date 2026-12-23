package pinaxclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

const (
	WriterProposalPreviewSchemaV1Alpha1      = catalogschema.WriterProposalPreviewV1Alpha1
	WriterApplyReceiptSchemaV1Alpha1         = catalogschema.WriterApplyReceiptV1Alpha1
	WriterCaptureReceiptSchemaV1Alpha1       = catalogschema.WriterCaptureReceiptV1Alpha1
	WriterOrganizePlanSchemaV1Alpha1         = catalogschema.WriterOrganizePlanV1Alpha1
	WriterOrganizeApplyReceiptSchemaV1Alpha1 = catalogschema.WriterOrganizeApplyReceiptV1Alpha1
	WriterDailyProposalSchemaV1Alpha1        = catalogschema.WriterDailyProposalV1Alpha1
	WriterEditorSourceSchemaV1Alpha1         = catalogschema.WriterEditorSourceV1Alpha1
	WriterEditorEditProposalSchemaV1Alpha1   = catalogschema.WriterEditorEditProposalV1Alpha1
)

type WriterChange struct {
	OperationID      string   `json:"operation_id,omitempty"`
	Action           string   `json:"action"`
	NoteRef          string   `json:"note_ref,omitempty"`
	ExpectedRevision string   `json:"expected_revision,omitempty"`
	Title            string   `json:"title,omitempty"`
	Body             string   `json:"body,omitempty"`
	Dir              string   `json:"dir,omitempty"`
	TargetPath       string   `json:"target_path,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	TagOperation     string   `json:"tag_operation,omitempty"`
	Status           string   `json:"status,omitempty"`
}

type WriterOperationIdentity struct{ OperationID, IdempotencyKey string }

func NewWriterOperationIdentity(operationID, idempotencyKey string) (WriterOperationIdentity, error) {
	id := WriterOperationIdentity{OperationID: strings.TrimSpace(operationID), IdempotencyKey: strings.TrimSpace(idempotencyKey)}
	if !operationIDPattern.MatchString(id.OperationID) || !operationIDPattern.MatchString(id.IdempotencyKey) {
		return WriterOperationIdentity{}, newError(CodeRequestInvalid, "Pinax writer identity must be a non-empty operation id and idempotency key", nil)
	}
	return id, nil
}

type WriterProposalPreview struct {
	SchemaVersion string       `json:"schema_version"`
	Change        WriterChange `json:"change"`
	PreviewDigest string       `json:"preview_digest"`
	Path          string       `json:"path"`
	Before        string       `json:"before"`
	After         string       `json:"after"`
	State         string       `json:"state"`
}

type WriterReceiptError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type WriterApplyReceipt struct {
	SchemaVersion     string              `json:"schema_version"`
	OperationID       string              `json:"operation_id"`
	CapabilityID      string              `json:"capability_id"`
	BindingID         string              `json:"binding_id"`
	RequestDigest     string              `json:"request_digest,omitempty"`
	Status            string              `json:"status"`
	Retryable         bool                `json:"retryable"`
	ReplaySafe        bool                `json:"replay_safe"`
	ReconcileRequired bool                `json:"reconcile_required"`
	RequiredAction    string              `json:"required_action,omitempty"`
	Result            json.RawMessage     `json:"result,omitempty"`
	Receipt           json.RawMessage     `json:"receipt,omitempty"`
	ReceiptRef        string              `json:"receipt_ref,omitempty"`
	ResourceRef       string              `json:"resource_ref,omitempty"`
	RevisionBefore    string              `json:"revision_before,omitempty"`
	RevisionAfter     string              `json:"revision_after,omitempty"`
	Error             *WriterReceiptError `json:"error,omitempty"`
	CreatedAt         string              `json:"created_at"`
	UpdatedAt         string              `json:"updated_at"`
	AcceptedAt        string              `json:"accepted_at"`
	ApplyingAt        string              `json:"applying_at,omitempty"`
	CompletedAt       string              `json:"completed_at,omitempty"`
}

func (r WriterApplyReceipt) Terminal() bool {
	return r.Status == "succeeded" || r.Status == "failed" || r.Status == "reconcile_required"
}

type WriterCaptureReceipt struct {
	SchemaVersion     string              `json:"schema_version"`
	OperationID       string              `json:"operation_id"`
	CapabilityID      string              `json:"capability_id"`
	BindingID         string              `json:"binding_id"`
	Status            string              `json:"status"`
	Retryable         bool                `json:"retryable"`
	ReplaySafe        bool                `json:"replay_safe"`
	ReconcileRequired bool                `json:"reconcile_required"`
	NoteID            string              `json:"note_id,omitempty"`
	Path              string              `json:"path,omitempty"`
	RecordEventID     string              `json:"record_event_id,omitempty"`
	RevisionAfter     string              `json:"revision_after,omitempty"`
	ResourceRef       string              `json:"resource_ref,omitempty"`
	Error             *WriterReceiptError `json:"error,omitempty"`
	CreatedAt         string              `json:"created_at"`
	UpdatedAt         string              `json:"updated_at"`
	AcceptedAt        string              `json:"accepted_at"`
}

type WriterOrganizeOperation struct {
	OperationID string `json:"operation_id"`
	ObjectID    string `json:"object_id,omitempty"`
	Kind        string `json:"kind"`
	Mode        string `json:"mode"`
	Risk        string `json:"risk"`
	Path        string `json:"path,omitempty"`
}

type WriterOrganizePlan struct {
	SchemaVersion  string                    `json:"schema_version"`
	PlanID         string                    `json:"plan_id"`
	Status         string                    `json:"status"`
	CreatedAt      string                    `json:"created_at"`
	ExpiresAt      string                    `json:"expires_at"`
	OperationCount int                       `json:"operation_count"`
	Operations     []WriterOrganizeOperation `json:"operations"`
}

type WriterOrganizeApplyReceipt struct {
	SchemaVersion     string `json:"schema_version"`
	OperationID       string `json:"operation_id"`
	PlanID            string `json:"plan_id"`
	CapabilityID      string `json:"capability_id"`
	BindingID         string `json:"binding_id"`
	Status            string `json:"status"`
	Retryable         bool   `json:"retryable"`
	ReplaySafe        bool   `json:"replay_safe"`
	ReconcileRequired bool   `json:"reconcile_required"`
	SnapshotID        string `json:"snapshot_id,omitempty"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
	AcceptedAt        string `json:"accepted_at"`
}

type WriterCaptureRequest struct {
	Title, Body, Slug, Dir string
	Tags                   []string
}

type WriterApplyRequest struct {
	Change                       WriterChange
	PreviewDigest, Authorization string
}

type WriterOrganizeApplyRequest struct {
	PlanID, SnapshotMessage string
	AllowStale              bool
}

type WriterEditorSource struct {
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

type WriterEditorMetadata struct {
	NoteID string   `json:"note_id"`
	Title  string   `json:"title"`
	Tags   []string `json:"tags"`
	Status string   `json:"status"`
	Kind   string   `json:"kind"`
}

type WriterEditorBudget struct {
	MaxSourceBytes int `json:"max_source_bytes"`
	MaxBodyBytes   int `json:"max_body_bytes"`
	SourceBytes    int `json:"source_bytes"`
	BodyBytes      int `json:"body_bytes"`
}

type WriterEditorEditRequest struct {
	ObjectID         string `json:"object_id"`
	ExpectedRevision string `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	Body             string `json:"body"`
}

type WriterEditorEditProposal struct {
	SchemaVersion    string `json:"schema_version"`
	ObjectID         string `json:"object_id"`
	ExpectedRevision string `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	Path             string `json:"path"`
	Before           string `json:"before"`
	After            string `json:"after"`
	PreviewDigest    string `json:"preview_digest"`
}

type WriterDailyProposal struct {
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

type WriterDailyEditRequest struct{ Date, Timezone, ObjectID, Revision, OperationID, Body string }

type WriterDailyEditPreview struct {
	Change        WriterChange `json:"change"`
	PreviewDigest string       `json:"preview_digest"`
	Path          string       `json:"path"`
	Before        string       `json:"before"`
	After         string       `json:"after"`
	State         string       `json:"state"`
}

type WriterDailyEditProposal struct {
	SchemaVersion string                 `json:"schema_version"`
	Date          string                 `json:"date"`
	Timezone      string                 `json:"timezone"`
	ObjectID      string                 `json:"object_id"`
	Preview       WriterDailyEditPreview `json:"preview"`
	PreviewDigest string                 `json:"preview_digest"`
}

type WriterTagTarget struct {
	ObjectID string `json:"object_id"`
	Revision string `json:"revision"`
}

type WriterTagsPlanRequest struct {
	OperationID string            `json:"operation_id"`
	Operation   string            `json:"operation"`
	OldTag      string            `json:"old_tag"`
	NewTag      string            `json:"new_tag"`
	Targets     []WriterTagTarget `json:"targets"`
}

type WriterTagPlanItem struct {
	ObjectID string   `json:"object_id"`
	Revision string   `json:"revision"`
	Path     string   `json:"path"`
	Before   []string `json:"before"`
	After    []string `json:"after"`
}

type WriterTagsPlan struct {
	SchemaVersion string              `json:"schema_version"`
	OperationID   string              `json:"operation_id"`
	Operation     string              `json:"operation"`
	OldTag        string              `json:"old_tag"`
	OldTagID      string              `json:"old_tag_id"`
	NewTag        string              `json:"new_tag"`
	NewTagID      string              `json:"new_tag_id"`
	Items         []WriterTagPlanItem `json:"items"`
	PreviewDigest string              `json:"preview_digest"`
}

type WriterTagItemResult struct {
	ObjectID      string `json:"object_id"`
	OperationID   string `json:"operation_id"`
	Status        string `json:"status"`
	RevisionAfter string `json:"revision_after,omitempty"`
}

type WriterTagsResult struct {
	Items []WriterTagItemResult `json:"items"`
}

type WriterTagsReceipt struct{ WriterApplyReceipt }

func writerSchemaError(expected string) error {
	return newError(CodeUpstreamInvalidResponse, fmt.Sprintf("Pinax writer receipt schema version is unsupported (want %s)", expected), nil)
}

func (c *Client) postWriterJSON(ctx context.Context, path string, payload any, headers map[string]string) (Projection, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Projection{}, newError(CodeRequestInvalid, "Pinax writer request could not be encoded", err)
	}
	return c.doProjection(ctx, http.MethodPost, path, nil, strings.NewReader(string(encoded)), "application/json", headers)
}

func (c *Client) postWriterWithReplay(ctx context.Context, path string, payload any, headers map[string]string, opID string) (Projection, error) {
	p, err := c.postWriterJSON(ctx, path, payload, headers)
	if err == nil || !ambiguousMutationError(err) {
		return p, err
	}
	if p, err = c.postWriterJSON(ctx, path, payload, headers); err != nil {
		return Projection{}, writerOutcomeUnknown(opID, err)
	}
	return p, nil
}

func writerOutcomeUnknown(operationID string, ambiguousErr error) error {
	return &Error{
		Code: CodeMutationOutcomeUnknown, Message: "Pinax writer outcome could not be proven",
		RequiredAction: "Re-issue with the same operation identity (the ledger replays the receipt); never retry with a fresh identity",
		OperationRef:   operationID, ReconcileRequired: true, cause: ambiguousErr,
	}
}

func postDecoded[T any](c *Client, ctx context.Context, path string, payload any, headers map[string]string, replayOpID string) (Projection, T, error) {
	var out T
	var p Projection
	var err error
	if replayOpID != "" {
		p, err = c.postWriterWithReplay(ctx, path, payload, headers, replayOpID)
	} else {
		p, err = c.postWriterJSON(ctx, path, payload, headers)
	}
	if err != nil {
		return p, out, err
	}
	return p, out, decodeProjectionData(p, &out)
}

func postValidated[T any](c *Client, ctx context.Context, path string, payload any, schemaID, opID string) (Projection, T, error) {
	var out T
	p, err := c.postWriterJSON(ctx, path, payload, nil)
	if err != nil {
		if opID != "" && ambiguousMutationError(err) {
			return p, out, writerOutcomeUnknown(opID, err)
		}
		return p, out, err
	}
	if err := decodeValidatedProjection(p, schemaID, &out); err != nil {
		if opID != "" {
			return p, out, writerOutcomeUnknown(opID, err)
		}
		return p, out, err
	}
	return p, out, nil
}

func (c *Client) WriterCapture(ctx context.Context, req WriterCaptureRequest, id WriterOperationIdentity) (WriterCaptureReceipt, error) {
	if !operationIDPattern.MatchString(id.OperationID) || !operationIDPattern.MatchString(id.IdempotencyKey) {
		return WriterCaptureReceipt{}, newError(CodeRequestInvalid, "Pinax writer capture requires a valid operation identity", nil)
	}
	payload := map[string]any{"title": req.Title}
	if req.Body != "" {
		payload["body"] = req.Body
	}
	if req.Tags != nil {
		payload["tags"] = req.Tags
	}
	if req.Slug != "" {
		payload["slug"] = req.Slug
	}
	if req.Dir != "" {
		payload["dir"] = req.Dir
	}
	_, r, err := postDecoded[WriterCaptureReceipt](c, ctx, "/v1/writer/capture", payload, map[string]string{"X-Pinax-Operation-ID": id.OperationID, "Idempotency-Key": id.IdempotencyKey}, id.OperationID)
	if err != nil {
		return WriterCaptureReceipt{}, err
	}
	if r.SchemaVersion != WriterCaptureReceiptSchemaV1Alpha1 || r.OperationID != id.OperationID {
		return WriterCaptureReceipt{}, writerSchemaError(WriterCaptureReceiptSchemaV1Alpha1)
	}
	return r, nil
}

func (c *Client) WriterPropose(ctx context.Context, change WriterChange) (WriterProposalPreview, error) {
	if strings.TrimSpace(change.Action) == "" {
		return WriterProposalPreview{}, newError(CodeRequestInvalid, "Pinax writer propose requires a change action", nil)
	}
	_, prev, err := postDecoded[WriterProposalPreview](c, ctx, "/v1/writer/proposals", map[string]any{"change": change}, nil, "")
	if err != nil {
		return WriterProposalPreview{}, err
	}
	if prev.SchemaVersion != WriterProposalPreviewSchemaV1Alpha1 {
		return WriterProposalPreview{}, writerSchemaError(WriterProposalPreviewSchemaV1Alpha1)
	}
	return prev, nil
}

func (c *Client) WriterApply(ctx context.Context, req WriterApplyRequest) (WriterApplyReceipt, error) {
	if strings.TrimSpace(req.Change.OperationID) == "" {
		return WriterApplyReceipt{}, newError(CodeRequestInvalid, "Pinax writer apply requires change.operation_id as the durable identity", nil)
	}
	if req.Authorization != "explicit_instruction" && req.Authorization != "reviewed_proposal" {
		return WriterApplyReceipt{}, newError(CodeRequestInvalid, "Pinax writer apply authorization must be an explicit caller assertion", nil)
	}
	_, r, err := postDecoded[WriterApplyReceipt](c, ctx, "/v1/writer/proposals:apply", map[string]any{"change": req.Change, "preview_digest": req.PreviewDigest, "authorization": req.Authorization}, nil, req.Change.OperationID)
	if err != nil {
		return WriterApplyReceipt{}, err
	}
	if r.SchemaVersion != WriterApplyReceiptSchemaV1Alpha1 || r.OperationID != req.Change.OperationID {
		return WriterApplyReceipt{}, writerSchemaError(WriterApplyReceiptSchemaV1Alpha1)
	}
	return r, nil
}

func (c *Client) WriterAwaitApply(ctx context.Context, req WriterApplyRequest, attempts int, interval time.Duration) (WriterApplyReceipt, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	var lastReceipt WriterApplyReceipt
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return lastReceipt, ctx.Err()
			case <-time.After(interval):
			}
		}
		receipt, err := c.WriterApply(ctx, req)
		if err == nil {
			if receipt.Terminal() {
				return receipt, nil
			}
			lastReceipt, lastErr = receipt, newError(CodeMutationOutcomeUnknown, "Pinax writer apply is still in flight", nil)
			continue
		}
		lastErr = err
		var we *Error
		if !ambiguousMutationError(err) && !(errors.As(err, &we) && we.Code == CodeMutationOutcomeUnknown) {
			return receipt, err
		}
	}
	return lastReceipt, lastErr
}

func (c *Client) WriterOrganizePlan(ctx context.Context, noteRefs []string) (WriterOrganizePlan, error) {
	payload := map[string]any{}
	if len(noteRefs) > 0 {
		payload["note_refs"] = noteRefs
	}
	_, plan, err := postDecoded[WriterOrganizePlan](c, ctx, "/v1/writer/organize/plan", payload, nil, "")
	if err != nil {
		return WriterOrganizePlan{}, err
	}
	if plan.SchemaVersion != WriterOrganizePlanSchemaV1Alpha1 || plan.PlanID == "" {
		return WriterOrganizePlan{}, writerSchemaError(WriterOrganizePlanSchemaV1Alpha1)
	}
	return plan, nil
}

func (c *Client) WriterOrganizeApply(ctx context.Context, req WriterOrganizeApplyRequest) (WriterOrganizeApplyReceipt, error) {
	if strings.TrimSpace(req.PlanID) == "" {
		return WriterOrganizeApplyReceipt{}, newError(CodeRequestInvalid, "Pinax writer organize apply requires a plan id", nil)
	}
	payload := map[string]any{"plan_id": req.PlanID}
	if strings.TrimSpace(req.SnapshotMessage) != "" {
		payload["snapshot_message"] = req.SnapshotMessage
	}
	if req.AllowStale {
		payload["allow_stale"] = true
	}
	p, err := c.postWriterJSON(ctx, "/v1/writer/organize/apply", payload, nil)
	if err != nil {
		if ambiguousMutationError(err) {
			return WriterOrganizeApplyReceipt{}, &Error{
				Code: CodeMutationOutcomeUnknown, Message: "Pinax writer organize apply outcome could not be proven",
				RequiredAction: "Inspect the plan id (pinax pipeline show) before any re-apply; the plan is consumed by apply",
				OperationRef:   req.PlanID, ReconcileRequired: true, cause: err,
			}
		}
		return WriterOrganizeApplyReceipt{}, err
	}
	var receipt WriterOrganizeApplyReceipt
	if err := decodeProjectionData(p, &receipt); err != nil {
		return WriterOrganizeApplyReceipt{}, err
	}
	if receipt.SchemaVersion != WriterOrganizeApplyReceiptSchemaV1Alpha1 || receipt.PlanID != req.PlanID {
		return WriterOrganizeApplyReceipt{}, writerSchemaError(WriterOrganizeApplyReceiptSchemaV1Alpha1)
	}
	return receipt, nil
}

func (c *Client) WriterEditorSource(ctx context.Context, objectID, revision string) (WriterEditorSource, error) {
	if strings.ContainsAny(objectID, "/\\\x00") || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterEditorSourceRequestV1Alpha1, map[string]any{"object_id": objectID, "revision": revision}) != nil {
		return WriterEditorSource{}, newError(CodeRequestInvalid, "Editor source requires an object id and exact sha256 revision", nil)
	}
	p, err := c.getReaderProjection(ctx, "/v1/writer/notes/"+url.PathEscape(objectID)+"/editor-source", url.Values{"revision": {revision}})
	if err != nil {
		return WriterEditorSource{}, err
	}
	return decodeWriterEditorSource(p, objectID, revision)
}

func decodeWriterEditorSource(p Projection, objectID, revision string) (WriterEditorSource, error) {
	var src WriterEditorSource
	if err := decodeValidatedProjection(p, catalogschema.WriterEditorSourceV1Alpha1, &src); err != nil {
		return WriterEditorSource{}, err
	}
	sum := sha256.Sum256([]byte(src.Body))
	if src.ObjectID != objectID || src.Revision != revision || src.ProtectedMetadata.NoteID != objectID || src.BodyDigest != "sha256:"+hex.EncodeToString(sum[:]) || src.Budget.BodyBytes != len(src.Body) || src.Budget.SourceBytes < src.Budget.BodyBytes || src.Editable != (src.ReadonlyReason == "none") || !utf8.ValidString(src.Body) || strings.ContainsRune(src.Body, 0) {
		return WriterEditorSource{}, newError(CodeUpstreamInvalidResponse, "Editor source identity, digest or budget did not match", nil)
	}
	return src, nil
}

func (c *Client) WriterEditorEditPropose(ctx context.Context, req WriterEditorEditRequest) (WriterEditorEditProposal, error) {
	if !validUTF8Body(req.Body) {
		return WriterEditorEditProposal{}, newError(CodeRequestInvalid, "Desktop edit requires a bounded UTF-8 body", nil)
	}
	if _, err := validateJSONPayload(req, catalogschema.WriterEditorEditProposeRequestV1Alpha1, minInt64(128*1024, c.maxRequestBytes)); err != nil {
		return WriterEditorEditProposal{}, err
	}
	p, prop, err := postValidated[WriterEditorEditProposal](c, ctx, "/v1/writer/proposals", req, catalogschema.WriterEditorEditProposalV1Alpha1, "")
	if err != nil {
		return WriterEditorEditProposal{}, err
	}
	if p.Command != "writer.propose" || prop.ObjectID != req.ObjectID || prop.ExpectedRevision != req.ExpectedRevision || prop.IdempotencyKey != req.IdempotencyKey || prop.After != req.Body || !validUTF8Body(prop.Before) || !validRelMDPath(prop.Path) {
		return WriterEditorEditProposal{}, newError(CodeUpstreamInvalidResponse, "Desktop edit proposal did not match the original request", nil)
	}
	return prop, nil
}

func (c *Client) WriterEditorEditApply(ctx context.Context, prop WriterEditorEditProposal, authorization string) (WriterApplyReceipt, error) {
	var empty WriterApplyReceipt
	if !validUTF8Body(prop.Before) || !validUTF8Body(prop.After) || !validRelMDPath(prop.Path) {
		return empty, newError(CodeRequestInvalid, "Desktop apply requires an unchanged bounded proposal", nil)
	}
	payload := map[string]any{"proposal": prop, "authorization": authorization}
	if _, err := validateJSONPayload(payload, catalogschema.WriterEditorEditApplyRequestV1Alpha1, minInt64(128*1024, c.maxRequestBytes)); err != nil {
		return empty, err
	}
	p, err := c.postWriterJSON(ctx, "/v1/writer/proposals:apply", payload, nil)
	if err != nil {
		if ambiguousMutationError(err) {
			return empty, writerOutcomeUnknown(prop.IdempotencyKey, err)
		}
		var rejected *Error
		if errors.As(err, &rejected) && rejected.Code == "revision_conflict" && rejected.Facts["reconcile_required"] == "true" {
			return empty, withOperationReconcile(rejected, prop.IdempotencyKey)
		}
		return empty, err
	}
	var receipt WriterApplyReceipt
	if err = decodeValidatedProjection(p, catalogschema.WriterApplyReceiptV1Alpha1, &receipt); err != nil {
		return empty, writerOutcomeUnknown(prop.IdempotencyKey, err)
	}
	if p.Command != "writer.apply" || receipt.OperationID != prop.IdempotencyKey || receipt.CapabilityID != "writer.apply" || receipt.BindingID != "rest.writer.apply" || receipt.RequestDigest != prop.PreviewDigest || receipt.RevisionBefore != prop.ExpectedRevision || !validEditProof(prop.ObjectID, prop.Path, prop.IdempotencyKey, receipt, true) {
		return empty, writerOutcomeUnknown(prop.IdempotencyKey, newError(CodeUpstreamInvalidResponse, "Desktop edit receipt did not match the original proposal", nil))
	}
	return receipt, nil
}

func validEditProof(objectID, notePath, opID string, receipt WriterApplyReceipt, strictNonSuccess bool) bool {
	if receipt.Status != "succeeded" {
		return !strictNonSuccess || (receipt.RevisionAfter == "" && len(receipt.Receipt) == 0)
	}
	var res struct {
		NoteID        string `json:"note_id"`
		Path          string `json:"path"`
		ContentDigest string `json:"content_digest"`
		RecordDigest  string `json:"record_digest"`
	}
	var proof struct {
		OperationID   string `json:"operation_id"`
		Snapshot      string `json:"snapshot"`
		RecordEventID string `json:"record_event_id"`
	}
	return json.Unmarshal(receipt.Result, &res) == nil && res.NoteID == objectID && res.Path == notePath &&
		res.ContentDigest == receipt.RevisionAfter && validSHA256Digest(receipt.RevisionAfter) && validSHA256Digest(res.RecordDigest) &&
		json.Unmarshal(receipt.Receipt, &proof) == nil && proof.OperationID == opID && proof.Snapshot == receipt.ReceiptRef &&
		strings.HasPrefix(receipt.ReceiptRef, "snapshot:") && len(receipt.ReceiptRef) > len("snapshot:") && proof.RecordEventID != "" &&
		receipt.ResourceRef == "pinax://note/"+objectID && receipt.Error == nil && !receipt.ReconcileRequired && !receipt.Retryable && !receipt.ReplaySafe
}

func (c *Client) WriterDailyPropose(ctx context.Context, date, timezone, operationID string) (WriterDailyProposal, error) {
	payload := map[string]any{"date": date, "timezone": timezone, "operation_id": operationID}
	if catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterDailyProposeRequestV1Alpha1, payload) != nil {
		return WriterDailyProposal{}, newError(CodeRequestInvalid, "Daily proposal requires a date, timezone and operation identity", nil)
	}
	p, preview, err := postValidated[WriterDailyProposal](c, ctx, "/v1/writer/journals/daily:propose", payload, catalogschema.WriterDailyProposalV1Alpha1, "")
	if err != nil {
		return WriterDailyProposal{}, err
	}
	if p.Command != "writer.daily.propose" || preview.Date != date || preview.Timezone != timezone || preview.OperationID != operationID || !validUTF8Body(preview.After) || !validRelMDPath(preview.Path) {
		return WriterDailyProposal{}, newError(CodeUpstreamInvalidResponse, "Daily proposal identity did not match", nil)
	}
	return preview, nil
}

func (c *Client) WriterDailyApply(ctx context.Context, preview WriterDailyProposal, authorization string) (WriterApplyReceipt, error) {
	payload, err := validateJSONPayload(map[string]any{"proposal": preview, "authorization": authorization}, catalogschema.WriterDailyApplyRequestV1Alpha1, minInt64(128*1024, c.maxRequestBytes))
	if err != nil || !validUTF8Body(preview.After) || !validRelMDPath(preview.Path) {
		return WriterApplyReceipt{}, newError(CodeRequestInvalid, "Daily apply requires the exact preview and authorization assertion", nil)
	}
	p, receipt, err := postValidated[WriterApplyReceipt](c, ctx, "/v1/writer/journals/daily:apply", payload, catalogschema.WriterApplyReceiptV1Alpha1, preview.OperationID)
	if err != nil {
		return WriterApplyReceipt{}, err
	}
	if p.Command != "writer.daily.apply" || receipt.OperationID != preview.OperationID || receipt.CapabilityID != "writer.daily.apply" || receipt.BindingID != "rest.writer.daily.apply" || receipt.RequestDigest != preview.PreviewDigest {
		return WriterApplyReceipt{}, writerOutcomeUnknown(preview.OperationID, newError(CodeUpstreamInvalidResponse, "Daily receipt identity did not match", nil))
	}
	if receipt.Status == "succeeded" {
		var res struct {
			NoteID        string `json:"note_id"`
			Path          string `json:"path"`
			Date          string `json:"date"`
			Timezone      string `json:"timezone"`
			ContentDigest string `json:"content_digest"`
		}
		if json.Unmarshal(receipt.Result, &res) != nil || res.NoteID != preview.ObjectID || res.Path != preview.Path || res.Date != preview.Date || res.Timezone != preview.Timezone || res.ContentDigest != receipt.RevisionAfter || !strings.HasPrefix(receipt.RevisionAfter, "sha256:") || receipt.Error != nil || receipt.ReconcileRequired || receipt.Retryable || receipt.ReplaySafe || receipt.ResourceRef != "pinax://note/"+preview.ObjectID {
			return WriterApplyReceipt{}, writerOutcomeUnknown(preview.OperationID, newError(CodeUpstreamInvalidResponse, "Daily success receipt is inconsistent", nil))
		}
	}
	return receipt, nil
}

func (c *Client) WriterDailyEditorSource(ctx context.Context, date, timezone, objectID, revision string) (WriterEditorSource, error) {
	values := url.Values{"date": {date}, "timezone": {timezone}, "object_id": {objectID}, "revision": {revision}}
	if catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterDailyEditorSourceRequestV1Alpha1, valuesToMap(values)) != nil {
		return WriterEditorSource{}, newError(CodeRequestInvalid, "Daily editor source requires a date and fixed identity", nil)
	}
	p, err := c.getReaderProjection(ctx, "/v1/writer/journals/daily/editor-source", values)
	if err != nil {
		return WriterEditorSource{}, err
	}
	if p.Command != "writer.daily.editor_source" {
		return WriterEditorSource{}, newError(CodeUpstreamInvalidResponse, "Daily source command did not match", nil)
	}
	src, err := decodeWriterEditorSource(p, objectID, revision)
	if err != nil {
		return WriterEditorSource{}, err
	}
	if src.ProtectedMetadata.Kind != "daily" {
		return WriterEditorSource{}, newError(CodeUpstreamInvalidResponse, "Daily source kind did not match", nil)
	}
	return src, nil
}

func validDailyEditProposal(p WriterDailyEditProposal) bool {
	v := p.Preview
	return v.Change.Action == "replace" && v.Change.NoteRef == v.Path && v.Change.Body == v.After &&
		validSHA256Digest(v.Change.ExpectedRevision) && validRelMDPath(v.Path) && validUTF8Body(v.After) && validUTF8Body(v.Before)
}

func (c *Client) WriterDailyEditPropose(ctx context.Context, req WriterDailyEditRequest) (WriterDailyEditProposal, error) {
	payload := map[string]any{"date": req.Date, "timezone": req.Timezone, "object_id": req.ObjectID, "revision": req.Revision, "operation_id": req.OperationID, "body": req.Body}
	if !validUTF8Body(req.Body) || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterDailyEditProposeRequestV1Alpha1, payload) != nil {
		return WriterDailyEditProposal{}, newError(CodeRequestInvalid, "Daily edit request violated its schema or byte budget", nil)
	}
	p, prop, err := postValidated[WriterDailyEditProposal](c, ctx, "/v1/writer/journals/daily/edit:propose", payload, catalogschema.WriterDailyEditProposalV1Alpha1, "")
	if err != nil {
		return WriterDailyEditProposal{}, err
	}
	if p.Command != "writer.daily.edit.propose" || prop.Date != req.Date || prop.Timezone != req.Timezone || prop.ObjectID != req.ObjectID || prop.Preview.Change.OperationID != req.OperationID || prop.Preview.Change.ExpectedRevision != req.Revision || prop.Preview.After != req.Body || !validDailyEditProposal(prop) {
		return WriterDailyEditProposal{}, newError(CodeUpstreamInvalidResponse, "Daily edit proposal did not match the original request", nil)
	}
	return prop, nil
}

func (c *Client) WriterDailyEditApply(ctx context.Context, prop WriterDailyEditProposal, authorization string) (WriterApplyReceipt, error) {
	payload, err := validateJSONPayload(map[string]any{"proposal": prop, "authorization": authorization}, catalogschema.WriterDailyEditApplyRequestV1Alpha1, minInt64(128*1024, c.maxRequestBytes))
	if err != nil || !validDailyEditProposal(prop) {
		return WriterApplyReceipt{}, newError(CodeRequestInvalid, "Daily edit requires the original proposal and authorization", nil)
	}
	id := prop.Preview.Change.OperationID
	p, receipt, err := postValidated[WriterApplyReceipt](c, ctx, "/v1/writer/journals/daily/edit:apply", payload, catalogschema.WriterApplyReceiptV1Alpha1, id)
	if err != nil {
		return WriterApplyReceipt{}, err
	}
	if p.Command != "writer.daily.edit" || receipt.OperationID != id || receipt.CapabilityID != "writer.daily.edit" || receipt.BindingID != "rest.writer.daily.edit" || receipt.RequestDigest != prop.PreviewDigest || receipt.RevisionBefore != prop.Preview.Change.ExpectedRevision || !validEditProof(prop.ObjectID, prop.Preview.Path, id, receipt, false) {
		return WriterApplyReceipt{}, writerOutcomeUnknown(id, newError(CodeUpstreamInvalidResponse, "Daily edit receipt did not match its original identity", nil))
	}
	return receipt, nil
}

func tagIdentity(prefix, value string) string {
	sum := sha256.Sum256([]byte(value))
	return prefix + hex.EncodeToString(sum[:])
}

func canonicalClientTag(tag string) bool {
	if len(tag) == 0 || len(tag) > 512 || !utf8.ValidString(tag) {
		return false
	}
	for _, part := range strings.Split(tag, "/") {
		if part == "" {
			return false
		}
	}
	for _, r := range tag {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' && r != '-' && r != '/' {
			return false
		}
	}
	return true
}

func validTagsPlan(plan WriterTagsPlan) bool {
	if !canonicalClientTag(plan.OldTag) || plan.OldTagID != tagIdentity("tag-v1:", plan.OldTag) {
		return false
	}
	if plan.Operation == "rename" {
		if !canonicalClientTag(plan.NewTag) || plan.NewTag == plan.OldTag || plan.NewTagID != tagIdentity("tag-v1:", plan.NewTag) {
			return false
		}
	} else if plan.Operation != "delete" || plan.NewTag != "" || plan.NewTagID != "" {
		return false
	}
	prev := ""
	for _, item := range plan.Items {
		if item.ObjectID <= prev || !validRelMDPath(item.Path) {
			return false
		}
		prev = item.ObjectID
		set, found := map[string]bool{}, false
		for _, tag := range item.Before {
			if !canonicalClientTag(tag) || set[tag] {
				return false
			}
			set[tag] = true
			found = found || tag == plan.OldTag
		}
		if !found {
			return false
		}
		delete(set, plan.OldTag)
		if plan.Operation == "rename" {
			set[plan.NewTag] = true
		}
		expected := make([]string, 0, len(set))
		for tag := range set {
			expected = append(expected, tag)
		}
		sort.Strings(expected)
		actual := append([]string(nil), item.After...)
		sort.Strings(actual)
		if !reflect.DeepEqual(expected, actual) {
			return false
		}
	}
	return true
}

func (c *Client) WriterTagsPlan(ctx context.Context, req WriterTagsPlanRequest) (WriterTagsPlan, error) {
	var empty WriterTagsPlan
	payload, err := validateJSONPayload(req, catalogschema.WriterTagsPlanRequestV1Alpha1, 128*1024)
	if err != nil {
		return empty, err
	}
	if !canonicalClientTag(req.OldTag) || (req.Operation == "rename" && (!canonicalClientTag(req.NewTag) || req.NewTag == req.OldTag)) {
		return empty, newError(CodeRequestInvalid, "Tag paths must be canonical", nil)
	}
	targets := map[string]string{}
	for _, t := range req.Targets {
		if _, exists := targets[t.ObjectID]; exists {
			return empty, newError(CodeRequestInvalid, "Tag targets must be unique", nil)
		}
		targets[t.ObjectID] = t.Revision
	}
	p, err := c.postWriterJSON(ctx, "/v1/writer/tags:plan", payload, nil)
	if err != nil {
		return empty, err
	}
	var plan WriterTagsPlan
	if err := decodeValidatedProjection(p, catalogschema.WriterTagsPlanV1Alpha1, &plan); err != nil {
		return empty, err
	}
	if p.Command != "writer.tags.plan" || plan.OperationID != req.OperationID || plan.Operation != req.Operation || plan.OldTag != req.OldTag || plan.NewTag != req.NewTag || len(plan.Items) != len(targets) || !validTagsPlan(plan) {
		return empty, newError(CodeUpstreamInvalidResponse, "Tag plan did not match its request", nil)
	}
	for _, item := range plan.Items {
		if targets[item.ObjectID] != item.Revision {
			return empty, newError(CodeUpstreamInvalidResponse, "Tag plan changed a fixed target", nil)
		}
	}
	return plan, nil
}

func (c *Client) WriterTagsApply(ctx context.Context, plan WriterTagsPlan, authorization string) (WriterTagsReceipt, error) {
	var empty WriterTagsReceipt
	payload, err := validateJSONPayload(map[string]any{"plan": plan, "authorization": authorization}, catalogschema.WriterTagsApplyRequestV1Alpha1, 128*1024)
	if err != nil {
		return empty, err
	}
	if !validTagsPlan(plan) {
		return empty, newError(CodeRequestInvalid, "Tag apply requires an unchanged consistent plan", nil)
	}
	p, err := c.postWriterJSON(ctx, "/v1/writer/tags:apply", payload, nil)
	if err != nil {
		if ambiguousMutationError(err) {
			return empty, writerOutcomeUnknown(plan.OperationID, err)
		}
		return empty, err
	}
	receipt, err := decodeTagsReceipt(p, "writer.tags.apply", plan.OperationID)
	if err == nil && receipt.RequestDigest != plan.PreviewDigest {
		err = newError(CodeUpstreamInvalidResponse, "Tag receipt digest changed", nil)
	}
	if err == nil && len(receipt.Result) > 0 {
		var res WriterTagsResult
		_ = json.Unmarshal(receipt.Result, &res)
		if len(res.Items) != len(plan.Items) {
			err = newError(CodeUpstreamInvalidResponse, "Tag receipt target count changed", nil)
		} else {
			for i, item := range res.Items {
				if item.ObjectID != plan.Items[i].ObjectID {
					err = newError(CodeUpstreamInvalidResponse, "Tag receipt target changed", nil)
					break
				}
			}
		}
	}
	if err != nil {
		return empty, writerOutcomeUnknown(plan.OperationID, err)
	}
	return receipt, nil
}

func (c *Client) WriterTagsLookup(ctx context.Context, operationID string) (WriterTagsReceipt, error) {
	payload, err := validateJSONPayload(map[string]any{"operation_id": operationID}, catalogschema.WriterTagsLookupRequestV1Alpha1, 2048)
	if err != nil {
		return WriterTagsReceipt{}, err
	}
	p, err := c.postWriterJSON(ctx, "/v1/writer/tags:lookup", payload, nil)
	if err != nil {
		return WriterTagsReceipt{}, err
	}
	return decodeTagsReceipt(p, "writer.tags.lookup", operationID)
}

func decodeTagsReceipt(p Projection, command, id string) (WriterTagsReceipt, error) {
	var r WriterTagsReceipt
	bad := func() (WriterTagsReceipt, error) {
		return WriterTagsReceipt{}, newError(CodeUpstreamInvalidResponse, "Tag receipt identity or state is inconsistent", nil)
	}
	if err := decodeValidatedProjection(p, catalogschema.WriterTagsReceiptV1Alpha1, &r); err != nil {
		return r, err
	}
	if p.Command != command || r.OperationID != id || !validTimestamps([]string{r.CreatedAt, r.UpdatedAt, r.AcceptedAt}, []string{r.ApplyingAt, r.CompletedAt}) {
		return bad()
	}
	unresolved := r.Status == "applying" || r.Status == "reconcile_required"
	if r.ReconcileRequired != unresolved || (unresolved && r.RequiredAction != "inspect_and_reconcile") || (!unresolved && r.RequiredAction != "") {
		return bad()
	}
	var res WriterTagsResult
	if len(r.Result) > 0 {
		if json.Unmarshal(r.Result, &res) != nil {
			return bad()
		}
		prev, pending := "", false
		for _, item := range res.Items {
			if item.ObjectID <= prev || item.OperationID != tagIdentity("tag-item-", id+"\x00"+item.ObjectID) || (item.Status == "succeeded" && pending) || (item.Status == "succeeded") != validSHA256Digest(item.RevisionAfter) {
				return bad()
			}
			prev, pending = item.ObjectID, pending || item.Status != "succeeded"
		}
	}
	if r.Status == "succeeded" {
		var proof WriterTagsResult
		if r.Error != nil || r.ApplyingAt == "" || r.CompletedAt == "" || len(res.Items) == 0 || len(r.Receipt) == 0 || json.Unmarshal(r.Receipt, &proof) != nil || !reflect.DeepEqual(res, proof) {
			return bad()
		}
		for _, item := range res.Items {
			if item.Status != "succeeded" {
				return bad()
			}
		}
	} else if len(r.Receipt) > 0 {
		return bad()
	}
	if (r.Status == "accepted" && (len(r.Result) > 0 || r.ApplyingAt != "" || r.CompletedAt != "" || r.Error != nil)) || (r.Status == "applying" && r.CompletedAt != "") {
		return bad()
	}
	return r, nil
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
