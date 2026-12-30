package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/ssologin"
	"github.com/culiops/culibox/internal/web"
)

// grantCheckTimeout bounds the box listing a grant (or the grant panel) waits on.
const grantCheckTimeout = 5 * time.Second

// errClaimUnchecked is what a grant is refused with when the workspace check
// itself failed: fixed text, the cause goes to the daemon log.
var errClaimUnchecked = errors.New("could not check this folder's boxes; try again")

// ssoRunner is the sign-in runner as the service uses it (*ssologin.Runner).
type ssoRunner interface {
	Start(key, profile string, done ssologin.Done) (ssologin.State, error)
	Status(key string) (ssologin.State, bool)
}

// elevationService is the daemon's side of write elevation and the in-UI SSO
// sign-in: the broker holds the state, this resolves ids to sessions and
// supplies the host-side checks. It holds only pointers and funcs.
type elevationService struct {
	brk     *broker.Broker
	runner  ssoRunner // nil = no aws CLI on the daemon's PATH
	get     func(id string) (*session.Session, bool)
	list    func() []session.Info
	blocker boxCheck                    // box.Manager.GrantBlocker: the grant panel's read-only view
	claim   boxCheck                    // box.Manager.ClaimForGrant: the grant's own check
	exited  func(*session.Session) bool // nil = (*session.Session).Exited; a seam for tests
	hosts   *hostFolders                // Host sessions' folders for the box layer's hook (#360); nil = none
	// signIn reads a source profile's sign-in state from the local token cache
	// (direct: an sso_direct connection's stricter reading); nil = broker.SignInOf,
	// or broker.SignInOfDirect when direct. A seam for tests.
	signIn func(ctx context.Context, profile string, direct bool, now time.Time) broker.SignIn
}

// signInReadTimeout bounds one sign-in read: the status reply waits on it.
const signInReadTimeout = 2 * time.Second

// boxCheck is the box layer's answer to "what stands in the way of a grant in
// this folder".
type boxCheck func(ctx context.Context, cwd, self string) (box.GrantBlock, error)

var _ web.ElevationService = elevationService{}

// wireElevation puts write elevation and the page's AWS sign-in on the API and
// its status reply. boxes is nil on a machine without a box layer: the sign-in
// works there, for Host sessions, and there are no write windows. next is what
// to do to get a box layer (nil, or "", when nothing says), for the refusal.
func wireElevation(api *web.API, status *web.AWSStatusAdapter, b *brokerService, boxes *box.Manager,
	get func(id string) (*session.Session, bool), list func() []session.Info, next func() (string, string)) {
	es := elevationService{brk: b.Hooks.B, get: get, list: list}
	if b.SSO != nil { // a nil *Runner must stay a nil interface
		es.runner = b.SSO
	}
	if boxes == nil {
		api.Elevation = windowlessElevation{es, next}
	} else {
		es.blocker, es.claim, es.hosts = boxes.GrantBlocker, boxes.ClaimForGrant, newHostFolders()
		b.Hooks.B.SetClaimCheck(es.claimCheck)
		// #325: an elevatable session's folder is shared until it holds write
		// credentials. Before the API serves: no boxed spawn can run earlier,
		// and without the hook exclusive boxes refuse every other spawn.
		boxes.SetWriteHold(es.writeHold)
		// #360: a broker-served Host session's window closes its folder
		// too. Host sessions reattached at boot are held as adopted boxes.
		es.seedHostFolders(time.Now())
		// #331: the guardrail cache is in memory; check the surviving
		// sessions' write roles in the background, so their grant panel
		// shows the real state instead of "not checked" for long.
		es.seedGuardrails()
		boxes.SetHostHolds(es.hostHolds)
		api.Elevation = es
		status.Elevation = b.Hooks.B.Elevation
		status.Grant = es.grantContext
	}
	status.SSO = es.ssoStatus
	status.SignIn = es.signInByConn
}

// windowlessElevation is the service of a machine without a box layer. A write
// window needs it: the box layer is what holds the folder and looks at its boxes.
// The broker would refuse too (no claim check is installed), but not in words
// that tell the user what to do.
type windowlessElevation struct {
	elevationService
	next func() (string, string) // the box layer's next step, asked at each refusal
}

