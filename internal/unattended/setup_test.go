package unattended

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

var bg = context.Background()

// secrets are the keys that are kept, to look for in what comes out.
func (g *rig) secrets() (out []string) {
	g.t.Helper()
	if g.sec != nil {
		for _, item := range g.sec.items {
			out = append(out, item[strings.LastIndex(item, "-")+1:])
		}
		return out
	}
	files, _ := filepath.Glob(filepath.Join(g.dir, keysFolder, "*", keyFile))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			g.t.Fatal(err)
		}
		_, key, ok := strings.Cut(string(b), "PRIVATE KEY-----\n")
		if !ok {
			g.t.Fatal("no key in the key file")
		}
		out = append(out, key[:40])
	}
	return out
}

func (g *rig) noKeyIn(what string, v any) {
	g.t.Helper()
	b, _ := json.Marshal(v)
	text := string(b) + fmt.Sprintf("%+v", v)
	for _, k := range g.secrets() {
		if strings.Contains(text, k) || strings.Contains(text, "PRIVATE KEY") {
			g.t.Errorf("%s holds the key", what)
		}
	}
}

func TestTheWholeWay(t *testing.T) {
	g := newRig(t)
	if v := g.view("sandbox"); v.Phase != PhaseOff || v.File != "" || !strings.Contains(v.Next, "Set up") {
		t.Fatalf("%+v", v)
	}
	v := g.start("sandbox")
	if v.Phase != PhaseWaiting || !strings.Contains(v.File, "BEGIN CERTIFICATE") || len(g.secrets()) != 1 {
		t.Fatalf("%+v", v)
	}
	g.noKeyIn("the view", v)
	if again := g.start("sandbox"); again.File != v.File || len(g.rows(ActionStart)) != 1 {
		t.Error("a second Start made something new")
	}
	if who, err := g.step("web", "1cost"); who != "the person" || err != nil {
		t.Errorf("only set up, and a step gets %q, %v", who, err)
	}
	if r := g.check("sandbox"); r.OK || g.resigns != 0 {
		t.Errorf("nothing is applied: %+v", r)
	}
	g.aws.apply(v.File)
	r := g.mustPass("sandbox")
	g.noKeyIn("the report", r)
	if g.resigns != 0 || g.view("sandbox").Phase != PhaseWaiting {
		t.Error("a check approved something")
	}
	if err := g.s.TurnOn(bg, "sandbox", "", nil, "web"); err == nil {
		t.Error("Turn on without a digest")
	}
	if err := g.s.TurnOn(bg, "sandbox", r.Digest, nil, "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.view("sandbox"); g.resigns != 1 || v.Phase != PhaseOn || v.SmallerFile || v.Next != "" || !v.Apps[0].Covered {
		t.Errorf("%d writes, %+v", g.resigns, v)
	}
	want, _ := appRoleOf(g, "1cost")
	role, err := g.s.Role(g.records["web/1cost"].target, "1cost")
	if err != nil || *role != (SignRole{role.Setup, "sandbox", g.aws.anchors[0].ARN, g.aws.profiles[0].ARN, want, rigRegion, "1cost"}) {
		t.Fatalf("%+v, %v", role, err)
	}
	if _, err := g.s.d.Keys.Load(role.Setup); err != nil {
		t.Errorf("its key: %v", err)
	}
	if _, err := g.s.Role(g.records["web/1cost"].target, "idle"); !errors.Is(err, ErrNotCovered) {
		t.Errorf("another app got the role: %v", err)
	}
	if on := g.rows(ActionOn); len(on) != 1 || on[0].actor != "web" || !strings.Contains(on[0].detail, "certificate ") {
		t.Errorf("%+v", on)
	}
	g.noKeyIn("the audit log", g.audit)
	if b, _ := os.ReadFile(filepath.Join(g.dir, keysFolder, g.state().ID, stateFile)); strings.Contains(string(b), "PRIVATE") {
		t.Error("the state holds the key")
	}
	g.restart()
	if who, err := g.step("web", "idle"); err != nil || !strings.Contains(who, "agentbox-app-idle-") {
		t.Errorf("after a restart: %q, %v", who, err)
	}
}

func TestDigestCoversWhatIsApproved(t *testing.T) {
	for name, change := range map[string]func(g *rig){
		"the same app in a second project": func(g *rig) { g.app("shop", "1cost", reads3, permission.Trial) },
		"the same app in another project instead": func(g *rig) {
			g.apps[0].Project = "shop"
			g.records["shop/1cost"] = g.records["web/1cost"]
		},
		"a role without a pin": func(g *rig) {
			g.aws.profiles = append(g.aws.profiles, Profile{ARN: g.aws.arn("profile"), Name: "ci", Enabled: true, Roles: []string{iamARN + "role/ci"}})
		},
		"the connection": func(g *rig) { g.conns[0].Elevate = nil; g.aws.apply(g.view("sandbox").File) },
		"the anchor":     func(g *rig) { g.aws.anchors[0].ARN = g.aws.arn("trust-anchor"); g.aws.apply(g.view("sandbox").File) },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.start("sandbox")
			g.aws.apply(g.view("sandbox").File)
			shown := g.mustPass("sandbox")
			change(g)
			err := g.s.TurnOn(bg, "sandbox", shown.Digest, []string{iamARN + "role/ci"}, "web")
			var not *NotReadyError
			if !errors.As(err, &not) || !not.Report.OK || not.Report.Digest == shown.Digest || not.Report.Digest == "" {
				t.Fatalf("want a refusal with the new list, got %v", err)
			}
			if g.resigns != 0 || g.view("sandbox").Phase != PhaseWaiting || len(g.rows(ActionOn)) != 0 {
				t.Error("something was turned on")
			}
			if err := g.s.TurnOn(bg, "sandbox", not.Report.Digest, []string{iamARN + "role/ci"}, "web"); err != nil {
				t.Errorf("the new list: %v", err)
			}
		})
	}
	// A change while the check runs: nothing in AWS differs, only the apps.
	g := newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	shown := g.mustPass("sandbox")
	n := 0
	g.after = func(what string) {
		if n++; what == "audit "+ActionTest && n == 2 {
			g.app("shop", "1cost", reads3, permission.Trial)
		}
	}
	var not *NotReadyError
	if err := g.s.TurnOn(bg, "sandbox", shown.Digest, nil, "web"); !errors.As(err, &not) || g.resigns != 0 {
		t.Errorf("an app came while it was checked: %v", err)
	}
}

func TestTurnOnIsAnApprovalForEveryApp(t *testing.T) {
	g := newRig(t)
	g.app("shop", "1cost", reads3, permission.Trial)
	g.app("shop", "idle", reads3, "revoked")
	g.start("sandbox")
	g.turnOn("sandbox")
	for key, want := range map[string]permission.State{"web/1cost": permission.Approved, "web/idle": permission.Trial, "shop/1cost": permission.Trial} {
		if r := g.records[key]; r.state != want || r.made != 1 || r.target.NarrowedBy != permission.PremadeRole {
			t.Errorf("%s: %+v", key, r)
		}
	}
	if r := g.records["shop/idle"]; r.made != 0 {
		t.Errorf("an app without an approval got one: %+v", r)
	}
}

func TestTurnOnAgain(t *testing.T) {
	g := onRig(t)
	r := g.mustPass("sandbox")
	if err := g.s.TurnOn(bg, "sandbox", r.Digest, nil, "web"); err != nil || g.resigns != 1 || len(g.rows(ActionOn)) != 1 {
		t.Errorf("the same press again: %v, %d writes", err, g.resigns)
	}
	// One app asks for more, and one is new.
	had := g.records["web/1cost"].target
	if more := g.s.RoleFor("sandbox", "1cost", reads5, &had); more.Identity == had.Identity || !slices.Equal(more.Actions, AppRole{Actions: reads5}.sorted().Actions) {
		t.Errorf("a record for more reads names the old role: %+v", more)
	}
	g.apps[0].Actions = reads5
	g.records["web/1cost"] = record{permission.Approved, g.s.RoleFor("sandbox", "1cost", reads5, &had), 0}
	g.app("web", "newapp", reads3, permission.Trial)
	g.records["web/newapp"] = record{permission.Trial, g.s.RoleFor("sandbox", "newapp", reads3, nil), 0}
	for _, app := range []string{"1cost", "newapp"} {
		if _, err := g.step("web", app); !errors.Is(err, ErrNotCovered) {
			t.Errorf("%s has no role yet: %v", app, err)
		}
	}
	if who, err := g.step("web", "idle"); err != nil || who == "the person" {
		t.Errorf("the others go on: %q, %v", who, err)
	}
	if v := g.view("sandbox"); v.Phase != PhaseOn || v.Apps[0].Covered || !v.Apps[1].Covered || !strings.Contains(v.Next, "Apply the current file") {
		t.Errorf("%+v", v)
	}
	idle := g.records["web/idle"]
	g.turnOn("sandbox")
	if got := g.records["web/idle"]; got.made != idle.made {
		t.Error("an app whose role stayed got a new record")
	}
	for _, app := range []string{"1cost", "newapp", "idle"} {
		if who, err := g.step("web", app); err != nil || !strings.Contains(who, "agentbox-app-"+app+"-") {
			t.Errorf("%s: %q, %v", app, who, err)
		}
	}
}

// outcome is what each live app's step gets: "person", "role", "refused" or a
// mix.
func (g *rig) outcome() string {
	g.t.Helper()
	got := map[string]bool{}
	for _, a := range g.apps {
		switch who, err := g.step(a.Project, a.App); {
		case err != nil:
			got["refused"] = true
		case who == "the person":
			got["person"] = true
		default:
			got["role"] = true
		}
	}
	return strings.Join(sortedKeys(got), "+")
}

type crash struct{}

// crashAt runs f and stops CuliBox at the given moment, as a power cut would.
func (g *rig) crashAt(moment string, f func()) {
	g.t.Helper()
	hit := false
	hook := func(prefix string) func(string) {
		return func(what string) {
			if prefix+what == moment {
				hit = true
				panic(crash{})
			}
		}
	}
	g.before, g.after = hook("before "), hook("after ")
	func() {
		defer func() {
			if r := recover(); r != nil && r != any(crash{}) {
				panic(r)
			}
		}()
		f()
	}()
	if !hit {
		g.t.Fatalf("it never came to %q", moment)
	}
	g.before, g.after = func(string) {}, func(string) {}
	g.restart()
}

func TestStopAfterEachStep(t *testing.T) {
	on := func(g *rig) func() {
		g.aws.apply(g.view("sandbox").File)
		digest := g.mustPass("sandbox").Digest
		return func() { _ = g.s.TurnOn(bg, "sandbox", digest, nil, "web") }
	}
	off := func(g *rig) func() { return func() { _ = g.s.TurnOff("sandbox", "web") } }
	first := func(t *testing.T) *rig { g := newRig(t); g.start("sandbox"); return g }
	// again: it is on, and one app asks for more now.
	again := func(t *testing.T) *rig {
		g := onRig(t)
		g.apps[0].Actions = reads5
		return g
	}
	for name, c := range map[string]struct {
		rig      func(*testing.T) *rig
		do       func(*rig) func()
		at       string
		cut      string // what the steps get before Recover
		phase    Phase  // after Recover
		outcome  string
		resigned bool
	}{
		"on, audited":        {first, on, "after audit " + ActionOn, "person", PhaseWaiting, "person", false},
		"on, state written":  {first, on, "before resign", "refused", PhaseWaiting, "person", false},
		"on, approved":       {first, on, "after resign", "role", PhaseOn, "role", true},
		"again, audited":     {again, on, "after audit " + ActionOn, "role", PhaseOn, "role", false},
		"again, state":       {again, on, "before resign", "refused+role", PhaseOn, "role", false},
		"again, approved":    {again, on, "after resign", "role", PhaseOn, "role", true},
		"off, state written": {onRig, off, "before resign", "refused", PhaseOff, "person", true},
		"off, approved":      {onRig, off, "after resign", "person", PhaseOff, "person", true},
		"off, before delete": {onRig, off, "before delete", "person", PhaseOff, "person", true},
		"off, key deleted":   {onRig, off, "after delete", "person", PhaseOff, "person", true},
		"off, all but audit": {onRig, off, "after audit " + ActionOff, "person", PhaseOff, "person", true},
	} {
		t.Run(name, func(t *testing.T) {
			g := c.rig(t)
			before := maps.Clone(g.records)
			g.crashAt(c.at, c.do(g))
			if got := g.outcome(); got != c.cut {
				t.Errorf("before Recover the steps get %s, want %s", got, c.cut)
			}
			if err := g.s.Recover(); err != nil {
				t.Fatal(err)
			}
			if got := g.outcome(); got != c.outcome || g.view("sandbox").Phase != c.phase {
				t.Errorf("after Recover: phase %s, the steps get %s; want %s, %s", g.view("sandbox").Phase, got, c.phase, c.outcome)
			}
			changed := fmt.Sprint(before) != fmt.Sprint(g.records)
			if changed != c.resigned {
				t.Errorf("records changed: %v, want %v", changed, c.resigned)
			}
			if gone := len(g.secrets()) == 0; gone != (c.phase == PhaseOff) {
				t.Errorf("the key is gone: %v", gone)
			}
			// A stop right after the key was deleted: it is not known who did it.
			if st := g.state(); st.Before != nil || st.TurningOff || (st.Note != "") != (c.at == "after delete") {
				t.Errorf("left over: %+v", st)
			}
			// What was cut off can be done again.
			if c.phase == PhaseOff {
				g.start("sandbox")
			}
			if c.phase != PhaseOn || strings.HasPrefix(name, "again") {
				g.turnOn("sandbox")
			}
			if got := g.outcome(); got != "role" {
				t.Errorf("turned on again, the steps get %s", got)
			}
		})
	}
}

// A stop between the two writes of Start leaves a setup without a key.
func TestStopInStart(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	st := g.state()
	if err := g.keys().Delete(st.ID); err != nil {
		t.Fatal(err)
	}
	g.restart()
	if err := g.s.Recover(); err != nil || g.view("sandbox").Phase != PhaseOff {
		t.Errorf("%v, %+v", err, g.view("sandbox"))
	}
	g.start("sandbox")
	g.turnOn("sandbox")
}

