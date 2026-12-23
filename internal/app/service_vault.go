package app

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/yeisme/cli-kit/safeio"
	"github.com/yeisme/pinax/internal/app/noteops"
	"github.com/yeisme/pinax/internal/app/vaultops"
	"github.com/yeisme/pinax/internal/app/versionops"
	pinaxassets "github.com/yeisme/pinax/internal/assets"
	"github.com/yeisme/pinax/internal/domain"
	gitstore "github.com/yeisme/pinax/internal/git"
	"github.com/yeisme/pinax/internal/identity"
	noteindex "github.com/yeisme/pinax/internal/index"
	"github.com/yeisme/pinax/internal/markdownnote"
	"github.com/yeisme/pinax/internal/vaultignore"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

func (s *Service) InitVault(_ context.Context, req InitVaultRequest) (domain.Projection, error) {
	return runVault("vault.init", req.VaultPath, false, func(root string) (domain.Projection, error) {
		config := filepath.Join(root, ".pinax", "config.yaml")
		mustNotExist(config, "vault_already_initialized", "Pinax vault is already initialized", fmt.Sprintf("Run pinax vault validate --vault %s to check the current vault", shellQuote(root)))
		req.Title = trimmedOr(req.Title, filepath.Base(root))
		checkErr(ensureVaultContentDir(filepath.Join(root, "notes")))
		if info, err := os.Lstat(filepath.Join(root, ".pinax")); err == nil && info.Mode()&os.ModeSymlink != 0 {
			bailErr("control_plane_symlink", "cannot initialize a vault through a .pinax symlink", "Keep .pinax on local disk; remove the symlink and retry pinax init")
		}
		checkErr(os.MkdirAll(filepath.Join(root, ".pinax"), 0o755))
		checkErr(os.WriteFile(config, fmt.Appendf(nil, "schema_version: pinax.config.v1\ntitle: %q\n", req.Title), 0o644))
		checkErr(ensureDefaultIgnoreFiles(root))
		checkErr(ensureEventLog(root))
		appendEventWarned(root, "vault.init", "success", map[string]string{"title": req.Title})
		return projWith("vault.init", "Pinax vault initialized.", nil, []string{".pinax/config.yaml", ".pinaxignore", ".gitignore", ".pinax/events.jsonl"}, acts("validate", fmt.Sprintf("pinax vault validate --vault %s", shellQuote(root))), "vault", root, "title", req.Title)
	})
}
func ensureDefaultIgnoreFiles(root string) error {
	for _, f := range [][2]string{{vaultignore.PinaxIgnoreName, vaultignore.DefaultPinaxIgnore()}, {".gitignore", vaultignore.MetadataOnlyGitignoreBlock()}} {
		p := filepath.Join(root, f[0])
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			} else if err := os.WriteFile(p, []byte(f[1]), 0o644); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) VaultIgnoreStatus(_ context.Context, req VaultIgnoreRequest) (domain.Projection, error) {
	return runVault("vault.ignore.status", req.VaultPath, false, func(root string) (domain.Projection, error) {
		stats := must1(vaultIgnoreStats(root))
		p, _ := okProj("vault.ignore.status", "Vault ignore status read.", stats)
		addVaultIgnoreFacts(&p, stats)
		return p, nil
	})
}
func (s *Service) VaultIgnorePlan(_ context.Context, req VaultIgnoreRequest) (domain.Projection, error) {
	return runVault("vault.ignore.plan", req.VaultPath, false, func(root string) (domain.Projection, error) {
		stats := must1(vaultIgnoreStats(root))
		ops, actions := vaultIgnoreOperations(stats), []domain.Action(nil)
		if len(ops) > 0 {
			actions = acts("apply", fmt.Sprintf("pinax vault ignore apply --vault %s --yes --json", shellQuote(root)))
		}
		p, _ := projWith("vault.ignore.plan", "Vault ignore repair plan generated.", map[string]any{"operations": ops, "status": stats}, nil, actions, "writes", "false", "operations", intFact(len(ops)))
		addVaultIgnoreFacts(&p, stats)
		return p, nil
	})
}
func (s *Service) VaultIgnoreApply(_ context.Context, req VaultIgnoreRequest) (domain.Projection, error) {
	return runVault("vault.ignore.apply", req.VaultPath, false, func(root string) (domain.Projection, error) {
		bailIf(!req.Yes, "approval_required", "vault ignore apply requires explicit approval", "Rerun with --yes after reviewing the ignore plan")
		stats := must1(vaultIgnoreStats(root))
		ops := vaultIgnoreOperations(stats)
		if stats.PinaxIgnore == "missing" {
			checkErr(os.WriteFile(filepath.Join(root, vaultignore.PinaxIgnoreName), []byte(vaultignore.DefaultPinaxIgnore()), 0o644))
		}
		if stats.GitMetadataOnly == "missing" {
			gitPath := filepath.Join(root, ".gitignore")
			existing, readErr := os.ReadFile(gitPath)
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				checkErr(readErr)
			}
			checkErr(os.WriteFile(gitPath, []byte(vaultignore.ApplyMetadataOnlyGitignore(string(existing))), 0o644))
		}
		appendEventWarned(root, "vault.ignore.apply", "success", map[string]string{"operations": intFact(len(ops))})
		return projWith("vault.ignore.apply", "Vault ignore configuration updated.", map[string]any{"operations": ops}, []string{".pinaxignore", ".gitignore", ".pinax/events.jsonl"}, nil, "local_write", "true", "operations", intFact(len(ops)))
	})
}

type vaultIgnoreStatus struct {
	PinaxIgnore     string `json:"pinaxignore"`
	GitMetadataOnly string `json:"git_metadata_only"`
	ContentFiles    int    `json:"content_files"`
	IgnoredFiles    int    `json:"ignored_files"`
	ContentBytes    int64  `json:"content_bytes"`
	BinaryFiles     int    `json:"binary_files"`
	ScriptFiles     int    `json:"script_files"`
}

