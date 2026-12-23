package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/yeisme/cli-kit/safeio"
	"github.com/yeisme/pinax/internal/domain"
	gitstore "github.com/yeisme/pinax/internal/git"
	"github.com/yeisme/pinax/internal/identity"
	noteindex "github.com/yeisme/pinax/internal/index"
	"github.com/yeisme/pinax/internal/records"
)

type RecordRequest struct {
	VaultPath, NoteRef string
	Plan               bool
}

func bailErr(code, msg, hint string) { panic(appBail{cmdErr(code, msg, hint)}) }
func bailIf(cond bool, code, msg, hint string) {
	if cond {
		bailErr(code, msg, hint)
	}
}
func checkCmdErr(err *domain.CommandError) {
	if err != nil {
		panic(appBail{err})
	}
}
func partialIf(p *domain.Projection, cond bool) {
	if cond {
		p.Status = "partial"
	}
}
func mustNotExist(path, code, msg, hint string) {
	if _, err := os.Stat(path); err == nil {
		bailErr(code, msg, hint)
	} else if !errors.Is(err, os.ErrNotExist) {
		checkErr(err)
	}
}
func commandErrorProjection(command string, err error) (domain.Projection, error) {
	if ce, ok := err.(*domain.CommandError); ok {
		return domain.NewErrorProjection(command, ce), ce
	}
	return errorProjection(command, err), err
}
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	return safeio.WriteAtomic(path, data, perm)
}
func (s *Service) RecordInit(ctx context.Context, req RecordRequest) (domain.Projection, error) {
	return runVault("record.init", req.VaultPath, false, func(root string) (domain.Projection, error) {
		checkErr(records.NewService(root).Init(ctx))
		return okProj("record.init", "Record ledger initialized.", nil, "records_path", ".pinax/records")
	})
}
func (s *Service) RecordStatus(ctx context.Context, req RecordRequest) (domain.Projection, error) {
	return runVault("record.status", req.VaultPath, false, func(root string) (domain.Projection, error) {
		state := must1(records.NewService(root).Replay(ctx))
		return okProj("record.status", "Record ledger status read.", state, "records", intFact(len(state.Records)), "tombstones", intFact(len(state.Tombstones)), "ledger_seq", fmt.Sprint(state.Version.LastSeq), "schema_version", state.SchemaVersion)
	})
}
func (s *Service) RecordAdopt(ctx context.Context, req RecordRequest) (domain.Projection, error) {
	return runVault("record.adopt", req.VaultPath, false, func(root string) (domain.Projection, error) {
		notes := ordinaryNotes(must1(scanNotes(root)))
		if req.Plan {
			status, _ := noteindex.Inspect(root, notes)
			ref := strings.TrimSpace(req.NoteRef)
			candidates := must1(adoptableMarkdownCandidates(root, notes, ref, status.Status))
			if ref != "" && len(candidates) > 1 {
				e := cmdErr(domain.ErrorCodeVaultObjectRefAmbiguous, "record adopt query matched multiple candidates", "Retry with a more specific filename or full path")
				p := domain.NewErrorProjection("record.adopt", e)
				p.Data, p.Facts["candidates"] = map[string]any{"candidates": candidates}, intFact(len(candidates))
				return p, e
			}
			var actions []domain.Action
			if len(candidates) > 0 {
				cmd := "pinax record adopt"
				if ref != "" {
					cmd += " " + shellQuote(req.NoteRef)
				}
				actions = acts("apply", fmt.Sprintf("%s --vault %s", cmd, shellQuote(root)))
			}
			return projWith("record.adopt", "Record adoption plan generated.", map[string]any{"operations": candidates, "candidates": candidates}, nil, actions, "writes", "false", "adopted", "0", "candidates", intFact(len(candidates)), "operations", intFact(len(candidates)), "index_status", status.Status)
		}
		svc := records.NewService(root)
		checkErr(svc.Init(ctx))
		state := must1(svc.Replay(ctx))
		adopted := 0
		for _, note := range notes {
			noteID := strings.TrimSpace(note.ID)
			if noteID == "" {
				if recordIDByPath(state, note.Path) != "" {
					continue
				}
				noteID = must1(s.allocateObjectID(identity.KindNote, root, note.Path))
			}
			if _, exists := state.Records[noteID]; exists {
				continue
			}
			must1(svc.AppendEvent(ctx, domain.RecordEvent{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "adopt:" + noteID + ":" + note.Path, NoteID: noteID, Path: note.Path, Title: note.Title, ContentRevision: domain.ContentRevision{Hash: hashString(note.Title + "\x00" + note.Body), Size: int64(len(note.Body))}, VersionEvidence: gitstore.Evidence(ctx, root, note.Path), Evidence: []string{"source=adopt"}}))
			adopted++
		}
		state = must1(svc.Replay(ctx))
		return okProj("record.adopt", "Record ledger adoption completed.", state, "adopted", intFact(adopted), "records", intFact(len(state.Records)), "ledger_seq", fmt.Sprint(state.Version.LastSeq))
	})
}
func (s *Service) RecordHistory(ctx context.Context, req RecordRequest) (domain.Projection, error) {
	return runVault("record.history", req.VaultPath, false, func(root string) (domain.Projection, error) {
		state := must1(records.NewService(root).Replay(ctx))
		key := must1(mustNonEmpty(req.NoteRef, "record_ref_required", "record history requires a note query", "pinax record history <query> --vault <vault>"))
		lookupKeys := []string{key}
		res := must1(s.ResolveVaultObject(ctx, ResolverRequest{VaultPath: root, Query: key, Scope: "registered", Kind: "note"}))
		if len(res.Candidates) > 1 {
			e := cmdErr(domain.ErrorCodeVaultObjectRefAmbiguous, "record history query matched multiple candidates", "Retry with a more specific note_id, filename, or full path")
			return resolverWriteGuardErrorProjection("record.history", res, e), e
		}
		if len(res.Candidates) == 1 {
			c := res.Candidates[0]
			for _, v := range []string{c.NoteID, c.Path, c.Title} {
				if v = strings.TrimSpace(v); v != "" && !slices.Contains(lookupKeys, v) {
					lookupKeys = append(lookupKeys, v)
				}
			}
		}
		record, ok := findRecordByKeys(state, lookupKeys)
		bailIf(!ok, "record_not_found", "Record not found", "Run pinax record adopt --vault <vault>")
		return okProj("record.history", "Record history read.", record, "note_id", record.NoteID, "path", record.Path, "lifecycle", string(record.Lifecycle), "record_version", fmt.Sprint(record.RecordVersion), "ledger_seq", fmt.Sprint(record.LedgerSeq), "candidates", intFact(len(res.Candidates)), "index_status", res.Facts.IndexStatus, "match_field", res.Facts.MatchField)
	})
}
func findRecordByKeys(state domain.LedgerState, keys []string) (domain.NoteRecord, bool) {
	for _, k := range keys {
		if r, ok := state.Records[k]; ok {
			return r, true
		}
	}
	for _, r := range state.Records {
		if slices.Contains(keys, r.Path) || slices.Contains(keys, r.Title) {
			return r, true
		}
	}
	return domain.NoteRecord{}, false
}
func appendNoteRecordEvent(ctx context.Context, root string, kind domain.RecordEventKind, idempotency string, note domain.Note, oldPath string, options ...func(*domain.RecordEvent)) (domain.RecordEvent, error) {
	noteID := trimmedOr(note.ID, legacyNoteIDForPath(note.Path))
	event := domain.RecordEvent{Kind: kind, IdempotencyKey: idempotency, NoteID: noteID, Path: note.Path, OldPath: oldPath, Title: note.Title, ContentRevision: domain.ContentRevision{Hash: hashString(note.Title + "\x00" + note.Body), Size: int64(len(note.Body))}, VersionEvidence: gitstore.Evidence(ctx, root, note.Path), Evidence: []string{"source=" + string(kind)}}
	for _, opt := range options {
		opt(&event)
	}
	svc := records.NewService(root)
	created, err := svc.AppendEvent(ctx, event)
	if err == nil || kind == domain.RecordEventNoteCreated || domain.ErrorCode(err) != "record_lifecycle_invalid" {
		return created, err
	}
	ensure := domain.RecordEvent{Kind: domain.RecordEventNoteCreated, IdempotencyKey: "record.ensure:" + noteID + ":" + note.Path, NoteID: noteID, Path: note.Path, Title: note.Title, ContentRevision: event.ContentRevision, VersionEvidence: event.VersionEvidence, Evidence: []string{"source=record.ensure"}}
	if _, ensureErr := svc.AppendEvent(ctx, ensure); ensureErr != nil && domain.ErrorCode(ensureErr) != "" {
		return domain.RecordEvent{}, ensureErr
	}
	return svc.AppendEvent(ctx, event)
}
func recordLifecycleChange(ctx context.Context, root, command string, kind domain.RecordEventKind, note domain.Note, oldPath, trashPath string, undo func() error) (domain.RecordEvent, error) {
	event, err := appendNoteRecordEvent(ctx, root, kind, command+":"+rand.Text(), note, oldPath, func(e *domain.RecordEvent) { e.TrashPath = trashPath })
	if err == nil {
		return event, nil
	} else if event.Seq == 0 {
		return domain.RecordEvent{}, errors.Join(err, undo())
	}
	_, replayErr := records.NewService(root).Replay(context.WithoutCancel(ctx))
	return event, replayErr
}
func applyRecordEventFacts(p *domain.Projection, event domain.RecordEvent) {
	if p == nil || event.Seq == 0 {
		return
	}
	setNonEmptyFacts(p.Facts, "ledger_status", "updated", "ledger_seq", fmt.Sprint(event.Seq), "record_event", string(event.Kind), "record_event_id", event.EventID, "version_backend", trimmedOr(event.VersionEvidence.Backend, "none"), "worktree_state", trimmedOr(event.VersionEvidence.WorktreeState, "unknown"))
}
func applyRecordStateFacts(ctx context.Context, p *domain.Projection, root, noteID string) error {
	if p == nil || strings.TrimSpace(noteID) == "" {
		return nil
	}
	state, err := records.NewService(root).Replay(ctx)
	if err == nil {
		if r, ok := state.Records[noteID]; ok {
			p.Facts["record_version"] = fmt.Sprint(r.RecordVersion)
		}
	}
	return err
}
func recordIDByPath(state domain.LedgerState, path string) string {
	for id, r := range state.Records {
		if r.Path == path {
			return id
		}
	}
	return ""
}
