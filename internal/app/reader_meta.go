package app

import (
	"context"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/render"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

// ReaderMeta describes one live ordinary note and its visible relations.
// All fields are observed from the same read-only scan.
type ReaderMeta struct {
	SchemaVersion string             `json:"schema_version"`
	ObjectID      string             `json:"object_id"`
	Revision      string             `json:"revision"`
	Title         string             `json:"title"`
	CreatedAt     string             `json:"created_at"`
	UpdatedAt     string             `json:"updated_at"`
	ProjectID     *string            `json:"project_id"`
	Tags          []string           `json:"tags"`
	OutgoingCount int                `json:"outgoing_count"`
	BacklinkCount int                `json:"backlink_count"`
	Stats         render.ReaderStats `json:"stats"`
}

func (s *Service) ReaderMeta(ctx context.Context, vault string, session ReaderSessionInfo, objectID, revision string) (domain.Projection, error) {
	const command = "reader.meta"
	fail := func(err error) (domain.Projection, error) { return errorProjection(command, err), err }
	if !session.HasScope(ReaderScopeMetadata) || !session.HasScope(ReaderScopeRelations) || !session.HasScope(ReaderScopeBody) {
		return fail(ReaderError("insufficient_scope", "Document metadata requires reader.metadata, reader.body and reader.relations", ""))
	}
	root, err := cleanVaultPath(vault)
	if err != nil {
		return fail(err)
	}
	notes, _, _, err := navigationSnapshot(ctx, root, false, false)
	if err != nil {
		return fail(err)
	}
	note, found := findNoteByObjectID(notes, objectID)
	if !found {
		return fail(ReaderError("reader_object_not_found", "The requested note is not visible", ""))
	}
	card := readerNoteCard(note)
	if revision != "" && revision != card.Revision {
		return fail(ReaderError("revision_unavailable", "The current revision differs from the requested revision", "Reopen the note at its current revision"))
	}
	if note.OversizedSource {
		e := ReaderError("document_too_large", "The document exceeds the interactive reading budget", "")
		return readerBudgetErrorProjection(command, e, objectID, card.Revision, int(note.RawSizeBytes)), e
	}
	outgoing, incoming := BuildEnhancedLinkGraph(notes)
	forward, _ := projectReaderRelationEdges(notes, outgoing[note.Path], "outgoing")
	back, _ := projectReaderRelationEdges(notes, incoming[note.Path], "backlinks")
	meta := ReaderMeta{
		SchemaVersion: catalogschema.ReaderMetaV1Alpha1,
		ObjectID:      objectID, Revision: card.Revision, Title: card.Title,
		CreatedAt: note.CreatedAt, UpdatedAt: card.UpdatedAt,
		ProjectID: card.ProjectID, Tags: card.Tags,
		OutgoingCount: len(forward), BacklinkCount: len(back),
		Stats: render.MeasureReaderBody(readerMarkdownBody(note)),
	}
	p := domain.NewProjection(command, "Reader document metadata observed.")
	p.Data = map[string]any{"meta": meta}
	return p, nil
}

// Leading and trailing blank lines do not contribute to the workspace reading
// canvas. Preserve indentation and trailing spaces on content lines, including
// the first line of indented code. Share backing storage with the legacy body.
func retainReaderBody(note *domain.Note, body string) {
	body = strings.Trim(body, "\r\n")
	note.Body = strings.TrimSpace(body)
	if body != note.Body {
		note.ReaderSourceBody = body
	}
}

func readerMarkdownBody(note domain.Note) string {
	if note.ReaderSourceBody != "" {
		return note.ReaderSourceBody
	}
	return note.Body
}
