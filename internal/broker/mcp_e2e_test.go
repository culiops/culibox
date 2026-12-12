package broker

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/mcpfwd"
)

// The end-to-end proof (design §17.4 items 1 and 2, the box part): the real pipe
// (culibox-mcp.js under node), the real per-box unix socket and the broker's
// own route, in front of a fake TLS upstream that speaks 2025-11-25.

const (
	e2eVersion = "2025-11-25"
	e2eSession = "sess-e2e-1"
)

// e2eUpstream is the fake server's handler: it records what each request
// carried, and answers like a Streamable HTTP server of 2025-11-25.
type e2eUpstream struct {
	mu      sync.Mutex
	seen    []e2eSeen
	inits   int
	deletes int
	// slow is how long a tools/call named "slow" streams for; every 10 s of it
	// the server sends an SSE comment, and the answer comes at the end.
	slow time.Duration
}

type e2eSeen struct {
	Method, Auth, Session, Version, RPC string
}

func (u *e2eUpstream) snapshot() []e2eSeen {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]e2eSeen(nil), u.seen...)
}

// waitSeen waits up to 5 s for the upstream to have seen at least n requests,
// and returns what it saw.
func (u *e2eUpstream) waitSeen(n int) []e2eSeen {
	deadline := time.Now().Add(5 * time.Second)
	for {
		seen := u.snapshot()
		if len(seen) >= n || !time.Now().Before(deadline) {
			return seen
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (u *e2eUpstream) counts() (inits, deletes int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.inits, u.deletes
}

func (u *e2eUpstream) handle(w http.ResponseWriter, r *http.Request) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if r.Method == http.MethodPost {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &msg)
	}
	u.mu.Lock()
	u.seen = append(u.seen, e2eSeen{r.Method, r.Header.Get("Authorization"), r.Header.Get("Mcp-Session-Id"),
		r.Header.Get("MCP-Protocol-Version"), msg.Method})
	if msg.Method == "initialize" {
		u.inits++
	}
	if r.Method == http.MethodDelete {
		u.deletes++
	}
	slow := u.slow
	u.mu.Unlock()

	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if msg.Method == "initialize" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", e2eSession)
		io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"result":{"protocolVersion":"`+e2eVersion+
			`","capabilities":{"tools":{}},"serverInfo":{"name":"fake","version":"1"}}}`)
		return
	}
	// Every later request must carry the session and the negotiated version.
	if r.Header.Get("Mcp-Session-Id") != e2eSession || r.Header.Get("MCP-Protocol-Version") != e2eVersion {
		http.Error(w, "missing session or version", http.StatusBadRequest)
		return
	}
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted) // a notification
		return
	}
	switch {
	case msg.Method == "tools/list":
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"result":{"tools":[{"name":"echo","description":"echo","inputSchema":{"type":"object"}}]}}`)
	case msg.Method == "tools/call" && msg.Params.Name == "slow":
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_ = rc.Flush()
		for end := time.Now().Add(slow); time.Now().Before(end); {
			time.Sleep(min(10*time.Second, time.Until(end)))
			io.WriteString(w, ": still working\n\n")
			_ = rc.Flush()
		}
		io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+string(msg.ID)+",\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"slow done\"}]}}\n\n")
	default:
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"result":{"content":[{"type":"text","text":"ok"}]}}`)
	}
}

// e2eEnv is the whole set-up: the broker on a real per-box socket, the fake
// upstream, and the pipe's files.
type e2eEnv struct {
	mcpEnv
	up2  *e2eUpstream
	sock string
	js   string
	home string
	dir  string // holds the pipe and the pipe's HOME: scanned for the token

	mu      sync.Mutex
	streams int // POST /v1/mcp requests the broker saw: one per pipe connection
}

