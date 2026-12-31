package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
)

// fakeTokenBroker is a unix-socket broker that answers /v1/github/token with a
// token naming the owner it was asked for, or with a fixed error status.
type fakeTokenBroker struct {
	mu     sync.Mutex
	bodies []map[string]string
	auths  []string
	status int               // 0 = 200
	perms  map[string]string // nil = a reply without permissions (a PAT)
	sock   string
	// static answers /v1/static/token per entry name; a name not in the map is
	// 403. hang makes the route never answer (until the test ends).
	static      map[string]staticReply
	hang        bool
	staticMu    sync.Mutex
	stopped     chan struct{}
	statics     []string // names asked for, in order
	staticAuths []string
	// /v1/aws/window: window is the raw reply body, windowStatus the HTTP status
	// (0 = 200), windowHang never answers (until the test ends). All guarded by
	// windowMu.
	windowMu     sync.Mutex
	window       string
	windowStatus int
	windowHang   bool
	// cut makes /v1/aws/window and /v1/static/token send 200 headers and half a
	// body, then close the connection.
	cut         bool
	windowAuths []string
	windowCalls int
}

type staticReply struct {
	Value     string            `json:"value"`
	Env       []string          `json:"env"`
	ConfigEnv map[string]string `json:"config_env"`
}

func newFakeTokenBroker(t *testing.T) *fakeTokenBroker {
	t.Helper()
	dir, err := os.MkdirTemp("", "abx") // short: sun_path is ~107 bytes, GOTMPDIR is long
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeTokenBroker{sock: filepath.Join(dir, "b.sock"), stopped: make(chan struct{})}
	l, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/github/token", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		status := f.status
		perms := f.perms
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "owner not allowed"})
			return
		}
		reply := map[string]any{"token": "ghs_tok_" + body["owner"], "expires_at": "2027-01-15T08:15:00Z"}
		if perms != nil {
			reply["permissions"] = perms
		}
		_ = json.NewEncoder(w).Encode(reply)
	})
	mux.HandleFunc("/v1/static/token", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		f.staticMu.Lock()
		f.statics = append(f.statics, body["name"])
		f.staticAuths = append(f.staticAuths, r.Header.Get("Authorization"))
		rep, ok := f.static[body["name"]]
		hang := f.hang
		f.staticMu.Unlock()
		f.windowMu.Lock()
		cut := f.cut
		f.windowMu.Unlock()
		if cut {
			cutReply(w)
			return
		}
		if hang {
			select {
			case <-f.stopped:
			case <-r.Context().Done():
			}
			return
		}
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "token " + body["name"] + " is not bound to this session"})
			return
		}
		_ = json.NewEncoder(w).Encode(rep)
	})
	mux.HandleFunc("/v1/aws/window", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		f.windowMu.Lock()
		f.windowCalls++
		f.windowAuths = append(f.windowAuths, r.Header.Get("Authorization"))
		body, status, hang, cut := f.window, f.windowStatus, f.windowHang, f.cut
		f.windowMu.Unlock()
		if cut {
			cutReply(w)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if hang {
			select {
			case <-f.stopped:
			case <-r.Context().Done():
			}
			return
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = w.Write([]byte(body))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Shutdown(context.Background()) })
	t.Cleanup(func() { close(f.stopped) }) // runs before Shutdown, so a hung request cannot stall it
	return f
}

// cutReply answers 200 with a Content-Length it never meets, sends part of the
// body and closes the connection.
func cutReply(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 500\r\n\r\n{\"now\":\"2026-12-"))
	conn.Close()
}

func (f *fakeTokenBroker) calls() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.bodies...)
}

func ghScriptDir(t *testing.T) string {
	t.Helper()
	dir, err := EnsureBindingDir(t.TempDir(), config.Bindings{GitHub: ghTwoOwners()})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func brokerEnv(f *fakeTokenBroker) []string {
	return []string{"AGENTBOX_BROKER=unix://" + f.sock, "AGENTBOX_BROKER_TOKEN=sess-tok"}
}

func TestGitHelperPathForms(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		for _, tc := range []struct{ path, owner string }{
			{"CuliOps/agent-box", "CuliOps"},
			{"culiops/agent-box.git", "culiops"},
			{"culiops/agent-box/", "culiops"},
			{"culiops/agent-box.git/", "culiops"},
		} {
			before := len(f.calls())
			in := "protocol=https\nhost=github.com\npath=" + tc.path + "\n\n"
			out, stderr, code := run.node("", in, []string{js, "github-git", "get"}, brokerEnv(f)...)
			want := "username=x-access-token\npassword=ghs_tok_" + tc.owner + "\n"
			if code != 0 || out != want || stderr != "" {
				t.Fatalf("%s: code=%d out=%q stderr=%q", tc.path, code, out, stderr)
			}
			calls := f.calls()
			if len(calls) != before+1 || calls[before]["owner"] != tc.owner || calls[before]["repo"] != "agent-box" {
				t.Fatalf("%s: broker saw %v", tc.path, calls)
			}
		}
		if f.auths[0] != "Bearer sess-tok" {
			t.Fatalf("auth header %q", f.auths[0])
		}
	})
}

func TestGitHelperIgnoresOtherHosts(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		for _, in := range []string{
			"protocol=https\nhost=gitlab.com\npath=culiops/x\n\n",
			"protocol=http\nhost=github.com\npath=culiops/x\n\n",
			"protocol=https\nhost=github.com.evil.example\npath=culiops/x\n\n",
			"protocol=https\nhost=github.com\n\n", // no path: not a repo
		} {
			out, stderr, code := run.node("", in, []string{js, "github-git", "get"}, brokerEnv(f)...)
			if code != 0 || out != "" || stderr != "" {
				t.Fatalf("%q: code=%d out=%q stderr=%q", in, code, out, stderr)
			}
		}
		if n := len(f.calls()); n != 0 {
			t.Fatalf("broker called %d times for a request that is not a github.com repo", n)
		}
	})
}

func TestGitHelperStoreEraseNoop(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		for _, op := range []string{"store", "erase", ""} {
			args := []string{js, "github-git"}
			if op != "" {
				args = append(args, op)
			}
			out, stderr, code := run.node("", "protocol=https\nhost=github.com\npath=culiops/x\n\n", args, brokerEnv(f)...)
			if code != 0 || out != "" || stderr != "" {
				t.Fatalf("op %q: code=%d out=%q stderr=%q", op, code, out, stderr)
			}
		}
		if n := len(f.calls()); n != 0 {
			t.Fatalf("broker called %d times", n)
		}
	})
}

