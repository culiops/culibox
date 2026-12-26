package bundle

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// sizeInfo is a regular file that says it holds size bytes.
type sizeInfo struct{ size int64 }

func (i sizeInfo) Name() string       { return "f" }
func (i sizeInfo) Size() int64        { return i.size }
func (i sizeInfo) Mode() fs.FileMode  { return 0o444 }
func (i sizeInfo) ModTime() time.Time { return time.Time{} }
func (i sizeInfo) IsDir() bool        { return false }
func (i sizeInfo) Sys() any           { return nil }

// grows is a file that says it holds nothing and gives n bytes when read, as
// the files of /proc do; then the read ends, or fails (broken). The pipe ends, so
// a copy with no limit cannot fill the disk of whoever runs this.
func grows(t *testing.T, n int, broken bool) HostFile {
	t.Helper()
	return HostFile{Info: sizeInfo{0}, Open: func() (*os.File, error) {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		go func() {
			w.Write(make([]byte, n)) // ends early when the reader closes
			if broken {
				r.SetReadDeadline(time.Now())
				return // not closed: a close would be an end, not a failure
			}
			w.Close()
		}()
		t.Cleanup(func() { w.Close() })
		return r, nil
	}}
}

func has(t *testing.T, dir, rel string) bool {
	t.Helper()
	_, err := os.Lstat(filepath.Join(dir, rel))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// What counts against the cap is what the files give, not the size they say they
// have. A file cut there is not in the bundle, the user is told, and nothing after
// it is even opened.
func TestBundleCapCountsWhatIsRead(t *testing.T) {
	const kb = 1 << 10
	for name, tc := range map[string]struct {
		max  int64
		give []int // each file says 0
		in   int   // how many come along; the next one, if any, is cut
	}{
		"one file over the real cap":  {maxBundleBytes, []int{maxBundleBytes + 1<<20}, 0},
		"one byte over":               {64 * kb, []int{64*kb + 1}, 0},
		"exactly the cap":             {64 * kb, []int{64 * kb}, 1},
		"together over":               {64 * kb, []int{40 * kb, 40 * kb}, 1},
		"an empty one after the full": {64 * kb, []int{64 * kb, 0}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			c := &bundleCopy{to: dir, max: tc.max, sums: map[string]string{}}
			for i, n := range tc.give {
				rel := "commands/" + string(rune('a'+i))
				var drops []Drop
				err := c.add("commands", rel, grows(t, n, false), func(d Drop) { drops = append(drops, d) })
				in := i < tc.in
				if _, sum := c.sums[rel]; has(t, dir, rel) != in || sum != in {
					t.Errorf("%s in the bundle: %v, in the lock: %v, want %v", rel, has(t, dir, rel), sum, in)
				}
				if in && (err != nil || len(drops) != 0) {
					t.Errorf("%s: %v, drops %+v, want it copied", rel, err, drops)
				}
				if !in && (!errors.Is(err, errBundleFull) || len(drops) != 1 || drops[0].Name != rel || drops[0].Reason != ReasonOverCap) {
					t.Errorf("%s: %v, drops %+v, want the end of the copy and one drop", rel, err, drops)
				}
				if c.bytes > tc.max+1 {
					t.Errorf("%d bytes read, the cap is %d", c.bytes, tc.max)
				}
			}
		})
	}
}

// At a cap the walk itself ends: no later file of the entry is visited, and the
// later entries are left out with a reason of their own.
func TestBundleStopsAtTheCap(t *testing.T) {
	_, src, m := linkSource(t)
	big := filepath.Join(src, "agents", "big.md")
	impWrite(t, big, "x")
	if err := os.Truncate(big, maxBundleBytes+1); err != nil { // sparse: it takes no room
		t.Fatal(err)
	}
	impWrite(t, filepath.Join(src, "agents", "zz.md"), "z\n")
	b := ensure(t, m)
	wantFile(t, b, "CLAUDE.md", "# rules\n")
	for _, n := range []string{"agents/big.md", "agents/zz.md", "commands/own.md"} {
		if has(t, b.Dir, n) {
			t.Errorf("%s was copied after the cap", n)
		}
	}
	if got := dropReason(b, "agents/big.md"); got != ReasonOverCap {
		t.Errorf("the file that is too large: %q", got)
	}
	if got := dropReason(b, "agents"); got != "" {
		t.Errorf("agents: %q, want the file named and not its folder", got)
	}
	if got := dropReason(b, "commands"); got != ReasonAfterCap {
		t.Errorf("commands: %q", got)
	}

	visited := 0
	err := m.walkAllowed(m.bundleGuard(), "agents", func(string, HostFile) error { visited++; return walkStop{errBundleFull} },
		func(d Drop) { t.Errorf("drop %+v", d) })
	if visited != 1 || !errors.Is(err, errBundleFull) {
		t.Errorf("%d files visited, %v, want the walk to end at the first", visited, err)
	}
}

// A copy that breaks off half way leaves no half file, and says so.
func TestBundleCopyThatFailsLeavesNoPart(t *testing.T) {
	for name, tc := range map[string]struct {
		f    func(t *testing.T) HostFile
		prep func(t *testing.T, at string)
	}{
		"the read fails": {func(t *testing.T) HostFile { return grows(t, 8<<10, true) }, nil},
		"the write fails": {func(t *testing.T) HostFile { return grows(t, 8<<10, false) }, func(t *testing.T, at string) {
			if _, err := os.Stat("/dev/full"); err != nil {
				t.Skip("no /dev/full here")
			}
			symlink(t, "/dev/full", at) // each write: no space left on the device
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			c := &bundleCopy{to: dir, max: maxBundleBytes, sums: map[string]string{}}
			if tc.prep != nil {
				tc.prep(t, filepath.Join(dir, "commands", "x.md"))
			}
			err := c.add("commands", "commands/x.md", tc.f(t), func(d Drop) { t.Errorf("drop %+v, want it through the walk", d) })
			if got := walkDropReason(err); got != ReasonNotCopied {
				t.Errorf("err = %v, reason %q, want %q", err, got, ReasonNotCopied)
			}
			if has(t, dir, "commands/x.md") || len(c.sums) != 0 {
				t.Errorf("a part is left in the bundle; lock %v", c.sums)
			}
			// The rest still comes along.
			if err := c.add("commands", "commands/y.md", grows(t, 3, false), func(Drop) {}); err != nil || !has(t, dir, "commands/y.md") {
				t.Errorf("the next file: %v", err)
			}
		})
	}
}
