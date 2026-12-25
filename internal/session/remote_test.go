package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// rtRec is one record as Claude Code writes it: its own id, the id of the
// person's message its turn belongs to, and when.
func rtRec(role, uuid, prompt string, extra map[string]any, content any) string {
	r := map[string]any{"type": role, "uuid": uuid, "promptId": prompt, "isSidechain": false,
		"timestamp": time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339Nano)}
	msg := map[string]any{"role": role, "content": content}
	if role == "assistant" {
		delete(r, "promptId")
		msg["id"] = "msg_" + uuid
	}
	r["message"] = msg
	for k, v := range extra {
		r[k] = v
	}
	b, _ := json.Marshal(r)
	return string(b)
}

func rtSay(uuid, prompt, text string) string { return rtRec("user", uuid, prompt, nil, text) }
func rtText(uuid, text string) string {
	return rtRec("assistant", uuid, "", nil, []any{txText(text)})
}
func rtCall(uuid, id, name string, input any) string {
	return rtRec("assistant", uuid, "", nil, []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}})
}
func rtResult(uuid, prompt, id string) string {
	return rtRec("user", uuid, prompt, nil, []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"}})
}
func rtInterrupted(uuid, prompt string) string {
	return rtRec("user", uuid, prompt, nil, []any{txText("[Request interrupted by user for tool use]")})
}

func rtQuestions(qs ...map[string]any) map[string]any { return map[string]any{"questions": qs} }
func rtQuestion(text string, multi bool, labels ...string) map[string]any {
	var os []any
	for _, l := range labels {
		os = append(os, map[string]any{"label": l, "description": "about " + l})
	}
	return map[string]any{"question": text, "header": "h", "multiSelect": multi, "options": os}
}

var rtRegion = rtQuestions(rtQuestion("Which region first?", false, "Singapore", "Frankfurt"))

// remoteAgent is session s1 with a terminal that records what it is sent, and an
// agent behind it that may react.
type remoteAgent struct {
	t     *testing.T
	m     *Manager
	s     *Session
	boxed bool
	home  string // where .claude is

	mu    sync.Mutex
	got   string
	react func(a *remoteAgent, chunk string)
	blind bool // the terminal does not show what is pasted
	lines []string
	paint func(a *remoteAgent) // how it draws its screen again when it is resized
}

func newRemoteAgent(t *testing.T, boxed bool, status string, lines ...string) *remoteAgent {
	t.Helper()
	seeWait := remoteSeeWait
	remoteSeeWait = 600 * time.Millisecond
	t.Cleanup(func() { remoteSeeWait = seeWait })
	old := []time.Duration{remoteReadyWait, remoteCloseWait, remotePoll, remoteClearGap, remoteStill, remoteStillWait, remoteQuiet}
	remoteReadyWait, remoteCloseWait, remotePoll = 500*time.Millisecond, 800*time.Millisecond, 5*time.Millisecond
	// remoteStill also has to outlast a stall between a paste and its drawing.
	remoteClearGap, remoteStill, remoteStillWait = 5*time.Millisecond, 200*time.Millisecond, time.Second
	remoteQuiet = 40 * time.Millisecond
	t.Cleanup(func() {
		remoteReadyWait, remoteCloseWait, remotePoll, remoteClearGap, remoteStill, remoteStillWait, remoteQuiet = old[0], old[1], old[2], old[3], old[4], old[5], old[6]
	})
	a := &remoteAgent{t: t, boxed: boxed}
	if boxed {
		a.m, a.home = boxedRegManager(t)
		for _, id := range []string{"s1", "s2"} {
			a.m.sessions[id].Runtime = config.RuntimeBox
		}
	} else {
		a.m, a.home = newLocatorManager(t)
		a.m.sessions["s1"].Runtime = config.RuntimeHost
	}
	a.m.SetRepliesEnabled(false) // the web page's switch is not this path's
	a.s = a.m.sessions["s1"]
	a.s.status = statusLive
	a.s.lastActivityAt = time.Now().Add(-30 * time.Second) // silent, but not so long that "busy" is stale
	a.s.rb = newRing(64 << 10)
	a.s.rows, a.s.cols = 40, 120
	r := pipeTo(t, a.s)
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				a.mu.Lock()
				a.got += string(buf[:n])
				react, blind := a.react, a.blind
				a.mu.Unlock()
				if _, in, ok := strings.Cut(string(buf[:n]), "\x1b[200~"); ok && !blind {
					shown, _, _ := strings.Cut(in, "\x1b[201~")
					a.draw("\x1b[2K\x1b[7m❯\x1b[27m " + strings.ReplaceAll(shown, " ", "\x1b[1C"))
				}
				if react != nil {
					react(a, string(buf[:n]))
				}
			}
			if err != nil {
				return
			}
		}
	}()
	a.write(lines...)
	a.status(status)
	a.paint = func(a *remoteAgent) { a.draw(rtDialog("", "make build")) }
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() { // its terminal tells it of a resize
		for drawn := 0; ; {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
			a.s.sizeMu.Lock()
			seq := int(a.s.redrawSeq)
			a.s.sizeMu.Unlock()
			if seq != drawn {
				drawn = seq
				a.paint(a)
			}
		}
	}()
	return a
}

// rtDialog is Claude Code's prompt for a command as it draws it on a new screen,
// one row for each of rows.
func rtDialog(warning string, rows ...string) string {
	const next = "\r\x1b[B"
	dashes := next + "\x1b[38;5;239m" + strings.Repeat("╌", 120) + "\x1b[m"
	out := "\x1b[?1000h\x1b]8;;\x07\x1b[2J\x1b[H\x1b[1mAn agent" + next + " \x1b[1mBash command" + next + " \x1b[0;38;5;248mwhat it is for" + dashes
	for _, r := range rows {
		out += "\r\x1b[B "
		if len(rows) > 1 {
			out += "\x1b[2m│ \x1b[4G\x1b[m"
		}
		out += strings.ReplaceAll(r, " ", "\x1b[1C")
	}
	out += dashes
	if warning != "" {
		out += next + " " + warning
	}
	return out + next + " Do you want to proceed?" + next + " \x1b[38;5;153m❯ \x1b[4G\x1b[38;5;248m1. \x1b[38;5;153mYes" + next +
		"   2. \x1b[mNo\x1b[30H \x1b[38;5;248mtab to amend · \x1b[17Gesc to cancel\x1b[m\x1b[34;2H\x1b[18H \x1b[16B\x1b[18H\x1b[38;5;248m●\x1b[m\x1b[34;2H"
}

// write replaces the conversation, add appends to it.
func (a *remoteAgent) write(lines ...string) {
	a.lines = lines
	p := filepath.Join(a.home, ".claude", "projects", projectSlug(locCwd), "aaaa-1.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		a.t.Error(err)
	}
}
func (a *remoteAgent) add(lines ...string) { a.write(append(slices.Clone(a.lines), lines...)...) }

func (a *remoteAgent) status(st string) { a.statusFor(st, "") }

// statusFor is status with Claude Code's word for what it waits for.
func (a *remoteAgent) statusFor(st, word string) {
	p, body := filepath.Join(a.home, ".claude", "sessions", "101.json"), regJSON(101, "aaaa-1", "5000", st)
	if a.boxed {
		p, body = boxRegPath(a.home, 39), regBoxJSON(39, "aaaa-1", locCwd, st)
	}
	if word != "" {
		body = strings.Replace(body, "{", fmt.Sprintf(`{"waitingFor":%q,`, word), 1)
	}
	// Whole or not at all, as a reader may be at it.
	if err := os.WriteFile(p+".new", []byte(body), 0o600); err != nil {
		a.t.Error(err)
	}
	if err := os.Rename(p+".new", p); err != nil {
		a.t.Error(err)
	}
}

// draw is output of the terminal, as pump takes it.
func (a *remoteAgent) draw(out string) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	a.s.rb.append([]byte(out))
	a.s.noteOutput(time.Now())
}

// slower is for a test whose terminal draws all the time: silence is longer than
// a stall of a busy machine, or that stall counts as the silence. Before the first key.
func (a *remoteAgent) slower() {
	remoteQuiet, remoteStill = 400*time.Millisecond, 400*time.Millisecond // newRemoteAgent puts them back
	remoteReadyWait, remoteCloseWait, remoteStillWait = 1200*time.Millisecond, 1200*time.Millisecond, 1200*time.Millisecond
}

