package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// listLauncher adds to pastLauncher what only the list asks.
type listLauncher struct {
	*pastLauncher
	blocked, waits bool
	dirs           map[string]string // config folders of named accounts
	github         *config.GitHubBinding
}

func (l *listLauncher) HostBlockFor(string) (string, error) {
	if l.blocked {
		return "it may only run in a box", nil
	}
	return "", nil
}

func (l *listLauncher) WaitsForStore(launcher.SpawnSpec) bool { return l.waits }

func (l *listLauncher) GitHubFor(string) *config.GitHubBinding { return l.github }

func (l *listLauncher) AccountFor(spec launcher.SpawnSpec) (account.Resolved, error) {
	if spec.Account == "" || spec.Account == account.Default {
		return l.acct, nil
	}
	dir, ok := l.dirs[spec.Account]
	if !ok {
		return account.Resolved{}, account.ErrUnknown
	}
	return account.Resolved{Account: account.Account{Name: spec.Account, Provider: account.ProviderClaude}, ConfigDir: dir}, nil
}

// listRig is a pastRig whose list knows one project, "claude", and its folder.
type listRig struct {
	*pastRig
	l        *listLauncher
	projects []config.AgentConfig
	folders  []string
	accounts []string
	takes    func(string) bool
}

func newListRig(t *testing.T, runtime string) *listRig {
	t.Helper()
	r := &listRig{pastRig: newPastRig(t, runtime), projects: []config.AgentConfig{{Name: "claude"}}}
	r.cwd = realDir(t)
	if runtime == config.RuntimeBox {
		r.convDir(t)
	}
	r.folders = []string{r.cwd}
	r.takes = func(string) bool { return true }
	r.l = &listLauncher{pastLauncher: r.pastRig.l, dirs: map[string]string{}}
	r.m.launcher = r.l
	r.m.procStart = nil
	r.m.SetPastKnown(func() ([]config.AgentConfig, []string, []string) { return r.projects, r.folders, r.accounts })
	r.m.SetPastFolder(func(p string) bool { return r.takes(p) })
	r.m.past.keep = time.Nanosecond // each look sees what the test just did
	r.m.past.wait = 20 * time.Second
	return r
}

// chat writes a transcript of sid, as Claude Code would in cwd, and returns its path.
func (r *listRig) file(t *testing.T, sid, cwd, title string, mtime time.Time) string {
	t.Helper()
	root := filepath.Join(r.home, ".claude", "projects")
	if r.l.runtime == config.RuntimeBox {
		root = r.convDir(t)
	}
	return writeChat(t, root, projectDirName(cwd), sid, cwd, title, mtime)
}

func writeChat(t *testing.T, root, folder, sid, cwd, title string, mtime time.Time) string {
	t.Helper()
	line := func(v map[string]any) string {
		v["sessionId"], v["cwd"], v["timestamp"] = sid, cwd, "2026-03-01T10:00:00Z"
		b, _ := json.Marshal(v)
		return string(b) + "\n"
	}
	body := line(map[string]any{"type": "user", "gitBranch": "feat/x", "message": map[string]any{"role": "user", "content": "first words of " + sid + "\n\nand a second line"}})
	if title != "" {
		body += line(map[string]any{"type": "ai-title", "aiTitle": title})
	}
	p := filepath.Join(root, folder, sid+".jsonl")
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(body), 0o600), os.Chtimes(p, mtime, mtime)); err != nil {
		t.Fatal(err)
	}
	return p
}

// ran starts a conversation in mode and ends it; its transcript is there and its
// row is gone from the sidebar.
func (r *listRig) ran(t *testing.T, mode string) (pastsessions.Place, string) {
	t.Helper()
	s := r.begin(t, mode, givenID)
	r.file(t, s.givenID, r.cwd, "Title of it", time.Now())
	r.st.MarkSeen(s.place(), s.givenID)
	ends(t, s)
	r.m.removeSession(s.ID, s)
	return s.place(), s.givenID
}

func (r *listRig) page(t *testing.T) PastPage {
	t.Helper()
	p, err := r.m.PastSessions(context.Background(), PastQuery{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// row is the row of id, which must be there; the item must say the same.
func (r *listRig) row(t *testing.T, id string) PastRow {
	t.Helper()
	p := r.page(t)
	i := slices.IndexFunc(p.Rows, func(w PastRow) bool { return w.ID == id })
	if i < 0 {
		t.Fatalf("%s is not listed: %+v", id, p.Rows)
	}
	w := p.Rows[i]
	it, err := r.m.pastFind(pastsessions.Place(w.Place), id)
	if err != nil {
		t.Fatalf("%s is listed but not found: %v", id, err)
	}
	if d := it.LastActivity.Sub(w.LastActivity); d > 0 && d < 10*time.Second {
		it.LastActivity = w.LastActivity // both are "now"
	}
	if it.PastRow != w {
		t.Fatalf("found\n%+v\nlisted\n%+v", it.PastRow, w)
	}
	return w
}

func (r *listRig) wantState(t *testing.T, id, state, reason string) PastRow {
	t.Helper()
	w := r.row(t, id)
	if w.State != state || w.Reason != reason {
		t.Fatalf("state %q %q, want %q %q", w.State, w.Reason, state, reason)
	}
	if w.State != PastOpen && w.State != PastReady && w.SessionID != "" || w.State != PastOff && w.CanNew {
		t.Fatalf("row %+v offers what its state does not", w)
	}
	return w
}

func (r *listRig) notListed(t *testing.T, id string) {
	t.Helper()
	for _, w := range r.page(t).Rows {
		if w.ID == id {
			t.Fatalf("listed: %+v", w)
		}
	}
}

func tiers(t *testing.T, f func(t *testing.T, r *listRig)) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) { f(t, newListRig(t, runtime)) })
	}
}

func TestPastReady(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		w := r.wantState(t, id, PastReady, "")
		if w.Title != "Title of it" || w.Project != "claude" || w.Tier != r.l.runtime || w.Cwd != r.cwd || w.Account != account.Default ||
			w.Branch != "feat/x" || w.SessionID != "" || w.Place != string(p) || time.Since(w.LastActivity) > time.Minute {
			t.Fatalf("row %+v", w)
		}
		it, _ := r.m.pastFind(p, id)
		if it.facts == nil || it.facts.Permission != "auto" || !it.known {
			t.Fatalf("facts %+v", it.facts)
		}
		pg := r.page(t)
		if !slices.Equal(pg.Projects, []string{"claude"}) || pg.Total != 1 || pg.Unreadable || pg.Unmatched != 0 {
			t.Fatalf("page %+v", pg)
		}
	})
}

func TestPastOpenInASession(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		s := r.begin(t, "auto", givenID)
		r.file(t, s.givenID, r.cwd, "", time.Now())
		if w := r.wantState(t, s.givenID, PastOpen, ""); w.SessionID != s.ID || w.Title != "first words of "+s.givenID {
			t.Fatalf("row %+v", w)
		}
	})
}

