package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

const writerBodyMaxBytes int64 = 128 * 1024

var (
	dailyWriterScopes    = []string{app.WriterScopeEditor, app.ReaderScopeBody, app.ReaderScopeMetadata}
	writerErrorStatusMap = map[string]int{
		"insufficient_scope": 403, "writer_disabled": 403, "write_disabled": 403, "unsafe_path": 403,
		"operation_identity_required": 400, "writer_request_invalid": 400, "approval_required": 400, "authorization_required": 400,
		"change_invalid": 400, "body_invalid": 400, "title_invalid": 400, "action_unsupported": 400,
		"organize_selection_invalid": 400, "scoped_plan_override_forbidden": 400, "organize_plan_schema_invalid": 400, "reader_request_invalid": 400,
		"revision_conflict": 409, "idempotency_conflict": 409, "preview_mismatch": 409, "source_changed": 409, "organize_plan_not_planned": 409,
		"reconcile_required": 409, "daily_exists": 409, "lock_held": 409, "note_identity_ambiguous": 409,
		"operation_store_unavailable": 503, "outcome_unknown": 503,
		"plan_not_found": 404, "note_not_found": 404, "operation_not_found": 404,
		"snapshot_required": 412, "plan_stale": 412, "plan_save_failed": 500,
		"template_unsupported": 422, "reader_unsupported": 422, "frontmatter_unsupported": 422, "body_too_large": 413,
	}
)

func (s *Server) writerAuth(w http.ResponseWriter, r *http.Request) bool {
	return s.supervisedAuth(w, r, "writer_disabled", "The supervised writer surface is not enabled on this server", "Writer routes only allow local access", "writer.capture")
}

func (s *Server) requireWriterScopes(w http.ResponseWriter, r *http.Request, cmd string, scopes ...string) *ReaderSession {
	sess := s.readerSessionFromRequest(r)
	if sess == nil {
		writeWriterError(w, r, cmd, app.ReaderError("insufficient_scope", "the writer surface requires an authorized supervised session", ""), 403)
		return nil
	}
	for _, sc := range scopes {
		if !sess.HasScope(sc) {
			writeWriterError(w, r, cmd, app.ReaderError("insufficient_scope", "this endpoint requires the "+sc+" scope", ""), 403)
			return nil
		}
	}
	return sess
}

func (s *Server) prepareWriterPOST(w http.ResponseWriter, r *http.Request, cmd, schemaID string, noQuery, strictJSON bool, maxBytes int64, scopes ...string) (*ReaderSession, map[string]any, bool) {
	if r.Method != http.MethodPost {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "method_not_allowed", Message: "Writer routes accept POST only"}, 405)
		return nil, nil, false
	}
	if !s.writerAuth(w, r) {
		return nil, nil, false
	}
	sess := s.requireWriterScopes(w, r, cmd, scopes...)
	if sess == nil {
		return nil, nil, false
	}
	if noQuery && (r.URL.RawQuery != "" || r.URL.ForceQuery) {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: "Writer route does not accept query fields"}, 400)
		return nil, nil, false
	}
	doc, ok := decodeWriterJSON(w, r, cmd, schemaID, maxBytes, strictJSON)
	return sess, doc, ok
}

func (s *Server) writerDataPOST(w http.ResponseWriter, r *http.Request, cmd, schemaID, summary string, noQuery, strictJSON bool, maxBytes int64, scopes []string, fn func(*ReaderSession, map[string]any) (any, error)) {
	sess, doc, ok := s.prepareWriterPOST(w, r, cmd, schemaID, noQuery, strictJSON, maxBytes, scopes...)
	if !ok {
		return
	}
	data, err := fn(sess, doc)
	p := domain.NewProjection(cmd, summary)
	p.Data = data
	writeWriterProjection(w, cmd, p, err)
}

func (s *Server) writerReceiptPOST(w http.ResponseWriter, r *http.Request, cmd, reqSchema, respSchema, summary string, errStatus int, noQuery, strictJSON bool, maxBytes int64, scopes []string, fn func(*ReaderSession, map[string]any) (operation.View, error)) {
	sess, doc, ok := s.prepareWriterPOST(w, r, cmd, reqSchema, noQuery, strictJSON, maxBytes, scopes...)
	if !ok {
		return
	}
	view, err := fn(sess, doc)
	if err != nil {
		writeWriterProjection(w, cmd, domain.Projection{}, err)
		return
	}
	writeValidatedReceipt(w, r, cmd, summary, respSchema, view, errStatus, nil)
}

