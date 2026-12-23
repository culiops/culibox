package library

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/toolstore"
)

func elfProgram(m elf.Machine) string {
	b := make([]byte, 64)
	copy(b, elf.ELFMAG)
	b[elf.EI_CLASS], b[elf.EI_DATA] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB)
	binary.LittleEndian.PutUint16(b[18:], uint16(m))
	return string(b)
}

var (
	linuxAMD64 = elfProgram(elf.EM_X86_64)
	linuxARM64 = elfProgram(elf.EM_AARCH64)
	macProgram = "\xcf\xfa\xed\xfe" + strings.Repeat("\x00", 60)
)

const (
	toolBody = "the download"
	toolURL  = "https://github.com/o/r/releases/download/v1.2.3/tool_1.2.3_linux_amd64.tar.gz"
	// toolMark is a value of the user's that must not come back anywhere.
	toolMark = "marker-of-the-user"
)

func toolSHA() string {
	sum := sha256.Sum256([]byte(toolBody))
	return hex.EncodeToString(sum[:])
}

// toolEnv is the service with a real tool store and runner over a fake docker,
// box image and network.
type toolEnv struct {
	*svcEnv
	t     *testing.T
	tools *Tools
	dir   string // <data>/tools

	mu        sync.Mutex
	clock     time.Time
	out       map[string]string // the files of the next download
	arch      toolstore.Arch
	archErr   error
	has       []string // the box image's programs
	published time.Time
	sums      func(url, file string) (string, error)
	fetchErr  error
	anySHA    bool          // a download is whatever was asked for
	archBlock chan struct{} // docker does not answer until it is closed
	archAsks  int
	block     chan struct{} // a download waits for it
	progress  [2]int64
	fetches   int
	events    []toolstore.AuditEvent
	rows      []string // the Library's own audit rows
	auditErr  error
	order     []string                   // both kinds of rows, as they were written
	atEvent   func(toolstore.AuditEvent) // called before an event is kept
}

func (g *toolEnv) now() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.clock }
func (g *toolEnv) advance(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.clock = g.clock.Add(d)
}
func (g *toolEnv) set(f func()) { g.mu.Lock(); defer g.mu.Unlock(); f() }

func (g *toolEnv) Arch() (toolstore.Arch, error) {
	g.mu.Lock()
	g.archAsks++
	block := g.archBlock
	g.mu.Unlock()
	if block != nil {
		<-block
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.arch, g.archErr
}
func (g *toolEnv) ImageID() (string, error) { return "sha256:" + strings.Repeat("a", 64), nil }
func (g *toolEnv) Has(names []string) (map[string]bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m := map[string]bool{}
	for _, n := range names {
		m[n] = slices.Contains(g.has, n)
	}
	return m, nil
}
func (g *toolEnv) HasPaths(ps []string) (map[string]bool, error) { return g.Has(ps) }
func (g *toolEnv) Libraries() (map[string]bool, error)           { return map[string]bool{}, nil }

func (g *toolEnv) docker(_ context.Context, argv, _ []string, stdin io.Reader, stdout, _ io.Writer) error {
	if argv[1] != "run" {
		return nil
	}
	if _, err := io.Copy(io.Discard, stdin); err != nil {
		return err
	}
	g.mu.Lock()
	files := g.out
	g.mu.Unlock()
	tw := tar.NewWriter(stdout)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "files/", Mode: 0o755}); err != nil {
		return err
	}
	var names []string
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "files/" + n, Mode: 0o755, Size: int64(len(files[n]))}); err != nil {
			return err
		}
		if _, err := io.WriteString(tw, files[n]); err != nil {
			return err
		}
	}
	return tw.Close()
}

func (g *toolEnv) fetch(ctx context.Context, _, want string, _ int64, dst *os.Root, name string, progress func(done, total int64)) (toolstore.FetchResult, error) {
	g.mu.Lock()
	g.fetches++
	block, err, p, anySHA := g.block, g.fetchErr, g.progress, g.anySHA
	g.mu.Unlock()
	if p[0] > 0 {
		progress(p[0], p[1])
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return toolstore.FetchResult{}, &toolstore.Refusal{Code: toolstore.CodeDownload}
		}
	}
	if err != nil {
		return toolstore.FetchResult{}, err
	}
	if want != toolSHA() && !anySHA {
		return toolstore.FetchResult{}, &toolstore.Refusal{Code: toolstore.CodeChecksum}
	}
	f, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return toolstore.FetchResult{}, err
	}
	_, err = io.WriteString(f, toolBody)
	return toolstore.FetchResult{Size: int64(len(toolBody)), SHA256: want}, errors.Join(err, f.Close())
}

