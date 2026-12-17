package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/netip"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/robfig/cron/v3"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// NamePattern is the rule for an app name and for step and source names. It is
// the same rule as a Library entry name (internal/library/entry.go).
const NamePattern = "^[a-z0-9][a-z0-9_-]{0,62}$"

// MaxSchemaBytes is the largest output schema Validate reads.
const MaxSchemaBytes = 256 << 10

var (
	nameRE    = regexp.MustCompile(NamePattern)
	semverRE  = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	actionRE  = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9]+$`)
	hostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// modelRE is what an agent step's model may look like. It cannot start
	// with a dash, so it is never a flag after --model.
	modelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.\[\]-]{0,63}$`)
	// flagCluster is a short-flag word such as -c or -ec.
	flagCluster = regexp.MustCompile(`^-[a-z]+$`)
)

// Bounds on what the enable dialog and the Library show.
const (
	maxSummaryRunes = 300
	maxLabelRunes   = 80
)

// imagePaths maps the tools a code step may name to where the step image holds
// them. The runner starts the absolute path, never a name looked up on PATH
// (R23, #430).
var imagePaths = map[string]string{
	"python3": "/usr/bin/python3",
	"bash":    "/bin/bash",
	"duckdb":  "/usr/local/bin/duckdb",
}

// ImagePath returns the absolute image path of an allowed tool name.
func ImagePath(tool string) (string, bool) {
	p, ok := imagePaths[tool]
	return p, ok
}

// ResolveArgv returns a copy of argv with its first element replaced by the
// tool's absolute image path. It checks the tool only; Validate checks the rest.
func ResolveArgv(argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, errors.New("command is empty")
	}
	p, ok := ImagePath(argv[0])
	if !ok {
		return nil, fmt.Errorf("command[0] %q is not one of %s", argv[0], toolList())
	}
	out := append([]string(nil), argv...)
	out[0] = p
	return out, nil
}

