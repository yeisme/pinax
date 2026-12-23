package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yeisme/pinax/internal/app/syncdaemon"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
	"go.yaml.in/yaml/v3"
)

type ScopedOrganizeRequest struct {
	VaultPath string
	NoteRefs  []string
	Save      bool
}

func scopedOrganizeError(code string) error {
	return cmdErr(code, "Selected organization requires an unchanged, unambiguous selection and unoccupied targets", "Inspect the original plan, then generate and review a new plan with explicit --note selections")
}
func selectedOrganizeNotes(root string, refs []string) ([]domain.Note, error) {
	if len(refs) == 0 || len(refs) > 100 {
		return nil, scopedOrganizeError("organize_selection_invalid")
	}
	notes, err := scanNotes(root)
	if err != nil {
		return nil, err
	}
	idCount := make(map[string]int, len(notes))
	for _, n := range notes {
		idCount[n.ID]++
	}
	selected := map[string]domain.Note{}
	for _, ref := range refs {
		if ref == "" || ref != strings.TrimSpace(ref) || filepath.IsAbs(ref) || strings.Contains(ref, "\\") || filepath.ToSlash(filepath.Clean(ref)) != ref || ref == ".." || strings.HasPrefix(ref, "../") {
			return nil, scopedOrganizeError("organize_selection_invalid")
		}
		var matches []domain.Note
		for _, n := range notes {
			if n.ID == ref || n.Path == ref || strings.TrimPrefix(n.Path, "notes/") == ref {
				matches = append(matches, n)
			}
		}
		if len(matches) != 1 {
			return nil, scopedOrganizeError("organize_selection_invalid")
		}
		n := matches[0]
		if identity.Classify(n.ID) != identity.IDClassCanonical {
			return nil, cmdErr("organize_identity_required", "Selected notes require canonical identity", "Run pinax record adopt --plan on the vault owner; planning never adopts notes")
		}
		reservedRoot := !strings.Contains(n.Path, "/") && !isOrganizeRootNoteCandidate(n.Path)
		if idCount[n.ID] != 1 || reservedRoot || isSystemIndexNote(n) || isSystemJournalNote(n) || n.Status == "archived" || n.Status == "discarded" || n.Status == "system" {
			return nil, scopedOrganizeError("organize_selection_invalid")
		}
		if err := collaborationSafePath(root, n.Path); err != nil {
			return nil, err
		}
		selected[n.ID] = n
	}
	if len(selected) > 20 {
		return nil, scopedOrganizeError("organize_selection_invalid")
	}
	out := make([]domain.Note, 0, len(selected))
	for _, n := range selected {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
func (s *Service) PlanScopedOrganize(ctx context.Context, req ScopedOrganizeRequest) (domain.Projection, error) {
	return runVault("organize.plan", req.VaultPath, false, func(root string) (domain.Projection, error) {
		selected, plan, bindings := must1(selectedOrganizeNotes(root, req.NoteRefs)), must1(buildOrganizePlan(root, true)), must1(managedNotePlanBindings(ctx, root))
		paths := map[string]bool{}
		var cmdBuf strings.Builder
		cmdBuf.WriteString("pinax organize plan --vault " + shellQuote(root))
		plan.SourceFacts = map[string]string{"selected": intFact(len(selected))}
		for _, n := range selected {
			b := bindings[n.Path]
			plan.Selection = append(plan.Selection, domain.OrganizeSelection{ObjectID: n.ID, ObservedPath: n.Path, ExpectedRecordVersion: b.ExpectedRecordVersion, ExpectedContentRevision: b.ExpectedContentRevision})
			plan.SourceFacts[n.ID], paths[n.Path] = b.ExpectedContentRevision.Hash, true
			cmdBuf.WriteString(" --note " + shellQuote(n.ID))
		}
		ops := make([]domain.OrganizeOperation, 0, len(plan.Operations))
		plan.SchemaVersion, plan.SourceCommand = domain.ScopedOrganizePlanSchema, cmdBuf.String()
		plan.PlanID += "-" + shortSyncManifestDigest(strings.Join(req.NoteRefs, "\x00"))
		for _, op := range plan.Operations {
			if paths[op.Path] {
				op.OperationID = organizeOperationID(plan.PlanID, domain.PlanOperation{Kind: op.Kind, Path: op.Path, Target: op.Target})
				ops = append(ops, op)
			}
		}
		plan.Operations = ops
		action := act("save", plan.SourceCommand+" --save")
		if req.Save {
			checkErr(saveScopedOrganizePlan(root, &plan))
			action = act("inspect", "pinax pipeline show "+shellQuote(plan.PlanID)+" --vault "+shellQuote(root))
		}
		return projWith("organize.plan", "Selected organization preview; only explicitly selected objects may change.", plan, nil, []domain.Action{action},
			"schema_version", plan.SchemaVersion, "plan_id", plan.PlanID, "selected", intFact(len(plan.Selection)), "operations", intFact(len(plan.Operations)), "local_write", boolFact(req.Save), "remote_write", "false", "saved_path", plan.SavedPath)
	})
}
func saveScopedOrganizePlan(root string, plan *domain.OrganizePlan) error {
	if !paneRefPattern.MatchString(plan.PlanID) {
		return scopedOrganizeError("organize_plan_schema_invalid")
	}
	rel := filepath.ToSlash(filepath.Join(".pinax", "organize-plans", plan.PlanID+".json"))
	if err := collaborationSafePath(root, rel); err != nil {
		return err
	}
	plan.SavedPath = rel
	return writeJSONAsset(filepath.Join(root, rel), plan)
}
func validateScopedOrganizePlan(ctx context.Context, root string, plan *domain.OrganizePlan) error {
	if plan.Status != "planned" {
		return scopedOrganizeError("organize_plan_not_planned")
	}
	if plan.SchemaVersion != domain.ScopedOrganizePlanSchema || plan.SnapshotID != "" || len(plan.OperationResults) > 0 || plan.VaultRoot != root || len(plan.Selection) == 0 || len(plan.Selection) > 20 {
		return scopedOrganizeError("organize_selection_invalid")
	}
	if expires, err := time.Parse(time.RFC3339, plan.ExpiresAt); err != nil || time.Now().UTC().After(expires) {
		return scopedOrganizeError("plan_stale")
	}
	refs, seen := make([]string, 0, len(plan.Selection)), map[string]domain.OrganizeSelection{}
	for _, item := range plan.Selection {
		if _, ok := seen[item.ObjectID]; ok || item.ExpectedContentRevision.Hash == "" {
			return scopedOrganizeError("organize_selection_invalid")
		}
		seen[item.ObjectID], refs = item, append(refs, item.ObjectID)
	}
	if _, err := selectedOrganizeNotes(root, refs); err != nil {
		return scopedOrganizeError("plan_stale")
	}
	current := map[string]string{}
	for _, item := range plan.Selection {
		path, err := resolveBoundPlanObject(ctx, root, item.ObjectID, item.ObservedPath, item.ExpectedContentRevision)
		if err != nil {
			return err
		}
		current[item.ObjectID] = path
	}
	targets, opIDs := map[string]bool{}, map[string]bool{}
	for i := range plan.Operations {
		op := &plan.Operations[i]
		item, ok := seen[op.ObjectID]
		if !ok || opIDs[op.OperationID] || op.OperationID == "" || (op.Path != item.ObservedPath && op.Path != current[op.ObjectID]) || op.ObservedPath != item.ObservedPath || op.ExpectedContentRevision != item.ExpectedContentRevision || (op.Mode != "automatic" && op.Mode != "manual_review") {
			return scopedOrganizeError("organize_selection_invalid")
		}
		opIDs[op.OperationID], op.Path = true, current[op.ObjectID]
		if op.Mode == "manual_review" || op.Status != "planned" {
			continue
		}
		switch op.Kind {
		case "tag_patch":
			if _, err := normalizeTagsForWrite(strings.Split(op.Target, ",")); err != nil {
				return err
			}
		case "status_patch":
			if op.Target != "active" {
				return scopedOrganizeError("organize_selection_invalid")
			}
		case "move":
			if targets[op.Target] {
				return scopedOrganizeError("note_path_conflict")
			}
			targets[op.Target] = true
			if err := scopedMoveTarget(root, op.Target); err != nil {
				return err
			}
		default:
			return scopedOrganizeError("organize_selection_invalid")
		}
	}
	return nil
}
func scopedMoveTarget(root, target string) error {
	if target == "" || filepath.IsAbs(target) || filepath.ToSlash(filepath.Clean(target)) != target {
		return scopedOrganizeError("organize_selection_invalid")
	}
	if err := collaborationSafePath(root, target); err != nil {
		return err
	}
	path, err := safeJoin(root, target)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(path); err == nil {
		return scopedOrganizeError("note_path_conflict")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
func (s *Service) applyScopedOrganize(ctx context.Context, root string, req ApplyRequest, plan domain.OrganizePlan) (domain.Projection, error) {
	const command = "organize.apply"
	return runProj(command, func() (domain.Projection, error) {
		if req.AllowStale {
			return errProj(command, scopedOrganizeError("scoped_plan_override_forbidden"))
		}
		checkErr(validateScopedOrganizePlan(ctx, root, &plan))
		for _, rel := range []string{".pinax/sync/operation.lock", ".pinax/records", ".pinax/receipts", ".pinax/organize-plans", ".pinax/version/snapshots", ".pinax/version/objects", ".pinax/last_snapshot"} {
			checkErr(collaborationSafePath(root, rel))
		}
		lock := must1(syncdaemon.AcquireOperationLock(root, command))
		defer lock.Release()
		plan = must1(loadOrganizePlan(root, req.PlanID))
		checkErr(validateScopedOrganizePlan(ctx, root, &plan))
		beforeByPath := must1(managedNotePlanBindings(ctx, root))
		before, current := map[string]managedObjectPlanBinding{}, map[string]managedObjectPlanBinding{}
		for _, item := range plan.Selection {
			for _, b := range beforeByPath {
				if b.ObjectID == item.ObjectID {
					b.ExpectedContentRevision = item.ExpectedContentRevision
					before[item.ObjectID], current[item.ObjectID] = b, b
				}
			}
		}
		snapshot := must1(s.VersionSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: defaultString(req.SnapshotMessage, "Before selected organization "+plan.PlanID)}))
		if plan.SnapshotID = snapshot.Facts["snapshot_id"]; plan.SnapshotID == "" {
			return errProj(command, scopedOrganizeError("snapshot_required"))
		}
		plan.Status = "applying"
		for _, op := range plan.Operations {
			plan.OperationResults = append(plan.OperationResults, domain.OrganizeOperationResult{OperationID: op.OperationID, ObjectID: op.ObjectID, Status: "pending"})
		}
		checkErr(saveScopedOrganizePlan(root, &plan))
		changed, applied := []string{}, 0
		var err error
		for i, op := range plan.Operations {
			res := &plan.OperationResults[i]
			if op.Mode == "manual_review" || op.Status != "planned" {
				res.Status = "skipped"
				continue
			}
			b := current[op.ObjectID]
			path, opErr := resolveBoundPlanObject(ctx, root, b.ObjectID, b.ObservedPath, b.ExpectedContentRevision)
			if opErr == nil {
				opErr = firstErr(ctx.Err(), collaborationSafePath(root, path))
			}
			if opErr == nil {
				op.Path = path
				changed = append(changed, path)
				if op.Kind == "move" {
					changed = append(changed, op.Target)
					opErr = runErr(func() error {
						checkErr(scopedMoveTarget(root, op.Target))
						source, target := must1(safeJoin(root, path)), must1(safeJoin(root, op.Target))
						checkErr(os.MkdirAll(filepath.Dir(target), 0o755))
						if os.Link(source, target) != nil {
							return scopedOrganizeError("organize_move_failed")
						}
						if os.Remove(source) != nil {
							return scopedOrganizeError("organize_move_incomplete")
						}
						b.ObservedPath = op.Target
						note := parseNote(op.Target, string(must1(os.ReadFile(target))))
						if note.ID != op.ObjectID {
							return scopedOrganizeError("plan_stale")
						}
						_, e := appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMoved, plan.PlanID+":"+op.OperationID, note, path)
						return e
					})
				} else {
					opErr = applyOrganizeMetadataOperation(root, domain.PlanOperation{Kind: op.Kind, Path: path, Target: op.Target})
				}
			}
			if opErr == nil {
				b.ExpectedContentRevision, opErr = fileContentRevision(root, b.ObservedPath)
				current[op.ObjectID] = b
			}
			if opErr != nil {
				res.Status, res.ErrorCode = "failed", defaultString(domain.ErrorCode(opErr), "organize_operation_failed")
				if (op.Kind == "move" && b.ObservedPath == op.Target) || domain.ErrorCode(opErr) == "organize_move_incomplete" {
					res.Status = "reconcile_required"
				}
				err = opErr
				break
			}
			res.Status = "applied"
			applied++
			if err = saveScopedOrganizePlan(root, &plan); err != nil {
				break
			}
		}
		plan.Status = "applied"
		if err != nil {
			plan.Status = map[bool]string{true: "partial", false: "failed"}[len(changed) > 0]
		}
		p, _ := projWith(command, "Selected organization finished; inspect the original plan before further changes.", nil, nil,
			acts("inspect", "pinax pipeline show "+shellQuote(plan.PlanID)+" --vault "+shellQuote(root), "history", "pinax version history --vault "+shellQuote(root), "refresh_index", "pinax index refresh --vault "+shellQuote(root)),
			"plan_id", plan.PlanID, "snapshot_id", plan.SnapshotID, "applied", intFact(applied), "local_write", "true", "remote_write", "false", "index_status", "not_refreshed")
		receipt, receiptErr := writeObjectApplyReceiptOutcome(context.WithoutCancel(ctx), root, command, plan.PlanID, plan.SnapshotID, before, changed, plan.Status, plan.OperationResults)
		if err != nil {
			p.Facts["changed_paths_status"] = "potential"
		}
		if receiptErr == nil {
			addApplyReceiptProjection(&p, receipt)
		} else if plan.Status == "applied" {
			plan.Status = "partial"
		}
		stateErr := saveScopedOrganizePlan(root, &plan)
		if receiptErr != nil || stateErr != nil {
			if stateErr != nil && plan.Status == "applied" {
				plan.Status = "partial"
			}
			err, p.Facts["evidence_complete"] = scopedOrganizeError("organize_evidence_incomplete"), "false"
		} else {
			p.Facts["evidence_complete"] = "true"
		}
		if err != nil {
			p.Status = map[bool]string{true: "partial", false: "failed"}[len(changed) > 0]
			p.Error = cmdErr(defaultString(domain.ErrorCode(err), "organize_operation_failed"), "Organization did not complete cleanly; inspect the original plan and snapshot, do not retry it", "")
		}
		p.Data = map[string]any{"plan_id": plan.PlanID, "status": plan.Status, "operation_results": plan.OperationResults, "receipt": receipt}
		return p, err
	})
}
func patchTagMetadata(content, tags, updatedAt string) (string, error) {
	patched, err := patchSingleLineMetadata(content, map[string]string{"tags": tags, "updated_at": updatedAt})
	if err != nil {
		return "", collaborationError("frontmatter_unsupported", "Tag metadata cannot be changed losslessly; repair it with the owner first")
	}
	return patched, nil
}
func patchSingleLineMetadata(content string, fields map[string]string) (string, error) {
	reject := func() (string, error) {
		return "", collaborationError("frontmatter_unsupported", "Editor metadata cannot be changed losslessly")
	}
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) || !strings.HasPrefix(content, "---\n") {
		return reject()
	}
	lines, end, bytes := strings.SplitAfter(content, "\n"), -1, 0
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---\n" || lines[i] == "---" {
			end = i
			break
		}
		if strings.HasPrefix(lines[i], "---") || strings.HasPrefix(lines[i], "...") {
			return reject()
		}
		if bytes += len(lines[i]); bytes > 64*1024 {
			return reject()
		}
	}
	if end < 0 {
		return reject()
	}
	front := strings.Join(lines[1:end], "")
	if strings.ContainsAny(front, "\r\u0085\u2028\u2029") {
		return reject()
	}
	var doc yaml.Node
	budget := 4096
	if yaml.Unmarshal([]byte(front), &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || doc.Content[0].Style&yaml.FlowStyle != 0 || !safeTagYAML(&doc, 0, &budget) {
		return reject()
	}
	seen, root := map[string]bool{}, doc.Content[0]
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		replacement, ok := fields[key.Value]
		if !ok {
			continue
		}
		if key.Tag != "!!str" || key.Style != 0 || key.Column != 1 || key.Line != value.Line || key.Line < 1 || key.Line >= end || value.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return reject()
		}
		var single yaml.Node
		if yaml.Unmarshal([]byte(lines[key.Line]), &single) != nil || len(single.Content) != 1 || single.Content[0].Kind != yaml.MappingNode || len(single.Content[0].Content) != 2 || !sameTagYAML(single.Content[0].Content[1], value) {
			return reject()
		}
		comment := ""
		if c := firstNonEmpty(value.LineComment, key.LineComment); c != "" {
			comment = " " + c
		}
		lines[key.Line], seen[key.Value] = key.Value+": "+replacement+comment+"\n", true
	}
	var additions strings.Builder
	for _, key := range orderedFrontmatterKeys(fields) {
		if !seen[key] {
			additions.WriteString(key + ": " + fields[key] + "\n")
		}
	}
	return strings.Join(lines[:end], "") + additions.String() + strings.Join(lines[end:], ""), nil
}
func safeTagYAML(node *yaml.Node, depth int, budget *int) bool {
	*budget--
	if *budget < 0 || depth > 32 || node.Anchor != "" || node.Kind == yaml.AliasNode || node.Tag == "!!merge" {
		return false
	}
	if node.Kind == yaml.MappingNode {
		if len(node.Content)%2 != 0 {
			return false
		}
		seen := map[string]bool{}
		for i := 0; i < len(node.Content); i += 2 {
			if key := node.Content[i]; key.Kind != yaml.ScalarNode || seen[key.Value] {
				return false
			} else {
				seen[key.Value] = true
			}
		}
	}
	for _, child := range node.Content {
		if !safeTagYAML(child, depth+1, budget) {
			return false
		}
	}
	return true
}
func sameTagYAML(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value || a.Style != b.Style || len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !sameTagYAML(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}
