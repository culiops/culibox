//go:build linux

package box

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// guardBox is one live box in a workspace whose CLAUDE.md is guarded: the
// manager, the fake, the workspace, the guard's path and the box's name.
func guardBox(t *testing.T) (m *Manager, f *fakeClient, ws, claude, name string) {
	t.Helper()
	m, f, ws = guardFlipWorkspace(t)
	claude = filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	name, err := boxWrap(m, ws, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	return m, f, ws, claude, name
}

// A guard saved by rename while its box has a session is named by the check
// within one pass, and the box is not touched.
func TestCheckGuardsFlagsAReplacedGuardOfALiveBox(t *testing.T) {
	m, f, _, claude, name := guardBox(t)
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("before any change: %v, want none", got)
	}
	replaceByRename(t, claude, "# rules, edited\n")
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, claude)
	}
	if f.stops() != 0 || f.runs() != 1 {
		t.Fatalf("runs=%d stops=%d, want the box left alone", f.runs(), f.stops())
	}
}

// A copy comes back: changing it does not change what the manager holds.
func TestCheckGuardsReturnsACopy(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	replaceByRename(t, claude, "# rules, edited\n")
	m.CheckGuards(context.Background())
	got := m.DroppedGuards(name)
	got[0] = "changed"
	if again := m.DroppedGuards(name); !slices.Equal(again, []string{claude}) {
		t.Fatalf("DroppedGuards after a caller wrote to its answer = %v", again)
	}
}

func TestCheckGuardsFlagsADeletedGuard(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	if err := os.Remove(claude); err != nil {
		t.Fatal(err)
	}
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, claude)
	}
}

// A folder guard moved aside is the same.
func TestCheckGuardsFlagsAFolderGuardMovedAside(t *testing.T) {
	m, _, ws, _, name := guardBox(t)
	dir := filepath.Join(ws, ".claude")
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{dir}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, dir)
	}
}

// An editor that writes in place keeps the inode and the birth time: the bind
// holds, nothing to say.
func TestCheckGuardsIgnoresAnInPlaceEdit(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	writeFile(t, claude, "# rules, edited in place\n")
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards = %v, want none", got)
	}
}

// A flagged guard stays flagged on the next pass, and the entry is gone once the
// host path is back as it was (the same file), so a stale warning does not last.
func TestCheckGuardsFlagIsRecomputedEachPass(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	if err := os.Rename(claude, claude+".aside"); err != nil {
		t.Fatal(err)
	}
	m.CheckGuards(context.Background())
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, claude)
	}
	if err := os.Rename(claude+".aside", claude); err != nil {
		t.Fatal(err)
	}
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards after the file came back = %v, want none", got)
	}
}

// A box with no session is not looked at: the next spawn into it compares and
// recreates it, so a flag would only be noise.
func TestCheckGuardsSkipsIdleBoxes(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	m.ReleaseBox(name)
	replaceByRename(t, claude, "# rules, edited\n")
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards of an idle box = %v, want none", got)
	}
}

// A flag does not outlive the sessions: once the box is idle the next pass
// clears it.
func TestCheckGuardsClearsTheFlagOfABoxThatWentIdle(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	replaceByRename(t, claude, "# rules, edited\n")
	m.CheckGuards(context.Background())
	m.ReleaseBox(name)
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards of a box that went idle = %v, want none", got)
	}
}

func TestCheckGuardsForgetsAGoneBox(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	replaceByRename(t, claude, "# rules, edited\n")
	m.CheckGuards(context.Background())
	if m.DroppedGuards(name) == nil {
		t.Fatal("test setup: the replaced guard was not flagged")
	}
	m.boxGone(name)
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards after boxGone = %v, want none", got)
	}
	m.mu.Lock()
	_, has := m.born[name]
	m.mu.Unlock()
	if has {
		t.Fatal("boxGone left the box's born record")
	}
}

// A box this manager did not create or reuse (adopted after a restart) has its
// record read from the box's label once, with one InspectMounts, whatever the
// number of passes, and it still flags.
func TestCheckGuardsReadsTheLabelOnceForABoxItDidNotCreate(t *testing.T) {
	m, f, _, claude, name := guardBox(t)
	m2, err := New(m.opts)
	if err != nil {
		t.Fatal(err)
	}
	m2.AdoptBox(name)
	replaceByRename(t, claude, "# rules, edited\n")
	f.mu.Lock()
	before := f.inspectCalls
	f.mu.Unlock()
	m2.CheckGuards(context.Background())
	m2.CheckGuards(context.Background())
	f.mu.Lock()
	calls := f.inspectCalls - before
	f.mu.Unlock()
	if calls != 1 {
		t.Fatalf("inspect calls over two passes = %d, want 1", calls)
	}
	if got := m2.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, claude)
	}
}

