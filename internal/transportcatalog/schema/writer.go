package schema

const (
	WriterChangeV1Alpha1                   = "pinax.writer.change.v1alpha1"
	WriterProposalPreviewV1Alpha1          = "pinax.writer.proposal_preview.v1alpha1"
	WriterApplyReceiptV1Alpha1             = "pinax.writer.apply_receipt.v1alpha1"
	WriterCaptureReceiptV1Alpha1           = "pinax.writer.capture_receipt.v1alpha1"
	WriterOrganizePlanV1Alpha1             = "pinax.writer.organize_plan.v1alpha1"
	WriterOrganizeApplyReceiptV1Alpha1     = "pinax.writer.organize_apply_receipt.v1alpha1"
	WriterCaptureRequestV1Alpha1           = "pinax.writer.capture.request.v1alpha1"
	WriterProposeRequestV1Alpha1           = "pinax.writer.propose.request.v1alpha1"
	WriterApplyRequestV1Alpha1             = "pinax.writer.apply.request.v1alpha1"
	WriterOrganizePlanRequestV1Alpha1      = "pinax.writer.organize_plan.request.v1alpha1"
	WriterOrganizeApplyRequestV1Alpha1     = "pinax.writer.organize_apply.request.v1alpha1"
	WriterDailyProposeRequestV1Alpha1      = "pinax.writer.daily_propose.request.v1alpha1"
	WriterDailyProposalV1Alpha1            = "pinax.writer.daily_proposal.v1alpha1"
	WriterDailyApplyRequestV1Alpha1        = "pinax.writer.daily_apply.request.v1alpha1"
	WriterDailyEditorSourceRequestV1Alpha1 = "pinax.writer.daily_editor_source.request.v1alpha1"
	WriterDailyEditProposeRequestV1Alpha1  = "pinax.writer.daily_edit_propose.request.v1alpha1"
	WriterDailyEditProposalV1Alpha1        = "pinax.writer.daily_edit_proposal.v1alpha1"
	WriterDailyEditApplyRequestV1Alpha1    = "pinax.writer.daily_edit_apply.request.v1alpha1"
	WriterEditorEditProposeRequestV1Alpha1 = "pinax.writer.editor_edit_propose.request.v1alpha1"
	WriterEditorEditProposalV1Alpha1       = "pinax.writer.editor_edit_proposal.v1alpha1"
	WriterEditorEditApplyRequestV1Alpha1   = "pinax.writer.editor_edit_apply.request.v1alpha1"
	WriterEditorSourceV1Alpha1             = "pinax.writer.editor_source.v1alpha1"
	WriterEditorSourceRequestV1Alpha1      = "pinax.writer.editor_source.request.v1alpha1"
	WriterTagsPlanRequestV1Alpha1          = "pinax.writer.tags_plan.request.v1alpha1"
	WriterTagsPlanV1Alpha1                 = "pinax.writer.tags_plan.v1alpha1"
	WriterTagsApplyRequestV1Alpha1         = "pinax.writer.tags_apply.request.v1alpha1"
	WriterTagsLookupRequestV1Alpha1        = "pinax.writer.tags_lookup.request.v1alpha1"
	WriterTagsReceiptV1Alpha1              = "pinax.writer.tags_receipt.v1alpha1"

	WriterScopeCapture   = "writer.capture"
	WriterScopeEditor    = "writer.editor"
	WriterScopeOrganizer = "writer.organizer"

	WriterMaxBodyBytes           = 64 * 1024
	WriterTitleMaxBytes          = 512
	WriterRefMaxLength           = 512
	WriterOperationIDMaxLength   = 128
	WriterPreviewDigestMaxLength = 80
	WriterRevisionMaxLength      = 80
	WriterTagsMaxItems           = 32
	WriterTagMaxLength           = 128
	WriterSlugMaxLength          = 128
	WriterPlanIDMaxLength        = 128
	WriterSnapshotMessageMaxLen  = 512
	WriterPlanNoteRefsMaxItems   = 100
	WriterPlanNoteRefMaxLength   = 512
)

func writerDigestValue() M {
	return M{"type": "string", "pattern": "^sha256:[0-9a-f]{64}$", "maxLength": WriterPreviewDigestMaxLength}
}

func withEditorForm(legacy Definition, editorID string) Definition {
	return def(legacy.ID, M{"oneOf": []any{legacy.Schema, ref(editorID)}})
}

