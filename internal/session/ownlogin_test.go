package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// fakeSpawnAudit records what the Manager asks it to audit. err fails the
// host_own_login rows, envErr the spawn_env rows; onEnv runs at each
// spawn_env write (outside the lock), before the row is kept.
type fakeSpawnAudit struct {
	mu      sync.Mutex
	recs    []HostOwnLoginRecord
	err     error
	envRecs []SpawnEnvRecord
	envErr  error
	onEnv   func(SpawnEnvRecord)

	// #427: the Host ack, Host login and end-with-work-not-home rows.
	acks     []HostAckRecord
	ackErr   error
	logins   []HostLoginRecord
	loginErr error
	ends     []SessionEndRecord
	endErr   error
	asides   []LoginAsideRecord
	asideErr error
	resumes  []ResumeRecord
	resErr   error
	onResume func()
	onEnd    func(SessionEndRecord) // runs at each end write (outside the lock), before the row is kept
}

func (f *fakeSpawnAudit) RecordHostAck(r HostAckRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ackErr != nil {
		return f.ackErr
	}
	f.acks = append(f.acks, r)
	return nil
}

func (f *fakeSpawnAudit) RecordHostLogin(r HostLoginRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loginErr != nil {
		return f.loginErr
	}
	f.logins = append(f.logins, r)
	return nil
}

func (f *fakeSpawnAudit) RecordSessionEndNotHome(r SessionEndRecord) error {
	f.mu.Lock()
	hook := f.onEnd
	f.mu.Unlock()
	if hook != nil {
		hook(r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.endErr != nil {
		return f.endErr
	}
	f.ends = append(f.ends, r)
	return nil
}

func (f *fakeSpawnAudit) RecordResume(r ResumeRecord) error {
	f.mu.Lock()
	hook := f.onResume
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resErr != nil {
		return f.resErr
	}
	f.resumes = append(f.resumes, r)
	return nil
}

func (f *fakeSpawnAudit) RecordLoginAside(r LoginAsideRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asideErr != nil {
		return f.asideErr
	}
	f.asides = append(f.asides, r)
	return nil
}

func (f *fakeSpawnAudit) resumeRecords() []ResumeRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.resumes)
}

func (f *fakeSpawnAudit) ackRecords() []HostAckRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.acks)
}

func (f *fakeSpawnAudit) loginRecords() []HostLoginRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.logins)
}

func (f *fakeSpawnAudit) endRecords() []SessionEndRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ends)
}

func (f *fakeSpawnAudit) RecordHostOwnLogin(r HostOwnLoginRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.recs = append(f.recs, r)
	return nil
}

func (f *fakeSpawnAudit) RecordSpawnEnv(r SpawnEnvRecord) error {
	f.mu.Lock()
	hook := f.onEnv
	f.mu.Unlock()
	if hook != nil {
		hook(r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.envErr != nil {
		return f.envErr
	}
	f.envRecs = append(f.envRecs, r)
	return nil
}

func (f *fakeSpawnAudit) records() []HostOwnLoginRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recs)
}

func (f *fakeSpawnAudit) envRecords() []SpawnEnvRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.envRecs)
}

// ownLoginAudits is the fake audit ownLoginHarness installed, by manager.
var ownLoginAudits sync.Map

func auditOf(h *dropsHarness) *fakeSpawnAudit {
	v, _ := ownLoginAudits.Load(h.m)
	return v.(*fakeSpawnAudit)
}

// ownLoginHarness is the harness the host_own_login tests run on: it is
// newDropsHarness with a fake spawn audit installed.
func ownLoginHarness(t *testing.T, l launcher.Builder) *dropsHarness {
	t.Helper()
	h := newDropsHarness(t, l)
	fa := &fakeSpawnAudit{}
	h.m.SetSpawnAudit(fa)
	ownLoginAudits.Store(h.m, fa)
	t.Cleanup(func() { ownLoginAudits.Delete(h.m) })
	return h
}

func ownSpec(t *testing.T, kinds ...string) launcher.SpawnSpec {
	spec := hostAckSpec(t)
	spec.HostOwnLogin = kinds
	return spec
}

func TestHostOwnLoginGitHubDropsOnlyGitHub(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.GitHub != nil || s.PATs != nil || s.AWS == nil || len(s.Tokens) == 0 || !s.HostBroker {
		t.Fatalf("session: github=%v pats=%v aws=%v tokens=%d host_broker=%v", s.GitHub, s.PATs, s.AWS, len(s.Tokens), s.HostBroker)
	}
	calls, _, _ := h.hooks.hostState()
	if len(calls) != 1 || calls[0].bs.GitHub != nil || calls[0].bs.AWS == nil || len(calls[0].bs.PATs) != 0 {
		t.Fatalf("HostFor calls = %+v, want one without GitHub and with AWS", calls)
	}
	env := envOfHostProcessKV(t, s)
	for _, gone := range []string{"GH_CONFIG_DIR", "GIT_CONFIG_COUNT", "AGENTBOX_GH_OWNERS"} {
		if v, ok := env[gone]; ok {
			t.Fatalf("%s=%q reached a session whose GitHub is on the machine login", gone, v)
		}
	}
	if dir := h.hooks.hostDirFor(s.ID); !strings.HasPrefix(env["AWS_CONFIG_FILE"], dir) {
		t.Fatalf("AWS_CONFIG_FILE = %q, want under %s", env["AWS_CONFIG_FILE"], dir)
	}
}

func TestHostOwnLoginAWSDropsOnlyAWS(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginAWS))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.AWS != nil || len(s.AWSConns) != 0 || s.GitHub == nil {
		t.Fatalf("session: aws=%v conns=%d github=%v", s.AWS, len(s.AWSConns), s.GitHub)
	}
	if in := s.Info(); in.AWS != nil || len(in.AWSConnections) != 0 {
		t.Fatalf("Info shows AWS: %+v %+v", in.AWS, in.AWSConnections)
	}
	env := envOfHostProcessKV(t, s)
	if env["GH_CONFIG_DIR"] == "" {
		t.Fatal("GH_CONFIG_DIR missing: GitHub should still go through the broker")
	}
	for _, gone := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		if v, ok := env[gone]; ok {
			t.Fatalf("%s=%q set by CuliBox for a session whose AWS is on the machine login", gone, v)
		}
	}
}