func TestTurnOnFails(t *testing.T) {
	ready := func(t *testing.T) (*rig, string) {
		g := newRig(t)
		g.start("sandbox")
		g.aws.apply(g.view("sandbox").File)
		return g, g.mustPass("sandbox").Digest
	}
	unchanged := func(t *testing.T, g *rig, err error) {
		t.Helper()
		if err == nil || g.resigns != 0 || g.state().Phase != PhaseWaiting || g.outcome() != "person" {
			t.Errorf("%v; %d writes, phase %s, steps get %s", err, g.resigns, g.state().Phase, g.outcome())
		}
	}
	t.Run("audit", func(t *testing.T) {
		g, digest := ready(t)
		n := 0
		g.after = func(string) { // the tests of the sessions are written, then the disk is full
			if n++; n == 2 {
				g.auditErr = errors.New("disk full")
			}
		}
		unchanged(t, g, g.s.TurnOn(bg, "sandbox", digest, nil, "web"))
	})
	t.Run("approvals", func(t *testing.T) {
		g, digest := ready(t)
		g.resErr = errors.New("the store is locked")
		unchanged(t, g, g.s.TurnOn(bg, "sandbox", digest, nil, "web"))
		if len(g.rows(ActionOnUndone)) != 1 {
			t.Error("the audit log does not say that it was undone")
		}
	})
	t.Run("state", func(t *testing.T) {
		g, digest := ready(t)
		g.blockState(true)
		err := g.s.TurnOn(bg, "sandbox", digest, nil, "web")
		g.blockState(false)
		unchanged(t, g, err)
	})
	t.Run("a window is open", func(t *testing.T) {
		g, digest := ready(t)
		g.window = true
		err := g.s.TurnOn(bg, "sandbox", digest, nil, "web")
		unchanged(t, g, err)
		if !errors.Is(err, ErrWindowOpen) || len(g.rows(ActionOn)) != 0 {
			t.Errorf("%v", err)
		}
		g.window = false
		if err := g.s.TurnOn(bg, "sandbox", digest, nil, "web"); err != nil {
			t.Error(err)
		}
	})
	t.Run("a window opens meanwhile", func(t *testing.T) {
		g, digest := ready(t)
		g.after = func(what string) { g.window = what == "audit "+ActionOn }
		err := g.s.TurnOn(bg, "sandbox", digest, nil, "web")
		unchanged(t, g, err)
		if !errors.Is(err, ErrWindowOpen) || len(g.rows(ActionOnUndone)) != 1 {
			t.Errorf("%v", err)
		}
	})
}

// blockState makes writing the state fail, and nothing else.
func (g *rig) blockState(yes bool) {
	g.t.Helper()
	files, _ := filepath.Glob(filepath.Join(g.dir, keysFolder, "*", stateFile))
	for _, f := range files {
		if err := os.RemoveAll(f + ".new"); err != nil {
			g.t.Fatal(err)
		}
		if yes {
			if err := os.MkdirAll(filepath.Join(f+".new", "x"), 0o700); err != nil {
				g.t.Fatal(err)
			}
		}
	}
}

func TestTurnOff(t *testing.T) {
	g := onRig(t)
	g.signedIn = false
	if err := g.s.TurnOff("sandbox", "web"); err != nil {
		t.Fatal(err)
	}
	v := g.view("sandbox")
	if v.Phase != PhaseOff || v.Note != "" || !strings.Contains(v.Next, "terraform destroy") || len(g.secrets()) != 0 || g.outcome() != "person" || g.resigns != 2 || needed(g.s, tfTestAcct) {
		t.Errorf("%+v", v)
	}
	if g.records["web/idle"].state != permission.Trial {
		t.Error("a trial became something else")
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil || g.resigns != 2 {
		t.Errorf("a second press: %v", err)
	}
	g.conns = append(g.conns, sandbox("never"))
	if err := g.s.TurnOff("never", "web"); err != nil || g.resigns != 2 {
		t.Errorf("a connection without a setup: %v", err)
	}
	if _, err := g.s.Role(permission.Target{Provider: permission.ProviderAWS, Connection: "sandbox", NarrowedBy: permission.PremadeRole, Actions: reads3}, "1cost"); !errors.Is(err, ErrOff) {
		t.Errorf("%v", err)
	}
	// A new setup has a new id and key.
	old := g.state().ID
	g.start("sandbox")
	if g.state().ID == old {
		t.Error("the id was used again")
	}
}

// Each part of Turn off fails alone; the rest still happens, no app keeps a
// role, and a second press finishes.
func TestTurnOffWhateverFails(t *testing.T) {
	boom := errors.New("no")
	for name, c := range map[string]struct {
		set, clear func(g *rig)
		phase      Phase
		outcome    string
		key        int
	}{
		"audit":     {func(g *rig) { g.auditErr = boom }, func(g *rig) { g.auditErr = nil }, PhaseOff, "person", 0},
		"key":       {func(g *rig) { g.keyErr = boom }, func(g *rig) { g.keyErr = nil }, PhaseBroken, "person", 1},
		"approvals": {func(g *rig) { g.resErr = boom }, func(g *rig) { g.resErr = nil }, PhaseBroken, "refused", 0},
		"state": {func(g *rig) {
			g.blockState(true)
			g.after = func(what string) {
				if what == "delete" { // which clears the folder
					g.blockState(true)
				}
			}
		}, func(g *rig) { g.after = func(string) {}; g.blockState(false) }, PhaseBroken, "person", 0},
	} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			c.set(g)
			if err := g.s.TurnOff("sandbox", "web"); err == nil {
				t.Error("it says that all went well")
			}
			if v := g.view("sandbox"); v.Phase != c.phase || g.outcome() != c.outcome || len(g.secrets()) != c.key {
				t.Errorf("phase %s (%s), the steps get %s, %d keys", v.Phase, v.Broken, g.outcome(), len(g.secrets()))
			}
			if name == "key" {
				if v := g.view("sandbox"); !strings.Contains(v.Broken, "isable the trust anchor") || !needed(g.s, tfTestAcct) {
					t.Errorf("%+v", v)
				}
			}
			c.clear(g)
			if name != "audit" {
				g.restart()
				if err := g.s.Recover(); err != nil {
					t.Error(err)
				}
			}
			if err := g.s.TurnOff("sandbox", "web"); err != nil {
				t.Errorf("the second press: %v", err)
			}
			if v := g.view("sandbox"); v.Phase != PhaseOff || g.outcome() != "person" || len(g.secrets()) != 0 {
				t.Errorf("at the end: %+v, the steps get %s", v, g.outcome())
			}
		})
	}
}

func TestTurnOffFindsNoKey(t *testing.T) {
	g := onRig(t)
	if err := g.keys().Delete(g.state().ID); err != nil {
		t.Fatal(err)
	}
	if v := g.view("sandbox"); v.Phase != PhaseBroken || g.outcome() != "refused" {
		t.Errorf("without its key: %+v", v)
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.view("sandbox"); v.Phase != PhaseOff || v.Note != noKeyNote || g.outcome() != "person" {
		t.Errorf("%+v", v)
	}
	if rows := g.rows(ActionOff); len(rows) != 1 || !strings.HasSuffix(rows[0].detail, "finished: "+copyMayBeLeft) {
		t.Errorf("%+v", rows)
	}
}

// A Keychain item is named by the data folder's path, so it stays under the old
// name when that folder is moved. The audit log must not say that it is gone.
func TestTurnOffAfterAMove(t *testing.T) {
	onKeychain = true
	defer func() { onKeychain = false }()
	for name, failed := range map[string]bool{"one press": false, "the approvals fail first": true} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			moved := filepath.Join(t.TempDir(), "moved")
			if err := os.Rename(g.dir, moved); err != nil {
				t.Fatal(err)
			}
			g.dir = moved
			g.restart()
			if failed {
				g.resErr = errors.New("no")
				if err := g.s.TurnOff("sandbox", "web"); err == nil {
					t.Error("it says that all went well")
				}
				g.resErr = nil
			}
			if err := g.s.TurnOff("sandbox", "web"); err != nil {
				t.Error(err)
			}
			rows := g.rows(ActionOff)
			if !strings.HasSuffix(rows[len(rows)-1].detail, "finished: "+copyMayBeLeft) || len(g.secrets()) != 1 || g.view("sandbox").Note != noKeyNote {
				t.Errorf("%+v, %d keys, %q", rows, len(g.secrets()), g.view("sandbox").Note)
			}
		})
	}
}

func TestRoleIsTheRecordsRole(t *testing.T) {
	g := newRig(t)
	g.app("shop", "1cost", reads5, permission.Approved)
	g.start("sandbox")
	g.turnOn("sandbox")
	a, b := g.records["web/1cost"].target, g.records["shop/1cost"].target
	if a.Identity == b.Identity {
		t.Fatal("two lists, one role")
	}
	// The role of three reads is not applied, the one of five is.
	st := g.state()
	st.Applied = slices.DeleteFunc(st.Applied, func(r AppRole) bool { return st.roleARN(r) == a.Identity })
	if err := g.s.states.write(st); err != nil {
		t.Fatal(err)
	}
	if role, err := g.s.Role(a, "1cost"); !errors.Is(err, ErrNotCovered) {
		t.Errorf("got %+v, %v", role, err)
	}
	if role, err := g.s.Role(b, "1cost"); err != nil || role.RoleARN != b.Identity {
		t.Errorf("got %+v, %v", role, err)
	}
	if got := g.s.RoleFor("sandbox", "1cost", reads3, nil); got.Identity != a.Identity {
		t.Errorf("a record for the role of another list: %s", got.Identity)
	}
	// A record that asks for more than its role holds, or is of another place.
	wide, elsewhere := b, b
	wide.Actions, elsewhere.Account = append(slices.Clone(b.Actions), "s3:ListAllMyBuckets"), "111122223333"
	for _, bad := range []permission.Target{wide, elsewhere, {Provider: b.Provider, Connection: b.Connection, NarrowedBy: b.NarrowedBy, Identity: b.Identity, Account: b.Account}} {
		if _, err := g.s.Role(bad, "1cost"); !errors.Is(err, ErrNotCovered) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestSmallerList(t *testing.T) {
	g := newRig(t)
	g.apps[0].Actions = reads5
	g.start("sandbox")
	g.turnOn("sandbox")
	old := g.records["web/1cost"].target
	g.apps[0].Actions = reads3
	next := g.s.RoleFor("sandbox", "1cost", reads3, &old)
	if next.Identity != old.Identity || !slices.Equal(next.Actions, reads3) {
		t.Errorf("the applied role still holds every read: %+v", next)
	}
	g.records["web/1cost"] = record{permission.Approved, next, 0}
	if who, err := g.step("web", "1cost"); err != nil || who != old.Identity {
		t.Errorf("%q, %v", who, err)
	}
	if v := g.view("sandbox"); !v.SmallerFile || !v.Apps[0].Covered || strings.Contains(v.File, "ec2:DescribeInstances\",\n        \"ce:") || !strings.Contains(v.Next, "smaller file") {
		t.Errorf("%+v", v)
	}
	g.turnOn("sandbox")
	if who, err := g.step("web", "1cost"); err != nil || who == old.Identity {
		t.Errorf("the smaller file is applied: %q, %v", who, err)
	}
}

func TestConnectionChanged(t *testing.T) {
	for name, change := range map[string]func(c *config.AWSConnection){
		"account": func(c *config.AWSConnection) { c.RoleARN = "arn:aws:iam::111122223333:role/r" },
		"region":  func(c *config.AWSConnection) { c.Region = "us-east-1" },
		"role":    func(c *config.AWSConnection) { c.RoleARN = iamARN + "role/other" },
		"kind":    func(c *config.AWSConnection) { c.Mode = "sso_direct" },
		"writes":  func(c *config.AWSConnection) { c.Elevate = &config.AWSElevate{RoleARN: writeRole, AllowIAM: true} },
		"removed": func(c *config.AWSConnection) { c.Name = "renamed" },
	} {
		g := onRig(t)
		change(&g.conns[0])
		if _, err := g.s.Role(g.records["web/1cost"].target, "1cost"); !errors.Is(err, ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
		if g.outcome() != "refused" || !needed(g.s, tfTestAcct) {
			t.Errorf("%s: the steps get %s", name, g.outcome())
		}
		if name == "account" || name == "region" {
			if r, err := g.s.Check(bg, "sandbox", ""); !errors.Is(err, ErrMoved) {
				t.Errorf("%s: %+v, %v", name, r, err)
			}
		}
		if err := g.s.TurnOff("sandbox", "web"); err != nil || len(g.secrets()) != 0 {
			t.Errorf("%s: turn off: %v", name, err)
		}
	}
	g := onRig(t)
	g.conns[0].Description = "the test account"
	if g.outcome() != "role" {
		t.Error("another description stopped the apps")
	}
	// What the check allows again is on again after a new Turn on.
	g.conns[0].Elevate = nil
	if g.outcome() != "refused" {
		t.Error("the write role changed")
	}
	g.turnOn("sandbox")
	if g.outcome() != "role" {
		t.Error("turned on again")
	}
}

// needed is TrustNeeded without the words.
func needed(s *Setup, account string) bool { yes, _ := s.TrustNeeded(account); return yes }

func TestStateLost(t *testing.T) {
	both := func(dir string) error {
		return errors.Join(os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0o600), os.Remove(filepath.Join(dir, nameFile)))
	}
	for name, c := range map[string]struct {
		lose  func(g *rig, dir string) error
		words string // on the page
		item  bool   // listed as a damaged setup
		named bool   // the setup still has its connection's name
	}{
		"folder":      {func(g *rig, dir string) error { return os.RemoveAll(filepath.Join(g.dir, keysFolder)) }, "no setup for it any more", false, false},
		"state":       {func(g *rig, dir string) error { return os.Remove(filepath.Join(dir, stateFile)) }, "cannot be used", true, true},
		"damaged":     {func(g *rig, dir string) error { return os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0o600) }, "cannot be read", true, true},
		"readable":    {func(g *rig, dir string) error { return os.Chmod(filepath.Join(dir, stateFile), 0o644) }, "set it to 0600", true, true},
		"its folder":  {func(g *rig, dir string) error { return os.Chmod(dir, 0o755) }, "set it to 0700", true, true},
		"no name":     {func(g *rig, dir string) error { return both(dir) }, "no setup for it any more", true, false},
		"open to all": {func(g *rig, dir string) error { return os.Chmod(filepath.Join(g.dir, keysFolder), 0o755) }, "set it to 0700", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			g.conns = append(g.conns, sandbox("other"))
			g.app("web", "2nd", reads3, permission.Approved)
			g.records["web/2nd"] = record{state: permission.Approved, target: ssoTarget("other", reads3)}
			id := g.state().ID
			if err := c.lose(g, filepath.Join(g.dir, keysFolder, id)); err != nil {
				t.Fatal(err)
			}
			g.restart()
			if name == "folder" && g.sec != nil {
				c.item = true // the Keychain still has the key, and says so
			}
			if _, err := g.s.Role(g.records["web/1cost"].target, "1cost"); !errors.Is(err, ErrBroken) {
				t.Errorf("%v", err)
			}
			v := g.view("sandbox")
			if v.Phase != PhaseBroken || !strings.Contains(v.Broken, c.words) || v.Next == "" {
				t.Errorf("the page shows %s, %q, %q", v.Phase, v.Broken, v.Next)
			}
			// No signer may read this as the person's sign-in, whatever the record.
			had := g.records["web/1cost"].target
			for _, again := range []bool{false, true} {
				if _, own, err := g.s.SignIn("sandbox", "1cost", reads3, &had, again); own || err == nil {
					t.Errorf("resigning %v: own %v, %v", again, own, err)
				}
			}
			if signs, err := g.s.Signs("sandbox"); c.named && (signs || err == nil) {
				t.Errorf("Signs = %v, %v: a damaged state is read as no", signs, err)
			}
			if name == "open to all" {
				openToAll(t, g)
				return
			}

			// The other connection has nothing to do with it.
			if v := g.view("other"); v.Phase != PhaseOff || v.Broken != "" {
				t.Errorf("the other connection shows %s, %q", v.Phase, v.Broken)
			}
			keys := len(g.secrets())
			if err := g.s.TurnOff("other", "web"); err != nil || len(g.secrets()) != keys || g.records["web/2nd"].made != 0 {
				t.Errorf("Turn off on another connection: %v; %d keys of %d", err, len(g.secrets()), keys)
			}
			if _, own, err := g.s.SignIn("other", "2nd", reads3, nil, false); !own || err != nil {
				t.Errorf("the other connection: own %v, %v", own, err)
			}
			items, err := g.s.Setups()
			if want := map[bool]int{true: 1}[c.item]; err != nil || len(items) != want {
				t.Fatalf("%v, %+v", err, items)
			}
			if c.item && (items[0].ID != id || !items[0].Damaged || (items[0].Connection == "sandbox") != c.named || items[0].Text == "") {
				t.Errorf("%+v", items[0])
			}
			if yes, why := g.s.TrustNeeded("111122223333"); yes != c.item || c.item && !strings.Contains(why, id) {
				t.Errorf("trust needed %v, %q", yes, why)
			}

			// A new setup would hide that the apps do not run.
			if _, err := g.s.Start("sandbox", "web"); err == nil || !strings.Contains(err.Error(), "press Turn off first") || len(g.secrets()) != keys {
				t.Errorf("set up over a lost one: %v; %d keys of %d", err, len(g.secrets()), keys)
			}
			err = g.s.TurnOff("sandbox", "web")
			rows := g.rows(ActionOff)
			last := rows[len(rows)-1].detail
			if !c.item {
				// Nothing says which key it was, so none can be called gone.
				if err != nil || last != "setup unknown, finished: no, a copy of the key may be left" || g.view("sandbox").Note != noKeyNote {
					t.Errorf("%v; %q; note %q", err, last, g.view("sandbox").Note)
				}
				last = "finished: yes"
			}
			if c.item && !c.named {
				// The key of the damaged setup stays until a press names it.
				if err == nil || !strings.Contains(err.Error(), "damaged") || !strings.HasSuffix(last, "finished: no") || len(g.secrets()) != keys || g.view("sandbox").Phase != PhaseOff {
					t.Errorf("%v; %q; %+v", err, last, g.view("sandbox"))
				}
				err = g.s.TurnOffSetup(id, "web")
				rows = g.rows(ActionOff)
				last = rows[len(rows)-1].detail
			}
			if err != nil || !strings.HasSuffix(last, "finished: yes") || g.view("sandbox").Phase != PhaseOff || len(g.secrets()) != 0 || g.outcome() != "person" {
				t.Errorf("%v, %q, %+v; the steps get %s", err, last, g.view("sandbox"), g.outcome())
			}
			if items, err := g.s.Setups(); err != nil || len(items) != 0 {
				t.Errorf("left over: %v, %+v", err, items)
			}
			g.start("sandbox")
			g.turnOn("sandbox")
		})
	}
}

