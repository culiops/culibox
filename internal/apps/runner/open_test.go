package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/launcher"
)

// Slice 1g, T2: readying a run's conversation as an interactive boxed session.
// Fakes only: a recording docker, the fake egress layer, a real step box runner
// over a temp data root (real folders, no docker).

const (
	openSID   = "11111111-2222-3333-4444-555555555555"
	openToken = "sk-test-token"
)

// openEvents is the shared, ordered log of what the end of an open session did.
type openEvents struct {
	mu sync.Mutex
	ev []string
}

func (o *openEvents) add(s string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ev = append(o.ev, s)
}

func (o *openEvents) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.ev)
}

// recDocker records `docker rm -f` calls into the event log, with what was
// still there when it ran. It answers the owner listing that precedes a removal
// (docker ps by name and this instance's label) with the box asked for.
type recDocker struct {
	events *openEvents
	state  func() string // what else exists at that moment
	rmErr  error
}

func (d *recDocker) Run(ctx context.Context, args, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if slices.Contains(args, "ps") {
		for _, a := range args {
			if n, ok := strings.CutPrefix(a, "name=^"); ok {
				_, _ = io.WriteString(stdout, n+"\n")
			}
		}
		return nil
	}
	if len(args) >= 3 && args[len(args)-3] == "rm" && args[len(args)-2] == "-f" {
		d.events.add("rmbox " + args[len(args)-1] + " " + d.state())
		return d.rmErr
	}
	return errors.New("no docker in these tests")
}

// orderEgress is the fake egress layer with its RemoveStep in the event log.
type orderEgress struct {
	*fakeEgress
	events *openEvents
	state  func() string
}

func (e *orderEgress) RemoveStep(ctx context.Context, id string) error {
	e.events.add("rmstep " + id + " " + e.state())
	return e.fakeEgress.RemoveStep(ctx, id)
}

// openBoxRunner stands for the real runner in the executor's box slot.
type openRig struct {
	t      *testing.T
	data   string
	events *openEvents
	eg     *orderEgress
	br     *fakeBroker
	auth   *fakeAuth
	docker *recDocker
	sb     *stepbox.Runner
	agent  *AgentExecutor
	inst   store.Instance
	copy   *OpenCopy
}

func newOpenRig(t *testing.T, edit func(*stepbox.Options)) *openRig {
	t.Helper()
	r := &openRig{t: t, data: t.TempDir(), events: &openEvents{}, br: newFakeBroker()}
	r.auth = &fakeAuth{env: []string{account_token + "=" + openToken}}
	r.docker = &recDocker{events: r.events}
	opts := stepbox.Options{Docker: r.docker, DockerBin: "/usr/bin/docker", Image: "culibox-test", Instance: "dev", DataDir: r.data}
	if edit != nil {
		edit(&opts)
	}
	sb, err := stepbox.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	r.sb = sb
	r.inst = store.Instance{ID: "00ff00ff00ff00ff", Project: "demo", App: "fixture"}
	id, dir, err := stepbox.NewOpenFolder(r.data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "conv"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.copy = &OpenCopy{ID: id, Dir: filepath.Join(dir, "conv"), dataDir: r.data}
	folder := func() string { return fmt.Sprintf("folder=%v", exists(dir)) }
	r.docker.state = func() string { return folder() + " principal=" + fmt.Sprint(r.eg.liveCount() > 0) }
	r.eg = &orderEgress{fakeEgress: newFakeEgress(), events: r.events,
		state: func() string { return folder() }}
	code := NewCodeExecutor(&fakeBox{Runner: sb}, nil, r.eg, r.data, nil)
	code.broker = r.br
	r.agent = NewAgentExecutor(code, r.auth)
	return r
}

const account_token = account.TokenEnv

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func (r *openRig) req(model string) OpenRequest {
	return OpenRequest{Instance: r.inst, SessionID: openSID, Model: model, Copy: r.copy}
}

func (r *openRig) open(model string) *OpenBox {
	r.t.Helper()
	b, err := r.agent.PrepareOpen(context.Background(), r.req(model))
	if err != nil {
		r.t.Fatalf("PrepareOpen: %v", err)
	}
	return b
}

// dockerRun is the argv from the image on, the box's own command line (the
// docker CLI's flags are before it).
func argvFrom(argv []string, first string) []string {
	i := slices.Index(argv, first)
	if i < 0 {
		return nil
	}
	return argv[i:]
}

func eNames(argv []string) []string {
	var out []string
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-e" {
			out = append(out, argv[i+1])
		}
	}
	return out
}