func vaultIgnoreStats(root string) (st vaultIgnoreStatus, err error) {
	st = vaultIgnoreStatus{PinaxIgnore: "present", GitMetadataOnly: "present"}
	if _, err = os.Stat(filepath.Join(root, vaultignore.PinaxIgnoreName)); errors.Is(err, os.ErrNotExist) {
		st.PinaxIgnore = "missing"
	} else if err != nil {
		return st, err
	}
	if gitignore, rErr := os.ReadFile(filepath.Join(root, ".gitignore")); errors.Is(rErr, os.ErrNotExist) {
		st.GitMetadataOnly = "missing"
	} else if rErr != nil {
		return st, rErr
	} else if !strings.Contains(string(gitignore), "# BEGIN PINAX METADATA-ONLY") || !strings.Contains(string(gitignore), "# END PINAX METADATA-ONLY") {
		st.GitMetadataOnly = "missing"
	}
	matcher, err := vaultignore.Load(root)
	if err != nil {
		return st, err
	}
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || path == root {
			return walkErr
		} else if rel, rErr := filepath.Rel(root, path); rErr != nil {
			return rErr
		} else if rel = filepath.ToSlash(rel); entry.IsDir() {
			return pick(matcher.Ignored(rel, true), filepath.SkipDir, error(nil))
		} else if info, iErr := entry.Info(); iErr != nil {
			return iErr
		} else if !info.Mode().IsRegular() || matcher.Ignored(rel, false) {
			st.IgnoredFiles++
			return nil
		} else {
			st.ContentFiles, st.ContentBytes = st.ContentFiles+1, st.ContentBytes+info.Size()
			if strings.HasPrefix(rel, "scripts/") || info.Mode().Perm()&0o111 != 0 {
				st.ScriptFiles++
			} else if !isManifestText(rel) {
				st.BinaryFiles++
			}
			return nil
		}
	})
	return st, err
}
func vaultIgnoreOperations(st vaultIgnoreStatus) []domain.PlanOperation {
	ops := make([]domain.PlanOperation, 0, 2)
	appendIf(&ops, st.PinaxIgnore == "missing", domain.PlanOperation{Kind: "write_pinaxignore", Path: ".pinaxignore", Reason: "Create Pinax content ignore rules", Status: "planned"})
	appendIf(&ops, st.GitMetadataOnly == "missing", domain.PlanOperation{Kind: "patch_gitignore", Path: ".gitignore", Reason: "Add Pinax metadata-only Git ignore block", Status: "planned"})
	return ops
}
func addVaultIgnoreFacts(p *domain.Projection, st vaultIgnoreStatus) {
	setNonEmptyFacts(p.Facts, "pinaxignore", st.PinaxIgnore, "git_metadata_only", st.GitMetadataOnly, "content_files", intFact(st.ContentFiles), "ignored_files", intFact(st.IgnoredFiles), "content_bytes", fmt.Sprint(st.ContentBytes), "binary_files", intFact(st.BinaryFiles), "script_files", intFact(st.ScriptFiles))
}
func (s *Service) ValidateVault(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("vault.validate", req.VaultPath, false, func(root string) (domain.Projection, error) {
		notes, issues := ordinaryNotes(must1(scanNotes(root))), make([]domain.Issue, 0)
		for _, required := range []string{".pinax/config.yaml", ".pinax/events.jsonl"} {
			if _, err := os.Stat(filepath.Join(root, required)); err != nil {
				issues = append(issues, domain.Issue{Code: "missing_asset", Path: required, Message: "Missing Pinax machine asset"})
			}
		}
		for _, note := range notes {
			appendIf(&issues, note.ID == "", domain.Issue{Code: "missing_note_id", Path: note.Path, Message: "Missing note_id"})
		}
		issues = append(issues, validateProjectBoardAssets(root)...)
		actions := acts("note_list", fmt.Sprintf("pinax note list --vault %s", shellQuote(root)))
		if len(issues) > 0 {
			actions = acts("metadata_plan", fmt.Sprintf("pinax metadata plan --vault %s", shellQuote(root)))
		}
		p, _ := projWith("vault.validate", "Vault validation completed.", map[string]any{"issues": issues}, nil, actions, "vault", root, "notes", intFact(len(notes)), "issues", intFact(len(issues)))
		partialIf(&p, len(issues) > 0)
		return p, nil
	})
}
func (s *Service) CreateProject(_ context.Context, req ProjectRequest) (domain.Projection, error) {
	return runVault("project.create", req.VaultPath, true, func(root string) (domain.Projection, error) {
		req.Name, req.NotesPrefix = trimmedOr(req.Name, req.Slug), trimmedOr(req.NotesPrefix, filepath.ToSlash(filepath.Join("notes", req.Slug)))
		checkErr(validateProjectSlug(req.Slug))
		checkErr(validateProjectPrefix(req.NotesPrefix))
		registry := must1(loadProjectRegistry(root))
		projectObjectID := must1(s.allocateObjectID(identity.KindProject, root, req.Slug))
		project := domain.Project{ObjectID: projectObjectID, Slug: req.Slug, Name: req.Name, Description: req.Description, NotesPrefix: filepath.ToSlash(req.NotesPrefix), CreatedAt: time.Now().UTC().Format(time.RFC3339)}
		for i, existing := range registry.Projects {
			if existing.Slug != req.Slug {
				continue
			}
			bailIf(existing.Name != project.Name || existing.Description != project.Description || existing.NotesPrefix != project.NotesPrefix, "project_conflict", "Project slug already exists with a different definition", "Choose another slug, or inspect pinax project list first")
			project.CreatedAt, project.ObjectID = existing.CreatedAt, trimmedOr(existing.ObjectID, project.ObjectID)
			registry.Projects[i] = project
			return saveProjectRegistryProjection(root, registry, project, false)
		}
		registry.Projects, registry.CurrentProject = append(registry.Projects, project), trimmedOr(registry.CurrentProject, project.Slug)
		return saveProjectRegistryProjection(root, registry, project, true)
	})
}
func (s *Service) ListProjects(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("project.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		registry := must1(loadProjectRegistry(root))
		next := fmt.Sprintf("pinax project create --help --vault %s", shellQuote(root))
		if len(registry.Projects) > 0 {
			next = fmt.Sprintf("pinax project describe %s --vault %s", shellQuote(registry.Projects[0].Slug), shellQuote(root))
		}
		p, _ := projWith("project.list", "Project list read.", map[string]any{"registry": registry}, nil, acts("next", next), "vault", root, "projects", intFact(len(registry.Projects)), "result_count", intFact(len(registry.Projects)), "current_project", registry.CurrentProject)
		for i, proj := range registry.Projects {
			px := fmt.Sprintf("project.%d.", i+1)
			p.Facts[px+"slug"], p.Facts[px+"id"], p.Facts[px+"name"], p.Facts[px+"notes_prefix"] = proj.Slug, proj.Slug, proj.Name, proj.NotesPrefix
			setNonEmptyFacts(p.Facts, px+"description", proj.Description, px+"created_at", proj.CreatedAt)
		}
		return p, nil
	})
}
func (s *Service) ProjectShow(_ context.Context, req ProjectRequest) (domain.Projection, error) {
	return runVault("project.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		project, err := findProject(root, req.Slug)
		if err != nil {
			if ce, ok := err.(*domain.CommandError); ok && ce.Code == "project_not_found" {
				restoreErr := projectNotFoundWithRestore(root, req.Slug)
				p := domain.NewErrorProjection("project.show", restoreErr)
				if restoreErr.Hint != ce.Hint {
					p.Actions = acts("restore", restoreErr.Hint)
				}
				return p, restoreErr
			}
			checkErr(err)
		}
		return projWith("project.show", "Project read.", map[string]any{"project": project}, nil, acts("subprojects", fmt.Sprintf("pinax project subproject list %s --vault %s --json", shellQuote(project.Slug), shellQuote(root))), "project", project.Slug, "name", project.Name, "notes_prefix", project.NotesPrefix, "description", project.Description)
	})
}
func (s *Service) SwitchProject(_ context.Context, req ProjectRequest) (domain.Projection, error) {
	return runVault("project.switch", req.VaultPath, false, func(root string) (domain.Projection, error) {
		registry := must1(loadProjectRegistry(root))
		idx := slices.IndexFunc(registry.Projects, func(p domain.Project) bool { return p.Slug == req.Slug })
		bailIf(idx < 0, "project_not_found", "Project not found", "Run pinax project list to view available projects")
		project := registry.Projects[idx]
		registry.CurrentProject = req.Slug
		checkErr(saveProjectRegistry(root, registry))
		appendEventWarned(root, "project.switch", "success", map[string]string{"project": req.Slug})
		return projWith("project.switch", "Current project switched.", nil, nil, acts("note_list", fmt.Sprintf("pinax note list --vault %s", shellQuote(root))), "project", project.Slug, "notes_prefix", project.NotesPrefix)
	})
}
func (s *Service) SetLocalStorage(_ context.Context, req StorageRequest) (domain.Projection, error) {
	return runVault("storage.set_local", req.VaultPath, true, func(root string) (domain.Projection, error) {
		profile := domain.StorageProfile{SchemaVersion: "pinax.storage.v1", Backend: "local", Local: &domain.LocalStorage{Root: trimmedOr(req.Root, root)}}
		checkErr(saveStorageProfile(root, profile))
		appendEventWarned(root, "storage.set_local", "success", map[string]string{"backend": "local"})
		return storageProjection("storage.set_local", "Local storage backend configured.", profile), nil
	})
}
func (s *Service) SetS3Storage(_ context.Context, req StorageRequest) (domain.Projection, error) {
	return runVault("storage.set_s3", req.VaultPath, true, func(root string) (domain.Projection, error) {
		bailIf(strings.TrimSpace(req.Bucket) == "" || strings.TrimSpace(req.Region) == "", "s3_config_incomplete", "S3 backend requires bucket and region", "Rerun pinax storage set-s3 --bucket <bucket> --region <region>")
		profile := domain.StorageProfile{SchemaVersion: "pinax.storage.v1", Backend: "s3", S3: &domain.S3Storage{Bucket: req.Bucket, Region: req.Region, Prefix: req.Prefix, Endpoint: req.Endpoint, Profile: req.Profile}}
		checkErr(saveStorageProfile(root, profile))
		appendEventWarned(root, "storage.set_s3", "success", map[string]string{"backend": "s3", "bucket": req.Bucket, "region": req.Region})
		p := storageProjection("storage.set_s3", "S3 storage backend configured.", profile)
		p.Actions = acts("doctor", fmt.Sprintf("pinax storage doctor --vault %s", shellQuote(root)))
		return p, nil
	})
}
func (s *Service) StorageStatus(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("storage.status", req.VaultPath, false, func(root string) (domain.Projection, error) {
		p := storageProjection("storage.status", "Storage backend status read.", must1(loadStorageProfile(root)))
		maps.Copy(p.Facts, drivebridgeAttachmentFactsOnly(root))
		return p, nil
	})
}
func (s *Service) StorageDoctor(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("storage.doctor", req.VaultPath, false, func(root string) (domain.Projection, error) {
		profile := must1(loadStorageProfile(root))
		p, issues := storageProjection("storage.doctor", "Storage backend diagnostics completed.", profile), make([]domain.Issue, 0)
		if profile.Backend == "s3" {
			appendIf(&issues, profile.S3 == nil || profile.S3.Bucket == "", domain.Issue{Code: "missing_bucket", Path: ".pinax/storage.json", Message: "Missing S3 bucket"})
			appendIf(&issues, profile.S3 == nil || profile.S3.Region == "", domain.Issue{Code: "missing_region", Path: ".pinax/storage.json", Message: "Missing S3 region"})
		}
		facts, record, attached := drivebridgeAttachmentFacts(root)
		maps.Copy(p.Facts, facts)
		mergeMountedVaultFacts(&p, root)
		issues = append(issues, controlPlaneOnRemoteIssue(root)...)
		data := map[string]any{"storage": profile, "issues": issues, "network_checked": false}
		if attached {
			appendIf(&issues, facts["drivebridge_content_mode"] == drivebridgeContentModeOpaqueEncrypted, domain.Issue{Code: "drivebridge_opaque_encrypted", Path: ".pinax/drivebridge-attach.yaml", Message: "Attached prefix is the Capsa encrypted blob store; objects are not plaintext notes and are never projected as notes"})
			appendIf(&issues, facts["drivebridge_location_match"] == "false", domain.Issue{Code: "drivebridge_location_mismatch", Path: ".pinax/drivebridge-attach.yaml", Message: "Attached DriveBridge location no longer matches the current storage profile"})
			appendIf(&issues, !drivebridgeInstalled(), domain.Issue{Code: "drivebridge_not_installed", Path: "PATH", Message: "DriveBridge CLI is not on PATH; attach/hydrate commands need it, storage set/status/doctor do not"})
			data["issues"], data["drivebridge"] = issues, record
		}
		p.Data, p.Facts["issues"] = data, intFact(len(issues))
		partialIf(&p, len(issues) > 0)
		return p, nil
	})
}
func (s *Service) VaultStats(_ context.Context, req VaultStatsRequest) (domain.Projection, error) {
	started := time.Now()
	return runVault("vault.stats", req.VaultPath, false, func(root string) (domain.Projection, error) {
		stats := vaultops.Stats(root, toVaultOpsFacts(ordinaryNoteFacts(must1(scanNoteFacts(root)))), time.Since(started))
		var actions []domain.Action
		if stats.IndexStatus != "fresh" {
			actions = acts("index_rebuild", fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(root)))
		}
		return projWith("vault.stats", "Vault statistics generated.", stats, nil, actions, "vault", root, "notes", intFact(stats.NoteCount), "tags", intFact(stats.TagCount), "frontmatter_coverage", fmt.Sprint(stats.FrontmatterCoverage), "recent_updates", intFact(stats.RecentUpdates), "index_status", stats.IndexStatus, "scan_duration_ms", fmt.Sprint(stats.ScanDurationMillis))
	})
}
func (s *Service) VaultDoctor(_ context.Context, req VaultDoctorRequest) (domain.Projection, error) {
	started := time.Now()
	return runVault("vault.doctor", req.VaultPath, false, func(root string) (domain.Projection, error) {
		if req.StaleAfter <= 0 {
			req.StaleAfter = 90 * 24 * time.Hour
		}
		facts := must1(scanNoteFacts(root))
		stats := vaultops.Stats(root, toVaultOpsFacts(facts), time.Since(started))
		issues := append(buildVaultIssues(root, ordinaryNoteFacts(facts), stats, req.StaleAfter), projectTrashLifecycleIssues(root)...)
		for _, issue := range controlPlaneOnRemoteIssue(root) {
			issues = append(issues, domain.VaultIssue{Code: issue.Code, Severity: "warning", Path: issue.Path, Message: issue.Message})
		}
		report := domain.VaultDoctorReport{VaultPath: root, Issues: issues, Counts: countIssuesBySeverity(issues), Stats: stats}
		actions := acts("stats", fmt.Sprintf("pinax vault stats --vault %s", shellQuote(root)))
		if len(issues) > 0 {
			actions = nextActionsFromIssues(issues)
		}
		p, _ := projWith("vault.doctor", "Vault health check completed.", report, nil, actions, "vault", root, "issues.total", intFact(len(issues)))
		for sev, c := range report.Counts {
			p.Facts["issues."+sev] = intFact(c)
		}
		maps.Copy(p.Facts, drivebridgeAttachmentFactsOnly(root))
		mergeMountedVaultFacts(&p, root)
		partialIf(&p, len(issues) > 0)
		return p, nil
	})
}
func (s *Service) PlanRepair(ctx context.Context, req RepairPlanRequest) (domain.Projection, error) {
	started := time.Now()
	return runVault("repair.plan", req.VaultPath, false, func(root string) (domain.Projection, error) {
		facts, elapsed := ordinaryNoteFacts(must1(scanNoteFacts(root))), time.Since(started)
		stats := vaultops.Stats(root, toVaultOpsFacts(facts), elapsed)
		issues := append(buildVaultIssues(root, facts, stats, 90*24*time.Hour), projectTrashLifecycleIssues(root)...)
		issues = append(issues, assetAndVersionRepairIssues(root, issues)...)
		plan := buildRepairPlan(root, facts, stats, issues, elapsed)
		checkErr(bindRepairPlanObjects(ctx, root, &plan))
		if req.Save {
			checkErr(saveRepairPlan(root, &plan))
		}
		var evidence []string
		if plan.SavedPath != "" {
			evidence = []string{plan.SavedPath}
		}
		actions := acts("doctor", fmt.Sprintf("pinax vault doctor --vault %s", shellQuote(root)))
		if len(plan.Operations) > 0 || len(plan.SkippedIssues) > 0 {
			if plan.SavedPath != "" {
				actions = acts("apply", fmt.Sprintf("pinax repair apply --vault %s --plan %s --yes", shellQuote(root), shellQuote(plan.PlanID)))
			} else {
				actions = acts("save", fmt.Sprintf("pinax repair plan --vault %s --save", shellQuote(root)))
			}
		}
		p, _ := projWith("repair.plan", "Repair plan generated.", plan, evidence, actions, "vault", root, "plan_id", plan.PlanID, "operations.total", intFact(len(plan.Operations)), "operations.automatic", intFact(countIf(plan.Operations, func(o domain.RepairOperation) bool { return o.Mode == "automatic" })), "operations.manual_review", intFact(countIf(plan.Operations, func(o domain.RepairOperation) bool { return o.Mode == "manual_review" })), "skipped_issues", intFact(len(plan.SkippedIssues)), "scan_duration_ms", fmt.Sprint(plan.ScanDurationMillis), "saved_path", plan.SavedPath)
		partialIf(&p, len(plan.Operations) > 0 || len(plan.SkippedIssues) > 0)
		return p, nil
	})
}
func (s *Service) ApplyRepair(ctx context.Context, req RepairApplyRequest) (domain.Projection, error) {
	tracker := newPipelineStageTracker(domain.PipelineKindRepair, strings.TrimSpace(req.PlanID), "", "apply")
	p, err := s.applyRepair(ctx, req, tracker)
	tracker.finish(&p, err, pipelineStageCounts(p, "applied", "skipped"))
	return p, err
}
func (s *Service) applyRepair(ctx context.Context, req RepairApplyRequest, tracker *pipelineStageTracker) (domain.Projection, error) {
	if !req.Yes {
		return cmdErrProj("repair.apply", "approval_required", "repair apply requires --yes", "Run pinax repair plan --save first, then add --yes after confirming")
	}
	return runVault("repair.apply", req.VaultPath, false, func(root string) (domain.Projection, error) {
		bailIf(strings.TrimSpace(req.PlanID) == "", "plan_required", "repair apply requires --plan", "pinax repair apply --vault <vault> --plan <plan_id> --yes")
		plan := must1(loadRepairPlan(root, req.PlanID))
		tracker.begin()
		staleOverridden := false
		if err := ensureRepairPlanFresh(ctx, root, &plan); err != nil {
			if domain.ErrorCode(err) == "plan_stale" && req.AllowStale {
				staleOverridden = true
			} else {
				p := errorProjection("repair.apply", err)
				p.Actions, p.Data = acts("replan", fmt.Sprintf("pinax repair plan --vault %s --save", shellQuote(root))), map[string]any{"plan_id": plan.PlanID}
				return p, err
			}
		}
		beforeBindings, snapshotID, requiresSnapshot := managedBindingsByObject(must1(managedNotePlanBindings(ctx, root))), "", repairPlanRequiresSnapshot(plan)
		if req.SnapshotMessage != "" && requiresSnapshot {
			must1(s.GitSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: req.SnapshotMessage}))
			snapshotID = ".pinax/last_snapshot"
		}
		if requiresSnapshot && !gitstore.HasSnapshot(root) {
			e := cmdErr("snapshot_required", "Applying a repair plan requires an explicit version snapshot first", fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote("snapshot before repair")))
			p := domain.NewErrorProjection("repair.apply", e)
			p.Actions, p.Data = acts("snapshot", e.Hint), map[string]any{"plan_id": plan.PlanID}
			return p, e
		}
		applied, skipped, changedPaths := make([]domain.RepairOperation, 0), make([]domain.RepairOperation, 0), make([]string, 0)
		for _, op := range plan.Operations {
			if op.Mode != "automatic" {
				op.Status = "skipped"
				skipped = append(skipped, op)
				appendEventWarned(root, "repair.apply", "skipped", map[string]string{"plan_id": plan.PlanID, "operation_id": op.OperationID, "kind": op.Kind, "reason": "manual_review"})
				continue
			}
			checkErr(s.applyRepairOperation(ctx, root, op))
			op.Status = "applied"
			applied = append(applied, op)
			appendIf(&changedPaths, op.Path != "", op.Path)
			appendEventWarned(root, "repair.apply", "success", map[string]string{"plan_id": plan.PlanID, "operation_id": op.OperationID, "kind": op.Kind})
		}
		receipt := must1(writeObjectApplyReceipt(ctx, root, "repair.apply", plan.PlanID, snapshotID, beforeBindings, changedPaths))
		p, _ := projWith("repair.apply", "Repair plan applied.", map[string]any{"plan_id": plan.PlanID, "results": applied, "skipped": skipped, "receipt": receipt}, []string{".pinax/events.jsonl"}, nil, "plan_id", plan.PlanID, "operations.total", intFact(len(plan.Operations)), "applied", intFact(len(applied)), "skipped", intFact(len(skipped)))
		if staleOverridden {
			p.Facts["allow_stale"] = "true"
			p.Warnings = append(p.Warnings, domain.ProjectionWarning{Code: "plan_stale_overridden", Message: "stale plan applied via --allow-stale", Hint: "vault facts changed after this plan was generated"})
		}
		addApplyReceiptProjection(&p, receipt)
		return p, nil
	})
}
func (s *Service) ListRepairPlans(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("repair.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		plans, actions := must1(listRepairPlans(root)), []domain.Action(nil)
		if len(plans) > 0 {
			actions = acts("apply", fmt.Sprintf("pinax repair apply --vault %s --plan %s --yes", shellQuote(root), shellQuote(plans[0].PlanID)))
		}
		return projWith("repair.list", "Repair plans read.", map[string]any{"plans": plans}, nil, actions, "plans", intFact(len(plans)))
	})
}
func (s *Service) applyRepairOperation(ctx context.Context, root string, op domain.RepairOperation) error {
	switch op.Kind {
	case "metadata_patch", "tags_patch":
		return s.applyRepairMetadataPatch(ctx, root, op.Path)
	case "archive_status_patch":
		return applyRepairFrontmatterPatch(root, op.Path, map[string]string{"status": "archived"})
	case "index_rebuild":
		_, err := s.RebuildIndex(ctx, VaultRequest{VaultPath: root})
		return err
	default:
		return nil
	}
}

