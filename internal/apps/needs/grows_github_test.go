package needs

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/stepbox"
)

// reachApp has a step for each kind of reach: a public list, a step with no
// source at all (where a stranger's code could run), one with GitHub, one with
// AWS and one that only puts the results together.
const reachApp = `
app: reach-fixture
version: 1.0.0
summary: Looks at things.
workspace: none
schedule: {default: "17 */4 * * *", timezone: host, missed: catch_up_once}
notify: needs_you
sources:
  github:
    label: GitHub
    github:
      permissions: {contents: read, metadata: read}
    egress: [api.github.com]
  cloud:
    label: AWS
    aws:
      actions: [ce:GetTags]
    egress: [ce.us-east-1.amazonaws.com]
  lists:
    label: Public lists
    egress: [www.cisa.gov]
steps:
  - {id: feeds, kind: code, command: [python3, a.py], sources: lists, state: none}
  - {id: build, kind: code, command: [python3, b.py], inputs: [feeds], sources: none, state: none}
  - {id: collect, kind: code, command: [python3, c.py], inputs: [feeds], sources: github, state: none, limits: {minutes: 10}}
  - {id: spend, kind: code, command: [python3, d.py], sources: cloud, state: none}
  - {id: report, kind: code, command: [python3, e.py], inputs: [collect, spend], sources: none, state: none}
`

func reachStep(t *testing.T, m *manifest.Manifest, id string) *manifest.Step {
	t.Helper()
	i := slices.IndexFunc(m.Steps, func(s manifest.Step) bool { return s.ID == id })
	if i < 0 {
		t.Fatalf("no step %q", id)
	}
	return &m.Steps[i]
}

