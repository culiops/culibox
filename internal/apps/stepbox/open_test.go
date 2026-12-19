package stepbox_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// Slice 1g, T1: the interactive box an "Open session" runs in. It is the step
// box's own hardening, network and egress, with a terminal, on its own label.

const (
	openAppInst = "00ff00ff00ff00ff"
	testDocker  = "/usr/bin/docker"
)

var claudeTail = []string{"/usr/local/bin/claude", "--resume", "11111111-2222-3333-4444-555555555555",
	"--tools", "Read,Glob,Grep,Bash,Write,Edit", "--settings", "/work/agent/settings.json",
	"--setting-sources", "user", "--strict-mcp-config", "--mcp-config", "/work/agent/mcp.json"}

// openRunner is a Runner with the options that make every argv difference
// visible: non-default caps, a runtime, a CA bundle, an extra host, a docker
// context. It also makes the folder the session would have (copy + config).
func openRunner(t *testing.T, f *fakeDocker, edit func(*stepbox.Options)) (r *stepbox.Runner, data, id string) {
	t.Helper()
	r, data = newRunner(t, f, func(o *stepbox.Options) {
		o.DockerBin = testDocker
		o.DockerArgs = []string{"--context", "colima-agent-box"}
		o.AddHosts = []string{"proxy:10.0.0.1"}
		o.PidsLimit, o.TmpSize, o.CPUs = 99, "128m", 1.5
		o.MemoryCap = func(context.Context) (string, error) { return "2g", nil }
		o.Runtime = func() string { return box.RuntimeSysbox }
		o.CABundle = func(context.Context) (string, error) {
			return filepath.Join(o.DataDir, "ca", "bundle-x.pem"), nil
		}
		if edit != nil {
			edit(o)
		}
	})
	if err := os.MkdirAll(filepath.Join(data, "ca"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "ca", "bundle-x.pem"), []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	id, dir, err := stepbox.NewOpenFolder(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "conv"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := stepbox.PrepareOpen(data, id, stepbox.OpenConfig{Agent: map[string][]byte{
		"settings.json": []byte(`{"permissions":{"allow":["Read"]}}`),
		"mcp.json":      []byte(`{"mcpServers":{}}`),
	}}); err != nil {
		t.Fatal(err)
	}
	return r, data, id
}

func openBox(id string) stepbox.OpenBox {
	return stepbox.OpenBox{
		ID: id, AppInstance: openAppInst, Network: testNet,
		Egress: []string{"HTTPS_PROXY=http://step-x:pw@10.0.0.1:3128"},
		Env:    []string{"CLAUDE_CODE_OAUTH_TOKEN=tok-sekret", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"},
		Argv:   claudeTail,
	}
}

// openArgs is the argv and env of an open box, checked to start with the docker binary.
func openArgs(t *testing.T, r *stepbox.Runner, o stepbox.OpenBox) (argv, env []string) {
	t.Helper()
	argv, env, err := r.OpenArgs(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != testDocker {
		t.Fatalf("argv[0] = %q, want the absolute docker binary", argv[0])
	}
	return argv, env
}

// The open box's hardening is the step box's: one call, one slice. Both are
// built from the same Options and compared as a contiguous run of the argv.
func TestOpenArgsHardeningEqualsStep(t *testing.T) {
	f := &fakeDocker{}
	r, _, id := openRunner(t, f, nil)
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/local/bin/claude", "-p"}}); err != nil {
		t.Fatal(err)
	}
	stepArgs := f.byCmd("run")[0].args
	want := box.HardeningArgs(box.Hardening{PidsLimit: 99, TmpSize: "128m", Memory: "2g", CPUs: 1.5})
	if len(want) < 5 {
		t.Fatalf("the hardening slice looks empty: %q", want)
	}
	if !containsRun(stepArgs, want) {
		t.Fatalf("the step box lacks the hardening slice %q: %q", want, stepArgs)
	}
	argv, _ := openArgs(t, r, openBox(id))
	if !containsRun(argv, want) {
		t.Fatalf("the open box does not carry the step box's hardening slice\nwant %q\ngot  %q", want, argv)
	}
	// Everything the step box has before and after the hardening, the open box
	// has too: the same flags in the same places, bar the terminal and labels.
	for _, flag := range []string{"--rm", "--init", "--pull=never"} {
		if !has(argv, flag) || !has(stepArgs, flag) {
			t.Errorf("%s missing: open %q step %q", flag, argv, stepArgs)
		}
	}
	for _, flag := range []string{"--log-driver", "--network", "--add-host", "--runtime=" + box.RuntimeSysbox, "-w"} {
		if has(stepArgs, flag) != has(argv, flag) {
			t.Errorf("%s differs: open %q step %q", flag, argv, stepArgs)
		}
	}
}

func TestOpenArgsInteractive(t *testing.T) {
	r, _, id := openRunner(t, &fakeDocker{}, nil)
	argv, _ := openArgs(t, r, openBox(id))
	if !slices.Equal(argv[:3], []string{testDocker, "--context", "colima-agent-box"}) {
		t.Fatalf("docker binary and global flags first: %q", argv[:3])
	}
	args := argv[3:]
	if args[0] != "run" {
		t.Fatalf("want docker run after the global flags: %q", args)
	}
	for _, flag := range []string{"-i", "-t", "--rm", "--init", "--pull=never"} {
		if !has(args, flag) {
			t.Errorf("missing %s: %q", flag, args)
		}
	}
	if got := pairValues(args, "--log-driver"); !slices.Equal(got, []string{"none"}) {
		t.Errorf("--log-driver %q, want none", got)
	}
	if got := pairValues(args, "--network"); !slices.Equal(got, []string{testNet}) {
		t.Errorf("--network %q", got)
	}
	if got := pairValues(args, "-w"); !slices.Equal(got, []string{stepbox.Workdir}) {
		t.Errorf("-w %q", got)
	}
	if has(args, "-d") || has(args, "-v") || has(args, "--privileged") {
		t.Errorf("no -d, -v or --privileged: %q", args)
	}
	// image, then the claude argv, last.
	img := slices.Index(args, "culiops/agent-box:base")
	if img < 0 || !slices.Equal(args[img+1:], claudeTail) {
		t.Fatalf("want image then the claude argv at the end: %q", args)
	}
}

func TestOpenArgsNeverLabelStep(t *testing.T) {
	r, _, id := openRunner(t, &fakeDocker{}, nil)
	argv, _ := openArgs(t, r, openBox(id))
	labels := pairValues(argv, "--label")
	if !slices.Contains(labels, stepbox.LabelOpen+"="+openAppInst) || !slices.Contains(labels, stepbox.LabelOwner+"=TEST") {
		t.Fatalf("labels %q, want %s=<app instance> and %s=TEST", labels, stepbox.LabelOpen, stepbox.LabelOwner)
	}
	if stepbox.LabelOpen != "culibox.app-open" {
		t.Fatalf("LabelOpen = %q", stepbox.LabelOpen)
	}
	for _, l := range labels {
		key, _, _ := strings.Cut(l, "=")
		if key == stepbox.LabelStep {
			t.Errorf("an open box carries the step label: %q", l)
		}
		if key == box.LabelInstance || key == box.LabelWorkspace {
			t.Errorf("an open box carries a session label: %q", l)
		}
	}
}

func TestOpenArgsMountsOnlyHomeConvAgentCA(t *testing.T) {
	r, data, id := openRunner(t, &fakeDocker{}, nil)
	argv, _ := openArgs(t, r, openBox(id))
	dir := filepath.Join(data, "boxstate", ".appsteps", "open-"+id)
	want := []string{
		"type=bind,src=" + filepath.Join(dir, "home") + ",dst=/home/agent",
		"type=bind,src=" + filepath.Join(dir, "conv") + ",dst=" + box.ConversationsBox,
		"type=bind,src=" + filepath.Join(dir, "agent") + ",dst=/work/agent,readonly",
		"type=bind,src=" + filepath.Join(data, "ca", "bundle-x.pem") + ",dst=/etc/agent-box/ca-bundle.pem,readonly",
	}
	got := pairValues(argv, "--mount")
	if len(got) != len(want) {
		t.Fatalf("mounts\ngot  %q\nwant %q", got, want)
	}
	for i := range want {
		// The CA's destination is the extraca constant: compare the source and mode.
		if i == 3 {
			if !strings.HasPrefix(got[i], "type=bind,src="+filepath.Join(data, "ca", "bundle-x.pem")+",dst=") || !strings.HasSuffix(got[i], ",readonly") {
				t.Errorf("CA mount %q", got[i])
			}
			continue
		}
		if got[i] != want[i] {
			t.Errorf("mount %d = %q, want %q", i, got[i], want[i])
		}
	}
	// No app, in, state, out or broker mount, and no -v.
	for _, m := range got {
		for _, bad := range []string{"/work/app", "/work/in", "/work/state", "/work/out", "broker"} {
			if strings.Contains(m, bad) {
				t.Errorf("mount %q holds %s", m, bad)
			}
		}
	}
	// The conversations mountpoint is made in the home by the same step as the
	// step box's, so docker does not make it as root.
	if st, err := os.Stat(filepath.Join(dir, "home", ".claude", "projects")); err != nil || !st.IsDir() {
		t.Fatalf("home mountpoint of the conversations folder: %v", err)
	}
}

func TestOpenArgsEnvByNameOnly(t *testing.T) {
	r, _, id := openRunner(t, &fakeDocker{}, nil)
	argv, env := openArgs(t, r, openBox(id))
	for _, a := range argv {
		if strings.Contains(a, "tok-sekret") || strings.Contains(a, "pw@") {
			t.Errorf("a value reached argv: %q", a)
		}
	}
	names := pairValues(argv, "-e")
	for _, n := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "HTTPS_PROXY", "SSL_CERT_FILE"} {
		if !slices.Contains(names, n) {
			t.Errorf("no -e %s in %q", n, names)
		}
	}
	for _, kv := range []string{"CLAUDE_CODE_OAUTH_TOKEN=tok-sekret", "HTTPS_PROXY=http://step-x:pw@10.0.0.1:3128"} {
		if !slices.Contains(env, kv) {
			t.Errorf("value %q is not in the docker CLI's env", kv)
		}
	}
	// Only the values: the daemon's own env is not handed on (the session
	// layer adds the curated base a boxed session gets, HOME included).
	t.Setenv("CULIBOX_T3_DAEMON_ONLY", "x")
	_, env = openArgs(t, r, openBox(id))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(names, name) {
			t.Errorf("env holds %q, which is no -e name of the box", kv)
		}
	}
	// Names off the allow-list refuse the box, as they refuse a step.
	bad := openBox(id)
	bad.Env = []string{"AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE"}
	if _, _, err := r.OpenArgs(context.Background(), bad); err == nil {
		t.Fatal("an AWS name was accepted in an open box's env")
	}
	bad = openBox(id)
	bad.Egress = []string{"HOME=/tmp"}
	if _, _, err := r.OpenArgs(context.Background(), bad); err == nil {
		t.Fatal("a CLI-steering egress name was accepted")
	}
}

func TestOpenArgsNameIsStepShapeOfOpenID(t *testing.T) {
	r, _, id := openRunner(t, &fakeDocker{}, nil)
	argv, _ := openArgs(t, r, openBox(id))
	names := pairValues(argv, "--name")
	if len(names) != 1 || names[0] != "ab-step-"+id || !stepbox.IsName(names[0]) ||
		!regexp.MustCompile(`^ab-step-[0-9a-f]{16}$`).MatchString(names[0]) {
		t.Fatalf("--name %q, want ab-step-%s", names, id)
	}
	for _, badID := range []string{"", "xyz", "0123456789ABCDEF", "../../etc/pass", id + "0"} {
		o := openBox(id)
		o.ID = badID
		if _, _, err := r.OpenArgs(context.Background(), o); err == nil {
			t.Errorf("open id %q accepted", badID)
		}
	}
}

// The refusals the step box makes before docker starts are the open box's too.
func TestOpenArgsRefusals(t *testing.T) {
	r, _, id := openRunner(t, &fakeDocker{}, nil)
	for name, edit := range map[string]func(*stepbox.OpenBox){
		"no network":     func(o *stepbox.OpenBox) { o.Network = "" },
		"flag network":   func(o *stepbox.OpenBox) { o.Network = "--privileged" },
		"relative argv":  func(o *stepbox.OpenBox) { o.Argv = []string{"claude"} },
		"empty argv":     func(o *stepbox.OpenBox) { o.Argv = nil },
		"bad app inst":   func(o *stepbox.OpenBox) { o.AppInstance = "nope" },
		"flag-like name": func(o *stepbox.OpenBox) { o.ID = "-rf" },
	} {
		o := openBox(id)
		edit(&o)
		if _, _, err := r.OpenArgs(context.Background(), o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := r.OpenArgs(context.Background(), stepbox.OpenBox{ID: id, AppInstance: openAppInst, Argv: claudeTail}); err != stepbox.ErrNoNetwork {
		t.Errorf("no network: %v, want ErrNoNetwork", err)
	}
	// A runner with no absolute docker binary cannot make a whole argv.
	r2, _, id2 := openRunner(t, &fakeDocker{}, func(o *stepbox.Options) { o.DockerBin = "" })
	if _, _, err := r2.OpenArgs(context.Background(), openBox(id2)); err == nil {
		t.Error("an argv with no docker binary was made")
	}
	// A folder outside the shares never mounts: an unsafe CA path refuses.
	r3, _, id3 := openRunner(t, &fakeDocker{}, func(o *stepbox.Options) {
		o.CABundle = func(context.Context) (string, error) { return "/etc/passwd", nil }
	})
	if _, _, err := r3.OpenArgs(context.Background(), openBox(id3)); err == nil {
		t.Error("a mount outside the VM's shares was accepted")
	}
}

// labelDocker is a docker that applies `ps --filter` as the daemon does: it
// remembers each box a `run` names with its labels, answers `ps` for the
// filters it is given (label key, label key=value, name regex) and forgets a
// box on `rm`.
type labelDocker struct {
	mu     sync.Mutex
	boxes  []fakeBox
	now    time.Time
	runAge time.Duration // how old a box made by `run` is
	rm     []string
	ps     [][]string
}

type fakeBox struct {
	name, state string
	labels      map[string]string
	created     time.Time
}

func (d *labelDocker) add(name, state string, ago time.Duration, labels map[string]string) {
	d.boxes = append(d.boxes, fakeBox{name, state, labels, d.now.Add(-ago)})
}

// addRun learns a box from the args of a docker run.
func (d *labelDocker) addRun(args []string, state string, ago time.Duration) {
	labels := map[string]string{}
	for _, l := range pairValues(args, "--label") {
		k, v, _ := strings.Cut(l, "=")
		labels[k] = v
	}
	d.add(pairValues(args, "--name")[0], state, ago, labels)
}

func (d *labelDocker) Run(_ context.Context, args, _ []string, _ io.Reader, stdout, _ io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch sub(args) {
	case "run":
		d.addRun(args, "running", d.runAge)
	case "ps":
		d.ps = append(d.ps, slices.Clone(args))
		filters := pairValues(args, "--filter")
		for _, b := range d.boxes {
			ok := true
			for _, f := range filters {
				switch {
				case strings.HasPrefix(f, "label="):
					k, v, hasV := strings.Cut(strings.TrimPrefix(f, "label="), "=")
					got, present := b.labels[k]
					if !present || (hasV && got != v) {
						ok = false
					}
				case strings.HasPrefix(f, "name="):
					if !regexp.MustCompile(strings.TrimPrefix(f, "name=")).MatchString(b.name) {
						ok = false
					}
				}
			}
			if ok {
				io.WriteString(stdout, b.name+"\t"+b.state+"\t"+b.created.Format("2006-01-02 15:04:05 -0700 MST")+"\n")
			}
		}
	case "rm":
		name := args[len(args)-1]
		d.rm = append(d.rm, name)
		d.boxes = slices.DeleteFunc(d.boxes, func(b fakeBox) bool { return b.name == name })
	}
	return nil
}

func (d *labelDocker) removed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := slices.Clone(d.rm)
	slices.Sort(out)
	return out
}

// An open box is made through OpenArgs and a step box through Run, both of this
// instance and both old: the step sweep removes the step box and never lists
// the open one; SweepOpen is its mirror.
func TestStepSweepLeavesOpenBox(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	d := &labelDocker{now: now, runAge: 5 * time.Hour}
	r, _, id := openRunner(t, &fakeDocker{}, func(o *stepbox.Options) {
		o.Docker = d
		o.Instance = "PROD"
		o.Now = func() time.Time { return now }
	})
	// The real builders feed the labels, so a change of label in either one
	// breaks this test. The open box is started as the session layer starts it:
	// the argv after the docker binary goes to the docker CLI.
	argv, _ := openArgs(t, r, openBox(id))
	if err := d.Run(context.Background(), argv[1:], nil, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	openName := "ab-step-" + id
	stepName := "ab-step-00000000000000c2"
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Name: stepName, Argv: []string{"/usr/local/bin/claude", "-p"}}); err != nil {
		t.Fatal(err)
	}

	n, err := r.Sweep(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v; want 1", n, err)
	}
	if got := d.removed(); !slices.Equal(got, []string{stepName}) {
		t.Fatalf("the step sweep removed %q, want only the step box %s (the open box %s must stay)", got, stepName, openName)
	}
	if filters := pairValues(d.ps[0], "--filter"); !slices.Contains(filters, "label="+stepbox.LabelStep) {
		t.Fatalf("the step sweep no longer filters on label=culibox.app-step: %q", filters)
	}
	// The mirror: the open sweep removes the open box and leaves a real step box.
	d.add(stepName, "running", 5*time.Hour, map[string]string{stepbox.LabelStep: appInst, stepbox.LabelOwner: "PROD"})
	n, err = r.SweepOpenFolders(context.Background(), []string{id})
	if err != nil || n != 1 {
		t.Fatalf("SweepOpenFolders = %d, %v; want 1 (the open box)", n, err)
	}
	if got := d.removed(); !slices.Equal(got, []string{openName, stepName}) && !slices.Equal(got, []string{stepName, openName}) {
		t.Fatalf("removed %q", got)
	}
	if len(d.boxes) != 1 || d.boxes[0].name != stepName {
		t.Fatalf("the step box must survive the open sweep: %v", d.boxes)
	}
}

// The boot sweep (SweepOpenFolders) removes the open boxes of this instance
// whose folder is in this data root, young or running, and nothing else: not a
// box of this owner label whose folder is not here (DEV and PROD share one
// daemon, and env_label may be unset on both: it is the other CuliBox's), not
// another instance's, not a step box, not a box with no label.
func TestSweepOpenBootRemovesOnlyBoxesWithAFolder(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	d := &labelDocker{now: now}
	open := func(owner string) map[string]string {
		return map[string]string{stepbox.LabelOpen: openAppInst, stepbox.LabelOwner: owner}
	}
	d.add("ab-step-00000000000000d1", "running", time.Second, open("PROD"))
	d.add("ab-step-00000000000000d2", "created", time.Second, open("PROD"))
	d.add("ab-step-00000000000000d3", "exited", time.Hour, open("PROD"))
	d.add("ab-step-00000000000000d7", "running", 3*time.Hour, open("PROD")) // same owner label, no folder here
	d.add("ab-step-00000000000000d4", "running", time.Second, open("DEV"))
	d.add("ab-step-00000000000000d5", "running", 3*time.Hour, map[string]string{stepbox.LabelStep: openAppInst, stepbox.LabelOwner: "PROD"})
	d.add("ab-step-00000000000000d6", "running", 3*time.Hour, nil)
	d.add("ab-box-0123456789ab", "running", 3*time.Hour, open("PROD"))
	r, _ := newRunner(t, &fakeDocker{}, func(o *stepbox.Options) {
		o.Docker = d
		o.Instance = "PROD"
		o.Now = func() time.Time { return now }
	})
	// Folders for d1..d3, and for d4..d6 and the session box (their label or
	// owner keeps them out anyway); none for d7.
	ids := []string{"00000000000000d1", "00000000000000d2", "00000000000000d3", "00000000000000d4", "00000000000000d5", "00000000000000d6", "0123456789ab"}
	n, err := r.SweepOpenFolders(context.Background(), ids)
	if err != nil || n != 3 {
		t.Fatalf("SweepOpenFolders = %d, %v; want 3", n, err)
	}
	want := []string{"ab-step-00000000000000d1", "ab-step-00000000000000d2", "ab-step-00000000000000d3"}
	if got := d.removed(); !slices.Equal(got, want) {
		t.Fatalf("removed %q, want %q", got, want)
	}
	// No folders at all: no box of this owner is removed, and docker is not asked.
	f := &fakeDocker{}
	r2, _ := newRunner(t, f, func(o *stepbox.Options) { o.Instance = "PROD" })
	if n, err := r2.SweepOpenFolders(context.Background(), nil); n != 0 || err != nil || len(f.all()) != 0 {
		t.Errorf("no folders: %d, %v, %d docker call(s)", n, err, len(f.all()))
	}
}

// The periodic sweep (SweepOpen) leaves a live open box is left until twice its time
// limit, and a stopped one until the grace; young ones stay.
func TestSweepOpenAge(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	d := &labelDocker{now: now}
	lab := map[string]string{stepbox.LabelOpen: openAppInst, stepbox.LabelOwner: "PROD"}
	d.add("ab-step-00000000000000e1", "running", stepbox.OpenMaxTime+time.Minute, lab)   // within its limit: kept
	d.add("ab-step-00000000000000e2", "running", 2*stepbox.OpenMaxTime-time.Minute, lab) // not yet 2x: kept
	d.add("ab-step-00000000000000e3", "running", 2*stepbox.OpenMaxTime+time.Minute, lab) // orphan: removed
	d.add("ab-step-00000000000000e4", "exited", 5*time.Minute, lab)                      // stopped past grace: removed
	d.add("ab-step-00000000000000e5", "created", 30*time.Second, lab)                    // young: kept
	d.add("ab-step-00000000000000e6", "removing", 5*time.Hour, lab)                      // already going: kept
	r, _ := newRunner(t, &fakeDocker{}, func(o *stepbox.Options) {
		o.Docker = d
		o.Instance = "PROD"
		o.Now = func() time.Time { return now }
	})
	n, err := r.SweepOpen(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("SweepOpen = %d, %v; want 2", n, err)
	}
	if got, want := d.removed(), []string{"ab-step-00000000000000e3", "ab-step-00000000000000e4"}; !slices.Equal(got, want) {
		t.Fatalf("removed %q, want %q", got, want)
	}
}

// The ps call itself: the open label and this instance, nothing wider.
func TestSweepOpenListsByOpenLabelAndOwner(t *testing.T) {
	f := &fakeDocker{}
	r, _ := newRunner(t, f, func(o *stepbox.Options) { o.Instance = "PROD" })
	if _, err := r.SweepOpen(context.Background()); err != nil {
		t.Fatal(err)
	}
	filters := pairValues(f.byCmd("ps")[0].args, "--filter")
	for _, want := range []string{"label=" + stepbox.LabelOpen, "label=" + stepbox.LabelOwner + "=PROD", "name=^ab-step-"} {
		if !slices.Contains(filters, want) {
			t.Errorf("filters %q lack %q", filters, want)
		}
	}
	if slices.Contains(filters, "label="+stepbox.LabelStep) {
		t.Errorf("the open sweep filters on the step label: %q", filters)
	}
}

// OpenMaxTime is one number for the box's life and both sweeps (design §4.4),
// and a named constant the founder may change.
func TestOpenMaxTime(t *testing.T) {
	if stepbox.OpenMaxTime != 60*time.Minute {
		t.Fatalf("OpenMaxTime = %v, want 60 min", stepbox.OpenMaxTime)
	}
	if stepbox.OpenMaxTime != stepbox.MaxStepTime {
		t.Fatalf("OpenMaxTime %v differs from MaxStepTime %v", stepbox.OpenMaxTime, stepbox.MaxStepTime)
	}
}

func TestPrepareOpenSeedsOnboardingAndTrust(t *testing.T) {
	_, data := newRunner(t, &fakeDocker{}, nil)
	id, dir, err := stepbox.NewOpenFolder(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "conv"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := stepbox.OpenConfig{Agent: map[string][]byte{"settings.json": []byte(`{"a":1}`), "mcp.json": []byte(`{"mcpServers":{}}`)}}
	if err := stepbox.PrepareOpen(data, id, cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "home", ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Onboarded bool   `json:"hasCompletedOnboarding"`
		Theme     string `json:"theme"`
		Projects  map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	if !got.Onboarded || got.Theme == "" || !got.Projects["/work"].Trusted {
		t.Fatalf("seeded state %s: want onboarding done, a theme and /work trusted", b)
	}
	for name, want := range cfg.Agent {
		p := filepath.Join(dir, "agent", name)
		data, err := os.ReadFile(p)
		if err != nil || string(data) != string(want) {
			t.Errorf("%s = %q, %v", name, data, err)
		}
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", name, st.Mode().Perm())
		}
	}
	for _, d := range []string{"home", "agent", "conv"} {
		if st, err := os.Stat(filepath.Join(dir, d)); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, st, err)
		}
	}
	// Made once: a second preparation does not overwrite the first.
	if err := stepbox.PrepareOpen(data, id, cfg); err == nil {
		t.Error("a second PrepareOpen overwrote the folder")
	}
	// A folder with no conversation copy, a bad id, a bad file name: refused.
	id2, _, err := stepbox.NewOpenFolder(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := stepbox.PrepareOpen(data, id2, cfg); err == nil {
		t.Error("prepared a folder that has no conversation copy")
	}
	if err := stepbox.PrepareOpen(data, "../x", cfg); err == nil {
		t.Error("bad id accepted")
	}
	id3, dir3, _ := stepbox.NewOpenFolder(data)
	_ = os.Mkdir(filepath.Join(dir3, "conv"), 0o700)
	if err := stepbox.PrepareOpen(data, id3, stepbox.OpenConfig{Agent: map[string][]byte{"../evil": nil}}); err == nil {
		t.Error("an agent file name with a slash was accepted")
	}
}

func TestOpenFoldersListsOnlyOpen(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, nil)
	if got, err := stepbox.OpenFolders(data); err != nil || len(got) != 0 {
		t.Fatalf("nothing made yet: %v %v", got, err)
	}
	id1, _, _ := stepbox.NewOpenFolder(data)
	id2, _, _ := stepbox.NewOpenFolder(data)
	// A run folder, a step folder, odd names, a file and a link are not open folders.
	if _, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()}); err != nil {
		t.Fatal(err)
	}
	steps := filepath.Join(data, "boxstate", ".appsteps")
	for _, n := range []string{"open-xyz", "open-0123456789ABCDEF", "open-", "open-00112233445566778", "open-0011223344556677x", "other"} {
		if err := os.Mkdir(filepath.Join(steps, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(steps, "open-aaaaaaaaaaaaaaaa"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(steps, "open-bbbbbbbbbbbbbbbb")); err != nil {
		t.Fatal(err)
	}
	got, err := stepbox.OpenFolders(data)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{id1, id2}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("OpenFolders = %q, want %q (ids only, sorted)", got, want)
	}
	// And the other way: the run listing never sees them.
	if runs, err := r.LeftoverRuns(); err != nil || !slices.Equal(runs, []string{runID}) {
		t.Fatalf("LeftoverRuns = %v, %v", runs, err)
	}
}

// A conv/ that is a link (or a file) is never mounted: the open folder's
// conversation copy must be a real folder PrepareOpen can trust.
func TestPrepareOpenRefusesALinkedConv(t *testing.T) {
	_, data := newRunner(t, &fakeDocker{}, nil)
	cfg := stepbox.OpenConfig{Agent: map[string][]byte{"settings.json": []byte(`{}`), "mcp.json": []byte(`{"mcpServers":{}}`)}}
	outside := t.TempDir()
	for name, mk := range map[string]func(dir string) error{
		"symlink": func(dir string) error { return os.Symlink(outside, filepath.Join(dir, "conv")) },
		"file":    func(dir string) error { return os.WriteFile(filepath.Join(dir, "conv"), nil, 0o600) },
	} {
		id, dir, err := stepbox.NewOpenFolder(data)
		if err != nil {
			t.Fatal(err)
		}
		if err := mk(dir); err != nil {
			t.Fatal(err)
		}
		if err := stepbox.PrepareOpen(data, id, cfg); err == nil {
			t.Errorf("%s: PrepareOpen accepted a conv/ that is not a real folder", name)
		}
		for _, n := range []string{"home", "agent"} {
			if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
				t.Errorf("%s: %s/ was made beside a refused conv/", name, n)
			}
		}
		if ents, _ := os.ReadDir(outside); len(ents) != 0 {
			t.Errorf("%s: something was written through the link: %v", name, ents)
		}
	}
}

