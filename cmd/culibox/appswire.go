package main

// The apps engine (slice E3): the instance service, the run store, the step
// box runner, the runner and the scheduler, wired from what serve already
// has. It starts after the box layer, the credential broker and the egress
// proxy, and stops before egress and the broker (shutdownSteps.StopApps and
// WaitApps).
//
// A missing dependency never stops serve and never lets a step run unfenced:
// without the egress service the runner gets no egress seam and refuses every
// step (need_unmet, R23); without the broker it gets no broker seam and
// refuses every step that uses AWS; without a box layer (where the broker runs
// for Host sessions alone) every run is refused before its claim, so nothing
// reaches docker. The web API (slice F1) gets the engine's Svc and
// Sched from serve (appsEng in main.go).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/skillruns"
	"github.com/culiops/culibox/internal/web"
)

// appsStopWait bounds how long shutdown waits for the apps engine after the
// egress drain (WaitApps). The stop itself starts before the drain, so a
// normal stop (cancel, docker rm -f of the running step boxes) is done by then;
// the bound only matters when docker hangs. It is short because the darwin
// shutdown has about 20 s in all before launchd's SIGKILL (egressDrainBound).
// Past it serve goes on: the runs are ended crashed at the next start
// (MarkOrphansCrashed) and their boxes swept, and a paid step that was not
// settled yet is charged its whole cap then (R14). A run that settles in the
// time left before the process exits clears its caps in the same write as its
// charge (store.ChargeStep), so it is never charged twice.
const appsStopWait = 5 * time.Second

// appsRetentionEvery is how often the run-folder retention runs and
// appsStepSweepEvery is how often leftover step boxes are swept.
const (
	appsRetentionEvery = 24 * time.Hour
	appsStepSweepEvery = 30 * time.Minute
	// appsIdentityWait bounds one read of the host's AWS config.
	appsIdentityWait = 2 * time.Second
)

// errNoBoxLayer refuses every run when serve has no box layer. The app's card
// shows it.
var errNoBoxLayer = &runner.Unready{Words: "apps run in boxes, and boxes do not work on this computer. Run `culibox doctor` to see why, then restart CuliBox"}

// appsProjects is what the engine reads of the projects: the live merged
// project (config seeds and the stored ones) with its bindings resolved
// against the host's current connections, in one read, and the project delete
// guard. *web.ProfileManager is the real one; GetWithBindings takes its lock
// once (a save in between cannot pair one version of the project with
// another's bindings), and it calls the delete guard with that lock held,
// which is what makes Enable's project re-check (apps.Service.Enable) close
// the delete race.
type appsProjects interface {
	GetWithBindings(name string) (config.AgentConfig, config.Bindings, bool)
	SetDeleteGuard(f func(name string) error)
	web.AppsProjects
}

// appsProjectsReadable is an error while the projects file is damaged or was
// written by a newer CuliBox. No project is then known to be gone, and one of
// config.json may lack what the person saved over it, so nothing is said of any.
func appsProjectsReadable(pj appsProjects) error {
	if err := pj.Unreadable(); err != nil {
		return fmt.Errorf("the projects file cannot be read, so CuliBox does not know this project: %w", err)
	}
	return nil
}

// appsProject is the one needs.Project adapter (R13), for the Service and the
// runner alike. It reads the project now: a project that is gone (deleted, or
// a config seed removed) is apps.ErrNoProject, so the card says so and the
// runner refuses. While the projects file cannot be read, every project is
// another error: what is not known to be gone must not look gone. Its named AWS connections are the sources (a legacy inline
// aws binding is not one), and so is its GitHub connection (appsGitHubAccess);
// the egress ceiling is the proxy's own rule
// (policyFor: unbound or egress_open is open, else egress.Effective);
// headless says whether the project's account can run an agent unattended
// (launcher.HeadlessReady: HeadlessAuth's rules as a presence check, so the
// cards and the Library's fits decrypt nothing). home is the person's home, only
// to show the skill folder as ~/…; "" from a caller that shows none of it.
func appsProject(pj appsProjects, home string, headless func(project string) error) func(string) (needs.Project, error) {
	return func(name string) (needs.Project, error) {
		if err := appsProjectsReadable(pj); err != nil {
			return needs.Project{}, err
		}
		p, bs, ok := pj.GetWithBindings(name)
		if !ok {
			return needs.Project{}, apps.ErrNoProject
		}
		out := needs.Project{Account: p.Account, SkillFolder: appsSkillFolder(p), Home: home, SkillBoxes: p.DefaultCwd != ""}
		for _, c := range bs.AWSConns {
			out.AWSConnections = append(out.AWSConnections, appsNeedsConn(c))
		}
		if bs.GitHub != nil {
			// After the project: an App is set up before a project can name it.
			out.GitHub = appsGitHubAccess(bs.GitHub, pj.GitHubAppClientIDs())
		}
		out.AccountHasToken = headless != nil && headless(name) == nil
		if !bs.Any() || bs.EgressOpen {
			out.EffectiveEgress = needs.Egress{Open: true}
		} else {
			out.EffectiveEgress = needs.Egress{Allow: egress.Effective(bs)}
		}
		return out, nil
	}
}

// appsSkillFolder is the folder of the Host whose past conversations are a
// project's: the repository it copies, else its default folder; "" for none.
// Never the copy: a box writes there. The summary a person confirms, its hash
// and the records collected are all of this one folder.
func appsSkillFolder(p config.AgentConfig) string {
	dir := cmp.Or(p.CloneOf, p.DefaultCwd)
	if !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Clean(dir)
}

// appsSkillProject is what skillruns is told of a project, read from the config
// now: the one for the step's input and the picker's list alike.
func appsSkillProject(d appsDeps) func(name string) (skillruns.Project, error) {
	var keyFor func(workspace, account, profile string) string
	if d.layer != nil && d.layer.boxes != nil {
		keyFor = d.layer.boxes.ConversationsKeyFor
	}
	var other func(string) string
	if d.canonical != nil {
		other = otherAccountName(d.canonical)
	}
	return func(name string) (skillruns.Project, error) {
		if err := appsProjectsReadable(d.projects); err != nil {
			return skillruns.Project{}, err
		}
		p, _, ok := d.projects.GetWithBindings(name)
		if !ok {
			return skillruns.Project{}, apps.ErrNoProject
		}
		out := skillruns.Project{Name: name, Folder: appsSkillFolder(p)}
		// What a box's work comes home into, of whatever project: by it the
		// texts a box can write are marked.
		for _, o := range d.projects.All() {
			if o.CloneOf != "" {
				out.CopiedFrom = append(out.CopiedFrom, o.CloneOf)
			}
		}
		if keyFor != nil {
			var accounts []string
			if d.accounts != nil {
				accounts = d.accounts()
			}
			// Its boxes start in the default folder: the copy, for a project
			// that works on one.
			out.BoxKeys = skillruns.ConversationKeys(keyFor, p.DefaultCwd, name, accounts, other)
		}
		return out, nil
	}
}

// accountNames is the names of the agent accounts, as list gives them now.
func accountNames(list func() []account.Resolved) func() []string {
	return func() []string {
		var out []string
		for _, a := range list() {
			out = append(out, a.Name)
		}
		return out
	}
}

