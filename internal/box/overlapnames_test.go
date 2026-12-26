package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// #474: the folders of two boxes are compared by what the disk and the mount table
// say, not by their paths alone.

// Two names of one folder overlap, in either order, as do a folder and what holds
// it. When one is gone its path says where it would be.
func TestOverlapsUnderAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, "a", "sub"), filepath.Join(nfc, "b"))
	oneFolderTwoNames(t, nfc, nfd)
	bothTables(t, func(t *testing.T) {
		for _, c := range []struct {
			a, b string // in nfc, in nfd
			want bool
		}{
			{"a", "a", true},
			{"a", "a/sub", true},
			{"a/sub", "a", true},
			{"", "a", true},
			{"a", "b", false},
			{"a/sub", "b", false},
			{"a", "a/gone", true}, // it would be in the other
			{"a", "gone", false},
			{"gone", "gone", false}, // neither is there: the paths, and they are apart
			{"a", "ab", false},
		} {
			x, y := filepath.Join(nfc, c.a), filepath.Join(nfd, c.b)
			if Overlaps(x, y) != c.want || Overlaps(y, x) != c.want {
				t.Errorf("Overlaps(%s, %s) = %v, %v the other way, want %v", x, y, Overlaps(x, y), Overlaps(y, x), c.want)
			}
		}
		// Gone, and in the folder by its path.
		if gone := filepath.Join(nfd, "gone"); !Overlaps(gone, filepath.Join(gone, "sub")) || Overlaps(gone, filepath.Join(nfd, "gone2")) {
			t.Error("two folders that are gone are not compared by their paths")
		}
	})
}

func TestOverlapsThroughBindMount(t *testing.T) {
	base := ctxTmp(t)
	a, b, bind := filepath.Join(base, "a"), filepath.Join(base, "b"), filepath.Join(base, "bind")
	mkdirs(t, filepath.Join(a, "sub"), b, filepath.Join(bind, "sub"))
	withMountInfo(t, rootMount+mountLine(2, 1, "8:1", a, bind), nil, binds(map[string]string{bind: a}))
	for _, c := range []struct {
		x, y string
		want bool
	}{
		{a, bind, true}, {filepath.Join(a, "sub"), bind, true}, {a, filepath.Join(bind, "sub"), true},
		{filepath.Join(a, "sub"), filepath.Join(bind, "sub"), true}, {b, bind, false}, {b, filepath.Join(bind, "sub"), false},
	} {
		if Overlaps(c.x, c.y) != c.want || Overlaps(c.y, c.x) != c.want {
			t.Errorf("Overlaps(%s, %s) = %v, %v the other way, want %v", c.x, c.y, Overlaps(c.x, c.y), Overlaps(c.y, c.x), c.want)
		}
	}
	// A table that cannot be read leaves the paths and the identity.
	withMountInfo(t, "", errors.New("denied"), nil)
	if Overlaps(a, b) || !Overlaps(a, filepath.Join(a, "sub")) {
		t.Error("without the table the paths do not decide")
	}
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, nfc)
	oneFolderTwoNames(t, nfc, nfd)
	if !Overlaps(nfc, nfd) {
		t.Error("without the table one folder under two names is not seen")
	}
}

// A path that is not absolute is not a place on the disk.
func TestOverlapsReadsNoRelativePath(t *testing.T) {
	lstat := diskLstat
	t.Cleanup(func() { diskLstat = lstat })
	diskLstat = func(p string) (os.FileInfo, error) { t.Errorf("%q is read", p); return nil, os.ErrNotExist }
	for _, c := range [][2]string{{"w/a", "w/b"}, {"", "w"}} {
		if Overlaps(c[0], c[1]) {
			t.Errorf("Overlaps(%q, %q)", c[0], c[1])
		}
	}
}

// The boxes of one folder under two names: every check that keeps two boxes, or a
// box and a write window, out of one folder sees it.
func TestClaimsSeeAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, "ws", "sub"), filepath.Join(nfc, "other"))
	oneFolderTwoNames(t, nfc, nfd)
	ctx := context.Background()
	for _, c := range []struct {
		ws   string // of the other box
		held bool
	}{
		{filepath.Join(nfd, "ws"), true},
		{filepath.Join(nfd, "ws", "sub"), true},
		{nfd, true},
		{filepath.Join(nfd, "other"), false},
		{filepath.Join(nfd, "gone"), false},
	} {
		t.Run(strings.TrimPrefix(c.ws, base), func(t *testing.T) {
			m, f := boundMgr(t)
			cwd := filepath.Join(nfc, "ws")
			f.others = []BoxInfo{{Name: "ab-box-prod1", Workspace: c.ws, State: "running", Instance: "PROD", Claims: true}}
			if _, busy := OtherInstanceHolds(f.others, cwd, m.opts.Instance); busy != c.held {
				t.Errorf("OtherInstanceHolds = %v", busy)
			}
			if gb, err := m.GrantBlocker(ctx, cwd, ""); err != nil || (gb.Why != "") != c.held {
				t.Errorf("GrantBlocker = %q, %v", gb.Why, err)
			}
			if _, err := wrapIn(m, cwd, "elev-1", true); errors.Is(err, ErrWorkspaceHeld) != c.held || !c.held && err != nil {
				t.Errorf("Wrap = %v, want held %v", err, c.held)
			}
		})
	}
}

