package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// cmdEntries are the instance's tokens in these tests.
func cmdEntries() []config.StaticToken {
	return []config.StaticToken{
		{Name: "telegram", Value: config.KeyRef{Type: "env", Var: "CMD_TEST_TG"}, Env: []string{"TELEGRAM_TOKEN"}},
		{Name: "openai", Value: config.KeyRef{Type: "env", Var: "CMD_TEST_OA"}, Env: []string{"OPENAI_API_KEY"}},
	}
}

// cmdRoot is a real folder with its links resolved (macOS keeps temp folders
// behind one), and dirs made in it.
func cmdRoot(t *testing.T, dirs ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func cmdLink(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

func cmdLauncher(defaultRuntime string, agents ...config.AgentConfig) *AgentLauncher {
	l := New(agents, fakeResolver{}, nil)
	l.SetDefaultRuntime(defaultRuntime)
	l.SetStaticTokens(cmdEntries())
	return l
}

const (
	noFolderHolds = "no project's folder holds "
	cannotOpen    = "CuliBox cannot open "
	nameOne       = "; name a Host project with -project NAME"
	notSavedHost  = " is not saved as Host, so a command gets no tokens from it; set it to Host, then tick its tokens"
	opensOnBox    = " opens on Box, so its tokens are for its boxes. Set it to Host, or name a Host project with -project."
)

func TestCommandProject(t *testing.T) {
	root := cmdRoot(t, "app/sub/deep", "app2", "app/inner/x", "real/sub", "copy/x", "repo/x", "both", "twin/x", "none")
	at := func(p string) string { return filepath.Join(root, p) }
	cmdLink(t, at("app/sub"), at("into-app"))
	cmdLink(t, at("real"), at("saved-link"))

	host := func(name, dir string) config.AgentConfig {
		return config.AgentConfig{Name: name, Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: dir, Tokens: []string{"telegram", "openai"}}
	}
	boxed := func(name, dir string) config.AgentConfig {
		a := host(name, dir)
		a.Runtime = config.RuntimeBox
		return a
	}
	copyOf := boxed("copied", at("copy"))
	copyOf.CloneOf = at("repo")

	for _, tc := range []struct {
		what       string
		def        string // the instance's default tier
		agents     []config.AgentConfig
		name, cwd  string
		want, fail string // the project, and the error's whole text
		noTokens   bool
	}{
		{what: "the folder itself", agents: []config.AgentConfig{host("app", at("app"))}, cwd: at("app"), want: "app"},
		{what: "a subfolder", agents: []config.AgentConfig{host("app", at("app"))}, cwd: at("app/sub/deep"), want: "app"},
		{what: "a folder whose name only begins like the project's", agents: []config.AgentConfig{host("app", at("app"))},
			cwd: at("app2"), fail: noFolderHolds + at("app2") + nameOne},
		{what: "a folder reached through a link", agents: []config.AgentConfig{host("app", at("app"))}, cwd: at("into-app/deep"), want: "app"},
		{what: "a link that lies in one project and leads into another", agents: []config.AgentConfig{host("top", root), boxed("app", at("app"))},
			cwd: at("into-app"), want: "app", fail: "app" + opensOnBox},
		{what: "a project saved by a link", agents: []config.AgentConfig{host("linked", at("saved-link"))}, cwd: at("real/sub"), want: "linked"},
		{what: "a private copy by its copy", agents: []config.AgentConfig{copyOf}, cwd: at("copy/x"), want: "copied", fail: "copied" + opensOnBox},
		{what: "a private copy by the repo it copies", agents: []config.AgentConfig{copyOf}, cwd: at("repo/x"), want: "copied", fail: "copied" + opensOnBox},
		{what: "a Host project on the repo of a private copy", agents: []config.AgentConfig{copyOf, host("onrepo", at("repo"))}, cwd: at("repo/x"), want: "onrepo"},
		{what: "Host above Box: the deepest decides", agents: []config.AgentConfig{host("app", at("app")), boxed("inner", at("app/inner"))},
			cwd: at("app/inner/x"), want: "inner", fail: "inner" + opensOnBox},
		{what: "Box above Host", agents: []config.AgentConfig{boxed("app", at("app")), host("inner", at("app/inner"))}, cwd: at("app/inner/x"), want: "inner"},
		{what: "a Box folder saved with a space around it", agents: []config.AgentConfig{host("top", root), boxed("app", at("app")+" ")},
			cwd: at("app/sub"), want: "app", fail: "app" + opensOnBox},
		{what: "Host and Box on one folder", agents: []config.AgentConfig{boxed("a-box", at("both")), host("z-host", at("both"))}, cwd: at("both"), want: "z-host"},
		{what: "Box and Host on one folder, one of them by a link", agents: []config.AgentConfig{boxed("a-box", at("real")), host("z-host", at("saved-link"))},
			cwd: at("real"), want: "z-host"},
		{what: "two Host projects on one folder", agents: []config.AgentConfig{host("b", at("twin")), host("a", at("twin")), boxed("c", at("twin"))},
			cwd: at("twin/x"), fail: "a and b both open on Host in " + at("twin") + "; name one with -project"},
		{what: "two Host projects above a deeper one", agents: []config.AgentConfig{host("a", root), host("b", root), host("app", at("app"))}, cwd: at("app"), want: "app"},
		{what: "no project there", agents: []config.AgentConfig{host("app", at("app"))}, cwd: at("none"), fail: noFolderHolds + at("none") + nameOne},
		{what: "a folder that is gone", agents: []config.AgentConfig{host("top", root)}, cwd: at("gone"), fail: cannotOpen + at("gone") + nameOne},
		{what: "a relative folder", agents: []config.AgentConfig{host("top", "/")}, cwd: "app", fail: cannotOpen + "app" + nameOne},
		{what: "a project on the root folder", agents: []config.AgentConfig{host("top", "/")}, cwd: at("none"), want: "top"},
		{what: "projects with no folder, a folder that is gone, a relative one", agents: []config.AgentConfig{host("nowhere", ""), host("lost", at("lost")), host("rel", ".")},
			cwd: at("none"), fail: noFolderHolds + at("none") + nameOne},

		{what: "by name", agents: []config.AgentConfig{host("app", at("app")), boxed("inner", at("app/inner"))}, name: "app", cwd: at("app/inner"), want: "app"},
		{what: "by name, a project with no folder", agents: []config.AgentConfig{host("nowhere", "")}, name: "nowhere", want: "nowhere"},
		{what: "by name, a Box project", agents: []config.AgentConfig{host("app", at("app")), boxed("inner", at("app/inner"))}, name: "inner", cwd: at("app"),
			want: "inner", fail: "inner" + opensOnBox},
		{what: "by a name nobody has", agents: []config.AgentConfig{host("app", at("app"))}, name: "App", cwd: at("app"), fail: `no project named "App"`},

		{what: "no tier, the instance opens on Box", agents: []config.AgentConfig{{Name: "plain", Bin: "claude", DefaultCwd: at("app")}}, cwd: at("app"),
			want: "plain", fail: "plain" + opensOnBox},
		{what: "no tier, the instance opens on Host", def: config.RuntimeHost, agents: []config.AgentConfig{{Name: "plain", Bin: "claude", DefaultCwd: at("app")}},
			cwd: at("app"), want: "plain", fail: "plain" + notSavedHost},
		{what: "a Host project with no tokens", agents: []config.AgentConfig{{Name: "bare", Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: at("app")}},
			cwd: at("app"), want: "bare", noTokens: true},
		// Only a file edited by hand holds these two: nobody said yes to their
		// tokens on Host.
		{what: "no tier but tokens, the instance opens on Host", def: config.RuntimeHost,
			agents: []config.AgentConfig{{Name: "plain", Bin: "claude", DefaultCwd: at("app"), Tokens: []string{"openai"}}}, cwd: at("app"), want: "plain", fail: "plain" + notSavedHost},
		{what: "never on Host, saved on Host", agents: []config.AgentConfig{{Name: "locked", Bin: "claude", Runtime: config.RuntimeHost, BoxOnly: true,
			DefaultCwd: at("app"), Tokens: []string{"openai"}}}, cwd: at("app"), want: "locked", fail: "locked" + opensOnBox},
		{what: "never on Host and no tier, beside a Host project", def: config.RuntimeHost, agents: []config.AgentConfig{
			{Name: "a-locked", Bin: "claude", BoxOnly: true, DefaultCwd: at("both")}, host("z-host", at("both"))}, cwd: at("both"), want: "z-host"},
		{what: "a private copy with no tier, the instance opens on Host", def: config.RuntimeHost, agents: []config.AgentConfig{
			{Name: "a-copied", Bin: "claude", DefaultCwd: at("copy"), CloneOf: at("repo")}, host("z-host", at("repo"))}, cwd: at("repo/x"), want: "z-host"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			project, tokens, err := cmdLauncher(tc.def, tc.agents...).CommandProject(tc.name, tc.cwd)
			if project != tc.want {
				t.Errorf("project %q, want %q", project, tc.want)
			}
			if tc.fail != "" {
				if err == nil || err.Error() != tc.fail || tokens != nil {
					t.Fatalf("got %d tokens and %v, want none and\n%s", len(tokens), err, tc.fail)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.noTokens {
				if len(tokens) != 0 {
					t.Fatalf("%d tokens, want none", len(tokens))
				}
				return
			}
			if len(tokens) != 2 || tokens[0].Name != "openai" || tokens[1].Name != "telegram" {
				t.Fatalf("tokens %+v, want openai and telegram", tokens)
			}
		})
	}
}

// profiles.json of a newer CuliBox: no project here can be trusted to be what the
// user saved, so none is given to a command either, by name or by folder.
func TestCommandProjectRefusedWhileProfilesAreNewer(t *testing.T) {
	root := cmdRoot(t)
	l := cmdLauncher("", config.AgentConfig{Name: "app", Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: root, Tokens: []string{"openai"}})
	newer := errors.New("profiles.json is from a newer CuliBox")
	l.SetProfilesGate(func() error { return newer })
	for _, name := range []string{"", "app"} {
		project, tokens, err := l.CommandProject(name, root)
		if !errors.Is(err, newer) || project != "" || tokens != nil {
			t.Fatalf("name %q: %q, %d tokens, %v; want the gate's refusal", name, project, len(tokens), err)
		}
	}
}

// A ticked name that no token has is a refusal, as it is for a session: never
// the rest of the list as if it were all.
func TestCommandProjectWithATokenNobodyDefines(t *testing.T) {
	const want = `app uses the token "gone", which CuliBox does not find in Credentials; open Credentials to see why before you add it again or remove it from the project's Access`
	root := cmdRoot(t)
	app := config.AgentConfig{Name: "app", Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: root, Tokens: []string{"openai"}}
	ticked, forGitHub := app, app
	ticked.Tokens = []string{"openai", "gone"}
	forGitHub.GitHub = &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "acme", Token: "gone"}}}
	for what, cfg := range map[string]config.AgentConfig{"ticked": ticked, "for a GitHub owner": forGitHub} {
		l := cmdLauncher("", cfg)
		project, tokens, err := l.CommandProject("", root)
		if err == nil || err.Error() != want || project != "app" || tokens != nil {
			t.Errorf("%s: %q, %d tokens, %v", what, project, len(tokens), err)
		}
		// A session keeps its own words.
		if _, _, err := l.TokensFor("app"); err == nil || err.Error() != `profile "app" names token entry "gone", which is not defined in static_tokens` {
			t.Errorf("%s: a session is told %v", what, err)
		}
	}
}

