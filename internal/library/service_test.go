package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type svcEnv struct {
	*Service
	st    testStore
	lib   string
	now   *time.Time
	hosts *[]string
	// fakeMu guards hosts and probed: checks may run at once.
	fakeMu *sync.Mutex
	// what the fakes answer
	kind     Kind
	probeErr error
	foundErr error
	skills   map[string]map[string]string // skill name to files
	paths    map[string]string
	follows  Follows
	probed   *[]Address
	// the plugin path: what the market and plugin fakes answer, and the order
	// the fetch fakes were called in (guarded by fakeMu)
	mkt        *MarketResult
	marketErr  error
	plugins    map[string]map[string]string // plugin name to files
	pluginDirs map[string]string            // plugin name to its folder in the repository
	pluginErr  error
	fetches    *[]string
}

const testCommit = "0123456789abcdef0123456789abcdef01234567"

func newSvcEnv(t *testing.T) *svcEnv { return newSvcEnvAudit(t, nil) }

// newSvcEnvAudit is newSvcEnv with the store's audit hook replaced (the rows
// are then not recorded).
func newSvcEnvAudit(t *testing.T, audit AuditFunc) *svcEnv {
	t.Helper()
	st := newTestStore(t)
	if audit != nil {
		s, err := Open(st.data, audit, func() time.Time { return fixedNow })
		if err != nil {
			t.Fatal(err)
		}
		st.Store = s
	}
	now := fixedNow
	e := &svcEnv{st: st, lib: filepath.Join(st.data, DirName), now: &now, hosts: new([]string), probed: new([]Address), fakeMu: new(sync.Mutex),
		kind: KindSkill, follows: Follows{Kind: "tag", Name: "v1.2.0"}, fetches: new([]string)}
	e.Service = NewService(st.Store, Fetcher{TmpRoot: filepath.Join(e.lib, "tmp")}, func(h string) *http.Client {
		e.fakeMu.Lock()
		defer e.fakeMu.Unlock()
		*e.hosts = append(*e.hosts, h)
		return nil
	}, st.data, func() time.Time { return *e.now })
	e.Service.probe = func(_ context.Context, a Address, _ *http.Client) (Kind, error) {
		e.fakeMu.Lock()
		defer e.fakeMu.Unlock()
		*e.probed = append(*e.probed, a)
		return e.kind, e.probeErr
	}
	e.Service.market = func(_ context.Context, a Address) (MarketResult, error) {
		e.fetched("market")
		if e.marketErr != nil {
			return MarketResult{}, e.marketErr
		}
		if e.mkt == nil {
			return MarketResult{}, ErrNotPlugin
		}
		m := *e.mkt
		m.Repo, m.Commit, m.Follows = repoAddress(a), testCommit, e.follows
		return m, nil
	}
	e.Service.plugin = func(_ context.Context, a Address, name string) (Found, error) {
		e.fetched("plugin:" + name)
		if e.pluginErr != nil {
			return Found{}, e.pluginErr
		}
		n := name
		if n == "" {
			if keys := sortedKeys(e.plugins); len(keys) > 0 {
				n = keys[0]
			}
		}
		files, ok := e.plugins[n]
		if !ok {
			return Found{}, noPlugin(name)
		}
		dir := e.makeDir(t, "found-", map[string]map[string]string{n: files})
		return Found{Repo: repoAddress(a), Commit: testCommit, Tag: "v1.2.0", Follows: e.follows, Dir: dir,
			Skills: []FoundSkill{{Name: n, Path: e.pluginDirs[n]}}}, nil
	}
	e.Service.skills = func(_ context.Context, a Address) (Found, error) {
		e.fetched("skills")
		if e.foundErr != nil {
			return Found{}, e.foundErr
		}
		dir := e.makeDir(t, "found-", e.skills)
		f := Found{Repo: repoAddress(a), Commit: testCommit, Tag: "v1.2.0", Follows: e.follows, Dir: dir}
		for _, n := range sortedKeys(e.skills) {
			f.Skills = append(f.Skills, FoundSkill{Name: n, Path: e.paths[n]})
		}
		return f, nil
	}
	return e
}

// fetched records a call of one of the fetch fakes.
func (e *svcEnv) fetched(what string) {
	e.fakeMu.Lock()
	defer e.fakeMu.Unlock()
	*e.fetches = append(*e.fetches, what)
}