func newToolEnv(t *testing.T) *toolEnv {
	t.Helper()
	g := &toolEnv{t: t, clock: fixedNow, arch: toolstore.ArchAMD64, has: []string{"sh", "git"}, out: map[string]string{"tool": linuxAMD64}}
	g.svcEnv = newSvcEnvAudit(t, func(action string, e Entry, _ string) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		row := action + " " + string(e.Kind) + "/" + e.Name
		g.rows = append(g.rows, row)
		if g.auditErr == nil {
			g.order = append(g.order, row)
		}
		return g.auditErr
	})
	g.Service.now = g.now
	g.probeErr = errNotFound()
	g.Service.fileProbe = func(context.Context, Address, *http.Client) bool { return false }
	st, err := toolstore.Open(g.svcEnv.st.data, g.now)
	if err != nil {
		t.Fatal(err)
	}
	st.Limits.FreeBytes = 0
	g.dir = filepath.Join(g.svcEnv.st.data, toolstore.DirName)
	t.Cleanup(func() {
		_ = filepath.WalkDir(g.dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	g.tools = &Tools{Store: st, Image: g,
		Runner: &toolstore.Runner{Docker: "docker", Instance: "test", Store: st, Exec: g.docker, Facts: g, Fetch: g.fetch, Now: g.now,
			Audit: func(e toolstore.AuditEvent) error {
				g.mu.Lock()
				at := g.atEvent
				g.mu.Unlock()
				if at != nil {
					at(e)
				}
				g.mu.Lock()
				defer g.mu.Unlock()
				g.events = append(g.events, e)
				if !e.Check {
					g.order = append(g.order, strings.TrimSpace(e.Action+" "+e.Entry+" "+e.Code))
				}
				return nil
			}},
		Published: func(context.Context, string) (time.Time, bool) {
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.published, !g.published.IsZero()
		},
		Fingerprint: func(_ context.Context, url, file string) (string, error) { return g.sums(url, file) },
	}
	g.SetTools(g.tools)
	t.Cleanup(g.stop)
	return g
}

// stop ends what a test left running, before its folder goes.
func (g *toolEnv) stop() {
	var jobs []string
	g.Service.mu.Lock()
	for _, c := range g.checks {
		if c.tool != nil {
			jobs = append(jobs, c.tool.job)
		}
	}
	g.Service.mu.Unlock()
	for _, e := range g.svcEnv.st.List() {
		if e.Kind == KindTool {
			jobs = append(jobs, g.tools.active(e.Name)...)
		}
	}
	for _, id := range jobs {
		_ = g.tools.Runner.Cancel(id)
	}
	for _, id := range jobs {
		g.tools.Runner.Wait(context.Background(), id)
	}
}

func (g *toolEnv) check(r CheckRequest) CheckResult {
	g.t.Helper()
	if r.Address == "" {
		r.Address = toolURL
	}
	if r.Fingerprint == "" {
		r.Fingerprint = toolSHA()
	}
	res, err := g.Check(g.t.Context(), r)
	if err != nil {
		g.t.Fatal(err)
	}
	if res.Kind != KindTool || res.Check == "" || res.Tool == nil || res.Tool.State != checkWorking {
		g.t.Fatalf("check %+v, tool %+v", res, res.Tool)
	}
	return res
}

func (g *toolEnv) eventually(what string, f func() bool) {
	g.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if f() {
			return
		}
	}
	g.t.Fatalf("not reached: %s", what)
}

// checked is the end of a check.
func (g *toolEnv) checked(id, want string) *CheckTool {
	g.t.Helper()
	var v *CheckTool
	g.eventually("the check ends", func() bool {
		res, err := g.CheckState(id)
		if err != nil {
			g.t.Fatal(err)
		}
		v = res.Tool
		return v.State != checkWorking
	})
	if v.State != want {
		g.t.Fatalf("check %+v, want %s", v, want)
	}
	return v
}

// ready is a check that can be added.
func (g *toolEnv) ready() string {
	g.t.Helper()
	id := g.check(CheckRequest{}).Check
	g.checked(id, checkReady)
	return id
}

func (g *toolEnv) dirNames(rel string) []string {
	g.t.Helper()
	ents, err := os.ReadDir(filepath.Join(g.dir, rel))
	if err != nil && !os.IsNotExist(err) {
		g.t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func (g *toolEnv) add(name string, programs ...string) (Entry, error) {
	g.t.Helper()
	es, err := g.Add(g.t.Context(), g.ready(), AddPick{Name: name, Programs: programs}, "web")
	if err != nil {
		return Entry{}, err
	}
	return es[0], nil
}

// ship puts a tool on CuliBox's own list for this test, for both processors.
func (g *toolEnv) ship(name string) Entry {
	g.t.Helper()
	e := Entry{Name: name, Kind: KindTool, Origin: OriginShipped, Source: Source{Type: SourceRelease},
		Tool: &ToolSpec{Version: "1.2.3", Programs: []ToolProgram{{Name: "tool", Path: "tool"}}}}
	for _, a := range []string{"amd64", "arm64"} {
		e.Tool.Files = append(e.Tool.Files, ToolFile{Arch: a, URL: "https://github.com/o/r/releases/download/v1.2.3/tool_" + a + ".tar.gz",
			SHA256: toolSHA(), Size: int64(len(toolBody)), Format: "tar.gz"})
	}
	old := shipped
	shipped = append(slices.Clone(shipped), e)
	g.t.Cleanup(func() { shipped = old })
	return e
}

// unship takes a tool off CuliBox's list, as in a CuliBox from before it, and
// returns what puts it back.
func (g *toolEnv) unship(name string) (back func()) {
	old := shippedTools
	shippedTools = slices.DeleteFunc(slices.Clone(old), func(st shippedTool) bool { return st.Name == name })
	back = func() { shippedTools = old }
	g.t.Cleanup(back)
	return back
}

// restart is CuliBox started again: library.json is read anew.
func (g *toolEnv) restart() {
	g.t.Helper()
	s, err := Open(g.svcEnv.st.data, g.svcEnv.st.audit, g.now)
	if err != nil {
		g.t.Fatal(err)
	}
	g.svcEnv.st.Store, g.Service.st = s, s
	g.SetTools(g.tools)
}

func (g *toolEnv) waitState(name, want string) ToolState {
	g.t.Helper()
	var v ToolState
	g.eventually(name+" is "+want, func() bool { v = g.ToolStates()[name]; return v.State == want })
	return v
}

func (g *toolEnv) install(name string) {
	g.t.Helper()
	if err := g.InstallTool(name, "web"); err != nil {
		g.t.Fatal(err)
	}
	g.waitState(name, ToolReady)
}

func TestCheckDownloadNeedsFingerprint(t *testing.T) {
	g := newToolEnv(t)
	for _, given := range []string{"", "  ", "abc", toolSHA()[:63], toolSHA() + "0", toolMark, "http://example.com/sums?" + toolMark} {
		_, err := g.Check(t.Context(), CheckRequest{Address: toolURL, Fingerprint: given})
		wantRefusal(t, err, "no_fingerprint", "Paste the fingerprint the publisher lists for this file.")
	}
	if g.fetches != 0 || len(g.dirNames("tmp")) != 0 || len(g.events) != 0 {
		t.Errorf("%d downloads, tmp/ %q, events %+v", g.fetches, g.dirNames("tmp"), g.events)
	}
	// As it stands on a release's page, and in capitals.
	for _, given := range []string{" " + toolSHA() + "\n", strings.ToUpper(toolSHA()), "sha256:" + toolSHA()} {
		g.checked(g.check(CheckRequest{Fingerprint: given}).Check, checkReady)
	}
}

func TestCheckDownloadNoFingerprintCode(t *testing.T) {
	g := newToolEnv(t)
	// The publisher's list.
	g.sums = func(url, file string) (string, error) {
		if url != "https://example.com/sums.txt" || file != "tool_1.2.3_linux_amd64.tar.gz" {
			t.Errorf("asked %q for %q", url, file)
		}
		return toolSHA(), nil
	}
	g.checked(g.check(CheckRequest{Fingerprint: "https://example.com/sums.txt"}).Check, checkReady)

	// What fails there is told about the list and not about the download, and
	// nothing of the address comes back.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	for _, c := range []struct {
		ref  toolstore.Refusal
		want string
	}{
		{toolstore.Refusal{Code: toolstore.CodeTooLarge, Limit: 64 << 10}, "The file at the fingerprint's address is too large (limit: 64 KB). Paste the fingerprint itself."},
		{toolstore.Refusal{Code: toolstore.CodeChecksum}, ToolSumsText},
		{toolstore.Refusal{Code: toolstore.CodeDownload}, ToolSumsText},
	} {
		g.sums = func(string, string) (string, error) { return "", &c.ref }
		_, err := g.Check(t.Context(), CheckRequest{Address: toolURL, Fingerprint: "https://example.com/sums?x=" + toolMark})
		wantRefusal(t, err, "no_fingerprint", c.want)
	}
	if _, err := g.Check(t.Context(), CheckRequest{Address: toolURL, Fingerprint: "https://10.0.0.1/" + toolMark}); refusalCode(err) != "no_fingerprint" || strings.Contains(err.Error(), toolMark) {
		t.Errorf("a list on a private address: %v", err)
	}
	if strings.Contains(logged.String(), toolMark) {
		t.Errorf("the log holds the user's address: %s", logged.String())
	}
}

func TestCheckDownloadKinds(t *testing.T) {
	g := newToolEnv(t)
	asked := 0
	g.Service.fileProbe = func(_ context.Context, a Address, _ *http.Client) bool {
		asked++
		return strings.HasSuffix(a.Raw, "/program")
	}
	for addr, code := range map[string]string{
		"https://example.com/a/tool.tar.gz": "no_fingerprint", "https://example.com/tool.TGZ": "no_fingerprint",
		"https://example.com/tool.tar.xz": "no_fingerprint", "https://example.com/tool.zip": "no_fingerprint",
		"https://github.com/o/r/releases/download/v1/tool-linux-amd64": "no_fingerprint",
		"https://github.com/o/r/releases/download/v1/tool.deb":         "no_program",
		"https://github.com/o/r/releases/download/v1/sums.txt":         "no_program",
		"https://github.com/o/r/releases/download/v1/tool.tar.bz2":     "no_program",
		"https://example.com/program":                                  "no_fingerprint",
		"https://example.com/page":                                     "not_found",
		"https://github.com/o/r/releases/tag/v1":                       "not_found",
		"https://example.com":                                          "not_found",
		"https://example.com/tool.tar.gz?x=" + toolMark:                "bad_address",
	} {
		_, err := g.Check(t.Context(), CheckRequest{Address: addr})
		if refusalCode(err) != code || strings.Contains(err.Error(), toolMark) {
			t.Errorf("%s: %v, want %s", addr, err, code)
		}
	}
	if asked != 3 {
		t.Errorf("the server was asked %d times, want only where the name says nothing", asked)
	}
	// A git repository or an MCP server at the address comes first.
	g.probeErr, g.kind = nil, KindMCP
	if res, err := g.Check(t.Context(), CheckRequest{Address: "https://example.com/tool.zip"}); err != nil || res.Kind != KindMCP {
		t.Errorf("%+v, %v", res, err)
	}
	// Without a tool store it is what it was.
	g.probeErr = errNotFound()
	g.SetTools(nil)
	_, err := g.Check(t.Context(), CheckRequest{Address: toolURL})
	wantRefusal(t, err, "not_found", "No git repository, MCP server or download answered at this address.")
}

// The question for a git repository and an MCP server is the real one here: what a
// site that only serves files answers to it must lead to the download.
func TestCheckDownloadAfterTheRealProbe(t *testing.T) {
	const program = "https://github.com/o/r/files/42/program" // only the server knows that this is a file
	for _, c := range []struct {
		name, addr string
		status     int // to all but the HEAD of a file
		asked      []string
	}{
		{"a release file", toolURL, http.StatusNotFound, []string{"GET", "POST"}},
		{"a server that refuses the method", toolURL, http.StatusMethodNotAllowed, []string{"GET", "POST"}},
		{"a server that cannot read the question", toolURL, http.StatusUnprocessableEntity, []string{"GET", "POST"}},
		{"a name that says nothing", program, http.StatusNotFound, []string{"GET", "POST", "HEAD"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newToolEnv(t)
			g.out["program"] = linuxAMD64
			var asked []string
			client, _ := probeEnvHost(t, "github.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				g.set(func() { asked = append(asked, r.Method) })
				if r.Method == http.MethodHead {
					w.Header().Set("Content-Type", "application/octet-stream")
					return
				}
				w.WriteHeader(c.status)
			}))
			g.Service.client = func(string) *http.Client { return client }
			g.Service.probe, g.Service.fileProbe = Probe, probeFile
			_, err := g.Check(t.Context(), CheckRequest{Address: c.addr})
			wantRefusal(t, err, codeNoFingerprint, ToolNoFingerprintText)
			g.set(func() {
				if !slices.Equal(asked, c.asked) {
					t.Errorf("asked %q, want %q", asked, c.asked)
				}
			})
			if g.fetches != 0 {
				t.Error("downloaded without a fingerprint")
			}
			res, err := g.Check(t.Context(), CheckRequest{Address: c.addr, Fingerprint: toolSHA()})
			if err != nil {
				t.Fatal(err)
			}
			g.checked(res.Check, checkReady)
		})
	}
}

func TestProbeFile(t *testing.T) {
	for _, c := range []struct {
		status         int
		ctype, dispose string
		want           bool
	}{
		{200, "application/octet-stream", "", true}, {200, "text/html; charset=utf-8", "", false}, {200, "text/plain", "", true},
		{200, "text/html", "attachment; filename=x", true}, {200, "application/json", "", false}, {200, "text/event-stream", "", false},
		{404, "application/octet-stream", "", false}, {302, "application/octet-stream", "", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				t.Errorf("asked with %s", r.Method)
			}
			w.Header().Set("Content-Type", c.ctype)
			if c.dispose != "" {
				w.Header().Set("Content-Disposition", c.dispose)
			}
			w.WriteHeader(c.status)
		}))
		client := srv.Client()
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		if got := probeFile(t.Context(), Address{Raw: srv.URL + "/x"}, client); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
		srv.Close()
	}
}

func TestCheckDownloadStagesAndListsPrograms(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"tool": linuxAMD64, "bin/other": linuxAMD64, "lib/no": linuxAMD64}
	id := g.check(CheckRequest{Actor: "web"}).Check
	v := g.checked(id, checkReady)
	if v.Host != "github.com" || v.File != "tool_1.2.3_linux_amd64.tar.gz" || v.Name != "tool" || v.Version != "1.2.3" ||
		v.Size != int64(len(toolBody)) || v.Fingerprint != toolSHA() || v.Published != "" || v.Recent {
		t.Errorf("%+v", v)
	}
	if want := []CheckToolProgram{{Name: "tool", Path: "tool"}, {Name: "other", Path: "bin/other"}}; !slices.Equal(v.Programs, want) {
		t.Errorf("programs %+v", v.Programs)
	}
	if len(g.dirNames("tmp")) != 1 || len(g.dirNames("store")) != 0 {
		t.Errorf("tmp/ %q, store/ %q", g.dirNames("tmp"), g.dirNames("store"))
	}
	if g.events[0].Action != toolstore.AuditCheckStarted || g.events[0].Actor != "web" || g.events[1].Action != toolstore.AuditChecked {
		t.Errorf("events %+v", g.events)
	}
	b, err := json.Marshal(CheckResult{Check: id, Kind: KindTool, Tool: v})
	if err != nil || !strings.Contains(string(b), `"kind":"tool","tool":{"state":"ready"`) {
		t.Errorf("%s, %v", b, err)
	}
}

// A file that is itself the program.
func TestCheckDownloadBareProgram(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"sops": linuxAMD64}
	res := g.check(CheckRequest{Address: "https://github.com/o/sops/releases/download/v3.13.3/sops-v3.13.3.linux.amd64"})
	if v := g.checked(res.Check, checkReady); v.Name != "sops" || v.Version != "3.13.3" || !slices.Equal(v.Programs, []CheckToolProgram{{Name: "sops", Path: "sops"}}) {
		t.Errorf("%+v", v)
	}
	es, err := g.Add(t.Context(), res.Check, AddPick{Name: "my-sops", Programs: []string{"sops"}}, "web")
	if err != nil || es[0].Tool.Files[0].Format != "bare" {
		t.Fatalf("%+v, %v", es, err)
	}
	// A Mac's or a Windows installer is refused before the download.
	_, err = g.Check(t.Context(), CheckRequest{Address: "https://github.com/o/r/releases/download/v1/tool.exe", Fingerprint: toolSHA()})
	wantRefusal(t, err, "other_system", "This program is not built for Linux. Choose the publisher's file for Linux on amd64 (also called x86_64).")
}

