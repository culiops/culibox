// Package needs resolves what an app asks for against what a project allows.
//
// The project is the ceiling (spec §5.2): the app's declared needs are
// intersected with the project's AWS connections, GitHub connection, agent
// account and egress allowlist, and the result is one Resolution holding what is
// on, what the person still has to pick, what is unmet, the plain summary the
// person confirms, and NeedsHash, the binding between that confirm and what was
// shown. A wider project never widens an app: nothing here adds a need the
// manifest does not declare.
//
// The package holds no project state of its own. A caller (cmd/culibox wiring,
// one adapter used by both the web layer and the runner) fills Project from
// the project's config; needs imports neither internal/web nor
// internal/session.
package needs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
)

// AWS connection kinds a source can be served by. KindSSODirect is the string
// config.AWSModeSSODirect ("sso_direct"); a test pins that. KindAssumeRole is
// what config calls the empty mode.
const (
	KindAssumeRole = "assume_role"
	KindSSODirect  = "sso_direct"
)

// Unmet kinds and the fix each one names. The UI maps a Fix to one button.
const (
	UnmetEgress     = "egress"
	UnmetAccount    = "account"
	UnmetConnection = "connection"
	// UnmetAccountUnread: the AWS account of an sso_direct connection a source
	// uses could not be read from the host's AWS config (AWSConn.AccountUnknown).
	UnmetAccountUnread = "account_unread"
	// UnmetGitHub: no GitHub App connection serves the source, or the App of
	// one owner is gone. UnmetGitHubToken: the project has only personal access
	// tokens. UnmetGitHubPermission: a permission the app may not be given.
	UnmetGitHub           = "github"
	UnmetGitHubToken      = "github_token"
	UnmetGitHubPermission = "github_permission"
	// UnmetFolder: a source of past skill runs in a project with no folder, so
	// there is nothing to read.
	UnmetFolder = "folder"

	FixAddHost          = "add_host"          // add Host to this project's allowed hosts
	FixOpenAccounts     = "open_accounts"     // open Accounts to give this project's account a token
	FixChooseConnection = "choose_connection" // the confirmed connection is gone, others exist
	FixAddConnection    = "add_connection"    // the project has no AWS connection left
	FixCheckAWSConfig   = "check_aws_config"  // the host's AWS config does not give the connection's account
	FixAddGitHub        = "add_github"        // add a GitHub App connection to this project
	FixUseGitHubApp     = "use_github_app"    // use a GitHub App connection in place of the token
	FixAllowGitHub      = "allow_github"      // let apps of this project have the permissions
	FixChooseFolder     = "choose_folder"     // give this project a folder
)

// NoFolderText says why a project with no folder has no past conversations, and
// what to do: the unmet need's words, and the skills picker's.
const NoFolderText = "This project has no folder, so there are no past conversations to read. Choose a folder in the project's settings."

// AWSConn is one named AWS connection of the project, as config has it. The
// adapter maps config's empty mode to KindAssumeRole. A legacy inline aws
// binding is not a connection and is left out by the adapter (R13).
type AWSConn struct {
	Name      string
	Kind      string // KindAssumeRole | KindSSODirect
	AccountID string // 12 digits
	Region    string
	// FullAccessAck is the digest (awsprobe.Ack.Digest) of the full-access
	// acknowledgement the Credentials screen holds for an sso_direct
	// connection, "" for none. One that is set says the permission set is
	// known to be wider than read-only.
	FullAccessAck string
	// AccountUnknown says the account could not be read (an sso_direct
	// connection whose source profile the host's AWS config does not give);
	// AccountID is then "". A source that uses it is unmet
	// (UnmetAccountUnread), so it fails closed with its own words.
	AccountUnknown bool
	// Identity is who a credential of this connection is, in AWS's words: the
	// role ARN, or "AWSReservedSSO_<permission set>" for an sso_direct one; ""
	// when it is not known. It is not in NeedsHash: the permission request
	// compares it on its own, so an app confirmed before it existed keeps its hash.
	Identity string
}

// Egress is the project's egress ceiling, by the proxy's own rule (R13): an
// unbound project, or one with egress_open, is open; otherwise Allow holds the
// effective allowlist (egress.Effective) as exact hosts and *.suffix patterns.
type Egress struct {
	Open  bool
	Allow []string
}

