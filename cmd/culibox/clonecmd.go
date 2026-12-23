package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxedws"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/extraca"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/store"
)

// cloneFetch and cloneBackends are swappable so the command is testable without
// docker or git.
var (
	cloneFetch    = clone.Fetch
	cloneBackends = realCloneBackends
)

// realCloneBackends finds host git and the docker CLI the way the daemon does.
func realCloneBackends(cfg config.Config, goos, dataDir, home string, protected []box.ProtectedDir) (clone.Git, clone.Docker, error) {
	g, err := clone.NewExecGit()
	if err != nil {
		return nil, nil, err
	}
	d, err := cloneDocker(context.Background(), cfg, goos, dataDir, home, boxvm.ExecRunner{}, protected)
	if err != nil {
		return nil, nil, err
	}
	return g, d, nil
}

// cloneDocker is the docker the bundle container runs on: the box layer's, as
// in the daemon, so on macOS the box VM's (where the clone is shared). It never
// starts the VM: a CLI starting colima beside a serving daemon could race its
// own start, so a stopped VM is refused with the way to start it. protected is
// the same list serve builds, so the layer reads the folder list as serve does.
func cloneDocker(ctx context.Context, cfg config.Config, goos, dataDir, home string, runner boxvm.Runner, protected []box.ProtectedDir) (clone.Docker, error) {
	l, err := newBoxLayer(cfg, dataDir, home, goos, runner, protected)
	if err != nil {
		return nil, err
	}
	if l.vmStopped(ctx) {
		return nil, errors.New("the box VM is not running; start it with `culibox box setup` (or any boxed session), then run clone fetch again")
	}
	// The bundle container runs the box image: an upgraded install whose image
	// still has only the pre-rename default name gets the new one (a no-op
	// when box_image is set).
	l.adoptImage(ctx)
	return clone.ExecDocker{Bin: l.dockerBin, Args: l.dockerArgs}, nil
}

// boxedRecordError is cliCloneOwner's refusal to read the boxed-workspace
// record (corrupt, or from a newer CuliBox); any other error is the profile store's.
type boxedRecordError struct{ err error }

func (e *boxedRecordError) Error() string { return "boxed workspace record: " + e.err.Error() }
func (e *boxedRecordError) Unwrap() error { return e.err }

// cliCloneOwner is what the CLI knows about clone profiles without a daemon:
// every profile (the store read-only, then the config seeds it does not hold,
// as in the daemon) and the cloneHooks whose checkOf refuses a box-owned
// clone_of. The record of boxed workspaces is read too: a folder boxed in place
// without git is never a clone source, and an unreadable record fails closed, as
// in the daemon. `clone fetch` and `doctor` both use it.
func cliCloneOwner(cfg config.Config, dataDir string) (all []config.AgentConfig, owner *cloneHooks, err error) {
	st, err := store.Open(profilesPathFor(cfg, dataDir))
	if err != nil {
		return nil, nil, err
	}
	all = st.List()
	have := map[string]bool{}
	for _, s := range all {
		have[s.Name] = true
	}
	for _, s := range cfg.Agents {
		if !have[s.Name] {
			all = append(all, s)
		}
	}
	boxed, _, err := boxedws.Open(dataDir, nil)
	if err != nil {
		return nil, nil, &boxedRecordError{err}
	}
	owner = &cloneHooks{
		clones: func() []config.Clone { return launcher.ClonesOf(all) },
		file:   filepath.Join(dataDir, cloneDirsFile),
		boxed:  boxed,
	}
	return all, owner, nil
}

