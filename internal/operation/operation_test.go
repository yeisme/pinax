package operation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testReq(t *testing.T, opID, key string, payload any) CreateRequest {
	t.Helper()
	d, err := CanonicalDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	return CreateRequest{OperationID: opID, IdempotencyKey: key, CapabilityID: "inbox.capture", BindingID: "http.inbox.capture", PrincipalDigest: IdentityDigest("p1"), ScopeDigest: IdentityDigest("v1"), RequestDigest: d}
}

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, root
}

func TestDigestsAndStateTransitions(t *testing.T) {
	t.Parallel()
	l, _ := CanonicalDigest(map[string]any{"t": "C", "n": map[string]any{"b": 2, "a": 1}, "x": []any{"1", "2"}})
	r, _ := CanonicalDigest(map[string]any{"x": []any{"1", "2"}, "n": map[string]any{"a": 1, "b": 2}, "t": "C"})
	c, _ := CanonicalDigest(map[string]any{"t": "D"})
	if l != r || !digestPattern.MatchString(l) || c == l || IdentityDigest("ab", "c") == IdentityDigest("a", "bc") {
		t.Fatalf("digest mismatch l=%q r=%q c=%q", l, r, c)
	}
	for _, s := range []Status{StatusAccepted, StatusApplying, StatusSucceeded, StatusFailed, StatusReconcileRequired} {
		if !StatusKnown(s) {
			t.Fatalf("unknown %q", s)
		}
	}
	if StatusKnown("x") || StatusTerminal(StatusReconcileRequired) || !StatusTerminal(StatusSucceeded) || !StatusTerminal(StatusFailed) {
		t.Fatal("status classification failed")
	}
	for _, tc := range []struct {
		f, to   Status
		r, s, w bool
	}{
		{StatusAccepted, StatusApplying, false, false, true}, {StatusAccepted, StatusSucceeded, false, false, false},
		{StatusApplying, StatusSucceeded, false, false, true}, {StatusApplying, StatusFailed, false, false, true},
		{StatusApplying, StatusReconcileRequired, false, false, true}, {StatusReconcileRequired, StatusSucceeded, false, false, true},
		{StatusFailed, StatusApplying, false, false, false}, {StatusFailed, StatusApplying, true, false, false},
		{StatusFailed, StatusApplying, true, true, true}, {StatusSucceeded, StatusApplying, false, false, false},
	} {
		if CanTransition(tc.f, tc.to, tc.r, tc.s) != tc.w {
			t.Fatalf("CanTransition %+v", tc)
		}
	}
}

