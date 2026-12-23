package records

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/cli-kit/safeio"
	"github.com/yeisme/pinax/internal/domain"
)

const (
	SchemaVersion         = "pinax.records.v1"
	EventSchemaVersion    = "pinax.record_event.v1"
	RegistrySchemaVersion = "pinax.record_registry.v1"
)

type Service struct {
	root string
	now  func() time.Time
	mu   sync.Mutex
}
type ledgerCacheEntry struct {
	size, modNano int64
	lastSeq       uint64
	idemp         map[string]domain.RecordEvent
	state         domain.LedgerState
}

var (
	ledgerCacheMu sync.Mutex
	ledgerCache   = map[string]*ledgerCacheEntry{}
)

func NewService(root string) *Service {
	return &Service{root: root, now: func() time.Time { return time.Now().UTC() }}
}
func cloneLedgerState(src domain.LedgerState) domain.LedgerState {
	src.Records, src.Tombstones = maps.Clone(src.Records), maps.Clone(src.Tombstones)
	return src
}
func emptyLedgerState() domain.LedgerState {
	return domain.LedgerState{SchemaVersion: RegistrySchemaVersion, Records: map[string]domain.NoteRecord{}, Tombstones: map[string]domain.Tombstone{}, Version: domain.LedgerVersion{SchemaVersion: SchemaVersion}}
}