func writerDefinitions() []Definition {
	status := en("accepted", "applying", "succeeded", "failed", "reconcile_required")
	auth := en("explicit_instruction", "reviewed_proposal")
	dig := writerDigestValue()
	body := strMax(WriterMaxBodyBytes)
	op := opID()
	id256 := strLen(1, 256)
	tz := strLen(1, 128)
	key := strPat("^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$")
	tag := strLen(1, 512)
	tagID := strPat("^tag-v1:[a-f0-9]{64}$")
	tagsArr := arrMax(32, tag)
	receiptReq := []string{"schema_version", "operation_id", "status", "retryable", "replay_safe", "reconcile_required", "created_at", "updated_at", "accepted_at"}

	dailyChange := obj(M{"operation_id": op, "action": cs("replace"), "note_ref": strLen(1, 512), "expected_revision": dig, "body": body}, "operation_id", "action", "note_ref", "expected_revision")
	dailyPreview := obj(M{"change": dailyChange, "preview_digest": dig, "path": strLen(1, 512), "before": body, "after": body, "state": cs("preview")}, "change", "preview_digest", "path", "before", "after", "state")

	tagTarget := obj(M{"object_id": id256, "revision": dig}, "object_id", "revision")
	tagItem := obj(M{"object_id": id256, "revision": dig, "path": strLen(1, 512), "before": tagsArr, "after": tagsArr}, "object_id", "revision", "path", "before", "after")
	tagReqBranch := func(kind string) M {
		next := M{"const": ""}
		if kind == "rename" {
			next = tag
		}
		return obj(M{"operation_id": op, "operation": cs(kind), "old_tag": tag, "new_tag": next, "targets": arrRange(1, 32, tagTarget)}, "operation_id", "operation", "old_tag", "new_tag", "targets")
	}
	tagPlanBranch := func(kind string) M {
		next, nextID := M{"const": ""}, M{"const": ""}
		if kind == "rename" {
			next, nextID = tag, tagID
		}
		return obj(M{"schema_version": cs(WriterTagsPlanV1Alpha1), "operation_id": op, "operation": cs(kind), "old_tag": tag, "old_tag_id": tagID, "new_tag": next, "new_tag_id": nextID, "items": arrRange(1, 32, tagItem), "preview_digest": dig}, "schema_version", "operation_id", "operation", "old_tag", "old_tag_id", "new_tag", "new_tag_id", "items", "preview_digest")
	}
	tagRes := obj(M{"items": arrRange(1, 32, obj(M{"object_id": id256, "operation_id": op, "status": en("not_started", "unknown", "accepted", "applying", "succeeded", "failed", "reconcile_required"), "revision_after": dig}, "object_id", "operation_id", "status"))}, "items")

	return []Definition{
		def(WriterChangeV1Alpha1, obj(M{"operation_id": strMax(WriterOperationIDMaxLength), "action": en("create", "append", "replace", "tags", "archive"), "note_ref": strMax(WriterRefMaxLength), "expected_revision": strMax(WriterRevisionMaxLength), "title": strMax(WriterTitleMaxBytes), "body": M{"type": "string", "maxLength": WriterMaxBodyBytes, "description": "Valid UTF-8 note text; NUL bytes are rejected."}, "dir": strMax(WriterRefMaxLength), "target_path": strMax(WriterRefMaxLength), "tags": arrMax(WriterTagsMaxItems, strMax(WriterTagMaxLength)), "tag_operation": en("add", "remove", "set"), "status": en("draft", "inbox")}, "action")),
		withEditorForm(def(WriterProposalPreviewV1Alpha1, obj(M{"schema_version": cs(WriterProposalPreviewV1Alpha1), "change": ref(WriterChangeV1Alpha1), "preview_digest": dig, "path": strMax(WriterRefMaxLength), "before": body, "after": body, "state": str()}, "schema_version", "change", "preview_digest", "path", "before", "after", "state")), WriterEditorEditProposalV1Alpha1),
		def(WriterApplyReceiptV1Alpha1, obj(M{"schema_version": cs(WriterApplyReceiptV1Alpha1), "operation_id": strLen(1, WriterOperationIDMaxLength), "capability_id": str(), "binding_id": str(), "request_digest": dig, "status": status, "retryable": bv(), "replay_safe": bv(), "reconcile_required": bv(), "required_action": str(), "result": M{"description": "Bounded apply result (path, note_id, authorization source)."}, "receipt": M{"description": "Bounded recovery receipt (snapshot, record_event_id)."}, "receipt_ref": str(), "resource_ref": str(), "revision_before": strMax(WriterRevisionMaxLength), "revision_after": strMax(WriterRevisionMaxLength), "error": ref(ErrorV1), "created_at": dt(), "updated_at": dt(), "accepted_at": dt(), "applying_at": dt(), "completed_at": dt()}, receiptReq...)),
		def(WriterCaptureReceiptV1Alpha1, obj(M{"schema_version": cs(WriterCaptureReceiptV1Alpha1), "operation_id": strLen(1, WriterOperationIDMaxLength), "capability_id": str(), "binding_id": str(), "status": status, "retryable": bv(), "replay_safe": bv(), "reconcile_required": bv(), "note_id": str(), "path": strMax(WriterRefMaxLength), "record_event_id": str(), "revision_after": strMax(WriterRevisionMaxLength), "resource_ref": str(), "error": ref(ErrorV1), "created_at": dt(), "updated_at": dt(), "accepted_at": dt()}, receiptReq...)),
		def(WriterOrganizePlanV1Alpha1, obj(M{"schema_version": cs(WriterOrganizePlanV1Alpha1), "plan_id": strLen(1, WriterPlanIDMaxLength), "status": str(), "created_at": dt(), "expires_at": dt(), "operation_count": intMin(0), "operations": arr(obj(M{"operation_id": strMax(WriterOperationIDMaxLength), "object_id": str(), "kind": str(), "mode": str(), "risk": str(), "path": strMax(WriterRefMaxLength)}, "operation_id", "kind"))}, "schema_version", "plan_id", "status", "created_at", "expires_at", "operation_count", "operations")),
		def(WriterOrganizeApplyReceiptV1Alpha1, obj(M{"schema_version": cs(WriterOrganizeApplyReceiptV1Alpha1), "operation_id": strLen(1, WriterOperationIDMaxLength), "plan_id": strLen(1, WriterPlanIDMaxLength), "capability_id": str(), "binding_id": str(), "status": status, "retryable": bv(), "replay_safe": bv(), "reconcile_required": bv(), "snapshot_id": str(), "resource_ref": str(), "error": ref(ErrorV1), "created_at": dt(), "updated_at": dt(), "accepted_at": dt()}, append(append([]string(nil), receiptReq...), "plan_id")...)),
		req(WriterCaptureRequestV1Alpha1, M{"title": M{"type": "string", "minLength": 1, "maxLength": WriterTitleMaxBytes, "description": "Single line; CR/LF/NUL are rejected."}, "body": M{"type": "string", "maxLength": WriterMaxBodyBytes, "description": "Valid UTF-8 capture body; NUL bytes are rejected."}, "tags": arrMax(WriterTagsMaxItems, strMax(WriterTagMaxLength)), "slug": strMax(WriterSlugMaxLength), "dir": strMax(WriterRefMaxLength)}, "title"),
		withEditorForm(req(WriterProposeRequestV1Alpha1, M{"change": ref(WriterChangeV1Alpha1)}, "change"), WriterEditorEditProposeRequestV1Alpha1),
		withEditorForm(req(WriterApplyRequestV1Alpha1, M{"change": ref(WriterChangeV1Alpha1), "preview_digest": dig, "authorization": auth}, "change", "preview_digest", "authorization"), WriterEditorEditApplyRequestV1Alpha1),
		req(WriterOrganizePlanRequestV1Alpha1, M{"note_refs": M{"type": "array", "minItems": 1, "maxItems": WriterPlanNoteRefsMaxItems, "items": strLen(1, WriterPlanNoteRefMaxLength), "description": "Scoped plan when present; whole-vault plan when omitted."}}),
		req(WriterOrganizeApplyRequestV1Alpha1, M{"plan_id": M{"type": "string", "minLength": 1, "maxLength": WriterPlanIDMaxLength, "description": "Applied as-is; the plan id is never rebased by the request."}, "snapshot_message": strMax(WriterSnapshotMessageMaxLen), "allow_stale": bv()}, "plan_id"),
		req(WriterEditorEditProposeRequestV1Alpha1, M{"object_id": id256, "expected_revision": dig, "idempotency_key": key, "body": body}, "object_id", "expected_revision", "idempotency_key", "body"),
		def(WriterEditorEditProposalV1Alpha1, obj(M{"schema_version": cs(WriterEditorEditProposalV1Alpha1), "object_id": id256, "expected_revision": dig, "idempotency_key": key, "path": strLen(1, WriterRefMaxLength), "before": body, "after": body, "preview_digest": dig}, "schema_version", "object_id", "expected_revision", "idempotency_key", "path", "before", "after", "preview_digest")),
		req(WriterEditorEditApplyRequestV1Alpha1, M{"proposal": ref(WriterEditorEditProposalV1Alpha1), "authorization": auth}, "proposal", "authorization"),
		def(WriterEditorSourceRequestV1Alpha1, obj(M{"object_id": id256, "revision": dig}, "object_id", "revision")),
		def(WriterEditorSourceV1Alpha1, obj(M{"schema_version": cs(WriterEditorSourceV1Alpha1), "object_id": id256, "revision": dig, "body": body, "body_digest": dig, "editable": bv(), "readonly_reason": en("none", "frontmatter_unsupported"), "frontmatter_protected": M{"type": "boolean", "const": true}, "protected_metadata": obj(M{"note_id": str(), "title": str(), "tags": sa(), "status": str(), "kind": str()}, "note_id", "title", "tags", "status", "kind"), "budget": obj(M{"max_source_bytes": ci(WriterMaxBodyBytes), "max_body_bytes": ci(WriterMaxBodyBytes), "source_bytes": intRange(0, WriterMaxBodyBytes), "body_bytes": intRange(0, WriterMaxBodyBytes)}, "max_source_bytes", "max_body_bytes", "source_bytes", "body_bytes")}, "schema_version", "object_id", "revision", "body", "body_digest", "editable", "readonly_reason", "frontmatter_protected", "protected_metadata", "budget")),
		def(WriterDailyProposeRequestV1Alpha1, obj(M{"date": dateStr(), "timezone": tz, "operation_id": op}, "date", "timezone", "operation_id")),
		def(WriterDailyProposalV1Alpha1, obj(M{"schema_version": cs(WriterDailyProposalV1Alpha1), "date": dateStr(), "timezone": tz, "operation_id": op, "object_id": strPat("^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"), "path": strLen(1, 512), "title": strLen(1, 512), "before": cs(""), "after": body, "template_digest": dig, "preview_digest": dig, "created_at": dt(), "binding_id": id256, "frontmatter_protected": M{"type": "boolean", "const": true}}, "schema_version", "date", "timezone", "operation_id", "object_id", "path", "title", "before", "after", "template_digest", "preview_digest", "created_at", "binding_id", "frontmatter_protected")),
		def(WriterDailyApplyRequestV1Alpha1, obj(M{"proposal": ref(WriterDailyProposalV1Alpha1), "authorization": auth}, "proposal", "authorization")),
		def(WriterDailyEditorSourceRequestV1Alpha1, obj(M{"date": dateStr(), "timezone": tz, "object_id": id256, "revision": dig}, "date", "timezone", "object_id", "revision")),
		def(WriterDailyEditProposeRequestV1Alpha1, obj(M{"date": dateStr(), "timezone": tz, "object_id": id256, "revision": dig, "operation_id": op, "body": body}, "date", "timezone", "object_id", "revision", "operation_id", "body")),
		def(WriterDailyEditProposalV1Alpha1, obj(M{"schema_version": cs(WriterDailyEditProposalV1Alpha1), "date": dateStr(), "timezone": tz, "object_id": id256, "preview": dailyPreview, "preview_digest": dig}, "schema_version", "date", "timezone", "object_id", "preview", "preview_digest")),
		def(WriterDailyEditApplyRequestV1Alpha1, obj(M{"proposal": ref(WriterDailyEditProposalV1Alpha1), "authorization": auth}, "proposal", "authorization")),
		def(WriterTagsPlanRequestV1Alpha1, M{"oneOf": []any{tagReqBranch("rename"), tagReqBranch("delete")}}),
		def(WriterTagsPlanV1Alpha1, M{"oneOf": []any{tagPlanBranch("rename"), tagPlanBranch("delete")}}),
		def(WriterTagsApplyRequestV1Alpha1, obj(M{"plan": ref(WriterTagsPlanV1Alpha1), "authorization": auth}, "plan", "authorization")),
		def(WriterTagsLookupRequestV1Alpha1, obj(M{"operation_id": op}, "operation_id")),
		def(WriterTagsReceiptV1Alpha1, obj(M{"schema_version": cs(WriterTagsReceiptV1Alpha1), "operation_id": op, "capability_id": cs("writer.tags.apply"), "binding_id": cs("rest.writer.tags.apply"), "request_digest": dig, "status": status, "retryable": M{"const": false}, "replay_safe": M{"const": false}, "reconcile_required": bv(), "required_action": cs("inspect_and_reconcile"), "result": tagRes, "receipt": tagRes, "error": obj(M{"code": strLen(1, 128), "message": strLen(1, 512)}, "code", "message"), "created_at": dt(), "updated_at": dt(), "accepted_at": dt(), "applying_at": dt(), "completed_at": dt()}, "schema_version", "operation_id", "capability_id", "binding_id", "request_digest", "status", "retryable", "replay_safe", "reconcile_required", "created_at", "updated_at", "accepted_at")),
	}
}
