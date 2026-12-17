package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/launcher"
)

// fakeAuth plays the launcher's headless capability.
type fakeAuth struct {
	mu   sync.Mutex
	env  []string
	err  error
	asks []string
}

func (f *fakeAuth) HeadlessAuth(project string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks = append(f.asks, project)
	return slices.Clone(f.env), f.err
}

type agentRig struct {
	*rig
	auth  *fakeAuth
	agent *AgentExecutor
}

const goodOutput = `{"headline":"three readings","notes":["all fine"]}`

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()
	r := newRig(t)
	a := &agentRig{rig: r, auth: &fakeAuth{env: []string{"CLAUDE_CODE_OAUTH_TOKEN=sk-test-token"}}}
	a.agent = NewAgentExecutor(r.exec, a.auth)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	// By default the agent answers well.
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.25))}, nil
	}
	return a
}

func (a *agentRig) as(attempt int, msg string) AgentStep {
	return AgentStep{Instance: a.instr, App: a.app, RunID: testRun, Step: a.step("think"), Attempt: attempt, RetryMessage: msg}
}

func (a *agentRig) runAgent(s AgentStep) AgentStepResult {
	a.t.Helper()
	res, err := a.agent.Run(context.Background(), s)
	if err != nil {
		a.t.Fatalf("Run: %v", err)
	}
	return res
}

// stream is a stream-json run: a system line, an assistant line, then the
// result line (the documented fields, R21: synthesized).
func stream(session, structured string, cost float64) string {
	res := map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "num_turns": 3,
		"total_cost_usd": cost, "session_id": session, "permission_denials": []any{},
		"structured_output": json.RawMessage(structured),
	}
	b, _ := json.Marshal(res)
	return `{"type":"system","subtype":"init","session_id":"` + session + `"}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}` + "\n" +
		string(b) + "\n"
}

func sessionOf(s stepbox.Step) string {
	for i, a := range s.Argv {
		if a == "--session-id" && i+1 < len(s.Argv) {
			return s.Argv[i+1]
		}
	}
	return ""
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func compactFile(t *testing.T, a *agentRig, name string) string {
	t.Helper()
	b, err := fs.ReadFile(a.app.Files(), name)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestAgentArgv(t *testing.T) {
	a := newAgentRig(t)
	var steps []stepbox.Step
	var stdins []string
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		steps = append(steps, s)
		b := new(bytes.Buffer)
		if s.Stdin != nil {
			b.ReadFrom(s.Stdin)
		}
		stdins = append(stdins, b.String())
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.1))}, nil
	}
	if res := a.runAgent(a.as(1, "")); !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	s := steps[0]
	sid := sessionOf(s)
	if !uuidRE.MatchString(sid) {
		t.Fatalf("session id %q is not a v4 uuid", sid)
	}
	want := []string{
		"/usr/local/bin/claude", "-p", "--session-id", sid,
		"--output-format", "stream-json", "--verbose",
		"--json-schema", compactFile(t, a, "schemas/think.json"),
		"--max-budget-usd", "1.5",
		"--model", "sonnet",
		"--settings", "/work/agent/settings.json",
		"--setting-sources", "user",
		"--strict-mcp-config",
		"--mcp-config", "/work/agent/mcp.json",
	}
	if !slices.Equal(s.Argv, want) {
		t.Fatalf("argv:\n got %q\nwant %q", s.Argv, want)
	}
	prompt, err := fs.ReadFile(a.app.Files(), "prompts/think.md")
	if err != nil {
		t.Fatal(err)
	}
	// R9: the prompt goes on stdin, never into argv.
	if stdins[0] != string(prompt) {
		t.Fatalf("stdin %q, want the prompt file", stdins[0])
	}
	for _, w := range s.Argv {
		if strings.Contains(w, "readings collected") {
			t.Fatalf("prompt text in argv: %q", w)
		}
	}
	if s.Timeout.Minutes() != 15 {
		t.Fatalf("timeout %v, want the step's 15 minutes", s.Timeout)
	}
	if len(s.Mounts) != 0 {
		t.Fatalf("an agent step takes no extra mounts (no host bundle): %v", s.Mounts)
	}

	// A retry (D9) appends the checker's message to the prompt, on stdin, and is a
	// new session.
	if res := a.runAgent(a.as(2, "Use the numbers in in/collect only.")); !res.Outcome.OK() {
		t.Fatalf("retry outcome %+v", res.Outcome)
	}
	if want := string(prompt) + "\n\nUse the numbers in in/collect only."; stdins[1] != want {
		t.Fatalf("retry stdin %q, want %q", stdins[1], want)
	}
	if sessionOf(steps[1]) == sid || !uuidRE.MatchString(sessionOf(steps[1])) {
		t.Fatalf("retry session %q, want a new uuid", sessionOf(steps[1]))
	}
	for _, w := range steps[1].Argv {
		if strings.Contains(w, "in/collect only") {
			t.Fatalf("checker message in argv: %q", w)
		}
	}
}

