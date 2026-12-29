// Package apps is the lifecycle of CuliBox apps: turning one on in a project,
// turning it off, confirming what an upgrade asks for, raising the paid-API
// ceiling, deleting it with its data, and keeping a project that still has apps
// from being deleted.
//
// Every confirm is audited before it changes anything (fail closed, like the
// credential rows): when the audit row cannot be written, the state does not
// change. What only takes power away (a pause, turning off, the end of an
// approval) is applied even when its audit row cannot be written, and the error
// still comes back.
//
// The service binds a confirm to what the person was shown: Enable and
// Reconfirm take the needs hash of the summary on screen and refuse when a new
// resolution gives another one. The service holds no project state; the caller
// passes a function that returns what a project allows.
package apps

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
)

// Audit action and kind of the rows this service writes (internal/auditlog
// describes them). The name of a row is "<project>/<app>".
const (
	auditKind = "app"

	ActionEnable       = "app_enable"
	ActionReconfirm    = "app_reconfirm"
	ActionUpgrade      = "app_upgrade" // an upgrade that asks for nothing new
	ActionDisable      = "app_disable"
	ActionDelete       = "app_delete"
	ActionCeilingRaise = "app_ceiling_raise"
	ActionPaused       = "app_paused"
	ActionResumed      = "app_resumed"
	// ActionRunNow is a Run now click, started or refused (the scheduler
	// writes it; the detail says which).
	ActionRunNow = "app_run_now"
	// ActionSignInNeeded is the scheduler noting, once per slot, that the cloud
	// sign-in will not carry the next run (the detail has the words).
	ActionSignInNeeded = "app_sign_in_needed"
	// ActionSchedule is the person changing the time of day of an app's
	// schedule (R16); the detail is "<old> to <new>".
	ActionSchedule = "app_schedule"
	// ActionOpenSession is a click on Open session of a run's agent step (F6);
	// the detail names the step and run, and says so when the session did not start.
	ActionOpenSession = "app_open_session"
	// ActionPaidUncounted records an interrupted paid step whose spend could
	// not be counted, on an instance that was paused already (boot sweep).
	ActionPaidUncounted = "app_paid_uncounted"

	// PausedNeedReconfirm is the pause an upgrade that asks for more causes.
	PausedNeedReconfirm = "need_reconfirm"
	// PausedBudgetCeiling is the pause the runner sets at the monthly ceiling.
	PausedBudgetCeiling = "budget_ceiling"
	// PausedMigrationFailed is the pause the runner sets when the app's state
	// migration fails (D12).
	PausedMigrationFailed = "migration_failed"

	maxAuditDetail = 200 // the audit keeps 200 bytes of a detail

	// systemActor is the actor of a row CuliBox writes itself (a catalog load),
	// the same name the clone merge audit uses.
	systemActor = "culibox"
	// maxParamBytes bounds a text setting.
	maxParamBytes = 1024
)

// Errors a caller can test with errors.Is. Their text is what a person reads.
var (
	ErrNoProject       = errors.New("that project does not exist")
	ErrNoSuchApp       = errors.New("there is no such app")
	ErrNoInstance      = errors.New("that app is not turned on in this project")
	ErrNeedsChanged    = errors.New("what this app asks for has changed since you looked at it; nothing was saved, look at it again")
	ErrNeedsPick       = errors.New("choose an AWS connection for this app first")
	ErrAlreadyEnabled  = errors.New("this app is already on in this project")
	ErrBadParam        = errors.New("a setting of this app is not valid")
	ErrNotPaused       = errors.New("this app is not waiting for you to confirm anything")
	ErrFactsChanged    = errors.New("the app's data changed since the warning was shown; nothing was deleted, look at the warning again")
	ErrCeilingMismatch = errors.New("the new monthly limit is not the one that was shown; nothing was saved")
	ErrBadMonth        = errors.New("the limit can only be raised for the current month")
	ErrNoCeiling       = errors.New("this app has no paid API turned on, so it has no monthly limit to raise")
	// ErrNothingToRaise: this month still has room for a request, so the limit
	// needs no raise. ErrCeilingAlreadyRaised: it was raised for this month and
	// is reached again; the raise is once a month.
	ErrNothingToRaise       = errors.New("this app has not reached its monthly limit, so there is nothing to raise")
	ErrCeilingAlreadyRaised = errors.New("the monthly limit was already raised for this month")
	ErrProjectHasApps       = errors.New("this project still has apps (turned on or off): delete the project's apps first")
	// ErrBadTime: a time of day that is not "HH:MM" from 00:00 to 23:59.
	ErrBadTime = errors.New("the time must be HH:MM, from 00:00 to 23:59")
	// ErrTimeFixed: the app's schedule has no single time of day (its cron's
	// minute or hour is not one number), so there is no time to change.
	ErrTimeFixed = errors.New("this app's schedule has no single time of day, so its time cannot be changed")
	// ErrStoredChoices: an instance's stored choices (picks, sources on, its
	// own full-access acceptances) are not readable. Never read as "none".
	ErrStoredChoices = errors.New("the stored choices could not be read")
)

// ReasonProjectChanged is the need_reconfirm pause reason when the project no
// longer gives what the person confirmed (a connection moved to another
// account or kind, another agent account).
const ReasonProjectChanged = "needs to be confirmed again: what this project provides changed since you confirmed"

// GitHubNeeded: what the app reads on GitHub is not there yet, so turning it on
// or confirming it is refused: it would find nothing and say so. Text is the
// need's own words, of what the project lacks.
type GitHubNeeded struct{ Text string }

func (e *GitHubNeeded) Error() string { return e.Text }

// Recorder writes the audit rows. *broker.Audit satisfies it; the error is
// returned so a confirm can fail closed.
type Recorder interface {
	RecordCred(broker.CredEvent) error
}

// Config wires a Service.
type Config struct {
	Store   *store.Store
	Catalog *catalog.Catalog
	DataDir string // an instance's folder is <DataDir>/apps/<id>/
	Audit   Recorder
	// Project returns what a project allows, or ErrNoProject. The adapter that
	// fills it lives in cmd/culibox (one adapter for web and runner).
	Project func(name string) (needs.Project, error)
	Now     func() time.Time // nil = time.Now
	// Signer says how an app signs in to a connection now; nil = ProjectSigner
	// over Project.
	Signer Signer
	// AppRole is the role made for app that t, a premade_role target of its record,
	// names, while that may be used. The error says why it may not (one of
	// internal/unattended). nil = there are none.
	AppRole func(t permission.Target, app string) (*broker.UnattendedRole, error)
}

// Service is the instance lifecycle. It is safe for concurrent use; every
// operation but those of writes.go takes one lock, so two clicks cannot
// interleave.
type Service struct {
	cfg Config
	mu  sync.Mutex
	cat *catalog.Catalog

	writes writeCore // has a lock of its own
}

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Signer == nil {
		cfg.Signer = ProjectSigner(cfg.Project)
	}
	return &Service{cfg: cfg, cat: cfg.Catalog, writes: newWriteCore()}
}

// Catalog returns the catalog the service reads now (SetCatalog replaces it).
func (s *Service) Catalog() *catalog.Catalog {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cat
}

// SetCatalog replaces the catalog. Call OnCatalogLoad after it.
func (s *Service) SetCatalog(c *catalog.Catalog) {
	s.mu.Lock()
	s.cat = c
	s.mu.Unlock()
}

var idRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// InstanceDir is the folder of an instance, <dataDir>/apps/<id>. The id must be
// one this build made (16 hex), so a damaged row or a request cannot point a
// read or a delete outside <dataDir>/apps. The runner and the boot sweep use it
// too.
func InstanceDir(dataDir, id string) (string, error) {
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("apps: instance id %q is not an id this build made", id)
	}
	return filepath.Join(dataDir, "apps", id), nil
}

func (s *Service) instanceDir(id string) (string, error) { return InstanceDir(s.cfg.DataDir, id) }

// InstanceMarker is the file in an instance folder that holds the id of the
// apps store the instance was made under (store.StoreID). The boot sweep
// removes a folder that has no instance row only when its marker names the
// current store: a folder made under another store (apps.db missing, empty,
// a link to nothing, or moved aside) is never taken for a deleted instance.
// Instance folders are host-only (no VM share holds <data>/apps), so no box
// can write one.
const InstanceMarker = ".culibox-store"

