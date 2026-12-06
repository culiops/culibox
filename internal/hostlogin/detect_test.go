package hostlogin

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awshost"
)

const multiAccountHosts = `github.com:
    users:
        alice:
            oauth_token: gho_SECRET
    git_protocol: https
    oauth_token: gho_SECRET
    user: alice
`

// fixture builds a Probe over a temp home. env is a map lookup (never
// os.Getenv); opened records every path the opener opened.
type fixture struct {
	home   string
	env    map[string]string
	opened []string
	aws    func() ([]awshost.Profile, error)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{home: t.TempDir(), env: map[string]string{}}
}

func (f *fixture) probe() Probe {
	return Probe{
		Getenv: func(k string) string { return f.env[k] },
		Home:   f.home,
		// The daemon's opener; opened records what it actually opened.
		Open: func(p string) (io.ReadCloser, error) {
			r, err := OpenRegular(p)
			if err == nil {
				f.opened = append(f.opened, p)
			}
			return r, err
		},
		AWSProfiles: f.aws,
	}
}

func (f *fixture) write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) hosts() string { return filepath.Join(f.home, ".config", "gh", "hosts.yml") }

func TestGitHubLinuxHostsYml(t *testing.T) {
	f := newFixture(t)
	f.write(t, f.hosts(), multiAccountHosts)
	if !f.probe().GitHub() {
		t.Fatal("multi-account hosts.yml with user: should count")
	}
}

func TestGitHubDarwinKeyringHostsYml(t *testing.T) {
	f := newFixture(t)
	f.write(t, f.hosts(), "github.com:\n    git_protocol: https\n    user: alice\n")
	if !f.probe().GitHub() {
		t.Fatal("keychain-form hosts.yml (user, no token) should count")
	}
}

func TestGitHubGHConfigDirWins(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	f.env["GH_CONFIG_DIR"] = dir
	f.write(t, filepath.Join(dir, "hosts.yml"), "github.com:\n    user: alice\n")
	if !f.probe().GitHub() {
		t.Fatal("file under GH_CONFIG_DIR should count")
	}

	// GH_CONFIG_DIR set but empty of the file: it wins, ~/.config/gh is not consulted.
	g := newFixture(t)
	g.env["GH_CONFIG_DIR"] = t.TempDir()
	g.write(t, g.hosts(), multiAccountHosts)
	if g.probe().GitHub() {
		t.Fatal("GH_CONFIG_DIR must win over ~/.config/gh")
	}
}

func TestGitHubXDGConfigHome(t *testing.T) {
	f := newFixture(t)
	xdg := t.TempDir()
	f.env["XDG_CONFIG_HOME"] = xdg
	f.write(t, filepath.Join(xdg, "gh", "hosts.yml"), "github.com:\n    user: alice\n")
	if !f.probe().GitHub() {
		t.Fatal("file under XDG_CONFIG_HOME/gh should count")
	}
	// XDG set: ~/.config/gh is not consulted.
	g := newFixture(t)
	g.env["XDG_CONFIG_HOME"] = t.TempDir()
	g.write(t, g.hosts(), multiAccountHosts)
	if g.probe().GitHub() {
		t.Fatal("XDG_CONFIG_HOME must win over ~/.config/gh")
	}
}

func TestGitHubTokenOnlyOrOtherHostIsNot(t *testing.T) {
	cases := map[string]string{
		"token only":       "github.com:\n    oauth_token: gho_SECRET\n    git_protocol: https\n",
		"other host":       "ghe.example.com:\n    user: alice\n    oauth_token: x\n",
		"users is not":     "github.com:\n    users:\n        alice:\n    git_protocol: https\n",
		"empty user":       "github.com:\n    user:\n",
		"user in next":     "github.com:\n    git_protocol: https\nghe.example.com:\n    user: alice\n",
		"github.com.evil":  "github.com.evil:\n    user: alice\n",
		"nested user host": "ghe.example.com:\n    github.com:\n    user: alice\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.write(t, f.hosts(), body)
			if f.probe().GitHub() {
				t.Fatalf("%q must not count", body)
			}
		})
	}
}

func TestGitHubEnvPresence(t *testing.T) {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		f := newFixture(t)
		f.env[k] = "x"
		if !f.probe().GitHub() {
			t.Errorf("%s=x should count", k)
		}
		f.env[k] = ""
		if f.probe().GitHub() {
			t.Errorf("%s empty must not count", k)
		}
	}
}

