package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

func editorEditHTTPBody(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestWriterEditDesktopHTTP(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "edit.md")
	const original = "---\nschema_version: pinax.note.v1\nnote_id: note_edit\ntitle: Fixture\nkind: reference\ncustom: \"keep exactly\"\nupdated_at: 2025-01-01T00:00:00Z # timestamp\n---\n\nOriginal  \n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	server, editor, reader := newEditorTestServer(t, root)
	revision := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(original)))
	proposalPath, applyPath := "/v1/writer/proposals", "/v1/writer/proposals:apply"
	input := map[string]any{"object_id": "note_edit", "expected_revision": revision, "idempotency_key": "desktop-fixture", "body": "\n\n\t中文编辑  \r\n---\n"}
	for _, missing := range []string{"object_id", "expected_revision", "idempotency_key", "body"} {
		old := input[missing]
		delete(input, missing)
		if status, _ := writerPost(t, server, editor, proposalPath, editorEditHTTPBody(t, input)); status != http.StatusBadRequest {
			t.Fatalf("missing %s accepted with status %d", missing, status)
		}
		input[missing] = old
	}
	proposalBody := editorEditHTTPBody(t, input)
	for _, mutation := range []string{"\"object_id\":\"note_edit\",", "\"Object_ID\":\"note_other\","} {
		if status, _ := writerPost(t, server, editor, proposalPath, "{"+mutation+proposalBody[1:]); status != http.StatusBadRequest {
			t.Fatalf("duplicate or noncanonical key accepted with status %d", status)
		}
	}
	if status, _ := writerPost(t, server, editor, proposalPath+"?unused=true", proposalBody); status != http.StatusBadRequest {
		t.Fatalf("query field accepted with status %d", status)
	}
	if status, _ := writerPost(t, server, reader, proposalPath, proposalBody); status != http.StatusForbidden {
		t.Fatalf("reader-only propose returned %d", status)
	}
	status, envelope := writerPost(t, server, editor, proposalPath, proposalBody)
	if status != http.StatusOK {
		t.Fatalf("propose returned %d: %v", status, envelope)
	}
	assertWriterDataConformance(t, envelope, catalogschema.WriterEditorEditProposalV1Alpha1)
	proposal := writerData(t, envelope)
	if proposal["before"] != "\nOriginal  \n" || proposal["after"] != input["body"] || proposal["expected_revision"] != revision || proposal["object_id"] != input["object_id"] {
		t.Fatal("preview failed to preserve the body or identity")
	}
	if _, err := os.Stat(filepath.Join(root, ".pinax")); !os.IsNotExist(err) {
		t.Fatalf("preview wrote owner state: %v", err)
	}
	originalApply := editorEditHTTPBody(t, map[string]any{"proposal": proposal, "authorization": "reviewed_proposal"})
	proposal["after"] = "forged"
	if status, response := writerPost(t, server, editor, applyPath, editorEditHTTPBody(t, map[string]any{"proposal": proposal, "authorization": "reviewed_proposal"})); status != http.StatusConflict || response["error"].(map[string]any)["code"] != "preview_mismatch" {
		t.Fatalf("tampered apply returned %d: %v", status, response)
	}
	status, envelope = writerPost(t, server, editor, applyPath, originalApply)
	if status != http.StatusOK {
		t.Fatalf("apply returned %d: %v", status, envelope)
	}
	assertWriterDataConformance(t, envelope, catalogschema.WriterApplyReceiptV1Alpha1)
	receipt := writerData(t, envelope)
	actual, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(string(actual), "---\n"+input["body"].(string)) || !strings.Contains(string(actual), "custom: \"keep exactly\"\n") || !strings.Contains(string(actual), " # timestamp\n") || strings.Contains(string(actual), "2025-01-01T00:00:00Z") {
		t.Fatalf("apply did not preserve source bytes outside edited fields: %v", err)
	}
	proof, _ := receipt["receipt"].(map[string]any)
	if receipt["status"] != "succeeded" || receipt["operation_id"] != input["idempotency_key"] || receipt["revision_after"] != fmt.Sprintf("sha256:%x", sha256.Sum256(actual)) || !strings.HasPrefix(fmt.Sprint(receipt["receipt_ref"]), "snapshot:") || proof["snapshot"] != receipt["receipt_ref"] || proof["record_event_id"] == "" {
		t.Fatalf("incomplete proof receipt: %v", receipt)
	}
	status, replay := writerPost(t, server, editor, applyPath, originalApply)
	if status != http.StatusOK || !reflect.DeepEqual(writerData(t, replay), receipt) {
		t.Fatalf("same identity did not replay receipt: %d %v", status, replay)
	}
	status, conflict := writerPost(t, server, editor, proposalPath, proposalBody)
	if status != http.StatusConflict || conflict["error"].(map[string]any)["code"] != "revision_conflict" || conflict["facts"].(map[string]any)["current_revision"] != receipt["revision_after"] {
		t.Fatalf("stale revision returned %d: %v", status, conflict)
	}

	input["body"] = "a different edit with the same key"
	input["expected_revision"] = receipt["revision_after"]
	status, envelope = writerPost(t, server, editor, proposalPath, editorEditHTTPBody(t, input))
	if status != http.StatusOK {
		t.Fatalf("second preview returned %d: %v", status, envelope)
	}
	status, envelope = writerPost(t, server, editor, applyPath, editorEditHTTPBody(t, map[string]any{"proposal": writerData(t, envelope), "authorization": "reviewed_proposal"}))
	if status != http.StatusConflict || envelope["error"].(map[string]any)["code"] != "idempotency_conflict" {
		t.Fatalf("reused key returned %d: %v", status, envelope)
	}
}