func TestOpenArgvResumesWithPinnedConfig(t *testing.T) {
	r := newOpenRig(t, nil)
	b := r.open("claude-test-model")
	want := []string{claudeBin, "--resume", openSID, "--model", "claude-test-model",
		"--tools", "Read,Glob,Grep,Bash,Write,Edit",
		"--settings", "/work/agent/settings.json", "--setting-sources", "user",
		"--strict-mcp-config", "--mcp-config", "/work/agent/mcp.json"}
	if got := b.Argv[len(b.Argv)-len(want):]; !slices.Equal(got, want) {
		t.Fatalf("argv tail = %v\nwant %v", got, want)
	}
	if b.Argv[0] != "/usr/bin/docker" || !slices.Contains(b.Argv, "-i") || !slices.Contains(b.Argv, "-t") {
		t.Errorf("not the docker CLI's interactive run: %v", b.Argv)
	}
	// The pinned config is in the open folder's agent/, as an agent step's is.
	dir := filepath.Dir(r.copy.Dir)
	settings, err := os.ReadFile(filepath.Join(dir, "agent", "settings.json"))
	if err != nil || !strings.Contains(string(settings), `"model":"claude-test-model"`) || !strings.Contains(string(settings), `"allow":["Read","Glob","Grep","Bash","Write","Edit"]`) {
		t.Errorf("settings.json = %s, %v", settings, err)
	}
	if mcp, err := os.ReadFile(filepath.Join(dir, "agent", "mcp.json")); err != nil || string(mcp) != `{"mcpServers":{}}` {
		t.Errorf("mcp.json = %s, %v", mcp, err)
	}
	// No model: the flag is left out, the account's default stands.
	r2 := newOpenRig(t, nil)
	if got := r2.open("").Argv; slices.Contains(got, "--model") {
		t.Errorf("--model with no model: %v", got)
	}
}

func TestOpenArgvHasNoHeadlessFlags(t *testing.T) {
	r := newOpenRig(t, nil)
	tail := argvFrom(r.open("m").Argv, claudeBin)
	for _, bad := range []string{"-p", "--print", "--session-id", "--output-format", "--json-schema", "--max-budget-usd", "--verbose", "--input-format"} {
		if slices.Contains(tail, bad) {
			t.Errorf("the open argv has %s: %v", bad, tail)
		}
	}
	// The resume id reaches argv only if it is one: a flag-like or odd one is
	// refused before anything is made.
	for _, sid := range []string{"", "-p", "--dangerously-skip-permissions", "a b", "../x", "a;b", strings.Repeat("a", 129)} {
		r := newOpenRig(t, nil)
		req := r.req("m")
		req.SessionID = sid
		if _, err := r.agent.PrepareOpen(context.Background(), req); err == nil {
			t.Errorf("resume id %q accepted", sid)
		}
		if len(r.eg.callList()) != 0 || len(r.auth.asks) != 0 || len(r.br.callList()) != 0 {
			t.Errorf("resume id %q: something was asked before it was refused: egress %v", sid, r.eg.callList())
		}
	}
	if _, err := openArgv("-p", "", ""); err == nil {
		t.Error("openArgv accepted -p as an id")
	}
	if !launcher.ValidResumeID(openSID) {
		t.Fatal("the test id is not valid")
	}
}

