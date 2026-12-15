package library

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// notCarriedHost is a host with what the bundle carried before Library slice
// 2: two skills (one whose name is not a valid Library name), a url server, a
// program server, a server the bundle's rules refuse, and one plugin.
func notCarriedHost(t *testing.T) *hostSvc {
	t.Helper()
	g := newHostSvc(t)
	g.skill(t, "deploy", hostSkillBody("deploy"), nil)
	g.skill(t, "odd", hostSkillBody("Odd Name"), nil)
	g.h.write(t, ".claude.json", `{"mcpServers":{
		"web":   {"type":"http","url":"https://mcp.example.com/mcp"},
		"local": {"command":"npx","args":["-y","pkg"]},
		"envy":  {"url":"https://e.example.com/","env":{"K":"env-value-here"}}
	}}`)
	g.h.plugins(t, installed(map[string]string{"quiet@mk": "/x/plugins/cache/mk/quiet/1.0"}), knownClean)
	g.plugin(t, "quiet", map[string]string{".claude-plugin/plugin.json": `{"name":"quiet"}`})
	return g
}

func readNotCarried(t *testing.T, g *hostSvc) ([]byte, NotCarried) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(g.Service.libDir, NotCarriedFile))
	if err != nil {
		t.Fatal(err)
	}
	var rec NotCarried
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return b, rec
}

// The record of what the trimmed bundle no longer carries is written once, at
// the first start of this build, names only, 0600, inside the Library folder;
// a later start (another host set, other accounts) leaves it as it is.
func TestNotCarriedOverRecordedOnce(t *testing.T) {
	g := notCarriedHost(t)
	wrote, err := g.RecordNotCarried([]string{"work", "default"})
	if err != nil || !wrote {
		t.Fatalf("first record: %v %v", wrote, err)
	}
	p := filepath.Join(g.Service.libDir, NotCarriedFile)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s: %v %v", p, fi, err)
	}
	b, rec := readNotCarried(t, g)
	want := NotCarried{
		Accounts: []string{"default", "work"},
		Skills:   []string{"Odd Name", "deploy"},
		MCP:      []string{"local", "web"},
		Plugins:  []string{"quiet"},
		At:       rec.At,
	}
	if !reflect.DeepEqual(rec, want) || rec.At.IsZero() {
		t.Fatalf("record = %+v\nwant %+v", rec, want)
	}
	// Names only: no path, address, command or value.
	for _, never := range []string{g.h.home, "example.com", "npx", "env-value-here", "/x/plugins", "@mk"} {
		if strings.Contains(string(b), never) {
			t.Errorf("the record holds %q: %s", never, b)
		}
	}
	// No stray file beside it.
	if ents, _ := os.ReadDir(g.Service.libDir); len(ents) > 0 {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), NotCarriedFile+".") {
				t.Errorf("left %s behind", e.Name())
			}
		}
	}

	// A later start: the host changed and another account inherits now.
	g.skill(t, "later", hostSkillBody("later"), nil)
	wrote, err = g.RecordNotCarried([]string{"other"})
	if err != nil || wrote {
		t.Fatalf("second record: %v %v, want left alone", wrote, err)
	}
	if again, _ := os.ReadFile(p); string(again) != string(b) {
		t.Fatalf("the record changed:\n%s\n%s", b, again)
	}
}

// With no inheriting account nothing was carried, so the record names no
// account and no item (a fresh install writes it too, so a later tick does not
// turn the next start into a first one).
func TestNotCarriedOverRecordedEmptyWithoutInheritingAccounts(t *testing.T) {
	g := notCarriedHost(t)
	if wrote, err := g.RecordNotCarried(nil); err != nil || !wrote {
		t.Fatalf("record: %v %v", wrote, err)
	}
	_, rec := readNotCarried(t, g)
	if len(rec.Accounts)+len(rec.Skills)+len(rec.MCP)+len(rec.Plugins) != 0 {
		t.Fatalf("record = %+v", rec)
	}
	if _, ok := g.NotCarriedFor("default"); ok {
		t.Fatal("an account not in the record has counts")
	}
}