func TestGitHelperBrokerErrorNoStdout(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.status = 403
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		out, stderr, code := run.node("", "protocol=https\nhost=github.com\npath=other/x\n\n", []string{js, "github-git", "get"}, brokerEnv(f)...)
		if code != 0 || out != "" || stderr != "agentbox: owner not allowed\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		// An unreachable broker is the same: git fails normally, nothing on stdout.
		out, stderr, code = run.node("", "protocol=https\nhost=github.com\npath=a/x\n\n", []string{js, "github-git", "get"},
			"AGENTBOX_BROKER=unix://"+filepath.Join(t.TempDir(), "none.sock"), "AGENTBOX_BROKER_TOKEN=tok-secret-xyz")
		if code != 0 || out != "" || !strings.HasPrefix(stderr, "agentbox: ") || strings.Contains(stderr, "tok-secret-xyz") {
			t.Fatalf("unreachable: code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

const hostHint = "agentbox: this project's GitHub binding is read only (contents: read), so git push from this Host session fails. CuliBox uses the user's own GitHub login on Host when this machine has one: ask the user to sign in with gh auth login on this machine, outside this session, then start a new session.\n"

const hostGitIn = "protocol=https\nhost=github.com\npath=culiops/x\n\n"

func TestGitHelperHostReadOnlyHintOnce(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.perms = map[string]string{"contents": "read"}
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		env := append(brokerEnv(f), "AGENTBOX_DIR="+t.TempDir())
		want := "username=x-access-token\npassword=ghs_tok_culiops\n"
		out, stderr, code := run.node("", hostGitIn, []string{js, "github-git", "get"}, env...)
		if code != 0 || out != want || stderr != hostHint {
			t.Fatalf("first: code=%d out=%q stderr=%q", code, out, stderr)
		}
		out, stderr, code = run.node("", hostGitIn, []string{js, "github-git", "get"}, env...)
		if code != 0 || out != want || stderr != "" {
			t.Fatalf("second: code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestGitHelperHostCanPushNoHint(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.perms = map[string]string{"contents": "write"}
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		env := append(brokerEnv(f), "AGENTBOX_DIR="+t.TempDir())
		_, stderr, code := run.node("", hostGitIn, []string{js, "github-git", "get"}, env...)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

func TestGitHelperBoxNeverHints(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.perms = map[string]string{"contents": "read"}
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		_, stderr, code := run.node("", hostGitIn, []string{js, "github-git", "get"}, brokerEnv(f)...)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

func TestGitHelperNoPermissionsNoHint(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t) // perms nil: a PAT reply carries only the token
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		env := append(brokerEnv(f), "AGENTBOX_DIR="+t.TempDir())
		_, stderr, code := run.node("", hostGitIn, []string{js, "github-git", "get"}, env...)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

func TestGitHelperHostRefusalPointsToMachineLogin(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.status = 403
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		env := append(brokerEnv(f), "AGENTBOX_DIR="+t.TempDir())
		want := "agentbox: owner not allowed\nagentbox: CuliBox uses the user's own GitHub login on Host when this machine has one: ask the user to sign in with gh auth login on this machine, outside this session, then start a new session.\n"
		for i := 0; i < 2; i++ { // every refusal, not once
			out, stderr, code := run.node("", hostGitIn, []string{js, "github-git", "get"}, env...)
			if code != 0 || out != "" || stderr != want {
				t.Fatalf("run %d: code=%d out=%q stderr=%q", i, code, out, stderr)
			}
		}
	})
}

// The AWS credential_process mode is untouched by the new mode.
func TestCredScriptAWSModeStillRefusesWithoutToken(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		_, stderr, code := run.node("", "", []string{js}, "AGENTBOX_BROKER=unix://"+f.sock)
		if code != 1 || !strings.Contains(stderr, "not a CuliBox AWS session") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

// fakeGh is a stand-in for the real gh: it prints the token it was given and its argv.
func fakeGh(t *testing.T, exit string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gh")
	body := "#!/bin/sh\necho \"TOKEN=$GH_TOKEN\"\necho \"ARGV=$*\"\nexit " + exit + "\n"
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGhWrapperOwnerResolution(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		real := fakeGh(t, "0")
		for _, tc := range []struct {
			name  string
			args  []string
			env   []string
			owner string
			repo  string
			argv  string
		}{
			{"-R sep", []string{"-R", "a/b", "pr", "list"}, nil, "a", "b", "-R a/b pr list"},
			{"-R glued", []string{"pr", "list", "-Ra/b"}, nil, "a", "b", "pr list -Ra/b"},
			{"--repo sep", []string{"issue", "list", "--repo", "a/b"}, nil, "a", "b", "issue list --repo a/b"},
			{"--repo=", []string{"--repo=a/b", "run", "list"}, nil, "a", "b", "--repo=a/b run list"},
			{"flag beats env", []string{"-R", "a/b"}, []string{"GH_REPO=c/d"}, "a", "b", "-R a/b"},
			{"GH_REPO", []string{"pr", "list"}, []string{"GH_REPO=c/d"}, "c", "d", "pr list"},
			{"GH_REPO with host", []string{"pr", "list"}, []string{"GH_REPO=github.com/c/d"}, "c", "d", "pr list"},
			{"first owner", []string{"api", "user"}, nil, "culiops", "", "api user"},
		} {
			before := len(f.calls())
			env := append(append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=culiops,CuliOps2"), tc.env...)
			out, stderr, code := run.node(t.TempDir(), "", append([]string{js}, tc.args...), env...)
			if code != 0 || stderr != "" {
				t.Fatalf("%s: code=%d stderr=%q", tc.name, code, stderr)
			}
			if !strings.Contains(out, "TOKEN=ghs_tok_"+tc.owner+"\n") || !strings.Contains(out, "ARGV="+tc.argv+"\n") {
				t.Fatalf("%s: out=%q", tc.name, out)
			}
			calls := f.calls()
			if len(calls) != before+1 || calls[before]["owner"] != tc.owner || calls[before]["repo"] != tc.repo {
				t.Fatalf("%s: broker saw %v", tc.name, calls)
			}
		}
	})
}

// URL-form repos (what gh accepts and people paste) are parsed; a value that
// is present but cannot be read fails closed instead of falling back to the
// first owner, which for a PAT owner would be the wrong token.
func TestGhWrapperURLFormRepo(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		real := fakeGh(t, "0")
		for _, tc := range []struct {
			name  string
			args  []string
			env   []string
			owner string
			repo  string
		}{
			{"-R https", []string{"-R", "https://github.com/CuliOps/agent-box", "pr", "list"}, nil, "CuliOps", "agent-box"},
			{"-R https .git slash", []string{"-R", "https://github.com/o/r.git/"}, nil, "o", "r"},
			{"--repo= https", []string{"--repo=https://github.com/o/r"}, nil, "o", "r"},
			{"GH_REPO scp", []string{"pr", "list"}, []string{"GH_REPO=git@github.com:culiops/agent-box.git"}, "culiops", "agent-box"},
			{"HOST/O/R", []string{"-R", "github.com/o/r"}, nil, "o", "r"},
		} {
			before := len(f.calls())
			env := append(append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=other"), tc.env...)
			out, stderr, code := run.node(t.TempDir(), "", append([]string{js}, tc.args...), env...)
			calls := f.calls()
			if code != 0 || stderr != "" || len(calls) != before+1 || calls[before]["owner"] != tc.owner || calls[before]["repo"] != tc.repo {
				t.Fatalf("%s: code=%d out=%q stderr=%q calls=%v", tc.name, code, out, stderr, calls)
			}
		}
		// Another host in URL form: the real gh runs unminted.
		before := len(f.calls())
		env := append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=other")
		out, stderr, code := run.node(t.TempDir(), "", []string{js, "-R", "https://gitlab.com/a/b", "pr", "list"}, env...)
		if code != 0 || stderr != "" || !strings.Contains(out, "TOKEN=\n") || len(f.calls()) != before {
			t.Fatalf("other host: code=%d out=%q stderr=%q calls=%v", code, out, stderr, f.calls())
		}
		// Unparseable: fail closed, no broker call, no fallback to AGENTBOX_GH_OWNERS.
		for _, tc := range []struct {
			name string
			args []string
			env  []string
		}{
			{"-R no repo", []string{"-R", "https://github.com/a"}, nil},
			{"--repo= no repo", []string{"--repo=https://github.com/a/"}, nil},
			{"GH_REPO garbage", []string{"pr", "list"}, []string{"GH_REPO=https://github.com/"}},
		} {
			before := len(f.calls())
			env := append(append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=other"), tc.env...)
			out, stderr, code := run.node(t.TempDir(), "", append([]string{js}, tc.args...), env...)
			if code != 1 || out != "" || !strings.Contains(stderr, "cannot read the repository in") || !strings.Contains(stderr, "use -R OWNER/REPO") || len(f.calls()) != before {
				t.Fatalf("%s: code=%d out=%q stderr=%q calls=%v", tc.name, code, out, stderr, f.calls())
			}
		}
	})
}

// A target on another host than github.com must never get a github.com token:
// the real gh runs unminted (no broker call, no GH_TOKEN).
func TestGhWrapperOtherHostRunsUnminted(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		real := fakeGh(t, "0")
		for _, tc := range []struct {
			name string
			args []string
			env  []string
		}{
			{"-R host", []string{"-R", "ghe.example.org/a/b", "pr", "list"}, nil},
			{"-R glued host", []string{"pr", "list", "-Rghe.example.org/a/b"}, nil},
			{"--repo= host", []string{"--repo=ghe.example.org/a/b", "pr", "list"}, nil},
			{"GH_REPO host", []string{"pr", "list"}, []string{"GH_REPO=ghe.example.org/a/b"}},
			{"GH_HOST", []string{"pr", "list"}, []string{"GH_HOST=ghe.example.org"}},
			{"GH_HOST with -R", []string{"-R", "a/b", "pr", "list"}, []string{"GH_HOST=ghe.example.org"}},
			{"--hostname", []string{"api", "--hostname", "ghe.example.org", "user"}, nil},
			{"--hostname=", []string{"api", "--hostname=ghe.example.org", "user"}, nil},
		} {
			before := len(f.calls())
			env := append(append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=culiops,CuliOps2"), tc.env...)
			out, stderr, code := run.node(t.TempDir(), "", append([]string{js}, tc.args...), env...)
			if code != 0 || stderr != "" {
				t.Fatalf("%s: code=%d stderr=%q", tc.name, code, stderr)
			}
			if !strings.Contains(out, "TOKEN=\n") || !strings.Contains(out, "ARGV="+strings.Join(tc.args, " ")+"\n") {
				t.Fatalf("%s: out=%q (want the real gh run with an empty GH_TOKEN)", tc.name, out)
			}
			if n := len(f.calls()); n != before {
				t.Fatalf("%s: broker was called (%v)", tc.name, f.calls())
			}
		}
		// GH_HOST=github.com is the default host: still minted.
		before := len(f.calls())
		env := append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=culiops", "GH_HOST=github.com")
		out, _, code := run.node(t.TempDir(), "", []string{js, "-R", "a/b", "pr", "list"}, env...)
		if code != 0 || !strings.Contains(out, "TOKEN=ghs_tok_a\n") || len(f.calls()) != before+1 {
			t.Fatalf("GH_HOST=github.com: code=%d out=%q", code, out)
		}
	})
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := bounded(t, bareEnv(t), "git", args...)
	c.Dir = dir
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, b)
	}
}

func TestGhWrapperOriginRemote(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not installed")
		}
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		real := fakeGh(t, "0")
		for _, tc := range []struct{ remote, owner, repo string }{
			{"https://github.com/o1/r1.git", "o1", "r1"},
			{"https://github.com/o2/r2", "o2", "r2"},
			{"git@github.com:o3/r3.git", "o3", "r3"},
			{"ssh://git@github.com/o4/r4.git", "o4", "r4"},
			{"https://x-access-token@github.com/o5/r5.git", "o5", "r5"},
			{"https://gitlab.com/o6/r6.git", "culiops", ""}, // not GitHub: first owner
			{"https://github.com.evil.example/o7/r7.git", "culiops", ""},
		} {
			dir := t.TempDir()
			gitIn(t, dir, "init", "-q")
			gitIn(t, dir, "remote", "add", "origin", tc.remote)
			before := len(f.calls())
			env := append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=culiops,CuliOps2")
			out, stderr, code := run.node(dir, "", []string{js, "pr", "list"}, env...)
			calls := f.calls()
			if code != 0 || len(calls) != before+1 || calls[before]["owner"] != tc.owner || calls[before]["repo"] != tc.repo {
				t.Fatalf("%s: code=%d out=%q stderr=%q calls=%v", tc.remote, code, out, stderr, calls)
			}
		}
		// A git that cannot start does not hide the one after it on the PATH.
		dir, stale := t.TempDir(), t.TempDir()
		gitIn(t, dir, "init", "-q")
		gitIn(t, dir, "remote", "add", "origin", "https://github.com/o8/r8.git")
		if err := os.WriteFile(filepath.Join(stale, "git"), []byte("#!/nonexistent/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		before := len(f.calls())
		env := append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS=culiops", "PATH="+stale+":"+os.Getenv("PATH"))
		_, stderr, code := run.node(dir, "", []string{js, "pr", "list"}, env...)
		if calls := f.calls(); code != 0 || len(calls) != before+1 || calls[before]["owner"] != "o8" {
			t.Fatalf("a stale git first: code=%d stderr=%q calls=%v", code, stderr, calls)
		}
	})
}

func TestGhWrapperExitCode(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		env := append(brokerEnv(f), "AGENTBOX_GH_REAL="+fakeGh(t, "3"), "AGENTBOX_GH_OWNERS=culiops")
		if _, _, code := run.node(t.TempDir(), "", []string{js, "pr", "list"}, env...); code != 3 {
			t.Fatalf("exit code %d, want the child's 3", code)
		}
	})
}

func TestGhWrapperBrokerErrorExits1(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.status = 403
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		env := append(brokerEnv(f), "AGENTBOX_GH_REAL="+fakeGh(t, "0"), "AGENTBOX_GH_OWNERS=culiops")
		out, stderr, code := run.node(t.TempDir(), "", []string{js, "pr", "list"}, env...)
		if code != 1 || out != "" || stderr != "agentbox: owner not allowed\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		// No owner known at all: nothing to ask for.
		env = append(brokerEnv(f), "AGENTBOX_GH_REAL="+fakeGh(t, "0"))
		_, stderr, code = run.node(t.TempDir(), "", []string{js, "pr", "list"}, env...)
		if code != 1 || !strings.HasPrefix(stderr, "agentbox: ") {
			t.Fatalf("no owner: code=%d stderr=%q", code, stderr)
		}
	})
}

// #360: a Host session whose PATH had no gh gets the wrapper with no
// AGENTBOX_GH_REAL. It says gh is not installed and mints nothing: a token
// minted for a gh that cannot run is an audited "minted" row for nothing.
func TestGhWrapperWithoutRealGhMintsNothing(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		for _, real := range []string{filepath.Join(t.TempDir(), "gh"), ""} {
			env := append(brokerEnv(f), "AGENTBOX_GH_OWNERS=culiops")
			if real != "" {
				env = append(env, "AGENTBOX_GH_REAL="+real)
			} else if _, err := os.Stat("/opt/gh/bin/gh"); err == nil {
				continue // this machine has the box's gh: the default path is real here
			}
			out, stderr, code := run.node(t.TempDir(), "", []string{js, "api", "user"}, env...)
			if code != 1 || out != "" || !strings.Contains(stderr, "agentbox: gh is not installed on this machine") {
				t.Fatalf("real=%q: code=%d out=%q stderr=%q", real, code, out, stderr)
			}
			if n := len(f.calls()); n != 0 {
				t.Fatalf("real=%q: broker called %d times", real, n)
			}
		}
	})
}

// A signal sent to the wrapper alone reaches the child, and the wrapper exits
// 128+n. Ctrl-\ goes to the whole group, as from a terminal: the scripts do not
// catch it and end by it, which a shell reports as the same 128+n. Neither way
// is anything printed.
func TestHelperForwardsSignals(t *testing.T) {
	defaultSignals(t)
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"grafana-cloud": grafanaReply()}
		gh, env := filepath.Join(ghScriptDir(t), "agentbox-gh.js"), filepath.Join(envScriptDir(t), "agentbox-env.js")
		p := filepath.Join(t.TempDir(), "gh")
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho ready\nexec sleep 30\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		ghArgs, envArgs := []string{gh, "pr", "list"}, []string{env, "grafana-cloud", "--", p}
		for _, tc := range []struct {
			args  []string
			sig   syscall.Signal
			group bool
		}{
			{ghArgs, syscall.SIGINT, false},
			{ghArgs, syscall.SIGTERM, false},
			{ghArgs, syscall.SIGQUIT, true},
			{envArgs, syscall.SIGINT, false},
			{envArgs, syscall.SIGTERM, false},
			{envArgs, syscall.SIGHUP, false},
			{envArgs, syscall.SIGQUIT, true},
		} {
			t.Run(strings.TrimSuffix(filepath.Base(tc.args[0]), ".js")+" "+tc.sig.String(), func(t *testing.T) {
				run.t = t
				cmd := run.command(tc.args, bareEnv(t, append(brokerEnv(f), "AGENTBOX_GH_REAL="+p, "AGENTBOX_GH_OWNERS=culiops")...)...)
				cmd.Dir = t.TempDir() // SIGQUIT may leave a core file
				var stderr strings.Builder
				cmd.Stderr = &stderr
				pipe, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
				buf := make([]byte, 6)
				if _, err := io.ReadFull(pipe, buf); err != nil || string(buf) != "ready\n" {
					t.Fatalf("child never started: %q %v", buf, err)
				}
				to := cmd.Process.Pid
				if tc.group {
					to = -to
				}
				if err := syscall.Kill(to, tc.sig); err != nil {
					t.Fatal(err)
				}
				_ = cmd.Wait()
				if cmd.ProcessState == nil {
					t.Fatal("the wrapper did not end")
				}
				code := cmd.ProcessState.ExitCode()
				if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() && tc.group && !run.program {
					code = 128 + int(ws.Signal())
				}
				if want := 128 + int(tc.sig); code != want || stderr.Len() != 0 {
					t.Fatalf("%v (code %d), want %d; %d lines on stderr: %.200q", cmd.ProcessState, code, want, strings.Count(stderr.String(), "\n"), stderr.String())
				}
			})
		}
	})
}

// The program only: a signal that was ignored when it started (nohup, a job in
// the background of a script) stays ignored in the command. Under node it does
// not: node sets every signal of a child back to its default.
func TestHelperKeepsAnIgnoredSignal(t *testing.T) {
	defaultSignals(t)
	run := helperRun{t: t, program: true}
	f := newFakeTokenBroker(t)
	f.static = map[string]staticReply{"grafana-cloud": grafanaReply()}
	gh, env := filepath.Join(ghScriptDir(t), "agentbox-gh.js"), filepath.Join(envScriptDir(t), "agentbox-env.js")
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGINT} {
		n := strconv.Itoa(int(sig))
		p := filepath.Join(t.TempDir(), "gh")
		if err := os.WriteFile(p, []byte("#!/bin/sh\nkill -"+n+" $$\necho survived\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{gh, "pr", "list"}, {env, "grafana-cloud", "--", p}} {
			plain := run.command(args, bareEnv(t, append(brokerEnv(f), "AGENTBOX_GH_REAL="+p, "AGENTBOX_GH_OWNERS=culiops")...)...)
			ignoring := bounded(t, plain.Env, "sh", append([]string{"-c", "trap '' " + n + `; exec "$0" "$@"`}, plain.Args...)...)
			name := filepath.Base(args[0]) + " " + sig.String()
			if out, stderr, code := runToEnd(t, ignoring, "", ""); code != 0 || out != "survived\n" || stderr != "" {
				t.Errorf("%s ignored on entry: code=%d out=%q stderr=%q", name, code, out, stderr)
			}
			if out, stderr, code := runToEnd(t, plain, "", ""); code != 128+int(sig) || out != "" || stderr != "" {
				t.Errorf("%s not ignored: code=%d out=%q stderr=%q", name, code, out, stderr)
			}
		}
	}
}

