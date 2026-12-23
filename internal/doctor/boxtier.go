package doctor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boximagecheck"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/vmshares"
)

// ClaudeBoxToken checks that every boxed claude agent in config.json has a
// Claude credential its secret sources resolve, or that a claude account New
// session offers a box has its own token that reads now. On macOS Claude Code keeps its
// login in the Keychain, which a box cannot read, and agent-box deliberately
// does not copy it: the box gets a token made for it. Values are never printed.
// Only config.json agents are checked; UI-created profiles are not visible here.
//
// st is the encrypted store when a secret source names it (see StoreFor); nil
// otherwise. A locked store counts as "does not resolve", never a pass.
//
// An agent also counts its account's own pasted token (account.OwnsStoreToken;
// default's included), read straight from acctStore, the
// encrypted store opened directly (see AccountStoreFor; nil when there is none),
// the way the launcher does when secret_sources has no store entry. accts is
// accounts.json with default's token (storerefs.ReadAccounts), and personal is
// account.ReadPersonal: an agent that names a combined claude-box is on default.
func ClaudeBoxToken(c config.Config, st credref.StoreGetter, acctStore credref.StoreGetter, accts []account.Account, personal account.Personal) Result {
	r, _ := claudeBoxToken(c, st, acctStore, accts, personal)
	return r
}

// claudeBoxToken is ClaudeBoxToken; lockedOnly is true when the row is a WARN
// only because the store is locked: an agent's own token, or an offered
// account's token, sits in a locked store, and no agent hit a Keychain failure.
// An agent can still lack a token of its own then (the offered-locked case).
func claudeBoxToken(c config.Config, st credref.StoreGetter, acctStore credref.StoreGetter, accts []account.Account, personal account.Personal) (r Result, lockedOnly bool) {
	const check = "boxed claude token"
	res, rerr := secretchain.New(c.SecretSources, st)
	var missing []string
	var pasteAt []string  // the row and button of each missing agent's account, once each
	var locked []string   // agents whose credential failed only because the store is locked
	var unavailable error // the first Keychain failure met for an agent that found no other credential
	var unavailableAgents []string
	// secretAdapter: when the chain cannot be built every name is Absent (the
	// secret path is skipped); otherwise it maps what the chain resolves.
	secretAdapter := func(name string) (secretchain.Presence, error) {
		if rerr != nil {
			return secretchain.Absent, nil
		}
		_, ok, err := res.Resolve(name)
		if err == nil && !ok {
			return secretchain.Absent, nil
		}
		return presenceOf(err)
	}
	boxed := 0
	for _, a := range c.Agents {
		if filepath.Base(a.Bin) != "claude" || c.RuntimeFor(a) != config.RuntimeBox {
			continue
		}
		boxed++
		a.Account = personal.Canonical(a.Account) // a copy: c is not changed
		presence, unavail := secretchain.ClaudeBoxCredential(a, secretAdapter, func(name string) (secretchain.Presence, error) {
			i := slices.IndexFunc(accts, func(x account.Account) bool { return x.Name == name })
			if acctStore == nil || i < 0 || !accts[i].OwnsStoreToken() {
				return secretchain.Absent, nil
			}
			_, err := acctStore.Get(accts[i].TokenSecret)
			return presenceOf(err)
		})
		switch presence {
		case secretchain.Present:
		case secretchain.StoredUnavailable:
			// A Keychain failure is neither "locked" nor "missing": the token is
			// stored but unreadable, and the fix is the Keychain's.
			unavailableAgents = append(unavailableAgents, a.Name)
			if unavailable == nil {
				unavailable = unavail
			}
		case secretchain.StoredLocked:
			locked = append(locked, a.Name)
		default:
			missing = append(missing, a.Name)
			at := a.Account + " → Paste a setup-token (for boxes)"
			if a.Account == account.Default {
				at = "default → Set up a token for boxes"
			}
			if !slices.Contains(pasteAt, at) {
				pasteAt = append(pasteAt, at)
			}
		}
	}
	switch {
	case boxed == 0:
		return Result{Pass, check, noBoxedClaude}, false
	case len(unavailableAgents) > 0:
		return Result{Fail, check, "agent(s) " + strings.Join(unavailableAgents, ", ") +
			": the Claude token is in the store, but " + unavailable.Error()}, false
	case len(locked) > 0:
		return Result{Warn, check, "agent(s) " + strings.Join(locked, ", ") +
			`: the Claude token is in the store, which is locked — unlock it ("culibox store unlock")`}, len(missing) == 0
	case len(missing) > 0:
		offered, offeredLocked := scanOfferedTokens(acctStore, accts)
		agents := "agent(s) " + strings.Join(missing, ", ")
		switch {
		case len(offered) > 0:
			// New session offers these accounts to a box, so a box has a token to use.
			// It has no "Use:" button for default: its account list does.
			how := `pick it in New session (the "Use:" button)`
			if slices.Contains(offered, account.Default) {
				how = `pick it under "Agent account" in New session`
			}
			return Result{Pass, check, agents + " have no Claude token of their own; account(s) " +
				strings.Join(offered, ", ") + " have one for boxes: " + how + " if it is not chosen yet"}, false
		case len(offeredLocked) > 0:
			return Result{Warn, check, agents + " have no Claude token of their own; account(s) " +
				strings.Join(offeredLocked, ", ") + ` have one in the store, which is locked: unlock it ("culibox store unlock")`}, true
		}
		return Result{Warn, check, agents + ": no Claude token for boxes; a box asks you to log in, and that login stays in that box. " +
			`Run "culibox init", or paste one in Settings → Agent accounts → ` + strings.Join(pasteAt, ", or ")}, false
	}
	return Result{Pass, check, fmt.Sprintf("%d boxed claude agent(s) have a credential", boxed)}, false
}

