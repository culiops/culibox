package needs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hidden"
)

// summarize builds the one plain-words summary a person confirms (spec §5.2).
// The segments are fixed and joined by " · ": what it reads, the hosts it
// reaches, what it changes, when it runs and under which account, what it
// costs, and how many agent runs it makes. Everything here is also in
// NeedsHash (the agent account by its stored name), except the number of
// repositories of a GitHub source (see hashGitHub).
func summarize(m *manifest.Manifest, p Project, r *Resolution) string {
	var reads, writes []string
	for _, st := range r.Sources {
		src := m.Sources[st.Name]
		if !st.On || src.AWS == nil {
			continue
		}
		where := "the account of the connection you pick"
		if st.AWS {
			where = "account " + shortAccount(st.AccountID)
		}
		// The caveat stays with the source it is about, on its reads and on
		// its changes alike.
		if st.AWS && !st.Narrowed {
			where += " " + notNarrowed
		}
		rd, wr := splitActions(src.AWS.Actions)
		if len(rd) > 0 {
			reads = append(reads, joinWords(rd)+" of "+where)
		}
		if len(wr) > 0 {
			writes = append(writes, joinWords(wr)+" of "+where)
		}
	}

	github, notCovered := githubReads(r.Sources)
	if github != "" {
		reads = append(reads, github)
	}

	parts := make([]string, 0, 8)
	if past := skillRunsReads(m, p, r); past != "" {
		parts = append(parts, past)
	}
	if len(reads) == 0 {
		parts = append(parts, "Reads no cloud account")
	} else {
		parts = append(parts, "Reads "+joinWords(reads))
	}
	if notCovered != "" {
		parts = append(parts, notCovered)
	}

	reach := make([]string, 0, len(r.Hosts)+1)
	for _, h := range r.Hosts {
		if !slices.Contains(AgentHosts, h) {
			reach = append(reach, h)
		}
	}
	if r.Agent {
		reach = append(reach, agentAPIWords)
	}
	if len(reach) == 0 {
		parts = append(parts, "reaches no outside host")
	} else {
		parts = append(parts, "reaches "+joinWords(reach))
	}

	if len(writes) == 0 {
		parts = append(parts, "writes nothing")
	} else {
		parts = append(parts, "changes "+joinWords(writes))
	}

	when, per := describeSchedule(m.Schedule.Default)
	if r.Agent {
		when += " under " + accountWords(p, "account ")
	}
	parts = append(parts, when)

	var costs, firsts []string
	for _, st := range r.Sources {
		pa := m.Sources[st.Name].PaidAPI
		if !st.On || pa == nil {
			continue
		}
		run := "up to " + money(float64(pa.PerRunRequests)*pa.USDPerRequest)
		if pa.TypicalRequests > 0 {
			run = "about " + money(float64(pa.TypicalRequests)*pa.USDPerRequest)
		}
		costs = append(costs, fmt.Sprintf("%s a run in %s fees, at most %s a month", run, pa.Name, money(pa.PerMonthUSD)))
		// R14: the first run's cap is the backfill, well above a normal run.
		if pa.BackfillRequests > 0 {
			firsts = append(firsts, fmt.Sprintf("the first run may use up to %d %s requests (%s) to fill history",
				pa.BackfillRequests, pa.Name, money(float64(pa.BackfillRequests)*pa.USDPerRequest)))
		}
	}
	if len(costs) == 0 {
		parts = append(parts, "no paid API fees")
	} else {
		parts = append(parts, costs...)
		parts = append(parts, firsts...)
	}

	steps, lists := agentSteps(m)
	switch n := steps - lists; {
	case steps == 0:
		parts = append(parts, "no agent run")
	case n == 1:
		parts = append(parts, "one agent run "+per)
	case n > 1:
		parts = append(parts, fmt.Sprintf("%d agent runs %s", n, per))
	}
	if lists > 0 {
		parts = append(parts, fmt.Sprintf("up to %d short agent answers %s", lists*manifest.MaxListItems, per))
	}

	// One warning per connection known to be wider than read-only, accepted
	// or not: it is what the instance's own acknowledgement accepts.
	var warned []string
	for _, st := range r.Sources {
		if st.On && st.AckRequired && !slices.Contains(warned, st.Connection) {
			warned = append(warned, st.Connection)
			parts = append(parts, FullAccessWarning(st.Connection))
		}
	}
	return strings.Join(parts, " · ")
}

// What an agent step's tools let it do, by toolsRank: as the new version has it,
// and as it was.
var (
	toolsNow = [...]string{1: "read files", 2: "read and change files and run commands"}
	toolsWas = [...]string{0: "no tool", 1: "only read files"}
)

