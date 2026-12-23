package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/app"
)

var writerTestFiles = map[string]string{
	"Alpha.md":      "---\nschema_version: pinax.note.v1\nnote_id: 01982d84-2b48-7000-8000-0000000000aa\ntitle: Alpha\nkind: reference\n---\n\nAlpha links [[Beta]]. #topic\n",
	"notes/beta.md": "---\nschema_version: pinax.note.v1\nnote_id: 01982d84-2b48-7000-8000-0000000000bb\ntitle: Beta\nkind: reference\n---\n\nBeta body.\n",
}

func TestWriterCaptureEditAndSourceHTTP(t *testing.T) {
	t.Parallel()
	srv, bearer, _, sessions := newSessionServer(t, true, writerTestFiles, app.ReaderScopeMetadata, app.ReaderScopeBody, app.WriterScopeCapture, app.WriterScopeEditor)
	h := srv.Handler()

	// 1. Writer capture: create, idempotent replay, no-store, strict wire validation.
	capBody := `{"title":"Captured","body":"hello","tags":["t1"],"slug":"cap-1","dir":"inbox"}`
	r1 := doHTTP(t, h, "POST", "/v1/writer/capture", bearer, capBody, [2]string{"X-Pinax-Operation-ID", "op-wcap-1"}, [2]string{"Idempotency-Key", "key-wcap-1"})
	if r1.Code != 200 || !strings.Contains(r1.Body.String(), `"status":"succeeded"`) || !strings.Contains(r1.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("capture=%d %s", r1.Code, r1.Body.String())
	}
	r2 := doHTTP(t, h, "POST", "/v1/writer/capture", bearer, capBody, [2]string{"X-Pinax-Operation-ID", "op-wcap-1"}, [2]string{"Idempotency-Key", "key-wcap-1"})
	if r2.Code != 200 || !strings.Contains(r2.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("capture replay=%d %s", r2.Code, r2.Body.String())
	}
	if bad := doHTTP(t, h, "POST", "/v1/writer/capture", bearer, `{"title":"X","unknown_field":true}`, [2]string{"X-Pinax-Operation-ID", "op-bad"}, [2]string{"Idempotency-Key", "key-bad"}); bad.Code != 400 {
		t.Fatalf("strict json capture=%d want 400", bad.Code)
	}

	// 2. Editor source -> Propose -> Apply -> Revision conflict.
	notesEnv := decodeJSONMap(t, doHTTP(t, h, "GET", "/v1/reader/notes", bearer, "").Body.Bytes())
	var alphaID, alphaRev string
	for _, raw := range notesEnv["data"].(map[string]any)["notes"].(map[string]any)["items"].([]any) {
		it := raw.(map[string]any)
		if it["title"] == "Alpha" {
			alphaID, alphaRev = it["object_id"].(string), it["revision"].(string)
		}
	}
	srcR := doHTTP(t, h, "GET", "/v1/writer/notes/"+alphaID+"/editor-source?revision="+alphaRev, bearer, "")
	if srcR.Code != 200 || !strings.Contains(srcR.Body.String(), `"editable":true`) {
		t.Fatalf("editor-source=%d %s", srcR.Code, srcR.Body.String())
	}
	propR := doHTTP(t, h, "POST", "/v1/writer/proposals", bearer, `{"change":{"action":"append","operation_id":"op-edit-1","note_ref":"Alpha.md","expected_revision":"`+alphaRev+`","body":"\nAppended."}}`)
	if propR.Code != 200 {
		t.Fatalf("propose=%d %s", propR.Code, propR.Body.String())
	}
	propData := decodeJSONMap(t, propR.Body.Bytes())["data"].(map[string]any)
	applyReq, _ := json.Marshal(map[string]any{"change": propData["change"], "preview_digest": propData["preview_digest"], "authorization": "reviewed_proposal"})
	appR := doHTTP(t, h, "POST", "/v1/writer/proposals:apply", bearer, string(applyReq))
	if appR.Code != 200 || !strings.Contains(appR.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("apply=%d %s", appR.Code, appR.Body.String())
	}
	// Stale revision conflict on second proposal with old revision.
	stalePropR := doHTTP(t, h, "POST", "/v1/writer/proposals", bearer, `{"change":{"action":"append","operation_id":"op-edit-stale","note_ref":"Alpha.md","expected_revision":"`+alphaRev+`","body":"\nStale."}}`)
	if stalePropR.Code != 409 && !strings.Contains(stalePropR.Body.String(), "revision_conflict") {
		t.Fatalf("stale propose=%d %s", stalePropR.Code, stalePropR.Body.String())
	}

	// Revocation blocks editor source.
	sessions.Revoke("sess-test")
	if r := doHTTP(t, h, "GET", "/v1/writer/notes/"+alphaID+"/editor-source?revision="+alphaRev, bearer, ""); r.Code != 401 {
		t.Fatalf("revoked editor-source=%d want 401", r.Code)
	}
}