func TestHostOwnLoginAllKindsIsAPlainHostRun(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	l.noTokens = true
	h := ownLoginHarness(t, l)
	h.m.SetBroker(nil)
	s, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub, launcher.OwnLoginAWS))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.HostBroker || s.Bindings().Any() {
		t.Fatalf("not a plain host run: host_broker=%v bindings=%+v", s.HostBroker, s.Bindings())
	}
	if calls, _, _ := h.hooks.hostState(); len(calls) != 0 {
		t.Fatalf("HostFor called for a plain host run: %+v", calls)
	}
	if recs := auditOf(h).records(); len(recs) != 1 || !slices.Equal(recs[0].Kinds, []string{launcher.OwnLoginGitHub, launcher.OwnLoginAWS}) {
		t.Fatalf("audit rows = %+v, want one for github and aws", recs)
	}
}

func TestHostOwnLoginUnboundKindRefused(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	l.noAWS = true
	h := ownLoginHarness(t, l)
	_, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginAWS))
	want := `profile "p": host_own_login names aws, which this profile does not bind`
	if err == nil || !errors.Is(err, box.ErrUnboxableWorkspace) || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after a refused spawn", n)
	}
}

func TestHostOwnLoginUnknownKindRefusedInSpawn(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	_, err := h.m.Spawn(ownSpec(t, "gitlab"))
	if err == nil || !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), `"gitlab"`) {
		t.Fatalf("err = %v, want a refusal naming gitlab", err)
	}
	h.untouched(t)
}

func TestBoxSpawnIgnoresHostOwnLogin(t *testing.T) {
	l := boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox)
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), HostDropsAck: true,
		HostOwnLogin: []string{launcher.OwnLoginGitHub, launcher.OwnLoginAWS}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.Runtime != config.RuntimeBox || s.GitHub == nil || (s.AWS == nil && len(s.AWSConns) == 0) {
		t.Fatalf("a box spawn lost a binding: runtime=%s github=%v aws=%v", s.Runtime, s.GitHub, s.AWS)
	}
}

func TestHostOwnLoginAWSKeepsTheUsersAWSEnv(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv, "AWS_PROFILE=mine", "AWS_ACCESS_KEY_ID=AKIAEXAMPLEONLY")
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginAWS))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	env := envOfHostProcessKV(t, s)
	if env["AWS_PROFILE"] != "mine" || env["AWS_ACCESS_KEY_ID"] != "AKIAEXAMPLEONLY" {
		t.Fatalf("the user's AWS env was stripped: AWS_PROFILE=%q AWS_ACCESS_KEY_ID=%q", env["AWS_PROFILE"], env["AWS_ACCESS_KEY_ID"])
	}
	if v, ok := env["AWS_CONFIG_FILE"]; ok {
		t.Fatalf("AWS_CONFIG_FILE=%q set by CuliBox for a session whose AWS is on the machine login", v)
	}
}

func TestHostOwnLoginGitHubKeepsTheUsersGitHubEnvAndTokens(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv, "GH_TOKEN=user-own", "GH_CONFIG_DIR=/home/u/.config/gh")
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	env := envOfHostProcessKV(t, s)
	if env["GH_TOKEN"] != "user-own" || env["GH_CONFIG_DIR"] != "/home/u/.config/gh" {
		t.Fatalf("the user's GitHub env was stripped: GH_TOKEN=%q GH_CONFIG_DIR=%q", env["GH_TOKEN"], env["GH_CONFIG_DIR"])
	}
	if v, ok := env["GIT_CONFIG_COUNT"]; ok {
		t.Fatalf("GIT_CONFIG_COUNT=%q set for a session whose GitHub is on the machine login", v)
	}
	dir := h.hooks.hostDirFor(s.ID)
	if env["AGENTBOX_BROKER"] == "" || !strings.HasPrefix(env["PATH"], dir+"/bin") {
		t.Fatalf("the token binding was not delivered: AGENTBOX_BROKER=%q PATH=%q", env["AGENTBOX_BROKER"], env["PATH"])
	}
	// That no bin/gh shim is written is pinned by TestHostForFilesPerKind
	// (internal/broker/hostfiles_test.go): the fake HostFor here writes no files.
}

func TestHostOwnLoginOnSessionInfoAndSidecar(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	spec := ownSpec(t, launcher.OwnLoginGitHub)
	spec.Actor = "bearer"
	s, err := h.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	want := []string{launcher.OwnLoginGitHub}
	if !slices.Equal(s.HostOwnLogin, want) || !slices.Equal(s.Info().HostOwnLogin, want) {
		t.Fatalf("HostOwnLogin = %q / %q", s.HostOwnLogin, s.Info().HostOwnLogin)
	}
	e := sidecarEntry(t, h.path, s.ID)
	if !slices.Equal(e.HostOwnLogin, want) || e.HostOwnActor != "bearer" {
		t.Fatalf("sidecar = %q by %q", e.HostOwnLogin, e.HostOwnActor)
	}

	plain, err := h.m.Spawn(hostAckSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(plain.ID) })
	if plain.Info().HostOwnLogin != nil {
		t.Fatalf("HostOwnLogin = %q on a spawn without the field", plain.Info().HostOwnLogin)
	}
	raw, err := json.Marshal(plain.Info())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "host_own_login") {
		t.Fatalf("Info JSON carries host_own_login: %s", raw)
	}
	if e := sidecarEntry(t, h.path, plain.ID); e.HostOwnLogin != nil || e.HostOwnActor != "" {
		t.Fatalf("sidecar = %q by %q for a spawn without the field", e.HostOwnLogin, e.HostOwnActor)
	}
}

func TestSidecarRestoresHostOwnLogin(t *testing.T) {
	l, _ := hostBoundLauncher(t, []string{"sh", "-c", "sleep 30"})
	h := ownLoginHarness(t, l)
	fb := newFakeBackend()
	h.m.backend = fb
	spec := ownSpec(t, launcher.OwnLoginGitHub)
	spec.Actor = "bearer"
	s, err := h.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	fb.seedLive(s.ID)
	m2 := NewManager(l, fb, 1<<16, time.Minute)
	if err := m2.SetSidecarPath(h.path); err != nil {
		t.Fatal(err)
	}
	m2.SetBoxes(&fakeBoxes{})
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	r, ok := m2.Get(s.ID)
	if !ok {
		t.Fatal("session not restored")
	}
	want := []string{launcher.OwnLoginGitHub}
	if !slices.Equal(r.HostOwnLogin, want) || !slices.Equal(r.Info().HostOwnLogin, want) || r.hostOwnActor != "bearer" {
		t.Fatalf("restored HostOwnLogin = %q by %q", r.Info().HostOwnLogin, r.hostOwnActor)
	}
}

