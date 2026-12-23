package boxvm

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/vmshares"
)

// guestRunner answers `cat /proc/self/mounts` from a table (the guest's real
// state) and records every other ssh command. A remount changes the table the
// way the guest would, unless remountFails or remountNoop is set.
type guestRunner struct {
	fakeRunner
	gmu         sync.Mutex
	table       map[string]string // path -> "ro" | "rw"
	order       []string
	extra       string
	remounts    [][]string // argv of each sh -c call
	remountErr  error
	remountNoop bool
	// onMountsRead runs after each /proc/self/mounts answer (a test cancels the
	// caller's context there, between the check and the remount).
	onMountsRead func()
}

func (g *guestRunner) Run(ctx context.Context, env []string, bin string, args ...string) (string, error) {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	if args[0] == "ssh" && args[len(args)-1] == "/proc/self/mounts" {
		var b strings.Builder
		b.WriteString("overlay / overlay rw 0 0\n")
		for _, p := range g.order {
			esc := strings.NewReplacer(" ", `\040`, "\t", `\011`, "\n", `\012`, `\`, `\134`).Replace(p)
			b.WriteString("m " + esc + " virtiofs " + g.table[p] + ",relatime 0 0\n")
		}
		b.WriteString(g.extra)
		if g.onMountsRead != nil {
			g.onMountsRead()
		}
		return b.String(), nil
	}
	if args[0] == "ssh" && len(args) > 4 && args[len(args)-3] == "sh" {
		g.remounts = append(g.remounts, append([]string(nil), args...))
		if ctx.Err() != nil { // a cancelled request would kill the ssh
			return "", ctx.Err()
		}
		if g.remountErr != nil {
			return "sudo: a password is required", g.remountErr
		}
		if !g.remountNoop {
			for _, c := range parseRemounts(args[len(args)-1]) {
				g.table[c.path] = c.mode
			}
		}
		return "", nil
	}
	return g.fakeRunner.Run(ctx, env, bin, args...)
}

type remountCmd struct{ path, mode string }

var (
	encLine   = regexp.MustCompile(`(?m)^p=\$\(printf %s ([A-Za-z0-9+/=]+) \| base64 -d; echo x\); p=\$\{p%x\}$`)
	mountLine = regexp.MustCompile(`(?m)^sudo -n mount -o remount,(ro|rw) -- "\$p"$`)
)

// parseRemounts checks the script has exactly the expected shape (so nothing
// else can ride along) and decodes the paths.
func parseRemounts(script string) []remountCmd {
	es, ms := encLine.FindAllStringSubmatch(script, -1), mountLine.FindAllStringSubmatch(script, -1)
	var out []remountCmd
	for i := range es {
		p, _ := base64.StdEncoding.DecodeString(es[i][1])
		out = append(out, remountCmd{string(p), ms[i][1]})
	}
	return out
}

func reconcileVM(t *testing.T, shares []vmshares.Share, guest map[string]string) (*VM, *guestRunner) {
	t.Helper()
	g := &guestRunner{}
	v := oldVM(t, false, g)
	v.SetShares(shares)
	if err := v.ApplyMounts(context.Background(), ApplyHooks{}); err != nil {
		t.Fatal(err)
	}
	root := v.Config().Root
	g.table = map[string]string{root + "/boxstate": "rw", root + "/bundle": "ro", root + "/broker": "ro", root + "/ca": "ro", root + "/library-sessions": "ro", root + "/tools/store": "ro"}
	g.order = []string{root + "/boxstate", root + "/bundle", root + "/broker", root + "/ca", root + "/library-sessions", root + "/tools/store"}
	for _, s := range shares {
		g.table[vmshares.Resolve(s.Path)] = string(s.Mode)
		g.order = append(g.order, vmshares.Resolve(s.Path))
	}
	for p, m := range guest {
		g.table[p] = m
	}
	v.claimReconcile() // ApplyMounts armed it; these tests start with it spent
	return v, g
}

func TestReconcileNoMismatchNoRemount(t *testing.T) {
	v, g := reconcileVM(t, newShares, nil)
	if err := v.ReconcileMounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(g.remounts) != 0 {
		t.Fatalf("remounted with nothing wrong: %v", g.remounts)
	}
}

func TestReconcileModeOnlyRemountsBothDirections(t *testing.T) {
	v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/code": "ro", "/Users/a/docs": "rw"})
	if v.VerifyMounts(context.Background()) == nil {
		t.Fatal("setup: guest should be wrong")
	}
	if err := v.ReconcileMounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(g.remounts) != 1 {
		t.Fatalf("want one ssh call, got %v", g.remounts)
	}
	a := g.remounts[0]
	if strings.Join(a[:5], " ") != "ssh --profile agent-box -- sh" || a[5] != "-c" {
		t.Fatalf("argv %q", a)
	}
	got := parseRemounts(a[6])
	want := []remountCmd{{"/Users/a/code", "rw"}, {"/Users/a/docs", "ro"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("remounts %v, want %v", got, want)
	}
	if !strings.HasPrefix(a[6], "set -e\n") {
		t.Fatal("script must stop at the first failure")
	}
}

func TestReconcileRemountScriptIsInertForAwkwardPaths(t *testing.T) {
	paths := []string{
		"/Users/a/with space", "/Users/a/it's", "/Users/a/semi;colon&x|y",
		"/Users/a/-leading", "/Users/a/Tài liệu",
	}
	var shares []vmshares.Share
	guest := map[string]string{}
	for _, p := range paths {
		shares = append(shares, vmshares.Share{Path: p, Mode: vmshares.RO})
		guest[vmshares.Resolve(p)] = "rw"
	}
	v, g := reconcileVM(t, shares, guest)
	if err := v.ReconcileMounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	script := g.remounts[0][6]
	for _, p := range paths {
		for _, frag := range []string{p, "with space", "it's", "semi;"} {
			if strings.Contains(script, frag) {
				t.Fatalf("raw path text %q is in the script:\n%s", frag, script)
			}
		}
	}
	got := parseRemounts(script)
	if len(got) != len(paths) {
		t.Fatalf("decoded %d of %d", len(got), len(paths))
	}
	dec := map[string]bool{}
	for _, c := range got {
		if c.mode != "ro" {
			t.Fatalf("mode %q", c.mode)
		}
		dec[c.path] = true
	}
	for _, p := range paths {
		if !dec[vmshares.Resolve(p)] {
			t.Fatalf("%q not sent intact: %v", p, got)
		}
	}
	// every script line is one of the three fixed shapes
	for _, l := range strings.Split(strings.TrimSpace(script), "\n") {
		if l != "set -e" && !encLine.MatchString(l) && !mountLine.MatchString(l) {
			t.Fatalf("unexpected script line %q", l)
		}
	}
}

// remountScript is also safe for what the config writer would refuse: it must
// not depend on that refusal.
func TestRemountScriptEncodesWhatConfigRefuses(t *testing.T) {
	odd := []string{`/Users/a/My\040Docs`, `/Users/a/dq"x`, "/Users/a/line\nbreak", "/Users/a/$(id)`id`", "/Users/a/'; rm -rf /; '"}
	var ms []Mount
	for _, p := range odd {
		ms = append(ms, Mount{p, false})
	}
	script := remountScript(ms)
	got := parseRemounts(script)
	if len(got) != len(odd) {
		t.Fatalf("decoded %d of %d", len(got), len(odd))
	}
	for i, p := range odd {
		if got[i].path != p || got[i].mode != "ro" {
			t.Fatalf("%d: %v", i, got[i])
		}
	}
	for _, l := range strings.Split(strings.TrimSpace(script), "\n") {
		if l != "set -e" && !encLine.MatchString(l) && !mountLine.MatchString(l) {
			t.Fatalf("unexpected script line %q", l)
		}
	}
}

func TestReconcileMissingOrExtraNeverRemounts(t *testing.T) {
	for name, tweak := range map[string]func(*guestRunner){
		"missing": func(g *guestRunner) {
			delete(g.table, "/Users/a/docs")
			g.order = g.order[:len(g.order)-1]
		},
		"extra": func(g *guestRunner) { g.extra = "m /Users/x virtiofs rw 0 0\n" },
	} {
		t.Run(name, func(t *testing.T) {
			v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/code": "ro"})
			tweak(g)
			err := v.ReconcileMounts(context.Background())
			if !errors.Is(err, ErrMountsMismatch) || !strings.Contains(err.Error(), "/Users/a/code is ro, expected rw") {
				t.Fatalf("err = %v", err)
			}
			if len(g.remounts) != 0 {
				t.Fatalf("remounted: %v", g.remounts)
			}
		})
	}
}

func TestReconcileRemountErrorFailsClosed(t *testing.T) {
	v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/docs": "rw"})
	g.remountErr = errors.New("exit status 1")
	err := v.ReconcileMounts(context.Background())
	if !errors.Is(err, ErrMountsMismatch) || !strings.Contains(err.Error(), "/Users/a/docs is rw, expected ro") || !strings.Contains(err.Error(), "failed: exit status 1") {
		t.Fatalf("err = %v", err)
	}
}

func TestReconcileStillWrongAfterRemountFailsClosed(t *testing.T) {
	v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/docs": "rw"})
	g.remountNoop = true
	err := v.ReconcileMounts(context.Background())
	if !errors.Is(err, ErrMountsMismatch) || !strings.Contains(err.Error(), "/Users/a/docs is rw, expected ro") {
		t.Fatalf("err = %v", err)
	}
	if len(g.remounts) != 1 {
		t.Fatalf("want exactly one remount attempt, got %d", len(g.remounts))
	}
}

func TestVerifyMountsNeverRemounts(t *testing.T) {
	v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/docs": "rw"})
	if err := v.VerifyMounts(context.Background()); !errors.Is(err, ErrMountsMismatch) {
		t.Fatal(err)
	}
	if len(g.remounts) != 0 {
		t.Fatal("VerifyMounts must stay read-only")
	}
}

// A spawn cancelled between the check and the remount must not cost the one
// remount chance: the remount runs detached from the request.
func TestReconcileRemountSurvivesACancelledRequest(t *testing.T) {
	v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/docs": "rw"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.onMountsRead = cancel
	if err := v.ReconcileMounts(ctx); err != nil {
		t.Fatalf("a cancelled request must not stop the remount: %v", err)
	}
	if len(g.remounts) != 1 || g.table["/Users/a/docs"] != "ro" {
		t.Fatalf("remounts %v, table %v", g.remounts, g.table)
	}
}

// Only one caller per start gets started=true, so a remount that failed or was
// cut off re-arms the claim: the next spawn retries instead of being refused.
func TestReconcileFailureRearmsTheClaim(t *testing.T) {
	v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/docs": "rw"})
	g.remountErr = errors.New("exit status 1")
	if v.ReconcileMounts(context.Background()) == nil {
		t.Fatal("want an error")
	}
	if !v.claimReconcile() {
		t.Fatal("a failed remount must leave the next spawn a reconcile")
	}
	g.remountErr = nil
	g.remountNoop = true // not holding is a failure too
	if v.ReconcileMounts(context.Background()) == nil {
		t.Fatal("want an error")
	}
	if !v.claimReconcile() {
		t.Fatal("a remount that does not hold must re-arm")
	}
	g.remountNoop = false
	if err := v.ReconcileMounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v.claimReconcile() {
		t.Fatal("a successful reconcile must not re-arm")
	}
}

// A missing or extra folder is not a remount case and must not loop on re-arm.
func TestReconcileOtherMismatchDoesNotRearm(t *testing.T) {
	v, g := reconcileVM(t, newShares, nil)
	g.extra = "m /Users/x virtiofs rw 0 0\n"
	if v.ReconcileMounts(context.Background()) == nil {
		t.Fatal("want an error")
	}
	if v.claimReconcile() {
		t.Fatal("an extra folder must not re-arm")
	}
}

// The remount is one more change to the VM: it waits for no apply and races
// none. A lock held elsewhere skips it and fails closed, re-armed for later.
func TestReconcileSkipsRemountWhileAnApplyHoldsTheLock(t *testing.T) {
	v, g := reconcileVM(t, newShares, map[string]string{"/Users/a/docs": "rw"})
	unlock, err := lockApply(v.Config().ApplyLockPath())
	if err != nil {
		t.Fatal(err)
	}
	err = v.ReconcileMounts(context.Background())
	if !errors.Is(err, ErrMountsMismatch) || !strings.Contains(err.Error(), "/Users/a/docs is rw, expected ro") || !strings.Contains(err.Error(), "applying") {
		t.Fatalf("err = %v", err)
	}
	if len(g.remounts) != 0 {
		t.Fatalf("remounted under another apply: %v", g.remounts)
	}
	if !v.claimReconcile() {
		t.Fatal("a skipped remount must re-arm")
	}
	unlock()
	if err := v.ReconcileMounts(context.Background()); err != nil {
		t.Fatalf("lock free: %v", err)
	}
	// and the lock is released again afterwards
	if v.ApplyLockHeld() {
		t.Fatal("the remount left the apply lock held")
	}
}

// remountScript run by a real shell, with a stub sudo that prints its argv one
// per line: the path must arrive byte for byte, whatever it contains.
func TestRemountScriptRunsInARealShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("base64"); err != nil {
		t.Skip("no base64")
	}
	dir := t.TempDir()
	stub := "#!/bin/sh\nfor a in \"$@\"; do printf 'ARG:%s\\0' \"$a\"; done\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	paths := []string{"/Users/a/with space", "/Users/a/it's", "/Users/a/$(id)", "/Users/a/`id`",
		"/Users/a/-leading", "/Users/a/trailing\n", "/Users/a/Tài liệu"}
	for _, p := range paths {
		cmd := exec.Command(sh, "-c", remountScript([]Mount{{p, true}}))
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%q: %v", p, err)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		want := []string{"ARG:-n", "ARG:mount", "ARG:-o", "ARG:remount,rw", "ARG:--", "ARG:" + p}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("%q: argv %q, want %q", p, got, want)
		}
	}
}