const (
	noBoxedClaude         = "no boxed claude agent in config.json"
	noBoxedClaudeNoConfig = "no boxed claude agent (no config file)"
)

// noConfigTokenRow swaps the detail for noBoxedClaudeNoConfig when src.Default
// and r is the no-boxed-agent PASS: with no config file there is no agent to
// check, and sessions run on Host.
func noConfigTokenRow(src config.Source, r Result) Result {
	if src.Default && r.Status == Pass && r.Detail == noBoxedClaude {
		r.Detail = noBoxedClaudeNoConfig
	}
	return r
}

// scanOfferedTokens splits the token accounts into those whose value reads now
// and those whose read failed only because the store is locked. Both sorted.
func scanOfferedTokens(acctStore credref.StoreGetter, accts []account.Account) (readable, locked []string) {
	if acctStore == nil {
		return nil, nil
	}
	for _, a := range accts {
		if a.Provider != account.ProviderClaude || !a.OwnsStoreToken() {
			continue
		}
		switch _, err := acctStore.Get(a.TokenSecret); {
		case err == nil:
			readable = append(readable, a.Name)
		case errors.Is(err, credref.ErrLocked):
			locked = append(locked, a.Name)
		}
	}
	sort.Strings(readable)
	sort.Strings(locked)
	return readable, locked
}

// presenceOf maps a read error to a Presence: nil is Present, a locked store is
// StoredLocked, an unreadable Keychain is StoredUnavailable (with err), anything
// else Absent.
func presenceOf(err error) (secretchain.Presence, error) {
	switch {
	case err == nil:
		return secretchain.Present, nil
	case errors.Is(err, credref.ErrLocked):
		return secretchain.StoredLocked, nil
	case errors.Is(err, secretstore.ErrKeeperUnavailable):
		return secretchain.StoredUnavailable, err
	}
	return secretchain.Absent, nil
}

// boxFacts is everything doctor learned about the box tier. Gathering never
// starts the VM; interpreting is the pure boxTierResults.
type boxFacts struct {
	DockerErr error
	// DaemonErr: docker was found but its daemon cannot be used (Linux only;
	// box.ErrDockerNotRunning, box.ErrDockerDenied, or unclassified).
	DaemonErr error
	// RuntimeRan: the daemon answered and its runtimes were asked (Linux, or
	// the darwin VM while it runs). Runtime is the isolation runtime new boxes
	// get ("sysbox-runc" or "runc"); RuntimeErr: docker could not list them, so
	// a running CuliBox refuses boxed spawns until it can (#334).
	RuntimeRan bool
	Runtime    string
	RuntimeErr error
	// DaemonView is what the daemon and the CLI's endpoint say about where the
	// daemon runs (Linux only, once the daemon answered; #119). nil with ViewErr
	// nil: not asked. ViewErr: asked, and docker gave no answer (no row).
	DaemonView *box.DaemonView
	ViewErr    error
	ColimaErr  error  // darwin only
	MacOSMajor int    // darwin only; 0 = unknown
	ColimaVer  string // darwin only; "" = unknown
	SetUp      bool
	Drifted    bool
	// Drift classifies Drifted (boxvm.DriftMountsOnly: only the folder list
	// differs, which an apply fixes without a recreate). WholeHome: the VM still
	// shares the whole home folder. ShareCount: folders in the normalized list.
	// SharesErr: vm-shares.json could not be read.
	Drift      boxvm.Drift
	WholeHome  bool
	ShareCount int
	SharesErr  error
	// FoldersErr: the VM's own folder list (colima.yaml) could not be read.
	FoldersErr  error
	SocketErr   error
	Status      boxvm.Status
	StatusErr   error
	ServerArch  string
	ImageName   string // the configured box_image
	Image       boximage.ImageState
	ImageErr    error
	ProbeErr    error // only gathered when the VM runs; nil = blocked
	ProbeRan    bool
	UserContext error    // boxvm.CheckUserDockerContext result
	Stopped     []string // this instance's boxes that are not running
	// ProvisionDrifted: the drift includes the provision script (the VM's
	// firewall rules).
	ProvisionDrifted bool
	// FirewallRan: the VM runs and its live rules were asked for. FirewallReadErr:
	// they could not be read. FirewallErr: read, and not the rules the relay
	// needs (boxvm.CheckInputRules, boxvm.CheckDockerUserRules).
	FirewallRan     bool
	FirewallErr     error
	FirewallReadErr error
	// MountsRan: the VM runs and its real folders were compared with its
	// colima.yaml (boxvm.VerifyMounts); MountsErr: they differ or could not be read.
	MountsRan bool
	MountsErr error
	// Locks are the in-place guard locks recorded in the data root (#96,
	// darwin only); LocksErr: the records cannot be read. Running are this
	// instance's boxes docker lists, in any state, when RunningKnown (none
	// while the VM is down): the boxes that hold their locks.
	Locks        []box.GuardLock
	LocksErr     error
	Running      []string
	RunningKnown bool
	// Home is $HOME, so a printed shell command can name a path under it as
	// "$HOME"/'rest': doctor's output shows $HOME as "~", which a quoted
	// command would not expand.
	Home string
	// LegacyName is the pre-rename default image, read only when box_image is
	// unset and the default is missing (doctor never tags it: serve adopts it);
	// "" = not read. Legacy is what the daemon holds under it.
	LegacyName string
	Legacy     boximage.ImageState
	// ImageInfo is the running image as Describe read it (nil when the daemon was
	// not asked or could not say); ImageReport is what the update rows show, built
	// from it, the cache and the config (nil: no rows).
	ImageInfo   *boximage.ImageInfo
	ImageReport *boximagecheck.Report
}

