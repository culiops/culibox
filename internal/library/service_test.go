package library

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type svcEnv struct {
	*Service
	st    testStore
	lib   string
	now   *time.Time
	hosts *[]string
	// what the fakes answer
	kind     Kind
	probeErr error
	foundErr error
	skills   map[string]map[string]string // skill name to files
	paths    map[string]string
	follows  Follows
	probed   *[]Address
}

const testCommit = "0123456789abcdef0123456789abcdef01234567"

func newSvcEnv(t *testing.T) *svcEnv {
	t.Helper()
	st := newTestStore(t)
	now := fixedNow
	e := &svcEnv{st: st, lib: filepath.Join(st.data, DirName), now: &now, hosts: new([]string), probed: new([]Address),
		kind: KindSkill, follows: Follows{Kind: "tag", Name: "v1.2.0"}}
	e.Service = NewService(st.Store, Fetcher{TmpRoot: filepath.Join(e.lib, "tmp")}, func(h string) *http.Client {
		*e.hosts = append(*e.hosts, h)
		return nil
	}, st.data, func() time.Time { return *e.now })
	e.Service.probe = func(_ context.Context, a Address, _ *http.Client) (Kind, error) {
		*e.probed = append(*e.probed, a)
		return e.kind, e.probeErr
	}
	e.Service.skills = func(_ context.Context, a Address) (Found, error) {
		if e.foundErr != nil {
			return Found{}, e.foundErr
		}
		dir := e.makeDir(t, "found-", e.skills)
		f := Found{Repo: GitURL(a), Commit: testCommit, Tag: "v1.2.0", Follows: e.follows, Dir: dir}
		for _, n := range sortedKeys(e.skills) {
			f.Skills = append(f.Skills, FoundSkill{Name: n, Path: e.paths[n]})
		}
		return f, nil
	}
	return e
}