// R8: the per-step pinned config, written into the step folder's agent/ piece.
func TestAgentSettings(t *testing.T) {
	a := newAgentRig(t)
	var settings, mcp []byte
	var home []string
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		settings, _ = os.ReadFile(filepath.Join(f.Dir(), "agent", "settings.json"))
		mcp, _ = os.ReadFile(filepath.Join(f.Dir(), "agent", "mcp.json"))
		home = walk(t, filepath.Join(f.Dir(), "home"))
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.1))}, nil
	}
	a.runAgent(a.as(1, ""))
	var got map[string]any
	if err := json.Unmarshal(settings, &got); err != nil {
		t.Fatalf("settings %q: %v", settings, err)
	}
	if got["model"] != "sonnet" {
		t.Errorf("model %v", got["model"])
	}
	perms, _ := got["permissions"].(map[string]any)
	allow, _ := perms["allow"].([]any)
	var names []string
	for _, x := range allow {
		names = append(names, x.(string))
	}
	// Bash is allowed whole: python3 and duckdb on the inputs and the state copy
	// must never turn into denied_tool (§6.2); the box is the fence.
	if !slices.Equal(names, []string{"Read", "Glob", "Grep", "Bash"}) {
		t.Errorf("permissions.allow %q", names)
	}
	for k := range got {
		if k != "model" && k != "permissions" {
			t.Errorf("unexpected settings key %q", k)
		}
	}
	if len(perms) != 1 {
		t.Errorf("permissions %v, want allow only", perms)
	}
	var m map[string]any
	if err := json.Unmarshal(mcp, &m); err != nil {
		t.Fatalf("mcp %q: %v", mcp, err)
	}
	if srv, ok := m["mcpServers"].(map[string]any); !ok || len(srv) != 0 || len(m) != 1 {
		t.Errorf("mcp config %q, want an empty server list", mcp)
	}
	// No host CLAUDE.md, agents or commands: the step home holds at most the
	// conversations mountpoint (the real step box makes it before docker runs).
	for _, h := range home {
		if h != ".claude/" && h != ".claude/projects/" {
			t.Errorf("step home holds %q", h)
		}
	}
}

// A manifest with no model leaves the account's default: no --model, no model key.
func TestAgentNoModel(t *testing.T) {
	a := newAgentRig(t)
	var argv []string
	var settings []byte
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		argv = s.Argv
		settings, _ = os.ReadFile(filepath.Join(f.Dir(), "agent", "settings.json"))
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.1))}, nil
	}
	as := a.as(1, "")
	as.Step.Model = ""
	a.runAgent(as)
	if slices.Contains(argv, "--model") || bytes.Contains(settings, []byte(`"model"`)) {
		t.Fatalf("argv %q settings %s", argv, settings)
	}
}

func TestAgentEnv(t *testing.T) {
	for _, k := range []string{"AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AGENTBOX_BROKER_SOCK", "GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(k, "from-the-daemon")
	}
	a := newAgentRig(t)
	a.runAgent(a.as(1, ""))
	if !slices.Equal(a.auth.asks, []string{"demo"}) {
		t.Fatalf("token asked for %q, want the instance's project", a.auth.asks)
	}
	s := a.box.steps[0]
	want := []string{"CLAUDE_CODE_OAUTH_TOKEN=sk-test-token", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	got := slices.Clone(s.Env)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("env %q, want exactly %q", s.Env, want)
	}
	for _, kv := range s.Env {
		for _, p := range []string{"AWS_", "AGENTBOX_BROKER", "GH_", "GITHUB", "APP_PARAM_", "APP_PAID_"} {
			if strings.HasPrefix(kv, p) {
				t.Errorf("env carries %q", kv)
			}
		}
	}
}