// runClone serves `agent-box clone fetch`: it brings a clone-mode profile's
// branch home as box/<branch> in clone_of. It reads the profile store without
// writing it, so it is safe to run while agent-box serves (a daemon restart aborts it; rerun).
func runClone(a cliArgs, cfg config.Config, home, goos string, cfgFiles []string, w io.Writer) int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(w, "culibox clone: "+format+"\n", args...)
		return 1
	}
	dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home))
	if err != nil {
		return fail("%v", err)
	}
	// clone_of must be host-owned: a box-written .git there would run its hooks
	// in the host git calls below. Same live-profiles + clone-dirs-record check
	// as the daemon, read-only.
	all, owner, err := cliCloneOwner(cfg, dataDir)
	if err != nil {
		return fail("%v", err)
	}
	// The store overrides a config seed of the same name, as in the daemon:
	// all lists the store first, then the seeds it does not hold.
	var p config.AgentConfig
	ok := false
	for _, s := range all {
		if s.Name == a.Profile {
			p, ok = s, true
			break
		}
	}
	if !ok {
		return fail("unknown profile %q", a.Profile)
	}
	defs := make(map[string]config.OptionDef, len(cfg.Options))
	for _, o := range cfg.Options {
		defs[o.Key] = o
	}
	p.Box = config.BoxConfig{}  // retired per-profile box.image: ignored on load, as in the daemon
	p.Env = withoutCAEnv(p.Env) // a stored CA env name is dropped at spawn; only a save refuses it
	if err := config.ValidateProfile(p, defs); err != nil {
		return fail("%v", err)
	}
	c, err := p.Clone()
	if err != nil {
		return fail("%v", err)
	}
	if c == nil {
		return fail("profile %q has no clone_of", a.Profile)
	}
	if err := owner.checkOf(c.Of); err != nil {
		return fail("%v", err)
	}
	protected := protectedDirsOf(cfg, dataDir, cfgFiles)
	g, d, err := cloneBackends(cfg, goos, dataDir, home, protected)
	if err != nil {
		return fail("%v", err)
	}
	// Ctrl-C / SIGTERM cancel the fetch so its deferred cleanup runs: without
	// this the process dies at once and leaves up to 512 MiB under clone-fetch.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// audit.db is opened by the first row, so a machine that has none yet gets
	// it here (the `culibox store` pattern).
	audit := &lazyAudit{path: filepath.Join(dataDir, "audit.db")}
	defer audit.Close()
	res, err := cloneFetch(ctx, g, d, clone.FetchRequest{
		Clone:     *c,
		Branch:    a.Branch,
		Base:      a.Base,
		Image:     cfg.BoxImageOrDefault(), // D10: the global image, not a per-profile one
		Instance:  cfg.BoxInstance(),
		TempDir:   filepath.Join(dataDir, "clone-fetch"),
		Home:      home,
		Protected: protected,

		DataDir:         dataDir,
		AllowOldHistory: a.AllowOldHistory,
		FromCLI:         true,
		BeforeOverride:  cliOverride(audit, dataDir, c.Dir, p.Name),
	})
	// What moved is recorded whenever the ref did, also when a later step failed.
	var auditWarn string
	if res.Ref != "" {
		if rerr := audit.RecordCred(broker.CredEvent{Action: "clone_fetch", Kind: "clone", Name: p.Name, Actor: cliActor,
			Detail: moveDetail(res.Old, res.Tip, a.Branch)}); rerr != nil {
			auditWarn = fmt.Sprintf("WARN: could not record the fetch in the audit log: %s\n", clone.Sanitize(rerr.Error()))
		}
	}
	// Fetching a branch by name asks for it back, also one that was deleted
	// here: without this a later return would treat it as deleted work still.
	// Its own context: a Ctrl-C after the ref moved must not keep the entry.
	if res.Ref != "" {
		fctx, cancel := context.WithTimeout(context.Background(), cameHomeLockWait)
		_, ferr := clone.ForgetDeleted(fctx, dataDir, c.Of, a.Branch, "")
		cancel()
		if ferr != nil {
			auditWarn += fmt.Sprintf("WARN: could not take %s off the list of deleted branches: %s\n", a.Branch, clone.Sanitize(ferr.Error()))
		}
	}
	hb := newHandbackHooks(dataDir, nil)
	if err != nil {
		if res.Ref != "" {
			// The ref moved and a later step failed: the branch is home, so what it
			// flagged is shown before the failure.
			io.WriteString(w, auditWarn)
			reportFlags(w, hb, c.Of, a.Branch, strings.TrimPrefix(res.Ref, "refs/heads/"), res.Handback)
		}
		return fail("%v", err)
	}
	ref := strings.TrimPrefix(res.Ref, "refs/heads/")
	// The branch is home now: its not-home entry would only mislead the profile
	// row. Best effort; a state that cannot be rewritten is the next return's to fix.
	forgetErr := clone.ForgetNotHome(dataDir, c.Dir, a.Branch)
	fmt.Fprintf(w, "fetched %s (%d commit(s) not on %s):\n", ref, len(res.Commits), a.Base)
	for _, line := range res.Commits {
		fmt.Fprintf(w, "  %s\n", line)
	}
	for _, warn := range res.Warnings {
		fmt.Fprintf(w, "WARN: %s\n", warn)
	}
	io.WriteString(w, auditWarn)
	if forgetErr != nil {
		fmt.Fprintf(w, "WARN: could not clear %s from the not-home list: %s\n", a.Branch, clone.Sanitize(forgetErr.Error()))
	}
	fmt.Fprintf(w, "review: %s; merge per your review policy\n", reviewCommand(c.Of, a.Base, ref))
	reportFlags(w, hb, c.Of, a.Branch, ref, res.Handback)
	return 0
}