func TestSidecarWithoutHostOwnLoginReadsNone(t *testing.T) {
	var md sessionMeta
	if err := json.Unmarshal([]byte(`{"agent":"p","runtime":"host"}`), &md); err != nil {
		t.Fatal(err)
	}
	if md.HostOwnLogin != nil || md.HostOwnActor != "" {
		t.Fatalf("an old record reads %q by %q", md.HostOwnLogin, md.HostOwnActor)
	}
}

func TestRestartKeepsHostOwnLogin(t *testing.T) {
	l, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	h := ownLoginHarness(t, l)
	spec := ownSpec(t, launcher.OwnLoginGitHub)
	spec.Actor = "bearer"
	old := exitedSession(t, h.m, spec)
	ns, err := h.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
	if !slices.Equal(ns.HostOwnLogin, []string{launcher.OwnLoginGitHub}) || ns.GitHub != nil || ns.hostOwnActor != "bearer" {
		t.Fatalf("restarted: own=%q github=%v actor=%q", ns.HostOwnLogin, ns.GitHub, ns.hostOwnActor)
	}
	calls, _, _ := h.hooks.hostState()
	if len(calls) != 2 || calls[1].bs.GitHub != nil || calls[1].bs.AWS == nil {
		t.Fatalf("HostFor calls = %+v, want a second one without GitHub and with AWS", calls)
	}
}

func TestRestartDropsAKindTheProfileNoLongerBinds(t *testing.T) {
	var off atomic.Bool
	l, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	l.ghOff = &off
	h := ownLoginHarness(t, l)
	old := exitedSession(t, h.m, ownSpec(t, launcher.OwnLoginGitHub))
	off.Store(true)
	ns, err := h.m.Restart(old.ID, "")
	if err != nil {
		t.Fatalf("a restart after the profile lost GitHub: %v", err)
	}
	t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
	if ns.HostOwnLogin != nil || ns.GitHub != nil {
		t.Fatalf("restarted: own=%q github=%v", ns.HostOwnLogin, ns.GitHub)
	}

	// The reverse: GitHub gained since the spawn goes through the broker.
	off.Store(true)
	l2, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	l2.ghOff = &off
	h2 := ownLoginHarness(t, l2)
	old2 := exitedSession(t, h2.m, ownSpec(t, launcher.OwnLoginAWS))
	if old2.GitHub != nil {
		t.Fatalf("GitHub bound while off: %v", old2.GitHub)
	}
	off.Store(false)
	ns2, err := h2.m.Restart(old2.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h2.m.Kill(ns2.ID) })
	if ns2.GitHub == nil || !slices.Equal(ns2.HostOwnLogin, []string{launcher.OwnLoginAWS}) {
		t.Fatalf("restarted: own=%q github=%v", ns2.HostOwnLogin, ns2.GitHub)
	}
}

func TestBoxSessionRecordsNoHostOwnLogin(t *testing.T) {
	l := boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox)
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), Actor: "bearer",
		HostOwnLogin: []string{launcher.OwnLoginGitHub}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.HostOwnLogin != nil || s.Info().HostOwnLogin != nil {
		t.Fatalf("HostOwnLogin = %q on a box session", s.Info().HostOwnLogin)
	}
	if e := sidecarEntry(t, h.path, s.ID); e.HostOwnLogin != nil || e.HostOwnActor != "" {
		t.Fatalf("sidecar = %q by %q for a box session", e.HostOwnLogin, e.HostOwnActor)
	}
}

func TestHostOwnLoginAuditedBeforeStart(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	spec := ownSpec(t, launcher.OwnLoginGitHub, launcher.OwnLoginAWS)
	s, err := h.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	want := HostOwnLoginRecord{SessionID: s.ID, Profile: spec.Agent, Cwd: spec.Cwd, Actor: "web",
		Kinds: []string{launcher.OwnLoginGitHub, launcher.OwnLoginAWS}}
	recs := auditOf(h).records()
	if len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
		t.Fatalf("audit rows = %+v, want [%+v]", recs, want)
	}
}

func TestHostOwnLoginAuditFailureRefusesSpawn(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	auditOf(h).err = errors.New("disk full")
	_, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub))
	if !errors.Is(err, ErrSpawnAudit) {
		t.Fatalf("err = %v, want ErrSpawnAudit", err)
	}
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after a refused spawn", n)
	}
	calls, rels, _ := h.hooks.hostState()
	if len(calls) != 1 || len(rels) != 1 || rels[0].id != calls[0].id || !rels[0].remove {
		t.Fatalf("host socket calls=%+v releases=%+v, want it released with remove", calls, rels)
	}
}

func TestHostOwnLoginWithoutAuditorIsRefused(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := newDropsHarness(t, l)
	h.m.SetSpawnAudit(nil) // the harness installs one; the host_bindings_ack row refuses first (it wraps ErrSpawnAudit)
	_, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub))
	if !errors.Is(err, ErrSpawnAudit) {
		t.Fatalf("err = %v, want ErrSpawnAudit", err)
	}
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after a refused spawn", n)
	}
}

func TestNoHostOwnLoginRowWithoutAChoice(t *testing.T) {
	// A plain bound Host spawn.
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(ownSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	// A Host spawn refused (the profile does not bind aws).
	l2, _ := hostBoundLauncher(t, envDumpArgv)
	l2.noAWS = true
	h2 := ownLoginHarness(t, l2)
	if _, err := h2.m.Spawn(ownSpec(t, launcher.OwnLoginAWS)); err == nil {
		t.Fatal("want a refusal")
	}
	// A Box spawn carrying the field.
	lb := boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox)
	hb := ownLoginHarness(t, lb)
	bs, err := hb.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), HostDropsAck: true,
		HostOwnLogin: []string{launcher.OwnLoginGitHub}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hb.m.Kill(bs.ID) })
	for name, hh := range map[string]*dropsHarness{"plain": h, "refused": h2, "box": hb} {
		if recs := auditOf(hh).records(); len(recs) != 0 {
			t.Errorf("%s: %d audit rows, want none", name, len(recs))
		}
	}
}

