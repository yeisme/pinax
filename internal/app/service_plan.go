package app

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/pinax/internal/domain"
	gitstore "github.com/yeisme/pinax/internal/git"
	"github.com/yeisme/pinax/internal/identity"
	"github.com/yeisme/pinax/internal/records"
)

type tryBail struct{ err error }
type tryProjBail struct {
	p   domain.Projection
	err error
}

func tryOK(err error) {
	if hasErr(err) {
		panic(tryBail{err})
	}
}
func tryCmdOK(err *domain.CommandError) {
	if err != nil {
		panic(tryBail{err})
	}
}
func tryCheck(bad bool, code, msg, hint string) {
	if bad {
		panic(tryBail{cmdErr(code, msg, hint)})
	}
}
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func appendIf[T any](s *[]T, cond bool, vals ...T) {
	if cond {
		*s = append(*s, vals...)
	}
}
func setIf[K comparable, V any](m map[K]V, cond bool, k K, v V) {
	if cond {
		m[k] = v
	}
}
func countIf[T any](s []T, fn func(T) bool) (n int) {
	for _, v := range s {
		if fn(v) {
			n++
		}
	}
	return
}
func tryV[T any](v T, err error) T                          { tryOK(err); return v }
func tryV2[A, B any](a A, b B, err error) (A, B)            { tryOK(err); return a, b }
func tryV3[A, B, C any](a A, b B, c C, err error) (A, B, C) { tryOK(err); return a, b, c }
func tryProj(cmd string, fn func() (domain.Projection, error)) (p domain.Projection, err error) {
	defer func() {
		if r := recover(); r != nil {
			switch b := r.(type) {
			case tryBail:
				p, err = errProj(cmd, b.err)
			case tryProjBail:
				p, err = b.p, b.err
			default:
				panic(r)
			}
		}
	}()
	return fn()
}
func tryVault(cmd, vault string, ensure bool, fn func(string) (domain.Projection, error)) (domain.Projection, error) {
	return tryProj(cmd, func() (domain.Projection, error) {
		root := tryV(cleanVaultPath(vault))
		if ensure {
			tryOK(ensureVaultAssets(root))
		}
		return fn(root)
	})
}
func tryErr(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(tryBail); ok {
				err = b.err
			} else {
				panic(r)
			}
		}
	}()
	return fn()
}
func tryErrV[T any](fn func() T) (v T, err error) {
	err = tryErr(func() error { v = fn(); return nil })
	return
}
func tryErrV2[A, B any](fn func() (A, B)) (a A, b B, err error) {
	err = tryErr(func() error { a, b = fn(); return nil })
	return
}
func tryErrV3[A, B, C any](fn func() (A, B, C)) (a A, b B, c C, err error) {
	err = tryErr(func() error { a, b, c = fn(); return nil })
	return
}

type PlanningRequest struct {
	VaultPath, Period, FromPeriod string
	TaskReview, DryRun, Yes, Save bool
}
type MetadataPlanRequest struct {
	VaultPath, Query, StaleAfter string
	Save, TrustFields            bool
}
type ProofLoopRunRequest struct {
	VaultPath  string
	Apply, Yes bool
}

