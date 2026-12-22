package desk

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

// fixture is a home, a data dir beside it and a Desk for the default instance.
type fixture struct {
	home, data string
	d          *Desk
}

func newFixture(t *testing.T, defaultInstance bool) fixture {
	t.Helper()
	h := realHome(t)
	t.Setenv("HOME", h)
	data := filepath.Join(filepath.Dir(h), "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	f := fixture{home: h, data: data}
	f.d = New(Options{Home: h, DataDir: data, DefaultInstance: defaultInstance,
		Now: func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }})
	return f
}

func (f fixture) desk() string { return filepath.Join(f.home, "culibox") }

func readMarkerID(t *testing.T, dir string) (id string, raw []byte) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".culibox-desk"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Version int    `json:"version"`
		ID      string `json:"id"`
		Created string `json:"created"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != 1 || m.Created != "2026-12-01T10:00:00Z" {
		t.Fatalf("marker = %s", b)
	}
	return m.ID, b
}

func TestCreateAbsent(t *testing.T) {
	f := newFixture(t, true)
	if st := f.d.State(); st.Kind != Absent || st.Path != f.desk() {
		t.Fatalf("State before create = %+v", st)
	}
	st, err := f.d.Create("")
	if err != nil || st.Kind != Ours || st.Path != f.desk() {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	dst, err := os.Lstat(f.desk())
	if err != nil || !dst.IsDir() || dst.Mode().Perm() != 0o700 {
		t.Fatalf("desk dir = %v, %v", dst, err)
	}
	mst, err := os.Lstat(filepath.Join(f.desk(), ".culibox-desk"))
	if err != nil || !mst.Mode().IsRegular() || mst.Mode().Perm() != 0o600 {
		t.Fatalf("marker = %v, %v", mst, err)
	}
	id, _ := readMarkerID(t, f.desk())
	if !hex32.MatchString(id) {
		t.Fatalf("marker id %q is not 32 hex", id)
	}
	for _, name := range []string{"README.md", "CLAUDE.md"} {
		b, err := os.ReadFile(filepath.Join(f.desk(), name))
		if err != nil || len(b) == 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	claude, _ := os.ReadFile(filepath.Join(f.desk(), "CLAUDE.md"))
	if n := len(strings.Split(strings.TrimSpace(string(claude)), "\n")); n != 3 || !strings.Contains(string(claude), "guides/") {
		t.Fatalf("CLAUDE.md is not three lines naming guides/: %q", claude)
	}
	readme, _ := os.ReadFile(filepath.Join(f.desk(), "README.md"))
	if !strings.Contains(string(readme), "guides/") || !strings.Contains(string(readme), "Audit") {
		t.Fatalf("README.md lacks the guides/ and audit pointers: %q", readme)
	}
	rec, ok, err := Load(f.data)
	if err != nil || !ok || rec.Path != f.desk() || rec.ID != id || rec.Version != 1 {
		t.Fatalf("desk.json = %+v, %v, %v", rec, ok, err)
	}
	if got := f.d.State(); got.Kind != Ours {
		t.Fatalf("State after create = %+v", got)
	}
	// Create again is a no-op that reports Ours.
	if st, err := f.d.Create(""); err != nil || st.Kind != Ours {
		t.Fatalf("second Create = %+v, %v", st, err)
	}
	if id2, _ := readMarkerID(t, f.desk()); id2 != id {
		t.Fatal("a second Create changed the marker id")
	}
}

func TestCreateWritesProfileName(t *testing.T) {
	f := newFixture(t, true)
	f.d.SetProfileName("desk-culibox")
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := Load(f.data)
	if rec.ProfileName != "desk-culibox" {
		t.Fatalf("profile_name = %q", rec.ProfileName)
	}
}

func TestCreateKeepsRecordedFieldsWhenNameUnknown(t *testing.T) {
	f := newFixture(t, true)
	if err := Save(f.data, File{Version: 1, ProfileName: "desk-2", OneClickProfile: "p"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := Load(f.data)
	if rec.ProfileName != "desk-2" || rec.OneClickProfile != "p" {
		t.Fatalf("Create dropped recorded fields: %+v", rec)
	}
}

func TestCreateEmptyDirAdopts(t *testing.T) {
	f := newFixture(t, true)
	if err := os.Mkdir(f.desk(), 0o755); err != nil {
		t.Fatal(err)
	}
	if st := f.d.State(); st.Kind != Absent {
		t.Fatalf("State of an empty dir = %+v, want absent (nothing to protect)", st)
	}
	st, err := f.d.Create("")
	if err != nil || st.Kind != Ours {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	if _, err := os.Lstat(filepath.Join(f.desk(), ".culibox-desk")); err != nil {
		t.Fatal(err)
	}
}

func TestCreateMakesMissingParentsUnderHome(t *testing.T) {
	f := newFixture(t, true)
	p := filepath.Join(f.home, "work", "notes", "desk")
	st, err := f.d.Create(p)
	if err != nil || st.Kind != Ours || st.Path != p {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	if rec, _, _ := Load(f.data); rec.Path != p {
		t.Fatalf("desk.json path = %q", rec.Path)
	}
	if f.d.Path() != p {
		t.Fatalf("Path() = %q after choosing %q", f.d.Path(), p)
	}
}

func TestCreateRefusesMissingParentsOutsideHome(t *testing.T) {
	f := newFixture(t, true)
	outside := filepath.Join(filepath.Dir(f.home), "other", "deep", "desk")
	_, err := f.d.Create(outside)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Create = %v, want ErrInvalid", err)
	}
	if _, serr := os.Lstat(filepath.Dir(filepath.Dir(outside))); serr == nil {
		t.Fatal("Create made folders outside home")
	}
	if _, ok, _ := Load(f.data); ok {
		t.Fatal("desk.json was written")
	}
}

func TestCreateForeignUntouched(t *testing.T) {
	f := newFixture(t, true)
	if err := os.Mkdir(f.desk(), 0o755); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(f.desk(), "notes.txt")
	if err := os.WriteFile(notes, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := f.d.State(); st.Kind != Foreign {
		t.Fatalf("State = %+v, want foreign", st)
	}
	st, err := f.d.Create("")
	if !errors.Is(err, ErrForeign) || st.Kind != Foreign {
		t.Fatalf("Create = %+v, %v; want ErrForeign", st, err)
	}
	if msg := err.Error(); !strings.Contains(msg, f.desk()) || !strings.Contains(msg, "never takes over") || !strings.HasSuffix(msg, ".") {
		t.Fatalf("refusal text = %q", msg)
	}
	ents, _ := os.ReadDir(f.desk())
	if len(ents) != 1 || ents[0].Name() != "notes.txt" {
		t.Fatalf("the folder changed: %v", ents)
	}
	if b, _ := os.ReadFile(notes); string(b) != "mine\n" {
		t.Fatalf("notes.txt changed: %q", b)
	}
	if _, ok, _ := Load(f.data); ok {
		t.Fatal("desk.json was written")
	}
}

func TestCreateForeignFile(t *testing.T) {
	f := newFixture(t, true)
	if err := os.WriteFile(f.desk(), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Create(""); !errors.Is(err, ErrForeign) {
		t.Fatalf("Create over a file = %v", err)
	}
}

func TestCreateSymlinkRefused(t *testing.T) {
	f := newFixture(t, true)
	target := filepath.Join(filepath.Dir(f.home), "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, f.desk()); err != nil {
		t.Fatal(err)
	}
	if st := f.d.State(); st.Kind != Foreign {
		t.Fatalf("State = %+v, want foreign", st)
	}
	st, err := f.d.Create("")
	if !errors.Is(err, ErrForeign) || st.Kind != Foreign {
		t.Fatalf("Create = %+v, %v; want ErrForeign", st, err)
	}
	if lst, err := os.Lstat(f.desk()); err != nil || lst.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v, %v", lst, err)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Fatalf("something was written through the link: %v", ents)
	}
}

func TestRepairKeepsFiles(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	oldID, _ := readMarkerID(t, f.desk())
	readme := filepath.Join(f.desk(), "README.md")
	before, _ := os.ReadFile(readme)
	// A user edit of README.md must survive too.
	before = append(before, []byte("\nmy line\n")...)
	if err := os.WriteFile(readme, before, 0o644); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(f.desk(), "notes.md")
	if err := os.WriteFile(notes, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.desk(), ".culibox-desk")); err != nil {
		t.Fatal(err)
	}
	st := f.d.State()
	if st.Kind != Invalid || !strings.Contains(st.Reason, "Repair") {
		t.Fatalf("State = %+v, want invalid mentioning Repair", st)
	}
	st, err := f.d.Repair()
	if err != nil || st.Kind != Ours {
		t.Fatalf("Repair = %+v, %v", st, err)
	}
	newID, _ := readMarkerID(t, f.desk())
	if newID == oldID || !hex32.MatchString(newID) {
		t.Fatalf("marker id %q after repair (old %q)", newID, oldID)
	}
	if rec, _, _ := Load(f.data); rec.ID != newID {
		t.Fatalf("desk.json id = %q, want %q", rec.ID, newID)
	}
	if b, _ := os.ReadFile(readme); string(b) != string(before) {
		t.Fatal("README.md changed")
	}
	if b, _ := os.ReadFile(notes); string(b) != "keep\n" {
		t.Fatal("notes.md changed")
	}
	if got := f.d.State(); got.Kind != Ours {
		t.Fatalf("State after repair = %+v", got)
	}
}

func TestRepairReplacesWrongMarker(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(f.desk(), ".culibox-desk")
	if err := os.WriteFile(marker, []byte(`{"version":1,"id":"ffffffffffffffffffffffffffffffff","created":"2020-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := f.d.State(); st.Kind != Invalid {
		t.Fatalf("State = %+v, want invalid (marker id mismatch)", st)
	}
	if st, err := f.d.Repair(); err != nil || st.Kind != Ours {
		t.Fatalf("Repair = %+v, %v", st, err)
	}
}