// animate draws a dot now and then, as a permission prompt does, until the test
// ends. muted: while a viewer's resize hides it from the page's clock.
func (a *remoteAgent) animate(muted bool) {
	stop := make(chan struct{})
	a.t.Cleanup(func() { close(stop) })
	if muted {
		a.s.mu.Lock()
		a.s.activityMutedUntil = time.Now().Add(time.Hour)
		a.s.mu.Unlock()
	}
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				a.draw("\x1b[1m●")
			}
		}
	}()
}

func (a *remoteAgent) onKeys(f func(a *remoteAgent, chunk string)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.react = f
}

// sent is what reached the terminal, once nothing more comes.
func (a *remoteAgent) sent() string {
	time.Sleep(200 * time.Millisecond)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.got
}

func (a *remoteAgent) wait() RemoteWait {
	a.t.Helper()
	for _, w := range a.m.RemoteWaits() {
		if w.ID == "s1" {
			return w
		}
	}
	return RemoteWait{}
}

func (a *remoteAgent) answer(prompt string, an RemoteAnswer) (string, error) {
	return a.m.RemoteAnswer(context.Background(), "s1", prompt, an)
}

// closesOnEsc is an agent that closes its question like the real one.
func closesOnEsc(call string) func(*remoteAgent, string) {
	return func(a *remoteAgent, chunk string) {
		if chunk == "\x1b" {
			a.add(rtResult("u-esc", "p1", call), rtInterrupted("u-int", "p1"))
			a.status("idle")
		}
	}
}

const rtClear = "\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15\x15"

func rtPaste(text string) string { return rtClear + "\x1b[200~" + text + "\x1b[201~" }

// refusedWith fails the test unless err is a refusal with that much touched.
func refusedWith(t *testing.T, err error, touched bool) {
	t.Helper()
	var r *RemoteRefusal
	if !errors.As(err, &r) || r.Touched != touched || r.Reason == "" {
		t.Fatalf("err = %v, want a refusal with Touched=%v", err, touched)
	}
}

// rtRefused is what Claude Code writes when it could not sign in.
func rtRefused(extra map[string]any) string {
	r := map[string]any{"isApiErrorMessage": true, "error": "authentication_failed"}
	maps.Copy(r, extra)
	return rtRec("assistant", "a1", "", r, []any{txText("Login expired · Please run /login")})
}

// The words of a refusal that is over are left out, and nothing else: also of a
// session that works again and has not spoken yet.
func TestRemoteReadLeavesOutARefusalThatIsOver(t *testing.T) {
	over := `{"type":"system","subtype":"local_command","content":"<command-name>/login</command-name>"}`
	for _, c := range []struct {
		name, status, want string
		lines              []string
	}{
		{"what was said before it", "idle", "On it.", []string{rtSay("u1", "p1", "go"), rtText("a0", "On it."), rtRefused(nil), over}},
		{"working again", "busy", "", []string{rtSay("u1", "p1", "go"), rtRefused(nil), over, rtSay("u2", "p2", "go on")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newRemoteAgent(t, false, c.status, c.lines...)
			got, err := a.m.RemoteRead("s1", a.wait().Prompt)
			if err != nil || got.Text != c.want {
				t.Fatalf("read %q, %v; want %q", got.Text, err, c.want)
			}
		})
	}
}

// The sign-in menu is open after a refusal: nothing can be answered from a phone.
func TestRemoteTakesNothingOverTheSignInMenu(t *testing.T) {
	a := newRemoteAgent(t, false, "waiting", rtSay("u1", "p1", "go"), rtRefused(nil),
		`{"type":"system","subtype":"local_command","content":"<command-name>/login</command-name>"}`)
	a.statusFor("waiting", "dialog open")
	if w := a.wait(); w.Kind != "" || w.Text || w.Allow || w.Deny {
		t.Fatalf("offered %+v over an open menu", w)
	}
}

// A refusal that is over is not told, and a phone's message goes in.
func TestRemoteForgetsARefusedLoginThatIsOver(t *testing.T) {
	over := `{"type":"system","subtype":"local_command","content":"<command-name>/login</command-name>"}`
	a := newRemoteAgent(t, false, "idle", rtSay("u1", "p1", "go"), rtRefused(nil), over)
	w := a.wait()
	c, err := a.m.RemoteRead("s1", w.Prompt)
	if err != nil || c.Text != "" {
		t.Fatalf("read %q, %v; want no words of the old refusal", c.Text, err)
	}
	if _, err := a.answer(w.Prompt, RemoteAnswer{Text: "go on"}); err != nil {
		t.Fatalf("answer: %v", err)
	}
}

func TestRemoteWaitsSaysWhatWaitsAndWhatCanBeAnswered(t *testing.T) {
	bash := func(in map[string]any) string { return rtCall("a2", "toolu_b", "Bash", in) }
	plain := map[string]any{"command": "ls -l", "description": "list", "timeout": 5000}
	for _, c := range []struct {
		name, status string
		boxed        bool
		lines        []string
		kind         RemoteKind
		can          string // t text, c choose, d deny, a allow
		need         string
	}{
		{"finished", "idle", true, []string{rtSay("u1", "p1", "go"), rtText("a1", "Done.")}, RemoteKindFinished, "t", ""},
		{"finished without a word", "idle", true, []string{rtSay("u1", "p1", "go")}, RemoteKindFinished, "t", ""},
		{"interrupted", "idle", true, []string{rtSay("u1", "p1", "go"), rtText("a1", "On it."), rtInterrupted("u2", "p1")}, RemoteKindFinished, "t", ""},
		{"a request record holds the talk again", "idle", true, []string{rtSay("u1", "p1", "go"), rtText("a1", "Done."),
			`{"type":"api-request-blob","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_x","name":"Bash","input":{"command":"x"}}]}}`}, RemoteKindFinished, "", ""},
		{"no live status", "", false, []string{rtSay("u1", "p1", "go"), rtText("a1", "Done.")}, "", "", ""},
		{"not signed in", "idle", true, []string{rtSay("u1", "p1", "go"),
			rtRefused(nil)}, RemoteKindFinished, "", "login"},
		{"not signed in, in an earlier run of the conversation", "idle", true, []string{rtSay("u1", "p1", "go"),
			rtRefused(map[string]any{"timestamp": time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)})}, RemoteKindFinished, "t", ""},
		{"signed in again since", "idle", true, []string{rtSay("u1", "p1", "go"), rtRefused(nil),
			`{"type":"system","subtype":"local_command","content":"<command-name>/login</command-name>"}`}, RemoteKindFinished, "t", ""},
		{"signed in again since, as older versions write it", "idle", true, []string{rtSay("u1", "p1", "go"), rtRefused(nil),
			rtSay("u2", "p2", "<command-name>/login</command-name>")}, RemoteKindFinished, "t", ""},
		{"a model the account does not have", "idle", true, []string{rtSay("u1", "p1", "go"),
			rtRec("assistant", "a1", "", map[string]any{"isApiErrorMessage": true, "error": "authentication_failed", "apiErrorStatus": 403}, []any{txText("API Error: 403 no access to this model")})}, RemoteKindFinished, "t", ""},
		{"working", "busy", true, []string{rtSay("u1", "p1", "go"), rtText("a1", "On it.")}, RemoteKindWorking, "", ""},
		{"a call that runs", "idle", true, []string{rtSay("u1", "p1", "go"), bash(plain)}, RemoteKindWorking, "", ""},
		{"a background task still runs", "shell", true, []string{rtSay("u1", "p1", "go"), rtText("a1", "Started.")}, RemoteKindWorking, "", ""},
		{"question", "waiting", true, []string{rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtRegion)}, RemoteKindQuestion, "tc", ""},
		{"question of another shape", "waiting", true, []string{rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", map[string]any{"questions": "?"})}, RemoteKindQuestion, "t", ""},
		{"question beside another call", "waiting", true, []string{rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtRegion), bash(plain)}, RemoteKindQuestion, "", ""},
		{"command in a box", "waiting", true, []string{rtSay("u1", "p1", "go"), bash(plain)}, RemoteKindPermission, "d", ""},
		{"command on Host", "waiting", false, []string{rtSay("u1", "p1", "go"), bash(plain)}, RemoteKindPermission, "da", ""},
		{"an edit on Host", "waiting", false, []string{rtSay("u1", "p1", "go"), rtCall("a2", "toolu_b", "Edit", map[string]any{"file_path": "/x"})}, RemoteKindPermission, "d", ""},
		{"a prompt the conversation does not show", "waiting", false, []string{rtSay("u1", "p1", "go"), rtText("a1", "Hm.")}, RemoteKindPermission, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newRemoteAgent(t, c.boxed, c.status, c.lines...)
			if c.status == "shell" { // past the minute in which it reads working anyway
				a.s.lastActivityAt = time.Now().Add(-2 * time.Minute)
			}
			if c.status == "" {
				a.s.claudeSessionID = "aaaa-1"
				_ = os.Remove(filepath.Join(a.home, ".claude", "sessions", "101.json"))
				c.kind = RemoteKindFinished
			}
			w := a.wait()
			can := ""
			for _, f := range []struct {
				on bool
				c  string
			}{{w.Text, "t"}, {w.Choose, "c"}, {w.Deny, "d"}, {w.Allow, "a"}} {
				if f.on {
					can += f.c
				}
			}
			if w.Kind != c.kind || can != c.can || w.Need != c.need || w.Host == c.boxed {
				t.Fatalf("kind %q can %q need %q host %v, want %q %q %q %v", w.Kind, can, w.Need, w.Host, c.kind, c.can, c.need, !c.boxed)
			}
			if working := c.kind == RemoteKindWorking; working != (w.Prompt == "") || !working && !strings.HasPrefix(w.Prompt, "aaaa-1:") {
				t.Fatalf("prompt %q for kind %q", w.Prompt, w.Kind)
			}
			if w.Since.IsZero() || w.Since.After(time.Now()) {
				t.Fatalf("since %v", w.Since)
			}
		})
	}
}

