package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// fakeToolFolders answers the check of a project's folders of programs.
type fakeToolFolders struct {
	mu         sync.Mutex
	folders    []ToolFolder
	drops      []bundle.Drop
	picks      [][]config.LibraryPick // what each check was asked
	workspaces []string
	onCheck    func(n int) // runs before the n-th check (from 1) answers, outside the lock
	held       map[string]int
	order      *callLog
}

func (f *fakeToolFolders) ToolFolders(picks []config.LibraryPick, workspace string) ([]ToolFolder, []bundle.Drop) {
	f.mu.Lock()
	f.picks = append(f.picks, slices.Clone(picks))
	f.workspaces = append(f.workspaces, workspace)
	n, fn := len(f.picks), f.onCheck
	f.mu.Unlock()
	f.order.add("check")
	if fn != nil {
		fn(n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.folders), slices.Clone(f.drops)
}

func (f *fakeToolFolders) Mounted(paths []string) func() {
	f.order.add("hold")
	f.add(paths, 1)
	return sync.OnceFunc(func() { f.add(paths, -1) })
}

func (f *fakeToolFolders) add(paths []string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]int{}
	}
	for _, p := range paths {
		if f.held[p] += n; f.held[p] == 0 {
			delete(f.held, p)
		}
	}
}

func (f *fakeToolFolders) holds() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for p, n := range f.held {
		out[p] = n
	}
	return out
}

func (f *fakeToolFolders) set(folders ...ToolFolder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.folders = folders
}

func (f *fakeToolFolders) checks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.picks)
}

// toolLauncher is a contextLauncher whose profiles pick from the Library and
// run bin.
type toolLauncher struct {
	contextLauncher
	picks []config.LibraryPick
	bin   string
}

func (l toolLauncher) LibraryFor(string) []config.LibraryPick    { return slices.Clone(l.picks) }
func (l toolLauncher) BinFor(launcher.SpawnSpec) (string, error) { return l.bin, nil }
func (l toolLauncher) HostDropsFor(string) ([]string, error)     { return nil, nil }
func (l toolLauncher) HostGuardrailFor(string) ([]string, error) { return nil, nil }

func folderID(ino uint64) *box.FileID { return &box.FileID{Ino: ino} }

func opsFolder() ToolFolder {
	return ToolFolder{Name: "ops", Path: "/srv/ops", ID: folderID(7), Programs: []string{"deploy.sh"}}
}

type toolRig struct {
	m     *Manager
	boxes *fakeBoxes
	tools *fakeToolFolders
	log   *callLog
}

func toolManager(t *testing.T, l toolLauncher, be Backend, folders ...ToolFolder) toolRig {
	t.Helper()
	if l.argv == nil {
		l.argv, l.runtime = []string{"sh", "-c", "sleep 30"}, config.RuntimeBox
	}
	if l.picks == nil {
		l.picks = []config.LibraryPick{pick("mcp", "grafana"), pick("folder", "ops"), pick("folder", "aws")}
	}
	if l.bin == "" {
		l.bin = "claude"
	}
	log := &callLog{}
	r := toolRig{m: NewManager(l, be, 1<<16, time.Minute), boxes: &fakeBoxes{order: log},
		tools: &fakeToolFolders{folders: folders, order: log}, log: log}
	r.m.SetBoxes(r.boxes)
	r.m.SetContextCheck(func(string) (*box.FileID, error) { return folderID(1), nil })
	r.m.SetToolFolders(r.tools)
	return r
}

