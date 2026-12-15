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
		// Final review M7: a skill whose header name is not its folder's
		// keeps the folder name beside it (a name, no path).
		SkillFolders: map[string]string{"Odd Name": "odd"},
		MCP:          []string{"local", "web"},
		Plugins:      []string{"quiet"},
		At:           rec.At,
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

// Final review I1: a skills folder already refused at the first start (here a
// link out of the home: the bundle before the trim followed it, so boxes had
// those skills) lists no skill to record. The record notes that the folder was
// refused, names only, and New session counts at least one skill it cannot
// add while the folder stays refused. Once the folder is readable its skills
// count (they are what was carried) until each is added, and none once it is
// gone. A record written before the note counts as before.
func TestNotCarriedSkillsFolderRefusedAtRecordCountsBlocked(t *testing.T) {
	g := newHostSvc(t)
	skills := filepath.Join(g.h.source, "skills")
	if err := os.RemoveAll(skills); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(g.h.home), "elsewhere", "skills")
	for _, n := range []string{"deploy", "notes"} {
		p := filepath.Join(outside, n, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(hostSkillBody(n)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, skills); err != nil {
		t.Fatal(err)
	}
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	b, rec := readNotCarried(t, g)
	if !rec.SkillsFolderRefused || len(rec.Skills) != 0 || strings.Contains(string(b), outside) {
		t.Fatalf("record = %s", b)
	}
	counts := func() NotCarriedCounts {
		t.Helper()
		c, ok := g.NotCarriedFor("default")
		if !ok {
			t.Fatal("default is in the record")
		}
		return c
	}
	if c := counts(); c != (NotCarriedCounts{SkillsBlocked: 1}) {
		t.Fatalf("with the folder still refused: %+v, want one skill not addable", c)
	}
	// The folder made readable: its skills are what was carried.
	if err := os.Remove(skills); err != nil {
		t.Fatal(err)
	}
	g.skill(t, "deploy", hostSkillBody("deploy"), nil)
	g.skill(t, "notes", hostSkillBody("notes"), nil)
	if c := counts(); c != (NotCarriedCounts{Skills: 2}) {
		t.Fatalf("with the folder readable: %+v", c)
	}
	g.storeSkill(t, "deploy")
	g.storeSkill(t, "notes")
	if c := counts(); c != (NotCarriedCounts{}) {
		t.Fatalf("with both added: %+v", c)
	}
	g.st.Remove(KindSkill, "notes", "tester")
	if err := os.RemoveAll(skills); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c != (NotCarriedCounts{}) {
		t.Fatalf("with the folder gone: %+v", c)
	}

	// A record of an earlier build, without the note, counts as before.
	old := `{"accounts":["default"],"skills":[],"mcp":[],"plugins":[],"at":"2026-12-15T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(g.Service.libDir, NotCarriedFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, skills); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c != (NotCarriedCounts{}) {
		t.Fatalf("an old record: %+v", c)
	}
}

// Final review I2: an MCP file or an installed plugins list that is there but
// cannot be read lists nothing, with one reason for its group (the way the
// skills folder's shows), and the recorded servers and plugins count as not
// addable, never as gone, until the Library holds each by name.
func TestNotCarriedMCPFileOrPluginListUnreadableCountsBlocked(t *testing.T) {
	g := notCarriedHost(t)
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	g.h.write(t, ".claude.json", `{"mcpServers":`)
	list := filepath.Join(g.h.source, "plugins", "installed_plugins.json")
	if err := os.Rename(list, list+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(list+"-real", list); err != nil {
		t.Fatal(err)
	}
	l, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}
	if len(l.MCP) != 0 || l.MCPReason != HostReasonUnreadable ||
		l.MCPReasonText != "CuliBox could not read ~/.claude.json, so nothing in it is listed." {
		t.Fatalf("mcp = %+v, reason %q %q", l.MCP, l.MCPReason, l.MCPReasonText)
	}
	if len(l.Plugins) != 0 || l.PluginsReason != HostReasonUnreadable ||
		l.PluginsReasonText != "CuliBox could not read ~/.claude/plugins/installed_plugins.json, so nothing in it is listed." {
		t.Fatalf("plugins = %+v, reason %q %q", l.Plugins, l.PluginsReason, l.PluginsReasonText)
	}
	counts := func() NotCarriedCounts {
		t.Helper()
		c, ok := g.NotCarriedFor("default")
		if !ok {
			t.Fatal("default is in the record")
		}
		return c
	}
	// Recorded: local and web, quiet; the skills count as before.
	if c := counts(); c != (NotCarriedCounts{Skills: 1, SkillsBlocked: 1, MCPBlocked: 2, PluginsBlocked: 1}) {
		t.Fatalf("counts = %+v", c)
	}
	if err := g.st.Add(mcpEntry("web"), "", "tester"); err != nil {
		t.Fatal(err)
	}
	g.storePlugin(t, "quiet")
	if c := counts(); c != (NotCarriedCounts{Skills: 1, SkillsBlocked: 1, MCPBlocked: 1}) {
		t.Fatalf("with web and quiet in the Library: %+v", c)
	}
	// Readable again: the rows decide, as before; gone means gone.
	if err := os.Remove(g.h.mcp); err != nil {
		t.Fatal(err)
	}
	if l, err := g.HostList(); err != nil || l.MCPReason != "" || l.MCPReasonText != "" {
		t.Fatalf("no MCP file is no reason: %+v %v", l, err)
	}
	if c := counts(); c != (NotCarriedCounts{Skills: 1, SkillsBlocked: 1}) {
		t.Fatalf("with the MCP file gone: %+v", c)
	}
}

// Final review M7: a skill is recorded by its SKILL.md header name when it
// could be ticked and by its folder name when it was refused. A skill that
// changes state between the record and the count still counts: a recorded
// name matches a row by its name or by its folder's.
func TestNotCarriedSkillMatchesByHeaderOrFolderName(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "fold", hostSkillBody("header-name"), nil)
	outside := filepath.Join(filepath.Dir(g.h.home), "elsewhere", "linked")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte(hostSkillBody("later-name")), 0o644); err != nil {
		t.Fatal(err)
	}
	g.h.link(t, ".claude/skills/linked", outside)
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	_, rec := readNotCarried(t, g)
	if !reflect.DeepEqual(rec.Skills, []string{"header-name", "linked"}) ||
		!reflect.DeepEqual(rec.SkillFolders, map[string]string{"header-name": "fold"}) {
		t.Fatalf("record = %+v", rec)
	}
	counts := func() NotCarriedCounts {
		t.Helper()
		c, ok := g.NotCarriedFor("default")
		if !ok {
			t.Fatal("default is in the record")
		}
		return c
	}
	if c := counts(); c != (NotCarriedCounts{Skills: 1, SkillsBlocked: 1}) {
		t.Fatalf("counts = %+v", c)
	}
	// Both change state: the tickable one becomes a link out of the home
	// (listed by its folder name), the refused one a plain folder (listed by
	// its header name).
	fold := filepath.Join(g.h.source, "skills", "fold")
	if err := os.Rename(fold, filepath.Join(filepath.Dir(g.h.home), "elsewhere", "fold")); err != nil {
		t.Fatal(err)
	}
	g.h.link(t, ".claude/skills/fold", filepath.Join(filepath.Dir(g.h.home), "elsewhere", "fold"))
	if err := os.Remove(filepath.Join(g.h.source, "skills", "linked")); err != nil {
		t.Fatal(err)
	}
	g.skill(t, "linked", hostSkillBody("later-name"), nil)
	l, err := g.HostList()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, r := range l.Skills {
		names[r.Name] = r.Reason
	}
	if !reflect.DeepEqual(names, map[string]string{"fold": HostReasonPlace, "later-name": ""}) {
		t.Fatalf("rows = %+v", l.Skills)
	}
	if c := counts(); c != (NotCarriedCounts{Skills: 1, SkillsBlocked: 1}) {
		t.Fatalf("after both changed state: %+v, want neither counted as gone", c)
	}
}

// Round 3 F1 (RW9): an MCP file or an installed plugins list that cannot be
// read at the first start records no names, so it records that it was
// refused (names-only, only with accounts), the way the skills folder does.
// While it stays unreadable at least one item of its kind counts as not
// addable; once it is readable every server the bundle's MCP rules kept, and
// every installed plugin, counts as recorded, as the skills folder's rows do;
// it counts nothing once the file is gone.
func TestNotCarriedMCPFileOrPluginListRefusedAtRecordCountsBlocked(t *testing.T) {
	g := newHostSvc(t)
	g.h.write(t, ".claude.json", `{"mcpServers":`)
	g.h.write(t, ".claude/plugins/installed_plugins.json", `{"plugins":`)
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	b, rec := readNotCarried(t, g)
	if !rec.MCPFileRefused || !rec.PluginsListRefused || len(rec.MCP) != 0 || len(rec.Plugins) != 0 ||
		strings.Contains(string(b), g.h.home) {
		t.Fatalf("record = %s", b)
	}
	counts := func() NotCarriedCounts {
		t.Helper()
		c, ok := g.NotCarriedFor("default")
		if !ok {
			t.Fatal("default is in the record")
		}
		return c
	}
	if c := counts(); c != (NotCarriedCounts{MCPBlocked: 1, PluginsBlocked: 1}) {
		t.Fatalf("with both still unreadable: %+v, want one of each not addable", c)
	}

	// Both made readable: web is addable, local is a program, envy was never
	// carried (the bundle's rules refused it), quiet is one plugin.
	g.h.write(t, ".claude.json", `{"mcpServers":{
		"web":   {"type":"http","url":"https://mcp.example.com/mcp"},
		"local": {"command":"npx","args":["-y","pkg"]},
		"envy":  {"url":"https://e.example.com/","env":{"K":"env-value-here"}}
	}}`)
	g.h.plugins(t, installed(map[string]string{"quiet@mk": "/x/plugins/cache/mk/quiet/1.0"}), knownClean)
	g.plugin(t, "quiet", map[string]string{".claude-plugin/plugin.json": `{"name":"quiet"}`})
	if c := counts(); c != (NotCarriedCounts{MCP: 1, MCPBlocked: 1, Plugins: 1}) {
		t.Fatalf("with both readable: %+v", c)
	}
	if err := g.st.Add(mcpEntry("web"), "", "tester"); err != nil {
		t.Fatal(err)
	}
	g.storePlugin(t, "quiet")
	if c := counts(); c != (NotCarriedCounts{MCPBlocked: 1}) {
		t.Fatalf("with web and quiet added: %+v", c)
	}
	// Gone is gone.
	if err := os.Remove(g.h.mcp); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(g.h.source, "plugins", "installed_plugins.json")); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c != (NotCarriedCounts{}) {
		t.Fatalf("with both files gone: %+v", c)
	}

	// A record of the build before this round (no notes) counts as before.
	old := `{"accounts":["default"],"skills":[],"mcp":[],"plugins":[],"at":"2026-12-15T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(g.Service.libDir, NotCarriedFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	g.h.write(t, ".claude.json", `{"mcpServers":`)
	g.h.write(t, ".claude/plugins/installed_plugins.json", `{"plugins":`)
	if c := counts(); c != (NotCarriedCounts{}) {
		t.Fatalf("an old record: %+v", c)
	}
}

// The notes are written only when an account inherited (nothing was carried
// otherwise).
func TestNotCarriedUnreadableFilesAreNotNotedWithoutAccounts(t *testing.T) {
	g := newHostSvc(t)
	g.h.write(t, ".claude.json", `{"mcpServers":`)
	g.h.write(t, ".claude/plugins/installed_plugins.json", `{"plugins":`)
	if _, err := g.RecordNotCarried(nil); err != nil {
		t.Fatal(err)
	}
	if b, rec := readNotCarried(t, g); rec.MCPFileRefused || rec.PluginsListRefused || strings.Contains(string(b), "refused") {
		t.Fatalf("record = %s", b)
	}
}

// Round 3 F2: a recorded skill that has a recorded folder matches a row by its
// name and its folder by the row's folder only. Two skills whose header names
// and folder names cross (the index keys a row under both) never borrow each
// other's row.
func TestNotCarriedCrossedSkillNamesDoNotBorrowEachOthersRow(t *testing.T) {
	g := newHostSvc(t)
	g.skill(t, "beta", hostSkillBody("alpha"), nil) // header alpha, folder beta
	g.skill(t, "alpha", hostSkillBody("beta"), nil) // header beta, folder alpha
	if _, err := g.RecordNotCarried([]string{"default"}); err != nil {
		t.Fatal(err)
	}
	_, rec := readNotCarried(t, g)
	if !reflect.DeepEqual(rec.Skills, []string{"alpha", "beta"}) ||
		!reflect.DeepEqual(rec.SkillFolders, map[string]string{"alpha": "beta", "beta": "alpha"}) {
		t.Fatalf("record = %+v", rec)
	}
	counts := func() NotCarriedCounts {
		t.Helper()
		c, ok := g.NotCarriedFor("default")
		if !ok {
			t.Fatal("default is in the record")
		}
		return c
	}
	if c := counts(); c != (NotCarriedCounts{Skills: 2}) {
		t.Fatalf("counts = %+v", c)
	}
	// The skill recorded as alpha (folder beta) leaves this machine: only the
	// other one is left, not both through the crossed names.
	if err := os.RemoveAll(filepath.Join(g.h.source, "skills", "beta")); err != nil {
		t.Fatal(err)
	}
	if c := counts(); c != (NotCarriedCounts{Skills: 1}) {
		t.Fatalf("after alpha left: %+v, want 1", c)
	}
	// The Library takes the one left (beta): nothing is open.
	g.storeSkill(t, "beta")
	if c := counts(); c != (NotCarriedCounts{}) {
		t.Fatalf("after beta was added: %+v", c)
	}
}

// A record written before skill_folders was kept (and before the refused-file
// notes) names a skill by its header name or by its folder; either spelling
// still finds the skill's row, because without the folders the match crosses.
func TestNotCarriedOldRecordWithoutSkillFoldersCountsByNameOrFolder(t *testing.T) {
	for _, tc := range []struct{ label, recorded string }{
		{"header name", "header-name"},
		{"folder name", "fold"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			g := newHostSvc(t)
			g.skill(t, "fold", hostSkillBody("header-name"), nil) // header differs from folder
			old := `{"accounts":["default"],"skills":["` + tc.recorded + `"],"mcp":[],"plugins":[],"at":"2026-01-01T00:00:00Z"}`
			if strings.Contains(old, "skill_folders") || strings.Contains(old, "_refused") {
				t.Fatalf("not an old record: %s", old)
			}
			if err := os.WriteFile(filepath.Join(g.Service.libDir, NotCarriedFile), []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			c, ok := g.NotCarriedFor("default")
			if !ok {
				t.Fatal("default is in the record")
			}
			if c != (NotCarriedCounts{Skills: 1}) {
				t.Fatalf("counts = %+v, want Skills 1 and nothing blocked", c)
			}
		})
	}
}