// appsSkillWhose is whose a skill is, as an app is told it. Only a Library skill
// that is a copy from this machine has a source the person edits; any other
// entry, and one the Library cannot be asked about, is told as a plugin's, so
// that a suggestion becomes a rule of the project.
func appsSkillWhose(d appsDeps, name, whose string) string {
	if whose != skillruns.WhoseLibrary {
		return whose
	}
	// The entry's name is what follows the plugin's in "<plugin>:<skill>".
	_, skill, _ := strings.Cut(name, ":")
	if d.libraryCopy != nil && d.libraryCopy(skill) {
		return whose
	}
	return skillruns.WhosePlugin
}

// appsLibraryEntries is what appsCopyOf asks of the Library's store.
type appsLibraryEntries interface {
	LoadErr() error
	Get(library.Kind, string) (library.Entry, bool)
}

// appsLibraryCopy is appsDeps.libraryCopy for the Library's store; nil when the
// Library is off.
func appsLibraryCopy(st *library.Store) func(string) bool {
	if st == nil {
		return nil
	}
	return appsCopyOf(st)
}

// appsCopyOf says whether the Library's skill of that name is a copy from this
// machine. A list that was not read whole answers no.
func appsCopyOf(lib appsLibraryEntries) func(string) bool {
	return func(name string) bool {
		if lib.LoadErr() != nil {
			return false
		}
		e, ok := lib.Get(library.KindSkill, name)
		return ok && e.Source.Type == library.SourceHost
	}
}

// appsLibrarySource is appsDeps.librarySource for the Library's store; nil when
// the Library is off.
func appsLibrarySource(st *library.Store) func(bool, string) (string, bool) {
	if st == nil {
		return nil
	}
	return appsSourceOf(st)
}

// appsSourceOf says where the Library's entry of a skill, or (plugin) of a
// plugin, was made from, as skillruns.Collector.LibrarySource asks it: the path
// on this machine of a copy from here, "" for one of a repository or shipped
// with CuliBox. Anything else, and a list that was not read whole, is not known.
func appsSourceOf(lib appsLibraryEntries) func(bool, string) (string, bool) {
	return func(plugin bool, name string) (string, bool) {
		kind := library.KindSkill
		if plugin {
			kind = library.KindPlugin
		}
		if lib.LoadErr() != nil {
			return "", false
		}
		e, ok := lib.Get(kind, name)
		switch {
		case !ok:
			return "", false
		case e.Origin == library.OriginShipped || e.Source.Type == "git":
			return "", true
		case e.Source.Type == library.SourceHost:
			return e.Source.Path, e.Source.Path != ""
		}
		return "", false
	}
}

// appsReadTime is what a step's reading of past runs may take. Nobody waits for it, and a month of conversations takes
// over a minute on a busy machine. The skills picker, which a person waits for, keeps the collector's default. A variable so that a test can lower it.
var appsReadTime = 5 * time.Minute

// appsSkillRuns is the runner's collector of past skill runs
// (runner.Config.SkillRuns). It says which folder of the Host it read.
func appsSkillRuns(d appsDeps) func(context.Context, string, []string) (skillruns.Input, string, error) {
	project := appsSkillProject(d)
	c := skillruns.Collector{Home: d.home, DataDir: d.dataDir, LibrarySource: d.librarySource,
		Clock: skillruns.Limits{Time: appsReadTime}}
	return func(ctx context.Context, name string, skills []string) (skillruns.Input, string, error) {
		p, err := project(name)
		if err != nil {
			return skillruns.Input{}, "", err
		}
		in, err := c.Collect(ctx, p, skills)
		for i, s := range in.Skills {
			in.Skills[i].Whose = appsSkillWhose(d, s.Name, s.Whose)
		}
		return in, p.Folder, err
	}
}

// appsSeenSkills is the list the skills picker offers (web.AppsEngine.Skills).
// The web shows and logs nothing of an error, so its class is logged here.
func appsSeenSkills(d appsDeps) func(context.Context, string) ([]web.AppSkill, []string, error) {
	project := appsSkillProject(d)
	c := skillruns.Collector{Home: d.home, DataDir: d.dataDir}
	return func(ctx context.Context, name string) ([]web.AppSkill, []string, error) {
		var seen []skillruns.SeenSkill
		var notRead []string
		p, err := project(name)
		if err == nil {
			// The unmet need's words: an empty list alone would read as no runs.
			if cfg, _, ok := d.projects.GetWithBindings(name); ok && cfg.DefaultCwd == "" && p.Folder == "" {
				return []web.AppSkill{}, []string{needs.NoFolderText}, nil
			}
			seen, notRead, err = c.Seen(ctx, p)
		}
		if err != nil {
			if d.logf != nil {
				d.logf("apps: your past runs could not be read: %s", runner.SkillRunsErrClass(err))
			}
			return nil, nil, err
		}
		out := make([]web.AppSkill, len(seen))
		for i, s := range seen {
			out[i] = web.AppSkill{Name: s.Name, Whose: appsSkillWhose(d, s.Name, s.Whose), Place: s.Place, Runs: s.Runs}
		}
		return out, notRead, nil
	}
}

// appsFindSkill is what writes a skill on the person's click (web.AppsEngine.FindSkill): the collector's finder, over
// the project as the config has it now, with the errors the page words for itself. A skill of neither the project nor
// the person (a Library's, a plugin's) is not one it finds.
func appsFindSkill(d appsDeps) func(context.Context, string, string, string, []string) (web.SkillFile, error) {
	project := appsSkillProject(d)
	c := skillruns.Collector{Home: d.home, DataDir: d.dataDir}
	return func(ctx context.Context, name, skill, whose string, accept []string) (web.SkillFile, error) {
		p, err := project(name)
		if err != nil {
			return nil, err
		}
		f, err := c.FindSkill(ctx, p, skill, whose, accept)
		if err != nil {
			return nil, appsSkillErr(err)
		}
		return appsSkillFile{f}, nil
	}
}

// appsSkillErr is an error of skillruns' finder as the web layer knows it. Any other says nothing of the skill and
// stays as it is.
func appsSkillErr(err error) error {
	switch {
	case errors.Is(err, skillruns.ErrSkillChanged):
		return web.ErrSkillChanged
	case errors.Is(err, skillruns.ErrSkillTwice):
		return web.ErrSkillTwice
	case errors.Is(err, skillruns.ErrSkillReadOnly):
		return web.ErrSkillReadOnly
	case errors.Is(err, skillruns.ErrSkillTooLong):
		return web.ErrSkillTooLong
	case errors.Is(err, skillruns.ErrSkillNotWritable):
		return web.ErrSkillCopyOnly
	}
	return err
}

// appsSkillFile is a found skill's file as web.SkillFile.
type appsSkillFile struct{ f *skillruns.SkillFile }

func (s appsSkillFile) Text() string             { return s.f.Text }
func (s appsSkillFile) SHA() string              { return s.f.SHA }
func (s appsSkillFile) Place() string            { return s.f.Place }
func (s appsSkillFile) PathSHA() string          { return s.f.PathSHA }
func (s appsSkillFile) Close() error             { return s.f.Close() }
func (s appsSkillFile) Writes(text string) error { return appsSkillErr(s.f.Writes(text)) }

func (s appsSkillFile) Replace(text string) (string, error) {
	sha, err := s.f.Replace(text)
	return sha, appsSkillErr(err)
}