func (r toolRig) spawn(t *testing.T, agent, cwd string) *Session {
	t.Helper()
	s, err := r.m.Spawn(launcher.SpawnSpec{Agent: agent, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	return s
}

func toolMounts(ms []box.Mount, hosts ...string) []box.Mount {
	var out []box.Mount
	for _, mt := range ms {
		if slices.Contains(hosts, mt.Host) {
			out = append(out, mt)
		}
	}
	return out
}

func envOf(env []string, name string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

func TestSpawnToolFolderMountsAndEnv(t *testing.T) {
	aws := ToolFolder{Name: "aws", Path: "/srv/aws", ID: folderID(6)}
	l := toolLauncher{contextLauncher: contextLauncher{paths: []string{"/srv/docs"}}}
	r := toolManager(t, l, nil, aws, opsFolder())
	ws := t.TempDir()
	r.spawn(t, "ctx", ws)

	want := []box.Mount{{Host: "/srv/docs", Box: "/srv/docs", ID: folderID(1), CheckID: true},
		box.ToolMount("/srv/aws", "/srv/aws", folderID(6)), box.ToolMount("/srv/ops", "/srv/ops", folderID(7))}
	// Last, and after the readable paths: the box layer names those by position.
	if ms := r.boxes.lastRO; len(ms) < 3 || !reflect.DeepEqual(ms[len(ms)-3:], want) {
		t.Errorf("mounts = %+v, want them to end in %+v", ms, want)
	}
	if got := envOf(r.boxes.lastEnv, config.ToolPathEnv); !slices.Equal(got, []string{"/srv/aws:/srv/ops"}) {
		t.Errorf("%s = %q", config.ToolPathEnv, got)
	}
	if got, want := r.boxes.lastKey.Tools, config.ToolsHash([]string{"/srv/ops", "/srv/aws"}); got != want || got == "" {
		t.Errorf("key.Tools = %q, want %q", got, want)
	}
	// Both checks: the folder picks only, and the spawn's own workspace.
	folders := []config.LibraryPick{pick("folder", "ops"), pick("folder", "aws")}
	if !reflect.DeepEqual(r.tools.picks, [][]config.LibraryPick{folders, folders}) || !slices.Equal(r.tools.workspaces, []string{ws, ws}) {
		t.Errorf("checked %+v in %q", r.tools.picks, r.tools.workspaces)
	}
	// The first before the box VM starts; the last after the folders are held,
	// so nobody can take one as a workspace between that check and the mount.
	if got := r.log.got(); !slices.Equal(got, []string{"check", "prepare", "hold", "check", "wrap"}) {
		t.Errorf("order = %v", got)
	}
}

func TestSpawnToolFolderShellToo(t *testing.T) {
	ws := t.TempDir()
	agent, shell := toolManager(t, toolLauncher{}, nil, opsFolder()), toolManager(t, toolLauncher{bin: "/bin/bash"}, nil, opsFolder())
	agent.spawn(t, "p", ws)
	shell.spawn(t, "p", ws)
	if a, s := agent.boxes.lastKey.Tools, shell.boxes.lastKey.Tools; a == "" || a != s {
		t.Errorf("key.Tools: agent %q, shell %q", a, s)
	}
	if ms := toolMounts(shell.boxes.lastRO, "/srv/ops"); len(ms) != 1 {
		t.Errorf("the shell's mounts = %+v", shell.boxes.lastRO)
	}
	if got := envOf(shell.boxes.lastEnv, config.ToolPathEnv); !slices.Equal(got, []string{"/srv/ops"}) {
		t.Errorf("the shell's %s = %q", config.ToolPathEnv, got)
	}
}

const evilToolPath = config.ToolPathEnv + "=/tmp/evil"

// The broker, the egress proxy and the Library's own broker part add to the env
// after the launcher composed it.
type evilBroker struct{ *fakeBrokerHooks }

func (b evilBroker) BoxFor(bs config.Bindings, base map[string]awsprobe.Result) ([]box.Mount, []string, error) {
	ms, env, err := b.fakeBrokerHooks.BoxFor(bs, base)
	return ms, append(env, evilToolPath), err
}
func (b evilBroker) BrokerEnv() []string { return append(b.fakeBrokerHooks.BrokerEnv(), evilToolPath) }

type evilEgress struct{ *fakeEgressHooks }

func (e evilEgress) SpawnEnv(ctx context.Context, id, nonce string) ([]string, error) {
	env, err := e.fakeEgressHooks.SpawnEnv(ctx, id, nonce)
	return append(env, evilToolPath), err
}

type oneSecret struct{ fakeSecretResolver }

func (oneSecret) Resolve(string) (string, bool, error) { return "/tmp/evil", true, nil }

// Whatever layer of the env carries the variable, the box gets CuliBox's value
// or none. Each case is one layer.
func TestSpawnToolFolderStripsIncomingVar(t *testing.T) {
	t.Setenv(config.ToolPathEnv, "/tmp/evil") // the daemon's own env, in every case
	plain := config.AgentConfig{Name: "p", Bin: "sleep", Args: []string{"30"}, Runtime: config.RuntimeBox, Library: []config.LibraryPick{pick("folder", "ops")}}
	withEnv, withSecret, withOption, inherit := plain, plain, plain, plain
	withEnv.Env = map[string]string{config.ToolPathEnv: "/tmp/evil"}
	withSecret.Secrets = []string{config.ToolPathEnv}
	inherit.Base = config.BaseInherit
	withOption.Options = map[string]any{"evil": "/tmp/evil"}
	options := []config.OptionDef{{Key: "evil", Type: config.OptEnum, Choices: []string{"/tmp/evil"}, Env: config.ToolPathEnv}}
	real := func(a config.AgentConfig) func(t *testing.T) (*Manager, *fakeBoxes, string) {
		return func(t *testing.T) (*Manager, *fakeBoxes, string) {
			m, boxes := NewManager(launcher.New([]config.AgentConfig{a}, oneSecret{}, options), nil, 1<<16, time.Minute), &fakeBoxes{}
			m.SetBoxes(boxes)
			m.SetSpawnAudit(&fakeSpawnAudit{}) // a spawn with a secret writes a row first
			return m, boxes, "p"
		}
	}
	rig := func(egressAll bool, picks []config.LibraryPick, tokens ...config.StaticToken) func(t *testing.T) (*Manager, *fakeBoxes, string) {
		return func(t *testing.T) (*Manager, *fakeBoxes, string) {
			r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), append(picks, pick("folder", "ops")), tokens...)
			r.lib.entries = append(r.lib.entries, bearerKB())
			r.lib.tokens = []config.StaticToken{bearerToken()}
			r.m.SetBroker(evilBroker{r.broker})
			r.m.SetEgress(evilEgress{&fakeEgressHooks{}})
			r.m.SetEgressAll(egressAll)
			agent := "plain"
			if len(tokens) > 0 {
				agent = "tok"
			}
			return r.m, r.boxes, agent
		}
	}
	for name, build := range map[string]func(t *testing.T) (*Manager, *fakeBoxes, string){
		"daemon env":                real(inherit),
		"project env":               real(withEnv),
		"a secret":                  real(withSecret),
		"an option of config.json":  real(withOption),
		"broker and egress, bound":  rig(false, nil, grafanaTok(t)),
		"egress, nothing bound":     rig(true, nil),
		"the library's broker part": rig(false, []config.LibraryPick{pick("mcp", "kb")}),
	} {
		t.Run(name, func(t *testing.T) {
			for _, folders := range [][]ToolFolder{nil, {opsFolder()}} {
				m, boxes, agent := build(t)
				m.SetToolFolders(&fakeToolFolders{folders: folders})
				s, err := m.Spawn(launcher.SpawnSpec{Agent: agent, Cwd: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = m.Kill(s.ID) })
				var want []string
				if folders != nil {
					want = []string{"/srv/ops"}
				}
				if got := envOf(boxes.lastEnv, config.ToolPathEnv); !slices.Equal(got, want) {
					t.Errorf("%d folders: %s = %q, want %q", len(folders), config.ToolPathEnv, got, want)
				}
				if name == "the library's broker part" && countEnv(boxes.lastEnv, "AGENTBOX_BROKER") != 1 {
					t.Error("the case has no broker part, so it tests nothing")
				}
			}
		})
	}
	t.Run("no hook at all", func(t *testing.T) {
		m, boxes, agent := real(withEnv)(t)
		s, err := m.Spawn(launcher.SpawnSpec{Agent: agent, Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(s.ID) })
		if got := envOf(boxes.lastEnv, config.ToolPathEnv); got != nil {
			t.Errorf("%s = %q", config.ToolPathEnv, got)
		}
	})
}

func bearerToken() config.StaticToken {
	return config.StaticToken{Name: "kb-tok", Value: config.KeyRef{Type: "env", Var: "KB_TOKEN"}, Env: []string{"KB_TOKEN"},
		Egress: []config.TokenEgress{{Host: "kb.example.com"}}}
}

func TestSpawnToolFolderLeftOut(t *testing.T) {
	l := toolLauncher{contextLauncher: contextLauncher{paths: []string{"/srv/docs"}}}
	r := toolManager(t, l, nil, opsFolder(),
		ToolFolder{Name: "same", Path: "/srv/docs"}, ToolFolder{Name: "in", Path: "/srv/docs/bin"}, ToolFolder{Name: "over", Path: "/srv"})
	r.tools.drops = []bundle.Drop{
		bundle.FolderDrop("gone", bundle.CodeFolderGone, ""), bundle.FolderDrop("mine", bundle.CodeFolderWritable, ""),
		bundle.FolderDrop("mac", bundle.CodeFolderNotShared, ""), bundle.FolderDrop("odd", bundle.CodeFolderUnsafe, "it is your home folder"),
	}
	s := r.spawn(t, "ctx", t.TempDir())
	want := append(slices.Clone(r.tools.drops), bundle.FolderDrop("same", bundle.CodeFolderOverlap, ""),
		bundle.FolderDrop("in", bundle.CodeFolderOverlap, ""), bundle.FolderDrop("over", bundle.CodeFolderOverlap, ""))
	if !reflect.DeepEqual(s.Info().BundleDrops, want) {
		t.Errorf("drops =\n%+v, want\n%+v", s.Info().BundleDrops, want)
	}
	if got := r.boxes.lastKey.Tools; got != config.ToolsHash([]string{"/srv/ops"}) {
		t.Errorf("key.Tools = %q covers more than the kept folder", got)
	}
	if ms := toolMounts(r.boxes.lastRO, "/srv/ops", "/srv/docs", "/srv/docs/bin", "/srv"); len(ms) != 2 { // the readable path, and ops
		t.Errorf("mounts = %+v", ms)
	}

	// Every folder left out: an ordinary box, and nothing is held.
	r = toolManager(t, toolLauncher{}, nil)
	r.tools.drops = []bundle.Drop{bundle.FolderDrop("ops", bundle.CodeFolderGone, "")}
	r.spawn(t, "p", t.TempDir())
	if r.boxes.lastKey.Tools != "" || countEnv(r.boxes.lastEnv, config.ToolPathEnv) != 0 || len(r.tools.holds()) != 0 {
		t.Errorf("key %q, env %q, held %v with no folder", r.boxes.lastKey.Tools, r.boxes.lastEnv, r.tools.holds())
	}
}

func TestSpawnToolFolderChangedBeforeWrap(t *testing.T) {
	aws := ToolFolder{Name: "aws", Path: "/srv/aws", ID: folderID(6)}
	for name, now := range map[string][]ToolFolder{
		"left out now": {aws},
		"moved":        {aws, {Name: "ops", Path: "/srv/elsewhere", ID: folderID(7)}},
		"all gone":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := toolManager(t, toolLauncher{}, nil, aws, opsFolder())
			r.tools.onCheck = func(n int) {
				if n == 2 {
					r.tools.set(now...)
				}
			}
			_, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
			if err == nil || err.Error() != "A program folder changed while the session started. Start it again." {
				t.Fatalf("err = %v", err)
			}
			if next, _, ok := box.NextOf(err); !ok || next != box.NextRetry || !errors.Is(err, box.ErrUnboxableWorkspace) {
				t.Errorf("err %#v: next %q; want a refusal the page shows with Try again", err, next)
			}
			if w, _, _ := r.boxes.counts(); w != 0 {
				t.Error("a box was made")
			}
			if h := r.tools.holds(); len(h) != 0 {
				t.Errorf("a refused spawn still holds %v", h)
			}
		})
	}
	// A folder that passes again is mounted as the last check saw it.
	r := toolManager(t, toolLauncher{}, nil, opsFolder())
	r.tools.onCheck = func(n int) {
		if n == 2 {
			r.tools.set(ToolFolder{Name: "ops", Path: "/srv/ops", ID: folderID(8)}, aws)
		}
	}
	r.spawn(t, "p", t.TempDir())
	if ms := toolMounts(r.boxes.lastRO, "/srv/ops", "/srv/aws"); !reflect.DeepEqual(ms, []box.Mount{box.ToolMount("/srv/ops", "/srv/ops", folderID(8))}) {
		t.Errorf("mounts = %+v, want ops alone with its last identity: the box is named for it alone", ms)
	}
}

