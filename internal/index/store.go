package index

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/cli-kit/fswalk"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/index/model"
	"github.com/yeisme/pinax/internal/notelinks"
	"github.com/yeisme/pinax/internal/sqlitedsn"
	"gorm.io/gorm"
)

const SchemaVersion = "pinax.index.v2"

const PropertySchemaVersion = "pinax.properties.v1"

const defaultIndexBatchSize = 80
const defaultIndexInsertBatchSize = 80

type (
	IndexMetaRecord            = model.IndexMetaRecord
	NoteRecord                 = model.NoteRecord
	NoteTextRecord             = model.NoteTextRecord
	TagRecord                  = model.TagRecord
	LinkRecord                 = model.LinkRecord
	SearchTokenRecord          = model.SearchTokenRecord
	AttachmentRecord           = model.AttachmentRecord
	AssetRecord                = model.AssetRecord
	AssetLinkRecord            = model.AssetLinkRecord
	VaultFileRecord            = model.VaultFileRecord
	FolderRecord               = model.FolderRecord
	DimensionCountRecord       = model.DimensionCountRecord
	PropertyDefinitionRecord   = model.PropertyDefinitionRecord
	PropertyValueRecord        = model.PropertyValueRecord
	TaskRecord                 = model.TaskRecord
	PromptAssetRecord          = model.PromptAssetRecord
	PromptAssetVersionRecord   = model.PromptAssetVersionRecord
	PromptAssetSourceRefRecord = model.PromptAssetSourceRefRecord
	PromptUsageFeedbackRecord  = model.PromptUsageFeedbackRecord
)

type Counts struct {
	Notes       int
	Tags        int
	Links       int
	Tokens      int
	Attachments int
	Dimensions  int
	Folders     int
}

type NoteUpdate struct {
	OldPath      string
	Note         domain.Note
	ModifiedUnix int64
	Size         int64
}

type NoteDelete struct {
	Path string
}

type IncrementalResult struct {
	NotePath string
	Skipped  bool
	Parsed   int
	Indexed  int
}

type SyncResult struct {
	Created int `json:"created"`
	Changed int `json:"changed"`
	Moved   int `json:"moved"`
	Deleted int `json:"deleted"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

type RefreshOptions struct {
	BatchSize int `json:"batch_size,omitempty"`
}

type RefreshResult struct {
	Scanned        int      `json:"scanned"`
	Changed        int      `json:"changed"`
	Skipped        int      `json:"skipped"`
	Indexed        int      `json:"indexed"`
	Created        int      `json:"created"`
	Moved          int      `json:"moved"`
	Deleted        int      `json:"deleted"`
	Failed         int      `json:"failed"`
	Batches        int      `json:"batches"`
	DurationMillis int64    `json:"duration_ms"`
	IndexStatus    string   `json:"index_status"`
	FailedPaths    []string `json:"failed_paths,omitempty"`
}

type Issue struct {
	Code     string   `json:"issue_code"`
	Severity string   `json:"severity"`
	Path     string   `json:"path,omitempty"`
	NoteID   string   `json:"note_id,omitempty"`
	Message  string   `json:"message"`
	Evidence []string `json:"evidence,omitempty"`
}

type DoctorReport struct {
	Status Status         `json:"status"`
	Issues []Issue        `json:"issues"`
	Counts map[string]int `json:"counts"`
}

type RepairOperation struct {
	Kind   string `json:"kind"`
	Mode   string `json:"mode"`
	Risk   string `json:"risk"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type RepairPlan struct {
	Kind       string            `json:"kind"`
	DryRun     bool              `json:"dry_run"`
	Writes     bool              `json:"writes"`
	Operations []RepairOperation `json:"operations"`
}

type RepairResult struct {
	Plan        RepairPlan `json:"plan"`
	IndexStatus string     `json:"index_status"`
	BackupPath  string     `json:"backup_path,omitempty"`
	Counts      Counts     `json:"counts,omitempty"`
}

type Status struct {
	Status        string   `json:"status"`
	Path          string   `json:"path"`
	SchemaVersion string   `json:"schema_version,omitempty"`
	Notes         int      `json:"notes,omitempty"`
	Evidence      []string `json:"evidence,omitempty"`
}

type SearchRequest struct {
	Query         string
	Tags          []string
	Group         string
	Folder        string
	Kind          string
	Status        string
	CreatedAfter  string
	UpdatedAfter  string
	LinkTarget    string
	HasAttachment bool
	Limit         int
	Sort          string
	// IncludeTrustSignals 让结果项携带派生 trust/fresh（来自缓存列，消费时新鲜度判定）。
	IncludeTrustSignals bool
}

type SearchResult struct {
	Engine      string       `json:"engine"`
	IndexStatus string       `json:"index_status"`
	Total       int          `json:"total"`
	Returned    int          `json:"returned"`
	Results     []ResultItem `json:"results"`
}

type ResultItem struct {
	Note            domain.Note `json:"note"`
	Score           int         `json:"score"`
	MatchedFields   []string    `json:"matched_fields"`
	Snippet         string      `json:"snippet"`
	LinkCount       int         `json:"link_count"`
	AttachmentCount int         `json:"attachment_count"`
	// Trust/Fresh 是派生信任标注（omitempty：默认查询不改变既有 JSON 输出）。
	Trust string `json:"trust,omitempty"`
	Fresh string `json:"fresh,omitempty"`
}

var inlineTagPattern = regexp.MustCompile(`(^|\s)#([\pL\pN_/-]+)`)

func Init(root string) (Status, error) {
	db, err := open(root)
	if err != nil {
		return Status{}, err
	}
	if err := migrate(db); err != nil {
		return Status{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := upsertMeta(db, "schema_version", SchemaVersion, now); err != nil {
		return Status{}, err
	}
	status := Status{Status: "fresh", Path: indexRelPath(), SchemaVersion: SchemaVersion}
	return status, nil
}

func Inspect(root string, notes []domain.Note) (Status, error) {
	report, err := Diagnose(root, notes)
	if err != nil {
		return Status{}, err
	}
	return report.Status, nil
}

func Rebuild(root string, notes []domain.Note) (Counts, error) {
	db, err := open(root)
	if err != nil {
		return Counts{}, err
	}
	if err := migrate(db); err != nil {
		return Counts{}, err
	}
	counts := Counts{}
	err = db.Transaction(func(tx *gorm.DB) error {
		ctx := context.Background()
		useBulkTableRebuild := len(notes) >= 200
		if useBulkTableRebuild {
			if err := dropAndRecreateProjectionTables(tx); err != nil {
				return err
			}
		} else if err := clearAllProjections(tx, ctx); err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339)
		if err := upsertMeta(tx, "schema_version", SchemaVersion, now); err != nil {
			return err
		}
		if err := upsertMeta(tx, "property_schema_version", PropertySchemaVersion, now); err != nil {
			return err
		}
		if err := upsertMeta(tx, "rebuilt_at", now, now); err != nil {
			return err
		}
		var statByPath map[string]fswalk.FileMeta
		if diff, scanErr := fswalk.Scan(root, nil, fswalk.Options{
			SkipDir: func(rel string, _ fs.DirEntry) bool { return rel == ".pinax" || rel == ".git" },
			Match:   func(rel string, _ fs.DirEntry) bool { return strings.EqualFold(filepath.Ext(rel), ".md") },
		}); scanErr == nil {
			statByPath = diff.Current
		}
		linkResolver := notelinks.BuildResolverSnapshot(notes)
		noteRecords, textRecords, tagRecords, tokenRecords, linkRecords, attachmentRecords, assetLinkRecords, builtCounts := buildRebuildRecords(root, notes, linkResolver, statByPath)
		counts = builtCounts
		bulkDB, bulkErr := sqlitedsn.OpenBulkTx(tx)
		if bulkErr != nil {
			return bulkErr
		}
		if err := createIndexProjectionBatches(bulkDB, ctx, noteRecords, textRecords, tagRecords, tokenRecords, linkRecords, attachmentRecords, assetLinkRecords); err != nil {
			return err
		}
		dimensionRecords := noteDimensionCounts(notes)
		if len(dimensionRecords) > 0 {
			if err := bulkDB.WithContext(ctx).CreateInBatches(dimensionRecords, defaultIndexBatchSize).Error; err != nil {
				return err
			}
			counts.Dimensions = len(dimensionRecords)
		}
		vaultFiles, err := rebuildVaultObjectProjectionReturningFiles(bulkDB, root, notes)
		if err != nil {
			return err
		}
		folders, err := rebuildFolderProjectionWithFiles(bulkDB, root, notes, vaultFiles)
		if err != nil {
			return err
		}
		counts.Folders = folders
		if err := rebuildPropertyProjection(bulkDB, notes); err != nil {
			return err
		}
		if useBulkTableRebuild {
			if err := recreateProjectionIndexes(tx); err != nil {
				return err
			}
		}
		return updateVaultFingerprintMeta(tx, root, now)
	})
	if err != nil {
		return Counts{}, err
	}
	return counts, nil
}

func Refresh(root string, notes []domain.Note, opts RefreshOptions) (RefreshResult, error) {
	started := time.Now()
	syncResult, err := Sync(root, notes)
	result := RefreshResult{
		Scanned:        len(notes),
		Changed:        syncResult.Changed,
		Skipped:        syncResult.Skipped,
		Indexed:        syncResult.Created + syncResult.Changed + syncResult.Moved,
		Created:        syncResult.Created,
		Moved:          syncResult.Moved,
		Deleted:        syncResult.Deleted,
		Failed:         syncResult.Failed,
		Batches:        refreshBatchCount(len(notes), opts.BatchSize),
		DurationMillis: time.Since(started).Milliseconds(),
		IndexStatus:    "fresh",
	}
	if result.Failed > 0 {
		result.IndexStatus = "partial"
	}
	if err == nil {
		mutated := syncResult.Created+syncResult.Changed+syncResult.Moved+syncResult.Deleted > 0
		if db, openErr := open(root); openErr != nil {
			return result, openErr
		} else if migrateErr := migrate(db); migrateErr != nil {
			return result, migrateErr
		} else if rebuildErr := db.Transaction(func(tx *gorm.DB) error {
			ctx := context.Background()
			now := time.Now().UTC().Format(time.RFC3339)
			if err := upsertMeta(tx, "schema_version", SchemaVersion, now); err != nil {
				return err
			}
			needProps := mutated || metaValue(tx, "property_schema_version") != PropertySchemaVersion
			if err := upsertMeta(tx, "property_schema_version", PropertySchemaVersion, now); err != nil {
				return err
			}
			if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&FolderRecord{}).Error; err != nil {
				return err
			}
			vaultFiles, err := rebuildVaultObjectProjectionReturningFiles(tx, root, notes)
			if err != nil {
				return err
			}
			if _, err := rebuildFolderProjectionWithFiles(tx, root, notes, vaultFiles); err != nil {
				return err
			}
			if needProps {
				if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&PropertyDefinitionRecord{}).Error; err != nil {
					return err
				}
				if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&PropertyValueRecord{}).Error; err != nil {
					return err
				}
				if err := rebuildPropertyProjection(tx, notes); err != nil {
					return err
				}
			}
			return updateVaultFingerprintMeta(tx, root, now)
		}); rebuildErr != nil {
			return result, rebuildErr
		}
	}
	result.DurationMillis = time.Since(started).Milliseconds()
	return result, err
}

