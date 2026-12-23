package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	noterender "github.com/yeisme/pinax/internal/render"
	"github.com/yeisme/pinax/internal/sqlitedsn"
)

func tagPlanTree(t *testing.T, root string) map[string]string {
	t.Helper()
	res := map[string]string{}
	if err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if e.IsDir() {
			res[rel] = "dir"
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		res[rel] = hex.EncodeToString(sum[:])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return res
}

func noteProposalFixture(t *testing.T) (*Service, string, string) {
	t.Helper()
	svc := NewService()
	root := newTestVault(t, svc)
	return svc, root, ""
}

func readerFixture(t *testing.T) (*Service, string, ReaderSessionInfo, []byte) {
	t.Helper()
	tc, ctx := newTC(t), context.Background()
	svc, root, _ := noteProposalFixture(t)
	tc.proj(svc.CreateProject(ctx, ProjectRequest{VaultPath: root, Slug: "alpha", Name: "Alpha"}))
	tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Target Note", Body: "# Target Heading\n\nTarget body paragraph ^blk1\n", Tags: []string{"work/plan"}, Project: "alpha", Dir: "alpha"}))
	tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Main Note", Body: "# Intro\n\nSee [[Target Note#Target Heading]]\n\n![[Target Note]]\n\n- [ ] open task\n- [x] done task\n\n```go\nfmt.Println(1)\n```\n\n| A | B |\n| - | - |\n| 1 | 2 |\n", Tags: []string{"work/spec"}, Project: "alpha", Dir: "alpha"}))
	tc.proj(svc.RebuildIndex(ctx, VaultRequest{VaultPath: root}))
	return svc, root, ReaderSessionInfo{SessionID: "sess-reader-1", BindingID: "bind-reader-1", Scopes: []string{ReaderScopeMetadata, ReaderScopeBody, ReaderScopeRelations, ReaderScopeAssets}}, []byte("0123456789abcdef0123456789abcdef")
}

func writerFixture(t *testing.T) (*Service, string, ReaderSessionInfo, []byte, domain.Note) {
	t.Helper()
	tc, ctx := newTC(t), context.Background()
	svc, root, _ := noteProposalFixture(t)
	created := tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Editable", Body: "Initial body", Tags: []string{"work/old", "keep"}, Dir: "index"}))
	tc.ok(refreshIndex(root))
	notes, _ := readerScanNotes(root)
	note, ok := findNoteByObjectID(ordinaryNotes(notes), created.Facts["note_id"])
	tc.want(ok, "note not found")
	return svc, root, ReaderSessionInfo{SessionID: "sess-writer-1", BindingID: "bind-writer-1", Scopes: []string{ReaderScopeMetadata, ReaderScopeBody, ReaderScopeRelations, WriterScopeCapture, WriterScopeEditor, WriterScopeOrganizer}}, []byte("fedcba9876543210fedcba9876543210"), note
}

func TestReaderAccessSearchAndPaginationMatrix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("source_notes_cursor_and_scopes", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, secret := readerFixture(t)
		desc := tc.proj(svc.ReaderSource(ctx, ReaderSourceRequest{VaultPath: root, Session: sess})).Data.(map[string]any)["source"].(ReaderSourceDescriptor)
		tc.want(desc.IndexState.Status == "ready" && len(desc.Capabilities) == 4, "source=%#v", desc)
		tc.fail("insufficient_scope")(svc.ReaderSource(ctx, ReaderSourceRequest{VaultPath: root, Session: ReaderSessionInfo{SessionID: "s"}}))
		tc.fail("reader_request_invalid")(svc.ReaderNotes(ctx, ReaderNotesRequest{VaultPath: root, Session: sess, Query: ReaderPageQuery{ProjectID: "unknown"}, CursorSecret: secret}))
		list1 := tc.proj(svc.ReaderNotes(ctx, ReaderNotesRequest{VaultPath: root, Session: sess, Query: ReaderPageQuery{Limit: 1, Sort: "title_asc"}, CursorSecret: secret})).Data.(map[string]any)["notes"].(ReaderNoteList)
		tc.want(len(list1.Items) == 1 && list1.NextCursor != "", "page1=%#v", list1)
		list2 := tc.proj(svc.ReaderNotes(ctx, ReaderNotesRequest{VaultPath: root, Session: sess, Query: ReaderPageQuery{Limit: 1, Sort: "title_asc", Cursor: list1.NextCursor}, CursorSecret: secret})).Data.(map[string]any)["notes"].(ReaderNoteList)
		tc.want(len(list2.Items) == 1 && list2.Items[0].ObjectID != list1.Items[0].ObjectID, "page2=%#v", list2)
		tc.fail("reader_cursor_invalid")(svc.ReaderNotes(ctx, ReaderNotesRequest{VaultPath: root, Session: sess, Query: ReaderPageQuery{Limit: 1, Sort: "title_asc", Cursor: "bad.cursor"}, CursorSecret: secret}))
		tok, err := GenerateReaderBearer()
		tc.want(err == nil && len(tok) >= 32, "bearer=%q %v", tok, err)
	})

	t.Run("search_and_dsl_filters", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, secret := readerFixture(t)
		for _, c := range []struct {
			q       string
			wantMin int
			wantErr string
		}{
			{"Main", 1, ""}, {"$tag:work/spec $has:code $has:table $task:open $task:done", 1, ""},
			{"$in:alpha $words:>1", 1, ""}, {"$updated:30d", 1, ""},
			{"", 0, "reader_request_invalid"}, {"$has:bogus", 0, "reader_request_invalid"}, {"$words:bad", 0, "reader_request_invalid"},
		} {
			p, err := svc.ReaderSearch(ctx, ReaderSearchRequest{VaultPath: root, Session: sess, QueryText: c.q, Query: ReaderPageQuery{Limit: 10}, CursorSecret: secret})
			if c.wantErr != "" {
				tc.want(domain.ErrorCode(err) == c.wantErr, "q=%q err=%v want %s", c.q, err, c.wantErr)
				continue
			}
			tc.ok(err)
			tc.want(len(p.Data.(map[string]any)["search"].(ReaderSearchResults).Items) >= c.wantMin, "q=%q", c.q)
		}
	})
}

