package runner

// This file runs an agent step with each: the items of a list an earlier step
// kept, one throwaway box and conversation each, one after another, under the
// step's one money and time limit. The box, network and stream part is the one
// a plain agent step uses (agentstep.go). A box gets the prompt and its item:
// no tool, no input, no state. The step keeps one output.json with an answer or
// an error for every item, no conversation, and for the items that did not
// answer their stream and error text. Its reason and its log lines name such an
// item by id and class only: the rest can quote a prompt or an answer.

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
// it (ClassBudgetHit). The other errors are the engine's classes.
const itemBudget = "budget"

// reasonStopped is what a box stopped by CuliBox says (stepbox), for a stop
// that lands between two boxes.
const reasonStopped = "CuliBox stopped the step"

// keptItemsDir holds what the items that did not answer left, as
// <id>/stream.jsonl and <id>/error.txt.
const (
	keptItemsDir  = "items"
	keptErrorName = "error.txt"
)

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
	// streamLeft is what the kept streams of the step may still take.
	streamLeft int
	res        *AgentStepResult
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
	// What a replay needs beside the list: the prompt.
	rel := filepath.Join("runs", as.RunID, as.Step.ID)
	if err := keepBytes(instDir, rel, keptPromptName, []byte(p.prompt)); err != nil {
		return fail("the step's prompt could not be kept", err)
	}
	x := &eachRun{a: a, as: as, instDir: instDir, p: p, cc: as.Containment, cache: as.Schema,
		streamLeft: savedStreamCap, res: &result}
	if x.cc == nil {
		x.cc = &ContainmentCheck{}
	}
	if x.cache == nil {
		x.cache = &SchemaCache{}
	}

	deadline := a.e.now().Add(time.Duration(as.Step.Limits.Minutes) * time.Minute)
	// output.json has a bound, so every item still to come keeps room for the
	// longest line with an error: an answer only takes what that leaves.
	errorRoom := func(id string) int { return len(`{"id":"","error":""},`) + len(id) + len(ClassSchemaInvalid) }
	rest := 0
	for _, it := range items {
		rest += errorRoom(it.ID)
	}
	used := len(`{"results":[]}`) - 1 // each line counts a comma, and the last has none
	var lines [][]byte
	answered, failed, firstFailed := 0, 0, ""
	var skipped Class // the first of budget_hit and timeout that came
	failure := func(of int) AgentStepResult {
		return fail(fmt.Sprintf("%d of %d items failed, the first was %s", failed, of, firstFailed), nil)
	}
	for i, it := range items {
		if ctx.Err() != nil {
			return stopped()
		}
		rest -= errorRoom(it.ID)
		usd := math.Round((as.Step.Limits.USD-x.spent)*1e6) / 1e6
		if i > 0 && as.MayGoOn != nil && usd >= minItemUSD && deadline.Sub(a.e.now()) >= minItemTime {
			if o, ok := as.MayGoOn(); !ok {
				return end(o)
			}
		}
		var line []byte
		var o Outcome
		// Read after the approval, which can take long to answer.
		switch left := deadline.Sub(a.e.now()); {
		case usd < minItemUSD:
			o.Class = ClassBudgetHit
		case left < minItemTime:
			o.Class = ClassTimeout
		default:
			line, o = x.ask(ctx, it, usd, left, MaxOutputJSON-used-rest-1)
			if o.OK() {
				break
			}
			switch {
			case ctx.Err() != nil:
				return stopped()
			// What stops one conversation this way stops every other too.
			case o.Class == ClassAuth || o.Class == ClassQuota:
				return end(o)
			// The box layer can also fail for a moment: once answers were paid
			// for, it costs the item it hit, not them.
			case o.Class == ClassNeedUnmet && x.ran == 0:
				return end(o)
			}
			log.Printf("apps: %s/%s item %s: %s", as.RunID, as.Step.ID, it.ID, itemError(o.Class))
		}
		switch {
		case o.OK():
			answered++
		case o.Class == ClassBudgetHit || o.Class == ClassTimeout:
			if skipped == "" {
				skipped = o.Class
			}
		default:
			failed++
			if firstFailed == "" {
				firstFailed = it.ID + " (" + itemError(o.Class) + ")"
			}
			// Certain to fail from here: what comes would be paid for and thrown away.
			if 3*failed > len(items) {
				return failure(len(items))
			}
		}
		if !o.OK() {
			var err error
			if line, err = encodeLine(eachResult{ID: it.ID, Error: itemError(o.Class)}); err != nil {
				return fail("an item's error could not be written", err)
			}
		}
		lines = append(lines, line)
		used += len(line) + 1
	}
	switch {
	case 3*failed > answered+failed:
		return failure(answered + failed)
	case answered == 0 && skipped == ClassBudgetHit:
		return end(Outcome{Class: skipped, Reason: "no item was answered: the money ran out"})
	case answered == 0:
		return end(Outcome{Class: skipped, Reason: "no item was answered: the time ran out"})
	}
	out := slices.Concat([]byte(`{"results":[`), bytes.Join(lines, []byte(",")), []byte("]}"))
	if err := keepBytes(instDir, rel, "output.json", out); err != nil {
		return fail("an output file could not be saved", err)
	}
	return end(Outcome{Class: ClassOK})
}

