package runner

// This file runs an agent step with each: the items of a list an earlier step
// kept, one throwaway box and conversation each, one after another, under the
// step's one money and time limit. The box, network and stream part is the one
// a plain agent step uses (agentstep.go). It keeps one output.json with an
// answer or an error for every item, no conversation, and the stream of the
// items in error only.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/state"
)

// Bounds on the list, which is app data and can hold text an agent wrote.
const (
	maxListFile = 8 << 20
	maxItemText = 256 << 10
)

const (
	// minItemUSD is the least money a conversation is started with.
	minItemUSD = 0.02
	// unknownItemUSD is the least a conversation that reported no cost counts.
	unknownItemUSD = 0.05
	// minItemTime is the least time a conversation is started with; a box given
	// no time at all would get the longest one.
	minItemTime = time.Second
)

// itemBudget is an item's error when the money ran out, whether before it or in
// it. The other errors are the engine's classes.
const itemBudget = "budget"

// reasonStopped is what a box stopped by CuliBox says (stepbox), for a stop
// that lands between two boxes.
const reasonStopped = "CuliBox stopped the step"

// keptItemsDir holds the streams of the items in error, as <id>/stream.jsonl.
const keptItemsDir = "items"

var itemIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type eachItem struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// eachResult is one item's line in output.json: an answer or an error.
type eachResult struct {
	ID     string          `json:"id"`
	Output json.RawMessage `json:"output,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// eachRun is a step with each in progress.
type eachRun struct {
	a       *AgentExecutor
	as      AgentStep
	instDir string
	p       agentParts
	cc      *ContainmentCheck
	cache   *SchemaCache
	// spent is what the conversations cost, over ran of them.
	spent float64
	ran   int
	res   *AgentStepResult
}

// runEach is attempt for a step with each. It is never retried (the manifest
// refuses a retry_agent for it, and it fails with no shape class), and it has
// no session id.
func (a *AgentExecutor) runEach(ctx context.Context, as AgentStep, instDir string) (result AgentStepResult) {
	end := func(o Outcome) AgentStepResult {
		result.Outcome = o
		return result
	}
	fail := func(reason string, err error) AgentStepResult {
		return end(Outcome{Class: ClassCrash, Reason: reason, Err: err})
	}
	stopped := func() AgentStepResult { return fail(reasonStopped, ctx.Err()) }
	var token string
	defer func() { result.Outcome = redactOutcome(result.Outcome, token) }()
	p, refused, ok := a.load(as, instDir)
	token = p.token
	if !ok {
		return end(refused)
	}
	// The whole list is checked before the first box.
	items, refused, ok := readList(instDir, as)
	if !ok {
		return end(refused)
	}
	// What a replay needs, once: the prompt (the items are in the list) and the
	// state every box gets a copy of, which does not change while the step runs.
	rel := filepath.Join("runs", as.RunID, as.Step.ID)
	if as.Step.State == "read" {
		unlock := a.e.locks.lock(as.Instance.ID)
		err := keepHostState(instDir, rel)
		unlock()
		if err != nil {
			return fail("the step's copy of the state could not be made", err)
		}
	}
	if err := keepBytes(instDir, rel, keptPromptName, []byte(p.prompt)); err != nil {
		return fail("the step's prompt could not be kept", err)
	}
	x := &eachRun{a: a, as: as, instDir: instDir, p: p, cc: as.Containment, cache: as.Schema, res: &result}
	if x.cc == nil {
		x.cc = &ContainmentCheck{}
	}
	if x.cache == nil {
		x.cache = &SchemaCache{}
	}

	deadline := a.e.now().Add(time.Duration(as.Step.Limits.Minutes) * time.Minute)
	var results [][]byte
	size := len(`{"results":[]}`)
	failed, firstFailed := 0, ""
	for i, it := range items {
		if ctx.Err() != nil {
			return stopped()
		}
		line := eachResult{ID: it.ID}
		usd := math.Round((as.Step.Limits.USD-x.spent)*1e6) / 1e6
		switch left := deadline.Sub(a.e.now()); {
		case usd < minItemUSD:
			line.Error = itemBudget
		case left < minItemTime:
			line.Error = string(ClassTimeout)
		default:
			if i > 0 && as.MayGoOn != nil {
				if o, ok := as.MayGoOn(); !ok {
					return end(o)
				}
			}
			answer, o := x.ask(ctx, it, usd, left)
			switch {
			case o.OK():
				line.Output = answer
			// What stops one conversation this way stops every other too.
			case ctx.Err() != nil:
				return stopped()
			case o.Class == ClassAuth || o.Class == ClassQuota || o.Class == ClassNeedUnmet:
				return end(o)
			case o.Class == ClassBudgetHit:
				line.Error = itemBudget
			default:
				line.Error = string(o.Class)
				if o.Err != nil {
					log.Printf("apps: %s/%s item %s: %s: %v", as.RunID, as.Step.ID, it.ID, o.Class, redactedErr{err: o.Err, token: token})
				}
				if o.Class != ClassTimeout {
					failed++
					if firstFailed == "" {
						firstFailed = it.ID + ": " + o.Reason
					}
				}
			}
		}
		// As the agent said it: no HTML escaping, which would grow the file.
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(line); err != nil {
			return fail("an answer could not be written", err)
		}
		results = append(results, bytes.TrimSpace(b.Bytes()))
		if size += len(results[i]) + min(i, 1); size > MaxOutputJSON { // min: the comma
			// Said at once: every further answer would be paid for and thrown away.
			return fail("the answers together are over 1 MiB, so none are kept", nil)
		}
	}
	if 3*failed > len(items) {
		return fail(fmt.Sprintf("%d of %d items failed; the first, %s", failed, len(items), firstFailed), nil)
	}
	out := slices.Concat([]byte(`{"results":[`), bytes.Join(results, []byte(",")), []byte("]}"))
	if err := keepBytes(instDir, rel, "output.json", out); err != nil {
		return fail("an output file could not be saved", err)
	}
	return end(Outcome{Class: ClassOK})
}

// ask runs the conversation of one item: a fresh folder, box and principal,
// all gone when it returns. It adds what it cost to x, and keeps its stream when
// it did not answer.
func (x *eachRun) ask(ctx context.Context, it eachItem, usd float64, left time.Duration) (answer json.RawMessage, o Outcome) {
	a, as, token := x.a, x.as, x.p.token
	folder, remove, refused, ok := a.prepare(as, x.instDir, x.p, nil)
	if !ok {
		return nil, refused
	}
	defer remove()
	// The text can quote what an agent saw, as a checker's message can.
	prompt := x.p.prompt + "\n\n" + string(redact([]byte(it.Text), token))
	c, refused, ok := a.converse(ctx, as, folder, x.p, x.cc, newSessionID(), prompt, usd, left)
	for h, n := range c.tunnels {
		if x.res.Tunnels == nil {
			x.res.Tunnels = map[string]int{}
		}
		x.res.Tunnels[h] += n
	}
	if !ok {
		return nil, refused // no box, so no cost
	}
	if !c.res.NeverStarted {
		cost := c.said.CostUSD
		if !c.said.CostKnown {
			cost = unknownItemUSD
			if x.ran > 0 {
				cost = max(x.spent/float64(x.ran), unknownItemUSD)
			}
		}
		x.spent, x.ran = x.spent+cost, x.ran+1
		x.res.CostUSD = x.spent
	}
	if x.res.Model == "" {
		x.res.Model = c.model(token)
	}
	// No declared files (the manifest refuses them with each), so no out/.
	o = c.judge(x.cache, x.p.rawSchema, nil, nil, token)
	if o.OK() {
		return c.said.StructuredOutput, o
	}
	rel := filepath.Join("runs", as.RunID, as.Step.ID, keptItemsDir, it.ID)
	if err := keepStream(x.instDir, rel, redact(c.res.Stdout, token)); err != nil {
		log.Printf("apps: keeping the stream of %s/%s item %s: %v", as.RunID, as.Step.ID, it.ID, err)
	}
	return nil, o
}

// readList reads the list the step answers, "<input step>/<declared file>",
// from the run folder through the safe open, and checks every rule of it. The
// reasons are fixed words; an id is named only once it has the shape of one.
func readList(instDir string, as AgentStep) (items []eachItem, o Outcome, ok bool) {
	bad := func(err error, format string, args ...any) ([]eachItem, Outcome, bool) {
		return nil, Outcome{Class: ClassCrash, Reason: "the step's list " + fmt.Sprintf(format, args...), Err: err}, false
	}
	from, file, _ := strings.Cut(as.Step.Each, "/")
	// The run takes a step that was skipped, or whose answer was refused, out
	// of the inputs: whatever is in its folder is not read.
	if !slices.Contains(as.Step.Inputs, from) {
		return bad(nil, "is not there: %s left no output", from)
	}
	if err := checkOutName(file); err != nil {
		return bad(err, "could not be read")
	}
	root, err := os.OpenRoot(instDir)
	if err != nil {
		return bad(err, "could not be read")
	}
	defer root.Close()
	f, err := state.OpenPlain(root, filepath.Join("runs", as.RunID, from, file), maxListFile)
	if errors.Is(err, state.ErrTooLarge) {
		return bad(err, "is over %d MiB", maxListFile>>20)
	}
	if err != nil {
		return bad(err, "could not be read")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxListFile+1))
	switch {
	case err != nil:
		return bad(err, "could not be read")
	case len(b) > maxListFile:
		return bad(nil, "is over %d MiB", maxListFile>>20)
	case !utf8.Valid(b): // the decoder would replace what is not, silently
		return bad(nil, "is not valid UTF-8")
	}
	var doc struct {
		Items []eachItem `json:"items"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return bad(err, `is not a list like {"items":[{"id":"…","text":"…"}]}`)
	}
	if n := len(doc.Items); n < 1 || n > manifest.MaxListItems {
		return bad(nil, "holds %d items; it must hold 1 to %d", n, manifest.MaxListItems)
	}
	seen := map[string]bool{}
	for i, it := range doc.Items {
		switch {
		case !itemIDRE.MatchString(it.ID):
			return bad(nil, "has an id that is not 1-32 lowercase letters, digits or -, at item %d", i+1)
		case seen[it.ID]:
			return bad(nil, "has the id %s twice", it.ID)
		case it.Text == "":
			return bad(nil, "has no text for item %s", it.ID)
		case len(it.Text) > maxItemText:
			return bad(nil, "has a text over %d KiB for item %s", maxItemText>>10, it.ID)
		}
		seen[it.ID] = true
	}
	return doc.Items, Outcome{}, true
}