// The same for what is left of a session that ended, and for a Host session, which
// have no box in the list.
func TestHoldsSeeAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, "ws"), filepath.Join(nfc, "other"))
	oneFolderTwoNames(t, nfc, nfd)
	for _, kind := range []string{"ended", "host"} {
		for ws, held := range map[string]bool{"ws": true, "": true, "other": false} {
			t.Run(kind+" "+ws, func(t *testing.T) {
				m, _ := boundMgr(t)
				at := filepath.Join(nfd, ws)
				if kind == "host" {
					m.SetHostHolds(func() []HostHold { return []HostHold{{Workspace: at, Why: "a window is open"}} })
				} else {
					newHoldSet(m).set("gone-1", "its credentials stay valid")
					m.mu.Lock()
					m.ended["ab-box-gone"] = endedHold{sid: "gone-1", ws: at}
					m.mu.Unlock()
				}
				if _, _, err := wrapPlain(m, filepath.Join(nfc, "ws"), "sh-1"); errors.Is(err, ErrWorkspaceHeld) != held || !held && err != nil {
					t.Errorf("Wrap = %v, want held %v", err, held)
				}
			})
		}
	}
}

// The programs of a folder are written by a box that holds it, not by one in a
// folder of it or beside it.
func TestClaimCoveringSeesAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, "tools", "sub"), filepath.Join(nfc, "other"))
	oneFolderTwoNames(t, nfc, nfd)
	m, f := boundMgr(t)
	for ws, want := range map[string]bool{"tools": true, "": true, "tools/sub": false, "other": false} {
		f.others = []BoxInfo{{Name: "ab-box-prod1", Workspace: filepath.Join(nfd, ws), State: "running", Instance: "PROD", Claims: true}}
		gb, err := m.ClaimCovering(context.Background(), filepath.Join(nfc, "tools"), "")
		if err != nil || (gb.Why != "") != want {
			t.Errorf("a box over %q: %q, %v, want held %v", ws, gb.Why, err, want)
		}
	}
}

// Another box's workspace on a disk that does not answer is compared by its path:
// it is not on the disk of a folder that answers, and refusing would close every
// folder. All of them cost one time limit, because opMu is held.
func TestHungWorkspaceOfAnotherBox(t *testing.T) {
	base := ctxTmp(t)
	net, ws := filepath.Join(base, "net"), filepath.Join(base, "ws")
	mkdirs(t, filepath.Join(net, "a"), filepath.Join(net, "b"), ws)
	m, f := boundMgr(t)
	hangDisk(t, net)
	for i := range 30 { // one after the other they would take longer than soon waits
		dir := "p" + strconv.Itoa(i)
		f.others = append(f.others, BoxInfo{Name: "ab-box-" + dir, Workspace: filepath.Join(net, dir), State: "running", Instance: "PROD", Claims: true})
	}
	soon(t, "a start in another folder", func() {
		if _, err := wrapIn(m, ws, "elev-1", true); err != nil {
			t.Errorf("Wrap = %v", err)
		}
	})
	soon(t, "the comparison", func() {
		if !Overlaps(filepath.Join(net, "a"), filepath.Join(net, "a", "sub")) || Overlaps(filepath.Join(net, "a"), ws) || Overlaps(ws, filepath.Join(net, "a")) {
			t.Error("the paths do not decide")
		}
	})
}

// Many folders are compared in one time limit, each with an answer of its own.
func TestOverlapsEach(t *testing.T) {
	base := ctxTmp(t)
	net, ws := filepath.Join(base, "net"), filepath.Join(base, "ws")
	mkdirs(t, net, filepath.Join(ws, "sub"))
	hangDisk(t, net)
	others := []string{filepath.Join(ws, "sub"), base + "/x"}
	for i := range 20 {
		others = append(others, filepath.Join(net, "p"+strconv.Itoa(i)))
	}
	soon(t, "the comparison", func() {
		for i, hit := range OverlapsEach(ws, others) {
			if hit != (i == 0) {
				t.Errorf("%s: %v", others[i], hit)
			}
		}
	})
}
