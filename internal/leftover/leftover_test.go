package leftover

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fake is the value every test file sets. Nothing Find returns may hold it.
const fake = "sk-FAKE-leftover-value"

type rig struct {
	t             *testing.T
	home, project string
	env           map[string]string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	g := &rig{t: t, home: filepath.Join(root, "home"), project: filepath.Join(root, "project"), env: map[string]string{}}
	for _, d := range []string{g.home, g.project} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// write puts content at path: absolute, or relative to home.
func (g *rig) write(path, content string) string {
	g.t.Helper()
	if !filepath.IsAbs(path) {
		path = filepath.Join(g.home, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		g.t.Fatal(err)
	}
	return path
}

func (g *rig) inProject(name string) string { return filepath.Join(g.project, name) }

// find runs Find and fails the test if the value got out or a list is null.
func (g *rig) find(names ...string) Result {
	g.t.Helper()
	res := Find(names, Options{Home: g.home, Project: g.project, Getenv: func(k string) string { return g.env[k] }})
	raw, err := json.Marshal(res)
	if err != nil {
		g.t.Fatal(err)
	}
	if strings.Contains(string(raw), "FAKE") {
		g.t.Fatalf("the value is in the result: %s", raw)
	}
	if strings.Contains(string(raw), "null") {
		g.t.Fatalf("a list is null: %s", raw)
	}
	return res
}

// at is the findings as "NAME file:line".
func at(res Result) []string {
	out := []string{}
	for _, f := range res.Found {
		out = append(out, fmt.Sprintf("%s %s:%d", f.Name, f.File, f.Line))
	}
	return out
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestFindLineForms(t *testing.T) {
	const (
		sh   = ".zshrc"
		fish = ".config/fish/config.fish"
		uvar = ".config/fish/fish_variables"
		envd = ".config/environment.d/50-keys.conf"
	)
	v := fake
	for _, c := range []struct {
		name, file, line string
		found            bool
	}{
		{"assignment", sh, "API_KEY=" + v, true},
		{"indented", sh, "\t  API_KEY=" + v, true},
		{"export", sh, "export API_KEY=" + v, true},
		{"double quoted", sh, `export API_KEY="` + v + `"`, true},
		{"single quoted", sh, `export API_KEY='` + v + `'`, true},
		{"declare -x", sh, "declare -x API_KEY=" + v, true},
		{"typeset -x", sh, "typeset -x API_KEY=" + v, true},
		{"typeset -gx", sh, "typeset -gx API_KEY=" + v, true},
		{"second on an export line", sh, "export A=1 API_KEY=" + v, true},
		{"second bare assignment", sh, "A=1 API_KEY=" + v, true},
		{"after a semicolon", sh, "true; API_KEY=" + v, true},
		{"after &&", sh, "true && export API_KEY=" + v, true},
		{"after ||", sh, "false || export API_KEY=" + v, true},
		{"after then", sh, "if true; then export API_KEY=" + v + "; fi", true},
		{"after do", sh, "for x in a; do API_KEY=" + v + "; done", true},
		{"then on its own line", sh, "then API_KEY=" + v, true},
		{"after else", sh, "if false; then :; else export API_KEY=" + v + "; fi", true},
		{"else on its own line", sh, "else API_KEY=" + v, true},
		{"else as an argument", sh, "echo else API_KEY=" + v, false},
		{"spaces round = in a sh file", sh, "API_KEY = " + v, false},
		{"trailing comment", sh, "API_KEY=" + v + " # the old one", true},
		{"hash inside a word", sh, "A=x#y; API_KEY=" + v, true},
		{"quoted hash before", sh, `A="#"; API_KEY=` + v, true},
		{"crlf", sh, "API_KEY=" + v + "\r", true},
		{"byte order mark", sh, "\ufeffAPI_KEY=" + v, true},
		{"from a command", sh, `export API_KEY="$(pass show ` + v + `)"`, true},
		{"from another variable", sh, "API_KEY=$OTHER_" + v, true},
		{"self plus text", sh, "API_KEY=${API_KEY}" + v, true},
		{"a quote that stays open", sh, `API_KEY="`, true},

		{"comment", sh, "# export API_KEY=" + v, false},
		{"comment after code", sh, "true # API_KEY=" + v, false},
		{"comment after a semicolon", sh, "true;# API_KEY=" + v, false},
		{"only a comment as value", sh, "API_KEY= # " + v, false},
		{"empty", sh, "export API_KEY=", false},
		{"empty double quotes", sh, `API_KEY=""`, false},
		{"empty single quotes", sh, `API_KEY=''`, false},
		{"itself", sh, "export API_KEY=$API_KEY", false},
		{"itself braced", sh, "export API_KEY=${API_KEY}", false},
		{"itself quoted", sh, `export API_KEY="$API_KEY"`, false},
		{"itself braced and quoted", sh, `export API_KEY="${API_KEY}"`, false},
		{"itself or empty", sh, "export API_KEY=${API_KEY:-}", false},
		{"itself or empty, no colon", sh, "export API_KEY=${API_KEY-}", false},
		{"itself or empty, quoted", sh, `export API_KEY="${API_KEY:-}"`, false},
		{"itself or a default", sh, "export API_KEY=${API_KEY:-" + v + "}", true},
		{"export without a value", sh, "export API_KEY", false},
		{"a longer name", sh, "export MY_API_KEY=" + v, false},
		{"a shorter name", sh, "export API_KEY_2=" + v, false},
		{"argument of a command", sh, "echo API_KEY=" + v, false},
		{"inside a string", sh, `echo "; API_KEY=` + v + `"`, false},
		{"then as an argument", sh, "echo then API_KEY=" + v, false},
		{"declare without -x", sh, "declare API_KEY=" + v, false},
		{"fish syntax in a sh file", sh, "set -x API_KEY " + v, false},

		{"fish set", fish, "set API_KEY " + v, true},
		{"fish set -gx", fish, "set -gx API_KEY " + v, true},
		{"fish set long flags", fish, "set --global --export API_KEY '" + v + "'", true},
		{"fish set after a semicolon", fish, "true; set -x API_KEY " + v, true},
		{"fish export", fish, "export API_KEY=" + v, true},
		{"fish set -e", fish, "set -e API_KEY " + v, false},
		{"fish set -Ue", fish, "set -Ue API_KEY " + v, false},
		{"fish set --erase", fish, "set --erase API_KEY " + v, false},
		{"fish set without a value", fish, "set -x API_KEY", false},
		{"fish set empty", fish, `set -x API_KEY ""`, false},
		{"fish set itself", fish, "set -x API_KEY $API_KEY", false},
		{"fish set another name", fish, "set -x OTHER API_KEY " + v, false},
		{"fish comment", fish, "# set -x API_KEY " + v, false},

		{"universal variable", uvar, "SETUVAR API_KEY:" + v, true},
		{"universal exported variable", uvar, "SETUVAR --export --path API_KEY:" + v, true},
		{"universal empty string", uvar, "SETUVAR --export API_KEY:", false},
		{"universal empty list", uvar, `SETUVAR --export API_KEY:\x1d`, false},
		{"universal other name", uvar, "SETUVAR --export OTHER:" + v, false},

		{"environment.d", envd, "API_KEY=" + v, true},
		{"environment.d hash comment", envd, "# API_KEY=" + v, false},
		{"environment.d semicolon comment", envd, "; API_KEY=" + v, false},
		{"environment.d empty", envd, "API_KEY=", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRig(t)
			path := g.write(c.file, "true\n"+c.line+"\n")
			// The byte order mark is only one at the start of a file.
			want := []string{fmt.Sprintf("API_KEY ~/%s:2", c.file)}
			if strings.HasPrefix(c.line, "\ufeff") {
				g.write(c.file, c.line+"\n")
				want = []string{fmt.Sprintf("API_KEY ~/%s:1", c.file)}
			}
			res := g.find("API_KEY")
			if !c.found {
				same(t, "found", at(res), nil)
				return
			}
			same(t, "found", at(res), want)
			if len(res.Found) == 1 && res.Found[0].Path != path {
				t.Errorf("path = %q, want %q", res.Found[0].Path, path)
			}
			same(t, "unread", res.Unread, nil)
		})
	}
}

// What reads a .env takes spaces round "="; a shell does not.
func TestFindTakesSpacesRoundTheSignInDotenvFiles(t *testing.T) {
	v := fake
	for _, c := range []struct {
		line  string
		found bool
	}{
		{"API_KEY = " + v, true},
		{"API_KEY =" + v, true},
		{"API_KEY= " + v, true},
		{"\tAPI_KEY\t=\t'" + v + "'", true},
		{"export API_KEY = " + v, true},
		{`API_KEY = "` + v + `" # old`, true},
		{"API_KEY = ", false},
		{`API_KEY = ""`, false},
		{"API_KEY = # " + v, false},
		{"API_KEY= # " + v, false},
		{"API_KEY = $API_KEY", false},
		{"# API_KEY = " + v, false},
		{"OTHER = API_KEY=" + v, false},
		{"echo API_KEY = " + v, false},
	} {
		for _, name := range []string{".env", ".env.local"} {
			g := newRig(t)
			p := g.write(g.inProject(name), c.line+"\n")
			var want []string
			if c.found {
				want = []string{"API_KEY " + p + ":1"}
			}
			same(t, name+": "+c.line, at(g.find("API_KEY")), want)
		}
	}
}

// A .env line is one assignment: what reads it does not split it into commands.
func TestFindReadsADotenvLineAsOneAssignment(t *testing.T) {
	v := fake
	for _, c := range []struct {
		line  string
		found bool
	}{
		{"OTHER=a;API_KEY=" + v, false},
		{"OTHER=a && API_KEY=" + v, false},
		{"OTHER=a || API_KEY=" + v, false},
		{"OTHER=a; export API_KEY=" + v, false},
		{"OTHER=a API_KEY=" + v, false},
		{"then API_KEY=" + v, false},
		{"export A=1; API_KEY=" + v, false},
		{"API_KEY=a;" + v, true},
		{"API_KEY=;" + v, true},
		{"API_KEY = &" + v, true},
		{"API_KEY=$API_KEY;" + v, true},
		{"export A=1 API_KEY=" + v, true},
		{"export API_KEY=" + v + " B=2", true},
		{"API_KEY=${API_KEY:-}", false},
	} {
		g := newRig(t)
		p := g.write(g.inProject(".env"), c.line+"\n")
		var want []string
		if c.found {
			want = []string{"API_KEY " + p + ":1"}
		}
		same(t, c.line, at(g.find("API_KEY")), want)
	}
}

func TestFindFollowsALoadInADotenvFile(t *testing.T) {
	g := newRig(t)
	p := g.write(g.inProject("more"), "true; API_KEY="+fake+"\n")
	g.write(g.inProject(".env"), ". ./more\n")
	same(t, "found", at(g.find("API_KEY")), []string{"API_KEY " + p + ":1"})
}

func TestFindTakesSpacesRoundTheSignNowhereElse(t *testing.T) {
	g := newRig(t)
	line := "API_KEY = " + fake + "\n"
	for _, rel := range []string{".profile", ".zshrc", ".env", ".config/environment.d/k.conf", "loaded"} {
		g.write(rel, line) // .env in home is not the project's
	}
	g.write(g.inProject(".envrc"), line)
	g.write(g.inProject("more"), line)
	g.write(g.inProject(".env"), ". ./more\n. ~/loaded\n. ~/.env\n")
	same(t, "found", at(g.find("API_KEY")), nil)
}

func TestFindTheNamedFilesInOrder(t *testing.T) {
	g := newRig(t)
	zdot := filepath.Join(g.home, "zdot")
	g.env["ZDOTDIR"] = zdot
	rels := []string{".profile", ".bash_profile", ".bash_login", ".bashrc", ".zshenv", ".zprofile", ".zshrc", ".zlogin",
		"zdot/.zshenv", "zdot/.zprofile", "zdot/.zshrc", "zdot/.zlogin",
		".config/fish/config.fish", ".config/fish/conf.d/a.fish", ".config/fish/conf.d/b.fish", ".config/fish/fish_variables",
		".config/environment.d/10.conf", ".config/environment.d/20.conf"}
	var want []string
	for _, rel := range rels {
		line := "API_KEY=" + fake
		if strings.HasSuffix(rel, "fish_variables") {
			line = "SETUVAR API_KEY:" + fake
		}
		g.write(rel, line+"\n")
		want = append(want, "API_KEY ~/"+rel+":1")
	}
	for _, name := range []string{".env", ".env.local", ".envrc"} {
		p := g.write(g.inProject(name), "API_KEY="+fake+"\n")
		want = append(want, "API_KEY "+p+":1")
	}
	// Not startup files, so not looked at.
	for _, rel := range []string{".zsh_history", ".config/fish/conf.d/c.txt", ".config/environment.d/d.bak",
		".config/fish/conf.d/.hidden.fish", "zdot/.bashrc"} {
		g.write(rel, "API_KEY="+fake+"\n")
	}
	g.write(g.inProject(".env.example"), "API_KEY="+fake+"\n")
	res := g.find("API_KEY")
	same(t, "found", at(res), want)
	same(t, "unread", res.Unread, nil)
	if res.Capped {
		t.Error("capped")
	}
}

func TestFindZshFilesOnceWhenZDOTDIRIsHome(t *testing.T) {
	g := newRig(t)
	g.env["ZDOTDIR"] = g.home
	g.write(".zshrc", "API_KEY="+fake+"\n")
	same(t, "found", at(g.find("API_KEY")), []string{"API_KEY ~/.zshrc:1"})
}

func TestFindSeveralNamesAndLines(t *testing.T) {
	g := newRig(t)
	g.write(".zshrc", "B_KEY="+fake+"\n\nexport A_KEY="+fake+" B_KEY="+fake+" B_KEY="+fake+"\n")
	same(t, "found", at(g.find("A_KEY", "B_KEY")),
		[]string{"B_KEY ~/.zshrc:1", "A_KEY ~/.zshrc:3", "B_KEY ~/.zshrc:3"})
}

func TestFindFollowsPlainLoads(t *testing.T) {
	for _, c := range []struct {
		name, line string
		followed   bool
	}{
		{"source", "source ~/keys", true},
		{"dot", ". ~/keys", true},
		{"HOME", ". $HOME/keys", true},
		{"braced HOME", ". ${HOME}/keys", true},
		{"double quoted", `. "$HOME/keys"`, true},
		{"single quoted", `source '~/keys'`, true},
		{"half quoted", `source "$HOME"/keys`, true},
		{"relative to home", ". keys", true},
		{"dot relative", ". ./keys", true},
		{"after &&", "[ -f ~/keys ] && . ~/keys", true},
		{"after ||", "false || . ~/keys", true},
		{"after a semicolon", "true; . ~/keys", true},
		{"after then", "if [ -f ~/keys ]; then . ~/keys; fi", true},
		{"after else", "if false; then :; else . ~/keys; fi", true},
		{"after do", "for x in a; do . ~/keys; done", true},
		{"with a redirect", ". ~/keys 2>/dev/null", true},
		{"comment", "# . ~/keys", false},
		{"argument", "echo . ~/keys", false},
		{"inside a string", `echo "; . ~/keys"`, false},
		{"another variable", ". $KEYS_DIR/keys", false},
		{"a variable that starts like HOME", ". $HOMEX/keys", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRig(t)
			g.write("keys", "API_KEY="+fake+"\n")
			g.write(".bashrc", c.line+"\n")
			var want []string
			if c.followed {
				want = []string{"API_KEY ~/keys:1"}
			}
			res := g.find("API_KEY")
			same(t, "found", at(res), want)
			same(t, "unread", res.Unread, nil)
		})
	}
}

func TestFindFollowsAnAbsolutePathWithASpace(t *testing.T) {
	g := newRig(t)
	outside := g.write(filepath.Join(t.TempDir(), "my keys"), "API_KEY="+fake+"\n")
	g.write(".bashrc", `. "`+outside+`"`+"\n")
	same(t, "found", at(g.find("API_KEY")), []string{"API_KEY " + outside + ":1"})
}

func TestFindLoadsFromAProjectFileRelativeToTheProject(t *testing.T) {
	g := newRig(t)
	p := g.write(g.inProject("secrets.sh"), "API_KEY="+fake+"\n")
	g.write(g.inProject(".envrc"), "source secrets.sh\n")
	same(t, "found", at(g.find("API_KEY")), []string{"API_KEY " + p + ":1"})
}

func TestFindReadsALoadedFishFileAsFish(t *testing.T) {
	g := newRig(t)
	g.write("keys", "set -x API_KEY "+fake+"\n")
	g.write(".config/fish/config.fish", "source ~/keys\n")
	same(t, "found", at(g.find("API_KEY")), []string{"API_KEY ~/keys:1"})
}

func TestFindFollowsTwoLevels(t *testing.T) {
	g := newRig(t)
	g.write(".bashrc", ". ~/one\n")
	g.write("one", ". ~/two\nAPI_KEY="+fake+"\n")
	g.write("two", ". ~/three\nAPI_KEY="+fake+"\n")
	g.write("three", "API_KEY="+fake+"\n")
	same(t, "found", at(g.find("API_KEY")), []string{"API_KEY ~/one:2", "API_KEY ~/two:2"})
}

// A file that is a startup file of its own is one level up from where another one loads it.
func TestFindCountsLevelsFromTheNearestStartupFile(t *testing.T) {
	g := newRig(t)
	g.write(".profile", ". ~/.bashrc\n")
	g.write(".bashrc", ". ~/one\n")
	g.write("one", ". ~/two\n")
	g.write("two", "API_KEY="+fake+"\n")
	same(t, "found", at(g.find("API_KEY")), []string{"API_KEY ~/two:1"})
}

func TestFindReadsEachFileOnce(t *testing.T) {
	g := newRig(t)
	g.write(".bashrc", "API_KEY="+fake+"\n. ~/loop\n. ~/.bashrc\n")
	g.write("loop", ". ~/.bashrc\n. ~/loop\n")
	if err := os.Symlink(filepath.Join(g.home, ".bashrc"), filepath.Join(g.home, ".zshrc")); err != nil {
		t.Fatal(err)
	}
	res := g.find("API_KEY")
	same(t, "found", at(res), []string{"API_KEY ~/.bashrc:1"})
	same(t, "unread", res.Unread, nil)
}

// Review Focus 5: what is not a plain file of a sane size is named, at once.
func TestFindNamesWhatItCannotRead(t *testing.T) {
	for name, put := range map[string]func(path string) error{
		"a pipe":      func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"a directory": func(p string) error { return os.Mkdir(p, 0o700) },
		"a device":    func(p string) error { return os.Symlink("/dev/zero", p) },
		"2 GiB": func(p string) error {
			if err := os.WriteFile(p, []byte("API_KEY="+fake+"\n"), 0o600); err != nil {
				return err
			}
			return os.Truncate(p, 2<<30)
		},
		"one byte over 1 MiB": func(p string) error {
			return os.WriteFile(p, []byte("API_KEY="+fake+"\n#"+strings.Repeat("x", 1<<20-len("API_KEY="+fake+"\n#")+1)), 0o600)
		},
		"a link to itself": func(p string) error { return os.Symlink(p, p) },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			path := g.inProject(".env")
			if err := put(path); err != nil {
				t.Fatal(err)
			}
			g.write(g.inProject(".envrc"), "source .env\nAPI_KEY="+fake+"\n")
			done := findAside(g)
			select {
			case res := <-done:
				same(t, "unread", res.Unread, []string{path})
				same(t, "found", at(res), []string{"API_KEY " + g.inProject(".envrc") + ":2"})
			case <-time.After(time.Second):
				t.Fatal("no answer within 1 s")
			}
		})
	}
}