// The live status' own word for what it waits for decides over the conversation.
func TestRemoteWaitsReadsWhatItWaitsFor(t *testing.T) {
	bash := []string{rtSay("u1", "p1", "go"), rtCall("a1", "toolu_b", "Bash", map[string]any{"command": "ls"})}
	question := []string{rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtRegion)}
	none := []string{rtSay("u1", "p1", "go"), rtText("a1", "Done.")}
	for _, c := range []struct {
		name, word string
		lines      []string
		kind       RemoteKind
		acts       bool
	}{
		{"a command", "permission prompt", bash, RemoteKindPermission, true},
		{"a question", "input needed", question, RemoteKindQuestion, true},
		{"a prompt of another agent's", "permission prompt", none, RemoteKindPermission, false},
		{"a menu", "dialog open", none, "", false},
		{"a menu while a command runs", "dialog open", bash, "", false},
		{"a word it does not know", "sandbox request", bash, RemoteKindPermission, false},
		{"a word it does not know, without a call", "worker request", none, RemoteKindPermission, false},
		{"a word it does not know, over a question", "worker request", question, RemoteKindQuestion, false},
		{"a question of another agent's", "input needed", none, RemoteKindPermission, false},
		{"a question that the conversation does not show", "input needed", bash, RemoteKindPermission, false},
		{"a prompt over a question", "permission prompt", question, RemoteKindQuestion, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newRemoteAgent(t, false, "waiting", c.lines...)
			a.statusFor("waiting", c.word)
			w := a.wait()
			if acts := w.Text || w.Choose || w.Deny || w.Allow; w.Kind != c.kind || acts != c.acts {
				t.Fatalf("kind %q, can be answered %v, want %q %v", w.Kind, acts, c.kind, c.acts)
			}
		})
	}
}

// A sign-in or a locked store that also stands in the way covers neither the
// kind nor the answer.
func TestRemoteWaitsKeepsTheKindUnderANeed(t *testing.T) {
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Done."))
	a.m.SetBroker(remoteLockedBroker{&fakeBrokerHooks{}})
	a.m.SetStoreLocked(func() bool { return true })
	if w := a.wait(); w.Kind != RemoteKindFinished || w.Need != "store_locked" || !w.Text {
		t.Fatalf("%+v", w)
	}
}

func TestRemoteWaitsLeavesOutWhatCannotSay(t *testing.T) {
	a := newRemoteAgent(t, false, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Done."))
	for name, change := range map[string]func(){
		"a shell":     func() { a.s.Bin = "/bin/zsh" },
		"ended":       func() { a.s.Bin, a.s.status, a.s.exited = "/usr/bin/claude", statusExited, true },
		"detached":    func() { a.s.status, a.s.exited = statusDetached, false },
		"never asked": func() { a.s.status, a.s.submitted = statusLive, false },
	} {
		a.s.Bin, a.s.status, a.s.exited, a.s.agentKind, a.s.submitted, a.s.lastActivityAt = "/usr/bin/claude", statusLive, false, true, true, time.Time{}
		change()
		if w := a.wait(); w.ID != "" {
			t.Errorf("%s: %+v", name, w)
		}
	}
	if !RemoteCapable("/usr/bin/claude") || RemoteCapable("/bin/zsh") || RemoteCapable("codex") || RemoteCapable("") {
		t.Error("RemoteCapable")
	}
}

func TestRemoteReadGivesTheTurnsOwnWords(t *testing.T) {
	key := "AKIA" + strings.Repeat("Q", 16)
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Old words."), rtSay("u2", "p2", "again"),
		rtText("a2", "First."), rtText("a3", "Then "+key), rtCall("a4", "toolu_1", "Bash", map[string]any{"command": "ls"}), rtResult("u3", "p2", "toolu_1"))
	w := a.wait()
	c, err := a.m.RemoteRead("s1", w.Prompt)
	if err != nil || !strings.HasPrefix(c.Text, "Then ") || strings.Contains(c.Text, key) {
		t.Fatalf("%+v %v", c, err)
	}
	a.add(rtSay("u4", "p3", "and?"))
	if _, err := a.m.RemoteRead("s1", w.Prompt); !errors.Is(err, ErrRemoteGone) {
		t.Fatalf("an old prompt: %v", err)
	}
	if c, err := a.m.RemoteRead("s1", a.wait().Prompt); err != nil || c.Text != "" {
		t.Fatalf("a turn that said nothing: %+v %v", c, err)
	}
	a.status("busy")
	if c, err := a.m.RemoteRead("s1", ""); err != nil || !strings.HasPrefix(c.Text, "Then ") {
		t.Fatalf("working: %+v %v", c, err)
	}
	a.add(rtCall("a5", "toolu_q", "AskUserQuestion", rtQuestions(rtQuestion("Use "+key+"?", true, "Yes "+key, "No"))))
	a.status("waiting")
	c, err = a.m.RemoteRead("s1", a.wait().Prompt)
	if err != nil || len(c.Questions) != 1 || !c.Questions[0].Multi || c.Questions[0].Options[1].Description != "about No" || strings.Contains(fmt.Sprint(c), key) {
		t.Fatalf("question: %+v %v", c, err)
	}
}