// appsNeedsConn is one connection as needs sees it. AccountID is
// runner.ConnAccount's, the derivation the step grant compares with (N1): any
// other one would refuse every AWS step. "" when it cannot be read; for an
// sso_direct connection (its account comes from the host's AWS config) that
// is AccountUnknown too, which needs turns into an unmet with its own words.
// The full-access acknowledgement's digest is set only for sso_direct (D4).
// Identity is who the connection signs in as: the role it assumes, or the
// person's permission set, read from the host's AWS config too; "" when it
// cannot be read, and then nothing is approved over it.
func appsNeedsConn(c config.AWSConnection) needs.AWSConn {
	n := needs.AWSConn{Name: c.Name, Kind: needs.KindAssumeRole, Region: c.Region}
	if c.SSODirect() {
		n.Kind = needs.KindSSODirect
		if c.FullAccessAck != nil {
			n.FullAccessAck = c.FullAccessAck.Digest()
		}
		ctx, cancel := context.WithTimeout(context.Background(), appsIdentityWait)
		defer cancel()
		if id, err := broker.SSOIdentityOf(ctx, c.SourceProfile); err == nil {
			n.Identity = id
		}
	} else {
		n.Identity = c.RoleARN
	}
	id, err := runner.ConnAccount(c)
	switch {
	case err == nil:
		n.AccountID = id
	case c.SSODirect():
		n.AccountUnknown = true
	}
	return n
}

// appsConns is the broker seam's reader of a project's named AWS connections,
// from the live config.
func appsConns(pj appsProjects) func(string) ([]config.AWSConnection, error) {
	return func(name string) ([]config.AWSConnection, error) {
		if err := appsProjectsReadable(pj); err != nil {
			return nil, err
		}
		_, bs, ok := pj.GetWithBindings(name)
		if !ok {
			return nil, apps.ErrNoProject
		}
		return bs.AWSConns, nil
	}
}

// appsStepOptions are the step box runner's options: the box layer's docker,
// image (the one stepVerify probes with), caps, memory, runtime and trust
// bundle, and its state root, spelled exactly as the broker's (on macOS the
// symlink-resolved VM root), so a step's broker mounts lie under it. The
// network comes per step from the egress seam. Without a box layer there are
// no step boxes (startApps refuses every run).
func appsStepOptions(l *boxLayer, eg *egressService, cfg config.Config) stepbox.Options {
	o := stepbox.Options{Instance: cfg.BoxInstance(), PidsLimit: cfg.BoxPidsLimit, TmpSize: cfg.BoxTmpSize, CPUs: cfg.BoxCPUs}
	o.DockerBin, o.DockerArgs, o.Image, o.DataDir = l.dockerBin, l.dockerArgs, l.image, l.stateRoot
	o.MemoryCap, o.Runtime, o.CABundle = l.boxes.MemoryCap, l.boxes.Runtime, l.boxes.CABundle
	if eg != nil {
		o.AddHosts = l.boxEgress(eg.Svc).AddHosts
	}
	return o
}

// appsEgress is the runner's egress seam: the egress service, its audit (the
// tunnel counts) and the box layer's containment check for step boxes. nil
// without either, and then every step is refused.
func appsEgress(l *boxLayer, eg *egressService) runner.StepEgress {
	if l == nil || eg == nil {
		return nil
	}
	return runner.NewServiceEgress(eg.Svc, eg.Audit, l.stepVerify(eg.Svc, l.boxEgress(eg.Svc).AddHosts))
}

// appsBroker is the runner's broker seam, nil when the broker is not running:
// then every step that uses AWS or GitHub is refused. scoped is the setting
// apps_scoped_sso.
func appsBroker(b *brokerService, pj appsProjects, scoped bool) runner.StepBroker {
	if b == nil {
		return nil
	}
	return runner.NewServiceBroker(b.Hooks, appsConns(pj), scoped)
}

// appsDeps are what serve hands the engine. layer, egress and broker are nil
// when they did not start.
type appsDeps struct {
	cfg      config.Config
	dataDir  string // the data root: apps.db and the instance folders
	layer    *boxLayer
	egress   *egressService
	broker   *brokerService
	projects appsProjects
	headless func(project string) error // launcher.HeadlessReady: a presence check, nothing decrypted
	// home is the person's home: the records of past skill runs are read under
	// it, and a summary shows a folder under it as ~/….
	home string
	// libraryCopy says whether the Library's skill of that name is a copy from
	// this machine (appsLibraryCopy); nil = it cannot be asked.
	libraryCopy func(name string) bool
	// librarySource says where a Library copy was made from
	// (appsLibrarySource); nil = it cannot be asked.
	librarySource func(plugin bool, name string) (string, bool)
	// accounts names the agent accounts (account.Store.List); nil = none named.
	accounts func() []string
	// canonical is account.Store.Canonical, for the account the summary shows;
	// nil = the name as stored.
	canonical func(name string) string
	auth      runner.AgentAuth // the launcher
	audit     apps.Recorder
	catalog   *catalog.Catalog
	logf      func(string, ...any)
	// opens is the session layer's side of Open session (*session.Manager): the
	// live ones the sweep must not take, and the ending of them at a stop. nil
	// = no session layer (tests): none is live, and none is ended.
	opens appOpens
	// now is the clock of the approvals; nil = time.Now (the fixture has its own).
	now func() time.Time
	// sessions starts and ends an Open session (*session.Manager); nil = the
	// page cannot offer Open session.
	sessions openSessions
	// unattended is the apps' own sign-in (unattendedwire.go); nil = every app
	// signs in as its project's connection does, and nothing is checked weekly.
	unattended *unattendedWire
	// ticker makes the periodic passes' tickers (tests); nil = time.NewTicker.
	ticker func(time.Duration) (<-chan time.Time, func())
}

// appsParts are the configs the engine is built from (tests read them).
type appsParts struct {
	svc   apps.Config
	steps stepbox.Options // zero without a box layer
	run   runner.Config   // Box, Store, BeforeStep and GitHubRepos are set by startApps
}

func appsWiring(d appsDeps) appsParts {
	stored := appsProject(d.projects, d.home, d.headless)
	project := func(name string) (needs.Project, error) {
		out, err := stored(name)
		out.OnDefault = err == nil && d.canonical != nil && d.canonical(out.Account) == account.Default
		return out, err
	}
	var p appsParts
	p.svc = apps.Config{Catalog: d.catalog, DataDir: d.dataDir, Audit: d.audit, Project: project, Signer: d.unattended.signer(project),
		AppRole: d.unattended.role, Now: d.now}
	if d.layer != nil {
		p.steps = appsStepOptions(d.layer, d.egress, d.cfg)
	}
	p.run = runner.Config{
		Auth:    d.auth,
		Egress:  appsEgress(d.layer, d.egress),
		Broker:  appsBroker(d.broker, d.projects, d.cfg.AppsScopedSSO),
		App:     d.catalog.Get,
		Project: project,
		Audit:   d.audit,
		DataDir: d.dataDir,
		// The records of past skill runs, for the step whose source asks.
		SkillRuns: appsSkillRuns(d),
	}
	if d.layer != nil {
		p.run.Ready = appsReady(d.layer.appsPrepare, d.layer.vmOffByHand, d.logf)
	}
	return p
}

