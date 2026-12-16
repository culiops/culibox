package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/health"
	"github.com/culiops/culibox/internal/library"
)

// updStore is a real Library store whose audit rows go to rec, with the git
// skill x added at commit a (tag v1.0.0) and the version of commit b (tag
// v1.1.0) stored and ready, first seen at seen. It returns the store and when
// the offer is shown.
func updStore(t *testing.T, rec *fakeCredRec, seen time.Time) (*library.Store, time.Time) {
	t.Helper()
	return updStoreIn(t, t.TempDir(), rec, seen)
}

// updStoreIn is updStore with the data root the caller names.
func updStoreIn(t *testing.T, data string, rec *fakeCredRec, seen time.Time) (*library.Store, time.Time) {
	t.Helper()
	st, err := library.Open(data, LibraryAudit(rec), func() time.Time { return seen })
	if err != nil {
		t.Fatal(err)
	}
	stage := func(id, body string) (string, library.Inventory) {
		dir := filepath.Join(data, library.DirName, "staging", id)
		if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: x\ndescription: a skill\n---\n"+body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "scripts", "run.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		inv, err := library.BuildInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		return dir, inv
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	dir, inv := stage("a", "version a")
	e := library.Entry{Name: "x", Kind: library.KindSkill, Origin: library.OriginAdded,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/x", Follows: &library.Follows{Kind: "tag", Name: "v1.0.0"}},
		Version: library.Version{Commit: a, Tag: "v1.0.0", Inventory: &inv}}
	if err := st.Add(e, dir, "web"); err != nil {
		t.Fatal(err)
	}
	dir, inv = stage("b", "version b")
	v := library.Version{Commit: b, Tag: "v1.1.0", Seen: seen, Inventory: &inv}
	if err := st.PlaceVersion(library.KindSkill, "x", a, v, dir); err != nil {
		t.Fatal(err)
	}
	u := &library.Update{Candidate: b, CandidateTag: "v1.1.0", FirstSeen: seen, LastReached: seen.Add(library.DefaultUpdateWait)}
	u.MarkReady(v, library.FetchWant{Ref: "refs/tags/v1.1.0", Object: b, Commit: b, Tag: "v1.1.0", Offer: b})
	if err := st.SetUpdate(library.KindSkill, "x", a, u); err != nil {
		t.Fatal(err)
	}
	return st, seen.Add(library.DefaultUpdateWait)
}

// An update and a go back change the entry only: the projects that turn it
// on keep their records byte for byte, and no project row is written (design
// section 22.2: never an update that silently changes what a project has on).
func TestSwitchNeverTouchesProjects(t *testing.T) {
	g := newLibRig(t)
	g.project(t, "infra-prod", config.LibraryPick{Kind: "skill", Name: "x"}, config.LibraryPick{Kind: "mcp", Name: "grafana"})
	g.project(t, "infra-dev", config.LibraryPick{Kind: "skill", Name: "x"})
	st, at := updStore(t, g.rec, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	records := func() string {
		b, err := json.Marshal(g.fs.m)
		if err != nil {
			t.Fatal(err)
		}
		views, err := json.Marshal(g.pm.All())
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n" + string(views)
	}
	want := records()
	if on := g.pm.LibraryOn()["skill/x"]; len(on) != 2 {
		t.Fatalf("projects with skill/x on = %q, want two", on)
	}
	g.rec.events = nil
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if _, _, err := st.Switch(library.KindSkill, "x", library.SwitchUpdate, b, false, storeActor, at, library.DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if got := records(); got != want {
		t.Fatalf("an update changed the projects:\n got %s\nwant %s", got, want)
	}
	if _, _, err := st.Switch(library.KindSkill, "x", library.SwitchBack, a, false, storeActor, at.Add(time.Hour), library.DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if got := records(); got != want {
		t.Fatalf("a go back changed the projects:\n got %s\nwant %s", got, want)
	}
	// Two rows, both the entry's: <source> @ <from> to <to>.
	wantRows := []struct{ action, detail string }{
		{"updated", "github.com/o/r skills/x @ aaaaaaa (v1.0.0) to bbbbbbb (v1.1.0)"},
		{"went_back", "github.com/o/r skills/x @ bbbbbbb (v1.1.0) to aaaaaaa (v1.0.0)"},
	}
	if len(g.rec.events) != len(wantRows) {
		t.Fatalf("audit rows = %+v", g.rec.events)
	}
	for i, w := range wantRows {
		ev := g.rec.events[i]
		if ev.Action != w.action || ev.Kind != libraryKind || ev.Name != "skill/x" || ev.Actor != storeActor || ev.Detail != w.detail {
			t.Errorf("row %d = %+v, want %s %q", i, ev, w.action, w.detail)
		}
	}
}

func TestLibraryUpdateDetail(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	e := library.Entry{Name: "x", Kind: library.KindSkill, Source: library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/x"},
		Version: library.Version{Commit: b}, Previous: &library.Version{Commit: a, Tag: "v1.0.0"}}
	if got := libraryUpdateDetail(e); got != "github.com/o/r skills/x @ aaaaaaa (v1.0.0) to bbbbbbb" {
		t.Errorf("detail = %q", got)
	}
	// No previous version: the commit gone back from names <from>.
	e.Previous, e.Update = nil, &library.Update{WentBackFrom: a}
	if got := libraryUpdateDetail(e); got != "github.com/o/r skills/x @ aaaaaaa to bbbbbbb" {
		t.Errorf("detail = %q", got)
	}
	// Long tags are cut to 40 bytes each (valid UTF-8), so <from> and <to>
	// always fit whole.
	long := strings.Repeat("v", 30) + strings.Repeat("é", 100)
	e.Previous, e.Update = &library.Version{Commit: a, Tag: long}, nil
	e.Version.Tag = long
	cut := strings.Repeat("v", 30) + strings.Repeat("é", 5)
	got := libraryUpdateDetail(e)
	if want := "github.com/o/r skills/x @ aaaaaaa (" + cut + ") to bbbbbbb (" + cut + ")"; got != want || len(got) > libraryMaxDetail {
		t.Errorf("long tags: detail = %q (%d bytes), want %q", got, len(got), want)
	}
	if !strings.HasSuffix(libraryUpdateDetail(library.Entry{Source: e.Source, Version: library.Version{Commit: b, Tag: strings.Repeat("x", 300)},
		Previous: &library.Version{Commit: a, Tag: strings.Repeat("y", 300)}}), " to bbbbbbb ("+strings.Repeat("x", 40)+")") {
		t.Error("a 300-byte tag cut <to>")
	}
	e.Previous, e.Version.Tag = nil, ""
	e.Update = &library.Update{WentBackFrom: a}
	// A long source is cut, never the versions; the cut is valid UTF-8.
	e.Source.Path = strings.Repeat("é", 150)
	got = libraryUpdateDetail(e)
	if len(got) > libraryMaxDetail || !strings.HasSuffix(got, " @ aaaaaaa to bbbbbbb") || !strings.HasPrefix(got, "github.com/o/r ") || !utf8.ValidString(got) {
		t.Errorf("long detail = %q (%d bytes)", got, len(got))
	}
}

// fakeLibUpdates is the LibraryUpdateService a test scripts: the state of each
// entry by name, and what the view, the switch and the file answer. It records
// its calls. The Library itself is the rig's fakeLibrary (R25).
type fakeLibUpdates struct {
	mu    sync.Mutex
	calls []string
	// kinds is the kind each call was made for, in order.
	kinds []library.Kind

	on     bool
	states map[string]library.State

	view       library.Entry
	viewChange library.Changes
	viewErr    error

	switchRes library.Entry
	switchErr error
	how       library.SwitchKind
	to, actor string
	review    bool

	declineErr                           error
	declineName, declineTo, declineActor string

	file                      []byte
	fileErr                   error
	fileName, fileAt, fileRel string
}

func (f *fakeLibUpdates) note(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeLibUpdates) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeLibUpdates) State(e library.Entry) library.State { return f.states[e.Name] }
func (f *fakeLibUpdates) On() bool                            { return f.on }

func (f *fakeLibUpdates) UpdateView(k library.Kind, name string) (library.Entry, library.Changes, error) {
	f.note("view " + name)
	f.kinds = append(f.kinds, k)
	return f.view, f.viewChange, f.viewErr
}

func (f *fakeLibUpdates) Switch(k library.Kind, name string, how library.SwitchKind, to string, review bool, actor string) (library.Entry, error) {
	f.note(fmt.Sprintf("switch %s %d %s", name, how, to))
	f.kinds = append(f.kinds, k)
	f.how, f.to, f.review, f.actor = how, to, review, actor
	return f.switchRes, f.switchErr
}

func (f *fakeLibUpdates) Decline(k library.Kind, name, to, actor string) error {
	f.note("decline " + name + " " + to)
	f.kinds = append(f.kinds, k)
	f.declineName, f.declineTo, f.declineActor = name, to, actor
	return f.declineErr
}

func (f *fakeLibUpdates) FileAt(k library.Kind, name, commit, rel string) ([]byte, error) {
	f.note("fileat " + name + " " + commit)
	f.kinds = append(f.kinds, k)
	f.fileName, f.fileAt, f.fileRel = name, commit, rel
	return f.file, f.fileErr
}

// updRig is a library rig with the update service wired.
func newUpdRig(t *testing.T) (*libRig, *fakeLibUpdates) {
	t.Helper()
	g := newLibRig(t)
	u := &fakeLibUpdates{on: true, states: map[string]library.State{}}
	g.s.LibraryUpdates = u
	return g, u
}

func commitN(c byte) string { return strings.Repeat(string(c), 40) }

func gitSkill(name string, c byte, tag string) library.Entry {
	return library.Entry{Name: name, Kind: library.KindSkill, Origin: library.OriginAdded,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/" + name, Follows: &library.Follows{Kind: "tag", Name: tag}},
		Version: library.Version{Commit: commitN(c), Tag: tag},
		Added:   &library.Added{At: time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC), By: "web"}}
}

func libListJSON(t *testing.T, g *libRig) map[string]any {
	t.Helper()
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credCookie))
	if w.Code != 200 {
		t.Fatalf("GET /api/library: %d %s", w.Code, w.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func rowOf(t *testing.T, list map[string]any, name string) map[string]any {
	t.Helper()
	for _, r := range list["entries"].([]any) {
		if m := r.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("no row %q in %v", name, list["entries"])
	return nil
}

func TestLibraryListCarriesUpdateState(t *testing.T) {
	g, u := newUpdRig(t)
	seen := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	offerAt := seen.Add(library.DefaultUpdateWait)
	off := gitSkill("off", 'a', "v1.0.0")
	none := gitSkill("none", 'a', "v1.0.0")
	waiting := gitSkill("waiting", 'a', "v1.0.0")
	offer := gitSkill("offer", 'b', "v1.1.0")
	offer.Version.Seen, offer.Version.Since = seen, seen.Add(time.Hour)
	offer.Previous = &library.Version{Commit: commitN('a'), Tag: "v1.0.0", Seen: seen.Add(-time.Hour)}
	blocked := gitSkill("blocked", 'a', "v1.0.0")
	changed := gitSkill("changed", 'a', "v1.0.0")
	lost := gitSkill("lost", 'a', "v1.0.0")
	mcp := library.Entry{Name: "grafana", Kind: library.KindMCP, Origin: library.OriginAdded,
		Source: library.Source{Type: "url", URL: "https://g.example.com/mcp"}}
	g.lib.entries = []library.Entry{
		{Name: "docs", Kind: library.KindSkill, Origin: library.OriginShipped, Source: library.Source{Type: "image"}},
		mcp, off, none, waiting, offer, blocked, changed, lost}
	u.states = map[string]library.State{
		"off":     {State: "off"},
		"none":    {State: "none"},
		"waiting": {State: "waiting", OfferAt: offerAt, To: &library.Version{Commit: commitN('c'), Tag: "v1.2.0", Seen: seen}},
		"offer":   {State: "offer", Review: true, To: &library.Version{Commit: commitN('d'), Tag: "v1.2.0", Seen: seen}},
		"blocked": {State: "blocked", Reason: "symlink", To: &library.Version{Commit: commitN('c'), Seen: seen}},
		"changed": {State: "source_changed"},
		"lost":    {State: "none", Unreachable: true},
	}
	list := libListJSON(t, g)
	if got := list["updates"]; !reflect.DeepEqual(got, map[string]any{"on": true, "offers": float64(1)}) {
		t.Errorf("updates = %v", got)
	}
	state := func(name string) map[string]any {
		m, _ := rowOf(t, list, name)["update"].(map[string]any)
		return m
	}
	for name, want := range map[string]string{"off": "off", "none": "none", "waiting": "waiting", "offer": "offer",
		"blocked": "blocked", "changed": "source_changed", "lost": "none", "docs": "shipped"} {
		if m := state(name); m == nil || m["state"] != want {
			t.Errorf("%s: update = %v, want state %s", name, m, want)
		}
	}
	if _, has := rowOf(t, list, "grafana")["update"]; has {
		t.Error("a url entry carries an update")
	}
	if m := state("docs"); len(m) != 1 {
		t.Errorf("shipped update = %v", m)
	}
	w := state("waiting")
	if w["offer_at"] != offerAt.Format(time.RFC3339) || !reflect.DeepEqual(w["to"], map[string]any{"commit": commitN('c'), "tag": "v1.2.0", "seen": seen.Format(time.RFC3339)}) {
		t.Errorf("waiting = %v", w)
	}
	o := state("offer")
	if o["review"] != true || o["to"].(map[string]any)["commit"] != commitN('d') {
		t.Errorf("offer = %v", o)
	}
	if _, has := state("waiting")["review"]; has {
		t.Error("review on a waiting row")
	}
	// R24: the reason is the phrase only, from the library's one table.
	if b := state("blocked"); b["reason"] != library.BlockedWords("symlink") || b["reason"] == "" {
		t.Errorf("blocked = %v", b)
	}
	// A Blocked key this build does not know (a downgrade, a hand edit) still
	// gives words, the generic refusal ones, never an empty phrase.
	u.states["blocked"] = library.State{State: "blocked", Reason: "from_a_newer_build", To: &library.Version{Commit: commitN('c'), Seen: seen}}
	if b := libListJSON(t, g); rowOf(t, b, "blocked")["update"].(map[string]any)["reason"] != library.RefusedWords {
		t.Errorf("unknown key: update = %v, want reason %q", rowOf(t, b, "blocked")["update"], library.RefusedWords)
	}
	if state("lost")["unreachable"] != true {
		t.Errorf("lost = %v", state("lost"))
	}
	// The version: the stored seen and since; a 1a row (no Update, no Seen)
	// reads the add time.
	ov := rowOf(t, list, "offer")
	if v := ov["version"].(map[string]any); v["seen"] != seen.Format(time.RFC3339) || v["since"] != seen.Add(time.Hour).Format(time.RFC3339) || v["commit"] != commitN('b') {
		t.Errorf("offer version = %v", v)
	}
	if p, _ := ov["previous"].(map[string]any); p["commit"] != commitN('a') || p["tag"] != "v1.0.0" || p["seen"] != seen.Add(-time.Hour).Format(time.RFC3339) {
		t.Errorf("previous = %v", ov["previous"])
	}
	nv := rowOf(t, list, "none")["version"].(map[string]any)
	if nv["seen"] != "2026-11-01T08:00:00Z" {
		t.Errorf("1a row version = %v", nv)
	}
	if _, has := nv["since"]; has {
		t.Errorf("a 1a row has since: %v", nv)
	}
	if _, has := rowOf(t, list, "none")["previous"]; has {
		t.Error("previous on a row with none")
	}
	// With updates not checked the section says so.
	u.on = false
	for name := range u.states {
		u.states[name] = library.State{State: "off"}
	}
	if got := libListJSON(t, g)["updates"]; !reflect.DeepEqual(got, map[string]any{"on": false, "offers": float64(0)}) {
		t.Errorf("updates (off) = %v", got)
	}
}

// Without the update service the list is the 1a list: no updates, no update
// fields.
func TestLibraryListWithoutUpdateService(t *testing.T) {
	g := newLibRig(t)
	g.lib.entries = []library.Entry{gitSkill("x", 'a', "v1.0.0")}
	list := libListJSON(t, g)
	if _, has := list["updates"]; has {
		t.Error("updates without the service")
	}
	r := rowOf(t, list, "x")
	if _, has := r["update"]; has {
		t.Error("update without the service")
	}
	if _, has := r["previous"]; has {
		t.Error("previous without the service")
	}
	if v := r["version"].(map[string]any); v["seen"] != nil {
		t.Errorf("version = %v", v)
	}
}

// 1c-G: "What is new" holds a stranger's script paths and header values, as
// the files of the ready version do, so it takes the same gate (R39): this
// page's cookie on the same origin, never an API token. The refusal is the
// files route's, and it comes before the service is asked, so a token learns
// neither the items nor whether an update is on offer (no_update).
func TestLibraryUpdateViewIsBrowserOnly(t *testing.T) {
	g, u := newUpdRig(t)
	e := gitSkill("x", 'b', "v1.0.0")
	e.Update = &library.Update{Candidate: commitN('c'), CandidateTag: "v1.1.0",
		Ready: &library.Version{Commit: commitN('c'), Tag: "v1.1.0"}, Review: true}
	u.view = e
	u.viewChange = library.Changes{Text: true, Items: []library.Change{{Kind: library.ChangeNewScript, Path: "scripts/run.sh"}}}
	const p = "/api/library/entries/skill/x/update"
	filesPath := "/api/library/entries/skill/x/file?path=SKILL.md&version=" + commitN('c')
	u.file = []byte("version text")
	g.lib.entries = []library.Entry{e}
	// The files route's refusal for the same request, to compare with.
	refusal := func(rq func(path string) *http.Request) string {
		w := do(g.s.handleLibrarySub, rq(filesPath))
		if _, msg := libErr(t, w); w.Code != 403 || msg != libBrowserOnlyMsg {
			t.Fatalf("files route refusal: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	crossSite := func(path string) *http.Request {
		r := storeReq("GET", path, "", "", credCookie)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		return r
	}
	reqs := map[string]func(path string) *http.Request{
		"bearer":         func(path string) *http.Request { return storeReq("GET", path, "", "", credBearer) },
		"bearer, origin": func(path string) *http.Request { return storeReq("GET", path, "", "http://"+host, credBearer) },
		"no credential":  func(path string) *http.Request { return storeReq("GET", path, "", "", credNone) },
		"cross-site":     crossSite,
		"foreign origin": func(path string) *http.Request { return storeReq("GET", path, "", "https://evil.example", credCookie) },
	}
	// An update on offer and none on offer answer a token the same.
	for _, none := range []bool{false, true} {
		if none {
			u.viewErr = library.ErrNoUpdate
		}
		before := len(u.called())
		for name, rq := range reqs {
			w := do(g.s.handleLibrarySub, rq(p))
			if w.Code != 403 || w.Body.String() != refusal(rq) {
				t.Errorf("no update=%v, %s: %d %s", none, name, w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), "scripts/run.sh") || strings.Contains(w.Body.String(), "no_update") {
				t.Errorf("no update=%v, %s: the refusal says too much: %s", none, name, w.Body)
			}
		}
		if len(u.called()) != before {
			t.Errorf("no update=%v: a refused read reached the service: %v", none, u.called()[before:])
		}
	}
	u.viewErr = nil
	// The page's cookie on the same origin, with and without an Origin header
	// (a same-origin GET carries none).
	for name, r := range map[string]*http.Request{
		"cookie, origin": storeReq("GET", p, "", "http://"+host, credCookie),
		"cookie":         storeReq("GET", p, "", "", credCookie),
	} {
		w := do(g.s.handleLibrarySub, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "scripts/run.sh") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// With the cookie, no update on offer is still the coded 409.
	u.viewErr = library.ErrNoUpdate
	if code, _ := libErr(t, g.call("GET", p, "")); code != "no_update" {
		t.Errorf("cookie, no update: %q", code)
	}
}

func TestLibraryUpdateViewItems(t *testing.T) {
	g, u := newUpdRig(t)
	g.project(t, "infra-prod", config.LibraryPick{Kind: "skill", Name: "x"})
	g.project(t, "infra-dev", config.LibraryPick{Kind: "skill", Name: "x"})
	g.project(t, "other", config.LibraryPick{Kind: "skill", Name: "y"})
	seen := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	e := gitSkill("x", 'b', "v1.0.0")
	e.Version.Seen = seen.Add(-48 * time.Hour)
	e.Update = &library.Update{Candidate: commitN('c'), CandidateTag: "v1.1.0", FirstSeen: seen,
		Ready: &library.Version{Commit: commitN('c'), Tag: "v1.1.0", Seen: seen}, Review: true}
	u.view = e
	u.viewChange = library.Changes{Text: true, Items: []library.Change{
		{Kind: library.ChangeNewScript, Path: "scripts/run.sh"},
		{Kind: library.ChangeNewSetting, Key: "allowed-tools", Value: "Bash(git:*)"}}}
	w := g.call("GET", "/api/library/entries/skill/x/update", "")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"from":    map[string]any{"commit": commitN('b'), "tag": "v1.0.0", "seen": seen.Add(-48 * time.Hour).Format(time.RFC3339)},
		"to":      map[string]any{"commit": commitN('c'), "tag": "v1.1.0", "seen": seen.Format(time.RFC3339)},
		"review":  true,
		"text":    true,
		"used_by": []any{"infra-dev", "infra-prod"},
		"items": []any{
			map[string]any{"kind": "new_script", "path": "scripts/run.sh"},
			map[string]any{"kind": "new_setting", "key": "allowed-tools", "value": "Bash(git:*)"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("view =\n%v\nwant\n%v", got, want)
	}
	// Only this page's cookie on the same origin may read it (1c-G, R39): an
	// API token is refused, see TestLibraryUpdateViewIsBrowserOnly.
	if w := do(g.s.handleLibrarySub, storeReq("GET", "/api/library/entries/skill/x/update", "", "", credBearer)); w.Code != 403 {
		t.Errorf("bearer GET: %d", w.Code)
	}
	// The row promised text only (stored Review false) but the comparison
	// made now finds new power: not the update the user was shown.
	u.view.Update.Review = false
	w = g.call("GET", "/api/library/entries/skill/x/update", "")
	if code, msg := libErr(t, w); w.Code != 409 || code != "update_changed" || msg != UpdateChangedText {
		t.Errorf("new power the row did not promise: %d %s", w.Code, w.Body)
	}
	// The view's review is the stored flag, as the row shows it and the POST
	// checks it, even when the comparison made now finds nothing to review: a
	// page that sends the view's value must not meet a 409 loop.
	u.view.Update.Review = true
	u.viewChange = library.Changes{Text: true}
	w = g.call("GET", "/api/library/entries/skill/x/update", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"review":true`) {
		t.Errorf("stored review true, comparison text only: %d %s", w.Code, w.Body)
	}
	u.view.Update.Review = false
	// Text only: no items (an empty list, never null); used_by is the other project's.
	u.viewChange = library.Changes{Text: true}
	w = g.call("GET", "/api/library/entries/skill/y/update", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"items":[]`) || !strings.Contains(w.Body.String(), `"used_by":["other"]`) || !strings.Contains(w.Body.String(), `"review":false`) {
		t.Errorf("text-only view: %d %s", w.Code, w.Body)
	}
	// No update on offer.
	u.viewErr = fmt.Errorf("%w: x", library.ErrNoUpdate)
	w = g.call("GET", "/api/library/entries/skill/x/update", "")
	if code, msg := libErr(t, w); w.Code != 409 || code != "no_update" || msg == "" {
		t.Errorf("no update: %d %s", w.Code, w.Body)
	}
	// Bad route shapes: an mcp kind, a bad name.
	for _, p := range []string{"/api/library/entries/mcp/x/update", "/api/library/entries/skill/..%2fx/update", "/api/library/entries/skill/X/update"} {
		if w := g.call("GET", p, ""); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestLibraryUpdateRoutesNeedTheService(t *testing.T) {
	g := newLibRig(t)
	for _, c := range []struct{ m, p string }{
		{"GET", "/api/library/entries/skill/x/update"},
		{"POST", "/api/library/entries/skill/x/update"},
		{"POST", "/api/library/entries/skill/x/back"},
		{"POST", "/api/library/entries/skill/x/declined"},
		{"GET", "/api/library/entries/skill/x/file?path=SKILL.md&version=" + commitN('a')},
	} {
		if w := g.call(c.m, c.p, `{"to":"`+commitN('a')+`"}`); w.Code != 404 {
			t.Errorf("%s %s without the service: %d", c.m, c.p, w.Code)
		}
	}
}

func TestLibraryUpdatePostBrowserOnly(t *testing.T) {
	g, u := newUpdRig(t)
	body := `{"to":"` + commitN('b') + `"}`
	for _, rt := range []struct{ method, path string }{
		{"POST", "/api/library/entries/skill/x/update"},
		{"POST", "/api/library/entries/skill/x/back"},
		{"POST", "/api/library/entries/skill/x/declined"},
	} {
		reqs := map[string]*http.Request{
			"bearer":         storeReq(rt.method, rt.path, body, "http://"+host, credBearer),
			"no credential":  storeReq(rt.method, rt.path, body, "http://"+host, credNone),
			"foreign origin": storeReq(rt.method, rt.path, body, "https://evil.example", credCookie),
			"no origin":      storeReq(rt.method, rt.path, body, "", credCookie),
		}
		for name, r := range reqs {
			w := do(g.s.handleLibrarySub, r)
			if w.Code != 403 {
				t.Errorf("%s %s (%s): %d %s", rt.method, rt.path, name, w.Code, w.Body)
				continue
			}
			if _, msg := libErr(t, w); msg != libBrowserOnlyMsg {
				t.Errorf("%s %s (%s): message %q", rt.method, rt.path, name, msg)
			}
		}
	}
	// A GET is not a way to switch: the go-back route is POST only; the
	// update route's GET is the read and switches nothing.
	if w := g.call("GET", "/api/library/entries/skill/x/back", ""); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Errorf("GET back: %d allow %q", w.Code, w.Header().Get("Allow"))
	}
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		if w := g.call(m, "/api/library/entries/skill/x/update", "{}"); w.Code != 405 || w.Header().Get("Allow") != "GET, POST" {
			t.Errorf("%s update: %d allow %q", m, w.Code, w.Header().Get("Allow"))
		}
	}
	if w := g.call("GET", "/api/library/entries/skill/x/declined", ""); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Errorf("GET declined: %d allow %q", w.Code, w.Header().Get("Allow"))
	}
	for _, c := range u.called() {
		if strings.HasPrefix(c, "switch") || strings.HasPrefix(c, "decline") {
			t.Fatalf("a refused request switched or recorded: %v", u.called())
		}
	}
	if len(g.rec.events) != 0 {
		t.Fatalf("audit rows: %+v", g.rec.events)
	}
}

func TestLibraryUpdatePostChangedOffer(t *testing.T) {
	g, u := newUpdRig(t)
	u.switchErr = fmt.Errorf("%w: skill x has no such update ready", library.ErrChanged)
	w := g.call("POST", "/api/library/entries/skill/x/update", `{"to":"`+commitN('b')+`"}`)
	if code, msg := libErr(t, w); w.Code != 409 || code != "update_changed" || msg != UpdateChangedText {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if u.how != library.SwitchUpdate || u.to != commitN('b') || u.actor != storeActor || u.review {
		t.Errorf("switch got how=%d to=%q actor=%q review=%v", u.how, u.to, u.actor, u.review)
	}
	// The review the page showed goes to the switch as it was sent.
	for body, want := range map[string]bool{
		`{"to":"` + commitN('b') + `","review":true}`:  true,
		`{"to":"` + commitN('b') + `","review":false}`: false,
		`{"to":"` + commitN('b') + `"}`:                false,
	} {
		u.review = !want
		g.call("POST", "/api/library/entries/skill/x/update", body)
		if u.review != want {
			t.Errorf("body %s: switch got review=%v", body, u.review)
		}
	}
	// The success: the entry, as the list shows it.
	u.switchErr = nil
	e := gitSkill("x", 'b', "v1.1.0")
	e.Previous = &library.Version{Commit: commitN('a'), Tag: "v1.0.0"}
	u.switchRes = e
	u.states["x"] = library.State{State: "none"}
	g.project(t, "infra-prod", config.LibraryPick{Kind: "skill", Name: "x"})
	w = g.call("POST", "/api/library/entries/skill/x/update", `{"to":"`+commitN('b')+`"}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got struct{ Entry map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Entry["name"] != "x" || got.Entry["version"].(map[string]any)["commit"] != commitN('b') ||
		got.Entry["previous"].(map[string]any)["commit"] != commitN('a') ||
		got.Entry["update"].(map[string]any)["state"] != "none" ||
		!reflect.DeepEqual(got.Entry["on_in"], []any{"infra-prod"}) {
		t.Errorf("entry = %v", got.Entry)
	}
	// A bad body.
	for _, body := range []string{``, `{}`, `{"to":""}`, `not json`, `{"to":5}`, `{"to":"` + commitN('b') + `","review":"yes"}`} {
		if w := g.call("POST", "/api/library/entries/skill/x/update", body); w.Code != 400 {
			t.Errorf("body %q: %d %s", body, w.Code, w.Body)
		}
	}
	if len(u.called()) != 5 {
		t.Errorf("a bad body reached the service: %v", u.called())
	}
}

func TestLibraryBackPost(t *testing.T) {
	g, u := newUpdRig(t)
	e := gitSkill("x", 'a', "v1.0.0")
	u.switchRes = e
	u.states["x"] = library.State{State: "none"}
	w := g.call("POST", "/api/library/entries/skill/x/back", `{"to":"`+commitN('a')+`"}`)
	if w.Code != 200 || u.how != library.SwitchBack || u.to != commitN('a') || u.actor != storeActor {
		t.Fatalf("%d %s (how=%d to=%q actor=%q)", w.Code, w.Body, u.how, u.to, u.actor)
	}
	var got struct{ Entry map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Entry["name"] != "x" {
		t.Errorf("entry = %v, %v", got.Entry, err)
	}
	u.switchErr = fmt.Errorf("%w: skill x", library.ErrNoPrevious)
	w = g.call("POST", "/api/library/entries/skill/x/back", `{"to":"`+commitN('a')+`"}`)
	if code, msg := libErr(t, w); w.Code != 409 || code != "no_previous" || msg != NoPreviousText {
		t.Errorf("no previous: %d %s", w.Code, w.Body)
	}
	if w := g.call("POST", "/api/library/entries/skill/x/back", `{}`); w.Code != 400 {
		t.Errorf("no target: %d", w.Code)
	}
}

// Every refusal of the two routes: its status, code and words; the same fixed
// line for everything else.
func TestLibraryUpdateErrorCodes(t *testing.T) {
	g, u := newUpdRig(t)
	for _, c := range []struct {
		err    error
		status int
		code   string
		msg    string
	}{
		{fmt.Errorf("%w: x", library.ErrChanged), 409, "update_changed", UpdateChangedText},
		{fmt.Errorf("%w: x", library.ErrNoPrevious), 409, "no_previous", NoPreviousText},
		{library.ErrNewerFile, 409, "library_newer", libNewerFileMsg},
		{fmt.Errorf("x: %w", library.ErrCorrupt), 409, "library_damaged", libDamagedFileMsg},
		{fmt.Errorf("%w: x", library.ErrShipped), 403, "shipped", libShippedMsg},
		{fmt.Errorf("%w: x", library.ErrNotFound), 404, "not_found", libNotFoundMsg},
		{fmt.Errorf("%w: x", library.ErrNoUpdate), 409, "no_update", UpdateChangedText},
		// A damaged copy wraps the cause (here a not-found), and is matched first.
		{fmt.Errorf("%w: x at abc: %w", library.ErrCopyDamaged, library.ErrNotFound), 500, "copy_damaged", libFailedMsg},
		{fmt.Errorf("%w: x at abc: %w", library.ErrCopyDamaged, library.ErrCorrupt), 500, "copy_damaged", libFailedMsg},
		{errors.New("disk full"), 500, "failed", libFailedMsg},
	} {
		u.switchErr = c.err
		for _, path := range []string{"update", "back"} {
			if c.code == "no_update" && path == "back" || c.code == "update_changed" && path == "back" || c.code == "no_previous" && path == "update" {
				continue
			}
			w := g.call("POST", "/api/library/entries/skill/x/"+path, `{"to":"`+commitN('a')+`"}`)
			if code, msg := libErr(t, w); w.Code != c.status || code != c.code || msg != c.msg {
				t.Errorf("%v on %s: %d %s", c.err, path, w.Code, w.Body)
			}
		}
	}
}

func TestLibraryUpdateErrorsHoldNoGitText(t *testing.T) {
	g, u := newUpdRig(t)
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	// The file route reaches FileAt only for a version the entry keeps.
	g.lib.entries = []library.Entry{gitSkill("x", 'a', "v1.0.0")}
	leak := "fatal: unable to access 'https://github.com/o/r/': Could not resolve host in /home/agent/.local/share/library/tmp/x"
	for _, err := range []error{
		errors.New(leak),
		fmt.Errorf("%w: "+leak, library.ErrCopyDamaged),
		fmt.Errorf("%w: "+leak, library.ErrChanged),
		fmt.Errorf("%w: "+leak, library.ErrNoPrevious),
		fmt.Errorf("%w: "+leak, library.ErrNotFound),
	} {
		u.switchErr, u.viewErr, u.fileErr = err, err, err
		for _, rq := range []struct{ m, p, body string }{
			{"POST", "update", `{"to":"` + commitN('a') + `"}`}, {"POST", "back", `{"to":"` + commitN('a') + `"}`}, {"GET", "update", ""},
			{"GET", "file?path=SKILL.md&version=" + commitN('a'), ""}} {
			w := g.call(rq.m, "/api/library/entries/skill/x/"+rq.p, rq.body)
			for _, bad := range []string{"fatal", "github.com", "/home/agent", "unable", "resolve"} {
				if strings.Contains(w.Body.String(), bad) {
					t.Errorf("%v on %s %s leaks %q: %s", err, rq.m, rq.p, bad, w.Body)
				}
			}
		}
	}
	if !strings.Contains(logged.String(), "fatal: unable to access") {
		t.Errorf("the log does not hold the error: %q", logged.String())
	}
	if !slices.Contains(u.called(), "fileat x "+commitN('a')) {
		t.Errorf("the file route never reached FileAt: %q", u.called())
	}
}

func TestLibraryFileAtVersion(t *testing.T) {
	g, u := newUpdRig(t)
	e := gitSkill("x", 'b', "v1.1.0")
	e.Previous = &library.Version{Commit: commitN('a'), Tag: "v1.0.0"}
	e.Update = &library.Update{Ready: &library.Version{Commit: commitN('c'), Tag: "v1.2.0"}, Candidate: commitN('c'), CandidateTag: "v1.2.0"}
	g.lib.entries = []library.Entry{e}
	g.lib.file = []byte("1a text")
	u.file = []byte("version text")
	path := func(v string) string {
		return "/api/library/entries/skill/x/file?path=scripts/run.sh&version=" + v
	}
	get := func(p string, kind credKind, origin string) *httptest.ResponseRecorder {
		return do(g.s.handleLibrarySub, storeReq("GET", p, "", origin, kind))
	}
	// Absent: 1a's reader, as before.
	if w := get("/api/library/entries/skill/x/file?path=SKILL.md", credBearer, ""); w.Code != 200 || w.Body.String() != "1a text" {
		t.Errorf("no version: %d %s", w.Code, w.Body)
	}
	// Current and previous keep 1a's gate: any authenticated caller.
	for _, c := range []byte{'b', 'a'} {
		for _, kind := range []credKind{credCookie, credBearer} {
			w := get(path(commitN(c)), kind, "")
			if w.Code != 200 || w.Body.String() != "version text" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("version %c kind %v: %d %s", c, kind, w.Code, w.Body)
			}
		}
	}
	if u.fileName != "x" || u.fileRel != "scripts/run.sh" || u.fileAt != commitN('a') {
		t.Errorf("FileAt got %q %q %q", u.fileName, u.fileAt, u.fileRel)
	}
	// The ready version is a stranger's: the staged-file gate, a cookie of this
	// page on the same origin (R39).
	before := len(u.called())
	for name, r := range map[string]*http.Request{
		"bearer":        storeReq("GET", path(commitN('c')), "", "", credBearer),
		"no credential": storeReq("GET", path(commitN('c')), "", "", credNone),
		"cross-site": func() *http.Request {
			r := storeReq("GET", path(commitN('c')), "", "", credCookie)
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			return r
		}(),
		"foreign origin": storeReq("GET", path(commitN('c')), "", "https://evil.example", credCookie),
	} {
		w := do(g.s.handleLibrarySub, r)
		if _, msg := libErr(t, w); w.Code != 403 || msg != libBrowserOnlyMsg {
			t.Errorf("ready, %s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(u.called()) != before {
		t.Errorf("a refused read of the ready version reached the service")
	}
	if w := get(path(commitN('c')), credCookie, ""); w.Code != 200 || w.Body.String() != "version text" {
		t.Errorf("ready, cookie: %d %s", w.Code, w.Body)
	}
	// Any other commit, an empty one, or garbage: 404, with nothing read.
	before = len(u.called())
	for _, v := range []string{commitN('d'), "", "main", "..%2f" + commitN('a'), commitN('a') + "x"} {
		if w := get(path(v), credCookie, ""); w.Code != 404 {
			t.Errorf("version %q: %d %s", v, w.Code, w.Body)
		}
	}
	if len(u.called()) != before {
		t.Errorf("another commit reached the service: %v", u.called()[before:])
	}
	// A path out of the folder: the service says so; 400.
	u.fileErr = fmt.Errorf("%w: %s", library.ErrBadPath, "../x")
	if w := get("/api/library/entries/skill/x/file?path=../x&version="+commitN('b'), credCookie, ""); w.Code != 400 {
		t.Errorf("path escape: %d %s", w.Code, w.Body)
	}
	u.fileErr = library.ErrFileTooLarge
	if w := get(path(commitN('b')), credCookie, ""); w.Code != 413 {
		t.Errorf("too large: %d", w.Code)
	}
	// An entry that is not there.
	if w := get("/api/library/entries/skill/nope/file?path=a&version="+commitN('b'), credCookie, ""); w.Code != 404 {
		t.Errorf("unknown entry: %d", w.Code)
	}
}

func TestHealthCarriesLibrary(t *testing.T) {
	read := func(a *API) map[string]any {
		t.Helper()
		a.Health = health.New(health.Options{DataDir: t.TempDir()})
		rec := httptest.NewRecorder()
		a.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if _, has := read(&API{})["library"]; has {
		t.Error("library present with no Library")
	}
	got := read(&API{LibraryUpdates: func() (bool, int, int, int) { return true, 2, 1, 5 }})["library"]
	if !reflect.DeepEqual(got, map[string]any{"on": true, "offers": float64(2), "look": float64(1), "entries": float64(5)}) {
		t.Errorf("library = %v", got)
	}
	// Off with nothing: the numbers are there (zeros are numbers).
	got = read(&API{LibraryUpdates: func() (bool, int, int, int) { return false, 0, 0, 0 }})["library"]
	if !reflect.DeepEqual(got, map[string]any{"on": false, "offers": float64(0), "look": float64(0), "entries": float64(0)}) {
		t.Errorf("library (off) = %v", got)
	}
}

// The declined route (#446): browser only, a commit in the body, the service
// told with the actor; the answers are the update routes' words.
func TestLibraryDeclinedPost(t *testing.T) {
	g, u := newUpdRig(t)
	w := g.call("POST", "/api/library/entries/skill/x/declined", `{"to":"`+commitN('b')+`"}`)
	if w.Code != 200 || u.declineName != "x" || u.declineTo != commitN('b') || u.declineActor != storeActor {
		t.Fatalf("%d %s (name=%q to=%q actor=%q)", w.Code, w.Body, u.declineName, u.declineTo, u.declineActor)
	}
	// It is not a switch: the service's Switch is never reached.
	if got := u.called(); len(got) != 1 || got[0] != "decline x "+commitN('b') {
		t.Errorf("calls = %v", got)
	}
	// Nothing on offer, no review, another commit: 409 with W37's words.
	for _, err := range []error{
		fmt.Errorf("%w: skill x has no such update on offer with a review", library.ErrChanged),
		fmt.Errorf("%w: skill x", library.ErrNoUpdate),
	} {
		u.declineErr = err
		w = g.call("POST", "/api/library/entries/skill/x/declined", `{"to":"`+commitN('b')+`"}`)
		if code, msg := libErr(t, w); w.Code != 409 || (code != "update_changed" && code != "no_update") || msg != UpdateChangedText {
			t.Errorf("%v: %d %s", err, w.Code, w.Body)
		}
	}
	u.declineErr = fmt.Errorf("%w: x", library.ErrChanged)
	if code, _ := libErr(t, g.call("POST", "/api/library/entries/skill/x/declined", `{"to":"`+commitN('b')+`"}`)); code != "update_changed" {
		t.Errorf("changed: code %q", code)
	}
	for err, status := range map[error]int{
		fmt.Errorf("%w: x", library.ErrShipped):  403,
		fmt.Errorf("%w: x", library.ErrNotFound): 404,
		errors.New("audit down"):                 500,
	} {
		u.declineErr = err
		if w := g.call("POST", "/api/library/entries/skill/x/declined", `{"to":"`+commitN('b')+`"}`); w.Code != status {
			t.Errorf("%v: %d %s", err, w.Code, w.Body)
		}
	}
	// A bad body, an mcp kind and a bad name never reach the service.
	n := len(u.called())
	for _, body := range []string{``, `{}`, `{"to":""}`, `not json`, `{"to":5}`} {
		if w := g.call("POST", "/api/library/entries/skill/x/declined", body); w.Code != 400 {
			t.Errorf("body %q: %d %s", body, w.Code, w.Body)
		}
	}
	for _, p := range []string{"/api/library/entries/mcp/x/declined", "/api/library/entries/skill/..%2fx/declined", "/api/library/entries/skill/X/declined"} {
		if w := g.call("POST", p, `{"to":"`+commitN('b')+`"}`); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if len(u.called()) != n {
		t.Errorf("a refused request reached the service: %v", u.called()[n:])
	}
}

// updAdapter is the LibraryUpdateService over a real store, as cmd/culibox
// wires it, for the tests that look at what the routes write.
type updAdapter struct {
	st  *library.Store
	now time.Time
	on  bool
}

func (a updAdapter) State(e library.Entry) library.State {
	return library.StateOf(e, a.on, a.now, library.DefaultUpdateWait)
}
func (a updAdapter) On() bool { return a.on }
func (a updAdapter) UpdateView(library.Kind, string) (library.Entry, library.Changes, error) {
	return library.Entry{}, library.Changes{}, library.ErrNoUpdate
}
func (a updAdapter) Switch(k library.Kind, name string, how library.SwitchKind, to string, review bool, actor string) (library.Entry, error) {
	_, _, err := a.st.Switch(k, name, how, to, review, actor, a.now, library.DefaultUpdateWait, a.on)
	return library.Entry{}, err
}
func (a updAdapter) Decline(k library.Kind, name, to, actor string) error {
	return a.st.Decline(k, name, to, actor, a.now, library.DefaultUpdateWait, a.on)
}
func (a updAdapter) FileAt(library.Kind, string, string, string) ([]byte, error) {
	return nil, library.ErrNotFound
}

// A close of "What is new" writes one audit row and nothing else: library.json
// stays byte for byte, and the same request for an offer without a review, for
// another commit or for nothing on offer is 409 with no row.
func TestLibraryDeclinedWritesOneRowAndNothingElse(t *testing.T) {
	g := newLibRig(t)
	seen := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	data := t.TempDir()
	st, at := updStoreIn(t, data, g.rec, seen)
	a := updAdapter{st: st, now: at, on: true}
	g.s.LibraryUpdates = a
	file := func() []byte {
		b, err := os.ReadFile(filepath.Join(data, library.DirName, library.FileName))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	before := file()
	g.rec.events = nil
	path := "/api/library/entries/skill/x/declined"
	// updStore's offer is text only (Review false): refused, nothing written.
	if w := g.call("POST", path, `{"to":"`+commitN('b')+`"}`); w.Code != 409 || len(g.rec.events) != 0 {
		t.Fatalf("text-only offer: %d %s rows %+v", w.Code, w.Body, g.rec.events)
	}
	cur, _ := st.Get(library.KindSkill, "x")
	u := *cur.Update
	u.Review = true
	if _, err := st.SetUpdateOf(cur, &u); err != nil {
		t.Fatal(err)
	}
	before = file()
	for _, body := range []string{`{"to":"` + commitN('c') + `"}`, `{"to":"` + commitN('a') + `"}`} {
		w := g.call("POST", path, body)
		if code, msg := libErr(t, w); w.Code != 409 || code != "update_changed" || msg != UpdateChangedText || len(g.rec.events) != 0 {
			t.Fatalf("%s: %d %s rows %+v", body, w.Code, w.Body, g.rec.events)
		}
	}
	a.on = false
	g.s.LibraryUpdates = a
	if w := g.call("POST", path, `{"to":"`+commitN('b')+`"}`); w.Code != 409 || len(g.rec.events) != 0 {
		t.Fatalf("updates off: %d %s rows %+v", w.Code, w.Body, g.rec.events)
	}
	a.on = true
	g.s.LibraryUpdates = a
	w := g.call("POST", path, `{"to":"`+commitN('b')+`"}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(g.rec.events) != 1 {
		t.Fatalf("audit rows = %+v", g.rec.events)
	}
	ev := g.rec.events[0]
	if ev.Action != "declined" || ev.Kind != libraryKind || ev.Name != "skill/x" || ev.Actor != storeActor ||
		ev.Detail != "github.com/o/r skills/x @ aaaaaaa (v1.0.0) to bbbbbbb (v1.1.0)" {
		t.Errorf("row = %+v", ev)
	}
	if !bytes.Equal(file(), before) {
		t.Error("library.json changed")
	}
	if e, _ := st.Get(library.KindSkill, "x"); e.Version.Commit != commitN('a') || e.Update == nil || e.Update.Ready == nil {
		t.Errorf("entry changed: %+v", e)
	}
}
