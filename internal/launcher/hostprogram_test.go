package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

func putProgram(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The program is the one Build starts: from the project's PATH, not the daemon's.
func TestHostProgramIsWhatBuildStarts(t *testing.T) {
	daemon, own := t.TempDir(), t.TempDir()
	inherited := putProgram(t, daemon, "claude", "")
	owned := putProgram(t, own, "claude", "")
	t.Setenv("PATH", daemon+":/usr/bin:/bin")
	for name, c := range map[string]struct {
		cfg  config.AgentConfig
		want string
	}{
		"inherit":      {config.AgentConfig{Bin: "claude"}, inherited},
		"clean":        {config.AgentConfig{Bin: "claude", Base: config.BaseClean}, inherited},
		"its own PATH": {config.AgentConfig{Bin: "claude", Env: map[string]string{"PATH": own + ":/usr/bin:/bin"}}, owned},
		"a path":       {config.AgentConfig{Bin: owned}, owned},
		"login shell":  {config.AgentConfig{Bin: "claude", Base: config.BaseLogin}, ""},
		"not there":    {config.AgentConfig{Bin: "claude", Env: map[string]string{"PATH": "/nowhere"}}, ""},
	} {
		c.cfg.Name = "p"
		l := New([]config.AgentConfig{c.cfg}, nil, nil)
		p, ok := l.HostProgram("p")
		if p.File != c.want || ok != (c.want != "") {
			t.Errorf("%s: %+v %v, want %q", name, p, ok, c.want)
		}
		if c.want == "" {
			continue
		}
		argv, _, err := l.Build(SpawnSpec{Agent: "p", Cwd: own, Runtime: config.RuntimeHost})
		if err != nil || argv[0] != p.File {
			t.Errorf("%s: Build starts %v (%v), HostProgram says %q", name, argv, err, p.File)
		}
	}
	if _, ok := New(nil, nil, nil).HostProgram("p"); ok {
		t.Error("a project that is not there has a program")
	}
}

func TestAgentVersion(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CULIBOX_TEST_SECRET", "s3cret")
	shim := putProgram(t, dir, "shim", `case "$0" in */claude) echo "2.1.356 (Claude Code)";; *) echo 2026.12.3;; esac`)
	link := filepath.Join(dir, "claude")
	if err := os.Symlink(shim, link); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		link: "2.1.356", // a shim that looks at its name
		shim: "",        // another program's version
		putProgram(t, dir, "env", `[ -z "$CULIBOX_TEST_SECRET" ] && [ "$PATH" = /usr/bin:/bin ] && echo hello && echo "2.1.358 (Claude Code)"`): "2.1.358",
		putProgram(t, dir, "fails", `echo "2.1.358 (Claude Code)"; exit 1`):                                                                     "",
		filepath.Join(dir, "nothing"): "",
	} {
		if got := AgentVersion(Program{File: file, Path: "/usr/bin:/bin"}); got != want {
			t.Errorf("%s: %q, want %q", filepath.Base(file), got, want)
		}
	}
}