func TestRestartAuditsTheChoiceAgain(t *testing.T) {
	l, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	h := ownLoginHarness(t, l)
	spec := ownSpec(t, launcher.OwnLoginGitHub)
	spec.Actor = "bearer"
	old := exitedSession(t, h.m, spec)
	ns, err := h.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
	recs := auditOf(h).records()
	if len(recs) != 2 || recs[0].Actor != "bearer" || recs[1].Actor != "bearer" || recs[1].SessionID != ns.ID {
		t.Fatalf("audit rows = %+v, want two by bearer, the second for %s", recs, ns.ID)
	}
}

func TestHostOwnLoginNodeMissingNamesOnlyTheKindsLeft(t *testing.T) {
	l := dropsLauncher{tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}, bound: true,
		guardrail: threeGuard, path: sessionTools(t, false, false)}
	h := ownLoginHarness(t, l)
	s, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if len(s.HostDropped) == 0 || s.HostDropped[0] != hostNodeMissingItem([]string{"AWS binding", "token binding"}) {
		t.Fatalf("HostDropped = %q", s.HostDropped)
	}
}

func TestHostOwnLoginGuidanceInTheSpawnFlags(t *testing.T) {
	h := newHostFlagHarness(t, true, nil)
	h.m.SetSpawnAudit(&fakeSpawnAudit{})
	_, args := spawnHostFlagsSpec(t, h, ownSpec(t, launcher.OwnLoginAWS))
	if got := argAfter(args, "--append-system-prompt"); !strings.Contains(got, "for AWS, use this machine's own login") {
		t.Fatalf("note = %q", got)
	}
}

// A box session's record that was hand-edited to carry host_own_login is restored without it, and a Restart of it keeps
// every binding on the broker and writes no host_own_login audit row (a containment pin: only Host may take a login).
func TestTamperedBoxRecordKeepsEveryBindingAndWritesNoRow(t *testing.T) {
	l := boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox)
	h := ownLoginHarness(t, l)
	fb := newFakeBackend()
	h.m.backend = fb
	s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), Actor: "web"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.Runtime != config.RuntimeBox || s.GitHub == nil {
		t.Fatalf("fixture: runtime=%s github=%v", s.Runtime, s.GitHub)
	}
	sc, err := openSidecar(h.path)
	if err != nil {
		t.Fatal(err)
	}
	md := sc.all()[s.ID]
	md.HostOwnLogin = []string{launcher.OwnLoginGitHub, launcher.OwnLoginAWS}
	md.HostOwnActor = "web"
	sc.put(s.ID, md)

	fb.seedLive(s.ID)
	m2 := NewManager(l, fb, 1<<16, time.Minute)
	if err := m2.SetSidecarPath(h.path); err != nil {
		t.Fatal(err)
	}
	m2.SetBoxes(h.boxes)
	m2.SetBroker(h.hooks)
	m2.SetEgress(h.eg)
	m2.SetEgressAll(true)
	m2.SetContextCheck(func(string) (*box.FileID, error) { return nil, nil })
	fa := &fakeSpawnAudit{}
	m2.SetSpawnAudit(fa)
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	r, ok := m2.Get(s.ID)
	if !ok {
		t.Fatal("session not restored")
	}
	t.Cleanup(func() { _ = m2.Kill(r.ID) })
	if r.HostOwnLogin != nil || r.Info().HostOwnLogin != nil || r.hostOwnActor != "" {
		t.Fatalf("a box record restored own=%q actor=%q", r.Info().HostOwnLogin, r.hostOwnActor)
	}
	r.mu.Lock()
	r.status = statusExited
	r.mu.Unlock()
	ns, err := m2.Restart(r.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m2.Kill(ns.ID) })
	if ns.Runtime != config.RuntimeBox || ns.HostOwnLogin != nil || ns.GitHub == nil || (ns.AWS == nil && len(ns.AWSConns) == 0) {
		t.Fatalf("restarted: runtime=%s own=%q github=%v aws=%v conns=%v", ns.Runtime, ns.HostOwnLogin, ns.GitHub, ns.AWS, ns.AWSConns)
	}
	if recs := fa.records(); len(recs) != 0 {
		t.Fatalf("audit rows = %+v, want none", recs)
	}
}

// D8 (#414): a Host spawn with no host_own_login field (HostOwnLoginDefault)
// takes the server default from this machine's logins.

// defaultSpec is hostAckSpec as the API builds it from a body without the field.
func defaultSpec(t *testing.T) launcher.SpawnSpec {
	spec := hostAckSpec(t)
	spec.HostOwnLoginDefault = true
	return spec
}

// machineLogins is a SetOwnLogins source the test can switch mid-way.
type machineLogins struct {
	mu    sync.Mutex
	kinds []string
}

func (f *machineLogins) set(kinds ...string) {
	f.mu.Lock()
	f.kinds = kinds
	f.mu.Unlock()
}

func (f *machineLogins) get() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.kinds)
}

// buildRecorder records every spec Build sees: a Restart's Spawn is internal,
// so this is how a test reads what the restart asked for.
type buildRecorder struct {
	dropsLauncher
	mu    *sync.Mutex
	specs *[]launcher.SpawnSpec
}

func (l buildRecorder) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	l.mu.Lock()
	*l.specs = append(*l.specs, spec)
	l.mu.Unlock()
	return l.dropsLauncher.Build(spec)
}

func (l buildRecorder) lastSpec(t *testing.T) launcher.SpawnSpec {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(*l.specs) == 0 {
		t.Fatal("Build never ran")
	}
	return (*l.specs)[len(*l.specs)-1]
}

// recordSpecs swaps the harness's launcher for one that records the specs.
func recordSpecs(h *dropsHarness, l dropsLauncher) buildRecorder {
	sl := buildRecorder{dropsLauncher: l, mu: &sync.Mutex{}, specs: &[]launcher.SpawnSpec{}}
	h.m.launcher = sl
	return sl
}