func TestGitHubGitCredentials(t *testing.T) {
	f := newFixture(t)
	f.write(t, filepath.Join(f.home, ".git-credentials"), "https://alice:tok@github.com\n")
	if !f.probe().GitHub() {
		t.Fatal("github.com in .git-credentials should count")
	}
	g := newFixture(t)
	g.write(t, filepath.Join(g.home, ".git-credentials"), "https://u:t@gitlab.com\nnot a url \x7f\n")
	if g.probe().GitHub() {
		t.Fatal("only gitlab.com must not count")
	}
	h := newFixture(t)
	h.write(t, filepath.Join(h.home, ".git-credentials"), "https://u:t@github.com.evil.example\n")
	if h.probe().GitHub() {
		t.Fatal("a look-alike host must not count")
	}
}

func TestGitHubOpensNoTokenStore(t *testing.T) {
	// Env first, presence only: nothing is opened.
	f := newFixture(t)
	f.env["GH_TOKEN"] = "x"
	f.write(t, f.hosts(), multiAccountHosts)
	if !f.probe().GitHub() || len(f.opened) != 0 {
		t.Fatalf("GH_TOKEN: opened %v, want none", f.opened)
	}

	// No env: only the two named files, and .git-credentials only when
	// hosts.yml gave no answer.
	allowed := func(f *fixture) []string {
		return []string{f.hosts(), filepath.Join(f.home, ".git-credentials")}
	}
	g := newFixture(t)
	g.write(t, g.hosts(), multiAccountHosts)
	g.write(t, filepath.Join(g.home, ".git-credentials"), "https://alice:tok@github.com\n")
	if !g.probe().GitHub() {
		t.Fatal("want true")
	}
	if !reflect.DeepEqual(g.opened, []string{g.hosts()}) {
		t.Fatalf("hosts.yml answered, yet opened %v", g.opened)
	}

	h := newFixture(t)
	h.write(t, h.hosts(), "github.com:\n    oauth_token: x\n")
	h.write(t, filepath.Join(h.home, ".git-credentials"), "https://alice:tok@github.com\n")
	if !h.probe().GitHub() {
		t.Fatal("want true from .git-credentials")
	}
	for _, p := range h.opened {
		if !slices.Contains(allowed(h), p) {
			t.Fatalf("opened %q, outside the two stores", p)
		}
	}
	if len(h.opened) != 2 {
		t.Fatalf("opened %v, want hosts.yml then .git-credentials", h.opened)
	}

	// Nothing on disk, no env: still only the allowed paths.
	e := newFixture(t)
	if e.probe().GitHub() {
		t.Fatal("empty home must be false")
	}
	for _, p := range e.opened {
		if !slices.Contains(allowed(e), p) {
			t.Fatalf("opened %q, outside the two stores", p)
		}
	}
}

func TestGitHubFileCap(t *testing.T) {
	// A user: line past the 1 MiB cap is never seen.
	f := newFixture(t)
	pad := make([]byte, 0, 1<<20+64)
	pad = append(pad, "github.com:\n"...)
	for len(pad) < 1<<20+16 {
		pad = append(pad, "    # padding line padding line padding\n"...)
	}
	pad = append(pad, "    user: alice\n"...)
	f.write(t, f.hosts(), string(pad))
	if f.probe().GitHub() {
		t.Fatal("a user: line beyond the 1 MiB cap must not be read")
	}
}

func TestAWSKind(t *testing.T) {
	f := newFixture(t)
	f.aws = func() ([]awshost.Profile, error) { return []awshost.Profile{{Name: "dev"}}, nil }
	if !f.probe().AWS() {
		t.Error("one profile should give true")
	}
	f.aws = func() ([]awshost.Profile, error) { return nil, nil }
	if f.probe().AWS() {
		t.Error("nil profiles must give false")
	}
	f.aws = func() ([]awshost.Profile, error) {
		return []awshost.Profile{{Name: "dev"}}, errors.New("boom")
	}
	if f.probe().AWS() {
		t.Error("an error must give false")
	}
}

