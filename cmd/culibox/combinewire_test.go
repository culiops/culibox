package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/web"
)

const (
	sidA = "aaaaaaaa-0000-4000-8000-000000000001"
	sidB = "bbbbbbbb-0000-4000-8000-000000000002"
	sidC = "cccccccc-0000-4000-8000-000000000003"
	slug = "-work-repo"
)

// fakeCombineSessions is the session manager with nobody's session but what a
// test says.
type fakeCombineSessions struct {
	mu    sync.Mutex
	use   account.InUse
	err   error
	block chan struct{} // ChatsInUse waits for it
	moved []string
}

func (f *fakeCombineSessions) ChatsInUse(string) (account.InUse, error) {
	f.mu.Lock()
	block := f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.use, f.err
}

func (f *fakeCombineSessions) ChatMoved(sid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moved = append(f.moved, sid)
}

func (f *fakeCombineSessions) set(ids []string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.use, f.err = account.InUse{IDs: map[string]bool{}}, err
	for _, id := range ids {
		f.use.IDs[id] = true
	}
}

// combineData is one install on disk: claude-box as init made it with Host
// chats, notes and usage of its own, the person's ~/.claude, and an unrelated
// account.
type combineData struct {
	home, data string
	old        string // claude-box's config folder

	mu   sync.Mutex
	rows []broker.CredEvent
	deny error // what the audit database answers
}

func usageLine(sid string, in int) string {
	return fmt.Sprintf(`{"sessionId":%q,"timestamp":"2026-08-05T10:00:05Z","message":{"role":"assistant","model":"m1","usage":{"input_tokens":%d,"output_tokens":7}}}`+"\n", sid, in)
}

func newCombineData(t *testing.T) *combineData {
	t.Helper()
	d := &combineData{home: t.TempDir(), data: t.TempDir()}
	d.old = filepath.Join(d.data, "accounts", account.BoxAccount, "claude")
	p := d.open(t)
	for _, n := range []string{account.BoxAccount, "work"} {
		if _, err := p.st.Create(account.Account{Name: n, Provider: account.ProviderClaude, TokenSecret: account.TokenID(n)}); err != nil {
			t.Fatal(err)
		}
	}
	mine := filepath.Join(d.home, ".claude", "projects", slug)
	theirs := filepath.Join(d.old, "projects", slug)
	d.put(t, filepath.Join(theirs, sidA+".jsonl"), usageLine(sidA, 100))
	d.put(t, filepath.Join(theirs, sidA, "subagents", "agent-1.jsonl"), usageLine(sidA, 10))
	d.put(t, filepath.Join(d.old, "file-history", sidA, "f@v1"), "before")
	d.put(t, filepath.Join(theirs, sidB+".jsonl"), usageLine(sidB, 200))
	d.put(t, filepath.Join(theirs, "memory", "MEMORY.md"), "- [Build](build.md) how it builds\n")
	d.put(t, filepath.Join(theirs, "memory", "build.md"), "make\n")
	d.put(t, filepath.Join(mine, sidC+".jsonl"), usageLine(sidC, 1000))
	d.put(t, filepath.Join(mine, "memory", "MEMORY.md"), "- [Style](style.md) how it reads\n")
	d.put(t, filepath.Join(mine, "memory", "style.md"), "short\n")
	d.put(t, filepath.Join(d.data, "accounts", "work", "claude", "projects", slug, sidA+".jsonl"), usageLine(sidA, 3))
	if _, err := p.svc.Ingest(); err != nil {
		t.Fatal(err)
	}
	p.close()
	return d
}

func (d *combineData) put(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (d *combineData) audit(e broker.CredEvent) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.deny != nil {
		return d.deny
	}
	d.rows = append(d.rows, e)
	return nil
}

func (d *combineData) auditRows(action string) (out []broker.CredEvent) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.rows {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

// combineProc is one daemon on the install.
type combineProc struct {
	d     *combineData
	st    *account.Store
	svc   *analytics.Service
	moves usageMoves
	sess  *fakeCombineSessions
	c     *combiner
	stop  func()
	close func()

	mu     sync.Mutex
	live   bool
	merges int // tries to merge the memory
}

func (p *combineProc) tries() int { p.mu.Lock(); defer p.mu.Unlock(); return p.merges }

func (p *combineProc) setLive(v bool) { p.mu.Lock(); p.live = v; p.mu.Unlock() }

// open is a daemon wired as serve does it, its worker not started.
func (d *combineData) open(t *testing.T) *combineProc {
	t.Helper()
	p := d.openWith(t, config.AnalyticsConfig{})
	if p.svc == nil {
		t.Fatal("the usage data did not open")
	}
	return p
}

// openWith is open with this usage data; svc is nil when it is off or does not
// open.
func (d *combineData) openWith(t *testing.T, usage config.AnalyticsConfig) *combineProc {
	t.Helper()
	st, err := account.Open(filepath.Join(d.data, "accounts.json"), d.data, filepath.Join(d.home, ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	svc, moves := openUsage(config.Config{Analytics: usage}, d.home, d.data)
	p := &combineProc{d: d, st: st, svc: svc, moves: moves, sess: &fakeCombineSessions{}}
	live := func(string) bool { p.mu.Lock(); defer p.mu.Unlock(); return p.live }
	st.SetMemoryMerge(account.MergeHooks{Live: live, Now: func() time.Time {
		p.mu.Lock()
		p.merges++
		p.mu.Unlock()
		return time.Now()
	}})
	p.c = newCombiner(st, p.sess, live, d.audit)
	p.c.token = func() string { return account.TokenID(account.BoxAccount) }
	p.c.every = 10 * time.Millisecond
	p.c.paused = moves.Paused
	p.close = sync.OnceFunc(func() {
		if p.stop != nil {
			p.stop()
		}
		if svc != nil {
			svc.Close()
		}
		st.Close()
	})
	t.Cleanup(p.close)
	return p
}

func (p *combineProc) start() *combineProc {
	p.svc.HoldUntil(p.c.ready)
	p.stop = p.c.start(context.Background())
	return p
}

func combineEventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited too long for: %s", what)
		}
	}
}

func (p *combineProc) waitDone(t *testing.T) {
	t.Helper()
	combineEventually(t, "the work to be done", func() bool { return p.st.Personal().Done && !p.c.Status().Running })
}