// Covers reports whether the project lets a box reach host, an exact host or
// a *.suffix pattern as an app declares it. An exact host needs the proxy's
// own match; a declared wildcard needs an equal or broader project pattern,
// since an exact entry or a narrower pattern would admit less than the app
// asked for. A name the matcher does not accept is never covered, even when
// the project is open.
func (e Egress) Covers(host string) bool {
	if hostmatch.ValidPattern(host) != nil {
		return false
	}
	if e.Open {
		return true
	}
	base, wild := strings.CutPrefix(host, "*.")
	if !wild {
		return hostmatch.Match(e.Allow, host)
	}
	for _, p := range e.Allow {
		pb, pw := strings.CutPrefix(p, "*.")
		if !pw || hostmatch.ValidPattern(p) != nil {
			continue
		}
		if base == pb || strings.HasSuffix(base, "."+pb) {
			return true
		}
	}
	return false
}

// GitHubOwner is one owner of the project's GitHub connection, with the
// repositories the project names under it.
type GitHubOwner struct {
	Owner    string
	App      string // the GitHub App connection, "" when Token
	ClientID string // the App's client id; "" when Token or when the App is no longer defined
	Token    bool   // a personal access token, which CuliBox cannot limit
	Repos    []string
}

// GitHubAccess is the project's GitHub connection and the most an app may be
// given under it (permission to level).
type GitHubAccess struct {
	Owners  []GitHubOwner
	Ceiling map[string]string
}

// Lets says whether an app may read what the permission k is for. A level that is
// neither of the two is none: a profiles file edited by hand is loaded as it is.
func (a GitHubAccess) Lets(k string) bool {
	return a.Ceiling[k] == "read" || a.Ceiling[k] == "write"
}

// Project is what the project allows, a plain value the adapter fills.
type Project struct {
	AWSConnections []AWSConn
	// Account is the name of the project's agent account; "" is the default
	// login.
	Account string
	// OnDefault says Account is another name of the default account, so the
	// summary calls it that. NeedsHash keeps the name as stored.
	OnDefault bool
	// AccountHasToken is whether that account can run an agent unattended: it
	// carries a token (R7: a project on the default account counts only when
	// its own secrets carry one). Resolve only consumes the bool.
	AccountHasToken bool
	EffectiveEgress Egress
	GitHub          GitHubAccess
	// SkillFolder is the folder of the Host whose past conversations are the
	// project's, absolute and clean: the one it copies, else its default
	// folder; "" for none. It is the folder skillruns.Collect is given. Home is
	// the person's home, only to show that folder as ~/…
	SkillFolder, Home string
	// SkillBoxes says the project's boxes start in a folder (default_cwd), which
	// is what their conversations are found by. A default_cwd that is not a full
	// path gives this and no SkillFolder.
	SkillBoxes bool
}

// noFolder says the project names no folder at all, so it has no past
// conversations, on the Host or in its boxes.
func (p Project) noFolder() bool { return p.SkillFolder == "" && !p.SkillBoxes }

// SourceState is one manifest source after resolution.
type SourceState struct {
	Name  string
	Label string
	// On: the source will be used. A source with an AWS need is on when the
	// project has a connection that fits (or one was chosen), one with a GitHub
	// need when an owner is on a GitHub App, a source with neither is always on.
	// An off source with an AWS need is not an error (§5.2); one with a GitHub
	// need is unmet, or the app would report that it found nothing.
	On bool
	// AWS: the source carries an AWS need and is on with a connection filled
	// in. Connection and AccountID are set only then.
	AWS        bool
	Connection string
	AccountID  string
	Kind       string // the connection's kind, when AWS
	// Narrowed: the connection can be limited to the declared actions. False
	// for sso_direct (§8 layer 2 known limit). Meaningful when AWS is true:
	// "not narrowed" is AWS && !Narrowed.
	Narrowed bool
	// AckRequired: the source's sso_direct connection is known to be wider
	// than read-only (it has a full-access acknowledgement), so the app's
	// unattended steps get it only if this instance accepts that, on its own
	// (the UI's checkbox). Acked: it does, for the connection's current
	// acknowledgement.
	AckRequired bool
	Acked       bool
	// FullAccessAck is the digest of the connection's current full-access
	// acknowledgement, when AckRequired: the one a tick must name to count.
	FullAccessAck string
	// GitHub: the source carries a GitHub need and is on. Owners, Permissions
	// and Skipped are set only then.
	GitHub      bool
	Owners      []GitHubOwner // the owners on a GitHub App, by name, each repository once
	Permissions []string      // "contents:read", sorted
	Skipped     []string      // the owners on a personal access token, by name: not covered
}