// The counts New session shows (Q6 and the line after it, RW1): per kind,
// the recorded items still on this machine and not in the Library, split by
// whether "Add from this machine" can tick them. Each goes away by itself when
// its item is added or gone from the host (CLAUDE.md "visible means one
// step"); an account not in the record has none.
func TestNotCarriedOverLineGoesWhenAdded(t *testing.T) {
	g := notCarriedHost(t)
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	counts := func() NotCarriedCounts {
		t.Helper()
		c, ok := g.NotCarriedFor("default")
		if !ok {
			t.Fatal("default is in the record")
		}
		return c
	}
	// Addable: deploy, web, quiet. Not addable: odd (its name is not a
	// valid one) and local (it starts a program); envy was never carried.
	if c := counts(); c != (NotCarriedCounts{Skills: 1, MCP: 1, Plugins: 1, SkillsBlocked: 1, MCPBlocked: 1}) {
		t.Fatalf("counts = %+v", c)
	}
	if _, ok := g.NotCarriedFor("work"); ok {
		t.Fatal("an account not in the record has counts")
	}

	// Added under the name 1a gives it: the skill no longer counts.
	g.storeSkill(t, "deploy")
	if c := counts(); c != (NotCarriedCounts{MCP: 1, Plugins: 1, SkillsBlocked: 1, MCPBlocked: 1}) {
		t.Fatalf("after adding the skill: %+v", c)
	}
	// The server added under another name, by its address.
	e := mcpEntry("renamed")
	e.Source.URL = "https://mcp.example.com/mcp"
	if err := g.st.Add(e, "", "tester"); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c != (NotCarriedCounts{Plugins: 1, SkillsBlocked: 1, MCPBlocked: 1}) {
		t.Fatalf("after adding the server: %+v", c)
	}
	// The plugin gone from this machine.
	g.h.plugins(t, installed(map[string]string{}), knownClean)
	if c := counts(); c != (NotCarriedCounts{SkillsBlocked: 1, MCPBlocked: 1}) {
		t.Fatalf("after the plugin left the host: %+v", c)
	}
	// The Library holds a server of the program server's name: it is taken,
	// so it no longer counts either.
	if err := g.st.Add(mcpEntry("local"), "", "tester"); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c != (NotCarriedCounts{SkillsBlocked: 1}) {
		t.Fatalf("after the Library took the program server's name: %+v", c)
	}
	// A recorded item that comes back and is not in the Library counts again.
	g.st.Remove(KindSkill, "deploy", "tester")
	if c := counts(); c != (NotCarriedCounts{Skills: 1, SkillsBlocked: 1}) {
		t.Fatalf("after removing the skill from the Library: %+v", c)
	}
}

// A recorded skill or plugin that cannot be added (here a skill whose folder
// is a link into ~/.aws) counts as not addable, and stops counting once the
// Library holds an entry of its name, like a server of the name of a program
// server: the line is about items the Library does not have.
func TestNotCarriedBlockedStopsWhenTheLibraryHasTheName(t *testing.T) {
	g := newHostSvc(t)
	g.h.write(t, ".aws/creds-dir/SKILL.md", hostSkillBody("aws"))
	g.h.link(t, ".claude/skills/awslink", filepath.Join(g.h.home, ".aws", "creds-dir"))
	g.h.plugins(t, installed(map[string]string{"gone@mk": "/opt/elsewhere/gone"}), knownClean)
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	if c, ok := g.NotCarriedFor("default"); !ok || c != (NotCarriedCounts{SkillsBlocked: 1, PluginsBlocked: 1}) {
		t.Fatalf("counts = %+v %v", c, ok)
	}
	g.storeSkill(t, "awslink")
	g.plugin(t, "gone", map[string]string{".claude-plugin/plugin.json": `{"name":"gone"}`})
	g.storePlugin(t, "gone")
	if c, ok := g.NotCarriedFor("default"); !ok || c != (NotCarriedCounts{}) {
		t.Fatalf("with both names in the Library: %+v %v", c, ok)
	}
}

