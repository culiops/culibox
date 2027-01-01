package runner

// This file runs an agent step, provider-neutral: the Claude-specific argv,
// config and env are in agent_claude.go, the stream reading in
// result_claude.go. The launch goes through the launcher's `headless`
// capability (HeadlessAuth), never an "is Claude" check.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/launcher"
)

// authFailure is how HeadlessAuth's error reads: the class of the outcome and
// the words (a person reads them as they are). A step and an Open session of
// the project say the same thing.
func authFailure(err error) (Class, string) {
	switch {
	case errors.Is(err, launcher.ErrNoHeadlessToken):
		return ClassNeedUnmet, launcher.ErrNoHeadlessToken.Error()
	case errors.Is(err, launcher.ErrNoHeadless):
		return ClassNeedUnmet, launcher.ErrNoHeadless.Error()
	case errors.Is(err, launcher.ErrStoreLocked), errors.Is(err, launcher.ErrStoreUnavailable):
		return ClassNeedUnmet, "the credential store is locked or not available"
	case errors.Is(err, account.ErrUnknown):
		return ClassNeedUnmet, "this project's account no longer exists: choose one for the project, or add it again in Accounts"
	}
	return ClassCrash, "the agent account's token could not be read"
}

// AgentAuth is the launcher's `headless` capability: the env an unattended
// step of the project signs in with, only the account's token (R7).
// *launcher.AgentLauncher is the real one.
type AgentAuth interface {
	HeadlessAuth(project string) ([]string, error)
}

var _ AgentAuth = (*launcher.AgentLauncher)(nil)

// The replay inputs an agent step keeps in runs/<run>/<step>/ next to its
// output.json (R10, spec §7.1), as the engine had them.
const (
	keptStateName  = "in-state.db"  // the host's state copy from before the step
	keptPromptName = "prompt.txt"   // the prompt as sent on stdin
	keptStreamName = "stream.jsonl" // the agent's stdout, capped
	keptConvDir    = "conv"         // the agent's conversation folder (D14, F6)
)

const (
	// maxPromptBytes bounds the prompt file read from the app.
	maxPromptBytes = 256 << 10
	// maxRetryMessage bounds the checker's message appended on a retry (D9).
	maxRetryMessage = 16 << 10
	// maxSchemaArg bounds the output schema handed in argv: Linux refuses one
	// argument over 128 KiB (MAX_ARG_STRLEN). The manifest caps the file at
	// 64 KiB; this is the backstop.
	maxSchemaArg = 120 << 10
)

// savedStreamCap is how much of the agent's stdout stream.jsonl keeps (the
// step box's own kept copy is cut there too), and with each how much all the
// kept streams of a step take together; a variable only so a test can lower it.
// The parser reads the live pipe to its end, never this copy.
var savedStreamCap = stepbox.MaxStdout

// Caps on the copy of the agent's conversation folder (conv/) into the run
// folder: entries (files and folders), one file, and all files together.
// Variables only so a test can lower them.
var (
	maxConvEntries       = 500
	maxConvFile    int64 = 16 << 20
	maxConvTotal   int64 = 32 << 20
)

// streamCutMarker ends a stream.jsonl that was cut at savedStreamCap.
const streamCutMarker = "\n[culibox: the stream was longer than the saved copy keeps; the rest was not saved]\n"

var attemptDirRE = regexp.MustCompile(`^a[0-9]+$`)

// AgentExecutor runs agent steps: one throwaway box each with the pinned
// config (R8), the prompt on stdin (R9), only the account's token, a read-only
// state copy that is never committed, the replay inputs kept (R10).
type AgentExecutor struct {
	e    *CodeExecutor
	auth AgentAuth
}

// NewAgentExecutor returns an agent step executor that shares code's step box,
// store, data root, clock and per-instance locks.
func NewAgentExecutor(code *CodeExecutor, auth AgentAuth) *AgentExecutor {
	return &AgentExecutor{e: code, auth: auth}
}

