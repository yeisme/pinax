package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func checkJSON(t *testing.T, reg *Registry, id, doc string, wantValid bool) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatalf("%s invalid JSON fixture: %v", id, err)
	}
	err := ValidatePayload(reg, id, v)
	if (err == nil) != wantValid {
		t.Errorf("schema=%s wantValid=%v err=%v", id, wantValid, err)
	}
}

func checkVal(t *testing.T, reg *Registry, id string, v any, wantValid bool) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	checkJSON(t, reg, id, string(raw), wantValid)
}

func cloneMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(v)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSchemaRegistryAndOneOf(t *testing.T) {
	t.Parallel()

	first, second := Default(), Default()
	if err := first.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	j1, _ := json.Marshal(first)
	j2, _ := json.Marshal(second)
	if !bytes.Equal(j1, j2) || !reflect.DeepEqual(first.IDs(), second.IDs()) {
		t.Fatal("default registry is not deterministic")
	}
	for _, id := range []string{ProjectionV1, ErrorV1, ReadinessV1, TransportManifestV1, OperationV1, MCPToolResultV1, TransportManifestReq, "pinax.note.search.request.v1", "pinax.agent.context.request.v1"} {
		if !first.Has(id) {
			t.Errorf("missing required schema %q", id)
		}
	}
	proj, _ := first.Lookup(ProjectionV1)
	proj["type"] = "array"
	if again, _ := first.Lookup(ProjectionV1); again["type"] != "object" {
		t.Fatal("Lookup mutated registry")
	}
	ext, err := first.With(Definition{ID: "pinax.extension.v1", Schema: closedObject(map[string]any{"value": stringValue()}, "value")})
	if err != nil || first.Has("pinax.extension.v1") || !ext.Has("pinax.extension.v1") {
		t.Fatalf("With() err=%v baseHas=%v extHas=%v", err, first.Has("pinax.extension.v1"), ext.Has("pinax.extension.v1"))
	}

	valid := Definition{ID: "pinax.valid.v1", Schema: closedObject(nil)}
	for _, tc := range []struct {
		name string
		defs []Definition
		want string
	}{
		{"invalid_id", []Definition{{ID: "Pinax Invalid", Schema: closedObject(nil)}}, "invalid schema id"},
		{"duplicate", []Definition{valid, valid}, "duplicate schema"},
		{"open_object", []Definition{{ID: "pinax.open.v1", Schema: map[string]any{"type": "object", "properties": map[string]any{}}}}, "additionalProperties"},
		{"dangling_ref", []Definition{{ID: "pinax.ref.v1", Schema: closedObject(map[string]any{"m": refValue("pinax.missing.v1")})}}, "dangling reference"},
		{"external_ref", []Definition{{ID: "pinax.ref.v1", Schema: closedObject(map[string]any{"e": map[string]any{"$ref": "https://example.com/s"}})}}, "unsupported reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := New(tc.defs...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New() error = %v, want %q", err, tc.want)
			}
		})
	}

	t.Run("oneOf_exact", func(t *testing.T) {
		t.Parallel()
		id := "pinax.test.union.v1"
		reg, err := New(define(id, map[string]any{"oneOf": []any{closedObject(map[string]any{"mode": constString("a")}, "mode"), closedObject(map[string]any{"mode": constString("b")}, "mode")}}))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range []string{"a", "b"} {
			if err := ValidatePayload(reg, id, map[string]any{"mode": m}); err != nil {
				t.Fatal(err)
			}
		}
		for _, v := range []any{map[string]any{"mode": "c"}, map[string]any{"mode": "a", "extra": true}, nil, "a"} {
			if ValidatePayload(reg, id, v) == nil {
				t.Fatalf("union admitted %#v", v)
			}
		}
		amb, err := New(define(id, map[string]any{"oneOf": []any{stringValue(), stringValue()}}))
		if err != nil || ValidatePayload(amb, id, "both") == nil {
			t.Fatalf("ambiguous union err=%v", err)
		}
	})
}