func (s *Service) Init(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err := os.MkdirAll(s.path(""), 0o755); err != nil {
		return err
	}
	for _, f := range []struct {
		n string
		v any
	}{{"events.jsonl", nil}, {"notes.json", emptyLedgerState()}, {"tombstones.json", map[string]domain.Tombstone{}}, {"version.json", domain.LedgerVersion{SchemaVersion: SchemaVersion}}} {
		p := s.path(f.n)
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			if f.v == nil {
				err = os.WriteFile(p, nil, 0o644)
			} else {
				err = writeJSON(p, f.v)
			}
			if err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) AppendEvent(ctx context.Context, event domain.RecordEvent) (domain.RecordEvent, error) {
	if ctx != nil && ctx.Err() != nil {
		return domain.RecordEvent{}, ctx.Err()
	}
	event, err := normalizeRecordEvent(event)
	if err != nil {
		return domain.RecordEvent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Init(ctx); err != nil {
		return domain.RecordEvent{}, err
	}
	evPath := s.path("events.jsonl")
	var (
		state   domain.LedgerState
		lastSeq uint64
		idemp   map[string]domain.RecordEvent
		hit     bool
	)
	if info, err := os.Stat(evPath); err == nil {
		ledgerCacheMu.Lock()
		if c, ok := ledgerCache[evPath]; ok && c.size == info.Size() && c.modNano == info.ModTime().UnixNano() {
			if ex, ok := c.idemp[event.IdempotencyKey]; event.IdempotencyKey != "" && ok {
				ledgerCacheMu.Unlock()
				return ex, nil
			}
			state, lastSeq, idemp, hit = cloneLedgerState(c.state), c.lastSeq, c.idemp, true
		}
		ledgerCacheMu.Unlock()
	}
	if !hit {
		events, err := s.readEvents()
		if err != nil {
			return domain.RecordEvent{}, err
		}
		idemp = make(map[string]domain.RecordEvent, len(events)+1)
		for _, ex := range events {
			if ex.IdempotencyKey != "" {
				idemp[ex.IdempotencyKey] = ex
				if event.IdempotencyKey == ex.IdempotencyKey {
					return ex, nil
				}
			}
		}
		if state, err = materialize(events); err != nil {
			return domain.RecordEvent{}, err
		}
		lastSeq = uint64(len(events))
	}
	event.SchemaVersion, event.Seq = EventSchemaVersion, lastSeq+1
	event.EventID = cmp.Or(strings.TrimSpace(event.EventID), fmt.Sprintf("record_evt_%06d", event.Seq))
	event.CreatedAt = cmp.Or(strings.TrimSpace(event.CreatedAt), s.now().Format(time.RFC3339))
	if err := applyRecordEvent(&state, event); err != nil {
		return domain.RecordEvent{}, err
	}
	line, err := json.Marshal(event)
	if err != nil {
		return domain.RecordEvent{}, err
	}
	f, err := os.OpenFile(evPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return domain.RecordEvent{}, err
	}
	_, wErr := f.Write(append(line, '\n'))
	if err := errors.Join(wErr, f.Close()); err != nil {
		return domain.RecordEvent{}, err
	}
	if err := s.writeState(state); err != nil {
		return event, err
	}
	if info, err := os.Stat(evPath); err == nil {
		ledgerCacheMu.Lock()
		if event.IdempotencyKey != "" {
			idemp[event.IdempotencyKey] = event
		}
		ledgerCache[evPath] = &ledgerCacheEntry{size: info.Size(), modNano: info.ModTime().UnixNano(), lastSeq: event.Seq, idemp: idemp, state: cloneLedgerState(state)}
		ledgerCacheMu.Unlock()
	}
	return event, nil
}

func (s *Service) HistoryReadOnly(ctx context.Context) ([]domain.RecordEvent, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readEvents()
}
func (s *Service) ReplayReadOnly(ctx context.Context) (domain.LedgerState, error) {
	events, err := s.HistoryReadOnly(ctx)
	if err != nil {
		return domain.LedgerState{}, err
	}
	return materialize(events)
}
func (s *Service) Replay(ctx context.Context) (domain.LedgerState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Init(ctx); err != nil {
		return domain.LedgerState{}, err
	}
	events, err := s.readEvents()
	if err != nil {
		return domain.LedgerState{}, err
	}
	state, err := materialize(events)
	if err != nil {
		return domain.LedgerState{}, err
	}
	return state, s.writeState(state)
}
func (s *Service) FindEventByIdempotency(ctx context.Context, key string) (domain.RecordEvent, bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return domain.RecordEvent{}, false, ctx.Err()
	}
	if key = strings.TrimSpace(key); key == "" {
		return domain.RecordEvent{}, false, nil
	}
	events, err := s.HistoryReadOnly(ctx)
	if err != nil {
		return domain.RecordEvent{}, false, err
	}
	for _, ev := range events {
		if ev.IdempotencyKey == key {
			return ev, true, nil
		}
	}
	return domain.RecordEvent{}, false, nil
}
func materialize(events []domain.RecordEvent) (domain.LedgerState, error) {
	state := emptyLedgerState()
	for _, ev := range events {
		if err := applyRecordEvent(&state, ev); err != nil {
			return domain.LedgerState{}, err
		}
	}
	return state, nil
}
func applyRecordEvent(state *domain.LedgerState, ev domain.RecordEvent) error {
	ev, err := normalizeRecordEvent(ev)
	if err != nil {
		return err
	}
	rec := state.Records[ev.ObjectID]
	if ev.Kind == domain.RecordEventNoteCreated && rec.ObjectID != "" {
		return &domain.CommandError{Code: "record_object_id_duplicate", Message: "record object id 已存在"}
	}
	if rec.ObjectKind != "" && rec.ObjectKind != ev.ObjectKind {
		return &domain.CommandError{Code: "record_object_kind_mismatch", Message: "record object kind 与既有身份不一致"}
	}
	if ev.CurrentPath != "" && ev.Kind != domain.RecordEventNoteTrashed && ev.Kind != domain.RecordEventNoteDeleted {
		for id, c := range state.Records {
			if id != ev.ObjectID && (c.CurrentPath == ev.CurrentPath || c.Path == ev.CurrentPath) && c.Lifecycle != domain.NoteLifecycleDeleted && c.Lifecycle != domain.NoteLifecycleTrashed && (ev.Kind != domain.RecordEventNoteIdentityMigrated || !slices.Contains(ev.LegacyAliases, id)) {
				return &domain.CommandError{Code: "record_path_collision", Message: "record current path 已由其他对象占用"}
			}
		}
	}
	transition := func(lc domain.NoteLifecycle) {
		rec.ObjectID, rec.ObjectKind, rec.NoteID, rec.Lifecycle, rec.LedgerSeq = ev.ObjectID, ev.ObjectKind, ev.NoteID, lc, ev.Seq
		rec.CurrentPath, rec.Path = cmp.Or(ev.CurrentPath, rec.CurrentPath), cmp.Or(ev.CurrentPath, rec.Path)
		rec.Title = cmp.Or(ev.Title, rec.Title)
		rec.LegacyAliases = mergeRecordAliases(rec.LegacyAliases, ev.LegacyAliases, ev.ObjectID)
		rec.RecordVersion++
		if ev.ContentRevision.Hash != "" || ev.ContentRevision.Size != 0 || ev.ContentRevision.ModifiedUnix != 0 {
			rec.ContentRevision = ev.ContentRevision
		}
		if ev.VersionEvidence.Backend != "" {
			rec.VersionEvidence = ev.VersionEvidence
		}
		state.Records[ev.ObjectID] = rec
		state.Version.LastSeq, state.Version.UpdatedAt = ev.Seq, ev.CreatedAt
	}
	badTrans := func() error {
		return &domain.CommandError{Code: "record_lifecycle_invalid", Message: fmt.Sprintf("record lifecycle transition invalid: %s from %s", ev.Kind, rec.Lifecycle)}
	}
	live := rec.NoteID != "" && rec.Lifecycle != domain.NoteLifecycleDeleted
	switch ev.Kind {
	case domain.RecordEventNoteCreated:
		if rec.Lifecycle == domain.NoteLifecycleDeleted {
			return badTrans()
		}
		transition(domain.NoteLifecycleActive)
	case domain.RecordEventNoteRenamed, domain.RecordEventNoteMoved, domain.RecordEventNoteMetadataUpdated, domain.RecordEventNoteArchived:
		if !live {
			return badTrans()
		}
		lc := rec.Lifecycle
		if ev.Kind == domain.RecordEventNoteArchived {
			lc = domain.NoteLifecycleArchived
		}
		transition(lc)
	case domain.RecordEventNoteTrashed, domain.RecordEventNoteDeleted:
		if !live {
			return badTrans()
		}
		oldPath, oldHash, title, lc, trashPath := rec.Path, rec.ContentRevision.Hash, rec.Title, domain.NoteLifecycleDeleted, ""
		if ev.Kind == domain.RecordEventNoteTrashed {
			lc, trashPath, oldPath = domain.NoteLifecycleTrashed, ev.TrashPath, cmp.Or(ev.OldPath, oldPath)
		}
		transition(lc)
		tok := cmp.Or(strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
				return r
			}
			return '_'
		}, ev.ObjectID), "note")
		state.Tombstones[ev.ObjectID] = domain.Tombstone{NoteID: ev.NoteID, ObjectKind: ev.ObjectKind, ObjectID: ev.ObjectID, TombstoneID: "trash_" + tok, OldPath: oldPath, OldHash: oldHash, Title: title, TrashPath: strings.TrimSpace(trashPath), DeletedAt: ev.CreatedAt, Source: string(ev.Kind), Evidence: ev.Evidence}
	case domain.RecordEventNoteRestored:
		if rec.NoteID == "" || (rec.Lifecycle != domain.NoteLifecycleDeleted && rec.Lifecycle != domain.NoteLifecycleTrashed) {
			return badTrans()
		}
		transition(domain.NoteLifecycleActive)
		delete(state.Tombstones, ev.ObjectID)
	case domain.RecordEventNoteIdentityMigrated:
		for _, alias := range ev.LegacyAliases {
			if legacy := state.Records[alias]; legacy.ObjectID != "" {
				if rec.ObjectID == "" {
					rec = legacy
				}
				delete(state.Records, alias)
			}
		}
		transition(domain.NoteLifecycleActive)
	default:
		return &domain.CommandError{Code: "record_event_kind_invalid", Message: "record event kind 不受支持"}
	}
	return nil
}

