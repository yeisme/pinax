package records

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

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

func NewService(root string) *Service {
	return &Service{root: root, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Service) Init(ctx context.Context) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(s.recordsDir(), 0o755); err != nil {
		return err
	}
	for _, file := range []struct {
		path string
		body []byte
	}{
		{s.eventsPath(), nil},
		{s.registryPath(), mustJSON(domain.LedgerState{SchemaVersion: RegistrySchemaVersion, Records: map[string]domain.NoteRecord{}, Tombstones: map[string]domain.Tombstone{}, Version: domain.LedgerVersion{SchemaVersion: SchemaVersion}})},
		{s.tombstonesPath(), mustJSON(map[string]domain.Tombstone{})},
		{s.versionPath(), mustJSON(domain.LedgerVersion{SchemaVersion: SchemaVersion})},
	} {
		if _, err := os.Stat(file.path); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(file.path, file.body, 0o644); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) AppendEvent(ctx context.Context, event domain.RecordEvent) (domain.RecordEvent, error) {
	if err := ctxErr(ctx); err != nil {
		return domain.RecordEvent{}, err
	}
	normalized, err := normalizeRecordEvent(event)
	if err != nil {
		return domain.RecordEvent{}, err
	}
	event = normalized
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Init(ctx); err != nil {
		return domain.RecordEvent{}, err
	}
	events, err := s.readEvents()
	if err != nil {
		return domain.RecordEvent{}, err
	}
	for _, existing := range events {
		if event.IdempotencyKey != "" && existing.IdempotencyKey == event.IdempotencyKey {
			return existing, nil
		}
	}
	state, err := materialize(events)
	if err != nil {
		return domain.RecordEvent{}, err
	}
	event.SchemaVersion = EventSchemaVersion
	event.Seq = uint64(len(events) + 1)
	if strings.TrimSpace(event.EventID) == "" {
		event.EventID = fmt.Sprintf("record_evt_%06d", event.Seq)
	}
	if strings.TrimSpace(event.CreatedAt) == "" {
		event.CreatedAt = s.now().Format(time.RFC3339)
	}
	if err := applyRecordEvent(&state, event); err != nil {
		return domain.RecordEvent{}, err
	}
	line, err := json.Marshal(event)
	if err != nil {
		return domain.RecordEvent{}, err
	}
	f, err := os.OpenFile(s.eventsPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return domain.RecordEvent{}, err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return domain.RecordEvent{}, err
	}
	if err := f.Close(); err != nil {
		return domain.RecordEvent{}, err
	}
	if err := s.writeState(state); err != nil {
		// The log append succeeded even if a derived projection failed.
		return event, err
	}
	return event, nil
}

func (s *Service) ReplayReadOnly(ctx context.Context) (domain.LedgerState, error) {
	if err := ctxErr(ctx); err != nil {
		return domain.LedgerState{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	events, err := s.readEvents()
	if err != nil {
		return domain.LedgerState{}, err
	}
	return materialize(events)
}

// HistoryReadOnly reads existing events without creating ledger projections.
func (s *Service) HistoryReadOnly(ctx context.Context) ([]domain.RecordEvent, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readEvents()
}

func (s *Service) Replay(ctx context.Context) (domain.LedgerState, error) {
	if err := ctxErr(ctx); err != nil {
		return domain.LedgerState{}, err
	}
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
	if err := s.writeState(state); err != nil {
		return domain.LedgerState{}, err
	}
	return state, nil
}

// FindEventByIdempotency performs a read-only lookup in the append-only event
// log. Operation reconciliation uses it as proof and never replays a mutation.
func (s *Service) FindEventByIdempotency(ctx context.Context, idempotencyKey string) (domain.RecordEvent, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return domain.RecordEvent{}, false, err
	}
	key := strings.TrimSpace(idempotencyKey)
	if key == "" {
		return domain.RecordEvent{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	events, err := s.readEvents()
	if err != nil {
		return domain.RecordEvent{}, false, err
	}
	for _, event := range events {
		if event.IdempotencyKey == key {
			return event, true, nil
		}
	}
	return domain.RecordEvent{}, false, nil
}

func materialize(events []domain.RecordEvent) (domain.LedgerState, error) {
	state := domain.LedgerState{SchemaVersion: RegistrySchemaVersion, Records: map[string]domain.NoteRecord{}, Tombstones: map[string]domain.Tombstone{}, Version: domain.LedgerVersion{SchemaVersion: SchemaVersion}}
	for _, event := range events {
		if err := applyRecordEvent(&state, event); err != nil {
			return domain.LedgerState{}, err
		}
	}
	return state, nil
}

func applyRecordEvent(state *domain.LedgerState, event domain.RecordEvent) error {
	normalized, err := normalizeRecordEvent(event)
	if err != nil {
		return err
	}
	event = normalized
	record := state.Records[event.ObjectID]
	if event.Kind == domain.RecordEventNoteCreated && record.ObjectID != "" {
		return &domain.CommandError{Code: "record_object_id_duplicate", Message: "record object id 已存在"}
	}
	if record.ObjectKind != "" && record.ObjectKind != event.ObjectKind {
		return &domain.CommandError{Code: "record_object_kind_mismatch", Message: "record object kind 与既有身份不一致"}
	}
	if event.CurrentPath != "" && event.Kind != domain.RecordEventNoteTrashed && event.Kind != domain.RecordEventNoteDeleted {
		if owner := activeObjectAtPath(state, event.ObjectID, event.CurrentPath); owner != "" && (event.Kind != domain.RecordEventNoteIdentityMigrated || !containsRecordAlias(event.LegacyAliases, owner)) {
			return &domain.CommandError{Code: "record_path_collision", Message: "record current path 已由其他对象占用"}
		}
	}
	transition := func(lifecycle domain.NoteLifecycle) {
		record.ObjectID = event.ObjectID
		record.ObjectKind = event.ObjectKind
		record.NoteID = event.NoteID
		if event.CurrentPath != "" {
			record.CurrentPath = event.CurrentPath
			record.Path = event.CurrentPath
		}
		if event.Title != "" {
			record.Title = event.Title
		}
		record.LegacyAliases = mergeRecordAliases(record.LegacyAliases, event.LegacyAliases, event.ObjectID)
		record.Lifecycle = lifecycle
		record.RecordVersion++
		record.LedgerSeq = event.Seq
		if event.ContentRevision.Hash != "" || event.ContentRevision.Size != 0 || event.ContentRevision.ModifiedUnix != 0 {
			record.ContentRevision = event.ContentRevision
		}
		if event.VersionEvidence.Backend != "" {
			record.VersionEvidence = event.VersionEvidence
		}
		state.Records[event.ObjectID] = record
		state.Version.LastSeq = event.Seq
		state.Version.UpdatedAt = event.CreatedAt
	}
	switch event.Kind {
	case domain.RecordEventNoteCreated:
		if record.Lifecycle == domain.NoteLifecycleDeleted {
			return invalidTransition(event, record.Lifecycle)
		}
		transition(domain.NoteLifecycleActive)
	case domain.RecordEventNoteRenamed:
		if record.NoteID == "" || record.Lifecycle == domain.NoteLifecycleDeleted {
			return invalidTransition(event, record.Lifecycle)
		}
		transition(record.Lifecycle)
	case domain.RecordEventNoteMoved:
		if record.NoteID == "" || record.Lifecycle == domain.NoteLifecycleDeleted {
			return invalidTransition(event, record.Lifecycle)
		}
		transition(record.Lifecycle)
	case domain.RecordEventNoteArchived:
		if record.NoteID == "" || record.Lifecycle == domain.NoteLifecycleDeleted {
			return invalidTransition(event, record.Lifecycle)
		}
		transition(domain.NoteLifecycleArchived)
	case domain.RecordEventNoteTrashed:
		if record.NoteID == "" || record.Lifecycle == domain.NoteLifecycleDeleted {
			return invalidTransition(event, record.Lifecycle)
		}
		oldPath := record.Path
		oldHash := record.ContentRevision.Hash
		title := record.Title
		transition(domain.NoteLifecycleTrashed)
		if event.OldPath != "" {
			oldPath = event.OldPath
		}
		state.Tombstones[event.ObjectID] = noteTombstone(event, oldPath, oldHash, title, event.TrashPath)
	case domain.RecordEventNoteDeleted:
		if record.NoteID == "" || record.Lifecycle == domain.NoteLifecycleDeleted {
			return invalidTransition(event, record.Lifecycle)
		}
		oldPath := record.Path
		oldHash := record.ContentRevision.Hash
		title := record.Title
		transition(domain.NoteLifecycleDeleted)
		state.Tombstones[event.ObjectID] = noteTombstone(event, oldPath, oldHash, title, "")
	case domain.RecordEventNoteRestored:
		if record.NoteID == "" || record.Lifecycle != domain.NoteLifecycleDeleted && record.Lifecycle != domain.NoteLifecycleTrashed {
			return invalidTransition(event, record.Lifecycle)
		}
		transition(domain.NoteLifecycleActive)
		delete(state.Tombstones, event.ObjectID)
	case domain.RecordEventNoteMetadataUpdated:
		if record.NoteID == "" || record.Lifecycle == domain.NoteLifecycleDeleted {
			return invalidTransition(event, record.Lifecycle)
		}
		transition(record.Lifecycle)
	case domain.RecordEventNoteIdentityMigrated:
		for _, alias := range event.LegacyAliases {
			legacy := state.Records[alias]
			if legacy.ObjectID == "" {
				continue
			}
			if record.ObjectID == "" {
				record = legacy
			}
			delete(state.Records, alias)
		}
		transition(domain.NoteLifecycleActive)
	default:
		return &domain.CommandError{Code: "record_event_kind_invalid", Message: "record event kind 不受支持"}
	}
	return nil
}

func noteTombstone(event domain.RecordEvent, oldPath, oldHash, title, trashPath string) domain.Tombstone {
	objectID := strings.TrimSpace(event.ObjectID)
	tombstoneID := "trash_" + sanitizeRecordToken(objectID)
	return domain.Tombstone{NoteID: event.NoteID, ObjectKind: event.ObjectKind, ObjectID: objectID, TombstoneID: tombstoneID, OldPath: oldPath, OldHash: oldHash, Title: title, TrashPath: strings.TrimSpace(trashPath), DeletedAt: event.CreatedAt, Source: string(event.Kind), Evidence: event.Evidence}
}

func normalizeRecordEvent(event domain.RecordEvent) (domain.RecordEvent, error) {
	objectID := strings.TrimSpace(event.ObjectID)
	noteID := strings.TrimSpace(event.NoteID)
	if objectID == "" {
		objectID = noteID
	}
	if objectID == "" {
		return domain.RecordEvent{}, &domain.CommandError{Code: "record_object_id_required", Message: "record event 缺少 object_id"}
	}
	if noteID != "" && noteID != objectID {
		return domain.RecordEvent{}, &domain.CommandError{Code: "record_object_id_mismatch", Message: "record object_id 与 note_id 不一致"}
	}
	objectKind := strings.TrimSpace(event.ObjectKind)
	if objectKind == "" {
		objectKind = "note"
	}
	currentPath := strings.TrimSpace(event.CurrentPath)
	path := strings.TrimSpace(event.Path)
	if currentPath == "" {
		currentPath = path
	}
	if currentPath != "" && path != "" && currentPath != path {
		return domain.RecordEvent{}, &domain.CommandError{Code: "record_current_path_mismatch", Message: "record current_path 与 path 不一致"}
	}
	event.ObjectID = objectID
	event.ObjectKind = objectKind
	event.CurrentPath = currentPath
	event.NoteID = objectID
	event.Path = currentPath
	event.LegacyAliases = mergeRecordAliases(nil, event.LegacyAliases, objectID)
	return event, nil
}

func activeObjectAtPath(state *domain.LedgerState, objectID, currentPath string) string {
	for candidateID, candidate := range state.Records {
		if candidateID == objectID || candidate.CurrentPath != currentPath && candidate.Path != currentPath {
			continue
		}
		if candidate.Lifecycle != domain.NoteLifecycleDeleted && candidate.Lifecycle != domain.NoteLifecycleTrashed {
			return candidateID
		}
	}
	return ""
}

func containsRecordAlias(aliases []string, objectID string) bool {
	for _, alias := range aliases {
		if strings.TrimSpace(alias) == objectID {
			return true
		}
	}
	return false
}

func mergeRecordAliases(existing, incoming []string, objectID string) []string {
	seen := map[string]bool{strings.TrimSpace(objectID): true}
	merged := make([]string, 0, len(existing)+len(incoming))
	for _, aliases := range [][]string{existing, incoming} {
		for _, alias := range aliases {
			alias = strings.TrimSpace(alias)
			if alias == "" || seen[alias] {
				continue
			}
			seen[alias] = true
			merged = append(merged, alias)
		}
	}
	sort.Strings(merged)
	return merged
}

func sanitizeRecordToken(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "note"
	}
	var b strings.Builder
	for _, r := range trimmed {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
	}
	if b.Len() == 0 {
		return "note"
	}
	return b.String()
}

func invalidTransition(event domain.RecordEvent, current domain.NoteLifecycle) error {
	return &domain.CommandError{Code: "record_lifecycle_invalid", Message: fmt.Sprintf("record lifecycle transition invalid: %s from %s", event.Kind, current)}
}

func (s *Service) readEvents() ([]domain.RecordEvent, error) {
	f, err := os.Open(s.eventsPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	events := []domain.RecordEvent{}
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event domain.RecordEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, &domain.CommandError{Code: "record_event_log_corrupt", Message: fmt.Sprintf("events.jsonl 第 %d 行不是合法 JSON", lineNo)}
		}
		events = append(events, event)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func (s *Service) writeState(state domain.LedgerState) error {
	if err := writeJSON(s.registryPath(), state); err != nil {
		return err
	}
	// Project and subproject backups share this file but have no note events
	// to replay. Only replace entries owned by the note ledger.
	tombstones := map[string]domain.Tombstone{}
	payload, err := os.ReadFile(s.tombstonesPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(payload) != 0 {
		var existing map[string]domain.Tombstone
		if err := json.Unmarshal(payload, &existing); err != nil {
			return err
		}
		for id, t := range existing {
			if t.ObjectKind != "" && t.ObjectKind != "note" {
				tombstones[id] = t
			}
		}
	}
	for id, t := range state.Tombstones {
		tombstones[id] = t
	}
	if err := writeJSON(s.tombstonesPath(), tombstones); err != nil {
		return err
	}
	return writeJSON(s.versionPath(), state.Version)
}

func writeJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(body, '\n'), 0o644)
}

func mustJSON(value any) []byte {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(body, '\n')
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func (s *Service) recordsDir() string     { return filepath.Join(s.root, ".pinax", "records") }
func (s *Service) eventsPath() string     { return filepath.Join(s.recordsDir(), "events.jsonl") }
func (s *Service) registryPath() string   { return filepath.Join(s.recordsDir(), "notes.json") }
func (s *Service) tombstonesPath() string { return filepath.Join(s.recordsDir(), "tombstones.json") }
func (s *Service) versionPath() string    { return filepath.Join(s.recordsDir(), "version.json") }