func TestHostOwnLoginDefaultGitHubWhenTheMachineHasIt(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv, "GH_TOKEN=user-own", "GH_CONFIG_DIR=/home/u/.config/gh")
	h := ownLoginHarness(t, l)
	h.m.SetOwnLogins(func() []string { return []string{launcher.OwnLoginGitHub, launcher.OwnLoginAWS} })
	spec := defaultSpec(t)
	s, err := h.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	want := []string{launcher.OwnLoginGitHub}
	if !slices.Equal(s.Info().HostOwnLogin, want) || s.GitHub != nil || s.PATs != nil || s.AWS == nil {
		t.Fatalf("session: own=%q github=%v pats=%v aws=%v, want GitHub on the machine login and AWS on its binding",
			s.Info().HostOwnLogin, s.GitHub, s.PATs, s.AWS)
	}
	recs := auditOf(h).records()
	wantRec := HostOwnLoginRecord{SessionID: s.ID, Profile: spec.Agent, Cwd: spec.Cwd, Actor: "web", Kinds: want}
	if len(recs) != 1 || !reflect.DeepEqual(recs[0], wantRec) {
		t.Fatalf("audit rows = %+v, want [%+v]", recs, wantRec)
	}
	env := envOfHostProcessKV(t, s)
	if env["GH_TOKEN"] != "user-own" || env["GH_CONFIG_DIR"] != "/home/u/.config/gh" {
		t.Fatalf("the user's GitHub env was stripped: GH_TOKEN=%q GH_CONFIG_DIR=%q", env["GH_TOKEN"], env["GH_CONFIG_DIR"])
	}
	if v, ok := env["GIT_CONFIG_COUNT"]; ok {
		t.Fatalf("GIT_CONFIG_COUNT=%q set for a session whose GitHub is on the machine login", v)
	}
	if dir := h.hooks.hostDirFor(s.ID); !strings.HasPrefix(env["AWS_CONFIG_FILE"], dir) {
		t.Fatalf("AWS_CONFIG_FILE = %q, want under %s: AWS is never defaulted to the machine login", env["AWS_CONFIG_FILE"], dir)
	}
}

func TestHostOwnLoginDefaultNoneWithoutMachineLogin(t *testing.T) {
	for name, src := range map[string]func() []string{
		"no machine login": func() []string { return []string{} },
		"aws only":         func() []string { return []string{launcher.OwnLoginAWS} },
		"no source set":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			l, _ := hostBoundLauncher(t, []string{"sh", "-c", "sleep 30"})
			h := ownLoginHarness(t, l)
			if src != nil {
				h.m.SetOwnLogins(src)
			}
			s, err := h.m.Spawn(defaultSpec(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.m.Kill(s.ID) })
			if s.Info().HostOwnLogin != nil || s.GitHub == nil || s.AWS == nil {
				t.Fatalf("session: own=%q github=%v aws=%v, want every binding kept", s.Info().HostOwnLogin, s.GitHub, s.AWS)
			}
			if recs := auditOf(h).records(); len(recs) != 0 {
				t.Fatalf("audit rows = %+v, want none", recs)
			}
			if e := sidecarEntry(t, h.path, s.ID); e.HostOwnLogin != nil || e.HostOwnLoginDefaulted {
				t.Fatalf("sidecar = %q defaulted=%v", e.HostOwnLogin, e.HostOwnLoginDefaulted)
			}
		})
	}
}

func TestHostOwnLoginDefaultIgnoredOnBox(t *testing.T) {
	l := boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox)
	h := ownLoginHarness(t, l)
	h.m.SetOwnLogins(func() []string { return []string{launcher.OwnLoginGitHub, launcher.OwnLoginAWS} })
	s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), HostDropsAck: true, HostOwnLoginDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.Runtime != config.RuntimeBox || s.Info().HostOwnLogin != nil || s.GitHub == nil || s.AWS == nil {
		t.Fatalf("box session: runtime=%s own=%q github=%v aws=%v", s.Runtime, s.Info().HostOwnLogin, s.GitHub, s.AWS)
	}
	if recs := auditOf(h).records(); len(recs) != 0 {
		t.Fatalf("audit rows = %+v, want none", recs)
	}
	if e := sidecarEntry(t, h.path, s.ID); e.HostOwnLogin != nil || e.HostOwnLoginDefaulted {
		t.Fatalf("sidecar = %q defaulted=%v for a box session", e.HostOwnLogin, e.HostOwnLoginDefaulted)
	}
}