// ---- agentbox-env ----

const fakeSecret = "tok-SECRET-1234"

// listingTokens are two entries that exercise the listing: one with a label,
// prod flag, description, config, a port and a private range, one with a file
// value and a bare host. Neither value reference may reach the listing.
func listingTokens() []config.StaticToken {
	return []config.StaticToken{
		{Name: "grafana-cloud", Provider: "grafana", Label: "Grafana", Prod: true, Description: "Dashboards and alerts",
			Value:     config.KeyRef{Type: "env", Var: "GRAFANA_SA_TOKEN"},
			Env:       []string{"GRAFANA_SERVICE_ACCOUNT_TOKEN"},
			ConfigEnv: map[string]string{"GRAFANA_URL": "https://acme.grafana.net"},
			Egress:    []config.TokenEgress{{Host: "acme.grafana.net"}, {Host: "sentry.corp.example", Port: 8443, Private: true, CIDR: "10.20.0.0/16"}},
			MCP:       &config.TokenMCP{Server: "grafana", Command: "mcp-grafana"}},
		{Name: "atlassian", Value: config.KeyRef{Type: "file", Path: "/home/u/.config/agent-box/atlassian.token"},
			Env: []string{"JIRA_API_TOKEN"}, Egress: []config.TokenEgress{{Host: "acme.atlassian.net"}}},
	}
}

func envScriptDir(t *testing.T) string {
	t.Helper()
	dir, err := EnsureBindingDir(t.TempDir(), config.Bindings{Tokens: listingTokens()})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func grafanaReply() staticReply {
	return staticReply{Value: fakeSecret, Env: []string{"GRAFANA_SERVICE_ACCOUNT_TOKEN"},
		ConfigEnv: map[string]string{"GRAFANA_URL": "https://acme.grafana.net"}}
}

func TestAgentboxEnvRunsChildWithEnv(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"grafana-cloud": grafanaReply()}
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		out, stderr, code := run.node("", "", []string{js, "grafana-cloud", "--", "sh", "-c",
			`echo "$GRAFANA_SERVICE_ACCOUNT_TOKEN $GRAFANA_URL"`}, brokerEnv(f)...)
		if code != 0 || out != fakeSecret+" https://acme.grafana.net\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if strings.Contains(stderr, fakeSecret) || strings.Contains(stderr, "SECRET") {
			t.Fatalf("wrapper leaked the value: %q", stderr)
		}
		if got := f.staticAuths; len(got) != 1 || got[0] != "Bearer sess-tok" {
			t.Fatalf("auth headers %v", got)
		}
		if got := f.statics; len(got) != 1 || got[0] != "grafana-cloud" {
			t.Fatalf("broker saw %v", got)
		}
	})
}

func TestAgentboxEnvAbortsBeforeExec(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"grafana-cloud": grafanaReply()}
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		marker := filepath.Join(t.TempDir(), "ran")
		_, stderr, code := run.node("", "", []string{js, "grafana-cloud", "other", "--", "touch", marker}, brokerEnv(f)...)
		if code != 1 || stderr != "agentbox-env: other: token other is not bound to this session\n" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the child ran although a fetch failed")
		}
		if strings.Contains(stderr, fakeSecret) {
			t.Fatal("leaked")
		}
	})
}

func TestAgentboxEnvRefusesSharedName(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{
			"sentry-staging": {Value: fakeSecret, Env: []string{"SENTRY_AUTH_TOKEN"}},
			"sentry-prod":    {Value: "tok-OTHER-5678", Env: []string{"SENTRY_AUTH_TOKEN"}},
		}
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		marker := filepath.Join(t.TempDir(), "ran")
		_, stderr, code := run.node("", "", []string{js, "sentry-staging", "sentry-prod", "--", "touch", marker}, brokerEnv(f)...)
		if code != 1 || stderr != "agentbox-env: sentry-staging and sentry-prod both set SENTRY_AUTH_TOKEN; name one\n" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the child ran")
		}
		// A config_env clash counts too.
		f.staticMu.Lock()
		f.static = map[string]staticReply{
			"a": {Value: "x", Env: []string{"A_TOKEN"}, ConfigEnv: map[string]string{"SHARED_URL": "1"}},
			"b": {Value: "y", Env: []string{"B_TOKEN"}, ConfigEnv: map[string]string{"SHARED_URL": "2"}},
		}
		f.staticMu.Unlock()
		_, stderr, code = run.node("", "", []string{js, "a", "b", "--", "true"}, brokerEnv(f)...)
		if code != 1 || stderr != "agentbox-env: a and b both set SHARED_URL; name one\n" {
			t.Fatalf("config clash: code=%d stderr=%q", code, stderr)
		}
	})
}

func TestAgentboxEnvUsage(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"a": grafanaReply()}
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		for _, args := range [][]string{
			{},                       // nothing
			{"a", "true"},            // no --
			{"--", "true"},           // no names
			{"a", "--"},              // no command
			{"a", "a", "--", "true"}, // a name twice
		} {
			_, stderr, code := run.node("", "", append([]string{js}, args...), brokerEnv(f)...)
			if code != 2 || !strings.HasPrefix(stderr, "usage: agentbox-env NAME [NAME...] -- CMD [ARGS...]") {
				t.Fatalf("%v: code=%d stderr=%q", args, code, stderr)
			}
		}
		if n := len(f.statics); n != 0 {
			t.Fatalf("a usage error still called the broker %d times", n)
		}
	})
}

func TestAgentboxEnvExitAndSignal(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"grafana-cloud": grafanaReply()}
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		_, _, code := run.node("", "", []string{js, "grafana-cloud", "--", "sh", "-c", "exit 7"}, brokerEnv(f)...)
		if code != 7 {
			t.Fatalf("child exit 7: wrapper exit %d", code)
		}
		// The child kills itself, so the test does not race a signal sent from outside.
		_, _, code = run.node("", "", []string{js, "grafana-cloud", "--", "sh", "-c", "kill -TERM $$"}, brokerEnv(f)...)
		if code != 143 {
			t.Fatalf("child killed by SIGTERM: wrapper exit %d, want 143", code)
		}
		// A command that does not exist is a spawn error: 127, and no value printed.
		_, stderr, code := run.node("", "", []string{js, "grafana-cloud", "--", "/nonexistent/agentbox-cmd"}, brokerEnv(f)...)
		if code != 127 || strings.Contains(stderr, fakeSecret) || !strings.HasPrefix(stderr, "agentbox-env: cannot run ") {
			t.Fatalf("spawn error: code=%d stderr=%q", code, stderr)
		}
	})
}

func TestAgentboxEnvList(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		dir := envScriptDir(t)
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"grafana-cloud": grafanaReply()}
		out, stderr, code := run.node("", "", []string{filepath.Join(dir, "agentbox-env.js"), "--list"},
			"AGENTBOX_ENV_LIST_FILE="+filepath.Join(dir, TokensFile)) // no broker env: --list makes no call
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		for _, want := range []string{"grafana-cloud", "[Grafana]", "[prod]", "grafana", "Dashboards and alerts",
			"GRAFANA_SERVICE_ACCOUNT_TOKEN", "GRAFANA_URL=https://acme.grafana.net",
			"acme.grafana.net", "sentry.corp.example:8443 (private)", "mcp: grafana", "atlassian", "acme.atlassian.net"} {
			if !strings.Contains(out, want) {
				t.Errorf("listing lacks %q:\n%s", want, out)
			}
		}
		for _, bad := range []string{fakeSecret, "GRAFANA_SA_TOKEN", "/home/u/.config", "atlassian.token"} {
			if strings.Contains(out, bad) {
				t.Errorf("listing shows %q:\n%s", bad, out)
			}
		}
		if n := len(f.statics); n != 0 {
			t.Fatalf("--list called the broker %d times", n)
		}
	})
}

func TestAgentboxEnvListMissingFile(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		// Every listing points at a missing file: run inside a CuliBox box, the
		// defaults under /opt/agentbox may exist.
		none := filepath.Join(t.TempDir(), "none.json")
		_, stderr, code := run.node("", "", []string{js, "--list"}, "AGENTBOX_ENV_LIST_FILE="+none,
			"AGENTBOX_ENV_AWS_FILE="+none, "AGENTBOX_ENV_GITHUB_FILE="+none)
		if code != 1 || !strings.HasPrefix(stderr, "agentbox-env: cannot read the token list") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

// The wrapper's own timeout is 10 s; AGENTBOX_ENV_TIMEOUT_MS shortens it for
// this test only, so the suite does not wait the real 10 s.
func TestAgentboxEnvTimeout(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.hang = true
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		marker := filepath.Join(t.TempDir(), "ran")
		start := time.Now()
		_, stderr, code := run.node("", "", []string{js, "grafana-cloud", "--", "touch", marker},
			append(brokerEnv(f), "AGENTBOX_ENV_TIMEOUT_MS=500")...)
		if code != 1 || !strings.Contains(stderr, "timed out") || !strings.HasPrefix(stderr, "agentbox-env: grafana-cloud: ") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if d := time.Since(start); d > 12*time.Second {
			t.Fatalf("took %s", d)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the child ran")
		}
	})
}

// The override can only shorten the 10 s default: a non-finite, huge or junk value
// must not become a timer that fires at once (Node clamps an overflowing delay to
// 1 ms and warns). A broker that answers promptly is enough to see that.
func TestAgentboxEnvTimeoutOverrideIsClamped(t *testing.T) {
	for _, v := range []string{"Infinity", "1e20", "NaN", "-5", "abc", "5000"} {
		t.Run(v, func(t *testing.T) {
			eachHelper(t, func(t *testing.T, run helperRun) {
				f := newFakeTokenBroker(t)
				f.static = map[string]staticReply{"grafana-cloud": grafanaReply()}
				js := filepath.Join(envScriptDir(t), "agentbox-env.js")
				out, stderr, code := run.node("", "", []string{js, "grafana-cloud", "--", "sh", "-c", `echo "$GRAFANA_URL"`}, append(brokerEnv(f), "AGENTBOX_ENV_TIMEOUT_MS="+v)...)
				if code != 0 || out != "https://acme.grafana.net\n" || stderr != "" {
					t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
				}
			})
		})
	}
}

func TestAgentboxEnvNoBrokerEnv(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		_, stderr, code := run.node("", "", []string{js, "a", "--", "true"})
		if code != 1 || !strings.Contains(stderr, "AGENTBOX_BROKER") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

// --- #155 task 7: AWS connections in the in-box scripts ---

// fakeCredBroker answers /v1/credentials and records each raw body.
type fakeCredBroker struct {
	mu     sync.Mutex
	bodies []string
	ctypes []string
	sock   string
}

func newFakeCredBroker(t *testing.T) *fakeCredBroker {
	t.Helper()
	dir, err := os.MkdirTemp("", "abx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeCredBroker{sock: filepath.Join(dir, "b.sock")}
	l, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/credentials", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies = append(f.bodies, string(raw))
		f.ctypes = append(f.ctypes, r.Header.Get("Content-Type"))
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"Version":1,"AccessKeyId":"AKIA","SecretAccessKey":"s","SessionToken":"t"}`))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Shutdown(context.Background()) })
	return f
}

func (f *fakeCredBroker) env() []string {
	return []string{"AGENTBOX_BROKER=unix://" + f.sock, "AGENTBOX_BROKER_TOKEN=sess-tok"}
}

func (f *fakeCredBroker) seen() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodies...), append([]string(nil), f.ctypes...)
}

func TestCredAwsNoNameGuidance(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeCredBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		out, stderr, code := run.node("", "", []string{js, "aws"}, f.env()...)
		want := "agentbox: " + noDefaultAWS + "\n"
		if code != 1 || stderr != want || out != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
		}
		if b, _ := f.seen(); len(b) != 0 {
			t.Fatalf("guidance made %d broker calls", len(b))
		}
		// Even with no broker env at all, the guidance is the answer (no network, no token needed).
		_, stderr, code = run.node("", "", []string{js, "aws"})
		if code != 1 || stderr != want {
			t.Fatalf("no env: code=%d stderr=%q", code, stderr)
		}
	})
}

// noDefaultAWS is what the [default] profile of a session with connections says.
const noDefaultAWS = "the default AWS profile has no credentials; pick a connection with --profile <name> or AWS_PROFILE; run agentbox-env --list"

// The generated [default] profile is there with one connection as with several
// (#464), so its words must be true for both: it must not count the connections,
// it must say how to pick one, and it hands out nothing.
func TestAWSDefaultProfileGuidanceForAnyNumberOfConnections(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		for _, conns := range [][]config.AWSConnection{twoConns()[:1], twoConns()} {
			f := newFakeCredBroker(t)
			js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
			cfg := string(awsConfigFor(conns, "node "+js))
			_, rest, ok := strings.Cut(cfg, "[default]\ncredential_process = node ")
			if !ok {
				t.Fatalf("%d connections: no [default] profile:\n%s", len(conns), cfg)
			}
			line, _, _ := strings.Cut(rest, "\n")
			out, stderr, code := run.node("", "", strings.Fields(line), f.env()...)
			if code != 1 || out != "" || stderr != "agentbox: "+noDefaultAWS+"\n" {
				t.Fatalf("%d connections: code=%d stdout=%q stderr=%q", len(conns), code, out, stderr)
			}
			if b, _ := f.seen(); len(b) != 0 {
				t.Fatalf("%d connections: [default] made %d broker calls", len(conns), len(b))
			}
		}
	})
}

func TestCredAwsNameBody(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeCredBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		out, stderr, code := run.node("", "", []string{js, "aws", "a"}, f.env()...)
		if code != 0 || stderr != "" || !strings.Contains(out, "AKIA") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
		}
		b, ct := f.seen()
		if len(b) != 1 || b[0] != `{"name":"a"}` || ct[0] != "application/json" {
			t.Fatalf("bodies=%q ctypes=%q", b, ct)
		}
	})
}

func TestCredLegacyNoArgsEmptyBody(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeCredBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		out, stderr, code := run.node("", "", []string{js}, f.env()...)
		if code != 0 || stderr != "" || !strings.Contains(out, "AKIA") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
		}
		b, ct := f.seen()
		if len(b) != 1 || b[0] != "" || ct[0] != "" {
			t.Fatalf("legacy request changed: bodies=%q ctypes=%q", b, ct)
		}
	})
}

func TestCredAwsBadNameLocal(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeCredBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		for _, n := range []string{"A", "-a", "a b", "a/b", strings.Repeat("a", 64), `a"}`} {
			_, stderr, code := run.node("", "", []string{js, "aws", n}, f.env()...)
			if code != 1 || !strings.HasPrefix(stderr, "agentbox: ") {
				t.Errorf("%q: code=%d stderr=%q", n, code, stderr)
			}
		}
		if b, _ := f.seen(); len(b) != 0 {
			t.Fatalf("bad names reached the broker: %q", b)
		}
	})
}

