package index

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/index/model"
	"github.com/yeisme/pinax/internal/notelinks"
	"gorm.io/gorm"
)

func reclassifyAffectedLinkEdges(tx *gorm.DB, targetKeys map[string]bool, changedPath string) error {
	if len(targetKeys) == 0 {
		return nil
	}
	ctx := context.Background()
	var probe []model.LinkRecord
	if err := tx.WithContext(ctx).Limit(1).Find(&probe).Error; err != nil {
		return err
	}
	if len(probe) == 0 {
		return nil
	}
	var linkRows []model.LinkRecord
	if err := tx.WithContext(ctx).Find(&linkRows).Error; err != nil {
		return err
	}
	affected := map[string]bool{}
	for _, link := range linkRows {
		if linkMatchesTargetKeys(link, targetKeys) {
			affected[link.NotePath] = true
		}
	}
	if len(affected) == 0 {
		return nil
	}
	var records []NoteRecord
	if err := tx.WithContext(ctx).Find(&records).Error; err != nil {
		return err
	}
	var changed *model.NoteRecord
	for i := range records {
		if records[i].Path == changedPath {
			changed = &records[i]
		}
	}
	resolver := resolverSnapshotFromRecords(records)
	paths := make([]string, 0, len(affected))
	for path := range affected {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		note, ok, lookupErr := indexedNoteForLinkRebuild(tx, path)
		if lookupErr != nil {
			return lookupErr
		}
		if !ok {
			continue
		}
		var previousRows []model.LinkRecord
		if err := tx.WithContext(ctx).Where("note_path = ?", path).Find(&previousRows).Error; err != nil {
			return err
		}
		previous := map[string]*model.LinkRecord{}
		for i := range previousRows {
			previous[linkEdgeKey(previousRows[i])] = &previousRows[i]
		}
		if err := tx.WithContext(ctx).Where("note_path = ?", path).Delete(&model.LinkRecord{}).Error; err != nil {
			return err
		}
		for _, link := range noteLinks(note, resolver) {
			if changed != nil && link.Status != string(domain.LinkStatusResolved) {
				if old := previous[linkEdgeKey(link)]; old != nil && old.TargetObjectID == changed.ObjectID {
					link.TargetObjectID = changed.ObjectID
					link.TargetNoteID = changed.NoteID
					link.TargetPath = changed.Path
					link.TargetTitle = changed.Title
					link.Status = string(domain.LinkStatusResolved)
					link.Broken = false
					link.Evidence = "preserved by object_id; link rewrite review required"
				}
			}
			if err := tx.WithContext(ctx).Create(&link).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func linkEdgeKey(link LinkRecord) string {
	return link.Kind + "\x00" + link.TargetRaw + "\x00" + link.TargetAlias + "\x00" + link.TargetHeading
}

func LinksByTargetObjectID(root, objectID string) ([]LinkRecord, error) {
	db, err := open(root)
	if err != nil {
		return nil, err
	}
	if err := migrate(db); err != nil {
		return nil, err
	}
	links := []LinkRecord{}
	if err := db.WithContext(context.Background()).Where("target_object_id = ?", strings.TrimSpace(objectID)).Order("note_path, line").Find(&links).Error; err != nil {
		return nil, err
	}
	return links, nil
}

func indexedNoteForLinkRebuild(tx *gorm.DB, path string) (domain.Note, bool, error) {
	ctx := context.Background()
	var record model.NoteRecord
	if err := tx.WithContext(ctx).Where("path = ?", path).First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return domain.Note{}, false, nil
		}
		return domain.Note{}, false, err
	}
	var text model.NoteTextRecord
	err := tx.WithContext(ctx).Where("note_path = ?", path).First(&text).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Note{}, false, err
	}
	return domain.Note{ID: record.NoteID, Title: record.Title, Path: record.Path, Body: text.BodyText, Project: record.Project, Folder: record.Folder, Kind: record.Kind, Status: record.Status, CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt}, true, nil
}

func linkMatchesTargetKeys(link LinkRecord, targetKeys map[string]bool) bool {
	for _, value := range []string{link.Target, link.TargetRaw, link.TargetPath, link.TargetNoteID, link.TargetTitle} {
		if targetKeys[normalizeLinkTargetKey(value)] {
			return true
		}
	}
	return false
}

func mergeLinkTargetKeys(groups ...map[string]bool) map[string]bool {
	merged := map[string]bool{}
	for _, group := range groups {
		for key := range group {
			if key != "" {
				merged[key] = true
			}
		}
	}
	return merged
}

func linkTargetKeysFromRecord(record NoteRecord) map[string]bool {
	keys := map[string]bool{}
	for _, value := range []string{record.Title, record.NoteID, record.Path, strings.TrimSuffix(filepath.Base(record.Path), filepath.Ext(record.Path))} {
		key := normalizeLinkTargetKey(value)
		if key != "" {
			keys[key] = true
		}
	}
	return keys
}

func normalizeLinkTargetKey(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "." {
		return ""
	}
	value = filepath.ToSlash(filepath.Clean(value))
	if value == "." {
		return ""
	}
	return strings.ToLower(value)
}

func noteLinks(note domain.Note, resolver notelinks.ResolverSnapshot) []LinkRecord {
	rawLinks := notelinks.ParseNoteLinks(note.Body)
	links := make([]LinkRecord, 0, len(rawLinks))
	for _, raw := range rawLinks {
		resolved := notelinks.ResolveLinkTarget(note, raw, resolver).Link
		links = append(links, linkRecordFromDomainLink(note, resolved))
	}
	return links
}

func linkRecordFromDomainLink(note domain.Note, link domain.NoteLink) LinkRecord {
	return LinkRecord{
		SourceObjectID: note.ID,
		TargetObjectID: link.TargetObjectID,
		NotePath:       note.Path,
		SourceNoteID:   link.SourceNoteID,
		Target:         link.Target,
		TargetPath:     link.TargetPath,
		Kind:           link.Kind,
		Broken:         link.Broken,
		TargetNoteID:   link.TargetNoteID,
		TargetTitle:    link.TargetTitle,
		TargetRaw:      link.TargetRaw,
		TargetAlias:    link.TargetAlias,
		TargetHeading:  link.TargetHeading,
		Status:         link.Status,
		Line:           link.Line,
		Evidence:       link.Evidence,
	}
}

func resolverSnapshotFromRecords(records []NoteRecord) notelinks.ResolverSnapshot {
	notes := make([]domain.Note, 0, len(records))
	for _, record := range records {
		notes = append(notes, domain.Note{ID: record.NoteID, Title: record.Title, Path: record.Path, Project: record.Project, Folder: record.Folder, Kind: record.Kind, Status: record.Status, CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt})
	}
	return notelinks.BuildResolverSnapshot(notes)
}