func sha1Hex(prefix string, n int, parts ...string) string {
	h := sha1.Sum([]byte(strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(h[:])[:n]
}
func (s *Service) PlanMetadata(ctx context.Context, req MetadataPlanRequest) (domain.Projection, error) {
	return tryVault("metadata.plan", req.VaultPath, false, func(root string) (domain.Projection, error) {
		notes, ops, query := tryV(scanNotes(root)), make([]domain.PlanOperation, 0), strings.TrimSpace(req.Query)
		p, data := domain.NewProjection("metadata.plan", "Metadata plan generated."), map[string]any{}
		if query != "" {
			res := tryV(s.ResolveVaultObject(ctx, ResolverRequest{VaultPath: root, Query: query, Scope: "registered_or_adoptable", Kind: "all"}))
			if len(res.Candidates) > 1 {
				return pubErrProj("metadata.plan", domain.ErrorCodeVaultObjectRefAmbiguous, "metadata plan query matched multiple candidates", "Retry with a more specific note_id, filename, or full path", map[string]any{"candidates": res.Candidates}, nil, "candidates", intFact(len(res.Candidates)))
			}
			if len(res.Candidates) == 1 {
				c := res.Candidates[0]
				if c.ObjectKind == "file" {
					ops, p.Actions = append(ops, domain.PlanOperation{Kind: "metadata_update", Path: c.Path, Reason: "Add Pinax metadata to adoptable Markdown", Status: "planned"}), acts("adopt", fmt.Sprintf("pinax record adopt %s --plan --vault %s --json", shellQuote(query), shellQuote(root)))
				} else {
					if i := slices.IndexFunc(notes, func(n domain.Note) bool { return n.Path == c.Path }); i >= 0 {
						appendIf(&ops, noteNeedsMetadataInVault(root, notes[i]), domain.PlanOperation{Kind: "metadata_update", Path: notes[i].Path, Reason: "Add missing Pinax frontmatter", Status: "planned"})
						ops = append(append(ops, durableSourceMetadataOperations(notes[i])...), trustFieldsPlanOperations([]domain.Note{notes[i]}, req)...)
					} else {
						ops = append(ops, domain.PlanOperation{Kind: "metadata_update", Path: c.Path, Reason: "Add missing Pinax frontmatter", Status: "planned"})
					}
				}
			}
			setNonEmptyFacts(p.Facts, "query", query, "writes", "false", "candidates", intFact(len(res.Candidates)))
			data["candidates"] = res.Candidates
		} else {
			for _, note := range notes {
				appendIf(&ops, noteNeedsMetadataInVault(root, note), domain.PlanOperation{Kind: "metadata_update", Path: note.Path, Reason: "Add missing Pinax frontmatter", Status: "planned"})
				ops = append(ops, durableSourceMetadataOperations(note)...)
			}
			ops = tryV(bindPlanOperations(ctx, root, append(ops, trustFieldsPlanOperations(notes, req)...)))
		}
		p.Facts["planned_updates"], data["operations"], p.Data = intFact(len(ops)), ops, data
		if req.Save {
			now := s.currentTimeUTC()
			parts := []string{root, now.Format(time.RFC3339Nano)}
			for _, op := range ops {
				parts = append(parts, op.Kind, op.Path, op.Status)
			}
			plan := domain.MetadataPlan{SchemaVersion: pipelineMetadataPlanSchemaVersion, PlanID: sha1Hex("metadata-", 12, parts...), CreatedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339), VaultRoot: root, SourceCommand: "pinax metadata plan", SourceFacts: map[string]string{"notes": intFact(len(tryV(scanNoteFacts(root)))), "vault_hash": tryV(versionVaultHash(root))}, Query: query, Operations: ops, Status: "planned"}
			tryOK(saveMetadataPlan(root, &plan))
			p.Facts["plan_id"], p.Facts["saved_path"], p.Evidence = plan.PlanID, plan.SavedPath, []string{plan.SavedPath}
		}
		if len(p.Actions) == 0 && len(ops) > 0 {
			p.Actions = acts("apply", pick(p.Facts["plan_id"] != "", fmt.Sprintf("pinax metadata apply --vault %s --plan %s --yes", shellQuote(root), shellQuote(p.Facts["plan_id"])), fmt.Sprintf("pinax metadata apply --vault %s --yes", shellQuote(root))))
		}
		return p, nil
	})
}
func trustFieldsPlanOperations(notes []domain.Note, req MetadataPlanRequest) []domain.PlanOperation {
	staleAfter := strings.TrimSpace(req.StaleAfter)
	if !req.TrustFields || (staleAfter != "" && domain.ValidateTrustTimestamp("stale_after", staleAfter) != nil) {
		return nil
	}
	ops := make([]domain.PlanOperation, 0)
	for _, note := range notes {
		var missing []string
		appendIf(&missing, note.Trust == nil || !note.Trust.HasGenerated, "generated")
		appendIf(&missing, staleAfter != "" && (note.Trust == nil || strings.TrimSpace(note.Trust.StaleAfter) == ""), "stale_after")
		appendIf(&ops, len(missing) > 0, domain.PlanOperation{Kind: "trust_fields", Path: note.Path, Target: staleAfter, Reason: "Backfill trust fields: " + strings.Join(missing, ", "), Status: "planned", Evidence: missing})
	}
	return ops
}
func (s *Service) applyTrustFieldsBackfill(ctx context.Context, root string, notes []domain.Note, req ApplyRequest, changedPaths *[]string) (int, error) {
	if !req.TrustFields {
		return 0, nil
	}
	actor, applied := "agent:pinax"+pick(strings.TrimSpace(req.AgentVersion) != "", "/"+strings.TrimSpace(req.AgentVersion), ""), 0
	err := tryErr(func() error {
		for _, note := range notes {
			if (note.Trust != nil && note.Trust.HasGenerated) && (strings.TrimSpace(req.StaleAfter) == "" || strings.TrimSpace(note.Trust.StaleAfter) != "") {
				continue
			}
			path := tryV(safeJoin(root, note.Path))
			content, at := tryV(os.ReadFile(path)), strings.TrimSpace(note.CreatedAt)
			if _, err := time.Parse(time.RFC3339, at); err != nil {
				at = s.now().UTC().Format(time.RFC3339)
			}
			updated, changed, err := domain.EnsureTrustGenerated(content, actor, at, strings.TrimSpace(req.StaleAfter))
			tryCheck(err != nil, "trust_field_invalid", fmt.Sprintf("%v in %s", err, note.Path), "Fix the existing trust timestamp before applying the trust_fields backfill")
			if !changed {
				continue
			}
			tryOK(commitNoteContent(path, path, string(updated)))
			parsed := parseNote(note.Path, string(updated))
			tryV(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, "metadata.apply.trust:"+parsed.ID+":"+note.Path, parsed, ""))
			appendEventWarned(root, "metadata.apply", "success", map[string]string{"path": note.Path, "operation": "trust_fields"})
			applied++
			*changedPaths = append(*changedPaths, note.Path)
		}
		return nil
	})
	return applied, err
}
func (s *Service) ApplyMetadata(ctx context.Context, req ApplyRequest) (domain.Projection, error) {
	tracker := newPipelineStageTracker(domain.PipelineKindMetadata, strings.TrimSpace(req.PlanID), "", "apply")
	p, err := s.applyMetadata(ctx, req, tracker)
	tracker.finish(&p, err, pipelineStageCounts(p, "applied_updates", "skipped"))
	return p, err
}
func (s *Service) applyMetadata(ctx context.Context, req ApplyRequest, tracker *pipelineStageTracker) (domain.Projection, error) {
	return tryProj("metadata.apply", func() (domain.Projection, error) {
		tryCheck(!req.Yes, "approval_required", "metadata apply requires --yes", "Run pinax metadata plan first, then add --yes after confirming")
		root := tryV(cleanVaultPath(req.VaultPath))
		before := managedBindingsByObject(tryV(managedNotePlanBindings(ctx, root)))
		if strings.TrimSpace(req.PlanID) != "" {
			return s.applyMetadataPlan(ctx, root, req, before, tracker)
		}
		tracker.begin()
		notes, applied, changed := tryV(scanNotes(root)), 0, make([]string, 0)
		for _, note := range notes {
			if noteNeedsMetadata(note) && tryV(s.applyMetadataPlanOperation(ctx, root, domain.PlanOperation{Kind: "metadata_update", Path: note.Path})) {
				applied++
				changed = append(changed, note.Path)
				appendEventWarned(root, "metadata.apply", "success", map[string]string{"path": note.Path})
			}
		}
		trustApplied := tryV(s.applyTrustFieldsBackfill(ctx, root, notes, req, &changed))
		receipt := tryV(writeObjectApplyReceipt(ctx, root, "metadata.apply", "", "", before, changed))
		p, _ := projWith("metadata.apply", "Metadata applied.", map[string]any{"applied_updates": applied, "receipt": receipt}, []string{".pinax/events.jsonl"}, nil, "applied_updates", intFact(applied), "trust_fields_updates", pick(req.TrustFields, intFact(trustApplied), ""))
		addApplyReceiptProjection(&p, receipt)
		return p, nil
	})
}
func checkPlanFresh(cmd, root, kind, planID string, allowStale bool, err error) bool {
	if err == nil {
		return false
	}
	if domain.ErrorCode(err) == "plan_stale" && allowStale {
		return true
	}
	p := errorProjection(cmd, err)
	p.Actions, p.Data = acts("replan", fmt.Sprintf("pinax %s plan --vault %s --save", kind, shellQuote(root))), map[string]any{"plan_id": planID}
	panic(tryProjBail{p, err})
}
func (s *Service) applyMetadataPlan(ctx context.Context, root string, req ApplyRequest, before map[string]managedObjectPlanBinding, tracker *pipelineStageTracker) (domain.Projection, error) {
	return tryProj("metadata.apply", func() (domain.Projection, error) {
		plan := tryV(loadMetadataPlan(root, req.PlanID))
		tracker.begin()
		staleOverridden := checkPlanFresh("metadata.apply", root, "metadata", plan.PlanID, req.AllowStale, ensureMetadataPlanFresh(root, &plan))
		applied, skipped, changed, trustOps := 0, 0, make([]string, 0), make([]domain.PlanOperation, 0)
		for _, op := range plan.Operations {
			switch {
			case op.Status != "planned":
				skipped++
			case op.Kind == "trust_fields":
				trustOps = append(trustOps, op)
			case op.Kind != "metadata_update" || !tryV(s.applyMetadataPlanOperation(ctx, root, op)):
				skipped++
			default:
				applied++
				changed = append(changed, op.Path)
				appendEventWarned(root, "metadata.apply", "success", map[string]string{"plan_id": plan.PlanID, "path": op.Path})
			}
		}
		if len(trustOps) > 0 {
			paths, staleAfter := make(map[string]bool, len(trustOps)), strings.TrimSpace(req.StaleAfter)
			for _, op := range trustOps {
				paths[op.Path], staleAfter = true, trimmedOr(op.Target, staleAfter)
			}
			var targets []domain.Note
			for _, note := range tryV(scanNotes(root)) {
				appendIf(&targets, paths[note.Path], note)
			}
			applied += tryV(s.applyTrustFieldsBackfill(ctx, root, targets, ApplyRequest{TrustFields: true, StaleAfter: staleAfter, AgentVersion: req.AgentVersion}, &changed))
		}
		receipt := tryV(writeObjectApplyReceipt(ctx, root, "metadata.apply", plan.PlanID, "", before, changed))
		p, _ := projWith("metadata.apply", "Metadata plan applied.", map[string]any{"plan_id": plan.PlanID, "applied_updates": applied, "skipped": skipped, "receipt": receipt}, []string{".pinax/events.jsonl"}, nil, "plan_id", plan.PlanID, "applied_updates", intFact(applied), "skipped", intFact(skipped), "allow_stale", pick(staleOverridden, "true", ""))
		appendIf(&p.Warnings, staleOverridden, domain.ProjectionWarning{Code: "plan_stale_overridden", Message: "stale plan applied via --allow-stale", Hint: "vault changed after this plan was generated"})
		addApplyReceiptProjection(&p, receipt)
		return p, nil
	})
}
func (s *Service) PlanOrganize(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return tryVault("organize.plan", req.VaultPath, false, func(root string) (domain.Projection, error) {
		ops := append(tryV(planOrganize(root)), organizeFactOperations(root, organizeCandidateFacts(tryV(scanNoteFacts(root))))...)
		moves := countIf(ops, func(op domain.PlanOperation) bool { return op.Kind == "move" && op.Status == "planned" })
		manual := countIf(ops, func(op domain.PlanOperation) bool { return op.Status == "manual_review" })
		return projWith("organize.plan", "Organize plan generated.", map[string]any{"operations": ops}, nil, pick(moves > 0, acts("snapshot", fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote("snapshot before organize"))), nil), "planned_moves", intFact(moves), "manual_review", intFact(manual))
	})
}
func (s *Service) SuggestOrganize(_ context.Context, req OrganizeSuggestRequest) (domain.Projection, error) {
	return tryVault("organize.suggest", req.VaultPath, false, func(root string) (domain.Projection, error) {
		plan := tryV(buildOrganizePlan(root))
		if req.Save {
			tryOK(saveOrganizePlan(root, &plan))
		}
		counts := map[string]int{}
		for _, op := range plan.Operations {
			counts["m:"+op.Mode]++
			counts["r:"+op.Risk]++
		}
		var actions []domain.Action
		if len(plan.Operations) > 0 {
			actions = pick(plan.SavedPath == "", acts("save", fmt.Sprintf("pinax organize plan --vault %s --save", shellQuote(root))), acts("apply", fmt.Sprintf("pinax organize apply --vault %s --plan %s --yes --snapshot-message %s", shellQuote(root), shellQuote(plan.PlanID), shellQuote("snapshot before organize"))))
		}
		p, _ := projWith("organize.suggest", "Organize suggestions generated.", plan, pick(plan.SavedPath != "", []string{plan.SavedPath}, nil), actions, "plan_id", plan.PlanID, "operations", intFact(len(plan.Operations)), "automatic", intFact(counts["m:automatic"]), "manual_review", intFact(counts["m:manual_review"]), "risk.low", intFact(counts["r:low"]), "risk.medium", intFact(counts["r:medium"]), "risk.review", intFact(counts["r:review"]), "saved_path", plan.SavedPath)
		p.Status = pick(len(plan.Operations) > 0, "partial", p.Status)
		return p, nil
	})
}
func (s *Service) ListOrganizePlans(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return tryVault("organize.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		plans := tryV(listOrganizePlans(root))
		var actions []domain.Action
		if len(plans) == 0 {
			actions = acts("plan", fmt.Sprintf("pinax organize plan --vault %s --save", shellQuote(root)))
		} else if pl, err := loadOrganizePlan(root, plans[0].PlanID); err == nil && pl.SchemaVersion == domain.ScopedOrganizePlanSchema {
			actions = acts("inspect", "pinax pipeline show "+shellQuote(plans[0].PlanID)+" --vault "+shellQuote(root))
		} else {
			actions = acts("apply", fmt.Sprintf("pinax organize apply --vault %s --plan %s --yes --snapshot-message %s", shellQuote(root), shellQuote(plans[0].PlanID), shellQuote("snapshot before organize")))
		}
		return projWith("organize.list", "Organize plans listed.", map[string]any{"plans": plans}, nil, actions, "plans", intFact(len(plans)))
	})
}
func (s *Service) ApplyOrganize(ctx context.Context, req ApplyRequest) (domain.Projection, error) {
	tracker := newPipelineStageTracker(domain.PipelineKindOrganize, strings.TrimSpace(req.PlanID), "", "apply")
	p, err := s.applyOrganize(ctx, req, tracker)
	tracker.finish(&p, err, pipelineStageCounts(p, "applied", "applied_moves", "applied_metadata"))
	return p, err
}
func (s *Service) applyOrganize(ctx context.Context, req ApplyRequest, tracker *pipelineStageTracker) (domain.Projection, error) {
	if !req.Yes {
		vault := trimmedOr(req.VaultPath, ".")
		if r, err := cleanVaultPath(vault); err == nil {
			vault = r
		}
		return cmdErrProj("organize.apply", "approval_required", "organize apply requires --yes", fmt.Sprintf("Run pinax organize plan --vault %s --save first, review the plan, then run pinax organize apply --vault %s --plan <plan_id> --yes --snapshot-message %s", shellQuote(vault), shellQuote(vault), shellQuote("snapshot before organize")))
	}
	return tryVault("organize.apply", req.VaultPath, false, func(root string) (domain.Projection, error) {
		var savedPlan *domain.OrganizePlan
		staleOverridden, planID := false, ""
		if strings.TrimSpace(req.PlanID) != "" {
			plan := tryV(loadOrganizePlan(root, req.PlanID))
			tracker.begin()
			if plan.SchemaVersion == domain.ScopedOrganizePlanSchema {
				return s.applyScopedOrganize(ctx, root, req, plan)
			}
			staleOverridden = checkPlanFresh("organize.apply", root, "organize", plan.PlanID, req.AllowStale, ensureOrganizePlanFresh(ctx, root, &plan))
			savedPlan, planID = &plan, plan.PlanID
		} else {
			tracker.begin()
		}
		before, snapshotID := managedBindingsByObject(tryV(managedNotePlanBindings(ctx, root))), ""
		if req.SnapshotMessage != "" {
			tryV(s.GitSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: req.SnapshotMessage}))
			snapshotID = ".pinax/last_snapshot"
		}
		if !gitstore.HasSnapshot(root) {
			return boardSnapshotRequired("organize.apply", root, "Organizing structure requires an explicit version snapshot first", "snapshot before organize")
		}
		ops, appliedMeta, appliedMoves, skipped, changed := tryV(organizeApplyOperations(root, savedPlan)), 0, 0, 0, make([]string, 0)
		var receipt domain.ApplyReceipt
		if err := tryErr(func() error {
			for _, op := range ops {
				if op.Status == "planned" && (op.Kind == "tag_patch" || op.Kind == "status_patch") {
					tryOK(applyOrganizeMetadataOperation(root, op))
					appliedMeta, changed = appliedMeta+1, append(changed, op.Path)
					appendEventWarned(root, "organize.apply", "success", map[string]string{"kind": op.Kind, "path": op.Path})
				}
			}
			for _, op := range ops {
				if op.Kind == "tag_patch" || op.Kind == "status_patch" {
					continue
				}
				if op.Kind != "move" || op.Status != "planned" {
					skipped++
					continue
				}
				src, dst := tryV(safeJoin(root, op.Path)), tryV(safeJoin(root, op.Target))
				tryOK(os.MkdirAll(filepath.Dir(dst), 0o755))
				tryOK(os.Rename(src, dst))
				changed, appliedMoves = append(changed, op.Path, op.Target), appliedMoves+1
				if moved := parseNote(op.Target, string(tryV(os.ReadFile(dst)))); moved.ID != "" {
					tryV(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMoved, "organize.move:"+moved.ID+":"+op.Path+":"+op.Target, moved, op.Path))
				}
				appendEventWarned(root, "organize.apply", "success", map[string]string{"from": op.Path, "to": op.Target})
			}
			if savedPlan != nil {
				_ = refreshIndex(root)
			}
			receipt = tryV(writeObjectApplyReceipt(ctx, root, "organize.apply", planID, snapshotID, before, changed))
			return nil
		}); err != nil {
			p := errorProjection("organize.apply", err)
			setNonEmptyFacts(p.Facts, "plan_id", planID, "applied", intFact(appliedMoves+appliedMeta), "applied_moves", intFact(appliedMoves), "applied_metadata", intFact(appliedMeta), "snapshot_id", snapshotID)
			if len(changed) > 0 {
				p.Facts["changed_paths_status"] = "changed"
				data := map[string]any{"applied_moves": appliedMoves, "applied_metadata": appliedMeta, "changed_paths": slices.Clone(changed)}
				setIf(data, planID != "", "plan_id", any(planID))
				p.Data = data
			}
			return p, err
		}
		p, _ := projWith("organize.apply", "Organize structure applied.", map[string]any{"applied_moves": appliedMoves, "applied_metadata": appliedMeta, "skipped": skipped, "receipt": receipt}, []string{".pinax/events.jsonl"}, nil, "plan_id", planID, "applied_moves", intFact(appliedMoves), "applied_metadata", intFact(appliedMeta), "applied", intFact(appliedMoves+appliedMeta), "skipped", intFact(skipped), "allow_stale", pick(staleOverridden, "true", ""))
		appendIf(&p.Warnings, staleOverridden, domain.ProjectionWarning{Code: "plan_stale_overridden", Message: "stale plan applied via --allow-stale", Hint: "vault facts changed after this plan was generated"})
		addApplyReceiptProjection(&p, receipt)
		return p, nil
	})
}
func applyOrganizeMetadataOperation(root string, op domain.PlanOperation) error {
	return tryErr(func() error {
		fields := map[string]string{}
		switch op.Kind {
		case "tag_patch":
			fields["tags"] = formatTags(tryV(normalizeTagsForWrite(strings.Split(op.Target, ","))))
		case "status_patch":
			fields["status"] = op.Target
		default:
			return nil
		}
		return applyRepairFrontmatterPatch(root, op.Path, fields)
	})
}
func lifecycleFeedbackID(assetID, lifecycle, reason string) string {
	return sha1Hex("lifecycle_"+assetID+"_", 12, assetID, lifecycle, reason)
}
func planOrganize(root string) ([]domain.PlanOperation, error) {
	return tryErrV(func() []domain.PlanOperation {
		notes := tryV(scanNotes(root))
		seen, ops := make(map[string]string, len(notes)), make([]domain.PlanOperation, 0)
		for _, n := range notes {
			seen[n.Path] = n.Path
		}
		for _, note := range notes {
			if !isOrganizeRootNoteCandidate(note.Path) {
				continue
			}
			slug := trimmedOr(slugify(note.Title), strings.TrimSuffix(strings.ToLower(filepath.Base(note.Path)), filepath.Ext(note.Path)))
			target := filepath.ToSlash(filepath.Join("notes", slug+".md"))
			if note.Path == target {
				continue
			}
			existing, ok := seen[target]
			conflict := ok && existing != note.Path
			ops = append(ops, domain.PlanOperation{Kind: "move", Path: note.Path, Target: target, Reason: pick(conflict, "Target path already exists", "Place under notes/ by title"), Status: pick(conflict, "conflict", "planned")})
		}
		return ops
	})
}
func buildOrganizePlan(root string, fullContext ...bool) (domain.OrganizePlan, error) {
	return tryErrV(func() domain.OrganizePlan {
		ops, facts := tryV(planOrganize(root)), tryV(scanNoteFacts(root))
		if len(fullContext) == 0 || !fullContext[0] {
			facts = organizeCandidateFacts(facts)
		}
		ops = append(ops, organizeFactOperations(root, facts)...)
		created := time.Now().UTC()
		parts := []string{root, created.Format(time.RFC3339Nano)}
		for _, op := range ops {
			parts = append(parts, op.Kind, op.Path, op.Target, op.Status)
		}
		planID := sha1Hex("organize-", 12, parts...)
		plan := domain.OrganizePlan{SchemaVersion: "pinax.organize_plan.v1", PlanID: planID, CreatedAt: created.Format(time.RFC3339), ExpiresAt: created.Add(7 * 24 * time.Hour).Format(time.RFC3339), VaultRoot: root, SourceCommand: fmt.Sprintf("pinax organize plan --vault %s", shellQuote(root)), SourceFacts: organizeSourceFacts(facts), Operations: make([]domain.OrganizeOperation, len(ops)), Status: "planned"}
		for i, op := range ops {
			plan.Operations[i] = organizeOperationFromPlan(planID, op)
		}
		tryOK(bindOrganizePlanObjects(context.Background(), root, &plan))
		return plan
	})
}
func organizeCandidateFacts(facts []noteFact) []noteFact {
	out := make([]noteFact, 0, len(facts))
	for _, f := range facts {
		rel := filepath.ToSlash(strings.TrimSpace(f.rel))
		appendIf(&out, strings.HasPrefix(rel, "notes/") || isOrganizeRootNoteCandidate(rel), f)
	}
	return out
}
func isOrganizeRootNoteCandidate(rel string) bool {
	rel = filepath.ToSlash(strings.TrimSpace(rel))
	return rel != "" && !strings.Contains(rel, "/") && strings.EqualFold(filepath.Ext(rel), ".md") && !slices.Contains([]string{"agents.md", "claude.md", "readme.md", "license.md", "contributing.md"}, strings.ToLower(filepath.Base(rel)))
}
func organizeOperationFromPlan(planID string, op domain.PlanOperation) domain.OrganizeOperation {
	auto := op.Status == "planned" && slices.Contains([]string{"move", "tag_patch", "status_patch"}, op.Kind)
	before, after := map[string]string{"path": op.Path}, map[string]string{"path": op.Target}
	if spec, ok := map[string][4]string{
		"tag_patch": {"tags", "", "tags", op.Target}, "kind_patch": {"kind", "", "kind", op.Target},
		"status_patch": {"status", "", "status", op.Target}, "link_resolution": {"link_target", op.Target, "resolution", "manual"},
		"link_rewrite": {"link_target", op.Target, "rewrite", "manual"}, "orphan_review": {"path", op.Path, "review", "orphan"},
		"attachment_repair": {"attachment", op.Target, "repair", "manual"}, "manual_review": {"path", op.Path, "review", "required"},
		"source_review": {"path", op.Path, "review", op.Target},
	}[op.Kind]; ok {
		before, after = map[string]string{spec[0]: spec[1]}, map[string]string{spec[2]: spec[3]}
	}
	return domain.OrganizeOperation{OperationID: organizeOperationID(planID, op), Kind: op.Kind, Mode: pick(auto, "automatic", "manual_review"), Risk: pick(auto, "low", "review"), Path: op.Path, Target: op.Target, Before: before, After: after, Reason: op.Reason, Evidence: pick(len(op.Evidence) > 0, op.Evidence, []string{"path=" + op.Path, "target=" + op.Target}), Status: op.Status}
}
func organizeFactOperations(root string, facts []noteFact) []domain.PlanOperation {
	outgoing, incoming := BuildEnhancedLinkGraph(notesFromFacts(facts))
	ops := make([]domain.PlanOperation, 0)
	for _, f := range facts {
		if info, ok := durableSourceInfo(f.note); ok {
			target := ""
			if slug := slugify(info.Owner + "-" + info.Repo); slug != "" {
				target = filepath.ToSlash(filepath.Join("sources", "github", slug+".md"))
			}
			appendIf(&ops, target != "" && f.rel != target, domain.PlanOperation{Kind: "source_move", Path: f.rel, Target: target, Reason: "Move durable GitHub source note under sources/github/", Status: "manual_review", Evidence: []string{"source_url=" + info.URL, "repo=" + info.Owner + "/" + info.Repo}})
			missing := missingDurableSourceSections(f.note.Body)
			appendIf(&ops, len(missing) > 0, domain.PlanOperation{Kind: "source_review", Path: f.rel, Target: strings.Join(missing, ","), Reason: "Missing durable source sections", Status: "manual_review", Evidence: []string{"source_url=" + info.URL, "missing=" + strings.Join(missing, ",")}})
		}
		inlineTags := cleanTags(noteAllTags(f.note))
		appendIf(&ops, len(f.note.Tags) == 0 && len(inlineTags) > 0, domain.PlanOperation{Kind: "tag_patch", Path: f.rel, Target: strings.Join(inlineTags, ","), Reason: "Add frontmatter tags from inline body tags", Status: "planned"})
		appendIf(&ops, strings.TrimSpace(f.note.Kind) == "", domain.PlanOperation{Kind: "kind_patch", Path: f.rel, Target: inferNoteKind(f.note), Reason: "Missing kind classification; confirmation required", Status: "manual_review"})
		appendIf(&ops, strings.TrimSpace(f.note.Status) == "", domain.PlanOperation{Kind: "status_patch", Path: f.rel, Target: "active", Reason: "Missing status; active is recommended", Status: "planned"})
		for _, link := range outgoing[f.rel] {
			appendIf(&ops, link.Status == string(domain.LinkStatusBroken) || link.Broken, domain.PlanOperation{Kind: "link_resolution", Path: f.rel, Target: link.Target, Reason: "Unresolved link requires manual target confirmation", Status: "manual_review", Evidence: linkEvidence(link)})
			appendIf(&ops, link.Status == string(domain.LinkStatusAmbiguous), domain.PlanOperation{Kind: "link_rewrite", Path: f.rel, Target: link.Target, Reason: "Link target has multiple candidates; manually confirm body wording", Status: "manual_review", Evidence: linkEvidence(link)})
		}
		for _, att := range noteAttachmentsFromBody(root, f.note) {
			appendIf(&ops, !att.Exists, domain.PlanOperation{Kind: "attachment_repair", Path: f.rel, Target: att.TargetPath, Reason: "Attachment reference is missing and needs repair or removal", Status: "manual_review"})
		}
		appendIf(&ops, len(outgoing[f.rel]) == 0 && len(incoming[f.rel]) == 0, domain.PlanOperation{Kind: "orphan_review", Path: f.rel, Target: f.note.Title, Reason: "Note has no bidirectional links; manually confirm archive or add context", Status: "manual_review", Evidence: []string{"title=" + f.note.Title, "graph=incoming:0,outgoing:0"}})
		appendIf(&ops, !f.hasFrontmatter, domain.PlanOperation{Kind: "manual_review", Path: f.rel, Target: "frontmatter", Reason: "Missing Pinax frontmatter; metadata confirmation required", Status: "manual_review"})
	}
	return ops
}
func inferNoteKind(note domain.Note) string {
	for _, tag := range noteAllTags(note) {
		if t := strings.ToLower(tag); t == "daily" || t == "meeting" || t == "project" {
			return t
		}
	}
	return pick(strings.Contains(strings.ToLower(note.Path), "daily/"), "daily", "reference")
}