// AddWidenedTools adds to the summary of a confirm-again each agent step that
// gets more tools than old, the confirmed manifest, gave it: that alone changes
// nothing else the summary says. It is shown, and no part of NeedsHash.
func AddWidenedTools(summary string, old, next *manifest.Manifest) string {
	oldSteps := stepsByID(old)
	for _, st := range next.Steps {
		if was, known := oldSteps[st.ID]; known && toolsWider(was, st) {
			summary += fmt.Sprintf(" · the agent step %s may now %s (before: %s)",
				st.ID, toolsNow[toolsRank(st.Tools)], toolsWas[toolsRank(was.Tools)])
		}
	}
	return summary
}

// agentSteps counts the agent steps, and among them those with each.
func agentSteps(m *manifest.Manifest) (steps, lists int) {
	for _, s := range m.Steps {
		if s.Kind != "agent" {
			continue
		}
		steps++
		if s.Each != "" {
			lists++
		}
	}
	return steps, lists
}

// githubReads words what the GitHub sources read, and which owners they leave
// out. Every such source that is on has the same owners, the project's, so they
// are counted once. Both are "" without a GitHub source that is on.
func githubReads(sources []SourceState) (reads, notCovered string) {
	words := map[string]bool{}
	var project SourceState
	for _, st := range sources {
		if !st.GitHub {
			continue
		}
		project = st
		for _, p := range st.Permissions {
			name, _, _ := strings.Cut(p, ":")
			words[config.GitHubPermissionWords(name)] = true
		}
	}
	if !project.GitHub {
		return "", ""
	}
	n := 0
	owners := make([]string, 0, len(project.Owners))
	for _, o := range project.Owners {
		n += len(o.Repos)
		owners = append(owners, o.Owner)
	}
	repos := "repositories"
	if n == 1 {
		repos = "repository"
	}
	reads = fmt.Sprintf("%s of %d %s (%s)", joinWords(sortedKeys(words)), n, repos, joinWords(owners))
	switch len(project.Skipped) {
	case 0:
	case 1:
		notCovered = "does not cover " + project.Skipped[0] + ": it uses a personal access token"
	default:
		notCovered = "does not cover " + joinWords(project.Skipped) + ": they use personal access tokens"
	}
	return reads, notCovered
}

// skillRunsReads words what a source with skill_runs that is on reads, "" for
// none and for a project with no folder, where nothing is read (that is an
// unmet need). It says only what is read: without a folder of the Host there are
// no Host conversations, notes or rules files, and without an agent step nothing
// goes to an AI service.
func skillRunsReads(m *manifest.Manifest, p Project, r *Resolution) string {
	if p.noFolder() || !slices.ContainsFunc(r.Sources, func(st SourceState) bool { return st.On && m.Sources[st.Name].SkillRuns != nil }) {
		return ""
	}
	text := "Reads your past conversations in this project's boxes and the skills you pick."
	if r.SkillFolderShown != "" {
		text = "Reads your past conversations in " + r.SkillFolderShown +
			" and below it (on the Host: also ones started in a plain terminal, and those of your other agent accounts)" +
			" and in this project's boxes, the skills you pick, notes agents saved here, and this project's rules files."
	}
	if !r.Agent {
		return text
	}
	return text + " They go to the AI service of " + accountWords(p, "the account ") + "."
}

// accountWords is the agent account as the summary names it: named is what goes
// before the name of one that is not the default.
func accountWords(p Project, named string) string {
	if p.Account != "" && !p.OnDefault {
		return named + p.Account
	}
	return "the default account"
}

// shownFolder is a folder as the person is shown it: under home as ~/…, as they
// write it; "" for none. It is in words they confirm, so a name with what cannot
// be seen, what turns the text around, or a middle dot, which parts the
// summary's line, is shown quoted and escaped.
func shownFolder(dir, home string) string {
	home = strings.TrimSuffix(home, "/")
	if rest, ok := strings.CutPrefix(dir, home); ok && home != "" && (rest == "" || rest[0] == '/') {
		dir = "~" + rest
	}
	if !utf8.ValidString(dir) || hidden.In(dir, "") || strings.Contains(dir, "·") {
		return strconv.QuoteToASCII(dir)
	}
	return dir
}

// FullAccessWarning is the warning of an sso_direct connection known to be
// wider than read-only (founder's words, D4 fix round 1). The summary holds
// it, and the web preview sends it on its own, so the dialog shows these
// words beside the box and never rebuilds them.
func FullAccessWarning(connection string) string {
	return fmt.Sprintf(fullAccessWarning, connection)
}

const fullAccessWarning = "Warning: the app's steps would get the full permission set of %s, not limited to the declared actions, and run without anyone watching"

// notNarrowed is the known limit of an sso_direct connection (§8 layer 2).
const notNarrowed = "(this connection cannot be limited to these actions)"