func writeWriterError(w http.ResponseWriter, _ *http.Request, cmd string, err *domain.CommandError, status int) {
	w.Header().Set("Cache-Control", "private, no-store")
	writeProjectionStatus(w, domain.NewErrorProjection(cmd, normalizeWriterError(cmd, err)), status)
}

func writerErrorStatus(code string) int {
	if s, ok := writerErrorStatusMap[code]; ok {
		return s
	}
	return 503
}

func normalizeWriterError(_ string, err *domain.CommandError) *domain.CommandError {
	return err
}

func writerCommandError(err error) (bool, *domain.CommandError) {
	var ce *domain.CommandError
	if errors.As(err, &ce) {
		return true, ce
	}
	var oe *operation.Error
	if errors.As(err, &oe) {
		if m, ok := map[operation.ErrorCode]domain.CommandError{
			operation.CodeIdentityRequired:    {Code: "operation_identity_required", Message: "Writer operation identity is required"},
			operation.CodeIdempotencyConflict: {Code: "idempotency_conflict", Message: "Idempotency identity conflicts with an existing operation"},
			operation.CodeNotFound:            {Code: "operation_not_found", Message: "Operation was not found"},
		}[oe.Code]; ok {
			return true, &m
		}
		return true, &domain.CommandError{Code: "operation_store_unavailable", Message: "Operation store failed"}
	}
	return false, nil
}

func writeWriterProjection(w http.ResponseWriter, cmd string, p domain.Projection, err error) {
	w.Header().Set("Cache-Control", "private, no-store")
	if err == nil {
		writeProjectionStatus(w, p, 200)
		return
	}
	var conflict *app.WriterRevisionConflict
	if errors.As(err, &conflict) {
		ep := domain.NewErrorProjection(cmd, conflict.CommandError)
		ep.Facts["current_revision"] = conflict.CurrentRevision
		if conflict.OperationID != "" {
			ep.Facts["operation_id"], ep.Facts["reconcile_required"] = conflict.OperationID, "true"
		}
		writeProjectionStatus(w, ep, 409)
		return
	}
	if p.Error != nil && p.Command == cmd {
		p.Error = normalizeWriterError(cmd, p.Error)
		writeProjectionStatus(w, p, writerErrorStatus(p.Error.Code))
		return
	}
	if known, ce := writerCommandError(err); known {
		ce = normalizeWriterError(cmd, ce)
		writeProjectionStatus(w, domain.NewErrorProjection(cmd, ce), writerErrorStatus(ce.Code))
		return
	}
	writeProjectionStatus(w, domain.NewErrorProjection(cmd, &domain.CommandError{Code: "writer_unavailable", Message: "Writer request failed"}), 503)
}

func decodeWriterJSON(w http.ResponseWriter, r *http.Request, cmd, schemaID string, maxBytes int64, strictJSON bool) (map[string]any, bool) {
	fail := func(msg, hint string) (map[string]any, bool) {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: msg, Hint: hint}, 400)
		return nil, false
	}
	if r.Body == nil {
		return fail("Writer request body is required", "")
	}
	if maxBytes <= 0 {
		maxBytes = writerBodyMaxBytes
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		return fail("Writer request body exceeds the bounded size", "")
	}
	if strictJSON && !validTagsJSON(raw) {
		return fail("Writer request body must be valid closed JSON", "")
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return fail("Writer request body must be valid JSON", "")
	}
	if err := catalogschema.ValidatePayload(catalogschema.Default(), schemaID, value); err != nil {
		return fail("Writer request violates the frozen contract", err.Error())
	}
	doc, _ := value.(map[string]any)
	if _, legacy := doc["change"]; !legacy && (cmd == "writer.propose" || cmd == "writer.apply") && (r.URL.ForceQuery || r.URL.RawQuery != "" || !validTagsJSON(raw)) {
		return fail("Desktop writer requires closed JSON without query fields", "")
	}
	return doc, true
}

func stringField(doc map[string]any, k string) string { v, _ := doc[k].(string); return v }