// openToAll: the folder of all setups has a wrong mode, so nothing in it is
// touched. The person is told what to do, and nothing says that it is done.
func openToAll(t *testing.T, g *rig) {
	keys := len(g.secrets())
	if _, err := g.s.Setups(); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Errorf("%v", err)
	}
	if yes, why := g.s.TrustNeeded("111122223333"); !yes || !strings.Contains(why, "0700") {
		t.Errorf("trust needed %v, %q", yes, why)
	}
	if v := g.view("sandbox"); !strings.Contains(v.Next, "Correct that first") {
		t.Errorf("%q", v.Next)
	}
	err := g.s.TurnOff("sandbox", "web")
	if err == nil || !strings.Contains(err.Error(), "disable the trust anchor") || !strings.Contains(err.Error(), "0700") {
		t.Errorf("%v", err)
	}
	if rows := g.rows(ActionOff); len(rows) != 1 || !strings.HasSuffix(rows[0].detail, "finished: no") || len(g.secrets()) != keys {
		t.Errorf("%+v", rows)
	}
	if g.records["web/1cost"].target.NarrowedBy == permission.PremadeRole {
		t.Error("the apps still name their roles")
	}
	if err := os.Chmod(filepath.Join(g.dir, keysFolder), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil || g.view("sandbox").Phase != PhaseOff || len(g.secrets()) != 0 || g.outcome() != "person" {
		t.Errorf("%v, %+v", err, g.view("sandbox"))
	}
}

// A connection that was removed or renamed leaves a setup with a live key.
func TestConnectionGone(t *testing.T) {
	for _, by := range []string{"name", "id"} {
		g := onRig(t)
		id := g.state().ID
		g.conns[0].Name = "renamed"
		items, err := g.s.Setups()
		if err != nil || len(items) != 1 || items[0].ID != id || items[0].Connection != "sandbox" || items[0].Damaged || items[0].Account != tfTestAcct || !strings.Contains(items[0].Text, "removed or renamed") {
			t.Fatalf("%v, %+v", err, items)
		}
		if err := g.s.TurnOff("renamed", "web"); err != nil || len(g.secrets()) == 0 {
			t.Errorf("the new name turned the old setup off: %v", err)
		}
		if by == "name" {
			err = g.s.TurnOff("sandbox", "web")
		} else {
			err = g.s.TurnOffSetup(id, "web")
		}
		if err != nil || len(g.secrets()) != 0 || needed(g.s, tfTestAcct) || g.records["web/1cost"].target.NarrowedBy == permission.PremadeRole {
			t.Errorf("by %s: %v", by, err)
		}
		if items, err := g.s.Setups(); err != nil || len(items) != 0 {
			t.Errorf("%v, %+v", err, items)
		}
		if err := g.s.TurnOff("nonsense", "web"); !errors.Is(err, ErrNoConnection) {
			t.Errorf("%v", err)
		}
		if err := g.s.TurnOffSetup("0a0a0a0a", "web"); !errors.Is(err, ErrNoSetup) {
			t.Errorf("%v", err)
		}
	}
}

// A setup whose name file says another connection than its good neighbour: only
// a press on its own id deletes it.
func TestDamagedBesideAGoodOne(t *testing.T) {
	g := onRig(t)
	good := g.state()
	bad := good
	bad.ID = "0a0a0a0a"
	if err := errors.Join(g.s.states.create(bad), g.s.d.Keys.Save(bad.ID, newCA(t)), os.Chmod(filepath.Join(g.dir, keysFolder, bad.ID, stateFile), 0o644)); err != nil {
		t.Fatal(err)
	}
	if v := g.view("sandbox"); v.Phase != PhaseOn {
		t.Errorf("the good setup shows %s, %q", v.Phase, v.Broken)
	}
	if err := g.s.TurnOffSetup(bad.ID, "web"); err != nil || g.view("sandbox").Phase != PhaseOn || g.outcome() != "role" || g.state().ID != good.ID {
		t.Errorf("%v; %+v", err, g.view("sandbox"))
	}
	if items, _ := g.s.Setups(); len(items) != 0 {
		t.Errorf("%+v", items)
	}
}

// "on" has to be true for every app: one that Resign leaves alone puts all back.
func TestTurnOnNamesEveryApp(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	digest := g.mustPass("sandbox").Digest
	g.alone = "idle"
	err := g.s.TurnOn(bg, "sandbox", digest, nil, "web")
	if err == nil || !strings.Contains(err.Error(), "idle in the project web") || g.view("sandbox").Phase != PhaseWaiting || g.outcome() != "person" || len(g.rows(ActionOnUndone)) != 1 {
		t.Errorf("%v; %s; the steps get %s", err, g.view("sandbox").Phase, g.outcome())
	}
	// The same, stopped right after the approvals.
	g.crashAt("after resign", func() { _ = g.s.TurnOn(bg, "sandbox", digest, nil, "web") })
	if err := g.s.Recover(); err != nil || g.view("sandbox").Phase != PhaseWaiting || g.outcome() != "person" {
		t.Errorf("%v; %s; the steps get %s", err, g.view("sandbox").Phase, g.outcome())
	}
	g.alone = ""
	g.turnOn("sandbox")
}