// appsApprovalLive is the live half of the scheduler's E5 gate (plan §8
// amendment A2; apps.LiveApproval): the live needs hash, what the app may do
// now, its newest approval record, and the words of an sso_direct account that
// cannot be read. It reads the project through the
// one adapter (R13) but without the headless token check (the token is in no
// needs hash; it only decides an unmet need, which the runner checks
// itself). It reads the live project and its bindings (in memory) and, for an
// sso_direct connection, its account from the host's AWS config files: local,
// no network, and only from regular files of a bounded size
// (awshost.CheckedSharedFiles), so a FIFO there is an unread account, not a
// hang. The scheduler calls it without its lock; apps.ApprovalDecision, the
// gate itself, only compares under it.
func appsApprovalLive(pj appsProjects, un *unattendedWire, latest func(instanceID string) (permission.Request, error), now func() time.Time) func(store.Instance) apps.Live {
	project := appsProject(pj, "", nil)
	if now == nil {
		now = time.Now
	}
	return apps.LiveApproval(project, un.signer(project), latest, now)
}

// appsScheduleConfig is the scheduler's config. Resume is the new-month end of
// a budget_ceiling pause: without it that pause only ends by a raise.
func appsScheduleConfig(st *store.Store, rn schedule.Runner, svc *apps.Service, d appsDeps) schedule.Config {
	return schedule.Config{
		Store:  st,
		Runner: rn,
		App:    d.catalog.Get,
		Resume: svc.ResumeIfNewMonth,
		Audit:  d.audit,
		Live:   appsApprovalLive(d.projects, d.unattended, st.LatestRequest, d.now),
		Gate:   apps.ApprovalDecision,
		// Once a minute the approvals whose end came are ended, and before a
		// trial the project is compared with what the person confirmed.
		Tick:        svc.Tick,
		BeforeTrial: svc.BeforeTrial,
		OwnRole:     svc.OwnRoleTrouble,
		// The sign-in ahead of a slot (E4): the lead time is the setting, the
		// connections are the instance's own from the live project, and the
		// renew is the SDK's refresh of the host's cached SSO token.
		SignInLead:  d.cfg.AppsSignInLead(),
		SignInConns: appsSignInConns(appsProject(d.projects, "", d.headless), appsConns(d.projects), st.LatestRequest),
		SignInRenew: func(ctx context.Context, c config.AWSConnection) error {
			return broker.RenewSSO(ctx, c.SourceProfile)
		},
	}
}

// appsSignInConns returns the AWS connections an instance's next run uses: the
// ones its confirmed choices bind (needs.ResolveConfirmedAcked, as the runner
// resolves them), read from the live project and its live connections, but not
// those its approval (latest) opens with the app's own role: a sign-in changes
// nothing for them, whether that works now or not. A project that is gone is
// apps.ErrNoProject.
func appsSignInConns(project func(string) (needs.Project, error), conns func(string) ([]config.AWSConnection, error),
	latest func(instanceID string) (permission.Request, error)) func(store.Instance) ([]config.AWSConnection, error) {
	return func(in store.Instance) ([]config.AWSConnection, error) {
		m, err := apps.ConfirmedManifest(in)
		if err != nil {
			return nil, err
		}
		p, err := project(in.Project)
		if err != nil {
			return nil, err
		}
		res, _, err := apps.LiveNeeds(m, p, in)
		if err != nil {
			return nil, err
		}
		all, err := conns(in.Project)
		if err != nil {
			return nil, err
		}
		var record *permission.Power // one that cannot be read leaves nothing out
		if r, err := latest(in.ID); err == nil {
			record = &r.Power
		}
		var out []config.AWSConnection
		for _, st := range res.Sources {
			if !st.On || !st.AWS || apps.SignsAsOwnRole(record, st.Connection) {
				continue
			}
			if c, ok := config.AWSConnByName(all, st.Connection); ok && !slices.ContainsFunc(out, func(o config.AWSConnection) bool { return o.Name == c.Name }) {
				out = append(out, c)
			}
		}
		return out, nil
	}
}

// appsWeb is the apps API's view of the engine (slice F1): its handles (nil
// when the store could not be opened, and then every apps endpoint answers
// "apps unavailable"), the one project adapter with the headless token read
// (R13; the card's problems), the finder that a skill is written with, the VM-off mark (F5), the credential rows of
// the step principals (mints, broker.Audit.StepRows), the names of the
// connections that sign in through IAM Identity Center (founder F2 line), and the
// projects themselves for the GitHub presses.
func appsWeb(e *appsEngine, mints func(actor string, sessions []string, limit int) ([]broker.Row, error)) *web.AppsEngine {
	if e == nil {
		return &web.AppsEngine{}
	}
	d := e.deps
	w := &web.AppsEngine{DataDir: d.dataDir, Audit: d.audit, Project: appsProject(d.projects, d.home, d.headless),
		StepMints: mints, SSOConns: appsSSOConns(appsConns(d.projects), broker.SignInOfConn),
		Projects: d.projects, ReposElsewhere: webReposElsewhere, Skills: appsSeenSkills(d), FindSkill: appsFindSkill(d)}
	w.Svc, w.Sched, w.VMOffByHand = e.Svc, e.Sched, e.VMOffByHand
	if e.Svc != nil {
		w.Store = e.Store
	}
	if e.openWired() {
		w.OpenSession = e.openSession // the page offers Open session only when it can start
	}
	if appsFixture != nil {
		appsFixture.Web(w) // nil in every normal build (appsfixture_hook.go)
	}
	return w
}

// appsSSOReadTimeout bounds one connection's local sign-in read for the card.
const appsSSOReadTimeout = 2 * time.Second

// appsSSOConns names, of the given connections of a project, those that sign
// in through IAM Identity Center: every sso_direct one, and an assume_role
// one whose source profile is an SSO one (a local read of the host's AWS
// files, no network), each read on the request's context (ctx) and bounded
// by appsSSOReadTimeout. A connection the project does not have is left out.
func appsSSOConns(conns func(string) ([]config.AWSConnection, error), signIn func(context.Context, config.AWSConnection, time.Time) broker.SignIn) func(context.Context, string, []string) []string {
	return func(rctx context.Context, project string, names []string) []string {
		all, err := conns(project)
		if err != nil {
			return nil
		}
		out := []string{}
		for _, n := range names {
			c, ok := config.AWSConnByName(all, n)
			if !ok {
				continue
			}
			if c.SSODirect() {
				out = append(out, n)
				continue
			}
			ctx, cancel := context.WithTimeout(rctx, appsSSOReadTimeout)
			st := signIn(ctx, c, time.Now())
			cancel()
			switch st.State {
			case broker.SignInNotSSO, broker.SignInNoProfile, broker.SignInUnknown:
			default:
				out = append(out, n)
			}
		}
		return out
	}
}