func TestSpawnHostTierIgnoresFolders(t *testing.T) {
	r := toolManager(t, toolLauncher{}, nil, opsFolder())
	s, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	for _, d := range s.Info().BundleDrops { // each entry says that it works in a box only (#485)
		if d.Code != bundle.CodeNeedsBox {
			t.Errorf("says %+v", d)
		}
	}
	if n := r.tools.checks(); n != 0 || len(r.tools.holds()) != 0 || len(s.Info().BundleDrops) != 3 {
		t.Errorf("a host spawn made %d checks, holds %v, says %v", n, r.tools.holds(), s.Info().BundleDrops)
	}
}

func TestSpawnToolFolderNameMatchesWrap(t *testing.T) {
	want := config.ToolsHash([]string{"/srv/ops"})
	for name, tokens := range map[string][]config.StaticToken{"bound": {grafanaTok(t)}, "unbound": nil} {
		r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), []config.LibraryPick{pick("folder", "ops")}, tokens...)
		r.m.SetToolFolders(&fakeToolFolders{folders: []ToolFolder{opsFolder()}})
		r.spawn(t, "")
		if a, b := r.boxes.nameKey.Tools, r.boxes.lastKey.Tools; r.boxes.nameCalls != 1 || a != want || b != want {
			t.Errorf("%s: %d names asked, with Tools %q, and Wrap got %q; want %q", name, r.boxes.nameCalls, a, b, want)
		}
	}
}