func sortedKeys(m map[string]map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// makeDir makes a folder under <data>/library/tmp holding skills (name to
// files), the way the fetch leaves its result.
func (e *svcEnv) makeDir(t *testing.T, prefix string, skills map[string]map[string]string) string {
	t.Helper()
	tmp := filepath.Join(e.lib, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(tmp, prefix)
	if err != nil {
		t.Fatal(err)
	}
	for n, files := range skills {
		for p, body := range files {
			full := filepath.Join(dir, n, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func threeSkills() map[string]map[string]string {
	return map[string]map[string]string{
		"alpha": {"SKILL.md": "---\nname: alpha\nmodel: x\n---\nhello\n", "scripts/run.sh": "#!/bin/sh\n", "docs/more.md": "a\nb\n"},
		"beta":  {"SKILL.md": "---\nname: beta\n---\nbeta\n"},
		"gamma": {"SKILL.md": "gamma\n"},
	}
}

func (e *svcEnv) stagingNames(t *testing.T) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(e.lib, "staging"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range ents {
		out = append(out, x.Name())
	}
	return out
}

func (e *svcEnv) tmpNames(t *testing.T) []string {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Join(e.lib, "tmp"))
	var out []string
	for _, x := range ents {
		out = append(out, x.Name())
	}
	return out
}

func refusalOf(t *testing.T, err error) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("error %v (%T) is not a *Refusal", err, err)
	}
	return r
}

func TestServiceCheckSkill(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{"alpha": "skills/alpha", "beta": "skills/beta", "gamma": "skills/gamma"}
	// "beta" is in the library already.
	pre := e.makeDir(t, "pre-", map[string]map[string]string{"beta": {"SKILL.md": "old\n"}})
	inv, err := BuildInventory(filepath.Join(pre, "beta"))
	if err != nil {
		t.Fatal(err)
	}
	be := skillEntry("beta", 'b')
	be.Version.Inventory = &inv
	if err := e.st.Add(be, filepath.Join(pre, "beta"), "tester"); err != nil {
		t.Fatal(err)
	}

	res, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*e.hosts, []string{"github.com"}) || len(*e.probed) != 1 || (*e.probed)[0].Host != "github.com" {
		t.Errorf("probe client built for %v, probed %v", *e.hosts, *e.probed)
	}
	if len(res.Check) != 32 || strings.Trim(res.Check, "0123456789abcdef") != "" {
		t.Errorf("check id %q is not 16 bytes of hex", res.Check)
	}
	if res.Kind != KindSkill || res.Commit != testCommit || res.Tag != "v1.2.0" ||
		res.Follows == nil || *res.Follows != (Follows{Kind: "tag", Name: "v1.2.0"}) {
		t.Errorf("result = %+v", res)
	}
	if res.Where != "github.com/o/r · 0123456" {
		t.Errorf("where = %q", res.Where)
	}
	if len(res.Skills) != 3 {
		t.Fatalf("skills = %+v", res.Skills)
	}
	a := res.Skills[0]
	want := CheckSkill{Name: "alpha", Path: "skills/alpha", Files: 3, Lines: 7,
		Instructions: []string{"SKILL.md", "docs/more.md"}, Scripts: []string{"scripts/run.sh"}, Extra: []string{"model"}}
	if !reflect.DeepEqual(a, want) {
		t.Errorf("alpha = %+v\nwant   %+v", a, want)
	}
	if !res.Skills[1].Taken || res.Skills[0].Taken || res.Skills[2].Taken {
		t.Errorf("taken flags: %v %v %v, want only beta", res.Skills[0].Taken, res.Skills[1].Taken, res.Skills[2].Taken)
	}
	// Staged under staging/<id>/<name>; the fetch's folder is moved, not copied.
	if got := e.stagingNames(t); !reflect.DeepEqual(got, []string{res.Check}) {
		t.Fatalf("staging = %v", got)
	}
	if _, err := os.Stat(filepath.Join(e.lib, "staging", res.Check, "alpha", "scripts", "run.sh")); err != nil {
		t.Error(err)
	}
	if got := e.tmpNames(t); len(got) != 1 || !strings.HasPrefix(got[0], "pre-") {
		// pre- was moved into the store by Add; only nothing of found- may stay.
		for _, n := range got {
			if strings.HasPrefix(n, "found-") {
				t.Errorf("the fetch's folder %s is still in tmp", n)
			}
		}
	}
	// The JSON shape of the API contract: slices are arrays, never null.
	b, _ := json.Marshal(res.Skills[2])
	if !strings.Contains(string(b), `"scripts":[]`) || !strings.Contains(string(b), `"extra":[]`) {
		t.Errorf("gamma JSON = %s", b)
	}
	if res.URL != "" || res.Name != "" {
		t.Errorf("a skill result carries mcp fields: %+v", res)
	}
}

func TestServiceCheckSkillWhereUsesBrowseFolder(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = map[string]map[string]string{"x": {"SKILL.md": "x\n"}}
	e.paths = map[string]string{"x": "skills/x"}
	res, err := e.Check(context.Background(), "https://github.com/o/r/tree/main/skills")
	if err != nil {
		t.Fatal(err)
	}
	if res.Where != "github.com/o/r · skills · 0123456" {
		t.Errorf("where = %q", res.Where)
	}
	res, err = e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if res.Where != "github.com/o/r · skills/x · 0123456" {
		t.Errorf("where = %q", res.Where)
	}
}

func TestServiceCheckMCPPrefillsName(t *testing.T) {
	cases := map[string]string{
		"mcp.example-kb.com":                      "example-kb",
		"api.example.com":                         "example",
		"www.docs.io":                             "docs",
		"example.com":                             "example",
		"docs.example.com":                        "docs",
		"MCP.Example.COM":                         "example",
		"mcp.a_b.com":                             "a_b",
		"mcp.xn--bcher-kva.example":               "xn--bcher-kva",
		"mcp." + strings.Repeat("a", 70) + ".com": strings.Repeat("a", 63),
		"mcp.com":                                 "com",
	}
	for host, want := range cases {
		if got := MCPNameFromHost(host); got != want {
			t.Errorf("MCPNameFromHost(%q) = %q, want %q", host, got, want)
		}
	}
	if got := MCPNameFromHost("mcp.exa$mple.com"); got != "exa-mple" {
		t.Errorf("a character outside the set: %q", got)
	}
	if got := MCPNameFromHost("-x.com"); got != "" {
		t.Errorf("an invalid result must be empty, got %q", got)
	}

	e := newSvcEnv(t)
	e.kind = KindMCP
	res, err := e.Check(context.Background(), "https://mcp.example-kb.com/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindMCP || res.Name != "example-kb" || res.Host != "mcp.example-kb.com" || res.URL != "https://mcp.example-kb.com/mcp" || len(res.Skills) != 0 {
		t.Errorf("result = %+v", res)
	}
	if got := e.stagingNames(t); len(got) != 0 {
		t.Errorf("an MCP check staged %v", got)
	}
}

func TestServiceCheckRefusals(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	rawGit := errors.New("fatal: unable to access 'https://x/': stderr secret-token-123")
	cases := []struct {
		name     string
		address  string
		ctx      context.Context
		probeErr error
		foundErr error
		wantCode string
		wantErr  error
	}{
		{name: "address rules, probe never asked", address: "http://github.com/o/r", wantCode: "reach"},
		{name: "refusal from the probe", address: "https://github.com/o/r", probeErr: errPrivateRepo(), wantCode: "private_repo"},
		{name: "raw probe error", address: "https://github.com/o/r", probeErr: rawGit, wantCode: "not_found"},
		{name: "refusal from the fetch", address: "https://github.com/o/r", foundErr: refuseNoSkill(), wantCode: "no_skill"},
		{name: "raw fetch error", address: "https://github.com/o/r", foundErr: rawGit, wantCode: "not_found"},
		{name: "moved ref", address: "https://github.com/o/r", foundErr: errRefMoved, wantCode: "not_found"},
		{name: "fetch's own timeout", address: "https://github.com/o/r", foundErr: context.DeadlineExceeded, wantCode: "not_found"},
		{name: "caller cancelled", address: "https://github.com/o/r", ctx: cancelled, probeErr: context.Canceled, wantErr: context.Canceled},
		{name: "caller cancelled during fetch", address: "https://github.com/o/r", ctx: cancelled, foundErr: rawGit, wantErr: context.Canceled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newSvcEnv(t)
			e.skills = threeSkills()
			e.probeErr, e.foundErr = c.probeErr, c.foundErr
			ctx := c.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			_, err := e.Check(ctx, c.address)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("err = %v, want %v", err, c.wantErr)
				}
			} else {
				r := refusalOf(t, err)
				if r.Code != c.wantCode {
					t.Fatalf("code = %q (%s), want %q", r.Code, r.Text, c.wantCode)
				}
				if strings.Contains(r.Text, "secret-token-123") || strings.Contains(r.Text, "stderr") {
					t.Fatalf("the refusal text leaks the raw error: %q", r.Text)
				}
				if c.wantCode == "not_found" && r.Text != NotFoundText {
					t.Errorf("text = %q, want the probe's not_found text", r.Text)
				}
			}
			if c.name == "address rules, probe never asked" && len(*e.probed) != 0 {
				t.Error("the probe ran for an address the rules refuse")
			}
			if n := e.stagingNames(t); len(n) != 0 {
				t.Errorf("a refused check staged %v", n)
			}
		})
	}
}