// appsEngine is the running engine. Svc and Sched are what the web API
// (slice F1) uses; Sched is nil when the store is read-only (a newer
// CuliBox's) or nothing could be built. A nil engine stops as a no-op.
type appsEngine struct {
	Store *store.Store
	Svc   *apps.Service
	Sched *schedule.Scheduler

	runner schedule.Runner
	logf   func(string, ...any)
	// deps is what startApps was handed; appsWeb builds the web API from it.
	deps appsDeps
	// vmOff is the box layer's vmOffByHand (VMOffByHand); nil without one.
	vmOff  func(context.Context) bool
	closed atomic.Bool // Wait closed the store
	ticker func(time.Duration) (<-chan time.Time, func())
	cancel context.CancelFunc // the background passes
	bg     sync.WaitGroup
	once   sync.Once
	done   chan struct{} // closed when the scheduler and the passes returned

	// opens ends the Open sessions at a stop; the gate keeps a new one from
	// starting once the stop has begun (withOpenAdmitted, endOpens).
	opens       appOpens
	openMu      sync.Mutex
	openStopped bool
	openFlight  sync.WaitGroup // admitted opens not yet done
	openWait    time.Duration  // how long endOpens waits for them; 0 = appsStopWait

	// The seam that starts an Open session (appsopenseam.go): the runner's
	// part, the session layer, the open folder's disk watch, and the limits it
	// starts for each session (openGo counts their goroutines). openMax is the
	// time limit (0 = stepbox.OpenMaxTime). nil parts = no seam: the page is
	// never told it may offer Open session.
	openPrep openPrepare
	// openReady readies the box layer before an Open session is prepared (the run's
	// Config.Ready: appsReady over the layer's prepare); nil without a box layer.
	openReady func(ctx context.Context, in store.Instance, trigger string) error
	openSess  openSessions
	openDisk  openDiskWatch
	openMax   time.Duration
	openGo    sync.WaitGroup
}

// startApps opens the apps store and starts the engine. Before the scheduler
// starts, runs a stopped CuliBox left running are ended failed/crash (a
// running row would refuse every new claim of its instance), the instances
// are compared with the catalog, and the project delete guard is installed.
// The run retention runs at start and daily. It never fails serve: a store
// that cannot be opened leaves an engine with no service, whose delete guard
// refuses every project delete with the reason (whether a project has apps
// cannot be read).
func startApps(d appsDeps) *appsEngine {
	if appsFixture != nil {
		appsFixture.Deps(&d) // nil in every normal build (appsfixture_hook.go)
	}
	logf := d.logf
	e := &appsEngine{logf: logf, done: make(chan struct{}), ticker: d.ticker, deps: d, opens: d.opens}
	if d.sessions != nil {
		e.openSess = d.sessions
	}
	if e.ticker == nil {
		e.ticker = func(p time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(p)
			return t.C, t.Stop
		}
	}
	db := filepath.Join(d.dataDir, "apps", "apps.db")
	st, err := store.Open(db)
	newer := errors.Is(err, datacompat.ErrNewer)
	if err != nil && !newer {
		logf("apps: the apps store cannot be opened (%v); apps do not run and projects cannot be deleted until it is fixed", err)
		// The fix named covers a file CuliBox cannot read or write and a
		// store an earlier build made (ErrMissingColumns). Moving a store
		// aside is safe: the next start makes one with a new id, and
		// sweepAppFolders never removes a folder made under another store.
		d.projects.SetDeleteGuard(func(string) error {
			return fmt.Errorf("the apps store cannot be read (%v), so whether this project has apps is not known; nothing was deleted. Check that %s is a file CuliBox can read and write; if the error says it lacks columns, stop CuliBox and move it aside with its -wal and -shm files. Then restart CuliBox", err, db)
		})
		sweepOpensWithoutStore(d)
		close(e.done)
		return e
	}
	e.Store = st
	if d.layer != nil {
		e.vmOff = d.layer.vmOffByHand
	}
	parts := appsWiring(d)
	parts.svc.Store = st
	e.Svc = apps.New(parts.svc)
	d.unattended.use(e.Svc, d.projects)
	// What every credential of a step, and every start of one, is checked against:
	// installed before anything can start a run. Without it both are refused.
	if d.broker != nil {
		d.broker.Hooks.B.SetApprovals(e.Svc.Approvals())
	}
	parts.run.BeforeStep = e.Svc.BeforeStep
	parts.run.GitHubRepos = appsGitHubRepos(d.projects, st, e.Svc.Live, logf)
	d.projects.SetDeleteGuard(e.Svc.CheckProjectDelete)
	if newer {
		logf("apps: %v; apps are shown but do not run", err)
		sweepOpensWithoutStore(d)
		close(e.done)
		return e
	}
	if o, err := st.MarkOrphansCrashedReport(time.Now()); err != nil {
		logf("apps: ending the runs a stopped CuliBox left running: %v", err)
	} else {
		if o.Ended > 0 {
			logf("apps: %d run(s) a stopped CuliBox left running ended as crashed", o.Ended)
		}
		// An interrupted paid step whose caps could not be read: its
		// instance waits for the person's confirm (fail closed).
		for _, id := range o.Paused {
			logf("apps: instance %s paused: %s", id, store.ReasonPaidCapsUnreadable)
			if err := e.Svc.RecordOrphanPause(id); err != nil {
				logf("apps: the app_paused row of instance %s could not be written: %v", id, err)
			}
		}
		// One that was paused already is not paused again, but the spend
		// it could not count stays on record when that pause ends by itself.
		// One whose instance row is gone has no app to pause or record on.
		for _, id := range o.Unreadable {
			if slices.Contains(o.Paused, id) {
				continue
			}
			const uncounted = "apps: instance %s: a paid step cut off when CuliBox stopped had limits that could not be read from apps.db, so what it spent is not counted"
			err := e.Svc.RecordUncountedSpend(id)
			if errors.Is(err, store.ErrNotFound) {
				logf(uncounted+"; the app instance is no longer in apps.db, so there is no app to pause or record it on", id)
				continue
			}
			logf(uncounted+" (the app was paused already)", id)
			if err != nil {
				logf("apps: the app_paid_uncounted row of instance %s could not be written: %v", id, err)
			}
		}
	}
	// A change of how the apps sign in that was cut off is finished or undone
	// before anything compares the approvals with it.
	d.unattended.recover(logf)
	// The approval records first follow what an older CuliBox did on this store:
	// a new app version is then judged by the record that is right.
	if err := e.Svc.Reconcile(); err != nil {
		logf("apps: comparing the approvals with the app instances: %v", err)
	}
	if err := e.Svc.OnCatalogLoad(); err != nil {
		logf("apps: comparing the app instances with the catalog: %v", err)
	}
	var sb *stepbox.Runner
	switch {
	case d.layer == nil:
		// No containment: every run is refused before its claim, and each
		// slot gets its row with the reason.
		e.runner = refusingRunner{err: errNoBoxLayer}
	default:
		sb, err = stepbox.New(parts.steps)
		if err != nil {
			// Only a config the box layer refused too (a bad tmp size).
			logf("apps: step boxes cannot run: %v", err)
			e.runner = refusingRunner{err: fmt.Errorf("step boxes cannot run: %w", err)}
			sb = nil
		} else {
			parts.run.Box, parts.run.Store = sb, st
			rn := runner.New(parts.run)
			e.runner = rn
			// Open session runs over the same step box runner, the real one
			// (a box layer without OpenArgs would refuse every open).
			e.openPrep, e.openDisk, e.openReady = realPrepare(rn), sb.WatchOpenDisk, parts.run.Ready
		}
	}
	// Leftovers of a CuliBox that stopped mid-run, before any new run can make
	// its own: step folders of runs not running, step socket dirs no step box
	// holds, instance folders with no row.
	if sb != nil {
		// A VM folder apply ends the step boxes: it names the runs in progress.
		d.layer.setAppRuns(e.runningNames)
		sweepAppSteps(st, sb, logf)
		// The boxes and copies of Open sessions a crash left (mgr.Reconcile
		// has dropped every session of the last process by now).
		sweepAppOpens(context.Background(), sb, d.opens, logf)
		cli := d.layer.cli
		sweepStepSockets(d.layer.stateRoot, func(ctx context.Context) ([]box.BoxInfo, error) {
			return cli.ListBoxes(ctx, stepbox.LabelStep)
		}, logf)
	}
	sweepAppFolders(d.dataDir, st, logf)
	sc := appsScheduleConfig(st, e.runner, e.Svc, d)
	if appsFixture != nil {
		appsFixture.Sched(&sc)
	}
	e.Sched = schedule.New(sc)
	if appsFixture != nil {
		// The fixture world: seeded, never started. No slot, pass or run happens.
		// Begin ends it (Sched is set), and that closes e.done. A data folder
		// that is not a fixture home, and the catalog mode (which swaps only the
		// catalog), are not seeded and start as normal.
		engaged, err := appsFixture.Seed(e)
		if err != nil {
			logf("apps fixture: %v", err)
		}
		if engaged {
			return e
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	if sb != nil {
		// Step boxes left by a crash: this instance's, by label, at start and
		// then periodically (a running orphan goes only once it is older than
		// twice the longest step limit, so a boot-only sweep would miss it).
		var said, saidOpen logOnChange
		e.bg.Add(1)
		go func() {
			defer e.bg.Done()
			e.every(ctx, appsStepSweepEvery, func() { sweepAppBoxes(ctx, sb, &said, &saidOpen, logf) })
		}()
	}
	days := d.cfg.AppsRetentionDays()
	e.bg.Add(1)
	go func() {
		defer e.bg.Done()
		e.every(ctx, appsRetentionEvery, func() { e.retention(ctx, st, d.dataDir, days) })
	}()
	if d.unattended != nil {
		e.bg.Add(1)
		go func() {
			defer e.bg.Done()
			e.every(ctx, unattendedRecheckEvery, func() { d.unattended.recheck(ctx, logf) })
		}()
	}
	e.Sched.Start()
	return e
}

// sweepOpensWithoutStore is the boot sweep of Open session boxes and copies for
// an engine that has no working store (it cannot be opened, or a newer CuliBox
// made it): the sweep reads only docker and the data folder, so a box a crash
// left, which holds the agent account's token in its environment, does not
// wait until the store is fixed. Nothing else of the engine runs.
func sweepOpensWithoutStore(d appsDeps) {
	if d.layer == nil {
		return
	}
	sb, err := stepbox.New(appsStepOptions(d.layer, d.egress, d.cfg))
	if err != nil {
		d.logf("apps: the Open session boxes a stopped CuliBox left cannot be swept: %v", err)
		return
	}
	sweepAppOpens(context.Background(), sb, d.opens, d.logf)
}

// every runs pass now and then every period until ctx ends.
func (e *appsEngine) every(ctx context.Context, period time.Duration, pass func()) {
	pass()
	c, stop := e.ticker(period)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c:
			pass()
		}
	}
}