// RW7: when the skills folder itself is refused (a link out of the home or
// into a credential folder), no skill row is listed, but the recorded skills
// are not gone from this machine: each one the Library does not hold by name
// counts as not addable, and Add from this machine says why for the group.
func TestNotCarriedSkillsFolderRefusedCountsBlocked(t *testing.T) {
	g := notCarriedHost(t)
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(g.h.source, "skills")); err != nil {
		t.Fatal(err)
	}
	g.h.write(t, ".aws/skills/deploy/SKILL.md", hostSkillBody("deploy"))
	if err := os.Symlink(filepath.Join(g.h.home, ".aws", "skills"), filepath.Join(g.h.source, "skills")); err != nil {
		t.Fatal(err)
	}
	if l, err := g.HostList(); err != nil || l.SkillsReason != HostReasonPlace || len(l.Skills) != 0 {
		t.Fatalf("the skills folder is not refused: %+v %v", l, err)
	}
	counts := func() NotCarriedCounts {
		t.Helper()
		c, ok := g.NotCarriedFor("default")
		if !ok {
			t.Fatal("default is in the record")
		}
		return c
	}
	// deploy and "Odd Name" were recorded; the other kinds count as before.
	if c := counts(); c != (NotCarriedCounts{SkillsBlocked: 2, MCP: 1, MCPBlocked: 1, Plugins: 1}) {
		t.Fatalf("counts = %+v", c)
	}
	g.storeSkill(t, "deploy")
	if c := counts(); c != (NotCarriedCounts{SkillsBlocked: 1, MCP: 1, MCPBlocked: 1, Plugins: 1}) {
		t.Fatalf("with deploy in the Library: %+v", c)
	}
}

// RW1: a recorded name counts as addable when any row of it can be ticked,
// else as not addable when a row of it is listed with a reason and none is
// taken; a name with no row (gone from this machine) or a taken row counts
// nowhere. Every reason code a row can carry counts as not addable.
func TestCountNotCarried(t *testing.T) {
	reasons := []string{HostReasonPlace, HostReasonBadName, HostReasonInstallPath, HostReasonProgram, HostReasonHeaders,
		HostReasonOtherType, HostReasonURLSecret, HostReasonDuplicate, HostReasonRefused}
	type tc struct {
		name          string
		recorded      []string
		rows          []HostRow
		open, blocked int
	}
	cases := []tc{
		{name: "tickable", recorded: []string{"a"}, rows: []HostRow{{Name: "a"}}, open: 1},
		{name: "taken", recorded: []string{"a"}, rows: []HostRow{{Name: "a", Taken: true, TakenBy: "a"}}},
		{name: "gone", recorded: []string{"a"}, rows: []HostRow{{Name: "b"}}},
		{name: "not recorded", recorded: []string{"a"}, rows: []HostRow{{Name: "b"}, {Name: "c", Reason: HostReasonProgram}}},
		{name: "taken with a reason", recorded: []string{"a"}, rows: []HostRow{{Name: "a", Taken: true, Reason: HostReasonProgram}}},
		{name: "one tickable and one refused row", recorded: []string{"a"},
			rows: []HostRow{{Name: "a", Reason: HostReasonPlace}, {Name: "a"}}, open: 1},
		{name: "a tickable row and its duplicate", recorded: []string{"a"},
			rows: []HostRow{{Name: "a"}, {Name: "a", Reason: HostReasonDuplicate}}, open: 1},
		{name: "two refused rows of one name", recorded: []string{"a"},
			rows: []HostRow{{Name: "a", Reason: HostReasonPlace}, {Name: "a", Reason: HostReasonBadName}}, blocked: 1},
		{name: "a taken row and a refused row of one name", recorded: []string{"a"},
			rows: []HostRow{{Name: "a", Taken: true}, {Name: "a", Reason: HostReasonDuplicate, Taken: true}}},
		{name: "a name recorded twice", recorded: []string{"a", "a", "b", "b"},
			rows: []HostRow{{Name: "a"}, {Name: "b", Reason: HostReasonHeaders}}, open: 1, blocked: 1},
		{name: "mixed", recorded: []string{"a", "b", "c", "d"},
			rows: []HostRow{{Name: "a"}, {Name: "b", Reason: HostReasonURLSecret}, {Name: "c", Taken: true}, {Name: "e"}}, open: 1, blocked: 1},
	}
	for _, r := range reasons {
		cases = append(cases, tc{name: "reason " + r, recorded: []string{"a"}, rows: []HostRow{{Name: "a", Reason: r, ReasonText: "x"}}, blocked: 1})
	}
	for _, c := range cases {
		open, blocked := countNotCarried(c.recorded, c.rows)
		if open != c.open || blocked != c.blocked {
			t.Errorf("%s: open %d blocked %d, want %d %d", c.name, open, blocked, c.open, c.blocked)
		}
	}
}