func TestReaderContractSchemas(t *testing.T) {
	t.Parallel()
	reg := Default()
	for _, id := range []string{
		ReaderSourceV1Alpha1, ReaderNoteCardV1Alpha1, ReaderNoteListV1Alpha1, ReaderSearchSnippetV1Alpha1,
		ReaderSearchResultsV1Alpha1, ReaderOutlineEntryV1Alpha1, ReaderDocumentNodeV1Alpha1, ReaderDocumentV1Alpha1,
		ReaderLinkItemV1Alpha1, ReaderLinkPageV1Alpha1, ReaderAssetRefV1Alpha1, ReaderSourceExportV1Alpha1,
		ReaderSourceRequestV1Alpha1, ReaderNotesRequestV1Alpha1, ReaderSearchRequestV1Alpha1, ReaderDocumentRequestV1Alpha1,
		ReaderLinksRequestV1Alpha1, ReaderAssetContentRequestV1Alpha1, ReaderSourceExportRequestV1Alpha1,
		LocalSessionBootstrapV1Alpha1, LocalSessionEventV1Alpha1,
	} {
		if !reg.Has(id) {
			t.Fatalf("missing reader schema %q", id)
		}
	}

	d64 := "sha256:" + strings.Repeat("a", 64)
	bearer := "3q2-7AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	bootBase := `{"schema_version":"pinax.local_session.bootstrap.v1alpha1","session_nonce":"nonce-0123456789abcdef","bearer":"` + bearer + `","binding_id":"b","vault_root":"/v",`

	for _, fx := range [][2]string{
		{ReaderSourceV1Alpha1, `{"schema_version":"pinax.reader.source.v1alpha1","session_id":"s","binding_id":"b","display_name":"N","capabilities":["reader.metadata","reader.body"],"limits":{"list_default_limit":50,"list_max_limit":200,"snippet_max_chars":320,"outline_page_max_entries":512,"document_page_max_text_bytes":262144,"document_page_max_nodes":512,"document_response_max_bytes":1048576,"document_source_max_bytes":8388608,"document_total_max_nodes":65536,"asset_range_max_bytes":8388608,"source_export_range_max_bytes":1048576},"index_state":{"status":"stale","watermark":"w","generation":3},"observed_at":"2026-10-01T12:00:00Z"}`},
		{ReaderNoteCardV1Alpha1, `{"object_id":"o1","title":"设计","title_state":"present","revision":"sha256:aa","uri":"pinax://note/o1","status":"active","project_id":null,"tags":["design"],"updated_at":"2026-09-30T08:00:00Z"}`},
		{ReaderNoteListV1Alpha1, `{"items":[{"object_id":"o1","title":"t","revision":"r","uri":"u","status":"active","tags":[],"updated_at":"2026-09-30T08:00:00Z"}],"next_cursor":"c2","observed_at":"2026-10-01T12:00:00Z","index_watermark":"w","index_state":{"status":"ready","watermark":"w","generation":7}}`},
		{ReaderSearchSnippetV1Alpha1, `{"object_id":"o1","snippet":"&lt;b&gt;匹配&lt;/b&gt;"}`},
		{ReaderSearchResultsV1Alpha1, `{"items":[],"snippets":[{"object_id":"o1","snippet":"片段"}],"observed_at":"2026-10-01T12:00:00Z","index_watermark":"w","index_state":{"status":"ready"}}`},
		{ReaderOutlineEntryV1Alpha1, `{"anchor":"h-1","title":"概述","level":2}`},
		{ReaderDocumentNodeV1Alpha1, `{"type":"paragraph","anchor":"b-1","text":"中文","children":[{"type":"link","anchor":"b-1-i1","text":"内链","ref":"pinax://note/o2"}]}`},
		{ReaderDocumentNodeV1Alpha1, `{"type":"continuation","anchor":"b-7-f1","block_anchor":"b-7","fragment_index":1,"last_fragment":false,"original_type":"code","language":"go","text":"func main(){}"}`},
		{ReaderDocumentNodeV1Alpha1, `{"type":"unsupported","anchor":"b-9"}`},
		{ReaderDocumentNodeV1Alpha1, `{"type":"fence","anchor":"f-1","fence":"pinax-graph","payload":{"row_count":3}}`},
		{ReaderDocumentNodeV1Alpha1, `{"type":"fence_failed","anchor":"f-2","fence":"pinax-timeline","error_code":"timeline_unavailable","next_action":"pinax record history <id>"}`},
		{ReaderDocumentV1Alpha1, `{"schema_version":"pinax.reader.document.v1alpha1","object_id":"o1","revision":"r1","current_revision":"r2","uri":"u","nodes":[{"type":"heading","anchor":"h-1","text":"概述"}],"outline":[{"anchor":"h-1","title":"概述","level":1}],"outline_cursor":"oc","next_cursor":"p2","complete":false,"content_bytes":2048,"observed_at":"2026-10-01T12:00:00Z","warnings":[{"code":"inline_token_downgraded","message":"m"}]}`},
		{ReaderLinkItemV1Alpha1, `{"object_id":"o2","revision":"r","anchor":"b-3"}`},
		{ReaderLinkPageV1Alpha1, `{"object_id":"o1","revision":"r","direction":"backlinks","items":[{"object_id":"o2","anchor":"b-3"}],"next_cursor":"l2","relations_watermark":"rw","observed_at":"2026-10-01T12:00:00Z"}`},
		{ReaderAssetRefV1Alpha1, `{"asset_ref":"ar-1","mime":"image/png","size_bytes":4096,"digest":"sha256:dd","availability":"available"}`},
		{ReaderSourceExportV1Alpha1, `{"object_id":"o1","revision":"r","media_type":"text/markdown; charset=utf-8","size_bytes":8192,"digest":"sha256:ee"}`},
		{ReaderSourceRequestV1Alpha1, `{}`},
		{ReaderNotesRequestV1Alpha1, `{"project_id":"p1","tag":["a","b"],"status":"active","sort":"title_asc","limit":200,"cursor":"c1"}`},
		{ReaderSearchRequestV1Alpha1, `{"q":"中文","limit":50}`},
		{ReaderDocumentRequestV1Alpha1, `{"object_id":"o1","revision":"r","cursor":"p2"}`},
		{ReaderLinksRequestV1Alpha1, `{"object_id":"o1","revision":"r","direction":"outgoing","limit":50}`},
		{ReaderAssetContentRequestV1Alpha1, `{"asset_ref":"ar-1","note_id":"o1","note_revision":"r"}`},
		{ReaderSourceExportRequestV1Alpha1, `{"object_id":"o1","revision":"r"}`},
		{LocalSessionEventV1Alpha1, `{"schema_version":"pinax.local_session.event.v1alpha1","type":"ready","session_id":"s","session_nonce":"nonce-0123456789abcdef","binding_id":"b","address":"http://127.0.0.1:41234","contract_digest":"` + d64 + `","readonly":true}`},
		{LocalSessionEventV1Alpha1, `{"schema_version":"pinax.local_session.event.v1alpha1","type":"error","code":"session_bootstrap_invalid","message":"bad"}`},
		{LocalSessionBootstrapV1Alpha1, bootBase + `"scopes":["reader.metadata","reader.body","reader.relations","reader.assets"],"readonly":true}`},
		{LocalSessionBootstrapV1Alpha1, bootBase + `"scopes":["reader.body","writer.capture","writer.editor","writer.organizer"],"readonly":false}`},
	} {
		checkJSON(t, reg, fx[0], fx[1], true)
	}

	for _, fx := range [][2]string{
		{ReaderSourceV1Alpha1, `{"schema_version":"pinax.reader.source.v2","session_id":"s","binding_id":"b","display_name":"d","capabilities":[],"limits":{},"index_state":{"status":"ready"},"observed_at":"2026-10-01T12:00:00Z"}`},
		{ReaderSourceV1Alpha1, `{"schema_version":"pinax.reader.source.v1alpha1","session_id":"s","binding_id":"b","display_name":"d","capabilities":[],"limits":{},"index_state":{"status":"missing"},"observed_at":"2026-10-01T12:00:00Z"}`},
		{ReaderNoteCardV1Alpha1, `{"object_id":"o","title":"t","revision":"r","uri":"u","status":"active","tags":[],"updated_at":"2026-10-01T12:00:00Z","absolute_path":"/etc/passwd"}`},
		{ReaderSearchSnippetV1Alpha1, fmt.Sprintf(`{"object_id":"o","snippet":"%s"}`, strings.Repeat("字", 321))},
		{ReaderDocumentNodeV1Alpha1, `{"type":"iframe","anchor":"b-1"}`},
		{ReaderDocumentNodeV1Alpha1, `{"type":"fence","anchor":"f-1","executable":true}`},
		{ReaderDocumentNodeV1Alpha1, `{"type":"continuation","anchor":"b-7","original_type":"image"}`},
		{ReaderDocumentV1Alpha1, `{"schema_version":"pinax.reader.document.v1alpha1","object_id":"o","revision":"r","current_revision":"r2","uri":"u","nodes":[],"outline":[],"complete":true,"content_bytes":1,"observed_at":"2026-10-01T12:00:00Z","raw_markdown":"# no"}`},
		{ReaderLinkPageV1Alpha1, `{"object_id":"o","revision":"r","direction":"both","items":[],"relations_watermark":"w","observed_at":"2026-10-01T12:00:00Z"}`},
		{ReaderAssetRefV1Alpha1, `{"asset_ref":"a","mime":"image/png","size_bytes":-1,"digest":"d","availability":"available"}`},
		{ReaderSourceExportV1Alpha1, `{"object_id":"o","revision":"r","media_type":"application/pdf","size_bytes":1,"digest":"d"}`},
		{ReaderSourceRequestV1Alpha1, `{"audience":"human"}`},
		{ReaderNotesRequestV1Alpha1, `{"limit":201}`},
		{ReaderNotesRequestV1Alpha1, `{"sort":"title_desc"}`},
		{ReaderSearchRequestV1Alpha1, `{"q":""}`},
		{ReaderSearchRequestV1Alpha1, `{"q":"x","sort":"updated_desc"}`},
		{ReaderDocumentRequestV1Alpha1, `{"revision":"r"}`},
		{ReaderAssetContentRequestV1Alpha1, `{"asset_ref":"a","note_id":"o"}`},
		{LocalSessionBootstrapV1Alpha1, bootBase + `"scopes":["reader.write"],"readonly":true}`},
		{LocalSessionBootstrapV1Alpha1, bootBase + `"scopes":["reader.body","reader.body"],"readonly":true}`},
		{LocalSessionBootstrapV1Alpha1, bootBase + `"scopes":["reader.body"],"readonly":true,"listen_host":"0.0.0.0"}`},
		{LocalSessionEventV1Alpha1, `{"schema_version":"pinax.local_session.event.v1alpha1","type":"ready","bearer":"leak"}`},
	} {
		checkJSON(t, reg, fx[0], fx[1], false)
	}

	t.Run("rich_and_composed", func(t *testing.T) {
		t.Parallel()
		target := func() map[string]any { return map[string]any{"object_id": "note_1", "revision": d64} }
		checkVal(t, reg, ReaderRichDocumentRequestV1Alpha1, target(), true)
		checkVal(t, reg, ReaderRichDocumentRequestV1Alpha1, map[string]any{"object_id": "note_1"}, false)
		code := func() map[string]any {
			return map[string]any{"anchor": "c-1", "page_anchors": []any{"c-1"}, "kind": "math", "source": "x+y"}
		}
		checkVal(t, reg, ReaderRichAnnotationV1Alpha1, code(), true)
		checkVal(t, reg, ReaderRichAnnotationV1Alpha1, map[string]any{"anchor": "q-1", "page_anchors": []any{"p-2"}, "kind": "callout", "callout_kind": "note", "fold": "fixed"}, true)
		for _, mut := range []func(map[string]any){
			func(v map[string]any) { v["kind"] = "html" },
			func(v map[string]any) { v["fold"] = "collapsed" },
			func(v map[string]any) { v["page_anchors"] = []any{} },
			func(v map[string]any) { v["page_anchors"] = []any{"a", "a"} },
			func(v map[string]any) { v["execute"] = true },
			func(v map[string]any) { v["source"] = strings.Repeat("x", ReaderRichMaxPayloadBytes+1) },
		} {
			v := code()
			mut(v)
			checkVal(t, reg, ReaderRichAnnotationV1Alpha1, v, false)
		}

		edge := func() map[string]any {
			return map[string]any{"embed_id": "e-1", "parent_embed_id": "", "source_anchor": "b-1", "page_anchors": []any{"e-1-b-1"}, "depth": 1, "status": "expanded", "target": target()}
		}
		checkVal(t, reg, ReaderComposedRequestV1Alpha1, target(), true)
		checkVal(t, reg, ReaderEmbedV1Alpha1, edge(), true)
		for _, st := range []string{"unavailable", "unsupported", "depth_limit"} {
			v := edge()
			v["status"] = st
			delete(v, "target")
			if st == "depth_limit" {
				v["depth"] = 3
			}
			checkVal(t, reg, ReaderEmbedV1Alpha1, v, true)
			v["target"] = target()
			checkVal(t, reg, ReaderEmbedV1Alpha1, v, false)
		}
		for _, mut := range []func(map[string]any){
			func(v map[string]any) { delete(v, "target") },
			func(v map[string]any) { v["status"] = "resolved" },
			func(v map[string]any) { v["depth"] = 0 },
			func(v map[string]any) { v["depth"] = 3 },
			func(v map[string]any) { v["page_anchors"] = []any{"a", "a"} },
			func(v map[string]any) { v["execute"] = "forbidden" },
		} {
			v := edge()
			mut(v)
			checkVal(t, reg, ReaderEmbedV1Alpha1, v, false)
		}
		doc := map[string]any{"schema_version": ReaderDocumentV1Alpha1, "object_id": "n", "revision": d64, "current_revision": d64, "uri": "pinax://note/n", "nodes": []any{}, "outline": []any{}, "complete": true, "content_bytes": 0, "observed_at": "2026-10-06T00:00:00Z"}
		wrap := map[string]any{"schema_version": ReaderComposedDocumentV1Alpha1, "rich_document": map[string]any{"schema_version": ReaderRichDocumentV1Alpha1, "document": doc, "annotations": []any{}}, "embeds": []any{}, "origins": []any{}}
		checkVal(t, reg, ReaderComposedDocumentV1Alpha1, wrap, true)
		wrap["raw_markdown"] = "no"
		checkVal(t, reg, ReaderComposedDocumentV1Alpha1, wrap, false)
		checkVal(t, reg, ReaderRichAnnotationV1Alpha1, edge(), false)
	})
}

