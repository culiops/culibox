package pastsessions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

const (
	convA = "0123456789ab"
	convB = "ba9876543210"
)

func path(t *testing.T) string { return filepath.Join(t.TempDir(), "past-sessions.json") }

// entry is a valid entry of p, last active n minutes after t0.
func entry(p Place, id string, n int) Entry {
	rt := "box"
	if strings.HasPrefix(string(p), "host:") {
		rt = "host"
	}
	at := t0.Add(time.Duration(n) * time.Minute)
	return Entry{Place: p, AgentSessionID: id, Project: "proj", Cwd: "/home/user/w",
		Runtime: rt, Account: "default", Started: at, LastActivity: at}
}

func count(s *Store, p Place) int {
	n := 0
	for _, e := range s.List() {
		if e.Place == p {
			n++
		}
	}
	return n
}

func has(s *Store, p Place, id string) bool { _, ok := s.Get(p, id); return ok }

func flush(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

func read(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPlaces(t *testing.T) {
	if got := HostPlace("default"); got != "host:default" {
		t.Errorf("HostPlace = %q", got)
	}
	if got := HostPlace(""); got != "host:default" {
		t.Errorf("HostPlace(\"\") = %q", got)
	}
	if got := BoxPlace(convA); got != "box:"+convA {
		t.Errorf("BoxPlace = %q", got)
	}
}

func TestPlaceOwnsItsIds(t *testing.T) {
	s := Open(path(t))
	host, a, b := HostPlace("default"), BoxPlace(convA), BoxPlace(convB)
	s.Put(entry(host, "id-1", 0))
	s.Put(entry(b, "id-2", 0))
	evil := entry(a, "id-1", 5)
	evil.Project = "evil"
	s.Put(evil)
	evil.AgentSessionID = "id-2"
	s.Put(evil)
	s.SetName(a, "id-1", "evil")
	s.MarkSeen(a, "id-1")
	s.Touch(a, "id-1", t0.Add(time.Hour))
	s.Remove(a, "id-2")

	for _, c := range []struct {
		p  Place
		id string
	}{{host, "id-1"}, {b, "id-2"}} {
		e, ok := s.Get(c.p, c.id)
		if !ok || e.Project != "proj" || e.Name != "" || e.Seen || !e.LastActivity.Equal(t0) {
			t.Errorf("%s %s changed: %+v %v", c.p, c.id, e, ok)
		}
	}
}

func TestNewIdEveryPoll(t *testing.T) {
	s := Open(path(t))
	box, other := BoxPlace(convA), HostPlace("default")
	s.Put(entry(other, "keep", -1000))
	for i := range 10 {
		id := fmt.Sprintf("seen-%d", i)
		s.Put(entry(box, id, -500+i))
		s.MarkSeen(box, id)
	}
	for i := range 1000 {
		s.Put(entry(box, fmt.Sprintf("new-%d", i), i))
	}
	if n := count(s, box); n != maxPerPlace {
		t.Errorf("box place holds %d, want %d", n, maxPerPlace)
	}
	for i := range 10 {
		if !has(s, box, fmt.Sprintf("seen-%d", i)) {
			t.Errorf("seen-%d went before never-seen ones", i)
		}
	}
	if !has(s, box, "new-999") || has(s, box, "new-0") {
		t.Error("the oldest never-seen entries did not go first")
	}
	if !has(s, other, "keep") {
		t.Error("another place lost its entry")
	}
}

// An id is known before its file exists: a full place of seen entries must
// still take a new one.
func TestNewEntryKeptInFullSeenPlace(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	for i := range maxPerPlace {
		id := fmt.Sprintf("s-%d", i)
		s.Put(entry(p, id, i))
		s.MarkSeen(p, id)
	}
	s.Put(entry(p, "fresh", 1000))
	if !has(s, p, "fresh") || has(s, p, "s-0") || count(s, p) != maxPerPlace {
		t.Errorf("fresh=%v oldest=%v n=%d", has(s, p, "fresh"), has(s, p, "s-0"), count(s, p))
	}
}

// The bound over all places is paid only by the place that grows.
func TestTotalBoundNeverTakesFromAnotherPlace(t *testing.T) {
	s := Open(path(t))
	// Six full places and one of 200 fill the store; all are older than
	// what comes later.
	var places []Place
	for i := range 7 {
		p := BoxPlace(fmt.Sprintf("%012d", i))
		places = append(places, p)
		n := maxPerPlace
		if i == 6 {
			n = maxEntries - 6*maxPerPlace
		}
		for j := range n {
			s.Put(entry(p, fmt.Sprintf("e-%d", j), j))
		}
	}
	before := map[Place]int{}
	for _, p := range places {
		before[p] = count(s, p)
	}
	grow := places[6]
	for j := range 1000 {
		s.Put(entry(grow, fmt.Sprintf("x-%d", j), 10000+j))
	}
	for _, p := range places {
		if got := count(s, p); got != before[p] {
			t.Errorf("%s: %d entries, had %d", p, got, before[p])
		}
	}
	if n := len(s.List()); n != maxEntries {
		t.Errorf("total %d, want %d", n, maxEntries)
	}
	// A place that starts when the store is full still keeps a few.
	late := HostPlace("default")
	for j := range 100 {
		s.Put(entry(late, fmt.Sprintf("h-%d", j), 20000+j))
	}
	if n := count(s, late); n != minPerPlace {
		t.Errorf("late place holds %d, want %d", n, minPerPlace)
	}
	for _, p := range places {
		if got := count(s, p); got != before[p] {
			t.Errorf("%s: %d entries, had %d", p, got, before[p])
		}
	}
	// What was written loads again as it was.
	flush(t, s)
	if n := len(Open(s.path).List()); n != maxEntries+minPerPlace {
		t.Errorf("reloaded %d, want %d", n, maxEntries+minPerPlace)
	}
}

func TestInvalidPutIgnored(t *testing.T) {
	s := Open(path(t))
	for name, e := range map[string]Entry{
		"no place":        {AgentSessionID: "a", Runtime: "box"},
		"short key":       entry("box:abc", "a", 0),
		"upper key":       entry("box:0123456789AB", "a", 0),
		"other kind":      entry("vm:x", "a", 0),
		"bad account":     entry("host:../x", "a", 0),
		"flag as id":      entry(BoxPlace(convA), "--x", 0),
		"path as id":      entry(BoxPlace(convA), "a/b", 0),
		"huge id":         entry(BoxPlace(convA), strings.Repeat("a", 129), 0),
		"box on host":     {Place: BoxPlace(convA), AgentSessionID: "a", Runtime: "host"},
		"host in a box":   {Place: HostPlace("default"), AgentSessionID: "a", Runtime: "box"},
		"unknown runtime": {Place: HostPlace("default"), AgentSessionID: "a", Runtime: "vm"},
	} {
		s.Put(e)
		if n := len(s.List()); n != 0 {
			t.Errorf("%s: stored", name)
		}
	}
}

func TestReput(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	first := entry(p, "a", 0)
	first.Name = "mine"
	first.Launch = json.RawMessage(`{"v":1}`)
	s.Put(first)
	s.MarkSeen(p, "a")
	next := entry(p, "a", 10)
	next.Project = "other"
	s.Put(next)
	e, _ := s.Get(p, "a")
	if !e.Started.Equal(t0) || e.Name != "mine" || !e.Seen || e.Project != "other" || !e.LastActivity.Equal(next.LastActivity) {
		t.Errorf("got %+v", e)
	}
	// Facts of an older start never describe a newer one.
	if e.Launch != nil {
		t.Errorf("kept old launch facts: %s", e.Launch)
	}
	next.Name = "new name"
	s.Put(next)
	if e, _ := s.Get(p, "a"); e.Name != "new name" {
		t.Errorf("name = %q", e.Name)
	}
	s.SetName(p, "a", "renamed")
	if e, _ := s.Get(p, "a"); e.Name != "renamed" {
		t.Errorf("name = %q", e.Name)
	}
}

func TestCopies(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	e := entry(p, "a", 0)
	e.Options = map[string]any{"m": "x", "l": []any{"one"}}
	e.HostOwnLogin = []string{"github"}
	e.Launch = json.RawMessage(`{"v":1}`)
	s.Put(e)
	spoil := func(e Entry) {
		e.Options["m"] = "spoiled"
		e.Options["l"].([]any)[0] = "spoiled"
		e.HostOwnLogin[0] = "spoiled"
		e.Launch[2] = 'z'
	}
	spoil(e)
	got, _ := s.Get(p, "a")
	spoil(got)
	spoil(s.List()[0])
	got, _ = s.Get(p, "a")
	if got.Options["m"] != "x" || got.Options["l"].([]any)[0] != "one" || got.HostOwnLogin[0] != "github" || string(got.Launch) != `{"v":1}` {
		t.Errorf("a caller changed the store: %+v %s", got, got.Launch)
	}
}

func TestTouch(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	s.Put(entry(p, "a", 0))
	at := func() time.Time { e, _ := s.Get(p, "a"); return e.LastActivity }
	s.Touch(p, "a", t0.Add(59*time.Second))
	if !at().Equal(t0) {
		t.Error("changed twice within a minute")
	}
	s.Touch(p, "a", t0.Add(time.Minute))
	if !at().Equal(t0.Add(time.Minute)) {
		t.Error("not changed after a minute")
	}
	s.Touch(p, "a", t0)
	if !at().Equal(t0.Add(time.Minute)) {
		t.Error("went back in time")
	}
	s.Touch(p, "missing", t0)
	if has(s, p, "missing") {
		t.Error("Touch made an entry")
	}
}

func TestRoundTripAndRemove(t *testing.T) {
	f := path(t)
	s := Open(f)
	if s.Err() != nil {
		t.Fatalf("missing file: %v", s.Err())
	}
	flush(t, s)
	if _, err := os.Stat(f); !os.IsNotExist(err) {
		t.Error("an unchanged store wrote a file")
	}
	p := BoxPlace(convA)
	e := entry(p, "a", 0)
	e.Workspace, e.CloneOf, e.HostOwnActor = "/home/user/w", "src", "you"
	e.Launch = json.RawMessage("{\n  \"permission\": \"auto\"\n}")
	s.Put(e)
	s.Put(entry(p, "b", 1))
	s.Remove(p, "b")
	flush(t, s)
	r := Open(f)
	got, ok := r.Get(p, "a")
	if r.Err() != nil || !ok || has(r, p, "b") {
		t.Fatalf("reload: err=%v ok=%v", r.Err(), ok)
	}
	if got.Workspace != e.Workspace || got.CloneOf != "src" || got.HostOwnActor != "you" || string(got.Launch) != `{"permission":"auto"}` || !got.Started.Equal(t0) {
		t.Errorf("got %+v %s", got, got.Launch)
	}
}

func TestUnreadable(t *testing.T) {
	for name, old := range map[string]string{
		"broken":     `{"version":1,"entries":[`,
		"empty":      ``,
		"no version": `{}`,
		"not json":   `hello`,
	} {
		t.Run(name, func(t *testing.T) {
			f := path(t)
			if err := os.WriteFile(f, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			s := Open(f)
			if s.Err() == nil {
				t.Fatal("Err is nil")
			}
			flush(t, s) // nothing new: the file stays where it is
			if got := read(t, f); string(got) != old {
				t.Fatalf("file changed to %q", got)
			}
			p := HostPlace("default")
			s.Put(entry(p, "a", 0))
			if !has(s, p, "a") {
				t.Fatal("Put/Get do not work in memory")
			}
			flush(t, s)
			if got := read(t, f+".bad"); string(got) != old {
				t.Errorf(".bad = %q", got)
			}
			// A later write must not move the good file over .bad.
			s.Put(entry(p, "b", 0))
			flush(t, s)
			if got := read(t, f+".bad"); string(got) != old {
				t.Errorf(".bad after second write = %q", got)
			}
			if r := Open(f); r.Err() != nil || !has(r, p, "a") || !has(r, p, "b") {
				t.Errorf("reload: %v", r.Err())
			}
		})
	}
}

func TestNewerVersion(t *testing.T) {
	f := path(t)
	old := []byte(`{"version":2,"entries":{"shape":"unknown"}}`)
	if err := os.WriteFile(f, old, 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(f)
	if s.Err() == nil {
		t.Fatal("Err is nil")
	}
	p := HostPlace("default")
	s.Put(entry(p, "a", 0))
	if !has(s, p, "a") {
		t.Fatal("not kept in memory")
	}
	flush(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.Run(ctx)
	if got := read(t, f); !bytes.Equal(got, old) {
		t.Errorf("file changed: %s", got)
	}
	if _, err := os.Stat(f + ".bad"); !os.IsNotExist(err) {
		t.Error("a .bad file appeared")
	}
}

func TestUnknownFieldAndBadEntrySkipped(t *testing.T) {
	f := path(t)
	good := func(id string) string {
		return `{"place":"host:default","agent_session_id":"` + id + `","runtime":"host","extra":{"a":1},"launch":"gone"}`
	}
	body := `{"version":1,"later":true,"launches":{},"entries":[` + strings.Join([]string{
		good("ok-1"),
		`{"place":"nowhere","agent_session_id":"x","runtime":"host"}`,
		`{"place":"host:default","agent_session_id":"../x","runtime":"host"}`,
		`{"place":"host:default","agent_session_id":"x","runtime":"box"}`,
		`{"place":"host:default","agent_session_id":"y","runtime":"host","started":"yesterday"}`,
		`7`,
		`null`,
		good("ok-2"),
	}, ",") + `]}`
	if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(f)
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	p := HostPlace("default")
	if !has(s, p, "ok-1") || !has(s, p, "ok-2") || len(s.List()) != 2 {
		t.Errorf("got %+v", s.List())
	}
}

func TestLoadKeepsPlaceBound(t *testing.T) {
	f := path(t)
	var es []string
	for i := range maxPerPlace + 50 {
		es = append(es, fmt.Sprintf(`{"place":"box:%s","agent_session_id":"i-%d","runtime":"box"}`, convA, i))
	}
	if err := os.WriteFile(f, []byte(`{"version":1,"entries":[`+strings.Join(es, ",")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := len(Open(f).List()); n != maxPerPlace {
		t.Errorf("loaded %d", n)
	}
}

func TestRekey(t *testing.T) {
	s := Open(path(t))
	from, to, other := HostPlace("claude-box"), HostPlace("default"), HostPlace("work")
	s.Put(entry(from, "moves", 0))
	old := entry(from, "both", 9)
	old.Project = "from"
	s.Put(old)
	s.Put(entry(to, "both", 1))
	s.Put(entry(other, "stays", 0))
	s.Rekey(from, to)
	if count(s, from) != 0 || !has(s, to, "moves") || !has(s, other, "stays") {
		t.Errorf("got %+v", s.List())
	}
	if e, _ := s.Get(to, "both"); e.Project != "proj" || e.Place != to {
		t.Errorf("the entry already there did not win: %+v", e)
	}
	// A conversation never crosses between host and box.
	s.Rekey(to, BoxPlace(convA))
	s.Rekey(to, "nowhere")
	s.Rekey(to, to)
	if count(s, to) != 2 {
		t.Errorf("got %+v", s.List())
	}
}

func TestRekeyKeepsPlaceBound(t *testing.T) {
	s := Open(path(t))
	a, b := BoxPlace(convA), BoxPlace(convB)
	for i := range 200 {
		s.Put(entry(a, fmt.Sprintf("a-%d", i), i))
		s.Put(entry(b, fmt.Sprintf("b-%d", i), 1000+i))
	}
	s.Rekey(a, b)
	if count(s, b) != maxPerPlace || has(s, b, "a-0") || !has(s, b, "b-0") {
		t.Errorf("n=%d", count(s, b))
	}
}

func TestLaunchStoredOnce(t *testing.T) {
	f := path(t)
	s := Open(f)
	p := HostPlace("default")
	for _, id := range []string{"a", "b"} {
		e := entry(p, id, 0)
		e.Launch = json.RawMessage(`{"reach":"same-content"}`)
		s.Put(e)
	}
	flush(t, s)
	if n := bytes.Count(read(t, f), []byte("same-content")); n != 1 {
		t.Errorf("launch written %d times", n)
	}
	r := Open(f)
	for _, id := range []string{"a", "b"} {
		if e, _ := r.Get(p, id); string(e.Launch) != `{"reach":"same-content"}` {
			t.Errorf("%s: launch %s", id, e.Launch)
		}
	}
}

func TestMode0600(t *testing.T) {
	f := path(t)
	// A leftover temp file with a wider mode must not pass its mode on.
	if err := os.WriteFile(f+".tmp", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := Open(f)
	s.Put(entry(HostPlace("default"), "a", 0))
	flush(t, s)
	st, err := os.Stat(f)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", st.Mode(), err)
	}
}

func TestFailedWriteIsRetried(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	f := filepath.Join(dir, "past-sessions.json")
	s := Open(f)
	s.Put(entry(HostPlace("default"), "a", 0))
	if s.Flush() == nil {
		t.Fatal("no error for a missing folder")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	if !has(Open(f), HostPlace("default"), "a") {
		t.Error("the change was lost")
	}
}

func TestRunFlushesAtEnd(t *testing.T) {
	f := path(t)
	s := Open(f)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	s.Put(entry(HostPlace("default"), "a", 0))
	cancel()
	<-done
	if !has(Open(f), HostPlace("default"), "a") {
		t.Error("not written")
	}
}

func TestConcurrent(t *testing.T) {
	s := Open(path(t))
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, q := BoxPlace(fmt.Sprintf("%012d", w%3)), HostPlace("default")
			for i := range 50 {
				id := fmt.Sprintf("i-%d", i)
				e := entry(p, id, i)
				e.Options = map[string]any{"a": "b"}
				s.Put(e)
				s.Touch(p, id, t0.Add(time.Hour))
				s.SetName(p, id, "n")
				s.MarkSeen(p, id)
				s.Get(p, id)
				s.List()
				s.Rekey(q, q)
				s.Remove(p, "i-0")
				_ = s.Err()
				if i%10 == 0 {
					if err := s.Flush(); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	wg.Wait()
}