func TestReaderDocumentRichComposedAndResources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("document_editor_profile_rich_and_composed", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, secret := readerFixture(t)
		notes, err := readerScanNotes(root)
		tc.ok(err)
		var mainNote domain.Note
		for _, n := range ordinaryNotes(notes) {
			if n.Title == "Main Note" {
				mainNote = n
			}
		}
		rev := readerNoteRevision(mainNote)
		docPage := tc.proj(svc.ReaderDocument(ctx, ReaderDocumentRequest{VaultPath: root, Session: sess, ObjectID: mainNote.ID, Revision: rev, NodeProfile: "editor", CursorSecret: secret})).Data.(map[string]any)["document"].(ReaderDocumentPage)
		tc.want(docPage.Complete && docPage.Stats != nil && len(docPage.Outline) > 0, "doc=%#v", docPage)
		tc.fail("reader_request_invalid")(svc.ReaderDocument(ctx, ReaderDocumentRequest{VaultPath: root, Session: sess, ObjectID: mainNote.ID, NodeProfile: "bad", CursorSecret: secret}))
		rich := tc.proj(svc.ReaderRichDocument(ctx, ReaderDocumentRequest{VaultPath: root, Session: sess, ObjectID: mainNote.ID, Revision: rev, CursorSecret: secret})).Data.(ReaderRichDocumentPage)
		tc.want(rich.Document.ObjectID == mainNote.ID, "rich mismatch")
		comp := tc.proj(svc.ReaderComposedDocument(ctx, ReaderDocumentRequest{VaultPath: root, Session: sess, ObjectID: mainNote.ID, Revision: rev, CursorSecret: secret})).Data.(ReaderComposedDocumentPage)
		tc.want(len(comp.Embeds) > 0 && len(comp.Origins) > 0, "embeds=%d origins=%d", len(comp.Embeds), len(comp.Origins))
	})

	t.Run("links_asset_export_tags_graph_meta", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, secret := readerFixture(t)
		assetSrc := filepath.Join(t.TempDir(), "pic.txt")
		writeFile(t, assetSrc, "hello asset")
		added := tc.proj(svc.AssetAdd(ctx, AssetRequest{VaultPath: root, Source: assetSrc}))
		assetID, assetPath := added.Facts["asset_id"], trimmedOr(added.Facts["asset_path"], "assets/pic.txt")
		created := tc.proj(svc.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Asset Host", Body: "See ![" + assetPath + "](../../" + assetPath + ") and [[Target Note]]", Dir: "alpha", Tags: []string{"work/asset"}}))
		tc.ok(refreshIndex(root))
		notes, _ := readerScanNotes(root)
		host, ok := findNoteByObjectID(ordinaryNotes(notes), created.Facts["note_id"])
		tc.want(ok, "host not found")
		rev := readerNoteRevision(host)

		tc.want(len(tc.proj(svc.ReaderLinks(ctx, ReaderLinksRequest{VaultPath: root, Session: sess, ObjectID: host.ID, Revision: rev, Direction: "outgoing", Limit: 10, CursorSecret: secret})).Data.(map[string]any)["links"].(ReaderLinkPage).Items) > 0, "links empty")
		readRS := func(rs io.ReadSeeker) string {
			if c, ok := rs.(io.Closer); ok {
				defer func() { _ = c.Close() }()
			}
			b, _ := io.ReadAll(rs)
			return string(b)
		}
		_, ac, err := svc.ReaderAsset(ctx, ReaderAssetRequest{VaultPath: root, Session: sess, AssetRef: assetID, NoteID: host.ID, NoteRevision: rev})
		tc.want(err == nil && readRS(ac.ReadSeeker) == "hello asset", "asset err=%v", err)
		_, exp, err := svc.ReaderSourceExport(ctx, ReaderSourceExportRequest{VaultPath: root, Session: sess, ObjectID: host.ID, Revision: rev})
		tc.want(err == nil && strings.Contains(readRS(exp.ReadSeeker), "Target Note"), "export err=%v", err)
		tags, err := svc.ReaderTags(ctx, ReaderTagsRequest{VaultPath: root, Session: sess, Limit: 20, CursorSecret: secret})
		tc.want(err == nil && tags.TotalTags >= 2, "tags=%#v err=%v", tags, err)
		graph, err := svc.ReaderGraph(ctx, ReaderGraphRequest{VaultPath: root, Session: sess, Mode: "source", Limit: 20, CursorSecret: secret})
		tc.want(err == nil && graph.TotalNodes >= 2 && graph.TotalEdges >= 1, "graph=%#v err=%v", graph, err)
		metaP := tc.proj(svc.ReaderMeta(ctx, root, sess, host.ID, rev))
		tc.want(metaP.Data.(map[string]any)["meta"].(ReaderMeta).OutgoingCount >= 1, "meta=%#v", metaP.Data)
	})

	t.Run("reader_daily_and_daily_document", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, secret := readerFixture(t)
		date := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		missing, err := svc.ReaderDaily(ctx, ReaderDailyRequest{VaultPath: root, Session: sess, Date: date, Timezone: "UTC"})
		tc.want(err == nil && missing.Status == "missing", "missing=%#v err=%v", missing, err)
		wSess := ReaderSessionInfo{SessionID: sess.SessionID, BindingID: sess.BindingID, Scopes: append(append([]string(nil), sess.Scopes...), WriterScopeEditor)}
		dReq := WriterDailyRequest{VaultPath: root, Session: wSess, OperationID: "op-daily-rd-1", Date: date, Timezone: "UTC", PreviewSecret: secret}
		prop, err := svc.WriterDailyPropose(ctx, dReq)
		tc.ok(err)
		_, err = svc.WriterDailyApply(ctx, dReq, prop, "reviewed_proposal")
		tc.ok(err)
		found, err := svc.ReaderDaily(ctx, ReaderDailyRequest{VaultPath: root, Session: sess, Date: date, Timezone: "UTC"})
		tc.want(err == nil && found.Status == "found" && found.Note != nil, "found=%#v err=%v", found, err)
		dp := tc.proj(svc.ReaderDailyDocument(ctx, ReaderDailyDocumentRequest{Document: ReaderDocumentRequest{VaultPath: root, Session: sess, ObjectID: found.Note.ObjectID, Revision: found.Note.Revision, CursorSecret: secret}, Date: date, Timezone: "UTC"}))
		tc.want(dp.Command == "reader.daily.document", "cmd=%s", dp.Command)
	})
}