func toolList() string {
	names := make([]string, 0, len(imagePaths))
	for n := range imagePaths {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// Validate checks every value of a parsed manifest against the app's own
// files (files is rooted at the app folder: app.yaml, scripts/, prompts/...).
// It returns every problem found, one per line, each naming the step or
// section and the field. A nil result means the app may be offered.
func Validate(m *Manifest, files fs.FS) error {
	if m == nil {
		return errors.New("app.yaml: no manifest to check")
	}
	if files == nil {
		return errors.New("app.yaml: no app files to check against")
	}
	v := &validator{m: m, files: files}
	v.header()
	v.schedule()
	v.params()
	v.migrate()
	v.sources()
	v.steps()
	return errors.Join(v.errs...)
}

type validator struct {
	m     *Manifest
	files fs.FS
	errs  []error
}

func (v *validator) add(where, field, format string, args ...any) {
	prefix := where
	if field != "" {
		if prefix != "" {
			prefix += ": "
		}
		prefix += field
	}
	v.errs = append(v.errs, fmt.Errorf("%s: %s", prefix, fmt.Sprintf(format, args...)))
}

func (v *validator) header() {
	m := v.m
	switch n := utf8.RuneCountInString(m.Summary); {
	case strings.TrimSpace(m.Summary) == "":
		v.add("app.yaml", "summary", "is required: one or two sentences about what the app does")
	case n > maxSummaryRunes:
		v.add("app.yaml", "summary", "is %d characters; at most %d are allowed", n, maxSummaryRunes)
	}
	if !nameRE.MatchString(m.App) {
		v.add("app.yaml", "app", "%q must be 1-63 characters: lowercase letters, digits, - and _, starting with a letter or digit", m.App)
	}
	if !semverRE.MatchString(m.Version) {
		v.add("app.yaml", "version", "%q must be a version like 1.2.3", m.Version)
	}
	if m.Workspace != "none" {
		if m.Workspace == "repo" {
			v.add("app.yaml", "workspace", `"repo" is not supported yet; use none`)
		} else {
			v.add("app.yaml", "workspace", "%q is not supported yet; use none", m.Workspace)
		}
	}
	if len(m.Steps) == 0 {
		v.add("app.yaml", "steps", "an app needs at least one step")
	}
}

func (v *validator) schedule() {
	s := v.m.Schedule
	f := strings.Fields(s.Default)
	switch {
	case s.Default == "":
		v.add("app.yaml", "schedule.default", "is required: a cron line with 5 fields")
	case len(f) != 5:
		// Rules out @daily style words and the TZ=/CRON_TZ= prefix that would
		// override the host time zone (D7).
		v.add("app.yaml", "schedule.default", "%q must have exactly 5 fields (minute hour day month weekday)", s.Default)
	default:
		if _, err := cron.ParseStandard(s.Default); err != nil {
			v.add("app.yaml", "schedule.default", "%q is not a valid cron line: %v", s.Default, err)
		}
	}
	if s.Missed != "catch_up_once" && s.Missed != "skip" {
		v.add("app.yaml", "schedule.missed", "%q must be catch_up_once or skip", s.Missed)
	}
	if s.Timezone != "host" {
		v.add("app.yaml", "schedule.timezone", "%q must be host", s.Timezone)
	}
}

func (v *validator) params() {
	names := make([]string, 0, len(v.m.Params))
	for n := range v.m.Params {
		names = append(names, n)
	}
	sort.Strings(names)
	var req []string
	for _, name := range names {
		p := v.m.Params[name]
		where := fmt.Sprintf("param %q", name)
		if !nameRE.MatchString(name) {
			v.add(where, "name", "must be 1-63 lowercase letters, digits, - or _, starting with a letter or digit")
		}
		switch p.Type {
		case "number", "string", "bool":
			if p.Default != nil && !defaultMatches(p.Type, p.Default) {
				v.add(where, "default", "%v does not fit type %s", p.Default, p.Type)
			}
		default:
			v.add(where, "type", "%q must be number, string or bool", p.Type)
		}
		if n := utf8.RuneCountInString(p.Label); n > maxLabelRunes {
			v.add(where, "label", "is %d characters; at most %d are allowed", n, maxLabelRunes)
		}
		if p.Default == nil && !p.Optional {
			req = append(req, name)
		}
	}
	if len(req) > 2 {
		v.add("app.yaml", "params", "%d settings have no default and are not optional (%s); at most 2 are allowed", len(req), strings.Join(req, ", "))
	}
}

// defaultMatches reports whether a decoded YAML value fits a param type.
func defaultMatches(typ string, d any) bool {
	switch typ {
	case "string":
		_, ok := d.(string)
		return ok
	case "bool":
		_, ok := d.(bool)
		return ok
	case "number":
		switch d.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			return true
		}
	}
	return false
}

func (v *validator) migrate() {
	if len(v.m.State.Migrate) > 0 {
		v.argv("app.yaml", "state.migrate", v.m.State.Migrate)
	}
}

func (v *validator) sources() {
	names := make([]string, 0, len(v.m.Sources))
	for n := range v.m.Sources {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		src := v.m.Sources[name]
		where := fmt.Sprintf("source %q", name)
		if !nameRE.MatchString(name) || name == "all" || name == "none" {
			v.add(where, "name", "must be 1-63 lowercase letters, digits, - or _, and not all or none")
		}
		if src.Label == "" {
			v.add(where, "label", "is required")
		}
		if src.AWS != nil {
			if len(src.AWS.Actions) == 0 {
				v.add(where, "aws.actions", "lists no action")
			}
			for i, a := range src.AWS.Actions {
				if !actionRE.MatchString(a) {
					v.add(where, fmt.Sprintf("aws.actions[%d]", i), "%q must be one exact action like ce:GetCostAndUsage (no *)", a)
				}
			}
		}
		for i, h := range src.Egress {
			if why := checkHost(h); why != "" {
				v.add(where, fmt.Sprintf("egress[%d]", i), "%q %s", h, why)
			}
		}
		if p := src.PaidAPI; p != nil {
			if strings.TrimSpace(p.Name) == "" {
				v.add(where, "paid_api.name", "is required")
			}
			if !positive(p.USDPerRequest) {
				v.add(where, "paid_api.usd_per_request", "%v must be above 0", p.USDPerRequest)
			}
			if p.PerRunRequests <= 0 {
				v.add(where, "paid_api.per_run_requests", "%d must be above 0", p.PerRunRequests)
			}
			if !positive(p.PerMonthUSD) {
				v.add(where, "paid_api.per_month_usd", "%v must be above 0", p.PerMonthUSD)
			}
			if p.BackfillRequests <= 0 {
				v.add(where, "paid_api.backfill_requests", "%d must be above 0", p.BackfillRequests)
			}
			if p.TypicalRequests != 0 && (p.TypicalRequests < 0 || p.TypicalRequests > p.PerRunRequests) {
				v.add(where, "paid_api.typical_requests", "%d must be above 0 and at most per_run_requests (%d), or left out", p.TypicalRequests, p.PerRunRequests)
			}
		}
	}
}

func positive(x float64) bool { return x > 0 && !math.IsInf(x, 0) }

// checkHost returns why an egress entry is refused, or "".
func checkHost(h string) string {
	const form = "must be a host name like api.example.com, or one leading *. label like *.example.com (lowercase, no port, no IP address, no path)"
	if h == "" {
		return "is empty"
	}
	base := strings.TrimPrefix(h, "*.")
	if len(h) > 253 || strings.ContainsAny(base, "*:/[]@?#% \t") {
		return form
	}
	if _, err := netip.ParseAddr(base); err == nil {
		return form
	}
	labels := strings.Split(base, ".")
	if len(labels) < 2 {
		return form
	}
	for _, l := range labels {
		if !hostLabel.MatchString(l) {
			return form
		}
	}
	// A last label with no letter is a number: an IPv4 spelling such as 127.1.
	if !strings.ContainsAny(labels[len(labels)-1], "abcdefghijklmnopqrstuvwxyz") {
		return form
	}
	return ""
}

// stepNames gives each step a stable label for messages and an index for
// order checks.
func (v *validator) steps() {
	idx := map[string]int{}
	kind := map[string]string{}
	for i, s := range v.m.Steps {
		if nameRE.MatchString(s.ID) {
			if _, dup := idx[s.ID]; !dup {
				idx[s.ID] = i
				kind[s.ID] = s.Kind
			}
		}
	}
	seen := map[string]bool{}
	for i := range v.m.Steps {
		s := &v.m.Steps[i]
		where := fmt.Sprintf("steps[%d]", i)
		if nameRE.MatchString(s.ID) {
			where = fmt.Sprintf("step %q", s.ID)
			if seen[s.ID] {
				v.add(where, "id", "%q is used twice; step ids must be unique", s.ID)
			}
			seen[s.ID] = true
		} else {
			v.add(where, "id", "%q must be 1-63 lowercase letters, digits, - or _", s.ID)
		}
		// earlier says whether name is a step before this one.
		earlier := func(name string) (ok bool, why string) {
			j, known := idx[name]
			switch {
			case !known:
				return false, "names no step of this app"
			case j >= i:
				return false, "is not an earlier step (steps run in the order they are listed)"
			}
			return true, ""
		}

		seenIn := map[string]bool{}
		for k, in := range s.Inputs {
			if ok, why := earlier(in); !ok {
				v.add(where, fmt.Sprintf("inputs[%d]", k), "%q %s", in, why)
			} else if seenIn[in] {
				v.add(where, fmt.Sprintf("inputs[%d]", k), "%q is listed twice", in)
			}
			seenIn[in] = true
		}
		if s.When != "" {
			w, err := ParseWhen(s.When)
			if err != nil {
				v.add(where, "when", "%v", err)
			} else if ok, why := earlier(w.Step); !ok {
				v.add(where, "when", "%q: %q %s", s.When, w.Step, why)
			}
		}
		for k, f := range s.Files {
			if why := checkOutName(f); why != "" {
				v.add(where, fmt.Sprintf("files[%d]", k), "%q %s", f, why)
			}
		}

		switch s.Kind {
		case "code":
			v.codeStep(where, s)
		case "agent":
			v.agentStep(where, s)
		default:
			v.add(where, "kind", "%q must be code or agent", s.Kind)
		}

		if s.RetryAgent != nil {
			if s.Kind != "code" {
				v.add(where, "retry_agent", "belongs on a code step (the checker); this step is kind %q", s.Kind)
			}
			r := s.RetryAgent
			if r.Max < 0 || r.Max > 1 {
				v.add(where, "retry_agent.max", "%d must be 0 or 1: an agent step is retried once at most", r.Max)
			}
			if ok, why := earlier(r.Step); !ok {
				v.add(where, "retry_agent.step", "%q %s", r.Step, why)
			} else if kind[r.Step] != "agent" {
				v.add(where, "retry_agent.step", "%q must be an agent step", r.Step)
			}
		}
	}
}

// escapes reports whether a relative path climbs out of its folder.
func escapes(p string) bool {
	c := path.Clean(p)
	return c == ".." || strings.HasPrefix(c, "../")
}

// checkOutName checks one declared out/ file name.
func checkOutName(f string) string {
	if f == "" {
		return "is empty"
	}
	if path.IsAbs(f) || escapes(f) || path.Clean(f) != f || strings.ContainsRune(f, '\\') {
		return "must be a clean path inside out/ (no .., no leading /)"
	}
	return ""
}

func (v *validator) codeStep(where string, s *Step) {
	if len(s.Command) == 0 {
		v.add(where, "command", "is required for a code step: a list like [python3, scripts/run.py]")
	} else {
		v.argv(where, "command", s.Command)
	}
	if s.Prompt != "" {
		v.add(where, "prompt", "is for agent steps only")
	}
	if s.OutputSchema != "" {
		v.add(where, "output_schema", "is for agent steps only")
	}
	switch s.State {
	case "none", "read", "write":
	default:
		v.add(where, "state", "%q must be none, read or write", s.State)
	}
	v.codeSources(where, s)
	if s.Model != "" {
		v.add(where, "model", "is for agent steps only")
	}
	if s.Limits.USD != 0 {
		v.add(where, "limits.usd", "%v: only an agent step has a money limit", s.Limits.USD)
	}
	if m := s.Limits.Minutes; m != 0 && (m < 1 || m > 60) {
		v.add(where, "limits.minutes", "%d must be between 1 and 60, or left out", m)
	}
}

func (v *validator) codeSources(where string, s *Step) {
	switch s.Sources {
	case "":
		v.add(where, "sources", "is required: all, none or a source name")
	case "all", "none":
	default:
		if _, ok := v.m.Sources[s.Sources]; !ok {
			v.add(where, "sources", "%q names no source of this app", s.Sources)
		}
	}
}

func (v *validator) agentStep(where string, s *Step) {
	if len(s.Command) != 0 {
		v.add(where, "command", "is for code steps only; an agent step runs its prompt")
	}
	if s.Sources != "none" {
		v.add(where, "sources", "%q must be none: an agent step gets no cloud access", s.Sources)
	}
	switch s.State {
	case "none", "read":
	default:
		v.add(where, "state", "%q must be none or read: an agent's copy of the state is never kept", s.State)
	}
	if s.Prompt == "" {
		v.add(where, "prompt", "is required for an agent step")
	} else if why := v.checkFile(s.Prompt); why != "" {
		v.add(where, "prompt", "%q %s", s.Prompt, why)
	}
	if s.OutputSchema == "" {
		v.add(where, "output_schema", "is required for an agent step")
	} else if why := v.checkSchema(s.OutputSchema); why != "" {
		v.add(where, "output_schema", "%q %s", s.OutputSchema, why)
	}
	if s.Model != "" && !modelRE.MatchString(s.Model) {
		v.add(where, "model", "%q must be 1-64 lowercase letters, digits, . - [ ], starting with a letter or digit", s.Model)
	}
	if u := s.Limits.USD; !(u > 0 && u <= 5) {
		v.add(where, "limits.usd", "%v must be above 0 and at most 5", u)
	}
	if m := s.Limits.Minutes; m < 1 || m > 60 {
		v.add(where, "limits.minutes", "%d must be between 1 and 60", m)
	}
}

// inlineCodeFlag reports whether a word, before the script file, makes the tool
// run code from the command line instead of a file: -c for bash, python3 and
// duckdb, -m for python3 (it runs a module off the image's path). A cluster
// such as -ec counts. Only phase 1's need is met: duckdb has to name a script.
func inlineCodeFlag(tool, a string) bool {
	has := func(letter string) bool {
		return a == "-"+letter || (flagCluster.MatchString(a) && strings.Contains(a, letter))
	}
	switch tool {
	case "bash", "duckdb":
		return has("c")
	case "python3":
		return has("c") || has("m") || strings.HasPrefix(a, "-c")
	}
	return false
}

// argv checks a command list: the tool, then every element that looks like a
// path. It serves a step's command and state.migrate alike (R23). Inline code
// is refused (spec 6.1, "deterministic argv, no shell string"): a reviewer
// reads scripts/, so the logic must live there.
func (v *validator) argv(where, field string, argv []string) {
	if _, ok := ImagePath(argv[0]); !ok {
		v.add(where, field+"[0]", "%q must be one of %s", argv[0], toolList())
	}
	// Flags are looked at up to the first word that is a script file.
	scriptAt := len(argv)
	for i := 1; i < len(argv); i++ {
		if a := argv[i]; strings.Contains(a, "/") || strings.HasSuffix(a, ".py") || strings.HasSuffix(a, ".sh") {
			scriptAt = i
			break
		}
	}
	for i, a := range argv {
		f := fmt.Sprintf("%s[%d]", field, i)
		if a == "" || strings.ContainsRune(a, 0) {
			v.add(where, f, "must be a non-empty word")
			continue
		}
		if i == 0 {
			continue
		}
		if i < scriptAt && inlineCodeFlag(argv[0], a) {
			v.add(where, f, "%q runs code given on the command line; name a script file of the app instead", a)
			continue
		}
		if strings.Contains(a, "/") || strings.HasSuffix(a, ".py") || strings.HasSuffix(a, ".sh") {
			if why := v.checkFile(a); why != "" {
				v.add(where, f, "%q %s", a, why)
			}
		}
	}
}

// checkFile checks one app-relative file path and returns the problem or "".
func (v *validator) checkFile(p string) string {
	switch {
	case p == "":
		return "is empty"
	case path.IsAbs(p):
		return "must be app-relative, not an absolute path"
	case escapes(p):
		return "must stay inside the app folder (no ..)"
	case path.Clean(p) != p || strings.ContainsRune(p, '\\') || !fs.ValidPath(p):
		return "must be a clean app-relative path (no ./, no .., no // and no trailing /)"
	}
	info, err := fs.Lstat(v.files, p)
	if err != nil {
		return "is not in the app folder"
	}
	if !info.Mode().IsRegular() {
		return "must be a regular file (not a folder or a link)"
	}
	return ""
}

func (v *validator) checkSchema(p string) string {
	if why := v.checkFile(p); why != "" {
		return why
	}
	f, err := v.files.Open(p)
	if err != nil {
		return "cannot be read"
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxSchemaBytes+1))
	if err != nil {
		return "cannot be read"
	}
	if len(data) > MaxSchemaBytes {
		return fmt.Sprintf("is too big (over %d KiB)", MaxSchemaBytes>>10)
	}
	if _, err := CompileSchema(data); err != nil {
		return fmt.Sprintf("is not a usable JSON Schema: %v", err)
	}
	return ""
}

// denyLoader refuses every reference to another document, so a schema cannot
// make CuliBox read a host file or fetch a URL.
type denyLoader struct{}

func (denyLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("a schema must be self-contained; it may not refer to %s", url)
}

// CompileSchema compiles an agent step's output schema (JSON Schema 2020-12).
// It reads nothing but data: $ref to another document is refused. The runner
// uses it too, to check structured output before anything relies on it (D6).
func CompileSchema(data []byte) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(denyLoader{})
	const loc = "app:///output-schema.json"
	if err := c.AddResource(loc, doc); err != nil {
		return nil, err
	}
	return c.Compile(loc)
}