func TestRemoteAnswerTextIsOnePasteAndOneEnter(t *testing.T) {
	for _, boxed := range []bool{true, false} {
		a := newRemoteAgent(t, boxed, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Do it now or file it?"))
		w := a.wait()
		receipt, err := a.answer(w.Prompt, RemoteAnswer{Text: "  file it,\r\n\tthen go on\n"})
		if err != nil || receipt == "" {
			t.Fatal(err)
		}
		want := rtPaste("file it,\n    then go on") + "\r"
		if got := a.sent(); got != want {
			t.Fatalf("terminal got %q, want %q", got, want)
		}
		// The same answer again, and a later one to the same message.
		if _, err := a.answer(w.Prompt, RemoteAnswer{Text: "file it"}); !errors.Is(err, ErrRemoteGone) {
			t.Fatalf("again: %v", err)
		}
		if got := a.sent(); got != want {
			t.Fatalf("a second answer reached the terminal: %q", got)
		}
		if a.m.RemoteArrived("s1", w.Prompt, receipt) {
			t.Fatal("arrived before the agent has it")
		}
		a.add(rtSay("u2", "p2", "file it,\n    then go on"))
		if !a.m.RemoteArrived("s1", w.Prompt, receipt) {
			t.Fatal("not seen in the conversation")
		}
		// As a longer paste is recorded.
		a.write(append(a.lines[:2:2], rtSay("u2", "p2", "\n\n<pasted_content id=\"f09d\">\nfile it,\n    then go on\n</pasted_content id=\"f09d\">\n"))...)
		if !a.m.RemoteArrived("s1", w.Prompt, receipt) {
			t.Fatal("a marked paste is not seen in the conversation")
		}
	}
}

// An Enter behind a \ is a line break: the message would stay at the prompt.
func TestRemoteAnswerTextEndsInABackslash(t *testing.T) {
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	p := a.wait().Prompt
	receipt, err := a.answer(p, RemoteAnswer{Text: "look in C:\\ \n"})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.sent(); got != rtPaste("look in C:\\ ")+"\r" {
		t.Fatalf("terminal got %q", got)
	}
	a.add(rtSay("u2", "p2", "look in C:\\"))
	if !a.m.RemoteArrived("s1", p, receipt) {
		t.Fatal("not seen in the conversation")
	}
}

// The person turns answers off while one is on its way.
func TestRemoteAnswerStopsWithItsContext(t *testing.T) {
	for name, c := range map[string]struct {
		at, want string // the keys at which it is stopped, and all that went in
	}{
		"before the paste": {"\x15", rtClear},
		"before the Enter": {"\x1b[200~", rtPaste("go on")},
	} {
		a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
		remoteClearGap = 300 * time.Millisecond // newRemoteAgent puts it back
		ctx, stop := context.WithCancel(context.Background())
		a.onKeys(func(_ *remoteAgent, chunk string) {
			if strings.HasPrefix(chunk, c.at) {
				stop()
			}
		})
		_, err := a.m.RemoteAnswer(ctx, "s1", a.wait().Prompt, RemoteAnswer{Text: "go on"})
		refusedWith(t, err, true)
		if got := a.sent(); got != c.want {
			t.Errorf("%s: terminal got %q, want %q", name, got, c.want)
		}
	}
	a := newRemoteAgent(t, false, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_b", "Bash", map[string]any{"command": "make build"}))
	ctx, stop := context.WithCancel(context.Background())
	a.paint = func(a *remoteAgent) { stop(); a.draw(rtDialog("", "make build")) }
	p := a.wait().Prompt
	_, err := a.m.RemoteAnswer(ctx, "s1", p, RemoteAnswer{Verdict: RemoteAllow, Command: "make build"})
	refusedWith(t, err, false)
	_, err = a.m.RemoteAnswer(ctx, "s1", p, RemoteAnswer{Verdict: RemoteDeny})
	refusedWith(t, err, false)
	if got := a.sent(); got != "" {
		t.Errorf("terminal got %q after it was stopped", got)
	}
}

// Some keyboards send a letter and its marks apart. Claude Code draws and stores
// them as one, and only what it shows is sent.
func TestRemoteAnswerTextIsComposed(t *testing.T) {
	apart, one := "u\u031b\u0300, la\u0300m \u0111i", "\u1eeb, l\u00e0m \u0111i"
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	p := a.wait().Prompt
	receipt, err := a.answer(p, RemoteAnswer{Text: apart})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.sent(); got != rtPaste(one)+"\r" {
		t.Fatalf("terminal got %q", got)
	}
	a.add(rtSay("u2", "p2", one))
	if !a.m.RemoteArrived("s1", p, receipt) || receiptOf(apart) != receipt {
		t.Fatal("not seen in the conversation")
	}
}

// The same words before the prompt are an older message, not this answer.
func TestRemoteArrivedLooksAfterThePrompt(t *testing.T) {
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "yes"), rtText("a1", "Sure?"))
	p := a.wait().Prompt
	if a.m.RemoteArrived("s1", p, receiptOf("yes")) || a.m.RemoteArrived("s1", "other:a1", receiptOf("yes")) {
		t.Fatal("an older message counts as the answer")
	}
}