// Pick asks the person to choose one connection for a source.
type Pick struct {
	Source  string
	Options []string // connection names, sorted
}

// Unmet is one thing the project does not provide.
type Unmet struct {
	Kind        string   // Unmet*
	Source      string   // the source that asks, "" for the agent step
	Host        string   // egress
	Connection  string   // connection: the name that is gone
	Fix         string   // Fix*, "" when nothing in the project would help
	Text        string   // plain words for the card
	Permissions []string // github_permission: the permission names, sorted
}

// OnGitHub says whether the need is about the project's GitHub connection.
func (u Unmet) OnGitHub() bool {
	return u.Kind == UnmetGitHub || u.Kind == UnmetGitHubToken || u.Kind == UnmetGitHubPermission
}

// Resolution is the result of Resolve.
type Resolution struct {
	Sources []SourceState // every manifest source, sorted by name
	Picks   []Pick        // sources waiting for the person to choose a connection
	Unmet   []Unmet
	Actions []string // AWS actions of the sources that are on, sorted, once each
	Hosts   []string // hosts reached (sources that are on, plus AgentHosts), sorted
	Agent   bool     // the app has an agent step
	Summary string   // what the person confirms
	// SkillFolder is the project's (Project.SkillFolder) when a source with
	// skill_runs is on, else "". SkillFolderShown is that folder as a person is
	// shown it (see shownFolder).
	SkillFolder, SkillFolderShown string
	// Acks is the instance's acceptances that hold now: connection name to
	// the digest of the connection's full-access acknowledgement, for each
	// source that is Acked. What a confirm stores.
	Acks map[string]string
	// NeedsHash is the sha256 (hex) of a canonical encoding of what Summary
	// shows. The confirm stores it; a later resolution with another hash means
	// the app is asking for something that was not confirmed.
	NeedsHash string
}

// Resolve intersects the app's needs with the project. choices maps a source
// name to the connection the person picked (or confirmed earlier); nil asks
// for nothing. It never changes m, and the same inputs give the same output.
// A nil manifest is an error.
func Resolve(m *manifest.Manifest, p Project, choices map[string]string) (*Resolution, error) {
	return resolve(m, p, choices, nil, nil)
}

// ResolveAcked is Resolve with the instance's own full-access acceptances:
// acks maps a connection name to the digest of the connection's
// acknowledgement the person accepted for this app (nil: none).
func ResolveAcked(m *manifest.Manifest, p Project, choices, acks map[string]string) (*Resolution, error) {
	return resolve(m, p, choices, nil, acks)
}

// ResolveConfirmed is Resolve with every source not named in on forced off, so
// the result holds only sources the person already confirmed: a source that
// became possible since (a connection the project gained) stays off and is not
// in the hash. An upgrade that asks for nothing new uses it, so the hash it
// stores is one the person could have seen. An empty on forces every source off.
func ResolveConfirmed(m *manifest.Manifest, p Project, choices map[string]string, on []string) (*Resolution, error) {
	only := make(map[string]bool, len(on))
	for _, n := range on {
		only[n] = true
	}
	return resolve(m, p, choices, only, nil)
}

// ResolveConfirmedAcked is ResolveConfirmed with the instance's acceptances
// (see ResolveAcked).
func ResolveConfirmedAcked(m *manifest.Manifest, p Project, choices map[string]string, on []string, acks map[string]string) (*Resolution, error) {
	only := make(map[string]bool, len(on))
	for _, n := range on {
		only[n] = true
	}
	return resolve(m, p, choices, only, acks)
}

