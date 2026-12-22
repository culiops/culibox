package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

// shippedRows is what a Library with nothing added and no app lists.
var shippedRows = []string{"mcp/grafana", "mcp/sentry", "mcp/atlassian", "mcp/playwright",
	"tool/eksctl", "tool/terragrunt", "tool/opentofu", "tool/sops", "tool/gitleaks", "tool/gcloud"}

// listedWith is shippedRows and the added rows after them.
func listedWith(added ...string) []string { return append(slices.Clone(shippedRows), added...) }

func TestStoreAddListRemoveSkill(t *testing.T) {
	ts := newTestStore(t)
	if got := names(ts.List()); !reflect.DeepEqual(got, shippedRows) {
		t.Fatalf("fresh List = %v", got)
	}
	staged := ts.stage(t, "a")
	e := skillEntry("pre-flight", 'a')
	if err := ts.Add(e, staged, "founder"); err != nil {
		t.Fatal(err)
	}
	got := ts.List()
	if n := names(got); !reflect.DeepEqual(n, listedWith("skill/pre-flight")) {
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
	want := listedWith("mcp/kb1", "mcp/kb2", "skill/alpha", "skill/zeta")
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
	if len(*ts.rows) != 0 || len(ts.List()) != len(shippedRows) {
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
	body := fmt.Sprintf(`{"version":%d,"entries":"something new"}`, FormatVersion+1)
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var rows int
	s, err := Open(data, func(string, Entry, string) error { rows++; return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(s.List()); !reflect.DeepEqual(got, shippedRows) {
		t.Errorf("List = %v, want the shipped entries only", got)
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
		if len(s.List()) != len(shippedRows) || !errors.Is(s.LoadErr(), ErrCorrupt) {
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
	if len(*ts.rows) != 0 || len(ts.List()) != len(shippedRows) {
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
	unknownKind := filepath.Join(ts.data, DirName, "versions", "widget", "p")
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

// Without library.json nobody knows which versions are live: it can be moved aside
// for a repair and come back.
func TestStoreSweepKeepsAllWhileThereIsNoList(t *testing.T) {
	ts := newTestStore(t)
	for _, e := range []Entry{skillEntry("s1", 'a'), pluginEntry("p1", 'b')} {
		if err := ts.Add(e, ts.stage(t, e.Name), "a"); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(ts.data, DirName, FileName)
	aside := filepath.Join(t.TempDir(), FileName)
	if err := os.Rename(file, aside); err != nil {
		t.Fatal(err)
	}
	var said []string
	open := func() *Store {
		t.Helper()
		s, err := Open(ts.data, nil, nil)
		if err != nil || s.LoadErr() != nil {
			t.Fatalf("%v, load error %v", err, s.LoadErr())
		}
		s.SetLogf(func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
		return s
	}
	dirs := []string{"skill/s1/" + commitOf('a'), "plugin/p1/" + commitOf('b')}
	kept := func(when string) {
		t.Helper()
		for _, d := range dirs {
			if _, err := os.Stat(filepath.Join(ts.data, DirName, "versions", d, "files", "SKILL.md")); err != nil {
				t.Errorf("%s: %v", when, err)
			}
		}
	}
	s := open()
	if err := s.SweepVersions(); err != nil {
		t.Error(err)
	}
	kept("a start without the file")
	if want := []string{"library: keeping the version folders of skills and plugins the Library does not name: library.json was not there to read"}; !slices.Equal(said, want) {
		t.Errorf("said %q, want %q", said, want)
	}
	if err := os.Rename(aside, file); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepVersions(); err != nil {
		t.Error(err)
	}
	kept("the file back, not read")
	said = nil
	s = open()
	if err := s.SweepVersions(); err != nil {
		t.Error(err)
	}
	kept("the next start")
	if _, ok := s.Get(KindSkill, "s1"); !ok || len(said) != 0 {
		t.Errorf("entry %v, said %q", ok, said)
	}
	// Moved aside once more, and then a write makes a new list.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	s = open()
	if err := s.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepVersions(); err != nil || len(said) != 0 {
		t.Errorf("%v, said %q", err, said)
	}
	for _, d := range dirs {
		if _, err := os.Lstat(filepath.Join(ts.data, DirName, "versions", d)); !os.IsNotExist(err) {
			t.Errorf("after a write: %s: %v", d, err)
		}
	}
}

// A link to nothing is on the disk, and yet there was no list to read: it is a
// damaged list, so nothing is removed or written, and the page names the file.
func TestStoreKeepsAllBehindALinkToNothing(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(skillEntry("s1", 'a'), ts.stage(t, "s1"), "a"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(ts.data, DirName, FileName)
	if err := errors.Join(os.Remove(file), os.Symlink("gone.json", file)); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.hasList() {
		t.Error("the link counts as a list")
	}
	_ = s.SweepVersions()
	if _, err := os.Stat(filepath.Join(ts.data, DirName, "versions/skill/s1", commitOf('a'), "files")); err != nil {
		t.Error(err)
	}
	if err := s.Add(mcpEntry("plain"), "", "a"); !errors.Is(err, ErrCorrupt) || !errors.Is(s.LoadErr(), ErrCorrupt) {
		t.Errorf("Add = %v, LoadErr = %v, want a damaged list", err, s.LoadErr())
	}
	if to, err := os.Readlink(file); err != nil || to != "gone.json" {
		t.Errorf("the link is now %q, %v", to, err)
	}
}

// A list that was put back while CuliBox runs names what this run does not know.
func TestStoreDoesNotOverwriteAListPutBack(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(skillEntry("s1", 'a'), ts.stage(t, "s1"), "a"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(ts.data, DirName, FileName)
	list, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	putBack := func() {
		t.Helper()
		if err := os.WriteFile(file, list, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unchanged := func(when string) {
		t.Helper()
		if b, err := os.ReadFile(file); err != nil || string(b) != string(list) {
			t.Errorf("%s: %v\n%s", when, err, b)
		}
	}
	var rows []string
	during := func() {}
	open := func() *Store {
		t.Helper()
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		s, err := Open(ts.data, func(action string, e Entry, _ string) error {
			rows = append(rows, action+" "+e.Name)
			during()
			return nil
		}, nil)
		if err != nil || s.LoadErr() != nil {
			t.Fatalf("%v, load error %v", err, s.LoadErr())
		}
		return s
	}
	s := open()
	putBack()
	if err := s.Add(mcpEntry("plain"), "", "a"); !errors.Is(err, ErrListNotRead) || len(rows) != 0 {
		t.Errorf("got %v, rows %q", err, rows)
	}
	unchanged("before the add")
	// It comes back in the middle of an add.
	s = open()
	during = putBack
	if err := s.Add(mcpEntry("plain"), "", "a"); !errors.Is(err, ErrListNotRead) || len(s.List()) != len(ts.List())-1 {
		t.Errorf("got %v, %d entries", err, len(s.List()))
	}
	unchanged("during the add")
	// The restart the words ask for.
	during = func() {}
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Error(err)
	}
	if _, ok := s2.Get(KindSkill, "s1"); !ok {
		t.Error("the restored entry is not there")
	}
	// Without the file a first add makes one, and the next writes go on, also when
	// that file is taken away or another is put in its place: this run has a list.
	s = open()
	for i, step := range []func(){func() {}, func() {}, func() { os.Remove(file) }, putBack} {
		step()
		if err := s.Add(mcpEntry(fmt.Sprintf("m%d", i)), "", "a"); err != nil {
			t.Errorf("add %d: %v", i, err)
		}
	}
	if err := s.Remove(KindMCP, "m0", "a"); err != nil {
		t.Error(err)
	}
}

// A new computer has no list and nothing to say about it.
func TestStoreSweepOfANewLibrary(t *testing.T) {
	ts := newTestStore(t)
	ts.SetLogf(t.Errorf)
	if err := ts.SweepVersions(); err != nil {
		t.Error(err)
	}
	if err := os.MkdirAll(filepath.Join(ts.data, DirName, "versions", "skill"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ts.SweepVersions(); err != nil {
		t.Error(err)
	}
}

func TestStoreSweepRefusesWhenTheFileIsNotLoaded(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(filepath.Join(lib, "versions", "skill", "x", commitOf('a'), "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), fmt.Appendf(nil, `{"version":%d}`, FormatVersion+1), 0o600); err != nil {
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
	if FormatVersion != 7 {
		t.Fatalf("FormatVersion = %d, want 7", FormatVersion)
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

func TestStoreNextFormatVersionIsNewer(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), fmt.Appendf(nil, `{"version":%d,"entries":[]}`, FormatVersion+1), 0o600); err != nil {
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
	// (Without the kept row the same add writes version 1:
	// TestStoreFormatVersionFollowsBearer.)
}

func TestCloneDeepCopiesReady(t *testing.T) {
	at := fixedNow
	e := skillEntry("x", 'a')
	e.Update = fullUpdate(at)
	c := e.clone()
	c.Update.Ready.Tag = "changed"
	c.Update.Ready.Inventory.Files[0].Path = "changed"
	c.Update.Ready.Inventory.Scripts = append(c.Update.Ready.Inventory.Scripts, "z")
	c.Update.Sightings[0].Tag = "changed"
	c.Update.Sightings = append(c.Update.Sightings, Sighting{Commit: commitOf('f')})
	if e.Update.Ready.Tag != "v2" || e.Update.Ready.Inventory.Files[0].Path != "SKILL.md" || len(e.Update.Ready.Inventory.Scripts) != 0 {
		t.Errorf("clone shares Update.Ready with the original: %+v", e.Update.Ready)
	}
	if e.Update.Sightings[0].Tag != "v2" || len(e.Update.Sightings) != 2 {
		t.Errorf("clone shares Update.Sightings with the original: %+v", e.Update.Sightings)
	}
	if e.Update == c.Update || e.Update.Ready == c.Update.Ready {
		t.Error("clone shares the Update pointers")
	}
	// A clone of an entry with no Ready or Sightings stays without them.
	e.Update = &Update{Candidate: commitOf('c')}
	if c := e.clone(); c.Update.Ready != nil || c.Update.Sightings != nil {
		t.Errorf("clone invented %+v", c.Update)
	}
}

// A shipped entry goes through clone too (Shipped, Get, List): its leave-outs
// are not shared with the package-level data.
func TestCloneDeepCopiesLeaveOut(t *testing.T) {
	e := kindsEntry("atl")
	e.Needs.LeaveOut = []KindLeaveOut{{Kind: "confluence-scoped", Reason: "not served"}}
	c := e.clone()
	c.Needs.LeaveOut[0].Reason = "changed"
	c.Needs.LeaveOut = append(c.Needs.LeaveOut, KindLeaveOut{Kind: "x", Reason: "y"})
	if got := e.Needs.LeaveOut; len(got) != 1 || got[0].Reason != "not served" {
		t.Errorf("clone shares Needs.LeaveOut with the original: %+v", got)
	}
	if c := mcpEntry("plain").clone(); c.Needs.LeaveOut != nil {
		t.Errorf("clone invented %+v", c.Needs.LeaveOut)
	}
}

func TestStoreAddSetsSeenAndSince(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(skillEntry("x", 'a'), ts.stage(t, "a"), "web"); err != nil {
		t.Fatal(err)
	}
	e, _ := ts.Get(KindSkill, "x")
	if !e.Version.Seen.Equal(fixedNow) || !e.Version.Since.Equal(fixedNow) {
		t.Errorf("Seen %v Since %v, want %v", e.Version.Seen, e.Version.Since, fixedNow)
	}
	if !e.SeenOf(e.Version).Equal(fixedNow) {
		t.Errorf("SeenOf = %v", e.SeenOf(e.Version))
	}
	// The fields are in the file, and read back.
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := s2.Get(KindSkill, "x")
	if !g.Version.Seen.Equal(fixedNow) || !g.Version.Since.Equal(fixedNow) {
		t.Errorf("reopened: Seen %v Since %v", g.Version.Seen, g.Version.Since)
	}
	// An MCP entry has no version and gets none.
	if err := ts.Add(mcpEntry("docs-kb"), "", "web"); err != nil {
		t.Fatal(err)
	}
	m, _ := ts.Get(KindMCP, "docs-kb")
	if !m.Version.Seen.IsZero() || !m.Version.Since.IsZero() {
		t.Errorf("an MCP entry got a version time: %+v", m.Version)
	}
}

// openRaw writes body as library.json in a fresh data folder and opens it.
func openRaw(t *testing.T, body string) (*Store, string) {
	t.Helper()
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, func() time.Time { return fixedNow })
	if err != nil {
		t.Fatal(err)
	}
	return s, data
}

func rowOf(t *testing.T, e Entry) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdateFieldsUnderBothFormats(t *testing.T) {
	at := fixedNow
	e := skillEntry("x", 'a')
	e.Added = &Added{At: at, By: "web"}
	e.Version.Seen = at
	e.Version.Since = at.Add(time.Minute)
	e.Update = fullUpdate(at)
	e.Update.Candidate = commitOf('c')
	e.Update.Ready.Commit = commitOf('c')
	e.Update.WentBackFrom = commitOf('d')
	e.Update.Sightings[0].Commit = commitOf('c')
	e.Update.Sightings[1].Commit = commitOf('e')

	// check loads body, then writes through the store (adding the MCP entry
	// add, a name body does not hold) and loads again.
	check := func(t *testing.T, body, add string) {
		t.Helper()
		s, data := openRaw(t, body)
		if s.LoadErr() != nil || len(s.LeftOut()) != 0 {
			t.Fatalf("LoadErr %v LeftOut %v", s.LoadErr(), s.LeftOut())
		}
		got, ok := s.Get(KindSkill, "x")
		if !ok || !reflect.DeepEqual(got, e) {
			t.Fatalf("loaded %+v\nwant %+v", got, e)
		}
		// A write through the store keeps every field.
		if err := s.Add(mcpEntry(add), "", "web"); err != nil {
			t.Fatal(err)
		}
		s2, err := Open(data, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := s2.Get(KindSkill, "x")
		if s2.LoadErr() != nil || !reflect.DeepEqual(again, e) {
			t.Fatalf("after a write: LoadErr %v\n got %+v\nwant %+v", s2.LoadErr(), again, e)
		}
	}

	t.Run("format 1", func(t *testing.T) {
		check(t, `{"version":1,"entries":[`+rowOf(t, e)+`]}`, "docs-kb")
	})
	t.Run("format 2", func(t *testing.T) {
		if FormatVersion < 2 {
			t.Skip("needs slice 1b's Task 1 (format 2 and the bearer row); Task 18's merged-tree run must show this passing")
		}
		// One bearer MCP row keeps the write at format 2 (R29).
		bearer := `{"name":"docs-kb","kind":"mcp","origin":"added","source":{"type":"url","url":"https://d.example.com/mcp"},"needs":{"hosts":["d.example.com"],"auth":"bearer","token":"docs-kb-token"}}`
		check(t, `{"version":2,"entries":[`+rowOf(t, e)+`,`+bearer+`]}`, "other-kb")
	})
}

// Update bookkeeping of the wrong JSON type is dropped for that row alone,
// with the same LeftOut line as damaged values, and the store stays
// writable; a 1a field of the wrong type still makes the file damaged.
func TestStoreLoadDropsUpdateOfTheWrongType(t *testing.T) {
	const reason = "x: update bookkeeping was damaged and starts again"
	base := func() Entry {
		e := skillEntry("x", 'a')
		e.Added = &Added{At: fixedNow, By: "web"}
		e.Version.Seen = fixedNow
		e.Previous = &Version{Commit: commitOf('b'), Seen: fixedNow}
		e.Update = fullUpdate(fixedNow)
		e.Update.Candidate = commitOf('c')
		e.Update.Ready.Commit = commitOf('c')
		e.Update.Sightings[0].Commit = commitOf('c')
		e.Update.Sightings[1].Commit = commitOf('e')
		return e
	}
	damaged := func(t *testing.T, change func(m map[string]any)) string {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(rowOf(t, base())), &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	upd := func(m map[string]any) map[string]any { return m["update"].(map[string]any) }
	for name, change := range map[string]func(m map[string]any){
		"a date that does not parse":           func(m map[string]any) { upd(m)["first_seen"] = "2026-13-45T00:00:00Z" },
		"a string where a list is expected":    func(m map[string]any) { upd(m)["sightings"] = "v1.1.0" },
		"a number where an object is expected": func(m map[string]any) { upd(m)["ready"] = 5 },
		"the whole update a number":            func(m map[string]any) { m["update"] = 7 },
		"a list where a string is expected":    func(m map[string]any) { upd(m)["candidate"] = []any{"x"} },
		"a bad gone_since beside a bad member": func(m map[string]any) { upd(m)["gone_since"] = "soon"; upd(m)["review"] = "yes" },
		"the update key in another letter case": func(m map[string]any) {
			m["Update"] = m["update"]
			delete(m, "update")
			upd2 := m["Update"].(map[string]any)
			upd2["review"] = "yes"
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, data := openRaw(t, `{"version":1,"entries":[`+damaged(t, change)+`,`+rowOf(t, mcpEntry("docs-kb"))+`]}`)
			if s.LoadErr() != nil {
				t.Fatalf("LoadErr = %v, want a writable store", s.LoadErr())
			}
			if got := s.LeftOut(); !reflect.DeepEqual(got, []string{reason}) {
				t.Errorf("LeftOut = %v", got)
			}
			want := base()
			want.Update = nil
			if got, ok := s.Get(KindSkill, "x"); !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("loaded %+v\nwant %+v", got, want)
			}
			if _, ok := s.Get(KindMCP, "docs-kb"); !ok {
				t.Fatal("the other row was not loaded")
			}
			if err := s.Add(mcpEntry("other-kb"), "", "web"); err != nil {
				t.Fatalf("the store is not writable: %v", err)
			}
			s2, err := Open(data, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := s2.Get(KindSkill, "x"); s2.LoadErr() != nil || len(s2.LeftOut()) != 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("after a write: LoadErr %v LeftOut %v\n got %+v", s2.LoadErr(), s2.LeftOut(), got)
			}
		})
	}
	// A slice 1a field of the wrong type keeps 1a's answer: the file is
	// damaged and writes are refused.
	for name, change := range map[string]func(m map[string]any){
		"a version that is a number":          func(m map[string]any) { m["version"] = 5 },
		"a previous version that is a string": func(m map[string]any) { m["previous"] = "x" },
		"an add date that does not parse":     func(m map[string]any) { m["added"].(map[string]any)["at"] = "yesterday" },
		"1a damage beside update damage":      func(m map[string]any) { m["version"] = 5; upd(m)["ready"] = 5 },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openRaw(t, `{"version":1,"entries":[`+damaged(t, change)+`]}`)
			if !errors.Is(s.LoadErr(), ErrCorrupt) {
				t.Fatalf("LoadErr = %v, want ErrCorrupt", s.LoadErr())
			}
		})
	}
}

// A seen or since date of the version or the previous version that does not
// decode is dropped alone (the version then reads as a 1a row's: SeenOf
// falls back to the add time), with the LeftOut line, and the store stays
// writable; the rest of the row, update bookkeeping included, loads.
func TestStoreLoadDropsAVersionDateThatDoesNotDecode(t *testing.T) {
	const reason = "x: update bookkeeping was damaged and starts again"
	base := func() Entry {
		e := skillEntry("x", 'a')
		e.Added = &Added{At: fixedNow, By: "web"}
		e.Version.Seen = fixedNow.Add(time.Hour)
		e.Version.Since = fixedNow.Add(2 * time.Hour)
		e.Previous = &Version{Commit: commitOf('b'), Seen: fixedNow, Since: fixedNow.Add(time.Minute)}
		e.Update = &Update{Candidate: commitOf('c'), FirstSeen: fixedNow, CheckedAt: fixedNow, LastReached: fixedNow}
		return e
	}
	for _, c := range []struct {
		name, member, key string
		bad               any
		drop              func(e *Entry)
	}{
		{"version seen", "version", "seen", "2026-13-45T00:00:00Z", func(e *Entry) { e.Version.Seen = time.Time{} }},
		{"version since", "version", "since", "yesterday", func(e *Entry) { e.Version.Since = time.Time{} }},
		{"previous seen", "previous", "seen", 5, func(e *Entry) { e.Previous.Seen = time.Time{} }},
		{"previous since", "previous", "since", []any{"x"}, func(e *Entry) { e.Previous.Since = time.Time{} }},
		{"version seen, key in another letter case", "version", "Seen", "not a date", func(e *Entry) { e.Version.Seen = time.Time{} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(rowOf(t, base())), &m); err != nil {
				t.Fatal(err)
			}
			v := m[c.member].(map[string]any)
			delete(v, strings.ToLower(c.key))
			v[c.key] = c.bad
			row, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			s, data := openRaw(t, `{"version":1,"entries":[`+string(row)+`]}`)
			if s.LoadErr() != nil {
				t.Fatalf("LoadErr = %v, want a writable store", s.LoadErr())
			}
			if got := s.LeftOut(); !reflect.DeepEqual(got, []string{reason}) {
				t.Errorf("LeftOut = %v", got)
			}
			want := base()
			c.drop(&want)
			got, _ := s.Get(KindSkill, "x")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("loaded %+v\nwant %+v", got, want)
			}
			if c.member == "version" && c.key != "since" && !got.SeenOf(got.Version).Equal(fixedNow) {
				t.Errorf("SeenOf(Version) = %v, want the add time", got.SeenOf(got.Version))
			}
			if err := s.Add(mcpEntry("docs-kb"), "", "web"); err != nil {
				t.Fatalf("the store is not writable: %v", err)
			}
			s2, err := Open(data, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := s2.Get(KindSkill, "x"); s2.LoadErr() != nil || len(s2.LeftOut()) != 0 || !reflect.DeepEqual(again, want) {
				t.Fatalf("after a write: LoadErr %v LeftOut %v\n got %+v", s2.LoadErr(), s2.LeftOut(), again)
			}
		})
	}
	// A slice 1a member of the version of the wrong type is still damage.
	var m map[string]any
	if err := json.Unmarshal([]byte(rowOf(t, base())), &m); err != nil {
		t.Fatal(err)
	}
	m["version"].(map[string]any)["seen"] = "bad"
	m["version"].(map[string]any)["commit"] = 7
	row, _ := json.Marshal(m)
	if s, _ := openRaw(t, `{"version":1,"entries":[`+string(row)+`]}`); !errors.Is(s.LoadErr(), ErrCorrupt) {
		t.Fatalf("a commit of the wrong type: LoadErr = %v, want ErrCorrupt", s.LoadErr())
	}
}

// A gone_since date that does not decode goes alone, with the LeftOut line:
// the rest of the update bookkeeping loads, and the store stays writable.
func TestStoreLoadDropsAGoneSinceThatDoesNotDecode(t *testing.T) {
	const reason = "x: update bookkeeping was damaged and starts again"
	base := func() Entry {
		e := skillEntry("x", 'a')
		e.Added = &Added{At: fixedNow, By: "web"}
		e.Update = &Update{Candidate: commitOf('c'), FirstSeen: fixedNow, CheckedAt: fixedNow, LastReached: fixedNow,
			Sightings: []Sighting{{Commit: commitOf('c'), Tag: "v1.1.0", FirstSeen: fixedNow}}, GoneSince: fixedNow}
		return e
	}
	for _, c := range []struct {
		name, key string
		bad       any
	}{
		{"a date that does not parse", "gone_since", "2026-13-45T00:00:00Z"},
		{"a number", "gone_since", 5},
		{"key in another letter case", "Gone_Since", "not a date"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(rowOf(t, base())), &m); err != nil {
				t.Fatal(err)
			}
			u := m["update"].(map[string]any)
			delete(u, "gone_since")
			u[c.key] = c.bad
			row, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			s, data := openRaw(t, `{"version":1,"entries":[`+string(row)+`]}`)
			if s.LoadErr() != nil {
				t.Fatalf("LoadErr = %v, want a writable store", s.LoadErr())
			}
			if got := s.LeftOut(); !reflect.DeepEqual(got, []string{reason}) {
				t.Errorf("LeftOut = %v", got)
			}
			want := base()
			want.Update.GoneSince = time.Time{}
			got, _ := s.Get(KindSkill, "x")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("loaded %+v\nwant %+v", got, want)
			}
			if err := s.Add(mcpEntry("docs-kb"), "", "web"); err != nil {
				t.Fatalf("the store is not writable: %v", err)
			}
			s2, err := Open(data, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := s2.Get(KindSkill, "x"); s2.LoadErr() != nil || len(s2.LeftOut()) != 0 || !reflect.DeepEqual(again, want) {
				t.Fatalf("after a write: LoadErr %v LeftOut %v\n got %+v", s2.LoadErr(), s2.LeftOut(), again)
			}
		})
	}
	// A valid one loads as it is.
	s, _ := openRaw(t, `{"version":1,"entries":[`+rowOf(t, base())+`]}`)
	if got, _ := s.Get(KindSkill, "x"); s.LoadErr() != nil || len(s.LeftOut()) != 0 || !reflect.DeepEqual(got, base()) {
		t.Fatalf("a valid gone_since: LoadErr %v LeftOut %v\n got %+v", s.LoadErr(), s.LeftOut(), got)
	}
}

func TestStoreLoadSanitisesUpdate(t *testing.T) {
	const reason = "x: update bookkeeping was damaged and starts again"
	cases := []struct {
		name     string
		damage   func(e *Entry)
		wantUpd  func(u *Update) bool // nil: Update must be gone
		wantPrev bool
		wantSigs int
	}{
		{name: "a bad candidate commit", damage: func(e *Entry) { e.Update.Candidate = "nothex" }, wantPrev: true},
		{name: "a bad went-back commit", damage: func(e *Entry) { e.Update.WentBackFrom = "short" }, wantPrev: true},
		{name: "a bad ready head", damage: func(e *Entry) { e.Update.ReadyHead = "nothex" }, wantPrev: true},
		{name: "ready without inventory", damage: func(e *Entry) { e.Update.Ready.Inventory = nil }, wantPrev: true},
		{name: "ready is not the candidate", damage: func(e *Entry) { e.Update.Ready.Commit = commitOf('9') }, wantPrev: true},
		{name: "ready with a bad commit", damage: func(e *Entry) { e.Update.Ready.Commit = "bad"; e.Update.Candidate = "bad" }, wantPrev: true},
		{name: "ready with a valid commit but no candidate", damage: func(e *Entry) { e.Update.Candidate = "" }, wantPrev: true},
		{name: "more sightings than the bound", damage: func(e *Entry) {
			e.Update.Sightings = nil
			for i := 0; i <= MaxSightings; i++ {
				e.Update.Sightings = append(e.Update.Sightings, Sighting{Commit: commitOf('1'), FirstSeen: fixedNow})
			}
		}, wantPrev: true},
		{name: "a bad previous commit", damage: func(e *Entry) { e.Previous.Commit = "bad" },
			wantUpd: func(u *Update) bool { return u.Candidate == commitOf('c') && u.Ready != nil }, wantSigs: 2},
		{name: "a bad sighting", damage: func(e *Entry) { e.Update.Sightings[0].Commit = "bad" },
			wantUpd: func(u *Update) bool { return u.Candidate == commitOf('c') && u.Ready != nil }, wantPrev: true, wantSigs: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := skillEntry("x", 'a')
			e.Name = "x"
			e.Added = &Added{At: fixedNow, By: "web"}
			e.Version.Seen = fixedNow
			e.Previous = &Version{Commit: commitOf('b'), Seen: fixedNow}
			e.Update = fullUpdate(fixedNow)
			e.Update.Candidate = commitOf('c')
			e.Update.Ready.Commit = commitOf('c')
			e.Update.WentBackFrom = commitOf('d')
			e.Update.Sightings[0].Commit = commitOf('c')
			e.Update.Sightings[1].Commit = commitOf('e')
			tc.damage(&e)
			s, data := openRaw(t, `{"version":1,"entries":[`+rowOf(t, e)+`]}`)
			if s.LoadErr() != nil {
				t.Fatalf("LoadErr = %v", s.LoadErr())
			}
			if got := s.LeftOut(); !reflect.DeepEqual(got, []string{reason}) {
				t.Errorf("LeftOut = %v", got)
			}
			check := func(s *Store) {
				t.Helper()
				g, ok := s.Get(KindSkill, "x")
				if !ok {
					t.Fatal("the entry was not loaded")
				}
				if g.Version.Commit != commitOf('a') || g.Version.Inventory == nil || !g.Version.Seen.Equal(fixedNow) || g.Added == nil {
					t.Errorf("the rest of the row changed: %+v", g)
				}
				if tc.wantPrev != (g.Previous != nil) {
					t.Errorf("Previous = %+v, want present %v", g.Previous, tc.wantPrev)
				}
				if tc.wantUpd == nil {
					if g.Update != nil {
						t.Errorf("Update kept: %+v", g.Update)
					}
					return
				}
				if g.Update == nil || !tc.wantUpd(g.Update) || len(g.Update.Sightings) != tc.wantSigs {
					t.Errorf("Update = %+v, want the part that was not damaged (%d sightings)", g.Update, tc.wantSigs)
				}
			}
			check(s)
			// The next write keeps the rest of the row, and the damage is gone.
			if err := s.Add(mcpEntry("docs-kb"), "", "web"); err != nil {
				t.Fatal(err)
			}
			s2, err := Open(data, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if s2.LoadErr() != nil || len(s2.LeftOut()) != 0 {
				t.Errorf("after the write: LoadErr %v LeftOut %v", s2.LoadErr(), s2.LeftOut())
			}
			check(s2)
		})
	}

	// A clean row says nothing.
	e := skillEntry("x", 'a')
	e.Added = &Added{At: fixedNow, By: "web"}
	e.Update = &Update{Candidate: commitOf('c'), FirstSeen: fixedNow}
	s, _ := openRaw(t, `{"version":1,"entries":[`+rowOf(t, e)+`]}`)
	if len(s.LeftOut()) != 0 {
		t.Errorf("a clean Update was reported: %v", s.LeftOut())
	}
}

func pluginParts() *PluginParts {
	return &PluginParts{
		Manifest: []string{"name", "version"},
		Skills:   []PartRec{{Name: "s", Path: "skills/s/SKILL.md", Extra: []string{"allowed-tools"}}},
		Commands: []PartRec{{Name: "c", Path: "commands/c.md", Extra: []string{}}},
		Agents:   []PartRec{{Name: "a", Path: "agents/a.md", Extra: []string{}}},
		Hooks:    []HookRec{{Event: "PreToolUse", Matcher: "Bash", Type: "command", Command: "./check.sh", Path: "hooks/hooks.json", Approves: true}},
		MCP:      []ServerRec{{Name: "m", Type: "http", Host: "mcp.example.com", Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp"}`)}},
		LSP:      []ServerRec{{Name: "l", Type: "stdio", Command: "lsp-bin", Config: json.RawMessage(`{"command":"lsp-bin"}`), LeftOut: "not in the image"}},
		Programs: []ProgramRec{{Kind: "monitor", Path: "monitors/m.json", Command: "tail -f x"}},
		Asks:     []string{"ask one"},
		Other:    []string{"themes"},
	}
}

func pluginEntry(name string, c byte) Entry {
	return Entry{
		Name: name, Kind: KindPlugin, Origin: OriginAdded,
		Source: Source{Type: "git", Repo: "github.com/o/r", Path: "plugins/" + name},
		Version: Version{Commit: commitOf(c), Inventory: &Inventory{
			Files:   []FileRec{{Path: "SKILL.md", Size: 5, SHA256: "ab"}, {Path: "scripts/a.sh", Size: 3, Exec: true, SHA256: "cd", Script: true}},
			Scripts: []string{"scripts/a.sh"}, Extra: []string{}, Lines: 1,
			Plugin: pluginParts(),
		}},
	}
}

func TestStoreFormatFollowsPlugin(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(pluginEntry("p1", 'a'), ts.stage(t, "p1"), "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 4 {
		t.Errorf("a file with a plugin has version %d, want 4", v)
	}
	// A 4 file loads, the plugin included.
	s2, err := Open(ts.data, nil, nil)
	if err != nil || s2.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s2.LoadErr())
	}
	got, ok := s2.Get(KindPlugin, "p1")
	if !ok || !reflect.DeepEqual(got.Version.Inventory.Plugin, pluginParts()) {
		t.Errorf("the plugin did not read back: %+v, %v", got, ok)
	}
	if err := ts.Remove(KindPlugin, "p1", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 1 {
		t.Errorf("after the plugin is removed the version is %d, want 1", v)
	}

	// The base rule holds under it: 2 with a bearer row, 3 with a recipe row.
	if err := ts.Add(bearerEntry("kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(pluginEntry("p1", 'a'), ts.stage(t, "p1b"), "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 4 {
		t.Errorf("bearer + plugin has version %d, want 4", v)
	}
	if err := ts.Remove(KindPlugin, "p1", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 2 {
		t.Errorf("bearer without the plugin has version %d, want 2", v)
	}
	if err := ts.Add(recipeEntry("gx"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(pluginEntry("p1", 'a'), ts.stage(t, "p1c"), "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Remove(KindPlugin, "p1", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 3 {
		t.Errorf("recipe without the plugin has version %d, want 3", v)
	}

	// A file of the next version is newer, not damaged.
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), fmt.Appendf(nil, `{"version":%d,"entries":[]}`, FormatVersion+1), 0o600); err != nil {
		t.Fatal(err)
	}
	s5, err := Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s5.LoadErr(), ErrNewerFile) || errors.Is(s5.LoadErr(), ErrCorrupt) {
		t.Errorf("a file of the next version: LoadErr = %v, want ErrNewerFile and not ErrCorrupt", s5.LoadErr())
	}

	// A build that knows only version 3 reads the 4 file as newer.
	if err := ts.Add(pluginEntry("p2", 'b'), ts.stage(t, "p2"), "a"); err != nil {
		t.Fatal(err)
	}
	was := FormatVersion
	FormatVersion = 3
	defer func() { FormatVersion = was }()
	s3, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s3.LoadErr(), ErrNewerFile) || errors.Is(s3.LoadErr(), ErrCorrupt) {
		t.Errorf("a format-3 build: LoadErr = %v, want ErrNewerFile and not ErrCorrupt", s3.LoadErr())
	}
}

// A kept row that is a plugin keeps the file at 4, as a kept auth row keeps 2.
func TestStoreKeptPluginRowKeepsVersion4(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	kept := `{"name":"grafana","kind":"mcp","origin":"added","source":{"type":"url","url":"https://grafana.example.com/mcp"}}`
	rows := []string{kept}
	// rowIsPlugin sees a row this build did not load, as it sees a loaded one.
	if !rowIsPlugin(json.RawMessage(`{"name":"x","kind":"plugin"}`)) || rowIsPlugin(json.RawMessage(kept)) {
		t.Fatal("rowIsPlugin misreads a row")
	}
	body := `{"version":1,"entries":[` + strings.Join(rows, ",") + `]}`
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, func(string, Entry, string) error { return nil }, nil)
	if err != nil || s.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s.LoadErr())
	}
	s.kept = append(s.kept, json.RawMessage(`{"name":"later","kind":"plugin","origin":"added"}`))
	if err := s.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, data); v != 4 {
		t.Errorf("a file that keeps a plugin row has version %d, want 4", v)
	}
}

func TestStoreAddPluginPlacesVersion(t *testing.T) {
	ts := newTestStore(t)
	staged := ts.stage(t, "p")
	e := pluginEntry("fmt-tools", 'a')
	if err := ts.Add(e, staged, "founder"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged folder was not moved: %v", err)
	}
	base := filepath.Join(ts.data, DirName, "versions", "plugin", "fmt-tools", commitOf('a'))
	for _, p := range []string{"files/SKILL.md", "files/scripts/a.sh", "inventory.json"} {
		if _, err := os.Stat(filepath.Join(base, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(ts.data, DirName, "versions", "skill")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a plugin made a skill folder: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(base, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inv Inventory
	if err := json.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(inv.Plugin, pluginParts()) {
		t.Errorf("inventory.json plugin = %+v", inv.Plugin)
	}
	dir, err := ts.VersionDir(KindPlugin, "fmt-tools", commitOf('a'))
	if err != nil || dir != filepath.Join(base, "files") {
		t.Errorf("VersionDir = %q, %v", dir, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "scripts", "a.sh")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the script mode: %v %v", fi, err)
	}

	// A skill of the same name has its own folder, and removing the plugin
	// clears only the plugin's.
	if err := ts.Add(skillEntry("fmt-tools", 'b'), ts.stage(t, "s"), "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Remove(KindPlugin, "fmt-tools", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ts.data, DirName, "versions", "plugin", "fmt-tools")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the plugin folder survived Remove: %v", err)
	}
	if _, err := ts.VersionDir(KindSkill, "fmt-tools", commitOf('b')); err != nil {
		t.Errorf("Remove of the plugin cleared the skill: %v", err)
	}
}

func TestStoreRefusesBadPluginAdds(t *testing.T) {
	ts := newTestStore(t)
	noInv := pluginEntry("a", 'a')
	noInv.Version.Inventory = nil
	if err := ts.Add(noInv, ts.stage(t, "a"), "a"); err == nil {
		t.Error("a plugin with no inventory was added")
	}
	if err := ts.Add(pluginEntry("b", 'a'), "", "a"); err == nil {
		t.Error("a plugin with no staged files was added")
	}
	if got := len(*ts.rows); got != 0 {
		t.Errorf("a refused add wrote audit rows: %v", *ts.rows)
	}
}

func TestStoreMaxPlugins(t *testing.T) {
	ts := newTestStore(t)
	for i := 0; i < 16; i++ {
		n := fmt.Sprintf("p%02d", i)
		if err := ts.Add(pluginEntry(n, 'a'), ts.stage(t, n), "a"); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	if err := ts.Add(pluginEntry("p99", 'a'), ts.stage(t, "p99"), "a"); !errors.Is(err, ErrTooMany) {
		t.Errorf("17th plugin = %v, want ErrTooMany", err)
	}
	// The limit is per kind: skills still have their own 64.
	if err := ts.Add(skillEntry("s", 'a'), ts.stage(t, "s"), "a"); err != nil {
		t.Errorf("skill after 16 plugins: %v", err)
	}
	if maxPerKind(KindPlugin) != 16 || maxPerKind(KindSkill) != MaxPerKind || maxPerKind(KindMCP) != MaxPerKind {
		t.Error("maxPerKind is wrong")
	}

	// A file holding 17 plugins is damaged, as 65 skills are.
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for i := 0; i < 17; i++ {
		b, _ := json.Marshal(pluginEntry(fmt.Sprintf("p%02d", i), 'a'))
		rows = append(rows, string(b))
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(`{"version":4,"entries":[`+strings.Join(rows, ",")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.LoadErr(), ErrCorrupt) {
		t.Errorf("17 plugins: LoadErr = %v, want ErrCorrupt", s.LoadErr())
	}
}

func TestSweepKeepsPluginVersions(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(pluginEntry("live", 'a'), ts.stage(t, "a"), "a"); err != nil {
		t.Fatal(err)
	}
	vk := filepath.Join(ts.data, DirName, "versions", "plugin")
	stale := filepath.Join(vk, "live", commitOf('b'))
	orphan := filepath.Join(vk, "gone", commitOf('a'))
	for _, d := range []string{stale, orphan} {
		if err := os.MkdirAll(filepath.Join(d, "files"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := ts.SweepVersions(); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{stale, orphan, filepath.Dir(orphan)} {
		if _, err := os.Lstat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived the sweep: %v", gone, err)
		}
	}
	if _, err := ts.VersionDir(KindPlugin, "live", commitOf('a')); err != nil {
		t.Errorf("the live plugin version was swept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vk, "live", commitOf('a'), "inventory.json")); err != nil {
		t.Errorf("the live inventory was swept: %v", err)
	}
}

func TestClonePluginParts(t *testing.T) {
	ts := newTestStore(t)
	e := pluginEntry("p", 'a')
	if err := ts.Add(e, ts.stage(t, "p"), "a"); err != nil {
		t.Fatal(err)
	}
	// Previous and a stored candidate carry plugin parts too.
	cur, _ := ts.Get(KindPlugin, "p")
	cur.Previous = &Version{Commit: commitOf('b'), Inventory: &Inventory{Plugin: pluginParts()}}
	cur.Update = &Update{Ready: &Version{Commit: commitOf('c'), Inventory: &Inventory{Plugin: pluginParts()}}}

	mutate := func(p *PluginParts) {
		p.Manifest[0] = "X"
		p.Skills[0].Name, p.Skills[0].Extra[0] = "X", "X"
		p.Commands[0].Name = "X"
		p.Agents[0].Name = "X"
		p.Hooks[0].Command = "X"
		p.MCP[0].Name, p.MCP[0].Config[2] = "X", 'X'
		p.LSP[0].Name, p.LSP[0].Config[2] = "X", 'X'
		p.Programs[0].Command = "X"
		p.Asks[0] = "X"
		p.Other[0] = "X"
	}
	c := cur.clone()
	for _, p := range []*PluginParts{c.Version.Inventory.Plugin, c.Previous.Inventory.Plugin, c.Update.Ready.Inventory.Plugin} {
		mutate(p)
	}
	if !reflect.DeepEqual(cur.Version.Inventory.Plugin, pluginParts()) ||
		!reflect.DeepEqual(cur.Previous.Inventory.Plugin, pluginParts()) ||
		!reflect.DeepEqual(cur.Update.Ready.Inventory.Plugin, pluginParts()) {
		t.Error("mutating a clone changed the original")
	}
	// What the store hands out is a copy as well.
	got, _ := ts.Get(KindPlugin, "p")
	mutate(got.Version.Inventory.Plugin)
	again, _ := ts.Get(KindPlugin, "p")
	if !reflect.DeepEqual(again.Version.Inventory.Plugin, pluginParts()) {
		t.Error("Get shares the plugin parts with the store")
	}
	// Empty stays empty and nil stays nil.
	var np *PluginParts
	if np.clone() != nil {
		t.Error("a nil plugin cloned to non-nil")
	}
	empty := (&PluginParts{Hooks: []HookRec{}, Asks: []string{}}).clone()
	if empty.Hooks == nil || empty.Asks == nil || empty.MCP != nil {
		t.Errorf("clone changed nil-ness: %+v", empty)
	}
}

// Final review item 7 (security F1): a library.json that would be over the
// size load reads is never written: the add is refused with an error, the old
// file stays as it was and still loads, and nothing of the entry is kept.
func TestStoreRefusesAnIndexTooLargeToLoad(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(pluginEntry("p1", 'a'), ts.stage(t, "p1"), "a"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(ts.data, DirName, FileName))
	if err != nil {
		t.Fatal(err)
	}
	big := pluginEntry("p2", 'b')
	for i := 0; i < 60000; i++ {
		big.Version.Inventory.Plugin.Programs = append(big.Version.Inventory.Plugin.Programs,
			ProgramRec{Kind: "monitor", Path: "monitors/monitors.json", Command: strings.Repeat("x", 150)})
	}
	err = ts.Add(big, ts.stage(t, "p2"), "a")
	if !errors.Is(err, ErrIndexTooLarge) {
		t.Fatalf("Add = %v, want ErrIndexTooLarge", err)
	}
	after, err := os.ReadFile(filepath.Join(ts.data, DirName, FileName))
	if err != nil || string(after) != string(before) {
		t.Fatalf("library.json changed (%d -> %d bytes), %v", len(before), len(after), err)
	}
	if _, ok := ts.Get(KindPlugin, "p2"); ok {
		t.Error("the refused entry is listed")
	}
	if _, err := os.Stat(filepath.Join(ts.data, DirName, "versions", "plugin", "p2")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused entry's files stayed: %v", err)
	}
	s2, err := Open(ts.data, nil, nil)
	if err != nil || s2.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s2.LoadErr())
	}
	if _, ok := s2.Get(KindPlugin, "p1"); !ok {
		t.Error("the old entry is gone")
	}
}

func hostSkillEntry(name string, c byte) Entry {
	e := skillEntry(name, c)
	e.Source = Source{Type: "host", Path: "~/.claude/skills/" + name}
	e.Version.Commit = strings.Repeat(string(c), 64)
	return e
}

func hostPluginEntry(name string, c byte) Entry {
	e := pluginEntry(name, c)
	e.Source = Source{Type: "host", Path: "~/.claude/plugins/cache/mk/" + name + "/1.0.0"}
	e.Version.Commit = strings.Repeat(string(c), 64)
	return e
}

func TestStoreFormatFollowsHostSource(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(hostSkillEntry("hs", 'a'), ts.stage(t, "hs"), "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 5 {
		t.Errorf("a file with a host skill has version %d, want 5", v)
	}
	// The folder is where VersionDir looks, as for a git version.
	dir, err := ts.VersionDir(KindSkill, "hs", strings.Repeat("a", 64))
	if err != nil {
		t.Fatalf("VersionDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
		t.Errorf("the staged files are not in the version folder: %v", err)
	}
	// A 5 file loads, the host row included, and the copy time is the add time.
	s2, err := Open(ts.data, nil, nil)
	if err != nil || s2.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s2.LoadErr())
	}
	got, ok := s2.Get(KindSkill, "hs")
	if !ok || got.Source.Type != "host" || got.Source.Path != "~/.claude/skills/hs" {
		t.Fatalf("the host row did not read back: %+v, %v", got, ok)
	}
	if got.Added == nil || got.Added.At.IsZero() || got.SeenOf(got.Version) != got.Added.At {
		t.Errorf("SeenOf = %v, Added = %+v: the copy time is the add time", got.SeenOf(got.Version), got.Added)
	}
	if !got.Version.Seen.IsZero() || !got.Version.Since.IsZero() || got.Version.Label != "" {
		t.Errorf("a host version has no Seen, Since or Label: %+v", got.Version)
	}
	if err := ts.Remove(KindSkill, "hs", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 1 {
		t.Errorf("after the host skill is removed the version is %d, want 1", v)
	}

	// A host plugin writes 5 too, and 5 outranks 4 (plugin), 3 and 2.
	if err := ts.Add(hostPluginEntry("hp", 'b'), ts.stage(t, "hp"), "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 5 {
		t.Errorf("a file with a host plugin has version %d, want 5", v)
	}
	if err := ts.Remove(KindPlugin, "hp", "a"); err != nil {
		t.Fatal(err)
	}
	// A git plugin alone stays 4; a host row next to it makes 5; removing the
	// host row returns to 4.
	if err := ts.Add(pluginEntry("gp", 'c'), ts.stage(t, "gp"), "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 4 {
		t.Errorf("a git plugin alone has version %d, want 4", v)
	}
	if err := ts.Add(hostSkillEntry("hs", 'a'), ts.stage(t, "hs2"), "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 5 {
		t.Errorf("git plugin + host skill has version %d, want 5", v)
	}
	if err := ts.Remove(KindSkill, "hs", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 4 {
		t.Errorf("after the host row goes the version is %d, want 4", v)
	}

	// A build that knows only format 4 reads the 5 file as newer, not damaged.
	if err := ts.Add(hostSkillEntry("hs", 'a'), ts.stage(t, "hs3"), "a"); err != nil {
		t.Fatal(err)
	}
	was := FormatVersion
	FormatVersion = 4
	defer func() { FormatVersion = was }()
	s4, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s4.LoadErr(), ErrNewerFile) || errors.Is(s4.LoadErr(), ErrCorrupt) {
		t.Errorf("a format-4 build: LoadErr = %v, want ErrNewerFile and not ErrCorrupt", s4.LoadErr())
	}
}

// rowIsHost tells a host copy's row (the rows that keep the file at format 5)
// from a git row and a row with no source.
func TestRowIsHost(t *testing.T) {
	if !rowIsHost(json.RawMessage(`{"name":"x","kind":"skill","source":{"type":"host","path":"~/a"}}`)) ||
		rowIsHost(json.RawMessage(`{"name":"x","kind":"skill","source":{"type":"git"}}`)) ||
		rowIsHost(json.RawMessage(`{"name":"x","kind":"mcp"}`)) {
		t.Fatal("rowIsHost misreads a row")
	}
}

func TestStoreAddHostPinning(t *testing.T) {
	ts := newTestStore(t)
	// A host entry needs its staged files and its inventory, as a git one does.
	e := hostSkillEntry("hs", 'a')
	if err := ts.Add(e, "", "a"); err == nil {
		t.Error("a host skill without staged files was added")
	}
	e.Version.Inventory = nil
	if err := ts.Add(e, ts.stage(t, "x1"), "a"); err == nil {
		t.Error("a host skill without an inventory was added")
	}
	// A 40-hex commit is a git shape, not a digest.
	e = hostSkillEntry("hs", 'a')
	e.Version.Commit = strings.Repeat("a", 40)
	if err := ts.Add(e, ts.stage(t, "x2"), "a"); err == nil {
		t.Error("a host skill pinned by a 40-hex commit was added")
	}
	// A host mcp entry is refused: a host url server is an ordinary url entry.
	m := mcpEntry("hm")
	m.Source = Source{Type: "host", Path: "~/.claude.json"}
	if err := ts.Add(m, "", "a"); err == nil {
		t.Error("a host mcp entry was added")
	}
}

// A library.json row an older or edited file carries with the shipped-only
// recipe keys is not trusted: the file is reported damaged, and it never
// loads as an entry that could send a secret to a host the row names.
func TestLibraryJSONWithKindsRefused(t *testing.T) {
	for name, mutate := range map[string]func(e *Entry){
		"kinds":    func(e *Entry) { e.Origin = OriginAdded },
		"leaveout": func(e *Entry) { e.Origin = OriginAdded },
	} {
		t.Run(name, func(t *testing.T) {
			e := kindsEntry("atl")
			mutate(&e)
			if name == "leaveout" {
				e.Needs.LeaveOut = []KindLeaveOut{{Kind: "confluence-scoped", Reason: "not served"}}
			}
			row, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			data := t.TempDir()
			lib := filepath.Join(data, DirName)
			if err := os.MkdirAll(lib, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lib, FileName), []byte(`{"version":3,"entries":[`+string(row)+`]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := Open(data, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !errors.Is(s.LoadErr(), ErrCorrupt) {
				t.Fatalf("LoadErr = %v, want ErrCorrupt", s.LoadErr())
			}
			if _, ok := s.Get(KindMCP, "atl"); ok {
				t.Error("the row loaded")
			}
		})
	}
}

// A folder row writes 6, a file without one writes what the older rules give,
// and a build that reads up to 5 calls the file newer and leaves it alone.
func TestStoreFormatFollowsFolder(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(folderEntry("ops-bin"), ts.stage(t, "f"), "a"); err == nil {
		t.Fatal("a folder entry was added with staged files")
	}
	if err := ts.Add(folderEntry("ops-bin"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 6 {
		t.Errorf("a file with a folder has version %d, want 6", v)
	}
	s2, err := Open(ts.data, nil, nil)
	if err != nil || s2.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s2.LoadErr())
	}
	got, ok := s2.Get(KindFolder, "ops-bin")
	want := folderEntry("ops-bin")
	want.Added = &Added{At: fixedNow, By: "a"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("the folder row read back as %+v, %v", got, ok)
	}

	file := filepath.Join(ts.data, DirName, FileName)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		was := FormatVersion
		FormatVersion = 5
		defer func() { FormatVersion = was }()
		old, err := Open(ts.data, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(old.LoadErr(), ErrNewerFile) || errors.Is(old.LoadErr(), ErrCorrupt) {
			t.Errorf("a format-5 build: LoadErr = %v, want ErrNewerFile and not ErrCorrupt", old.LoadErr())
		}
		if err := old.Add(mcpEntry("more"), "", "a"); !errors.Is(err, ErrNewerFile) {
			t.Errorf("a format-5 build added to the file: %v", err)
		}
		if err := old.Remove(KindMCP, "plain", "a"); !errors.Is(err, ErrNewerFile) {
			t.Errorf("a format-5 build removed from the file: %v", err)
		}
	}()
	if after, err := os.ReadFile(file); err != nil || string(after) != string(before) {
		t.Errorf("the older build rewrote the file: %v\n%s", err, after)
	}

	if err := ts.Remove(KindFolder, "ops-bin", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 1 {
		t.Errorf("after the folder is removed the version is %d, want 1", v)
	}
}

// Every version this build knows loads, and the next one is newer.
func TestStoreFormatVersionsOneToFolderLoad(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 8; v++ {
		if err := os.WriteFile(filepath.Join(lib, FileName), fmt.Appendf(nil, `{"version":%d,"entries":[]}`, v), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(data, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if v <= 7 && s.LoadErr() != nil {
			t.Errorf("version %d: LoadErr = %v", v, s.LoadErr())
		}
		if v == 8 && !errors.Is(s.LoadErr(), ErrNewerFile) {
			t.Errorf("version 8: LoadErr = %v, want ErrNewerFile", s.LoadErr())
		}
	}
}

// A kept row (one this build does not load) of a folder keeps the file at 6.
func TestStoreKeptFolderRowKeepsVersion6(t *testing.T) {
	ts := newTestStore(t)
	ts.kept = []json.RawMessage{json.RawMessage(`{"name":"later","kind":"folder"}`)}
	if err := ts.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 6 {
		t.Errorf("a kept folder row: version %d, want 6", v)
	}
}

func TestStoreFolderCapAndClone(t *testing.T) {
	ts := newTestStore(t)
	for i := range 64 {
		if err := ts.Add(folderEntry(fmt.Sprintf("f%d", i)), "", "a"); err != nil {
			t.Fatalf("folder %d: %v", i+1, err)
		}
	}
	if err := ts.Add(folderEntry("one-more"), "", "a"); !errors.Is(err, ErrTooMany) {
		t.Errorf("65th folder = %v, want ErrTooMany", err)
	}
	listed, ok := ts.Get(KindFolder, "f0")
	if !ok {
		t.Fatal("f0 is not there")
	}
	listed.Facts.BoxHas[0] = "changed"
	listed.Facts.Checked = time.Time{}
	again, _ := ts.Get(KindFolder, "f0")
	if again.Facts.BoxHas[0] != "jq" || !again.Facts.Checked.Equal(fixedNow) {
		t.Errorf("the store's facts changed with a listed entry's: %+v", again.Facts)
	}
}