func TestServiceCheckUnlistableContentLeavesNothing(t *testing.T) {
	e := newSvcEnv(t)
	e.Service.skills = func(_ context.Context, a Address) (Found, error) {
		dir := e.makeDir(t, "found-", map[string]map[string]string{"x": {"SKILL.md": "x\n"}})
		if err := os.Symlink("/etc/hostname", filepath.Join(dir, "x", "link")); err != nil {
			t.Fatal(err)
		}
		return Found{Repo: GitURL(a), Commit: testCommit, Dir: dir, Skills: []FoundSkill{{Name: "x"}}}, nil
	}
	_, err := e.Check(context.Background(), "https://github.com/o/r")
	if r := refusalOf(t, err); r.Code != "unsafe_content" {
		t.Fatalf("refusal = %+v", r)
	}
	if n := e.stagingNames(t); len(n) != 0 {
		t.Errorf("staging = %v", n)
	}
	if n := e.tmpNames(t); len(n) != 0 {
		t.Errorf("the fetch's folder stays in tmp: %v", n)
	}
}

func TestServiceCheckRefusesAFolderOutsideTheLibrary(t *testing.T) {
	e := newSvcEnv(t)
	outside := t.TempDir()
	e.Service.skills = func(_ context.Context, a Address) (Found, error) {
		return Found{Repo: GitURL(a), Commit: testCommit, Dir: outside, Skills: []FoundSkill{{Name: "x"}}}, nil
	}
	_, err := e.Check(context.Background(), "https://github.com/o/r")
	if r := refusalOf(t, err); r.Code != "not_found" {
		t.Fatalf("refusal = %+v", r)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("a folder outside the library was touched: %v", err)
	}
}