// cliActor is the audit actor of a row a command line wrote.
const cliActor = "cli"

// cliOverride is the CLI fetch's BeforeOverride (clone.CLIBeforeOverride): an
// override past a history check gets its clone_override row, then a mark of its
// tip; a plain re-fetch is not one and gets only the clone_fetch row after the
// move.
func cliOverride(audit *lazyAudit, dataDir, cloneDir, profile string) func(clone.Override) error {
	return clone.CLIBeforeOverride(dataDir, cloneDir, func(o clone.Override) error {
		return audit.RecordCred(broker.CredEvent{Action: "clone_override", Kind: "clone", Name: profile, Actor: cliActor, Detail: overrideDetail(o)})
	})
}

// moveDetail is a clone_fetch row's detail, "<old12|none>..<new12> box/<b>":
// the sibling of the override row, the name last so the store's cap can only
// cut the name (a branch name may be 200 bytes).
func moveDetail(old, tip, branch string) string {
	if old == "" {
		old = "none"
	}
	return sha12(old) + ".." + sha12(tip) + " box/" + branch
}

// reportFlags records what a fetched branch flagged for review, the same record
// the daemon's return writes (so the web panel shows it too), and prints it. A
// record that cannot be written is said, never dropped: the flags are printed
// either way.
func reportFlags(w io.Writer, hb *handbackHooks, of, branch, ref string, rep handback.Report) {
	if _, err := hb.recordClone(of, branch, ref, rep); err != nil {
		fmt.Fprintf(w, "WARN: could not record what was flagged for review: %s\n", clone.Sanitize(err.Error()))
	}
	printFlags(w, rep)
}

// shellQuote makes s safe to paste into a shell: left bare when it has only
// safe characters, else in single quotes with embedded quotes escaped.
func shellQuote(s string) string {
	safe := s != ""
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_./@%+=:,-", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// withoutCAEnv is env minus the CA variable names agent-box owns. It returns a
// copy when it drops anything, so a map shared with the store is never mutated.
func withoutCAEnv(env map[string]string) map[string]string {
	var out map[string]string
	for _, n := range extraca.DeniedEnvNames {
		if _, ok := env[n]; !ok {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(env))
			for k, v := range env {
				out[k] = v
			}
		}
		delete(out, n)
	}
	if out == nil {
		return env
	}
	return out
}
