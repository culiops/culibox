package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/boxattest"
	"github.com/culiops/culibox/internal/config"
)

var setupNow = time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)

// setupDocker is a fake docker for `box setup`: a daemon of arch arm64 that
// holds the given images (ref -> "arch|hash"). It logs argv and never builds.
// A pull of a ref in pullOK succeeds and makes that image present (ref ->
// "arch|hash"); a pull of any other ref exits 1 as a registry refusal.
func setupDocker(t *testing.T, images map[string]string, pullOK ...map[string]string) (boximage.Docker, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	bin := filepath.Join(dir, "docker")
	pulls := map[string]string{}
	for _, m := range pullOK {
		for ref, out := range m {
			pulls[ref] = out
		}
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + log + "\n" +
		"case \"$*\" in\n*version*) echo arm64; exit 0;;\n\"tag \"*) exit 0;;\n\"build \"*) cat >/dev/null; exit 0;;\nesac\n" +
		"last=\"\"; for a; do last=$a; done\n" +
		"case \"$1\" in\npull)\n  case \"$last\" in\n"
	i := 0
	for ref := range pulls {
		script += fmt.Sprintf("    %s) touch %s/pulled-%d; echo pulled; exit 0;;\n", ref, dir, i)
		i++
	}
	script += "    *) echo 'Error response from daemon: denied' >&2; exit 1;;\n  esac;;\nesac\ncase \"$last\" in\n"
	refs := map[string]bool{}
	for ref := range images {
		refs[ref] = true
	}
	for ref := range pulls {
		refs[ref] = true
	}
	idx := map[string]int{}
	i = 0
	for ref := range pulls {
		idx[ref] = i
		i++
	}
	for ref := range refs {
		script += "  " + ref + ")\n"
		if out, ok := pulls[ref]; ok {
			script += fmt.Sprintf("    if [ -f %s/pulled-%d ]; then echo '%s'; exit 0; fi\n", dir, idx[ref], out)
		}
		if out, ok := images[ref]; ok {
			script += "    echo '" + out + "'; exit 0\n"
		}
		script += "    echo \"Error: No such image: $last\" >&2; exit 1;;\n"
	}
	script += "  *) echo \"Error: No such image: $last\" >&2; exit 1;;\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return boximage.Docker{Bin: bin}, log
}

func argvLog(t *testing.T, log string) string {
	t.Helper()
	b, _ := os.ReadFile(log)
	return string(b)
}

func buildLines(log string) []string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "build ") {
			out = append(out, l)
		}
	}
	return out
}

func pullLines(log string) []string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "pull ") {
			out = append(out, l)
		}
	}
	return out
}

const (
	repo     = "culiops/agent-box"
	baseRef  = repo + ":base"
	datedRef = repo + ":2026-10-18"
)

func current() string { return "arm64|" + boximage.Hash() }

func TestBoxSetupUnpinnedBuildsBaseAndDated(t *testing.T) {
	d, log := setupDocker(t, nil)
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, baseRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	b := buildLines(argvLog(t, log))
	if len(b) != 1 || !strings.Contains(b[0], "-t "+datedRef+" -t "+baseRef+" -") {
		t.Fatalf("build argv: %v", b)
	}
	for _, want := range []string{"PASS image: built " + datedRef, baseRef + " now points at " + datedRef,
		`pin this instance: set "box_image": "` + datedRef + `" in its config`} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("output missing %q:\n%s", want, w.String())
		}
	}
}