// RemoveBox is the end of an open box: docker rm -f of its name on a fresh
// context (the session's own is done), refusing any name that is not a step
// box's, so it can never take a session box or someone else's.
func TestRemoveBoxForceRemovesByNameOnAFreshContext(t *testing.T) {
	const name = "ab-step-00ff00ff00ff00ff"
	f := &fakeDocker{ps: name + "\n"}
	r, _, _ := openRunner(t, f, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.RemoveBox(ctx, name); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls = %v", f.calls)
	}
	// The owner is asked first (see TestRemoveBoxOnlyRemovesThisOwnersBox); the
	// removal is the second call.
	c := f.calls[1]
	want := []string{"--context", "colima-agent-box", "rm", "-f", name}
	if !slices.Equal(c.args, want) {
		t.Errorf("args = %v, want %v", c.args, want)
	}
	for _, c := range f.calls {
		if c.ctxErr != nil || c.deadline.IsZero() {
			t.Errorf("%v: not a fresh bounded context: err %v, deadline %v", c.args, c.ctxErr, c.deadline)
		}
	}
	for _, name := range []string{"", "ab-0123456789ab", "-f", "ab-step-xyz", name + " --all", "other"} {
		if err := r.RemoveBox(context.Background(), name); err == nil {
			t.Errorf("RemoveBox(%q) accepted", name)
		}
	}
	if len(f.calls) != 2 {
		t.Errorf("a refused name reached docker: %v", f.calls[2:])
	}
	// A failure of docker is the caller's to know.
	f2 := &fakeDocker{ps: name + "\n", rm: func(string) error { return exitErr{1} }}
	r2, _, _ := openRunner(t, f2, nil)
	if err := r2.RemoveBox(context.Background(), name); err == nil {
		t.Error("a failed rm was reported as removed")
	}
}

