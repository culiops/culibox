package hosthelper

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

// What the helpers do is tested in internal/broker/boxscripts_test.go, against
// the scripts. Here is only what has no script beside it: the texts both hold,
// the functions other packages call, and where this differs on purpose.

const fakeSecret = "tok-SECRET-1234"

// broker answers every request with h and returns the env of a session on it.
func broker(t *testing.T, h http.HandlerFunc) []string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hh") // short: a socket path holds about 100 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return []string{"PATH=" + os.Getenv("PATH"), "AGENTBOX_BROKER=unix://" + l.Addr().String(), "AGENTBOX_BROKER_TOKEN=sess-tok"}
}

func reply(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, text) }
}

// runMain is Main with text streams.
func runMain(kind, stdin string, args, environ []string, dir string) (stdout, stderr string, code int) {
	var out, errb strings.Builder
	code = Main(kind, args, IO{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, Environ: environ, Dir: dir})
	return out.String(), errb.String(), code
}

// The texts are written out in the scripts and here. A drifted copy would tell a
// Host session something else than a box.
func TestTextsMatchTheScripts(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "broker", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	jsConst := func(src, name string) string {
		m := regexp.MustCompile(`(?m)^const ` + name + ` = '(.*)';$`).FindStringSubmatch(src)
		if m == nil {
			t.Fatalf("no constant %s in the script", name)
		}
		return strings.NewReplacer(`\'`, `'`, `\n`, "\n").Replace(m[1])
	}
	cred, env := read("agentbox-cred.js"), read("agentbox-env.js")
	for _, tc := range []struct{ name, js, here string }{
		{"NO_DEFAULT_GUIDANCE", jsConst(cred, "NO_DEFAULT_GUIDANCE"), noDefaultGuidance},
		{"HOST_PUSH_POINTER", jsConst(cred, "HOST_PUSH_POINTER"), hostPushPointer},
		{"USAGE", jsConst(env, "USAGE"), envUsage},
		{"NO_WINDOW_STATE", jsConst(env, "NO_WINDOW_STATE"), noWindowState},
	} {
		if tc.js != tc.here {
			t.Errorf("%s\nscript: %q\n  here: %q", tc.name, tc.js, tc.here)
		}
	}
	m := regexp.MustCompile(`(?s)const BASE_REASON = \{(.*?)\};`).FindStringSubmatch(env)
	if m == nil {
		t.Fatal("no BASE_REASON in agentbox-env.js")
	}
	reasons := map[string]string{}
	for _, p := range regexp.MustCompile(`(\w+): '([^']*)'`).FindAllStringSubmatch(m[1], -1) {
		reasons[p[1]] = p[2]
	}
	if !reflect.DeepEqual(reasons, baseReasonText) {
		t.Errorf("BASE_REASON\nscript: %q\n  here: %q", reasons, baseReasonText)
	}
}

