package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/instancelock"
	"github.com/culiops/culibox/internal/rootmove"
	"github.com/culiops/culibox/internal/secretstore"
)

// rootEnv is one test's home with a legacy data root, fake keepers and a log.
type rootEnv struct {
	home, legacy, newRoot, xdg string
	logs                       []string
}

func (e *rootEnv) logf(f string, a ...any) { e.logs = append(e.logs, fmt.Sprintf(f, a...)) }

func newRootEnv(t *testing.T) *rootEnv {
	t.Helper()
	home := t.TempDir()
	e := &rootEnv{home: home}
	e.newRoot, e.legacy = config.DefaultRoots(home)
	e.xdg = filepath.Join(home, ".config")
	keepers := map[string]*secretstore.FakeKeeper{}
	forHash := func(h string) secretstore.Keeper {
		if keepers[h] == nil {
			keepers[h] = secretstore.NewFakeKeeper(true)
		}
		return keepers[h]
	}
	oldK, oldH := newKeeper, newKeeperForHash
	newKeeper = func(dir string) secretstore.Keeper { return forHash(secretstore.KeyHash(dir)) }
	newKeeperForHash = forHash
	t.Cleanup(func() { newKeeper, newKeeperForHash = oldK, oldH })
	if err := os.MkdirAll(e.legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	return e
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMoveDataRootBindsDeps(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.legacy, "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	// Each rewriter has something to rewrite: the sidecar, an account's status
	// line and an analytics ingest row.
	writeFile(t, filepath.Join(e.legacy, "sessions.json"),
		`{"claude-1":{"agent":"claude","config_dir":"`+e.legacy+`/accounts/w/claude"}}`)
	writeFile(t, filepath.Join(e.legacy, "accounts", "w", "claude", "settings.json"),
		`{"statusLine":{"type":"command","command":"`+e.legacy+`/bin/sl.sh"}}`)
	st, err := analytics.Open(filepath.Join(e.legacy, "analytics.db"))
	if err != nil {
		t.Fatal(err)
	}
	transcript := e.legacy + "/boxstate/b/.claude/projects/p/a.jsonl"
	p := &analytics.Parsed{Tokens: map[analytics.TokKey]*analytics.Tok{}, Attrs: map[analytics.AttrKey]int64{}}
	if err := st.Apply("S1", "proj", transcript, analytics.RootInfo{}, p, true, 10, 10, 1, nil); err != nil {
		t.Fatal(err)
	}
	st.Close()

	out, err := moveDataRoot(e.home, e.xdg, "linux", e.logf)
	if err != nil || !out.Moved || out.Reason != "" {
		t.Fatalf("outcome %+v err %v; logs %v", out, err, e.logs)
	}
	if fi, err := os.Lstat(e.newRoot); err != nil || !fi.IsDir() {
		t.Fatalf("new root: %v", err)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("no link left at the old path: %v", err)
	}
	if _, src, err := config.Resolve("", false, e.home, e.xdg, ""); err != nil || src.Root.Kind != config.RootLinked || src.Root.Path != e.newRoot {
		t.Fatalf("Resolve after the move: %+v %v", src.Root, err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.newRoot, "sessions.json")); !strings.Contains(string(b), e.newRoot+"/accounts/w/claude") || strings.Contains(string(b), e.legacy) {
		t.Errorf("sidecar not rewritten: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(e.newRoot, "accounts", "w", "claude", "settings.json")); !strings.Contains(string(b), e.newRoot+"/bin/sl.sh") {
		t.Errorf("status line not rewritten: %s", b)
	}
	st, err = analytics.Open(filepath.Join(e.newRoot, "analytics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	moved := strings.Replace(transcript, e.legacy, e.newRoot, 1)
	if _, _, ok, _, _, err := st.State(moved); err != nil || !ok {
		t.Errorf("analytics ingest row not rewritten to %s: ok=%v err=%v", moved, ok, err)
	}
	if _, _, ok, _, _, err := st.State(transcript); err != nil || !ok {
		t.Errorf("legacy analytics ingest row dropped (R12 copies): ok=%v err=%v", ok, err)
	}
	// A second start has nothing to move.
	if out, err := moveDataRoot(e.home, e.xdg, "linux", e.logf); err != nil || out.Moved || out.Reason != "" {
		t.Fatalf("second start: %+v %v", out, err)
	}
}

func TestMoveDataRootSkipsWithEnvHome(t *testing.T) {
	e := newRootEnv(t)
	out, err := maybeMoveDataRoot("serve", "", false, false, "/somewhere/else", e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved || out.Reason != "" {
		t.Fatalf("%+v %v", out, err)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || !fi.IsDir() {
		t.Fatal("the legacy root must stay untouched with a root env var")
	}
	// Only serve moves.
	if _, err := maybeMoveDataRoot("doctor", "", false, false, "", e.home, e.xdg, "linux", e.logf); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(e.legacy); !fi.IsDir() {
		t.Fatal("doctor must not move the root")
	}
	if _, err := os.Lstat(e.newRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new root exists: %v", err)
	}
	// And with no env var, serve does.
	if out, err := maybeMoveDataRoot("serve", "", false, false, "", e.home, e.xdg, "linux", e.logf); err != nil || !out.Moved {
		t.Fatalf("serve: %+v %v", out, err)
	}
}

func TestMoveDataRootSkipsExplicitDataDir(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.legacy, "config.json"), `{"data_dir":"`+filepath.Join(e.home, "elsewhere")+`"}`)
	out, err := moveDataRoot(e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved || !strings.Contains(out.Reason, "data_dir") {
		t.Fatalf("%+v %v", out, err)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || !fi.IsDir() {
		t.Fatal("the legacy root must stay")
	}
	if !strings.Contains(strings.Join(e.logs, "\n"), "data root: kept at "+e.legacy+" (config.json sets data_dir); serve does not move it while the config in use sets data_dir") {
		t.Fatalf("logs: %v", e.logs)
	}
}

// Precondition (e) reads config.json then credentials.json, by position.
func TestMoveDataRootConfigTextsInOrder(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.legacy, "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	writeFile(t, filepath.Join(e.legacy, "credentials.json"), `{"note":"`+e.legacy+`/key"}`)
	out, err := moveDataRoot(e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved || !strings.Contains(out.Reason, "credentials.json names a path inside") {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestMoveDataRootKeepsRootWithLiveLock(t *testing.T) {
	e := newRootEnv(t)
	release, err := instancelock.Acquire(e.legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	out, err := moveDataRoot(e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved || out.Reason != "another serve holds it" {
		t.Fatalf("%+v %v", out, err)
	}
}

// R2: the ~/.config file moves only while this process holds the instance lock
// on the root in use; a lock held elsewhere skips it.
func TestMoveDataRootXDGMoveHoldsTheLock(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.xdg, "agent-box", "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	real := rootmoveXDG
	var heldDuring bool
	rootmoveXDG = func(base string) (bool, error) {
		_, err := instancelock.Acquire(e.legacy)
		heldDuring = errors.Is(err, instancelock.ErrLocked)
		return real(base)
	}
	t.Cleanup(func() { rootmoveXDG = real })
	if _, err := moveDataRoot(e.home, e.xdg, "linux", e.logf); err != nil {
		t.Fatal(err)
	}
	if !heldDuring {
		t.Fatal("the XDG move ran without the instance lock held")
	}
	if fi, err := os.Lstat(filepath.Join(e.xdg, "culibox", "config.json")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("config not moved: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(e.xdg, "agent-box", "config.json")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("no link at the old file: %v", err)
	}
}

func TestMoveDataRootHeldLockSkipsXDGMove(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.xdg, "agent-box", "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	release, err := instancelock.Acquire(e.legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	real := rootmoveXDG
	called := false
	rootmoveXDG = func(base string) (bool, error) { called = true; return real(base) }
	t.Cleanup(func() { rootmoveXDG = real })
	if _, err := moveDataRoot(e.home, e.xdg, "linux", e.logf); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("the XDG move ran although another serve holds the root")
	}
	if _, err := os.Lstat(filepath.Join(e.xdg, "culibox")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("~/.config/culibox exists: %v", err)
	}
	if !strings.Contains(strings.Join(e.logs, "\n"), "another serve holds") {
		t.Fatalf("no log line: %v", e.logs)
	}
}

// A root that cannot be resolved skips the whole move: the normal start reports it.
func TestMoveDataRootRootErrorSkips(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.legacy, "a"), "x")
	writeFile(t, filepath.Join(e.newRoot, "b"), "x")
	writeFile(t, filepath.Join(e.xdg, "agent-box", "config.json"), `{}`)
	out, err := moveDataRoot(e.home, e.xdg, "linux", e.logf)
	if err != nil || out != (rootmove.Outcome{}) {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := os.Lstat(filepath.Join(e.xdg, "culibox")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the XDG move must be skipped too: %v", err)
	}
}

// Run is called on every serve start, not only for a legacy root: a journal in
// the new root is an interrupted move to finish.
func TestMoveDataRootResumesInterruptedMove(t *testing.T) {
	e := newRootEnv(t)
	if err := os.Remove(e.legacy); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.newRoot, "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	writeFile(t, filepath.Join(e.newRoot, rootmove.JournalName), e.legacy+"\n"+secretstore.KeyHash(e.legacy)+"\n")
	out, err := moveDataRoot(e.home, e.xdg, "linux", e.logf)
	if err != nil || !out.Moved || !out.Resumed {
		t.Fatalf("%+v %v; logs %v", out, err, e.logs)
	}
	if _, err := os.Lstat(filepath.Join(e.newRoot, rootmove.JournalName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal left: %v", err)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("no link left: %v", err)
	}
}

// The "profiles used to live there" check follows the resolution: with only the
// new root present it names the new root, not a hard-coded legacy path.
func TestWarnLeftBehindProfilesUsesResolvedRoot(t *testing.T) {
	e := newRootEnv(t)
	if err := os.Remove(e.legacy); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.newRoot, "profiles.json"), `{}`)
	got := captureLog(t, func() {
		warnLeftBehindProfiles(config.Config{}, e.home, filepath.Join(e.home, "other", "profiles.json"))
	})
	if !strings.Contains(got, e.newRoot+"/profiles.json") {
		t.Fatalf("log: %q", got)
	}
}

// R7: serve -config x.json loads a file the move cannot inspect, so nothing moves:
// not the root, not the ~/.config file.
func TestMoveDataRootSkipsExplicitConfig(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.xdg, "agent-box", "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	called := false
	real := rootmoveXDG
	rootmoveXDG = func(base string) (bool, error) { called = true; return real(base) }
	t.Cleanup(func() { rootmoveXDG = real })
	explicit := filepath.Join(e.home, "x.json")
	writeFile(t, explicit, `{"bind_addr":"127.0.0.1:8899"}`)
	out, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved || !strings.Contains(out.Reason, "-config") {
		t.Fatalf("%+v %v", out, err)
	}
	if called {
		t.Fatal("the XDG move ran with -config set")
	}
	if fi, err := os.Lstat(e.legacy); err != nil || !fi.IsDir() {
		t.Fatal("the legacy root must stay")
	}
	if _, err := os.Lstat(e.newRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new root exists: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(e.xdg, "agent-box", "config.json")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("~/.config/agent-box/config.json touched: %v", err)
	}
	if !strings.Contains(strings.Join(e.logs, "\n"), "data root: kept at "+e.legacy+" (serve -config is set") {
		t.Fatalf("logs: %v", e.logs)
	}
}

// R14: -config skips a fresh move but not a resume. An interrupted move (the
// journal in the default new root) is finished whatever config serve loads.
func TestMoveDataRootResumesUnderExplicitConfig(t *testing.T) {
	e := newRootEnv(t)
	if err := os.Remove(e.legacy); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.newRoot, "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	writeFile(t, filepath.Join(e.newRoot, rootmove.JournalName), e.legacy+"\n"+secretstore.KeyHash(e.legacy)+"\n")
	writeFile(t, filepath.Join(e.xdg, "agent-box", "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	called := false
	real := rootmoveXDG
	rootmoveXDG = func(base string) (bool, error) { called = true; return real(base) }
	t.Cleanup(func() { rootmoveXDG = real })
	explicit := filepath.Join(e.home, "x.json") // no data_dir: the instance uses the default root
	writeFile(t, explicit, `{"bind_addr":"127.0.0.1:8899"}`)
	out, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf)
	if err != nil || !out.Moved || !out.Resumed {
		t.Fatalf("%+v %v; logs %v", out, err, e.logs)
	}
	if _, err := os.Lstat(filepath.Join(e.newRoot, rootmove.JournalName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal left: %v", err)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("no link left: %v", err)
	}
	if called {
		t.Fatal("the XDG move ran with -config set")
	}
}

// pendingMove leaves e as a kill after the rename leaves it: the legacy root
// gone and the journal body in the new root.
func pendingMove(t *testing.T, e *rootEnv, journal string) {
	t.Helper()
	if err := os.Remove(e.legacy); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.newRoot, "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	writeFile(t, filepath.Join(e.newRoot, rootmove.JournalName), journal)
}

// #273: a -config instance whose data_dir is elsewhere does not protect the
// default roots from its boxes, so it never finishes a move found there: the
// journal could be a box's. The move is left for a start that uses that root.
func TestMoveDataRootExplicitConfigSkipsResumeOutsideItsRoot(t *testing.T) {
	e := newRootEnv(t)
	pendingMove(t, e, e.legacy+"\n"+secretstore.KeyHash(e.legacy)+"\n")
	explicit := filepath.Join(e.home, "x.json")
	writeFile(t, explicit, `{"data_dir":"`+filepath.Join(e.home, "elsewhere")+`"}`)
	out, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved || out.Resumed || !strings.Contains(out.Reason, "data_dir") {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := os.Lstat(filepath.Join(e.newRoot, rootmove.JournalName)); err != nil {
		t.Fatalf("journal removed: %v", err)
	}
	if _, err := os.Lstat(e.legacy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a link was made at the legacy path: %v", err)
	}
	if !strings.Contains(strings.Join(e.logs, "\n"), "not finished") {
		t.Fatalf("logs: %v", e.logs)
	}
}

// #273: an unreadable journal in a root the -config instance does not use is
// logged and skipped; it must not stop serve.
func TestMoveDataRootExplicitConfigIgnoresBadJournalOutsideItsRoot(t *testing.T) {
	e := newRootEnv(t)
	pendingMove(t, e, "not a journal")
	explicit := filepath.Join(e.home, "x.json")
	writeFile(t, explicit, `{"data_dir":"`+filepath.Join(e.home, "elsewhere")+`"}`)
	out, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved {
		t.Fatalf("%+v %v", out, err)
	}
	if len(e.logs) == 0 {
		t.Fatal("the skipped move was not logged")
	}
}

// #273: a -config whose data_dir names the default new root uses it, so the
// interrupted move there is finished (R14), and a bad journal still stops serve.
func TestMoveDataRootExplicitConfigResumesInItsOwnRoot(t *testing.T) {
	e := newRootEnv(t)
	pendingMove(t, e, e.legacy+"\n"+secretstore.KeyHash(e.legacy)+"\n")
	explicit := filepath.Join(e.home, "x.json")
	writeFile(t, explicit, `{"data_dir":"`+e.newRoot+`/"}`)
	out, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf)
	if err != nil || !out.Moved || !out.Resumed {
		t.Fatalf("%+v %v; logs %v", out, err, e.logs)
	}

	e = newRootEnv(t)
	pendingMove(t, e, "not a journal")
	explicit = filepath.Join(e.home, "x.json")
	writeFile(t, explicit, `{"data_dir":"`+e.newRoot+`"}`)
	if _, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf); err == nil {
		t.Fatal("a bad journal in the instance's own root must stop serve")
	}
}

// #273 review: a data_dir naming the legacy path, which a pending move has
// already emptied, protects that path only; the journal sits in the new root,
// unprotected, so it is not finished. A -config that cannot be read uses no
// root either.
func TestMoveDataRootExplicitConfigSkipsResumeForLegacyDataDirOrBadConfig(t *testing.T) {
	for name, body := range map[string]string{
		"legacy data_dir": `{"data_dir":"LEGACY"}`,
		"unreadable":      `{`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newRootEnv(t)
			pendingMove(t, e, e.legacy+"\n"+secretstore.KeyHash(e.legacy)+"\n")
			explicit := filepath.Join(e.home, "x.json")
			writeFile(t, explicit, strings.Replace(body, "LEGACY", e.legacy, 1))
			out, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf)
			if err != nil || out.Moved || out.Reason == "" {
				t.Fatalf("%+v %v", out, err)
			}
			if _, err := os.Lstat(e.legacy); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a link was made at the legacy path: %v", err)
			}
		})
	}
}

// --- #266: serve warns about a ~/.config/culibox file read before the move ---

// startConfigWarnings is what serve does at start for the config row: the
// move, Resolve, then the warning with the move's outcome.
func startConfigWarnings(t *testing.T, e *rootEnv) []string {
	t.Helper()
	out, err := moveDataRoot(e.home, e.xdg, "linux", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	_, src, err := config.Resolve("", false, e.home, e.xdg, "")
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	serveStartWarnings("serve", src, nil, startFacts(out), func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })
	return logs
}

const warnCfg = `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"a"}]}`

func TestServeWarnsOnceForTheCuliboxConfigFile(t *testing.T) {
	e := newRootEnv(t)
	file := filepath.Join(e.xdg, "culibox", "config.json")
	writeFile(t, file, warnCfg)
	logs := startConfigWarnings(t, e)
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "WARNING: ") || !strings.Contains(logs[0], file) {
		t.Fatalf("first start: %v", logs)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the data root did not move in this start: %v", err)
	}
	if logs := startConfigWarnings(t, e); len(logs) != 0 {
		t.Fatalf("second start, root already moved: %v", logs)
	}
}

func TestServeWarnsWhileTheMoveIsDeferred(t *testing.T) {
	e := newRootEnv(t)
	file := filepath.Join(e.xdg, "culibox", "config.json")
	writeFile(t, file, `{"bind_addr":"127.0.0.1:8899","data_dir":"`+e.legacy+`","agents":[{"name":"a","bin":"a"}]}`)
	// data_dir in the config only blocks the move when the file the move reads
	// is that one: it is, so the root stays legacy.
	logs := startConfigWarnings(t, e)
	if len(logs) != 1 || !strings.Contains(logs[0], file) {
		t.Fatalf("%v", logs)
	}
}

func TestServeDoesNotWarnForOtherConfigSources(t *testing.T) {
	cases := map[string]func(e *rootEnv){
		"agent-box file moved by this start": func(e *rootEnv) {
			writeFile(t, filepath.Join(e.xdg, "agent-box", "config.json"), warnCfg)
		},
		"config in the data root": func(e *rootEnv) {
			writeFile(t, filepath.Join(e.legacy, "config.json"), warnCfg)
			writeFile(t, filepath.Join(e.xdg, "culibox", "config.json"), warnCfg)
		},
		"fresh culibox root": func(e *rootEnv) {
			if err := os.Remove(e.legacy); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(e.newRoot, "x"), "x")
			writeFile(t, filepath.Join(e.xdg, "culibox", "config.json"), warnCfg)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newRootEnv(t)
			setup(e)
			if logs := startConfigWarnings(t, e); len(logs) != 0 {
				t.Fatalf("%v", logs)
			}
		})
	}
}

// #266 review: an agent-box directory WITHOUT a config.json makes serve's
// ~/.config step link agent-box/config.json to the culibox file before Resolve.
// That link is not evidence of where the file came from: the warning stays.
func TestServeWarnsWhenOnlyARelinkHappened(t *testing.T) {
	e := newRootEnv(t)
	file := filepath.Join(e.xdg, "culibox", "config.json")
	writeFile(t, file, warnCfg)
	if err := os.MkdirAll(filepath.Join(e.xdg, "agent-box"), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := startConfigWarnings(t, e)
	if len(logs) != 1 || !strings.Contains(logs[0], file) {
		t.Fatalf("first start: %v", logs)
	}
	if fi, err := os.Lstat(filepath.Join(e.xdg, "agent-box", "config.json")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the relink the case is about did not happen: %v", err)
	}
}

func TestServeWarnsWhenRelinkAndDeferredMove(t *testing.T) {
	e := newRootEnv(t)
	file := filepath.Join(e.xdg, "culibox", "config.json")
	writeFile(t, file, `{"bind_addr":"127.0.0.1:8899","data_dir":"`+e.legacy+`","agents":[{"name":"a","bin":"a"}]}`)
	if err := os.MkdirAll(filepath.Join(e.xdg, "agent-box"), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := startConfigWarnings(t, e)
	if len(logs) != 1 || !strings.Contains(logs[0], file) {
		t.Fatalf("first start: %v", logs)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || !fi.IsDir() {
		t.Fatalf("the move was meant to stay deferred: %v", err)
	}
}

// A real move of the agent-box file never warns, even with the root moving.
func TestServeNoWarnForAMovedAgentBoxFileWithRootMove(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.xdg, "agent-box", "config.json"), warnCfg)
	if logs := startConfigWarnings(t, e); len(logs) != 0 {
		t.Fatalf("%v", logs)
	}
}

func TestServeStartWarningsGate(t *testing.T) {
	e := newRootEnv(t)
	writeFile(t, filepath.Join(e.xdg, "culibox", "config.json"), warnCfg)
	_, src, err := config.Resolve("", false, e.home, e.xdg, "")
	if err != nil {
		t.Fatal(err)
	}
	count := func(cmd string, cfgErr error) int {
		n := 0
		serveStartWarnings(cmd, src, cfgErr, config.StartFacts{}, func(string, ...any) { n++ })
		return n
	}
	if count("serve", nil) != 1 {
		t.Error("serve with a loaded config must warn")
	}
	if count("doctor", nil) != 0 || count("bug-report", nil) != 0 {
		t.Error("only serve logs it; doctor has its own row")
	}
	if count("serve", errors.New("x")) != 0 {
		t.Error("a config that did not load must not be warned about")
	}
}

// #283: a -config resume reads the -config file and no other config. A decoy in
// ~/.config/culibox (which that instance does not protect) must neither pick the
// analytics file the rewrite opens nor be read at all.
func TestResumeUnderExplicitConfigIgnoresDefaultConfigs(t *testing.T) {
	e := newRootEnv(t)
	pendingMove(t, e, e.legacy+"\n"+secretstore.KeyHash(e.legacy)+"\n")
	// pendingMove writes <newRoot>/config.json, and config.Resolve picks that file
	// before ~/.config/culibox, so it would hide the decoy below from a resume that
	// wrongly resolves the default config. Remove it so the decoy is what Resolve
	// would load.
	if err := os.Remove(filepath.Join(e.newRoot, "config.json")); err != nil {
		t.Fatal(err)
	}
	seed := func(db string) string {
		st, err := analytics.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		tr := e.legacy + "/boxstate/b/.claude/projects/p/a.jsonl"
		p := &analytics.Parsed{Tokens: map[analytics.TokKey]*analytics.Tok{}, Attrs: map[analytics.AttrKey]int64{}}
		if err := st.Apply("S1", "proj", tr, analytics.RootInfo{}, p, true, 10, 10, 1, nil); err != nil {
			t.Fatal(err)
		}
		return tr
	}
	own := filepath.Join(e.home, "own", "analytics.db")
	decoy := filepath.Join(e.home, "decoy", "analytics.db")
	writeFile(t, filepath.Join(e.home, "own", ".keep"), "")
	writeFile(t, filepath.Join(e.home, "decoy", ".keep"), "")
	tr := seed(own)
	seed(decoy)
	// With <newRoot>/config.json gone, this is the first file config.Resolve finds
	// for this home: a resume that reads the default config loads it.
	writeFile(t, filepath.Join(e.xdg, "culibox", "config.json"),
		`{"bind_addr":"127.0.0.1:8899","abduco_socket_dir":"/decoy/sockets","analytics":{"db_path":"`+decoy+`"}}`)
	explicit := filepath.Join(e.home, "x.json")
	writeFile(t, explicit, `{"bind_addr":"127.0.0.1:8899","analytics":{"db_path":"`+own+`"}}`)

	out, err := maybeMoveDataRoot("serve", explicit, true, false, "", e.home, e.xdg, "linux", e.logf)
	if err != nil || !out.Moved || !out.Resumed {
		t.Fatalf("%+v %v; logs %v", out, err, e.logs)
	}
	moved := strings.Replace(tr, e.legacy, e.newRoot, 1)
	has := func(db, path string) bool {
		st, err := analytics.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		_, _, ok, _, _, err := st.State(path)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !has(own, moved) {
		t.Error("the -config file's analytics db was not rewritten")
	}
	if has(decoy, moved) {
		t.Error("the decoy config in ~/.config/culibox picked the rewrite target")
	}
}

func TestServeStartWarningsNoConfig(t *testing.T) {
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	serveStartWarnings("serve", config.Source{Default: true}, nil, config.StartFacts{}, logf)
	if len(logs) != 1 || logs[0] != serveNoConfigLine {
		t.Fatalf("%q", logs)
	}
	logs = nil
	serveStartWarnings("doctor", config.Source{Default: true}, nil, config.StartFacts{}, logf)
	serveStartWarnings("serve", config.Source{Default: true}, errors.New("x"), config.StartFacts{}, logf)
	if len(logs) != 0 {
		t.Fatalf("serve only, and only when the config loaded: %q", logs)
	}
}

// On a Mac whose box VM lives in the old root, serve keeps that root for good
// (rootmove precondition (f)): the log must not promise a retry, whatever
// check stopped the move first. The darwin path is OS-neutral (GOOS is a
// parameter and VMKeepsRoot only reads <root>/vm), so Linux runs all of it.
func TestKeptRootLogSaysWhetherARetryCanHelp(t *testing.T) {
	const (
		retry = "the next serve start tries again"
		final = "for good"
	)
	lock := func(t *testing.T, e *rootEnv) {
		t.Helper()
		release, err := instancelock.Acquire(e.legacy)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}
	vm := func(t *testing.T, e *rootEnv) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(e.legacy, "vm"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name      string
		goos      string
		configSet bool
		setup     []func(*testing.T, *rootEnv)
		reason    string
		forGood   bool
	}{
		{"darwin, VM in the root", "darwin", false, []func(*testing.T, *rootEnv){vm}, "the box VM lives here", true},
		{"darwin, VM, another serve holds the lock first", "darwin", false, []func(*testing.T, *rootEnv){vm, lock}, "another serve holds it", true},
		{"darwin, VM, serve -config set", "darwin", true, []func(*testing.T, *rootEnv){vm}, "serve -config is set", true},
		{"darwin, no VM, lock held: a retry can help", "darwin", false, []func(*testing.T, *rootEnv){lock}, "another serve holds it", false},
		{"linux, a vm folder means nothing", "linux", false, []func(*testing.T, *rootEnv){vm, lock}, "another serve holds it", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRootEnv(t)
			for _, s := range tc.setup {
				s(t, e)
			}
			cfgPath := ""
			if tc.configSet {
				cfgPath = filepath.Join(e.home, "my.json")
				writeFile(t, cfgPath, `{}`)
			}
			out, err := maybeMoveDataRoot("serve", cfgPath, tc.configSet, false, "", e.home, e.xdg, tc.goos, e.logf)
			if err != nil || out.Moved || !strings.Contains(out.Reason, tc.reason) {
				t.Fatalf("%+v %v", out, err)
			}
			logs := strings.Join(e.logs, "\n")
			if !strings.Contains(logs, "data root: kept at "+e.legacy) {
				t.Fatalf("no kept line: %v", e.logs)
			}
			if tc.forGood {
				if strings.Contains(logs, retry) || !strings.Contains(logs, final) || !strings.Contains(logs, "box VM") {
					t.Errorf("a root the VM keeps must be called final, never retried: %v", e.logs)
				}
			} else if !strings.Contains(logs, retry) || strings.Contains(logs, final) {
				t.Errorf("a retry can help here, so the line says so: %v", e.logs)
			}
		})
	}
}

// A Mac installed after the rename has its VM in the NEW root. While a move
// is pending (a journal there, the old root gone) the logged root is that new
// root, and the "for good" line is only for the OLD root the VM keeps: a
// foreign journal or a held lock there still needs the user, so the log names
// that reason, not "nothing to do".
func TestKeptRootLogVMInNewRootDuringPendingMoveIsNotFinal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configSet bool
		journal   func(e *rootEnv) string
		lock      bool
		reason    string
	}{
		{"foreign journal", false, func(*rootEnv) string { return "/elsewhere\n0123456789abcdef\n" }, false, "names /elsewhere"},
		{"foreign journal, serve -config", true, func(*rootEnv) string { return "/elsewhere\n0123456789abcdef\n" }, false, "names /elsewhere"},
		{"another serve holds the new root", false, func(e *rootEnv) string { return e.legacy + "\n" + secretstore.KeyHash(e.legacy) + "\n" }, true, "another serve holds it"},
		{"another serve holds the new root, serve -config", true, func(e *rootEnv) string { return e.legacy + "\n" + secretstore.KeyHash(e.legacy) + "\n" }, true, "another serve holds it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRootEnv(t)
			if err := os.RemoveAll(e.legacy); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(e.newRoot, "vm"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(e.newRoot, rootmove.JournalName), tc.journal(e))
			if tc.lock {
				release, err := instancelock.Acquire(e.newRoot)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(release)
			}
			cfgPath := ""
			if tc.configSet {
				cfgPath = filepath.Join(e.home, "my.json")
				writeFile(t, cfgPath, `{}`)
			}
			out, err := maybeMoveDataRoot("serve", cfgPath, tc.configSet, false, "", e.home, e.xdg, "darwin", e.logf)
			if err != nil || out.Moved || !strings.Contains(out.Reason, tc.reason) {
				t.Fatalf("%+v %v", out, err)
			}
			logs := strings.Join(e.logs, "\n")
			if !strings.Contains(logs, "data root: kept at "+e.newRoot) || !strings.Contains(logs, tc.reason) {
				t.Errorf("the kept line must name the reason: %v", e.logs)
			}
			if strings.Contains(logs, "for good") || strings.Contains(logs, "Nothing to do") {
				t.Errorf("a pending move needs the user; it is not final: %v", e.logs)
			}
		})
	}
}

// Every kept line says why the root stays and what would let it move (#239):
// "the next serve start tries again" only where a retry alone can succeed (a
// lock released, a session ended); a -config flag, a data_dir, a path inside
// the old root, a link, or a new path in the way each stay until that changes,
// so the line names that condition instead.
func TestKeptRootLogSaysWhatLetsItMove(t *testing.T) {
	const retry = "the next serve start tries again"
	for _, tc := range []struct {
		name      string
		configSet bool
		setup     func(*testing.T, *rootEnv)
		reason    string
		until     string // "" = a genuine retry
	}{
		{"serve -config is set", true, func(*testing.T, *rootEnv) {}, "serve -config is set",
			"serve moves it only on a start without -config"},
		{"config.json sets data_dir", false, func(t *testing.T, e *rootEnv) {
			writeFile(t, filepath.Join(e.legacy, "config.json"), `{"data_dir":"`+filepath.Join(e.home, "elsewhere")+`"}`)
		}, "config.json sets data_dir", "serve does not move it while the config in use sets data_dir"},
		{"config.json names a path inside", false, func(t *testing.T, e *rootEnv) {
			writeFile(t, filepath.Join(e.legacy, "config.json"), `{"profiles_path":"`+filepath.Join(e.legacy, "p.json")+`"}`)
		}, "config.json names a path inside", "serve does not move it while a config file names a path inside it"},
		{"the old root is a link", false, func(t *testing.T, e *rootEnv) {
			real := filepath.Join(e.home, "real-root")
			if err := os.MkdirAll(real, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(e.legacy); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, e.legacy); err != nil {
				t.Fatal(err)
			}
		}, "not a real directory", "serve moves only a real folder"},
		{"the new path is a link to the old root", false, func(t *testing.T, e *rootEnv) {
			if err := os.Symlink(e.legacy, e.newRoot); err != nil {
				t.Fatal(err)
			}
		}, "exists and is not an empty directory", "serve moves it only when that path is absent or an empty folder"},
		{"another serve holds it", false, func(t *testing.T, e *rootEnv) {
			release, err := instancelock.Acquire(e.legacy)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(release)
		}, "another serve holds it", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRootEnv(t)
			tc.setup(t, e)
			cfgPath := ""
			if tc.configSet {
				cfgPath = filepath.Join(e.home, "my.json")
				writeFile(t, cfgPath, `{}`)
			}
			out, err := maybeMoveDataRoot("serve", cfgPath, tc.configSet, false, "", e.home, e.xdg, "linux", e.logf)
			if err != nil || out.Moved || !strings.Contains(out.Reason, tc.reason) {
				t.Fatalf("%+v %v", out, err)
			}
			logs := strings.Join(e.logs, "\n")
			if !strings.Contains(logs, "data root: kept at "+e.legacy+" (") || !strings.Contains(logs, tc.reason) {
				t.Fatalf("the kept line must name the root and the reason: %v", e.logs)
			}
			if tc.until == "" {
				if !strings.Contains(logs, retry) {
					t.Errorf("a retry can help here, so the line says so: %v", e.logs)
				}
				return
			}
			if strings.Contains(logs, retry) {
				t.Errorf("a retry alone cannot move it; the line must not promise one: %v", e.logs)
			}
			if !strings.Contains(logs, tc.until) {
				t.Errorf("the line must say what lets it move (%q): %v", tc.until, e.logs)
			}
		})
	}
}

// A journal that names another old root is not this serve's to finish: the
// line says nothing moves until that file is gone, not that a retry helps.
func TestKeptRootLogForeignJournalNeedsTheUser(t *testing.T) {
	e := newRootEnv(t)
	if err := os.RemoveAll(e.legacy); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.newRoot, rootmove.JournalName), "/elsewhere\n0123456789abcdef\n")
	out, err := maybeMoveDataRoot("serve", "", false, false, "", e.home, e.xdg, "linux", e.logf)
	if err != nil || out.Moved || !strings.Contains(out.Reason, "names /elsewhere") {
		t.Fatalf("%+v %v", out, err)
	}
	logs := strings.Join(e.logs, "\n")
	if strings.Contains(logs, "the next serve start tries again") || !strings.Contains(logs, "nothing changes until that file is removed") {
		t.Errorf("logs: %v", e.logs)
	}
}

