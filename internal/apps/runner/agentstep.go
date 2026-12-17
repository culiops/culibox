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
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/launcher"
)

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
)

const (
	// maxPromptBytes bounds the prompt file read from the app.
	maxPromptBytes = 256 << 10
	// maxRetryMessage bounds the checker's message appended on a retry (D9).
	maxRetryMessage = 16 << 10
	// maxSchemaArg bounds the output schema handed in argv: Linux refuses one
	// argument over 128 KiB (MAX_ARG_STRLEN), and the manifest allows 256 KiB.
	maxSchemaArg = 120 << 10
)

// savedStreamCap is how much of the agent's stdout stream.jsonl keeps (the
// step box's own kept copy is cut there too); a variable only so a test can
// lower it. The parser reads the live pipe to its end, never this copy.
var savedStreamCap = stepbox.MaxStdout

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
}

// AgentStepResult is how one agent step ended.
type AgentStepResult struct {
	Outcome Outcome
	// SessionID is the session id the engine gave the agent (also on the step
	// row as agent_session_id).
	SessionID string
	CostUSD   float64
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
			first == keptStreamName || attemptDirRE.MatchString(first) {
			return AgentStepResult{}, fmt.Errorf("runner: agent step %q declares %q, a name the engine keeps itself", as.Step.ID, f)
		}
	}
	instDir, err := apps.InstanceDir(e.dataDir, as.Instance.ID)
	if err != nil {
		return AgentStepResult{}, err
	}
	if as.Attempt < 1 {
		as.Attempt = 1
	}
	sid := newSessionID()
	row := store.Step{RunID: as.RunID, Step: as.Step.ID, Attempt: as.Attempt, State: store.StateRunning,
		AgentSessionID: sid, StartedAt: e.now()}
	if err := e.store.InsertStep(row); err != nil {
		return AgentStepResult{}, err
	}
	res := a.attempt(ctx, as, instDir, sid)
	row.State, row.Class, row.Reason = store.StateFailed, string(res.Outcome.Class), res.Outcome.Reason
	if res.Outcome.OK() {
		row.State = store.StateSucceeded
	}
	row.CostUSD, row.EndedAt = res.CostUSD, e.now()
	return res, e.store.UpdateStep(row)
}

