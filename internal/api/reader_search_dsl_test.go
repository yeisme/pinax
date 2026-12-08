package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/app"
	noteindex "github.com/yeisme/pinax/internal/index"
)

func TestReaderAccessSearchDSLHTTP(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(rel, id, title, project, folder, updated, tags, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		content := fmt.Sprintf("---\nschema_version: pinax.note.v1\nnote_id: %s\ntitle: %s\nproject: %s\nfolder: %s\nstatus: active\ntags: [%s]\nupdated_at: %s\n---\n\n%s", id, title, project, folder, tags, updated, body)
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const alpha = "notes/atlas/spec/alpha.md"
	const alphaBody = "release plan 中文 #inline-tag\n\n![figure](https://example.invalid/fig)\n\n\x60\x60\x60go\nfunc main() {}\n\x60\x60\x60\n\nFormula $x^2$.\n\n| a | b |\n|---|---|\n| x | y |\n\n- [ ] Launch\n"
	write(alpha, "note_alpha", "Alpha", "atlas", "spec", "2030-03-02T10:00:00Z", "blue, release", alphaBody)
	write("notes/atlas/spec/beta.md", "note_beta", "Beta", "atlas", "spec", "2030-02-20T10:00:00Z", "blue, release", "release plan\n\n- [x] Launch")
	write("notes/zoo/reference/short.md", "note_short", "Short", "zoo", "reference", "2030-03-10T10:00:00Z", "blue", "Hi 中文")
	write("notes/atlas/.hidden.md", "note_hidden", "Hidden", "atlas", "spec", "2030-03-02T10:00:00Z", "blue, release", alphaBody)
	write("notes/atlas/spec/quoted-literals.md", "note_literals", "Literals", "atlas", "spec", "2029-10-13T10:00:00Z", "", "\x60\x60\x60text\n- [ ] fake task\n$x^2$\n![fake](image.png)\n\x60\x60\x60\n\n$future:literal")

	now := time.Date(2030, 3, 9, 10, 0, 0, 0, time.UTC)
	svc := app.NewService().WithNowFunc(func() time.Time { return now })
	if _, err := svc.IndexRefresh(context.Background(), app.IndexRefreshRequest{VaultPath: root}); err != nil {
		t.Fatal(err)
	}
	sessions, err := NewReaderSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	newBearer := func(id, scope string) string {
		t.Helper()
		bearer, err := app.GenerateReaderBearer()
		if err != nil {
			t.Fatal(err)
		}
		if err := sessions.Create(ReaderSession{SessionID: id, BindingID: id, Scopes: []string{scope}}, bearer); err != nil {
			t.Fatal(err)
		}
		return bearer
	}
	metadataBearer := newBearer("search-meta", app.ReaderScopeMetadata)
	bearer := newBearer("search-body", app.ReaderScopeBody)
	server := httptest.NewServer(NewServerWithOptions(svc, root, ServerOptions{ReaderSessions: sessions}).Handler())
	t.Cleanup(server.Close)
	search := func(query string, extra url.Values) app.ReaderSearchResults {
		t.Helper()
		if extra == nil {
			extra = url.Values{}
		}
		extra.Set("q", query)
		status, body := readerDo(t, server, bearer, "/v1/reader/search?"+extra.Encode())
		if status != http.StatusOK {
			t.Fatalf("search %q status=%d body=%s", query, status, body)
		}
		var result struct {
			Data struct {
				Search app.ReaderSearchResults
			}
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		return result.Data.Search
	}
	ids := func(result app.ReaderSearchResults) []string {
		out := make([]string, len(result.Items))
		for i, item := range result.Items {
			out[i] = item.ObjectID
		}
		return out
	}
	for _, test := range []struct {
		query string
		want  []string
	}{
		{query: "release $tag:#BLUE plan $in:atlas/spec $updated:7d $words:>3 $has:image $has:code $has:table $has:formula $task:open", want: []string{"note_alpha"}},
		{query: "release plan", want: []string{"note_alpha", "note_beta"}},
		{query: "$tag:inline-tag", want: []string{"note_alpha"}},
		{query: "$tag:blue $tag:release", want: []string{"note_alpha", "note_beta"}},
		{query: "$in:atlas $updated:2030-02", want: []string{"note_beta"}},
		{query: "$in:spec $updated:2030-03-02", want: []string{"note_alpha"}},
		{query: "$in:notes/atlas $updated:30d", want: []string{"note_alpha", "note_beta"}},
		{query: "$in:notes/atl"},
		{query: "$task:done", want: []string{"note_beta"}},
		{query: "$task:done $task:open"},
		{query: "$has:formula", want: []string{"note_alpha"}},
		{query: "$has:image", want: []string{"note_alpha"}},
		{query: "$has:table", want: []string{"note_alpha"}},
		{query: "$has:code", want: []string{"note_alpha", "note_literals"}},
		{query: "$in:zoo $words:>=3 $words:<4", want: []string{"note_short"}},
		{query: "$in:zoo $words:>3"},
		{query: "$in:zoo $words:<3"},
		{query: "$future:literal", want: []string{"note_literals"}},
	} {
		if got := ids(search(test.query, nil)); !slices.Equal(got, test.want) {
			t.Errorf("search %q = %v, want %v", test.query, got, test.want)
		}
	}
	if got := ids(search("$tag:blue", url.Values{"tag": {"release"}})); !slices.Equal(got, []string{"note_alpha", "note_beta"}) {
		t.Errorf("query parameter and DSL conjunction = %v", got)
	}
	pageOne := search("$tag:blue", url.Values{"limit": {"1"}})
	pageTwo := search("$tag:blue", url.Values{"limit": {"1"}, "cursor": {pageOne.NextCursor}})
	pageThree := search("$tag:blue", url.Values{"limit": {"1"}, "cursor": {pageTwo.NextCursor}})
	gotPages := append(append(ids(pageOne), ids(pageTwo)...), ids(pageThree)...)
	if !slices.Equal(gotPages, []string{"note_alpha", "note_beta", "note_short"}) || pageOne.NextCursor == "" || pageTwo.NextCursor == "" || pageThree.NextCursor != "" {
		t.Fatalf("pagination IDs=%v, last cursor empty=%v", gotPages, pageThree.NextCursor == "")
	}
	wrongQuery := url.Values{"q": {"$tag:release"}, "cursor": {pageOne.NextCursor}}
	if status, body := readerDo(t, server, bearer, "/v1/reader/search?"+wrongQuery.Encode()); status != http.StatusBadRequest || !strings.Contains(body, "reader_cursor_invalid") {
		t.Fatalf("cross-query cursor status=%d body=%s", status, body)
	}
	bad := url.Values{"q": {"$updated:fixture-secret-unsupported"}}
	if status, body := readerDo(t, server, bearer, "/v1/reader/search?"+bad.Encode()); status != http.StatusBadRequest || !strings.Contains(body, "reader_request_invalid") || strings.Contains(body, "fixture-secret-unsupported") {
		t.Fatalf("invalid filter status=%d body=%s", status, body)
	}
	if status, _ := readerDo(t, server, metadataBearer, "/v1/reader/search?q="+url.QueryEscape("$tag:blue")); status != http.StatusForbidden {
		t.Fatalf("metadata search status=%d", status)
	}
	write(alpha, "note_alpha", "Alpha", "atlas", "spec", "2030-03-02T10:00:00Z", "blue, release", "Externally edited.")
	stale := search("$tag:blue", nil)
	if stale.IndexState.Status != "stale" || !slices.Equal(ids(stale), []string{"note_beta", "note_short"}) {
		t.Fatalf("stale search = status %q, items %v", stale.IndexState.Status, ids(stale))
	}
	oldPage := url.Values{"q": {"$tag:blue"}, "cursor": {pageOne.NextCursor}}
	if status, body := readerDo(t, server, bearer, "/v1/reader/search?"+oldPage.Encode()); status != http.StatusGone || !strings.Contains(body, "reader_cursor_expired") {
		t.Fatalf("stale cursor status=%d body=%s", status, body)
	}
}

func TestReaderAccessSearchDSLHTTPPartialAndMissingIndex(t *testing.T) {
	t.Parallel()
	root := readerHTTPVault(t)
	if err := noteindex.RemoveNoteTextForTest(root, "notes/alpha.md"); err != nil {
		t.Fatal(err)
	}
	server, _, _, bearer := newReaderTestServer(t, root)
	indexPath := filepath.Join(root, ".pinax", "index.sqlite")
	before, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	indexBefore, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	query := "/v1/reader/search?q=" + url.QueryEscape("$words:>=0")
	status, body := readerDo(t, server, bearer, query)
	if status != http.StatusOK || strings.Contains(body, "note_alpha") || !strings.Contains(body, "note_beta") || !strings.Contains(body, "partial") {
		t.Fatalf("partial index search status=%d body=%s", status, body)
	}
	after, err := os.Stat(indexPath)
	if err != nil || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("index mtime changed: %v", err)
	}
	indexAfter, err := os.ReadFile(indexPath)
	if err != nil || !slices.Equal(indexBefore, indexAfter) {
		t.Fatalf("index bytes changed: %v", err)
	}
	for _, sidecar := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(indexPath + sidecar); !os.IsNotExist(err) {
			t.Fatalf("search created index sidecar %s: %v", sidecar, err)
		}
	}
	if err := os.Remove(indexPath); err != nil {
		t.Fatal(err)
	}
	if status, body := readerDo(t, server, bearer, query); status != http.StatusServiceUnavailable || !strings.Contains(body, "index_unavailable") {
		t.Fatalf("missing index search status=%d body=%s", status, body)
	}
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("search recreated missing index: %v", err)
	}
}
