package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/gitrepo"
)

type resolveCandResp struct {
	Path     string    `json:"path"`
	Rel      string    `json:"rel"`
	Worktree string    `json:"worktree"`
	Mtime    int64     `json:"mtime"`
	Match    string    `json:"match"`
	Same     int       `json:"same"`
	Differ   []altCand `json:"differ"`
}

type resolveResultResp struct {
	Token      string            `json:"token"`
	Candidates []resolveCandResp `json:"candidates"`
	More       bool              `json:"more"`
	Elsewhere  bool              `json:"elsewhere"`
}

type resolveResp struct {
	Results   []resolveResultResp `json:"results"`
	Truncated bool                `json:"truncated"`
}

// resolveRaw posts body (a string as is, anything else as JSON) to the handler directly.
func resolveRaw(s *Server, body any) *httptest.ResponseRecorder {
	var b string
	if str, ok := body.(string); ok {
		b = str
	} else {
		j, _ := json.Marshal(body)
		b = string(j)
	}
	rr := httptest.NewRecorder()
	s.handleFsResolve(rr, httptest.NewRequest(http.MethodPost, "/api/fs/resolve", strings.NewReader(b)))
	return rr
}

func resolvePost(t *testing.T, s *Server, body any) (int, resolveResp) {
	t.Helper()
	rr := resolveRaw(s, body)
	var out resolveResp
	if rr.Code != http.StatusOK {
		return rr.Code, out
	}
	if strings.Contains(rr.Body.String(), `"candidates":null`) || strings.Contains(rr.Body.String(), `"results":null`) {
		t.Fatalf("body has null: %s", rr.Body)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("body = %s (%v)", rr.Body, err)
	}
	return rr.Code, out
}

type resolveBody struct {
	Base   string   `json:"base"`
	Tokens []string `json:"tokens"`
	Detail bool     `json:"detail,omitempty"`
}

// resolveOne resolves one token from base and returns its result, failing on anything but a 200 with one result.
func resolveOne(t *testing.T, s *Server, base, tok string) resolveResultResp {
	t.Helper()
	code, out := resolvePost(t, s, resolveBody{Base: base, Tokens: []string{tok}})
	if code != http.StatusOK || len(out.Results) != 1 || out.Results[0].Token != tok {
		t.Fatalf("resolve %q from %s: code %d, %+v", tok, base, code, out)
	}
	return out.Results[0]
}

// resolveOK posts req and returns the raw body of a 200.
func resolveOK(t *testing.T, s *Server, req resolveBody) string {
	t.Helper()
	rr := resolveRaw(s, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("code %d (%s)", rr.Code, rr.Body)
	}
	return rr.Body.String()
}

// wantOne asserts exactly one candidate at path with the given match.
func wantOne(t *testing.T, r resolveResultResp, path, match string) resolveCandResp {
	t.Helper()
	if len(r.Candidates) != 1 || r.Candidates[0].Path != path || r.Candidates[0].Match != match || r.Candidates[0].Mtime == 0 {
		t.Fatalf("token %q: got %+v, want one %s at %s", r.Token, r.Candidates, match, path)
	}
	return r.Candidates[0]
}

func setMtime(t *testing.T, p string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// sameBodyAsMissing asserts that the raw answer to req is byte for byte the answer to missing (a request naming
// something that simply is not there), once each token is spelled the same: the answer may echo the token, nothing
// else may differ.
func sameBodyAsMissing(t *testing.T, s *Server, what string, req, missing resolveBody) {
	t.Helper()
	got := resolveRaw(s, req)
	want := resolveRaw(s, missing)
	wb := want.Body.String()
	for i := range missing.Tokens {
		mt, _ := json.Marshal(missing.Tokens[i])
		rt, _ := json.Marshal(req.Tokens[i])
		wb = strings.Replace(wb, `"token":`+string(mt), `"token":`+string(rt), 1)
	}
	if got.Code != http.StatusOK || want.Code != http.StatusOK || got.Body.String() != wb {
		t.Errorf("%s: refused answer differs from a missing one\n got  %d %s\n want %d %s", what, got.Code, got.Body, want.Code, wb)
	}
	if strings.Contains(got.Body.String(), `"path"`) {
		t.Errorf("%s: a refused token got a candidate: %s", what, got.Body)
	}
}

// --- Order ---

func TestResolveExactAtBase(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	f := filepath.Join(repo, "docs", "x.md")
	mustWrite(t, f)
	c := wantOne(t, resolveOne(t, s, repo, "docs/x.md"), f, "exact")
	if c.Rel != "docs/x.md" || c.Worktree != "" {
		t.Fatalf("got %+v", c)
	}
	// "./" is stripped.
	wantOne(t, resolveOne(t, s, repo, "./docs/x.md"), f, "exact")
}

func TestResolveExactAtTopFromSubdirBase(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustMkdirAll(t, filepath.Join(repo, "sub"))
	f := filepath.Join(repo, "docs", "x.md")
	mustWrite(t, f)
	c := wantOne(t, resolveOne(t, s, filepath.Join(repo, "sub"), "docs/x.md"), f, "exact")
	if c.Rel != "docs/x.md" {
		t.Fatalf("rel = %q", c.Rel)
	}
	// A file at base wins the rel relative to the top too.
	g := filepath.Join(repo, "sub", "y.md")
	mustWrite(t, g)
	if c := wantOne(t, resolveOne(t, s, filepath.Join(repo, "sub"), "y.md"), g, "exact"); c.Rel != "sub/y.md" {
		t.Fatalf("rel = %q", c.Rel)
	}
}

func TestResolveSuffix(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	f := filepath.Join(repo, "a", "b", "x", "y.md")
	mustWrite(t, f)
	c := wantOne(t, resolveOne(t, s, repo, "x/y.md"), f, "suffix")
	if c.Rel != "a/b/x/y.md" || c.Worktree != "" {
		t.Fatalf("got %+v", c)
	}
}

func TestResolveSuffixComponentBoundary(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "xy.md"))
	mustWrite(t, filepath.Join(repo, "ab", "y.md"))
	if r := resolveOne(t, s, repo, "d/y.md"); len(r.Candidates) != 0 {
		t.Fatalf("d/y.md matched %+v", r.Candidates)
	}
	if r := resolveOne(t, s, repo, "b/y.md"); len(r.Candidates) != 0 {
		t.Fatalf("b/y.md matched %+v", r.Candidates)
	}
}

func TestResolveBareNameOne(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	f := filepath.Join(repo, "docs", "handover", "box", "shots", "01-health-desktop.png")
	mustWrite(t, f)
	c := wantOne(t, resolveOne(t, s, repo, "01-health-desktop.png"), f, "name")
	if c.Rel != "docs/handover/box/shots/01-health-desktop.png" {
		t.Fatalf("rel = %q", c.Rel)
	}
}

func TestResolveBareNameSeveralNewestFirst(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	old, newer := filepath.Join(repo, "a", "plan.md"), filepath.Join(repo, "z", "plan.md")
	mustWrite(t, old)
	mustWrite(t, newer)
	now := time.Now()
	setMtime(t, old, now.Add(-2*time.Hour))
	setMtime(t, newer, now.Add(-time.Hour))
	r := resolveOne(t, s, repo, "plan.md")
	if len(r.Candidates) != 2 || r.Candidates[0].Path != newer || r.Candidates[1].Path != old || r.More {
		t.Fatalf("got %+v", r)
	}
	// Equal times break by path.
	setMtime(t, newer, now.Add(-2*time.Hour))
	r = resolveOne(t, s, repo, "plan.md")
	if len(r.Candidates) != 2 || r.Candidates[0].Path != old {
		t.Fatalf("tie: got %+v", r)
	}
}

func TestResolveCut20(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	now := time.Now()
	for i := 0; i < 25; i++ {
		f := filepath.Join(repo, fmt.Sprintf("d%02d", i), "x.md")
		mustWrite(t, f)
		setMtime(t, f, now.Add(-time.Duration(i)*time.Minute))
	}
	r := resolveOne(t, s, repo, "x.md")
	if len(r.Candidates) != 20 || !r.More {
		t.Fatalf("got %d candidates, more=%v", len(r.Candidates), r.More)
	}
	if r.Candidates[0].Rel != "d00/x.md" || r.Candidates[19].Rel != "d19/x.md" {
		t.Fatalf("not the newest 20: first %s, last %s", r.Candidates[0].Rel, r.Candidates[19].Rel)
	}
}

func TestResolveExactBeatsName(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	f := filepath.Join(repo, "x.md")
	mustWrite(t, f)
	mustWrite(t, filepath.Join(repo, "docs", "x.md"))
	wantOne(t, resolveOne(t, s, repo, "x.md"), f, "exact")
}