// The apps cannot be read: the page says which, and Turn off still works.
func TestAppsUnreadable(t *testing.T) {
	g := onRig(t)
	g.appsErr = errors.New("the needs of web/1cost cannot be read")
	if v := g.view("sandbox"); v.Phase != PhaseOn || !strings.Contains(v.AppsError, "web/1cost") || v.File != "" || !strings.Contains(v.Next, "Turn off works") {
		t.Errorf("%+v", v)
	}
	if _, err := g.s.Check(bg, "sandbox", ""); err == nil || !strings.Contains(err.Error(), "web/1cost") {
		t.Errorf("%v", err)
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil || g.state().Phase != PhaseOff || len(g.secrets()) != 0 {
		t.Errorf("%v", err)
	}
	if _, err := g.s.Start("other", "web"); err == nil {
		t.Error("set up without knowing the apps")
	}
}

func TestRecheckFindsAChange(t *testing.T) {
	week := 8 * 24 * time.Hour
	g := onRig(t)
	g.aws.anchors[0].Bundle += anotherCert(t)
	recheck := func() error { t.Helper(); return g.s.Recheck(bg) }
	if err := recheck(); err != nil || g.outcome() != "role" {
		t.Errorf("checked an hour ago, and checked again: %v", err)
	}
	g.now = g.now.Add(week)
	g.signedIn = false
	if err := recheck(); err != nil || g.outcome() != "role" {
		t.Errorf("nobody is signed in: %v", err)
	}
	if v := g.view("sandbox"); v.Phase != PhaseOn || !strings.Contains(v.CheckLate, "Nobody was signed in") {
		t.Errorf("the page does not say that the check is late: %q", v.CheckLate)
	}
	g.signedIn, g.now = true, g.now.Add(2*time.Hour)
	g.aws.deny["anchor"] = errDenied
	if err := recheck(); err == nil || g.outcome() != "role" {
		t.Errorf("a read that fails is no difference: %v", err)
	}
	if v := g.view("sandbox"); !strings.Contains(v.CheckLate, "ReadOnlyAccess") {
		t.Errorf("the page does not say what is denied: %q", v.CheckLate)
	}
	g.aws.deny, g.now = map[string]error{}, g.now.Add(time.Minute)
	if err := recheck(); err != nil || g.outcome() != "role" {
		t.Errorf("a try a minute later: %v", err)
	}
	g.now = g.now.Add(2 * time.Hour)
	// A second certificate lets somebody else in: no second look is needed.
	if err := recheck(); err != nil || g.outcome() != "refused" || len(g.rows(ActionBroken)) != 1 {
		t.Errorf("%v; the steps get %s", err, g.outcome())
	}
	if v := g.view("sandbox"); v.Phase != PhaseBroken || !strings.Contains(v.Broken, "exactly one certificate") {
		t.Errorf("%+v", v)
	}
	// It does not mend itself; a person looks and turns it on.
	g.aws.anchors[0].Bundle = strings.SplitAfter(g.aws.anchors[0].Bundle, "-----END CERTIFICATE-----\n")[0]
	g.now = g.now.Add(week)
	if err := recheck(); err != nil || g.outcome() != "refused" {
		t.Errorf("%v; the steps get %s", err, g.outcome())
	}
	g.turnOn("sandbox")
	if g.outcome() != "role" || !g.state().CheckedAt.Equal(g.now) {
		t.Errorf("the steps get %s", g.outcome())
	}

	for name, change := range map[string]func(g *rig){
		"a role that carries the boundary": func(g *rig) { g.aws.managed[boundARN], g.aws.bounded[boundARN] = oldBoundary, true },
		"a new role without a pin": func(g *rig) {
			g.aws.profiles = append(g.aws.profiles, Profile{ARN: g.aws.arn("profile"), Name: "ci", Roles: []string{iamARN + "role/ci"}})
		},
		"a second connection": func(g *rig) {
			c := sandbox("second")
			c.Elevate.RoleARN = iamARN + "role/team-write"
			g.conns, g.aws.policies["team-write"] = append(g.conns, c), []awsprobe.RolePolicy{}
		},
	} {
		g := onRig(t)
		change(g)
		g.now = g.now.Add(week)
		if err := g.s.Recheck(bg); err != nil || g.outcome() != "refused" {
			t.Errorf("%s: %v; the steps get %s", name, err, g.outcome())
		}
	}
	// An app that came since is no change in AWS, and a good account stays on.
	g = onRig(t)
	g.app("web", "newapp", reads3, "revoked")
	g.now = g.now.Add(week)
	if err := g.s.Recheck(bg); err != nil || !g.state().CheckedAt.Equal(g.now) || g.state().Phase != PhaseOn || g.view("sandbox").CheckLate != "" {
		t.Errorf("%v, %+v", err, g.state())
	}
}

func TestTwoConnectionsOneAccount(t *testing.T) {
	g := newRig(t)
	g.conns = append(g.conns, sandbox("second"))
	g.app("shop", "1cost", reads3, permission.Approved)
	g.records["shop/1cost"] = record{permission.Approved, ssoTarget("second", reads3), 0}
	a, b := g.start("sandbox"), g.start("second")
	names := func(file string) (out []string) {
		for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(file, -1) {
			if strings.HasPrefix(m[1], "agentbox-app") {
				out = append(out, m[1])
			}
		}
		return out
	}
	for _, n := range names(a.File) {
		if slices.Contains(names(b.File), n) {
			t.Errorf("both files make %s", n)
		}
	}
	g.turnOn("sandbox")
	g.turnOn("second")
	if g.outcome() != "role" || g.records["web/1cost"].target.Identity == g.records["shop/1cost"].target.Identity {
		t.Errorf("the steps get %s", g.outcome())
	}
	// The one's profile and roles are no opening for the other's certificate.
	if r := g.mustPass("sandbox"); len(r.Unpinned) != 0 {
		t.Errorf("%+v", r.Unpinned)
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil {
		t.Fatal(err)
	}
	if who, err := g.step("shop", "1cost"); err != nil || who == "the person" || len(g.secrets()) != 1 {
		t.Errorf("the other one stopped too: %q, %v", who, err)
	}
	if !needed(g.s, tfTestAcct) || needed(g.s, "111122223333") {
		t.Error("one is still on in this account, and none in another")
	}
}

func TestSettingOff(t *testing.T) {
	g := onRig(t)
	g.enabled = false
	_, startErr := g.s.Start("sandbox", "web")
	_, checkErr := g.s.Check(bg, "sandbox", "")
	for what, err := range map[string]error{"start": startErr, "check": checkErr, "on": g.s.TurnOn(bg, "sandbox", "x", nil, "web")} {
		if !errors.Is(err, ErrSettingOff) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := g.s.Role(g.records["web/1cost"].target, "1cost"); !errors.Is(err, ErrBroken) || !strings.Contains(err.Error(), "apps_unattended") {
		t.Errorf("%v", err)
	}
	if v := g.view("sandbox"); v.Enabled || v.Phase != PhaseBroken || g.outcome() != "refused" {
		t.Errorf("%+v", v)
	}
	if !needed(g.s, tfTestAcct) {
		t.Error("the trust is still in AWS, and windows may change it")
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil || g.outcome() != "person" || needed(g.s, tfTestAcct) {
		t.Errorf("%v; the steps get %s", err, g.outcome())
	}
	// Without a word about it the feature is off.
	if _, err := New(Deps{Dir: t.TempDir()}).Start("sandbox", "web"); !errors.Is(err, ErrSettingOff) {
		t.Errorf("%v", err)
	}
}

// Where no app can run (CuliBox has no boxes there), Set up, the check and the
// turning on are refused with that reason before anything reads AWS: a person must not
// add trust for apps that will never run. Turning off still works.
func TestNoCheckNorTurnOnWhereAppsCannotRun(t *testing.T) {
	g := onRig(t)
	why := fmt.Errorf("%w: %s", ErrNoBoxes, "Docker was not found.")
	g.s.d.CannotRun = func() error { return why }
	read := g.s.d.Account
	g.s.d.Account = func(ctx context.Context, c config.AWSConnection) (AccountReader, error) {
		t.Error("AWS was read")
		return read(ctx, c)
	}
	_, checkErr := g.s.Check(bg, "sandbox", "")
	_, startErr := g.s.Start("sandbox", "web")
	// And a first Set up makes no key, and so no file to apply in AWS.
	fresh := newRig(t)
	fresh.s.d.CannotRun = g.s.d.CannotRun
	if _, err := fresh.s.Start("sandbox", "web"); !errors.Is(err, ErrNoBoxes) || len(fresh.secrets()) != 0 {
		t.Errorf("a first Set up: %v, %d keys", err, len(fresh.secrets()))
	}
	for what, err := range map[string]error{"start": startErr, "check": checkErr, "on": g.s.TurnOn(bg, "sandbox", "x", nil, "web")} {
		if !errors.Is(err, ErrNoBoxes) || !strings.HasSuffix(err.Error(), ": Docker was not found.") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil {
		t.Errorf("turn off: %v", err)
	}
}

func TestStartRefused(t *testing.T) {
	g := newRig(t)
	g.conns = append(g.conns, config.AWSConnection{Name: "person", AWSBinding: config.AWSBinding{Mode: "sso_direct", Region: rigRegion, RoleARN: iamARN + "role/r"}})
	for conn, want := range map[string]error{"": ErrNoConnection, "nope": ErrNoConnection, "person": ErrWrongKind} {
		if _, err := g.s.Start(conn, "web"); !errors.Is(err, want) {
			t.Errorf("%q: %v", conn, err)
		}
	}
	g.auditErr = errors.New("disk full")
	if _, err := g.s.Start("sandbox", "web"); err == nil || len(g.secrets()) != 0 {
		t.Errorf("no audit row, but a key: %v", err)
	}
}

func TestCertificateEnds(t *testing.T) {
	g := onRig(t)
	end := g.state().NotAfter
	g.now = end.Add(-30 * 24 * time.Hour)
	if v := g.view("sandbox"); v.EndsSoon == "" || v.Phase != PhaseOn {
		t.Errorf("%+v", v)
	}
	g.now = end
	if v := g.view("sandbox"); v.Phase != PhaseBroken || g.outcome() != "refused" {
		t.Errorf("%+v", v)
	}
}

// The same on a computer that keeps its keys in the Keychain, where no folder
// holds them.
func TestOnTheKeychain(t *testing.T) {
	onKeychain = true
	defer func() { onKeychain = false }()
	for name, test := range map[string]func(*testing.T){
		"the whole way": TestTheWholeWay, "a stop after each step": TestStopAfterEachStep, "a stop in start": TestStopInStart,
		"turn off": TestTurnOff, "turn off whatever fails": TestTurnOffWhateverFails, "no key": TestTurnOffFindsNoKey, "state and key lost": TestStateAndKeyLost,
		"state lost": TestStateLost, "connection gone": TestConnectionGone, "damaged beside a good one": TestDamagedBesideAGoodOne,
	} {
		t.Run(name, test)
	}
}

// The setup is lost while it is on. AWS still lets the apps in, and their records
// say so, so no write window may change that, whatever the setting says.
func TestTrustNeededWhenTheSetupIsLost(t *testing.T) {
	for _, on := range []bool{true, false} {
		for _, marked := range []bool{true, false} {
			t.Run(fmt.Sprintf("setting %v, marker %v", on, marked), func(t *testing.T) {
				g := onRig(t)
				if err := os.RemoveAll(filepath.Join(g.dir, keysFolder)); err != nil {
					t.Fatal(err)
				}
				if !marked {
					if err := os.Remove(filepath.Join(g.dir, usedFile)); err != nil {
						t.Fatal(err)
					}
				}
				g.enabled = on
				g.restart()
				if yes, why := g.s.TrustNeeded(tfTestAcct); !yes || !strings.Contains(why, "connection sandbox") || !strings.Contains(why, "Turn off") {
					t.Errorf("%v, %q", yes, why)
				}
				if needed(g.s, "111122223333") {
					t.Error("also for an account that has none")
				}
				if err := g.s.TurnOff("sandbox", "web"); err != nil {
					t.Error(err)
				}
				if yes, why := g.s.TrustNeeded(tfTestAcct); yes {
					t.Errorf("after Turn off: %q", why)
				}
			})
		}
	}
	t.Run("turned off, and one app was left alone", func(t *testing.T) {
		g := onRig(t)
		g.alone = "idle"
		if err := g.s.TurnOff("sandbox", "web"); err != nil || g.records["web/idle"].target.NarrowedBy != permission.PremadeRole {
			t.Fatal(err)
		}
		if yes, why := g.s.TrustNeeded(tfTestAcct); yes {
			t.Errorf("the key is deleted: %q", why)
		}
	})
	t.Run("the apps store cannot be read", func(t *testing.T) {
		g := newRig(t)
		g.rolesErr = errors.New("no store")
		if yes, why := g.s.TrustNeeded(tfTestAcct); yes {
			t.Errorf("never used: %q", why)
		}
		if err := os.WriteFile(filepath.Join(g.dir, usedFile), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if yes, why := g.s.TrustNeeded(tfTestAcct); !yes || !strings.Contains(why, "no store") {
			t.Errorf("with a trace: %v, %q", yes, why)
		}
	})
}

// Turn off could not read the folder, and the person deleted it. A new setup is
// not the one that was to be turned off.
func TestSetUpAfterAnUnfinishedTurnOff(t *testing.T) {
	g := onRig(t)
	folder := filepath.Join(g.dir, keysFolder)
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := g.s.TurnOff("sandbox", "web"); err == nil || g.outcome() != "person" {
		t.Fatalf("%v, the apps get %s", err, g.outcome())
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if v := g.start("sandbox"); v.Phase != PhaseWaiting || !v.MayCheck {
		t.Errorf("%s, may check %v, %q", v.Phase, v.MayCheck, v.Next)
	}
	id := g.state().ID
	g.now = g.now.Add(time.Hour)
	if err := g.s.Recheck(bg); err != nil {
		t.Error(err)
	}
	if st := g.state(); st.ID != id || st.Phase != PhaseWaiting || len(g.secrets()) != 1 {
		t.Errorf("%+v, %d keys", st, len(g.secrets()))
	}
	g.turnOn("sandbox")
}

// The key was deleted, and only writing that failed. That it is not there at the
// next press is no doubt.
func TestTurnOffAgainAfterTheKeyIsDeleted(t *testing.T) {
	for name, damaged := range map[string]bool{"a setup": false, "a damaged one": true} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			id := g.state().ID
			dir := filepath.Join(g.dir, keysFolder, id)
			press := func() error { return g.s.TurnOff("sandbox", "web") }
			if damaged {
				press = func() error { return g.s.TurnOffSetup(id, "web") }
				if err := os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g.after = func(what string) {
				if what == "delete" {
					g.blockState(true)
				}
			}
			err := press()
			g.after = func(string) {}
			if err == nil || len(g.secrets()) != 0 {
				t.Fatalf("the case proves nothing: %v, %d keys", err, len(g.secrets()))
			}
			g.blockState(false)
			if err := press(); err != nil {
				t.Error(err)
			}
			rows := g.rows(ActionOff)
			if !strings.HasSuffix(rows[len(rows)-1].detail, "finished: yes") || g.view("sandbox").Note != "" {
				t.Errorf("%+v, %q", rows, g.view("sandbox").Note)
			}
		})
	}
}

// Who never used this and has the setting off loses no write window to a Keychain
// that fails or is silent: it is not asked. Any trace of a setup, and it is.
func TestTrustNeededWithoutATrace(t *testing.T) {
	onKeychain = true
	defer func() { onKeychain = false }()
	setUp := func(g *rig) { g.start("sandbox") }
	turnedOff := func(g *rig) {
		g.start("sandbox")
		if err := g.s.TurnOff("sandbox", "web"); err != nil {
			g.t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		on     bool
		before func(g *rig)
		asked  bool
		needed bool
	}{
		"off, no trace":       {false, func(*rig) {}, false, false},
		"on, no trace":        {true, func(*rig) {}, true, true},
		"off, a setup folder": {false, setUp, true, true},
		"off, turned off":     {false, turnedOff, true, true},
		"off, turned off, and then the folder is lost": {false, func(g *rig) {
			turnedOff(g)
			if err := os.RemoveAll(filepath.Join(g.dir, keysFolder)); err != nil {
				g.t.Fatal(err)
			}
		}, true, true},
		"off, a damaged folder": {false, func(g *rig) {
			setUp(g)
			if err := os.WriteFile(filepath.Join(g.dir, keysFolder, g.state().ID, stateFile), []byte("{"), 0o600); err != nil {
				g.t.Fatal(err)
			}
		}, true, true},
		"off, the folder is lost, and a record names a role": {false, func(g *rig) {
			setUp(g)
			for _, name := range []string{keysFolder, usedFile} {
				if err := os.RemoveAll(filepath.Join(g.dir, name)); err != nil {
					g.t.Fatal(err)
				}
			}
			r := g.records["web/1cost"]
			r.target.NarrowedBy = permission.PremadeRole
			g.records["web/1cost"] = r
		}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.enabled = true
			c.before(g)
			g.restart()
			g.enabled = c.on
			asked := false
			g.s.d.Keys = newKeychainKeys(g.dir, func(string, ...string) (string, int, error) { asked = true; return "", 36, nil })
			g.s.states.keys = g.s.d.Keys
			if yes, why := g.s.TrustNeeded(tfTestAcct); yes != c.needed || yes != (why != "") {
				t.Errorf("needed %v, %q", yes, why)
			}
			if asked != c.asked {
				t.Errorf("the Keychain was asked: %v", asked)
			}
			asked = false
			if _, err := g.s.Setups(); asked != c.asked || (err != nil) != c.needed {
				t.Errorf("the list: asked %v, %v", asked, err)
			}
		})
	}
}

// The Keychain cannot be asked: that is no "there is no key".
func TestKeychainNotAsked(t *testing.T) {
	onKeychain = true
	defer func() { onKeychain = false }()
	g := onRig(t)
	if err := os.RemoveAll(filepath.Join(g.dir, keysFolder)); err != nil {
		t.Fatal(err)
	}
	g.s.d.Keys = newKeychainKeys(g.dir, func(string, ...string) (string, int, error) { return "", 36, nil })
	if yes, why := g.s.TrustNeeded("111122223333"); !yes || !strings.Contains(why, "Keychain Access") {
		t.Errorf("%v, %q", yes, why)
	}
	if items, err := g.s.Setups(); err == nil || len(items) != 0 {
		t.Errorf("%v, %v", items, err)
	}
	if err := g.s.TurnOffSetup(testID, "web"); err == nil || errors.Is(err, ErrNoSetup) {
		t.Errorf("%v", err)
	}
	err := g.s.TurnOff("sandbox", "web")
	if rows := g.rows(ActionOff); err == nil || !strings.HasSuffix(rows[len(rows)-1].detail, "finished: no") || g.records["web/1cost"].target.NarrowedBy == permission.PremadeRole {
		t.Errorf("%v, %+v", err, rows)
	}
}

// What the weekly check does with a difference that only takes something away,
// and with a file that was applied and not turned on yet.
func TestRecheckLooksTwice(t *testing.T) {
	const week = 8 * 24 * time.Hour
	due := func(t *testing.T) *rig { g := onRig(t); g.now = g.now.Add(week); return g }
	look := func(g *rig, after time.Duration) {
		g.t.Helper()
		g.now = g.now.Add(after)
		if err := g.s.Recheck(bg); err != nil {
			g.t.Error(err)
		}
	}
	t.Run("a new app's file", func(t *testing.T) {
		g := due(t)
		g.app("web", "newapp", reads3, "revoked")
		g.aws.apply(g.view("sandbox").File)
		look(g, 0)
		if g.outcome() == "refused" || g.state().Phase != PhaseOn || !g.state().CheckedAt.Equal(g.now) || g.s.doubt[g.state().ID] {
			t.Errorf("%+v", g.view("sandbox"))
		}
		// Its role has to be the one of the file all the same.
		g.now = g.now.Add(week)
		for arn := range g.aws.trust {
			if strings.Contains(arn, "newapp") {
				g.aws.policies[tfRoleName(arn)] = append(g.aws.policies[tfRoleName(arn)], awsprobe.RolePolicy{ARN: "arn:aws:iam::aws:policy/PowerUserAccess"})
			}
		}
		if look(g, 0); g.state().Phase != PhaseBroken || g.state().MayPass {
			t.Errorf("%+v", g.view("sandbox"))
		}
	})
	t.Run("a file for other reads", func(t *testing.T) {
		g := due(t)
		g.apps[0].Actions = reads5 // the role of three reads goes
		g.aws.apply(g.view("sandbox").File)
		if look(g, 0); g.state().Phase != PhaseOn || !g.state().CheckedAt.Equal(g.now) {
			t.Errorf("%+v", g.view("sandbox"))
		}
	})
	t.Run("a role of nobody's file", func(t *testing.T) {
		g := due(t)
		g.aws.profiles[0].Roles = append(g.aws.profiles[0].Roles, iamARN+"role/more")
		if look(g, 0); g.state().Phase != PhaseBroken || g.state().MayPass {
			t.Errorf("%+v", g.view("sandbox"))
		}
	})
	t.Run("one odd answer", func(t *testing.T) {
		g := due(t)
		had := g.aws.profiles
		g.aws.profiles = nil
		look(g, 0)
		if v := g.view("sandbox"); v.Phase != PhaseOn || g.outcome() != "role" || !strings.Contains(v.CheckLate, "looks again in a few minutes") {
			t.Errorf("%+v", v)
		}
		g.aws.profiles = had
		if look(g, 5*time.Minute); !g.state().CheckedAt.Equal(g.now) || g.view("sandbox").CheckLate != "" {
			t.Errorf("%+v", g.view("sandbox"))
		}
		// The next one, a week later, is the first again.
		g.aws.profiles = nil
		if look(g, week); g.state().Phase != PhaseOn {
			t.Errorf("%+v", g.view("sandbox"))
		}
		g.restart()
		if look(g, 5*time.Minute); g.state().Phase != PhaseOn {
			t.Errorf("a restart begins again: %+v", g.view("sandbox"))
		}
	})
	for name, change := range map[string]func(g *rig){
		"no profile":       func(g *rig) { g.aws.profiles = nil },
		"anchor disabled":  func(g *rig) { g.aws.anchors[0].Enabled = false },
		"no anchor":        func(g *rig) { g.aws.anchors = nil },
		"profile disabled": func(g *rig) { g.aws.profiles[0].Enabled = false },
		"a role is gone":   func(g *rig) { delete(g.aws.trust, g.aws.profiles[0].Roles[0]) },
		"no policies": func(g *rig) {
			g.aws.policies[tfRoleName(g.aws.profiles[0].Roles[0])] = []awsprobe.RolePolicy{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := due(t)
			anchors, profiles, trust, policies := slices.Clone(g.aws.anchors), slices.Clone(g.aws.profiles), maps.Clone(g.aws.trust), maps.Clone(g.aws.policies)
			change(g)
			look(g, 0)
			if g.outcome() != "role" {
				t.Error("one look, and the apps stopped")
			}
			if look(g, time.Minute); g.outcome() != "role" {
				t.Error("a second look at once")
			}
			look(g, 5*time.Minute)
			if v := g.view("sandbox"); v.Phase != PhaseBroken || g.outcome() != "refused" || !strings.Contains(v.Next, "looks again every hour") || len(g.rows(ActionBroken)) != 1 {
				t.Errorf("%+v", v)
			}
			look(g, time.Hour)
			g.restart()
			g.aws.anchors, g.aws.profiles, g.aws.trust, g.aws.policies = anchors, profiles, trust, policies
			look(g, time.Hour)
			if st := g.state(); st.Phase != PhaseOn || st.Broken != "" || st.MayPass || !st.CheckedAt.Equal(g.now) || g.outcome() != "role" || len(g.rows(ActionMended)) != 1 || len(g.rows(ActionBroken)) != 1 {
				t.Errorf("it is over: %+v", g.view("sandbox"))
			}
		})
	}
	for name, change := range map[string]func(g *rig, role string){
		"trust": func(g *rig, role string) {
			g.aws.trust[role] = strings.Replace(g.aws.trust[role], "ArnEquals", "ArnLike", 1)
		},
		"another policy": func(g *rig, role string) {
			g.aws.policies[tfRoleName(role)] = append(g.aws.policies[tfRoleName(role)], awsprobe.RolePolicy{ARN: "arn:aws:iam::aws:policy/PowerUserAccess"})
		},
		"a certificate more": func(g *rig, _ string) { g.aws.anchors[0].Bundle += anotherCert(g.t) },
		"a deny less":        func(g *rig, _ string) { g.aws.policies["agentbox-agent-write"] = nil },
		"longer sessions":    func(g *rig, _ string) { g.aws.profiles[0].Seconds = 3600 },
	} {
		t.Run(name, func(t *testing.T) {
			g := due(t)
			anchors, profiles, trust, policies := slices.Clone(g.aws.anchors), slices.Clone(g.aws.profiles), maps.Clone(g.aws.trust), maps.Clone(g.aws.policies)
			// A role that is gone does not hide it.
			delete(g.aws.trust, g.aws.profiles[0].Roles[0])
			change(g, g.aws.profiles[0].Roles[1])
			look(g, 0)
			if name == "a deny less" { // which is looked at after the roles
				g.aws.trust = trust
				look(g, 5*time.Minute)
			}
			if g.state().Phase != PhaseBroken || g.state().MayPass || g.outcome() != "refused" {
				t.Fatalf("%+v", g.view("sandbox"))
			}
			g.aws.anchors, g.aws.profiles, g.aws.trust, g.aws.policies = anchors, profiles, trust, policies
			if look(g, week); g.state().Phase != PhaseBroken {
				t.Error("it went on without a person")
			}
		})
	}
	t.Run("more is found later", func(t *testing.T) {
		g := due(t)
		g.aws.anchors[0].Enabled = false
		look(g, 0)
		look(g, 5*time.Minute)
		g.aws.anchors[0].Enabled = true
		g.aws.profiles[0].Seconds = 3600
		look(g, time.Hour)
		g.aws.profiles[0].Seconds = sessionSeconds
		if look(g, time.Hour); g.state().Phase != PhaseBroken || g.state().MayPass || !strings.Contains(g.state().Broken, "3600") {
			t.Errorf("%+v", g.state())
		}
		if err := g.s.TurnOff("sandbox", "web"); err != nil {
			t.Error(err)
		}
	})
	t.Run("the apps cannot be read", func(t *testing.T) {
		g := due(t)
		g.appsErr = errors.New("the needs of web/1cost cannot be read")
		if err := g.s.Recheck(bg); err == nil || g.state().Phase != PhaseOn || !strings.Contains(g.view("sandbox").CheckLate, "web/1cost") {
			t.Errorf("%v, %+v", err, g.view("sandbox"))
		}
	})
}

// A Turn on that wrote the approvals and puts them back: a stop at any moment of
// that is finished at the next start, and no app gets a role in between.
func TestStopWhileUndoing(t *testing.T) {
	for _, at := range []string{"before resign", "after resign"} {
		g := newRig(t)
		g.start("sandbox")
		g.aws.apply(g.view("sandbox").File)
		digest := g.mustPass("sandbox").Digest
		g.alone = "idle"
		second := false
		hook := func(prefix string) func(string) {
			return func(what string) {
				if prefix+what == at && g.resigns == map[string]int{"before resign": 1, "after resign": 2}[at] {
					second = true
					panic(crash{})
				}
			}
		}
		g.before, g.after = hook("before "), hook("after ")
		func() {
			defer func() {
				if r := recover(); r != nil && r != any(crash{}) {
					panic(r)
				}
			}()
			_ = g.s.TurnOn(bg, "sandbox", digest, nil, "web")
		}()
		if !second {
			t.Fatalf("it never came to %s", at)
		}
		g.before, g.after = func(string) {}, func(string) {}
		g.restart()
		if v := g.view("sandbox"); !g.state().Undoing || v.Phase != PhaseBroken || !strings.Contains(v.Broken, "putting the approvals back") || strings.Contains(g.outcome(), "role") {
			t.Errorf("%s: %+v; the steps get %s", at, v, g.outcome())
		}
		had := g.records["web/1cost"].target
		if _, _, err := g.s.SignIn("sandbox", "1cost", reads3, &had, false); !errors.Is(err, ErrTurningOn) {
			t.Errorf("%s: a look at the approvals in between: %v", at, err)
		}
		// The apps cannot be written yet: it stays, and is tried again.
		g.resErr = errors.New("the store is locked")
		if err := g.s.Recover(); err == nil || !g.state().Undoing {
			t.Errorf("%s: %v", at, err)
		}
		g.resErr = nil
		if err := g.s.Recover(); err != nil || g.view("sandbox").Phase != PhaseWaiting || g.outcome() != "person" || len(g.rows(ActionRecovered)) != 1 {
			t.Errorf("%s: %v, phase %s, the steps get %s", at, err, g.view("sandbox").Phase, g.outcome())
		}
		g.alone = ""
		g.turnOn("sandbox")
	}
}

// Turn off names an app that has no sign-in to go back to, until it is confirmed.
func TestTurnOffNamesWhoIsLeft(t *testing.T) {
	g := onRig(t)
	g.alone = "idle"
	if err := g.s.TurnOff("sandbox", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.view("sandbox"); v.Phase != PhaseOff || !strings.Contains(v.Note, "idle in the project web") || strings.Contains(v.Note, "1cost") || !strings.Contains(v.Note, "confirm it again") {
		t.Errorf("%s, %q", v.Phase, v.Note)
	}
	g.records["web/idle"] = record{state: permission.Trial, target: ssoTarget("sandbox", g.apps[1].Actions)}
	if v := g.view("sandbox"); v.Note != "" {
		t.Errorf("confirmed again, and still: %q", v.Note)
	}
}

// The login Keychain belongs to who runs the tests: none may keep a key there.
func TestNoTestUsesTheKeychain(t *testing.T) {
	name := "New" + "Keys("
	n := 0
	for _, dir := range []string{".", "../web", "../../cmd/culibox"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*_test.go"))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			n++
			if strings.HasPrefix(string(b), "//go:build awslive\n") {
				continue // never built with the tests: a person runs it, for a setup of their own
			}
			if strings.Contains(string(b), name) && filepath.Base(f) != "keys_other_test.go" || strings.Contains(string(b), "run"+"Security") {
				t.Errorf("%s uses the platform's keys: take NewFileKeys, or the fake Keychain", f)
			}
		}
	}
	if n < 20 {
		t.Errorf("only %d files were read", n)
	}
}

// The state is lost and there is no key: on macOS the data folder may have moved,
// and the key is under its old name. So it is no "never set up", and Turn off
// says that a copy may be left.
func TestStateAndKeyLost(t *testing.T) {
	g := onRig(t)
	id := g.state().ID
	if err := errors.Join(g.keys().Delete(id), os.Remove(filepath.Join(g.dir, keysFolder, id, stateFile))); err != nil {
		t.Fatal(err)
	}
	g.restart()
	if items, err := g.s.Setups(); err != nil || len(items) != 1 || items[0].Connection != "sandbox" || !needed(g.s, tfTestAcct) {
		t.Errorf("%v, %+v", err, items)
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.view("sandbox"); v.Phase != PhaseOff || v.Note != noKeyNote || g.outcome() != "person" {
		t.Errorf("%+v", v)
	}
	if v := g.start("sandbox"); v.Note != "" {
		t.Errorf("%q", v.Note)
	}
	if err := g.s.TurnOff("sandbox", "web"); err != nil || g.view("sandbox").Note != "" {
		t.Errorf("%v, %q", err, g.view("sandbox").Note)
	}
}

// Two setups on one Keychain, and the folder of one is gone. The Keychain gives
// the item of the other, so the lost one is not seen, and Turn off must not say
// that it is finished.
func TestLostBesideAnotherOnTheKeychain(t *testing.T) {
	onKeychain = true
	defer func() { onKeychain = false }()
	g := onRig(t)
	g.conns = append(g.conns, sandbox("other"))
	g.app("web", "2nd", reads3, permission.Approved)
	g.records["web/2nd"] = record{state: permission.Approved, target: ssoTarget("other", reads3)}
	g.start("other")
	g.turnOn("other")
	seen, err := g.keys().Any()
	if err != nil {
		t.Fatal(err)
	}
	list, _, err := g.s.states.load()
	if err != nil || len(list) != 2 {
		t.Fatal(err, list)
	}
	gone := list[0]
	if gone.ID == seen {
		gone = list[1]
	}
	if err := os.RemoveAll(filepath.Join(g.dir, keysFolder, gone.ID)); err != nil {
		t.Fatal(err)
	}
	g.restart()
	err = g.s.TurnOff(gone.Connection, "web")
	if err == nil || !strings.Contains(err.Error(), "may still be in the Keychain") || !strings.Contains(err.Error(), "disable the trust anchor") {
		t.Errorf("%v", err)
	}
	rows := g.rows(ActionOff)
	if len(rows) != 1 || strings.Contains(rows[0].detail, "yes") || len(g.secrets()) != 2 {
		t.Errorf("%+v, %d keys", rows, len(g.secrets()))
	}
	for range 2 {
		if v := g.view(gone.Connection); v.Phase != PhaseOff || v.Note != noKeyNote {
			t.Errorf("phase %s, note %q", v.Phase, v.Note)
		}
		if err := g.s.TurnOff(gone.Connection, "web"); err != nil { // pressing again mends nothing
			t.Error(err)
		}
	}
	for _, st := range list {
		if v := g.view(st.Connection); st.ID == seen && v.Phase != PhaseOn {
			t.Errorf("the other setup shows %s, %q", v.Phase, v.Broken)
		}
	}
}

// Neither the connection nor the key of a damaged setup is known.
func TestTurnOffSetupWithoutNameAndKey(t *testing.T) {
	g := onRig(t)
	id := g.state().ID
	dir := filepath.Join(g.dir, keysFolder, id)
	if err := errors.Join(g.keys().Delete(id), os.Remove(filepath.Join(dir, nameFile)), os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0o600)); err != nil {
		t.Fatal(err)
	}
	g.restart()
	err := g.s.TurnOffSetup(id, "web")
	if rows := g.rows(ActionOff); err == nil || err.Error() != noKeyNote || !strings.HasSuffix(rows[0].detail, copyMayBeLeft) {
		t.Errorf("%v, %+v", err, rows)
	}
	if items, err := g.s.Setups(); err != nil || len(items) != 0 {
		t.Errorf("%v, %+v", err, items)
	}
}

// An app whose project is gone is named, and stops nobody else.
func TestProjectGone(t *testing.T) {
	g := onRig(t)
	g.apps[1].Gone = true // idle
	if v := g.view("sandbox"); v.AppsError != "" || len(v.Apps) != 1 || !strings.Contains(v.AppsGone, "idle in the project web") || strings.Contains(v.File, "app-idle") || strings.Contains(v.AppsGone, "1cost") {
		t.Errorf("%q, %q, %+v", v.AppsError, v.AppsGone, v.Apps)
	}
	// Its role, which was approved, may be there and may be gone.
	for _, apply := range []bool{false, true} {
		if apply {
			g.aws.apply(g.view("sandbox").File)
		}
		g.now = g.now.Add(8 * 24 * time.Hour)
		if err := g.s.Recheck(bg); err != nil || !g.state().CheckedAt.Equal(g.now) || g.state().Phase != PhaseOn {
			t.Errorf("applied %v: %v, %+v", apply, err, g.view("sandbox"))
		}
	}
	g.turnOn("sandbox")
	// What was applied is still compared.
	for arn := range g.aws.trust {
		g.aws.policies[tfRoleName(arn)] = append(g.aws.policies[tfRoleName(arn)], awsprobe.RolePolicy{ARN: "arn:aws:iam::aws:policy/PowerUserAccess"})
	}
	g.now = g.now.Add(8 * 24 * time.Hour)
	if err := g.s.Recheck(bg); err != nil || g.state().Phase != PhaseBroken {
		t.Errorf("%v, %+v", err, g.view("sandbox"))
	}
}

// The audit row of a Turn on that could not be undone says what is left.
func TestAuditOfAFailedUndo(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	digest := g.mustPass("sandbox").Digest
	g.alone = "idle"
	g.after = func(what string) {
		if what == "resign" { // the approvals are written; from now on none can be
			g.resErr = errors.New("the store is locked")
		}
	}
	if err := g.s.TurnOn(bg, "sandbox", digest, nil, "web"); err == nil || !strings.Contains(err.Error(), "the store is locked") {
		t.Errorf("%v", err)
	}
	says := func(n int, actor string) {
		t.Helper()
		rows := g.rows(ActionOnUndone)
		if len(rows) != n || rows[n-1].actor != actor || !strings.Contains(rows[n-1].detail, "not finished") || strings.Contains(rows[n-1].detail, "as they were") {
			t.Errorf("%+v", rows)
		}
	}
	says(1, "web")
	if err := g.s.Recover(); err == nil {
		t.Error("it says that all is put back")
	}
	says(2, recoverActor)
	g.after, g.resErr = func(string) {}, nil
	if err := g.s.Recover(); err != nil || len(g.rows(ActionRecovered)) != 1 || g.outcome() != "person" {
		t.Errorf("%v; the steps get %s", err, g.outcome())
	}

	// The approvals were never written, only the state could not be put back.
	g = newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	digest = g.mustPass("sandbox").Digest
	g.resErr = errors.New("the store is locked")
	g.before = func(what string) { g.blockState(what == "resign") }
	_ = g.s.TurnOn(bg, "sandbox", digest, nil, "web")
	if rows := g.rows(ActionOnUndone); len(rows) != 1 || !strings.Contains(rows[0].detail, "as they were") || !strings.Contains(rows[0].detail, "not finished") {
		t.Errorf("%+v", rows)
	}
}

// The page offers a check where one can help, and what to do next never asks for
// one anywhere else.
func TestMayCheck(t *testing.T) {
	change := func(f func(st *State)) func(g *rig) {
		return func(g *rig) {
			st := g.state()
			f(&st)
			if err := g.s.states.write(st); err != nil {
				g.t.Fatal(err)
			}
		}
	}
	stop := change(func(st *State) { st.Phase, st.Broken = PhaseBroken, "why" }) // by the weekly check
	wait := change(func(st *State) { st.Phase, st.Applied = PhaseWaiting, nil })
	setting := func(g *rig) { g.enabled = false }
	key := func(g *rig) {
		if err := g.keys().Delete(g.state().ID); err != nil {
			g.t.Fatal(err)
		}
	}
	ended := func(g *rig) { g.now = g.state().NotAfter }
	region := func(g *rig) { g.conns[0].Region = "us-east-1" }
	unread := func(g *rig) { g.appsErr = errors.New("the needs of web/1cost cannot be read") }
	none := func(g *rig) { g.apps = nil }
	damaged := func(g *rig) {
		if err := os.WriteFile(filepath.Join(g.dir, keysFolder, g.state().ID, stateFile), []byte("{"), 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
	open := func(g *rig) { // a key that others can read is not used
		if err := os.Chmod(filepath.Join(g.dir, keysFolder, g.state().ID, keyFile), 0o644); err != nil {
			g.t.Fatal(err)
		}
	}
	type do = []func(g *rig)
	for name, c := range map[string]struct {
		change do
		phase  Phase
		next   string
		may    bool
	}{
		"on":                               {nil, PhaseOn, "", true},
		"on, an app is not covered":        {do{func(g *rig) { g.app("web", "newapp", reads3, permission.Trial) }}, PhaseOn, "press Check and Turn on", true},
		"on, and no app is left":           {do{none}, PhaseOn, "", false},
		"on, and the apps are unreadable":  {do{unread}, PhaseOn, "Turn off works", false},
		"waiting":                          {do{wait}, PhaseWaiting, "then press Check", true},
		"waiting, and the setting is off":  {do{wait, setting}, PhaseWaiting, "switched off", false},
		"waiting, and the key is gone":     {do{wait, key}, PhaseWaiting, "Press Turn off, then Set up", false},
		"waiting, the certificate ended":   {do{wait, ended}, PhaseWaiting, "Press Turn off, then Set up", false},
		"waiting, another region":          {do{wait, region}, PhaseWaiting, "Press Turn off, then Set up", false},
		"waiting, and no app is left":      {do{wait, none}, PhaseWaiting, "Turn on an app", false},
		"stopped":                          {do{stop}, PhaseBroken, "Press Check", true},
		"stopped, and it may pass":         {do{stop, change(func(st *State) { st.MayPass = true })}, PhaseBroken, "press Check", true},
		"stopped, and no app is left":      {do{stop, none}, PhaseBroken, "Turn on an app that uses this connection first, or press Turn off", false},
		"stopped, the apps are unreadable": {do{stop, unread}, PhaseBroken, "or press Turn off", false},
		"the connection was changed":       {do{func(g *rig) { g.conns[0].Elevate = nil }}, PhaseBroken, "Press Check", true},
		"the setting is off":               {do{setting}, PhaseBroken, "setting apps_unattended on again, or press Turn off", false},
		"the setting is off, and stopped":  {do{stop, setting}, PhaseBroken, "setting apps_unattended on again, or press Turn off", false},
		"the key is gone":                  {do{key}, PhaseBroken, "Press Turn off, then Set up", false},
		"the key is gone, and stopped":     {do{stop, key}, PhaseBroken, "Press Turn off, then Set up", false},
		"the certificate ended":            {do{ended}, PhaseBroken, "Press Turn off, then Set up", false},
		"waiting, the key is unusable":     {do{wait, open}, PhaseWaiting, "Correct that first, or press Turn off", false},
		"stopped, the key is unusable":     {do{stop, open}, PhaseBroken, "Correct that first, or press Turn off", false},
		"another region":                   {do{region}, PhaseBroken, "Press Turn off, then Set up", false},
		"damaged":                          {do{damaged}, PhaseBroken, "Press Turn off", false},
		"turning on is not finished":       {do{change(func(st *State) { before := *st; st.Phase, st.Before = PhaseTurningOn, &before })}, PhaseTurningOn, "press Check and Turn on", true},
		"turning on is not undone": {do{change(func(st *State) { before := *st; st.Phase, st.Before, st.Undoing = PhaseTurningOn, &before, true })},
			PhaseBroken, "Press Check", true},
		"turning off is not finished": {do{change(func(st *State) { st.Phase, st.TurningOff = PhaseBroken, true })},
			PhaseBroken, "Press Turn off", false},
		"off": {do{func(g *rig) {
			if err := g.s.TurnOff("sandbox", "web"); err != nil {
				g.t.Fatal(err)
			}
		}}, PhaseOff, "Set up", false},
	} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			for _, f := range c.change {
				f(g)
			}
			v := g.view("sandbox")
			if v.Phase != c.phase || v.MayCheck != c.may || !strings.Contains(v.Next, c.next) || c.next == "" && v.Next != "" {
				t.Errorf("phase %s, may check %v, %q", v.Phase, v.MayCheck, v.Next)
			}
			if !v.MayCheck && strings.Contains(v.Next, "ress Check") {
				t.Errorf("it asks for a check that is not offered: %q", v.Next)
			}
			if b, _ := json.Marshal(v); !strings.Contains(string(b), fmt.Sprintf(`"may_check":%v`, c.may)) {
				t.Errorf("the page does not get it: %s", b)
			}
			if _, err := g.s.Check(bg, "sandbox", ""); (err == nil) != c.may {
				t.Errorf("a check answers %v", err)
			}
		})
	}
}

// The last write of a Turn on failed: the apps run, and nobody is pressing any
// more. It is not "being turned on" for ever: a check helps, and so does the
// next look, which must not leave out what is new in AWS.
func TestTurnOnNotFinished(t *testing.T) {
	cut := func(t *testing.T) *rig {
		g := newRig(t)
		g.start("sandbox")
		g.aws.apply(g.view("sandbox").File)
		digest := g.mustPass("sandbox").Digest
		var during View
		g.before = func(what string) {
			if what == "resign" {
				during = g.view("sandbox")
				if err := g.s.Recheck(bg); err != nil { // it does not wait for the press either
					t.Error(err)
				}
			}
		}
		g.after = func(what string) {
			if what == "resign" {
				g.blockState(true)
			}
		}
		err := g.s.TurnOn(bg, "sandbox", digest, nil, "web")
		g.before, g.after = func(string) {}, func(string) {}
		g.blockState(false)
		if err == nil || g.state().Phase != PhaseTurningOn || g.outcome() != "role" {
			t.Fatalf("the case proves nothing: %v, %s, %s", err, g.state().Phase, g.outcome())
		}
		if during.Phase != PhaseTurningOn || during.MayCheck || !strings.Contains(during.Next, "Wait a moment") {
			t.Errorf("while the press runs: %s, may check %v, %q", during.Phase, during.MayCheck, during.Next)
		}
		if v := g.view("sandbox"); !v.MayCheck || !strings.Contains(v.Next, "press Check and Turn on") || strings.Contains(v.Next, "Wait") {
			t.Errorf("after the press: may check %v, %q", v.MayCheck, v.Next)
		}
		return g
	}
	t.Run("a person", func(t *testing.T) {
		g := cut(t)
		if err := g.s.TurnOn(bg, "sandbox", g.mustPass("sandbox").Digest, nil, "web"); err != nil || g.state().Phase != PhaseOn {
			t.Errorf("%v, %s", err, g.state().Phase)
		}
	})
	t.Run("the next look", func(t *testing.T) {
		g := cut(t)
		if err := g.s.Recheck(bg); err != nil || g.state().Phase != PhaseOn || g.outcome() != "role" {
			t.Errorf("%v, %s", err, g.state().Phase)
		}
	})
	t.Run("a second certificate", func(t *testing.T) {
		g := cut(t)
		g.aws.anchors = append(g.aws.anchors, TrustAnchor{ARN: g.aws.arn("trust-anchor"), Name: "copy", Enabled: true, Bundle: g.aws.anchors[0].Bundle})
		g.now = g.now.Add(8 * 24 * time.Hour)
		if err := g.s.Recheck(bg); err != nil || g.state().Phase != PhaseBroken || !strings.Contains(g.state().Broken, "accepts CuliBox's certificate") {
			t.Errorf("%v, %s, %q", err, g.state().Phase, g.state().Broken)
		}
	})
}

// Turn off while nothing can be written: the apps stay stopped, and it is
// finished as soon as it can be. No Turn on from before comes back.
func TestTurnOffThatCouldNotBeWritten(t *testing.T) {
	no := errors.New("no space left")
	for name, c := range map[string]struct {
		cut  bool // the last write of the Turn on before it failed too
		with func(g *rig)
	}{
		"on":                               {false, func(*rig) {}},
		"turning on":                       {true, func(*rig) {}},
		"turning on, the approvals stay":   {true, func(g *rig) { g.resErr = no }},
		"turning on, and then the setting": {true, func(g *rig) { g.resErr, g.enabled = no, false }},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.start("sandbox")
			g.aws.apply(g.view("sandbox").File)
			g.after = func(what string) {
				if what == "resign" {
					g.blockState(c.cut)
				}
			}
			digest := g.mustPass("sandbox").Digest
			if err := g.s.TurnOn(bg, "sandbox", digest, nil, "web"); (err != nil) != c.cut || g.outcome() != "role" {
				t.Fatal(err, g.outcome())
			}
			g.after = func(string) {}
			g.blockState(true)
			g.keyErr = no
			c.with(g)
			if err := g.s.TurnOff("sandbox", "web"); err == nil || !strings.Contains(err.Error(), "after a restart") || !strings.Contains(err.Error(), "disable the trust anchor") {
				t.Errorf("the person is not told what can happen: %v", err)
			}
			look := func(after time.Duration) error {
				g.now = g.now.Add(after)
				return g.s.Recheck(bg)
			}
			for range 3 { // nothing can be written yet
				if err := look(time.Hour); err == nil {
					t.Error("the look says nothing")
				}
				if got := g.outcome(); strings.Contains(got, "role") || len(g.rows(ActionRecovered)) != 0 {
					t.Fatalf("the apps get %s, %+v", got, g.rows(ActionRecovered))
				}
			}
			if n := len(g.rows(ActionOff)); n != 1 {
				t.Errorf("%d rows for one press", n)
			}
			g.blockState(false)
			if st, _, err := g.s.settled("sandbox"); err != nil || c.cut && st.Phase != PhaseTurningOn {
				t.Errorf("a Turn on was finished or undone before the Turn off: %s, %v", st.Phase, err)
			}
			g.keyErr, g.resErr = nil, nil
			if err := look(5 * time.Minute); err != nil {
				t.Error(err)
			}
			g.enabled = true
			for _, when := range []string{"after the look", "after a restart"} {
				if v := g.view("sandbox"); v.Phase != PhaseOff || g.outcome() != "person" || len(g.secrets()) != 0 || len(g.rows(ActionRecovered)) != 0 {
					t.Errorf("%s: %s, the apps get %s, %d keys, %+v", when, v.Phase, g.outcome(), len(g.secrets()), g.rows(ActionRecovered))
				}
				g.restart()
				if err := g.s.Recover(); err != nil {
					t.Error(err)
				}
			}
			if rows := g.rows(ActionOff); !strings.HasSuffix(rows[len(rows)-1].detail, "finished: yes") {
				t.Errorf("%+v", rows)
			}
		})
	}
}

// It was on, and a Turn on that accepts something new was refused, or its last
// write failed. The state in between is all that is on the disk.
func TestRepeatedTurnOnNotWritten(t *testing.T) {
	for name, c := range map[string]struct {
		refused, restart, reads bool
		accepted                bool // at the end
	}{
		"refused":                               {true, false, false, false},
		"refused, a restart":                    {true, true, false, false},
		"refused, an app has more reads":        {true, false, true, false},
		"refused, more reads, a restart":        {true, true, true, false},
		"the last write":                        {false, false, false, true},
		"the last write, more reads":            {false, false, true, true},
		"the last write, a restart":             {false, true, false, false},
		"the last write, more reads, a restart": {false, true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			g.aws.anchors = append(g.aws.anchors, TrustAnchor{ARN: g.aws.arn("trust-anchor"), Name: "copy", Enabled: true, Bundle: g.aws.anchors[0].Bundle})
			if c.reads { // confirmed by a person, so its record names the new role before the press
				had := g.records["web/1cost"].target
				g.apps[0].Actions = reads5
				g.records["web/1cost"] = record{permission.Approved, g.s.RoleFor("sandbox", "1cost", reads5, &had), 0}
				g.aws.apply(g.view("sandbox").File)
			}
			was, got := fmt.Sprintf("%+v", g.state()), g.outcome()
			digest := g.mustPass("sandbox").Digest
			if digest == g.state().Digest {
				t.Fatal("nothing new to accept")
			}
			g.before = func(what string) {
				if what == "window" && c.refused && g.state().Phase == PhaseTurningOn {
					g.window = true
					g.blockState(true)
				}
			}
			g.after = func(what string) {
				if what == "resign" {
					g.blockState(true)
				}
			}
			err := g.s.TurnOn(bg, "sandbox", digest, nil, "web")
			g.before, g.after, g.window = func(string) {}, func(string) {}, false
			if err == nil || c.refused != errors.Is(err, ErrWindowOpen) || g.state().Phase != PhaseTurningOn {
				t.Fatalf("the case proves nothing: %v, %s", err, g.state().Phase)
			}
			if c.refused && g.outcome() != "refused" {
				t.Errorf("a refused Turn on, and the apps get %s", g.outcome())
			}
			if c.restart {
				g.blockState(false)
				g.restart()
				if err := g.s.Recover(); err != nil {
					t.Error(err)
				}
			} else {
				g.now = g.now.Add(time.Hour)
				if err := g.s.Recheck(bg); err == nil || g.state().Phase != PhaseTurningOn {
					t.Errorf("nothing can be written: %v, %s", err, g.state().Phase)
				}
				g.blockState(false)
				g.now = g.now.Add(time.Hour)
				if err := g.s.Recheck(bg); err != nil {
					t.Error(err)
				}
			}
			st := g.state()
			if c.accepted {
				if st.Phase != PhaseOn || st.Digest != digest || g.outcome() != "role" {
					t.Errorf("not finished: %s, the apps get %s", st.Phase, g.outcome())
				}
				return
			}
			if fmt.Sprintf("%+v", st) != was || g.outcome() != got {
				t.Errorf("not as before: %+v\nwas %s\nthe apps get %s, before %s", st, was, g.outcome(), got)
			}
			if rows := g.rows(ActionRecovered); len(rows) != 1 || !strings.Contains(rows[0].detail, "undone") {
				t.Errorf("%+v", rows)
			}
		})
	}
}

// Turned off after a Turn on that was not finished, and restarted before any of
// it could be written. The approvals, which are kept elsewhere, say that it is off.
func TestTurnOffNotWrittenThenRestart(t *testing.T) {
	for name, repeated := range map[string]bool{"the first Turn on": false, "a repeated one": true} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.start("sandbox")
			g.aws.apply(g.view("sandbox").File)
			if repeated {
				g.turnOn("sandbox")
				g.aws.anchors = append(g.aws.anchors, TrustAnchor{ARN: g.aws.arn("trust-anchor"), Name: "copy", Enabled: true, Bundle: g.aws.anchors[0].Bundle})
			}
			digest := g.mustPass("sandbox").Digest
			g.after = func(what string) {
				if what == "resign" {
					g.blockState(true)
				}
			}
			if err := g.s.TurnOn(bg, "sandbox", digest, nil, "web"); err == nil {
				t.Fatal("the last write went well")
			}
			g.after = func(string) {}
			g.keyErr = errors.New("no")
			if err := g.s.TurnOff("sandbox", "web"); err == nil || g.outcome() != "person" {
				t.Fatalf("%v, the apps get %s", err, g.outcome())
			}
			g.keyErr = nil
			g.blockState(false)
			g.restart()
			if err := g.s.Recover(); err != nil {
				t.Error(err)
			}
			if err := g.s.Recheck(bg); err != nil {
				t.Error(err)
			}
			want := PhaseWaiting // it was never on, and nothing is approved on it
			if repeated {
				want = PhaseOff
			}
			if v := g.view("sandbox"); v.Phase != want || g.outcome() != "person" {
				t.Errorf("%s, the apps get %s", v.Phase, g.outcome())
			}
		})
	}
}