func TestToolNameFromFile(t *testing.T) {
	for file, want := range map[string][2]string{
		"tofu_1.13.11_linux_amd64.tar.gz": {"tofu", "tofu"}, "eksctl_Linux_arm64.tar.gz": {"eksctl", "eksctl"},
		"google-cloud-cli-595.0.0-linux-x86_64.tar.gz": {"google-cloud-cli", "google-cloud-cli"},
		"jq-linux64": {"jq", "jq"}, "k9s_Linux_amd64.tar.gz": {"k9s", "k9s"}, "kubectl": {"kubectl", "kubectl"},
		"My.Tool.zip": {"my-tool", "My.Tool"}, "_x.zip": {"", "x"}, "é": {"", "program"}, "a b-v2.zip": {"a-b", "a-b"},
		strings.Repeat("a", 70): {strings.Repeat("a", 63), strings.Repeat("a", 64)},
	} {
		if got := toolNameFromFile(file); got != want[0] {
			t.Errorf("name of %q: %q, want %q", file, got, want[0])
		}
		if got := programFromFile(file); got != want[1] {
			t.Errorf("program of %q: %q, want %q", file, got, want[1])
		}
	}
	for tag, want := range map[string]string{"v1.2.3": "1.2.3", "1.2": "1.2", "v": "v", "vault-1": "vault-1", "": "", "a\u202eb": "", strings.Repeat("1", 65): ""} {
		if got := toolVersionFromTag(tag); got != want {
			t.Errorf("version of %q: %q, want %q", tag, got, want)
		}
	}
}

func TestCheckDownloadRecentFlag(t *testing.T) {
	const day = 24 * time.Hour
	for _, c := range []struct {
		age    time.Duration // 0: not known
		recent bool
	}{{13 * day, true}, {15 * day, false}, {0, false}} {
		g := newToolEnv(t)
		want := ""
		if c.age > 0 {
			g.published = fixedNow.Add(-c.age)
			want = g.published.Format(time.RFC3339)
		}
		if v := g.checked(g.check(CheckRequest{}).Check, checkReady); v.Recent != c.recent || v.Published != want {
			t.Errorf("%v: recent %v, published %q", c.age, v.Recent, v.Published)
		}
	}
}

func TestCheckDownloadProgramsImageHas(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"git": linuxAMD64, "tool": linuxAMD64}
	v := g.checked(g.check(CheckRequest{}).Check, checkReady)
	if want := []CheckToolProgram{{Name: "git", Path: "git", BoxHas: true}, {Name: "tool", Path: "tool"}}; !slices.Equal(v.Programs, want) {
		t.Errorf("programs %+v", v.Programs)
	}
}

func TestCheckDownloadOtherArchRefused(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"tool": linuxARM64}
	v := g.checked(g.check(CheckRequest{}).Check, checkRefused)
	if v.Code != "other_arch" || v.Text != "This program is built for another kind of processor. Choose the publisher's file for Linux on amd64 (also called x86_64)." {
		t.Errorf("%+v", v)
	}
	if n := append(g.dirNames("tmp"), g.dirNames("store")...); len(n) != 0 {
		t.Errorf("left %q", n)
	}
	g = newToolEnv(t)
	g.arch = toolstore.ArchARM64
	if v := g.checked(g.check(CheckRequest{}).Check, checkRefused); !strings.HasSuffix(v.Text, "for Linux on arm64.") {
		t.Errorf("%+v", v)
	}
}

func TestCheckDownloadMachORefused(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"tool": macProgram}
	v := g.checked(g.check(CheckRequest{}).Check, checkRefused)
	if v.Code != "other_system" || v.Text != "This program is not built for Linux. Choose the publisher's file for Linux on amd64 (also called x86_64)." {
		t.Errorf("%+v", v)
	}
	if n := append(g.dirNames("tmp"), g.dirNames("store")...); len(n) != 0 {
		t.Errorf("left %q", n)
	}
}

func TestCheckDownloadMixedArchive(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"mac": macProgram, "tool": linuxAMD64, "arm": linuxARM64}
	id := g.check(CheckRequest{}).Check
	v := g.checked(id, checkReady)
	want := []CheckToolProgram{
		{Name: "arm", Path: "arm", Refuse: "other_arch", RefuseText: "arm will not run in a box: it is built for another kind of processor."},
		{Name: "mac", Path: "mac", Refuse: "other_system", RefuseText: "mac will not run in a box: it is not built for Linux."},
		{Name: "tool", Path: "tool"}}
	if !slices.Equal(v.Programs, want) {
		t.Errorf("programs %+v", v.Programs)
	}
	_, err := g.Add(t.Context(), id, AddPick{Name: "mine", Programs: []string{"tool", "mac"}}, "web")
	wantRefusal(t, err, "other_system", "mac will not run in a box: it is not built for Linux.")
	if _, err := g.Add(t.Context(), id, AddPick{Name: "mine", Programs: []string{"tool"}}, "web"); err != nil {
		t.Errorf("the one that runs: %v", err)
	}
}

func TestCheckDownloadUnknownInterpreterIsAFact(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"tool": "#!/usr/bin/env ruby\n"}
	id := g.check(CheckRequest{}).Check
	if v := g.checked(id, checkReady); v.Programs[0].Needs != "ruby" || v.Programs[0].Refuse != "" {
		t.Errorf("%+v", v.Programs)
	}
	if _, err := g.Add(t.Context(), id, AddPick{Name: "mine", Programs: []string{"tool"}}, "web"); err != nil {
		t.Error(err)
	}
}

func TestCheckDownloadInterpreterInTree(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"tool": "#!/usr/bin/env myrun\n", "myrun": linuxAMD64}
	if v := g.checked(g.check(CheckRequest{}).Check, checkReady); v.Programs[0].Needs != "" || v.Programs[1].Needs != "" {
		t.Errorf("%+v", v.Programs)
	}
}

func TestCheckDownloadAnswersAtOnce(t *testing.T) {
	g := newToolEnv(t)
	g.block = make(chan struct{})
	id := g.check(CheckRequest{}).Check // it answers while the download stands still
	if res, err := g.CheckState(id); err != nil || res.Tool.State != checkWorking {
		t.Errorf("%+v, %v", res.Tool, err)
	}
	close(g.block)
	if v := g.checked(id, checkReady); len(v.Programs) != 1 {
		t.Errorf("%+v", v)
	}
}

func TestCheckDownloadOutlivesTheRequest(t *testing.T) {
	g := newToolEnv(t)
	g.block = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	res, err := g.Check(ctx, CheckRequest{Address: toolURL, Fingerprint: toolSHA()})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	close(g.block)
	g.checked(res.Check, checkReady)
}

func TestCheckStateProgress(t *testing.T) {
	g := newToolEnv(t)
	g.block, g.progress = make(chan struct{}), [2]int64{3, 12}
	id := g.check(CheckRequest{}).Check
	g.eventually("progress", func() bool {
		res, err := g.CheckState(id)
		return err == nil && res.Tool.State == checkWorking && res.Tool.Done == 3 && res.Tool.Total == 12
	})
	close(g.block)
	g.checked(id, checkReady)
	if _, err := g.CheckState("nope"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("an unknown check: %v", err)
	}
}

func TestCheckDownloadCancel(t *testing.T) {
	g := newToolEnv(t)
	g.block = make(chan struct{})
	id := g.check(CheckRequest{}).Check
	if err := g.CancelCheck(id); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CheckState(id); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("a cancelled check: %v", err)
	}
	g.eventually("the job is cancelled", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.events) == 2 && g.events[1].Action == toolstore.AuditCheckCancelled
	})
	// One that is done goes with its files.
	g.set(func() { g.block = nil })
	id = g.ready()
	if err := g.CancelCheck(id); err != nil {
		t.Fatal(err)
	}
	g.eventually("tmp/ is empty", func() bool { return len(g.dirNames("tmp")) == 0 })
	if err := g.CancelCheck(id); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("twice: %v", err)
	}
}

func TestCheckDownloadExpires(t *testing.T) {
	g := newToolEnv(t)
	g.block = make(chan struct{})
	id := g.check(CheckRequest{}).Check
	// Longer than a check lives: the time starts at its end.
	g.advance(checkTTL + time.Minute)
	g.Sweep()
	close(g.block)
	g.checked(id, checkReady)
	g.advance(checkTTL)
	g.Sweep()
	g.checked(id, checkReady)
	g.advance(time.Second)
	if _, err := g.CheckState(id); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("after 15 minutes: %v", err)
	}
	g.eventually("tmp/ is empty", func() bool { return len(g.dirNames("tmp")) == 0 })
	// The sweep finds one that nobody asks about.
	g.ready()
	g.advance(checkTTL + time.Second)
	g.Sweep()
	g.eventually("tmp/ is empty", func() bool { return len(g.dirNames("tmp")) == 0 })
}

func TestCheckDownloadRefusedIsKept(t *testing.T) {
	g := newToolEnv(t)
	id := g.check(CheckRequest{Fingerprint: strings.Repeat("ab", 32)}).Check
	const words = "The downloaded file does not match the fingerprint. CuliBox kept nothing."
	for range 2 { // at its end, and 15 minutes later
		if v := g.checked(id, checkRefused); v.Code != "checksum" || v.Text != words {
			t.Errorf("%+v", v)
		}
		if got, ok := g.RunningCheck(); ok {
			t.Errorf("a refused check is offered again: %+v", got)
		}
		_, err := g.Add(t.Context(), id, AddPick{Name: "mine", Programs: []string{"tool"}}, "web")
		wantRefusal(t, err, "checksum", words)
		if g.now().Equal(fixedNow) {
			g.advance(checkTTL)
		}
	}
	g.advance(time.Second)
	if _, err := g.CheckState(id); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("after 15 minutes: %v", err)
	}
}

func TestCheckDownloadHoldsNoCheckPlace(t *testing.T) {
	g := newToolEnv(t)
	g.block = make(chan struct{})
	defer close(g.block)
	for range maxChecksInFlight + 1 {
		g.check(CheckRequest{})
	}
	g.probeErr, g.kind = nil, KindMCP
	if _, err := g.Check(t.Context(), CheckRequest{Address: "https://mcp.example.com/mcp"}); err != nil {
		t.Errorf("another check: %v", err)
	}
}