// files is every file below dir by its path in it, with its content; a link is
// shown with its target.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if e.Type()&fs.ModeSymlink != 0 {
			out[rel] = "a link"
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// usage is what the usage page shows after a pass: by day and model, and by
// conversation.
func (p *combineProc) usage(t *testing.T) string {
	t.Helper()
	combineEventually(t, "a pass", func() bool { // the worker's look holds it for a moment
		_, err := p.svc.Ingest()
		if err != nil && !errors.Is(err, analytics.ErrIngestBusy) {
			t.Fatal(err)
		}
		return err == nil
	})
	days, err := p.svc.ByDayModel("2026-08-01", "2026-08-31", analytics.Where{})
	if err != nil {
		t.Fatal(err)
	}
	chats, err := p.svc.Sessions("2026-08-01", "2026-08-31", 100, analytics.Where{})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(chats, func(a, b analytics.SessionRow) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return fmt.Sprintf("%+v\n%+v", days, chats)
}

// combineEnd is what an install is after Combine; At, a clock, is left out.
type combineEnd struct {
	Home, Accounts map[string]string
	Usage          string
	Result         account.CombineResult
	Token          string
}

func (p *combineProc) end(t *testing.T) combineEnd {
	t.Helper()
	r := p.st.Personal()
	r.Result.At = time.Time{}
	accounts := files(t, filepath.Join(p.d.data, "accounts"))
	for f, b := range accounts {
		accounts[f] = strings.ReplaceAll(b, p.d.data, "DATA")
	}
	// The merge leaves a link to the default memory. An account that does not
	// inherit loses it at the next start (provision): the notes are in default's.
	delete(accounts, filepath.Join(account.BoxAccount, "claude", "projects", slug, "memory"))
	return combineEnd{files(t, p.d.home), accounts, p.usage(t), r.Result, r.TokenSecret}
}

func TestCombineWholeFlow(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t).start()
	before, rowsBefore := p.usage(t), files(t, d.data)["accounts.json"]
	work := files(t, filepath.Join(d.data, "accounts", "work"))
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	got := p.end(t)
	want := account.CombineResult{Chats: 2, InheritOff: true} // the two ticks differ in the fixture
	if !reflect.DeepEqual(got.Result, want) || got.Token != account.TokenID(account.BoxAccount) {
		t.Fatalf("result = %+v, token %s", got.Result, got.Token)
	}
	if got.Usage != before {
		t.Fatalf("usage changed\n%s\n%s", before, got.Usage)
	}
	base := ".claude/projects/" + slug + "/"
	for _, f := range []string{base + sidA + ".jsonl", base + sidA + "/subagents/agent-1.jsonl", base + sidB + ".jsonl", base + sidC + ".jsonl",
		".claude/file-history/" + sidA + "/f@v1", base + "memory/build.md", base + "memory/style.md"} {
		if got.Home[f] == "" {
			t.Errorf("not in the home: %s", f)
		}
	}
	if m := got.Home[base+"memory/MEMORY.md"]; !strings.Contains(m, "build.md") || !strings.Contains(m, "style.md") {
		t.Errorf("memory index = %q", m)
	}
	for f := range got.Accounts {
		if strings.HasPrefix(f, account.BoxAccount) && strings.HasSuffix(f, ".jsonl") {
			t.Errorf("left in the old folder: %s", f)
		}
	}
	if !reflect.DeepEqual(files(t, filepath.Join(d.data, "accounts", "work")), work) {
		t.Error("the unrelated account's folder changed")
	}
	if after := files(t, d.data)["accounts.json"]; after != rowsBefore {
		t.Errorf("accounts.json changed:\n%s", after)
	}
	p.sess.mu.Lock()
	moved := slices.Sorted(slices.Values(p.sess.moved))
	p.sess.mu.Unlock()
	if !slices.Equal(moved, []string{sidA, sidB}) {
		t.Errorf("told the sessions of %v", moved)
	}
	first, res := d.auditRows("account_combine"), d.auditRows("account_combine_result")
	if len(first) != 1 || first[0] != (broker.CredEvent{Action: "account_combine", Kind: "account", Name: "claude-box", Actor: "web"}) {
		t.Errorf("audit rows = %+v", first)
	}
	if len(res) != 1 || res[0].Detail != "chats=2 waiting=0 taken=0 kept_aside=0 notes_left=0 done=true" || res[0].Actor != "culibox" {
		t.Errorf("result rows = %+v", res)
	}

	// A second Combine, and a second start, change nothing.
	file := files(t, d.data)[account.PersonalFile]
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.close()
	p = d.open(t).start()
	if again := p.end(t); !reflect.DeepEqual(again, got) {
		t.Errorf("after a restart:\n%+v\n%+v", again, got)
	}
	if files(t, d.data)[account.PersonalFile] != file || len(d.auditRows("account_combine")) != 1 || len(d.auditRows("account_combine_result")) != 1 {
		t.Error("a finished Combine was written again")
	}
}

