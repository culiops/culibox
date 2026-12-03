package desk

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

func TestAssignName(t *testing.T) {
	cases := []struct {
		taken    []string
		recorded string
		want     string
	}{
		{nil, "", "desk"},
		{[]string{"desk"}, "", "desk-culibox"},
		{[]string{"desk", "desk-culibox"}, "", "desk-culibox-2"},
		{[]string{"desk", "desk-culibox", "desk-culibox-2"}, "", "desk-culibox-3"},
		{[]string{"desk"}, "desk", "desk"},
		{[]string{"desk", "desk-culibox"}, "desk-culibox", "desk-culibox"},
		{[]string{"claude", "shell"}, "", "desk"},
	}
	for _, c := range cases {
		if got := AssignName(c.taken, c.recorded); got != c.want {
			t.Errorf("AssignName(%v, %q) = %q, want %q", c.taken, c.recorded, got, c.want)
		}
	}
}

func TestProfileFields(t *testing.T) {
	p := Profile("desk", "claude", "/home/u/culibox")
	if p.Name != "desk" || p.Bin != "claude" || p.DefaultCwd != "/home/u/culibox" {
		t.Fatalf("profile = %+v", p)
	}
	// Boxed by default, never box-only: the user may pick Host per session or
	// change the tier (the risk lands on their machine, so it is their call).
	if p.Runtime != config.RuntimeBox || p.BoxOnly {
		t.Fatalf("tier = %q box_only=%v", p.Runtime, p.BoxOnly)
	}
	if p.AWS != nil || p.GitHub != nil || p.AWSConnections != nil || p.Tokens != nil || p.CloneOf != "" || p.ContextPaths != nil || p.Options != nil {
		t.Fatalf("profile carries more than the spec lists: %+v", p)
	}
}

func TestLockForcesLockedFieldsAndKeepsTheRest(t *testing.T) {
	p := Profile("desk", "claude", "/home/u/culibox")
	p.Runtime = "host"
	p.BoxOnly = false
	p.DefaultCwd = "/elsewhere"
	p.CloneOf = "/repo"
	p.AWS = &config.AWSBinding{}
	p.AWSConnections = []string{"prod"}
	p.GitHub = &config.GitHubBinding{}
	p.Tokens = []string{"t"}
	p.Secrets = []string{"X"}
	p.Env = map[string]string{"K": "v"}
	p.Account = "work"
	p.Options = map[string]any{"model": "opus"}
	p.ContextPaths = []string{"/ctx"}
	p.EgressAllow = []string{"example.com"}

	got := Lock(p, "/home/u/culibox")
	if got.DefaultCwd != "/home/u/culibox" {
		t.Fatalf("cwd not forced: %+v", got)
	}
	if got.Runtime != "host" || got.BoxOnly {
		t.Fatalf("the tier is the user's, Lock must keep it: %+v", got)
	}
	if got.CloneOf != "" || got.AWS != nil || got.GitHub != nil || got.AWSConnections != nil || got.Tokens != nil || got.Secrets != nil {
		t.Fatalf("bindings not cleared: %+v", got)
	}
	if got.Account != "work" || got.Env["K"] != "v" || got.Options["model"] != "opus" || !reflect.DeepEqual(got.ContextPaths, []string{"/ctx"}) ||
		!reflect.DeepEqual(got.EgressAllow, []string{"example.com"}) {
		t.Fatalf("an editable field was changed: %+v", got)
	}
	// Lock does not touch its argument's slices.
	if len(p.AWSConnections) != 1 || p.AWS == nil {
		t.Fatal("Lock mutated its input")
	}
}

func TestLockedFieldsAreTheSpecList(t *testing.T) {
	want := []string{"default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"}
	if !reflect.DeepEqual(LockedFields(), want) {
		t.Fatalf("LockedFields = %v", LockedFields())
	}
}

func TestLockedDiffers(t *testing.T) {
	base := Profile("desk", "claude", "/d")
	if LockedDiffers(base, Lock(base, "/d")) {
		t.Fatal("a locked profile differs from itself")
	}
	edited := base
	edited.Options = map[string]any{"model": "opus"}
	edited.Account = "x"
	edited.EgressOpen = true
	edited.Env = map[string]string{"K": "v"}
	edited.Runtime = "host"
	edited.BoxOnly = false
	if LockedDiffers(edited, Lock(edited, "/d")) {
		t.Fatal("editable fields must not count")
	}
	for name, mut := range map[string]func(*config.AgentConfig){
		"cwd":      func(p *config.AgentConfig) { p.DefaultCwd = "/x" },
		"clone_of": func(p *config.AgentConfig) { p.CloneOf = "/r" },
		"aws":      func(p *config.AgentConfig) { p.AWS = &config.AWSBinding{} },
		"conns":    func(p *config.AgentConfig) { p.AWSConnections = []string{"a"} },
		"github":   func(p *config.AgentConfig) { p.GitHub = &config.GitHubBinding{} },
		"tokens":   func(p *config.AgentConfig) { p.Tokens = []string{"t"} },
		"secrets":  func(p *config.AgentConfig) { p.Secrets = []string{"X"} },
	} {
		p := base
		mut(&p)
		if !LockedDiffers(p, Lock(p, "/d")) {
			t.Errorf("%s change not seen", name)
		}
	}
	// An empty and a nil list are the same.
	p := base
	p.Tokens = []string{}
	p.AWSConnections = []string{}
	p.Secrets = []string{}
	if LockedDiffers(p, Lock(p, "/d")) {
		t.Fatal("empty list counted as a change")
	}
}

