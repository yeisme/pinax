package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	pinaxassets "github.com/yeisme/pinax/internal/assets"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/fsutil"
	"github.com/yeisme/pinax/internal/identity"
	noteindex "github.com/yeisme/pinax/internal/index"
	"github.com/yeisme/pinax/internal/markdownnote"
	"github.com/yeisme/pinax/internal/templateengine"
	"github.com/yeisme/pinax/internal/vaultignore"
	pinaxversion "github.com/yeisme/pinax/internal/version"
)

func (s *Service) mustMutableNote(ctx context.Context, vaultPath, noteRef string) (string, domain.Note, string, string, map[string]string) {
	root, note, path, content, meta, err := s.loadMutableNoteForWrite(ctx, vaultPath, noteRef)
	checkErr(err)
	return root, note, path, content, meta
}
func (s *Service) NoteLinks(ctx context.Context, req NoteLinkRequest) (domain.Projection, error) {
	if p, err := s.QueryOutgoingLinks(ctx, NoteLinkGraphRequest{VaultPath: req.VaultPath, NoteRef: req.NoteRef, All: req.All, BrokenOnly: req.BrokenOnly, Kind: req.Kind, Status: req.Status, IncludeIgnored: req.IncludeIgnored, Limit: req.Limit}); err == nil {
		return p, nil
	}
	return runVault("note.links", req.VaultPath, false, func(root string) (domain.Projection, error) {
		graph := must1(buildNoteLinkGraph(root))
		note := must1(resolveNoteRef(graph.notes, req.NoteRef))
		links := graph.outgoing[note.Path]
		broken := countIf(links, func(l domain.NoteLink) bool { return l.Broken })
		var actions []domain.Action
		if broken > 0 {
			actions = acts("repair_plan", fmt.Sprintf("pinax repair plan --vault %s", shellQuote(root)))
		}
		p, _ := projWith("note.links", "Note links listed.", map[string]any{"note": noteGraphNoteSummary(note), "links": links}, nil, actions, "path", note.Path, "note_id", note.ID, "links", intFact(len(links)), "resolved", intFact(len(links)-broken), "broken", intFact(broken), "ambiguous", "0", "engine", "scan")
		addLinkCompatibilityFacts(p.Facts)
		partialIf(&p, broken > 0)
		return p, nil
	})
}
func (s *Service) NoteBacklinks(ctx context.Context, req NoteLinkRequest) (domain.Projection, error) {
	if p, err := s.QueryBacklinks(ctx, NoteBacklinkGraphRequest{VaultPath: req.VaultPath, NoteRef: req.NoteRef, IncludeBroken: true}); err == nil {
		return p, nil
	}
	return runVault("note.backlinks", req.VaultPath, false, func(root string) (domain.Projection, error) {
		graph := must1(buildNoteLinkGraph(root))
		note := must1(resolveNoteRef(graph.notes, req.NoteRef))
		backlinks := graph.incoming[note.Path]
		p, _ := okProj("note.backlinks", "Note backlinks listed.", map[string]any{"note": note, "backlinks": backlinks}, "path", note.Path, "note_id", note.ID, "backlinks", intFact(len(backlinks)), "unresolved", "0", "engine", "scan")
		addLinkCompatibilityFacts(p.Facts)
		return p, nil
	})
}
func (s *Service) NoteOrphans(ctx context.Context, req VaultRequest) (domain.Projection, error) {
	if p, err := s.QueryOrphans(ctx, NoteOrphansRequest{VaultPath: req.VaultPath, Mode: "full"}); err == nil {
		return p, nil
	}
	return runVault("note.orphans", req.VaultPath, false, func(root string) (domain.Projection, error) {
		graph := must1(buildNoteLinkGraph(root))
		summaries := make([]domain.Note, 0)
		for _, note := range graph.notes {
			appendIf(&summaries, len(graph.outgoing[note.Path]) == 0 && len(graph.incoming[note.Path]) == 0, noteGraphNoteSummary(note))
		}
		return okProj("note.orphans", "Orphan notes listed.", map[string]any{"orphans": summaries}, "notes", intFact(len(graph.notes)), "orphans", intFact(len(summaries)), "engine", "scan")
	})
}
func buildNoteLinkGraph(root string) (noteLinkGraph, error) {
	notes, err := scanNotes(root)
	if err != nil {
		return noteLinkGraph{}, err
	}
	byTitle, byPath := map[string]domain.Note{}, map[string]domain.Note{}
	for _, n := range notes {
		byTitle[strings.ToLower(n.Title)], byPath[n.Path] = n, n
	}
	graph := noteLinkGraph{notes: notes, outgoing: map[string][]domain.NoteLink{}, incoming: map[string][]domain.NoteLink{}}
	for _, note := range notes {
		for _, link := range noteGraphLinks(note, byTitle, byPath) {
			graph.outgoing[note.Path] = append(graph.outgoing[note.Path], link)
			if link.TargetPath != "" && !link.Broken {
				graph.incoming[link.TargetPath] = append(graph.incoming[link.TargetPath], link)
			}
		}
	}
	for _, m := range []map[string][]domain.NoteLink{graph.outgoing, graph.incoming} {
		for _, list := range m {
			sort.Slice(list, func(i, j int) bool {
				if list[i].SourcePath == list[j].SourcePath {
					return list[i].Target < list[j].Target
				}
				return list[i].SourcePath < list[j].SourcePath
			})
		}
	}
	return graph, nil
}
func noteGraphLinks(note domain.Note, byTitle, byPath map[string]domain.Note) []domain.NoteLink {
	links, seen := make([]domain.NoteLink, 0), map[string]bool{}
	add := func(key string, link domain.NoteLink) {
		if !seen[key] {
			seen[key], links = true, append(links, link)
		}
	}
	for _, raw := range wikiLinksInBody(note.Body) {
		target, _, _ := strings.Cut(strings.TrimSpace(raw), "|")
		target, _, _ = strings.Cut(target, "#")
		if target = strings.TrimSpace(target); target != "" {
			res := byTitle[strings.ToLower(target)]
			add("wiki\x00"+target, domain.NoteLink{SourcePath: note.Path, SourceTitle: note.Title, Target: target, TargetPath: res.Path, TargetTitle: res.Title, Kind: "wiki", Broken: res.Path == ""})
		}
	}
	mdSeen := map[string]bool{}
	for _, m := range vaultMarkdownLinkPattern().FindAllStringSubmatch(note.Body, -1) {
		if len(m) >= 2 {
			if t := strings.TrimSpace(m[1]); t != "" {
				mdSeen[t] = true
			}
		}
	}
	for _, raw := range slices.Sorted(maps.Keys(mdSeen)) {
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "mailto:") || strings.HasPrefix(raw, "#") {
			continue
		}
		target, _, _ := strings.Cut(raw, "#")
		target, _, _ = strings.Cut(target, "?")
		if target = strings.TrimSpace(target); target != "" && strings.EqualFold(filepath.Ext(target), ".md") {
			targetPath := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(note.Path), target)))
			res := byPath[targetPath]
			add("markdown\x00"+targetPath, domain.NoteLink{SourcePath: note.Path, SourceTitle: note.Title, Target: target, TargetPath: targetPath, TargetTitle: res.Title, Kind: "markdown", Broken: res.Path == ""})
		}
	}
	return links
}
func (s *Service) AttachNoteFile(ctx context.Context, req NoteAttachRequest) (domain.Projection, error) {
	return runProj("note.attach", func() (domain.Projection, error) {
		root, note, notePath, content, _ := s.mustMutableNote(ctx, req.VaultPath, req.NoteRef)
		source := must1(mustNonEmpty(req.SourcePath, "attachment_source_required", "note attach requires a source file", "pinax note attach <note> <file> --vault <vault>"))
		info, err := os.Stat(source)
		bailIf(errors.Is(err, os.ErrNotExist), "attachment_source_missing", "Attachment source file does not exist", "Check the source file path, then retry")
		checkErr(err)
		bailIf(info.IsDir(), "attachment_source_is_directory", "Attachment source path is a directory", "Provide a single file path")
		mode := normalizedAttachmentMode(req.Mode)
		if mode == "" {
			bailErr("attachment_mode_invalid", "Attachment write mode is invalid", "Use --mode copy, move, or register")
		} else if mode == "move" && !req.Yes {
			bailErr("approval_required", "Moving the source file requires explicit confirmation", "pinax note attach "+req.NoteRef+" "+source+" --mode move --yes --vault "+root+" --json")
		}
		placement := normalizedAttachmentPlacement(req.Placement)
		var attachmentRel string
		if mode == "register" {
			bailIf(strings.TrimSpace(req.Rename) != "", "attachment_rename_requires_copy_or_move", "register mode does not rename files", "Remove --rename, or switch to --mode copy")
			attachmentRel = must1(registeredAttachmentRel(root, source))
		} else {
			attachmentRel = must1(uniqueAttachmentRelWithPlacement(root, note, trimmedOr(req.Rename, filepath.Base(source)), placement))
		}
		linkStyle, reference := must2(attachmentReference(note.Path, attachmentRel, req.LinkStyle, req.Embed))
		attachmentPath := must1(safeJoin(root, attachmentRel))
		if mode != "register" {
			checkErr(os.MkdirAll(filepath.Dir(attachmentPath), 0o755))
			checkErr(fsutil.CopyFile(attachmentPath, source))
		}
		checkErr(commitNoteContent(notePath, notePath, strings.TrimRight(content, "\n")+"\n\n"+reference+"\n"))
		checkErr(refreshIndex(root))
		if mode == "move" {
			checkErr(os.Remove(source))
		}
		appendEventWarned(root, "note.attach", "success", map[string]string{"path": note.Path, "attachment_path": attachmentRel})
		mediaType := attachmentMediaType(attachmentRel)
		return projWith("note.attach", "Attachment added to note.", map[string]any{"note": note, "attachment": domain.NoteAttachment{NotePath: note.Path, ReferenceText: reference, Path: attachmentRel, TargetPath: attachmentRel, MediaType: mediaType, Exists: true}}, []string{note.Path, attachmentRel, ".pinax/index.sqlite"}, nil, "path", note.Path, "attachment_path", attachmentRel, "source_path", source, "media_type", mediaType, "placement", string(placement), "link_style", linkStyle, "mode", mode, "reference", reference, "index_status", "fresh", "index_updated", "true")
	})
}
func (s *Service) NoteAttachments(_ context.Context, req NoteLinkRequest) (domain.Projection, error) {
	return runVault("note.attachments", req.VaultPath, false, func(root string) (domain.Projection, error) {
		note := must1(resolveNoteRef(must1(scanNotes(root)), req.NoteRef))
		attachments := noteAttachmentsFromBody(root, note)
		if req.PathStyle != "" || req.IncludePaths {
			checkErr(applyAttachmentDisplayPaths(root, note.Path, req.PathStyle, attachments))
		}
		return okProj("note.attachments", "Note attachments listed.", map[string]any{"note": note, "attachments": attachments}, "path", note.Path, "attachments", intFact(len(attachments)), "missing", intFact(countMissingAttachments(attachments)), "path_style", req.PathStyle)
	})
}
func (s *Service) ImportMarkdown(_ context.Context, req ImportMarkdownRequest) (domain.Projection, error) {
	return runVault("import.markdown", req.VaultPath, false, func(root string) (domain.Projection, error) {
		safeTags, tagErr := normalizeTagsForWrite(req.Tags)
		checkCmdErr(tagErr)
		req.Tags = safeTags
		source := must1(cleanVaultPath(req.Source))
		plans := must1(planMarkdownImport(root, source, req))
		overwritten := intFact(countIf(plans, func(p domain.ImportPlan) bool { return p.Status == "overwrite" }))
		p, _ := okProj("import.markdown", "Markdown import plan generated.", map[string]any{"plans": plans, "dry_run": req.DryRun}, "planned", intFact(len(plans)), "written", "0", "renamed", intFact(countIf(plans, func(p domain.ImportPlan) bool { return p.Status == "rename" })), "overwritten", overwritten, "dry_run", boolFact(req.DryRun))
		if req.DryRun {
			return p, nil
		} else if !req.Yes {
			bailErr("approval_required", "import markdown requires --yes", "Preview the plan with --dry-run first, then add --yes after confirming")
		}
		checkErr(ensureVaultAssets(root))
		written := 0
		for _, plan := range plans {
			if plan.Status == "skip" {
				continue
			}
			raw := string(must1(os.ReadFile(plan.SourcePath)))
			note := parseNote(filepath.Base(plan.SourcePath), raw)
			_, splitBody := splitFrontmatter(raw)
			body, folder := firstNonEmpty(note.Body, splitBody, raw), strings.TrimSpace(req.Folder)
			if folder == "" {
				if folder = filepath.ToSlash(filepath.Dir(strings.TrimPrefix(plan.TargetPath, "notes/"))); folder == "." || folder == strings.TrimSpace(req.Group) {
					folder = ""
				}
			}
			target := must1(safeJoin(root, plan.TargetPath))
			var objectID string
			if plan.Status == "overwrite" {
				objectID = parseNote(plan.TargetPath, string(must1(os.ReadFile(target)))).ID
			}
			if objectID == "" {
				objectID = must1(s.allocateObjectID(identity.KindNote, root, "import:"+plan.TargetPath+":"+rand.Text()))
			}
			out := buildNoteContentWithObjectID(objectID, note.Title, strings.TrimSpace(req.Group), folder, strings.TrimSpace(req.Kind), cleanTags(req.Tags), strings.TrimSpace(req.Status), time.Now().UTC().Format(time.RFC3339), body)
			checkErr(os.MkdirAll(filepath.Dir(target), 0o755))
			checkErr(atomicWriteFile(target, []byte(out), 0o644))
			written++
		}
		checkErr(refreshIndex(root))
		receiptRel := must1(writeReceipt(root, "import", map[string]any{"source": source, "plans": plans, "written": written}))
		appendEventWarned(root, "import.markdown", "success", map[string]string{"written": intFact(written), "receipt_path": receiptRel})
		p.Summary, p.Evidence, p.Data = "Markdown imported.", []string{receiptRel, ".pinax/index.sqlite"}, map[string]any{"plans": plans, "written": written, "receipt_path": receiptRel}
		p.Facts["written"], p.Facts["overwritten"], p.Facts["receipt_path"], p.Facts["index_updated"] = intFact(written), overwritten, receiptRel, "true"
		return p, nil
	})
}
func planMarkdownImport(root, source string, req ImportMarkdownRequest) ([]domain.ImportPlan, error) {
	info, err := os.Stat(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil, cmdErr("import_source_missing", "Import source does not exist", "Check the Markdown file or directory path")
	} else if err != nil {
		return nil, err
	}
	sources := []string{}
	if info.IsDir() {
		if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
			appendIf(&sources, walkErr == nil && !entry.IsDir() && strings.EqualFold(filepath.Ext(path), ".md"), path)
			return walkErr
		}); err != nil {
			return nil, err
		}
	} else if strings.EqualFold(filepath.Ext(source), ".md") {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	plans, used := make([]domain.ImportPlan, 0, len(sources)), map[string]bool{}
	for _, item := range sources {
		targetRel, err := importTargetRel(source, item, info.IsDir(), req)
		if err != nil {
			return nil, err
		}
		plan := domain.ImportPlan{SourcePath: item, TargetPath: targetRel, Status: "write"}
		if used[targetRel] || fileExistsPath(root, targetRel) {
			plan.Conflict = "exists"
			switch strings.TrimSpace(req.Conflict) {
			case "rename":
				if plan.TargetPath, err = uniqueImportRel(root, targetRel, used); err != nil {
					return nil, err
				}
				plan.Status = "rename"
			case "overwrite":
				plan.Status = "overwrite"
			case "skip", "":
				plan.Status = "skip"
			default:
				return nil, cmdErr("invalid_import_conflict", "Unknown import conflict policy", "Use --conflict skip, rename, or overwrite")
			}
		}
		used[plan.TargetPath], plans = true, append(plans, plan)
	}
	return plans, nil
}
func importTargetRel(sourceRoot, sourceFile string, sourceIsDir bool, req ImportMarkdownRequest) (string, error) {
	name := filepath.Base(sourceFile)
	if sourceIsDir {
		rel, err := filepath.Rel(sourceRoot, sourceFile)
		if err != nil {
			return "", err
		}
		name = filepath.ToSlash(rel)
	}
	base := "notes"
	if g := strings.TrimSpace(req.Group); g != "" {
		base = filepath.ToSlash(filepath.Join(base, g))
	}
	if strings.TrimSpace(req.Folder) != "" {
		folder, err := validateOptionalNoteFolder(req.Folder)
		if err != nil {
			return "", err
		}
		base = filepath.ToSlash(filepath.Join(base, folder))
	}
	return validateNoteDir(filepath.ToSlash(filepath.Join(base, name)))
}
func uniqueImportRel(root, targetRel string, used map[string]bool) (string, error) {
	dir, base := filepath.Dir(targetRel), filepath.Base(targetRel)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 2; i < 1000; i++ {
		if candidate := filepath.ToSlash(filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, i, ext))); !used[candidate] && !fileExistsPath(root, candidate) {
			return candidate, nil
		}
	}
	return "", cmdErr("import_name_conflict", "Too many import filename conflicts", "Choose another target group or filename, then retry")
}
func fileExistsPath(root, rel string) bool {
	path, err := safeJoin(root, rel)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}