var ErrSkipNote = errors.New("skip note")

// RefreshIncremental performs an O(delta) incremental refresh using fswalk.Scan
// against the stored note_records (size, mtime_nano) snapshot, reading and
// parsing only added or modified Markdown files. Returns handled=false when the
// index does not yet have a usable stat baseline (caller falls back to Refresh).
func RefreshIncremental(root string, parseNote func(absPath, relPath string) (domain.Note, error)) (RefreshResult, bool, error) {
	started := time.Now()
	indexPath := filepath.Join(root, ".pinax", "index.sqlite")
	if _, err := os.Stat(indexPath); err != nil {
		return RefreshResult{}, false, nil
	}
	db, err := open(root)
	if err != nil {
		return RefreshResult{}, false, nil
	}
	if err := migrate(db); err != nil {
		return RefreshResult{}, false, nil
	}
	if metaValue(db, "schema_version") != SchemaVersion || metaValue(db, "property_schema_version") != PropertySchemaVersion {
		return RefreshResult{}, false, nil
	}
	ctx := context.Background()
	var existingRows []model.NoteRecord
	if err := db.WithContext(ctx).Find(&existingRows).Error; err != nil {
		return RefreshResult{}, false, nil
	}
	if len(existingRows) == 0 {
		return RefreshResult{}, false, nil
	}
	byPath := make(map[string]*model.NoteRecord, len(existingRows))
	byID := make(map[string]*model.NoteRecord, len(existingRows))
	hasStat := false
	for i := range existingRows {
		r := &existingRows[i]
		byPath[r.Path] = r
		if r.NoteID != "" {
			byID[r.NoteID] = r
		}
		if r.Size > 0 && r.ModifiedUnix > 0 {
			hasStat = true
		}
	}
	if !hasStat {
		return RefreshResult{}, false, nil
	}

	diff, err := fswalk.Scan(root, nil, fswalk.Options{
		SkipDir: func(rel string, d fs.DirEntry) bool {
			return strings.HasPrefix(d.Name(), ".") || d.Name() == "dist"
		},
		Match: func(rel string, _ fs.DirEntry) bool {
			return strings.EqualFold(filepath.Ext(rel), ".md")
		},
	})
	if err != nil {
		return RefreshResult{}, false, err
	}

	var changedMeta []fswalk.FileMeta
	skipped := 0
	for _, meta := range diff.Added {
		if rec, ok := byPath[meta.RelPath]; ok && rec.Size == meta.Size && rec.ModifiedUnix == meta.MtimeNano {
			skipped++
			continue
		}
		changedMeta = append(changedMeta, meta)
	}
	var deletedRecs []*model.NoteRecord
	for path, rec := range byPath {
		if _, ok := diff.Current[path]; !ok {
			deletedRecs = append(deletedRecs, rec)
		}
	}

	type parsedItem struct {
		meta fswalk.FileMeta
		note domain.Note
		err  error
	}
	parsed, err := fswalk.ProcessDelta(ctx, changedMeta, 0, func(_ context.Context, meta fswalk.FileMeta) (parsedItem, error) {
		n, parseErr := parseNote(meta.AbsPath, meta.RelPath)
		return parsedItem{meta: meta, note: n, err: parseErr}, nil
	})
	if err != nil {
		return RefreshResult{}, false, err
	}

	res := RefreshResult{
		Scanned:     len(diff.Added),
		Skipped:     skipped,
		Batches:     1,
		IndexStatus: "fresh",
	}
	var toUpdate []NoteUpdate
	var updateKinds []byte
	for _, item := range parsed {
		if errors.Is(item.err, ErrSkipNote) {
			continue
		}
		if item.err != nil || strings.TrimSpace(item.note.ID) == "" {
			res.Failed++
			res.FailedPaths = append(res.FailedPaths, item.meta.RelPath)
			continue
		}
		note := item.note
		if rec, ok := byPath[note.Path]; ok {
			if rec.SourceHash == noteSourceHash(note) {
				res.Skipped++
				continue
			}
			toUpdate = append(toUpdate, NoteUpdate{Note: note, ModifiedUnix: item.meta.MtimeNano, Size: item.meta.Size})
			updateKinds = append(updateKinds, 'c')
		} else if rec, ok := byID[note.ID]; ok && strings.TrimSpace(note.ID) != "" {
			toUpdate = append(toUpdate, NoteUpdate{OldPath: rec.Path, Note: note, ModifiedUnix: item.meta.MtimeNano, Size: item.meta.Size})
			updateKinds = append(updateKinds, 'm')
		} else {
			toUpdate = append(toUpdate, NoteUpdate{Note: note, ModifiedUnix: item.meta.MtimeNano, Size: item.meta.Size})
			updateKinds = append(updateKinds, 'n')
		}
	}
	if res.Failed > 0 {
		res.IndexStatus = "partial"
	}

	if len(toUpdate) > 0 || len(deletedRecs) > 0 {
		now := time.Now().UTC().Format(time.RFC3339)
		var resolverPtr *notelinks.ResolverSnapshot
		if len(deletedRecs) == 0 {
			allBodyOnly := true
			for i, upd := range toUpdate {
				if updateKinds[i] != 'c' {
					allBodyOnly = false
					break
				}
				if old := byPath[upd.Note.Path]; old == nil || old.Title != upd.Note.Title || old.NoteID != upd.Note.ID {
					allBodyOnly = false
					break
				}
			}
			if allBodyOnly {
				snap := resolverSnapshotFromRecords(existingRows)
				resolverPtr = &snap
			}
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			for i, upd := range toUpdate {
				oldRec := byPath[upd.Note.Path]
				if upd.OldPath != "" {
					oldRec = byPath[upd.OldPath]
				}
				var oldTags []string
				if oldRec != nil {
					var tagRows []TagRecord
					if err := tx.WithContext(ctx).Where("note_path = ?", oldRec.Path).Find(&tagRows).Error; err == nil {
						for _, tr := range tagRows {
							oldTags = append(oldTags, tr.Tag)
						}
					}
				}
				if _, err := updateNoteInTxWithResolver(tx, root, upd, resolverPtr); err != nil {
					return err
				}
				newRec := noteRecordFromDomain(upd.Note, upd.ModifiedUnix, upd.Size)
				if err := applyDimensionCountDelta(tx, oldRec, oldTags, &newRec, uniqueTags(upd.Note)); err != nil {
					return err
				}
				switch updateKinds[i] {
				case 'c':
					res.Changed++
				case 'm':
					res.Moved++
				case 'n':
					res.Created++
				}
			}
			for _, rec := range deletedRecs {
				var oldTags []string
				var tagRows []TagRecord
				if err := tx.WithContext(ctx).Where("note_path = ?", rec.Path).Find(&tagRows).Error; err == nil {
					for _, tr := range tagRows {
						oldTags = append(oldTags, tr.Tag)
					}
				}
				if err := deleteNoteInTx(tx, rec); err != nil {
					return err
				}
				if err := applyDimensionCountDelta(tx, rec, oldTags, nil, nil); err != nil {
					return err
				}
				res.Deleted++
			}
			return updateVaultFingerprintMeta(tx, root, now)
		}); err != nil {
			return res, true, err
		}
	}
	res.Indexed = res.Created + res.Changed + res.Moved
	res.DurationMillis = time.Since(started).Milliseconds()
	return res, true, nil
}

