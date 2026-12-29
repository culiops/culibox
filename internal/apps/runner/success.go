package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// MaxOutputJSON is the largest out/output.json a code step may leave (1 MiB).
const MaxOutputJSON = 1 << 20

// maxReasonText bounds the schema-mismatch detail copied into a reason.
const maxReasonText = 300

// ErrOutputTooLarge is what an OutFiles reader returns for a file over the
// size it was asked to allow.
var ErrOutputTooLarge = errors.New("file is over the size limit")

// OutFiles is the runner's safe view of one step's out/ folder. The folder is
// untrusted (an agent step, or the macOS VM, can write it), so the real
// implementation opens through an os.Root, refuses links and non-regular
// files, and caps sizes (R11). The success rule only asks these two questions.
type OutFiles interface {
	// Has reports whether out/<name> is there as a plain file. An error is
	// "could not be sure", which the rule treats as missing.
	Has(name string) (bool, error)
	// Read returns out/<name>. A missing file returns an error wrapping
	// fs.ErrNotExist; one larger than max returns ErrOutputTooLarge.
	Read(name string, max int64) ([]byte, error)
}

// AgentResult is what one agent step reported, in provider-neutral words. A
// provider file (result_claude.go) fills the stream-derived fields; the
// process runner fills ExitCode and TimedOut.
type AgentResult struct {
	ExitCode int
	TimedOut bool // the step hit its time limit and was stopped

	HasResult bool   // the stream had a final result line
	Completed bool   // that line reports a normal finish
	IsError   bool   // that line says the run was an error
	Subtype   string // the provider's own result label, for logs and the report
	APIError  string // the provider's own error word, if it gave a string

	// Normalised from the provider's markers by the provider file, so this
	// file never learns one vendor's spellings.
	Auth  bool // not signed in, or the token was refused
	Quota bool // the account's usage limit is used up
	// QuotaByCode: the quota signal came from a status or error code, which
	// cannot tell a rate limit from a usage limit; the reason words say so.
	QuotaByCode bool
	BudgetHit   bool // the per-step spending cap stopped the run

	PermissionDenials int
	StructuredOutput  json.RawMessage
	CostUSD           float64
	// CostKnown: the stream reported CostUSD. A step with each counts an
	// estimate for a conversation that did not.
	CostKnown bool
	NumTurns  int
	SessionID string
	// Model is the model the agent says it ran with (the provider's own word),
	// "" when the stream did not say.
	Model string

	// StreamError is set when the stream itself could not be trusted: a line over
	// the cap, a read failure, a malformed result line. It always means crash.
	StreamError     string
	SkippedOversize int
}

// ClassifyAgent applies the strict success rule (12-05 §7.1) to an agent
// step. The step succeeds only when every part holds: exit 0, a final result
// that finished normally, no error flag, no permission denials, structured
// output valid against the schema, and every declared file present.
//
// The order matters. A budget stop, a sign-in problem or a usage limit is
// named even when the process exited non-zero (Claude Code exits 1 for an
// error result), so the person sees the cause and not a bare "crash".
func ClassifyAgent(res AgentResult, schemaJSON []byte, files []string, out OutFiles) Outcome {
	return classifyAgent(res, &SchemaCache{}, schemaJSON, files, out)
}

// SchemaCache holds a step's compiled output schema, so the attempts of one
// step in a run compile it once. The zero value is ready; an app's schema file
// does not change within a run, but a different schema text is compiled anew.
type SchemaCache struct {
	mu     sync.Mutex
	raw    []byte
	schema *jsonschema.Schema
	err    error
	done   bool
}

func (c *SchemaCache) get(raw []byte) (*jsonschema.Schema, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.done || !bytes.Equal(c.raw, raw) {
		c.raw, c.done = bytes.Clone(raw), true
		c.schema, c.err = compileSchema(raw)
	}
	return c.schema, c.err
}