// A box that cannot be read (docker fails) stores nothing and is asked again on
// the next pass: when that read succeeds, its guard is flagged.
func TestCheckGuardsRetriesAnUnreadableBox(t *testing.T) {
	m, f, _, claude, name := guardBox(t)
	m2, err := New(m.opts)
	if err != nil {
		t.Fatal(err)
	}
	m2.AdoptBox(name)
	replaceByRename(t, claude, "# rules, edited\n")
	f.mu.Lock()
	f.mountsErr = errInspectBad
	before := f.inspectCalls
	f.mu.Unlock()
	m2.CheckGuards(context.Background())
	if got := m2.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards after a failed read = %v, want none", got)
	}
	f.mu.Lock()
	f.mountsErr = nil
	f.mu.Unlock()
	m2.CheckGuards(context.Background())
	f.mu.Lock()
	calls := f.inspectCalls - before
	f.mu.Unlock()
	if calls != 2 {
		t.Fatalf("inspect calls over two passes = %d, want 2", calls)
	}
	if got := m2.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards after the retry = %v, want [%s]", got, claude)
	}
	// Read, it is not asked a third time.
	m2.CheckGuards(context.Background())
	f.mu.Lock()
	calls = f.inspectCalls - before
	f.mu.Unlock()
	if calls != 2 {
		t.Fatalf("inspect calls over three passes = %d, want 2", calls)
	}
}

// A workspace the agent made unreadable does not clear a warning: the path
// cannot be read, which is not a file that changed, so the last pass's answer
// stands, flagged or not.
func TestCheckGuardsKeepsTheLastAnswerForAnUnreadablePath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 000 does not stop a statx, so no permission error can be made")
	}
	m, _, ws, claude, name := guardBox(t)
	replaceByRename(t, claude, "# rules, edited\n")
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("pass 1: DroppedGuards = %v, want [%s]", got, claude)
	}
	if err := os.Chmod(ws, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ws, 0o755) })
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("pass 2, workspace unreadable: DroppedGuards = %v, want it still [%s]", got, claude)
	}
}

// The same for a guard that was not flagged: an unreadable workspace does not
// raise a warning either.
func TestCheckGuardsDoesNotFlagAnUnreadablePathThatWasNotFlagged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod 000 does not stop a statx, so no permission error can be made")
	}
	m, _, ws, _, name := guardBox(t)
	m.CheckGuards(context.Background())
	if err := os.Chmod(ws, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ws, 0o755) })
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards with an unreadable workspace = %v, want none", got)
	}
}

// A box an older CuliBox made carries no record: nothing is flagged.
func TestCheckGuardsSaysNothingOfABoxWithoutARecord(t *testing.T) {
	m, f, _, claude, name := guardBox(t)
	olden(f, name)
	m2, err := New(m.opts)
	if err != nil {
		t.Fatal(err)
	}
	m2.AdoptBox(name)
	replaceByRename(t, claude, "# rules, edited\n")
	m2.CheckGuards(context.Background())
	if got := m2.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards = %v, want none for a box with no record", got)
	}
}

// A mount whose host path is not its in-box path is compared at the host path.
func TestCheckGuardsUsesTheHostPath(t *testing.T) {
	m, _, ws := guardFlipWorkspace(t)
	other := realTemp(t)
	host := filepath.Join(other, "rules.md")
	writeFile(t, host, "# rules\n")
	inBox := filepath.Join(ws, "RULES.md")
	fi, err := os.Lstat(host)
	if err != nil {
		t.Fatal(err)
	}
	id, err := MountID(host, fi)
	if err != nil || id == nil {
		t.Fatalf("MountID = %v, %v", id, err)
	}
	if _, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil,
		[]Mount{{Host: host, Box: inBox, ID: id, CheckID: true, kind: mountGuard}}); err != nil {
		t.Fatal(err)
	} else {
		replaceByRename(t, host, "# rules, edited\n")
		m.CheckGuards(context.Background())
		if got := m.DroppedGuards(name); !slices.Equal(got, []string{host}) {
			t.Fatalf("DroppedGuards = %v, want [%s]", got, host)
		}
	}
}

// ext4 gives a freed inode number to the next file: a replacement that comes
// back with the old device and inode but another birth time is still flagged.
func TestCheckGuardsSeesABirthTimeChangeOnTheSameInode(t *testing.T) {
	m, _, _, claude, name := guardBox(t)
	m.mu.Lock()
	ids := slices.Clone(m.born[name])
	m.mu.Unlock()
	i := slices.IndexFunc(ids, func(b bornID) bool { return b.Host == claude })
	if i < 0 || ids[i].ID.Birth == 0 {
		t.Skipf("this filesystem keeps no birth time (%+v)", ids)
	}
	ids[i].ID.Birth++ // the file the bind was made on was born a moment ago
	m.mu.Lock()
	m.born[name] = ids
	m.mu.Unlock()
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, claude)
	}
}

