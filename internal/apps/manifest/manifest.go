// Package manifest defines an app's app.yaml and reads it strictly: unknown
// fields are refused, a command is an argv list (never a shell string) and the
// file has a size cap. Parse only decodes; checking the values (validate.go)
// is a separate step so a caller can tell "unreadable" from "not allowed".
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v3"
)

// MaxBytes is the largest app.yaml Parse reads (64 KiB). The check runs
// before any decode so a hostile file cannot make the parser allocate.
const MaxBytes = 64 << 10

// Manifest is one app's app.yaml.
type Manifest struct {
	App       string            `yaml:"app"`
	Version   string            `yaml:"version"` // semver x.y.z
	Summary   string            `yaml:"summary"`
	Workspace string            `yaml:"workspace"` // v1: "none" only (D11)
	Schedule  Schedule          `yaml:"schedule"`
	Params    map[string]Param  `yaml:"params"`  // at most 2 shown at enable
	State     StateSpec         `yaml:"state"`   // migrate argv (D12)
	Sources   map[string]Source `yaml:"sources"` // optional groups
	Steps     []Step            `yaml:"steps"`
	// Notify is what the person is told: "" each report, NotifyNeedsYou only
	// new findings marked needs_you. omitempty, here and on Source.GitHub: a
	// confirmed manifest is stored as JSON, and an app without the field keeps
	// the form it had.
	Notify string `yaml:"notify" json:",omitempty"`
}

// MaxListItems is the most items the list of a step with each may hold, so the
// most conversations it makes: the runner refuses more, and the summary a
// person confirms says it.
const MaxListItems = 60

// NotifyNeedsYou is the one value notify may be set to.
const NotifyNeedsYou = "needs_you"

// The values an agent step's tools may be set to. Left out ("") it has them all.
const (
	ToolsRead = "read" // only the tools that read its files
	ToolsNone = "none" // no tool at all: it answers from its prompt
)

// Schedule is when the app runs by itself.
type Schedule struct {
	Default  string `yaml:"default"`  // cron, 5 fields (D5)
	Timezone string `yaml:"timezone"` // "host" (D7)
	Missed   string `yaml:"missed"`   // catch_up_once | skip
}

// ParamSkills is the type of a setting whose value is a list of skill names
// (SkillNames). The other types are number, string and bool.
const ParamSkills = "skills"

// Param is one setting the person may change when turning the app on.
type Param struct {
	Type     string `yaml:"type"`
	Optional bool   `yaml:"optional"`
	Default  any    `yaml:"default"`
	Label    string `yaml:"label"`
}

// StateSpec names how the app upgrades its own state file. The migrate
// command must be idempotent: a crash after its state is committed but before
// the engine records the new version runs it again on the next run (D12).
type StateSpec struct {
	Migrate []string `yaml:"migrate"`
}

// Source is a group of needs a step may ask for by name.
type Source struct {
	Label   string      `yaml:"label"`
	AWS     *AWSNeed    `yaml:"aws"`
	GitHub  *GitHubNeed `yaml:"github" json:",omitempty"`
	Egress  []string    `yaml:"egress"`
	PaidAPI *PaidAPI    `yaml:"paid_api"`
	// SkillRuns: the source is records of past skill runs, which CuliBox
	// prepares for the step (in/_skill_runs/). Such a source has nothing else.
	SkillRuns *SkillRunsNeed `yaml:"skill_runs" json:",omitempty"`
}

// SkillRunsNeed names the setting that says which skills the records are of.
type SkillRunsNeed struct {
	Param string `yaml:"param"` // a param of type skills
}

// AWSNeed lists the exact AWS actions a source uses.
type AWSNeed struct {
	Actions []string `yaml:"actions"`
}

// GitHubNeed lists the GitHub permissions a source uses, each at "read". The
// repositories are not named here: they are the project's.
type GitHubNeed struct {
	Permissions map[string]string `yaml:"permissions"`
}

// GitHubHosts are the only hosts beside a GitHub token: a step that holds one
// reaches nothing else, so the token cannot be sent anywhere.
var GitHubHosts = []string{"api.github.com"}

// PaidAPI declares a paid API and the caps on it.
type PaidAPI struct {
	Name             string  `yaml:"name"`            // shown: "Cost Explorer API"
	USDPerRequest    float64 `yaml:"usd_per_request"` // D8
	PerRunRequests   int     `yaml:"per_run_requests"`
	PerMonthUSD      float64 `yaml:"per_month_usd"`
	BackfillRequests int     `yaml:"backfill_requests"`
	TypicalRequests  int     `yaml:"typical_requests"` // optional, R15: expected requests a run
}

// Step is one code or agent step of the chain.
type Step struct {
	ID           string   `yaml:"id"`
	Kind         string   `yaml:"kind"`    // code | agent
	Command      []string `yaml:"command"` // code only; an argv list, never a string
	Inputs       []string `yaml:"inputs"`
	When         string   `yaml:"when"`          // D10
	Sources      string   `yaml:"sources"`       // all | none | <name>
	State        string   `yaml:"state"`         // none | read | write
	Files        []string `yaml:"files"`         // declared files in out/
	Prompt       string   `yaml:"prompt"`        // agent only, app-relative path
	OutputSchema string   `yaml:"output_schema"` // required for agent steps
	Model        string   `yaml:"model"`
	Tools        string   `yaml:"tools" json:",omitempty"` // agent only
	// Each, agent only, is "<input step>/<declared file>": a list the step
	// answers item by item (at most MaxListItems), each in its own box and
	// conversation, under the step's one money and time limit. Such a step has
	// tools none and state none, and its boxes get no inputs: a box sees the
	// prompt and its own item only. output_schema describes one answer;
	// output.json holds an answer or an error for each item. The step fails when
	// more than a third of the items that did not end in budget or timeout
	// failed, or when no item was answered.
	Each       string `yaml:"each" json:",omitempty"`
	Limits     Limits `yaml:"limits"`
	RetryAgent *Retry `yaml:"retry_agent"` // checker step (D9)
}

// Uses reports whether the step takes this source: its hosts and its credential.
// Only a code step takes any.
func (s Step) Uses(source string) bool {
	if s.Kind != "code" || s.Sources == "" || s.Sources == "none" {
		return false
	}
	return s.Sources == "all" || s.Sources == source
}

// Limits bound one step.
type Limits struct {
	USD     float64 `yaml:"usd"`
	Minutes int     `yaml:"minutes"`
}

// Retry names the agent step a checker may send back once (D9).
type Retry struct {
	Step string `yaml:"step"`
	Max  int    `yaml:"max"`
}

// Parse reads one app.yaml. It refuses a file over MaxBytes before decoding,
// an empty file, a second YAML document, and any field the types above do not
// declare. It does not check values; see Validate.
func Parse(data []byte) (*Manifest, error) {
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("app.yaml is %d bytes, over the %d KiB limit", len(data), MaxBytes>>10)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("app.yaml is empty")
		}
		return nil, fmt.Errorf("app.yaml: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("app.yaml: %w", err)
		}
		return nil, errors.New("app.yaml must hold one document")
	}
	return &m, nil
}
