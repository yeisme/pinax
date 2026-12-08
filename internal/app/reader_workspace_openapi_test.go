package app

import (
	"slices"
	"testing"

	s "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

// Remove only the admitted native reader/editor extensions before comparing
// the rest of the export with the historical OpenAPI digest chain.
func stripNativeEditorAdditions(t *testing.T, doc map[string]any) {
	t.Helper()
	paths := doc["paths"].(map[string]any)
	delete(paths, "/v1/reader/notes/{object_id}/meta")
	documentGET := paths["/v1/reader/notes/{object_id}/document"].(map[string]any)["get"].(map[string]any)
	documentGET["parameters"] = slices.DeleteFunc(documentGET["parameters"].([]any), func(p any) bool { return p.(map[string]any)["name"] == "node_profile" })
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	for _, id := range []string{s.ReaderMetaV1Alpha1, s.ReaderMetaRequestV1Alpha1, s.ReaderStatsV1Alpha1, s.WriterEditorEditProposeRequestV1Alpha1, s.WriterEditorEditProposalV1Alpha1, s.WriterEditorEditApplyRequestV1Alpha1} {
		delete(schemas, id)
	}
	for _, id := range []string{s.WriterProposeRequestV1Alpha1, s.WriterProposalPreviewV1Alpha1, s.WriterApplyRequestV1Alpha1} {
		union := schemas[id].(map[string]any)
		branches := union["oneOf"].([]any)
		if len(branches) != 2 {
			t.Fatalf("%s has %d wire forms", id, len(branches))
		}
		original := branches[0].(map[string]any)
		original["$schema"] = union["$schema"]
		original["$id"] = union["$id"]
		schemas[id] = original
	}
	props := func(id string) map[string]any { return schemas[id].(map[string]any)["properties"].(map[string]any) }
	delete(props(s.ReaderDocumentRequestV1Alpha1), "node_profile")
	delete(props(s.ReaderDocumentV1Alpha1), "stats")
	delete(props(s.ReaderOutlineEntryV1Alpha1), "position_ratio")
	nodes := props(s.ReaderDocumentNodeV1Alpha1)
	for _, k := range []string{"inferred_language", "span_start", "span_end", "span_header_index"} {
		delete(nodes, k)
	}
	for _, field := range []string{"type", "original_type"} {
		kind := nodes[field].(map[string]any)
		kind["enum"] = slices.DeleteFunc(kind["enum"].([]any), func(v any) bool { return v == "math_inline" || v == "math_block" })
	}
	props(s.ReaderSearchRequestV1Alpha1)["q"].(map[string]any)["description"] = "Trimmed before validation; keyword search only, never logged."
}