func TestResolveNestedWorktreeNotInMain(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "a")
	mustWrite(t, filepath.Join(wts[0], "docs", "only.md"))
	for _, tok := range []string{"only.md", "docs/only.md"} {
		r := resolveOne(t, s, repo, tok)
		for _, c := range r.Candidates {
			// Step 4 (other checkouts) may offer it as elsewhere; steps 1-3 must not offer it as the main checkout's.
			if strings.HasPrefix(c.Path, wts[0]+"/") && !r.Elsewhere {
				t.Fatalf("%s: the main checkout's search returned the nested worktree's %+v", tok, c)
			}
		}
	}
}

func TestResolveFileCreatedAfterIndex(t *testing.T) {
	s, h, clk := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "other.md"))
	if r := resolveOne(t, s, repo, "fresh.md"); len(r.Candidates) != 0 {
		t.Fatalf("got %+v before the file exists", r)
	}
	f := filepath.Join(repo, "deep", "fresh.md")
	mustWrite(t, f)
	clk.advance(2100 * time.Millisecond)
	wantOne(t, resolveOne(t, s, repo, "fresh.md"), f, "name")
}

func TestResolveNotARepo(t *testing.T) {
	s, h, _ := hostGitServer(t)
	plain := filepath.Join(h, "plain")
	in, deep := filepath.Join(plain, "c.md"), filepath.Join(plain, "a", "b.md")
	mustWrite(t, in)
	mustWrite(t, deep)
	mustWrite(t, filepath.Join(h, "other", "z.md"))
	wantOne(t, resolveOne(t, s, plain, "c.md"), in, "exact")
	if c := wantOne(t, resolveOne(t, s, plain, "b.md"), deep, "name"); c.Rel != "a/b.md" || c.Worktree != "" {
		t.Fatalf("got %+v", c)
	}
	wantOne(t, resolveOne(t, s, plain, "a/b.md"), deep, "exact")
	if r := resolveOne(t, s, plain, "z.md"); len(r.Candidates) != 0 {
		t.Fatalf("outside the base: %+v", r)
	}
	// From a subfolder, steps 2-3 search that folder only.
	mustMkdirAll(t, filepath.Join(plain, "sub"))
	if r := resolveOne(t, s, filepath.Join(plain, "sub"), "b.md"); len(r.Candidates) != 0 {
		t.Fatalf("from sub: %+v", r)
	}
}

func TestResolveFromLinkedWorktreeNamesIt(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "a")
	f := filepath.Join(wts[0], "docs", "w.md")
	mustWrite(t, f)
	mustWrite(t, filepath.Join(repo, "docs", "w.md"))
	c := wantOne(t, resolveOne(t, s, wts[0], "w.md"), f, "name")
	if c.Worktree != "a" || c.Rel != "docs/w.md" {
		t.Fatalf("got %+v", c)
	}
}

// --- Refusals ---

func TestResolveRejectsDotDotAndAbsolute(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(h, "x"))
	mustWrite(t, filepath.Join(repo, "x"))
	mustWrite(t, filepath.Join(repo, "a", "x"))
	// 512 bytes is allowed, 513 is not: both files exist.
	long := strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 107) + ".md"
	tooLong := "a" + long
	mustWrite(t, filepath.Join(repo, long))
	mustWrite(t, filepath.Join(repo, tooLong))
	for _, tok := range []string{"../x", "a/../../x", "/etc/passwd", "a\x00b", tooLong, "", ".", ".."} {
		sameBodyAsMissing(t, s, fmt.Sprintf("%q", tok),
			resolveBody{Base: filepath.Join(repo, "a"), Tokens: []string{tok}},
			resolveBody{Base: filepath.Join(repo, "a"), Tokens: []string{"nope.md"}})
	}
	if len(long) != 512 {
		t.Fatal("bad fixture")
	}
	wantOne(t, resolveOne(t, s, repo, long), filepath.Join(repo, long), "exact")
	// A climb that stays inside cleans to a plain token.
	wantOne(t, resolveOne(t, s, repo, "a/../a/x"), filepath.Join(repo, "a", "x"), "exact")
}

func TestResolveSkipsFifoWithoutBlocking(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustMkdirAll(t, filepath.Join(repo, "q", "sub"))
	fifo := filepath.Join(repo, "q", "sub", "p.md")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	req := resolveBody{Base: repo, Tokens: []string{"p.md", "q/sub/p.md", "sub/p.md"}}
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		sameBodyAsMissing(t, s, "fifo", req, resolveBody{Base: filepath.Join(repo, "q"), Tokens: []string{"n1.md", "n2/x.md", "n3/x.md"}})
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestResolveSymlinkedFileSkipped(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "real.md"))
	mustWrite(t, filepath.Join(h, "outside.md"))
	mustMkdirAll(t, filepath.Join(repo, "l"))
	mustSymlink(t, filepath.Join(repo, "real.md"), filepath.Join(repo, "l", "in.md"))
	mustSymlink(t, filepath.Join(h, "outside.md"), filepath.Join(repo, "l", "out.md"))
	req := resolveBody{Base: repo, Tokens: []string{"in.md", "out.md", "l/in.md", "l/out.md"}}
	got := resolveOK(t, s, req)
	os.Remove(filepath.Join(repo, "l", "in.md"))
	os.Remove(filepath.Join(repo, "l", "out.md"))
	s.nameIdx = nameCache{} // the missing case must not be answered from an index that saw the links
	want := resolveOK(t, s, req)
	if got != want || strings.Contains(got, `"path"`) {
		t.Fatalf("links: %s\nmissing: %s", got, want)
	}
}

func TestResolveSymlinkedFolderNotWalked(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(h, "elsewhere", "deep", "only.md"))
	mustWrite(t, filepath.Join(repo, "keep.md"))
	mustSymlink(t, filepath.Join(h, "elsewhere"), filepath.Join(repo, "lnk"))
	// The same folder linked from inside the tree, too.
	mustWrite(t, filepath.Join(repo, "realdir", "inner.md"))
	mustSymlink(t, filepath.Join(repo, "realdir"), filepath.Join(repo, "lnk2"))
	req := resolveBody{Base: repo, Tokens: []string{"only.md", "deep/only.md", "lnk/deep/only.md", "lnk2/inner.md"}}
	got := resolveOK(t, s, req)
	os.Remove(filepath.Join(repo, "lnk"))
	os.Remove(filepath.Join(repo, "lnk2"))
	s.nameIdx = nameCache{}
	want := resolveOK(t, s, req)
	if got != want || strings.Contains(got, `"path"`) {
		t.Fatalf("links: %s\nmissing: %s", got, want)
	}
}

// Mirrors TestBoxedLinkNeverFollowed: inside a boxed workspace nothing the resolver does resolves a path through a
// link the box planted, nor hands EvalSymlinks the link itself.
func TestResolveBoxedLinkNeverFollowed(t *testing.T) {
	s, ws, link := boxedEscape(t)
	seen := recordEval(t)
	evals := 0
	old := evalSymlinks
	evalSymlinks = func(p string) (string, error) {
		if p == link || p == filepath.Join(ws, ".claude", "worktrees", "a", "evil") {
			evals++
		}
		return old(p)
	}
	check := func(what string) {
		t.Helper()
		for _, p := range *seen {
			if strings.HasPrefix(p, link+"/") {
				t.Errorf("%s: %s resolved through the box's link", what, p)
			}
		}
		if evals > 0 {
			t.Errorf("%s: EvalSymlinks was handed the box's link itself", what)
		}
		*seen, evals = nil, 0
	}
	noCands := func(what string, base string, toks ...string) {
		t.Helper()
		code, out := resolvePost(t, s, resolveBody{Base: base, Tokens: toks})
		if code != http.StatusOK || len(out.Results) != len(toks) {
			t.Fatalf("%s: code %d, %+v", what, code, out)
		}
		for _, r := range out.Results {
			for _, c := range r.Candidates {
				if !strings.HasPrefix(c.Path, filepath.Join(ws, "wt")+"/") {
					t.Errorf("%s: %q gave %+v", what, r.Token, c)
				}
			}
		}
	}
	// The checkout whose .git names a gitdir through the link: its own files are the box's, nothing beyond.
	noCands("pointer", filepath.Join(ws, "wt"), "f.txt", "sub/f.txt", "x.md")
	check("pointer")
	// A base through the link itself.
	noCands("base", filepath.Join(link, "sub"), "f.txt", "x.md")
	check("base")
	// Tokens through the link, as an exact path, a suffix and a name.
	noCands("tokens", ws, "evil/f.txt", "evil/sub", "f.txt", "evil")
	check("tokens")
	// The same from a worktree of the workspace's own repository holding a link to it.
	wts := altRepo(t, ws, "a")
	mustSymlink(t, filepath.Dir(link)+"/evil", filepath.Join(wts[0], "evil"))
	s.nameIdx = nameCache{}
	noCands("worktree", wts[0], "evil/f.txt", "f.txt", "evil")
	for _, p := range *seen {
		if strings.HasPrefix(p, filepath.Join(wts[0], "evil")+"/") {
			t.Errorf("worktree: %s resolved through the box's link", p)
		}
	}
	check("worktree")
}