func (a *AgentExecutor) attempt(ctx context.Context, as AgentStep, instDir, sid string) AgentStepResult {
	e := a.e
	result := AgentStepResult{SessionID: sid}
	fail := func(c Class, reason string, err error) AgentStepResult {
		result.Outcome = Outcome{Class: c, Reason: reason, Err: err}
		return result
	}
	// The earlier attempt's files go aside before anything can fail, so the
	// top of the step's run folder only ever holds this attempt's.
	if err := setAside(instDir, as); err != nil {
		return fail(ClassCrash, "the step's earlier outputs could not be put aside", err)
	}

	authEnv, err := a.auth.HeadlessAuth(as.Instance.Project)
	switch {
	case errors.Is(err, launcher.ErrNoHeadlessToken):
		return fail(ClassNeedUnmet, launcher.ErrNoHeadlessToken.Error(), err)
	case errors.Is(err, launcher.ErrNoHeadless):
		return fail(ClassNeedUnmet, launcher.ErrNoHeadless.Error(), err)
	case errors.Is(err, launcher.ErrStoreLocked), errors.Is(err, launcher.ErrStoreUnavailable):
		return fail(ClassNeedUnmet, "the credential store is locked or not available", err)
	case err != nil:
		return fail(ClassCrash, "the agent account's token could not be read", err)
	}

	prompt, err := readAppFile(as.App.Files(), as.Step.Prompt, maxPromptBytes)
	if err != nil {
		return fail(ClassCrash, "the step's prompt could not be read", err)
	}
	rawSchema, err := readAppFile(as.App.Files(), as.Step.OutputSchema, manifest.MaxSchemaBytes)
	if err != nil {
		return fail(ClassCrash, "the step's output schema could not be read", err)
	}
	var schema bytes.Buffer
	if err := json.Compact(&schema, rawSchema); err != nil {
		return fail(ClassCrash, "the step's output schema is not valid JSON", err)
	}
	if schema.Len() > maxSchemaArg {
		return fail(ClassCrash, "the step's output schema is too large to hand to the agent", nil)
	}
	text := string(prompt)
	if msg := clipMessage(as.RetryMessage); msg != "" {
		text += "\n\n" + msg
	}
	cfg, err := headlessConfig(as.Step.Model)
	if err != nil {
		return fail(ClassCrash, "the agent's settings could not be made", err)
	}

	inputs, err := e.inputs(instDir, as.RunID, as.App.Manifest, as.Step.Inputs)
	if err != nil {
		return fail(ClassCrash, "an earlier step's outputs could not be read", err)
	}
	usesState := as.Step.State == "read"
	folder, err := e.box.Prepare(stepbox.Spec{
		RunID: as.RunID, StepID: as.Step.ID, AppInstance: as.Instance.ID,
		App: as.App.Files(), Inputs: inputs, State: usesState, Agent: true,
	})
	if err != nil {
		return fail(ClassCrash, "the step's folder could not be made", err)
	}
	defer func() {
		if err := e.box.Remove(folder); err != nil {
			log.Printf("apps: removing the step folder of %s/%s: %v", as.RunID, as.Step.ID, err)
		}
	}()
	rel := filepath.Join("runs", as.RunID, as.Step.ID)
	if usesState {
		// Under one lock: the box's copy and the kept replay copy are the same
		// host state. The kept one is taken from the host, never from the box's
		// copy, which the agent can write (R10).
		unlock := e.locks.lock(as.Instance.ID)
		err := state.CopyIn(instDir, folder.Base(), folder.StateRel())
		if err == nil {
			err = keepHostState(instDir, rel)
		}
		unlock()
		if err != nil {
			return fail(ClassCrash, "the step's copy of the state could not be made", err)
		}
	}
	if err := keepBytes(instDir, rel, keptPromptName, []byte(text)); err != nil {
		return fail(ClassCrash, "the step's prompt could not be kept", err)
	}
	cfgNames := make([]string, 0, len(cfg))
	for n := range cfg {
		cfgNames = append(cfgNames, n)
	}
	sort.Strings(cfgNames)
	for _, n := range cfgNames {
		if err := folder.WriteAgentFile(n, cfg[n]); err != nil {
			return fail(ClassCrash, "the agent's settings could not be written", err)
		}
	}

	// 0 or more than the ceiling is the step box's MaxStepTime.
	timeout := time.Duration(as.Step.Limits.Minutes) * time.Minute
	var parsed AgentResult
	res, runErr := e.box.Run(ctx, folder, stepbox.Step{
		Argv:    headlessArgv(sid, schema.Bytes(), as.Step.Limits.USD, as.Step.Model),
		Env:     headlessEnv(authEnv),
		Stdin:   strings.NewReader(text),
		Live:    func(r io.Reader) { parsed = parseHeadlessStream(r) },
		Timeout: timeout,
	})
	if runErr != nil {
		if errors.Is(runErr, stepbox.ErrNoNetwork) {
			return fail(ClassNeedUnmet, "the box layer is not available", runErr)
		}
		return fail(ClassCrash, "the step could not be started", runErr)
	}
	result.CostUSD = parsed.CostUSD
	streamErr := keepStream(instDir, rel, res.Stdout)

	var out OutFiles
	var real *stepOut
	if real, err = openStepOut(folder.Base(), filepath.Dir(folder.StateRel())); err != nil {
		out = unreadableOut{err}
	} else {
		defer real.Close()
		out = real
	}
	parsed.ExitCode, parsed.TimedOut = res.ExitCode, res.Fail == stepbox.FailTimeout
	if res.Fail == stepbox.FailCrash {
		result.Outcome = Outcome{Class: ClassCrash, Reason: res.Reason, Err: res.Err}
	} else {
		result.Outcome = ClassifyAgent(parsed, rawSchema, as.Step.Files, out)
	}
	if streamErr != nil && result.Outcome.OK() {
		result.Outcome = Outcome{Class: ClassCrash, Reason: "the agent's stream could not be kept", Err: streamErr}
	}
	if !result.Outcome.OK() {
		return result // a failed attempt keeps no output.json and no declared file
	}

	// Success: the declared files through the safe reader, then the agent's
	// structured output, which the engine itself writes as output.json; the
	// box's own out/output.json is never read.
	err = nil
	if real == nil {
		err = errors.New("the step's out folder could not be opened")
	} else if err = e.keep(real, instDir, as.RunID, as.Step.ID, as.Step.Files); err == nil {
		err = keepStructured(instDir, rel, parsed.StructuredOutput)
	}
	if err != nil {
		result.Outcome = Outcome{Class: ClassCrash, Reason: "an output file could not be saved", Err: err}
		if cerr := clearNames(instDir, as.RunID, as.Step.ID, keptNames(as.Step.Files)); cerr != nil {
			log.Printf("apps: removing the kept files of %s/%s: %v", as.RunID, as.Step.ID, cerr)
		}
	}
	return result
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
		dst := filepath.Join(rel, fmt.Sprintf("a%d", as.Attempt-1))
		for _, name := range list {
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
	}
	return clearNames(instDir, as.RunID, as.Step.ID, list)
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

// keepStream keeps the agent's stdout as stream.jsonl, cut at savedStreamCap.
func keepStream(instDir, rel string, stdout []byte) error {
	if len(stdout) > savedStreamCap {
		cut := make([]byte, 0, savedStreamCap+len(streamCutMarker))
		stdout = append(append(cut, stdout[:savedStreamCap]...), streamCutMarker...)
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