func TestOpenEnvOnlyTokenAndSwitch(t *testing.T) {
	r := newOpenRig(t, nil)
	// The launcher's answer may carry more; only the token is kept.
	r.auth.env = []string{account_token + "=" + openToken, "AWS_ACCESS_KEY_ID=AKIAEXAMPLE", "GITHUB_TOKEN=ghp_x", "ANTHROPIC_API_KEY=k"}
	b := r.open("")
	names := eNames(b.Argv)
	for _, n := range names {
		if strings.HasPrefix(n, "AWS_") || strings.Contains(n, "GITHUB") || strings.Contains(n, "BROKER") || n == "ANTHROPIC_API_KEY" {
			t.Errorf("the box is given %s", n)
		}
	}
	for _, want := range []string{account_token, claudeTrafficEnv, "HTTPS_PROXY"} {
		if !slices.Contains(names, want) {
			t.Errorf("-e %s missing from %v", want, names)
		}
	}
	for _, a := range b.Argv {
		if strings.Contains(a, openToken) || strings.Contains(a, "pw-") {
			t.Errorf("a value is in argv: %q", a)
		}
	}
	if !slices.Contains(b.Env, account_token+"="+openToken) || !slices.Contains(b.Env, claudeTrafficEnv+"=1") {
		t.Errorf("the CLI's env lacks the values")
	}
	if slices.Contains(b.Env, "AWS_ACCESS_KEY_ID=AKIAEXAMPLE") || slices.Contains(b.Env, "GITHUB_TOKEN=ghp_x") {
		t.Errorf("the launcher's other names were passed on")
	}
}

func TestOpenGrantAgentHostsOnly(t *testing.T) {
	r := newOpenRig(t, nil)
	b := r.open("")
	gs := r.eg.grantList()
	if len(gs) != 1 {
		t.Fatalf("grants = %v", gs)
	}
	g := gs[0]
	if !slices.Equal(g.Hosts, needs.AgentHosts) || !slices.Equal(g.Hosts, []string{"api.anthropic.com"}) {
		t.Errorf("hosts = %v", g.Hosts)
	}
	if g.Box != "ab-step-"+r.copy.ID || g.ID != "step-"+r.copy.ID || !stepbox.IsName(g.Box) {
		t.Errorf("grant %+v: the box and principal are not the open folder's id %s", g, r.copy.ID)
	}
	if want := stepbox.OpenMaxTime + grantGrace; g.TTL != want {
		t.Errorf("TTL = %v, want %v", g.TTL, want)
	}
	if b.Name != g.Box || b.Principal != g.ID || b.ID != r.copy.ID {
		t.Errorf("OpenBox %s %s %s", b.ID, b.Name, b.Principal)
	}
	if !slices.Contains(b.Argv, "ab-step-"+r.copy.ID) {
		t.Errorf("the box is not run under the granted name: %v", b.Argv)
	}
	// The runner's own order: Ready, containment check, principal, its env.
	want := []string{"ready", "verify", "add step-" + r.copy.ID, "env step-" + r.copy.ID}
	if got := r.eg.callList(); !slices.Equal(got, want) {
		t.Errorf("egress calls = %v, want %v", got, want)
	}
}

func TestOpenRefusedWithoutEgress(t *testing.T) {
	// No egress service at all: refused, nothing is made.
	r := newOpenRig(t, nil)
	r.agent.e.egress = nil
	_, err := r.agent.PrepareOpen(context.Background(), r.req(""))
	var ref *OpenRefused
	if !errors.As(err, &ref) || ref.Reason != reasonNoBoxLayer || ref.Code != "box_unavailable" {
		t.Fatalf("err = %v, want OpenRefused %q", err, reasonNoBoxLayer)
	}
	if exists(filepath.Join(filepath.Dir(r.copy.Dir), "home")) {
		t.Error("a folder was prepared for a refused open")
	}
	// The egress layer cannot come up: the same.
	r = newOpenRig(t, nil)
	r.eg.readyErr = errors.New("no network")
	_, err = r.agent.PrepareOpen(context.Background(), r.req(""))
	if !errors.As(err, &ref) || ref.Reason != reasonNoBoxLayer {
		t.Fatalf("err = %v", err)
	}
	if c := r.eg.callList(); slices.Contains(c, "verify") || len(r.eg.grantList()) != 0 {
		t.Errorf("went on after Ready failed: %v", c)
	}
	// A box layer that is not the real runner cannot make the argv: refused.
	r = newOpenRig(t, nil)
	r.agent.e.box = onlyStepBox{r.agent.e.box}
	if _, err = r.agent.PrepareOpen(context.Background(), r.req("")); !errors.As(err, &ref) {
		t.Fatalf("err = %v", err)
	}
	if len(r.eg.callList()) != 0 {
		t.Errorf("egress was used for a box layer that cannot open: %v", r.eg.callList())
	}
}