func TestResolveBoxedOK(t *testing.T) {
	s, _, ws := boxedServer(t)
	wts := altRepo(t, ws, "a")
	f := filepath.Join(ws, "docs", "p.md")
	mustWrite(t, f)
	wantOne(t, resolveOne(t, s, ws, "docs/p.md"), f, "exact")
	wantOne(t, resolveOne(t, s, ws, "p.md"), f, "name")
	wantOne(t, resolveOne(t, s, filepath.Join(ws, "docs"), "p.md"), f, "exact")
	g := filepath.Join(wts[0], "x", "y.go")
	mustWrite(t, g)
	if c := wantOne(t, resolveOne(t, s, wts[0], "y.go"), g, "name"); c.Worktree != "a" || c.Rel != "x/y.go" {
		t.Fatalf("got %+v", c)
	}
}

func TestResolveRefusedEqualsMissing(t *testing.T) {
	t.Run("base outside the policy", func(t *testing.T) {
		s, h, _ := hostGitServer(t)
		out, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mainRepo(t, out)
		mustWrite(t, filepath.Join(out, "f.txt"))
		mustWrite(t, filepath.Join(out, "d", "g.txt"))
		mustMkdirAll(t, filepath.Join(h, "empty"))
		toks := []string{"f.txt", "g.txt", "d/g.txt"}
		sameBodyAsMissing(t, s, "outside", resolveBody{Base: out, Tokens: toks}, resolveBody{Base: filepath.Join(h, "empty"), Tokens: toks})
		sameBodyAsMissing(t, s, "outside, missing", resolveBody{Base: filepath.Join(out, "nope"), Tokens: toks}, resolveBody{Base: filepath.Join(h, "empty"), Tokens: toks})
	})
	t.Run("denied folder", func(t *testing.T) {
		s, h, _ := boxedServer(t)
		mustMkdirAll(t, filepath.Join(h, "empty"))
		toks := []string{"cookie.secret", "data/cookie.secret"}
		sameBodyAsMissing(t, s, "denied base", resolveBody{Base: filepath.Join(h, "data"), Tokens: toks}, resolveBody{Base: filepath.Join(h, "empty"), Tokens: toks})
		// From home (not a repo, and never walked): the exact path into the denied tree.
		sameBodyAsMissing(t, s, "denied token", resolveBody{Base: h, Tokens: toks}, resolveBody{Base: filepath.Join(h, "empty"), Tokens: toks})
		// A repo holding a denied folder: the walk lists its names, the answer never does (by name, suffix or path).
		proj := filepath.Join(h, "proj")
		mainRepo(t, proj)
		mustWrite(t, filepath.Join(proj, "secret", "x", "s.txt"))
		s.BoxTrees = func() BoxTrees {
			return BoxTrees{Denied: []string{filepath.Join(h, "data"), filepath.Join(proj, "secret")}, Contained: []string{filepath.Join(h, "ws")}}
		}
		empty := filepath.Join(h, "proj2")
		mainRepo(t, empty)
		toks = []string{"s.txt", "x/s.txt", "secret/x/s.txt"}
		sameBodyAsMissing(t, s, "denied in repo", resolveBody{Base: proj, Tokens: toks}, resolveBody{Base: empty, Tokens: toks})
	})
	t.Run("host repo beside the boxed trees", func(t *testing.T) {
		s, h, ws := boxedServer(t)
		// The host's repository above the contained root: a boxed base reaches none of it.
		mainRepo(t, h)
		mustWrite(t, filepath.Join(h, "top.md"))
		mustWrite(t, filepath.Join(h, "repo", "beside.md"))
		mustMkdirAll(t, filepath.Join(ws, "empty"))
		toks := []string{"top.md", "beside.md", "repo/beside.md"}
		sameBodyAsMissing(t, s, "boxed base", resolveBody{Base: ws, Tokens: toks}, resolveBody{Base: filepath.Join(ws, "empty"), Tokens: toks})
		// And a host base never answers with the boxed tree's files.
		mustWrite(t, filepath.Join(ws, "inbox.md"))
		mustMkdirAll(t, filepath.Join(h, "repo", "empty"))
		toks = []string{"inbox.md", "ws/inbox.md"}
		sameBodyAsMissing(t, s, "host base", resolveBody{Base: h, Tokens: toks}, resolveBody{Base: filepath.Join(h, "repo", "empty"), Tokens: toks})
	})
}

// more counts only files the caller may see: a name held hundreds of times under a denied folder answers exactly as a
// missing name, and beside one visible copy it adds nothing.
func TestResolveMoreCountsOnlyVisibleFiles(t *testing.T) {
	s, h, ws := boxedServer(t)
	proj := filepath.Join(h, "proj")
	mainRepo(t, proj)
	secret := filepath.Join(proj, "secret")
	for i := 0; i < 300; i++ {
		mustWrite(t, filepath.Join(secret, fmt.Sprintf("d%03d", i), "many.md"))
		if i < 257 {
			// Under x/, so the suffix "x/only.md" matches all 257 too.
			mustWrite(t, filepath.Join(secret, fmt.Sprintf("d%03d", i), "x", "only.md"))
		}
	}
	s.BoxTrees = func() BoxTrees {
		return BoxTrees{Denied: []string{filepath.Join(h, "data"), secret}, Contained: []string{ws}}
	}
	for _, tok := range []string{"only.md", "many.md", "x/only.md"} {
		sameBodyAsMissing(t, s, tok, resolveBody{Base: proj, Tokens: []string{tok}}, resolveBody{Base: proj, Tokens: []string{"nope.md"}})
	}
	// One visible copy (sorted ahead of the denied ones) beside 300 denied ones.
	vis := filepath.Join(proj, "a", "many.md")
	mustWrite(t, vis)
	s.nameIdx = nameCache{}
	r := resolveOne(t, s, proj, "many.md")
	if len(r.Candidates) != 1 || r.Candidates[0].Path != vis || r.More {
		t.Fatalf("mixed: %+v", r)
	}
}

// Copies of a name in a denied folder are dropped by their path before the confirm cap: 300 of them sorting ahead of
// the one visible copy do not hide it, are never stat'ed, and the answer is the same whether a denied folder holds 0, 1
// or 300 of them.
func TestResolveDeniedHitsNeverSpendTheCap(t *testing.T) {
	s, h, ws := boxedServer(t)
	proj := filepath.Join(h, "proj")
	mainRepo(t, proj)
	secret := filepath.Join(proj, "secret")
	mustMkdirAll(t, secret)
	s.BoxTrees = func() BoxTrees {
		return BoxTrees{Denied: []string{filepath.Join(h, "data"), secret}, Contained: []string{ws}}
	}
	vis := filepath.Join(proj, "z", "name.md")
	mustWrite(t, vis)
	toks := []string{"name.md", "z/name.md", "d/name.md"}
	var bodies []string
	for _, n := range []int{0, 1, 300} {
		for i := 0; i < n; i++ {
			mustWrite(t, filepath.Join(secret, fmt.Sprintf("d%03d", i), "name.md"))
		}
		s.nameIdx = nameCache{}
		seen := recordEval(t)
		bodies = append(bodies, resolveOK(t, s, resolveBody{Base: proj, Tokens: toks}))
		noneUnder(t, fmt.Sprintf("%d denied copies", n), *seen, secret)
		r := resolveOne(t, s, proj, "name.md")
		if len(r.Candidates) != 1 || r.Candidates[0].Path != vis || r.More {
			t.Fatalf("%d denied copies: %+v", n, r)
		}
	}
	if bodies[0] != bodies[1] || bodies[0] != bodies[2] {
		t.Fatalf("answers differ by the denied copies:\n0:   %s\n1:   %s\n300: %s", bodies[0], bodies[1], bodies[2])
	}
	// A host request never spends the cap on a boxed workspace's copies either.
	for i := 0; i < 300; i++ {
		mustWrite(t, filepath.Join(ws, fmt.Sprintf("d%03d", i), "name.md"))
	}
	mainRepo(t, h)
	mustWrite(t, filepath.Join(h, "zz", "name.md"))
	s.nameIdx = nameCache{}
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs := checkoutSet{req: fsTarget{Root: h, Rel: ".", Abs: h}, top: h, prefix: "."}
	hits := []string{}
	for i := 0; i < 300; i++ {
		hits = append(hits, fmt.Sprintf("ws/d%03d/name.md", i))
	}
	hits = append(hits, "zz/name.md")
	if got := s.confirmHits(p, cs, hits, "name"); len(got) != 1 || got[0].Path != filepath.Join(h, "zz", "name.md") {
		t.Fatalf("host request past 300 boxed hits: %+v", got)
	}
}

