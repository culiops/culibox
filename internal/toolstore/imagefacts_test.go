package toolstore

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
)

// newFacts is an ImageFacts whose image ID is *id and whose docker is f.
func newFacts(f *fakeDocker, id *string) *ImageFacts {
	facts := NewImageFacts(bundle.ImageProber{Docker: "docker", Args: []string{"--context", "c"}, Image: "box:tag"}, f.exec, "dev")
	facts.imageID = func() (string, error) { return *id, nil }
	return facts
}

// probeArgs is what a probe call asks: its positional arguments.
func probeArgs(t *testing.T, argv []string) []string {
	t.Helper()
	i := slices.Index(argv, "-c")
	if i < 0 || len(argv) < i+3 || argv[i+1] != factsScript || argv[i+2] != "sh" {
		t.Fatalf("not a probe with the fixed script: %q", argv)
	}
	return argv[i+3:]
}

// sayYes answers a probe with yes for the asked words in have.
func sayYes(t *testing.T, have ...string) func([]string, io.Writer, io.Writer) error {
	return func(argv []string, stdout, _ io.Writer) error {
		io.WriteString(stdout, factsHeader+"\n")
		for _, a := range probeArgs(t, argv) {
			if slices.Contains(have, a) {
				io.WriteString(stdout, "yes\n")
			} else {
				io.WriteString(stdout, "no\n")
			}
		}
		return nil
	}
}

func TestImageFactsProbeIsIsolated(t *testing.T) {
	id := testImageID
	f := &fakeDocker{}
	f.reply = sayYes(t, "bash")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "from-the-server")
	got, err := newFacts(f, &id).Has([]string{"bash", "eksctl"})
	if err != nil || !maps.Equal(got, map[string]bool{"bash": true, "eksctl": false}) {
		t.Fatalf("Has = %v, %v", got, err)
	}
	argv := f.calls[0].argv
	// A name and the labels, so that Sweep finds a probe that never started. The
	// name is new each time: two CuliBoxes can ask one daemon at once.
	i := slices.Index(argv, "--name")
	if i < 0 || !regexp.MustCompile(`^culibox-tool-probe-[0-9a-f]{16}$`).MatchString(argv[i+1]) {
		t.Fatalf("the probe has no name of its own: %q", argv)
	}
	name := argv[i+1]
	want := []string{"docker", "--context", "c", "run", "--rm", "--init", "--pull=never", "--log-driver", "none",
		"--name", name, "--label", "culibox.tool-install=" + strings.TrimPrefix(name, "culibox-tool-"),
		"--label", "culibox.tool-install.instance=dev", "--network", "none"}
	want = append(want, box.HardeningArgs(box.Hardening{PidsLimit: 256, TmpSize: "256m", Memory: "2g"})...)
	want = append(want, emptyProxies...)
	want = append(want, "--entrypoint", "sh", testImageID, "-c", factsScript, "sh", "bash", "eksctl")
	if !slices.Equal(argv, want) {
		t.Errorf("argv\n got %q\nwant %q", argv, want)
	}
	for _, kv := range f.calls[0].env {
		if strings.HasPrefix(kv, "AWS_") {
			t.Errorf("the CLI sees %q", kv)
		}
	}
}