// boxTierResults turns gathered facts into doctor lines. Pure, so every row of
// the spec's error table is a unit test.
func boxTierResults(goos string, f boxFacts, token Result) []Result {
	const ck = "boxed tier"
	var out []Result
	stopped := func() {
		if len(f.Stopped) > 0 {
			out = append(out, Result{Warn, "stopped boxes", strings.Join(f.Stopped, ", ") +
				" (not running; the running daemon's 10-minute sweep removes this instance's stopped boxes)"})
		}
	}
	if goos != "darwin" {
		if f.DockerErr != nil {
			// CuliBox needs a local Docker Engine and refuses Docker Desktop for
			// Linux (docs/INSTALL.md), so there is no one command to give: the
			// Engine's page and the Debian/Ubuntu package.
			return []Result{{Warn, ck, "docker not found: host tier only. Install Docker Engine, not Docker Desktop: https://docs.docker.com/engine/install/ (Debian or Ubuntu: sudo apt install docker.io) (" + f.DockerErr.Error() + ")"}}
		}
		if f.DaemonErr != nil {
			// #154: the layer exists, but a boxed spawn is refused. The words match
			// the page's (box.DaemonReason); the remedy is doctor's to add.
			out = append(out, Result{Warn, ck, daemonRow(f.DaemonErr)})
			return append(out, token)
		}
		out = append(out, Result{Pass, ck, "docker found"})
		// Linux only (this branch): on macOS the boxes run in CuliBox's own VM,
		// whose workspace identity is read inside it, so the user's daemon says
		// nothing about them (#119).
		if f.DaemonView != nil {
			out = append(out, dockerHostFilesRow(*f.DaemonView))
		}
		out = append(out, runtimeRows(f)...)
		// A boxed spawn runs `docker run --pull=never`, so no usable image means
		// no boxed session. Only the doctor reads the image (init's BoxTier does
		// not), so no facts, no row. A WARN here, as the daemon row: the host
		// tier still works.
		if f.ImageName != "" || f.ImageErr != nil {
			out = append(out, imageRows(f, Warn)...)
		}
		out = append(out, imageUpdateRows(f.ImageReport)...)
		stopped()
		// The token does not depend on the tier's state, but a tier that ended on
		// docker not found has no token row, as on macOS.
		return append(out, token)
	}
	if f.DockerErr != nil {
		return []Result{{Fail, ck, "docker CLI not found; install it with `brew install colima docker` (" + f.DockerErr.Error() + ")"}}
	}
	// Whether the user's own docker context is still theirs does not depend on
	// the box VM (review focus 4), so this row is on every return below.
	var userCtx Result
	switch {
	case errors.Is(f.UserContext, boxvm.ErrContextUnchecked):
		// Unknown is not fine: say so rather than let silence read as a pass.
		userCtx = Result{Warn, "docker context", f.UserContext.Error()}
	case f.UserContext != nil:
		userCtx = Result{Fail, "docker context", f.UserContext.Error()}
	default:
		userCtx = Result{Pass, "docker context", "your docker CLI's current context is not the box VM"}
	}
	switch {
	case f.ColimaErr != nil:
		return []Result{{Fail, ck, f.ColimaErr.Error()}, userCtx}
	case f.MacOSMajor != 0 && f.MacOSMajor < 13:
		return []Result{{Fail, ck, fmt.Sprintf("macOS %d: the box VM needs macOS 13+ (vz + virtiofs)", f.MacOSMajor)}, userCtx}
	}
	// colima is found from here on, so its version is always judged.
	ver := colimaVersionRows(f.ColimaVer, f.SetUp)
	switch {
	case f.SocketErr != nil:
		return append(ver, Result{Fail, ck, f.SocketErr.Error()}, userCtx)
	case !f.SetUp:
		return append(ver, Result{Warn, ck, "box VM not set up; run `culibox box setup`"}, userCtx, token)
	case f.StatusErr != nil:
		return append(ver, Result{Fail, ck, "box VM status: " + f.StatusErr.Error()}, userCtx)
	}
	out = append(out, ver...)
	if f.Drift == boxvm.DriftMountsOnly {
		// The folder list alone changed: "box VM folders" below says how to apply
		// it, and a recreate is not needed.
	} else if f.Drifted && f.ProvisionDrifted {
		out = append(out, Result{Fail, "box VM config", "its firewall rules differ from what this version and config write (set up by an older version, or broker_port or egress_port changed); run \"culibox box setup -recreate\""})
	} else if f.Drifted {
		out = append(out, Result{Warn, "box VM config", "changed since setup (VM size, mounts, extra_ca_certs or the provision script); run `culibox box setup -recreate`"})
	}
	out = append(out, userCtx)
	out = append(out, folderRows(f)...)
	if !f.Status.Running {
		out = append(out, Result{Pass, ck, "box VM stopped (starts on the first boxed spawn)"}, token)
		return out
	}
	out = append(out, Result{Pass, ck, fmt.Sprintf("box VM running (%s, %s)", f.Status.Driver, f.Status.MountType)})
	out = append(out, runtimeRows(f)...)
	if f.Status.MountType != "virtiofs" {
		out = append(out, Result{Warn, "box VM mounts", f.Status.MountType + " is about 3.5x slower than virtiofs; run `culibox box setup -recreate`"})
	}
	out = append(out, imageRows(f, Fail)...)
	out = append(out, imageUpdateRows(f.ImageReport)...)
	if f.ProbeRan {
		if f.ProbeErr != nil {
			out = append(out, Result{Fail, "containment", f.ProbeErr.Error()})
		} else {
			out = append(out, Result{Pass, "containment", "a box cannot reach the Mac's loopback services"})
		}
	}
	if f.FirewallRan {
		switch {
		case f.FirewallReadErr != nil:
			// Relay.Ensure refuses every spawn while the rules cannot be read.
			out = append(out, Result{Fail, "box VM firewall", "could not read the rules (" + f.FirewallReadErr.Error() + "); every boxed spawn is refused until they can be read"})
		case f.FirewallErr != nil:
			out = append(out, Result{Fail, "box VM firewall", f.FirewallErr.Error()})
		default:
			out = append(out, Result{Pass, "box VM firewall", "the relay's INPUT rules and the gateway DROP are loaded, and no DOCKER-USER rule passes TCP"})
		}
	}
	stopped()
	return append(out, token)
}

