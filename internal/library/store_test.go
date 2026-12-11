package library

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

type auditRow struct {
	action, name, actor string
}

type testStore struct {
	*Store
	data string
	rows *[]auditRow
}

var fixedNow = time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)

func newTestStore(t *testing.T) testStore {
	t.Helper()
	data := t.TempDir()
	var rows []auditRow
	s, err := Open(data, func(action string, e Entry, actor string) error {
		rows = append(rows, auditRow{action, e.Name, actor})
		return nil
	}, func() time.Time { return fixedNow })
	if err != nil {
		t.Fatal(err)
	}
	return testStore{s, data, &rows}
}

func commitOf(c byte) string { return strings.Repeat(string(c), 40) }

func skillEntry(name string, c byte) Entry {
	return Entry{
		Name: name, Kind: KindSkill, Origin: OriginAdded,
		Source: Source{Type: "git", Repo: "github.com/o/r", Path: "skills/" + name},
		Version: Version{Commit: commitOf(c), Inventory: &Inventory{
			Files:   []FileRec{{Path: "SKILL.md", Size: 5, SHA256: "ab"}, {Path: "scripts/a.sh", Size: 3, Exec: true, SHA256: "cd", Script: true}},
			Scripts: []string{"scripts/a.sh"}, Extra: []string{}, Lines: 1,
		}},
	}
}

func mcpEntry(name string) Entry {
	return Entry{
		Name: name, Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: "url", URL: "https://" + name + ".example.com/mcp"},
	}
}

// stage makes a staged folder under <data>/library/staging, where Task 10 stages.
func (ts testStore) stage(t *testing.T, id string) string {
	t.Helper()
	return ts.stageIn(t, filepath.Join(ts.data, DirName, "staging", id))
}

func (ts testStore) stageIn(t *testing.T, dir string) string {
	t.Helper()
	for p, mode := range map[string]os.FileMode{"SKILL.md": 0o644, "scripts/a.sh": 0o755} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x\n"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(full, mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func names(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, string(e.Kind)+"/"+e.Name)
	}
	return out
}