type durableSourceCandidate struct{ URL, Owner, Repo string }

var githubRepoURLPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`https?://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)(?:[/?#][^\s)\]]*)?`)
})

func durableSourceInfo(note domain.Note) (durableSourceCandidate, bool) {
	if v := strings.TrimSpace(note.Frontmatter["source_url"]); v != "" {
		if c, ok := parseGitHubRepoURL(v); ok {
			return c, true
		}
	}
	if m := githubRepoURLPattern().FindStringSubmatch(note.Body); len(m) >= 3 {
		if c, ok := parseGitHubRepoURL(m[0]); ok {
			return c, true
		}
		repo := strings.TrimSuffix(m[2], ".git")
		return durableSourceCandidate{URL: "https://github.com/" + m[1] + "/" + repo, Owner: m[1], Repo: repo}, true
	}
	if parts := strings.Split(strings.TrimSpace(note.Title), "/"); len(parts) == 2 && parts[0] != "" && parts[1] != "" && !strings.ContainsAny(note.Title, " \t\n") {
		if slices.ContainsFunc(noteAllTags(note), func(tag string) bool {
			return slices.Contains([]string{"github", "source", "reference", "repo", "source/github", "reference/source"}, strings.ToLower(tag))
		}) {
			repo := strings.TrimSuffix(parts[1], ".git")
			return durableSourceCandidate{URL: "https://github.com/" + parts[0] + "/" + repo, Owner: parts[0], Repo: repo}, true
		}
	}
	return durableSourceCandidate{}, false
}
func durableSourceMetadataOperations(note domain.Note) []domain.PlanOperation {
	info, ok := durableSourceInfo(note)
	if !ok {
		return nil
	}
	targets, tags := []string{"source_url=" + info.URL}, noteAllTags(note)
	appendIf(&targets, strings.TrimSpace(note.Kind) != "source", "kind=source")
	var missingTags []string
	for _, want := range []string{"source/github", "reference/source"} {
		appendIf(&missingTags, !slices.ContainsFunc(tags, func(t string) bool { return strings.EqualFold(t, want) }), want)
	}
	appendIf(&targets, len(missingTags) > 0, "tags="+strings.Join(missingTags, ","))
	for _, k := range []string{"last_checked_at", "source_license", "review_after"} {
		appendIf(&targets, strings.TrimSpace(note.Frontmatter[k]) == "", k+"=<review>")
	}
	return []domain.PlanOperation{{Kind: "source_metadata", Path: note.Path, Target: strings.Join(targets, ";"), Reason: "Review durable source metadata for external GitHub reference", Status: "manual_review", Evidence: []string{"source_url=" + info.URL, "repo=" + info.Owner + "/" + info.Repo}}}
}
func parseGitHubRepoURL(raw string) (durableSourceCandidate, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if err != nil || !strings.EqualFold(parsed.Host, "github.com") || len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return durableSourceCandidate{}, false
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	return durableSourceCandidate{URL: "https://github.com/" + parts[0] + "/" + repo, Owner: parts[0], Repo: repo}, true
}
func missingDurableSourceSections(body string) []string {
	lower, missing := strings.ToLower(body), []string(nil)
	for _, sec := range []string{"Use decision", "Risk and boundary", "Verification", "Related notes"} {
		appendIf(&missing, !strings.Contains(lower, strings.ToLower(sec)), sec)
	}
	return missing
}
func organizeSourceFacts(facts []noteFact) map[string]string {
	source := map[string]string{"notes": intFact(len(facts))}
	for _, f := range facts {
		p := "note." + f.rel
		source[p+".mtime"], source[p+".size"], source[p+".sha1"] = f.modTime.UTC().Format(time.RFC3339Nano), fmt.Sprint(f.size), noteFactHash(f)
	}
	return source
}
func organizeOperationID(planID string, op domain.PlanOperation) string {
	return sha1Hex("op-", 12, planID, op.Kind, op.Path, op.Target)
}
func saveOrganizePlan(root string, plan *domain.OrganizePlan) error {
	return tryErr(func() error {
		rel := filepath.ToSlash(filepath.Join(".pinax", "organize-plans", plan.PlanID+".json"))
		plan.SavedPath = rel
		return writeJSONAsset(tryV(safeJoin(root, rel)), plan)
	})
}
func loadOrganizePlan(root, planRef string) (domain.OrganizePlan, error) {
	return tryErrV(func() domain.OrganizePlan {
		ref := tryV(mustNonEmpty(planRef, "plan_required", "organize plan id cannot be empty", "Run pinax organize plan --save to generate a plan"))
		rel := pick(strings.HasPrefix(ref, ".pinax/organize-plans/"), ref, filepath.ToSlash(filepath.Join(".pinax", "organize-plans", ref+".json")))
		path := tryV(safeJoin(root, rel))
		tryOK(collaborationSafePath(root, rel))
		plan := tryV(readJSONFile[domain.OrganizePlan](path, nil))
		tryCheck(plan.SchemaVersion != "pinax.organize_plan.v1" && plan.SchemaVersion != domain.ScopedOrganizePlanSchema, "organize_plan_schema_invalid", "organize plan schema is not supported", "Rerun pinax organize plan --save")
		if plan.SchemaVersion == domain.ScopedOrganizePlanSchema && (!paneRefPattern.MatchString(plan.PlanID) || filepath.ToSlash(rel) != ".pinax/organize-plans/"+plan.PlanID+".json") {
			panic(tryBail{scopedOrganizeError("organize_plan_schema_invalid")})
		}
		plan.SavedPath = trimmedOr(plan.SavedPath, filepath.ToSlash(rel))
		return plan
	})
}
func listOrganizePlans(root string) ([]domain.OrganizePlanSummary, error) {
	return tryErrV(func() []domain.OrganizePlanSummary {
		entries, err := os.ReadDir(tryV(safeJoin(root, ".pinax/organize-plans")))
		if errors.Is(err, os.ErrNotExist) {
			return []domain.OrganizePlanSummary{}
		}
		tryOK(err)
		plans := make([]domain.OrganizePlanSummary, 0)
		for _, e := range entries {
			if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".json") {
				if plan, err := loadOrganizePlan(root, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))); err == nil {
					plans = append(plans, domain.OrganizePlanSummary{PlanID: plan.PlanID, CreatedAt: plan.CreatedAt, ExpiresAt: plan.ExpiresAt, Status: plan.Status, Operations: len(plan.Operations), SavedPath: plan.SavedPath})
				}
			}
		}
		sort.Slice(plans, func(i, j int) bool { return plans[i].CreatedAt > plans[j].CreatedAt })
		return plans
	})
}
func ensureOrganizePlanFresh(ctx context.Context, root string, plan *domain.OrganizePlan) error {
	return tryErr(func() error {
		tryCheck(plan == nil, "plan_required", "organize plan is required", "Rerun pinax organize plan --save")
		if plan.SchemaVersion == domain.ScopedOrganizePlanSchema {
			return validateScopedOrganizePlan(ctx, root, plan)
		}
		tryCheck(plan.Status != "planned" && plan.Status != "applying", "organize_plan_not_planned", "organize plan status is not applicable", "Rerun pinax organize plan --save")
		tryCheck(pipelinePlanExpired(plan.ExpiresAt), "plan_stale", "organize plan has expired", "pinax organize plan --vault <vault> --save")
		if tryV(rebaseOrganizePlanObjects(ctx, root, plan)) {
			return nil
		}
		current := organizeSourceFacts(organizeCandidateFacts(tryV(scanNoteFacts(root))))
		tryCheck(!maps.Equal(current, plan.SourceFacts), "plan_stale", "organize plan does not match current vault facts", fmt.Sprintf("pinax organize plan --vault %s --save", shellQuote(root)))
		return nil
	})
}
func organizeApplyOperations(root string, plan *domain.OrganizePlan) ([]domain.PlanOperation, error) {
	if plan == nil {
		return planOrganize(root)
	}
	ops := make([]domain.PlanOperation, len(plan.Operations))
	for i, op := range plan.Operations {
		ops[i] = domain.PlanOperation{Kind: op.Kind, Path: op.Path, Target: op.Target, Reason: op.Reason, Status: pick(op.Mode == "manual_review", "manual_review", trimmedOr(op.Status, "planned"))}
	}
	return ops, nil
}