// A spawn that reuses a live box records its label, so the check needs no docker
// call for it, and flags the replaced guard.
func TestCheckGuardsNeedsNoInspectForABoxASpawnReused(t *testing.T) {
	m, f, ws, claude, name := guardBox(t)
	m2, err := New(m.opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := boxWrap(m2, ws, "s2", nil); err != nil {
		t.Fatal(err)
	}
	if f.runs() != 1 {
		t.Fatalf("runs = %d, want the live box reused", f.runs())
	}
	replaceByRename(t, claude, "# rules, edited\n")
	f.mu.Lock()
	before := f.inspectCalls
	f.mu.Unlock()
	m2.CheckGuards(context.Background())
	f.mu.Lock()
	calls := f.inspectCalls - before
	f.mu.Unlock()
	if calls != 0 {
		t.Fatalf("inspect calls = %d, want none", calls)
	}
	if got := m2.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, claude)
	}
}

// outsideCtx is a context path outside the workspace: a file the user edits on
// the host, bound read-only at its own path.
func outsideCtx(t *testing.T) (host string, mount Mount) {
	t.Helper()
	host = filepath.Join(realTemp(t), "notes.md")
	writeFile(t, host, "# notes\n")
	return host, Mount{Host: host, Box: host, ID: hostIDPtr(t, host), CheckID: true}
}

// A context path outside the workspace keeps its bind when the host path is
// replaced (its mount point is in the box's own filesystem), so a save by rename
// there is routine and is not flagged; a guard in the workspace beside it still
// is. The label keeps the context path: reuse compares it.
func TestCheckGuardsIgnoresAContextPathOutsideTheWorkspace(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	host, mt := outsideCtx(t)
	name, err := boxWrap(m, ws, "s1", []Mount{mt})
	if err != nil {
		t.Fatal(err)
	}
	if ids := recordedIDs(t, f, name); !slices.ContainsFunc(ids, func(b bornID) bool { return b.Host == host }) {
		t.Fatalf("the label records %+v, want the context path %s too", ids, host)
	}
	replaceByRename(t, host, "# notes, edited\n")
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards after a context path outside the workspace was saved = %v, want none", got)
	}
	replaceByRename(t, claude, "# rules, edited\n")
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want only the guard [%s]", got, claude)
	}
}

// The same for a box adopted after a restart: its record is read from its labels
// and filtered by the workspace label.
func TestCheckGuardsIgnoresAContextPathOutsideTheWorkspaceOfAnAdoptedBox(t *testing.T) {
	m, _, ws := guardFlipWorkspace(t)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	host, mt := outsideCtx(t)
	name, err := boxWrap(m, ws, "s1", []Mount{mt})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := New(m.opts)
	if err != nil {
		t.Fatal(err)
	}
	m2.AdoptBox(name)
	replaceByRename(t, host, "# notes, edited\n")
	m2.CheckGuards(context.Background())
	if got := m2.DroppedGuards(name); got != nil {
		t.Fatalf("DroppedGuards = %v, want none", got)
	}
	replaceByRename(t, claude, "# rules, edited\n")
	m2.CheckGuards(context.Background())
	if got := m2.DroppedGuards(name); !slices.Equal(got, []string{claude}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, claude)
	}
}

// A context path inside the workspace is bound in the workspace's own mount, so
// it is detached like a guard and is flagged.
func TestCheckGuardsFlagsAContextPathInsideTheWorkspace(t *testing.T) {
	m, _, ws := guardFlipWorkspace(t)
	inside := filepath.Join(ws, "docs.md")
	writeFile(t, inside, "# docs\n")
	name, err := boxWrap(m, ws, "s1", []Mount{{Host: inside, Box: inside, ID: hostIDPtr(t, inside), CheckID: true}})
	if err != nil {
		t.Fatal(err)
	}
	replaceByRename(t, inside, "# docs, edited\n")
	m.CheckGuards(context.Background())
	if got := m.DroppedGuards(name); !slices.Equal(got, []string{inside}) {
		t.Fatalf("DroppedGuards = %v, want [%s]", got, inside)
	}
}

// A workspace path that holds a newline is still recognised: the filter compares
// the label's path as it is.
func TestNestedBornKeepsOnlyWhatIsInsideTheWorkspace(t *testing.T) {
	ws := "/w/new\nline"
	ids := []bornID{
		{Box: ws + "/CLAUDE.md", Host: "/h/a"},
		{Box: ws, Host: "/h/ws"},
		{Box: "/elsewhere/c", Host: "/h/c"},
		{Box: ws + "x/CLAUDE.md", Host: "/h/d"},
	}
	got := nestedBorn(ids, ws)
	if len(got) != 1 || got[0].Host != "/h/a" {
		t.Fatalf("nestedBorn = %+v, want only the file inside the workspace", got)
	}
	if got := nestedBorn(ids, ""); got == nil || len(got) != 0 {
		t.Fatalf("nestedBorn with no workspace = %#v, want an empty non-nil record", got)
	}
}