func (s *Service) ExportMarkdown(_ context.Context, req ExportMarkdownRequest) (domain.Projection, error) {
	return runVault("export.markdown", req.VaultPath, false, func(root string) (domain.Projection, error) {
		out := must1(cleanVaultPath(req.OutputDir))
		notes := must1(scanNotesWithoutDigest(root))
		filter := NoteListRequest{VaultPath: root, Tags: cleanTags(req.Tags), Group: strings.TrimSpace(req.Group), Folder: strings.TrimSpace(req.Folder), Kind: strings.TrimSpace(req.Kind), Status: strings.TrimSpace(req.Status)}
		type copyJob struct{ src, dst string }
		selected := make([]domain.Note, 0, len(notes))
		jobs := make([]copyJob, 0, len(notes))
		seenDirs := map[string]struct{}{}
		attachmentsCopied := 0
		ensureDir := func(dst string) {
			d := filepath.Dir(dst)
			if _, ok := seenDirs[d]; !ok {
				seenDirs[d] = struct{}{}
				checkErr(os.MkdirAll(d, 0o755))
			}
		}
		for _, note := range notes {
			if !noteMatchesQuery(note, filter) {
				continue
			}
			selected = append(selected, note)
			dst := filepath.Join(out, filepath.FromSlash(note.Path))
			ensureDir(dst)
			jobs = append(jobs, copyJob{src: must1(safeJoin(root, note.Path)), dst: dst})
			for _, att := range noteAttachmentsFromBody(root, note) {
				if att.Exists {
					attDst := filepath.Join(out, filepath.FromSlash(att.TargetPath))
					ensureDir(attDst)
					jobs = append(jobs, copyJob{src: filepath.Join(root, filepath.FromSlash(att.TargetPath)), dst: attDst})
					attachmentsCopied++
				}
			}
		}
		if len(jobs) <= 16 {
			for _, j := range jobs {
				checkErr(copyFileContents(j.src, j.dst))
			}
		} else {
			workers := indexRefreshWorkerCount(len(jobs))
			ch := make(chan copyJob, workers*2)
			var errMu sync.Mutex
			var firstErr error
			var wg sync.WaitGroup
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for j := range ch {
						if err := copyFileContents(j.src, j.dst); err != nil {
							errMu.Lock()
							if firstErr == nil {
								firstErr = err
							}
							errMu.Unlock()
						}
					}
				}()
			}
			for _, j := range jobs {
				ch <- j
			}
			close(ch)
			wg.Wait()
			checkErr(firstErr)
		}
		receiptRel := must1(writeReceipt(root, "export", map[string]any{"output_dir": out, "notes": len(selected), "attachments": attachmentsCopied}))
		return projWith("export.markdown", "Markdown exported.", map[string]any{"notes": selected, "attachments": attachmentsCopied, "receipt_path": receiptRel}, []string{out, receiptRel}, nil, "output_dir", out, "notes", intFact(len(selected)), "attachments", intFact(attachmentsCopied), "receipt_path", receiptRel)
	})
}
func (s *Service) EditNote(ctx context.Context, req NoteEditRequest) (domain.Projection, error) {
	return runVault("note.edit", req.VaultPath, false, func(root string) (domain.Projection, error) {
		note := must1(s.ResolveNote(ctx, ShowNoteRequest{VaultPath: root, NoteRef: req.NoteRef}))
		editor := must1(parseEditorCommand(trimmedOr(req.Editor, os.Getenv("EDITOR"))))
		path := must1(safeJoin(root, note.Path))
		cmd := exec.CommandContext(ctx, editor.Executable, append(slices.Clone(editor.Args), path)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			bailErr("editor_failed", "Editor execution failed", "Check the executable pointed to by --editor or $EDITOR")
		}
		p, _ := okProj("note.edit", "Note opened in editor.", map[string]any{"note": note, "editor": editor}, "path", note.Path, "note_id", note.ID, "editor", editor.Raw, "editor_executable", editor.Executable)
		p.Facts["editor_args"] = strings.Join(editor.Args, " ")
		return p, nil
	})
}
func finishNoteRelocation(ctx context.Context, root, oldPath string, kind domain.RecordEventKind, idemp string, note domain.Note, p domain.Projection, indexWasFresh bool, rewriteOps []domain.PlanOperation) (domain.Projection, error) {
	applyRecordEventFacts(&p, must1(appendNoteRecordEvent(ctx, root, kind, idemp, note, oldPath)))
	if indexWasFresh {
		if _, err := noteindex.UpdateNote(root, noteindex.NoteUpdate{OldPath: oldPath, Note: note}); err != nil {
			p.Status, p.Actions = "partial", append(p.Actions, act("rebuild_index", fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(root))))
		}
	}
	attachLinkRewriteOperations(&p, rewriteOps, root)
	return p, nil
}
func (s *Service) RenameNote(ctx context.Context, req NoteMutationRequest) (domain.Projection, error) {
	return runProj("note.rename", func() (domain.Projection, error) {
		root, note, path, content, meta := s.mustMutableNote(ctx, req.VaultPath, req.NoteRef)
		notesBefore, _ := scanNotes(root)
		_, indexErr := os.Stat(filepath.Join(root, ".pinax", "index.sqlite"))
		newTitle := must1(mustNonEmpty(req.Title, "title_required", "note rename requires a new title", "pinax note rename <note> <title> --vault <vault>"))
		meta["title"], meta["updated_at"] = newTitle, time.Now().UTC().Format(time.RFC3339)
		targetRel := filepath.ToSlash(filepath.Join(filepath.Dir(note.Path), trimmedOr(slugify(newTitle), deterministicShortID(newTitle))+".md"))
		rewriteOps := linkRewriteOperationsForTarget(notesBefore, note, targetRel, newTitle)
		target := must1(safeJoin(root, targetRel))
		if targetRel != note.Path {
			mustNotExist(target, "note_path_conflict", "Target note path already exists", "Choose another title or move the existing file first")
		}
		updated, _ := patchFrontmatterFields(content, meta)
		checkErr(commitNoteContent(path, target, updated))
		appendEventWarned(root, "note.rename", "success", map[string]string{"from": note.Path, "to": targetRel})
		p := noteMutationProjection("note.rename", "Note renamed.", targetRel, meta)
		recordNote := parseNote(targetRel, updated)
		recordNote.ID, recordNote.Title = meta["note_id"], newTitle
		return finishNoteRelocation(ctx, root, note.Path, domain.RecordEventNoteRenamed, "note.rename:"+recordNote.ID+":"+targetRel, recordNote, p, indexErr == nil, rewriteOps)
	})
}
func (s *Service) MoveNote(ctx context.Context, req NoteMutationRequest) (domain.Projection, error) {
	return runProj("note.move", func() (domain.Projection, error) {
		root, note, path, _, _ := s.mustMutableNote(ctx, req.VaultPath, req.NoteRef)
		notesBefore, _ := scanNotes(root)
		_, indexErr := os.Stat(filepath.Join(root, ".pinax", "index.sqlite"))
		dir := must1(validateNoteDir(req.TargetDir))
		oldPath, targetRel := note.Path, filepath.ToSlash(filepath.Join(dir, filepath.Base(note.Path)))
		rewriteOps := linkRewriteOperationsForTarget(notesBefore, note, targetRel, note.Title)
		if len(rewriteOps) == 0 {
			rewriteOps = indexedLinkRewriteOperations(root, note, targetRel, note.Title)
		}
		target := must1(safeJoin(root, targetRel))
		mustNotExist(target, "note_path_conflict", "Target note path already exists", "Choose another directory or move the existing file first")
		checkErr(os.MkdirAll(filepath.Dir(target), 0o755))
		checkErr(os.Rename(path, target))
		appendEventWarned(root, "note.move", "success", map[string]string{"from": oldPath, "to": targetRel})
		p := noteMutationProjection("note.move", "Note moved.", targetRel, map[string]string{"note_id": note.ID, "title": note.Title})
		note.Path = targetRel
		return finishNoteRelocation(ctx, root, oldPath, domain.RecordEventNoteMoved, "note.move:"+note.ID+":"+oldPath+":"+targetRel, note, p, indexErr == nil, rewriteOps)
	})
}
func (s *Service) ArchiveNote(ctx context.Context, req NoteMutationRequest) (domain.Projection, error) {
	return runProj("note.archive", func() (domain.Projection, error) {
		root, note, path, content, meta := s.mustMutableNote(ctx, req.VaultPath, req.NoteRef)
		if req.ExpectedRevision != "" && collaborationRevision(content) != req.ExpectedRevision {
			checkErr(collaborationError("revision_conflict", "Note changed before archive"))
		}
		meta["status"], meta["updated_at"] = "archived", time.Now().UTC().Format(time.RFC3339)
		updated, _ := patchFrontmatterFields(content, meta)
		checkErr(commitNoteContent(path, path, updated))
		appendEventWarned(root, "note.archive", "success", map[string]string{"path": note.Path})
		p := noteMutationProjection("note.archive", "Note archived.", note.Path, meta)
		p.Facts["status"], note.Status = "archived", "archived"
		applyRecordEventFacts(&p, must1(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteArchived, "note.archive:"+note.ID+":"+note.Path, note, "")))
		return p, nil
	})
}
func (s *Service) DeleteNote(ctx context.Context, req NoteDeleteRequest) (domain.Projection, error) {
	return runProj("note.delete", func() (domain.Projection, error) {
		root, note, path, _, _ := s.mustMutableNote(ctx, req.VaultPath, req.NoteRef)
		bailIf(!req.Yes, "approval_required", "note delete requires --yes", "Add --yes after confirming; hard delete also requires --hard")
		p, _ := okProj("note.delete", "Note deleted.", nil, "path", note.Path, "note_id", note.ID)
		if req.Hard {
			checkErr(os.Remove(path))
			appendEventWarned(root, "note.delete", "success", map[string]string{"path": note.Path, "hard": "true"})
			p.Facts["hard"] = "true"
			applyRecordEventFacts(&p, must1(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteDeleted, "note.delete:"+note.ID+":"+note.Path, note, "")))
			return finalizeNoteMutationIndex(root, p), nil
		}
		trashRel := must1(uniqueTrashRel(root, note.Path, time.Now().UTC()))
		p.Summary, p.Data = "Note moved to trash.", map[string]any{"note": note, "trash_path": trashRel}
		return moveNoteToTrash(ctx, root, note, path, trashRel, p)
	})
}
func moveNoteToTrash(ctx context.Context, root string, note domain.Note, path, trashRel string, p domain.Projection) (domain.Projection, error) {
	return runProj(p.Command, func() (domain.Projection, error) {
		_ = must1(loadTrashTombstones(root))
		trashPath := must1(safeJoin(root, trashRel))
		checkErr(os.MkdirAll(filepath.Dir(trashPath), 0o755))
		slot := must1(os.OpenFile(trashPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600))
		if err := slot.Close(); err != nil {
			_ = os.Remove(trashPath)
			checkErr(err)
		}
		if err := os.Rename(path, trashPath); err != nil {
			_ = os.Remove(trashPath)
			checkErr(err)
		}
		event := must1(recordLifecycleChange(ctx, root, p.Command, domain.RecordEventNoteTrashed, note, note.Path, trashRel, func() error { return os.Rename(trashPath, path) }))
		appendEventWarned(root, p.Command, "success", map[string]string{"path": note.Path, "trash_path": trashRel})
		p.Facts["trash_path"], p.Evidence, p.Actions = trashRel, []string{trashRel, tombstonesRel}, acts("restore", fmt.Sprintf("pinax trash restore %s --vault %s --json", shellQuote(note.ID), shellQuote(root)))
		applyRecordEventFacts(&p, event)
		return finalizeNoteMutationIndex(root, p), nil
	})
}
func finalizeNoteMutationIndex(root string, p domain.Projection) domain.Projection {
	if err := refreshIndex(root); err != nil {
		p.Status, p.Facts["index_status"], p.Actions = "partial", "stale", append(p.Actions, act("rebuild_index", fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(root))))
		return p
	}
	p.Facts["index_updated"] = "true"
	return p
}
func finalizeMetadataMutation(ctx context.Context, root, idemp string, note domain.Note, p domain.Projection) (domain.Projection, error) {
	event := must1(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, idemp, note, ""))
	applyRecordEventFacts(&p, event)
	checkErr(applyRecordStateFacts(ctx, &p, root, event.NoteID))
	return finalizeNoteMutationIndex(root, p), nil
}
func (s *Service) TagNote(ctx context.Context, req NoteTagRequest) (domain.Projection, error) {
	return runProj("note.tag", func() (domain.Projection, error) {
		requestTags, tagErr := normalizeTagsForWrite(req.Tags)
		checkCmdErr(tagErr)
		root, note, path, content, meta := s.mustMutableNote(ctx, req.VaultPath, req.NoteRef)
		if req.ExpectedRevision != "" && collaborationRevision(content) != req.ExpectedRevision {
			checkErr(collaborationError("revision_conflict", "Note changed before tag update"))
		}
		tags, tagErr := normalizeTagsForWrite(note.Tags)
		checkCmdErr(tagErr)
		switch req.Operation {
		case "add":
			tags = mergeTags(tags, requestTags)
		case "remove":
			tags = removeTags(tags, requestTags)
		case "set":
			tags = requestTags
		default:
			bailErr("invalid_tag_operation", "Unknown tag operation", "Use add, remove, or set")
		}
		meta["tags"], meta["updated_at"] = formatTags(tags), time.Now().UTC().Format(time.RFC3339)
		updated := must1(patchTagMetadata(content, meta["tags"], meta["updated_at"]))
		checkErr(commitNoteContent(path, path, updated))
		appendEventWarned(root, "note.tag", "success", map[string]string{"path": note.Path, "operation": req.Operation})
		p := noteMutationProjection("note.tag", "Note tags updated.", note.Path, meta)
		p.Facts["tags"] = strings.Join(tags, ",")
		_, recordBody := splitFrontmatter(updated)
		recordNote := domain.Note{ID: note.ID, Title: note.Title, Path: note.Path, Tags: tags, Body: recordBody, Project: note.Project, Status: meta["status"]}
		p.Data = map[string]any{"note": domain.Note{ID: note.ID, Title: note.Title, Path: note.Path, Tags: tags, Project: note.Project, Status: meta["status"]}}
		return finalizeMetadataMutation(ctx, root, "note.tag:"+recordNote.ID+":"+req.Operation+":"+strings.Join(tags, ","), recordNote, p)
	})
}
func (s *Service) NoteVerify(ctx context.Context, req NoteVerifyRequest) (domain.Projection, error) {
	return runVault("note.verify", req.VaultPath, false, func(root string) (domain.Projection, error) {
		actor := must1(mustNonEmpty(req.Actor, "actor_required", "note verify requires an actor and no identity is configured", "Configure `pinax config set identity <id>` or pass --actor human:<id> explicitly"))
		note := must1(resolveNoteRef(must1(scanNotes(root)), req.NoteRef))
		path := must1(safeJoin(root, note.Path))
		content := must1(os.ReadFile(path))
		signals, err := domain.ParseTrustSignals(content)
		if err != nil {
			bailErr("trust_field_invalid", fmt.Sprintf("%s in %s", err.Error(), note.Path), "Fix the existing trust timestamp to ISO8601 with UTC offset before verifying")
		}
		now := s.now()
		if existing, ok := signals.FindVerifiedEventSameDay(actor, now); ok {
			return okProj("note.verify", "Verification event already recorded today.", map[string]any{"note": noteGraphNoteSummary(note), "event": existing, "idempotent": true}, "path", note.Path, "note_id", note.ID, "actor", actor, "at", existing.At, "idempotent", "true", "trust", domain.TrustTierOf(&signals), "writes", "false")
		}
		event := domain.TrustActorEvent{By: actor, At: now.UTC().Format(time.RFC3339), Note: strings.TrimSpace(req.Note)}
		updated := must1(domain.AppendTrustVerifiedEvent(content, event))
		checkErr(commitNoteContent(path, path, string(updated)))
		updatedSignals := must1(domain.ParseTrustSignals(updated))
		note.Trust = &updatedSignals
		appendEventWarned(root, "note.verify", "success", map[string]string{"path": note.Path, "actor": actor})
		p, _ := projWith("note.verify", "Verification event appended.", map[string]any{"note": noteGraphNoteSummary(note), "event": event, "idempotent": false}, []string{note.Path}, nil, "path", note.Path, "note_id", note.ID, "actor", actor, "at", event.At, "idempotent", "false", "trust", domain.TrustTierOf(&updatedSignals))
		parsed := parseNote(note.Path, string(updated))
		parsed.Trust = &updatedSignals
		return finalizeMetadataMutation(ctx, root, "note.verify:"+parsed.ID+":"+actor+":"+now.UTC().Format("2006-01-02"), parsed, p)
	})
}
func (s *Service) PatchNoteProperty(ctx context.Context, req NotePropertyRequest) (domain.Projection, error) {
	return runProj("note.property", func() (domain.Projection, error) {
		key, keyErr := normalizePropertyKey(req.Key)
		checkCmdErr(keyErr)
		operation := strings.TrimSpace(req.Operation)
		root, note, path, content, meta := s.mustMutableNote(ctx, req.VaultPath, req.NoteRef)
		now := time.Now().UTC().Format(time.RFC3339)
		fields, removed, value, summary := map[string]string{"updated_at": now}, []string{}, "", "Note property updated."
		switch operation {
		case "set":
			formatted, valueErr := formatPropertyValue(req.Value)
			checkCmdErr(valueErr)
			fields[key], meta[key], value = formatted, formatted, strings.Trim(strings.TrimSpace(formatted), "\"")
		case "remove":
			removed, summary = []string{key}, "Note property removed."
			delete(meta, key)
		default:
			bailErr("invalid_property_operation", "Unknown property operation", "Use set or remove")
		}
		meta["updated_at"] = now
		updated, _ := patchFrontmatterFieldsRemoving(content, fields, removed)
		checkErr(commitNoteContent(path, path, updated))
		appendEventWarned(root, "note.property", "success", map[string]string{"path": note.Path, "operation": operation, "property": key})
		p := noteMutationProjection("note.property", summary, note.Path, meta)
		setNonEmptyFacts(p.Facts, "operation", operation, "property", key, "value", value)
		parsed := parseNote(note.Path, updated)
		p.Data = map[string]any{"note": parsed, "frontmatter": meta, "property": key, "operation": operation, "value": value}
		return finalizeMetadataMutation(ctx, root, "note.property:"+parsed.ID+":"+operation+":"+key+":"+value, parsed, p)
	})
}
func (s *Service) BulkTag(ctx context.Context, req NoteTagBulkRequest) (domain.Projection, error) {
	cmd := "tag." + req.Operation
	return runProj(cmd, func() (domain.Projection, error) {
		oldTags, tagErr := normalizeTagsForWrite([]string{req.OldTag})
		if tagErr != nil {
			checkErr(tagErr)
		} else if len(oldTags) != 1 {
			bailErr("invalid_tag", "A tag is required", "pinax note tags rename <old> <new> --vault <vault> --yes")
		}
		oldTag, newTag := oldTags[0], ""
		if req.Operation == "rename" {
			if newTags, tagErr := normalizeTagsForWrite([]string{req.NewTag}); tagErr != nil {
				checkErr(tagErr)
			} else if len(newTags) != 1 {
				bailErr("invalid_tag", "rename requires a new tag", "pinax note tags rename <old> <new> --vault <vault> --yes")
			} else {
				newTag = newTags[0]
			}
		} else if req.Operation != "delete" {
			bailErr("invalid_tag_operation", "Unknown tag batch operation", "Use rename or delete")
		}
		root := must1(cleanVaultPath(req.VaultPath))
		bailIf(!req.DryRun && !req.Yes, "approval_required", "Batch tag writes require --yes", "Add --dry-run to preview first, then add --yes after confirming")
		changed := make([]domain.Note, 0)
		for _, note := range must1(scanNotes(root)) {
			if !containsString(cleanTags(note.Tags), oldTag) {
				continue
			}
			updatedTags := removeTags(note.Tags, []string{oldTag})
			if req.Operation == "rename" {
				updatedTags = mergeTags(updatedTags, []string{newTag})
			}
			note.Tags = updatedTags
			changed = append(changed, note)
		}
		p, _ := okProj(cmd, "Tag batch plan generated.", map[string]any{"notes": changed, "old_tag": oldTag, "new_tag": newTag, "operation": req.Operation, "dry_run": req.DryRun}, "old_tag", oldTag, "new_tag", newTag, "matched", intFact(len(changed)), "changed", intFact(len(changed)), "dry_run", boolFact(req.DryRun), "writes", boolFact(!req.DryRun))
		if req.DryRun || len(changed) == 0 {
			return p, nil
		}
		p.Summary = "Tag batch update applied."
		for _, note := range changed {
			_, current, path, content, meta, err := loadMutableResolvedNote(root, note)
			checkErr(err)
			meta["tags"], meta["updated_at"] = formatTags(note.Tags), time.Now().UTC().Format(time.RFC3339)
			updated, _ := patchFrontmatterFields(content, meta)
			checkErr(commitNoteContent(path, path, updated))
			_ = must1(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, cmd+":"+parseNote(current.Path, updated).ID+":"+oldTag+":"+newTag, parseNote(current.Path, updated), ""))
		}
		appendEventWarned(root, cmd, "success", map[string]string{"old_tag": oldTag, "new_tag": newTag, "changed": intFact(len(changed))})
		p.Facts["record_events"] = intFact(len(changed))
		return finalizeNoteMutationIndex(root, p), nil
	})
}
func (s *Service) BulkFolder(ctx context.Context, req NoteFolderBulkRequest) (domain.Projection, error) {
	cmd := "folder." + trimmedOr(req.Operation, "rename")
	return runProj(cmd, func() (domain.Projection, error) {
		bailIf(strings.TrimSpace(req.Operation) != "rename", "invalid_folder_operation", "Unknown folder batch operation", "Use rename")
		oldFolder, folderErr := validateRequiredNoteFolder(req.OldFolder, "old")
		checkCmdErr(folderErr)
		newFolder, folderErr := validateRequiredNoteFolder(req.NewFolder, "new")
		if folderErr != nil {
			checkErr(folderErr)
		} else if oldFolder == newFolder {
			bailErr("invalid_folder", "Old and new folders cannot be the same", "Provide a different target folder, or use pinax note folders list to view existing folders")
		} else if !req.DryRun && !req.Yes {
			bailErr("approval_required", "Batch folder writes require --yes", "Preview first with pinax note folders rename <old> <new> --dry-run --vault <vault> --json")
		}
		root := must1(cleanVaultPath(req.VaultPath))
		type folderChange struct {
			Note       domain.Note `json:"note"`
			OldPath    string      `json:"old_path"`
			TargetPath string      `json:"target_path"`
			OldFolder  string      `json:"old_folder"`
			NewFolder  string      `json:"new_folder"`
		}
		changes, seenTargets := []folderChange{}, map[string]string{}
		for _, note := range must1(scanNotes(root)) {
			if !noteHasFolder(note, oldFolder) {
				continue
			}
			targetRel := folderRenameTargetPath(note, oldFolder, newFolder)
			if prev := seenTargets[targetRel]; prev != "" && prev != note.Path {
				bailErr("note_path_conflict", "Multiple notes would be written to the same target path", "Rename conflicting notes first or choose a more specific folder")
			}
			seenTargets[targetRel], changes = note.Path, append(changes, folderChange{Note: note, OldPath: note.Path, TargetPath: targetRel, OldFolder: oldFolder, NewFolder: newFolder})
		}
		for _, ch := range changes {
			if ch.TargetPath != ch.OldPath {
				mustNotExist(must1(safeJoin(root, ch.TargetPath)), "note_path_conflict", "Target note path already exists", "Move or rename the same-named note in the target directory first")
			}
		}
		p, _ := okProj(cmd, "Folder batch rename plan generated.", map[string]any{"changes": changes, "old_folder": oldFolder, "new_folder": newFolder, "operation": "rename", "dry_run": req.DryRun}, "old_folder", oldFolder, "new_folder", newFolder, "matched", intFact(len(changes)), "changed", intFact(len(changes)), "dry_run", boolFact(req.DryRun), "writes", boolFact(!req.DryRun), "requires_snapshot", "true")
		if req.DryRun || len(changes) == 0 {
			return p, nil
		}
		p.Summary = "Folder batch rename applied."
		for _, ch := range changes {
			_, note, path, content, meta, err := loadMutableResolvedNote(root, ch.Note)
			checkErr(err)
			meta["folder"], meta["updated_at"] = newFolder, time.Now().UTC().Format(time.RFC3339)
			updated, _ := patchFrontmatterFields(content, meta)
			checkErr(commitNoteContent(path, must1(safeJoin(root, ch.TargetPath)), updated))
			parsed := parseNote(ch.TargetPath, updated)
			parsed.Path, parsed.ID = ch.TargetPath, trimmedOr(parsed.ID, note.ID)
			_ = must1(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMoved, cmd+":"+parsed.ID+":"+oldFolder+":"+newFolder+":"+ch.TargetPath, parsed, ch.OldPath))
		}
		appendEventWarned(root, cmd, "success", map[string]string{"old_folder": oldFolder, "new_folder": newFolder, "changed": intFact(len(changes))})
		p.Facts["record_events"] = intFact(len(changes))
		return finalizeNoteMutationIndex(root, p), nil
	})
}
func validateRequiredNoteFolder(raw, label string) (string, *domain.CommandError) {
	if folder, err := validateOptionalNoteFolder(raw); err != nil {
		if ce, ok := err.(*domain.CommandError); ok {
			return "", ce
		}
		return "", cmdErr("invalid_folder", err.Error(), "Use a folder like inbox, reference, or work/research")
	} else if folder == "" {
		return "", cmdErr("invalid_folder", label+" folder cannot be empty", "pinax note folders rename <old> <new> --vault <vault> --dry-run")
	} else {
		return folder, nil
	}
}
func noteHasFolder(note domain.Note, folder string) bool {
	return slices.Contains(noteDimensionValues(note, "folder"), folder)
}
func folderRenameTargetPath(note domain.Note, oldFolder, newFolder string) string {
	dir, base := filepath.ToSlash(filepath.Dir(note.Path)), filepath.Base(note.Path)
	if dir == "." {
		dir = ""
	}
	switch {
	case strings.HasPrefix(dir, "notes/") && strings.TrimPrefix(dir, "notes/") == oldFolder:
		return filepath.ToSlash(filepath.Join("notes", newFolder, base))
	case strings.HasSuffix(dir, "/"+oldFolder):
		return filepath.ToSlash(filepath.Join(strings.TrimSuffix(dir, oldFolder), newFolder, base))
	default:
		return filepath.ToSlash(filepath.Join(newFolder, base))
	}
}
func cleanTags(tags []string) []string {
	seen, out := map[string]bool{}, make([]string, 0, len(tags))
	for _, tag := range tags {
		for _, part := range strings.Split(tag, ",") {
			if part = strings.TrimPrefix(strings.TrimSpace(part), "#"); part != "" && !seen[part] {
				seen[part], out = true, append(out, part)
			}
		}
	}
	return out
}
func splitCommaValues(raw string) []string {
	parts := strings.Split(raw, ",")
	values := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			values = append(values, p)
		}
	}
	return values
}
func normalizeTagsForWrite(tags []string) ([]string, *domain.CommandError) {
	seen, out := map[string]bool{}, make([]string, 0, len(tags))
	for _, raw := range tags {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		tag := strings.TrimPrefix(trimmed, "#")
		if tag == "" || !isSafeTagValue(tag) {
			return nil, invalidTagError()
		}
		if !seen[tag] {
			seen[tag], out = true, append(out, tag)
		}
	}
	return out, nil
}
func isSafeTagValue(tag string) bool {
	for _, r := range tag {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' && r != '-' && r != '/' {
			return false
		}
	}
	return true
}
func invalidTagError() *domain.CommandError {
	return cmdErr("invalid_tag", "tag may only contain letters, numbers, CJK characters, _, -, or /, and cannot contain YAML structural characters, commas, whitespace, or control characters", "For example, pinax note tag add <note> research/work --vault <vault>")
}