// markInstanceDir makes the instance folder (0700) and writes its marker,
// through an os.Root on the folder.
func (s *Service) markInstanceDir(id string) error {
	dir, err := s.instanceDir(id)
	if err != nil {
		return err
	}
	storeID, err := s.cfg.Store.StoreID()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.WriteFile(InstanceMarker, []byte(storeID), 0o600)
}

// RecordUncountedSpend writes the app_paid_uncounted row of an instance
// whose interrupted paid step had caps the boot's orphan sweep could not read
// while the instance was paused already, so nothing paused it for that: the
// uncounted spend stays on record when that pause ends by itself.
// store.ErrNotFound for an unknown id.
func (s *Service) RecordUncountedSpend(id string) error {
	in, err := s.cfg.Store.GetInstance(id)
	if err != nil {
		return err
	}
	return s.record(ActionPaidUncounted, in.Project, in.App, systemActor,
		"a paid step cut off when CuliBox stopped had limits that could not be read from apps.db, so what it spent is not counted; paused already ("+in.Paused+")")
}

// RecordOrphanPause writes the app_paused row of an instance the boot's
// orphan sweep paused (store.ReasonPaidCapsUnreadable). store.ErrNotFound
// for an unknown id.
func (s *Service) RecordOrphanPause(id string) error {
	in, err := s.cfg.Store.GetInstance(id)
	if err != nil {
		return err
	}
	return s.record(ActionPaused, in.Project, in.App, systemActor, store.ReasonPaidCapsUnreadable)
}

func auditName(project, app string) string { return project + "/" + app }

// record writes one audit row; a failure is returned as it is.
func (s *Service) record(action, project, app, actor, detail string) error {
	if s.cfg.Audit == nil {
		return errors.New("apps: no audit log")
	}
	return s.cfg.Audit.RecordCred(broker.CredEvent{Action: action, Kind: auditKind,
		Name: auditName(project, app), Actor: actor, Detail: cutBytes(detail, maxAuditDetail)})
}

// cutBytes cuts s to at most n bytes on a rune boundary, ending in an ellipsis
// when it cut anything.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const dots = "…"
	n -= len(dots)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + dots
}

// ConfirmedManifest returns the manifest the person confirmed for in (stored as
// JSON in confirmed_needs), in the form needs.Grows compares against.
func ConfirmedManifest(in store.Instance) (*manifest.Manifest, error) {
	var m manifest.Manifest
	if err := json.Unmarshal([]byte(in.ConfirmedNeeds), &m); err != nil || m.App == "" {
		return nil, fmt.Errorf("apps: no confirmed needs are stored for %s/%s", in.Project, in.App)
	}
	return &m, nil
}

// LiveNeeds resolves the instance's confirmed choices (picks, sources on, its
// own full-access acceptances) on m, the manifest of the confirmed version,
// against p, the project as it is now. same says whether that is still what
// the person confirmed: its NeedsHash equals the stored one. The same
// connection name pointed at another account or switched to another kind,
// another agent account, or another acknowledgement all give another hash, so
// a project edit never widens an app without a confirm (I1). An empty stored
// hash is never the same. Unreadable stored choices are an error wrapping
// ErrStoredChoices, never "none".
func LiveNeeds(m *manifest.Manifest, p needs.Project, in store.Instance) (res *needs.Resolution, same bool, err error) {
	var picks map[string]string
	if err := json.Unmarshal([]byte(in.Picks), &picks); err != nil {
		return nil, false, fmt.Errorf("%w: picks: %v", ErrStoredChoices, err)
	}
	var on []string
	if err := json.Unmarshal([]byte(in.SourcesOn), &on); err != nil {
		return nil, false, fmt.Errorf("%w: sources on: %v", ErrStoredChoices, err)
	}
	var acks map[string]string
	if in.Acks != "" {
		if err := json.Unmarshal([]byte(in.Acks), &acks); err != nil {
			return nil, false, fmt.Errorf("%w: acks: %v", ErrStoredChoices, err)
		}
	}
	res, err = needs.ResolveConfirmedAcked(m, p, picks, on, acks)
	if err != nil {
		return nil, false, err
	}
	same = in.NeedsHash != "" && subtle.ConstantTimeCompare([]byte(in.NeedsHash), []byte(res.NeedsHash)) == 1
	return res, same, nil
}

func (s *Service) app(name string) (*catalog.App, error) {
	if s.cat == nil {
		return nil, ErrNoSuchApp
	}
	a, ok := s.cat.Get(name)
	if !ok {
		return nil, ErrNoSuchApp
	}
	return a, nil
}

func (s *Service) project(name string) (needs.Project, error) {
	if s.cfg.Project == nil {
		return needs.Project{}, ErrNoProject
	}
	p, err := s.cfg.Project(name)
	if errors.Is(err, ErrNoProject) {
		return needs.Project{}, ErrNoProject
	}
	if err != nil {
		return needs.Project{}, fmt.Errorf("apps: read the project: %w", err)
	}
	return p, nil
}

// find returns the instance of app in project, or ErrNoInstance.
func (s *Service) find(project, app string) (store.Instance, error) {
	in, err := s.cfg.Store.FindInstance(project, app)
	if errors.Is(err, store.ErrNotFound) {
		return store.Instance{}, ErrNoInstance
	}
	return in, err
}

// maybeFind is find without the error for "none".
func (s *Service) maybeFind(project, app string) (*store.Instance, error) {
	in, err := s.cfg.Store.FindInstance(project, app)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &in, nil
}

// choices are the connections already confirmed for the instance (if any),
// overlaid with the person's new picks.
func choices(existing *store.Instance, picks map[string]string) map[string]string {
	out := map[string]string{}
	if existing != nil {
		_ = json.Unmarshal([]byte(existing.Picks), &out)
		if out == nil {
			out = map[string]string{}
		}
	}
	for k, v := range picks {
		out[k] = v
	}
	return out
}

type resolved struct {
	app      *catalog.App
	res      *needs.Resolution
	existing *store.Instance
	picks    map[string]string
	p        needs.Project // the project read res was resolved against
}

// resolve resolves the app's needs against the project, with the stored
// choices of an existing instance under the new picks, and the full-access
// acceptances the person ticked (acked: connection names).
func (s *Service) resolve(project, appName string, picks map[string]string, acked map[string]string) (*resolved, error) {
	app, err := s.app(appName)
	if err != nil {
		return nil, err
	}
	p, err := s.project(project)
	if err != nil {
		return nil, err
	}
	existing, err := s.maybeFind(project, appName)
	if err != nil {
		return nil, err
	}
	ch := choices(existing, picks)
	res, err := needs.ResolveAcked(app.Manifest, p, ch, tickedAcks(p, acked))
	if err != nil {
		return nil, err
	}
	return &resolved{app: app, res: res, existing: existing, picks: ch, p: p}, nil
}

// Preview is PreviewAcked with no full-access tick.
func (s *Service) Preview(project, app string, picks map[string]string) (*needs.Resolution, error) {
	return s.PreviewAcked(project, app, picks, nil)
}

// PreviewAcked resolves what app would ask for in project with these picks (on
// top of the choices already confirmed, if the instance exists) and the
// full-access acceptances the person ticked: acked maps each sso_direct
// connection whose warning (SourceState.AckRequired) the person accepted for
// this app to the acknowledgement it was shown (SourceState.FullAccessAck, the
// API's ack_fp); a tick counts only for the current one (tickedAcks). Its
// NeedsHash, which covers the ticks, is what EnableAcked and ReconfirmAcked
// bind to; they must be given the same ticks (slice D carry: the hash a
// confirm stores is resolved with the acks it stores).
func (s *Service) PreviewAcked(project, app string, picks map[string]string, acked map[string]string) (*needs.Resolution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.resolve(project, app, picks, acked)
	if err != nil {
		return nil, err
	}
	return r.res, nil
}

// gitHubNeeded is the first thing the app needs on GitHub and does not have, nil
// for none.
func (r *resolved) gitHubNeeded() error {
	for _, u := range r.res.Unmet {
		if u.OnGitHub() {
			return &GitHubNeeded{Text: u.Text}
		}
	}
	return nil
}

// bind checks the shown hash and that no choice is left open.
func (r *resolved) bind(shown string) error {
	if shown == "" || subtle.ConstantTimeCompare([]byte(shown), []byte(r.res.NeedsHash)) != 1 {
		return ErrNeedsChanged
	}
	if len(r.res.Picks) > 0 {
		return ErrNeedsPick
	}
	return nil
}