// itemError is a class as output.json, the reason and the log word it.
func itemError(c Class) string {
	if c == ClassBudgetHit {
		return itemBudget
	}
	return string(c)
}

// encodeLine is one result as output.json holds it: the answer as the agent
// said it, with no HTML escaping, which would grow the file.
func encodeLine(r eachResult) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b.Bytes()), nil
}

// ask runs the conversation of one item: a fresh folder, box and principal,
// all gone when it returns. It adds what it cost to x. An answer comes back as
// its line of output.json, of at most fit bytes; an item without one leaves its
// stream and error text in the run folder.
func (x *eachRun) ask(ctx context.Context, it eachItem, usd float64, left time.Duration, fit int) (line []byte, o Outcome) {
	a, as, token := x.a, x.as, x.p.token
	var c conversation
	ran := false
	defer func() {
		if !o.OK() {
			x.keepFailed(it.ID, c.res.Stdout, ran, o)
		}
	}()
	folder, remove, refused, ok := a.prepare(as, x.instDir, x.p, nil)
	if !ok {
		return nil, refused
	}
	defer remove()
	// The text can quote what an agent saw, as a checker's message can.
	prompt := x.p.prompt + "\n\n" + string(redact([]byte(it.Text), token))
	c, refused, ok = a.converse(ctx, as, folder, x.p, x.cc, newSessionID(), prompt, usd, left)
	for h, n := range c.tunnels {
		if x.res.Tunnels == nil {
			x.res.Tunnels = map[string]int{}
		}
		x.res.Tunnels[h] += n
	}
	if !ok {
		return nil, refused // no box, so no cost
	}
	ran = true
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
	if o = c.judge(x.cache, x.p.rawSchema, nil, nil, token); !o.OK() {
		return nil, o
	}
	line, err := encodeLine(eachResult{ID: it.ID, Output: c.said.StructuredOutput})
	if err != nil {
		return nil, Outcome{Class: ClassCrash, Reason: "the answer could not be written", Err: err}
	}
	if len(line) > fit {
		return nil, Outcome{Class: ClassCrash, Reason: "the answer does not fit in output.json"}
	}
	return line, o
}

// keepFailed keeps, for an item that did not answer, why (error.txt) and, when
// its box ran, what the agent printed (stream.jsonl, out of the step's one bound
// for them all). The token is taken out of both. Keeping them is best effort:
// the item has failed already.
func (x *eachRun) keepFailed(id string, stdout []byte, ran bool, o Outcome) {
	token := x.p.token
	rel := filepath.Join("runs", x.as.RunID, x.as.Step.ID, keptItemsDir, id)
	text := string(o.Class) + ": " + o.Reason
	if o.Err != nil {
		text += "\ncause: " + o.Err.Error()
	}
	err := keepBytes(x.instDir, rel, keptErrorName, []byte(clipMessage(string(redact([]byte(text), token)))))
	if ran {
		stream := redact(stdout, token)
		err = errors.Join(err, keepStream(x.instDir, rel, stream, x.streamLeft))
		x.streamLeft -= min(len(stream), x.streamLeft)
	}
	if err != nil {
		log.Printf("apps: keeping what %s/%s item %s left: %v", x.as.RunID, x.as.Step.ID, id, err)
	}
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
		// The decoder's words quote the list, so they do not go on to the log.
		return bad(nil, `is not a list like {"items":[{"id":"…","text":"…"}]}`)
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