// retention is one run-folder retention pass (days 0 keeps every folder).
func (e *appsEngine) retention(ctx context.Context, st *store.Store, dataDir string, days int) {
	if days <= 0 {
		return
	}
	res, err := apps.SweepRetention(ctx, apps.RetentionConfig{Store: st, DataDir: dataDir, Days: days})
	if err != nil && ctx.Err() != nil {
		return // shutdown; the rest goes on the next start
	}
	if err != nil {
		e.logf("apps: run retention removed %d folder(s), then: %v", res.Folders, err)
	} else if res.Folders > 0 || res.Refused > 0 {
		e.logf("apps: run retention removed %d run folder(s) older than %s (%d row(s) with an id this build never makes left alone)", res.Folders, retentionDays(days), res.Refused)
	}
}

// Begin stops the engine without waiting: when it returns no run starts any
// more (the scheduler is halted, a Run now is refused) and the running runs
// and the background passes are cancelled; what they still do is waited for
// in a goroutine (Wait). Safe to call more than once. It also stops new Open
// sessions (withOpenAdmitted refuses from the moment Begin returns), and the goroutine
// ends the live ones (endOpens) before Wait reports the engine stopped, so they
// are gone before egress stops.
func (e *appsEngine) Begin() {
	if e == nil {
		return
	}
	e.once.Do(func() {
		// First, no new Open session; then (in the goroutine, once the ones
		// being started are done) the live ones are ended.
		e.openMu.Lock()
		e.openStopped = true
		e.openMu.Unlock()
		if e.Sched == nil && e.cancel == nil {
			return // done is closed already
		}
		if e.Sched != nil {
			e.Sched.Halt()
		}
		if e.cancel != nil {
			e.cancel()
		}
		go func() {
			defer close(e.done)
			var ending sync.WaitGroup
			ending.Go(e.endOpens)
			if e.Sched != nil {
				e.Sched.Stop()
			}
			e.bg.Wait()
			ending.Wait()
		}()
	})
}

// Wait waits up to bound for what Begin started, then closes the store. Past
// the bound the store stays open (a run may still write its end) and serve
// goes on; the next start ends what is left.
func (e *appsEngine) Wait(bound time.Duration) {
	if e == nil {
		return
	}
	select {
	case <-e.done:
	case <-time.After(bound):
		e.logf("apps: the engine did not stop within %s; its runs are ended at the next start", bound)
		return
	}
	if e.Store != nil {
		e.closed.Store(true)
		_ = e.Store.Close()
	}
}

// runningNames names the runs in progress, as a VM restart's confirm and
// audit row list what it ends: "app step <project>/<app>/<step>", or "app run
// <project>/<app>" between two steps. A store that cannot be read is named
// too, never taken for "nothing runs"; a stopped engine names none.
func (e *appsEngine) runningNames() []string {
	runs, err := e.Store.RunningRuns()
	if err != nil {
		if e.closed.Load() {
			return nil // stopped: the store is closed
		}
		return []string{"app runs (the apps store cannot be read)"}
	}
	var out []string
	for _, r := range runs {
		name := "app run " + r.InstanceID
		if in, err := e.Store.GetInstance(r.InstanceID); err == nil {
			name = "app run " + in.Project + "/" + in.App
		}
		steps, _ := e.Store.ListSteps(r.ID)
		for i := len(steps) - 1; i >= 0; i-- {
			if steps[i].State == store.StateRunning {
				name = "app step " + strings.TrimPrefix(name, "app run ") + "/" + steps[i].Step
				break
			}
		}
		out = append(out, name)
	}
	return out
}

// refusingRunner refuses every run before its claim (the scheduler records a
// skipped row with the reason).
type refusingRunner struct{ err error }

func (r refusingRunner) Run(context.Context, runner.Request) (store.Run, error) {
	return store.Run{}, r.err
}

// appsSocketListWait bounds the docker listing the socket dir sweep asks for.
const appsSocketListWait = 10 * time.Second

// sweepAppSteps removes the step folders (<state>/boxstate/.appsteps/<run>) of
// every run that is not running, through the step box runner (an os.Root on
// boxstate, with a chmod pass first, so neither a planted link nor a folder a
// step made unreadable stops or redirects it). Run ids come from
// LeftoverRuns (16 hex, real folders only).
func sweepAppSteps(st *store.Store, sb *stepbox.Runner, logf func(string, ...any)) {
	ids, err := sb.LeftoverRuns()
	if err != nil {
		logf("apps: listing leftover step folders: %v", err)
		return
	}
	n := 0
	for _, id := range ids {
		r, err := st.GetRun(id)
		switch {
		case err == nil && r.State == store.StateRunning:
			continue
		case err != nil && !errors.Is(err, store.ErrNotFound):
			logf("apps: leftover step folder of run %s kept: %v", id, err)
			continue
		}
		if err := sb.RemoveRun(id); err != nil {
			logf("apps: removing the leftover step folder of run %s: %v", id, err)
			continue
		}
		n++
	}
	if n > 0 {
		logf("apps: removed the leftover step folders of %d run(s)", n)
	}
}