// resolve is Resolve; a non-nil only forces off every source it does not name.
func resolve(m *manifest.Manifest, p Project, choices map[string]string, only map[string]bool, acks map[string]string) (*Resolution, error) {
	if m == nil {
		return nil, errors.New("needs: no manifest to resolve")
	}
	r := &Resolution{}
	eligible := eligibleConns(p.AWSConnections)

	names := make([]string, 0, len(m.Sources))
	for n := range m.Sources {
		names = append(names, n)
	}
	sort.Strings(names)

	actions := map[string]bool{}
	hosts := map[string]bool{}
	hostSource := map[string]string{} // first source that asks for a host
	for _, name := range names {
		src := m.Sources[name]
		st := SourceState{Name: name, Label: src.Label}
		switch {
		case only != nil && !only[name]:
			// Not confirmed: off, whatever the project could serve now.
		case src.GitHub != nil:
			st = resolveGitHubSource(st, name, src.GitHub.Permissions, p.GitHub, r)
		case src.AWS != nil:
			st = resolveAWSSource(st, name, eligible, choices[name], acks, r)
		default:
			st.On = true
		}
		r.Sources = append(r.Sources, st)
		if !st.On {
			continue
		}
		if src.AWS != nil {
			for _, a := range src.AWS.Actions {
				actions[a] = true
			}
		}
		if src.SkillRuns != nil {
			r.SkillFolder, r.SkillFolderShown = p.SkillFolder, shownFolder(p.SkillFolder, p.Home)
			if p.noFolder() {
				r.Unmet = append(r.Unmet, Unmet{Kind: UnmetFolder, Source: name, Fix: FixChooseFolder, Text: NoFolderText})
			}
		}
		for _, h := range src.Egress {
			hosts[h] = true
			if _, seen := hostSource[h]; !seen {
				hostSource[h] = name
			}
		}
	}

	r.Agent = hasAgent(m)
	if r.Agent {
		for _, h := range AgentHosts {
			hosts[h] = true
		}
	}
	r.Actions = sortedKeys(actions)
	r.Hosts = sortedKeys(hosts)

	for _, h := range r.Hosts {
		if !p.EffectiveEgress.Covers(h) {
			r.Unmet = append(r.Unmet, Unmet{
				Kind: UnmetEgress, Source: hostSource[h], Host: h, Fix: FixAddHost,
				Text: "this project does not allow " + h,
			})
		}
	}
	if r.Agent && !p.AccountHasToken {
		r.Unmet = append(r.Unmet, Unmet{
			Kind: UnmetAccount, Fix: FixOpenAccounts,
			Text: "this project's account has no token for unattended runs",
		})
	}

	r.Summary = summarize(m, p, r)
	r.NeedsHash = needsHash(m, p, r)
	return r, nil
}

// resolveAWSSource fills one source that asks for AWS access.
func resolveAWSSource(st SourceState, name string, eligible []AWSConn, choice string, acks map[string]string, r *Resolution) SourceState {
	options := make([]string, len(eligible))
	for i, c := range eligible {
		options[i] = c.Name
	}
	fill := func(c AWSConn) SourceState {
		if c.AccountUnknown {
			r.Unmet = append(r.Unmet, Unmet{Kind: UnmetAccountUnread, Source: name, Connection: c.Name, Fix: FixCheckAWSConfig,
				Text: "Can't read the AWS account for " + c.Name + "; check the AWS config"})
		}
		st.On, st.AWS = true, true
		st.Connection, st.AccountID, st.Kind = c.Name, c.AccountID, c.Kind
		st.Narrowed = c.Kind == KindAssumeRole
		// Known wider than read-only: the instance must accept it on its own,
		// and only the connection's current acknowledgement counts.
		st.AckRequired = c.Kind == KindSSODirect && c.FullAccessAck != ""
		if st.AckRequired {
			st.FullAccessAck = c.FullAccessAck
		}
		if st.AckRequired && acks[c.Name] == c.FullAccessAck {
			st.Acked = true
			if r.Acks == nil {
				r.Acks = map[string]string{}
			}
			r.Acks[c.Name] = c.FullAccessAck
		}
		return st
	}
	if choice != "" {
		for _, c := range eligible {
			if c.Name == choice {
				return fill(c)
			}
		}
		// The connection that was chosen is gone.
		u := Unmet{Kind: UnmetConnection, Source: name, Connection: choice}
		if len(eligible) == 0 {
			u.Fix = FixAddConnection
			u.Text = "the AWS connection " + choice + " is no longer in this project, and it has no other"
		} else {
			u.Fix = FixChooseConnection
			u.Text = "the AWS connection " + choice + " is no longer in this project: choose another"
			st.On = true
			r.Picks = append(r.Picks, Pick{Source: name, Options: options})
		}
		r.Unmet = append(r.Unmet, u)
		return st
	}
	switch len(eligible) {
	case 0:
		// Optional source the project cannot serve: off, not an error.
	case 1:
		return fill(eligible[0])
	default:
		st.On = true
		r.Picks = append(r.Picks, Pick{Source: name, Options: options})
	}
	return st
}