// onlyStepBox hides everything of a step box but the StepBox methods.
type onlyStepBox struct{ StepBox }

func TestOpenRefusedOnContainment(t *testing.T) {
	r := newOpenRig(t, nil)
	r.eg.verifyErr = fmt.Errorf("%w: recreate the VM", box.ErrBoxUnavailable)
	_, err := r.agent.PrepareOpen(context.Background(), r.req(""))
	var ref *OpenRefused
	if !errors.As(err, &ref) || !strings.Contains(ref.Reason, "recreate the VM") || ref.Code != "box_unavailable" {
		t.Fatalf("err = %v, want the containment words", err)
	}
	if got := r.eg.callList(); !slices.Equal(got, []string{"ready", "verify"}) {
		t.Errorf("calls = %v: a principal was made, or the box was started, unchecked", got)
	}
	if exists(filepath.Join(filepath.Dir(r.copy.Dir), "home")) {
		t.Error("a folder was prepared for a refused open")
	}
}

// The words of a step ("for unattended runs") do not fit a session a person is sitting in: the
// no-token case says what the interactive start says, and the rest keep a step's words.
func TestOpenAuthErrorsAreWordedForASession(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{launcher.ErrNoHeadlessToken, launcher.ErrAccountNoToken.Error()},
		{launcher.ErrNoHeadless, "this project's agent cannot open a session"},
		{launcher.ErrStoreLocked, "the credential store is locked or not available"},
	} {
		r := newOpenRig(t, nil)
		r.auth.err = tc.err
		_, err := r.agent.PrepareOpen(context.Background(), r.req(""))
		var ref *OpenRefused
		if !errors.As(err, &ref) || ref.Reason != tc.want || ref.Code != "need_unmet" {
			t.Errorf("%v: err = %v", tc.err, err)
		}
		if strings.Contains(ref.Reason, "unattended") {
			t.Errorf("%v: %q speaks of unattended runs", tc.err, ref.Reason)
		}
		if len(r.eg.callList()) != 0 {
			t.Errorf("%v: egress used before the token was known: %v", tc.err, r.eg.callList())
		}
	}
	r := newOpenRig(t, nil)
	r.auth.err = errors.New("disk on fire")
	_, err := r.agent.PrepareOpen(context.Background(), r.req(""))
	var ref *OpenRefused
	if err == nil || errors.As(err, &ref) {
		t.Errorf("an unknown error is a plain error: %v", err)
	}
}

// Every error after the principal exists takes the principal away again, and
// leaves no box (none was started).
func TestOpenUndoesPrincipalOnError(t *testing.T) {
	id := func(r *openRig) string { return "step-" + r.copy.ID }
	for name, tc := range map[string]struct {
		edit    func(r *openRig)
		opts    func(*stepbox.Options)
		added   bool // a principal was made at all
		wantErr string
	}{
		"StepEnv fails": {edit: func(r *openRig) { r.eg.envErr = errors.New("no env") }, added: true, wantErr: "box layer is not available"},
		"no conversation copy": {edit: func(r *openRig) {
			if err := os.Remove(r.copy.Dir); err != nil {
				t.Fatal(err)
			}
		}, added: true, wantErr: "preparing the open folder"},
		"OpenArgs fails": {opts: func(o *stepbox.Options) { o.DockerBin = "docker" }, added: true, wantErr: "session's box could not be made"},
		"AddStep fails":  {edit: func(r *openRig) { r.eg.addErr = errors.New("proxy said no") }, wantErr: "proxy said no"},
	} {
		r := newOpenRig(t, tc.opts)
		if tc.edit != nil {
			tc.edit(r)
		}
		b, err := r.agent.PrepareOpen(context.Background(), r.req(""))
		if err == nil || b != nil {
			t.Errorf("%s: no error (%v)", name, b)
			continue
		}
		if r.eg.liveCount() != 0 {
			t.Errorf("%s: the principal is still live", name)
		}
		if tc.added && !slices.Contains(r.eg.callList(), "remove "+id(r)) {
			t.Errorf("%s: calls = %v, want a remove", name, r.eg.callList())
		}
		if !tc.added && slices.Contains(r.eg.callList(), "remove "+id(r)) {
			t.Errorf("%s: removed a principal that was never made", name)
		}
		if !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want it to say %q", name, err, tc.wantErr)
		}
		if strings.Contains(err.Error(), openToken) {
			t.Errorf("%s: the token is in the error: %v", name, err)
		}
		// The caller owns the copy and removes it: nothing here removed it.
		if !exists(filepath.Dir(r.copy.Dir)) {
			t.Errorf("%s: the open folder was removed by PrepareOpen", name)
		}
		for _, ev := range r.events.list() {
			if strings.HasPrefix(ev, "rmbox") {
				t.Errorf("%s: docker was called for a box that never started: %v", name, ev)
			}
		}
	}
}