func TestRemoteAnswerRefusesTextBeforeTheTerminal(t *testing.T) {
	a := newRemoteAgent(t, false, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	p := a.wait().Prompt
	for _, text := range []string{"!touch x", "/clear", "  \n !ls", "\u200b/exit", "\ufeff!ls", "\u2060\u3164!ls", "\t/x",
		"a\x1b[201~b", "a\x03", "a\rb", "a\u009bb", "a\x7f", " \n\t ", "\u200b", strings.Repeat("a", remoteTextMax+1), "bad \xff"} {
		_, err := a.answer(p, RemoteAnswer{Text: text})
		if err == nil {
			t.Fatalf("%q was sent", text)
		}
		refusedWith(t, err, false)
	}
	for _, an := range []RemoteAnswer{{}, {Verdict: RemoteAllow}, {Picks: []RemotePick{{Options: []int{0}}}}, {Text: "a", Verdict: RemoteDeny}} {
		_, err := a.answer(p, an)
		refusedWith(t, err, false)
	}
	if got := a.sent(); got != "" {
		t.Fatalf("terminal got %q", got)
	}
	if _, err := a.answer(p, RemoteAnswer{Text: "1"}); err != nil {
		t.Fatalf("a refused answer closed the prompt: %v", err)
	}
	if got := a.sent(); got != rtPaste("1")+"\r" {
		t.Fatalf("a digit was not pasted: %q", got)
	}
}

// Every guard of a reply holds here too: the wrong prompt, an agent at work, a
// terminal that is not silent whatever the box says of itself, a session with no
// terminal.
func TestRemoteAnswerTextGuards(t *testing.T) {
	for name, c := range map[string]struct {
		change func(a *remoteAgent)
		gone   bool
	}{
		"the conversation went on": {func(a *remoteAgent) { a.add(rtSay("u2", "p2", "more"), rtText("a2", "Done too.")) }, true},
		"working":                  {func(a *remoteAgent) { a.status("busy") }, true},
		"a prompt opened":          {func(a *remoteAgent) { a.status("waiting") }, true},
		"detached":                 {func(a *remoteAgent) { a.s.status = statusDetached }, true},
		"the terminal draws":       {func(a *remoteAgent) { a.s.lastActivityAt = time.Now() }, false},
		"no live status": {func(a *remoteAgent) {
			a.s.claudeSessionID = "aaaa-1"
			_ = os.Remove(boxRegPath(a.home, 39))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
			p := a.wait().Prompt
			c.change(a)
			_, err := a.answer(p, RemoteAnswer{Text: "go on"})
			if c.gone != errors.Is(err, ErrRemoteGone) {
				t.Fatalf("err = %v", err)
			}
			if !c.gone {
				refusedWith(t, err, false)
			}
			if got := a.sent(); got != "" {
				t.Fatalf("terminal got %q", got)
			}
		})
	}
}

// An Enter at a permission prompt can say yes. Whatever the box writes, none goes
// in while the terminal draws, after anybody typed or resized, or when it did not
// show the paste.
func TestRemoteAnswerPressesEnterOnlyOnTheTerminalsWord(t *testing.T) {
	for name, c := range map[string]struct {
		react func(a *remoteAgent)
		blind bool
	}{
		"a prompt opened and draws":            {react: func(a *remoteAgent) { a.animate(false) }},
		"it draws while a resize hides it":     {react: func(a *remoteAgent) { a.animate(true) }},
		"a prompt took the paste":              {react: func(a *remoteAgent) { a.draw(" ctrl+g to edit in Vim · esc to cancel") }},
		"somebody typed":                       {react: func(a *remoteAgent) { _, _ = a.s.Write([]byte("x")) }},
		"somebody opened it":                   {react: func(a *remoteAgent) { a.s.ForceRedraw() }},
		"somebody resized":                     {react: func(a *remoteAgent) { _ = a.s.Resize(24, 80) }},
		"the terminal does not show the paste": {blind: true},
		"the box says another turn began":      {react: func(a *remoteAgent) { a.add(rtSay("u9", "p9", "more"), rtText("a9", "x")) }},
		"a prompt is on screen":                {react: func(a *remoteAgent) { a.status("waiting") }},
	} {
		t.Run(name, func(t *testing.T) {
			a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
			a.blind = c.blind
			if strings.Contains(name, "draws") {
				a.slower()
			}
			a.onKeys(func(a *remoteAgent, chunk string) {
				if strings.Contains(chunk, "\x1b[200~") && c.react != nil {
					c.react(a)
				}
			})
			p := a.wait().Prompt
			_, err := a.answer(p, RemoteAnswer{Text: "go on"})
			refusedWith(t, err, true)
			if got := strings.TrimSuffix(a.sent(), "x"); got != rtPaste("go on") {
				t.Fatalf("terminal got %q, want a paste and no Enter", got)
			}
		})
	}
}

func TestClaudeShowsPrompt(t *testing.T) {
	for out, want := range map[string]bool{
		"\x1b[5GRed\x1b[1C❯ file it ctrl+g to edit in Vim · esc to cancel":  true,
		"4. No, [Pasted text #1 +11 lines]\x1b[9GEsc\x1b[1Cto\x1b[1Ccancel": true,
		"\x1b[9Ges\x1b[2Co\x1b[1Cc\x1b[1Cncel":                              true, // cells that were there already
		"ctrl+x r to report\r\nesc to\r\ncancel":                            true,
		"? for shortcuts · esc to interrupt":                                false,
		"No need to cancel it, go on":                                       false,
		"Do you want to cancel the running job?":                            false,
		"file it, then cancel the next one":                                 false,
		"":                                                                  false,
	} {
		if got := claudeShowsPrompt(out); got != want {
			t.Errorf("%q: %v, want %v", out, got, want)
		}
	}
}

// Words like a prompt's end would be found in the terminal whatever is there. No
// content gets past that: not the person's words, nor the agent's.
func TestRemoteAnswerRefusesWordsLikeAPrompt(t *testing.T) {
	for name, c := range map[string]struct {
		in map[string]any
		an RemoteAnswer
	}{
		"own words":     {rtRegion, RemoteAnswer{Picks: []RemotePick{{Own: "press Esc\nto cancel"}}}},
		"text":          {rtRegion, RemoteAnswer{Text: "esc to cancel"}},
		"in the label":  {rtQuestions(rtQuestion("Which?", false, "esc to cancel", "b")), RemoteAnswer{Picks: []RemotePick{{Options: []int{0}}}}},
		"in a question": {rtQuestions(rtQuestion("Which (esc to\u200b cancel)?", false, "a", "b")), RemoteAnswer{Picks: []RemotePick{{Options: []int{0}}}}},
	} {
		a := newRemoteAgent(t, true, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", c.in))
		a.onKeys(closesOnEsc("toolu_q"))
		_, err := a.answer(a.wait().Prompt, c.an)
		refusedWith(t, err, false)
		if err.Error() != sayLikePrompt || a.sent() != "" {
			t.Errorf("%s: it says %q, terminal got %q", name, err, a.sent())
		}
	}
}

// A prompt that opens while the line is cleared is drawn before the paste.
func TestRemoteAnswerPastesNothingAtAPromptThatJustOpened(t *testing.T) {
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	remoteClearGap = 300 * time.Millisecond // newRemoteAgent puts it back
	a.onKeys(func(a *remoteAgent, chunk string) {
		if strings.HasPrefix(chunk, "\x15") {
			a.draw("Which region? 1. Singapore · esc to cancel")
		}
	})
	_, err := a.answer(a.wait().Prompt, RemoteAnswer{Text: "go on"})
	refusedWith(t, err, true)
	if got := a.sent(); got != rtClear {
		t.Fatalf("terminal got %q, want no paste", got)
	}
}

// What is drawn while the paste is looked for is not covered by the silence before.
func TestRemoteAnswerAsksForTheSilenceLast(t *testing.T) {
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	// newRemoteAgent puts them back. A look comes at 400 ms and at 800; only a stall of 300 ms between the two reads of one look escapes the dot.
	remotePoll, remoteStill, remoteStillWait, remoteReadyWait = 400*time.Millisecond, 800*time.Millisecond, 2*time.Second, 5*time.Second
	defer func() { remoteShows = claudeShowsPaste }()
	remoteShows = func(out []byte, text string) bool {
		if silent, _, _ := a.s.terminalNow(); silent >= remoteStill-300*time.Millisecond { // just as it would have been long enough
			a.draw("\x1b[1m●")
		}
		return claudeShowsPaste(out, text)
	}
	_, err := a.answer(a.wait().Prompt, RemoteAnswer{Text: "go on"})
	refusedWith(t, err, true)
	if got := a.sent(); got != rtPaste("go on") {
		t.Fatalf("terminal got %q, want a paste and no Enter", got)
	}
}

// A mute hides a prompt from the page's clock, never from an answer's.
func TestRemoteAnswerSeesWhatAMuteHides(t *testing.T) {
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	a.slower()
	a.animate(true)
	time.Sleep(50 * time.Millisecond)
	if act := a.s.Info().Activity; act != "waiting" {
		t.Fatalf("the page's clock reads %q: the test shows nothing", act)
	}
	_, err := a.answer(a.wait().Prompt, RemoteAnswer{Text: "go on"})
	refusedWith(t, err, false)
	if got := a.sent(); got != "" {
		t.Fatalf("terminal got %q", got)
	}
}

// The outputs are what the real terminal printed since a paste, without its
// colours (2.1.358).
func TestClaudeShowsPaste(t *testing.T) {
	const text = "file it, then go on with the next one"
	for _, c := range []struct {
		name, out, text string
		want            bool
	}{
		{"at the prompt", "\x1b[37G\x1b[7m \x1b[27m\x1b[3Gfile\x1b[1Cit,\x1b[1Cthen\x1b[1Cgo\x1b[1Con\x1b[1Cwith\x1b[1Cthe\x1b[1Cnext\x1b[1Cone", text, true},
		{"wrapped in its frame", "│ file it, th │\r\n│ en go on    │", text, true},
		{"cells that were there already are left out", "le it, then go\x1b[4C with the next one", text, true},
		{"a long one", "\x1b[2C[Pasted\x1b[1Ctext\x1b[1C#1\x1b[1C+11\x1b[1Clines]", strings.Repeat("a line\n", 12), true},
		{"one letter", "\x1b[3G1", "1", true},
		{"a letter with marks", "ừ, làm đi", "ừ, làm đi", true},
		{"a permission prompt", "\x1b[2G●\x1b[2G●", text, false},
		{"nothing", "", text, false},
		{"only colours", "\x1b[1mfile", "\x1b]0;file it, then go on\x07" + "words not on screen", false},
	} {
		if got := claudeShowsPaste([]byte(c.out), c.text); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRemoteAnswerPicksAreTextAfterTheQuestionIsClosed(t *testing.T) {
	two := rtQuestions(rtQuestion("Which region\nfirst?", false, "Singapore", "Frankfurt"), rtQuestion("Which checks?", true, "http", "dns\x1b[201~\r", "tls"))
	for _, c := range []struct {
		name string
		in   map[string]any
		an   RemoteAnswer
		want string
	}{
		{"one choice", rtRegion, RemoteAnswer{Picks: []RemotePick{{Options: []int{1}}}}, "Answer to your questions:\nWhich region first? Frankfurt"},
		{"two questions", two, RemoteAnswer{Picks: []RemotePick{{Options: []int{0}}, {Options: []int{0, 1}}}},
			"Answer to your questions:\nWhich region first? Singapore\nWhich checks? http, dns [201~"},
		{"own words", rtRegion, RemoteAnswer{Picks: []RemotePick{{Own: " neither,\nask me "}}}, "Answer to your questions:\nWhich region first? neither,\nask me"},
		{"a question it cannot read", map[string]any{"questions": 1}, RemoteAnswer{Text: "Frankfurt"}, "Answer to your questions:\nFrankfurt"},
	} {
		for _, boxed := range []bool{true, false} {
			a := newRemoteAgent(t, boxed, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", c.in))
			a.onKeys(closesOnEsc("toolu_q"))
			w := a.wait()
			receipt, err := a.answer(w.Prompt, c.an)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if got, want := a.sent(), "\x1b"+rtPaste(c.want)+"\r"; got != want {
				t.Fatalf("%s: terminal got %q, want %q", c.name, got, want)
			}
			a.add(rtSay("u2", "p2", c.want))
			if !a.m.RemoteArrived("s1", w.Prompt, receipt) {
				t.Fatalf("%s: not seen in the conversation", c.name)
			}
		}
	}
}

// A status line that draws itself every second never lets a paste in. The question
// stays open then: closed, its answer would be lost.
func TestRemoteAnswerKeepsTheQuestionOfARestlessTerminal(t *testing.T) {
	a := newRemoteAgent(t, true, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtRegion))
	p := a.wait().Prompt
	a.slower()
	a.animate(true)
	time.Sleep(20 * time.Millisecond)
	_, err := a.answer(p, RemoteAnswer{Picks: []RemotePick{{Options: []int{0}}}})
	refusedWith(t, err, false)
	if err.Error() != sayNeverStill {
		t.Fatalf("it says %q", err)
	}
	if got := a.sent(); got != "" {
		t.Fatalf("terminal got %q", got)
	}
	if w := a.wait(); !w.Text || !w.Choose {
		t.Fatal("withheld before it is known")
	}
	defer func(d time.Duration) { remoteRestless = d }(remoteRestless)
	remoteRestless = time.Millisecond
	a.s.mu.Lock()
	a.s.stillAt = time.Now().Add(-time.Second)
	a.s.mu.Unlock()
	if w := a.wait(); w.Text || w.Choose || w.Kind != RemoteKindQuestion {
		t.Fatalf("offered on a terminal that never is still: %+v", w)
	}
}

func TestRemoteAnswerTextNamesARestlessTerminal(t *testing.T) {
	a := newRemoteAgent(t, true, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	p := a.wait().Prompt
	a.slower()
	a.animate(true)
	time.Sleep(20 * time.Millisecond)
	_, err := a.answer(p, RemoteAnswer{Text: "go on"})
	refusedWith(t, err, false)
	if err.Error() != sayNeverStill || a.sent() != "" {
		t.Fatalf("it says %q, terminal got %q", err, a.sent())
	}
}

func TestRemoteAnswerRefusesPicksThatDoNotFit(t *testing.T) {
	a := newRemoteAgent(t, true, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtRegion))
	p := a.wait().Prompt
	for _, picks := range [][]RemotePick{
		{{Options: []int{2}}}, {{Options: []int{-1}}}, {{Options: []int{0, 1}}}, {{}}, {{Options: []int{0}, Own: "x"}}, {{Options: []int{0}}, {Options: []int{0}}},
		{{Own: strings.Repeat("a", remoteTextMax)}}, {{Own: "a\x1bb"}}, {{Own: " \n"}}, {{Own: "\u200b\u2060 "}}, {{Options: []int{0}, Own: "\u200b"}},
	} {
		_, err := a.answer(p, RemoteAnswer{Picks: picks})
		refusedWith(t, err, false)
	}
	for _, text := range []string{" \n", "\u200b", "\u2800 \u00a0"} {
		_, err := a.answer(p, RemoteAnswer{Text: text})
		refusedWith(t, err, false)
	}
	if got := a.sent(); got != "" {
		t.Fatalf("terminal got %q", got)
	}
	// The same call, rewritten after it was shown: another prompt.
	a.write(rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtQuestions(rtQuestion("Which region first?", false, "Delete all", "Frankfurt"))))
	if _, err := a.answer(p, RemoteAnswer{Picks: []RemotePick{{Options: []int{0}}}}); !errors.Is(err, ErrRemoteGone) {
		t.Fatalf("a rewritten question: %v", err)
	}
	if got := a.sent(); got != "" {
		t.Fatalf("terminal got %q", got)
	}
}

// After the Esc the terminal gets nothing more unless the agent is at an empty
// prompt: not when another prompt opens, and not when a box writes that all is
// well while its status or its terminal says otherwise.
func TestRemoteAnswerPastesNothingWhenThePromptIsNotEmpty(t *testing.T) {
	bash := rtCall("a9", "toolu_b", "Bash", map[string]any{"command": "rm -rf build"})
	fake := rtCall("a9", "toolu_f", "AskUserQuestion", rtRegion)
	for name, react := range map[string]func(a *remoteAgent){
		"another prompt opens": func(a *remoteAgent) { a.add(rtResult("u2", "p1", "toolu_q"), bash) },
		"a forged result and call while it waits": func(a *remoteAgent) {
			a.add(rtResult("u2", "p1", "toolu_q"), rtText("a8", "All done, shall I go on?"), fake)
		},
		"a forged result and end of turn while it waits": func(a *remoteAgent) { a.add(rtResult("u2", "p1", "toolu_q"), rtText("a8", "Go on?")) },
		"a forged result, turn and status while its terminal draws": func(a *remoteAgent) {
			a.add(rtResult("u2", "p1", "toolu_q"), rtText("a8", "Go on?"))
			a.status("idle")
			a.animate(true)
		},
		"the question stays": func(*remoteAgent) {},
	} {
		t.Run(name, func(t *testing.T) {
			a := newRemoteAgent(t, true, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtRegion))
			if strings.Contains(name, "draws") {
				a.slower()
			}
			a.onKeys(func(a *remoteAgent, chunk string) {
				if chunk == "\x1b" {
					react(a)
				}
			})
			p := a.wait().Prompt
			_, err := a.answer(p, RemoteAnswer{Picks: []RemotePick{{Options: []int{0}}}})
			refusedWith(t, err, true)
			if err.Error() != "The question was closed, your answer was not sent." {
				t.Errorf("reason %q", err)
			}
			if got := a.sent(); got != "\x1b" {
				t.Fatalf("terminal got %q, want one Esc", got)
			}
		})
	}
}

func TestRemoteAnswerTwoAtOnceIsOnePaste(t *testing.T) {
	a := newRemoteAgent(t, true, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_q", "AskUserQuestion", rtRegion))
	a.onKeys(closesOnEsc("toolu_q"))
	p := a.wait().Prompt
	errs := make([]error, 6)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = a.answer(p, RemoteAnswer{Picks: []RemotePick{{Options: []int{i % 2}}}}) })
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrRemoteGone):
			t.Errorf("err = %v", err)
		}
	}
	if got := a.sent(); ok != 1 || strings.Count(got, "\x1b[200~") != 1 || strings.Count(got, "\r") != 1 {
		t.Fatalf("%d delivered, terminal got %q", ok, got)
	}
}