const noWindowsMsg = "write windows need boxes, which do not work on this computer; run `culibox doctor` to see why"

// why is the refusal. It reads the next step each time: a Docker installed since
// boot asks for a restart, not for an install.
func (e windowlessElevation) why() string {
	if e.next != nil {
		if step, _ := e.next(); step != "" {
			return "write windows need boxes: " + step
		}
	}
	return noWindowsMsg
}

func (e windowlessElevation) Grant(id string, req broker.ElevateRequest) (broker.ElevationView, error) {
	if _, ok := e.bound(id); !ok {
		return broker.ElevationView{}, web.ErrElevationUnknown
	}
	why := e.why()
	e.brk.RefuseElevation(id, req.Cred, why)
	return broker.ElevationView{}, fmt.Errorf("%w: %s", broker.ErrElevateRefused, why)
}

// bound is the session with that id when it is a live session with an AWS
// binding (inline or named connections), boxed or broker-served on Host (see
// boundOrExited): the only kind elevation and the sign-in card apply to.
func (e elevationService) bound(id string) (*session.Session, bool) {
	s, ok := e.boundOrExited(id)
	if !ok || e.isExited(s) {
		return nil, false
	}
	return s, true
}

func (e elevationService) isExited(s *session.Session) bool {
	if e.exited != nil {
		return e.exited(s)
	}
	return s.Exited()
}

// boundOrExited is bound without the liveness test: a session with an AWS
// binding (inline or named connections) that may already have exited but is
// still listed. It is boxed, or a Host session whose bindings the broker
// serves (D8, #360); a Host session without them (plain, or one an older
// release started without node) has no card.
func (e elevationService) boundOrExited(id string) (*session.Session, bool) {
	s, ok := e.get(id)
	if !ok || s == nil || (s.AWS == nil && len(s.AWSConns) == 0) || !brokerTier(s) {
		return nil, false
	}
	return s, true
}

// brokerTier: the session's bindings go through the broker, in a box or on
// Host (HostBroker).
func brokerTier(s *session.Session) bool {
	return s.Runtime == config.RuntimeBox || (s.Runtime == config.RuntimeHost && s.HostBroker)
}

// hostTier: a Host session served by the broker. It has no box of its own.
func hostTier(s *session.Session) bool {
	return s.Runtime == config.RuntimeHost && s.HostBroker
}

// Grant asks the broker for a write window. The broker resolves req.Name
// against the session's own connections and applies every refusal.
func (e elevationService) Grant(id string, req broker.ElevateRequest) (broker.ElevationView, error) {
	s, ok := e.bound(id)
	if !ok {
		return broker.ElevationView{}, web.ErrElevationUnknown
	}
	if hostTier(s) {
		// Before Elevate starts the write hold: from then on the box layer's
		// hook sees the folder, as it sees an exclusive box's (#360).
		e.hosts.add(id, s.Cwd, time.Time{})
	}
	return e.brk.Elevate(id, req)
}

// Drop ends the window. Dropping when none is active is still a success: the
// reply is the inactive view. It also works for an exited session that is still
// listed: dropping only lowers power, and an overlay outlives its session.
func (e elevationService) Drop(id, cred string) (broker.ElevationView, error) {
	if _, ok := e.boundOrExited(id); !ok {
		return broker.ElevationView{}, web.ErrElevationUnknown
	}
	v, _ := e.brk.Drop(id, cred)
	return v, nil
}

func (e elevationService) Refused(id, cred, reason string) {
	e.brk.RefuseElevation(id, cred, reason)
}