// resolveGitHubSource fills one source that asks for GitHub access. The
// repositories are the project's, and only an owner on a GitHub App can be
// limited to the declared permissions.
func resolveGitHubSource(st SourceState, name string, want map[string]string, access GitHubAccess, r *Resolution) SourceState {
	unmet := func(u Unmet) {
		u.Source = name
		r.Unmet = append(r.Unmet, u)
	}
	asked := slices.Sorted(maps.Keys(want))
	// A stored manifest is not validated again. Apps only read, and a token
	// asked for with no permission named would hold all the App has.
	beyond := slices.DeleteFunc(slices.Clone(asked), func(k string) bool { return config.GitHubAppPermissionAllowed(k, want[k]) })
	if len(asked) == 0 || len(beyond) > 0 {
		unmet(Unmet{Kind: UnmetGitHubPermission, Permissions: beyond,
			Text: "this app asks GitHub for more than an app may have: apps only read"})
		return st
	}

	owners := slices.Clone(access.Owners)
	slices.SortFunc(owners, func(a, b GitHubOwner) int {
		return strings.Compare(strings.ToLower(a.Owner), strings.ToLower(b.Owner))
	})
	var apps []GitHubOwner
	var tokens []string
	gone := false
	for _, o := range owners {
		switch {
		case o.Token:
			tokens = append(tokens, o.Owner)
		case o.App == "" || o.ClientID == "":
			// Unmet even beside a good owner: its repositories would not be
			// watched and nothing else would say so.
			gone = true
			unmet(Unmet{Kind: UnmetGitHub, Fix: FixAddGitHub,
				Text: AppGoneWords(o.App, o.Owner)})
		default:
			o.Repos = uniqueRepos(o.Repos)
			apps = append(apps, o)
		}
	}
	if len(apps) == 0 {
		switch {
		case len(tokens) > 0:
			what := "token"
			if len(tokens) > 1 {
				what = "tokens"
			}
			unmet(Unmet{Kind: UnmetGitHubToken, Fix: FixUseGitHubApp,
				Text: "CuliBox cannot limit the personal access " + what + " of " + joinWords(tokens) + " to this app: use a GitHub App connection"})
		case !gone:
			unmet(Unmet{Kind: UnmetGitHub, Fix: FixAddGitHub,
				Text: "this project has no GitHub connection: add a GitHub App connection"})
		}
		return st
	}

	// The source stays on with a permission missing, as with a host to allow:
	// allowing it then asks for no new confirm.
	var missing, words []string
	for _, k := range asked {
		st.Permissions = append(st.Permissions, k+":"+want[k])
		if !access.Lets(k) {
			missing = append(missing, k)
			words = append(words, config.GitHubPermissionWords(k))
		}
	}
	if len(missing) > 0 {
		slices.Sort(words)
		unmet(Unmet{Kind: UnmetGitHubPermission, Fix: FixAllowGitHub, Permissions: missing,
			Text: "this project does not let apps read " + joinWords(words) + " yet"})
	}
	st.On, st.GitHub = true, true
	st.Owners, st.Skipped = apps, tokens
	return st
}

// uniqueRepos is a sorted copy with each repository once: GitHub does not tell
// names apart by letter case.
func uniqueRepos(repos []string) []string {
	out := slices.Clone(repos)
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return slices.CompactFunc(out, strings.EqualFold)
}