// confirmedColumns builds what a confirm stores. params is the JSON to keep.
func (r *resolved) confirmedColumns(params string) (store.Confirmed, error) {
	b, err := json.Marshal(r.app.Manifest)
	if err != nil {
		return store.Confirmed{}, err
	}
	pb, ob := picksAndOn(r.res)
	return store.Confirmed{Version: r.app.Version, ConfirmedNeeds: string(b), NeedsHash: r.res.NeedsHash,
		Params: params, Picks: pb, SourcesOn: ob, Acks: acksJSON(r.res)}, nil
}

// picksAndOn is what a resolution stores: the connection of each AWS source that
// is on (JSON object) and the names of the sources that are on (JSON array).
func picksAndOn(res *needs.Resolution) (picks, on string) {
	p := map[string]string{}
	o := []string{}
	for _, st := range res.Sources {
		if st.On {
			o = append(o, st.Name)
		}
		if st.AWS {
			p[st.Name] = st.Connection
		}
	}
	pb, _ := json.Marshal(p)
	ob, _ := json.Marshal(o)
	return string(pb), string(ob)
}

// acksJSON is the instance's full-access acceptances a resolution holds (JSON
// object, connection to acknowledgement digest): only those the person ticked
// on the summary the confirm binds to. An earlier acceptance is never kept by
// a confirm that did not show it ticked.
func acksJSON(res *needs.Resolution) string {
	a := res.Acks
	if a == nil {
		a = map[string]string{}
	}
	b, _ := json.Marshal(a)
	return string(b)
}

// tickedAcks keeps the ticks that hold now: acked maps a connection to the
// full-access acknowledgement digest the person ticked it for (the preview's
// ack_fp), and a tick counts only while that is the connection's current
// acknowledgement in the project. A later acknowledgement is never taken on
// an older tick (F3 fix round 2); a name the project does not have, or one
// with no acknowledgement, covers nothing. nil for none.
func tickedAcks(p needs.Project, acked map[string]string) map[string]string {
	var out map[string]string
	for _, c := range p.AWSConnections {
		if fp, ok := acked[c.Name]; ok && c.FullAccessAck != "" && fp == c.FullAccessAck {
			if out == nil {
				out = map[string]string{}
			}
			out[c.Name] = c.FullAccessAck
		}
	}
	return out
}

// turnsOnUnconfirmed reports whether res has a source on that was not in the
// confirmed set.
func turnsOnUnconfirmed(res *needs.Resolution, confirmed []string) bool {
	for _, st := range res.Sources {
		if st.On && !slices.Contains(confirmed, st.Name) {
			return true
		}
	}
	return false
}

// needsDetail is the audit detail of a confirm: version, hash prefix, the
// connections (for GitHub each owner and its App), actions and hosts that were
// on. Most important first, because the audit keeps 200 bytes.
func needsDetail(version string, res *needs.Resolution) string {
	parts := []string{"v" + version, "needs " + res.NeedsHash[:12]}
	for _, st := range res.Sources {
		if st.AWS {
			acct := st.AccountID
			if len(acct) > 4 {
				acct = acct[:4] + "…"
			}
			parts = append(parts, fmt.Sprintf("%s=%s (%s)", st.Name, st.Connection, acct))
		}
		if st.GitHub {
			var owners []string
			for _, o := range st.Owners {
				owners = append(owners, o.Owner+" ("+o.App+")")
			}
			parts = append(parts, st.Name+"=github "+strings.Join(owners, ", "))
		}
	}
	if len(res.Actions) > 0 {
		parts = append(parts, "aws "+strings.Join(res.Actions, ", "))
	}
	if len(res.Hosts) > 0 {
		parts = append(parts, "hosts "+strings.Join(res.Hosts, ", "))
	}
	return strings.Join(parts, " · ")
}