// SSOLogin starts (or joins) the sign-in for the session's recorded source
// profile: the inline binding's (name ""), or that of the connection name
// names. The profile comes from the session, never from the request; a name
// the session does not have, or a missing one where it has connections, is
// web.ErrConnectionName. Any other failure, or no aws CLI on this host, is an
// SSOLoginError carrying the command the human can run instead.
func (e elevationService) SSOLogin(id, name string) (ssologin.State, error) {
	s, ok := e.bound(id)
	if !ok {
		return ssologin.State{}, web.ErrElevationUnknown
	}
	p, ok := recordedProfile(s, name)
	if !ok {
		return ssologin.State{}, web.ErrConnectionName
	}
	command := ssologin.HostCommand(p)
	if command == "" { // a restored binding is not re-validated at load: do it here
		return ssologin.State{}, &web.SSOLoginError{Err: errors.New("the session's source profile name is not valid")}
	}
	if e.runner == nil {
		return ssologin.State{}, &web.SSOLoginError{Command: command, Err: errors.New("the aws CLI is not on the daemon's PATH")}
	}
	key := e.brk.SourceKeyOf(p)
	st, err := e.runner.Start(key, p, func(ok bool, detail string) { e.brk.SSOLoginDone(key, id, name, ok, detail) })
	if err != nil {
		return ssologin.State{}, &web.SSOLoginError{Command: command, Err: err}
	}
	return st, nil
}

// signInByConn is each named connection's sign-in state, by connection name,
// for the session's status reply. The source is the profile the session recorded
// at spawn (the one its mints use), never the current config, and a recorded
// name that is not a valid profile is not read. nil unless the session is live,
// broker-served and has named connections: the legacy inline binding gets none.
// Each (profile, direct) pair is read once per call, with a short timeout. The
// reads come from the local token cache and carry no secret out.
func (e elevationService) signInByConn(id string) map[string]broker.SignIn {
	s, ok := e.bound(id)
	if !ok || len(s.AWSConns) == 0 {
		return nil
	}
	read := e.signIn
	if read == nil {
		read = func(ctx context.Context, p string, direct bool, now time.Time) broker.SignIn {
			if direct {
				return broker.SignInOfDirect(ctx, p, now)
			}
			return broker.SignInOf(ctx, p, now)
		}
	}
	type key struct {
		profile string
		direct  bool
	}
	ctx, cancel := context.WithTimeout(context.Background(), signInReadTimeout)
	defer cancel()
	now, seen := time.Now(), map[key]broker.SignIn{}
	out := make(map[string]broker.SignIn, len(s.AWSConns))
	for _, c := range s.AWSConns {
		if !ssologin.ValidProfile(c.SourceProfile) {
			continue
		}
		k := key{c.SourceProfile, c.SSODirect()}
		r, ok := seen[k]
		if !ok {
			r = read(ctx, k.profile, k.direct, now)
			seen[k] = r
		}
		out[c.Name] = r
	}
	return out
}

// recordedProfile is the source profile recorded for name on session s: the
// inline binding's for "", a named connection's otherwise. ok is false when
// the name does not fit the session (a name on the legacy binding, none or an
// unbound one where it has connections).
func recordedProfile(s *session.Session, name string) (string, bool) {
	if len(s.AWSConns) > 0 {
		if name == "" {
			return "", false
		}
		c, ok := config.AWSConnByName(s.AWSConns, name)
		return c.SourceProfile, ok
	}
	if s.AWS == nil || name != "" {
		return "", false
	}
	return s.AWS.SourceProfile, true
}

// claimCheck is the broker's grant-time check (spec correction 8): no other
// running box, of any instance, may use this session's workspace. It runs
// after the broker has started the session's write hold, so the box layer's
// ClaimForGrant either sees a spawn racing the grant or that spawn sees the
// hold (#325). A check that could not run refuses the grant.
func (e elevationService) claimCheck(id string) error {
	s, ok := e.get(id)
	if !ok || s == nil {
		return web.ErrElevationUnknown
	}
	msg, err := e.blockerFor(s, e.claim)
	if err != nil {
		log.Printf("grant claim check for %s: %v", id, err)
		return errClaimUnchecked
	}
	if msg != "" {
		return errors.New(msg)
	}
	return nil
}