// perRun is what "one agent run ..." says when the schedule is not weekly.
const perRun = "each time it runs"

var weekdays = [...]string{"Sundays", "Mondays", "Tuesdays", "Wednesdays", "Thursdays", "Fridays", "Saturdays"}

// describeSchedule words a 5-field cron. One weekday at one time is "runs
// Mondays 07:00 (host time)", every N hours is "runs every 4 hours (host time)";
// anything else is the cron itself. per is how the agent-run count is put ("a
// week" or "each time it runs").
func describeSchedule(cron string) (text, per string) {
	if strings.TrimSpace(cron) == "" {
		return "runs only when you start it", perRun
	}
	generic := "runs on schedule " + cron + " (host time)"
	f := strings.Fields(cron)
	if len(f) != 5 || f[2] != "*" || f[3] != "*" || strings.Join(f, " ") != cron {
		return generic, perRun
	}
	minute, ok1 := digits(f[0], 59)
	if n, ok := everyHours(f[1]); ok && ok1 && f[4] == "*" {
		if n == 1 {
			return "runs every hour (host time)", perRun
		}
		return fmt.Sprintf("runs every %d hours (host time)", n), perRun
	}
	hour, ok2 := digits(f[1], 23)
	dow, ok3 := digits(f[4], 7)
	if !ok1 || !ok2 || !ok3 {
		return generic, perRun
	}
	return fmt.Sprintf("runs %s %02d:%02d (host time)", weekdays[dow%7], hour, minute), "a week"
}

// everyHours reads an hour field "*/N" whose runs are N hours apart all day,
// which holds only when N divides 24.
func everyHours(field string) (int, bool) {
	step, ok := strings.CutPrefix(field, "*/")
	if !ok {
		return 0, false
	}
	n, ok := digits(step, 12)
	return n, ok && n > 0 && 24%n == 0
}

// digits parses a field that is plain digits (no sign, list, range or step)
// and at most max.
func digits(s string, max int) (int, bool) {
	if s == "" || len(s) > 2 {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n <= max
}

// shortAccount shows the first 4 digits of an account id and an ellipsis.
func shortAccount(id string) string {
	if len(id) <= 4 {
		return id
	}
	return id[:4] + "…"
}

// money words a dollar amount; under a cent says so rather than "$0.00".
func money(v float64) string {
	if v > 0 && v < 0.005 {
		return "under $0.01"
	}
	return fmt.Sprintf("$%.2f", v)
}

// serviceNames words the AWS service prefixes an app is likely to use; any
// other prefix is shown as written.
var serviceNames = map[string]string{
	"ce":             "Cost Explorer",
	"cloudtrail":     "CloudTrail",
	"cloudwatch":     "CloudWatch",
	"logs":           "CloudWatch Logs",
	"ec2":            "EC2",
	"s3":             "S3",
	"iam":            "IAM",
	"sts":            "STS",
	"rds":            "RDS",
	"lambda":         "Lambda",
	"dynamodb":       "DynamoDB",
	"organizations":  "Organizations",
	"budgets":        "Budgets",
	"cur":            "Cost and Usage Reports",
	"pricing":        "Pricing",
	"tag":            "Resource Groups Tagging",
	"support":        "Support",
	"ecs":            "ECS",
	"eks":            "EKS",
	"sns":            "SNS",
	"sqs":            "SQS",
	"kms":            "KMS",
	"secretsmanager": "Secrets Manager",
}

func serviceName(action string) string {
	prefix, _, _ := strings.Cut(action, ":")
	if n, ok := serviceNames[strings.ToLower(prefix)]; ok {
		return n
	}
	return prefix
}

// readVerbs start the action names that only read. An action that does not
// start with one is shown as a change: unsure counts as more power.
var readVerbs = []string{"Get", "List", "Describe", "Lookup", "BatchGet", "Query", "Search", "Scan", "Head", "Select"}

func isRead(action string) bool {
	_, verb, ok := strings.Cut(action, ":")
	if !ok {
		return false
	}
	for _, v := range readVerbs {
		if strings.HasPrefix(verb, v) {
			return true
		}
	}
	return false
}

// splitActions returns the service names of the reading actions and of the
// others, each sorted and once.
func splitActions(actions []string) (reads, writes []string) {
	rd, wr := map[string]bool{}, map[string]bool{}
	for _, a := range actions {
		if isRead(a) {
			rd[serviceName(a)] = true
		} else {
			wr[serviceName(a)] = true
		}
	}
	return sortedKeys(rd), sortedKeys(wr)
}

// joinWords joins as "a", "a and b", "a, b and c".
func joinWords(w []string) string {
	switch len(w) {
	case 0:
		return ""
	case 1:
		return w[0]
	}
	return strings.Join(w[:len(w)-1], ", ") + " and " + w[len(w)-1]
}