// Between the click and the session there is only the claim.
func TestPastOpenByAClaim(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		c, err := r.m.claimConversation([]pastsessions.Place{p}, id, "")
		if err != nil {
			t.Fatal(err)
		}
		r.wantState(t, id, PastOpen, ErrConversationBusy.Error())
		c.release()
		r.wantState(t, id, PastReady, "")
	})
}

func TestPastOpenElsewhere(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	_, id := r.ran(t, "auto")
	reg := filepath.Join(r.home, ".claude", "sessions", strconv.Itoa(os.Getpid())+".json")
	if err := errors.Join(os.MkdirAll(filepath.Dir(reg), 0o700), os.WriteFile(reg, []byte(`{"sessionId":"`+id+`"}`), 0o600)); err != nil {
		t.Fatal(err)
	}
	if w := r.wantState(t, id, PastOpen, "Open in a terminal or another CuliBox"); w.SessionID != "" {
		t.Fatalf("row %+v", w)
	}
}

func TestPastOff(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		runtime      string // "" both
		canNew       bool
		do           func(t *testing.T, r *listRig, p pastsessions.Place, id string)
	}{
		{"project gone", "The project claude is gone", "", true, func(t *testing.T, r *listRig, _ pastsessions.Place, _ string) { r.projects = nil }},
		{"folder gone", "The folder this ran in is gone", "", false, func(t *testing.T, r *listRig, _ pastsessions.Place, _ string) { remove(t, r.cwd) }},
		{"folder is a file now", "The folder this ran in is gone", "", false, func(t *testing.T, r *listRig, _ pastsessions.Place, _ string) {
			remove(t, r.cwd)
			if err := os.WriteFile(r.cwd, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"account gone", "The account work is gone", "", true, func(t *testing.T, r *listRig, p pastsessions.Place, id string) {
			e, _ := r.st.Get(p, id)
			e.Account = "work"
			if e.Runtime == config.RuntimeHost {
				e.Place = pastsessions.HostPlace("work")
				r.st.Remove(p, id)
				r.st.Put(e)
				remove(t, filepath.Join(r.home, ".claude", "projects"))
				return
			}
			r.st.Put(e)
		}},
		{"key changed", "The project does not keep its conversations there now, so this one cannot be continued", config.RuntimeBox, true, func(t *testing.T, r *listRig, p pastsessions.Place, id string) {
			// The folder is a link now, to another one: a box would mount that.
			remove(t, r.cwd)
			if err := os.Symlink(realDir(t), r.cwd); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		tiers(t, func(t *testing.T, r *listRig) {
			if tc.runtime != "" && tc.runtime != r.l.runtime {
				t.Skip()
			}
			t.Run(tc.name, func(t *testing.T) {
				p, id := r.ran(t, "auto")
				tc.do(t, r, p, id)
				if w := r.wantState(t, id, PastOff, tc.reason); w.CanNew != tc.canNew {
					t.Fatalf("can new = %v", w.CanNew)
				}
				// Only what is off has no form: nothing can be started from it.
				if d, err := r.m.PastItem(pastsessions.Place(r.row(t, id).Place), id); err != nil || d.Form != nil {
					t.Fatalf("form %+v, %v", d.Form, err)
				}
			})
		})
	}
}

func remove(t *testing.T, p string) {
	t.Helper()
	// Only below the folder this run's tests get theirs in.
	if top := filepath.Dir(filepath.Dir(t.TempDir())); !strings.HasPrefix(p, filepath.Join(top, "Test")) {
		t.Fatalf("%s is not the test's", p)
	}
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
}

func TestPastPrivateCopy(t *testing.T) {
	setup := func(t *testing.T) (*listRig, string) {
		r := newListRig(t, config.RuntimeBox)
		copyOf := config.AgentConfig{Name: "claude", Runtime: config.RuntimeBox, DefaultCwd: r.cwd, CloneOf: "/home/user/repo"}
		if _, err := copyOf.Clone(); err != nil {
			t.Fatal(err)
		}
		r.projects = []config.AgentConfig{copyOf}
		p, id := r.ran(t, "auto")
		e, _ := r.st.Get(p, id)
		e.CloneOf = copyOf.CloneOf
		r.st.Put(e)
		return r, id
	}
	t.Run("ready", func(t *testing.T) {
		r, id := setup(t)
		if w := r.wantState(t, id, PastReady, ""); w.Tier != "copy" {
			t.Fatalf("tier %q", w.Tier)
		}
	})
	t.Run("gone", func(t *testing.T) {
		r, id := setup(t)
		remove(t, r.cwd)
		r.wantState(t, id, PastOff, "The private copy is gone")
	})
	t.Run("the project works elsewhere now", func(t *testing.T) {
		for _, change := range []func(*config.AgentConfig){
			func(c *config.AgentConfig) { c.CloneOf = "" },
			func(c *config.AgentConfig) { c.CloneOf = "/home/user/other" },
			func(c *config.AgentConfig) { c.DefaultCwd = "/home/user/copy2" },
		} {
			r, id := setup(t)
			change(&r.projects[0])
			if w := r.wantState(t, id, PastOff, pastMoved); w.CanNew {
				t.Error("a new session is offered in a copy its project left")
			}
		}
	})
}

// Each of these opens New session, filled in as the conversation was.
func TestPastForm(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		runtime      string // "" both
		do           func(t *testing.T, r *listRig, p pastsessions.Place, id string)
	}{
		{"no facts", "From before CuliBox kept this list", "", func(t *testing.T, r *listRig, p pastsessions.Place, id string) {
			e, _ := r.st.Get(p, id)
			e.Launch = nil
			r.st.Put(e)
		}},
		{"facts of another format", "From before CuliBox kept this list", "", func(t *testing.T, r *listRig, p pastsessions.Place, id string) {
			e, _ := r.st.Get(p, id)
			e.Launch = json.RawMessage(`{"v":99,"permission":"auto"}`)
			r.st.Put(e)
		}},
		{"one change", "Permission mode is now Bypass", "", func(t *testing.T, r *listRig, p pastsessions.Place, id string) {
			r.setFacts(t, p, id, func(f *LaunchFacts) { f.Permission = "plan" })
			r.setOptions(t, p, id, map[string]any{config.PermissionModeKey: "bypassPermissions"})
		}},
		{"two changes", "Permission mode is now Auto, and 1 more change", config.RuntimeHost, func(t *testing.T, r *listRig, p pastsessions.Place, id string) {
			r.setFacts(t, p, id, func(f *LaunchFacts) { f.HostDrops = nil; f.Permission = "bypassPermissions" })
		}},
		{"three changes", "Permission mode is now Auto, and 2 more changes", config.RuntimeHost, func(t *testing.T, r *listRig, p pastsessions.Place, id string) {
			r.setFacts(t, p, id, func(f *LaunchFacts) {
				f.HostDrops, f.HostKeeps, f.Permission = nil, []string{"GitHub"}, "bypassPermissions"
			})
		}},
		{"its reach is not known", pastNoReach, "", func(t *testing.T, r *listRig, _ pastsessions.Place, _ string) { r.l.err = errors.New("/secret/path") }},
		{"not on Host any more", "claude no longer runs on Host", config.RuntimeHost, func(t *testing.T, r *listRig, _ pastsessions.Place, _ string) { r.l.blocked = true }},
		{"the store is locked", "The credential store is locked", "", func(t *testing.T, r *listRig, _ pastsessions.Place, _ string) {
			r.l.waits = true
			r.m.SetStoreLocked(func() bool { return true })
		}},
	} {
		tiers(t, func(t *testing.T, r *listRig) {
			if tc.runtime != "" && tc.runtime != r.l.runtime {
				t.Skip()
			}
			t.Run(tc.name, func(t *testing.T) {
				p, id := r.ran(t, "auto")
				tc.do(t, r, p, id)
				r.wantState(t, id, PastForm, tc.reason)
				d, err := r.m.PastItem(p, id)
				if err != nil || d.Form == nil {
					t.Fatalf("form %+v, %v", d.Form, err)
				}
				if f := d.Form; f.Agent != "claude" || !f.AgentLocked || f.Cwd != r.cwd || f.Runtime != r.l.runtime || f.Clone || f.Account != account.Default ||
					f.Reason != tc.reason || f.Options[config.PermissionModeKey] == nil || f.Replyable == nil {
					t.Fatalf("form %+v", f)
				}
			})
		})
	}
}

func (r *listRig) setFacts(t *testing.T, p pastsessions.Place, id string, f func(*LaunchFacts)) {
	t.Helper()
	e, _ := r.st.Get(p, id)
	var facts LaunchFacts
	if err := json.Unmarshal(e.Launch, &facts); err != nil {
		t.Fatal(err)
	}
	f(&facts)
	e.Launch = launchJSON(&facts)
	r.st.Put(e)
}

func (r *listRig) setOptions(t *testing.T, p pastsessions.Place, id string, o map[string]any) {
	t.Helper()
	e, _ := r.st.Get(p, id)
	e.Options = o
	r.st.Put(e)
}

// A store nobody can read yet is no reason to ask when the start needs nothing of it.
func TestPastLockedStoreNotNeeded(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	_, id := r.ran(t, "auto")
	r.m.SetStoreLocked(func() bool { return true })
	r.wantState(t, id, PastReady, "")
}

// The sign-in the first start used is this machine's, so it can be gone.
func TestPastMachineLoginGone(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	logins := []string{launcher.OwnLoginGitHub}
	r.m.SetOwnLogins(func() []string { return logins })
	p, id := r.ran(t, "auto")
	r.l.github = &config.GitHubBinding{}
	e, _ := r.st.Get(p, id)
	e.HostOwnLogin = []string{launcher.OwnLoginGitHub}
	facts, err := r.m.launchFacts(launcher.SpawnSpec{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeHost, Options: e.Options, Account: account.Default, HostOwnLogin: e.HostOwnLogin})
	if err != nil {
		t.Fatal(err)
	}
	e.Launch = launchJSON(&facts)
	r.st.Put(e)
	r.wantState(t, id, PastReady, "")
	logins = nil
	r.wantState(t, id, PastForm, "This machine is no longer signed in to GitHub")
}

// What a boxed agent named itself has no options and no facts of anyone's.
func TestPastReported(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	s := r.begin(t, "bypassPermissions", givenID)
	r.m.noteClaudeSessionID(s, s.ID, mustSID)
	r.file(t, mustSID, r.cwd, "said", time.Now())
	ends(t, s)
	// Its row is still there, and on this very conversation: Restart would start
	// it with the row's rights without a word.
	if w := r.wantState(t, mustSID, PastForm, "CuliBox did not start this one itself, so check the settings first"); w.SessionID != "" {
		t.Fatalf("row %+v", w)
	}
	d, err := r.m.PastItem(s.place(), mustSID)
	if err != nil || d.Form == nil || len(d.Form.Options) != 0 || d.Form.Replyable != nil || d.Permission != "" || d.Form.Agent != "claude" {
		t.Fatalf("detail %+v, form %+v, %v", d, d.Form, err)
	}
}

// Resume of a conversation whose row is still in the sidebar is that row's Restart.
func TestPastRowInTheSidebar(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		s := r.begin(t, "auto", givenID)
		id := s.givenID
		r.file(t, id, r.cwd, "", time.Now())
		ends(t, s)
		if w := r.wantState(t, id, PastReady, ""); w.SessionID != s.ID {
			t.Fatalf("row %+v", w)
		}
		// The record has another start of it by now: this row is not that one.
		r.setFacts(t, s.place(), id, func(f *LaunchFacts) { f.Permission = "plan" })
		r.setOptions(t, s.place(), id, map[string]any{config.PermissionModeKey: "plan"})
		if w := r.wantState(t, id, PastReady, ""); w.SessionID != "" {
			t.Fatalf("Restart of a row with other rights is offered: %+v", w)
		}
		// Restart goes on with the conversation the session was on last.
		r.setFacts(t, s.place(), id, func(f *LaunchFacts) { f.Permission = "auto" })
		r.setOptions(t, s.place(), id, map[string]any{config.PermissionModeKey: "auto"})
		setSID(s, mustSID)
		if w := r.wantState(t, id, PastReady, ""); w.SessionID != "" {
			t.Fatalf("Restart of a row that is on another conversation is offered: %+v", w)
		}
	})
}

