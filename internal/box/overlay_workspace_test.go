package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// An identity-checked extra mount (Desk's guides/, a context path) inside the
// workspace by identity must sit under the workspace's own Box path: at another
// spelling of the same folder the box would show that part writable through the
// workspace mount. Wrap refuses it before anything is created.
func TestWrapRefusesAnOverlayInsideTheWorkspaceAtAnotherSpelling(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(ws, "guides"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(ws, alias); err != nil {
		t.Fatal(err)
	}
	spelled := filepath.Join(alias, "guides")
	_, _, _, err = m.Wrap(context.Background(), ws, "s", BoxKey{}, []string{"bash"}, nil,
		[]Mount{{Host: spelled, Box: spelled, CheckID: true}})
	if !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrBoxUnavailable", err)
	}
	if f.runs() != 0 {
		t.Fatalf("a container was created: runs=%d", f.runs())
	}
}

func TestWrapKeepsOverlaysUnderTheWorkspaceAndOutsideIt(t *testing.T) {
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := filepath.Join(ws, "guides")
	if err := os.Mkdir(g, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(ws, alias); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	for _, mounts := range [][]Mount{
		{{Host: g, Box: g, CheckID: true}},                                // at the workspace's spelling
		{{Host: filepath.Join(alias, "guides"), Box: g, CheckID: true}},   // Host spelled otherwise, Box under ws
		{{Host: outside, Box: outside, CheckID: true}},                    // not in the workspace
		{{Host: filepath.Join(alias, "guides"), Box: "/home/agent/x.md"}}, // not identity-checked: an overlay into home
	} {
		m, _ := newTestManagerWithFake(t) // a fresh box each time: the mounts differ
		if _, _, _, err := m.Wrap(context.Background(), ws, "s", BoxKey{}, []string{"bash"}, nil, mounts); err != nil {
			t.Fatalf("Wrap(%+v) = %v", mounts, err)
		}
	}
}

func TestOverlayOutsideWorkspace(t *testing.T) {
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(ws, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "w")
	if err := os.Symlink(ws, alias); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(alias, "a", "b")
	if err := overlayOutsideWorkspace(ws, []Mount{{Host: moved, Box: moved, CheckID: true}}); !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("a nested overlay at another spelling: err = %v", err)
	}
	if err := overlayOutsideWorkspace(ws, []Mount{{Host: moved, Box: deep, CheckID: true}}); err != nil {
		t.Fatalf("an overlay placed under the workspace: %v", err)
	}
	// A Host that does not exist yet below the alias: an existing ancestor is ws.
	nope := filepath.Join(alias, "a", "new")
	if err := overlayOutsideWorkspace(ws, []Mount{{Host: nope, Box: nope, CheckID: true}}); !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("a not-yet-existing path below the alias: err = %v", err)
	}
}