// AWS may list the anchors in any order.
func TestDigestHasNoOrder(t *testing.T) {
	g := onRig(t)
	for _, name := range []string{"copy", "again"} {
		g.aws.anchors = append(g.aws.anchors, TrustAnchor{ARN: g.aws.arn("trust-anchor"), Name: name, Enabled: true, Bundle: g.aws.anchors[0].Bundle})
	}
	first := g.mustPass("sandbox")
	slices.Reverse(g.aws.anchors)
	if second := g.mustPass("sandbox"); second.Digest != first.Digest || !slices.Equal(second.Notes, first.Notes) || len(first.Notes) < 2 {
		t.Errorf("%q\n%q", first.Notes, second.Notes)
	}
}

// The Keychain may take its time to answer, or never do it. The apps stop before
// it is asked, and it is only asked where that can tell something.
func TestTurnOffStopsBeforeTheKeychain(t *testing.T) {
	for name, c := range map[string]struct {
		press func(g *rig, id string) error
		lost  bool
	}{
		"a connection":      {func(g *rig, _ string) error { return g.s.TurnOff("sandbox", "web") }, false},
		"a setup":           {func(g *rig, id string) error { return g.s.TurnOffSetup(id, "web") }, false},
		"a setup, no state": {func(g *rig, _ string) error { return g.s.TurnOff("sandbox", "web") }, true},
	} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			id := g.state().ID
			if c.lost {
				if err := os.RemoveAll(filepath.Join(g.dir, keysFolder, id)); err != nil {
					t.Fatal(err)
				}
				g.restart()
			}
			asked := 0
			g.before = func(what string) {
				if what != "any" && what != "delete" {
					return
				}
				if what == "any" {
					asked++
				}
				if got := g.outcome(); got == "role" {
					t.Errorf("%s: the apps still get their roles", what)
				}
				if !g.s.isStopping("sandbox") {
					t.Errorf("%s: not stopping yet", what)
				}
			}
			if err := c.press(g, id); err != nil {
				t.Error(err)
			}
			if (asked > 0) != c.lost {
				t.Errorf("the Keychain was asked for any key %d times", asked)
			}
		})
	}
	g := onRig(t)
	stopped := g.state()
	stopped.Phase, stopped.Broken = PhaseBroken, "why"
	for _, what := range []string{"on", "stopped"} {
		g.loads.Store(0)
		if g.view("sandbox"); g.loads.Load() != 1 {
			t.Errorf("%s: a view asks for the key %d times", what, g.loads.Load())
		}
		if err := g.s.states.write(stopped); err != nil {
			t.Fatal(err)
		}
	}
}