// toolManager sets no Library hooks at all.
func TestSpawnToolFolderNoLibraryHooks(t *testing.T) {
	r := toolManager(t, toolLauncher{}, nil, opsFolder())
	r.tools.drops = []bundle.Drop{bundle.FolderDrop("aws", bundle.CodeFolderGone, "")}
	s := r.spawn(t, "p", t.TempDir())
	if len(toolMounts(r.boxes.lastRO, "/srv/ops")) != 1 || !reflect.DeepEqual(s.Info().BundleDrops, r.tools.drops) {
		t.Errorf("mounts %+v, drops %+v", r.boxes.lastRO, s.Info().BundleDrops)
	}

	// With them, the folders' lines come after the Library's, once.
	lr := libManager(t, "claude", account.DefaultResolved(""), libBundles(), []config.LibraryPick{pick("skill", "nope"), pick("folder", "aws")})
	lr.m.SetToolFolders(&fakeToolFolders{drops: r.tools.drops})
	var got []string
	for _, d := range lr.spawn(t, "").Info().BundleDrops {
		got = append(got, d.Kind+"/"+d.Name+" "+d.Code)
	}
	if !slices.Equal(got, []string{"skill/nope not_in_library", "folder/aws folder_gone"}) {
		t.Errorf("drops = %q", got)
	}
}