func TestWriterCoreEditorDailyAndTags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("capture_propose_apply_and_organize", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, _, note := writerFixture(t)
		access := WriterOperationAccess(sess.SessionID, sess.BindingID, sess.Scopes)
		tc.fail("title_invalid")(svc.WriterCapture(ctx, WriterCaptureRequest{VaultPath: root, Title: "bad\ntitle"}, access))
		tc.fail("body_invalid")(svc.WriterCapture(ctx, WriterCaptureRequest{VaultPath: root, Title: "ok", Body: "a\x00b"}, access))
		tc.fail("operation_identity_required")(svc.WriterCapture(ctx, WriterCaptureRequest{VaultPath: root, Title: "ok", Body: "hi"}, access))
		access.OperationID, access.IdempotencyKey = "op-cap-1", "op-cap-1"
		tc.want(tc.proj(svc.WriterCapture(ctx, WriterCaptureRequest{VaultPath: root, Title: "Captured", Body: "captured body", Tags: []string{"inbox"}}, access)).Command == "writer.capture", "capture cmd")

		ch := CollaborationChange{OperationID: "op-prop-1", Action: "replace", NoteRef: note.Path, ExpectedRevision: readerNoteRevision(note), Body: "Updated via proposal"}
		prop, err := svc.WriterPropose(ctx, root, ch)
		tc.ok(err)
		view, err := svc.WriterApply(ctx, root, ch, prop.Digest, "reviewed_proposal", access)
		tc.want(err == nil && view.Status == operation.StatusSucceeded, "apply=%#v err=%v", view, err)
		tc.fail("organize_selection_invalid")(svc.WriterOrganizePlan(ctx, root, []string{" "}))
		if planID := tc.proj(svc.WriterOrganizePlan(ctx, root, nil)).Facts["plan_id"]; planID != "" {
			tc.proj(svc.WriterOrganizeApply(ctx, root, planID, "", false))
			tc.fail("organize_plan_not_planned")(svc.WriterOrganizeApply(ctx, root, planID, "", false))
		}
	})

	t.Run("editor_source_edit_replay_conflict_and_guards", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, secret, note := writerFixture(t)
		srcReq := WriterEditorSourceRequest{VaultPath: root, ObjectID: note.ID, Revision: readerNoteRevision(note), Session: sess}
		src, err := svc.WriterEditorSource(ctx, srcReq)
		tc.want(err == nil && src.Editable && strings.TrimSpace(src.Body) == "Initial body", "src=%#v err=%v", src, err)
		prop, err := svc.WriterEditorEditPropose(ctx, WriterEditorEditRequest{Source: srcReq, IdempotencyKey: "op-ed-1", Body: "Edited body", PreviewSecret: secret})
		tc.ok(err)
		_, err = svc.WriterEditorEditApply(ctx, srcReq, secret, prop, "invalid")
		tc.want(domain.ErrorCode(err) == "authorization_required", "err=%v", err)
		tampered := prop
		tampered.After = "Tampered"
		_, err = svc.WriterEditorEditApply(ctx, srcReq, secret, tampered, "reviewed_proposal")
		tc.want(domain.ErrorCode(err) == "preview_mismatch", "err=%v", err)

		view, err := svc.WriterEditorEditApply(ctx, srcReq, secret, prop, "reviewed_proposal")
		tc.want(err == nil && view.Status == operation.StatusSucceeded, "view=%#v err=%v", view, err)
		replay, err := svc.WriterEditorEditApply(ctx, srcReq, secret, prop, "reviewed_proposal")
		tc.want(err == nil && replay.OperationID == view.OperationID && replay.RevisionAfter == view.RevisionAfter, "replay=%#v err=%v", replay, err)
		_, err = svc.WriterEditorSource(ctx, srcReq)
		var conflict *WriterRevisionConflict
		tc.want(errors.As(err, &conflict) && conflict.CurrentRevision == view.RevisionAfter, "conflict=%v", err)
	})

	t.Run("daily_create_edit_and_tags", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		svc, root, sess, secret, note := writerFixture(t)
		dReq := WriterDailyRequest{VaultPath: root, Session: sess, OperationID: "op-daily-1", Date: "2026-06-15", Timezone: "UTC", PreviewSecret: secret}
		prop, err := svc.WriterDailyPropose(ctx, dReq)
		tc.ok(err)
		view, err := svc.WriterDailyApply(ctx, dReq, prop, "explicit_instruction")
		tc.want(err == nil && view.Status == operation.StatusSucceeded, "daily apply=%#v err=%v", view, err)
		r, err := svc.WriterDailyApply(ctx, dReq, prop, "explicit_instruction")
		tc.want(err == nil && r.OperationID == view.OperationID, "replay=%#v err=%v", r, err)
		dReq2 := dReq
		dReq2.OperationID = "op-daily-2"
		_, err = svc.WriterDailyPropose(ctx, dReq2)
		tc.want(domain.ErrorCode(err) == "daily_exists", "err=%v", err)
		day, err := svc.ReaderDaily(ctx, ReaderDailyRequest{VaultPath: root, Session: sess, Date: dReq.Date, Timezone: dReq.Timezone})
		tc.want(err == nil && day.Note != nil, "day=%#v err=%v", day, err)
		ds, err := svc.WriterDailyEditorSource(ctx, WriterDailyEditorSourceRequest{Source: WriterEditorSourceRequest{VaultPath: root, Session: sess, ObjectID: day.Note.ObjectID, Revision: day.Note.Revision}, Date: dReq.Date, Timezone: dReq.Timezone})
		tc.want(err == nil && ds.Editable, "ds=%#v err=%v", ds, err)
		eReq := dReq
		eReq.OperationID = "op-daily-edit-1"
		eProp, err := svc.WriterDailyEditPropose(ctx, WriterDailyEditRequest{Daily: eReq, ObjectID: day.Note.ObjectID, Revision: day.Note.Revision, Body: "Updated daily content"})
		tc.ok(err)
		eView, err := svc.WriterDailyEditApply(ctx, eReq, eProp, "reviewed_proposal")
		tc.want(err == nil && eView.Status == operation.StatusSucceeded, "eView=%#v err=%v", eView, err)

		// Tags rename + lookup + delete
		wReq := WriterTagsRequest{VaultPath: root, Session: sess, OperationID: "op-tags-1", PreviewSecret: secret}
		beforeTree := tagPlanTree(t, root)
		plan, err := svc.WriterTagsPlan(ctx, WriterTagsPlanRequest{Writer: wReq, Operation: "rename", OldTag: "work/old", NewTag: "work/new", Targets: []WriterTagTarget{{ObjectID: note.ID, Revision: readerNoteRevision(note)}}})
		tc.want(err == nil && len(plan.Items) == 1 && strings.Contains(strings.Join(plan.Items[0].After, ","), "work/new") && len(tagPlanTree(t, root)) == len(beforeTree), "plan=%#v err=%v", plan, err)
		tView, err := svc.WriterTagsApply(ctx, wReq, plan, "reviewed_proposal")
		tc.want(err == nil && tView.Status == operation.StatusSucceeded, "tView=%#v err=%v", tView, err)
		looked, err := svc.WriterTagsLookup(ctx, WriterTagsLookupRequest{VaultPath: root, Session: sess, OperationID: "op-tags-1"})
		tc.want(err == nil && looked.OperationID == tView.OperationID && looked.Status == operation.StatusSucceeded, "looked=%#v err=%v", looked, err)
		notes, _ := readerScanNotes(root)
		updated, _ := findNoteByObjectID(ordinaryNotes(notes), note.ID)
		wReq2 := WriterTagsRequest{VaultPath: root, Session: sess, OperationID: "op-tags-2", PreviewSecret: secret}
		delPlan, err := svc.WriterTagsPlan(ctx, WriterTagsPlanRequest{Writer: wReq2, Operation: "delete", OldTag: "work/new", Targets: []WriterTagTarget{{ObjectID: updated.ID, Revision: readerNoteRevision(updated)}}})
		tc.want(err == nil && len(delPlan.Items) == 1, "delPlan=%#v err=%v", delPlan, err)
		dv, err := svc.WriterTagsApply(ctx, wReq2, delPlan, "explicit_instruction")
		tc.want(err == nil && dv.Status == operation.StatusSucceeded, "dv=%#v err=%v", dv, err)
	})
}

