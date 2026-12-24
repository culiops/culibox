package boximage

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/extraca"
	"github.com/culiops/culibox/internal/library"
)

func TestHashIsStableAndShort(t *testing.T) {
	if Hash() != Hash() || len(Hash()) != 12 {
		t.Fatalf("Hash() = %q", Hash())
	}
}

// The CI workflow computes the label with
// `sha256sum docker/culibox/Dockerfile | cut -c1-12`; this is that computation.
func TestHashMatchesShellPipeline(t *testing.T) {
	b, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, dockerfile) {
		t.Fatal("the embedded dockerfile differs from Dockerfile on disk")
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:])[:12]; got != Hash() {
		t.Fatalf("sha256(Dockerfile)[:12] = %q, Hash() = %q", got, Hash())
	}
}

func TestContextTarHoldsDockerfileAndExtraCA(t *testing.T) {
	for _, extra := range [][]byte{nil, []byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n")} {
		b, err := contextTar(extra)
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(bytes.NewReader(b))
		got := map[string][]byte{}
		var order []string
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(tr)
			got[h.Name] = body
			order = append(order, h.Name)
		}
		if !slices.Equal(order, []string{"Dockerfile", "extra-ca.pem", "zshrc"}) {
			t.Fatalf("context entries = %v, want exactly Dockerfile, extra-ca.pem and zshrc", order)
		}
		if !bytes.Equal(got["Dockerfile"], dockerfile) {
			t.Fatal("tar body differs from the embedded Dockerfile")
		}
		if !bytes.Equal(got["zshrc"], zshrc) {
			t.Fatal("tar body differs from the embedded zshrc")
		}
		if !bytes.Equal(got["extra-ca.pem"], extra) {
			t.Fatalf("extra-ca.pem = %q, want %q (empty when off)", got["extra-ca.pem"], extra)
		}
	}
}

