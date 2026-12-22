package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/bundle"
)

// hostSvc is a Service over a throwaway data folder with a fake home beside
// it: what GET /api/library/host lists and POST .../host/check copies.
type hostSvc struct {
	*svcEnv
	h *hostEnv
	// clock is the store's clock (the copy date of an add).
	clock *time.Time
	// rows is every audit row: action, entry (as the audit hook saw it).
	rows *[]auditSeen
}

type auditSeen struct {
	action string
	e      Entry
}

func newHostSvc(t *testing.T) *hostSvc {
	t.Helper()
	h := newHostEnv(t)
	clock := fixedNow
	rows := new([]auditSeen)
	e := newSvcEnvAudit(t, func(action string, en Entry, _ string) error {
		*rows = append(*rows, auditSeen{action, en})
		return nil
	})
	st, err := Open(e.st.data, func(action string, en Entry, _ string) error {
		*rows = append(*rows, auditSeen{action, en})
		return nil
	}, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	e.st.Store, e.Service.st = st, st
	e.Service.SetHost(h.m.HostSetup)
	return &hostSvc{svcEnv: e, h: h, clock: &clock, rows: rows}
}

func (g *hostSvc) skill(t *testing.T, folder, body string, extra map[string]string) {
	t.Helper()
	g.h.write(t, ".claude/skills/"+folder+"/SKILL.md", body)
	for rel, b := range extra {
		g.h.write(t, ".claude/skills/"+folder+"/"+rel, b)
	}
}

func (g *hostSvc) plugin(t *testing.T, name string, files map[string]string) {
	t.Helper()
	for rel, b := range files {
		g.h.write(t, ".claude/plugins/cache/mk/"+name+"/1.0/"+rel, b)
	}
}

func hostSkillBody(name string) string {
	return "---\nname: " + name + "\ndescription: d\n---\nbody\n"
}

func rowByName[R any](t *testing.T, rows []R, name string, get func(R) string) R {
	t.Helper()
	for _, r := range rows {
		if get(r) == name {
			return r
		}
	}
	t.Fatalf("no row %q in %+v", name, rows)
	var zero R
	return zero
}

func TestHostListShape(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "plain", hostSkillBody("plain"), nil)
	g.skill(t, "zeta", "---\ndescription: no name\n---\nx\n", nil) // folder name is the name
	g.skill(t, "alpha", hostSkillBody("renamed-alpha"), nil)       // header name wins
	g.skill(t, "badname", hostSkillBody("Bad Name!"), nil)
	g.skill(t, "taken1", hostSkillBody("taken1"), nil)
	g.skill(t, "twin-a", hostSkillBody("twin"), nil)
	g.skill(t, "twin-b", hostSkillBody("twin"), nil)
	g.h.write(t, ".aws/creds-dir/SKILL.md", hostSkillBody("aws"))
	g.h.link(t, ".claude/skills/awslink", filepath.Join(g.h.home, ".aws", "creds-dir"))
	// A skill already in the Library is taken, by the name 1a gives it.
	g.storeSkill(t, "taken1")

	g.h.write(t, ".claude.json", `{"mcpServers":{
		"web":    {"type":"http","url":"https://mcp.example.com/mcp"},
		"dup":    {"url":"https://same-url.example.com/mcp"},
		"named":  {"url":"https://other-url.example.com/mcp"},
		"local":  {"command":"npx","args":["-y","pkg"]},
		"hdr":    {"type":"http","url":"https://h.example.com/","headers":{"X-Team":"blue-team-value"}},
		"hvar":   {"url":"https://hv.example.com/","headers":{"X-A":"${SOMETHING}"}},
		"sse":    {"type":"sse","url":"https://s.example.com/sse"},
		"envy":   {"url":"https://e.example.com/","env":{"K":"env-value-here"}},
		"userinfo": {"url":"https://`+"u:"+"pw"+`@c.example.com/mcp"},
		"query":  {"url":"https://q.example.com/mcp?access_`+"tok"+`en=`+strings.Repeat("a1B2", 8)+`"}
	}}`)
	if err := g.st.Add(mcpEntry("named"), "", "tester"); err != nil {
		t.Fatal(err)
	}
	dup := mcpEntry("elsewhere")
	dup.Source.URL = "https://same-url.example.com/mcp"
	if err := g.st.Add(dup, "", "tester"); err != nil {
		t.Fatal(err)
	}

	g.h.plugins(t, installed(map[string]string{
		"hooky@mk":  "/x/plugins/cache/mk/hooky/1.0",
		"quiet@mk":  "/x/plugins/cache/mk/quiet/1.0",
		"broken@mk": "/x/plugins/cache/mk/broken/1.0",
		"gone@mk":   "/opt/elsewhere/gone",
		"mine@mk":   "/x/plugins/cache/mk/mine/1.0",
		"quiet@zz":  "/x/plugins/cache/zz/quiet/1.0",
	}), knownClean)
	g.h.write(t, ".claude/plugins/cache/zz/quiet/1.0/.claude-plugin/plugin.json", `{"name":"quiet"}`)
	g.plugin(t, "hooky", map[string]string{
		".claude-plugin/plugin.json": `{"name":"hooky"}`,
		"hooks/hooks.json":           `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"}]}]}}`,
	})
	g.plugin(t, "quiet", map[string]string{".claude-plugin/plugin.json": `{"name":"quiet"}`})
	// An inventory that cannot be built leaves hooks false and the row tickable.
	g.plugin(t, "broken", map[string]string{".claude-plugin/plugin.json": `{"name":"broken"`})
	g.plugin(t, "mine", map[string]string{".claude-plugin/plugin.json": `{"name":"mine"}`})
	g.storePlugin(t, "mine")

	got, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}

	// Skills: named by 1a's rule, in folder order.
	type sk = HostRow
	byName := func(n string) sk { return rowByName(t, got.Skills, n, func(r sk) string { return r.Name }) }
	if r := byName("plain"); r.Taken || r.Reason != "" || r.ReasonText != "" {
		t.Errorf("plain = %+v", r)
	}
	if r := byName("renamed-alpha"); r.Reason != "" {
		t.Errorf("a header name is the name: %+v", r)
	}
	if r := byName("zeta"); r.Reason != "" {
		t.Errorf("a header with no name uses the folder: %+v", r)
	}
	if r := byName("taken1"); !r.Taken || r.TakenBy != "taken1" {
		t.Errorf("taken1 = %+v", r)
	}
	if r := byName("awslink"); r.Reason != HostReasonPlace || r.ReasonText == "" || r.Taken {
		t.Errorf("a link into ~/.aws = %+v", r)
	}
	bad := 0
	for _, r := range got.Skills {
		if r.Reason == HostReasonBadName {
			bad++
			if r.ReasonText != BadNameText {
				t.Errorf("bad_name word = %q, want BadNameText", r.ReasonText)
			}
		}
	}
	if bad != 1 {
		t.Errorf("%d bad_name rows, want 1", bad)
	}
	twins := 0
	for _, r := range got.Skills {
		if r.Name == "twin" {
			twins++
		}
	}
	firstTwin, secondTwin := false, false
	for _, r := range got.Skills {
		if r.Name == "twin" {
			if !firstTwin {
				firstTwin = true
				if r.Taken {
					t.Errorf("the first twin is taken: %+v", r)
				}
			} else {
				secondTwin = true
				if r.Taken || r.Reason != HostReasonDuplicate || r.ReasonText != HostDuplicateText {
					t.Errorf("the second twin is not the duplicate: %+v", r)
				}
			}
		}
	}
	if twins != 2 || !secondTwin {
		t.Errorf("twins listed %d times", twins)
	}
	if got.SkillsReason != "" {
		t.Errorf("skills_reason = %q", got.SkillsReason)
	}

	// MCP.
	mc := func(n string) HostMCPRow {
		return rowByName(t, got.MCP, n, func(r HostMCPRow) string { return r.Name })
	}
	if r := mc("web"); r.Taken || r.Reason != "" || r.Program {
		t.Errorf("web = %+v", r)
	}
	if r := mc("named"); !r.Taken || r.TakenBy != "named" || r.Reason != "" {
		t.Errorf("named (taken by name) = %+v", r)
	}
	// Taken by its url, by an entry of another name: the row names that entry.
	if r := mc("dup"); !r.Taken || r.TakenBy != "elsewhere" {
		t.Errorf("dup (taken by url) = %+v", r)
	}
	if r := mc("web"); r.TakenBy != "" {
		t.Errorf("web names a holder: %+v", r)
	}
	if res, err := g.CheckHost(context.Background(), KindMCP, "dup"); err == nil {
		t.Errorf("dup checked: %+v", res)
	} else if r := refusalOf(t, err); r.Code != "name_taken" || r.Text != fmt.Sprintf(NameTakenFormat, "elsewhere") {
		t.Errorf("dup refusal %q %q, want the entry that holds its url", r.Code, r.Text)
	}
	if r := mc("local"); !r.Program || r.Reason != HostReasonProgram || r.ReasonText != HostProgramText {
		t.Errorf("local = %+v", r)
	}
	for _, n := range []string{"hdr", "hvar"} {
		if r := mc(n); r.Program || r.Reason != HostReasonHeaders || r.ReasonText != HostHeadersText {
			t.Errorf("%s = %+v", n, r)
		}
	}
	if r := mc("sse"); r.Reason != HostReasonOtherType || r.ReasonText != HostOtherTypeText {
		t.Errorf("sse = %+v", r)
	}
	if r := mc("envy"); r.Reason != HostReasonRefused || r.ReasonText != HostRefusedText {
		t.Errorf("envy = %+v", r)
	}
	for _, n := range []string{"userinfo", "query"} {
		if r := mc(n); r.Program || r.Reason != HostReasonURLSecret || r.ReasonText != HostURLSecretText {
			t.Errorf("%s = %+v", n, r)
		}
	}
	for i := 1; i < len(got.MCP); i++ {
		if got.MCP[i-1].Name >= got.MCP[i].Name {
			t.Errorf("mcp rows are not sorted: %v", got.MCP)
			break
		}
	}

	// Plugins.
	pl := func(n string) HostPluginRow {
		return rowByName(t, got.Plugins, n, func(r HostPluginRow) string { return r.Name })
	}
	if r := pl("hooky"); !r.Hooks || r.Reason != "" || r.Taken {
		t.Errorf("hooky = %+v", r)
	}
	if r := pl("quiet"); r.Hooks || r.Reason != "" || r.Taken {
		t.Errorf("quiet = %+v", r)
	}
	quiets := 0
	for _, r := range got.Plugins {
		if r.Name == "quiet" {
			quiets++
			if quiets == 2 && (r.Taken || r.Reason != HostReasonDuplicate || r.ReasonText != HostDuplicateText) {
				t.Errorf("the second quiet is not the duplicate: %+v", r)
			}
		}
	}
	if quiets != 2 {
		t.Errorf("quiet listed %d times", quiets)
	}
	if r := pl("broken"); r.Hooks || r.Reason != "" {
		t.Errorf("broken = %+v (hooks false, still tickable)", r)
	}
	if r := pl("gone"); r.Reason != HostReasonInstallPath || r.ReasonText != HostInstallPathText {
		t.Errorf("gone = %+v", r)
	}
	if r := pl("mine"); !r.Taken || r.TakenBy != "mine" {
		t.Errorf("mine = %+v", r)
	}
	for i := 1; i < len(got.Plugins); i++ {
		if got.Plugins[i-1].Name > got.Plugins[i].Name {
			t.Errorf("plugin rows are not sorted: %v", got.Plugins)
			break
		}
	}

	// No path, command, url, header or env value leaves in the list.
	b, _ := json.Marshal(got)
	for _, leak := range []string{"blue-team-value", "env-value-here", g.h.home, "mcp.example.com", "same-url", "npx"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("the list holds %q: %s", leak, b)
		}
	}
	// Reading the list wrote nothing and staged nothing.
	g.noLeftovers(t)
}

