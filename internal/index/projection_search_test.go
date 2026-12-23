package index

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
)

func noteRecordsForPath(t *testing.T, root, path string) []NoteRecord {
	t.Helper()
	var records []NoteRecord
	must(t, openTestDB(t, root).WithContext(context.Background()).Where("path = ?", path).Find(&records).Error)
	return records
}

func linksForNote(t *testing.T, root, path string) []LinkRecord {
	t.Helper()
	var links []LinkRecord
	must(t, openTestDB(t, root).Where("note_path = ?", path).Order("id asc").Find(&links).Error)
	return links
}

func indexSnapshot(t *testing.T, root string) []string {
	t.Helper()
	db := openTestDB(t, root)
	var notes []NoteRecord
	var links []LinkRecord
	must(t, db.Order("path asc").Find(&notes).Error)
	must(t, db.Order("note_path asc, target asc, target_path asc").Find(&links).Error)
	rows := make([]string, 0, len(notes)+len(links))
	for _, n := range notes {
		rows = append(rows, fmt.Sprintf("note|%s|%s|%s|%s", n.Path, n.NoteID, n.Title, n.SourceHash))
	}
	for _, l := range links {
		rows = append(rows, fmt.Sprintf("link|%s|%s|%s|%s|%v", l.NotePath, l.Target, l.TargetPath, l.Status, l.Broken))
	}
	return rows
}

func resultPaths(res SearchResult) []string {
	paths := make([]string, 0, len(res.Results))
	for _, item := range res.Results {
		paths = append(paths, item.Note.Path)
	}
	sort.Strings(paths)
	return paths
}

