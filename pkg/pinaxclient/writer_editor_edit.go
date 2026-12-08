package pinaxclient

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

const WriterEditorEditProposalSchemaV1Alpha1 = catalogschema.WriterEditorEditProposalV1Alpha1

// WriterEditorEditRequest identifies the exact live note and the operation
// used to save and recover its replacement Markdown body.
type WriterEditorEditRequest struct {
	ObjectID         string `json:"object_id"`
	ExpectedRevision string `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
	Body             string `json:"body"`
}

// WriterEditorEditProposal is the exact preview to render and return to the
// same supervised session after the user confirms the edit.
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

func validEditorBody(body string) bool {
	return len(body) <= catalogschema.WriterMaxBodyBytes && utf8.ValidString(body) && !strings.ContainsRune(body, 0)
}

func validateEditorApplyPayload(value any, schema string, maxRequestBytes int64) error {
	wire, err := json.Marshal(value)
	if err != nil || len(wire) > 128*1024 || int64(len(wire)) > maxRequestBytes {
		return newError(CodeRequestInvalid, "Desktop edit request exceeds its transport budget", nil)
	}
	var raw any
	if json.Unmarshal(wire, &raw) != nil || catalogschema.ValidatePayload(catalogschema.Default(), schema, raw) != nil {
		return newError(CodeRequestInvalid, "Desktop edit request violates its schema", nil)
	}
	return nil
}

// WriterEditorEditPropose previews a replacement body without writing.
func (c *Client) WriterEditorEditPropose(ctx context.Context, req WriterEditorEditRequest) (WriterEditorEditProposal, error) {
	var p WriterEditorEditProposal
	if !validEditorBody(req.Body) {
		return p, newError(CodeRequestInvalid, "Desktop edit requires a bounded UTF-8 body", nil)
	}
	if err := validateEditorApplyPayload(req, catalogschema.WriterEditorEditProposeRequestV1Alpha1, c.maxRequestBytes); err != nil {
		return p, err
	}
	projection, err := c.postWriterJSON(ctx, "/v1/writer/proposals", req, nil)
	if err != nil {
		return p, err
	}
	if err = validateDailyProjection(projection, catalogschema.WriterEditorEditProposalV1Alpha1, &p); err != nil {
		return WriterEditorEditProposal{}, err
	}
	if projection.Command != "writer.propose" || p.ObjectID != req.ObjectID || p.ExpectedRevision != req.ExpectedRevision || p.IdempotencyKey != req.IdempotencyKey || p.After != req.Body || !validEditorBody(p.Before) || !validDailyPreview(WriterDailyProposal{Path: p.Path, After: p.After}) {
		return WriterEditorEditProposal{}, newError(CodeUpstreamInvalidResponse, "Desktop edit proposal did not match the original request", nil)
	}
	return p, nil
}

// WriterEditorEditApply submits an unchanged desktop preview after host
// confirmation. The client preserves the operation identity on ambiguity and
// leaves explicit replay to the host.
func (c *Client) WriterEditorEditApply(ctx context.Context, proposal WriterEditorEditProposal, authorization string) (WriterApplyReceipt, error) {
	var empty WriterApplyReceipt
	if !validEditorBody(proposal.Before) || !validDailyPreview(WriterDailyProposal{Path: proposal.Path, After: proposal.After}) {
		return empty, newError(CodeRequestInvalid, "Desktop apply requires an unchanged bounded proposal", nil)
	}
	payload := map[string]any{"proposal": proposal, "authorization": authorization}
	if err := validateEditorApplyPayload(payload, catalogschema.WriterEditorEditApplyRequestV1Alpha1, c.maxRequestBytes); err != nil {
		return empty, err
	}
	projection, err := c.postWriterJSON(ctx, "/v1/writer/proposals:apply", payload, nil)
	if err != nil {
		if ambiguousMutationError(err) {
			return empty, writerOutcomeUnknown(proposal.IdempotencyKey, err)
		}
		var rejected *Error
		if errors.As(err, &rejected) && rejected.Code == "revision_conflict" && rejected.Facts["reconcile_required"] == "true" {
			return empty, withOperationReconcile(rejected, proposal.IdempotencyKey)
		}
		return empty, err
	}
	var receipt WriterApplyReceipt
	if err = validateDailyProjection(projection, catalogschema.WriterApplyReceiptV1Alpha1, &receipt); err != nil {
		return empty, writerOutcomeUnknown(proposal.IdempotencyKey, err)
	}
	if projection.Command != "writer.apply" || receipt.OperationID != proposal.IdempotencyKey || receipt.CapabilityID != "writer.apply" || receipt.BindingID != "rest.writer.apply" || receipt.RequestDigest != proposal.PreviewDigest || receipt.RevisionBefore != proposal.ExpectedRevision || !validEditorEditProof(proposal, receipt) {
		return empty, writerOutcomeUnknown(proposal.IdempotencyKey, newError(CodeUpstreamInvalidResponse, "Desktop edit receipt did not match the original proposal", nil))
	}
	return receipt, nil
}

func validEditorEditProof(proposal WriterEditorEditProposal, receipt WriterApplyReceipt) bool {
	if receipt.Status != "succeeded" {
		return receipt.RevisionAfter == "" && len(receipt.Receipt) == 0
	}
	var result struct {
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
	return json.Unmarshal(receipt.Result, &result) == nil && result.NoteID == proposal.ObjectID && result.Path == proposal.Path &&
		result.ContentDigest == receipt.RevisionAfter && validSHA256Digest(receipt.RevisionAfter) && validSHA256Digest(result.RecordDigest) &&
		json.Unmarshal(receipt.Receipt, &proof) == nil && proof.OperationID == proposal.IdempotencyKey && proof.Snapshot == receipt.ReceiptRef &&
		strings.HasPrefix(receipt.ReceiptRef, "snapshot:") && len(receipt.ReceiptRef) > len("snapshot:") && proof.RecordEventID != "" &&
		receipt.ResourceRef == "pinax://note/"+proposal.ObjectID && receipt.Error == nil && !receipt.ReconcileRequired && !receipt.Retryable && !receipt.ReplaySafe
}
