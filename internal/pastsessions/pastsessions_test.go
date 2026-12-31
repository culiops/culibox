package pastsessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

func fill(s *Store, p Place, prefix string, n, minute int) {
	for j := range n {
		s.Put(entry(p, fmt.Sprintf("%s-%d", prefix, j), minute+j))
	}
}

func numbered(i int) Place { return BoxPlace(fmt.Sprintf("%012d", i)) }

// Over the total bound the largest place pays, so a small one never loses to a
// large one.
func TestTotalBoundNeverTakesFromAnotherPlace(t *testing.T) {
	s := Open(path(t))
	for i := range 6 {
		fill(s, numbered(i), "e", maxPerPlace, 0)
	}
	small := HostPlace("default")
	fill(s, small, "h", 10, -5000) // the oldest of all
	fill(s, numbered(6), "e", maxEntries-6*maxPerPlace-10, 0)

	// A large place grows: the small one keeps everything.
	fill(s, numbered(6), "x", 1000, 10000)
	if n := count(s, small); n != 10 {
		t.Errorf("small place lost entries: %d", n)
	}
	// A small place grows: it takes from the largest ones only.
	late := HostPlace("work")
	fill(s, late, "w", 100, 20000)
	if n, m := count(s, late), count(s, small); n != 100 || m != 10 {
		t.Errorf("late=%d small=%d", n, m)
	}
	if n := len(s.List()); n != maxEntries {
		t.Errorf("total %d, want %d", n, maxEntries)
	}
	// An entry that is already there costs nobody anything.
	before := map[Place]int{}
	for _, e := range s.List() {
		before[e.Place]++
	}
	for p := range before {
		for _, e := range s.List() {
			if e.Place == p {
				s.Put(e)
				break
			}
		}
	}
	for p, n := range before {
		if got := count(s, p); got != n {
			t.Errorf("%s: %d after a re-Put, had %d", p, got, n)
		}
	}
}

func TestTotalBoundTiePaidByPutter(t *testing.T) {
	s := Open(path(t))
	for i := range 9 {
		fill(s, numbered(i), "e", 200, 0)
	}
	a := numbered(9)
	fill(s, a, "a", 199, 5000) // newer than every other entry
	fill(s, numbered(10), "f", 1, 0)
	s.Put(entry(a, "new", 9000))
	if count(s, a) != 199 || !has(s, a, "new") || has(s, a, "a-0") {
		t.Errorf("a=%d new=%v", count(s, a), has(s, a, "new"))
	}
	for i := range 9 {
		if n := count(s, numbered(i)); n != 200 {
			t.Errorf("place %d: %d", i, n)
		}
	}
}

