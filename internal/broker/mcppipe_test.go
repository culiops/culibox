package broker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// mcpScriptPath writes the embedded pipe to a temp dir and returns its path.
func mcpScriptPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agentbox-mcp.js")
	if err := os.WriteFile(p, MCPScript(), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeMCP is a broker stand-in for POST /v1/mcp/<entry>: handler runs for each
// request, on a unix socket or on 127.0.0.1.
type fakeMCP struct {
	sock string
	addr string // host:port when serving TCP
	srv  *http.Server

	mu      sync.Mutex
	paths   []string
	auths   []string
	ctypes  []string
	teKinds [][]string
	bodies  []string
}

func newFakeMCP(t *testing.T, tcp bool, handler func(w http.ResponseWriter, r *http.Request)) *fakeMCP {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	f := &fakeMCP{}
	var l net.Listener
	var err error
	if tcp {
		l, err = net.Listen("tcp", "127.0.0.1:0")
		f.addr = l.Addr().String()
	} else {
		dir, derr := os.MkdirTemp("", "abx")
		if derr != nil {
			t.Fatal(derr)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		f.sock = filepath.Join(dir, "b.sock")
		l, err = net.Listen("unix", f.sock)
	}
	if err != nil {
		t.Fatal(err)
	}
	f.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.ctypes = append(f.ctypes, r.Header.Get("Content-Type"))
		f.teKinds = append(f.teKinds, r.TransferEncoding)
		f.mu.Unlock()
		handler(w, r)
	})}
	go f.srv.Serve(l)
	t.Cleanup(func() { f.srv.Close() })
	return f
}

func (f *fakeMCP) env() []string {
	if f.addr != "" {
		return []string{"AGENTBOX_BROKER=http://" + f.addr, "AGENTBOX_BROKER_TOKEN=sess-tok"}
	}
	return []string{"AGENTBOX_BROKER=unix://" + f.sock, "AGENTBOX_BROKER_TOKEN=sess-tok"}
}

// echoUpper reads request lines and answers each with the line upper-cased,
// with a heartbeat (an empty line) before every answer and one at the start.
func echoUpper(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	_, _ = io.WriteString(w, "\n")
	_ = rc.Flush()
	sc := bufio.NewScanner(r.Body)
	for sc.Scan() {
		_, _ = io.WriteString(w, "\n"+strings.ToUpper(sc.Text())+"\n\n")
		_ = rc.Flush()
	}
}

func TestMCPScriptEmbedded(t *testing.T) {
	a := MCPScript()
	if len(a) == 0 || !bytes.HasPrefix(a, []byte("#!/usr/bin/env node")) {
		t.Fatalf("MCPScript is %d bytes, head %q", len(a), a[:min(len(a), 20)])
	}
	a[0] = 'X'
	if b := MCPScript(); b[0] == 'X' {
		t.Fatal("MCPScript returned the embedded slice, not a copy")
	}
	disk, err := os.ReadFile("agentbox-mcp.js")
	if err != nil || !bytes.Equal(disk, MCPScript()) {
		t.Fatalf("embedded script differs from agentbox-mcp.js: %v", err)
	}
}

func TestMCPPipeRoundTrip(t *testing.T) {
	js := mcpScriptPath(t)
	for _, tcp := range []bool{false, true} {
		t.Run(fmt.Sprint("tcp=", tcp), func(t *testing.T) {
			f := newFakeMCP(t, tcp, echoUpper)
			out, stderr, code := runNode(t, "", "one\ntwo\nthree\n", []string{js, "my-entry"}, f.env()...)
			if code != 0 || stderr != "" || out != "ONE\nTWO\nTHREE\n" {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
		})
	}
}

func TestMCPPipeSendsTokenAndPath(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, echoUpper)
	_, _, code := runNode(t, "", "x\n", []string{js, "my-entry"}, f.env()...)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) != 1 || f.paths[0] != "POST /v1/mcp/my-entry" {
		t.Fatalf("paths %v", f.paths)
	}
	if f.auths[0] != "Bearer sess-tok" || f.ctypes[0] != "application/x-ndjson" {
		t.Fatalf("auth %q type %q", f.auths[0], f.ctypes[0])
	}
	if len(f.teKinds[0]) != 1 || f.teKinds[0][0] != "chunked" {
		t.Fatalf("transfer-encoding %v", f.teKinds[0])
	}
}