// AgentStep is one agent step to run.
type AgentStep struct {
	Instance store.Instance
	App      *catalog.App
	// RunID is the run's id, 16 lowercase hex. The caller made the run row.
	RunID string
	Step  manifest.Step
	// Attempt is 1 for the first try, 2 (and on) for a retry (D9). A retry is a
	// new session; the earlier attempt's kept files move to a<Attempt-1>/.
	Attempt int
	// RetryMessage is the checker's message (or the engine's own, for a shape
	// failure), appended to the prompt on a retry. Untrusted app text.
	RetryMessage string
	// Schema, when set, holds the step's compiled output schema across its
	// attempts (the run keeps one per step); nil compiles it for this attempt.
	Schema *SchemaCache
	// Containment is the run's one containment check (I1); nil checks for
	// this step alone.
	Containment *ContainmentCheck
	// MayGoOn, when set, is asked by a step with each before every further
	// item: such a step runs for long, and the approval it started under can end
	// meanwhile. ok false ends the step with that outcome.
	MayGoOn func() (o Outcome, ok bool)
}

// AgentStepResult is how one agent step ended.
type AgentStepResult struct {
	Outcome Outcome
	// SessionID is the session id the engine gave the agent (also on the step
	// row as agent_session_id). A step with each has none: it is many
	// conversations, and none of them can be opened.
	SessionID string
	CostUSD   float64
	// Model is the model the agent's stream says it ran with ("" if none).
	Model string
	// Tunnels is the step principal's allowed tunnels per host (D16).
	Tunnels map[string]int
	// row is the attempt's step row as recorded, for a caller that must
	// correct it (the run, when CuliBox stops at the retry decision).
	row store.Step
}

// Run runs one agent step and records it. As CodeExecutor.Run: the error is
// what the caller must treat as fatal for the run; the step failing is the
// Outcome. The step folder is removed before Run returns.
func (a *AgentExecutor) Run(ctx context.Context, as AgentStep) (AgentStepResult, error) {
	e := a.e
	if as.Step.Kind != "agent" {
		return AgentStepResult{}, fmt.Errorf("runner: step %q is %q, not an agent step", as.Step.ID, as.Step.Kind)
	}
	if !hex16.MatchString(as.RunID) || !names.MatchString(as.Step.ID) {
		return AgentStepResult{}, fmt.Errorf("runner: bad run id %q or step id %q", as.RunID, as.Step.ID)
	}
	if as.App == nil || as.App.Manifest == nil {
		return AgentStepResult{}, errors.New("runner: no app")
	}
	// An agent's copy of the state is never kept (manifest rule): anything
	// but none or read is refused, never run.
	if as.Step.State != "none" && as.Step.State != "read" {
		return AgentStepResult{}, fmt.Errorf("runner: agent step %q has state %q", as.Step.ID, as.Step.State)
	}
	for _, f := range as.Step.Files {
		first, _, _ := strings.Cut(filepath.ToSlash(f), "/")
		if f == "output.json" || first == keptStateName || first == keptPromptName ||
			first == keptStreamName || first == keptConvDir || attemptDirRE.MatchString(first) {
			return AgentStepResult{}, fmt.Errorf("runner: agent step %q declares %q, a name the engine keeps itself", as.Step.ID, f)
		}
	}
	// An item's box sees its item and nothing else.
	if as.Step.Each != "" && (as.Step.Tools != manifest.ToolsNone || as.Step.State != "none") {
		return AgentStepResult{}, fmt.Errorf("runner: agent step %q has each, so it needs tools none and state none", as.Step.ID)
	}
	instDir, err := apps.InstanceDir(e.dataDir, as.Instance.ID)
	if err != nil {
		return AgentStepResult{}, err
	}
	if as.Attempt < 1 {
		as.Attempt = 1
	}
	sid := newSessionID()
	if as.Step.Each != "" {
		sid = ""
	}
	row := store.Step{RunID: as.RunID, Step: as.Step.ID, Attempt: as.Attempt, State: store.StateRunning,
		AgentSessionID: sid, StartedAt: e.now()}
	if err := e.store.InsertStep(row); err != nil {
		return AgentStepResult{}, err
	}
	var res AgentStepResult
	if as.Step.Each != "" {
		res = a.runEach(ctx, as, instDir)
	} else {
		res = a.attempt(ctx, as, instDir, sid)
	}
	row.State, row.Class, row.Reason = store.StateFailed, string(res.Outcome.Class), res.Outcome.Reason
	if res.Outcome.OK() {
		row.State = store.StateSucceeded
	}
	row.CostUSD, row.EndedAt = res.CostUSD, e.now()
	res.row = row
	return res, e.store.UpdateStep(row)
}