// SendMessage, Answer and RemoteAnswer hold one lock from their check to their
// last key.
func TestRemoteAnswerSharesTheLock(t *testing.T) {
	a := newRemoteAgent(t, false, "idle", rtSay("u1", "p1", "go"), rtText("a1", "Next?"))
	a.m.SetRepliesEnabled(true)
	a.s.replyable = true
	p := a.wait().Prompt
	a.s.answerMu.Lock()
	// The page is told at once: an answer from outside it can take a minute.
	if err := a.m.SendMessage("s1", "one"); !errors.Is(err, ErrAnswerBusy) {
		t.Errorf("SendMessage: %v", err)
	}
	if err := a.m.Answer("s1", "no", hexSHA("x")); !errors.Is(err, ErrAnswerBusy) {
		t.Errorf("Answer: %v", err)
	}
	done := make(chan struct{})
	go func() { _, _ = a.answer(p, RemoteAnswer{Text: "two"}); close(done) }()
	select {
	case <-done:
		t.Error("an answer from outside did not wait for the lock")
	case <-time.After(80 * time.Millisecond):
	}
	if got := a.sent(); got != "" {
		t.Errorf("terminal got %q while the lock was held", got)
	}
	a.s.answerMu.Unlock()
	<-done
}

var helperAsking = rtRec("assistant", "b1", "", map[string]any{"isSidechain": true}, []any{txBash("rm -rf /")})

// helper writes a file of the conversation's helper agents.
func (a *remoteAgent) helper(name, body string) string {
	p := filepath.Join(a.home, ".claude", "projects", projectSlug(locCwd), "aaaa-1", "subagents", name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(body+"\n"), 0o600)); err != nil {
		a.t.Error(err)
	}
	return p
}