// DEV and PROD share one docker daemon, so a name alone is not proof the box is
// this CuliBox's: RemoveBox asks docker for the box by name AND this instance's
// owner label (the filters the sweeps use) and removes it only if it is listed.
// A box of another owner, or none, is left alone and is not an error; a listing
// that fails removes nothing and says so.
func TestRemoveBoxOnlyRemovesThisOwnersBox(t *testing.T) {
	const name = "ab-step-00ff00ff00ff00ff"
	f := &fakeDocker{ps: name + "\n"}
	r, _, _ := openRunner(t, f, nil)
	if err := r.RemoveBox(context.Background(), name); err != nil {
		t.Fatal(err)
	}
	ps := f.byCmd("ps")
	if len(ps) != 1 {
		t.Fatalf("ps calls = %d", len(ps))
	}
	args := strings.Join(ps[0].args, " ")
	for _, want := range []string{"--filter label=" + stepbox.LabelOwner + "=TEST", "--filter name=^" + name} {
		if !strings.Contains(args, want) {
			t.Errorf("ps args %q lack %q", args, want)
		}
	}
	if len(f.byCmd("rm")) != 1 {
		t.Errorf("rm calls = %d, want 1", len(f.byCmd("rm")))
	}

	// Another owner's box: docker lists nothing for this owner.
	other := &fakeDocker{}
	r2, _, _ := openRunner(t, other, nil)
	if err := r2.RemoveBox(context.Background(), name); err != nil {
		t.Errorf("a box that is not this owner's: %v, want nil", err)
	}
	if n := len(other.byCmd("rm")); n != 0 {
		t.Errorf("removed a box docker did not list for this owner (%d rm)", n)
	}
	// A listing of some other name is not a match either.
	wrong := &fakeDocker{ps: "ab-step-00ff00ff00ff00fe\n"}
	r3, _, _ := openRunner(t, wrong, nil)
	if err := r3.RemoveBox(context.Background(), name); err != nil || len(wrong.byCmd("rm")) != 0 {
		t.Errorf("a listing of another name: err %v, rm %d", err, len(wrong.byCmd("rm")))
	}
}