func TestWorkingCheckIsNotDropped(t *testing.T) {
	g := newToolEnv(t)
	g.block = make(chan struct{})
	id := g.check(CheckRequest{}).Check
	mcp := func() string {
		g.advance(time.Second)
		g.probeErr, g.kind = nil, KindMCP
		defer func() { g.probeErr = errNotFound() }()
		res, err := g.Check(t.Context(), CheckRequest{Address: "https://mcp.example.com/mcp"})
		if err != nil {
			t.Fatal(err)
		}
		return res.Check
	}
	for range maxChecks + 2 {
		mcp()
	}
	if _, err := g.CheckState(id); err != nil {
		t.Errorf("the working check: %v", err)
	}
	// And as many of them as can work take no room from the others.
	for range 8 {
		g.check(CheckRequest{})
	}
	last := mcp()
	if _, err := g.Add(t.Context(), last, AddPick{Name: "kb"}, "web"); err != nil {
		t.Errorf("a check made meanwhile: %v", err)
	}
	_, err := g.Check(t.Context(), CheckRequest{Address: toolURL, Fingerprint: toolSHA()})
	wantRefusal(t, err, "busy", ToolQueueText)
	close(g.block)
	g.checked(id, checkReady)
}

func TestRunningCheck(t *testing.T) {
	g := newToolEnv(t)
	if _, ok := g.RunningCheck(); ok {
		t.Error("a check out of nothing")
	}
	g.block = make(chan struct{})
	id := g.check(CheckRequest{}).Check
	want := RunningCheck{ID: id, Address: toolURL}
	if got, ok := g.RunningCheck(); !ok || got != want {
		t.Errorf("while it works: %+v", got)
	}
	close(g.block)
	g.checked(id, checkReady)
	if got, ok := g.RunningCheck(); !ok || got != want {
		t.Errorf("while it waits to be added: %+v", got)
	}
	if _, err := g.Add(t.Context(), id, AddPick{Name: "mine", Programs: []string{"tool"}}, "web"); err != nil {
		t.Fatal(err)
	}
	if got, ok := g.RunningCheck(); ok {
		t.Errorf("after it was added: %+v", got)
	}
}

func TestAddToolPlacesThenWrites(t *testing.T) {
	g := newToolEnv(t)
	g.published = fixedNow.Add(-time.Hour)
	id := g.ready()
	es, err := g.Add(t.Context(), id, AddPick{Name: "mine", Version: "1.2.3", Programs: []string{"tool"}}, "web")
	if err != nil {
		t.Fatal(err)
	}
	e := es[0]
	want := ToolSpec{Version: "1.2.3", Programs: []ToolProgram{{"tool", "tool"}}, Published: g.published,
		Files: []ToolFile{{Arch: "amd64", URL: toolURL, SHA256: toolSHA(), Size: int64(len(toolBody)), Format: "tar.gz"}}}
	if got := *e.Tool; got.Version != want.Version || !slices.Equal(got.Programs, want.Programs) || !slices.Equal(got.Files, want.Files) || !got.Published.Equal(want.Published) {
		t.Errorf("spec %+v", got)
	}
	if v := g.ToolStates()["mine"]; v != (ToolState{State: ToolReady, Installed: "1.2.3"}) {
		t.Errorf("state %+v", v)
	}
	if !slices.Equal(g.rows, []string{"created tool/mine"}) || g.fetches != 1 || len(g.dirNames("tmp")) != 0 {
		t.Errorf("rows %q, %d downloads, tmp/ %q", g.rows, g.fetches, g.dirNames("tmp"))
	}
	if _, err := g.Add(t.Context(), id, AddPick{Name: "again", Programs: []string{"tool"}}, "web"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("a check that was added: %v", err)
	}

	// The entry cannot be written: the version goes again.
	g.set(func() { g.auditErr = errors.New("no audit") })
	if _, err := g.add("other", "tool"); err == nil {
		t.Fatal("added without its audit row")
	}
	if got := g.dirNames("store/amd64"); !slices.Equal(got, []string{"mine"}) {
		t.Errorf("store/ holds %q", got)
	}
	if known, err := g.tools.Store.Entries(); err != nil || !slices.Equal(known, []string{"mine"}) {
		t.Errorf("the store knows %q, %v", known, err)
	}
}

func TestAddToolVersion(t *testing.T) {
	g := newToolEnv(t)
	for given, want := range map[string]string{" 2.0 beta ": "2.0 beta", "": toolSHA()[:7]} {
		id := g.ready()
		name := "n" + fmt.Sprint(len(given))
		_, err := g.Add(t.Context(), id, AddPick{Name: name, Version: given, Programs: []string{"tool"}}, "web")
		if err != nil {
			t.Fatal(err)
		}
		if e, _ := g.svcEnv.st.Get(KindTool, name); e.Tool.Version != want {
			t.Errorf("version %q, want %q", e.Tool.Version, want)
		}
	}
	id := g.ready()
	for _, bad := range []string{strings.Repeat("1", 65), "a\u202eb"} {
		_, err := g.Add(t.Context(), id, AddPick{Name: "mine", Version: bad, Programs: []string{"tool"}}, "web")
		wantRefusal(t, err, "bad_version", ToolBadVersionText)
	}
}

func TestAddToolReservedNames(t *testing.T) {
	g := newToolEnv(t)
	id := g.ready()
	add := func(name string, programs ...string) error {
		_, err := g.Add(t.Context(), id, AddPick{Name: name, Programs: programs}, "web")
		return err
	}
	wantRefusal(t, add("eksctl", "tool"), "name_reserved", "eksctl is a name CuliBox uses. Choose another.")
	wantRefusal(t, add("Bad Name", "tool"), "bad_name", BadNameText)
	wantRefusal(t, add("mine"), "no_program", ToolNothingPickedText)
	wantRefusal(t, add("mine", "nope"), "no_program", ToolNotInCheckText)
	if err := add("mine", "tool", "tool"); err != nil {
		t.Fatal(err)
	}
	id = g.ready()
	wantRefusal(t, add("mine", "tool"), "name_taken", "The library already has an entry named mine.")
	// Only for tools: an MCP server of that name stays possible.
	if err := g.mcpNameErr("eksctl"); err != nil {
		t.Errorf("an MCP server: %v", err)
	}
}

// The program's path keeps the archive's own folder, also when the entry installs it
// again.
func TestAddToolPackedInOneFolder(t *testing.T) {
	g := newToolEnv(t)
	folder := strings.Repeat("d", 255)
	g.out = map[string]string{folder + "/helm": linuxAMD64, folder + "/bin/other": macProgram}
	id := g.check(CheckRequest{}).Check
	v := g.checked(id, checkReady)
	if len(v.Programs) != 2 || v.Programs[0].Name != "helm" || v.Programs[0].Refuse != "" || v.Programs[1].Refuse != "other_system" || len(v.Programs[0].Path) > maxShownPath+8 {
		t.Errorf("programs %+v", v.Programs)
	}
	es, err := g.Add(t.Context(), id, AddPick{Name: "helm", Version: "3.1", Programs: []string{"helm"}}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if want := []ToolProgram{{"helm", folder + "/helm"}}; !slices.Equal(es[0].Tool.Programs, want) {
		t.Errorf("programs %+v", es[0].Tool.Programs)
	}
	if err := g.tools.Store.Uninstall("helm", nil); err != nil {
		t.Fatal(err)
	}
	g.install("helm")
	st, _ := g.tools.Store.State()
	at := filepath.Join(g.dir, "store/amd64/helm", st.Current["helm"]["amd64"], "bin/helm")
	if b, err := os.ReadFile(at); err != nil || string(b) != linuxAMD64 {
		t.Errorf("through bin/: %d bytes, %v", len(b), err)
	}

	// With anything beside the folder it is not looked into.
	g.set(func() { g.out = map[string]string{"READ ME": "#", "d/tool": linuxAMD64} })
	if v := g.checked(g.check(CheckRequest{}).Check, checkRefused); v.Code != "no_program" || v.Text != "No program was found in this download." {
		t.Errorf("%+v", v)
	}
}

func TestAddToolUntickedProgramsAreNotLinked(t *testing.T) {
	g := newToolEnv(t)
	g.out = map[string]string{"tool": linuxAMD64, "bin/other": linuxAMD64}
	e, err := g.add("mine", "other")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.Tool.Programs, []ToolProgram{{"other", "bin/other"}}) {
		t.Errorf("programs %+v", e.Tool.Programs)
	}
	st, _ := g.tools.Store.State()
	if got := g.dirNames("store/amd64/mine/" + st.Current["mine"]["amd64"] + "/bin"); !slices.Equal(got, []string{"other"}) {
		t.Errorf("bin/ holds %q", got)
	}
}

// An add behind a long install gives up with its request, and the check stays.
func TestAddToolWaitsNoLongerThanItsRequest(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	id := g.ready()
	g.set(func() { g.block = make(chan struct{}) })
	if err := g.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := g.Add(ctx, id, AddPick{Name: "mine", Programs: []string{"tool"}}, "web")
	wantRefusal(t, err, "busy", ToolWaitText)
	close(g.block)
	g.waitState("shiptool", ToolReady)
	if _, err := g.Add(t.Context(), id, AddPick{Name: "mine", Programs: []string{"tool"}}, "web"); err != nil {
		t.Errorf("again: %v", err)
	}
}

func TestInstallShippedIsAClick(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	// A project that ticks it, and a session that asks for it, start nothing.
	picks := []config.LibraryPick{{Kind: config.LibraryKindTool, Name: "shiptool"}}
	Resolve(g.svcEnv.st.List(), picks, nil, nil, "", ResolveEnv{})
	if v := g.ToolStates()["shiptool"]; v != (ToolState{State: ToolNotInstalled}) || g.fetches != 0 || len(g.events) != 0 {
		t.Errorf("state %+v, %d downloads, events %+v", v, g.fetches, g.events)
	}
	g.set(func() { g.block = make(chan struct{}) })
	for range 2 { // a second click changes nothing
		if err := g.InstallTool("shiptool", "web"); err != nil {
			t.Fatal(err)
		}
	}
	if v := g.ToolStates()["shiptool"]; v.State != ToolInstalling {
		t.Errorf("state %+v", v)
	}
	close(g.block)
	if v := g.waitState("shiptool", ToolReady); v.Installed != "1.2.3" {
		t.Errorf("%+v", v)
	}
	if err := g.InstallTool("shiptool", "web"); err != nil || len(g.tools.active("shiptool")) != 0 || g.fetches != 1 {
		t.Errorf("%v, jobs %q, %d downloads", err, g.tools.active("shiptool"), g.fetches)
	}
	if e := g.events[0]; e.Actor != "web" || e.Entry != "shiptool" || e.Vid != "1.2.3" {
		t.Errorf("event %+v", e)
	}
	if err := g.InstallTool("nope", "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such tool: %v", err)
	}
}

