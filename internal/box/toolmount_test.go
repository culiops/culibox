package box

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// toolRefusal is the refusal of the tool folder p that is not the checked one.
// The kind's name comes from its one constant, never typed here.
func toolRefusal(p string) string {
	return p + ": this " + ToolFolderKind + " was replaced since the box started; end the sessions in this box, then start again"
}

// wantToolRefusal checks err is the tool mount refusal with text want, in the
// kinds of error a context mount's refusal has, and never calls the folder a
// context path.
func wantToolRefusal(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, ErrContextMountChanged) || !errors.Is(err, ErrUnboxableWorkspace) {
		t.Fatalf("err = %v, want ErrContextMountChanged and ErrUnboxableWorkspace", err)
	}
	if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "context_paths") {
		t.Fatalf("err = %v, want %q and no context_paths", err, want)
	}
}

func TestToolMountReadOnlyAndChecked(t *testing.T) {
	id := FileID{Dev: 10, Ino: 20}
	mt := ToolMount("/srv/tools", "/srv/tools", &id)

	t.Run("read-only and its identity recorded", func(t *testing.T) {
		args := newTestManager(t).runArgs("ab-box-abc", "/w", []Mount{mt}, false, false, "", DefaultMemory, "", nil)
		if !slices.Contains(args, "type=bind,src=/srv/tools,dst=/srv/tools,readonly") {
			t.Errorf("no read-only bind in %q", args)
		}
		if want := LabelFileIDs + "=" + encodeFileIDs([]Mount{mt}); !slices.Contains(args, want) || encodeFileIDs([]Mount{mt}) == "[]" {
			t.Errorf("no identity label %q in %q", want, args)
		}
	})

	t.Run("the paths may differ", func(t *testing.T) {
		if got := ToolMount("/data/x", "/opt/x", nil); got.Host != "/data/x" || got.Box != "/opt/x" || got.ID != nil || !got.CheckID {
			t.Errorf("ToolMount = %+v", got)
		}
	})

	// A box this spawn made: the in-box stat.
	for _, c := range []struct{ name, stat, want string }{
		{"the checked folder", "10:20:0", ""},
		{"another folder", "10:21:0", toolRefusal("/srv/tools")},
		// No answer is not a folder that changed, so nothing says it did.
		{"no answer", "not an id", "/srv/tools: the in-box check could not run (it printed something that is not an identity); refusing"},
	} {
		t.Run("created box "+c.name, func(t *testing.T) {
			m, f := newTestManagerWithFake(t)
			(&statFake{out: c.stat}).install(f)
			_, _, _, err := m.Wrap(context.Background(), ctxTmp(t), "s1", BoxKey{Tools: "t"}, []string{"claude"}, nil, []Mount{mt})
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantToolRefusal(t, err, c.want)
			if f.stops() != 1 {
				t.Fatalf("stops = %d, want the created box removed", f.stops())
			}
		})
	}

	// A reused box: its mount table, read outside the box.
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, x *reusedFixture)
		bad   bool
	}{
		{"unchanged", func(*testing.T, *reusedFixture) {}, false},
		{"unchanged and recorded when the box was made", func(t *testing.T, x *reusedFixture) { x.ms[2].born = hostIDPtr(t, x.ctxD) }, false},
		{"replaced on the host since", func(t *testing.T, x *reusedFixture) {
			x.ms[2].born = hostIDPtr(t, x.ctxD)
			x.ms[2].ID = &FileID{Dev: 1, Ino: 2}
		}, true},
		{"its bind gone", func(t *testing.T, x *reusedFixture) {
			x.ms[2].born = hostIDPtr(t, x.ctxD)
			x.f.showAt(x.name, x.ctxD, "")
		}, true},
		{"no record and the bind is another folder", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.ctxD, x.ctxD+"2") }, true},
	} {
		t.Run("reused box "+c.name, func(t *testing.T) {
			x := newReusedFixture(t)
			x.ms[2] = ToolMount(x.ctxD, x.ctxD, hostIDPtr(t, x.ctxD))
			c.setup(t, x)
			err := x.check()
			if x.f.execCount() != 0 {
				t.Fatalf("execs = %d, want none into a reused box", x.f.execCount())
			}
			if !c.bad {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantToolRefusal(t, err, toolRefusal(x.ctxD))
		})
	}
}