// D17: no token for unattended runs is need_unmet with the fixed words, and no
// box starts.
func TestAgentNoTokenIsNeedUnmet(t *testing.T) {
	a := newAgentRig(t)
	a.auth.err = errAuthWrap{launcher.ErrNoHeadlessToken}
	res := a.runAgent(a.as(1, ""))
	if res.Outcome.Class != ClassNeedUnmet || res.Outcome.Reason != "this project's account has no token for unattended runs" {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if len(a.box.steps) != 0 {
		t.Fatal("a box ran with no token")
	}
	row := a.stepRow("think")
	if row.State != store.StateFailed || row.Class != string(ClassNeedUnmet) {
		t.Fatalf("row %+v", row)
	}
	// A locked store is a need not met right now; any other failure to get the
	// token is a crash. Neither runs a box.
	a.auth.err = errAuthWrap{launcher.ErrStoreLocked}
	if res := a.runAgent(a.as(2, "")); res.Outcome.Class != ClassNeedUnmet || len(a.box.steps) != 0 {
		t.Fatalf("outcome %+v with a locked store", res.Outcome)
	}
	a.auth.err = errors.New("boom")
	if res := a.runAgent(a.as(3, "")); res.Outcome.Class != ClassCrash || len(a.box.steps) != 0 {
		t.Fatalf("outcome %+v with a failing token lookup", res.Outcome)
	}
}

type errAuthWrap struct{ err error }

func (e errAuthWrap) Error() string { return "launcher: " + e.err.Error() }
func (e errAuthWrap) Unwrap() error { return e.err }

func TestAgentStateCopyNeverCommitted(t *testing.T) {
	a := newAgentRig(t)
	if err := os.MkdirAll(a.inst, 0o700); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(a.inst, "state.db")
	writeDB(t, host, "kept")
	before, _ := os.ReadFile(host)
	var copied []string
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		p := filepath.Join(f.Dir(), "state", "state.db")
		copied = readMarkers(t, p)
		writeDB(t, p, "agent-wrote-this")
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.1))}, nil
	}
	if res := a.runAgent(a.as(1, "")); !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if !slices.Equal(copied, []string{"kept"}) {
		t.Fatalf("the agent's read-only copy = %v", copied)
	}
	if after, _ := os.ReadFile(host); !bytes.Equal(before, after) {
		t.Fatal("an agent step changed the instance's state")
	}
	// A step that claims state: write (the manifest refuses it) is never run.
	as := a.as(2, "")
	as.Step.State = "write"
	if _, err := a.agent.Run(context.Background(), as); err == nil {
		t.Fatal("an agent step with state write was run")
	}
	if after, _ := os.ReadFile(host); !bytes.Equal(before, after) {
		t.Fatal("state changed")
	}
	// state: none gets no copy at all.
	as = a.as(3, "")
	as.Step.State = "none"
	var hasState bool
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		_, err := os.Lstat(filepath.Join(f.Dir(), "state"))
		hasState = err == nil
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.1))}, nil
	}
	a.runAgent(as)
	if hasState {
		t.Fatal("a state: none agent step got a state folder")
	}
	if _, ok := a.kept("think", "in-state.db"); ok {
		t.Fatal("a state: none step kept an in-state.db")
	}
}