func TestWriterDailyOrganizeAndTagsHTTP(t *testing.T) {
	t.Parallel()
	srv, bearer, root, _ := newSessionServer(t, true, writerTestFiles, app.ReaderScopeMetadata, app.ReaderScopeBody, app.WriterScopeEditor, app.WriterScopeOrganizer)
	h := srv.Handler()

	// 1. Daily propose -> apply -> daily editor source -> daily edit propose -> apply.
	dpR := doHTTP(t, h, "POST", "/v1/writer/journals/daily:propose", bearer, `{"date":"2026-08-20","timezone":"UTC","operation_id":"op-daily-1"}`)
	if dpR.Code != 200 {
		t.Fatalf("daily propose=%d %s", dpR.Code, dpR.Body.String())
	}
	dpData := decodeJSONMap(t, dpR.Body.Bytes())["data"].(map[string]any)
	daBody, _ := json.Marshal(map[string]any{"proposal": dpData, "authorization": "reviewed_proposal"})
	daR := doHTTP(t, h, "POST", "/v1/writer/journals/daily:apply", bearer, string(daBody))
	if daR.Code != 200 || !strings.Contains(daR.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("daily apply=%d %s", daR.Code, daR.Body.String())
	}
	daData := decodeJSONMap(t, daR.Body.Bytes())["data"].(map[string]any)
	dObjID, dRev := dpData["object_id"].(string), daData["revision_after"].(string)
	dsR := doHTTP(t, h, "GET", "/v1/writer/journals/daily/editor-source?date=2026-08-20&timezone=UTC&object_id="+dObjID+"&revision="+dRev, bearer, "")
	if dsR.Code != 200 {
		t.Fatalf("daily editor source=%d %s", dsR.Code, dsR.Body.String())
	}
	depR := doHTTP(t, h, "POST", "/v1/writer/journals/daily/edit:propose", bearer, `{"date":"2026-08-20","timezone":"UTC","object_id":"`+dObjID+`","revision":"`+dRev+`","operation_id":"op-daily-edit-1","body":"Updated daily."}`)
	if depR.Code != 200 {
		t.Fatalf("daily edit propose=%d %s", depR.Code, depR.Body.String())
	}
	depData := decodeJSONMap(t, depR.Body.Bytes())["data"].(map[string]any)
	deaBody, _ := json.Marshal(map[string]any{"proposal": depData, "authorization": "reviewed_proposal"})
	if deaR := doHTTP(t, h, "POST", "/v1/writer/journals/daily/edit:apply", bearer, string(deaBody)); deaR.Code != 200 || !strings.Contains(deaR.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("daily edit apply=%d %s", deaR.Code, deaR.Body.String())
	}

	// 2. Writer organize: scoped plan -> apply -> consumed plan cannot replay; corrupted plan rejected; scope gate.
	orgPlanR := doHTTP(t, h, "POST", "/v1/writer/organize/plan", bearer, `{"note_refs":["01982d84-2b48-7000-8000-0000000000aa"]}`)
	if orgPlanR.Code != 200 {
		t.Fatalf("organize plan=%d %s", orgPlanR.Code, orgPlanR.Body.String())
	}
	planID := decodeJSONMap(t, orgPlanR.Body.Bytes())["data"].(map[string]any)["plan_id"].(string)
	orgAppR := doHTTP(t, h, "POST", "/v1/writer/organize/apply", bearer, `{"plan_id":"`+planID+`"}`)
	if orgAppR.Code != 200 || !strings.Contains(orgAppR.Body.String(), `"snapshot_id"`) {
		t.Fatalf("organize apply=%d %s", orgAppR.Code, orgAppR.Body.String())
	}
	if replay := doHTTP(t, h, "POST", "/v1/writer/organize/apply", bearer, `{"plan_id":"`+planID+`"}`); replay.Code == 200 {
		t.Fatal("consumed organize plan replayed")
	}
	// Corrupted plan rejected.
	corruptPlanR := doHTTP(t, h, "POST", "/v1/writer/organize/plan", bearer, `{"note_refs":["01982d84-2b48-7000-8000-0000000000bb"]}`)
	corruptEnv := decodeJSONMap(t, corruptPlanR.Body.Bytes())
	corruptID := corruptEnv["data"].(map[string]any)["plan_id"].(string)
	savedPath := corruptEnv["facts"].(map[string]any)["saved_path"].(string)
	_ = os.WriteFile(filepath.Join(root, filepath.FromSlash(savedPath)), []byte("{corrupt"), 0o644)
	if r := doHTTP(t, h, "POST", "/v1/writer/organize/apply", bearer, `{"plan_id":"`+corruptID+`"}`); r.Code == 200 {
		t.Fatal("corrupted organize plan applied")
	}
	// Scope gate: reader-only session cannot organize.
	roSrv, roTok, _, _ := newSessionServer(t, true, writerTestFiles, app.ReaderScopeBody)
	if r := doHTTP(t, roSrv.Handler(), "POST", "/v1/writer/organize/plan", roTok, `{}`); r.Code != 403 {
		t.Fatalf("organize scope gate=%d want 403", r.Code)
	}

	// 3. Writer tags: seed tag -> plan -> apply -> lookup -> strict JSON rejection.
	seedProp := doHTTP(t, h, "POST", "/v1/writer/proposals", bearer, `{"change":{"action":"tags","operation_id":"op-seed-tags","note_ref":"notes/beta.md","tag_operation":"set","tags":["old","keep"]}}`)
	seedData := decodeJSONMap(t, seedProp.Body.Bytes())["data"].(map[string]any)
	seedAppBody, _ := json.Marshal(map[string]any{"change": seedData["change"], "preview_digest": seedData["preview_digest"], "authorization": "reviewed_proposal"})
	seedApp := doHTTP(t, h, "POST", "/v1/writer/proposals:apply", bearer, string(seedAppBody))
	betaRev := decodeJSONMap(t, seedApp.Body.Bytes())["data"].(map[string]any)["revision_after"].(string)

	tPlanR := doHTTP(t, h, "POST", "/v1/writer/tags:plan", bearer, `{"operation_id":"op-tags-1","operation":"rename","old_tag":"old","new_tag":"new/tag","targets":[{"object_id":"01982d84-2b48-7000-8000-0000000000bb","revision":"`+betaRev+`"}]}`)
	if tPlanR.Code != 200 {
		t.Fatalf("tags plan=%d %s", tPlanR.Code, tPlanR.Body.String())
	}
	tPlanData := decodeJSONMap(t, tPlanR.Body.Bytes())["data"].(map[string]any)
	tAppBody, _ := json.Marshal(map[string]any{"plan": tPlanData, "authorization": "reviewed_proposal"})
	if tAppR := doHTTP(t, h, "POST", "/v1/writer/tags:apply", bearer, string(tAppBody)); tAppR.Code != 200 || !strings.Contains(tAppR.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("tags apply=%d %s", tAppR.Code, tAppR.Body.String())
	}
	if tLookR := doHTTP(t, h, "POST", "/v1/writer/tags:lookup", bearer, `{"operation_id":"op-tags-1"}`); tLookR.Code != 200 || !strings.Contains(tLookR.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("tags lookup=%d %s", tLookR.Code, tLookR.Body.String())
	}
	if badTag := doHTTP(t, h, "POST", "/v1/writer/tags:lookup", bearer, `{"operation_id":"op-tags-1","extra":true}`); badTag.Code != 400 {
		t.Fatalf("strict json tags=%d want 400", badTag.Code)
	}
}