func TestKindsOrder(t *testing.T) {
	f := newFixture(t)
	f.env["GH_TOKEN"] = "x"
	f.aws = func() ([]awshost.Profile, error) { return []awshost.Profile{{Name: "dev"}}, nil }
	if got := f.probe().Kinds(); !reflect.DeepEqual(got, []string{"github", "aws"}) {
		t.Fatalf("both: %v", got)
	}
	f.env["GH_TOKEN"] = ""
	if got := f.probe().Kinds(); !reflect.DeepEqual(got, []string{"aws"}) {
		t.Fatalf("aws only: %v", got)
	}
	f.aws = nil
	if got := f.probe().Kinds(); got == nil || len(got) != 0 {
		t.Fatalf("none: %#v, want empty non-nil", got)
	}
}

func TestCacheTTL(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	calls := 0
	c := NewCache(60*time.Second, clock, func() []string { calls++; return []string{"github"} })

	c.Kinds()
	now = now.Add(59 * time.Second)
	c.Kinds()
	if calls != 1 {
		t.Fatalf("within the TTL: %d probes, want 1", calls)
	}
	now = now.Add(2 * time.Second) // t+61s
	c.Kinds()
	if calls != 2 {
		t.Fatalf("after the TTL: %d probes, want 2", calls)
	}
}

func TestCacheKindsIsAFreshSlice(t *testing.T) {
	c := NewCache(time.Minute, time.Now, func() []string { return []string{"github", "aws"} })
	a := c.Kinds()
	a[0] = "mutated"
	if b := c.Kinds(); b[0] != "github" {
		t.Fatalf("caller mutation leaked into the cache: %v", b)
	}
	n := NewCache(time.Minute, time.Now, func() []string { return nil })
	if got := n.Kinds(); got == nil || len(got) != 0 {
		t.Fatalf("nil probe result: %#v, want empty non-nil", got)
	}
}

// fifoAt makes a FIFO at path, or skips where the platform has none. The
// cleanup releases a reader a regressed probe left blocked in open(2).
func fifoAt(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	t.Cleanup(func() {
		if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			f.Close()
		}
	})
}

// within fails the test, rather than hanging it, when fn does not return.
func within(t *testing.T, fn func() bool) bool {
	t.Helper()
	done := make(chan bool, 1)
	go func() { done <- fn() }()
	select {
	case v := <-done:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("the probe is blocked: it opened a FIFO")
		return false
	}
}

func TestGitHubNeverOpensAFIFO(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(f *fixture) string
	}{
		{"hosts.yml", func(f *fixture) string { return f.hosts() }},
		{".git-credentials", func(f *fixture) string { return filepath.Join(f.home, ".git-credentials") }},
	} {
		for _, viaLink := range []bool{false, true} {
			name := tc.name + " fifo"
			if viaLink {
				name = tc.name + " symlink to fifo"
			}
			t.Run(name, func(t *testing.T) {
				f := newFixture(t)
				p := tc.path(f)
				if viaLink {
					target := filepath.Join(t.TempDir(), "pipe")
					fifoAt(t, target)
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, p); err != nil {
						t.Fatal(err)
					}
				} else {
					fifoAt(t, p)
				}
				if within(t, f.probe().GitHub) {
					t.Fatal("a FIFO must give no answer")
				}
				if len(f.opened) != 0 {
					t.Fatalf("opened %v, want nothing", f.opened)
				}
			})
		}
	}
}

func TestGitHubStillReadsARegularFileBehindASymlink(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(t.TempDir(), "real-hosts.yml")
	f.write(t, target, "github.com:\n    user: alice\n")
	if err := os.MkdirAll(filepath.Dir(f.hosts()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, f.hosts()); err != nil {
		t.Fatal(err)
	}
	if !f.probe().GitHub() {
		t.Fatal("a symlink to a regular file should still count")
	}
}

// The Probe the daemon builds names no opener (main.go): its default reads
// only regular files and never blocks on a FIFO, also one swapped in after any
// earlier look (security review S4; awshost.OpenRegular, tested there).
func TestProbeDefaultOpenerSkipsAFIFO(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(home string) string
	}{
		{"hosts.yml", func(h string) string { return filepath.Join(h, ".config", "gh", "hosts.yml") }},
		{".git-credentials", func(h string) string { return filepath.Join(h, ".git-credentials") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			fifoAt(t, tc.path(home))
			p := Probe{Getenv: func(string) string { return "" }, Home: home}
			if within(t, p.GitHub) {
				t.Fatal("a FIFO must give no answer")
			}
		})
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config", "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "gh", "hosts.yml"), []byte("github.com:\n    user: alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !(Probe{Getenv: func(string) string { return "" }, Home: home}).GitHub() {
		t.Fatal("the default opener must still read a regular hosts.yml")
	}
}
