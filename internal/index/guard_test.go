package index

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	reGuardDBSQL   = regexp.MustCompile(`"database/sql"`)
	reGuardSQLVerb = regexp.MustCompile(`"(?i:\s*(SELECT|INSERT\s+INTO|UPDATE\s+\w|DELETE\s+FROM|DROP\s+TABLE|ALTER\s+TABLE|PRAGMA)\b)`)
	reGuardRawExec = regexp.MustCompile(`\b(db|tx)\.(Raw|Exec|Row|Rows)\s*\(`)
)

// TestNoRawSQLOrDatabaseSQL guards internal/index business files against
// database/sql, Raw/Exec/Row/Rows calls, and hardcoded SQL outside schema.go.
func TestNoRawSQLOrDatabaseSQL(t *testing.T) {
	t.Parallel()
	wd, err := os.Getwd()
	must(t, err)
	entries, err := os.ReadDir(wd)
	must(t, err)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(wd, name))
		must(t, err)
		src := stripComments(string(body))
		if loc := reGuardDBSQL.FindStringIndex(src); loc != nil {
			t.Errorf("%s: forbidden database/sql import (offset %d)", name, loc[0])
		}
		if name == "schema.go" {
			continue
		}
		if loc := reGuardRawExec.FindStringIndex(src); loc != nil {
			t.Errorf("%s: forbidden raw SQL call %q (offset %d)", name, reGuardRawExec.FindString(src[loc[0]:]), loc[0])
		}
		if loc := reGuardSQLVerb.FindStringIndex(src); loc != nil {
			t.Errorf("%s: forbidden hardcoded SQL %q (offset %d)", name, reGuardSQLVerb.FindString(src[loc[0]:]), loc[0])
		}
	}
	if _, err := os.Stat(filepath.Join(wd, "model")); err != nil {
		t.Errorf("guard excluded dir missing: model")
	}
}

func stripComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		switch {
		case i+1 < len(src) && src[i] == '/' && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case i+1 < len(src) && src[i] == '/' && src[i+1] == '*':
			for i += 2; i+1 < len(src) && (src[i] != '*' || src[i+1] != '/'); i++ {
			}
			i += 2
		case src[i] == '`':
			for i++; i < len(src) && src[i] != '`'; i++ {
			}
			if i < len(src) {
				i++
			}
		default:
			b.WriteByte(src[i])
			i++
		}
	}
	return b.String()
}

func TestGuardRegexAndSQLiteIdent(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{`db.Raw("PRAGMA schema_version")`, `tx.Exec("DELETE FROM note_records")`, `"SELECT * FROM notes"`, `"DELETE FROM note_records WHERE path = ?"`, `"PRAGMA schema_version"`, `import "database/sql"`} {
		if !reGuardRawExec.MatchString(bad) && !reGuardSQLVerb.MatchString(bad) && !reGuardDBSQL.MatchString(bad) {
			t.Errorf("guard should reject %q", bad)
		}
	}
	for _, good := range []string{`db.WithContext(ctx).Find(&records)`, `tx.WithContext(ctx).Where("path = ?", p).Delete(&model.NoteRecord{})`, `db.Transaction(func(tx *gorm.DB) error {`, `db.AutoMigrate(model.AllModels()...)`, `tx.WithContext(ctx).Session(globalUpdate()).Delete(&AssetRecord{})`} {
		if reGuardRawExec.MatchString(good) || reGuardSQLVerb.MatchString(good) || reGuardDBSQL.MatchString(good) {
			t.Errorf("guard false positive on %q", good)
		}
	}
	db, _, err := indexTemplateDB.OpenClone(t.TempDir())
	must(t, err)
	if _, err := sqliteIdent(db, `notes"evil`); err == nil {
		t.Fatal("expected embedded quote to be rejected")
	}
	if got, err := sqliteIdent(db, "note_records"); err != nil || got != "`note_records`" {
		t.Fatalf("sqliteIdent = %q, %v", got, err)
	}
}
