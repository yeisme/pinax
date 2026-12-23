package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/pinax/internal/operation"
	"github.com/yeisme/pinax/internal/sqlitedsn"
	"github.com/yeisme/pinax/pkg/localsession"
)

func seedAppOperation(t *testing.T, ctx context.Context, root, operationID, principal, scope string) operation.CreateRequest {
	t.Helper()
	tc := newTC(t)
	digest, err := operation.CanonicalDigest(map[string]any{"title": "Operation fixture"})
	tc.ok(err)
	req := operation.CreateRequest{OperationID: operationID, IdempotencyKey: "idem-" + operationID, CapabilityID: "inbox.capture", BindingID: "rest.inbox.capture", PrincipalDigest: principal, ScopeDigest: scope, RequestDigest: digest}
	store, err := operation.Open(root)
	tc.ok(err)
	defer func() { _ = store.Close() }()
	_, err = store.CreateAccepted(ctx, req)
	tc.ok(err)
	_, err = store.StartApplying(ctx, req.OperationID)
	tc.ok(err)
	return req
}

func recoverySessionFixture(t *testing.T) (string, *RecoverySession, localsession.RecoveryLookupGrant, operation.OperationRow) {
	t.Helper()
	tc, root := newTC(t), t.TempDir()
	store, err := operation.Open(root)
	tc.ok(err)
	res, err := store.CreateAccepted(t.Context(), operation.CreateRequest{
		OperationID: "op-recover", IdempotencyKey: "idem-recover", CapabilityID: "writer.daily.edit",
		BindingID: "rest.writer.daily.edit", PrincipalDigest: operation.IdentityDigest("old-session"),
		ScopeDigest: operation.IdentityDigest("old-scope"), RequestDigest: operation.IdentityDigest("original-request"),
	})
	tc.ok(err)
	tc.ok(store.Close())
	s, err := NewRecoverySession(root, "new-session", strings.Repeat("n", 32), "binding-test")
	tc.ok(err)
	now := time.Date(2026, 10, 6, 16, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	c, row := s.LookupContext(), res.Operation
	g := localsession.RecoveryLookupGrant{
		SchemaVersion: localsession.RecoveryGrantVersion, SessionNonce: c.SessionNonce, BindingID: c.BindingID,
		VaultIdentityDigest: c.VaultIdentityDigest, OperationID: row.OperationID, CapabilityID: row.CapabilityID,
		OperationBindingID: row.BindingID, PrincipalDigest: row.PrincipalDigest, ScopeDigest: row.ScopeDigest,
		RequestDigest: row.RequestDigest, Action: "lookup",
		IssuedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano),
	}
	return root, s, g, row
}

func recoveryFrame(t *testing.T, g localsession.RecoveryLookupGrant) []byte {
	t.Helper()
	b, err := json.Marshal(g)
	newTC(t).ok(err)
	return b
}