// appOpens is what the engine needs of the session layer for Open session
// (*session.Manager): the OpenIDs of the sessions it lists (live, or ended and
// still retained), and the ending of every one of them.
type appOpens interface {
	LiveAppOpens() map[string]bool
	EndAppOpens(actor string) int
}

// openSweeper is the step box runner's side of the open sweeps
// (*stepbox.Runner).
type openSweeper interface {
	SweepOpenFolders(ctx context.Context, ids []string) (int, error)
	LeftoverOpens() ([]string, error)
	RemoveOpen(id string) error
}

// appsOpenBootWait bounds the boot sweep's docker listing and removals, so a
// hung docker cannot hold serve's start; what it leaves the periodic sweep
// (and the next start) takes.
const appsOpenBootWait = 20 * time.Second

// sweepAppOpens is the boot sweep of Open sessions (slice 1g §4.2). None
// survives a restart (its principal's password lived in the last process), so
// what a crash left is removed whole: every open box of this owner whose
// open-<16 hex> folder is in this data root, whatever its age, and then every
// such folder (the copy of the conversation and the fresh home), by the
// runner's no-follow removal. Run folders and every other name are not its
// business (sweepAppSteps takes the run folders).
//
// A box with no folder here is not removed: DEV and PROD share one docker
// daemon and env_label may be unset on both (the same owner label), so it is
// the other CuliBox's, and perhaps live. The folders are listed first and
// removed last, so the check reads them before they go. What this leaves (a box
// whose removal failed at its End and whose folder went) the periodic age sweep
// takes after twice OpenMaxTime.
//
// It must run after the session layer has dropped every Open session
// (mgr.Reconcile), for it removes boxes no session holds. That order is by
// construction (main.go) and a guard here: if any session is live it removes
// nothing, boxes or folders, and says so.
func sweepAppOpens(ctx context.Context, sb openSweeper, opens appOpens, logf func(string, ...any)) {
	if opens != nil {
		if live := opens.LiveAppOpens(); len(live) > 0 {
			logf("apps: %d Open session(s) are live at the boot sweep of Open session boxes, so it removed nothing (it runs after the session layer dropped them); the periodic sweep goes on", len(live))
			return
		}
	}
	ids, err := sb.LeftoverOpens()
	if err != nil {
		logf("apps: listing the folders of Open sessions a stopped CuliBox left: %v", err)
	}
	sctx, cancel := context.WithTimeout(ctx, appsOpenBootWait)
	defer cancel()
	if n, err := sb.SweepOpenFolders(sctx, ids); err != nil {
		logf("apps: sweeping the boxes of Open sessions a stopped CuliBox left: %v", err)
	} else if n > 0 {
		logf("apps: removed %d Open session box(es) a stopped CuliBox left", n)
	}
	n := 0
	for _, id := range ids {
		if err := sb.RemoveOpen(id); err != nil {
			logf("apps: removing the leftover folder of Open session %s: %v", id, err)
			continue
		}
		n++
	}
	if n > 0 {
		logf("apps: removed the leftover folders of %d Open session(s)", n)
	}
}

// boxSweeper is both periodic sweeps of the step box runner.
type boxSweeper interface {
	Sweep(ctx context.Context) (int, error)
	SweepOpen(ctx context.Context) (int, error)
}

// sweepAppBoxes is one periodic pass: the step boxes and, next to them, the
// open boxes of Open sessions, each by its own label (SweepOpen removes a
// running one only past twice OpenMaxTime: a live session ends itself at
// OpenMaxTime). It removes no folder: the folders are the boot sweep's, and a
// live session's folder is in use. A failure is logged when it changes.
func sweepAppBoxes(ctx context.Context, sb boxSweeper, said, saidOpen *logOnChange, logf func(string, ...any)) {
	pass := func(what string, seen *logOnChange, sweep func() (int, error)) {
		n, err := sweep()
		switch {
		case err != nil && ctx.Err() != nil:
		case err != nil:
			if seen.changed(err.Error()) {
				logf("apps: sweeping leftover %s: %v", what, err)
			}
		case n > 0:
			seen.changed("")
			logf("apps: removed %d leftover %s", n, what)
		default:
			seen.changed("")
		}
	}
	pass("step box(es)", said, func() (int, error) { return sb.Sweep(ctx) })
	pass("Open session box(es)", saidOpen, func() (int, error) { return sb.SweepOpen(ctx) })
}

// errOpensStopped refuses an Open session once CuliBox has begun to stop.
var errOpensStopped = errors.New("CuliBox is stopping, so a session cannot be opened now; open it again when CuliBox is back")

// withOpenAdmitted is the gate of the seam that starts an Open session (slice
// 1g T5), and the only way through it: it refuses with errOpensStopped once the
// stop has begun, without calling fn; otherwise it runs fn and releases the
// gate when fn returns (or panics), so no caller can forget the release. While
// fn runs, the stop waits for it (endOpens' second pass), so a session made
// while the stop begins is ended with the others rather than outliving the
// proxy. The seam runs everything from before its egress principal is made
// until the session is listed (or the start failed and cleaned up) inside fn.
func (e *appsEngine) withOpenAdmitted(fn func() error) error {
	e.openMu.Lock()
	if e.openStopped {
		e.openMu.Unlock()
		return errOpensStopped
	}
	e.openFlight.Add(1)
	e.openMu.Unlock()
	defer e.openFlight.Done()
	return fn()
}

// endOpens is the graceful stop of Open sessions, in two passes. Begin has
// refused new ones. First it ends each live one through the session layer
// (KillAs, which runs the session's End: box, principal, copy) at once, so a
// slow open that is still being made delays none of them. Then it waits for
// the opens in flight (up to e.openWait, appsStopWait by default, so a seam
// that hangs cannot hold the stop), and ends again whatever they made. All of
// it is waited for by Wait, before egress stops (StopEgress comes after
// WaitApps), so the principal is removed while the proxy runs. End never
// calls KillAs for its own session.
func (e *appsEngine) endOpens() {
	if e.opens == nil {
		return
	}
	n := e.opens.EndAppOpens("culibox")
	flight := make(chan struct{})
	go func() { e.openFlight.Wait(); close(flight) }()
	wait := e.openWait
	if wait <= 0 {
		wait = appsStopWait
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-flight:
	case <-t.C:
		e.logf("apps: an Open session was still being started %s after the stop began; the ones that exist are ended and the rest is swept at the next start", wait)
	}
	n += e.opens.EndAppOpens("culibox")
	if n > 0 {
		e.logf("apps: ended %d Open session(s): CuliBox is stopping", n)
	}
}