var reservedProperties = map[string]string{
	"schema_version": "schema_version is managed by Pinax", "note_id": "note_id is managed by the record ledger",
	"tags": "Use pinax note tag add|remove|set for tags", "title": "Use pinax note rename for title",
	"created_at": "created_at is maintained by Pinax at creation time", "updated_at": "updated_at is maintained by Pinax write commands",
}

func normalizePropertyKey(raw string) (string, *domain.CommandError) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", invalidPropertyKeyError()
	} else if reason := reservedProperties[key]; reason != "" {
		return "", cmdErr("reserved_property", "Reserved property cannot be modified through note property: "+key, reason)
	}
	for i, r := range key {
		if (i == 0 && r != '_' && !unicode.IsLetter(r)) || (r != '_' && r != '-' && r != '.' && !unicode.IsLetter(r) && !unicode.IsDigit(r)) {
			return "", invalidPropertyKeyError()
		}
	}
	return key, nil
}
func invalidPropertyKeyError() *domain.CommandError {
	return cmdErr("invalid_property", "property key may only contain letters, numbers, _, -, or ., and cannot start with a number or symbol", "For example, pinax note property set <note> priority 2 --vault <vault>")
}
func formatPropertyValue(raw string) (string, *domain.CommandError) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", cmdErr("invalid_property_value", "property value cannot be empty", "To delete a property, use pinax note property remove <note> <property> --vault <vault>")
	}
	for _, r := range value {
		if r == '\n' || r == '\r' || unicode.IsControl(r) {
			return "", cmdErr("invalid_property_value", "property value cannot contain newlines or control characters", "Use a single-line scalar value; put complex content in the body")
		}
	}
	if strings.TrimSpace(value) != value || strings.ContainsAny(value, ":#[]{}&*!|>'\"%@`,") {
		return quoteFrontmatterValue(value), nil
	}
	return value, nil
}
func quoteFrontmatterValue(value string) string {
	return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(value) + "\""
}
func formatTags(tags []string) string { return "[" + strings.Join(tags, ", ") + "]" }
func makeLinkRewriteOp(sourcePath, sourceObjID, targetObjID, oldTarget, newPath, newTitle string) domain.PlanOperation {
	return domain.PlanOperation{Kind: "link_rewrite", Path: sourcePath, Target: newPath, Reason: "Review Markdown link text after target rename or move; object edge remains stable.", Status: "manual_review", Evidence: []string{"source_object_id=" + sourceObjID, "target_object_id=" + targetObjID, "old_target=" + oldTarget, "new_title=" + newTitle}}
}
func linkRewriteOperationsForTarget(notes []domain.Note, target domain.Note, newPath, newTitle string) []domain.PlanOperation {
	_, incoming := BuildEnhancedLinkGraph(notes)
	links := incoming[target.Path]
	ops := make([]domain.PlanOperation, len(links))
	for i, l := range links {
		ops[i] = makeLinkRewriteOp(l.SourcePath, l.SourceObjectID, target.ID, l.TargetRaw, newPath, newTitle)
	}
	return ops
}
func indexedLinkRewriteOperations(root string, target domain.Note, newPath, newTitle string) []domain.PlanOperation {
	rows, err := noteindex.LinksByTargetObjectID(root, target.ID)
	if err != nil {
		return nil
	}
	ops := make([]domain.PlanOperation, len(rows))
	for i, r := range rows {
		ops[i] = makeLinkRewriteOp(r.NotePath, r.SourceObjectID, target.ID, r.TargetRaw, newPath, newTitle)
	}
	return ops
}
func attachLinkRewriteOperations(p *domain.Projection, ops []domain.PlanOperation, root string) {
	p.Facts["link_rewrite_operations"] = intFact(len(ops))
	data, ok := p.Data.(map[string]any)
	if !ok || data == nil {
		data = map[string]any{}
	}
	data["link_rewrite_operations"], p.Data = ops, data
	if len(ops) > 0 {
		p.Actions = append(p.Actions, act("review_links", fmt.Sprintf("pinax note links --all --vault %s --json", shellQuote(root))))
	}
}
func (s *Service) DailyOpen(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.openJournal(ctx, "daily", req)
}
func (s *Service) DailyShow(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.showJournal(ctx, "daily", req)
}
func (s *Service) DailyAppend(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.appendJournal(ctx, "daily", req)
}
func (s *Service) WeeklyOpen(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.openJournal(ctx, "weekly", req)
}
func (s *Service) WeeklyShow(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.showJournal(ctx, "weekly", req)
}
func (s *Service) WeeklyAppend(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.appendJournal(ctx, "weekly", req)
}
func (s *Service) MonthlyOpen(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.openJournal(ctx, "monthly", req)
}
func (s *Service) MonthlyShow(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.showJournal(ctx, "monthly", req)
}
func (s *Service) MonthlyAppend(ctx context.Context, req DailyRequest) (domain.Projection, error) {
	return s.appendJournal(ctx, "monthly", req)
}
func (s *Service) openJournal(ctx context.Context, period string, req DailyRequest) (domain.Projection, error) {
	return s.journalOp(period, "open", "opened.", req, func(root, rel string) (domain.Projection, error) {
		return s.EditNote(ctx, NoteEditRequest{VaultPath: root, NoteRef: rel, Editor: req.Editor})
	})
}
func (s *Service) showJournal(ctx context.Context, period string, req DailyRequest) (domain.Projection, error) {
	return s.journalOp(period, "show", "read.", req, func(root, rel string) (domain.Projection, error) {
		return s.ShowNoteProjection(ctx, ShowNoteRequest{VaultPath: root, NoteRef: rel})
	})
}
func (s *Service) journalOp(period, op, verb string, req DailyRequest, fn func(root, rel string) (domain.Projection, error)) (domain.Projection, error) {
	return runProj(period+"."+op, func() (domain.Projection, error) {
		root, rel, key := must3(s.ensureJournalNote(req.VaultPath, period, req))
		p, err := fn(root, rel)
		p.Command, p.Summary = period+"."+op, journalSummary(period, verb)
		p.Facts["template"], p.Facts["path"], p.Facts["date"], p.Facts["period"] = journalTemplateName(period, req), rel, key, period
		return p, err
	})
}
func (s *Service) appendJournal(_ context.Context, period string, req DailyRequest) (domain.Projection, error) {
	cmd := period + ".append"
	return runProj(cmd, func() (domain.Projection, error) {
		root, rel, key := must3(s.ensureJournalNote(req.VaultPath, period, req))
		body := must1(mustNonEmpty(req.Body, "body_required", period+" append requires --body", "pinax "+period+" append --body <text> --vault <vault>"))
		checkErr(appendFile(must1(safeJoin(root, rel)), "\n\n"+body+"\n"))
		checkErr(refreshIndex(root))
		appendEventWarned(root, cmd, "success", map[string]string{"path": rel})
		return projWith(cmd, journalSummary(period, "appended."), nil, []string{rel, ".pinax/index.sqlite"}, nil, "path", rel, "template", journalTemplateName(period, req), "date", key, "period", period, "index_updated", "true")
	})
}
func journalSummary(period, verb string) string {
	return pick(period == "daily", "Daily note ", journalLabel(period)+" ") + verb
}
func appendDailyIndex(root string, note domain.Note, now time.Time) (rel string, err error) {
	err = runErr(func() error {
		root, rel, _ = must3(ensureJournalNote(root, DailyRequest{Date: now.Format("2006-01-02")}))
		path := must1(safeJoin(root, rel))
		content := string(must1(os.ReadFile(path)))
		capture := ""
		for _, b := range must1(templateengine.InspectManagedBlocks(content)) {
			if b.Name == "daily-captures" {
				capture = content[b.ContentStart:b.ContentEnd]
				break
			}
		}
		if capture == "" {
			return &templateengine.Error{Code: "managed_block_missing", Message: "daily-captures managed block is missing"}
		} else if strings.Contains(capture, note.Path) {
			return nil
		}
		line := strings.TrimSpace(dailyIndexLine(note))
		if existing := strings.TrimSpace(capture); existing != "" {
			line = existing + "\n" + line
		}
		return os.WriteFile(path, []byte(must1(templateengine.ReplaceManagedBlock(content, "daily-captures", line))), 0o644)
	})
	return rel, err
}
func ensureJournalNote(vaultPath string, req DailyRequest) (string, string, string, error) {
	return NewService().ensureJournalNote(vaultPath, "daily", req)
}
func (s *Service) ensureJournalNote(vaultPath, period string, req DailyRequest) (root, rel, key string, err error) {
	err = runErr(func() error {
		root = must1(cleanVaultPath(vaultPath))
		checkErr(ensureVaultAssets(root))
		date := must1(journalDate(period, req))
		key = journalKey(period, date)
		templateName := journalTemplateName(period, req)
		var body string
		rel, body = must2(journalTemplateRender(root, templateName, period, key))
		rel = trimmedOr(rel, filepath.ToSlash(filepath.Join(period, key+".md")))
		for _, candidate := range []string{rel, filepath.ToSlash(filepath.Join("notes", period, key+".md"))} {
			if must1(existingJournalNoteCandidate(must1(safeJoin(root, candidate)), candidate)) {
				rel = candidate
				return nil
			}
		}
		path := must1(safeJoin(root, rel))
		journalObjectID := must1(s.allocateObjectID(identity.KindNote, root, rel))
		content := buildNoteContentWithObjectID(journalObjectID, journalTitle(period, key), "", period, period, []string{period}, "journal", time.Now().UTC().Format(time.RFC3339), body)
		checkErr(os.MkdirAll(filepath.Dir(path), 0o755))
		checkErr(atomicWriteFile(path, []byte(content), 0o644))
		journalNote := parseNote(rel, content)
		checkErr(refreshNoteIndex(root, journalNote))
		_ = must1(appendNoteRecordEvent(context.Background(), root, domain.RecordEventNoteCreated, "journal.create:"+journalNote.ID+":"+rel, journalNote, ""))
		appendEventWarned(root, period+".create", "success", map[string]string{"path": rel, "template": templateName})
		return nil
	})
	return root, rel, key, err
}
func existingJournalNoteCandidate(path, rel string) (bool, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if strings.HasPrefix(filepath.ToSlash(rel), "notes/daily/") {
		content, err := os.ReadFile(path)
		if err != nil {
			return false, err
		}
		if meta, _ := splitFrontmatter(string(content)); isPinaxNoteFrontmatter(meta) && isSystemIndexNote(parseNote(rel, string(content))) {
			return false, nil
		}
	}
	return true, nil
}
func journalTemplateName(period string, req DailyRequest) string {
	return trimmedOr(req.Template, "journal."+period)
}
func journalTemplateRender(root, templateName, period, key string) (string, string, error) {
	if body, err := loadTemplate(root, templateName); err != nil {
		return "", "", err
	} else if doc, err := templateengine.ParseDocument(templateName, body); err != nil {
		return "", "", templateEngineCommandError(err)
	} else if rendered, err := templateengine.New().Render(doc, templateengine.Context{Title: journalTitle(period, key), Date: key, Vars: map[string]string{"date": key}}); err != nil {
		return "", "", templateEngineCommandError(err)
	} else {
		return journalPathFromPattern(doc.Metadata.Output.PathPattern, period, key), rendered.Body, nil
	}
}
func journalPathFromPattern(pattern, period, key string) string {
	if pattern = strings.TrimSpace(pattern); pattern == "" {
		return filepath.ToSlash(filepath.Join(period, key+".md"))
	}
	return filepath.ToSlash(strings.NewReplacer("{{ .Date }}", key, "{{.Date}}", key, "{{ .Week }}", key, "{{.Week}}", key, "{{ .Month }}", key, "{{.Month}}", key).Replace(pattern))
}
func journalDate(period string, req DailyRequest) (time.Time, error) {
	date := time.Now().UTC()
	if value := strings.TrimSpace(req.Date); value != "" {
		parsed, err := parseJournalDateValue(period, value)
		if err != nil {
			return time.Time{}, cmdErr("invalid_journal_date", "journal date must be YYYY-MM-DD, YYYY-Www, or YYYY-MM", "Use --date 2026-06-06, --date 2026-W23, or --date 2026-06")
		}
		date = parsed.UTC()
	}
	if req.Prev {
		date = shiftJournalDate(period, date, -1)
	}
	if req.Next {
		date = shiftJournalDate(period, date, 1)
	}
	return date, nil
}
func shiftJournalDate(period string, date time.Time, dir int) time.Time {
	if period == "monthly" {
		return date.AddDate(0, dir, 0)
	}
	return date.AddDate(0, 0, dir*pick(period == "weekly", 7, 1))
}
func parseJournalDateValue(period, value string) (time.Time, error) {
	if period == "weekly" {
		if date, err := parseJournalISOWeek(value); err == nil {
			return date, nil
		}
	} else if period == "monthly" {
		if date, err := time.Parse("2006-01", value); err == nil {
			return date, nil
		}
	}
	return parseUserDate(value)
}
func parseJournalISOWeek(value string) (time.Time, error) {
	var year, week int
	if _, err := fmt.Sscanf(value, "%d-W%d", &year, &week); err != nil {
		return time.Time{}, err
	}
	jan4 := time.Date(year, 1, 4, 0, 0, 0, 0, time.UTC)
	return jan4.AddDate(0, 0, -int(jan4.Weekday()+6)%7+(week-1)*7), nil
}
func journalKey(period string, date time.Time) string {
	switch period {
	case "weekly":
		y, w := date.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", y, w)
	case "monthly":
		return date.Format("2006-01")
	default:
		return date.Format("2006-01-02")
	}
}
func journalTitle(period, key string) string {
	return pick(period == "daily", "Daily-"+key, journalLabel(period)+" "+key)
}
func journalNoteShellFriendlyAlias(note domain.Note) string {
	path := filepath.ToSlash(strings.TrimPrefix(note.Path, "notes/"))
	if !strings.HasPrefix(path, "daily/") || filepath.Ext(path) != ".md" {
		return ""
	}
	key := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if _, err := time.Parse("2006-01-02", key); err == nil && (note.Title == "Daily "+key || note.Title == "Daily-"+key) {
		return "Daily-" + key
	}
	return ""
}
func journalLabel(period string) string {
	return trimmedOr(map[string]string{"weekly": "Weekly", "monthly": "Monthly"}[period], "Daily")
}
func appendFile(path, text string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(text)
	return errors.Join(writeErr, file.Close())
}
func dailyIndexLine(note domain.Note) string {
	parts := []string{"- " + note.Path}
	for _, tag := range cleanTags(note.Tags) {
		parts = append(parts, "#"+tag)
	}
	for _, kv := range [][2]string{{"group", note.Project}, {"folder", note.Folder}, {"kind", note.Kind}, {"status", note.Status}} {
		if kv[1] != "" {
			parts = append(parts, kv[0]+"="+kv[1])
		}
	}
	return strings.Join(parts, " | ") + "\n"
}
func (s *Service) InboxCapture(ctx context.Context, req CreateNoteRequest) (domain.Projection, error) {
	req.Folder, req.Kind, req.Status = "inbox", "inbox", "inbox"
	p, err := s.CreateNote(ctx, req)
	p.Command = "inbox.capture"
	if err == nil && !req.DryRun {
		p.Summary = "Inbox note captured."
	}
	return p, err
}
func (s *Service) InboxList(ctx context.Context, req VaultRequest) (domain.Projection, error) {
	p, err := s.ListNotesQuery(ctx, NoteListRequest{VaultPath: req.VaultPath, Status: "inbox", Sort: "updated"})
	p.Command, p.Summary = "inbox.list", "Inbox notes listed."
	return p, err
}
func (s *Service) InboxTriage(ctx context.Context, req InboxTriageRequest) (domain.Projection, error) {
	if strings.EqualFold(strings.TrimSpace(req.Status), "discarded") {
		return s.transitionNoteLifecycle(ctx, req.VaultPath, req.NoteRef, "discarded", "", "", "", req.Yes, req.DryRun, "inbox.triage", "Inbox note discarded.")
	}
	return runProj("inbox.triage", func() (domain.Projection, error) {
		root, note, path, content, meta, _, err := loadMutableNote(req.VaultPath, req.NoteRef)
		checkErr(err)
		group := must1(mustNonEmpty(req.Group, "group_required", "inbox triage requires --group", "pinax inbox triage <note> --group <group> --vault <vault>"))
		checkErr(validateProjectSlug(group))
		folder := trimmedOr(must1(validateOptionalNoteFolder(req.Folder)), "inbox")
		projectPrefix := filepath.ToSlash(filepath.Join("notes", group))
		if project, err := findProject(root, group); err == nil && strings.TrimSpace(project.NotesPrefix) != "" {
			projectPrefix = project.NotesPrefix
		}
		targetRel := filepath.ToSlash(filepath.Join(projectPrefix, folder, filepath.Base(note.Path)))
		target := must1(safeJoin(root, targetRel))
		mustNotExist(target, "note_path_conflict", "Target note path already exists", "Choose another folder or handle the existing file first")
		if req.DryRun {
			return okProj("inbox.triage", "Inbox triage planned.", nil, "writes", "false", "path", note.Path, "planned_path", targetRel)
		}
		meta["project"], meta["folder"], meta["updated_at"] = group, folder, time.Now().UTC().Format(time.RFC3339)
		setNonEmptyFacts(meta, "kind", req.Kind, "status", req.Status)
		updated, _ := patchFrontmatterFields(content, meta)
		checkErr(commitNoteContent(path, target, updated))
		event := must1(recordLifecycleChange(ctx, root, "inbox.triage", domain.RecordEventNoteMoved, parseNote(targetRel, updated), note.Path, "", func() error { return commitNoteContent(target, path, content) }))
		appendEventWarned(root, "inbox.triage", "success", map[string]string{"from": note.Path, "to": targetRel})
		p := noteMutationProjection("inbox.triage", "Inbox note triaged.", targetRel, meta)
		p.Facts["path"], p.Facts["group"], p.Facts["project"], p.Facts["folder"], p.Facts["kind"], p.Facts["status"], p.Evidence = targetRel, group, group, folder, meta["kind"], meta["status"], []string{targetRel, ".pinax/index.sqlite"}
		applyRecordEventFacts(&p, event)
		return finalizeNoteMutationIndex(root, p), nil
	})
}
func withMonitoredVault(cmd, vaultPath string, facts map[string]string, fn func(root string, rec *monitorRecorder) (domain.Projection, error)) (p domain.Projection, err error) {
	root, err := cleanVaultPath(vaultPath)
	if err != nil {
		return errProj(cmd, err)
	}
	rec := startMonitorRun(root, cmd, facts)
	defer func() {
		runID, ev := rec.Finish(p.Status, err)
		addMonitorProjectionFacts(&p, runID, ev)
	}()
	return runProj(cmd, func() (domain.Projection, error) { return fn(root, rec) })
}
func monitoredStep(rec *monitorRecorder, name string, facts map[string]string, fn func() error) error {
	end := rec.BeginStep(name, facts)
	err := fn()
	end(err)
	return err
}
func mustStep(rec *monitorRecorder, name string, facts map[string]string, fn func() error) {
	checkErr(monitoredStep(rec, name, facts, fn))
}
func (s *Service) SyncIndex(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("index.sync", req.VaultPath, true, func(root string) (domain.Projection, error) {
		res := must1(noteindex.Sync(root, must1(scanNotes(root))))
		appendEventWarned(root, "index.sync", "success", map[string]string{"created": intFact(res.Created), "changed": intFact(res.Changed), "moved": intFact(res.Moved), "deleted": intFact(res.Deleted)})
		return projWith("index.sync", "Local index synced.", res, []string{".pinax/index.sqlite"}, nil, "created", intFact(res.Created), "changed", intFact(res.Changed), "moved", intFact(res.Moved), "deleted", intFact(res.Deleted), "restored", "0", "skipped", intFact(res.Skipped), "candidates", "0", "failed", intFact(res.Failed), "index_status", "fresh")
	})
}
func (s *Service) IndexLookup(_ context.Context, req IndexLookupRequest) (domain.Projection, error) {
	return runVault("index.lookup", req.VaultPath, false, func(root string) (domain.Projection, error) {
		query := must1(mustNonEmpty(req.Query, "argument_required", "index lookup requires a query", "pinax index lookup <query> --vault <vault>"))
		scope, kind := trimmedOr(req.Scope, "registered"), trimmedOr(req.Kind, "all")
		notes := must1(scanNotes(root))
		status, _ := noteindex.Inspect(root, notes)
		candidates := []VaultObjectCandidate{}
		if scopeAllows(scope, "registered") && kindAllows(kind, "note") {
			for _, n := range notes {
				if fields, score := noteCandidateMatch(n, query); score > 0 {
					candidates = append(candidates, VaultObjectCandidate{ObjectKind: "note", Path: n.Path, Title: n.Title, NoteID: n.ID, ManagedStatus: "registered", MatchFields: fields, Score: score, IndexStatus: status.Status})
				}
			}
		}
		appendIf(&candidates, scopeAllows(scope, "adoptable") && kindAllows(kind, "file"), must1(adoptableMarkdownCandidates(root, notes, query, status.Status))...)
		if scopeAllows(scope, "assets") && kindAllows(kind, "asset") {
			for _, a := range must1(pinaxassets.Load(root)).Assets {
				if fields, score := assetCandidateMatch(a, query); score > 0 {
					candidates = append(candidates, VaultObjectCandidate{ObjectKind: "asset", Path: a.Path, AssetID: a.ID, ManagedStatus: a.ManagedStatus, MatchFields: fields, Score: score, MediaType: a.MediaType, IndexStatus: status.Status})
				}
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].Score != candidates[j].Score {
				return candidates[i].Score > candidates[j].Score
			}
			return candidates[i].Path < candidates[j].Path
		})
		p, _ := projWith("index.lookup", "Vault object lookup completed.", map[string]any{"candidates": candidates}, []string{status.Path}, acts("refresh", fmt.Sprintf("pinax index refresh --vault %s --json", shellQuote(root))), "query", query, "scope", scope, "kind", kind, "candidates", intFact(len(candidates)), "index_status", status.Status)
		partialIf(&p, len(candidates) > 1)
		for i, c := range candidates {
			px := fmt.Sprintf("candidate.%d.", i+1)
			p.Facts[px+"object_kind"], p.Facts[px+"path"], p.Facts[px+"managed_status"] = c.ObjectKind, c.Path, c.ManagedStatus
		}
		return p, nil
	})
}
func scopeAllows(scope, target string) bool {
	return scope == "all" || scope == target || (scope == "registered_or_adoptable" && (target == "registered" || target == "adoptable"))
}
func kindAllows(kind, target string) bool { return kind == "" || kind == "all" || kind == target }

