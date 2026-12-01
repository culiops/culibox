package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// downDocker is a docker CLI whose daemon cannot be reached (the Mac's box VM
// is stopped or not set up yet): `info` fails with docker's own words. It
// records every argv in <dir>/log.
func downDocker(t *testing.T) (bin, logPath string) {
	t.Helper()
	dir := t.TempDir()
	bin, logPath = filepath.Join(dir, "docker"), filepath.Join(dir, "log")
	script := "#!/bin/sh\necho \"$*\" >> " + logPath + "\ncase \"$*\" in *info*) " +
		"echo 'Cannot connect to the Docker daemon at unix:///nope. Is the docker daemon running?' >&2; exit 1 ;; esac\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, logPath
}

// #385: init's VM questions (step 4's "is the VM set up?") build a box layer,
// and with the VM down docker cannot answer its runtime probe. init's output
// carries only CuliBox sentences, so no raw "box: could not read docker's
// runtimes" log line may reach it.
func TestInitVMSetUpPrintsNoRawProbeLine(t *testing.T) {
	root := shortRoot(t)
	docker, dlog := downDocker(t)
	setUp := true
	logs := captureLog(t, func() {
		setUp = initVMSetUp(config.Config{DockerBin: docker, ColimaBin: "/bin/sh"}, root, root, "darwin")
	})
	if setUp {
		t.Fatal("no setup stamp, yet the VM reads as set up")
	}
	if b, _ := os.ReadFile(dlog); !strings.Contains(string(b), "info") {
		t.Fatalf("the layer never asked docker for its runtimes (docker argv: %q); the test proves nothing", b)
	}
	if strings.Contains(logs, "docker's runtimes") {
		t.Fatalf("init printed a raw probe line: %q", logs)
	}
}

// serve keeps the note in its log: there the Manager lives on, and the line
// says why boxes wait for docker.
func TestServeKeepsTheBootProbeNote(t *testing.T) {
	root := shortRoot(t)
	docker, _ := downDocker(t)
	l, err := newBoxLayer(config.Config{DockerBin: docker, ColimaBin: "/bin/sh"}, root, root, "darwin", &fakeColima{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	note := l.bootRuntimeNote()
	if !strings.Contains(note, "box: could not read docker's runtimes") || !strings.Contains(note, "Cannot connect to the Docker daemon") ||
		!strings.Contains(note, "they are read again before the first box is created") {
		t.Fatalf("note = %q", note)
	}
}