// colima before 0.10.2 adds its own cache folder (#368). The check stays
// strict; only the error says why and what fixes it.
func TestColimaCacheOnlyExtraIsNamed(t *testing.T) {
	cacheLine := func(v *VM) string {
		return "m " + filepath.Join(v.Config().Home, "Library", "Caches", "colima") + " virtiofs ro,relatime 0 0\n"
	}
	for name, c := range map[string]struct {
		tweak     func(*VM, *guestRunner)
		cacheOnly bool
	}{
		"cache only": {func(v *VM, g *guestRunner) { g.extra = cacheLine(v) }, true},
		"cache and another extra": {func(v *VM, g *guestRunner) {
			g.extra = cacheLine(v) + "m /Users/x virtiofs rw 0 0\n"
		}, false},
		"cache and a wrong mode": {func(v *VM, g *guestRunner) {
			g.extra = cacheLine(v)
			g.table["/Users/a/docs"] = "rw"
		}, false},
		"another extra only": {func(v *VM, g *guestRunner) { g.extra = "m /Users/x virtiofs rw 0 0\n" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			v, g := reconcileVM(t, newShares, nil)
			c.tweak(v, g)
			for _, check := range []func(context.Context) error{v.VerifyMounts, v.ReconcileMounts} {
				err := check(context.Background())
				if !errors.Is(err, ErrMountsMismatch) {
					t.Fatalf("the check must stay strict: err = %v", err)
				}
				if got := errors.Is(err, ErrColimaCacheMount); got != c.cacheOnly {
					t.Fatalf("ErrColimaCacheMount = %v, want %v (err = %v)", got, c.cacheOnly, err)
				}
				if c.cacheOnly && (!strings.Contains(err.Error(), MinColima) || strings.Contains(err.Error(), "share apply")) {
					t.Fatalf("the message must name the upgrade, not share apply: %v", err)
				}
			}
			if len(g.remounts) != 0 {
				t.Fatalf("remounted: %v", g.remounts)
			}
		})
	}
}

// colima's cache dir follows XDG_CACHE_HOME (and COLIMA_CACHE_HOME), so the
// named advice must follow it too (#368 review).
func TestColimaCacheOnlyFollowsXDGCacheHome(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "/Users/a/.cache")
	v, g := reconcileVM(t, newShares, nil)
	g.extra = "m /Users/a/.cache/colima virtiofs ro,relatime 0 0\n"
	if err := v.VerifyMounts(context.Background()); !errors.Is(err, ErrColimaCacheMount) {
		t.Fatalf("err = %v", err)
	}
}