// blockerFor runs check for session s and words what it found: a box of this
// instance is named by the live sessions in it (#325), anything else by the
// box layer's own sentence. For a Host session a listing that failed because
// Docker (or the Mac's VM) is confirmed not running is no blocker: no box can
// be running, so none uses the folder (#360). Any other failure is an error,
// for which the caller refuses; a box session's is always one, as before.
// The assumption: a Docker daemon that does not answer runs no box. A dockerd
// with live-restore keeps containers running while it is stopped, and a remote
// DOCKER_HOST that cannot be reached says nothing about the boxes on it; either
// breaks it (docs/SECURITY.md, Known limits).
func (e elevationService) blockerFor(s *session.Session, check boxCheck) (string, error) {
	if check == nil {
		return "", errors.New("no box manager")
	}
	ctx, cancel := context.WithTimeout(context.Background(), grantCheckTimeout)
	defer cancel()
	gb, err := check(ctx, s.Cwd, s.Box)
	if err != nil && hostTier(s) && s.Box == "" && errors.Is(err, box.ErrDockerNotRunning) {
		log.Printf("grant check for %s: %v; no box can be running, so none uses its folder", s.ID, err)
		return "", nil
	}
	if err != nil || gb.Why == "" {
		return "", err
	}
	if gb.Box == "" {
		return gb.Why, nil
	}
	var labels []string
	if e.list != nil {
		for _, in := range e.list() {
			if in.Exited || in.ID == s.ID {
				continue
			}
			if o, ok := e.get(in.ID); ok && o != nil && o.Box == gb.Box {
				labels = append(labels, sessionLabel(in))
			}
		}
	}
	switch len(labels) {
	case 0:
		return gb.Why, nil
	case 1:
		return labels[0] + " uses this folder in another box; end it first, then grant write access " +
			"(no other box may share the folder while a write window is open)", nil
	}
	return strings.Join(labels, ", ") + " use this folder in another box; end them first, then grant write access " +
		"(no other box may share the folder while a write window is open)", nil
}

// sessionLabel names a session in a message: its display name and id, or the
// id alone when it has no name.
func sessionLabel(in session.Info) string {
	if in.Name == "" {
		return "session " + in.ID
	}
	return fmt.Sprintf("session %q (%s)", in.Name, in.ID)
}

// writeHold is the box layer's write-hold hook (box.WriteHold, #325): the
// broker's answer for the session, led by its name. It runs under the box
// layer's opMu, so it takes as little as it can: the broker's lock and one
// session lookup (the manager's lock, then that session's own), neither of
// which ever waits on opMu. Never the full session list.
func (e elevationService) writeHold(sid string, adoptedAt time.Time) (string, time.Time) {
	why, until := e.brk.WriteHold(sid, adoptedAt)
	if why == "" {
		return "", time.Time{}
	}
	if sid == "" { // a box reaped at boot: its session is not known (#333)
		return "a session " + why, until
	}
	in := session.Info{ID: sid}
	if e.get != nil {
		if s, ok := e.get(sid); ok && s != nil {
			in.Name = s.Name()
		}
	}
	return sessionLabel(in) + " " + why, until
}

// ssoStatus is the sso object of GET .../aws: whether the session waits on a
// sign-in, the host command, and the flow in progress. ok is false when there
// is nothing to say. A session with connections gets one Sources entry per
// sign-in source that is expired or has a flow.
func (e elevationService) ssoStatus(id string) (web.SSOStatus, bool) {
	s, ok := e.bound(id)
	if !ok {
		return web.SSOStatus{}, false
	}
	if len(s.AWSConns) > 0 {
		return e.connSSOStatus(id, s.AWSConns)
	}
	p := s.AWS.SourceProfile
	key := e.brk.SSOExpired(id)
	out := web.SSOStatus{Expired: key != "", Source: key}
	if e.runner != nil && ssologin.ValidProfile(p) {
		runKey := key
		if runKey == "" {
			runKey = e.brk.SourceKeyOf(p)
		}
		if st, found := e.runner.Status(runKey); found {
			out.Login = &st
			out.Source = runKey
		}
	}
	if !out.Expired && out.Login == nil {
		return web.SSOStatus{}, false
	}
	out.Command = ssologin.HostCommand(p) // "" when the recorded name is not valid
	return out, true
}

