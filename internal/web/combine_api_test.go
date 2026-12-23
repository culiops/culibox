package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/session"
)

const (
	combinePath  = "/api/accounts/claude-box/combine"
	separatePath = "/api/accounts/claude-box/keep-separate"
)

// fakeCombiner is serve's part over the real account store.
type fakeCombiner struct {
	st     *account.Store
	err    error
	status CombineStatus
	calls  []string
}

func (f *fakeCombiner) Combine(actor string) error {
	f.calls = append(f.calls, "combine "+actor)
	if f.err != nil {
		return f.err
	}
	if f.st.Personal().Combined {
		return nil
	}
	if f.st.CombineOffer() == "" {
		return ErrNothingToCombine
	}
	_, err := f.st.RecordCombined(account.TokenID(account.BoxAccount))
	return err
}

func (f *fakeCombiner) KeepSeparate(actor string) error {
	f.calls = append(f.calls, "separate "+actor)
	if f.err != nil {
		return f.err
	}
	if f.st.CombineOffer() == "" {
		return ErrNothingToCombine
	}
	return f.st.KeepSeparate()
}

func (f *fakeCombiner) Status() CombineStatus { return f.status }

func combineAPIServer(t *testing.T, box bool) (*Server, *fakeCombiner) {
	t.Helper()
	s, _, _ := acctServer(t)
	if box {
		if _, err := s.Accounts.Create(account.Account{Name: account.BoxAccount, Provider: account.ProviderClaude, TokenSecret: account.TokenID(account.BoxAccount), InheritPersonal: true}); err != nil {
			t.Fatal(err)
		}
	}
	def, err := s.Accounts.Resolve(account.Default)
	if err != nil {
		t.Fatal(err)
	}
	s.Home = filepath.Dir(def.ConfigDir)
	f := &fakeCombiner{st: s.Accounts}
	s.Combiner = f
	return s, f
}

func page(s *Server, method, path string) *httptest.ResponseRecorder {
	return do(s.handleAccount, storeReq(method, path, "", "http://"+host, credCookie))
}

// rows is GET /api/accounts by name.
func accountRows(t *testing.T, s *Server) map[string]map[string]any {
	t.Helper()
	w := do(s.handleAccounts, storeReq("GET", "/api/accounts", "", "", credCookie))
	var l []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	out := map[string]map[string]any{}
	for _, r := range l {
		out[r["name"].(string)] = r
	}
	return out
}