func TestServiceCheckKeepsEightAndDropsTheOldest(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = map[string]map[string]string{"x": {"SKILL.md": "x\n"}}
	e.paths = map[string]string{}
	var ids []string
	for i := 0; i < 9; i++ {
		*e.now = fixedNow.Add(time.Duration(i) * time.Second)
		res, err := e.Check(context.Background(), "https://github.com/o/r")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Check)
	}
	got := e.stagingNames(t)
	slices.Sort(got)
	want := slices.Clone(ids[1:])
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("staging = %v, want the newest eight %v", got, want)
	}
	if _, err := e.Add(ids[0], AddPick{Skills: []string{"x"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the dropped check: err = %v", err)
	}
	if _, err := e.Add(ids[8], AddPick{Skills: []string{"x"}}, "u"); err != nil {
		t.Errorf("the newest check: %v", err)
	}
}

func TestServiceAddSkillsTicked(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{"alpha": "skills/alpha", "gamma": "skills/gamma"}
	res, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	*e.now = fixedNow.Add(5 * time.Minute)
	added, err := e.Add(res.Check, AddPick{Skills: []string{"gamma", "alpha", "gamma"}}, "browser:me")
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || added[0].Name != "gamma" || added[1].Name != "alpha" {
		t.Fatalf("added = %+v", added)
	}
	a, ok := e.st.Get(KindSkill, "alpha")
	if !ok {
		t.Fatal("alpha is not in the store")
	}
	if a.Source.Type != "git" || a.Source.Repo != "https://github.com/o/r" || a.Source.Path != "skills/alpha" ||
		a.Source.Follows == nil || *a.Source.Follows != (Follows{Kind: "tag", Name: "v1.2.0"}) {
		t.Errorf("source = %+v", a.Source)
	}
	if a.Version.Commit != testCommit || a.Version.Tag != "v1.2.0" || a.Origin != OriginAdded || a.Added == nil || a.Added.By != "browser:me" {
		t.Errorf("entry = %+v", a)
	}
	// The stored inventory is the one the check showed.
	var shown Inventory
	for _, s := range res.Skills {
		if s.Name == "alpha" {
			shown.Scripts = s.Scripts
		}
	}
	if a.Version.Inventory == nil || !reflect.DeepEqual(a.Version.Inventory.Scripts, shown.Scripts) || len(a.Version.Inventory.Files) != 3 || a.Version.Inventory.Lines != 7 {
		t.Errorf("inventory = %+v", a.Version.Inventory)
	}
	dir, err := e.st.VersionDir(KindSkill, "alpha", testCommit)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "scripts", "run.sh")); err != nil || string(b) != "#!/bin/sh\n" {
		t.Errorf("stored script: %q, %v", b, err)
	}
	if _, ok := e.st.Get(KindSkill, "beta"); ok {
		t.Error("beta was not ticked and was added")
	}
	if n := e.stagingNames(t); len(n) != 0 {
		t.Errorf("the check's folder stays: %v", n)
	}
	if _, err := e.Add(res.Check, AddPick{Skills: []string{"beta"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("a second add of the check: %v", err)
	}
	var creates []string
	for _, r := range *e.st.rows {
		if r.action == "created" {
			creates = append(creates, r.name+"/"+r.actor)
		}
	}
	if !reflect.DeepEqual(creates, []string{"gamma/browser:me", "alpha/browser:me"}) {
		t.Errorf("audit rows = %v", creates)
	}
}

func TestServiceAddSkillRefusals(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	pre := e.makeDir(t, "pre-", map[string]map[string]string{"beta": {"SKILL.md": "old\n"}})
	inv, _ := BuildInventory(filepath.Join(pre, "beta"))
	be := skillEntry("beta", 'b')
	be.Version.Inventory = &inv
	if err := e.st.Add(be, filepath.Join(pre, "beta"), "t"); err != nil {
		t.Fatal(err)
	}
	res, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		pick   AddPick
		code   string
		inText string
	}{
		{"a taken skill", AddPick{Skills: []string{"alpha", "beta"}}, "name_taken", "The library already has an entry named beta."},
		{"nothing ticked", AddPick{}, "no_skill", ""},
		{"not in the check", AddPick{Skills: []string{"nope"}}, "no_skill", ""},
	}
	for _, c := range cases {
		_, err := e.Add(res.Check, c.pick, "u")
		r := refusalOf(t, err)
		if r.Code != c.code || (c.inText != "" && r.Text != c.inText) {
			t.Errorf("%s: refusal = %+v", c.name, r)
		}
	}
	if _, ok := e.st.Get(KindSkill, "alpha"); ok {
		t.Error("alpha was added next to a refused pick")
	}
	// The check is still usable.
	if _, err := e.Add(res.Check, AddPick{Skills: []string{"alpha"}}, "u"); err != nil {
		t.Errorf("after refusals: %v", err)
	}
}