func (e *svcEnv) fetchLog() []string {
	e.fakeMu.Lock()
	defer e.fakeMu.Unlock()
	return slices.Clone(*e.fetches)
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
	os.Remove(pre) // Add moved beta out; the empty folder is the test's

	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
	// The fetch's folder was moved to staging and the earlier one into the
	// store, so nothing is left in tmp.
	if got := e.tmpNames(t); len(got) != 0 {
		t.Errorf("tmp still holds %v", got)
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
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r/tree/main/skills"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Where != "github.com/o/r · skills · 0123456" {
		t.Errorf("where = %q", res.Where)
	}
	res, err = e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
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
			_, err := e.Check(ctx, CheckRequest{Address: c.address})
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
	_, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
	_, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
		res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
	if _, err := e.Add(context.Background(), ids[0], AddPick{Skills: []string{"x"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the dropped check: err = %v", err)
	}
	if _, err := e.Add(context.Background(), ids[8], AddPick{Skills: []string{"x"}}, "u"); err != nil {
		t.Errorf("the newest check: %v", err)
	}
}

func TestServiceAddSkillsTicked(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{"alpha": "skills/alpha", "gamma": "skills/gamma"}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	*e.now = fixedNow.Add(5 * time.Minute)
	added, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"gamma", "alpha", "gamma"}}, "browser:me")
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
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"beta"}}, "u"); !errors.Is(err, ErrCheckExpired) {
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
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
		_, err := e.Add(context.Background(), res.Check, c.pick, "u")
		r := refusalOf(t, err)
		if r.Code != c.code || (c.inText != "" && r.Text != c.inText) {
			t.Errorf("%s: refusal = %+v", c.name, r)
		}
	}
	if _, ok := e.st.Get(KindSkill, "alpha"); ok {
		t.Error("alpha was added next to a refused pick")
	}
	// The check is still usable.
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"alpha"}}, "u"); err != nil {
		t.Errorf("after refusals: %v", err)
	}
}

func TestServiceAddRefusesStagedFilesThatChanged(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.lib, "staging", res.Check, "gamma", "SKILL.md"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"gamma"}}, "u"); !errors.Is(err, ErrCheckExpired) {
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
	if _, err := e.Add(context.Background(), "00000000000000000000000000000000", AddPick{Skills: []string{"alpha"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("unknown id: %v", err)
	}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	*e.now = fixedNow.Add(15*time.Minute + time.Second)
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"alpha"}}, "u"); !errors.Is(err, ErrCheckExpired) {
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
	res, _ = e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	*e.now = fixedNow.Add(15 * time.Minute)
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"alpha"}}, "u"); err != nil {
		t.Errorf("at 15 minutes: %v", err)
	}
}

func TestServiceAddMCP(t *testing.T) {
	e := newSvcEnv(t)
	e.kind = KindMCP
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	added, err := e.Add(context.Background(), res.Check, AddPick{Name: "docs-kb"}, "browser:me")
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
	if _, err := e.Add(context.Background(), res.Check, AddPick{Name: "other"}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the check outlived its add: %v", err)
	}
}

