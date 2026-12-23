package clone

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// lazyEnv is CleanEnv without GIT_NO_LAZY_FETCH and GIT_ALLOW_PROTOCOL: the
// environment of a caller that forgot both (every host git call lacked the
// second before #372), on a git that predates GIT_NO_LAZY_FETCH.
func lazyEnv() []string {
	return slices.DeleteFunc(CleanEnv(), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_NO_LAZY_FETCH=") || strings.HasPrefix(kv, "GIT_ALLOW_PROTOCOL=")
	})
}

// promisorFixture builds clone_of as a box that once wrote its .git could leave
// it (#371 S1): the config declares a promisor remote whose upload-pack is a
// command that writes marker, the blob of HEAD's file is missing, and
// refs/heads/main names a commit that is not there. A host git that
// lazy-fetches a missing object runs that command on the host. missing is a
// commit SHA the repo does not have. With viaInclude the remote is declared in a
// file .git/config pulls in with [include] (no extensions.partialClone), which
// PartialCloneWhy reports as "cannot tell". extra is more config, set after the
// remote in the same file (a key it names again replaces the remote's value).
// The test is skipped when this git cannot be made to run the command: the
// fixture is the proof that the class exists.
func promisorFixture(t *testing.T, viaInclude bool, extra ...[2]string) (of, marker, missing string) {
	t.Helper()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	base := t.TempDir()
	of = filepath.Join(base, "of")
	marker = filepath.Join(base, "MARKER")
	missing = strings.Repeat("2", 40)
	if strings.Contains(marker, "'") {
		t.Skip("the temp dir has a quote in it")
	}
	if err := os.MkdirAll(of, 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, of, "init", "-q", "-b", "master")
	if err := os.WriteFile(filepath.Join(of, "f.txt"), []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, of, "add", "f.txt")
	fixtureGit(t, of, "commit", "-q", "-m", "f")
	blob := strings.TrimSpace(string(mustRun(t, g, of, "rev-parse", "HEAD:f.txt")))
	if err := os.Remove(filepath.Join(of, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Skipf("the blob is not a loose object (%v): cannot build the fixture", err)
	}
	if err := os.WriteFile(filepath.Join(of, ".git", "refs", "heads", "main"), []byte(missing+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	remote := append([][2]string{
		{"remote.origin.url", filepath.Join(base, "nowhere")},
		{"remote.origin.promisor", "true"},
		{"remote.origin.uploadpack", "touch '" + marker + "'; false"},
	}, extra...)
	if viaInclude {
		inc := filepath.Join(base, "included.cfg")
		for _, kv := range remote {
			fixtureGit(t, of, "config", "--file", inc, kv[0], kv[1])
		}
		fixtureGit(t, of, "config", "include.path", inc)
	} else {
		for _, kv := range append([][2]string{{"core.repositoryformatversion", "1"}, {"extensions.partialClone", "origin"}}, remote...) {
			fixtureGit(t, of, "config", kv[0], kv[1])
		}
	}
	// The class is real on this git: an unhardened read of a missing object
	// runs the box's command.
	_, _ = g.Run(context.Background(), of, lazyEnv(), "cat-file", "-e", missing)
	if _, err := os.Stat(marker); err != nil {
		t.Skip("this git does not lazy-fetch through the fixture's promisor remote: cannot build the fixture")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	return of, marker, missing
}

// listOnlyDocker answers the return's branch listing with a fixed text and
// refuses every other container (the bundle): the host calls before and between
// them are what is under test.
type listOnlyDocker struct{ listing string }

func (d listOnlyDocker) RunStream(_ context.Context, args []string, out io.Writer) error {
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, LabelCloneList+"=") }) {
		_, err := io.WriteString(out, d.listing)
		return err
	}
	return errors.New("no container in this test")
}

func (listOnlyDocker) Remove(context.Context, string) error { return nil }

// No host git call in clone_of that needs no transport lazy-fetches, so a
// promisor remote a box declared there never runs its command on the host: not
// the copy estimate, not the refresh's and the return's checks (BaseBranch,
// HeadInHost, StaleSHAs). Each layer (GIT_NO_LAZY_FETCH and the empty
// GIT_ALLOW_PROTOCOL in CleanEnv, protocol.allow=never in the hardened flags)
// holds on its own here; the flag alone does not hold against a repo that
// re-allows a protocol (TestARepoProtocolOverrideRunsNoCommand). The two calls
// that read clone_of through the file transport (the first copy's git clone and
// the bundle import) rely on GIT_NO_LAZY_FETCH against a promisor over that
// transport; where a box may have written clone_of's config, the daemon refuses
// a partial clone, or a config that includes another file, before either runs
// (cmd/culibox TestCheckOfRefusesAPartialCloneABoxMayHaveWritten and
// TestCheckOfRefusesAnIncludeABoxMayHaveWritten).
func TestHostGitNeverLazyFetches(t *testing.T) {
	t.Parallel()
	of, marker, missing := promisorFixture(t, false)
	g, _ := NewExecGit()
	ctx := context.Background()
	noMarker := func(t *testing.T) {
		t.Helper()
		if _, err := os.Stat(marker); err == nil {
			os.Remove(marker)
			t.Fatal("host git lazy-fetched: the promisor remote's upload-pack command ran on the host")
		}
	}

	t.Run("EstimateCopy", func(t *testing.T) {
		e, err := EstimateCopy(ctx, g, of, t.TempDir())
		noMarker(t)
		if err != nil {
			t.Fatal(err)
		}
		if !e.Partial || e.TreeBytes != 0 {
			t.Errorf("estimate of a promisor repo = %+v, want partial with no tree size", e)
		}
	})
	t.Run("treeBytes", func(t *testing.T) {
		_, partial, err := treeBytes(ctx, g, of)
		noMarker(t)
		if err != nil || !partial {
			t.Errorf("treeBytes over a missing blob: partial=%v err=%v, want partial", partial, err)
		}
	})
	t.Run("BaseBranch", func(t *testing.T) {
		b, _, err := BaseBranch(ctx, g, of)
		noMarker(t)
		if err != nil || b != "master" {
			t.Errorf("BaseBranch = %q, %v; want master (main names a missing commit)", b, err)
		}
	})
	t.Run("ListBoxBranches", func(t *testing.T) {
		_, _ = ListBoxBranches(ctx, g, of, 50, 50, 50)
		noMarker(t)
	})
	t.Run("HeadInHost", func(t *testing.T) {
		in := HeadInHost(ctx, g, of, missing)
		noMarker(t)
		if in == nil || *in {
			t.Errorf("HeadInHost of a missing commit = %v, want false", in)
		}
	})
	t.Run("TipsInHost", func(t *testing.T) {
		in, err := TipsInHost(ctx, g, of, []string{missing})
		noMarker(t)
		if err != nil || in[missing] {
			t.Errorf("TipsInHost of a missing commit = %v, %v; want false", in, err)
		}
	})
	t.Run("StaleSHAs", func(t *testing.T) {
		stale, err := StaleSHAs(ctx, g, of, "master", []string{missing})
		noMarker(t)
		if err != nil || !slices.Equal(stale, []string{missing}) {
			t.Errorf("StaleSHAs = %v, %v; want the missing SHA", stale, err)
		}
	})
	t.Run("the hardened flags alone", func(t *testing.T) {
		_, _ = g.Run(ctx, of, lazyEnv(), hardened("cat-file", "-e", missing)...)
		noMarker(t)
	})
	t.Run("the environment alone", func(t *testing.T) {
		_, _ = g.Run(ctx, of, CleanEnv(), "cat-file", "-e", missing)
		noMarker(t)
	})
}

// Every host git call gets no transport from its environment (an empty
// GIT_ALLOW_PROTOCOL, which no repo config can override); the two calls that
// read a local repo or file through one get the file transport and nothing more
// (#372).
func TestHardenedFlagsAllowNoTransport(t *testing.T) {
	t.Parallel()
	h := strings.Join(hardenFlags, " ")
	if !strings.Contains(h, "-c protocol.allow=never") {
		t.Errorf("hardenFlags %q lack protocol.allow=never", h)
	}
	clean := CleanEnv()
	if !slices.Contains(clean, "GIT_NO_LAZY_FETCH=1") {
		t.Errorf("CleanEnv %q lacks GIT_NO_LAZY_FETCH=1", clean)
	}
	n := 0
	for _, kv := range clean {
		if strings.HasPrefix(kv, "GIT_ALLOW_PROTOCOL=") {
			n++
			if kv != "GIT_ALLOW_PROTOCOL=" {
				t.Errorf("CleanEnv has %q, want an empty GIT_ALLOW_PROTOCOL", kv)
			}
		}
	}
	if n != 1 {
		t.Errorf("CleanEnv %q has %d GIT_ALLOW_PROTOCOL entries, want 1", clean, n)
	}
	file := fileOnlyEnv()
	if len(file) != len(clean) {
		t.Fatalf("fileOnlyEnv %q is not CleanEnv %q with one value changed", file, clean)
	}
	for i := range clean {
		want := clean[i]
		if want == "GIT_ALLOW_PROTOCOL=" {
			want = "GIT_ALLOW_PROTOCOL=file"
		}
		if file[i] != want {
			t.Errorf("fileOnlyEnv[%d] = %q, want %q", i, file[i], want)
		}
	}
}

// A repo's own protocol.<name>.allow beats the command line's protocol.allow
// (git reads the per-protocol key first), so on a git that ignores
// GIT_NO_LAZY_FETCH the hardened flags alone let a box-written config re-allow
// the transport of its promisor remote. The empty GIT_ALLOW_PROTOCOL of
// CleanEnv is read before any config: no host call that needs no transport runs
// the remote's command, whatever the repo allows (#372). oldGit emulates the
// old git (GIT_NO_LAZY_FETCH=0, which this git honours as "fetch").
func TestARepoProtocolOverrideRunsNoCommand(t *testing.T) {
	t.Parallel()
	of, marker, missing := promisorFixture(t, false,
		[2]string{"protocol.file.allow", "always"}, [2]string{"protocol.allow", "always"})
	g, _ := NewExecGit()
	old := oldGit{g}
	ctx := context.Background()
	noMarker := func(t *testing.T) {
		t.Helper()
		if _, err := os.Stat(marker); err == nil {
			os.Remove(marker)
			t.Fatal("host git lazy-fetched on an old git: the promisor remote's upload-pack command ran on the host")
		}
	}
	t.Run("fixture: the hardened flags alone do not hold", func(t *testing.T) {
		_, _ = old.Run(ctx, of, lazyEnv(), hardened("cat-file", "-e", missing)...)
		if _, err := os.Stat(marker); err != nil {
			t.Fatal("the repo's protocol.file.allow did not beat -c protocol.allow=never: the subtests below would prove nothing")
		}
		os.Remove(marker)
	})
	t.Run("a hardened call with CleanEnv", func(t *testing.T) {
		_, _ = old.Run(ctx, of, CleanEnv(), hardened("cat-file", "-e", missing)...)
		noMarker(t)
	})
	t.Run("treeBytes", func(t *testing.T) {
		_, _, _ = treeBytes(ctx, old, of)
		noMarker(t)
	})
	t.Run("BaseBranch", func(t *testing.T) {
		_, _, _ = BaseBranch(ctx, old, of)
		noMarker(t)
	})
	t.Run("ListBoxBranches", func(t *testing.T) {
		_, _ = ListBoxBranches(ctx, old, of, 50, 50, 50)
		noMarker(t)
	})
	t.Run("HeadInHost", func(t *testing.T) {
		_ = HeadInHost(ctx, old, of, missing)
		noMarker(t)
	})
	t.Run("TipsInHost", func(t *testing.T) {
		_, _ = TipsInHost(ctx, old, of, []string{missing})
		noMarker(t)
	})
	t.Run("StaleSHAs", func(t *testing.T) {
		_, _ = StaleSHAs(ctx, old, of, "master", []string{missing})
		noMarker(t)
	})
	t.Run("HostOriginURL", func(t *testing.T) {
		_, _ = HostOriginURL(ctx, old, of)
		noMarker(t)
	})
}

// The two calls that need a transport, the first copy's git clone of clone_of
// and the bundle import into it, get the file transport alone: a promisor remote
// over any other transport, re-allowed by the repo's own config, runs nothing
// even on an old git (#372). Where a box may have written the config, a
// promisor over the file transport is refused before either call
// (PartialCloneWhy, the daemon's checkOf).
func TestTheTransportCallsAllowOnlyFile(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	if strings.ContainsAny(base, " %'") {
		t.Skip("the temp dir has a character the ext:: URL would need escaped")
	}
	extMarker := filepath.Join(base, "EXT-MARKER")
	of, _, missing := promisorFixture(t, false, [2]string{"protocol.ext.allow", "always"}, [2]string{"protocol.allow", "always"})
	// promisorFixture proved the class with the file-transport command; the
	// remote now names an ext:: command instead, proved the same way.
	fixtureGit(t, of, "config", "remote.origin.url", "ext::sh -c touch% "+extMarker)
	g, _ := NewExecGit()
	old := oldGit{g}
	ctx := context.Background()
	_, _ = old.Run(ctx, of, lazyEnv(), "cat-file", "-e", missing)
	if _, err := os.Stat(extMarker); err != nil {
		t.Skip("this git does not lazy-fetch through an ext:: promisor remote: cannot build the fixture")
	}
	os.Remove(extMarker)
	noMarker := func(t *testing.T) {
		t.Helper()
		if _, err := os.Stat(extMarker); err == nil {
			os.Remove(extMarker)
			t.Fatal("host git lazy-fetched over a transport other than file: the promisor remote's command ran on the host")
		}
	}
	t.Run("the first copy's git clone", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _ = EnsureClone(ctx, old, config.Clone{Of: of, Dir: filepath.Join(t.TempDir(), "copy")}, home)
		noMarker(t)
	})
	t.Run("the environment of the bundle import", func(t *testing.T) {
		_, _ = old.Run(ctx, of, fileOnlyEnv(), hardened("cat-file", "-e", missing)...)
		noMarker(t)
	})
}