// imageRows is the "box image" row: the image a boxed session needs (it runs
// with --pull=never), graded against the daemon. fatal is the status of a
// problem that stops boxed sessions: Fail on macOS, Warn on Linux, where the
// host tier still works (the daemon row's class).
func imageRows(f boxFacts, fatal string) []Result {
	var out []Result
	if f.ImageErr == nil && !f.Image.Present && f.LegacyName != "" && f.Legacy.Present {
		// An upgraded install: the next serve (or box setup) tags the old default
		// as the new one. Said as it is, not as a missing image.
		detail := "present as " + f.LegacyName + "; becomes " + f.ImageName + " on the next serve"
		switch bad, msg := f.Legacy.CheckFor(f.LegacyName, f.ServerArch); {
		case bad:
			out = append(out, Result{fatal, "box image", detail + ", but " + msg})
		case msg != "":
			out = append(out, Result{Warn, "box image", detail + "; " + msg})
		default:
			out = append(out, Result{Pass, "box image", detail})
		}
	} else if f.ImageErr != nil {
		out = append(out, Result{fatal, "box image", f.ImageErr.Error()})
	} else if bad, msg := f.Image.CheckFor(f.ImageName, f.ServerArch); bad {
		out = append(out, Result{fatal, "box image", msg})
	} else if msg != "" {
		out = append(out, Result{Warn, "box image", msg})
	} else {
		out = append(out, Result{Pass, "box image", "current, linux/" + f.ServerArch})
	}
	return out
}

// runtimeRows is the isolation runtime Docker offers new boxes, as asked now
// (#334): doctor never reads a value a running CuliBox cached. None when the
// runtimes were not asked (daemon down, VM stopped): the rows above say why.
func runtimeRows(f boxFacts) []Result {
	const ck = "isolation runtime"
	switch {
	case !f.RuntimeRan:
		return nil
	case f.RuntimeErr != nil:
		msg, _, _ := strings.Cut(f.RuntimeErr.Error(), "\n")
		return []Result{{Warn, ck, "could not read Docker's runtimes (" + msg + "): boxed sessions are refused until it can; run `docker info`"}}
	case f.Runtime == box.RuntimeSysbox:
		return []Result{{Pass, ck, box.RuntimeSysbox + ": new boxes run under sysbox (a CuliBox started before sysbox was installed keeps runc until it restarts)"}}
	}
	return []Result{{Pass, ck, box.RuntimeRunc + " (Docker's default; sysbox is not installed)"}}
}

// readRuntime asks the daemon which isolation runtime new boxes get, bounded
// like the daemon probe.
func readRuntime(ctx context.Context, cli box.CLIClient) (string, error) {
	pctx, cancel := context.WithTimeout(ctx, box.ProbeTimeout)
	defer cancel()
	ok, err := cli.HasRuntime(pctx, box.RuntimeSysbox)
	if err != nil {
		return "", err
	}
	if ok {
		return box.RuntimeSysbox, nil
	}
	return box.RuntimeRunc, nil
}

