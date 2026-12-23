package pinaxclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/app"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

var writerBaseNotes = map[string]string{
	"Alpha.md":      "---\nschema_version: pinax.note.v1\nnote_id: 01982d84-2b48-7000-8000-0000000000c1\ntitle: Alpha\nkind: reference\n---\n\nAlpha body zq-writer-client.\n",
	"notes/beta.md": "---\nschema_version: pinax.note.v1\nnote_id: 01982d84-2b48-7000-8000-0000000000c2\ntitle: Beta\nkind: reference\n---\n\nBeta body.\n",
}

func TestWriterCoreRecoveryAndAwaitApply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, bearer, _, _, _ := newRealVaultServer(t, true, writerBaseNotes, app.ReaderScopeBody, app.WriterScopeCapture, app.WriterScopeEditor, app.WriterScopeOrganizer)
	c := mustClient(t, Config{BaseURL: srv.URL, Token: bearer})

	id, err := NewWriterOperationIdentity("wclient-op-1", "wclient-key-1")
	must(t, err)
	capRec, err := c.WriterCapture(ctx, WriterCaptureRequest{Title: "阅读捕获", Body: "body", Tags: []string{"reading"}, Slug: "typed-capture", Dir: "inbox"}, id)
	if err != nil || capRec.SchemaVersion != WriterCaptureReceiptSchemaV1Alpha1 || capRec.Status != "succeeded" {
		t.Fatalf("capture=%#v err=%v", capRec, err)
	}
	preview, err := c.WriterPropose(ctx, WriterChange{Action: "append", OperationID: "wclient-edit-1", NoteRef: "Alpha.md", Body: "\nappended."})
	if err != nil || preview.PreviewDigest == "" {
		t.Fatalf("propose=%#v err=%v", preview, err)
	}
	apply, err := c.WriterApply(ctx, WriterApplyRequest{Change: preview.Change, PreviewDigest: preview.PreviewDigest, Authorization: "reviewed_proposal"})
	if err != nil || !apply.Terminal() || apply.RevisionAfter == "" {
		t.Fatalf("apply=%#v err=%v", apply, err)
	}
	plan, err := c.WriterOrganizePlan(ctx, []string{"01982d84-2b48-7000-8000-0000000000c1"})
	must(t, err)
	if org, err := c.WriterOrganizeApply(ctx, WriterOrganizeApplyRequest{PlanID: plan.PlanID}); err != nil || org.SnapshotID == "" {
		t.Fatalf("organize=%#v err=%v", org, err)
	}

	// Identity discipline & scope failure.
	if _, err := NewWriterOperationIdentity("", ""); err == nil {
		t.Fatal("empty identity accepted")
	}
	if _, err := c.WriterApply(ctx, WriterApplyRequest{Change: preview.Change, PreviewDigest: preview.PreviewDigest, Authorization: "host_approved"}); err == nil {
		t.Fatal("host_approved accepted")
	}
	roSrv, roTok, _, _, _ := newRealVaultServer(t, true, writerBaseNotes, app.ReaderScopeBody)
	_, err = mustClient(t, Config{BaseURL: roSrv.URL, Token: roTok}).WriterCapture(ctx, WriterCaptureRequest{Title: "x"}, id)
	assertClientErr(t, err, "insufficient_scope")

	// Same-identity recovery on 503 for capture & apply; no auto-retry on organize.
	var capHits, applyHits, orgHits atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/writer/capture":
			if capHits.Add(1) == 1 {
				w.WriteHeader(503)
				writeTestErrorProjection(t, w, "writer.capture", "operation_store_unavailable", "transient", "")
				return
			}
		case "/v1/writer/proposals:apply":
			if applyHits.Add(1) == 1 {
				w.WriteHeader(503)
				writeTestErrorProjection(t, w, "writer.apply", "operation_store_unavailable", "transient", "")
				return
			}
		case "/v1/writer/organize/apply":
			orgHits.Add(1)
			w.WriteHeader(503)
			writeTestErrorProjection(t, w, "writer.organize.apply", "operation_store_unavailable", "transient", "")
			return
		}
		srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer front.Close()
	fc := mustClient(t, Config{BaseURL: front.URL, Token: bearer})
	id2, _ := NewWriterOperationIdentity("wclient-rec-1", "wclient-rec-key-1")
	if rec, err := fc.WriterCapture(ctx, WriterCaptureRequest{Title: "rec"}, id2); err != nil || rec.Status != "succeeded" || capHits.Load() != 2 {
		t.Fatalf("capture recovery=%#v err=%v", rec, err)
	}
	prev2, err := fc.WriterPropose(ctx, WriterChange{Action: "append", OperationID: "wclient-rec-2", NoteRef: "notes/beta.md", Body: "\nrec2"})
	must(t, err)
	if rec, err := fc.WriterApply(ctx, WriterApplyRequest{Change: prev2.Change, PreviewDigest: prev2.PreviewDigest, Authorization: "explicit_instruction"}); err != nil || rec.Status != "succeeded" || applyHits.Load() != 2 {
		t.Fatalf("apply recovery=%#v err=%v", rec, err)
	}
	_, err = fc.WriterOrganizeApply(ctx, WriterOrganizeApplyRequest{PlanID: "plan-unknown-1"})
	if ce := assertClientErr(t, err, CodeMutationOutcomeUnknown); ce.OperationRef != "plan-unknown-1" || orgHits.Load() != 1 {
		t.Fatalf("organize err=%#v", ce)
	}

	// WriterAwaitApply polls until terminal and returns in-flight on budget exhaustion.
	var pollCalls atomic.Int32
	pollSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := "applying"
		if pollCalls.Add(1) >= 3 && r.Header.Get("X-Stuck") == "" {
			status = "succeeded"
		}
		writeTestProjection(t, w, "writer.apply", map[string]any{"schema_version": catalogschema.WriterApplyReceiptV1Alpha1, "operation_id": "wclient-await", "status": status, "replay_safe": true, "created_at": "2026-10-02T12:00:00Z", "updated_at": "2026-10-02T12:00:00Z", "accepted_at": "2026-10-02T12:00:00Z"})
	}))
	defer pollSrv.Close()
	aReq := WriterApplyRequest{Change: WriterChange{Action: "append", OperationID: "wclient-await", NoteRef: "Alpha.md", Body: "\nx"}, PreviewDigest: "sha256:" + strings.Repeat("ab", 32), Authorization: "explicit_instruction"}
	if rec, err := mustClient(t, Config{BaseURL: pollSrv.URL, Token: bearer}).WriterAwaitApply(ctx, aReq, 5, time.Millisecond); err != nil || !rec.Terminal() || pollCalls.Load() != 3 {
		t.Fatalf("await=%#v err=%v", rec, err)
	}
	stuckClient := mustClient(t, Config{BaseURL: pollSrv.URL, Token: bearer, HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("X-Stuck", "1")
		return http.DefaultTransport.RoundTrip(r)
	})}})
	if rec, err := stuckClient.WriterAwaitApply(ctx, aReq, 2, time.Millisecond); err == nil || rec.Terminal() {
		t.Fatalf("exhausted await=%#v err=%v", rec, err)
	}
}

