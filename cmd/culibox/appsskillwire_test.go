package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/web"
)

// The web layer's FindSkill is the collector of past runs' finder, over the project's folder as the config has it, with
// the errors the page words for itself.
func TestAppsFindSkill(t *testing.T) {
	d, pj, _ := appsTestDeps(t)
	d.home = t.TempDir()
	folder := t.TempDir()
	pj.set(config.AgentConfig{Name: "proj", DefaultCwd: folder})
	const text = "---\nname: release-notes\n---\n- Write it short.\n"
	file := func(root string) string { return filepath.Join(root, ".claude", "skills", "release-notes", "SKILL.md") }
	put := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(file(folder), text)
	sum := sha256.Sum256([]byte(text))
	sha := hex.EncodeToString(sum[:])
	find := appsWeb(&appsEngine{deps: d}, nil).FindSkill
	if find == nil {
		t.Fatal("the web layer is given no FindSkill")
	}
	ask := func(project, whose, digest string) (web.SkillFile, error) {
		f, err := find(context.Background(), project, "release-notes", whose, []string{digest})
		if (f == nil) == (err == nil) {
			t.Fatalf("file %v and error %v", f, err)
		}
		return f, err
	}

	f, err := ask("proj", "project", sha)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Text() != text || f.SHA() != sha || f.Place() == "" {
		t.Fatalf("found %q %s %q", f.Text(), f.SHA(), f.Place())
	}
	next := text + "- More.\n"
	got, err := f.Replace(next)
	if b, _ := os.ReadFile(file(folder)); err != nil || string(b) != next || got == sha || len(got) != 64 {
		t.Fatalf("Replace = %q, %v; file %q", got, err, b)
	}
	// What was found is the old file: a second Replace is of another one, and a new text that could not be found again
	// is none that is written.
	if _, err := f.Replace(text); !errors.Is(err, web.ErrSkillChanged) {
		t.Errorf("Replace again: %v", err)
	}
	if _, err := f.Replace("\r\n"); !errors.Is(err, web.ErrSkillCopyOnly) {
		t.Errorf("Replace with CRLF: %v", err)
	}
	if _, err := ask("proj", "project", sha); !errors.Is(err, web.ErrSkillChanged) {
		t.Errorf("the old digest: %v", err)
	}
	if _, err := ask("proj", "linked", sha); !errors.Is(err, web.ErrSkillCopyOnly) {
		t.Errorf("another owner: %v", err)
	}
	put(file(d.home), next)
	if _, err := ask("proj", "project", got); !errors.Is(err, web.ErrSkillTwice) {
		t.Errorf("two files: %v", err)
	}
	// Whatever else fails says nothing of the skill.
	_, err = ask("gone", "project", got)
	for _, kind := range []error{web.ErrSkillChanged, web.ErrSkillTwice, web.ErrSkillCopyOnly} {
		if errors.Is(err, kind) {
			t.Errorf("a project that is not there: %v", err)
		}
	}
	if strings.Contains(err.Error(), folder) {
		t.Errorf("the error names a path: %v", err)
	}
}
