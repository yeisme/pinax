package domain

import "testing"

func TestProjectionAndCommandErrorDefaults(t *testing.T) {
	t.Parallel()
	p := NewProjection("vault.stats", "ok")
	if p.SpecVersion != "1.0" || p.Status != "success" || p.Command != "vault.stats" {
		t.Fatalf("unexpected projection: %+v", p)
	}
	ce := &CommandError{Code: "note_not_found", Message: "missing", Hint: "check ref"}
	ep := NewErrorProjection("note.show", ce)
	if ep.Status != "failed" || ep.Error == nil || ep.Error.Code != "note_not_found" {
		t.Fatalf("unexpected error projection: %+v", ep)
	}
	if ErrorCode(ce) != "note_not_found" {
		t.Fatalf("ErrorCode = %q", ErrorCode(ce))
	}
}
