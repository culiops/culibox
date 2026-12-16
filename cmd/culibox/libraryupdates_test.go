package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// The check starts with the Library and stops within the shutdown bound.
func TestLibraryUpdatesStartStop(t *testing.T) {
	data, state := t.TempDir(), t.TempDir()
	st, svc, _, err := newLibrary(data, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stop := startLibraryUpdates(config.Config{}, st, svc.Fetcher(), t.Logf)
	done := make(chan struct{})
	start := time.Now()
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(retentionStopWait + 5*time.Second):
		t.Fatal("stop did not return")
	}
	if took := time.Since(start); took > retentionStopWait {
		t.Fatalf("stop took %v, more than retentionStopWait", took)
	}
	stop() // twice is harmless
	if libraryUpdatesFirst < time.Minute || libraryUpdatesTick != time.Hour {
		t.Fatalf("first %v, tick %v", libraryUpdatesFirst, libraryUpdatesTick)
	}
}

// awaitShutdown runs StopLibraryUpdates before StopLibrary.
func TestAwaitShutdownStopsLibraryUpdates(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:          func() int { return 0 },
		StopAnalytics:      func() {},
		StopLibraryUpdates: func() { steps = append(steps, "updates") },
		StopLibrary:        func() { steps = append(steps, "library") },
		ShutdownHTTP:       func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "updates,library,http" {
		t.Errorf("steps = %s", got)
	}
}

// libUpdEnv is a real store with the git skill x at commit a and a ready
// version b (a new script), first seen at seen, behind the update adapter.
type libUpdEnv struct {
	u    libraryUpdates
	st   *library.Store
	data string
	now  *time.Time
	on   *bool
	seen time.Time
}