func buildRebuildRecords(root string, notes []domain.Note, linkResolver notelinks.ResolverSnapshot, statByPath map[string]fswalk.FileMeta) (
	[]*model.NoteRecord, []*model.NoteTextRecord, []*model.TagRecord, []*model.SearchTokenRecord,
	[]*model.LinkRecord, []*model.AttachmentRecord, []*model.AssetLinkRecord, Counts,
) {
	n := len(notes)
	noteRecords := make([]*model.NoteRecord, n)
	textRecords := make([]*model.NoteTextRecord, n)
	type perNoteLists struct {
		tags        []model.TagRecord
		tokens      []model.SearchTokenRecord
		links       []model.LinkRecord
		attachments []model.AttachmentRecord
		assetLinks  []model.AssetLinkRecord
	}
	perNote := make([]perNoteLists, n)
	buildOne := func(i int, statCache map[string]bool) {
		note := notes[i]
		var modNano, sz int64
		if meta, ok := statByPath[note.Path]; ok {
			modNano, sz = meta.MtimeNano, meta.Size
		}
		rec := noteRecordFromDomain(note, modNano, sz)
		noteRecords[i] = &rec
		textRecords[i] = &model.NoteTextRecord{ObjectID: note.ID, NotePath: note.Path, TitleText: note.Title, BodyText: note.Body, Excerpt: excerpt(note.Body), WordCount: len(tokens(note.Body))}
		utags := uniqueTags(note)
		tags := make([]model.TagRecord, len(utags))
		for j, tag := range utags {
			tags[j] = model.TagRecord{ObjectID: note.ID, NotePath: note.Path, Tag: tag}
		}
		ntokens := noteTokens(note)
		toks := make([]model.SearchTokenRecord, len(ntokens))
		for j, tk := range ntokens {
			toks[j] = model.SearchTokenRecord{ObjectID: note.ID, NotePath: note.Path, Token: tk.Token, Field: tk.Field, Count: tk.Count, Weight: tk.Weight}
		}
		nlinks := noteLinks(note, linkResolver)
		atts, alinks := noteAttachmentsAndAssetLinks(root, note, statCache)
		perNote[i] = perNoteLists{tags: tags, tokens: toks, links: nlinks, attachments: atts, assetLinks: alinks}
	}
	if n <= 32 {
		statCache := make(map[string]bool, n)
		for i := range notes {
			buildOne(i, statCache)
		}
	} else {
		workers := runtime.GOMAXPROCS(0)
		if workers > 8 {
			workers = 8
		}
		if workers < 1 {
			workers = 1
		}
		var wg sync.WaitGroup
		chunk := (n + workers - 1) / workers
		for w := 0; w < workers; w++ {
			start := w * chunk
			if start >= n {
				break
			}
			end := start + chunk
			if end > n {
				end = n
			}
			wg.Add(1)
			go func(lo, hi int) {
				defer wg.Done()
				statCache := make(map[string]bool, hi-lo)
				for i := lo; i < hi; i++ {
					buildOne(i, statCache)
				}
			}(start, end)
		}
		wg.Wait()
	}
	var counts Counts
	counts.Notes = n
	for i := range perNote {
		counts.Tags += len(perNote[i].tags)
		counts.Tokens += len(perNote[i].tokens)
		counts.Links += len(perNote[i].links)
		counts.Attachments += len(perNote[i].attachments)
	}
	tagRecords := make([]*model.TagRecord, 0, counts.Tags)
	tokenRecords := make([]*model.SearchTokenRecord, 0, counts.Tokens)
	linkRecords := make([]*model.LinkRecord, 0, counts.Links)
	attachmentRecords := make([]*model.AttachmentRecord, 0, counts.Attachments)
	assetLinkRecords := make([]*model.AssetLinkRecord, 0)
	for i := range perNote {
		for j := range perNote[i].tags {
			tagRecords = append(tagRecords, &perNote[i].tags[j])
		}
		for j := range perNote[i].tokens {
			tokenRecords = append(tokenRecords, &perNote[i].tokens[j])
		}
		for j := range perNote[i].links {
			linkRecords = append(linkRecords, &perNote[i].links[j])
		}
		for j := range perNote[i].attachments {
			attachmentRecords = append(attachmentRecords, &perNote[i].attachments[j])
		}
		for j := range perNote[i].assetLinks {
			assetLinkRecords = append(assetLinkRecords, &perNote[i].assetLinks[j])
		}
	}
	return noteRecords, textRecords, tagRecords, tokenRecords, linkRecords, attachmentRecords, assetLinkRecords, counts
}