// Cut off between any two steps, the next start (and, before the record, the
// next click) ends where an undisturbed run does.
func TestCombineCutOffAnywhere(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t).start()
	var steps []string
	p.c.step = func(s string) { steps = append(steps, s) }
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	p.stop()
	want := p.end(t)
	if !slices.Equal(steps, []string{"audited", "recorded", "chat", "chat", "memory", "saved"}) {
		t.Fatalf("steps = %v", steps)
	}
	for n, name := range steps {
		t.Run(fmt.Sprintf("%d %s", n, name), func(t *testing.T) {
			d := newCombineData(t)
			p := d.open(t)
			p.c.saveEvery = time.Hour
			var mu sync.Mutex
			seen, cut := 0, make(chan struct{})
			p.c.step = func(string) {
				mu.Lock()
				seen++
				stop := seen == n+1
				mu.Unlock()
				if stop {
					close(cut)
					runtime.Goexit() // the process is gone here: nothing after this line runs
				}
			}
			p.start()
			go func() { _ = p.c.Combine("web") }()
			<-cut
			p.close()

			p = d.open(t).start()
			if n == 0 {
				if p.st.Personal().Combined {
					t.Fatal("combined before the record")
				}
				if err := p.c.Combine("web"); err != nil {
					t.Fatal(err)
				}
			}
			p.waitDone(t)
			want := want
			if n == 3 {
				want.Result.Chats-- // moved, and not yet in the record: only the count is lost
			}
			if got := p.end(t); !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

// The record is written now and then, not for every chat, and a worker that is
// told to stop leaves the whole count.
func TestCombineSavesTheCountInBatches(t *testing.T) {
	d := newCombineData(t)
	const chats = 120
	for i := range chats - 2 { // two are there
		sid := fmt.Sprintf("eeeeeeee-0000-4000-8000-%012d", i)
		d.put(t, d.oldChat(sid), usageLine(sid, 1))
	}
	p := d.open(t)
	p.c.saveEvery = time.Hour
	var saved []int
	moved, stopAt := 0, chats-7
	at, ending := make(chan struct{}), make(chan struct{})
	p.c.step = func(s string) {
		if s != "chat" {
			return
		}
		moved++
		if n := account.ReadPersonal(d.data).Result.Chats; len(saved) == 0 || saved[len(saved)-1] != n {
			saved = append(saved, n)
		}
		if moved == stopAt {
			close(at)
			<-ending
		}
	}
	p.start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	<-at
	time.AfterFunc(50*time.Millisecond, func() { close(ending) }) // stop has cancelled the worker by then
	p.stop()
	if !slices.Equal(saved, []int{1, 51, 101}) {
		t.Errorf("the record was written at %v", saved)
	}
	if n := account.ReadPersonal(d.data).Result.Chats; n != moved || n < stopAt {
		t.Fatalf("the record says %d, %d moved", n, moved)
	}
	p.close()
	p = d.open(t).start()
	p.waitDone(t)
	if n := p.st.Personal().Result.Chats; n != chats {
		t.Fatalf("%d chats in the end", n)
	}
}

func TestCombineRefusedByTheAuditChangesNothing(t *testing.T) {
	d := newCombineData(t)
	d.deny = errors.New("disk full")
	p := d.open(t).start()
	before := files(t, d.data)
	if err := p.c.Combine("web"); err == nil {
		t.Fatal("no error")
	}
	if err := p.c.KeepSeparate("web"); err == nil {
		t.Fatal("no error")
	}
	if p.c.Status().Running || p.st.CombineOffer() != "offer" {
		t.Fatalf("status %+v, offer %q", p.c.Status(), p.st.CombineOffer())
	}
	after := files(t, d.data)
	for _, f := range []string{"accounts.json", account.PersonalFile, account.DefaultAccountFile} {
		if after[f] != before[f] {
			t.Errorf("%s changed", f)
		}
	}
	if !reflect.DeepEqual(files(t, d.old), filesUnder(before, "accounts/claude-box/claude/")) {
		t.Error("the account folder changed")
	}
}

func filesUnder(all map[string]string, dir string) map[string]string {
	out := map[string]string{}
	for f, b := range all {
		if rel, ok := strings.CutPrefix(f, dir); ok {
			out[rel] = b
		}
	}
	return out
}

func TestCombineKeepSeparate(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t).start()
	for range 2 {
		if err := p.c.KeepSeparate("web"); err != nil {
			t.Fatal(err)
		}
	}
	if rows := d.auditRows("account_keep_separate"); len(rows) != 1 || p.st.CombineOffer() != "separate" {
		t.Fatalf("rows %+v, offer %q", rows, p.st.CombineOffer())
	}
	if err := p.c.Combine("web"); err != nil { // the menu keeps it
		t.Fatal(err)
	}
	if err := p.c.KeepSeparate("web"); !errors.Is(err, web.ErrNothingToCombine) {
		t.Fatalf("keep separate once combined: %v", err)
	}
	if _, err := p.st.Delete("work"); err != nil {
		t.Fatal(err)
	}
}

func TestCombineTwoClicksAtOnce(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t).start()
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := p.c.Combine("web"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	p.waitDone(t)
	if n := len(d.auditRows("account_combine")); n != 1 || p.st.Personal().Result.Chats != 2 {
		t.Fatalf("%d rows, %+v", n, p.st.Personal().Result)
	}
}

// combinePage is the signed-in browser's client of the real routes over p.
func combinePage(t *testing.T, p *combineProc) func(method, path string) *httptest.ResponseRecorder {
	t.Helper()
	sess := auth.NewSession([]byte("a cookie key for this test only!"), time.Hour)
	tokens, err := auth.OpenTokenStore(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &web.Server{API: &web.API{}, Session: sess, Tokens: tokens, Accounts: p.st, Combiner: p.c, Home: p.d.home}
	configureServer(s, config.Config{BindAddr: "127.0.0.1:8899"})
	h := s.Handler()
	issued := httptest.NewRecorder()
	sess.Issue(issued, false)
	return func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Host = "127.0.0.1:8899"
		r.Header.Set("Origin", "http://127.0.0.1:8899")
		for _, c := range issued.Result().Cookies() {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
}

// combineSeen is what the page reads: the state, the accounts listed, and the
// other names of default.
func combineSeen(t *testing.T, page func(method, path string) *httptest.ResponseRecorder) (state string, names []string, aka any) {
	t.Helper()
	var st struct{ State string }
	var rows []map[string]any
	for path, into := range map[string]any{"/api/accounts/combine": &st, "/api/accounts": &rows} {
		w := page("GET", path)
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil || w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	for _, r := range rows {
		names = append(names, r["name"].(string))
		if r["name"] == account.Default {
			aka = r["aka"]
		}
	}
	return st.State, names, aka
}

// From the moment Combine answers, the page reads running, and one account.
func TestCombineShowsAtOnce(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	block := make(chan struct{})
	p.sess.block = block
	p.start()
	page := combinePage(t, p)
	if state, names, aka := combineSeen(t, page); state != "none" || len(names) != 3 || aka != nil {
		t.Fatalf("before: %q %v %v", state, names, aka)
	}
	if w := page("POST", "/api/accounts/claude-box/combine"); w.Code != 202 {
		t.Fatalf("combine: %d %s", w.Code, w.Body)
	}
	for range 50 {
		state, names, aka := combineSeen(t, page)
		if state != "running" || !slices.Equal(names, []string{"default", "work"}) || fmt.Sprint(aka) != "[claude-box]" {
			t.Fatalf("state %q, accounts %v, aka %v", state, names, aka)
		}
	}
	close(block)
	p.waitDone(t)
	if state, _, _ := combineSeen(t, page); state != "done" {
		t.Fatalf("state %q", state)
	}
}

// A chat in use waits, and moves once its session ends; the memory too.
func TestCombineWaitsForALiveChat(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t).start()
	usage := p.usage(t)
	p.sess.set([]string{sidA}, nil)
	p.setLive(true)
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	combineEventually(t, "the first run", func() bool { r := p.st.Personal().Result; return r.Chats == 1 && r.Waiting == 1 })
	time.Sleep(5 * p.c.every)
	if p.st.Personal().Done || files(t, d.old)["projects/"+slug+"/memory/build.md"] == "" || files(t, d.old)["projects/"+slug+"/"+sidA+".jsonl"] == "" {
		t.Fatal("something of a live session moved")
	}
	if rows := d.auditRows("account_combine_result"); len(rows) != 1 || rows[0].Detail != "chats=1 waiting=1 taken=0 kept_aside=0 notes_left=1 done=false" {
		t.Fatalf("rows while it waits = %+v", rows)
	}
	// Its chat is free, but it still runs in the old folder and may start another.
	p.sess.set(nil, nil)
	combineEventually(t, "the second chat", func() bool { return p.st.Personal().Result.Chats == 2 })
	time.Sleep(5 * p.c.every)
	if p.st.Personal().Done || files(t, d.old)["projects/"+slug+"/memory/build.md"] == "" {
		t.Fatal("finished under a live session")
	}
	p.setLive(false)
	p.waitDone(t)
	if got := files(t, d.home)[".claude/projects/"+slug+"/memory/build.md"]; got == "" {
		t.Fatal("the notes are not in the default memory")
	}
	if p.usage(t) != usage {
		t.Fatal("usage changed")
	}
}

// At start: serve goes on at once, and no pass runs before the unfinished move
// is over.
func TestCombineAtStartHoldsThePassNotTheServer(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	usage := p.usage(t)
	if _, err := p.st.RecordCombined(account.TokenID(account.BoxAccount)); err != nil {
		t.Fatal(err)
	}
	p.close()

	p = d.open(t)
	block := make(chan struct{})
	p.sess.block = block
	began := time.Now()
	p.start()
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("start took %s", took)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := p.svc.Ingest(); !errors.Is(err, analytics.ErrIngestBusy) {
		t.Fatalf("a pass during the move: %v", err)
	}
	if !p.c.Status().Running {
		t.Fatal("not running")
	}
	close(block)
	p.waitDone(t)
	combineEventually(t, "passes to run", func() bool { _, err := p.svc.Ingest(); return err == nil })
	if p.usage(t) != usage {
		t.Fatal("usage changed")
	}
}

// A run at start that fails lets the passes go, and is said once per cause.
func TestCombineFailureIsSaidOnce(t *testing.T) {
	var out bytes.Buffer
	var outMu sync.Mutex
	log.SetOutput(writerFunc(func(b []byte) (int, error) { outMu.Lock(); defer outMu.Unlock(); return out.Write(b) }))
	defer log.SetOutput(os.Stderr)
	said := func(what string) int { outMu.Lock(); defer outMu.Unlock(); return strings.Count(out.String(), what) }

	d := newCombineData(t)
	p := d.open(t)
	if _, err := p.st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	p.close()
	p = d.open(t)
	p.sess.set(nil, errors.New("first cause"))
	p.start()
	combineEventually(t, "the passes to be let go", func() bool { _, err := p.svc.Ingest(); return err == nil })
	combineEventually(t, "the failure", func() bool { return p.c.Status().Failed })
	time.Sleep(10 * p.c.every)
	if n := said("first cause"); n != 1 {
		t.Fatalf("the first cause was logged %d times", n)
	}
	p.sess.set(nil, errors.New("second cause"))
	combineEventually(t, "the second cause", func() bool { return said("second cause") > 0 })
	time.Sleep(10 * p.c.every)
	if n := said("second cause"); n != 1 {
		t.Fatalf("the second cause was logged %d times", n)
	}
	p.sess.set(nil, nil)
	p.waitDone(t)
	if p.c.Status().Failed || p.st.Personal().Result.Chats != 2 {
		t.Fatalf("status %+v, %+v", p.c.Status(), p.st.Personal().Result)
	}
}

func (d *combineData) chat(t *testing.T, sid string) (old, new string) {
	t.Helper()
	old = filepath.Join(d.old, "projects", slug, sid+".jsonl")
	d.put(t, old, usageLine(sid, 50))
	return old, filepath.Join(d.home, ".claude", "projects", slug, sid+".jsonl")
}

func isThere(p string) bool { _, err := os.Lstat(p); return err == nil }

const sidD = "dddddddd-0000-4000-8000-000000000004"

// An older build ran for a while and made a chat and a note in the old folder:
// a finished Combine still looks there at every start.
func TestCombineLooksAtEveryStart(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t).start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	p.close()
	old, moved := d.chat(t, sidD)
	link := filepath.Join(d.old, "projects", slug, "memory") // what the merge left; the older build made a folder
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	d.put(t, filepath.Join(link, "late.md"), "late\n")
	p = d.open(t).start()
	combineEventually(t, "the chat to move", func() bool { return isThere(moved) && !isThere(old) })
	combineEventually(t, "the note", func() bool { return isThere(filepath.Join(d.home, ".claude", "projects", slug, "memory", "late.md")) })
	p.waitDone(t)
	if r := p.st.Personal().Result; r.Chats != 3 {
		t.Fatalf("%+v", r)
	}
}

// One more look comes a while after the first "done": a session that had found
// its account just before the click can still have left a chat and a note.
func TestCombineLooksOnceMoreAfterDone(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	p.c.every = 300 * time.Millisecond
	p.start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	old, moved := d.chat(t, sidD)
	d.put(t, filepath.Join(d.old, "projects", "-work-other", "memory", "late.md"), "late\n")
	combineEventually(t, "the late chat to move", func() bool { return isThere(moved) && !isThere(old) })
	combineEventually(t, "the late note", func() bool {
		return isThere(filepath.Join(d.home, ".claude", "projects", "-work-other", "memory", "late.md"))
	})
	p.waitDone(t)
}

// A session of the old folder that shows up after the work was done, and makes a
// note there, is waited for.
func TestCombineWaitsForALateSession(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	p.c.every = 100 * time.Millisecond
	p.start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	p.setLive(true)
	d.put(t, filepath.Join(d.old, "projects", "-work-other", "memory", "late.md"), "late\n")
	combineEventually(t, "the session to be seen", func() bool { r := p.st.Personal(); return !r.Done && r.Result.NotesLeft == 1 })
	p.setLive(false)
	p.waitDone(t)
	if !isThere(filepath.Join(d.home, ".claude", "projects", "-work-other", "memory", "late.md")) {
		t.Fatal("its note stayed")
	}
}

// A start of an install with nothing left writes nothing, and lets the first
// pass go at once.
func TestCombineStartWithNothingLeft(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t).start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	p.close()
	stamps := func() map[string]string {
		out := map[string]string{}
		for _, dir := range []string{d.home, d.data} {
			err := filepath.WalkDir(dir, func(f string, e fs.DirEntry, err error) error {
				if err != nil || strings.Contains(e.Name(), "analytics.db") {
					return err
				}
				fi, err := e.Info()
				if err == nil && f != d.data { // the usage data opens files in it
					out[f] = fmt.Sprint(fi.ModTime().UnixNano(), fi.Size())
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	rows := len(d.auditRows("account_combine_result"))
	p = d.open(t) // provision's own writes are not the worker's
	p.c.kept = func() ([]string, error) { t.Error("the kept folders were read"); return nil, nil }
	before := stamps()
	began := time.Now()
	p.start()
	<-p.c.ready
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the first pass waited %s", took)
	}
	time.Sleep(10 * p.c.every)
	if after := stamps(); !reflect.DeepEqual(before, after) {
		t.Errorf("written:\n%v\n%v", before, after)
	}
	if n := len(d.auditRows("account_combine_result")); n != rows {
		t.Errorf("%d rows more", n-rows)
	}
}

// Notes that cannot be merged are said, in the state and the line, and tried
// again at the next start, not every time the worker looks: a try can write a
// backup.
func TestCombineSaysWhichNotesStay(t *testing.T) {
	d := newCombineData(t)
	index := filepath.Join(d.home, ".claude", "projects", slug, "memory", "MEMORY.md")
	if err := os.Rename(index, index+".mine"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(index+".mine", index); err != nil {
		t.Fatal(err)
	}
	p := d.open(t).start()
	page := combinePage(t, p)
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	seen := func(state, says string) bool {
		var got struct{ State, Line string }
		w := page("GET", "/api/accounts/combine")
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.State == state && strings.Contains(got.Line, says)
	}
	combineEventually(t, "the notes to be named", func() bool { return seen("waiting", "The memory notes of 1 project are still") })
	combineEventually(t, "the audit row", func() bool {
		rows := d.auditRows("account_combine_result")
		return len(rows) > 0 && rows[len(rows)-1].Detail == "chats=2 waiting=0 taken=0 kept_aside=0 notes_left=1 done=false"
	})
	time.Sleep(20 * p.c.every)
	if n := p.tries(); n != 1 {
		t.Fatalf("%d tries", n)
	}
	p.close()

	p = d.open(t).start() // still there
	time.Sleep(20 * p.c.every)
	if n := p.tries(); n != 1 || p.st.Personal().Result.NotesLeft != 1 {
		t.Fatalf("%d tries, %+v", n, p.st.Personal().Result)
	}
	p.close()

	if err := os.Rename(index+".mine", index); err != nil {
		t.Fatal(err)
	}
	p = d.open(t).start()
	page = combinePage(t, p)
	p.waitDone(t)
	if !seen("done", "Combined. 2 chats moved to") || seen("done", "notes") {
		t.Fatalf("%+v", p.st.Personal())
	}
}

// Whatever kept the chats from moving may have kept the notes too (a full disk):
// they get one more try once the chats move again.
func TestCombineTriesTheNotesAgainOnceTheChatsMove(t *testing.T) {
	d := newCombineData(t)
	mem := filepath.Join(d.home, ".claude", "projects", slug, "memory")
	index := filepath.Join(mem, "MEMORY.md")
	if err := os.Rename(index, index+".mine"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(index, 0o700); err != nil {
		t.Fatal(err)
	}
	p := d.open(t)
	p.sess.set(nil, errors.New("not now"))
	p.start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	combineEventually(t, "the notes to stay", func() bool { return p.st.Personal().Result.NotesLeft == 1 })
	time.Sleep(20 * p.c.every)
	if n := p.tries(); n != 1 {
		t.Fatalf("%d tries while the chats fail", n)
	}
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(index+".mine", index); err != nil {
		t.Fatal(err)
	}
	p.sess.set([]string{sidA, sidB}, nil) // in use now: that is no failure
	combineEventually(t, "the notes", func() bool { return p.st.Personal().Result.NotesLeft == 0 })
	p.sess.set(nil, nil)
	p.waitDone(t)
	if !isThere(filepath.Join(mem, "build.md")) || p.st.Personal().Result.NotesLeft != 0 {
		t.Fatalf("%+v", p.st.Personal().Result)
	}
}

// The worker ends with the daemon, also while something waits.
func TestCombineStops(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	p.sess.set([]string{sidA}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	stop := p.c.start(ctx)
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	combineEventually(t, "a chat to wait", func() bool { return p.st.Personal().Result.Waiting == 1 })
	cancel()
	stop()
	at := p.st.Personal().Result.At
	p.sess.set(nil, nil)
	time.Sleep(5 * p.c.every)
	if r := p.st.Personal().Result; r.Chats != 1 || r.At != at {
		t.Fatalf("it still works: %+v", r)
	}
}

// A Restart moves its chat itself: that counts too, and a name only that call
// saw taken stays in the record.
func TestCombineCountsARestartsMove(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	d.put(t, filepath.Join(d.home, ".claude", "projects", slug, sidA, "subagents", "agent-1.jsonl"), "someone else's\n")
	if err := p.c.moveNow(context.Background(), sidA); err == nil {
		t.Fatal("a chat moved before the worker was started")
	}
	p.sess.set([]string{sidB}, nil)
	if _, err := p.st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	p.setLive(true)
	p.c.every = time.Hour
	p.sess.set([]string{sidA, sidB}, nil)
	p.start()
	combineEventually(t, "both chats to wait", func() bool { return p.st.Personal().Result.Waiting == 2 && !p.c.Status().Running })
	p.sess.set([]string{sidB}, nil)
	if err := p.c.moveNow(context.Background(), sidA); err != nil {
		t.Fatal(err)
	}
	combineEventually(t, "the record", func() bool { r := p.st.Personal().Result; return r.Chats == 1 && r.Waiting == 1 })
	if r := p.st.Personal().Result; !slices.Equal(r.Taken, []string{slug + "/" + sidA}) {
		t.Fatalf("taken = %v", r.Taken)
	}
}

func TestCombineMergesResults(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	if _, err := p.st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	if !p.st.Personal().Result.InheritOff {
		t.Fatal("the fixture's ticks do not differ")
	}
	p.c.saveEvery = 0
	p.c.unsaved = 2
	p.c.save(false, account.CombineResult{Waiting: 3, Blocked: account.BlockedUsageData, Taken: []string{"z", "b"}}, []string{"web"}, true)
	if r := p.st.Personal().Result; r.Waiting != 3 || r.Blocked != account.BlockedUsageData {
		t.Fatalf("%+v", r)
	}
	p.c.unsaved = 1
	// Cut off: it did not see every name, so the ones said before stay.
	p.c.save(false, account.CombineResult{Taken: []string{"a"}}, nil, false)
	if r := p.st.Personal().Result; !slices.Equal(r.Taken, []string{"a", "b", "z"}) {
		t.Fatalf("after a run that was cut off: %q", r.Taken)
	}
	p.c.save(true, account.CombineResult{Taken: []string{"a", "b"}}, []string{"api"}, true)
	r := p.st.Personal().Result
	r.At = time.Time{}
	want := account.CombineResult{Chats: 3, Taken: []string{"a", "b"}, KeptAside: []string{"api", "web"}, InheritOff: true}
	if !reflect.DeepEqual(r, want) || !p.st.Personal().Done {
		t.Fatalf("%+v", r)
	}
	var many []string
	for i := range 2 * combineNamesMax {
		many = append(many, fmt.Sprintf("n%03d", i))
	}
	p.c.save(true, account.CombineResult{Taken: many}, nil, true)
	if n := len(p.st.Personal().Result.Taken); n != combineNamesMax {
		t.Fatalf("%d names kept", n)
	}
	// A record that cannot be written keeps the count for the next one.
	block := filepath.Join(d.data, account.PersonalFile+".tmp")
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	p.c.moved(sidA)
	if p.st.Personal().Result.Chats != 3 {
		t.Fatal("written")
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	p.c.moved(sidB)
	if n := p.st.Personal().Result.Chats; n != 5 {
		t.Fatalf("chats = %d, want 5", n)
	}
}

// The line names what is still in the old folder: a clash the person cleared goes
// at the next look, also after a restart. A side folder of a chat that moved is
// seen by no later run, so it is named for as long as it is there.
func TestCombineForgetsWhatIsGone(t *testing.T) {
	d := newCombineData(t)
	d.put(t, filepath.Join(d.home, ".claude", "projects", slug, sidA, "subagents", "agent-1.jsonl"), "someone else's\n")
	d.put(t, filepath.Join(d.home, ".claude", "projects", slug, sidB+".jsonl"), "someone else's\n")
	p := d.open(t).start()
	taken := func(what string, want ...string) {
		t.Helper()
		p.waitDone(t)
		if r := p.st.Personal().Result; !slices.Equal(r.Taken, want) {
			t.Fatalf("%s: taken = %q, want %q", what, r.Taken, want)
		}
	}
	again := func() {
		t.Helper()
		p.close()
		p = d.open(t).start()
	}
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	side, chat := slug+"/"+sidA, slug+"/"+sidB+".jsonl"
	taken("combined", side, chat)
	again()
	taken("nothing changed", side, chat)
	if err := os.Remove(filepath.Join(d.old, "projects", chat)); err != nil {
		t.Fatal(err)
	}
	again()
	taken("the chat is gone", side)
	if err := os.RemoveAll(filepath.Join(d.old, "projects", side)); err != nil {
		t.Fatal(err)
	}
	again()
	taken("all gone")
}

// A Restart that finds its chat's name taken while a full look ends: that look has
// not seen it, so another one follows and says it.
func TestCombineRestartNamesAClashDuringALook(t *testing.T) {
	d := newCombineData(t)
	late := slug + "/" + sidC[:35] + "9.jsonl"
	p := d.open(t)
	p.c.every = time.Hour
	once := sync.OnceFunc(func() {
		d.put(t, filepath.Join(d.old, "projects", late), usageLine(sidC, 1))
		d.put(t, filepath.Join(d.home, ".claude", "projects", late), "someone else's\n")
		if err := p.c.moveNow(context.Background(), sidC[:35]+"9"); err != nil {
			t.Error(err)
		}
	})
	p.c.step = func(s string) {
		if s == "memory" {
			once()
		}
	}
	p.start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	combineEventually(t, "the look after", func() bool {
		return slices.Equal(p.st.Personal().Result.Taken, []string{late}) && !p.c.Status().Running
	})
}

// A look that failed saw only part: it takes no name away.
func TestCombineFailedLookKeepsNames(t *testing.T) {
	d := newCombineData(t)
	chat := slug + "/" + sidB + ".jsonl"
	d.put(t, filepath.Join(d.home, ".claude", "projects", chat), "someone else's\n")
	p := d.open(t).start()
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	p.close()
	if err := os.Remove(filepath.Join(d.old, "projects", chat)); err != nil {
		t.Fatal(err)
	}
	d.put(t, filepath.Join(d.old, "projects", slug, sidC[:35]+"9.jsonl"), usageLine(sidC, 1))
	p = d.open(t)
	p.sess.set(nil, errors.New("not known"))
	p.start()
	combineEventually(t, "a failed look", func() bool { return p.c.Status().Failed })
	if r := p.st.Personal().Result; !slices.Equal(r.Taken, []string{chat}) {
		t.Fatalf("taken = %q", r.Taken)
	}
	p.sess.set(nil, nil)
	combineEventually(t, "the names to go", func() bool { return len(p.st.Personal().Result.Taken) == 0 })
}

// The real session manager: a session that started on claude-box keeps running
// in the old folder after Combine and is shown on default. Its chats and the
// memory it may write wait for it.
type combineLauncher struct{ st *account.Store }

func (combineLauncher) Build(launcher.SpawnSpec) ([]string, []string, error) {
	return []string{"sh", "-c", "sleep 60"}, []string{"TERM=xterm"}, nil
}
func (combineLauncher) BinFor(launcher.SpawnSpec) (string, error)     { return "/usr/bin/claude", nil }
func (combineLauncher) RuntimeFor(launcher.SpawnSpec) (string, error) { return config.RuntimeHost, nil }
func (l combineLauncher) AccountFor(spec launcher.SpawnSpec) (account.Resolved, error) {
	return l.st.Resolve(spec.Account)
}

func TestCombineNextToALiveSession(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	mgr := session.NewManager(combineLauncher{p.st}, nil, 1<<16, time.Minute)
	mgr.SetPaths(d.home, d.data)
	hooks := memoryMergeHooks(mgr.List, accountConfigDir(p.st), d.audit)
	p.st.SetMemoryMerge(hooks)
	p.c.live, p.c.sess = hooks.Live, mgr
	mgr.SetPersonal(p.c.personalHooks())
	p.start()
	s, err := mgr.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: t.TempDir(), Account: account.BoxAccount, Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Kill(s.ID) })
	if s.ConfigDir != d.old {
		t.Fatalf("the session runs in %q", s.ConfigDir)
	}
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	// Which chat it is on is not known here, so both wait.
	combineEventually(t, "the first run", func() bool { return p.st.Personal().Result.Waiting == 2 && !p.c.Status().Running })
	if l := mgr.List(); len(l) != 1 || l[0].Account == account.BoxAccount {
		t.Fatalf("the list shows %+v", l)
	}
	for range 3 { // as the worker, a later start and a second worker would
		p.st.MergeCombinedMemory()
		p.st.MergeSplitMemory()
	}
	if files(t, d.old)["projects/"+slug+"/memory/build.md"] == "" || len(d.auditRows("memory_merge")) != 0 {
		t.Fatal("the memory of a running session was merged")
	}
	if err := mgr.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	if r := p.st.Personal().Result; r.Chats != 2 || r.Waiting != 0 {
		t.Fatalf("%+v", r)
	}
	if len(d.auditRows("memory_merge")) != 1 || files(t, d.home)[".claude/projects/"+slug+"/memory/build.md"] == "" {
		t.Fatal("the memory was not merged after it ended")
	}
}

// The token saved last wins, read from the store's own times. The store is
// locked: nothing is decrypted.
func TestCombineToken(t *testing.T) {
	data := t.TempDir()
	keeper := secretstore.NewFakeKeeper(true)
	st := secretstore.Open(data, keeper, nopStoreAudit{})
	if err := st.Init([]byte("a passphrase for the test"), "test"); err != nil {
		t.Fatal(err)
	}
	env, err := secretchain.New(nil, st)
	if err != nil {
		t.Fatal(err)
	}
	own, err := secretchain.New([]config.SecretSource{{Type: "store"}}, st)
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]string{}
	pick := func() string {
		return combineToken(
			func(a account.Account) (secretchain.Presence, error) {
				return secretchain.AccountTokenPresence(env, own, a)
			},
			func(a account.Account) (time.Time, bool) { return secretchain.AccountTokenSaved(env, own, a) },
			func(id, self string) bool { return claims[id] != "" && claims[id] != self })
	}
	defID, boxID := account.TokenID(account.Default), account.TokenID(account.BoxAccount)
	if got := pick(); got != "" {
		t.Fatalf("none saved: %q", got)
	}
	entry := func(id string, at time.Time) {
		t.Helper()
		m, err := filepath.Glob(filepath.Join(data, "store", "values", id+".*"))
		if err != nil || len(m) != 1 {
			t.Fatalf("entry of %s: %v %v", id, m, err)
		}
		if err := os.Chtimes(m[0], at, at); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	lock := func() {
		t.Helper()
		if err := st.Lock("test"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Get(boxID); err == nil {
			t.Fatal("the store is not locked")
		}
	}
	unlock := func() {
		t.Helper()
		if err := st.Unlock([]byte("a passphrase for the test"), time.Hour, "test"); err != nil {
			t.Fatal(err)
		}
	}
	unlock()
	if err := st.Set(defID, []byte("marker-1"), "test"); err != nil {
		t.Fatal(err)
	}
	lock()
	if got := pick(); got != defID {
		t.Fatalf("only default's: %q", got)
	}
	unlock()
	if err := st.Set(boxID, []byte("marker-2"), "test"); err != nil {
		t.Fatal(err)
	}
	lock()
	for _, c := range []struct {
		def, box time.Time
		want     string
	}{{now.Add(-time.Hour), now, boxID}, {now, now.Add(-time.Hour), defID}, {now, now, boxID}} {
		entry(defID, c.def)
		entry(boxID, c.box)
		if got := pick(); got != c.want {
			t.Errorf("default's at %s, claude-box's at %s: %q", c.def, c.box, got)
		}
	}
	// Default's id is read by another entry, so its value may be that entry's:
	// never the token. Claude-box's is what its boxes sign in with already.
	entry(defID, now)
	entry(boxID, now.Add(-time.Hour))
	claims[defID], claims[boxID] = "accounts/default.token_secret", "accounts/claude-box.token_secret"
	if got := pick(); got != defID {
		t.Errorf("their own claims: %q", got)
	}
	claims[defID] = "static_tokens/other"
	if got := pick(); got != boxID {
		t.Errorf("default's id is another entry's: %q", got)
	}
	claims[boxID] = "accounts/work.token_secret"
	if got := pick(); got != boxID {
		t.Errorf("both are read by another entry: %q", got)
	}
	claims[defID] = ""
	entry(boxID, now.Add(time.Hour))
	if got := pick(); got != defID {
		t.Errorf("claude-box's is read by another entry: %q", got)
	}
	claims[boxID] = ""
	unlock()
	if err := st.Remove(defID, "test"); err != nil {
		t.Fatal(err)
	}
	lock()
	if got := pick(); got != boxID {
		t.Fatalf("only claude-box's: %q", got)
	}
	unlock()
	if err := errors.Join(st.Remove(boxID, "test"), st.Set(defID, []byte("marker-3"), "test")); err != nil {
		t.Fatal(err)
	}
	lock()
	claims[defID] = "static_tokens/other"
	if got := pick(); got != "" {
		t.Fatalf("only another entry's value: %q", got)
	}
}

type nopStoreAudit struct{}

func (nopStoreAudit) RecordStore(secretstore.Event) error { return nil }

func TestCombineKeptAside(t *testing.T) {
	root := t.TempDir()
	keep := func(ws, acct, profile, path string) {
		t.Helper()
		dir := box.KeptStoreDir(root, box.ConversationsKey("TEST", ws, acct, profile))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		st := box.KeptState{Profile: profile, Workspace: ws, Account: acct}
		if path != "" {
			st.Kept = []box.KeptEntry{{Path: path, Status: "kept"}}
		}
		b, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep("/w/a", "", "both", ".tool")
	keep("/w/b", "default", "both", ".tool")         // the same project in another folder: said once
	keep("/w/a", "", "nothing kept", "")             // no folder to speak of
	keep("/w/a", "", "only default", ".tool")        // its boxes stay on default
	keep("/w/a", account.BoxAccount, "old", ".tool") // not aside: still used
	keep("/w/a", "work", "another account", ".tool")
	asked := func(ws, acct, profile string) bool {
		if acct != account.BoxAccount {
			t.Errorf("asked for the state of %q", acct)
		}
		return profile != "only default"
	}
	got, err := combineKeptAside(root, "TEST", asked)()
	if err != nil || !slices.Equal(got, []string{"both"}) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestOtherAccountName(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	other := otherAccountName(p.st.Canonical)
	for _, n := range []string{"", "default", "claude-box", "work"} {
		if got := other(n); got != "" {
			t.Errorf("before: %q also means %q", n, got)
		}
	}
	if _, err := p.st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]string{"": "claude-box", "default": "claude-box", "claude-box": "default", "work": ""} {
		if got := other(n); got != want {
			t.Errorf("combined: %q also means %q, want %q", n, got, want)
		}
	}
}

// The apps' needs hash is made with the account string a project is stored
// with: an app a person said yes to must not ask again because of Combine, nor
// because of a save from the form that now shows default.
func TestCombineKeepsWhatTheNeedsHashReads(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	profiles, err := store.Open(filepath.Join(d.data, "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	pm := web.NewProfileManager(nil, nil, config.RuntimeBox, nil, profiles, func([]config.AgentConfig) {})
	pm.SetAccounts(p.st)
	if err := pm.Save(config.AgentConfig{Name: "p", Bin: "claude", Account: account.BoxAccount}); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		n, err := appsWiring(appsDeps{projects: pm, canonical: p.st.Canonical}).svc.Project("p")
		if err != nil {
			t.Fatal(err)
		}
		// What the person reads is default, once it is.
		if n.OnDefault != p.st.Personal().Combined {
			t.Errorf("shown as the default account: %v, combined: %v", n.OnDefault, p.st.Personal().Combined)
		}
		return n.Account
	}
	before := read()
	if _, err := p.st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != before {
		t.Fatalf("after Combine: %q, was %q", got, before)
	}
	if err := pm.Save(config.AgentConfig{Name: "p", Bin: "claude", Account: account.Default, Args: []string{"--verbose"}}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != before {
		t.Fatalf("after a save: %q, was %q", got, before)
	}
}

// fakeRestorer is a session manager that says, at its restore, what is set.
type fakeRestorer struct {
	fakeCombineSessions
	t       *testing.T
	d       *combineData
	clones  *cloneHooks
	hooks   *session.PersonalHooks
	live    bool // a Host session of the old folder is back after the restore
	restore int
}

func (f *fakeRestorer) SetPersonal(h session.PersonalHooks) { f.hooks = &h }
func (f *fakeRestorer) List() []session.Info {
	if f.live {
		return []session.Info{{ConfigDir: f.d.old, Runtime: config.RuntimeHost}}
	}
	return nil
}

func (f *fakeRestorer) Reconcile() error {
	f.restore++
	if f.hooks == nil || f.clones.placeNotes == nil {
		f.t.Fatalf("restored before all is set: hooks %v, notes %v", f.hooks != nil, f.clones.placeNotes != nil)
	}
	if name, combined := f.hooks.Alias(); name != account.BoxAccount || !combined || f.hooks.Canonical(name) != account.Default ||
		f.hooks.Dir() != f.d.old || f.hooks.Default() != filepath.Join(f.d.home, ".claude") {
		f.t.Errorf("the hooks say %q %v", name, combined)
	}
	if err := f.hooks.MoveNow(context.Background(), sidA); err == nil {
		f.t.Error("a chat moved during the restore")
	}
	if !isThere(filepath.Join(f.d.data, "accounts", "sharing", "claude", "projects", slug, "memory", "n.md")) {
		f.t.Error("memory was merged before the restore")
	}
	f.live = true
	return errors.New("one session is lost") // the rest goes on
}

// Boot, first half: the hooks and the notes' place are set when the sessions are
// restored, and memory is merged only after.
func TestRestoreSessionsOrder(t *testing.T) {
	d := newCombineData(t)
	st, err := account.Open(filepath.Join(d.data, "accounts.json"), d.data, filepath.Join(d.home, ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Create(account.Account{Name: "sharing", Provider: account.ProviderClaude}); err != nil {
		t.Fatal(err)
	}
	split := filepath.Join(d.data, "accounts", "sharing", "claude", "projects", slug, "memory", "n.md")
	d.put(t, split, "n\n")
	if _, err := st.Update("sharing", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	f := &fakeRestorer{t: t, d: d, clones: &cloneHooks{}}
	c := restoreSessions(f, st, f.clones, d.audit)
	if f.restore != 1 {
		t.Fatalf("restored %d times", f.restore)
	}
	if fi, err := os.Lstat(filepath.Dir(split)); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the split memory was not merged: %v", err)
	}
	// The session that came back counts as live from here on.
	if !c.live(account.BoxAccount) || c.live("sharing") {
		t.Error("the restored session does not count")
	}
}

// passOrder is the usage data, saying when its passes start.
type passOrder struct {
	*analytics.Service
	started chan bool // whether the worker ran by then
	held    *bool
	c       *combiner
}

func (p passOrder) HoldUntil(over <-chan struct{}) { *p.held = true; p.Service.HoldUntil(over) }

func (p passOrder) Start(ctx context.Context) {
	p.started <- *p.held && p.c.started.Load() && p.c.paused != nil
	p.Service.Start(ctx)
}

// Boot, second half, with the real usage data: the hold and both pauses are set
// before anything starts, and the first pass runs only after the worker's look.
func TestCombineStartWithOrder(t *testing.T) {
	d := newCombineData(t)
	p := d.open(t)
	if _, err := p.st.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	late := filepath.Join(d.home, ".claude", "projects", slug, sidD+".jsonl")
	d.put(t, late, usageLine(sidD, 7))
	block := make(chan struct{})
	p.sess.block, p.c.paused = block, nil
	held, boxPaused := false, false
	passes := passOrder{p.svc, make(chan bool, 1), &held, p.c}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := p.c.startWith(ctx, passes, p.svc.Paused, func(pause box.Pause) { boxPaused = pause != nil && held && !p.c.started.Load() })
	if !<-passes.started || !boxPaused {
		t.Fatalf("started before all is set (box pause %v)", boxPaused)
	}
	seen := func() bool {
		rows, err := p.svc.Sessions("2026-08-01", "2026-08-31", 100, analytics.Where{})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(fmt.Sprintf("%+v", rows), sidD)
	}
	time.Sleep(50 * time.Millisecond)
	if seen() {
		t.Fatal("a pass ran before the worker's first look was over")
	}
	close(block)
	combineEventually(t, "the first pass", seen)
	cancel()
	stop()
}

// What no test runs is serve itself: that it calls both halves, the first with
// the box layer set, hands every mover what openUsage gave, and stops the worker
// before the usage data closes. What those parts do together is tested by
// behaviour: TestCombineWithUsageOffCountsOnce and the ones after it.
func TestServeCallsTheCombineWiring(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src, at := string(b), 0
	for _, line := range []string{"mgr.SetBoxes(boxes)", "combine := restoreSessions(",
		"svc, usage := openUsage(cfg, home, dataDir)", "boxes.SetAdoptHook(usage.Adoption)", "boxPause = boxes.SetPause",
		"stopCombine := combine.startWith(analyticsCtx, passes, usage.Paused, boxPause)", "stopCombine() //", "analyticsSvc.Close()", "httpSrv.Serve(ln)"} {
		i := strings.Index(src[at:], line)
		if i < 0 {
			t.Fatalf("main.go: %q is not there, or not after what comes before it", line)
		}
		at += i
	}
}