func classifyAgent(res AgentResult, cache *SchemaCache, schemaJSON []byte, files []string, out OutFiles) Outcome {
	switch {
	case res.TimedOut:
		return Outcome{Class: ClassTimeout, Reason: "the step ran past its time limit and was stopped"}
	case res.StreamError != "":
		return Outcome{Class: ClassCrash, Reason: res.StreamError}
	case !res.HasResult:
		return Outcome{Class: ClassCrash, Reason: noResultReason}
	case res.Auth:
		return Outcome{Class: ClassAuth, Reason: "the agent account is not signed in"}
	case res.Quota && res.QuotaByCode:
		return Outcome{Class: ClassQuota, Reason: "the agent account hit a rate or usage limit"}
	case res.Quota:
		return Outcome{Class: ClassQuota, Reason: "the agent account's usage limit is used up"}
	case res.BudgetHit:
		return Outcome{Class: ClassBudgetHit, Reason: "the agent reached its spending cap for this step"}
	case res.ExitCode != 0:
		return Outcome{Class: ClassCrash, Reason: fmt.Sprintf("the agent exited with code %d", res.ExitCode)}
	case res.IsError:
		return Outcome{Class: ClassCrash, Reason: "the agent reported an error" + subtypeNote(res.Subtype)}
	case !res.Completed:
		return Outcome{Class: ClassCrash, Reason: "the agent did not finish normally" + subtypeNote(res.Subtype)}
	case res.PermissionDenials > 0:
		return Outcome{Class: ClassDeniedTool, Reason: fmt.Sprintf("the agent asked for a tool it may not use (%d denied)", res.PermissionDenials)}
	}
	if o := checkShape(res.StructuredOutput, cache, schemaJSON); !o.OK() {
		return o
	}
	if o := checkFiles(files, out); !o.OK() {
		return o
	}
	return Outcome{Class: ClassOK}
}

// compileSchema is manifest.CompileSchema (the only compile path, D6); a test
// swaps it to count compiles.
var compileSchema = manifest.CompileSchema

// checkShape validates the agent's structured output against the step's
// schema. The schema compiles through manifest.CompileSchema only (D6).
func checkShape(structured json.RawMessage, cache *SchemaCache, schemaJSON []byte) Outcome {
	schema, err := cache.get(schemaJSON)
	if err != nil {
		return Outcome{Class: ClassCrash, Reason: "the step's output schema could not be compiled"}
	}
	trimmed := bytes.TrimSpace(structured)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Outcome{Class: ClassSchemaInvalid, Reason: "the agent gave no structured output"}
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(trimmed))
	if err != nil {
		return Outcome{Class: ClassSchemaInvalid, Reason: "the agent's structured output is not valid JSON"}
	}
	if err := schema.Validate(doc); err != nil {
		return Outcome{Class: ClassSchemaInvalid, Reason: "the agent's output does not match its schema: " + clip(err.Error())}
	}
	return Outcome{Class: ClassOK}
}

// checkFiles requires each declared file to be present in out/.
func checkFiles(files []string, out OutFiles) Outcome {
	for _, name := range files {
		ok, err := out.Has(name)
		if err != nil || !ok {
			// err (a path, an OS message) stays out of the reason and travels in Err.
			return Outcome{Class: ClassMissingFile, Reason: "the step did not produce " + name, Err: err}
		}
	}
	return Outcome{Class: ClassOK}
}

// ClassifyCode applies the success rule to a code step: exit 0, every declared
// file present, and out/output.json (when the step wrote one) a JSON object of
// at most MaxOutputJSON bytes.
func ClassifyCode(exitCode int, timedOut bool, files []string, out OutFiles) Outcome {
	switch {
	case timedOut:
		return Outcome{Class: ClassTimeout, Reason: "the step ran past its time limit and was stopped"}
	case exitCode != 0:
		return Outcome{Class: ClassCrash, Reason: fmt.Sprintf("the step exited with code %d", exitCode)}
	}
	if o := checkFiles(files, out); !o.OK() {
		return o
	}
	b, err := out.Read("output.json", MaxOutputJSON)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Outcome{Class: ClassOK} // output.json is optional
	case errors.Is(err, ErrOutputTooLarge):
		return Outcome{Class: ClassCrash, Reason: "output.json is over 1 MiB"}
	case err != nil:
		return Outcome{Class: ClassCrash, Reason: "output.json could not be read safely", Err: err}
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return Outcome{Class: ClassCrash, Reason: "output.json is not valid JSON"}
	}
	if _, isObject := v.(map[string]any); !isObject {
		return Outcome{Class: ClassCrash, Reason: "output.json is not a JSON object"}
	}
	return Outcome{Class: ClassOK}
}

func subtypeNote(s string) string {
	if s == "" {
		return ""
	}
	return " (" + clip(s) + ")"
}

// clip bounds text that came from outside and keeps it to one printable line.
func clip(s string) string {
	r := []rune(s)
	if len(r) > maxReasonText {
		r = append(r[:maxReasonText], '…')
	}
	for i, c := range r {
		if c < 0x20 || c == 0x7f {
			r[i] = ' '
		}
	}
	return string(r)
}