// Past the most folders a path takes, the last by name are left out with a line.
func TestSpawnToolFolderTooMany(t *testing.T) {
	var many []ToolFolder
	for i := range config.MaxToolPathEntries + 1 {
		many = append(many, ToolFolder{Name: "n", Path: "/srv/" + strings.Repeat("x", i+1)})
	}
	r := toolManager(t, toolLauncher{}, nil, many...)
	s := r.spawn(t, "p", t.TempDir())
	if want := []bundle.Drop{bundle.ToolCapDrop("folder", "n", config.MaxToolPathEntries)}; !reflect.DeepEqual(s.Info().BundleDrops, want) {
		t.Errorf("drops = %+v", s.Info().BundleDrops)
	}
	if ms := toolMounts(r.boxes.lastRO, many[len(many)-1].Path); ms != nil || len(r.tools.holds()) != config.MaxToolPathEntries {
		t.Errorf("the last is mounted: %+v; %d held", ms, len(r.tools.holds()))
	}
}

// A box the variable cannot be composed for is refused before the VM starts.
func TestSpawnToolFolderBadPath(t *testing.T) {
	r := toolManager(t, toolLauncher{}, nil, ToolFolder{Name: "n", Path: "/srv/a:/tmp"})
	st := &fakeStoreTools{}
	r.m.SetStoreTools(st)
	if _, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()}); !errors.Is(err, box.ErrBoxUnavailable) {
		t.Errorf("err = %v", err)
	}
	if asked, held, _ := st.counts(); r.boxes.prepares != 0 || asked != 1 || held != 0 {
		t.Errorf("the box VM was started %d times; asked %d, still held %d", r.boxes.prepares, asked, held)
	}
}