// scheduleHHMM is the time of day of a cron whose minute and hour are single
// numbers, "" otherwise.
func scheduleHHMM(cron string) string {
	f := strings.Fields(cron)
	if len(f) != 5 {
		return ""
	}
	m, okM := singleNumber(f[0], 59)
	h, okH := singleNumber(f[1], 23)
	if !okM || !okH {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", h, m)
}

// ScheduleTime is the time of day ("HH:MM") of a cron whose minute and hour
// are single numbers, "" when it has none (SetScheduleTime refuses those).
func ScheduleTime(cron string) string { return scheduleHHMM(cron) }

// validHHMM says whether hhmm is "HH:MM", two digits each, 00:00 to 23:59.
func validHHMM(hhmm string) bool {
	if len(hhmm) != 5 || hhmm[2] != ':' {
		return false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if hhmm[i] < '0' || hhmm[i] > '9' {
			return false
		}
	}
	h, _ := strconv.Atoi(hhmm[:2])
	m, _ := strconv.Atoi(hhmm[3:])
	return h <= 23 && m <= 59
}

// SetScheduleTime changes the time of day the app runs at in project (R16,
// spec §10.8: the person changes only the time), to hhmm ("HH:MM", host
// time). It is refused with ErrTimeFixed when the catalog app's cron has no
// single minute and hour, and with ErrBadTime for anything but HH:MM. The time
// is in no needs hash, so the approval stays. The same time again writes
// nothing. The audit row is written first; if that fails nothing changes.
// The caller tells the scheduler (schedule.Scheduler.Retime), which keeps a
// change from running a slot twice in a day or catching one up at once.
func (s *Service) SetScheduleTime(project, app, hhmm, actor string) (store.Instance, error) {
	if !validHHMM(hhmm) {
		return store.Instance{}, ErrBadTime
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return store.Instance{}, err
	}
	a, err := s.app(in.App)
	if err != nil {
		return store.Instance{}, err
	}
	def := scheduleHHMM(a.Manifest.Schedule.Default)
	if def == "" {
		return store.Instance{}, ErrTimeFixed
	}
	old := in.ScheduleHHMM
	if old == "" {
		old = def
	}
	if in.ScheduleHHMM == hhmm {
		return in, nil
	}
	if err := s.record(ActionSchedule, project, app, actor, old+" to "+hhmm); err != nil {
		return store.Instance{}, fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
	}
	if err := s.cfg.Store.SetScheduleHHMM(in.ID, hhmm); err != nil {
		return store.Instance{}, err
	}
	return s.cfg.Store.GetInstance(in.ID)
}

// singleNumber parses 1-2 digits no larger than max.
func singleNumber(s string, max int) (int, bool) {
	if s == "" || len(s) > 2 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > max || strings.ContainsAny(s, "+-") {
		return 0, false
	}
	return n, true
}

// resolveParams merges the settings already stored with the new ones, checks
// each against the manifest and fills defaults. It returns the JSON to store.
func resolveParams(m *manifest.Manifest, stored string, given map[string]any) (string, error) {
	have := map[string]any{}
	_ = json.Unmarshal([]byte(stored), &have)
	for k, v := range given {
		p, ok := m.Params[k]
		if !ok {
			return "", fmt.Errorf("%w: %q is not a setting of this app", ErrBadParam, k)
		}
		if p.Type == manifest.ParamSkills {
			// A list: the rule bounds it by count and name length, not by
			// maxParamBytes below.
			if _, err := manifest.SkillNames(v); err != nil {
				return "", fmt.Errorf("%w: %q %v", ErrBadParam, k, err)
			}
		} else if !paramFits(p.Type, v) {
			return "", fmt.Errorf("%w: %q must be a %s", ErrBadParam, k, p.Type)
		}
		if str, ok := v.(string); ok {
			if len(str) > maxParamBytes {
				return "", fmt.Errorf("%w: %q is longer than %d bytes", ErrBadParam, k, maxParamBytes)
			}
			if strings.IndexFunc(str, unicode.IsControl) >= 0 {
				return "", fmt.Errorf("%w: %q has a line break or another control character", ErrBadParam, k)
			}
		}
		have[k] = v
	}
	out := map[string]any{}
	names := make([]string, 0, len(m.Params))
	for n := range m.Params {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := m.Params[n]
		switch v, ok := have[n]; {
		case ok && paramFits(p.Type, v) && !nothingPicked(p.Type, v):
			out[n] = v
		case p.Default != nil:
			out[n] = p.Default
		case !p.Optional:
			return "", fmt.Errorf("%w: %q needs a value", ErrBadParam, n)
		}
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// nothingPicked reports whether v is a list of skills with no name in it, which
// is the same as no answer: the default, nothing, or "needs a value".
func nothingPicked(typ string, v any) bool {
	list, ok := v.([]any)
	return typ == manifest.ParamSkills && ok && len(list) == 0
}

func paramFits(typ string, v any) bool {
	switch typ {
	case manifest.ParamSkills:
		_, err := manifest.SkillNames(v)
		return err == nil
	case "string":
		_, ok := v.(string)
		return ok
	case "bool":
		_, ok := v.(bool)
		return ok
	case "number":
		switch x := v.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, json.Number:
			return true
		case float64:
			return !math.IsNaN(x) && !math.IsInf(x, 0)
		}
	}
	return false
}

// Enable is EnableAcked with no full-access tick.
func (s *Service) Enable(project, app string, picks map[string]string, params map[string]any, shownNeedsHash, actor string) (store.Instance, error) {
	return s.EnableAcked(project, app, picks, nil, params, shownNeedsHash, actor)
}

// EnableAcked is EnableTerm for 90 days, for a caller that has no digest of the
// power on screen: the live one is taken. A person's press has one (EnableTerm).
func (s *Service) EnableAcked(project, app string, picks map[string]string, acked map[string]string, params map[string]any, shownNeedsHash, actor string) (store.Instance, error) {
	_, pw, err := s.PreviewPower(project, app, picks, acked)
	sh := Shown{NeedsHash: shownNeedsHash}
	if err == nil { // EnableTerm says what is wrong, in its own order
		sh.PowerDigest = pw.Digest()
	}
	return s.EnableTerm(project, app, picks, acked, params, sh, permission.Term90Days, actor)
}

// EnableTerm turns app on in project, or on again when it was turned off (the
// same instance, with its data and history). acked are the full-access ticks
// and shown what the person confirmed with them (PreviewPower): a new
// resolution that gives another hash or another power is refused with
// ErrNeedsChanged. The ticks and that hash are what it stores. A new instance
// starts in trial (E5). One turned on again goes on without a trial only when
// its approval was for exactly this and was ended or stopped; the new approval
// then lasts term from now. Anything else is a new trial, whose approval will
// last term. The audit rows are written first; if one fails nothing changes.
func (s *Service) EnableTerm(project, app string, picks, acked map[string]string, params map[string]any, shown Shown, term permission.Term, actor string) (store.Instance, error) {
	if err := checkTerm(term); err != nil {
		return store.Instance{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.resolve(project, app, picks, acked)
	if err != nil {
		return store.Instance{}, err
	}
	if err := r.gitHubNeeded(); err != nil {
		return store.Instance{}, err
	}
	if err := r.bind(shown.NeedsHash); err != nil {
		return store.Instance{}, err
	}
	if r.existing != nil && r.existing.Enabled {
		return store.Instance{}, ErrAlreadyEnabled
	}
	stored := ""
	if r.existing != nil {
		stored = r.existing.Params
	}
	pj, err := resolveParams(r.app.Manifest, stored, params)
	if err != nil {
		return store.Instance{}, err
	}
	c, err := r.confirmedColumns(pj)
	if err != nil {
		return store.Instance{}, err
	}
	pw, _, err := s.power(r, project, app)
	if err != nil {
		return store.Instance{}, err
	}
	if !sameText(shown.PowerDigest, pw.Digest()) {
		return store.Instance{}, ErrNeedsChanged
	}
	now := s.cfg.Now()
	if r.existing != nil {
		in := *r.existing
		latest, err := s.latest(in.ID)
		if err != nil {
			return store.Instance{}, err
		}
		again := turnOnKeeps(in, latest, r, pw)
		var req permission.Request
		if again {
			req, err = s.newApproval(in, c.NeedsHash, pw, term, latest.TrialRun, actor, approvedHere, now)
		} else {
			req, err = s.newTrial(in, c.NeedsHash, pw, term)
		}
		if err != nil {
			return store.Instance{}, err
		}
		if err := s.record(ActionEnable, project, app, actor, needsDetail(r.app.Version, r.res)); err != nil {
			return store.Instance{}, fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
		}
		if err := s.grant(in, req, actor, "turned on again"); err != nil {
			return store.Instance{}, err
		}
		// A fresh confirm of the current summary answers a waiting reconfirm.
		// One write: the new confirm, its record and the switch land together or
		// not at all.
		c.ClearPaused = PausedNeedReconfirm
		on := true
		c.Enabled, c.Request, c.OldRequest = &on, &req, permission.Void
		if err := s.cfg.Store.SetConfirmed(in.ID, c); err != nil {
			return store.Instance{}, err
		}
		return s.cfg.Store.GetInstance(in.ID)
	}
	id, err := newID()
	if err != nil {
		return store.Instance{}, err
	}
	in := store.Instance{
		ID: id, Project: project, App: app, Version: c.Version, Enabled: true,
		ConfirmedNeeds: c.ConfirmedNeeds, NeedsHash: c.NeedsHash, Params: c.Params, Picks: c.Picks,
		SourcesOn: c.SourcesOn, Acks: c.Acks, ScheduleHHMM: scheduleHHMM(r.app.Manifest.Schedule.Default),
		CreatedAt: now,
	}
	req, err := s.newTrial(in, c.NeedsHash, pw, term)
	if err != nil {
		return store.Instance{}, err
	}
	if err := s.record(ActionEnable, project, app, actor, needsDetail(r.app.Version, r.res)); err != nil {
		return store.Instance{}, fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
	}
	if err := s.grant(in, req, actor, ""); err != nil {
		return store.Instance{}, err
	}
	if err := s.cfg.Store.InsertInstanceRequest(in, req); err != nil {
		return store.Instance{}, err
	}
	// A project delete between the project check above and this insert saw no
	// instance and went through (its guard, CheckProjectDelete, runs under the
	// project store's lock, which Project takes too). Asked again now, the
	// project is either still there, and every later delete sees the instance,
	// or gone, and the instance is taken back.
	if _, err := s.project(project); errors.Is(err, ErrNoProject) {
		// It only tightens, so it goes ahead even when its row cannot be
		// written. The row comes once the delete is done, so the log does not
		// end at app_enable and never claims a delete that failed (Delete
		// writes nothing after a failed delete either).
		if derr := s.deleteInstance(id, ""); derr != nil {
			return store.Instance{}, fmt.Errorf("apps: the project was deleted while the app was turned on, and its new instance could not be removed: %w", derr)
		}
		if aerr := s.record(ActionDelete, project, app, systemActor, "project deleted while turning on"); aerr != nil {
			return store.Instance{}, fmt.Errorf("%w (its new instance was removed, but the audit row could not be written: %v)", err, aerr)
		}
		return store.Instance{}, err
	}
	// Its folder and marker, once the instance stays (the take-back above
	// leaves no folder). A failure only means a later sweep keeps the folder.
	if err := s.markInstanceDir(id); err != nil {
		log.Printf("apps: marking the folder of the new instance %s: %v", id, err)
	}
	return s.cfg.Store.GetInstance(id)
}

// Disable turns the instance off and stops its approval and the changes it asked
// for at once. Its data, runs and settings stay; Enable turns it on again where it stopped. An instance that
// is already off, with no live record, is left alone and nothing is written. It
// only takes power away, so it holds when its audit row cannot be written; the
// answer is then ErrOffNotRecorded.
func (s *Service) Disable(project, app, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return err
	}
	latest, lerr := s.latest(in.ID)
	if !in.Enabled && lerr == nil && !isLive(latest) {
		return nil
	}
	if err := s.cfg.Store.SetEnabled(in.ID, false); err != nil {
		return err
	}
	detail := "v" + in.Version
	if isLive(latest) {
		detail += " · stopped request " + latest.ID
	}
	if err := errors.Join(s.record(ActionDisable, project, app, actor, detail), s.tellWrites()); err != nil {
		return fmt.Errorf("%w: %w", ErrOffNotRecorded, err)
	}
	return nil
}

// Reconfirm is ReconfirmAcked with no full-access tick.
func (s *Service) Reconfirm(project, app string, picks map[string]string, params map[string]any, shownNeedsHash, actor string) error {
	return s.ReconfirmAcked(project, app, picks, nil, params, shownNeedsHash, actor)
}

// ReconfirmWaits says whether Reconfirm accepts the instance: it is paused
// for a confirm (need_reconfirm), or it drifted. live and same are LiveNeeds'
// answer (live nil when it could not be worked out): drifted is a live needs
// hash other than the confirmed one, for example a connection that is gone
// or that reaches another account. An sso_direct account that cannot be read
// is not drift: its hash differs only because the account is unknown, and the
// fix is the host's AWS config, not a confirm (the card's check_aws_config).
// The card offers its confirm exactly when this is true.
func ReconfirmWaits(in store.Instance, live *needs.Resolution, same bool) bool {
	if in.Paused == PausedNeedReconfirm {
		return true
	}
	if live == nil || same {
		return false
	}
	for _, u := range live.Unmet {
		if u.Kind == needs.UnmetAccountUnread {
			return false
		}
	}
	return true
}

// live is LiveNeeds of the instance against its project as it is now, for
// ReconfirmWaits. Stored needs or choices that cannot be read give nil (the
// card says they cannot be read); a project that cannot be read is an error.
func (s *Service) live(in store.Instance) (*needs.Resolution, bool, error) {
	m, err := ConfirmedManifest(in)
	if err != nil {
		return nil, false, nil
	}
	p, err := s.project(in.Project)
	if err != nil {
		return nil, false, err
	}
	res, same, err := LiveNeeds(m, p, in)
	if err != nil {
		return nil, false, nil
	}
	return res, same, nil
}

// grows says whether app asks for more than what was confirmed for in
// (needs.Grows); confirmed needs that cannot be read count as more, since
// nothing proves they do not. The upgrade path and Reconfirm share it.
func grows(in store.Instance, app *catalog.App) bool {
	old, err := ConfirmedManifest(in)
	return err != nil || needs.Grows(old, app.Manifest)
}

// sourceSide is the project side of one source that is on: what the project,
// not the app, decides about it.
type sourceSide struct {
	conn, account, kind string
	ackRequired, acked  bool
}

// projectSide maps each source of r that is on to its project side.
func projectSide(r *needs.Resolution) map[string]sourceSide {
	out := map[string]sourceSide{}
	for _, st := range r.Sources {
		if st.On {
			out[st.Name] = sourceSide{conn: st.Connection, account: st.AccountID, kind: st.Kind, ackRequired: st.AckRequired, acked: st.Acked}
		}
	}
	return out
}

func hasSource(r *needs.Resolution, name string) bool {
	for _, st := range r.Sources {
		if st.Name == name {
			return true
		}
	}
	return false
}

// projectSideSame is the one rule every confirm that may carry an approval
// uses (F3 fix round 1, C1): next keeps the project side that was confirmed.
// live is the confirmed manifest and choices resolved against the same
// project read next was resolved against (LiveNeeds), and liveSame whether
// that is still the confirmed hash. The hash covers each source's account,
// connection kind, full-access acknowledgement digest and tick, and the agent
// account, so liveSame says the project did not move under the confirmed
// choices; the digest and the agent account are then the same for next too
// (one project read), so they are compared there. Then every source that is
// on must have the same side in next:
// another connection, account or kind, a new acknowledgement, a tick added or
// taken away, a source turned on or off (wider or narrower) all differ. Only a
// source the new version added or dropped is the manifest's (needs.Grows).
func projectSideSame(live *needs.Resolution, liveSame bool, next *needs.Resolution) bool {
	if live == nil || next == nil || !liveSame {
		return false
	}
	a, b := projectSide(live), projectSide(next)
	for name, x := range a {
		y, ok := b[name]
		if ok && x != y || !ok && hasSource(next, name) {
			return false
		}
	}
	for name := range b {
		if _, ok := a[name]; !ok && hasSource(live, name) {
			return false
		}
	}
	return true
}

// turnOnKeeps says whether turning in on again for r, which may do pw, goes on
// with its approval: it was approved for exactly this, and that approval ended
// or was stopped.
func turnOnKeeps(in store.Instance, latest *permission.Request, r *resolved, pw permission.Power) bool {
	if !approvedNow(in) || in.ApprovedHash != r.res.NeedsHash || !isClosed(latest) || !sameTrial(in, latest) || grows(in, r.app) {
		return false
	}
	ok, _ := covers(latest, pw)
	return ok
}

// confirmFate is what a confirm does to the approval: carry keeps it, and the
// rest is why not.
type confirmFate struct {
	carry bool
	grew  bool // the app asks for more
	same  bool // the project gives what was confirmed
	over  bool // nothing else changed, but the approval is not in force
	// unread names what could not be read of what was confirmed: then nothing
	// proves the project side is the same, and the audit says so (not
	// "project changed").
	unread string
}

// confirmFateOf is the one rule of ReconfirmShown and KeepsApproval. The record has
// to cover what the app may do, but for more repositories to read, which are then
// on screen (onlyMoreRepos).
func confirmFateOf(in store.Instance, latest *permission.Request, r *resolved, pw permission.Power, now time.Time) confirmFate {
	f := confirmFate{grew: grows(in, r.app)}
	var live *needs.Resolution
	if old, err := ConfirmedManifest(in); err != nil {
		f.unread = "its confirmed needs could not be read"
	} else if live, f.same, err = LiveNeeds(old, r.p, in); err != nil {
		live, f.same, f.unread = nil, false, "its stored choices could not be read"
	}
	f.carry = f.unread == "" && !f.grew && projectSideSame(live, f.same, r.res)
	if ok, _ := covers(latest, pw); !ok && !onlyMoreRepos(latest, pw) {
		f.carry = false
	}
	f.over = f.carry && (!in.Enabled || !held(in, latest, now)) // turning on makes the record of an app that is off
	f.carry = f.carry && !f.over
	return f
}

// KeepsApproval says whether the press these choices are previewed for goes on
// with the approval the app has: turning it on again, or, for an app that is on,
// confirming it. False: a new trial. It only reads.
func (s *Service) KeepsApproval(project, app string, picks, acked map[string]string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.resolve(project, app, picks, acked)
	if err != nil || r.existing == nil {
		return false, err
	}
	pw, _, err := s.power(r, project, app)
	if err != nil {
		return false, err
	}
	latest, err := s.latest(r.existing.ID)
	if err != nil {
		return false, err
	}
	if !r.existing.Enabled {
		return turnOnKeeps(*r.existing, latest, r, pw), nil
	}
	return confirmFateOf(*r.existing, latest, r, pw, s.cfg.Now()).carry, nil
}

// ReconfirmAcked is ReconfirmShown for a caller that has no digest of the power
// on screen: the live one is taken.
func (s *Service) ReconfirmAcked(project, app string, picks map[string]string, acked map[string]string, params map[string]any, shownNeedsHash, actor string) error {
	_, pw, err := s.PreviewPower(project, app, picks, acked)
	sh := Shown{NeedsHash: shownNeedsHash}
	if err == nil { // ReconfirmShown says what is wrong, in its own order
		sh.PowerDigest = pw.Digest()
	}
	return s.ReconfirmShown(project, app, picks, acked, params, sh, actor)
}

// ReconfirmShown confirms what the instance asks for now. The instance must
// be waiting for it (ReconfirmWaits: paused need_reconfirm, or drifted); acked
// are the full-access ticks and shown binds the confirm to the PreviewPower the
// person saw with them. params carries the answer to a setting the new version
// added and the instance has no value for (nil when there is none). The
// approval moves to a new record with the same start and end only when it is
// held, the app asks for no more than was confirmed (needs.Grows), the project
// side is what was confirmed (projectSideSame) and the record covers it, so who
// it signs in as is the same too; repositories to read may be more. Anything else
// is a new trial, for the term the person chose last. An app that is off gets no
// record: turning it on makes one.
func (s *Service) ReconfirmShown(project, app string, picks, acked map[string]string, params map[string]any, shown Shown, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return err
	}
	if in.Paused != PausedNeedReconfirm {
		live, same, err := s.live(in)
		if err != nil {
			return err
		}
		if !ReconfirmWaits(in, live, same) {
			return ErrNotPaused
		}
	}
	r, err := s.resolve(project, app, picks, acked)
	if err != nil {
		return err
	}
	if err := r.gitHubNeeded(); err != nil {
		return err
	}
	if err := r.bind(shown.NeedsHash); err != nil {
		return err
	}
	pj, err := resolveParams(r.app.Manifest, in.Params, params)
	if err != nil {
		return err
	}
	c, err := r.confirmedColumns(pj)
	if err != nil {
		return err
	}
	pw, _, err := s.power(r, project, app)
	if err != nil {
		return err
	}
	if !sameText(shown.PowerDigest, pw.Digest()) {
		return ErrNeedsChanged
	}
	latest, err := s.latest(in.ID)
	if err != nil {
		return err
	}
	now := s.cfg.Now()
	c.ClearPaused = PausedNeedReconfirm
	f := confirmFateOf(in, latest, r, pw, now)
	carry := f.carry
	c.CarryApproval, c.OldRequest = carry, permission.Void
	what := "v" + in.Version + " to v" + r.app.Version
	if in.Version == r.app.Version {
		what = "v" + in.Version + " confirmed again"
		if !f.same && f.unread == "" {
			what = "project changed"
		}
	}
	detail := what + " · " + needsDetail(r.app.Version, r.res)
	// Only an approval of the confirm being replaced is one (an older one
	// covers nothing; SetConfirmed's carry moves only that one), so only it is
	// "kept" or sent back to trial. The approval's fate goes first: the detail
	// is cut to the row's size.
	approved := in.ApprovedHash != "" && in.ApprovedHash == in.NeedsHash
	if approved {
		switch {
		case carry:
			detail = "approval kept · " + detail
		case f.unread != "":
			detail = "back to trial: " + f.unread + " · " + detail
		case f.grew:
			detail = "back to trial: it asks for more · " + detail
		case f.over:
			detail = "back to trial: the approval was over · " + detail
		default:
			detail = "back to trial: what it uses changed · " + detail
		}
	}
	if err := s.record(ActionReconfirm, project, app, actor, detail); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
	}
	if in.Enabled {
		var req permission.Request
		if carry {
			req, err = s.newApproval(in, c.NeedsHash, pw, latest.Term, latest.TrialRun, actor, approvedHere, now)
			req.StartsAt, req.EndsAt = latest.StartsAt, latest.EndsAt
		} else {
			req, err = s.newTrial(in, c.NeedsHash, pw, termOf(latest))
		}
		if err != nil {
			return err
		}
		more := "confirmed again"
		if latest != nil {
			if added, _ := permission.OnlyMoreRepos(latest.Power, pw); len(added) > 0 {
				more += " · " + addedRow(added)
			}
		}
		if err := s.grant(in, req, actor, more); err != nil {
			return err
		}
		c.Request = &req
	}
	if err := s.cfg.Store.SetConfirmed(in.ID, c); err != nil {
		return err
	}
	if err := s.tellWrites(); err != nil {
		return fmt.Errorf("apps: the app is confirmed, but an audit row could not be written: %w", err)
	}
	return nil
}

// RaiseCeiling raises the paid-API ceiling of this month to twice what the app
// declares (per_month_usd of the sources that are on), for this month only. usd
// is the amount the person was shown and must equal it. A budget_ceiling pause
// ends with the raise; another pause stays.
func (s *Service) RaiseCeiling(project, app, month string, usd float64, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return err
	}
	if month != s.cfg.Now().Format("2006-01") {
		return ErrBadMonth
	}
	m, err := ConfirmedManifest(in)
	if err != nil {
		return err
	}
	var on []string
	_ = json.Unmarshal([]byte(in.SourcesOn), &on)
	total, _ := MonthCeiling(m, on, "", month)
	if !(total > 0) {
		return ErrNoCeiling
	}
	want := 2 * total
	if math.Abs(usd-want) > 0.005 {
		return ErrCeilingMismatch
	}
	_, eff := MonthCeiling(m, on, in.CeilingOverride, month)
	if eff > total+0.005 {
		return ErrCeilingAlreadyRaised
	}
	spent, err := s.cfg.Store.MonthUSD(in.ID, month)
	if err != nil {
		return err
	}
	if monthRoom(m, on, eff, spent) {
		return ErrNothingToRaise
	}
	if err := s.record(ActionCeilingRaise, project, app, actor, fmt.Sprintf("%s to $%.2f", month, want)); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was changed: %w", err)
	}
	if err := s.cfg.Store.SetCeilingOverride(in.ID, month, want); err != nil {
		return err
	}
	_, err = s.cfg.Store.ClearPaused(in.ID, PausedBudgetCeiling)
	return err
}