func TestOpenCloseOrderAndOnce(t *testing.T) {
	r := newOpenRig(t, nil)
	b := r.open("")
	dir := filepath.Dir(r.copy.Dir)
	if !exists(dir) || r.eg.liveCount() != 1 {
		t.Fatal("the open box did not start with a folder and a principal")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	box := "ab-step-" + r.copy.ID
	want := []string{
		"rmbox " + box + " folder=true principal=true", // the box goes first, with everything still there
		"rmstep step-" + r.copy.ID + " folder=true",    // then the principal, the copy still there
	}
	if got := r.events.list(); !slices.Equal(got, want) {
		t.Fatalf("events = %v\nwant %v", got, want)
	}
	if exists(dir) { // and the copy last
		t.Error("the open folder is still there after Close")
	}
	if r.eg.liveCount() != 0 {
		t.Error("the principal is still live after Close")
	}
	// Once: a second and third Close (a UI End racing the box's own exit) do
	// nothing and say what the first said.
	_ = b.Close()
	_ = b.Close()
	if got := r.events.list(); len(got) != 2 {
		t.Errorf("a repeated Close ran again: %v", got)
	}
	// Concurrent Closes are still one.
	r2 := newOpenRig(t, nil)
	b2 := r2.open("")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = b2.Close() }()
	}
	wg.Wait()
	if got := r2.events.list(); len(got) != 2 {
		t.Errorf("concurrent Close ran %d steps: %v", len(got), got)
	}
}

// A box that will not go does not stop the principal and the copy from going:
// the error is reported, the sweep catches the box.
func TestOpenCloseReportsAFailedBoxRemovalAndGoesOn(t *testing.T) {
	r := newOpenRig(t, nil)
	b := r.open("")
	r.docker.rmErr = errors.New("daemon is gone")
	err := b.Close()
	if err == nil || !strings.Contains(err.Error(), "daemon is gone") {
		t.Errorf("Close = %v", err)
	}
	if r.eg.liveCount() != 0 || exists(filepath.Dir(r.copy.Dir)) {
		t.Error("the principal or the copy stayed after a failed box removal")
	}
	if again := b.Close(); again == nil || again.Error() != err.Error() {
		t.Errorf("a second Close = %v, want the first's answer %v", again, err)
	}
}

func TestOpenNeverBroker(t *testing.T) {
	r := newOpenRig(t, nil)
	b := r.open("")
	if c := r.br.callList(); len(c) != 0 {
		t.Errorf("the broker was asked: %v", c)
	}
	// The names the box is given: none is an AWS or broker name.
	for _, n := range eNames(b.Argv) {
		if strings.HasPrefix(n, "AWS_") || strings.Contains(strings.ToLower(n), "broker") {
			t.Errorf("the box is given %s", n)
		}
	}
	// Only the open folder's own pieces are mounted.
	var dsts []string
	for i, a := range b.Argv {
		if a == "--mount" {
			for _, kv := range strings.Split(b.Argv[i+1], ",") {
				if d, ok := strings.CutPrefix(kv, "dst="); ok {
					dsts = append(dsts, d)
				}
			}
		}
		if a == "-v" || a == "--volume" {
			t.Errorf("a volume: %v", b.Argv[i+1])
		}
	}
	slices.Sort(dsts)
	if want := []string{"/home/agent", "/home/agent/.claude/projects", "/work/agent"}; !slices.Equal(dsts, want) {
		t.Errorf("mount targets = %v, want %v", dsts, want)
	}
}

