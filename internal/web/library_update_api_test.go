package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// updStore is a real Library store whose audit rows go to rec, with the git
// skill x added at commit a (tag v1.0.0) and the version of commit b (tag
// v1.1.0) stored and ready, first seen at seen. It returns the store and when
// the offer is shown.
func updStore(t *testing.T, rec *fakeCredRec, seen time.Time) (*library.Store, time.Time) {
	t.Helper()
	data := t.TempDir()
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
	u := &library.Update{Candidate: b, CandidateTag: "v1.1.0", FirstSeen: seen}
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
	if _, _, err := st.Switch(library.KindSkill, "x", library.SwitchUpdate, b, storeActor, at, library.DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if got := records(); got != want {
		t.Fatalf("an update changed the projects:\n got %s\nwant %s", got, want)
	}
	if _, _, err := st.Switch(library.KindSkill, "x", library.SwitchBack, a, storeActor, at.Add(time.Hour), library.DefaultUpdateWait, true); err != nil {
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
	// A long source is cut, never the versions; the cut is valid UTF-8.
	e.Source.Path = strings.Repeat("é", 150)
	got := libraryUpdateDetail(e)
	if len(got) > libraryMaxDetail || !strings.HasSuffix(got, " @ aaaaaaa to bbbbbbb") || !strings.HasPrefix(got, "github.com/o/r ") || !utf8.ValidString(got) {
		t.Errorf("long detail = %q (%d bytes)", got, len(got))
	}
}