func TestWriterContractSchemas(t *testing.T) {
	t.Parallel()
	reg := Default()
	for _, id := range []string{
		WriterChangeV1Alpha1, WriterProposalPreviewV1Alpha1, WriterApplyReceiptV1Alpha1, WriterCaptureReceiptV1Alpha1,
		WriterOrganizePlanV1Alpha1, WriterOrganizeApplyReceiptV1Alpha1, WriterCaptureRequestV1Alpha1,
		WriterProposeRequestV1Alpha1, WriterApplyRequestV1Alpha1, WriterOrganizePlanRequestV1Alpha1, WriterOrganizeApplyRequestV1Alpha1,
	} {
		if !reg.Has(id) {
			t.Fatalf("missing writer schema %q", id)
		}
	}

	d64 := "sha256:" + strings.Repeat("ab", 32)
	for _, fx := range [][2]string{
		{WriterChangeV1Alpha1, `{"action":"create","operation_id":"op-1","title":"捕获","body":"正文","tags":["idea"],"status":"inbox"}`},
		{WriterChangeV1Alpha1, `{"action":"append","note_ref":"notes/foo.md","expected_revision":"sha256:aa","body":"追加"}`},
		{WriterChangeV1Alpha1, `{"action":"tags","note_ref":"notes/foo.md","tags":["a"],"tag_operation":"add"}`},
		{WriterProposalPreviewV1Alpha1, `{"schema_version":"pinax.writer.proposal_preview.v1alpha1","change":{"action":"append","note_ref":"n","body":"b"},"preview_digest":"` + d64 + `","path":"n","before":"a","after":"ab","state":"prepared"}`},
		{WriterApplyReceiptV1Alpha1, `{"schema_version":"pinax.writer.apply_receipt.v1alpha1","operation_id":"op-1","status":"succeeded","retryable":false,"replay_safe":true,"reconcile_required":false,"created_at":"2026-10-02T12:00:00Z","updated_at":"2026-10-02T12:00:01Z","accepted_at":"2026-10-02T12:00:00Z"}`},
		{WriterCaptureReceiptV1Alpha1, `{"schema_version":"pinax.writer.capture_receipt.v1alpha1","operation_id":"op-3","status":"succeeded","retryable":false,"replay_safe":true,"reconcile_required":false,"note_id":"n1","path":"inbox/c.md","created_at":"2026-10-02T12:00:00Z","updated_at":"2026-10-02T12:00:01Z","accepted_at":"2026-10-02T12:00:00Z"}`},
		{WriterOrganizePlanV1Alpha1, `{"schema_version":"pinax.writer.organize_plan.v1alpha1","plan_id":"p1","status":"planned","created_at":"2026-10-02T12:00:00Z","expires_at":"2026-10-02T18:00:00Z","operation_count":1,"operations":[{"operation_id":"o1","object_id":"n1","kind":"move","mode":"managed","risk":"low","path":"p/a.md"}]}`},
		{WriterOrganizeApplyReceiptV1Alpha1, `{"schema_version":"pinax.writer.organize_apply_receipt.v1alpha1","operation_id":"op-4","plan_id":"p1","status":"succeeded","retryable":false,"replay_safe":true,"reconcile_required":false,"snapshot_id":"s1","created_at":"2026-10-02T12:00:00Z","updated_at":"2026-10-02T12:00:01Z","accepted_at":"2026-10-02T12:00:00Z"}`},
		{WriterCaptureRequestV1Alpha1, `{"title":"极简捕获"}`},
		{WriterProposeRequestV1Alpha1, `{"change":{"action":"create","title":"新笔记"}}`},
		{WriterApplyRequestV1Alpha1, `{"change":{"action":"create","title":"t"},"preview_digest":"` + d64 + `","authorization":"reviewed_proposal"}`},
		{WriterOrganizePlanRequestV1Alpha1, `{}`},
		{WriterOrganizeApplyRequestV1Alpha1, `{"plan_id":"p1"}`},
	} {
		checkJSON(t, reg, fx[0], fx[1], true)
	}

	for _, fx := range [][2]string{
		{WriterChangeV1Alpha1, `{"action":"delete","note_ref":"n"}`},
		{WriterChangeV1Alpha1, `{"action":"create","title":"t","audience":"human"}`},
		{WriterProposalPreviewV1Alpha1, `{"schema_version":"pinax.writer.proposal_preview.v1alpha1","change":{"action":"create","title":"t"},"preview_digest":"md5:zz","path":"p","before":"","after":"b","state":"prepared"}`},
		{WriterApplyRequestV1Alpha1, `{"change":{"action":"create","title":"t"},"preview_digest":"` + d64 + `","authorization":"host_approved"}`},
		{WriterApplyRequestV1Alpha1, `{"change":{"action":"create","title":"t"},"preview_digest":"` + d64 + `","authorization":"explicit_instruction","yes":true}`},
		{WriterApplyReceiptV1Alpha1, `{"schema_version":"pinax.writer.apply_receipt.v1alpha1","operation_id":"op-1","status":"pending","retryable":false,"replay_safe":true,"reconcile_required":false,"created_at":"2026-10-02T12:00:00Z","updated_at":"2026-10-02T12:00:00Z","accepted_at":"2026-10-02T12:00:00Z"}`},
		{WriterCaptureRequestV1Alpha1, `{"title":""}`},
		{WriterOrganizePlanRequestV1Alpha1, `{"note_refs":[]}`},
	} {
		checkJSON(t, reg, fx[0], fx[1], false)
	}
	checkVal(t, reg, WriterChangeV1Alpha1, map[string]any{"action": "create", "title": "t", "body": strings.Repeat("字", WriterMaxBodyBytes+1)}, false)
	checkVal(t, reg, WriterChangeV1Alpha1, map[string]any{"action": "create", "title": "t", "tags": slices.Repeat([]string{"a"}, WriterTagsMaxItems+1)}, false)

	t.Run("writer_tags", func(t *testing.T) {
		t.Parallel()
		tagID := "tag-v1:" + strings.Repeat("b", 64)
		target := map[string]any{"object_id": "note_1", "revision": d64}
		plan := map[string]any{"schema_version": WriterTagsPlanV1Alpha1, "operation_id": "tag-op", "operation": "rename", "old_tag": "old", "old_tag_id": tagID, "new_tag": "next", "new_tag_id": tagID, "preview_digest": d64, "items": []any{map[string]any{"object_id": "note_1", "revision": d64, "path": "notes/one.md", "before": []any{"old"}, "after": []any{"next"}}}}
		req := map[string]any{"operation_id": "tag-op", "operation": "rename", "old_tag": "old", "new_tag": "next", "targets": []any{target}}
		rcpt := map[string]any{"schema_version": WriterTagsReceiptV1Alpha1, "operation_id": "tag-op", "capability_id": "writer.tags.apply", "binding_id": "rest.writer.tags.apply", "request_digest": d64, "status": "accepted", "retryable": false, "replay_safe": false, "reconcile_required": false, "created_at": "2026-10-06T00:00:00Z", "updated_at": "2026-10-06T00:00:00Z", "accepted_at": "2026-10-06T00:00:00Z"}
		checkVal(t, reg, WriterTagsPlanRequestV1Alpha1, req, true)
		checkVal(t, reg, WriterTagsPlanV1Alpha1, plan, true)
		checkVal(t, reg, WriterTagsApplyRequestV1Alpha1, map[string]any{"plan": plan, "authorization": "reviewed_proposal"}, true)
		checkVal(t, reg, WriterTagsLookupRequestV1Alpha1, map[string]any{"operation_id": "tag-op"}, true)
		checkVal(t, reg, WriterTagsReceiptV1Alpha1, rcpt, true)
		for _, tc := range []struct {
			id  string
			val map[string]any
			mut func(map[string]any)
		}{
			{WriterTagsPlanRequestV1Alpha1, req, func(v map[string]any) { v["session_id"] = "injected" }},
			{WriterTagsPlanRequestV1Alpha1, req, func(v map[string]any) { v["targets"] = []any{} }},
			{WriterTagsPlanRequestV1Alpha1, req, func(v map[string]any) { v["operation"] = "delete" }},
			{WriterTagsPlanV1Alpha1, plan, func(v map[string]any) { v["preview_digest"] = "md5:bad" }},
			{WriterTagsReceiptV1Alpha1, rcpt, func(v map[string]any) { v["retryable"] = true }},
			{WriterTagsReceiptV1Alpha1, rcpt, func(v map[string]any) { v["capability_id"] = "writer.tags.item" }},
		} {
			v := cloneMap(t, tc.val)
			tc.mut(v)
			checkVal(t, reg, tc.id, v, false)
		}
		checkVal(t, reg, WriterTagsApplyRequestV1Alpha1, map[string]any{"plan": plan, "authorization": "host_approved"}, false)
	})
}
