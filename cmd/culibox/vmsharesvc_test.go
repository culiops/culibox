package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/vmshares"
	"github.com/culiops/culibox/internal/web"
)

// vmAuditRec is the folder service's audit hook in a test: it keeps each row,
// and refuses with err when set.
type vmAuditRec struct {
	mu   sync.Mutex
	rows []vmAuditRow
	err  error
}

type vmAuditRow struct{ action, name, detail, actor string }

func (a *vmAuditRec) fn(action, name, detail, actor string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return a.err
	}
	a.rows = append(a.rows, vmAuditRow{action, name, detail, actor})
	return nil
}

func (a *vmAuditRec) got() []vmAuditRow {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]vmAuditRow{}, a.rows...)
}

type fakeVMControl struct {
	mu        sync.Mutex
	applied   []vmshares.Share
	whole     bool
	notSetUp  bool
	listed    []vmshares.Share
	resolved  []vmshares.Share // what SetListedResolved was handed
	names     []string
	cwds      []string
	applying  bool
	failStart error
	running   bool
	hold      chan struct{} // Apply blocks on it when set
	lockHeld  bool          // another process holds the apply lock
	steps     chan string
	applies   int      // ctl.Apply calls: the restarts that began
	dataDrift bool     // the VM lacks a data folder of CuliBox's own
	dataNames []string // which ones; nil is library-sessions alone
}

func (f *fakeVMControl) DataPendingFolders() []string {
	if f.DataPending() {
		if f.dataNames != nil {
			return f.dataNames
		}
		return []string{"library-sessions"}
	}
	return nil
}

func (f *fakeVMControl) DataPending() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dataDrift
}

func (f *fakeVMControl) Applied() ([]vmshares.Share, bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]vmshares.Share{}, f.applied...), f.whole, !f.notSetUp, nil
}
func (f *fakeVMControl) SetListed(l []vmshares.Share) {
	f.mu.Lock()
	f.listed = l
	f.mu.Unlock()
}
func (f *fakeVMControl) SetListedResolved(l []vmshares.Share) {
	f.mu.Lock()
	f.listed, f.resolved = l, l
	f.mu.Unlock()
}
func (f *fakeVMControl) RunningBoxed() []string { return f.names }
func (f *fakeVMControl) RunningCwds() []string  { return f.cwds }
func (f *fakeVMControl) Applying() bool         { return f.applying }
func (f *fakeVMControl) VMRunning() bool        { return f.running }
func (f *fakeVMControl) ApplyLockHeld() bool    { return f.lockHeld }
func (f *fakeVMControl) Apply(ctx context.Context, step func(name, state, sub string)) error {
	f.mu.Lock()
	f.applies++
	f.mu.Unlock()
	step("stop", "running", "")
	if f.hold != nil {
		<-f.hold
	}
	step("stop", "done", "")
	step("start", "running", "")
	if f.failStart != nil {
		step("start", "failed", "")
		return f.failStart
	}
	step("start", "done", "")
	step("check", "running", "")
	step("check", "done", "")
	return nil
}

type svcFixture struct {
	dir, home string
	env       vmshares.Env
	ctl       *fakeVMControl
	profiles  []vmshares.Profile
	audit     *vmAuditRec
}

func newSvcFixture(t *testing.T) *svcFixture {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	data := filepath.Join(root, "data")
	for _, d := range []string{home, data} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home, data = vmshares.Resolve(home), vmshares.Resolve(data)
	return &svcFixture{dir: data, home: home, env: vmshares.Env{Home: home, DataRoot: filepath.Join(data, "root"), Fold: true}, ctl: &fakeVMControl{}, audit: &vmAuditRec{}}
}