// eligibleConns keeps the connections of a kind a source can use, sorted by
// name. A kind this engine does not know cannot serve a source.
func eligibleConns(conns []AWSConn) []AWSConn {
	var out []AWSConn
	for _, c := range conns {
		if c.Kind == KindAssumeRole || c.Kind == KindSSODirect {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func hasAgent(m *manifest.Manifest) bool {
	if m == nil {
		return false
	}
	return slices.ContainsFunc(m.Steps, func(s manifest.Step) bool { return s.Kind == "agent" })
}

// AppGoneWords says that the GitHub App a project reaches owner with is not set up.
func AppGoneWords(app, owner string) string {
	return "the GitHub App " + app + ", used for " + owner + ", is no longer set up in CuliBox: add it again"
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// hashDoc is the canonical encoding NeedsHash covers: what the summary shows, in
// a fixed order, apart from how many repositories there are (see hashGitHub). A
// source that is off is its name and nothing else, because the summary shows
// none of its needs.
type hashDoc struct {
	V       string       `json:"v"`
	Cron    string       `json:"cron"` // the schedule the summary words
	Sources []hashSource `json:"sources"`
	Agent   *hashAgent   `json:"agent"`
}

type hashSource struct {
	Name    string    `json:"name"`
	On      bool      `json:"on"`
	Conn    string    `json:"conn,omitempty"`
	Account string    `json:"account,omitempty"`
	Kind    string    `json:"kind,omitempty"`
	Actions []string  `json:"actions,omitempty"`
	Hosts   []string  `json:"hosts,omitempty"`
	Paid    *hashPaid `json:"paid,omitempty"`
	// FullAccess and Acked: the warning the summary shows (the connection's
	// acknowledgement it is about) and whether the instance accepted it.
	// Empty for every other source, so their hashes are as before.
	FullAccess string `json:"full_access,omitempty"`
	Acked      bool   `json:"acked,omitempty"`
	// GitHub is nil, and so absent, for every source without GitHub, so their
	// hashes are as before.
	GitHub *hashGitHub `json:"github,omitempty"`
	// SkillRuns is nil, and so absent, for every source without skill_runs.
	SkillRuns *hashSkillRuns `json:"skill_runs,omitempty"`
}

// hashSkillRuns is what the person confirms of a source of past skill runs:
// whose conversations, and the account whose AI service gets them. Which skills
// are picked is a setting, so picking another one asks nobody.
type hashSkillRuns struct {
	Folder  string `json:"folder"`
	Account string `json:"account"`
	// NoFolder tells a project with nothing to read from one whose boxes alone
	// have conversations: both have no folder of the Host.
	NoFolder bool `json:"no_folder,omitempty"`
}

// hashGitHub is what the person confirms of a GitHub source: whose repositories,
// through which App, what is read, and who is left out. The repositories are not
// here: the hash is compared for equality, so one taken out would stop the app.
// Their place is the approval's power (permission.Target.Repos), where only one
// added counts.
type hashGitHub struct {
	Owners      []hashGitHubOwner `json:"owners"`
	Permissions []string          `json:"permissions"`
	Skipped     []string          `json:"skipped,omitempty"`
}

type hashGitHubOwner struct {
	Owner    string `json:"owner"` // lower case, as GitHub compares logins
	App      string `json:"app"`
	ClientID string `json:"client_id"`
}

func githubHash(st SourceState) *hashGitHub {
	h := &hashGitHub{Permissions: st.Permissions}
	for _, o := range st.Owners {
		h.Owners = append(h.Owners, hashGitHubOwner{Owner: strings.ToLower(o.Owner), App: o.App, ClientID: o.ClientID})
	}
	for _, o := range st.Skipped {
		h.Skipped = append(h.Skipped, strings.ToLower(o))
	}
	return h
}

type hashPaid struct {
	Name     string  `json:"name"`
	USDPer   float64 `json:"usd_per_request"`
	PerRun   int     `json:"per_run_requests"`
	PerMonth float64 `json:"per_month_usd"`
	Typical  int     `json:"typical_requests"`
	Backfill int     `json:"backfill_requests"`
}

type hashAgent struct {
	Hosts   []string `json:"hosts"`
	Account string   `json:"account"`
	Steps   int      `json:"steps"`
	// Lists is how many of them have each, which the summary words apart.
	// Absent without one, so the other hashes are as before.
	Lists int `json:"lists,omitempty"`
}

func needsHash(m *manifest.Manifest, p Project, r *Resolution) string {
	doc := hashDoc{V: "needs/2", Cron: m.Schedule.Default}
	for _, st := range r.Sources {
		hs := hashSource{Name: st.Name, On: st.On}
		if st.On {
			src := m.Sources[st.Name]
			hs.Conn, hs.Account, hs.Kind = st.Connection, st.AccountID, st.Kind
			if src.AWS != nil {
				hs.Actions = sortedUnique(src.AWS.Actions)
			}
			hs.Hosts = sortedUnique(src.Egress)
			if st.GitHub {
				hs.GitHub = githubHash(st)
			}
			if st.AckRequired {
				for _, c := range p.AWSConnections {
					if c.Name == st.Connection {
						hs.FullAccess = c.FullAccessAck
					}
				}
				hs.Acked = st.Acked
			}
			if src.SkillRuns != nil {
				hs.SkillRuns = &hashSkillRuns{Folder: p.SkillFolder, Account: p.Account, NoFolder: p.noFolder()}
			}
			if pa := src.PaidAPI; pa != nil {
				hs.Paid = &hashPaid{Name: pa.Name, USDPer: pa.USDPerRequest, PerRun: pa.PerRunRequests, PerMonth: pa.PerMonthUSD, Typical: pa.TypicalRequests, Backfill: pa.BackfillRequests}
			}
		}
		doc.Sources = append(doc.Sources, hs)
	}
	if r.Agent {
		steps, lists := agentSteps(m)
		doc.Agent = &hashAgent{Hosts: sortedUnique(AgentHosts), Account: p.Account, Steps: steps, Lists: lists}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		// Plain strings, numbers and bools: cannot fail. A hash of nothing
		// would match nothing the person confirmed.
		panic("needs: encoding the hash input: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sortedUnique(in []string) []string {
	out := slices.Clone(in)
	sort.Strings(out)
	return slices.Compact(out)
}

// Grows reports whether next asks for more than old already had confirmed: an
// action, a GitHub permission, a host (not already covered by a wildcard old
// held), a source, a credential kind (AWS access, GitHub access or a paid API on
// a source that had none, a first agent step), past skill runs on a source that
// had none or picked by another setting, a source on a step that did not
// use it (see sourceUseGrows), a new input to a step that holds a credential
// (see credInputsGrow), more tools for an agent step (see toolsGrow), a
// schedule that fires more often (see
// scheduleGrows), or more money or time: a higher paid-API price or cap
// (per_month_usd, per_run_requests, usd_per_request, backfill_requests) or step
// limit (usd, minutes).
// Fewer or equal needs, lower caps and limits, a model change, a change of
// notify or of a label, the order of steps or inputs and a change of the time of
// day are not growth. A nil old is "nothing confirmed yet", a nil next asks for
// nothing.
//
// Grows and NeedsHash have different jobs. need_reconfirm on a CuliBox
// upgrade is decided by Grows (old version against new version: the app asks
// for more, so the instance pauses). NeedsHash is the enable-time "what was
// shown" binding: the confirm stores the hash of the summary the person saw,
// and a later resolution with another hash is not what was confirmed.
func Grows(old, next *manifest.Manifest) bool {
	if next == nil {
		return false
	}
	var oldSources map[string]manifest.Source
	if old != nil {
		oldSources = old.Sources
	}
	for name, ns := range next.Sources {
		os, ok := oldSources[name]
		if !ok {
			return true
		}
		if ns.AWS != nil {
			if os.AWS == nil {
				return true
			}
			for _, a := range ns.AWS.Actions {
				if !slices.ContainsFunc(os.AWS.Actions, func(o string) bool { return strings.EqualFold(o, a) }) {
					return true
				}
			}
		}
		// Another setting can hold skills the person never picked.
		if ns.SkillRuns != nil && (os.SkillRuns == nil || os.SkillRuns.Param != ns.SkillRuns.Param) {
			return true
		}
		if ns.GitHub != nil {
			if os.GitHub == nil {
				return true
			}
			for k, level := range ns.GitHub.Permissions {
				if os.GitHub.Permissions[k] != level {
					return true
				}
			}
		}
		oldEgress := Egress{Allow: os.Egress}
		for _, h := range ns.Egress {
			if !oldEgress.Covers(h) {
				return true
			}
		}
		if ns.PaidAPI != nil && (os.PaidAPI == nil || os.PaidAPI.Name != ns.PaidAPI.Name) {
			return true
		}
		if ns.PaidAPI != nil && os.PaidAPI != nil && paidGrows(*os.PaidAPI, *ns.PaidAPI) {
			return true
		}
	}
	if stepLimitsGrow(old, next) || sourceUseGrows(old, next) || credInputsGrow(old, next) || toolsGrow(old, next) {
		return true
	}
	if hasAgent(next) && !hasAgent(old) {
		return true
	}
	oldCron := ""
	if old != nil {
		oldCron = old.Schedule.Default
	}
	return scheduleGrows(oldCron, next.Schedule.Default)
}

// paidGrows reports whether a paid API's price or any of its caps went up:
// money the person did not agree to. A lower or equal value is not growth.
func paidGrows(old, next manifest.PaidAPI) bool {
	return next.PerMonthUSD > old.PerMonthUSD || next.PerRunRequests > old.PerRunRequests ||
		next.USDPerRequest > old.USDPerRequest || next.BackfillRequests > old.BackfillRequests
}

// toolsGrow reports whether an agent step is offered tools it was not: none,
// then the reading ones, then all (""). A step the old manifest did not have is
// growth already, by its money limit (stepLimitsGrow).
func toolsGrow(old, next *manifest.Manifest) bool {
	oldSteps := stepsByID(old)
	for _, st := range next.Steps {
		if was, known := oldSteps[st.ID]; known && toolsWider(was, st) {
			return true
		}
	}
	return false
}

// toolsWider reports that the agent step st is offered tools that was was not.
func toolsWider(was, st manifest.Step) bool {
	return st.Kind == "agent" && toolsRank(st.Tools) > toolsRank(was.Tools)
}

// toolsRank orders manifest.Step.Tools by power. An unknown word of a stored
// manifest is offered nothing by the runner, so it ranks with none.
func toolsRank(tools string) int {
	switch tools {
	case "":
		return 2
	case manifest.ToolsRead:
		return 1
	}
	return 0
}

// longestStepMinutes is how long a code step that names no limit may run
// (stepbox.MaxStepTime; a test pins that).
const longestStepMinutes = 60

// stepLimitsGrow reports whether a step may now spend more money or run longer
// than the confirmed manifest allowed. A step the old manifest did not have
// counts from zero, so a new step with a limit is growth. A code step that was
// there before and names no limit, then or now, counts as the longest.
func stepLimitsGrow(old, next *manifest.Manifest) bool {
	oldSteps := stepsByID(old)
	for _, st := range next.Steps {
		os, known := oldSteps[st.ID]
		was, now := os.Limits.Minutes, st.Limits.Minutes
		if known {
			was, now = stepMinutes(os), stepMinutes(st)
		}
		if st.Limits.USD > os.Limits.USD || now > was {
			return true
		}
	}
	return false
}

func stepMinutes(st manifest.Step) int {
	if st.Kind == "code" && st.Limits.Minutes == 0 {
		return longestStepMinutes
	}
	return st.Limits.Minutes
}

func stepsByID(m *manifest.Manifest) map[string]manifest.Step {
	out := map[string]manifest.Step{}
	if m != nil {
		for _, st := range m.Steps {
			out[st.ID] = st
		}
	}
	return out
}

// sourceUseGrows reports whether a step uses a source it did not use before: a
// source's credential and hosts reach only the steps that name it. A step is
// known by its id, so a renamed one counts from nothing.
func sourceUseGrows(old, next *manifest.Manifest) bool {
	oldSteps := stepsByID(old)
	for _, st := range next.Steps {
		had := stepUses(old, oldSteps[st.ID])
		for name := range stepUses(next, st) {
			if !had[name] {
				return true
			}
		}
	}
	return false
}

// stepUses names the sources a step of m takes.
func stepUses(m *manifest.Manifest, st manifest.Step) map[string]bool {
	uses := map[string]bool{}
	if m == nil {
		return uses
	}
	for name := range m.Sources {
		if st.Uses(name) {
			uses[name] = true
		}
	}
	return uses
}

// credInputsGrow reports whether a step that holds AWS or GitHub access has an
// input it did not have before: it acts on what it reads.
// One hop on purpose: through the state every step reaches every other, and a
// person cannot judge a prompt that shows nothing new.
func credInputsGrow(old, next *manifest.Manifest) bool {
	oldSteps := stepsByID(old)
	for _, st := range next.Steps {
		if !holdsCredential(next, st) {
			continue
		}
		had := oldSteps[st.ID].Inputs
		if slices.ContainsFunc(st.Inputs, func(in string) bool { return !slices.Contains(had, in) }) {
			return true
		}
	}
	return false
}

func holdsCredential(m *manifest.Manifest, st manifest.Step) bool {
	for name := range stepUses(m, st) {
		if src := m.Sources[name]; src.AWS != nil || src.GitHub != nil {
			return true
		}
	}
	return false
}

// scheduleGrows reports whether next fires more often than old. Only the
// minute and hour values may change without growth (a time-of-day change); a
// change of day-of-month, month or day-of-week is growth, and so is a minute
// or hour that is not a single value unless it is exactly what old had. No
// schedule (manual runs only) to a schedule is growth; a schedule that is
// dropped is not. Anything that is not a 5-field cron counts as changed when
// the text differs.
func scheduleGrows(old, next string) bool {
	old, next = strings.TrimSpace(old), strings.TrimSpace(next)
	if next == "" || old == next {
		return false
	}
	if old == "" {
		return true
	}
	of, nf := strings.Fields(old), strings.Fields(next)
	if len(of) != 5 || len(nf) != 5 {
		return true
	}
	for i := 2; i < 5; i++ {
		if of[i] != nf[i] {
			return true
		}
	}
	if _, ok := digits(nf[0], 59); !ok && nf[0] != of[0] {
		return true
	}
	if _, ok := digits(nf[1], 23); !ok && nf[1] != of[1] {
		return true
	}
	return false
}
