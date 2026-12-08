package schema

const (
	WriterEditorEditProposeRequestV1Alpha1 = "pinax.writer.editor_edit_propose.request.v1alpha1"
	WriterEditorEditProposalV1Alpha1       = "pinax.writer.editor_edit_proposal.v1alpha1"
	WriterEditorEditApplyRequestV1Alpha1   = "pinax.writer.editor_edit_apply.request.v1alpha1"
)

func writerEditorEditDefinitions() []Definition {
	text := map[string]any{"type": "string", "maxLength": WriterMaxBodyBytes}
	key := map[string]any{"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$"}
	id := map[string]any{"type": "string", "minLength": 1, "maxLength": 256}
	return []Definition{
		request(WriterEditorEditProposeRequestV1Alpha1, map[string]any{
			"object_id":         id,
			"expected_revision": writerDigestValue(),
			"idempotency_key":   key,
			"body":              text,
		}, "object_id", "expected_revision", "idempotency_key", "body"),
		define(WriterEditorEditProposalV1Alpha1, closedObject(map[string]any{
			"schema_version":    constString(WriterEditorEditProposalV1Alpha1),
			"object_id":         id,
			"expected_revision": writerDigestValue(),
			"idempotency_key":   key,
			"path":              map[string]any{"type": "string", "minLength": 1, "maxLength": WriterRefMaxLength},
			"before":            text,
			"after":             text,
			"preview_digest":    writerDigestValue(),
		}, "schema_version", "object_id", "expected_revision", "idempotency_key", "path", "before", "after", "preview_digest")),
		request(WriterEditorEditApplyRequestV1Alpha1, map[string]any{
			"proposal":      refValue(WriterEditorEditProposalV1Alpha1),
			"authorization": enumValue("explicit_instruction", "reviewed_proposal"),
		}, "proposal", "authorization"),
	}
}

// Keep the original wire form as a closed branch for existing clients.
func withEditorForm(legacy Definition, editorID string) Definition {
	return define(legacy.ID, map[string]any{"oneOf": []any{legacy.Schema, refValue(editorID)}})
}