// A step holds a source's credential and hosts only when it names the source,
// and acts on what it is fed: both can grow while the sources stay the same.
func TestGrowsStepReach(t *testing.T) {
	type change = func(m *manifest.Manifest)
	step := func(id string, f func(s *manifest.Step)) change {
		return func(m *manifest.Manifest) { f(reachStep(t, m, id)) }
	}
	sources := func(id, v string) change { return step(id, func(s *manifest.Step) { s.Sources = v }) }
	inputs := func(id string, v ...string) change { return step(id, func(s *manifest.Step) { s.Inputs = v }) }
	stateOf := func(id, v string) change { return step(id, func(s *manifest.Step) { s.State = v }) }
	files := func(id string, v ...string) change { return step(id, func(s *manifest.Step) { s.Files = v }) }
	minutes := func(id string, v int) change { return step(id, func(s *manifest.Step) { s.Limits.Minutes = v }) }
	rename := func(from, to string) change {
		return func(m *manifest.Manifest) {
			reachStep(t, m, from).ID = to
			for _, s := range m.Steps {
				for i := range s.Inputs {
					if s.Inputs[i] == from {
						s.Inputs[i] = to
					}
				}
			}
		}
	}
	perms := func(p map[string]string) change {
		return func(m *manifest.Manifest) {
			s := m.Sources["github"]
			s.GitHub = &manifest.GitHubNeed{Permissions: p}
			m.Sources["github"] = s
		}
	}
	listsOnly := func(m *manifest.Manifest) {
		delete(m.Sources, "github")
		delete(m.Sources, "cloud")
		reachStep(t, m, "collect").Sources = "none"
		reachStep(t, m, "spend").Sources = "none"
	}
	both := func(a, b change) change {
		return func(m *manifest.Manifest) { a(m); b(m) }
	}

	for _, c := range []struct {
		name      string
		old, next change // applied to the fixture; next starts from old
		want      bool
	}{
		{name: "the same", want: false},

		// A GitHub need.
		{name: "GitHub on a source that had none", next: func(m *manifest.Manifest) {
			s := m.Sources["lists"]
			s.GitHub = &manifest.GitHubNeed{Permissions: map[string]string{"contents": "read"}}
			m.Sources["lists"] = s
		}, want: true},
		{name: "one more permission", next: perms(map[string]string{"contents": "read", "metadata": "read", "vulnerability_alerts": "read"}), want: true},
		{name: "one permission for another", next: perms(map[string]string{"contents": "read", "vulnerability_alerts": "read"}), want: true},
		{name: "a higher level", next: perms(map[string]string{"contents": "write", "metadata": "read"}), want: true},
		{name: "a permission dropped", next: perms(map[string]string{"contents": "read"}), want: false},

		// Which step uses which source.
		{name: "a step gets a source", next: sources("build", "lists"), want: true},
		{name: "a step gets another source", next: sources("feeds", "cloud"), want: true},
		{name: "no source to all", next: sources("build", "all"), want: true},
		{name: "one source to all", next: sources("feeds", "all"), want: true},
		{name: "all to one of them", old: sources("build", "all"), next: sources("build", "lists"), want: false},
		{name: "all to none", old: sources("build", "all"), next: sources("build", "none"), want: false},
		{name: "a source dropped by a step", next: sources("spend", "none"), want: false},
		{name: "none left out", next: sources("build", ""), want: false},
		{name: "all of one source is its name", old: listsOnly, next: sources("feeds", "all"), want: false},
		{name: "the name of the only source is all", old: both(listsOnly, sources("feeds", "all")), next: sources("feeds", "lists"), want: false},
		{name: "a new step with a source", next: func(m *manifest.Manifest) {
			m.Steps = append(m.Steps, manifest.Step{ID: "more", Kind: "code", Sources: "lists", State: "none"})
		}, want: true},
		{name: "a new step with no source", next: func(m *manifest.Manifest) {
			m.Steps = append(m.Steps, manifest.Step{ID: "more", Kind: "code", Sources: "none", State: "none", Inputs: []string{"feeds"}})
		}, want: false},
		{name: "a renamed step with a source", next: rename("feeds", "public"), want: true},
		{name: "a renamed step with a credential", next: rename("collect", "gather"), want: true},
		{name: "a renamed source", next: func(m *manifest.Manifest) {
			m.Sources["web"] = m.Sources["lists"]
			delete(m.Sources, "lists")
			reachStep(t, m, "feeds").Sources = "web"
		}, want: true},
		{name: "an agent step becomes a code step with a source",
			old:  step("build", func(s *manifest.Step) { s.Kind, s.Sources = "agent", "lists" }),
			next: step("build", func(s *manifest.Step) { s.Kind = "code" }), want: true},
		{name: "a step dropped", next: func(m *manifest.Manifest) {
			m.Steps = slices.DeleteFunc(m.Steps, func(s manifest.Step) bool { return s.ID == "build" })
		}, want: false},
		{name: "steps moved", next: func(m *manifest.Manifest) {
			m.Steps[0], m.Steps[1], m.Steps[2], m.Steps[3] = m.Steps[3], m.Steps[2], m.Steps[1], m.Steps[0]
		}, want: false},

		// What a step with a credential is fed.
		{name: "a new input to a GitHub step", next: inputs("collect", "feeds", "build"), want: true},
		{name: "a new input to an AWS step", next: inputs("spend", "build"), want: true},
		{name: "an input for another", next: inputs("collect", "build"), want: true},
		{name: "an input dropped", next: inputs("collect"), want: false},
		{name: "inputs in another order", old: inputs("collect", "feeds", "build"), next: inputs("collect", "build", "feeds"), want: false},
		{name: "a new input to a step with no credential", next: inputs("report", "collect", "spend", "build"), want: false},
		// A step between hands on what it reads.
		{name: "a new input to a step that feeds a credential step", next: inputs("feeds", "build"), want: true},
		{name: "a new input two steps before a credential step", old: both(inputs("spend", "build"), inputs("build")), next: inputs("build", "feeds"), want: true},
		{name: "a new input behind the state", old: both(stateOf("spend", "read"), both(stateOf("build", "write"), inputs("build"))), next: inputs("build", "feeds"), want: true},
		{name: "a new input of a step, taken from further back", old: inputs("spend", "build"), next: inputs("spend", "build", "feeds"), want: true},
		{name: "an input taken from the step between", old: inputs("spend", "build"), next: both(inputs("spend", "feeds"), inputs("build")), want: true},
		{name: "its own output comes back to it", old: both(stateOf("spend", "read"), both(stateOf("report", "write"), inputs("report", "collect"))), next: inputs("report", "collect", "spend"), want: false},

		{name: "one more file from a step that feeds a credential step", next: files("feeds", "more.json"), want: true},
		{name: "a file no longer handed on", old: files("feeds", "a.json", "b.json"), next: files("feeds", "b.json"), want: false},
		{name: "output.json named", next: files("feeds", "output.json"), want: false},
		{name: "a file from a step that feeds no credential step", next: files("build", "more.json"), want: false},

		// The state is a file too.
		{name: "a step with a credential starts to read the state", next: stateOf("spend", "read"), want: true},
		{name: "a step with a credential starts to write the state", next: stateOf("collect", "write"), want: true},
		{name: "a step starts to write the state a credential step reads", old: stateOf("spend", "read"), next: stateOf("build", "write"), want: true},
		{name: "a renamed writer of that state", old: both(stateOf("spend", "read"), stateOf("build", "write")), next: rename("build", "make"), want: true},
		{name: "it reads the state and now writes it", old: stateOf("spend", "read"), next: stateOf("spend", "write"), want: false},
		{name: "it stops reading the state", old: stateOf("spend", "read"), next: stateOf("spend", "none"), want: false},
		{name: "a writer of that state stops", old: both(stateOf("spend", "read"), stateOf("build", "write")), next: stateOf("build", "read"), want: false},
		{name: "state no credential step reads", next: both(stateOf("build", "write"), stateOf("report", "read")), want: false},
		// The app's own upgrade of its own state, fed by no step.
		{name: "a first migration", old: stateOf("spend", "read"), next: func(m *manifest.Manifest) {
			m.State.Migrate = []string{"python3", "migrate.py"}
		}, want: false},

		// Time. A code step with no limit may run as long as any step.
		{name: "more minutes", next: minutes("collect", 11), want: true},
		{name: "fewer minutes", next: minutes("collect", 9), want: false},
		{name: "a limit left out", next: minutes("collect", 0), want: true},
		{name: "the longest limit left out", old: minutes("collect", 60), next: minutes("collect", 0), want: false},
		{name: "a limit where there was none", next: minutes("spend", 15), want: false},

		{name: "notify and labels", next: func(m *manifest.Manifest) {
			m.Notify = ""
			for name, s := range m.Sources {
				s.Label += " too"
				m.Sources[name] = s
			}
		}, want: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			parse := func(changes ...change) *manifest.Manifest {
				m, err := manifest.Parse([]byte(reachApp))
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range changes {
					if f != nil {
						f(m)
					}
				}
				return m
			}
			// The confirmed manifest is stored as JSON and read back from it.
			b, err := json.Marshal(parse(c.old))
			if err != nil {
				t.Fatal(err)
			}
			var old manifest.Manifest
			if err := json.Unmarshal(b, &old); err != nil {
				t.Fatal(err)
			}
			if got := Grows(&old, parse(c.old, c.next)); got != c.want {
				t.Errorf("Grows = %v, want %v", got, c.want)
			}
		})
	}

	t.Run("1cost against itself", func(t *testing.T) {
		app, ok := catalog.Default().Get("1cost")
		if !ok {
			t.Fatalf("1cost is not in the catalog: %v", catalog.Default().Errors())
		}
		b, err := json.Marshal(app.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		var old manifest.Manifest
		if err := json.Unmarshal(b, &old); err != nil {
			t.Fatal(err)
		}
		if Grows(app.Manifest, app.Manifest) || Grows(&old, app.Manifest) {
			t.Error("1cost asks for more than itself")
		}
	})

	if got := longestStepMinutes * time.Minute; got != stepbox.MaxStepTime {
		t.Errorf("a step with no limit counts as %v, the box lets it run %v", got, stepbox.MaxStepTime)
	}
}