func TestRepairRefusesUnrecorded(t *testing.T) {
	f := newFixture(t, true)
	if err := os.Mkdir(f.desk(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.desk(), "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Repair(); !errors.Is(err, ErrForeign) {
		t.Fatalf("Repair with no record = %v, want ErrForeign", err)
	}
	if _, err := os.Lstat(filepath.Join(f.desk(), ".culibox-desk")); err == nil {
		t.Fatal("Repair wrote a marker into an unrecorded folder")
	}
	// A record for another path does not license a repair of the default one.
	elsewhere := filepath.Join(f.home, "elsewhere")
	if err := Save(f.data, File{Version: 1, Path: elsewhere, ID: strings.Repeat("a", 32)}); err != nil {
		t.Fatal(err)
	}
	if st, err := f.d.Repair(); err == nil {
		t.Fatalf("Repair of an absent recorded path succeeded: %+v", st)
	}
	if _, err := os.Lstat(elsewhere); err == nil {
		t.Fatal("Repair made a folder")
	}
}

func TestRepairOnOursIsNoop(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	id, _ := readMarkerID(t, f.desk())
	if st, err := f.d.Repair(); err != nil || st.Kind != Ours {
		t.Fatalf("Repair = %+v, %v", st, err)
	}
	if id2, _ := readMarkerID(t, f.desk()); id2 != id {
		t.Fatal("Repair on a healthy Desk changed the marker")
	}
}

func TestMarkerIDMismatchInvalid(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(f.desk(), ".culibox-desk")
	if err := os.WriteFile(marker, []byte(`{"version":1,"id":"00000000000000000000000000000000","created":"2020-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := f.d.State()
	if st.Kind != Invalid || st.Reason == "" {
		t.Fatalf("State = %+v, want invalid with a reason", st)
	}
	if _, err := f.d.Create(""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Create on an invalid Desk = %v, want ErrInvalid", err)
	}
}

func TestMarkerBadContent(t *testing.T) {
	for name, body := range map[string]string{
		"not json":   "{",
		"short id":   `{"version":1,"id":"abc","created":"x"}`,
		"newer":      `{"version":2,"id":"0123456789abcdef0123456789abcdef","created":"x"}`,
		"empty file": "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			if _, err := f.d.Create(""); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.desk(), ".culibox-desk"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if st := f.d.State(); st.Kind != Invalid {
				t.Fatalf("State = %+v, want invalid", st)
			}
		})
	}
}

func TestMarkerNotRegularInvalid(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(f.desk(), ".culibox-desk")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", marker); err != nil {
		t.Fatal(err)
	}
	if st := f.d.State(); st.Kind != Invalid {
		t.Fatalf("State with a symlink marker = %+v, want invalid", st)
	}
	if st, err := f.d.Repair(); err != nil || st.Kind != Ours {
		t.Fatalf("Repair = %+v, %v", st, err)
	}
	if lst, _ := os.Lstat(marker); !lst.Mode().IsRegular() {
		t.Fatal("marker is still not a regular file")
	}
	if b, err := os.ReadFile("/etc/hostname"); err == nil && len(b) == 0 {
		t.Fatal("the link target was touched")
	}
}

func TestDataDirOverlap(t *testing.T) {
	h := realHome(t)
	t.Setenv("HOME", h)
	data := filepath.Join(h, "culibox")
	d := New(Options{Home: h, DataDir: data, DefaultInstance: true})
	st := d.State()
	if st.Kind != Invalid || st.Reason == "" {
		t.Fatalf("State = %+v, want invalid", st)
	}
	if _, err := d.Create(""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Create = %v, want ErrInvalid", err)
	}
	if _, err := os.Lstat(data); err == nil {
		t.Fatal("Create made the folder")
	}
}

func TestConcurrentCreateOneDesk(t *testing.T) {
	f := newFixture(t, true)
	runConcurrent(t, f, func() *Desk { return f.d })
}

func TestConcurrentCreateSeparateDesks(t *testing.T) {
	f := newFixture(t, true)
	runConcurrent(t, f, func() *Desk {
		return New(Options{Home: f.home, DataDir: f.data, DefaultInstance: true,
			Now: func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }})
	})
}

func runConcurrent(t *testing.T, f fixture, mk func() *Desk) {
	t.Helper()
	const n = 8
	var wg sync.WaitGroup
	states := make([]State, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		d := mk()
		go func() {
			defer wg.Done()
			states[i], errs[i] = d.Create("")
		}()
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil || states[i].Kind != Ours {
			t.Fatalf("goroutine %d: %+v, %v", i, states[i], errs[i])
		}
	}
	id, _ := readMarkerID(t, f.desk())
	rec, ok, err := Load(f.data)
	if err != nil || !ok || rec.ID != id {
		t.Fatalf("desk.json = %+v, %v, %v; marker id %q", rec, ok, err, id)
	}
	ents, _ := os.ReadDir(f.data)
	if len(ents) != 2 { // desk.json and desk.lock, no temp file
		t.Fatalf("data dir holds more than desk.json and desk.lock: %v", ents)
	}
}

func TestPathStableAfterDataDirMove(t *testing.T) {
	h := realHome(t)
	t.Setenv("HOME", h)
	a := filepath.Join(filepath.Dir(h), "dataA")
	b := filepath.Join(filepath.Dir(h), "dataB")
	for _, d := range []string{a, b} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	da := New(Options{Home: h, DataDir: a, DefaultInstance: false})
	st, err := da.Create("")
	if err != nil || st.Kind != Ours {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	if st.Path != DefaultPath(h, a, false) {
		t.Fatalf("created at %q, want %q", st.Path, DefaultPath(h, a, false))
	}
	raw, err := os.ReadFile(filepath.Join(a, "desk.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, "desk.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	db := New(Options{Home: h, DataDir: b, DefaultInstance: false})
	if got := db.Path(); got != st.Path || got == DefaultPath(h, b, false) {
		t.Fatalf("Path() after the move = %q, want %q", got, st.Path)
	}
	if got := db.State(); got.Kind != Ours {
		t.Fatalf("State after the move = %+v", got)
	}
}

func TestStateReportsUnreadableRecord(t *testing.T) {
	f := newFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.data, "desk.json"), []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := f.d.State()
	if st.Kind != Invalid || st.Reason == "" {
		t.Fatalf("State = %+v, want invalid", st)
	}
	if _, err := f.d.Create(""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Create = %v, want ErrInvalid", err)
	}
	if _, err := os.Lstat(f.desk()); err == nil {
		t.Fatal("Create made the folder despite an unreadable desk.json")
	}
}

func TestCreateRollsBackWhenRecordCannotBeSaved(t *testing.T) {
	f := newFixture(t, true)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	// desk.lock must exist already: the folder is read-only for the save only.
	if err := os.WriteFile(filepath.Join(f.data, "desk.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.data, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(f.data, 0o700)
	if _, err := f.d.Create(""); err == nil {
		t.Fatal("Create succeeded though desk.json could not be written")
	}
	if _, err := os.Lstat(f.desk()); err == nil {
		t.Fatal("a half-made Desk was left behind")
	}
}

func TestCreateAdoptsEmptyDirAs0700(t *testing.T) {
	f := newFixture(t, true)
	if err := os.Mkdir(f.desk(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.desk(), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(f.desk())
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("adopted folder mode = %v, %v; want 0700", st.Mode().Perm(), err)
	}
}

func TestCreateOtherPathRefusedWhileOurs(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(f.data, "desk.json"))
	other := filepath.Join(f.home, "elsewhere")
	st, err := f.d.Create(other)
	if !errors.Is(err, ErrInvalid) || st.Kind != Ours || st.Path != f.desk() {
		t.Fatalf("Create(other) = %+v, %v; want Ours at the old path with ErrInvalid", st, err)
	}
	if msg := err.Error(); !strings.Contains(msg, f.desk()) || !strings.Contains(msg, other) || !strings.HasSuffix(msg, ".") {
		t.Fatalf("refusal text = %q", msg)
	}
	if _, serr := os.Lstat(other); serr == nil {
		t.Fatal("a folder was made at the other path")
	}
	if after, _ := os.ReadFile(filepath.Join(f.data, "desk.json")); string(after) != string(before) {
		t.Fatal("desk.json changed")
	}
	// The recorded path itself, spelled out, is still fine.
	if st, err := f.d.Create(f.desk()); err != nil || st.Kind != Ours {
		t.Fatalf("Create(recorded path) = %+v, %v", st, err)
	}
}

func TestCreateOtherPathAllowedWhenRecordedIsNotOurs(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.desk(), ".culibox-desk")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(f.home, "elsewhere")
	if st, err := f.d.Create(other); err != nil || st.Kind != Ours || st.Path != other {
		t.Fatalf("Create(other) = %+v, %v", st, err)
	}
}

func TestCreateNeverReturnsNotOursWithoutError(t *testing.T) {
	f := newFixture(t, true)
	f.d.beforeVerify = func() { _ = os.Remove(filepath.Join(f.desk(), ".culibox-desk")) }
	st, err := f.d.Create("")
	if err == nil || st.Kind == Ours {
		t.Fatalf("Create that ended not-Ours = %+v, %v; want an error", st, err)
	}
	if !strings.HasSuffix(err.Error(), ".") {
		t.Fatalf("error is not a sentence: %q", err)
	}
}

func TestOpenDeskRefusesALink(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	real := filepath.Join(tmp, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if r, err := openDesk(link); err == nil {
		r.Close()
		t.Fatal("openDesk followed a symlink")
	}
	r, err := openDesk(real)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
}

func TestRecorded(t *testing.T) {
	f := newFixture(t, true)
	if f.d.Recorded() {
		t.Fatal("Recorded before any Desk was made")
	}
	f.d.SetGuides(guideSrc(), "v1", "c")
	if st, err := f.d.Create(""); err != nil || st.Kind != Ours {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	if !f.d.Recorded() {
		t.Fatal("not Recorded after Create")
	}
	if err := os.WriteFile(filepath.Join(f.data, FileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !f.d.Recorded() {
		t.Fatal("an unreadable desk.json must count as recorded")
	}
}

func TestInspectLooksAtAnyPathWithoutWriting(t *testing.T) {
	f := newFixture(t, true)
	if st := f.d.Inspect(f.desk()); st.Kind != Absent || st.Path != f.desk() {
		t.Fatalf("absent: %+v", st)
	}
	if st := f.d.Inspect("relative/desk"); st.Kind != Invalid || st.Reason == "" {
		t.Fatalf("relative: %+v", st)
	}
	other := filepath.Join(f.home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if st := f.d.Inspect(other); st.Kind != Foreign {
		t.Fatalf("foreign: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(f.data, FileName)); !os.IsNotExist(err) {
		t.Fatal("Inspect wrote desk.json")
	}
	// It reads under Desk's lock, so it waits for a Create that holds it and
	// sees the result, never a half-made Desk.
	unlock, err := f.d.lock()
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan State, 1)
	go func() { got <- f.d.Inspect(f.desk()) }()
	select {
	case st := <-got:
		t.Fatalf("Inspect did not wait for the lock: %+v", st)
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case st := <-got:
		if st.Kind != Absent {
			t.Fatalf("after the lock: %+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Inspect still waiting after the lock was released")
	}
	// A path that is not usable is refused before the lock is asked for.
	unlock, err = f.d.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if st := f.d.Inspect("relative/desk"); st.Kind != Invalid {
		t.Fatalf("relative under lock: %+v", st)
	}
}

func TestInspectAppliesTheOneDeskRule(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(f.home, "second")
	st := f.d.Inspect(other)
	if st.Kind != Invalid || !strings.Contains(st.Reason, "Desk already exists at "+f.desk()) {
		t.Fatalf("Inspect(other) = %+v", st)
	}
	// Create keeps the same rule as the locked authority, with the same text.
	if _, err := f.d.Create(other); err == nil || err.Error() != st.Reason {
		t.Fatalf("Create(other) err = %v, want %q", err, st.Reason)
	}
	// Desk's own path is not "elsewhere".
	if got := f.d.Inspect(f.desk()); got.Kind != Ours {
		t.Fatalf("Inspect(own) = %+v", got)
	}
}

// A program folder added after the start is one Desk must not be made over or
// repaired in: the list is asked at each call.
func TestCreateAndRepairAskTheLiveList(t *testing.T) {
	f := newFixture(t, true)
	var live []box.ProtectedDir
	f.d.opts.LiveProtected = func() []box.ProtectedDir { return live }
	tools := []box.ProtectedDir{box.ToolsDirProtected(filepath.Join(f.desk(), "tools"))}
	refused := func(what string, st State, err error) {
		t.Helper()
		if !errors.Is(err, ErrInvalid) || st.Kind != Invalid || !strings.Contains(st.Reason, box.ToolFolderKind) {
			t.Errorf("%s = %+v, %v; want a refusal that names the %s", what, st, err, box.ToolFolderKind)
		}
	}
	live = tools
	st, err := f.d.Create("")
	refused("Create", st, err)
	if _, err := os.Lstat(f.desk()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Desk's folder was made: %v", err)
	}
	refused("Inspect", f.d.Inspect(f.desk()), ErrInvalid)
	live = nil
	if st, err := f.d.Create(""); err != nil || st.Kind != Ours {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	if err := os.Remove(filepath.Join(f.desk(), MarkerName)); err != nil {
		t.Fatal(err)
	}
	live = tools
	st, err = f.d.Repair()
	refused("Repair", st, err)
	live = nil
	if st, err := f.d.Repair(); err != nil || st.Kind != Ours {
		t.Errorf("Repair = %+v, %v", st, err)
	}
}