var rebuildProjectionModels = []any{
	&model.NoteRecord{},
	&model.NoteTextRecord{},
	&model.TagRecord{},
	&model.LinkRecord{},
	&model.SearchTokenRecord{},
	&model.AttachmentRecord{},
	&model.AssetLinkRecord{},
	&model.VaultFileRecord{},
	&model.AssetRecord{},
	&model.FolderRecord{},
	&model.DimensionCountRecord{},
	&model.PropertyDefinitionRecord{},
	&model.PropertyValueRecord{},
	&model.TaskRecord{},
}

var bulkDeferredIndexModels = []any{
	&model.TagRecord{},
	&model.LinkRecord{},
	&model.SearchTokenRecord{},
	&model.PropertyValueRecord{},
}

func dropAndRecreateProjectionTables(tx *gorm.DB) error {
	if err := tx.Migrator().DropTable(rebuildProjectionModels...); err != nil {
		return err
	}
	if err := tx.AutoMigrate(rebuildProjectionModels...); err != nil {
		return err
	}
	for _, m := range bulkDeferredIndexModels {
		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(m); err != nil || stmt.Schema == nil {
			continue
		}
		for _, idx := range stmt.Schema.ParseIndexes() {
			if idx.Name != "" {
				_ = tx.Migrator().DropIndex(m, idx.Name)
			}
		}
	}
	return nil
}

func recreateProjectionIndexes(tx *gorm.DB) error {
	return tx.AutoMigrate(bulkDeferredIndexModels...)
}