func newLibUpdEnv(t *testing.T) *libUpdEnv {
	t.Helper()
	data := t.TempDir()
	seen := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now := seen
	on := true
	st, err := library.Open(data, nil, func() time.Time { return seen })
	if err != nil {
		t.Fatal(err)
	}
	stage := func(id, body string, script bool) (string, library.Inventory) {
		dir := filepath.Join(data, library.DirName, "staging", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: x\ndescription: a skill\n---\n"+body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if script {
			if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "scripts", "new.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		inv, err := library.BuildInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		return dir, inv
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	dir, inv := stage("a", "version a", false)
	e := library.Entry{Name: "x", Kind: library.KindSkill, Origin: library.OriginAdded,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/x", Follows: &library.Follows{Kind: "tag", Name: "v1.0.0"}},
		Version: library.Version{Commit: a, Tag: "v1.0.0", Inventory: &inv}}
	if err := st.Add(e, dir, "web"); err != nil {
		t.Fatal(err)
	}
	dir, inv = stage("b", "version b", true)
	v := library.Version{Commit: b, Tag: "v1.1.0", Seen: seen, Inventory: &inv}
	if err := st.PlaceVersion(library.KindSkill, "x", a, v, dir); err != nil {
		t.Fatal(err)
	}
	// Review as the daily check sets it: version b adds a script.
	up := &library.Update{Candidate: b, CandidateTag: "v1.1.0", FirstSeen: seen, LastReached: seen.Add(library.DefaultUpdateWait), Review: true}
	up.MarkReady(v, library.FetchWant{Ref: "refs/tags/v1.1.0", Object: b, Commit: b, Tag: "v1.1.0", Offer: b})
	if err := st.SetUpdate(library.KindSkill, "x", a, up); err != nil {
		t.Fatal(err)
	}
	svc := library.NewService(st, library.Fetcher{}, nil, data, nil)
	env := &libUpdEnv{st: st, data: data, now: &now, on: &on, seen: seen}
	env.u = libraryUpdates{st: st, svc: svc, now: func() time.Time { return now }, wait: library.DefaultUpdateWait, on: func() bool { return on }}
	now = seen.Add(library.DefaultUpdateWait)
	return env
}

func TestLibraryUpdatesAdapterView(t *testing.T) {
	env := newLibUpdEnv(t)
	e, ch, err := env.u.UpdateView(library.KindSkill, "x")
	if err != nil {
		t.Fatal(err)
	}
	if e.Update == nil || e.Update.Ready == nil || e.Update.Ready.Commit != strings.Repeat("b", 40) {
		t.Fatalf("entry = %+v", e)
	}
	if !ch.Review() || !ch.Text || len(ch.Items) != 1 || ch.Items[0].Kind != library.ChangeNewScript || ch.Items[0].Path != "scripts/new.sh" {
		t.Errorf("changes = %+v", ch)
	}
	// Before the wait is over, with updates off, shipped and unknown: nothing.
	*env.now = env.seen.Add(library.DefaultUpdateWait - time.Second)
	if _, _, err := env.u.UpdateView(library.KindSkill, "x"); !errors.Is(err, library.ErrNoUpdate) {
		t.Errorf("before the wait: %v", err)
	}
	*env.now = env.seen.Add(library.DefaultUpdateWait)
	*env.on = false
	if _, _, err := env.u.UpdateView(library.KindSkill, "x"); !errors.Is(err, library.ErrNoUpdate) {
		t.Errorf("off: %v", err)
	}
	if st := env.u.State(e); st.State != "off" {
		t.Errorf("state off = %+v", st)
	}
	*env.on = true
	if _, _, err := env.u.UpdateView(library.KindSkill, "nope"); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	if _, _, err := env.u.UpdateView(library.KindSkill, "docs"); err == nil {
		t.Error("a shipped skill has an update view")
	}
}

func TestLibraryUpdatesAdapterSwitchAndFiles(t *testing.T) {
	env := newLibUpdEnv(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	// The ready version is readable before the click, the previous after.
	if got, err := env.u.FileAt(library.KindSkill, "x", b, "scripts/new.sh"); err != nil || string(got) != "#!/bin/sh\n" {
		t.Fatalf("FileAt ready = %q, %v", got, err)
	}
	if _, err := env.u.FileAt(library.KindSkill, "x", strings.Repeat("c", 40), "SKILL.md"); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("FileAt other = %v", err)
	}
	e, err := env.u.Switch(library.KindSkill, "x", library.SwitchUpdate, b, true, "web")
	if err != nil || e.Version.Commit != b || e.Previous == nil || e.Previous.Commit != a {
		t.Fatalf("update: %+v, %v", e, err)
	}
	if _, err := env.u.Switch(library.KindSkill, "x", library.SwitchUpdate, b, true, "web"); !errors.Is(err, library.ErrChanged) {
		t.Errorf("a second update: %v", err)
	}
	if got, err := env.u.FileAt(library.KindSkill, "x", a, "SKILL.md"); err != nil || !strings.Contains(string(got), "version a") {
		t.Errorf("FileAt previous = %q, %v", got, err)
	}
	e, err = env.u.Switch(library.KindSkill, "x", library.SwitchBack, a, false, "web")
	if err != nil || e.Version.Commit != a || e.Previous != nil {
		t.Fatalf("back: %+v, %v", e, err)
	}
	if _, err := env.u.Switch(library.KindSkill, "x", library.SwitchBack, a, false, "web"); !errors.Is(err, library.ErrNoPrevious) {
		t.Errorf("a second go back: %v", err)
	}
}

// Decline (#446) answers the store's: ok for the offer with a review, ErrChanged
// for another commit or when updates are off; it never switches.
func TestLibraryUpdatesAdapterDecline(t *testing.T) {
	env := newLibUpdEnv(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	file := func() string {
		raw, err := os.ReadFile(filepath.Join(env.data, library.DirName, library.FileName))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := file()
	if err := env.u.Decline(library.KindSkill, "x", strings.Repeat("c", 40), "web"); !errors.Is(err, library.ErrChanged) {
		t.Errorf("another commit: %v", err)
	}
	*env.on = false
	if err := env.u.Decline(library.KindSkill, "x", b, "web"); !errors.Is(err, library.ErrChanged) {
		t.Errorf("updates off: %v", err)
	}
	*env.on = true
	if err := env.u.Decline(library.KindSkill, "nope", b, "web"); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	if err := env.u.Decline(library.KindSkill, "x", b, "web"); err != nil {
		t.Fatalf("the offer: %v", err)
	}
	if file() != before {
		t.Error("library.json changed")
	}
	if e, _ := env.st.Get(library.KindSkill, "x"); e.Version.Commit != a || e.Update == nil || e.Update.Ready == nil {
		t.Errorf("entry changed: %+v", e)
	}
}

func TestLibraryUpdatesAdapterHealth(t *testing.T) {
	env := newLibUpdEnv(t)
	// One added git skill with an offer; the shipped skills are not counted.
	if on, offers, look, entries := env.u.Health(); !on || offers != 1 || look != 0 || entries != 1 {
		t.Errorf("Health = %v %d %d %d", on, offers, look, entries)
	}
	// Not reached for a week: it needs a look, and the offer is no longer
	// shown (an offer needs a reached check within library.OfferFresh).
	*env.now = env.seen.Add(library.DefaultUpdateWait + library.UnreachableAfter)
	if _, offers, look, _ := env.u.Health(); offers != 0 || look != 1 {
		t.Errorf("unreachable: offers %d look %d", offers, look)
	}
	*env.on = false
	if on, offers, look, entries := env.u.Health(); on || offers != 0 || look != 0 || entries != 1 {
		t.Errorf("off: %v %d %d %d", on, offers, look, entries)
	}
}

// The one place a version is switched is this adapter: nothing else in the
// module calls Store.Switch outside tests, so no route, timer or box can set a
// skill's version without the user's click (the adapter's two callers are the
// web's browser-only routes). internal/web calls the adapter through its
// interface, and only as s.LibraryUpdates.Switch.
//
// It is a static guard over the source text: it finds calls spelled
// ".Switch(". A method value (f := st.Switch, then f(...)) or a call through
// reflection is not caught; review must catch those.
func TestSwitchIsCalledOnlyFromTheUpdateAdapter(t *testing.T) {
	call := regexp.MustCompile(`\.Switch\(`)
	viaInterface := regexp.MustCompile(`\bs\.LibraryUpdates\.Switch\(`)
	seen := 0
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				if !call.MatchString(line) || strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				switch {
				case filepath.ToSlash(p) == "../../cmd/culibox/libraryupdates.go":
					seen++
				case filepath.ToSlash(p) == "../../internal/web/library_update_api.go" && viaInterface.MatchString(line):
					seen++
				default:
					t.Errorf("%s:%d switches a version outside the update adapter: %s", p, i+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen != 2 {
		t.Errorf("found %d allowed Switch calls, want 2 (the adapter and the web route): the guard looks in the wrong place", seen)
	}
}