func TestUnknownHelper(t *testing.T) {
	if out, stderr, code := runMain("mcp", "", nil, nil, ""); code != 2 || out != "" || !strings.Contains(stderr, `"mcp"`) {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
}

func TestFetchSession(t *testing.T) {
	var asked []string
	env := broker(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked = append(asked, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		if strings.Contains(string(b), "nope") {
			w.WriteHeader(403)
			io.WriteString(w, `{"error":"not ticked"}`)
			return
		}
		io.WriteString(w, `{"value":"`+fakeSecret+`","env":["A","B"],"config_env":{"URL":"u"}}`)
	})
	toks, err := FetchSession(env, []string{"one", "two"})
	want := Token{Value: fakeSecret, Env: []string{"A", "B"}, ConfigEnv: map[string]string{"URL": "u"}}
	if err != nil || !reflect.DeepEqual(toks, []Token{want, want}) {
		t.Fatalf("%+v %v", toks, err)
	}
	if w := []string{`/v1/static/token Bearer sess-tok {"name":"one"}`, `/v1/static/token Bearer sess-tok {"name":"two"}`}; !reflect.DeepEqual(asked, w) {
		t.Fatalf("broker saw %q", asked)
	}
	// All or none, and the error names the one that failed.
	toks, err = FetchSession(env, []string{"one", "nope", "two"})
	if toks != nil || err == nil || err.Error() != "nope: not ticked" {
		t.Fatalf("%d tokens, %v", len(toks), err)
	}
	if len(asked) != 4 {
		t.Fatalf("asked on after a refusal: %q", asked)
	}
	_, err = FetchSession([]string{"AGENTBOX_BROKER=unix:///x"}, []string{"one"})
	if err == nil || !strings.HasPrefix(err.Error(), "not a CuliBox session with tokens (") {
		t.Fatalf("no session: %v", err)
	}
}

// A reply that is broken, cut or refused never shows up in an error with what
// was in it.
func TestErrorsNeverHoldAValue(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"no env": reply(`{"value":"` + fakeSecret + `"}`),
		"broken": reply(`{"value":"` + fakeSecret + `",`),
		"huge":   reply(`{"value":"` + strings.Repeat(fakeSecret, 6000) + `","env":["A"]}`),
		"cut":    raw("HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n" + `{"value":"` + fakeSecret),
		// Go's own text for these two quotes what it could not read.
		"not http":   raw(`{"value":"` + fakeSecret + `"}` + "\r\n\r\n"),
		"bad header": raw("HTTP/1.1 200 OK\r\n" + `{"value" "` + fakeSecret + `"}` + "\r\n\r\n"),
		"nul":        reply(`{"value":"` + fakeSecret + `\u0000","env":["A"]}`), // no process can have it
	} {
		out, stderr, code := runMain("env", "", []string{"T", "--", "true"}, broker(t, h), "")
		if code == 0 || out != "" || stderr == "" || strings.Contains(stderr, "SECRET") || strings.Contains(stderr, "sess-tok") {
			t.Errorf("%s: code=%d out=%q stderr=%q", name, code, out, stderr)
		}
	}
	if _, stderr, _ := runMain("cred", "", nil, broker(t, raw("")), ""); stderr != "agentbox: CuliBox broker unreachable (EOF)\n" {
		t.Errorf("no reply: stderr=%q", stderr)
	}
	// Nor the session's own token, when it is not one a header can hold.
	env := append(broker(t, reply("{}")), "AGENTBOX_BROKER_TOKEN=sess\n"+fakeSecret)
	if _, stderr, code := runMain("cred", "", nil, env, ""); code != 1 || strings.Contains(stderr, "SECRET") {
		t.Errorf("bad session token: code=%d stderr=%q", code, stderr)
	}
}

// raw writes text on the connection as it is, and closes it.
func raw(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		io.WriteString(c, text)
		c.Close()
	}
}

// Different from the scripts on purpose: agentbox-cred.js and agentbox-gh.js say
// nothing and exit 0 when a reply is cut after its headers, so a gh command that
// never ran looks like one that worked. (agentbox-env.js already fails here.)
func TestCutReplyIsAnError(t *testing.T) {
	env := append(broker(t, raw("HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n"+`{"token":"`+fakeSecret)), "AGENTBOX_GH_REAL=/bin/sh")
	const want = "agentbox: CuliBox broker unreachable (unexpected EOF)\n"
	for _, tc := range []struct {
		kind, stdin string
		args        []string
		code        int
	}{
		{"cred", "", nil, 1},
		{"cred", "protocol=https\nhost=github.com\npath=a/b\n\n", []string{"github-git", "get"}, 0},
		{"gh", "", []string{"-R", "a/b"}, 1},
	} {
		out, stderr, code := runMain(tc.kind, tc.stdin, tc.args, env, "")
		if code != tc.code || out != "" || stderr != want {
			t.Errorf("%s %q: code=%d out=%q stderr=%q", tc.kind, tc.args, code, out, stderr)
		}
	}
}

// The session token goes to the broker, whatever proxy the shell is set up with.
func TestNoProxy(t *testing.T) {
	var proxied atomic.Bool
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied.Store(true) })}
	go srv.Serve(proxy)
	t.Cleanup(func() { srv.Close() })
	env := []string{"AGENTBOX_BROKER=http://broker.invalid:1", "AGENTBOX_BROKER_TOKEN=sess-tok"}
	for k, v := range map[string]string{"HTTP_PROXY": "http://" + proxy.Addr().String(), "http_proxy": "http://" + proxy.Addr().String(), "NO_PROXY": "", "no_proxy": ""} {
		t.Setenv(k, v)
		env = append(env, k+"="+v)
	}
	if _, _, code := runMain("cred", "", nil, env, ""); code != 1 || proxied.Load() {
		t.Fatalf("code=%d proxied=%v", code, proxied.Load())
	}
}