// A box conversation nobody recorded is listed when CuliBox can tell whose it is
// from what it knows, and counted when it cannot.
func TestPastBoxWithoutAnEntry(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	r.accounts = []string{"work"}
	r.file(t, "aaaa-1", r.cwd, "old one", time.Now())
	key := r.boxes.ConversationsKeyFor(r.cwd, "work", "claude")
	writeChat(t, box.ConversationsDir(r.data, key), "-w", "aaaa-2", r.cwd, "", time.Now())
	for i := range 3 {
		writeChat(t, box.ConversationsDir(r.data, "0123456789ab"), "-x", fmt.Sprintf("bbbb-%d", i), "/home/user/x", "", time.Now())
	}
	w := r.wantState(t, "aaaa-1", PastForm, "CuliBox has no record of how this was started, so check the settings first")
	if w.Project != "claude" || w.Cwd != r.cwd || w.Tier != "box" || w.Account != account.Default || !w.LastActivity.IsZero() {
		t.Fatalf("row %+v", w)
	}
	if w := r.wantState(t, "aaaa-2", PastForm, pastNoEntry); w.Account != "work" {
		t.Fatalf("row %+v", w)
	}
	if p := r.page(t); p.Unmatched != 3 || p.Total != 2 {
		t.Fatalf("page %+v", p)
	}
	if _, err := r.m.pastFind(pastsessions.BoxPlace("0123456789ab"), "bbbb-1"); !errors.Is(err, ErrPastNotListed) {
		t.Fatalf("err %v", err)
	}
	d, err := r.m.PastItem(pastsessions.Place(w.Place), "aaaa-1")
	if err != nil || !d.Form.AgentLocked || d.Form.Agent != "claude" || len(d.Form.Options) != 0 || !d.Started.IsZero() {
		t.Fatalf("detail %+v form %+v %v", d, d.Form, err)
	}
	// A private copy's own folder says that it is one.
	r.projects = []config.AgentConfig{{Name: "claude", Runtime: config.RuntimeBox, DefaultCwd: r.cwd, CloneOf: "/home/user/repo"}}
	r.folders = nil
	if w := r.row(t, "aaaa-1"); w.Tier != "copy" {
		t.Fatalf("row %+v", w)
	}
}

