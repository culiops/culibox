package library

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A plugin entry p, its versions staged from real folders with real plugin
// inventories (Task 11: plugins in 1c's update flow).

const pluginManifestV1 = `{"name":"p","version":"1.0.0"}`

// pluginFiles is the files of version body of the plugin p: a manifest, a
// command and, when extra is set, those files too.
func pluginFiles(body string, extra map[string]string) map[string]string {
	files := map[string]string{
		".claude-plugin/plugin.json": pluginManifestV1,
		"commands/run.md":            "---\ndescription: Run it\n---\n" + body + "\n",
	}
	for k, v := range extra {
		files[k] = v
	}
	return files
}

// stagePlugin stages a plugin folder under <data>/library/tmp/<id>/p, as the
// fetch stages one, and returns it with its plugin inventory.
func (ts testStore) stagePlugin(t *testing.T, id string, files map[string]string) (string, Inventory) {
	t.Helper()
	dir := filepath.Join(ts.data, DirName, "tmp", id, "p")
	for p, body := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(p, "*") {
			p, mode = strings.TrimSuffix(p, "*"), 0o755
		}
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(full, mode); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := BuildPluginInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, inv
}

func (ts testStore) addPlugin(t *testing.T, c byte, f *Follows) Entry {
	t.Helper()
	dir, inv := ts.stagePlugin(t, "add-"+string(c), pluginFiles("current", nil))
	e := Entry{Name: "p", Kind: KindPlugin, Origin: OriginAdded,
		Source:  Source{Type: "git", Repo: "github.com/o/r", Path: "plugins/p", Follows: f},
		Version: Version{Commit: commitOf(c), Inventory: &inv}}
	if f != nil && f.Kind == "tag" {
		e.Version.Tag = "v1.0.0"
	}
	if err := ts.Add(e, dir, "web"); err != nil {
		t.Fatal(err)
	}
	got, _ := ts.Get(KindPlugin, "p")
	return got
}

// readyPlugin places the version of commit c of p with files beside the
// current one and records it as the ready candidate, as the daily pass does.
func (ts testStore) readyPlugin(t *testing.T, c byte, tag string, files map[string]string, review bool) time.Time {
	t.Helper()
	cur, _ := ts.Get(KindPlugin, "p")
	dir, inv := ts.stagePlugin(t, "found-"+string(c), files)
	seen := fixedNow.Add(time.Hour)
	v := Version{Commit: commitOf(c), Tag: tag, Seen: seen, Inventory: &inv}
	if err := ts.PlaceVersionOf(cur, v, dir); err != nil {
		t.Fatal(err)
	}
	u := &Update{Candidate: v.Commit, CandidateTag: tag, FirstSeen: seen, Review: review, LastReached: offerAt(seen),
		Sightings: []Sighting{{Commit: v.Commit, Tag: tag, FirstSeen: seen}}}
	u.MarkReady(v, FetchWant{Ref: "refs/tags/" + tag, Object: v.Commit, Commit: v.Commit, Tag: tag, Offer: v.Commit})
	if _, err := ts.SetUpdateOf(cur, u); err != nil {
		t.Fatal(err)
	}
	return offerAt(seen)
}

func (ts testStore) pluginVersionPath(c byte, parts ...string) string {
	return filepath.Join(append([]string{ts.data, DirName, "versions", "plugin", "p", commitOf(c), "files"}, parts...)...)
}

func TestPlaceVersionPlugin(t *testing.T) {
	ts := newTestStore(t)
	ts.addPlugin(t, 'a', tagFollows)
	ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", nil), false)
	if got := readText(t, ts.pluginVersionPath('b', "commands", "run.md")); !strings.Contains(got, "newer") {
		t.Fatalf("the stored candidate = %q", got)
	}
	dir, err := ts.VersionDir(KindPlugin, "p", commitOf('b'))
	if err != nil || dir != ts.pluginVersionPath('b') {
		t.Fatalf("VersionDir = %q, %v", dir, err)
	}
	e, _ := ts.Get(KindPlugin, "p")
	if e.Update == nil || e.Update.Ready == nil || e.Update.Ready.Inventory.Plugin == nil {
		t.Fatalf("the ready version lost its plugin parts: %+v", e.Update)
	}
}