func unmarshalSubfield[T any](doc map[string]any, key string) (T, error) {
	var out T
	raw, err := json.Marshal(doc[key])
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

func validateMapSchema(schemaID string, m map[string]any) error {
	enc, err := json.Marshal(m)
	var dec any
	if err != nil || json.Unmarshal(enc, &dec) != nil {
		return err
	}
	return catalogschema.ValidatePayload(catalogschema.Default(), schemaID, dec)
}

func writeValidatedReceipt(w http.ResponseWriter, r *http.Request, cmd, summary, schemaID string, view operation.View, errStatus int, facts map[string]string) {
	raw, err := json.Marshal(view)
	receipt := map[string]any{}
	if err == nil {
		err = json.Unmarshal(raw, &receipt)
	}
	receipt["schema_version"] = schemaID
	if err != nil || catalogschema.ValidatePayload(catalogschema.Default(), schemaID, receipt) != nil {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "operation_store_unavailable", Message: "Writer receipt violated its frozen contract"}, errStatus)
		return
	}
	p := domain.NewProjection(cmd, summary)
	for k, v := range facts {
		p.Facts[k] = v
	}
	p.Data = receipt
	writeWriterProjection(w, cmd, p, nil)
}

func (s *Server) handleWriterCapture(w http.ResponseWriter, r *http.Request) {
	const cmd = "writer.capture"
	sess, doc, ok := s.prepareWriterPOST(w, r, cmd, catalogschema.WriterCaptureRequestV1Alpha1, false, false, 0, app.WriterScopeCapture)
	if !ok {
		return
	}
	title := strings.TrimSpace(stringField(doc, "title"))
	if title == "" {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: "Writer capture title is required after trimming"}, 400)
		return
	}
	opID, idemKey := strings.TrimSpace(r.Header.Get("X-Pinax-Operation-ID")), strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if opID == "" || idemKey == "" {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "operation_identity_required", Message: "Writer capture requires X-Pinax-Operation-ID and Idempotency-Key", Hint: "Reuse the same identity to recover the receipt; never retry with a fresh identity"}, 400)
		return
	}
	id := app.WriterOperationAccess(sess.SessionID, sess.BindingID, sess.Scopes)
	id.OperationID, id.IdempotencyKey = opID, idemKey
	p, err := s.service.WriterCapture(r.Context(), app.WriterCaptureRequest{VaultPath: s.vault, Title: title, Body: strings.TrimSpace(stringField(doc, "body")), Tags: stringSliceParam(doc, "tags"), Slug: strings.TrimSpace(stringField(doc, "slug")), Dir: strings.TrimSpace(stringField(doc, "dir"))}, id)
	if err != nil {
		writeWriterProjection(w, cmd, p, err)
		return
	}
	view := map[string]any{}
	if data, ok := p.Data.(map[string]any); ok {
		if enc, err := json.Marshal(data["operation"]); err == nil {
			_ = json.Unmarshal(enc, &view)
		}
		for _, k := range []string{"note_id", "path", "record_event_id"} {
			if v, ok := data[k]; ok {
				view[k] = v
			}
		}
	}
	if ref := p.Facts["resource_ref"]; ref != "" {
		view["resource_ref"] = ref
	}
	receipt := map[string]any{"schema_version": catalogschema.WriterCaptureReceiptV1Alpha1}
	for _, f := range []string{"operation_id", "capability_id", "binding_id", "status", "retryable", "replay_safe", "reconcile_required", "note_id", "path", "record_event_id", "revision_after", "resource_ref", "error", "created_at", "updated_at", "accepted_at"} {
		if v, ok := view[f]; ok {
			receipt[f] = v
		}
	}
	if err := validateMapSchema(catalogschema.WriterCaptureReceiptV1Alpha1, receipt); err != nil {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "operation_store_unavailable", Message: "Writer capture receipt violated the frozen contract", Hint: err.Error()}, 500)
		return
	}
	resp := domain.NewProjection(cmd, "Writer capture applied.")
	for _, f := range []string{"operation_id", "operation_status", "idempotent_replay", "reconcile_required", "receipt_ref", "resource_ref"} {
		if v, ok := p.Facts[f]; ok {
			resp.Facts[f] = v
		}
	}
	resp.Data = receipt
	writeWriterProjection(w, cmd, resp, nil)
}