// A report names the apps and the file that its digest is made of, so what the
// page draws is what Turn on approves.
func TestReportNamesWhatTheDigestCovers(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	names := func(what string, r Report, want ...string) {
		t.Helper()
		var got []string
		for _, a := range r.Apps {
			got = append(got, a.Project+"/"+a.App)
			if len(a.Actions) == 0 {
				t.Errorf("%s: %s without its actions", what, a.App)
			}
		}
		if !slices.Equal(got, want) || r.File == "" || r.File != g.view("sandbox").File {
			t.Errorf("%s: apps %q, want %q, the file of now %v", what, got, want, r.File == g.view("sandbox").File)
		}
	}
	names("nothing is applied", g.check("sandbox"), "web/1cost", "web/idle")
	bad, err := g.s.Check(bg, "sandbox", "not an output")
	if err != nil || bad.OK {
		t.Fatalf("%+v, %v", bad, err)
	}
	names("a wrong output", bad, "web/1cost", "web/idle")
	g.aws.apply(g.view("sandbox").File)
	first := g.mustPass("sandbox")
	names("passed", first, "web/1cost", "web/idle")
	if b, _ := json.Marshal(first); !strings.Contains(string(b), `"apps":[{"project":"web","app":"1cost"`) || !strings.Contains(string(b), `"file":"`) {
		t.Errorf("%s", b)
	}

	seen := g.view("sandbox") // the page draws this, then an app comes
	g.app("web", "newapp", reads3, permission.Trial)
	g.aws.apply(g.view("sandbox").File)
	second := g.mustPass("sandbox")
	names("an app came", second, "web/1cost", "web/idle", "web/newapp")
	if second.Digest == first.Digest || second.File == seen.File {
		t.Error("one more app, and the digest or the file is the same")
	}
	// The same actions in another project: the roles and the file stay.
	g.app("shop", "1cost", reads3, permission.Trial)
	var not *NotReadyError
	if err := g.s.TurnOn(bg, "sandbox", second.Digest, nil, "web"); !errors.As(err, &not) || not.Report.Digest == second.Digest {
		t.Fatalf("want a refusal with the new list, got %v", err)
	}
	names("the refused Turn on", not.Report, "shop/1cost", "web/1cost", "web/idle", "web/newapp")

	// An app that comes while Turn on checks is in neither.
	n := 0
	g.after = func(what string) {
		if n++; what == "audit "+ActionTest && n == 1 {
			g.app("shop", "idle", reads3, permission.Trial)
		}
	}
	shown := not.Report
	if err := g.s.TurnOn(bg, "sandbox", shown.Digest, nil, "web"); !errors.As(err, &not) || g.resigns != 0 {
		t.Fatalf("an app came while it was checked: %v", err)
	}
	if not.Report.Digest != shown.Digest || fmt.Sprint(not.Report.Apps) != fmt.Sprint(shown.Apps) {
		t.Errorf("the digest and the list are not of one moment: %+v", not.Report.Apps)
	}
}