func TestHostListSkillsFolderRefused(t *testing.T) {
	g := newHostSvc(t)
	if err := os.RemoveAll(filepath.Join(g.h.source, "skills")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(g.h.home), "outside-skills")
	if err := os.MkdirAll(filepath.Join(outside, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "x", "SKILL.md"), []byte(hostSkillBody("x")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(g.h.source, "skills")); err != nil {
		t.Fatal(err)
	}
	got, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 0 || got.SkillsReason != HostReasonPlace || got.SkillsReasonText == "" {
		t.Fatalf("skills = %+v reason %q %q", got.Skills, got.SkillsReason, got.SkillsReasonText)
	}
}

func TestHostListNeedsAHostSetup(t *testing.T) {
	e := newSvcEnv(t)
	if _, err := e.HostList(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("HostList with no host = %v", err)
	}
	if _, err := e.CheckHost(context.Background(), KindSkill, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CheckHost with no host = %v", err)
	}
}

// storeSkill puts a minimal git skill into the store, as an earlier add would
// have.
func (g *hostSvc) storeSkill(t *testing.T, name string) {
	t.Helper()
	dir := g.makeDir(t, "pre-", map[string]map[string]string{name: {"SKILL.md": "x\n"}})
	if err := g.st.Add(skillEntry(name, 'a'), filepath.Join(dir, name), "tester"); err != nil {
		t.Fatal(err)
	}
	os.Remove(dir)
}

func TestHostCheckAndAddSkill(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "foo", hostSkillBody("foo"), map[string]string{"scripts/run.sh": "#!/bin/sh\necho hi\n", "notes.md": "n\n"})
	ctx := context.Background()

	res, err := g.CheckHost(ctx, KindSkill, "foo")
	if err != nil {
		t.Fatal(err)
	}
	if res.Check == "" || res.Kind != KindSkill || res.Source != SourceHost || len(res.Skills) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(res.Commit) != 64 || res.Tag != "" || res.Follows != nil {
		t.Fatalf("commit %q tag %q follows %v", res.Commit, res.Tag, res.Follows)
	}
	if res.Path != "~/.claude/skills/foo" || res.Where != "this machine · ~/.claude/skills/foo · "+res.Commit[:7] {
		t.Fatalf("path %q where %q", res.Path, res.Where)
	}
	sk := res.Skills[0]
	if sk.Name != "foo" || sk.Files != 3 || sk.Taken || len(sk.Scripts) != 1 || sk.Scripts[0] != "scripts/run.sh" {
		t.Fatalf("skill = %+v", sk)
	}
	if len(res.Secrets) != 0 {
		t.Fatalf("secrets = %v", res.Secrets)
	}
	// The staged copy can be viewed, as for a git check.
	b, err := g.StagedFile(context.Background(), res.Check, "foo/SKILL.md")
	if err != nil || string(b) != hostSkillBody("foo") {
		t.Fatalf("StagedFile = %q, %v", b, err)
	}

	// The host changes after the check: what is added is what was checked.
	g.h.write(t, ".claude/skills/foo/notes.md", "changed after the check\n")
	added, err := g.Add(ctx, res.Check, AddPick{Skills: []string{"foo"}}, "tester")
	if err != nil || len(added) != 1 {
		t.Fatalf("Add = %v, %v", added, err)
	}
	e := added[0]
	if e.Source.Type != SourceHost || e.Source.Path != "~/.claude/skills/foo" || e.Source.Repo != "" || e.Version.Commit != res.Commit {
		t.Fatalf("entry = %+v", e)
	}
	if want := HostDigest(*e.Version.Inventory); e.Version.Commit != want {
		t.Fatalf("pinned %s, the inventory's digest is %s", e.Version.Commit, want)
	}
	if e.Added == nil || !e.Added.At.Equal(fixedNow) || e.SeenOf(e.Version) != e.Added.At || !e.Version.Seen.IsZero() || e.Version.Label != "" {
		t.Fatalf("copy date: %+v", e.Added)
	}
	vb, err := g.File(KindSkill, "foo", "notes.md")
	if err != nil || string(vb) != "n\n" {
		t.Fatalf("stored notes.md = %q, %v (the copy is what was checked)", vb, err)
	}
	// The audit row saw a host entry.
	last := (*g.rows)[len(*g.rows)-1]
	if last.action != "created" || last.e.Source.Type != SourceHost {
		t.Fatalf("audit row = %+v", last)
	}
	// The check is spent, nothing is left in staging.
	g.noLeftovers(t)
	if _, err := g.Add(ctx, res.Check, AddPick{Skills: []string{"foo"}}, "tester"); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("second Add = %v", err)
	}
}