func TestImageFactsProbeParse(t *testing.T) {
	const h = factsHeader + "\n"
	for _, c := range []struct {
		name, out string
		ok        bool
	}{
		{"good", h + "yes\nno\n", true},
		{"nothing", "", false},
		{"no first line", "yes\nno\n", false},
		{"another first line", "Welcome\n" + h + "yes\nno\n", false},
		{"first line with a tail", factsHeader + "x\nyes\nno\n", false},
		{"an answer short", h + "yes\n", false},
		{"an answer too many", h + "yes\nno\nno\n", false},
		{"cut in the last line", h + "yes\nno", false},
		{"another word", h + "yes\nmaybe\n", false},
		{"spaces", h + "yes\n no\n", false},
		{"far too long", h + "yes\nno\n" + strings.Repeat("no\n", 1000), false},
	} {
		id := testImageID
		f := &fakeDocker{reply: func(_ []string, stdout, _ io.Writer) error {
			io.WriteString(stdout, c.out)
			return nil
		}}
		got, err := newFacts(f, &id).Has([]string{"a", "b"})
		if c.ok != (err == nil) {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if c.ok && !maps.Equal(got, map[string]bool{"a": true, "b": false}) {
			t.Errorf("%s: %v", c.name, got)
		}
		if !c.ok && got != nil {
			t.Errorf("%s: an answer beside the error: %v", c.name, got)
		}
	}
}

func TestImageFactsHostileNames(t *testing.T) {
	id := testImageID
	f := &fakeDocker{}
	f.reply = sayYes(t, "ok", "/bin/ok")
	facts := newFacts(f, &id)

	names := []string{"$(id)", "'; x", "a\nb", "-e", "--privileged", "/bin/sh", "", "a b", strings.Repeat("a", 65), "ok"}
	got, err := facts.Has(names)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if v, asked := got[n]; !asked || v != (n == "ok") {
			t.Errorf("Has[%q] = %v, %v", n, v, asked)
		}
	}
	paths := []string{"/$(id)", "/bin/'; x", "/bin/a\nb", "-e", "bin/sh", "", "/", "/bin/a b", "/" + strings.Repeat("a", 256), "/bin/ok"}
	got, err = facts.HasPaths(paths)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if v, asked := got[p]; !asked || v != (p == "/bin/ok") {
			t.Errorf("HasPaths[%q] = %v, %v", p, v, asked)
		}
	}
	// probeArgs also proves the script text is the constant.
	if len(f.calls) != 2 || !slices.Equal(probeArgs(t, f.calls[0].argv), []string{"ok"}) ||
		!slices.Equal(probeArgs(t, f.calls[1].argv), []string{"/bin/ok"}) {
		t.Errorf("a hostile word reached docker: %+v", f.calls)
	}

	// A word of the other kind is no, whatever the other question was answered.
	f.reply = sayYes(t, "bash", "/bin/sh")
	if got, err := facts.Has([]string{"bash"}); err != nil || !got["bash"] {
		t.Fatalf("Has(bash) = %v, %v", got, err)
	}
	if got, err := facts.HasPaths([]string{"/bin/sh"}); err != nil || !got["/bin/sh"] {
		t.Fatalf("HasPaths(/bin/sh) = %v, %v", got, err)
	}
	f.calls = nil
	if got, err := facts.HasPaths([]string{"bash"}); err != nil || got["bash"] || len(f.calls) != 0 {
		t.Errorf("HasPaths(bash) = %v, %v, %d docker calls", got, err, len(f.calls))
	}
	if got, err := facts.Has([]string{"/bin/sh"}); err != nil || got["/bin/sh"] || len(f.calls) != 0 {
		t.Errorf("Has(/bin/sh) = %v, %v, %d docker calls", got, err, len(f.calls))
	}

	// Nothing left to ask: no container.
	f.calls = nil
	if got, err := facts.Has([]string{"$(id)"}); err != nil || got["$(id)"] || len(f.calls) != 0 {
		t.Errorf("Has = %v, %v, %d docker calls", got, err, len(f.calls))
	}
}

func TestImageFactsBoundsOneAsk(t *testing.T) {
	id := testImageID
	f := &fakeDocker{}
	f.reply = sayYes(t)
	many := make([]string, maxFactsAsked+1)
	for i := range many {
		many[i] = "p" + strings.Repeat("x", i%60) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676%26))
	}
	if _, err := newFacts(f, &id).Has(many); err == nil || len(f.calls) != 0 {
		t.Errorf("err %v, %d docker calls; want a refusal before docker", err, len(f.calls))
	}
}

func TestImageFactsCachePerImage(t *testing.T) {
	id := testImageID
	f := &fakeDocker{}
	f.reply = sayYes(t, "bash")
	facts := newFacts(f, &id)
	ask := func(want int, names ...string) {
		t.Helper()
		if _, err := facts.Has(names); err != nil {
			t.Fatal(err)
		}
		if len(f.calls) != want {
			t.Fatalf("%d docker calls, want %d", len(f.calls), want)
		}
	}
	ask(1, "bash", "bash", "jq")
	if got := probeArgs(t, f.calls[0].argv); !slices.Equal(got, []string{"bash", "jq"}) {
		t.Errorf("asked %q", got)
	}
	ask(1, "jq")
	ask(2, "jq", "go") // only the new one is asked
	if got := probeArgs(t, f.calls[1].argv); !slices.Equal(got, []string{"go"}) {
		t.Errorf("asked %q", got)
	}
	id = "sha256:" + strings.Repeat("f", 64) // the image was rebuilt
	ask(3, "jq")
	if !slices.Contains(f.calls[2].argv, id) {
		t.Errorf("the probe did not run the new image: %q", f.calls[2].argv)
	}

	// A probe that failed is asked again.
	good := f.reply
	f.reply = func(_ []string, _, stderr io.Writer) error {
		io.WriteString(stderr, "no such image\n")
		return errors.New("exit status 125")
	}
	if _, err := facts.Has([]string{"yq"}); err == nil || !strings.Contains(err.Error(), "no such image") {
		t.Errorf("err = %v", err)
	}
	f.reply = good
	ask(5, "yq")
}