// awsListDir binds two connections and a token entry; the env script and both
// listings are in the returned dir.
func awsListDir(t *testing.T, withTokens bool) string {
	t.Helper()
	bs := config.Bindings{AWSConns: twoConns()}
	if withTokens {
		bs.Tokens = listingTokens()
	}
	dir, err := EnsureBindingDirWith(t.TempDir(), bs, map[string]awsprobe.Result{
		"acme-prod-read": {State: awsprobe.Writes, Actions: []string{"s3:PutObject", "iam:CreateUser"}},
		"acme-stg-read":  {State: awsprobe.NoneFound},
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestEnvListAWSSection(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		dir := awsListDir(t, true)
		js := filepath.Join(dir, "agentbox-env.js")
		out, stderr, code := run.node("", "", []string{js, "--list"},
			"AGENTBOX_ENV_LIST_FILE="+filepath.Join(dir, TokensFile), "AGENTBOX_ENV_AWS_FILE="+filepath.Join(dir, AWSListFile))
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		want := "AWS connections\n" +
			"acme-prod-read [Acme prod] [prod] [write-capable] [role can write]\n" +
			"  account 111111111111 · role agent-read · region eu-west-1\n" +
			"  base role allows: s3:PutObject, iam:CreateUser\n" +
			"  write window: unknown (could not reach the CuliBox broker: AGENTBOX_BROKER or AGENTBOX_BROKER_TOKEN is unset)\n" +
			"  Prod, read only\n" +
			"  use: aws --profile acme-prod-read …   terraform: provider \"aws\" { profile = \"acme-prod-read\" }\n" +
			"\n" +
			"acme-stg-read\n" +
			"  account 222222222222 · role agent-read · region eu-west-1\n" +
			"  base role: no broad writes found (scoped grants not detected)\n" +
			"  write window: none (no write window can be granted on this connection)\n" +
			"  use: aws --profile acme-stg-read …   terraform: provider \"aws\" { profile = \"acme-stg-read\" }\n" +
			"\n"
		if !strings.HasPrefix(out, want) {
			t.Fatalf("listing:\n%s\nwant prefix:\n%s", out, want)
		}
		rest := out[len(want):]
		if !strings.HasPrefix(rest, "grafana-cloud") || !strings.Contains(rest, "atlassian") {
			t.Fatalf("token section missing after the AWS one:\n%s", rest)
		}
		for _, bad := range []string{"sso-acme", "source_profile", "agent-write"} {
			if strings.Contains(out, bad) {
				t.Errorf("listing shows %q", bad)
			}
		}
	})
}

func TestEnvListAWSOnly(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		dir := awsListDir(t, false)
		js := filepath.Join(dir, "agentbox-env.js")
		out, stderr, code := run.node("", "", []string{js, "--list"},
			"AGENTBOX_ENV_LIST_FILE="+filepath.Join(dir, TokensFile), "AGENTBOX_ENV_AWS_FILE="+filepath.Join(dir, AWSListFile))
		if code != 0 || stderr != "" || !strings.HasPrefix(out, "AWS connections\n") || strings.Contains(out, "no tokens") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestEnvListNoTokensLineOnlyWhenNothing(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		empty := filepath.Join(t.TempDir(), "tokens.json")
		if err := os.WriteFile(empty, []byte("[]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		none := filepath.Join(t.TempDir(), "none.json")
		// Nothing bound at all: the line is printed.
		out, _, code := run.node("", "", []string{js, "--list"}, "AGENTBOX_ENV_LIST_FILE="+empty, "AGENTBOX_ENV_AWS_FILE="+none,
			"AGENTBOX_ENV_GITHUB_FILE="+none)
		if code != 0 || out != "no credentials are bound to this session\n" {
			t.Fatalf("nothing bound: code=%d out=%q", code, out)
		}
		// Connections but no tokens (no tokens.json at all, as EnsureBindingDir writes it): no such line, no error.
		dir := awsListDir(t, false)
		out, stderr, code := run.node("", "", []string{filepath.Join(dir, "agentbox-env.js"), "--list"},
			"AGENTBOX_ENV_LIST_FILE="+none, "AGENTBOX_ENV_AWS_FILE="+filepath.Join(dir, AWSListFile))
		if code != 0 || stderr != "" || strings.Contains(out, "no tokens") || !strings.Contains(out, "acme-stg-read") {
			t.Fatalf("aws only: code=%d out=%q stderr=%q", code, out, stderr)
		}
		// Connections and an empty token list: still no line.
		out, _, code = run.node("", "", []string{filepath.Join(dir, "agentbox-env.js"), "--list"},
			"AGENTBOX_ENV_LIST_FILE="+empty, "AGENTBOX_ENV_AWS_FILE="+filepath.Join(dir, AWSListFile))
		if code != 0 || strings.Contains(out, "no tokens") {
			t.Fatalf("empty tokens: code=%d out=%q", code, out)
		}
	})
}

// listAWSRows runs `agentbox-env --list` over a hand-written aws.json.
func listAWSRows(t *testing.T, run helperRun, rows string) string {
	t.Helper()
	dir := awsListDir(t, false)
	aws := filepath.Join(t.TempDir(), "aws.json")
	if err := os.WriteFile(aws, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := run.node("", "", []string{filepath.Join(dir, "agentbox-env.js"), "--list"},
		"AGENTBOX_ENV_LIST_FILE="+filepath.Join(dir, "none.json"), "AGENTBOX_ENV_AWS_FILE="+aws)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	return out
}

func TestEnvListUnverifiedReasons(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		for reason, text := range map[string]string{
			"sso_expired": "SSO expired", "assume_denied": "assume-role denied", "simulate_denied": "role cannot simulate itself",
			"timeout": "timed out", "error": "check failed", "not_checked": "not checked", "probe_disabled": "probe disabled",
			"bogus": "check failed", "__proto__": "check failed", "toString": "check failed",
		} {
			row := `[{"name":"a","account_id":"1","role_arn":"arn:aws:iam::1:role/r","region":"x","base_access":"unverified","base_access_reason":"` + reason + `"}]`
			out := listAWSRows(t, run, row)
			if !strings.Contains(out, "a [base role: unverified]\n") || !strings.Contains(out, "\n  base role: unverified ("+text+")\n") {
				t.Errorf("%s:\n%s", reason, out)
			}
			if strings.Contains(out, "read-only") {
				t.Errorf("%s: output claims read-only:\n%s", reason, out)
			}
		}
	})
}

// An old box's aws.json has no base_* keys; a corrupt one has an unknown state.
// Neither may read as a clean result.
func TestEnvListMissingBaseFieldsIsUnverified(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		for name, extra := range map[string]string{
			"missing": ``, "unknown state": `,"base_access":"none-found","base_access_reason":"timeout"`,
			"empty state": `,"base_access":""`, "non-string": `,"base_access":7`,
		} {
			out := listAWSRows(t, run, `[{"name":"a","account_id":"1","role_arn":"arn:aws:iam::1:role/r","region":"x"`+extra+`}]`)
			if !strings.Contains(out, "a [base role: unverified]\n") || !strings.Contains(out, "\n  base role: unverified (not checked)\n") {
				t.Errorf("%s:\n%s", name, out)
			}
			if strings.Contains(out, "no broad writes") || strings.Contains(out, "read-only") {
				t.Errorf("%s: clean claim:\n%s", name, out)
			}
		}
	})
}

func TestEnvListWritesWithoutActions(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		out := listAWSRows(t, run, `[{"name":"a","account_id":"1","role_arn":"arn:aws:iam::1:role/r","region":"x","base_access":"writes"}]`)
		if !strings.Contains(out, "a [role can write]\n") || !strings.Contains(out, "\n  base role allows writes\n") {
			t.Fatalf("%s", out)
		}
	})
}

// An sso_direct connection has no role to name and no agent-role probe: the
// listing says it is the SSO role directly, with the account from the host
// profile, and that the read-only gate passed at spawn.
func TestEnvListSSODirectConnection(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		cfg := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(cfg, []byte("[profile sso-ro]\nsso_session = s\nsso_account_id = 333333333333\nsso_role_name = ReadOnlyAccess\nregion = eu-west-1\n\n"+
			"[sso-session s]\nsso_region = eu-west-1\nsso_start_url = https://d-0000000000.awsapps.com/start\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AWS_CONFIG_FILE", cfg)
		t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
		bs := config.Bindings{AWSConns: []config.AWSConnection{{Name: "ro", AWSBinding: config.AWSBinding{SourceProfile: "sso-ro",
			Region: "eu-west-1", Mode: config.AWSModeSSODirect}}}}
		dir, err := EnsureBindingDirWith(t.TempDir(), bs, map[string]awsprobe.Result{"ro": {State: awsprobe.NoneFound}})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, AWSListFile))
		if !strings.Contains(string(raw), `"mode":"sso_direct"`) || strings.Contains(string(raw), "sso-ro") {
			t.Fatalf("aws.json = %s", raw)
		}
		js := filepath.Join(dir, "agentbox-env.js")
		out, stderr, code := run.node("", "", []string{js, "--list"},
			"AGENTBOX_ENV_LIST_FILE="+filepath.Join(dir, TokensFile), "AGENTBOX_ENV_AWS_FILE="+filepath.Join(dir, AWSListFile))
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		want := "AWS connections\n" +
			"ro\n" +
			"  account 333333333333 · SSO role directly · region eu-west-1\n" +
			"  read-only: the permission set passed CuliBox's read-only check when this session started\n" +
			"  write window: none (no write window can be granted on this connection)\n" +
			"  use: aws --profile ro …   terraform: provider \"aws\" { profile = \"ro\" }\n"
		if !strings.HasPrefix(out, want) {
			t.Fatalf("listing:\n%s\nwant prefix:\n%s", out, want)
		}
		if strings.Contains(out, "· role ") {
			t.Errorf("listing names a role: %s", out)
		}
	})
}

// listGitHub runs `agentbox-env --list` with only a github.json for b.
func listGitHub(t *testing.T, run helperRun, b *config.GitHubBinding) string {
	t.Helper()
	dir := envScriptDir(t)
	gh := filepath.Join(t.TempDir(), GitHubListFile)
	if err := os.WriteFile(gh, GitHubListing(*b), 0o600); err != nil {
		t.Fatal(err)
	}
	none := filepath.Join(t.TempDir(), "none.json")
	out, stderr, code := run.node("", "", []string{filepath.Join(dir, "agentbox-env.js"), "--list"},
		"AGENTBOX_ENV_LIST_FILE="+none, "AGENTBOX_ENV_AWS_FILE="+none, "AGENTBOX_ENV_GITHUB_FILE="+gh)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	return out
}

// runNode points every agentbox-env listing at a missing file unless a test
// names one: inside a CuliBox box the /opt/agentbox defaults may exist.
func TestRunNodeListingsDefaultToMissing(t *testing.T) {
	out, _, code := runNode(t, "", "", []string{"-e",
		"for (const k of ['AGENTBOX_ENV_LIST_FILE','AGENTBOX_ENV_AWS_FILE','AGENTBOX_ENV_GITHUB_FILE']) console.log(process.env[k] || '')"})
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
		if p == "" || strings.HasPrefix(p, "/opt/agentbox") {
			t.Fatalf("listing env not defaulted: %q", out)
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s exists: %v", p, err)
		}
	}
	// A test's own value wins over the default.
	out, _, _ = runNode(t, "", "", []string{"-e", "console.log(process.env.AGENTBOX_ENV_GITHUB_FILE)"}, "AGENTBOX_ENV_GITHUB_FILE=/x/gh.json")
	if strings.TrimSpace(out) != "/x/gh.json" {
		t.Fatalf("override lost: %q", out)
	}
}