func normalizeRecordEvent(ev domain.RecordEvent) (domain.RecordEvent, error) {
	oid, nid := cmp.Or(strings.TrimSpace(ev.ObjectID), strings.TrimSpace(ev.NoteID)), strings.TrimSpace(ev.NoteID)
	if oid == "" {
		return domain.RecordEvent{}, &domain.CommandError{Code: "record_object_id_required", Message: "record event 缺少 object_id"}
	}
	if nid != "" && nid != oid {
		return domain.RecordEvent{}, &domain.CommandError{Code: "record_object_id_mismatch", Message: "record object_id 与 note_id 不一致"}
	}
	cp, p := cmp.Or(strings.TrimSpace(ev.CurrentPath), strings.TrimSpace(ev.Path)), strings.TrimSpace(ev.Path)
	if cp != "" && p != "" && cp != p {
		return domain.RecordEvent{}, &domain.CommandError{Code: "record_current_path_mismatch", Message: "record current_path 与 path 不一致"}
	}
	ev.ObjectID, ev.ObjectKind, ev.CurrentPath, ev.NoteID, ev.Path = oid, cmp.Or(strings.TrimSpace(ev.ObjectKind), "note"), cp, oid, cp
	ev.LegacyAliases = mergeRecordAliases(nil, ev.LegacyAliases, oid)
	return ev, nil
}

func mergeRecordAliases(existing, incoming []string, oid string) []string {
	seen, out := map[string]bool{strings.TrimSpace(oid): true}, make([]string, 0, len(existing)+len(incoming))
	for _, list := range [][]string{existing, incoming} {
		for _, a := range list {
			if a = strings.TrimSpace(a); a != "" && !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (s *Service) readEvents() ([]domain.RecordEvent, error) {
	f, err := os.Open(s.path("events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	events, sc := []domain.RecordEvent{}, bufio.NewScanner(f)
	for lineNo := 1; sc.Scan(); lineNo++ {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			var ev domain.RecordEvent
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				return nil, &domain.CommandError{Code: "record_event_log_corrupt", Message: fmt.Sprintf("events.jsonl 第 %d 行不是合法 JSON", lineNo)}
			}
			events = append(events, ev)
		}
	}
	return events, sc.Err()
}
func (s *Service) writeState(state domain.LedgerState) error {
	if err := writeJSON(s.path("notes.json"), state); err != nil {
		return err
	}
	tombs := map[string]domain.Tombstone{}
	if payload, err := os.ReadFile(s.path("tombstones.json")); err == nil && len(payload) > 0 {
		var ex map[string]domain.Tombstone
		if err := json.Unmarshal(payload, &ex); err != nil {
			return err
		}
		for id, t := range ex {
			if t.ObjectKind != "" && t.ObjectKind != "note" {
				tombs[id] = t
			}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	maps.Copy(tombs, state.Tombstones)
	return errors.Join(writeJSON(s.path("tombstones.json"), tombs), writeJSON(s.path("version.json"), state.Version))
}
func writeJSON(p string, v any) error {
	return safeio.WriteJSONAtomic(p, v, 0o644)
}
func (s *Service) path(name string) string { return filepath.Join(s.root, ".pinax", "records", name) }
