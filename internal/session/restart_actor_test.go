package session

import (
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/launcher"
)

// namedDrops is dropsLauncher whose Build also names one env var, so every
// start writes a spawn_env row.
type namedDrops struct{ dropsLauncher }

func (l namedDrops) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	argv, env, err := l.dropsLauncher.Build(spec)
	return argv, env, launcher.SpawnEnvNames{Env: []string{"A"}}, err
}

var _ launcher.NamedBuilder = namedDrops{}

func spawnEnvActors(recs []SpawnEnvRecord) []string {
	var out []string
	for _, r := range recs {
		out = append(out, r.Actor)
	}
	return out
}

// #414 rework: a Restart's spawn_env row names whoever asked for the restart,
// while its host_own_login row keeps naming whoever chose the machine login.
func TestRestartSpawnEnvNamesTheCaller(t *testing.T) {
	cases := []struct{ name, chooser, caller, wantEnv string }{
		{"token restarts a browser start", "web", "bearer", "bearer"},
		{"browser restarts a token start", "bearer", "web", "web"},
		{"no caller is the browser", "bearer", "", "web"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dl, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
			h := ownLoginHarness(t, namedDrops{dl})
			spec := ownSpec(t, launcher.OwnLoginGitHub)
			spec.Actor = c.chooser
			old := exitedSession(t, h.m, spec)
			ns, err := h.m.Restart(old.ID, c.caller)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
			if got, want := spawnEnvActors(auditOf(h).envRecords()), []string{c.chooser, c.wantEnv}; !slices.Equal(got, want) {
				t.Fatalf("spawn_env actors = %q, want %q (the start, then the restart's caller)", got, want)
			}
			if recs := auditOf(h).records(); len(recs) != 2 || recs[1].SessionID != ns.ID || recs[1].Actor != c.chooser {
				t.Fatalf("host_own_login rows = %+v, want the restart's row naming the chooser %q", recs, c.chooser)
			}
			// The chooser is still the recorded one: a second restart names it too.
			if ns.hostOwnActor != c.chooser {
				t.Fatalf("recorded chooser = %q, want %q", ns.hostOwnActor, c.chooser)
			}
		})
	}
}

// A session that made no machine-login choice restarts with its caller on the
// spawn_env row and no host_own_login row.
func TestRestartSpawnEnvCallerWithoutOwnLogin(t *testing.T) {
	dl, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	h := ownLoginHarness(t, namedDrops{dl})
	spec := hostAckSpec(t)
	spec.Actor = "web"
	old := exitedSession(t, h.m, spec)
	ns, err := h.m.Restart(old.ID, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
	if got, want := spawnEnvActors(auditOf(h).envRecords()), []string{"web", "bearer"}; !slices.Equal(got, want) {
		t.Fatalf("spawn_env actors = %q, want %q", got, want)
	}
	if recs := auditOf(h).records(); len(recs) != 0 {
		t.Fatalf("host_own_login rows = %+v, want none", recs)
	}
}

// "Reopen all" audits its caller on every restart of the run, a parent's
// stopped shell included.
func TestReopenStoppedSpawnEnvNamesTheCaller(t *testing.T) {
	metas, _ := threeStopped(t)
	l := newReopenLauncher()
	fa := &fakeSpawnAudit{}
	m := reopenManager(t, namedReopen{l}, metas)
	m.SetSpawnAudit(fa)
	if n, err := m.ReopenStopped("bearer"); err != nil || n != 3 {
		t.Fatalf("ReopenStopped = %d, %v, want 3, nil", n, err)
	}
	if st := waitReopenDone(t, m); st.Reopened != 4 {
		t.Fatalf("state = %+v", st)
	}
	got := spawnEnvActors(fa.envRecords())
	if len(got) != 4 {
		t.Fatalf("spawn_env actors = %q, want 4 rows (three sessions and the shell)", got)
	}
	for _, a := range got {
		if a != "bearer" {
			t.Fatalf("spawn_env actors = %q, want all bearer", got)
		}
	}
}

// namedReopen is reopenLauncher naming one env var, so each start audits.
type namedReopen struct{ reopenLauncher }

func (l namedReopen) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	argv, env, err := l.reopenLauncher.Build(spec)
	return argv, env, launcher.SpawnEnvNames{Env: []string{"A"}}, err
}