// The boot sweep keeps a plugin's current, previous and ready folders and
// removes the rest.
func TestSweepVersionsKeepsAPluginsLiveVersions(t *testing.T) {
	ts := newTestStore(t)
	ts.addPlugin(t, 'a', tagFollows)
	ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", nil), false)
	stray := filepath.Join(ts.data, DirName, "versions", "plugin", "p", commitOf('c'), "files")
	if err := os.MkdirAll(stray, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(ts.data, DirName, "versions", "plugin", "nobody")
	if err := os.MkdirAll(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ts.SweepVersions(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []byte{'a', 'b'} {
		if !exists(ts.pluginVersionPath(c)) {
			t.Errorf("the live version %c was swept", c)
		}
	}
	if exists(stray) || exists(gone) {
		t.Error("an unreferenced plugin version stayed")
	}
}

func TestSwitchPluginUpdateAndBack(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	before := ts.addPlugin(t, 'a', tagFollows)
	at := ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", map[string]string{"hooks/hooks.json": hookOne}), true)
	*rows = nil
	now := at.Add(time.Minute)
	from, to, err := ts.Switch(KindPlugin, "p", SwitchUpdate, commitOf('b'), true, "web", now, DefaultUpdateWait, true)
	if err != nil {
		t.Fatal(err)
	}
	if from.Commit != commitOf('a') || to.Commit != commitOf('b') || !to.Since.Equal(now) {
		t.Fatalf("Switch = %+v, %+v", from, to)
	}
	got, _ := ts.Get(KindPlugin, "p")
	if got.Version.Commit != commitOf('b') || got.Version.Inventory == nil || got.Version.Inventory.Plugin == nil ||
		len(got.Version.Inventory.Plugin.Hooks) != 1 {
		t.Fatalf("Version = %+v", got.Version)
	}
	if got.Previous == nil || got.Previous.Commit != commitOf('a') || !sameInventory(*got.Previous.Inventory, *before.Version.Inventory) {
		t.Fatalf("Previous = %+v", got.Previous)
	}
	if len(*rows) != 1 || (*rows)[0].action != "updated" || (*rows)[0].e.Kind != KindPlugin || !sameEntry((*rows)[0].e, got) {
		t.Fatalf("audit rows = %+v", *rows)
	}
	if !exists(ts.pluginVersionPath('a')) || !exists(ts.pluginVersionPath('b')) {
		t.Fatal("the previous or the current version folder is gone")
	}
	// Back to the previous version: its folder is the current again.
	*rows = nil
	if _, _, err := ts.Switch(KindPlugin, "p", SwitchBack, commitOf('a'), false, "web", now.Add(time.Hour), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	back, _ := ts.Get(KindPlugin, "p")
	if back.Version.Commit != commitOf('a') || back.Previous != nil || back.Update == nil || back.Update.WentBackFrom != commitOf('b') {
		t.Fatalf("after going back: %+v", back)
	}
	if len(*rows) != 1 || (*rows)[0].action != "went_back" {
		t.Fatalf("audit rows = %+v", *rows)
	}
	if exists(ts.pluginVersionPath('b')) {
		t.Fatal("the version gone back from stayed")
	}
}

// The update's review is the plugin comparison's: a row that said text only
// while the stored copies differ by a new hook is not the update the user saw.
func TestSwitchPluginRefusesAReviewTheRowDidNotAsk(t *testing.T) {
	ts := newTestStore(t)
	ts.addPlugin(t, 'a', tagFollows)
	at := ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", map[string]string{"hooks/hooks.json": hookOne}), false)
	_, _, err := ts.Switch(KindPlugin, "p", SwitchUpdate, commitOf('b'), false, "web", at, DefaultUpdateWait, true)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("Switch = %v, want ErrChanged", err)
	}
	if e, _ := ts.Get(KindPlugin, "p"); e.Version.Commit != commitOf('a') {
		t.Fatal("the version was switched")
	}
}

func TestSwitchPluginRefusesADamagedCopy(t *testing.T) {
	ts := newTestStore(t)
	ts.addPlugin(t, 'a', tagFollows)
	at := ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", nil), false)
	writeOver(t, ts.pluginVersionPath('b', "commands", "run.md"), "changed after the check\n", 0o600)
	_, _, err := ts.Switch(KindPlugin, "p", SwitchUpdate, commitOf('b'), false, "web", at, DefaultUpdateWait, true)
	if !errors.Is(err, ErrCopyDamaged) {
		t.Fatalf("Switch = %v, want ErrCopyDamaged", err)
	}
}

func TestDeclinePlugin(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addPlugin(t, 'a', tagFollows)
	at := ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", map[string]string{"hooks/hooks.json": hookOne}), true)
	file := libraryJSON(t, ts)
	*rows = nil
	if err := ts.Decline(KindPlugin, "p", commitOf('b'), "web", at, DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if len(*rows) != 1 || (*rows)[0].action != "declined" || (*rows)[0].e.Kind != KindPlugin ||
		(*rows)[0].e.Version.Commit != commitOf('b') || (*rows)[0].e.Previous.Commit != commitOf('a') {
		t.Fatalf("audit rows = %+v", *rows)
	}
	if libraryJSON(t, ts) != file {
		t.Fatal("declining wrote library.json")
	}
	if err := ts.Decline(KindPlugin, "p", commitOf('c'), "web", at, DefaultUpdateWait, true); !errors.Is(err, ErrChanged) {
		t.Fatalf("Decline of another commit = %v", err)
	}
}

// RecheckReadyOf sets Review as the plugin comparison finds it.
func TestRecheckReadyOfPluginSetsReviewRight(t *testing.T) {
	ts := newTestStore(t)
	ts.addPlugin(t, 'a', tagFollows)
	ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", map[string]string{"hooks/hooks.json": hookOne}), false)
	cur, _ := ts.Get(KindPlugin, "p")
	got, err := ts.RecheckReadyOf(cur)
	if err != nil {
		t.Fatal(err)
	}
	if got.Update == nil || got.Update.Ready == nil || !got.Update.Review {
		t.Fatalf("Review = %+v, want true for a new hook", got.Update)
	}
}

// A session copies the plugin's version folder when it starts. A switch (and a
// go back) replace the entry's current folder, never the running session's copy.
func TestSwitchPluginUpdateKeepsRunningSessionCopy(t *testing.T) {
	ts := newTestStore(t)
	ts.addPlugin(t, 'a', tagFollows)
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	copyOf := func(c byte) PluginCopy {
		e, _ := ts.Get(KindPlugin, "p")
		dir, err := ts.VersionDir(KindPlugin, "p", commitOf(c))
		if err != nil {
			t.Fatal(err)
		}
		inv := e.Version.Inventory
		if e.Version.Commit != commitOf(c) {
			inv = e.Update.Ready.Inventory
		}
		return PluginCopy{Name: "p", Dir: dir, Inventory: inv}
	}
	left, err := s.Write(testBox, "claude-1", plainAt, nil, []PluginCopy{copyOf('a')}, nil)
	if err != nil || len(left) != 0 {
		t.Fatalf("left %+v, err %v", left, err)
	}
	sess := filepath.Join(s.Root, testBox, "claude-1", "plugins", "p")
	snapshot := func(dir string) map[string]string {
		out := map[string]string{}
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, rerr := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			out[rel] = string(b)
			return rerr
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot(sess)
	if len(before) == 0 || !strings.Contains(before["commands/run.md"], "current") {
		t.Fatalf("the session copy = %v", before)
	}

	at := ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("newer", nil), false)
	if _, _, err := ts.Switch(KindPlugin, "p", SwitchUpdate, commitOf('b'), false, "web", at, DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snapshot(sess), before) {
		t.Fatal("the running session's copy changed by the update")
	}
	// A session started after the switch has the new version.
	if left, err := s.Write(testBox, "claude-2", plainAt, nil, []PluginCopy{copyOf('b')}, nil); err != nil || len(left) != 0 {
		t.Fatalf("left %+v, err %v", left, err)
	}
	got := snapshot(filepath.Join(s.Root, testBox, "claude-2", "plugins", "p"))
	if !strings.Contains(got["commands/run.md"], "newer") {
		t.Fatalf("the new session's copy = %v", got)
	}
	// Going back removes version b from the store; the sessions keep what they copied.
	if _, _, err := ts.Switch(KindPlugin, "p", SwitchBack, commitOf('a'), false, "web", at.Add(time.Hour), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if exists(ts.pluginVersionPath('b')) {
		t.Fatal("the version gone back from stayed in the store")
	}
	if !reflect.DeepEqual(snapshot(sess), before) {
		t.Fatal("the running session's copy changed by the go back")
	}
	if !strings.Contains(snapshot(filepath.Join(s.Root, testBox, "claude-2", "plugins", "p"))["commands/run.md"], "newer") {
		t.Fatal("the second session's copy changed by the go back")
	}
}

// FileAt reads a file of the current, the previous or the ready version of a
// plugin, and of no other commit.
func TestServiceFileAtPlugin(t *testing.T) {
	ts := newTestStore(t)
	ts.addPlugin(t, 'a', tagFollows)
	svc := NewService(ts.Store, Fetcher{}, nil, ts.data, nil)
	at := ts.readyPlugin(t, 'b', "v1.1.0", pluginFiles("version b", nil), false)
	read := func(c byte) (string, error) {
		b, err := svc.FileAt(KindPlugin, "p", commitOf(c), "commands/run.md")
		return string(b), err
	}
	if got, err := read('a'); err != nil || !strings.Contains(got, "current") {
		t.Errorf("current: %q, %v", got, err)
	}
	if got, err := read('b'); err != nil || !strings.Contains(got, "version b") {
		t.Errorf("ready: %q, %v", got, err)
	}
	if _, err := read('c'); !errors.Is(err, ErrNotFound) {
		t.Errorf("another commit: %v", err)
	}
	if _, err := svc.FileAt(KindSkill, "p", commitOf('a'), "commands/run.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("as a skill: %v", err)
	}
	if _, _, err := ts.Switch(KindPlugin, "p", SwitchUpdate, commitOf('b'), false, "web", at, DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if got, err := read('a'); err != nil || !strings.Contains(got, "current") {
		t.Errorf("previous: %q, %v", got, err)
	}
}

// #453: culibox-library is the plugin a session's Library skills come in, so
// no Library plugin may take the name. Add refuses it with nothing written,
// and a row a build from before kept is left out on load and kept in the file,
// as a shipped name is (TestStoreLeavesOutAReservedRowAndKeepsItInTheFile).
func TestStorePluginSkillsPluginNameReserved(t *testing.T) {
	ts := newTestStore(t)
	dir, inv := ts.stagePlugin(t, "add-r", pluginFiles("x", nil))
	e := Entry{Name: "culibox-library", Kind: KindPlugin, Origin: OriginAdded,
		Source:  Source{Type: "git", Repo: "github.com/o/r", Path: "plugins/culibox-library"},
		Version: Version{Commit: commitOf('a'), Inventory: &inv}}
	if err := ts.Add(e, dir, "web"); !errors.Is(err, ErrReserved) {
		t.Fatalf("Add = %v, want ErrReserved", err)
	}
	if _, ok := ts.Get(KindPlugin, "culibox-library"); ok || len(*ts.rows) != 0 {
		t.Fatalf("added anyway, audit %v", *ts.rows)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude-plugin", "plugin.json")); err != nil {
		t.Fatalf("the staged folder was touched: %v", err)
	}

	ts.addPlugin(t, 'a', nil)
	file := filepath.Join(ts.data, DirName, FileName)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	renamed := regexp.MustCompile(`"name":\s*"p"`).ReplaceAll(b, []byte(`"name": "culibox-library"`))
	if string(renamed) == string(b) {
		t.Fatalf("no row to rename in %s", b)
	}
	if err := os.WriteFile(file, renamed, 0o600); err != nil {
		t.Fatal(err)
	}
	versions := filepath.Join(ts.data, DirName, "versions", "plugin")
	if err := os.Rename(filepath.Join(versions, "p"), filepath.Join(versions, "culibox-library")); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ts.data, nil, nil)
	if err != nil || s.LoadErr() != nil {
		t.Fatalf("Open = %v, %v", err, s.LoadErr())
	}
	if got := s.LeftOut(); !reflect.DeepEqual(got, []string{"culibox-library is now a name CuliBox uses"}) {
		t.Errorf("LeftOut = %v", got)
	}
	if _, ok := s.Get(KindPlugin, "culibox-library"); ok {
		t.Error("the row was loaded")
	}
	// The boot sweep leaves the kept row's version folder alone: an earlier
	// build that reads the row again still has its copy.
	if err := s.SweepVersions(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(versions, "culibox-library", commitOf('a'))); err != nil {
		t.Errorf("the sweep removed the kept row's version: %v", err)
	}
	if err := s.Add(mcpEntry("other-kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(file); !strings.Contains(string(after), `"culibox-library"`) {
		t.Errorf("the left-out row was dropped: %s", after)
	}
}