// Nor does a Host transcript that dates itself tomorrow stay on top.
func TestHostTimeAheadIsNow(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	p := r.file(t, "aaaa-1", r.cwd, "", time.Now())
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(string(b), "2026-03-01", "2126-03-01")), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := r.row(t, "aaaa-1"); w.LastActivity.After(time.Now()) {
		t.Fatalf("last active %v", w.LastActivity)
	}
}

// On Host the project is the person's to pick.
func TestPastHostWithoutAnEntry(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	r.file(t, "aaaa-1", r.cwd, "old one", time.Now())
	w := r.wantState(t, "aaaa-1", PastForm, "CuliBox has no record of how this was started, so check the settings first")
	if w.Project != "" || w.Cwd != r.cwd || w.Tier != "host" || w.LastActivity.IsZero() {
		t.Fatalf("row %+v", w)
	}
	d, err := r.m.PastItem(pastsessions.HostPlace(""), "aaaa-1")
	if err != nil || d.Form.AgentLocked || d.Form.Agent != "" || d.Form.Cwd != r.cwd || d.Form.Runtime != config.RuntimeHost || d.FirstMessage != "first words of aaaa-1\n\nand a second line" {
		t.Fatalf("detail %+v form %+v %v", d, d.Form, err)
	}
	if p := r.page(t); len(p.Projects) != 0 || p.Projects == nil {
		t.Fatalf("projects %#v", p.Projects)
	}
}

// Two folders share one name on disk, so the transcript has to say which. It only
// ever suggests one that it can be, and that New session takes.
func TestTwoFoldersSameSlug(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	top := realDir(t)
	flat, deep := filepath.Join(top, "b-c"), filepath.Join(top, "b", "c")
	for _, d := range []string{flat, deep} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	slug := projectDirName(flat)
	if slug != projectDirName(deep) {
		t.Fatal("not one name")
	}
	root := filepath.Join(r.home, ".claude", "projects")
	for sid, cwd := range map[string]string{"aaaa-1": flat, "aaaa-2": deep, "aaaa-3": "/etc", "aaaa-4": r.cwd, "aaaa-5": filepath.Join(top, "b", "c") + "/", "aaaa-6": filepath.Join(top, "b.c")} {
		writeChat(t, root, slug, sid, cwd, "", time.Now())
	}
	for sid, cwd := range map[string]string{"aaaa-1": flat, "aaaa-2": deep} {
		if w := r.wantState(t, sid, PastForm, pastNoEntry); w.Cwd != cwd {
			t.Errorf("%s ran in %q, want %q", sid, w.Cwd, cwd)
		}
	}
	for sid, why := range map[string]string{
		"aaaa-3": "CuliBox cannot tell which folder this ran in", // another folder
		"aaaa-4": "CuliBox cannot tell which folder this ran in", // another
		"aaaa-5": "CuliBox cannot tell which folder this ran in", // not clean
		"aaaa-6": "The folder this ran in is gone",
	} {
		if w := r.wantState(t, sid, PastOff, why); w.Cwd != "" || w.CanNew {
			t.Errorf("row %+v", w)
		}
	}
	r.takes = func(p string) bool { return p != deep }
	r.wantState(t, "aaaa-1", PastForm, pastNoEntry)
	r.wantState(t, "aaaa-2", PastOff, "New session does not take the folder this ran in")
	r.m.SetPastFolder(nil)
	r.wantState(t, "aaaa-1", PastOff, pastNoFolder)
	hold := make(chan struct{})
	defer close(hold)
	r.m.past.wait = 100 * time.Millisecond
	r.m.SetPastFolder(func(string) bool { <-hold; return true })
	r.wantState(t, "aaaa-1", PastOff, "The folder this ran in cannot be read now")
}

// A box writes what it likes in its transcript. Its folder is the host's to say.
func TestBoxTranscriptCwdNeverUsed(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	_, id := r.ran(t, "auto")
	other := realDir(t)
	r.folders = append(r.folders, other)
	r.projects = append(r.projects, config.AgentConfig{Name: "other", DefaultCwd: other})
	for _, sid := range []string{id, "aaaa-1"} {
		writeChat(t, r.convDir(t), projectDirName(other), sid, other, "", time.Now())
		remove(t, filepath.Join(r.convDir(t), projectDirName(r.cwd)))
		if w := r.row(t, sid); w.Cwd != r.cwd || w.Project != "claude" || w.State != map[bool]string{true: PastReady, false: PastForm}[sid == id] {
			t.Errorf("row %+v", w)
		}
	}
}

func TestThousandPlantedFiles(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	r.accounts = []string{"work"}
	_, id := r.ran(t, "auto")
	other := box.ConversationsDir(r.data, r.boxes.ConversationsKeyFor(r.cwd, "work", "claude"))
	writeChat(t, other, "-w", "cccc-1", r.cwd, "", time.Now())
	soon := time.Now().Add(24 * time.Hour)
	for i := range 1000 {
		writeChat(t, r.convDir(t), "-planted", fmt.Sprintf("aaaa-%d", i), "/etc", "", soon)
	}
	p := r.page(t)
	if p.Total != 302 {
		t.Fatalf("%d listed, want its own, 300 more and the other place's", p.Total)
	}
	if p.Rows[0].ID != id { // the only one with a time the host knows
		t.Errorf("first is %+v", p.Rows[0])
	}
	r.wantState(t, id, PastReady, "")
	r.row(t, "cccc-1")
}