func TestAgentSessionIDPersisted(t *testing.T) {
	a := newAgentRig(t)
	var sid string
	var during store.Step
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		sid = sessionOf(s)
		during = a.stepRow("think") // the id is on the row before the box runs
		return stepbox.Result{Stdout: []byte(stream(sid, goodOutput, 0.42))}, nil
	}
	res := a.runAgent(a.as(1, ""))
	if res.SessionID != sid || during.AgentSessionID != sid || during.State != store.StateRunning {
		t.Fatalf("result %q, row while running %+v, want %q", res.SessionID, during, sid)
	}
	row := a.stepRow("think")
	if row.AgentSessionID != sid || row.State != store.StateSucceeded || row.CostUSD != 0.42 || res.CostUSD != 0.42 {
		t.Fatalf("row %+v", row)
	}
	// A crashed attempt keeps its session id too.
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		sid = sessionOf(s)
		return stepbox.Result{ExitCode: 1}, nil
	}
	a.runAgent(a.as(2, ""))
	if row := a.stepRow("think"); row.AgentSessionID != sid || row.Attempt != 2 || row.State != store.StateFailed {
		t.Fatalf("crashed row %+v, want session %q", row, sid)
	}
}

func TestAgentStreamSaved(t *testing.T) {
	a := newAgentRig(t)
	var out string
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		out = stream(sessionOf(s), goodOutput, 0.1)
		return stepbox.Result{Stdout: []byte(out)}, nil
	}
	a.runAgent(a.as(1, ""))
	if got, ok := a.kept("think", "stream.jsonl"); !ok || got != out {
		t.Fatalf("stream.jsonl = %q (%v), want the step's stdout", got, ok)
	}

	// Capped: the saved copy never grows past the cap, and says it was cut. The
	// parser still read the live pipe to its end, so the result line counts.
	old := savedStreamCap
	savedStreamCap = 200
	t.Cleanup(func() { savedStreamCap = old })
	a2 := newAgentRig(t)
	a2.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		noise := strings.Repeat(`{"type":"assistant","message":"x"}`+"\n", 50)
		return stepbox.Result{Stdout: []byte(noise + stream(sessionOf(s), goodOutput, 0.1))}, nil
	}
	if res := a2.runAgent(a2.as(1, "")); !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	got, ok := a2.kept("think", "stream.jsonl")
	if !ok || len(got) > 200+len(streamCutMarker) || !strings.HasSuffix(got, streamCutMarker) {
		t.Fatalf("capped stream.jsonl (%d bytes) = %q", len(got), got)
	}
	if st, err := os.Lstat(filepath.Join(a2.inst, "runs", testRun, "think", "stream.jsonl")); err != nil || st.Mode() != 0o600 {
		t.Fatalf("stream.jsonl %v %v", st, err)
	}
}

// R10: what a later replay needs, as the engine had it: the host's state from
// before the step (not the box's copy), the prompt as sent, the stream, and the
// structured output the engine itself wrote to output.json.
func TestAgentInputsKeptForReplay(t *testing.T) {
	a := newAgentRig(t)
	if err := os.MkdirAll(a.inst, 0o700); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(a.inst, "state.db")
	writeDB(t, host, "before")
	before, _ := os.ReadFile(host)
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "box-changed-it")
		// The agent's own out/output.json is not the output: the engine writes it.
		a.writeOut(f, "output.json", `{"headline":"planted"}`)
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.1))}, nil
	}
	res := a.runAgent(a.as(1, "Check the totals."))
	if !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	dir := filepath.Join(a.inst, "runs", testRun, "think")
	kept, err := os.ReadFile(filepath.Join(dir, "in-state.db"))
	if err != nil || !bytes.Equal(kept, before) {
		t.Fatalf("in-state.db is not the host copy from before the step (%v)", err)
	}
	prompt, _ := fs.ReadFile(a.app.Files(), "prompts/think.md")
	if got, _ := a.kept("think", "prompt.txt"); got != string(prompt)+"\n\nCheck the totals." {
		t.Fatalf("prompt.txt = %q", got)
	}
	var o1, o2 any
	got, _ := a.kept("think", "output.json")
	json.Unmarshal([]byte(got), &o1)
	json.Unmarshal([]byte(goodOutput), &o2)
	b1, _ := json.Marshal(o1)
	b2, _ := json.Marshal(o2)
	if !bytes.Equal(b1, b2) {
		t.Fatalf("output.json = %q, want the structured output %s", got, goodOutput)
	}
	for _, n := range []string{"in-state.db", "prompt.txt", "stream.jsonl", "output.json"} {
		if st, err := os.Lstat(filepath.Join(dir, n)); err != nil || st.Mode() != 0o600 {
			t.Errorf("%s: %v %v, want a 0600 file", n, st, err)
		}
	}
}