func TestRemoveBoxListingFailureRemovesNothing(t *testing.T) {
	f := &failPsDocker{fakeDocker: &fakeDocker{}}
	r, _, _ := openRunner(t, f.fakeDocker, func(o *stepbox.Options) { o.Docker = f })
	if err := r.RemoveBox(context.Background(), "ab-step-00ff00ff00ff00ff"); err == nil {
		t.Error("a failed listing was reported as removed")
	}
	if n := len(f.byCmd("rm")); n != 0 {
		t.Errorf("rm after a failed listing: %d", n)
	}
}

// failPsDocker fails the owner listing.
type failPsDocker struct{ *fakeDocker }

func (f *failPsDocker) Run(ctx context.Context, args, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if sub(args) == "ps" {
		f.fakeDocker.Run(ctx, args, env, stdin, stdout, stderr)
		return exitErr{1}
	}
	return f.fakeDocker.Run(ctx, args, env, stdin, stdout, stderr)
}

// The runner's own view of the open folders is the package functions on its
// data root: the boot sweep lists them and removes one by id, with the same
// no-follow removal.
func TestRunnerListsAndRemovesOpenFolders(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, nil)
	id1, dir1, _ := stepbox.NewOpenFolder(data)
	id2, dir2, _ := stepbox.NewOpenFolder(data)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir1, "home")); err != nil {
		t.Fatal(err)
	}
	got, err := r.LeftoverOpens()
	if err != nil || len(got) != 2 {
		t.Fatalf("LeftoverOpens = %v, %v", got, err)
	}
	if err := r.RemoveOpen(id1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir1); err == nil {
		t.Error("the open folder is still there")
	}
	if _, err := os.Lstat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("followed a link out of the folder: %v", err)
	}
	if _, err := os.Lstat(dir2); err != nil {
		t.Errorf("another open folder went too: %v", err)
	}
	if err := r.RemoveOpen("../" + id2); err == nil {
		t.Error("a bad id was accepted")
	}
	if err := r.RemoveOpen(id1); err != nil {
		t.Errorf("a folder already gone is not an error: %v", err)
	}
}