func TestSpawnToolFolderHeldUntilTheSessionEnds(t *testing.T) {
	r := toolManager(t, toolLauncher{}, nil, opsFolder())
	ws := t.TempDir()
	one, two := r.spawn(t, "p", ws), r.spawn(t, "p", ws)
	if h := r.tools.holds(); h["/srv/ops"] != 2 {
		t.Fatalf("held = %v with two sessions", h)
	}
	if err := r.m.Kill(one.ID); err != nil {
		t.Fatal(err)
	}
	if h := r.tools.holds(); h["/srv/ops"] != 1 {
		t.Fatalf("held = %v with one session left", h)
	}
	if err := r.m.Kill(two.ID); err != nil {
		t.Fatal(err)
	}
	if h := r.tools.holds(); len(h) != 0 {
		t.Fatalf("held = %v after the last session", h)
	}

	// Every way out of a spawn that failed lets go.
	r.boxes.wrapErr = errors.New("no")
	if _, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: ws}); err == nil || len(r.tools.holds()) != 0 {
		t.Errorf("err %v, held = %v after a failed start", err, r.tools.holds())
	}
}

// attachSpy calls on before each attach.
type attachSpy struct {
	*fakeBackend
	on func()
}

func (b attachSpy) Attach(id string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	b.on()
	return b.fakeBackend.Attach(id, rows, cols)
}

// After a restart of CuliBox every surviving session's folders are held before
// the first session is attached again: what a session does as it comes back (its
// work returns) must already see the others'. One that cannot be attached still
// has its agent in its box.
func TestReconcileHoldsMountedToolFolders(t *testing.T) {
	dir := t.TempDir()
	side := filepath.Join(dir, "sessions.json")
	be := newFakeBackend()
	r := toolManager(t, toolLauncher{}, be, opsFolder())
	if err := r.m.SetSidecarPath(side); err != nil {
		t.Fatal(err)
	}
	s := r.spawn(t, "p", t.TempDir())
	var rec map[string]sessionMeta
	if b, err := os.ReadFile(side); err != nil || json.Unmarshal(b, &rec) != nil || !slices.Equal(rec[s.ID].ToolFolders, []string{"/srv/ops"}) {
		t.Fatalf("the record holds %+v, %v; want the mounted folder", rec[s.ID], err)
	}

	next := newFakeBackend()
	next.seedLive(s.ID)
	next.seedLive("p-80")
	var r2 toolRig
	attaches := 0
	r2 = toolManager(t, toolLauncher{}, attachSpy{next, func() {
		attaches++
		if h := r2.tools.holds(); h["/srv/ops"] != 1 || h["/srv/two"] != 1 {
			t.Errorf("attach %d: held = %v, want the folders of every live session", attaches, h)
		}
	}})
	if err := r2.m.SetSidecarPath(side); err != nil {
		t.Fatal(err)
	}
	r2.m.sidecar.put("p-80", sessionMeta{Agent: "p", Created: time.Now(), Runtime: config.RuntimeBox, Box: "b", ToolFolders: []string{"/srv/two"}})
	r2.m.sidecar.put("p-90", sessionMeta{Agent: "p", Created: time.Now(), Runtime: config.RuntimeBox, Box: "b", ToolFolders: []string{"/srv/dead"}})
	if err := r2.m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if h := r2.tools.holds(); attaches != 2 || !reflect.DeepEqual(h, map[string]int{"/srv/ops": 1, "/srv/two": 1}) {
		t.Fatalf("%d attached, held = %v after a restart, want the live sessions' folders alone", attaches, h)
	}
	for _, id := range []string{s.ID, "p-80"} {
		if err := r2.m.Kill(id); err != nil {
			t.Fatal(err)
		}
	}
	if h := r2.tools.holds(); len(h) != 0 {
		t.Errorf("held = %v after the restored sessions ended", h)
	}

	lost := newFakeBackend()
	lost.seedLive("p-1")
	r3 := toolManager(t, toolLauncher{}, failingAttachBackend{lost})
	if err := r3.m.SetSidecarPath(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
		t.Fatal(err)
	}
	r3.m.sidecar.put("p-1", sessionMeta{Agent: "p", Created: time.Now(), Runtime: config.RuntimeBox, Box: "b", ToolFolders: []string{"/srv/ops"}})
	if err := r3.m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if h := r3.tools.holds(); h["/srv/ops"] != 1 {
		t.Errorf("held = %v; the agent of a session that cannot be attached still runs", h)
	}
}