func TestRenderNoteAndReferenceMatrix(t *testing.T) {
	// Sequential: subtests call global sqlitedsn.CloseAll() to assert zero vault writes.
	ctx := context.Background()

	t.Run("fences_refs_badge_and_readonly", func(t *testing.T) {
		tc := newTC(t)
		s, root, _ := noteProposalFixture(t)
		tc.proj(s.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Target", Body: "Linked note", Dir: "index"}))
		tc.proj(s.SaveDatabaseView(ctx, ViewRequest{VaultPath: root, Name: "active", Query: "SELECT title FROM notes", Language: "sql", Display: "table"}))
		body := "# Main\n\n[[Target]] [[Missing]] [External](drivebridge://file/opaque-id) [Unknown](custom://literal)\n\n```pinax-database-view active\n```\n\n```pinax-graph hops=2\n```\n\n```pinax-board missing\n```\n\n```pinax-timeline\n```\n"
		id := tc.proj(s.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Main", Body: body, Dir: "index"})).Facts["note_id"]
		sqlitedsn.CloseAll()
		before := tagPlanTree(t, root)
		v := tc.proj(s.RenderNote(ctx, RenderNoteRequest{VaultPath: root, NoteRef: id, Display: "body"})).Data.(noterender.View)
		tc.want(v.Badge.ObjectID == id && v.Badge.Revision != "" && v.Badge.Version != 0, "badge=%#v", v.Badge)
		b, _ := json.Marshal(v)
		tc.has(string(b), "external_ref", "custom://literal", "broken", "pinax-database-view", "hops", "fence_failed", "board_not_found", "pinax-timeline")
		tc.lacks(string(b), root, "notes/index/")
		sqlitedsn.CloseAll()
		tc.want(reflect.DeepEqual(before, tagPlanTree(t, root)), "render mutated vault")
	})

	t.Run("floating_stale_historical_and_invalid_refs", func(t *testing.T) {
		tc := newTC(t)
		s, root, _ := noteProposalFixture(t)
		id := tc.proj(s.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "History", Body: "old revision body", Dir: "index"})).Facts["note_id"]
		orig := tc.proj(s.NoteReference(ctx, NoteRefRequest{VaultPath: root, NoteRef: id, Floating: true})).Data.(NoteRefResult)
		tc.proj(s.VersionSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: "History"}))
		note, _, _ := s.CollaborationRead(ctx, root, id, "read", CollaborationPolicy{AllowBody: true})
		np := filepath.Join(root, note.Path)
		writeFile(t, np, strings.ReplaceAll(readFile(t, np), "old revision body", "new revision body"))
		tc.want(tc.proj(s.NoteReference(ctx, NoteRefRequest{VaultPath: root, NoteRef: orig.Ref.URI, ResolvedRevision: orig.ResolvedRevision})).Data.(NoteRefResult).Stale, "expected stale")
		b, _ := json.Marshal(tc.proj(s.RenderNote(ctx, RenderNoteRequest{VaultPath: root, NoteRef: noterender.NoteURI(id, orig.ResolvedRevision), Display: "body"})).Data)
		tc.has(string(b), "old revision body")
		tc.lacks(string(b), "new revision body")
		tc.check("reference_status", "unresolved")(s.NoteReference(ctx, NoteRefRequest{VaultPath: root, NoteRef: noterender.NoteURI(id, "sha256:"+strings.Repeat("0", 64))}))
		for _, bad := range []string{"pinax://note/../outside", "pinax://note/token-id", "pinax://note/abc?v=wrong", "pinax://note/abc?x=y"} {
			_, err := s.NoteReference(ctx, NoteRefRequest{VaultPath: root, NoteRef: bad})
			tc.want(err != nil, "unsafe ref accepted: %s", bad)
		}
	})

	t.Run("disambiguation_display_render_runs_and_browse", func(t *testing.T) {
		tc := newTC(t)
		s, root, _ := noteProposalFixture(t)
		for _, dir := range []string{"index", "other"} {
			tc.proj(s.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Same", Body: strings.Repeat("paragraph ", 40), Dir: dir}))
		}
		tc.check("reference_status", "ambiguous")(s.NoteReference(ctx, NoteRefRequest{VaultPath: root, NoteRef: "Same"}))
		id := tc.check("reference_status", "resolved")(s.NoteReference(ctx, NoteRefRequest{VaultPath: root, NoteRef: "Same", Pick: 1})).Data.(NoteRefResult).Ref.ObjectID
		card := tc.check("display", "card")(s.RenderNote(ctx, RenderNoteRequest{VaultPath: root, NoteRef: id}))
		b, _ := json.Marshal(card.Data)
		tc.lacks(string(b), "paragraph paragraph")
		tc.fail("display_invalid")(s.RenderNote(ctx, RenderNoteRequest{VaultPath: root, NoteRef: id, Display: "invalid"}))

		_, err := saveTemplateRenderRun(root, TemplateRequest{Name: "daily", SaveRun: "r1", Title: "T1", Vars: map[string]string{"api_token": "sec"}}, "body1")
		tc.ok(err)
		_, err = saveTemplateRenderRun(root, TemplateRequest{Name: "daily", SaveRun: "r2", Title: "T2"}, "body2")
		tc.ok(err)
		tc.check("delete_candidates", "1")(s.PruneTemplateRuns(ctx, RenderRunRequest{VaultPath: root, Template: "daily", Keep: 1, Yes: true}))
		tc.check("scopes", "1")(s.RepairTemplateRuns(ctx, RenderRunRequest{VaultPath: root}))
		tc.check("writes", "false", "lazy_index", "off")(s.Browse(ctx, BrowseRequest{VaultPath: root, LazyIndex: "off"}))
		tc.fail("browse_path_not_found")(s.Browse(ctx, BrowseRequest{VaultPath: root, Path: "no-such-dir"}))
	})
}