func TestEnvListGitHubSection(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		want := "GitHub\n" +
			"culiops [app]\n" +
			"  repos: agent-box, tech-advisor\n" +
			"  permissions: write issues · read contents, metadata\n" +
			"  use: git and gh as usual\n" +
			"\n" +
			"acme [token]\n" +
			"  repos: widgets, gadgets\n" +
			"  permissions: the token's own (not narrowed by CuliBox)\n" +
			"  use: git and gh as usual\n"
		if out := listGitHub(t, run, ghListBinding()); out != want {
			t.Fatalf("listing:\n%s\nwant:\n%s", out, want)
		}
		// Default permissions: nothing writable.
		out := listGitHub(t, run, ghBinding())
		if !strings.Contains(out, "\n  permissions: read actions, checks, contents, issues, metadata, pull_requests\n") {
			t.Fatalf("listing:\n%s", out)
		}
	})
}

func TestEnvListGitHubFileMissingIsFine(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		// A binding dir written before github.json existed: --list still works.
		dir := awsListDir(t, false)
		out, stderr, code := run.node("", "", []string{filepath.Join(dir, "agentbox-env.js"), "--list"},
			"AGENTBOX_ENV_LIST_FILE="+filepath.Join(dir, "none.json"), "AGENTBOX_ENV_AWS_FILE="+filepath.Join(dir, AWSListFile),
			"AGENTBOX_ENV_GITHUB_FILE="+filepath.Join(dir, "none-gh.json"))
		if code != 0 || stderr != "" || !strings.HasPrefix(out, "AWS connections\n") || strings.Contains(out, "GitHub") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

// --- #360: the same scripts on Host, from the session's own dir ---

func TestAgentboxEnvListUsesAgentboxDir(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		dir := envScriptDir(t)
		js := filepath.Join(dir, "agentbox-env.js")
		out, stderr, code := run.raw([]string{js, "--list"}, "AGENTBOX_DIR="+dir)
		if code != 0 || stderr != "" || !strings.Contains(out, "grafana-cloud") {
			t.Fatalf("AGENTBOX_DIR listing: code=%d out=%q stderr=%q", code, out, stderr)
		}
		// A test override still wins over AGENTBOX_DIR.
		none := filepath.Join(t.TempDir(), "none.json")
		_, stderr, code = run.raw([]string{js, "--list"}, "AGENTBOX_DIR="+dir, "AGENTBOX_ENV_LIST_FILE="+none,
			"AGENTBOX_ENV_AWS_FILE="+none, "AGENTBOX_ENV_GITHUB_FILE="+none)
		if code != 1 || !strings.Contains(stderr, none) {
			t.Fatalf("override lost to AGENTBOX_DIR: code=%d stderr=%q", code, stderr)
		}
	})
}

// Script only: with no AGENTBOX_DIR the listings are the ones a box mounts, and
// only a box runs without that variable.
func TestAgentboxEnvListDefaultDirIsTheBoxs(t *testing.T) {
	needNode(t)
	run := helperRun{t: t}
	dir := envScriptDir(t)
	js := filepath.Join(dir, "agentbox-env.js")
	// Exactly what the /opt/agentbox paths give (in a box they exist).
	o1, e1, c1 := run.raw([]string{js, "--list"})
	o2, e2, c2 := run.raw([]string{js, "--list"}, "AGENTBOX_ENV_LIST_FILE=/opt/agentbox/tokens.json",
		"AGENTBOX_ENV_AWS_FILE=/opt/agentbox/aws.json", "AGENTBOX_ENV_GITHUB_FILE=/opt/agentbox/github.json")
	if o1 != o2 || e1 != e2 || c1 != c2 {
		t.Fatalf("default dir is not /opt/agentbox:\n%q %q %d\n%q %q %d", o1, e1, c1, o2, e2, c2)
	}
	if strings.Contains(o1, "grafana-cloud") {
		t.Fatalf("unset AGENTBOX_DIR still read %s", dir)
	}
}

func TestAgentboxEnvFetchOverHostSocket(t *testing.T) {
	e := boxSetup(t, map[string]SessionView{"h1": hostSession(), "h2": hostSession()})
	root := shortDir(t)
	h := hostHooks(t, root, func(l net.Listener) {
		srv := &http.Server{Handler: e.b.Handler(), BaseContext: BaseContext}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })
	})
	bs := config.Bindings{Tokens: []config.StaticToken{grafanaEntry()}}
	env, dir, err := h.HostFor("h1", bs, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range env {
		if strings.Contains(kv, staticSecret) || strings.HasPrefix(kv, "GRAFANA_") {
			t.Fatalf("session env carries %q", kv)
		}
	}
	// Through the shim, as the agent's shell would run it.
	cmd := bounded(t, append(bareEnv(t, TokenEnv+"="+tokA("h1")), env...),
		filepath.Join(dir, "bin", "agentbox-env"), "grafana-prod", "--", "sh", "-c", `echo "$GRAFANA_SERVICE_ACCOUNT_TOKEN $GRAFANA_URL"`)
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("agentbox-env: %v: %s", err, errb.String())
	}
	if string(out) != staticSecret+" https://grafana.example.com\n" {
		t.Fatalf("child saw %q", out)
	}
	if strings.Contains(errb.String(), staticSecret) {
		t.Fatalf("wrapper leaked the value: %q", errb.String())
	}
	// h1's token on h2's own socket is refused.
	_, dir2, err := h.HostFor("h2", bs, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	cmd = bounded(t, bareEnv(t, TokenEnv+"="+tokA("h1"), "AGENTBOX_BROKER=unix://"+dir2+"/s", "AGENTBOX_DIR="+dir2),
		filepath.Join(dir2, "bin", "agentbox-env"), "grafana-prod", "--", "true")
	if err := cmd.Run(); err == nil {
		t.Fatal("h1's token was honoured on h2's socket")
	}
}

// --- #407: agentbox-env --list shows each AWS connection's live write window ---

// windowAWSRows is an aws.json with two write-capable connections (p, q) and a
// read-only one (r).
const windowAWSRows = `[
{"name":"p","account_id":"1","role_arn":"arn:aws:iam::1:role/agent-read","region":"x","write_capable":true,"base_access":"none_found"},
{"name":"q","account_id":"2","role_arn":"arn:aws:iam::2:role/agent-read","region":"x","write_capable":true,"base_access":"none_found"},
{"name":"r","account_id":"3","role_arn":"arn:aws:iam::3:role/agent-read","region":"x","base_access":"none_found"}]`