// A person's check that finds all as approved is as good as the weekly one.
func TestCheckCountsAsTheWeeklyLook(t *testing.T) {
	g := onRig(t)
	was := g.state()
	g.now = g.now.Add(8 * 24 * time.Hour)
	g.aws.deny["anchor"] = errDenied
	if err := g.s.Recheck(bg); err == nil || g.view("sandbox").CheckLate == "" {
		t.Fatalf("%v: the case proves nothing", err)
	}
	same := func(what string) {
		t.Helper()
		if v := g.view("sandbox"); fmt.Sprintf("%+v", g.state()) != fmt.Sprintf("%+v", was) || !strings.Contains(v.CheckLate, "ReadOnlyAccess") {
			t.Errorf("%s: %+v, %q", what, g.state(), v.CheckLate)
		}
	}
	g.aws.deny = map[string]error{}
	g.aws.anchors[0].Enabled = false
	g.check("sandbox")
	same("a check that fails")
	g.aws.anchors[0].Enabled = true
	doc := g.aws.policies
	g.aws.policies = map[string][]awsprobe.RolePolicy{}
	for name, p := range doc {
		g.aws.policies[name] = slices.Clone(p)
	}
	onlyFromIs(g, `"203.0.113.7/32"`)
	g.mustPass("sandbox")
	same("a check that differs")
	g.aws.policies = doc
	g.mustPass("sandbox")
	if st := g.state(); !st.CheckedAt.Equal(g.now) || g.view("sandbox").CheckLate != "" {
		t.Errorf("checked %s, %q", st.CheckedAt, g.view("sandbox").CheckLate)
	}
	was.CheckedAt = g.now
	if fmt.Sprintf("%+v", g.state()) != fmt.Sprintf("%+v", was) {
		t.Errorf("more changed than the time: %+v", g.state())
	}
}

