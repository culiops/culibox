package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/vmshares"
	"github.com/culiops/culibox/internal/web"
)

// vmControl is what the folder service needs from the box VM and the sessions.
// The real one wraps the box layer (layerVMControl); the UI demo has a fake.
type vmControl interface {
	// Applied is what the VM's written colima.yaml mounts (the data-root mounts
	// left out), whether that is the whole home folder, and whether the VM is
	// set up at all.
	Applied() (shares []vmshares.Share, wholeHome, setUp bool, err error)
	// SetListed hands the VM the folder list its next apply writes.
	SetListed([]vmshares.Share)
	// Apply stops the VM, rewrites its folders and starts it, then runs the
	// post-start checks. It reports each step as it goes.
	Apply(ctx context.Context, step func(name, state, sub string)) error
	// RunningBoxed names what a VM restart would end: the live boxed sessions
	// and the app runs in progress ("app run <project>/<app>", or "app step
	// <project>/<app>/<step>" while a step runs).
	// RunningCwds are the sessions' working folders (what a folder row counts).
	RunningBoxed() []string
	RunningCwds() []string
	// Applying is true while an Apply is in flight: spawns wait it out.
	Applying() bool
	// VMRunning is true while the VM is up (a failed apply is forgotten once the VM runs with the saved list).
	VMRunning() bool
	// ApplyLockHeld is true while an apply holds the cross-process apply lock
	// (another agent-box: the daemon, or `box share apply` from a terminal).
	ApplyLockHeld() bool
}

// dataPender is a vmControl that knows whether the VM still lacks one of the
// data folders CuliBox itself shares (layerVMControl; a fake has none).
type dataPender interface {
	DataPending() bool
	// DataPendingFolders names the data folders the VM lacks.
	DataPendingFolders() []string
}

// vmShareSvc owns the folder list (vm-shares.json) and the apply job. The
// daemon and a `box share` CLI each run one over the same file, so every view,
// write and apply first re-reads the file if it changed since this service
// last read or wrote it. One mutex covers the list, the file and the job.
type vmShareSvc struct {
	dataDir string
	env     vmshares.Env
	ctl     vmControl
	logf    func(string, ...any)
	// audit writes the row for a list change or an Apply before it happens
	// (#427). nil refuses every change and Apply, as clone.MergeRequest.Audit
	// does: a change that cannot be recorded does not happen.
	audit vmAuditFunc

	mu      sync.Mutex
	list    []vmshares.Share
	corrupt error
	file    fileStamp // vm-shares.json as last read or written; zero = none
	job     *web.VMApply
	jobAt   map[string]int64 // step name -> start, unix ms
	nextID  int

	profiles func() []vmshares.Profile
	recorded func() []string

	closeAudit func() error // the CLI's own audit.db handle; nil in the daemon
}

// Close releases what the service itself opened: the CLI's audit.db handle.
func (s *vmShareSvc) Close() error {
	if s.closeAudit == nil {
		return nil
	}
	return s.closeAudit()
}

var _ web.VMFolders = (*vmShareSvc)(nil)

