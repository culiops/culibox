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
	recheckRetry  = time.Hour          // between tries, while nobody is signed in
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
	ErrWindowOpen   = errors.New("a write window is open in this account: wait until it ends, or end it, then turn this on")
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
	// Role is the role in the app's live approval, or live trial, on this
	// connection; "" when that signs in another way or there is none.
	Role string
}

// SignRole is what a step needs to sign in as its app's role. It has the fields
// of broker.UnattendedRole, which this package cannot import.
type SignRole struct {
	Connection, AnchorARN, ProfileARN, RoleARN, Region, App string
}

// Deps are what Setup reaches the rest of CuliBox through.
type Deps struct {
	Keys    Keys
	Dir     string      // the data folder
	Enabled func() bool // the setting apps_unattended; nil = off
	// Conns are the AWS connections as they are now, and every binding that a
	// project holds itself, with an empty name: its write role counts too.
	Conns func() []config.AWSConnection
	Apps  func(connection string) ([]AppsOn, error)
	// Resign writes a new record for every app on the connection, for how it
	// signs in now, in one store write. It may call Signs, RoleFor and Role,
	// and nothing else of Setup.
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
	// Caller is who AWS says a session is; nil asks AWS.
	Caller func(ctx context.Context, c config.AWSConnection, s Session) (string, error)
	Audit  func(action, name, actor, detail string) error
	Now    func() time.Time // nil = time.Now
}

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
	// pasted are the ARNs a person gave for a setup, by its id.
	pasted map[string]pastedARNs
	tried  map[string]time.Time // the last recheck, by setup id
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
	if d.Caller == nil {
		d.Caller = callerARN
	}
	return &Setup{d: d, states: states{foldersOf(d.Dir)}, stopping: map[string]bool{}, pasted: map[string]pastedARNs{}, tried: map[string]time.Time{}}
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
// means that what CuliBox kept is lost, damaged or not clear.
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
	if len(damaged) > 0 && (!ok || st.Phase == PhaseOff) {
		return State{}, false, fmt.Errorf("what CuliBox kept about a setup cannot be trusted or is lost (unattended/%s in the data folder)", strings.Join(damaged, ", "))
	}
	return st, ok, nil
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
func (s *Setup) unusable(st State) string {
	if s.isStopping(st.Connection) && !st.TurningOff {
		return ErrStopping.Error()
	}
	if st.Phase == PhaseBroken {
		return st.Broken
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
	return s.keyTrouble(st)
}

func (s *Setup) keyTrouble(st State) string {
	_, err := s.d.Keys.Load(st.ID)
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
	SmallerFile      bool      `json:"smaller_file,omitempty"` // the applied roles allow more than the apps ask for now
	EndsSoon         string    `json:"ends_soon,omitempty"`
	Broken           string    `json:"broken,omitempty"`
	Note             string    `json:"note,omitempty"`
	AnchorARN        string    `json:"anchor_arn,omitempty"`
	AcceptedUnpinned []string  `json:"accepted_unpinned,omitempty"`
	CheckedAt        time.Time `json:"checked_at,omitzero"`
	NotAfter         time.Time `json:"not_after,omitzero"`
}

// View is the connection as it is now. It asks nothing of AWS.
func (s *Setup) View(connection string) (View, error) {
	c, ok := s.conn(connection)
	if !ok {
		return View{}, ErrNoConnection
	}
	v := View{Connection: connection, Enabled: s.d.Enabled(), RightKind: !c.SSODirect(), Phase: PhaseOff, Apps: []AppView{},
		Account: awsscope.AccountOf(c.RoleARN), Region: c.Region}
	apps, err := s.d.Apps(connection)
	if err != nil {
		return View{}, fmt.Errorf("read the apps of this connection: %w", err)
	}
	st, ok, err := s.lookup(connection)
	if err != nil {
		v.Phase, v.Broken = PhaseBroken, err.Error()
	} else if ok {
		v.Phase, v.Broken, v.Note, v.AnchorARN = st.Phase, st.Broken, st.Note, st.AnchorARN
		v.Account, v.Region = st.Account, st.Region
		v.AcceptedUnpinned, v.CheckedAt, v.NotAfter = st.AcceptedUnpinned, st.CheckedAt, st.NotAfter
	}
	running := v.Phase == PhaseOn || v.Phase == PhaseTurningOn
	if running || v.Phase == PhaseBroken && err == nil {
		if why := s.unusable(st); why != "" {
			v.Phase, v.Broken, running = PhaseBroken, why, false
		}
	}
	covered := true
	for _, a := range sortedApps(apps) {
		role, applied := st.applied(a.Role)
		if !applied || role.App != a.App || !holds(role.Actions, a.Actions) {
			_, applied = st.applied(st.roleARN(AppRole{App: a.App, Actions: a.Actions}))
		}
		covered = covered && applied
		v.Apps = append(v.Apps, AppView{Project: a.Project, App: a.App, Actions: a.Actions, Covered: applied})
	}
	fileErr := error(nil)
	if ok && v.Phase != PhaseOff && !st.TurningOff && !st.moved(c) {
		if ca, err := s.d.Keys.Load(st.ID); err == nil && len(apps) > 0 {
			v.File, fileErr = st.file(c, apps, ca)
		}
	}
	if running && covered && len(apps) > 0 {
		v.SmallerFile = !sameRoles(st, rolesOf(st.ID, apps))
	}
	if left := st.NotAfter.Sub(s.d.Now()); running && left < certWarnDays*24*time.Hour {
		v.EndsSoon = fmt.Sprintf("CuliBox's certificate ends on %s. Before that, turn this off, then set it up again to get a new one.", st.NotAfter.Format("2 Jan 2006"))
	}
	v.Next = s.next(v, st, covered)
	if fileErr != nil {
		v.Next = "There is no file for these apps: " + fileErr.Error() + "."
	}
	return v, nil
}

// next is what the person does now.
func (s *Setup) next(v View, st State, covered bool) string {
	switch {
	case v.Phase == PhaseBroken && (st.TurningOff || st.ID == "" || s.isStopping(v.Connection)):
		return "Press Turn off. The apps on this connection do not run until then."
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
	if !s.d.Enabled() {
		return View{}, ErrSettingOff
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
	st = State{ID: hex.EncodeToString(id), Connection: connection, DefHash: defHash(c), Region: c.Region,
		Partition: awsscope.PartitionOf(c.RoleARN), Account: awsscope.AccountOf(c.RoleARN), Phase: PhaseWaiting, NotAfter: ca.NotAfter()}
	if err := s.d.Audit(ActionStart, connection, actor, fmt.Sprintf("account %s, region %s, setup %s, certificate %x", st.Account, st.Region, st.ID, ca.cert.SerialNumber)); err != nil {
		return fmt.Errorf("nothing was set up, the audit log could not be written: %w", err)
	}
	// The state first: a stop in between leaves a setup without a key, which
	// Recover removes, and never a key that nobody knows of.
	if err := s.states.write(st); err != nil {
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
	apps  []AppsOn
	roles []AppRole
	ca    *CA
	file  string
}

func (s *Setup) plan(connection string) (p plan, err error) {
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
	apps, err := s.d.Apps(connection)
	if err != nil {
		return p, fmt.Errorf("read the apps of this connection: %w", err)
	}
	if len(apps) == 0 {
		return p, ErrNoApps
	}
	if why := s.keyTrouble(p.st); why != "" {
		return p, errors.New(why)
	}
	if p.ca, err = s.d.Keys.Load(p.st.ID); err != nil {
		return p, err
	}
	p.conns, p.apps, p.roles = s.d.Conns(), sortedApps(apps), rolesOf(p.st.ID, apps)
	p.file, err = p.st.file(p.conn, p.apps, p.ca)
	return p, err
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
	}{V: "unattended/1", Connection: p.st.Connection, DefHash: defHash(p.conn), ID: p.st.ID, Account: p.st.Account, Region: p.st.Region,
		File: p.file, Anchor: f.Anchor, Profile: f.Profile, Unpinned: f.Unpinned}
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

// Check finds what the file made, compares every object with the file, and
// opens one session for each role. It changes no approval. pasted is the file's
// output, "" to find the objects by name.
//
// It never waits for a change in AWS to spread: a role that was applied a moment
// ago may be refused, the step then says to wait a minute and press Check again.
// A wait here would hold the page without saying why, and could not know when to
// stop.
func (s *Setup) Check(ctx context.Context, connection, pasted string) (Report, error) {
	if !s.d.Enabled() {
		return Report{}, ErrSettingOff
	}
	p, err := s.plan(connection)
	if err != nil {
		return Report{}, err
	}
	if strings.TrimSpace(pasted) != "" {
		arns, err := readPasted(pasted, p.st)
		if err != nil {
			return Report{Steps: []Step{{Name: StepAnchor, Text: capital(err.Error()) + "."}}}, nil
		}
		s.memo.Lock()
		s.pasted[p.st.ID] = arns
		s.memo.Unlock()
	}
	rep, _ := s.check(ctx, p)
	return rep, nil
}

func (s *Setup) check(ctx context.Context, p plan) (Report, found) {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	rep := Report{Steps: []Step{}}
	pass := func(step, text string) { rep.Steps = append(rep.Steps, Step{step, true, text}) }
	fail := func(f *failure) (Report, found) {
		rep.Steps = append(rep.Steps, Step{f.step, false, f.text})
		rep.Unpinned = nil
		return rep, found{}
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
		return fail(bad)
	}
	if bad := s.trySessions(ctx, p, f); bad != nil {
		return fail(bad)
	}
	pass(StepSessions, "Each app gets its own role, and another app's certificate is refused.")
	rep.OK, rep.Unpinned, rep.Digest = true, f.Unpinned, p.digest(f)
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
	if !s.d.Enabled() {
		return ErrSettingOff
	}
	p, err := s.plan(connection)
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
	now, err := s.plan(connection)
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
		AcceptedUnpinned: accepted, Digest: rep.Digest, Before: &before}
	undone := func(err error) error {
		return errors.Join(err, s.d.Audit(ActionOnUndone, connection, actor, "setup "+before.ID+", the approvals were not written"))
	}
	if err := s.states.write(next); err != nil {
		return undone(fmt.Errorf("nothing was turned on: %w", err))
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
		return undone(errors.Join(err, s.states.write(before)))
	}
	next.Phase, next.Before = PhaseOn, nil
	if err := s.states.write(next); err != nil {
		return fmt.Errorf("it is on, but CuliBox could not finish writing that down and will do so at its next start: %w", err)
	}
	return nil
}

// settle finishes or undoes a Turn on that was cut off. The approvals decide:
// they were all written, or none. s.mu is held.
func (s *Setup) settle(connection string) error {
	st, ok, err := s.lookup(connection)
	if err != nil || !ok || st.Phase != PhaseTurningOn {
		return nil // plan says what is wrong with it
	}
	apps, err := s.d.Apps(connection)
	if err != nil {
		return fmt.Errorf("read the apps of this connection: %w", err)
	}
	old := State{ID: st.ID, Account: st.Account, Partition: st.Partition}
	if st.Before.Phase == PhaseOn || st.Before.Phase == PhaseBroken {
		old.Applied = st.Before.Applied
	}
	// An approval that names a role only the old list has was not rewritten. One
	// that names a role of the new list was, or did not need to be.
	stale, named := false, false
	for _, a := range apps {
		_, isNew := st.applied(a.Role)
		_, isOld := old.applied(a.Role)
		stale, named = stale || isOld && !isNew, named || isNew
	}
	done := named && !stale
	next := *st.Before
	detail := "turning on was cut off and is undone"
	if done {
		next, detail = st, "turning on was cut off and is finished"
		next.Phase, next.Before = PhaseOn, nil
	}
	if err := s.states.write(next); err != nil {
		return err
	}
	return s.d.Audit(ActionRecovered, connection, recoverActor, "setup "+st.ID+", "+detail)
}

const (
	noKeyNote  = "CuliBox found no key to delete here. If a copy may exist, disable the trust anchor in AWS."
	unsureNote = "The key may still exist. Disable the trust anchor in AWS: that ends it for sure. Then press Turn off again."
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
	list, damaged, err := s.states.load()
	errs := []error{err}
	if err != nil {
		errs = append(errs, errors.New(unsureNote))
	}
	mine := slices.DeleteFunc(list, func(st State) bool { return st.Connection != connection })
	active := slices.DeleteFunc(slices.Clone(mine), func(st State) bool { return st.Phase == PhaseOff })
	if len(mine) > 0 && len(active) == 0 && len(damaged) == 0 {
		return errors.Join(errs...) // it is off
	}
	s.setStopping(connection, true)
	var early []error // matter only when the end is not reached
	for i := range active {
		st := &active[i]
		st.Phase, st.TurningOff, st.Before, st.Broken = PhaseBroken, true, nil, capital(ErrStopping.Error())+"."
		early = append(early, s.states.write(*st))
	}
	resignErr := s.d.Resign(connection, actor, "the apps use your own sign-in again")
	if resignErr != nil {
		errs = append(errs, fmt.Errorf("the apps still wait for a new approval: %w", resignErr))
	}

	clear := true
	for _, st := range active {
		note := ""
		if !st.KeyGone {
			switch err := s.d.Keys.Delete(st.ID); {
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
		if err := s.states.write(State{ID: st.ID, Connection: connection, Region: st.Region, Partition: st.Partition, Account: st.Account,
			AnchorARN: st.AnchorARN, Phase: PhaseOff, Note: note}); err != nil {
			errs, clear = append(errs, err), false
		}
	}
	// A setup whose state cannot be read is of no use to any connection, and its
	// key must not stay behind.
	if len(active) == 0 {
		for _, id := range damaged {
			if err := s.d.Keys.Delete(id); err != nil && !errors.Is(err, ErrNoKey) {
				errs, clear = append(errs, err, errors.New(unsureNote)), false
				continue
			}
			if err := s.states.remove(id); err != nil {
				errs, clear = append(errs, err), false
			}
		}
	}
	if clear {
		s.setStopping(connection, false)
	} else {
		errs = append(errs, early...)
	}
	var ids []string
	for _, st := range active {
		ids = append(ids, st.ID)
	}
	if len(active) == 0 {
		ids = damaged
	}
	if err := s.d.Audit(ActionOff, connection, actor, "setup "+cmp.Or(strings.Join(ids, " "), "unknown")+", finished: "+map[bool]string{true: "yes", false: "no"}[clear]); err != nil {
		errs = append(errs, fmt.Errorf("it was turned off, but the audit log could not be written: %w", err))
	}
	return errors.Join(errs...)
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
// was not checked for a week. A difference makes the phase broken; a read that
// fails says nothing and is tried again later, as is a connection nobody is
// signed in to.
func (s *Setup) Recheck(ctx context.Context) error {
	if !s.d.Enabled() {
		return nil
	}
	list, _, err := s.states.load()
	errs := []error{err}
	for _, st := range list {
		if st.Phase != PhaseOn || s.d.Now().Sub(st.CheckedAt).Abs() < recheckAfter || !s.mayTry(st.ID) {
			continue
		}
		if s.unusable(st) != "" {
			continue // refused already, with its own reason
		}
		errs = append(errs, s.recheck(ctx, st))
	}
	return errors.Join(errs...)
}

func (s *Setup) mayTry(id string) bool {
	s.memo.Lock()
	defer s.memo.Unlock()
	now := s.d.Now()
	if last, ok := s.tried[id]; ok && now.Sub(last).Abs() < recheckRetry {
		return false
	}
	s.tried[id] = now
	return true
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
		return nil // nobody is signed in
	}
	ca, err := s.d.Keys.Load(st.ID)
	if err != nil {
		return err
	}
	// What was approved, not what the apps ask for today: an app that was added
	// since is not a change in AWS.
	e := expected{st: st, conns: s.d.Conns(), roles: st.Applied, certPEM: ca.CertPEM(), anchor: st.AnchorARN, profile: st.ProfileARN}
	f, bad := e.readOnly(ctx, reader, func(string, string) {})
	if bad == nil {
		for _, u := range f.Unpinned {
			if !slices.Contains(st.AcceptedUnpinned, u.ARN) {
				bad = failed(StepOthers, "Another profile now opens the role %s to CuliBox's certificate: %s.", u.ARN, u.Why)
				break
			}
		}
	}
	if bad != nil && bad.unread {
		return fmt.Errorf("the weekly check of the connection %s: %s", st.Connection, bad.text)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now, ok, err := s.lookup(st.Connection)
	if err != nil || !ok || now.ID != st.ID || now.Phase != PhaseOn || now.Digest != st.Digest {
		return err // somebody turned it off or on in the meantime
	}
	if bad == nil {
		now.CheckedAt = s.d.Now()
		return s.states.write(now)
	}
	now.Phase, now.Broken = PhaseBroken, "The weekly check found a change in AWS. "+bad.text
	err = s.states.write(now)
	return errors.Join(err, s.d.Audit(ActionBroken, st.Connection, recoverActor, "setup "+st.ID+", "+bad.step+" differs from what was approved"))
}

// Signs reports whether the apps of a connection sign in with their own role.
// It stays true while the setup is broken: then they are refused, and never
// fall back to the person's sign-in. Only Turn off ends it.
func (s *Setup) Signs(connection string) bool {
	st, ok, err := s.lookup(connection)
	if err != nil || !ok || st.TurningOff || s.isStopping(connection) {
		return false
	}
	return st.Phase == PhaseTurningOn || st.Phase == PhaseOn || st.Phase == PhaseBroken
}

// TrustNeeded reports whether a write window in the account must leave the apps'
// trust alone. The setting does not matter: switched off, the apps stop, but
// what lets them in is still in AWS. It errs on yes: a state that cannot be read
// may be of any account.
func (s *Setup) TrustNeeded(account string) bool {
	list, damaged, err := s.states.load()
	if err != nil || len(damaged) > 0 {
		return true
	}
	return slices.ContainsFunc(list, func(st State) bool {
		return st.Account == account && (st.Phase == PhaseTurningOn || st.Phase == PhaseOn || st.Phase == PhaseBroken)
	})
}

// RoleFor is the target for a new record of an app: the role in prev while that
// is applied and holds every action, else the role this list of actions gets,
// applied or not. Without a setup the target has no account and no identity,
// and so covers nothing.
func (s *Setup) RoleFor(connection, app string, actions []string, prev *permission.Target) permission.Target {
	want := AppRole{App: app, Actions: actions}.sorted()
	t := permission.Target{Provider: permission.ProviderAWS, Connection: connection, NarrowedBy: permission.PremadeRole, Actions: want.Actions}
	st, ok, err := s.lookup(connection)
	if err != nil || !ok || st.Phase == PhaseOff {
		return t
	}
	t.Account, t.Region, t.Identity = st.Account, st.Region, st.roleARN(want)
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
	if why := s.unusable(st); why != "" {
		return nil, fmt.Errorf("%w: %s", ErrBroken, why)
	}
	r, ok := st.applied(t.Identity)
	if !ok || t.Account != st.Account || r.App != app || !holds(r.Actions, t.Actions) {
		return nil, fmt.Errorf("%w: apply the current file, then turn it on again", ErrNotCovered)
	}
	return &SignRole{Connection: t.Connection, AnchorARN: st.AnchorARN, ProfileARN: st.ProfileARN, RoleARN: t.Identity, Region: st.Region, App: app}, nil
}