// connSSOStatus groups a session's connections (sorted by name) by sign-in
// source. A connection whose mint failed is keyed on the source it failed on;
// the others on their profile's current source. The command names the first
// connection's recorded profile in each group.
func (e elevationService) connSSOStatus(id string, conns []config.AWSConnection) (web.SSOStatus, bool) {
	expired := e.brk.SSOExpiredConns(id)
	var out web.SSOStatus
	at := map[string]int{} // source -> its index in out.Sources
	for _, c := range conns {
		key, isExpired := expired[c.Name]
		if !isExpired {
			key = e.brk.SourceKeyOf(c.SourceProfile)
		}
		i, seen := at[key]
		if !seen {
			i = len(out.Sources)
			at[key] = i
			out.Sources = append(out.Sources, web.SSOSource{Source: key, Command: ssologin.HostCommand(c.SourceProfile)})
		}
		src := &out.Sources[i]
		src.Names = append(src.Names, c.Name)
		src.Expired = src.Expired || isExpired
	}
	kept := out.Sources[:0]
	for _, src := range out.Sources {
		if e.runner != nil && src.Command != "" { // a valid recorded profile, so a flow may exist
			if st, found := e.runner.Status(src.Source); found {
				src.Login = &st
			}
		}
		if src.Expired || src.Login != nil {
			kept = append(kept, src)
		}
	}
	if len(kept) == 0 {
		return web.SSOStatus{}, false
	}
	out.Sources = kept
	out.Source = kept[0].Source
	for _, src := range kept {
		out.Expired = out.Expired || src.Expired
	}
	return out, true
}

// grantContext fills the grant panel: the live host-tier sessions (which are
// not contained and can reach the same credentials the box cannot) and why a
// grant would be refused right now. For a session with connections it also
// says, per write-capable connection, what another connection's window or
// leftover write credentials block.
func (e elevationService) grantContext(id string) web.GrantContext {
	gc := web.GrantContext{HostSessions: []web.HostSession{}}
	s, ok := e.bound(id)
	if !ok || !elevatable(s) {
		// Nothing can be granted here (exited, unbound, not elevatable), so
		// there is no panel to fill: skip the box listing that would otherwise
		// run on every poll of GET .../aws.
		return gc
	}
	gc.Guardrail, gc.GuardrailReason = e.guardrailStates(s)
	for _, c := range s.AWSConns {
		if c.Elevate == nil {
			continue
		}
		if msg := e.brk.GrantConflict(id, c.Name); msg != "" {
			if gc.ConnBlocked == nil {
				gc.ConnBlocked = map[string]string{}
			}
			gc.ConnBlocked[c.Name] = msg
		}
	}
	if e.list != nil {
		for _, in := range e.list() {
			if in.Runtime == config.RuntimeHost && !in.Exited && in.ID != id { // not the Host session being elevated (#360)
				gc.HostSessions = append(gc.HostSessions, web.HostSession{ID: in.ID, Name: in.Name})
			}
		}
	}
	msg, err := e.blockerFor(s, e.blocker)
	if err != nil {
		log.Printf("grant context for %s: %v", id, err)
		gc.Blocked = errClaimUnchecked.Error()
		return gc
	}
	gc.Blocked = msg
	return gc
}

// guardrailStates is the last guardrail check of each write role the session
// can be granted: the connection's name as key, "" for the legacy binding. A
// binding the broker holds no result for (the cache is in memory, so every
// restart empties it until the boot check or a grant fills it) reads unverified
// with reason not_checked, never as a missing key: the panel must not look
// safer than the policy a window will apply. A binding that cannot be granted
// at all (no elevate role, sso_direct) is left out. reasons holds, for an
// unverified state only, the enum reason the check gave.
func (e elevationService) guardrailStates(s *session.Session) (out, reasons map[string]string) {
	if e.brk == nil {
		return nil, nil
	}
	add := func(key string, b config.AWSBinding) {
		if b.Elevate == nil {
			return
		}
		if _, ok := broker.GuardrailTargetOf(b); !ok {
			return // it cannot be granted, so no panel line
		}
		r := e.brk.GuardrailOf(b)
		if r.State == "" || r.Reason == awsprobe.ReasonNotChecked { // fail closed
			r = awsprobe.GuardrailResult{State: awsprobe.GuardrailUnverified, Reason: awsprobe.ReasonNotChecked}
		}
		if out == nil {
			out = map[string]string{}
		}
		out[key] = string(r.State)
		if r.State == awsprobe.GuardrailUnverified && r.Reason != "" {
			if reasons == nil {
				reasons = map[string]string{}
			}
			reasons[key] = string(r.Reason)
		}
	}
	if s.AWS != nil {
		add("", *s.AWS)
	}
	for _, c := range s.AWSConns {
		add(c.Name, c.AWSBinding)
	}
	return out, reasons
}

