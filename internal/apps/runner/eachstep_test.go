package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/launcher"
)

// eachRig is an agentRig whose think step answers the list collect left. Each
// item's text is "ask <id>", so the fake box knows which one it plays.
type eachRig struct {
	*agentRig
	st      manifest.Step
	boxes   []stepbox.Step
	asked   []string // item ids in the order a box ran them
	stdins  []string
	budgets []string // --max-budget-usd of each box
	// play is what the box of one item does; the default answers well for $0.10.
	play func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error)
}

func newEachRig(t *testing.T, ids ...string) *eachRig {
	t.Helper()
	a := newAgentRig(t)
	a.app.Manifest.Steps[0].Files = []string{"prompts.json"} // collect declares the list
	r := &eachRig{agentRig: a, st: a.step("think")}
	r.st.Each = "collect/prompts.json"
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return answered(s, 0.10), nil
	}
	a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		b, err := io.ReadAll(s.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		id := text[strings.LastIndex(text, "ask ")+len("ask "):]
		r.boxes, r.stdins, r.asked = append(r.boxes, s), append(r.stdins, text), append(r.asked, id)
		if i := slices.Index(s.Argv, "--max-budget-usd"); i >= 0 {
			r.budgets = append(r.budgets, s.Argv[i+1])
		}
		return r.play(id, f, s)
	}
	r.items(ids...)
	return r
}

// list writes the input step's list file as it is.
func (r *eachRig) list(content string) {
	r.earlier("collect", map[string]string{"prompts.json": content})
}

func (r *eachRig) items(ids ...string) {
	items := []map[string]string{}
	for _, id := range ids {
		items = append(items, map[string]string{"id": id, "text": "ask " + id})
	}
	b, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		r.t.Fatal(err)
	}
	r.list(string(b))
}

func (r *eachRig) step1() AgentStep {
	return AgentStep{Instance: r.instr, App: r.app, RunID: testRun, Step: r.st, Attempt: 1}
}

func (r *eachRig) go1() AgentStepResult { return r.runAgent(r.step1()) }