// A fresh index is not asked again on a miss, so a miss near the deadline is not reported as cut when nothing would
// have been rebuilt.
func TestResolveFreshMissNearDeadlineNotTruncated(t *testing.T) {
	s, h, _ := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := s.checkoutsFor(p, repo)
	s.nameSnapshot(cs.top, false)
	walks := countNameWalks(t, nil)
	res, trunc := s.resolveTokens(context.Background(), p, cs, []string{"nope.md"}, false, time.Now().Add(500*time.Millisecond))
	if walks.Load() != 0 || trunc || len(res[0].Candidates) != 0 {
		t.Fatalf("walks %d, truncated %v, %+v", walks.Load(), trunc, res)
	}
	// A refused root (home itself) never rebuilds, so it is never reported cut either.
	hs, ok := s.checkoutsFor(p, h)
	if !ok {
		t.Fatal("checkoutsFor(home)")
	}
	if _, trunc := s.resolveTokens(context.Background(), p, hs, []string{"nope.md"}, false, time.Now().Add(500*time.Millisecond)); trunc || walks.Load() != 0 {
		t.Fatalf("home: walks %d, truncated %v", walks.Load(), trunc)
	}
}

// A rebuild on a miss is not started when less than a build's budget is left: the answer says it was cut instead of
// carrying the request past its deadline.
func TestResolveMissRebuildSkippedNearDeadline(t *testing.T) {
	s, h, clk := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, repo)
	if !ok {
		t.Fatal("checkoutsFor")
	}
	s.nameSnapshot(cs.top, false)
	clk.advance(3 * time.Second) // a miss would now rebuild
	walks := countNameWalks(t, nil)
	start := time.Now()
	res, trunc := s.resolveTokens(context.Background(), p, cs, []string{"a.md", "nope.md"}, false, time.Now().Add(500*time.Millisecond))
	if walks.Load() != 0 || !trunc || len(res[0].Candidates) != 1 || len(res[1].Candidates) != 0 || time.Since(start) > 400*time.Millisecond {
		t.Fatalf("walks %d, truncated %v, %+v in %v", walks.Load(), trunc, res, time.Since(start))
	}
	// With the time for it, the same miss rebuilds.
	if _, trunc := s.resolveTokens(context.Background(), p, cs, []string{"nope.md"}, false, time.Now().Add(resolveBudget)); walks.Load() != 1 || trunc {
		t.Fatalf("walks %d, truncated %v", walks.Load(), trunc)
	}
}

// A folder below the root whose .git FILE names a worktree gitdir outside the policy (a box writes that text) is only
// hidden from the name search: the text is never resolved, and an exact path into the folder is judged by the policy
// like any other.
func TestResolveFakedGitPointer(t *testing.T) {
	for _, boxed := range []bool{false, true} {
		t.Run(strconv.FormatBool(boxed), func(t *testing.T) {
			var s *Server
			var root string
			if boxed {
				s, _, root = boxedServer(t)
			} else {
				s, root, _ = hostGitServer(t)
				root = filepath.Join(root, "repo")
			}
			mainRepo(t, root)
			outside, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			gd := filepath.Join(outside, ".git", "worktrees", "x")
			mustMkdirAll(t, gd)
			mustWrite(t, filepath.Join(outside, "hidden.md"))
			fake := filepath.Join(root, "fake")
			mustWrite(t, filepath.Join(fake, ".git"), "gitdir: "+gd+"\n")
			f := filepath.Join(fake, "hidden.md")
			mustWrite(t, f)
			seen := recordEval(t)
			if r := resolveOne(t, s, root, "hidden.md"); len(r.Candidates) != 0 {
				t.Fatalf("name search entered the faked worktree: %+v", r)
			}
			wantOne(t, resolveOne(t, s, root, "fake/hidden.md"), f, "exact")
			noneUnder(t, "resolve", *seen, outside)
			// From inside the folder (its .git text names a common dir outside the policy): the folder is C0, by itself.
			*seen = nil
			wantOne(t, resolveOne(t, s, fake, "hidden.md"), f, "exact")
			mustWrite(t, filepath.Join(fake, "deep", "n.md"))
			wantOne(t, resolveOne(t, s, fake, "n.md"), filepath.Join(fake, "deep", "n.md"), "name")
			noneUnder(t, "resolve from the folder", *seen, outside)
		})
	}
}

// --- Limits ---

func TestResolveBadRequests(t *testing.T) {
	s, h, _ := hostGitServer(t)
	rr := httptest.NewRecorder()
	s.handleFsResolve(rr, httptest.NewRequest(http.MethodGet, "/api/fs/resolve", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d, want 405", rr.Code)
	}
	toks33 := make([]string, 33)
	for i := range toks33 {
		toks33[i] = "f" + strconv.Itoa(i)
	}
	for _, c := range []struct {
		what string
		body any
	}{
		{"relative base", resolveBody{Base: "rel/dir", Tokens: []string{"f"}}},
		{"missing base", `{"tokens":["f"]}`},
		{"empty body", ""},
		{"not JSON", "{"},
		{"33 tokens", resolveBody{Base: h, Tokens: toks33}},
		{"over 24 KiB", resolveBody{Base: h, Tokens: []string{strings.Repeat("a", 25<<10)}}},
	} {
		if rr := resolveRaw(s, c.body); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: code %d, want 400 (%s)", c.what, rr.Code, rr.Body)
		}
	}
	// 32 tokens of 512 bytes fit.
	toks := make([]string, 32)
	for i := range toks {
		toks[i] = strings.Repeat(strconv.Itoa(i%10), 512)
	}
	code, out := resolvePost(t, s, resolveBody{Base: h, Tokens: toks})
	if code != http.StatusOK || len(out.Results) != 32 {
		t.Fatalf("32 x 512: code %d, %d results", code, len(out.Results))
	}
	// No tokens is an empty list, not null.
	if rr := resolveRaw(s, resolveBody{Base: h}); rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != `{"results":[],"truncated":false}` {
		t.Fatalf("no tokens: %d %s", rr.Code, rr.Body)
	}
}

func TestResolveDeadline(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		time.Sleep(1550 * time.Millisecond)
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })
	toks := []string{"a.md", "b.md", "c.md", "d/a.md", "e.md"}
	start := time.Now()
	code, out := resolvePost(t, s, resolveBody{Base: repo, Tokens: toks})
	d := time.Since(start)
	if code != http.StatusOK || !out.Truncated || len(out.Results) != len(toks) {
		t.Fatalf("code %d, %+v", code, out)
	}
	if d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
	// The token answered before the cut keeps its answer; the rest are empty.
	if len(out.Results[0].Candidates) != 1 {
		t.Fatalf("first token: %+v", out.Results[0])
	}
	for i, r := range out.Results[1:] {
		if r.Token != toks[i+1] || len(r.Candidates) != 0 {
			t.Fatalf("after the cut: %+v", r)
		}
	}
}

func TestResolveColdIndexWaitsNotEmpty(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	f := filepath.Join(repo, "deep", "er", "cold.md")
	mustWrite(t, f)
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		time.Sleep(300 * time.Millisecond)
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })
	code, out := resolvePost(t, s, resolveBody{Base: repo, Tokens: []string{"cold.md"}})
	if code != http.StatusOK || out.Truncated || len(out.Results) != 1 || len(out.Results[0].Candidates) != 1 || out.Results[0].Candidates[0].Path != f {
		t.Fatalf("code %d, %+v", code, out)
	}
}

func TestResolveTruncatedIndexSaysSo(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	for i := 0; i < 5; i++ {
		mustWrite(t, filepath.Join(repo, "d", "f"+strconv.Itoa(i)+".md"))
	}
	countNameWalks(t, func(b *walkBounds) { b.maxPaths = 2 })
	_, out := resolvePost(t, s, resolveBody{Base: repo, Tokens: []string{"nope.md"}})
	if !out.Truncated {
		t.Fatalf("a cut index must set truncated: %+v", out)
	}
	// An exact hit needs no index and says nothing about it.
	_, out = resolvePost(t, s, resolveBody{Base: repo, Tokens: []string{"d/f1.md"}})
	if out.Truncated || len(out.Results[0].Candidates) != 1 {
		t.Fatalf("exact: %+v", out)
	}
}