// A file dated tomorrow, by a box, does not go to the top and has no time to show.
func TestBoxTimeIgnored(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	_, id := r.ran(t, "auto")
	r.file(t, "aaaa-1", r.cwd, "", time.Now().Add(24*time.Hour))
	r.file(t, "aaaa-2", r.cwd, "", time.Now().Add(-time.Hour))
	var ids []string
	for _, w := range r.page(t).Rows {
		ids = append(ids, w.ID)
		if w.ID != id && !w.LastActivity.IsZero() {
			t.Errorf("%s was last active %v", w.ID, w.LastActivity)
		}
	}
	if !slices.Equal(ids, []string{id, "aaaa-1", "aaaa-2"}) {
		t.Fatalf("order %v", ids)
	}
	// Nor does it move one that is recorded.
	was := r.row(t, id).LastActivity
	r.file(t, id, r.cwd, "", time.Now().Add(24*time.Hour))
	if now := r.row(t, id).LastActivity; !now.Equal(was) {
		t.Fatalf("last active %v, was %v", now, was)
	}
}

func TestNoFileYetNotListedNotRemoved(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		s := r.begin(t, "auto", "")
		id := s.givenID
		r.m.past.again = time.Nanosecond
		for range 3 {
			r.notListed(t, id)
		}
		r.entry(t, s, id)
		// A file with nothing of it yet is no reason either.
		p := r.file(t, id, r.cwd, "", time.Now())
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.notListed(t, id)
		r.entry(t, s, id)
		// Nor is the end of its session, when nobody ever saw a file.
		remove(t, p)
		ends(t, s)
		r.m.removeSession(s.ID, s)
		for range 3 {
			r.notListed(t, id)
		}
		r.entry(t, s, id)
	})
}

func TestRemovedWhenGoneTwice(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		r.row(t, id)
		f := r.file(t, id, r.cwd, "", time.Now())
		there := func() bool { _, ok := r.st.Get(p, id); return ok }
		remove(t, f)
		r.m.past.again = time.Hour
		for range 3 {
			r.notListed(t, id)
		}
		if !there() {
			t.Fatal("removed although the looks were close together")
		}
		// It was back in between: the next look is a first one again.
		r.file(t, id, r.cwd, "", time.Now())
		r.row(t, id)
		remove(t, f)
		r.m.past.again = time.Nanosecond
		r.notListed(t, id)
		if !there() {
			t.Fatal("removed at the first look that missed it")
		}
		r.notListed(t, id)
		if there() {
			t.Fatal("still recorded")
		}
	})
}

// The second look is ten seconds after the first at the earliest.
func TestLooksAreApart(t *testing.T) {
	if pastAgain < 10*time.Second || pastKeep != 5*time.Second || pastWait != 2*time.Second {
		t.Fatal("the plan's times changed")
	}
}

func TestReadErrorKeepsEntry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, r *listRig, file string) error
	}{
		{"the file cannot be read", func(t *testing.T, r *listRig, f string) error { return os.Chmod(f, 0) }},
		{"a link", func(t *testing.T, r *listRig, f string) error {
			return errors.Join(os.Rename(f, f+".x"), os.Symlink(f+".x", f))
		}},
		{"a link to nothing", func(t *testing.T, r *listRig, f string) error {
			return errors.Join(os.Remove(f), os.Symlink("/nowhere", f))
		}},
		{"a pipe", func(t *testing.T, r *listRig, f string) error {
			return errors.Join(os.Remove(f), syscall.Mkfifo(f, 0o600))
		}},
		{"its project folder is a link", func(t *testing.T, r *listRig, f string) error {
			d := filepath.Dir(f)
			return errors.Join(os.Rename(d, d+"-x"), os.Remove(filepath.Join(d+"-x", filepath.Base(f))), os.Symlink(d+"-x", d))
		}},
		{"another project folder, where it can have moved, is a link", func(t *testing.T, r *listRig, f string) error {
			return errors.Join(os.Remove(f), os.Symlink(t.TempDir(), filepath.Join(filepath.Dir(filepath.Dir(f)), "-tree")))
		}},
		{"the folder cannot be read", func(t *testing.T, r *listRig, f string) error {
			top := filepath.Dir(filepath.Dir(f))
			t.Cleanup(func() { _ = os.Chmod(top, 0o700) })
			return os.Chmod(top, 0)
		}},
		{"the names in the folder cannot be read", func(t *testing.T, r *listRig, f string) error {
			top := filepath.Dir(filepath.Dir(f))
			t.Cleanup(func() { _ = os.Chmod(top, 0o700) })
			return errors.Join(os.Remove(f), os.Chmod(top, 0o300))
		}},
		{"more folders than are looked at", func(t *testing.T, r *listRig, f string) error {
			err := os.Remove(f)
			for i := range pastNamesMax + 1 {
				err = errors.Join(err, os.Mkdir(filepath.Join(filepath.Dir(filepath.Dir(f)), strconv.Itoa(i)), 0o700))
			}
			return err
		}},
		{"nothing is there, not even the folder above", func(t *testing.T, r *listRig, f string) error {
			top := filepath.Dir(filepath.Dir(filepath.Dir(f)))
			if err := os.Rename(top, top+".off"); err != nil {
				return err
			}
			t.Cleanup(func() { _ = os.Rename(top+".off", top) })
			return nil
		}},
	} {
		tiers(t, func(t *testing.T, r *listRig) {
			t.Run(tc.name, func(t *testing.T) {
				if os.Getuid() == 0 {
					t.Skip("root reads every file")
				}
				r.m.past.again = time.Nanosecond
				p, id := r.ran(t, "auto")
				e, _ := r.st.Get(p, id)
				e.Name = "My name"
				r.st.Put(e)
				f := filepath.Join(r.home, ".claude", "projects", projectDirName(r.cwd), id+".jsonl")
				if r.l.runtime == config.RuntimeBox {
					f = filepath.Join(r.convDir(t), projectDirName(r.cwd), id+".jsonl")
				}
				if err := tc.plant(t, r, f); err != nil {
					t.Fatal(err)
				}
				for range 3 {
					if w := r.wantState(t, id, PastOff, "CuliBox cannot read this conversation now"); w.Title != "My name" {
						t.Fatalf("row %+v", w)
					}
				}
				if _, ok := r.st.Get(p, id); !ok {
					t.Fatal("the entry is gone")
				}
			})
		})
	}
}

// A chat that moved to a worktree's folder is still in the place.
func TestPastMovedToAnotherProjectFolder(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		_, id := r.ran(t, "auto")
		f := r.file(t, id, r.cwd, "moved", time.Now())
		to := filepath.Join(filepath.Dir(filepath.Dir(f)), "-w-tree", id+".jsonl")
		if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.Rename(f, to)); err != nil {
			t.Fatal(err)
		}
		if w := r.wantState(t, id, PastReady, ""); w.Title != "moved" || w.Cwd != r.cwd {
			t.Fatalf("row %+v", w)
		}
		if n := r.page(t).Total; n != 1 {
			t.Fatalf("%d rows for one conversation", n)
		}
	})
}