// Slice 1g, T5. The open folder has one root: the copy's, which made it. An
// executor built over another data root (two sources for one path, T2 Minor 4)
// still readies the folder the copy lives in, never one elsewhere.
func TestOpenFolderRootIsTheCopys(t *testing.T) {
	r := newOpenRig(t, nil)
	elsewhere := t.TempDir()
	r.agent.e.dataDir = elsewhere
	b, err := r.agent.PrepareOpen(context.Background(), r.req(""))
	if err != nil {
		t.Fatalf("PrepareOpen with another executor root: %v", err)
	}
	dir := filepath.Dir(r.copy.Dir)
	for _, n := range []string{"home", "agent"} {
		if !exists(filepath.Join(dir, n)) {
			t.Errorf("%s/ was not made in the copy's folder", n)
		}
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("something was made under the executor's own root: %v", entries)
	}
	_ = b.Close()
}

// A session that never started: Abandon removes the box and the principal and
// leaves the copy to its owner (the endpoint removes it); a later Close does
// nothing more, and Abandon after Close does nothing either.
func TestOpenAbandonKeepsTheCopyAndIsOnce(t *testing.T) {
	r := newOpenRig(t, nil)
	b := r.open("")
	dir := filepath.Dir(r.copy.Dir)
	if err := b.Abandon(); err != nil {
		t.Fatal(err)
	}
	box := "ab-step-" + r.copy.ID
	want := []string{
		"rmbox " + box + " folder=true principal=true",
		"rmstep step-" + r.copy.ID + " folder=true",
	}
	if got := r.events.list(); !slices.Equal(got, want) {
		t.Fatalf("events = %v\nwant %v", got, want)
	}
	if !exists(dir) {
		t.Error("Abandon removed the copy, which the caller owns")
	}
	_ = b.Abandon()
	_ = b.Close()
	if got := r.events.list(); len(got) != 2 {
		t.Errorf("a later Close or Abandon ran again: %v", got)
	}
	if !exists(dir) {
		t.Error("a Close after Abandon removed the copy (the first end decides)")
	}
}

// The caller's context ends in the middle of the open (the browser went away
// after the principal was made): the open fails, and the principal is still
// removed (closeNet runs on a context that outlives the caller's).
func TestOpenCancelledMidOpenRemovesThePrincipal(t *testing.T) {
	r := newOpenRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	r.eg.onEnv = cancel // the principal exists; the caller goes away
	b, err := r.agent.PrepareOpen(ctx, r.req(""))
	if err == nil || b != nil {
		t.Fatalf("PrepareOpen = %v, %v; want an error after the caller's context ended", b, err)
	}
	if r.eg.liveCount() != 0 {
		t.Error("the principal is still live")
	}
	if !slices.Contains(r.eg.callList(), "remove step-"+r.copy.ID) {
		t.Errorf("calls = %v, want the principal removed", r.eg.callList())
	}
	for _, ev := range r.events.list() {
		if strings.HasPrefix(ev, "rmbox") {
			t.Errorf("docker was called for a box that never started: %v", ev)
		}
	}
	if !exists(filepath.Dir(r.copy.Dir)) {
		t.Error("PrepareOpen removed the copy, which the caller owns")
	}
}

// An Open session continues a step's conversation with that step's tools, never
// more: a step that had none must not gain a shell when a person opens it.
func TestOpenKeepsTheStepsTools(t *testing.T) {
	for _, c := range []struct{ tools, offered, allow string }{
		{"none", "", `"allow":[]`},
		{"read", "Read,Glob,Grep", `"allow":["Read","Glob","Grep"]`},
	} {
		r := newOpenRig(t, nil)
		req := r.req("m")
		req.Tools = c.tools
		b, err := r.agent.PrepareOpen(context.Background(), req)
		if err != nil {
			t.Fatalf("PrepareOpen: %v", err)
		}
		tail := argvFrom(b.Argv, claudeBin)
		if i := slices.Index(tail, "--tools"); i < 0 || tail[i+1] != c.offered {
			t.Errorf("tools %q: argv %q, want --tools %q", c.tools, tail, c.offered)
		}
		settings, err := os.ReadFile(filepath.Join(filepath.Dir(r.copy.Dir), "agent", "settings.json"))
		if err != nil || !strings.Contains(string(settings), c.allow) {
			t.Errorf("tools %q: settings %s, %v; want %s", c.tools, settings, err, c.allow)
		}
	}
}