func TestServiceAddRefusesStagedFilesThatChanged(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.lib, "staging", res.Check, "gamma", "SKILL.md"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Add(res.Check, AddPick{Skills: []string{"gamma"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := e.st.Get(KindSkill, "gamma"); ok {
		t.Error("changed files were added")
	}
}

func TestServiceAddExpired(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	if _, err := e.Add("00000000000000000000000000000000", AddPick{Skills: []string{"alpha"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("unknown id: %v", err)
	}
	res, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	*e.now = fixedNow.Add(15*time.Minute + time.Second)
	if _, err := e.Add(res.Check, AddPick{Skills: []string{"alpha"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("after 15 minutes: %v", err)
	}
	if _, ok := e.st.Get(KindSkill, "alpha"); ok {
		t.Error("an expired check added a skill")
	}
	if n := e.stagingNames(t); len(n) != 0 {
		t.Errorf("an expired check keeps its files: %v", n)
	}
	// Exactly 15 minutes is still live.
	*e.now = fixedNow
	res, _ = e.Check(context.Background(), "https://github.com/o/r")
	*e.now = fixedNow.Add(15 * time.Minute)
	if _, err := e.Add(res.Check, AddPick{Skills: []string{"alpha"}}, "u"); err != nil {
		t.Errorf("at 15 minutes: %v", err)
	}
}

func TestServiceAddMCP(t *testing.T) {
	e := newSvcEnv(t)
	e.kind = KindMCP
	res, err := e.Check(context.Background(), "https://mcp.example-kb.com/mcp")
	if err != nil {
		t.Fatal(err)
	}
	added, err := e.Add(res.Check, AddPick{Name: "docs-kb"}, "browser:me")
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 {
		t.Fatalf("added = %+v", added)
	}
	m := added[0]
	if m.Name != "docs-kb" || m.Kind != KindMCP || m.Source.Type != "url" || m.Source.URL != "https://mcp.example-kb.com/mcp" ||
		!reflect.DeepEqual(m.Needs.Hosts, []string{"mcp.example-kb.com"}) || m.Added == nil || m.Added.By != "browser:me" {
		t.Errorf("entry = %+v", m)
	}
	if _, ok := e.st.Get(KindMCP, "docs-kb"); !ok {
		t.Error("not in the store")
	}
	if _, err := e.Add(res.Check, AddPick{Name: "other"}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the check outlived its add: %v", err)
	}
}

func TestServiceAddReservedName(t *testing.T) {
	e := newSvcEnv(t)
	e.kind = KindMCP
	e.st.SetImageServers(func() []string { return []string{"imageserver"} })
	res, err := e.Check(context.Background(), "https://mcp.example-kb.com/mcp")
	if err != nil {
		t.Fatal(err)
	}
	reserved := e.st.Reserved()
	if len(reserved) == 0 {
		t.Fatal("no reserved names")
	}
	for _, name := range []string{reserved[0], "imageserver"} {
		_, err := e.Add(res.Check, AddPick{Name: name}, "u")
		r := refusalOf(t, err)
		if r.Code != "name_reserved" || r.Text != name+" is a name CuliBox uses. Choose another." {
			t.Errorf("%s: refusal = %+v", name, r)
		}
	}
	// A name that is not valid, and one that is taken.
	for _, name := range []string{"", "Docs", "-x", strings.Repeat("a", 64)} {
		if r := refusalOf(t, func() error { _, err := e.Add(res.Check, AddPick{Name: name}, "u"); return err }()); r.Code != "bad_address" {
			t.Errorf("name %q: refusal = %+v", name, r)
		}
	}
	if _, err := e.Add(res.Check, AddPick{Name: "taken-one"}, "u"); err != nil {
		t.Fatal(err)
	}
	res2, _ := e.Check(context.Background(), "https://mcp.example-kb.com/mcp")
	_, err = e.Add(res2.Check, AddPick{Name: "taken-one"}, "u")
	if r := refusalOf(t, err); r.Code != "name_taken" || r.Text != "The library already has an entry named taken-one." {
		t.Errorf("refusal = %+v", r)
	}
	// Nothing refused used up the check.
	if _, err := e.Add(res2.Check, AddPick{Name: "fresh"}, "u"); err != nil {
		t.Errorf("after refusals: %v", err)
	}
}

func TestServiceAddTooMany(t *testing.T) {
	e := newSvcEnv(t)
	e.kind = KindMCP
	for i := 0; i < MaxPerKind; i++ {
		if err := e.st.Add(mcpEntry("m"+strings.Repeat("x", i%5)+string(rune('a'+i/5))+string(rune('a'+i%5))), "", "u"); err != nil {
			t.Fatal(i, err)
		}
	}
	res, _ := e.Check(context.Background(), "https://mcp.example-kb.com/mcp")
	_, err := e.Add(res.Check, AddPick{Name: "one-more"}, "u")
	if r := refusalOf(t, err); r.Code != "too_many" {
		t.Errorf("refusal = %+v", r)
	}
}

func TestServiceStagedFileRefusesEscape(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(e.lib, "staging", res.Check)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Planted after the check: a file link, a folder link, a link to a file inside the same skill.
	if err := os.Symlink(secret, filepath.Join(staged, "beta", "evil")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(secret), filepath.Join(staged, "beta", "evildir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("SKILL.md", filepath.Join(staged, "beta", "inside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(staged, "gamma"), filepath.Join(staged, "alpha", "gammalink")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.lib, "library.json.bait"), []byte("bait"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"../x", "alpha/../../x", "alpha/../beta/SKILL.md", "/etc/passwd", "/alpha/SKILL.md", "alpha//SKILL.md", "alpha/./SKILL.md",
		"alpha/..", "..", "", "alpha\\SKILL.md", "alpha/SKILL.md\x00",
		"beta/evil", "beta/evildir/secret.txt", "beta/inside", "alpha/gammalink/SKILL.md",
		"alpha", "alpha/docs", // folders are not files
	} {
		b, err := e.StagedFile(res.Check, rel)
		if err == nil {
			t.Errorf("StagedFile(%q) returned %q", rel, b)
		} else if !errors.Is(err, ErrBadPath) {
			t.Errorf("StagedFile(%q) = %v, want ErrBadPath", rel, err)
		}
	}
	if _, err := e.StagedFile(res.Check, "nope/SKILL.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a skill that is not in the check: %v", err)
	}
	if _, err := e.StagedFile(res.Check, "alpha/missing.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := e.StagedFile("ffffffffffffffffffffffffffffffff", "alpha/SKILL.md"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("an unknown check: %v", err)
	}
	b, err := e.StagedFile(res.Check, "alpha/docs/more.md")
	if err != nil || string(b) != "a\nb\n" {
		t.Errorf("a normal file: %q, %v", b, err)
	}
}

func TestServiceStagedFileLimits(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = map[string]map[string]string{"big": {"SKILL.md": "x\n", "at": strings.Repeat("a", MaxViewBytes), "over": strings.Repeat("a", MaxViewBytes+1)}}
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if b, err := e.StagedFile(res.Check, "big/at"); err != nil || len(b) != MaxViewBytes {
		t.Errorf("a file of exactly 256 KiB: %d bytes, %v", len(b), err)
	}
	if _, err := e.StagedFile(res.Check, "big/over"); !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("a file over 256 KiB: %v", err)
	}
	*e.now = fixedNow.Add(20 * time.Minute)
	if _, err := e.StagedFile(res.Check, "big/at"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("an expired check: %v", err)
	}
}

func TestServiceFile(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, _ := e.Check(context.Background(), "https://github.com/o/r")
	if _, err := e.Add(res.Check, AddPick{Skills: []string{"alpha"}}, "u"); err != nil {
		t.Fatal(err)
	}
	b, err := e.File(KindSkill, "alpha", "scripts/run.sh")
	if err != nil || string(b) != "#!/bin/sh\n" {
		t.Fatalf("File = %q, %v", b, err)
	}
	for _, rel := range []string{"../alpha/SKILL.md", "/etc/passwd", "scripts/../SKILL.md", "", "scripts", "alpha/SKILL.md"} {
		if _, err := e.File(KindSkill, "alpha", rel); err == nil {
			t.Errorf("File(%q) succeeded", rel)
		}
	}
	if _, err := e.File(KindSkill, "alpha", "../../library.json"); !errors.Is(err, ErrBadPath) {
		t.Errorf("library.json: %v", err)
	}
	// A link planted in the store's copy is refused.
	dir, _ := e.st.VersionDir(KindSkill, "alpha", testCommit)
	secret := filepath.Join(t.TempDir(), "s")
	os.WriteFile(secret, []byte("x"), 0o600)
	if err := os.Symlink(secret, filepath.Join(dir, "evil")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.File(KindSkill, "alpha", "evil"); !errors.Is(err, ErrBadPath) {
		t.Errorf("planted link: %v", err)
	}
	if _, err := e.File(KindSkill, "missing", "SKILL.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown entry: %v", err)
	}
	if _, err := e.File(KindMCP, "grafana", "SKILL.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an mcp entry: %v", err)
	}
	if _, err := e.File(KindSkill, "../alpha", "SKILL.md"); err == nil {
		t.Error("a name with .. was accepted")
	}
}

func TestServiceSweep(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = map[string]map[string]string{"x": {"SKILL.md": "x\n"}}
	e.paths = map[string]string{}
	old, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	*e.now = fixedNow.Add(10 * time.Minute)
	young, err := e.Check(context.Background(), "https://github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	// Folders no live check owns: one old, one young (by modification time).
	orphanOld := filepath.Join(e.lib, "staging", "orphan-old")
	orphanYoung := filepath.Join(e.lib, "staging", "orphan-young")
	for _, d := range []string{orphanOld, orphanYoung} {
		if err := os.MkdirAll(filepath.Join(d, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(orphanOld, *e.now, (*e.now).Add(-16*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(orphanYoung, *e.now, (*e.now).Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	*e.now = fixedNow.Add(16 * time.Minute)
	e.Sweep()
	got := e.stagingNames(t)
	slices.Sort(got)
	want := []string{"orphan-young", young.Check}
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("staging after the sweep = %v, want %v (the 16-minute check and the old orphan gone)", got, want)
	}
	if _, err := e.Add(old.Check, AddPick{Skills: []string{"x"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the swept check: %v", err)
	}
	*e.now = fixedNow.Add(40 * time.Minute)
	e.Sweep()
	if got := e.stagingNames(t); len(got) != 0 {
		t.Errorf("staging = %v, want empty", got)
	}
}
