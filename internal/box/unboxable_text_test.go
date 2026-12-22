package box

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Validator miss 2: refusals named a control that does not exist ("Run on trusted host") and a
// feature that shipped ("clone-mode profiles are coming"). Host is named with its consequence.
func TestRefusalsNameHostWithItsConsequence(t *testing.T) {
	err := UnboxableError("/home/u", "it is your home directory, so the box would mount everything in it")
	want := "workspace cannot be contained: /home/u (it is your home directory, so the box would mount everything in it). Pick a project folder, or start it on Host (not contained) if you mean the agent to run as you."
	if !errors.Is(err, ErrUnboxableWorkspace) || err.Error() != want {
		t.Fatalf("UnboxableError = %q", err)
	}
	ws := realTemp(t)
	gitRepo(t, ws, "[core]\n\tbare = false\n")
	writeFile(t, filepath.Join(ws, ".gitmodules"), "[submodule \"lib\"]\n\tpath = lib\n")
	if _, err := inPlaceMounts(ws); err == nil || !strings.HasSuffix(err.Error(), "host git would run what it plants. Start it on Host instead (not contained).") {
		t.Fatalf("no local fix: %v", err)
	}
	ws = realTemp(t)
	gitRepo(t, ws, "[core]\n\tbare = false\n")
	writeFile(t, filepath.Join(ws, "real.md"), "x")
	symlink(t, "real.md", filepath.Join(ws, "CLAUDE.md"))
	_, err = inPlaceMounts(ws)
	if err == nil || !strings.HasSuffix(err.Error(), "Replace the link with what it points to, or start it on Host instead (not contained).") {
		t.Fatalf("a local fix first: %v", err)
	}
	for _, stale := range []string{"trusted host", "coming"} {
		if strings.Contains(err.Error(), stale) {
			t.Errorf("stale words %q in %q", stale, err)
		}
	}
}