func (f *svcFixture) svc(t *testing.T) *vmShareSvc {
	t.Helper()
	s, err := newVMShareSvc(f.dir, f.env, f.ctl, func() []vmshares.Profile { return f.profiles }, func() []string { return nil }, f.audit.fn, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *svcFixture) sub(t *testing.T, n string) string {
	t.Helper()
	p := filepath.Join(f.home, n)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewSvcDerivesOnceAndSaves(t *testing.T) {
	f := newSvcFixture(t)
	a := f.sub(t, "a")
	f.profiles = []vmshares.Profile{{Name: "p", Workspace: a}}
	s := f.svc(t)
	if got := s.Listed(); len(got) != 1 || got[0].Path != a || got[0].Mode != vmshares.RW {
		t.Fatalf("derived %+v", got)
	}
	if len(f.ctl.listed) != 1 {
		t.Fatalf("the VM was not given the list: %+v", f.ctl.listed)
	}
	f.profiles = []vmshares.Profile{{Name: "q", Workspace: f.sub(t, "b")}}
	s2 := f.svc(t)
	if got := s2.Listed(); len(got) != 1 || got[0].Path != a {
		t.Fatalf("second construction re-derived: %+v", got)
	}
}

// #438: after an upgrade the user's own list matches the VM but the VM lacks a
// data folder this build shares. The page must offer the apply (state pending,
// with no row marked), not read "Applied" with nothing to press; and a whole-home
// VM or one that is not set up says what it said before.
func TestViewOffersTheApplyForAMissingDataFolder(t *testing.T) {
	f := newSvcFixture(t)
	a := f.sub(t, "a")
	f.profiles = []vmshares.Profile{{Name: "p", Workspace: a}}
	s := f.svc(t)
	f.ctl.applied = []vmshares.Share{{Path: a, Mode: vmshares.RW}}
	f.ctl.dataDrift = true
	v, err := s.View()
	if err != nil || v.State != "pending" || !v.DataPending || v.Added+v.Removed+v.Switched != 0 {
		t.Fatalf("data folder missing: %+v %v", v, err)
	}
	for _, r := range v.Rows {
		if r.Pending != "" {
			t.Errorf("row %s is marked %q although the user's list did not change", r.Path, r.Pending)
		}
	}
	f.ctl.dataDrift = false
	if v, _ := s.View(); v.State != "applied" || v.DataPending {
		t.Fatalf("after the data folder is applied: %+v", v)
	}
	f.ctl.dataDrift, f.ctl.whole = true, true
	if v, _ := s.View(); v.State != "whole_home" || v.DataPending {
		t.Fatalf("whole home: %+v", v)
	}
	f.ctl.whole, f.ctl.notSetUp = false, true
	if v, _ := s.View(); v.State != "not_set_up" || v.DataPending {
		t.Fatalf("not set up: %+v", v)
	}
}

// The CLI list says why an apply is owed when only a CuliBox data folder is.
func TestShareListNamesTheNewDataFolder(t *testing.T) {
	f := newSvcFixture(t)
	s := f.svc(t)
	f.ctl.dataDrift = true
	v, err := s.View()
	if err != nil || !v.DataPending {
		t.Fatalf("view: %+v %v", v, err)
	}
	var out strings.Builder
	if rc := printShares(&out, s, v, false); rc != 0 || !strings.Contains(out.String(), "CuliBox shares a new folder (library-sessions): run `culibox box share apply`\n") ||
		strings.Contains(out.String(), "changes not applied yet") || strings.Count(out.String(), "box share apply") != 1 {
		t.Fatalf("list = %d:\n%s", rc, out.String())
	}
	// With a list change as well: still one line, naming both.
	if _, _, err := s.Add(f.sub(t, "x"), "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	v, _ = s.View()
	out.Reset()
	printShares(&out, s, v, false)
	if !strings.Contains(out.String(), "changes not applied yet, and CuliBox shares a new folder (library-sessions): run `culibox box share apply`\n") || strings.Count(out.String(), "box share apply") != 1 {
		t.Fatalf("list with a change = %s", out.String())
	}
	f.ctl.dataDrift = false
	v, _ = s.View()
	out.Reset()
	printShares(&out, s, v, false)
	if strings.Contains(out.String(), "new folder") {
		t.Fatalf("no data folder is owed, yet: %s", out.String())
	}
}

// A VM set up before both folders lacks two, and the line says so.
func TestShareListSaysFoldersForTwo(t *testing.T) {
	f := newSvcFixture(t)
	s := f.svc(t)
	f.ctl.dataDrift, f.ctl.dataNames = true, []string{"library-sessions", "tools/store"}
	v, err := s.View()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	printShares(&out, s, v, false)
	if want := "CuliBox shares new folders (library-sessions, tools/store): run `culibox box share apply`\n"; !strings.Contains(out.String(), want) {
		t.Fatalf("list = %s", out.String())
	}
	if _, _, err := s.Add(f.sub(t, "x"), "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	v, _ = s.View()
	out.Reset()
	printShares(&out, s, v, false)
	if want := "changes not applied yet, and CuliBox shares new folders (library-sessions, tools/store): run `culibox box share apply`\n"; !strings.Contains(out.String(), want) {
		t.Fatalf("list with a change = %s", out.String())
	}
}

// The failed card must not say the VM did not stop: it was never asked to.
func TestApplyErrorTextForALinkedToolsFolder(t *testing.T) {
	err := fmt.Errorf("%w: %s", boxvm.ErrStoreNotFolder, "/r/tools")
	if got := applyErrorText("stop", err); got != boxvm.ErrStoreNotFolder.Error() {
		t.Errorf("applyErrorText = %q", got)
	}
	if cmd := applyErrorCommand(err); cmd != "" {
		t.Errorf("command = %q, want the card's own apply", cmd)
	}
}

func TestViewStates(t *testing.T) {
	f := newSvcFixture(t)
	a, b := f.sub(t, "a"), f.sub(t, "b")
	f.profiles = []vmshares.Profile{{Name: "p", Workspace: a}}
	s := f.svc(t)
	f.ctl.applied = []vmshares.Share{{Path: a, Mode: vmshares.RW}}
	v, err := s.View()
	if err != nil || v.State != "applied" || len(v.Rows) != 1 || v.Rows[0].Pending != "" {
		t.Fatalf("applied: %+v %v", v, err)
	}
	// pending: b added, a removed
	if _, err := s.Remove(a, "web"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Add(b, "ro", false, "web"); err != nil {
		t.Fatal(err)
	}
	v, _ = s.View()
	if v.State != "pending" || v.Added != 1 || v.Removed != 1 || len(v.Rows) != 2 {
		t.Fatalf("pending: %+v", v)
	}
	pend := map[string]string{}
	for _, r := range v.Rows {
		pend[r.Path] = r.Pending
	}
	if pend[a] != "removed" || pend[b] != "added" {
		t.Fatalf("markers %v", pend)
	}
	v, _ = s.SetMode(b, "rw", "web")
	if v.Added != 1 {
		t.Fatalf("%+v", v)
	}
	// whole home: unmarked proposed list
	f.ctl.whole = true
	f.ctl.applied = []vmshares.Share{{Path: f.home, Mode: vmshares.RW}}
	v, _ = s.View()
	if v.State != "whole_home" || v.Added+v.Removed+v.Switched != 0 || len(v.Rows) != 1 || v.Rows[0].Pending != "" {
		t.Fatalf("whole_home: %+v", v)
	}
	f.ctl.notSetUp = true
	v, _ = s.View()
	if v.State != "not_set_up" || v.Rows == nil || v.RunningBoxed == nil {
		t.Fatalf("not_set_up: %+v", v)
	}
}

func TestViewSwitchedAndRunningCounts(t *testing.T) {
	f := newSvcFixture(t)
	a := f.sub(t, "a")
	f.profiles = []vmshares.Profile{{Name: "p", Workspace: a}}
	s := f.svc(t)
	f.ctl.applied = []vmshares.Share{{Path: strings.ToUpper(a), Mode: vmshares.RO}}
	f.ctl.cwds = []string{filepath.Join(a, "x"), "/elsewhere"}
	f.ctl.names = []string{"s1"}
	v, _ := s.View()
	if v.Switched != 1 || v.Rows[0].Pending != "switched" || v.Rows[0].Running != 1 || len(v.RunningBoxed) != 1 {
		t.Fatalf("%+v", v)
	}
}

func TestAddDryRunCoveredNoWrite(t *testing.T) {
	f := newSvcFixture(t)
	a := f.sub(t, "a")
	f.profiles = []vmshares.Profile{{Name: "p", Workspace: a}}
	s := f.svc(t)
	file := filepath.Join(f.dir, vmshares.FileName)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	_, res, err := s.Add(filepath.Join(a, "sub"), "ro", false, "web")
	if err != nil || res.CoveredBy != a {
		t.Fatalf("covered: %+v %v", res, err)
	}
	_, res, err = s.Add(f.sub(t, "c"), "rw", true, "web")
	if err != nil || len(s.Listed()) != 1 {
		t.Fatalf("dry run changed the list: %v %v", s.Listed(), err)
	}
	if res.Absorbed == nil {
		t.Fatal("Absorbed must be non-nil")
	}
	fi, _ := os.Stat(file)
	if !fi.ModTime().Equal(old) {
		t.Fatalf("the file was written: %v", fi.ModTime())
	}
}

func TestWritesRefusedWhileListCorrupt(t *testing.T) {
	f := newSvcFixture(t)
	file := filepath.Join(f.dir, vmshares.FileName)
	if err := os.WriteFile(file, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := f.svc(t)
	if _, _, err := s.Add(f.sub(t, "a"), "rw", false, "web"); !errors.Is(err, web.ErrListCorrupt) {
		t.Fatalf("add: %v", err)
	}
	if _, err := s.Remove("/x", "web"); !errors.Is(err, web.ErrListCorrupt) {
		t.Fatalf("remove: %v", err)
	}
	if _, err := s.Apply("web"); !errors.Is(err, web.ErrListCorrupt) {
		t.Fatalf("apply: %v", err)
	}
	if b, _ := os.ReadFile(file); string(b) != "{nope" {
		t.Fatalf("file overwritten: %q", b)
	}
	if v, err := s.View(); err != nil || v.ListError == "" {
		t.Fatalf("view: %+v %v", v, err)
	}
}

func waitJob(t *testing.T, s *vmShareSvc) web.VMApply {
	t.Helper()
	for i := 0; i < 400; i++ {
		if j, ok := s.ApplyStatus(); ok && j.State != "running" {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return web.VMApply{}
}

func TestApplyRefusesSecondRun(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.hold = make(chan struct{})
	f.ctl.names = []string{"a", "b"}
	s := f.svc(t)
	j, err := s.Apply("web")
	if err != nil || j.State != "running" || j.Steps[0].Sub != "a and b ended" {
		t.Fatalf("%+v %v", j, err)
	}
	if _, err := s.Apply("web"); !errors.Is(err, web.ErrApplyRunning) {
		t.Fatalf("second: %v", err)
	}
	if _, _, err := s.Add(f.sub(t, "z"), "rw", false, "web"); !errors.Is(err, web.ErrApplyRunning) {
		t.Fatalf("write during job: %v", err)
	}
	close(f.ctl.hold)
	if j := waitJob(t, s); j.State != "done" {
		t.Fatalf("%+v", j)
	}
	f.ctl.notSetUp = true
	if _, err := s.Apply("web"); !errors.Is(err, web.ErrVMNotSetUp) {
		t.Fatalf("not set up: %v", err)
	}
}

func TestApplyJobStepsAndFailure(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.failStart = boxvm.ErrStartTimeout
	s := f.svc(t)
	if _, err := s.Apply("web"); err != nil {
		t.Fatal(err)
	}
	j := waitJob(t, s)
	var got []string
	for _, st := range j.Steps {
		got = append(got, st.State)
	}
	if strings.Join(got, ",") != "done,failed,not_run" || j.Error != "The VM did not start within 2 minutes." || j.Detail == "" || j.State != "failed" {
		t.Fatalf("%+v", j)
	}
	if j.Steps[0].Sub != "No box sessions or app runs were running" {
		t.Fatalf("sub %q", j.Steps[0].Sub)
	}
	f.ctl.failStart = errors.New("boom")
	if _, err := s.Apply("web"); err != nil {
		t.Fatal(err)
	}
	if j = waitJob(t, s); j.ID != 2 || j.Error != "The VM did not start." || j.Detail != web.VMApplyDetail || j.Raw != "boom" {
		t.Fatalf("%+v", j)
	}
	// What the browser is sent never holds the raw error.
	b, err := json.Marshal(j)
	if err != nil || strings.Contains(string(b), "boom") {
		t.Fatalf("the job JSON carries the raw error: %s %v", b, err)
	}
}

func TestPrepareRefusedWhileApplying(t *testing.T) {
	l, fc, _ := darwinLayer(t, false)
	l.ctl = &fakeVMControl{applying: true}
	err := l.prepare(context.Background())
	if !errors.Is(err, box.ErrVMRestarting) || !errors.Is(err, box.ErrBoxUnavailable) {
		t.Fatalf("%v", err)
	}
	if fc.called("start") {
		t.Fatal("started the VM during an apply")
	}
}

func TestPrepareVerifiesMountsAfterStart(t *testing.T) {
	l, fc, _ := darwinLayer(t, false)
	fc.mounts = "" // /proc/self/mounts lists nothing: every mount is missing
	err := l.prepare(context.Background())
	if !errors.Is(err, box.ErrBoxUnavailable) || !strings.Contains(err.Error(), "folders do not match its folder list") || !strings.Contains(err.Error(), "culibox doctor") {
		t.Fatalf("%v", err)
	}
	wantNext(t, err, box.NextVMFolders, "")
	if l.foldersVerified() {
		t.Fatal("a failed check must be remembered")
	}
	// The VM is running now: the next spawn re-checks because the last one failed.
	if err := l.prepare(context.Background()); err == nil || !strings.Contains(err.Error(), "do not match") {
		t.Fatalf("second: %v", err)
	}
}

// S3: a check that failed in another process (a CLI apply) or before a
// restart lives in no memory here, so a new layer starts unverified: the first
// spawn on a VM that was already running checks its folders too.
func TestPrepareVerifiesARunningVMOnFirstUse(t *testing.T) {
	l, fc, d := darwinLayer(t, false)
	d.set(t, "image", "arm64|"+boximage.Hash()+"\n")
	fc.running = true // started by someone else: this layer never sees started=true
	fc.mounts = ""    // every mount is missing
	err := l.prepare(context.Background())
	if !errors.Is(err, box.ErrBoxUnavailable) || !strings.Contains(err.Error(), "folders do not match its folder list") {
		t.Fatalf("first prepare on a running VM with wrong folders: %v", err)
	}
}

func mountReads(fc *fakeColima) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	n := 0
	for _, c := range fc.calls {
		if strings.Contains(c, "/proc/self/mounts") {
			n++
		}
	}
	return n
}

// A pass holds until the VM's colima.yaml changes (an apply, from any process).
func TestPrepareVerifiesOnceUntilTheFolderListIsApplied(t *testing.T) {
	l, fc, d := darwinLayer(t, false)
	d.set(t, "image", "arm64|"+boximage.Hash()+"\n")
	fc.running = true
	for i := 0; i < 2; i++ {
		if err := l.prepare(context.Background()); err != nil {
			t.Fatalf("prepare %d: %v", i, err)
		}
	}
	if n := mountReads(fc); n != 1 {
		t.Fatalf("folder checks = %d, want 1 (verified once)", n)
	}
	writeColimaYAML(t, l, l.vm.Config().Mounts()) // another process applied the list
	if err := l.prepare(context.Background()); err != nil {
		t.Fatalf("prepare after apply: %v", err)
	}
	if n := mountReads(fc); n != 2 {
		t.Fatalf("folder checks = %d, want 2 (an apply clears the verdict)", n)
	}
}

// A set-up VM (stamp present) with no colima.yaml would start on colima's
// defaults, which include $HOME: that is a failed check, never a pass.
func TestPrepareMissingYAMLAfterStartIsRefused(t *testing.T) {
	l, _, _ := darwinLayer(t, false)
	if err := os.Remove(l.vm.Config().YAMLPath()); err != nil {
		t.Fatal(err)
	}
	err := l.prepare(context.Background())
	if !errors.Is(err, box.ErrBoxUnavailable) || !strings.Contains(err.Error(), "folders do not match its folder list") {
		t.Fatalf("%v", err)
	}
}

func TestWholeHomeLine(t *testing.T) {
	want := "the box VM shares your whole home folder; apply the folder list in Settings › VM folders (or `culibox box share apply`) so it sees only 3 folders"
	if got := vmshares.WholeHomeLine(3); got != want {
		t.Fatalf("%q", got)
	}
}

func TestVMProfilesMapsBoxedOnly(t *testing.T) {
	cfg := config.Config{DefaultRuntime: config.RuntimeBox}
	all := []config.AgentConfig{
		{Name: "b", DefaultCwd: "/w"},
		{Name: "h", Runtime: config.RuntimeHost, DefaultCwd: "/h"},
		{Name: "c", DefaultCwd: "/copies/c", CloneOf: "/orig", ContextPaths: []string{"/ctx"}},
	}
	got := vmProfiles(cfg, all)
	if len(got) != 2 || got[0].Clone || !got[1].Clone || got[1].CloneOf != "/orig" || got[1].Workspace != "/copies/c" {
		t.Fatalf("%+v", got)
	}
}

// A failed start is held while the VM is down, forgotten once it runs with the saved list (a terminal apply worked); a failed
// containment check is held either way.
func TestFailedJobForgottenOnceVMRunsWithTheList(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.failStart = boxvm.ErrStartTimeout
	s := f.svc(t)
	if _, err := s.Apply("web"); err != nil {
		t.Fatal(err)
	}
	waitJob(t, s)
	if _, ok := s.ApplyStatus(); !ok {
		t.Fatal("a failed start with the VM down must be reported")
	}
	f.ctl.running = true
	if _, ok := s.ApplyStatus(); ok {
		t.Fatal("VM running with the saved list: the failed job is stale")
	}
	if v, err := s.View(); err != nil || v.Apply != nil {
		t.Fatalf("view still carries it: %+v %v", v.Apply, err)
	}
	// Running but the list differs: still reported.
	f.ctl.running = true
	if _, _, err := s.Add(f.sub(t, "z"), "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ApplyStatus(); !ok {
		t.Fatal("list differs from the VM: the failed job stays")
	}
}

// #438: a VM that lacks a CuliBox data folder AND has a drift only a recreate
// fixes refuses the apply at its stop. The user's list equals the VM's and the VM
// runs, which would make the failure look stale; it must be kept, in the status
// and in the view, so the page shows the recreate card instead of offering the
// refused Apply again.
func TestFailedApplyIsKeptWhileADataFolderIsStillMissing(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.dataDrift = true
	f.ctl.failStart = boxvm.ErrNeedsRecreate
	f.ctl.running = true
	s := f.svc(t)
	if _, err := s.Apply("web"); err != nil {
		t.Fatal(err)
	}
	waitJob(t, s)
	if j, ok := s.ApplyStatus(); !ok || j.State != "failed" {
		t.Fatalf("the refused apply was dropped as stale: %+v %v", j, ok)
	}
	if v, err := s.View(); err != nil || v.Apply == nil || v.Apply.State != "failed" || v.State != "pending" {
		t.Fatalf("the view lost the failure: %+v %v", v, err)
	}
	// Once the data folder is in, the same failure is stale as before.
	f.ctl.dataDrift = false
	if _, ok := s.ApplyStatus(); ok {
		t.Fatal("VM running with the saved list and every data folder: the failed job is stale")
	}
}

func TestRunningJobCarriesServerElapsed(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.hold = make(chan struct{})
	s := f.svc(t)
	if _, err := s.Apply("web"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	j, _ := s.ApplyStatus()
	if j.State != "running" || j.ElapsedMs < 20 || j.ElapsedMs > 5000 {
		t.Fatalf("%+v", j)
	}
	close(f.ctl.hold)
	waitJob(t, s)
}

// S4: the CLI and the daemon each run a service over one vm-shares.json. A
// removal from the CLI is not undone by the daemon's next write, and the
// daemon's view shows it.
func TestSvcReloadsAListChangedByAnotherProcess(t *testing.T) {
	f := newSvcFixture(t)
	x, y := f.sub(t, "x"), f.sub(t, "y")
	serve := f.svc(t)
	if _, _, err := serve.Add(x, "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	cli := f.svc(t)
	if _, err := cli.Remove(x, "web"); err != nil {
		t.Fatal(err)
	}
	v, err := serve.View()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range v.Rows {
		if r.Path == x && r.Pending != "removed" {
			t.Fatalf("the daemon still lists %s after the CLI removed it: %+v", x, v.Rows)
		}
	}
	if _, _, err := serve.Add(y, "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	list, _, err := vmshares.Load(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Path != y {
		t.Fatalf("saved list %+v, want only %s (the CLI removal kept)", list, y)
	}
	if got := f.ctl.listed; len(got) != 1 || got[0].Path != y {
		t.Fatalf("the VM was handed %+v", got)
	}
}

// S4: an apply another process is running is refused here as "already applying".
func TestSvcApplyRefusedWhileAnotherProcessApplies(t *testing.T) {
	f := newSvcFixture(t)
	s := f.svc(t)
	f.ctl.lockHeld = true
	_, err := s.Apply("web")
	if !errors.Is(err, web.ErrApplyRunning) || err.Error() != "another CuliBox is applying the box VM's folder list; try again when it finishes" {
		t.Fatalf("Apply = %v", err)
	}
	if j, ok := s.lastJob(); ok {
		t.Fatalf("a job was started: %+v", j)
	}
}

// M6: a folder service that cannot be built at boot still gives the page every
// refusal points to (Settings › VM folders): it shows why, and every change
// and apply returns the same error.
func TestBootVMFoldersFailureServesAStub(t *testing.T) {
	l, _, _ := darwinLayer(t, false)
	if err := os.Mkdir(filepath.Join(l.dataDir, vmshares.FileName), 0o700); err != nil {
		t.Fatal(err) // a directory where the list file goes: Load fails, not as corrupt
	}
	vf := bootVMFolders(l, config.Config{}, func() []config.AgentConfig { return nil }, func() []string { return nil },
		func() []session.Info { return nil }, nil)
	if vf == nil {
		t.Fatal("no VM folders page after a boot failure")
	}
	v, err := vf.View()
	if err != nil || v.State != "not_set_up" || !strings.Contains(v.ListError, "is a directory") || v.Rows == nil || v.RunningBoxed == nil {
		t.Fatalf("View = %+v, %v", v, err)
	}
	if _, _, err := vf.Add("/x", "rw", false, "web"); err == nil || err.Error() != v.ListError {
		t.Errorf("Add = %v, want the boot error", err)
	}
	if _, err := vf.SetMode("/x", "ro", "web"); err == nil || err.Error() != v.ListError {
		t.Errorf("SetMode = %v", err)
	}
	if _, err := vf.Remove("/x", "web"); err == nil || err.Error() != v.ListError {
		t.Errorf("Remove = %v", err)
	}
	if _, err := vf.Apply("web"); err == nil || err.Error() != v.ListError {
		t.Errorf("Apply = %v", err)
	}
	if _, ok := vf.ApplyStatus(); ok {
		t.Error("a stub has no apply job")
	}
}

// #235 item 3: a listed folder is checked again, resolved, when the list is
// applied: a link that now leads somewhere refused must not reach the VM.
func TestApplyChecksTheListAgainBeforeItReachesTheVM(t *testing.T) {
	f := newSvcFixture(t)
	code, aws := f.sub(t, "code"), f.sub(t, ".aws")
	link := filepath.Join(f.home, "link")
	if err := os.Symlink(code, link); err != nil {
		t.Fatal(err)
	}
	s := f.svc(t)
	if _, _, err := s.Add(link, "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(aws, link); err != nil {
		t.Fatal(err)
	}
	f.ctl.listed = nil
	if _, err := s.Apply("web"); !errors.Is(err, web.ErrSharesChanged) {
		t.Fatalf("Apply = %v, want ErrSharesChanged", err)
	}
	if f.ctl.listed != nil {
		t.Fatalf("the VM was handed %+v", f.ctl.listed)
	}
	if s.jobRunning() {
		t.Fatal("a job started")
	}
	// Put the link back: the same list applies.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(code, link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply("web"); err != nil {
		t.Fatalf("an unchanged list must apply: %v", err)
	}
	waitJob(t, s)
}

// #235 review: Apply hands the VM the paths its re-check already resolved, so
// they are not resolved a second time on the way in.
func TestApplyHandsTheVMTheKeysTheRecheckResolved(t *testing.T) {
	f := newSvcFixture(t)
	code := f.sub(t, "code")
	link := filepath.Join(f.home, "link")
	if err := os.Symlink(code, link); err != nil {
		t.Fatal(err)
	}
	s := f.svc(t)
	if _, _, err := s.Add(link, "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply("web"); err != nil {
		t.Fatal(err)
	}
	waitJob(t, s)
	if len(f.ctl.resolved) != 1 || f.ctl.resolved[0].Path != code || f.ctl.resolved[0].Mode != vmshares.RW {
		t.Fatalf("the VM was handed %+v, want %s resolved", f.ctl.resolved, code)
	}
}

// #312: init adds the workspace before `box setup` starts the VM. Box setup
// builds its own service over the same data dir, so it must boot the VM with a
// list that has the workspace, end "applied", and a second init run must find
// the folder covered and write nothing.
func TestShareAddedBeforeFirstSetupIsInTheFirstBootList(t *testing.T) {
	f := newSvcFixture(t)
	ws := f.sub(t, "proj")
	f.ctl.notSetUp = true // a fresh Mac: no VM yet

	initSvc := f.svc(t) // init's service: derives and saves the first list
	covered, err := initSvc.AddWorkspace(ws, "cli")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if covered != "" {
		t.Fatalf("setup: the derived first list must not hold the workspace, covered by %q", covered)
	}

	setupCtl := &fakeVMControl{notSetUp: true}
	f.ctl = setupCtl
	setupSvc := f.svc(t) // box setup's service, built before Provision
	if !listHas(setupCtl.listed, ws) {
		t.Fatalf("the VM would boot without the workspace: %+v", setupCtl.listed)
	}
	if v, err := setupSvc.View(); err != nil || v.State != "not_set_up" {
		t.Fatalf("before the boot: %+v %v", v, err)
	}

	// The VM boots with the list: its colima.yaml now has what was listed.
	setupCtl.notSetUp = false
	setupCtl.applied = append([]vmshares.Share{}, setupCtl.listed...)
	if v, err := setupSvc.View(); err != nil || v.State != "applied" || v.Added+v.Removed+v.Switched != 0 {
		t.Fatalf("after the first boot nothing may be pending: %+v %v", v, err)
	}

	// A re-run of init: covered, no second entry, still applied.
	before := len(setupSvc.Listed())
	rerun := f.svc(t)
	stamp := statShares(f.dir)
	covered, err = rerun.AddWorkspace(ws, "cli")
	if err != nil || covered == "" {
		t.Fatalf("re-run add must find the folder covered: %q %v", covered, err)
	}
	if statShares(f.dir) != stamp {
		t.Fatal("a re-run must not rewrite vm-shares.json")
	}
	if got := len(rerun.Listed()); got != before {
		t.Fatalf("the folder was listed twice: %d -> %d", before, got)
	}
	if v, err := rerun.View(); err != nil || v.State != "applied" {
		t.Fatalf("re-run: %+v %v", v, err)
	}
}

func listHas(l []vmshares.Share, path string) bool {
	for _, s := range l {
		if vmshares.Within(path, s.Path, true) && s.Mode == vmshares.RW {
			return true
		}
	}
	return false
}

// #383: AddCopyParent lists the folder private copies go in read & write, once,
// and takes in a copy listed on its own. It never takes in a read-only entry (an
// original, a context path or a memory folder kept there): the read & write
// share around it would let the box VM write it. Nothing is written then.
func TestAddCopyParentListsItReadWriteButNeverWidensAReadOnlyEntry(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.notSetUp = true
	parent := filepath.Join(f.home, "box-clones")
	s := f.svc(t)
	covered, err := s.AddCopyParent(parent, "cli")
	if err != nil || covered != "" || !listHas(s.Listed(), parent) {
		t.Fatalf("first add: covered=%q err=%v list=%+v", covered, err, s.Listed())
	}
	stamp := statShares(f.dir)
	if covered, err = s.AddCopyParent(parent, "cli"); err != nil || covered == "" || statShares(f.dir) != stamp {
		t.Fatalf("second add must find it listed and write nothing: covered=%q err=%v", covered, err)
	}

	// A copy shared on its own (vmshares.Derive does that beside an original) is taken in.
	g := newSvcFixture(t)
	g.ctl.notSetUp = true
	gp := filepath.Join(g.home, "box-clones")
	copyDir := g.sub(t, "box-clones/work")
	s = g.svc(t)
	if _, _, err := s.Add(copyDir, string(vmshares.RW), false, "web"); err != nil {
		t.Fatal(err)
	}
	if covered, err := s.AddCopyParent(gp, "cli"); err != nil || covered != "" || len(s.Listed()) != 1 || !listHas(s.Listed(), gp) {
		t.Fatalf("a rw copy inside: covered=%q err=%v list=%+v", covered, err, s.Listed())
	}

	// A read-only entry inside it: refused, list and file untouched.
	h := newSvcFixture(t)
	h.ctl.notSetUp = true
	hp := filepath.Join(h.home, "box-clones")
	orig := h.sub(t, "box-clones/original")
	s = h.svc(t)
	if _, _, err := s.Add(orig, string(vmshares.RO), false, "web"); err != nil {
		t.Fatal(err)
	}
	before, stamp := s.Listed(), statShares(h.dir)
	_, err = s.AddCopyParent(hp, "cli")
	if err == nil || !strings.Contains(err.Error(), "~/box-clones/original") || !strings.Contains(err.Error(), "read") {
		t.Fatalf("a read-only entry inside must refuse, naming it: %v", err)
	}
	if got := s.Listed(); len(got) != len(before) || got[0].Mode != vmshares.RO || statShares(h.dir) != stamp {
		t.Fatalf("the list changed: %+v", got)
	}

	// The folder itself listed read-only (the user's choice): left as it is, said.
	r := newSvcFixture(t)
	r.ctl.notSetUp = true
	rp := r.sub(t, "box-clones")
	s = r.svc(t)
	if _, _, err := s.Add(rp, string(vmshares.RO), false, "web"); err != nil {
		t.Fatal(err)
	}
	stamp = statShares(r.dir)
	if _, err := s.AddCopyParent(rp, "cli"); err == nil || !strings.Contains(err.Error(), "read-only") || statShares(r.dir) != stamp || s.Listed()[0].Mode != vmshares.RO {
		t.Fatalf("a read-only entry for the folder itself must stay read-only: %v %+v", err, s.Listed())
	}

	// Inside a read-only folder: vmshares.Add's own conflict, nothing written.
	k := newSvcFixture(t)
	k.ctl.notSetUp = true
	outer := k.sub(t, "stuff")
	s = k.svc(t)
	if _, _, err := s.Add(outer, string(vmshares.RO), false, "web"); err != nil {
		t.Fatal(err)
	}
	stamp = statShares(k.dir)
	if _, err := s.AddCopyParent(filepath.Join(outer, "box-clones"), "cli"); err == nil || statShares(k.dir) != stamp {
		t.Fatalf("a read & write folder inside a read-only one must refuse: %v", err)
	}
}

// AddWorkspace lists a workspace the first list does not hold, once; a second
// call finds it covered and a read-only entry for it is switched, not skipped.
func TestAddWorkspaceListsOnceAndSkipsACoveredFolder(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.notSetUp = true
	ws := f.sub(t, "proj")
	s := f.svc(t) // no profiles: the derived list does not hold ws
	if listHas(s.Listed(), ws) {
		t.Fatal("setup: the derived list must not hold the workspace")
	}
	covered, err := s.AddWorkspace(ws, "cli")
	if err != nil || covered != "" || !listHas(s.Listed(), ws) {
		t.Fatalf("first add: covered=%q err=%v list=%+v", covered, err, s.Listed())
	}
	n := len(s.Listed())
	stamp := statShares(f.dir)
	covered, err = s.AddWorkspace(ws, "cli")
	if err != nil || covered == "" || len(s.Listed()) != n || statShares(f.dir) != stamp {
		t.Fatalf("second add: covered=%q err=%v list=%+v", covered, err, s.Listed())
	}
	sub := filepath.Join(ws, "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if covered, err = s.AddWorkspace(sub, "cli"); err != nil || covered == "" {
		t.Fatalf("a folder inside a listed one is covered: covered=%q err=%v", covered, err)
	}
	if _, err := s.SetMode(ws, string(vmshares.RO), "web"); err != nil {
		t.Fatal(err)
	}
	if covered, err = s.AddWorkspace(ws, "cli"); err != nil || covered != "" || !listHas(s.Listed(), ws) {
		t.Fatalf("a read-only entry must become read & write: covered=%q err=%v list=%+v", covered, err, s.Listed())
	}
}

// #427: every answer that changes the folder list writes its row, in the
// asker's name, before the file is written.
func TestFolderChangesWriteAuditRows(t *testing.T) {
	f := newSvcFixture(t)
	a, b := f.sub(t, "a"), f.sub(t, "b")
	s := f.svc(t)
	if _, _, err := s.Add(a, "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Add(b, "ro", false, "bearer"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMode(b, "rw", "web"); err != nil {
		t.Fatal(err)
	}
	// Adding a listed folder again is a mode change, and the row says so.
	if _, _, err := s.Add(b, "ro", false, "cli"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remove(a, "web"); err != nil {
		t.Fatal(err)
	}
	// No row: a dry run, an add a listed folder already covers.
	if _, _, err := s.Add(f.sub(t, "c"), "rw", true, "web"); err != nil {
		t.Fatal(err)
	}
	if _, res, err := s.Add(filepath.Join(b, "sub"), "ro", false, "web"); err != nil || res.CoveredBy == "" {
		t.Fatalf("covered add: %+v %v", res, err)
	}
	want := []vmAuditRow{
		{"vm_folder_added", "~/a", "rw", "web"},
		{"vm_folder_added", "~/b", "ro", "bearer"},
		{"vm_folder_mode", "~/b", "rw", "web"},
		{"vm_folder_mode", "~/b", "ro", "cli"},
		{"vm_folder_removed", "~/a", "rw", "web"},
	}
	if got := f.audit.got(); !slices.Equal(got, want) {
		t.Fatalf("rows:\n got %+v\nwant %+v", got, want)
	}
}

// #427: the first list is CuliBox building the narrowest list from the user's
// profiles, not an answer: no row, and an audit store that cannot write does
// not stop it.
func TestFirstDeriveWritesNoAuditRow(t *testing.T) {
	f := newSvcFixture(t)
	f.profiles = []vmshares.Profile{{Name: "p", Workspace: f.sub(t, "a")}}
	f.audit.err = errors.New("audit.db is read-only")
	s := f.svc(t)
	if len(s.Listed()) != 1 || len(f.audit.got()) != 0 {
		t.Fatalf("listed %+v, rows %+v", s.Listed(), f.audit.got())
	}
}

// #427: a row that cannot be written refuses the change; the list file, the
// service's list and the VM's pending list stay as they were. With no audit
// hook at all the answer is the same.
func TestFolderChangeRefusedWhenTheRowCannotBeWritten(t *testing.T) {
	f := newSvcFixture(t)
	a, b := f.sub(t, "a"), f.sub(t, "b")
	f.profiles = []vmshares.Profile{{Name: "p", Workspace: a}}
	s := f.svc(t)
	listFile := filepath.Join(f.dir, vmshares.FileName)
	before, err := os.ReadFile(listFile)
	if err != nil {
		t.Fatal(err)
	}
	stamp := statShares(f.dir)
	listedBefore := slices.Clone(f.ctl.listed)
	for _, kind := range []string{"failing", "nil"} {
		if kind == "failing" {
			f.audit.err = errors.New("audit.db is read-only")
		} else {
			s.audit = nil
		}
		for name, run := range map[string]func() error{
			"add":        func() error { _, _, err := s.Add(b, "rw", false, "web"); return err },
			"mode":       func() error { _, err := s.SetMode(a, "ro", "web"); return err },
			"remove":     func() error { _, err := s.Remove(a, "web"); return err },
			"workspace":  func() error { _, err := s.AddWorkspace(b, "cli"); return err },
			"copyparent": func() error { _, err := s.AddCopyParent(b, "cli"); return err },
		} {
			err := run()
			if !errors.Is(err, web.ErrNotRecorded) || errors.Is(err, web.ErrApplyNotRecorded) {
				t.Errorf("%s/%s: err = %v, want web.ErrNotRecorded", kind, name, err)
			}
			after, _ := os.ReadFile(listFile)
			if !bytes.Equal(before, after) || statShares(f.dir) != stamp {
				t.Errorf("%s/%s changed vm-shares.json", kind, name)
			}
			if got := s.Listed(); len(got) != 1 || got[0].Path != a || got[0].Mode != vmshares.RW {
				t.Errorf("%s/%s changed the list: %+v", kind, name, got)
			}
			if !slices.Equal(f.ctl.listed, listedBefore) {
				t.Errorf("%s/%s handed the VM a new list: %+v", kind, name, f.ctl.listed)
			}
		}
	}
	if len(f.audit.got()) != 0 {
		t.Errorf("rows were written: %+v", f.audit.got())
	}
	// Once the audit store works again the same answer goes through.
	f.audit.err = nil
	s.audit = f.audit.fn
	if _, _, err := s.Add(b, "rw", false, "web"); err != nil || len(f.audit.got()) != 1 {
		t.Fatalf("after the store recovers: %v, rows %+v", err, f.audit.got())
	}
}

// #427: Apply writes its row, naming the sessions the restart ends, before the
// restart; a row that cannot be written leaves no job and no restart.
func TestApplyWritesItsRowBeforeTheRestart(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.names = []string{"alpha", "beta"}
	f.ctl.hold = make(chan struct{})
	s := f.svc(t)
	if _, err := s.Apply("web"); err != nil {
		t.Fatal(err)
	}
	// The job is held inside ctl.Apply, and the row is already there.
	want := []vmAuditRow{{"vm_folders_applied", "box-vm", "ended 2 sessions: alpha, beta", "web"}}
	if got := f.audit.got(); !slices.Equal(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
	close(f.ctl.hold)
	waitJob(t, s)

	f2 := newSvcFixture(t)
	f2.ctl.names = []string{"alpha"}
	s2 := f2.svc(t)
	f2.audit.err = errors.New("audit.db is read-only")
	if _, err := s2.Apply("cli"); !errors.Is(err, web.ErrApplyNotRecorded) {
		t.Fatalf("err = %v, want web.ErrApplyNotRecorded", err)
	}
	if _, ok := s2.ApplyStatus(); ok || f2.ctl.applies != 0 {
		t.Fatalf("a refused apply left a job (%v) or restarted (%d)", ok, f2.ctl.applies)
	}
	s2.audit = nil
	if _, err := s2.Apply("cli"); !errors.Is(err, web.ErrApplyNotRecorded) {
		t.Fatalf("nil hook: err = %v", err)
	}
	if f2.ctl.applies != 0 {
		t.Fatal("restarted with no audit hook")
	}
}

func TestEndedDetail(t *testing.T) {
	if got := endedDetail(nil); got != "ended 0 sessions" {
		t.Errorf("none: %q", got)
	}
	if got := endedDetail([]string{"ops"}); got != "ended 1 session: ops" {
		t.Errorf("one: %q", got)
	}
	if got := endedDetail([]string{"a", "b c"}); got != "ended 2 sessions: a, b c" {
		t.Errorf("two: %q", got)
	}
	var many []string
	for i := 0; i < 40; i++ {
		many = append(many, strings.Repeat("é", 10)) // 2-byte characters: the cut must not split one
	}
	got := endedDetail(many)
	if len(got) > 200 || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, "ended 40 sessions: ") {
		t.Errorf("cut: %d bytes %q", len(got), got)
	}
}

// #427: the real layer: a row that cannot be written stops the apply before
// the VM is touched (no colima call at all), and a written one names the boxes.
func TestLayerApplyAuditedBeforeTheVMIsTouched(t *testing.T) {
	l, fc, _ := applyLayer(t)
	sessions := func() []session.Info {
		return []session.Info{{Name: "ops", Runtime: "box"}, {Name: "gone", Runtime: "box", Exited: true}, {Name: "host", Runtime: "host"}}
	}
	f := bootVMFolders(l, config.Config{}, func() []config.AgentConfig { return nil }, func() []string { return nil }, sessions, nil)
	svc := f.(*vmShareSvc)
	callsBefore := len(fc.calls)
	if _, err := svc.Apply("web"); !errors.Is(err, web.ErrApplyNotRecorded) {
		t.Fatalf("no audit sink: err = %v", err)
	}
	rec := &vmAuditRec{err: errors.New("audit.db is read-only")}
	svc.audit = rec.fn
	if _, err := svc.Apply("web"); !errors.Is(err, web.ErrApplyNotRecorded) {
		t.Fatalf("failing audit: err = %v", err)
	}
	if len(fc.calls) != callsBefore || l.ctl.Applying() {
		t.Fatalf("the VM was touched: %q", fc.calls[callsBefore:])
	}
	rec.err = nil
	if _, err := svc.Apply("cli"); err != nil {
		t.Fatal(err)
	}
	if want := []vmAuditRow{{"vm_folders_applied", "box-vm", "ended 1 session: ops", "cli"}}; !slices.Equal(rec.got(), want) {
		t.Fatalf("rows %+v, want %+v", rec.got(), want)
	}
	waitJob(t, svc)
}

// #427: the CLI's audit hook is the lazy opener: audit.db is created by the
// first row (a machine that never had one), and one that cannot be opened
// refuses the change.
func TestVMAuditOfCreatesAuditDBAndRefusesWhenItCannotOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.db")
	rec := &lazyAudit{path: path}
	defer rec.Close()
	if _, err := os.Stat(path); err == nil {
		t.Fatal("audit.db existed before the first row")
	}
	if err := vmAuditOf(rec)("vm_folder_added", "~/a", "rw", "cli"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the first row did not create audit.db: %v", err)
	}
	bad := &lazyAudit{path: filepath.Join(dir, "no-such-dir", "audit.db")}
	if err := vmAuditOf(bad)("vm_folder_added", "~/a", "rw", "cli"); err == nil {
		t.Fatal("a row that cannot be written returned nil")
	}
}

func TestViewRowsSayHowEachBoxedProjectUsesTheFolder(t *testing.T) {
	f := newSvcFixture(t)
	code := f.sub(t, "code")
	s := f.svc(t) // an empty list: the folder is added by hand below
	if _, _, err := s.Add(code, "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	f.profiles = []vmshares.Profile{
		{Name: "b", Workspace: filepath.Join(code, "b"), ContextPaths: []string{filepath.Join(code, "docs")}},
		{Name: "a", Clone: true, CloneOf: filepath.Join(code, "o"), Workspace: filepath.Join(code, "copies", "a")},
	}
	f.ctl.applied = []vmshares.Share{{Path: code, Mode: vmshares.RW}}
	v, err := s.View()
	if err != nil || len(v.Rows) != 1 {
		t.Fatalf("%+v %v", v, err)
	}
	want := []web.VMFolderUse{{Profile: "a", As: "copies"}, {Profile: "a", As: "original"}, {Profile: "b", As: "workspace"}, {Profile: "b", As: "readable"}}
	if !reflect.DeepEqual(v.Rows[0].Uses, want) {
		t.Fatalf("uses = %+v", v.Rows[0].Uses)
	}
	if !reflect.DeepEqual(v.Rows[0].UsedBy, []string{"a", "b"}) {
		t.Fatalf("used_by = %v", v.Rows[0].UsedBy)
	}
}

func TestViewRowUsesIsEmptyForAFolderOnlyAHostProjectUses(t *testing.T) {
	f := newSvcFixture(t)
	notes := f.sub(t, "notes")
	cfg := config.Config{DefaultRuntime: config.RuntimeBox}
	all := []config.AgentConfig{{Name: "h", Runtime: config.RuntimeHost, DefaultCwd: notes, ContextPaths: []string{notes}}}
	f.profiles = vmProfiles(cfg, all)
	s := f.svc(t)
	if _, _, err := s.Add(notes, "ro", false, "web"); err != nil {
		t.Fatal(err)
	}
	f.ctl.applied = []vmshares.Share{{Path: notes, Mode: vmshares.RO}}
	v, _ := s.View()
	if len(v.Rows) != 1 || v.Rows[0].Uses == nil || len(v.Rows[0].Uses) != 0 || len(v.Rows[0].UsedBy) != 0 {
		t.Fatalf("a host-only folder must say it is in no box: %+v", v.Rows)
	}
}

func TestCheckStates(t *testing.T) {
	f := newSvcFixture(t)
	rw, ro, pend := f.sub(t, "rw"), f.sub(t, "ro"), f.sub(t, "pend")
	other := f.sub(t, "other")
	s := f.svc(t)
	f.ctl.applied = []vmshares.Share{{Path: rw, Mode: vmshares.RW}, {Path: ro, Mode: vmshares.RO}}
	if _, _, err := s.Add(pend, "rw", false, "web"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, state string
		readOnly    bool
	}{
		{rw, "shared", false},
		{filepath.Join(rw, "deep", "not-yet"), "shared", false},
		{ro, "shared", true},
		{pend, "pending", false},
		{filepath.Join(pend, "x"), "pending", false},
		{other, "not_shared", false},
		{f.home, "not_shared", false},
	} {
		st, r, err := s.Check(c.path)
		if err != nil || st != c.state || r != c.readOnly {
			t.Errorf("%s: %q ro=%v err=%v, want %q ro=%v", c.path, st, r, err, c.state, c.readOnly)
		}
	}
}

func TestCheckCaseAndTrailingSlashFollowTheBoxStartRule(t *testing.T) {
	f := newSvcFixture(t) // Fold: APFS
	notes := f.sub(t, "Notes")
	s := f.svc(t)
	f.ctl.applied = []vmshares.Share{{Path: notes, Mode: vmshares.RW}}
	for _, p := range []string{notes + "/", strings.ToLower(notes), strings.ToUpper(notes) + "/sub/"} {
		if st, _, err := s.Check(p); err != nil || st != "shared" {
			t.Errorf("%s: %q %v", p, st, err)
		}
	}
	f.env.Fold = false
	s2 := f.svc(t)
	if st, _, _ := s2.Check(strings.ToLower(notes)); st != "not_shared" {
		t.Errorf("without folding a different case is another folder: %q", st)
	}
}

func TestCheckFollowsASymlinkIntoAShare(t *testing.T) {
	f := newSvcFixture(t)
	real := f.sub(t, "real")
	link := filepath.Join(f.home, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	s := f.svc(t)
	f.ctl.applied = []vmshares.Share{{Path: real, Mode: vmshares.RW}}
	if st, _, _ := s.Check(link); st != "shared" {
		t.Errorf("a link into a share: %q", st)
	}
}

func TestCheckWholeHomeAndNotSetUp(t *testing.T) {
	f := newSvcFixture(t)
	a := f.sub(t, "a")
	s := f.svc(t)
	f.ctl.whole = true
	f.ctl.applied = []vmshares.Share{{Path: f.home, Mode: vmshares.RW}}
	if st, _, _ := s.Check(a); st != "shared" {
		t.Errorf("whole home: %q", st)
	}
	f.ctl.notSetUp, f.ctl.applied, f.ctl.whole = true, nil, false
	if st, _, err := s.Check(a); err != nil || st == "shared" {
		t.Errorf("no VM yet: %q %v", st, err)
	}
}

func TestCheckIgnoresAListThatCannotBeTrusted(t *testing.T) {
	f := newSvcFixture(t)
	a := f.sub(t, "a")
	if err := os.WriteFile(filepath.Join(f.dir, "vm-shares.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := f.svc(t)
	if st, _, _ := s.Check(a); st != "not_shared" {
		t.Errorf("corrupt list: %q", st)
	}
}

func TestBrokenVMFoldersCheckRefuses(t *testing.T) {
	b := brokenVMFolders{err: errors.New("boom")}
	if _, _, err := b.Check("/a"); err == nil {
		t.Fatal("a stub that cannot manage folders must not claim a state")
	}
}