// listWindow runs `agentbox-env --list` over rows. f nil = no broker env.
func listWindow(t *testing.T, run helperRun, f *fakeTokenBroker, rows string, env ...string) (out, stderr string, code int) {
	t.Helper()
	dir := awsListDir(t, false)
	aws := filepath.Join(t.TempDir(), "aws.json")
	if err := os.WriteFile(aws, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	env = append([]string{"AGENTBOX_ENV_AWS_FILE=" + aws}, env...)
	if f != nil {
		env = append(brokerEnv(f), env...)
	}
	return run.node("", "", []string{filepath.Join(dir, "agentbox-env.js"), "--list"}, env...)
}

// windowBlock returns the connection's block (header line to the line before the blank one).
func windowBlock(t *testing.T, out, name string) []string {
	t.Helper()
	for _, b := range strings.Split(out, "\n\n") {
		b = strings.TrimPrefix(b, "AWS connections\n")
		if strings.HasPrefix(b, name+" ") || strings.HasPrefix(b, name+"\n") {
			return strings.Split(b, "\n")
		}
	}
	t.Fatalf("no block for %s in:\n%s", name, out)
	return nil
}

// windowLineOf returns the connection's `write window:` line, failing when it is not exactly one,
// and checks it sits after the base-role line and before the description / use line.
func windowLineOf(t *testing.T, out, name string) string {
	t.Helper()
	blk := windowBlock(t, out, name)
	idx := -1
	for i, l := range blk {
		if strings.HasPrefix(l, "  write window:") {
			if idx >= 0 {
				t.Fatalf("%s: two window lines:\n%s", name, out)
			}
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("%s: no window line:\n%s", name, out)
	}
	if !strings.HasPrefix(blk[idx+1], "  use: aws --profile") || !strings.HasPrefix(blk[idx-1], "  base role") && !strings.HasPrefix(blk[idx-1], "  read-only") && !strings.HasPrefix(blk[idx-1], "  base role allows") {
		t.Fatalf("%s: window line misplaced:\n%s", name, strings.Join(blk, "\n"))
	}
	return blk[idx]
}

func TestEnvListWindowOpenMintPhase(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.window = `{"now":"2026-12-04T14:44:00Z","connections":[
	 {"name":"p","window":"open","role":"agent-write","until":"2026-12-04T15:42:00Z","write_mints_until":"2026-12-04T15:26:00Z"},
	 {"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, stderr, code := listWindow(t, run, f, windowAWSRows)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		want := "  write window: open until 15:42 UTC (58 min left); new credentials use the write role agent-write until 15:26 UTC, then the base role"
		if got := windowLineOf(t, out, "p"); got != want {
			t.Errorf("p: %q", got)
		}
		if h := windowBlock(t, out, "p")[0]; !strings.HasSuffix(h, " [write window open]") {
			t.Errorf("p header: %q", h)
		}
		if got := windowLineOf(t, out, "q"); got != "  write window: none" {
			t.Errorf("q: %q", got)
		}
		if h := windowBlock(t, out, "q")[0]; strings.Contains(h, "write window") {
			t.Errorf("q header: %q", h)
		}
		if got := windowLineOf(t, out, "r"); got != "  write window: none (no write window can be granted on this connection)" {
			t.Errorf("r: %q", got)
		}
		if f.windowCalls != 1 || len(f.windowAuths) != 1 || f.windowAuths[0] != "Bearer sess-tok" {
			t.Errorf("calls=%d auths=%q", f.windowCalls, f.windowAuths)
		}
	})
}

func TestEnvListWindowTailBoundary(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		row := `{"name":"p","window":"open","role":"agent-write","until":"2026-12-04T15:42:00Z","write_mints_until":"2026-12-04T15:26:00Z"%s}`
		for _, tc := range []struct{ name, now, extra, want string }{
			{"at the mint boundary", "2026-12-04T15:26:00Z", "",
				"  write window: open until 15:42 UTC (16 min left); new credentials use the write role agent-write until 15:26 UTC, then the base role"},
			{"one second after", "2026-12-04T15:26:01Z", "",
				"  write window: open until 15:42 UTC (16 min left); new credentials use the base role"},
			{"with issued credentials", "2026-12-04T15:26:01Z", `,"write_valid_until":"2026-12-04T15:41:00Z"`,
				"  write window: open until 15:42 UTC (16 min left); new credentials use the base role; write credentials already issued (role agent-write) stay valid until 15:41 UTC"},
		} {
			f := newFakeTokenBroker(t)
			f.window = `{"now":"` + tc.now + `","connections":[` + fmt.Sprintf(row, tc.extra) + `,{"name":"q","window":"none"},{"name":"r","window":"none"}]}`
			out, _, code := listWindow(t, run, f, windowAWSRows)
			if code != 0 {
				t.Fatalf("%s: code=%d", tc.name, code)
			}
			if got := windowLineOf(t, out, "p"); got != tc.want {
				t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
			}
		}
	})
}

func TestEnvListWindowDropped(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.window = `{"now":"2026-12-04T14:44:00Z","connections":[
	 {"name":"p","window":"none","role":"agent-write","write_valid_until":"2026-12-04T14:56:00Z"},
	 {"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, _, _ := listWindow(t, run, f, windowAWSRows)
		want := "  write window: none; write credentials already issued (role agent-write) stay valid until 14:56 UTC (12 min left)"
		if got := windowLineOf(t, out, "p"); got != want {
			t.Errorf("p: %q", got)
		}
		if strings.Contains(windowBlock(t, out, "p")[0], "write window open") {
			t.Errorf("a dropped window is tagged open")
		}
	})
}

// Times print rounded UP to the next minute, so an end never reads earlier than
// it is; a clock time that is exactly on the minute is unchanged.
func TestEnvListWindowTimesRoundUp(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		for _, tc := range []struct{ valid, want string }{
			{"2026-12-04T14:56:00Z", "14:56"},
			{"2026-12-04T14:56:01Z", "14:57"},
			{"2026-12-04T14:56:00.001Z", "14:57"},
			{"2026-12-04T14:56:59.999999999Z", "14:57"},
			{"2026-12-04T14:59:30Z", "15:00"},
		} {
			f := newFakeTokenBroker(t)
			f.window = `{"now":"2026-12-04T14:44:00Z","connections":[
	 {"name":"p","window":"none","role":"agent-write","write_valid_until":"` + tc.valid + `"},
	 {"name":"q","window":"none"},{"name":"r","window":"none"}]}`
			out, _, _ := listWindow(t, run, f, windowAWSRows)
			if got, want := windowLineOf(t, out, "p"), "stay valid until "+tc.want+" UTC"; !strings.Contains(got, want) {
				t.Errorf("%s: %q lacks %q", tc.valid, got, want)
			}
		}
		// Every printed time rounds up: until, write_mints_until, restarted_at and
		// restart_hold_until too.
		f := newFakeTokenBroker(t)
		f.window = `{"now":"2026-12-04T14:44:00Z","connections":[
	 {"name":"p","window":"open","role":"agent-write","until":"2026-12-04T15:42:10Z","write_mints_until":"2026-12-04T15:26:10Z"},
	 {"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, _, _ := listWindow(t, run, f, windowAWSRows)
		if got, want := windowLineOf(t, out, "p"), "  write window: open until 15:43 UTC (59 min left); new credentials use the write role agent-write until 15:27 UTC, then the base role"; got != want {
			t.Errorf("open:\n got %q\nwant %q", got, want)
		}
		f = newFakeTokenBroker(t)
		f.window = `{"now":"2026-12-04T14:44:00Z","restarted_at":"2026-12-04T14:40:20Z","restart_hold_until":"2026-12-04T14:56:20Z","connections":[
	 {"name":"p","window":"none"},{"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, _, _ = listWindow(t, run, f, windowAWSRows)
		if got, want := windowLineOf(t, out, "p"), "  write window: none; CuliBox restarted at 14:41 UTC, so write credentials this session was given before then may stay valid until 14:57 UTC at the latest"; got != want {
			t.Errorf("restart:\n got %q\nwant %q", got, want)
		}
	})
}

// A host suspend can leave a window in force past its wall-clock end: the line
// then says 0 min left, never a negative number.
func TestEnvListWindowMinLeftNeverNegative(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.window = `{"now":"2026-12-04T16:02:00Z","connections":[
	 {"name":"p","window":"open","role":"agent-write","until":"2026-12-04T15:42:00Z","write_mints_until":"2026-12-04T15:26:00Z"},
	 {"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, _, _ := listWindow(t, run, f, windowAWSRows)
		want := "  write window: open until 15:42 UTC (0 min left); new credentials use the base role"
		if got := windowLineOf(t, out, "p"); got != want {
			t.Errorf("got %q\nwant %q", got, want)
		}
	})
}

func TestEnvListWindowRestart(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		const restart = "  write window: none; CuliBox restarted at 14:40 UTC, so write credentials this session was given before then may stay valid until 14:56 UTC at the latest"
		reply := func(now string) string {
			return `{"now":"` + now + `","restarted_at":"2026-12-04T14:40:00Z","restart_hold_until":"2026-12-04T14:56:00Z","connections":[
	 {"name":"p","window":"none"},{"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		}
		f := newFakeTokenBroker(t)
		f.window = reply("2026-12-04T14:44:00Z")
		out, _, _ := listWindow(t, run, f, windowAWSRows)
		for _, n := range []string{"p", "q"} {
			if got := windowLineOf(t, out, n); got != restart {
				t.Errorf("%s: %q", n, got)
			}
		}
		if got := windowLineOf(t, out, "r"); got != "  write window: none (no write window can be granted on this connection)" {
			t.Errorf("r: %q", got)
		}
		// At and after the hold the note is gone.
		for _, now := range []string{"2026-12-04T14:56:00Z", "2026-12-04T15:10:00Z"} {
			f2 := newFakeTokenBroker(t)
			f2.window = reply(now)
			out, _, _ = listWindow(t, run, f2, windowAWSRows)
			if got := windowLineOf(t, out, "p"); got != "  write window: none" {
				t.Errorf("now %s: %q", now, got)
			}
		}
		// A row with leftover credentials says that, not the restart note; only one of the two
		// top-level fields is no restart note.
		f3 := newFakeTokenBroker(t)
		f3.window = `{"now":"2026-12-04T14:44:00Z","restarted_at":"2026-12-04T14:40:00Z","restart_hold_until":"2026-12-04T14:56:00Z","connections":[
	 {"name":"p","window":"none","role":"agent-write","write_valid_until":"2026-12-04T14:50:00Z"},{"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, _, _ = listWindow(t, run, f3, windowAWSRows)
		if got := windowLineOf(t, out, "p"); strings.Contains(got, "restarted") {
			t.Errorf("leftover row has the restart note: %q", got)
		}
		f4 := newFakeTokenBroker(t)
		f4.window = `{"now":"2026-12-04T14:44:00Z","restarted_at":"2026-12-04T14:40:00Z","connections":[
	 {"name":"p","window":"none"},{"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, _, _ = listWindow(t, run, f4, windowAWSRows)
		if got := windowLineOf(t, out, "p"); got != "  write window: none" {
			t.Errorf("half a restart pair: %q", got)
		}
	})
}

func TestEnvListWindowUsesReplyClock(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.window = `{"now":"2031-03-04T14:44:00Z","connections":[
	 {"name":"p","window":"open","role":"agent-write","until":"2031-03-04T15:42:00Z","write_mints_until":"2031-03-04T15:26:00Z"},
	 {"name":"q","window":"none"},{"name":"r","window":"none"}]}`
		out, _, _ := listWindow(t, run, f, windowAWSRows)
		want := "  write window: open until 15:42 UTC (58 min left); new credentials use the write role agent-write until 15:26 UTC, then the base role"
		if got := windowLineOf(t, out, "p"); got != want {
			t.Errorf("p: %q", got)
		}
	})
}

func TestEnvListWindowHungBroker(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.windowHang = true
		start := time.Now()
		out, stderr, code := listWindow(t, run, f, windowAWSRows, "AGENTBOX_ENV_TIMEOUT_MS=300")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("took %s", d)
		}
		want := "  write window: unknown (could not reach the CuliBox broker: timed out after 0.3s)"
		for _, n := range []string{"p", "q"} {
			if got := windowLineOf(t, out, n); got != want {
				t.Errorf("%s: %q", n, got)
			}
		}
		if got := windowLineOf(t, out, "r"); got != "  write window: none (no write window can be granted on this connection)" {
			t.Errorf("r: %q", got)
		}
		if !strings.Contains(out, "use: aws --profile r") {
			t.Errorf("sections missing:\n%s", out)
		}
	})
}

func TestEnvListWindowUnreachableAndErrors(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		unknown := func(why string) string { return "  write window: unknown (" + why + ")" }
		// No broker env.
		out, stderr, code := listWindow(t, run, nil, windowAWSRows)
		if code != 0 || stderr != "" {
			t.Fatalf("no env: code=%d stderr=%q", code, stderr)
		}
		want := unknown("could not reach the CuliBox broker: AGENTBOX_BROKER or AGENTBOX_BROKER_TOKEN is unset")
		for _, n := range []string{"p", "q"} {
			if got := windowLineOf(t, out, n); got != want {
				t.Errorf("no env %s: %q", n, got)
			}
		}
		// A broker address that is not a socket or http URL, and one nothing listens on.
		for _, ep := range []string{"ftp://x", "unix:///nonexistent-abx/b.sock"} {
			out, _, code = listWindow(t, run, nil, windowAWSRows, "AGENTBOX_BROKER="+ep, "AGENTBOX_BROKER_TOKEN=t")
			got := windowLineOf(t, out, "p")
			if code != 0 || !strings.HasPrefix(got, "  write window: unknown (could not reach the CuliBox broker: ") {
				t.Errorf("%s: code=%d %q", ep, code, got)
			}
		}
		for name, tc := range map[string]struct {
			status int
			body   string
			why    string
		}{
			"http 403":       {403, `{"error":"x\u001b[31m"}`, "x[31m"},
			"http 403 plain": {403, `nope`, "broker returned HTTP 403"},
			"http 500 empty": {500, `{"error":""}`, "broker returned HTTP 500"},
			"garbage":        {200, `<html>`, "broker reply had no window state"},
			"no connections": {200, `{"now":"2026-12-04T14:44:00Z"}`, "broker reply had no window state"},
			"no now":         {200, `{"connections":[]}`, "broker reply had no window state"},
			"bad now":        {200, `{"now":"yesterday","connections":[]}`, "broker reply had no window state"},
			"now not string": {200, `{"now":5,"connections":[]}`, "broker reply had no window state"},
			"empty rows":     {200, `{"now":"2026-12-04T14:44:00Z","connections":[]}`, "broker reply had no window state"},
		} {
			f := newFakeTokenBroker(t)
			f.window, f.windowStatus = tc.body, tc.status
			out, stderr, code := listWindow(t, run, f, windowAWSRows)
			if code != 0 || stderr != "" {
				t.Errorf("%s: code=%d stderr=%q", name, code, stderr)
			}
			if got := windowLineOf(t, out, "p"); got != unknown(tc.why) {
				t.Errorf("%s: %q", name, got)
			}
			if strings.Contains(out, "write window: none\n") {
				t.Errorf("%s: a failed request printed none:\n%s", name, out)
			}
		}
	})
}

func TestEnvListWindowBadRows(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		const bad = "  write window: unknown (broker reply had no window state)"
		const pOK, qOK = `{"name":"p","window":"none"}`, `{"name":"q","window":"none"}`
		for name, tc := range map[string]struct {
			rows       string
			badP, badQ bool
		}{
			"unknown window value": {`{"name":"p","window":"half-open"},` + qOK, true, false},
			"missing p row":        {qOK, true, false},
			"missing q row":        {pOK, false, true},
			"bad until":            {`{"name":"p","window":"open","role":"agent-write","until":"soon","write_mints_until":"2026-12-04T15:26:00Z"},` + qOK, true, false},
			"open without until":   {`{"name":"p","window":"open","role":"agent-write","write_mints_until":"2026-12-04T15:26:00Z"},` + qOK, true, false},
			"bad valid until":      {pOK + `,{"name":"q","window":"none","role":"agent-write","write_valid_until":"x"}`, false, true},
		} {
			f := newFakeTokenBroker(t)
			f.window = `{"now":"2026-12-04T14:44:00Z","connections":[` + tc.rows + `]}`
			out, _, code := listWindow(t, run, f, windowAWSRows)
			if code != 0 {
				t.Errorf("%s: code=%d", name, code)
			}
			for n, wantBad := range map[string]bool{"p": tc.badP, "q": tc.badQ} {
				got := windowLineOf(t, out, n)
				if wantBad && got != bad {
					t.Errorf("%s: %s: %q", name, n, got)
				}
				if !wantBad && got != "  write window: none" {
					t.Errorf("%s: %s: %q", name, n, got)
				}
				if strings.Contains(windowBlock(t, out, n)[0], "write window open") {
					t.Errorf("%s: %s tagged open", name, n)
				}
			}
		}
	})
}

func TestEnvListWindowNoRequestWithoutWriteRole(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.window = `{"now":"2026-12-04T14:44:00Z","connections":[]}`
		rows := `[{"name":"r","account_id":"3","role_arn":"arn:aws:iam::3:role/agent-read","region":"x","base_access":"none_found"}]`
		out, stderr, code := listWindow(t, run, f, rows)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if f.windowCalls != 0 {
			t.Errorf("windowCalls = %d", f.windowCalls)
		}
		if got := windowLineOf(t, out, "r"); got != "  write window: none (no write window can be granted on this connection)" {
			t.Errorf("r: %q", got)
		}
	})
}

func TestEnvListWindowRoleCleaned(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		long := strings.Repeat("a", 300)
		f.window = `{"now":"2026-12-04T14:44:00Z","connections":[
	 {"name":"p","window":"open","role":"agent\u0007write` + long + `","until":"2026-12-04T15:42:00Z","write_mints_until":"2026-12-04T15:26:00Z"},
	 {"name":"q","window":"none","role":"x\u001by","write_valid_until":"2026-12-04T14:56:00Z"},{"name":"r","window":"none"}]}`
		out, _, _ := listWindow(t, run, f, windowAWSRows)
		if strings.ContainsAny(out, "\x07\x1b") {
			t.Errorf("control characters in the listing: %q", out)
		}
		role := ("agentwrite" + long)[:200]
		want := "  write window: open until 15:42 UTC (58 min left); new credentials use the write role " + role + " until 15:26 UTC, then the base role"
		if got := windowLineOf(t, out, "p"); got != want {
			t.Errorf("p: %q", got)
		}
		if got := windowLineOf(t, out, "q"); !strings.Contains(got, "(role xy)") {
			t.Errorf("q: %q", got)
		}
	})
}

// A reply cut after the headers must not leave --list silent: every section is
// printed, the write-capable rows say unknown, and the exit is 0.
func TestEnvListWindowReplyCutMidBody(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.cut = true
		out, stderr, code := listWindow(t, run, f, windowAWSRows, "AGENTBOX_ENV_TIMEOUT_MS=5000")
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q out=%q", code, stderr, out)
		}
		for _, n := range []string{"p", "q"} {
			got := windowLineOf(t, out, n)
			if !strings.HasPrefix(got, "  write window: unknown (could not reach the CuliBox broker: ") || !strings.HasSuffix(got, ")") {
				t.Errorf("%s: %q", n, got)
			}
		}
		if got := windowLineOf(t, out, "r"); got != "  write window: none (no write window can be granted on this connection)" {
			t.Errorf("r: %q", got)
		}
	})
}