// Combine moves chats by rename, one after another, from the old folder to the
// default one. Looked for in that order none is in neither.
func TestMoveInProgressKeepsEntry(t *testing.T) {
	old := t.TempDir()
	def := filepath.Join(t.TempDir(), ".claude")
	src := writeChat(t, filepath.Join(old, "projects"), "-w", "aaaa-1", "/w", "", time.Now())
	dst := filepath.Join(def, "projects", "-w", "aaaa-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	r := newListRig(t, config.RuntimeHost)
	r.m.SetPersonal(PersonalHooks{
		Alias:   func() (string, bool) { return account.BoxAccount, true },
		Dir:     func() string { return old },
		Default: func() string { return def },
	})
	e := pastsessions.Entry{Place: pastsessions.HostPlace(""), AgentSessionID: "aaaa-1", Project: "claude", Cwd: "/w", Runtime: config.RuntimeHost, Seen: true}
	r.l.early = def
	l := r.m.newPastLook()
	w := l.whereIs(e)
	reads := 0
	_, found := w.find(l.stateDir, func(root *os.Root, dir, rel string) (pastText, error) {
		// It moves right after the first look at a folder that does not have it.
		text, err := readPast(root, rel, "aaaa-1", false)
		if reads++; reads == 1 && err != nil {
			if err := os.Rename(src, dst); err != nil {
				t.Fatal(err)
			}
		}
		return text, err
	})
	if found != pastThere {
		t.Fatalf("found = %v in %+v", found, w.roots)
	}
}

// Combined, the default account's conversations are in two folders on Host, and in
// a box folder of either name.
func TestCombinedAccountFound(t *testing.T) {
	t.Run("host", func(t *testing.T) {
		r := newListRig(t, config.RuntimeHost)
		_, id := r.ran(t, "auto")
		old := t.TempDir()
		r.m.SetPersonal(PersonalHooks{Alias: func() (string, bool) { return account.BoxAccount, true }, Dir: func() string { return old },
			Canonical: func(n string) string {
				if n == account.BoxAccount {
					return account.Default
				}
				return n
			}})
		f := r.file(t, id, r.cwd, "", time.Now())
		to := filepath.Join(old, "projects", projectDirName(r.cwd), id+".jsonl")
		if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.Rename(f, to)); err != nil {
			t.Fatal(err)
		}
		writeChat(t, filepath.Join(old, "projects"), projectDirName(r.cwd), "aaaa-1", r.cwd, "", time.Now())
		r.wantState(t, id, PastReady, "")
		r.wantState(t, "aaaa-1", PastForm, pastNoEntry)
	})
	t.Run("box", func(t *testing.T) {
		fx := newPersonalFx(t)
		cwd := realDir(t)
		fx.combined = true
		st := pastsessions.Open(filepath.Join(t.TempDir(), "past-sessions.json"))
		fx.m.SetPastSessions(st)
		fx.m.SetPastKnown(func() ([]config.AgentConfig, []string, []string) {
			return []config.AgentConfig{{Name: "claude"}}, []string{cwd}, []string{account.BoxAccount}
		})
		// Recorded under the default name; Combine brought the chat to the old one.
		def := pastsessions.BoxPlace(fx.boxes.ConversationsKeyFor(cwd, "", "claude"))
		st.Put(pastsessions.Entry{Place: def, AgentSessionID: "dddd-1", Project: "claude", Cwd: cwd, Runtime: config.RuntimeBox, Account: account.Default, Seen: true, LastActivity: time.Now()})
		alias := box.ConversationsDir(fx.data, fx.boxes.ConversationsKeyFor(cwd, account.BoxAccount, "claude"))
		writeChat(t, alias, projectDirName(cwd), "dddd-1", cwd, "came over", time.Now())
		writeChat(t, alias, projectDirName(cwd), "dddd-2", cwd, "nobody's", time.Now())
		p, err := fx.m.PastSessions(context.Background(), PastQuery{})
		if err != nil || p.Total != 2 || p.Rows[0].Title != "came over" || p.Rows[0].State != PastForm || p.Rows[1].Title != "nobody's" ||
			p.Rows[1].Project != "claude" || p.Rows[1].Account != account.Default || p.Unmatched != 0 {
			t.Fatalf("page %+v %v", p, err)
		}
	})
}

// A box from before the conversations folders keeps its chats in its home until it
// starts again: they are not gone.
func TestChatInAnOldBoxHomeKeepsEntry(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	p, id := r.ran(t, "auto")
	f := r.file(t, id, r.cwd, "", time.Now())
	to := filepath.Join(boxHome(r.data, "ab-box-old"), ".claude", "projects", projectDirName(r.cwd), id+".jsonl")
	if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.Rename(f, to)); err != nil {
		t.Fatal(err)
	}
	r.m.past.again = time.Nanosecond
	kept := func() {
		t.Helper()
		for range 3 {
			r.notListed(t, id)
		}
		if _, ok := r.st.Get(p, id); !ok {
			t.Fatal("the entry is gone")
		}
	}
	kept()
	if os.Getuid() == 0 {
		return // root reads every folder
	}
	old := boxHome(r.data, "ab-box-old")
	t.Cleanup(func() { _ = os.Chmod(old, 0o700) })
	if err := os.Chmod(old, 0); err != nil {
		t.Fatal(err)
	}
	kept()
}

// A project with a config folder of its own keeps its chats there.
func TestProjectsOwnConfigDirKeepsEntry(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	p, id := r.ran(t, "auto")
	f := r.file(t, id, r.cwd, "", time.Now())
	r.l.early = "" // as ConfigDirFor answers when the project itself names one
	remove(t, f)
	r.m.past.again = time.Nanosecond
	for range 3 {
		r.notListed(t, id)
	}
	if _, ok := r.st.Get(p, id); !ok {
		t.Fatal("the entry is gone")
	}
	// With the project gone too, nobody can say where they are.
	was := r.projects
	r.projects = nil
	for range 3 {
		r.notListed(t, id)
	}
	if _, ok := r.st.Get(p, id); !ok {
		t.Fatal("the entry went with its project")
	}
	r.projects = was
	other := t.TempDir()
	r.l.early = other
	writeChat(t, filepath.Join(other, "projects"), projectDirName(r.cwd), id, r.cwd, "", time.Now())
	r.wantState(t, id, PastReady, "")
}

// Without a record that can be read the list is what is on disk, and says so.
func TestUnreadableRecordListsDisk(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		r.file(t, "aaaa-1", r.cwd, "", time.Now())
		r.file(t, "aaaa-2", r.cwd, "", time.Now())
		bad := filepath.Join(t.TempDir(), "past-sessions.json")
		if err := os.WriteFile(bad, []byte(`{"version": 99}`), 0o600); err != nil {
			t.Fatal(err)
		}
		r.m.SetPastSessions(pastsessions.Open(bad))
		p := r.page(t)
		if !p.Unreadable || p.Total != 2 {
			t.Fatalf("page %+v", p)
		}
		for _, w := range p.Rows {
			if w.State != PastForm {
				t.Errorf("row %+v", w)
			}
		}
	})
}