type noteFact struct {
	note           domain.Note
	meta           map[string]string
	rel            string
	modTime        time.Time
	size           int64
	hasFrontmatter bool
}

func toVaultOpsFacts(facts []noteFact) []vaultops.Fact {
	out := make([]vaultops.Fact, len(facts))
	for i, f := range facts {
		out[i] = vaultops.Fact{Note: f.note, Meta: f.meta, Rel: f.rel, ModTime: f.modTime, Size: f.size, HasFrontmatter: f.hasFrontmatter}
	}
	return out
}
func scanNoteFacts(root string) ([]noteFact, error) {
	return walkMarkdownParallel(root, false, func(item walkMarkdownEntry, content []byte) (noteFact, bool, error) {
		raw := string(content)
		meta, body := splitFrontmatter(raw)
		if !isPinaxNoteFrontmatter(meta) {
			return noteFact{}, false, nil
		}
		note := parseNote(item.rel, raw)
		if isSystemIndexNote(note) {
			return noteFact{}, false, nil
		}
		info, err := item.entry.Info()
		if err != nil {
			return noteFact{}, false, err
		}
		note.UpdatedAt = trimmedOr(note.UpdatedAt, info.ModTime().UTC().Format(time.RFC3339))
		return noteFact{note: note, meta: meta, rel: item.rel, modTime: info.ModTime(), size: info.Size(), hasFrontmatter: strings.HasPrefix(raw, "---\n") && body != raw}, true, nil
	})
}
func buildVaultIssues(root string, facts []noteFact, stats domain.VaultStats, staleAfter time.Duration) []domain.VaultIssue {
	issues, titles := make([]domain.VaultIssue, 0), map[string][]noteFact{}
	outgoing, incoming := BuildEnhancedLinkGraph(notesFromFacts(facts))
	qRoot := shellQuote(root)
	nextMetadata, nextOrganize := acts("metadata_plan", "pinax metadata plan --vault "+qRoot), acts("organize_plan", "pinax organize plan --vault "+qRoot)
	for _, f := range facts {
		k := strings.ToLower(strings.TrimSpace(f.note.Title))
		titles[k] = append(titles[k], f)
		appendIf(&issues, f.note.Title == "" || (strings.TrimSuffix(filepath.Base(f.rel), filepath.Ext(f.rel)) == f.note.Title && !strings.Contains(f.note.Body, "# ") && f.meta["title"] == ""), vaultIssue("missing_title", "warning", f, "Note is missing an explicit title", []string{"Both frontmatter.title and an H1 heading are missing"}, nextMetadata))
		appendIf(&issues, len(f.note.Tags) == 0, vaultIssue("missing_tags", "info", f, "Note is missing tags", []string{"frontmatter.tags is empty"}, nextMetadata))
		appendIf(&issues, f.meta["schema_version"] != "pinax.note.v1" || f.meta["note_id"] == "", vaultIssue("missing_pinax_metadata", "warning", f, "Note is missing Pinax metadata", []string{"Requires schema_version=pinax.note.v1 and note_id"}, nextMetadata))
		appendIf(&issues, strings.TrimSpace(f.note.Body) == "", vaultIssue("empty_note", "warning", f, "Note body is empty", []string{"No body after frontmatter"}, acts("edit", fmt.Sprintf("pinax note show %s --vault %s", shellQuote(f.rel), qRoot))))
		appendIf(&issues, time.Since(f.modTime) > staleAfter, vaultIssue("stale_note", "info", f, "Note has not been updated for a long time", []string{"mtime=" + f.modTime.UTC().Format(time.RFC3339)}, acts("show", fmt.Sprintf("pinax note show %s --vault %s", shellQuote(f.rel), qRoot))))
		for _, link := range outgoing[f.rel] {
			issues = append(issues, linkIssueForFact(root, f, link)...)
		}
		appendIf(&issues, len(outgoing[f.rel]) == 0 && len(incoming[f.rel]) == 0, vaultIssue("orphan_note", "info", f, "Note has no bidirectional links", []string{"title=" + f.note.Title, "graph=incoming:0,outgoing:0"}, nextOrganize))
		if cleanRel := filepath.ToSlash(filepath.Clean(f.rel)); cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, ".pinax/") || filepath.IsAbs(f.rel) {
			issues = append(issues, vaultIssue("path_anomaly", "error", f, "Note path is unusual", []string{f.rel}, nil))
		}
	}
	for _, group := range titles {
		if len(group) > 1 && strings.TrimSpace(group[0].note.Title) != "" {
			for _, f := range group {
				issues = append(issues, vaultIssue("duplicate_title", "warning", f, "Duplicate title exists", []string{"title=" + f.note.Title}, nextOrganize))
			}
		}
	}
	appendIf(&issues, stats.IndexStatus != "fresh", domain.VaultIssue{Code: "index_stale", Severity: "warning", Message: "Local index is missing or stale", Evidence: []string{"index_status=" + stats.IndexStatus}, NextActions: acts("index_rebuild", "pinax index rebuild --vault "+qRoot)})
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Severity == issues[j].Severity {
			return issues[i].Code < issues[j].Code
		}
		return severityRank(issues[i].Severity) > severityRank(issues[j].Severity)
	})
	return issues
}
func notesFromFacts(facts []noteFact) []domain.Note {
	notes := make([]domain.Note, len(facts))
	for i, f := range facts {
		notes[i] = f.note
	}
	return notes
}
func assetAndVersionRepairIssues(root string, baseIssues []domain.VaultIssue) []domain.VaultIssue {
	issues, action := make([]domain.VaultIssue, 0), acts("asset_repair_plan", fmt.Sprintf("pinax asset repair --plan --vault %s --json", shellQuote(root)))
	if verify, err := pinaxassets.Verify(root); err == nil {
		for _, r := range verify.Results {
			switch r.Status {
			case "missing":
				issues = append(issues, domain.VaultIssue{Code: "asset_missing", Severity: "error", Path: r.Asset.Path, Message: "Asset manifest points to a missing file", Evidence: assetEvidence(r.Asset, "status=missing"), NextActions: action})
			case "changed":
				issues = append(issues, domain.VaultIssue{Code: "asset_hash_changed", Severity: "warning", Path: r.Asset.Path, Message: "Asset content hash does not match the manifest", Evidence: assetEvidence(r.Asset, "status=changed", "actual_sha256="+r.SHA256), NextActions: action})
			}
		}
	}
	if links, _, err := noteindex.ListAssetLinks(root); err == nil {
		linked := map[string]bool{}
		for _, l := range links {
			if l.Status == "resolved" {
				linked[l.AssetPath] = true
			} else if l.Status == "missing" {
				issues = append(issues, domain.VaultIssue{Code: "dangling_asset_link", Severity: "warning", Path: l.AssetPath, Message: "Note attachment reference points to a missing asset", Evidence: []string{"source=" + l.SourcePath, "raw=" + l.RawReference, fmt.Sprintf("line=%d", l.Line), "status=" + l.Status}, NextActions: action})
			}
		}
		if manifest, err := pinaxassets.Load(root); err == nil {
			for _, a := range manifest.Assets {
				appendIf(&issues, !linked[a.Path], domain.VaultIssue{Code: "orphan_manifest_entry", Severity: "info", Path: a.Path, Message: "Asset manifest entry has no resolved note reference", Evidence: assetEvidence(a, "linked_notes=0"), NextActions: action})
			}
		}
	}
	appendIf(&issues, len(baseIssues)+len(issues) > 0 && versionEvidenceMissing(root), domain.VaultIssue{Code: "version_evidence_missing", Severity: "warning", Message: "Current vault lacks version snapshot evidence", Evidence: []string{"snapshot=missing"}, NextActions: acts("snapshot", fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote("snapshot before repair")))})
	return issues
}
func projectTrashLifecycleIssues(root string) []domain.VaultIssue {
	issues, repairAct, trashAct := []domain.VaultIssue{}, acts("repair_plan", fmt.Sprintf("pinax repair plan --vault %s", shellQuote(root))), acts("trash_list", fmt.Sprintf("pinax trash list --vault %s --json", shellQuote(root)))
	if registry, err := loadProjectRegistry(root); err == nil {
		for _, project := range registry.Projects {
			workspaces, listErr := listProjectWorkspaces(root, project.Slug)
			if listErr != nil {
				issues = append(issues, domain.VaultIssue{Code: "project_workspace_registry_unreadable", Severity: "warning", Path: filepath.ToSlash(filepath.Join(".pinax", "project-workspaces", project.Slug)), Message: "Project workspace registry could not be read", Evidence: []string{"project=" + project.Slug, "error=" + listErr.Error()}, NextActions: repairAct})
				continue
			}
			for _, ws := range workspaces {
				if strings.TrimSpace(ws.WorkspacePath) == "" {
					continue
				}
				if wsPath, pathErr := safeJoin(root, ws.WorkspacePath); pathErr != nil {
					issues = append(issues, domain.VaultIssue{Code: "project_workspace_path_invalid", Severity: "warning", Path: ws.WorkspacePath, Message: "Project workspace path is invalid", Evidence: []string{"project=" + project.Slug, "subproject=" + ws.Subproject}, NextActions: repairAct})
				} else if info, statErr := os.Stat(wsPath); statErr != nil || !info.IsDir() {
					ev := []string{"project=" + project.Slug, "subproject=" + ws.Subproject, "workspace_path=" + ws.WorkspacePath}
					if statErr != nil {
						ev = append(ev, "error="+statErr.Error())
					}
					issues = append(issues, domain.VaultIssue{Code: "project_workspace_missing", Severity: "warning", Path: ws.WorkspacePath, Message: "Active project workspace path is missing", Evidence: ev, NextActions: repairAct})
				}
			}
		}
	}
	tombstones, err := loadTrashTombstones(root)
	if err != nil {
		return append(issues, domain.VaultIssue{Code: "trash_tombstones_unreadable", Severity: "warning", Path: tombstonesRel, Message: "Trash tombstones could not be read", Evidence: []string{"error=" + err.Error()}, NextActions: trashAct})
	}
	for objectID, ts := range tombstones {
		if ts.RestoredAt != "" || strings.TrimSpace(ts.TrashPath) == "" {
			continue
		}
		ev := []string{"object_id=" + defaultString(trashObjectID(ts), objectID), "object_kind=" + trashObjectKind(ts), "trash_path=" + ts.TrashPath}
		if trashPath, pathErr := safeJoin(root, ts.TrashPath); pathErr != nil {
			issues = append(issues, domain.VaultIssue{Code: "trash_backup_missing", Severity: "warning", Path: ts.TrashPath, Message: "Trash tombstone points to an invalid backup path", Evidence: append(ev, "error="+pathErr.Error()), NextActions: trashAct})
		} else if _, statErr := os.Stat(trashPath); statErr != nil {
			issues = append(issues, domain.VaultIssue{Code: "trash_backup_missing", Severity: "warning", Path: ts.TrashPath, Message: "Trash tombstone backup is missing", Evidence: append(ev, "error="+statErr.Error()), NextActions: trashAct})
		}
	}
	return issues
}
func assetEvidence(asset domain.Asset, extra ...string) []string {
	ev := []string{"asset_id=" + asset.ID, "path=" + asset.Path, "media_type=" + asset.MediaType}
	appendIf(&ev, asset.SHA256 != "", "manifest_sha256="+asset.SHA256)
	return append(ev, extra...)
}
func versionEvidenceMissing(root string) bool {
	if gitstore.HasSnapshot(root) {
		return false
	}
	snapshots, err := loadVersionSnapshots(root, 1)
	return err == nil && len(snapshots) == 0
}
func linkIssueForFact(root string, fact noteFact, link domain.NoteLink) []domain.VaultIssue {
	if link.Status == string(domain.LinkStatusBroken) || link.Broken {
		return []domain.VaultIssue{vaultIssue("broken_link", "warning", fact, "Note has broken links", linkEvidence(link), acts("repair_plan", fmt.Sprintf("pinax repair plan --vault %s", shellQuote(root))))}
	} else if link.Status == string(domain.LinkStatusAmbiguous) {
		return []domain.VaultIssue{vaultIssue("ambiguous_link", "warning", fact, "Note link target has multiple candidates", linkEvidence(link), acts("organize_plan", fmt.Sprintf("pinax organize plan --vault %s", shellQuote(root))))}
	}
	return nil
}
func linkEvidence(link domain.NoteLink) []string {
	ev := []string{"status=" + link.Status, "kind=" + link.Kind, "target=" + link.Target}
	appendIf(&ev, link.TargetRaw != "", "raw="+link.TargetRaw)
	appendIf(&ev, link.Line > 0, fmt.Sprintf("line=%d", link.Line))
	appendIf(&ev, link.Evidence != "", "resolver="+link.Evidence)
	for _, c := range link.Candidates {
		parts := []string{c.Path}
		appendIf(&parts, c.Title != "", c.Title)
		appendIf(&parts, c.NoteID != "", c.NoteID)
		ev = append(ev, "candidate="+strings.Join(parts, ":"))
	}
	return ev
}
func evidenceValue(evidence []string, key string) string {
	for _, item := range evidence {
		if v, ok := strings.CutPrefix(item, key+"="); ok {
			return v
		}
	}
	return ""
}
func buildRepairPlan(root string, facts []noteFact, stats domain.VaultStats, issues []domain.VaultIssue, elapsed time.Duration) domain.RepairPlan {
	created := time.Now().UTC()
	planID := repairPlanID(root, issues, created)
	plan := domain.RepairPlan{SchemaVersion: "pinax.repair_plan.v1", PlanID: planID, CreatedAt: created.Format(time.RFC3339), ExpiresAt: created.Add(7 * 24 * time.Hour).Format(time.RFC3339), VaultRoot: root, SourceCommand: fmt.Sprintf("pinax vault doctor --vault %s", shellQuote(root)), SourceFacts: repairSourceFacts(facts, stats), IssueSnapshot: issues, Operations: make([]domain.RepairOperation, 0, len(issues)), SkippedIssues: make([]domain.VaultIssue, 0), Status: "planned", ScanDurationMillis: elapsed.Milliseconds()}
	for _, issue := range issues {
		if op, ok := repairOperationForIssue(planID, issue); ok {
			plan.Operations = append(plan.Operations, op)
		} else {
			plan.SkippedIssues = append(plan.SkippedIssues, issue)
		}
	}
	return plan
}