func fakeDocker(t *testing.T, script string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	bin := filepath.Join(dir, "docker")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + log + "\n" + script
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// A user's local node:* tag can be any arch (spike run 2): a plain build
// silently produced an emulated box. --pull and --platform are mandatory.
func TestBuildPinsPlatformPullsAndLabels(t *testing.T) {
	var argvs []string
	for _, extra := range [][]byte{nil, []byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n")} {
		bin, log := fakeDocker(t, `case "$*" in *"version"*) echo arm64;; *) cat >/dev/null;; esac`+"\n")
		err := Docker{Bin: bin, Args: []string{"--host", "unix:///s"}, ExtraCA: extra}.Build(context.Background(), []string{"culiops/agent-box:base"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(log)
		got := string(b)
		for _, want := range []string{"--host unix:///s build", "--pull", "--platform linux/arm64",
			"--label " + LabelHash + "=" + Hash(), "-t culiops/agent-box:base -"} {
			if !strings.Contains(got, want) {
				t.Fatalf("build argv missing %q: %s", want, got)
			}
		}
		argvs = append(argvs, got)
	}
	// Off means off: the CAs travel in the context tar, never in the argv.
	if argvs[0] != argvs[1] {
		t.Fatalf("build argv differs with ExtraCA:\noff: %s\non:  %s", argvs[0], argvs[1])
	}
}

// A failed build carries the end of docker's output, where the cause is; the
// full output still streams to w. Memory stays bounded: only the last 64 KiB is kept.
func TestBuildFailureCarriesOutputTail(t *testing.T) {
	bin, _ := fakeDocker(t, `case "$*" in *"version"*) echo arm64;; *)
cat >/dev/null
echo 'first line, long gone'
i=0; while [ $i -lt 3000 ]; do echo 'padding padding padding padding padding padding'; i=$((i+1)); done
echo 'curl: (60) SSL certificate problem: self-signed certificate in certificate chain' >&2
exit 3;; esac
`)
	var w bytes.Buffer
	err := Docker{Bin: bin}.Build(context.Background(), []string{"r:base"}, &w)
	var oe *OutputError
	if !errors.As(err, &oe) {
		t.Fatalf("want an *OutputError, got %T: %v", err, err)
	}
	if !strings.Contains(oe.Tail, "(60) SSL certificate problem") {
		t.Errorf("tail lacks the last line: %.200q", oe.Tail)
	}
	if strings.Contains(oe.Tail, "first line, long gone") {
		t.Error("tail kept output older than its 64 KiB window")
	}
	if len(oe.Tail) > 64<<10 {
		t.Errorf("tail is %d bytes, want at most 64 KiB", len(oe.Tail))
	}
	if !strings.Contains(w.String(), "first line, long gone") || !strings.Contains(w.String(), "(60) SSL") {
		t.Error("the full output must still stream to w")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Errorf("OutputError must unwrap to the exit error: %v", err)
	}
	if !strings.Contains(err.Error(), "docker build r:base") {
		t.Errorf("error wording lost its prefix: %v", err)
	}
}

func TestImageCheck(t *testing.T) {
	cases := []struct {
		s     ImageState
		fatal bool
		msg   string
	}{
		{ImageState{}, true, "box setup"},
		{ImageState{Present: true, Arch: "amd64", Hash: Hash()}, true, "amd64"},
		{ImageState{Present: true, Arch: "arm64", Hash: "old"}, false, "run `culibox box setup`"},
		{ImageState{Present: true, Arch: "arm64", Hash: Hash()}, false, ""},
	}
	for _, c := range cases {
		fatal, msg := c.s.Check("arm64")
		if fatal != c.fatal || !strings.Contains(msg, c.msg) || (c.msg == "" && msg != "") {
			t.Fatalf("%+v: got (%v, %q)", c.s, fatal, msg)
		}
	}
}

func TestInspectMissingImage(t *testing.T) {
	bin, _ := fakeDocker(t, "echo 'Error: No such image: x' >&2; exit 1\n")
	st, err := Docker{Bin: bin}.Inspect(context.Background(), "x")
	if err != nil || st.Present {
		t.Fatalf("missing image: %+v %v", st, err)
	}
}

// A CLI or context warning on stderr must not become part of the answer: read
// into the arch it made every darwin spawn fail as "wrong arch".
func TestInspectIgnoresAWarningOnStderr(t *testing.T) {
	bin, _ := fakeDocker(t, "echo 'WARNING: some context warning' >&2; echo 'arm64|"+Hash()+"'\n")
	st, err := Docker{Bin: bin}.Inspect(context.Background(), "x")
	if err != nil || !st.Present || st.Arch != "arm64" || st.Hash != Hash() {
		t.Fatalf("a stderr warning corrupted the answer: %+v %v", st, err)
	}
	if fatal, msg := st.Check("arm64"); fatal {
		t.Fatalf("a current image read as fatal: %s", msg)
	}
}

// Other failures stay errors and carry docker's stderr.
func TestInspectFailureIsAnError(t *testing.T) {
	bin, _ := fakeDocker(t, "echo 'Cannot connect to the Docker daemon' >&2; exit 1\n")
	if _, err := (Docker{Bin: bin}).Inspect(context.Background(), "x"); err == nil ||
		!strings.Contains(err.Error(), "Cannot connect") {
		t.Fatalf("want an error carrying stderr, got %v", err)
	}
}

// Every name goes on one build, so the dated tag and :base are the same image.
func TestBuildTagsEveryName(t *testing.T) {
	bin, log := fakeDocker(t, `case "$*" in *"version"*) echo arm64;; *) cat >/dev/null;; esac`+"\n")
	d := Docker{Bin: bin}
	if err := d.Build(context.Background(), []string{"r:2026-10-18", "r:base"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "-t r:2026-10-18 -t r:base -") {
		t.Fatalf("build argv: %s", b)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := d.Build(context.Background(), nil, io.Discard); err == nil {
		t.Fatal("a build with no tags must be an error")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("docker must not run for a build with no tags")
	}
}

func TestIsDated(t *testing.T) {
	digest := "x@sha256:" + strings.Repeat("a", 64)
	for ref, want := range map[string]bool{
		"culiops/agent-box:2026-10-18":    true,
		"culiops/agent-box:2026-10-18.2":  true,
		"reg:5000/a/b:2026-10-18":         true,
		"culiops/agent-box:base":          false,
		"culiops/agent-box:2026-10-18.10": false,
		"culiops/agent-box":               false,
		digest:                            false,
		"reg:5000/a":                      false,
	} {
		if got := IsDated(ref); got != want {
			t.Errorf("IsDated(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestRepo(t *testing.T) {
	for ref, want := range map[string]string{
		"reg:5000/a/b:base":            "reg:5000/a/b",
		"a/b":                          "a/b",
		"culiops/agent-box:2026-10-18": "culiops/agent-box",
	} {
		got, err := Repo(ref)
		if err != nil || got != want {
			t.Errorf("Repo(%q) = %q, %v; want %q", ref, got, err, want)
		}
	}
	if _, err := Repo("x@sha256:" + strings.Repeat("a", 64)); err == nil {
		t.Error("a digest ref has no repo+tag split; want an error")
	}
}

// presentScript answers `image inspect <ref>` as present for the listed refs
// and as missing for any other.
func presentScript(refs ...string) string {
	s := "last=\"\"; for a; do last=$a; done\ncase \"$last\" in\n"
	for _, r := range refs {
		s += "  " + r + ") echo 'arm64|x'; exit 0;;\n"
	}
	return s + "  *) echo 'Error: No such image: '$last >&2; exit 1;;\nesac\n"
}

func TestNextDatedTag(t *testing.T) {
	ny := time.FixedZone("EST", -5*3600)
	day := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	all := []string{"r:2026-10-18"}
	for _, n := range "23456789" {
		all = append(all, "r:2026-10-18."+string(n))
	}
	cases := []struct {
		name    string
		present []string
		now     time.Time
		want    string
		err     bool
	}{
		{"none exist", nil, day, "r:2026-10-18", false},
		{"base taken", []string{"r:2026-10-18"}, day, "r:2026-10-18.2", false},
		{"two taken", []string{"r:2026-10-18", "r:2026-10-18.2"}, day, "r:2026-10-18.3", false},
		{"all taken", all, day, "", true},
		{"UTC date, not local", nil, time.Date(2026, 10, 18, 23, 30, 0, 0, ny), "r:2026-10-19", false},
	}
	for _, c := range cases {
		bin, _ := fakeDocker(t, presentScript(c.present...))
		got, err := Docker{Bin: bin}.NextDatedTag(context.Background(), "r", c.now)
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%s: got %q, %v; want %q (err %v)", c.name, got, err, c.want, c.err)
		}
	}
}

func TestCheckForPinned(t *testing.T) {
	const pin, base = "culiops/agent-box:2026-10-18", "culiops/agent-box:base"
	fatal, msg := ImageState{}.CheckFor(pin, "arm64")
	if !fatal || !strings.Contains(msg, "never rebuilds or pulls") || !strings.Contains(msg, pin) {
		t.Fatalf("missing pin: (%v, %q)", fatal, msg)
	}
	stale := ImageState{Present: true, Arch: "arm64", Hash: "old"}
	fatal, msg = stale.CheckFor(pin, "arm64")
	if fatal || !strings.Contains(msg, "pinned to "+pin) {
		t.Fatalf("stale pin: (%v, %q)", fatal, msg)
	}
	if fatal, msg = stale.CheckFor(base, "arm64"); fatal || !strings.Contains(msg, "run `culibox box setup`") || strings.Contains(msg, "pinned") {
		t.Fatalf("stale unpinned: (%v, %q)", fatal, msg)
	}
	if fatal, _ = (ImageState{Present: true, Arch: "amd64", Hash: Hash()}).CheckFor(pin, "arm64"); !fatal {
		t.Fatal("a wrong-arch pin is still fatal")
	}
	if fatal, msg = (ImageState{Present: true, Arch: "arm64", Hash: Hash()}).CheckFor(pin, "arm64"); fatal || msg != "" {
		t.Fatalf("current pin: (%v, %q)", fatal, msg)
	}
}

// A tag the caller names as taken is skipped even when the daemon lacks it.
func TestNextDatedTagSkipsNamedTakenTags(t *testing.T) {
	bin, _ := fakeDocker(t, presentScript())
	now := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	got, err := Docker{Bin: bin}.NextDatedTag(context.Background(), "r", now, "r:2026-10-18", "r:2026-10-18.2")
	if err != nil || got != "r:2026-10-18.3" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// dockerfileInstructions joins backslash-continued lines into one instruction
// each and drops comment lines.
func dockerfileInstructions() []string {
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(string(dockerfile), "\n") {
		trimmed := strings.TrimSpace(line)
		if cur.Len() == 0 && (trimmed == "" || strings.HasPrefix(trimmed, "#")) {
			continue
		}
		if strings.HasSuffix(trimmed, "\\") {
			cur.WriteString(strings.TrimSuffix(trimmed, "\\"))
			cur.WriteString(" ")
			continue
		}
		cur.WriteString(trimmed)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func TestDockerfileVerifiesEveryDownload(t *testing.T) {
	// A download is a curl invocation (curl followed by an option), not the
	// word "curl" in an apt package list.
	curlCall := regexp.MustCompile(`\bcurl\s+-`)
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	downloads := 0
	for _, in := range dockerfileInstructions() {
		switch {
		case strings.HasPrefix(in, "RUN ") && curlCall.MatchString(in):
			downloads++
			if !strings.Contains(in, "sha256sum -c") {
				t.Errorf("download without sha256sum -c: %.120s", in)
			}
		case strings.HasPrefix(in, "ARG "):
			name, val, _ := strings.Cut(strings.TrimPrefix(in, "ARG "), "=")
			if strings.Contains(name, "SHA256") && !sha.MatchString(val) {
				t.Errorf("ARG %s is not a 64-hex sha256: %q", name, val)
			}
		}
	}
	if downloads < 19 {
		t.Errorf("found %d downloads, want at least 19 (aws, terraform, gh, go, abduco, kubectl, helm, kubeconform, stern, yq, shellcheck, tflint, tflint-ruleset-aws, jsonnet, tfenv, hashicorp key, mcp-grafana, duckdb, s5cmd)", downloads)
	}
	// The Sentry and Atlassian servers come from npm and PyPI, not curl: their
	// pins are checked in TestDockerfilePinsMCPServers. No uv is downloaded in
	// the image (it was only used offline to generate the Atlassian lock).
	if !regexp.MustCompile(`(?m)^RUN .*mcp-grafana`).MatchString(strings.Join(dockerfileInstructions(), "\n")) {
		t.Error("no download names mcp-grafana")
	}
}

func TestDockerfileGoMatchesGoMod(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^go\s+(\S+)\s*$`).FindSubmatch(mod)
	if m == nil {
		t.Fatal("no go directive in go.mod")
	}
	want := "ARG GO_VERSION=" + string(m[1])
	found := false
	for _, in := range dockerfileInstructions() {
		if in == want {
			found = true
		}
	}
	if !found {
		t.Errorf("Dockerfile has no %q (go.mod and the image toolchain must agree)", want)
	}
}

// codebase-memory-mcp left the image (founder 2026-11-06: unused, ~293 MB;
// 4 of 209 box sessions since 2026-10-23 called it). Nothing may install,
// declare or pin it again by accident.
func TestDockerfileShipsNoCodebaseMemory(t *testing.T) {
	for _, in := range dockerfileInstructions() {
		if strings.Contains(in, "codebase-memory") || strings.Contains(in, "CBM_") {
			t.Errorf("instruction still names codebase-memory: %.120s", in)
		}
	}
	_, servers := mcpServersFromDockerfile(t)
	if _, ok := servers["codebase-memory"]; ok {
		t.Error("mcp.json still declares codebase-memory")
	}
}

// Each value must be an ENV instruction of its own, not text anywhere in the
// file: a comment naming GOTOOLCHAIN=local must not keep this green after the
// ENV line itself is deleted. GOFLAGS=-modcacherw keeps Go's module cache
// writable, so the box home stays deletable and box-state reclaim works.
func TestDockerfileSetsGoEnvUnderHome(t *testing.T) {
	env := map[string]bool{}
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "ENV ") {
			env[strings.TrimPrefix(in, "ENV ")] = true
		}
	}
	for _, want := range []string{
		"GOPATH=/home/agent/go",
		"GOMODCACHE=/home/agent/go/pkg/mod",
		"GOCACHE=/home/agent/.cache/go-build",
		"GOTMPDIR=/home/agent/.cache/go-tmp",
		"GOTOOLCHAIN=local",
		"GOFLAGS=-modcacherw",
		"PATH=/usr/local/go/bin:/home/agent/go/bin:$PATH",
	} {
		if !env[want] {
			t.Errorf("Dockerfile has no instruction ENV %s", want)
		}
	}
}

// #430: CuliBox runs the egress probe and the loopback check with the box's node
// by the absolute path box.InBoxNode (/usr/local/bin/node, where the node base
// image puts it), so the agent-writable ~/go/bin on the box PATH cannot supply
// a fake. The final stage must leave that file as the base image shipped it:
// nothing moves, replaces or links over it, by file name or into its folder.
//
// This guard is an availability check, not the security control: a box that lost
// its node would refuse every start, which is loud and safe. What stops an agent
// from replacing the file is the read-only root filesystem, root ownership of
// /usr/local/bin and the non-root --user the box runs as.
func TestDockerfileFinalStageLeavesTheBaseNodeAlone(t *testing.T) {
	final := stageInstructions(t, regexp.MustCompile(`^FROM node:24-bookworm-slim@sha256:[0-9a-f]{64}$`))
	// A copy, move, link or install of something called node into the folder,
	// without the file name: `cp /x/node /usr/local/bin/`, `COPY node /usr/local/bin/`.
	intoDir := regexp.MustCompile(`(?:\b(?:cp|mv|ln|install)\b|^(?:COPY|ADD)\b)[^;&|]*[/\s]node\s+(?:[^;&|]*\s)?/usr/local/bin/?(?:\s|;|&|\||$)`)
	for _, in := range final {
		if strings.Contains(in, "/usr/local/bin/node") && !strings.Contains(in, "/usr/local/bin/nodejs") {
			t.Errorf("the final stage touches the base image's /usr/local/bin/node, which the egress probe runs by that path: %s", in)
		}
		if intoDir.MatchString(in) {
			t.Errorf("the final stage puts a node into /usr/local/bin, over the one the egress probe runs by that path: %s", in)
		}
	}
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"RUN cp /tmp/node /usr/local/bin/", true},
		{"RUN set -eux; mv /opt/x/node /usr/local/bin", true},
		{"COPY node /usr/local/bin/", true},
		{"RUN ln -sf /opt/node/bin/node /usr/local/bin/", true},
		{"RUN cp /tmp/terraform /usr/local/bin/", false},
		{"RUN cp /tmp/node_modules.tgz /usr/local/bin/", false},
		{"COPY nodejs-helper.js /usr/local/bin/", false},
	} {
		if got := intoDir.MatchString(c.in); got != c.want {
			t.Errorf("directory-form guard on %q = %v, want %v", c.in, got, c.want)
		}
	}
}

// #430: the entrypoint runs at every box start, before the egress probe, and the
// box PATH has the agent-writable ~/go/bin ahead of /usr/bin. Its own helpers
// (mkdir, rm, ln, find, cp, cat, cmp, readlink) must come from a fixed PATH, so a
// program planted there by an earlier session cannot run at the next start. The
// session keeps its PATH: docker exec takes its environment from the container
// config, not from the entrypoint, and the entrypoint puts PATH back before it
// hands over to the command, so `docker run image <tool>` finds tools as before.
func TestDockerfileEntrypointRunsItsHelpersFromAFixedPath(t *testing.T) {
	entry := renderRun(t, "/usr/local/bin/agent-box-entrypoint")
	b, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	const fixed = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin; export PATH"
	if len(lines) < 3 || lines[0] != "#!/bin/sh" || !strings.HasPrefix(lines[1], "_box_path=$PATH; ") || !strings.HasSuffix(lines[1], fixed) {
		t.Fatalf("the entrypoint does not start by saving PATH and fixing it to %q: %q", fixed, lines[:min(len(lines), 3)])
	}
	if i := slices.Index(lines, `PATH=$_box_path; export PATH; unset _box_path`); i < 0 || i+1 >= len(lines) || lines[i+1] != `exec "$@"` {
		t.Errorf("the entrypoint does not put PATH back on the line right before `exec \"$@\"`: %q", lines[max(0, len(lines)-4):])
	}

	// Behaviour: plant a program for each helper, run it with that dir first on
	// PATH, and nothing planted may run; the command still sees the original PATH.
	plant := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	for _, h := range []string{"mkdir", "rm", "ln", "find", "cp", "cat", "cmp", "readlink", "sleep"} {
		script := "#!/bin/sh\necho " + h + " >> " + marker + "\nexit 1\n"
		if err := os.WriteFile(filepath.Join(plant, h), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	orig := plant + ":/usr/bin:/bin"
	c := exec.Command("sh", entry, "/bin/sh", "-c", `printf %s "$PATH"`)
	c.Env = []string{"HOME=" + home, "PATH=" + orig, "GOTMPDIR=" + filepath.Join(home, "gotmp"),
		"TFENV_CONFIG_DIR=" + filepath.Join(home, "tfenv")}
	// Stdout only: with no /opt/tfenv (a host, a Mac, CI) the entrypoint says on
	// stderr that tfenv checks are not armed, which is not what is under test.
	var stdout, stderr strings.Builder
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		t.Fatalf("entrypoint: %v: stdout %q stderr %q", err, stdout.String(), stderr.String())
	}
	if stdout.String() != orig {
		t.Errorf("the command ran with PATH %q, want the original %q (stderr %q)", stdout.String(), orig, stderr.String())
	}
	if m, _ := os.ReadFile(marker); len(m) > 0 {
		t.Errorf("planted programs ran at box start: %q", m)
	}
}

// go test -race needs cgo, and cgo needs a C compiler (#353). The abduco-build
// stage installs gcc too, so only the final stage counts. With gcc on PATH Go
// would turn cgo on for every build in a box; the image pins it off so builds
// stay static, as they were with no compiler, and a race run asks for it.
func TestDockerfileFinalStageHasCCompilerWithCgoOff(t *testing.T) {
	final := stageInstructions(t, regexp.MustCompile(`^FROM node:24-bookworm-slim@sha256:[0-9a-f]{64}$`))
	var apt, cgoOff bool
	for _, in := range final {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "apt-get install") &&
			regexp.MustCompile(`\sgcc(\s|$)`).MatchString(in) && regexp.MustCompile(`\slibc6-dev(\s|$)`).MatchString(in) {
			apt = true
			if !strings.Contains(in, "rm -rf /var/lib/apt/lists/*") {
				t.Errorf("C compiler block leaves the apt lists in the image: %s", in)
			}
		}
		if in == "ENV CGO_ENABLED=0" {
			cgoOff = true
		}
	}
	if !apt {
		t.Error("the final stage has no RUN apt-get install naming gcc and libc6-dev")
	}
	if !cgoOff {
		t.Error("the final stage has no ENV CGO_ENABLED=0")
	}
}

// The host bind-mounts its out dir at box.PlaywrightOutBox so the boxed
// Playwright MCP's screenshots reach the host. If the image's --output-dir ever
// drifts from that path, the browser keeps writing inside the box and the UI
// silently finds nothing.
func TestDockerfilePlaywrightOutputDirMatchesTheHostMount(t *testing.T) {
	want := `"--output-dir","` + box.PlaywrightOutBox + `"`
	if !strings.Contains(string(dockerfile), want) {
		t.Errorf("Dockerfile mcp.json lacks %s (box.PlaywrightOutBox)", want)
	}
}

// scripts/lint.sh maps eslint's report back to source files with python3, so a
// box without it cannot pass scripts/test.sh (measured in the A2b integration
// run: "python3: not found", rc 127). It is installed in its own block.
func TestDockerfileInstallsPython3InItsOwnBlock(t *testing.T) {
	df := string(dockerfile)
	i := strings.Index(df, "# --- python3 ---")
	if i < 0 {
		t.Fatal("Dockerfile has no '# --- python3 ---' block")
	}
	block := df[i:]
	if j := strings.Index(block[1:], "\n# --- "); j >= 0 {
		block = block[:j+1]
	}
	if !strings.Contains(block, "apt-get install -y --no-install-recommends python3") {
		t.Errorf("python3 block does not install python3:\n%s", block)
	}
	if !strings.Contains(block, "rm -rf /var/lib/apt/lists/*") {
		t.Errorf("python3 block leaves the apt lists in the image:\n%s", block)
	}
	// mcp-atlassian runs from a venv, and bookworm's python3 cannot make one without this.
	if !regexp.MustCompile(`\spython3-venv(\s|$)`).MatchString(block) {
		t.Errorf("python3 block does not install python3-venv:\n%s", block)
	}
}

// mcpServersFromDockerfile parses the one JSON document the image's
// /etc/agent-box/mcp.json printf writes.
func mcpServersFromDockerfile(t *testing.T) (string, map[string]map[string]any) {
	t.Helper()
	var line string
	for _, in := range dockerfileInstructions() {
		if strings.Contains(in, "printf") && strings.Contains(in, "/etc/agent-box/mcp.json") {
			line = in
		}
	}
	if line == "" {
		t.Fatal("no printf writing /etc/agent-box/mcp.json")
	}
	i, j := strings.Index(line, "'{"), strings.LastIndex(line, "}'")
	if i < 0 || j < i {
		t.Fatalf("no quoted JSON in %q", line)
	}
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(line[i+1:j+1]), &doc); err != nil {
		t.Fatalf("mcp.json payload is not JSON: %v", err)
	}
	return line, doc.MCPServers
}

func TestDockerfilePinsPlaywrightMCPVersion(t *testing.T) {
	df := string(dockerfile)
	if !strings.Contains(df, "\nARG PLAYWRIGHT_MCP_VERSION=0.0.83\n") {
		t.Error("Dockerfile does not pin ARG PLAYWRIGHT_MCP_VERSION=0.0.83")
	}
	found := false
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "npm install -g @playwright/mcp@${PLAYWRIGHT_MCP_VERSION}") {
			found = true
		}
	}
	if !found {
		t.Error("no RUN installs @playwright/mcp@${PLAYWRIGHT_MCP_VERSION}")
	}
}

func TestDockerfileDeclaresPlaywright(t *testing.T) {
	line, servers := mcpServersFromDockerfile(t)
	pw, ok := servers["playwright"]
	if !ok {
		t.Fatal("mcp.json has no playwright server")
	}
	if pw["command"] != "/usr/local/bin/playwright-mcp" {
		t.Errorf("playwright command = %v", pw["command"])
	}
	var args []string
	for _, a := range pw["args"].([]any) {
		s, _ := a.(string)
		// No home directory of a real host may leak into the image config: any /home/<x>/ other
		// than the box user's, and any macOS /Users/ path.
		for _, rest := range strings.Split(s, "/home/")[1:] {
			if user, _, _ := strings.Cut(rest, "/"); user != "agent" {
				t.Errorf("playwright arg %q names a host home", s)
				break
			}
		}
		if strings.Contains(s, "/Users/") {
			t.Errorf("playwright arg %q names a macOS host home", s)
		}
		args = append(args, s)
	}
	has := func(flag, val string) bool {
		for i, a := range args {
			if a == flag && (val == "" || (i+1 < len(args) && args[i+1] == val)) {
				return true
			}
		}
		return false
	}
	for _, w := range [][2]string{
		{"--headless", ""}, {"--isolated", ""},
		{"--output-dir", "/tmp/playwright-mcp"},
		{"--browser", "chromium"},
		{"--executable-path", "/usr/bin/chromium"},
	} {
		if !has(w[0], w[1]) {
			t.Errorf("playwright args %v lack %s %s", args, w[0], w[1])
		}
	}
	// The server is checked at build time, not just written.
	if !strings.Contains(line, `jq -e '.mcpServers["playwright"].command'`) {
		t.Error("mcp.json RUN has no jq -e check for playwright")
	}
}

func TestDockerfileInstallsBrowserInItsOwnBlock(t *testing.T) {
	df := string(dockerfile)
	i := strings.Index(df, "# --- Playwright MCP + Chromium ---")
	if i < 0 {
		t.Fatal("Dockerfile has no '# --- Playwright MCP + Chromium ---' block")
	}
	block := df[i:]
	if j := strings.Index(block[1:], "\n# --- "); j >= 0 {
		block = block[:j+1]
	}
	for _, want := range []string{
		"apt-get install -y --no-install-recommends chromium",
		"rm -rf /var/lib/apt/lists/*",
		"npm install -g @playwright/mcp@${PLAYWRIGHT_MCP_VERSION}",
		"chromium --version",
		`playwright-mcp --version | grep -q "${PLAYWRIGHT_MCP_VERSION}"`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("browser block lacks %q:\n%s", want, block)
		}
	}
	// Debian's browser was chosen: no bundled-browser download or path.
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "ENV ") && strings.Contains(in, "PLAYWRIGHT_BROWSERS_PATH") {
			t.Error("Dockerfile sets PLAYWRIGHT_BROWSERS_PATH, but the Debian chromium is the chosen browser")
		}
	}
}

// The browser must run as the box's own user, not only as root at build time.
func TestDockerfileChecksBrowserAsAgent(t *testing.T) {
	user := ""
	ok := false
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "USER ") {
			user = strings.TrimPrefix(in, "USER ")
		}
		if user == "agent" && strings.HasPrefix(in, "RUN ") && strings.Contains(in, "chromium --version") {
			ok = true
		}
	}
	if !ok {
		t.Error("no RUN after USER agent asserts chromium --version")
	}
}

