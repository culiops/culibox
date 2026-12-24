package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/session"
)

const (
	// librarySessionsDir is the folder under the state root that holds each
	// box's Library folder (library.Sessions.Root).
	librarySessionsDir = "library-sessions"
	// libraryHostSessionsDir is the folder beside it that holds each Host
	// session's skills (library.HostSessions.Root): no box mounts it, and the
	// macOS box VM does not share it.
	libraryHostSessionsDir = "library-host-sessions"
	// libraryTmpDir is the fetch's working folder, inside <data>/library so a
	// staged skill moves with a rename.
	libraryTmpDir = "tmp"
	// librarySweepEvery is how often the service drops its expired checks.
	librarySweepEvery = 5 * time.Minute
)

// libraryApps is the catalog's apps as the Library lists them (read-only
// entries of kind app). The Library package does not import the catalog; this
// is the one place the two meet. A nil catalog lists none; a folder that did
// not load is not an app (catalog.List returns the good ones with its error,
// which the apps screen shows, not the Library).
func libraryApps(c *catalog.Catalog) func() []library.CatalogApp {
	return func() []library.CatalogApp {
		if c == nil {
			return nil
		}
		apps, _ := c.List()
		var out []library.CatalogApp
		for _, a := range apps {
			out = append(out, library.CatalogApp{Name: a.Name, Summary: a.Manifest.Summary, Version: a.Version})
		}
		return out
	}
}

// newLibrary opens the Library on the data dir (made absolute here) and builds
// the service and the per-session folders' root. imageServers names the MCP
// servers the box image declares (their names are reserved); nil names none.
// The fetcher runs the host git (a real clone.ExecGit: the library refuses any
// other) in <data>/library/tmp, which is made here (with no git or no such folder
// the fetch is off, logged once, and the rest of the Library works), and dials through the
// public-address pinned dialer. A library.json this build cannot read does not
// fail it: the store lists the shipped entries and refuses writes (LoadErr).
func newLibrary(dataDir, stateRoot string, audit library.AuditFunc, imageServers func() []string) (*library.Store, *library.Service, library.Sessions, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, nil, library.Sessions{}, err
	}
	st, err := library.Open(abs, audit, nil)
	if err != nil {
		return nil, nil, library.Sessions{}, err
	}
	if imageServers != nil {
		st.SetImageServers(imageServers)
	}
	apps := catalog.Default()
	if appsFixture != nil && appsFixture.Catalog != nil {
		if c := appsFixture.Catalog(abs); c != nil {
			apps = c
		}
	}
	st.SetCatalog(libraryApps(apps))
	st.SetLogf(log.Printf)
	// A host without git, or a fetch folder that cannot be made, turns off only
	// adding skills from a repository (Fetcher.Skills answers ErrFetchOff):
	// the store, the shipped entries, saved picks, MCP adds and the preview stay.
	f := library.Fetcher{Dialer: egress.PinnedDialer{}}
	tmp := filepath.Join(abs, library.DirName, libraryTmpDir)
	git, gitErr := clone.NewExecGit()
	tmpErr := ensureLibraryTmp(filepath.Join(abs, library.DirName))
	switch {
	case gitErr != nil:
		log.Printf("library: adding skills from a repository is off: %v", gitErr)
	case tmpErr != nil:
		log.Printf("library: adding skills from a repository is off: %v", tmpErr)
	default:
		f.Git, f.TmpRoot = git, tmp
	}
	svc := library.NewService(st, f, nil, abs, nil)
	// PipeScript is the in-box pipe every session folder's box gets beside its
	// sessions (a plain command server, the same for every box).
	return st, svc, library.Sessions{Root: filepath.Join(stateRoot, librarySessionsDir), PipeScript: broker.MCPScript()}, nil
}

// libraryTokenResolver is the service's reader of a token entry's value, the
// one the broker's token routes use (credref.Default, which trims one trailing
// newline and refuses a control byte, so a file-stored token is not refused
// by Go as a header value). A nil store is left out of the resolver: a nil
// *Store must not become a non-nil interface, so a store reference then
// refuses as "not configured" instead of panicking.
func libraryTokenResolver(vstore *secretstore.Store) func(config.KeyRef) ([]byte, error) {
	d := credref.Default{}
	if vstore != nil {
		d.Store = vstore
	}
	return d.Resolve
}

