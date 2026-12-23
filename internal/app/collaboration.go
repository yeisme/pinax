package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/yeisme/pinax/internal/app/syncdaemon"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/operation"
)

const CollaborationMaxBodyBytes = 64 << 10

type CollaborationSearchResult struct {
	Query       string               `json:"query"`
	Notes       []domain.NoteDisplay `json:"notes"`
	Offset      int                  `json:"offset"`
	Limit       int                  `json:"limit"`
	Total       int                  `json:"total"`
	HasMore     bool                 `json:"has_more"`
	Truncated   bool                 `json:"truncated"`
	IndexStatus string               `json:"index_status"`
}
type CollaborationPolicy struct{ AllowBody, AllowWrite bool }
type CollaborationChange struct {
	OperationID      string   `json:"operation_id"`
	Action           string   `json:"action"`
	NoteRef          string   `json:"note_ref,omitempty"`
	ExpectedRevision string   `json:"expected_revision,omitempty"`
	Title            string   `json:"title,omitempty"`
	Body             string   `json:"body,omitempty"`
	Dir              string   `json:"dir,omitempty"`
	TargetPath       string   `json:"target_path,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	TagOperation     string   `json:"tag_operation,omitempty"`
	Status           string   `json:"status,omitempty"`
}
type CollaborationPreview struct {
	Change CollaborationChange `json:"change"`
	Digest string              `json:"preview_digest"`
	Path   string              `json:"path"`
	Before string              `json:"before"`
	After  string              `json:"after"`
	State  string              `json:"state"`
}

func (s *Service) CollaborationSearch(ctx context.Context, root, query string, offset, limit int) (v CollaborationSearchResult, err error) {
	err = runErr(func() error {
		root = must1(cleanVaultPath(root))
		if limit < 1 || limit > 20 || offset < 0 || offset > 980 {
			return collaborationError("page_invalid", "Use a limit of 1-20 and an offset of 0-980")
		}
		res := must1(s.SearchNotes(ctx, SearchRequest{VaultPath: root, Query: query, Limit: offset + limit + 1, Engine: "scan"}))
		v = CollaborationSearchResult{Query: query, Notes: []domain.NoteDisplay{}, Offset: offset, Limit: limit, Total: res.Total, IndexStatus: res.IndexStatus}
		for i := offset; i < len(res.Notes) && i < offset+limit; i++ {
			checkErr(collaborationSafePath(root, res.Notes[i].Path))
			v.Notes = append(v.Notes, buildNoteDisplay(res.Notes[i], domain.NoteDisplayCard, domain.NoteExposureAgent))
		}
		v.HasMore, v.Truncated = len(res.Notes) > offset+limit && offset+limit < 1000, res.Total > offset+len(v.Notes)
		return nil
	})
	return v, err
}
func collaborationError(code, message string) error {
	return &domain.CommandError{Code: code, Message: message}
}
func collaborationRevision(content string) string {
	h := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(h[:])
}
func collaborationSafePath(root, rel string) error {
	if _, err := safeJoin(root, rel); err != nil {
		return err
	}
	p := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		p = filepath.Join(p, part)
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return collaborationError("path_unavailable", "Note path is unavailable")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return collaborationError("unsafe_path", "Collaboration cannot follow a symlink inside the vault")
		}
	}
	return nil
}
func collaborationDigest(root string, change CollaborationChange) string {
	raw, _ := json.Marshal(change)
	return collaborationRevision(root + "\x00" + string(raw))
}
func validateCollaborationChange(c CollaborationChange) error {
	if c.Status != "" && (c.Action != "create" || (c.Status != "draft" && c.Status != "inbox")) {
		return collaborationError("change_invalid", "Creation status must be inbox or draft")
	}
	if len(c.Body) > CollaborationMaxBodyBytes || !utf8.ValidString(c.Body) || strings.ContainsRune(c.Body, 0) {
		return collaborationError("body_invalid", "Body must be valid UTF-8 text of at most 64 KiB")
	}
	if len(c.Title) > 512 || strings.ContainsAny(c.Title, "\r\n\x00") {
		return collaborationError("title_invalid", "Title must be a single line of at most 512 bytes")
	}
	if len(c.NoteRef) > 512 || len(c.Dir) > 512 || len(c.Tags) > 32 {
		return collaborationError("change_invalid", "Change exceeds the supported limits")
	}
	if _, err := normalizeTagsForWrite(c.Tags); err != nil {
		return err
	}
	switch c.Action {
	case "create":
		if strings.TrimSpace(c.Title) == "" || c.NoteRef != "" || c.ExpectedRevision != "" || c.TagOperation != "" {
			return collaborationError("change_invalid", "Create requires a title and no existing note reference")
		}
	case "append", "replace", "tags", "archive":
		if c.NoteRef == "" || c.Title != "" || c.Dir != "" || c.TargetPath != "" {
			return collaborationError("change_invalid", "Existing-note changes require a note reference and cannot change its path or title")
		}
		if c.Action == "tags" {
			if c.TagOperation != "add" && c.TagOperation != "remove" && c.TagOperation != "set" {
				return collaborationError("change_invalid", "Tag operation must be add, remove, or set")
			}
		} else if len(c.Tags) > 0 || c.TagOperation != "" {
			return collaborationError("change_invalid", "Tags are only accepted by the tags action")
		}
		if (c.Action == "tags" || c.Action == "archive") && c.Body != "" {
			return collaborationError("change_invalid", "This action cannot change the body")
		}
	default:
		return collaborationError("action_unsupported", "Action must be create, append, replace, tags, or archive")
	}
	return nil
}
func (s *Service) CollaborationRead(ctx context.Context, root, ref, intent string, policy CollaborationPolicy) (note domain.Note, rev string, err error) {
	err = runErr(func() error {
		if !policy.AllowBody {
			return collaborationError("body_disabled", "The owner has not enabled note body access")
		}
		if intent != "read" && intent != "summarize" && intent != "edit" {
			return collaborationError("intent_required", "Specify read, summarize, or edit for this note; this is a caller assertion, not proof of user approval")
		}
		root = must1(cleanVaultPath(root))
		var content string
		_, note, _, content, _, err = s.loadMutableNoteForWrite(ctx, root, ref)
		checkErr(err)
		checkErr(collaborationSafePath(root, note.Path))
		if len(content) > CollaborationMaxBodyBytes {
			return collaborationError("body_too_large", "Note exceeds the 64 KiB interactive limit; use a local owner workflow")
		}
		_, note.Body = splitFrontmatter(content)
		rev = collaborationRevision(content)
		return nil
	})
	return note, rev, err
}
func (s *Service) CollaborationPreview(ctx context.Context, root string, change CollaborationChange, policy CollaborationPolicy) (p CollaborationPreview, err error) {
	err = runErr(func() error {
		if !policy.AllowBody || !policy.AllowWrite {
			return collaborationError("write_disabled", "The owner must enable note body and write access")
		}
		root = must1(cleanVaultPath(root))
		checkErr(validateCollaborationChange(change))
		if change.OperationID == "" {
			var id [16]byte
			must1(rand.Read(id[:]))
			change.OperationID = "collab-" + hex.EncodeToString(id[:])
		}
		p = CollaborationPreview{Change: change, State: "preview", After: change.Body}
		if change.Action == "create" {
			change.Dir = trimmedOr(change.Dir, "index")
			plan := must1(s.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: change.Title, Body: change.Body, Dir: change.Dir, Tags: change.Tags, DryRun: true}))
			p.Path = plan.Facts["path"]
			checkErr(collaborationSafePath(root, p.Path))
			if change.TargetPath != "" && change.TargetPath != p.Path {
				return collaborationError("revision_conflict", "The proposed destination changed; prepare a new preview")
			}
			change.TargetPath = p.Path
			data, _ := plan.Data.(map[string]any)
			body, _ := data["body_preview"].(string)
			p.After = "\n" + body + "\n"
		} else {
			note, rev := must2(s.CollaborationRead(ctx, root, change.NoteRef, "edit", policy))
			if change.ExpectedRevision != "" && change.ExpectedRevision != rev {
				return collaborationError("revision_conflict", "Note changed; read it again and prepare a new preview")
			}
			change.NoteRef, change.ExpectedRevision = note.Path, rev
			p.Path, p.Before = note.Path, note.Body
			switch change.Action {
			case "append":
				p.After = note.Body + change.Body
			case "tags":
				p.Before = strings.Join(note.Tags, ", ")
				tags, _ := normalizeTagsForWrite(change.Tags)
				if change.TagOperation == "add" {
					tags = mergeTags(note.Tags, tags)
				} else if change.TagOperation == "remove" {
					tags = removeTags(note.Tags, tags)
				}
				p.After = strings.Join(tags, ", ")
				_, _, _, src, _, lErr := s.loadMutableNoteForWrite(ctx, root, change.NoteRef)
				checkErr(lErr)
				if collaborationRevision(src) != rev {
					return collaborationError("revision_conflict", "Note changed while preparing tag metadata")
				}
				must1(patchTagMetadata(src, formatTags(tags), "2000-01-01T00:00:00Z"))
			case "archive":
				p.Before, p.After = note.Status, "archived"
			}
			if len(p.After) > CollaborationMaxBodyBytes {
				return collaborationError("body_too_large", "Result exceeds the 64 KiB interactive limit")
			}
		}
		p.Change, p.Digest = change, collaborationDigest(root, change)
		return operation.ValidateCreateRequest(collaborationOperation(root, change, p.Digest))
	})
	return p, err
}
func collaborationOperation(root string, c CollaborationChange, digest string) operation.CreateRequest {
	return operation.CreateRequest{
		OperationID: c.OperationID, IdempotencyKey: c.OperationID, CapabilityID: "note.collaboration",
		BindingID: "mcp.note.collaboration", PrincipalDigest: operation.IdentityDigest("pinax-owner", "local"),
		ScopeDigest: operation.IdentityDigest("pinax-vault", root), RequestDigest: digest, RevisionBefore: c.ExpectedRevision,
	}
}
func (s *Service) CollaborationApply(ctx context.Context, root string, change CollaborationChange, digest, authorization string, policy CollaborationPolicy) (operation.View, error) {
	return s.collaborationApplyGuarded(ctx, root, change, digest, authorization, policy, collaborationOperation(root, change, digest), nil)
}
func (s *Service) collaborationApplyWithRequest(ctx context.Context, root string, change CollaborationChange, digest, authorization string, policy CollaborationPolicy, request operation.CreateRequest) (operation.View, error) {
	return s.collaborationApplyGuarded(ctx, root, change, digest, authorization, policy, request, nil)
}
func (s *Service) collaborationApplyGuarded(ctx context.Context, root string, change CollaborationChange, digest, authorization string, policy CollaborationPolicy, request operation.CreateRequest, guard func() error) (v operation.View, err error) {
	err = runErr(func() error {
		if !policy.AllowBody || !policy.AllowWrite {
			return collaborationError("write_disabled", "The owner has not enabled note writes")
		}
		if authorization != "explicit_instruction" && authorization != "reviewed_proposal" {
			return collaborationError("authorization_required", "State the caller-asserted explicit instruction or reviewed proposal; host approval still applies")
		}
		root = must1(cleanVaultPath(root))
		checkErr(validateCollaborationChange(change))
		if digest == "" || digest != collaborationDigest(root, change) {
			return collaborationError("preview_mismatch", "Apply must use the unchanged preview, operation ID, and digest")
		}
		checkErr(operation.ValidateCreateRequest(request))
		for _, rel := range []string{".pinax/api/operations.sqlite", ".pinax/sync/operation.lock", ".pinax/records", ".pinax/version/snapshots", ".pinax/version/objects", ".pinax/index.sqlite"} {
			checkErr(collaborationSafePath(root, rel))
		}
		lock := must1(syncdaemon.AcquireOperationLock(root, "note.collaboration"))
		defer lock.Release()
		store := must1(operation.Open(root))
		defer func() { _ = store.Close() }()
		v, err = s.collaborationApplyStored(ctx, root, change, digest, authorization, policy, request, guard, store)
		return err
	})
	return v, err
}
func (s *Service) collaborationApplyStored(ctx context.Context, root string, change CollaborationChange, digest, authorization string, policy CollaborationPolicy, request operation.CreateRequest, guard func() error, store *operation.Store) (v operation.View, err error) {
	err = runErr(func() error {
		if replay, found := must2(store.FindReplay(ctx, request)); found {
			v = operation.ViewFromRow(replay.Operation)
			return nil
		}
		if guard != nil {
			checkErr(guard())
		}
		p := must1(s.CollaborationPreview(ctx, root, change, policy))
		if p.Digest != digest {
			return collaborationError("preview_mismatch", "Prepare a canonical preview before applying")
		}
		if created := must1(store.CreateAccepted(ctx, request)); created.Replay {
			v = operation.ViewFromRow(created.Operation)
			return nil
		}
		must1(store.StartApplying(ctx, change.OperationID))
		outcome := operation.Outcome{}
		fail := func(e error) error {
			v, err = s.collaborationFailed(store, change.OperationID, outcome, e)
			return err
		}
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		if change.Action != "create" {
			snap, sErr := s.VersionSnapshot(ctx, SnapshotRequest{VaultPath: root, Message: "Before collaboration " + change.OperationID})
			if sErr != nil {
				return fail(sErr)
			}
			outcome.ReceiptRef = "snapshot:" + snap.Facts["snapshot_id"]
		}
		outcome.ResourceRef = "pinax://note/" + url.PathEscape(p.Path)
		outcome.Result, _ = json.Marshal(map[string]string{"path": p.Path})
		if cErr := store.CheckpointApplying(ctx, change.OperationID, outcome); cErr != nil {
			return fail(cErr)
		}
		isDaily := request.CapabilityID == writerDailyEditCapability
		var beforeWrite func(domain.Note, string) error
		if isDaily {
			beforeWrite = func(note domain.Note, updated string) error {
				proof := dailyEditResult{NoteID: note.ID, Path: note.Path, ContentDigest: collaborationRevision(updated), RecordDigest: hashString(note.Title + "\x00" + p.After)}
				outcome.Result, _ = json.Marshal(proof)
				outcome.ResourceRef = "pinax://note/" + note.ID
				return store.CheckpointApplying(ctx, change.OperationID, outcome)
			}
		}
		proj, aErr := s.applyCollaborationChangeGuarded(ctx, root, p, guard, beforeWrite)
		if aErr != nil {
			return fail(aErr)
		}
		path := proj.Facts["path"]
		_, rev, rErr := s.CollaborationRead(ctx, root, path, "read", policy)
		if rErr != nil {
			return fail(rErr)
		}
		if isDaily {
			var proof dailyEditResult
			if json.Unmarshal(outcome.Result, &proof) != nil || rev != proof.ContentDigest {
				return fail(collaborationError("revision_conflict", "Daily source changed after replacement"))
			}
		} else {
			outcome.ResourceRef = "pinax://note/" + url.PathEscape(path)
			outcome.Result, _ = json.Marshal(map[string]string{"path": path, "note_id": proj.Facts["note_id"], "authorization_source": "caller_assertion", "authorization": authorization, "index_status": proj.Facts["index_status"]})
		}
		outcome.RevisionAfter = rev
		outcome.Receipt, _ = json.Marshal(map[string]string{"operation_id": change.OperationID, "snapshot": outcome.ReceiptRef, "record_event_id": proj.Facts["record_event_id"]})
		row, cErr := store.CompleteSucceeded(ctx, change.OperationID, outcome)
		if cErr != nil {
			return fail(cErr)
		}
		v = operation.ViewFromRow(row)
		return nil
	})
	return v, err
}
func (s *Service) collaborationFailed(store *operation.Store, id string, outcome operation.Outcome, _ error) (operation.View, error) {
	outcome.ErrorCode, outcome.ErrorMessage = "outcome_unknown", "Inspect the original operation and recovery snapshot before any retry"
	row, err := store.RequireReconcile(context.Background(), id, outcome)
	if err != nil {
		return operation.View{OperationID: id, Status: operation.StatusReconcileRequired, ReconcileRequired: true}, collaborationError("outcome_unknown", "Write outcome is unknown; query the original operation ID")
	}
	return operation.ViewFromRow(row), nil
}
func (s *Service) applyCollaborationChangeGuarded(ctx context.Context, root string, p CollaborationPreview, guard func() error, beforeWrite func(domain.Note, string) error) (proj domain.Projection, err error) {
	err = runErr(func() error {
		c := p.Change
		if c.Action == "create" {
			proj = must1(s.CreateNote(ctx, CreateNoteRequest{VaultPath: root, Title: c.Title, Body: c.Body, Tags: c.Tags, Dir: c.Dir, Status: c.Status, PlannedPath: p.Path, RecordIdempotencyKey: c.OperationID}))
			return nil
		}
		_, note, path, content, _, lErr := s.loadMutableNoteForWrite(ctx, root, c.NoteRef)
		checkErr(lErr)
		if collaborationRevision(content) != c.ExpectedRevision {
			return collaborationError("revision_conflict", "Note changed before save; do not overwrite it")
		}
		checkErr(collaborationSafePath(root, note.Path))
		switch c.Action {
		case "tags":
			if guard != nil {
				checkErr(guard())
			}
			proj = must1(s.TagNote(ctx, NoteTagRequest{VaultPath: root, NoteRef: c.NoteRef, Operation: c.TagOperation, Tags: c.Tags, ExpectedRevision: c.ExpectedRevision}))
			return nil
		case "archive":
			proj = must1(s.ArchiveNote(ctx, NoteMutationRequest{VaultPath: root, NoteRef: c.NoteRef, ExpectedRevision: c.ExpectedRevision}))
			return nil
		}
		_, oldBody := splitFrontmatter(content)
		updated, _ := patchFrontmatterFields(strings.TrimSuffix(content, oldBody)+p.After, map[string]string{"updated_at": s.currentTimeUTC().Format("2006-01-02T15:04:05Z07:00")})
		info, current := must1(os.Stat(path)), must1(os.ReadFile(path))
		if collaborationRevision(string(current)) != c.ExpectedRevision {
			return collaborationError("revision_conflict", "Note changed before replacement")
		}
		if guard != nil {
			if len(updated) > CollaborationMaxBodyBytes {
				return collaborationError("body_too_large", "Daily source exceeds the interactive budget")
			}
			checkErr(guard())
		}
		if beforeWrite != nil {
			checkErr(beforeWrite(note, updated))
		}
		checkErr(atomicWriteFile(path, []byte(updated), info.Mode().Perm()))
		note.Body = p.After
		event := must1(appendNoteRecordEvent(ctx, root, domain.RecordEventNoteMetadataUpdated, c.OperationID, note, ""))
		proj, _ = okProj("note.collaboration", "Note saved.", nil, "path", note.Path, "note_id", note.ID)
		applyRecordEventFacts(&proj, event)
		if refreshIndex(root) != nil {
			proj.Facts["index_status"] = "stale"
		}
		return nil
	})
	return proj, err
}
func (s *Service) CollaborationStatus(ctx context.Context, root, id string) (v operation.View, err error) {
	err = runErr(func() error {
		root = must1(cleanVaultPath(root))
		row := must1(loadOperation(ctx, OperationRequest{VaultPath: root, OperationID: id, Access: OperationAccess{OwnerLocal: true}}))
		if row.CapabilityID != "note.collaboration" {
			return collaborationError("operation_not_found", "Collaboration operation was not found")
		}
		v = operation.ViewFromRow(row)
		return nil
	})
	return v, err
}
func (s *Service) CollaborationVersion(ctx context.Context, root, id string, policy CollaborationPolicy) (note domain.Note, rev string, err error) {
	err = runErr(func() error {
		if !policy.AllowBody {
			return collaborationError("body_disabled", "The owner has not enabled note body access")
		}
		view := must1(s.CollaborationStatus(ctx, root, id))
		if !strings.HasPrefix(view.ReceiptRef, "snapshot:") {
			return collaborationError("snapshot_unavailable", "This operation has no recovery snapshot")
		}
		var result map[string]string
		if json.Unmarshal(view.Result, &result) != nil || result["path"] == "" {
			return collaborationError("snapshot_unavailable", "Recovery note reference is unavailable")
		}
		rev = strings.TrimPrefix(view.ReceiptRef, "snapshot:")
		proj := must1(s.VersionShow(ctx, VersionShowRequest{VaultPath: root, Path: result["path"], Revision: rev}))
		data, _ := proj.Data.(map[string]any)
		file, ok := data["file"].(domain.VersionedFile)
		if !ok || len(file.Content) > CollaborationMaxBodyBytes {
			return collaborationError("snapshot_unavailable", "Recovery content is unavailable or exceeds the interactive limit")
		}
		note = parseNote(result["path"], file.Content)
		return nil
	})
	return note, rev, err
}
func CollaborationErrorCode(err error) string {
	var opErr *operation.Error
	if errors.As(err, &opErr) {
		return string(opErr.Code)
	}
	return trimmedOr(domain.ErrorCode(err), "collaboration_failed")
}
func CollaborationSafeError(err error) string {
	var ce *domain.CommandError
	if errors.As(err, &ce) && !strings.ContainsAny(ce.Message, "/\\") {
		return ce.Message
	}
	return fmt.Sprintf("Operation failed (%s); inspect the original operation or refresh the preview.", CollaborationErrorCode(err))
}
