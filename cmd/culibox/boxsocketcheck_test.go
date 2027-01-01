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
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
)

const noNetInspect = `{"none":{"IPAddress":""}}`

// socketLayer is the box layer as Linux runs it: a state root, so every box has
// a socket of its own, a fake docker and the live egress service.
func socketLayer(t *testing.T) (l *boxLayer, svc *egressService, dir string) {
	t.Helper()
	bin, dir := statefulEgressDocker(t)
	root, err := os.MkdirTemp("/tmp", "cbs") // short: a unix socket path has 107 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	l = &boxLayer{goos: "linux", cli: box.CLIClient{Bin: bin}, image: "img:test", stateRoot: root}
	svc, err = startEgress(t.TempDir(), l, config.Config{EgressPort: 9072}, "linux", noSessions)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Stop(context.Background()) })
	return l, svc, dir
}

func setInspect(t *testing.T, dir, nets, mode, dns, search, opts string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "inspect"), []byte(inspectJSON(nets, mode, dns, search, opts)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// throughSocketRE is the argv of a check container that uses dir's socket.
func throughSocketRE(base, dir string) *regexp.Regexp {
	return regexp.MustCompile(`^run --rm -i --name (` + base + `-recheck-[0-9a-f]{8}) --network none --hostname (\S+) --add-host (\S+):127\.0\.0\.1` +
		` --mount type=bind,src=` + regexp.QuoteMeta(dir) + `,dst=/opt/agentbox-egress,readonly` +
		` --cap-drop=ALL --security-opt no-new-privileges --read-only --pull=never` +
		` --memory 256m --memory-swap 256m --pids-limit 64 --user ` + regexp.QuoteMeta(box.BoxUser()) +
		` -w / --entrypoint /bin/sh img:test /opt/agentbox-egress/run /usr/local/bin/node -e `)
}

func TestLinuxBoxesGetSockets(t *testing.T) {
	l, svc, dir := socketLayer(t)
	eg := l.boxEgress(svc.Svc)
	if eg.Sockets == nil || eg.Network != "" || eg.Verify == nil || eg.Recheck == nil || len(eg.AddHosts) != 0 {
		t.Fatalf("egress = %+v", eg)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "log")); strings.Contains(string(b), "network create") {
		t.Fatalf("a network was made: %s", b)
	}
	// macOS keeps the network.
	dl, dsvc, _ := recheckBox(t, "darwin")
	if eg := dl.boxEgress(dsvc.Svc); eg.Sockets != nil || eg.Network == "" {
		t.Fatalf("darwin egress = %+v", eg)
	}
}

// The check of a running box goes through that box's own socket, as the box's
// user (the socket is its alone), with a credential minted for the box: the
// proxy takes no other on it. Nothing runs in the box.
func TestRecheckUsesTheBoxsSocketAndName(t *testing.T) {
	l, svc, dir := socketLayer(t)
	const name = "ab-box-0123456789ab"
	setInspect(t, dir, noNetInspect, `"none"`, "[]", "null", "[]")
	var principal string
	var target egress.ProbeTarget
	l.egressProbe = func(ctx context.Context, _ *egress.Proxy, n string, tg egress.ProbeTarget, exec egress.ExecInput) error {
		principal, target = n, tg
		_, err := exec(ctx, "PROBE-SCRIPT", "user:pass\n")
		return err
	}
	if err := l.boxEgress(svc.Svc).Recheck(context.Background(), name); err != nil {
		t.Fatal(err)
	}
	if principal != name || target.ProxyHost != "127.0.0.1" || target.Port != 9072 || !target.Wait {
		t.Errorf("principal %q, target %+v", principal, target)
	}
	calls := dockerCalls(t, dir)
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "inspect ") {
		t.Fatalf("calls = %q, want the host's look at the box, then one container", calls)
	}
	m := throughSocketRE(name, svc.Svc.BoxDir(name)).FindStringSubmatch(calls[1])
	if m == nil || m[1] != m[2] || m[1] != m[3] {
		t.Fatalf("the check container's argv: %q", calls[1])
	}
}