// A defaulted kind is only ever a bound kind: a profile without GitHub gets
// nothing from the machine, and the spawn is not refused.
func TestHostOwnLoginDefaultUnboundGitHubIsNone(t *testing.T) {
	var off atomic.Bool
	off.Store(true)
	l, _ := hostBoundLauncher(t, []string{"sh", "-c", "sleep 30"})
	l.ghOff = &off
	h := ownLoginHarness(t, l)
	h.m.SetOwnLogins(func() []string { return []string{launcher.OwnLoginGitHub, launcher.OwnLoginAWS} })
	s, err := h.m.Spawn(defaultSpec(t))
	if err != nil {
		t.Fatalf("a defaulted start of an AWS-only profile: %v", err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if s.Info().HostOwnLogin != nil || s.AWS == nil || s.GitHub != nil {
		t.Fatalf("session: own=%q aws=%v github=%v, want AWS on its binding and nothing from the machine", s.Info().HostOwnLogin, s.AWS, s.GitHub)
	}
	if recs := auditOf(h).records(); len(recs) != 0 {
		t.Fatalf("audit rows = %+v, want none", recs)
	}
}

func TestHostOwnLoginDefaultAuditFailureRefuses(t *testing.T) {
	l, _ := hostBoundLauncher(t, envDumpArgv)
	h := ownLoginHarness(t, l)
	h.m.SetOwnLogins(func() []string { return []string{launcher.OwnLoginGitHub} })
	auditOf(h).err = errors.New("disk full")
	_, err := h.m.Spawn(defaultSpec(t))
	if !errors.Is(err, ErrSpawnAudit) {
		t.Fatalf("err = %v, want ErrSpawnAudit", err)
	}
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after a refused spawn", n)
	}
	calls, rels, _ := h.hooks.hostState()
	if len(calls) != 1 || len(rels) != 1 || rels[0].id != calls[0].id || !rels[0].remove {
		t.Fatalf("host socket calls=%+v releases=%+v, want it released with remove", calls, rels)
	}

	// No auditor at all: refused the same way.
	l2, _ := hostBoundLauncher(t, envDumpArgv)
	h2 := newDropsHarness(t, l2)
	h2.m.SetSpawnAudit(nil)
	h2.m.SetOwnLogins(func() []string { return []string{launcher.OwnLoginGitHub} })
	if _, err := h2.m.Spawn(defaultSpec(t)); !errors.Is(err, ErrSpawnAudit) {
		t.Fatalf("without an auditor: err = %v, want ErrSpawnAudit", err)
	}
	if n := len(h2.m.List()); n != 0 {
		t.Fatalf("%d sessions after a refused spawn", n)
	}
}

func TestHostOwnLoginDefaultedRecordedInSidecar(t *testing.T) {
	l, _ := hostBoundLauncher(t, []string{"sh", "-c", "sleep 30"})
	h := ownLoginHarness(t, l)
	fb := newFakeBackend()
	h.m.backend = fb
	h.m.SetOwnLogins(func() []string { return []string{launcher.OwnLoginGitHub} })
	s, err := h.m.Spawn(defaultSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	// An explicit pick of the same kind is recorded as not defaulted.
	picked, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(picked.ID) })

	raw, err := os.ReadFile(h.path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("sidecar %s: %v", raw, err)
	}
	if v, ok := file[s.ID]["host_own_login_defaulted"]; !ok || v != true {
		t.Fatalf("sidecar of the defaulted session: host_own_login_defaulted = %v (present %v), want true", v, ok)
	}
	if v, ok := file[picked.ID]["host_own_login_defaulted"]; ok {
		t.Fatalf("sidecar of the picked session carries host_own_login_defaulted = %v", v)
	}

	fb.seedLive(s.ID)
	fb.seedLive(picked.ID)
	m2 := NewManager(l, fb, 1<<16, time.Minute)
	if err := m2.SetSidecarPath(h.path); err != nil {
		t.Fatal(err)
	}
	m2.SetBoxes(&fakeBoxes{})
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	r, ok := m2.Get(s.ID)
	if !ok {
		t.Fatal("session not restored")
	}
	if !r.hostOwnDefaulted || !slices.Equal(r.HostOwnLogin, []string{launcher.OwnLoginGitHub}) {
		t.Fatalf("restored own=%q defaulted=%v, want github and true", r.HostOwnLogin, r.hostOwnDefaulted)
	}
	rp, ok := m2.Get(picked.ID)
	if !ok {
		t.Fatal("picked session not restored")
	}
	if rp.hostOwnDefaulted {
		t.Fatal("the picked session restored as defaulted")
	}
}

func TestRestartNeverFlipsADefaultedChoice(t *testing.T) {
	// Defaulted to GitHub, then the machine loses its login: the restart keeps GitHub.
	l, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	h := ownLoginHarness(t, l)
	sl := recordSpecs(h, l)
	machine := &machineLogins{}
	machine.set(launcher.OwnLoginGitHub)
	h.m.SetOwnLogins(machine.get)
	old := exitedSession(t, h.m, defaultSpec(t))
	if !slices.Equal(old.HostOwnLogin, []string{launcher.OwnLoginGitHub}) {
		t.Fatalf("fixture: own=%q, want the default github", old.HostOwnLogin)
	}
	machine.set()
	ns, err := h.m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
	if got := sl.lastSpec(t); got.HostOwnLoginDefault || !slices.Equal(got.HostOwnLogin, []string{launcher.OwnLoginGitHub}) {
		t.Fatalf("restart spec: default=%v own=%q, want false and github", got.HostOwnLoginDefault, got.HostOwnLogin)
	}
	if !slices.Equal(ns.HostOwnLogin, []string{launcher.OwnLoginGitHub}) || ns.GitHub != nil {
		t.Fatalf("restarted: own=%q github=%v, want GitHub still on the machine login", ns.HostOwnLogin, ns.GitHub)
	}

	// Defaulted to none, then the machine gains a GitHub login: the restart keeps the binding.
	l2, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	h2 := ownLoginHarness(t, l2)
	sl2 := recordSpecs(h2, l2)
	machine2 := &machineLogins{}
	machine2.set()
	h2.m.SetOwnLogins(machine2.get)
	old2 := exitedSession(t, h2.m, defaultSpec(t))
	if old2.HostOwnLogin != nil {
		t.Fatalf("fixture: own=%q, want none", old2.HostOwnLogin)
	}
	machine2.set(launcher.OwnLoginGitHub)
	ns2, err := h2.m.Restart(old2.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h2.m.Kill(ns2.ID) })
	if got := sl2.lastSpec(t); got.HostOwnLoginDefault || got.HostOwnLogin != nil {
		t.Fatalf("restart spec: default=%v own=%q, want false and none", got.HostOwnLoginDefault, got.HostOwnLogin)
	}
	if ns2.HostOwnLogin != nil || ns2.GitHub == nil {
		t.Fatalf("restarted: own=%q github=%v, want GitHub still on its binding", ns2.HostOwnLogin, ns2.GitHub)
	}
	if recs := auditOf(h2).records(); len(recs) != 0 {
		t.Fatalf("audit rows = %+v, want none", recs)
	}
}

func TestDefaultOwnLogin(t *testing.T) {
	gh, aws := launcher.OwnLoginGitHub, launcher.OwnLoginAWS
	for _, c := range []struct {
		bound, machine, want []string
	}{
		{[]string{gh, aws}, []string{gh, aws}, []string{gh}},
		{[]string{gh}, []string{gh}, []string{gh}},
		{[]string{gh, aws}, []string{aws}, nil},
		{[]string{aws}, []string{gh, aws}, nil},
		{nil, []string{gh}, nil},
		{[]string{gh}, nil, nil},
	} {
		if got := defaultOwnLogin(c.bound, c.machine); !slices.Equal(got, c.want) {
			t.Errorf("defaultOwnLogin(%q, %q) = %q, want %q", c.bound, c.machine, got, c.want)
		}
	}
}

// D6 (#414): every start that passes the profile's env, its secrets or an
// account token writes one spawn_env row, names only, on both tiers.

// envLauncher is an unbound profile whose Build names its own env and secrets
// the way the real launcher does (BuildNamed: env keys sorted, secrets in
// profile order, the account token when acct has one and is not the default)
// and runs under acct. Its Build env carries the values, so a test can tell
// that none of them reach the audit record.
type envLauncher struct {
	tieredLauncher
	env, secrets []string
	acct         account.Resolved
}