func TestStoreAddListRemoveSkill(t *testing.T) {
	ts := newTestStore(t)
	if got := names(ts.List()); !reflect.DeepEqual(got, []string{"mcp/grafana", "mcp/sentry", "mcp/atlassian", "mcp/playwright"}) {
		t.Fatalf("fresh List = %v", got)
	}
	staged := ts.stage(t, "a")
	e := skillEntry("pre-flight", 'a')
	if err := ts.Add(e, staged, "founder"); err != nil {
		t.Fatal(err)
	}
	got := ts.List()
	if n := names(got); !reflect.DeepEqual(n, []string{"mcp/grafana", "mcp/sentry", "mcp/atlassian", "mcp/playwright", "skill/pre-flight"}) {
		t.Fatalf("List = %v", n)
	}
	last := got[len(got)-1]
	if last.Origin != OriginAdded || last.Added == nil || last.Added.By != "founder" || !last.Added.At.Equal(fixedNow) {
		t.Errorf("added entry = %+v", last)
	}
	if g, ok := ts.Get(KindSkill, "pre-flight"); !ok || g.Version.Commit != commitOf('a') {
		t.Errorf("Get = %+v %v", g, ok)
	}
	if _, ok := ts.Get(KindSkill, "nope"); ok {
		t.Error("Get found a missing entry")
	}
	if _, err := os.Stat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged folder was not moved: %v", err)
	}

	dir, err := ts.VersionDir(KindSkill, "pre-flight", commitOf('a'))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(ts.data, DirName, "versions", "skill", "pre-flight", commitOf('a'), "files"); dir != want {
		t.Errorf("VersionDir = %q, want %q", dir, want)
	}
	for p, want := range map[string]os.FileMode{"SKILL.md": 0o600, "scripts/a.sh": 0o700, "scripts": 0o700, ".": 0o700} {
		st, err := os.Stat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", p, st.Mode().Perm(), want)
		}
	}
	inv, err := os.ReadFile(filepath.Join(dir, "..", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gotInv Inventory
	if err := json.Unmarshal(inv, &gotInv); err != nil || !reflect.DeepEqual(&gotInv, e.Version.Inventory) {
		t.Errorf("inventory.json = %s (%v)", inv, err)
	}

	// A new Store on the same dir sees the entry.
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s2.Get(KindSkill, "pre-flight"); !ok {
		t.Error("reopened store lost the entry")
	}

	if err := ts.Remove(KindSkill, "pre-flight", "founder"); err != nil {
		t.Fatal(err)
	}
	if _, ok := ts.Get(KindSkill, "pre-flight"); ok {
		t.Error("entry still there after Remove")
	}
	if _, err := os.Stat(filepath.Join(ts.data, DirName, "versions", "skill", "pre-flight")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("version folder survived Remove: %v", err)
	}
	if _, err := ts.VersionDir(KindSkill, "pre-flight", commitOf('a')); !errors.Is(err, ErrNotFound) {
		t.Errorf("VersionDir after Remove = %v, want ErrNotFound", err)
	}
	want := []auditRow{{"created", "pre-flight", "founder"}, {"deleted", "pre-flight", "founder"}}
	if !reflect.DeepEqual(*ts.rows, want) {
		t.Errorf("audit rows = %v, want %v", *ts.rows, want)
	}
	if err := ts.Remove(KindSkill, "pre-flight", "founder"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Remove = %v", err)
	}
	if err := ts.Remove(KindMCP, "grafana", "founder"); !errors.Is(err, ErrShipped) {
		t.Errorf("Remove shipped = %v", err)
	}
}

func TestStoreListOrder(t *testing.T) {
	ts := newTestStore(t)
	for _, n := range []string{"zeta", "alpha"} {
		if err := ts.Add(skillEntry(n, 'a'), ts.stage(t, n), "a"); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"kb2", "kb1"} {
		if err := ts.Add(mcpEntry(n), "", "a"); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"mcp/grafana", "mcp/sentry", "mcp/atlassian", "mcp/playwright", "mcp/kb1", "mcp/kb2", "skill/alpha", "skill/zeta"}
	if got := names(ts.List()); !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, want %v", got, want)
	}
	// The file holds only the added entries.
	b, err := os.ReadFile(filepath.Join(ts.data, DirName, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Version int
		Entries []Entry
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Version != 1 || len(f.Entries) != 4 {
		t.Errorf("file = %s (%v)", b, err)
	}
	// A returned entry is a copy.
	l := ts.List()
	l[len(l)-1].Version.Inventory.Files[0].Path = "changed"
	if g, _ := ts.Get(KindSkill, "zeta"); g.Version.Inventory.Files[0].Path != "SKILL.md" {
		t.Error("List shares memory with the store")
	}
}

func TestStoreVersionsSideBySide(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(skillEntry("x", 'a'), ts.stage(t, "a"), "a"); err != nil {
		t.Fatal(err)
	}
	// 1c will keep an older or newer copy beside the current one.
	other := filepath.Join(ts.data, DirName, "versions", "skill", "x", commitOf('b'), "files")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []byte{'a', 'b'} {
		if _, err := ts.VersionDir(KindSkill, "x", commitOf(c)); err != nil {
			t.Errorf("VersionDir(%c): %v", c, err)
		}
	}
	if g, _ := ts.Get(KindSkill, "x"); g.Version.Commit != commitOf('a') {
		t.Errorf("current commit = %q", g.Version.Commit)
	}
	if _, err := ts.VersionDir(KindSkill, "x", commitOf('c')); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing commit = %v", err)
	}
	for _, bad := range []string{"", "../a", "main", strings.ToUpper(commitOf('a'))} {
		if _, err := ts.VersionDir(KindSkill, "x", bad); err == nil {
			t.Errorf("VersionDir accepted commit %q", bad)
		}
	}
	if _, err := ts.VersionDir(KindSkill, "../x", commitOf('a')); err == nil {
		t.Error("VersionDir accepted a bad name")
	}
	// Remove deletes every version.
	if err := ts.Remove(KindSkill, "x", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(filepath.Dir(other))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("versions/skill/x survived: %v", err)
	}
}

func TestStoreRefusesReservedAndTaken(t *testing.T) {
	ts := newTestStore(t)
	ts.SetImageServers(func() []string { return []string{"corp-kb", "grafana"} })
	for _, n := range []string{"grafana", "playwright", "corp-kb"} {
		if err := ts.Add(mcpEntry(n), "", "a"); !errors.Is(err, ErrReserved) {
			t.Errorf("Add mcp %s = %v, want ErrReserved", n, err)
		}
	}
	if got := ts.Reserved(); !reflect.DeepEqual(got, []string{"grafana", "sentry", "atlassian", "playwright", "corp-kb"}) {
		t.Errorf("Reserved = %v", got)
	}
	if err := ts.Add(mcpEntry("docs-kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(mcpEntry("docs-kb"), "", "a"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("second docs-kb = %v, want ErrNameTaken", err)
	}
	// The same name as a skill is a different kind and is allowed.
	if err := ts.Add(skillEntry("docs-kb", 'a'), ts.stage(t, "a"), "a"); err != nil {
		t.Errorf("skill docs-kb: %v", err)
	}
	if err := ts.Add(skillEntry("docs-kb", 'b'), ts.stage(t, "b"), "a"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("second skill docs-kb = %v", err)
	}
	if n := len(*ts.rows); n != 2 {
		t.Errorf("refused adds wrote audit rows: %v", *ts.rows)
	}
}

func TestStoreRefusesBadAdds(t *testing.T) {
	ts := newTestStore(t)
	cases := map[string]struct {
		e   Entry
		dir string
	}{
		"bad name":          {func() Entry { e := mcpEntry("Bad Name"); return e }(), ""},
		"mcp with a folder": {mcpEntry("kb"), ts.stage(t, "m")},
		"skill no folder":   {skillEntry("s", 'a'), ""},
		"skill no inventory": {func() Entry {
			e := skillEntry("s", 'a')
			e.Version.Inventory = nil
			return e
		}(), ts.stage(t, "n")},
		"skill from url": {func() Entry {
			e := skillEntry("s", 'a')
			e.Source = Source{Type: "url", URL: "https://x.example.com"}
			return e
		}(), ts.stage(t, "u")},
	}
	for name, c := range cases {
		if err := ts.Add(c.e, c.dir, "a"); err == nil {
			t.Errorf("%s: Add succeeded", name)
		}
	}
	// A staged folder with a symlink is refused and left where it was.
	dir := ts.stage(t, "l")
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(skillEntry("s", 'a'), dir, "a"); err == nil {
		t.Error("staged symlink accepted")
	}
	if _, err := os.Lstat(filepath.Join(dir, "link")); err != nil {
		t.Errorf("staged folder was touched: %v", err)
	}
	if len(*ts.rows) != 0 || len(ts.List()) != 4 {
		t.Errorf("a refused add changed state: rows %v", *ts.rows)
	}
}

func TestStoreLimit64(t *testing.T) {
	ts := newTestStore(t)
	for i := 0; i < MaxPerKind; i++ {
		n := "kb" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		if err := ts.Add(mcpEntry(n), "", "a"); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	if err := ts.Add(mcpEntry("one-more"), "", "a"); !errors.Is(err, ErrTooMany) {
		t.Errorf("65th mcp = %v, want ErrTooMany", err)
	}
	// The limit is per kind.
	if err := ts.Add(skillEntry("s", 'a'), ts.stage(t, "s"), "a"); err != nil {
		t.Errorf("skill after 64 mcp: %v", err)
	}
	// Removing one makes room.
	if err := ts.Remove(KindMCP, "kbaa", "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(mcpEntry("one-more"), "", "a"); err != nil {
		t.Errorf("after a Remove: %v", err)
	}
}

func TestStoreNewerFileFailsClosed(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	// A newer build may have changed other fields' types: only the version is read.
	body := `{"version":3,"entries":"something new"}`
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var rows int
	s, err := Open(data, func(string, Entry, string) error { rows++; return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(s.List()); len(got) != 4 {
		t.Errorf("List = %v, want the shipped four", got)
	}
	err = s.Add(mcpEntry("kb"), "", "a")
	if !errors.Is(err, ErrNewerFile) || !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("Add = %v, want ErrNewerFile and datacompat.ErrNewer", err)
	}
	if err := s.Remove(KindMCP, "kb", "a"); !errors.Is(err, ErrNewerFile) {
		t.Errorf("Remove = %v", err)
	}
	if !errors.Is(s.LoadErr(), ErrNewerFile) || !strings.Contains(s.LoadErr().Error(), FileName) {
		t.Errorf("LoadErr = %v", s.LoadErr())
	}
	if b, _ := os.ReadFile(filepath.Join(lib, FileName)); string(b) != body {
		t.Errorf("the newer file was rewritten: %s", b)
	}
	if rows != 0 {
		t.Error("an audit row was written")
	}
}

func TestStoreDamagedFileIsNeverRewritten(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"not json":      `{`,
		"version zero":  `{"entries":[]}`,
		"shipped row":   `{"version":1,"entries":[{"name":"x","kind":"mcp","origin":"shipped","source":{"type":"image"}}]}`,
		"duplicate row": `{"version":1,"entries":[{"name":"x","kind":"mcp","origin":"added","source":{"type":"url","url":"https://a.example.com"}},{"name":"x","kind":"mcp","origin":"added","source":{"type":"url","url":"https://b.example.com"}}]}`,
	} {
		if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(data, nil, nil)
		if err != nil {
			t.Fatalf("%s: Open: %v", name, err)
		}
		if len(s.List()) != 4 || !errors.Is(s.LoadErr(), ErrCorrupt) {
			t.Errorf("%s: List %d, LoadErr %v", name, len(s.List()), s.LoadErr())
		}
		if err := s.Add(mcpEntry("kb"), "", "a"); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: Add = %v", name, err)
		}
		if b, _ := os.ReadFile(filepath.Join(lib, FileName)); string(b) != body {
			t.Errorf("%s: file rewritten: %s", name, b)
		}
	}
}

func TestStoreAuditFailureAborts(t *testing.T) {
	data := t.TempDir()
	fail := errors.New("audit down")
	var failNext bool
	s, err := Open(data, func(string, Entry, string) error {
		if failNext {
			return fail
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := testStore{Store: s, data: data}
	failNext = true
	staged := ts.stage(t, "a")
	if err := s.Add(skillEntry("x", 'a'), staged, "a"); !errors.Is(err, fail) {
		t.Fatalf("Add = %v, want the audit error", err)
	}
	if _, err := os.Stat(filepath.Join(staged, "SKILL.md")); err != nil {
		t.Errorf("staged folder was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, DirName, "versions")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a version folder was made: %v", err)
	}
	if _, ok := s.Get(KindSkill, "x"); ok {
		t.Error("entry exists after a failed audit")
	}
	if b, _ := os.ReadFile(filepath.Join(data, DirName, FileName)); strings.Contains(string(b), `"x"`) {
		t.Errorf("file holds the entry: %s", b)
	}

	failNext = false
	if err := s.Add(skillEntry("x", 'a'), staged, "a"); err != nil {
		t.Fatal(err)
	}
	failNext = true
	if err := s.Remove(KindSkill, "x", "a"); !errors.Is(err, fail) {
		t.Fatalf("Remove = %v, want the audit error", err)
	}
	if _, ok := s.Get(KindSkill, "x"); !ok {
		t.Error("entry gone after a failed audit")
	}
	if _, err := s.VersionDir(KindSkill, "x", commitOf('a')); err != nil {
		t.Errorf("files gone after a failed audit: %v", err)
	}
}

func TestStoreRefusesSymlinkedVersions(t *testing.T) {
	ts := newTestStore(t)
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, commitOf('a'), "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	vk := filepath.Join(ts.data, DirName, "versions", "skill")
	if err := os.MkdirAll(vk, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(vk, "x")); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.VersionDir(KindSkill, "x", commitOf('a')); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("VersionDir through a symlinked name = %v, want a refusal", err)
	}
	// A symlinked files folder is refused too.
	if err := os.Remove(filepath.Join(vk, "x")); err != nil {
		t.Fatal(err)
	}
	cd := filepath.Join(vk, "y", commitOf('a'))
	if err := os.MkdirAll(cd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, commitOf('a'), "files"), filepath.Join(cd, "files")); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.VersionDir(KindSkill, "y", commitOf('a')); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("VersionDir through a symlinked files = %v, want a refusal", err)
	}
	// A symlink planted at the name of a new skill is replaced, never followed:
	// nothing lands outside and nothing outside is deleted.
	if err := os.Remove(filepath.Join(outside, commitOf('a'), "files")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(vk, "z")); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(skillEntry("z", 'b'), ts.stage(t, "z"), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, commitOf('b'))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Add wrote through the symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("Add deleted through the symlink: %v", err)
	}
	if _, err := ts.VersionDir(KindSkill, "z", commitOf('b')); err != nil {
		t.Errorf("VersionDir after replacing the link: %v", err)
	}
}

func TestStoreRefusesSymlinkedLibraryDir(t *testing.T) {
	data := t.TempDir()
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(data, DirName)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(data, nil, nil); err == nil {
		t.Error("Open followed a symlinked library folder")
	}
}

func TestStoreOrphanVersionsAreClearedOnAdd(t *testing.T) {
	ts := newTestStore(t)
	stale := filepath.Join(ts.data, DirName, "versions", "skill", "x", commitOf('a'), "files")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "old"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(skillEntry("x", 'a'), ts.stage(t, "a"), "a"); err != nil {
		t.Fatal(err)
	}
	dir, err := ts.VersionDir(KindSkill, "x", commitOf('a'))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an orphan file survived: %v", err)
	}
}