// newVMShareSvc loads vm-shares.json, or derives and saves it on the first run
// (the narrowest list that keeps today's profiles working). A damaged file is
// never overwritten: the service reports it and refuses every write and apply.
// memoryDirs may be nil.
func newVMShareSvc(dataDir string, env vmshares.Env, ctl vmControl, profiles func() []vmshares.Profile, recorded func() []string, memoryDirs func() []string, audit vmAuditFunc, logf func(string, ...any)) (*vmShareSvc, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := &vmShareSvc{dataDir: dataDir, env: env, ctl: ctl, logf: logf, audit: audit, profiles: profiles, recorded: recorded}
	list, exists, err := vmshares.Load(dataDir)
	switch {
	case errors.Is(err, vmshares.ErrCorrupt):
		s.corrupt = err
		s.file = statShares(dataDir) // re-read only once it changes
		logf("box VM folders: %v; the list is left alone and cannot be changed until it is fixed", err)
		return s, nil
	case err != nil:
		return nil, err
	case exists:
		out, skipped := vmshares.Normalize(list, env)
		for _, k := range skipped {
			logf("box VM folders: skipping %s: %s", k.Path, k.Reason)
		}
		s.list = out
	default:
		// No audit row for this first list: CuliBox builds it from the profiles
		// the user already made, so it is not an answer the user gave. It is
		// also the narrowest list, the one that keeps today's profiles working.
		in := vmshares.DeriveInput{Profiles: profiles(), Env: env}
		if recorded != nil {
			in.Recorded = recorded()
		}
		if memoryDirs != nil {
			in.MemoryDirs = memoryDirs()
		}
		out, skipped := vmshares.Derive(in)
		for _, k := range skipped {
			logf("box VM folders: skipping %s: %s", k.Path, k.Reason)
		}
		for _, d := range vmshares.CopyParents(in.Profiles) {
			if err := os.MkdirAll(d, 0o700); err != nil {
				logf("box VM folders: cannot create %s: %v", d, err)
			}
		}
		if err := vmshares.Save(dataDir, out); err != nil {
			return nil, fmt.Errorf("saving the first folder list: %w", err)
		}
		s.list = out
	}
	s.file = statShares(dataDir)
	ctl.SetListed(append([]vmshares.Share{}, s.list...))
	return s, nil
}

// fileStamp identifies one version of vm-shares.json.
type fileStamp struct {
	mtime time.Time
	size  int64
	ino   uint64
	ok    bool
}

func statShares(dataDir string) fileStamp {
	fi, err := os.Lstat(filepath.Join(dataDir, vmshares.FileName))
	if err != nil {
		return fileStamp{}
	}
	st := fileStamp{mtime: fi.ModTime(), size: fi.Size(), ok: true}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st.ino = uint64(sys.Ino)
	}
	return st
}

// reload re-reads vm-shares.json when another process changed it (its mtime,
// size or inode differ from what this service last read or wrote). The
// caller holds s.mu. A missing file keeps the list in memory; a damaged one
// makes the service refuse writes, as at boot.
func (s *vmShareSvc) reload() {
	now := statShares(s.dataDir)
	if now == s.file || !now.ok {
		return
	}
	list, _, err := vmshares.Load(s.dataDir)
	switch {
	case errors.Is(err, vmshares.ErrCorrupt):
		s.corrupt = err
		s.logf("box VM folders: %v; the list is left alone and cannot be changed until it is fixed", err)
	case err != nil:
		s.logf("box VM folders: re-reading the folder list: %v", err)
		return
	default:
		out, skipped := vmshares.Normalize(list, s.env)
		for _, k := range skipped {
			s.logf("box VM folders: skipping %s: %s", k.Path, k.Reason)
		}
		s.list, s.corrupt = out, nil
		s.ctl.SetListed(append([]vmshares.Share{}, out...))
	}
	s.file = now
}

// Listed is a copy of the saved list.
func (s *vmShareSvc) Listed() []vmshares.Share {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]vmshares.Share{}, s.list...)
}

func (s *vmShareSvc) running() bool { return s.job != nil && s.job.State == "running" }

// vmAuditFunc records one answer about the box VM's folders: action, the
// folder's display name (or box-vm for an apply), a short detail, and who asked.
// It must return before the change it names happens.
type vmAuditFunc func(action, name, detail, actor string) error

// The audit rows of the folder list (kind "vm").
const (
	vmActAdded   = "vm_folder_added"
	vmActMode    = "vm_folder_mode"
	vmActRemoved = "vm_folder_removed"
	vmActApplied = "vm_folders_applied"
	vmApplyName  = "box-vm"
	vmDetailMax  = 200 // the audit store's cap on a detail, in bytes
)

// vmActorCLI is who the audit names for a `culibox box share` command and for
// `culibox init`.
const vmActorCLI = "cli"

// vmActorStart is who the audit names when a stopped box VM gets a data folder
// of CuliBox's own at its start (boxvm.VM.SetDataMountsHook), with no one pressing Apply.
const vmActorStart = "start"