// A new CuliBox pins a new version. The old one stays in use until a click, and is
// named.
func TestInstallAfterThePinChanged(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	e := &shipped[len(shipped)-1]
	installed := e.Tool
	e.Tool = &ToolSpec{Version: "1.3", Programs: e.Tool.Programs, Files: slices.Clone(e.Tool.Files)}
	for i := range e.Tool.Files {
		e.Tool.Files[i].SHA256 = strings.Repeat("cd", 32)
	}
	if v := g.ToolStates()["shiptool"]; v != (ToolState{State: ToolReady, Installed: "1.2.3"}) {
		t.Errorf("%+v", v)
	}
	if err := g.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	g.eventually("the new file is fetched", func() bool {
		st, err := g.tools.Store.State()
		return err == nil && st.Failed["shiptool"]["amd64"].Code == toolstore.CodeChecksum
	})
	// The old version works, and the row says that the new one did not install.
	old := ToolState{State: ToolReady, Installed: "1.2.3"}
	failed := ToolState{State: ToolReady, Installed: "1.2.3", FailedCode: toolstore.CodeChecksum, FailedText: ToolMismatchText}
	if v := g.waitState("shiptool", ToolReady); v != failed {
		t.Errorf("after a failed update: %+v", v)
	}
	// A CuliBox that pins what is installed has nothing that failed.
	pinned := e.Tool
	e.Tool = installed
	if v := g.ToolStates()["shiptool"]; v != old {
		t.Errorf("with the installed version pinned again: %+v", v)
	}
	e.Tool = pinned

	// What the user stopped has not failed.
	g.set(func() { g.block = make(chan struct{}) })
	if err := g.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.ToolStates()["shiptool"]; v != (ToolState{State: ToolInstalling, Installed: "1.2.3"}) {
		t.Errorf("installing again: %+v", v)
	}
	if err := g.CancelTool("shiptool"); err != nil {
		t.Fatal(err)
	}
	if v := g.waitState("shiptool", ToolReady); v != old {
		t.Errorf("after a cancel: %+v", v)
	}
	g.set(func() { g.block = nil })

	// An install that works clears it.
	if err := g.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	g.eventually("it fails again", func() bool { return g.ToolStates()["shiptool"] == failed })
	g.set(func() { g.anySHA = true }) // the publisher's file is the pinned one now
	if err := g.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	g.eventually("the new version is there", func() bool {
		return g.ToolStates()["shiptool"] == ToolState{State: ToolReady, Installed: "1.3"}
	})
}

func TestToolStates(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	e := goodTool()
	e.Files = slices.DeleteFunc(e.Files, func(f ToolFile) bool { return f.Arch == "amd64" })
	if len(e.Files) == 0 {
		t.Fatal("goodTool has no arm64 file")
	}
	if err := g.svcEnv.st.Add(Entry{Name: "armonly", Kind: KindTool, Source: Source{Type: SourceRelease}, Tool: &e}, "", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.ToolStates()["armonly"]; v != (ToolState{State: ToolNoArch}) {
		t.Errorf("%+v", v)
	}
	wantRefusal(t, g.InstallTool("armonly", "web"), "no_arch", "Not available for this computer's processor.")

	g.set(func() { g.fetchErr = &toolstore.Refusal{Code: toolstore.CodeDownload} })
	if err := g.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.waitState("shiptool", ToolFailed); v.FailedCode != "download" || v.FailedText != "CuliBox could not download this file. Try again." {
		t.Errorf("%+v", v)
	}
	lines, err := g.ToolLog("shiptool")
	if err != nil || len(lines) == 0 || !strings.HasPrefix(lines[0], "Downloading github.com") {
		t.Errorf("log %q, %v", lines, err)
	}
	if _, err := g.ToolLog("armonly"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no log: %v", err)
	}

	// Docker does not answer: the list does not fail and nothing starts.
	g.set(func() { g.archErr = errors.New("no docker") })
	if v := g.ToolStates()["shiptool"]; v.State != ToolFailed {
		t.Errorf("%+v", v)
	}
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	wantRefusal(t, g.InstallTool("shiptool", "web"), "container", ToolFailedText)
}

// With docker stopped or the box image missing, a click says which and what to do,
// and the list, which is asked for again and again, does not ask why.
func TestToolsSayWhyDockerCannotBeUsed(t *testing.T) {
	const why = "Docker is not running. Start it."
	g := newToolEnv(t)
	g.ship("shiptool")
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	asked, then := 0, func() {}
	g.tools.Runner.Blocked = func(ctx context.Context) string {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("asked without an end")
		}
		asked++
		then()
		return why
	}
	g.set(func() { g.archErr = errors.New("no docker") })
	g.ToolStates()
	if asked != 0 {
		t.Errorf("the list asked %d times", asked)
	}
	wantRefusal(t, g.InstallTool("shiptool", "web"), "box_unavailable", why)
	_, err := g.Check(t.Context(), CheckRequest{Address: toolURL, Fingerprint: toolSHA()})
	wantRefusal(t, err, "box_unavailable", why)
	if v := g.ToolStates()["shiptool"]; asked != 2 || v.State != ToolNotInstalled {
		t.Errorf("asked %d times, %+v", asked, v)
	}
	// To ask can be what helps: an image of an older CuliBox gets its new name.
	g.tools.Runner.Blocked = func(context.Context) string { g.set(func() { g.archErr = nil }); return "" }
	g.set(func() { g.archErr = errors.New("no such image") })
	// The list asked while docker was away and shows this machine's processor until it
	// asks again. The image here is for amd64, so on arm64 that is another one.
	g.advance(toolArchTime)
	g.install("shiptool")

	// A docker that does not answer is not asked the same again: the click has waited.
	for _, c := range []struct{ blocked, want string }{{"", "Docker did not answer. Try again."}, {why, why}} {
		g.tools.Runner.Blocked = func(context.Context) string { return c.blocked }
		g.set(func() { g.archAsks, g.archErr = 0, fmt.Errorf("docker: %w", context.DeadlineExceeded) })
		wantRefusal(t, g.InstallTool("shiptool", "web"), "box_unavailable", c.want)
		g.set(func() {
			if g.archAsks != 1 {
				t.Errorf("docker was asked %d times", g.archAsks)
			}
		})
	}

	// A job that docker stops later keeps the words.
	g2 := newToolEnv(t)
	g2.ship("shiptool")
	g2.tools.Runner.Blocked = func(context.Context) string { return why }
	g2.tools.Runner.Exec = func(_ context.Context, argv, _ []string, _ io.Reader, _, _ io.Writer) error {
		if argv[1] == "run" {
			return errors.New("exit status 125")
		}
		return nil
	}
	if err := g2.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g2.waitState("shiptool", ToolFailed); v.FailedCode != "box_unavailable" || v.FailedText != "The last install failed: "+why {
		t.Errorf("%+v", v)
	}
	if v := g2.checked(g2.check(CheckRequest{}).Check, checkRefused); v.Code != "box_unavailable" || v.Text != why {
		t.Errorf("%+v", v)
	}
}

// What was wrong at the time of an install can be right again when its line is read, so
// the line says that it is about the install, and says so once.
func TestFailedToolSaysWhen(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	const docker = "Docker is not running. Start it."
	entries, arch := g.svcEnv.st.List(), toolstore.ArchAMD64
	e := entries[slices.IndexFunc(entries, func(e Entry) bool { return e.Name == "mytool" })]
	newer := e
	spec := *e.Tool
	spec.Files = slices.Clone(spec.Files)
	spec.Files[0].SHA256 = strings.Repeat("b", 64)
	newer.Tool = &spec
	for _, c := range []struct {
		f    toolstore.Failure
		want string
		why  string
	}{
		{toolstore.Failure{Code: toolstore.CodeBoxUnavailable, Text: docker}, "The last install failed: " + docker, docker},
		{toolstore.Failure{Code: toolstore.CodeDisk}, "The last install failed: " + ToolDiskText, ToolDiskText},
		{toolstore.Failure{Code: toolstore.CodeStoreFull}, "The last install failed: The tool store is full (limit: 20 GB). Uninstall or remove a tool you do not use.",
			"The tool store is full (limit: 20 GB). Uninstall or remove a tool you do not use."},
		{toolstore.Failure{Code: toolstore.CodeDownload}, ToolDownloadText, ToolDownloadText},
	} {
		st, err := g.tools.Store.State()
		if err != nil {
			t.Fatal(err)
		}
		st.Failed = map[string]map[toolstore.Arch]toolstore.Failure{"mytool": {arch: c.f}}
		// An update did not work and the older version still does.
		if _, v := g.tools.standing(st, nil, newer, arch); v.State != ToolReady || v.FailedCode != c.f.Code || v.FailedText != c.want {
			t.Errorf("%s: an update: %+v", c.f.Code, v)
		}
		st.Current = nil
		_, v := g.tools.standing(st, nil, e, arch)
		if v.State != ToolFailed || v.FailedText != c.want {
			t.Errorf("%s: an install: %+v", c.f.Code, v)
		}
		wantRefusal(t, g.tools.notReady("mytool", v), ToolFailed, "The last install of mytool failed. "+c.why)
	}
}

func TestCancelRunningJob(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.set(func() { g.block = make(chan struct{}) })
	if err := g.InstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	if err := g.CancelTool("shiptool"); err != nil {
		t.Fatal(err)
	}
	// What the user stopped has not failed.
	g.waitState("shiptool", ToolNotInstalled)
	if err := g.CancelTool("shiptool"); err != nil {
		t.Errorf("nothing to cancel: %v", err)
	}
	if got := g.dirNames("tmp"); len(got) != 0 {
		t.Errorf("tmp/ holds %q", got)
	}
}

func TestRemoveCancelsAndSweeps(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	// Its files are lost, and it is being installed again.
	if err := g.tools.Store.Uninstall("mine", nil); err != nil {
		t.Fatal(err)
	}
	g.set(func() { g.block = make(chan struct{}) })
	if err := g.InstallTool("mine", "web"); err != nil {
		t.Fatal(err)
	}
	if err := g.Remove(KindTool, "mine", "web"); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.svcEnv.st.Get(KindTool, "mine"); ok {
		t.Error("the entry is there")
	}
	if known, err := g.tools.Store.Entries(); err != nil || len(known) != 0 || len(g.dirNames("tmp")) != 0 || len(g.dirNames("logs/amd64")) != 0 {
		t.Errorf("the store knows %q (%v), tmp/ %q, logs %q", known, err, g.dirNames("tmp"), g.dirNames("logs/amd64"))
	}
	// Any other kind goes the old way.
	if err := g.svcEnv.st.Add(mcpEntry("kb"), "", "web"); err != nil {
		t.Fatal(err)
	}
	if err := g.Remove(KindMCP, "kb", "web"); err != nil {
		t.Error(err)
	}
}

