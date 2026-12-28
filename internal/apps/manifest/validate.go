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
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/config"
	"github.com/robfig/cron/v3"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// NamePattern is the rule for an app name and for step and source names. It is
// the same rule as a Library entry name (internal/library/entry.go).
const NamePattern = "^[a-z0-9][a-z0-9_-]{0,62}$"

// MigrateStepID is the id of the engine's own migration step (D12): the step
// that runs state.migrate first in a run. Its rows and run folder use the id,
// so no app step may take it.
const MigrateStepID = "migrate"

// MaxSchemaBytes is the largest output schema Validate reads. The schema goes
// into the agent's argv, where Linux allows 128 KiB per argument, so an
// oversized one fails when the app loads (the runner keeps its own backstop).
const MaxSchemaBytes = 64 << 10

var (
	nameRE    = regexp.MustCompile(NamePattern)
	semverRE  = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	actionRE  = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9]+$`)
	hostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// modelRE is what an agent step's model may look like. It cannot start
	// with a dash, so it is never a flag after --model.
	modelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.\[\]-]{0,63}$`)
)

// ValidModel reports whether s has the shape of an agent step's model. The
// runner uses it on the model a stream names, which the agent can forge.
func ValidModel(s string) bool { return modelRE.MatchString(s) }

// MaxSkillNames is the most names a setting of type skills holds: a bound on
// input, not a rule for the person.
const MaxSkillNames = 500

var skillNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$`)

// SkillNames is the one rule for a list of skill names, as JSON or YAML decodes
// it: at most MaxSkillNames names of skills, none twice. An empty list passes:
// whether nothing picked is enough is the caller's question. The error never
// repeats what was given.
func SkillNames(v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("is not a list of skill names")
	}
	if len(list) > MaxSkillNames {
		return nil, fmt.Errorf("has %d names; at most %d are allowed", len(list), MaxSkillNames)
	}
	out := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for i, x := range list {
		s, ok := x.(string)
		if !ok || !skillNameRE.MatchString(s) {
			return nil, fmt.Errorf("item %d is not a skill name", i+1)
		}
		if seen[s] {
			return nil, fmt.Errorf("item %d names a skill that is already in the list", i+1)
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}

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
	if m.Notify != "" && m.Notify != NotifyNeedsYou {
		v.add("app.yaml", "notify", "%q must be %s, or left out", m.Notify, NotifyNeedsYou)
	}
	// The runner fails a run of such an app that leaves no report.json.
	if m.Notify == NotifyNeedsYou && !slices.ContainsFunc(m.Steps, func(s Step) bool { return slices.Contains(s.Files, "report.json") }) {
		v.add("app.yaml", "notify", "%s needs a step that lists report.json in its files: that is where the app says what needs the person", NotifyNeedsYou)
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
		} else if !oneMinute(f[0]) {
			// One minute value is exactly "at most once an hour": consecutive slots
			// then differ by at least one hour, and two or more minute values put
			// two slots inside one hour wherever the line fires.
			v.add("app.yaml", "schedule.default", "%q runs more than once an hour: the minute must be one number (0-59)", s.Default)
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
	skills := ""                 // the first param of type skills
	envOf := map[string]string{} // APP_PARAM_ spelling -> the first param that has it
	for _, name := range names {
		p := v.m.Params[name]
		where := fmt.Sprintf("param %q", name)
		// A step gets each param as APP_PARAM_<NAME>, upper case with - as _, so
		// two names that spell the same would overwrite each other.
		env := "APP_PARAM_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		if first, dup := envOf[env]; dup {
			v.add(where, "name", "becomes %s, the same as param %q: rename one", env, first)
		} else {
			envOf[env] = name
		}
		if !nameRE.MatchString(name) {
			v.add(where, "name", "must be 1-63 lowercase letters, digits, - or _, starting with a letter or digit")
		}
		switch p.Type {
		case "number", "string", "bool":
			if p.Default != nil && !defaultMatches(p.Type, p.Default) {
				v.add(where, "default", "%v does not fit type %s", p.Default, p.Type)
			}
		case ParamSkills:
			// A step reads the picked names from one file, with no name of the
			// setting they came from, so there is one such setting.
			if skills != "" {
				v.add(where, "type", "%q is already the type of param %q: an app has at most one", p.Type, skills)
			} else {
				skills = name
			}
			if p.Default != nil && !defaultMatches(p.Type, p.Default) {
				v.add(where, "default", "does not fit type skills: a list of 1 to %d skill names, none twice", MaxSkillNames)
			}
		default:
			v.add(where, "type", "%q must be number, string, bool or skills", p.Type)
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
	case ParamSkills:
		// An empty default would answer the setting with nothing picked.
		names, err := SkillNames(d)
		return err == nil && len(names) > 0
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
	skillRuns := "" // the first source with skill_runs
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
				} else if awsscope.DeniedByScope(a) {
					// The step's session policy keeps the project's fences (R1),
					// which deny it: refuse at load, not AccessDenied at run time.
					v.add(where, fmt.Sprintf("aws.actions[%d]", i), "%q is denied to every app step by CuliBox's own AWS fences (secret and data reads, kms:Decrypt, S3 object reads)", a)
				} else if !awsscope.IdentityActionAllowed(a) {
					// What it starts or grants is not bounded by the step's
					// session policy or lifetime (the broker refuses it too).
					v.add(where, fmt.Sprintf("aws.actions[%d]", i), "%q is refused for every app step: %s", a, awsscope.IdentityRule)
				} else if err := awsprobe.AppRead(a); err != nil {
					// Not a harmless read (the broker refuses it too).
					v.add(where, fmt.Sprintf("aws.actions[%d]", i), "%v", err)
				}
			}
		}
		if src.GitHub != nil {
			v.githubSource(where, src)
		}
		if src.SkillRuns != nil {
			// A step gets the records in one folder, so there is one such source.
			if skillRuns != "" {
				v.add(where, "skill_runs", "is already in source %q: an app has at most one", skillRuns)
			} else {
				skillRuns = name
			}
			v.skillRunsSource(where, src)
		}
		for i, h := range src.Egress {
			field := fmt.Sprintf("egress[%d]", i)
			if why := checkHost(h); why != "" {
				v.add(where, field, "%q %s", h, why)
			} else if src.GitHub != nil && !slices.Contains(GitHubHosts, h) {
				// An exact match: a wildcard would admit hosts not on the list.
				v.add(where, field, "%q cannot go with a GitHub token: a source with github reaches only %s, so put this host in another source", h, strings.Join(GitHubHosts, ", "))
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

// skillRunsSource checks a source of past skill runs: it has nothing else, so
// that the step given what the person said reaches no one with it, and it names
// the setting that picks the skills.
func (v *validator) skillRunsSource(where string, src Source) {
	for _, other := range []struct {
		field string
		set   bool
	}{{"aws", src.AWS != nil}, {"github", src.GitHub != nil}, {"egress", len(src.Egress) > 0}, {"paid_api", src.PaidAPI != nil}} {
		if other.set {
			v.add(where, "skill_runs", "cannot be in the same source as %s: it reaches nothing", other.field)
		}
	}
	name := src.SkillRuns.Param
	if p, ok := v.m.Params[name]; !ok || p.Type != ParamSkills {
		v.add(where, "skill_runs.param", "%q must name a setting of this app with type skills", name)
	}
}

// skillRunsSteps checks who gets the records: one code step at most, and one
// that reaches no host and holds no credential through another source.
func (v *validator) skillRunsSteps() {
	var name string
	for n, src := range v.m.Sources {
		if src.SkillRuns != nil && (name == "" || n < name) {
			name = n
		}
	}
	if name == "" {
		return
	}
	first := ""
	for _, s := range v.m.Steps {
		if !s.Uses(name) {
			continue
		}
		where := fmt.Sprintf("step %q", s.ID)
		if first != "" {
			v.add(where, "sources", "only one code step may take source %q, and step %q does", name, first)
			continue
		}
		first = s.ID
		var others []string
		for n, src := range v.m.Sources {
			if n != name && s.Uses(n) && (src.AWS != nil || src.GitHub != nil || len(src.Egress) > 0 || src.PaidAPI != nil) {
				others = append(others, n)
			}
		}
		sort.Strings(others)
		for _, n := range others {
			v.add(where, "sources", "the step that takes source %q reaches no host: it cannot also take %q", name, n)
		}
	}
}

// githubSource checks what a source with github asks for; its hosts are checked
// with the other egress entries.
func (v *validator) githubSource(where string, src Source) {
	if src.AWS != nil {
		v.add(where, "github", "cannot be in the same source as aws: split them into two sources")
	}
	perms := src.GitHub.Permissions
	if len(perms) == 0 {
		v.add(where, "github.permissions", "names no permission: add one, such as contents: read")
	}
	keys := make([]string, 0, len(perms))
	for k := range perms {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch level := perms[k]; {
		case !config.GitHubAppPermissionAllowed(k, "read"):
			v.add(where, "github.permissions", "%q is not a permission an app may ask for: use one of %s", k, strings.Join(config.GitHubAppPermissionKeys(), ", "))
		case !config.GitHubAppPermissionAllowed(k, level):
			v.add(where, "github.permissions", `%q cannot be %q: this version only reads, so write "read"`, k, level)
		}
	}
	if len(src.Egress) == 0 {
		v.add(where, "egress", "is required with github: list %s", strings.Join(GitHubHosts, ", "))
	}
}

// usesGitHub reports whether some source of the app asks for GitHub.
func (v *validator) usesGitHub() bool {
	for _, src := range v.m.Sources {
		if src.GitHub != nil {
			return true
		}
	}
	return false
}

func positive(x float64) bool { return x > 0 && !math.IsInf(x, 0) }

// multiTenantSuffixes are cloud host suffixes under which anyone can own a
// name (a bucket, a function, a page, a storage account). A step's egress is
// exact hosts: a wildcard on or under one of these would reach hosts of the
// app's choosing, for example an S3 bucket it writes to (m3). Exact hosts under
// them stay allowed. The one list of them.
var multiTenantSuffixes = []string{
	"amazonaws.com", "amazonaws.com.cn", "cloudfront.net", "s3.amazonaws.com",
	"googleapis.com", "appspot.com", "firebaseapp.com", "web.app",
	"windows.net", "azurewebsites.net", "cloudapp.net",
	"herokuapp.com", "github.io", "pages.dev", "workers.dev", "vercel.app", "netlify.app",
	"r2.dev", "azureedge.net",
}

// multiTenantBase reports whether a wildcard's base (what follows "*.") is a
// multi-tenant suffix or a name under one.
func multiTenantBase(base string) bool {
	for _, s := range multiTenantSuffixes {
		if base == s || strings.HasSuffix(base, "."+s) {
			return true
		}
	}
	return false
}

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
	if base != h && multiTenantBase(base) {
		return "is a wildcard on a multi-tenant cloud domain, where anyone can own a name: list the exact hosts instead"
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
			if s.ID == MigrateStepID {
				v.add(where, "id", "%q is reserved for the engine's state migration step", s.ID)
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
		seenFile := map[string]bool{}
		for k, f := range s.Files {
			if why := checkOutName(f); why != "" {
				v.add(where, fmt.Sprintf("files[%d]", k), "%q %s", f, why)
			} else if seenFile[f] {
				v.add(where, fmt.Sprintf("files[%d]", k), "%q is listed twice", f)
			}
			seenFile[f] = true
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
			} else if v.m.Steps[idx[r.Step]].Each != "" {
				v.add(where, "retry_agent.step", "%q has each: a list of answers cannot be sent back", r.Step)
			}
		}
	}
	v.readAfterChecker()
	v.skillRunsSteps()
}

// readAfterChecker: a step that takes a checked agent step as input, or names
// it in its `when`, must also take its checker as input, so it runs after the
// checker's one retry (D9) and never uses an answer the retry replaced.
func (v *validator) readAfterChecker() {
	checkers := map[string][]string{} // agent step -> its checkers
	for _, s := range v.m.Steps {
		if s.RetryAgent != nil {
			checkers[s.RetryAgent.Step] = append(checkers[s.RetryAgent.Step], s.ID)
		}
	}
	for i, s := range v.m.Steps {
		where := fmt.Sprintf("steps[%d]", i)
		if nameRE.MatchString(s.ID) {
			where = fmt.Sprintf("step %q", s.ID)
		}
		for k, in := range s.Inputs {
			for _, c := range checkers[in] {
				if c != s.ID && !slices.Contains(s.Inputs, c) {
					v.add(where, fmt.Sprintf("inputs[%d]", k), "%q is checked by %q: take %q as an input too, so this step runs after the check", in, c, c)
				}
			}
		}
		// A `when` reads the agent's answer too (D10).
		if s.When == "" {
			continue
		}
		w, err := ParseWhen(s.When)
		if err != nil {
			continue // reported by steps()
		}
		for _, c := range checkers[w.Step] {
			if c != s.ID && !slices.Contains(s.Inputs, c) {
				v.add(where, "when", "%q reads %q, which is checked by %q: take %q as an input too, so this step runs after the check", s.When, w.Step, c, c)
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
	if s.Tools != "" {
		v.add(where, "tools", "is for agent steps only")
	}
	if s.Each != "" {
		v.add(where, "each", "is for agent steps only")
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
	case "all":
		// "all" would put the token and every other source's hosts in one box.
		if len(v.m.Sources) > 1 && v.usesGitHub() {
			v.add(where, "sources", `"all" cannot be used: a step that holds a GitHub token reaches GitHub only: name one source`)
		}
	case "none":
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
	switch s.Tools {
	case "":
	case ToolsRead, ToolsNone:
		if len(s.Files) > 0 {
			v.add(where, "files", "an agent with tools %s cannot write a file: leave tools out, or drop files", s.Tools)
		}
	default:
		v.add(where, "tools", "%q must be read or none, or left out", s.Tools)
	}
	if s.Each != "" {
		v.each(where, s)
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

// each checks the list an agent step answers item by item: a declared file of
// one of its inputs. Such a step writes no file of its own: its output.json is
// the engine's, and no one conversation could write the others. Nor does it read
// any: the inputs hold the whole list and the state what other steps wrote, and
// an item's box is to see that item only.
func (v *validator) each(where string, s *Step) {
	if s.Tools != ToolsNone {
		v.add(where, "tools", "must be none with each: an item's box sees only its item")
	}
	if s.State != "none" {
		v.add(where, "state", "must be none with each: an item's box sees only its item")
	}
	if len(s.Files) > 0 {
		v.add(where, "files", "cannot go with each: the step's one output is the list of answers")
	}
	from, file, ok := strings.Cut(s.Each, "/")
	if !ok || from == "" || file == "" {
		v.add(where, "each", "%q must be <input step>/<declared file>, like cast/prompts.json", s.Each)
		return
	}
	// That the input is an earlier step is checked with the inputs.
	if !slices.Contains(s.Inputs, from) {
		v.add(where, "each", "%q is not in this step's inputs", from)
		return
	}
	for _, in := range v.m.Steps {
		if in.ID == from && !slices.Contains(in.Files, file) {
			v.add(where, "each", "%q is not in the files of step %q", file, from)
		}
	}
}

// toolOptions are the only options of each tool a command may carry. Each is a
// standalone word (no clusters like -ec, no attached values). The rest of a
// command is the script file and the script's own arguments, so no spelling of
// "run this code string" or "read this init file" exists (spec 6.1).
var toolOptions = map[string]map[string]bool{
	"python3": {"-u": true, "-B": true, "-I": true, "-E": true, "-s": true, "-S": true},
	"bash":    {"-e": true, "-u": true, "-x": true},
	"duckdb": {"-readonly": true, "-json": true, "-jsonlines": true, "-csv": true,
		"-batch": true, "-bail": true, "-no-stdin": true, "-no-init": true,
		"-header": true, "-noheader": true, "-no-agent": true},
}

// optionList is a tool's allowed options for a message.
func optionList(tool string) string {
	names := make([]string, 0, len(toolOptions[tool]))
	for n := range toolOptions[tool] {
		names = append(names, n)
	}
	sort.Strings(names)
	switch tool {
	case "bash":
		names = append(names, "-o pipefail")
	case "duckdb":
		names = append(names, "-f <script.sql>")
	}
	return strings.Join(names, " ")
}

// runtimeDirs are the folders a duckdb database may live in: runtime folders of
// a run, not files of the app.
var runtimeDirs = []string{"state/", "in/", "out/"}

// argv checks a command list against the tool's allow-list: the tool, its
// options, one script file of the app, then the script's own arguments (free
// data). It serves a step's command and state.migrate alike (R23).
func (v *validator) argv(where, field string, argv []string) {
	if _, ok := ImagePath(argv[0]); !ok {
		v.add(where, field+"[0]", "%q must be one of %s", argv[0], toolList())
		return
	}
	bad := false
	for i, a := range argv {
		if a == "" || strings.ContainsRune(a, 0) {
			v.add(where, fmt.Sprintf("%s[%d]", field, i), "must be a non-empty word")
			bad = true
		}
	}
	if bad {
		return
	}
	tool := argv[0]
	at := func(i int) string { return fmt.Sprintf("%s[%d]", field, i) }
	refuse := func(i int) {
		word := argv[i]
		if tool == "bash" && word == "-o" && i+1 < len(argv) {
			word += " " + argv[i+1] // bash -o takes the next word as its value
		}
		v.add(where, at(i), "%q is not allowed after %s; the command is the tool, its options (%s), then one script file of the app", word, tool, optionList(tool))
	}
	switch tool {
	case "python3", "bash":
		ext := ".py"
		if tool == "bash" {
			ext = ".sh"
		}
		i := 1
		for i < len(argv) {
			if toolOptions[tool][argv[i]] {
				i++
			} else if tool == "bash" && argv[i] == "-o" && i+1 < len(argv) && argv[i+1] == "pipefail" {
				i += 2
			} else {
				break
			}
		}
		switch {
		case i == len(argv):
			v.add(where, field, "names no script file: after %s and its options put one script file like scripts/run%s", tool, ext)
		case strings.HasPrefix(argv[i], "-"):
			refuse(i)
		default:
			v.scriptFile(where, at(i), argv[i], "scripts/", ext)
		}
	case "duckdb":
		v.duckdb(where, field, argv, refuse)
	}
}

// ScriptIndex is the index of the one word of a command that names an app
// file, or -1 when there is none: the script after a python3 or bash tool and
// its allowed options (and bash's "-o pipefail"), or the file after duckdb's
// -f. It walks the command the way Validate does, so for a valid command it is
// the word Validate checked as an app file; every other word is data. The step
// box mounts the app files apart from the run's folders and rewrites only this
// word (internal/apps/stepbox, CommandArgv).
func ScriptIndex(argv []string) int {
	if len(argv) == 0 {
		return -1
	}
	tool := argv[0]
	switch tool {
	case "python3", "bash":
		for i := 1; i < len(argv); i++ {
			switch {
			case toolOptions[tool][argv[i]]:
			case tool == "bash" && argv[i] == "-o" && i+1 < len(argv) && argv[i+1] == "pipefail":
				i++
			case strings.HasPrefix(argv[i], "-"):
				return -1
			default:
				return i
			}
		}
	case "duckdb":
		for i := 1; i+1 < len(argv); i++ {
			if argv[i] == "-f" {
				return i + 1
			}
		}
	}
	return -1
}

// scriptFile checks the script of a command: an app file under dir with ext.
func (v *validator) scriptFile(where, f, p, dir, ext string) {
	if why := v.checkFile(p); why != "" {
		v.add(where, f, "%q %s", p, why)
		return
	}
	if !strings.HasPrefix(p, dir) || !strings.HasSuffix(p, ext) || len(p) == len(dir)+len(ext) {
		v.add(where, f, "%q must be a script file like %s<name>%s", p, dir, ext)
	}
}

// duckdb checks `duckdb [options] -f <file.sql> [database]`.
func (v *validator) duckdb(where, field string, argv []string, refuse func(int)) {
	file, db := false, false
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		f := fmt.Sprintf("%s[%d]", field, i)
		switch {
		case toolOptions["duckdb"][a]:
		case a == "-f":
			if file {
				v.add(where, f, "-f is given twice; a command runs one script file")
				return
			}
			file = true
			if i+1 >= len(argv) {
				v.add(where, f, "-f needs a script file like scripts/query.sql")
				return
			}
			i++
			v.scriptFile(where, fmt.Sprintf("%s[%d]", field, i), argv[i], "", ".sql")
		case strings.HasPrefix(a, "-"):
			refuse(i)
			return
		case db:
			v.add(where, f, "%q is a second database; a command names at most one", a)
			return
		default:
			db = true
			if why := checkDatabase(a); why != "" {
				v.add(where, f, "%q %s", a, why)
				return
			}
		}
	}
	if !file {
		v.add(where, field, "names no script file: duckdb needs -f <script.sql> (no inline SQL)")
	}
}

// checkDatabase checks the one positional word of a duckdb command.
func checkDatabase(a string) string {
	if a == ":memory:" {
		return ""
	}
	if path.IsAbs(a) || escapes(a) || path.Clean(a) != a || strings.ContainsRune(a, '\\') || !fs.ValidPath(a) {
		return "must be :memory: or a clean relative path in state/, in/ or out/"
	}
	for _, d := range runtimeDirs {
		if strings.HasPrefix(a, d) && len(a) > len(d) {
			return ""
		}
	}
	return "must be :memory: or a file in state/, in/ or out/ (not SQL, not a dot-command, not an app file)"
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
	if why := schemaDialectProblem(data); why != "" {
		return "is not a JSON Schema the agent accepts: " + why
	}
	if _, err := CompileSchema(data); err != nil {
		return fmt.Sprintf("is not a valid draft-07 JSON Schema (the agent and the engine both read draft-07): %v", err)
	}
	return ""
}

// denyLoader refuses every reference to another document, so a schema cannot
// make CuliBox read a host file or fetch a URL.
type denyLoader struct{}

func (denyLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("a schema must be self-contained; it may not refer to %s", url)
}

// CompileSchema compiles an agent step's output schema as JSON Schema draft-07
// unless it declares its own $schema (Validate allows draft-07 only), the
// dialect the agent CLI reads, so this check and the agent agree (patterns go
// through jsRegexpEngine). It reads nothing but data: $ref to another document
// is refused. It does not bound the schema's cost: Validate bounds some of it
// (see schemadialect.go, which also says what is not bounded), and the runner
// compiles only a schema Validate passed. The runner uses it to check structured
// output before anything relies on it (D6).
func CompileSchema(data []byte) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(denyLoader{})
	c.DefaultDraft(jsonschema.Draft7)
	c.UseRegexpEngine(jsRegexpEngine) // ., \s and \S match what the agent's JavaScript matches
	const loc = "app:///output-schema.json"
	if err := c.AddResource(loc, doc); err != nil {
		return nil, err
	}
	return c.Compile(loc)
}

// oneMinute: the cron minute field is one number, 1-2 digits.
func oneMinute(f string) bool {
	if f == "" || len(f) > 2 {
		return false
	}
	for _, c := range f {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