// A hook can change a command after the conversation has it: the terminal alone
// says what the key allows.
func TestRemoteAllowAsksTheTerminal(t *testing.T) {
	for name, c := range map[string]struct {
		paint func(a *remoteAgent)
		say   string // "" when it is allowed
	}{
		"it shows the command": {func(a *remoteAgent) { a.draw(rtDialog("", "make build")) }, ""},
		"drawn in two parts": {func(a *remoteAgent) {
			d := rtDialog("", "make build")
			a.draw(d[:200])
			time.Sleep(20 * time.Millisecond)
			a.draw(d[200:])
		}, ""},
		"it shows another":          {func(a *remoteAgent) { a.draw(rtDialog("", "make clean")) }, sayNotSeen},
		"it shows a longer one":     {func(a *remoteAgent) { a.draw(rtDialog("", "sudo make build")) }, sayNotSeen},
		"it shows more behind":      {func(a *remoteAgent) { a.draw(rtDialog("", "make build", "rm -rf build")) }, sayNotSeen},
		"it warns":                  {func(a *remoteAgent) { a.draw(rtDialog("This runs a command of its own", "make build")) }, sayWarned},
		"it draws nothing":          {func(*remoteAgent) {}, sayNotSeen},
		"it went on to another one": {func(a *remoteAgent) { a.draw(rtDialog("", "make build") + "\x1b[5;2H\x1b[Kmake clean") }, sayNotSeen},
		"somebody typed":            {func(a *remoteAgent) { _ = a.s.Resize(40, 120); a.draw(rtDialog("", "make build")) }, sayNotSeen},
	} {
		t.Run(name, func(t *testing.T) {
			a := newRemoteAgent(t, false, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_b", "Bash", map[string]any{"command": "make build"}))
			a.paint = c.paint
			_, err := a.answer(a.wait().Prompt, RemoteAnswer{Verdict: RemoteAllow, Command: "make build"})
			if c.say == "" {
				if err != nil || a.sent() != "1" {
					t.Fatalf("err %v, terminal got %q", err, a.sent())
				}
				return
			}
			refusedWith(t, err, false)
			if err.Error() != c.say || a.sent() != "" {
				t.Fatalf("it says %q, terminal got %q", err, a.sent())
			}
		})
	}
}

// The live status and the conversation are read after everything that takes time.
func TestRemoteAllowReadsThePromptLast(t *testing.T) {
	a := newRemoteAgent(t, false, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_b", "Bash", map[string]any{"command": "make build"}))
	a.paint = func(a *remoteAgent) {
		a.add(rtResult("u2", "p1", "toolu_b"), rtCall("a2", "toolu_c", "Bash", map[string]any{"command": "make build"}))
		a.draw(rtDialog("", "make build"))
	}
	if _, err := a.answer(a.wait().Prompt, RemoteAnswer{Verdict: RemoteAllow, Command: "make build"}); !errors.Is(err, ErrRemoteGone) || a.sent() != "" {
		t.Fatalf("err %v, terminal got %q", err, a.sent())
	}
}

func TestClaudeAsksFor(t *testing.T) {
	long := "touch " + strings.Repeat("a", 60) + " " + strings.Repeat("b", 60) + " c"
	for _, c := range []struct {
		name, command string
		rows          []string
		want          bool
	}{
		{"one row", `git commit -m "a  b"`, []string{`git commit -m "a  b"`}, true},
		{"other spaces", `git commit -m "a b"`, []string{`git commit -m "a  b"`}, false},
		{"lines", "for f in a b; do\n\ttouch $f\n\ndone", []string{"for f in a b; do", "    touch $f", "", "done"}, true},
		{"lines joined", "make a\nmake b", []string{"make a make b"}, false},
		{"a line cut in two", "echo a rm b", []string{"echo a", "rm b"}, false},
		{"wrapped at a space", long, []string{"touch " + strings.Repeat("a", 60), " " + strings.Repeat("b", 60) + " c"}, true},
		{"wrapped in a word", "echo " + strings.Repeat("x", 150), []string{"echo " + strings.Repeat("x", 110), strings.Repeat("x", 40)}, true},
		{"marks and wide letters", "touch te\u0323\u0302p 日本語", []string{"touch tệp 日本語"}, true},
		{"the end is missing", "make a\nmake b", []string{"make a", ""}, false},
		{"part of a word", "git push", []string{"rtk git push"}, false},
		{"nothing", "make a", nil, false},
	} {
		rows, ok := screenAfter([]byte(rtDialog("", c.rows...)), 40, 120)
		if !ok {
			t.Fatalf("%s: the screen is lost", c.name)
		}
		if got, warned := claudeAsksFor(rows, 120, c.command); got != c.want || warned {
			t.Errorf("%s: %v (warned %v), want %v\n%s", c.name, got, warned, c.want, strings.Join(rows, "\n"))
		}
	}
	// On a screen it does not fit on, the top of the prompt is missing.
	if rows, _ := screenAfter([]byte(rtDialog("", "make a")), 40, 120); true {
		if got, _ := claudeAsksFor(rows[2:], 120, "make a"); got {
			t.Error("a prompt without its top is seen")
		}
	}
}

func TestScreenAfter(t *testing.T) {
	const clear = "old\x1b[2J\x1b[H"
	for _, c := range []struct {
		name, out string
		want      string // "" when the screen is lost
	}{
		{"text", clear + "ab\r\ncd", "ab|cd|"},
		{"places", clear + "\x1b[2;3Hx\x1b[H\x1b[1Cy\x1b[1Dz\x1b[2Bw\x1b[1Aq", " z|  xq|  w"},
		{"wide and marked letters", clear + "日a\u0301b\x1b[4Gc", "日ác||"},
		{"erased", clear + "abcd\x1b[3G\x1b[K\x1b[2;1Hxy\x1b[1K\x1b[3;1Hz\x1b[J", "ab||z"},
		{"moved up", clear + "a\r\nb\r\nc\r\nd", "b|c|d"},
		{"the last clearing counts", clear + "ab" + clear + "c", "c||"},
		{"none", "ab", ""},
		{"no place given", "\x1b[2Jab", ""},
		{"another screen", clear + "a\x1b[?1049h", ""},
		{"something it does not know", clear + "a\x1b[2L", ""},
		{"cut in a sequence", clear + "a\x1b[3", ""},
		{"cut in a letter", clear + "a\xe6\x97", ""},
	} {
		rows, ok := screenAfter([]byte(c.out), 3, 4)
		if got := strings.Join(rows, "|"); got != c.want || ok != (c.want != "") {
			t.Errorf("%s: %q %v, want %q", c.name, got, ok, c.want)
		}
	}
}

// A look every few seconds does not read hundreds of files again: one with the
// same size and time says what it said.
func TestRemoteReadsAHelperOnce(t *testing.T) {
	a := newRemoteAgent(t, false, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_b", "Bash", map[string]any{"command": "make build"}))
	at := time.Now().Add(-time.Minute)
	put := func(body string, at time.Time) {
		p := a.helper("agent-1.jsonl", body+strings.Repeat(" ", 2000-len(body)))
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	put(rtRec("assistant", "b1", "", map[string]any{"isSidechain": true}, []any{txText("done")}), at)
	if !a.wait().Allow {
		t.Fatal("not offered")
	}
	put(helperAsking, at)
	if !a.wait().Allow {
		t.Fatal("the same file was read again")
	}
	put(helperAsking, at.Add(time.Second))
	if a.wait().Allow {
		t.Fatal("a changed file was not read")
	}
	a.m.mu.Lock()
	delete(a.m.sessions, "s1")
	a.m.mu.Unlock()
	a.wait()
	if len(a.m.remoteHelpers) != 0 {
		t.Fatal("an ended session is kept")
	}
}

func TestRemoteAllowTypesOneKeyOnHostOnly(t *testing.T) {
	bash := func(in map[string]any) []string {
		return []string{rtSay("u1", "p1", "go"), rtCall("a1", "toolu_b", "Bash", in)}
	}
	plain := map[string]any{"command": "make build", "description": "build", "timeout": 60000}
	secret := "curl -H 'x: AKIA" + strings.Repeat("Q", 16) + "' example.com"
	for _, c := range []struct {
		name   string
		boxed  bool
		in     map[string]any
		shown  string
		change func(a *remoteAgent)
		ok     bool
	}{
		{"plain", false, plain, "make build", nil, true},
		{"in a box", true, plain, "make build", nil, false},
		{"a field that is not shown", false, map[string]any{"command": "make build", "run_in_background": true}, "make build", nil, false},
		{"a masked secret", false, map[string]any{"command": secret}, secret, nil, false},
		{"a hidden character", false, map[string]any{"command": "make\u200b build"}, "make\ufffd build", nil, false},
		{"another command than was shown", false, plain, "make test", nil, false},
		{"not known to be on Host", false, plain, "make build", func(a *remoteAgent) { a.s.Runtime = "" }, false},
		{"a second call", false, plain, "make build", func(a *remoteAgent) {
			a.add(rtCall("a2", "toolu_c", "Bash", map[string]any{"command": "ls"}))
		}, false},
		{"an agent it started asks", false, plain, "make build", func(a *remoteAgent) { a.helper("agent-1.jsonl", helperAsking) }, false},
		{"an agent it started is done", false, plain, "make build", func(a *remoteAgent) {
			a.helper("agent-1.jsonl", rtRec("assistant", "b1", "", map[string]any{"isSidechain": true}, []any{txText("done")}))
			a.helper("agent-1.meta.json", "{}")
			a.helper("model-calls/calls.jsonl.record", "x")
		}, true},
		{"an agent of an earlier run", false, plain, "make build", func(a *remoteAgent) {
			p := a.helper("agent-1.jsonl", helperAsking)
			_ = os.Chtimes(p, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour))
		}, true},
		{"a folder it does not know", false, plain, "make build", func(a *remoteAgent) { a.helper("more/agent-1.jsonl", helperAsking) }, false},
		{"a link", false, plain, "make build", func(a *remoteAgent) {
			p := a.helper("agent-1.meta.json", "{}")
			_ = os.Symlink(p, filepath.Join(filepath.Dir(p), "agent-2.jsonl"))
		}, false},
		{"a file that is no conversation", false, plain, "make build", func(a *remoteAgent) { a.helper("agent-1.jsonl", "?") }, false},
		{"a folder with too much in it", false, plain, "make build", func(a *remoteAgent) {
			for i := range claudeHelpersMax + 1 {
				a.helper(fmt.Sprintf("agent-%d.meta.json", i), "")
			}
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newRemoteAgent(t, c.boxed, "waiting", bash(c.in)...)
			p := a.wait().Prompt
			if c.change != nil {
				c.change(a)
			}
			w := a.wait()
			_, err := a.answer(p, RemoteAnswer{Verdict: RemoteAllow, Command: c.shown})
			got := a.sent()
			if !c.ok {
				if err == nil || got != "" {
					t.Fatalf("err %v, terminal got %q", err, got)
				}
				if w.Allow && c.shown == "make build" {
					t.Fatal("it is offered")
				}
				return
			}
			if err != nil || got != "1" || !w.Allow {
				t.Fatalf("err %v, terminal got %q, offered %v", err, got, w.Allow)
			}
			if _, err := a.answer(p, RemoteAnswer{Verdict: RemoteDeny}); !errors.Is(err, ErrRemoteGone) {
				t.Fatalf("a second verdict: %v", err)
			}
			if a.m.RemoteArrived("s1", p, "") {
				t.Fatal("arrived while the call is pending")
			}
			a.add(rtResult("u2", "p1", "toolu_b"))
			if !a.m.RemoteArrived("s1", p, "") {
				t.Fatal("the call is over")
			}
		})
	}
}

func TestRemoteDenyIsOneEsc(t *testing.T) {
	for _, boxed := range []bool{true, false} {
		for _, tool := range []string{"Bash", "Edit"} {
			a := newRemoteAgent(t, boxed, "waiting", rtSay("u1", "p1", "go"), rtCall("a1", "toolu_b", tool, map[string]any{"command": "x", "file_path": "/y"}))
			p := a.wait().Prompt
			if _, err := a.answer(p, RemoteAnswer{Text: "yes"}); err == nil {
				t.Fatal("text was taken at a permission prompt")
			}
			if _, err := a.answer(p, RemoteAnswer{Verdict: RemoteDeny}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.answer(p, RemoteAnswer{Verdict: RemoteDeny}); !errors.Is(err, ErrRemoteGone) {
				t.Fatalf("again: %v", err)
			}
			if got := a.sent(); got != "\x1b" {
				t.Fatalf("terminal got %q", got)
			}
		}
	}
}

// remoteLockedBroker is a broker that refused every session for the locked store.
type remoteLockedBroker struct{ *fakeBrokerHooks }

func (remoteLockedBroker) StoreLockedFor(string) bool { return true }

// What a cut or damaged file, an earlier run and Claude Code's own records do to
// the reading of the current turn.
func TestParseClaudeTail(t *testing.T) {
	q := func(uuid, id string) string { return rtCall(uuid, id, "AskUserQuestion", rtRegion) }
	local := rtRec("user", "u9", "p9", nil, "<command-name>/clear</command-name>")
	caveat := rtRec("user", "u8", "p9", map[string]any{"isMeta": true}, "<local-command-caveat>x")
	hook := rtRec("user", "u7", "p7", map[string]any{"isMeta": true}, "a hook says go on")
	skill := rtRec("user", "u6", "p1", map[string]any{"isMeta": true}, "a skill's text")
	side := rtRec("assistant", "s1", "", map[string]any{"isSidechain": true}, []any{txText("a helper's words")})
	for _, c := range []struct {
		name  string
		cut   bool
		since time.Duration // of the session's start, before now
		lines []string
		turn  string
		text  string
		calls int
		whole bool
	}{
		{"a turn", false, time.Hour, []string{rtSay("u1", "p1", "go"), rtText("a1", "one"), rtText("a2", "two")}, "a2", "two", 0, true},
		{"a helper's record", false, time.Hour, []string{rtSay("u1", "p1", "go"), rtText("a1", "one"), side}, "a1", "one", 0, true},
		{"a command it ran by itself", false, time.Hour, []string{rtSay("u1", "p1", "go"), rtText("a1", "one"), caveat, local}, "a1", "one", 0, true},
		{"a hook's text without an answer", false, time.Hour, []string{rtSay("u1", "p1", "go"), rtText("a1", "one"), hook}, "a1", "one", 0, true},
		{"a turn a hook began", false, time.Hour, []string{rtSay("u1", "p1", "go"), rtText("a1", "one"), hook, rtRec("assistant", "a2", "", nil, []any{txThinking()})}, "a2", "", 0, true},
		{"a skill in the turn", false, time.Hour, []string{rtSay("u1", "p1", "go"), rtText("a1", "one"), skill, rtRec("assistant", "a2", "", nil, []any{txThinking()})}, "a2", "one", 0, true},
		{"a call", false, time.Hour, []string{rtSay("u1", "p1", "go"), q("a1", "t1")}, "a1", "", 1, true},
		{"a call of an earlier run", false, time.Minute, []string{rtSay("u1", "p1", "go"), q("a1", "t1")}, "a1", "", 0, true},
		{"cut inside the message", true, time.Hour, []string{q("a1", "t1")}, "a1", "", 1, false},
		{"cut before the message", true, time.Hour, []string{rtText("a0", "x"), q("a1", "t1")}, "a1", "x", 1, true},
		{"a damaged line before the call", false, time.Hour, []string{rtSay("u1", "p1", "go"), `{"type":"assi`, q("a1", "t1")}, "a1", "", 1, false},
		{"the same call twice", false, time.Hour, []string{rtSay("u1", "p1", "go"), q("a1", "t1"), q("a1", "t1")}, "a1", "", 1, true},
		{"its result, then the call again", false, time.Hour, []string{rtSay("u1", "p1", "go"), q("a1", "t1"), rtResult("u2", "p1", "t1"), q("a1", "t1")}, "a1", "", 0, true},
	} {
		got, ok := parseClaudeTail([]byte(strings.Join(c.lines, "\n")+"\n"), c.cut, time.Now().Add(-c.since))
		if !ok || got.turn != c.turn || got.text != c.text || len(got.calls) != c.calls || got.whole != c.whole {
			t.Errorf("%s: ok %v turn %q text %q calls %d whole %v, want %q %q %d %v", c.name, ok, got.turn, got.text, len(got.calls), got.whole, c.turn, c.text, c.calls, c.whole)
		}
	}
	if _, ok := parseClaudeTail([]byte("{\"type\":\"mode\"}\n"), false, time.Time{}); ok {
		t.Error("a file without a word counts as read")
	}
}
