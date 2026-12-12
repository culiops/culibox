//go:build linux

package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The read-only bind of a guard nested in the workspace is detached by the
// kernel once the host path is replaced, moved aside or deleted (#400; the fake
// models it, see inBoxStat and, for the mount table a reused box is checked
// from, bindRootLocked): the box then sees the host's current file through its
// writable workspace. These tests pin what reuse does about it: a live box
// is kept and the spawn refused with the remedy, an idle box is recreated.

// boxWrap is one spawn of claude in ws with the extra mounts ms.
func boxWrap(m *Manager, ws, id string, ms []Mount) (string, error) {
	_, _, name, err := m.Wrap(context.Background(), ws, id, BoxKey{}, []string{"claude"}, nil, ms)
	return name, err
}

// replaceByRename gives p new content under a new inode, as an editor that
// saves by rename does.
func replaceByRename(t *testing.T, p, body string) {
	t.Helper()
	tmp := p + ".tmp"
	writeFile(t, tmp, body)
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
}

// setFileIDsLabel replaces box name's LabelFileIDs value, as docker would show it.
func setFileIDsLabel(f *fakeClient, name, v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labels[name][LabelFileIDs] = v
}

// recordedIDs decodes box name's LabelFileIDs.
func recordedIDs(t *testing.T, f *fakeClient, name string) []bornID {
	t.Helper()
	f.mu.Lock()
	v := f.labels[name][LabelFileIDs]
	f.mu.Unlock()
	ids, err := decodeFileIDs(v)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// encodeBorn is encodeFileIDs for a record given as entries.
func encodeBorn(ids []bornID) string {
	var ms []Mount
	for _, b := range ids {
		id := b.ID
		ms = append(ms, Mount{Host: b.Host, Box: b.Box, ID: &id, CheckID: true, kind: mountGuard})
	}
	return encodeFileIDs(ms)
}

// wantKept checks a refusal that kept the live box: one box made, none removed.
func wantKept(t *testing.T, f *fakeClient, err error) {
	t.Helper()
	if !strings.Contains(err.Error(), "still runs 1 session(s) and is kept; end them") {
		t.Fatalf("err = %v, want the live box kept and the remedy named", err)
	}
	if f.runs() != 1 || f.stops() != 0 {
		t.Fatalf("runs=%d stops=%d, want the live box kept", f.runs(), f.stops())
	}
}

const guardDroppedWhy = ": it was replaced on the host since the box started, so the box no longer holds it read-only; refusing"

// A guard replaced on the host while its box has a session: the next spawn is
// refused and names the file and how to recover, and the box is kept. A folder
// guard moved aside (the next spawn makes the folder again) is the same case.
func TestAReplacedGuardRefusesTheNextSpawnIntoALiveBox(t *testing.T) {
	for _, c := range []struct {
		name    string
		guard   string
		replace func(t *testing.T, p string)
	}{
		{"file saved by rename", "CLAUDE.md", func(t *testing.T, p string) { replaceByRename(t, p, "# rules, edited\n") }},
		{"folder moved aside", ".claude", func(t *testing.T, p string) {
			if err := os.Rename(p, p+".old"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, f, ws := guardFlipWorkspace(t)
			claude := filepath.Join(ws, "CLAUDE.md")
			writeFile(t, claude, "# rules\n")
			if _, err := boxWrap(m, ws, "s1", nil); err != nil {
				t.Fatal(err)
			}
			guard := filepath.Join(ws, c.guard)
			c.replace(t, guard)
			_, err := boxWrap(m, ws, "s2", nil)
			if !errors.Is(err, ErrWorkspaceMountChanged) {
				t.Fatalf("err = %v, want ErrWorkspaceMountChanged", err)
			}
			if want := "guard " + guard + guardDroppedWhy; !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			wantKept(t, f, err)
		})
	}
}

// With no session in it, the box whose guard was replaced is removed and the
// same spawn gets a fresh box, which records the file as it is now.
func TestAReplacedGuardRecreatesAnIdleBox(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	name, err := boxWrap(m, ws, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name)
	replaceByRename(t, claude, "# rules, edited\n")
	if _, err := boxWrap(m, ws, "s2", nil); err != nil {
		t.Fatalf("the spawn into the idle box: %v", err)
	}
	if f.runs() != 2 || f.stops() != 1 {
		t.Fatalf("runs=%d stops=%d, want the idle box removed and a fresh one made", f.runs(), f.stops())
	}
	i := slices.IndexFunc(recordedIDs(t, f, name), func(b bornID) bool { return b.Box == claude })
	if i < 0 || !recordedIDs(t, f, name)[i].ID.Same(lstatID(t, claude)) {
		t.Fatalf("the fresh box records %+v, want %s at its identity now %+v", recordedIDs(t, f, name), claude, lstatID(t, claude))
	}
}

// A guard deleted on the host: the box sees no file there, and the next spawn
// (which no longer asks for that guard) is still refused, the box kept.
func TestADeletedGuardRefusesTheNextSpawnIntoALiveBox(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	if _, err := boxWrap(m, ws, "s1", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(claude); err != nil {
		t.Fatal(err)
	}
	_, err := boxWrap(m, ws, "s2", nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged", err)
	}
	if want := "guard " + claude + guardDroppedWhy; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	wantKept(t, f, err)
}

// An editor that writes the file in place keeps its inode, so the bind holds:
// the guard is compared and matches, and the live box is reused.
func TestAGuardEditedInPlaceKeepsTheBox(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	sf := &statFake{}
	sf.install(f)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	name, err := boxWrap(m, ws, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	before := lstatID(t, claude)
	writeFile(t, claude, "# rules, edited in place\n")
	if !lstatID(t, claude).Same(before) {
		t.Fatal("test setup: an in-place write changed the inode")
	}
	if _, err := boxWrap(m, ws, "s2", nil); err != nil {
		t.Fatalf("the second session after an in-place edit: %v", err)
	}
	if f.runs() != 1 || f.stops() != 0 {
		t.Fatalf("runs=%d stops=%d, want the live box reused", f.runs(), f.stops())
	}
	// The created box is checked by stat in it, the workspace and then the guard;
	// the reused one from its mount table, with nothing exec'd into it (#442).
	if sf.n() != 1 || f.execCount() != 1 || f.reads() != 1 {
		t.Fatalf("stat calls = %v, execs %d, table reads %d; want the stat on the created box and one table read on reuse",
			sf.calls, f.execCount(), f.reads())
	}
	if got := sf.calls[0]; !slices.Equal(got[:7], inBoxStatArgv(name, ws)) || !slices.Contains(got[7:], claude) {
		t.Fatalf("the created box's stat = %v, want the workspace and then the guard %s", got, claude)
	}
	// What the reuse compared the guard with: its entry is there, so the check
	// passed; with it gone the same spawn is refused (as a dropped guard is).
	f.showAt(name, claude, "")
	if _, err := boxWrap(m, ws, "s3", nil); !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), "guard "+claude+guardDroppedWhy) {
		t.Fatalf("err = %v, want the guard compared on reuse and refused once its entry is gone", err)
	}
}

// Desk's marker (any extra mount nested in the workspace) dropped the same way
// is refused in its own words.
func TestAReplacedNestedMountUsesItsReplacedMsg(t *testing.T) {
	const msg = "Desk was repaired or changed while its box was running; end the Desk sessions and start again."
	m, f, ws := guardFlipWorkspace(t)
	marker := filepath.Join(ws, ".culibox-desk")
	writeFile(t, marker, "desk\n")
	mounts := func() []Mount {
		return []Mount{{Host: marker, Box: marker, ID: hostIDPtr(t, marker), CheckID: true, ReplacedMsg: msg}}
	}
	if _, err := boxWrap(m, ws, "s1", mounts()); err != nil {
		t.Fatal(err)
	}
	replaceByRename(t, marker, "desk, repaired\n")
	_, err := boxWrap(m, ws, "s2", mounts())
	if !errors.Is(err, ErrContextMountChanged) {
		t.Fatalf("err = %v, want the context-mount refusal", err)
	}
	if !strings.HasPrefix(err.Error(), msg) {
		t.Fatalf("err = %v, want %q", err, msg)
	}
	wantKept(t, f, err)
}

// A record that cannot be read is no record of what the binds hold: a live box
// is refused and kept, an idle one recreated.
func TestAnUnreadableFileIDsLabelIsAMismatch(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	writeFile(t, filepath.Join(ws, "CLAUDE.md"), "# rules\n")
	name, err := boxWrap(m, ws, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	setFileIDsLabel(f, name, "{")
	_, err = boxWrap(m, ws, "s2", nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), "its recorded identities cannot be read") {
		t.Fatalf("err = %v, want the box refused because its record cannot be read", err)
	}
	wantKept(t, f, err)
	m.ReleaseBox(name)
	if _, err := boxWrap(m, ws, "s3", nil); err != nil {
		t.Fatalf("the spawn into the idle box: %v", err)
	}
	if f.runs() != 2 || f.stops() != 1 {
		t.Fatalf("runs=%d stops=%d, want the idle box removed and a fresh one made", f.runs(), f.stops())
	}
}

// A checked mount the box shows but whose creation identity is not recorded is
// refused like an unreadable record. A guard made only after the box started is
// not in the box at all: reuseMounts refuses that one first, as a missing
// required mount.
func TestAMountMissingFromTheFileIDsLabelIsAMismatch(t *testing.T) {
	t.Run("mounted but not recorded", func(t *testing.T) {
		m, f, ws := guardFlipWorkspace(t)
		claude := filepath.Join(ws, "CLAUDE.md")
		writeFile(t, claude, "# rules\n")
		name, err := boxWrap(m, ws, "s1", nil)
		if err != nil {
			t.Fatal(err)
		}
		ids := recordedIDs(t, f, name)
		n := len(ids)
		ids = slices.DeleteFunc(ids, func(b bornID) bool { return b.Box == claude })
		if len(ids) != n-1 {
			t.Fatalf("test setup: %s is not recorded once in %+v", claude, recordedIDs(t, f, name))
		}
		setFileIDsLabel(f, name, encodeBorn(ids))
		_, err = boxWrap(m, ws, "s2", nil)
		if !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), "its recorded identities cannot be read") {
			t.Fatalf("err = %v, want the box refused because its record misses a checked mount", err)
		}
		wantKept(t, f, err)
		m.ReleaseBox(name)
		if _, err := boxWrap(m, ws, "s3", nil); err != nil {
			t.Fatalf("the spawn into the idle box: %v", err)
		}
		if f.runs() != 2 || f.stops() != 1 {
			t.Fatalf("runs=%d stops=%d, want the idle box removed and a fresh one made", f.runs(), f.stops())
		}
	})
	t.Run("made after the box started", func(t *testing.T) {
		m, f, ws := guardFlipWorkspace(t)
		if _, err := boxWrap(m, ws, "s1", nil); err != nil {
			t.Fatal(err)
		}
		claude := filepath.Join(ws, "CLAUDE.md")
		writeFile(t, claude, "# rules\n")
		_, err := boxWrap(m, ws, "s2", nil)
		if !errors.Is(err, ErrBoxUnavailable) || !strings.Contains(err.Error(), "was started without "+claude) {
			t.Fatalf("err = %v, want the live box refused for lacking the guard", err)
		}
		if f.runs() != 1 || f.stops() != 0 {
			t.Fatalf("runs=%d stops=%d, want the live box kept", f.runs(), f.stops())
		}
	})
}