func TestOperationShowReconcileReadonlyAndRecovery(t *testing.T) {
	t.Parallel()
	ctx, svc := context.Background(), NewService()

	t.Run("show_reconcile_missing_symlink_and_no_migrate", func(t *testing.T) {
		t.Parallel()
		tc, root := newTC(t), t.TempDir()
		principal, scope := operation.IdentityDigest("principal", "authorized"), operation.IdentityDigest("scope", "vault")
		req := seedAppOperation(t, ctx, root, "op-app-show-1", principal, scope)
		p := tc.check("operation_id", req.OperationID, "operation_status", "applying")(svc.OperationShow(ctx, OperationRequest{VaultPath: root, OperationID: req.OperationID, Access: OperationAccess{PrincipalDigest: principal, ScopeDigest: scope}}))
		enc, _ := json.Marshal(p)
		tc.lacks(string(enc), principal, scope, req.IdempotencyKey, root)
		tc.fail("operation_not_found")(svc.OperationShow(ctx, OperationRequest{VaultPath: root, OperationID: req.OperationID, Access: OperationAccess{PrincipalDigest: operation.IdentityDigest("principal", "other"), ScopeDigest: scope}}))

		rec := tc.check("operation_id", req.OperationID, "operation_status", "reconcile_required", "reconcile_required", "true")(svc.OperationReconcile(ctx, OperationRequest{VaultPath: root, OperationID: req.OperationID, Access: OperationAccess{OwnerLocal: true}}))
		tc.want(len(rec.Actions) == 1 && strings.Contains(rec.Actions[0].Command, req.OperationID), "actions=%#v", rec.Actions)

		emptyRoot := t.TempDir()
		tc.fail("operation_not_found")(svc.OperationShow(ctx, OperationRequest{VaultPath: emptyRoot, OperationID: "op-missing", Access: OperationAccess{OwnerLocal: true}}))
		tc.want(!fileExistsApp(filepath.Join(emptyRoot, ".pinax", "api", "operations.sqlite")), "missing lookup created ledger")

		// Symlink refusal
		symRoot, ext := t.TempDir(), t.TempDir()
		seed := seedAppOperation(t, ctx, ext, "op-readonly-link", operation.IdentityDigest("p"), operation.IdentityDigest("s"))
		tc.ok(os.MkdirAll(filepath.Join(symRoot, ".pinax/api"), 0o700))
		if os.Symlink(filepath.Join(ext, ".pinax/api/operations.sqlite"), filepath.Join(symRoot, ".pinax/api/operations.sqlite")) == nil {
			before := tagPlanTree(t, ext)
			tc.fail("operation_store_unavailable")(svc.OperationShow(ctx, OperationRequest{VaultPath: symRoot, OperationID: seed.OperationID, Access: OperationAccess{OwnerLocal: true}}))
			tc.want(reflect.DeepEqual(before, tagPlanTree(t, ext)), "foreign ledger changed")
		}

		// Read does not migrate existing ledger
		nmRoot := t.TempDir()
		seed2 := seedAppOperation(t, ctx, nmRoot, "op-readonly-schema", operation.IdentityDigest("p"), operation.IdentityDigest("s"))
		db, err := sqlitedsn.Open(filepath.Join(nmRoot, ".pinax/api/operations.sqlite"))
		tc.ok(err)
		tc.ok(db.Migrator().DropTable(&operation.IdempotencyRow{}))
		pool, err := db.DB()
		tc.ok(err)
		tc.ok(pool.Close())
		before := tagPlanTree(t, nmRoot)
		tc.check("operation_id", seed2.OperationID)(svc.OperationShow(ctx, OperationRequest{VaultPath: nmRoot, OperationID: seed2.OperationID, Access: OperationAccess{PrincipalDigest: seed2.PrincipalDigest, ScopeDigest: seed2.ScopeDigest}}))
		tc.want(reflect.DeepEqual(before, tagPlanTree(t, nmRoot)), "read modified ledger")
	})

	t.Run("recovery_session_isolation_fields_and_root_binding", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		root, s, g, row := recoverySessionFixture(t)
		before := tagPlanTree(t, root)
		_, err := s.Lookup(t.Context(), "new-session", g.OperationID)
		tc.want(err != nil, "unapproved lookup")
		tc.ok(s.AuthorizeLookup(recoveryFrame(t, g)))
		got, err := s.Lookup(t.Context(), "new-session", g.OperationID)
		tc.want(err == nil && reflect.DeepEqual(got, operation.ViewFromRow(row)), "lookup=%+v %v", got, err)
		for _, id := range []string{"old-session", "foreign-session", ""} {
			_, err = s.Lookup(t.Context(), id, g.OperationID)
			tc.want(err != nil, "foreign session allowed")
		}
		_, err = s.Lookup(t.Context(), "new-session", "other-op")
		tc.want(err != nil && s.AuthorizeLookup(recoveryFrame(t, g)) != nil, "grant widened/replaced")
		access := WriterOperationAccess("new-session", g.BindingID, []string{WriterScopeEditor})
		_, err = svc.OperationShow(t.Context(), OperationRequest{VaultPath: root, OperationID: g.OperationID, Access: access.Access})
		tc.want(err != nil && reflect.DeepEqual(before, tagPlanTree(t, root)), "legacy scope/mutation")
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = s.Lookup(cctx, "new-session", g.OperationID)
		tc.want(err == context.Canceled, "cancel ignored")
		expiry, _ := time.Parse(time.RFC3339Nano, g.ExpiresAt)
		s.now = func() time.Time { return expiry }
		_, err = s.Lookup(t.Context(), "new-session", g.OperationID)
		tc.want(err != nil, "expired allowed")
		s.now = func() time.Time { return expiry.Add(-time.Minute) }
		_, err = s.Lookup(t.Context(), "new-session", g.OperationID)
		tc.want(err != nil && s.AuthorizeLookup(recoveryFrame(t, g)) != nil && s.LookupContext() == (localsession.RecoveryLookupContext{}), "revived")
		var z RecoverySession
		_, err = z.Lookup(t.Context(), "", "op")
		tc.want(z.AuthorizeLookup([]byte("{}")) != nil && err != nil, "zero value")
		z.Revoke()

		for _, mut := range []func(*localsession.RecoveryLookupGrant){
			func(g *localsession.RecoveryLookupGrant) { g.PrincipalDigest = operation.IdentityDigest("other") },
			func(g *localsession.RecoveryLookupGrant) { g.ScopeDigest = operation.IdentityDigest("other") },
			func(g *localsession.RecoveryLookupGrant) { g.RequestDigest = operation.IdentityDigest("other") },
			func(g *localsession.RecoveryLookupGrant) {
				g.CapabilityID, g.OperationBindingID = "writer.apply", "rest.writer.apply"
			},
			func(g *localsession.RecoveryLookupGrant) { g.OperationID = "op-other" },
		} {
			r2, s2, g2, _ := recoverySessionFixture(t)
			b2 := tagPlanTree(t, r2)
			mut(&g2)
			tc.ok(s2.AuthorizeLookup(recoveryFrame(t, g2)))
			_, err := s2.Lookup(t.Context(), "new-session", g2.OperationID)
			tc.want(err != nil && reflect.DeepEqual(b2, tagPlanTree(t, r2)), "wrong row disclosed")
		}

		for _, kind := range []string{"root", "ledger", "directory"} {
			r3, s3, g3, _ := recoverySessionFixture(t)
			tc.ok(s3.AuthorizeLookup(recoveryFrame(t, g3)))
			target := map[string]string{"root": r3, "ledger": filepath.Join(r3, ".pinax/api/operations.sqlite"), "directory": filepath.Join(r3, ".pinax/api")}[kind]
			backup := target + "-old"
			tc.ok(os.Rename(target, backup))
			if kind == "ledger" {
				writeFile(t, target, readFile(t, backup))
			} else {
				_ = os.Mkdir(target, 0o700)
			}
			_, err := s3.Lookup(t.Context(), "new-session", g3.OperationID)
			tc.want(err != nil, "%s replace undetected", kind)
			_ = os.RemoveAll(target)
			_ = os.Rename(backup, target)
			_, err = s3.Lookup(t.Context(), "new-session", g3.OperationID)
			tc.want(err != nil, "%s restore revived", kind)
		}
		r4, s4, g4, _ := recoverySessionFixture(t)
		another, err := NewRecoverySession(r4, "new-session", g4.SessionNonce, g4.BindingID)
		tc.ok(err)
		another.now = s4.now
		tc.want(another.LookupContext().VaultIdentityDigest != g4.VaultIdentityDigest && another.AuthorizeLookup(recoveryFrame(t, g4)) != nil, "crossed observation")
		link := filepath.Join(t.TempDir(), "linked-vault")
		if os.Symlink(r4, link) == nil {
			_, err := NewRecoverySession(link, "new-session", g4.SessionNonce, g4.BindingID)
			tc.want(err != nil, "symlink followed")
		}
	})
}