func TestIsRemote(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for _, c := range []struct {
		ref  string
		want bool
	}{
		{"ghcr.io/culiops/agent-box" + digest, true},
		{"culiops/agent-box" + digest, true}, // a digest is never buildable
		{"ghcr.io/culiops/agent-box:base", true},
		{"ghcr.io/culiops/agent-box:2026-10-20-abc1234", true},
		{"localhost/x:1", true},
		{"registry:5000/x:1", true},
		{"culiops/agent-box:base", false},
		{"culiops/agent-box:2026-10-18", false},
		{"agent-box", false},
		{"", false},
	} {
		if got := IsRemote(c.ref); got != c.want {
			t.Errorf("IsRemote(%q) = %v, want %v", c.ref, got, c.want)
		}
	}
}

// A pulled box must be the daemon's own architecture: an index digest on an
// arm64 daemon otherwise runs whatever docker picks, silently emulated.
func TestPullPinsPlatform(t *testing.T) {
	ref := "ghcr.io/culiops/agent-box@sha256:" + strings.Repeat("a", 64)
	bin, log := fakeDocker(t, "echo pulling\n")
	var out bytes.Buffer
	d := Docker{Bin: bin, Args: []string{"--host", "unix:///s"}}
	if err := d.Pull(context.Background(), ref, "arm64", &out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if want := "--host unix:///s pull --platform linux/arm64 ghcr.io/culiops/agent-box@sha256:"; !strings.Contains(string(b), want) {
		t.Fatalf("pull argv missing %q: %s", want, b)
	}
	if !strings.Contains(out.String(), "pulling") {
		t.Fatalf("docker output did not reach the writer: %q", out.String())
	}

	bad, _ := fakeDocker(t, "echo 'manifest unknown' >&2; exit 1\n")
	err := Docker{Bin: bad}.Pull(context.Background(), ref, "arm64", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("want an error carrying docker's stderr, got %v", err)
	}
}

// os/exec copies two distinct writers from two goroutines; a bytes.Buffer is
// not safe for that, so Pull must hand it one stream. Meaningful under -race.
func TestPullWritesTheWriterFromOneGoroutine(t *testing.T) {
	ref := "ghcr.io/culiops/agent-box@sha256:" + strings.Repeat("a", 64)
	bin, _ := fakeDocker(t, "i=0; while [ $i -lt 200 ]; do echo out$i; echo err$i >&2; i=$((i+1)); done; exit 1\n")
	var out bytes.Buffer
	err := Docker{Bin: bin}.Pull(context.Background(), ref, "arm64", &out)
	if err == nil || !strings.Contains(err.Error(), "err199") {
		t.Fatalf("want an error carrying docker's stderr, got %v", err)
	}
	if !strings.Contains(out.String(), "out199") || !strings.Contains(out.String(), "err199") {
		t.Fatalf("both streams should reach the writer: %q", out.String())
	}
}

func TestCheckForRemote(t *testing.T) {
	ref := "ghcr.io/culiops/agent-box@sha256:" + strings.Repeat("a", 64)
	cases := []struct {
		name  string
		s     ImageState
		fatal bool
		has   []string
		exact string // checked only when set
	}{
		{"missing", ImageState{}, true, []string{"culibox box setup", "pull"}, ""},
		{"wrong arch", ImageState{Present: true, Arch: "amd64", Hash: Hash()}, true, []string{"amd64", "arm64"}, ""},
		{"stale", ImageState{Present: true, Arch: "arm64", Hash: "0123456789ab"}, false, nil,
			"this image was built from an older Dockerfile; pull a newer digest from ghcr"},
		{"current", ImageState{Present: true, Arch: "arm64", Hash: Hash()}, false, nil, ""},
	}
	for _, c := range cases {
		fatal, msg := c.s.CheckFor(ref, "arm64")
		if fatal != c.fatal {
			t.Errorf("%s: fatal = %v, want %v (%s)", c.name, fatal, c.fatal, msg)
		}
		for _, w := range c.has {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: msg %q lacks %q", c.name, msg, w)
			}
		}
		if c.name == "stale" || c.name == "current" {
			want := c.exact
			if msg != want {
				t.Errorf("%s: msg = %q, want %q", c.name, msg, want)
			}
		}
		if strings.Contains(msg, "-rebuild") {
			t.Errorf("%s: a remote image is never rebuilt, msg %q", c.name, msg)
		}
	}
}

// The base is pinned by digest, so a rebuild cannot silently follow a moved
// tag. Every stage carries the same digest; bumping it is a manual edit.
func TestDockerfilePinsBaseByDigest(t *testing.T) {
	from := regexp.MustCompile(`^FROM node:24-bookworm-slim@sha256:([0-9a-f]{64})( AS \S+)?$`)
	digest, n := "", 0
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "FROM ") {
			continue
		}
		n++
		m := from.FindStringSubmatch(in)
		if m == nil {
			t.Errorf("FROM is not node:24-bookworm-slim pinned by sha256 digest: %q", in)
			continue
		}
		if digest == "" {
			digest = m[1]
		} else if m[1] != digest {
			t.Errorf("FROM digests differ: %s vs %s", digest, m[1])
		}
	}
	if n == 0 {
		t.Fatal("no FROM instruction found")
	}
}

// toolBatch is the SRE/k8s batch: every tool has a version ARG, both per-arch
// sums, and a RUN whose version check greps the pinned version.
var toolBatch = []struct{ arg, check string }{
	{"KUBECTL", "kubectl version --client"},
	{"HELM", "helm version"},
	{"KUBECONFORM", "kubeconform -v"},
	{"STERN", "stern --version"},
	{"YQ", "yq --version"},
	{"SHELLCHECK", "shellcheck --version"},
	{"TFLINT", "tflint --version"},
	{"TFLINT_RULESET_AWS", "tflint --config /etc/agent-box/tflint.hcl --version"},
	{"JSONNET", "jsonnet --version"},
	{"JSONNET", "jsonnetfmt --version"},
	{"GRAFANA_MCP", "mcp-grafana --version"},
	{"DUCKDB", "duckdb --version"},
	{"S5CMD", "s5cmd version"},
}

func TestDockerfileInstallsToolBatch(t *testing.T) {
	df := string(dockerfile)
	seen := map[string]bool{}
	for _, tb := range toolBatch {
		if !seen[tb.arg] {
			seen[tb.arg] = true
			for _, suffix := range []string{"_VERSION=", "_SHA256_AMD64=", "_SHA256_ARM64="} {
				if !strings.Contains(df, "\nARG "+tb.arg+suffix) {
					t.Errorf("Dockerfile has no ARG %s%s", tb.arg, suffix)
				}
			}
		}
		grep := regexp.MustCompile(regexp.QuoteMeta(tb.check) + `\s*\|\s*grep -q "[^"]*\$\{` + tb.arg + `_VERSION\}`)
		found := false
		for _, in := range dockerfileInstructions() {
			if strings.HasPrefix(in, "RUN ") && grep.MatchString(in) {
				found = true
			}
		}
		if !found {
			t.Errorf("no RUN checks %q and greps ${%s_VERSION}", tb.check, tb.arg)
		}
	}
}

func TestDockerfileAptExtras(t *testing.T) {
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN ") || !strings.Contains(in, "apt-get install") {
			continue
		}
		ok := true
		for _, pkg := range []string{"make", "openssl", "dnsutils", "netcat-openbsd", "python3-pytest"} {
			if !regexp.MustCompile(`\s` + pkg + `(\s|$)`).MatchString(in) {
				ok = false
			}
		}
		if ok {
			if !strings.Contains(in, "rm -rf /var/lib/apt/lists/*") {
				t.Errorf("apt extras block leaves the apt lists in the image: %s", in)
			}
			return
		}
	}
	t.Error("no single RUN apt-get install names make, openssl, dnsutils, netcat-openbsd and python3-pytest")
}

// Pins that move often sit after the marker so a bump rebuilds only the tail;
// the heavy, rarely bumped toolchains sit before it.
func TestDockerfileFrequentPinsLast(t *testing.T) {
	df := string(dockerfile)
	const marker = "# === frequently bumped pins (keep last) ==="
	if strings.Count(df, marker) != 1 {
		t.Fatalf("want exactly one %q", marker)
	}
	m := strings.Index(df, marker)
	chromium := strings.Index(df, "apt-get install -y --no-install-recommends chromium")
	if chromium < 0 || m < chromium {
		t.Error("the marker must come after the chromium/playwright RUN")
	}
	var after []string
	for _, tb := range toolBatch {
		for _, suffix := range []string{"_VERSION=", "_SHA256_AMD64=", "_SHA256_ARM64="} {
			after = append(after, tb.arg+suffix)
		}
	}
	after = append(after, "TFENV_VERSION=", "TFENV_SHA256=", "SENTRY_MCP_VERSION=", "MCP_ATLASSIAN_VERSION=")
	for _, line := range strings.Split(df, "\n") {
		if strings.HasPrefix(line, "ARG GH_") {
			after = append(after, strings.SplitAfter(strings.TrimPrefix(line, "ARG "), "=")[0])
		}
	}
	for _, a := range after {
		i := strings.Index(df, "\nARG "+a)
		if i < 0 {
			t.Errorf("no ARG %s", a)
		} else if i < m {
			t.Errorf("ARG %s is before the marker", a)
		}
	}
	for _, a := range []string{"GO_VERSION=", "AWSCLI_VERSION=", "PLAYWRIGHT_MCP_VERSION="} {
		i := strings.Index(df, "\nARG "+a)
		if i < 0 || i > m {
			t.Errorf("ARG %s must be before the marker", a)
		}
	}
}

// tflint's AWS ruleset is baked in; the box home is a bind mount, so the
// per-home config and plugin link are made by the entrypoint. No env override
// is set: both outrank a repo's own config or init path.
func TestDockerfileTflintAWSDefaultIsAHomeFallback(t *testing.T) {
	df := string(dockerfile)
	for _, banned := range []string{"TFLINT_CONFIG_FILE", "TFLINT_PLUGIN_DIR"} {
		if strings.Contains(df, banned) {
			t.Errorf("Dockerfile mentions %s, which outranks a repo's own tflint setup", banned)
		}
	}
	var hcl, entry string
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "> /etc/agent-box/tflint.hcl") {
			hcl = in
		}
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "> /usr/local/bin/agent-box-entrypoint") {
			entry = in
		}
	}
	if hcl == "" {
		t.Fatal("no RUN writes /etc/agent-box/tflint.hcl")
	}
	for _, want := range []string{`plugin "aws"`, `enabled = true`, `version = "%s"`,
		`"${TFLINT_RULESET_AWS_VERSION}"`, `source = "github.com/terraform-linters/tflint-ruleset-aws"`} {
		if !strings.Contains(hcl, want) {
			t.Errorf("tflint.hcl RUN lacks %s: %s", want, hcl)
		}
	}
	if entry == "" {
		t.Fatal("no RUN writes the entrypoint")
	}
	for _, want := range []string{
		// a regular file is the user's own; absent or any symlink (dangling too) is re-pointed
		`if [ ! -e "$HOME/.tflint.hcl" ] || [ -L "$HOME/.tflint.hcl" ]; then rm -f "$HOME/.tflint.hcl"; ln -s /etc/agent-box/tflint.hcl "$HOME/.tflint.hcl"; fi`,
		`find "$HOME/.tflint.d/plugins" -xtype l -delete`,
		`$HOME/.tflint.d/plugins/`,
		`[ -e "$d" ] ||`,
		`ln -s "$p" "$d"`,
		`/opt/tflint/plugins/github.com/terraform-linters/tflint-ruleset-aws/`,
	} {
		if !strings.Contains(entry, want) {
			t.Errorf("entrypoint lacks %s: %s", want, entry)
		}
	}
	if !strings.Contains(df, "/opt/tflint/plugins/github.com/terraform-linters/tflint-ruleset-aws/${TFLINT_RULESET_AWS_VERSION}") {
		t.Error("the plugin is not baked at /opt/tflint/plugins/<source>/<version>")
	}
}