const pipelineMetadataPlanSchemaVersion = "pinax.metadata_plan.v1"

func pipelinePlanExpired(expiresAt string) bool {
	if expiresAt = strings.TrimSpace(expiresAt); expiresAt != "" {
		if t, err := time.Parse(time.RFC3339, expiresAt); err == nil {
			return time.Now().UTC().After(t)
		}
	}
	return false
}
func saveMetadataPlan(root string, plan *domain.MetadataPlan) error {
	return tryErr(func() error {
		rel := filepath.ToSlash(filepath.Join(".pinax", "metadata-plans", plan.PlanID+".json"))
		plan.SavedPath = rel
		return writeJSONAsset(tryV(safeJoin(root, rel)), plan)
	})
}
func loadMetadataPlan(root, planRef string) (domain.MetadataPlan, error) {
	return tryErrV(func() domain.MetadataPlan {
		ref := tryV(mustNonEmpty(planRef, "plan_required", "metadata plan id cannot be empty", "Run pinax metadata plan --save to generate a plan"))
		rel := pick(!strings.Contains(ref, "/") && !strings.HasSuffix(ref, ".json"), filepath.ToSlash(filepath.Join(".pinax", "metadata-plans", ref+".json")), ref)
		plan := tryV(readJSONFile[domain.MetadataPlan](tryV(safeJoin(root, rel)), cmdErr("metadata_plan_not_found", "metadata plan could not be loaded", "Run pinax metadata plan --vault <vault> --save to generate a fresh plan")))
		tryCheck(plan.SchemaVersion != pipelineMetadataPlanSchemaVersion, "metadata_plan_schema_invalid", "metadata plan schema is not supported", "Rerun pinax metadata plan --save")
		plan.SavedPath = trimmedOr(plan.SavedPath, rel)
		return plan
	})
}
func ensureMetadataPlanFresh(root string, plan *domain.MetadataPlan) error {
	return tryErr(func() error {
		tryCheck(plan == nil, "plan_required", "metadata plan is required", "Rerun pinax metadata plan --save")
		tryCheck(plan.Status != "planned", "metadata_plan_not_planned", "metadata plan status is not applicable", "Rerun pinax metadata plan --save")
		tryCheck(pipelinePlanExpired(plan.ExpiresAt), "plan_stale", "metadata plan has expired", "pinax metadata plan --vault <vault> --save")
		if recorded := strings.TrimSpace(plan.SourceFacts["vault_hash"]); recorded != "" {
			tryCheck(tryV(versionVaultHash(root)) != recorded, "plan_stale", "metadata plan does not match current vault facts", fmt.Sprintf("pinax metadata plan --vault %s --save", shellQuote(root)))
		}
		return nil
	})
}
func (s *Service) applyMetadataPlanOperation(ctx context.Context, root string, op domain.PlanOperation) (bool, error) {
	if op.Kind != "metadata_update" {
		return false, nil
	}
	return tryErrV(func() bool {
		path := tryV(safeJoin(root, op.Path))
		content := string(tryV(os.ReadFile(path)))
		note := parseNote(op.Path, content)
		if !noteNeedsMetadata(note) {
			return false
		}
		if strings.TrimSpace(note.ID) == "" {
			note.ID = tryV(s.allocateObjectID(identity.KindNote, root, op.Path))
		}
		updated := ensureFrontmatter(note, content)
		tryOK(writeMetadataFile(path, []byte(updated)))
		parsed := parseNote(op.Path, updated)
		tryV(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, "metadata.apply:"+parsed.ID+":"+op.Path, parsed, ""))
		return true
	})
}
func writeMetadataFile(path string, payload []byte) error {
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	return atomicWriteFile(path, payload, mode)
}