// No record (a start that has not written one yet, or a damaged file): no
// counts for anyone, and the list keeps its own order.
func TestNotCarriedOverNoRecordNoCounts(t *testing.T) {
	g := notCarriedHost(t)
	if _, ok := g.NotCarriedFor("default"); ok {
		t.Fatal("counts without a record")
	}
	if err := os.WriteFile(filepath.Join(g.Service.libDir, NotCarriedFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.NotCarriedFor("default"); ok {
		t.Fatal("counts from a damaged record")
	}
	if _, err := g.HostList(); err != nil {
		t.Fatal(err)
	}
}

// "Add from this machine" lists the recorded items first in each group, in
// the group's own order; the rest follow in that order too.
func TestHostListPutsNotCarriedFirst(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "zz-old", hostSkillBody("zz-old"), nil)
	g.h.write(t, ".claude.json", `{"mcpServers":{"zz":{"url":"https://zz.example.com/mcp"}}}`)
	g.h.plugins(t, installed(map[string]string{"zz@mk": "/x/plugins/cache/mk/zz/1.0"}), knownClean)
	g.plugin(t, "zz", map[string]string{".claude-plugin/plugin.json": `{"name":"zz"}`})
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	// Installed after the record.
	g.skill(t, "aa-new", hostSkillBody("aa-new"), nil)
	g.skill(t, "mm-new", hostSkillBody("mm-new"), nil)
	g.h.write(t, ".claude.json", `{"mcpServers":{
		"aa":{"url":"https://aa.example.com/mcp"},
		"zz":{"url":"https://zz.example.com/mcp"},
		"mm":{"url":"https://mm.example.com/mcp"}}}`)
	g.h.plugins(t, installed(map[string]string{
		"aa@mk": "/x/plugins/cache/mk/aa/1.0",
		"zz@mk": "/x/plugins/cache/mk/zz/1.0",
	}), knownClean)
	g.plugin(t, "aa", map[string]string{".claude-plugin/plugin.json": `{"name":"aa"}`})

	got, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}
	var skills, mcp, plugins []string
	for _, r := range got.Skills {
		skills = append(skills, r.Name)
	}
	for _, r := range got.MCP {
		mcp = append(mcp, r.Name)
	}
	for _, r := range got.Plugins {
		plugins = append(plugins, r.Name)
	}
	if strings.Join(skills, ",") != "zz-old,aa-new,mm-new" || strings.Join(mcp, ",") != "zz,aa,mm" || strings.Join(plugins, ",") != "zz,aa" {
		t.Fatalf("order: skills %v mcp %v plugins %v", skills, mcp, plugins)
	}
}

