package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

// linkedDir makes a real directory and a symlink to it in another temp dir (the
// shape of macOS /tmp -> /private/tmp) and returns both, the real one resolved.
func linkedDir(t *testing.T) (link, real string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "real-w")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	link = filepath.Join(t.TempDir(), "link-w")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("symlink not supported")
	}
	return link, real
}

// A session started through a symlink keeps the folder as typed in cwd, and says
// where it resolves in cwd_resolved: the workspace roots are stored resolved, so the
// page needs that spelling to know the folder is one of them.
func TestSpawnCwdResolvedThroughASymlink(t *testing.T) {
	link, real := linkedDir(t)
	l := &ctlLauncher{argv: []string{"sleep", "30"}, bin: "/usr/bin/bash"}
	m, _ := newCtlManager(t, l)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "bash", Cwd: link})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	info := s.Info()
	if info.Cwd != link || info.CwdResolved != real {
		t.Fatalf("Cwd = %q CwdResolved = %q, want %q and %q", info.Cwd, info.CwdResolved, link, real)
	}
	var listed *Info
	for _, in := range m.List() {
		if in.ID == s.ID {
			in := in
			listed = &in
		}
	}
	if listed == nil || listed.CwdResolved != real {
		t.Fatalf("List() entry = %+v, want CwdResolved %q", listed, real)
	}
	b, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"cwd_resolved":`+strconvQuote(real)) {
		t.Fatalf("wire shape: %s, want cwd_resolved %q", b, real)
	}
}

// A folder with no link in its path has nothing to add: the field is absent, so a
// plain session's wire shape is unchanged.
func TestSpawnCwdResolvedAbsentWithoutALink(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := &ctlLauncher{argv: []string{"sleep", "30"}, bin: "/usr/bin/bash"}
	m, _ := newCtlManager(t, l)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "bash", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	info := s.Info()
	if info.CwdResolved != "" {
		t.Fatalf("CwdResolved = %q, want empty for %q", info.CwdResolved, dir)
	}
	b, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "cwd_resolved") {
		t.Fatalf("wire shape gained cwd_resolved: %s", b)
	}
}

// A session reattached at a server start resolves its recorded cwd the same way.
func TestReconcileCwdResolvedThroughASymlink(t *testing.T) {
	link, real := linkedDir(t)
	fb := newFakeBackend()
	fb.seedLive("bash-1")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"bash-1": {Agent: "bash", Cwd: link, Created: time.Now()},
	})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("bash-1") })
	s, ok := m.Get("bash-1")
	if !ok {
		t.Fatal("bash-1 not reattached")
	}
	if info := s.Info(); info.Cwd != link || info.CwdResolved != real {
		t.Fatalf("Cwd = %q CwdResolved = %q, want %q and %q", info.Cwd, info.CwdResolved, link, real)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
