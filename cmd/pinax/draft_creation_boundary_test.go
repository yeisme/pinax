package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestDraftCreateInputAndPlacementFlags(t *testing.T) {
	root := t.TempDir()
	runCLI(t, "init", root, "--json")
	runCLI(t, "project", "create", "work", "--name", "Work", "--notes-prefix", "work", "--vault", root, "--json")
	from := filepath.Join(t.TempDir(), "source.md")
	writeCLIFixture(t, from, "body from file")
	runCLI(t, "draft", "create", "File", "--project", "work", "--from", from, "--vault", root, "--json")
	file := readCLIFile(t, filepath.Join(root, "work", "drafts", "file.md"))
	if !strings.Contains(file, "body from file") || !strings.Contains(file, "project: work") {
		t.Fatalf("draft source or project lost: %s", file)
	}
	runCLIWithInput(t, "body from stdin", "draft", "create", "Stream", "--stdin", "--dir", "workbench", "--vault", root, "--json")
	if file := readCLIFile(t, filepath.Join(root, "notes", "workbench", "stream.md")); !strings.Contains(file, "body from stdin") {
		t.Fatal(file)
	}
	runCLI(t, "template", "create", "idea", "--engine", "go-template", "--body", "{{ .Vars.left }} and {{ .Vars.right }}", "--vault", root, "--json")
	runCLI(t, "draft", "create", "Templated", "--template", "idea", "--var", "left=one", "--var", "right=two", "--vault", root, "--json")
	if file := readCLIFile(t, filepath.Join(root, "drafts", "templated.md")); !strings.Contains(file, "one and two") {
		t.Fatal(file)
	}
	for _, tc := range []struct {
		args []string
		code string
	}{
		{[]string{"--var", "no-equals"}, "template_variable_invalid"},
		{[]string{"--body", "body", "--from", from}, "note_source_conflict"},
		{[]string{"--stdin", "--body", "body"}, "note_source_conflict"},
		{[]string{"--dir", "../outside"}, "unsafe_note_path"},
	} {
		args := append([]string{"draft", "create", "Rejected", "--vault", root, "--json"}, tc.args...)
		out, _, err := runCLISeparate(args...)
		if err == nil || !strings.Contains(out, tc.code) {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	if fileExists(filepath.Join(root, "drafts", "rejected.md")) {
		t.Fatal("invalid draft was created")
	}
	out, _, err := runCLISeparate("draft", "create", "Remote", "--dir", "workbench", "--api-url", "http://127.0.0.1:1", "--json")
	if err == nil || !strings.Contains(out, "remote_command_unsupported") {
		t.Fatalf("remote draft silently accepted a local placement flag: %v %s", err, out)
	}
	help := runCLI(t, "draft", "create", "--help")
	for _, flag := range []string{"--from", "--stdin", "--dir", "--project", "--var"} {
		if !strings.Contains(help, flag) {
			t.Errorf("missing help for %s", flag)
		}
	}
}

func TestLocalShowBodyRequiresExplicitDisplay(t *testing.T) {
	root := t.TempDir()
	runCLI(t, "init", root, "--json")
	// This entire body fits within the normal excerpt budget. A nested snippet
	// can leak it just as readily as a top-level body field.
	body := "短笔记-private-tail"
	for _, group := range []string{"note", "draft", "inbox"} {
		create := map[string]string{"note": "add", "draft": "create", "inbox": "capture"}[group]
		runCLI(t, group, create, group, "--body", body, "--vault", root, "--json")
		for _, display := range []string{"", "card", "detail", "context", "body"} {
			args := []string{group, "show", group, "--vault", root, "--json"}
			if display != "" {
				args = append(args, "--display", display)
			}
			out, stderr, err := runCLISeparate(args...)
			var p struct {
				Facts map[string]string
				Data  struct {
					Body string
					Note struct {
						Body    string
						Display string
					}
				}
			}
			if err != nil || stderr != "" || json.Unmarshal([]byte(out), &p) != nil {
				t.Fatalf("%v: %v %s %s", args, err, stderr, out)
			}
			if display == "body" {
				if p.Facts["body_exposure"] != "full" || strings.TrimSpace(p.Data.Note.Body) != body {
					t.Fatalf("explicit body: %s", out)
				}
				continue
			}
			if strings.Contains(out, body) || p.Data.Body != "" || p.Data.Note.Body != "" || p.Facts["body_exposure"] == "full" || p.Facts["body_exposure"] == "" {
				t.Fatalf("bounded %v leaked: %s", args, out)
			}
			if display == "" && p.Data.Note.Display != "card" {
				t.Fatalf("default display: %s", out)
			}
		}
		for _, mode := range []string{"", "--agent", "--events", "--explain"} {
			args := []string{group, "show", group, "--vault", root}
			if mode != "" {
				args = append(args, mode)
			}
			out, stderr, err := runCLISeparate(args...)
			if err != nil || strings.Contains(out+stderr, body) {
				t.Fatalf("%v exposed body or failed: %v %s %s", args, err, out, stderr)
			}
		}
	}
}