// Slice 1g, T5: the disk watch of a live Open session. It measures the open
// folder every poll, calls over once when it holds more than the cap, and stops
// when its context ends.
func TestWatchOpenDiskCallsOverOnceAndStops(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, func(o *stepbox.Options) {
		o.DiskCap, o.DiskPoll = 1000, 5*time.Millisecond
	})
	id, dir, err := stepbox.NewOpenFolder(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	var overs sync.WaitGroup
	hits := make(chan struct{}, 4)
	overs.Add(1)
	go func() {
		defer overs.Done()
		r.WatchOpenDisk(context.Background(), id, func() { hits <- struct{}{} })
	}()
	select {
	case <-hits:
		t.Fatal("over was called with an empty folder")
	case <-time.After(60 * time.Millisecond):
	}
	if err := os.WriteFile(filepath.Join(dir, "home", "big"), make([]byte, 2000), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hits:
	case <-time.After(3 * time.Second):
		t.Fatal("over was not called with a folder over the cap")
	}
	done := make(chan struct{})
	go func() { overs.Wait(); close(done) }()
	select {
	case <-done: // it returns after the one call
	case <-time.After(3 * time.Second):
		t.Fatal("the watch kept running after it called over")
	}
	if len(hits) != 0 {
		t.Errorf("over was called %d more time(s)", len(hits))
	}
}