func TestUninstallRemovesEveryVersion(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	g.set(func() { g.arch, g.out = toolstore.ArchARM64, map[string]string{"tool": linuxARM64} })
	g.advance(2 * toolArchTime) // the list asks for the processor again
	g.eventually("the new processor is known", func() bool { return g.ToolStates()["shiptool"].State == ToolNotInstalled })
	g.install("shiptool")
	if a, b := g.dirNames("store/amd64/shiptool"), g.dirNames("store/arm64/shiptool"); len(a) != 1 || len(b) != 1 {
		t.Fatalf("installed %q and %q", a, b)
	}
	if err := g.UninstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	if known, err := g.tools.Store.Entries(); err != nil || len(known) != 0 {
		t.Errorf("the store knows %q, %v", known, err)
	}
	if n := append(g.dirNames("logs/amd64"), g.dirNames("logs/arm64")...); len(n) != 0 {
		t.Errorf("logs of %q", n)
	}
	if v, ok := g.ToolStates()["shiptool"]; !ok || v != (ToolState{State: ToolNotInstalled}) {
		t.Errorf("state %+v, listed %v", v, ok)
	}
	if !slices.Equal(g.rows, []string{"uninstalled tool/shiptool"}) {
		t.Errorf("rows %q", g.rows)
	}
	// Nothing left to uninstall: no row either.
	if err := g.UninstallTool("shiptool", "web"); err != nil || len(g.rows) != 1 {
		t.Errorf("%v, rows %q", err, g.rows)
	}
}

func TestUninstallRefusedWhileInstalling(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.ship("later")
	g.set(func() { g.block = make(chan struct{}) })
	for _, n := range []string{"shiptool", "later"} { // one runs, one waits
		if err := g.InstallTool(n, "web"); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"shiptool", "later"} {
		wantRefusal(t, g.UninstallTool(n, "web"), "installing", n+" is installing. Cancel the install first.")
	}
	if len(g.rows) != 0 {
		t.Errorf("rows %q", g.rows)
	}
	close(g.block)
	g.waitState("shiptool", ToolReady)
	g.waitState("later", ToolReady)
}

func TestUninstallAuditFailureChangesNothing(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	g.set(func() { g.auditErr = errors.New("no audit") })
	if err := g.UninstallTool("shiptool", "web"); err == nil {
		t.Error("uninstalled without its audit row")
	}
	g.waitState("shiptool", ToolReady)
}

func TestUninstallKeepsAHeldVersion(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	held := map[string]bool{"amd64/shiptool/1.2.3": true}
	g.tools.Keep = func(arch, entry, vid string) bool { return held[arch+"/"+entry+"/"+vid] }
	release := g.tools.Store.Hold("amd64", "shiptool", "1.2.3")
	if err := g.UninstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	if v := g.ToolStates()["shiptool"]; v.State != ToolNotInstalled {
		t.Errorf("state %+v", v)
	}
	release()
	for _, want := range []int{1, 0} { // what keep names stays, then nothing does
		if err := g.SweepTools(); err != nil {
			t.Fatal(err)
		}
		if got := g.dirNames("store/amd64/shiptool"); len(got) != want {
			t.Errorf("left %q, want %d", got, want)
		}
		clear(held)
	}
}

func TestInstallAfterUninstallTakesANewVid(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	release := g.tools.Store.Hold("amd64", "shiptool", "1.2.3")
	defer release()
	if err := g.UninstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	g.install("shiptool")
	if got := g.dirNames("store/amd64/shiptool"); !slices.Equal(got, []string{"1.2.3", "1.2.3-2"}) {
		t.Errorf("versions %q", got)
	}
	if v := g.ToolStates()["shiptool"]; v.Installed != "1.2.3" {
		t.Errorf("shown as %+v", v)
	}
}

func TestUninstallAddedToolRefused(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, g.UninstallTool("mine", "web"), "not_shipped", ToolRemoveInsteadText)
	if v := g.ToolStates()["mine"]; v.State != ToolReady {
		t.Errorf("%+v", v)
	}
}

// CuliBox can stop between placing a tool's files and writing its entry.
func TestSweepToolsRemovesWhatNoEntryNames(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	if err := g.svcEnv.st.Add(mcpEntry("plain"), "", "web"); err != nil { // so there is a list
		t.Fatal(err)
	}
	old := shipped
	shipped = shipped[:len(shipped)-1]
	defer func() { shipped = old }()
	release, err := g.claimTool("shiptool")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.SweepTools(); err != nil || len(g.dirNames("store/amd64")) != 1 {
		t.Errorf("one that is being added: %v, store %q", err, g.dirNames("store/amd64"))
	}
	release()
	// A box still mounts it: the name goes now, the files later, and that is said once.
	vid, mounted := "1.2.3", true
	g.tools.Keep = func(string, string, string) bool { return mounted }
	said := g.sweepLog()
	if err := g.SweepTools(); err != nil || !slices.Equal(g.dirNames("store/amd64/shiptool"), []string{vid}) {
		t.Errorf("one a box mounts: %v, store %q", err, g.dirNames("store/amd64/shiptool"))
	}
	mounted = false
	if err := g.SweepTools(); err != nil || len(g.dirNames("store/amd64/shiptool")) != 0 {
		t.Errorf("%v, store %q", err, g.dirNames("store/amd64/shiptool"))
	}
	if want := "library: removing the files of the tool \"shiptool\": the Library has no tool of that name\n"; said.String() != want {
		t.Errorf("said %q, want %q", said, want)
	}
}

// sweepLog is what the log says from now on.
func (g *toolEnv) sweepLog() *bytes.Buffer {
	var b bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&b)
	log.SetFlags(0)
	g.t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	return &b
}

// Without library.json nobody knows which tools were added: it can be moved aside
// for a repair and come back.
func TestSweepToolsKeepsAllWhileThereIsNoList(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(g.lib, FileName)
	aside := filepath.Join(t.TempDir(), FileName)
	if err := os.Rename(file, aside); err != nil {
		t.Fatal(err)
	}
	st, err := Open(g.svcEnv.st.data, nil, g.now)
	if err != nil || st.LoadErr() != nil {
		t.Fatalf("%v, load error %v", err, st.LoadErr())
	}
	g.Service.st = st
	said := g.sweepLog()
	kept := func(when string) {
		t.Helper()
		for range 2 {
			if err := g.SweepTools(); err != nil || len(g.dirNames("store/amd64/mine")) != 1 {
				t.Errorf("%s: %v, store %q", when, err, g.dirNames("store/amd64/mine"))
			}
		}
	}
	kept("without the file")
	// It is back, but this run has not read it.
	if err := os.Rename(aside, file); err != nil {
		t.Fatal(err)
	}
	kept("with the file back")
	if want := "library: keeping the files of tools the Library does not name: library.json was not there to read\n"; said.String() != want {
		t.Errorf("said %q, want %q", said, want)
	}
	// A download is refused before its check is used up.
	id := g.ready()
	g.set(func() { g.order = nil })
	if _, err := g.Add(t.Context(), id, AddPick{Name: "other", Programs: []string{"tool"}}, "web"); !errors.Is(err, ErrListNotRead) || len(g.order) != 0 {
		t.Errorf("an add: %v, rows %q", err, g.order)
	}
	// The next write makes it a list again.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	said.Reset()
	if err := st.Add(mcpEntry("plain"), "", "web"); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepTools(); err != nil || len(g.dirNames("store/amd64/mine")) != 0 {
		t.Errorf("after a write: %v, store %q", err, g.dirNames("store/amd64/mine"))
	}
	if !strings.Contains(said.String(), `"mine"`) {
		t.Errorf("said %q", said)
	}
}

// The file can go while CuliBox runs, too. With nothing to keep, as on a new
// computer, there is nothing to say.
func TestSweepToolsWhenTheListGoesAway(t *testing.T) {
	g := newToolEnv(t)
	said := g.sweepLog()
	if err := g.SweepTools(); err != nil || said.Len() != 0 {
		t.Errorf("a new computer: %v, said %q", err, said)
	}
	g.ship("shiptool")
	g.install("shiptool")
	if err := g.SweepTools(); err != nil || said.Len() != 0 {
		t.Errorf("a shipped tool: %v, said %q", err, said)
	}
	if err := g.svcEnv.st.Add(mcpEntry("plain"), "", "web"); err != nil {
		t.Fatal(err)
	}
	old := shipped
	shipped = shipped[:len(shipped)-1]
	defer func() { shipped = old }()
	if err := os.Remove(filepath.Join(g.lib, FileName)); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepTools(); err != nil || len(g.dirNames("store/amd64/shiptool")) != 1 || said.Len() == 0 {
		t.Errorf("%v, store %q, said %q", err, g.dirNames("store/amd64/shiptool"), said)
	}
}

// A file that cannot be read may name the tools.
func TestSweepToolsKeepsAllWhenTheLibraryIsDamaged(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.lib, FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(g.svcEnv.st.data, nil, g.now)
	if err != nil || st.LoadErr() == nil {
		t.Fatalf("%v, load error %v", err, st.LoadErr())
	}
	g.Service.st = st
	if err := g.SweepTools(); err != nil || len(g.dirNames("store/amd64/mine")) != 1 {
		t.Errorf("%v, store %q", err, g.dirNames("store/amd64/mine"))
	}
}

// Every code of the store has its words, and only its own.
func TestToolRefusalWords(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		code  string
		limit int64
		want  string
	}{
		{"download", 0, "CuliBox could not download this file. Try again."},
		{"too_large", 2 * gib, "This download is too large (limit: 2048 MB)."}, {"too_large", 0, "This download is too large (limit: 1024 MB)."},
		{"redirect", 0, "The download moved to another site, which CuliBox does not follow."},
		{"checksum", 0, "The downloaded file does not match the fingerprint. CuliBox kept nothing."},
		{"address", 0, AddressNotValidText},
		{"link_out", 0, "CuliBox did not install this: it contains a link that leads out of the tool or to nothing."},
		{"hard_link", 0, "CuliBox did not install this: it contains a hard link."},
		{"device", 0, "CuliBox did not install this: it contains a device file."},
		{"case_clash", 0, "CuliBox did not install this: two files have names that differ only in capital letters."},
		{"too_many_files", 200000, "CuliBox did not install this: it holds too many files (limit: 200000)."},
		{"too_big_unpacked", 2 * gib, "CuliBox did not install this: it is too large when unpacked (limit: 2 GB)."},
		{"bad_name", 0, "CuliBox did not install this: it contains a file name CuliBox cannot keep."},
		{"no_program", 0, "No program was found in this download."},
		{"other_arch", 0, "This program is built for another kind of processor. Choose the publisher's file for Linux on arm64."},
		{"other_system", 0, "This program is not built for Linux. Choose the publisher's file for Linux on arm64."},
		{"disk", 2*gib + 1, "There is not enough free disk space for this (it needs 3 GB)."},
		{"disk", 6 * gib, "There is not enough free disk space for this (it needs 6 GB)."},
		{"disk", 0, "There is not enough free disk space for this."},
		{"store_full", 20 * gib, "The tool store is full (limit: 20 GB). Uninstall or remove a tool you do not use."},
		{"timeout", 20, "The install took longer than 20 minutes and was stopped."},
		{"cancelled", 0, "The install was cancelled."},
		{"container", 0, ToolFailedText},
	} {
		got := toolRefusal(&toolstore.Refusal{Code: c.code, Limit: c.limit, Detail: toolMark}, toolstore.ArchARM64)
		if got.Code != c.code || got.Text != c.want {
			t.Errorf("%s %d: %q, want %q", c.code, c.limit, got.Text, c.want)
		}
	}
}

