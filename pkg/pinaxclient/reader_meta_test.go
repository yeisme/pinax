package pinaxclient

import (
	"context"
	"testing"

	"github.com/yeisme/pinax/internal/app"
)

func TestReaderClientDocumentMeta(t *testing.T) {
	t.Parallel()
	server, bearer := readerClientServer(t, app.ReaderScopeBody, app.ReaderScopeMetadata, app.ReaderScopeRelations)
	c, err := New(Config{BaseURL: server.URL, Token: bearer})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	doc, err := c.ReaderDocument(ctx, ReaderDocumentRequest{ObjectID: "note_alpha", NodeProfile: "editor"})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := c.ReaderMeta(ctx, "note_alpha", doc.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Stats == nil || *doc.Stats != meta.Stats || meta.Stats.WordCount == 0 || meta.OutgoingCount != 1 || meta.Revision != doc.Revision || meta.Title != "Alpha" || len(doc.Outline) != 1 || doc.Outline[0].PositionRatio == nil {
		t.Fatalf("meta %+v doc %+v", meta, doc)
	}
	if _, err := c.ReaderMeta(ctx, "../alpha", ""); err == nil {
		t.Fatal("invalid note ID accepted")
	}
}
