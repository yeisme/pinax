package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
	pinaxversion "github.com/yeisme/pinax/internal/version"
	"github.com/yeisme/pinax/internal/version/versiontest"
)

var collaborationTestPolicy = CollaborationPolicy{AllowBody: true, AllowWrite: true}

func collaborationFixture(t *testing.T) (*Service, string, string) {
	t.Helper()
	svc := NewService()
	root := newTestVault(t, svc)
	p := newTC(t).proj(svc.CreateNote(context.Background(), CreateNoteRequest{VaultPath: root, Title: "Example", Body: "# Original\n\nText to preserve.\n", Dir: "index"}))
	return svc, root, p.Facts["path"]
}

func TestCollaborationWorkflowGuardsAndTagPatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("workflow_replay_and_recovery", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		s, root, path := collaborationFixture(t)
		for _, ch := range []CollaborationChange{
			{Action: "append", NoteRef: path, Body: "\nAppended once.\n"},
			{Action: "replace", NoteRef: path, Body: "# Revised\n\nReviewed text.\n"},
			{Action: "tags", NoteRef: path, TagOperation: "add", Tags: []string{"reviewed"}},
			{Action: "archive", NoteRef: path},
			{Action: "create", Title: "Created in chat", Body: "# New\n\nNew body.\n"},
		} {
			p, err := s.CollaborationPreview(ctx, root, ch, collaborationTestPolicy)
			tc.want(err == nil && p.Digest != "", "%s preview=%v", ch.Action, err)
			v, err := s.CollaborationApply(ctx, root, p.Change, p.Digest, "explicit_instruction", collaborationTestPolicy)
			tc.want(err == nil && v.Status == operation.StatusSucceeded, "%s apply=%v", ch.Action, err)
			rep, err := NewService().CollaborationApply(ctx, root, p.Change, p.Digest, "explicit_instruction", collaborationTestPolicy)
			tc.want(err == nil && rep.RevisionAfter == v.RevisionAfter, "%s replay=%v", ch.Action, err)
			got, _ := NewService().CollaborationStatus(ctx, root, p.Change.OperationID)
			raw, _ := json.Marshal(got)
			tc.lacks(string(raw), root)
			if ch.Body != "" {
				tc.lacks(string(raw), strings.TrimSpace(ch.Body))
			}
			if ch.Action != "create" {
				n, rev, err := s.CollaborationVersion(ctx, root, p.Change.OperationID, collaborationTestPolicy)
				tc.want(err == nil && rev != "" && n.Path == path, "%s snapshot=%v", ch.Action, err)
			}
		}
		n, _, err := s.CollaborationRead(ctx, root, path, "read", collaborationTestPolicy)
		tc.want(err == nil && n.Status == "archived", "final=%v", err)
	})

	t.Run("guards_conflicts_concurrency_and_pagination", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		s, root, path := collaborationFixture(t)
		orig := readFile(t, filepath.Join(root, path))
		_, _, err := s.CollaborationRead(ctx, root, path, "read", CollaborationPolicy{})
		tc.want(domain.ErrorCode(err) == "body_disabled", "body_disabled=%v", err)
		_, _, err = s.CollaborationRead(ctx, root, path, "", collaborationTestPolicy)
		tc.want(domain.ErrorCode(err) == "intent_required", "intent_required=%v", err)
		p, _ := s.CollaborationPreview(ctx, root, CollaborationChange{Action: "replace", NoteRef: path, Body: "R"}, collaborationTestPolicy)
		_, err = s.CollaborationApply(ctx, root, p.Change, p.Digest, "explicit_instruction", CollaborationPolicy{})
		tc.want(domain.ErrorCode(err) == "write_disabled", "write_disabled=%v", err)
		_, err = s.CollaborationApply(ctx, root, p.Change, p.Digest, "human_click", collaborationTestPolicy)
		tc.want(domain.ErrorCode(err) == "authorization_required", "auth=%v", err)
		ch := p.Change
		ch.Body = "X"
		_, err = s.CollaborationApply(ctx, root, ch, p.Digest, "reviewed_proposal", collaborationTestPolicy)
		tc.want(domain.ErrorCode(err) == "preview_mismatch", "mismatch=%v", err)
		writeFile(t, filepath.Join(root, path), orig+"\nExt\n")
		_, err = s.CollaborationApply(ctx, root, p.Change, p.Digest, "reviewed_proposal", collaborationTestPolicy)
		tc.want(domain.ErrorCode(err) == "revision_conflict", "conflict=%v", err)
		tc.want(collaborationSafePath(root, "../outside.md") != nil, "escape")
		if os.Symlink(t.TempDir(), filepath.Join(root, "escape")) == nil {
			tc.want(domain.ErrorCode(collaborationSafePath(root, "escape/new.md")) == "unsafe_path", "symlink")
		}
		pFail, _ := s.CollaborationPreview(ctx, root, CollaborationChange{Action: "append", NoteRef: path, Body: "Once"}, collaborationTestPolicy)
		v, err := NewServiceWithVersionBackend(&versiontest.FakeBackend{SnapshotErr: errors.New("boom")}).CollaborationApply(ctx, root, pFail.Change, pFail.Digest, "reviewed_proposal", collaborationTestPolicy)
		tc.want(err == nil && v.Status == operation.StatusReconcileRequired, "uncertain=%v", err)
		p1, _ := s.CollaborationPreview(ctx, root, CollaborationChange{Action: "append", NoteRef: path, Body: "A"}, collaborationTestPolicy)
		p2, _ := s.CollaborationPreview(ctx, root, CollaborationChange{Action: "append", NoteRef: path, Body: "B"}, collaborationTestPolicy)
		var wg sync.WaitGroup
		res := make(chan string, 2)
		for _, pp := range []CollaborationPreview{p1, p2} {
			wg.Add(1)
			go func(pp CollaborationPreview) {
				defer wg.Done()
				if v, err := NewService().CollaborationApply(ctx, root, pp.Change, pp.Digest, "explicit_instruction", collaborationTestPolicy); err != nil {
					res <- domain.ErrorCode(err)
				} else {
					res <- string(v.Status)
				}
			}(pp)
		}
		wg.Wait()
		close(res)
		okN := 0
		for c := range res {
			if c == "succeeded" {
				okN++
			}
		}
		tc.want(okN == 1, "concurrent ok=%d", okN)
		_, err = s.CollaborationPreview(ctx, root, CollaborationChange{Action: "append", NoteRef: path, Body: strings.Repeat("x", CollaborationMaxBodyBytes+1)}, collaborationTestPolicy)
		tc.want(domain.ErrorCode(err) == "body_invalid", "body limit=%v", err)
		tc.proj(s.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: "Example B", Body: "p", Dir: "index"}))
		pg1, _ := s.CollaborationSearch(ctx, root, "Example", 0, 1)
		pg2, _ := s.CollaborationSearch(ctx, root, "Example", 1, 1)
		tc.want(len(pg1.Notes) == 1 && len(pg2.Notes) == 1 && pg1.Notes[0].Path != pg2.Notes[0].Path && pg1.HasMore, "pagination")
	})

	t.Run("tag_patch_lossless_and_rejects_unsafe", func(t *testing.T) {
		t.Parallel()
		tc := newTC(t)
		s, root, path := collaborationFixture(t)
		full := filepath.Join(root, path)
		src := strings.Replace(readFile(t, full), "---\n", "---\n# keep\ncustom: {nested: [one, two]}\nquoted: 'untouched' # comment\n", 1)
		end := strings.Index(src[4:], "\n---") + 4
		src = src[:end+5] + "\n\n\n  exact body\r\n\n"
		writeFile(t, full, src)
		_, b0 := splitFrontmatter(src)
		tc.proj(s.TagNote(ctx, NoteTagRequest{VaultPath: root, NoteRef: path, Operation: "add", Tags: []string{"reviewed"}}))
		after := readFile(t, full)
		_, b1 := splitFrontmatter(after)
		tc.want(b0 == b1, "body mutated")
		tc.has(after, "custom: {nested: [one, two]}\n")
		for _, meta := range []string{"tags:\n  - one\n", "tags: [one]\ntags: [two]\n", "tags: &t [one]\ncopy: *t\n", "tags: |\n", "tags: [one]\n---suffix: x\n", "tags: [one]\ncustom: a\u2028b\n"} {
			s2, r2, p2 := collaborationFixture(t)
			f2 := filepath.Join(r2, p2)
			var kept []string
			for _, l := range strings.Split(readFile(t, f2), "\n") {
				if !strings.HasPrefix(l, "tags:") && !strings.HasPrefix(l, "updated_at:") {
					kept = append(kept, l)
				}
			}
			writeFile(t, f2, strings.Replace(strings.Join(kept, "\n"), "---\n", "---\n"+meta, 1))
			_, err := s2.TagNote(ctx, NoteTagRequest{VaultPath: r2, NoteRef: p2, Operation: "set", Tags: []string{"x"}})
			tc.want(err != nil, "accepted unsafe %q", meta)
		}
	})
}