func (l envLauncher) AccountFor(launcher.SpawnSpec) (account.Resolved, error) { return l.acct, nil }

func (l envLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	argv, env, _, err := l.BuildNamed(spec)
	return argv, env, err
}

func (l envLauncher) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	argv, env, err := l.tieredLauncher.Build(spec)
	names := launcher.SpawnEnvNames{Env: slices.Clone(l.env), Secrets: slices.Clone(l.secrets), AccountToken: l.acct.TokenSecret != "" && !l.acct.IsDefault}
	return argv, append(slices.Clone(env), "B=1", "A=2", "C=sv-c", "D=sv-d"), names, err
}

var _ launcher.NamedBuilder = envLauncher{}
var _ launcher.NamedBuilder = (*launcher.AgentLauncher)(nil)

// tokenAccount is a named account whose token reaches the session.
func tokenAccount() account.Resolved {
	return account.Resolved{
		Account:   account.Account{Name: "work", Provider: account.ProviderClaude, TokenSecret: "WORK_TOKEN"},
		ConfigDir: "/d/work/claude",
	}
}

type spawnEnvHarness struct {
	m     *Manager
	audit *fakeSpawnAudit
	fb    *fakeBackend
	boxes *fakeBoxes
}

// newSpawnEnvHarness runs l on a fake backend (so the test sees when the
// process is created) and a fake box layer, with a fake spawn audit; noAudit
// leaves the auditor unset.
func newSpawnEnvHarness(t *testing.T, l envLauncher, noAudit bool) *spawnEnvHarness {
	t.Helper()
	h := &spawnEnvHarness{audit: &fakeSpawnAudit{}, fb: newFakeBackend(), boxes: &fakeBoxes{}}
	h.m = NewManager(l, h.fb, 1<<16, time.Minute)
	if err := h.m.SetSidecarPath(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
		t.Fatal(err)
	}
	h.m.SetBoxes(h.boxes)
	if !noAudit {
		h.m.SetSpawnAudit(h.audit)
	}
	return h
}

func (h *spawnEnvHarness) created() int {
	h.fb.mu.Lock()
	defer h.fb.mu.Unlock()
	return len(h.fb.created)
}

var sleepArgv = []string{"sh", "-c", "sleep 30"}

// lockedBuf is a log sink safe for the goroutines that may log meanwhile.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *lockedBuf) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedBuf) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func captureLog(t *testing.T) *lockedBuf {
	t.Helper()
	w := &lockedBuf{}
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(w)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return w
}

func TestSpawnEnvRowBothTiers(t *testing.T) {
	for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
		l := envLauncher{tieredLauncher: tieredLauncher{argv: sleepArgv, runtime: tier},
			env: []string{"A", "B"}, secrets: []string{"C", "D"}, acct: tokenAccount()}
		h := newSpawnEnvHarness(t, l, false)
		createdAtRow := -1
		h.audit.onEnv = func(SpawnEnvRecord) { createdAtRow = h.created() }
		s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), Actor: "bearer"})
		if err != nil {
			t.Fatalf("%s: %v", tier, err)
		}
		t.Cleanup(func() { _ = h.m.Kill(s.ID) })
		want := SpawnEnvRecord{SessionID: s.ID, Profile: "p", Tier: tier, Actor: "bearer",
			Env: []string{"A", "B"}, Secrets: []string{"C", "D"}, AccountToken: true}
		recs := h.audit.envRecords()
		if len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
			t.Fatalf("%s: spawn_env rows = %+v, want [%+v]", tier, recs, want)
		}
		if createdAtRow != 0 || h.created() != 1 {
			t.Fatalf("%s: processes created when the row was written = %d (after: %d), want 0 then 1", tier, createdAtRow, h.created())
		}
		if b, _ := json.Marshal(recs[0]); strings.Contains(string(b), "=") || strings.Contains(string(b), "sv-") {
			t.Fatalf("%s: the record carries a value: %s", tier, b)
		}
		if rows := h.audit.records(); len(rows) != 0 {
			t.Fatalf("%s: host_own_login rows = %+v, want none", tier, rows)
		}
	}
}

// The actor of a start that names none is "web", as on the host_own_login row.
func TestSpawnEnvRowWebActor(t *testing.T) {
	l := envLauncher{tieredLauncher: tieredLauncher{argv: sleepArgv, runtime: config.RuntimeHost}, env: []string{"A"}}
	h := newSpawnEnvHarness(t, l, false)
	s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	want := SpawnEnvRecord{SessionID: s.ID, Profile: "p", Tier: config.RuntimeHost, Actor: "web", Env: []string{"A"}}
	if recs := h.audit.envRecords(); len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
		t.Fatalf("spawn_env rows = %+v, want [%+v]", recs, want)
	}
}

func TestSpawnEnvAuditFailureRefusesWithSecret(t *testing.T) {
	cases := map[string]envLauncher{
		"a secret":         {env: []string{"A"}, secrets: []string{"C"}, acct: account.DefaultResolved("")},
		"an account token": {acct: tokenAccount()},
	}
	for name, l := range cases {
		for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
			for _, noAudit := range []bool{false, true} {
				what := fmt.Sprintf("%s on %s (no auditor: %v)", name, tier, noAudit)
				l.tieredLauncher = tieredLauncher{argv: sleepArgv, runtime: tier}
				h := newSpawnEnvHarness(t, l, noAudit)
				h.audit.envErr = errors.New("disk full")
				logs := captureLog(t)
				s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
				if s != nil {
					t.Cleanup(func() { _ = h.m.Kill(s.ID) })
				}
				if !errors.Is(err, ErrSpawnAudit) {
					t.Fatalf("%s: err = %v, want one that wraps ErrSpawnAudit", what, err)
				}
				// Its own words: not the Host own-login text (R5).
				if err.Error() != ErrSpawnEnvAudit.Error() || err.Error() == ErrSpawnAudit.Error() {
					t.Fatalf("%s: err = %q, want %q", what, err, ErrSpawnEnvAudit)
				}
				if n := len(h.m.List()); n != 0 || h.created() != 0 {
					t.Fatalf("%s: %d sessions, %d processes after a refused spawn", what, n, h.created())
				}
				wantBoxes := 0
				if tier == config.RuntimeBox {
					wantBoxes = 1 // the row comes after Wrap: the box is given back
				}
				if wraps, releases, _ := h.boxes.counts(); wraps != wantBoxes || releases != wantBoxes {
					t.Fatalf("%s: %d boxes wrapped, %d released, want %d each", what, wraps, releases, wantBoxes)
				}
				if !strings.Contains(logs.String(), "spawn_env audit") {
					t.Fatalf("%s: log = %q, want the failure logged", what, logs.String())
				}
			}
		}
	}
}