// sweepStepSockets removes the broker socket dirs a crash left behind for app
// step boxes: <stateRoot>/broker/b/<16 hex> (a session box's are 12 hex and
// stay), real folders only, through an os.Root on the state root: the stale
// socket "s", then the folder, which must then be empty (never RemoveAll). A
// dir whose step box docker still lists (any state) stays; when docker cannot
// be asked, every dir stays. Docker is asked only when there is a candidate.
// Called before the scheduler starts, so no step of this process holds one.
func sweepStepSockets(stateRoot string, list func(context.Context) ([]box.BoxInfo, error), logf func(string, ...any)) {
	root, err := os.OpenRoot(stateRoot)
	if err != nil {
		return
	}
	defer root.Close()
	rel := box.BrokerDirRel
	if !rootRealDir(root, path.Dir(rel)) || !rootRealDir(root, rel) {
		return
	}
	d, err := root.Open(rel)
	if err != nil {
		return
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		logf("apps: listing %s: %v", rel, err)
		return
	}
	var cands []string
	for _, e := range ents {
		if e.IsDir() && hex16.MatchString(e.Name()) {
			cands = append(cands, e.Name())
		}
	}
	if len(cands) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), appsSocketListWait)
	boxes, err := list(ctx)
	cancel()
	if err != nil {
		logf("apps: leftover step socket dirs kept: the step boxes cannot be listed (%v)", err)
		return
	}
	held := map[string]bool{}
	for _, b := range boxes {
		held[b.Name] = true
	}
	for _, c := range cands {
		if held[box.StepNamePrefix+c] {
			continue
		}
		dir := path.Join(rel, c)
		if !rootRealDir(root, dir) {
			continue
		}
		sock := path.Join(dir, "s")
		if fi, err := root.Lstat(sock); err == nil && !fi.IsDir() {
			if err := root.Remove(sock); err != nil {
				logf("apps: removing the stale step socket %s: %v", sock, err)
				continue
			}
		}
		if err := root.Remove(dir); err != nil {
			logf("apps: leftover step socket dir %s kept: %v", dir, err)
		}
	}
}

// sweepAppFolders removes the instance folders <data>/apps/<16 hex> that have
// no instance row (a delete that stopped after the row went), through an
// os.Root on <data>/apps. Real folders only; the store's own files
// (apps.db*) and every other name stay. Called before the service takes a
// request, so no Enable can be between its insert and its folder.
//
// Only a folder made under this store is one whose row a delete removed: its
// marker (apps.InstanceMarker, written at Enable and removed last by Delete)
// holds this store's id. A folder with no readable marker (an earlier build,
// or apps.db was missing, empty, a link to nothing, or moved aside, so Open
// made a new store) or another store's marker is kept and logged at every
// start, saying which, never removed (slice E re-review N1).
func sweepAppFolders(dataDir string, st *store.Store, logf func(string, ...any)) {
	root, err := os.OpenRoot(filepath.Join(dataDir, "apps"))
	if err != nil {
		return
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		logf("apps: listing the instance folders: %v", err)
		return
	}
	storeID, idErr := st.StoreID()
	if idErr != nil {
		logf("apps: instance folders with no instance are kept: %v", idErr)
	}
	for _, e := range ents {
		name := e.Name()
		if !e.IsDir() || !hex16.MatchString(name) || !rootRealDir(root, name) {
			continue
		}
		_, err := st.GetInstance(name)
		if !errors.Is(err, store.ErrNotFound) {
			if err != nil {
				logf("apps: instance folder %s kept: %v", name, err)
			}
			continue
		}
		if idErr != nil {
			continue
		}
		switch mark := folderStoreID(root, name); {
		case mark == "":
			logf("apps: instance folder %s kept: no marker for this apps.db; delete it by hand if you no longer need it", name)
			continue
		case mark != storeID:
			logf("apps: instance folder %s kept: made by another apps.db; delete it by hand if you no longer need it", name)
			continue
		}
		if err := root.RemoveAll(name); err != nil {
			logf("apps: removing the instance folder %s, which has no instance: %v", name, err)
			continue
		}
		logf("apps: removed the instance folder %s, which has no instance (a delete that did not finish)", name)
	}
}

// folderStoreID reads the store id in an instance folder's marker, or ""
// when it is not a regular file of at most 64 bytes (a link is never
// followed) or cannot be read.
func folderStoreID(root *os.Root, name string) string {
	rel := filepath.Join(name, apps.InstanceMarker)
	fi, err := root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 64 {
		return ""
	}
	b, err := root.ReadFile(rel)
	if err != nil || len(b) > 64 {
		return ""
	}
	return string(b)
}

var hex16 = regexp.MustCompile(`^[0-9a-f]{16}$`)

// manualRunWords names a run the person asked for, as the UI's button does.
func manualRunWords(trigger string) string {
	if trigger == schedule.TriggerTrial {
		return "Run trial"
	}
	return "Run now"
}

// rootRealDir reports whether rel (in root) is a folder and not a link.
func rootRealDir(root *os.Root, rel string) bool {
	fi, err := root.Lstat(rel)
	return err == nil && fi.IsDir()
}

// appsReady is the runner's Ready: the box layer readied for a run that would
// start (runner.Config.Ready), through the Prepare path a boxed spawn uses (on
// macOS the box VM is started, which the boot never does, D3, and the image
// checked; on Linux the docker daemon and image checks).
//   - A VM this call started is logged with the run's instance (the run id is
//     made at the claim, after this).
//   - The VM restarting for a folder apply refuses the run before its claim:
//     the scheduler records the slot as missed and a Run now as not started,
//     never a claimed run that then fails.
//   - A scheduled run (schedule, catch_up) while the person has the box VM
//     stopped by hand (offByHand, F5) is refused with runner.ErrVMOff and the
//     VM is not started: the scheduler records the slot skipped_vm_off. A
//     Run now or Run trial still starts it (the person pressed the button)
//     and the mark stays: a run the person asked for is not the person
//     starting the VM. The log says so.
//   - A run cancelled meanwhile (Halt: CuliBox is stopping) is refused with
//     the context's error, before its claim, whatever the prepare answered.
//   - Any other failure is logged and the run goes on: the runner's fences
//     then refuse its steps (need_unmet: the egress network cannot come up),
//     so the run keeps its row and its reason.
func appsReady(prepare func(context.Context) (bool, error), offByHand func(context.Context) bool, logf func(string, ...any)) func(context.Context, store.Instance, string) error {
	return func(ctx context.Context, in store.Instance, trigger string) error {
		asked := trigger == schedule.TriggerNow || trigger == schedule.TriggerTrial
		offByHandNow := offByHand != nil && offByHand(ctx)
		if offByHandNow && !asked {
			logf("apps: a %s run of %s/%s (instance %s) was not started: the box VM was stopped by hand, and a scheduled run does not start it", trigger, in.Project, in.App, in.ID)
			return runner.ErrVMOff
		}
		started, err := prepare(ctx)
		switch {
		case started && offByHandNow:
			logf("apps: box VM started for a %s of %s/%s (instance %s); it was stopped by hand, and that mark stays (a run you ask for does not clear it)",
				manualRunWords(trigger), in.Project, in.App, in.ID)
		case started:
			logf("apps: box VM started for an app run of %s/%s (instance %s)", in.Project, in.App, in.ID)
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil:
			return nil
		case errors.Is(err, box.ErrVMRestarting):
			return &runner.Unready{Words: box.ErrVMRestarting.Error(), Err: err}
		}
		logf("apps: readying the box layer for a run of %s/%s: %v (its steps are refused until it is ready)", in.Project, in.App, err)
		return nil
	}
}