func TestIncrementalMatchesFullRebuildAndOperations(t *testing.T) {
	t.Parallel()
	initial := []domain.Note{
		{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\n[[B]] [[C]]\n", Tags: []string{"start"}},
		{ID: "note_b", Title: "B", Path: "notes/b.md", Body: "# B\nold body\n", Tags: []string{"keep"}},
		{ID: "note_c", Title: "C", Path: "notes/c.md", Body: "# C\nremove me\n", Tags: []string{"drop"}},
	}
	final := []domain.Note{
		{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\n[[B]] [[C]]\nchanged body\n", Tags: []string{"done"}},
		{ID: "note_b", Title: "B", Path: "notes/archive/b.md", Body: "# B\nold body\n", Tags: []string{"keep"}},
	}
	fullRoot, incRoot := newTemplateRoot(t), newTemplateRoot(t)
	mustRebuild(t, fullRoot, final)
	mustRebuild(t, incRoot, initial)

	if skip, err := UpdateNote(incRoot, NoteUpdate{Note: initial[0]}); err != nil || !skip.Skipped || skip.Parsed != 0 {
		t.Fatalf("hash skip = %#v err=%v", skip, err)
	}
	if res, err := UpdateNote(incRoot, NoteUpdate{Note: final[0], ModifiedUnix: 10, Size: int64(len(final[0].Body))}); err != nil || res.Skipped || res.Indexed != 1 {
		t.Fatalf("incremental update a: %#v err=%v", res, err)
	}
	_, err := UpdateNote(incRoot, NoteUpdate{OldPath: "notes/b.md", Note: final[1], ModifiedUnix: 11, Size: int64(len(final[1].Body))})
	must(t, err)
	if del, err := DeleteNote(incRoot, NoteDelete{Path: "notes/c.md"}); err != nil || del.Indexed != 1 || del.NotePath != "notes/c.md" {
		t.Fatalf("incremental delete c: %#v err=%v", del, err)
	}
	if got, want := indexSnapshot(t, incRoot), indexSnapshot(t, fullRoot); !reflect.DeepEqual(got, want) {
		t.Fatalf("incremental != full\ngot:  %v\nwant: %v", got, want)
	}
	for _, q := range []string{"changed", "old", "remove"} {
		a, err1 := Search(incRoot, SearchRequest{Query: q})
		b, err2 := Search(fullRoot, SearchRequest{Query: q})
		if err1 != nil || err2 != nil || !reflect.DeepEqual(resultPaths(a), resultPaths(b)) {
			t.Fatalf("search %q mismatch: %v vs %v (%v, %v)", q, resultPaths(a), resultPaths(b), err1, err2)
		}
	}
	if len(noteRecordsForPath(t, incRoot, "notes/b.md")) != 0 || len(linksForNote(t, incRoot, "notes/c.md")) != 0 {
		t.Fatal("stale moved/deleted projection remained")
	}
	linksA := linksForNote(t, incRoot, "notes/a.md")
	if len(linksA) != 2 || linksA[0].Status != "resolved" || linksA[0].TargetPath != "notes/archive/b.md" || linksA[1].Status != "broken" || !linksA[1].Broken {
		t.Fatalf("reclassified links = %#v", linksA)
	}

	// UpdateNote without prior vault scan (Init only).
	noScanRoot := newTemplateRoot(t)
	_, err = Init(noScanRoot)
	must(t, err)
	if res, err := UpdateNote(noScanRoot, NoteUpdate{Note: domain.Note{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "only input note"}}); err != nil || res.Parsed != 1 || res.Indexed != 1 {
		t.Fatalf("update without scan = %#v err=%v", res, err)
	}

	// Rename preserves target_object_id edge and updates current path.
	renRoot := newTemplateRoot(t)
	srcID, dstID := "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101", "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0102"
	mustRebuild(t, renRoot, []domain.Note{
		{ID: srcID, Title: "Source", Path: "notes/source.md", Body: "[[Target]]"},
		{ID: dstID, Title: "Target", Path: "notes/target.md"},
	})
	_, err = UpdateNote(renRoot, NoteUpdate{OldPath: "notes/target.md", Note: domain.Note{ID: dstID, Title: "Renamed", Path: "notes/renamed.md"}})
	must(t, err)
	backlinks, err := LinksByTargetObjectID(renRoot, dstID)
	if err != nil || len(backlinks) != 1 || backlinks[0].SourceObjectID != srcID || backlinks[0].TargetPath != "notes/renamed.md" || backlinks[0].Status != string(domain.LinkStatusResolved) {
		t.Fatalf("rename backlinks = %#v err=%v", backlinks, err)
	}
}

func TestSyncRefreshAndRefreshChanged(t *testing.T) {
	t.Parallel()
	root := newTemplateRoot(t)
	initial := []domain.Note{
		{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\n"},
		{ID: "note_b", Title: "B", Path: "notes/b.md", Body: "# B\n"},
		{ID: "note_c", Title: "C", Path: "notes/c.md", Body: "# C\n"},
	}
	mustRebuild(t, root, initial)
	final := []domain.Note{
		initial[0],
		{ID: "note_b", Title: "B", Path: "notes/b.md", Body: "# B\nchanged\n"},
		{ID: "note_c", Title: "C", Path: "notes/archive/c.md", Body: "# C\n"},
		{ID: "note_d", Title: "D", Path: "notes/d.md", Body: "# D\n"},
	}
	if sr, err := Sync(root, final); err != nil || sr.Created != 1 || sr.Changed != 1 || sr.Moved != 1 || sr.Deleted != 0 || sr.Skipped != 1 {
		t.Fatalf("sync result = %#v err=%v", sr, err)
	}
	if len(noteRecordsForPath(t, root, "notes/c.md")) != 0 || len(noteRecordsForPath(t, root, "notes/archive/c.md")) != 1 {
		t.Fatal("sync move projection mismatch")
	}
	if dr, err := Sync(root, nil); err != nil || dr.Deleted != 4 || len(noteRecordsForPath(t, root, "notes/a.md")) != 0 {
		t.Fatalf("sync delete = %#v err=%v", dr, err)
	}

	refRoot := newTemplateRoot(t)
	notes := []domain.Note{{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\n"}}
	if cr, err := Refresh(refRoot, notes, RefreshOptions{}); err != nil || cr.Scanned != 1 || cr.Indexed != 1 || cr.Created != 1 || cr.Batches != 1 || cr.IndexStatus != "fresh" {
		t.Fatalf("refresh missing = %#v err=%v", cr, err)
	}
	if fr, err := Refresh(refRoot, notes, RefreshOptions{}); err != nil || fr.Indexed != 0 || fr.Skipped != 1 || fr.IndexStatus != "fresh" {
		t.Fatalf("refresh fresh = %#v err=%v", fr, err)
	}

	rcRoot := newTemplateRoot(t)
	keep := domain.Note{ID: "note_b", Title: "B", Path: "notes/b.md", Body: "# B\nkeep\n"}
	removed := domain.Note{ID: "note_a", Title: "A", Path: "notes/a.md", Body: "# A\nremove\n"}
	mustRebuild(t, rcRoot, []domain.Note{removed, keep})
	if rc, err := RefreshChanged(rcRoot, []domain.Note{keep}, []domain.ChangedPath{{Path: "notes/a.md", ChangeKind: "deleted", ObjectKind: domain.VaultObjectKindNote}}, RefreshOptions{}); err != nil || rc.Scanned != 1 || rc.Deleted != 1 || rc.Failed != 0 || len(noteRecordsForPath(t, rcRoot, "notes/a.md")) != 0 || len(noteRecordsForPath(t, rcRoot, "notes/b.md")) != 1 {
		t.Fatalf("refresh changed = %#v err=%v", rc, err)
	}
}

func TestSearchTokenUnicodeLinksAndObjectRelation(t *testing.T) {
	t.Parallel()
	root := newTemplateRoot(t)
	objID := "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0101"
	notes := []domain.Note{
		{ID: objID, Title: "认证方案", Path: "notes/alpha.md", Tags: []string{"project/alpha"}, Project: "alpha", Folder: "research", Kind: "reference", Status: "active", Body: "searchable token [[Alpha|Short]] [[Alpha#Details]] ![[diagram.png]] [[Meeting]]\n"},
		{ID: "note_body", Title: "Auth A", Path: "notes/body.md", Body: "认证 checklist", Tags: []string{"auth"}},
		{ID: "note_m1", Title: "Meeting", Path: "notes/work/m1.md", Body: "# M1"},
		{ID: "note_m2", Title: "Meeting", Path: "notes/home/m2.md", Body: "# M2"},
	}
	mustRebuild(t, root, notes)

	byRaw := map[string]LinkRecord{}
	for _, l := range linksForNote(t, root, "notes/alpha.md") {
		byRaw[l.TargetRaw] = l
	}
	if len(byRaw) != 3 || byRaw["Alpha|Short"].TargetAlias != "Short" || byRaw["Alpha#Details"].TargetHeading != "Details" || byRaw["Meeting"].Status != string(domain.LinkStatusAmbiguous) || byRaw["Meeting"].Broken {
		t.Fatalf("enhanced wiki links = %#v", byRaw)
	}

	db := openTestDB(t, root)
	must(t, db.Model(&NoteTextRecord{}).Where("note_path = ?", "notes/alpha.md").Update("body_text", "").Error)
	if tokRes, err := Search(root, SearchRequest{Query: "searchable"}); err != nil || tokRes.Total != 1 || tokRes.Results[0].Note.Path != "notes/alpha.md" || !slices.Contains(tokRes.Results[0].MatchedFields, "body") {
		t.Fatalf("token search = %#v err=%v", tokRes, err)
	}
	if uniRes, err := Search(root, SearchRequest{Query: "认证"}); err != nil || !reflect.DeepEqual(resultPaths(uniRes), []string{"notes/alpha.md", "notes/body.md"}) {
		t.Fatalf("unicode search = %#v err=%v", uniRes, err)
	}

	must(t, db.Model(&TagRecord{}).Where("object_id = ?", objID).Update("note_path", "notes/old.md").Error)
	if relRes, err := Search(root, SearchRequest{Tags: []string{"project/alpha"}, Group: "alpha", Folder: "research", Kind: "reference", Status: "active"}); err != nil || relRes.Total != 1 || relRes.Results[0].Note.ID != objID || relRes.Results[0].Note.Path != "notes/alpha.md" {
		t.Fatalf("object relation search = %#v err=%v", relRes, err)
	}

	rows := ExtractLinkRows([]domain.Note{
		{ID: "note_src", Title: "Source", Path: "notes/source.md", Body: "[[Alias Target]] [[Alpha|Short]]\n"},
		{ID: "note_a", Title: "Alpha", Path: "notes/alpha.md", Frontmatter: map[string]string{"alias": "Alias Target"}},
	})
	if len(rows) != 2 || rows[0].Values["target_path"].Raw != "notes/alpha.md" || rows[1].Values["target_alias"].Raw != "Short" {
		t.Fatalf("ExtractLinkRows = %#v", rows)
	}
}

func TestLookupAPIMatchesAndRanking(t *testing.T) {
	t.Parallel()
	root := newTemplateRoot(t)
	writeIndexFixture(t, filepath.Join(root, "notes", "alpha.md"), "# Alpha")
	writeIndexFixture(t, filepath.Join(root, "notes", "content.md"), "# Content")
	writeIndexFixture(t, filepath.Join(root, "notes", "draft-idea.md"), "# Draft")
	writeIndexFixture(t, filepath.Join(root, "assets", "alpha.png"), "png")
	mustRebuild(t, root, []domain.Note{
		{ID: "note_alpha", Title: "Alpha Title", Path: "notes/alpha.md", Body: "alias:: hidden-alpha\nThe body contains deep lookup phrase.\n"},
		{ID: "note_content", Title: "Content", Path: "notes/content.md", Body: "alpha appears only in content"},
	})

	for _, tc := range []struct {
		req   LookupRequest
		path  string
		field domain.MatchField
	}{
		{LookupRequest{Query: "Alpha Title", Scope: "registered", Kind: "note"}, "notes/alpha.md", domain.MatchFieldTitle},
		{LookupRequest{Query: "hidden-alpha", Scope: "registered", Kind: "note"}, "notes/alpha.md", domain.MatchFieldAlias},
		{LookupRequest{Query: "deep lookup phrase", Scope: "registered", Kind: "note"}, "notes/alpha.md", domain.MatchFieldContent},
		{LookupRequest{Query: "draft-idea", Scope: "adoptable", Kind: "file"}, "notes/draft-idea.md", domain.MatchFieldStem},
		{LookupRequest{Query: "alpha", Scope: "assets", Kind: "asset"}, "assets/alpha.png", domain.MatchFieldStem},
	} {
		if res, err := Lookup(root, tc.req); err != nil || len(res.Candidates) != 1 || res.Candidates[0].Path != tc.path || !slices.Contains(res.Candidates[0].MatchFields, tc.field) {
			t.Fatalf("lookup %+v = %#v err=%v", tc.req, res, err)
		}
	}
	all, err := Lookup(root, LookupRequest{Query: "alpha", Scope: "all", Kind: "all"})
	if err != nil || len(all.Candidates) < 3 {
		t.Fatalf("ranking lookup = %#v err=%v", all, err)
	}
	last := all.Candidates[len(all.Candidates)-1]
	if last.Path != "notes/content.md" || !slices.Contains(last.MatchFields, domain.MatchFieldContent) || all.Candidates[0].Score <= last.Score {
		t.Fatalf("content match should rank behind identity matches: %#v", all.Candidates)
	}
}

func TestProjectionsAssetsFoldersPropertiesAndTrust(t *testing.T) {
	t.Parallel()
	assetRoot := newTemplateRoot(t)
	asset := domain.Asset{ObjectID: "018f22e2-7b6d-7a3a-8db8-1f7ddf0c0103", ID: "asset_index", Path: "assets/from-index.png", Filename: "from-index.png", Stem: "from-index", Extension: "png", MediaType: "image/png", Size: 12, SHA256: "abc123", ManagedStatus: domain.ManagedStatusManaged, Width: 3, Height: 2}
	must(t, ReplaceAssetProjection(assetRoot, []domain.Asset{asset}))
	if assets, st, err := ListAssets(assetRoot); err != nil || st.Status != "fresh" || len(assets) != 1 || assets[0].Width != 3 || assets[0].ObjectID != asset.ObjectID {
		t.Fatalf("ListAssets = %#v %#v %v", assets, st, err)
	}
	if found, st, err := FindAsset(assetRoot, "from-index"); err != nil || st.Status != "fresh" || found.ID != asset.ID || found.ObjectID != asset.ObjectID {
		t.Fatalf("FindAsset = %#v %#v %v", found, st, err)
	}

	root := newTemplateRoot(t)
	writeIndexFixture(t, filepath.Join(root, "spaces", "research", "note.md"), "# Note")
	writeIndexFixture(t, filepath.Join(root, "notes", "unmanaged.md"), "# Unmanaged")
	writeIndexFixture(t, filepath.Join(root, "assets", "diagram.png"), "png")
	writeIndexFixture(t, filepath.Join(root, "attachments", "spec.pdf"), "pdf")
	must(t, os.MkdirAll(filepath.Join(root, "empty", "managed"), 0o755))
	writeIndexFixture(t, filepath.Join(root, ".pinax", "folders.json"), `{"schema_version":"pinax.folders.v1","folders":[{"path":"spaces/research","purpose":"notes","managed_status":"managed"},{"path":"empty/managed","purpose":"generic","managed_status":"managed"}]}`)
	humanTrust := &domain.TrustSignals{
		Verified:   []domain.TrustActorEvent{{By: "agent:pinax/0.9.0", At: "2026-09-01T08:00:00+00:00"}, {By: "human:ye", At: "2026-09-06T10:30:00+00:00"}},
		StaleAfter: "2026-12-01T00:00:00+00:00",
	}
	notes := []domain.Note{
		{ID: "note_research", Title: "Research", Path: "spaces/research/note.md", Tags: []string{"pinax", "db"}, Status: "active", Kind: "reference", Body: "due:: 2026-06-09\npriority:: 2\npublished:: true\nrelated:: [[Beta]]\n![Diagram](../../assets/diagram.png)\n[Spec](attachments/spec.pdf)\n", Trust: humanTrust},
		{ID: "note_beta", Title: "Beta", Path: "notes/beta.md", Tags: []string{"db"}, Status: "done", Body: "priority:: high\n"},
	}
	if counts := mustRebuild(t, root, notes); counts.Folders < 3 {
		t.Fatalf("counts = %#v", counts)
	}
	if links, st, err := ListAssetLinks(root); err != nil || st.Status != "fresh" || len(links) != 2 || links[0].LinkKind != "embed" || links[1].LinkKind != "link" {
		t.Fatalf("ListAssetLinks = %#v %#v %v", links, st, err)
	}
	if files, st, err := ListVaultFiles(root); err != nil || st.Status != "fresh" || !slices.ContainsFunc(files, func(f VaultFileRecord) bool {
		return f.Path == "notes/unmanaged.md" && f.ManagedStatus == string(domain.ManagedStatusUnmanaged)
	}) {
		t.Fatalf("ListVaultFiles = %#v %#v %v", files, st, err)
	}
	if folders, st, err := ListFolders(root); err != nil || st.Status != "fresh" || !slices.ContainsFunc(folders, func(f FolderRecord) bool {
		return f.Path == "spaces/research" && f.NoteCount == 1 && f.ManagedStatus == "managed"
	}) {
		t.Fatalf("ListFolders = %#v %#v %v", folders, st, err)
	}

	rows := ExtractPropertyRows(notes)
	if rows[0].Values["due"].Type != domain.PropertyTypeDate || rows[0].Values["priority"].Type != domain.PropertyTypeNumber || rows[0].Values["published"].Type != domain.PropertyTypeBoolean || rows[0].Values["related"].Type != domain.PropertyTypeLink {
		t.Fatalf("inline property types = %#v", rows[0].Values)
	}
	defs := map[string]domain.PropertyDefinition{}
	for _, d := range InferPropertyDefinitions(rows) {
		defs[d.Name] = d
	}
	if defs["priority"].Type != domain.PropertyTypeMixed || defs["status"].Type != domain.PropertyTypeSelect || defs["tags"].Type != domain.PropertyTypeList {
		t.Fatalf("property defs = %#v", defs)
	}

	if human := noteRecordsForPath(t, root, "spaces/research/note.md")[0]; human.TrustTier != domain.TrustTierHuman || human.StaleAfter != "2026-12-01T00:00:00+00:00" || human.VerifiedAtLatest != "2026-09-06T10:30:00+00:00" {
		t.Fatalf("human trust = %#v", human)
	}
	notes[1].Trust = humanTrust
	_, err := Refresh(root, notes, RefreshOptions{})
	must(t, err)
	if refreshed := noteRecordsForPath(t, root, "notes/beta.md")[0]; refreshed.TrustTier != domain.TrustTierHuman {
		t.Fatalf("refresh trust = %#v", refreshed)
	}
	notes[1].Trust = nil
	_, err = UpdateNote(root, NoteUpdate{OldPath: notes[1].Path, Note: notes[1]})
	must(t, err)
	if cleared := noteRecordsForPath(t, root, "notes/beta.md")[0]; cleared.TrustTier != domain.TrustTierUnverified || cleared.StaleAfter != "" {
		t.Fatalf("cleared trust = %#v", cleared)
	}

	must(t, upsertMeta(openTestDB(t, root), "property_schema_version", "old", "now"))
	if st, err := Inspect(root, notes); err != nil || st.Status != "stale" || !strings.Contains(strings.Join(st.Evidence, ","), "property_schema_version=old") {
		t.Fatalf("stale property schema = %#v err=%v", st, err)
	}
}