// The list reads the transcripts itself: usage data can be off.
func TestAnalyticsOff(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	if r.file(t, "aaaa-1", r.cwd, "", time.Now()); r.page(t).Total != 1 {
		t.Fatal("not listed") // nothing of internal/analytics is set up here
	}
}

// An app's run, a login and a shell are nobody's past session, nor is a session of
// a program without conversations.
func TestAppRunsNotListed(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		for i, hide := range []func(*Session){
			func(s *Session) { s.appOpen, s.appOpenEnd = &AppOpenRecord{}, func() {} },
			func(s *Session) { s.Login = true },
			func(s *Session) { s.ParentID = "p-1" },
		} {
			s := r.begin(t, "auto", "")
			p := s.place()
			r.st.Remove(p, s.givenID)
			sid := fmt.Sprintf("aaaa-%d", i)
			hideSession(s, hide)
			r.m.noteClaudeSessionID(s, s.ID, sid)
			r.file(t, sid, r.cwd, "", time.Now())
			r.notListed(t, sid)
			if _, err := r.m.pastFind(p, sid); !errors.Is(err, ErrPastNotListed) {
				t.Errorf("%d is found: %v", i, err)
			}
		}
	})
	t.Run("a login that is over", func(t *testing.T) {
		r := newListRig(t, config.RuntimeHost)
		dir := filepath.Join(r.data, "accounts", "work", "login")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		r.file(t, "aaaa-1", dir, "", time.Now())
		r.notListed(t, "aaaa-1")
	})
}