// findAside runs Find beside the test, which waits for it with a deadline.
func findAside(g *rig) <-chan Result {
	done := make(chan Result, 1)
	go func() {
		done <- Find([]string{"API_KEY"}, Options{Home: g.home, Project: g.project})
	}()
	return done
}

func TestFindReadsAFileOfOneMiB(t *testing.T) {
	g := newRig(t)
	head := "API_KEY=" + fake + "\n#"
	g.write(".zshrc", head+strings.Repeat("x", 1<<20-len(head)))
	res := g.find("API_KEY")
	same(t, "found", at(res), []string{"API_KEY ~/.zshrc:1"})
	same(t, "unread", res.Unread, nil)
}

func TestFindNamesAFileAndAFolderItMayNotOpen(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens everything")
	}
	g := newRig(t)
	rc := g.write(".zshrc", "API_KEY="+fake+"\n")
	g.write(".config/fish/conf.d/a.fish", "set -x API_KEY "+fake+"\n")
	dir := filepath.Join(g.home, ".config/fish/conf.d")
	for _, p := range []string{rc, dir} {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	res := g.find("API_KEY")
	same(t, "found", at(res), nil)
	same(t, "unread", res.Unread, []string{"~/.zshrc", "~/.config/fish/conf.d"})
}

func TestFindDoesNotWaitForAPipeWhereAFolderBelongs(t *testing.T) {
	g := newRig(t)
	if err := os.MkdirAll(filepath.Join(g.home, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(g.home, ".config/environment.d")
	if err := syscall.Mkfifo(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-findAside(g):
		same(t, "unread", res.Unread, []string{"~/.config/environment.d"})
	case <-time.After(time.Second):
		t.Fatal("no answer within 1 s")
	}
}

func TestFindTreatsAMissingFileAsNothing(t *testing.T) {
	g := newRig(t)
	g.write(".config", "a file where a folder belongs\n")
	g.write(".bashrc", ". ~/gone\n. ~/.config/gone\n")
	if err := os.Symlink(filepath.Join(g.home, "gone"), filepath.Join(g.home, ".zshrc")); err != nil {
		t.Fatal(err)
	}
	res := g.find("API_KEY")
	same(t, "found", at(res), nil)
	same(t, "unread", res.Unread, nil)
}

func TestFindStopsAtTheFileLimit(t *testing.T) {
	for _, c := range []struct {
		files  int
		capped bool
	}{{64, false}, {65, true}} {
		g := newRig(t)
		for i := range c.files {
			g.write(fmt.Sprintf(".config/fish/conf.d/%03d.fish", i), "set -x API_KEY "+fake+"\n")
		}
		res := g.find("API_KEY")
		if res.Capped != c.capped || len(res.Found) != 64 {
			t.Errorf("%d files: capped %v with %d findings, want %v with 64", c.files, res.Capped, len(res.Found), c.capped)
		}
	}
}

// A source line that names no file costs no file of the limit, so the paths
// that source lines name have a limit of their own.
func TestFindStopsAtTheLoadLimit(t *testing.T) {
	for _, c := range []struct {
		paths  int
		capped bool
	}{{1024, false}, {1025, true}} {
		g := newRig(t)
		var rc strings.Builder
		for i := range c.paths {
			// Named twice: a path counts once.
			fmt.Fprintf(&rc, ". ~/gone%d; . ~/gone%d\n", i, i)
		}
		g.write(".zshrc", rc.String())
		if res := g.find("API_KEY"); res.Capped != c.capped {
			t.Errorf("%d paths: capped %v, want %v", c.paths, res.Capped, c.capped)
		}
	}
}

// A path too long to name a file is what a file says, not a file: it is not
// repeated in the answer.
func TestFindDropsAPathTooLongToBeOne(t *testing.T) {
	g := newRig(t)
	g.write(".zshrc", ". ~/"+strings.Repeat("a", 300)+"\n"+ // one name too long
		". "+strings.Repeat("a/", 2100)+"x\n") // the whole path too long
	res := g.find("API_KEY")
	same(t, "unread", res.Unread, nil)

	// Nor does it cost a load of the limit. Five files, each under 1 MiB.
	for part, rel := range []string{".profile", ".bash_profile", ".bash_login", ".bashrc", ".zshrc"} {
		var rc strings.Builder
		for i := range 205 {
			fmt.Fprintf(&rc, ". /%s%d-%d\n", strings.Repeat("a/", 2100), part, i)
		}
		g.write(rel, rc.String())
	}
	if res := g.find("API_KEY"); res.Capped || len(res.Unread) != 0 {
		t.Errorf("capped %v, %d unread", res.Capped, len(res.Unread))
	}
}

func TestFindStopsAtTheFindingLimit(t *testing.T) {
	for _, c := range []struct {
		lines  int
		capped bool
	}{{200, false}, {201, true}} {
		g := newRig(t)
		// The second name on each line is the same finding, not one more.
		g.write(".zshrc", strings.Repeat("API_KEY="+fake+" API_KEY="+fake+"\n", c.lines))
		res := g.find("API_KEY")
		if len(res.Found) != 200 || res.Capped != c.capped {
			t.Errorf("%d lines: %d findings, capped %v; want 200 and %v", c.lines, len(res.Found), res.Capped, c.capped)
		}
	}
}

func TestFindNamesWhatCuliBoxItselfHasSet(t *testing.T) {
	g := newRig(t)
	g.env["B_KEY"] = fake
	g.env["OTHER"] = fake
	res := g.find("A_KEY", "B_KEY")
	same(t, "server", res.Server, []string{"B_KEY"})
}

func TestFindWithoutNamesOpensNothing(t *testing.T) {
	g := newRig(t)
	if err := syscall.Mkfifo(g.inProject(".env"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := g.find()
	same(t, "unread", res.Unread, nil)
}

// Without a project folder, the daemon's own working folder is not looked at in its place.
func TestFindWithoutAFolderLooksThereForNothing(t *testing.T) {
	g := newRig(t)
	g.write(g.inProject(".env"), "API_KEY="+fake+"\n")
	g.write(g.inProject(".profile"), "API_KEY="+fake+"\n")
	t.Chdir(g.project)
	res := Find([]string{"API_KEY"}, Options{})
	if !slices.Equal(at(res), []string{}) || len(res.Unread) != 0 {
		t.Errorf("found %q, unread %q", at(res), res.Unread)
	}
}