// The same cut on a token fetch fails with a message and a non-zero exit.
func TestAgentboxEnvTokenReplyCutMidBody(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.cut = true
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		out, stderr, code := run.node("", "", []string{js, "T", "--", "true"}, append(brokerEnv(f), "AGENTBOX_ENV_TIMEOUT_MS=5000")...)
		if code == 0 || out != "" || !strings.HasPrefix(stderr, "agentbox-env: T: CuliBox broker unreachable (") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

// ---- what both implementations must agree on, word for word ----

// newRawBroker answers every request with h, over a unix socket.
func newRawBroker(t *testing.T, h http.HandlerFunc) []string {
	t.Helper()
	dir, err := os.MkdirTemp("", "abx") // short, see newFakeTokenBroker
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "b.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return []string{"AGENTBOX_BROKER=unix://" + l.Addr().String(), "AGENTBOX_BROKER_TOKEN=sess-tok"}
}

// helperCall is one way a helper asks the broker for something: how its failure
// starts, and the exit code it then ends with.
type helperCall struct {
	name, stdin, prefix string
	args                []string
	code                int
}

func helperCalls(t *testing.T) []helperCall {
	t.Helper()
	cred, gh := filepath.Join(ghScriptDir(t), "agentbox-cred.js"), filepath.Join(ghScriptDir(t), "agentbox-gh.js")
	env := filepath.Join(envScriptDir(t), "agentbox-env.js")
	return []helperCall{
		{"aws", "", "agentbox: ", []string{cred, "aws", "a"}, 1},
		{"git", hostGitIn, "agentbox: ", []string{cred, "github-git", "get"}, 0},
		{"gh", "", "agentbox: ", []string{gh, "-R", "a/b"}, 1},
		{"env", "", "agentbox-env: T: ", []string{env, "T", "--", "true"}, 1},
	}
}

func TestHelperBrokerAddressErrors(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		dir, err := os.MkdirTemp("", "abx")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		dead := filepath.Join(dir, "dead.sock")
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: dead, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		l.SetUnlinkOnClose(false) // the file stays, nothing listens
		l.Close()
		tl, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := tl.Addr().String()
		tl.Close()
		none := filepath.Join(dir, "none.sock")
		real := fakeGh(t, "0")
		for _, tc := range []struct{ ep, want string }{
			{"unix://" + none, "CuliBox broker unreachable (connect ENOENT " + none + ")"},
			{"unix://" + dead, "CuliBox broker unreachable (connect ECONNREFUSED " + dead + ")"},
			{"http://" + addr, "CuliBox broker unreachable (connect ECONNREFUSED " + addr + ")"},
			{"HTTP://" + addr + "/x?q", "CuliBox broker unreachable (connect ECONNREFUSED " + addr + ")"},
			{"foo<&", `bad AGENTBOX_BROKER "foo<&"`},
			{"http://", `bad AGENTBOX_BROKER "http://"`},
			{"http://x:99999", `bad AGENTBOX_BROKER "http://x:99999"`},
			{"https://x", "AGENTBOX_BROKER must be unix:// or http://"},
			{"localhost:80", "AGENTBOX_BROKER must be unix:// or http://"},
			{"unix:/x", "AGENTBOX_BROKER must be unix:// or http://"},
		} {
			for _, c := range helperCalls(t) {
				out, stderr, code := run.node(t.TempDir(), c.stdin, c.args, "AGENTBOX_BROKER="+tc.ep, "AGENTBOX_BROKER_TOKEN=tok-secret-xyz", "AGENTBOX_GH_REAL="+real)
				if code != c.code || out != "" || stderr != c.prefix+tc.want+"\n" {
					t.Errorf("%s over %s: code=%d out=%q stderr=%q", c.name, tc.ep, code, out, stderr)
				}
			}
		}
	})
}

// What a refusal or a reply of the wrong shape says. A redirect is not followed:
// the session token stays with the broker it was given for.
func TestHelperBrokerReplies(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		var mu sync.Mutex
		var status int
		var body string
		var paths []string
		env := newRawBroker(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			paths = append(paths, r.URL.Path)
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		})
		env = append(env, "AGENTBOX_GH_REAL="+fakeGh(t, "0"))
		huge := strings.Repeat("x", 65537)
		for _, tc := range []struct {
			status int
			body   string
			want   string
		}{
			{403, `{"error":"not <yours> & no"}`, "not <yours> & no"},
			{403, `{"error":""}`, `{"error":""}`},
			{403, `{"Error":"other key"}`, `{"Error":"other key"}`},
			{403, `{"error":{"a":1}}`, "[object Object]"},
			{403, `{"error":12.50}`, "12.5"},
			{403, "null", "null"},
			{500, " plain text \n", "plain text"},
			{500, "", "broker returned HTTP 500"},
			{302, "", "broker returned HTTP 302"},
			{403, huge, "broker reply too large"},
			{200, huge, "broker reply too large"},
			{200, `{}`, "broker reply had no token"},
			{200, `null`, "broker reply had no token"},
			{200, `{"Token":"x","Value":"x","env":["A"]}`, "broker reply had no token"},
			{200, `not json`, "broker reply had no token"},
			{200, `{"token":"","value":"","env":["A"]}`, "broker reply had no token"},
			{200, `{"value":"x","env":[]}`, "broker reply had no token"},
			{200, `{"value":"x","env":"A"}`, "broker reply had no token"},
			{200, `{"value":7,"env":["A"]}`, "broker reply had no token"},
		} {
			for _, c := range helperCalls(t) {
				if c.name == "aws" && tc.status == 200 && len(tc.body) <= 65536 {
					continue // passed on as it is
				}
				mu.Lock()
				status, body, paths = tc.status, tc.body, nil
				mu.Unlock()
				out, stderr, code := run.node(t.TempDir(), c.stdin, c.args, env...)
				if code != c.code || out != "" || stderr != c.prefix+tc.want+"\n" {
					t.Errorf("%s, HTTP %d %.40q: code=%d out=%q stderr=%.200q", c.name, tc.status, tc.body, code, out, stderr)
				}
				if len(paths) != 1 {
					t.Errorf("%s, HTTP %d: requests %q, want one", c.name, tc.status, paths)
				}
			}
		}
	})
}