func (a *AgentExecutor) attempt(ctx context.Context, as AgentStep, instDir, sid string) (result AgentStepResult) {
	e := a.e
	result = AgentStepResult{SessionID: sid}
	// The reason can quote the agent's output (a schema mismatch names its
	// keys): the token is taken out before the reason reaches the step row, the
	// run row, the UI or the log.
	var token string
	defer func() { result.Outcome = redactOutcome(result.Outcome, token) }()
	p, refused, ok := a.load(as, instDir)
	token = p.token
	if !ok {
		result.Outcome = refused
		return result
	}
	text := p.prompt
	// The checker's message is app text that may quote what the agent saw.
	if msg := clipMessage(string(redact([]byte(as.RetryMessage), token))); msg != "" {
		text += "\n\n" + msg
	}

	folder, remove, refused, ok := a.prepare(as, instDir, p, []byte(text))
	if !ok {
		result.Outcome = refused
		return result
	}
	defer remove()
	rel := filepath.Join("runs", as.RunID, as.Step.ID)

	// 0 or more than the ceiling is the step box's MaxStepTime.
	timeout := time.Duration(as.Step.Limits.Minutes) * time.Minute
	c, refused, ok := a.converse(ctx, as, folder, p, as.Containment, sid, text, as.Step.Limits.USD, timeout)
	result.Tunnels = c.tunnels
	if !ok {
		result.Outcome = refused
		return result
	}
	result.CostUSD, result.Model = c.said.CostUSD, c.model(token)
	// The token can come back in what the agent printed or wrote (m1): the kept
	// copies have the literal value taken out. Only the literal value: an
	// encoded copy gets past it (docs/SECURITY.md, Known limits).
	streamErr := keepStream(instDir, rel, redact(c.res.Stdout, token), savedStreamCap)
	convErr := keepConv(folder, instDir, rel, token)

	var out OutFiles
	real, err := openStepOut(folder.Base(), filepath.Dir(folder.StateRel()))
	if err != nil {
		out = unreadableOut{err}
	} else {
		defer real.Close()
		out = real
	}
	cache := as.Schema
	if cache == nil {
		cache = &SchemaCache{}
	}
	result.Outcome = c.judge(cache, p.rawSchema, as.Step.Files, out, token)
	if streamErr != nil && result.Outcome.OK() {
		result.Outcome = Outcome{Class: ClassCrash, Reason: "the agent's stream could not be kept", Err: streamErr}
	}
	if convErr != nil {
		if result.Outcome.OK() && !errors.Is(convErr, errConvCap) {
			result.Outcome = Outcome{Class: ClassCrash, Reason: "the agent's conversation could not be kept safely", Err: convErr}
		} else {
			log.Printf("apps: keeping the conversation of %s/%s: %v", as.RunID, as.Step.ID, redactedErr{err: convErr, token: token})
		}
	}
	if !result.Outcome.OK() {
		return result // a failed attempt keeps no output.json and no declared file
	}

	// Success: the declared files through the safe reader, then the agent's
	// structured output, which the engine itself writes as output.json; the
	// box's own out/output.json is never read.
	// Each kept declared file is scanned for the account token (m1): one that
	// holds it crashes the step, and nothing of it is kept.
	err = nil
	leak := false
	if real == nil {
		err = errors.New("the step's out folder could not be opened")
	} else if err = e.keep(real, instDir, as.RunID, as.Step.ID, as.Step.Files); err == nil {
		if leak, err = keptHoldsToken(instDir, rel, as.Step.Files, token); err == nil && !leak {
			err = keepStructured(instDir, rel, c.said.StructuredOutput)
		}
	}
	if leak || err != nil {
		result.Outcome = Outcome{Class: ClassCrash, Reason: "an output file could not be saved", Err: err}
		if leak {
			result.Outcome.Reason = "an output file holds the account token, so nothing is kept"
		}
		if cerr := clearNames(instDir, as.RunID, as.Step.ID, keptNames(as.Step.Files)); cerr != nil {
			log.Printf("apps: removing the kept files of %s/%s: %v", as.RunID, as.Step.ID, cerr)
		}
	}
	return result
}