// wireLibraryTokens gives the Library service the live token entries and the
// resolver (R20), once the broker has started and its token set exists. With
// the Library off (nil service) or no broker (nil tokens) it does nothing, so
// a bearer server then lists no token and cannot be added.
func wireLibraryTokens(svc *library.Service, tokens *tokenSet, vstore *secretstore.Store) {
	if svc == nil || tokens == nil {
		return
	}
	svc.SetTokens(tokens.Get, libraryTokenResolver(vstore))
}

// libraryTokenFunc is the spawn hooks' token source: it reads the broker's live
// token set from holder at every call, so a credential save is seen at once.
// Until the holder is filled (the hooks are copied before the broker starts),
// and with no broker, it reads no tokens.
func libraryTokenFunc(holder *atomic.Pointer[tokenSet]) func() []config.StaticToken {
	return func() []config.StaticToken { return holder.Load().Get() }
}

// newLibraryHooks builds the spawn's Library hooks. tokens is read at every
// spawn: libHooks is copied by value into the session manager before the
// broker starts, so it is a closure over a holder that is filled once the
// broker's token set exists. A nil tokens func and a nil storeLocked read as
// no tokens and a store not known to be locked.
func newLibraryHooks(st *library.Store, folders library.Sessions, tokens func() []config.StaticToken, storeLocked func() bool) library.SpawnHooks {
	return library.SpawnHooks{Store: st, Folders: folders, HostFolders: libraryHostSessions(folders), Tokens: tokens, StoreLocked: storeLocked}
}

// libraryHostSessions is the Host sessions' skills folder, beside the boxes' one.
func libraryHostSessions(boxes library.Sessions) library.HostSessions {
	return library.HostSessions{Root: filepath.Join(filepath.Dir(boxes.Root), libraryHostSessionsDir)}
}

// ensureLibraryTmp makes <lib>/tmp (0700) through an os.Root and refuses a link
// or a file where the folder belongs.
func ensureLibraryTmp(lib string) error {
	root, err := os.OpenRoot(lib)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Mkdir(libraryTmpDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := root.Lstat(libraryTmpDir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("library: %s is not a real folder", filepath.Join(lib, libraryTmpDir))
	}
	return nil
}

// clearLibraryTmp removes what an earlier run's fetch left in <lib>/tmp: the
// fetch-* repositories and found-* skill folders, each through an os.Root on
// the folder, by its own name (never a path). Nothing else in it is touched.
// For boot only: a fetch running meanwhile would lose its folder.
func clearLibraryTmp(lib string) error {
	root, err := os.OpenRoot(lib)
	if err != nil {
		return err
	}
	defer root.Close()
	fi, err := root.Lstat(libraryTmpDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("library: %s is not a real folder", filepath.Join(lib, libraryTmpDir))
	}
	tr, err := root.OpenRoot(libraryTmpDir)
	if err != nil {
		return err
	}
	defer tr.Close()
	d, err := tr.Open(".")
	if err != nil {
		return err
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, "fetch-") && !strings.HasPrefix(n, "found-") {
			continue
		}
		if err := tr.RemoveAll(n); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// libraryBootSweep is what runs once at start, before any spawn or request:
// the reasons the store left anything out (one log line each, no path), the
// version folders no entry owns, the fetch leftovers, and expired checks.
func libraryBootSweep(st *library.Store, svc *library.Service, dataDir string, logf func(string, ...any)) {
	if err := st.LoadErr(); err != nil {
		logf("library: %v", err) // the server log may name the file; the web layer answers with fixed words
	}
	for _, r := range st.LeftOut() {
		logf("library: %s", r)
	}
	if err := st.SweepVersions(); err != nil && st.LoadErr() == nil {
		logf("library: sweep of old versions: %v", err)
	}
	abs, err := filepath.Abs(dataDir)
	if err == nil {
		err = clearLibraryTmp(filepath.Join(abs, library.DirName))
	}
	if err != nil {
		logf("library: clearing the fetch folder: %v", err)
	}
	svc.Sweep()
}

// startLibrarySweep runs svc.Sweep every `every` until the returned stop is
// called, which waits for the goroutine (bounded).
func startLibrarySweep(svc interface{ Sweep() }, every time.Duration) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				svc.Sweep()
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(retentionStopWait):
		}
	}
}