func TestWriterEditorSourceDesktopDailyAndTags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, bearer, _, _, _ := newRealVaultServer(t, true, writerBaseNotes, app.ReaderScopeMetadata, app.ReaderScopeBody, app.WriterScopeEditor)
	direct := mustClient(t, Config{BaseURL: srv.URL, Token: bearer})

	notes, err := direct.ReaderNotes(ctx, ReaderPageQuery{})
	must(t, err)
	var alpha ReaderNoteCard
	for _, n := range notes.Items {
		if n.Title == "Alpha" {
			alpha = n
		}
	}
	if src, err := direct.WriterEditorSource(ctx, alpha.ObjectID, alpha.Revision); err != nil || !src.Editable {
		t.Fatalf("source=%#v err=%v", src, err)
	}

	// Desktop edit: lost commit response -> explicit replay -> stale revision conflict.
	eReq := WriterEditorEditRequest{ObjectID: alpha.ObjectID, ExpectedRevision: alpha.Revision, IdempotencyKey: "desktop-1", Body: "\n\t精确保留  \n"}
	prev, err := direct.WriterEditorEditPropose(ctx, eReq)
	must(t, err)
	eReq.IdempotencyKey, eReq.Body = "desktop-stale", "second"
	stale, err := direct.WriterEditorEditPropose(ctx, eReq)
	must(t, err)
	origin, _ := url.Parse(srv.URL)
	proxy := httputil.NewSingleHostReverseProxy(origin)
	var editHits atomic.Int32
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.Request.URL.Path == "/v1/writer/proposals:apply" && editHits.Add(1) == 1 && r.StatusCode == 200 {
			return errors.New("drop after commit")
		}
		return nil
	}
	fwd := httptest.NewServer(proxy)
	defer fwd.Close()
	fc := mustClient(t, Config{BaseURL: fwd.URL, Token: bearer})
	_, err = fc.WriterEditorEditApply(ctx, prev, "reviewed_proposal")
	assertClientErr(t, err, CodeMutationOutcomeUnknown)
	rec, err := fc.WriterEditorEditApply(ctx, prev, "reviewed_proposal")
	if err != nil || rec.Status != "succeeded" {
		t.Fatalf("desktop replay err=%v", err)
	}
	_, err = direct.WriterEditorEditApply(ctx, stale, "reviewed_proposal")
	assertClientErr(t, err, "revision_conflict")

	// Daily create, daily edit, and tags apply with dropped commit responses.
	var dCreateHits, dEditHits, tagHits atomic.Int32
	var origEdit WriterApplyReceipt
	var origTags WriterTagsReceipt
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/writer/journals/daily:apply":
			if dCreateHits.Add(1) == 1 {
				srv.Config.Handler.ServeHTTP(httptest.NewRecorder(), r)
				w.WriteHeader(503)
				return
			}
		case "/v1/writer/journals/daily/edit:apply":
			if dEditHits.Add(1) == 1 {
				rr := httptest.NewRecorder()
				srv.Config.Handler.ServeHTTP(rr, r)
				var env struct{ Data WriterApplyReceipt }
				_ = json.Unmarshal(rr.Body.Bytes(), &env)
				origEdit = env.Data
				w.WriteHeader(503)
				return
			}
		case "/v1/writer/tags:apply":
			tagHits.Add(1)
			rr := httptest.NewRecorder()
			srv.Config.Handler.ServeHTTP(rr, r)
			var env struct{ Data WriterTagsReceipt }
			_ = json.Unmarshal(rr.Body.Bytes(), &env)
			origTags = env.Data
			w.WriteHeader(503)
			return
		}
		srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer front.Close()
	c := mustClient(t, Config{BaseURL: front.URL, Token: bearer})

	dp, err := c.WriterDailyPropose(ctx, "2026-08-20", "UTC", "daily-op-1")
	must(t, err)
	_, err = c.WriterDailyApply(ctx, dp, "reviewed_proposal")
	assertClientErr(t, err, "")
	dr, err := c.WriterDailyApply(ctx, dp, "reviewed_proposal")
	if err != nil || dr.Status != "succeeded" {
		t.Fatalf("daily replay err=%v", err)
	}
	dSrc, err := c.WriterDailyEditorSource(ctx, dp.Date, dp.Timezone, dp.ObjectID, dr.RevisionAfter)
	must(t, err)
	deReq := WriterDailyEditRequest{Date: dp.Date, Timezone: dp.Timezone, ObjectID: dp.ObjectID, Revision: dSrc.Revision, OperationID: "daily-edit-1", Body: dSrc.Body + "\nUpdated.\r\n"}
	ep, err := c.WriterDailyEditPropose(ctx, deReq)
	must(t, err)
	_, err = c.WriterDailyEditApply(ctx, ep, "reviewed_proposal")
	assertClientErr(t, err, "")
	if er, err := c.WriterDailyEditApply(ctx, ep, "reviewed_proposal"); err != nil || !reflect.DeepEqual(er, origEdit) {
		t.Fatalf("daily edit replay err=%v", err)
	}
	if _, err := c.WriterDailyEditorSource(ctx, deReq.Date, deReq.Timezone, deReq.ObjectID, deReq.Revision); err == nil {
		t.Fatal("stale daily source accepted")
	}

	seed, err := direct.WriterPropose(ctx, WriterChange{Action: "tags", OperationID: "seed-tags", NoteRef: "notes/beta.md", TagOperation: "set", Tags: []string{"old", "keep"}})
	must(t, err)
	seeded, err := direct.WriterApply(ctx, WriterApplyRequest{Change: seed.Change, PreviewDigest: seed.PreviewDigest, Authorization: "reviewed_proposal"})
	must(t, err)
	tReq := WriterTagsPlanRequest{OperationID: "tags-op-1", Operation: "rename", OldTag: "old", NewTag: "new/path", Targets: []WriterTagTarget{{ObjectID: "01982d84-2b48-7000-8000-0000000000c2", Revision: seeded.RevisionAfter}}}
	tPlan, err := c.WriterTagsPlan(ctx, tReq)
	must(t, err)
	_, err = c.WriterTagsApply(ctx, tPlan, "reviewed_proposal")
	assertClientErr(t, err, "")
	if tRec, err := c.WriterTagsLookup(ctx, tReq.OperationID); err != nil || !reflect.DeepEqual(tRec, origTags) || tagHits.Load() != 1 {
		t.Fatalf("tags lookup err=%v", err)
	}

	// EditorSource invalid response & TagsLookup state validation.
	body := "\nbody\n"
	sum := sha256.Sum256([]byte(body))
	badSrc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "command": "writer.editor_source", "data": map[string]any{"schema_version": "future", "object_id": "n1", "revision": "sha256:" + strings.Repeat("a", 64), "body": body, "body_digest": "sha256:" + hex.EncodeToString(sum[:])}})
	}))
	defer badSrc.Close()
	if _, err := mustClient(t, Config{BaseURL: badSrc.URL, Token: "t"}).WriterEditorSource(ctx, "n1", "sha256:"+strings.Repeat("a", 64)); err == nil {
		t.Fatal("bad editor source accepted")
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, mode := range []string{"accepted", "bad-command", "bad-flag"} {
		rec := WriterTagsReceipt{WriterApplyReceipt: WriterApplyReceipt{SchemaVersion: catalogschema.WriterTagsReceiptV1Alpha1, OperationID: "tags-fx", CapabilityID: "writer.tags.apply", BindingID: "rest.writer.tags.apply", RequestDigest: digest, Status: "reconcile_required", ReconcileRequired: true, RequiredAction: "inspect_and_reconcile", Error: &WriterReceiptError{Code: "outcome_unknown", Message: "inspect"}, CreatedAt: "2026-10-06T00:00:00Z", UpdatedAt: "2026-10-06T00:00:01Z", AcceptedAt: "2026-10-06T00:00:00Z", ApplyingAt: "2026-10-06T00:00:00Z"}}
		cmd := "writer.tags.lookup"
		switch mode {
		case "accepted":
			rec.Status, rec.ApplyingAt, rec.ReconcileRequired, rec.RequiredAction, rec.Error = "accepted", "", false, "", nil
		case "bad-command":
			cmd = "writer.tags.apply"
		case "bad-flag":
			rec.ReconcileRequired = false
		}
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeTestProjection(t, w, cmd, rec) }))
		_, err := mustClient(t, Config{BaseURL: s.URL, Token: "t"}).WriterTagsLookup(ctx, "tags-fx")
		s.Close()
		if (err == nil) != !strings.HasPrefix(mode, "bad-") {
			t.Fatalf("tags lookup mode=%s err=%v", mode, err)
		}
	}
}