// oldGit is the real git with lazy fetching left on, as a git that predates
// GIT_NO_LAZY_FETCH (or ignores it) runs: =0 also keeps git upload-pack, which
// a local clone runs in the source repo, from turning it off by itself.
type oldGit struct{ g fullGit }

// fullGit is a Git that can also feed stdin and stream, as ExecGit can.
type fullGit interface {
	StdinGit
	StreamGit
}

func oldEnv(env []string) []string {
	out := slices.Clone(env)
	for i, kv := range out {
		if strings.HasPrefix(kv, "GIT_NO_LAZY_FETCH=") {
			out[i] = "GIT_NO_LAZY_FETCH=0"
		}
	}
	return out
}

func (o oldGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return o.g.Run(ctx, dir, oldEnv(env), args...)
}

func (o oldGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	return o.g.RunStdin(ctx, dir, oldEnv(env), stdin, args...)
}

func (o oldGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	return o.g.Stream(ctx, dir, oldEnv(env), stdin, stdout, args...)
}

// anyTransport drops every transport rule from every call (the hardened flags'
// protocol.allow=never and the environment's GIT_ALLOW_PROTOCOL): what is left
// between a promisor remote and its command is GIT_NO_LAZY_FETCH alone.
type anyTransport struct{ g fullGit }