// agentParts is what every conversation of a step is started with.
type agentParts struct {
	authEnv []string
	token   string
	prompt  string // the step's prompt file
	// schema is the output schema as argv hands it to the agent, rawSchema as
	// the answer is checked against it.
	schema, rawSchema []byte
	cfg               map[string][]byte // the pinned config files, by name
	inputs            map[string]fs.FS
}

// load readies what a step needs before its first box: the earlier attempt's
// files aside, the account's token, the prompt, the schema, the config and the
// inputs (none with each). ok false: o says why. token is set as soon as it is known, also then.
func (a *AgentExecutor) load(as AgentStep, instDir string) (p agentParts, o Outcome, ok bool) {
	fail := func(c Class, reason string, err error) (agentParts, Outcome, bool) {
		return p, Outcome{Class: c, Reason: reason, Err: err}, false
	}
	// The earlier attempt's files go aside before anything can fail, so the
	// top of the step's run folder only ever holds this attempt's.
	if err := setAside(instDir, as); err != nil {
		return fail(ClassCrash, "the step's earlier outputs could not be put aside", err)
	}

	authEnv, err := a.auth.HeadlessAuth(as.Instance.Project)
	if err != nil {
		class, reason := authFailure(err)
		return fail(class, reason, err)
	}
	p.authEnv, p.token = authEnv, tokenOf(authEnv)

	prompt, err := readAppFile(as.App.Files(), as.Step.Prompt, maxPromptBytes)
	if err != nil {
		return fail(ClassCrash, "the step's prompt could not be read", err)
	}
	p.prompt = string(prompt)
	p.rawSchema, err = readAppFile(as.App.Files(), as.Step.OutputSchema, manifest.MaxSchemaBytes)
	if err != nil {
		return fail(ClassCrash, "the step's output schema could not be read", err)
	}
	var schema bytes.Buffer
	if err := json.Compact(&schema, p.rawSchema); err != nil {
		return fail(ClassCrash, "the step's output schema is not valid JSON", err)
	}
	if schema.Len() > maxSchemaArg {
		return fail(ClassCrash, "the step's output schema is too large to hand to the agent", nil)
	}
	p.schema = schema.Bytes()
	p.cfg, err = headlessConfig(as.Step.Model, as.Step.Tools)
	if err != nil {
		return fail(ClassCrash, "the agent's settings could not be made", err)
	}
	if as.Step.Each == "" { // with each, a box gets its item and no inputs
		p.inputs, err = a.e.inputs(instDir, as.RunID, as.App.Manifest, as.Step.Inputs)
		if err != nil {
			return fail(ClassCrash, "an earlier step's outputs could not be read", err)
		}
	}
	return p, Outcome{}, true
}

