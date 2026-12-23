package schema

const (
	ReaderMetaV1Alpha1                  = "pinax.reader.meta.v1alpha1"
	ReaderMetaRequestV1Alpha1           = "pinax.reader.meta.request.v1alpha1"
	ReaderStatsV1Alpha1                 = "pinax.reader.stats.v1alpha1"
	ReaderSourceV1Alpha1                = "pinax.reader.source.v1alpha1"
	ReaderNoteCardV1Alpha1              = "pinax.reader.note_card.v1alpha1"
	ReaderNoteListV1Alpha1              = "pinax.reader.note_list.v1alpha1"
	ReaderSearchSnippetV1Alpha1         = "pinax.reader.search_snippet.v1alpha1"
	ReaderSearchResultsV1Alpha1         = "pinax.reader.search_results.v1alpha1"
	ReaderOutlineEntryV1Alpha1          = "pinax.reader.outline_entry.v1alpha1"
	ReaderDocumentNodeV1Alpha1          = "pinax.reader.document_node.v1alpha1"
	ReaderDocumentV1Alpha1              = "pinax.reader.document.v1alpha1"
	ReaderLinkItemV1Alpha1              = "pinax.reader.link_item.v1alpha1"
	ReaderLinkPageV1Alpha1              = "pinax.reader.link_page.v1alpha1"
	ReaderAssetRefV1Alpha1              = "pinax.reader.asset_ref.v1alpha1"
	ReaderSourceExportV1Alpha1          = "pinax.reader.source_export.v1alpha1"
	ReaderSourceRequestV1Alpha1         = "pinax.reader.source.request.v1alpha1"
	ReaderNotesRequestV1Alpha1          = "pinax.reader.notes.request.v1alpha1"
	ReaderSearchRequestV1Alpha1         = "pinax.reader.search.request.v1alpha1"
	ReaderDocumentRequestV1Alpha1       = "pinax.reader.document.request.v1alpha1"
	ReaderLinksRequestV1Alpha1          = "pinax.reader.links.request.v1alpha1"
	ReaderAssetContentRequestV1Alpha1   = "pinax.reader.asset_content.request.v1alpha1"
	ReaderSourceExportRequestV1Alpha1   = "pinax.reader.source_export.request.v1alpha1"
	LocalSessionBootstrapV1Alpha1       = "pinax.local_session.bootstrap.v1alpha1"
	LocalSessionEventV1Alpha1           = "pinax.local_session.event.v1alpha1"
	ReaderComposedRequestV1Alpha1       = "pinax.reader.composed_document.request.v1alpha1"
	ReaderEmbedTargetV1Alpha1           = "pinax.reader.embed_target.v1alpha1"
	ReaderEmbedV1Alpha1                 = "pinax.reader.embed.v1alpha1"
	ReaderNodeOriginV1Alpha1            = "pinax.reader.node_origin.v1alpha1"
	ReaderComposedDocumentV1Alpha1      = "pinax.reader.composed_document.v1alpha1"
	ReaderDailyDocumentRequestV1Alpha1  = "pinax.reader.daily_document.request.v1alpha1"
	ReaderTagsRequestV1Alpha1           = "pinax.reader.tags.request.v1alpha1"
	ReaderTagsV1Alpha1                  = "pinax.reader.tags.v1alpha1"
	ReaderGraphRequestV1Alpha1          = "pinax.reader.graph.request.v1alpha1"
	ReaderGraphV1Alpha1                 = "pinax.reader.graph.v1alpha1"
	ReaderDailyRequestV1Alpha1          = "pinax.reader.daily.request.v1alpha1"
	ReaderDailyV1Alpha1                 = "pinax.reader.daily.v1alpha1"
	ReaderRecoveryLookupRequestV1Alpha1 = "pinax.reader.recovery_lookup.request.v1alpha1"
	ReaderRichDocumentRequestV1Alpha1   = "pinax.reader.rich_document.request.v1alpha1"
	ReaderRichAnnotationV1Alpha1        = "pinax.reader.rich_annotation.v1alpha1"
	ReaderRichDocumentV1Alpha1          = "pinax.reader.rich_document.v1alpha1"

	ReaderScopeMetadata  = "reader.metadata"
	ReaderScopeBody      = "reader.body"
	ReaderScopeRelations = "reader.relations"
	ReaderScopeAssets    = "reader.assets"

	ReaderListDefaultLimit            = 50
	ReaderListMaxLimit                = 200
	ReaderSnippetMaxChars             = 320
	ReaderOutlinePageMaxEntries       = 512
	ReaderDocumentPageMaxTextBytes    = 256 * 1024
	ReaderDocumentPageMaxNodes        = 512
	ReaderDocumentResponseMaxBytes    = 1024 * 1024
	ReaderDocumentSourceMaxBytes      = 8 * 1024 * 1024
	ReaderDocumentTotalMaxNodes       = 65536
	ReaderAssetRangeMaxBytes          = 8 * 1024 * 1024
	ReaderSourceExportRangeMaxBytes   = 1024 * 1024
	ReaderQueryMaxChars               = 512
	ReaderCursorMaxLength             = 2048
	ReaderAnchorMaxLength             = 512
	ReaderRevisionMaxLength           = 128
	ReaderSessionBootstrapMaxFrame    = 16 * 1024
	ReaderSessionBootstrapMaxDeadline = 15
	ReaderComposedMaxEmbeds           = 32
	ReaderGraphMaxNodes               = 200
	ReaderGraphMaxEdges               = 400
	ReaderRichMaxAnnotations          = 512
	ReaderRichMaxPayloadBytes         = 64 * 1024
	ReaderRichTotalPayloadBytes       = 256 * 1024
)