type repairOpSpec struct{ kind, mode, risk string }

var (
	repairOpSpecs = map[string]repairOpSpec{
		"missing_pinax_metadata": {"metadata_patch", "automatic", "low"}, "missing_tags": {"tags_patch", "automatic", "low"},
		"index_stale": {"index_rebuild", "automatic", "low"}, "index_missing": {"index_rebuild", "automatic", "low"},
		"stale_note": {"archive_status_patch", "automatic", "medium"}, "broken_link": {"link_resolution", "manual_review", "review"},
		"ambiguous_link": {"link_rewrite", "manual_review", "review"}, "orphan_note": {"orphan_review", "manual_review", "review"},
		"duplicate_title": {"manual_review", "manual_review", "review"}, "empty_note": {"manual_review", "manual_review", "review"},
		"missing_title": {"manual_review", "manual_review", "review"},
	}
	passthroughManualRepairCodes = map[string]bool{
		"asset_missing": true, "asset_hash_changed": true, "orphan_manifest_entry": true, "dangling_asset_link": true,
		"version_evidence_missing": true, "trash_backup_missing": true, "trash_tombstones_unreadable": true,
		"project_workspace_registry_unreadable": true, "project_workspace_path_invalid": true, "project_workspace_missing": true,
	}
)

func repairOperationForIssue(planID string, issue domain.VaultIssue) (domain.RepairOperation, bool) {
	spec, ok := repairOpSpecs[issue.Code]
	if !ok {
		if !passthroughManualRepairCodes[issue.Code] {
			return domain.RepairOperation{}, false
		}
		spec = repairOpSpec{issue.Code, "manual_review", "review"}
	}
	target := evidenceValue(issue.Evidence, "target")
	if issue.Code == "orphan_note" {
		target = evidenceValue(issue.Evidence, "title")
	}
	return domain.RepairOperation{OperationID: repairOperationID(planID, issue), Kind: spec.kind, Mode: spec.mode, Risk: spec.risk, Path: issue.Path, Target: target, NoteID: issue.NoteID, IssueCode: issue.Code, Reason: issue.Message, Status: "planned", Evidence: issue.Evidence}, true
}
func repairPlanRequiresSnapshot(plan domain.RepairPlan) bool {
	return slices.ContainsFunc(plan.Operations, func(op domain.RepairOperation) bool { return op.Mode == "automatic" && op.Kind != "index_rebuild" })
}
func repairSourceFacts(facts []noteFact, stats domain.VaultStats) map[string]string {
	source := map[string]string{"notes": intFact(len(facts)), "index_status": stats.IndexStatus, "frontmatter_coverage": fmt.Sprint(stats.FrontmatterCoverage)}
	for _, f := range facts {
		p := "note." + f.rel
		source[p+".mtime"], source[p+".size"], source[p+".sha1"] = f.modTime.UTC().Format(time.RFC3339Nano), fmt.Sprint(f.size), noteFactHash(f)
	}
	return source
}
func noteFactHash(f noteFact) string {
	h := sha1.Sum([]byte(f.note.Title + "\x00" + f.note.Body + "\x00" + strings.Join(f.note.Tags, ",")))
	return hex.EncodeToString(h[:])
}
func repairPlanID(root string, issues []domain.VaultIssue, created time.Time) string {
	parts := []string{root, created.Format(time.RFC3339Nano)}
	for _, issue := range issues {
		parts = append(parts, issue.Code, issue.Path, issue.NoteID)
	}
	h := sha1.Sum([]byte(strings.Join(parts, "\x00")))
	return "repair-" + hex.EncodeToString(h[:])[:12]
}
func repairOperationID(planID string, issue domain.VaultIssue) string {
	h := sha1.Sum([]byte(planID + "\x00" + issue.Code + "\x00" + issue.Path + "\x00" + issue.NoteID))
	return "op-" + hex.EncodeToString(h[:])[:12]
}
func savePlanAsset(root, dir, id string, plan any) (string, error) {
	rel := filepath.ToSlash(filepath.Join(".pinax", dir, id+".json"))
	path, err := safeJoin(root, rel)
	if err != nil {
		return "", err
	}
	return rel, writeJSONAsset(path, plan)
}
func loadPlanAsset[T any](root, dir, planRef, kind, hint string, notFoundErr error) (T, error) {
	var zero T
	planRef, err := mustNonEmpty(planRef, "plan_required", kind+" plan id cannot be empty", hint)
	if err != nil {
		return zero, err
	}
	rel := planRef
	if !strings.Contains(planRef, "/") && !strings.HasSuffix(planRef, ".json") {
		rel = filepath.ToSlash(filepath.Join(".pinax", dir, planRef+".json"))
	}
	path, err := safeJoin(root, rel)
	if err != nil {
		return zero, err
	}
	return readJSONFile[T](path, notFoundErr)
}
func saveRepairPlan(root string, plan *domain.RepairPlan) error {
	rel, err := savePlanAsset(root, "repair-plans", plan.PlanID, plan)
	plan.SavedPath = rel
	return err
}
func loadRepairPlan(root, planRef string) (domain.RepairPlan, error) {
	plan, err := loadPlanAsset[domain.RepairPlan](root, "repair-plans", planRef, "repair", "Run pinax repair plan --save to generate a plan", nil)
	if err == nil && plan.SchemaVersion != "pinax.repair_plan.v1" {
		return domain.RepairPlan{}, cmdErr("repair_plan_schema_invalid", "repair plan schema is not supported", "Rerun pinax repair plan --save")
	}
	return plan, err
}
func listRepairPlans(root string) ([]domain.RepairPlan, error) {
	if dir, err := safeJoin(root, ".pinax/repair-plans"); err != nil {
		return nil, err
	} else if plans, err := readJSONFilesInDir(dir, func(p domain.RepairPlan) bool { return p.SchemaVersion == "pinax.repair_plan.v1" }); err != nil {
		return nil, err
	} else {
		sort.Slice(plans, func(i, j int) bool { return plans[i].CreatedAt > plans[j].CreatedAt })
		return plans, nil
	}
}
func ensureRepairPlanFresh(ctx context.Context, root string, plan *domain.RepairPlan) error {
	if plan == nil {
		return cmdErr("plan_required", "repair plan is required", "Rerun pinax repair plan --save")
	} else if plan.Status != "planned" {
		return cmdErr("repair_plan_not_planned", "repair plan status is not applicable", "Rerun pinax repair plan --save")
	}
	if plan.ExpiresAt != "" {
		if expires, err := time.Parse(time.RFC3339, plan.ExpiresAt); err == nil && time.Now().UTC().After(expires) {
			return cmdErr("plan_stale", "repair plan has expired", "pinax repair plan --vault <vault> --save")
		}
	}
	if objectBound, err := rebaseRepairPlanObjects(ctx, root, plan); err != nil || objectBound {
		return err
	}
	facts, err := scanNoteFacts(root)
	if err != nil {
		return err
	}
	current := repairSourceFacts(ordinaryNoteFacts(facts), vaultops.Stats(root, toVaultOpsFacts(facts), 0))
	for key, want := range plan.SourceFacts {
		if current[key] != want {
			return cmdErr("plan_stale", "repair plan does not match current vault facts", fmt.Sprintf("pinax repair plan --vault %s --save", shellQuote(root)))
		}
	}
	return nil
}
func (s *Service) applyRepairMetadataPatch(ctx context.Context, root, rel string) error {
	return runErr(func() error {
		path := must1(safeJoin(root, rel))
		content := string(must1(os.ReadFile(path)))
		note := parseNote(filepath.ToSlash(rel), content)
		if strings.TrimSpace(note.ID) == "" {
			note.ID = must1(s.allocateObjectID(identity.KindNote, root, rel))
		}
		updated := ensureFrontmatter(note, content)
		checkErr(os.WriteFile(path, []byte(updated), 0o644))
		parsed := parseNote(filepath.ToSlash(rel), updated)
		_ = must1(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, "repair.metadata:"+parsed.ID+":"+rel, parsed, ""))
		return nil
	})
}
func applyRepairFrontmatterPatch(root, rel string, fields map[string]string) error {
	return runErr(func() error {
		path := must1(safeJoin(root, rel))
		updated, _ := patchFrontmatterFields(string(must1(os.ReadFile(path))), fields)
		return atomicWriteFile(path, []byte(updated), 0o644)
	})
}
func vaultIssue(code, severity string, f noteFact, message string, evidence []string, actions []domain.Action) domain.VaultIssue {
	return domain.VaultIssue{Code: code, Severity: severity, Path: f.rel, NoteID: f.note.ID, Message: message, Evidence: evidence, NextActions: actions}
}
func noteAllTags(note domain.Note) []string { return noteops.AllTags(note) }
func wikiLinksInBody(body string) []string {
	seen := map[string]bool{}
	for _, m := range vaultWikiLinkPattern().FindAllStringSubmatch(body, -1) {
		if len(m) > 1 {
			if target := strings.TrimSpace(m[1]); target != "" {
				seen[target] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
func countIssuesBySeverity(issues []domain.VaultIssue) map[string]int {
	counts := map[string]int{"error": 0, "warning": 0, "info": 0}
	for _, issue := range issues {
		counts[issue.Severity]++
	}
	return counts
}
func nextActionsFromIssues(issues []domain.VaultIssue) []domain.Action {
	seen, actions := map[string]bool{}, make([]domain.Action, 0, 3)
	for _, issue := range issues {
		for _, a := range issue.NextActions {
			if key := a.Name + "\x00" + a.Command; !seen[key] {
				seen[key], actions = true, append(actions, a)
				if len(actions) >= 3 {
					return actions
				}
			}
		}
	}
	return actions
}

var (
	severityRanks            = map[string]int{"error": 3, "warning": 2}
	vaultWikiLinkPattern     = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\[\[([^\]]+)\]\]`) })
	vaultMarkdownLinkPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`!?\[[^\]]*\]\(([^)]+)\)`) })
)

func severityRank(s string) int { return max(severityRanks[s], 1) }

type SnapshotRequest struct {
	VaultPath, Message string
}
type VersionChangedRequest struct {
	VaultPath, SinceRevision string
}
type VersionHistoryRequest struct {
	VaultPath string
	Limit     int
}
type VersionDiffRequest struct {
	VaultPath, BaseRevision, TargetRevision string
}
type VersionShowRequest struct {
	VaultPath, Path, Revision string
}
type VersionRestorePlanRequest struct {
	VaultPath, Path, Revision string
}
type VersionRestoreApplyRequest struct {
	VaultPath, PlanID string
	Yes, AllowStale   bool
}

func (s *Service) VersionStatus(ctx context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("version.status", req.VaultPath, false, func(root string) (domain.Projection, error) {
		st := must1(s.versionBackend.Status(ctx, pinaxversion.StatusRequest{Root: root}))
		return projWith("version.status", "Version backend status checked.", st, nil, acts("snapshot", fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote("snapshot before organize"))), "version_backend", st.Backend, "snapshot_supported", boolFact(st.Capabilities.SnapshotSupported), "changed_paths_supported", boolFact(st.Capabilities.ChangedPathsSupported), "read_at_revision_supported", boolFact(st.Capabilities.ReadAtRevision), "diff_supported", boolFact(st.Capabilities.DiffSupported), "worktree_state", st.WorktreeState, "current_revision", st.CurrentRevision, "last_snapshot_id", st.LastSnapshotID, "last_snapshot_at", st.LastSnapshotAt)
	})
}
func (s *Service) VersionBackends(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("version.backends", req.VaultPath, false, func(root string) (domain.Projection, error) {
		backends := pinaxversion.AvailableBackends()
		p, _ := projWith("version.backends", "Version backends listed.", map[string]any{"backends": backends}, []string{root}, nil, "active_backend", "local", "backends", intFact(len(backends)))
		for i, b := range backends {
			px := fmt.Sprintf("backend.%d.", i+1)
			p.Facts[px+"name"], p.Facts[px+"active"], p.Facts[px+"snapshot_supported"] = b.Name, boolFact(b.Active), boolFact(b.Capabilities.SnapshotSupported)
		}
		return p, nil
	})
}
func (s *Service) VersionSnapshot(ctx context.Context, req SnapshotRequest) (domain.Projection, error) {
	return runVault("version.snapshot", req.VaultPath, true, func(root string) (domain.Projection, error) {
		bailIf(strings.TrimSpace(req.Message) == "", "message_required", "version snapshot requires --message", "Rerun and provide --message")
		snap := must1(s.versionBackend.Snapshot(ctx, pinaxversion.SnapshotRequest{Root: root, Message: req.Message}))
		appendEventWarned(root, "version.snapshot", "success", map[string]string{"snapshot_id": snap.SnapshotID})
		return projWith("version.snapshot", "Version snapshot recorded.", map[string]any{"snapshot": snap}, snap.Evidence, nil, "snapshot_id", snap.SnapshotID, "version_backend", snap.Backend, "message", snap.Message, "files", intFact(snap.Files), "bytes", fmt.Sprint(snap.Bytes), "content_hash", snap.ContentHash)
	})
}
func (s *Service) GitSnapshot(ctx context.Context, req SnapshotRequest) (domain.Projection, error) {
	return runVault("git.snapshot", req.VaultPath, false, func(root string) (domain.Projection, error) {
		bailIf(req.Message == "", "message_required", "Git snapshot requires --message", "Rerun and provide --message")
		checkErr(gitstore.Snapshot(ctx, root, req.Message))
		return projWith("git.snapshot", "Git snapshot recorded.", nil, []string{".pinax/last_snapshot"}, nil, "vault", root, "message", req.Message)
	})
}
func (s *Service) VersionChanged(ctx context.Context, req VersionChangedRequest) (domain.Projection, error) {
	return runVault("version.changed", req.VaultPath, false, func(root string) (domain.Projection, error) {
		since := must1(mustNonEmpty(req.SinceRevision, "revision_required", "version changed requires a since revision", "Provide --since <revision>"))
		changed := must1(s.versionBackend.ChangedSince(ctx, pinaxversion.ChangedSinceRequest{Root: root, SinceRevision: since}))
		return okProj("version.changed", "Version changed paths read.", map[string]any{"changed_paths": changed}, "since_revision", since, "changed", intFact(len(changed)))
	})
}
func (s *Service) VersionHistory(ctx context.Context, req VersionHistoryRequest) (domain.Projection, error) {
	return runVault("version.history", req.VaultPath, false, func(root string) (domain.Projection, error) {
		status := must1(s.versionBackend.Status(ctx, pinaxversion.StatusRequest{Root: root}))
		snapshots := must1(loadVersionSnapshots(root, req.Limit))
		latest := ""
		if len(snapshots) > 0 {
			latest = snapshots[0].SnapshotID
		}
		return okProj("version.history", "Version snapshot history read.", map[string]any{"snapshots": snapshots}, "version_backend", status.Backend, "snapshots", intFact(len(snapshots)), "latest_snapshot_id", latest)
	})
}
func (s *Service) VersionDiff(ctx context.Context, req VersionDiffRequest) (domain.Projection, error) {
	return runVault("version.diff", req.VaultPath, false, func(root string) (domain.Projection, error) {
		base, target := strings.TrimSpace(req.BaseRevision), strings.TrimSpace(req.TargetRevision)
		bailIf(base == "" || target == "", "revision_required", "version diff requires base and target revisions", "Provide --base <revision> --target <revision>")
		diff := must1(s.versionBackend.DiffSummary(ctx, pinaxversion.DiffSummaryRequest{Root: root, BaseRevision: base, TargetRevision: target}))
		return okProj("version.diff", "Version diff summary read.", map[string]any{"diff": diff}, "base_revision", diff.BaseRevision, "target_revision", diff.TargetRevision, "files_changed", intFact(diff.FilesChanged), "additions", intFact(diff.Additions), "deletions", intFact(diff.Deletions))
	})
}
func (s *Service) VersionShow(ctx context.Context, req VersionShowRequest) (domain.Projection, error) {
	return runVault("version.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		path := must1(versionops.CleanObjectPath(req.Path))
		rev := must1(mustNonEmpty(req.Revision, "revision_required", "version show requires a revision", "Provide --revision <revision>"))
		file := must1(s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: path, Revision: rev}))
		return projWith("version.show", "Historical file content read.", map[string]any{"file": file}, file.Evidence, nil, "path", file.Path, "revision", file.Revision, "version_backend", file.Backend, "bytes", fmt.Sprint(file.SizeBytes), "content_hash", file.ContentHash)
	})
}
func (s *Service) VersionRestorePlan(ctx context.Context, req VersionRestorePlanRequest) (domain.Projection, error) {
	return runVault("version.restore", req.VaultPath, false, func(root string) (domain.Projection, error) {
		res, resolveErr := s.ResolveVaultObjectForWrite(ctx, ResolverRequest{VaultPath: root, Query: req.Path, Scope: "all", Kind: "all"})
		if resolveErr != nil {
			return resolverWriteGuardErrorProjection("version.restore", res, resolveErr), resolveErr
		}
		path := ""
		if len(res.Candidates) == 1 {
			path = res.Candidates[0].Path
		} else {
			path = must1(versionops.CleanObjectPath(req.Path))
		}
		revision := must1(mustNonEmpty(req.Revision, "revision_required", "version restore requires a revision", "Provide --revision <revision>"))
		file, fileErr := s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: path, Revision: revision})
		fileEvidence, fileBackend, fileContentHash, filesChanged := []string{}, "local", "", 0
		if fileErr == nil {
			fileEvidence, fileBackend, fileContentHash = file.Evidence, file.Backend, file.ContentHash
		}
		if diff, diffErr := s.versionBackend.DiffSummary(ctx, pinaxversion.DiffSummaryRequest{Root: root, BaseRevision: "HEAD", TargetRevision: revision}); diffErr == nil {
			filesChanged = diff.FilesChanged
		}
		now, vaultHash, gitCommit := time.Now().UTC(), must1(versionVaultHash(root)), must1(gitstore.HeadCommit(ctx, root))
		bailIf(gitCommit == "" && fileErr != nil, domain.ErrorCodeVersionReadUnavailable, "version backend cannot read historical content for restore", "Take a git snapshot (pinax version snapshot) before generating a restore plan")
		op := domain.PlanOperation{Kind: "version_restore", Path: path, Reason: "Restore historical content via the version backend or legacy git checkout", Status: "planned", Evidence: fileEvidence}
		plan := domain.RestorePlan{SchemaVersion: "pinax.restore_plan.v1", PlanID: "restore_" + now.Format("20060102T150405Z"), CreatedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339), VaultRoot: root, VaultHash: vaultHash, Path: path, Revision: revision, GitCommit: gitCommit, VersionBackend: fileBackend, SnapshotID: latestVersionSnapshotID(root), ContentHash: fileContentHash, Operation: op}
		checkErr(saveRestorePlan(root, &plan))
		return projWith("version.restore", "Version restore plan generated.", map[string]any{"operations": []domain.PlanOperation{op}, "plan_id": plan.PlanID, "saved_path": plan.SavedPath, "files_changed": filesChanged}, nil, acts("snapshot", fmt.Sprintf("pinax version snapshot --vault %s --message %s", shellQuote(root), shellQuote("snapshot before restore")), "apply", fmt.Sprintf("pinax version restore apply --vault %s --plan %s --yes", shellQuote(root), shellQuote(plan.PlanID))), "writes", "false", "operations", "1", "requires_snapshot", "true", "path", path, "revision", revision, "version_backend", fileBackend, "files_changed", intFact(filesChanged), "plan_id", plan.PlanID, "saved_path", plan.SavedPath, "content_hash", fileContentHash, "git_commit", gitCommit)
	})
}
func (s *Service) VersionRestoreApply(ctx context.Context, req VersionRestoreApplyRequest) (domain.Projection, error) {
	tracker := newPipelineStageTracker(domain.PipelineKindRestore, strings.TrimSpace(req.PlanID), "", "apply")
	p, err := s.versionRestoreApply(ctx, req, tracker)
	tracker.finish(&p, err, pipelineStageCounts(p, "restored"))
	return p, err
}
func (s *Service) versionRestoreApply(ctx context.Context, req VersionRestoreApplyRequest, tracker *pipelineStageTracker) (domain.Projection, error) {
	if !req.Yes {
		return cmdErrProj("version.restore.apply", "approval_required", "version restore apply requires explicit approval", "Rerun with --yes after reviewing the restore plan")
	}
	return runVault("version.restore.apply", req.VaultPath, false, func(root string) (domain.Projection, error) {
		plan := must1(loadRestorePlan(root, req.PlanID))
		tracker.begin()
		staleOverridden := false
		if currentHash := must1(versionVaultHash(root)); plan.VaultHash != "" && currentHash != plan.VaultHash {
			if req.AllowStale {
				staleOverridden = true
			} else {
				e := cmdErr("restore_plan_stale", "vault changed since restore plan was generated", "Regenerate the restore plan with pinax version restore --plan before applying")
				p := domain.NewErrorProjection("version.restore.apply", e)
				p.Data = map[string]any{"plan_id": plan.PlanID}
				return p, e
			}
		}
		restoredHash, restoredBackend := plan.ContentHash, plan.VersionBackend
		if file, err := s.versionBackend.ReadFile(ctx, pinaxversion.ReadFileRequest{Root: root, Path: plan.Path, Revision: plan.Revision}); err == nil {
			path, mode := must1(safeJoin(root, file.Path)), os.FileMode(0o600)
			if info, statErr := os.Stat(path); statErr == nil {
				mode = info.Mode().Perm()
			}
			checkErr(os.MkdirAll(filepath.Dir(path), 0o755))
			checkErr(os.WriteFile(path, []byte(file.Content), mode))
			restoredHash, restoredBackend = file.ContentHash, file.Backend
		} else if gitErr := gitstore.RestorePathFromCommit(ctx, root, plan.GitCommit, plan.Path); gitErr != nil {
			failure, _ := writeReceipt(root, "restore", map[string]any{"plan_id": plan.PlanID, "path": plan.Path, "revision": plan.Revision, "status": "failed", "error": gitErr.Error(), "version_error": err.Error()})
			p := errorProjection("version.restore.apply", gitErr)
			p.Facts["receipt"] = failure
			return p, gitErr
		}
		receiptRel := must1(writeReceipt(root, "restore", map[string]any{"plan_id": plan.PlanID, "path": plan.Path, "revision": plan.Revision, "git_commit": plan.GitCommit, "version_backend": restoredBackend, "content_hash": restoredHash, "status": "applied", "local_write": true, "remote_write": false}))
		appendEventWarned(root, "version.restore.apply", "success", map[string]string{"plan_id": plan.PlanID, "path": plan.Path, "revision": plan.Revision})
		p, _ := projWith("version.restore.apply", "Version restore applied to local Markdown.", map[string]any{"plan_id": plan.PlanID, "receipt": receiptRel, "path": plan.Path, "revision": plan.Revision}, []string{receiptRel, ".pinax/events.jsonl"}, acts("history", fmt.Sprintf("pinax version history --vault %s --json", shellQuote(root))), "local_write", "true", "remote_write", "false", "plan_id", plan.PlanID, "path", plan.Path, "revision", plan.Revision, "version_backend", restoredBackend, "restored", "1", "content_hash", restoredHash)
		if staleOverridden {
			p.Facts["allow_stale"] = "true"
			p.Warnings = append(p.Warnings, domain.ProjectionWarning{Code: "plan_stale_overridden", Message: "stale plan applied via --allow-stale", Hint: "vault changed after this plan was generated"})
		}
		return p, nil
	})
}
func saveRestorePlan(root string, plan *domain.RestorePlan) error {
	rel, err := savePlanAsset(root, "restore-plans", plan.PlanID, plan)
	plan.SavedPath = rel
	return err
}
func loadRestorePlan(root, planRef string) (domain.RestorePlan, error) {
	plan, err := loadPlanAsset[domain.RestorePlan](root, "restore-plans", planRef, "restore", "Run pinax version restore --plan to generate a restore plan", cmdErr("restore_plan_not_found", "restore plan could not be loaded", "Run pinax version restore --plan to generate a fresh restore plan"))
	if err == nil && plan.SchemaVersion != "pinax.restore_plan.v1" {
		return domain.RestorePlan{}, cmdErr("restore_plan_schema_invalid", "restore plan schema is not supported", "Rerun pinax version restore --plan")
	}
	return plan, err
}
func versionVaultHash(root string) (string, error) {
	h, paths := sha1.New(), []string(nil)
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || path == root {
			return walkErr
		} else if rel, err := filepath.Rel(root, path); err != nil {
			return err
		} else if rel = filepath.ToSlash(rel); entry.IsDir() {
			return pick(rel == ".pinax" || rel == ".git", filepath.SkipDir, error(nil))
		} else {
			paths = append(paths, rel)
			return nil
		}
	}); err != nil {
		return "", err
	}
	sort.Strings(paths)
	for _, rel := range paths {
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			_, _ = fmt.Fprintf(h, "%s:%d:%d\n", rel, info.Size(), info.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func latestVersionSnapshotID(root string) string {
	if snaps, err := loadVersionSnapshots(root, 1); err == nil && len(snaps) > 0 {
		return snaps[0].SnapshotID
	}
	return ""
}
func loadVersionSnapshots(root string, limit int) (out []domain.VersionSnapshot, err error) {
	dir := filepath.Join(root, ".pinax", "version", "snapshots")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		appendIf(&names, !e.IsDir() && strings.HasSuffix(e.Name(), ".json"), e.Name())
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	names = names[:pick(limit > 0 && limit < len(names), limit, len(names))]
	err = runErr(func() error {
		out = make([]domain.VersionSnapshot, 0, len(names))
		for _, name := range names {
			out = append(out, must1(readJSONFile[domain.VersionSnapshot](filepath.Join(dir, name), nil)))
		}
		return nil
	})
	return out, err
}
func saveProjectRegistryProjection(root string, registry domain.ProjectRegistry, project domain.Project, created bool) (domain.Projection, error) {
	checkErr(saveProjectRegistry(root, registry))
	appendEventWarned(root, "project.create", "success", map[string]string{"project": project.Slug, "status": pick(created, "created", "updated")})
	return projWith("project.create", "Project created.", map[string]any{"project": project, "registry": registry}, nil, acts("switch", fmt.Sprintf("pinax project switch %s --vault %s", shellQuote(project.Slug), shellQuote(root))), "project", project.Slug, "name", project.Name, "notes_prefix", project.NotesPrefix, "current_project", registry.CurrentProject)
}
func loadProjectRegistry(root string) (domain.ProjectRegistry, error) {
	fallback := domain.ProjectRegistry{SchemaVersion: "pinax.projects.v1", Projects: []domain.Project{}}
	reg, ok, err := readJSONFileOptional(filepath.Join(root, ".pinax", "projects.json"), fallback)
	if err != nil || !ok {
		return fallback, err
	}
	reg.SchemaVersion, reg.Projects = trimmedOr(reg.SchemaVersion, "pinax.projects.v1"), pick(reg.Projects != nil, reg.Projects, []domain.Project{})
	return reg, nil
}
func saveProjectRegistry(root string, reg domain.ProjectRegistry) error {
	reg.SchemaVersion, reg.Projects = "pinax.projects.v1", pick(reg.Projects != nil, reg.Projects, []domain.Project{})
	sort.Slice(reg.Projects, func(i, j int) bool { return reg.Projects[i].Slug < reg.Projects[j].Slug })
	return writeJSONAsset(filepath.Join(root, ".pinax", "projects.json"), reg)
}
func validateProjectSlug(slug string) error {
	if slug == "" {
		return cmdErr("project_slug_required", "Project requires a slug", "Run pinax project create <slug> --name <name>")
	}
	for _, r := range slug {
		if !unicode.IsLower(r) && !unicode.IsDigit(r) && r != '-' && r != '_' {
			return cmdErr("invalid_project_slug", "Project slug may only contain lowercase letters, numbers, -, and _", "For example, pinax project create research")
		}
	}
	return nil
}
func validateProjectPrefix(prefix string) error {
	if clean := filepath.ToSlash(filepath.Clean(prefix)); clean == "." || filepath.IsAbs(prefix) || strings.HasPrefix(clean, "../") || clean == ".." || strings.HasPrefix(clean, ".pinax") {
		return cmdErr("unsafe_project_prefix", "Project notes prefix must be inside the vault and must not point to .pinax", "Use a prefix like notes/research")
	}
	return nil
}
func loadStorageProfile(root string) (domain.StorageProfile, error) {
	fallback := domain.StorageProfile{SchemaVersion: "pinax.storage.v1", Backend: "local", Local: &domain.LocalStorage{Root: root}}
	p, ok, err := readJSONFileOptional(filepath.Join(root, ".pinax", "storage.json"), fallback)
	if err != nil || !ok {
		return fallback, err
	}
	p.SchemaVersion, p.Backend = trimmedOr(p.SchemaVersion, "pinax.storage.v1"), trimmedOr(p.Backend, "local")
	return p, nil
}
func saveStorageProfile(root string, p domain.StorageProfile) error {
	p.SchemaVersion = "pinax.storage.v1"
	return writeJSONAsset(filepath.Join(root, ".pinax", "storage.json"), p)
}
func storageProjection(command, summary string, profile domain.StorageProfile) domain.Projection {
	p, _ := okProj(command, summary, map[string]any{"storage": profile, "network_checked": false}, "backend", profile.Backend)
	if profile.Backend == "s3" && profile.S3 != nil {
		cred := pick(profile.S3.Profile != "", "profile:"+profile.S3.Profile, "environment")
		setNonEmptyFacts(p.Facts, "bucket", profile.S3.Bucket, "region", profile.S3.Region, "prefix", profile.S3.Prefix, "endpoint", profile.S3.Endpoint, "credential_source", cred)
	} else if profile.Backend == "local" && profile.Local != nil {
		p.Facts["root"] = profile.Local.Root
	}
	return p
}
func readJSONFile[T any](path string, notFoundErr error) (T, error) {
	var out T
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && notFoundErr != nil {
			return out, notFoundErr
		}
		return out, err
	}
	return out, json.Unmarshal(b, &out)
}
func readJSONFileOptional[T any](path string, fallback T) (T, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fallback, false, nil
	} else if err != nil {
		return fallback, false, err
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		return fallback, false, err
	}
	return out, true, nil
}
func readJSONFilesInDir[T any](dir string, keep func(T) bool) ([]T, error) {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var out []T
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			return walkErr
		}
		item, err := readJSONFile[T](path, nil)
		appendIf(&out, err == nil && (keep == nil || keep(item)), item)
		return err
	})
	return out, err
}
func writeJSONAsset(path string, value any) error {
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	return safeio.WriteJSONAtomic(path, value, mode)
}
func ensureVaultAssets(root string) error {
	if err := os.MkdirAll(filepath.Join(root, ".pinax"), 0o755); err != nil {
		return err
	}
	return ensureEventLog(root)
}

type walkMarkdownEntry struct {
	path, rel string
	entry     fs.DirEntry
}

func walkMarkdownParallel[T any](root string, checkSymlink bool, parse func(item walkMarkdownEntry, content []byte) (T, bool, error)) ([]T, error) {
	root, err := cleanVaultPath(root)
	if err != nil {
		return nil, err
	}
	entries := make([]walkMarkdownEntry, 0, 64)
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		} else if entry.IsDir() {
			if shouldSkipVaultWalkDir(entry.Name()) || (checkSymlink && vaultWalkEscapes(root, path, entry)) {
				return filepath.SkipDir
			}
			return nil
		} else if !strings.EqualFold(filepath.Ext(path), ".md") || (checkSymlink && vaultWalkEscapes(root, path, entry)) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		appendIf(&entries, err == nil, walkMarkdownEntry{path, filepath.ToSlash(rel), entry})
		return err
	}); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return make([]T, 0), nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	type parsedResult struct {
		item T
		keep bool
		err  error
	}
	results := make([]parsedResult, len(entries))
	runOne := func(idx int) {
		content, err := os.ReadFile(entries[idx].path)
		if err != nil {
			results[idx] = parsedResult{err: err}
			return
		}
		val, keep, err := parse(entries[idx], content)
		results[idx] = parsedResult{val, keep, err}
	}
	if len(entries) <= 16 {
		for idx := range entries {
			runOne(idx)
		}
	} else {
		workers := min(max(runtime.GOMAXPROCS(0), 1), 16)
		jobs := make(chan int, workers*2)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					runOne(idx)
				}
			}()
		}
		for idx := range entries {
			jobs <- idx
		}
		close(jobs)
		wg.Wait()
	}
	out := make([]T, 0, len(entries))
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		} else if r.keep {
			out = append(out, r.item)
		}
	}
	return out, nil
}
func parseScannedNote(rel string, content []byte, skipJournal bool) (domain.Note, bool, error) {
	meta, _, _ := markdownnote.ParseFrontmatter(content)
	if !isPinaxNoteFrontmatter(meta) {
		return domain.Note{}, false, nil
	}
	note := parseNote(rel, string(content))
	if isSystemIndexNote(note) || (skipJournal && isSystemJournalNote(note)) {
		return domain.Note{}, false, nil
	}
	signals, err := domain.ParseTrustSignals(content)
	if err != nil {
		return domain.Note{}, false, cmdErr("trust_field_invalid", fmt.Sprintf("%s in %s", err.Error(), rel), "Fix the timestamp to ISO8601 with UTC offset, or remove the trust field")
	}
	note.Trust = &signals
	return note, true, nil
}
func scanNotes(root string) ([]domain.Note, error) {
	return walkMarkdownParallel(root, true, func(item walkMarkdownEntry, content []byte) (domain.Note, bool, error) {
		note, keep, err := parseScannedNote(item.rel, content, false)
		if keep && err == nil {
			note.ContentDigest = collaborationRevision(string(content))
		}
		return note, keep, err
	})
}
func scanNotesWithoutDigest(root string) ([]domain.Note, error) {
	return walkMarkdownParallel(root, true, func(item walkMarkdownEntry, content []byte) (domain.Note, bool, error) {
		return parseScannedNote(item.rel, content, false)
	})
}
func scanIndexRefreshNotes(root string) ([]domain.Note, []string, error) {
	type scanItem struct {
		note       domain.Note
		failedPath string
	}
	items, err := walkMarkdownParallel(root, true, func(item walkMarkdownEntry, content []byte) (scanItem, bool, error) {
		note, keep, err := parseScannedNote(item.rel, content, true)
		if !keep || err != nil {
			return scanItem{}, false, err
		} else if strings.TrimSpace(note.Path) == "" || strings.TrimSpace(note.ID) == "" {
			return scanItem{failedPath: item.rel}, true, nil
		}
		return scanItem{note: note}, true, nil
	})
	if err != nil {
		return nil, nil, err
	}
	notes, failed := make([]domain.Note, 0, len(items)), make([]string, 0)
	for _, it := range items {
		if it.failedPath != "" {
			failed = append(failed, it.failedPath)
		} else if it.note.Path != "" {
			notes = append(notes, it.note)
		}
	}
	return notes, failed, nil
}
func indexRefreshWorkerCount(total int) int {
	w := min(max(runtime.GOMAXPROCS(0), 1), 8)
	if total > 0 && w > total {
		return total
	}
	return w
}
func isOrdinaryNote(n domain.Note) bool { return !isSystemIndexNote(n) && !isSystemJournalNote(n) }
func ordinaryNotes(notes []domain.Note) []domain.Note {
	out := make([]domain.Note, 0, len(notes))
	for _, n := range notes {
		appendIf(&out, isOrdinaryNote(n), n)
	}
	return out
}
func ordinaryNoteFacts(facts []noteFact) []noteFact {
	out := make([]noteFact, 0, len(facts))
	for _, f := range facts {
		appendIf(&out, isOrdinaryNote(f.note), f)
	}
	return out
}
func shouldSkipVaultWalkDir(name string) bool { return strings.HasPrefix(name, ".") || name == "dist" }
func vaultWalkEscapes(root, path string, entry fs.DirEntry) bool {
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return true
	}
	cleanRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		cleanRoot = filepath.Clean(root)
	}
	target = filepath.Clean(target)
	return target != cleanRoot && !strings.HasPrefix(target, cleanRoot+string(os.PathSeparator))
}
func isPinaxNoteFrontmatter(meta map[string]string) bool {
	return meta["schema_version"] == "pinax.note.v1"
}
func isSystemIndexNote(note domain.Note) bool {
	p := filepath.ToSlash(note.Path)
	return note.Kind == "index" && (strings.HasPrefix(p, "index/") || strings.HasPrefix(p, "notes/index/") || strings.HasPrefix(p, "notes/daily/"))
}
func isSystemJournalNote(note domain.Note) bool {
	p := filepath.ToSlash(note.Path)
	return (note.Kind == "daily" || note.Kind == "weekly" || note.Kind == "monthly") && (strings.HasPrefix(p, note.Kind+"/") || strings.HasPrefix(p, "notes/"+note.Kind+"/"))
}
func parseNote(rel, content string) domain.Note {
	if doc, err := markdownnote.ParseFull(rel, []byte(content)); err == nil {
		return doc.Note
	}
	meta, body := splitFrontmatter(content)
	title := firstNonEmpty(meta["title"], firstHeading(body), strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel)))
	return domain.Note{ID: meta["note_id"], Title: title, Path: rel, Tags: parseTags(meta["tags"]), Labels: parseTags(meta["labels"]), Body: strings.TrimSpace(body), Frontmatter: meta, Project: meta["project"], Subproject: meta["subproject"], Folder: meta["folder"], Kind: meta["kind"], Status: meta["status"], BoardColumn: meta["board_column"], Milestone: meta["milestone"], Priority: meta["priority"], Due: meta["due"], DueAt: meta["due_at"], BlockedBy: parseTags(meta["blocked_by"]), CreatedAt: meta["created_at"], UpdatedAt: meta["updated_at"]}
}
func splitFrontmatter(content string) (map[string]string, string) {
	meta := map[string]string{}
	if !strings.HasPrefix(content, "---\n") {
		return meta, content
	}
	scanner, lines := bufio.NewScanner(strings.NewReader(content[4:])), []string(nil)
	for scanner.Scan() {
		if line := scanner.Text(); line == "---" {
			remaining := strings.TrimPrefix(content, "---\n"+strings.Join(lines, "\n")+"\n---")
			for _, item := range lines {
				if k, v, ok := strings.Cut(item, ":"); ok {
					meta[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), "\"")
				}
			}
			return meta, strings.TrimPrefix(remaining, "\n")
		} else {
			lines = append(lines, line)
		}
	}
	return meta, content
}
func firstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if h, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(h)
		}
	}
	return ""
}
func parseTags(raw string) []string {
	if raw = strings.Trim(strings.TrimSpace(raw), "[]"); raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	tags := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.Trim(strings.TrimSpace(p), "\""); p != "" {
			tags = append(tags, p)
		}
	}
	return tags
}
func noteNeedsMetadata(note domain.Note) bool {
	return note.ID == "" || note.Title == "" || len(note.Tags) == 0
}
func noteNeedsMetadataInVault(root string, note domain.Note) bool {
	if noteNeedsMetadata(note) {
		return true
	} else if path, err := safeJoin(root, note.Path); err != nil {
		return true
	} else if payload, err := os.ReadFile(path); err != nil {
		return true
	} else {
		meta, _ := splitFrontmatter(string(payload))
		return strings.TrimSpace(meta["schema_version"]) == ""
	}
}
func ensureFrontmatter(note domain.Note, content string) string {
	meta, body := splitFrontmatter(content)
	meta["schema_version"], meta["note_id"], meta["title"], meta["tags"] = trimmedOr(meta["schema_version"], "pinax.note.v1"), trimmedOr(meta["note_id"], note.ID), trimmedOr(meta["title"], note.Title), trimmedOr(meta["tags"], "[]")
	var b strings.Builder
	b.WriteString("---\n")
	for _, k := range []string{"schema_version", "note_id", "title", "tags"} {
		b.WriteString(k + ": " + meta[k] + "\n")
	}
	return b.String() + "---\n\n" + strings.TrimLeft(body, "\n")
}
func deterministicShortID(value string) string {
	sum := sha1.Sum([]byte(filepath.ToSlash(value)))
	return "note_" + hex.EncodeToString(sum[:])[:12]
}
func slugify(title string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteRune('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
func findProject(root, slug string) (domain.Project, error) {
	reg, err := loadProjectRegistry(root)
	if err != nil {
		return domain.Project{}, err
	} else if idx := slices.IndexFunc(reg.Projects, func(p domain.Project) bool { return p.Slug == slug }); idx >= 0 {
		return reg.Projects[idx], nil
	}
	return domain.Project{}, cmdErr("project_not_found", "Project not found", "Run pinax project list to view available projects")
}
func uniqueVaultRelPath(root, rel string, checkErr bool) (string, error) {
	ext := filepath.Ext(rel)
	base, candidate := strings.TrimSuffix(rel, ext), rel
	for i := 2; ; i++ {
		path, err := safeJoin(root, candidate)
		if err != nil {
			return "", err
		} else if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return filepath.ToSlash(candidate), nil
		} else if checkErr && err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s-%d%s", base, i, ext)
	}
}
func nextNotePath(root, rel string) (string, error) { return uniqueVaultRelPath(root, rel, false) }
func uniqueTrashRel(root, notePath string, now time.Time) (string, error) {
	return uniqueVaultRelPath(root, filepath.ToSlash(filepath.Join(".pinax", "trash", now.UTC().Format("20060102"), strings.TrimPrefix(notePath, "notes/"))), true)
}
func buildNoteContentWithObjectID(noteID, title, project, folder, kind string, tags []string, status, now, body string) string {
	return renderFrontmatter(map[string]string{"schema_version": "pinax.note.v1", "note_id": noteID, "title": title, "tags": formatTags(cleanTags(tags)), "project": project, "folder": folder, "kind": kind, "status": status, "created_at": now, "updated_at": now}, strings.TrimSpace(body)+"\n")
}
func noteBodyFromRequest(req CreateNoteRequest) (string, error) {
	sources := 0
	for _, v := range []string{req.Body, req.SourcePath, req.StdinBody} {
		if v != "" {
			sources++
		}
	}
	if sources > 1 {
		return "", cmdErr("note_source_conflict", "note new can use only one body source", "Keep only one of --body, --from, or --stdin")
	} else if req.SourcePath != "" {
		b, err := os.ReadFile(req.SourcePath)
		return string(b), err
	} else if req.StdinBody != "" {
		return req.StdinBody, nil
	}
	return req.Body, nil
}

type editorCommand struct {
	Raw        string   `json:"raw"`
	Executable string   `json:"executable"`
	Args       []string `json:"args,omitempty"`
}

func parseEditorCommand(value string) (editorCommand, error) {
	if value = strings.TrimSpace(value); value == "" {
		return editorCommand{}, cmdErr("editor_not_configured", "Editor is not configured", "Set $EDITOR or pass --editor")
	} else if parts, err := splitCommandLine(value); err != nil {
		return editorCommand{}, cmdErr("editor_parse_failed", "Editor command could not be parsed", "Use a simple command or pass a wrapper script")
	} else if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		return editorCommand{}, cmdErr("editor_not_configured", "Editor is not configured", "Set $EDITOR or pass --editor")
	} else {
		return editorCommand{Raw: value, Executable: parts[0], Args: parts[1:]}, nil
	}
}
func splitCommandLine(value string) ([]string, error) {
	var parts []string
	var b strings.Builder
	quote, escaped := rune(0), false
	for _, r := range value {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
		case r == ' ' || r == '\t' || r == '\n':
			if b.Len() > 0 {
				parts = append(parts, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if escaped {
		b.WriteRune('\\')
	} else if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	appendIf(&parts, b.Len() > 0, b.String())
	return parts, nil
}
func noteCreatePrefix(root string, req CreateNoteRequest) (string, error) {
	if req.Dir != "" {
		return validateNoteDir(req.Dir)
	}
	folder, err := validateOptionalNoteFolder(req.Folder)
	if err != nil {
		return "", err
	}
	base := ""
	if req.Project != "" {
		p, err := findProject(root, req.Project)
		if err != nil {
			return "", err
		}
		base = p.NotesPrefix
	}
	if folder != "" {
		return filepath.ToSlash(filepath.Join(base, folder)), nil
	}
	return base, nil
}
func validateOptionalNoteFolder(folder string) (string, error) {
	if folder = strings.TrimSpace(folder); folder == "" {
		return "", nil
	}
	clean := filepath.ToSlash(filepath.Clean(folder))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(folder) || clean == ".pinax" || strings.HasPrefix(clean, ".pinax/") || clean == "notes" || strings.HasPrefix(clean, "notes/") {
		return "", cmdErr("unsafe_note_folder", "note folder must be a relative directory under Project or notes", "Use a folder like inbox, reference, or work/research")
	}
	return clean, nil
}
func validateNoteDir(dir string) (string, error) {
	if dir = strings.TrimSpace(dir); dir == "" {
		return "notes", nil
	}
	clean := filepath.ToSlash(filepath.Clean(dir))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(dir) || clean == ".pinax" || strings.HasPrefix(clean, ".pinax/") {
		return "", cmdErr("unsafe_note_path", "note directory must be under vault notes/", "Use a directory like work or notes/work")
	} else if clean == "notes" || strings.HasPrefix(clean, "notes/") {
		return clean, nil
	}
	return filepath.ToSlash(filepath.Join("notes", clean)), nil
}
func validateNoteSlug(slug string) error {
	if clean := filepath.ToSlash(filepath.Clean(slug)); clean == "." || clean == ".." || strings.Contains(clean, "/") || strings.HasPrefix(clean, ".") || filepath.IsAbs(slug) {
		return cmdErr("invalid_note_slug", "note slug must be a single safe filename", "Use a slug like daily-review")
	}
	return nil
}

type noteRefAmbiguousError struct {
	*domain.CommandError
	Ref        string
	Candidates []domain.Note
}

func (e *noteRefAmbiguousError) Unwrap() error { return e.CommandError }
func resolveNoteRef(notes []domain.Note, ref string) (domain.Note, error) {
	if ref = strings.TrimSpace(ref); ref == "" {
		return domain.Note{}, cmdErr("note_ref_required", "note reference is required", "Provide a note_id, path, or title")
	}
	needle := filepath.ToSlash(strings.TrimPrefix(ref, "notes/"))
	var titleMatches, stemMatches []domain.Note
	for _, n := range notes {
		if n.ID == ref || n.Path == ref || strings.TrimPrefix(n.Path, "notes/") == needle {
			return n, nil
		}
		appendIf(&stemMatches, strings.TrimSuffix(filepath.Base(n.Path), filepath.Ext(n.Path)) == ref, n)
		appendIf(&titleMatches, n.Title == ref || journalNoteShellFriendlyAlias(n) == ref, n)
	}
	for _, matches := range [][]domain.Note{stemMatches, titleMatches} {
		if len(matches) == 1 {
			return matches[0], nil
		} else if len(matches) > 1 {
			return domain.Note{}, &noteRefAmbiguousError{CommandError: cmdErr("note_ref_ambiguous", "Note reference has multiple candidates", "Retry with a note_id or full path"), Ref: ref, Candidates: matches}
		}
	}
	return domain.Note{}, cmdErr("note_not_found", "Note not found", "Run pinax note list to view available notes")
}
func noteMatchesQuery(note domain.Note, req NoteListRequest) bool {
	return noteops.MatchesList(note, noteops.ListRequest{Project: req.Project, Group: req.Group, Folder: req.Folder, Kind: req.Kind, Status: req.Status, CreatedAfter: req.CreatedAfter, UpdatedAfter: req.UpdatedAfter, UpdatedBefore: req.UpdatedBefore, PathPrefix: req.PathPrefix, Tags: req.Tags})
}
func sortNotes(notes []domain.Note, req NoteListRequest) {
	sort.SliceStable(notes, func(i, j int) bool {
		switch req.Sort {
		case "path":
			return notes[i].Path < notes[j].Path
		case "title":
			return notes[i].Title < notes[j].Title
		default:
			return notes[i].UpdatedAt > notes[j].UpdatedAt
		}
	})
}
func containsString(values []string, want string) bool { return slices.Contains(values, want) }
func (s *Service) loadMutableNoteForWrite(ctx context.Context, vaultPath, noteRef string) (root string, note domain.Note, path, content string, meta map[string]string, err error) {
	err = runErr(func() error {
		root = must1(cleanVaultPath(vaultPath))
		res, rErr := s.ResolveManagedObjectForMutation(ctx, ResolverRequest{VaultPath: root, Query: noteRef, Scope: "registered", Kind: "note"})
		if rErr != nil {
			if len(res.Candidates) > 1 {
				return &resolverNoteAmbiguousError{CommandError: cmdErr(domain.ErrorCodeVaultObjectRefAmbiguous, "note write query matched multiple candidates", "Retry with a more specific note_id, filename, or full path"), Result: res}
			}
			return rErr
		} else if len(res.Candidates) == 0 {
			bailErr("note_not_found", "Note not found", "Run pinax note list to view available notes")
		}
		notes := must1(scanNotes(root))
		idx := slices.IndexFunc(notes, func(n domain.Note) bool { return n.Path == res.Candidates[0].Path })
		bailIf(idx < 0, "note_not_found", "Note not found", "Run pinax index refresh, then retry")
		root, note, path, content, meta, err = loadMutableResolvedNote(root, notes[idx])
		return err
	})
	return root, note, path, content, meta, err
}
func loadMutableResolvedNote(root string, note domain.Note) (r string, n domain.Note, path, content string, meta map[string]string, err error) {
	err = runErr(func() error {
		path = must1(safeJoin(root, note.Path))
		content = string(must1(os.ReadFile(path)))
		meta, _ = splitFrontmatter(content)
		meta["schema_version"] = trimmedOr(meta["schema_version"], "pinax.note.v1")
		bailIf(strings.TrimSpace(meta["note_id"]) == "", "identity_migration_required", "note has no canonical object identity", "Run pinax record identity audit, then save and apply an identity migration plan")
		meta["title"], r, n = trimmedOr(meta["title"], note.Title), root, note
		return nil
	})
	return
}
func loadMutableNote(vaultPath, noteRef string) (root string, note domain.Note, path, content string, meta map[string]string, body string, err error) {
	err = runErr(func() error {
		root = must1(cleanVaultPath(vaultPath))
		note = must1(resolveNoteRef(must1(scanNotes(root)), noteRef))
		root, note, path, content, meta, err = loadMutableResolvedNote(root, note)
		checkErr(err)
		meta["tags"] = trimmedOr(meta["tags"], formatTags(note.Tags))
		_, body = splitFrontmatter(content)
		return nil
	})
	return root, note, path, content, meta, body, err
}
func patchFrontmatterFields(content string, fields map[string]string) (string, bool) {
	return patchFrontmatterFieldsRemoving(content, fields, nil)
}
func patchFrontmatterFieldsRemoving(content string, fields map[string]string, removeKeys []string) (string, bool) {
	if !strings.HasPrefix(content, "---\n") {
		return renderFrontmatter(maps.Clone(fields), strings.TrimLeft(content, "\n")), true
	}
	end := strings.Index(content[4:], "\n---")
	if end < 0 {
		return renderFrontmatter(maps.Clone(fields), content), true
	}
	front, body := content[4:4+end], strings.TrimPrefix(content[4+end+len("\n---"):], "\n")
	lines, seen, remove := strings.Split(front, "\n"), map[string]bool{}, map[string]bool{}
	for _, k := range removeKeys {
		remove[k] = true
	}
	kept := lines[:0]
	for _, line := range lines {
		key, _, ok := strings.Cut(line, ":")
		if trimmed := strings.TrimSpace(line); trimmed == "" || strings.HasPrefix(trimmed, "#") || !ok {
			kept = append(kept, line)
			continue
		}
		if key = strings.TrimSpace(key); remove[key] {
			continue
		}
		if v, ok := fields[key]; ok {
			line, seen[key] = key+": "+v, true
		}
		kept = append(kept, line)
	}
	for _, k := range orderedFrontmatterKeys(fields) {
		appendIf(&kept, !seen[k] && strings.TrimSpace(fields[k]) != "", k+": "+fields[k])
	}
	return "---\n" + strings.Join(kept, "\n") + "\n---\n\n" + strings.TrimLeft(body, "\n"), false
}

var preferredFrontmatterKeys = []string{"schema_version", "note_id", "title", "tags", "project", "folder", "kind", "status", "created_at", "updated_at"}

func orderedFrontmatterKeys(fields map[string]string) []string {
	seen := map[string]bool{}
	var keys, extra []string
	for _, k := range preferredFrontmatterKeys {
		if _, ok := fields[k]; ok {
			keys, seen[k] = append(keys, k), true
		}
	}
	for k := range fields {
		appendIf(&extra, !seen[k], k)
	}
	sort.Strings(extra)
	return append(keys, extra...)
}
func commitNoteContent(currentPath, targetPath, content string) error {
	if err := atomicWriteFile(targetPath, []byte(content), 0o600); err != nil {
		return err
	} else if filepath.Clean(currentPath) != filepath.Clean(targetPath) {
		if err := os.Remove(currentPath); err != nil {
			return fmt.Errorf("note saved at %s but old file remains: %w", targetPath, err)
		}
	}
	return nil
}
func renderFrontmatter(meta map[string]string, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	for _, k := range orderedFrontmatterKeys(meta) {
		if v := strings.TrimSpace(meta[k]); v != "" {
			b.WriteString(k + ": " + v + "\n")
		}
	}
	return b.String() + "---\n\n" + strings.TrimLeft(body, "\n")
}
func noteMutationProjection(command, summary, path string, meta map[string]string) domain.Projection {
	p, _ := okProj(command, summary, map[string]any{"path": path, "frontmatter": meta}, "path", path, "note_id", meta["note_id"], "title", meta["title"])
	return p
}
func mergeTags(existing, add []string) []string {
	seen := map[string]bool{}
	for _, t := range append(cleanTags(existing), cleanTags(add)...) {
		seen[t] = true
	}
	return slices.Sorted(maps.Keys(seen))
}
func removeTags(existing, remove []string) []string {
	blocked, out := map[string]bool{}, make([]string, 0)
	for _, t := range cleanTags(remove) {
		blocked[t] = true
	}
	for _, t := range cleanTags(existing) {
		appendIf(&out, !blocked[t], t)
	}
	sort.Strings(out)
	return out
}
func cleanVaultPath(path string) (string, error) {
	abs, err := filepath.Abs(trimmedOr(path, "."))
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}
func safeJoin(root, rel string) (string, error) {
	slash := filepath.ToSlash(rel)
	if filepath.IsAbs(rel) || strings.Contains(slash, "../") || strings.HasPrefix(slash, "..") {
		return "", cmdErr("unsafe_path", "Path escapes the vault boundary", "")
	}
	clean := filepath.Clean(filepath.Join(root, filepath.FromSlash(rel)))
	if clean != root && !strings.HasPrefix(clean, root+string(os.PathSeparator)) {
		return "", cmdErr("unsafe_path", "Path escapes the vault boundary", "")
	}
	return clean, nil
}
func ensureEventLog(root string) error {
	path := filepath.Join(root, ".pinax", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	} else if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND, 0o644); err != nil {
		return err
	} else {
		return f.Close()
	}
}
func warnPersistFailure(op string, err error) {
	fmt.Fprintf(os.Stderr, "pinax: failed to persist %s: %v\n", op, err)
}
func appendEventWarned(root, eventType, status string, facts map[string]string) {
	if err := appendEvent(root, eventType, status, facts); err != nil {
		warnPersistFailure("event "+eventType, err)
	}
}
func appendEvent(root, eventType, status string, facts map[string]string) error {
	return runErr(func() error {
		checkErr(ensureEventLog(root))
		b := must1(json.Marshal(map[string]any{"schema_version": "pinax.event.v1", "type": eventType, "status": status, "ts": time.Now().UTC().Format(time.RFC3339), "facts": facts}))
		f := must1(os.OpenFile(filepath.Join(root, ".pinax", "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644))
		_, wErr := f.Write(append(b, '\n'))
		return errors.Join(wErr, f.Close())
	})
}
func errorProjection(command string, err error) domain.Projection {
	var ce *domain.CommandError
	if errors.As(err, &ce) {
		p := domain.NewErrorProjection(command, ce)
		var amb *resolverNoteAmbiguousError
		if errors.As(err, &amb) {
			p.Facts["candidates"], p.Data = intFact(len(amb.Result.Candidates)), map[string]any{"candidates": amb.Result.Candidates}
		}
		return p
	}
	return domain.NewErrorProjection(command, &domain.CommandError{Code: "internal_error", Message: err.Error()})
}
func isShellSafe(value string) bool {
	if value == "" {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '/' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}
func shellQuote(value string) string {
	if isShellSafe(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

type ResolverRequest struct{ VaultPath, Query, Scope, Kind string }
type ResolverResult struct {
	Facts      domain.ResolverFacts          `json:"facts"`
	LedgerSeq  uint64                        `json:"ledger_seq,omitempty"`
	Candidates []domain.VaultObjectCandidate `json:"candidates"`
}

func (s *Service) ResolveVaultObjectProjection(ctx context.Context, req ResolverRequest) (domain.Projection, error) {
	return runVault("resolver.lookup", req.VaultPath, false, func(root string) (domain.Projection, error) {
		result := must1(s.ResolveVaultObject(ctx, req))
		p := domain.NewProjection("resolver.lookup", "Resolver candidates generated.")
		fillResolverFacts(&p, result)
		if result.Facts.IndexStatus != "" {
			p.Evidence = append(p.Evidence, ".pinax/index.sqlite")
		}
		if result.LedgerSeq > 0 {
			p.Facts["ledger_seq"], p.Evidence = fmt.Sprint(result.LedgerSeq), append(p.Evidence, ".pinax/records/version.json")
		}
		partialIf(&p, result.Facts.Ambiguous)
		p.Actions = resolverCandidateActions(root, result.Candidates, result.Facts.IndexStatus)
		return p, nil
	})
}
func (s *Service) ResolveVaultObjectForWrite(ctx context.Context, req ResolverRequest) (ResolverResult, error) {
	result, err := s.ResolveVaultObject(ctx, req)
	if err == nil && len(result.Candidates) > 1 {
		return result, cmdErr(domain.ErrorCodeVaultObjectRefAmbiguous, "resolver query matched multiple candidates", "Retry with a more specific note_id, asset_id, filename, or full path")
	}
	return result, err
}
func (s *Service) ResolveManagedObjectForMutation(ctx context.Context, req ResolverRequest) (ResolverResult, error) {
	result, err := s.ResolveVaultObjectForWrite(ctx, req)
	if err == nil && len(result.Candidates) == 1 && result.Candidates[0].ObjectKind == domain.VaultObjectKindNote && strings.TrimSpace(result.Candidates[0].NoteID) == "" {
		return result, cmdErr("identity_migration_required", "managed note mutation requires an object ID", "Run pinax record identity audit, save a migration plan, and apply it before mutating the note")
	}
	return result, err
}
func resolverWriteGuardErrorProjection(command string, result ResolverResult, err error) domain.Projection {
	p := errorProjection(command, err)
	fillResolverFacts(&p, result)
	p.Facts["candidates"] = fmt.Sprint(len(result.Candidates))
	return p
}
func fillResolverFacts(p *domain.Projection, r ResolverResult) {
	p.Facts["query"], p.Facts["scope"], p.Facts["kind"], p.Facts["candidates"], p.Facts["ambiguous"] = r.Facts.Query, r.Facts.Scope, r.Facts.Kind, fmt.Sprint(r.Facts.Candidates), fmt.Sprint(r.Facts.Ambiguous)
	setNonEmptyFacts(p.Facts, "index_status", r.Facts.IndexStatus, "match_field", r.Facts.MatchField)
	p.Data = map[string]any{"facts": r.Facts, "candidates": r.Candidates}
}
func (s *Service) ResolveVaultObject(_ context.Context, req ResolverRequest) (result ResolverResult, err error) {
	err = runErr(func() error {
		root := must1(cleanVaultPath(req.VaultPath))
		query := must1(mustNonEmpty(req.Query, "argument_required", "resolver requires a query", "Provide a note id, filename, path, title, or asset ref"))
		scope, kind := trimmedOr(req.Scope, "registered"), trimmedOr(req.Kind, "all")
		var ver domain.LedgerVersion
		if payload, rErr := os.ReadFile(filepath.Join(root, ".pinax", "records", "version.json")); rErr == nil {
			_ = json.Unmarshal(payload, &ver)
		}
		result = ResolverResult{Facts: domain.ResolverFacts{Query: query, Scope: scope, Kind: kind}, LedgerSeq: ver.LastSeq}
		lookup := must1(noteindex.Lookup(root, noteindex.LookupRequest{Query: query, Scope: scope, Kind: kind}))
		result.Facts.IndexStatus, result.Candidates = lookup.Status.Status, append(result.Candidates, lookup.Candidates...)
		if lookup.Status.Status != "fresh" || len(result.Candidates) == 0 {
			fallback := must1(s.resolveVaultObjectFallback(root, query, scope, kind, lookup.Status.Status))
			seen, merged := map[string]bool{}, make([]domain.VaultObjectCandidate, 0, len(result.Candidates)+len(fallback))
			for _, c := range append(result.Candidates, fallback...) {
				if key := string(c.ObjectKind) + "\x00" + c.Path + "\x00" + string(c.ManagedStatus); c.Path != "" && !seen[key] {
					seen[key], merged = true, append(merged, c)
				}
			}
			result.Candidates = merged
		}
		slices.SortStableFunc(result.Candidates, func(a, b domain.VaultObjectCandidate) int {
			return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Path, b.Path))
		})
		result.Facts.Candidates, result.Facts.Ambiguous = len(result.Candidates), len(result.Candidates) > 1
		if len(result.Candidates) > 0 && len(result.Candidates[0].MatchFields) > 0 {
			result.Facts.MatchField = result.Candidates[0].MatchFields[0]
		}
		return nil
	})
	return result, err
}
func (s *Service) resolveVaultObjectFallback(root, query, scope, kind, indexStatus string) (candidates []domain.VaultObjectCandidate, err error) {
	candidates = []domain.VaultObjectCandidate{}
	err = runErr(func() error {
		var notes []domain.Note
		regNote, adoptFile := scopeAllows(scope, "registered") && kindAllows(kind, "note"), scopeAllows(scope, "adoptable") && kindAllows(kind, "file")
		if regNote || adoptFile {
			notes = must1(scanNotes(root))
		}
		if regNote {
			needle := filepath.ToSlash(strings.TrimPrefix(query, "notes/"))
			for _, n := range notes {
				path := filepath.ToSlash(n.Path)
				stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
				if isSystemJournalNote(n) && !(n.ID == query || path == query || strings.TrimPrefix(path, "notes/") == needle || stem == query || n.Title == query || journalNoteShellFriendlyAlias(n) == query) {
					continue
				}
				if fields, score := noteCandidateMatch(n, query); score > 0 {
					candidates = append(candidates, domain.VaultObjectCandidate{ObjectKind: domain.VaultObjectKindNote, Path: n.Path, Title: n.Title, NoteID: n.ID, ManagedStatus: domain.ManagedStatusRegistered, MatchFields: fields, Score: score, IndexStatus: indexStatus})
				}
			}
		}
		if scopeAllows(scope, "assets") && kindAllows(kind, "asset") {
			for _, a := range must1(pinaxassets.Load(root)).Assets {
				if fields, score := assetCandidateMatch(a, query); score > 0 {
					candidates = append(candidates, domain.VaultObjectCandidate{ObjectKind: domain.VaultObjectKindAsset, Path: a.Path, AssetID: a.ID, ManagedStatus: a.ManagedStatus, MatchFields: fields, Score: score, MediaType: a.MediaType, IndexStatus: indexStatus})
				}
			}
		}
		appendIf(&candidates, adoptFile, must1(adoptableMarkdownCandidates(root, notes, query, indexStatus))...)
		return nil
	})
	return candidates, err
}
func resolverCandidateActions(root string, candidates []domain.VaultObjectCandidate, indexStatus string) []domain.Action {
	actions, seen := []domain.Action{}, map[string]bool{}
	add := func(name, command string) {
		if key := name + "\x00" + command; !seen[key] {
			seen[key], actions = true, append(actions, domain.Action{Name: name, Command: command})
		}
	}
	if indexStatus != "" && indexStatus != "fresh" {
		add("refresh_index", fmt.Sprintf("pinax index refresh --vault %s --json", shellQuote(root)))
	}
	for _, c := range candidates {
		switch c.ObjectKind {
		case domain.VaultObjectKindNote:
			add("show_note", fmt.Sprintf("pinax note show %s --vault %s --json", shellQuote(c.Path), shellQuote(root)))
		case domain.VaultObjectKindAsset:
			add("show_asset", fmt.Sprintf("pinax asset show %s --vault %s --json", shellQuote(c.Path), shellQuote(root)))
		case domain.VaultObjectKindFile:
			add("adopt_file", fmt.Sprintf("pinax record adopt %s --plan --vault %s --json", shellQuote(c.Path), shellQuote(root)))
		}
	}
	return actions
}
