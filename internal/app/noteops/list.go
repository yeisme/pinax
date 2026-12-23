package noteops

import (
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/domain"
)

type ListRequest struct {
	Project, Group, Folder, Kind, Status, CreatedAfter, UpdatedAfter, UpdatedBefore, PathPrefix string
	Tags                                                                                        []string
}

var inlineTagPattern = regexp.MustCompile(`(^|\s)#([\pL\pN_/-]+)`)

func MatchesList(note domain.Note, req ListRequest) bool {
	if (req.Project != "" && note.Project != req.Project) || (req.Group != "" && note.Project != req.Group) || (req.Folder != "" && note.Folder != req.Folder) || (req.Kind != "" && note.Kind != req.Kind) || (req.Status != "" && note.Status != req.Status) || (req.CreatedAfter != "" && !cmpTimestamp(note.CreatedAt, req.CreatedAfter, false)) || (req.UpdatedAfter != "" && !cmpTimestamp(note.UpdatedAt, req.UpdatedAfter, false)) || (req.UpdatedBefore != "" && !cmpTimestamp(note.UpdatedAt, req.UpdatedBefore, true)) || (req.PathPrefix != "" && !strings.HasPrefix(note.Path, filepath.ToSlash(req.PathPrefix))) {
		return false
	}
	if len(req.Tags) > 0 {
		tags := AllTags(note)
		for _, tag := range req.Tags {
			if tag != "" && !slices.Contains(tags, strings.TrimPrefix(tag, "#")) {
				return false
			}
		}
	}
	return true
}
func AllTags(note domain.Note) []string {
	seen := map[string]bool{}
	for _, tag := range note.Tags {
		if tag = strings.TrimPrefix(strings.TrimSpace(tag), "#"); tag != "" {
			seen[tag] = true
		}
	}
	for _, m := range inlineTagPattern.FindAllStringSubmatch(note.Body, -1) {
		if len(m) > 2 && m[2] != "" {
			seen[m[2]] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
func cmpTimestamp(value, boundary string, before bool) bool {
	vt, err1 := parseUserDate(value)
	bt, err2 := parseUserDate(boundary)
	if err1 != nil || err2 != nil {
		return false
	}
	if before {
		return !vt.After(bt)
	}
	return !vt.Before(bt)
}
func parseUserDate(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02", value)
}