// The session token goes straight to the broker, whatever proxy the shell is set
// up with. The broker is named by 0.0.0.0, which is this machine: a loopback
// address is never proxied, and would prove nothing.
func TestHelperUsesNoProxy(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		var mu sync.Mutex
		var asked []string
		var proxied int
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, r.RequestURI+" "+r.Header.Get("Authorization")) // a proxy is asked for a whole URL
			_, _ = io.WriteString(w, `{"token":"t","value":"v","env":["V"],"now":"2026-12-04T14:44:00Z","connections":[]}`)
		}))
		t.Cleanup(broker.Close)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			proxied++
		}))
		t.Cleanup(proxy.Close)
		_, port, err := net.SplitHostPort(broker.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		aws := filepath.Join(t.TempDir(), "aws.json")
		if err := os.WriteFile(aws, []byte(`[{"name":"p","write_capable":true}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		env := []string{"AGENTBOX_BROKER=http://0.0.0.0:" + port, "AGENTBOX_BROKER_TOKEN=sess-tok", "AGENTBOX_GH_REAL=" + fakeGh(t, "0"),
			"AGENTBOX_ENV_AWS_FILE=" + aws, "NO_PROXY=", "no_proxy="}
		for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
			env = append(env, k+"="+proxy.URL)
		}
		paths := map[string]string{"aws": "/v1/credentials", "git": "/v1/github/token", "gh": "/v1/github/token", "env": "/v1/static/token", "list": "/v1/aws/window"}
		calls := append(helperCalls(t), helperCall{name: "list", args: []string{filepath.Join(envScriptDir(t), "agentbox-env.js"), "--list"}})
		for _, c := range calls {
			mu.Lock()
			asked, proxied = nil, 0
			mu.Unlock()
			_, stderr, code := run.node(t.TempDir(), c.stdin, c.args, env...)
			mu.Lock()
			if want := []string{paths[c.name] + " Bearer sess-tok"}; code != 0 || proxied != 0 || !slices.Equal(asked, want) {
				t.Errorf("%s: code=%d stderr=%q, %d requests to the proxy, the broker was asked %q, want %q", c.name, code, stderr, proxied, asked, want)
			}
			mu.Unlock()
		}
	})
}

// The cap on a reply counts characters, as a script's string does.
func TestCredReplyAtTheCap(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		body := strings.Repeat("\u00e9", 65536)
		env := newRawBroker(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) })
		out, stderr, code := run.node("", "", []string{filepath.Join(ghScriptDir(t), "agentbox-cred.js")}, env...)
		if code != 0 || stderr != "" || out != body {
			t.Fatalf("code=%d stderr=%q, %d bytes of %d", code, stderr, len(out), len(body))
		}
	})
}

// The timeout is for silence, not for the whole reply.
func TestAgentboxEnvTimeoutIsForSilence(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		env := newRawBroker(t, func(w http.ResponseWriter, r *http.Request) {
			for _, s := range []string{`{"value":`, `"v",`, `"env":`, `["A"]`, `}`} {
				_, _ = io.WriteString(w, s)
				w.(http.Flusher).Flush()
				time.Sleep(300 * time.Millisecond)
			}
		})
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		out, stderr, code := run.node("", "", []string{js, "T", "--", "sh", "-c", `echo "$A"`}, append(env, "AGENTBOX_ENV_TIMEOUT_MS=1200")...)
		if code != 0 || out != "v\n" || stderr != "" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestAgentboxEnvTimeoutWords(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.hang = true
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		_, stderr, code := run.node("", "", []string{js, "T", "--", "true"}, append(brokerEnv(f), "AGENTBOX_ENV_TIMEOUT_MS=250")...)
		if code != 1 || stderr != "agentbox-env: T: CuliBox broker unreachable (timed out after 0.25s)\n" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

// The value arrives byte for byte, stdin is the child's, and the env of the
// wrapper is passed on with the token's names replaced.
func TestAgentboxEnvChildGetsValueAndStdin(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		const value = "a \"b\" $HOME 'c' \\ \u00e9\n"
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"T": {Value: value, Env: []string{"V", "W"}, ConfigEnv: map[string]string{"OLD": "new"}}}
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		out, stderr, code := run.node("", "from stdin\n", []string{js, "T", "--", "sh", "-c", `printf %s "$V$W$OLD$KEPT"; cat; echo "[$1]"`, "sh", "--"},
			append(brokerEnv(f), "OLD=old", "KEPT=kept")...)
		if code != 0 || stderr != "" || out != value+value+"newkeptfrom stdin\n[--]\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

// The command is found as execvp finds it: on the child's own PATH, and a script
// with no #! line runs in sh. That last part is not asked of the node script on
// macOS: node starts a program there with posix_spawn, which does not turn to sh.
// Only boxes run the script, and a box is Linux.
func TestAgentboxEnvFindsTheCommand(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		// stale comes before bin on the PATH, and the kernel starts nothing in it: like
		// a virtualenv whose python is gone.
		stale, bin, cwd := t.TempDir(), t.TempDir(), t.TempDir()
		noexec := filepath.Join(bin, "abx-plain")
		for _, w := range []struct {
			path, text string
			mode       os.FileMode
		}{
			{filepath.Join(bin, "abx-tool"), "#!/bin/sh\necho ran $1\n", 0o755},
			{filepath.Join(bin, "abx-bare"), "echo ran $1\n", 0o755}, // no #! line
			{noexec, "echo ran $1\n", 0o644},
			{filepath.Join(cwd, "local"), "#!/bin/sh\necho ran $1\n", 0o755},
			{filepath.Join(stale, "abx-gone"), "#!/nonexistent/sh\n", 0o755}, // ENOENT
			{filepath.Join(bin, "abx-gone"), "#!/bin/sh\necho ran $1\n", 0o755},
			{filepath.Join(stale, "abx-notdir"), "#!/dev/null/sh\n", 0o755}, // ENOTDIR
			{filepath.Join(bin, "abx-notdir"), "#!/bin/sh\necho ran $1\n", 0o755},
			{filepath.Join(stale, "abx-denied"), "#!" + noexec + "\n", 0o755}, // EACCES
			{filepath.Join(bin, "abx-denied"), "#!/bin/sh\necho ran $1\n", 0o755},
			{filepath.Join(stale, "abx-only"), "#!/nonexistent/sh\n", 0o755},
			{filepath.Join(stale, "abx-both"), "#!/nonexistent/sh\n", 0o755},
			{filepath.Join(bin, "abx-both"), "#!/nonexistent/sh\n", 0o644},
		} {
			if err := os.WriteFile(w.path, []byte(w.text), w.mode); err != nil {
				t.Fatal(err)
			}
		}
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"T": {Value: "v", Env: []string{"V"}, ConfigEnv: map[string]string{"PATH": "/nonexistent:" + stale + ":" + bin + ":" + os.Getenv("PATH")}}}
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		for _, tc := range []struct {
			cmd, out, stderr string
			code             int
		}{
			{"abx-tool", "ran x\n", "", 0},
			{"./local", "ran x\n", "", 0},
			{"local", "", "agentbox-env: cannot run local (spawn local ENOENT)\n", 127},
			{"abx-plain", "", "agentbox-env: cannot run abx-plain (spawn abx-plain EACCES)\n", 127},
			{bin + "/abx-plain", "", "agentbox-env: cannot run " + bin + "/abx-plain (spawn " + bin + "/abx-plain EACCES)\n", 127},
			{bin, "", "agentbox-env: cannot run " + bin + " (spawn " + bin + " EACCES)\n", 127},
			{"/nonexistent/x", "", "agentbox-env: cannot run /nonexistent/x (spawn /nonexistent/x ENOENT)\n", 127},
			{"abx-gone", "ran x\n", "", 0},
			{"abx-notdir", "ran x\n", "", 0},
			{"abx-denied", "ran x\n", "", 0},
			{"abx-only", "", "agentbox-env: cannot run abx-only (spawn abx-only ENOENT)\n", 127},
			{"abx-both", "", "agentbox-env: cannot run abx-both (spawn abx-both EACCES)\n", 127},
			{stale + "/abx-gone", "", "agentbox-env: cannot run " + stale + "/abx-gone (spawn " + stale + "/abx-gone ENOENT)\n", 127},
			{"abx-bare", "ran x\n", "", 0},
		} {
			if tc.cmd == "abx-bare" && !run.program && runtime.GOOS == "darwin" {
				continue
			}
			out, stderr, code := run.node(cwd, "", []string{js, "T", "--", tc.cmd, "x"}, brokerEnv(f)...)
			if code != tc.code || out != tc.out || stderr != tc.stderr {
				t.Errorf("%s: code=%d out=%q stderr=%q", tc.cmd, code, out, stderr)
			}
		}
	})
}

func TestGhWrapperCannotRunGh(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		dir := t.TempDir() // a folder passes the executable check, and cannot be run
		_, stderr, code := run.node("", "", []string{js, "-R", "a/b"}, append(brokerEnv(f), "AGENTBOX_GH_REAL="+dir)...)
		if code != 127 || stderr != "agentbox: cannot run gh (spawn "+dir+" EACCES)\n" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
}

// Every form a repository can be written in, the odd ones too. "" = the first
// owner is asked for, "other" = gh runs with no token, "bad" = refused.
func TestGhWrapperRepoForms(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-gh.js")
		real := fakeGh(t, "0")
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"-R", "GitHub.com/a/b"}, "a/b"},
			{[]string{"-R", "/a/b"}, "a/b"},
			{[]string{"-R", "a/b.git"}, "a/b.git"},
			{[]string{"-R", "a/b/c/d"}, "bad"},
			{[]string{"-R", "a"}, "bad"},
			{[]string{"-R", "a/"}, "bad"},
			{[]string{"-R", "HTTPS://GitHub.com/a/b.GIT"}, "a/b"},
			{[]string{"-R", "https://user:pw@github.com:443/a/b"}, "a/b"},
			{[]string{"-R", "ssh://git@github.com:22/a/b.git/"}, "a/b"},
			{[]string{"-R", "git://github.com/a/b//"}, "bad"},
			{[]string{"-R", "https://github.com"}, "bad"},
			{[]string{"-R", "https://github.com/a/b/tree/main"}, "bad"},
			{[]string{"-R", "https://github.com/a/b\r"}, "bad"},
			{[]string{"-R", "ftp://github.com/a/b"}, "other"},
			{[]string{"-R", "github.com:a/b"}, "a/b"},
			{[]string{"-R", "git@ghe.example.org:a/b"}, "other"},
			{[]string{"-R", "http\u017f://github.com/a/b"}, "other"},
			{[]string{"-R", "g\u0130thub.com/a/b"}, "other"},
			{[]string{"-R"}, ""},
			{[]string{"-R", ""}, ""},
			{[]string{"--repo="}, ""},
			{[]string{"--", "-R", "a/b"}, ""},
			{[]string{"--repository=a/b"}, ""},
			{[]string{"-R", "a/b", "-R", "c/d"}, "a/b"},
			{[]string{"-R", "a/b", "-R", "c"}, "bad"},
			{[]string{"-R", "a/b", "--hostname", "ghe.example.org"}, "other"},
			{[]string{"--hostname"}, ""},
			{[]string{"--hostname", "GITHUB.com"}, ""},
			{[]string{"-t", "-Rx", "-R", "a/b"}, "bad"},
		} {
			before := len(f.calls())
			out, stderr, code := run.node(t.TempDir(), "", append([]string{js}, tc.args...),
				append(brokerEnv(f), "AGENTBOX_GH_REAL="+real, "AGENTBOX_GH_OWNERS= , first ,second")...)
			got := "other"
			if code == 1 && strings.HasPrefix(stderr, "agentbox: cannot read the repository in \"") {
				got = "bad"
			} else if code != 0 || stderr != "" || !strings.Contains(out, "ARGV="+strings.Join(tc.args, " ")+"\n") {
				got = fmt.Sprintf("code=%d out=%q stderr=%q", code, out, stderr)
			} else if c := f.calls(); len(c) > before {
				if got = c[before]["owner"] + "/" + c[before]["repo"]; got == "first/" {
					got = ""
				}
			}
			if got != tc.want {
				t.Errorf("%q: %s, want %q", tc.args, got, tc.want)
			}
		}
	})
}

// How git's request is read: git may keep its end open, may send no blank line,
// and anything over 64 KiB is not a request.
func TestGitHelperReadsTheRequest(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		const ok = "username=x-access-token\npassword=ghs_tok_a\n"
		for _, tc := range []struct{ name, in, want string }{
			{"no blank line", "protocol=https\nhost=github.com\npath=a/b", ok},
			{"the last of two", "path=z/z\nprotocol=https\nhost=github.com\npath=a/b\n\n", ok},
			{"more after the blank line", "protocol=https\nhost=github.com\npath=a/b\n\npath=z/z\n\n", ok},
			{"a longer path", "protocol=https\nhost=github.com\npath=/a//b/c.git\n\n", ok},
			{"junk lines", "=x\nnothing\nprotocol=https\nhost=github.com\npath=a/b\n\n", ok},
			{"a blank line first", "\nprotocol=https\nhost=github.com\npath=a/b\n\n", ""},
			{"CR LF", "protocol=https\r\nhost=github.com\r\npath=a/b\r\n\r\n", ""},
			{"owner only", "protocol=https\nhost=github.com\npath=a.git/\n\n", ""},
			{"too long", "protocol=https\nhost=github.com\npath=a/b\nx=" + strings.Repeat("x", 70000) + "\n\n", ""},
			{"nothing", "", ""},
		} {
			out, stderr, code := run.node("", tc.in, []string{js, "github-git", "get"}, brokerEnv(f)...)
			if code != 0 || stderr != "" || out != tc.want {
				t.Errorf("%s: code=%d out=%q stderr=%q", tc.name, code, out, stderr)
			}
		}
		cmd := run.command([]string{js, "github-git", "get"}, bareEnv(t, brokerEnv(f)...)...)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		cmd.Stdout = &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(in, "protocol=https\nhost=github.com\npath=a/b\n\n")
		if err := cmd.Wait(); err != nil || out.String() != ok { // in is still open
			t.Fatalf("open stdin: %v out=%q", err, out.String())
		}
		in.Close()
	})
}

// The hint is per session folder; one that cannot be written to still gets it,
// each time.
func TestGitHelperHintWithoutMarker(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.perms = map[string]string{"metadata": "read"}
		js := filepath.Join(ghScriptDir(t), "agentbox-cred.js")
		env := append(brokerEnv(f), "AGENTBOX_DIR="+filepath.Join(t.TempDir(), "gone"))
		for i := 0; i < 2; i++ {
			_, stderr, code := run.node("", hostGitIn, []string{js, "github-git", "get"}, env...)
			if want := strings.Replace(hostHint, "contents: read", "contents: none", 1); code != 0 || stderr != want {
				t.Fatalf("run %d: code=%d stderr=%q", i, code, stderr)
			}
		}
	})
}

func TestEnvListUnreadableList(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		js := filepath.Join(envScriptDir(t), "agentbox-env.js")
		dir := t.TempDir()
		none := filepath.Join(dir, "a<b.json")
		_, stderr, code := run.node("", "", []string{js, "--list"}, "AGENTBOX_ENV_LIST_FILE="+none)
		if code != 1 || stderr != `agentbox-env: cannot read the token list (ENOENT: no such file or directory, open "`+none+`")`+"\n" {
			t.Errorf("missing: code=%d stderr=%q", code, stderr)
		}
		for body, want := range map[string]string{"{}": "(not a list)\n", "null": "(not a list)\n", "[": "(", "[] x": "("} {
			p := filepath.Join(dir, "l.json")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			for v, what := range map[string]string{"AGENTBOX_ENV_LIST_FILE": "token list", "AGENTBOX_ENV_AWS_FILE": "AWS connection list", "AGENTBOX_ENV_GITHUB_FILE": "GitHub list"} {
				out, stderr, code := run.node("", "", []string{js, "--list"}, v+"="+p)
				if code != 1 || out != "" || !strings.HasPrefix(stderr, "agentbox-env: cannot read the "+what+" "+want) {
					t.Errorf("%s = %s: code=%d out=%q stderr=%q", v, body, code, out, stderr)
				}
			}
		}
		// A folder is there, so it is not "missing".
		_, stderr, code = run.node("", "", []string{js, "--list"}, "AGENTBOX_ENV_AWS_FILE="+dir)
		if code != 1 || !strings.HasPrefix(stderr, "agentbox-env: cannot read the AWS connection list (") {
			t.Errorf("folder: code=%d stderr=%q", code, stderr)
		}
	})
}

// Listings nobody wrote on purpose (an older CuliBox, a hand edit): the two must
// print the same, so the script's output is the expectation.
func TestEnvListOddRowsAgree(t *testing.T) {
	needNode(t)
	js := filepath.Join(envScriptDir(t), "agentbox-env.js")
	f := newFakeTokenBroker(t)
	list := func(aws, gh, tokens, window string) {
		t.Helper()
		f.windowMu.Lock()
		f.window = window
		f.windowMu.Unlock()
		env := brokerEnv(f)
		for v, body := range map[string]string{"AGENTBOX_ENV_AWS_FILE": aws, "AGENTBOX_ENV_GITHUB_FILE": gh, "AGENTBOX_ENV_LIST_FILE": tokens} {
			p := filepath.Join(t.TempDir(), "l.json")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			env = append(env, v+"="+p)
		}
		o1, e1, c1 := helperRun{t: t}.node("", "", []string{js, "--list"}, env...)
		o2, e2, c2 := helperRun{t: t, program: true}.node("", "", []string{js, "--list"}, env...)
		if o1 != o2 || e1 != e2 || c1 != c2 {
			t.Errorf("%s\nscript:  %d %q\n%s\nprogram: %d %q\n%s", window, c1, e1, o1, c2, e2, o2)
		}
	}
	list(`[{}, 5, "s", {"name":null}, {"name":7,"label":0,"prod":1,"write_capable":"yes","role_arn":"","account_id":111111111111,"region":null},
{"name":"d","mode":"sso_direct","base_access":"writes","base_write_actions":[1,"s3:PutObject",null],"description":"x"},
{"name":"e","mode":"sso_direct","role_arn":"no-slash","base_access":"unverified","base_access_reason":["timeout"]},
{"name":"f","role_arn":"a/b/","base_access":"writes","base_write_actions":"s3:*","label":["l",null,2],"region":1.50}]`, "[]", "[]", "")
	list("[]", `[{}, 5, {"owner":"o","via":"app","repos":["r",1,null],"permissions":{"z":"write","a":"write","m":"read","b":"admin"}},
{"owner":"p","via":"token","repos":"r","permissions":null},{"owner":"q","permissions":{}},{"owner":"r","permissions":{"b":"write"}}]`, "[]", "")
	list("[]", "[]", `[{}, 5, {"name":"n","label":"L","prod":true,"provider":"p","description":"d","env":["A",null,2],"config_env":{"A":1,"B":null,"C":true,"D":1e21,"E":1e-7},
"egress":[{"host":"h","port":0},{"host":"h","port":"8080","private":1},{}],"mcp_server":"m"},{"name":"e","env":[],"config_env":{},"egress":[]}]`, "")

	for _, w := range []string{
		`null`, `[]`, `5`,
		`{"now":"2026-12-04T14:44:00Z","connections":[null,5,{"name":"p","window":"none"},{"name":"p","window":"open"}]}`,
		`{"now":"2026-12-04T14:44:00+07:00","connections":[{"name":"p","window":"open","role":"r","until":"2026-12-04T23:59:30+07:00","write_mints_until":"2026-12-04T14:43:59.999+07:00"}]}`,
		`{"now":"2026-12-04T14:44:00z","connections":[]}`,
		`{"now":"2026-12-04 14:44:00Z","connections":[]}`,
		`{"now":"2026-12-04T14:44:00,5Z","connections":[]}`,
		`{"now":"2026-13-04T14:44:00Z","connections":[]}`,
		`{"now":"2026-12-04T14:44:00Z","connections":[{"name":"p","window":"none","until":null}]}`,
		`{"now":"2026-12-04T14:44:00Z","connections":[{"name":"p","window":"none","role":null}]}`,
		`{"now":"2026-12-04T14:44:00Z","connections":[{"name":"p","window":"none","role":""}]}`,
		`{"now":"2026-12-04T14:44:00Z","connections":[{"name":"p","window":"none","role":"\u0007","write_valid_until":"2026-12-04T14:45:00Z"}]}`,
		`{"now":"2026-12-04T14:44:00Z","connections":[{"name":"p","window":"none","role":"r","write_valid_until":"2026-12-04T14:44:00.001Z"}]}`,
		`{"now":"2026-12-04T14:44:00Z","connections":[{"name":"p","window":"none","role":"r","write_valid_until":"2026-12-04T14:44:00.0009Z"}]}`,
		`{"now":"2026-12-04T14:44:00Z","connections":[{"name":"p","window":"open","role":"` + strings.Repeat("\U0001f600", 101) + `","until":"2026-12-04T15:00:00Z","write_mints_until":"2026-12-04T15:00:00Z"}]}`,
		`{"now":"2026-12-04T14:44:00Z","restarted_at":5,"restart_hold_until":"2026-12-04T14:56:00Z","connections":[{"name":"p","window":"none"}]}`,
	} {
		list(`[{"name":"p","write_capable":true}]`, "[]", "[]", w)
	}
}