// MonthCeiling is the paid-API ceiling of a month ("2006-01"): base is the
// total of per_month_usd of the paid sources that are on, effective is what
// holds that month, the month's raised ceiling (override is the instance's
// ceiling_override JSON) when it has one above zero, else base. An override that
// cannot be read never raises. The runner's caps, RaiseCeiling and the card all
// read the ceiling here.
func MonthCeiling(m *manifest.Manifest, sourcesOn []string, override, month string) (base, effective float64) {
	for _, n := range sourcesOn {
		if pa := m.Sources[n].PaidAPI; pa != nil {
			base += pa.PerMonthUSD
		}
	}
	raised := map[string]float64{}
	_ = json.Unmarshal([]byte(override), &raised)
	if v := raised[month]; v > 0 {
		return base, v
	}
	return base, base
}

// monthRoom says whether the month still has room for a request of the
// cheapest priced source that is on, the way the runner's cap works it out
// (a month with less than one request of room starts no paid step).
func monthRoom(m *manifest.Manifest, sourcesOn []string, ceiling, spent float64) bool {
	price := 0.0
	for _, n := range sourcesOn {
		if pa := m.Sources[n].PaidAPI; pa != nil && pa.USDPerRequest > 0 && (price == 0 || pa.USDPerRequest < price) {
			price = pa.USDPerRequest
		}
	}
	return price > 0 && math.Floor((ceiling-spent)/price+1e-6) >= 1
}