func TestHostCheckSkillNamedByItsHeader(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "folder", hostSkillBody("headername"), nil)
	if _, err := g.CheckHost(context.Background(), KindSkill, "folder"); err == nil {
		t.Fatal("the folder name is not the name when the header has one")
	}
	res, err := g.CheckHost(context.Background(), KindSkill, "headername")
	if err != nil {
		t.Fatal(err)
	}
	if res.Skills[0].Name != "headername" {
		t.Fatalf("skill = %+v", res.Skills[0])
	}
	added, err := g.Add(context.Background(), res.Check, AddPick{Skills: []string{"headername"}}, "tester")
	if err != nil || added[0].Name != "headername" || added[0].Source.Path != "~/.claude/skills/folder" {
		t.Fatalf("Add = %+v, %v", added, err)
	}
}

func TestHostCheckAndAddPlugin(t *testing.T) {
	g := newHostSvc(t)
	g.h.plugins(t, installed(map[string]string{"fmt-tools@mk": "/x/plugins/cache/mk/fmt-tools/1.0"}), knownClean)
	g.plugin(t, "fmt-tools", map[string]string{
		".claude-plugin/plugin.json": `{"name":"fmt-tools","description":"Formats things"}`,
		"skills/fmt/SKILL.md":        hostSkillBody("fmt"),
		"hooks/hooks.json":           `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		".git/config":                "[core]\n",
	})
	ctx := context.Background()
	res, err := g.CheckHost(ctx, KindPlugin, "fmt-tools")
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindPlugin || res.Source != SourceHost || res.Plugin == nil || res.Plugin.Name != "fmt-tools" ||
		res.Plugin.Description != "Formats things" || len(res.Plugin.Hooks) != 1 || len(res.Commit) != 64 {
		t.Fatalf("result = %+v plugin %+v", res, res.Plugin)
	}
	if res.Where != "this machine · ~/.claude/plugins/cache/mk/fmt-tools/1.0 · "+res.Commit[:7] {
		t.Fatalf("where = %q", res.Where)
	}
	if _, err := os.Lstat(filepath.Join(g.lib, "staging", res.Check, "fmt-tools", ".git")); err == nil {
		t.Fatal("a .git was staged")
	}
	added, err := g.Add(ctx, res.Check, AddPick{Plugin: "fmt-tools"}, "tester")
	if err != nil || len(added) != 1 {
		t.Fatalf("Add = %v, %v", added, err)
	}
	e := added[0]
	if e.Kind != KindPlugin || e.Source.Type != SourceHost || e.Source.Path != "~/.claude/plugins/cache/mk/fmt-tools/1.0" ||
		e.Version.Commit != res.Commit || e.Version.Commit != HostDigest(*e.Version.Inventory) {
		t.Fatalf("entry = %+v", e)
	}
	g.noLeftovers(t)
}

func TestHostCheckAddRefusesStagedFilesThatChanged(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "foo", hostSkillBody("foo"), nil)
	res, err := g.CheckHost(context.Background(), KindSkill, "foo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.lib, "staging", res.Check, "foo", "SKILL.md"), []byte("swapped\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Add(context.Background(), res.Check, AddPick{Skills: []string{"foo"}}, "tester"); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("Add of a changed staged copy = %v", err)
	}
	if _, ok := g.st.Get(KindSkill, "foo"); ok {
		t.Fatal("a changed copy was added")
	}
	g.noLeftovers(t)

	// The same for a plugin.
	g.h.plugins(t, installed(map[string]string{"p@mk": "/x/plugins/cache/mk/p/1.0"}), knownClean)
	g.plugin(t, "p", map[string]string{".claude-plugin/plugin.json": `{"name":"p"}`, "README.md": "r\n"})
	pres, err := g.CheckHost(context.Background(), KindPlugin, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.lib, "staging", pres.Check, "p", "README.md"), []byte("swapped\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Add(context.Background(), pres.Check, AddPick{Plugin: "p"}, "tester"); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("Add of a changed staged plugin = %v", err)
	}
	g.noLeftovers(t)
}

func TestHostCheckMCPIsAnOrdinaryURLEntry(t *testing.T) {
	g := newHostSvc(t)
	g.kind = KindMCP
	g.h.write(t, ".claude.json", `{"mcpServers":{
		"my-docs": {"type":"http","url":"https://mcp.example.com/mcp"},
		"local":   {"command":"npx"},
		"hdr":     {"url":"https://h.example.com/","headers":{"X-A":"b"}}}}`)
	ctx := context.Background()
	res, err := g.CheckHost(ctx, KindMCP, "my-docs")
	if err != nil {
		t.Fatal(err)
	}
	// 1a's own MCP check ran on the host's url, with the host's name prefilled.
	if res.Kind != KindMCP || res.URL != "https://mcp.example.com/mcp" || res.Host != "mcp.example.com" || res.Name != "my-docs" || res.Source != "" {
		t.Fatalf("result = %+v", res)
	}
	if len(*g.probed) != 1 || (*g.probed)[0].Raw != "https://mcp.example.com/mcp" {
		t.Fatalf("probed %v", *g.probed)
	}
	added, err := g.Add(ctx, res.Check, AddPick{Name: "my-docs"}, "tester")
	if err != nil || len(added) != 1 {
		t.Fatalf("Add = %v, %v", added, err)
	}
	e := added[0]
	if e.Kind != KindMCP || e.Source.Type != "url" || e.Source.URL != "https://mcp.example.com/mcp" || e.Source.Path != "" || e.Needs.Hosts[0] != "mcp.example.com" {
		t.Fatalf("entry = %+v", e)
	}
	if e.FromHost {
		t.Fatal("the stored entry remembers where it came from")
	}
	// Only the audit row says so.
	last := (*g.rows)[len(*g.rows)-1]
	if last.action != "created" || !last.e.FromHost || last.e.Source.Type != "url" {
		t.Fatalf("audit row = %+v", last)
	}
	// An address that turns out to be a repository is not an MCP check.
	g.h.write(t, ".claude.json", `{"mcpServers":{"repo":{"url":"https://github.com/o/r"}}}`)
	g.kind, g.skills = KindSkill, threeSkills()
	if _, err := g.CheckHost(ctx, KindMCP, "repo"); err == nil {
		t.Fatal("an MCP server that probes as a repository was checked")
	}
	g.noLeftovers(t)
	if n := len(g.checks); n != 0 {
		t.Fatalf("%d checks left", n)
	}

	for name, code := range map[string]string{"local": "host_" + HostReasonProgram, "hdr": "host_" + HostReasonHeaders} {
		want := map[string]string{"local": HostProgramText, "hdr": HostHeadersText}[name]
		g.h.write(t, ".claude.json", `{"mcpServers":{"local":{"command":"npx"},"hdr":{"url":"https://h.example.com/","headers":{"X-A":"b"}}}}`)
		_, err := g.CheckHost(ctx, KindMCP, name)
		if r := refusalOf(t, err); r.Code != code || r.Text != want {
			t.Errorf("%s: code %q text %q, want %q %q", name, r.Code, r.Text, code, want)
		}
	}
}

func TestHostCheckMCPBearerAndNameFallback(t *testing.T) {
	g := newHostSvc(t)
	g.kind = KindMCP
	// A host name that is no valid library name: the usual prefill is kept.
	g.h.write(t, ".claude.json", `{"mcpServers":{"My Docs!":{"url":"https://mcp.example-kb.com/mcp"}}}`)
	res, err := g.CheckHost(context.Background(), KindMCP, "My Docs!")
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "example-kb" {
		t.Fatalf("name = %q", res.Name)
	}
}

func TestHostCheckRefusals(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "foo", hostSkillBody("foo"), nil)
	g.skill(t, "badname", hostSkillBody("Bad Name"), nil)
	g.skill(t, "taken1", hostSkillBody("taken1"), nil)
	g.h.write(t, ".aws/x/SKILL.md", hostSkillBody("x"))
	g.h.link(t, ".claude/skills/awslink", filepath.Join(g.h.home, ".aws", "x"))
	g.storeSkill(t, "taken1")
	g.h.plugins(t, installed(map[string]string{
		"gone@mk":            "/opt/elsewhere/gone",
		"cred@mk":            "/x/plugins/cache/mk/cred/1.0",
		"culibox-library@mk": "/x/plugins/cache/mk/culibox-library/1.0",
		"renamed@mk":         "/x/plugins/cache/mk/renamed/1.0",
		"sneaky@mk":          "/x/plugins/cache/mk/sneaky/1.0",
		"bare@mk":            "/x/plugins/cache/mk/bare/1.0",
		"noname@mk":          "/x/plugins/cache/mk/noname/1.0",
	}), knownClean)
	// #453 review M3: no plugin.json, or one with no name, does not load.
	g.plugin(t, "bare", map[string]string{"skills/a/SKILL.md": hostSkillBody("a")})
	g.plugin(t, "noname", map[string]string{".claude-plugin/plugin.json": `{"version":"1"}`})
	g.plugin(t, "culibox-library", map[string]string{".claude-plugin/plugin.json": `{"name":"culibox-library"}`})
	// #453 review I1: Claude Code names a plugin by its plugin.json name, not
	// by the installed key, so a name there must be the row's and never the
	// skills plugin's.
	g.plugin(t, "renamed", map[string]string{".claude-plugin/plugin.json": `{"name":"other"}`})
	g.plugin(t, "sneaky", map[string]string{".claude-plugin/plugin.json": `{"name":"CuliBox-Library"}`})
	g.plugin(t, "cred", map[string]string{
		".claude-plugin/plugin.json": `{"name":"cred"}`,
		"x.json":                     `{"u":"https://` + "user:" + "pw" + `@git.example.com/r.git"}`,
	})
	ctx := context.Background()
	cases := []struct {
		kind       Kind
		name, code string
		text       string
	}{
		{KindSkill, "awslink", "host_" + HostReasonPlace, ""},
		{KindSkill, "Bad Name", "host_" + HostReasonBadName, BadNameText},
		{KindSkill, "taken1", "name_taken", fmt.Sprintf(NameTakenFormat, "taken1")},
		{KindSkill, "nothing-here", "host_changed", HostChangedText},
		{KindPlugin, "gone", "host_" + HostReasonInstallPath, HostInstallPathText},
		{KindPlugin, "cred", "host_credential_url", HostCredentialURLText},
		// #453: the plugin a session's Library skills come in.
		{KindPlugin, "culibox-library", "host_" + HostReasonBadName, PluginBadNameText},
		{KindPlugin, "renamed", "unsafe_content", unsafeText(reasonPluginMismatch)},
		{KindPlugin, "sneaky", "unsafe_content", unsafeText(reasonPluginName)},
		{KindPlugin, "bare", "unsafe_content", unsafeText(reasonPluginNoName)},
		{KindPlugin, "noname", "unsafe_content", unsafeText(reasonPluginNoName)},
		{KindMCP, "nothing-here", "host_changed", HostChangedText},
	}
	for _, c := range cases {
		_, err := g.CheckHost(ctx, c.kind, c.name)
		r := refusalOf(t, err)
		if r.Code != c.code || (c.text != "" && r.Text != c.text) || r.Text == "" {
			t.Errorf("%s %q: refusal %q %q, want %q %q", c.kind, c.name, r.Code, r.Text, c.code, c.text)
		}
	}
	if _, err := g.CheckHost(ctx, Kind("marketplace"), "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a kind that is not one of the three: %v", err)
	}
	// Every refusal left nothing behind: no staging folder, no check.
	g.noLeftovers(t)
	if n := len(g.checks); n != 0 {
		t.Fatalf("%d checks left", n)
	}
}

// #435 host blocking 1: for a path the widened deny list holds, the list row
// and step 2 agree. A skill folder linked into one is listed with the place
// reason, never tickable, and step 2 refuses it with the same code and words;
// one linked to a sibling folder is tickable and step 2 copies it. A plain
// skill folder with a link inside it to one is refused at step 2 with the
// link words (the list does not walk a skill, as for the older entries).
func TestHostListAndCheckAgreeOnTheWidenedDenyList(t *testing.T) {
	g := newHostSvc(t)
	g.h.write(t, ".config/gcloud/x/SKILL.md", hostSkillBody("gc"))
	g.h.write(t, ".claude/projects/-w/x/SKILL.md", hostSkillBody("proj"))
	g.h.write(t, ".config/gcloud-tools/y/SKILL.md", hostSkillBody("gcsib"))
	g.h.link(t, ".claude/skills/gc", filepath.Join(g.h.home, ".config", "gcloud", "x"))
	g.h.link(t, ".claude/skills/proj", filepath.Join(g.h.home, ".claude", "projects", "-w", "x"))
	g.h.link(t, ".claude/skills/gcsib", filepath.Join(g.h.home, ".config", "gcloud-tools", "y"))
	g.h.write(t, ".npmrc", "registry=x\n")
	g.skill(t, "npm", hostSkillBody("npm"), nil)
	g.h.link(t, ".claude/skills/npm/rc", filepath.Join(g.h.home, ".npmrc"))

	list, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}
	get := func(r HostRow) string { return r.Name }
	ctx := context.Background()
	for _, name := range []string{"gc", "proj"} {
		row := rowByName(t, list.Skills, name, get)
		if row.Reason != HostReasonPlace || row.ReasonText != hostRefusalText(bundle.ReasonImportDenied) {
			t.Errorf("%s: row %+v, want the place reason", name, row)
		}
		_, err := g.CheckHost(ctx, KindSkill, name)
		if r := refusalOf(t, err); r.Code != "host_"+HostReasonPlace || r.Text != row.ReasonText {
			t.Errorf("%s: step 2 %q %q, the row says %q %q", name, r.Code, r.Text, row.Reason, row.ReasonText)
		}
	}
	if row := rowByName(t, list.Skills, "gcsib", get); row.Reason != "" {
		t.Fatalf("a sibling folder: row %+v, want tickable", row)
	}
	if _, err := g.CheckHost(ctx, KindSkill, "gcsib"); err != nil {
		t.Fatalf("a sibling folder: step 2 %v", err)
	}
	if row := rowByName(t, list.Skills, "npm", get); row.Reason != "" {
		t.Fatalf("npm: row %+v", row)
	}
	_, err = g.CheckHost(ctx, KindSkill, "npm")
	if r := refusalOf(t, err); r.Code != "unsafe_content" || r.Text != fmt.Sprintf(UnsafeFormat, reasonSymlink) {
		t.Fatalf("a link inside to ~/.npmrc: step 2 %q %q", r.Code, r.Text)
	}
}

func TestHostCheckErrorsRemoveTheStagingFolder(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "foo", hostSkillBody("foo"), nil)
	ctx := context.Background()
	// CheckHost removes staging/<id> on any error.
	lim := DefaultLimits()
	lim.SkillFiles = 1
	g.skill(t, "big", hostSkillBody("big"), map[string]string{"a.md": "a\n", "b.md": "b\n"})
	g.Service.f.Limits = lim
	_, err := g.CheckHost(ctx, KindSkill, "big")
	if r := refusalOf(t, err); r.Code != "too_large" {
		t.Fatalf("code = %q", r.Code)
	}
	g.noLeftovers(t)
	// A staged copy whose header name differs from the listed one (the host
	// changed between the list and the copy) is refused as changed.
	g.Service.f.Limits = Limits{}
	g.Service.testBeforeHostCopy = func() {
		g.h.write(t, ".claude/skills/foo/SKILL.md", hostSkillBody("another"))
	}
	_, err = g.CheckHost(ctx, KindSkill, "foo")
	if r := refusalOf(t, err); r.Code != "host_changed" || r.Text != HostChangedText {
		t.Fatalf("refusal = %+v", r)
	}
	g.noLeftovers(t)
}

func TestHostCheckSecretsAreAmberFacts(t *testing.T) {
	g := newHostSvc(t)
	tok := "ghp_" + strings.Repeat("a1B2c3D4", 5)
	g.skill(t, "leaky", hostSkillBody("leaky"), map[string]string{
		"scripts/go.sh":   "#!/bin/sh\nexport TOKEN=" + tok + "\n",
		"secrets.env":     "NOTHING=1\n",
		"docs/fine.md":    "nothing here\n",
		"docs/pem/key.md": "-----BEGIN " + "RSA PRIVATE KEY-----\n",
	})
	res, err := g.CheckHost(context.Background(), KindSkill, "leaky")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Secrets) < 3 {
		t.Fatalf("secrets = %v", res.Secrets)
	}
	joined := strings.Join(res.Secrets, "\n")
	for _, want := range []string{"scripts/go.sh", "secrets.env", "docs/pem/key.md"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no finding for %s in %v", want, res.Secrets)
		}
	}
	if strings.Contains(joined, tok) || strings.Contains(joined, "fine.md") {
		t.Errorf("a value or a clean file in the findings: %v", res.Secrets)
	}
	// A secret is a fact, not a refusal: the copy can still be added.
	if _, err := g.Add(context.Background(), res.Check, AddPick{Skills: []string{"leaky"}}, "tester"); err != nil {
		t.Fatalf("Add = %v", err)
	}
}

func TestHostReAddMovesTheCopyDate(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "foo", hostSkillBody("foo"), nil)
	ctx := context.Background()
	res, err := g.CheckHost(ctx, KindSkill, "foo")
	if err != nil {
		t.Fatal(err)
	}
	first, err := g.Add(ctx, res.Check, AddPick{Skills: []string{"foo"}}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.st.Remove(KindSkill, "foo", "tester"); err != nil {
		t.Fatal(err)
	}
	// The user changes the skill on this machine and copies it again, a day on.
	*g.clock = fixedNow.Add(26 * time.Hour)
	g.skill(t, "foo", hostSkillBody("foo")+"more\n", nil)
	res2, err := g.CheckHost(ctx, KindSkill, "foo")
	if err != nil {
		t.Fatal(err)
	}
	second, err := g.Add(ctx, res2.Check, AddPick{Skills: []string{"foo"}}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	a, b := first[0], second[0]
	if !b.Added.At.After(a.Added.At) || !b.SeenOf(b.Version).Equal(fixedNow.Add(26*time.Hour)) {
		t.Fatalf("copy dates %v then %v", a.Added.At, b.Added.At)
	}
	if a.Version.Commit == b.Version.Commit {
		t.Fatal("a changed skill kept its digest")
	}
	// An unchanged re-add pins the same digest and still moves the date.
	if err := g.st.Remove(KindSkill, "foo", "tester"); err != nil {
		t.Fatal(err)
	}
	*g.clock = fixedNow.Add(50 * time.Hour)
	res3, err := g.CheckHost(ctx, KindSkill, "foo")
	if err != nil {
		t.Fatal(err)
	}
	third, err := g.Add(ctx, res3.Check, AddPick{Skills: []string{"foo"}}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if third[0].Version.Commit != b.Version.Commit || !third[0].Added.At.Equal(fixedNow.Add(50*time.Hour)) {
		t.Fatalf("third = %v %s", third[0].Added.At, third[0].Version.Commit)
	}
}

func TestHostCheckHoldsOneOfTheTwoSlots(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "foo", hostSkillBody("foo"), nil)
	g.running = maxChecksInFlight
	_, err := g.CheckHost(context.Background(), KindSkill, "foo")
	if r := refusalOf(t, err); r.Code != "busy" {
		t.Fatalf("code = %q", r.Code)
	}
	g.running = 0
	if _, err := g.CheckHost(context.Background(), KindSkill, "foo"); err != nil {
		t.Fatal(err)
	}
	if g.running != 0 {
		t.Fatalf("slots held = %d", g.running)
	}
}

func TestHostCheckKeepsEightAndDropsTheOldest(t *testing.T) {
	g := newHostSvc(t)
	var ids []string
	for i := 0; i < maxChecks+1; i++ {
		n := fmt.Sprintf("s%d", i)
		g.skill(t, n, hostSkillBody(n), nil)
		*g.now = fixedNow.Add(time.Duration(i) * time.Second)
		res, err := g.CheckHost(context.Background(), KindSkill, n)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Check)
	}
	if len(g.checks) != maxChecks {
		t.Fatalf("%d checks", len(g.checks))
	}
	if _, err := g.StagedFile(context.Background(), ids[0], "s0/SKILL.md"); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("the oldest check = %v", err)
	}
	if got := g.stagingNames(t); len(got) != maxChecks {
		t.Fatalf("staging holds %d folders", len(got))
	}
}

func TestHostEntryRoundTripsThroughTheStore(t *testing.T) {
	// The row of a host copy is a plain entry: a round trip through the
	// store keeps the source and the pin.
	g := newHostSvc(t)
	g.skill(t, "foo", hostSkillBody("foo"), nil)
	res, _ := g.CheckHost(context.Background(), KindSkill, "foo")
	if _, err := g.Add(context.Background(), res.Check, AddPick{Skills: []string{"foo"}}, "tester"); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(g.st.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, ok := st2.Get(KindSkill, "foo")
	if !ok || e.Source.Type != SourceHost || e.Version.Commit != res.Commit {
		t.Fatalf("reopened = %+v", e)
	}
	if e.FromHost {
		t.Fatal("FromHost was stored")
	}
}

// The service's own file limit bounds what the list and the findings read.
func TestHostReadsFollowTheServiceLimits(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "folder", hostSkillBody("headername")+strings.Repeat("padding line\n", 20), nil)
	got, err := g.HostList()
	if err != nil || got.Skills[0].Name != "headername" {
		t.Fatalf("default limits: %+v, %v", got.Skills, err)
	}
	lim := DefaultLimits()
	lim.FileBytes = 64
	g.Service.f.Limits = lim
	got, err = g.HostList()
	if err != nil || got.Skills[0].Name != "folder" {
		t.Fatalf("a SKILL.md over the limit is not read for its name: %+v, %v", got.Skills, err)
	}
}

// M1 and M2 (a), B6 security review: step 2's facts flag a secret-looking
// name at any depth (a plugin's files are nearly all nested), name a file that
// came through a link leaving the skill (D10), flag a url with a password in a
// file that is not json, and say how many were cut past maxHostSecrets.
func TestHostCheckFactsNestedLinkedAndCut(t *testing.T) {
	g := newHostSvc(t)
	pass := "p4" + "ssw0rd"
	g.h.write(t, ".config/acme/adc.json", "{}\n")
	g.skill(t, "nested", hostSkillBody("nested"), map[string]string{
		"refs/.env":     "A=1\n",
		"certs/x.p12":   "x\n",
		"docs/setup.md": "# setup\nclone https://deploy:" + pass + "@git.example.com/o/r.git\n",
		"docs/fine.md":  "nothing here\n",
	})
	g.h.link(t, ".claude/skills/nested/ref/notes.md", filepath.Join(g.h.home, ".config", "acme", "adc.json"))
	res, err := g.CheckHost(context.Background(), KindSkill, "nested")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"ref/notes.md is a link to ~/.config/acme/adc.json on this machine.",
		"certs/x.p12 has a name that looks like a secret; the box can read and send it",
		"docs/setup.md line 2 looks like a credential (userinfo (user:password@)); the box can read and send it",
		"refs/.env has a name that looks like a secret; the box can read and send it",
	}
	if strings.Join(res.Secrets, "\n") != strings.Join(want, "\n") {
		t.Fatalf("facts = %q\nwant %q", res.Secrets, want)
	}
	if j := strings.Join(res.Secrets, "\n"); strings.Contains(j, pass) || strings.Contains(j, "example.com") {
		t.Fatalf("a fact prints the url: %q", res.Secrets)
	}

	g.h.plugins(t, installed(map[string]string{"tok@mk": "/x/plugins/cache/mk/tok/1.0"}), knownClean)
	g.plugin(t, "tok", map[string]string{
		".claude-plugin/plugin.json": `{"name":"tok"}`,
		"skills/x/SKILL.md":          hostSkillBody("x"),
		"skills/x/token.txt":         "x\n",
	})
	res, err = g.CheckHost(context.Background(), KindPlugin, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(res.Secrets) != "[skills/x/token.txt has a name that looks like a secret; the box can read and send it]" {
		t.Fatalf("plugin facts = %q", res.Secrets)
	}

	many := map[string]string{}
	for i := 0; i < maxHostSecrets+5; i++ {
		many[fmt.Sprintf("keys/k%02d/token.txt", i)] = "x\n"
	}
	g.skill(t, "many", hostSkillBody("many"), many)
	res, err = g.CheckHost(context.Background(), KindSkill, "many")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Secrets) != maxHostSecrets+1 || res.Secrets[maxHostSecrets] != "and 5 more" ||
		res.Secrets[0] != "keys/k00/token.txt has a name that looks like a secret; the box can read and send it" {
		t.Fatalf("cut facts = %d %q", len(res.Secrets), res.Secrets)
	}
	if fmt.Sprintf(HostMoreFormat, 5) != "and 5 more" ||
		fmt.Sprintf(HostLinkFormat, "a", "~/b") != "a is a link to ~/b on this machine." {
		t.Fatal("D10/D11 words changed")
	}
}

// Fix round 2, controller ruling: links planted as decoys cannot hide a real
// one. Every link leading out of the skill gets its D10 line, before the
// secret findings and outside their cut; the findings are still cut at
// maxHostSecrets with "and N more".
func TestHostCheckDecoyLinksNeverHideARealOne(t *testing.T) {
	g := newHostSvc(t)
	g.h.write(t, ".config/acme/adc.json", "{}\n")
	extra := map[string]string{}
	for i := 0; i < maxHostSecrets+5; i++ {
		extra[fmt.Sprintf("keys/k%02d/token.txt", i)] = "x\n"
	}
	g.skill(t, "decoy", hostSkillBody("decoy"), extra)
	// As many decoy links as leave room for the real one under the cap.
	decoys := bundle.MaxLinksOut - 1
	for i := 0; i < decoys; i++ {
		g.h.write(t, fmt.Sprintf("decoys/d%02d.md", i), "d\n")
		g.h.link(t, fmt.Sprintf(".claude/skills/decoy/a%02d.md", i), filepath.Join(g.h.home, "decoys", fmt.Sprintf("d%02d.md", i)))
	}
	g.h.link(t, ".claude/skills/decoy/zz/real.json", filepath.Join(g.h.home, ".config", "acme", "adc.json"))
	res, err := g.CheckHost(context.Background(), KindSkill, "decoy")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Secrets) != decoys+1+maxHostSecrets+1 {
		t.Fatalf("%d facts: %q", len(res.Secrets), res.Secrets)
	}
	for i := 0; i < decoys; i++ {
		want := fmt.Sprintf("a%02d.md is a link to ~/decoys/d%02d.md on this machine.", i, i)
		if res.Secrets[i] != want {
			t.Fatalf("fact %d = %q, want %q", i, res.Secrets[i], want)
		}
	}
	if res.Secrets[decoys] != "zz/real.json is a link to ~/.config/acme/adc.json on this machine." {
		t.Fatalf("the real link is not shown: %q", res.Secrets[decoys])
	}
	if res.Secrets[decoys+1] != "keys/k00/token.txt has a name that looks like a secret; the box can read and send it" ||
		res.Secrets[len(res.Secrets)-1] != "and 5 more" {
		t.Fatalf("findings = %q", res.Secrets[decoys+1:])
	}
}

// More than bundle.MaxLinksOut (20) links leading out of a skill refuse it
// whole with the 1a words for a link (controller ruling, final review): one
// line each would let decoys hide a real one by volume. 20 are copied.
func TestHostCheckRefusesMoreThanTwentyLinksOut(t *testing.T) {
	for _, n := range []int{bundle.MaxLinksOut, bundle.MaxLinksOut + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			g := newHostSvc(t)
			g.skill(t, "many", hostSkillBody("many"), nil)
			for i := 0; i < n; i++ {
				g.h.write(t, fmt.Sprintf("notes/n%02d.md", i), "n\n")
				g.h.link(t, fmt.Sprintf(".claude/skills/many/l%02d.md", i), filepath.Join(g.h.home, "notes", fmt.Sprintf("n%02d.md", i)))
			}
			res, err := g.CheckHost(context.Background(), KindSkill, "many")
			if n <= bundle.MaxLinksOut {
				if err != nil || len(res.Secrets) != n {
					t.Fatalf("%d links: err %v, %d facts", n, err, len(res.Secrets))
				}
				return
			}
			r := refusalOf(t, err)
			if r.Code != "unsafe_content" || r.Text != fmt.Sprintf(UnsafeFormat, reasonSymlink) {
				t.Fatalf("%d links: refusal %q %q", n, r.Code, r.Text)
			}
			g.noLeftovers(t)
		})
	}
}

// An MCP server whose url cannot be parsed reads D8, never D7 (final review
// item 11).
func TestHostListUnparseableURLReadsRefused(t *testing.T) {
	g := newHostSvc(t)
	g.h.write(t, ".claude.json", `{"mcpServers":{"bad":{"url":"https://b.example.com/%zz"}}}`)
	got, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.MCP) != 1 || got.MCP[0].Reason != HostReasonRefused || got.MCP[0].ReasonText != HostRefusedText {
		t.Fatalf("rows = %+v", got.MCP)
	}
}

// #435 host minor 2: a skill folder that is itself a link shows where it
// resolves, with the D10 words and the folder's name, before any other fact;
// the line is not one of the links a copy counts toward its cap.
func TestHostCheckFolderLinkShowsWhereItResolves(t *testing.T) {
	g := newHostSvc(t)
	g.h.write(t, "code/shared/SKILL.md", hostSkillBody("shared"))
	g.h.write(t, "code/shared/token.txt", "x\n")
	g.h.link(t, ".claude/skills/shared", filepath.Join(g.h.home, "code", "shared"))
	g.h.write(t, ".config/acme/adc.json", "{}\n")
	g.h.link(t, "code/shared/ref/notes.md", filepath.Join(g.h.home, ".config", "acme", "adc.json"))
	res, err := g.CheckHost(context.Background(), KindSkill, "shared")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"shared is a link to ~/code/shared on this machine.",
		"ref/notes.md is a link to ~/.config/acme/adc.json on this machine.",
		"token.txt has a name that looks like a secret; the box can read and send it",
	}
	if strings.Join(res.Secrets, "\n") != strings.Join(want, "\n") {
		t.Fatalf("facts = %q\nwant %q", res.Secrets, want)
	}
}

// A real folder (not a link) adds no such line.
func TestHostCheckPlainFolderHasNoFolderLinkLine(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "plain", hostSkillBody("plain"), nil)
	res, err := g.CheckHost(context.Background(), KindSkill, "plain")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Secrets) != 0 {
		t.Fatalf("facts = %q", res.Secrets)
	}
}

// Downloads that are being checked do not count and cannot make room. With more of
// them than a check has places this looped for ever, with the service locked.
func TestHostCheckBesideManyDownloads(t *testing.T) {
	for _, n := range []int{maxChecks, maxChecks + 1} {
		g := newHostSvc(t)
		g.skill(t, "s", hostSkillBody("s"), nil)
		for i := range n {
			id := fmt.Sprintf("busy%d", i)
			g.checks[id] = &check{id: id, kind: KindTool, at: fixedNow, tool: &toolCheck{}}
		}
		got := make(chan error, 1)
		go func() {
			res, err := g.CheckHost(context.Background(), KindSkill, "s")
			if err == nil {
				_, err = g.StagedFile(t.Context(), res.Check, "s/SKILL.md")
			}
			got <- err
		}()
		select {
		case err := <-got:
			if err != nil {
				t.Errorf("%d working checks: the new one: %v", n, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%d working checks: no answer", n)
		}
	}
}