// prepare makes one box's step folder: the app, the inputs, a copy of the
// state when the step reads it, and the pinned config. keepPrompt, when not
// nil, is kept for a replay, with the host's state the copy came from. remove
// takes the folder away again; on ok false nothing is left.
func (a *AgentExecutor) prepare(as AgentStep, instDir string, p agentParts, keepPrompt []byte) (folder *stepbox.Folder, remove func(), o Outcome, ok bool) {
	e := a.e
	usesState := as.Step.State == "read"
	folder, err := e.box.Prepare(stepbox.Spec{
		RunID: as.RunID, StepID: as.Step.ID, AppInstance: as.Instance.ID,
		App: as.App.Files(), Inputs: p.inputs, State: usesState, Agent: true,
	})
	if err != nil {
		return nil, nil, Outcome{Class: ClassCrash, Reason: "the step's folder could not be made", Err: err}, false
	}
	remove = func() {
		if err := e.box.Remove(folder); err != nil {
			log.Printf("apps: removing the step folder of %s/%s: %v", as.RunID, as.Step.ID, err)
		}
	}
	fail := func(reason string, err error) (*stepbox.Folder, func(), Outcome, bool) {
		remove()
		return nil, nil, Outcome{Class: ClassCrash, Reason: reason, Err: err}, false
	}
	rel := filepath.Join("runs", as.RunID, as.Step.ID)
	if usesState {
		// Under one lock: the box's copy and the kept replay copy are the same
		// host state. The kept one is taken from the host, never from the box's
		// copy, which the agent can write (R10).
		unlock := e.locks.lock(as.Instance.ID)
		err := state.CopyIn(instDir, folder.Base(), folder.StateRel())
		if err == nil && keepPrompt != nil {
			err = keepHostState(instDir, rel)
		}
		unlock()
		if err != nil {
			return fail("the step's copy of the state could not be made", err)
		}
	}
	if keepPrompt != nil {
		if err := keepBytes(instDir, rel, keptPromptName, keepPrompt); err != nil {
			return fail("the step's prompt could not be kept", err)
		}
	}
	cfgNames := make([]string, 0, len(p.cfg))
	for n := range p.cfg {
		cfgNames = append(cfgNames, n)
	}
	sort.Strings(cfgNames)
	for _, n := range cfgNames {
		if err := folder.WriteAgentFile(n, p.cfg[n]); err != nil {
			return fail("the agent's settings could not be written", err)
		}
	}
	return folder, remove, Outcome{}, true
}

// conversation is what one box of an agent step gave back.
type conversation struct {
	res     stepbox.Result
	said    AgentResult
	env     []string       // the proxy env of the box's principal
	tunnels map[string]int // that principal's, also when the box did not run
}

// converse runs one conversation in a prepared folder: the box's own network
// (openNet), the box with the prompt on stdin, the stream read as it comes,
// and the principal gone again (closeNet). ok false: the box did not run, and
// o says why.
func (a *AgentExecutor) converse(ctx context.Context, as AgentStep, folder *stepbox.Folder, p agentParts, cc *ContainmentCheck,
	sid, prompt string, usd float64, limit time.Duration) (c conversation, o Outcome, ok bool) {
	e := a.e
	// Its own principal, whose allowlist is only the agent API hosts (D15,
	// host row H1), bound to the box's name before the box runs (D2).
	sn, refused, ok := e.openNet(ctx, slices.Clone(needs.AgentHosts), limit, cc)
	if !ok {
		return c, refused, false
	}
	c.env = sn.env
	res, runErr := e.box.Run(ctx, folder, stepbox.Step{
		Network: sn.network, EgressDir: sn.dir,
		Name:    sn.name,
		Argv:    headlessArgv(sid, p.schema, usd, as.Step.Model, as.Step.Tools),
		Env:     headlessEnv(p.authEnv),
		Egress:  sn.env,
		Stdin:   strings.NewReader(prompt),
		Live:    func(r io.Reader) { c.said = parseHeadlessStream(r) },
		Timeout: limit,
		// The items of a list share the step's time.
		WaitInTimeout: as.Step.Each != "",
	})
	// The box is gone once Run returns (docker run --rm, or removed by name).
	c.res, c.tunnels = res, e.closeNet(ctx, sn)
	fail := func(class Class, reason string) (conversation, Outcome, bool) {
		return c, Outcome{Class: class, Reason: reason, Err: runErr}, false
	}
	switch {
	case runErr == nil:
		return c, Outcome{}, true
	case errors.Is(runErr, stepbox.ErrNoNetwork):
		return fail(ClassNeedUnmet, reasonNoBoxLayer)
	case errors.Is(runErr, stepbox.ErrBusy):
		return fail(ClassCrash, stepbox.ErrBusy.Error())
	case errors.Is(runErr, stepbox.ErrNoTime):
		return fail(ClassTimeout, stepbox.ErrNoTime.Error())
	}
	return fail(ClassCrash, "the step could not be started")
}

// model is the model the stream named, "" when a forged init line put the
// token there: a row records no model then, never the token.
func (c conversation) model(token string) string {
	if token != "" && strings.Contains(c.said.Model, token) {
		return ""
	}
	return c.said.Model
}