// e2eDir is a folder under the user cache (a box's /tmp is a small tmpfs).
func e2eDir(t *testing.T) string {
	t.Helper()
	base, err := os.UserCacheDir()
	if err != nil {
		base = t.TempDir()
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		base = t.TempDir()
	}
	d, err := os.MkdirTemp(base, "culibox-mcp-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func newE2E(t *testing.T, up *e2eUpstream) *e2eEnv {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	e := &e2eEnv{up2: up}
	e.mcpEnv = mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, up.handle)

	e.dir = e2eDir(t)
	e.js = filepath.Join(e.dir, "culibox-mcp.js")
	if err := os.WriteFile(e.js, MCPScript(), 0o755); err != nil {
		t.Fatal(err)
	}
	e.home = filepath.Join(e.dir, "home")
	if err := os.MkdirAll(e.home, 0o700); err != nil {
		t.Fatal(err)
	}

	// The per-box socket as the daemon makes it, served with the broker's own
	// server settings (cmd/culibox newBrokerServer, not shrunk).
	root := shortDir(t)
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/mcp/") {
			e.mu.Lock()
			e.streams++
			e.mu.Unlock()
		}
		e.b.Handler().ServeHTTP(w, r)
	})
	s := newBoxSockets(root)
	var srvs []*http.Server
	var smu sync.Mutex
	s.Start(func(l net.Listener) {
		srv := &http.Server{Handler: counted, BaseContext: BaseContext,
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second,
			WriteTimeout: 30 * time.Second}
		smu.Lock()
		srvs = append(srvs, srv)
		smu.Unlock()
		go srv.Serve(l)
	})
	t.Cleanup(func() {
		e.b.CloseMCP() // first: an open stream would hold Close
		smu.Lock()
		defer smu.Unlock()
		for _, srv := range srvs {
			srv.Close()
		}
		s.Close()
	})
	if _, err := s.Acquire(bx); err != nil {
		t.Fatal(err)
	}
	e.sock = perBoxSock(root, bx)
	return e
}

// pipe is one run of the pipe under node.
type pipe struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	exited chan error
	stderr *bytes.Buffer
}

func (e *e2eEnv) startPipe(t *testing.T) *pipe {
	t.Helper()
	cmd := exec.Command("node", e.js, mcpEntry)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + e.home,
		"AGENTBOX_BROKER=unix://" + e.sock, "AGENTBOX_BROKER_TOKEN=" + tokA("claude-3")}
	p := &pipe{cmd: cmd, lines: make(chan string, 4096), exited: make(chan error, 1), stderr: &bytes.Buffer{}}
	cmd.Stderr = p.stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	p.stdin = in
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		// Only the process this test started, by its PID.
		select {
		case <-p.exited:
		default:
			cmd.Process.Kill()
		}
	})
	rd := bufio.NewReader(out)
	go func() {
		for {
			l, err := rd.ReadString('\n')
			if err != nil {
				break
			}
			p.lines <- strings.TrimSuffix(l, "\n")
		}
		p.exited <- cmd.Wait()
	}()
	t.Logf("pipe pid %d", pid)
	return p
}

func (p *pipe) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(p.stdin, line+"\n"); err != nil {
		t.Fatalf("send: %v (stderr %q)", err, p.stderr.String())
	}
}

// reply is the next line, or a failure after d.
func (p *pipe) reply(t *testing.T, d time.Duration) string {
	t.Helper()
	select {
	case l := <-p.lines:
		return l
	case err := <-p.exited:
		t.Fatalf("the pipe exited (%v) before a reply; stderr %q", err, p.stderr.String())
	case <-time.After(d):
		t.Fatalf("no reply in %v", d)
	}
	return ""
}

// rpc sends one request and returns its reply line, which must carry id.
func (p *pipe) rpc(t *testing.T, id int, method, params string, wait time.Duration) string {
	t.Helper()
	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q`, id, method)
	if params != "" {
		line += `,"params":` + params
	}
	p.send(t, line+"}")
	got := p.reply(t, wait)
	if !strings.HasPrefix(got, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,`, id)) {
		t.Fatalf("reply to %s (id %d) is %q", method, id, got)
	}
	return got
}