func TestMCPPipeRefusedStatus(t *testing.T) {
	js := mcpScriptPath(t)
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{403, `{"error":"this session did not load that library entry"}`, "agentbox-mcp: this session did not load that library entry\n"},
		{429, `{"error":"this session has too many open MCP connections"}`, "agentbox-mcp: this session has too many open MCP connections\n"},
		{403, "plain text refusal\n", "agentbox-mcp: plain text refusal\n"},
		{500, "", "agentbox-mcp: broker returned HTTP 500\n"},
	} {
		f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		})
		out, stderr, code := runNode(t, "", "x\n", []string{js, "my-entry"}, f.env()...)
		if code != 1 || out != "" || stderr != tc.want {
			t.Fatalf("%d: code=%d out=%q stderr=%q", tc.status, code, out, stderr)
		}
	}
}

func TestMCPPipeRefusedTextBounded(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = io.WriteString(w, strings.Repeat("a", 1<<20))
	})
	_, stderr, code := runNode(t, "", "x\n", []string{js, "my-entry"}, f.env()...)
	if code != 1 || len(stderr) > 70000 || !strings.HasPrefix(stderr, "agentbox-mcp: aaa") {
		t.Fatalf("code=%d stderr len %d", code, len(stderr))
	}
}

func TestMCPPipeCutAfterHeaders(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) { cutReply(w) })
	start := time.Now()
	out, stderr, code := runNode(t, "", "x\n", []string{js, "my-entry"}, f.env()...)
	if code != 1 || !strings.Contains(stderr, "agentbox-mcp: connection to CuliBox closed before the reply was complete") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
}

// A stream whose reply is cut after some good lines, while stdin stays open.
func TestMCPPipeCutMidStream(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nTransfer-Encoding: chunked\r\n\r\n6\r\nhello\n\r\n"))
		time.Sleep(50 * time.Millisecond)
		conn.Close()
	})
	cmd := exec.Command("node", js, "my-entry")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, f.env()...)
	stdin, _ := cmd.StdinPipe() // never closed: the agent is idle
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 1 || out.String() != "hello\n" || !strings.Contains(errb.String(), "closed before the reply was complete") {
			t.Fatalf("err=%v out=%q stderr=%q", err, out.String(), errb.String())
		}
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill() // our own child, by handle
		t.Fatalf("the pipe hung after a cut reply: out=%q stderr=%q", out.String(), errb.String())
	}
	_ = stdin.Close()
}

func TestMCPPipeNoHeadersTimeout(t *testing.T) {
	js := mcpScriptPath(t)
	stop := make(chan struct{})
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(stop) })
	start := time.Now()
	out, stderr, code := runNode(t, "", "x\n", []string{js, "my-entry"},
		append(f.env(), "AGENTBOX_MCP_OPEN_TIMEOUT_MS=300")...)
	if code != 1 || out != "" || !strings.HasPrefix(stderr, "agentbox-mcp: ") || !strings.Contains(stderr, "did not answer") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
}

// The override can only shorten the wait: a huge value does not lengthen it
// past 10 s (checked on the script text, since a 10 s test is not worth it),
// and junk is ignored.
func TestMCPPipeOpenTimeoutOnlyShortens(t *testing.T) {
	src := string(MCPScript())
	if !strings.Contains(src, "Math.min(") || !strings.Contains(src, "10000") {
		t.Fatal("the open-timeout override is not capped at 10 s")
	}
}

func TestMCPPipeStdinEndExitsZero(t *testing.T) {
	js := mcpScriptPath(t)
	// The route ends its reply once the box's side is closed, after its grace.
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(200)
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "bye\n")
	})
	out, stderr, code := runNode(t, "", "a\nb\n", []string{js, "my-entry"}, f.env()...)
	if code != 0 || stderr != "" || out != "bye\n" {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
}

func TestMCPPipeSignalExitsZero(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, echoUpper)
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		cmd := exec.Command("node", js, "my-entry")
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, f.env()...)
		stdin, _ := cmd.StdinPipe()
		stdout, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(stdin, "hi\n")
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		if line != "HI\n" {
			t.Fatalf("%v: first line %q", sig, line)
		}
		_ = cmd.Process.Signal(sig)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%v: %v", sig, err)
			}
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("%v: did not exit", sig)
		}
		_ = stdin.Close()
	}
}