// Two spellings of one folder are one folder, whatever makes them so. A link in
// the path stands in for what only a Mac has (a name in another case, or in
// another Unicode form): the paths differ and the folder is the same.
func TestCommandProjectSameFolderByIdentity(t *testing.T) {
	root := cmdRoot(t, "a/app/x", "a/other")
	cmdLink(t, filepath.Join(root, "a"), filepath.Join(root, "b"))
	app, ok := readFolder(filepath.Join(root, "a/app"))
	if !ok {
		t.Fatal("not read")
	}
	for cwd, want := range map[string]bool{"b/app": true, "b/app/x": true, "a/app/x": true, "a/other": false, "b/other": false, "b/gone": false, "a": false} {
		if got := app.holds(filepath.Join(root, cwd)); got != want {
			t.Errorf("a/app holds %s = %v, want %v", cwd, got, want)
		}
	}
}

// A project on a disk that does not answer (a dead network mount) holds nothing
// up for the others, and its folder counts as written: a Box project that is slow
// to read must not hand its command to the Host project above it.
func TestCommandProjectWithADiskThatDoesNotAnswer(t *testing.T) {
	root := cmdRoot(t, "app/inner/x", "dead")
	at := func(p string) string { return filepath.Join(root, p) }
	release := make(chan struct{})
	var stuck []string
	before := box.ToolReads
	box.ToolReads = &box.FolderReads{Answer: 500 * time.Millisecond, Check: 500 * time.Millisecond, Look: func(p string) error {
		if slices.Contains(stuck, p) {
			<-release
		}
		return nil
	}}
	t.Cleanup(func() { close(release); box.ToolReads = before })
	agent := func(name, dir, tier string) config.AgentConfig {
		return config.AgentConfig{Name: name, Bin: "claude", Runtime: tier, DefaultCwd: dir, Tokens: []string{"openai"}}
	}
	l := cmdLauncher("", agent("app", at("app"), config.RuntimeHost), agent("inner", at("app/inner"), config.RuntimeBox), agent("away", at("dead"), config.RuntimeBox))

	stuck = []string{at("dead"), at("app/inner")}
	if project, tokens, err := l.CommandProject("", at("app")); err != nil || project != "app" || len(tokens) != 1 {
		t.Errorf("beside dead disks: %q, %d tokens, %v", project, len(tokens), err)
	}
	if project, tokens, err := l.CommandProject("", at("app/inner/x")); project != "inner" || tokens != nil || err == nil || err.Error() != "inner"+opensOnBox {
		t.Errorf("in a Box project that gives no answer: %q, %d tokens, %v", project, len(tokens), err)
	}
	if project, _, err := l.CommandProject("", at("dead")); project != "" || err == nil || err.Error() != at("dead")+" did not answer in time, so CuliBox cannot tell whose folder it is"+nameOne {
		t.Errorf("from a folder that gives no answer: %q, %v", project, err)
	}
}