type managedObjectPlanBinding struct {
	ObjectID, ObjectKind, ObservedPath string
	ExpectedRecordVersion              uint64
	ExpectedContentRevision            domain.ContentRevision
}

func bindEach(ctx context.Context, root string, n int, at func(int) (string, func(managedObjectPlanBinding))) error {
	return tryErr(func() error {
		bindings := tryV(managedNotePlanBindings(ctx, root))
		for i := range n {
			p, set := at(i)
			if b, ok := bindings[filepath.ToSlash(strings.TrimSpace(p))]; ok {
				set(b)
			}
		}
		return nil
	})
}
func bindRepairPlanObjects(ctx context.Context, root string, plan *domain.RepairPlan) error {
	if plan == nil {
		return nil
	}
	return bindEach(ctx, root, len(plan.Operations), func(i int) (string, func(managedObjectPlanBinding)) {
		op := &plan.Operations[i]
		return op.Path, func(b managedObjectPlanBinding) {
			op.ObjectID, op.ObjectKind, op.ObservedPath, op.ExpectedRecordVersion, op.ExpectedContentRevision, op.NoteID = b.ObjectID, b.ObjectKind, b.ObservedPath, b.ExpectedRecordVersion, b.ExpectedContentRevision, trimmedOr(op.NoteID, b.ObjectID)
		}
	})
}
func bindOrganizePlanObjects(ctx context.Context, root string, plan *domain.OrganizePlan) error {
	if plan == nil {
		return nil
	}
	return bindEach(ctx, root, len(plan.Operations), func(i int) (string, func(managedObjectPlanBinding)) {
		op := &plan.Operations[i]
		return op.Path, func(b managedObjectPlanBinding) {
			op.ObjectID, op.ObjectKind, op.ObservedPath, op.ExpectedRecordVersion, op.ExpectedContentRevision = b.ObjectID, b.ObjectKind, b.ObservedPath, b.ExpectedRecordVersion, b.ExpectedContentRevision
		}
	})
}
func bindPlanOperations(ctx context.Context, root string, operations []domain.PlanOperation) ([]domain.PlanOperation, error) {
	res := append([]domain.PlanOperation(nil), operations...)
	return res, bindEach(ctx, root, len(res), func(i int) (string, func(managedObjectPlanBinding)) {
		op := &res[i]
		return op.Path, func(b managedObjectPlanBinding) {
			op.ObjectID, op.ObjectKind, op.ObservedPath, op.ExpectedRecordVersion, op.ExpectedContentRevision = b.ObjectID, b.ObjectKind, b.ObservedPath, b.ExpectedRecordVersion, b.ExpectedContentRevision
		}
	})
}
func managedNotePlanBindings(ctx context.Context, root string) (map[string]managedObjectPlanBinding, error) {
	return tryErrV(func() map[string]managedObjectPlanBinding {
		notes := tryV(scanNotes(root))
		ledger, ledgerErr := records.NewService(root).ReplayReadOnly(ctx)
		if ledgerErr != nil && !os.IsNotExist(ledgerErr) {
			panic(tryBail{ledgerErr})
		}
		bindings := make(map[string]managedObjectPlanBinding, len(notes))
		for _, note := range notes {
			if identity.Classify(note.ID) == identity.IDClassCanonical {
				bindings[note.Path] = managedObjectPlanBinding{ObjectID: note.ID, ObjectKind: "note", ObservedPath: note.Path, ExpectedRecordVersion: ledger.Records[note.ID].RecordVersion, ExpectedContentRevision: tryV(fileContentRevision(root, note.Path))}
			}
		}
		return bindings
	})
}
func rebaseEach(n int, fn func(int)) (bool, error) {
	return tryErrV(func() bool {
		for i := range n {
			fn(i)
		}
		return true
	})
}
func rebaseRepairPlanObjects(ctx context.Context, root string, plan *domain.RepairPlan) (bool, error) {
	if plan == nil {
		return false, nil
	}
	bound := false
	_, err := rebaseEach(len(plan.Operations), func(i int) {
		if op := &plan.Operations[i]; strings.TrimSpace(op.ObjectID) != "" {
			bound, op.Path = true, tryV(resolveBoundPlanObject(ctx, root, op.ObjectID, op.ObservedPath, op.ExpectedContentRevision))
		}
	})
	return bound, err
}
func rebaseOrganizePlanObjects(ctx context.Context, root string, plan *domain.OrganizePlan) (bool, error) {
	if plan == nil {
		return false, nil
	}
	bound := false
	_, err := rebaseEach(len(plan.Operations), func(i int) {
		if op := &plan.Operations[i]; strings.TrimSpace(op.ObjectID) != "" {
			bound, op.Path = true, tryV(resolveBoundPlanObject(ctx, root, op.ObjectID, op.ObservedPath, op.ExpectedContentRevision))
			setIf(op.Before, op.Kind == "move" && op.Before != nil, "path", op.Path)
		}
	})
	return bound, err
}
func resolveBoundPlanObject(_ context.Context, root, objectID, observedPath string, expected domain.ContentRevision) (string, error) {
	return tryErrV(func() string {
		notes := tryV(scanNotes(root))
		var current, observed *domain.Note
		for i := range notes {
			if notes[i].ID == objectID {
				current = &notes[i]
			}
			if notes[i].Path == observedPath {
				observed = &notes[i]
			}
		}
		tryCheck(current == nil, "plan_stale", "object-bound plan is stale: managed object no longer exists", "Generate and review a fresh plan before applying")
		tryCheck(observed != nil && observed.ID != objectID, "plan_stale", "object-bound plan is stale: observed path is now owned by another object", "Generate and review a fresh plan before applying")
		rev := tryV(fileContentRevision(root, current.Path))
		tryCheck(expected.Hash != "" && (rev.Hash != expected.Hash || rev.Size != expected.Size), "plan_stale", "object-bound plan is stale: managed object content revision changed", "Generate and review a fresh plan before applying")
		return current.Path
	})
}
func fileContentRevision(root, rel string) (domain.ContentRevision, error) {
	return tryErrV(func() domain.ContentRevision {
		path := tryV(safeJoin(root, rel))
		payload, info := tryV(os.ReadFile(path)), tryV(os.Stat(path))
		d := sha256.Sum256(payload)
		return domain.ContentRevision{Hash: hex.EncodeToString(d[:]), Size: int64(len(payload)), ModifiedUnix: info.ModTime().Unix()}
	})
}