// The label links the public ghcr package to this repository.
func TestDockerfileSourceLabel(t *testing.T) {
	df := string(dockerfile)
	const label = `LABEL org.opencontainers.image.source="https://github.com/culiops/culibox"`
	i := strings.Index(df, label)
	if i < 0 {
		t.Fatalf("Dockerfile lacks %s", label)
	}
	if last := strings.LastIndex(df, "\nFROM "); i < last {
		t.Error("the source label must be in the final stage")
	}
}

// Claude Code is the most often bumped pin (npm stable moves weekly). As the
// last download, a bump rebuilds only its own ~294 MB layer and the tiny checks
// after it; first in the tail it rebuilt ~1.2 GB (measured 2026-11-06: 29 of 51
// CI steps). No version-pinned tool may come after it.
func TestDockerfileClaudeCodeIsTheLastPin(t *testing.T) {
	df := string(dockerfile)
	cc := strings.Index(df, "\nARG CLAUDE_CODE_VERSION=")
	if cc < 0 {
		t.Fatal("no ARG CLAUDE_CODE_VERSION")
	}
	if m := regexp.MustCompile(`\nARG [A-Z0-9_]+_(VERSION|SHA256[A-Z0-9_]*)=`).FindAllStringIndex(df[cc+1:], -1); len(m) > 0 {
		t.Errorf("a version or sum ARG comes after CLAUDE_CODE_VERSION: %q", df[cc+1+m[0][0]:cc+1+m[0][1]])
	}
	install, user := strings.Index(df, "npm install -g @anthropic-ai/claude-code@"), strings.Index(df, "\nUSER agent")
	if install < cc || user < 0 || install > user {
		t.Error("claude-code must install after its ARG and before USER agent (npm -g runs as root)")
	}
}

// doctor and Settings read the Claude Code version back from the image label, so
// the label must name the same ARG the install pins, in the final stage, and be
// the file's last instruction: it moves no layer and invalidates nothing above it.
func TestDockerfileLabelsClaudeCode(t *testing.T) {
	df := string(dockerfile)
	const label = `LABEL io.culiops.agent-box.claude-code="${CLAUDE_CODE_VERSION}"`
	if LabelClaudeCode != "io.culiops.agent-box.claude-code" {
		t.Errorf("LabelClaudeCode = %q", LabelClaudeCode)
	}
	final := df[strings.LastIndex(df, "\nFROM ")+1:]
	var labels []string
	for _, line := range strings.Split(final, "\n") {
		if strings.HasPrefix(line, "LABEL "+LabelClaudeCode+"=") {
			labels = append(labels, line)
		}
	}
	if len(labels) != 1 || labels[0] != label {
		t.Fatalf("want exactly one %q in the final stage, got %q", label, labels)
	}
	arg := strings.Index(final, "\nARG CLAUDE_CODE_VERSION=")
	if arg < 0 {
		t.Fatal("no ARG CLAUDE_CODE_VERSION in the final stage")
	}
	if strings.Index(final, label) < arg {
		t.Error("the LABEL comes before ARG CLAUDE_CODE_VERSION")
	}
	if ins := dockerfileInstructions(); ins[len(ins)-1] != label {
		t.Errorf("the LABEL must be the file's last instruction, got %q", ins[len(ins)-1])
	}
}

// stageInstructions returns the instructions of the stage whose FROM line
// matches header, up to (not including) the next FROM.
func stageInstructions(t *testing.T, header *regexp.Regexp) []string {
	t.Helper()
	var out []string
	in := false
	for _, ins := range dockerfileInstructions() {
		if strings.HasPrefix(ins, "FROM ") {
			if in {
				break
			}
			in = header.MatchString(ins)
			continue
		}
		if in {
			out = append(out, ins)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no stage matching %v", header)
	}
	return out
}

const hashicorpKeyFpr = "C874011F0AB405110D02105534365D9472D7468F"

// tfenv only checks HashiCorp's signature when a use-gpgv file says so, and then
// against the keyring file in its own tree. The key is fetched in a builder
// stage, pinned by sha256 AND by fingerprint, and replaces tfenv's bundled
// (expired) keyring.
func TestDockerfileTfenvVerifiesSignatures(t *testing.T) {
	stage := strings.Join(stageInstructions(t, regexp.MustCompile(`^FROM node:24-bookworm-slim@sha256:[0-9a-f]{64} AS hashicorp-key$`)), "\n")
	for _, want := range []string{
		"ARG HASHICORP_PGP_FPR=" + hashicorpKeyFpr,
		"ARG HASHICORP_PGP_SHA256=",
		"https://www.hashicorp.com/.well-known/pgp-key.txt",
		"sha256sum -c",
		"gpg --show-keys --with-colons",
		`"${HASHICORP_PGP_FPR}"`,
		"gpg --dearmor",
		"/out/hashicorp-keys.pgp",
	} {
		if !strings.Contains(stage, want) {
			t.Errorf("hashicorp-key stage lacks %q", want)
		}
	}
	// gnupg is for the builder only.
	final := dockerfileInstructions()
	copyAt, extractAt, gpgvAt := -1, -1, -1
	for i, in := range final {
		switch {
		case strings.HasPrefix(in, "COPY --from=hashicorp-key") && strings.Contains(in, "/out/hashicorp-keys.pgp /opt/tfenv/share/hashicorp-keys.pgp"):
			copyAt = i
		case strings.HasPrefix(in, "RUN ") && strings.Contains(in, "/opt/tfenv") && strings.Contains(in, "--strip-components=1"):
			extractAt = i
		case strings.HasPrefix(in, "RUN ") && strings.Contains(in, "> /opt/tfenv/use-gpgv"):
			gpgvAt = i
			if !strings.Contains(in, "trust-tfenv: yes") {
				t.Errorf("use-gpgv must say \"trust-tfenv: yes\": %.200s", in)
			}
			if !strings.Contains(in, "chown root:root /opt/tfenv/use-gpgv") || !strings.Contains(in, "chmod 0644 /opt/tfenv/use-gpgv") {
				t.Errorf("/opt/tfenv/use-gpgv must be root-owned 0644")
			}
		}
	}
	if copyAt < 0 {
		t.Fatal("final stage does not COPY --from=hashicorp-key the keyring over /opt/tfenv/share/hashicorp-keys.pgp")
	}
	if extractAt < 0 || copyAt < extractAt {
		t.Error("the keyring COPY must come after the tfenv tarball is extracted, or the extract overwrites it")
	}
	if gpgvAt < 0 {
		t.Error("no RUN writes /opt/tfenv/use-gpgv")
	}
	for _, in := range final {
		// use-gnupg takes precedence over use-gpgv in tfenv: only the entrypoint's
		// rm -f may mention it.
		if strings.Contains(in, "use-gnupg") && !strings.Contains(in, `rm -f "$TFENV_CONFIG_DIR/use-gnupg"`) {
			t.Errorf("use-gnupg must only ever be removed: %.120s", in)
		}
	}
}

// Boxes run --read-only: the only writable places are /tmp, the workspace and
// the box home. tfenv state therefore lives in the home, seeded by the
// entrypoint from root-owned defaults under /opt/tfenv. The default version is a
// file, never TFENV_TERRAFORM_VERSION, which outranks a repo's .terraform-version.
func TestDockerfileTfenvDefaultIsAFileNotEnv(t *testing.T) {
	df := string(dockerfile)
	for _, in := range dockerfileInstructions() {
		if strings.Contains(in, "TFENV_TERRAFORM_VERSION") {
			t.Errorf("Dockerfile sets TFENV_TERRAFORM_VERSION, which overrides a repo's .terraform-version: %.120s", in)
		}
		if strings.Contains(in, "/var/lib/tfenv") {
			t.Errorf("no tfenv state in the (read-only) image layer: %.120s", in)
		}
	}
	if !strings.Contains(df, "\nENV TFENV_CONFIG_DIR=/home/agent/.tfenv\n") {
		t.Error("ENV TFENV_CONFIG_DIR must be under the writable box home (/home/agent/.tfenv)")
	}
	if !strings.Contains(df, "\nENV TFENV_ROOT=/opt/tfenv\n") {
		t.Error("ENV TFENV_ROOT=/opt/tfenv is not set")
	}
	// The effective PATH is the LAST ENV PATH= line; it must put the tfenv shim
	// ahead of /usr/local/bin/terraform.
	last := ""
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "ENV PATH=") {
			last = in
		}
	}
	if !strings.HasPrefix(last, "ENV PATH=/opt/tfenv/bin:") {
		t.Errorf("the final ENV PATH must start with /opt/tfenv/bin:, got %q", last)
	}
	var block string
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "/opt/tfenv/default-version") && !strings.Contains(in, "agent-box-entrypoint &&") {
			block = in
		}
	}
	for _, want := range []string{
		`echo "${TERRAFORM_VERSION}" > /opt/tfenv/default-version`,
		"chmod 0644 /opt/tfenv/use-gpgv /opt/tfenv/default-version",
		// the build-time proof: the REAL entrypoint seeds a throwaway dir, then the shim runs
		"TFENV_CONFIG_DIR=/tmp/tfenv-check /usr/local/bin/agent-box-entrypoint true",
		`TFENV_CONFIG_DIR=/tmp/tfenv-check terraform version | grep -q "v${TERRAFORM_VERSION}"`,
		"rm -rf /tmp/tfenv-check",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("tfenv RUN lacks %q: %.300s", want, block)
		}
	}
}

// The entrypoint runs on every start against a home that may be weeks old: it
// re-arms signature checking (use-gpgv is copied unconditionally, a use-gnupg is
// removed; a failed copy says so on stderr), prunes default versions an earlier
// image linked in, seeds the current default, and moves `version` with the image
// only while the user has not changed it. Each step's failure is non-fatal. It
// must not reference build ARGs.
func TestDockerfileTfenvEntrypointSeedsHome(t *testing.T) {
	var entry string
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "> /usr/local/bin/agent-box-entrypoint") {
			entry = in
		}
	}
	if entry == "" {
		t.Fatal("no RUN writes the entrypoint")
	}
	for _, want := range []string{
		`if [ -n "${TFENV_CONFIG_DIR:-}" ]; then`,
		`mkdir -p "$TFENV_CONFIG_DIR/versions" 2>/dev/null`,
		`rm -f "$TFENV_CONFIG_DIR/use-gnupg" "$TFENV_CONFIG_DIR/use-gpgv" 2>/dev/null; cp /opt/tfenv/use-gpgv "$TFENV_CONFIG_DIR/use-gpgv" 2>/dev/null`,
		`|| echo "agent-box: tfenv signature checks NOT armed (cannot write \$TFENV_CONFIG_DIR/use-gpgv)" >&2`,
		`v=$(cat /opt/tfenv/default-version 2>/dev/null)`,
		// links an earlier image seeded are pruned (only those pointing at the unversioned binary)
		`for d in "$TFENV_CONFIG_DIR"/versions/*; do [ -n "$v" ] && [ "${d##*/}" != "$v" ] && [ "$(readlink "$d/terraform" 2>/dev/null)" = /usr/local/bin/terraform ] && rm -rf "$d" 2>/dev/null; done`,
		// version follows the image unless the user changed it (marker rule)
		`if [ ! -e "$TFENV_CONFIG_DIR/version" ] || cmp -s "$TFENV_CONFIG_DIR/version" "$TFENV_CONFIG_DIR/.agent-box-default"; then cp /opt/tfenv/default-version "$TFENV_CONFIG_DIR/version" 2>/dev/null; fi`,
		`cp /opt/tfenv/default-version "$TFENV_CONFIG_DIR/.agent-box-default" 2>/dev/null`,
		`[ -e "$TFENV_CONFIG_DIR/versions/$v/terraform" ] ||`,
		`ln -s /usr/local/bin/terraform "$TFENV_CONFIG_DIR/versions/$v/terraform"`,
	} {
		if !strings.Contains(entry, want) {
			t.Errorf("entrypoint lacks %s", want)
		}
	}
	// use-gpgv is copied unconditionally: never behind a [ -e ] guard.
	if strings.Contains(entry, `[ -e "$TFENV_CONFIG_DIR/use-gpgv" ] ||`) {
		t.Error("use-gpgv must be re-armed on every start, not only when absent")
	}
	if strings.Contains(entry, "${TERRAFORM_VERSION}") || strings.Contains(entry, "$TERRAFORM_VERSION") {
		t.Error("the entrypoint must not reference build ARGs; it reads /opt/tfenv/default-version")
	}
}