func createIndexProjectionBatches(tx *gorm.DB, ctx context.Context, notes []*model.NoteRecord, texts []*model.NoteTextRecord, tags []*model.TagRecord, tokens []*model.SearchTokenRecord, links []*model.LinkRecord, attachments []*model.AttachmentRecord, assetLinks []*model.AssetLinkRecord) error {
	for _, batch := range []struct {
		n         int
		rows      any
		batchSize int
	}{
		{len(notes), notes, 35},
		{len(texts), texts, 100},
		{len(tags), tags, 120},
		{len(tokens), tokens, 50},
		{len(links), links, 40},
		{len(attachments), attachments, 60},
		{len(assetLinks), assetLinks, 40},
	} {
		if batch.n > 0 {
			if err := tx.WithContext(ctx).CreateInBatches(batch.rows, batch.batchSize).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func RefreshChanged(root string, notes []domain.Note, changed []domain.ChangedPath, opts RefreshOptions) (RefreshResult, error) {
	started := time.Now()
	result := RefreshResult{Scanned: len(changed), Batches: refreshBatchCount(len(changed), opts.BatchSize), IndexStatus: "fresh"}
	db, err := open(root)
	if err != nil {
		return result, err
	}
	if err := migrate(db); err != nil {
		return result, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := upsertMeta(db, "schema_version", SchemaVersion, now); err != nil {
		return result, err
	}
	if err := upsertMeta(db, "property_schema_version", PropertySchemaVersion, now); err != nil {
		return result, err
	}
	notesByPath := map[string]domain.Note{}
	for _, note := range notes {
		notesByPath[filepath.ToSlash(filepath.Clean(note.Path))] = note
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		mutated := false
		for _, candidate := range changed {
			path := filepath.ToSlash(filepath.Clean(candidate.Path))
			note, ok := notesByPath[path]
			if !ok {
				existing, found, lookupErr := firstNoteByPath(tx, path)
				if lookupErr != nil {
					result.Failed++
					result.FailedPaths = append(result.FailedPaths, path)
					result.IndexStatus = "partial"
					return lookupErr
				}
				if !found {
					continue
				}
				if err := deleteNoteInTx(tx, existing); err != nil {
					result.Failed++
					result.FailedPaths = append(result.FailedPaths, path)
					result.IndexStatus = "partial"
					return err
				}
				result.Deleted++
				mutated = true
				continue
			}
			update, err := updateNoteInTx(tx, root, NoteUpdate{Note: note, ModifiedUnix: candidate.ModifiedUnix, Size: candidate.SizeBytes})
			if err != nil {
				result.Failed++
				result.FailedPaths = append(result.FailedPaths, path)
				result.IndexStatus = "partial"
				return err
			}
			if update.Skipped {
				result.Skipped++
				continue
			}
			result.Changed++
			result.Indexed++
			mutated = true
		}
		if mutated {
			if err := rebuildDimensionCountsFromIndex(tx); err != nil {
				return err
			}
		}
		if err := rebuildVaultObjectProjection(tx, root, notes); err != nil {
			return err
		}
		return updateVaultFingerprintMeta(tx, root, now)
	})
	if err != nil {
		return result, err
	}
	result.DurationMillis = time.Since(started).Milliseconds()
	return result, nil
}

func refreshBatchCount(total, batchSize int) int {
	if total == 0 {
		return 0
	}
	if batchSize <= 0 {
		return 1
	}
	return (total + batchSize - 1) / batchSize
}

func rebuildPropertyProjection(tx *gorm.DB, notes []domain.Note) error {
	ctx := context.Background()
	rows := ExtractPropertyRows(notes)
	defs := InferPropertyDefinitions(rows)
	if len(defs) > 0 {
		defRecords := make([]PropertyDefinitionRecord, 0, len(defs))
		for _, def := range defs {
			defRecords = append(defRecords, PropertyDefinitionRecord{Name: def.Name, Type: string(def.Type), Source: def.Source, Count: def.Count, Samples: strings.Join(def.Samples, "\n")})
		}
		if err := tx.WithContext(ctx).CreateInBatches(defRecords, defaultIndexBatchSize).Error; err != nil {
			return err
		}
	}
	valRecords := make([]PropertyValueRecord, 0, len(rows)*4)
	for _, row := range rows {
		for _, value := range row.Values {
			valRecords = append(valRecords, PropertyValueRecord{ObjectID: row.Note.ID, NotePath: row.Note.Path, Name: value.Name, Type: string(value.Type), Raw: value.Raw, Value: value.String(), Source: value.Source})
		}
	}
	if len(valRecords) > 0 {
		return tx.WithContext(ctx).CreateInBatches(valRecords, defaultIndexBatchSize).Error
	}
	return nil
}

func Sync(root string, notes []domain.Note) (SyncResult, error) {
	if _, err := Init(root); err != nil {
		return SyncResult{}, err
	}
	db, err := open(root)
	if err != nil {
		return SyncResult{}, err
	}
	if err := migrate(db); err != nil {
		return SyncResult{}, err
	}
	var records []*model.NoteRecord
	if err := db.WithContext(context.Background()).Find(&records).Error; err != nil {
		return SyncResult{}, err
	}
	byPath := map[string]*model.NoteRecord{}
	byID := map[string]*model.NoteRecord{}
	for _, record := range records {
		byPath[record.Path] = record
		if strings.TrimSpace(record.NoteID) != "" {
			byID[record.NoteID] = record
		}
	}
	seen := map[string]bool{}
	result := SyncResult{}
	var toUpdate []NoteUpdate
	var updateKinds []byte // 'c'=changed, 'm'=moved, 'n'=created
	for _, note := range notes {
		seen[note.Path] = true
		hash := noteSourceHash(note)
		if record, ok := byPath[note.Path]; ok {
			if record.SourceHash == hash {
				result.Skipped++
				continue
			}
			toUpdate = append(toUpdate, NoteUpdate{Note: note})
			updateKinds = append(updateKinds, 'c')
			continue
		}
		if record, ok := byID[note.ID]; ok && strings.TrimSpace(note.ID) != "" {
			toUpdate = append(toUpdate, NoteUpdate{OldPath: record.Path, Note: note})
			updateKinds = append(updateKinds, 'm')
			seen[record.Path] = true
			continue
		}
		toUpdate = append(toUpdate, NoteUpdate{Note: note})
		updateKinds = append(updateKinds, 'n')
	}
	var toDelete []*model.NoteRecord
	for _, record := range records {
		if !seen[record.Path] {
			toDelete = append(toDelete, record)
		}
	}
	if len(toUpdate) > 0 || len(toDelete) > 0 {
		if err := db.Transaction(func(tx *gorm.DB) error {
			for i, upd := range toUpdate {
				if _, err := updateNoteInTx(tx, root, upd); err != nil {
					result.Failed++
					return err
				}
				switch updateKinds[i] {
				case 'c':
					result.Changed++
				case 'm':
					result.Moved++
				case 'n':
					result.Created++
				}
			}
			for _, rec := range toDelete {
				if err := deleteNoteInTx(tx, rec); err != nil {
					result.Failed++
					return err
				}
				result.Deleted++
			}
			return rebuildDimensionCountsFromIndex(tx)
		}); err != nil {
			return result, err
		}
		_ = updateVaultFingerprintMeta(db, root, "")
	}
	return result, nil
}

func updateNoteInTx(tx *gorm.DB, root string, update NoteUpdate) (IncrementalResult, error) {
	return updateNoteInTxWithResolver(tx, root, update, nil)
}

func updateNoteInTxWithResolver(tx *gorm.DB, root string, update NoteUpdate, cachedResolver *notelinks.ResolverSnapshot) (IncrementalResult, error) {
	note := update.Note
	hash := noteSourceHash(note)
	result := IncrementalResult{NotePath: note.Path}
	lookupPath := note.Path
	if strings.TrimSpace(update.OldPath) != "" {
		lookupPath = filepath.ToSlash(filepath.Clean(update.OldPath))
	}
	existing, existingFound, lookupErr := firstNoteByPath(tx, lookupPath)
	if lookupErr != nil {
		return IncrementalResult{}, lookupErr
	}
	if existingFound && existing.SourceHash == hash && existing.ModifiedUnix == update.ModifiedUnix && existing.Size == update.Size {
		result.Skipped = true
		return result, nil
	}
	oldKeys := map[string]bool{}
	if existingFound {
		oldKeys = linkTargetKeysFromRecord(*existing)
	}
	if update.OldPath != "" && update.OldPath != note.Path {
		if err := deleteNoteProjection(tx, update.OldPath, true); err != nil {
			return IncrementalResult{}, err
		}
	}
	record := noteRecordFromDomain(note, update.ModifiedUnix, update.Size)
	if err := tx.WithContext(context.Background()).Save(&record).Error; err != nil {
		return IncrementalResult{}, err
	}
	if err := replaceNoteProjectionWithResolver(tx, root, note, cachedResolver); err != nil {
		return IncrementalResult{}, err
	}
	identityUnchanged := existingFound && existing.Path == record.Path && existing.Title == record.Title && existing.NoteID == record.NoteID
	if !identityUnchanged {
		keys := mergeLinkTargetKeys(oldKeys, linkTargetKeysFromRecord(record))
		if err := reclassifyAffectedLinkEdges(tx, keys, note.Path); err != nil {
			return IncrementalResult{}, err
		}
	}
	result.Parsed = 1
	result.Indexed = 1
	return result, nil
}

func deleteNoteInTx(tx *gorm.DB, existing *model.NoteRecord) error {
	keys := linkTargetKeysFromRecord(*existing)
	if err := deleteNoteProjection(tx, existing.Path, true); err != nil {
		return err
	}
	return reclassifyAffectedLinkEdges(tx, keys, "")
}

func UpdateNote(root string, update NoteUpdate) (IncrementalResult, error) {
	db, err := open(root)
	if err != nil {
		return IncrementalResult{}, err
	}
	if err := migrate(db); err != nil {
		return IncrementalResult{}, err
	}
	return updateNoteWithDB(db, root, update)
}

func updateNoteWithDB(db *gorm.DB, root string, update NoteUpdate) (IncrementalResult, error) {
	note := update.Note
	hash := noteSourceHash(note)
	result := IncrementalResult{NotePath: note.Path}
	lookupPath := note.Path
	if strings.TrimSpace(update.OldPath) != "" {
		lookupPath = filepath.ToSlash(filepath.Clean(update.OldPath))
	}
	existing, existingFound, lookupErr := firstNoteByPath(db, lookupPath)
	if lookupErr != nil {
		return IncrementalResult{}, lookupErr
	}
	if existingFound && existing.SourceHash == hash && existing.ModifiedUnix == update.ModifiedUnix && existing.Size == update.Size {
		result.Skipped = true
		return result, nil
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		oldKeys := map[string]bool{}
		var oldTags []string
		if existingFound {
			oldKeys = linkTargetKeysFromRecord(*existing)
			var tagRows []TagRecord
			if err := tx.WithContext(context.Background()).Where("note_path = ?", existing.Path).Find(&tagRows).Error; err == nil {
				for _, tr := range tagRows {
					oldTags = append(oldTags, tr.Tag)
				}
			}
		}
		if update.OldPath != "" && update.OldPath != note.Path {
			if err := deleteNoteProjection(tx, update.OldPath, true); err != nil {
				return err
			}
		}
		record := noteRecordFromDomain(note, update.ModifiedUnix, update.Size)
		if err := tx.WithContext(context.Background()).Save(&record).Error; err != nil {
			return err
		}
		if err := replaceNoteProjection(tx, root, note); err != nil {
			return err
		}
		keys := mergeLinkTargetKeys(oldKeys, linkTargetKeysFromRecord(record))
		if err := reclassifyAffectedLinkEdges(tx, keys, note.Path); err != nil {
			return err
		}
		return applyDimensionCountDelta(tx, existing, oldTags, &record, uniqueTags(note))
	})
	if err != nil {
		return IncrementalResult{}, err
	}
	result.Parsed = 1
	result.Indexed = 1
	return result, nil
}

func applyDimensionCountDelta(tx *gorm.DB, oldRec *model.NoteRecord, oldTags []string, newRec *model.NoteRecord, newTags []string) error {
	ctx := context.Background()
	type dimKey struct{ dim, val string }
	deltas := map[dimKey]int{}
	addRec := func(rec *model.NoteRecord, tags []string, sign int) {
		if rec == nil {
			return
		}
		deltas[dimKey{"group", rec.Group}] += sign
		deltas[dimKey{"folder", rec.Folder}] += sign
		deltas[dimKey{"kind", rec.Kind}] += sign
		deltas[dimKey{"status", rec.Status}] += sign
		for _, t := range tags {
			deltas[dimKey{"tag", t}] += sign
		}
	}
	addRec(oldRec, oldTags, -1)
	addRec(newRec, newTags, +1)
	for k, d := range deltas {
		if d == 0 {
			continue
		}
		var row DimensionCountRecord
		err := tx.WithContext(ctx).Where("dimension = ? AND value = ?", k.dim, k.val).First(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if d > 0 {
				if err := tx.WithContext(ctx).Create(&DimensionCountRecord{Dimension: k.dim, Value: k.val, Count: d}).Error; err != nil {
					return err
				}
			}
			continue
		}
		if err != nil {
			return err
		}
		next := row.Count + d
		if next <= 0 {
			if err := tx.WithContext(ctx).Where("dimension = ? AND value = ?", k.dim, k.val).Delete(&DimensionCountRecord{}).Error; err != nil {
				return err
			}
		} else {
			if err := tx.WithContext(ctx).Model(&DimensionCountRecord{}).Where("dimension = ? AND value = ?", k.dim, k.val).Update("count", next).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func DeleteNote(root string, del NoteDelete) (IncrementalResult, error) {
	db, err := open(root)
	if err != nil {
		return IncrementalResult{}, err
	}
	if err := migrate(db); err != nil {
		return IncrementalResult{}, err
	}
	res, err := deleteNoteWithDB(db, del.Path)
	if err == nil {
		_ = updateVaultFingerprintMeta(db, root, "")
	}
	return res, err
}

func deleteNoteWithDB(db *gorm.DB, path string) (IncrementalResult, error) {
	path = filepath.ToSlash(filepath.Clean(path))
	result := IncrementalResult{NotePath: path}
	err := db.Transaction(func(tx *gorm.DB) error {
		existing, found, lookupErr := firstNoteByPath(tx, path)
		if lookupErr != nil {
			return lookupErr
		}
		if !found {
			return nil
		}
		keys := linkTargetKeysFromRecord(*existing)
		if err := deleteNoteProjection(tx, path, true); err != nil {
			return err
		}
		if err := reclassifyAffectedLinkEdges(tx, keys, ""); err != nil {
			return err
		}
		return rebuildDimensionCountsFromIndex(tx)
	})
	if err != nil {
		return IncrementalResult{}, err
	}
	result.Indexed = 1
	return result, nil
}

func firstNoteByPath(db *gorm.DB, path string) (*model.NoteRecord, bool, error) {
	var record model.NoteRecord
	if err := db.WithContext(context.Background()).Where("path = ?", path).First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &record, true, nil
}

func ReplaceAssetProjection(root string, assets []domain.Asset) error {
	db, err := open(root)
	if err != nil {
		return err
	}
	if err := migrate(db); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return db.Transaction(func(tx *gorm.DB) error {
		ctx := context.Background()
		if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&AssetRecord{}).Error; err != nil {
			return err
		}
		if err := upsertMeta(tx, "schema_version", SchemaVersion, now); err != nil {
			return err
		}
		if err := upsertMeta(tx, "property_schema_version", PropertySchemaVersion, now); err != nil {
			return err
		}
		if len(assets) > 0 {
			rows := make([]*AssetRecord, len(assets))
			for i, asset := range assets {
				rows[i] = assetRecordFromDomain(asset)
			}
			if err := tx.WithContext(ctx).CreateInBatches(rows, defaultIndexBatchSize).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func ListAssets(root string) ([]domain.Asset, Status, error) {
	status, ok, err := assetProjectionReady(root)
	if err != nil || !ok {
		return nil, status, err
	}
	db, err := open(root)
	if err != nil {
		return nil, Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, err
	}
	var records []AssetRecord
	if err := db.WithContext(context.Background()).Order("path").Find(&records).Error; err != nil {
		return nil, status, err
	}
	assets := make([]domain.Asset, 0, len(records))
	for _, record := range records {
		assets = append(assets, assetRecordToDomain(record))
	}
	return assets, status, nil
}

func FindAsset(root, ref string) (domain.Asset, Status, error) {
	assets, status, err := ListAssets(root)
	if err != nil {
		return domain.Asset{}, status, err
	}
	ref = strings.TrimSpace(filepath.ToSlash(ref))
	for _, asset := range assets {
		if asset.ID == ref || asset.Path == ref || asset.Filename == ref || asset.Stem == ref {
			return asset, status, nil
		}
	}
	return domain.Asset{}, status, os.ErrNotExist
}

func assetProjectionReady(root string) (Status, bool, error) {
	if _, err := os.Stat(filepath.Join(root, ".pinax", "index.sqlite")); err != nil {
		if os.IsNotExist(err) {
			return Status{Status: "missing", Path: indexRelPath()}, false, nil
		}
		return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, false, err
	}
	db, err := open(root)
	if err != nil {
		return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, false, err
	}
	if err := migrate(db); err != nil {
		return Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, false, err
	}
	schema := metaValue(db, "schema_version")
	if schema != SchemaVersion {
		if schema == "" {
			schema = "missing"
		}
		return Status{Status: "stale", Path: indexRelPath(), SchemaVersion: schema, Evidence: []string{"schema_version=" + schema}}, false, nil
	}
	return Status{Status: "fresh", Path: indexRelPath(), SchemaVersion: schema}, true, nil
}

func assetRecordFromDomain(asset domain.Asset) *AssetRecord {
	return &AssetRecord{ObjectID: asset.ObjectID, Path: asset.Path, AssetID: asset.ID, Filename: asset.Filename, Stem: asset.Stem, Extension: asset.Extension, MediaType: asset.MediaType, Size: asset.Size, ModifiedUnix: asset.ModifiedUnix, Width: asset.Width, Height: asset.Height, SHA256: asset.SHA256, ManagedStatus: asset.ManagedStatus, CreatedAt: asset.CreatedAt, UpdatedAt: asset.UpdatedAt}
}

func assetRecordToDomain(record AssetRecord) domain.Asset {
	return domain.Asset{ObjectID: record.ObjectID, ID: record.AssetID, Path: record.Path, Filename: record.Filename, Stem: record.Stem, Extension: record.Extension, MediaType: record.MediaType, Size: record.Size, ModifiedUnix: record.ModifiedUnix, Width: record.Width, Height: record.Height, SHA256: record.SHA256, ManagedStatus: domain.ManagedStatus(record.ManagedStatus), CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt}
}

func ListAssetLinks(root string) ([]AssetLinkRecord, Status, error) {
	status, ok, err := assetProjectionReady(root)
	if err != nil || !ok {
		return nil, status, err
	}
	db, err := open(root)
	if err != nil {
		return nil, Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, err
	}
	out := []AssetLinkRecord{}
	if err := db.WithContext(context.Background()).Order("source_path, line, asset_path").Find(&out).Error; err != nil {
		return nil, status, err
	}
	return out, status, nil
}

func ListVaultFiles(root string) ([]VaultFileRecord, Status, error) {
	status, ok, err := assetProjectionReady(root)
	if err != nil || !ok {
		return nil, status, err
	}
	db, err := open(root)
	if err != nil {
		return nil, Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, err
	}
	out := []VaultFileRecord{}
	if err := db.WithContext(context.Background()).Order("path").Find(&out).Error; err != nil {
		return nil, status, err
	}
	return out, status, nil
}

func ListFolders(root string) ([]FolderRecord, Status, error) {
	status, ok, err := assetProjectionReady(root)
	if err != nil || !ok {
		return nil, status, err
	}
	db, err := open(root)
	if err != nil {
		return nil, Status{Status: "unreadable", Path: indexRelPath(), Evidence: []string{err.Error()}}, err
	}
	out := []FolderRecord{}
	if err := db.WithContext(context.Background()).Order("path").Find(&out).Error; err != nil {
		return nil, status, err
	}
	return out, status, nil
}

func rebuildVaultObjectProjection(tx *gorm.DB, root string, notes []domain.Note) error {
	_, err := rebuildVaultObjectProjectionReturningFiles(tx, root, notes)
	return err
}

func rebuildVaultObjectProjectionReturningFiles(tx *gorm.DB, root string, notes []domain.Note) ([]VaultFileRecord, error) {
	ctx := context.Background()
	if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&VaultFileRecord{}).Error; err != nil {
		return nil, err
	}
	if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&AssetRecord{}).Error; err != nil {
		return nil, err
	}
	registeredPaths := registeredNotePaths(notes)
	files, err := scanVaultFiles(root, registeredPaths)
	if err != nil {
		return nil, err
	}
	assets := make([]AssetRecord, 0)
	for i := range files {
		if files[i].ObjectKind == string(domain.VaultObjectKindAsset) {
			assets = append(assets, vaultFileAssetRecord(files[i]))
		}
	}
	if len(files) > 0 {
		if err := tx.WithContext(ctx).CreateInBatches(files, defaultIndexBatchSize).Error; err != nil {
			return nil, err
		}
	}
	if len(assets) > 0 {
		if err := tx.WithContext(ctx).CreateInBatches(assets, defaultIndexBatchSize).Error; err != nil {
			return nil, err
		}
	}
	return files, nil
}

func rebuildFolderProjectionWithFiles(tx *gorm.DB, root string, notes []domain.Note, files []VaultFileRecord) (int, error) {
	ctx := context.Background()
	if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&FolderRecord{}).Error; err != nil {
		return 0, err
	}
	folders, err := scanFolderRecordsWithFiles(root, notes, files)
	if err != nil {
		return 0, err
	}
	if len(folders) > 0 {
		if err := tx.WithContext(ctx).CreateInBatches(folders, defaultIndexBatchSize).Error; err != nil {
			return 0, err
		}
	}
	return len(folders), nil
}

func scanFolderRecordsWithFiles(root string, notes []domain.Note, files []VaultFileRecord) ([]FolderRecord, error) {
	folders, err := loadRegisteredFolderRecords(root)
	if err != nil {
		return nil, err
	}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !entry.IsDir() {
			return nil
		}
		if rel == ".pinax" || rel == ".git" {
			return filepath.SkipDir
		}
		record := folders[rel]
		record.Path = rel
		record.Exists = true
		record.Empty = indexDirIsEmpty(path)
		record.Depth = indexFolderDepth(rel)
		if record.ManagedStatus == "" {
			record.ManagedStatus = string(domain.ManagedStatusAdoptable)
		}
		folders[rel] = record
		return nil
	}); err != nil {
		return nil, err
	}
	if files == nil {
		registeredPaths := registeredNotePaths(notes)
		files, err = scanVaultFiles(root, registeredPaths)
		if err != nil {
			return nil, err
		}
	}
	for _, note := range notes {
		for path, record := range folders {
			if indexFolderContainsPath(path, note.Path) {
				record.NoteCount++
				folders[path] = record
			}
		}
	}
	for _, file := range files {
		if file.ObjectKind != string(domain.VaultObjectKindAsset) {
			continue
		}
		for path, record := range folders {
			if indexFolderContainsPath(path, file.Path) {
				record.AssetCount++
				folders[path] = record
			}
		}
	}
	records := make([]FolderRecord, 0, len(folders))
	for _, record := range folders {
		if record.Path == "" {
			continue
		}
		if record.ManagedStatus == "" {
			record.ManagedStatus = string(domain.ManagedStatusAdoptable)
		}
		if record.Purpose == "" {
			record.Purpose = inferIndexFolderPurpose(record)
		}
		record.Depth = indexFolderDepth(record.Path)
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Path < records[j].Path })
	return records, nil
}

func loadRegisteredFolderRecords(root string) (map[string]FolderRecord, error) {
	folders := map[string]FolderRecord{}
	b, err := os.ReadFile(filepath.Join(root, ".pinax", "folders.json"))
	if errors.Is(err, os.ErrNotExist) {
		return folders, nil
	}
	if err != nil {
		return folders, err
	}
	registry := domain.FolderRegistry{}
	if err := json.Unmarshal(b, &registry); err != nil {
		return folders, err
	}
	for _, folder := range registry.Folders {
		path := strings.Trim(filepath.ToSlash(folder.Path), "/")
		if path == "" || path == "." || strings.HasPrefix(path, "../") || strings.Contains(path, "/../") {
			continue
		}
		status := string(folder.ManagedStatus)
		if status == "" {
			status = string(domain.ManagedStatusManaged)
		}
		folders[path] = FolderRecord{Path: path, Purpose: string(folder.Purpose), ManagedStatus: status, CreatedAt: folder.CreatedAt, UpdatedAt: folder.UpdatedAt, Depth: indexFolderDepth(path)}
	}
	return folders, nil
}

func inferIndexFolderPurpose(record FolderRecord) string {
	if record.NoteCount > 0 || record.Path == "notes" || strings.HasPrefix(record.Path, "notes/") {
		return string(domain.FolderPurposeNotes)
	}
	if record.AssetCount > 0 || record.Path == "assets" || strings.HasPrefix(record.Path, "assets/") {
		return string(domain.FolderPurposeAssets)
	}
	return string(domain.FolderPurposeGeneric)
}

func indexFolderDepth(path string) int {
	path = strings.Trim(filepath.ToSlash(path), "/")
	if path == "" {
		return 0
	}
	return strings.Count(path, "/") + 1
}

func indexFolderContainsPath(folderPath, objectPath string) bool {
	folderPath = strings.Trim(filepath.ToSlash(folderPath), "/")
	objectPath = strings.Trim(filepath.ToSlash(objectPath), "/")
	return objectPath == folderPath || strings.HasPrefix(objectPath, folderPath+"/")
}

func indexDirIsEmpty(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}

func registeredNotePaths(notes []domain.Note) map[string]string {
	paths := map[string]string{}
	for _, note := range notes {
		path := strings.TrimSpace(filepath.ToSlash(note.Path))
		if path != "" {
			paths[path] = note.ID
		}
	}
	return paths
}

func scanVaultFiles(root string, registeredPaths map[string]string) ([]VaultFileRecord, error) {
	if _, err := os.Stat(root); err != nil {
		return []VaultFileRecord{}, err
	}
	diff, err := fswalk.Scan(root, nil, fswalk.Options{
		SkipDir: func(rel string, _ fs.DirEntry) bool {
			return rel == ".pinax" || rel == ".git"
		},
	})
	if err != nil {
		return nil, err
	}
	records := make([]VaultFileRecord, 0, len(diff.Added))
	for _, meta := range diff.Added {
		records = append(records, vaultFileRecordFromMeta(meta, registeredPaths))
	}
	return records, nil
}

func vaultFileRecordFromMeta(meta fswalk.FileMeta, registeredPaths map[string]string) VaultFileRecord {
	rel := meta.RelPath
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(rel)), ".")
	kind := string(domain.VaultObjectKindFile)
	if ext == "md" {
		kind = string(domain.VaultObjectKindNote)
	} else if ext != "" {
		kind = string(domain.VaultObjectKindAsset)
	}
	filename := filepath.Base(rel)
	managedStatus := string(domain.ManagedStatusUnmanaged)
	objectID := registeredPaths[rel]
	if objectID != "" {
		managedStatus = string(domain.ManagedStatusRegistered)
	}
	return VaultFileRecord{ObjectID: objectID, Path: rel, Filename: filename, Stem: strings.TrimSuffix(filename, filepath.Ext(filename)), Extension: ext, MediaType: mediaType(rel), Size: meta.Size, ModifiedUnix: meta.MtimeNano / int64(time.Second), ObjectKind: kind, ManagedStatus: managedStatus}
}