type pipelineStageTracker struct {
	pipeline, planID, runID, defaultStage, open string
	stages                                      []domain.PipelineStage
}

func newPipelineStageTracker(pipeline, planID, runID, stage string) *pipelineStageTracker {
	return &pipelineStageTracker{pipeline: pipeline, planID: planID, runID: runID, defaultStage: stage}
}
func (t *pipelineStageTracker) setRunID(runID string) {
	if t != nil {
		t.runID = runID
		for i := range t.stages {
			t.stages[i].RunID = runID
		}
	}
}
func (t *pipelineStageTracker) emit(typ, stage, reason string, counts map[string]int) {
	t.stages = append(t.stages, domain.PipelineStage{SchemaVersion: domain.PipelineStageSchemaVersion, Type: typ, Pipeline: t.pipeline, Stage: stage, PlanID: t.planID, RunID: t.runID, Reason: reason, Counts: counts})
}
func (t *pipelineStageTracker) start(stage string) {
	if t != nil && stage != "" {
		t.open = stage
		t.emit(domain.PipelineStageStarted, stage, "", nil)
	}
}
func (t *pipelineStageTracker) begin() {
	if t != nil {
		t.start(t.defaultStage)
	}
}
func (t *pipelineStageTracker) complete(stage string, counts map[string]int) {
	if t != nil && stage != "" {
		t.open = pick(t.open == stage, "", t.open)
		t.emit(domain.PipelineStageCompleted, stage, "", counts)
	}
}
func (t *pipelineStageTracker) fail(reason string) {
	if t != nil && t.open != "" {
		stage := t.open
		t.open = ""
		t.emit(domain.PipelineStageFailed, stage, trimmedOr(reason, "error"), nil)
	}
}
func (t *pipelineStageTracker) Stages() []domain.PipelineStage {
	if t == nil {
		return nil
	}
	return append([]domain.PipelineStage(nil), t.stages...)
}
func (t *pipelineStageTracker) finish(p *domain.Projection, err error, counts map[string]int) {
	if t == nil || t.open == "" {
		return
	}
	if err == nil {
		t.complete(t.open, counts)
	} else {
		t.fail(domain.ErrorCode(err))
	}
	t.attach(p)
}
func (t *pipelineStageTracker) attach(p *domain.Projection) {
	if t != nil && p != nil && len(t.stages) > 0 {
		p.PipelineStages = append(p.PipelineStages, t.stages...)
	}
}
func pipelineStageCounts(p domain.Projection, keys ...string) map[string]int {
	counts := map[string]int{}
	for _, k := range keys {
		if v, err := strconv.Atoi(p.Facts[k]); err == nil && p.Facts[k] != "" {
			counts[k] = v
		}
	}
	return pick(len(counts) == 0, nil, counts)
}
func writeObjectApplyReceipt(ctx context.Context, root, command, planID, snapshotID string, before map[string]managedObjectPlanBinding, changedPaths []string) (domain.ApplyReceipt, error) {
	return writeObjectApplyReceiptOutcome(ctx, root, command, planID, snapshotID, before, changedPaths, "applied", nil)
}
func writeObjectApplyReceiptOutcome(ctx context.Context, root, command, planID, snapshotID string, before map[string]managedObjectPlanBinding, changedPaths []string, status string, results []domain.OrganizeOperationResult) (domain.ApplyReceipt, error) {
	return tryErrV(func() domain.ApplyReceipt {
		after := managedBindingsByObject(tryV(managedNotePlanBindings(ctx, root)))
		beforeByPath, afterByPath := make(map[string]managedObjectPlanBinding, len(before)), make(map[string]managedObjectPlanBinding, len(after))
		for _, b := range before {
			beforeByPath[b.ObservedPath] = b
		}
		for _, b := range after {
			afterByPath[b.ObservedPath] = b
		}
		selected, seenPaths := map[string]struct{}{}, map[string]struct{}{}
		for _, p := range changedPaths {
			p = filepath.ToSlash(strings.TrimSpace(p))
			setIf(seenPaths, p != "", p, struct{}{})
			if b, ok := beforeByPath[p]; ok {
				selected[b.ObjectID] = struct{}{}
			}
			if b, ok := afterByPath[p]; ok {
				_, inSel := before[b.ObjectID]
				setIf(selected, results == nil || inSel, b.ObjectID, struct{}{})
			}
		}
		for id, b := range before {
			a, ok := after[id]
			setIf(selected, ok && b.ObservedPath != a.ObservedPath, id, struct{}{})
		}
		ledger := tryV(records.NewService(root).ReplayReadOnly(ctx))
		objects := make([]domain.ApplyReceiptObject, 0, len(selected))
		for _, id := range slices.Sorted(maps.Keys(selected)) {
			b, a := before[id], after[id]
			objects = append(objects, domain.ApplyReceiptObject{ObjectID: id, ObjectKind: "note", BeforePath: b.ObservedPath, AfterPath: a.ObservedPath, ExpectedRecordVersion: b.ExpectedRecordVersion, AfterRecordVersion: ledger.Records[id].RecordVersion, BeforeRevision: b.ExpectedContentRevision, AfterRevision: a.ExpectedContentRevision})
		}
		audit, auditErr := buildSyncManifestIdentityAudit(root, "receipt-device")
		syncReady, now := auditErr == nil && audit.Eligible, time.Now().UTC().Format(time.RFC3339Nano)
		receiptID := "apply-" + shortSyncManifestDigest(command+"\x00"+planID+"\x00"+now)
		rel := filepath.ToSlash(filepath.Join(".pinax", "receipts", receiptID+".json"))
		r := domain.ApplyReceipt{SchemaVersion: domain.ApplyReceiptSchemaVersion, ReceiptID: receiptID, Command: command, PlanID: planID, Status: status, OperationResults: results, SnapshotID: snapshotID, LedgerSeq: ledger.Version.LastSeq, ChangedPaths: slices.Sorted(maps.Keys(seenPaths)), Objects: objects, SyncReady: syncReady, SyncReason: pick(syncReady, "identity_ready", "manifest_identity_migration_required"), SavedPath: rel, CreatedAt: now}
		tryOK(writeJSONAsset(filepath.Join(root, filepath.FromSlash(rel)), r))
		return r
	})
}
func addApplyReceiptProjection(p *domain.Projection, r domain.ApplyReceipt) {
	if p != nil {
		setNonEmptyFacts(p.Facts, "receipt_id", r.ReceiptID, "ledger_seq", fmt.Sprint(r.LedgerSeq), "changed_paths", intFact(len(r.ChangedPaths)), "objects", intFact(len(r.Objects)), "sync_ready", boolFact(r.SyncReady), "sync_reason", r.SyncReason, "snapshot_id", r.SnapshotID)
		p.Evidence = append(p.Evidence, r.SavedPath)
	}
}
func managedBindingsByObject(bindings map[string]managedObjectPlanBinding) map[string]managedObjectPlanBinding {
	out := make(map[string]managedObjectPlanBinding, len(bindings))
	for _, b := range bindings {
		out[b.ObjectID] = b
	}
	return out
}