// One destination recorded twice is not a record a build writes: refused like
// an unreadable one.
func TestADuplicateFileIDsEntryIsAMismatch(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	writeFile(t, filepath.Join(ws, "CLAUDE.md"), "# rules\n")
	name, err := boxWrap(m, ws, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := recordedIDs(t, f, name)
	setFileIDsLabel(f, name, encodeBorn(append(ids, ids[0])))
	_, err = boxWrap(m, ws, "s2", nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), "its recorded identities cannot be read") {
		t.Fatalf("err = %v, want the box refused because its record names a mount twice", err)
	}
	wantKept(t, f, err)
}

// ext4 gives a freed inode number to the next file: after two saves by rename
// the host path can have the very dev:ino the guard's bind was made on (measured
// on ext4, #400), while the box, whose bind dropped at the first save, shows
// that new file through its writable workspace. Only the birth time tells it
// from the file the bind was made on. The fake shows the host path with the
// recorded dev:ino and the new file's birth time; once a box is removed, a new
// bind is made on the file as the host reads it.
func TestAGuardWhoseInodeNumberCameBackIsToldApartByItsBirthTime(t *testing.T) {
	for _, idle := range []bool{false, true} {
		t.Run(map[bool]string{false: "live box kept", true: "idle box recreated"}[idle], func(t *testing.T) {
			m, f, ws := guardFlipWorkspace(t)
			claude := filepath.Join(ws, "CLAUDE.md")
			writeFile(t, claude, "# rules\n")
			name, err := boxWrap(m, ws, "s1", nil)
			if err != nil {
				t.Fatal(err)
			}
			born := lstatID(t, claude)
			if born.Birth == 0 {
				t.Skip("this filesystem keeps no birth time")
			}
			replaceByRename(t, claude, "# one\n")
			replaceByRename(t, claude, "# two\n")
			now := lstatID(t, claude)
			if now.Birth == born.Birth {
				t.Fatal("test setup: two saves kept the birth time")
			}
			came := FileID{Dev: born.Dev, Ino: born.Ino, Birth: now.Birth}
			if !(FileID{Dev: came.Dev, Ino: came.Ino}).Same(born) {
				t.Fatal("test setup: dev:ino alone must match the recorded identity")
			}
			f.mu.Lock()
			f.idOf = func(p string) (FileID, error) {
				if p == claude {
					return came, nil
				}
				return hostID(p)
			}
			f.stopHook = func(string) {
				f.mu.Lock()
				f.idOf = nil
				f.mu.Unlock()
			}
			f.mu.Unlock()
			if idle {
				m.ReleaseBox(name)
			}
			_, err = boxWrap(m, ws, "s2", nil)
			if idle {
				if err != nil {
					t.Fatalf("the spawn into the idle box: %v", err)
				}
				if f.runs() != 2 || f.stops() != 1 {
					t.Fatalf("runs=%d stops=%d, want the idle box removed and a fresh one made", f.runs(), f.stops())
				}
				return
			}
			if !errors.Is(err, ErrWorkspaceMountChanged) {
				t.Fatalf("err = %v, want ErrWorkspaceMountChanged", err)
			}
			if want := "guard " + claude + guardDroppedWhy; !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			wantKept(t, f, err)
		})
	}
}