func TestBoxSetupUnpinnedCurrentDoesNotBuild(t *testing.T) {
	d, log := setupDocker(t, map[string]string{baseRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, baseRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(buildLines(argvLog(t, log))) != 0 || !strings.Contains(w.String(), "PASS image: "+baseRef+" is current") {
		t.Fatalf("log %q out %q", argvLog(t, log), w.String())
	}
}

func TestBoxSetupUnpinnedRebuildBuildsBaseAndDated(t *testing.T) {
	d, log := setupDocker(t, map[string]string{baseRef: current(), datedRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, baseRef, true, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	b := buildLines(argvLog(t, log))
	if len(b) != 1 || !strings.Contains(b[0], "-t "+datedRef+".2 -t "+baseRef+" -") {
		t.Fatalf("build argv: %v", b)
	}
}

func TestBoxSetupPinnedRebuildNeverMovesPinOrBase(t *testing.T) {
	d, log := setupDocker(t, map[string]string{datedRef: current(), baseRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, datedRef, true, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	b := buildLines(argvLog(t, log))
	if len(b) != 1 || strings.Count(b[0], "-t ") != 1 || !strings.Contains(b[0], "-t "+datedRef+".2 -") {
		t.Fatalf("build argv: %v", b)
	}
	if strings.Contains(b[0], ":base") || strings.Contains(b[0], "-t "+datedRef+" ") {
		t.Fatalf("a pinned rebuild moved the pin or :base: %s", b[0])
	}
	if !strings.Contains(w.String(), "stays on "+datedRef) || !strings.Contains(w.String(), `"box_image": "`+datedRef+`.2"`) {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxSetupMissingPinNeverBuilds(t *testing.T) {
	d, log := setupDocker(t, nil)
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, datedRef, false, setupNow, "linux", &w); rc != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("a missing pin was built: %s", argvLog(t, log))
	}
	if !strings.Contains(w.String(), "FAIL image:") || !strings.Contains(w.String(), "never rebuilds or pulls") {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxSetupWrongArchPinNeverBuilds(t *testing.T) {
	d, log := setupDocker(t, map[string]string{datedRef: "amd64|" + boximage.Hash()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, datedRef, false, setupNow, "linux", &w); rc != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("a wrong-arch pin was built: %s", argvLog(t, log))
	}
}

func TestBoxSetupPinnedCurrentIsPass(t *testing.T) {
	d, log := setupDocker(t, map[string]string{datedRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, datedRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(buildLines(argvLog(t, log))) != 0 || !strings.Contains(w.String(), "PASS image: "+datedRef+" is current") {
		t.Fatalf("log %q out %q", argvLog(t, log), w.String())
	}
}

func TestBoxSetupPinnedStaleWarnsAndDoesNotBuild(t *testing.T) {
	d, log := setupDocker(t, map[string]string{datedRef: "arm64|old"})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, datedRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(buildLines(argvLog(t, log))) != 0 || !strings.Contains(w.String(), "WARN image:") || !strings.Contains(w.String(), "pinned to "+datedRef) {
		t.Fatalf("log %q out %q", argvLog(t, log), w.String())
	}
}

var remoteRef = "ghcr.io/culiops/agent-box@sha256:" + strings.Repeat("a", 64)

func TestBoxSetupRemoteMissingPulls(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{remoteRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, remoteRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if p := pullLines(argvLog(t, log)); len(p) != 1 || p[0] != "pull --platform linux/arm64 "+remoteRef {
		t.Fatalf("pull lines: %v", p)
	}
	if len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("a remote image was built: %s", argvLog(t, log))
	}
	if want := "PASS image: pulled " + remoteRef + " (linux/arm64)"; !strings.Contains(w.String(), want) {
		t.Fatalf("output missing %q:\n%s", want, w.String())
	}
}

func TestBoxSetupRemoteTagWarnsMutable(t *testing.T) {
	tagRef := "ghcr.io/culiops/culibox:base"
	d, _ := setupDocker(t, nil, map[string]string{tagRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, tagRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if want := "WARN image: " + tagRef + " is a mutable tag; pin box_image by digest (ghcr.io/culiops/culibox@sha256:…)"; !strings.Contains(w.String(), want) {
		t.Fatalf("output missing %q:\n%s", want, w.String())
	}
}

func TestBoxSetupRemoteDigestDoesNotWarnMutable(t *testing.T) {
	d, _ := setupDocker(t, nil, map[string]string{remoteRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, remoteRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if strings.Contains(w.String(), "mutable tag") {
		t.Fatalf("a digest ref was called a mutable tag:\n%s", w.String())
	}
}

func TestBoxSetupRemotePullFailureNeverBuilds(t *testing.T) {
	d, log := setupDocker(t, nil)
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, remoteRef, false, setupNow, "linux", &w); rc != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("a failed pull fell back to a build: %s", argvLog(t, log))
	}
	if !strings.Contains(w.String(), "FAIL image:") || !strings.Contains(w.String(), "denied") {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxSetupRemotePulledWrongArchFails(t *testing.T) {
	d, _ := setupDocker(t, nil, map[string]string{remoteRef: "amd64|" + boximage.Hash()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, remoteRef, false, setupNow, "linux", &w); rc != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if !strings.Contains(w.String(), "FAIL image:") || !strings.Contains(w.String(), "pin the multi-arch index digest") {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxSetupRemoteCurrentDoesNotPull(t *testing.T) {
	d, log := setupDocker(t, map[string]string{remoteRef: current()}, map[string]string{remoteRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, remoteRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(pullLines(argvLog(t, log))) != 0 || len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("a current remote image was pulled or built: %s", argvLog(t, log))
	}
	if !strings.Contains(w.String(), "PASS image: "+remoteRef+" is current") {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxSetupRemoteStaleWarnsAndDoesNotPull(t *testing.T) {
	d, log := setupDocker(t, map[string]string{remoteRef: "arm64|old"}, map[string]string{remoteRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, remoteRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(pullLines(argvLog(t, log))) != 0 || len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("a stale remote image was pulled or built: %s", argvLog(t, log))
	}
	if !strings.Contains(w.String(), "WARN image:") || !strings.Contains(w.String(), "pull a newer digest from ghcr") {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxSetupRemoteRebuildRefused(t *testing.T) {
	d, log := setupDocker(t, map[string]string{remoteRef: current()}, map[string]string{remoteRef: current()})
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, remoteRef, true, setupNow, "linux", &w); rc != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(pullLines(argvLog(t, log))) != 0 || len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("a refused rebuild still ran docker: %s", argvLog(t, log))
	}
	if want := "FAIL image: " + remoteRef + " comes from a registry; CuliBox pulls it and never builds it"; !strings.Contains(w.String(), want) {
		t.Fatalf("output missing %q:\n%s", want, w.String())
	}
}

func TestBoxSetupLocalNameNeverPulls(t *testing.T) {
	d, log := setupDocker(t, nil)
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, baseRef, false, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(buildLines(argvLog(t, log))) != 1 || len(pullLines(argvLog(t, log))) != 0 {
		t.Fatalf("want one build and no pull: %s", argvLog(t, log))
	}
}

// A missing pin must never be built in place, even though its dated tag is
// free: the pin counts as taken, so -rebuild takes the next suffix.
func TestBoxSetupMissingPinRebuildNeverBuildsThePin(t *testing.T) {
	d, log := setupDocker(t, nil)
	var w bytes.Buffer
	if rc := boxSetupImage(context.Background(), d, datedRef, true, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	b := buildLines(argvLog(t, log))
	if len(b) != 1 || strings.Count(b[0], "-t ") != 1 || !strings.Contains(b[0], "-t "+datedRef+".2 -") {
		t.Fatalf("build argv: %v", b)
	}
	if strings.Contains(b[0], ":base") || strings.Contains(b[0], "-t "+datedRef+" ") {
		t.Fatalf("a missing pin was built in place: %s", b[0])
	}
	if !strings.Contains(w.String(), "stays on "+datedRef) {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxStatusPinnedMissingDoesNotRepeatTheImage(t *testing.T) {
	d, _ := setupDocker(t, nil)
	var w bytes.Buffer
	if rc := boxImageStatus(context.Background(), d, datedRef, &w); rc != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if strings.Contains(w.String(), datedRef+": pinned") || !strings.HasPrefix(w.String(), "FAIL image: pinned box image "+datedRef) {
		t.Fatalf("output: %s", w.String())
	}
}

// With box_image unset, `box setup` and `box status` adopt the legacy default
// before they inspect; a pinned box_image is never adopted.
func TestAdoptDefaultImageForTheCLI(t *testing.T) {
	d, log := setupDocker(t, map[string]string{config.LegacyDefaultBoxImage: current()})
	var w bytes.Buffer
	adoptDefaultImage(context.Background(), d, config.Config{}, &w)
	if want := "tag " + config.LegacyDefaultBoxImage + " " + config.DefaultBoxImage; !strings.Contains(argvLog(t, log), want) {
		t.Fatalf("no %q in:\n%s", want, argvLog(t, log))
	}
	if want := "box image: tagged culiops/agent-box:base as culiops/culibox:base (kept the old tag)"; !strings.Contains(w.String(), want) {
		t.Fatalf("output missing %q:\n%s", want, w.String())
	}
	d, log = setupDocker(t, map[string]string{config.LegacyDefaultBoxImage: current()})
	w.Reset()
	adoptDefaultImage(context.Background(), d, config.Config{BoxImage: datedRef}, &w)
	if argvLog(t, log) != "" || w.Len() != 0 {
		t.Fatalf("a pinned box_image must not touch docker: %q %q", argvLog(t, log), w.String())
	}

	// A daemon that does not answer: no line. No legacy image was seen, so the old WARN would
	// name an image the user never had; the image check that follows says what is wrong.
	down := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(down, []byte("#!/bin/sh\necho 'Cannot connect to the Docker daemon at unix:///x' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.Reset()
	adoptDefaultImage(context.Background(), boximage.Docker{Bin: down}, config.Config{}, &w)
	if w.Len() != 0 {
		t.Fatalf("an inspect error must print nothing here: %q", w.String())
	}

	// A failed `docker tag` is still a WARN: nothing later would explain it.
	tagFails := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"image inspect\" ]; then\n" +
		"case \"$*\" in\n*" + config.LegacyDefaultBoxImage + "*) echo '[{\"Id\":\"sha256:x\"}]'; exit 0;;\n" +
		"*) echo 'Error: No such image: x' >&2; exit 1;;\nesac\nfi\n" +
		"if [ \"$1\" = tag ]; then echo 'tag refused' >&2; exit 1; fi\nexit 0\n"
	if err := os.WriteFile(tagFails, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w.Reset()
	adoptDefaultImage(context.Background(), boximage.Docker{Bin: tagFails}, config.Config{}, &w)
	if want := "WARN image: could not adopt " + config.LegacyDefaultBoxImage + " as " + config.DefaultBoxImage; !strings.Contains(w.String(), want) {
		t.Fatalf("a failed tag must keep the WARN %q:\n%s", want, w.String())
	}
}

// CLI-N6: on Linux, a stopped or not-permitted daemon is the first and only line, with its fix.
func TestBoxSetupAndStatusSayWhyTheDaemonCannotBeUsed(t *testing.T) {
	for _, tc := range []struct{ name, stderr, want string }{
		{"stopped", stoppedText, "FAIL docker: Docker is not running. Start the Docker service (for example `sudo systemctl start docker`).\n"},
		{"not permitted", deniedText, "FAIL docker: no permission to use Docker. Add your user to the docker group, then sign in again.\n"},
	} {
		for _, sub := range []string{"setup", "status"} {
			var w bytes.Buffer
			rc := runBoxLinux(cliArgs{Cmd: "box", Sub: sub}, config.Config{DockerBin: daemonDocker(t, tc.stderr, 1)}, t.TempDir(), nil, &w)
			if rc != 1 || w.String() != tc.want {
				t.Errorf("%s %s: rc %d, output %q, want %q", tc.name, sub, rc, w.String(), tc.want)
			}
		}
	}
}

// An unclassified failure prints docker's own words, never a bare exit status.
func TestBoxStatusShowsDockersOwnWords(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\ncase \"$1\" in\nversion) echo 'Error response from daemon: client version 1.99 is too new' >&2; exit 1;;\nesac\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	rc := runBoxLinux(cliArgs{Cmd: "box", Sub: "status"}, config.Config{DockerBin: bin}, t.TempDir(), nil, &w)
	if want := "FAIL image: docker version: exit status 1: Error response from daemon: client version 1.99 is too new\n"; rc != 1 || !strings.Contains(w.String(), want) {
		t.Fatalf("rc %d, output:\n%s", rc, w.String())
	}
}

// publishedRef is a baked release ref (boximage.Published) for the tests below.
var publishedRef = boximage.PublishedRepo + "@sha256:" + strings.Repeat("a", 64)

const defaultDated = "culiops/culibox:2026-10-18"

func TestPullFromOnlyForTheUnsetDefault(t *testing.T) {
	def := config.DefaultBoxImage
	cases := []struct {
		cfgImage, image, published string
		rebuild                    bool
		want                       string
	}{
		{"", def, publishedRef, false, publishedRef},
		{def, def, publishedRef, false, ""}, // set explicitly: never pulled
		{"", def, "", false, ""},            // a source build
		{"", def, publishedRef, true, ""},   // -rebuild builds here
		{"", "culiops/culibox:other", publishedRef, false, ""},
	}
	for _, c := range cases {
		if got := pullFrom(c.cfgImage, c.image, c.published, c.rebuild); got != c.want {
			t.Errorf("pullFrom(%q, %q, %q, %v) = %q, want %q", c.cfgImage, c.image, c.published, c.rebuild, got, c.want)
		}
	}
}

// setupDefault runs box setup's image step for the unset default with the
// published ref as its source.
func setupDefault(t *testing.T, d boximage.Docker, rebuild bool) (int, []string, string) {
	t.Helper()
	return setupDefaultTrust(t, d, rebuild, imageTrust{})
}

func setupDefaultTrust(t *testing.T, d boximage.Docker, rebuild bool, trust imageTrust) (int, []string, string) {
	t.Helper()
	var w bytes.Buffer
	rc, refs := boxSetupImageRefs(context.Background(), d, config.DefaultBoxImage, pullFrom("", config.DefaultBoxImage, publishedRef, rebuild), rebuild, trust, setupNow, "linux", &w)
	return rc, refs, w.String()
}

func tagLines(log string) []string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "tag ") {
			out = append(out, l)
		}
	}
	return out
}

func TestBoxSetupDefaultPullsPublished(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	rc, refs, out := setupDefault(t, d, false)
	if rc != 0 {
		t.Fatalf("rc %d: %s", rc, out)
	}
	if p := pullLines(argvLog(t, log)); len(p) != 1 || p[0] != "pull --platform linux/arm64 "+publishedRef {
		t.Fatalf("pull lines: %v", p)
	}
	if tg := tagLines(argvLog(t, log)); len(tg) != 1 || tg[0] != "tag "+publishedRef+" "+config.DefaultBoxImage {
		t.Fatalf("tag lines: %v", tg)
	}
	if b := buildLines(argvLog(t, log)); len(b) != 0 {
		t.Fatalf("built after a good pull: %v", b)
	}
	for _, want := range []string{"PASS image: pulled " + publishedRef + " (linux/arm64)",
		"pulling " + publishedRef + " for linux/arm64 (about 4 GB, first time only) ...",
		"PASS image: " + config.DefaultBoxImage + " now points at " + publishedRef,
		`pin this instance: set "box_image": "` + publishedRef + `" in its config`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if len(refs) != 2 || refs[0] != config.DefaultBoxImage || refs[1] != publishedRef {
		t.Fatalf("refs = %v, want the default name and the pulled ref", refs)
	}
}

func TestBoxSetupDefaultCurrentDoesNotPull(t *testing.T) {
	d, log := setupDocker(t, map[string]string{config.DefaultBoxImage: current()}, map[string]string{publishedRef: current()})
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 || !strings.Contains(out, "is current") {
		t.Fatalf("rc %d: %s", rc, out)
	}
	if len(pullLines(argvLog(t, log)))+len(buildLines(argvLog(t, log)))+len(tagLines(argvLog(t, log))) != 0 {
		t.Fatalf("a current default was replaced: %s", argvLog(t, log))
	}
}

func TestBoxSetupDefaultStalePulls(t *testing.T) {
	d, log := setupDocker(t, map[string]string{config.DefaultBoxImage: "arm64|000000000000"}, map[string]string{publishedRef: current()})
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 || len(pullLines(argvLog(t, log))) != 1 || len(tagLines(argvLog(t, log))) != 1 || len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("rc %d, argv:\n%s\nout:\n%s", rc, argvLog(t, log), out)
	}
}

func TestBoxSetupDefaultWrongArchPulls(t *testing.T) {
	d, log := setupDocker(t, map[string]string{config.DefaultBoxImage: "amd64|" + boximage.Hash()}, map[string]string{publishedRef: current()})
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 || len(pullLines(argvLog(t, log))) != 1 || len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("rc %d, argv:\n%s\nout:\n%s", rc, argvLog(t, log), out)
	}
}

// The default name was removed but the pulled image is still in the store: the
// pull is cheap, and the name is given back.
func TestBoxSetupDefaultDigestPresentTags(t *testing.T) {
	d, log := setupDocker(t, map[string]string{publishedRef: current()})
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 || len(tagLines(argvLog(t, log))) != 1 || len(buildLines(argvLog(t, log))) != 0 ||
		len(pullLines(argvLog(t, log))) != 0 || !strings.Contains(out, "is already here") {
		t.Fatalf("rc %d, argv:\n%s\nout:\n%s", rc, argvLog(t, log), out)
	}
}

func TestBoxSetupDefaultPullFailsBuilds(t *testing.T) {
	d, log := setupDocker(t, nil)
	rc, refs, out := setupDefault(t, d, false)
	if rc != 0 {
		t.Fatalf("rc %d: %s", rc, out)
	}
	for _, want := range []string{"WARN image: could not use the published image " + publishedRef, "denied", "building it here instead"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	b := buildLines(argvLog(t, log))
	if len(b) != 1 || !strings.Contains(b[0], "-t "+defaultDated+" -t "+config.DefaultBoxImage+" -") {
		t.Fatalf("build argv: %v", b)
	}
	if len(tagLines(argvLog(t, log))) != 0 {
		t.Fatalf("tagged after a failed pull: %s", argvLog(t, log))
	}
	if len(refs) != 2 || refs[0] != defaultDated {
		t.Fatalf("refs = %v, want the build's tags", refs)
	}
}

func TestBoxSetupDefaultForeignLabelBuilds(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: "arm64|ffffffffffff"})
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 || !strings.Contains(out, "could not use the published image") || !strings.Contains(out, "Dockerfile") {
		t.Fatalf("rc %d: %s", rc, out)
	}
	if len(tagLines(argvLog(t, log))) != 0 || len(buildLines(argvLog(t, log))) != 1 {
		t.Fatalf("argv:\n%s", argvLog(t, log))
	}
}

func TestBoxSetupDefaultPulledWrongArchBuilds(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: "amd64|" + boximage.Hash()})
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 || !strings.Contains(out, "could not use the published image") {
		t.Fatalf("rc %d: %s", rc, out)
	}
	if len(tagLines(argvLog(t, log))) != 0 || len(buildLines(argvLog(t, log))) != 1 {
		t.Fatalf("argv:\n%s", argvLog(t, log))
	}
}

func TestBoxSetupDefaultRebuildNeverPulls(t *testing.T) {
	d, log := setupDocker(t, map[string]string{config.DefaultBoxImage: current()}, map[string]string{publishedRef: current()})
	rc, _, out := setupDefault(t, d, true)
	if rc != 0 || len(pullLines(argvLog(t, log))) != 0 || len(buildLines(argvLog(t, log))) != 1 {
		t.Fatalf("rc %d, argv:\n%s\nout:\n%s", rc, argvLog(t, log), out)
	}
}

func TestBoxSetupDefaultTagFailureFails(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	wrap := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\nif [ \"$1\" = tag ]; then printf '%s\\n' \"$*\" >> " + log + "; echo 'Error: no space left' >&2; exit 1; fi\nexec " + d.Bin + " \"$@\"\n"
	if err := os.WriteFile(wrap, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d.Bin = wrap
	rc, refs, out := setupDefault(t, d, false)
	if rc != 1 || refs != nil || !strings.Contains(out, "FAIL image") || !strings.Contains(out, "no space left") {
		t.Fatalf("rc %d refs %v: %s", rc, refs, out)
	}
	if len(buildLines(argvLog(t, log))) != 0 {
		t.Fatalf("built after a failed tag: %s", argvLog(t, log))
	}
}

// boxSetupAndPrune takes the source from the binary: only an unset box_image
// pulls; the same name set explicitly builds.
func TestBoxSetupAndPruneDefaultUsesPublished(t *testing.T) {
	old := publishedBoxImage
	t.Cleanup(func() { publishedBoxImage = old })
	publishedBoxImage = func() string { return publishedRef }
	for _, c := range []struct {
		cfgImage string
		pulls    int
	}{{"", 1}, {config.DefaultBoxImage, 0}} {
		d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
		var w bytes.Buffer
		src := pinSource{cfg: config.Config{BoxImage: c.cfgImage}}
		if rc := boxSetupAndPrune(context.Background(), d, config.DefaultBoxImage, cliArgs{NoPrune: true}, src, setupNow, "linux", &w); rc != 0 {
			t.Fatalf("box_image %q: rc %d: %s", c.cfgImage, rc, w.String())
		}
		if got := len(pullLines(argvLog(t, log))); got != c.pulls {
			t.Errorf("box_image %q: %d pulls, want %d:\n%s", c.cfgImage, got, c.pulls, argvLog(t, log))
		}
		if c.pulls == 0 && len(buildLines(argvLog(t, log))) != 1 {
			t.Errorf("box_image %q: want a build:\n%s", c.cfgImage, argvLog(t, log))
		}
	}
}

// --- image provenance before pinning (#356 B6) ---

func provErr(k boxattest.Kind) error {
	e := &boxattest.Error{Kind: k, Err: errors.New("the check said no")}
	if k == boxattest.Unreachable {
		e.Host = "api.github.com"
	}
	return e
}

func noPullTagBuild(t *testing.T, log string) {
	t.Helper()
	l := argvLog(t, log)
	if n := len(pullLines(l)) + len(tagLines(l)) + len(buildLines(l)); n != 0 {
		t.Fatalf("a failed or skipped check still reached docker:\n%s", l)
	}
}

func TestSetupPublishedVerifiesBeforePull(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	old := imageProvenance
	t.Cleanup(func() { imageProvenance = old })
	var calls []string
	pullsAtCall := -1
	imageProvenance = func(_ context.Context, ref, _ string) error {
		calls = append(calls, ref)
		pullsAtCall = len(pullLines(argvLog(t, log)))
		return nil
	}
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 {
		t.Fatalf("rc %d: %s", rc, out)
	}
	if len(calls) != 1 || calls[0] != publishedRef || pullsAtCall != 0 {
		t.Fatalf("calls %v, pulls before the call %d", calls, pullsAtCall)
	}
	if len(pullLines(argvLog(t, log))) != 1 {
		t.Fatalf("argv:\n%s", argvLog(t, log))
	}
	want := "PASS image: " + publishedRef + " has build provenance from culiops/culibox's box-image workflow on main"
	if !strings.Contains(out, want) {
		t.Fatalf("output missing %q:\n%s", want, out)
	}
}

func TestSetupPublishedUnverifiedNeverPullsOrBuilds(t *testing.T) {
	for _, k := range []boxattest.Kind{boxattest.WrongSigner, boxattest.Invalid, boxattest.NoAttestation, boxattest.Unreachable, boxattest.RateLimited, boxattest.Unexpected} {
		d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
		stubProvenance(t, provErr(k))
		rc, refs, out := setupDefault(t, d, false)
		if rc != 1 || refs != nil {
			t.Fatalf("%v: rc %d refs %v: %s", k, rc, refs, out)
		}
		noPullTagBuild(t, log)
		if !strings.Contains(out, "image provenance: ") || !strings.Contains(out, "FAIL image: ") {
			t.Fatalf("%v: output: %s", k, out)
		}
	}
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	stubProvenance(t, provErr(boxattest.WrongSigner))
	_, _, out := setupDefault(t, d, false)
	noPullTagBuild(t, log)
	if !strings.Contains(out, "image provenance: ") || !strings.Contains(out, "FAIL image: the published image's build provenance is not from") {
		t.Fatalf("output: %s", out)
	}
	if strings.Contains(out, "building it here instead") || strings.Contains(out, "PASS image") {
		t.Fatalf("output carries a pass or a fallback: %s", out)
	}
}

// A plain error (not a boxattest one) is still a failed check.
func TestSetupPublishedUnknownErrorFailsClosed(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	stubProvenance(t, errors.New("boom\x1b[31m"))
	rc, _, out := setupDefault(t, d, false)
	if rc != 1 {
		t.Fatalf("rc %d: %s", rc, out)
	}
	noPullTagBuild(t, log)
	if strings.Contains(out, "\x1b") || !strings.Contains(out, "FAIL image: could not check") {
		t.Fatalf("output: %q", out)
	}
}

func TestSetupPublishedPresentUnverifiedFailsClosed(t *testing.T) {
	d, log := setupDocker(t, map[string]string{publishedRef: current()})
	stubProvenance(t, provErr(boxattest.Unreachable))
	rc, refs, out := setupDefault(t, d, false)
	if rc != 1 || refs != nil {
		t.Fatalf("rc %d refs %v: %s", rc, refs, out)
	}
	noPullTagBuild(t, log)
	if !strings.Contains(out, "-allow-unverified-image") {
		t.Fatalf("output: %s", out)
	}
}

func TestSetupPublishedAllowUnverifiedSkips(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	refs := stubProvenance(t, provErr(boxattest.WrongSigner))
	rc, _, out := setupDefaultTrust(t, d, false, imageTrust{allowUnverified: true})
	if rc != 0 || len(*refs) != 0 {
		t.Fatalf("rc %d, stub called with %v: %s", rc, *refs, out)
	}
	if want := "WARN image: -allow-unverified-image: using " + publishedRef + " without checking its build provenance"; !strings.Contains(out, want) {
		t.Fatalf("output missing %q:\n%s", want, out)
	}
	if len(pullLines(argvLog(t, log))) != 1 || len(tagLines(argvLog(t, log))) != 1 {
		t.Fatalf("argv:\n%s", argvLog(t, log))
	}
}

func TestSetupDefaultCurrentNeverVerifies(t *testing.T) {
	d, log := setupDocker(t, map[string]string{config.DefaultBoxImage: current()}, map[string]string{publishedRef: current()})
	refs := stubProvenance(t, provErr(boxattest.WrongSigner))
	rc, _, out := setupDefault(t, d, false)
	if rc != 0 || len(*refs) != 0 {
		t.Fatalf("rc %d, stub called with %v: %s", rc, *refs, out)
	}
	noPullTagBuild(t, log)
}

func TestBoxSetupRemotePublishedPinVerifiesBeforePull(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	old := imageProvenance
	t.Cleanup(func() { imageProvenance = old })
	var calls []string
	pullsAtCall := -1
	imageProvenance = func(_ context.Context, ref, _ string) error {
		calls = append(calls, ref)
		pullsAtCall = len(pullLines(argvLog(t, log)))
		return nil
	}
	var w bytes.Buffer
	rc, refs := boxSetupImageRefs(context.Background(), d, publishedRef, "", false, imageTrust{}, setupNow, "linux", &w)
	if rc != 0 || len(refs) != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(calls) != 1 || calls[0] != publishedRef || pullsAtCall != 0 || len(pullLines(argvLog(t, log))) != 1 {
		t.Fatalf("calls %v, pulls before the call %d, argv:\n%s", calls, pullsAtCall, argvLog(t, log))
	}
	if !strings.Contains(w.String(), "PASS image: "+publishedRef+" has build provenance") {
		t.Fatalf("output: %s", w.String())
	}

	// A refused check: no pull, and the line names the current ref.
	other := boximage.PublishedRepo + "@sha256:" + strings.Repeat("b", 64)
	d, log = setupDocker(t, nil, map[string]string{publishedRef: current()})
	stubProvenance(t, provErr(boxattest.NoAttestation))
	w.Reset()
	rc, refs = boxSetupImageRefs(context.Background(), d, publishedRef, "", false, imageTrust{current: other}, setupNow, "linux", &w)
	if rc != 1 || refs != nil {
		t.Fatalf("rc %d refs %v: %s", rc, refs, w.String())
	}
	noPullTagBuild(t, log)
	if want := `set "box_image": "` + other + `"`; !strings.Contains(w.String(), want) {
		t.Fatalf("output missing %q:\n%s", want, w.String())
	}
}

func TestBoxSetupRemotePublishedPinPresentNotVerified(t *testing.T) {
	d, log := setupDocker(t, map[string]string{publishedRef: current()})
	refs := stubProvenance(t, provErr(boxattest.WrongSigner))
	var w bytes.Buffer
	if rc, _ := boxSetupImageRefs(context.Background(), d, publishedRef, "", false, imageTrust{}, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(*refs) != 0 {
		t.Fatalf("stub called with %v", *refs)
	}
	noPullTagBuild(t, log)
}

func TestBoxSetupRemoteOtherRepoNotVerified(t *testing.T) {
	for _, ref := range []string{remoteRef, "ghcr.io/culiops/culibox:base"} {
		d, _ := setupDocker(t, nil, map[string]string{ref: current()})
		refs := stubProvenance(t, provErr(boxattest.WrongSigner))
		var w bytes.Buffer
		if rc := boxSetupImage(context.Background(), d, ref, false, setupNow, "linux", &w); rc != 0 {
			t.Fatalf("%s: rc %d: %s", ref, rc, w.String())
		}
		if len(*refs) != 0 {
			t.Fatalf("%s: stub called with %v", ref, *refs)
		}
	}
}

func TestBoxSetupRemoteTagAndDigestVerifiesDigest(t *testing.T) {
	cases := map[string]string{
		"ghcr.io/culiops/culibox:2026-12-01-abc1234@sha256:" + strings.Repeat("a", 64): publishedRef,
		"GHCR.IO/culiops/culibox@sha256:" + strings.Repeat("a", 64):                    publishedRef,
	}
	for image, want := range cases {
		d, log := setupDocker(t, nil, map[string]string{image: current()})
		refs := stubProvenance(t, provErr(boxattest.WrongSigner))
		var w bytes.Buffer
		rc, _ := boxSetupImageRefs(context.Background(), d, image, "", false, imageTrust{}, setupNow, "linux", &w)
		if rc != 1 || len(*refs) != 1 || (*refs)[0] != want {
			t.Fatalf("%s: rc %d, stub refs %v (want %s): %s", image, rc, *refs, want, w.String())
		}
		noPullTagBuild(t, log)
	}
}

func TestBoxSetupRemoteAllowUnverifiedPulls(t *testing.T) {
	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	refs := stubProvenance(t, provErr(boxattest.WrongSigner))
	var w bytes.Buffer
	rc, _ := boxSetupImageRefs(context.Background(), d, publishedRef, "", false, imageTrust{allowUnverified: true}, setupNow, "linux", &w)
	if rc != 0 || len(*refs) != 0 || len(pullLines(argvLog(t, log))) != 1 {
		t.Fatalf("rc %d, stub %v, argv:\n%s\n%s", rc, *refs, argvLog(t, log), w.String())
	}
	if !strings.Contains(w.String(), "WARN image: -allow-unverified-image: using "+publishedRef+" without checking") {
		t.Fatalf("output: %s", w.String())
	}
}

func TestBoxSetupAndPrunePassesTheSwitch(t *testing.T) {
	old := publishedBoxImage
	t.Cleanup(func() { publishedBoxImage = old })
	publishedBoxImage = func() string { return publishedRef }

	d, log := setupDocker(t, nil, map[string]string{publishedRef: current()})
	refs := stubProvenance(t, provErr(boxattest.WrongSigner))
	var w bytes.Buffer
	src := pinSource{dataDir: t.TempDir()}
	if rc := boxSetupAndPrune(context.Background(), d, config.DefaultBoxImage, cliArgs{AllowUnverifiedImage: true, NoPrune: true}, src, setupNow, "linux", &w); rc != 0 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if len(*refs) != 0 || len(pullLines(argvLog(t, log))) != 1 {
		t.Fatalf("flag set: stub called with %v, argv:\n%s", *refs, argvLog(t, log))
	}

	d, log = setupDocker(t, nil, map[string]string{publishedRef: current()})
	var gotDir string
	oldProv := imageProvenance
	t.Cleanup(func() { imageProvenance = oldProv })
	imageProvenance = func(_ context.Context, ref, dataDir string) error {
		gotDir = dataDir
		return provErr(boxattest.WrongSigner)
	}
	w.Reset()
	if rc := boxSetupAndPrune(context.Background(), d, config.DefaultBoxImage, cliArgs{NoPrune: true}, src, setupNow, "linux", &w); rc != 1 {
		t.Fatalf("rc %d: %s", rc, w.String())
	}
	if gotDir != src.dataDir {
		t.Fatalf("dataDir %q, want %q", gotDir, src.dataDir)
	}
	noPullTagBuild(t, log)
}

func TestVerifyBeforePinDetailLineIsBounded(t *testing.T) {
	// A plain error, not a boxattest one, so nothing upstream has capped it. The
	// "é" case is longer than the line; the quote case is short but %q doubles each
	// character (200 quotes become 400 runes of escapes).
	for name, cause := range map[string]string{
		"long":    strings.Repeat("é", 1000),
		"escaped": strings.Repeat(`"`, 200),
	} {
		stubProvenance(t, errors.New(cause))
		var w bytes.Buffer
		if verifyBeforePin(context.Background(), publishedRef, true, imageTrust{}, &w) {
			t.Fatalf("%s: a failed check passed", name)
		}
		lines := strings.Split(strings.TrimRight(w.String(), "\n"), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "image provenance: ") || !strings.HasPrefix(lines[1], "FAIL image: ") {
			t.Fatalf("%s: lines: %q", name, lines)
		}
		if n := len([]rune(lines[0])); n != boxSetupLineRunes {
			t.Fatalf("%s: the detail line is %d runes, want exactly %d (cut)", name, n, boxSetupLineRunes)
		}
		if n := len([]rune(lines[1])); n > boxSetupLineRunes {
			t.Fatalf("%s: the FAIL line is %d runes", name, n)
		}
		if strings.Contains(lines[1], "é") || strings.Contains(lines[1], `\"`) {
			t.Fatalf("%s: the FAIL line carries the cause: %q", name, lines[1])
		}
	}
	// A boxattest error is bounded by its own package: it is printed whole, without a cut.
	stubProvenance(t, provErr(boxattest.WrongSigner))
	var w bytes.Buffer
	verifyBeforePin(context.Background(), publishedRef, true, imageTrust{}, &w)
	if first, _, _ := strings.Cut(w.String(), "\n"); !strings.HasSuffix(first, `the check said no"`) {
		t.Fatalf("a short detail line was cut: %q", first)
	}
}

// The offline override: the published image is already in the store and
// -allow-unverified-image is given. The name is given back with a WARN, with no
// pull, no check and no build.
func TestSetupPublishedPresentAllowUnverifiedTagsOffline(t *testing.T) {
	d, log := setupDocker(t, map[string]string{publishedRef: current()})
	refs := stubProvenance(t, provErr(boxattest.Unreachable))
	rc, got, out := setupDefaultTrust(t, d, false, imageTrust{allowUnverified: true})
	if rc != 0 || len(*refs) != 0 {
		t.Fatalf("rc %d, stub called with %v: %s", rc, *refs, out)
	}
	if want := "WARN image: -allow-unverified-image: using " + publishedRef + " without checking its build provenance"; !strings.Contains(out, want) {
		t.Fatalf("output missing %q:\n%s", want, out)
	}
	l := argvLog(t, log)
	if len(pullLines(l)) != 0 || len(buildLines(l)) != 0 || len(tagLines(l)) != 1 || tagLines(l)[0] != "tag "+publishedRef+" "+config.DefaultBoxImage {
		t.Fatalf("argv:\n%s", l)
	}
	if len(got) != 2 {
		t.Fatalf("refs %v", got)
	}
}

// The check runs under a two-minute deadline derived from the caller's context. The
// verifier is the real boxattest.New one, with only its HTTP transport replaced (in
// the test) by one that records the request context's deadline and fails: no
// network.
func TestRealImageProvenanceDeadlineIsTwoMinutes(t *testing.T) {
	old := newVerifier
	t.Cleanup(func() { newVerifier = old })
	var deadline time.Time
	var hasDeadline bool
	newVerifier = func(dir string, timeout time.Duration) (*boxattest.Verifier, error) {
		v, err := boxattest.New(dir, timeout)
		if err != nil {
			return nil, err
		}
		v.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			deadline, hasDeadline = r.Context().Deadline()
			return nil, errors.New("no network in tests")
		})}
		return v, nil
	}
	before := time.Now()
	if err := realImageProvenance(context.Background(), publishedRef, ""); err == nil {
		t.Fatal("a check with no answer passed")
	}
	if !hasDeadline {
		t.Fatal("the check ran without a deadline")
	}
	if d := deadline.Sub(before); d < 2*time.Minute-5*time.Second || d > 2*time.Minute+5*time.Second {
		t.Fatalf("deadline is %v from the call, want about 2m", d)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The real check: a failed New is a failed check, and it is built with the data
// root's sigstore-tuf cache (none without a data root) and a 30 s client timeout.
func TestRealImageProvenanceNewFailureFailsClosed(t *testing.T) {
	old := newVerifier
	t.Cleanup(func() { newVerifier = old })
	var dirs []string
	var timeouts []time.Duration
	sentinel := errors.New("no verifier")
	newVerifier = func(dir string, timeout time.Duration) (*boxattest.Verifier, error) {
		dirs = append(dirs, dir)
		timeouts = append(timeouts, timeout)
		return nil, sentinel
	}
	data := t.TempDir()
	for _, dd := range []string{data, ""} {
		if err := realImageProvenance(context.Background(), publishedRef, dd); !errors.Is(err, sentinel) {
			t.Fatalf("dataDir %q: err %v", dd, err)
		}
	}
	if dirs[0] != filepath.Join(data, "sigstore-tuf") || dirs[1] != "" || timeouts[0] != 30*time.Second || timeouts[1] != 30*time.Second {
		t.Fatalf("dirs %q timeouts %v", dirs, timeouts)
	}
}

// init's box step reaches runBox with -allow-unverified-image exactly when init was
// given it.
func TestInitBoxSetupForwardsAllowUnverified(t *testing.T) {
	old := boxRunner
	t.Cleanup(func() { boxRunner = old })
	for _, allow := range []bool{true, false} {
		var got []cliArgs
		boxRunner = func(a cliArgs, _ config.Config, _ string, _ []string, _ io.Writer) int {
			got = append(got, a)
			return 0
		}
		if rc := realInitDeps(t.TempDir(), "", false, allow).boxSetup(config.Config{}, nil, io.Discard); rc != 0 {
			t.Fatalf("rc %d", rc)
		}
		if len(got) != 1 || got[0].AllowUnverifiedImage != allow || got[0].Cmd != "box" || got[0].Sub != "setup" {
			t.Fatalf("allow=%v: runBox got %+v", allow, got)
		}
	}
}

// The pin line after an -allow-unverified-image run says the ref was not checked;
// a checked run keeps the line as it was.
func TestSetupPublishedPinLineCarriesTheOverrideReminder(t *testing.T) {
	pin := `pin this instance: set "box_image": "` + publishedRef + `" in its config`
	for _, tc := range []struct {
		name  string
		trust imageTrust
		want  string
	}{
		{"override on", imageTrust{allowUnverified: true}, pin + " (not checked)"},
		{"override off", imageTrust{}, pin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := setupDocker(t, nil, map[string]string{publishedRef: current()})
			stubProvenance(t, nil)
			rc, _, out := setupDefaultTrust(t, d, false, tc.trust)
			if rc != 0 {
				t.Fatalf("rc %d: %s", rc, out)
			}
			var line string
			for _, l := range strings.Split(out, "\n") {
				if strings.HasPrefix(l, "pin this instance:") {
					line = l
				}
			}
			if line != tc.want {
				t.Fatalf("pin line = %q, want %q", line, tc.want)
			}
			if n := len([]rune(line)); n > boxSetupLineRunes {
				t.Fatalf("pin line is %d runes", n)
			}
		})
	}
}