type candidateCheck struct {
	field, value    string
	exact, contains int
}

func noteCandidateMatch(n domain.Note, query string) ([]string, int) {
	return matchFields(strings.ToLower(query), []candidateCheck{{"note_id", n.ID, 100, 60}, {"path", n.Path, 95, 55}, {"filename", filepath.Base(n.Path), 90, 50}, {"stem", strings.TrimSuffix(filepath.Base(n.Path), filepath.Ext(n.Path)), 90, 50}, {"title", n.Title, 85, 45}, {"journal_alias", journalNoteShellFriendlyAlias(n), 85, 45}})
}
func assetCandidateMatch(a pinaxassets.Asset, query string) ([]string, int) {
	return matchFields(strings.ToLower(query), []candidateCheck{{"asset_id", a.ID, 100, 60}, {"path", a.Path, 95, 55}, {"filename", a.Filename, 90, 50}, {"stem", a.Stem, 90, 50}})
}
func fileCandidateMatch(path, query string) ([]string, int) {
	return matchFields(strings.ToLower(query), []candidateCheck{{"path", path, 95, 55}, {"filename", filepath.Base(path), 90, 50}, {"stem", strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), 90, 50}})
}
func matchFields(q string, checks []candidateCheck) ([]string, int) {
	type fieldScore struct {
		field        string
		score, order int
	}
	matchedFields, score := map[string]fieldScore{}, 0
	for order, ch := range checks {
		v, m := strings.ToLower(strings.TrimSpace(ch.value)), 0
		if v == q && v != "" {
			m = ch.exact
		} else if v != "" && strings.Contains(v, q) {
			m = ch.contains
		}
		if m > 0 {
			if cur, ok := matchedFields[ch.field]; !ok || m > cur.score {
				matchedFields[ch.field] = fieldScore{ch.field, m, order}
			}
			score = max(score, m)
		}
	}
	fields := make([]fieldScore, 0, len(matchedFields))
	for _, f := range matchedFields {
		fields = append(fields, f)
	}
	sort.SliceStable(fields, func(i, j int) bool {
		if fields[i].score != fields[j].score {
			return fields[i].score > fields[j].score
		}
		return fields[i].order < fields[j].order
	})
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = f.field
	}
	return out, score
}
func adoptableMarkdownCandidates(root string, notes []domain.Note, query, indexStatus string) ([]VaultObjectCandidate, error) {
	registered := make(map[string]bool, len(notes))
	for _, n := range notes {
		registered[n.Path] = true
	}
	candidates := []VaultObjectCandidate{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		} else if rel, err := filepath.Rel(root, path); err != nil {
			return err
		} else if rel = filepath.ToSlash(rel); entry.IsDir() {
			return pick(rel == ".git" || strings.HasPrefix(rel, ".pinax"), filepath.SkipDir, error(nil))
		} else if filepath.Ext(rel) == ".md" && !registered[rel] {
			if fields, score := fileCandidateMatch(rel, query); score > 0 {
				candidates = append(candidates, VaultObjectCandidate{ObjectKind: "file", Path: rel, ManagedStatus: "adoptable", MatchFields: fields, Score: score, IndexStatus: indexStatus})
			}
		}
		return nil
	})
	return candidates, err
}
func (s *Service) IndexRefresh(ctx context.Context, req IndexRefreshRequest) (domain.Projection, error) {
	changedSince := strings.TrimSpace(req.ChangedSince)
	return withMonitoredVault("index.refresh", req.VaultPath, map[string]string{"changed_since": changedSince}, func(root string, rec *monitorRecorder) (domain.Projection, error) {
		mustStep(rec, "vault_assets.ensure", nil, func() error { return ensureVaultAssets(root) })
		var changedCandidates []pinaxversion.ChangedPath
		var res noteindex.RefreshResult
		var failedPaths []string
		var handledFast bool
		if changedSince == "" {
			mustStep(rec, "index.refresh_incremental", nil, func() (err error) {
				res, handledFast, err = noteindex.RefreshIncremental(root, func(absPath, relPath string) (domain.Note, error) {
					content, readErr := os.ReadFile(absPath)
					if readErr != nil {
						return domain.Note{}, readErr
					}
					meta, _, _ := markdownnote.ParseFrontmatter(content)
					if !isPinaxNoteFrontmatter(meta) {
						return domain.Note{}, noteindex.ErrSkipNote
					}
					note := parseNote(relPath, string(content))
					if isSystemIndexNote(note) || isSystemJournalNote(note) {
						return domain.Note{}, noteindex.ErrSkipNote
					}
					signals, trustErr := domain.ParseTrustSignals(content)
					if trustErr != nil {
						return domain.Note{}, cmdErr("trust_field_invalid", fmt.Sprintf("%s in %s", trustErr.Error(), relPath), "Fix the timestamp to ISO8601 with UTC offset, or remove the trust field")
					}
					note.Trust = &signals
					return note, nil
				})
				return err
			})
		}
		if !handledFast {
			var validNotes []domain.Note
			mustStep(rec, "notes.scan", nil, func() (err error) { validNotes, failedPaths, err = scanIndexRefreshNotes(root); return })
			if changedSince != "" {
				mustStep(rec, "version.changed_since", nil, func() (err error) {
					changedCandidates, err = s.versionBackend.ChangedSince(ctx, pinaxversion.ChangedSinceRequest{Root: root, SinceRevision: changedSince})
					return
				})
				mustStep(rec, "index.refresh_changed", map[string]string{"changed_candidates": intFact(len(changedCandidates))}, func() (err error) {
					res, err = noteindex.RefreshChanged(root, validNotes, changedCandidates, noteindex.RefreshOptions{})
					return
				})
			} else {
				mustStep(rec, "index.refresh", map[string]string{"notes": intFact(len(validNotes))}, func() (err error) {
					res, err = noteindex.Refresh(root, validNotes, noteindex.RefreshOptions{})
					res.Scanned = len(validNotes) + len(failedPaths)
					return
				})
			}
		}
		res.Failed += len(failedPaths)
		res.FailedPaths = append(res.FailedPaths, failedPaths...)
		status := "success"
		if res.Failed > 0 || res.IndexStatus == "partial" {
			res.IndexStatus, status = "partial", "partial"
		}
		appendEventWarned(root, "index.refresh", status, map[string]string{"scanned": intFact(res.Scanned), "indexed": intFact(res.Indexed), "failed": intFact(res.Failed)})
		var actions []domain.Action
		if status == "partial" {
			actions = acts("doctor", fmt.Sprintf("pinax index doctor --vault %s", shellQuote(root)), "rebuild", fmt.Sprintf("pinax index rebuild --vault %s", shellQuote(root)))
		}
		p, _ := projWith("index.refresh", "Local index refresh completed.", res, append([]string{".pinax/index.sqlite"}, res.FailedPaths...), actions, "scanned", intFact(res.Scanned), "changed", intFact(res.Changed), "skipped", intFact(res.Skipped), "indexed", intFact(res.Indexed), "created", intFact(res.Created), "moved", intFact(res.Moved), "deleted", intFact(res.Deleted), "failed", intFact(res.Failed), "failed_paths", strings.Join(res.FailedPaths, ","), "batches", intFact(res.Batches), "duration_ms", fmt.Sprint(res.DurationMillis), "index_status", res.IndexStatus, "schema_version", noteindex.SchemaVersion, "path", ".pinax/index.sqlite")
		p.Status = status
		if changedSince != "" {
			p.Facts["changed_since"], p.Facts["changed_candidates"] = changedSince, intFact(len(changedCandidates))
		}
		return p, nil
	})
}
func refreshableIndexNotes(notes []domain.Note) ([]domain.Note, []string) {
	valid, failed := make([]domain.Note, 0, len(notes)), make([]string, 0)
	for _, n := range notes {
		if strings.TrimSpace(n.Path) == "" || strings.TrimSpace(n.ID) == "" {
			failed = append(failed, n.Path)
		} else {
			valid = append(valid, n)
		}
	}
	return valid, failed
}
func (s *Service) IndexRepair(_ context.Context, req IndexRepairRequest) (domain.Projection, error) {
	kind := trimmedOr(req.Kind, "recreate")
	return withMonitoredVault("index.repair", req.VaultPath, map[string]string{"kind": strings.TrimSpace(req.Kind), "dry_run": boolFact(req.DryRun)}, func(root string, rec *monitorRecorder) (domain.Projection, error) {
		bailIf(kind != "recreate", "index_repair_kind_invalid", "index repair kind is unsupported", "Use --kind recreate")
		const indexRel = ".pinax/index.sqlite"
		mode := pick(req.DryRun || !req.Yes, "preview", "apply")
		op := map[string]string{"kind": kind, "mode": mode, "risk": "low", "path": indexRel, "reason": "recreate local projection"}
		if req.DryRun {
			return projWith("index.repair", "Index repair plan generated.", map[string]any{"operations": []map[string]string{op}}, []string{indexRel}, nil, "dry_run", "true", "writes", "false", "operations", "1", "kind", kind, "risk.low", "1")
		} else if !req.Yes {
			bailErr("approval_required", "index repair requires --yes or --dry-run", fmt.Sprintf("Run pinax index repair --vault %s --kind recreate --dry-run first, then add --yes after confirming", shellQuote(root)))
		}
		var backupRel string
		var notes []domain.Note
		var counts noteindex.Counts
		mustStep(rec, "index.backup", nil, func() (err error) { backupRel, err = backupIndexProjection(root); return })
		mustStep(rec, "notes.scan", nil, func() (err error) { notes, err = scanNotes(root); return })
		validNotes, _ := refreshableIndexNotes(ordinaryNotes(notes))
		mustStep(rec, "index.rebuild", map[string]string{"notes": intFact(len(validNotes))}, func() (err error) { counts, err = noteindex.Rebuild(root, validNotes); return })
		appendEventWarned(root, "index.repair", "success", map[string]string{"kind": kind, "writes": "true"})
		return projWith("index.repair", "Index projection repaired.", map[string]any{"operations": []map[string]string{op}, "backup_path": backupRel, "counts": counts}, []string{indexRel, backupRel}, nil, "dry_run", "false", "writes", "true", "operations", "1", "kind", kind, "risk.low", "1", "index_status", "fresh", "notes", intFact(counts.Notes), "path", indexRel)
	})
}
func backupIndexProjection(root string) (rel string, err error) {
	err = runErr(func() error {
		indexPath := filepath.Join(root, ".pinax", "index.sqlite")
		if _, sErr := os.Stat(indexPath); os.IsNotExist(sErr) {
			rel = ".pinax/index.sqlite"
			return nil
		} else {
			checkErr(sErr)
		}
		checkErr(os.MkdirAll(filepath.Join(root, ".pinax", "index-backups"), 0o755))
		rel = filepath.ToSlash(filepath.Join(".pinax", "index-backups", "index-"+time.Now().UTC().Format("20060102T150405.000000000")+".sqlite"))
		return os.Rename(indexPath, filepath.Join(root, filepath.FromSlash(rel)))
	})
	return rel, err
}
func (s *Service) RebuildIndex(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return withMonitoredVault("index.rebuild", req.VaultPath, nil, func(root string, rec *monitorRecorder) (domain.Projection, error) {
		var notes []domain.Note
		var counts noteindex.Counts
		mustStep(rec, "vault_assets.ensure", nil, func() error { return ensureVaultAssets(root) })
		mustStep(rec, "notes.scan", nil, func() (err error) { notes, err = scanNotes(root); notes = ordinaryNotes(notes); return })
		mustStep(rec, "index.rebuild", map[string]string{"notes": intFact(len(notes))}, func() (err error) { counts, err = noteindex.Rebuild(root, notes); return })
		appendEventWarned(root, "index.rebuild", "success", map[string]string{"notes": intFact(counts.Notes)})
		return projWith("index.rebuild", "Local index rebuilt.", map[string]any{"counts": counts}, []string{".pinax/index.sqlite"}, nil, "notes", intFact(counts.Notes), "tags", intFact(counts.Tags), "links", intFact(counts.Links), "tokens", intFact(counts.Tokens), "attachments", intFact(counts.Attachments), "dimensions", intFact(counts.Dimensions), "folders", intFact(counts.Folders), "schema_version", noteindex.SchemaVersion)
	})
}
func (s *Service) InitIndex(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return withMonitoredVault("index.init", req.VaultPath, nil, func(root string, rec *monitorRecorder) (domain.Projection, error) {
		var status noteindex.Status
		mustStep(rec, "vault_assets.ensure", nil, func() error { return ensureVaultAssets(root) })
		mustStep(rec, "index.init", nil, func() (err error) { status, err = noteindex.Init(root); return })
		return projWith("index.init", "Local index database initialized.", status, []string{status.Path}, nil, "path", status.Path, "index_status", status.Status, "schema_version", status.SchemaVersion)
	})
}
func (s *Service) IndexDoctor(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runProj("index.doctor", func() (domain.Projection, error) {
		root, notes, status := must3(inspectVaultIndex(req.VaultPath, true))
		issues := indexDoctorIssues(root, status)
		report := domain.VaultDoctorReport{VaultPath: root, Issues: issues, Counts: countIssuesBySeverity(issues), Stats: domain.VaultStats{VaultPath: root, NoteCount: len(notes), IndexStatus: status.Status, IndexPath: status.Path}}
		p, _ := projWith("index.doctor", "Local index diagnostics completed.", report, append([]string{status.Path}, status.Evidence...), nil, "path", status.Path, "index_status", status.Status, "notes", intFact(len(notes)), "issues.total", intFact(len(issues)), "schema_version", trimmedOr(status.SchemaVersion, noteindex.SchemaVersion))
		for sev, c := range report.Counts {
			p.Facts["issues."+sev] = intFact(c)
		}
		if len(issues) > 0 {
			p.Status, p.Facts["issue_codes"], p.Actions = "partial", indexIssueCodes(issues), nextActionsFromIssues(issues)
		}
		return p, nil
	})
}
func inspectVaultIndex(vaultPath string, ordinaryOnly bool) (root string, notes []domain.Note, status noteindex.Status, err error) {
	err = runErr(func() error {
		root = must1(cleanVaultPath(vaultPath))
		notes = must1(scanNotes(root))
		if ordinaryOnly {
			notes = ordinaryNotes(notes)
		}
		status = must1(noteindex.Inspect(root, notes))
		return nil
	})
	return root, notes, status, err
}
func indexDoctorIssues(root string, status noteindex.Status) []domain.VaultIssue {
	q, ev := shellQuote(root), append([]string{"index_status=" + status.Status}, status.Evidence...)
	switch status.Status {
	case "fresh":
		return nil
	case "missing", "stale":
		return []domain.VaultIssue{{Code: "index_" + status.Status, Severity: "warning", Path: status.Path, Message: "Local index " + status.Status, Evidence: ev, NextActions: acts("refresh", "pinax index refresh --vault "+q)}}
	case "unreadable":
		return []domain.VaultIssue{{Code: "index_unreadable", Severity: "error", Path: status.Path, Message: "Local index unreadable", Evidence: ev, NextActions: acts("repair", "pinax index repair --vault "+q+" --kind recreate --dry-run", "rebuild", "pinax index rebuild --vault "+q)}}
	default:
		return []domain.VaultIssue{{Code: "index_" + status.Status, Severity: "warning", Path: status.Path, Message: "Local index status needs review", Evidence: ev, NextActions: acts("doctor", "pinax index doctor --vault "+q)}}
	}
}
func indexIssueCodes(issues []domain.VaultIssue) string {
	seen := map[string]bool{}
	for _, i := range issues {
		if i.Code != "" {
			seen[i.Code] = true
		}
	}
	return strings.Join(slices.Sorted(maps.Keys(seen)), ",")
}
func (s *Service) IndexSummary(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runProj("index.summary", func() (domain.Projection, error) {
		root, notes, status := must3(inspectVaultIndex(req.VaultPath, false))
		action := recommendedIndexAction(root, status.Status)
		var actions []domain.Action
		if action.Command != "" {
			actions = []domain.Action{action}
		}
		p, _ := projWith("index.summary", indexSummaryText(status.Status), status, append([]string{status.Path}, status.Evidence...), actions, "path", status.Path, "index_status", status.Status, "schema_version", trimmedOr(status.SchemaVersion, noteindex.SchemaVersion), "notes", intFact(len(notes)), "writes", "false", "affected_workflows", "search,query,note_list,organize", "recommended_action", action.Command)
		partialIf(&p, status.Status != "fresh")
		return p, nil
	})
}
func (s *Service) IndexExplain(ctx context.Context, req VaultRequest) (domain.Projection, error) {
	p, err := s.IndexSummary(ctx, req)
	if err != nil {
		return errProj("index.explain", err)
	}
	p.Command, p.Summary, p.Facts["explains"] = "index.explain", "Local index explanation generated.", "index projection status"
	return p, nil
}
func (s *Service) IndexStatus(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runProj("index.status", func() (domain.Projection, error) {
		root, _, status := must3(inspectVaultIndex(req.VaultPath, true))
		var actions []domain.Action
		if status.Status != "fresh" {
			if a := recommendedIndexAction(root, status.Status); a.Command != "" {
				actions = []domain.Action{a}
			}
		}
		p, _ := projWith("index.status", "Local index status checked.", status, append([]string{status.Path}, status.Evidence...), actions, "path", status.Path, "index_status", status.Status, "schema_version", status.SchemaVersion)
		partialIf(&p, status.Status != "fresh")
		setIf(p.Facts, status.Notes > 0, "notes", intFact(status.Notes))
		return p, nil
	})
}
func indexSummaryText(status string) string {
	return trimmedOr(map[string]string{
		"fresh":      "Local index is available. Recommended next step: continue searching or querying.",
		"missing":    "Local index needs maintenance. Recommended next step: run low-cost refresh.",
		"stale":      "Local index needs maintenance. Recommended next step: run low-cost refresh.",
		"unreadable": "Local index cannot be read. Recommended next step: run doctor or repair dry-run first.",
	}[status], "Local index status summarized. See recommended next steps below.")
}
func recommendedIndexAction(root, status string) domain.Action {
	q := shellQuote(root)
	spec := map[string][2]string{"fresh": {"search", "pinax search <query> --vault " + q}, "missing": {"refresh", "pinax index refresh --vault " + q}, "stale": {"refresh", "pinax index refresh --vault " + q}, "unreadable": {"repair", "pinax index repair --vault " + q + " --kind recreate --dry-run"}}[status]
	return act(trimmedOr(spec[0], "doctor"), trimmedOr(spec[1], "pinax index doctor --vault "+q))
}
func refreshIndex(root string) error {
	notes, err := scanNotes(root)
	if err != nil {
		return err
	}
	_, err = noteindex.Rebuild(root, ordinaryNotes(notes))
	return err
}
func refreshNoteIndex(root string, note domain.Note) error {
	if _, err := os.Stat(filepath.Join(root, ".pinax", "index.sqlite")); err == nil {
		if isSystemIndexNote(note) || isSystemJournalNote(note) {
			return nil
		}
		if _, err := noteindex.UpdateNote(root, noteindex.NoteUpdate{Note: note}); err == nil {
			return nil
		}
	}
	return refreshIndex(root)
}
func (s *Service) AssetAdd(_ context.Context, req AssetRequest) (domain.Projection, error) {
	return runVault("asset.add", req.VaultPath, true, func(root string) (domain.Projection, error) {
		bailIf(strings.TrimSpace(req.Source) == "", "argument_required", "asset add requires a source file", "pinax asset add <file> --vault <vault>")
		opts := pinaxassets.AddOptions{Mode: pinaxassets.AddModeCopy}
		if req.Register {
			opts.Mode = pinaxassets.AddModeRegister
		}
		if ref := strings.TrimSpace(req.DrivebridgeRef); ref != "" {
			space, fileID, version := must3(ParseDrivebridgeRef(ref))
			pinnedSHA := trimmedOr(strings.ToLower(strings.TrimSpace(req.DrivebridgeSHA256)), fileSHA256OrEmpty(req.Source))
			bailIf(pinnedSHA == "", "drivebridge_sha_unavailable", "DriveBridge pin needs a content digest", "Pass --drivebridge-sha256 or use a readable local source so the pin can be content-bound")
			opts.Drivebridge = &domain.DrivebridgeAssetRef{URI: ref, FileID: fileID, Version: version, SHA256: pinnedSHA, Space: space}
		}
		asset := must1(pinaxassets.AddWithOptions(root, req.Source, opts))
		appendEventWarned(root, "asset.add", "success", map[string]string{"asset_path": asset.Path})
		p, _ := projWith("asset.add", "Asset added to vault.", map[string]any{"asset": asset}, []string{asset.Path, ".pinax/assets/manifest.json"}, acts("show", fmt.Sprintf("pinax asset show %s --vault %s --json", shellQuote(asset.Filename), shellQuote(root))))
		assetFacts(&p, asset)
		return p, nil
	})
}
func (s *Service) AssetList(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("asset.list", req.VaultPath, false, func(root string) (domain.Projection, error) {
		assets, status := must2(noteindex.ListAssets(root))
		engine, evidence := "index", []string{status.Path}
		if status.Status != "fresh" || len(assets) == 0 {
			assets, engine, evidence = must1(pinaxassets.Load(root)).Assets, "manifest", []string{".pinax/assets/manifest.json"}
		}
		p, _ := projWith("asset.list", "Asset list generated.", map[string]any{"assets": assets}, evidence, nil, "assets", intFact(len(assets)), "engine", engine, "index_status", status.Status)
		for i, a := range assets {
			px := fmt.Sprintf("asset.%d.", i+1)
			p.Facts[px+"path"], p.Facts[px+"media_type"] = a.Path, a.MediaType
		}
		return p, nil
	})
}
func findAssetWithFallback(root, ref string) (domain.Asset, noteindex.Status, string, []string, error) {
	if asset, status, err := noteindex.FindAsset(root, ref); err == nil {
		return asset, status, "index", []string{status.Path}, nil
	} else if asset, mErr := pinaxassets.Find(root, ref); mErr == nil {
		return asset, status, "manifest", []string{asset.Path, ".pinax/assets/manifest.json"}, nil
	} else {
		return domain.Asset{}, status, "", nil, cmdErr(domain.ErrorCodeAssetNotFound, "Asset not found", fmt.Sprintf("pinax asset list --vault %s --json", shellQuote(root)))
	}
}
func (s *Service) AssetShow(_ context.Context, req AssetRequest) (domain.Projection, error) {
	return runVault("asset.show", req.VaultPath, false, func(root string) (domain.Projection, error) {
		asset, status, engine, evidence, err := findAssetWithFallback(root, req.Ref)
		checkErr(err)
		if req.PathStyle != "" || req.IncludePaths {
			contextNotePath := must1(assetDisplayContextPath(root, req.ContextNote))
			display, err := pinaxassets.DisplayPath(pinaxassets.PathDisplayRequest{Root: root, AssetPath: asset.Path, ContextNotePath: contextNotePath, MediaType: asset.MediaType, Label: asset.Filename, Style: pinaxassets.PathDisplayStyle(req.PathStyle)})
			if err != nil {
				if ce, ok := err.(*domain.CommandError); ok && ce.Code == "path_context_required" {
					ce.Hint = fmt.Sprintf("pinax asset show %s --path-style %s --context-note <note> --vault %s --json", shellQuote(req.Ref), shellQuote(req.PathStyle), shellQuote(root))
				}
				checkErr(err)
			}
			asset.DisplayPath = display
		}
		p, _ := projWith("asset.show", "Asset details read.", map[string]any{"asset": asset}, evidence, nil, "engine", engine, "index_status", status.Status, "path_style", req.PathStyle, "display_path", asset.DisplayPath)
		assetFacts(&p, asset)
		return p, nil
	})
}
func (s *Service) AssetLink(_ context.Context, req AssetRequest) (domain.Projection, error) {
	return runVault("asset.link", req.VaultPath, false, func(root string) (domain.Projection, error) {
		asset, status, _, evidence, err := findAssetWithFallback(root, req.Ref)
		checkErr(err)
		noteRef := must1(mustNonEmpty(req.ContextNote, "note_ref_required", "asset link requires a target note", "Provide --note <note>"))
		note := must1(resolveNoteRef(must1(scanNotes(root)), noteRef))
		op := domain.PlanOperation{Kind: "asset_link", Path: note.Path, Target: asset.Path, Reason: "Adding a Markdown asset reference to the note body requires explicit apply", Status: "planned", Evidence: []string{asset.Path}}
		plan := domain.AssetOperationPlan{PlanID: assetOperationPlanID("link", asset.Path, note.Path), AssetID: asset.ID, Path: asset.Path, Operation: "link", Risk: "medium", RequiresSnapshot: true, Operations: []domain.PlanOperation{op}}
		p, _ := projWith("asset.link", "Asset link plan generated.", map[string]any{"plan": plan, "asset": asset, "note": note}, append(evidence, note.Path), acts("snapshot", fmt.Sprintf("pinax version snapshot --vault %s --json", shellQuote(root))), "writes", "false", "asset_path", asset.Path, "note_path", note.Path, "note_id", note.ID, "operations", "1", "requires_snapshot", "true", "index_status", status.Status)
		p.Status = "partial"
		return p, nil
	})
}
func applyAttachmentDisplayPaths(root, notePath, style string, attachments []domain.NoteAttachment) error {
	style = trimmedOr(style, string(pinaxassets.PathStyleVaultRelative))
	for i := range attachments {
		display, err := pinaxassets.DisplayPath(pinaxassets.PathDisplayRequest{Root: root, AssetPath: attachments[i].TargetPath, ContextNotePath: notePath, MediaType: attachments[i].MediaType, Style: pinaxassets.PathDisplayStyle(style)})
		if err != nil {
			return err
		}
		attachments[i].Path, attachments[i].DisplayPath = attachments[i].TargetPath, display
	}
	return nil
}
func assetDisplayContextPath(root, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", nil
	} else if notes, err := scanNotes(root); err != nil {
		return "", err
	} else {
		note, err := resolveNoteRef(notes, ref)
		return note.Path, err
	}
}
func (s *Service) AssetVerify(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("asset.verify", req.VaultPath, false, func(root string) (domain.Projection, error) {
		res := must1(pinaxassets.Verify(root))
		return projWith("asset.verify", "Asset verification completed.", res, []string{".pinax/assets/manifest.json"}, nil, "verified", intFact(res.Verified), "missing", intFact(res.Missing), "changed", intFact(res.Changed), "unmanaged", intFact(res.Unmanaged), "orphan", intFact(res.Orphan), "failed", intFact(res.Failed))
	})
}
func (s *Service) AssetBacklinks(_ context.Context, req AssetRequest) (domain.Projection, error) {
	return runProj("asset.backlinks", func() (domain.Projection, error) {
		_, asset, matched, status := s.mustAssetPlanInputs(req)
		return projWith("asset.backlinks", "Asset backlinks listed.", map[string]any{"asset": asset, "links": matched}, []string{status.Path, asset.Path}, nil, "asset_path", asset.Path, "linked_notes", intFact(len(uniqueAssetLinkSources(matched))), "links", intFact(len(matched)), "index_status", status.Status)
	})
}
func (s *Service) AssetOrphans(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("asset.orphans", req.VaultPath, false, func(root string) (domain.Projection, error) {
		assets, status := must2(noteindex.ListAssets(root))
		links, _ := must2(noteindex.ListAssetLinks(root))
		linked := map[string]bool{}
		for _, l := range links {
			if l.Status == "resolved" {
				linked[l.AssetPath] = true
			}
		}
		orphans, visible := make([]domain.Asset, 0), 0
		for _, a := range assets {
			if isPinaxAuxiliaryContentPath(a.Path) {
				continue
			}
			visible++
			appendIf(&orphans, !linked[a.Path], a)
		}
		return projWith("asset.orphans", "Orphan assets listed.", map[string]any{"assets": orphans}, []string{status.Path}, acts("repair_plan", fmt.Sprintf("pinax asset repair --plan --vault %s --json", shellQuote(root))), "assets", intFact(visible), "orphan", intFact(len(orphans)), "index_status", status.Status)
	})
}
func isPinaxAuxiliaryContentPath(path string) bool {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(path)))
	return clean == ".gitignore" || clean == vaultignore.PinaxIgnoreName
}
func (s *Service) AssetMissing(_ context.Context, req VaultRequest) (domain.Projection, error) {
	return runVault("asset.missing", req.VaultPath, false, func(root string) (domain.Projection, error) {
		links, status := must2(noteindex.ListAssetLinks(root))
		missing := make([]noteindex.AssetLinkRecord, 0)
		for _, l := range links {
			appendIf(&missing, l.Status == "missing", l)
		}
		return projWith("asset.missing", "Missing attachment references listed.", map[string]any{"links": missing}, []string{status.Path}, acts("repair_plan", fmt.Sprintf("pinax asset repair --plan --vault %s --json", shellQuote(root))), "missing", intFact(len(missing)), "index_status", status.Status)
	})
}
func (s *Service) AssetPreview(_ context.Context, req AssetRequest) (domain.Projection, error) {
	return runVault("asset.preview", req.VaultPath, false, func(root string) (domain.Projection, error) {
		asset, status, _, _, err := findAssetWithFallback(root, req.Ref)
		checkErr(err)
		mode, maxBytes := trimmedOr(req.PreviewAs, "markdown"), req.MaxPreviewBytes
		if maxBytes <= 0 {
			maxBytes = 8192
		}
		entry := pinaxassets.EmbeddedAssetPreview{Path: asset.Path, MediaType: asset.MediaType, RenderMode: mode, Status: "placeholder"}
		body := fmt.Sprintf("> [!asset] %s (%s, placeholder)\n> pinax asset show %s --vault <vault> --json", asset.Path, asset.MediaType, asset.Filename)
		if assetPreviewReadable(asset.Path, mode) {
			if b, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(asset.Path))); readErr != nil {
				entry.Status, entry.Warning = "missing", "attachment_missing"
			} else {
				if len(b) > maxBytes {
					body, entry.Truncated = string(b[:maxBytes]), true
				} else {
					body = string(b)
				}
				entry.Status, entry.ByteCount = "embedded", len(body)
			}
		}
		p, _ := projWith("asset.preview", "Asset preview generated.", map[string]any{"asset": asset, "body": body, "embedded_asset": entry}, []string{asset.Path}, nil, "preview_as", mode, "status", entry.Status, "bytes", intFact(entry.ByteCount), "truncated", boolFact(entry.Truncated), "index_status", status.Status)
		assetFacts(&p, asset)
		return p, nil
	})
}
func assetPreviewReadable(path, mode string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md":
		return mode == "markdown"
	case ".txt", ".text", ".log", ".csv", ".json", ".yaml", ".yml":
		return true
	}
	return false
}
func (s *Service) AssetRepairPlan(ctx context.Context, req VaultRequest) (domain.Projection, error) {
	return runProj("asset.repair", func() (domain.Projection, error) {
		missingP, orphanP := must1(s.AssetMissing(ctx, req)), must1(s.AssetOrphans(ctx, req))
		missingLinks, _ := missingP.Data.(map[string]any)["links"].([]noteindex.AssetLinkRecord)
		orphanAssets, _ := orphanP.Data.(map[string]any)["assets"].([]domain.Asset)
		ops := make([]domain.PlanOperation, 0, len(missingLinks)+len(orphanAssets))
		for _, l := range missingLinks {
			ops = append(ops, domain.PlanOperation{Kind: "asset_missing", Path: l.AssetPath, Target: l.SourcePath, Reason: "attachment reference target is missing"})
		}
		for _, a := range orphanAssets {
			ops = append(ops, domain.PlanOperation{Kind: "asset_orphan", Path: a.Path, Reason: "asset has no resolved note references"})
		}
		p, _ := projWith("asset.repair", "Asset repair plan generated.", map[string]any{"plan": map[string]any{"writes": false, "operations": ops}}, append(missingP.Evidence, orphanP.Evidence...), nil, "writes", "false", "missing", intFact(len(missingLinks)), "orphan", intFact(len(orphanAssets)), "operations", intFact(len(ops)))
		p.Status = "partial"
		return p, nil
	})
}
func (s *Service) AssetMovePlan(_ context.Context, req AssetRequest) (domain.Projection, error) {
	return runProj("asset.move", func() (domain.Projection, error) {
		root, asset, links, status := s.mustAssetPlanInputs(req)
		target := filepath.ToSlash(strings.TrimSpace(req.Target))
		bailIf(target == "", "asset_target_required", "Missing target asset path", "pinax asset move <asset> <target> --plan --vault <vault> --json")
		ops := []domain.PlanOperation{{Kind: "asset_move", Path: asset.Path, Target: target, Reason: "Moving an asset file requires a version snapshot and manual confirmation first", Status: "planned"}}
		for _, l := range links {
			ops = append(ops, domain.PlanOperation{Kind: "asset_reference_rewrite", Path: l.SourcePath, Target: target, Reason: "Asset references must be rewritten after moving the asset", Status: "planned", Evidence: assetLinkEvidence(l)})
		}
		plan := domain.AssetOperationPlan{PlanID: assetOperationPlanID("move", asset.Path, target), AssetID: asset.ID, Path: asset.Path, Operation: "move", Risk: assetPlanRisk(len(links)), RequiresSnapshot: true, Operations: ops}
		p, _ := projWith("asset.move", "Asset move plan generated.", map[string]any{"plan": plan, "asset": asset, "links": links}, []string{status.Path, asset.Path}, acts("snapshot", fmt.Sprintf("pinax version snapshot --vault %s --json", shellQuote(root)), "apply", fmt.Sprintf("pinax asset move %s %s --vault %s --yes --json", shellQuote(req.Ref), shellQuote(target), shellQuote(root))), "writes", "false", "asset_path", asset.Path, "target", target, "linked_notes", intFact(len(uniqueAssetLinkSources(links))), "links", intFact(len(links)), "requires_snapshot", "true", "risk", plan.Risk, "operations", intFact(len(ops)), "index_status", status.Status)
		p.Status = "partial"
		return p, nil
	})
}
func (s *Service) AssetRemovePlan(_ context.Context, req AssetRequest) (domain.Projection, error) {
	return runProj("asset.remove", func() (domain.Projection, error) {
		root, asset, links, status := s.mustAssetPlanInputs(req)
		linkedNotes := len(uniqueAssetLinkSources(links))
		shared, deleteAllowed := linkedNotes > 1, linkedNotes == 0
		ops := make([]domain.PlanOperation, 0, len(links)+1)
		if deleteAllowed {
			ops = append(ops, domain.PlanOperation{Kind: "asset_delete", Path: asset.Path, Reason: "No note references found; asset file can be deleted after confirmation", Status: "planned"})
		} else {
			for _, l := range links {
				ops = append(ops, domain.PlanOperation{Kind: "asset_reference_review", Path: l.SourcePath, Target: asset.Path, Reason: "Asset is referenced by notes; manually confirm unlink or keep before deleting", Status: "manual_review", Evidence: assetLinkEvidence(l)})
			}
		}
		plan := domain.AssetOperationPlan{PlanID: assetOperationPlanID("remove", asset.Path, ""), AssetID: asset.ID, Path: asset.Path, Operation: "remove", Risk: assetPlanRisk(len(links)), RequiresSnapshot: true, Operations: ops}
		p, _ := projWith("asset.remove", "Asset delete plan generated.", map[string]any{"plan": plan, "asset": asset, "links": links}, []string{status.Path, asset.Path}, acts("snapshot", fmt.Sprintf("pinax version snapshot --vault %s --json", shellQuote(root)), "apply", fmt.Sprintf("pinax asset remove %s --vault %s --yes --json", shellQuote(req.Ref), shellQuote(root))), "writes", "false", "asset_path", asset.Path, "linked_notes", intFact(linkedNotes), "links", intFact(len(links)), "shared", boolFact(shared), "delete_allowed", boolFact(deleteAllowed), "requires_snapshot", "true", "risk", plan.Risk, "operations", intFact(len(ops)), "index_status", status.Status)
		p.Status = "partial"
		return p, nil
	})
}
func (s *Service) mustAssetPlanInputs(req AssetRequest) (string, domain.Asset, []noteindex.AssetLinkRecord, noteindex.Status) {
	root := must1(cleanVaultPath(req.VaultPath))
	asset, status, err := noteindex.FindAsset(root, req.Ref)
	bailIf(err != nil, domain.ErrorCodeAssetNotFound, "Asset not found", fmt.Sprintf("pinax asset list --vault %s --json", shellQuote(root)))
	links, _ := must2(noteindex.ListAssetLinks(root))
	matched := make([]noteindex.AssetLinkRecord, 0)
	for _, l := range links {
		appendIf(&matched, l.AssetPath == asset.Path, l)
	}
	return root, asset, matched, status
}
func assetLinkEvidence(l noteindex.AssetLinkRecord) []string {
	ev := []string{"source=" + l.SourcePath, "raw=" + l.RawReference}
	appendIf(&ev, l.Line > 0, "line="+intFact(l.Line))
	return ev
}
func assetPlanRisk(n int) string { return pick(n > 1, "high", pick(n == 1, "medium", "low")) }
func assetOperationPlanID(op, path, target string) string {
	sum := sha256.Sum256([]byte(op + "\x00" + path + "\x00" + target))
	return "asset-plan-" + hex.EncodeToString(sum[:8])
}
func uniqueAssetLinkSources(links []noteindex.AssetLinkRecord) map[string]bool {
	sources := map[string]bool{}
	for _, l := range links {
		sources[l.SourcePath] = true
	}
	return sources
}
func assetFacts(p *domain.Projection, a pinaxassets.Asset) {
	p.Facts["asset_id"], p.Facts["asset_path"], p.Facts["filename"], p.Facts["media_type"], p.Facts["size"], p.Facts["sha256"], p.Facts["managed_status"] = a.ID, a.Path, a.Filename, a.MediaType, fmt.Sprint(a.Size), a.SHA256, a.ManagedStatus
}
func uniqueAttachmentRelWithPlacement(root string, note domain.Note, filename string, placement pinaxassets.AttachmentPlacementPolicy) (string, error) {
	return pinaxassets.PlaceAttachment(pinaxassets.AttachmentPlacementRequest{Root: root, NoteID: note.ID, NotePath: note.Path, Filename: filename, Policy: placement})
}
func registeredAttachmentRel(root, source string) (rel string, err error) {
	err = runErr(func() error {
		rel = filepath.ToSlash(must1(filepath.Rel(must1(filepath.Abs(root)), must1(filepath.Abs(source)))))
		bailIf(rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, ".pinax/"), "asset_outside_vault", "register mode only accepts files inside the vault", "Use a file inside the vault, or switch to --mode copy")
		_ = must1(safeJoin(root, rel))
		return nil
	})
	return rel, err
}
func normalizedAttachmentMode(mode string) string {
	return map[string]string{"": "copy", "copy": "copy", "move": "move", "register": "register"}[strings.TrimSpace(mode)]
}
func normalizedAttachmentPlacement(placement string) pinaxassets.AttachmentPlacementPolicy {
	return pinaxassets.AttachmentPlacementPolicy(trimmedOr(placement, string(pinaxassets.AttachmentPlacementPerNote)))
}
func markdownAttachmentReferenceWithEmbed(notePath, attachmentRel string, embed bool) string {
	rel, err := filepath.Rel(filepath.Dir(filepath.FromSlash(notePath)), filepath.FromSlash(attachmentRel))
	if err != nil {
		rel = filepath.FromSlash(attachmentRel)
	}
	prefix := pick(embed || attachmentMediaType(attachmentRel) == "image", "!", "")
	return fmt.Sprintf("%s[%s](%s)", prefix, filepath.Base(attachmentRel), filepath.ToSlash(rel))
}
func attachmentReference(notePath, attachmentRel, style string, embed bool) (string, string, error) {
	if style = strings.TrimSpace(style); style == "" || style == "auto" {
		style = "markdown"
	}
	switch style {
	case "markdown":
		return style, markdownAttachmentReferenceWithEmbed(notePath, attachmentRel, embed), nil
	case "wiki":
		if embed || attachmentMediaType(attachmentRel) == "image" {
			return style, fmt.Sprintf("![[%s]]", attachmentRel), nil
		}
		return style, fmt.Sprintf("[[%s]]", attachmentRel), nil
	default:
		return "", "", cmdErr("attachment_link_style_invalid", "Attachment link style is invalid", "Use --link-style markdown, wiki, or auto")
	}
}
func noteAttachmentsFromBody(root string, note domain.Note) []domain.NoteAttachment {
	links := pinaxassets.ExtractLinks(pinaxassets.LinkExtractionRequest{SourceNoteID: note.ID, SourcePath: note.Path, Body: note.Body})
	attachments := make([]domain.NoteAttachment, 0, len(links))
	for _, l := range links {
		_, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(l.AssetPath)))
		attachments = append(attachments, domain.NoteAttachment{NotePath: note.Path, ReferenceText: l.RawReference, Path: l.AssetPath, TargetPath: l.AssetPath, MediaType: attachmentMediaType(l.AssetPath), Exists: statErr == nil})
	}
	sort.Slice(attachments, func(i, j int) bool { return attachments[i].TargetPath < attachments[j].TargetPath })
	return attachments
}