// ResumeIfNewMonth ends a budget_ceiling pause once the month of now has room
// again: the ceiling is a month's (spec §8 layer 5), so a new month starts with
// its own. It clears only that pause (ClearPaused, and only while it is still
// that one), with an app_resumed audit row; no other pause is touched. The
// pause stays while the month of now has less than one request of room. It
// returns the instance as it is after; the audit failing leaves it paused.
func (s *Service) ResumeIfNewMonth(in store.Instance, now time.Time) (store.Instance, error) {
	if in.Paused != PausedBudgetCeiling {
		return in, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.cfg.Store.GetInstance(in.ID)
	if err != nil {
		return in, err
	}
	if cur.Paused != PausedBudgetCeiling {
		return cur, nil // changed since the caller read it
	}
	m, err := ConfirmedManifest(cur)
	if err != nil {
		return cur, err
	}
	var on []string
	if err := json.Unmarshal([]byte(cur.SourcesOn), &on); err != nil {
		return cur, fmt.Errorf("%w: sources on: %v", ErrStoredChoices, err)
	}
	month := now.Format("2006-01")
	if base, ceiling := MonthCeiling(m, on, cur.CeilingOverride, month); base > 0 {
		spent, err := s.cfg.Store.MonthUSD(cur.ID, month)
		if err != nil {
			return cur, err
		}
		if !monthRoom(m, on, ceiling, spent) {
			return cur, nil
		}
	}
	if err := s.record(ActionResumed, cur.Project, cur.App, systemActor, "a new month started"); err != nil {
		return cur, fmt.Errorf("apps: the audit row could not be written, so the app stays paused: %w", err)
	}
	if _, err := s.cfg.Store.ClearPaused(cur.ID, PausedBudgetCeiling); err != nil {
		return cur, err
	}
	return s.cfg.Store.GetInstance(cur.ID)
}

// Budget is a paid app's money for this month, for the card.
type Budget struct {
	Month      string  // "2006-01"
	HasCeiling bool    // a paid source is on; false: nothing below applies
	SpentUSD   float64 // the ledger's total for the month, all sources
	CeilingUSD float64 // what holds this month: the manifest's, or the raised one
	BaseUSD    float64 // the manifest's
	// RaiseToUSD is always twice BaseUSD, raised or not. The raise is once a
	// month: the card must not offer the button when Raised is true (a second
	// raise is refused with ErrCeilingAlreadyRaised), nor when the app is not
	// paused for the ceiling.
	RaiseToUSD float64
	Raised     bool // this month's ceiling is above the manifest's
}

// Budget returns this month's paid-API numbers of the project's app. The pause
// class is the instance's own Paused (PausedBudgetCeiling at the ceiling).
func (s *Service) Budget(project, app string) (Budget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return Budget{}, err
	}
	m, err := ConfirmedManifest(in)
	if err != nil {
		return Budget{}, err
	}
	var on []string
	if err := json.Unmarshal([]byte(in.SourcesOn), &on); err != nil {
		return Budget{}, fmt.Errorf("%w: sources on: %v", ErrStoredChoices, err)
	}
	month := s.cfg.Now().Format("2006-01")
	base, eff := MonthCeiling(m, on, in.CeilingOverride, month)
	b := Budget{Month: month}
	if !(base > 0) {
		return b, nil
	}
	spent, err := s.cfg.Store.MonthUSD(in.ID, month)
	if err != nil {
		return Budget{}, err
	}
	b.HasCeiling, b.SpentUSD, b.CeilingUSD, b.BaseUSD, b.RaiseToUSD = true, spent, eff, base, 2*base
	b.Raised = eff > base+1e-9
	return b, nil
}