func TestSpawnEnvAuditFailureLogsWithEnvOnly(t *testing.T) {
	for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
		for _, noAudit := range []bool{false, true} {
			what := fmt.Sprintf("%s (no auditor: %v)", tier, noAudit)
			l := envLauncher{tieredLauncher: tieredLauncher{argv: sleepArgv, runtime: tier},
				env: []string{"A", "B"}, acct: account.DefaultResolved("")}
			h := newSpawnEnvHarness(t, l, noAudit)
			h.audit.envErr = errors.New("disk full")
			logs := captureLog(t)
			s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
			if err != nil {
				t.Fatalf("%s: a start with env names only was refused: %v", what, err)
			}
			t.Cleanup(func() { _ = h.m.Kill(s.ID) })
			if h.created() != 1 {
				t.Fatalf("%s: %d processes, want 1", what, h.created())
			}
			got := logs.String()
			if !strings.Contains(got, "session "+s.ID+": spawn_env audit") {
				t.Fatalf("%s: log = %q, want the failed row logged for %s", what, got, s.ID)
			}
			if strings.Contains(got, "sv-") || strings.Contains(got, "A=2") || strings.Contains(got, "B=1") {
				t.Fatalf("%s: a value reached the log: %q", what, got)
			}
		}
	}
}

func TestNoSpawnEnvRowWithoutEnv(t *testing.T) {
	noToken := tokenAccount()
	noToken.TokenSecret = ""
	for name, acct := range map[string]account.Resolved{"default account": account.DefaultResolved(""), "account without a token": noToken} {
		for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
			l := envLauncher{tieredLauncher: tieredLauncher{argv: sleepArgv, runtime: tier}, acct: acct}
			h := newSpawnEnvHarness(t, l, false)
			s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
			if err != nil {
				t.Fatalf("%s on %s: %v", name, tier, err)
			}
			t.Cleanup(func() { _ = h.m.Kill(s.ID) })
			if recs := h.audit.envRecords(); len(recs) != 0 {
				t.Fatalf("%s on %s: spawn_env rows = %+v, want none", name, tier, recs)
			}
		}
	}
	// The default account's token secret never reaches the session (Build
	// skips it), so it writes no row either.
	def := account.DefaultResolved("")
	def.TokenSecret = "WORK_TOKEN"
	l := envLauncher{tieredLauncher: tieredLauncher{argv: sleepArgv, runtime: config.RuntimeHost}, acct: def}
	h := newSpawnEnvHarness(t, l, false)
	s, err := h.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if recs := h.audit.envRecords(); len(recs) != 0 {
		t.Fatalf("default account: spawn_env rows = %+v, want none", recs)
	}
}

// editingSecrets resolves secrets from vals and runs onResolve after each
// lookup: a profile save that lands while Build is running, after it took its
// snapshot of the profile.
type editingSecrets struct {
	vals      map[string]string
	onResolve func()
}

func (s *editingSecrets) Resolve(name string) (string, bool, error) {
	v, ok := s.vals[name]
	if s.onResolve != nil {
		s.onResolve()
	}
	return v, ok, nil
}

// D6 (#414, final review I2, security review S1): the spawn_env row names what
// Build used, from Build's own snapshot of the profile, never a second read. A
// save between Build and the row (the box is created in between, which can take
// seconds) changes nothing in it, and a secret Build passed still refuses the
// start when its row cannot be written. Real launcher, both tiers: on Box the
// save lands in box creation (Wrap), on Host while Build resolves the secret.
func TestSpawnEnvRowNamesWhatBuildUsed(t *testing.T) {
	for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
		for _, auditFails := range []bool{false, true} {
			what := fmt.Sprintf("%s (audit fails: %v)", tier, auditFails)
			t.Run(what, func(t *testing.T) {
				prof := config.AgentConfig{Name: "p", Bin: "/bin/sh", Args: []string{"-c", "sleep 30"}, Base: config.BaseClean, Runtime: tier,
					Env: map[string]string{"B": "1", "A": "2"}, Secrets: []string{"C"}}
				res := &editingSecrets{vals: map[string]string{"C": "sv-c"}}
				l := launcher.New([]config.AgentConfig{prof}, res, nil)
				saved := prof
				saved.Env, saved.Secrets = nil, nil // the save drops the env and the only secret
				edit := func() { l.SetAgents([]config.AgentConfig{saved}) }
				audit, fb, boxes := &fakeSpawnAudit{}, newFakeBackend(), &fakeBoxes{}
				if tier == config.RuntimeBox {
					boxes.onWrap = edit
				} else {
					res.onResolve = edit
				}
				if auditFails {
					audit.envErr = errors.New("disk full")
				}
				m := NewManager(l, fb, 1<<16, time.Minute)
				if err := m.SetSidecarPath(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
					t.Fatal(err)
				}
				m.SetBoxes(boxes)
				m.SetSpawnAudit(audit)
				_ = captureLog(t)
				s, err := m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), Actor: "bearer"})
				if s != nil {
					t.Cleanup(func() { _ = m.Kill(s.ID) })
				}
				if auditFails {
					if !errors.Is(err, ErrSpawnEnvAudit) {
						t.Fatalf("%s: err = %v, want ErrSpawnEnvAudit: Build passed secret C, so a failed row refuses the start", what, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				want := SpawnEnvRecord{SessionID: s.ID, Profile: "p", Tier: tier, Actor: "bearer", Env: []string{"A", "B"}, Secrets: []string{"C"}}
				if recs := audit.envRecords(); len(recs) != 1 || !reflect.DeepEqual(recs[0], want) {
					t.Fatalf("%s: spawn_env rows = %+v, want [%+v] (what Build used, not the profile as saved later)", what, recs, want)
				}
			})
		}
	}
}