func TestShowToolText(t *testing.T) {
	for in, want := range map[string]string{
		"bin/tool": "bin/tool", "a\nb": `a\nb`, "a\u202eb": `a\u202eb`, "\xff": `\ufffd`, "é": "é",
		strings.Repeat("x", 300): strings.Repeat("x", 201) + "...",
	} {
		if got := showToolText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// placing starts an add and stops it while its files are being placed. The rest
// happens when letGo is called.
func (g *toolEnv) placing(ctx context.Context, id string) (letGo func(), added chan error) {
	g.t.Helper()
	at, hold := make(chan struct{}), make(chan struct{})
	g.set(func() {
		g.atEvent = func(e toolstore.AuditEvent) {
			if e.Action == toolstore.AuditInstallStarted {
				close(at)
				<-hold
			}
		}
	})
	added = make(chan error, 1)
	go func() {
		_, err := g.Add(ctx, id, AddPick{Name: "mine", Programs: []string{"tool"}}, "web")
		added <- err
	}()
	<-at
	letGo = sync.OnceFunc(func() { close(hold) })
	g.t.Cleanup(letGo)
	return letGo, added
}

func TestCheckIsNotCancelledOrAddedTwiceWhileItIsPlaced(t *testing.T) {
	g := newToolEnv(t)
	id := g.ready()
	letGo, added := g.placing(t.Context(), id)
	wantRefusal(t, g.CancelCheck(id), "busy", ToolBeingAddedText)
	_, err := g.Add(t.Context(), id, AddPick{Name: "other", Programs: []string{"tool"}}, "web")
	wantRefusal(t, err, "busy", ToolBeingAddedText)
	letGo()
	if err := <-added; err != nil {
		t.Fatal(err)
	}
	if v := g.ToolStates()["mine"]; v.State != ToolReady {
		t.Errorf("%+v", v)
	}
}

// The files are being placed, so the entry must follow, whoever still listens.
func TestAddToolGoesOnWhenItsRequestEnds(t *testing.T) {
	g := newToolEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	letGo, added := g.placing(ctx, g.ready())
	cancel()
	select {
	case err := <-added:
		t.Fatalf("the add ended with its request: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	letGo()
	if err := <-added; err != nil {
		t.Fatal(err)
	}
	if _, ok := g.svcEnv.st.Get(KindTool, "mine"); !ok || g.ToolStates()["mine"].State != ToolReady {
		t.Errorf("entry %v, state %+v", ok, g.ToolStates()["mine"])
	}
}

// An install that does not stop keeps the tool in the Library: it would place files
// nobody names.
func TestRemoveWaitsForTheInstallToStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newToolEnv(t)
		if err := g.svcEnv.st.Add(toolEntry("mine"), "", "web"); err != nil {
			t.Fatal(err)
		}
		name, deaf := "mine", make(chan struct{})
		g.tools.Runner.Fetch = func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (toolstore.FetchResult, error) {
			<-deaf
			return toolstore.FetchResult{}, errors.New("stopped")
		}
		if err := g.InstallTool(name, "web"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		wantRefusal(t, g.Remove(KindTool, name, "web"), "installing", name+" is installing. Cancel the install first.")
		if _, ok := g.svcEnv.st.Get(KindTool, name); !ok || slices.Contains(g.rows, "deleted tool/"+name) {
			t.Errorf("the entry is there: %v, rows %q", ok, g.rows)
		}
		close(deaf)
	})
}

// What must come first can refuse: then nothing is removed. Nobody else changes the
// tool meanwhile.
func TestRemoveToolAsksBefore(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	no := errors.New("a project needs it")
	err := g.RemoveTool("mine", "web", func() error {
		wantRefusal(t, g.InstallTool("mine", "web"), "busy", fmt.Sprintf(ToolBusyFormat, "mine"))
		return no
	})
	if !errors.Is(err, no) {
		t.Errorf("got %v", err)
	}
	if _, ok := g.svcEnv.st.Get(KindTool, "mine"); !ok || g.ToolStates()["mine"].State != ToolReady {
		t.Errorf("entry %v, state %+v", ok, g.ToolStates()["mine"])
	}
	// Refused before it was asked: nothing of the projects changed.
	release, err := g.claimTool("mine")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	wantRefusal(t, g.RemoveTool("mine", "web", func() error { t.Error("asked"); return nil }), "busy", fmt.Sprintf(ToolBusyFormat, "mine"))
}

// After a restart no session holds a version any more, but its box may still mount
// it: Keep alone must save it from all three ways an entry's files go.
func TestToolFilesABoxMountsStay(t *testing.T) {
	for name, remove := range map[string]func(g *toolEnv) error{
		"uninstall": func(g *toolEnv) error { return g.UninstallTool("shiptool", "web") },
		"remove":    func(g *toolEnv) error { return g.Remove(KindTool, "mine", "web") },
		"sweep": func(g *toolEnv) error {
			g.svcEnv.st.mu.Lock()
			g.svcEnv.st.added = nil
			g.svcEnv.st.mu.Unlock()
			return g.SweepTools()
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newToolEnv(t)
			tool := "mine"
			if name == "uninstall" {
				tool = "shiptool"
				g.ship(tool)
				g.install(tool)
			} else if _, err := g.add(tool, "tool"); err != nil {
				t.Fatal(err)
			}
			mounted := true
			g.tools.Keep = func(_, entry, _ string) bool { return mounted && entry == tool }
			if err := remove(g); err != nil {
				t.Fatal(err)
			}
			if err := g.SweepTools(); err != nil {
				t.Fatal(err)
			}
			if got := g.dirNames("store/amd64/" + tool); len(got) != 1 {
				t.Errorf("left %q, want the version a box mounts", got)
			}
			if st, err := g.tools.Store.State(); err != nil || len(st.Current) != 0 || len(st.Failed) != 0 {
				t.Errorf("state %+v, %v", st, err)
			}
			mounted = false
			if err := g.SweepTools(); err != nil {
				t.Fatal(err)
			}
			if got := g.dirNames("store/amd64/" + tool); len(got) != 0 {
				t.Errorf("left %q when no box mounts it", got)
			}
		})
	}
}

// With a list that could not be read, "there is no such entry" means nothing.
func TestAddToolIntoADamagedLibrary(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.lib, FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(g.svcEnv.st.data, nil, g.now)
	if err != nil {
		t.Fatal(err)
	}
	good := g.Service.st
	g.Service.st = st
	id := g.ready()
	pick := AddPick{Name: "mine", Programs: []string{"tool"}}
	if _, err := g.Add(t.Context(), id, pick, "web"); !errors.Is(err, ErrCorrupt) {
		t.Errorf("%v", err)
	}
	if got := g.dirNames("store/amd64/mine"); !slices.Equal(got, []string{toolSHA()[:7]}) {
		t.Errorf("store/ holds %q", got)
	}
	// The check was not used up.
	g.Service.st = good
	pick.Name = "other"
	if _, err := g.Add(t.Context(), id, pick, "web"); err != nil {
		t.Errorf("once it can be read: %v", err)
	}
}

// A row this build could not load may name the tool whose files are there.
func TestAddToolOfAnUnreadableRow(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	g.svcEnv.st.mu.Lock()
	g.svcEnv.st.added, g.svcEnv.st.leftOut = nil, []string{"mine is left out"}
	g.svcEnv.st.kept = []json.RawMessage{[]byte(`{"kind":"tool","name":"mine"}`), []byte(`{"kind":"skill","name":"other"}`)}
	g.svcEnv.st.mu.Unlock()
	g.set(func() { g.order = nil })
	_, err := g.add("mine", "tool")
	wantRefusal(t, err, "name_taken", "The library already has an entry named mine.")
	if len(g.order) != 0 {
		t.Errorf("it is refused before anything is placed, rows %q", g.order)
	}
	if err := g.svcEnv.st.Add(toolEntry("mine"), "", "web"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("the store itself: %v", err)
	}
	if got := g.dirNames("store/amd64/mine"); len(got) != 1 {
		t.Errorf("store/ holds %q", got)
	}
	if _, err := g.add("other", "tool"); err != nil {
		t.Errorf("a name of another kind: %v", err)
	}
}

// Only what this add placed goes when its entry cannot be written.
func TestAddToolThatFailsLeavesOtherVersions(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	vid := toolSHA()[:7]
	arm := filepath.Join(g.dir, "store/arm64/mine/9")
	if err := os.MkdirAll(arm, 0o700); err != nil {
		t.Fatal(err)
	}
	g.svcEnv.st.mu.Lock()
	g.svcEnv.st.added = nil
	g.svcEnv.st.mu.Unlock()
	g.set(func() { g.auditErr = errors.New("no audit") })
	if _, err := g.add("mine", "tool"); err == nil {
		t.Fatal("added without its audit row")
	}
	if a, b := g.dirNames("store/amd64/mine"), g.dirNames("store/arm64/mine"); !slices.Equal(a, []string{vid}) || !slices.Equal(b, []string{"9"}) {
		t.Errorf("store/ holds %q and %q", a, b)
	}
	if n := g.dirNames("tmp"); len(n) != 0 {
		t.Errorf("tmp/ holds %q", n)
	}
}

// "installed" is the last row, so what is read after a stop in between is a start
// without an end.
func TestAddToolRows(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mine", "tool"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"install_started mine", "created tool/mine", "installed mine"}; !slices.Equal(g.order, want) {
		t.Errorf("rows %q, want %q", g.order, want)
	}
	// Its row cannot be written: nothing says that it was added.
	g.set(func() { g.order, g.auditErr = nil, errors.New("no audit") })
	if _, err := g.add("other", "tool"); err == nil {
		t.Error("added without its row")
	}
	if want := []string{"install_started other", "install_failed other container"}; !slices.Equal(g.order, want) {
		t.Errorf("rows %q, want %q", g.order, want)
	}
	// Its row is there and the list cannot be written.
	g.set(func() { g.auditErr = nil })
	if err := g.svcEnv.st.Add(mcpEntry("plain"), "", "web"); err != nil {
		t.Fatal(err)
	}
	g.blockIndex()
	g.set(func() { g.order, g.auditErr = nil, nil })
	if _, err := g.add("other", "tool"); err == nil {
		t.Error("added to a list that cannot be written")
	}
	if want := []string{"install_started other", "created tool/other", "create_failed tool/other", "install_failed other container"}; !slices.Equal(g.order, want) {
		t.Errorf("rows %q, want %q", g.order, want)
	}
	if got := g.dirNames("store/amd64"); !slices.Equal(got, []string{"mine"}) {
		t.Errorf("store/ holds %q", got)
	}
	// The same for a removal.
	g.set(func() { g.order = nil })
	if err := g.Remove(KindTool, "mine", "web"); err == nil {
		t.Error("removed from a list that cannot be written")
	}
	if want := []string{"deleted tool/mine", "delete_failed tool/mine"}; !slices.Equal(g.order, want) {
		t.Errorf("rows %q, want %q", g.order, want)
	}
	if got := g.dirNames("store/amd64"); !slices.Equal(got, []string{"mine"}) {
		t.Errorf("store/ holds %q", got)
	}
	// The other kinds have no such second row.
	g.set(func() { g.order = nil })
	if err := g.Remove(KindMCP, "plain", "web"); err == nil {
		t.Error("removed from a list that cannot be written")
	}
	if want := []string{"deleted mcp/plain"}; !slices.Equal(g.order, want) {
		t.Errorf("rows %q, want %q", g.order, want)
	}
}