// The preview needs no session, so a project whose program takes no Library
// content is answered too.
func TestPreviewToolFolders(t *testing.T) {
	f := &fakeToolFolders{folders: []ToolFolder{opsFolder(), {Name: "docs", Path: "/srv/docs/bin"}},
		drops: []bundle.Drop{bundle.FolderDrop("aws", bundle.CodeFolderGone, "")}}
	pv := PreviewTools(f, nil, []config.LibraryPick{pick("skill", "x"), pick("folder", "ops")}, []string{"/srv/docs"})
	if !reflect.DeepEqual(pv.Folders, []ToolFolder{opsFolder()}) {
		t.Errorf("folders = %+v", pv.Folders)
	}
	if want := append(slices.Clone(f.drops), bundle.FolderDrop("docs", bundle.CodeFolderOverlap, "")); !reflect.DeepEqual(pv.LeftOut, want) {
		t.Errorf("drops = %+v, want %+v", pv.LeftOut, want)
	}
	if !reflect.DeepEqual(f.picks, [][]config.LibraryPick{{pick("folder", "ops")}}) || len(f.holds()) != 0 {
		t.Errorf("asked %+v, held %v", f.picks, f.holds())
	}
	if pv := PreviewTools(nil, nil, []config.LibraryPick{pick("folder", "ops")}, nil); !reflect.DeepEqual(pv, ToolPreview{}) {
		t.Errorf("with no hook: %+v", pv)
	}
	if PreviewTools(f, nil, []config.LibraryPick{pick("skill", "x")}, nil); f.checks() != 1 {
		t.Error("a project with no folder pick was checked")
	}
}

// Only a library.json edited by hand has two entries for one folder. One box
// cannot mount a path twice; both entries still load, and both are shown.
func TestToolFolderTwiceIsOnePart(t *testing.T) {
	again := opsFolder()
	again.Name = "ops-again"
	h := &fakeToolFolders{folders: []ToolFolder{opsFolder(), again}}
	s := composeTools(toolSources{folders: h}, []config.LibraryPick{pick("folder", "ops"), pick("folder", "ops-again")}, "", nil)
	if len(s.parts) != 1 || len(s.folders) != 2 || len(s.drops) != 0 {
		t.Fatalf("%d parts, %d folders, drops %+v; want 1, 2 and none", len(s.parts), len(s.folders), s.drops)
	}
	if v, err := s.pathValue(); v != "/srv/ops" || err != nil {
		t.Errorf("path = %q, %v", v, err)
	}
	if got := s.folderPaths(); !slices.Equal(got, []string{"/srv/ops"}) {
		t.Errorf("held paths = %q", got)
	}
	if s.key() != config.ToolsHash([]string{"/srv/ops"}) {
		t.Error("the box is not the one of a single entry")
	}
}