func (p *pipe) handshake(t *testing.T) {
	t.Helper()
	got := p.rpc(t, 1, "initialize", `{"protocolVersion":"`+e2eVersion+`","capabilities":{},"clientInfo":{"name":"e2e","version":"1"}}`, 15*time.Second)
	if !strings.Contains(got, `"protocolVersion":"`+e2eVersion+`"`) {
		t.Fatalf("initialize reply %q", got)
	}
	p.send(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
}

// childrenOf lists the live descendants of pid, read from /proc.
func childrenOf(pid int) []int {
	var out []int
	tasks, _ := filepath.Glob("/proc/" + strconv.Itoa(pid) + "/task/*/children")
	for _, f := range tasks {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, s := range strings.Fields(string(b)) {
			if c, err := strconv.Atoi(s); err == nil {
				out = append(out, c)
				out = append(out, childrenOf(c)...)
			}
		}
	}
	return out
}

func TestMCPEndToEnd(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("needs /proc")
	}
	up := &e2eUpstream{}
	e := newE2E(t, up)
	p := e.startPipe(t)
	p.handshake(t)

	list := p.rpc(t, 2, "tools/list", "", 10*time.Second)
	if !strings.Contains(list, `"name":"echo"`) {
		t.Fatalf("tools/list reply %q", list)
	}
	call := p.rpc(t, 3, "tools/call", `{"name":"echo","arguments":{}}`, 10*time.Second)
	if !strings.Contains(call, `"text":"ok"`) {
		t.Fatalf("tools/call reply %q", call)
	}

	// What the upstream saw: the bearer token, and from the second request on
	// the session id and the version header. The notification gets no reply,
	// so its forward may still be on its way: wait for all four.
	seen := up.waitSeen(4)
	if len(seen) != 4 {
		t.Fatalf("upstream saw %d requests, want 4: %+v", len(seen), seen)
	}
	for i, s := range seen {
		if s.Auth != "Bearer "+staticSecret {
			t.Fatalf("request %d (%s) Authorization %q", i, s.RPC, s.Auth)
		}
		if i > 0 && (s.Session != e2eSession || s.Version != e2eVersion) {
			t.Fatalf("request %d (%s) session %q version %q", i, s.RPC, s.Session, s.Version)
		}
	}
	// initialize is answered before anything else is sent, and tools/call is
	// sent only after the tools/list reply. The notification goes out with
	// tools/list and gets no reply, so it may reach the server before or after
	// either of them (exchanges of one stream run at once).
	got, at := map[string]int{}, map[string]int{}
	for i, s := range seen {
		got[s.RPC]++
		at[s.RPC] = i
	}
	if seen[0].RPC != "initialize" || len(got) != 4 || got["notifications/initialized"] != 1 ||
		got["tools/list"] != 1 || got["tools/call"] != 1 || at["tools/list"] > at["tools/call"] {
		t.Fatalf("upstream saw %+v", seen)
	}

	// Four exchange rows, each from this session and entry.
	waitRows(t, e.rec, 4)
	rows := e.rec.mcpRows()
	if len(rows) != 4 {
		t.Fatalf("rows %+v", rows)
	}
	for _, r := range rows {
		if r.SessionID != "claude-3" || r.Entry != mcpEntry || r.Host != mcpHost || r.Outcome != mcpfwd.OutcomeOK {
			t.Fatalf("row %+v", r)
		}
	}

	// The token is in no argv or environment of the pipe or anything it started.
	pid := p.cmd.Process.Pid
	pids := append([]int{pid}, childrenOf(pid)...)
	for _, id := range pids {
		for _, f := range []string{"cmdline", "environ"} {
			b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(id), f))
			if err != nil {
				t.Fatalf("read /proc/%d/%s: %v", id, f, err)
			}
			if f == "environ" && !bytes.Contains(b, []byte("AGENTBOX_BROKER_TOKEN=")) {
				t.Fatalf("/proc/%d/environ is not the pipe's environment: %q", id, b)
			}
			if bytes.Contains(b, []byte(staticSecret)) {
				t.Fatalf("the token is in /proc/%d/%s", id, f)
			}
		}
	}
	t.Logf("checked argv and environ of pids %v", pids)

	// Close stdin: the pipe ends its request, the broker finishes and ends the
	// reply, the pipe exits 0.
	p.stdin.Close()
	select {
	case err := <-p.exited:
		if err != nil {
			t.Fatalf("the pipe exit: %v; stderr %q", err, p.stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the pipe did not exit within 15 s of stdin closing")
	}
	if s := p.stderr.String(); s != "" {
		t.Fatalf("pipe stderr %q", s)
	}

	// The close ran the session-end DELETE, with its own row.
	waitRows(t, e.rec, 5)
	rows = e.rec.mcpRows()
	if inits, dels := up.counts(); inits != 1 || dels != 1 || len(rows) != 5 || rows[4].Outcome != mcpfwd.OutcomeSessionEnd {
		t.Fatalf("inits %d deletes %d rows %+v", inits, dels, rows)
	}
	e.mu.Lock()
	streams := e.streams
	e.mu.Unlock()
	if streams != 1 {
		t.Fatalf("the broker saw %d streams, want 1", streams)
	}

	// The token is in no file under the pipe's folder, and in no audit row.
	n := 0
	err := filepath.WalkDir(e.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(staticSecret)) {
			t.Errorf("the token is in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("scanned no files")
	}
	if strings.Contains(fmt.Sprintf("%+v", rows), staticSecret) {
		t.Fatalf("the token is in an audit row: %+v", rows)
	}
}

// TestMCPLongStream holds one stream for 11 minutes with the broker's real
// timeouts: 5 minutes idle, one exchange, 5 minutes of one exchange every 10 s,
// then an SSE reply of 60 s. It skips unless CULIBOX_MCP_LONG=1.
func TestMCPLongStream(t *testing.T) {
	if os.Getenv("CULIBOX_MCP_LONG") != "1" {
		t.Skip("set CULIBOX_MCP_LONG=1 to run the 11 minute stream")
	}
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("needs /proc")
	}
	const slow = 60 * time.Second
	up := &e2eUpstream{slow: slow}
	e := newE2E(t, up)
	start := time.Now()
	at := func() time.Duration { return time.Since(start).Round(time.Second) }
	p := e.startPipe(t)
	p.handshake(t)
	id := 1

	// 5 minutes with nothing from the agent: only the broker's heartbeats.
	t.Logf("[%v] idle for 5m", at())
	select {
	case l := <-p.lines:
		t.Fatalf("a line while idle: %q", l)
	case err := <-p.exited:
		t.Fatalf("the pipe exited while idle: %v; stderr %q", err, p.stderr.String())
	case <-time.After(5 * time.Minute):
	}

	one := func(what string) time.Duration {
		id++
		t0 := time.Now()
		p.rpc(t, id, "tools/call", `{"name":"echo","arguments":{}}`, 20*time.Second)
		d := time.Since(t0)
		t.Logf("[%v] %s: exchange %d answered in %v", at(), what, id, d.Round(time.Millisecond))
		return d
	}
	one("after the idle")

	// 5 minutes of one exchange every 10 s.
	var worst time.Duration
	n := 0
	for tick := time.NewTicker(10 * time.Second); n < 30; {
		<-tick.C
		if d := one("steady"); d > worst {
			worst = d
		}
		n++
	}
	t.Logf("[%v] %d steady exchanges, slowest %v", at(), n, worst.Round(time.Millisecond))

	// An SSE reply that lasts 60 s.
	id++
	t0 := time.Now()
	got := p.rpc(t, id, "tools/call", `{"name":"slow","arguments":{}}`, slow+30*time.Second)
	d := time.Since(t0)
	if !strings.Contains(got, "slow done") || d < slow {
		t.Fatalf("slow reply %q after %v", got, d)
	}
	t.Logf("[%v] SSE exchange %d answered in %v", at(), id, d.Round(time.Millisecond))
	one("after the SSE")

	if total := time.Since(start); total < 11*time.Minute {
		t.Fatalf("the run took %v, want at least 11m", total)
	}

	// No reconnect: one stream, one upstream session, the pipe still running.
	e.mu.Lock()
	streams := e.streams
	e.mu.Unlock()
	if inits, _ := up.counts(); streams != 1 || inits != 1 {
		t.Fatalf("streams %d, upstream initialize %d: want 1 and 1", streams, inits)
	}
	select {
	case err := <-p.exited:
		t.Fatalf("the pipe exited: %v", err)
	default:
	}
	p.stdin.Close()
	select {
	case err := <-p.exited:
		if err != nil {
			t.Fatalf("the pipe exit: %v; stderr %q", err, p.stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the pipe did not exit")
	}
	t.Logf("[%v] done: %d exchange rows", at(), len(e.rec.mcpRows()))
}
