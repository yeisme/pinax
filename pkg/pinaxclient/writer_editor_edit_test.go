package pinaxclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/yeisme/pinax/internal/app"
)

func TestWriterClientDesktopEditReplayAndConflict(t *testing.T) {
	server, bearer := writerClientServer(t, app.ReaderScopeMetadata, app.ReaderScopeBody, app.WriterScopeEditor)
	direct := writerClient(t, server.URL, bearer)
	ctx := t.Context()
	notes, err := direct.ReaderNotes(ctx, ReaderPageQuery{})
	if err != nil || len(notes.Items) == 0 {
		t.Fatalf("fixture reader list: %v", err)
	}
	note := notes.Items[0]
	request := WriterEditorEditRequest{ObjectID: note.ObjectID, ExpectedRevision: note.Revision, IdempotencyKey: "desktop-sdk-first", Body: "\n\n\t精确保留  \n"}
	preview, err := direct.WriterEditorEditPropose(ctx, request)
	if err != nil || preview.After != request.Body {
		t.Fatalf("desktop preview failed: %v", err)
	}
	request.IdempotencyKey, request.Body = "desktop-sdk-stale", "second draft"
	stale, err := direct.WriterEditorEditPropose(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	var requests atomic.Int32
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.URL.Path == "/v1/writer/proposals:apply" && requests.Add(1) == 1 && response.StatusCode == http.StatusOK {
			return errors.New("fixture discards response after actual owner commit")
		}
		return nil
	}
	forward := httptest.NewServer(proxy)
	defer forward.Close()
	client := writerClient(t, forward.URL, bearer)
	if _, err := client.WriterEditorEditApply(ctx, preview, "reviewed_proposal"); err == nil {
		t.Fatal("a lost response was reported as a success")
	} else {
		var unknown *Error
		if !errors.As(err, &unknown) || unknown.Code != CodeMutationOutcomeUnknown || unknown.OperationRef != preview.IdempotencyKey || requests.Load() != 1 {
			t.Fatalf("did not preserve the ambiguous operation: %v", err)
		}
	}
	receipt, err := client.WriterEditorEditApply(ctx, preview, "reviewed_proposal")
	if err != nil || receipt.Status != "succeeded" || requests.Load() != 2 {
		t.Fatalf("explicit replay failed: %v", err)
	}
	replayed, err := direct.WriterEditorEditApply(ctx, preview, "reviewed_proposal")
	if err != nil || !reflect.DeepEqual(receipt, replayed) {
		t.Fatalf("replayed receipt changed: %v", err)
	}
	_, err = direct.WriterEditorEditApply(ctx, stale, "reviewed_proposal")
	var conflict *Error
	if !errors.As(err, &conflict) || conflict.HTTPStatus != http.StatusConflict || conflict.Code != "revision_conflict" || conflict.Facts["current_revision"] != receipt.RevisionAfter {
		t.Fatalf("expected typed current revision conflict, got %v", err)
	}
	current, err := direct.WriterEditorSource(ctx, preview.ObjectID, receipt.RevisionAfter)
	if err != nil || current.Body != preview.After {
		t.Fatalf("saved source was changed by the rejected contender: %v", err)
	}
}