// R10/D9: a retry moves the earlier attempt's files to a<N>/, and the final
// attempt's stay where dependants and state.Export read them. A failed attempt
// keeps no output.
func TestAgentRetryAttemptsKept(t *testing.T) {
	a := newAgentRig(t)
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), `{"headline":"first","notes":[]}`, 0.1))}, nil
	}
	a.runAgent(a.as(1, ""))
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), `{"headline":"second","notes":[]}`, 0.1))}, nil
	}
	a.runAgent(a.as(2, "try again"))
	if got, _ := a.kept("think", "output.json"); !strings.Contains(got, "second") {
		t.Fatalf("top output.json = %q, want attempt 2", got)
	}
	if got, _ := a.kept("think", "a1/output.json"); !strings.Contains(got, "first") {
		t.Fatalf("a1/output.json = %q, want attempt 1", got)
	}
	for _, n := range []string{"a1/prompt.txt", "a1/stream.jsonl", "a1/in-state.db", "prompt.txt", "stream.jsonl", "in-state.db"} {
		if _, ok := a.kept("think", n); !ok {
			t.Errorf("%s missing", n)
		}
	}
	if got, _ := a.kept("think", "prompt.txt"); !strings.HasSuffix(got, "\n\ntry again") {
		t.Errorf("top prompt.txt = %q", got)
	}

	// Attempt 3 fails on its shape: nothing of attempt 2 stays on top, and it
	// keeps no output.json for a dependant to read.
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), `{"wrong":1}`, 0.1))}, nil
	}
	res := a.runAgent(a.as(3, "again"))
	if res.Outcome.Class != ClassSchemaInvalid {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if got, ok := a.kept("think", "output.json"); ok {
		t.Fatalf("a failed attempt kept output.json %q", got)
	}
	if got, _ := a.kept("think", "a2/output.json"); !strings.Contains(got, "second") {
		t.Fatalf("a2/output.json = %q", got)
	}
	if _, ok := a.kept("think", "stream.jsonl"); !ok {
		t.Fatal("the failed attempt's stream is kept for the log")
	}
}

// The replay files and earlier attempts are the engine's, not a dependant's
// input: the checker sees only the agent step's output.json.
func TestAgentReplayFilesAreNotInputs(t *testing.T) {
	a := newAgentRig(t)
	if err := os.MkdirAll(a.inst, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDB(t, filepath.Join(a.inst, "state.db"), "s")
	a.runAgent(a.as(1, ""))
	a.runAgent(a.as(2, "again"))
	var in []string
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		in = walk(t, filepath.Join(f.Dir(), "in"))
		return stepbox.Result{}, nil
	}
	a.run("check") // inputs: [think]
	if want := []string{"think/", "think/output.json"}; !slices.Equal(in, want) {
		t.Fatalf("in/ = %v, want %v", in, want)
	}
}

// The success rule runs on what the live parser read; the folder is gone after.
func TestAgentClassifiesAndCleansUp(t *testing.T) {
	a := newAgentRig(t)
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		line := `{"type":"result","subtype":"success","is_error":false,"session_id":"x","permission_denials":[{"tool_name":"Write"}],"structured_output":` + goodOutput + `}`
		return stepbox.Result{Stdout: []byte(line + "\n")}, nil
	}
	if res := a.runAgent(a.as(1, "")); res.Outcome.Class != ClassDeniedTool {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Fail: stepbox.FailTimeout, ExitCode: -1}, nil
	}
	if res := a.runAgent(a.as(2, "")); res.Outcome.Class != ClassTimeout {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true, ExitCode: -1}, nil
	}
	if res := a.runAgent(a.as(3, "")); res.Outcome.Class != ClassCrash {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{}, stepbox.ErrNoNetwork
	}
	if res := a.runAgent(a.as(4, "")); res.Outcome.Class != ClassNeedUnmet {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if left := walk(t, filepath.Join(a.data, "boxstate", ".appsteps", testRun)); len(left) != 0 {
		t.Fatalf("step folders left: %v", left)
	}
}