func TestServiceAddReservedName(t *testing.T) {
	e := newSvcEnv(t)
	e.kind = KindMCP
	e.st.SetImageServers(func() []string { return []string{"imageserver"} })
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	reserved := e.st.Reserved()
	if len(reserved) == 0 {
		t.Fatal("no reserved names")
	}
	for _, name := range []string{reserved[0], "imageserver"} {
		_, err := e.Add(context.Background(), res.Check, AddPick{Name: name}, "u")
		r := refusalOf(t, err)
		if r.Code != "name_reserved" || r.Text != name+" is a name CuliBox uses. Choose another." {
			t.Errorf("%s: refusal = %+v", name, r)
		}
	}
	// A name that is not valid, and one that is taken.
	for _, name := range []string{"", "Docs", "-x", strings.Repeat("a", 64)} {
		if r := refusalOf(t, func() error { _, err := e.Add(context.Background(), res.Check, AddPick{Name: name}, "u"); return err }()); r.Code != "bad_name" {
			t.Errorf("name %q: refusal = %+v", name, r)
		}
	}
	if _, err := e.Add(context.Background(), res.Check, AddPick{Name: "taken-one"}, "u"); err != nil {
		t.Fatal(err)
	}
	res2, _ := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
	_, err = e.Add(context.Background(), res2.Check, AddPick{Name: "taken-one"}, "u")
	if r := refusalOf(t, err); r.Code != "name_taken" || r.Text != "The library already has an entry named taken-one." {
		t.Errorf("refusal = %+v", r)
	}
	// Nothing refused used up the check.
	if _, err := e.Add(context.Background(), res2.Check, AddPick{Name: "fresh"}, "u"); err != nil {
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
	res, _ := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
	_, err := e.Add(context.Background(), res.Check, AddPick{Name: "one-more"}, "u")
	if r := refusalOf(t, err); r.Code != "too_many" || r.Text != "The library can keep at most 64 added MCP servers. Remove some and try again." {
		t.Errorf("refusal = %+v", r)
	}
}

// addSkillsToStore puts n skills named s00, s01, ... into the store.
func (e *svcEnv) addSkillsToStore(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("s%02d", i)
		dir := e.makeDir(t, "pre-", map[string]map[string]string{name: {"SKILL.md": "x\n"}})
		inv, err := BuildInventory(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		en := skillEntry(name, 'c')
		en.Version.Inventory = &inv
		if err := e.st.Add(en, filepath.Join(dir, name), "u"); err != nil {
			t.Fatal(i, err)
		}
		os.RemoveAll(dir)
	}
}

func (e *svcEnv) skillCount() int {
	n := 0
	for _, en := range e.st.List() {
		if en.Kind == KindSkill && en.Origin == OriginAdded {
			n++
		}
	}
	return n
}

// An add that would pass the limit is refused before the first pick is added:
// without the service's own count, the store would take the first and refuse
// the second, leaving half an add.
func TestServiceAddSkillsLimitIsCheckedBeforeAnyPick(t *testing.T) {
	for _, c := range []struct{ have, pick int }{{62, 3}, {63, 2}} {
		e := newSvcEnv(t)
		e.skills = threeSkills()
		e.paths = map[string]string{}
		e.addSkillsToStore(t, c.have)
		res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
		if err != nil {
			t.Fatal(err)
		}
		picks := []string{"alpha", "beta", "gamma"}[:c.pick]
		_, err = e.Add(context.Background(), res.Check, AddPick{Skills: picks}, "u")
		r := refusalOf(t, err)
		if r.Code != "too_many" || r.Text != "The library can keep at most 64 added skills. Remove some and try again." {
			t.Errorf("%d+%d: refusal = %+v", c.have, c.pick, r)
		}
		if n := e.skillCount(); n != c.have {
			t.Errorf("%d+%d: the store holds %d skills after the refusal, want %d (nothing added)", c.have, c.pick, n, c.have)
		}
		// The check is usable: what fits can still be added.
		if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: picks[:64-c.have]}, "u"); err != nil {
			t.Errorf("%d+%d: the fitting picks: %v", c.have, c.pick, err)
		}
		if n := e.skillCount(); n != 64 {
			t.Errorf("%d+%d: %d skills, want 64", c.have, c.pick, n)
		}
	}
}

// The second Store.Add fails after the first went through: the entries added
// so far come back with the error, and the check is dropped.
func TestServiceAddPartialReturnsWhatWasAdded(t *testing.T) {
	creates := 0
	boom := errors.New("audit row failed")
	e := newSvcEnvAudit(t, func(action string, _ Entry, _ string) error {
		if action == "created" {
			if creates++; creates == 2 {
				return boom
			}
		}
		return nil
	})
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	added, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"alpha", "beta"}}, "u")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the audit error", err)
	}
	if len(added) != 1 || added[0].Name != "alpha" {
		t.Fatalf("added = %+v, want alpha only", added)
	}
	if _, ok := e.st.Get(KindSkill, "alpha"); !ok {
		t.Error("alpha is not in the store")
	}
	if _, ok := e.st.Get(KindSkill, "beta"); ok {
		t.Error("beta was added")
	}
	if n := e.stagingNames(t); len(n) != 0 {
		t.Errorf("the dropped check keeps its files: %v", n)
	}
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"beta"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the check after a partial add: %v", err)
	}
}