func TestIsDefaultInstance(t *testing.T) {
	cases := []struct {
		kind     config.RootKind
		explicit bool
		want     bool
	}{
		{config.RootNew, false, true},
		{config.RootLegacy, false, true},
		{config.RootLinked, false, true},
		{config.RootEnv, false, false},
		{config.RootNew, true, false},
		{config.RootLegacy, true, false},
		{config.RootLinked, true, false},
		{config.RootEnv, true, false},
	}
	for _, c := range cases {
		if got := IsDefaultInstance(c.kind, c.explicit); got != c.want {
			t.Errorf("IsDefaultInstance(%v, %v) = %v", c.kind, c.explicit, got)
		}
	}
}

func TestProfileNameAccessors(t *testing.T) {
	f := newFixture(t, true)
	if f.d.ProfileName() != "" {
		t.Fatal("a new Desk knows no name")
	}
	f.d.SetProfileName("desk-culibox")
	if f.d.ProfileName() != "desk-culibox" {
		t.Fatal("SetProfileName not kept")
	}
	if _, err := os.Stat(filepath.Join(f.data, FileName)); !os.IsNotExist(err) {
		t.Fatalf("SetProfileName wrote desk.json (%v)", err)
	}
}

func TestRecordProfileNameCreatesFileAndKeepsFields(t *testing.T) {
	f := newFixture(t, true)
	f.d.SetProfileName("desk-culibox")
	if err := f.d.RecordProfileName(); err != nil {
		t.Fatal(err)
	}
	rec, exists, err := Load(f.data)
	if err != nil || !exists || rec.ProfileName != "desk-culibox" || rec.Path != "" || rec.ID != "" {
		t.Fatalf("record = %+v exists=%v err=%v", rec, exists, err)
	}
	// A record with no path and id is not Desk: still absent, and Create fills it in.
	if st := f.d.State(); st.Kind != Absent {
		t.Fatalf("state = %+v", st)
	}
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	rec, _, _ = Load(f.data)
	if rec.ProfileName != "desk-culibox" || rec.ID == "" {
		t.Fatalf("after Create = %+v", rec)
	}
	// Other fields survive a later record.
	rec.OneClickProfile = "ops"
	if err := Save(f.data, rec); err != nil {
		t.Fatal(err)
	}
	f.d.SetProfileName("desk-culibox-2")
	if err := f.d.RecordProfileName(); err != nil {
		t.Fatal(err)
	}
	got, _, _ := Load(f.data)
	if got.ProfileName != "desk-culibox-2" || got.OneClickProfile != "ops" || got.ID != rec.ID || got.Path != rec.Path {
		t.Fatalf("record = %+v", got)
	}
}

func TestRecordProfileNameWithNoNameWritesNothing(t *testing.T) {
	f := newFixture(t, true)
	if err := f.d.RecordProfileName(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.data, FileName)); !os.IsNotExist(err) {
		t.Fatalf("desk.json written for no name (%v)", err)
	}
}

func TestRecordProfileNameRefusesADamagedFile(t *testing.T) {
	f := newFixture(t, true)
	p := filepath.Join(f.data, FileName)
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.d.SetProfileName("desk")
	if err := f.d.RecordProfileName(); err == nil {
		t.Fatal("overwrote a damaged desk.json")
	}
	if b, _ := os.ReadFile(p); string(b) != "{not json" {
		t.Fatalf("file changed: %s", b)
	}
}

