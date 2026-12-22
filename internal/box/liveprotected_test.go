package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A program folder is asked for at every spawn: no workspace at it, in it or
// over it gets a box, from the moment it is listed until it is not.
func TestWrapRefusesWorkspaceOverToolsFolder(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	base := ctxTmp(t)
	tools := filepath.Join(base, "over", "tools")
	inside, beside := filepath.Join(tools, "lib"), filepath.Join(base, "over-there")
	mkdirs(t, inside, beside)
	link := filepath.Join(base, "link")
	if err := os.Symlink(tools, link); err != nil {
		t.Fatal(err)
	}
	var live []ProtectedDir
	m.opts.LiveProtected = func() []ProtectedDir { return live }
	wrap := func(ws string) error {
		_, _, _, err := m.Wrap(context.Background(), ws, "s-1", BoxKey{}, []string{"claude"}, nil, nil)
		return err
	}
	over := map[string]string{
		"it is ":        tools,
		"it is inside ": inside,
		"it contains ":  filepath.Join(base, "over"),
	}

	live = []ProtectedDir{ToolsDirProtected(tools)}
	for how, ws := range over {
		err := wrap(ws)
		if !errors.Is(err, ErrUnboxableWorkspace) || !strings.Contains(err.Error(), how+"a "+ToolFolderKind+" in the library ("+tools+")") {
			t.Errorf("Wrap(%s) = %v, want a refusal that says %q", ws, err, how)
		}
		if _, bad := m.Unboxable(ws); !bad {
			t.Errorf("Unboxable(%s) passes", ws)
		}
		if _, bad := m.UnboxableIgnoringShares(ws); !bad {
			t.Errorf("UnboxableIgnoringShares(%s) passes", ws)
		}
	}
	if err := wrap(link); !errors.Is(err, ErrUnboxableWorkspace) {
		t.Errorf("Wrap through a link = %v, want a refusal", err)
	}
	if f.runCount != 0 {
		t.Fatalf("%d boxes were made over a %s", f.runCount, ToolFolderKind)
	}
	if err := wrap(beside); err != nil {
		t.Errorf("Wrap beside the folder = %v", err)
	}

	live = nil
	if err := wrap(tools); err != nil {
		t.Errorf("Wrap once the folder is not listed = %v", err)
	}
}

// A box that can only read the folder changes none of its programs, so a
// project may still name it, or a part of it, as a readable folder.
func TestToolsFolderAllowsReadableOverlap(t *testing.T) {
	base := ctxTmp(t)
	tools := filepath.Join(base, "tools")
	inside := filepath.Join(tools, "lib")
	mkdirs(t, inside)
	for _, p := range []string{tools, inside, base} {
		if _, err := CheckContextPathID(p, "/h", []ProtectedDir{ToolsDirProtected(tools)}, nil); err != nil {
			t.Errorf("CheckContextPathID(%s) = %v", p, err)
		}
	}
}
