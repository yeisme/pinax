package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
)

func (s *Server) handleWriterEditorEditPropose(w http.ResponseWriter, r *http.Request, payload map[string]any) {
	const command = "writer.propose"
	if s.requireWriterScope(w, r, command, app.ReaderScopeBody) == nil {
		return
	}
	preview, err := s.service.WriterEditorEditPropose(r.Context(), app.WriterEditorEditRequest{
		Source:         app.WriterEditorSourceRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r), ObjectID: stringField(payload, "object_id"), Revision: stringField(payload, "expected_revision")},
		IdempotencyKey: stringField(payload, "idempotency_key"), Body: stringField(payload, "body"), PreviewSecret: s.readerCursorSecret(),
	})
	if err != nil {
		writeWriterEditorEditFailure(w, r, command, err)
		return
	}
	projection := domain.NewProjection(command, "Editor proposal prepared without mutation.")
	projection.Data = preview
	writeWriterProjection(w, command, projection, nil)
}

func (s *Server) handleWriterEditorEditApply(w http.ResponseWriter, r *http.Request, payload map[string]any) {
	const command = "writer.apply"
	if s.requireWriterScope(w, r, command, app.ReaderScopeBody) == nil {
		return
	}
	wire, err := json.Marshal(payload["proposal"])
	var preview app.WriterEditorEditProposal
	if err != nil || json.Unmarshal(wire, &preview) != nil {
		writeWriterError(w, r, command, &domain.CommandError{Code: "writer_request_invalid", Message: "The desktop proposal is invalid"}, http.StatusBadRequest)
		return
	}
	view, err := s.service.WriterEditorEditApply(r.Context(), app.WriterEditorSourceRequest{VaultPath: s.vault, Session: s.readerSessionInfo(r)}, s.readerCursorSecret(), preview, stringField(payload, "authorization"))
	if err != nil {
		writeWriterEditorEditFailure(w, r, command, err)
		return
	}
	writeWriterApplyReceipt(w, r, view)
}

func writeWriterRevisionConflict(w http.ResponseWriter, command string, err error) bool {
	var conflict *app.WriterRevisionConflict
	if !errors.As(err, &conflict) {
		return false
	}
	projection := domain.NewErrorProjection(command, conflict.CommandError)
	projection.Facts["current_revision"] = conflict.CurrentRevision
	if conflict.OperationID != "" {
		projection.Facts["operation_id"] = conflict.OperationID
		projection.Facts["reconcile_required"] = "true"
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeProjectionStatus(w, projection, http.StatusConflict)
	return true
}

func writeWriterEditorEditFailure(w http.ResponseWriter, r *http.Request, command string, err error) {
	if known, commandErr := writerCommandError(err); known {
		switch commandErr.Code {
		case "body_too_large":
			writeWriterError(w, r, command, commandErr, http.StatusRequestEntityTooLarge)
			return
		case "frontmatter_unsupported", "unsafe_path", "note_identity_ambiguous", "lock_held":
			status := map[string]int{"frontmatter_unsupported": http.StatusUnprocessableEntity, "unsafe_path": http.StatusForbidden, "note_identity_ambiguous": http.StatusConflict, "lock_held": http.StatusConflict}
			writeWriterError(w, r, command, commandErr, status[commandErr.Code])
			return
		}
	}
	writeWriterProjection(w, command, domain.Projection{}, err)
}