func TestRepositoryPersistenceReplayConflictsAndReconcile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, root := openTestStore(t)
	if !s.db.Migrator().HasTable(&OperationRow{}) || !s.db.Migrator().HasTable(&IdempotencyRow{}) {
		t.Fatal("missing tables")
	}
	req := testReq(t, "op-1", "idem-1", map[string]any{"title": "Capture"})
	if _, found, err := s.FindReplay(ctx, req); err != nil || found {
		t.Fatalf("unexpected replay %v %v", found, err)
	}
	if cr, err := s.CreateAccepted(ctx, req); err != nil || cr.Replay || cr.Operation.Status != StatusAccepted {
		t.Fatalf("create=%#v %v", cr, err)
	}
	if rp, err := s.CreateAccepted(ctx, req); err != nil || !rp.Replay {
		t.Fatalf("replay=%#v %v", rp, err)
	}
	if got, found, err := s.FindReplay(ctx, req); err != nil || !found || !got.Replay {
		t.Fatalf("find replay=%#v %v %v", got, found, err)
	}
	for _, mut := range []func(*CreateRequest){
		func(r *CreateRequest) { r.OperationID = "op-2" }, func(r *CreateRequest) { r.BindingID = "rpc" },
		func(r *CreateRequest) { r.CapabilityID = "other" }, func(r *CreateRequest) { r.RequestDigest = IdentityDigest("d") },
	} {
		c := req
		mut(&c)
		if _, err := s.CreateAccepted(ctx, c); !IsCode(err, CodeIdempotencyConflict) {
			t.Fatalf("conflict err=%v", err)
		}
	}
	if _, err := s.GetAuthorized(ctx, req.OperationID, IdentityDigest("other"), req.ScopeDigest); !IsCode(err, CodeNotFound) {
		t.Fatalf("scope leak %v", err)
	}
	if info, err := os.Stat(filepath.Join(root, ".pinax", "api", "operations.sqlite")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%v %v", info, err)
	}
	bad := t.TempDir()
	_ = os.WriteFile(filepath.Join(bad, ".pinax"), []byte("x"), 0o600)
	if st, err := Open(bad); st != nil || !IsCode(err, CodeStoreUnavailable) {
		t.Fatalf("bad open %v %v", st, err)
	}
	reqT := testReq(t, "op-t1", "idem-t1", map[string]any{"t": "T"})
	reqT.RevisionBefore = "/abs/path"
	if _, err := s.CreateAccepted(ctx, reqT); !IsCode(err, CodePayloadInvalid) {
		t.Fatalf("abs rev err=%v", err)
	}
	reqT.RevisionBefore = ""
	_, _ = s.CreateAccepted(ctx, reqT)
	if _, err := s.CompleteSucceeded(ctx, reqT.OperationID, Outcome{}); !IsCode(err, CodeIllegalTransition) {
		t.Fatalf("skip err=%v", err)
	}
	_, _ = s.StartApplying(ctx, reqT.OperationID)
	if _, err := s.CompleteSucceeded(ctx, reqT.OperationID, Outcome{Result: json.RawMessage(`{"v":"` + strings.Repeat("x", MaxResultBytes) + `"}`)}); !IsCode(err, CodePayloadTooLarge) {
		t.Fatalf("too large err=%v", err)
	}
	if _, err := s.CompleteFailed(ctx, reqT.OperationID, Outcome{ErrorMessage: `at C:\Users\v`}); !IsCode(err, CodePayloadInvalid) {
		t.Fatalf("unsafe err=%v", err)
	}
	_, _ = s.CompleteFailed(ctx, reqT.OperationID, Outcome{ErrorCode: "conflict", Retryable: true, ReplaySafe: true})
	if cl, err := s.CreateAccepted(ctx, reqT); err != nil || !cl.Replay || !cl.RetryClaimed || cl.Operation.Status != StatusApplying {
		t.Fatalf("claim=%#v %v", cl, err)
	}
	if done, err := s.CompleteSucceeded(ctx, reqT.OperationID, Outcome{Result: json.RawMessage(`{"ok":true}`), ResourceRef: "pinax://note/n1"}); err != nil || done.Status != StatusSucceeded {
		t.Fatalf("done=%#v %v", done, err)
	}
	if _, err := s.RetryApplying(ctx, reqT.OperationID); !IsCode(err, CodeIllegalTransition) {
		t.Fatalf("retry terminal err=%v", err)
	}
}

func TestReconcilePolicyAndRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := openTestStore(t)
	req := testReq(t, "op-r1", "idem-r1", map[string]any{"r": 1})
	_, _ = s.CreateAccepted(ctx, req)
	app, _ := s.StartApplying(ctx, req.OperationID)
	if _, err := DecideReconcile(app, ReconcileEvidence{Applied: true, NotApplied: true, ProofRef: "p"}); !IsCode(err, CodeEvidenceConflict) {
		t.Fatalf("conflict err=%v", err)
	}
	d1, _ := DecideReconcile(app, ReconcileEvidence{Applied: true})
	amb, err := s.ApplyReconcileDecision(ctx, req.OperationID, d1)
	if err != nil || amb.Status != StatusReconcileRequired || amb.ReconcileCount != 1 {
		t.Fatalf("amb=%#v %v", amb, err)
	}
	d2, _ := DecideReconcile(amb, ReconcileEvidence{Applied: true, ReceiptRef: "r.json", ResourceRef: "pinax://note/1", Result: json.RawMessage(`{"ok":true}`)})
	if done, err := s.ApplyReconcileDecision(ctx, req.OperationID, d2); err != nil || done.Status != StatusSucceeded || ViewFromRow(done).Error != nil {
		t.Fatalf("reconciled=%#v %v", done, err)
	}
}

func TestConcurrentReplayAndMultiPoolAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s1, root := openTestStore(t)
	s2, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	req := testReq(t, "op-c1", "idem-c1", map[string]any{"c": 1})
	var wg sync.WaitGroup
	var mu sync.Mutex
	nonReplay := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := s1.CreateAccepted(ctx, req); err != nil {
				t.Errorf("create: %v", err)
			} else if !res.Replay {
				mu.Lock()
				nonReplay++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if nonReplay != 1 {
		t.Fatalf("nonReplay=%d", nonReplay)
	}
	for i := range 15 {
		id := fmt.Sprintf("%04d", i)
		r, err := s2.CreateAccepted(ctx, testReq(t, "op-m-"+id, "k-m-"+id, map[string]int{"i": i}))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s2.StartApplying(ctx, r.Operation.OperationID)
		_, _ = s2.CompleteSucceeded(ctx, r.Operation.OperationID, Outcome{})
		if _, err := s1.Get(ctx, r.Operation.OperationID); err != nil {
			t.Fatal(err)
		}
	}
}