// The report says whether Turn on would do something on a setup that is on.
func TestReportChanged(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	if r := g.check("sandbox"); r.OK || r.Changed {
		t.Errorf("nothing is applied: %+v", r)
	}
	g.aws.apply(g.view("sandbox").File)
	if g.mustPass("sandbox").Changed {
		t.Error("changed, and it was never on")
	}
	g.turnOn("sandbox")
	r := g.mustPass("sandbox")
	if b, err := json.Marshal(r); r.Changed || err != nil || !strings.Contains(string(b), `"changed":false`) {
		t.Errorf("nothing changed: %s, %v", b, err)
	}
	onlyFromIs(g, `"203.0.113.7/32"`)
	if r = g.mustPass("sandbox"); !r.Changed {
		t.Error("only_from changed, and the report does not say so")
	}
	if err := g.s.TurnOn(bg, "sandbox", r.Digest, nil, "web"); err != nil || len(g.rows(ActionOn)) != 2 {
		t.Errorf("%v, %+v", err, g.rows(ActionOn))
	}
	if g.mustPass("sandbox").Changed {
		t.Error("it was accepted, and is still a change")
	}
	for _, after := range []time.Duration{8 * 24 * time.Hour, 5 * time.Minute} {
		g.now = g.now.Add(after)
		if err := g.s.Recheck(bg); err != nil || g.state().Phase != PhaseOn {
			t.Errorf("%v, %s", err, g.state().Broken)
		}
	}
	g.aws.anchors[0].Enabled = false
	if r := g.check("sandbox"); r.OK || r.Changed {
		t.Errorf("a check that fails is nothing to turn on: %+v", r)
	}
	g.aws.anchors[0].Enabled = true
	if err := g.s.TurnOff("sandbox", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.Check(bg, "sandbox", ""); !errors.Is(err, ErrNotSetUp) {
		t.Errorf("off: %v", err)
	}
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	if g.mustPass("sandbox").Changed {
		t.Error("changed, and it is off")
	}
}

// A check that fails says whether the weekly look would stop the apps for it.
// Each case is held against what that look then does.
func TestReportStops(t *testing.T) {
	down := func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	for name, c := range map[string]struct {
		change func(g *rig)
		pasted string
		step   string
		stops  bool
	}{
		"nobody is signed in":      {change: func(g *rig) { g.signedIn = false }, step: StepSignIn},
		"what was pasted is wrong": {change: func(*rig) {}, pasted: "x", step: StepAnchor},
		"the anchor is gone":       {change: func(g *rig) { g.aws.anchors = nil }, step: StepAnchor, stops: true},
		"the anchor is disabled":   {change: func(g *rig) { g.aws.anchors[0].Enabled = false }, step: StepAnchor, stops: true},
		"a second certificate":     {change: func(g *rig) { g.aws.anchors[0].Bundle += anotherCert(g.t) }, step: StepAnchor, stops: true},
		"the anchors are refused":  {change: func(g *rig) { g.aws.deny["anchors"], g.aws.deny["anchor"] = errDenied, errDenied }, step: StepAnchor},
		"a read took too long":     {change: func(g *rig) { g.aws.deny["profiles"] = context.DeadlineExceeded }, step: StepProfile},
		"another role in the profile": {change: func(g *rig) {
			g.aws.profiles[0].Roles = append(g.aws.profiles[0].Roles, iamARN+"role/more")
		}, step: StepProfile, stops: true},
		"a role with more reads": {change: func(g *rig) {
			_, n := appRoleOf(g, "1cost")
			g.aws.policies[n] = append(g.aws.policies[n], awsprobe.RolePolicy{ARN: "arn:aws:iam::aws:policy/PowerUserAccess"})
		}, step: StepRoles, stops: true},
		"a role is refused": {change: func(g *rig) {
			_, n := appRoleOf(g, "1cost")
			g.aws.deny[n] = errDenied
		}, step: StepRoles},
		"a role that carries the boundary": {change: func(g *rig) { g.aws.managed[boundARN], g.aws.bounded[boundARN] = oldBoundary, true }, step: StepWindows, stops: true},
		// The weekly look takes the applied file and the current one.
		"a new file that is not applied": {change: func(g *rig) { g.app("web", "newapp", reads3, "revoked") }, step: StepRoles},
		"a new file, and the anchor is disabled": {change: func(g *rig) {
			g.app("web", "newapp", reads3, "revoked")
			g.aws.anchors[0].Enabled = false
		}, step: StepAnchor, stops: true},
		// It opens no session.
		"no audit row for the sessions": {change: func(g *rig) { g.auditErr = errors.New("disk full") }, step: StepSessions},
		"no session can be opened":      {change: func(g *rig) { g.served = down }, step: StepSessions},
		"a session, and a role without a pin": {change: func(g *rig) {
			g.served = down
			g.aws.profiles = append(g.aws.profiles, Profile{ARN: g.aws.arn("profile"), Name: "ci", Roles: []string{iamARN + "role/ci"}})
		}, step: StepSessions, stops: true},
	} {
		t.Run(name, func(t *testing.T) {
			g := onRig(t)
			c.change(g)
			rep, err := g.s.Check(bg, "sandbox", c.pasted)
			if err != nil || rep.OK || rep.Steps[len(rep.Steps)-1].Name != c.step {
				t.Fatalf("%v, %+v: the case proves nothing", err, rep.Steps)
			}
			if b, err := json.Marshal(rep); rep.Stops != c.stops || err != nil || !strings.Contains(string(b), fmt.Sprintf(`"stops":%v`, c.stops)) {
				t.Errorf("%s, %v", b, err)
			}
			if g.state().Phase != PhaseOn {
				t.Error("the check itself stopped the apps")
			}
			g.auditErr = nil // only the sessions' row is the case
			for _, after := range []time.Duration{8 * 24 * time.Hour, 5 * time.Minute} {
				g.now = g.now.Add(after)
				_ = g.s.Recheck(bg) // a read that fails is an error too
			}
			if stopped := g.state().Phase == PhaseBroken; stopped != c.stops {
				t.Errorf("the weekly look: stopped %v, %q", stopped, g.state().Broken)
			}
		})
	}
	// Nothing runs yet, or it passed: there is nothing to stop.
	g := newRig(t)
	g.start("sandbox")
	if r := g.check("sandbox"); r.OK || r.Stops {
		t.Errorf("not on: %+v", r)
	}
	if onRig(t).mustPass("sandbox").Stops {
		t.Error("it passed")
	}
}

// What the check noted when it was turned on has to hold at the weekly check too.
func TestRecheckComparesTheNotes(t *testing.T) {
	const week = 8 * 24 * time.Hour
	twin := func(g *rig, name string) {
		g.aws.anchors = append(g.aws.anchors, TrustAnchor{ARN: g.aws.arn("trust-anchor"), Name: name, Enabled: true, Bundle: g.aws.anchors[0].Bundle})
	}
	from := func(g *rig, list string) { // "" = no only_from
		_, n := appRoleOf(g, "1cost")
		g.aws.policies[n] = []awsprobe.RolePolicy{{Doc: regexp.MustCompile(`,"Condition":.*?\]\}\}`).ReplaceAllString(g.aws.policies[n][0].Doc, "")}}
		if list != "" {
			onlyFromIs(g, list)
		}
	}
	const a, b = `"203.0.113.0/24"`, `"198.51.100.7/32"`
	for name, c := range map[string]struct {
		before, after func(g *rig)
		says          []string // "" = it stays on
		less          bool
	}{
		"unchanged":        {func(g *rig) { from(g, a+","+b); twin(g, "copy") }, func(g *rig) { from(g, b+","+a) }, nil, false},
		"only_from gone":   {func(g *rig) { from(g, a) }, func(g *rig) { from(g, "") }, []string{"1cost", "203.0.113.0/24", "any address", "Turn on"}, false},
		"other addresses":  {func(g *rig) { from(g, a) }, func(g *rig) { from(g, b) }, []string{"203.0.113.0/24", "198.51.100.7/32"}, false},
		"more addresses":   {func(g *rig) { from(g, a) }, func(g *rig) { from(g, a+","+b) }, []string{"198.51.100.7/32"}, false},
		"a wider range":    {func(g *rig) { from(g, a) }, func(g *rig) { from(g, `"203.0.0.0/16"`) }, []string{"203.0.0.0/16"}, false},
		"fewer addresses":  {func(g *rig) { from(g, a+","+b) }, func(g *rig) { from(g, b) }, []string{"203.0.113.0/24"}, true},
		"a narrower range": {func(g *rig) { from(g, a) }, func(g *rig) { from(g, `"203.0.113.7"`) }, []string{"203.0.113.7"}, true},
		"only_from is new": {func(g *rig) {}, func(g *rig) { from(g, a) }, []string{"any address", "203.0.113.0/24"}, true},
		"a second anchor":  {func(g *rig) {}, func(g *rig) { twin(g, "copy") }, []string{"000000000003 accepts CuliBox's certificate", "Turn on"}, false},
		"a third anchor":   {func(g *rig) { twin(g, "copy") }, func(g *rig) { twin(g, "again") }, []string{"000000000004 accepts CuliBox's certificate"}, false},
		"an anchor enabled": {func(g *rig) { twin(g, "copy"); g.aws.anchors[1].Enabled = false }, func(g *rig) { g.aws.anchors[1].Enabled = true },
			[]string{"000000000003 accepts CuliBox's certificate"}, false},
		"an address, written another way": {func(g *rig) { from(g, `"203.0.113.7"`) }, func(g *rig) { from(g, `"203.0.113.7/32"`) }, nil, false},
		"an address that its range holds": {func(g *rig) { from(g, a+`,"203.0.113.7/32"`) }, func(g *rig) { from(g, a) }, nil, false},
		"an anchor gone":                  {func(g *rig) { twin(g, "copy") }, func(g *rig) { g.aws.anchors = g.aws.anchors[:1] }, nil, false},
		"both, and the wider one is said": {func(g *rig) {}, func(g *rig) { from(g, a); twin(g, "copy") }, []string{"000000000003 accepts CuliBox's certificate"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.start("sandbox")
			g.aws.apply(g.view("sandbox").File)
			c.before(g)
			if err := g.s.TurnOn(bg, "sandbox", g.mustPass("sandbox").Digest, nil, "web"); err != nil {
				t.Fatal(err)
			}
			look := func(after time.Duration) {
				t.Helper()
				g.now = g.now.Add(after)
				if err := g.s.Recheck(bg); err != nil {
					t.Error(err)
				}
			}
			g.restart() // what was noted is on the disk
			if look(week); g.state().Phase != PhaseOn {
				t.Fatalf("nothing changed: %s", g.state().Broken)
			}
			c.after(g)
			look(week)
			if first := g.state().Phase; first != PhaseBroken && !c.less && c.says != nil || first != PhaseOn && (c.less || c.says == nil) {
				t.Errorf("after one look it is %s", first)
			}
			look(5 * time.Minute)
			st := g.state()
			if c.says == nil {
				if st.Phase != PhaseOn {
					t.Errorf("%s", st.Broken)
				}
				return
			}
			if st.Phase != PhaseBroken || st.MayPass != c.less || g.outcome() != "refused" {
				t.Errorf("phase %s, may pass %v", st.Phase, st.MayPass)
			}
			for _, w := range c.says {
				if !strings.Contains(st.Broken, w) {
					t.Errorf("%q does not say %q", st.Broken, w)
				}
			}
			// Turned on again, it is accepted as it is now.
			if err := g.s.TurnOn(bg, "sandbox", g.mustPass("sandbox").Digest, nil, "web"); err != nil {
				t.Fatal(err)
			}
			look(week)
			if look(5 * time.Minute); g.state().Phase != PhaseOn || g.outcome() != "role" {
				t.Errorf("accepted, and then: %s", g.state().Broken)
			}
		})
	}

	// The addresses only change places between two roles: that is another list to
	// approve, though the sentence of the check stays the same.
	g := newRig(t)
	g.apps[1].Actions = []string{"ec2:DescribeInstances"}
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	from(g, a)
	was := g.mustPass("sandbox")
	_, n := appRoleOf(g, "1cost")
	_, other := appRoleOf(g, "idle")
	from(g, "")
	g.aws.policies[other][0].Doc = strings.Replace(g.aws.policies[other][0].Doc, `"Resource":"*"`, `"Resource":"*","Condition":{"IpAddress":{"aws:SourceIp":[`+a+`]}}`, 1)
	if now := g.mustPass("sandbox"); n == other || !slices.Equal(now.Notes, was.Notes) || now.Digest == was.Digest {
		t.Errorf("%q, %q: the same digest", was.Notes, now.Notes)
	}
}