func (s *Server) handleWriterPropose(w http.ResponseWriter, r *http.Request) {
	const cmd = "writer.propose"
	_, doc, ok := s.prepareWriterPOST(w, r, cmd, catalogschema.WriterProposeRequestV1Alpha1, false, false, 0, app.WriterScopeEditor)
	if !ok {
		return
	}
	if _, legacy := doc["change"]; !legacy {
		if s.requireWriterScopes(w, r, cmd, app.ReaderScopeBody) == nil {
			return
		}
		preview, err := s.service.WriterEditorEditPropose(r.Context(), app.WriterEditorEditRequest{Source: app.WriterEditorSourceRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: stringField(doc, "object_id"), Revision: stringField(doc, "expected_revision")}, IdempotencyKey: stringField(doc, "idempotency_key"), Body: stringField(doc, "body"), PreviewSecret: s.readerCursorSecret()})
		p := domain.NewProjection(cmd, "Editor proposal prepared without mutation.")
		p.Data = preview
		writeWriterProjection(w, cmd, p, err)
		return
	}
	change, err := unmarshalSubfield[app.CollaborationChange](doc, "change")
	if err != nil {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: "Writer change could not be decoded"}, 400)
		return
	}
	preview, err := s.service.WriterPropose(r.Context(), s.vault, change)
	if err != nil {
		writeWriterProjection(w, cmd, domain.Projection{}, err)
		return
	}
	p := domain.NewProjection(cmd, "Writer proposal prepared.")
	p.Facts["preview_digest"], p.Facts["path"], p.Facts["state"] = preview.Digest, preview.Path, preview.State
	p.Data = map[string]any{"schema_version": catalogschema.WriterProposalPreviewV1Alpha1, "change": preview.Change, "preview_digest": preview.Digest, "path": preview.Path, "before": preview.Before, "after": preview.After, "state": preview.State}
	writeWriterProjection(w, cmd, p, nil)
}

func (s *Server) handleWriterApply(w http.ResponseWriter, r *http.Request) {
	const cmd = "writer.apply"
	sess, doc, ok := s.prepareWriterPOST(w, r, cmd, catalogschema.WriterApplyRequestV1Alpha1, false, false, 0, app.WriterScopeEditor)
	if !ok {
		return
	}
	var view operation.View
	var err error
	if _, legacy := doc["change"]; !legacy {
		if s.requireWriterScopes(w, r, cmd, app.ReaderScopeBody) == nil {
			return
		}
		preview, uerr := unmarshalSubfield[app.WriterEditorEditProposal](doc, "proposal")
		if uerr != nil {
			writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: "The desktop proposal is invalid"}, 400)
			return
		}
		view, err = s.service.WriterEditorEditApply(r.Context(), app.WriterEditorSourceRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r)}, s.readerCursorSecret(), preview, stringField(doc, "authorization"))
	} else {
		change, uerr := unmarshalSubfield[app.CollaborationChange](doc, "change")
		if uerr != nil {
			writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: "Writer change could not be decoded"}, 400)
			return
		}
		view, err = s.service.WriterApply(r.Context(), s.vault, change, stringField(doc, "preview_digest"), stringField(doc, "authorization"), app.WriterOperationAccess(sess.SessionID, sess.BindingID, sess.Scopes))
	}
	if err != nil {
		writeWriterProjection(w, cmd, domain.Projection{}, err)
		return
	}
	writeValidatedReceipt(w, r, cmd, "Writer proposal applied.", catalogschema.WriterApplyReceiptV1Alpha1, view, 500, map[string]string{
		"operation_id": view.OperationID, "operation_status": string(view.Status), "reconcile_required": strconv.FormatBool(view.ReconcileRequired),
		"receipt_ref": view.ReceiptRef, "resource_ref": view.ResourceRef, "revision_after": view.RevisionAfter,
	})
}