// DeleteFacts gathers the numbers the delete warning shows and a token that is
// the hash of exactly those numbers. Delete takes the token back, so what is
// deleted is what was shown.
func (s *Service) DeleteFacts(project, app string) (state.Facts, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return state.Facts{}, "", err
	}
	return s.factsLocked(in)
}

func (s *Service) factsLocked(in store.Instance) (state.Facts, string, error) {
	dir, err := s.instanceDir(in.ID)
	if err != nil {
		return state.Facts{}, "", err
	}
	runs, err := s.cfg.Store.ListRuns(in.ID, 0)
	if err != nil {
		return state.Facts{}, "", err
	}
	var starts []time.Time
	for _, r := range runs {
		if r.State == store.StateSkipped {
			continue // a skipped slot is not a run
		}
		t := r.StartedAt
		if t.IsZero() {
			t = r.CreatedAt
		}
		starts = append(starts, t)
	}
	f, err := state.DeleteFacts(dir, starts)
	if err != nil {
		return f, "", err
	}
	unix := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("delete-facts/1|%s|%d|%d|%d|%d|%d",
		in.ID, f.Runs, unix(f.FirstRun), unix(f.LastRun), f.Reports, f.StateBytes)))
	return f, hex.EncodeToString(sum[:]), nil
}

// Delete removes the instance with its runs, ledger and folder. factsToken is
// the token DeleteFacts returned with the warning; one that does not match the
// current facts is refused with ErrFactsChanged and nothing is touched. The
// rows go first (the store refuses while a run is running), then the folder.
func (s *Service) Delete(project, app, factsToken, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.find(project, app)
	if err != nil {
		return err
	}
	f, token, err := s.factsLocked(in)
	if err != nil {
		return err
	}
	if factsToken == "" || subtle.ConstantTimeCompare([]byte(factsToken), []byte(token)) != 1 {
		return ErrFactsChanged
	}
	runs, err := s.cfg.Store.ListRuns(in.ID, 0)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if r.State == store.StateRunning {
			return store.ErrBusy
		}
	}
	dir, err := s.instanceDir(in.ID)
	if err != nil {
		return err
	}
	detail := fmt.Sprintf("%d runs, %d reports, state %d bytes", f.Runs, f.Reports, f.StateBytes)
	// The records go with the app: rows they still need come first, and this one
	// speaks for the requests that are open.
	if err := s.tellWrites(); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was deleted: %w", err)
	}
	reqs, err := s.cfg.Store.ListRequests(in.ID, 0)
	if err != nil && len(reqs) == 0 { // else it is about damaged ones, which are listed too
		return err
	}
	open := 0
	for _, r := range reqs {
		if r.Mode == permission.SingleUse && (r.State == permission.Waiting || r.State == permission.Approved) {
			open++
		}
	}
	if open > 0 {
		detail += fmt.Sprintf(", %d open requests for a change", open)
	}
	if err := s.record(ActionDelete, project, app, actor, detail); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so nothing was deleted: %w", err)
	}
	if err := s.deleteInstance(in.ID, s.cfg.Now().Format("2006-01")); err != nil {
		return err
	}
	if err := removeInstanceDir(dir); err != nil {
		return fmt.Errorf("apps: the app was deleted but its folder could not be fully removed: %w", err)
	}
	return nil
}

// deleteInstance is the store's DeleteInstance, once more after the audit rows
// of requests for a change that were closed or used meanwhile: a no takes no
// lock of the service.
func (s *Service) deleteInstance(id, month string) error {
	err := s.cfg.Store.DeleteInstance(id, month)
	if !errors.Is(err, store.ErrRowDue) {
		return err
	}
	if err := s.tellWrites(); err != nil {
		return fmt.Errorf("apps: the audit row of a request could not be written, so the app was not deleted: %w", err)
	}
	return s.cfg.Store.DeleteInstance(id, month)
}

// removeInstanceDir removes an instance folder with its store marker
// (InstanceMarker) last: every other entry first, through an os.Root on the
// folder opened from an os.Root on its parent, then the marker, then the
// folder. A delete that stops halfway (an entry that cannot go, a crash)
// keeps the marker, so the next start's sweep finishes it. A folder that is
// not there is nothing to remove; a link is removed, never followed, also
// when it is swapped in after the check.
func removeInstanceDir(dir string) error {
	parent, id := filepath.Split(dir)
	apps, err := os.OpenRoot(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer apps.Close()
	fi, err := apps.Lstat(id)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !fi.IsDir():
		return apps.Remove(id)
	}
	if instanceDirOpenHook != nil {
		instanceDirOpenHook(id)
	}
	// Opened through the apps root, with a trailing slash: a link that
	// leaves the apps folder is refused and a FIFO fails as not a folder
	// instead of blocking the open. A link to another app's folder would
	// still be followed, so the opened folder must be the one checked above.
	root, err := apps.OpenRoot(id + "/")
	if err != nil {
		return err
	}
	defer root.Close()
	if got, err := root.Stat("."); err != nil {
		return err
	} else if !os.SameFile(fi, got) {
		return fmt.Errorf("apps: %s changed while it was being removed; nothing in it was removed", dir)
	}
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if e.Name() == InstanceMarker {
			continue
		}
		if err := root.RemoveAll(e.Name()); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...) // the marker stays
	}
	if err := root.Remove(InstanceMarker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Removed by name through the apps root: never through a link put there.
	return apps.Remove(id)
}

// instanceDirOpenHook, when set (tests only), runs between the check of an
// instance folder and its open.
var instanceDirOpenHook func(id string)

// CheckProjectDelete is the project delete guard: ErrProjectHasApps while the
// project has an app instance, turned on or off (its data and history live
// until the app is deleted). Wire it into the project delete path.
func (s *Service) CheckProjectDelete(project string) error {
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		return fmt.Errorf("apps: check the project's apps: %w", err)
	}
	for _, in := range list {
		if in.Project == project {
			return ErrProjectHasApps
		}
	}
	return nil
}

// OnCatalogLoad compares every instance with the catalog. An app whose new
// version asks for more than the person confirmed pauses (need_reconfirm), at
// load and not at run time, and goes back to trial (its approval is cleared);
// one that asks for the same or less is updated to the new version with an
// app_upgrade audit row and keeps its approval. A new version also ends a
// migration_failed pause (app_resumed), in the upgrade's own write: the new
// version's migration runs at the next run. An upgrade that fails or waits for
// a confirm leaves that pause or replaces it with need_reconfirm. An app no longer in the catalog and an instance already at the
// catalog version are left alone. Errors are collected per instance; the rest
// are still handled.
func (s *Service) OnCatalogLoad() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		return err
	}
	var errs []error
	for _, in := range list {
		app, err := s.app(in.App)
		if err != nil {
			continue
		}
		// An instance at the catalog's version is left alone, unless it is waiting
		// for a confirm: the catalog may be back at the version that was confirmed.
		// A wait for uncounted paid spend is the person's to end, never the
		// catalog's: at the same version there is nothing to do or record.
		if app.Version == in.Version && (in.Paused != PausedNeedReconfirm || store.HoldsForPerson(in.PauseReason)) {
			continue
		}
		if err := s.upgradeLocked(in, app); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", in.Project, in.App, err))
		}
	}
	errs = append(errs, s.tellWrites())
	return errors.Join(errs...)
}