// blockIndex makes library.json a folder, which no rename replaces.
func (g *toolEnv) blockIndex() {
	g.t.Helper()
	p := filepath.Join(g.lib, FileName)
	if err := errors.Join(os.Remove(p), os.MkdirAll(filepath.Join(p, "x"), 0o700)); err != nil {
		g.t.Fatal(err)
	}
}

func TestUninstallThatFailsSaysSo(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	// Its logs are behind a link, which the store does not follow.
	logs := filepath.Join(g.dir, "logs", "amd64")
	if err := errors.Join(os.RemoveAll(logs), os.Symlink(t.TempDir(), logs)); err != nil {
		t.Fatal(err)
	}
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	wantRefusal(t, g.UninstallTool("shiptool", "web"), "container", ToolFailedText)
	if want := []string{"uninstalled tool/shiptool", "uninstall_failed tool/shiptool"}; !slices.Equal(g.rows, want) {
		t.Errorf("rows %q, want %q", g.rows, want)
	}
}

// The page asks for the list again and again.
func TestToolStatesOfADamagedStore(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	var said bytes.Buffer
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	damage := func() {
		if err := os.WriteFile(filepath.Join(g.dir, "state.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damage()
	for range 3 {
		if v := g.ToolStates()["shiptool"]; v.State != "unknown" || v.FailedText != "CuliBox cannot read which tools are installed. The full error is in the CuliBox log." {
			t.Errorf("%+v", v)
		}
	}
	if n := strings.Count(said.String(), "\n"); n != 1 {
		t.Errorf("%d lines: %s", n, said.String())
	}
	if err := os.Remove(filepath.Join(g.dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if v := g.ToolStates()["shiptool"]; v != (ToolState{State: ToolNotInstalled}) {
		t.Errorf("%+v", v)
	}
	damage()
	g.ToolStates()
	if n := strings.Count(said.String(), "\n"); n != 2 {
		t.Errorf("%d lines after it came back: %s", n, said.String())
	}
}

// The user added a tool, and a later CuliBox ships one of that name. The store
// knows a tool by its name alone, so the files there are the added tool's: the
// shipped one neither shows them as its own nor changes them.
func TestShippedNameOfAnAddedToolKeepsItsFiles(t *testing.T) {
	g := newToolEnv(t)
	back := g.unship("sops")
	if _, err := g.add("sops", "tool"); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(g.svcEnv.st.data, DirName, FileName)
	before, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	versions := g.dirNames("store/amd64/sops")
	back()
	g.restart()

	untouched := func(after string) {
		t.Helper()
		st, err := g.tools.Store.State()
		if err != nil || len(versions) != 1 || st.Current["sops"]["amd64"] != versions[0] || !slices.Equal(g.dirNames("store/amd64/sops"), versions) {
			t.Fatalf("after %s: versions %q, current %q, %v", after, g.dirNames("store/amd64/sops"), st.Current["sops"], err)
		}
		if b, err := os.ReadFile(list); err != nil || !bytes.Equal(b, before) {
			t.Fatalf("after %s: library.json changed: %s, %v", after, b, err)
		}
	}
	if got := g.svcEnv.st.LeftOut(); !slices.Equal(got, []string{"sops is now a name CuliBox uses"}) {
		t.Errorf("left out %q", got)
	}
	if e, ok := g.svcEnv.st.Get(KindTool, "sops"); !ok || e.Origin != OriginShipped {
		t.Errorf("entry %v %+v", ok, e)
	}
	if v := g.ToolStates()["sops"]; v != (ToolState{State: ToolUnknown, FailedText: ToolNameHeldText}) {
		t.Errorf("state %+v", v)
	}
	got, release := g.SessionTools(toolPicks("sops"))
	release()
	if want := []bundle.Drop{{Kind: "tool", Name: "sops", Entry: "sops", Code: bundle.CodeToolUnknown, Reason: ToolNameHeldText}}; got.Mounts != nil || got.Path != nil || got.Loaded != nil || !reflect.DeepEqual(got.Drops, want) {
		t.Errorf("a session gets %+v", got)
	}
	wantRefusal(t, g.InstallTool("sops", "web"), "name_taken", ToolNameHeldText)
	wantRefusal(t, g.UninstallTool("sops", "web"), "name_taken", ToolNameHeldText)
	untouched("install and uninstall")
	if _, err := g.ToolLog("sops"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the added tool's log is the shipped one's: %v", err)
	}
	if err := g.Remove(KindTool, "sops", "web"); !errors.Is(err, ErrShipped) {
		t.Errorf("remove: %v", err)
	}
	untouched("remove")
	if err := g.SweepTools(); err != nil {
		t.Fatal(err)
	}
	untouched("a sweep")

	// The user renames the row, the one way out: the files under the old name are
	// still not the shipped tool's.
	if err := os.WriteFile(list, bytes.Replace(before, []byte(`"name":"sops"`), []byte(`"name":"my-sops"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	g.restart()
	if len(g.svcEnv.st.LeftOut()) != 0 {
		t.Fatalf("left out %q", g.svcEnv.st.LeftOut())
	}
	if v := g.ToolStates()["sops"]; v != (ToolState{State: ToolNotInstalled}) {
		t.Errorf("after the rename: %+v", v)
	}
	if lines, err := g.ToolLog("sops"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the added tool's log is the shipped one's: %q, %v", lines, err)
	}
}

// Nor is the failure of an install of the added one.
func TestShippedToolShowsNoFailureOfAnAddedOne(t *testing.T) {
	g := newToolEnv(t)
	back := g.unship("sops")
	if _, err := g.add("sops", "tool"); err != nil {
		t.Fatal(err)
	}
	// Its files are lost, and installing it again does not work.
	if err := g.tools.Store.Uninstall("sops", nil); err != nil {
		t.Fatal(err)
	}
	g.set(func() { g.fetchErr = &toolstore.Refusal{Code: toolstore.CodeDownload} })
	if err := g.InstallTool("sops", "web"); err != nil {
		t.Fatal(err)
	}
	g.waitState("sops", ToolFailed)
	if lines, err := g.ToolLog("sops"); err != nil || len(lines) == 0 {
		t.Fatalf("its own log: %q, %v", lines, err)
	}

	back()
	list := filepath.Join(g.svcEnv.st.data, DirName, FileName)
	b, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list, bytes.Replace(b, []byte(`"name":"sops"`), []byte(`"name":"my-sops"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	g.restart()
	if v := g.ToolStates()["sops"]; v != (ToolState{State: ToolNotInstalled}) {
		t.Errorf("state %+v", v)
	}
	if lines, err := g.ToolLog("sops"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the log of the failure: %q, %v", lines, err)
	}
}

// A docker that hangs holds up the request that asks it, and no other.
func TestOnlyTheRequestThatAsksDockerWaits(t *testing.T) {
	g := newToolEnv(t)
	block := make(chan struct{})
	defer close(block)
	g.set(func() { g.archBlock = block })
	first := make(chan struct{})
	go func() {
		defer close(first)
		g.ToolStates()
	}()
	g.eventually("docker is asked", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.archAsks > 0
	})
	g.ToolStates()
	select {
	case <-first:
		t.Error("the second request waited for docker too")
	default:
	}
	<-first
}

// What makes gcloud start in a box is on its pin, and reaches the install.
func TestShippedGcloudIsInstalledWithItsWrapper(t *testing.T) {
	g := newToolEnv(t)
	old := shippedTools
	t.Cleanup(func() { shippedTools = old })
	shippedTools = slices.Clone(old)
	i := slices.IndexFunc(shippedTools, func(st shippedTool) bool { return st.Name == "gcloud" })
	spec := shippedTools[i].Spec.clone()
	for j := range spec.Files { // the download is the test's own
		spec.Files[j].SHA256, spec.Files[j].Size = toolSHA(), int64(len(toolBody))
	}
	shippedTools[i].Spec = spec
	g.out = map[string]string{"bin/gcloud": "#!/bin/sh\n", "bin/gsutil": "#!/bin/sh\n", "bin/bq": "#!/bin/sh\n"}
	g.install("gcloud")
	st, err := g.tools.Store.State()
	if err != nil {
		t.Fatal(err)
	}
	vid := st.Current["gcloud"]["amd64"]
	b, err := os.ReadFile(filepath.Join(g.dir, "store/amd64/gcloud", vid, "bin/gsutil"))
	want := "exec '/opt/culibox-tools/gcloud/" + vid + "/files/bin/gsutil' \"$@\"\n"
	if err != nil || !strings.Contains(string(b), "export CLOUDSDK_PYTHON=") || !strings.HasSuffix(string(b), want) {
		t.Errorf("bin/gsutil: %v\n%s", err, b)
	}
}