// libraryLive is the live map Sessions.Sweep takes: every live boxed session
// by its box, Library content or not, since a running box's container mounts
// its folder. ids is the manager's LiveSessionBoxes (session id to box name,
// "" for a host session).
func libraryLive(ids map[string]string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for id, boxName := range ids {
		if boxName == "" {
			continue
		}
		if out[boxName] == nil {
			out[boxName] = map[string]bool{}
		}
		out[boxName][id] = true
	}
	return out
}

// bundleEntryCommands is what the bundle probes the image for: the token
// entries' commands, and the Library's shipped servers' programs with the
// launcher they run through. Always probed, so the bundle's hash does not
// change with whether the library store opened.
func bundleEntryCommands(ts []config.StaticToken) []string {
	cmds := append([]string{bundle.EntryLauncher}, library.ShippedCommands()...)
	for _, c := range entryMCPCommands(ts) {
		if c != bundle.EntryLauncher {
			cmds = append(cmds, c)
		}
	}
	return cmds
}

// libraryPluginCommands is the programs the stored plugins' stdio servers run
// (library.PluginCommands), for the bundle's image probe; nil with the Library
// off.
func libraryPluginCommands(st *library.Store) func() []string {
	if st == nil {
		return nil
	}
	return func() []string { return library.PluginCommands(st.List()) }
}

// libraryService puts the store and the service behind web.LibraryService.
// Both have an Add, so neither can be embedded.
type libraryService struct {
	st  *library.Store
	svc *library.Service
}

func (l libraryService) List() []library.Entry { return l.st.List() }
func (l libraryService) LoadErr() error        { return l.st.LoadErr() }
func (l libraryService) Check(ctx context.Context, r library.CheckRequest) (library.CheckResult, error) {
	return l.svc.Check(ctx, r)
}
func (l libraryService) Add(ctx context.Context, id string, p library.AddPick, actor string) ([]library.Entry, error) {
	return l.svc.Add(ctx, id, p, actor)
}
func (l libraryService) Remove(k library.Kind, name, actor string) error {
	return l.svc.Remove(k, name, actor) // a tool's files go with it
}
func (l libraryService) File(k library.Kind, name, rel string) ([]byte, error) {
	return l.svc.File(k, name, rel)
}
func (l libraryService) StagedFile(ctx context.Context, id, rel string) ([]byte, error) {
	return l.svc.StagedFile(ctx, id, rel)
}

// libraryKnown is the project save's existence check.
func libraryKnown(st *library.Store) func(kind, name string) bool {
	return func(kind, name string) bool {
		_, ok := st.Get(library.Kind(kind), name)
		return ok
	}
}

// libraryPreviewFunc answers GET /api/profiles/{name}/library: the project's
// picks and draft bindings through session.PreviewLibrary. src is the bundle
// provider, or a nil interface with the bundle off (never a typed nil). broker
// is whether the credential broker runs, as a spawn sees it. The project's tools
// and folders of programs are asked beside it, because every boxed session gets
// them, also one of a program for which PreviewLibrary has nothing to say.
func libraryPreviewFunc(draft func(config.AgentConfig) config.Bindings, hooks session.LibraryHooks, src session.LibraryPreviewer, folders session.ToolFolders, tools session.StoreTools, broker bool) func(string, account.Resolved, config.AgentConfig) (session.LibraryPreview, error) {
	return func(_ string, acct account.Resolved, p config.AgentConfig) (session.LibraryPreview, error) {
		own := session.PreviewTools(folders, tools, p.Library, p.ContextPaths)
		pv, err := session.PreviewLibrary(src, hooks, p.Bin, acct, draft(p), p.Library, broker, own.MCP)
		if err != nil {
			return pv, err
		}
		pv.Folders, pv.Tools = own.Folders, own.Tools
		pv.LeftOut = append(pv.LeftOut, own.LeftOut...)
		return pv, nil
	}
}

