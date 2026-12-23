package vaultops

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/domain"
)

type Fact struct {
	Note           domain.Note
	Meta           map[string]string
	Rel            string
	ModTime        time.Time
	Size           int64
	HasFrontmatter bool
}

var inlineTagPattern = regexp.MustCompile(`(^|\s)#([\pL\pN_/-]+)`)

func Stats(root string, facts []Fact, elapsed time.Duration) domain.VaultStats {
	dirs, tags, facts := map[string]int{}, map[string]bool{}, OrdinaryFacts(facts)
	frontmatterReady, recentUpdates, notes := 0, 0, make([]domain.NoteStat, 0, len(facts))
	for _, f := range facts {
		dir := filepath.ToSlash(filepath.Dir(f.Rel))
		if dir == "." {
			dir = "/"
		}
		dirs[dir]++
		for _, t := range f.Note.Tags {
			if t = strings.TrimPrefix(strings.TrimSpace(t), "#"); t != "" {
				tags[t] = true
			}
		}
		for _, m := range inlineTagPattern.FindAllStringSubmatch(f.Note.Body, -1) {
			if len(m) > 2 && m[2] != "" {
				tags[m[2]] = true
			}
		}
		if f.Meta["schema_version"] == "pinax.note.v1" && f.Meta["note_id"] != "" {
			frontmatterReady++
		}
		if time.Since(f.ModTime) <= 7*24*time.Hour {
			recentUpdates++
		}
		notes = append(notes, domain.NoteStat{ID: f.Note.ID, Title: f.Note.Title, Path: f.Rel, Tags: f.Note.Tags, HasFrontmatter: f.HasFrontmatter, UpdatedAt: f.ModTime.UTC().Format(time.RFC3339), SizeBytes: f.Size})
	}
	coverage := 0
	if len(facts) > 0 {
		coverage = frontmatterReady * 100 / len(facts)
	}
	status, indexPath := indexStatus(root, facts)
	return domain.VaultStats{VaultPath: root, NoteCount: len(facts), TagCount: len(tags), DirectoryCounts: dirs, FrontmatterCoverage: coverage, RecentUpdates: recentUpdates, ScanDurationMillis: elapsed.Milliseconds(), IndexStatus: status, IndexPath: indexPath, Notes: notes}
}
func OrdinaryFacts(facts []Fact) []Fact {
	out := make([]Fact, 0, len(facts))
	for _, f := range facts {
		if f.Note.Kind != "asset" && !strings.HasPrefix(f.Rel, ".pinax/") {
			out = append(out, f)
		}
	}
	return out
}
func indexStatus(root string, facts []Fact) (string, string) {
	info, err := os.Stat(filepath.Join(root, ".pinax", "index.sqlite"))
	if errors.Is(err, os.ErrNotExist) {
		return "missing", ".pinax/index.sqlite"
	} else if err != nil {
		return "unreadable", ".pinax/index.sqlite"
	}
	for _, f := range facts {
		if f.ModTime.After(info.ModTime()) {
			return "stale", ".pinax/index.sqlite"
		}
	}
	return "fresh", ".pinax/index.sqlite"
}