func TestDockerfileTfenvPinned(t *testing.T) {
	df := string(dockerfile)
	const marker = "# === frequently bumped pins (keep last) ==="
	m, gh := strings.Index(df, marker), strings.Index(df, "# --- gh (GitHub CLI) ---")
	if strings.Count(df, "\nARG TFENV_VERSION=") != 1 || strings.Count(df, "\nARG TFENV_SHA256=") != 1 {
		t.Fatal("want exactly one ARG TFENV_VERSION and one ARG TFENV_SHA256 (the tarball is arch-independent)")
	}
	for _, a := range []string{"\nARG TFENV_VERSION=", "\nARG TFENV_SHA256=", "\nENV TFENV_CONFIG_DIR="} {
		if i := strings.Index(df, a); i < m || i > gh {
			t.Errorf("%q must sit after the marker and before the gh block", strings.TrimSpace(a))
		}
	}
	// HASHICORP_PGP_* belong to the builder stage, ahead of the final stage.
	if i := strings.Index(df, "\nARG HASHICORP_PGP_SHA256="); i < 0 || i > strings.LastIndex(df, "\nFROM ") {
		t.Error("ARG HASHICORP_PGP_SHA256 must be in the hashicorp-key builder stage")
	}
}

// The entrypoint is a printf-built script: render it exactly as the image does
// and let sh parse it, so a quoting slip fails here and not at the first box start.
func TestDockerfileEntrypointIsValidShell(t *testing.T) {
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN printf ") || !strings.Contains(in, "> /usr/local/bin/agent-box-entrypoint") {
			continue
		}
		out := filepath.Join(t.TempDir(), "entrypoint")
		cmd, _, _ := strings.Cut(strings.TrimPrefix(in, "RUN "), " > /usr/local/bin/agent-box-entrypoint")
		if b, err := exec.Command("sh", "-c", cmd+" > "+out).CombinedOutput(); err != nil {
			t.Fatalf("rendering the entrypoint: %v: %s", err, b)
		}
		if b, err := exec.Command("sh", "-n", out).CombinedOutput(); err != nil {
			t.Fatalf("sh -n on the entrypoint: %v: %s", err, b)
		}
		return
	}
	t.Fatal("no RUN writes the entrypoint")
}

// The repo is public: a comment must stand alone, never cite a local-only design
// document ("spec 7a.3") or a path under docs/superpowers.
func TestPublicFilesCiteNoLocalDocs(t *testing.T) {
	cite := regexp.MustCompile(`(?i)\(spec [\w. ]*\d|spec correction|docs/superpowers`)
	wf, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"Dockerfile": string(dockerfile), "box-image.yml": string(wf)} {
		if m := cite.FindString(text); m != "" {
			t.Errorf("%s cites a local-only document: %q", name, m)
		}
	}
}

// A release bakes the image digest into `published` with -ldflags -X, which
// names this package by import path. A stale path still links, and silently: the
// binary then pins nothing and every `box setup` builds the image locally.
func TestReleaseBuildSetsPublishedByThisPackagePath(t *testing.T) {
	sh, err := os.ReadFile("../../scripts/release/build.sh")
	if err != nil {
		t.Fatal(err)
	}
	want := "-X " + reflect.TypeOf(Ref{}).PkgPath() + ".published="
	if !strings.Contains(string(sh), want) {
		t.Errorf("scripts/release/build.sh lacks %q", want)
	}
}

// agentbox-env is how a bound session asks the broker for a static token for one
// command. The shim is a three-way branch: run the mounted script when the
// session has a token binding, otherwise say so and exit 127.
func TestDockerfileAgentboxEnvShim(t *testing.T) {
	// The same path as broker.BoxDir + "/agentbox-env.js"; a broker test holds the
	// two together.
	const script = "/opt/agentbox/agentbox-env.js"
	want := `printf '%s\n' '#!/bin/sh' '[ -f ` + script + ` ] && exec node ` + script + ` "$@"' 'echo "agentbox-env: this session has no token binding" >&2' 'exit 127' > /usr/local/bin/agentbox-env`
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN ") || !strings.Contains(in, "> /usr/local/bin/agentbox-env") {
			continue
		}
		if !strings.Contains(in, want) {
			t.Fatalf("shim RUN does not write the exact lines:\n got %s\nwant %s", in, want)
		}
		if !strings.Contains(in, "chmod 0755 /usr/local/bin/agentbox-env") {
			t.Error("shim is not made executable")
		}
		// Render it as the image does and let sh parse it.
		out := filepath.Join(t.TempDir(), "agentbox-env")
		cmd, _, _ := strings.Cut(strings.TrimPrefix(in, "RUN "), " > /usr/local/bin/agentbox-env")
		if b, err := exec.Command("sh", "-c", cmd+" > "+out).CombinedOutput(); err != nil {
			t.Fatalf("rendering the shim: %v: %s", err, b)
		}
		if b, err := exec.Command("sh", "-n", out).CombinedOutput(); err != nil {
			t.Fatalf("sh -n on the shim: %v: %s", err, b)
		}
		return
	}
	t.Fatal("no RUN writes /usr/local/bin/agentbox-env")
}

// dockerfileBlock returns the text from a "# --- <name> ---" header to the next one.
func dockerfileBlock(t *testing.T, header string) string {
	t.Helper()
	df := string(dockerfile)
	i := strings.Index(df, header)
	if i < 0 {
		t.Fatalf("Dockerfile has no %q block", header)
	}
	block := df[i:]
	if j := strings.Index(block[1:], "\n# --- "); j >= 0 {
		block = block[:j+1]
	}
	return block
}

func TestDockerfilePinsMCPServers(t *testing.T) {
	df := string(dockerfile)
	const marker = "# === frequently bumped pins (keep last) ==="
	for _, h := range []string{"# --- mcp-grafana ---", "# --- sentry-mcp ---", "# --- mcp-atlassian ---"} {
		if i := strings.Index(df, h); i < strings.Index(df, marker) {
			t.Errorf("%s must come after the marker", h)
		}
	}
	// mcp-grafana: the toolBatch test covers the ARGs, the sum and the version
	// check; here, the release asset and the archive layout.
	graf := dockerfileBlock(t, "# --- mcp-grafana ---")
	for _, want := range []string{"mcp-grafana_Linux_x86_64.tar.gz", "mcp-grafana_Linux_arm64.tar.gz", "GRAFANA_MCP_SHA256_AMD64", "GRAFANA_MCP_SHA256_ARM64"} {
		if !strings.Contains(graf, want) {
			t.Errorf("mcp-grafana block does not mention %s", want)
		}
	}
	// sentry: pinned by version, binary resolved, the npm cache gone in the same RUN.
	sentry := ""
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "npm install -g @sentry/mcp-server@${SENTRY_MCP_VERSION}") {
			sentry = in
		}
	}
	if sentry == "" {
		t.Fatal("no RUN installs @sentry/mcp-server@${SENTRY_MCP_VERSION}")
	}
	if !strings.Contains(sentry, "npm cache clean --force") || !strings.Contains(sentry, "rm -rf /root/.npm") {
		t.Errorf("the sentry RUN leaves the npm cache in the layer: %s", sentry)
	}
	if !strings.Contains(sentry, `sentry-mcp --version | grep -q "${SENTRY_MCP_VERSION}"`) {
		t.Errorf("the sentry RUN does not check that sentry-mcp resolves at the pinned version: %s", sentry)
	}
	if !regexp.MustCompile(`(?m)^ARG SENTRY_MCP_VERSION=\d+\.\d+\.\d+$`).MatchString(df) {
		t.Error("no ARG SENTRY_MCP_VERSION=<x.y.z>")
	}
	// atlassian: a hash-locked, wheels-only install into its own venv.
	m := regexp.MustCompile(`(?m)^ARG MCP_ATLASSIAN_VERSION=(\d+\.\d+\.\d+)$`).FindStringSubmatch(df)
	if m == nil {
		t.Fatal("no ARG MCP_ATLASSIAN_VERSION=<x.y.z>")
	}
	var atl string
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "> /tmp/req.txt") {
			atl = in
		}
	}
	if atl == "" {
		t.Fatal("no RUN writes the Atlassian lock to /tmp/req.txt")
	}
	for _, want := range []string{
		"python3 -m venv /opt/mcp-atlassian",
		"/opt/mcp-atlassian/bin/pip install --no-cache-dir --require-hashes --only-binary :all: --no-deps -r /tmp/req.txt",
		"ln -s /opt/mcp-atlassian/bin/mcp-atlassian /usr/local/bin/mcp-atlassian",
		`mcp-atlassian --version | grep -q "${MCP_ATLASSIAN_VERSION}"`,
		"rm -f /tmp/req.txt",
	} {
		if !strings.Contains(atl, want) {
			t.Errorf("the Atlassian RUN does not contain %q", want)
		}
	}
	// The lock is the quoted printf arguments between the format and the redirect.
	i := strings.Index(atl, "printf '%s\\n'")
	j := strings.Index(atl, "> /tmp/req.txt")
	if i < 0 || j < i {
		t.Fatal("the Atlassian lock is not written by a printf of quoted lines to /tmp/req.txt")
	}
	var lines []string
	for _, a := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(atl[i+len("printf '%s\\n'"):j], -1) {
		lines = append(lines, a[1])
	}
	hash := regexp.MustCompile(`^--hash=sha256:[0-9a-f]{64}( \\)?$`)
	pins, hashes := 0, 0
	for n, l := range lines {
		trim := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(trim, "#") || trim == "":
		case strings.HasPrefix(trim, "--hash="):
			hashes++
			if !hash.MatchString(trim) {
				t.Errorf("malformed hash line %q", trim)
			}
		default:
			pins++
			if !strings.Contains(trim, "==") || !strings.HasSuffix(trim, " \\") {
				t.Errorf("lock line %q is not a `name==version \\` pin", trim)
			}
			if n+1 >= len(lines) || !strings.HasPrefix(strings.TrimSpace(lines[n+1]), "--hash=sha256:") {
				t.Errorf("pin %q has no --hash=sha256: line", trim)
			}
		}
	}
	if pins == 0 || hashes < pins {
		t.Errorf("lock has %d pins and %d hashes", pins, hashes)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "\nmcp-atlassian=="+m[1]+" \\") {
		t.Errorf("the lock does not pin mcp-atlassian==%s (ARG MCP_ATLASSIAN_VERSION)", m[1])
	}
}

// The image's own MCP file names only servers that need no credential. The
// token-bound servers (Grafana, Sentry, Atlassian) are declared per session, by
// the console, from a binding's token entries: a server in the image's file would
// start without a token in every box.
func TestDockerfileImageMCPHasNoTokenServers(t *testing.T) {
	_, servers := mcpServersFromDockerfile(t)
	for _, name := range []string{"grafana", "sentry", "atlassian"} {
		if _, ok := servers[name]; ok {
			t.Errorf("/etc/agent-box/mcp.json declares %q", name)
		}
	}
}

// Claude Code is pinned to the npm `stable` tag's version, after the marker (it
// moves fast), and the RUN proves the install is the pinned one.
func TestDockerfilePinsClaudeCode(t *testing.T) {
	df := string(dockerfile)
	const marker = "# === frequently bumped pins (keep last) ==="
	re := regexp.MustCompile(`(?m)^ARG CLAUDE_CODE_VERSION=(\S*)$`)
	m := re.FindAllStringSubmatch(df, -1)
	if len(m) != 1 {
		t.Fatalf("want exactly one ARG CLAUDE_CODE_VERSION, got %d", len(m))
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(m[0][1]) {
		t.Errorf("CLAUDE_CODE_VERSION %q is not an exact x.y.z", m[0][1])
	}
	if i := strings.Index(df, "\nARG CLAUDE_CODE_VERSION="); i < strings.Index(df, marker) {
		t.Error("ARG CLAUDE_CODE_VERSION is before the marker")
	}
	installs := 0
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN ") || !strings.Contains(in, "@anthropic-ai/claude-code") {
			continue
		}
		installs++
		if !strings.Contains(in, "npm install -g @anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}") {
			t.Errorf("claude-code install is not pinned to the ARG: %s", in)
		}
		if !strings.Contains(in, `claude --version | grep -q "${CLAUDE_CODE_VERSION}"`) {
			t.Errorf("the RUN does not grep claude --version for the pin: %s", in)
		}
	}
	if installs != 1 {
		t.Errorf("want exactly one claude-code install RUN, got %d", installs)
	}
}

// A later layer cannot remove an earlier layer's bytes (the 2026-10-19 scan found
// ~170 MB of npm cache), so every global npm install cleans in its own RUN.
func TestDockerfileNpmInstallsCleanInSameLayer(t *testing.T) {
	n := 0
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN ") || !strings.Contains(in, "npm install -g") {
			continue
		}
		n++
		if !strings.Contains(in, "npm cache clean --force") || !strings.Contains(in, "rm -rf /root/.npm") {
			t.Errorf("an npm install -g RUN does not clean the cache in the same layer: %.120s", in)
		}
	}
	if n < 3 {
		t.Errorf("found %d npm install -g RUNs, want at least claude-code, playwright, sentry", n)
	}
}