// readDaemonView asks where the daemon runs (#119), bounded like the daemon
// probe. The error is returned apart from the view so a failed read adds no row.
func readDaemonView(ctx context.Context, cli box.CLIClient) (*box.DaemonView, error) {
	pctx, cancel := context.WithTimeout(ctx, box.ProbeTimeout)
	defer cancel()
	v, err := cli.DaemonView(pctx)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// daemonRow words a Linux docker whose daemon cannot be used: the page's
// sentence first, then what the user can do about it. Doctor prints on the
// user's own terminal, so the unclassified case may say what docker answered.
func daemonRow(err error) string {
	const lead = "docker found, but "
	const effect = ": boxed sessions cannot start"
	switch {
	case errors.Is(err, box.ErrDockerNotRunning), errors.Is(err, box.ErrDockerDenied):
		return lead + box.DaemonReason(err) + effect + ". " + box.DaemonFix(err)
	}
	msg, _, _ := strings.Cut(err.Error(), "\n")
	return lead + "the Docker daemon did not answer" + effect + "; run `docker info` to see why (" + msg + ")"
}

// colimaVersionRows judges colima against boxvm.MinColima (#368): below it is
// a FAIL, with the recreate step when a VM is already set up (an upgraded
// colima may not start a VM an older one made); a version that cannot be read
// is a WARN, never a pass. At or above it: no row.
func colimaVersionRows(v string, setUp bool) []Result {
	ok, known := boxvm.ColimaFloor(v)
	switch {
	case !known:
		shown := v
		if shown == "" {
			shown = "no answer from `colima version`"
		}
		return []Result{{Warn, "colima", "cannot read colima's version (" + shown + "); CuliBox needs colima " + boxvm.MinColima + " or newer"}}
	case !ok:
		d := "colima " + v + " is older than " + boxvm.MinColima + ", which CuliBox needs (older colima adds its cache folder to the box VM, so every boxed spawn is refused); run `brew upgrade colima`"
		if setUp {
			d += ", then `culibox box setup -recreate`"
		}
		return []Result{{Fail, "colima", d}}
	}
	return nil
}

// folderRows reports the box VM's folder list (darwin only; the caller gates it).
// One "box VM folders" row: a whole-home share wins, then a changed list, then
// a pass. A vm-shares.json that cannot be read is its own row, so it is never
// hidden behind the whole-home warning.
func folderRows(f boxFacts) []Result {
	const ck = "box VM folders"
	var out []Result
	switch {
	case f.MountsRan && errors.Is(f.MountsErr, boxvm.ErrColimaCacheMount):
		// `box share apply` writes the same list and old colima adds the
		// folder again, so the advice is the upgrade and the recreate (#368).
		// Once colima is new enough, only the recreate is left.
		if ok, _ := boxvm.ColimaFloor(f.ColimaVer); ok {
			out = append(out, Result{Fail, ck, "the box VM still has the cache folder an older colima added; colima is now " + f.ColimaVer + ", so run `culibox box setup -recreate`"})
		} else {
			out = append(out, Result{Fail, ck, f.MountsErr.Error()})
		}
	case f.MountsRan && f.MountsErr != nil:
		// Every boxed spawn is refused until this is fixed: it outranks the rest.
		out = append(out, Result{Fail, ck, "the box VM's folders do not match its folder list (" + f.MountsErr.Error() + "); apply it in Settings › VM folders (or run `culibox box share apply`)"})
	case f.WholeHome && f.SharesErr != nil:
		// Applying would drop the user's folders, so no apply advice.
		out = append(out, Result{Warn, ck, "the box VM shares your whole home folder; fix vm-shares.json before applying a folder list"})
	case f.WholeHome:
		out = append(out, Result{Warn, ck, vmshares.WholeHomeLine(f.ShareCount)})
	case f.FoldersErr != nil:
		out = append(out, Result{Warn, ck, "cannot read the box VM's folder list (" + f.FoldersErr.Error() + "); run `culibox box setup`"})
	case f.SharesErr != nil:
		// No row here: the list row below carries the warning, and "0 folders"
		// or apply advice would be wrong for a list we cannot read.
	case f.Drift == boxvm.DriftMountsOnly:
		out = append(out, Result{Warn, ck, "the folder list changed since the box VM started; apply it in Settings › VM folders (or `culibox box share apply`)"})
	default:
		out = append(out, Result{Pass, ck, fmt.Sprintf("the box VM sees %d folders and CuliBox data", f.ShareCount)})
	}
	if f.SharesErr != nil {
		out = append(out, Result{Warn, ck + " list", "vm-shares.json cannot be read (" + f.SharesErr.Error() + "); fix or move it away; until then the folder list cannot change"})
	}
	return out
}

// gatherBoxFacts is gatherFacts without the running image's description, which
// only the doctor report shows.
func gatherBoxFacts(c config.Config, dataDir, home, goos string, protected []box.ProtectedDir) boxFacts {
	return gatherFacts(c, dataDir, home, goos, protected, false)
}

// gatherFacts asks the real world, with a 60 s overall budget. It never
// starts the VM: a stopped VM is a normal state, reported as such.
// protected is the directory list no VM share may overlap (protectedFor).
// describe also reads the running image's labels and layers (Linux: once the
// daemon answered; macOS: once the VM runs and its image was read), for the
// image update rows.
func gatherFacts(c config.Config, dataDir, home, goos string, protected []box.ProtectedDir, describe bool) boxFacts {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := boxFacts{Home: home}
	bin, err := box.LookDocker(c.DockerBin)
	if err != nil {
		f.DockerErr = err
		return f
	}
	instance := box.LabelInstance + "=" + c.BoxInstance()
	if goos != "darwin" {
		// Linux (#154): ask the daemon before listing its boxes. Bounded: a daemon
		// that never answers must not use up the 60 s budget. macOS is not asked:
		// doctor never starts the box VM, and a stopped VM is a normal state.
		cli := box.CLIClient{Bin: bin}
		pctx, pcancel := context.WithTimeout(ctx, box.ProbeTimeout)
		f.DaemonErr = cli.Ping(pctx)
		pcancel()
		if f.DaemonErr == nil {
			f.RuntimeRan = true
			f.Runtime, f.RuntimeErr = readRuntime(ctx, cli)
			f.DaemonView, f.ViewErr = readDaemonView(ctx, cli)
			f.Stopped = stoppedBoxes(ctx, cli, instance)
			if describe {
				// The image row's facts, then the update rows' (describeImage reads
				// the arch again, which is harmless).
				img := boximage.Docker{Bin: bin}
				readImageFacts(ctx, img, c, &f)
				_, f.ImageInfo = describeImage(ctx, img, c.BoxImageOrDefault())
			}
		}
		return f
	}
	// Needs only the user's docker CLI, so it is checked even when colima is
	// missing: doctor reports it on every darwin path.
	f.UserContext = boxvm.CheckUserDockerContext(ctx, bin)
	f.Locks, f.LocksErr = box.ReadGuardLocks(dataDir)
	colima, err := boxvm.LookColima(c.ColimaBin)
	if err != nil {
		f.ColimaErr = err
		return f
	}
	hostCPUs, hostMem := boxvm.HostSize()
	cfg := boxvm.ConfigFor(c, dataDir, home, colima, bin, hostCPUs, hostMem)
	cfg.Fold = goos == "darwin"
	vm := boxvm.NewVM(cfg, boxvm.ExecRunner{})
	vc := vm.Config() // symlink-resolved: the paths the VM really uses
	f.MacOSMajor = boxvm.MacOSMajor(ctx)
	f.ColimaVer = boxvm.ColimaVersion(ctx, vc)
	f.SocketErr = vc.CheckSocketPaths()
	f.SetUp = vm.SetUp()
	if !f.SetUp {
		f.RunningKnown = true // no VM: no box runs
		return f
	}
	// The folder list must be on the VM before any drift is computed, or every
	// VM with an applied list reads as drifted.
	list, _, lerr := vmshares.Load(dataDir)
	f.SharesErr = lerr
	if lerr == nil {
		list, _ = vmshares.Normalize(list, vmshares.Env{Home: vc.Home, DataRoot: vc.Root, Fold: vc.Fold, Protected: protected})
		vm.SetShares(list)
		f.ShareCount = len(list)
	}
	f.Drifted = vm.Drifted()
	f.ProvisionDrifted = f.Drifted && vm.ProvisionDrifted()
	f.WholeHome = false
	if wh, err := vm.WholeHome(); err != nil {
		f.FoldersErr = err
	} else {
		f.WholeHome = wh
	}
	if d, err := vm.DriftKind(); err != nil {
		f.FoldersErr = err
	} else {
		f.Drift = d
	}
	f.Status, f.StatusErr = vm.Status(ctx)
	if noBoxRuns(f.Status, f.StatusErr) {
		f.RunningKnown = true // the VM is down: no box runs
	}
	if f.StatusErr != nil || !f.Status.Running {
		return f
	}
	// The same live check the relay runs before every start (relay.go Ensure).
	f.FirewallRan = true
	if rules, err := vm.FilterRules(ctx); err != nil {
		f.FirewallReadErr = err
	} else if f.FirewallErr = boxvm.CheckInputRules(rules, vc.EgressPort, vc.BrokerPort); f.FirewallErr == nil {
		f.FirewallErr = boxvm.CheckDockerUserRules(rules)
	}
	// The same check a spawn runs before it trusts the VM's folders.
	f.MountsRan = true
	f.MountsErr = vm.VerifyMounts(ctx)
	cli := box.CLIClient{Bin: bin, Args: vc.DockerArgs()}
	f.Running, f.RunningKnown = runningBoxes(ctx, cli, instance)
	// The VM's own daemon, as the boxes see it (#334: the same check as Linux).
	f.RuntimeRan = true
	f.Runtime, f.RuntimeErr = readRuntime(ctx, cli)
	img := boximage.Docker{Bin: bin, Args: vc.DockerArgs()}
	readImageFacts(ctx, img, c, &f)
	if f.ImageName == "" {
		return f // the daemon's arch could not be read: ImageErr says so
	}
	image := f.ImageName
	if describe && f.ImageErr == nil {
		_, f.ImageInfo = describeImage(ctx, img, image)
	}
	if f.ImageErr == nil && f.Image.Present {
		f.ProbeRan = true
		f.ProbeErr = boxvm.ProbeLoopback(ctx, boxvm.ThrowawayProbe(cli, image))
	}
	f.Stopped = stoppedBoxes(ctx, cli, instance)
	return f
}

// readImageFacts reads what the "box image" row grades: the daemon's arch, the
// configured image and, when the unset default is missing, the pre-rename
// default. An arch that cannot be read sets ImageErr and leaves ImageName "".
func readImageFacts(ctx context.Context, img boximage.Docker, c config.Config, f *boxFacts) {
	var err error
	if f.ServerArch, err = img.ServerArch(ctx); err != nil {
		f.ImageErr = err
		return
	}
	image := c.BoxImageOrDefault()
	f.ImageName = image
	f.Image, f.ImageErr = img.Inspect(ctx, image)
	if f.ImageErr == nil && !f.Image.Present && c.BoxImage == "" {
		// Read-only: look, never tag. A failed look leaves the plain "not set up".
		if old, err := img.Inspect(ctx, config.LegacyDefaultBoxImage); err == nil {
			f.LegacyName, f.Legacy = config.LegacyDefaultBoxImage, old
		}
	}
}

// describeImage asks the daemon for its arch and the image's facts, bounded like
// the daemon probe. Any failure leaves the facts unknown (nil): the update rows
// are then left out, and the rows above say what is wrong with docker.
func describeImage(ctx context.Context, d boximage.Docker, image string) (string, *boximage.ImageInfo) {
	dctx, cancel := context.WithTimeout(ctx, box.ProbeTimeout)
	defer cancel()
	arch, err := d.ServerArch(dctx)
	if err != nil {
		return "", nil
	}
	info, err := d.Describe(dctx, image)
	if err != nil {
		return arch, nil
	}
	return arch, &info
}

// imageCheckTimeout bounds the live registry check the CLI doctor runs.
const imageCheckTimeout = 15 * time.Second

// imageChecker is the anonymous check for the CLI doctor. A variable so a test can
// hand in a client that fails the test when it is used.
var imageChecker = func() boximagecheck.Checker { return boximagecheck.NewChecker(imageCheckTimeout) }

// imageReport compares the running image (f.ImageInfo) with the image for this
// version. Only the CLI doctor (in.LiveImageCheck) may ask the network, and then
// only when the cache is due or holds a failure, since a user runs doctor to
// confirm a fix; everyone else reads the cache the server keeps. The answer is
// used even when it could not be saved (the data dir may not exist yet). A daemon
// that gave no facts leaves the verdict unknown (no update row), but the cached
// scan and the live check still go ahead.
func imageReport(in Input, dataDir string, f boxFacts) *boximagecheck.Report {
	c := in.Config
	ii := boximagecheck.Inputs{
		Configured: c.BoxImageOrDefault(),
		Explicit:   c.BoxImage != "",
		Published:  boximage.Published(),
		CheckOn:    c.ImageCheckOn(),
		Arch:       f.ServerArch,
		Info:       f.ImageInfo,
	}
	if in.LiveImageCheck {
		ctx, cancel := context.WithTimeout(context.Background(), imageCheckTimeout)
		defer cancel()
		var err error
		ii.Cache, err = boximagecheck.RunIfDue(ctx, imageChecker(), dataDir, ii, true)
		ii.CacheNewer = errors.Is(err, datacompat.ErrNewer)
	} else {
		var err error
		ii.Cache, err = boximagecheck.LoadCache(dataDir)
		ii.CacheNewer = errors.Is(err, datacompat.ErrNewer)
	}
	r := boximagecheck.Evaluate(ii)
	return &r
}

// runningImage names the image that runs: its configured ref, then the Claude Code
// version and build date when the daemon gave them.
func runningImage(r *boximagecheck.Report) string {
	out := r.Configured
	if r.Info != nil {
		if r.Info.ClaudeCode != "" {
			out += ", Claude Code " + r.Info.ClaudeCode
		}
		if !r.Info.Created.IsZero() {
			out += ", built " + r.Info.Created.UTC().Format(time.DateOnly)
		}
	}
	return out
}

// imageUpdateRows says whether the image that runs is the one CI published for
// this version, and the weekly scan's count when it is known. Pure: every value
// comes from the validated report (doctor prints on a terminal), never from raw
// error text. No row for an image the daemon lacks (the image row says so) or
// facts it could not give.
func imageUpdateRows(r *boximagecheck.Report) []Result {
	if r == nil {
		return nil
	}
	const ck, scanCk = "box image update", "box image scan"
	var out []Result
	switch r.Verdict {
	case boximagecheck.Current, boximagecheck.CurrentLocal:
		lead := "current: "
		if r.Verdict == boximagecheck.CurrentLocal {
			lead = "current (built here from this version's Dockerfile): "
		}
		out = append(out, Result{Pass, ck, lead + runningImage(r)})
	case boximagecheck.Update:
		detail := "an image for this version exists: " + r.Want
		var facts []string
		if r.WantClaudeCode != "" {
			facts = append(facts, "Claude Code "+r.WantClaudeCode)
		}
		if !r.WantCreated.IsZero() {
			facts = append(facts, "built "+r.WantCreated.UTC().Format(time.DateOnly))
		}
		if len(facts) > 0 {
			detail += " (" + strings.Join(facts, ", ") + ")"
		}
		detail += "; "
		if r.DownloadMB != "" {
			detail += "about " + r.DownloadMB + " MB to download; "
		}
		if r.ConfigLine != "" {
			detail += "set " + r.ConfigLine + " in the config, then "
		}
		out = append(out, Result{Warn, ck, detail + "run `" + r.SetupCmd + "`; running " + runningImage(r)})
	case boximagecheck.StaleUnknown:
		why := r.CheckErr
		switch {
		case !r.CheckOn:
			why = "check off: image_check is false"
		case why == "":
			why = "not checked yet"
		}
		out = append(out, Result{Warn, ck, "built from an older Dockerfile than this CuliBox; whether CI published this version's image is unknown (" + why + "); running " + runningImage(r)})
	}
	if s := r.Scan; s != nil {
		if s.Count > 0 {
			out = append(out, Result{Warn, scanCk, fmt.Sprintf("%d fixable HIGH/CRITICAL in the published images (https://github.com/culiops/culibox/issues/%d)", s.Count, s.Number)})
		} else {
			out = append(out, Result{Pass, scanCk, "no fixable HIGH/CRITICAL in the published images"})
		}
	}
	return out
}

// noBoxRuns reports whether colima itself said the VM is not running, so no box
// can run. Any other failed status leaves it unknown.
func noBoxRuns(st boxvm.Status, err error) bool { return err == nil && st.Stopped }

// runningBoxes names this instance's boxes that docker still lists, in any
// state; ok is false when the list cannot be read. They are the boxes that
// hold their guard locks: the lock sweep keeps the locks of a listed box
// whatever its state (a paused or exited box may run again), so doctor must
// not call those leftovers.
func runningBoxes(ctx context.Context, c box.CLIClient, label string) ([]string, bool) {
	bs, err := c.ListBoxes(ctx, label)
	if err != nil {
		return nil, false
	}
	var out []string
	for _, b := range bs {
		out = append(out, b.Name)
	}
	return out, true
}

// guardLockRows reports the in-place guard locks (#96, darwin only): files
// CuliBox keeps locked on the Mac while a box runs, and locks left behind by a
// box that is gone. No locks, no row.
func guardLockRows(goos string, f boxFacts) []Result {
	const ck = "in-place locks"
	if goos != "darwin" {
		return nil
	}
	var out []Result
	if errors.Is(f.LocksErr, datacompat.ErrNewer) {
		// Left in place, not moved aside: the records belong to the newer CuliBox,
		// which unlocks them; this build must not act on them.
		out = append(out, Result{Warn, ck, "the lock records are from a newer CuliBox and are left as they are, so every in-place box " +
			"that needs a lock is refused (" + f.LocksErr.Error() + ")"})
	} else if f.LocksErr != nil {
		out = append(out, Result{Warn, ck, "the lock records cannot be read (" + f.LocksErr.Error() + "); a guarded file CuliBox " +
			"locked may stay locked: check with `ls -lO` and unlock it with `chflags nouchg <file>`"})
	}
	type group struct {
		ws, class string
		files     []string
		sessions  []string
	}
	var groups []*group
	find := func(ws, class string) *group {
		for _, g := range groups {
			if g.ws == ws && g.class == class {
				return g
			}
		}
		g := &group{ws: ws, class: class}
		groups = append(groups, g)
		return g
	}
	notOurs := map[string][]string{} // workspace -> files held by a running box of this instance
	var notOursWS []string
	for _, l := range f.Locks {
		if !l.Ours {
			// Not CuliBox's to lift. But while a box of this instance holds the
			// file, say so: the flag may belong to another instance (docs/MACOS.md).
			if f.RunningKnown && slices.ContainsFunc(l.Boxes, func(b string) bool { return slices.Contains(f.Running, b) }) {
				if _, ok := notOurs[l.Workspace]; !ok {
					notOursWS = append(notOursWS, l.Workspace)
				}
				notOurs[l.Workspace] = append(notOurs[l.Workspace], l.File)
			}
			continue
		}
		class := "leftover"
		switch {
		case !f.RunningKnown:
			class = "unknown"
		case slices.ContainsFunc(l.Boxes, func(b string) bool { return slices.Contains(f.Running, b) }):
			class = "current"
		}
		g := find(l.Workspace, class)
		g.files = append(g.files, l.File)
		for _, s := range l.Sessions {
			if !slices.Contains(g.sessions, s.ID) {
				g.sessions = append(g.sessions, s.ID)
			}
		}
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].ws < groups[j].ws })
	for _, g := range groups {
		sort.Strings(g.files)
		sort.Strings(g.sessions)
		files := strings.Join(g.files, ", ")
		switch g.class {
		case "current":
			who := "a box spawned in place runs"
			if len(g.sessions) > 0 {
				who = "its session runs (" + strings.Join(g.sessions, ", ") + ")"
			}
			out = append(out, Result{Pass, ck, g.ws + ": " + files + " locked on your Mac while " + who +
				"; macOS cannot otherwise stop the box changing them through another letter case"})
		case "unknown":
			out = append(out, Result{Warn, ck, g.ws + ": " + files + " locked by CuliBox; whether the box holding the lock " +
				"still runs cannot be checked"})
		default:
			var paths []string
			for _, n := range g.files {
				paths = append(paths, shPath(f.Home, filepath.Join(g.ws, n)))
			}
			out = append(out, Result{Warn, ck, g.ws + ": " + files + " still locked, but no box holding the lock runs; " +
				"CuliBox lifts it when it next starts (or the box VM does), or unlock it now: chflags nouchg " + strings.Join(paths, " ")})
		}
	}
	sort.Strings(notOursWS)
	for _, ws := range notOursWS {
		names := notOurs[ws]
		sort.Strings(names)
		verb := "was"
		if len(names) > 1 {
			verb = "were"
		}
		out = append(out, Result{Warn, ck, ws + ": " + strings.Join(names, ", ") + " " + verb +
			" already locked when CuliBox came to lock it (by you, or by another CuliBox instance on this Mac); " +
			"this instance will not unlock it. If another CuliBox instance is running boxes in this folder, " +
			"ending its box unlocks the file while this one still runs (see docs/MACOS.md)"})
	}
	return out
}

// shPath quotes an absolute path for a pasted command. Under home it is
// "$HOME"/'rest': doctor shows $HOME as "~" in its output, and '~/x' inside
// quotes would not expand. Anything else is single-quoted as it is.
func shPath(home, p string) string {
	if home != "" && home != "/" {
		h := filepath.Clean(home)
		if rest, ok := strings.CutPrefix(p, h+"/"); ok {
			return `"$HOME"/` + shQuote(rest)
		}
	}
	return shQuote(p)
}

// shQuote single-quotes s for a POSIX shell (a quote in s closes the quotes,
// is escaped and reopens them), so a printed line is safe to paste whatever
// the folder is called.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// stoppedBoxes names this instance's boxes that are not running (label is
// "key=value"). A listing that fails is "unknown", not "none": it reports nothing.
func stoppedBoxes(ctx context.Context, c box.CLIClient, label string) []string {
	bs, err := c.ListBoxes(ctx, label)
	if err != nil {
		return nil
	}
	var out []string
	for _, b := range bs {
		if b.State != "running" {
			out = append(out, b.Name)
		}
	}
	return out
}