var attachmentMediaTypes = map[string]string{
	".png": "image", ".jpg": "image", ".jpeg": "image", ".gif": "image", ".webp": "image", ".svg": "image",
	".pdf": "document", ".doc": "document", ".docx": "document", ".txt": "document",
	".mp3": "audio", ".wav": "audio", ".ogg": "audio",
	".mp4": "video", ".mov": "video", ".webm": "video",
}

func attachmentMediaType(path string) string {
	return trimmedOr(attachmentMediaTypes[strings.ToLower(filepath.Ext(path))], "file")
}
func countMissingAttachments(attachments []domain.NoteAttachment) int {
	return countIf(attachments, func(a domain.NoteAttachment) bool { return !a.Exists })
}

type BackendRequest struct{ VaultPath, Name string }

func withNamedBackend(cmd, vaultPath, name string, fn func(root string, profile domain.BackendProfile) (domain.Projection, error)) (domain.Projection, error) {
	return runProj(cmd, func() (domain.Projection, error) {
		root, profile := must2(loadNamedBackend(vaultPath, name))
		return fn(root, profile)
	})
}
func (s *Service) BackendShow(_ context.Context, req BackendRequest) (domain.Projection, error) {
	return withNamedBackend("backend.show", req.VaultPath, req.Name, func(_ string, profile domain.BackendProfile) (domain.Projection, error) {
		p, _ := okProj("backend.show", "Backend status read.", map[string]any{"profile": profile}, "name", profile.Name, "kind", string(profile.Kind))
		p.Facts["capabilities"] = strings.Join(profile.Capabilities, ",")
		return p, nil
	})
}
func (s *Service) BackendDoctor(_ context.Context, req BackendRequest) (domain.Projection, error) {
	return withNamedBackend("backend.doctor", req.VaultPath, req.Name, func(_ string, profile domain.BackendProfile) (domain.Projection, error) {
		issues := make([]domain.Issue, 0)
		switch profile.Kind {
		case domain.BackendS3:
			appendIf(&issues, profile.Bucket == "", domain.Issue{Code: "missing_bucket", Path: ".pinax/backends.json", Message: "S3 backend is missing bucket"})
			appendIf(&issues, profile.Region == "", domain.Issue{Code: "missing_region", Path: ".pinax/backends.json", Message: "S3 backend is missing region"})
		case domain.BackendRclone, domain.BackendOneDrive:
			appendIf(&issues, profile.Remote == "", domain.Issue{Code: "missing_remote", Path: ".pinax/backends.json", Message: string(profile.Kind) + " backend is missing remote"})
		}
		p, _ := okProj("backend.doctor", "Backend diagnostics completed.", map[string]any{"profile": profile, "issues": issues}, "name", profile.Name, "kind", string(profile.Kind), "issues", intFact(len(issues)), "network_checked", "false")
		partialIf(&p, len(issues) > 0)
		return p, nil
	})
}
func (s *Service) BackendCapabilities(_ context.Context, req BackendRequest) (domain.Projection, error) {
	return withNamedBackend("backend.capabilities", req.VaultPath, req.Name, func(_ string, profile domain.BackendProfile) (domain.Projection, error) {
		caps := make([]domain.BackendCapability, len(profile.Capabilities))
		for i, c := range profile.Capabilities {
			caps[i] = domain.BackendCapability{Name: c, Supported: true}
		}
		return okProj("backend.capabilities", "Backend capabilities listed.", map[string]any{"profile": profile, "capabilities": caps}, "name", profile.Name, "kind", string(profile.Kind), "capabilities", intFact(len(caps)))
	})
}
func loadNamedBackend(vaultPath, name string) (string, domain.BackendProfile, error) {
	if root, err := cleanVaultPath(vaultPath); err != nil {
		return "", domain.BackendProfile{}, err
	} else if reg, err := loadBackendRegistry(root); err != nil {
		return "", domain.BackendProfile{}, err
	} else {
		profile, err := findBackendProfile(reg, name)
		return root, profile, err
	}
}
func backendCapabilities(kind domain.BackendKind) []string {
	if caps := map[domain.BackendKind][]string{domain.BackendLocal: {"list", "status", "doctor"}, domain.BackendS3: {"list", "status", "doctor", "diff", "push", "pull", "dry_run"}, domain.BackendRclone: {"list", "status", "doctor", "diff", "push", "pull", "delete", "dry_run"}, domain.BackendOneDrive: {"list", "status", "doctor", "diff", "push", "pull", "delete", "dry_run"}}[kind]; caps != nil {
		return caps
	}
	return []string{"list", "status"}
}
func findBackendProfile(reg domain.BackendRegistry, name string) (domain.BackendProfile, error) {
	if idx := slices.IndexFunc(reg.Backends, func(b domain.BackendProfile) bool { return b.Name == strings.TrimSpace(name) }); idx >= 0 {
		return reg.Backends[idx], nil
	}
	return domain.BackendProfile{}, cmdErr("backend_not_found", "Backend not found", "Run pinax backend show to inspect configured backends")
}
func loadBackendRegistry(root string) (domain.BackendRegistry, error) {
	fallback := domain.BackendRegistry{SchemaVersion: "pinax.backends.v1", Backends: []domain.BackendProfile{}}
	reg, ok, err := readJSONFileOptional(filepath.Join(root, ".pinax", "backends.json"), fallback)
	if err != nil {
		return fallback, err
	} else if !ok {
		return legacyStorageProjection(root, fallback), nil
	}
	reg.SchemaVersion = trimmedOr(reg.SchemaVersion, "pinax.backends.v1")
	if reg.Backends == nil {
		reg.Backends = []domain.BackendProfile{}
	}
	return reg, nil
}
func legacyStorageProjection(root string, reg domain.BackendRegistry) domain.BackendRegistry {
	if _, err := os.Stat(filepath.Join(root, ".pinax", "storage.json")); errors.Is(err, os.ErrNotExist) {
		return reg
	}
	profile, err := loadStorageProfile(root)
	if err != nil {
		return reg
	}
	now := time.Now().UTC().Format(time.RFC3339)
	switch profile.Backend {
	case "local":
		reg.Backends, reg.DefaultBackend = append(reg.Backends, domain.BackendProfile{Name: "local", Kind: domain.BackendLocal, Root: root, CredentialSource: "none", Capabilities: backendCapabilities(domain.BackendLocal), CreatedAt: now, UpdatedAt: now}), "local"
	case "s3":
		reg.Backends, reg.DefaultBackend = append(reg.Backends, domain.BackendProfile{Name: "default-s3", Kind: domain.BackendS3, Bucket: profile.S3.Bucket, Region: profile.S3.Region, Prefix: profile.S3.Prefix, Endpoint: profile.S3.Endpoint, Profile: profile.S3.Profile, CredentialSource: "aws_profile", Capabilities: backendCapabilities(domain.BackendS3), CreatedAt: now, UpdatedAt: now}), "default-s3"
	}
	return reg
}