// The service never moves the data root by itself (#239): its unit names paths
// in the root it was installed for, so a move under it would leave the unit
// pointing through the old path. The old root stays, the log says why and what
// moves it, and nothing else about the start changes. Without -service the
// move runs as before. Both OSes (the VM case is the next test).
func TestServiceNeverMovesTheRoot(t *testing.T) {
	const (
		why  = "serve runs as the service, which never moves it"
		next = "to move it: culibox service uninstall, run culibox serve once, stop it, then culibox service install again"
	)
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			e := newRootEnv(t)
			out, err := maybeMoveDataRoot("serve", "", false, true, "", e.home, e.xdg, goos, e.logf)
			if err != nil || out.Moved || out.Reason != why {
				t.Fatalf("%+v %v", out, err)
			}
			if fi, err := os.Lstat(e.legacy); err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
				t.Fatalf("the old root moved under the service: %v", err)
			}
			if _, err := os.Lstat(e.newRoot); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("new root exists: %v", err)
			}
			want := "data root: kept at " + e.legacy + " (" + why + "); " + next
			if logs := strings.Join(e.logs, "\n"); !strings.Contains(logs, want) || strings.Contains(logs, "tries again") {
				t.Fatalf("want %q in %v", want, e.logs)
			}

			// The same root without -service: today's move.
			e.logs = nil
			if out, err := maybeMoveDataRoot("serve", "", false, false, "", e.home, e.xdg, goos, e.logf); err != nil || !out.Moved {
				t.Fatalf("without -service: %+v %v", out, err)
			}
		})
	}
}