func dropTransportRules(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" && i+1 < len(args) && args[i+1] == "protocol.allow=never" {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// isBundleImport is whether a recorded host git call is the bundle import into
// clone_of (Fetch step 7), the one hardened call that gets the file transport.
func isBundleImport(args []string) bool {
	return slices.Contains(args, "fetch") && slices.Contains(args, "--no-write-fetch-head")
}

func anyProtocol(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "GIT_ALLOW_PROTOCOL=") })
}

func (a anyTransport) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return a.g.Run(ctx, dir, anyProtocol(env), dropTransportRules(args)...)
}

func (a anyTransport) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	return a.g.RunStdin(ctx, dir, anyProtocol(env), stdin, dropTransportRules(args)...)
}

func (a anyTransport) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	return a.g.Stream(ctx, dir, anyProtocol(env), stdin, stdout, dropTransportRules(args)...)
}

// A promisor remote declared through an [include] passes CheckOf (the daemon
// refuses it only where a box may have written the config), so in the user's
// own repo it reaches a return's host calls. There GIT_NO_LAZY_FETCH alone stops
// it: the same return with every transport rule dropped (flags and
// environment) writes no marker, and with the variable off too it does (which
// proves the return reaches the lazy fetch at all).
func TestReturnIncludedPromisorStoppedByTheEnvironment(t *testing.T) {
	t.Parallel()
	of, marker, missing := promisorFixture(t, true)
	g, _ := NewExecGit()
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckOf(of, home, nil); err != nil {
		t.Fatalf("an [include]d promisor is allowed by design: CheckOf = %v", err)
	}
	ret := func(t *testing.T, gg Git) ReturnResult {
		dir := filepath.Join(t.TempDir(), "copy")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return Return(ctx, gg, listOnlyDocker{listing: missing + " refs/heads/feat\n#culibox-status\n"}, ReturnRequest{
			Clone: config.Clone{Of: of, Dir: dir, Profile: "p"}, Mode: ReturnAuto,
			Image: "img", Instance: "T", TempDir: t.TempDir(), Home: home,
		})
	}
	t.Run("fixture: with neither layer the return fires", func(t *testing.T) {
		ret(t, anyTransport{oldGit{g}})
		if _, err := os.Stat(marker); err != nil {
			t.Fatal("the return wrote no marker with lazy fetching on and every transport allowed: the subtest below would prove nothing")
		}
		os.Remove(marker)
	})
	t.Run("GIT_NO_LAZY_FETCH alone", func(t *testing.T) {
		res := ret(t, anyTransport{g})
		if _, err := os.Stat(marker); err == nil {
			os.Remove(marker)
			t.Fatal("host git lazy-fetched with GIT_NO_LAZY_FETCH=1: the promisor remote's upload-pack command ran on the host")
		}
		if res.Error != "" || res.Base != "master" || len(res.NotHome) != 1 {
			t.Errorf("the return did not reach its host checks: %+v", res)
		}
	})
}