// The projects' folders are looked at together: dead disks cost one time limit,
// not one each, or the reply comes after the server has given up writing it. A
// look here ends only once all of them have begun, so one that waits for the one
// before it gets no answer, and a project saved by a link is then not found. Each
// folder is looked at once, however many projects have it.
func TestCommandProjectLooksAtAllFoldersTogether(t *testing.T) {
	root := cmdRoot(t, "app/x", "b", "c", "copy", "repo")
	at := func(p string) string { return filepath.Join(root, p) }
	cmdLink(t, at("app"), at("a-link"))
	dirs := []string{at("a-link"), at("b"), at("c"), at("copy"), at("repo")}

	var mu sync.Mutex
	looks := map[string]int{}
	all := make(chan struct{}) // closed once each of dirs is being looked at
	before := box.ToolReads
	box.ToolReads = &box.FolderReads{Answer: 2 * time.Second, Check: 2 * time.Second, Look: func(p string) error {
		if !slices.Contains(dirs, p) {
			return nil // the command's own folder
		}
		mu.Lock()
		looks[p]++
		if looks[p] == 1 && len(looks) == len(dirs) {
			close(all)
		}
		mu.Unlock()
		<-all
		return nil
	}}
	t.Cleanup(func() { box.ToolReads = before })

	agents := []config.AgentConfig{
		{Name: "a", Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: at("a-link"), Tokens: []string{"openai"}},
		{Name: "copied", Bin: "claude", DefaultCwd: at("copy"), CloneOf: at("repo")},
	}
	for _, name := range []string{"b1", "b2", "b3", "b4", "b5", "b6"} {
		agents = append(agents, config.AgentConfig{Name: name, Bin: "claude", DefaultCwd: at("b")})
	}
	agents = append(agents, config.AgentConfig{Name: "c", Bin: "claude", DefaultCwd: at("c")})
	project, tokens, err := cmdLauncher("", agents...).CommandProject("", at("app/x"))
	if err != nil || project != "a" || len(tokens) != 1 {
		t.Errorf("%q, %d tokens, %v", project, len(tokens), err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, d := range dirs {
		if looks[d] != 1 {
			t.Errorf("%s was looked at %d times, want once", d, looks[d])
		}
	}
}
