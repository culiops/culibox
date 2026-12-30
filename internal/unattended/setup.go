package unattended

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

const (
	checkTime     = 2 * time.Minute    // one whole Check
	recheckAfter  = 7 * 24 * time.Hour // how old a check may get while the phase is on
	recheckRetry  = 50 * time.Minute   // between tries, while nobody is signed in or it is broken and may pass
	recheckAgain  = 4 * time.Minute    // before the second look at something odd: less than the caller's five minutes
	certWarnDays  = 60
	maxPasted     = 64 << 10
	recoverActor  = "culibox"
	checkOtherApp = "culibox-check" // stands for "another app" when there is only one
)

// The audit actions.
const (
	ActionStart     = "unattended_start"
	ActionTest      = "unattended_test" // a session was asked for to test a role
	ActionOn        = "unattended_on"
	ActionOnUndone  = "unattended_on_undone"
	ActionOff       = "unattended_off"
	ActionBroken    = "unattended_broken"
	ActionMended    = "unattended_mended" // what made it broken is over
	ActionRecovered = "unattended_recovered"
)

// Why a call was refused; the texts are for the page.
var (
	ErrSettingOff   = errors.New("running apps without a sign-in is switched off in this CuliBox's settings (apps_unattended)")
	ErrNoConnection = errors.New("there is no such AWS connection")
	ErrWrongKind    = errors.New("this needs a connection that uses an agent role")
	ErrNotSetUp     = errors.New("this connection is not set up yet: press Set up first")
	ErrNoApps       = errors.New("no app uses this connection: turn on an app first")
	ErrMoved        = errors.New("the connection now points at another account or region: turn this off, then set it up again")
	ErrStopping     = errors.New("turning off is not finished: press Turn off again")
	ErrNoSetup      = errors.New("there is no such setup")
	errNoFile       = errors.New("there is no file for these apps")
	ErrLost         = errors.New("the apps of this connection are approved for their own AWS roles, but CuliBox has no setup for it any more")
	ErrTurningOn    = errors.New("running without a sign-in is being turned on for this connection: try again in a moment")
	ErrWindowOpen   = errors.New("a write window is open in this account: wait until it ends, or end it, then turn this on")
	ErrNoBoxes      = errors.New("apps run in boxes, and boxes are not available")
)

// Why a step gets no role. They are wrapped with the reason in words.
var (
	ErrNotCovered = errors.New("the AWS file that is applied does not cover this app")
	ErrBroken     = errors.New("running without a sign-in does not work on this connection")
	ErrOff        = errors.New("running without a sign-in is off for this connection")
)

// NotReadyError is a Turn on that approved nothing. Report is the new list to
// show in place of the one that was on screen.
type NotReadyError struct {
	Report Report
	Why    string
}

func (e *NotReadyError) Error() string { return e.Why }

// AppsOn is an app that is turned on in a project and uses the connection.
type AppsOn struct {
	Project, App string
	Actions      []string
	// Live: the app has an approval, or a trial, that is in force. Resign writes
	// a new record for these and no others.
	Live bool
	// Role is the role in that live record, on this connection; "" when it signs
	// in another way or there is none.
	Role string
	// Gone: its project does not exist any more, so it cannot run and what it
	// needs is not known. It counts for nothing, and is only named.
	Gone bool
}

// SignRole is what a step needs to sign in as its app's role. It has the fields
// of broker.UnattendedRole, which this package cannot import.
type SignRole struct {
	Setup                                                   string // the id its key is kept under
	Connection, AnchorARN, ProfileARN, RoleARN, Region, App string
}

// Deps are what Setup reaches the rest of CuliBox through.
type Deps struct {
	Keys    Keys
	Dir     string      // the data folder
	Enabled func() bool // the setting apps_unattended; nil = off
	// CannotRun is why no app can run on this machine, so that Start, Check and
	// TurnOn refuse; nil (or a nil answer) = apps can run.
	CannotRun func() error
	// Conns are the AWS connections as they are now, and every binding that a
	// project holds itself, with an empty name: its write role counts too.
	Conns func() []config.AWSConnection
	Apps  func(connection string) ([]AppsOn, error)
	// LiveRoles are the apps whose newest record is live and names a role of its
	// own. Some can stand beside an error. A write window asks it, so it must not
	// wait for a project or for anything else that can hang.
	LiveRoles func() ([]LiveRole, error)
	// Resign writes a new record for every app on the connection, for how it
	// signs in now, in one store write. It asks SignIn with resigning set, and
	// may call Signs, RoleFor and Role, but nothing else of Setup.
	Resign func(connection, actor, why string) error
	// Account reads AWS through a connection's read role. An error means that
	// nobody is signed in.
	Account func(ctx context.Context, c config.AWSConnection) (AccountReader, error)
	Client  Client
	// WindowOpen reports whether a session has, is getting or just had write
	// credentials for the account: they were given without a look at what lets
	// the apps in. A grant must ask TrustNeeded after it began to count here.
	// nil = always open, so nothing can be turned on.
	WindowOpen func(account string) bool
	// AccountOf is the AWS account of a connection, "" when it cannot be read;
	// nil reads the ARN of its role.
	AccountOf func(config.AWSConnection) string
	// Caller is who AWS says a session is; nil asks AWS.
	Caller func(ctx context.Context, c config.AWSConnection, s Session) (string, error)
	Audit  func(action, name, actor, detail string) error
	Now    func() time.Time // nil = time.Now
}

// LiveRole is an app whose approval, or trial, names a role of its own.
type LiveRole struct{ Project, App, Connection, Account string }

// Setup sets up, checks, turns on and turns off that a connection's apps run
// without a sign-in.
type Setup struct {
	d      Deps
	states states

	// mu is held by whoever changes a state, never while AWS is asked: Turn off
	// must not wait for a check.
	mu sync.Mutex

	memo sync.Mutex
	// stopping are the connections whose Turn off could not even write its
	// state: off all the same, until the next start.
	stopping map[string]bool
	// pressing are the connections whose Turn on is writing now. A state "turning
	// on" without one is what a write that failed left; settle finishes it.
	pressing map[string]bool
	// deleted are the setups whose key this process deleted, by id: that there is
	// none at the next press is no doubt then.
	deleted map[string]bool
	// ends say how the last Turn on of a setup ended, by its id, for when that
	// could not be written. They are gone after a restart.
	ends map[string]turnOnEnd
	// left are the apps that the last Turn off of a connection could not give
	// another sign-in. It is gone after a restart; the apps then say themselves
	// that they wait.
	left map[string][]AppsOn
	// noKey are the connections whose last Turn off found no key of a damaged
	// setup. One with a state keeps that there (State.Note).
	noKey map[string]bool
	// doubt are the setups whose last weekly look found something odd that a
	// second one has to confirm.
	doubt map[string]bool
	// pasted are the ARNs a person gave for a setup, by its id.
	pasted map[string]pastedARNs
	tried  map[string]time.Time // the last recheck, by setup id
	late   map[string]string    // why the last recheck said nothing, by setup id
}

// New returns a Setup over the data folder.
func New(d Deps) *Setup {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Enabled == nil {
		d.Enabled = func() bool { return false }
	}
	if d.WindowOpen == nil {
		d.WindowOpen = func(string) bool { return true }
	}
	if d.AccountOf == nil {
		d.AccountOf = func(c config.AWSConnection) string { return awsscope.AccountOf(c.RoleARN) }
	}
	if d.LiveRoles == nil {
		d.LiveRoles = func() ([]LiveRole, error) { return nil, nil }
	}
	if d.Caller == nil {
		d.Caller = callerARN
	}
	return &Setup{d: d, states: states{foldersOf(d.Dir), d.Keys}, stopping: map[string]bool{}, pressing: map[string]bool{}, ends: map[string]turnOnEnd{}, deleted: map[string]bool{}, left: map[string][]AppsOn{}, noKey: map[string]bool{},
		doubt: map[string]bool{}, pasted: map[string]pastedARNs{},
		tried: map[string]time.Time{}, late: map[string]string{}}
}

func callerARN(ctx context.Context, c config.AWSConnection, s Session) (string, error) {
	api, err := awsprobe.NewIAMGate(ctx, aws.Credentials{AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretAccessKey.Reveal(),
		SessionToken: s.SessionToken.Reveal(), Source: "culibox-unattended-check"}, c.Region, c.SourceProfile)
	if err != nil {
		return "", err
	}
	return api.CallerARN(ctx)
}

// lookup is the setup of a connection. ok is false when there is none. An error
// means that what CuliBox kept about this connection is damaged or not clear, or
// that nothing can be read. A damaged setup whose connection is not known, or
// is another one, says nothing about this one: Setups lists it.
func (s *Setup) lookup(connection string) (st State, ok bool, err error) {
	list, damaged, err := s.states.load()
	if err != nil {
		return State{}, false, err
	}
	for _, have := range list {
		if have.Connection != connection {
			continue
		}
		if ok && st.Phase != PhaseOff && have.Phase != PhaseOff {
			return State{}, false, errors.New("there are two setups for this connection")
		}
		if !ok || st.Phase == PhaseOff {
			st, ok = have, true
		}
	}
	if !ok || st.Phase == PhaseOff {
		for _, d := range damaged {
			if d.connection == connection {
				return State{}, false, d.err()
			}
		}
	}
	if st.Phase == PhaseTurningOn && s.endOf(st.ID) == endRefused {
		st.Undoing = true // which could not be written
	}
	return st, ok, nil
}

func (d damagedSetup) err() error {
	return fmt.Errorf("what CuliBox kept about the setup %s cannot be used: %s", d.id, d.why)
}