// vmDataMountsHook is the hook of that start: it records the apply row first, as
// an apply does, and refuses (so nothing is written) when the row cannot be
// recorded. A nil audit records nothing and allows it.
func vmDataMountsHook(audit vmAuditFunc) func([]boxvm.Mount) error {
	return func(missing []boxvm.Mount) error {
		if audit == nil {
			return nil
		}
		names := make([]string, len(missing))
		for i, m := range missing {
			names[i] = filepath.Base(m.Location)
		}
		return audit(vmActApplied, vmApplyName, "added "+strings.Join(names, ", ")+" to the stopped box VM at its start; no sessions ended", vmActorStart)
	}
}

// vmAuditKind is the kind of every folder-list row in the credential audit.
const vmAuditKind = "vm"

// vmAuditOf adapts a credential-audit recorder (the lazy audit.db opener) to
// the hook the folder service calls before every change and apply.
func vmAuditOf(rec interface {
	RecordCred(broker.CredEvent) error
}) vmAuditFunc {
	return func(action, name, detail, actor string) error {
		return rec.RecordCred(broker.CredEvent{Action: action, Kind: vmAuditKind, Name: name, Actor: actor, Detail: detail})
	}
}

// vmEvent is the audit row a list change owes: set by the change when it will
// write, nil when it writes nothing (a dry run, a covered add).
type vmEvent struct{ action, name, detail string }

// record writes the row, or refuses when there is no audit sink or it fails.
// The cause goes to the log; the caller gets the web.ErrNotRecorded sentinel
// (base) wrapped with it. The caller holds s.mu.
func (s *vmShareSvc) record(base error, action, name, detail, actor string) error {
	err := errors.New("no audit store")
	if s.audit != nil {
		err = s.audit(action, name, detail, actor)
	}
	if err == nil {
		return nil
	}
	s.logf("box VM folders: not recording %s %s: %v", action, name, err)
	return &notRecordedError{base: base, cause: err}
}

// notRecordedError is web.ErrNotRecorded / ErrApplyNotRecorded with the cause
// the log and the CLI carry (the page shows only the base sentence).
type notRecordedError struct{ base, cause error }

func (e *notRecordedError) Error() string { return e.base.Error() + " (" + e.cause.Error() + ")" }
func (e *notRecordedError) Unwrap() error { return e.base }

// shareName is a listed folder as the audit names it: its display form, the
// listed spelling when path matches an entry of list.
func (s *vmShareSvc) shareName(list []vmshares.Share, path string) string {
	want := s.key(path)
	for _, e := range list {
		if s.key(e.Path) == want {
			path = e.Path
			break
		}
	}
	return vmshares.Display(path, s.env.Home)
}