// Update checks and telemetry are off before the first tool that would write a
// residue file or phone home. GOTELEMETRY=off is deliberately absent: measured to
// do nothing (the Go RUN removes /root/.config/go instead).
func TestDockerfileTelemetryEnvFirst(t *testing.T) {
	ins := dockerfileInstructions()
	last := 0
	for i, in := range ins {
		if strings.HasPrefix(in, "FROM ") {
			last = i
		}
	}
	envAt, runAt := -1, -1
	tool := regexp.MustCompile(`\b(terraform|go|claude) `)
	for i, in := range ins[last:] {
		if envAt < 0 && strings.HasPrefix(in, "ENV ") {
			ok := true
			for _, w := range []string{"DISABLE_UPDATES=1", "DO_NOT_TRACK=1", "GRAFANA_USAGE_STATS=disabled", "CHECKPOINT_DISABLE=1", "FASTMCP_CHECK_FOR_UPDATES=off"} {
				ok = ok && strings.Contains(in, w)
			}
			if ok {
				envAt = i
			}
		}
		if runAt < 0 && strings.HasPrefix(in, "RUN ") && tool.MatchString(in) {
			runAt = i
		}
	}
	if envAt < 0 {
		t.Fatal("no ENV line sets the update and telemetry opt-outs")
	}
	if runAt < 0 || envAt > runAt {
		t.Errorf("the opt-out ENV (instruction %d) must come before the first terraform/go/claude RUN (%d)", envAt, runAt)
	}
	for _, in := range ins {
		if strings.HasPrefix(in, "ENV ") && strings.Contains(in, "GOTELEMETRY") {
			t.Error("GOTELEMETRY has no effect; the Go RUN removes /root/.config/go")
		}
	}
	// Without `go telemetry off` first, a background process rewrites the counter
	// files after the rm -rf: it has to precede the first go invocation.
	goRun := ""
	for _, in := range ins {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "/usr/local/go/bin/go version") {
			goRun = in
		}
	}
	off, ver := strings.Index(goRun, "go telemetry off"), strings.Index(goRun, "go version")
	if goRun == "" || off < 0 || ver < 0 || off > ver {
		t.Errorf("in the Go RUN, `go telemetry off` (%d) must precede `go version` (%d)", off, ver)
	}
}

// The root-stage build leaves only the base image's two dotfiles in /root; the
// RUN before the extra-CA removal (which writes nothing to /root) fails the
// build on anything else.
func TestDockerfileRootAllowlistCheck(t *testing.T) {
	ins := dockerfileInstructions()
	at := -1
	for i, in := range ins {
		if in == "USER agent" {
			at = i
		}
	}
	if at < 2 {
		t.Fatal("no USER agent")
	}
	if !strings.Contains(ins[at-1], "agent-box-extra.crt") {
		t.Fatalf("the instruction before USER agent is not the extra-CA removal: %.80s", ins[at-1])
	}
	prev := ins[at-2]
	if !strings.HasPrefix(prev, "RUN ") {
		t.Fatalf("the allowlist check is not a RUN: %.80s", prev)
	}
	for _, w := range []string{"find /root -mindepth 1", "diff ", "/root/.bashrc", "/root/.profile"} {
		if !strings.Contains(prev, w) {
			t.Errorf("the allowlist RUN does not contain %q", w)
		}
	}
	// diff exits non-zero on a mismatch; only set -eu turns that into a failed build.
	if !strings.HasPrefix(prev, "RUN set -eu;") {
		t.Errorf("the allowlist RUN must start with set -eu so a diff mismatch fails the build: %.60s", prev)
	}
	rm, find := strings.Index(prev, "rmdir /root/.ssh"), strings.Index(prev, "find /root -mindepth 1")
	if rm < 0 {
		t.Error("the allowlist RUN does not rmdir /root/.ssh")
	} else if rm > find {
		t.Error("/root/.ssh must be removed before the allowlist check")
	}
	// The residue-creating RUNs clean in their own layer.
	want := map[string]string{
		"/usr/local/go/bin/go version":         "rm -rf /root/.config/go",
		"terraform_${TERRAFORM_VERSION}_linux": "rm -rf /root/.terraform.d",
		"/opt/gh/bin/gh --version":             "rm -rf /root/.local/state/gh",
		"npm install -g @playwright/mcp":       "rm -rf /root/.npm",
	}
	for _, in := range ins {
		if !strings.HasPrefix(in, "RUN ") {
			continue
		}
		for marker, clean := range want {
			if strings.Contains(in, marker) && !strings.Contains(in, clean) {
				t.Errorf("the RUN with %q does not %q in the same layer", marker, clean)
			}
		}
	}
}

// dockerfileStages splits the Dockerfile's instructions at each FROM. Comments and blank
// lines are gone, so a URL in a comment or a LABEL is not mistaken for a fetch.
func dockerfileStages() [][]string {
	var stages [][]string
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "FROM ") {
			stages = append(stages, nil)
		}
		if len(stages) > 0 {
			stages[len(stages)-1] = append(stages[len(stages)-1], in)
		}
	}
	return stages
}

const extraCACopy = "COPY extra-ca.pem /usr/local/share/ca-certificates/agent-box-extra.crt"

func TestDockerfileInstallsExtraCAPerStage(t *testing.T) {
	stages := dockerfileStages()
	if len(stages) != 3 {
		t.Fatalf("found %d stages, want 3", len(stages))
	}
	for i, st := range stages {
		aptCA, copyAt, installAt, firstFetch := -1, -1, -1, -1
		for j, in := range st {
			switch {
			case strings.HasPrefix(in, "RUN ") && strings.Contains(in, "apt-get install") && strings.Contains(in, "ca-certificates") && aptCA < 0:
				aptCA = j
			case in == extraCACopy:
				copyAt = j
			case strings.HasPrefix(in, "RUN ") && strings.Contains(in, "update-ca-certificates") && installAt < 0:
				installAt = j
			case strings.HasPrefix(in, "RUN ") && strings.Contains(in, "https://") && firstFetch < 0:
				firstFetch = j
			}
		}
		if aptCA < 0 || copyAt < 0 || installAt < 0 || firstFetch < 0 {
			t.Errorf("stage %d: apt ca-certificates=%d COPY=%d install RUN=%d first https fetch=%d, all must exist", i, aptCA, copyAt, installAt, firstFetch)
			continue
		}
		if !(aptCA < copyAt && copyAt < installAt && installAt < firstFetch) {
			t.Errorf("stage %d: order apt=%d COPY=%d install=%d fetch=%d, want apt < COPY < install < fetch", i, aptCA, copyAt, installAt, firstFetch)
		}
		want := `RUN f=/usr/local/share/ca-certificates/agent-box-extra.crt; if [ -s "$f" ]; then update-ca-certificates; else rm -f "$f"; fi`
		if st[installAt] != want {
			t.Errorf("stage %d install RUN = %q, want %q", i, st[installAt], want)
		}
	}
}

// The shipped image holds the stock trust store only: the build-time CAs are
// removed in the last root RUN, so no layer past it (and no runtime) sees them.
func TestDockerfileRemovesExtraCABeforeUserAgent(t *testing.T) {
	ins := dockerfileInstructions()
	user := slices.Index(ins, "USER agent")
	if user < 0 {
		t.Fatal("no USER agent instruction")
	}
	last := ""
	for _, in := range ins[:user] {
		if strings.HasPrefix(in, "RUN ") {
			last = in
		}
	}
	want := "RUN rm -f /usr/local/share/ca-certificates/agent-box-extra.crt && update-ca-certificates --fresh"
	if last != want {
		t.Errorf("last RUN before USER agent = %q, want %q", last, want)
	}
	if ins[user-1] != want {
		t.Errorf("the removal must sit right before USER agent, found %q", ins[user-1])
	}
}

// The CA variables are runtime concerns the console sets on the box; baking one
// into the image would outlive the CAs. BuildKit-only syntax would break the
// legacy builder that macOS setups still use.
func TestDockerfileNoBuildKitOnlySyntax(t *testing.T) {
	if regexp.MustCompile(`(?m)^#\s*syntax\s*=`).MatchString(string(dockerfile)) {
		t.Error("Dockerfile has a # syntax= directive")
	}
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "--mount") {
			t.Errorf("RUN --mount is BuildKit-only: %.120s", in)
		}
		if !strings.HasPrefix(in, "ENV ") {
			continue
		}
		// ENV KEY=val KEY2=val2 or ENV KEY val.
		for _, f := range strings.Fields(strings.TrimPrefix(in, "ENV ")) {
			key, _, _ := strings.Cut(f, "=")
			if slices.Contains(extraca.EnvNames, key) || key == "PIP_CERT" {
				t.Errorf("ENV sets %s: CA variables go on a RUN command line only: %s", key, in)
			}
		}
	}
}

func TestDockerfileNpmPipUseSystemStore(t *testing.T) {
	npm, pip := 0, 0
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN ") {
			continue
		}
		if strings.Contains(in, "npm install -g") {
			npm++
			if !strings.Contains(in, "NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt npm install -g") {
				t.Errorf("npm install without NODE_EXTRA_CA_CERTS on its command: %.160s", in)
			}
		}
		if strings.Contains(in, "pip install") {
			pip++
			if !strings.Contains(in, "PIP_CERT=/etc/ssl/certs/ca-certificates.crt /opt/mcp-atlassian/bin/pip install") {
				t.Errorf("pip install without PIP_CERT on its command: %.160s", in)
			}
		}
	}
	if npm != 4 || pip != 1 {
		t.Errorf("found %d npm installs and %d pip installs, want 4 and 1", npm, pip)
	}
}

// The zshrc is COPY'd from the context; its sha256 is pinned in the Dockerfile,
// so an edit to it changes the Dockerfile hash (the image label doctor checks).
func TestDockerfilePinsZshrc(t *testing.T) {
	sum := sha256.Sum256(zshrc)
	want := "\nARG AGENT_BOX_ZSHRC_SHA256=" + hex.EncodeToString(sum[:]) + "\n"
	if !strings.Contains(string(dockerfile), want) {
		t.Fatalf("Dockerfile must pin the zshrc: want %q (update the ARG after editing zshrc)", strings.TrimSpace(want))
	}
	if !strings.Contains(string(dockerfile), "\nCOPY zshrc /etc/agent-box/zshrc\n") {
		t.Error("no COPY zshrc /etc/agent-box/zshrc")
	}
	if !strings.Contains(string(dockerfile), `sha256sum -c`) {
		t.Error("the copied zshrc is not checked against the pin")
	}
	if !strings.Contains(string(dockerfile), `'skip_global_compinit=1' >> /etc/zsh/zshenv`) {
		t.Error("Debian's global compinit must be skipped: the zshrc runs its own, with -i and a cache path")
	}
	if _, err := exec.LookPath("zsh"); err == nil {
		if b, err := exec.Command("zsh", "-n", "zshrc").CombinedOutput(); err != nil {
			t.Fatalf("zsh -n zshrc: %v: %s", err, b)
		}
	}
}

func TestDockerfileInstallsZshAndOfflineTools(t *testing.T) {
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN ") || !strings.Contains(in, "apt-get install") || !strings.Contains(in, " zsh ") {
			continue
		}
		for _, pkg := range []string{"zsh-autosuggestions", "zsh-syntax-highlighting", "fzf", "ipcalc", "tree", "file", "bc", "nano"} {
			if !regexp.MustCompile(`\s` + pkg + `(\s|$)`).MatchString(in) {
				t.Errorf("zsh block lacks %s", pkg)
			}
		}
		for _, want := range []string{"path-include=/usr/share/doc/fzf/examples/*.zsh", "/etc/dpkg/dpkg.cfg.d/zz-", "rm -rf /var/lib/apt/lists/*", "test -r /usr/share/doc/fzf/examples/key-bindings.zsh"} {
			if !strings.Contains(in, want) {
				t.Errorf("zsh block lacks %q", want)
			}
		}
		return
	}
	t.Fatal("no RUN apt-get install installs zsh")
}

// renderRun renders a `RUN printf ... > path` instruction into a temp file.
func renderRun(t *testing.T, target string) string {
	t.Helper()
	for _, in := range dockerfileInstructions() {
		if !strings.HasPrefix(in, "RUN printf ") || !strings.Contains(in, "> "+target) {
			continue
		}
		out := filepath.Join(t.TempDir(), filepath.Base(target))
		cmd, _, _ := strings.Cut(strings.TrimPrefix(in, "RUN "), " > "+target)
		if b, err := exec.Command("sh", "-c", cmd+" > "+out).CombinedOutput(); err != nil {
			t.Fatalf("rendering %s: %v: %s", target, err, b)
		}
		if err := os.Chmod(out, 0o755); err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Fatalf("no RUN printf writes %s", target)
	return ""
}

// A fresh box home gets a ~/.zshrc (no zsh new-user wizard); an existing one is
// never touched.
func TestDockerfileEntrypointSeedsZshrc(t *testing.T) {
	entry := renderRun(t, "/usr/local/bin/agent-box-entrypoint")
	home := t.TempDir()
	run := func() {
		t.Helper()
		c := exec.Command("sh", entry, "true")
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("entrypoint: %v: %s", err, b)
		}
	}
	run()
	b, err := os.ReadFile(filepath.Join(home, ".zshrc"))
	if err != nil || !strings.Contains(string(b), "/etc/agent-box/zshrc") {
		t.Fatalf("~/.zshrc = %q, %v; want the seeded pointer", b, err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run()
	if b, _ := os.ReadFile(filepath.Join(home, ".zshrc")); string(b) != "mine\n" {
		t.Fatalf("an existing ~/.zshrc was rewritten: %q", b)
	}
}

// ping and friends are stand-ins: they say why a box has no direct network and
// exit 127, never pretend to measure the target.
func TestDockerfileNetworkToolsAreStandIns(t *testing.T) {
	script := renderRun(t, "/usr/local/bin/agent-box-no-network")
	dir := t.TempDir()
	ping := filepath.Join(dir, "ping")
	if err := os.Symlink(script, ping); err != nil {
		t.Fatal(err)
	}
	var errb strings.Builder
	c := exec.Command(ping, "-c", "1", "1.1.1.1")
	c.Stderr = &errb
	err := c.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 127 {
		t.Fatalf("exit = %v, want 127", err)
	}
	for _, want := range []string{"agent-box: ping is not in the box image", "agent-box's HTTPS proxy", `curl https://<host>/ -sS -o /dev/null -w '%{http_code} %{time_total}s\n'`} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("message lacks %q:\n%s", want, errb.String())
		}
	}
	if !strings.Contains(string(dockerfile), `for n in ping mtr traceroute tracepath httping; do ln -s agent-box-no-network "/usr/local/bin/$n"; done`) {
		t.Error("the stand-in is not linked as ping, mtr, traceroute, tracepath and httping")
	}
}