func hideSession(s *Session, f func(*Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// Subagents, folders and names no agent makes are no conversations.
func TestPastOnlyConversations(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	root := filepath.Join(r.home, ".claude", "projects")
	slug := projectDirName(r.cwd)
	writeChat(t, root, slug, "agent-1234", r.cwd, "", time.Now())
	writeChat(t, root, slug, "a b", r.cwd, "", time.Now())
	p := writeChat(t, root, slug, "aaaa-1", r.cwd, "", time.Now())
	if err := errors.Join(os.Rename(p, filepath.Join(root, slug, "aaaa-2.jsonl")), os.Mkdir(filepath.Join(root, slug, "aaaa-3.jsonl"), 0o700)); err != nil {
		t.Fatal(err) // aaaa-2 holds another conversation's records
	}
	if p := r.page(t); p.Total != 0 {
		t.Fatalf("rows %+v", p.Rows)
	}
}

func TestPastFindRefusesWhatIsNotListed(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		outside := filepath.Join(r.data, "x.jsonl")
		if err := os.WriteFile(outside, []byte(`{"sessionId":"x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, q := range []struct {
			p  pastsessions.Place
			id string
		}{
			{p, "aaaa-9"}, {p, ""}, {p, "../../x"}, {p, id + "/"}, {"", id}, {"host:../..", id}, {"box:..", id}, {"box:0123456789ab", id},
			{pastsessions.HostPlace("work"), id}, {"home:ab-box", id},
		} {
			if it, err := r.m.pastFind(q.p, q.id); !errors.Is(err, ErrPastNotListed) {
				t.Errorf("%q %q: %+v %v", q.p, q.id, it.PastRow, err)
			}
		}
	})
}

// A named account's conversations are in its own folder, and in no other place.
func TestPastHostAccounts(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	dir := t.TempDir()
	r.l.dirs["work"] = dir
	r.accounts = []string{"work"}
	writeChat(t, filepath.Join(dir, "projects"), projectDirName(r.cwd), "aaaa-1", r.cwd, "", time.Now())
	if w := r.row(t, "aaaa-1"); w.Account != "work" || w.Place != "host:work" {
		t.Fatalf("row %+v", w)
	}
}

func TestPastSearchAndPages(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	r.projects = append(r.projects, config.AgentConfig{Name: "infra"})
	for i := range 5 {
		sid := fmt.Sprintf("aaaa-%d", i)
		cwd := filepath.Join(r.home, "work", "repo"+strconv.Itoa(i))
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		r.file(t, sid, cwd, "Fix the Pager-"+strconv.Itoa(i), time.Now())
		r.st.Put(pastsessions.Entry{Place: pastsessions.HostPlace(""), AgentSessionID: sid, Project: []string{"claude", "infra"}[i%2], Cwd: cwd,
			Runtime: config.RuntimeHost, Account: account.Default, LastActivity: time.Now().Add(-time.Duration(i) * time.Hour)})
	}
	ids := func(q PastQuery) (string, int) {
		t.Helper()
		p, err := r.m.PastSessions(context.Background(), q)
		if err != nil || !slices.Equal(p.Projects, []string{"claude", "infra"}) {
			t.Fatalf("projects %v, %v", p.Projects, err)
		}
		var out []string
		for _, w := range p.Rows {
			out = append(out, strings.TrimPrefix(w.ID, "aaaa-"))
		}
		return strings.Join(out, ""), p.Total
	}
	for _, tc := range []struct {
		q     PastQuery
		want  string
		total int
	}{
		{PastQuery{}, "01234", 5},
		{PastQuery{Limit: 2}, "01", 5},
		{PastQuery{Limit: 2, Offset: 4}, "4", 5},
		{PastQuery{Limit: 2, Offset: 9}, "", 5},
		{PastQuery{Offset: -3, Limit: 1}, "0", 5},
		{PastQuery{Project: "infra"}, "13", 2},
		{PastQuery{Project: "gone"}, "", 0},
		{PastQuery{Text: "the PAGER-3"}, "3", 1},               // title
		{PastQuery{Text: "first words aaaa-2"}, "2", 1},        // first message
		{PastQuery{Text: "second line aaaa-2"}, "2", 1},        // all of it
		{PastQuery{Text: "infra", Limit: 1}, "1", 2},           // project
		{PastQuery{Text: "~/work/repo4"}, "4", 1},              // folder, as the page shows it
		{PastQuery{Text: "feat/x", Project: "infra"}, "13", 2}, // branch
		{PastQuery{Text: "nothing"}, "", 0},
	} {
		if got, total := ids(tc.q); got != tc.want || total != tc.total {
			t.Errorf("%+v: %s (%d), want %s (%d)", tc.q, got, total, tc.want, tc.total)
		}
	}
}

// One look serves everybody who asks meanwhile, and the next five seconds.
func TestOneBuildForTenCallers(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	r.m.past.keep = 0
	r.file(t, "aaaa-1", r.cwd, "", time.Now())
	hold := make(chan struct{})
	r.m.past.onRead = func(string) { <-hold }
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if p, err := r.m.PastSessions(context.Background(), PastQuery{}); err != nil || p.Total != 1 {
				t.Errorf("page %+v %v", p, err)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.m.PastSessions(ctx, PastQuery{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a caller who left got %v", err)
	}
	close(hold)
	wg.Wait()
	r.page(t)
	if r.m.past.builds != 1 {
		t.Fatalf("%d builds", r.m.past.builds)
	}
}

// The page never shows a list older than what the person just did.
func TestListDroppedOnChange(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	r.m.past.keep = time.Hour
	builds := func(what string, want int, f func()) {
		t.Helper()
		was := r.page(t)
		n := r.m.past.builds
		f()
		r.page(t)
		if got := r.m.past.builds - n; got != want {
			t.Errorf("%s: %d builds, want %d (list was %+v)", what, got, want, was)
		}
	}
	var s *Session
	builds("nothing", 0, func() {})
	builds("a start", 1, func() { s = r.begin(t, "auto", givenID) })
	builds("another conversation", 1, func() { setSID(s, mustSID) })
	builds("an end", 1, func() { ends(t, s) })
	builds("a removal", 1, func() { r.m.removeSession(s.ID, s) })
	builds("the record", 1, func() { r.st.SetName(s.place(), s.givenID, "x") })
	builds("a claim", 1, func() {
		if _, err := r.m.claimConversation([]pastsessions.Place{s.place()}, mustSID, ""); err != nil {
			t.Fatal(err)
		}
	})
	r.m.past.keep = time.Nanosecond
	builds("five seconds", 1, func() {})
}

// A place that does not answer takes nothing with it, and is there once it did.
func TestSlowPlace(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	dir := t.TempDir()
	r.l.dirs["work"] = dir
	r.accounts = []string{"work"}
	writeChat(t, filepath.Join(dir, "projects"), projectDirName(r.cwd), "aaaa-1", r.cwd, "", time.Now())
	r.file(t, "aaaa-2", r.cwd, "", time.Now())
	hold := make(chan struct{})
	r.m.past.wait, r.m.past.keep = 300*time.Millisecond, time.Hour
	r.m.past.onRead = func(d string) {
		if strings.HasPrefix(d, dir) {
			<-hold
		}
	}
	start := time.Now()
	if p := r.page(t); p.Total != 1 || p.Rows[0].ID != "aaaa-2" || !p.Partial {
		t.Fatalf("page %+v", p)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
	r.st.Put(pastsessions.Entry{Place: pastsessions.HostPlace(""), AgentSessionID: "bbbb-1", Runtime: config.RuntimeHost}) // a new look
	start = time.Now()
	if p := r.page(t); p.Total != 1 || time.Since(start) > 250*time.Millisecond {
		t.Fatalf("a place that is still being read was waited for again (%v): %+v", time.Since(start), p)
	}
	close(hold)
	deadline := time.Now().Add(10 * time.Second)
	for r.page(t).Total != 2 {
		if time.Now().After(deadline) {
			t.Fatal("it never came back")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if r.page(t).Partial {
		t.Fatal("all of it was read")
	}
}

// A list with something missing is looked at again soon, also when nothing else
// says that there is more: a place whose turn did not come has it then.
func TestPartialListDoesNotStay(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	r.m.past.keep, r.m.past.keepPart = time.Hour, 30*time.Millisecond
	r.m.past.last = &pastBuilt{sig: r.m.pastSignature(), at: time.Now(), partial: true}
	if !r.page(t).Partial {
		t.Fatal("not the list that was kept")
	}
	time.Sleep(40 * time.Millisecond)
	if r.page(t).Partial {
		t.Fatal("kept like a whole one")
	}
}

// Six places that hang cost the time of one, and the one behind them has its turn
// at the next look.
func TestSlowPlacesDoNotAddUp(t *testing.T) {
	r := newListRig(t, config.RuntimeHost)
	hung := t.TempDir()
	for i := range 6 {
		name := fmt.Sprintf("a%d", i)
		r.l.dirs[name] = filepath.Join(hung, name)
		r.accounts = append(r.accounts, name)
	}
	last := t.TempDir()
	r.l.dirs["z"], r.accounts = last, append(r.accounts, "z")
	writeChat(t, filepath.Join(last, "projects"), projectDirName(r.cwd), "aaaa-1", r.cwd, "", time.Now())
	hold := make(chan struct{})
	defer close(hold)
	r.m.past.wait = 400 * time.Millisecond
	r.m.past.onRead = func(d string) {
		if strings.HasPrefix(d, hung) {
			<-hold
		}
	}
	start := time.Now()
	r.page(t)
	if d := time.Since(start); d > 2*400*time.Millisecond {
		t.Fatalf("six places that hang took %v", d)
	}
	deadline := time.Now().Add(10 * time.Second)
	for r.page(t).Total != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the place behind them never had its turn")
		}
	}
}

// What was read once is not read again until the file changes, and the whole first
// message is never kept.
func TestPastTextsKept(t *testing.T) {
	dir := t.TempDir()
	p := writeChat(t, dir, "-w", "aaaa-1", "/w", "one", time.Unix(1e9, 0))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var c pastTexts
	read := func() pastText {
		t.Helper()
		text, err := c.read(root, dir, "-w/aaaa-1.jsonl", "aaaa-1", false)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := read(); text.Title != "one" || text.FirstFull != "" {
		t.Fatalf("text %+v", text)
	}
	c.kept[p].text.Title = "kept"
	if got := read().Title; got != "kept" {
		t.Errorf("read again: %q", got)
	}
	writeChat(t, dir, "-w", "aaaa-1", "/w", "two", time.Unix(1e9, 1000)) // the same size
	if got := read().Title; got != "two" {
		t.Errorf("a changed file gives %q", got)
	}
	for i := range pastTextsMax + 50 {
		c.kept[strconv.Itoa(i)] = &pastKept{}
	}
	c.look = 5
	writeChat(t, dir, "-w", "aaaa-2", "/w", "", time.Now())
	if _, err := c.read(root, dir, "-w/aaaa-2.jsonl", "aaaa-2", false); err != nil || len(c.kept) > pastTextsMax {
		t.Fatalf("%d kept, %v", len(c.kept), err)
	}
}

// Ten callers, sessions that come and go, and the record: for -race.
func TestPastListWhileThingsHappen(t *testing.T) {
	r := newListRig(t, config.RuntimeBox)
	_, id := r.ran(t, "auto")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := r.m.PastSessions(context.Background(), PastQuery{Text: "title"}); err != nil {
					t.Error(err)
				}
				if _, err := r.m.pastFind(pastsessions.BoxPlace(r.boxes.ConversationsKeyFor(r.cwd, "", "claude")), id); err != nil {
					t.Error(err)
				}
			}
		})
	}
	for range 5 {
		s := r.begin(t, "auto", givenID)
		r.file(t, s.givenID, r.cwd, "", time.Now())
		ends(t, s)
		r.m.removeSession(s.ID, s)
	}
	close(stop)
	wg.Wait()
}
