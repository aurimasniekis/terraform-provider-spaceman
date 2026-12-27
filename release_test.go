package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// GoReleaser loads --release-notes in its changelog step, which `changelog.disable` skips as a whole: releases were then
// published without a text.
func TestGoReleaserKeepsTheReleaseNotes(t *testing.T) {
	b, err := os.ReadFile(".goreleaser.yml")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^changelog:(?:\n(?:[ \t#].*)?)*\n[ \t]+(?:disable|skip):`).Match(b) {
		t.Error(".goreleaser.yml disables the changelog step, which drops the text given with --release-notes")
	}
}

// TestReleaseTextScript runs the release workflow's check against a fake gh that holds the release's text in a file.
func TestReleaseTextScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a bash script of the release workflow")
	}
	workflow, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(workflow), `scripts/release-text.sh "$TAG" "$RUNNER_TEMP/notes.md"`) {
		t.Error("the release workflow does not check the release text")
	}
	for name, c := range map[string]struct {
		body      string
		editable  bool
		viewFails bool
		want      string
		fails     bool
	}{
		"published with its text":    {body: "text", editable: true, want: "text"},
		"empty is repaired":          {body: "\n", editable: true, want: "notes\n"},
		"empty stays empty":          {body: "\n", want: "\n", fails: true},
		"unreadable is not repaired": {body: "\n", editable: true, viewFails: true, want: "\n", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			body, notes := filepath.Join(dir, "body"), filepath.Join(dir, "notes.md")
			edit, view := ":", `cat "$BODY"`
			if c.editable {
				edit = `cp "$5" "$BODY"`
			}
			if c.viewFails {
				view = "exit 1"
			}
			files := map[string]string{body: c.body, notes: "notes\n",
				filepath.Join(dir, "gh"): "#!/bin/sh\ncase \"$2\" in view) " + view + " ;; edit) " + edit + " ;; *) exit 2 ;; esac\n"}
			for p, s := range files {
				if err := os.WriteFile(p, []byte(s), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", "scripts/release-text.sh", "v0.0.0", notes)
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "BODY="+body)
			out, err := cmd.CombinedOutput()
			if (err != nil) != c.fails {
				t.Fatalf("error %v, want failure %v: %s", err, c.fails, out)
			}
			got, err := os.ReadFile(body)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Errorf("release text %q, want %q", got, c.want)
			}
		})
	}
}