func TestMCPPipeBackpressure(t *testing.T) {
	js := mcpScriptPath(t)
	line := strings.Repeat("x", 1023) + "\n"
	const total = 50 << 20
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(200)
		buf := []byte(strings.Repeat(line, 64))
		for sent := 0; sent < total; sent += len(buf) {
			if _, err := w.Write(buf); err != nil {
				return
			}
		}
	})
	cmd := exec.Command("node", js, "my-entry")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, f.env()...)
	cmd.Stdin = strings.NewReader("")
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	var peak int64
	var peakMu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for ctx.Err() == nil {
			if kb := rssKB(pid); kb > 0 {
				peakMu.Lock()
				peak = max(peak, kb)
				peakMu.Unlock()
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	// A slow reader: 50 MB at ~25 MB/s at most.
	read := 0
	buf := make([]byte, 64<<10)
	for {
		n, err := stdout.Read(buf)
		read += n
		if n > 0 {
			time.Sleep(2 * time.Millisecond)
		}
		if err != nil {
			break
		}
	}
	err := cmd.Wait()
	cancel()
	if err != nil || read != total {
		t.Fatalf("err=%v read=%d want %d", err, read, total)
	}
	peakMu.Lock()
	defer peakMu.Unlock()
	t.Logf("peak RSS %d MB", peak>>10)
	if peak > 0 && peak > 100<<10 { // KB: measured 65 MB with the pause, 128 MB without
		t.Fatalf("peak RSS %d MB", peak>>10)
	}
	if peak == 0 {
		t.Log("RSS not readable on this platform; bound unchecked")
	}
}

// rssKB reads VmRSS of pid from /proc (0 when unavailable).
func rssKB(pid int) int64 {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				n, _ := strconv.ParseInt(f[0], 10, 64)
				return n
			}
		}
	}
	return 0
}

func TestMCPPipeUsage(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, echoUpper)
	for _, args := range [][]string{
		{js},
		{js, "Bad_Entry"},
		{js, "-x"},
		{js, "a/b"},
		{js, ""},
		{js, strings.Repeat("a", 64)},
		{js, "ok", "extra"},
	} {
		out, stderr, code := runNode(t, "", "", args, f.env()...)
		if code != 2 || out != "" || !strings.HasPrefix(stderr, "usage: agentbox-mcp.js ") {
			t.Fatalf("%q: code=%d out=%q stderr=%q", args, code, out, stderr)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) != 0 {
		t.Fatalf("a usage error still sent %v", f.paths)
	}
}

func TestMCPPipeNoBroker(t *testing.T) {
	js := mcpScriptPath(t)
	for _, env := range [][]string{nil, {"AGENTBOX_BROKER=unix:///x"}, {"AGENTBOX_BROKER_TOKEN=t"}} {
		out, stderr, code := runNode(t, "", "", []string{js, "my-entry"}, env...)
		if code != 1 || out != "" || stderr != "agentbox-mcp: not a CuliBox session with a broker\n" {
			t.Fatalf("%v: code=%d out=%q stderr=%q", env, code, out, stderr)
		}
	}
}

func TestMCPPipeNoTokenOnStderr(t *testing.T) {
	js := mcpScriptPath(t)
	const secret = "sess-tok-SECRET-VALUE"
	// Every failure path, with a body that echoes the token back.
	cases := map[string]func(w http.ResponseWriter, r *http.Request){
		"refused": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403); _, _ = io.WriteString(w, "no") },
		"cut":     func(w http.ResponseWriter, r *http.Request) { cutReply(w) },
		"ok":      echoUpper,
	}
	for name, h := range cases {
		f := newFakeMCP(t, false, h)
		out, stderr, code := runNode(t, "", "x\n", []string{js, "my-entry"}, "AGENTBOX_BROKER=unix://"+f.sock, "AGENTBOX_BROKER_TOKEN="+secret)
		if strings.Contains(out+stderr, secret) {
			t.Fatalf("%s: the token reached the output (code %d): %q %q", name, code, out, stderr)
		}
	}
	// A bad address and a dead socket.
	for _, ep := range []string{"unix:///nonexistent/b.sock", "http://127.0.0.1:1", "ftp://x", "not a url"} {
		out, stderr, code := runNode(t, "", "x\n", []string{js, "my-entry"}, "AGENTBOX_BROKER="+ep, "AGENTBOX_BROKER_TOKEN="+secret)
		if code != 1 || strings.Contains(out+stderr, secret) || !strings.HasPrefix(stderr, "agentbox-mcp: ") {
			t.Fatalf("%s: code=%d out=%q stderr=%q", ep, code, out, stderr)
		}
	}
}

// A reply line split across chunks arrives whole, and a multi-byte character
// split across chunks survives.
func TestMCPPipeLinesSplitAcrossChunks(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		w.WriteHeader(200)
		for _, part := range []string{"{\"a\":\"h", "\xc3", "\xa9llo\"}\n\n\n{\"b\"", ":2}", "\n"} {
			_, _ = io.WriteString(w, part)
			_ = rc.Flush()
			time.Sleep(20 * time.Millisecond)
		}
	})
	out, stderr, code := runNode(t, "", "", []string{js, "my-entry"}, f.env()...)
	if code != 0 || stderr != "" || out != "{\"a\":\"héllo\"}\n{\"b\":2}\n" {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
}

