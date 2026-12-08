package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/markdownnote"
)

const editorRecoveryBase = ".pinax/editor-recovery"

func editorRecoveryPath(id string) string {
	return filepath.Join(editorRecoveryBase, strings.TrimPrefix(collaborationRevision(id), "sha256:"))
}

// A failed no-replace restoration keeps the displaced source under the
// original operation's private recovery directory for owner inspection.
type editorPublishRecovery struct{ conflict *WriterRevisionConflict }

func (*editorPublishRecovery) Error() string { return "Editor replacement requires owner recovery" }

func editorLiveRevision(root *os.Root, name string, p WriterEditorEditProposal) (string, error) {
	current, err := readWriterEditorCandidate(root, name)
	if err != nil {
		return "", err
	}
	meta, _, diagnostics := markdownnote.ParseFrontmatter(current)
	_, trustErr := domain.ParseTrustSignals(current)
	if len(current) > CollaborationMaxBodyBytes || len(diagnostics) != 0 || meta["note_id"] != p.ObjectID || !isPinaxNoteFrontmatter(meta) ||
		!ordinaryEditorNote(domain.Note{Path: p.Path, Kind: meta["kind"]}) || trustErr != nil {
		return "", collaborationError("source_changed", "The original editor target changed")
	}
	return collaborationRevision(string(current)), nil
}

func syncEditorDirectory(root *os.Root, path string) error {
	// Windows does not permit FlushFileBuffers on our directory handle.
	// The staged file is synced independently on every platform.
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := root.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) && !errors.Is(err, syscall.EBADF) {
		return err
	}
	return nil
}

// Publish does not overwrite a path recreated by another process. It moves
// the current inode into private recovery, verifies the displaced revision,
// then publishes a fully synced replacement with a no-replace hard link.
// A crash can leave the visible path vacant, with bytes retained in recovery.
// The optional boundary callback lets tests inject otherwise timing-dependent
// external edits without exposing a production hook on the service.
func publishEditorReplacement(ctx context.Context, rootPath string, p WriterEditorEditProposal, updated string, boundary func(displaced bool)) (cleanup func(committed bool), err error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, collaborationError("writer_unavailable", "Editor source root could not be opened")
	}
	defer func() {
		if cleanup == nil {
			_ = root.Close()
		}
	}()
	before, err := writerEditorSafeFile(root, p.Path)
	if err != nil {
		return nil, err
	}
	if err := collaborationSafePath(rootPath, editorRecoveryBase); err != nil {
		return nil, err
	}
	if err := root.MkdirAll(editorRecoveryBase, 0o700); err != nil {
		return nil, collaborationError("writer_unavailable", "The editor recovery directory could not be opened")
	}
	recovery := editorRecoveryPath(p.IdempotencyKey)
	if err := root.Mkdir(recovery, 0o700); err != nil {
		return nil, &editorPublishRecovery{}
	}
	retain := false
	defer func() {
		if !retain {
			_ = root.RemoveAll(recovery)
		}
	}()
	staged := filepath.Join(recovery, "staged")
	previous := filepath.Join(recovery, "previous")
	probe := filepath.Join(recovery, "link-probe")
	stage, err := root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, before.Mode().Perm())
	if err != nil {
		return nil, collaborationError("writer_unavailable", "The editor could not stage the replacement")
	}
	_, writeErr := stage.WriteString(updated)
	if err := errors.Join(writeErr, stage.Chmod(before.Mode().Perm()), stage.Sync(), stage.Close()); err != nil {
		return nil, collaborationError("writer_unavailable", "The editor could not stage the replacement")
	}
	// Verify the filesystem supports a link between the target and the private
	// recovery directory before moving the live file.
	if err := root.Link(p.Path, probe); err != nil {
		return nil, collaborationError("writer_unavailable", "The editor requires recoverable no-replace filesystem operations")
	}
	if err := root.Remove(probe); err != nil {
		return nil, collaborationError("writer_unavailable", "The editor could not remove its link probe")
	}
	for _, dir := range []string{recovery, editorRecoveryBase, ".pinax"} {
		if err := syncEditorDirectory(root, dir); err != nil {
			return nil, collaborationError("writer_unavailable", "The editor could not durably stage the replacement")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if current, err := editorLiveRevision(root, p.Path, p); err != nil {
		return nil, err
	} else if current != p.ExpectedRevision {
		return nil, writerRevisionConflict(current)
	}
	if boundary != nil {
		boundary(false)
	}
	if err := root.Rename(p.Path, previous); err != nil {
		return nil, collaborationError("source_changed", "The editor could not secure the previous source")
	}
	targetDir := filepath.Dir(p.Path)
	// Restore only to a vacant path. If another writer now owns that path,
	// keep the displaced source available under the original operation.
	restore := func(cause error) error {
		if err := root.Link(previous, p.Path); err == nil {
			if err := syncEditorDirectory(root, targetDir); err == nil {
				return cause
			}
		}
		retain = true
		if current, err := editorLiveRevision(root, p.Path, p); err == nil {
			return &editorPublishRecovery{conflict: writerRevisionConflict(current)}
		}
		return &editorPublishRecovery{}
	}
	if err := errors.Join(syncEditorDirectory(root, recovery), syncEditorDirectory(root, targetDir)); err != nil {
		return nil, restore(collaborationError("writer_unavailable", "The editor could not durably retain the previous source"))
	}
	if boundary != nil {
		boundary(true)
	}
	// Recovery paths are private and owner-generated. Read by its retained
	// directory handle so the ordinary visible-path guard still applies.
	private, err := root.OpenRoot(recovery)
	if err != nil {
		retain = true
		return nil, &editorPublishRecovery{}
	}
	defer func() { _ = private.Close() }()
	current, err := editorLiveRevision(private, "previous", p)
	if err != nil {
		return nil, restore(err)
	}
	if current != p.ExpectedRevision {
		return nil, restore(writerRevisionConflict(current))
	}
	if err := ctx.Err(); err != nil {
		return nil, restore(err)
	}
	if err := root.Link(staged, p.Path); err != nil {
		return nil, restore(collaborationError("source_changed", "The editor destination changed before publishing"))
	}
	if err := syncEditorDirectory(root, targetDir); err != nil {
		retain = true
		return nil, &editorPublishRecovery{}
	}
	// A process holding the previous inode may have edited it during publish.
	// Retain its bytes and require reconciliation instead of claiming success.
	if current, err := editorLiveRevision(private, "previous", p); err != nil || current != p.ExpectedRevision {
		retain = true
		if live, liveErr := editorLiveRevision(root, p.Path, p); liveErr == nil {
			return nil, &editorPublishRecovery{conflict: writerRevisionConflict(live)}
		}
		return nil, &editorPublishRecovery{}
	}
	retain = true
	return func(committed bool) {
		defer func() { _ = root.Close() }()
		if !committed {
			return
		}
		// Retain even after a successful receipt if a process holding the
		// displaced inode changed it while the record/index gate was running.
		private, err := root.OpenRoot(recovery)
		if err != nil {
			return
		}
		current, err := editorLiveRevision(private, "previous", p)
		_ = private.Close()
		if err == nil && current == p.ExpectedRevision {
			_ = root.RemoveAll(recovery)
			_ = syncEditorDirectory(root, editorRecoveryBase)
		}
	}, nil
}