func TestImageFactsArch(t *testing.T) {
	id := testImageID
	answer := "arm64\n"
	f := &fakeDocker{}
	f.reply = func(_ []string, stdout, _ io.Writer) error {
		io.WriteString(stdout, answer)
		return nil
	}
	facts := newFacts(f, &id)
	for range 2 {
		if a, err := facts.Arch(); err != nil || a != ArchARM64 {
			t.Fatalf("Arch = %q, %v", a, err)
		}
	}
	if len(f.calls) != 1 {
		t.Errorf("%d docker calls, want 1", len(f.calls))
	}
	if want := []string{"docker", "--context", "c", "image", "inspect", "--format", "{{.Architecture}}", id}; !slices.Equal(f.calls[0].argv, want) {
		t.Errorf("argv = %q, want %q", f.calls[0].argv, want)
	}
	for _, bad := range []string{"", "riscv64\n", "amd64\narm64\n"} {
		answer = bad
		if a, err := newFacts(f, &id).Arch(); err == nil {
			t.Errorf("answer %q: Arch = %q, want an error", bad, a)
		}
	}
}

// A killed docker CLI says only that it was killed.
func TestImageFactsArchSaysItTookTooLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := testImageID
		facts := newFacts(&fakeDocker{}, &id)
		facts.docker.exec = func(ctx context.Context, _, _ []string, _ io.Reader, _, _ io.Writer) error {
			<-ctx.Done()
			return errors.New("signal: killed")
		}
		if _, err := facts.Arch(); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Arch: %v", err)
		}
	})
}

func TestImageFactsImageIDError(t *testing.T) {
	f := &fakeDocker{}
	for _, idf := range []func() (string, error){
		func() (string, error) { return "", errors.New("no such image") },
		func() (string, error) { return "sha256:abc", nil },
	} {
		facts := NewImageFacts(bundle.ImageProber{Docker: "docker", Image: "box:tag"}, f.exec, "dev")
		facts.imageID = idf
		_, e1 := facts.Has([]string{"a"})
		_, e2 := facts.HasPaths([]string{"/a"})
		_, e3 := facts.Arch()
		if e1 == nil || e2 == nil || e3 == nil || len(f.calls) != 0 {
			t.Errorf("errors %v, %v, %v, %d docker calls", e1, e2, e3, len(f.calls))
		}
	}
}

// The script itself, run by this machine's sh: the box runs the same one.
func TestImageFactsScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "prog"), "", 0o700)
	mustWrite(t, filepath.Join(dir, "plain"), "", 0o600)
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("prog", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	id := testImageID
	f := &fakeDocker{}
	f.reply = func(argv []string, stdout, stderr io.Writer) error {
		i := slices.Index(argv, "-c")
		cmd := exec.CommandContext(context.Background(), sh, argv[i:]...)
		cmd.Env = []string{"PATH=/nonexistent:" + dir}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		return cmd.Run()
	}
	facts := newFacts(f, &id)
	// "read" and "if" are the shell's own words, which command -v says yes to:
	// no box has a program of that name because of it.
	got, err := facts.Has([]string{"prog", "link", "plain", "folder", "missing", "read", "if"})
	want := map[string]bool{"prog": true, "link": true, "plain": false, "folder": false, "missing": false, "read": false, "if": false}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("Has = %v, %v", got, err)
	}
	p := func(n string) string { return filepath.Join(dir, n) }
	got, err = facts.HasPaths([]string{p("prog"), p("link"), p("plain"), p("folder"), p("missing")})
	want = map[string]bool{p("prog"): true, p("link"): true, p("plain"): false, p("folder"): false, p("missing"): false}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("HasPaths = %v, %v", got, err)
	}
}

const ldconfigOut = factsHeader + "\n" +
	"2 libs found in cache `/etc/ld.so.cache'\n" +
	"\tlibz.so.1 (libc6,x86-64) => /lib/x86_64-linux-gnu/libz.so.1\n" +
	"\tlibc.so.6 (libc6,x86-64) => /lib/x86_64-linux-gnu/libc.so.6\n" +
	"Cache generated by: ldconfig (Debian GLIBC 2.36) stable release version 2.36\n"