func (s *Server) handleWriterOrganizePlan(w http.ResponseWriter, r *http.Request) {
	const cmd = "writer.organize.plan"
	_, doc, ok := s.prepareWriterPOST(w, r, cmd, catalogschema.WriterOrganizePlanRequestV1Alpha1, false, false, 0, app.WriterScopeOrganizer)
	if !ok {
		return
	}
	p, err := s.service.WriterOrganizePlan(r.Context(), s.vault, stringSliceParam(doc, "note_refs"))
	if err != nil {
		writeWriterProjection(w, cmd, p, err)
		return
	}
	plan, ok := p.Data.(domain.OrganizePlan)
	if !ok {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "plan_save_failed", Message: "Writer organize plan could not be generated"}, 500)
		return
	}
	ops := make([]map[string]any, 0, len(plan.Operations))
	for _, op := range plan.Operations {
		ops = append(ops, map[string]any{"operation_id": op.OperationID, "object_id": op.ObjectID, "kind": op.Kind, "mode": op.Mode, "risk": op.Risk, "path": op.Path})
	}
	resp := domain.NewProjection(cmd, "Writer organize plan saved for host review.")
	resp.Facts["plan_id"], resp.Facts["operation_count"], resp.Facts["saved_path"] = plan.PlanID, strconv.Itoa(len(plan.Operations)), plan.SavedPath
	resp.Data = map[string]any{"schema_version": catalogschema.WriterOrganizePlanV1Alpha1, "plan_id": plan.PlanID, "status": plan.Status, "created_at": plan.CreatedAt, "expires_at": plan.ExpiresAt, "operation_count": len(plan.Operations), "operations": ops}
	writeWriterProjection(w, cmd, resp, nil)
}

func (s *Server) handleWriterOrganizeApply(w http.ResponseWriter, r *http.Request) {
	const cmd = "writer.organize.apply"
	_, doc, ok := s.prepareWriterPOST(w, r, cmd, catalogschema.WriterOrganizeApplyRequestV1Alpha1, false, false, 0, app.WriterScopeOrganizer)
	if !ok {
		return
	}
	p, err := s.service.WriterOrganizeApply(r.Context(), s.vault, stringField(doc, "plan_id"), stringField(doc, "snapshot_message"), boolParam(doc, "allow_stale"))
	if err != nil {
		writeWriterProjection(w, cmd, p, err)
		return
	}
	status := "succeeded"
	if p.Status == "partial" {
		status = "reconcile_required"
	} else if p.Status == "failed" {
		status = "failed"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	resp := domain.NewProjection(cmd, "Writer organize apply finished.")
	resp.Facts["plan_id"], resp.Facts["snapshot_id"], resp.Facts["operation_status"] = p.Facts["plan_id"], p.Facts["snapshot_id"], status
	resp.Data = map[string]any{
		"schema_version": catalogschema.WriterOrganizeApplyReceiptV1Alpha1, "operation_id": p.Facts["plan_id"], "plan_id": p.Facts["plan_id"],
		"status": status, "retryable": false, "replay_safe": true, "reconcile_required": status == "reconcile_required",
		"snapshot_id": p.Facts["snapshot_id"], "capability_id": cmd, "binding_id": "rest.writer.organize.apply", "created_at": now, "updated_at": now, "accepted_at": now,
	}
	writeWriterProjection(w, cmd, resp, nil)
}

func (s *Server) prepareWriterGET(w http.ResponseWriter, r *http.Request, cmd, methodMsg string, scopes ...string) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "method_not_allowed", Message: methodMsg}, 405)
		return false
	}
	return s.writerAuth(w, r) && s.requireWriterScopes(w, r, cmd, scopes...) != nil
}

func (s *Server) handleWriterEditorSource(w http.ResponseWriter, r *http.Request) {
	const cmd = "writer.editor_source"
	if !s.prepareWriterGET(w, r, cmd, "Editor source accepts GET only", app.WriterScopeEditor, app.ReaderScopeBody) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/writer/notes/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != "editor-source" {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "note_not_found", Message: "Editor source route was not found"}, 404)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) != 1 || len(q["revision"]) != 1 {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: "Editor source accepts one revision query parameter"}, 400)
		return
	}
	source, err := s.service.WriterEditorSource(r.Context(), app.WriterEditorSourceRequest{VaultPath: s.vault, ObjectID: parts[0], Revision: q.Get("revision"), Session: s.readerSessionInfo(r)})
	p := domain.NewProjection(cmd, "Editor source read at the requested revision.")
	p.Data = source
	writeWriterProjection(w, cmd, p, err)
}