func TestStoreRefusesStagedOutsideTheLibrary(t *testing.T) {
	ts := newTestStore(t)
	for name, dir := range map[string]string{
		"outside the library": ts.stageIn(t, filepath.Join(ts.data, "staging", "o")),
		"the library itself":  filepath.Join(ts.data, DirName),
		"above the library":   ts.data,
		"in versions":         ts.stageIn(t, filepath.Join(ts.data, DirName, "versions", "skill", "s")),
		"a relative escape":   filepath.Join(ts.data, DirName, "staging", "..", "..", "staging", "o"),
	} {
		if err := ts.Add(skillEntry("s", 'a'), dir, "a"); err == nil {
			t.Errorf("%s: Add succeeded", name)
		}
	}
	if _, err := os.Stat(filepath.Join(ts.data, "staging", "o", "SKILL.md")); err != nil {
		t.Errorf("the outside folder was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ts.data, DirName, "versions", "skill", "s", "SKILL.md")); err != nil {
		t.Errorf("the versions folder was touched: %v", err)
	}
	if len(*ts.rows) != 0 || len(ts.List()) != 4 {
		t.Errorf("a refused add changed state: %v", *ts.rows)
	}
	// A symlinked folder inside the library is refused as well.
	real := ts.stageIn(t, filepath.Join(ts.data, "real"))
	if err := os.Symlink(real, filepath.Join(ts.data, DirName, "link")); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(skillEntry("s", 'a'), filepath.Join(ts.data, DirName, "link"), "a"); err == nil {
		t.Error("a symlinked staged folder was accepted")
	}
}

func TestStoreRefusesHardLinksInStagedFiles(t *testing.T) {
	ts := newTestStore(t)
	dir := ts.stage(t, "h")
	if err := os.Link(filepath.Join(dir, "SKILL.md"), filepath.Join(dir, "scripts", "copy.md")); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(skillEntry("s", 'a'), dir, "a"); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Errorf("Add = %v, want a hard link refusal", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "scripts", "copy.md")); err != nil {
		t.Errorf("staged folder was touched: %v", err)
	}
	if len(*ts.rows) != 0 {
		t.Errorf("audit rows: %v", *ts.rows)
	}
	// A link made outside the staged folder counts too.
	dir2 := ts.stage(t, "h2")
	if err := os.Link(filepath.Join(dir2, "SKILL.md"), filepath.Join(ts.data, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(skillEntry("s", 'a'), dir2, "a"); err == nil {
		t.Error("a file linked from outside was accepted")
	}
}

func TestStoreLeavesOutAReservedRowAndKeepsItInTheFile(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	row := `{"name":"grafana","kind":"mcp","origin":"added","source":{"type":"url","url":"https://a.example.com"},"future_field":7}`
	body := `{"version":1,"entries":[` + row + `,{"name":"docs-kb","kind":"mcp","origin":"added","source":{"type":"url","url":"https://d.example.com"}}]}`
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.LoadErr() != nil {
		t.Fatalf("LoadErr = %v", s.LoadErr())
	}
	if got := s.LeftOut(); !reflect.DeepEqual(got, []string{"grafana is now a name CuliBox uses"}) {
		t.Errorf("LeftOut = %v", got)
	}
	// The shipped grafana is the one listed, and docs-kb loaded.
	var added []string
	for _, e := range s.List() {
		if e.Origin == OriginAdded {
			added = append(added, e.Name)
		}
	}
	if !reflect.DeepEqual(added, []string{"docs-kb"}) {
		t.Errorf("added = %v", added)
	}
	if g, _ := s.Get(KindMCP, "grafana"); g.Origin != OriginShipped {
		t.Errorf("grafana = %+v", g)
	}
	// Writes work, and the row is still in the file as it was written.
	if err := s.Add(mcpEntry("other-kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(KindMCP, "docs-kb", "a"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(lib, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), row) {
		t.Errorf("the left-out row was dropped or changed: %s", b)
	}
	s2, err := Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s2.Get(KindMCP, "other-kb"); !ok || len(s2.LeftOut()) != 1 {
		t.Errorf("reopened: LeftOut %v", s2.LeftOut())
	}
	// The same name twice is still damage.
	dup := `{"version":1,"entries":[` + row + `,` + row + `,{"name":"x","kind":"mcp","origin":"added","source":{"type":"url","url":"https://a.example.com"}},{"name":"x","kind":"mcp","origin":"added","source":{"type":"url","url":"https://b.example.com"}}]}`
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(dup), 0o600); err != nil {
		t.Fatal(err)
	}
	if s3, _ := Open(data, nil, nil); !errors.Is(s3.LoadErr(), ErrCorrupt) {
		t.Errorf("duplicate x: LoadErr = %v", s3.LoadErr())
	}
}

func TestStoreSweepVersions(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.SweepVersions(); err != nil {
		t.Fatalf("sweep with no versions folder: %v", err)
	}
	if err := ts.Add(skillEntry("live", 'a'), ts.stage(t, "a"), "a"); err != nil {
		t.Fatal(err)
	}
	vk := filepath.Join(ts.data, DirName, "versions", "skill")
	mk := func(parts ...string) string {
		p := filepath.Join(append([]string{vk}, parts...)...)
		if err := os.MkdirAll(filepath.Join(p, "files"), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	orphanName := mk("gone", commitOf('a'))
	staleCommit := mk("live", commitOf('b'))
	mcpDir := filepath.Join(ts.data, DirName, "versions", "mcp", "kb")
	if err := os.MkdirAll(mcpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	unknownKind := filepath.Join(ts.data, DirName, "versions", "plugin", "p")
	if err := os.MkdirAll(unknownKind, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(vk, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(vk, "live", commitOf('c'))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vk, "stray-file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ts.SweepVersions(); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{orphanName, filepath.Dir(orphanName), staleCommit, mcpDir,
		filepath.Join(vk, "linked"), filepath.Join(vk, "live", commitOf('c')), filepath.Join(vk, "stray-file")} {
		if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived the sweep: %v", gone, err)
		}
	}
	if _, err := ts.VersionDir(KindSkill, "live", commitOf('a')); err != nil {
		t.Errorf("the live version was swept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("the sweep followed a symlink: %v", err)
	}
	if _, err := os.Stat(unknownKind); err != nil {
		t.Errorf("an unknown kind folder was swept: %v", err)
	}
	if got := len(*ts.rows); got != 1 {
		t.Errorf("the sweep wrote an audit row: %v", *ts.rows)
	}

	// A versions folder that is a link is refused, and followed nowhere.
	if err := os.RemoveAll(filepath.Join(ts.data, DirName, "versions")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ts.data, DirName, "versions")); err != nil {
		t.Fatal(err)
	}
	if err := ts.SweepVersions(); err == nil {
		t.Error("the sweep accepted a symlinked versions folder")
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("the sweep followed the versions link: %v", err)
	}
}

func TestStoreSweepRefusesWhenTheFileIsNotLoaded(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(filepath.Join(lib, "versions", "skill", "x", commitOf('a'), "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(`{"version":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SweepVersions(); !errors.Is(err, ErrNewerFile) {
		t.Errorf("SweepVersions = %v", err)
	}
	if _, err := os.Stat(filepath.Join(lib, "versions", "skill", "x", commitOf('a'))); err != nil {
		t.Errorf("a version was swept without a loaded list: %v", err)
	}
}

func bearerEntry(name string) Entry {
	e := mcpEntry(name)
	e.Needs = Needs{Auth: AuthBearer, Token: name + "-token", Hosts: []string{name + ".example.com"}}
	return e
}

func fileVersion(t *testing.T, data string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, DirName, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Version int }
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v.Version
}

func TestStoreFormatVersionFollowsBearer(t *testing.T) {
	ts := newTestStore(t)
	if FormatVersion != 2 {
		t.Fatalf("FormatVersion = %d, want 2", FormatVersion)
	}
	if err := ts.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 1 {
		t.Errorf("a file with no bearer entry has version %d, want 1", v)
	}
	if err := ts.Add(bearerEntry("kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 2 {
		t.Errorf("a file with a bearer entry has version %d, want 2", v)
	}
	if err := ts.Remove(KindMCP, "kb", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 1 {
		t.Errorf("after the bearer entry is removed the version is %d, want 1", v)
	}

	// A version 2 file loads, bearer entry included.
	if err := ts.Add(bearerEntry("kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ts.data, nil, nil)
	if err != nil || s2.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s2.LoadErr())
	}
	got, ok := s2.Get(KindMCP, "kb")
	if !ok || got.Needs.Auth != AuthBearer || got.Needs.Token != "kb-token" {
		t.Errorf("the bearer entry did not load: %+v, %v", got, ok)
	}
}

func TestStoreFormatVersion3IsNewer(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(`{"version":3,"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.LoadErr(), ErrNewerFile) || errors.Is(s.LoadErr(), ErrCorrupt) {
		t.Errorf("LoadErr = %v, want ErrNewerFile and not ErrCorrupt", s.LoadErr())
	}
}

// A 1a build reads version 2 as newer, never as damaged: the stored file says
// 2 exactly when a row carries an auth.
func TestStoreKeptBearerRowKeepsVersion2(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	// "grafana" is a shipped name: the row is kept, not loaded.
	kept := `{"name":"grafana","kind":"mcp","origin":"added","source":{"type":"url","url":"https://grafana.example.com/mcp"},"needs":{"hosts":["grafana.example.com"],"auth":"bearer","token":"g"}}`
	body := `{"version":2,"entries":[` + kept + `]}`
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, func(string, Entry, string) error { return nil }, nil)
	if err != nil || s.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s.LoadErr())
	}
	if err := s.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, data); v != 2 {
		t.Errorf("a file that keeps a bearer row has version %d, want 2", v)
	}
	if b, _ := os.ReadFile(filepath.Join(lib, FileName)); !strings.Contains(string(b), kept) {
		t.Errorf("the kept row changed: %s", b)
	}
	// Without the kept bearer row the same add writes version 1.
	ts := newTestStore(t)
	if err := ts.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 1 {
		t.Errorf("version %d, want 1", v)
	}
}