func TestServiceCheckRefusesAnUnreadableHeader(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.skills["beta"] = map[string]string{"SKILL.md": "---\nname: beta\n\"allowed-tools\": Bash\n---\n"}
	e.paths = map[string]string{}
	_, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	r := refusalOf(t, err)
	if r.Code != "unsafe_content" || r.Text != "CuliBox did not add this: its SKILL.md header could not be read." {
		t.Fatalf("refusal = %+v", r)
	}
	if n := e.stagingNames(t); len(n) != 0 {
		t.Errorf("staging = %v: one unreadable skill refuses the whole check", n)
	}
	if n := e.tmpNames(t); len(n) != 0 {
		t.Errorf("tmp = %v", n)
	}
}

// "name" is always in an MCP result (empty when the host gives no usable
// prefill) and never in a skill result.
func TestServiceCheckMCPResultAlwaysCarriesAName(t *testing.T) {
	e := newSvcEnv(t)
	e.kind = KindMCP
	// Every host the address rules let through gives a prefill, so the empty
	// case is built directly.
	res := e.Service.result(Address{}, &check{id: "i", kind: KindMCP, url: "https://x.example.com/mcp", host: "x.example.com"})
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"name":""`) {
		t.Errorf("MCP result JSON = %s", b)
	}
	res, _ = e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
	if b, _ = json.Marshal(res); !strings.Contains(string(b), `"name":"example-kb"`) {
		t.Errorf("MCP result JSON = %s", b)
	}
	e.kind = KindSkill
	e.skills = map[string]map[string]string{"x": {"SKILL.md": "x\n"}}
	e.paths = map[string]string{}
	res, _ = e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	b, _ = json.Marshal(res)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, has := m["name"]; has {
		t.Errorf("skill result JSON = %s", b)
	}
}

// The fetch's folder must be a direct child of the TmpRoot the service was
// given, and that TmpRoot a folder of the library that is not the store's.
func TestServiceCheckRefusesAFolderThatIsNotAFetchFolder(t *testing.T) {
	cases := []struct {
		name    string
		tmpRoot func(lib string) string
		dir     func(lib string) string
	}{
		{"directly in the library", func(lib string) string { return filepath.Join(lib, "tmp") }, func(lib string) string { return filepath.Join(lib, "found-x") }},
		{"nested below tmp", func(lib string) string { return filepath.Join(lib, "tmp") }, func(lib string) string { return filepath.Join(lib, "tmp", "sub", "found-x") }},
		{"beside tmp", func(lib string) string { return filepath.Join(lib, "tmp") }, func(lib string) string { return filepath.Join(lib, "other", "found-x") }},
		{"a staged check", func(lib string) string { return filepath.Join(lib, "tmp") }, func(lib string) string { return filepath.Join(lib, "staging", "found-x") }},
		{"a version folder", func(lib string) string { return filepath.Join(lib, "tmp") }, func(lib string) string { return filepath.Join(lib, "versions", "found-x") }},
		{"TmpRoot is versions", func(lib string) string { return filepath.Join(lib, "versions") }, func(lib string) string { return filepath.Join(lib, "versions", "found-x") }},
		{"TmpRoot is staging", func(lib string) string { return filepath.Join(lib, "staging") }, func(lib string) string { return filepath.Join(lib, "staging", "found-x") }},
		{"TmpRoot is the library", func(lib string) string { return lib }, func(lib string) string { return filepath.Join(lib, "found-x") }},
		{"TmpRoot outside the library", func(string) string { return t.TempDir() }, nil},
		{"TmpRoot unset", func(string) string { return "" }, func(lib string) string { return filepath.Join(lib, "tmp", "found-x") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := newTestStore(t)
			lib := filepath.Join(st.data, DirName)
			tmpRoot := c.tmpRoot(lib)
			dir := filepath.Join(tmpRoot, "found-x")
			if c.dir != nil {
				dir = c.dir(lib)
			}
			if err := os.MkdirAll(filepath.Join(dir, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "x", "SKILL.md"), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			svc := NewService(st.Store, Fetcher{TmpRoot: tmpRoot}, func(string) *http.Client { return nil }, st.data, nil)
			svc.probe = func(context.Context, Address, *http.Client) (Kind, error) { return KindSkill, nil }
			svc.market = func(context.Context, Address) (MarketResult, error) { return MarketResult{}, ErrNotPlugin }
			svc.skills = func(_ context.Context, a Address) (Found, error) {
				return Found{Repo: GitURL(a), Commit: testCommit, Dir: dir, Skills: []FoundSkill{{Name: "x"}}}, nil
			}
			_, err := svc.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
			if r := refusalOf(t, err); r.Code != "not_found" {
				t.Fatalf("refusal = %+v", r)
			}
			if _, err := os.Stat(filepath.Join(dir, "x", "SKILL.md")); err != nil {
				t.Errorf("the folder was touched: %v", err)
			}
			if _, err := os.Stat(filepath.Join(lib, "staging")); err == nil {
				ents, _ := os.ReadDir(filepath.Join(lib, "staging"))
				for _, e := range ents {
					if len(e.Name()) == 32 {
						t.Errorf("staged %s", e.Name())
					}
				}
			}
		})
	}
}

// The store's own folders are refused as a TmpRoot whatever their case: on a
// case-insensitive volume "Versions" is "versions".
func TestServiceRelInLibraryBlockedNamesIgnoreCase(t *testing.T) {
	st := newTestStore(t)
	lib := filepath.Join(st.data, DirName)
	for _, top := range []string{"versions", "Versions", "VERSIONS", "staging", "Staging", "STAGING", "library.json", "Library.JSON"} {
		svc := NewService(st.Store, Fetcher{TmpRoot: filepath.Join(lib, top)}, nil, st.data, nil)
		if rel, ok := svc.relInLibrary(filepath.Join(lib, top, "found-x")); ok {
			t.Errorf("TmpRoot %s accepted: %s", top, rel)
		}
	}
	svc := NewService(st.Store, Fetcher{TmpRoot: filepath.Join(lib, "tmp")}, nil, st.data, nil)
	if rel, ok := svc.relInLibrary(filepath.Join(lib, "tmp", "found-x")); !ok || rel != "tmp/found-x" {
		t.Errorf("the normal TmpRoot: %q, %v", rel, ok)
	}
}

// A relative data dir and TmpRoot work the same: both are made absolute once.
func TestServiceRelativePaths(t *testing.T) {
	st := newTestStore(t)
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, st.data)
	if err != nil {
		t.Skip("no relative path to the test folder")
	}
	svc := NewService(st.Store, Fetcher{TmpRoot: filepath.Join(rel, DirName, "tmp")}, func(string) *http.Client { return nil }, rel, nil)
	e := &svcEnv{Service: svc, st: st, lib: filepath.Join(st.data, DirName), skills: map[string]map[string]string{"x": {"SKILL.md": "x\n"}}, paths: map[string]string{}}
	svc.probe = func(context.Context, Address, *http.Client) (Kind, error) { return KindSkill, nil }
	svc.market = func(context.Context, Address) (MarketResult, error) { return MarketResult{}, ErrNotPlugin }
	svc.skills = func(_ context.Context, a Address) (Found, error) {
		return Found{Repo: GitURL(a), Commit: testCommit, Dir: e.makeDir(t, "found-", e.skills), Skills: []FoundSkill{{Name: "x"}}}, nil
	}
	if _, err := svc.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"}); err != nil {
		t.Fatal(err)
	}
}

func TestServiceStagedFileRefusesEscape(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
	for _, rel := range []string{
		"../x", "alpha/../../x", "alpha/../beta/SKILL.md", "/etc/passwd", "/alpha/SKILL.md", "alpha//SKILL.md", "alpha/./SKILL.md",
		"alpha/..", "..", "", "alpha\\SKILL.md", "alpha/SKILL.md\x00",
		"beta/evil", "beta/evildir/secret.txt", "beta/inside", "alpha/gammalink/SKILL.md",
		"alpha", "alpha/docs", // folders are not files
	} {
		b, err := e.StagedFile(context.Background(), res.Check, rel)
		if err == nil {
			t.Errorf("StagedFile(%q) returned %q", rel, b)
		} else if !errors.Is(err, ErrBadPath) {
			t.Errorf("StagedFile(%q) = %v, want ErrBadPath", rel, err)
		}
	}
	if _, err := e.StagedFile(context.Background(), res.Check, "nope/SKILL.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a skill that is not in the check: %v", err)
	}
	if _, err := e.StagedFile(context.Background(), res.Check, "alpha/missing.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := e.StagedFile(context.Background(), "ffffffffffffffffffffffffffffffff", "alpha/SKILL.md"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("an unknown check: %v", err)
	}
	b, err := e.StagedFile(context.Background(), res.Check, "alpha/docs/more.md")
	if err != nil || string(b) != "a\nb\n" {
		t.Errorf("a normal file: %q, %v", b, err)
	}
}

// A FIFO planted in a staged folder is refused without being opened (an open
// would block).
func TestServiceStagedFileRefusesASpecialFile(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(e.lib, "staging", res.Check, "beta", "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.StagedFile(context.Background(), res.Check, "beta/pipe"); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrBadPath) {
			t.Errorf("a FIFO: %v, want ErrBadPath", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StagedFile blocked on a FIFO")
	}
}

func TestServiceStagedFileLimits(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = map[string]map[string]string{"big": {"SKILL.md": "x\n", "at": strings.Repeat("a", MaxViewBytes), "over": strings.Repeat("a", MaxViewBytes+1)}}
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := e.StagedFile(context.Background(), res.Check, "big/at"); err != nil || len(b) != MaxViewBytes {
		t.Errorf("a file of exactly 256 KiB: %d bytes, %v", len(b), err)
	}
	if _, err := e.StagedFile(context.Background(), res.Check, "big/over"); !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("a file over 256 KiB: %v", err)
	}
	*e.now = fixedNow.Add(20 * time.Minute)
	if _, err := e.StagedFile(context.Background(), res.Check, "big/at"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("an expired check: %v", err)
	}
}

func TestServiceFile(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, _ := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{"alpha"}}, "u"); err != nil {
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
	old, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	*e.now = fixedNow.Add(10 * time.Minute)
	young, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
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
	if _, err := e.Add(context.Background(), old.Check, AddPick{Skills: []string{"x"}}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the swept check: %v", err)
	}
	*e.now = fixedNow.Add(40 * time.Minute)
	e.Sweep()
	if got := e.stagingNames(t); len(got) != 0 {
		t.Errorf("staging = %v, want empty", got)
	}
}

// A host without git: the fetch answers ErrFetchOff, Check passes it through
// (not the "no repository answered" refusal), nothing is staged, and an MCP
// check is not affected.
func TestCheckWithTheFetchOff(t *testing.T) {
	e := newSvcEnv(t)
	e.Service.skills = Fetcher{TmpRoot: filepath.Join(e.lib, "tmp")}.Skills // Git is nil
	_, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	var ref *Refusal
	if !errors.Is(err, ErrFetchOff) || errors.As(err, &ref) {
		t.Fatalf("Check = %v, want ErrFetchOff and no refusal", err)
	}
	if _, err := (Fetcher{Git: nil}).Skills(context.Background(), Address{Host: "github.com"}); !errors.Is(err, ErrFetchOff) {
		t.Errorf("no git: %v", err)
	}
	if got := e.stagingNames(t); len(got) != 0 {
		t.Errorf("a check with the fetch off staged %v", got)
	}
	e.kind = KindMCP
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
	if err != nil || res.Kind != KindMCP {
		t.Fatalf("MCP check = %+v, %v", res, err)
	}
}

// closeCounter is a transport that counts CloseIdleConnections.
type closeCounter struct{ closed int }

func (c *closeCounter) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("not used")
}
func (c *closeCounter) CloseIdleConnections() { c.closed++ }

// Each check builds its own probe client, and its keep-alive connections end
// with the probe, whether it answered or failed.
func TestCheckClosesTheProbeClientsIdleConnections(t *testing.T) {
	e := newSvcEnv(t)
	tr := &closeCounter{}
	e.Service.client = func(string) *http.Client { return &http.Client{Transport: tr} }
	e.kind = KindMCP
	if _, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"}); err != nil {
		t.Fatal(err)
	}
	if tr.closed != 1 {
		t.Errorf("after an answered probe: CloseIdleConnections called %d times, want 1", tr.closed)
	}
	e.probeErr = errors.New("unreachable")
	if _, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"}); err == nil {
		t.Fatal("a failed probe was accepted")
	}
	if tr.closed != 2 {
		t.Errorf("after a failed probe: %d calls, want 2", tr.closed)
	}
}

// slowProbe makes e's probe wait until release is closed, telling started
// each time a check is inside it.
func slowProbe(e *svcEnv) (started chan struct{}, release chan struct{}) {
	started, release = make(chan struct{}, 16), make(chan struct{})
	e.Service.probe = func(ctx context.Context, _ Address, _ *http.Client) (Kind, error) {
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return KindMCP, nil
	}
	return started, release
}

// At most maxChecksInFlight checks run at once: the next is refused at once
// with the busy words, and one that starts after a check ended goes through.
func TestServiceCheckBusyPastTwoInFlight(t *testing.T) {
	e := newSvcEnv(t)
	started, release := slowProbe(e)
	type out struct {
		res CheckResult
		err error
	}
	done := make(chan out, 2)
	for i := 0; i < maxChecksInFlight; i++ {
		go func() {
			res, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"})
			done <- out{res, err}
		}()
	}
	for i := 0; i < maxChecksInFlight; i++ {
		<-started
	}
	_, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"})
	r := refusalOf(t, err)
	const want = "CuliBox is already checking other addresses. Try again in a minute."
	if r.Code != "busy" || r.Text != want || BusyText != want {
		t.Fatalf("third check = %q %q (BusyText %q), want busy with %q", r.Code, r.Text, BusyText, want)
	}
	select {
	case <-started:
		t.Fatal("the refused check reached the probe")
	default:
	}
	close(release)
	for i := 0; i < maxChecksInFlight; i++ {
		if o := <-done; o.err != nil {
			t.Fatalf("a check in flight = %v", o.err)
		}
	}
	// The slots are free again.
	if _, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"}); err != nil {
		t.Fatalf("a check after the others ended = %v", err)
	}
}

// A check refused for its address, for busy, or ended by a failed probe or a
// cancelled ctx holds no slot afterwards.
func TestServiceCheckSlotIsFreedOnEveryPath(t *testing.T) {
	e := newSvcEnv(t)
	e.probeErr = errNotFound()
	for i := 0; i < 3*maxChecksInFlight; i++ {
		if _, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"}); refusalOf(t, err).Code != "not_found" {
			t.Fatalf("check %d = %v, want not_found (a slot was not freed)", i, err)
		}
		// A malformed address is refused for itself, before any slot.
		if _, err := e.Check(context.Background(), CheckRequest{Address: "http://mcp.example.com/mcp"}); refusalOf(t, err).Code != "reach" {
			t.Fatalf("check %d with a bad address = %v", i, err)
		}
	}
	// Busy checks take no slot: with both slots held, refusing many leaves
	// the two holders able to finish and a later check able to run.
	started, release := slowProbe(e)
	done := make(chan error, 2)
	for i := 0; i < maxChecksInFlight; i++ {
		go func() {
			_, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"})
			done <- err
		}()
	}
	for i := 0; i < maxChecksInFlight; i++ {
		<-started
	}
	for i := 0; i < 5; i++ {
		if _, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"}); refusalOf(t, err).Code != "busy" {
			t.Fatalf("refusal %d = %v, want busy", i, err)
		}
	}
	// A malformed address is still its own refusal while the service is busy.
	if _, err := e.Check(context.Background(), CheckRequest{Address: "http://mcp.example.com/mcp"}); refusalOf(t, err).Code != "reach" {
		t.Fatalf("a bad address while busy = %v, want reach", err)
	}
	close(release)
	for i := 0; i < maxChecksInFlight; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"}); err != nil {
		t.Fatalf("a check after the busy ones = %v", err)
	}
	// A cancelled check frees its slot too.
	ctx, cancel := context.WithCancel(context.Background())
	started2, _ := slowProbe(e)
	cancelled := make(chan error, maxChecksInFlight)
	for i := 0; i < maxChecksInFlight; i++ {
		go func() {
			_, err := e.Check(ctx, CheckRequest{Address: "https://mcp.example.com/mcp"})
			cancelled <- err
		}()
	}
	for i := 0; i < maxChecksInFlight; i++ {
		<-started2
	}
	cancel()
	// Both cancelled checks end before anything else goes on.
	for i := 0; i < maxChecksInFlight; i++ {
		if err := <-cancelled; !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled check = %v, want context.Canceled", err)
		}
	}
	e.Service.probe = func(context.Context, Address, *http.Client) (Kind, error) { return KindMCP, nil }
	// The slots were freed before the checks returned.
	if _, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example.com/mcp"}); err != nil {
		t.Fatalf("a slot was not freed after the checks were cancelled: %v", err)
	}
}