func vaultFileAssetRecord(file VaultFileRecord) AssetRecord {
	return AssetRecord{ObjectID: file.ObjectID, Path: file.Path, Filename: file.Filename, Stem: file.Stem, Extension: file.Extension, MediaType: file.MediaType, Size: file.Size, ModifiedUnix: file.ModifiedUnix, ManagedStatus: file.ManagedStatus}
}

func Search(root string, req SearchRequest) (SearchResult, error) {
	db, err := open(root)
	if err != nil {
		return SearchResult{}, err
	}
	if !indexSchemaReadyFast(db) {
		if err := migrate(db); err != nil {
			return SearchResult{}, err
		}
	}
	return searchWithDB(db, req)
}

func searchWithDB(db *gorm.DB, req SearchRequest) (SearchResult, error) {
	ctx := context.Background()
	queryTokens := searchTokens(req.Query)
	tokenMatches := map[string]indexedTokenMatch{}
	if strings.TrimSpace(req.Query) != "" {
		matches, err := indexedTokenMatchesForQuery(db, ctx, queryTokens)
		if err != nil {
			return SearchResult{}, err
		}
		tokenMatches = matches
		if len(tokenMatches) == 0 {
			return SearchResult{Engine: "index", IndexStatus: "fresh", Total: 0, Returned: 0, Results: []ResultItem{}}, nil
		}
	}
	noteQuery := db.WithContext(ctx).Where("is_system = ?", false)
	if len(tokenMatches) > 0 {
		noteQuery = noteQuery.Where("object_id IN ?", indexedMatchObjectIDs(tokenMatches))
	}
	if req.Folder != "" {
		noteQuery = noteQuery.Where("folder = ?", req.Folder)
	}
	if req.Kind != "" {
		noteQuery = noteQuery.Where("kind = ?", req.Kind)
	}
	if req.Status != "" {
		noteQuery = noteQuery.Where("status = ?", req.Status)
	}
	var records []NoteRecord
	if err := noteQuery.Find(&records).Error; err != nil {
		return SearchResult{}, err
	}
	objectIDs := noteRecordObjectIDs(records)
	tagRows, err := findTagsForObjectIDs(db, ctx, objectIDs)
	if err != nil {
		return SearchResult{}, err
	}
	textRows, err := findTextsForObjectIDs(db, ctx, objectIDs)
	if err != nil {
		return SearchResult{}, err
	}
	linkRows, err := findLinksForObjectIDs(db, ctx, objectIDs)
	if err != nil {
		return SearchResult{}, err
	}
	attachmentRows, err := findAttachmentsForObjectIDs(db, ctx, objectIDs)
	if err != nil {
		return SearchResult{}, err
	}
	tagsByObjectID := map[string][]string{}
	for _, tag := range tagRows {
		tagsByObjectID[tag.ObjectID] = append(tagsByObjectID[tag.ObjectID], tag.Tag)
	}
	textByObjectID := map[string]NoteTextRecord{}
	for _, text := range textRows {
		textByObjectID[text.ObjectID] = *text
	}
	linksByObjectID := map[string][]LinkRecord{}
	for _, link := range linkRows {
		linksByObjectID[link.SourceObjectID] = append(linksByObjectID[link.SourceObjectID], *link)
	}
	attachmentsByObjectID := map[string][]AttachmentRecord{}
	for _, attachment := range attachmentRows {
		attachmentsByObjectID[attachment.ObjectID] = append(attachmentsByObjectID[attachment.ObjectID], *attachment)
	}
	items := make([]ResultItem, 0)
	queryText := strings.ToLower(strings.TrimSpace(req.Query))
	for _, record := range records {
		if !recordMatchesFilters(record, tagsByObjectID[record.ObjectID], linksByObjectID[record.ObjectID], attachmentsByObjectID[record.ObjectID], req) {
			continue
		}
		text := textByObjectID[record.ObjectID]
		score, fields := scoreIndexedRecord(record, text, tagsByObjectID[record.ObjectID], queryText, tokenMatches[record.ObjectID])
		if queryText != "" && score == 0 {
			continue
		}
		item := ResultItem{Note: domain.Note{ID: record.NoteID, Title: record.Title, Path: record.Path, Tags: tagsByObjectID[record.ObjectID], Project: record.Project, Folder: record.Folder, Kind: record.Kind, Status: record.Status, CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt}, Score: score, MatchedFields: fields, Snippet: snippet(text, queryText), LinkCount: len(linksByObjectID[record.ObjectID]), AttachmentCount: len(attachmentsByObjectID[record.ObjectID])}
		if req.IncludeTrustSignals {
			item.Trust = record.TrustTier
			item.Fresh = noteRecordFreshness(record.StaleAfter)
		}
		items = append(items, item)
	}
	sortResults(items, req.Sort)
	total := len(items)
	limit := req.Limit
	if limit <= 0 || limit > total {
		limit = total
	}
	items = items[:limit]
	return SearchResult{Engine: "index", IndexStatus: "fresh", Total: total, Returned: len(items), Results: items}, nil
}