// lost reports whether live records name roles of their own. Without a setup
// for the connection those roles are of one that is lost.
func lost(apps []AppsOn) bool {
	return slices.ContainsFunc(apps, func(a AppsOn) bool { return a.Live && a.Role != "" })
}

// apps are the apps of a connection that count.
func (s *Setup) apps(connection string) ([]AppsOn, error) {
	list, err := s.d.Apps(connection)
	return slices.DeleteFunc(slices.Clone(list), func(a AppsOn) bool { return a.Gone }), err
}

// appsGone names the others.
func appsGone(list []AppsOn) string {
	var names []string
	for _, a := range sortedApps(list) {
		if a.Gone {
			names = append(names, a.App+" in the project "+a.Project)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "These apps are left out, because their project does not exist any more: " + strings.Join(names, ", ") + ". Turn each one off."
}

func (s *Setup) conn(name string) (config.AWSConnection, bool) {
	if name == "" {
		return config.AWSConnection{}, false
	}
	return config.AWSConnByName(s.d.Conns(), name)
}

func (s *Setup) isStopping(connection string) bool {
	s.memo.Lock()
	defer s.memo.Unlock()
	return s.stopping[connection]
}

type turnOnEnd int

const (
	endUnknown turnOnEnd = iota
	endOn                // all approvals name the new roles, only the state is old
	endRefused           // the person was told no
)

func (s *Setup) endOf(id string) turnOnEnd {
	s.memo.Lock()
	defer s.memo.Unlock()
	return s.ends[id]
}

func (s *Setup) setEnd(id string, end turnOnEnd) {
	s.memo.Lock()
	defer s.memo.Unlock()
	s.ends[id] = end
}

func (s *Setup) isPressing(connection string) bool {
	s.memo.Lock()
	defer s.memo.Unlock()
	return s.pressing[connection]
}

func (s *Setup) setPressing(connection string, yes bool) {
	s.memo.Lock()
	defer s.memo.Unlock()
	if delete(s.pressing, connection); yes {
		s.pressing[connection] = true
	}
}

// defHash names what a setup depends on in a connection: the account, how it
// signs in, the region, and what may write. Its description or its hosts may
// change without stopping the apps.
func defHash(c config.AWSConnection) string {
	b, _ := json.Marshal(struct {
		Mode, RoleARN, Region string
		Elevate               *config.AWSElevate
	}{c.Mode, c.RoleARN, c.Region, c.Elevate})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (st State) moved(c config.AWSConnection) bool {
	return c.SSODirect() || awsscope.AccountOf(c.RoleARN) != st.Account || awsscope.PartitionOf(c.RoleARN) != st.Partition || c.Region != st.Region
}

// unusable says in words why a setup that is on cannot be used now, "" when it
// can.
func (s *Setup) unusable(st State, key keyOf) string {
	if s.isStopping(st.Connection) && !st.TurningOff {
		return ErrStopping.Error()
	}
	if st.Phase == PhaseBroken {
		return st.Broken
	}
	if st.Undoing {
		return "Turn on failed, and putting the approvals back is not finished"
	}
	if !s.d.Enabled() {
		return ErrSettingOff.Error()
	}
	c, ok := s.conn(st.Connection)
	switch {
	case !ok:
		return "the connection was removed"
	case st.moved(c):
		return ErrMoved.Error()
	case defHash(c) != st.DefHash:
		return "the connection was changed: press Check, then Turn on again"
	}
	return s.keyTrouble(st, key)
}

// keyOf gives the key of a setup.
type keyOf func(id string) (*CA, error)

// key is Keys.Load for one question: it asks once for each key, because on macOS
// that runs a program, which can take its time.
func (s *Setup) key() keyOf {
	type answer struct {
		ca  *CA
		err error
	}
	had := map[string]answer{}
	return func(id string) (*CA, error) {
		a, ok := had[id]
		if !ok {
			a.ca, a.err = s.d.Keys.Load(id)
			had[id] = a
		}
		return a.ca, a.err
	}
}

func (s *Setup) keyTrouble(st State, key keyOf) string {
	_, err := key(st.ID)
	switch {
	case errors.Is(err, ErrNoKey):
		return "CuliBox's key for this connection is not on this computer any more: turn this off, then set it up again. If a copy may exist, disable the trust anchor in AWS"
	case err != nil:
		return "CuliBox's key for this connection cannot be used (" + err.Error() + ")"
	case !s.d.Now().Before(st.NotAfter):
		return "CuliBox's certificate ended on " + st.NotAfter.Format("2 Jan 2006") + ": turn this off, then set it up again"
	}
	return ""
}

// AppView is one app in a View.
type AppView struct {
	Project string   `json:"project"`
	App     string   `json:"app"`
	Actions []string `json:"actions"`
	Covered bool     `json:"covered"` // the applied file has a role for it
}

// View is a connection as the page shows it. It never holds the key; File holds
// the public certificate.
type View struct {
	Connection       string    `json:"connection"`
	Enabled          bool      `json:"enabled"`    // the setting
	RightKind        bool      `json:"right_kind"` // it uses an agent role
	Phase            Phase     `json:"phase"`
	Account          string    `json:"account,omitempty"`
	Region           string    `json:"region,omitempty"`
	Apps             []AppView `json:"apps"`
	File             string    `json:"file,omitempty"`
	Next             string    `json:"next"`                   // what to do now, in words
	MayCheck         bool      `json:"may_check"`              // Check would look, and can help
	SmallerFile      bool      `json:"smaller_file,omitempty"` // the applied roles allow more than the apps ask for now
	EndsSoon         string    `json:"ends_soon,omitempty"`
	Broken           string    `json:"broken,omitempty"`
	Note             string    `json:"note,omitempty"`
	AnchorARN        string    `json:"anchor_arn,omitempty"`
	AcceptedUnpinned []string  `json:"accepted_unpinned,omitempty"`
	CheckedAt        time.Time `json:"checked_at,omitzero"`
	NotAfter         time.Time `json:"not_after,omitzero"`
	// AppsError is why the apps are not listed: one of them, by name, or their
	// store could not be read. There is no file then, and Turn off still works.
	AppsError string `json:"apps_error,omitempty"`
	// AppsGone names the apps that are left out of Apps, because their project
	// does not exist any more.
	AppsGone string `json:"apps_gone,omitempty"`
	// CheckLate says that the weekly look at AWS did not happen, and why.
	CheckLate string `json:"check_late,omitempty"`
}

// View is the connection as it is now. It asks nothing of AWS.
func (s *Setup) View(connection string) (View, error) {
	c, ok := s.conn(connection)
	if !ok {
		return View{}, ErrNoConnection
	}
	v := View{Connection: connection, Enabled: s.d.Enabled(), RightKind: !c.SSODirect(), Phase: PhaseOff, Apps: []AppView{},
		Account: awsscope.AccountOf(c.RoleARN), Region: c.Region}
	all, appsErr := s.d.Apps(connection)
	apps := slices.DeleteFunc(slices.Clone(all), func(a AppsOn) bool { return a.Gone })
	if v.AppsGone = appsGone(all); appsErr != nil {
		v.AppsError, apps = capital(appsErr.Error())+".", nil
	}
	pressing := s.isPressing(connection)
	st, ok, err := s.lookup(connection)
	pressing = pressing || s.isPressing(connection) // it may have begun or ended in between
	if err != nil {
		v.Phase, v.Broken = PhaseBroken, err.Error()
	} else if ok {
		v.Phase, v.Broken, v.Note, v.AnchorARN = st.Phase, st.Broken, st.Note, st.AnchorARN
		v.Account, v.Region = st.Account, st.Region
		v.AcceptedUnpinned, v.CheckedAt, v.NotAfter = st.AcceptedUnpinned, st.CheckedAt, st.NotAfter
	} else if lost(apps) {
		v.Phase, v.Broken = PhaseBroken, ErrLost.Error()
	}
	if v.Phase == PhaseOff {
		if s.foundNoKey(connection) && v.Note == "" {
			v.Note = noKeyNote
		}
		v.Note = strings.TrimSpace(v.Note + " " + s.whoLeft(connection, apps))
	}
	running, key := v.Phase == PhaseOn || v.Phase == PhaseTurningOn, s.key()
	if ok && err == nil && (running || v.Phase == PhaseBroken) {
		if why := s.unusable(st, key); why != "" {
			v.Phase, v.Broken, running = PhaseBroken, why, false
		}
	}
	v.Apps = st.appViews(sortedApps(apps))
	covered := !slices.ContainsFunc(v.Apps, func(a AppView) bool { return !a.Covered })
	needsNew := false // only a new setup helps: a check would be refused
	if ok && (v.Phase == PhaseBroken || v.Phase == PhaseWaiting) {
		_, keyErr := key(st.ID)
		needsNew = st.moved(c) || errors.Is(keyErr, ErrNoKey) || !s.d.Now().Before(st.NotAfter)
	}
	// What a check would start from says whether it may be asked for.
	p, planErr := s.plan(connection, key)
	v.File, v.MayCheck = p.file, planErr == nil && v.Enabled && !(v.Phase == PhaseTurningOn && pressing)
	if running && covered && len(apps) > 0 {
		v.SmallerFile = !sameRoles(st, rolesOf(st.ID, apps))
	}
	if left := st.NotAfter.Sub(s.d.Now()); running && left < certWarnDays*24*time.Hour {
		v.EndsSoon = fmt.Sprintf("CuliBox's certificate ends on %s. Before that, turn this off, then set it up again to get a new one.", st.NotAfter.Format("2 Jan 2006"))
	}
	if running && s.d.Now().Sub(st.CheckedAt) > recheckAfter {
		v.CheckLate = fmt.Sprintf("CuliBox looks once a week whether AWS still has what you approved. The last time that worked was %s. %s", st.CheckedAt.Format("2 Jan 2006"), s.whyLate(st.ID))
	}
	v.Next = s.next(v, st, covered, needsNew, planErr)
	if errors.Is(err, errFolder) {
		v.Next = "Correct that first. The apps on this connection do not run until then."
	}
	if v.AppsError != "" && v.Phase != PhaseBroken {
		v.Next = "The apps of this connection cannot be read. Until then the file cannot be made and nothing can be turned on; Turn off works."
	}
	if errors.Is(planErr, errNoFile) {
		v.Next = capital(planErr.Error()) + "."
	}
	return v, nil
}

// appViews are the apps as the page shows them.
func (st State) appViews(apps []AppsOn) []AppView {
	out := []AppView{}
	for _, a := range apps {
		role, applied := st.applied(a.Role)
		if !applied || role.App != a.App || !holds(role.Actions, a.Actions) {
			_, applied = st.applied(st.roleARN(AppRole{App: a.App, Actions: a.Actions}))
		}
		out = append(out, AppView{Project: a.Project, App: a.App, Actions: a.Actions, Covered: applied})
	}
	return out
}

// next is what the person does now. It asks for a check only where v.MayCheck
// says that one can help; planErr is why it cannot.
func (s *Setup) next(v View, st State, covered, needsNew bool, planErr error) string {
	switch {
	case v.Phase == PhaseBroken && (st.TurningOff || st.ID == "" || s.isStopping(v.Connection)):
		return "Press Turn off. The apps on this connection do not run until then."
	case v.Phase == PhaseBroken && needsNew:
		return "The apps on this connection do not run, and a check cannot change that. Press Turn off, then Set up to get a new file."
	case v.Phase == PhaseBroken && !v.Enabled:
		return "The apps on this connection do not run. Turn the setting apps_unattended on again, or press Turn off."
	case v.Phase == PhaseBroken && errors.Is(planErr, ErrNoApps):
		return "The apps on this connection do not run. Turn on an app that uses this connection first, or press Turn off."
	case v.Phase == PhaseBroken && !v.MayCheck:
		return fmt.Sprintf("The apps on this connection do not run, and a check cannot be made now: %v. Correct that first, or press Turn off.", planErr)
	case v.Phase == PhaseBroken && st.MayPass:
		return "The apps on this connection do not run. CuliBox looks again every hour, and they go on when this is over. Or press Check and Turn on, or Turn off."
	case v.Phase == PhaseBroken:
		return "The apps on this connection do not run. Press Check to see what is wrong and turn it on again, or Turn off."
	case !v.RightKind:
		return "This needs a connection that uses an agent role."
	case !v.Enabled:
		return "Running apps without a sign-in is switched off in this CuliBox's settings."
	case len(v.Apps) == 0 && v.Phase != PhaseOn:
		return "Turn on an app that uses this connection first."
	case v.Phase == PhaseOff && v.AnchorARN != "":
		return "What the last file made is still in AWS, and CuliBox's key for it is deleted. Remove it with terraform destroy, or press Set up for a new file."
	case v.Phase == PhaseOff:
		return "Press Set up to get the file for AWS."
	case v.Phase == PhaseTurningOn && v.MayCheck:
		return "Turning this on was not finished. CuliBox tries that again by itself. Or press Check and Turn on, or Turn off."
	case v.Phase == PhaseTurningOn && planErr != nil:
		return fmt.Sprintf("Turning this on was not finished, and a check cannot be made now: %v. Correct that first, or press Turn off.", planErr)
	case v.Phase == PhaseTurningOn:
		return "This is being turned on. Wait a moment, then look again."
	case v.Phase == PhaseWaiting && needsNew:
		return "This setup cannot be used any more. Press Turn off, then Set up to get a new file."
	case v.Phase == PhaseWaiting && !v.MayCheck:
		return fmt.Sprintf("A check cannot be made now: %v. Correct that first, or press Turn off.", planErr)
	case v.Phase == PhaseWaiting:
		return "Apply this file once in account " + v.Account + ", then press Check."
	case !covered:
		return "Apply the current file, then press Check and Turn on. Until then the apps it does not cover yet are refused; the others go on."
	case v.SmallerFile && len(v.Apps) > 0:
		return "The apps ask for less than the applied file allows. Apply the smaller file, then press Check and Turn on. Until then the old roles still allow the old reads."
	}
	return ""
}

func sortedApps(in []AppsOn) []AppsOn {
	out := slices.Clone(in)
	for i := range out {
		out[i].Actions = AppRole{Actions: out[i].Actions}.sorted().Actions
	}
	slices.SortFunc(out, func(a, b AppsOn) int {
		return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.App, b.App), slices.Compare(a.Actions, b.Actions))
	})
	return out
}

// rolesOf are the roles these apps get: one for each app and list of actions.
func rolesOf(id string, apps []AppsOn) []AppRole {
	byName := map[string]AppRole{}
	for _, a := range apps {
		r := AppRole{App: a.App, Actions: a.Actions}.sorted()
		byName[r.Name(id)] = r
	}
	var out []AppRole
	for _, name := range sortedKeys(byName) {
		out = append(out, byName[name])
	}
	return out
}

func sameRoles(st State, roles []AppRole) bool {
	return len(roles) == len(st.Applied) && !slices.ContainsFunc(roles, func(r AppRole) bool {
		_, ok := st.applied(st.roleARN(r))
		return !ok
	})
}

func holds(have, want []string) bool {
	return !slices.ContainsFunc(want, func(a string) bool { return !slices.Contains(have, a) })
}

func (st State) file(c config.AWSConnection, apps []AppsOn, ca *CA) (string, error) {
	in := FileInput{ID: st.ID, Partition: st.Partition, Account: st.Account, Region: st.Region, CertPEM: ca.CertPEM(), Roles: rolesOf(st.ID, apps)}
	if c.Elevate != nil {
		in.WriteRole = c.Elevate.RoleARN
	}
	return File(in)
}

// Start makes the id and the key, and gives the file. Asked again, it answers
// with what is there.
func (s *Setup) Start(connection, actor string) (View, error) {
	if err := s.offered(); err != nil {
		return View{}, err
	}
	if err := s.start(connection, actor); err != nil {
		return View{}, err
	}
	return s.View(connection)
}

func (s *Setup) start(connection, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.conn(connection)
	if !ok {
		return ErrNoConnection
	}
	if c.SSODirect() {
		return ErrWrongKind
	}
	st, ok, err := s.lookup(connection)
	if err != nil {
		return fmt.Errorf("%w; press Turn off first", err)
	}
	if !ok {
		apps, err := s.apps(connection)
		if err != nil {
			return fmt.Errorf("nothing was set up: %w", err)
		}
		if lost(apps) { // a new setup would hide that they do not run
			return fmt.Errorf("%w; press Turn off first", ErrLost)
		}
		// Nothing is left that an unfinished Turn off could be about: no setup, and
		// no approval that names a role.
		s.setStopping(connection, false)
	}
	if ok {
		if st.TurningOff || s.isStopping(connection) {
			return ErrStopping
		}
		_, keyErr := s.d.Keys.Load(st.ID)
		if st.Phase != PhaseOff && !(st.Phase == PhaseWaiting && (st.moved(c) || errors.Is(keyErr, ErrNoKey))) {
			return nil
		}
		// Off, or a file for another place, or one that can never work: nothing
		// is approved on it, so it is thrown away.
		if err := s.d.Keys.Delete(st.ID); err != nil && !errors.Is(err, ErrNoKey) {
			return err
		}
		if err := s.states.remove(st.ID); err != nil {
			return err
		}
	}

	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return fmt.Errorf("make an id: %w", err)
	}
	ca, err := NewCA(s.d.Now())
	if err != nil {
		return err
	}
	s.setLeft(connection, nil)
	s.setNoKey(connection, false)
	st = State{ID: hex.EncodeToString(id), Connection: connection, DefHash: defHash(c), Region: c.Region,
		Partition: awsscope.PartitionOf(c.RoleARN), Account: awsscope.AccountOf(c.RoleARN), Phase: PhaseWaiting, NotAfter: ca.NotAfter()}
	if err := s.d.Audit(ActionStart, connection, actor, fmt.Sprintf("account %s, region %s, setup %s, certificate %x", st.Account, st.Region, st.ID, ca.cert.SerialNumber)); err != nil {
		return fmt.Errorf("nothing was set up, the audit log could not be written: %w", err)
	}
	// The state first: a stop in between leaves a setup without a key, which
	// Recover removes, and never a key that nobody knows of.
	if err := s.states.create(st); err != nil {
		return err
	}
	if err := s.d.Keys.Save(st.ID, ca); err != nil {
		return errors.Join(err, s.states.remove(st.ID))
	}
	return nil
}