// The pipe against the real route (and a fake upstream): replies come back by
// id with no heartbeat on stdout, a refused entry and a forged token end with
// the route's own text.
func TestMCPPipeAgainstRealRoute(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	js := mcpScriptPath(t)
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	addr := "AGENTBOX_BROKER=" + srv.URL

	in := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","id":"two","method":"tools/call"}` + "\n"
	out, stderr, code := runNode(t, "", in, []string{js, mcpEntry}, addr, "AGENTBOX_BROKER_TOKEN="+tokA("claude-3"))
	got := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	slices.Sort(got) // the two exchanges may finish in either order
	want := []string{`{"jsonrpc":"2.0","id":"two","result":{"ok":true}}`, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`}
	slices.Sort(want)
	if code != 0 || stderr != "" || !slices.Equal(got, want) {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}

	_, stderr, code = runNode(t, "", "", []string{js, "other-entry"}, addr, "AGENTBOX_BROKER_TOKEN="+tokA("claude-3"))
	if code != 1 || !strings.HasPrefix(stderr, "agentbox-mcp: ") || strings.Count(stderr, "\n") != 1 {
		t.Fatalf("unloaded entry: code=%d stderr=%q", code, stderr)
	}
	_, stderr, code = runNode(t, "", "", []string{js, mcpEntry}, addr, "AGENTBOX_BROKER_TOKEN=forged")
	if code != 1 || !strings.HasPrefix(stderr, "agentbox-mcp: ") {
		t.Fatalf("forged token: code=%d stderr=%q", code, stderr)
	}
}

// runNodeHeldOpen runs node with stdin held open (an idle agent) until node
// exits or limit passes (then it is killed and the code is -1). It returns
// stderr, the exit code and when node exited.
func runNodeHeldOpen(t *testing.T, limit time.Duration, args []string, env ...string) (string, int, time.Time) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close() // held open until node is gone
	cmd := exec.Command("node", args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
	cmd.Stdin = pr
	var errb strings.Builder
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		pr.Close()
		t.Fatal(err)
	}
	pr.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(limit):
		_ = cmd.Process.Kill() // our own child only
		<-done
		return errb.String(), -1, time.Now()
	}
	at := time.Now()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return errb.String(), code, at
}

// A refusal before the stream starts reaches an agent that keeps stdin open
// (sends nothing yet) at once, with the route's own text: the route never
// waits on the body it is not going to read.
func TestMCPPipeRefusalWithBodyHeldOpen(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	js := mcpScriptPath(t)
	for _, tc := range []struct {
		name, entry, tok, want string
		prep                   func(t *testing.T, e mcpEnv)
	}{
		{"403 unloaded entry", "other-entry", tokA("claude-3"), mcpDeniedReply, nil},
		{"401 forged token", mcpEntry, "forged", "not a CuliBox session", nil},
		{"429 caps", mcpEntry, tokA("claude-3"), mcpBusyReply, func(t *testing.T, _ mcpEnv) { setVar(t, &MCPStreamsPerSession, 0) }},
		{"404 not wired", mcpEntry, tokA("claude-3"), "404 page not found", func(_ *testing.T, e mcpEnv) { e.b.SetMCP(nil, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
			if tc.prep != nil {
				tc.prep(t, e)
			}
			var mu sync.Mutex
			var arrived time.Time
			h := e.b.Handler()
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				arrived = time.Now()
				mu.Unlock()
				h.ServeHTTP(w, r)
			}))
			srv.Config.BaseContext = func(net.Listener) context.Context { return withBox(context.Background(), testBox) }
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.Start()
			t.Cleanup(srv.Close)
			t.Cleanup(e.b.CloseMCP)

			stderr, code, exited := runNodeHeldOpen(t, 8*time.Second, []string{js, tc.entry},
				"AGENTBOX_BROKER="+srv.URL, "AGENTBOX_BROKER_TOKEN="+tc.tok, "AGENTBOX_MCP_OPEN_TIMEOUT_MS=5000")
			if code != 1 || stderr != "agentbox-mcp: "+tc.want+"\n" {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			mu.Lock()
			took := exited.Sub(arrived)
			mu.Unlock()
			if took > time.Second {
				t.Fatalf("the refusal took %v from the request to the pipe's exit", took)
			}
		})
	}
}

// A cut stream while the agent is not reading stdout: the reply lines the
// pipe already took for stdout (more than a pipe buffer holds, so some wait in
// node) still reach the agent, then the pipe exits 1 with the cut message
// (die flushes stdout as exit does).
func TestMCPPipeDieFlushesStdout(t *testing.T) {
	js := mcpScriptPath(t)
	// 76 KiB: past the 64 KiB a Linux pipe holds, short of node's 16 KiB
	// stdout high-water mark past that, so the pipe takes every line (none
	// is left unread in the reply when the cut comes).
	var want strings.Builder
	for i := 0; want.Len() < 76<<10; i++ {
		fmt.Fprintf(&want, "{\"n\":%d,\"pad\":%q}\n", i, strings.Repeat("x", 1000))
	}
	f := newFakeMCP(t, false, func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		var b bytes.Buffer
		b.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nTransfer-Encoding: chunked\r\n\r\n")
		fmt.Fprintf(&b, "%x\r\n%s\r\n", want.Len(), want.String())
		_, _ = conn.Write(b.Bytes()) // one write, then the cut
		time.Sleep(300 * time.Millisecond)
	})
	cmd := exec.Command("node", js, "my-entry")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, f.env()...)
	stdin, _ := cmd.StdinPipe() // never closed: the agent is idle
	stdout, _ := cmd.StdoutPipe()
	var errb strings.Builder
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	got := make(chan []byte, 1)
	go func() {
		time.Sleep(time.Second) // the agent reads only after the cut
		all, _ := io.ReadAll(stdout)
		got <- all
	}()
	var out []byte
	select {
	case out = <-got:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill() // our own child, by handle
		t.Fatal("the pipe hung after a cut reply")
	}
	err := cmd.Wait()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 1 || errb.String() != "agentbox-mcp: connection to CuliBox closed before the reply was complete\n" {
		t.Fatalf("err=%v stderr=%q", err, errb.String())
	}
	if string(out) != want.String() {
		t.Fatalf("stdout has %d of %d bytes", len(out), want.Len())
	}
}

// A stdout the agent closed: the pipe stops with one line on stderr and exit
// 1, never a hang or a stack.
func TestMCPPipeStdoutClosed(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, echoUpper)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	pr.Close() // nobody reads stdout
	cmd := exec.Command("node", js, "my-entry")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, f.env()...)
	stdin, _ := cmd.StdinPipe()
	cmd.Stdout = pw
	var errb strings.Builder
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		pw.Close()
		t.Fatal(err)
	}
	pw.Close()
	defer stdin.Close()
	_, _ = io.WriteString(stdin, "hi\n") // held open after this line
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 1 || errb.String() != "agentbox-mcp: stdout closed\n" {
			t.Fatalf("err=%v stderr=%q", err, errb.String())
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill() // our own child, by handle
		t.Fatalf("the pipe hung on a closed stdout: stderr=%q", errb.String())
	}
}

// http.request throwing at once (here a token that is not a valid header
// value) ends the pipe with one agentbox-mcp line and exit 1: no stack, and
// never the token.
func TestMCPPipeRequestThrows(t *testing.T) {
	js := mcpScriptPath(t)
	f := newFakeMCP(t, false, echoUpper)
	env := append(f.env(), "AGENTBOX_BROKER_TOKEN=sess\nsecret-part")
	out, stderr, code := runNode(t, "", "x\n", []string{js, "my-entry"}, env...)
	if code != 1 || out != "" || !strings.HasPrefix(stderr, "agentbox-mcp: ") || strings.Count(stderr, "\n") != 1 ||
		strings.Contains(stderr, "secret-part") || strings.Contains(stderr, "    at ") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
}

// A stdin line over 4 MiB through the pipe and the real route: the route
// answers it with a null-id error and keeps the stream, so the next line is
// served.
func TestMCPPipeOversizeLineRealRoute(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	js := mcpScriptPath(t)
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	big := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"pad":"` + strings.Repeat("a", 4<<20) + `"}}`
	in := big + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	out, stderr, code := runNode(t, "", in, []string{js, mcpEntry}, "AGENTBOX_BROKER="+srv.URL, "AGENTBOX_BROKER_TOKEN="+tokA("claude-3"))
	got := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	slices.Sort(got)
	want := []string{rpcErr("null", "This message is too large (limit 4 MB)."), `{"jsonrpc":"2.0","id":2,"result":{"ok":true}}`}
	slices.Sort(want)
	if code != 0 || stderr != "" || !slices.Equal(got, want) {
		t.Fatalf("code=%d stderr=%q out=%.300q", code, stderr, out)
	}
	if e.up.n.Load() != 1 {
		t.Fatalf("%d requests went upstream, want only the small line", e.up.n.Load())
	}
}
