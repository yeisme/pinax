package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/domain"
)

const tombstonesRel = ".pinax/records/tombstones.json"

type TrashRequest struct {
	VaultPath, ObjectRef string
	DryRun, Hard, Yes    bool
}
type ProjectDeleteRequest struct {
	VaultPath, Project string
	Yes                bool
}
type ProjectSubprojectDeleteRequest struct {
	VaultPath, Project, Subproject string
	Yes                            bool
}
type remoteTrashDeleteMarker struct{ ObjectKind, ObjectID, TombstoneID, DeletedAt string }
type remoteTrashDeleteResult struct {
	Applied  bool
	Conflict *domain.SyncConflictEntry
}

func (s *Service) TrashList(_ context.Context, req TrashRequest) (domain.Projection, error) {
	return runVault("trash.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		entries := make([]domain.Tombstone, 0)
		for _, ts := range must1(loadTrashTombstones(root)) {
			if ts.RestoredAt == "" {
				entries = append(entries, ts)
			}
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].DeletedAt > entries[j].DeletedAt })
		proj, _ := projWith("trash.list", "Trash entries listed.", map[string]any{"entries": entries}, []string{tombstonesRel},
			[]domain.Action{act("restore", fmt.Sprintf("pinax trash restore <object> --vault %s --json", shellQuote(root)))},
			"entries", intFact(len(entries)), "local_write", "false", "remote_write", "false")
		for i, e := range entries {
			p := fmt.Sprintf("entry.%d.", i+1)
			setNonEmptyFacts(proj.Facts, p+"object_id", trashObjectID(e), p+"object_kind", trashObjectKind(e), p+"deleted_at", e.DeletedAt, p+"trash_path", e.TrashPath)
		}
		return proj, nil
	})
}
func (s *Service) TrashRestore(ctx context.Context, req TrashRequest) (domain.Projection, error) {
	return runProj("trash.restore", func() (domain.Projection, error) {
		root, tombstones, ts, err := resolveTrashTombstone(req.VaultPath, req.ObjectRef, "trash.restore")
		checkErr(err)
		objectID, kind := trashObjectID(ts), trashObjectKind(ts)
		switch kind {
		case "note":
			checkErr(restoreNoteFromTrash(ctx, root, ts))
		case "project":
			checkErr(restoreProjectFromTrash(root, ts))
		case "subproject":
			checkErr(restoreSubprojectFromTrash(root, ts))
		default:
			return cmdErrProj("trash.restore", "unsupported_trash_object", "Trash object kind is not restorable yet", "Run pinax trash list --json")
		}
		if kind != "note" {
			delete(tombstones, objectID)
			checkErr(saveTrashTombstones(root, tombstones))
		}
		appendEventWarned(root, "trash.restore", "success", map[string]string{"object_id": objectID})
		proj, _ := projWith("trash.restore", "Trash object restored.", map[string]any{"tombstone": ts}, []string{tombstonesRel, ts.TrashPath}, nil,
			"object_id", objectID, "object_kind", kind, "local_write", "true", "remote_write", "false", "trash_path", ts.TrashPath)
		if kind == "note" {
			return finalizeNoteMutationIndex(root, proj), nil
		}
		return proj, nil
	})
}
func (s *Service) TrashPurge(_ context.Context, req TrashRequest) (domain.Projection, error) {
	return runProj("trash.purge", func() (domain.Projection, error) {
		root, tombstones, ts, err := resolveTrashTombstone(req.VaultPath, req.ObjectRef, "trash.purge")
		checkErr(err)
		if !req.DryRun && (!req.Hard || !req.Yes) {
			return cmdErrProj("trash.purge", "approval_required", "trash purge requires --hard --yes or --dry-run", "Review first with pinax trash purge <object> --dry-run --vault <vault> --json")
		}
		objectID := trashObjectID(ts)
		proj, _ := projWith("trash.purge", "Trash purge planned.", map[string]any{"tombstone": ts}, []string{tombstonesRel, ts.TrashPath}, nil,
			"object_id", objectID, "object_kind", trashObjectKind(ts), "dry_run", boolFact(req.DryRun), "hard", boolFact(req.Hard), "local_write", boolFact(!req.DryRun), "remote_write", "false", "trash_path", ts.TrashPath)
		if req.DryRun {
			proj.Actions = []domain.Action{act("purge", fmt.Sprintf("pinax trash purge %s --hard --yes --vault %s --json", shellQuote(objectID), shellQuote(root)))}
			return proj, nil
		}
		if ts.TrashPath != "" {
			checkErr(os.RemoveAll(must1(safeJoin(root, ts.TrashPath))))
		}
		delete(tombstones, objectID)
		checkErr(saveTrashTombstones(root, tombstones))
		appendEventWarned(root, "trash.purge", "success", map[string]string{"object_id": objectID, "hard": "true"})
		proj.Summary = "Trash object purged."
		return proj, nil
	})
}
func (s *Service) ProjectDelete(_ context.Context, req ProjectDeleteRequest) (domain.Projection, error) {
	return runVault("project.delete", req.VaultPath, false, func(root string) (domain.Projection, error) {
		if !req.Yes {
			return cmdErrProj("project.delete", "approval_required", "project delete requires --yes", "Rerun with --yes after confirming; restore is available through pinax trash restore")
		}
		project, registry, ts, _, found, err := trashProject(root, req.Project, "projects", "project.delete", remoteTrashDeleteMarker{})
		checkErr(err)
		if !found {
			return errProj("project.delete", projectNotFoundWithRestore(root, req.Project))
		}
		appendEventWarned(root, "project.delete", "success", map[string]string{"project": project.Slug, "trash_path": ts.TrashPath})
		proj, _ := projWith("project.delete", "Project moved to trash.", map[string]any{"project": project, "tombstone": ts, "registry": registry},
			[]string{ts.RegistryPath, tombstonesRel, ".pinax/projects.json"},
			[]domain.Action{act("restore", fmt.Sprintf("pinax trash restore project/%s --vault %s --json", shellQuote(project.Slug), shellQuote(root)))},
			"project", project.Slug, "object_id", ts.ObjectID, "object_kind", ts.ObjectKind, "trash_path", ts.TrashPath, "local_write", "true", "remote_write", "false")
		proj.Facts["current_project"] = registry.CurrentProject
		return proj, nil
	})
}
func (s *Service) ProjectSubprojectDelete(_ context.Context, req ProjectSubprojectDeleteRequest) (domain.Projection, error) {
	return runProj("project.subproject.delete", func() (domain.Projection, error) {
		root, project, subproject := must3(validateProjectWorkspaceRequest(ProjectWorkspaceRequest{VaultPath: req.VaultPath, Project: req.Project, Subproject: req.Subproject}))
		if !req.Yes {
			return cmdErrProj("project.subproject.delete", "approval_required", "project subproject delete requires --yes", "Rerun with --yes after confirming")
		}
		workspace := must1(loadProjectWorkspace(root, project.Slug, subproject))
		if workspaceHasContent(root, workspace.WorkspacePath) && !hasVersionSnapshot(root) {
			return boardSnapshotRequired("project.subproject.delete", root, "non-empty subproject delete requires a recent snapshot", "before subproject delete")
		}
		ts, _ := must2(trashSubproject(root, project.Slug, subproject, workspace, "subprojects", "project.subproject.delete", remoteTrashDeleteMarker{}))
		appendEventWarned(root, "project.subproject.delete", "success", map[string]string{"project": project.Slug, "subproject": subproject, "trash_path": ts.TrashPath})
		return projWith("project.subproject.delete", "Project subproject moved to trash.", map[string]any{"workspace": workspace, "tombstone": ts},
			[]string{ts.RegistryPath, tombstonesRel},
			[]domain.Action{act("restore", fmt.Sprintf("pinax trash restore subproject/%s/%s --vault %s --json", shellQuote(project.Slug), shellQuote(subproject), shellQuote(root)))},
			"project", project.Slug, "subproject", subproject, "object_id", ts.ObjectID, "object_kind", ts.ObjectKind, "workspace_path", workspace.WorkspacePath, "trash_path", ts.TrashPath, "local_write", "true", "remote_write", "false")
	})
}
func trashProject(root, slug, subdir, source string, marker remoteTrashDeleteMarker) (project domain.Project, registry domain.ProjectRegistry, ts domain.Tombstone, conflict *domain.SyncConflictEntry, found bool, err error) {
	err = runErr(func() error {
		registry = must1(loadProjectRegistry(root))
		idx := -1
		for i, item := range registry.Projects {
			if item.Slug == slug {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil
		}
		found, project = true, registry.Projects[idx]
		trashRel := must1(uniqueTrashDirRel(root, filepath.ToSlash(filepath.Join(".pinax", "trash", time.Now().UTC().Format("20060102"), subdir, project.Slug))))
		checkErr(os.MkdirAll(must1(safeJoin(root, trashRel)), 0o755))
		registryBackupRel := filepath.ToSlash(filepath.Join(trashRel, "registry.json"))
		checkErr(writeJSONAsset(filepath.Join(root, filepath.FromSlash(registryBackupRel)), project))
		contentBackupRel, hadLocal := "", strings.TrimSpace(project.NotesPrefix) != "" && workspaceHasContent(root, project.NotesPrefix)
		if strings.TrimSpace(project.NotesPrefix) != "" && must1(moveIfExists(root, project.NotesPrefix, filepath.ToSlash(filepath.Join(trashRel, "content")))) {
			contentBackupRel = filepath.ToSlash(filepath.Join(trashRel, "content"))
		}
		registry.Projects = append(registry.Projects[:idx], registry.Projects[idx+1:]...)
		if registry.CurrentProject == project.Slug {
			registry.CurrentProject = ""
			if len(registry.Projects) > 0 {
				registry.CurrentProject = registry.Projects[0].Slug
			}
		}
		objectID := "project/" + project.Slug
		ts = domain.Tombstone{ObjectKind: "project", ObjectID: objectID, TombstoneID: trimmedOr(marker.TombstoneID, trashID(objectID)), OldPath: project.NotesPrefix, Title: project.Name, TrashPath: trashRel, RegistryPath: registryBackupRel, RegistryFacts: map[string]any{"project": project, "content_path": contentBackupRel}, DeletedAt: trimmedOr(marker.DeletedAt, time.Now().UTC().Format(time.RFC3339)), Source: source, Evidence: []string{registryBackupRel, tombstonesRel}}
		checkErr(saveProjectRegistry(root, registry))
		checkErr(upsertTrashTombstone(root, ts))
		if hadLocal && contentBackupRel != "" {
			conflict = &domain.SyncConflictEntry{File: contentBackupRel, MainPath: objectID}
		}
		return nil
	})
	return project, registry, ts, conflict, found, err
}
func trashSubproject(root, projectSlug, subproject string, workspace domain.ProjectWorkspace, subdir, source string, marker remoteTrashDeleteMarker) (ts domain.Tombstone, conflict *domain.SyncConflictEntry, err error) {
	err = runErr(func() error {
		trashRel := must1(uniqueTrashDirRel(root, filepath.ToSlash(filepath.Join(".pinax", "trash", time.Now().UTC().Format("20060102"), subdir, projectSlug, subproject))))
		checkErr(os.MkdirAll(filepath.Join(root, filepath.FromSlash(trashRel)), 0o755))
		workspaceBackupRel, hadLocal := filepath.ToSlash(filepath.Join(trashRel, "workspace")), workspaceHasContent(root, workspace.WorkspacePath)
		if !must1(moveIfExists(root, workspace.WorkspacePath, workspaceBackupRel)) {
			workspaceBackupRel = ""
		}
		registryBackupRel := filepath.ToSlash(filepath.Join(trashRel, "registry.json"))
		if !must1(moveIfExists(root, projectWorkspaceRegistryRel(projectSlug, subproject), registryBackupRel)) {
			checkErr(writeJSONAsset(filepath.Join(root, filepath.FromSlash(registryBackupRel)), workspace))
		}
		boardBackupRel := ""
		if must1(moveIfExists(root, projectBoardConfigRel(projectSlug, subproject), filepath.ToSlash(filepath.Join(trashRel, "board.json")))) {
			boardBackupRel = filepath.ToSlash(filepath.Join(trashRel, "board.json"))
		}
		p := filepath.Join(root, ".pinax", "workspaces", "current.json")
		var cur domain.CurrentWorkspace
		if b, rErr := os.ReadFile(p); rErr == nil && json.Unmarshal(b, &cur) == nil && cur.Project == projectSlug && cur.Subproject == subproject {
			_ = os.Remove(p)
		}
		objectID := "subproject/" + projectSlug + "/" + subproject
		ts = domain.Tombstone{ObjectKind: "subproject", ObjectID: objectID, TombstoneID: trimmedOr(marker.TombstoneID, trashID(objectID)), OldPath: workspace.WorkspacePath, Title: workspace.Title, TrashPath: trashRel, RegistryPath: registryBackupRel, RegistryFacts: map[string]any{"workspace": workspace, "workspace_backup": workspaceBackupRel, "board_backup": boardBackupRel}, DeletedAt: trimmedOr(marker.DeletedAt, time.Now().UTC().Format(time.RFC3339)), Source: source, Evidence: []string{registryBackupRel, tombstonesRel}}
		checkErr(upsertTrashTombstone(root, ts))
		if hadLocal && workspaceBackupRel != "" {
			conflict = &domain.SyncConflictEntry{File: workspaceBackupRel, MainPath: objectID}
		}
		return nil
	})
	return ts, conflict, err
}
func restoreNoteFromTrash(ctx context.Context, root string, ts domain.Tombstone) error {
	return runErr(func() error {
		targetRel, trashRel := filepath.ToSlash(strings.TrimSpace(ts.OldPath)), filepath.ToSlash(strings.TrimSpace(ts.TrashPath))
		if targetRel == "" || trashRel == "" {
			return cmdErr("trash_backup_missing", "note trash backup is incomplete", "Inspect the tombstone and restore from a version snapshot")
		}
		target, trashPath := must1(safeJoin(root, targetRel)), must1(safeJoin(root, trashRel))
		if _, err := os.Stat(target); err == nil {
			return cmdErr("trash_restore_path_conflict", "note restore target path is already occupied", "Move or rename the current object before restoring the trash entry")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		checkErr(os.MkdirAll(filepath.Dir(target), 0o755))
		if err := os.Rename(trashPath, target); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return cmdErr("trash_backup_missing", "note trash backup is missing", "Restore from a version snapshot or another synced device")
			}
			return err
		}
		note := parseNote(targetRel, string(must1(os.ReadFile(target))))
		note.ID = trimmedOr(note.ID, trashObjectID(ts))
		_, err := recordLifecycleChange(ctx, root, "trash.restore", domain.RecordEventNoteRestored, note, ts.OldPath, "", func() error { return os.Rename(target, trashPath) })
		return err
	})
}
func restoreTrashPath(root, backupRel, dstRel, conflictMsg, conflictHint string, requireExists bool) error {
	if backupRel == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dstRel))); err == nil {
		return cmdErr("restore_conflict", conflictMsg, conflictHint)
	}
	if !requireExists {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(backupRel))); err != nil {
			return nil
		}
	}
	return moveIfExistsRequired(root, backupRel, dstRel)
}
func restoreProjectFromTrash(root string, ts domain.Tombstone) error {
	return runErr(func() error {
		var project domain.Project
		checkErr(readJSONAsset(root, ts.RegistryPath, &project))
		registry := must1(loadProjectRegistry(root))
		for _, existing := range registry.Projects {
			if existing.Slug == project.Slug {
				return cmdErr("restore_conflict", "active project already exists", "Rename or delete the active project before restoring")
			}
		}
		if contentPath, _ := ts.RegistryFacts["content_path"].(string); contentPath != "" {
			checkErr(restoreTrashPath(root, contentPath, project.NotesPrefix, "project content path already exists", "Move the active content path before restoring", false))
		}
		registry.Projects, registry.CurrentProject = append(registry.Projects, project), trimmedOr(registry.CurrentProject, project.Slug)
		return saveProjectRegistry(root, registry)
	})
}
func restoreSubprojectFromTrash(root string, ts domain.Tombstone) error {
	return runErr(func() error {
		var ws domain.ProjectWorkspace
		checkErr(readJSONAsset(root, ts.RegistryPath, &ws))
		if _, err := loadProjectWorkspace(root, ws.Project, ws.Subproject); err == nil {
			return cmdErr("restore_conflict", "active subproject already exists", "Delete or rename the active subproject before restoring")
		}
		backup, _ := ts.RegistryFacts["workspace_backup"].(string)
		boardBackup, _ := ts.RegistryFacts["board_backup"].(string)
		checkErr(restoreTrashPath(root, backup, ws.WorkspacePath, "workspace path already exists", "Move the active workspace path before restoring", true))
		checkErr(saveProjectWorkspace(root, ws))
		return restoreTrashPath(root, boardBackup, projectBoardConfigRel(ws.Project, ws.Subproject), "board config already exists", "Move the active board config before restoring", true)
	})
}
func resolveTrashTombstone(vaultPath, objectRef, command string) (root string, tombstones map[string]domain.Tombstone, ts domain.Tombstone, err error) {
	err = runErr(func() error {
		root = must1(cleanVaultPath(vaultPath))
		objectID := normalizeTrashObjectRef(objectRef)
		if objectID == "" {
			return cmdErr("trash_object_required", command+" requires an object", "Run pinax trash list --json")
		}
		tombstones = must1(loadTrashTombstones(root))
		var ok bool
		if ts, ok = tombstones[objectID]; !ok || ts.RestoredAt != "" {
			return cmdErr("trash_object_not_found", "Trash object not found", "Run pinax trash list --json")
		}
		return nil
	})
	return root, tombstones, ts, err
}
func loadTrashTombstones(root string) (map[string]domain.Tombstone, error) {
	tombstones := map[string]domain.Tombstone{}
	payload, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tombstonesRel)))
	if errors.Is(err, os.ErrNotExist) || (err == nil && strings.TrimSpace(string(payload)) == "") {
		return tombstones, nil
	}
	if err != nil {
		return nil, err
	}
	return tombstones, json.Unmarshal(payload, &tombstones)
}
func saveTrashTombstones(root string, tombstones map[string]domain.Tombstone) error {
	return writeJSONAsset(filepath.Join(root, filepath.FromSlash(tombstonesRel)), tombstones)
}
func upsertTrashTombstone(root string, ts domain.Tombstone) error {
	tombstones, err := loadTrashTombstones(root)
	if err != nil {
		return err
	}
	tombstones[trashObjectID(ts)] = ts
	return saveTrashTombstones(root, tombstones)
}
func trashObjectID(ts domain.Tombstone) string {
	if ts.ObjectID != "" {
		return ts.ObjectID
	}
	if ts.NoteID != "" {
		return "note/" + ts.NoteID
	}
	return ts.OldPath
}
func trashObjectKind(ts domain.Tombstone) string { return trimmedOr(ts.ObjectKind, "note") }
func trashID(objectID string) string {
	return "trash_" + strings.TrimPrefix(deterministicShortID(objectID), "note_")
}
func normalizeTrashObjectRef(ref string) string {
	ref = filepath.ToSlash(filepath.Clean(strings.TrimSpace(ref)))
	if ref == "." || strings.HasPrefix(ref, "../") || strings.HasPrefix(ref, "/") {
		return ""
	}
	return ref
}
func uniqueTrashDirRel(root, base string) (string, error) {
	candidate := filepath.ToSlash(base)
	for i := 2; ; i++ {
		path, err := safeJoin(root, candidate)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
}
func moveIfExists(root, fromRel, toRel string) (moved bool, err error) {
	err = runErr(func() error {
		from, to := must1(safeJoin(root, fromRel)), must1(safeJoin(root, toRel))
		if _, sErr := os.Stat(from); errors.Is(sErr, os.ErrNotExist) {
			return nil
		} else if sErr != nil {
			return sErr
		}
		if _, sErr := os.Stat(to); sErr == nil {
			return cmdErr("trash_path_conflict", "trash path already exists", "Run pinax trash list --json and retry")
		} else if !errors.Is(sErr, os.ErrNotExist) {
			return sErr
		}
		checkErr(os.MkdirAll(filepath.Dir(to), 0o755))
		checkErr(os.Rename(from, to))
		moved = true
		return nil
	})
	return moved, err
}
func moveIfExistsRequired(root, fromRel, toRel string) error {
	if moved, err := moveIfExists(root, fromRel, toRel); err != nil {
		return err
	} else if !moved {
		return cmdErr("trash_backup_missing", "trash backup is missing", "Run pinax trash list --json to inspect recoverable entries")
	}
	return nil
}
func readJSONAsset(root, rel string, target any) error {
	path, err := safeJoin(root, rel)
	if err != nil {
		return err
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(payload, target)
}
func workspaceHasContent(root, rel string) bool {
	path, err := safeJoin(root, rel)
	if err != nil {
		return true
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false
	}
	found := false
	_ = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr == nil && !found && !entry.IsDir() {
			found = true
			return filepath.SkipDir
		}
		return nil
	})
	return found
}
func projectNotFoundWithRestore(root, slug string) *domain.CommandError {
	e := cmdErr("project_not_found", "Project not found", "Run pinax project list to view available projects")
	if tombstones, err := loadTrashTombstones(root); err == nil {
		if _, ok := tombstones["project/"+slug]; ok {
			e.Hint = fmt.Sprintf("pinax trash restore project/%s --vault %s --json", shellQuote(slug), shellQuote(root))
		}
	}
	return e
}
func applyRemoteTrashDelete(root string, marker remoteTrashDeleteMarker) (res remoteTrashDeleteResult, err error) {
	err = runErr(func() error {
		objectID := normalizeTrashObjectRef(marker.ObjectID)
		if objectID == "" {
			return nil
		}
		switch trimmedOr(marker.ObjectKind, strings.SplitN(objectID, "/", 2)[0]) {
		case "note":
			noteID := strings.TrimSpace(strings.TrimPrefix(objectID, "note/"))
			if noteID == "" {
				return nil
			}
			var note domain.Note
			for _, item := range must1(scanNotes(root)) {
				if item.ID == noteID {
					note = item
					break
				}
			}
			if strings.TrimSpace(note.ID) == "" {
				return nil
			}
			trashRel := must1(uniqueTrashRel(root, note.Path, time.Now().UTC()))
			if !must1(moveIfExists(root, note.Path, trashRel)) {
				return nil
			}
			tid := trimmedOr(marker.TombstoneID, trashID(note.ID))
			ts := domain.Tombstone{NoteID: note.ID, ObjectKind: "note", ObjectID: note.ID, TombstoneID: tid, OldPath: note.Path, Title: note.Title, TrashPath: trashRel, DeletedAt: trimmedOr(marker.DeletedAt, time.Now().UTC().Format(time.RFC3339)), Source: "sync.pull.delete", Evidence: []string{trashRel, tombstonesRel}}
			checkErr(upsertTrashTombstone(root, ts))
			must1(appendNoteRecordEvent(context.Background(), root, domain.RecordEventNoteTrashed, "sync.pull.delete:"+note.ID+":"+tid, note, note.Path, func(ev *domain.RecordEvent) { ev.TrashPath = trashRel }))
			appendEventWarned(root, "sync.pull.delete", "success", map[string]string{"object_id": note.ID, "trash_path": trashRel})
			res = remoteTrashDeleteResult{Applied: true}
		case "project":
			slug, ok := strings.CutPrefix(objectID, "project/")
			if !ok || validateProjectSlug(slug) != nil {
				return nil
			}
			_, _, ts, conflict, found, tErr := trashProject(root, slug, "sync/projects", "sync.pull.delete", marker)
			checkErr(tErr)
			if !found {
				return nil
			}
			appendEventWarned(root, "sync.pull.delete", "success", map[string]string{"object_id": objectID, "trash_path": ts.TrashPath})
			res = remoteTrashDeleteResult{Applied: true, Conflict: conflict}
		case "subproject":
			parts := strings.Split(objectID, "/")
			if len(parts) != 3 || parts[0] != "subproject" || validateProjectSlug(parts[1]) != nil {
				return nil
			}
			if _, vErr := validateSubprojectSlug(parts[2]); vErr != nil {
				return nil
			}
			ws, wErr := loadProjectWorkspace(root, parts[1], parts[2])
			if wErr != nil {
				return nil
			}
			ts, conflict := must2(trashSubproject(root, parts[1], parts[2], ws, "sync/subprojects", "sync.pull.delete", marker))
			appendEventWarned(root, "sync.pull.delete", "success", map[string]string{"object_id": objectID, "trash_path": ts.TrashPath})
			res = remoteTrashDeleteResult{Applied: true, Conflict: conflict}
		}
		return nil
	})
	return res, err
}
