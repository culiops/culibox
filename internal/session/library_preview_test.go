package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// lacking is a prober that resolves every command but the ones named.
type lacking map[string]bool

func (l lacking) Resolves(cmds []string) map[string]bool {
	out := map[string]bool{}
	for _, c := range cmds {
		out[c] = !l[c]
	}
	return out
}

// libEntryCmds are the programs the Library's servers run through the image:
// what the bundle's probe is asked about, so a server whose program the image
// lacks is left out as the real wiring leaves it.
var libEntryCmds = []string{"agentbox-env", "mcp-grafana", "sentry-mcp", "mcp-atlassian"}

// previewRig is a boxed manager over the real bundle provider and the real
// Library resolver: what a spawn does and what the preview says are both read
// from it.
type previewRig struct {
	libRig
	prov    *bundle.Provider
	hostDir string // the host's own config dir, which the bundle copies
	probe   *countingImageProbe
}

func newPreviewRig(t *testing.T, bin string, acct account.Resolved, missing []string, picks []config.LibraryPick, tokens ...config.StaticToken) previewRig {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	mcpFile := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(mcpFile, []byte(`{"mcpServers":{"mine":{"command":"npx","args":["mine"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := &countingImageProbe{everythingResolves: everythingResolves{}}
	// The stored plugins' programs are probed as the wiring probes them
	// (library.PluginCommands), from the rig's Library as it is at each build.
	var r libRig
	bm, err := bundle.New(bundle.Options{Source: src, Root: filepath.Join(dir, "bundle"), MCPFile: mcpFile,
		Prober: &lackingProbe{countingImageProbe: probe, lacks: lacking(setOf(missing))}, EntryCommands: libEntryCmds,
		EntryCommandsFunc: func() []string { return library.PluginCommands(r.lib.entries) }})
	if err != nil {
		t.Fatal(err)
	}
	r = libManager(t, bin, acct, nil, picks, tokens...)
	prov := bundle.NewProvider(bm)
	r.m.SetBundles(prov)
	return previewRig{libRig: r, prov: prov, hostDir: src, probe: probe}
}

func setOf(names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// lackingProbe is countingImageProbe whose image lacks some commands.
type lackingProbe struct {
	*countingImageProbe
	lacks lacking
}

func (p *lackingProbe) Probe(id string, cmds []string) (bundle.ImageFacts, error) {
	return bundle.ImageFacts{Resolves: p.lacks.Resolves(cmds)}, nil
}

func (p *lackingProbe) Resolves(cmds []string) map[string]bool { return p.lacks.Resolves(cmds) }

// pickOwnsRow: the row is about the pick's entry: its own kind, or for a plugin
// pick a row of one of its servers (kind mcp, the plugin as its entry).
func pickOwnsRow(p config.LibraryPick, d bundle.Drop) bool {
	return p.Name == d.Entry && (p.Kind == d.Kind || p.Kind == "plugin" && d.Kind == "mcp")
}

func (r previewRig) hostSkill(t *testing.T, name string) {
	t.Helper()
	dir := filepath.Join(r.hostDir, "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\n---\nHost.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ownsServer: the server n is one of pick p's: its entry's name, or, for a pick
// of several tokens, a name that starts with it.
func ownsServer(p config.LibraryPick, n string) bool {
	return n == p.Name || len(p.Tokens) > 0 && strings.HasPrefix(n, p.Name+"-")
}

// mcpNames is the server names of a preview's loaded servers.
func mcpNames(pv LibraryPreview) []string {
	out := []string{}
	for _, m := range pv.MCP {
		out = append(out, m.Name)
	}
	return out
}

type previewRow struct {
	kind, name, entry, code, host, provider string
	port                                    int
	allowable                               bool
}

func previewRows(ds []bundle.Drop) []previewRow {
	var out []previewRow
	for _, d := range ds {
		out = append(out, previewRow{d.Kind, d.Name, d.Entry, d.Code, d.Host, d.Provider, d.Port, d.Allowable})
	}
	slices.SortFunc(out, func(a, b previewRow) int { return strings.Compare(a.kind+"/"+a.name, b.kind+"/"+b.name) })
	return out
}

// spawnSaw is what the spawn did with the Library picks: the servers its config
// holds that the Library gave, the skills it copied, and the coded drops of the
// Library's own entries.
func (r previewRig) spawnSaw(t *testing.T, s *Session, picks []config.LibraryPick) (mcp, skills []string, drops []bundle.Drop) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(r.folder(s.ID), "mcp.json")); err == nil {
		for n := range r.readLibDoc(t, s.ID) {
			if slices.ContainsFunc(picks, func(p config.LibraryPick) bool {
				return p.Kind == "mcp" && ownsServer(p, n) || p.Kind == "plugin" && strings.HasPrefix(n, library.PluginServerName(p.Name, ""))
			}) {
				mcp = append(mcp, n)
			}
		}
	}
	if ents, err := os.ReadDir(filepath.Join(append([]string{r.folder(s.ID)}, libSkillsAt...)...)); err == nil {
		for _, e := range ents {
			skills = append(skills, e.Name())
		}
	}
	slices.Sort(mcp)
	slices.Sort(skills)
	for _, d := range codedDrops(s.BundleDrops) {
		if slices.ContainsFunc(picks, func(p config.LibraryPick) bool { return pickOwnsRow(p, d) }) {
			drops = append(drops, d)
		}
	}
	return mcp, skills, drops
}

// The preview says what the spawn does: the Library entries a session loads,
// and the coded reasons for those it leaves out. The cases are the spawn's own:
// the reach check, a missing token, a token to choose, a program the image
// lacks, an entry the Library lost, a host skill of the same name (no longer a
// clash), a token entry of the server's name.
func TestPreviewLibraryEqualsSpawn(t *testing.T) {
	custom := grafanaEntry()
	custom.MCP.Args = []string{"--disable-docs"} // its server of the name is not the Library's
	grafana2 := templateToken(t, "grafana", "grafana-two", map[string]string{"url": "https://g2.example.com"})
	sentryProd := templateToken(t, "sentry", "sentry-prod", map[string]string{"region": "us"})
	sentryStaging := templateToken(t, "sentry", "sentry-staging", map[string]string{"region": "us"})
	sentryTwo := config.LibraryPick{Kind: "mcp", Name: "sentry", Tokens: []string{"sentry-prod", "sentry-staging"}}
	for _, tc := range []struct {
		name      string
		bin       string
		acct      account.Resolved
		missing   []string
		picks     []config.LibraryPick
		tokens    []config.StaticToken
		skills    []string // Library skills (added to the Library)
		host      []string // host skills
		wantMCP   []string
		wantSkill []string
		wantCodes map[string]string // kind/name -> code
	}{
		{name: "reach, credential, unknown entry", bin: "claude", acct: account.DefaultResolved(""),
			picks:     []config.LibraryPick{pick("mcp", "grafana"), pick("mcp", "docs-kb"), pick("mcp", "sentry"), pick("mcp", "ghost")},
			tokens:    []config.StaticToken{grafanaTok(t)},
			wantMCP:   []string{"grafana"},
			wantCodes: map[string]string{"mcp/docs-kb": "not_allowed", "mcp/sentry": "credential", "mcp/ghost": "not_in_library"}},
		{name: "a token entry's server of the name replaces the Library's: not loaded, not coded", bin: "claude", acct: account.DefaultResolved(""),
			picks:     []config.LibraryPick{pick("mcp", "grafana"), pick("mcp", "docs-kb")},
			tokens:    []config.StaticToken{custom},
			wantCodes: map[string]string{"mcp/docs-kb": "not_allowed"}},
		{name: "an unbound project has no reach check", bin: "claude", acct: account.DefaultResolved(""),
			picks:   []config.LibraryPick{pick("mcp", "docs-kb")},
			wantMCP: []string{"docs-kb"}},
		{name: "the image lacks the program", bin: "claude", acct: account.DefaultResolved(""), missing: []string{"sentry-mcp"},
			picks:     []config.LibraryPick{pick("mcp", "grafana"), pick("mcp", "sentry")},
			tokens:    []config.StaticToken{grafanaTok(t), sentryTok(t)},
			wantMCP:   []string{"grafana"},
			wantCodes: map[string]string{"mcp/sentry": "image"}},
		{name: "two tokens of the provider", bin: "claude", acct: account.DefaultResolved(""),
			picks:     []config.LibraryPick{pick("mcp", "grafana"), pick("mcp", "docs-kb")},
			tokens:    []config.StaticToken{grafanaTok(t), grafana2},
			wantCodes: map[string]string{"mcp/grafana": "token_choice", "mcp/docs-kb": "not_allowed"}},
		{name: "a pick of two tokens is one server each", bin: "claude", acct: account.DefaultResolved(""),
			picks:   []config.LibraryPick{sentryTwo},
			tokens:  []config.StaticToken{sentryProd, sentryStaging},
			wantMCP: []string{"sentry-prod", "sentry-staging"}},
		{name: "a chosen token that is gone is left out; the other starts", bin: "claude", acct: account.DefaultResolved(""),
			picks:     []config.LibraryPick{{Kind: "mcp", Name: "sentry", Tokens: []string{"sentry-prod", "sentry-gone"}}},
			tokens:    []config.StaticToken{sentryProd, sentryStaging},
			wantMCP:   []string{"sentry-prod"},
			wantCodes: map[string]string{"mcp/sentry-gone": bundle.CodeTokenStale}},
		// Library slice 2 (B5): no host skill reaches a box, so a host
		// skill of the name no longer leaves the Library's out (R7 is gone).
		{name: "a host skill of the name does not clash for an inheriting account", bin: "claude", acct: account.DefaultResolved(""),
			picks:     []config.LibraryPick{pick("skill", "other"), pick("skill", "tf-review")},
			skills:    []string{"tf-review", "other"},
			host:      []string{"tf-review"},
			wantSkill: []string{"other", "tf-review"}},
		{name: "a skill and a server together", bin: "claude", acct: account.DefaultResolved(""),
			picks:     []config.LibraryPick{pick("skill", "other"), pick("mcp", "docs-kb"), pick("skill", "gone")},
			skills:    []string{"other"},
			wantMCP:   []string{"docs-kb"},
			wantSkill: []string{"other"},
			wantCodes: map[string]string{"skill/gone": "not_in_library"}},
		{name: "an account that does not inherit has no clash", bin: "claude", acct: workAccount(false),
			picks:     []config.LibraryPick{pick("skill", "tf-review")},
			skills:    []string{"tf-review"},
			host:      []string{"tf-review"},
			wantSkill: []string{"tf-review"}},
		{name: "an agent with no Library part", bin: "bash", acct: account.DefaultResolved(""),
			picks: []config.LibraryPick{pick("mcp", "docs-kb")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPreviewRig(t, tc.bin, tc.acct, tc.missing, tc.picks, tc.tokens...)
			for _, n := range tc.skills {
				r.addSkill(t, n)
			}
			for _, n := range tc.host {
				r.hostSkill(t, n)
			}
			s := r.spawn(t, "")
			gotMCP, gotSkills, gotDrops := r.spawnSaw(t, s, tc.picks)
			if tc.bin == "bash" {
				gotDrops = nil
			}
			pv, err := PreviewLibrary(r.prov, r.lib, tc.bin, tc.acct, s.Bindings(), tc.picks, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(slices.Sorted(slices.Values(mcpNames(pv))), gotMCP) || !slices.Equal(pv.Skills, gotSkills) {
				t.Fatalf("preview loads mcp %v skills %v; the spawn loaded mcp %v skills %v", pv.MCP, pv.Skills, gotMCP, gotSkills)
			}
			if a, b := previewRows(pv.LeftOut), previewRows(gotDrops); !slices.Equal(a, b) {
				t.Fatalf("preview left out %+v\nspawn left out   %+v", a, b)
			}
			// The expectations themselves, so two empty answers cannot agree by accident.
			if !slices.Equal(slices.Sorted(slices.Values(mcpNames(pv))), tc.wantMCP) || !slices.Equal(pv.Skills, tc.wantSkill) {
				t.Fatalf("preview loads mcp %v skills %v; want %v and %v", pv.MCP, pv.Skills, tc.wantMCP, tc.wantSkill)
			}
			got := map[string]string{}
			for _, d := range pv.LeftOut {
				got[d.Kind+"/"+d.Name] = d.Code
				if d.Kind == "" || d.Code == "" {
					t.Fatalf("a left-out row without kind or code: %+v", d)
				}
			}
			if len(tc.wantCodes) != len(got) {
				t.Fatalf("left out %v, want %v", got, tc.wantCodes)
			}
			for k, v := range tc.wantCodes {
				if got[k] != v {
					t.Fatalf("left out %v, want %v", got, tc.wantCodes)
				}
			}
			// Every row names the Library entry it is about, which for a pick of
			// several tokens is not the server's name (#448).
			for _, m := range pv.MCP {
				if !slices.ContainsFunc(tc.picks, func(p config.LibraryPick) bool { return p.Name == m.Entry && ownsServer(p, m.Name) }) {
					t.Fatalf("loaded server %+v names no pick's entry", m)
				}
			}
			for _, d := range pv.LeftOut {
				if !slices.ContainsFunc(tc.picks, func(p config.LibraryPick) bool { return pickOwnsRow(p, d) }) {
					t.Fatalf("left-out row %+v names no pick's entry", d)
				}
			}
		})
	}
}

// The reach row carries what the screens need to offer "Add to Websites", and a
// credential row names the provider.
func TestPreviewLibraryRowsCarryTheirFacts(t *testing.T) {
	picks := []config.LibraryPick{pick("mcp", "docs-kb"), pick("mcp", "sentry")}
	r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks, grafanaTok(t))
	r.spawn(t, "")
	pv, err := PreviewLibrary(r.prov, r.lib, "claude", account.DefaultResolved(""), config.Bindings{Tokens: []config.StaticToken{grafanaTok(t)}}, picks, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []bundle.Drop{
		{Kind: "mcp", Name: "sentry", Entry: "sentry", Code: bundle.CodeCredential, Provider: "Sentry", Reason: "needs a Sentry token"},
		docsKBDrop,
	}
	if !slices.Equal(pv.LeftOut, want) {
		t.Fatalf("left out %+v\nwant %+v", pv.LeftOut, want)
	}
}

// The preview builds, probes and writes nothing: after one spawn built the
// bundle, any number of previews leave the image lookups, the Library folder
// and the box's folder as they were.
func TestPreviewLibraryNeverProbes(t *testing.T) {
	picks := []config.LibraryPick{pick("mcp", "grafana"), pick("mcp", "docs-kb"), pick("skill", "tf-review")}
	r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks, grafanaTok(t))
	r.addSkill(t, "tf-review")
	s := r.spawn(t, "")
	ids := r.probe.ids.Load()
	before := r.boxFolderEntries(t)
	for range 3 {
		if _, err := PreviewLibrary(r.prov, r.lib, "claude", account.DefaultResolved(""), s.Bindings(), picks, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.probe.ids.Load(); n != ids {
		t.Fatalf("image lookups went from %d to %d", ids, n)
	}
	if after := r.boxFolderEntries(t); !slices.Equal(before, after) {
		t.Fatalf("the box's Library folder went from %q to %q", before, after)
	}
	// Before any bundle was built, a preview builds none either.
	fresh := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks, grafanaTok(t))
	if _, err := PreviewLibrary(fresh.prov, fresh.lib, "claude", account.DefaultResolved(""), config.Bindings{Tokens: []config.StaticToken{grafanaTok(t)}}, picks, true, nil); err != nil {
		t.Fatal(err)
	}
	if n := fresh.probe.ids.Load(); n != 0 {
		t.Fatalf("a preview built the bundle (%d image lookups)", n)
	}
	if got := fresh.boxFolderEntries(t); len(got) != 0 {
		t.Fatalf("a preview wrote %q", got)
	}
}

// With the bundle off the preview composes the Library alone, as the spawn
// does: no image, no host skills, no probe.
func TestPreviewLibraryWithoutABundle(t *testing.T) {
	picks := []config.LibraryPick{pick("mcp", "grafana"), pick("mcp", "docs-kb")}
	r := libManager(t, "claude", account.DefaultResolved(""), nil, picks, grafanaTok(t))
	s := r.spawn(t, "")
	pv, err := PreviewLibrary(nil, r.lib, "claude", account.DefaultResolved(""), s.Bindings(), picks, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	mcp := []string{}
	for n := range r.readLibDoc(t, s.ID) {
		mcp = append(mcp, n)
	}
	if !slices.Equal(slices.Sorted(slices.Values(mcpNames(pv))), slices.Sorted(slices.Values(mcp))) || len(pv.LeftOut) != 1 || pv.LeftOut[0] != docsKBDrop {
		t.Fatalf("preview %+v; the spawn's config holds %v", pv, mcp)
	}
}

// bearerKB is an added remote server that needs the token entry kb-tok.
func bearerKB() library.Entry {
	return library.Entry{Name: "kb", Kind: library.KindMCP, Origin: library.OriginAdded,
		Source: library.Source{Type: "url", URL: "https://kb.example.com/mcp"},
		Needs:  library.Needs{Hosts: []string{"kb.example.com"}, Auth: library.AuthBearer, Token: "kb-tok"},
		Added:  &library.Added{At: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), By: "web"}}
}

// For a Library entry that needs a token, the preview says what the spawn
// does: the pipe loads, or the entry is left out for no token that may go to
// its host, a locked store holding the token, or no broker. The spawn is told
// whether its broker runs.
func TestPreviewLibraryBearerEqualsResolve(t *testing.T) {
	tk := func(v config.KeyRef, eg config.TokenEgress) config.StaticToken {
		return config.StaticToken{Name: "kb-tok", Value: v, Env: []string{"KB_TOKEN"}, Egress: []config.TokenEgress{eg}}
	}
	store := config.KeyRef{Type: "store", ID: "v1"}
	good := config.TokenEgress{Host: "kb.example.com"}
	picks := []config.LibraryPick{pick("mcp", "kb"), pick("mcp", "docs-kb")}
	for _, tc := range []struct {
		name     string
		tokens   []config.StaticToken
		locked   bool
		noBroker bool
		wantCode string // "" loads
	}{
		{name: "loads", tokens: []config.StaticToken{tk(store, good)}},
		{name: "no token", tokens: []config.StaticToken{}, wantCode: bundle.CodeCredential},
		{name: "token without the host", tokens: []config.StaticToken{tk(store, config.TokenEgress{Host: "api.example.com"})}, wantCode: bundle.CodeCredential},
		{name: "token on 8443", tokens: []config.StaticToken{tk(store, config.TokenEgress{Host: "kb.example.com", Port: 8443})}, wantCode: bundle.CodeCredential},
		{name: "token private", tokens: []config.StaticToken{tk(store, config.TokenEgress{Host: "kb.example.com", Private: true})}, wantCode: bundle.CodeCredential},
		{name: "store locked, store value", tokens: []config.StaticToken{tk(store, good)}, locked: true, wantCode: bundle.CodeStoreLocked},
		{name: "store locked, env value", tokens: []config.StaticToken{tk(config.KeyRef{Type: "env", Var: "KB"}, good)}, locked: true},
		{name: "no broker", tokens: []config.StaticToken{tk(store, good)}, noBroker: true, wantCode: bundle.CodeImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks)
			r.lib.mu.Lock()
			r.lib.entries = append(r.lib.entries, bearerKB())
			r.lib.tokens, r.lib.locked = tc.tokens, tc.locked
			r.lib.mu.Unlock()
			if tc.noBroker {
				r.m.SetBroker(nil)
			}
			s := r.spawn(t, "")
			gotMCP, _, gotDrops := r.spawnSaw(t, s, picks)
			r.lib.mu.Lock()
			told := slices.Clone(r.lib.brokers)
			r.lib.mu.Unlock()
			if !slices.Equal(told, []bool{!tc.noBroker}) {
				t.Fatalf("the spawn told Resolve broker %v", told)
			}
			pv, err := PreviewLibrary(r.prov, r.lib, "claude", account.DefaultResolved(""), s.Bindings(), picks, !tc.noBroker, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(slices.Values(mcpNames(pv))); !slices.Equal(got, gotMCP) { // spawnSaw sorts
				t.Fatalf("preview loads %v; the spawn loaded %v", pv.MCP, gotMCP)
			}
			if a, b := previewRows(pv.LeftOut), previewRows(gotDrops); !slices.Equal(a, b) {
				t.Fatalf("preview left out %+v\nspawn left out   %+v", a, b)
			}
			// Remote is the loaded entry that CuliBox reaches with a token: the name and the host, and only when it loads.
			if tc.wantCode == "" {
				if len(pv.Remote) != 1 || pv.Remote[0].Name != "kb" || pv.Remote[0].Host != "kb.example.com" {
					t.Fatalf("remote %+v; want kb on kb.example.com", pv.Remote)
				}
			} else if len(pv.Remote) != 0 {
				t.Fatalf("remote %+v for an entry left out as %s", pv.Remote, tc.wantCode)
			}
			// The expectations themselves. docs-kb (no token, unbound project) loads always.
			if tc.wantCode == "" {
				if !slices.Equal(slices.Sorted(slices.Values(mcpNames(pv))), []string{"docs-kb", "kb"}) || len(pv.LeftOut) != 0 {
					t.Fatalf("preview %+v", pv)
				}
				srv := r.readLibDoc(t, s.ID)["kb"]
				if srv["command"] != "node" || !reflect.DeepEqual(srv["args"], []any{bundle.BoxLibraryDir + "/culibox-mcp.js", "kb"}) {
					t.Fatalf("the session's kb server is %v", srv)
				}
				return
			}
			if !slices.Equal(mcpNames(pv), []string{"docs-kb"}) || len(pv.LeftOut) != 1 || pv.LeftOut[0].Name != "kb" || pv.LeftOut[0].Code != tc.wantCode {
				t.Fatalf("preview %+v; want kb left out as %s", pv, tc.wantCode)
			}
		})
	}
}

// A pick of two tokens on a remote entry is two pipes. The preview says what
// the spawn does, names each server's entry, and a token that is gone is left
// out by its own server's name while the other loads.
func TestPreviewLibraryBearerTwoTokensEqualsResolve(t *testing.T) {
	tk := func(name string) config.StaticToken {
		return config.StaticToken{Name: name, Value: config.KeyRef{Type: "store", ID: "v-" + name}, Env: []string{"KB_TOKEN"},
			Egress: []config.TokenEgress{{Host: "kb.example.com"}}}
	}
	for _, tc := range []struct {
		name     string
		saved    []string
		have     []config.StaticToken
		wantMCP  []string
		wantLeft map[string]string // server name -> code
	}{
		{name: "both load", saved: []string{"kb-tok", "kb-two"}, have: []config.StaticToken{tk("kb-tok"), tk("kb-two")},
			wantMCP: []string{"kb-tok", "kb-two"}},
		{name: "one is gone", saved: []string{"kb-tok", "kb-two"}, have: []config.StaticToken{tk("kb-tok")},
			wantMCP: []string{"kb-tok"}, wantLeft: map[string]string{"kb-two": bundle.CodeTokenStale}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			picks := []config.LibraryPick{{Kind: "mcp", Name: "kb", Tokens: tc.saved}}
			r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks)
			r.lib.mu.Lock()
			r.lib.entries = append(r.lib.entries, bearerKB())
			r.lib.tokens = tc.have
			r.lib.mu.Unlock()
			s := r.spawn(t, "")
			gotMCP, _, gotDrops := r.spawnSaw(t, s, picks)
			pv, err := PreviewLibrary(r.prov, r.lib, "claude", account.DefaultResolved(""), s.Bindings(), picks, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(slices.Values(mcpNames(pv))); !slices.Equal(got, gotMCP) || !slices.Equal(got, tc.wantMCP) {
				t.Fatalf("preview loads %v; the spawn loaded %v; want %v", got, gotMCP, tc.wantMCP)
			}
			if a, b := previewRows(pv.LeftOut), previewRows(gotDrops); !slices.Equal(a, b) {
				t.Fatalf("preview left out %+v\nspawn left out   %+v", a, b)
			}
			for _, m := range pv.MCP {
				if m.Entry != "kb" {
					t.Fatalf("server %+v is not named for its entry kb", m)
				}
			}
			got := map[string]string{}
			for _, d := range pv.LeftOut {
				got[d.Name] = d.Code
				if d.Entry != "kb" {
					t.Fatalf("row %+v is not named for its entry kb", d)
				}
			}
			if !reflect.DeepEqual(got, orEmpty(tc.wantLeft)) {
				t.Fatalf("left out %v; want %v", got, tc.wantLeft)
			}
			if len(pv.Remote) != len(tc.wantMCP) {
				t.Fatalf("remote %+v; want one per loaded server", pv.Remote)
			}
		})
	}
}

func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// Every row the Library gives names the entry, not the server: a two-token
// sentry pick left out at session level (the box has no Library folder, or the
// VM does not share it) shows entry "sentry" for each of its servers.
func TestLibraryDropsOfAMultiTokenPickNameTheEntry(t *testing.T) {
	sentryProd := templateToken(t, "sentry", "sentry-prod", map[string]string{"region": "us"})
	sentryStaging := templateToken(t, "sentry", "sentry-staging", map[string]string{"region": "us"})
	picks := []config.LibraryPick{{Kind: "mcp", Name: "sentry", Tokens: []string{"sentry-prod", "sentry-staging"}}}
	want := func(code, reason string) []bundle.Drop {
		return []bundle.Drop{
			{Kind: "mcp", Name: "sentry-prod", Entry: "sentry", Code: code, Reason: reason},
			{Kind: "mcp", Name: "sentry-staging", Entry: "sentry", Code: code, Reason: reason},
		}
	}
	t.Run("not shared", func(t *testing.T) {
		r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks, sentryProd, sentryStaging)
		r.lib.sessions.Shared = func(string) error { return library.ErrNotShared }
		s := r.spawn(t, "")
		if got := codedDrops(s.BundleDrops); !slices.Equal(got, want(bundle.CodeVMNotShared, bundle.ReasonVMNotShared)) {
			t.Fatalf("drops %+v", got)
		}
	})
	t.Run("not in this box", func(t *testing.T) {
		r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks, sentryProd, sentryStaging)
		r.lib.sessions.Shared = func(string) error { return errors.New("the box VM's folder list cannot be read") }
		s := r.spawn(t, "")
		if got := codedDrops(s.BundleDrops); !slices.Equal(got, want(bundle.CodeImage, bundle.ReasonNotInBox)) {
			t.Fatalf("drops %+v", got)
		}
	})
}

// A row the plain plan (composed with no Library) already holds is not listed a
// second time: the Library's composition carries the same row with its entry,
// and the two are one fact. Here the host's docs-kb server is replaced by a token
// entry's of the name, and the project picks the Library's docs-kb too (#448).
func TestSpawnLibraryRowOfThePlainPlanIsListedOnce(t *testing.T) {
	tok := grafanaEntry()
	tok.MCP = &config.TokenMCP{Server: "docs-kb", Command: "mcp-grafana"}
	for _, fallback := range []bool{false, true} {
		picks := []config.LibraryPick{pick("mcp", "docs-kb")}
		r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks, tok)
		host := filepath.Join(filepath.Dir(r.hostDir), ".claude.json")
		if err := os.WriteFile(host, []byte(`{"mcpServers":{"docs-kb":{"command":"npx","args":["host-docs"]}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		r.boxes.liveWithout = fallback
		s := r.spawn(t, "")
		n := 0
		for _, d := range s.BundleDrops {
			if d.Kind == "mcp" && d.Name == "docs-kb" && strings.HasPrefix(d.Reason, "replaced by token entry") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("fallback=%v: drops = %+v, want the replaced row once", fallback, s.BundleDrops)
		}
	}
}

// The preview says what the spawn does for plugins too: the plugins a session
// copies, the servers they give, and the coded reasons for those left out. A
// plugin whose servers all fail still loads; only the server rows are coded.
func TestPreviewLibraryPluginEqualsSpawn(t *testing.T) {
	oauth := library.ServerRec{Name: "db", Type: "http", Host: "mcp.example.com",
		Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp","oauth":{"clientId":"x"}}`)}
	imageProg := library.ServerRec{Name: "db", Type: "stdio", Command: "acme-db", Config: json.RawMessage(`{"command":"acme-db"}`)}
	for _, tc := range []struct {
		name        string
		bin         string
		acct        account.Resolved
		missing     []string
		picks       []config.LibraryPick
		tokens      []config.StaticToken
		plugins     map[string][]library.ServerRec // plugins added to the Library
		skills      []string
		wantMCP     []string
		wantPlugins []string
		wantSkill   []string
		wantCodes   map[string]string
	}{
		{name: "a plugin with no server", bin: "claude", acct: account.DefaultResolved(""),
			picks: []config.LibraryPick{pick("plugin", "acme")}, plugins: map[string][]library.ServerRec{"acme": nil},
			wantPlugins: []string{"acme"}},
		{name: "a plugin with a file of its own and a remote server", bin: "claude", acct: account.DefaultResolved(""),
			picks: []config.LibraryPick{pick("plugin", "acme")}, plugins: map[string][]library.ServerRec{"acme": {pluginRun(), pluginWeb()}},
			wantPlugins: []string{"acme"}, wantMCP: []string{"plugin_acme_run", "plugin_acme_web"}},
		{name: "the image lacks a program a server runs", bin: "claude", acct: account.DefaultResolved(""), missing: []string{"acme-db"},
			picks: []config.LibraryPick{pick("plugin", "acme")}, plugins: map[string][]library.ServerRec{"acme": {imageProg, pluginRun()}},
			wantPlugins: []string{"acme"}, wantMCP: []string{"plugin_acme_run"}, wantCodes: map[string]string{"mcp/plugin_acme_db": "image"}},
		{name: "the image has the program", bin: "claude", acct: account.DefaultResolved(""),
			picks: []config.LibraryPick{pick("plugin", "acme")}, plugins: map[string][]library.ServerRec{"acme": {imageProg}},
			wantPlugins: []string{"acme"}, wantMCP: []string{"plugin_acme_db"}},
		{name: "a bound project's reach check leaves a remote server out", bin: "claude", acct: account.DefaultResolved(""),
			picks: []config.LibraryPick{pick("plugin", "acme")}, tokens: []config.StaticToken{grafanaTok(t)},
			plugins:     map[string][]library.ServerRec{"acme": {pluginRun(), pluginWeb()}},
			wantPlugins: []string{"acme"}, wantMCP: []string{"plugin_acme_run"}, wantCodes: map[string]string{"mcp/plugin_acme_web": "not_allowed"}},
		{name: "a server that declares oauth", bin: "claude", acct: account.DefaultResolved(""),
			picks: []config.LibraryPick{pick("plugin", "acme")}, plugins: map[string][]library.ServerRec{"acme": {oauth}},
			wantPlugins: []string{"acme"}, wantCodes: map[string]string{"plugin/acme/db": bundle.CodePluginToken}},
		{name: "a plugin the Library lost", bin: "claude", acct: account.DefaultResolved(""),
			picks:     []config.LibraryPick{pick("plugin", "acme"), pick("plugin", "ghost")},
			plugins:   map[string][]library.ServerRec{"acme": nil},
			wantCodes: map[string]string{"plugin/ghost": "not_in_library"}, wantPlugins: []string{"acme"}},
		{name: "a plugin, a skill and a server together", bin: "claude", acct: workAccount(false),
			picks:   []config.LibraryPick{pick("skill", "other"), pick("mcp", "docs-kb"), pick("plugin", "acme")},
			plugins: map[string][]library.ServerRec{"acme": {pluginRun()}}, skills: []string{"other"},
			wantMCP: []string{"docs-kb", "plugin_acme_run"}, wantPlugins: []string{"acme"}, wantSkill: []string{"other"}},
		{name: "an agent with no Library part", bin: "bash", acct: account.DefaultResolved(""),
			picks: []config.LibraryPick{pick("plugin", "acme")}, plugins: map[string][]library.ServerRec{"acme": {pluginRun()}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPreviewRig(t, tc.bin, tc.acct, tc.missing, tc.picks, tc.tokens...)
			for n, recs := range tc.plugins {
				r.addPlugin(t, n, recs...)
			}
			for _, n := range tc.skills {
				r.addSkill(t, n)
			}
			s := r.spawn(t, "")
			gotMCP, gotSkills, gotDrops := r.spawnSaw(t, s, tc.picks)
			// The skills come as the plugin culibox-library (#453): it is
			// there exactly when a skill is, and it is no Library plugin.
			var gotPlugins []string
			skillsPlugin := false
			if ents, err := os.ReadDir(filepath.Join(r.folder(s.ID), "plugins")); err == nil {
				for _, e := range ents {
					if e.Name() == "culibox-library" {
						skillsPlugin = true
						continue
					}
					gotPlugins = append(gotPlugins, e.Name())
				}
			}
			if skillsPlugin != (len(gotSkills) > 0) {
				t.Fatalf("skills plugin %v, skills %v", skillsPlugin, gotSkills)
			}
			if tc.bin == "bash" {
				gotDrops = nil
			}
			pv, err := PreviewLibrary(r.prov, r.lib, tc.bin, tc.acct, s.Bindings(), tc.picks, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			pvMCP := slices.Sorted(slices.Values(mcpNames(pv)))
			if !slices.Equal(pvMCP, gotMCP) || !slices.Equal(pv.Skills, gotSkills) || !slices.Equal(slices.Sorted(slices.Values(pv.Plugins)), gotPlugins) {
				t.Fatalf("preview loads mcp %v skills %v plugins %v; the spawn loaded mcp %v skills %v plugins %v", pvMCP, pv.Skills, pv.Plugins, gotMCP, gotSkills, gotPlugins)
			}
			if a, b := previewRows(pv.LeftOut), previewRows(gotDrops); !slices.Equal(a, b) {
				t.Fatalf("preview left out %+v\nspawn left out   %+v", a, b)
			}
			if !slices.Equal(pvMCP, tc.wantMCP) || !slices.Equal(pv.Skills, tc.wantSkill) || !slices.Equal(gotPlugins, tc.wantPlugins) {
				t.Fatalf("loads mcp %v skills %v plugins %v; want %v %v %v", pvMCP, pv.Skills, gotPlugins, tc.wantMCP, tc.wantSkill, tc.wantPlugins)
			}
			got := map[string]string{}
			for _, d := range pv.LeftOut {
				got[d.Kind+"/"+d.Name] = d.Code
			}
			if !reflect.DeepEqual(got, orEmptyCodes(tc.wantCodes)) {
				t.Fatalf("left out %v, want %v", got, tc.wantCodes)
			}
		})
	}
}

func orEmptyCodes(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// The preview resolves plugins against a folder of the box's Library, so the
// paths of its servers are judged as the spawn's (a file of the copy is not
// probed), and names the plugins it would load.
func TestPreviewLibraryPluginResolvesUnderTheLayoutsFolder(t *testing.T) {
	picks := []config.LibraryPick{pick("plugin", "acme")}
	r := newPreviewRig(t, "claude", account.DefaultResolved(""), nil, picks)
	r.addPlugin(t, "acme", pluginRun())
	pv, err := PreviewLibrary(r.prov, r.lib, "claude", account.DefaultResolved(""), config.Bindings{}, picks, true, nil)
	if err != nil || !slices.Equal(pv.Plugins, []string{"acme"}) {
		t.Fatalf("%+v, %v", pv, err)
	}
	if len(r.lib.pluginsAts) == 0 || !strings.HasPrefix(r.lib.pluginsAts[len(r.lib.pluginsAts)-1], bundle.BoxLibraryDir+"/") {
		t.Fatalf("Resolve's plugins folder: %q", r.lib.pluginsAts)
	}
}

// A plugin's server is a preview row that says it is the plugin's, loaded or
// left out at compose time, so a screen draws it under the plugin. A
// stand-alone entry's server is never one, even when its name looks like a
// plugin server's (plugin_<plugin>_<server>) and no plugin brings it.
func TestPreviewLibraryMarksPluginServers(t *testing.T) {
	acct := account.DefaultResolved("")
	lookalike := library.Entry{Name: "plugin_x_y", Kind: library.KindMCP, Origin: library.OriginAdded,
		Source: library.Source{Type: "url", URL: "https://x-y.example.com/mcp"}}
	t.Run("loaded", func(t *testing.T) {
		picks := []config.LibraryPick{pick("plugin", "acme"), pick("mcp", "docs-kb"), pick("mcp", "plugin_x_y")}
		r := newPreviewRig(t, "claude", acct, nil, picks)
		r.addPlugin(t, "acme", pluginRun())
		r.lib.entries = append(r.lib.entries, lookalike)
		pv, err := PreviewLibrary(r.prov, r.lib, "claude", acct, config.Bindings{}, picks, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]LibraryPreviewMCP{}
		for _, m := range pv.MCP {
			got[m.Name] = m
		}
		for want, name := range map[LibraryPreviewMCP]string{
			{Name: "plugin_acme_run", Entry: "acme", Plugin: true}: "plugin_acme_run",
			{Name: "docs-kb", Entry: "docs-kb"}:                    "docs-kb",
			{Name: "plugin_x_y", Entry: "plugin_x_y"}:              "plugin_x_y",
		} {
			if got[name] != want {
				t.Errorf("row %q is %+v, want %+v (all %+v)", name, got[name], want, pv.MCP)
			}
		}
	})
	t.Run("left out at compose time", func(t *testing.T) {
		imageProg := library.ServerRec{Name: "db", Type: "stdio", Command: "acme-db", Config: json.RawMessage(`{"command":"acme-db"}`)}
		picks := []config.LibraryPick{pick("plugin", "acme")}
		r := newPreviewRig(t, "claude", acct, []string{"acme-db"}, picks)
		r.addPlugin(t, "acme", imageProg, pluginRun())
		s := r.spawn(t, "") // the preview reads the programs the last bundle's probe found
		pv, err := PreviewLibrary(r.prov, r.lib, "claude", acct, s.Bindings(), picks, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		var db *bundle.Drop
		for i, d := range pv.LeftOut {
			if d.Name == "plugin_acme_db" {
				db = &pv.LeftOut[i]
			}
		}
		if db == nil || db.Kind != "mcp" || db.Entry != "acme" || db.Code != "image" || !pv.OwnsServer(db.Name, db.Entry) {
			t.Fatalf("left out %+v; want the plugin's server as a kind mcp drop the preview owns", pv.LeftOut)
		}
		if pv.OwnsServer("plugin_acme_db", "other") || pv.OwnsServer("docs-kb", "docs-kb") {
			t.Error("OwnsServer is true for a row that is not the plugin's")
		}
	})
	t.Run("a look-alike stand-alone entry left out is not the plugin's", func(t *testing.T) {
		picks := []config.LibraryPick{pick("plugin", "acme"), pick("mcp", "plugin_x_y")}
		r := newPreviewRig(t, "claude", acct, nil, picks, grafanaTok(t))
		r.addPlugin(t, "acme", pluginRun())
		r.lib.entries = append(r.lib.entries, library.Entry{Name: "plugin_x_y", Kind: library.KindMCP, Origin: library.OriginAdded,
			Source: library.Source{Type: "url", URL: "https://x-y.example.com/mcp"}})
		s := r.spawn(t, "")
		pv, err := PreviewLibrary(r.prov, r.lib, "claude", acct, s.Bindings(), picks, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range pv.LeftOut {
			if d.Name == "plugin_x_y" {
				found = true
				if pv.OwnsServer(d.Name, d.Entry) {
					t.Errorf("stand-alone drop %+v is marked as a plugin's", d)
				}
			}
		}
		if !found {
			t.Fatalf("the look-alike was not left out (not_allowed under the binding); left out %+v", pv.LeftOut)
		}
	})
}