// sweepLibraryHost removes the Library folders of the Host sessions that are over.
// A Host agent that runs on without a session here (its reattach failed) still
// reads its folder; when nobody knows which agents run, nothing is removed.
func sweepLibraryHost(hs library.HostSessions, live map[string]bool, known bool) error {
	if !known {
		return nil
	}
	return hs.Sweep(live)
}

// libraryHostPreviewFunc answers the same for a Host session (?tier=host), as
// session.PreviewHostLibrary says it. The settings that can turn the skills off
// are read in the account's config folder and in the project's folder: a
// folder typed for one start is known only to that start.
func libraryHostPreviewFunc(hooks session.LibraryHooks, options []config.OptionDef, defaultCwd string) func(account.Resolved, config.AgentConfig) session.LibraryPreview {
	defs := make(map[string]config.OptionDef, len(options))
	for _, o := range options {
		defs[o.Key] = o
	}
	return func(acct account.Resolved, p config.AgentConfig) session.LibraryPreview {
		dir := acct.ConfigDir
		if acct.IsDefault {
			dir = ""
			if l, _ := bundle.LayoutFor(p.Bin); l.HostSkills != nil {
				dir = launcher.HostConfigDir(p, options, *l.HostSkills)
			}
		}
		cwd := p.DefaultCwd
		if cwd == "" {
			cwd = defaultCwd
		}
		if !filepath.IsAbs(cwd) {
			cwd = ""
		}
		args := append(slices.Clone(p.Args), config.OptionFlags(defs, config.StripBoxOnly(defs, p.Options))...)
		return session.PreviewHostLibrary(hooks, p.Bin, p.Library, bundle.HostRun{ConfigDir: dir, Cwd: cwd, Args: args,
			Env: func(name string) string { return launcher.HostEnvValue(p, name) }})
	}
}

// wireLibraryBroker is everything serve connects between the Library and the
// credential broker, once the broker has started and its token set exists (R20,
// R34: no reordering, right after the start): the spawn hooks' token holder is
// filled, the Library service gets the live tokens and the resolver, and the
// broker's /v1/mcp/<entry> route gets its entry and token source. client builds
// the upstream client of one MCP stream (mcpPinnedClient in production). With
// the Library off (nil store or service) the matching parts are skipped.
func wireLibraryBroker(b *brokerService, st *library.Store, svc *library.Service, vstore *secretstore.Store,
	holder *atomic.Pointer[tokenSet], client func(host string) *http.Client) {
	if b == nil {
		return
	}
	holder.Store(b.Tokens)
	wireLibraryTokens(svc, b.Tokens, vstore)
	b.wireMCP(st, client)
}

// recordLibraryNotCarried writes, at the first start of a build whose bundle
// no longer carries the host's skills, MCP servers and plugins (Library slice
// 2), the Library's once-only record of what they were and which accounts got
// them (every account whose tick is on now, the default as "default"). Every
// later start finds the record and writes nothing. A failure is logged and
// the start goes on: the record only drives New session's counts.
func recordLibraryNotCarried(svc *library.Service, accts *account.Store, logf func(string, ...any)) {
	var names []string
	for _, r := range accts.List() {
		if r.InheritPersonal {
			names = append(names, r.Name)
		}
	}
	wrote, err := svc.RecordNotCarried(names)
	switch {
	case err != nil:
		logf("library: recording what boxes no longer get from this machine: %v", err)
	case wrote:
		logf("library: recorded what boxes no longer get from this machine (%d inheriting accounts)", len(names))
	}
}

// libraryNotCarriedFunc is web.Server.LibraryNotCarried over the service.
func libraryNotCarriedFunc(svc *library.Service) func(string) (library.NotCarriedCounts, bool) {
	return svc.NotCarriedFor
}