// The record is read as a small regular file, through the Library folder's
// root, opened without blocking and without following a link (final review
// item 10, like the default account's tick file): a pipe, a link or an
// oversized file at its name is no record, and nothing hangs.
func TestNotCarriedReadRefusesPipesLinksAndBigFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, NotCarriedFile)
	read := func() ([]byte, error) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		done := make(chan struct{})
		var b []byte
		go func() { b, err = readNotCarriedFile(root); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the read hung")
		}
		return b, err
	}
	if err := os.WriteFile(p, []byte(`{"accounts":["default"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := read(); err != nil || string(b) != `{"accounts":["default"]}` {
		t.Fatalf("a plain record: %q %v", b, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err == nil {
		if _, err := read(); err == nil {
			t.Fatal("a pipe read as the record")
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Log("no mkfifo:", err)
	}
	other := filepath.Join(dir, "other.json")
	if err := os.WriteFile(other, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, p); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err == nil {
		t.Fatal("a link read as the record")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, maxNotCarriedFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err == nil {
		t.Fatal("an oversized file read as the record")
	}
}

// #435 host review I2: a skills folder that is a named pipe, or holds more
// entries than a listing reads, is refused as a whole with words, not listed
// as empty: the recorded skills count as not addable, never as gone.
func TestNotCarriedSkillsFolderPipeOrOverCapCountsBlocked(t *testing.T) {
	for _, shape := range []string{"pipe", "over the cap"} {
		t.Run(shape, func(t *testing.T) {
			g := notCarriedHost(t)
			if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
				t.Fatal(err)
			}
			skills := filepath.Join(g.h.source, "skills")
			if err := os.RemoveAll(skills); err != nil {
				t.Fatal(err)
			}
			if shape == "pipe" {
				if err := syscall.Mkfifo(skills, 0o644); err != nil {
					t.Skip(err)
				}
			} else {
				if err := os.MkdirAll(skills, 0o755); err != nil {
					t.Fatal(err)
				}
				for i := 0; i <= 4000; i++ {
					if err := os.Mkdir(filepath.Join(skills, "d"+strconv.Itoa(i)), 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
			l, err := g.HostList()
			if err != nil || l.SkillsReason != HostReasonPlace || l.SkillsReasonText == "" || len(l.Skills) != 0 {
				t.Fatalf("the skills folder is not refused with words: %+v %v", l, err)
			}
			if shape == "pipe" && l.SkillsReasonText != fmt.Sprintf(UnsafeFormat, reasonOddFile) {
				t.Errorf("words = %q", l.SkillsReasonText)
			}
			if shape != "pipe" && l.SkillsReasonText != "CuliBox did not add this: the skills folder holds more than 4000 entries, more than CuliBox lists." {
				t.Errorf("words = %q", l.SkillsReasonText)
			}
			c, ok := g.NotCarriedFor("default")
			if !ok || c.Skills != 0 || c.SkillsBlocked != 2 {
				t.Fatalf("counts = %+v %v, want the two recorded skills blocked and none gone", c, ok)
			}
		})
	}
}

// A recorded skill whose folder is now a named pipe is a refused row (with
// words), so it counts as blocked, not gone.
func TestNotCarriedSkillFolderPipeIsARefusedRowAndCountsBlocked(t *testing.T) {
	g := notCarriedHost(t)
	g.skill(t, "pipe-skill", hostSkillBody("pipe-skill"), nil)
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(g.h.source, "skills", "pipe-skill")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(dir, 0o644); err != nil {
		t.Skip(err)
	}
	l, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}
	row := rowByName(t, l.Skills, "pipe-skill", func(r HostRow) string { return r.Name })
	if row.Reason != HostReasonPlace || row.ReasonText != fmt.Sprintf(UnsafeFormat, reasonOddFile) {
		t.Fatalf("row = %+v", row)
	}
	c, ok := g.NotCarriedFor("default")
	// deploy is still addable; "Odd Name" and pipe-skill cannot be added;
	// nothing is gone.
	if !ok || c.Skills != 1 || c.SkillsBlocked != 2 {
		t.Fatalf("counts = %+v %v, want pipe-skill blocked with Odd Name and nothing gone", c, ok)
	}
}

// A single skill folder over the listing cap says the skill file limit, the
// service's own numbers (the default ones here, then set ones), not the
// skills-folder words.
func TestHostListSkillFolderOverTheCapSaysTheSkillLimit(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "ok", hostSkillBody("ok"), nil)
	big := filepath.Join(g.h.source, "skills", "big")
	if err := os.MkdirAll(big, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= 4000; i++ {
		if err := os.Mkdir(filepath.Join(big, "d"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	text := func() string {
		t.Helper()
		l, err := g.HostList()
		if err != nil {
			t.Fatal(err)
		}
		return rowByName(t, l.Skills, "big", func(r HostRow) string { return r.Name }).ReasonText
	}
	if got := text(); got != "This is too large to add (limit: 200 files, 4 MB)." {
		t.Fatalf("text = %q", got)
	}
	g.Service.f.Limits.SkillFiles, g.Service.f.Limits.SkillBytes = 50, 2<<20
	if got := text(); got != "This is too large to add (limit: 50 files, 2 MB)." {
		t.Fatalf("with set limits: %q", got)
	}
}
