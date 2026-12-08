package schema

func readerMetaDefinitions() []Definition {
	count := map[string]any{"type": "integer", "minimum": 0}
	return []Definition{
		define(ReaderStatsV1Alpha1, closedObject(map[string]any{
			"word_count":             count,
			"cjk_char_count":         count,
			"latin_word_count":       count,
			"char_count":             count,
			"code_line_count":        count,
			"estimated_read_minutes": count,
		}, "word_count", "cjk_char_count", "latin_word_count", "char_count", "code_line_count", "estimated_read_minutes")),
		request(ReaderMetaRequestV1Alpha1, map[string]any{
			"object_id": stringValue(),
			"revision":  map[string]any{"type": "string", "minLength": 1, "maxLength": ReaderRevisionMaxLength},
		}, "object_id"),
		define(ReaderMetaV1Alpha1, closedObject(map[string]any{
			"schema_version": constString(ReaderMetaV1Alpha1),
			"object_id":      stringValue(),
			"revision":       writerDigestValue(),
			"title":          stringValue(),
			"created_at":     stringValue(),
			"updated_at":     stringValue(),
			"project_id":     map[string]any{"type": []any{"string", "null"}},
			"tags":           stringArrayValue(),
			"outgoing_count": count,
			"backlink_count": count,
			"stats":          refValue(ReaderStatsV1Alpha1),
		}, "schema_version", "object_id", "revision", "title", "created_at", "updated_at", "project_id", "tags", "outgoing_count", "backlink_count", "stats")),
	}
}
