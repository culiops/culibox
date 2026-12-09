package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/web"
)

func TestConsumeUpgradeMarkerOnce(t *testing.T) {
	dir := t.TempDir()
	if consumeUpgradeMarker(dir) {
		t.Fatal("a missing marker counted as present")
	}
	if err := writeDoctorMarker(dir); err != nil {
		t.Fatal(err)
	}
	if !consumeUpgradeMarker(dir) {
		t.Fatal("a regular marker was not reported")
	}
	if _, err := os.Lstat(filepath.Join(dir, upgradeDoctorMarker)); !os.IsNotExist(err) {
		t.Fatalf("the marker is still there: %v", err)
	}
	if consumeUpgradeMarker(dir) {
		t.Fatal("the marker was consumed twice")
	}
}

func TestConsumeUpgradeMarkerSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "precious")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, upgradeDoctorMarker)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if consumeUpgradeMarker(dir) {
		t.Fatal("a symlink marker counted as a regular file")
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("the link is still there: %v", err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Fatalf("the link's target was touched: %q, %v", b, err)
	}
}

func TestPostUpgradeDoctorFailuresOnly(t *testing.T) {
	dir := t.TempDir()
	p := newPostUpgradeDoctor(dir, "v1.2.3")
	p.runner = func(w io.Writer, _ doctor.Input) (int, []doctor.Result) {
		io.WriteString(w, "PASS config: ok\nFAIL docker: not running\n")
		return 1, []doctor.Result{{Status: doctor.Fail, Check: "docker", Detail: "not running"}}
	}
	if got := p.Failures(); len(got) != 0 {
		t.Fatalf("Failures before Run = %v", got)
	}
	p.Run(doctor.Input{}, time.Minute)
	got := p.Failures()
	if len(got) != 1 || got[0] != (web.DoctorLine{Check: "docker", Detail: "not running"}) {
		t.Fatalf("Failures = %+v", got)
	}
	got[0].Check = "changed"
	if p.Failures()[0].Check != "docker" {
		t.Fatal("Failures returned the internal slice, not a copy")
	}
	b, err := os.ReadFile(filepath.Join(dir, upgradeLogName))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "doctor after upgrade to v1.2.3") ||
		!strings.Contains(s, "PASS config: ok") || !strings.Contains(s, "FAIL docker: not running") {
		t.Fatalf("log = %q", s)
	}
}

func TestPostUpgradeDoctorAppendsToLog(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, upgradeLogName)
	if err := os.WriteFile(logPath, []byte("the upgrade's own lines\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newPostUpgradeDoctor(dir, "v1.2.3")
	p.runner = func(io.Writer, doctor.Input) (int, []doctor.Result) { return 0, nil }
	p.Run(doctor.Input{}, time.Minute)
	b, _ := os.ReadFile(logPath)
	if !strings.HasPrefix(string(b), "the upgrade's own lines\n") {
		t.Fatalf("the upgrade's log was overwritten: %q", b)
	}
	if got := p.Failures(); len(got) != 0 {
		t.Fatalf("Failures = %v, want none", got)
	}
}

func TestPostUpgradeDoctorNoLogStillRuns(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, upgradeLogName), 0o700); err != nil { // cannot be opened as a file
		t.Fatal(err)
	}
	p := newPostUpgradeDoctor(dir, "v1")
	p.runner = func(w io.Writer, _ doctor.Input) (int, []doctor.Result) {
		io.WriteString(w, "x\n") // with no log the writer is io.Discard: the write goes nowhere and must not panic
		return 1, []doctor.Result{{Status: doctor.Fail, Check: "a", Detail: "b"}}
	}
	p.Run(doctor.Input{}, time.Minute)
	if len(p.Failures()) != 1 {
		t.Fatalf("Failures = %v", p.Failures())
	}
}

func TestPostUpgradeDoctorTimeout(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	p := newPostUpgradeDoctor(t.TempDir(), "v1.2.3")
	p.runner = func(io.Writer, doctor.Input) (int, []doctor.Result) {
		defer close(finished)
		<-release
		return 1, []doctor.Result{{Status: doctor.Fail, Check: "late", Detail: "too late"}}
	}
	p.Run(doctor.Input{}, 20*time.Millisecond)
	want := []web.DoctorLine{{Check: "doctor", Detail: "did not finish in 2 minutes; run culibox doctor"}}
	if got := p.Failures(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("Failures = %+v, want %+v", got, want)
	}
	close(release)
	<-finished
	time.Sleep(20 * time.Millisecond) // let a wrongly late write land
	if got := p.Failures(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("the late result changed Failures: %+v", got)
	}
}

func TestUpgradeJobsDoctorFailures(t *testing.T) {
	p := newPostUpgradeDoctor(t.TempDir(), "v1")
	p.runner = func(io.Writer, doctor.Input) (int, []doctor.Result) {
		return 1, []doctor.Result{{Status: doctor.Fail, Check: "c", Detail: "d"}}
	}
	j := newUpgradeJobs(upgradeDeps{dataDir: t.TempDir(), doctor: p})
	if got := j.DoctorFailures(); len(got) != 0 {
		t.Fatalf("before Run: %v", got)
	}
	p.Run(doctor.Input{}, time.Minute)
	if got := j.DoctorFailures(); len(got) != 1 || got[0] != (web.DoctorLine{Check: "c", Detail: "d"}) {
		t.Fatalf("DoctorFailures = %+v", got)
	}
	if got := newUpgradeJobs(upgradeDeps{dataDir: t.TempDir()}).DoctorFailures(); len(got) != 0 {
		t.Fatalf("no doctor: %v", got)
	}
}