// A restart whose own-login list was dropped (the profile no longer binds the
// kind) writes no host_own_login row; spawn_env still names the caller.
func TestRestartAfterTheListWasDroppedStillNamesTheCaller(t *testing.T) {
	var off atomic.Bool
	dl, _ := hostBoundLauncher(t, []string{"sh", "-c", "exit 0"})
	dl.ghOff = &off
	h := ownLoginHarness(t, namedDrops{dl})
	spec := ownSpec(t, launcher.OwnLoginGitHub)
	spec.Actor = "web"
	old := exitedSession(t, h.m, spec)
	off.Store(true)
	ns, err := h.m.Restart(old.ID, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(ns.ID) })
	if ns.HostOwnLogin != nil {
		t.Fatalf("restarted own = %q, want none", ns.HostOwnLogin)
	}
	if got, want := spawnEnvActors(auditOf(h).envRecords()), []string{"web", "bearer"}; !slices.Equal(got, want) {
		t.Fatalf("spawn_env actors = %q, want %q", got, want)
	}
	if recs := auditOf(h).records(); len(recs) != 1 {
		t.Fatalf("host_own_login rows = %+v, want only the original start's", recs)
	}
}

// "Reopen all" over a Host session that chose the machine login: its
// host_own_login row names the chooser, its spawn_env row the caller.
func TestReopenStoppedOwnLoginSessionSplitsTheActors(t *testing.T) {
	dl, _ := hostBoundLauncher(t, []string{"sleep", "300"})
	// Like ownLoginHarness, but on a backend, so Reconcile restores a stopped row.
	m := NewManager(namedDrops{dl}, newFakeBackend(), 1<<16, time.Minute)
	h := &dropsHarness{m: m, boxes: &fakeBoxes{}, hooks: &fakeBrokerHooks{}, eg: &fakeEgressHooks{},
		path: filepath.Join(t.TempDir(), "sessions.json")}
	cwd := t.TempDir()
	writeSidecarJSON(t, h.path, map[string]any{"p-1": map[string]any{
		"agent": "p", "cwd": cwd, "runtime": "host", "created": time.Now().Add(-time.Hour),
		"host_own_login": []string{launcher.OwnLoginGitHub}, "host_own_login_actor": "web",
	}})
	if err := m.SetSidecarPath(h.path); err != nil {
		t.Fatal(err)
	}
	m.SetBoxes(h.boxes)
	m.SetBroker(h.hooks)
	m.SetEgress(h.eg)
	m.SetEgressAll(true)
	m.SetContextCheck(func(string) (*box.FileID, error) { return nil, nil })
	fa := &fakeSpawnAudit{}
	m.SetSpawnAudit(fa)
	ownLoginAudits.Store(m, fa)
	t.Cleanup(func() { ownLoginAudits.Delete(m) })
	if err := h.m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, in := range h.m.List() {
			_ = h.m.Kill(in.ID)
		}
	})
	if n, err := h.m.ReopenStopped("bearer"); err != nil || n != 1 {
		t.Fatalf("ReopenStopped = %d, %v, want 1, nil", n, err)
	}
	if st := waitReopenDone(t, h.m); st.Reopened != 1 {
		t.Fatalf("state = %+v", st)
	}
	if got, want := spawnEnvActors(auditOf(h).envRecords()), []string{"bearer"}; !slices.Equal(got, want) {
		t.Fatalf("spawn_env actors = %q, want %q", got, want)
	}
	recs := auditOf(h).records()
	if len(recs) != 1 || recs[0].Actor != "web" || !slices.Equal(recs[0].Kinds, []string{launcher.OwnLoginGitHub}) {
		t.Fatalf("host_own_login rows = %+v, want one naming the chooser web", recs)
	}
}