// results reads the step's kept output.json as "id:ok" or "id:<error class>".
func (r *eachRig) results() []string {
	r.t.Helper()
	raw, ok := r.kept("think", "output.json")
	if !ok {
		r.t.Fatal("no output.json was kept")
	}
	var doc struct {
		Results []struct {
			ID     string          `json:"id"`
			Output json.RawMessage `json:"output"`
			Error  string          `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		r.t.Fatalf("output.json: %v", err)
	}
	var out []string
	for _, res := range doc.Results {
		switch {
		case res.Error == "" && string(res.Output) == goodOutput:
			out = append(out, res.ID+":ok")
		case res.Error != "" && res.Output == nil:
			out = append(out, res.ID+":"+res.Error)
		default:
			r.t.Fatalf("result %s: output %s, error %q", res.ID, res.Output, res.Error)
		}
	}
	return out
}

func (r *eachRig) want(res AgentStepResult, results ...string) {
	r.t.Helper()
	if !res.Outcome.OK() {
		r.t.Fatalf("outcome %+v", res.Outcome)
	}
	if got := r.results(); !slices.Equal(got, results) {
		r.t.Fatalf("results %q, want %q", got, results)
	}
}

// failed checks the step failed with class and words, and kept no output.json.
func (r *eachRig) failed(res AgentStepResult, class Class, words ...string) {
	r.t.Helper()
	if res.Outcome.Class != class {
		r.t.Fatalf("class %s (%s), want %s", res.Outcome.Class, res.Outcome.Reason, class)
	}
	for _, w := range words {
		if !strings.Contains(res.Outcome.Reason, w) {
			r.t.Fatalf("reason %q does not say %q", res.Outcome.Reason, w)
		}
	}
	if b, ok := r.kept("think", "output.json"); ok {
		r.t.Fatalf("a failed step kept output.json: %s", b)
	}
	row := r.stepRow("think")
	if row.State != store.StateFailed || row.Class != string(class) || row.Reason != res.Outcome.Reason {
		r.t.Fatalf("row %s/%s (%q)", row.State, row.Class, row.Reason)
	}
}

// ended checks no box, principal or step folder is left.
func (r *eachRig) ended() {
	r.t.Helper()
	if n := r.eg.liveCount(); n != 0 {
		r.t.Fatalf("%d egress principals are still live", n)
	}
	left := walk(r.t, filepath.Join(r.data, "boxstate", ".appsteps", testRun))
	if len(left) != 0 {
		r.t.Fatalf("left in the step folders: %q", left)
	}
}

func (r *eachRig) spent(res AgentStepResult, want float64) {
	r.t.Helper()
	row := r.stepRow("think")
	if d := row.CostUSD - want; d > 1e-9 || d < -1e-9 || res.CostUSD != row.CostUSD {
		r.t.Fatalf("cost: row %v, result %v, want %v", row.CostUSD, res.CostUSD, want)
	}
}

func answered(s stepbox.Step, cost float64) stepbox.Result {
	return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, cost))}
}

// crashed ended with no result line, so it reported no cost.
func crashed() stepbox.Result {
	return stepbox.Result{ExitCode: 1, Stdout: []byte(`{"type":"system","subtype":"init"}` + "\n")}
}

func fixtureStream(t *testing.T, name string) stepbox.Result {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "stream", name))
	if err != nil {
		t.Fatal(err)
	}
	return stepbox.Result{Stdout: b}
}

func TestEachRunsEveryItemInItsOwnBox(t *testing.T) {
	r := newEachRig(t, "a", "b", "c")
	var listSeen []bool
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		// A box starts empty: nothing an earlier item wrote is there.
		if _, err := os.Stat(filepath.Join(f.Dir(), "home", "mark")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("item %s sees an earlier item's home: %v", id, err)
		}
		if err := os.WriteFile(filepath.Join(f.Dir(), "home", "mark"), []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(filepath.Join(f.Dir(), "in", "collect", "prompts.json"))
		listSeen = append(listSeen, err == nil)
		if g, ok := r.eg.boundTo(s.Name); !ok || r.eg.liveCount() != 1 || !slices.Equal(g.Hosts, []string{"api.anthropic.com"}) {
			t.Errorf("item %s: principal %+v (%v), %d live", id, g, ok, r.eg.liveCount())
		}
		return answered(s, 0.25), nil
	}
	res := r.go1()
	r.want(res, "a:ok", "b:ok", "c:ok")
	raw, _ := r.kept("think", "output.json")
	one := func(id string) string { return `{"id":"` + id + `","output":` + goodOutput + `}` }
	if want := `{"results":[` + one("a") + `,` + one("b") + `,` + one("c") + `]}`; raw != want {
		t.Fatalf("output.json %s, want %s", raw, want)
	}
	prompt, err := fs.ReadFile(r.app.Files(), "prompts/think.md")
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"a", "b", "c"} {
		if want := string(prompt) + "\n\nask " + id; r.stdins[i] != want {
			t.Errorf("stdin of %s: %q, want %q", id, r.stdins[i], want)
		}
		if strings.Contains(strings.Join(r.boxes[i].Argv, " "), "ask "+id) {
			t.Errorf("item text in argv: %q", r.boxes[i].Argv)
		}
	}
	names, sessions := map[string]bool{}, map[string]bool{}
	for _, s := range r.boxes {
		names[s.Name], sessions[sessionOf(s)] = true, true
		if !uuidRE.MatchString(sessionOf(s)) {
			t.Errorf("session %q", sessionOf(s))
		}
	}
	if len(names) != 3 || len(sessions) != 3 || len(r.eg.grantList()) != 3 {
		t.Fatalf("%d names, %d sessions, %d principals, want 3 of each", len(names), len(sessions), len(r.eg.grantList()))
	}
	if r.eg.verifyCount() != 1 {
		t.Errorf("containment checked %d times, want once for the step", r.eg.verifyCount())
	}
	if !slices.Equal(listSeen, []bool{true, true, true}) {
		t.Errorf("the step's inputs: %v", listSeen)
	}
	if res.Tunnels["api.anthropic.com"] != 3 {
		t.Errorf("tunnels %v, want one a box", res.Tunnels)
	}
	if p, ok := r.kept("think", "prompt.txt"); !ok || p != string(prompt) {
		t.Errorf("kept prompt %q", p)
	}
	if _, ok := r.kept("think", "in-state.db"); !ok {
		t.Error("the state the step read was not kept")
	}
	if left := walk(t, filepath.Join(r.inst, "runs", testRun, "think", "items")); len(left) != 0 {
		t.Errorf("streams of good items were kept: %q", left)
	}
	r.spent(res, 0.75)
	r.ended()
}

func TestEachSharesTheMoney(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d", "e")
	r.st.Limits.USD = 1.00
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return answered(s, 0.40), nil
	}
	res := r.go1()
	r.want(res, "a:ok", "b:ok", "c:ok", "d:budget", "e:budget")
	if want := []string{"1", "0.6", "0.2"}; !slices.Equal(r.budgets, want) {
		t.Fatalf("budgets %q, want %q", r.budgets, want)
	}
	r.spent(res, 1.20)
}

// Under two cents nothing more is started; with two cents it still is.
func TestEachStartsNothingUnderTwoCents(t *testing.T) {
	for cost, ran := range map[float64]int{0.98: 2, 0.981: 1} {
		r := newEachRig(t, "a", "b")
		r.st.Limits.USD = 1.00
		r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return answered(s, cost), nil
		}
		r.go1()
		if len(r.asked) != ran {
			t.Errorf("first item cost %v: %d boxes, want %d", cost, len(r.asked), ran)
		}
	}
}

func TestEachCountsUnknownCost(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d", "e", "f")
	r.st.Limits.USD = 1.00
	noCost := `{"type":"result","subtype":"success","is_error":false,"permission_denials":[],"structured_output":` + goodOutput + `}` + "\n"
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		switch id {
		case "a": // first, so there is no average yet: five cents
			return crashed(), nil
		case "b":
			return answered(s, 0.45), nil
		case "c": // a result line with no cost is the average so far: (0.05+0.45)/2
			return stepbox.Result{Stdout: []byte(noCost)}, nil
		case "d":
			return answered(s, 0.10), nil
		case "e": // a forged negative cost gives nothing back
			return answered(s, -5), nil
		}
		return crashed(), nil
	}
	res := r.go1()
	r.want(res, "a:crash", "b:ok", "c:ok", "d:ok", "e:ok", "f:budget")
	// e counts as the average of a..d, (0.05+0.45+0.25+0.10)/4 = 0.2125.
	if want := []string{"1", "0.95", "0.5", "0.25", "0.15"}; !slices.Equal(r.budgets[:5], want) {
		t.Fatalf("budgets %q, want %q first", r.budgets, want)
	}
	if len(r.asked) != 5 {
		t.Fatalf("ran %q: the money is gone after e", r.asked)
	}
}

func TestEachCountsUnknownCostAtLeastFiveCents(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d")
	r.st.Limits.USD = 1.00
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if id == "b" {
			return crashed(), nil // the average so far is 0.01: it counts as 0.05
		}
		return answered(s, 0.01), nil
	}
	res := r.go1()
	r.want(res, "a:ok", "b:crash", "c:ok", "d:ok")
	if want := []string{"1", "0.99", "0.94", "0.93"}; !slices.Equal(r.budgets, want) {
		t.Fatalf("budgets %q, want %q", r.budgets, want)
	}
	r.spent(res, 0.08)
}

func TestEachStopsWhenSignedOut(t *testing.T) {
	r := newEachRig(t, "a", "b", "c")
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if id == "b" {
			return fixtureStream(t, "no_credential.jsonl"), nil
		}
		return answered(s, 0.25), nil
	}
	res := r.go1()
	r.failed(res, ClassAuth, "the agent account is not signed in")
	if !slices.Equal(r.asked, []string{"a", "b"}) {
		t.Fatalf("ran %q, want the list to end at b", r.asked)
	}
	r.spent(res, 0.25) // b reported that it cost nothing
	if _, ok := r.kept("think", "items/b/stream.jsonl"); !ok {
		t.Error("the stream of the item that ended the step was not kept")
	}
	r.ended()
}

func TestEachStopsAtTheUsageLimit(t *testing.T) {
	r := newEachRig(t, "a", "b", "c")
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if id == "a" {
			return fixtureStream(t, "quota.jsonl"), nil
		}
		return answered(s, 0.25), nil
	}
	res := r.go1()
	r.failed(res, ClassQuota, "limit")
	if !slices.Equal(r.asked, []string{"a"}) {
		t.Fatalf("ran %q, want only a", r.asked)
	}
	r.ended()
}

func TestEachStopsWithoutAToken(t *testing.T) {
	r := newEachRig(t, "a", "b")
	r.auth.err = launcher.ErrNoHeadlessToken
	res := r.go1()
	r.failed(res, ClassNeedUnmet, launcher.ErrNoHeadlessToken.Error())
	if len(r.asked) != 0 {
		t.Fatalf("ran %q", r.asked)
	}
}

// With no box layer no item can run: the step says so once, as one
// conversation does, and does not try the rest.
func TestEachStopsWithoutTheBoxLayer(t *testing.T) {
	r := newEachRig(t, "a", "b", "c")
	r.eg.verifyErr = errors.New("the probe got out")
	res := r.go1()
	r.failed(res, ClassNeedUnmet, reasonNoBoxLayer)
	if len(r.asked) != 0 || r.eg.verifyCount() != 1 {
		t.Fatalf("ran %q, %d checks", r.asked, r.eg.verifyCount())
	}
	r.spent(res, 0)
}

func TestEachGoesOnAfterOneCrash(t *testing.T) {
	r := newEachRig(t, "a", "b", "c")
	r.st.Limits.USD = 1.00
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if id == "b" {
			return stepbox.Result{}, errors.New("docker said no") // never started: it cost nothing
		}
		return answered(s, 0.10), nil
	}
	res := r.go1()
	r.want(res, "a:ok", "b:crash", "c:ok")
	if want := []string{"1", "0.9", "0.9"}; !slices.Equal(r.budgets, want) {
		t.Fatalf("budgets %q, want %q", r.budgets, want)
	}
	r.spent(res, 0.20)
	r.ended()
}

func TestEachItemErrorClasses(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d", "e", "f", "g", "h", "i")
	r.st.Limits.USD = 5
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		switch id {
		case "b":
			return fixtureStream(t, "schema_mismatch.jsonl"), nil
		case "d":
			return fixtureStream(t, "denied_tool.jsonl"), nil
		case "f":
			return fixtureStream(t, "budget_hit.jsonl"), nil
		}
		return answered(s, 0.10), nil
	}
	res := r.go1()
	r.want(res, "a:ok", "b:schema_invalid", "c:ok", "d:denied_tool", "e:ok", "f:budget", "g:ok", "h:ok", "i:ok")
	if !slices.Equal(r.asked, []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}) {
		t.Fatalf("ran %q: a wrong shape is not retried", r.asked)
	}
	// stream.jsonl of the items in error, and of no other.
	want := []string{"b/", "b/stream.jsonl", "d/", "d/stream.jsonl", "f/", "f/stream.jsonl"}
	got := walk(t, filepath.Join(r.inst, "runs", testRun, "think", "items"))
	for i := range got {
		got[i] = filepath.ToSlash(got[i])
	}
	if len(got) != len(want) {
		t.Fatalf("kept %q, want the streams of b, d and f", got)
	}
	for _, id := range []string{"b", "d", "f"} {
		if _, ok := r.kept("think", "items/"+id+"/stream.jsonl"); !ok {
			t.Errorf("no stream of %s", id)
		}
	}
}

func TestEachFailsOverAThird(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d", "e")
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if id == "b" || id == "d" {
			return crashed(), nil
		}
		return answered(s, 0.10), nil
	}
	res := r.go1()
	r.failed(res, ClassCrash, "2 of 5", "b", noResultReason)
	if len(r.asked) != 5 {
		t.Fatalf("ran %q, want every item", r.asked)
	}
	r.spent(res, 0.10*3+0.10+0.10) // each crash counts as the average
	for _, id := range []string{"b", "d"} {
		if _, ok := r.kept("think", "items/"+id+"/stream.jsonl"); !ok {
			t.Errorf("no stream of %s", id)
		}
	}
	r.ended()
}

// Answers of the wrong shape fail the step with a class that asks for no
// retry: the list was paid for once.
func TestEachWrongShapeIsNotRetried(t *testing.T) {
	r := newEachRig(t, "a", "b")
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return fixtureStream(t, "schema_mismatch.jsonl"), nil
	}
	res := r.go1()
	r.failed(res, ClassCrash, "2 of 2", "schema")
	if isShape(res.Outcome.Class) {
		t.Fatalf("class %s would be retried", res.Outcome.Class)
	}
}

// A conversation stopped at its own cap is a budget error too, and neither
// counts towards the third.
func TestEachConversationsOverTheirCapAreNotCounted(t *testing.T) {
	r := newEachRig(t, "a", "b")
	r.st.Limits.USD = 5
	r.play = func(string, *stepbox.Folder, stepbox.Step) (stepbox.Result, error) {
		return fixtureStream(t, "budget_hit.jsonl"), nil
	}
	r.want(r.go1(), "a:budget", "b:budget")
}

func TestEachBudgetErrorsKeepTheAnswers(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d")
	r.st.Limits.USD = 1.00
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return answered(s, 0.99), nil
	}
	res := r.go1()
	r.want(res, "a:ok", "b:budget", "c:budget", "d:budget")
	r.spent(res, 0.99)
}

func (r *eachRig) clock() *time.Time {
	now := r.now
	r.exec.now = func() time.Time { return now }
	return &now
}

func TestEachTimesOut(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d")
	now := r.clock()
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		*now = now.Add(10 * time.Minute)
		return answered(s, 0.10), nil
	}
	res := r.go1() // the step's limit is 15 minutes
	r.want(res, "a:ok", "b:ok", "c:timeout", "d:timeout")
	var limits []time.Duration
	for _, s := range r.boxes {
		limits = append(limits, s.Timeout)
	}
	if want := []time.Duration{15 * time.Minute, 5 * time.Minute}; !slices.Equal(limits, want) {
		t.Fatalf("time limits %v, want %v", limits, want)
	}
	r.ended()
}

// A box stopped at the time that was left is that item's timeout, and a
// timeout does not count towards the third.
func TestEachBoxOverItsTimeIsATimeout(t *testing.T) {
	r := newEachRig(t, "a", "b")
	now := r.clock()
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		*now = now.Add(s.Timeout)
		return stepbox.Result{ExitCode: -1, Fail: stepbox.FailTimeout, Reason: "the step ran past its time limit"}, nil
	}
	res := r.go1()
	r.want(res, "a:timeout", "b:timeout")
	if len(r.asked) != 1 {
		t.Fatalf("ran %q, want only a: the time is gone", r.asked)
	}
	if _, ok := r.kept("think", "items/a/stream.jsonl"); !ok {
		t.Error("no stream of the item that ran out of time")
	}
}

func TestEachRefusesABadList(t *testing.T) {
	item := func(id, text string) string {
		b, _ := json.Marshal(map[string]string{"id": id, "text": text})
		return string(b)
	}
	list := func(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }
	many := func(n int) string {
		var items []string
		for i := range n {
			items = append(items, item(fmt.Sprintf("x%d", i), "ask"))
		}
		return list(items...)
	}
	cases := []struct{ name, content, want string }{
		{"not JSON", "nope", "not a list"},
		{"items is no list", `{"items":{}}`, "not a list"},
		{"two documents", list(item("a", "ask a")) + list(item("b", "ask b")), "not a list"},
		{"no items", `{}`, "1 to 60"},
		{"empty", `{"items":[]}`, "1 to 60"},
		{"61 items", many(61), "1 to 60"},
		{"duplicate id", list(item("a", "ask a"), item("a", "ask a")), "twice"},
		{"no id", list(`{"text":"ask"}`), "id"},
		{"upper case id", list(item("A", "ask")), "id"},
		{"id with a folder", list(item("../x", "ask")), "id"},
		{"id of 33", list(item(strings.Repeat("a", 33), "ask")), "id"},
		{"no text", list(`{"id":"a"}`), "text"},
		{"257 KiB", list(item("a", "ask"), item("b", strings.Repeat("t", 257<<10))), "256 KiB"},
		{"invalid UTF-8", list(`{"id":"a","text":"` + "\xff" + `"}`), "UTF-8"},
		{"over 8 MiB", list(item("a", "ask")) + strings.Repeat(" ", 8<<20), "8 MiB"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newEachRig(t)
			r.list(c.content)
			res := r.go1()
			r.failed(res, ClassCrash, "the step's list", c.want)
			if len(r.asked) != 0 || len(r.eg.grantList()) != 0 {
				t.Fatalf("a box started: %q", r.asked)
			}
			r.spent(res, 0)
		})
	}
	t.Run("not there", func(t *testing.T) {
		r := newEachRig(t)
		if err := os.Remove(filepath.Join(r.inst, "runs", testRun, "collect", "prompts.json")); err != nil {
			t.Fatal(err)
		}
		r.failed(r.go1(), ClassCrash, "the step's list could not be read")
	})
	// The run takes a step that left nothing out of the inputs; a file an
	// earlier answer left is not read then.
	t.Run("the input step left no output", func(t *testing.T) {
		r := newEachRig(t, "a")
		r.st.Inputs = nil
		r.failed(r.go1(), ClassCrash, "the step's list", "collect left no output")
		if len(r.asked) != 0 {
			t.Fatalf("ran %q", r.asked)
		}
	})
	t.Run("a link", func(t *testing.T) {
		r := newEachRig(t, "a")
		p := filepath.Join(r.inst, "runs", testRun, "collect", "prompts.json")
		elsewhere := filepath.Join(r.inst, "elsewhere.json")
		if err := os.Rename(p, elsewhere); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, p); err != nil {
			t.Fatal(err)
		}
		r.failed(r.go1(), ClassCrash, "the step's list could not be read")
	})
}

func TestEachTakesAListAtItsLimits(t *testing.T) {
	r := newEachRig(t)
	r.st.Limits.USD = 5
	var items []string
	for i := range 60 {
		id := fmt.Sprintf("x%d", i)
		if i == 0 {
			id = strings.Repeat("a", 32)
		}
		text := "ask " + id
		if i == 1 { // 256 KiB, and a key the engine does not know
			text = strings.Repeat("t", 256<<10-len(text)) + text
		}
		items = append(items, `{"id":"`+id+`","text":"`+text+`","note":"ignored"}`)
	}
	r.list(`{"items":[` + strings.Join(items, ",") + `],"made_by":"cast"}`)
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return answered(s, 0.01), nil
	}
	res := r.go1()
	if !res.Outcome.OK() || len(r.asked) != 60 || len(r.results()) != 60 {
		t.Fatalf("%+v, %d boxes", res.Outcome, len(r.asked))
	}
}

func TestEachOffersNoOpen(t *testing.T) {
	r := newEachRig(t, "a")
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if err := os.MkdirAll(filepath.Join(f.Dir(), "conv", "p"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.Dir(), "conv", "p", "s.jsonl"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return answered(s, 0.10), nil
	}
	res := r.go1()
	r.want(res, "a:ok")
	if row := r.stepRow("think"); row.AgentSessionID != "" || res.SessionID != "" {
		t.Fatalf("session id: row %q, result %q", row.AgentSessionID, res.SessionID)
	}
	if _, err := os.Lstat(filepath.Join(r.inst, "runs", testRun, "think", "conv")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a conversation folder was kept: %v", err)
	}
}

func TestEachLeavesNoStepFolder(t *testing.T) {
	stopped := stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true}
	t.Run("a box that fails to start", func(t *testing.T) {
		r := newEachRig(t, "a", "b")
		r.play = func(string, *stepbox.Folder, stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{}, stepbox.ErrNoNetwork
		}
		r.failed(r.go1(), ClassNeedUnmet, reasonNoBoxLayer)
		r.ended()
	})
	// CuliBox stopping ends the list at once with a plain step's class and
	// words, whether it lands inside a box or between two.
	t.Run("stopped in a box", func(t *testing.T) {
		r := newEachRig(t, "a", "b", "c")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			if id == "b" {
				cancel()
				return stopped, nil
			}
			return answered(s, 0.25), nil
		}
		res, err := r.agent.Run(ctx, r.step1())
		if err != nil {
			t.Fatal(err)
		}
		r.failed(res, ClassCrash, "CuliBox stopped the step")
		if !slices.Equal(r.asked, []string{"a", "b"}) {
			t.Fatalf("ran %q", r.asked)
		}
		// b was stopped with no result line, so it counts as the average.
		r.spent(res, 0.50)
		r.ended()
	})
	t.Run("stopped between two boxes", func(t *testing.T) {
		r := newEachRig(t, "a", "b")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			cancel()
			return answered(s, 0.25), nil
		}
		res, err := r.agent.Run(ctx, r.step1())
		if err != nil {
			t.Fatal(err)
		}
		r.failed(res, ClassCrash, "CuliBox stopped the step")
		if !slices.Equal(r.asked, []string{"a"}) {
			t.Fatalf("ran %q", r.asked)
		}
		r.ended()
	})
}

// A list can take most of an hour: the approval is asked again before each
// further item, and a refusal ends the step before that box.
func TestEachAsksBeforeEveryFurtherItem(t *testing.T) {
	r := newEachRig(t, "a", "b", "c")
	asked := 0
	as := r.step1()
	as.MayGoOn = func() (Outcome, bool) {
		asked++
		if asked == 2 {
			return Outcome{Class: ClassNeedUnmet, Reason: "the app was turned off"}, false
		}
		return Outcome{}, true
	}
	res := r.runAgent(as)
	r.failed(res, ClassNeedUnmet, "the app was turned off")
	if !slices.Equal(r.asked, []string{"a", "b"}) || asked != 2 {
		t.Fatalf("ran %q, asked %d times", r.asked, asked)
	}
	r.spent(res, 0.20)
	r.ended()
}

// The account token is in no reason, kept stream or output: an item whose
// answer holds it is that item's error.
func TestEachKeepsNoToken(t *testing.T) {
	const token = "sk-test-token"
	r := newEachRig(t, "a", "b", "c")
	r.list(`{"items":[{"id":"a","text":"ask a"},{"id":"b","text":"ask b"},{"id":"c","text":"` + token + ` ask c"}]}`)
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if id == "b" {
			out := `{"headline":"` + token + `","notes":[]}`
			return stepbox.Result{Stdout: []byte(stream(sessionOf(s), out, 0.10))}, nil
		}
		return answered(s, 0.10), nil
	}
	res := r.go1()
	r.want(res, "a:ok", "b:crash", "c:ok")
	if strings.Contains(r.stdins[2], token) {
		t.Error("the token went into a prompt")
	}
	kept, ok := r.kept("think", "items/b/stream.jsonl")
	if !ok || !strings.Contains(kept, redactedToken) {
		t.Fatalf("stream of b: %q", kept)
	}
	err := filepath.WalkDir(filepath.Join(r.inst, "runs", testRun, "think"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && strings.Contains(string(b), token) {
			t.Errorf("%s holds the token", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEachTokenInTheReasonIsRedacted(t *testing.T) {
	const token = "sk-test-token"
	r := newEachRig(t, "a")
	r.play = func(string, *stepbox.Folder, stepbox.Step) (stepbox.Result, error) {
		res := crashed()
		res.Stderr = "bad login " + token
		return res, nil
	}
	res := r.go1()
	r.failed(res, ClassCrash, "bad login", redactedToken)
	if strings.Contains(res.Outcome.Reason, token) {
		t.Fatalf("reason %q", res.Outcome.Reason)
	}
}

// anySchema loads the fixture again with a schema that takes any object, for
// answers larger than the fixture's own schema allows.
func (r *eachRig) anySchema() {
	r.t.Helper()
	dir := r.t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "fixture"), os.DirFS("../catalog/testdata/fixture")); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture", "schemas", "think.json"), []byte(`{"type":"object"}`), 0o600); err != nil {
		r.t.Fatal(err)
	}
	app, ok := catalog.New(os.DirFS(dir)).Get("fixture")
	if !ok {
		r.t.Fatal("the changed fixture did not load")
	}
	app.Manifest.Steps[0].Files = []string{"prompts.json"}
	r.app = app
}

// output.json has the same bound as a plain step's: over it there is no part
// of a list, and no more is paid for.
func TestEachOutputTooLarge(t *testing.T) {
	r := newEachRig(t, "a", "b", "c", "d")
	r.anySchema()
	big := `{"headline":"` + strings.Repeat("h", 400<<10) + `","notes":[]}`
	r.play = func(id string, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), big, 0.10))}, nil
	}
	res := r.go1()
	r.failed(res, ClassCrash, "over 1 MiB")
	if !slices.Equal(r.asked, []string{"a", "b", "c"}) {
		t.Fatalf("ran %q, want to stop at the answer that does not fit", r.asked)
	}
	r.spent(res, 0.30)
	r.ended()
}

// The whole run: the list comes from a code step, the step's cost and tunnels
// reach the run row, and turning the app off stops the list.
func TestEachInARun(t *testing.T) {
	setup := func(t *testing.T) (*runRig, *[]string) {
		r := newRunRig(t)
		for i := range r.app.Manifest.Steps {
			switch st := &r.app.Manifest.Steps[i]; st.ID {
			case "collect":
				st.Files = []string{"prompts.json"}
			case "think":
				st.Each = "collect/prompts.json"
			case "check":
				st.RetryAgent = nil
			}
		}
		r.confirm()
		collect := r.play["collect"]
		r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			r.out(f, "prompts.json", `{"items":[{"id":"a","text":"one"},{"id":"b","text":"two"},{"id":"c","text":"three"}]}`)
			return collect(f, s)
		}
		ran := &[]string{}
		r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			*ran = append(*ran, s.Name)
			return answered(s, 0.25), nil
		}
		return r, ran
	}
	t.Run("to the end", func(t *testing.T) {
		r, ran := setup(t)
		row := r.runNow()
		wantRun(t, row, store.StateSucceeded, ClassOK)
		if len(*ran) != 3 || row.CostUSD != 0.75 {
			t.Fatalf("%d boxes, cost %v", len(*ran), row.CostUSD)
		}
		if b, ok := r.kept(row.ID, "think", "output.json"); !ok || !strings.Contains(b, `"id":"c"`) {
			t.Fatalf("output.json %q", b)
		}
	})
	t.Run("turned off in the middle", func(t *testing.T) {
		r, ran := setup(t)
		think := r.play["think"]
		r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			if len(*ran) == 1 {
				if err := r.svc.Disable("demo", "fixture", "person"); err != nil {
					t.Error(err)
				}
			}
			return think(f, s)
		}
		row := r.runNow()
		if len(*ran) != 2 {
			t.Fatalf("%d boxes, want the list to stop before the third", len(*ran))
		}
		steps := r.steps(row.ID)["think"]
		if len(steps) != 1 || steps[0].State != store.StateFailed || steps[0].CostUSD != 0.50 || row.CostUSD != 0.50 {
			t.Fatalf("rows %+v, run cost %v", steps, row.CostUSD)
		}
		if row.State != store.StateFailed || steps[0].Class != row.Class || steps[0].Reason == "" {
			t.Fatalf("run %s/%s, step %s (%q)", row.State, row.Class, steps[0].Class, steps[0].Reason)
		}
	})
}