// Prompt values come from a repo (branch name, .terraform/environment): with
// PROMPT_SUBST on (a user's ~/.zshrc may set it) a raw value would run code.
func TestZshrcPromptRunsNothingFromTheRepo(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	rc, err := filepath.Abs("zshrc")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".terraform"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostile := "x$(touch PWNED)`touch PWNED2`%F{red}"
	if err := os.WriteFile(filepath.Join(repo, ".terraform", "environment"), []byte(hostile), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, opt := range []string{"NO_PROMPT_SUBST", "PROMPT_SUBST"} {
		c := exec.Command(zsh, "-f", "-c", `setopt `+opt+`; source "$1"; _ab_precmd; print -rP -- "$PROMPT"`, "zsh", rc)
		c.Dir = repo
		c.Env = []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "AWS_PROFILE=a$(touch PWNED3)"}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", opt, err, out)
		}
		if !strings.Contains(string(out), "tf:x??touch?PWNED??touch?PWNED2??F?red?") {
			t.Errorf("%s: the workspace segment was not sanitized: %q", opt, out)
		}
		if strings.Contains(string(out), "no such file") {
			t.Errorf("%s: prompt printed an error: %q", opt, out)
		}
	}
	for _, f := range []string{"PWNED", "PWNED2", "PWNED3"} {
		if _, err := os.Stat(filepath.Join(repo, f)); err == nil {
			t.Errorf("the prompt ran a command from a repo or env value (%s exists)", f)
		}
	}
}

// The prompt's git calls run nothing a repo's .git/config names: no fsmonitor,
// no clean filter (both run under `git diff`, which the prompt never calls).
func TestZshrcPromptRunsNoRepoGitHook(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	rc, _ := filepath.Abs("zshrc")
	repo := t.TempDir()
	marker := filepath.Join(repo, "FSMPWNED")
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.fsmonitor", "touch " + marker + "; false"}, {"config", "filter.x.clean", "touch " + marker + "; cat"}} {
		if b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("* filter=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("git", "-C", repo, "-c", "filter.x.clean=cat", "-c", "core.fsmonitor=false", "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "x").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, b)
	}
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(zsh, "-f", "-c", `source "$1"; _ab_precmd; print -rP -- "$PROMPT"`, "zsh", rc)
	c.Dir = repo
	c.Env = []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.Contains(string(out), "git:") {
		t.Fatalf("no git segment, so the check proves nothing: %q", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the prompt ran a command from the repo's .git/config")
	}
}

// A huge workspace file (a repo can commit one: it compresses to almost
// nothing) must not stall the prompt, and a long value is cut.
func TestZshrcPromptStaysFastOnHugeValues(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	rc, _ := filepath.Abs("zshrc")
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".terraform"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".terraform", "environment"), bytes.Repeat([]byte("a"), 8<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(zsh, "-f", "-c", `source "$1"; _ab_precmd; print -rP -- "$PROMPT"`, "zsh", rc)
	c.Dir = repo
	c.Env = []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "AWS_PROFILE=" + strings.Repeat("b", 100000)}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// The processor time of the shell and its children, not the clock: a busy
	// machine made this red with nothing wrong (#478).
	if d := c.ProcessState.UserTime() + c.ProcessState.SystemTime(); d > 2*time.Second {
		t.Fatalf("one prompt used %v of processor time with an 8 MB workspace file and a 100 KB AWS_PROFILE", d)
	}
	if strings.Contains(string(out), "tf:") {
		t.Error("an 8 MB workspace file was rendered")
	}
	if strings.Contains(string(out), strings.Repeat("b", 129)) {
		t.Error("a long value was not cut to 128 characters")
	}
}

// A box commits as the agent and a commit must carry no AI attribution. The
// config bundle carries the setting only to sessions that get the bundle (the
// default account or an inheriting one, and only when it builds), so the image
// pins it as Claude Code's managed policy: read by every claude in every box,
// whatever the account or --setting-sources, and above any user, project or
// --settings value. The file is root-owned in a read-only image.
func TestDockerfileTurnsClaudeAttributionOffForEveryBox(t *testing.T) {
	const path = "/etc/claude-code/managed-settings.json"
	var ins string
	for _, i := range dockerfileInstructions() {
		if strings.HasPrefix(i, "RUN ") && strings.Contains(i, "> "+path) {
			ins = i
		}
	}
	if ins == "" {
		t.Fatalf("no RUN instruction writes %s", path)
	}
	m := regexp.MustCompile(`'(\{[^']*\})'`).FindStringSubmatch(ins)
	if m == nil {
		t.Fatalf("no single-quoted JSON document in %q", ins)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("managed settings are not valid JSON: %v", err)
	}
	if v, ok := got["includeCoAuthoredBy"].(bool); !ok || v {
		t.Errorf("includeCoAuthoredBy = %v, want false", got["includeCoAuthoredBy"])
	}
	attr, _ := got["attribution"].(map[string]any)
	if c, ok := attr["commit"].(string); !ok || c != "" {
		t.Errorf("attribution.commit = %v, want an empty string", attr["commit"])
	}
	if p, ok := attr["pr"].(string); !ok || p != "" {
		t.Errorf("attribution.pr = %v, want an empty string", attr["pr"])
	}
	if s, ok := attr["sessionUrl"].(bool); !ok || s {
		t.Errorf("attribution.sessionUrl = %v, want false (the Claude-Session trailer)", attr["sessionUrl"])
	}
	if !strings.Contains(ins, "jq -e") {
		t.Error("the build must validate the file it wrote (jq -e), like mcp.json")
	}
	df := string(dockerfile)
	if w, u := strings.Index(df, path), strings.Index(df, "\nUSER agent"); w < 0 || u < 0 || w > u {
		t.Error("the managed settings must be written as root, before USER agent")
	}
}

// fakeInspector is the daemon as AdoptLegacyDefault sees it.
type fakeInspector struct {
	present map[string]bool
	err     error
	tagErr  error
	tagged  [][2]string
}

func (f *fakeInspector) Inspect(_ context.Context, image string) (ImageState, error) {
	if f.err != nil {
		return ImageState{}, f.err
	}
	return ImageState{Present: f.present[image], Arch: "arm64", Hash: Hash()}, nil
}

func (f *fakeInspector) Tag(_ context.Context, src, dst string) error {
	f.tagged = append(f.tagged, [2]string{src, dst})
	return f.tagErr
}

func TestAdoptLegacyDefault(t *testing.T) {
	const img, legacy = "culiops/culibox:base", "culiops/agent-box:base"
	cases := []struct {
		name    string
		present map[string]bool
		adopted bool
		tagged  [][2]string
	}{
		{"image present", map[string]bool{img: true, legacy: true}, false, nil},
		{"only image present", map[string]bool{img: true}, false, nil},
		{"only legacy present", map[string]bool{legacy: true}, true, [][2]string{{legacy, img}}},
		{"neither present", map[string]bool{}, false, nil},
	}
	for _, c := range cases {
		f := &fakeInspector{present: c.present}
		got, err := AdoptLegacyDefault(context.Background(), f, img, legacy)
		if err != nil || got != c.adopted || !reflect.DeepEqual(f.tagged, c.tagged) {
			t.Errorf("%s: adopted=%v err=%v tagged=%v; want adopted=%v tagged=%v", c.name, got, err, f.tagged, c.adopted, c.tagged)
		}
	}
	f := &fakeInspector{present: map[string]bool{legacy: true}, tagErr: errors.New("tag boom")}
	if got, err := AdoptLegacyDefault(context.Background(), f, img, legacy); got || err == nil {
		t.Errorf("a failed tag must be an error and not adopted: %v, %v", got, err)
	} else if te := (*AdoptTagError)(nil); !errors.As(err, &te) || err.Error() != "tag boom" {
		t.Errorf("a failed tag must be an *AdoptTagError with the tag error's text: %T %v", err, err)
	}
	f = &fakeInspector{err: errors.New("daemon down")}
	if got, err := AdoptLegacyDefault(context.Background(), f, img, legacy); got || err == nil || len(f.tagged) != 0 {
		t.Errorf("an inspect error must be an error and tag nothing: %v, %v, %v", got, err, f.tagged)
	} else if te := (*AdoptTagError)(nil); errors.As(err, &te) {
		t.Errorf("an inspect error must not be an *AdoptTagError: %v", err)
	}
}

// ServerArch keeps docker's words for the terminal (WithTail) and out of Error(), which darwin's
// spawn refusal sends to the browser (it can name the VM socket under the user's home).
func TestServerArchFailureCarriesDockersWords(t *testing.T) {
	bin, _ := fakeDocker(t, "echo 'Cannot connect to the Docker daemon at unix:///x/docker.sock' >&2; exit 1\n")
	_, err := (Docker{Bin: bin}).ServerArch(context.Background())
	var oe *OutputError
	if !errors.As(err, &oe) || err.Error() != "docker version: exit status 1" {
		t.Fatalf("err = %v", err)
	}
	if got := WithTail(err); got != "docker version: exit status 1: Cannot connect to the Docker daemon at unix:///x/docker.sock" {
		t.Fatalf("WithTail = %q", got)
	}
	if got := WithTail(errors.New("plain")); got != "plain" {
		t.Fatalf("WithTail(plain) = %q", got)
	}
}