func (s *Server) handleWriterDailyEditorSource(w http.ResponseWriter, r *http.Request) {
	const cmd = "writer.daily.editor_source"
	if !s.prepareWriterGET(w, r, cmd, "Daily source accepts GET only", dailyWriterScopes...) {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	payload, valid := map[string]any{}, err == nil && len(r.URL.RawQuery) <= 8192
	for k, list := range q {
		if len(list) != 1 {
			valid = false
		} else {
			payload[k] = list[0]
		}
	}
	if !valid || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.WriterDailyEditorSourceRequestV1Alpha1, payload) != nil {
		writeWriterError(w, r, cmd, &domain.CommandError{Code: "writer_request_invalid", Message: "Daily source requires a closed identity query"}, 400)
		return
	}
	source, err := s.service.WriterDailyEditorSource(r.Context(), app.WriterDailyEditorSourceRequest{Date: q.Get("date"), Timezone: q.Get("timezone"), Source: app.WriterEditorSourceRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: q.Get("object_id"), Revision: q.Get("revision")}})
	p := domain.NewProjection(cmd, "Daily editor source read without mutation.")
	p.Data = source
	writeWriterProjection(w, cmd, p, err)
}

func (s *Server) dailyReq(r *http.Request, opID, date, tz string) app.WriterDailyRequest {
	return app.WriterDailyRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), PreviewSecret: s.readerCursorSecret(), OperationID: opID, Date: date, Timezone: tz}
}
func (s *Server) tagsReq(r *http.Request, opID string) app.WriterTagsRequest {
	return app.WriterTagsRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), OperationID: opID, PreviewSecret: s.readerCursorSecret()}
}
func (s *Server) handleWriterDailyPropose(w http.ResponseWriter, r *http.Request) {
	s.writerDataPOST(w, r, "writer.daily.propose", catalogschema.WriterDailyProposeRequestV1Alpha1, "Daily creation proposal prepared without mutation.", true, false, 0, dailyWriterScopes, func(_ *ReaderSession, doc map[string]any) (any, error) {
		return s.service.WriterDailyPropose(r.Context(), s.dailyReq(r, stringField(doc, "operation_id"), stringField(doc, "date"), stringField(doc, "timezone")))
	})
}
func (s *Server) handleWriterDailyApply(w http.ResponseWriter, r *http.Request) {
	s.writerReceiptPOST(w, r, "writer.daily.apply", catalogschema.WriterDailyApplyRequestV1Alpha1, catalogschema.WriterApplyReceiptV1Alpha1, "Daily creation operation returned.", 503, true, false, 0, dailyWriterScopes, func(_ *ReaderSession, doc map[string]any) (operation.View, error) {
		preview, err := unmarshalSubfield[app.WriterDailyProposal](doc, "proposal")
		if err != nil {
			return operation.View{}, err
		}
		return s.service.WriterDailyApply(r.Context(), s.dailyReq(r, preview.OperationID, preview.Date, preview.Timezone), preview, stringField(doc, "authorization"))
	})
}
func (s *Server) handleWriterDailyEditPropose(w http.ResponseWriter, r *http.Request) {
	s.writerDataPOST(w, r, "writer.daily.edit.propose", catalogschema.WriterDailyEditProposeRequestV1Alpha1, "Daily edit proposal prepared without mutation.", true, false, 0, dailyWriterScopes, func(_ *ReaderSession, doc map[string]any) (any, error) {
		return s.service.WriterDailyEditPropose(r.Context(), app.WriterDailyEditRequest{Daily: s.dailyReq(r, stringField(doc, "operation_id"), stringField(doc, "date"), stringField(doc, "timezone")), ObjectID: stringField(doc, "object_id"), Revision: stringField(doc, "revision"), Body: stringField(doc, "body")})
	})
}
func (s *Server) handleWriterDailyEditApply(w http.ResponseWriter, r *http.Request) {
	s.writerReceiptPOST(w, r, "writer.daily.edit", catalogschema.WriterDailyEditApplyRequestV1Alpha1, catalogschema.WriterApplyReceiptV1Alpha1, "Daily edit operation returned.", 503, true, false, 0, dailyWriterScopes, func(_ *ReaderSession, doc map[string]any) (operation.View, error) {
		proposal, err := unmarshalSubfield[app.WriterDailyEditProposal](doc, "proposal")
		if err != nil {
			return operation.View{}, err
		}
		return s.service.WriterDailyEditApply(r.Context(), s.dailyReq(r, proposal.Preview.Change.OperationID, proposal.Date, proposal.Timezone), proposal, stringField(doc, "authorization"))
	})
}
func (s *Server) handleWriterTagsPlan(w http.ResponseWriter, r *http.Request) {
	s.writerDataPOST(w, r, "writer.tags.plan", catalogschema.WriterTagsPlanRequestV1Alpha1, "Tag plan prepared without mutation.", true, true, writerBodyMaxBytes, dailyWriterScopes, func(_ *ReaderSession, doc map[string]any) (any, error) {
		targets, err := unmarshalSubfield[[]app.WriterTagTarget](doc, "targets")
		if err != nil {
			return nil, &domain.CommandError{Code: "writer_request_invalid", Message: "Invalid tag targets"}
		}
		return s.service.WriterTagsPlan(r.Context(), app.WriterTagsPlanRequest{Writer: s.tagsReq(r, stringField(doc, "operation_id")), Operation: stringField(doc, "operation"), OldTag: stringField(doc, "old_tag"), NewTag: stringField(doc, "new_tag"), Targets: targets})
	})
}
func (s *Server) handleWriterTagsApply(w http.ResponseWriter, r *http.Request) {
	s.writerReceiptPOST(w, r, "writer.tags.apply", catalogschema.WriterTagsApplyRequestV1Alpha1, catalogschema.WriterTagsReceiptV1Alpha1, "Original tag operation returned; inspect its status before treating it as complete.", 503, true, true, writerBodyMaxBytes, dailyWriterScopes, func(_ *ReaderSession, doc map[string]any) (operation.View, error) {
		plan, err := unmarshalSubfield[app.WriterTagsPlan](doc, "plan")
		if err != nil {
			return operation.View{}, &domain.CommandError{Code: "writer_request_invalid", Message: "Invalid tag plan"}
		}
		return s.service.WriterTagsApply(r.Context(), s.tagsReq(r, plan.OperationID), plan, stringField(doc, "authorization"))
	})
}
func (s *Server) handleWriterTagsLookup(w http.ResponseWriter, r *http.Request) {
	s.writerReceiptPOST(w, r, "writer.tags.lookup", catalogschema.WriterTagsLookupRequestV1Alpha1, catalogschema.WriterTagsReceiptV1Alpha1, "Original tag operation returned; inspect its status before treating it as complete.", 503, true, true, 2048, dailyWriterScopes, func(_ *ReaderSession, doc map[string]any) (operation.View, error) {
		return s.service.WriterTagsLookup(r.Context(), app.WriterTagsLookupRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), OperationID: stringField(doc, "operation_id")})
	})
}