// A tool mount with words of its own (ReplacedMsg) is refused with them alone,
// in a box this spawn made and in a reused one, whether its entry shows another
// folder or is gone.
func TestToolMountReplacedInItsOwnWords(t *testing.T) {
	const own = "the tool store changed; start again"
	check := func(t *testing.T, err error) {
		t.Helper()
		wantToolRefusal(t, err, own)
		if strings.Contains(err.Error(), ToolFolderKind) {
			t.Fatalf("err = %v names the folder as a %s", err, ToolFolderKind)
		}
	}
	t.Run("created box", func(t *testing.T) {
		m, f := newTestManagerWithFake(t)
		(&statFake{out: "10:21:0"}).install(f)
		mt := ToolMount("/srv/tools", "/srv/tools", &FileID{Dev: 10, Ino: 20})
		mt.ReplacedMsg = own
		_, _, _, err := m.Wrap(context.Background(), ctxTmp(t), "s1", BoxKey{Tools: "t"}, []string{"claude"}, nil, []Mount{mt})
		check(t, err)
	})
	for name, gone := range map[string]bool{"reused box replaced": false, "reused box bind gone": true} {
		t.Run(name, func(t *testing.T) {
			x := newReusedFixture(t)
			mt := ToolMount(x.ctxD, x.ctxD, &FileID{Dev: 1, Ino: 2})
			mt.ReplacedMsg, mt.born = own, hostIDPtr(t, x.ctxD)
			x.ms[2] = mt
			if gone {
				x.f.showAt(x.name, x.ctxD, "")
			}
			check(t, x.check())
		})
	}
}

// A version of the tool store is mounted at a path of its own in the box. The
// check of a reused box compares it all the same: with the folder of the host path
// it was made from, never with what the host has at the box path.
func TestReusedBoxWithToolMount(t *testing.T) {
	const own = "the tool store changed; start again"
	for _, c := range []struct {
		name   string
		change func(t *testing.T, ver string, mt *Mount)
		bad    bool
	}{
		{"unchanged", func(*testing.T, string, *Mount) {}, false},
		{"unchanged and not recorded when the box was made", func(_ *testing.T, _ string, mt *Mount) { mt.born = nil }, false},
		{"the version folder replaced", func(t *testing.T, ver string, mt *Mount) {
			replaceDir(t, ver)
			mt.ID = hostIDPtr(t, ver)
		}, true},
		{"made for another version", func(t *testing.T, ver string, mt *Mount) {
			mkdirs(t, ver+"-other")
			mt.Host, mt.ID, mt.born = ver+"-other", hostIDPtr(t, ver+"-other"), nil
		}, true},
		{"mounted elsewhere in the box", func(_ *testing.T, _ string, mt *Mount) { mt.Box = "/opt/culibox-tools/mine/2" }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, f := newTestManagerWithFake(t)
			ver := filepath.Join(ctxTmp(t), "tools", "store", "amd64", "mine", "1")
			mkdirs(t, ver)
			const name, at = "ab-box-0123456789ab", "/opt/culibox-tools/mine/1"
			if _, err := f.Run(context.Background(), []string{"run", "-d", "--name", name,
				"--mount", "type=bind,src=" + ver + ",dst=" + at + ",readonly"}); err != nil {
				t.Fatal(err)
			}
			mt := ToolMount(ver, at, hostIDPtr(t, ver))
			mt.ReplacedMsg, mt.born = own, hostIDPtr(t, ver)
			c.change(t, ver, &mt)
			err := m.checkMountIDs(context.Background(), name, []Mount{mt}, false, true)
			if !c.bad {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantToolRefusal(t, err, own)
		})
	}
}