func (s *Service) upgradeLocked(in store.Instance, app *catalog.App) error {
	latest, err := s.latest(in.ID)
	if err != nil {
		return err
	}
	old, _ := ConfirmedManifest(in)
	// What was confirmed cannot be read: nothing proves the new version asks for
	// no more, so it waits for a confirm.
	if grows(in, app) {
		return s.pauseLocked(in, latest, "needs to be confirmed again: v"+app.Version+" asks for more", "v"+app.Version+" asks for more")
	}
	// A new setting without a default and without an answer cannot run: it waits.
	params, perr := resolveParams(app.Manifest, in.Params, nil)
	if perr != nil {
		return s.pauseLocked(in, latest, "needs a new setting answered: v"+app.Version, "")
	}
	p, err := s.project(in.Project)
	if err != nil {
		return err
	}
	// Stored choices that cannot be read are none here (picks: the default
	// choice; sources on: none, so the hash differs and it waits; acks: none,
	// the same), and the approval is not carried over them: nothing shows the
	// upgraded instance runs what was approved (F3 fix round 2, as Reconfirm).
	var picks map[string]string
	readable := json.Unmarshal([]byte(in.Picks), &picks) == nil
	var on []string
	readable = json.Unmarshal([]byte(in.SourcesOn), &on) == nil && readable
	var acks map[string]string
	if in.Acks != "" {
		readable = json.Unmarshal([]byte(in.Acks), &acks) == nil && readable
	}
	// The hash stored with the upgrade must be one the person could have seen.
	// The confirmed manifest against the project as it is now must still give the
	// confirmed hash (same connections, accounts, kinds), and no source that was
	// off may have become possible: either one means the project is not what was
	// confirmed, so the upgrade waits for a confirm instead of recording a hash
	// for needs nobody saw.
	confirmed, err := needs.ResolveConfirmedAcked(old, p, picks, on, acks)
	if err != nil {
		return err
	}
	free, err := needs.Resolve(app.Manifest, p, picks)
	if err != nil {
		return err
	}
	if confirmed.NeedsHash != in.NeedsHash || turnsOnUnconfirmed(free, on) {
		// Another account is another approval; the same or less keeps it for the
		// confirm to judge.
		void := ""
		if latest != nil && !damaged(latest) {
			if pw, err := PowerOf(old, confirmed, s.cfg.Signer, in.Project, in.App, &latest.Power); err == nil {
				if ok, why := covers(latest, pw); !ok {
					void = why
				}
			}
		}
		return s.pauseLocked(in, latest, ReasonProjectChanged, void)
	}
	res, err := needs.ResolveConfirmedAcked(app.Manifest, p, picks, on, acks)
	if err != nil {
		return err
	}
	pw, err := PowerOf(app.Manifest, res, s.cfg.Signer, in.Project, in.App, prevPower(latest))
	if err != nil {
		log.Printf("apps: %s/%s: %v", in.Project, in.App, err)
		return s.pauseLocked(in, latest, signingWords(err), "")
	}
	// The hash does not see who the app signs in as, how that is narrowed, nor which
	// repositories it reads. An update never takes a change of them in, also when it
	// ends an earlier wait.
	if latest != nil && !damaged(latest) {
		if ok, why := covers(latest, pw); !ok {
			words := changedWords(latest, pw)
			if staysForConfirm(in, latest, pw, s.cfg.Now()) {
				why = ""
			}
			return s.pauseLocked(in, latest, words, why)
		}
	}
	picksJSON, onJSON := picksAndOn(res)
	b, err := json.Marshal(app.Manifest)
	if err != nil {
		return err
	}
	detail := "v" + in.Version + " to v" + app.Version
	if app.Version == in.Version {
		detail = "back to v" + app.Version + ", the version that was confirmed"
	}
	carry := readable && projectSideSame(confirmed, confirmed.NeedsHash == in.NeedsHash, res)
	now := s.cfg.Now()
	if latest != nil && latest.State == permission.Approved && errors.Is(latest.Usable(false, now), permission.ErrEnded) {
		if err := s.closeRequest(in, *latest, permission.Ended, "", now); err != nil {
			return err
		}
		latest.State = permission.Ended
	}
	c := store.Confirmed{
		Version: app.Version, ConfirmedNeeds: string(b), NeedsHash: res.NeedsHash,
		Params: params, Picks: picksJSON, SourcesOn: onJSON, Acks: acksJSON(res),
	}
	// It asks for nothing new and the project side is what was confirmed
	// (checked above; projectSideSame is the shared rule): the approval moves to
	// the new hash (plan §8 A3), and a held record with it, keeping its end. One
	// that ended or was stopped is left as it is. In every other case an app that
	// is on gets a record in trial for what it asks now.
	var trial *permission.Request
	switch {
	case carry && held(in, latest, now):
		c.CarryApproval, c.MoveReads = true, &pw
	case carry && isClosed(latest) && approvedNow(in) && sameTrial(in, latest):
		c.CarryApproval = true
	case isLive(latest) && latest.State == permission.Trial && latest.NeedsHash == res.NeedsHash:
		// Back at what its trial is for.
	default:
		c.OldRequest = permission.Void
		if in.Enabled {
			r, err := s.newTrial(in, res.NeedsHash, pw, termOf(latest))
			if err != nil {
				return err
			}
			trial, c.Request = &r, &r
		}
	}
	if in.ApprovedHash != "" && in.ApprovedHash == in.NeedsHash && !c.CarryApproval {
		why := "what it uses changed"
		switch {
		case !readable:
			why = "its stored choices could not be read"
		case carry:
			why = "its approval was not in force"
		}
		detail = "back to trial: " + why + " · " + detail
	}
	if err := s.record(ActionUpgrade, in.Project, in.App, systemActor, detail); err != nil {
		return fmt.Errorf("the audit row could not be written, so nothing was changed: %w", err)
	}
	if trial != nil {
		if err := s.grant(in, *trial, systemActor, "the app was updated to v"+app.Version); err != nil {
			return err
		}
	}
	// A catalog that is back to what was confirmed ends a wait it caused; a
	// new version ends a migration_failed pause, since it may fix the
	// migration (E5 carry). That one's app_resumed row is written first; if
	// it fails the instance stays paused at its old version.
	clear := PausedNeedReconfirm
	if store.HoldsForPerson(in.PauseReason) {
		// What an interrupted paid step spent is not counted: only the
		// person's confirm ends that wait.
		clear = ""
	}
	if in.Paused == PausedMigrationFailed {
		if err := s.record(ActionResumed, in.Project, in.App, systemActor,
			"v"+app.Version+" is a new version of the app: its state migration runs again at the next run"); err != nil {
			return fmt.Errorf("the audit row could not be written, so the app stays paused: %w", err)
		}
		clear = PausedMigrationFailed
	}
	c.ClearPaused = clear
	return s.cfg.Store.SetConfirmed(in.ID, c)
}

// pauseLocked pauses the instance for a confirm (need_reconfirm), with an
// app_paused audit row. void is why its approval is no longer for what it asks
// ("" when the approval stays, for the confirm to judge): the record is then
// void and the approval cleared in the same write (plan §8 A3), so a later
// shrink back cannot reopen it, with a row of its own. A pause only tightens, so
// it holds even when a row cannot be written; that error is returned. Already
// waiting: nothing but, with void, the approval taken. latest is its newest
// record.
func (s *Service) pauseLocked(in store.Instance, latest *permission.Request, reason, void string) error {
	var aerr error
	if in.Paused == PausedNeedReconfirm {
		// Already waiting; the Preview shows the latest version.
		if void == "" || (in.ApprovedHash == "" && !isLive(latest)) {
			return nil
		}
		if in.ApprovedHash != "" {
			aerr = s.record(ActionPaused, in.Project, in.App, systemActor, "approval cleared: "+void)
		}
		if err := s.cfg.Store.ClearApproval(in.ID); err != nil {
			return err
		}
	} else {
		aerr = s.record(ActionPaused, in.Project, in.App, systemActor, reason)
		set := s.cfg.Store.SetPaused
		if void != "" {
			set = s.cfg.Store.SetPausedClearingApproval
		}
		if err := set(in.ID, PausedNeedReconfirm, reason); err != nil {
			return err
		}
	}
	if void != "" && isLive(latest) {
		aerr = errors.Join(aerr, s.recordRequest(ActionPermissionVoid, in, *latest, systemActor, void))
	}
	aerr = errors.Join(aerr, s.tellWrites())
	if aerr != nil {
		return fmt.Errorf("the app waits for a confirm, but the audit row could not be written: %w", aerr)
	}
	return nil
}

// Fits says whether the project can run app m as it stands: preview's
// resolver with no picks has nothing unmet (connections, websites, the agent
// account), and an app that reads AWS or GitHub has at least one source of
// them on (a source waiting for a pick is on). Local reads only (p is already
// read).
func Fits(m *manifest.Manifest, p needs.Project) bool {
	if m == nil {
		return false
	}
	res, err := needs.Resolve(m, p, nil)
	if err != nil || len(res.Unmet) > 0 {
		return false
	}
	reads, on := false, false
	for _, st := range res.Sources {
		if src := m.Sources[st.Name]; src.AWS != nil || src.GitHub != nil {
			reads = true
			on = on || st.On
		}
	}
	return !reads || on
}