// write checks that the list may change, runs change on a copy, writes the
// audit row change returned (as actor, before anything is saved: a row that
// cannot be written refuses the change and leaves the file alone), then saves
// and hands over the result. A change with no row (a covered add, a dry run)
// writes and saves nothing.
func (s *vmShareSvc) write(actor string, change func(list []vmshares.Share) ([]vmshares.Share, *vmEvent, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reload()
	if s.corrupt != nil {
		return web.ErrListCorrupt
	}
	if s.running() {
		return web.ErrApplyRunning
	}
	next, ev, err := change(append([]vmshares.Share{}, s.list...))
	if err != nil || ev == nil {
		return err
	}
	if err := s.record(web.ErrNotRecorded, ev.action, ev.name, ev.detail, actor); err != nil {
		return err
	}
	if err := vmshares.Save(s.dataDir, next); err != nil {
		return err
	}
	s.file = statShares(s.dataDir)
	s.list = next
	s.ctl.SetListed(append([]vmshares.Share{}, next...))
	return nil
}

func parseMode(m string) (vmshares.Mode, error) {
	switch vmshares.Mode(m) {
	case vmshares.RW, vmshares.RO:
		return vmshares.Mode(m), nil
	}
	return "", web.ErrVMBadMode
}

func (s *vmShareSvc) Add(typed, mode string, dryRun bool, actor string) (web.VMFoldersView, web.VMAddResult, error) {
	var res web.VMAddResult
	m, err := parseMode(mode)
	if err != nil {
		return web.VMFoldersView{}, res, err
	}
	p, err := vmshares.Expand(typed, s.env.Home)
	if err != nil {
		return web.VMFoldersView{}, res, err
	}
	err = s.write(actor, func(list []vmshares.Share) ([]vmshares.Share, *vmEvent, error) {
		out, err := vmshares.Add(list, vmshares.Share{Path: p, Mode: m}, s.env)
		if err != nil {
			return nil, nil, err
		}
		res = web.VMAddResult{CoveredBy: out.CoveredBy, Absorbed: out.Absorbed}
		if res.Absorbed == nil {
			res.Absorbed = []string{}
		}
		if dryRun || out.CoveredBy != "" {
			return out.List, nil, nil
		}
		return out.List, s.addEvent(list, p, m), nil
	})
	if err != nil {
		return web.VMFoldersView{}, res, err
	}
	v, err := s.View()
	return v, res, err
}

// AddWorkspace makes sure the list gives a boxed workspace read & write. It
// returns the listed folder that already does ("" when it was added), and then
// writes nothing: a re-run of `culibox init` must not rewrite the list, and
// vmshares.Add treats a folder that is already listed as a mode change, not as
// "covered".
func (s *vmShareSvc) AddWorkspace(typed, actor string) (string, error) {
	p, err := vmshares.Expand(typed, s.env.Home)
	if err != nil {
		return "", err
	}
	want := s.key(p)
	for _, e := range s.Listed() {
		if e.Mode == vmshares.RW && s.key(e.Path) == want {
			return e.Path, nil
		}
	}
	_, res, err := s.Add(p, string(vmshares.RW), false, actor)
	return res.CoveredBy, err
}

// AddCopyParent makes sure the list gives the folder private copies are made
// in read & write (#383), as AddWorkspace does for a workspace: it returns the
// listed folder that already does ("" when it was added). Unlike AddWorkspace
// it never makes a read-only entry writable, and says why instead of adding:
// the folder itself listed read-only (the user's choice), or an entry inside it
// listed read-only (an original, a context path or a memory folder kept
// there), which a read & write share around it would let the box VM write (the
// case vmshares.Derive skips for a copy kept beside its original).
func (s *vmShareSvc) AddCopyParent(typed, actor string) (string, error) {
	p, err := vmshares.Expand(typed, s.env.Home)
	if err != nil {
		return "", err
	}
	want := s.key(p)
	for _, e := range s.Listed() {
		if e.Mode == vmshares.RW && s.key(e.Path) == want {
			return e.Path, nil
		}
	}
	covered := ""
	err = s.write(actor, func(list []vmshares.Share) ([]vmshares.Share, *vmEvent, error) {
		for _, e := range list {
			if e.Mode == vmshares.RO && s.key(e.Path) == want {
				return nil, nil, fmt.Errorf("%s is shared read-only; switch it to read & write in Settings › VM folders if copies should go there", vmshares.Display(e.Path, s.env.Home))
			}
		}
		out, err := vmshares.Add(list, vmshares.Share{Path: p, Mode: vmshares.RW}, s.env)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range out.Absorbed {
			for _, e := range list {
				if e.Path == a && e.Mode == vmshares.RO {
					return nil, nil, fmt.Errorf("%s holds %s, which the box VM may only read", vmshares.Display(p, s.env.Home), vmshares.Display(a, s.env.Home))
				}
			}
		}
		covered = out.CoveredBy
		if covered != "" {
			return out.List, nil, nil
		}
		return out.List, s.addEvent(list, p, vmshares.RW), nil
	})
	return covered, err
}

// addEvent is the row for adding p in mode m to list: vmshares.Add treats a
// folder that is already listed as a mode change, and the row says so.
func (s *vmShareSvc) addEvent(list []vmshares.Share, p string, m vmshares.Mode) *vmEvent {
	want := s.key(p)
	for _, e := range list {
		if s.key(e.Path) == want {
			return &vmEvent{vmActMode, s.shareName(list, p), string(m)}
		}
	}
	return &vmEvent{vmActAdded, vmshares.Display(p, s.env.Home), string(m)}
}

func (s *vmShareSvc) SetMode(path, mode, actor string) (web.VMFoldersView, error) {
	m, err := parseMode(mode)
	if err != nil {
		return web.VMFoldersView{}, err
	}
	err = s.write(actor, func(list []vmshares.Share) ([]vmshares.Share, *vmEvent, error) {
		out, err := vmshares.SetMode(list, path, m, s.env)
		if err != nil {
			return nil, nil, err
		}
		return out, &vmEvent{vmActMode, s.shareName(list, path), string(m)}, nil
	})
	if err != nil {
		return web.VMFoldersView{}, err
	}
	return s.View()
}

func (s *vmShareSvc) Remove(path, actor string) (web.VMFoldersView, error) {
	err := s.write(actor, func(list []vmshares.Share) ([]vmshares.Share, *vmEvent, error) {
		out, err := vmshares.Remove(list, path, s.env.Fold)
		if err != nil {
			return nil, nil, err
		}
		// The detail is the mode the folder had: what the VM stops seeing.
		return out, &vmEvent{vmActRemoved, s.shareName(list, path), s.modeOf(list, path)}, nil
	})
	if err != nil {
		return web.VMFoldersView{}, err
	}
	return s.View()
}

// modeOf is the listed mode of path, "" when it is not listed.
func (s *vmShareSvc) modeOf(list []vmshares.Share, path string) string {
	want := s.key(path)
	for _, e := range list {
		if s.key(e.Path) == want {
			return string(e.Mode)
		}
	}
	return ""
}

func (s *vmShareSvc) key(p string) string {
	p = vmshares.Resolve(p)
	if s.env.Fold {
		return strings.ToLower(p)
	}
	return p
}

// View is the page: the saved list against what the VM has applied.
func (s *vmShareSvc) View() (web.VMFoldersView, error) {
	s.mu.Lock()
	s.reload()
	list := append([]vmshares.Share{}, s.list...)
	corrupt := s.corrupt
	job := s.jobCopy()
	s.mu.Unlock()
	if job != nil && job.State == "failed" && s.failureSuperseded(job, list) {
		job = nil
	}

	applied, whole, setUp, err := s.ctl.Applied()
	if err != nil {
		return web.VMFoldersView{}, err
	}
	var profiles []vmshares.Profile
	if s.profiles != nil {
		profiles = s.profiles()
	}
	var recorded []string
	if s.recorded != nil {
		recorded = s.recorded()
	}
	v := web.VMFoldersView{Rows: []web.VMFolderRow{}, DataRoot: s.env.DataRoot, RunningBoxed: s.ctl.RunningBoxed(), Apply: job}
	if v.RunningBoxed == nil {
		v.RunningBoxed = []string{}
	}
	if corrupt != nil {
		v.ListError = corrupt.Error()
	}
	cwds := s.ctl.RunningCwds()
	row := func(r vmshares.Row, pending string) web.VMFolderRow {
		n := 0
		for _, c := range cwds {
			if vmshares.Within(c, r.Path, s.env.Fold) {
				n++
			}
		}
		used := r.UsedBy
		if used == nil {
			used = []string{}
		}
		uses := make([]web.VMFolderUse, 0, len(r.Uses))
		for _, u := range r.Uses {
			uses = append(uses, web.VMFolderUse{Profile: u.Profile, As: u.As})
		}
		return web.VMFolderRow{Path: r.Path, Display: r.Display, Mode: string(r.Mode), Origin: r.Origin, UsedBy: used, Uses: uses, Running: n, Pending: pending}
	}
	describe := func(l []vmshares.Share) []vmshares.Row {
		return vmshares.Describe(l, profiles, recorded, s.env.Home, s.env.Fold)
	}
	switch {
	case corrupt != nil || !setUp || whole:
		// No apply is offered here, so a missing data folder (DataPending) is not
		// looked at: a damaged list has nothing trustworthy to apply, and a VM that
		// is not set up or shares the whole home has its own state. `culibox
		// doctor` still says the folder list changed.
		// Rows are unmarked: the saved list cannot be trusted (corrupt), or there
		// is nothing applied to compare it with. The VM's own state still shows.
		src := list
		if corrupt != nil {
			src = applied
		}
		for _, r := range describe(src) {
			v.Rows = append(v.Rows, row(r, ""))
		}
		switch {
		case !setUp:
			v.State = "not_set_up"
		case whole:
			v.State = "whole_home"
		default:
			v.State = "applied"
		}
	default:
		have := map[string]vmshares.Mode{}
		for _, a := range applied {
			have[s.key(a.Path)] = a.Mode
		}
		want := map[string]bool{}
		for _, r := range describe(list) {
			k := s.key(r.Path)
			want[k] = true
			pending := ""
			switch m, ok := have[k]; {
			case !ok:
				pending = "added"
				v.Added++
			case m != r.Mode:
				pending = "switched"
				v.Switched++
			}
			v.Rows = append(v.Rows, row(r, pending))
		}
		var gone []vmshares.Share
		for _, a := range applied {
			if !want[s.key(a.Path)] {
				gone = append(gone, a)
			}
		}
		for _, r := range describe(gone) {
			v.Rows = append(v.Rows, row(r, "removed"))
			v.Removed++
		}
		keys := make(map[string]string, len(v.Rows))
		for _, r := range v.Rows {
			keys[r.Path] = s.key(r.Path)
		}
		sort.SliceStable(v.Rows, func(i, j int) bool { return keys[v.Rows[i].Path] < keys[v.Rows[j].Path] })
		v.State = "applied"
		// A data folder CuliBox shares that the VM does not have yet is an apply
		// the user's own list does not show.
		if dp, ok := s.ctl.(dataPender); ok && dp.DataPending() {
			v.DataPending, v.DataPendingFolders = true, dp.DataPendingFolders()
		}
		if v.Added+v.Removed+v.Switched > 0 || v.DataPending {
			v.State = "pending"
		}
	}
	return v, nil
}

// Check says whether a box start could use path today, by the rule a start
// uses (box.ShareView.Check over what the VM has applied and what the user
// listed): "shared", "pending" (listed, not applied yet) or "not_shared".
// readOnly is true for a shared path the VM mounts read-only. A damaged list
// counts for nothing, as in View. The path must be absolute.
func (s *vmShareSvc) Check(path string) (string, bool, error) {
	if !filepath.IsAbs(path) {
		return "", false, &vmshares.Refused{Path: path, Kind: vmshares.KindRelative, Reason: "the path must be absolute"}
	}
	s.mu.Lock()
	s.reload()
	list := append([]vmshares.Share{}, s.list...)
	corrupt := s.corrupt
	s.mu.Unlock()
	applied, _, _, err := s.ctl.Applied()
	if err != nil {
		return "", false, err
	}
	v := box.ShareView{Home: s.env.Home, Fold: s.env.Fold}
	for _, a := range applied {
		v.Applied = append(v.Applied, box.VMShare{Path: a.Path, Writable: a.Mode == vmshares.RW})
	}
	if corrupt == nil {
		for _, l := range list {
			v.Listed = append(v.Listed, box.VMShare{Path: l.Path, Writable: l.Mode == vmshares.RW})
		}
	}
	abs := vmshares.Resolve(path)
	var ns *box.NotSharedError
	if err := v.Check(abs, false); !errors.As(err, &ns) {
		if err != nil {
			return "", false, err
		}
		// Shared: read-only when no applied folder over it is writable.
		ro := errors.As(v.Check(abs, true), &ns) && ns.ReadOnly
		return "shared", ro, nil
	}
	if ns.Pending {
		return "pending", false, nil
	}
	return "not_shared", false, nil
}

// vmProfiles maps the merged profiles to what shares care about: boxed ones only.
// memRoot is the config bundle source ("" with the bundle off).
func vmProfiles(cfg config.Config, all []config.AgentConfig) []vmshares.Profile {
	out := []vmshares.Profile{}
	for _, a := range all {
		if cfg.RuntimeFor(a) != config.RuntimeBox {
			continue
		}
		out = append(out, vmshares.Profile{Name: a.Name, Workspace: a.DefaultCwd, CloneOf: a.CloneOf, Clone: a.CloneOf != "", ContextPaths: a.ContextPaths})
	}
	return out
}

// vmMemoryDirs are the project-memory folders of the clone profiles' originals.
func vmMemoryDirs(memRoot string, profiles []vmshares.Profile) []string {
	out := []string{}
	if !filepath.IsAbs(memRoot) {
		return out
	}
	for _, p := range profiles {
		if p.Clone {
			out = append(out, clone.MemoryDir(memRoot, p.CloneOf))
		}
	}
	return out
}

// bootVMFolders builds the folder service on macOS and logs the whole-home
// warning; nil (never a typed nil) without a VM. A failure to build is logged and
// leaves the VM with the list bootShares read.
func bootVMFolders(layer *boxLayer, cfg config.Config, all func() []config.AgentConfig, recorded func() []string, memRoot string, sessions func() []session.Info, audit vmAuditFunc) web.VMFolders {
	if layer == nil || layer.vm == nil {
		return nil
	}
	vc := layer.vm.Config()
	ctl := newLayerVMControl(layer, sessions)
	profiles := func() []vmshares.Profile { return vmProfiles(cfg, all()) }
	svc, err := newVMShareSvc(layer.dataDir, vmshares.Env{Home: vc.Home, DataRoot: vc.Root, Fold: vc.Fold, Protected: layer.protected}, ctl, profiles, recorded,
		func() []string { return vmMemoryDirs(memRoot, profiles()) }, audit, log.Printf)
	if err != nil {
		log.Printf("box VM folders: %v; the folder list cannot be managed from here", err)
		// Every share refusal points to Settings › VM folders: keep the page,
		// saying why, and refuse every change with the same error.
		return brokenVMFolders{err: err, dataRoot: vc.Root}
	}
	if _, whole, setUp, err := ctl.Applied(); err == nil && setUp && whole {
		log.Print(vmshares.WholeHomeLine(len(svc.Listed())))
	}
	ctl.jobRunning = svc.jobRunning
	return svc
}

// brokenVMFolders is the VM folders page when the folder service could not be
// built at boot: it shows the boot error and refuses every change and apply
// with it.
type brokenVMFolders struct {
	err      error
	dataRoot string
}

var _ web.VMFolders = brokenVMFolders{}

func (b brokenVMFolders) View() (web.VMFoldersView, error) {
	return web.VMFoldersView{State: "not_set_up", ListError: b.err.Error(), Rows: []web.VMFolderRow{},
		RunningBoxed: []string{}, DataRoot: b.dataRoot}, nil
}

func (b brokenVMFolders) Add(string, string, bool, string) (web.VMFoldersView, web.VMAddResult, error) {
	return web.VMFoldersView{}, web.VMAddResult{}, b.err
}

func (b brokenVMFolders) SetMode(string, string, string) (web.VMFoldersView, error) {
	return web.VMFoldersView{}, b.err
}

func (b brokenVMFolders) Remove(string, string) (web.VMFoldersView, error) {
	return web.VMFoldersView{}, b.err
}
func (b brokenVMFolders) Check(string) (string, bool, error) { return "", false, b.err }
func (b brokenVMFolders) Apply(string) (web.VMApply, error)  { return web.VMApply{}, b.err }
func (b brokenVMFolders) ApplyStatus() (web.VMApply, bool)   { return web.VMApply{}, false }
