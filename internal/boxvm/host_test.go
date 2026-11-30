package boxvm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestColimaFloor(t *testing.T) {
	for _, c := range []struct {
		v         string
		ok, known bool
	}{
		// colima 0.8.1 through 0.10.1 add their cache folder to the VM's mounts (#368).
		{"0.8.1", false, true},
		{"0.9.0", false, true},
		{"0.10.1", false, true},
		{"0.10.2", true, true},
		{"0.10.3", true, true},
		{"v0.10.3", true, true},
		{"0.11", true, true},
		{"1.0.0", true, true},
		{"0.10.2-rc1", true, true},
		{"0.9.10", false, true},
		{"", false, false},
		{"x.y", false, false},
		{"HEAD-abc123", false, false},
		{"0", false, false},
		{"0.10.x", false, false},
	} {
		ok, known := ColimaFloor(c.v)
		if ok != c.ok || known != c.known {
			t.Errorf("ColimaFloor(%q) = %v, %v; want %v, %v", c.v, ok, known, c.ok, c.known)
		}
	}
}

func TestCheckUserDockerContextFlagsOurProfile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho colima-agent-box\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckUserDockerContext(context.Background(), bin); err == nil {
		t.Fatal("the user's context pointing at our VM must be an error")
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho colima\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckUserDockerContext(context.Background(), bin); err != nil {
		t.Fatalf("the user's own colima context is fine: %v", err)
	}
}

func TestCheckUserDockerContextUnrunnableIsUnchecked(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckUserDockerContext(context.Background(), bin); !errors.Is(err, ErrContextUnchecked) {
		t.Fatalf("an unrunnable docker CLI is unknown, not fine: %v", err)
	}
}

func TestColimaVersionRunsWithThePinnedEnv(t *testing.T) {
	t.Setenv("COLIMA_HOME", "/users/own/.colima") // must not reach colima
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	bin := filepath.Join(dir, "colima")
	script := "#!/bin/sh\nprintf '%s|' \"$COLIMA_HOME\" > " + seen + "\n[ -d \"$COLIMA_HOME\" ] && printf yes >> " + seen + "\necho colima version 0.8.1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Root: filepath.Join(dir, "root"), Home: "/home/a", ColimaBin: bin, DockerBin: "/d", CPUs: 4, MemoryGiB: 4, BrokerPort: 9071, EgressPort: 9072}
	if err := os.MkdirAll(cfg.ColimaHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	if v := ColimaVersion(context.Background(), cfg); v != "0.8.1" {
		t.Fatalf("version = %q", v)
	}
	got, err := os.ReadFile(seen)
	if err != nil || string(got) != cfg.ColimaHome()+"|yes" {
		t.Fatalf("colima ran with COLIMA_HOME=%q (%v), want %q", got, err, cfg.ColimaHome())
	}
}

// colima falls back to ~/.colima (and creates it) when COLIMA_HOME does not
// exist, so before the VM's folder exists the query runs in an empty folder of
// its own, removed after (#368 review).
func TestColimaVersionNeverFallsBackToTheUsersColima(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	bin := filepath.Join(dir, "colima")
	script := "#!/bin/sh\nprintf '%s|' \"$COLIMA_HOME\" > " + seen + "\n[ -d \"$COLIMA_HOME\" ] && printf yes >> " + seen + "\necho colima version 0.10.3\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Root: filepath.Join(dir, "not-yet"), Home: "/home/a", ColimaBin: bin, DockerBin: "/d", CPUs: 4, MemoryGiB: 4, BrokerPort: 9071, EgressPort: 9072}
	if v := ColimaVersion(context.Background(), cfg); v != "0.10.3" {
		t.Fatalf("version = %q", v)
	}
	got, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	home, exists, _ := strings.Cut(string(got), "|")
	if home == "" || home == cfg.ColimaHome() || exists != "yes" {
		t.Fatalf("colima ran with COLIMA_HOME=%q (exists %q); want a folder of its own that exists", home, exists)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("the query's folder %s was left behind (%v)", home, err)
	}
	if _, err := os.Stat(cfg.Root); !os.IsNotExist(err) {
		t.Fatal("a version query must not create the data root")
	}
}