// elevatable: the session's inline binding, or at least one of its
// connections, names an elevate role.
func elevatable(s *session.Session) bool {
	if s.AWS != nil {
		return s.AWS.Elevate != nil
	}
	for _, c := range s.AWSConns {
		if c.Elevate != nil {
			return true
		}
	}
	return false
}

// hostFolders records the folder of each broker-served Host session that asked
// for a write window, or was running when CuliBox started, so the box layer
// keeps boxes out of it while the session may hold write credentials (#360),
// as it does for an exclusive box's folder (#325, #333). A Host session has no
// box, so no container listing shows it.
type hostFolders struct {
	mu sync.Mutex
	m  map[string]hostFolder
}

// hostFolder is one Host session's folder (symlink-resolved when it could be)
// and when it was adopted at boot (zero for one this process granted).
type hostFolder struct {
	ws        string
	adoptedAt time.Time
}

func newHostFolders() *hostFolders { return &hostFolders{m: map[string]hostFolder{}} }

// add records sid's folder. A boot adoption is kept when the session asks
// again. A cwd that is not absolute is kept as is: the box layer reads it as
// not known, which overlaps every folder (fail closed).
func (h *hostFolders) add(sid, cwd string, adoptedAt time.Time) {
	if h == nil {
		return
	}
	ws := cwd
	if filepath.IsAbs(cwd) {
		ws = filepath.Clean(cwd)
		if r, err := filepath.EvalSymlinks(cwd); err == nil {
			ws = r
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if old, ok := h.m[sid]; ok && adoptedAt.IsZero() {
		adoptedAt = old.adoptedAt
	}
	h.m[sid] = hostFolder{ws: ws, adoptedAt: adoptedAt}
}

func (h *hostFolders) remove(sid string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.m, sid)
}

func (h *hostFolders) snapshot() map[string]hostFolder {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]hostFolder, len(h.m))
	for k, v := range h.m {
		out[k] = v
	}
	return out
}

// seedHostFolders records, at boot, every live broker-served Host session that
// can be elevated: write credentials it was given before the restart may still
// be valid, as for a box adopted then (#333). Call it before the API serves.
func (e elevationService) seedHostFolders(now time.Time) {
	if e.hosts == nil || e.list == nil {
		return
	}
	for _, in := range e.list() {
		if s, ok := e.get(in.ID); ok && s != nil && hostTier(s) && elevatable(s) && !e.isExited(s) {
			e.hosts.add(in.ID, s.Cwd, now)
		}
	}
}

// seedGuardrails starts, at boot, the background guardrail check of every live
// broker-served session that can be elevated, boxed or Host: the broker's
// cache is in memory, so without it the grant panel of a session that survived
// the restart shows "not checked" until a grant or a new spawn fills it. The
// check is the spawn's own (same dedupe, same broker context, never blocks).
func (e elevationService) seedGuardrails() {
	if e.brk == nil || e.list == nil {
		return
	}
	for _, in := range e.list() {
		s, ok := e.boundOrExited(in.ID)
		if !ok || !elevatable(s) || e.isExited(s) {
			continue
		}
		e.brk.KickGuardrail(in.ID, s.Agent, config.Bindings{AWS: s.AWS, AWSConns: s.AWSConns})
	}
}

// hostHolds is the box layer's Host-hold hook (box.HostHolds): each recorded
// Host session the broker still holds, with its folder. It runs under the box
// layer's opMu, so, as writeHold, it takes only the broker's lock and one
// lookup per recorded Host session, whose lock never waits on opMu (a Host
// session makes no box call). Never the full session list. A session that has
// ended and holds nothing is forgotten.
func (e elevationService) hostHolds() []box.HostHold {
	if e.hosts == nil {
		return nil
	}
	held := e.hosts.snapshot()
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []box.HostHold
	for _, id := range ids {
		f := held[id]
		why, until := e.writeHold(id, f.adoptedAt)
		s, ok := e.get(id)
		ended := !ok || s == nil || e.isExited(s)
		if why == "" {
			if ended {
				e.hosts.remove(id)
			}
			continue
		}
		out = append(out, box.HostHold{Workspace: f.ws, Why: why, Until: until, Ended: ended})
	}
	return out
}