func TestLoadKeepsTotalBound(t *testing.T) {
	f := path(t)
	var es []string
	add := func(p Place, n int) {
		for i := range n {
			es = append(es, fmt.Sprintf(`{"place":"%s","agent_session_id":"i-%d","runtime":"box"}`, p, i))
		}
	}
	add(numbered(0), 5)
	for i := 1; i <= 8; i++ {
		add(numbered(i), maxPerPlace)
	}
	if err := os.WriteFile(f, []byte(`{"version":1,"entries":[`+strings.Join(es, ",")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(f)
	if n := len(s.List()); n != maxEntries {
		t.Errorf("loaded %d", n)
	}
	if n := count(s, numbered(0)); n != 5 {
		t.Errorf("small place: %d", n)
	}
}

// An agent that mints ids costs its place about maxNeverSeen real entries.
func TestNeverSeenReserveInFullPlace(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	for i := range maxPerPlace {
		id := fmt.Sprintf("s-%d", i)
		s.Put(entry(p, id, i))
		s.MarkSeen(p, id)
	}
	s.Put(entry(p, "A", 1000))
	s.Put(entry(p, "B", 1001))
	if !has(s, p, "A") || !has(s, p, "B") {
		t.Fatal("two new ones in a full place: one is lost")
	}
	fill(s, p, "n", maxNeverSeen-2, 1002)
	if !has(s, p, "A") || !has(s, p, "B") || !has(s, p, "n-0") {
		t.Fatal("twenty new ones in a full place: one is lost")
	}
	fill(s, p, "minted", 1000, 2000)
	seen := 0
	for _, e := range s.List() {
		if e.Seen {
			seen++
		}
	}
	if count(s, p) != maxPerPlace || seen != maxPerPlace-maxNeverSeen || !has(s, p, "minted-999") {
		t.Errorf("n=%d seen=%d", count(s, p), seen)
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
		if s.Put(e) {
			t.Errorf("%s: Put said recorded", name)
		}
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
	if !errors.Is(s.Err(), ErrNewerVersion) {
		t.Fatalf("Err = %v", s.Err())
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

// A write that fails leaves the unreadable file where it is, so the next run
// still knows something was lost.
func TestFailedWriteKeepsCorruptFile(t *testing.T) {
	f := path(t)
	if err := os.WriteFile(f, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f+".tmp", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := Open(f)
	s.Put(entry(HostPlace("default"), "a", 0))
	if s.Flush() == nil {
		t.Fatal("no error")
	}
	if Open(f).Err() == nil {
		t.Fatal("the next run would not know")
	}
	if err := os.RemoveAll(f + ".tmp"); err != nil {
		t.Fatal(err)
	}
	flush(t, s)
	if got := read(t, f+".bad"); string(got) != "broken" {
		t.Errorf(".bad = %q", got)
	}
}

// A folder at the path stands for a read that fails without saying anything
// about the content.
func TestReadErrorNeverOverwrites(t *testing.T) {
	p := HostPlace("default")
	start := func(t *testing.T) (string, *Store) {
		f := path(t)
		if err := os.MkdirAll(filepath.Join(f, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		s := Open(f)
		if s.Err() == nil {
			t.Fatal("Err is nil")
		}
		e := entry(p, "both", 10)
		e.Project = "meanwhile"
		s.Put(e)
		s.Put(entry(p, "new", 11))
		if s.Flush() == nil || s.Err() == nil {
			t.Fatal("wrote or forgot the error while unreadable")
		}
		if _, err := os.Stat(filepath.Join(f, "x")); err != nil {
			t.Fatal("the unreadable path was moved")
		}
		if err := os.RemoveAll(f); err != nil {
			t.Fatal(err)
		}
		return f, s
	}
	t.Run("reads fine later", func(t *testing.T) {
		f, s := start(t)
		o := Open(f)
		old := entry(p, "both", 0)
		old.Name = "given"
		o.Put(old)
		o.MarkSeen(p, "both")
		o.Put(entry(p, "old", 0))
		flush(t, o)
		flush(t, s)
		if s.Err() != nil {
			t.Errorf("Err = %v", s.Err())
		}
		r := Open(f)
		e, _ := r.Get(p, "both")
		if !has(r, p, "old") || !has(r, p, "new") || e.Project != "meanwhile" || e.Name != "given" || !e.Seen || !e.Started.Equal(t0) {
			t.Errorf("merge: %+v", r.List())
		}
		if _, err := os.Stat(f + ".bad"); !os.IsNotExist(err) {
			t.Error("a .bad file appeared")
		}
	})
	t.Run("corrupt later", func(t *testing.T) {
		f, s := start(t)
		if err := os.WriteFile(f, []byte("broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		flush(t, s)
		if got := read(t, f+".bad"); string(got) != "broken" || s.Err() == nil {
			t.Errorf(".bad = %q, Err = %v", got, s.Err())
		}
		if !has(Open(f), p, "new") {
			t.Error("not written")
		}
	})
	t.Run("newer later", func(t *testing.T) {
		f, s := start(t)
		if err := os.WriteFile(f, []byte(`{"version":9}`), 0o600); err != nil {
			t.Fatal(err)
		}
		flush(t, s)
		if got := read(t, f); string(got) != `{"version":9}` || !errors.Is(s.Err(), ErrNewerVersion) {
			t.Errorf("file %q, Err = %v", got, s.Err())
		}
	})
}

func TestRekeyAccount(t *testing.T) {
	s := Open(path(t))
	from := entry(HostPlace("claude-box"), "a", 0)
	from.Account = "claude-box"
	s.Put(from)
	s.Rekey(from.Place, HostPlace("default"))
	if e, _ := s.Get(HostPlace("default"), "a"); e.Account != "default" {
		t.Errorf("host account = %q", e.Account)
	}
	box := entry(BoxPlace(convA), "a", 0)
	box.Account = "work"
	s.Put(box)
	s.Rekey(box.Place, BoxPlace(convB))
	if e, _ := s.Get(BoxPlace(convB), "a"); e.Account != "work" {
		t.Errorf("box account = %q", e.Account)
	}
}

// The record compares wall clock times: a monotonic reading stops while a
// laptop sleeps.
func TestWallClock(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	e := entry(p, "a", 0)
	e.Started, e.LastActivity = time.Now(), time.Now()
	s.Put(e)
	got, _ := s.Get(p, "a")
	if got.Started != got.Started.Round(0) || got.LastActivity != got.LastActivity.Round(0) {
		t.Error("Put kept a monotonic reading")
	}
	s.Touch(p, "a", time.Now().Add(time.Hour))
	if got, _ := s.Get(p, "a"); got.LastActivity != got.LastActivity.Round(0) {
		t.Error("Touch kept a monotonic reading")
	}
}

func TestSizeCaps(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	big := strings.Repeat("a", 1<<17)
	for name, spoil := range map[string]func(*Entry){
		"cwd":       func(e *Entry) { e.Cwd = big },
		"workspace": func(e *Entry) { e.Workspace = big },
		"name":      func(e *Entry) { e.Name = big },
		"options":   func(e *Entry) { e.Options = map[string]any{"a": big} },
		"bad value": func(e *Entry) { e.Options = map[string]any{"a": func() {}} },
	} {
		e := entry(p, "a", 0)
		spoil(&e)
		if s.Put(e) || has(s, p, "a") {
			t.Errorf("%s: recorded", name)
		}
	}
	e := entry(p, "a", 0)
	e.Launch = json.RawMessage(`{"a":"` + big + `"}`)
	if !s.Put(e) {
		t.Fatal("refused for its launch facts")
	}
	if got, _ := s.Get(p, "a"); got.Launch != nil {
		t.Errorf("kept %d bytes of launch facts", len(got.Launch))
	}
	s.SetName(p, "a", big)
	if got, _ := s.Get(p, "a"); got.Name != "" {
		t.Error("SetName took a huge name")
	}
}

func TestEachChangeReachesDisk(t *testing.T) {
	p, q := HostPlace("default"), HostPlace("work")
	for name, c := range map[string]struct {
		do    func(*Store)
		check func(*Store) bool
	}{
		"touch": {func(s *Store) { s.Touch(p, "a", t0.Add(time.Hour)) },
			func(s *Store) bool { e, _ := s.Get(p, "a"); return e.LastActivity.Equal(t0.Add(time.Hour)) }},
		"name": {func(s *Store) { s.SetName(p, "a", "n") },
			func(s *Store) bool { e, _ := s.Get(p, "a"); return e.Name == "n" }},
		"seen": {func(s *Store) { s.MarkSeen(p, "a") },
			func(s *Store) bool { e, _ := s.Get(p, "a"); return e.Seen }},
		"remove": {func(s *Store) { s.Remove(p, "a") },
			func(s *Store) bool { return !has(s, p, "a") }},
		"rekey": {func(s *Store) { s.Rekey(p, q) },
			func(s *Store) bool { return has(s, q, "a") && !has(s, p, "a") }},
	} {
		f := path(t)
		s := Open(f)
		s.Put(entry(p, "a", 0))
		flush(t, s)
		c.do(s)
		flush(t, s)
		if !c.check(Open(f)) {
			t.Errorf("%s: not on disk", name)
		}
	}
}

func TestRunWritesOnItsTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := path(t)
		s := Open(f)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { s.Run(ctx); close(done) }()
		s.Put(entry(HostPlace("default"), "a", 0))
		time.Sleep(flushEvery + time.Second)
		synctest.Wait()
		if !has(Open(f), HostPlace("default"), "a") {
			t.Error("not written while running")
		}
		cancel()
		<-done
	})
}

func TestMergeKeepsTimes(t *testing.T) {
	s := Open(path(t))
	p := HostPlace("default")
	s.Put(entry(p, "a", 10))
	earlier := entry(p, "a", 5)
	earlier.Started = time.Time{}
	s.Put(earlier)
	e, _ := s.Get(p, "a")
	if want := t0.Add(10 * time.Minute); !e.Started.Equal(want) || !e.LastActivity.Equal(want) {
		t.Errorf("started %v last %v", e.Started, e.LastActivity)
	}
}

// Equal times: the one that arrived first goes first.
func TestTieBreak(t *testing.T) {
	for range 5 { // map order must not decide
		s := Open(path(t))
		p := HostPlace("default")
		for i := range maxPerPlace + 1 {
			s.Put(entry(p, fmt.Sprintf("i-%d", i), 0))
		}
		if has(s, p, "i-0") || !has(s, p, "i-1") {
			t.Fatal("not the first one to arrive")
		}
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

func reported(p Place, id string, n int) Entry {
	e := entry(p, id, n)
	e.Reported = true
	return e
}

func TestReportedNeverChangesAnEntry(t *testing.T) {
	s := Open(path(t))
	p := BoxPlace(convA)
	given := entry(p, "a", 5)
	given.Launch, given.Options, given.Name = json.RawMessage(`{"a":1}`), map[string]any{"m": "plan"}, "mine"
	s.Put(given)
	want, _ := s.Get(p, "a")
	r := reported(p, "a", 9)
	r.Name, r.Seen, r.Launch = "other", true, json.RawMessage(`{"a":2}`)
	if !s.Put(r) {
		t.Error("Put said refused")
	}
	if got, _ := s.Get(p, "a"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// The host's own word replaces an agent's.
	s.Put(reported(p, "b", 1))
	given.AgentSessionID = "b"
	s.Put(given)
	if got, _ := s.Get(p, "b"); got.Reported || string(got.Launch) != `{"a":1}` || got.Options["m"] != "plan" {
		t.Errorf("got %+v", got)
	}
}

// What an agent reports never costs a conversation the host gave its id, in its
// own place or another, however old, unseen or recent.
func TestReportedGoFirst(t *testing.T) {
	t.Run("a full place", func(t *testing.T) {
		s := Open(path(t))
		p := BoxPlace(convA)
		fill(s, p, "given", maxPerPlace-10, 0) // never seen
		for i := range 1000 {
			id := fmt.Sprintf("minted-%d", i)
			s.Put(reported(p, id, 5000+i))
			s.MarkSeen(p, id)
		}
		if count(s, p) != maxPerPlace || !has(s, p, "given-0") || !has(s, p, "minted-999") || has(s, p, "minted-0") {
			t.Fatalf("n=%d", count(s, p))
		}
		fill(s, p, "late", 10, 0)
		if count(s, p) != maxPerPlace || !has(s, p, "given-0") || !has(s, p, "late-0") || has(s, p, "minted-999") {
			t.Fatalf("n=%d", count(s, p))
		}
		s.Put(reported(p, "one-more", 9000))
		if has(s, p, "one-more") || !has(s, p, "given-0") {
			t.Fatal("a reported id took the place of a given one")
		}
	})
	t.Run("a full record", func(t *testing.T) {
		s := Open(path(t))
		place := func(i int) Place { return BoxPlace(fmt.Sprintf("%012x", i)) }
		for i := range maxEntries / 200 {
			fill(s, place(i), "given", 200, 0)
		}
		for i := range 50 {
			s.Put(reported(place(100+i), "r", 5000))
		}
		if n := len(s.List()); n != maxEntries {
			t.Fatalf("n=%d", n)
		}
		for i := range maxEntries / 200 {
			if count(s, place(i)) != 200 {
				t.Fatalf("place %d has %d", i, count(s, place(i)))
			}
		}
	})
}

func TestReportedAcrossRekeyAndLoad(t *testing.T) {
	file := path(t)
	s := Open(file)
	a, b := BoxPlace(convA), BoxPlace("ffffffffffff")
	given := func(p Place, id string) Entry {
		e := entry(p, id, 1)
		e.Launch = json.RawMessage(`{"a":1}`)
		return e
	}
	s.Put(given(a, "x"))
	s.Put(reported(b, "x", 2))
	s.Put(reported(a, "y", 2))
	s.Put(given(b, "y"))
	s.Rekey(a, b)
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s = Open(file)
	for _, id := range []string{"x", "y"} {
		if e, ok := s.Get(b, id); !ok || e.Reported || e.Launch == nil {
			t.Errorf("%s: %+v", id, e)
		}
	}
	// Reported while the file could not be read, given in the file.
	late := Open(path(t))
	late.Put(reported(b, "z", 3))
	late.merge([]Entry{given(b, "z")})
	if e, _ := late.Get(b, "z"); e.Reported || e.Launch == nil {
		t.Errorf("merged: %+v", e)
	}
}

// More places than entries fit, one entry each: the new one is the only one its
// place can give.
func TestTotalBoundEnds(t *testing.T) {
	s := Open(path(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range maxEntries + 2 {
			s.Put(entry(BoxPlace(fmt.Sprintf("%012x", i)), "a", i))
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Put does not come back")
	}
	if n := len(s.List()); n != maxEntries {
		t.Errorf("n=%d", n)
	}
}

// Whoever shows the record asks for Generation to know that it is as they read it.
func TestGenerationCountsChanges(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "past-sessions.json"))
	now := time.Now()
	e := Entry{Place: HostPlace(""), AgentSessionID: "aaaa-1", Runtime: "host", Started: now, LastActivity: now}
	last := s.Generation()
	step := func(what string, changes bool, f func()) {
		t.Helper()
		f()
		if got := s.Generation(); (got != last) != changes {
			t.Errorf("%s: generation %d, was %d", what, got, last)
		}
		last = s.Generation()
	}
	on := true
	step("put", true, func() { s.Put(e) })
	step("refused", false, func() { s.Put(Entry{}) })
	step("touch", true, func() { s.Touch(e.Place, "aaaa-1", now.Add(time.Hour)) })
	step("touch again", false, func() { s.Touch(e.Place, "aaaa-1", now.Add(time.Hour)) })
	step("name", true, func() { s.SetName(e.Place, "aaaa-1", "n") })
	step("same name", false, func() { s.SetName(e.Place, "aaaa-1", "n") })
	step("replies", true, func() { s.SetReplyable(e.Place, "aaaa-1", on) })
	step("same replies", false, func() { s.SetReplyable(e.Place, "aaaa-1", on) })
	step("seen", true, func() { s.MarkSeen(e.Place, "aaaa-1") })
	step("read", false, func() { s.List(); s.Get(e.Place, "aaaa-1"); _ = s.Flush() })
	step("nothing to rekey", false, func() { s.Rekey(HostPlace("work"), HostPlace("")) })
	step("rekey", true, func() { s.Rekey(HostPlace(""), HostPlace("work")) })
	step("remove", true, func() { s.Remove(HostPlace("work"), "aaaa-1") })
	step("nothing to remove", false, func() { s.Remove(HostPlace("work"), "aaaa-1") })
}

// The replies choice is one of the start: nothing is known of it for a reported id.
func TestSetReplyable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "past-sessions.json")
	s := Open(path)
	for _, id := range []string{"aaaa-1", "aaaa-2"} {
		s.Put(Entry{Place: BoxPlace("0123456789ab"), AgentSessionID: id, Runtime: "box", Reported: id == "aaaa-2"})
		s.SetReplyable(BoxPlace("0123456789ab"), id, true)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s = Open(path)
	if e, _ := s.Get(BoxPlace("0123456789ab"), "aaaa-1"); e.Replyable == nil || !*e.Replyable {
		t.Errorf("replies are %v", e.Replyable)
	}
	if e, _ := s.Get(BoxPlace("0123456789ab"), "aaaa-2"); e.Replyable != nil {
		t.Error("a reported conversation has a replies choice")
	}
}

// An empty list of kinds says the start had none; an absent one says nothing. The
// file keeps them apart.
func TestHostAckKindsKeepEmptyApartFromAbsent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "past-sessions.json")
	st := Open(path)
	for n, kinds := range [][]string{{}, nil, {"token"}} {
		e := entry("host:default", fmt.Sprintf("a0f83e12-b6b6-4d79-b028-%012d", n), n)
		e.HostAckKinds = kinds
		if !st.Put(e) {
			t.Fatal("not put")
		}
	}
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	back := Open(path)
	for n, want := range [][]string{{}, nil, {"token"}} {
		e, ok := back.Get("host:default", fmt.Sprintf("a0f83e12-b6b6-4d79-b028-%012d", n))
		if !ok || (e.HostAckKinds == nil) != (want == nil) || !slices.Equal(e.HostAckKinds, want) {
			t.Fatalf("entry %d: %#v %v, want %#v", n, e.HostAckKinds, ok, want)
		}
	}
}
