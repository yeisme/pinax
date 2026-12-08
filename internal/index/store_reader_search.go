package index

import (
	"context"
	"slices"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/index/query"
)

// ReaderSearchProjection is a local index row joined to the current visible
// note at the same path, identity and source hash. Body and tags retain the
// existing index projection semantics, including indexed inline tags.
type ReaderSearchProjection struct {
	Project string
	Folder  string
	Updated string
	Tags    []string
	Text    *NoteTextRecord
}

// ReadReaderSearchProjections reads candidates and index health from the same
// private snapshot. A missing or stale row is never substituted with data
// from another object or revision. No schema setup or repair is performed.
func ReadReaderSearchProjections(ctx context.Context, root string, notes []domain.Note, withTags, withText bool) (Status, map[string]ReaderSearchProjection) {
	db, cleanup, status := openIndexInspection(root)
	if db == nil {
		return status, nil
	}
	defer cleanup()
	status, records := inspectIndexSnapshot(ctx, db, notes)
	visible := make(map[string]domain.Note, len(notes))
	for _, note := range notes {
		visible[note.Path] = note
	}
	projections := make(map[string]ReaderSearchProjection, len(notes))
	paths := make(map[string]string, len(notes))
	objectIDs := make([]string, 0, len(notes))
	for _, row := range records {
		note, ok := visible[row.Path]
		if !ok || row.IsSystem || row.ObjectID != note.ID || row.SourceHash != noteSourceHash(note) {
			continue
		}
		projections[row.Path] = ReaderSearchProjection{Project: row.Project, Folder: row.Folder, Updated: row.UpdatedAt}
		paths[row.ObjectID] = row.Path
		objectIDs = append(objectIDs, row.ObjectID)
	}
	q := query.Use(db)
	for ids := range slices.Chunk(objectIDs, defaultIndexBatchSize) {
		if withTags {
			tags, err := findTagsForObjectIDs(q, ctx, ids)
			if err != nil {
				return unreadableIndexInspection(err), nil
			}
			for _, tag := range tags {
				if paths[tag.ObjectID] != tag.NotePath {
					continue
				}
				projection := projections[tag.NotePath]
				projection.Tags = append(projection.Tags, tag.Tag)
				projections[tag.NotePath] = projection
			}
		}
		if withText {
			texts, err := findTextsForObjectIDs(q, ctx, ids)
			if err != nil {
				return unreadableIndexInspection(err), nil
			}
			for _, body := range texts {
				note := visible[body.NotePath]
				if paths[body.ObjectID] != body.NotePath || note.OversizedSource || body.BodyText != note.Body {
					continue
				}
				projection := projections[body.NotePath]
				projection.Text = body
				projections[body.NotePath] = projection
			}
		}
	}
	return status, projections
}