func TestImageFactsLibraries(t *testing.T) {
	id := testImageID
	out := ldconfigOut
	f := &fakeDocker{}
	f.reply = func(_ []string, stdout, _ io.Writer) error {
		io.WriteString(stdout, out)
		return nil
	}
	t.Setenv("AWS_SECRET_ACCESS_KEY", "from-the-server")
	facts := newFacts(f, &id)
	want := map[string]bool{"libz.so.1": true, "libc.so.6": true}
	got, err := facts.Libraries()
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("Libraries = %v, %v", got, err)
	}

	// The probe is as closed as the one for programs.
	argv := f.calls[0].argv
	i := slices.Index(argv, "--name")
	if i < 0 || !regexp.MustCompile(`^culibox-tool-probe-[0-9a-f]{16}$`).MatchString(argv[i+1]) {
		t.Fatalf("the probe has no name of its own: %q", argv)
	}
	name := argv[i+1]
	wantArgv := []string{"docker", "--context", "c", "run", "--rm", "--init", "--pull=never", "--log-driver", "none",
		"--name", name, "--label", "culibox.tool-install=" + strings.TrimPrefix(name, "culibox-tool-"),
		"--label", "culibox.tool-install.instance=dev", "--network", "none"}
	wantArgv = append(wantArgv, box.HardeningArgs(box.Hardening{PidsLimit: 256, TmpSize: "256m", Memory: "2g"})...)
	wantArgv = append(wantArgv, emptyProxies...)
	wantArgv = append(wantArgv, "--entrypoint", "sh", testImageID, "-c", librariesScript, "sh")
	if !slices.Equal(argv, wantArgv) {
		t.Errorf("argv\n got %q\nwant %q", argv, wantArgv)
	}
	for _, kv := range f.calls[0].env {
		if strings.HasPrefix(kv, "AWS_") {
			t.Errorf("the CLI sees %q", kv)
		}
	}

	// Kept for this image, and a caller cannot change what is kept.
	got["libgone.so.1"] = true
	if got, err := facts.Libraries(); err != nil || !maps.Equal(got, want) || len(f.calls) != 1 {
		t.Errorf("again: %v, %v, %d docker calls", got, err, len(f.calls))
	}
	id = "sha256:" + strings.Repeat("f", 64) // the image was rebuilt
	out = factsHeader + "\n1 libs found in cache `/etc/ld.so.cache'\n\tlibnew.so (libc6) => /lib/libnew.so\n"
	if got, err := facts.Libraries(); err != nil || !maps.Equal(got, map[string]bool{"libnew.so": true}) || len(f.calls) != 2 {
		t.Errorf("new image: %v, %v, %d docker calls", got, err, len(f.calls))
	}
}

func TestImageFactsLibrariesParse(t *testing.T) {
	const head = factsHeader + "\n"
	const count = "1 libs found in cache `/etc/ld.so.cache'\n"
	const line = "\tlibc.so.6 (libc6,x86-64) => /lib/libc.so.6\n"
	for _, c := range []struct{ name, out string }{
		{"nothing", ""},
		{"no first line", count + line},
		{"no count", head + line},
		{"no libraries", head + "0 libs found in cache `/etc/ld.so.cache'\n"},
		{"one short", head + "2 libs found in cache `/etc/ld.so.cache'\n" + line},
		{"one too many", head + count + line + line},
		{"cut", head + count + "\tlibc.so.6 (libc"},
		{"too long", head + count + line + strings.Repeat("x", maxListBytes)},
	} {
		id := testImageID
		f := &fakeDocker{reply: func(_ []string, stdout, _ io.Writer) error {
			io.WriteString(stdout, c.out)
			return nil
		}}
		facts := newFacts(f, &id)
		if got, err := facts.Libraries(); err == nil || got != nil {
			t.Errorf("%s: %v, %v; want an error", c.name, got, err)
		}
		// A probe that failed is asked again.
		if _, err := facts.Libraries(); err == nil || len(f.calls) != 2 {
			t.Errorf("%s: %d docker calls, %v", c.name, len(f.calls), err)
		}
	}

	f := &fakeDocker{reply: func(_ []string, _, stderr io.Writer) error {
		io.WriteString(stderr, "no such image\n")
		return errors.New("exit status 125")
	}}
	id := testImageID
	if _, err := newFacts(f, &id).Libraries(); err == nil || !strings.Contains(err.Error(), "no such image") {
		t.Errorf("err = %v", err)
	}
	id = "sha256:abc"
	f.calls = nil
	if _, err := newFacts(f, &id).Libraries(); err == nil || len(f.calls) != 0 {
		t.Errorf("bad image ID: %v, %d docker calls", err, len(f.calls))
	}
}

// The script itself, run by this machine's sh: the box runs the same one, and
// its ldconfig prints what the parser reads.
func TestImageFactsLibrariesScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if _, err := os.Stat("/sbin/ldconfig"); err != nil || runtime.GOOS != "linux" {
		t.Skip("no ldconfig")
	}
	id := testImageID
	f := &fakeDocker{}
	f.reply = func(argv []string, stdout, stderr io.Writer) error {
		i := slices.Index(argv, "-c")
		cmd := exec.CommandContext(context.Background(), sh, argv[i:]...)
		cmd.Env = []string{"PATH=/nonexistent"}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		return cmd.Run()
	}
	got, err := newFacts(f, &id).Libraries()
	if err != nil || !got["libc.so.6"] {
		t.Errorf("Libraries = %d names, %v; want libc.so.6 among them", len(got), err)
	}
}