// noteRecordFreshness 从缓存的 stale_after 列推导新鲜度（消费时判定，不落盘派生结果）。
func noteRecordFreshness(staleAfter string) string {
	deadline := strings.TrimSpace(staleAfter)
	if deadline == "" {
		return domain.FreshnessFresh
	}
	parsed, err := time.Parse(time.RFC3339, deadline)
	if err != nil {
		return domain.FreshnessFresh
	}
	if !time.Now().UTC().Before(parsed) {
		return domain.FreshnessStale
	}
	return domain.FreshnessFresh
}

type indexedTokenMatch struct {
	Score  int
	Fields map[string]bool
	Tokens map[string]bool
}

func searchTokens(query string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, token := range tokens(query) {
		if token == "" || seen[token] {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}

type tokenLookup struct {
	token string
	like  bool
}

func rebuildDimensionCountsFromIndex(tx *gorm.DB) error {
	ctx := context.Background()
	if err := tx.WithContext(ctx).Session(globalUpdate()).Delete(&DimensionCountRecord{}).Error; err != nil {
		return err
	}
	var records []NoteRecord
	if err := tx.WithContext(ctx).Find(&records).Error; err != nil {
		return err
	}
	var tagRows []TagRecord
	if err := tx.WithContext(ctx).Find(&tagRows).Error; err != nil {
		return err
	}
	counts := map[string]map[string]int{"tag": {}, "group": {}, "folder": {}, "kind": {}, "status": {}}
	for _, tag := range tagRows {
		counts["tag"][tag.Tag]++
	}
	for _, record := range records {
		counts["group"][record.Group]++
		counts["folder"][record.Folder]++
		counts["kind"][record.Kind]++
		counts["status"][record.Status]++
	}
	dimensions := make([]DimensionCountRecord, 0)
	for dimension, values := range counts {
		for value, count := range values {
			dimensions = append(dimensions, DimensionCountRecord{Dimension: dimension, Value: value, Count: count})
		}
	}
	sort.Slice(dimensions, func(i, j int) bool {
		if dimensions[i].Dimension == dimensions[j].Dimension {
			return dimensions[i].Value < dimensions[j].Value
		}
		return dimensions[i].Dimension < dimensions[j].Dimension
	})
	if len(dimensions) > 0 {
		if err := tx.WithContext(ctx).CreateInBatches(dimensions, defaultIndexBatchSize).Error; err != nil {
			return err
		}
	}
	return nil
}

func indexRelPath() string {
	return filepath.ToSlash(filepath.Join(".pinax", "index.sqlite"))
}

type tokenRecord struct {
	Token  string
	Field  string
	Count  int
	Weight int
}