func TestDockerTagArgv(t *testing.T) {
	bin, log := fakeDocker(t, "exit 0\n")
	d := Docker{Bin: bin, Args: []string{"--host", "unix:///x.sock"}}
	if err := d.Tag(context.Background(), "culiops/agent-box:base", "culiops/culibox:base"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if got, want := strings.TrimSpace(string(b)), "--host unix:///x.sock tag culiops/agent-box:base culiops/culibox:base"; got != want {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	bad, _ := fakeDocker(t, "echo 'no such image' >&2; exit 1\n")
	if err := (Docker{Bin: bad}).Tag(context.Background(), "a", "b"); err == nil || !strings.Contains(err.Error(), "no such image") {
		t.Fatalf("a failed tag must carry docker's message: %v", err)
	}
}

func TestValidPublished(t *testing.T) {
	hex64 := strings.Repeat("a", 64)
	for _, ref := range []string{"ghcr.io/culiops/culibox@sha256:" + hex64, "ghcr.io/culiops/culibox@sha256:" + strings.Repeat("0123456789abcdef", 4)} {
		if !ValidPublished(ref) {
			t.Errorf("ValidPublished(%q) = false, want true", ref)
		}
	}
	for _, ref := range []string{
		"",
		"ghcr.io/culiops/culibox@sha256:" + strings.Repeat("A", 64),
		"ghcr.io/culiops/culibox@sha256:" + hex64[:63],
		"ghcr.io/culiops/culibox@sha256:" + hex64 + "a",
		"ghcr.io/culiops/culibox:base",
		"ghcr.io/culiops/agent-box@sha256:" + hex64,
		"ghcr.io/evil/culibox@sha256:" + hex64,
		"-ghcr.io/culiops/culibox@sha256:" + hex64,
		"ghcr.io/culiops/culibox@sha256:" + hex64 + "\n",
		" ghcr.io/culiops/culibox@sha256:" + hex64,
	} {
		if ValidPublished(ref) {
			t.Errorf("ValidPublished(%q) = true, want false", ref)
		}
	}
}

func TestValidClaudeCode(t *testing.T) {
	for _, s := range []string{"2.1.311", "2.1.311-beta.1"} {
		if !ValidClaudeCode(s) {
			t.Errorf("ValidClaudeCode(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "2.1", "2.1.311; id", "2.1.311-" + strings.Repeat("a", 60)} {
		if ValidClaudeCode(s) {
			t.Errorf("ValidClaudeCode(%q) = true, want false", s)
		}
	}
}

func TestPublishedIgnoresMalformed(t *testing.T) {
	old := published
	t.Cleanup(func() { published = old })
	published = ""
	if got := Published(); got != "" {
		t.Errorf("unset: Published() = %q, want empty", got)
	}
	published = "-x"
	if got := Published(); got != "" {
		t.Errorf("malformed: Published() = %q, want empty", got)
	}
	ref := PublishedRepo + "@sha256:" + strings.Repeat("b", 64)
	published = ref
	if got := Published(); got != ref {
		t.Errorf("Published() = %q, want %q", got, ref)
	}
}

// A release binary pulls on a plain `box setup`, so the advice for :base must not
// send it to -rebuild (a local build of several minutes).
func TestCheckAdvisesPlainSetup(t *testing.T) {
	cases := map[string]ImageState{
		"missing":   {},
		"wrongArch": {Present: true, Arch: "amd64", Hash: Hash()},
		"stale":     {Present: true, Arch: "arm64", Hash: "000000000000"},
	}
	for name, st := range cases {
		_, msg := st.Check("arm64")
		if !strings.Contains(msg, "run `culibox box setup`") || strings.Contains(msg, "-rebuild") {
			t.Errorf("%s: msg = %q, want plain `culibox box setup` advice", name, msg)
		}
	}
	if _, msg := (ImageState{}).Check("arm64"); !strings.Contains(msg, "not set up") {
		t.Errorf("missing: msg = %q, want it to say the image is not set up", msg)
	}
}

const (
	hexA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hexB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	hexC = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func TestDescribeParses(t *testing.T) {
	js := `{"Id":"sha256:` + hexA + `","RepoDigests":["ghcr.io/culiops/culibox@sha256:` + hexB + `"],` +
		`"Created":"2026-11-20T10:11:12.123456789Z","Architecture":"arm64",` +
		`"Config":{"Labels":{"` + LabelHash + `":"abc123def456","` + LabelClaudeCode + `":"2.1.325"}},` +
		`"RootFS":{"Type":"layers","Layers":["sha256:` + hexA + `","sha256:` + hexC + `"]}}`
	bin, log := fakeDocker(t, "cat <<'EOF'\n"+js+"\nEOF\necho 'warning: context' >&2\n")
	got, err := Docker{Bin: bin, Args: []string{"--host", "unix:///s"}}.Describe(context.Background(), "culiops/culibox:base")
	if err != nil {
		t.Fatal(err)
	}
	want := ImageInfo{
		Present: true, ID: "sha256:" + hexA,
		RepoDigests: []string{"ghcr.io/culiops/culibox@sha256:" + hexB},
		Created:     time.Date(2026, 11, 20, 10, 11, 12, 123456789, time.UTC),
		Arch:        "arm64", Hash: "abc123def456", ClaudeCode: "2.1.325",
		DiffIDs: []string{"sha256:" + hexA, "sha256:" + hexC},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Describe =\n%+v\nwant\n%+v", got, want)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "--host unix:///s image inspect --format {{json .}} culiops/culibox:base") {
		t.Fatalf("argv = %q", b)
	}
}

func TestDescribeMissing(t *testing.T) {
	bin, _ := fakeDocker(t, "echo 'Error: No such image: x' >&2\nexit 1\n")
	got, err := Docker{Bin: bin}.Describe(context.Background(), "x")
	if err != nil || got.Present {
		t.Fatalf("Describe = %+v, %v; want Present=false and no error", got, err)
	}
	bin, _ = fakeDocker(t, "echo 'Cannot connect to the Docker daemon' >&2\nexit 1\n")
	if _, err := (Docker{Bin: bin}).Describe(context.Background(), "x"); err == nil {
		t.Fatal("a daemon failure must be an error")
	}
}

// Everything in the inspect output is the image's word: a bad value is dropped,
// never passed on.
func TestDescribeDropsInvalid(t *testing.T) {
	js := `{"Id":"nope","RepoDigests":["evil","ghcr.io/culiops/culibox@sha256:` + hexB + `"],` +
		`"Created":"nope","Architecture":"amd64",` +
		`"Config":{"Labels":{"` + LabelHash + `":"abc","` + LabelClaudeCode + `":"2.1.x$(id)"}},` +
		`"RootFS":{"Layers":["sha256:` + hexA + `","sha256:short"]}}`
	js = strings.Replace(js, `"RepoDigests":["evil",`, `"RepoDigests":["evil","<b>x</b>@sha256:`+hexB+`","GHCR.IO/x@sha256:`+hexB+`",`, 1)
	bin, _ := fakeDocker(t, "cat <<'EOF'\n"+js+"\nEOF\n")
	got, err := Docker{Bin: bin}.Describe(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Present || got.ID != "" || !got.Created.IsZero() || got.ClaudeCode != "" || got.DiffIDs != nil {
		t.Fatalf("invalid values survived: %+v", got)
	}
	if !slices.Equal(got.RepoDigests, []string{"ghcr.io/culiops/culibox@sha256:" + hexB}) {
		t.Fatalf("RepoDigests = %v, want only the well-formed one", got.RepoDigests)
	}
	if got.Arch != "amd64" {
		t.Fatalf("Arch = %q", got.Arch)
	}
	if got.Hash != "" {
		t.Fatalf("a Dockerfile label that is not 12 hex digits survived: %q", got.Hash)
	}

	// Arch and Hash are an image's word too: a markup or oversized value is dropped.
	for _, bad := range []string{"<script>", "AMD64", "a b", strings.Repeat("a", 17), ""} {
		js := `{"Architecture":` + strconv.Quote(bad) + `,"Config":{"Labels":{"` + LabelHash + `":` + strconv.Quote("<i>"+bad) + `}}}`
		bin, _ := fakeDocker(t, "cat <<'EOF'\n"+js+"\nEOF\n")
		got, err := Docker{Bin: bin}.Describe(context.Background(), "x")
		if err != nil || got.Arch != "" || got.Hash != "" {
			t.Fatalf("arch %q: got %+v, %v", bad, got, err)
		}
	}
}

func TestImageInfoJSONNames(t *testing.T) {
	b, err := json.Marshal(ImageInfo{Present: true, ID: "i", RepoDigests: []string{"r"}, Created: time.Unix(1, 0).UTC(),
		Arch: "arm64", Hash: "h", ClaudeCode: "c", DiffIDs: []string{"d"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"present", "id", "repo_digests", "created", "arch", "hash", "claude_code", "diff_ids"} {
		if !strings.Contains(string(b), `"`+k+`":`) {
			t.Errorf("no %q in %s", k, b)
		}
	}
	if b, _ := json.Marshal(ImageInfo{}); strings.Contains(string(b), "created") {
		t.Errorf("a zero Created must be omitted: %s", b)
	}
}

func TestPublishedDigest(t *testing.T) {
	hex64 := strings.Repeat("a", 64)
	exact := PublishedRepo + "@sha256:" + hex64
	for _, in := range []string{
		exact,
		PublishedRepo + ":2026-12-01-abc1234@sha256:" + hex64,
		"GHCR.IO/culiops/culibox@sha256:" + hex64,
		"ghcr.io:443/culiops/culibox@sha256:" + hex64,
		"GHCR.io:443/culiops/culibox:base@sha256:" + hex64,
		"ghcr.io:0443/culiops/culibox@sha256:" + hex64,
		"ghcr.io:00443/culiops/culibox@sha256:" + hex64,
	} {
		got, ok := PublishedDigest(in)
		if !ok || got != exact {
			t.Errorf("PublishedDigest(%q) = %q, %v; want %q, true", in, got, ok, exact)
		}
	}
	for _, in := range []string{
		"",
		PublishedRepo + ":base",
		"ghcr.io:5000/culiops/culibox@sha256:" + hex64,
		"ghcr.io:4430/culiops/culibox@sha256:" + hex64,
		"ghcr.io:/culiops/culibox@sha256:" + hex64,
		"ghcr.io/CULIOPS/culibox@sha256:" + hex64,
		"ghcr.io/culiops/Culibox@sha256:" + hex64,
		"ghcr.io/culiops/agent-box@sha256:" + hex64,
		"ghcr.io/culiops/culibox-cache@sha256:" + hex64,
		"ghcr.io/culiops/culibox/x@sha256:" + hex64,
		PublishedRepo + "@sha256:" + hex64[:63],
		PublishedRepo + "@sha256:" + strings.Repeat("A", 64),
		PublishedRepo + "@sha256:" + hex64 + "a",
		PublishedRepo + ":@sha256:" + hex64,
		PublishedRepo + ":a b@sha256:" + hex64,
		PublishedRepo + "@sha256:" + hex64 + "\n",
	} {
		if got, ok := PublishedDigest(in); ok || got != "" {
			t.Errorf("PublishedDigest(%q) = %q, %v; want \"\", false", in, got, ok)
		}
	}
}

// gcloud runs on the image's own python3, not on the one it bundles, so its pin
// names the Python versions it takes. This fails when a new base image or a new
// gcloud leaves that range.
func TestShippedGcloudPythonFitsTheImage(t *testing.T) {
	// Debian's python3, by the release the image is built on.
	pythons := map[string]string{"bookworm": "3.11"}
	var final string
	for _, in := range dockerfileInstructions() {
		if strings.HasPrefix(in, "FROM ") {
			final = in
		}
	}
	m := regexp.MustCompile(`^FROM node:[0-9]+-([a-z]+)-slim@sha256:`).FindStringSubmatch(final)
	if m == nil {
		t.Fatalf("the final stage is not a node Debian image: %q", final)
	}
	python, ok := pythons[m[1]]
	if !ok {
		t.Fatalf("Debian %s: add its Python here", m[1])
	}
	low, high := library.ShippedToolPython("gcloud")
	minor := func(v string) int {
		rest, ok := strings.CutPrefix(v, "3.")
		n, err := strconv.Atoi(rest)
		if !ok || err != nil {
			t.Fatalf("not a Python 3 version: %q", v)
		}
		return n
	}
	if got := minor(python); got < minor(low) || got > minor(high) {
		t.Errorf("the image has Python %s; the shipped gcloud takes %s to %s", python, low, high)
	}
}

// The tools CuliBox can install are not in the image, so the list a reader has of
// them is not the generated BOX-IMAGE.md: it is the table under Tools in
// FEATURES.md. It names every shipped tool, its version, the hosts its files come
// from and where each fingerprint comes from. The licence is not in code.
func TestFeaturesListsShippedTools(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "FEATURES.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(doc), "| Tool | Version | Licence | Download from | Where the fingerprint comes from |\n")
	if !ok {
		t.Fatal("docs/FEATURES.md has no table of the shipped tools")
	}
	rows := map[string][]string{} // by tool name: the cells after the first
	for i, line := range strings.Split(table, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			break
		}
		if i == 0 {
			continue // the rule under the head
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for j := range cells {
			cells[j] = strings.TrimSpace(cells[j])
		}
		m := regexp.MustCompile("^`([a-z0-9_-]+)`").FindStringSubmatch(cells[0])
		if len(cells) != 5 || m == nil {
			t.Fatalf("not a row of the table: %q", line)
		}
		if rows[m[1]] != nil {
			t.Errorf("%s has two rows", m[1])
		}
		rows[m[1]] = cells
	}
	shipped := library.ShippedTools()
	if len(rows) != len(shipped) {
		t.Errorf("the table has %d tools, CuliBox ships %d", len(rows), len(shipped))
	}
	// What the pins were read from, by host (internal/library/shipped_tools.go).
	sources := map[string]string{"github.com": "GitHub release API", "dl.google.com": "the downloaded file"}
	for _, e := range shipped {
		cells := rows[e.Name]
		if cells == nil {
			t.Errorf("%s: no row", e.Name)
			continue
		}
		for _, p := range e.Tool.Programs {
			if !strings.Contains(cells[0], "`"+p.Name+"`") {
				t.Errorf("%s: the row does not name the program %s", e.Name, p.Name)
			}
		}
		if cells[1] != e.Tool.Version {
			t.Errorf("%s: the table says version %q, CuliBox ships %q", e.Name, cells[1], e.Tool.Version)
		}
		if cells[2] == "" {
			t.Errorf("%s: no licence", e.Name)
		}
		for _, f := range e.Tool.Files {
			u, err := url.Parse(f.URL)
			if err != nil {
				t.Fatal(err)
			}
			if cells[3] != u.Host || cells[4] != sources[u.Host] {
				t.Errorf("%s: the table says %q and %q for a file from %s", e.Name, cells[3], cells[4], u.Host)
			}
		}
	}
}

// TestLibraryShippedVersionsMatchTheImage pins the Library's compiled table of
// shipped MCP servers to the Dockerfile: a version bump there fails this test
// until internal/library/shipped.go follows.
func TestLibraryShippedVersionsMatchTheImage(t *testing.T) {
	ins := dockerfileInstructions()
	shipped := map[string]library.Entry{}
	for _, e := range library.Shipped() {
		if e.Source.Type == "image" { // a shipped tool is not in the image
			shipped[e.Name] = e
		}
	}
	args := library.ShippedVersionArgs()
	if len(args) != len(shipped) {
		t.Fatalf("ShippedVersionArgs has %d names, Shipped has %d entries", len(args), len(shipped))
	}
	for name, arg := range args {
		e, ok := shipped[name]
		if !ok {
			t.Errorf("ShippedVersionArgs names %q, which is not a shipped entry", name)
			continue
		}
		prefix := "ARG " + arg + "="
		var found []string
		for _, in := range ins {
			if v, ok := strings.CutPrefix(in, prefix); ok {
				found = append(found, v)
			}
		}
		if len(found) != 1 {
			t.Errorf("%s: want exactly one %s in the Dockerfile, found %d", name, prefix, len(found))
			continue
		}
		if e.Version.Label != found[0] {
			t.Errorf("%s: shipped version %q, Dockerfile %s%s", name, e.Version.Label, prefix, found[0])
		}
	}
	runs := ""
	for _, in := range ins {
		if strings.HasPrefix(in, "RUN ") {
			runs += in + "\n"
		}
	}
	// A command counts as a word of the RUN lines: a longer name that only
	// contains it does not.
	words := strings.FieldsFunc(runs, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	})
	for _, cmd := range library.ShippedCommands() {
		if !slices.Contains(words, cmd) {
			t.Errorf("shipped command %q appears in no RUN line of the Dockerfile", cmd)
		}
	}
	for _, e := range shipped {
		if e.Source.Command != "" && e.Name != "playwright" && !slices.Contains(library.ShippedCommands(), e.Source.Command) {
			t.Errorf("%s: command %q is not in ShippedCommands", e.Name, e.Source.Command)
		}
	}
}