func validTagsJSON(raw []byte) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	for i, inStr := 0, false; i < len(raw); i++ {
		if raw[i] == '"' {
			inStr = !inStr
		} else if inStr && raw[i] == '\\' {
			if i++; raw[i] == 'u' {
				v, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
				if err != nil || (v >= 0xdc00 && v <= 0xdfff) {
					return false
				}
				i += 4
				if v >= 0xd800 && v <= 0xdbff {
					if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
						return false
					}
					if low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16); err != nil || low < 0xdc00 || low > 0xdfff {
						return false
					}
					i += 6
				}
			}
		}
	}
	dec, budget := json.NewDecoder(bytes.NewReader(raw)), 16384
	dec.UseNumber()
	var walk func(int) bool
	walk = func(depth int) bool {
		if budget--; depth > 32 || budget < 0 {
			return false
		}
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return true
		}
		switch delim {
		case '{':
			for seen := map[string]bool{}; dec.More(); {
				k, err := dec.Token()
				if name, ok := k.(string); err != nil || !ok || seen[name] || !walk(depth+1) {
					return false
				} else {
					seen[name] = true
				}
			}
		case '[':
			for dec.More() {
				if !walk(depth + 1) {
					return false
				}
			}
		default:
			return false
		}
		_, err = dec.Token()
		return err == nil
	}
	if !walk(0) {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