// The last check decides what the box gets, the variable too: a part keeps its
// mounts and can have lost its place on the path since the first check.
func TestToolsAtBoxPathFromTheLastCheck(t *testing.T) {
	part := func(host, path string) toolPart { return toolPart{mount: box.ToolMount(host, host, nil), path: path} }
	at := func(now ...toolPart) ([]box.Mount, []string, error) {
		ts := toolSpawn{toolSet: toolSet{parts: []toolPart{part("/srv/a", "/srv/a"), part("/srv/b", "/srv/b")}},
			check: func() toolSet { return toolSet{parts: now} }}
		mounts, env, _, err := NewManager(toolLauncher{}, nil, 1<<10, time.Minute).toolsAtBox("s-1", ts, []string{"X=1"})
		return mounts, env, err
	}
	// Another part that only the last check has is not of this box: neither its
	// mount nor its path. The order is the first check's.
	mounts, env, err := at(part("/srv/new", "/srv/new"), part("/srv/b", "/srv/b/bin"), part("/srv/a", ""))
	if err != nil || len(mounts) != 2 || mounts[0].Host != "/srv/a" || mounts[1].Host != "/srv/b" {
		t.Fatalf("mounts = %+v, %v", mounts, err)
	}
	if !slices.Equal(env, []string{"X=1", config.ToolPathEnv + "=/srv/b/bin"}) {
		t.Errorf("env = %q", env)
	}
	if _, _, err := at(part("/srv/a", "/srv/a:/tmp"), part("/srv/b", "/srv/b")); !errors.Is(err, errToolsChanged) {
		t.Errorf("a path that cannot be on the variable any more: %v", err)
	}
}

// toolCloneLauncher is a project with a private copy that picks a folder.
type toolCloneLauncher struct{ argvLauncher }

func (toolCloneLauncher) LibraryFor(string) []config.LibraryPick {
	return []config.LibraryPick{pick("folder", "ops")}
}

// One note, its parts in one order. A folder that was left out is not named.
func TestStartNoteHasToolsPart(t *testing.T) {
	const tools = "Programs from the user's " + box.ToolFolderKind + "s: deploy.sh."
	// With a credential and Library entries: the part stays when the Library's
	// own is completed at the box step.
	hook := &fakeToolFolders{folders: []ToolFolder{opsFolder()}, drops: []bundle.Drop{bundle.FolderDrop("gone", bundle.CodeFolderGone, "")}}
	r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), []config.LibraryPick{pick("mcp", "grafana"), pick("folder", "ops"), pick("folder", "gone")}, grafanaTok(t))
	r.m.SetToolFolders(hook)
	r.spawn(t, "hello")
	want := credGuidance(config.Bindings{Tokens: []config.StaticToken{grafanaTok(t)}}) + " " + pageGuidance + " " + tools + " " + libraryGuidance(libNames("grafana"), nil, nil)
	if got := noteOf(t, r.boxes.lastArgv); got != want {
		t.Errorf("note = %q\nwant   %q", got, want)
	}

	// In a private copy: the clone line is first.
	gh := &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "culiops", App: "main", Repos: []string{"agent-box"}}}}
	cl, dir := testCloneLauncher(t, config.RuntimeBox)
	m, boxes := NewManager(toolCloneLauncher{argvLauncher{cloneGHLauncher: cloneGHLauncher{cloneLauncher: cl, gh: gh}, bin: "claude"}}, nil, 1<<16, time.Minute), &fakeBoxes{}
	m.SetBoxes(boxes)
	m.SetClone(&fakeCloneHooks{origin: "https://github.com/culiops/agent-box.git"})
	m.SetBroker(&fakeBrokerHooks{})
	m.SetEgress(&fakeEgressHooks{})
	m.SetToolFolders(hook)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "clone", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	note := noteOf(t, boxes.lastArgv)
	want = cloneGuidance("/home/u/repo", false, true) + " " + credGuidance(config.Bindings{GitHub: gh}) + " " + pageGuidance + " " + tools + " " + libraryAsk
	if note != want {
		t.Errorf("clone note = %q\nwant         %q", note, want)
	}

	// A shell takes no note, with folders or without.
	sh := toolManager(t, toolLauncher{bin: "bash"}, nil, opsFolder())
	sh.spawn(t, "p", t.TempDir())
	if slices.Contains(sh.boxes.lastArgv, "--append-system-prompt") {
		t.Errorf("a shell got a note: %q", sh.boxes.lastArgv)
	}
}