type pastedARNs struct{ anchor, profile string }

// readPasted takes the ARNs out of the file's output, as terraform output
// prints it, quoted or raw. It says where to look, never what is there. Whoever
// made the text, every ARN must be in this setup's account and region.
func readPasted(text string, st State) (pastedARNs, error) {
	text = strings.TrimSpace(text)
	if len(text) > maxPasted {
		return pastedARNs{}, errors.New("the output is too long")
	}
	var inner string
	if strings.HasPrefix(text, `"`) && json.Unmarshal([]byte(text), &inner) == nil {
		text = inner
	}
	var out struct {
		ID       string   `json:"id"`
		Account  string   `json:"account"`
		Region   string   `json:"region"`
		Anchor   string   `json:"trust_anchor_arn"`
		Profile  string   `json:"profile_arn"`
		RoleARNs []string `json:"role_arns"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return pastedARNs{}, errors.New("this is not the output of the file: paste what terraform output culibox_unattended prints")
	}
	switch {
	case out.ID != st.ID:
		return pastedARNs{}, errors.New("this output is from another setup: apply the current file, then paste its output")
	case out.Account != st.Account || out.Region != st.Region || !st.inPlace(out.Anchor, "trust-anchor") || !st.inPlace(out.Profile, "profile"):
		return pastedARNs{}, fmt.Errorf("this output is not for account %s, region %s", st.Account, st.Region)
	}
	for _, arn := range out.RoleARNs {
		if awsscope.ValidRoleARN(arn) != nil || awsscope.AccountOf(arn) != st.Account || awsscope.PartitionOf(arn) != st.Partition {
			return pastedARNs{}, fmt.Errorf("this output names a role that is not in account %s", st.Account)
		}
	}
	return pastedARNs{out.Anchor, out.Profile}, nil
}

// plan is everything on this computer that a Turn on rests on.
type plan struct {
	st    State
	conn  config.AWSConnection
	conns []config.AWSConnection
	full  []string // sentences on the connections with full access to the account
	apps  []AppsOn
	roles []AppRole
	ca    *CA
	file  string
}

func (s *Setup) plan(connection string, key keyOf) (p plan, err error) {
	var ok bool
	if p.conn, ok = s.conn(connection); !ok {
		return p, ErrNoConnection
	}
	if p.st, ok, err = s.lookup(connection); err != nil {
		return p, fmt.Errorf("%w; press Turn off", err)
	}
	switch {
	case !ok || p.st.Phase == PhaseOff:
		return p, ErrNotSetUp
	case p.st.TurningOff || s.isStopping(connection):
		return p, ErrStopping
	case p.st.moved(p.conn):
		return p, ErrMoved
	}
	apps, err := s.apps(connection)
	if err != nil {
		return p, fmt.Errorf("read the apps of this connection: %w", err)
	}
	if len(apps) == 0 {
		return p, ErrNoApps
	}
	if why := s.keyTrouble(p.st, key); why != "" {
		return p, errors.New(why)
	}
	if p.ca, err = key(p.st.ID); err != nil {
		return p, err
	}
	p.conns, p.apps, p.roles = s.d.Conns(), sortedApps(apps), rolesOf(p.st.ID, apps)
	p.full = s.fullAccess(p.st.Account, p.conns)
	if p.file, err = p.st.file(p.conn, p.apps, p.ca); err != nil {
		return p, fmt.Errorf("%w: %w", errNoFile, err)
	}
	return p, nil
}

// fullAccess names the connections that sign in with a person's own full
// access. They can change what lets the apps in like that person can, and the
// person accepted this for each of them: it is said, not refused.
func (s *Setup) fullAccess(account string, conns []config.AWSConnection) []string {
	var out []string
	for _, c := range conns {
		if !c.FullAccess() {
			continue
		}
		name := "The connection " + c.Name
		switch s.d.AccountOf(c) {
		case account:
			out = append(out, name+" signs in with your full access to this account, as you accepted. A session with it can change what lets the apps in.")
		case "":
			out = append(out, name+" signs in with your full access, as you accepted, and CuliBox cannot read to which account. If it is this one, a session with it can change what lets the apps in.")
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// report is a report on p, still without a step. It holds what the digest is
// made of.
func (p plan) report() Report {
	return Report{Steps: []Step{}, Apps: p.st.appViews(p.apps), File: p.file}
}

func (p plan) expected() expected {
	return expected{st: p.st, conns: p.conns, roles: p.roles, certPEM: p.ca.CertPEM()}
}

// digest names all that a Turn on approves: which apps, in which project, with
// which actions; the file; what was found in AWS; the roles without a pin.
func (p plan) digest(f found) string {
	type app struct {
		Project, App string
		Actions      []string
	}
	doc := struct {
		V, Connection, DefHash, ID, Account, Region, File, Anchor, Profile string
		Apps                                                               []app
		Roles                                                              []string
		Unpinned                                                           []UnpinnedRole
		Notes                                                              []string
		Noted                                                              Noted
	}{V: "unattended/1", Connection: p.st.Connection, DefHash: defHash(p.conn), ID: p.st.ID, Account: p.st.Account, Region: p.st.Region,
		File: p.file, Anchor: f.Anchor, Profile: f.Profile, Unpinned: f.Unpinned, Notes: p.notes(f), Noted: f.Noted}
	for _, a := range p.apps {
		doc.Apps = append(doc.Apps, app{a.Project, a.App, a.Actions})
	}
	for _, r := range p.roles {
		doc.Roles = append(doc.Roles, p.st.roleARN(r))
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic(err) // texts only
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// notes is what the person should know beside the list.
func (p plan) notes(f found) []string { return slices.Concat(p.full, f.Notes) }

// offered is why Start, Check and TurnOn are refused before they look at
// anything: the setting is off, or apps cannot run here, and then no trust for
// them belongs in AWS.
func (s *Setup) offered() error {
	if !s.d.Enabled() {
		return ErrSettingOff
	}
	if s.d.CannotRun != nil {
		return s.d.CannotRun()
	}
	return nil
}

// Check finds what the file made, compares every object with the file, and
// opens one session for each role. It changes no approval, and only notes the time
// when all is as approved. pasted is the file's
// output, "" to find the objects by name.
//
// It never waits for a change in AWS to spread: a role that was applied a moment
// ago may be refused, the step then says to wait a minute and press Check again.
// A wait here would hold the page without saying why, and could not know when to
// stop.
func (s *Setup) Check(ctx context.Context, connection, pasted string) (Report, error) {
	if err := s.offered(); err != nil {
		return Report{}, err
	}
	p, err := s.plan(connection, s.key())
	if err != nil {
		return Report{}, err
	}
	if strings.TrimSpace(pasted) != "" {
		arns, err := readPasted(pasted, p.st)
		if err != nil {
			rep := p.report()
			rep.Steps = append(rep.Steps, Step{Name: StepAnchor, Text: capital(err.Error()) + "."})
			return rep, nil
		}
		s.memo.Lock()
		s.pasted[p.st.ID] = arns
		s.memo.Unlock()
	}
	rep, _ := s.check(ctx, p)
	if rep.OK && p.st.Phase == PhaseOn && !rep.Changed {
		s.checked(p.st)
	}
	return rep, nil
}

// checked notes that a person's check found all as it was approved in st, which
// is what the weekly look asks. Should it not be written, that look comes all the
// same.
func (s *Setup) checked(st State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, ok, err := s.lookup(st.Connection)
	if err != nil || !ok || now.ID != st.ID || now.Phase != PhaseOn || now.Digest != st.Digest {
		return // somebody turned it off or on in the meantime
	}
	now.CheckedAt = s.d.Now()
	if s.states.write(now) == nil {
		s.setDoubt(st.ID, false)
		s.setLate(st.ID, "")
	}
}

func (s *Setup) check(ctx context.Context, p plan) (Report, found) {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	rep := p.report()
	pass := func(step, text string) { rep.Steps = append(rep.Steps, Step{step, true, text}) }
	fail := func(f *failure) (Report, found) {
		rep.Steps = append(rep.Steps, Step{f.step, false, f.text})
		rep.Unpinned = nil
		return rep, found{}
	}
	// This check asks for more than the weekly one does, so that one's own look
	// says what a failure means for the apps.
	failOn := func(reader AccountReader, f *failure) (Report, found) {
		rep.Stops = p.st.Phase == PhaseOn && s.weeklyLook(ctx, p.st, reader, p.ca, p.apps).stops()
		return fail(f)
	}
	reader, err := s.d.Account(ctx, p.conn)
	if err != nil {
		return fail(failed(StepSignIn, "CuliBox could not read AWS through this connection. Sign in to AWS, then press Check again."))
	}
	pass(StepSignIn, "CuliBox can read this account.")
	e := p.expected()
	s.memo.Lock()
	arns := s.pasted[p.st.ID]
	s.memo.Unlock()
	e.anchor, e.profile = arns.anchor, arns.profile
	f, bad := e.readOnly(ctx, reader, pass)
	if bad != nil {
		if bad.gone { // deleted since: the next check finds the new ones by name
			s.memo.Lock()
			delete(s.pasted, p.st.ID)
			s.memo.Unlock()
		}
		return failOn(reader, bad)
	}
	if bad := s.trySessions(ctx, p, f); bad != nil {
		return failOn(reader, bad)
	}
	pass(StepSessions, "Each app gets its own role, and another app's certificate is refused.")
	rep.OK, rep.Unpinned, rep.Notes, rep.Digest = true, f.Unpinned, p.notes(f), p.digest(f)
	rep.Changed = p.st.Phase == PhaseOn && rep.Digest != p.st.Digest
	return rep, f
}

// trySessions opens each role once with its app's certificate, and tries each
// with another app's, which AWS must refuse. The audit row comes first: these
// are real credentials, and the serial is their name in CloudTrail.
func (s *Setup) trySessions(ctx context.Context, p plan, f found) *failure {
	bad := make([]*failure, len(p.roles))
	each(len(p.roles), func(i int) { bad[i] = s.trySession(ctx, p, f, p.roles[i]) })
	for _, b := range bad {
		if b != nil {
			return b
		}
	}
	return nil
}

func (s *Setup) trySession(ctx context.Context, p plan, f found, role AppRole) *failure {
	other := checkOtherApp
	for _, r := range p.roles {
		if r.App != role.App {
			other = r.App
			break
		}
	}
	now, name, arn := s.d.Now(), role.Name(p.st.ID), p.st.roleARN(role)
	own, err := p.ca.Leaf(role.App, now)
	if err != nil {
		return failed(StepSessions, "%s.", capital(err.Error()))
	}
	foreign, err := p.ca.Leaf(other, now)
	if err != nil {
		return failed(StepSessions, "%s.", capital(err.Error()))
	}
	if err := s.d.Audit(ActionTest, p.st.Connection, recoverActor, fmt.Sprintf("%s, certificate %s, another app's %s", name, own.Serial(), foreign.Serial())); err != nil {
		return failed(StepSessions, "No session was tried, because the audit log could not be written.")
	}
	in := SessionInput{Region: p.st.Region, AnchorARN: f.Anchor, ProfileARN: f.Profile, RoleARN: arn, Leaf: own}
	got, err := s.d.Client.CreateSession(ctx, in, now)
	switch {
	case errors.Is(err, ErrClock):
		return failed(StepSessions, "%s. Set the clock, then press Check again.", capital(err.Error()))
	case errors.Is(err, ErrRefused):
		return failed(StepSessions, "AWS does not let the app %s in yet. A change in AWS can take a few minutes to spread: if you applied the file just now, wait a minute and press Check again. (%s)", role.App, err)
	case err != nil:
		return failed(StepSessions, "The app %s could not be tried: %s. Press Check again.", role.App, err)
	}
	who, err := s.d.Caller(ctx, p.conn, got)
	if err != nil {
		return unread(ctx, StepSessions, "who the session of the app "+role.App+" is", err)
	}
	if want := "arn:" + p.st.Partition + ":sts::" + p.st.Account + ":assumed-role/" + name + "/" + got.Serial; who != want {
		return failed(StepSessions, "AWS gave the app %s a session of another role (%s).", role.App, printable(who))
	}
	in.Leaf = foreign
	switch _, err := s.d.Client.CreateSession(ctx, in, now); {
	case err == nil:
		return failed(StepSessions, "The role of the app %s also opens for another app's certificate. %s", role.App, applyFile)
	case !errors.Is(err, ErrRefused):
		return failed(StepSessions, "Whether another app is kept out of the role of %s could not be tried: %s. Press Check again.", role.App, err)
	}
	return nil
}

// TurnOn approves, for every app on the connection, that it signs in with its
// own role. It checks again and refuses when anything differs from what the
// person saw; the error is then a *NotReadyError.
//
// The writes come in this order, and Recover handles a stop after each: the
// audit row, the state "turning on" (which holds the state before), the
// approvals in one write, the state "on".
func (s *Setup) TurnOn(ctx context.Context, connection, shownDigest string, acceptUnpinned []string, actor string) error {
	if err := s.offered(); err != nil {
		return err
	}
	p, err := s.plan(connection, s.key())
	if err != nil {
		return err
	}
	if s.d.WindowOpen(p.st.Account) {
		return ErrWindowOpen
	}
	rep, f := s.check(ctx, p)
	if !rep.OK {
		return &NotReadyError{rep, "the check does not pass any more, so nothing was turned on"}
	}
	if shownDigest == "" || rep.Digest != shownDigest {
		return &NotReadyError{rep, "the list changed since you looked at it, so nothing was turned on: look at it again"}
	}
	accepted := []string{}
	for _, u := range rep.Unpinned {
		if !slices.Contains(acceptUnpinned, u.ARN) {
			return &NotReadyError{rep, "a role without a pin was not accepted, so nothing was turned on"}
		}
		accepted = append(accepted, u.ARN)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(connection); err != nil {
		return err
	}
	// The check took a while. What it rests on here must still be the same.
	now, err := s.plan(connection, s.key())
	if err != nil {
		return err
	}
	if now.digest(f) != rep.Digest {
		return &NotReadyError{rep, "the list changed while it was checked, so nothing was turned on: press Check again"}
	}
	before := now.st
	if before.Phase == PhaseOn && before.Digest == rep.Digest {
		return nil // the same press again
	}
	if err := s.d.Audit(ActionOn, connection, actor, fmt.Sprintf("account %s, setup %s, certificate %x, %d roles for %d apps, %d roles without a pin accepted",
		before.Account, before.ID, now.ca.cert.SerialNumber, len(now.roles), len(now.apps), len(accepted))); err != nil {
		return fmt.Errorf("nothing was turned on, the audit log could not be written: %w", err)
	}
	next := State{ID: before.ID, Connection: connection, DefHash: defHash(now.conn), Region: before.Region, Partition: before.Partition, Account: before.Account,
		Phase: PhaseTurningOn, AnchorARN: f.Anchor, ProfileARN: f.Profile, Applied: now.roles, NotAfter: before.NotAfter, CheckedAt: s.d.Now(),
		AcceptedUnpinned: accepted, Noted: f.Noted, Digest: rep.Digest, Before: &before, Records: map[string]string{}}
	for _, a := range now.apps {
		if a.Live {
			next.Records[recordOf(a)] = a.Role
		}
	}
	s.setPressing(connection, true)
	defer s.setPressing(connection, false)
	s.setEnd(before.ID, endUnknown)
	undone := func(err error, left string) error {
		s.setEnd(before.ID, endRefused)
		return errors.Join(err, s.d.Audit(ActionOnUndone, connection, actor, "setup "+before.ID+", "+left))
	}
	const asBefore = "the approvals are as they were"
	if err := s.states.write(next); err != nil {
		return undone(fmt.Errorf("nothing was turned on: %w", err), asBefore)
	}
	// From here on TrustNeeded says yes, so a window that opens is a checked one.
	// One that opened during the check may not be.
	err = nil
	if s.d.WindowOpen(before.Account) {
		err = ErrWindowOpen
	} else if err = s.d.Resign(connection, actor, "the apps run without a sign-in"); err != nil {
		err = fmt.Errorf("nothing was turned on: %w", err)
	}
	if err != nil {
		left, writeErr := asBefore, s.states.write(before)
		if writeErr != nil {
			left = "not finished: " + asBefore + ", and the state still says that it is being turned on. CuliBox tries again by itself"
		}
		return undone(errors.Join(err, writeErr), left)
	}
	if err := s.allNamed(next); err != nil {
		left, undoErr := asBefore, s.undo(next, actor)
		if undoErr != nil {
			left = notUndone
		}
		return undone(errors.Join(fmt.Errorf("nothing was turned on: %w", err), undoErr), left)
	}
	if err := s.states.write(next.isOn()); err != nil {
		s.setEnd(next.ID, endOn)
		return fmt.Errorf("it is on, but CuliBox could not write that down. It tries again by itself. If it is restarted before that, look here whether this is still on: %w", err)
	}
	s.setDoubt(next.ID, false)
	return nil
}

// notUndone is the audit detail of an undo that failed.
const notUndone = "not finished: some approvals may still name the apps' own roles. The next start, Turn on or Turn off goes on with that"

// undo puts the approvals back after a Turn on that wrote them, then the state
// before it. st says so first: a state from before beside approvals of the new
// roles would, after a stop, be taken for a change that nobody approved, and end
// them. s.mu is held.
func (s *Setup) undo(st State, actor string) error {
	st.Undoing = true // lookup may say so of one that the disk does not have
	if err := s.states.write(st); err != nil {
		return err
	}
	if err := s.d.Resign(st.Connection, actor, "turning on is undone"); err != nil {
		return err
	}
	return s.states.write(*st.Before)
}

// allNamed is an error while a live record of the connection does not name a
// role of st: Resign leaves an app alone that it cannot say the sign-in of, and
// "on" would then not be true for it.
func (s *Setup) allNamed(st State) error {
	apps, err := s.apps(st.Connection)
	if err != nil {
		return err
	}
	for _, a := range sortedApps(apps) {
		if r, ok := st.applied(a.Role); a.Live && (!ok || r.App != a.App) {
			return fmt.Errorf("the approval of the app %s in the project %s could not be moved to its own AWS role: open the app and confirm it again, or turn it off there", a.App, a.Project)
		}
	}
	return nil
}

// settle finishes or undoes a Turn on that was cut off. This process knows how it
// ended (ends). After a restart the approvals say it: they were all written, or
// none, and State.Records has how they were. When none of them had to change, they
// cannot say whether that Turn on was refused, so what was accepted before it comes
// back. Nothing is finished while a Turn off is not. s.mu is held.
func (s *Setup) settle(connection string) error {
	st, ok, err := s.lookup(connection)
	if err != nil || !ok || st.Phase != PhaseTurningOn || s.isStopping(connection) {
		return nil // plan says what is wrong with it
	}
	recovered := func(err error, what string) error {
		if err != nil {
			return err
		}
		return s.d.Audit(ActionRecovered, connection, recoverActor, "setup "+st.ID+", turning on was cut off and is "+what)
	}
	undo := func() error {
		if err := s.undo(st, recoverActor); err != nil {
			return errors.Join(err, s.d.Audit(ActionOnUndone, connection, recoverActor, "setup "+st.ID+", "+notUndone))
		}
		return recovered(nil, "undone")
	}
	switch {
	case st.Undoing:
		return undo()
	case s.endOf(st.ID) == endOn:
		return recovered(s.states.write(st.isOn()), "finished")
	}
	apps, err := s.apps(connection)
	if err != nil {
		return fmt.Errorf("read the apps of this connection: %w", err)
	}
	written, off, other := false, false, false
	for _, a := range apps {
		if !a.Live {
			continue
		}
		_, isNew := st.applied(a.Role)
		was, had := st.Records[recordOf(a)]
		written = written || isNew && had && was != a.Role
		off = off || a.Role == "" && was != ""
		other = other || !isNew
	}
	switch {
	case off: // only a Turn off does that, and it could not write its state
		return s.turnOff(connection, recoverActor)
	case written && other: // some were left alone, so the others have to go back
		return undo()
	case written:
		return recovered(s.states.write(st.isOn()), "finished")
	}
	return recovered(s.states.write(*st.Before), "undone")
}

// isOn is a state "turning on" once that is finished.
func (st State) isOn() State {
	st.Phase, st.Before, st.Records = PhaseOn, nil, nil
	return st
}

func recordOf(a AppsOn) string { return a.Project + "/" + a.App }

// settled is the setup of a connection after settle.
func (s *Setup) settled(connection string) (State, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.settle(connection); err != nil {
		return State{}, false, fmt.Errorf("finish turning on the connection %s: %w", connection, err)
	}
	return s.lookup(connection)
}

const (
	noKeyNote     = "CuliBox found no key to delete here. If a copy may exist, disable the trust anchor in AWS."
	copyMayBeLeft = "no, a copy of the key may be left" // for the audit row
	unwrittenNote = "CuliBox could not write down that this is turned off. The apps are stopped and it tries again by itself, but after a restart before that they may run again. To be sure, disable the trust anchor in AWS."
	unsureNote    = "The key may still exist. To be sure, disable the trust anchor in AWS. Correct what is wrong here, then press Turn off again."
)

// TurnOff takes the power away, whatever else fails: a part that fails is
// reported and never stops the next one. The order: the state "broken", from
// which on no app gets a role; the approvals, for the person's own sign-in
// again; the key; the state "off". Recover, or the same press again, finishes
// what was cut off.
func (s *Setup) TurnOff(connection, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnOff(connection, actor)
}

func (s *Setup) turnOff(connection, actor string) error {
	if connection == "" {
		return ErrNoConnection
	}
	// The apps stop first. Nothing before that may ask the Keychain, which can be
	// silent for a long time.
	s.setStopping(connection, true)
	list, all, loadErr := s.states.load()
	mine := slices.DeleteFunc(slices.Clone(list), func(st State) bool { return st.Connection != connection })
	active := slices.DeleteFunc(slices.Clone(mine), func(st State) bool { return st.Phase == PhaseOff })
	var damaged []damagedSetup // of this connection, when it has no other
	if len(active) == 0 {
		damaged = slices.DeleteFunc(slices.Clone(all), func(d damagedSetup) bool { return d.connection != connection })
	}
	unknown := len(active)+len(damaged) == 0
	if unknown && loadErr == nil {
		if apps, err := s.apps(connection); err == nil && !lost(apps) { // it is off
			s.setStopping(connection, false)
			if _, ok := s.conn(connection); !ok && len(mine) == 0 {
				return ErrNoConnection
			}
			return nil
		}
	}
	var errs []error
	if loadErr != nil {
		errs = append(errs, fmt.Errorf("the key was not deleted: %w", loadErr), errors.New(unsureNote))
	}
	var early []error // matter only when the end is not reached
	for i := range active {
		st := &active[i]
		st.stop()
		if err := s.states.write(*st); err != nil {
			early = append(early, err, errors.New(unwrittenNote))
		}
	}
	resignErr := s.d.Resign(connection, actor, "the apps use your own sign-in again")
	if resignErr != nil {
		errs = append(errs, fmt.Errorf("the apps still wait for a new approval: %w", resignErr))
	} else if apps, err := s.apps(connection); err == nil {
		s.setLeft(connection, apps)
	}

	var stray []damagedSetup
	var other bool
	var strayErr error
	if unknown && loadErr == nil { // whose key is where is not known
		stray, other, strayErr = s.stray(list, all)
	}
	clear, noKey := loadErr == nil, false
	for _, st := range active {
		note := ""
		if !st.KeyGone {
			switch err := s.deleteKey(st.ID); {
			case errors.Is(err, ErrNoKey):
				note = noKeyNote
			case err != nil:
				errs = append(errs, err, errors.New(unsureNote))
				st.Broken = capital(err.Error()) + ". " + unsureNote
				errs = append(errs, s.states.write(st))
				clear = false
				continue
			}
		}
		if resignErr != nil {
			st.KeyGone, st.Note = true, note
			errs, clear = append(errs, s.states.write(st)), false
			continue
		}
		if note == "" {
			note = st.Note
		}
		noKey = noKey || note == noKeyNote
		if err := s.states.write(State{ID: st.ID, Connection: connection, Region: st.Region, Partition: st.Partition, Account: st.Account,
			AnchorARN: st.AnchorARN, Phase: PhaseOff, Note: note}); err != nil {
			errs, clear = append(errs, err), false
		}
	}
	for _, d := range damaged {
		had, err := s.drop(d.id)
		if err != nil {
			errs, clear = append(errs, err), false
		} else if !had {
			s.setNoKey(connection, true)
			noKey = true
		}
	}
	if clear {
		s.setStopping(connection, false)
	} else {
		errs = append(errs, early...)
	}
	finished := "yes"
	if !clear || resignErr != nil {
		finished = "no"
	} else if noKey { // it may be under another name: a Keychain item has the path of the data folder in it
		finished = copyMayBeLeft
	}
	switch {
	case !unknown || loadErr != nil:
	case len(all)+len(stray) > 0:
		// Whose key those hold is not known, and only a press that names one may
		// delete it.
		finished = "no"
		errs = append(errs, errors.New("the apps use your own sign-in again. The key may be in one of the damaged setups: turn that off too"))
	case strayErr != nil:
		finished = "no"
		s.setNoKey(connection, true)
		errs = append(errs, fmt.Errorf("the apps use your own sign-in again. Whether a key is left is not known: %w", strayErr), errors.New(noKeyNote))
	default:
		// There was a key, and nothing here says under which id.
		finished = copyMayBeLeft
		s.setNoKey(connection, true)
		if other { // it can hide this one's
			errs = append(errs, errors.New("the apps use your own sign-in again. CuliBox lost this setup, and its key may still be in the Keychain"), errors.New(noKeyNote))
		}
	}
	var ids []string
	for _, st := range active {
		ids = append(ids, st.ID)
	}
	for _, d := range damaged {
		ids = append(ids, d.id)
	}
	errs = append(errs, s.auditOff(connection, actor, ids, finished))
	return errors.Join(errs...)
}

// stop makes st the state of a Turn off that is not finished.
func (st *State) stop() {
	st.Phase, st.TurningOff, st.Before, st.Broken = PhaseBroken, true, nil, capital(ErrStopping.Error())+"."
	st.Undoing, st.MayPass, st.Records = false, false, nil
}

// stopAgain goes on with the Turn offs whose state could not be written: only the
// memory of this process stops those apps. Once the state can be written, that is
// one more press; until then nothing is done, and no row is written.
func (s *Setup) stopAgain() error {
	s.memo.Lock()
	names := sortedKeys(s.stopping)
	s.memo.Unlock()
	var errs []error
	for _, name := range names {
		errs = append(errs, s.stopOne(name))
	}
	return errors.Join(errs...)
}

func (s *Setup) stopOne(connection string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.isStopping(connection) {
		return nil // the press was still running, and finished it
	}
	list, _, err := s.states.load()
	written := false
	for _, st := range list {
		if st.Connection != connection || st.Phase == PhaseOff || st.TurningOff {
			continue
		}
		st.stop()
		if err = s.states.write(st); err != nil {
			break
		}
		written = true
	}
	if err != nil {
		return fmt.Errorf("the Turn off of the connection %s is not finished: %w", connection, err)
	}
	if !written {
		return nil // the state says it already, and the page what to do
	}
	return s.turnOff(connection, recoverActor)
}

func (s *Setup) auditOff(connection, actor string, ids []string, finished string) error {
	if err := s.d.Audit(ActionOff, connection, actor, "setup "+cmp.Or(strings.Join(ids, " "), "unknown")+", finished: "+finished); err != nil {
		return fmt.Errorf("it was turned off, but the audit log could not be written: %w", err)
	}
	return nil
}

// deleteKey is Keys.Delete, and still says yes for a key that it deleted before.
func (s *Setup) deleteKey(id string) error {
	err := s.d.Keys.Delete(id)
	s.memo.Lock()
	defer s.memo.Unlock()
	if errors.Is(err, ErrNoKey) && s.deleted[id] {
		return nil
	}
	s.deleted[id] = s.deleted[id] || err == nil
	return err
}

// drop deletes the key and all that is left of a damaged setup. had is whether
// there was a key.
func (s *Setup) drop(id string) (had bool, err error) {
	err = s.deleteKey(id)
	if err != nil && !errors.Is(err, ErrNoKey) {
		return false, errors.Join(err, errors.New(unsureNote))
	}
	return err == nil, s.states.remove(id)
}

func (s *Setup) foundNoKey(connection string) bool {
	s.memo.Lock()
	defer s.memo.Unlock()
	return s.noKey[connection]
}

func (s *Setup) setNoKey(connection string, yes bool) {
	s.memo.Lock()
	defer s.memo.Unlock()
	if delete(s.noKey, connection); yes {
		s.noKey[connection] = true
	}
}

// SetupItem is a setup that no connection shows: it is damaged, or its
// connection was removed or renamed.
type SetupItem struct {
	ID         string `json:"id"`
	Connection string `json:"connection,omitempty"` // "" = not known
	Damaged    bool   `json:"damaged"`
	Account    string `json:"account,omitempty"`
	Region     string `json:"region,omitempty"`
	AnchorARN  string `json:"anchor_arn,omitempty"`
	Text       string `json:"text"` // what is wrong, and what to do
}

// load is states.load, and a key whose folder is gone as one more damaged setup.
// strayErr says that it could not be asked for such a key. It runs a program on
// macOS, so what an app's step asks (lookup) does not come here: a record without
// a setup is refused there anyway.
//
// With the setting off it is asked only when something here says that there ever
// was a setup: the folder, usedFile, or an app's record. Who never used this
// must not lose a write window to a Keychain that fails or is silent, nor read
// about it. What is missed then is a key whose data folder was replaced whole,
// until the setting is on.
func (s *Setup) load() (list []State, damaged []damagedSetup, strayErr, err error) {
	return s.loadWith(s.d.LiveRoles)
}

func (s *Setup) loadWith(live func() ([]LiveRole, error)) (list []State, damaged []damagedSetup, strayErr, err error) {
	if list, damaged, err = s.states.load(); err != nil {
		return nil, nil, nil, err
	}
	if !s.d.Enabled() && !s.states.used() {
		if roles, _ := live(); len(roles) == 0 {
			return list, damaged, nil, nil
		}
	}
	stray, _, strayErr := s.stray(list, damaged)
	return list, append(damaged, stray...), strayErr, nil
}

// stray looks for a key whose folder is gone: on macOS a key is in the Keychain
// and outlives the folder. The Keychain gives one item only, so while other setups
// have a folder such a key can stay unseen, until those are turned off: other says
// that it gave the key of one of these.
func (s *Setup) stray(list []State, damaged []damagedSetup) (found []damagedSetup, other bool, err error) {
	if s.d.Keys == nil {
		return nil, false, nil
	}
	id, err := s.d.Keys.Any()
	switch {
	case errors.Is(err, ErrNoKey):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case slices.ContainsFunc(list, func(st State) bool { return st.ID == id }) || slices.ContainsFunc(damaged, func(d damagedSetup) bool { return d.id == id }):
		return nil, true, nil
	}
	return []damagedSetup{{id: id, why: "its folder is gone, and its key is still in the macOS Keychain"}}, false, nil
}

// Setups are the setups to clear up by their id (TurnOffSetup). Beside an error
// there can be some: those that are known.
func (s *Setup) Setups() ([]SetupItem, error) {
	list, damaged, strayErr, err := s.load()
	if err != nil {
		return nil, err
	}
	out := []SetupItem{}
	for _, d := range damaged {
		of := " Its connection is not known."
		if d.connection != "" {
			of = " It was made for the connection " + d.connection + "."
		}
		out = append(out, SetupItem{ID: d.id, Connection: d.connection, Damaged: true,
			Text: capital(d.err().Error()) + "." + of + " Correct that, or turn the setup off: this deletes its key."})
	}
	for _, st := range list {
		if _, ok := s.conn(st.Connection); ok || st.Phase == PhaseOff {
			continue
		}
		out = append(out, SetupItem{ID: st.ID, Connection: st.Connection, Account: st.Account, Region: st.Region, AnchorARN: st.AnchorARN,
			Text: "The connection " + st.Connection + " was removed or renamed, and CuliBox still has the key that this setup made for account " + st.Account + ". Turn the setup off: this deletes the key."})
	}
	return out, strayErr
}

// TurnOffSetup is TurnOff for one setup, by its id.
func (s *Setup) TurnOffSetup(id, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, damaged, err := s.states.load()
	if err != nil {
		return fmt.Errorf("nothing was turned off: %w", err)
	}
	for _, st := range list {
		if st.ID == id {
			return s.turnOff(st.Connection, actor)
		}
	}
	at := func() int { return slices.IndexFunc(damaged, func(d damagedSetup) bool { return d.id == id }) }
	i := at()
	if i < 0 {
		stray, _, err := s.stray(list, damaged)
		if err != nil {
			return fmt.Errorf("nothing was turned off: %w", err)
		}
		damaged = append(damaged, stray...)
		i = at()
	}
	if i < 0 {
		return ErrNoSetup
	}
	name := damaged[i].connection
	if name != "" && !slices.ContainsFunc(list, func(st State) bool { return st.Connection == name && st.Phase != PhaseOff }) {
		return s.turnOff(name, actor) // its apps too
	}
	finished := "yes"
	if had, dropErr := s.drop(id); dropErr != nil {
		finished, err = "no", dropErr
	} else if !had { // no connection's page can show it, so this answer does
		finished, err = copyMayBeLeft, errors.New(noKeyNote)
	}
	return errors.Join(err, s.auditOff(cmp.Or(name, "unknown"), actor, []string{id}, finished))
}

// setLeft notes the apps whose live approval still names a role of their own
// after a Turn off. Resign leaves an app alone that never signed in as the person,
// or whose project does not have the connection any more.
func (s *Setup) setLeft(connection string, apps []AppsOn) {
	s.memo.Lock()
	defer s.memo.Unlock()
	delete(s.left, connection)
	for _, a := range sortedApps(apps) {
		if a.Live && a.Role != "" {
			s.left[connection] = append(s.left[connection], a)
		}
	}
}

// whoLeft names those that still wait: on, and not confirmed since.
func (s *Setup) whoLeft(connection string, now []AppsOn) string {
	s.memo.Lock()
	defer s.memo.Unlock()
	var names []string
	for _, l := range s.left[connection] {
		if slices.ContainsFunc(now, func(a AppsOn) bool {
			return a.Project == l.Project && a.App == l.App && !(a.Live && a.Role == "")
		}) {
			names = append(names, l.App+" in the project "+l.Project)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "These apps could not go back to your own sign-in and do not run now: " + strings.Join(names, ", ") + ". Open each one and confirm it again, or turn it off there."
}

func (s *Setup) setStopping(connection string, yes bool) {
	s.memo.Lock()
	defer s.memo.Unlock()
	if yes {
		s.stopping[connection] = true
	} else {
		delete(s.stopping, connection)
	}
}

// Recover finishes or undoes what a stop of CuliBox cut off. Call it at start,
// once Apps and Resign work.
func (s *Setup) Recover() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, _, err := s.states.load()
	errs := []error{err}
	for _, st := range list {
		switch {
		case st.Phase == PhaseTurningOn:
			errs = append(errs, s.settle(st.Connection))
		case st.TurningOff:
			errs = append(errs, s.turnOff(st.Connection, recoverActor))
		case st.Phase == PhaseWaiting:
			if _, err := s.d.Keys.Load(st.ID); errors.Is(err, ErrNoKey) {
				errs = append(errs, s.states.remove(st.ID))
			}
		}
	}
	return errors.Join(errs...)
}

// Recheck repeats what of Check only reads, for each connection that is on and
// was not checked for a week, once a Turn on that was cut off is finished or undone.
// Call it every few minutes; it limits itself. A read
// that fails says nothing and is tried again later, as is a connection nobody is
// signed in to.
//
// A difference that lets somebody do more than was approved makes the phase
// broken at once, until a person looks. One that only takes something away has to
// be there at a second look some minutes later, and once it is over the apps go
// on: it may be one odd answer of AWS.
//
// Before that, and whatever the setting says, it goes on with a Turn off that
// could not be written.
func (s *Setup) Recheck(ctx context.Context) error {
	errs := []error{s.stopAgain()}
	if !s.d.Enabled() {
		return errors.Join(errs...)
	}
	list, _, err := s.states.load()
	errs = append(errs, err)
	for _, st := range list {
		tried := false
		if st.Phase == PhaseTurningOn {
			if tried = !s.isPressing(st.Connection) && s.mayTry(st.ID); !tried {
				continue
			}
			var ok bool
			var err error
			if st, ok, err = s.settled(st.Connection); err != nil || !ok {
				errs = append(errs, err)
				continue
			}
		}
		due := st.Phase == PhaseOn && s.d.Now().Sub(st.CheckedAt).Abs() >= recheckAfter || st.Phase == PhaseBroken && st.MayPass
		if !due || !tried && !s.mayTry(st.ID) {
			continue
		}
		on := st
		on.Phase = PhaseOn
		if s.unusable(on, s.key()) != "" {
			continue // refused already, with its own reason
		}
		errs = append(errs, s.recheck(ctx, st))
	}
	return errors.Join(errs...)
}

func (s *Setup) mayTry(id string) bool {
	s.memo.Lock()
	defer s.memo.Unlock()
	now, wait := s.d.Now(), recheckRetry
	if s.doubt[id] {
		wait = recheckAgain
	}
	if last, ok := s.tried[id]; ok && now.Sub(last).Abs() < wait {
		return false
	}
	s.tried[id] = now
	return true
}

// setDoubt returns what it was before.
func (s *Setup) setDoubt(id string, yes bool) (was bool) {
	s.memo.Lock()
	defer s.memo.Unlock()
	was = s.doubt[id]
	if delete(s.doubt, id); yes {
		s.doubt[id] = true
	}
	return was
}

func (s *Setup) setLate(id, why string) {
	s.memo.Lock()
	defer s.memo.Unlock()
	s.late[id] = why
}

func (s *Setup) whyLate(id string) string {
	s.memo.Lock()
	defer s.memo.Unlock()
	return cmp.Or(s.late[id], "Press Check to look now.")
}

func (s *Setup) recheck(ctx context.Context, st State) error {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	c, ok := s.conn(st.Connection)
	if !ok {
		return nil
	}
	reader, err := s.d.Account(ctx, c)
	if err != nil {
		s.setLate(st.ID, "Nobody was signed in to AWS through this connection when it tried since. Sign in, then press Check.")
		return nil
	}
	ca, err := s.d.Keys.Load(st.ID)
	if err != nil {
		return err
	}
	apps, err := s.apps(st.Connection)
	if err != nil {
		s.setLate(st.ID, capital(err.Error())+".")
		return fmt.Errorf("the weekly check of the connection %s: read its apps: %w", st.Connection, err)
	}
	bad := s.weeklyLook(ctx, st, reader, ca, apps)
	if bad != nil && !bad.stops() {
		s.setLate(st.ID, bad.text)
		return fmt.Errorf("the weekly check of the connection %s: %s", st.Connection, bad.text)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now, ok, err := s.lookup(st.Connection)
	if err != nil || !ok || now.ID != st.ID || now.Phase != st.Phase || now.MayPass != st.MayPass || now.Digest != st.Digest {
		return err // somebody turned it off or on in the meantime
	}
	if bad == nil {
		s.setDoubt(st.ID, false)
		if now.Phase == PhaseBroken {
			if err := s.d.Audit(ActionMended, st.Connection, recoverActor, "setup "+st.ID+", AWS has all that was approved again"); err != nil {
				return err
			}
		}
		s.setLate(st.ID, "")
		now.Phase, now.Broken, now.MayPass, now.CheckedAt = PhaseOn, "", false, s.d.Now()
		return s.states.write(now)
	}
	if bad.less {
		if now.Phase == PhaseBroken {
			return nil // still, or again
		}
		if !s.setDoubt(st.ID, true) {
			s.setLate(st.ID, "The last look found something odd, and CuliBox looks again in a few minutes: "+bad.text)
			return nil
		}
	}
	s.setDoubt(st.ID, false)
	s.setLate(st.ID, "")
	now.Phase, now.Broken, now.MayPass = PhaseBroken, "The weekly check found a change in AWS. "+bad.text, bad.less
	err = s.states.write(now)
	return errors.Join(err, s.d.Audit(ActionBroken, st.Connection, recoverActor, "setup "+st.ID+", "+bad.step+" differs from what was approved"))
}

// weeklyLook compares AWS with what was approved in st, as the weekly check
// does. It changes nothing and opens no session. nil: all is as approved.
func (s *Setup) weeklyLook(ctx context.Context, st State, reader AccountReader, ca *CA, apps []AppsOn) *failure {
	// Two files are right: the one that was approved, and the current one, which a
	// person may have applied without pressing Turn on yet. So a role that only one
	// of them has may be there or not.
	e := expected{st: st, conns: s.d.Conns(), certPEM: ca.CertPEM(), anchor: st.AnchorARN, profile: st.ProfileARN}
	current := rolesOf(st.ID, apps)
	in := func(list []AppRole, r AppRole) bool {
		return slices.ContainsFunc(list, func(o AppRole) bool { return st.roleARN(o) == st.roleARN(r) })
	}
	for _, r := range st.Applied {
		if in(current, r) {
			e.roles = append(e.roles, r)
		} else {
			e.also = append(e.also, r)
		}
	}
	for _, r := range current {
		if !in(st.Applied, r) {
			e.also = append(e.also, r)
		}
	}
	f, bad := e.readOnly(ctx, reader, func(string, string) {})
	if bad != nil {
		return bad
	}
	for _, u := range f.Unpinned {
		if !slices.Contains(st.AcceptedUnpinned, u.ARN) {
			return failed(StepOthers, "Another profile now opens the role %s to CuliBox's certificate: %s.", u.ARN, u.Why)
		}
	}
	return st.Noted.changed(st, f.Noted)
}

// SignIn is how an app signs in on a connection now: with t, or own, the
// person's sign-in. prev is the target of the app's latest record there. It is
// for the signer of the apps service, and never waits for a Turn on or Turn off.
//
// Those two change the way first and the records after it. resigning is the call
// that changes the records (Deps.Resign). Any other caller in between gets an
// error for a record that is not changed yet: the new way would look like a
// change nobody approved, and end the approval.
func (s *Setup) SignIn(connection, app string, actions []string, prev *permission.Target, resigning bool) (t permission.Target, own bool, err error) {
	stopping := s.isStopping(connection) // before the state: Turn off sets it first and clears it last
	st, ok, err := s.lookup(connection)
	premade := prev != nil && prev.NarrowedBy == permission.PremadeRole
	switch {
	case stopping || err == nil && st.TurningOff:
		if premade && !resigning {
			return t, false, ErrStopping
		}
		return t, true, nil
	case err != nil:
		return t, false, fmt.Errorf("%w: %w", ErrBroken, err)
	case !ok && premade:
		return t, false, ErrLost
	case !ok || st.Phase == PhaseOff || st.Phase == PhaseWaiting:
		return t, true, nil
	case st.Undoing && resigning:
		if st = *st.Before; st.Phase == PhaseOff || st.Phase == PhaseWaiting {
			return t, true, nil
		}
	case st.Phase == PhaseTurningOn && !resigning:
		if !premade || st.Undoing {
			return t, false, ErrTurningOn
		}
		if r, ok := st.applied(prev.Identity); !ok || r.App != app {
			return t, false, ErrTurningOn
		}
	}
	return st.roleFor(app, actions, prev), false, nil
}

// Signs reports whether the apps of a connection sign in with their own role.
// It stays true while the setup is broken: then they are refused, and never
// fall back to the person's sign-in. Only Turn off ends it. An error means that
// it is not known, and is never to be read as no.
func (s *Setup) Signs(connection string) (bool, error) {
	if s.isStopping(connection) {
		return false, nil
	}
	st, ok, err := s.lookup(connection)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrBroken, err)
	}
	return ok && !st.TurningOff && (st.Phase == PhaseTurningOn || st.Phase == PhaseOn || st.Phase == PhaseBroken), nil
}

// TrustNeeded reports whether a write window in the account must leave the apps'
// trust alone. The setting does not matter: switched off, the apps stop, but
// what lets them in is still in AWS. It errs on yes: a state that cannot be read
// may be of any account, and so may a key that cannot be looked for (see load for
// when it is). When a setup is lost, the apps' records still name its account: AWS
// lets them in until somebody presses Turn off. unsure then says what is wrong and
// what to do; it is "" when the account is known to have it.
func (s *Setup) TrustNeeded(account string) (needed bool, unsure string) {
	live := sync.OnceValues(s.d.LiveRoles)
	list, damaged, strayErr, err := s.loadWith(live)
	if slices.ContainsFunc(list, func(st State) bool {
		return st.Account == account && (st.Phase == PhaseTurningOn || st.Phase == PhaseOn || st.Phase == PhaseBroken)
	}) {
		return true, ""
	}
	if err != nil {
		return true, capital(err.Error()) + "."
	}
	if len(damaged) > 0 {
		return true, capital(damaged[0].err().Error()) + ", or turn that setup off under Credentials."
	}
	if strayErr != nil {
		return true, capital(strayErr.Error()) + "."
	}
	roles, err := live()
	for _, r := range roles {
		// A setup that is there says itself whether it is on. After a Turn off a
		// record can still name a role, and the key for it is deleted.
		if r.Account == account && !slices.ContainsFunc(list, func(st State) bool { return st.Connection == r.Connection && st.Account == account }) {
			return true, fmt.Sprintf("CuliBox lost the setup of the connection %s, and the app %s in the project %s is still approved for an AWS role of its own. Under Credentials press Turn off for that connection, or turn the app off. What you applied in AWS still lets that app in: also run terraform destroy there, or disable the trust anchor.", r.Connection, r.App, r.Project)
		}
	}
	if err != nil && (len(roles) > 0 || s.states.used()) {
		return true, "Which apps are approved for an AWS role of their own cannot be read: " + err.Error() + "."
	}
	return false, ""
}

// RoleFor is the target for a new record of an app: the role in prev while that
// is applied and holds every action, else the role this list of actions gets,
// applied or not. Without a setup the target has no account and no identity,
// and so covers nothing.
func (s *Setup) RoleFor(connection, app string, actions []string, prev *permission.Target) permission.Target {
	st, ok, err := s.lookup(connection)
	if err != nil || !ok || st.Phase == PhaseOff {
		return permission.Target{Provider: permission.ProviderAWS, Connection: connection, NarrowedBy: permission.PremadeRole,
			Actions: AppRole{Actions: actions}.sorted().Actions}
	}
	return st.roleFor(app, actions, prev)
}

func (st State) roleFor(app string, actions []string, prev *permission.Target) permission.Target {
	want := AppRole{App: app, Actions: actions}.sorted()
	t := permission.Target{Provider: permission.ProviderAWS, Connection: st.Connection, NarrowedBy: permission.PremadeRole, Actions: want.Actions,
		Account: st.Account, Region: st.Region, Identity: st.roleARN(want)}
	if prev != nil && prev.NarrowedBy == permission.PremadeRole && prev.Account == st.Account {
		if r, ok := st.applied(prev.Identity); ok && r.App == app && holds(r.Actions, want.Actions) {
			t.Identity = prev.Identity
		}
	}
	return t
}

// Role is what a step of app signs in with: exactly the role its approved record
// names. The error is ErrNotCovered, ErrBroken or ErrOff, with the reason.
func (s *Setup) Role(t permission.Target, app string) (*SignRole, error) {
	if t.Provider != permission.ProviderAWS || t.NarrowedBy != permission.PremadeRole || len(t.Actions) == 0 {
		return nil, fmt.Errorf("%w: its approval names no role", ErrNotCovered)
	}
	st, ok, err := s.lookup(t.Connection)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrBroken, err)
	case !ok:
		return nil, fmt.Errorf("%w: CuliBox has no setup for it any more; press Turn off, or set it up again", ErrBroken)
	case st.Phase == PhaseOff || st.Phase == PhaseWaiting:
		return nil, ErrOff
	}
	if why := s.unusable(st, s.key()); why != "" {
		return nil, fmt.Errorf("%w: %s", ErrBroken, why)
	}
	r, ok := st.applied(t.Identity)
	if !ok || t.Account != st.Account || r.App != app || !holds(r.Actions, t.Actions) {
		return nil, fmt.Errorf("%w: apply the current file, then turn it on again", ErrNotCovered)
	}
	return &SignRole{Setup: st.ID, Connection: t.Connection, AnchorARN: st.AnchorARN, ProfileARN: st.ProfileARN, RoleARN: t.Identity, Region: st.Region, App: app}, nil
}
