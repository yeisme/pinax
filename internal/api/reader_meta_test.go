package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/app"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

func TestReaderMetaDocumentLinksNeverMutate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "notes")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	alpha := filepath.Join(dir, "alpha.md")
	const created = "2025-01-01T00:00:00Z"
	const edited = "2025-02-02T03:04:05Z"
	source := "---\nschema_version: pinax.note.v1\nnote_id: note_alpha\ntitle: Alpha\nproject: orchard\ntags: [draft]\ncreated_at: " + created + "\nupdated_at: " + edited + "\n---\n\n# First\n\n中文 can't $x+y$ [[note_beta]].\n\n## End\n\n$$a=b$$\n\n```\npackage main\nfunc main() {}\n```\n"
	files := map[string]string{alpha: source, filepath.Join(dir, "beta.md"): "---\nschema_version: pinax.note.v1\nnote_id: note_beta\ntitle: Beta\n---\n\n[[note_alpha]]\n"}
	stamp := time.Unix(1_687_654_321, 0)
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	revision := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(source)))
	server, sessions, metadata, full := newReaderTestServer(t, root)
	const base = "/v1/reader/notes/note_alpha/"
	for _, missing := range []string{app.ReaderScopeMetadata, app.ReaderScopeRelations, app.ReaderScopeBody} {
		var scopes []string
		for _, scope := range []string{app.ReaderScopeMetadata, app.ReaderScopeRelations, app.ReaderScopeBody} {
			if scope != missing {
				scopes = append(scopes, scope)
			}
		}
		bearer, err := app.GenerateReaderBearer()
		if err != nil {
			t.Fatal(err)
		}
		if err := sessions.Create(ReaderSession{SessionID: missing, BindingID: "test", Scopes: scopes}, bearer); err != nil {
			t.Fatal(err)
		}
		if status, _ := readerDo(t, server, bearer, base+"meta"); status != http.StatusForbidden {
			t.Fatalf("missing %s status=%d", missing, status)
		}
	}
	get := func(path, key, schema string, target any) {
		t.Helper()
		status, body := readerDo(t, server, full, base+path)
		if status != 200 {
			t.Fatalf("%s status=%d body=%s", path, status, body)
		}
		var p struct{ Data map[string]json.RawMessage }
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		v := p.Data[key]
		var raw any
		if err := json.Unmarshal(v, &raw); err != nil {
			t.Fatal(err)
		}
		if err := catalogschema.ValidatePayload(catalogschema.Default(), schema, raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(v, target); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		var meta app.ReaderMeta
		get("meta?revision="+revision, "meta", catalogschema.ReaderMetaV1Alpha1, &meta)
		if meta.ObjectID != "note_alpha" || meta.Revision != revision || meta.Title != "Alpha" || meta.CreatedAt != created || meta.UpdatedAt != edited || meta.ProjectID == nil || *meta.ProjectID != "orchard" || strings.Join(meta.Tags, ",") != "draft" || meta.OutgoingCount != 1 || meta.BacklinkCount != 1 || meta.Stats.CJKCharCount != 2 || meta.Stats.CodeLineCount != 2 {
			t.Fatalf("unexpected metadata %+v", meta)
		}
		for _, profile := range []string{"", "&node_profile=editor"} {
			var doc app.ReaderDocumentPage
			get("document?revision="+revision+profile, "document", catalogschema.ReaderDocumentV1Alpha1, &doc)
			if doc.Stats == nil || *doc.Stats != meta.Stats || doc.Revision != revision || doc.CurrentRevision != revision || len(doc.Outline) != 2 || doc.Outline[0].Level != 1 || doc.Outline[1].Level != 2 || doc.Outline[0].PositionRatio == nil || doc.Outline[1].PositionRatio == nil || *doc.Outline[0].PositionRatio != 0 || *doc.Outline[1].PositionRatio <= 0 {
				t.Fatalf("document projection mismatch: %+v", doc)
			}
			encoded, err := json.Marshal(doc.Nodes)
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range []string{"math_inline", "math_block", "inferred_language"} {
				if strings.Contains(string(encoded), kind) != (profile != "") {
					t.Fatalf("profile %q field/kind %s nodes=%s", profile, kind, encoded)
				}
			}
		}
		for _, direction := range []string{"outgoing", "backlinks"} {
			var links app.ReaderLinkPage
			get("links?direction="+direction+"&revision="+revision, "links", catalogschema.ReaderLinkPageV1Alpha1, &links)
			if len(links.Items) != 1 || links.Items[0].ObjectID != "note_beta" || links.Revision != revision {
				t.Fatalf("%s links=%+v", direction, links)
			}
		}
	}
	if status, _ := readerDo(t, server, metadata, base+"meta"); status != 403 {
		t.Fatalf("metadata-only status %d", status)
	}
	for _, item := range []struct {
		path   string
		status int
	}{{"meta?revision=stale", 409}, {"meta?revision=a&revision=b", 400}, {"meta?unexpected=yes", 400}, {"document?node_profile=other", 400}} {
		if status, _ := readerDo(t, server, full, base+item.path); status != item.status {
			t.Fatalf("%s status=%d", item.path, status)
		}
	}
	for path, body := range files {
		v, err := os.ReadFile(path)
		if err != nil || string(v) != body {
			t.Fatalf("%s changed, err=%v", path, err)
		}
		info, err := os.Stat(path)
		if err != nil || !info.ModTime().Equal(stamp) {
			t.Fatalf("%s mtime changed, err=%v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".pinax")); !os.IsNotExist(err) {
		t.Fatalf("reader initialized owner state: %v", err)
	}
}

// The legacy index stores trimmed body text. Its first line may lose a code
// indent, even though the file's full-content revision still pins those bytes.
func TestReaderMetaFirstLineCodeMatchesSearch(t *testing.T) {
	root := readerHTTPVault(t)
	content := "---\nschema_version: pinax.note.v1\nnote_id: note_first_code\ntitle: Initial indent\n---\n\n    func main() {}\n\n中文\n"
	if err := os.WriteFile(filepath.Join(root, "notes", "indented.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.NewService().IndexRefresh(t.Context(), app.IndexRefreshRequest{VaultPath: root}); err != nil {
		t.Fatal(err)
	}
	server, _, _, bearer := newReaderTestServer(t, root)
	for _, path := range []string{"/v1/reader/notes/note_first_code/meta", "/v1/reader/notes/note_first_code/document?node_profile=editor"} {
		status, raw := readerDo(t, server, bearer, path)
		if status != 200 {
			t.Fatalf("%s returned %d: %s", path, status, raw)
		}
		var envelope struct {
			Data map[string]struct {
				Stats struct {
					Words     int `json:"word_count"`
					CodeLines int `json:"code_line_count"`
				} `json:"stats"`
			}
		}
		if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
			t.Fatal(err)
		}
		for _, entry := range envelope.Data {
			if entry.Stats.CodeLines != 1 || entry.Stats.Words != 2 {
				t.Fatalf("%s stats=%+v", path, entry.Stats)
			}
		}
	}
	status, body := readerDo(t, server, bearer, "/v1/reader/search?q=%24has%3Acode+%24words%3A%3C3")
	if status != 200 || !strings.Contains(body, "note_first_code") {
		t.Fatalf("first-line indented code search status=%d, %s", status, body)
	}
}