func readerDefinitions() []Definition {
	cursor := strMax(ReaderCursorMaxLength)
	limit := M{"type": "integer", "minimum": 1, "maximum": ReaderListMaxLimit, "default": ReaderListDefaultLimit}
	anchor := strLen(1, ReaderAnchorMaxLength)
	parent := strMax(ReaderAnchorMaxLength)
	pageAnchors := M{"type": "array", "minItems": 1, "maxItems": ReaderDocumentPageMaxNodes, "uniqueItems": true, "items": anchor}
	indexState := obj(M{"status": en("ready", "partial", "stale", "index_unavailable"), "watermark": str(), "generation": intMin(0)}, "status")
	limits := obj(M{
		"list_default_limit": ci(ReaderListDefaultLimit), "list_max_limit": ci(ReaderListMaxLimit),
		"snippet_max_chars": ci(ReaderSnippetMaxChars), "outline_page_max_entries": ci(ReaderOutlinePageMaxEntries),
		"document_page_max_text_bytes": ci(ReaderDocumentPageMaxTextBytes), "document_page_max_nodes": ci(ReaderDocumentPageMaxNodes),
		"document_response_max_bytes": ci(ReaderDocumentResponseMaxBytes), "document_source_max_bytes": ci(ReaderDocumentSourceMaxBytes),
		"document_total_max_nodes": ci(ReaderDocumentTotalMaxNodes), "asset_range_max_bytes": ci(ReaderAssetRangeMaxBytes),
		"source_export_range_max_bytes": ci(ReaderSourceExportRangeMaxBytes),
	})
	identity := obj(M{"object_id": strLen(1, 256), "revision": writerDigestValue(), "title": str()}, "object_id", "revision", "title")
	nullableIdentity := cloneValue(identity).(M)
	nullableIdentity["type"] = []any{"object", "null"}
	coverage := obj(M{"page_complete": bv(), "corpus_complete": bv()}, "page_complete", "corpus_complete")
	edge := func(status M, maxDepth int, withTarget bool) M {
		p := M{"embed_id": anchor, "parent_embed_id": parent, "source_anchor": anchor, "page_anchors": pageAnchors, "depth": intRange(1, maxDepth), "status": status}
		r := []string{"embed_id", "parent_embed_id", "source_anchor", "page_anchors", "depth", "status"}
		if withTarget {
			p["target"] = ref(ReaderEmbedTargetV1Alpha1)
			r = append(r, "target")
		}
		return obj(p, r...)
	}
	depthLimit := edge(cs("depth_limit"), 3, false)
	depthLimit["properties"].(M)["depth"] = ci(3)
	richCode := obj(M{"anchor": anchor, "page_anchors": pageAnchors, "kind": en("mermaid", "math"), "source": strMax(ReaderRichMaxPayloadBytes)}, "anchor", "page_anchors", "kind")
	richCallout := obj(M{
		"anchor": anchor, "page_anchors": pageAnchors, "kind": cs("callout"),
		"callout_kind": en("note", "abstract", "summary", "tldr", "info", "todo", "tip", "hint", "important", "success", "check", "done", "question", "help", "faq", "warning", "caution", "attention", "failure", "fail", "missing", "danger", "error", "bug", "example", "quote", "cite"),
		"title":        strMax(512), "fold": en("fixed", "expanded", "collapsed"),
	}, "anchor", "page_anchors", "kind", "callout_kind", "fold")
	docReqProps := M{"object_id": strLen(1, 256), "revision": writerDigestValue(), "cursor": cursor, "anchor": anchor, "outline_cursor": cursor}

	return []Definition{
		def(ReaderSourceV1Alpha1, obj(M{"schema_version": cs(ReaderSourceV1Alpha1), "session_id": str(), "binding_id": str(), "display_name": str(), "capabilities": arr(en(ReaderScopeMetadata, ReaderScopeBody, ReaderScopeRelations, ReaderScopeAssets)), "limits": limits, "index_state": indexState, "observed_at": dt()}, "schema_version", "session_id", "binding_id", "display_name", "capabilities", "limits", "index_state", "observed_at")),
		def(ReaderNoteCardV1Alpha1, obj(M{"object_id": str(), "title": str(), "title_state": M{"type": "string", "enum": []any{"present", "unavailable"}, "default": "present"}, "revision": str(), "uri": str(), "status": str(), "project_id": M{"type": []any{"string", "null"}}, "tags": sa(), "updated_at": dt()}, "object_id", "title", "revision", "uri", "status", "tags", "updated_at")),
		def(ReaderNoteListV1Alpha1, obj(M{"items": arr(ref(ReaderNoteCardV1Alpha1)), "next_cursor": cursor, "observed_at": dt(), "index_watermark": str(), "index_state": indexState}, "items", "observed_at", "index_watermark", "index_state")),
		def(ReaderSearchSnippetV1Alpha1, obj(M{"object_id": str(), "snippet": strMax(ReaderSnippetMaxChars)}, "object_id", "snippet")),
		def(ReaderSearchResultsV1Alpha1, obj(M{"items": arr(ref(ReaderNoteCardV1Alpha1)), "snippets": arr(ref(ReaderSearchSnippetV1Alpha1)), "next_cursor": cursor, "observed_at": dt(), "index_watermark": str(), "index_state": indexState}, "items", "snippets", "observed_at", "index_watermark", "index_state")),
		def(ReaderOutlineEntryV1Alpha1, obj(M{"anchor": str(), "title": str(), "position_ratio": M{"type": "number", "minimum": 0, "maximum": 1}, "level": intRange(1, 6)}, "anchor", "title", "level")),
		def(ReaderDocumentNodeV1Alpha1, obj(M{"type": en("paragraph", "heading", "list", "quote", "code", "table", "math_block", "math_inline", "image", "link", "continuation", "unsupported", "fence", "fence_failed"), "fence": str(), "payload": openObj(), "error_code": str(), "next_action": str(), "anchor": anchor, "text": str(), "children": arr(ref(ReaderDocumentNodeV1Alpha1)), "ref": str(), "language": str(), "inferred_language": str(), "span_start": intMin(0), "span_end": intMin(1), "span_header_index": intMin(0), "alt": str(), "block_anchor": anchor, "fragment_index": intMin(0), "last_fragment": bv(), "original_type": en("math_block", "paragraph", "heading", "list", "quote", "code", "table"), "header": sa()}, "type", "anchor")),
		def(ReaderDocumentV1Alpha1, obj(M{"schema_version": cs(ReaderDocumentV1Alpha1), "object_id": str(), "revision": str(), "current_revision": str(), "uri": str(), "stats": ref(ReaderStatsV1Alpha1), "nodes": arr(ref(ReaderDocumentNodeV1Alpha1)), "outline": arr(ref(ReaderOutlineEntryV1Alpha1)), "outline_cursor": cursor, "next_cursor": cursor, "complete": bv(), "content_bytes": intMin(0), "observed_at": dt(), "warnings": arr(ref(projectionWarningV1))}, "schema_version", "object_id", "revision", "current_revision", "uri", "nodes", "outline", "complete", "content_bytes", "observed_at")),
		def(ReaderLinkItemV1Alpha1, obj(M{"object_id": str(), "revision": str(), "anchor": str()}, "object_id")),
		def(ReaderLinkPageV1Alpha1, obj(M{"object_id": str(), "revision": str(), "direction": en("outgoing", "backlinks"), "items": arr(ref(ReaderLinkItemV1Alpha1)), "next_cursor": cursor, "relations_watermark": str(), "observed_at": dt()}, "object_id", "revision", "direction", "items", "relations_watermark", "observed_at")),
		def(ReaderAssetRefV1Alpha1, obj(M{"asset_ref": str(), "mime": str(), "size_bytes": intMin(0), "digest": str(), "availability": en("available", "unavailable")}, "asset_ref", "mime", "size_bytes", "digest", "availability")),
		def(ReaderSourceExportV1Alpha1, obj(M{"object_id": str(), "revision": str(), "media_type": cs("text/markdown; charset=utf-8"), "size_bytes": intMin(0), "digest": str()}, "object_id", "revision", "media_type", "size_bytes", "digest")),
		req(ReaderSourceRequestV1Alpha1, nil),
		req(ReaderNotesRequestV1Alpha1, M{"project_id": str(), "tag": M{"type": "array", "items": str(), "maxItems": 16, "description": "Multiple tags combine with AND semantics."}, "status": str(), "sort": M{"type": "string", "enum": []any{"updated_desc", "created_desc", "title_asc"}, "default": "updated_desc"}, "limit": limit, "cursor": cursor}),
		req(ReaderSearchRequestV1Alpha1, M{"q": M{"type": "string", "minLength": 1, "maxLength": ReaderQueryMaxChars, "description": "Keywords and whitespace-delimited $tag:, $in:, $updated:, $words:, $has: and $task: filters combine with AND. Never logged."}, "project_id": str(), "tag": arrMax(16, str()), "status": str(), "sort": M{"type": "string", "enum": []any{"relevance_desc"}}, "limit": limit, "cursor": cursor}, "q"),
		req(ReaderDocumentRequestV1Alpha1, M{"node_profile": en("editor"), "object_id": str(), "revision": strMax(ReaderRevisionMaxLength), "cursor": cursor, "anchor": M{"type": "string", "minLength": 1, "maxLength": ReaderAnchorMaxLength, "description": "cursor and anchor are mutually exclusive."}, "outline_cursor": cursor}, "object_id"),
		req(ReaderLinksRequestV1Alpha1, M{"object_id": str(), "revision": strMax(ReaderRevisionMaxLength), "direction": M{"type": "string", "enum": []any{"outgoing", "backlinks"}, "default": "outgoing"}, "limit": limit, "cursor": cursor}, "object_id", "revision"),
		req(ReaderAssetContentRequestV1Alpha1, M{"asset_ref": str(), "note_id": str(), "note_revision": strMax(ReaderRevisionMaxLength)}, "asset_ref", "note_id", "note_revision"),
		req(ReaderSourceExportRequestV1Alpha1, M{"object_id": str(), "revision": strMax(ReaderRevisionMaxLength)}, "object_id", "revision"),
		def(LocalSessionEventV1Alpha1, obj(M{"schema_version": cs(LocalSessionEventV1Alpha1), "type": en("ready", "error", "shutdown"), "session_id": str(), "session_nonce": str(), "binding_id": str(), "address": str(), "contract_digest": strPat("^sha256:[0-9a-f]{64}$"), "readonly": bv(), "code": str(), "message": str()}, "schema_version", "type")),
		def(LocalSessionBootstrapV1Alpha1, obj(M{"schema_version": cs(LocalSessionBootstrapV1Alpha1), "session_nonce": M{"type": "string", "minLength": 16, "maxLength": 128, "description": "Handshake correlation label only; never a credential."}, "bearer": M{"type": "string", "minLength": 43, "maxLength": 64, "description": "256-bit random bearer; stays in the private stdin frame and memory only."}, "binding_id": str(), "vault_root": M{"type": "string", "minLength": 1, "description": "Canonical vault root chosen by the trusted host; never echoed to readers."}, "scopes": M{"type": "array", "items": en(ReaderScopeMetadata, ReaderScopeBody, ReaderScopeRelations, ReaderScopeAssets, WriterScopeCapture, WriterScopeEditor, WriterScopeOrganizer), "minItems": 1, "uniqueItems": true, "description": "Owner-granted reader and writer scopes; writer scopes require readonly=false."}, "readonly": bv()}, "schema_version", "session_nonce", "bearer", "binding_id", "vault_root", "scopes", "readonly")),
		def(ReaderStatsV1Alpha1, obj(M{"word_count": intMin(0), "cjk_char_count": intMin(0), "latin_word_count": intMin(0), "char_count": intMin(0), "code_line_count": intMin(0), "estimated_read_minutes": intMin(0)}, "word_count", "cjk_char_count", "latin_word_count", "char_count", "code_line_count", "estimated_read_minutes")),
		req(ReaderMetaRequestV1Alpha1, M{"object_id": str(), "revision": strLen(1, ReaderRevisionMaxLength)}, "object_id"),
		def(ReaderMetaV1Alpha1, obj(M{"schema_version": cs(ReaderMetaV1Alpha1), "object_id": str(), "revision": writerDigestValue(), "title": str(), "created_at": str(), "updated_at": str(), "project_id": M{"type": []any{"string", "null"}}, "tags": sa(), "outgoing_count": intMin(0), "backlink_count": intMin(0), "stats": ref(ReaderStatsV1Alpha1)}, "schema_version", "object_id", "revision", "title", "created_at", "updated_at", "project_id", "tags", "outgoing_count", "backlink_count", "stats")),
		def(ReaderDailyDocumentRequestV1Alpha1, obj(M{"date": dateStr(), "timezone": strLen(1, 128), "object_id": strLen(1, 256), "revision": writerDigestValue(), "cursor": cursor, "anchor": anchor, "outline_cursor": cursor}, "date", "timezone", "object_id", "revision")),
		def(ReaderTagsRequestV1Alpha1, obj(M{"limit": limit, "cursor": cursor})),
		def(ReaderTagsV1Alpha1, obj(M{"schema_version": cs(ReaderTagsV1Alpha1), "binding_id": strLen(1, 256), "items": arrMax(ReaderListMaxLimit, obj(M{"tag_id": strLen(1, 80), "path": strLen(1, 512), "parent_id": str(), "virtual": bv(), "direct_count": intMin(0), "descendant_count": intMin(0)}, "tag_id", "path", "parent_id", "virtual", "direct_count", "descendant_count")), "next_cursor": cursor, "watermark": strLen(1, 128), "observed_at": dt(), "total_tags": intMin(0), "coverage": coverage}, "schema_version", "binding_id", "items", "watermark", "observed_at", "total_tags", "coverage")),
		def(ReaderGraphRequestV1Alpha1, obj(M{"mode": en("source", "local"), "object_id": strLen(1, 256), "revision": writerDigestValue(), "hops": intRange(1, 2), "limit": M{"type": "integer", "minimum": 2, "maximum": ReaderGraphMaxNodes, "default": ReaderGraphMaxNodes}, "cursor": cursor}, "mode")),
		def(ReaderGraphV1Alpha1, obj(M{"schema_version": cs(ReaderGraphV1Alpha1), "binding_id": strLen(1, 256), "mode": en("source", "local"), "object_id": str(), "revision": str(), "hops": intRange(0, 2), "nodes": arrMax(ReaderGraphMaxNodes, identity), "edges": arrMax(ReaderGraphMaxEdges, obj(M{"source_id": strLen(1, 256), "target_id": strLen(1, 256)}, "source_id", "target_id")), "next_cursor": cursor, "watermark": strLen(1, 128), "observed_at": dt(), "total_nodes": intMin(0), "total_edges": intMin(0), "coverage": coverage}, "schema_version", "binding_id", "mode", "object_id", "revision", "hops", "nodes", "edges", "watermark", "observed_at", "total_nodes", "total_edges", "coverage")),
		def(ReaderDailyRequestV1Alpha1, obj(M{"date": dateStr(), "timezone": strLen(1, 128)}, "date", "timezone")),
		def(ReaderDailyV1Alpha1, obj(M{"schema_version": cs(ReaderDailyV1Alpha1), "binding_id": strLen(1, 256), "date": strLen(1, 10), "timezone": strLen(1, 128), "status": en("found", "missing"), "note": nullableIdentity, "watermark": strLen(1, 128), "observed_at": dt()}, "schema_version", "binding_id", "date", "timezone", "status", "note", "watermark", "observed_at")),
		req(ReaderRichDocumentRequestV1Alpha1, docReqProps, "object_id", "revision"),
		def(ReaderRichAnnotationV1Alpha1, M{"oneOf": []any{richCode, richCallout}}),
		def(ReaderRichDocumentV1Alpha1, obj(M{"schema_version": cs(ReaderRichDocumentV1Alpha1), "document": ref(ReaderDocumentV1Alpha1), "annotations": arrMax(ReaderRichMaxAnnotations, ref(ReaderRichAnnotationV1Alpha1))}, "schema_version", "document", "annotations")),
		req(ReaderComposedRequestV1Alpha1, docReqProps, "object_id", "revision"),
		def(ReaderEmbedTargetV1Alpha1, obj(M{"object_id": strLen(1, 256), "revision": writerDigestValue(), "anchor": anchor}, "object_id", "revision")),
		def(ReaderEmbedV1Alpha1, M{"oneOf": []any{edge(en("expanded", "cycle"), 2, true), edge(en("unavailable", "unsupported"), 2, false), depthLimit}}),
		def(ReaderNodeOriginV1Alpha1, obj(M{"page_anchor": anchor, "embed_id": parent, "source_anchor": anchor}, "page_anchor", "embed_id", "source_anchor")),
		def(ReaderComposedDocumentV1Alpha1, obj(M{"schema_version": cs(ReaderComposedDocumentV1Alpha1), "rich_document": ref(ReaderRichDocumentV1Alpha1), "embeds": arrMax(ReaderComposedMaxEmbeds, ref(ReaderEmbedV1Alpha1)), "origins": arrMax(ReaderDocumentPageMaxNodes, ref(ReaderNodeOriginV1Alpha1))}, "schema_version", "rich_document", "embeds", "origins")),
		def(ReaderRecoveryLookupRequestV1Alpha1, obj(M{"operation_id": opID()}, "operation_id")),
	}
}