// A root the Mac's box VM keeps stays for good whoever runs serve: under the
// service that is the clearer line (nothing moves it, not even a serve by
// hand), so the VM line wins over the service line.
func TestServiceVMKeptRootLogsForGood(t *testing.T) {
	e := newRootEnv(t)
	if err := os.MkdirAll(filepath.Join(e.legacy, "vm"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := maybeMoveDataRoot("serve", "", false, true, "", e.home, e.xdg, "darwin", e.logf)
	if err != nil || out.Moved {
		t.Fatalf("%+v %v", out, err)
	}
	logs := strings.Join(e.logs, "\n")
	if !strings.Contains(logs, "data root: kept at "+e.legacy+" for good") || strings.Contains(logs, "runs as the service") {
		t.Fatalf("logs: %v", e.logs)
	}
}

// A move a serve run by hand started and a kill interrupted is finished under
// the service too: the rename already happened, and only finishing it puts the
// link back at the old path the unit may name.
func TestServiceFinishesAnInterruptedMove(t *testing.T) {
	e := newRootEnv(t)
	if err := os.Remove(e.legacy); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.newRoot, "config.json"), `{"bind_addr":"127.0.0.1:8899"}`)
	writeFile(t, filepath.Join(e.newRoot, rootmove.JournalName), e.legacy+"\n"+secretstore.KeyHash(e.legacy)+"\n")
	out, err := maybeMoveDataRoot("serve", "", false, true, "", e.home, e.xdg, "darwin", e.logf)
	if err != nil || !out.Moved || !out.Resumed {
		t.Fatalf("%+v %v; logs %v", out, err, e.logs)
	}
	if fi, err := os.Lstat(e.legacy); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("no link left: %v", err)
	}
}

// The in-app doctor (fed serve's RootNote) explains a root the service kept in
// CuliBox words, not as a move the next start will make.
func TestServiceKeptRootReadsRightInDoctor(t *testing.T) {
	e := newRootEnv(t)
	out, err := maybeMoveDataRoot("serve", "", false, true, "", e.home, e.xdg, "linux", e.logf)
	if err != nil {
		t.Fatal(err)
	}
	cfg, src, err := config.Resolve("", false, e.home, e.xdg, "")
	if err != nil {
		t.Fatal(err)
	}
	var row string
	for _, r := range doctor.Checks(doctor.Input{Config: cfg, Source: src, Home: e.home, XDGConfig: e.xdg, RootNote: out.Reason}) {
		if r.Check == "data dir" {
			row = r.Detail
		}
	}
	if !strings.Contains(row, "(kept in place: serve runs as the service, which never moves it)") || strings.Contains(row, "moves it to") {
		t.Fatalf("data dir row: %q", row)
	}
}