func TestStepCheckUsesTheStepsSocketAndName(t *testing.T) {
	l, svc, dir := socketLayer(t)
	const step = "ab-step-0123456789abcdef"
	var principal string
	l.egressProbe = func(ctx context.Context, _ *egress.Proxy, n string, _ egress.ProbeTarget, exec egress.ExecInput) error {
		principal = n
		_, err := exec(ctx, "PROBE-SCRIPT", "user:pass\n")
		return err
	}
	if err := l.stepVerify(svc.Svc, nil)(context.Background(), step); err != nil {
		t.Fatal(err)
	}
	calls := dockerCalls(t, dir)
	if principal != step || len(calls) != 1 || !throughSocketRE("ab-stepcheck", svc.Svc.BoxDir(step)).MatchString(calls[0]) {
		t.Fatalf("principal %q, calls %q", principal, calls)
	}
}

// A new box is probed from inside through its forwarder, which may still be
// starting; then the host reads that it has no network.
func TestNewBoxIsProbedThenItsNetworkIsRead(t *testing.T) {
	l, svc, dir := socketLayer(t)
	const name = "ab-box-0123456789ab"
	var target egress.ProbeTarget
	probes := 0
	l.egressProbe = func(ctx context.Context, _ *egress.Proxy, n string, tg egress.ProbeTarget, exec egress.ExecInput) error {
		probes++
		target = tg
		_, err := exec(ctx, "PROBE-SCRIPT", "user:pass\n")
		return err
	}
	verify := l.boxEgress(svc.Svc).Verify
	setInspect(t, dir, noNetInspect, `"none"`, "null", "null", "null")
	if err := verify(context.Background(), name); err != nil {
		t.Fatal(err)
	}
	calls := dockerCalls(t, dir)
	if probes != 1 || !target.Wait || len(calls) != 2 || !strings.HasPrefix(calls[0], "exec -i -u "+box.ProbeUser()+" -w / "+name) || !strings.HasPrefix(calls[1], "inspect ") {
		t.Fatalf("probes %d, target %+v, calls %q", probes, target, calls)
	}
	setInspect(t, dir, `{"bridge":{}}`, `"bridge"`, "null", "null", "null")
	if err := verify(context.Background(), name); !errors.Is(err, box.ErrBoxUnavailable) {
		t.Fatalf("a new box on a network passed: %v", err)
	}
}

func TestCheckBoxNetworkWantsNone(t *testing.T) {
	l, _, dir := socketLayer(t)
	for name, tc := range map[string]struct {
		nets, mode, dns, search, opts, want string
	}{
		"ok":               {noNetInspect, `"none"`, "[]", "null", "[]", ""},
		"the bridge":       {`{"bridge":{}}`, `"bridge"`, "null", "null", "null", "must have none"},
		"connected later":  {`{"bridge":{}}`, `"none"`, "null", "null", "null", "must have none"},
		"a second network": {`{"none":{},"bridge":{}}`, `"none"`, "null", "null", "null", "must have none"},
		"the host's":       {`{"host":{}}`, `"host"`, "null", "null", "null", "must have none"},
		"mode differs":     {noNetInspect, `"container:x"`, "null", "null", "null", "must have none"},
		"dns":              {noNetInspect, `"none"`, `["1.1.1.1"]`, "null", "null", "DNS"},
		"dns search":       {noNetInspect, `"none"`, "null", `["x.example"]`, "null", "DNS"},
		"dns options":      {noNetInspect, `"none"`, "null", "null", `["ndots:1"]`, "DNS"},
	} {
		setInspect(t, dir, tc.nets, tc.mode, tc.dns, tc.search, tc.opts)
		err := l.checkBoxNetwork(context.Background(), "ab-box-0123456789ab", box.NoNetwork)
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