// judge is the verdict on a conversation whose box ran: the success rule, and
// no answer that holds the account token.
func (c conversation) judge(cache *SchemaCache, rawSchema []byte, files []string, out OutFiles, token string) Outcome {
	said := c.said
	said.ExitCode, said.TimedOut = c.res.ExitCode, c.res.Fail == stepbox.FailTimeout
	var o Outcome
	if c.res.Fail == stepbox.FailCrash {
		o = Outcome{Class: ClassCrash, Reason: c.res.Reason, Err: c.res.Err}
	} else {
		o = classifyAgent(said, cache, rawSchema, files, out)
		// An agent that ended with no result line says why on stderr (the CLI
		// refusing a schema exits 1 with empty stdout): the end of it, with the
		// token out, goes into that one reason. No other reason gets it.
		if o.Class == ClassCrash && o.Reason == noResultReason {
			o.Reason = withStderrTail(noResultReason, c.res, token, c.env)
		}
	}
	if o.OK() && token != "" && bytes.Contains(said.StructuredOutput, []byte(token)) {
		o = Outcome{Class: ClassCrash, Reason: "the agent's output holds the account token, so it is not kept"}
	}
	return o
}

// agentKeptNames is every file an agent step keeps on top of its run folder.
func agentKeptNames(files []string) []string {
	return append(keptNames(files), keptStateName, keptPromptName, keptStreamName)
}