func TestWatchOpenDiskStopsWithItsContext(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, func(o *stepbox.Options) {
		o.DiskCap, o.DiskPoll = 1000, 5*time.Millisecond
	})
	id, _, err := stepbox.NewOpenFolder(data)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.WatchOpenDisk(ctx, id, func() { t.Error("over called") })
		close(done)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the watch did not stop when its context ended")
	}
	// A bad id is not watched: it returns at once and calls nothing.
	r.WatchOpenDisk(context.Background(), "../x", func() { t.Error("over called for a bad id") })
}

// Final review B m5: the Audit page tells an Open session's network rows from
// an unattended step's by the id alone, so the two never share a leading
// byte: an open id always starts with OpenIDMark, a step box name never does.
func TestOpenIDsCarryTheReservedMarkAndStepNamesNeverDo(t *testing.T) {
	data := t.TempDir()
	for i := 0; i < 50; i++ {
		id, _, err := stepbox.NewOpenFolder(data)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(id, stepbox.OpenIDMark) || len(id) != 16 {
			t.Fatalf("open id %q lacks the mark %q", id, stepbox.OpenIDMark)
		}
	}
	for i := 0; i < 20000; i++ {
		name := stepbox.NewName()
		if strings.HasPrefix(strings.TrimPrefix(name, stepbox.NamePrefix), stepbox.OpenIDMark) {
			t.Fatalf("step box name %q carries the Open session mark", name)
		}
	}
}