func TestResolveRouteIsProtected(t *testing.T) {
	s, h, _ := hostGitServer(t)
	s.AllowedHosts = []string{"example.com"}
	s.API = &API{Sessions: &mockSvc{}}
	s.Terminal = http.NotFoundHandler()
	mustWrite(t, filepath.Join(h, "plain", "f.md"))
	ck := issueCookie(t, s)
	h2 := s.Handler()
	body := func() *strings.Reader {
		b, _ := json.Marshal(resolveBody{Base: filepath.Join(h, "plain"), Tokens: []string{"f.md"}})
		return strings.NewReader(string(b))
	}
	rec := httptest.NewRecorder()
	h2.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/fs/resolve", body()))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credential: %d, want 401", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/fs/resolve", body())
	req.AddCookie(ck)
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h2.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign origin: %d, want 403", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/fs/resolve", body())
	req.AddCookie(ck)
	req.Header.Set("Origin", "http://example.com")
	rec = httptest.NewRecorder()
	h2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"match":"exact"`) {
		t.Fatalf("same origin: %d %s", rec.Code, rec.Body)
	}
}

// --- The worktree list behind checkoutsFor ---

// countWorktreeLists counts the registry reads checkoutsFor makes.
func countWorktreeLists(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := worktreesByActivity
	worktreesByActivity = func(common string, max, keep int, allow func(string) bool) []gitrepo.Worktree {
		n.Add(1)
		return old(common, max, keep, allow)
	}
	t.Cleanup(func() { worktreesByActivity = old })
	return &n
}

func TestCheckoutsForCachesWorktreeList(t *testing.T) {
	s, h, clk := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "a", "b")
	n := countWorktreeLists(t)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, wts[0])
	if !ok || !cs.repo || cs.top != wts[0] || cs.name != "a" || len(cs.others) != 2 || cs.others[0].dir != repo || cs.others[0].name != "" || cs.others[1].dir != wts[1] {
		t.Fatalf("checkoutsFor = %+v, %v", cs, ok)
	}
	s.checkoutsFor(p, repo)
	if n.Load() != 1 {
		t.Fatalf("registry read %d times within 5 s, want 1", n.Load())
	}
	// A new registration is seen at once: the registry folder changed.
	time.Sleep(10 * time.Millisecond)
	more := altRepo(t, repo, "c")
	cs, _ = s.checkoutsFor(p, repo)
	if n.Load() != 2 || len(cs.others) != 3 {
		t.Fatalf("after a new worktree: %d reads, others %+v", n.Load(), cs.others)
	}
	// alternates shares the list and so sees it too.
	mustWrite(t, filepath.Join(more[0], "c.md"))
	if got := altGet(t, s, repo, "c.md"); len(got) != 1 {
		t.Fatalf("alternates = %+v", got)
	}
	// Past 5 s the list is read again.
	clk.advance(5100 * time.Millisecond)
	s.checkoutsFor(p, repo)
	if n.Load() != 3 {
		t.Fatalf("after 5 s: %d reads, want 3", n.Load())
	}
}

// The list is keyed by the request's tree as well as the repository: servesByPath answers differently for a boxed
// request (its own root only) and a host one. A real host request never reaches a boxed tree's common dir
// (inGitTree refuses it first), so the key is driven directly, on one server and one common dir.
func TestWorktreeListKeyedByRequestTree(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "a")
	n := countWorktreeLists(t)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(repo, ".git")
	host, err := p.resolve(repo)
	if err != nil || host.Strict {
		t.Fatalf("host target %+v, %v", host, err)
	}
	inRepo := fsTarget{Root: repo, Rel: ".", Abs: repo, Strict: true}
	inHome := fsTarget{Root: h, Rel: ".", Abs: h, Strict: true}
	for i, c := range []struct {
		req   fsTarget
		reads int32
		dirs  int
	}{
		{host, 1, 1}, {host, 1, 1}, // the second host ask is the cached list
		{inRepo, 2, 1}, {inRepo, 2, 1},
		{inHome, 3, 1},
		{host, 3, 1},
	} {
		got := s.worktreeList(p, c.req, common)
		if n.Load() != c.reads || len(got) != c.dirs || got[0].Dir != wts[0] {
			t.Fatalf("ask %d (strict=%v root=%s): %d reads, %+v; want %d reads", i, c.req.Strict, c.req.Root, n.Load(), got, c.reads)
		}
	}
	// A boxed tree's list holds only dirs inside its own root.
	other := fsTarget{Root: filepath.Join(h, "elsewhere"), Rel: ".", Abs: filepath.Join(h, "elsewhere"), Strict: true}
	if got := s.worktreeList(p, other, common); n.Load() != 4 || len(got) != 0 {
		t.Fatalf("other boxed root: %d reads, %+v", n.Load(), got)
	}
}

// #364 under the cache: a worktree in an added root that is removed while the list is cached is judged by path under
// the live policy, never Lstat'ed, and never offered.
func TestCheckoutsForRejudgesCachedDirsByPath(t *testing.T) {
	home, extra, _ := rootsFixture(t)
	s := &Server{Home: home, Roots: fakeRoots{extra}}
	repo := filepath.Join(home, "repo")
	altRepo(t, repo)
	gd := filepath.Join(repo, ".git", "worktrees", "far")
	far := filepath.Join(extra, "far")
	mustWrite(t, filepath.Join(gd, "gitdir"), filepath.Join(far, ".git")+"\n")
	mustWrite(t, filepath.Join(far, ".git"), "gitdir: "+gd+"\n")
	mustWrite(t, filepath.Join(far, "f.txt"))
	n := countWorktreeLists(t)
	if got := altGet(t, s, repo, "f.txt"); len(got) != 1 || got[0].Path != filepath.Join(far, "f.txt") {
		t.Fatalf("while served: %+v", got)
	}
	s.Roots = fakeRoots{}
	seen := recordEval(t)
	if got := altGet(t, s, repo, "f.txt"); len(got) != 0 {
		t.Fatalf("after the root is removed: %+v", got)
	}
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	if cs, ok := s.checkoutsFor(p, repo); !ok || len(cs.others) != 0 {
		t.Fatalf("checkoutsFor = %+v", cs)
	}
	if n.Load() != 1 {
		t.Fatalf("registry read %d times: the cached list was not the one judged", n.Load())
	}
	noneUnder(t, "cached list", *seen, far)
}

func TestCheckoutsForNotARepo(t *testing.T) {
	s, h, _ := hostGitServer(t)
	plain := filepath.Join(h, "plain", "sub")
	mustMkdirAll(t, plain)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, plain)
	if !ok || cs.repo || cs.top != plain || cs.prefix != "." || cs.name != "" || cs.others != nil {
		t.Fatalf("got %+v, %v", cs, ok)
	}
	if _, ok := s.checkoutsFor(p, filepath.Join(h, "nope")); ok {
		t.Fatal("a missing base must be refused")
	}
}

// --- Step 4: other checkouts ---

// activeRepo makes a main checkout at top with n linked worktrees wt1..wtn, wt1 the most active (git's registry
// HEAD for wtI is I minutes old), returning their dirs in that order.
func activeRepo(t *testing.T, top string, n int) []string {
	t.Helper()
	names := make([]string, n)
	for i := range names {
		names[i] = "wt" + strconv.Itoa(i+1)
	}
	wts := altRepo(t, top, names...)
	now := time.Now()
	for i, name := range names {
		head := filepath.Join(top, ".git", "worktrees", name, "HEAD")
		mustWrite(t, head, "ref: refs/heads/"+name+"\n")
		setMtime(t, head, now.Add(-time.Duration(i+1)*time.Minute))
	}
	return wts
}

// resolveDetail resolves one token from base in detail mode and returns its result and the raw body.
func resolveDetail(t *testing.T, s *Server, base, tok string) (resolveResultResp, string) {
	t.Helper()
	raw := resolveOK(t, s, resolveBody{Base: base, Tokens: []string{tok}, Detail: true})
	var out resolveResp
	if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out.Results) != 1 {
		t.Fatalf("body = %s (%v)", raw, err)
	}
	return out.Results[0], raw
}

func TestResolveElsewhereOnlyOnMiss(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "wt1")
	f := filepath.Join(repo, "deep", "x.md")
	mustWrite(t, f)
	mustWrite(t, filepath.Join(wts[0], "deep", "x.md"))
	for tok, match := range map[string]string{"x.md": "name", "deep/x.md": "exact"} {
		r := resolveOne(t, s, repo, tok)
		if c := wantOne(t, r, f, match); r.Elsewhere || c.Worktree != "" {
			t.Fatalf("%s: %+v", tok, r)
		}
	}
}

func TestResolveElsewhereExactInAllCheckouts(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := activeRepo(t, repo, 12)
	f := filepath.Join(wts[11], "docs", "x.md")
	mustWrite(t, f)
	mustMkdirAll(t, filepath.Join(repo, "docs"))
	// From the top (top/t), and from docs/ (top/prefix/t).
	for _, c := range []struct{ base, tok string }{{repo, "docs/x.md"}, {filepath.Join(repo, "docs"), "x.md"}} {
		r := resolveOne(t, s, c.base, c.tok)
		got := wantOne(t, r, f, "exact")
		if !r.Elsewhere || got.Worktree != "wt12" || got.Rel != "docs/x.md" {
			t.Fatalf("%s from %s: %+v", c.tok, c.base, r)
		}
	}
}

func TestResolveElsewhereNameOnlyIn8MostActive(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := activeRepo(t, repo, 12)
	mustWrite(t, filepath.Join(wts[11], "deep", "n.md"))
	mustWrite(t, filepath.Join(wts[8], "deep", "n9.md"))
	far := filepath.Join(wts[7], "deep", "er", "m.md")
	mustWrite(t, far)
	// The main checkout is not active at all (no index, no HEAD): from a worktree it ranks last, after wt12.
	mustWrite(t, filepath.Join(repo, "deep", "main.md"))
	for _, tok := range []string{"n.md", "n9.md"} {
		if r := resolveOne(t, s, repo, tok); len(r.Candidates) != 0 {
			t.Fatalf("%s outside the 8 most active: %+v", tok, r)
		}
	}
	// An exact path is still found in the least active.
	if r := resolveOne(t, s, repo, "deep/n.md"); len(r.Candidates) != 1 || r.Candidates[0].Worktree != "wt12" {
		t.Fatalf("deep/n.md: %+v", r)
	}
	if r := resolveOne(t, s, wts[0], "main.md"); len(r.Candidates) != 0 {
		t.Fatalf("main.md from wt1, main ranked last: %+v", r)
	}
	for tok, match := range map[string]string{"m.md": "name", "er/m.md": "suffix"} {
		r := resolveOne(t, s, repo, tok)
		got := wantOne(t, r, far, match)
		if !r.Elsewhere || got.Worktree != "wt8" || got.Rel != "deep/er/m.md" {
			t.Fatalf("%s: %+v", tok, r)
		}
	}
}

// The main checkout ranks among the others by its own activity (the newest of <common>/index and HEAD, Lstat'ed,
// regular files only): a busy main checkout is searched by name from a worktree.
func TestCheckoutsForRanksMainByActivity(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := activeRepo(t, repo, 12)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	order := func() []string {
		s.wtLists = worktreeLists{}
		cs, ok := s.checkoutsFor(p, wts[0])
		if !ok {
			t.Fatal("checkoutsFor")
		}
		var got []string
		for _, o := range cs.others {
			got = append(got, filepath.Base(o.dir))
		}
		return got
	}
	if got := order(); len(got) != 12 || got[0] != "wt2" || got[11] != "repo" {
		t.Fatalf("idle main: %v", got)
	}
	head := filepath.Join(repo, ".git", "HEAD")
	mustWrite(t, head, "ref: refs/heads/main\n")
	setMtime(t, head, time.Now().Add(-150*time.Second)) // between wt2 (2 min) and wt3 (3 min)
	if got := order(); got[0] != "wt2" || got[1] != "repo" || got[2] != "wt3" {
		t.Fatalf("main HEAD 2.5 min old: %v", got)
	}
	// A link named index counts as nothing, however new its target.
	tgt := filepath.Join(h, "fresh")
	mustWrite(t, tgt)
	mustSymlink(t, tgt, filepath.Join(repo, ".git", "index"))
	if got := order(); got[1] != "repo" {
		t.Fatalf("a linked index moved main: %v", got)
	}
	mustWrite(t, filepath.Join(repo, "deep", "main.md"))
	r := resolveOne(t, s, wts[0], "main.md")
	if c := wantOne(t, r, filepath.Join(repo, "deep", "main.md"), "name"); !r.Elsewhere || c.Worktree != "" {
		t.Fatalf("busy main by name: %+v", r)
	}
}

// --- Detail mode ---

func TestResolveDetailMergesIdenticalCopies(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "wt1", "wt2", "wt3")
	now := time.Now().Truncate(time.Second)
	for i, wt := range wts {
		f := filepath.Join(wt, "deep", "s.md")
		mustWrite(t, f, "same text\n")
		setMtime(t, f, now.Add(time.Duration(i)*time.Second))
	}
	r, _ := resolveDetail(t, s, repo, "s.md")
	if len(r.Candidates) != 1 || !r.Elsewhere || r.More {
		t.Fatalf("detail: %+v", r)
	}
	if c := r.Candidates[0]; c.Path != filepath.Join(wts[2], "deep", "s.md") || c.Same != 2 || c.Worktree != "wt3" || c.Mtime != now.Add(2*time.Second).Unix() {
		t.Fatalf("kept %+v, want wt3's with same 2", c)
	}
	// A hover never compares: three candidates, same 0.
	r = resolveOne(t, s, repo, "s.md")
	if len(r.Candidates) != 3 || r.Candidates[0].Same != 0 {
		t.Fatalf("hover: %+v", r)
	}
}

func TestResolveDetailKeepsDifferentCopies(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "wt1", "wt2", "wt3")
	mustWrite(t, filepath.Join(wts[0], "deep", "s.md"), "one\n")
	mustWrite(t, filepath.Join(wts[1], "deep", "s.md"), "two\n")
	// The same bytes at another repository-relative path are another file.
	mustWrite(t, filepath.Join(wts[2], "other", "s.md"), "one\n")
	r, _ := resolveDetail(t, s, repo, "s.md")
	if len(r.Candidates) != 3 {
		t.Fatalf("two versions and another path: %+v", r)
	}
	for _, c := range r.Candidates {
		if c.Same != 0 {
			t.Fatalf("merged: %+v", r)
		}
	}
}

func TestResolveDetailLargeFilesBySizeAndMtime(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "wt1", "wt2")
	at := time.Now().Add(-time.Hour)
	var fs []string
	for i, wt := range wts {
		f := filepath.Join(wt, "big", "blob.bin")
		// Over the 2 MiB text limit, equal sizes, different bytes: only size and mtime are compared.
		mustWrite(t, f, strings.Repeat(strconv.Itoa(i), maxTextBytes+1))
		setMtime(t, f, at)
		fs = append(fs, f)
	}
	if r, _ := resolveDetail(t, s, repo, "blob.bin"); len(r.Candidates) != 1 || r.Candidates[0].Same != 1 {
		t.Fatalf("equal size and mtime: %+v", r)
	}
	setMtime(t, fs[1], at.Add(time.Second))
	if r, _ := resolveDetail(t, s, repo, "blob.bin"); len(r.Candidates) != 2 {
		t.Fatalf("another mtime: %+v", r)
	}
	// At the limit the bytes decide, whatever the mtimes.
	for i, f := range fs {
		mustWrite(t, f, strings.Repeat(strconv.Itoa(i), maxTextBytes))
		setMtime(t, f, at)
	}
	if r, _ := resolveDetail(t, s, repo, "blob.bin"); len(r.Candidates) != 2 {
		t.Fatalf("2 MiB, different bytes: %+v", r)
	}
}

// differFixture: C0 (the main checkout) holds docs/x.md at t; wt1 a different copy at t+1, wt2 an identical copy at
// t+2, wt3 a different copy at t-1.
func differFixture(t *testing.T) (s *Server, h, repo string, wts []string, at time.Time) {
	t.Helper()
	s, h, _ = hostGitServer(t)
	repo = filepath.Join(h, "repo")
	wts = altRepo(t, repo, "wt1", "wt2", "wt3")
	at = time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, c := range []struct {
		dir, text string
		d         time.Duration
	}{{repo, "v0\n", 0}, {wts[0], "v1\n", time.Second}, {wts[1], "v0\n", 2 * time.Second}, {wts[2], "v3\n", -time.Second}} {
		f := filepath.Join(c.dir, "docs", "x.md")
		mustWrite(t, f, c.text)
		setMtime(t, f, at.Add(c.d))
	}
	return s, h, repo, wts, at
}

func TestResolveDifferNewerDifferentOnly(t *testing.T) {
	s, _, repo, wts, at := differFixture(t)
	r, _ := resolveDetail(t, s, repo, "docs/x.md")
	c := wantOne(t, r, filepath.Join(repo, "docs", "x.md"), "exact")
	want := altCand{Path: filepath.Join(wts[0], "docs", "x.md"), Worktree: "wt1", Mtime: at.Add(time.Second).Unix()}
	if r.Elsewhere || len(c.Differ) != 1 || c.Differ[0] != want {
		t.Fatalf("differ = %+v, want [%+v]", c.Differ, want)
	}
	// From wt3 (the oldest copy) every other copy is newer and different, the main checkout's offered as "",
	// newest first.
	setMtime(t, filepath.Join(repo, "docs", "x.md"), at.Add(5*time.Second))
	r, _ = resolveDetail(t, s, wts[2], "x.md")
	c = wantOne(t, r, filepath.Join(wts[2], "docs", "x.md"), "name")
	if len(c.Differ) != 3 || c.Differ[0].Worktree != "" || c.Differ[0].Mtime != at.Add(5*time.Second).Unix() || c.Differ[1].Worktree != "wt2" || c.Differ[2].Worktree != "wt1" {
		t.Fatalf("from wt3: %+v", c.Differ)
	}
}

// A newer copy that cannot be read as a regular file through the policy is never offered, and never blocks.
func TestResolveDifferSkipsUnreadable(t *testing.T) {
	s, h, repo, _, at := differFixture(t)
	wt4 := altRepo(t, repo, "wt4")[0]
	mustMkdirAll(t, filepath.Join(wt4, "docs"))
	fifo := filepath.Join(wt4, "docs", "x.md")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	setMtime(t, fifo, at.Add(time.Hour))
	wt5 := altRepo(t, repo, "wt5")[0]
	mustWrite(t, filepath.Join(h, "outside.md"), "v9\n")
	mustMkdirAll(t, filepath.Join(wt5, "docs"))
	mustSymlink(t, filepath.Join(h, "outside.md"), filepath.Join(wt5, "docs", "x.md"))
	done := make(chan resolveResultResp, 1)
	go func() {
		r, _ := resolveDetail(t, s, repo, "docs/x.md")
		done <- r
	}()
	select {
	case r := <-done:
		if len(r.Candidates) != 1 || len(r.Candidates[0].Differ) != 1 || r.Candidates[0].Differ[0].Worktree != "wt1" {
			t.Fatalf("differ = %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
}

func TestResolveNoDifferOnHover(t *testing.T) {
	s, _, repo, _, _ := differFixture(t)
	raw := resolveOK(t, s, resolveBody{Base: repo, Tokens: []string{"docs/x.md", "x.md"}})
	if strings.Contains(raw, "differ") || strings.Count(raw, `"path"`) != 2 {
		t.Fatalf("hover: %s", raw)
	}
	// Detail mode with nothing to offer omits the key too.
	s, _, repo, _, at := differFixture(t)
	setMtime(t, filepath.Join(repo, "docs", "x.md"), at.Add(time.Hour))
	if _, raw := resolveDetail(t, s, repo, "docs/x.md"); strings.Contains(raw, "differ") {
		t.Fatalf("detail, newest in C0: %s", raw)
	}
}

func TestSameFileRefusals(t *testing.T) {
	s, h, _ := hostGitServer(t)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	req, err := p.resolve(h)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := filepath.Join(h, "a.txt"), filepath.Join(h, "b.txt"), filepath.Join(h, "c.txt")
	mustWrite(t, a, "x\n")
	mustWrite(t, b, "x\n")
	mustWrite(t, c, "y\n")
	if !sameFile(p, req, a, b) || sameFile(p, req, a, c) {
		t.Fatal("plain files")
	}
	out, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(out, "a.txt"), "x\n")
	mustSymlink(t, a, filepath.Join(h, "link.txt"))
	fifo := filepath.Join(h, "fifo.txt")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	seen := recordEval(t)
	for _, other := range []string{filepath.Join(out, "a.txt"), filepath.Join(h, "link.txt"), fifo, filepath.Join(h, "nope.txt"), h} {
		done := make(chan bool, 1)
		go func() { done <- sameFile(p, req, a, other) || sameFile(p, req, other, a) }()
		select {
		case got := <-done:
			if got {
				t.Errorf("sameFile(%s) = true", other)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("blocked on %s", other)
		}
	}
	noneUnder(t, "sameFile", *seen, out)
}

// --- Step 4 and detail mode: refusals ---

// A registry entry whose checkout lies outside the policy is judged by its text and dropped: nothing there is
// stat'ed, offered as elsewhere, or listed as a different version.
func TestResolveElsewhereRegistryOutsidePolicy(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	altRepo(t, repo)
	out, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gd := filepath.Join(repo, ".git", "worktrees", "far")
	mustMkdirAll(t, gd)
	wt := filepath.Join(out, "far")
	mustWrite(t, filepath.Join(wt, ".git"), "gitdir: "+gd+"\n")
	mustWrite(t, filepath.Join(gd, "gitdir"), filepath.Join(wt, ".git")+"\n")
	mustWrite(t, filepath.Join(gd, "HEAD"), "ref: refs/heads/far\n")
	mustWrite(t, filepath.Join(wt, "f.txt"), "far\n")
	mustWrite(t, filepath.Join(wt, "deep", "g.txt"), "far\n")
	mustWrite(t, filepath.Join(wt, "c0.txt"), "newer and different\n")
	c0 := filepath.Join(repo, "c0.txt")
	mustWrite(t, c0, "old\n")
	setMtime(t, c0, time.Now().Add(-time.Hour))
	mustMkdirAll(t, filepath.Join(h, "empty"))
	seen := recordEval(t)
	toks := []string{"f.txt", "g.txt", "deep/g.txt"}
	sameBodyAsMissing(t, s, "hover", resolveBody{Base: repo, Tokens: toks}, resolveBody{Base: filepath.Join(h, "empty"), Tokens: toks})
	sameBodyAsMissing(t, s, "detail", resolveBody{Base: repo, Tokens: toks, Detail: true}, resolveBody{Base: filepath.Join(h, "empty"), Tokens: toks, Detail: true})
	r, _ := resolveDetail(t, s, repo, "c0.txt")
	if c := wantOne(t, r, c0, "exact"); len(c.Differ) != 0 {
		t.Fatalf("differ from outside: %+v", c.Differ)
	}
	noneUnder(t, "resolve", *seen, out)
}

// Mirrors TestAltSymlinkedWorktreeEntrySkipped: a registered checkout reached through a link is no other checkout.
func TestResolveSymlinkedWorktreeSkipped(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	altRepo(t, repo)
	real := filepath.Join(h, "elsewhere")
	gd := filepath.Join(repo, ".git", "worktrees", "l")
	mustMkdirAll(t, gd)
	link := filepath.Join(repo, ".claude", "worktrees", "l")
	mustWrite(t, filepath.Join(real, ".git"), "gitdir: "+gd+"\n")
	mustWrite(t, filepath.Join(gd, "gitdir"), filepath.Join(link, ".git")+"\n")
	mustWrite(t, filepath.Join(real, "f.txt"), "l\n")
	mustWrite(t, filepath.Join(real, "deep", "g.txt"), "l\n")
	mustWrite(t, filepath.Join(real, "c0.txt"), "newer and different\n")
	c0 := filepath.Join(repo, "c0.txt")
	mustWrite(t, c0, "old\n")
	setMtime(t, c0, time.Now().Add(-time.Hour))
	mustMkdirAll(t, filepath.Join(repo, ".claude", "worktrees"))
	mustSymlink(t, real, link)
	mustMkdirAll(t, filepath.Join(h, "empty"))
	toks := []string{"f.txt", "g.txt", "deep/g.txt"}
	sameBodyAsMissing(t, s, "linked worktree", resolveBody{Base: repo, Tokens: toks, Detail: true}, resolveBody{Base: filepath.Join(h, "empty"), Tokens: toks, Detail: true})
	r, _ := resolveDetail(t, s, repo, "c0.txt")
	if c := wantOne(t, r, c0, "exact"); len(c.Differ) != 0 {
		t.Fatalf("differ through a link: %+v", c.Differ)
	}
}

// Step 4 counts against the request's budget: an other checkout's cold index is not built when less than a build's
// budget is left; the answer says it was cut. With the time for it, the same miss builds them.
func TestResolveElsewhereSkipsColdIndexNearDeadline(t *testing.T) {
	s, h, _ := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "wt1")
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	f := filepath.Join(wts[0], "deep", "w.md")
	mustWrite(t, f)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, repo)
	if !ok {
		t.Fatal("checkoutsFor")
	}
	s.nameSnapshot(cs.top, false) // C0 warm and fresh
	walks := countNameWalks(t, nil)
	res, trunc := s.resolveTokens(context.Background(), p, cs, []string{"w.md"}, false, time.Now().Add(500*time.Millisecond))
	if walks.Load() != 0 || !trunc || len(res[0].Candidates) != 0 {
		t.Fatalf("near the deadline: walks %d, truncated %v, %+v", walks.Load(), trunc, res)
	}
	res, trunc = s.resolveTokens(context.Background(), p, cs, []string{"w.md"}, false, time.Now().Add(resolveBudget))
	if walks.Load() != 1 || trunc || len(res[0].Candidates) != 1 || res[0].Candidates[0].Path != f || !res[0].Elsewhere {
		t.Fatalf("with time: walks %d, truncated %v, %+v", walks.Load(), trunc, res)
	}
}

// A C0 search cut for time may have missed C0's own copy, so step 4 does not answer in its place.
func TestResolveElsewhereNotAfterCutC0Search(t *testing.T) {
	s, h, clk := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "wt1")
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	mustWrite(t, filepath.Join(wts[0], "deep", "late.md"))
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, repo)
	if !ok {
		t.Fatal("checkoutsFor")
	}
	s.nameSnapshot(cs.top, false)
	s.nameSnapshot(wts[0], false)
	mustWrite(t, filepath.Join(repo, "deep", "late.md")) // after C0's index was built
	clk.advance(3 * time.Second)                         // a miss would now rebuild C0's index
	res, trunc := s.resolveTokens(context.Background(), p, cs, []string{"late.md"}, false, time.Now().Add(500*time.Millisecond))
	if !trunc || len(res[0].Candidates) != 0 || res[0].Elsewhere {
		t.Fatalf("truncated %v, %+v", trunc, res)
	}
}

// A copy that cannot be compared (here C0's own file is gone by then) is neither the same nor offered as different.
func TestDifferSkipsWhatItCannotCompare(t *testing.T) {
	s, _, repo, _, _ := differFixture(t)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, repo)
	if !ok {
		t.Fatal("checkoutsFor")
	}
	res, _ := s.resolveTokens(context.Background(), p, cs, []string{"docs/x.md"}, false, time.Now().Add(resolveBudget))
	c := res[0].Candidates[0]
	if err := os.Remove(c.Path); err != nil {
		t.Fatal(err)
	}
	if got, trunc := differFor(context.Background(), p, cs, c, time.Now().Add(resolveBudget)); got != nil || trunc {
		t.Fatalf("differ = %+v, truncated %v", got, trunc)
	}
}

// --- Fix round 1 ---

// The merge checks the cut before every comparison, not only before each candidate: a box that plants one path in
// many worktrees, each copy different, cannot carry the request past its deadline inside one candidate's comparisons.
func TestMergeSameStopsBetweenComparisons(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	wts := altRepo(t, repo, "wt1", "wt2", "wt3", "wt4", "wt5", "wt6")
	for i, wt := range wts {
		mustWrite(t, filepath.Join(wt, "deep", "s.md"), "version "+strconv.Itoa(i)+"\n")
	}
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, repo)
	if !ok {
		t.Fatal("checkoutsFor")
	}
	res, _ := s.resolveTokens(context.Background(), p, cs, []string{"s.md"}, false, time.Now().Add(resolveBudget))
	cands := res[0].Candidates
	if len(cands) != len(wts) {
		t.Fatalf("hover: %+v", res)
	}
	// Each comparison opens both files, Lstat'ing each one's name once. The deadline passes during the second
	// comparison, the first of the third candidate's: the next comparison must not start.
	deadline := time.Now().Add(time.Second)
	var opens int
	old := lstatFS
	lstatFS = func(p string) (os.FileInfo, error) {
		if filepath.Base(p) == "s.md" {
			if opens++; opens == 4 {
				time.Sleep(time.Until(deadline) + 10*time.Millisecond)
			}
		}
		return old(p)
	}
	t.Cleanup(func() { lstatFS = old })
	out, trunc := mergeSame(context.Background(), p, cs.req, cands, deadline)
	if opens != 4 || !trunc || len(out) != len(cands) {
		t.Fatalf("opens %d, truncated %v, %d of %d kept", opens, trunc, len(out), len(cands))
	}
	for i, c := range out {
		if c.Same != 0 || c.Path != cands[i].Path {
			t.Fatalf("merged past the cut: %+v", out)
		}
	}
}

// An exact path is judged by its text before anything is stat'ed: a token naming a file under a denied folder, in
// C0 or in another checkout, touches nothing there.
func TestResolveExactSkipsRefusedPaths(t *testing.T) {
	s, h, _ := boxedServer(t)
	proj := filepath.Join(h, "proj")
	wts := altRepo(t, proj, "wt1")
	mustWrite(t, filepath.Join(proj, "secret", "x", "s.txt"))
	mustWrite(t, filepath.Join(wts[0], "secret", "y.txt"))
	s.BoxTrees = func() BoxTrees {
		return BoxTrees{Denied: []string{filepath.Join(h, "data"), filepath.Join(proj, "secret"), filepath.Join(wts[0], "secret")}, Contained: []string{filepath.Join(h, "ws")}}
	}
	// The name indexes are built first: this test is about the lookups, not the walks.
	s.nameSnapshot(proj, false)
	s.nameSnapshot(wts[0], false)
	seen := recordEval(t)
	for _, detail := range []bool{false, true} {
		raw := resolveOK(t, s, resolveBody{Base: proj, Tokens: []string{"secret/x/s.txt", "secret/y.txt", "x/s.txt", "y.txt"}, Detail: detail})
		if strings.Contains(raw, `"path"`) {
			t.Fatalf("detail %v: %s", detail, raw)
		}
	}
	noneUnder(t, "resolve in C0", *seen, filepath.Join(proj, "secret"))
	noneUnder(t, "resolve elsewhere", *seen, filepath.Join(wts[0], "secret"))
}

// differ opens C0's file once per candidate, not once per other checkout.
func TestDifferReadsC0Once(t *testing.T) {
	s, _, repo, _, _ := differFixture(t)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, repo)
	if !ok {
		t.Fatal("checkoutsFor")
	}
	res, _ := s.resolveTokens(context.Background(), p, cs, []string{"docs/x.md"}, false, time.Now().Add(resolveBudget))
	c := res[0].Candidates[0]
	seen := recordEval(t)
	got, _ := differFor(context.Background(), p, cs, c, time.Now().Add(resolveBudget))
	n := 0
	for _, x := range *seen {
		if x == c.Path {
			n++
		}
	}
	if len(got) != 1 || n != 1 {
		t.Fatalf("differ %+v, C0 opened %d times", got, n)
	}
}

// A request whose client is gone (an aborted hover, a superseded query) stops: no token after the cancel is worked on.
func TestResolveTokensStopWhenTheRequestIsCancelled(t *testing.T) {
	s, h, _ := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := s.checkoutsFor(p, repo)
	if !ok {
		t.Fatal("checkoutsFor")
	}
	// Cancelled before the first token: none is worked on (an exact path would answer at once, a bare name would walk).
	walks := countNameWalks(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, trunc := s.resolveTokens(ctx, p, cs, []string{"d/a.md", "a.md", "nope.md"}, false, time.Now().Add(resolveBudget))
	if walks.Load() != 0 || !trunc || len(res) != 3 {
		t.Fatalf("walks %d, truncated %v, %+v", walks.Load(), trunc, res)
	}
	for _, r := range res {
		if len(r.Candidates) != 0 {
			t.Fatalf("a token was answered after the cancel: %+v", r)
		}
	}
	// Cancelled while the first token waits for a cold index: that wait ends, and "d/a.md" after it (which an exact path
	// would answer without an index) is not worked on either.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		cancel2()
		time.Sleep(200 * time.Millisecond)
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })
	start := time.Now()
	res, trunc = s.resolveTokens(ctx2, p, cs, []string{"a.md", "d/a.md"}, false, time.Now().Add(resolveBudget))
	if !trunc || time.Since(start) > 150*time.Millisecond || len(res[0].Candidates) != 0 || len(res[1].Candidates) != 0 {
		t.Fatalf("truncated %v in %v: %+v", trunc, time.Since(start), res)
	}
}

// The handler of a request that is already cancelled answers without panicking and writes nothing past its return.
func TestResolveHandlerCancelledRequest(t *testing.T) {
	s, h, _ := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	j, _ := json.Marshal(resolveBody{Base: repo, Tokens: []string{"a.md", "d/a.md"}})
	rr := httptest.NewRecorder()
	s.handleFsResolve(rr, httptest.NewRequest(http.MethodPost, "/api/fs/resolve", strings.NewReader(string(j))).WithContext(ctx))
	var out resolveResp
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil || len(out.Results) != 2 || !out.Truncated {
		t.Fatalf("code %d body %s (%v)", rr.Code, rr.Body, err)
	}
}

// A .git FILE (a submodule's pointer, or a linked worktree's when the walk starts inside it) is machine-managed: the name index does not hold it, so the bare
// name resolves to nothing. The walk itself still lists it (Go to file's own file index shares that walk; only the name index the resolver uses drops it), which the test pins so a
// change to the walk cannot pass for this one.
func TestResolveNameIndexSkipsGitFiles(t *testing.T) {
	s, h, _ := newNameTestServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	pointer := filepath.Join(repo, "sub", "deeper", ".git")
	if err := os.MkdirAll(filepath.Dir(pointer), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointer, []byte("gitdir: ../../.git/modules/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	walked := 0
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		files, trunc, dirs, dtrunc := walkTree(b)
		for _, f := range files {
			if filepath.Base(f.rel) == ".git" {
				walked++
			}
		}
		return files, trunc, dirs, dtrunc
	}
	t.Cleanup(func() { nameWalk = old })
	for _, tok := range []string{".git", "deeper/.git"} {
		if r := resolveOne(t, s, repo, tok); len(r.Candidates) != 0 {
			t.Fatalf("%s resolved to %+v", tok, r.Candidates)
		}
	}
	if walked == 0 {
		t.Fatal("the walk no longer lists a .git file: this test pins the wrong layer")
	}
	// Other names in the same folder still resolve.
	wantOne(t, resolveOne(t, s, repo, "a.md"), filepath.Join(repo, "d", "a.md"), "name")
}
