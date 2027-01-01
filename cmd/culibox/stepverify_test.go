package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/egress"
)

// I1 (apps D2 fix round 1): app step boxes get the containment check every new
// session box passes (egressCheck: the egress probe, and on darwin the
// loopback check), run before a run's first step box joins the egress
// network. A step box runs one command and exits, so nothing can be exec'd
// into it: each check runs, as the re-check runs it, in its own throwaway
// container of the box image on the egress network, as the probe user from /.
// The probe's principal is minted for that container's name.
func TestStepVerifyRunsTheSessionChecksInThrowawayContainers(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		// A linux Ready needs a real docker network and gateway listener, so the
		// service is the darwin one; only the layer's goos (read by the check) differs.
		l, svc, dir := recheckBox(t, "darwin")
		l.goos = goos
		net := svc.Svc.Network()
		if err := os.WriteFile(filepath.Join(dir, "exec"), []byte("DNS fail EAI_AGAIN\nBLOCKED a ETIMEDOUT\nBLOCKED b ETIMEDOUT\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var principal string
		probes := 0
		l.egressProbe = func(ctx context.Context, _ *egress.Proxy, name string, _ egress.ProbeTarget, exec egress.ExecInput) error {
			probes++
			principal = name
			_, err := exec(ctx, "PROBE-SCRIPT", "user:pass\n")
			return err
		}
		if err := l.stepVerify(svc.Svc, nil)(context.Background(), "ab-step-0123456789abcdef"); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		if probes != 1 {
			t.Fatalf("%s: the egress probe ran %d times, want 1", goos, probes)
		}
		var runs []string
		for _, c := range dockerCalls(t, dir) {
			switch {
			case strings.HasPrefix(c, "exec "):
				t.Errorf("%s: an exec: %q", goos, c)
			case strings.HasPrefix(c, "run "):
				runs = append(runs, c)
			}
		}
		wantRuns := 1
		if goos == "darwin" {
			wantRuns = 2
		}
		if len(runs) != wantRuns {
			t.Fatalf("%s: %d runs, want %d: %q", goos, len(runs), wantRuns, runs)
		}
		re := regexp.MustCompile(`^run --rm (-i )?--name (ab-stepcheck-recheck-[0-9a-f]{8}) --network ` + regexp.QuoteMeta(net) +
			` --cap-drop=ALL --security-opt no-new-privileges --read-only --pull=never` +
			` --memory 256m --memory-swap 256m --pids-limit 64 --user ` + regexp.QuoteMeta(box.ProbeUser()) +
			` -w / --entrypoint /usr/local/bin/node img:test -e `)
		m := re.FindStringSubmatch(runs[0])
		if m == nil || m[1] != "-i " {
			t.Fatalf("%s: the probe container's argv: %q", goos, runs[0])
		}
		if principal != m[2] {
			t.Errorf("%s: the probe principal is minted for %q, the container is %q", goos, principal, m[2])
		}
		if goos == "darwin" {
			if m2 := re.FindStringSubmatch(runs[1]); m2 == nil || m2[1] != "" || m2[2] == m[2] {
				t.Errorf("%s: the loopback check must be a second, fresh container without stdin: %q", goos, runs[1])
			}
		}
	}
}

// A failed check is the session path's refusal (ErrBoxUnavailable), with the
// darwin recreate hint and its copy-only command when the VM's config drifted;
// a failed probe never reaches the loopback check, and an inconclusive
// loopback check refuses.
func TestStepVerifyFailsClosedWithTheSessionRefusal(t *testing.T) {
	l, svc, dir := recheckBox(t, "darwin")
	dl, _, _ := darwinLayer(t, true)
	if err := os.MkdirAll(dl.vm.Config().ColimaHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dl.vm.Config().StampPath(), []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.vm = dl.vm
	l.egressProbe = func(context.Context, *egress.Proxy, string, egress.ProbeTarget, egress.ExecInput) error {
		return errors.New("egress check failed: the box can reach 1.1.1.1 directly; its network is not the egress network")
	}
	err := l.stepVerify(svc.Svc, nil)(context.Background(), "ab-step-0123456789abcdef")
	if !errors.Is(err, box.ErrBoxUnavailable) || !strings.Contains(err.Error(), "box setup -recreate") ||
		!strings.Contains(err.Error(), "can reach 1.1.1.1 directly") {
		t.Fatalf("err = %v", err)
	}
	wantNext(t, err, box.NextCopy, "culibox box setup -recreate")
	for _, c := range dockerCalls(t, dir) {
		if strings.HasPrefix(c, "run ") || strings.HasPrefix(c, "exec ") {
			t.Errorf("nothing runs after a failed probe: %q", c)
		}
	}
	l.egressProbe = func(context.Context, *egress.Proxy, string, egress.ProbeTarget, egress.ExecInput) error { return nil }
	_ = os.WriteFile(filepath.Join(dir, "exec"), []byte(""), 0o600)
	if err := l.stepVerify(svc.Svc, nil)(context.Background(), "ab-step-0123456789abcdef"); !errors.Is(err, box.ErrBoxUnavailable) {
		t.Fatalf("an inconclusive loopback check must refuse: %v", err)
	}
}