func combineReply(t *testing.T, s *Server) (state, line string, result account.CombineResult) {
	t.Helper()
	w := page(s, "GET", "/api/accounts/combine")
	var got struct {
		State, Line string
		Result      *account.CombineResult
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Result == nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return got.State, got.Line, *got.Result
}

func TestCombineOfferRows(t *testing.T) {
	s, _ := combineAPIServer(t, true)
	if _, err := s.Accounts.Create(account.Account{Name: "work", Provider: account.ProviderClaude, TokenSecret: account.TokenID("work")}); err != nil {
		t.Fatal(err)
	}
	r := accountRows(t, s)
	if r["claude-box"]["combine"] != "offer" || r["default"]["combine"] != nil || r["work"]["combine"] != nil || r["default"]["aka"] != nil {
		t.Fatalf("rows = %v", r)
	}
	if state, line, _ := combineReply(t, s); state != "none" || line != "" {
		t.Fatalf("before: %q %q", state, line)
	}
	if w := page(s, "POST", separatePath); w.Code != 204 {
		t.Fatalf("keep separate: %d %s", w.Code, w.Body)
	}
	if r = accountRows(t, s); r["claude-box"]["combine"] != "separate" {
		t.Fatalf("kept separate: %v", r["claude-box"])
	}
	// A second token on the row brings no offer back.
	s.accountTokenChanged(account.BoxAccount, "")
	if _, err := s.Accounts.Update(account.BoxAccount, account.TokenID(account.BoxAccount), true); err != nil {
		t.Fatal(err)
	}
	if r = accountRows(t, s); r["claude-box"]["combine"] != "separate" {
		t.Fatalf("after a new token: %v", r["claude-box"])
	}
	if w := page(s, "POST", combinePath); w.Code != 202 {
		t.Fatalf("combine after keep separate: %d %s", w.Code, w.Body)
	}
	r = accountRows(t, s)
	aka, _ := r["default"]["aka"].([]any)
	if r["claude-box"] != nil || len(aka) != 1 || aka[0] != "claude-box" || r["work"] == nil {
		t.Fatalf("combined: %v", r)
	}
	if w := page(s, "POST", combinePath); w.Code != 202 {
		t.Fatalf("combine again: %d %s", w.Code, w.Body)
	}
	if w := page(s, "POST", separatePath); w.Code != 409 {
		t.Fatalf("keep separate once combined: %d %s", w.Code, w.Body)
	}
}

func TestCombineRefusals(t *testing.T) {
	for _, path := range []string{combinePath, separatePath} {
		s, f := combineAPIServer(t, true)
		same := "http://" + host
		for name, c := range map[string]struct {
			method, origin string
			kind           credKind
			code           int
		}{
			"bearer":           {"POST", same, credBearer, 403},
			"no credential":    {"POST", same, credNone, 403},
			"no origin":        {"POST", "", credCookie, 403},
			"another origin":   {"POST", "http://evil.example", credCookie, 403},
			"get":              {"GET", same, credCookie, 405},
			"delete":           {"DELETE", same, credCookie, 405},
			"put as a setting": {"PUT", same, credCookie, 405},
		} {
			if w := do(s.handleAccount, storeReq(c.method, path, "", c.origin, c.kind)); w.Code != c.code {
				t.Errorf("%s %s: %d %s, want %d", name, path, w.Code, w.Body, c.code)
			}
		}
		if len(f.calls) != 0 || s.Accounts.CombineOffer() != "offer" {
			t.Fatalf("a refused request did something: %v", f.calls)
		}
		if w := page(s, "POST", path); w.Code >= 300 || len(f.calls) != 1 || !strings.HasSuffix(f.calls[0], " "+storeActor) {
			t.Fatalf("%s: %d, calls %v", path, w.Code, f.calls)
		}

		s, _ = combineAPIServer(t, false)
		w := page(s, "POST", path)
		if w.Code != 409 || !strings.Contains(w.Body.String(), "There is no claude-box account") {
			t.Errorf("%s with nothing to combine: %d %s", path, w.Code, w.Body)
		}

		// The cause of a failure is for the log, never for the page.
		s, f = combineAPIServer(t, true)
		f.err = errors.New("audit store: /some/path is full")
		w = page(s, "POST", path)
		if w.Code != 500 || strings.Contains(w.Body.String(), "/some/path") || !strings.Contains(w.Body.String(), "the two accounts are as they were") {
			t.Errorf("%s failed: %d %s", path, w.Code, w.Body)
		}

		s, _ = combineAPIServer(t, true)
		s.Combiner = nil
		if w := page(s, "POST", path); w.Code != 404 {
			t.Errorf("%s with no worker: %d", path, w.Code)
		}
	}
}

// Through the whole handler: a page of another site gets nowhere.
func TestCombineIsBehindTheOriginGuard(t *testing.T) {
	s, f := combineAPIServer(t, true)
	h := csrfGuard(http.HandlerFunc(s.handleAccount), nil)
	r := storeReq("POST", combinePath, "", "http://evil.example", credCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || len(f.calls) != 0 {
		t.Fatalf("%d, calls %v", w.Code, f.calls)
	}
}

// default had a token of its own and now uses claude-box's: what its boxes
// reported on the old one goes.
func TestCombineForgetsTheOldTokensQuota(t *testing.T) {
	s, _ := combineAPIServer(t, true)
	s.AccountTokenPresence = func(account.Account) (secretchain.Presence, error) { return secretchain.Present, nil }
	s.BoxFiles = func(string, int64) []session.BoxFile { return nil }
	if _, err := s.Accounts.SetDefaultToken(account.TokenID(account.Default)); err != nil {
		t.Fatal(err)
	}
	if w := page(s, "POST", combinePath); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if accountCutoff(account.Default) == 0 {
		t.Fatal("the old token's readings are still taken")
	}
	s, _ = combineAPIServer(t, true) // default had none: nothing to forget
	if w := page(s, "POST", combinePath); w.Code != 202 || accountCutoff(account.Default) != 0 {
		t.Fatalf("%d, cutoff %d", w.Code, accountCutoff(account.Default))
	}
}

// The page polls the state while a memory merge holds the Store's lock: it gets
// its answer all the same.
func TestCombineStateDuringAMerge(t *testing.T) {
	s, _ := combineAPIServer(t, true)
	note := filepath.Join(s.Accounts.Root(account.BoxAccount), "claude", "projects", "s", "memory", "a.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(note, []byte("A"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := page(s, "POST", combinePath); w.Code != 202 {
		t.Fatal(w.Code)
	}
	s.Accounts.SetMemoryMerge(account.MergeHooks{})
	merged := make(chan struct{})
	err := s.Accounts.WithMemory(note, func(string, string) error {
		go func() { defer close(merged); _, _ = s.Accounts.MergeCombinedMemory() }()
		held := make(chan struct{})
		for { // until the merge waits for this function with the Store's lock held
			go func() { _ = s.Accounts.CombineOffer(); held <- struct{}{} }()
			select {
			case <-held:
				time.Sleep(time.Millisecond)
				continue
			case <-time.After(200 * time.Millisecond):
			}
			break
		}
		defer func() { go func() { <-held }() }()
		got := make(chan int, 1)
		go func() { got <- page(s, "GET", "/api/accounts/combine").Code }()
		select {
		case code := <-got:
			if code != 200 {
				t.Errorf("code %d", code)
			}
		case <-time.After(5 * time.Second):
			t.Error("the state waits for the merge")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-merged
}

func TestCombineState(t *testing.T) {
	s, f := combineAPIServer(t, true)
	if w := page(s, "POST", combinePath); w.Code != 202 {
		t.Fatal(w.Code)
	}
	f.status.Running = true
	if st, line, _ := combineReply(t, s); st != "running" || line != "Combined." {
		t.Fatalf("running: %q %q", st, line)
	}
	f.status.Running = false
	if err := s.Accounts.SaveCombineResult(false, account.CombineResult{Chats: 46, Waiting: 2}); err != nil {
		t.Fatal(err)
	}
	if st, line, r := combineReply(t, s); st != "waiting" || line != "Combined. 46 chats moved to ~/.claude. 2 move when their sessions end." || r.Chats != 46 || r.Waiting != 2 {
		t.Fatalf("waiting: %q %q %+v", st, line, r)
	}
	f.status.Failed = true
	if _, line, _ := combineReply(t, s); !strings.HasSuffix(line, " Some of it could not be done yet. CuliBox tries again, and its log says why.") {
		t.Fatalf("failed: %q", line)
	}
	f.status.Failed = false
	if err := s.Accounts.SaveCombineResult(true, account.CombineResult{Chats: 48}); err != nil {
		t.Fatal(err)
	}
	if st, line, _ := combineReply(t, s); st != "done" || line != "Combined. 48 chats moved to ~/.claude." {
		t.Fatalf("done: %q %q", st, line)
	}
	f.status.Running = true // a run after the last one finds nothing: still done
	if st, _, _ := combineReply(t, s); st != "done" {
		t.Fatalf("done, and it looks again: %q", st)
	}
}

func TestCombineLine(t *testing.T) {
	for _, c := range []struct {
		r    account.CombineResult
		done bool
		want string
	}{
		{account.CombineResult{Chats: 46}, true, "Combined. 46 chats moved to ~/.claude."},
		{account.CombineResult{Chats: 1}, true, "Combined. 1 chat moved to ~/.claude."},
		{account.CombineResult{Chats: 1, Waiting: 1}, false, "Combined. 1 chat moved to ~/.claude. 1 moves when its session ends."},
		{account.CombineResult{Waiting: 1}, false, "Combined. 1 chat moves to ~/.claude when its session ends."},
		{account.CombineResult{Waiting: 2}, false, "Combined. 2 chats move to ~/.claude when their sessions end."},
		{account.CombineResult{Waiting: 2, Blocked: account.BlockedUsageData}, false,
			"Combined. 2 chats stay in the old folder for now: the usage database cannot be opened, and a move without it would count their usage twice. " +
				"New sessions start as usual. The command culibox doctor says what to do."},
		{account.CombineResult{Chats: 3, Waiting: 1, Blocked: account.BlockedUsageData}, false,
			"Combined. 3 chats moved to ~/.claude. 1 chat stays in the old folder for now: the usage database cannot be opened, and a move without it would count its usage twice. " +
				"New sessions start as usual. The command culibox doctor says what to do."},
		{account.CombineResult{}, false, "Combined."},
		{account.CombineResult{}, true, "Combined. There were no chats to move."},
		{account.CombineResult{Taken: []string{"-p/a.jsonl"}}, true,
			"Combined. 1 item stays in the old folder, because its name is taken or it is a link: -p/a.jsonl."},
		{account.CombineResult{Chats: 2, Taken: []string{"a", "b"}}, true,
			"Combined. 2 chats moved to ~/.claude. 2 items stay in the old folder, because their names are taken or they are links: a, b."},
		{account.CombineResult{Chats: 2, Taken: []string{"a", "b", "c", "d", "e"}}, true,
			"Combined. 2 chats moved to ~/.claude. 5 items stay in the old folder, because their names are taken or they are links: a, b, c and 2 more."},
		{account.CombineResult{Chats: 2, InheritOff: true}, true,
			"Combined. 2 chats moved to ~/.claude. \"Bring my own CLAUDE.md, settings, agents and commands into boxes\" was turned off, because the two accounts differed."},
		{account.CombineResult{Chats: 2, KeptAside: []string{"api"}}, true,
			"Combined. 2 chats moved to ~/.claude. The folders default kept for project api stay on disk, but its boxes use the ones of claude-box."},
		{account.CombineResult{Chats: 2, KeptAside: []string{"api", "web"}}, true,
			"Combined. 2 chats moved to ~/.claude. The folders default kept for projects api, web stay on disk, but their boxes use the ones of claude-box."},
		{account.CombineResult{Chats: 2, NotesLeft: 1}, false,
			"Combined. 2 chats moved to ~/.claude. The memory notes of 1 project are still in the old folder. The command culibox doctor says why."},
		{account.CombineResult{NotesLeft: 3}, false,
			"Combined. The memory notes of 3 projects are still in the old folder. The command culibox doctor says why."},
	} {
		got := combineLine(c.r, "~/.claude", c.done, false)
		if got != c.want {
			t.Errorf("%+v:\n got %q\nwant %q", c.r, got, c.want)
		}
		if strings.Contains(got, "\u2014") {
			t.Errorf("an em dash in %q", got)
		}
	}
}