func TestRunWith(t *testing.T) {
	run := func(names []string, toks []Token, argv ...string) (string, string, int) {
		var out, errb strings.Builder
		code := RunWith("culibox env: ", names, toks, argv, IO{Stdin: strings.NewReader("in"), Stdout: &out, Stderr: &errb,
			Environ: []string{"PATH=" + os.Getenv("PATH"), "A=old", "KEPT=k"}})
		return out.String(), errb.String(), code
	}
	one := Token{Value: fakeSecret, Env: []string{"A"}, ConfigEnv: map[string]string{"URL": "u", "X": "x"}}
	if out, stderr, code := run([]string{"one"}, []Token{one}, "sh", "-c", `echo "$A $URL $X $KEPT"; cat; exit 7`); code != 7 || stderr != "" || out != fakeSecret+" u x k\nin" {
		t.Errorf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if _, stderr, code := run([]string{"one"}, []Token{one}, "/nonexistent/x"); code != 127 || stderr != "culibox env: cannot run /nonexistent/x (spawn /nonexistent/x ENOENT)\n" {
		t.Errorf("no command: code=%d stderr=%q", code, stderr)
	}
	if _, _, code := run(nil, nil, "sh", "-c", "kill -TERM $$"); code != 143 {
		t.Errorf("TERM: code=%d", code)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	for _, tc := range []struct {
		names []string
		toks  []Token
		want  string
	}{
		{[]string{"one", "two"}, []Token{one, {Value: "v", Env: []string{"X"}}}, "one and two both set X"},
		{[]string{"one", "two"}, []Token{one, {Value: "v", Env: []string{"B"}, ConfigEnv: map[string]string{"X": "1", "URL": "1"}}}, "one and two both set URL"},
		{[]string{"one"}, []Token{{Value: "v", Env: []string{"A", "A"}}}, "one and one both set A"},
	} {
		_, stderr, code := run(tc.names, tc.toks, "touch", marker)
		if code != 1 || stderr != "culibox env: "+tc.want+"; name one\n" {
			t.Errorf("code=%d stderr=%q, want %q", code, stderr, tc.want)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran although two tokens set one variable")
	}
}

// The child gets the very files, not pipes to them: that is what keeps a
// terminal a terminal. A regular file shows it as well.
func TestRunWithHandsOverFiles(t *testing.T) {
	dir := t.TempDir()
	open := func(name string) *os.File {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	out, errf := open("out"), open("err")
	code := RunWith("", nil, nil, []string{"sh", "-c", "for n in 0 1 2; do test -f /dev/fd/$n || exit 1$n; done"},
		IO{Stdin: open("in"), Stdout: out, Stderr: errf, Environ: []string{"PATH=" + os.Getenv("PATH")}})
	if code != 0 {
		t.Fatalf("code=%d: stream %d is not the file", code, code-10)
	}
}

// Dir is where the child runs, where git looks for the remote, and what a
// relative path is relative to.
func TestDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
	}
	for name, body := range map[string]string{"gh": "#!/bin/sh\necho \"$GH_TOKEN $PWD\"\n", "l.json": `[{"name":"here"}]`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var asked string
	env := append(broker(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked = string(b)
		io.WriteString(w, `{"token":"t"}`)
	}), "AGENTBOX_GH_REAL=./gh", "AGENTBOX_ENV_LIST_FILE=l.json", "AGENTBOX_DIR=.")
	real, err := filepath.EvalSymlinks(dir) // macOS: the temp dir is behind a link
	if err != nil {
		t.Fatal(err)
	}
	if out, stderr, code := runMain("gh", "", []string{"pr"}, env, dir); code != 0 || out != "t "+real+"\n" && out != "t "+dir+"\n" || asked != `{"owner":"o","repo":"r"}` {
		t.Errorf("gh: code=%d out=%q stderr=%q asked=%s", code, out, stderr, asked)
	}
	if out, stderr, code := runMain("env", "", []string{"--list"}, env, dir); code != 0 || !strings.HasPrefix(out, "here\n") {
		t.Errorf("list: code=%d out=%q stderr=%q", code, out, stderr)
	}
}