func TestInsideGuides(t *testing.T) {
	const d = "/home/u/culibox"
	cases := []struct {
		cwd  string
		want bool
	}{
		{"/home/u/culibox/guides", true},
		{"/home/u/culibox/guides/", true},
		{"/home/u/culibox/guides/docs", true},
		{"/home/u/culibox/guides/docs/images/x", true},
		{"/home/u/culibox/./guides", true},
		{"/home/u/culibox/notes/../guides/docs", true},
		{"/home/u/culibox", false},
		{"/home/u/culibox/notes", false},
		{"/home/u/culibox/guides2", false},
		{"/home/u/culibox-guides", false},
		{"/home/u", false},
		{"", false},
		{"guides", false},
	}
	for _, c := range cases {
		if got := InsideGuides(d, c.cwd); got != c.want {
			t.Errorf("InsideGuides(%q, %q) = %v", d, c.cwd, got)
		}
	}
	if InsideGuides("", "/guides") {
		t.Error("no Desk path must mean no guides folder")
	}
}

func TestGuidesWorkspaceError(t *testing.T) {
	err := GuidesWorkspaceError("/h/culibox/guides/docs")
	if !errors.Is(err, ErrGuidesWorkspace) || errors.Is(err, ErrNotReady) || errors.Is(err, ErrGuides) {
		t.Fatalf("err = %v", err)
	}
	want := "/h/culibox/guides/docs is inside Desk's guides folder, which CuliBox replaces; choose another folder."
	if err.Error() != want {
		t.Fatalf("text = %q, want %q", err, want)
	}
}

func TestSetOneClickWritesBeforeTheFolderExistsAndRecordsTheName(t *testing.T) {
	f := newFixture(t, true)
	if got := f.d.OneClick(); got != "" {
		t.Fatalf("default one-click = %q", got)
	}
	f.d.SetProfileName("desk-culibox")
	if err := f.d.SetOneClick("ops"); err != nil {
		t.Fatal(err)
	}
	rec, exists, err := Load(f.data)
	if err != nil || !exists || rec.OneClickProfile != "ops" || rec.ProfileName != "desk-culibox" || rec.Path != "" || rec.ID != "" {
		t.Fatalf("record = %+v exists=%v err=%v", rec, exists, err)
	}
	if st := f.d.State(); st.Kind != Absent {
		t.Fatalf("a one-click write made Desk: %+v", st)
	}
	if got := f.d.OneClick(); got != "ops" {
		t.Fatalf("OneClick = %q", got)
	}
	// It survives a new Desk on the same data dir, and Create keeps it.
	d2 := New(Options{Home: f.home, DataDir: f.data, DefaultInstance: true})
	if got := d2.OneClick(); got != "ops" {
		t.Fatalf("new Desk OneClick = %q", got)
	}
	if _, err := d2.Create(""); err != nil {
		t.Fatal(err)
	}
	if got := d2.OneClick(); got != "ops" {
		t.Fatalf("after Create OneClick = %q", got)
	}
	if err := d2.SetOneClick(""); err != nil || d2.OneClick() != "" {
		t.Fatalf("clearing: %v %q", err, d2.OneClick())
	}
}

func TestSetOneClickRefusesADamagedFile(t *testing.T) {
	f := newFixture(t, true)
	p := filepath.Join(f.data, FileName)
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SetOneClick("ops"); err == nil {
		t.Fatal("overwrote a damaged desk.json")
	}
	if b, _ := os.ReadFile(p); string(b) != "{not json" {
		t.Fatalf("file changed: %s", b)
	}
	if got := f.d.OneClick(); got != "" {
		t.Fatalf("OneClick of a damaged file = %q", got)
	}
}

func TestGuidesVersionMethodFollowsThePath(t *testing.T) {
	f := newFixture(t, true)
	if got := f.d.GuidesVersion(); got != "" {
		t.Fatalf("no Desk: %q", got)
	}
}

// InsideGuides decides by identity when the guides folder exists (a symlinked
// spelling, a new path below it) and, as InGuides, folds case where the OS does
// (pinned with fold=true here so Linux checks the macOS answer).
func TestInsideGuidesByIdentity(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(root, "culibox")
	if err := os.MkdirAll(filepath.Join(dp, "guides", "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "d")
	if err := os.Symlink(dp, alias); err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{filepath.Join(alias, "guides"), filepath.Join(alias, "guides", "docs"), filepath.Join(alias, "guides", "x", "y")} {
		if !InsideGuides(dp, cwd) {
			t.Errorf("InsideGuides(%q) = false through a symlink", cwd)
		}
	}
	if InsideGuides(dp, alias) || InsideGuides(dp, filepath.Join(alias, "notes")) {
		t.Error("Desk's own folder or a sibling of guides is inside guides")
	}
	// No guides folder yet: the lexical answer, case-folded with fold.
	fresh := filepath.Join(root, "other")
	if !InGuides(fresh, filepath.Join(root, "Other", "GUIDES", "docs"), true) {
		t.Error("a case variant is not inside guides with fold")
	}
	if InGuides(fresh, filepath.Join(root, "Other", "GUIDES"), false) {
		t.Error("a case variant is inside guides without fold")
	}
}
