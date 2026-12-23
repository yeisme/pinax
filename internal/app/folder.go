package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/domain"
)

const folderRegistrySchemaVersion = "pinax.folders.v1"

type FolderListRequest struct {
	VaultPath, Purpose, Under string
	IncludeEmpty              bool
	Depth                     int
}
type FolderRequest struct{ VaultPath, Path string }
type FolderOperationRequest struct {
	VaultPath, Path, TargetPath, TargetParent, Purpose, ExpectedRevision string
	DryRun, Yes, EmptyOnly, RequireSnapshot                              bool
}
type FolderRepairRequest struct {
	VaultPath string
	Plan      bool
}

func mustFolderPath(raw string) string {
	p, err := validateVaultFolderPath(raw)
	if err != nil {
		panic(appBail{err})
	}
	return p
}
func mustFolderPurpose(raw string) domain.FolderPurpose {
	p, err := normalizeFolderPurpose(raw, domain.FolderPurposeGeneric)
	if err != nil {
		panic(appBail{err})
	}
	return p
}
func (s *Service) ListFolders(_ context.Context, req FolderListRequest) (domain.Projection, error) {
	return runVault("folder.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		purpose := strings.ToLower(trimmedOr(req.Purpose, "all"))
		if !slices.Contains([]string{"all", string(domain.FolderPurposeNotes), string(domain.FolderPurposeAssets), string(domain.FolderPurposeGeneric)}, purpose) {
			return cmdErrProj("folder.list", "invalid_folder_purpose", "Unknown folder purpose", "Use notes, assets, generic, or all")
		}
		under, collectDepth := "", req.Depth
		if strings.TrimSpace(req.Under) != "" {
			under, collectDepth = mustFolderPath(req.Under), 0
		}
		filtered := make([]domain.FolderInfo, 0)
		for _, f := range must1(collectFolders(root, req.IncludeEmpty, collectDepth)) {
			underOK := under == "" || ((f.Path == under || strings.HasPrefix(f.Path, under+"/")) && (req.Depth <= 0 || folderDepth(f.Path)-folderDepth(under) <= req.Depth))
			if (purpose == "all" || purpose == string(f.Purpose)) && underOK {
				filtered = append(filtered, f)
			}
		}
		depthFact := ""
		if req.Depth > 0 {
			depthFact = intFact(req.Depth)
		}
		return okProj("folder.list", "Folders listed.", map[string]any{"folders": filtered, "purpose": purpose, "under": under, "include_empty": req.IncludeEmpty},
			"folders", intFact(len(filtered)), "filter.purpose", purpose, "include_empty", boolFact(req.IncludeEmpty), "filter.under", under, "depth", depthFact)
	})
}
func (s *Service) ShowFolder(_ context.Context, req FolderRequest) (domain.Projection, error) {
	return runVault("folder.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		folderPath := mustFolderPath(req.Path)
		folders := must1(collectFolders(root, true, 0))
		for _, f := range folders {
			if f.Path != folderPath {
				continue
			}
			children, descendants := []domain.FolderInfo{}, 0
			for _, other := range folders {
				if other.Path != folderPath && strings.HasPrefix(other.Path, folderPath+"/") {
					descendants++
					if folderDepth(other.Path)-folderDepth(folderPath) == 1 {
						children = append(children, other)
					}
				}
			}
			sort.Slice(children, func(i, j int) bool { return children[i].Path < children[j].Path })
			return okProj("folder.show", "Folder details read.", map[string]any{"folder": f, "children": children, "child_count": len(children), "descendant_count": descendants},
				"folder_path", f.Path, "purpose", string(f.Purpose), "managed_status", string(f.ManagedStatus), "exists", boolFact(f.Exists), "empty", boolFact(f.Empty),
				"note_count", intFact(f.NoteCount), "asset_count", intFact(f.AssetCount), "child_folders", intFact(len(children)), "descendant_folders", intFact(descendants))
		}
		return cmdErrProj("folder.show", "folder_not_found", "Folder not found", "Run pinax folder list --include-empty --vault <vault> to view folders")
	})
}
func (s *Service) CreateFolder(_ context.Context, req FolderOperationRequest) (domain.Projection, error) {
	return runVault("folder.create", req.VaultPath, false, func(root string) (domain.Projection, error) {
		folderPath, purpose := mustFolderPath(req.Path), mustFolderPurpose(req.Purpose)
		proj := folderPlanProjection("folder.create", "Folder create plan generated.", folderPath, purpose, req.DryRun, domain.FolderOperationPlan{Operation: "create", Path: folderPath, Purpose: purpose, DryRun: req.DryRun, Writes: !req.DryRun, Effects: []domain.PlanOperation{{Kind: "mkdir", Path: folderPath, Reason: "Create directory inside the vault", Status: plannedStatus(req.DryRun)}}})
		if req.DryRun {
			return proj, nil
		}
		target := must1(safeJoin(root, folderPath))
		exists := must1(statFolderDir(target, "Target path exists and is not a directory", "Choose another directory path or handle the existing file first"))
		if !exists {
			checkErr(os.MkdirAll(target, 0o755))
		}
		checkErr(upsertFolderRegistryEntry(root, folderPath, purpose))
		created := boolFact(!exists)
		proj.Summary, proj.Facts["created"] = "Folder created.", created
		finishFolderMutation(root, "folder.created", map[string]string{"folder_path": folderPath, "purpose": string(purpose), "created": created}, &proj)
		return proj, nil
	})
}
func (s *Service) RenameFolder(_ context.Context, req FolderOperationRequest) (domain.Projection, error) {
	return runVault("folder.rename", req.VaultPath, false, func(root string) (domain.Projection, error) {
		sourcePath, targetPath := mustFolderPath(req.Path), mustFolderPath(req.TargetPath)
		revisionBefore, snapshotID := must2(folderRenameRevision(root, sourcePath, targetPath))
		if expected := strings.TrimSpace(req.ExpectedRevision); expected != "" && expected != revisionBefore {
			e := cmdErr("revision_conflict", "Folder rename revision is stale", "Run a new dry-run and retry with its revision_before value")
			proj := domain.NewErrorProjection("folder.rename", e)
			setNonEmptyFacts(proj.Facts, "expected_revision", expected, "current_revision", revisionBefore)
			return proj, e
		}
		proj, err := applyFolderMove(root, "folder.rename", sourcePath, targetPath, req.DryRun, req.Yes, req.RequireSnapshot, "renamed")
		proj.Facts["revision_before"] = revisionBefore
		if snapshotID != "" {
			setNonEmptyFacts(proj.Facts, "snapshot_id", snapshotID, "snapshot_ref", "snapshot:"+snapshotID)
		}
		if err != nil || req.DryRun {
			return proj, err
		}
		if revisionAfter, _, revErr := folderRenameRevision(root, sourcePath, targetPath); revErr != nil {
			proj.Status, proj.Facts["revision_after_status"] = "partial", "unavailable"
		} else {
			proj.Facts["revision_after"] = revisionAfter
		}
		return proj, nil
	})
}
func (s *Service) MoveFolder(_ context.Context, req FolderOperationRequest) (domain.Projection, error) {
	return runVault("folder.move", req.VaultPath, false, func(root string) (domain.Projection, error) {
		sourcePath, targetParent := mustFolderPath(req.Path), mustFolderPath(req.TargetParent)
		if _, ok := must2(findFolderInfo(root, targetParent)); !ok {
			return cmdErrProj("folder.move", "folder_not_found", "Target parent folder not found", "Run pinax folder create <target-parent> --vault <vault> first")
		}
		return applyFolderMove(root, "folder.move", sourcePath, filepath.ToSlash(filepath.Join(targetParent, filepath.Base(sourcePath))), req.DryRun, req.Yes, req.RequireSnapshot, "moved")
	})
}
func (s *Service) AdoptFolder(_ context.Context, req FolderOperationRequest) (domain.Projection, error) {
	return runVault("folder.adopt", req.VaultPath, false, func(root string) (domain.Projection, error) {
		folderPath, purpose := mustFolderPath(req.Path), mustFolderPurpose(req.Purpose)
		if !req.DryRun && !req.Yes {
			return cmdErrProj("folder.adopt", "approval_required", "folder adopt requires --yes", "Preview first with pinax folder adopt <path> --dry-run --vault <vault> --json")
		}
		if !must1(statFolderDir(must1(safeJoin(root, folderPath)), "Target path exists and is not a directory", "Choose a directory path inside the vault")) {
			return cmdErrProj("folder.adopt", "folder_not_found", "Folder to adopt not found", "Create it first with pinax folder create, or confirm the path exists")
		}
		proj := folderPlanProjection("folder.adopt", "Folder adopt plan generated.", folderPath, purpose, req.DryRun, domain.FolderOperationPlan{Operation: "adopt", Path: folderPath, Purpose: purpose, DryRun: req.DryRun, Writes: !req.DryRun, Effects: []domain.PlanOperation{{Kind: "registry.update", Path: ".pinax/folders.json", Reason: "Adopt existing directory", Status: plannedStatus(req.DryRun)}}})
		if req.DryRun {
			return proj, nil
		}
		checkErr(upsertFolderRegistryEntry(root, folderPath, purpose))
		proj.Summary, proj.Facts["adopted"] = "Folder adopted.", "true"
		finishFolderMutation(root, "folder.adopted", map[string]string{"folder_path": folderPath, "purpose": string(purpose)}, &proj)
		return proj, nil
	})
}
func (s *Service) DeleteFolder(_ context.Context, req FolderOperationRequest) (domain.Projection, error) {
	return runVault("folder.delete", req.VaultPath, false, func(root string) (domain.Projection, error) {
		folderPath := mustFolderPath(req.Path)
		if !req.EmptyOnly {
			return cmdErrProj("folder.delete", "empty_only_required", "folder delete currently requires --empty-only", "Pinax currently only deletes empty directories; move the contents first, then retry")
		}
		if !req.DryRun && !req.Yes {
			return cmdErrProj("folder.delete", "approval_required", "folder delete requires --yes", "Preview first with pinax folder delete <path> --empty-only --dry-run --vault <vault> --json")
		}
		if req.RequireSnapshot && !req.DryRun && !hasVersionSnapshot(root) {
			return folderSnapshotRequiredProjection("folder.delete", root)
		}
		target := must1(safeJoin(root, folderPath))
		exists := must1(statFolderDir(target, "Target path exists and is not a directory", "Choose a directory path inside the vault"))
		if exists {
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				return cmdErrProj("folder.delete", "folder_not_empty", "Folder is not empty and cannot be deleted with empty-only", "Move or delete folder contents, then retry pinax folder delete --empty-only")
			}
		}
		if _, known := must2(findFolderInfo(root, folderPath)); !exists && !known {
			return cmdErrProj("folder.delete", "folder_not_found", "Folder not found", "Run pinax folder list --include-empty --vault <vault> to view folders")
		}
		proj, _ := okProj("folder.delete", "Folder delete plan generated.", map[string]any{"plan": domain.FolderOperationPlan{Operation: "delete", Path: folderPath, DryRun: req.DryRun, Writes: !req.DryRun, Effects: []domain.PlanOperation{{Kind: "rmdir", Path: folderPath, Reason: "Delete empty directory", Status: plannedStatus(req.DryRun)}}}},
			"folder_path", folderPath, "dry_run", boolFact(req.DryRun), "writes", boolFact(!req.DryRun), "empty_only", boolFact(req.EmptyOnly), "requires_snapshot", "true")
		if req.DryRun {
			return proj, nil
		}
		if exists {
			checkErr(os.Remove(target))
		}
		removed := 0
		checkErr(mutateFolderRegistry(root, func(reg *domain.FolderRegistry) {
			kept := reg.Folders[:0]
			for _, r := range reg.Folders {
				if r.Path == folderPath || strings.HasPrefix(r.Path, folderPath+"/") {
					removed++
				} else {
					kept = append(kept, r)
				}
			}
			reg.Folders = kept
		}))
		proj.Summary = "Folder deleted."
		setNonEmptyFacts(proj.Facts, "deleted", boolFact(exists), "removed_registry", intFact(removed))
		finishFolderMutation(root, "folder.deleted", map[string]string{"folder_path": folderPath, "deleted": boolFact(exists)}, &proj)
		return proj, nil
	})
}
func (s *Service) RepairFolders(_ context.Context, req FolderRepairRequest) (domain.Projection, error) {
	if !req.Plan {
		return cmdErrProj("folder.repair", "plan_required", "folder repair currently requires --plan", "Use pinax folder repair --plan --vault <vault>")
	}
	return runVault("folder.repair", req.VaultPath, false, func(root string) (domain.Projection, error) {
		type folderRepairIssue struct {
			Code      string `json:"code"`
			Path      string `json:"path"`
			Message   string `json:"message"`
			Operation string `json:"operation"`
		}
		issues, ops := []folderRepairIssue{}, []domain.PlanOperation{}
		for _, f := range must1(collectFolders(root, true, 0)) {
			if f.ManagedStatus == domain.ManagedStatusManaged && !f.Exists {
				issues = append(issues, folderRepairIssue{"managed_folder_missing", f.Path, "Managed directory in registry does not exist", "registry.remove"})
				ops = append(ops, domain.PlanOperation{Kind: "registry.remove", Path: f.Path, Reason: "Managed directory is missing", Status: "manual_review", Evidence: []string{".pinax/folders.json"}})
			}
			if f.ManagedStatus == domain.ManagedStatusAdoptable && f.Exists {
				issues = append(issues, folderRepairIssue{"folder_adoptable", f.Path, "Directory exists but is not adopted by the folder registry", "folder.adopt"})
				ops = append(ops, domain.PlanOperation{Kind: "folder.adopt", Path: f.Path, Reason: "Normalize folder metadata and hooks", Status: "manual_review"})
			}
		}
		return projWith("folder.repair", "Folder repair plan generated.", map[string]any{"issues": issues, "plan": domain.FolderOperationPlan{Operation: "repair", DryRun: true, Writes: false, Effects: ops}},
			[]string{".pinax/folders.json"}, nil, "issues", intFact(len(issues)), "planned", intFact(len(ops)), "writes", "false", "dry_run", "true")
	})
}
func applyFolderMove(root, command, sourcePath, targetPath string, dryRun, yes, requireSnapshot bool, appliedFact string) (domain.Projection, error) {
	return runProj(command, func() (domain.Projection, error) {
		if sourcePath == targetPath || strings.HasPrefix(targetPath, sourcePath+"/") {
			return cmdErrProj(command, "invalid_folder_target", "Folder target path is invalid", "Choose a different directory and do not move it under itself")
		}
		if !dryRun && !yes {
			return cmdErrProj(command, "approval_required", "folder write requires --yes", fmt.Sprintf("Preview first with pinax %s %s %s --dry-run --vault <vault> --json", strings.ReplaceAll(command, ".", " "), sourcePath, targetPath))
		}
		if requireSnapshot && !dryRun && !hasVersionSnapshot(root) {
			return folderSnapshotRequiredProjection(command, root)
		}
		sourceInfo, known := must2(findFolderInfo(root, sourcePath))
		source, target := must1(safeJoin(root, sourcePath)), must1(safeJoin(root, targetPath))
		sourceExists := must1(statFolderDir(source, "Source path exists and is not a directory", "Choose a directory path inside the vault"))
		if !sourceExists && !known {
			return cmdErrProj(command, "folder_not_found", "Folder not found", "Run pinax folder list --include-empty --vault <vault> to view folders")
		}
		if _, err := os.Stat(target); err == nil {
			return cmdErrProj(command, "folder_path_conflict", "Target folder already exists", "Choose another target path or handle the existing directory first")
		} else if !errors.Is(err, os.ErrNotExist) {
			return errProj(command, err)
		}
		verb := map[bool]string{true: "rename", false: "move"}[command == "folder.rename"]
		proj, _ := okProj(command, "Folder "+verb+" plan generated.", map[string]any{"plan": domain.FolderOperationPlan{Operation: strings.TrimPrefix(command, "folder."), Path: sourcePath, Target: targetPath, Purpose: sourceInfo.Purpose, DryRun: dryRun, Writes: !dryRun, Effects: []domain.PlanOperation{{Kind: "rename", Path: sourcePath, Target: targetPath, Reason: "Move directory inside the vault", Status: plannedStatus(dryRun)}}}},
			"folder_path", sourcePath, "target_path", targetPath, "dry_run", boolFact(dryRun), "writes", boolFact(!dryRun), "requires_snapshot", "true", "purpose", string(sourceInfo.Purpose))
		if dryRun {
			return proj, nil
		}
		updatedNotes := must1(rewriteMovedFolderNoteMetadata(root, sourcePath, targetPath))
		if sourceExists {
			checkErr(os.MkdirAll(filepath.Dir(target), 0o755))
			checkErr(os.Rename(source, target))
		}
		checkErr(mutateFolderRegistry(root, func(reg *domain.FolderRegistry) {
			now, found := time.Now().UTC().Format(time.RFC3339), false
			for i, cur := range reg.Folders {
				if cur.Path != sourcePath && !strings.HasPrefix(cur.Path, sourcePath+"/") {
					continue
				}
				cur.Path, cur.UpdatedAt = targetPath+strings.TrimPrefix(cur.Path, sourcePath), now
				if cur.ManagedStatus == "" {
					cur.ManagedStatus = domain.ManagedStatusManaged
				}
				if cur.Purpose == "" {
					cur.Purpose = sourceInfo.Purpose
				}
				reg.Folders[i], found = cur, true
			}
			if !found {
				p := sourceInfo.Purpose
				if p == "" {
					p = domain.FolderPurposeGeneric
				}
				upsertFolderRecord(reg, domain.FolderRecord{Path: targetPath, Purpose: p, ManagedStatus: domain.ManagedStatusManaged, CreatedAt: now, UpdatedAt: now})
			}
		}))
		proj.Summary = "Folder " + appliedFact + "."
		setNonEmptyFacts(proj.Facts, appliedFact, "true", "updated_notes", intFact(updatedNotes))
		finishFolderMutation(root, command, map[string]string{"folder_path": sourcePath, "target_path": targetPath}, &proj)
		return proj, nil
	})
}
func statFolderDir(path, conflictMsg, conflictHint string) (bool, error) {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return false, cmdErr("folder_path_conflict", conflictMsg, conflictHint)
		}
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}
func folderPlanProjection(command, summary, folderPath string, purpose domain.FolderPurpose, dryRun bool, plan domain.FolderOperationPlan) domain.Projection {
	proj, _ := okProj(command, summary, map[string]any{"plan": plan}, "folder_path", folderPath, "purpose", string(purpose), "dry_run", boolFact(dryRun), "writes", boolFact(!dryRun), "managed_status", string(domain.ManagedStatusManaged))
	return proj
}
func mutateFolderRegistry(root string, fn func(*domain.FolderRegistry)) error {
	reg, err := loadFolderRegistry(root)
	if err != nil {
		return err
	}
	fn(&reg)
	return saveFolderRegistry(root, reg)
}
func upsertFolderRegistryEntry(root, folderPath string, purpose domain.FolderPurpose) error {
	return mutateFolderRegistry(root, func(reg *domain.FolderRegistry) {
		now := time.Now().UTC().Format(time.RFC3339)
		upsertFolderRecord(reg, domain.FolderRecord{Path: folderPath, Purpose: purpose, ManagedStatus: domain.ManagedStatusManaged, CreatedAt: now, UpdatedAt: now})
	})
}
func finishFolderMutation(root, event string, eventFields map[string]string, proj *domain.Projection) {
	proj.Evidence = []string{".pinax/folders.json"}
	appendEventWarned(root, event, "success", eventFields)
	if err := refreshIndex(root); err != nil {
		proj.Status, proj.Facts["index_status"] = "partial", "stale"
		proj.Actions = append(proj.Actions, act("rebuild_index", fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(root))))
		return
	}
	proj.Facts["index_updated"] = "true"
}
func folderSnapshotRequiredProjection(command, root string) (domain.Projection, error) {
	e := cmdErr("snapshot_required", "High-risk folder changes require an explicit version snapshot", fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote("snapshot before folder change")))
	proj := domain.NewErrorProjection(command, e)
	proj.Actions = []domain.Action{act("snapshot", e.Hint)}
	return proj, e
}
func rewriteMovedFolderNoteMetadata(root, sourcePath, targetPath string) (int, error) {
	updated, now := 0, time.Now().UTC().Format(time.RFC3339)
	err := runErr(func() error {
		for _, note := range must1(scanNotes(root)) {
			cur := strings.Trim(filepath.ToSlash(note.Folder), "/")
			if !folderContainsPath(sourcePath, note.Path) || (cur != sourcePath && !strings.HasPrefix(cur, sourcePath+"/")) {
				continue
			}
			path := must1(safeJoin(root, note.Path))
			content := string(must1(os.ReadFile(path)))
			meta, _ := splitFrontmatter(content)
			meta["folder"], meta["updated_at"] = targetPath+strings.TrimPrefix(cur, sourcePath), now
			next, _ := patchFrontmatterFields(content, meta)
			checkErr(commitNoteContent(path, path, next))
			updated++
		}
		return nil
	})
	return updated, err
}
func collectFolders(root string, includeEmpty bool, maxDepth int) ([]domain.FolderInfo, error) {
	var result []domain.FolderInfo
	err := runErr(func() error {
		folders := map[string]domain.FolderInfo{}
		for _, r := range must1(loadFolderRegistry(root)).Folders {
			if r.Path != "" {
				folders[r.Path] = domain.FolderInfo{Path: r.Path, Purpose: r.Purpose, ManagedStatus: r.ManagedStatus, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Depth: folderDepth(r.Path)}
			}
		}
		checkErr(filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				if path == root {
					return nil
				}
				if shouldSkipVaultWalkDir(entry.Name()) {
					return filepath.SkipDir
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				fp := filepath.ToSlash(rel)
				if maxDepth > 0 && folderDepth(fp) > maxDepth {
					return filepath.SkipDir
				}
				info := folders[fp]
				entries, _ := os.ReadDir(path)
				info.Path, info.Exists, info.Empty, info.Depth = fp, true, len(entries) == 0, folderDepth(fp)
				if info.ManagedStatus == "" {
					info.ManagedStatus = domain.ManagedStatusAdoptable
				}
				folders[fp] = info
				return nil
			}
			if !strings.EqualFold(filepath.Ext(path), ".md") {
				if rel, err := filepath.Rel(root, filepath.Dir(path)); err == nil && rel != "." {
					fp := filepath.ToSlash(rel)
					info := folders[fp]
					if info.Path == "" {
						info.Path, info.Depth, info.ManagedStatus = fp, folderDepth(fp), domain.ManagedStatusAdoptable
					}
					info.AssetCount++
					folders[fp] = info
				}
			}
			return nil
		}))
		for _, note := range must1(scanNotes(root)) {
			for p, info := range folders {
				if folderContainsPath(p, note.Path) {
					info.NoteCount++
					folders[p] = info
				}
			}
		}
		result = make([]domain.FolderInfo, 0, len(folders))
		for _, info := range folders {
			if info.Path == "" {
				continue
			}
			if !info.Exists {
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(info.Path))); err == nil {
					info.Exists = true
				}
			}
			if info.ManagedStatus == "" {
				info.ManagedStatus = domain.ManagedStatusAdoptable
			}
			if info.Purpose == "" {
				switch {
				case info.NoteCount > 0 || info.Path == "notes" || strings.HasPrefix(info.Path, "notes/"):
					info.Purpose = domain.FolderPurposeNotes
				case info.AssetCount > 0 || info.Path == "assets" || strings.HasPrefix(info.Path, "assets/"):
					info.Purpose = domain.FolderPurposeAssets
				default:
					info.Purpose = domain.FolderPurposeGeneric
				}
			}
			if includeEmpty || info.NoteCount > 0 || info.AssetCount > 0 {
				result = append(result, info)
			}
		}
		sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
		return nil
	})
	return result, err
}
func loadFolderRegistry(root string) (domain.FolderRegistry, error) {
	fallback := domain.FolderRegistry{SchemaVersion: folderRegistrySchemaVersion, Folders: []domain.FolderRecord{}}
	reg, ok, err := readJSONFileOptional(filepath.Join(root, ".pinax", "folders.json"), fallback)
	if err != nil || !ok {
		return fallback, err
	}
	reg.SchemaVersion = trimmedOr(reg.SchemaVersion, folderRegistrySchemaVersion)
	cleaned := make([]domain.FolderRecord, 0, len(reg.Folders))
	for _, r := range reg.Folders {
		p, pErr := validateVaultFolderPath(r.Path)
		if pErr != nil {
			continue
		}
		purpose, puErr := normalizeFolderPurpose(string(r.Purpose), domain.FolderPurposeGeneric)
		if puErr != nil {
			purpose = domain.FolderPurposeGeneric
		}
		r.Path, r.Purpose = p, purpose
		if r.ManagedStatus == "" {
			r.ManagedStatus = domain.ManagedStatusManaged
		}
		cleaned = append(cleaned, r)
	}
	reg.Folders = cleaned
	return reg, nil
}
func saveFolderRegistry(root string, registry domain.FolderRegistry) error {
	registry.SchemaVersion = folderRegistrySchemaVersion
	sort.Slice(registry.Folders, func(i, j int) bool { return registry.Folders[i].Path < registry.Folders[j].Path })
	return writeJSONAsset(filepath.Join(root, ".pinax", "folders.json"), registry)
}
func upsertFolderRecord(registry *domain.FolderRegistry, next domain.FolderRecord) {
	for i, cur := range registry.Folders {
		if cur.Path == next.Path {
			next.CreatedAt = trimmedOr(cur.CreatedAt, next.CreatedAt)
			registry.Folders[i] = next
			return
		}
	}
	registry.Folders = append(registry.Folders, next)
}
func findFolderInfo(root, folderPath string) (domain.FolderInfo, bool, error) {
	folders, err := collectFolders(root, true, 0)
	if err != nil {
		return domain.FolderInfo{}, false, err
	}
	for _, f := range folders {
		if f.Path == folderPath {
			return f, true, nil
		}
	}
	return domain.FolderInfo{}, false, nil
}
func validateVaultFolderPath(raw string) (string, *domain.CommandError) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", cmdErr("folder_path_required", "folder path cannot be empty", "pinax folder create <path> --vault <vault>")
	}
	unsafe := cmdErr("unsafe_folder_path", "folder path must be a safe relative directory inside the vault", "Use a path like spaces/research, notes/work, or assets/images")
	if filepath.IsAbs(value) || strings.ContainsRune(value, '\x00') {
		return "", unsafe
	}
	clean := filepath.ToSlash(filepath.Clean(value))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", unsafe
	}
	for _, part := range strings.Split(clean, "/") {
		if part == "" || part == "." || part == ".." || part == ".pinax" || part == ".git" {
			return "", unsafe
		}
	}
	return clean, nil
}
func normalizeFolderPurpose(raw string, fallback domain.FolderPurpose) (domain.FolderPurpose, *domain.CommandError) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return fallback, nil
	}
	switch domain.FolderPurpose(v) {
	case domain.FolderPurposeNotes, domain.FolderPurposeAssets, domain.FolderPurposeGeneric:
		return domain.FolderPurpose(v), nil
	default:
		return "", cmdErr("invalid_folder_purpose", "Unknown folder purpose", "Use notes, assets, or generic")
	}
}
func folderDepth(path string) int {
	if p := strings.Trim(filepath.ToSlash(path), "/"); p != "" {
		return strings.Count(p, "/") + 1
	}
	return 0
}
func folderContainsPath(folderPath, objectPath string) bool {
	fp, op := strings.Trim(filepath.ToSlash(folderPath), "/"), strings.Trim(filepath.ToSlash(objectPath), "/")
	return op == fp || strings.HasPrefix(op, fp+"/")
}
func plannedStatus(dryRun bool) string {
	return map[bool]string{true: "planned", false: "applied"}[dryRun]
}