// setAside makes the top of runs/<run>/<step>/ empty of this step's files: on
// a retry the earlier attempt's move to a<Attempt-1>/ (R10), and anything left
// is removed. The folder is written only by CuliBox, so a rename is safe here.
func setAside(instDir string, as AgentStep) error {
	root, err := os.OpenRoot(instDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	rel := filepath.Join("runs", as.RunID, as.Step.ID)
	list := agentKeptNames(as.Step.Files)
	for _, name := range list {
		if err := checkOutName(name); err != nil {
			return err
		}
	}
	if as.Attempt > 1 {
		if err := moveToAttempt(root, rel, as.Attempt-1, slices.Concat(list, []string{keptConvDir})); err != nil {
			return err
		}
	}
	return clearNames(instDir, as.RunID, as.Step.ID, list)
}

// moveToAttempt moves each of names that exists in rel (a step's folder under
// the instance root) into rel/a<attempt>/. Missing names are skipped; no
// folder is made for an attempt with nothing to move.
func moveToAttempt(root *os.Root, rel string, attempt int, names []string) error {
	dst := filepath.Join(rel, fmt.Sprintf("a%d", attempt))
	for _, name := range names {
		src := filepath.Join(rel, name)
		if _, err := root.Lstat(src); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		to := filepath.Join(dst, name)
		if err := root.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := root.Rename(src, to); err != nil {
			return err
		}
	}
	return nil
}

// setAsideRefused moves the output.json and declared files an agent step kept
// at the top of its folder into the folder of its last attempt (a<N>/), when
// the checks refused the answer: state.Export reads only the top of a step
// folder, so a refused report is never exported (§6.3). The files stay in the
// run folder for review (§7.1). If they cannot be moved they are removed.
func setAsideRefused(instDir string, as AgentStep) error {
	names := keptNames(as.Step.Files)
	for _, name := range names {
		if err := checkOutName(name); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(instDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	rel := filepath.Join("runs", as.RunID, as.Step.ID)
	if err := moveToAttempt(root, rel, as.Attempt, names); err != nil {
		if cerr := clearNames(instDir, as.RunID, as.Step.ID, names); cerr != nil {
			return errors.Join(err, cerr)
		}
		return err
	}
	return nil
}

// keepHostState copies the instance's state.db (empty on a first run) to
// <rel>/in-state.db. The caller holds the instance lock.
func keepHostState(instDir, rel string) error {
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(instDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(rel, 0o700); err != nil {
		return err
	}
	var src io.Reader = bytes.NewReader(nil)
	f, err := state.OpenPlain(root, state.StateFile, state.MaxStateBytes)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		defer f.Close()
		src = f
	}
	return copyKept(root, filepath.Join(rel, keptStateName), src, state.MaxStateBytes)
}

// keepBytes writes b as the new 0600 file <rel>/<name> under instDir.
func keepBytes(instDir, rel, name string, b []byte) error {
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(instDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(rel, 0o700); err != nil {
		return err
	}
	return copyKept(root, filepath.Join(rel, name), bytes.NewReader(b), int64(len(b)))
}

// keepStream keeps the agent's stdout as stream.jsonl, cut at max bytes.
func keepStream(instDir, rel string, stdout []byte, max int) error {
	if len(stdout) > max {
		cut := make([]byte, 0, max+len(streamCutMarker))
		stdout = append(append(cut, stdout[:max]...), streamCutMarker...)
	}
	return keepBytes(instDir, rel, keptStreamName, stdout)
}

// keepStructured writes the agent's structured output (already checked
// against the schema) as output.json.
func keepStructured(instDir, rel string, structured json.RawMessage) error {
	var buf bytes.Buffer
	if err := json.Compact(&buf, structured); err != nil {
		return err
	}
	if buf.Len() > MaxOutputJSON {
		return ErrOutputTooLarge
	}
	return keepBytes(instDir, rel, "output.json", buf.Bytes())
}

// readAppFile reads one app file (an app-relative path the manifest checked)
// of at most max bytes.
func readAppFile(fsys fs.FS, name string, max int64) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s: %w", name, ErrOutputTooLarge)
	}
	return b, nil
}

// clipMessage bounds a retry message and keeps it valid UTF-8.
func clipMessage(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxRetryMessage {
		s = s[:maxRetryMessage]
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return s
}

// newSessionID is a random (v4) UUID, the agent's session id.
func newSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("runner: crypto/rand: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// tokenOf is the account token's value in the headless env, "" if none.
func tokenOf(env []string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, account.TokenEnv+"="); ok {
			return v
		}
	}
	return ""
}

// redactedToken replaces the token in kept copies.
const redactedToken = "[redacted]"

// redact returns b with every literal copy of token replaced.
func redact(b []byte, token string) []byte {
	if token == "" || !bytes.Contains(b, []byte(token)) {
		return b
	}
	return bytes.ReplaceAll(b, []byte(token), []byte(redactedToken))
}

// redactOutcome takes the token out of the reason and the error's text.
func redactOutcome(o Outcome, token string) Outcome {
	if token == "" {
		return o
	}
	o.Reason = string(redact([]byte(o.Reason), token))
	if o.Err != nil && strings.Contains(o.Err.Error(), token) {
		o.Err = redactedErr{err: o.Err, token: token}
	}
	return o
}

// redactedErr is an error whose text has the token taken out; errors.Is and
// errors.As still see the cause.
type redactedErr struct {
	err   error
	token string
}

func (r redactedErr) Error() string { return string(redact([]byte(r.err.Error()), r.token)) }
func (r redactedErr) Unwrap() error { return r.err }

// convEntry is one entry of the agent's conversation folder, read into memory.
type convEntry struct {
	rel  string // below conv/, no "." part
	dir  bool
	data []byte
}

// keepConv copies the step folder's conv/ (the agent's conversation, D14) to
// <rel>/conv/ in the run folder, with the token redacted. The folder is
// box-written (and VM-writable on macOS), so it is read first, whole, through
// the checked descent: real folders only, regular files with one link opened
// O_NOFOLLOW|O_NONBLOCK, within the entry, file and total caps. A link, any
// other kind of file is an error and nothing is written. A cap hit is
// errConvCap: nothing is written either, and the caller keeps the step's class.
// A write that fails partway removes what it wrote.
func keepConv(folder *stepbox.Folder, instDir, rel, token string) error {
	convRel := filepath.Join(filepath.Dir(folder.StateRel()), keptConvDir)
	list, err := readConv(folder.Base(), convRel)
	if err != nil {
		return err
	}
	return writeConv(instDir, filepath.Join(rel, keptConvDir), list, token)
}

// errConvCap marks a conversation over a size or count cap. It is no unsafe
// entry: the step's class stays, and conv/ is not kept.
var errConvCap = errors.New("the conversation is over a cap")

func readConv(base, convRel string) ([]convEntry, error) {
	var list []convEntry
	var total int64
	var walk func(dirRel string) error
	walk = func(dirRel string) error {
		root, err := state.OpenStepRoot(base, filepath.Join(convRel, dirRel))
		if err != nil {
			return err
		}
		defer root.Close()
		d, err := root.Open(".")
		if err != nil {
			return err
		}
		ents, err := d.ReadDir(maxConvEntries - len(list) + 1)
		d.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
		for _, ent := range ents {
			if len(list) >= maxConvEntries {
				return fmt.Errorf("more than %d files and folders: %w", maxConvEntries, errConvCap)
			}
			name := ent.Name()
			child := filepath.Join(dirRel, name)
			st, err := root.Lstat(name)
			if err != nil {
				return err
			}
			switch {
			case st.Mode()&fs.ModeSymlink != 0:
				return fmt.Errorf("%s is a link: %w", child, state.ErrNotRegular)
			case st.IsDir():
				list = append(list, convEntry{rel: child, dir: true})
				if err := walk(child); err != nil {
					return err
				}
			case st.Mode().IsRegular():
				f, err := state.OpenPlain(root, name, maxConvFile)
				if errors.Is(err, state.ErrTooLarge) {
					return fmt.Errorf("%s is over %d bytes: %w", child, maxConvFile, errConvCap)
				}
				if err != nil {
					return fmt.Errorf("%s: %w", child, err)
				}
				data, err := io.ReadAll(io.LimitReader(f, maxConvFile+1))
				f.Close()
				if err != nil {
					return err
				}
				if int64(len(data)) > maxConvFile {
					return fmt.Errorf("%s is over %d bytes: %w", child, maxConvFile, errConvCap)
				}
				if total += int64(len(data)); total > maxConvTotal {
					return fmt.Errorf("the conversation is over %d bytes: %w", maxConvTotal, errConvCap)
				}
				list = append(list, convEntry{rel: child, data: data})
			default:
				return fmt.Errorf("%s is not a regular file or folder: %w", child, state.ErrNotRegular)
			}
		}
		return nil
	}
	return list, walk("")
}

// writeConv writes list under <dst> in the instance folder (a folder only
// CuliBox writes): new 0700 folders and new 0600 files. On an error it removes
// what it wrote, one entry at a time, last first.
func writeConv(instDir, dst string, list []convEntry, token string) (err error) {
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(instDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := root.Mkdir(dst, 0o700); err != nil {
		return err
	}
	made := []string{dst}
	defer func() {
		if err != nil {
			for i := len(made) - 1; i >= 0; i-- {
				if rerr := root.Remove(made[i]); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
					log.Printf("apps: removing a partial conversation copy %s: %v", made[i], rerr)
				}
			}
		}
	}()
	for _, e := range list {
		p := filepath.Join(dst, e.rel)
		if e.dir {
			if err = root.Mkdir(p, 0o700); err != nil {
				return err
			}
			made = append(made, p)
			continue
		}
		data := redact(e.data, token)
		if err = copyKept(root, p, bytes.NewReader(data), int64(len(data))); err != nil {
			return err
		}
		made = append(made, p)
	}
	return nil
}

// keptHoldsToken reports whether any of the step's kept declared files (in
// <rel> under the instance folder, which only CuliBox writes) holds the
// literal token. Each file is read once, in chunks, with an overlap of one
// token length so a copy split across two reads is still found.
func keptHoldsToken(instDir, rel string, files []string, token string) (bool, error) {
	if token == "" || len(files) == 0 {
		return false, nil
	}
	root, err := os.OpenRoot(instDir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	tok := []byte(token)
	buf := make([]byte, 64<<10+len(tok))
	for _, name := range files {
		f, err := root.OpenFile(filepath.Join(rel, name), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return false, err
		}
		keep := 0 // bytes carried over from the last read
		for {
			n, rerr := f.Read(buf[keep:])
			if bytes.Contains(buf[:keep+n], tok) {
				f.Close()
				return true, nil
			}
			if tail := len(tok) - 1; keep+n > tail {
				copy(buf, buf[keep+n-tail:keep+n])
				keep = tail
			} else {
				keep += n
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				f.Close()
				return false, rerr
			}
		}
		f.Close()
	}
	return false, nil
}