type scopedSnapshotHook struct {
	pinaxversion.VersionBackend
	after func()
}

func (h scopedSnapshotHook) Snapshot(ctx context.Context, req pinaxversion.SnapshotRequest) (pinaxversion.Snapshot, error) {
	s, err := h.VersionBackend.Snapshot(ctx, req)
	if err == nil {
		h.after()
	}
	return s, err
}

func TestScopedOrganize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("scoped_organize_matrix", func(t *testing.T) {
		t.Parallel()
		setup := func(t *testing.T) (*Service, string, domain.OrganizePlan) {
			t.Helper()
			s := NewService()
			root := newTestVault(t, s)
			writeFile(t, filepath.Join(root, "Alpha.md"), boundNoteFixture(boundObjectID, "Alpha")+"\n[[Beta]] #topic\n")
			writeFile(t, filepath.Join(root, "notes", "beta.md"), boundNoteFixture(otherObjectID, "Beta"))
			return s, root, newTC(t).proj(s.PlanScopedOrganize(ctx, ScopedOrganizeRequest{VaultPath: root, NoteRefs: []string{boundObjectID, "Alpha.md"}, Save: true})).Data.(domain.OrganizePlan)
		}
		tc := newTC(t)
		s, root, plan := setup(t)
		tc.want(len(plan.Selection) == 1, "not deduplicated")
		tc.fail("approval_required")(s.ApplyOrganize(ctx, ApplyRequest{VaultPath: root, PlanID: plan.PlanID}))
		tc.check("snapshot_id", "*", "evidence_complete", "true")(s.ApplyOrganize(ctx, ApplyRequest{VaultPath: root, PlanID: plan.PlanID, Yes: true}))
		tc.fail("organize_plan_not_planned")(s.ApplyOrganize(ctx, ApplyRequest{VaultPath: root, PlanID: plan.PlanID, Yes: true}))

		for _, kind := range []string{"drift", "conflict", "override", "symlink", "duplicate", "receipt_fail", "interrupted"} {
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				s, root, plan := setup(t)
				req := ApplyRequest{VaultPath: root, PlanID: plan.PlanID, Yes: true}
				switch kind {
				case "drift":
					writeFile(t, filepath.Join(root, "Alpha.md"), boundNoteFixture(boundObjectID, "Changed"))
				case "conflict":
					writeFile(t, filepath.Join(root, "notes", "alpha.md"), "existing")
				case "override":
					req.AllowStale = true
				case "symlink":
					_ = os.Symlink(t.TempDir(), filepath.Join(root, "notes", "alpha.md"))
				case "duplicate":
					writeFile(t, filepath.Join(root, "dup.md"), boundNoteFixture(boundObjectID, "Dup"))
				case "receipt_fail":
					writeFile(t, filepath.Join(root, ".pinax", "receipts"), "blocked")
				case "interrupted":
					s = NewServiceWithVersionBackend(scopedSnapshotHook{VersionBackend: pinaxversion.NewLocalBackend(), after: func() { writeFile(t, filepath.Join(root, "notes", "alpha.md"), "ext") }})
				}
				_, err := s.ApplyOrganize(ctx, req)
				newTC(t).want(err != nil, "%s unexpectedly succeeded", kind)
			})
		}
	})
}
