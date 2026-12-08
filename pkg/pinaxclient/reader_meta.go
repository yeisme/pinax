package pinaxclient

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"

	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

type ReaderStats struct {
	WordCount            int `json:"word_count"`
	CJKCharCount         int `json:"cjk_char_count"`
	LatinWordCount       int `json:"latin_word_count"`
	CharCount            int `json:"char_count"`
	CodeLineCount        int `json:"code_line_count"`
	EstimatedReadMinutes int `json:"estimated_read_minutes"`
}

type ReaderMeta struct {
	SchemaVersion string      `json:"schema_version"`
	ObjectID      string      `json:"object_id"`
	Revision      string      `json:"revision"`
	Title         string      `json:"title"`
	CreatedAt     string      `json:"created_at"`
	UpdatedAt     string      `json:"updated_at"`
	ProjectID     *string     `json:"project_id"`
	Tags          []string    `json:"tags"`
	OutgoingCount int         `json:"outgoing_count"`
	BacklinkCount int         `json:"backlink_count"`
	Stats         ReaderStats `json:"stats"`
}

// ReaderMeta returns current document statistics. Supply a revision to detect
// edits between opening the document and reading its metadata.
func (c *Client) ReaderMeta(ctx context.Context, objectID, revision string) (ReaderMeta, error) {
	if strings.TrimSpace(objectID) == "" || strings.ContainsAny(objectID, "/\\?#\x00") || !utf8.ValidString(objectID) || (revision != "" && !validSHA256Digest(revision)) {
		return ReaderMeta{}, newError(CodeRequestInvalid, "Document metadata requires a valid note identity", nil)
	}
	query := url.Values{}
	readerSetIfPresent(query, "revision", revision)
	p, err := c.getReaderProjection(ctx, "/v1/reader/notes/"+url.PathEscape(objectID)+"/meta", query)
	if err != nil {
		return ReaderMeta{}, err
	}
	var raw struct {
		Meta map[string]any `json:"meta"`
	}
	var data struct {
		Meta ReaderMeta `json:"meta"`
	}
	if p.Command != "reader.meta" || json.Unmarshal(p.Data, &raw) != nil || catalogschema.ValidatePayload(catalogschema.Default(), catalogschema.ReaderMetaV1Alpha1, raw.Meta) != nil || json.Unmarshal(p.Data, &data) != nil || data.Meta.ObjectID != objectID || (revision != "" && data.Meta.Revision != revision) {
		return ReaderMeta{}, newError(CodeUpstreamInvalidResponse, "Document metadata has an invalid schema or identity", nil)
	}
	return data.Meta, nil
}
