package web

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// #439: the link resolver confirms a candidate for a host (unboxed) request the way /api/fs/read serves it: a link the
// host owns is followed, inside the served folders. A boxed request keeps the link-free rule, so a link a box planted
// is never followed. In both, a refused token answers exactly as a missing one.

// servedByFileAPI fails the test for a candidate that /api/fs/read would not serve: the resolver must never answer
// beyond what the file API serves for the same request.
func servedByFileAPI(t *testing.T, s *Server, what string, cands ...resolveCandResp) {
	t.Helper()
	for _, c := range cands {
		if rr := fsGet(s.handleFsRead, "/api/fs/read", c.Path, "meta=1"); rr.Code != http.StatusOK {
			t.Errorf("%s: resolved %s but /api/fs/read answers %d (%s)", what, c.Path, rr.Code, rr.Body)
		}
	}
}

// hostLinkRepo is a host repository the way a real one links docs, scripts and folders.
func hostLinkRepo(t *testing.T) (s *Server, h, repo string) {
	t.Helper()
	s, h, _ = hostGitServer(t)
	repo = filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "AGENTS.md"), "agents\n")
	mustSymlink(t, "AGENTS.md", filepath.Join(repo, "CLAUDE.md"))
	mustWrite(t, filepath.Join(repo, "tools", "ratelimits.sh"), "#!/bin/sh\n")
	mustMkdirAll(t, filepath.Join(repo, "scripts"))
	mustSymlink(t, "../tools/ratelimits.sh", filepath.Join(repo, "scripts", "statusline.sh"))
	mustWrite(t, filepath.Join(repo, "realdir", "inner.md"))
	mustSymlink(t, "realdir", filepath.Join(repo, "ldir"))
	mustSymlink(t, filepath.Join(repo, "AGENTS.md"), filepath.Join(repo, "abs.md"))
	// A folder the host linked in from elsewhere in the served home.
	mustWrite(t, filepath.Join(h, "notes", "n.md"))
	mustSymlink(t, filepath.Join(h, "notes"), filepath.Join(repo, "notes"))
	return s, h, repo
}

func TestResolveHostFollowsLinks(t *testing.T) {
	s, _, repo := hostLinkRepo(t)
	for _, c := range []struct{ base, tok, want string }{
		{repo, "CLAUDE.md", filepath.Join(repo, "CLAUDE.md")},
		{repo, "scripts/statusline.sh", filepath.Join(repo, "scripts", "statusline.sh")},
		{filepath.Join(repo, "scripts"), "statusline.sh", filepath.Join(repo, "scripts", "statusline.sh")},
		{filepath.Join(repo, "scripts"), "CLAUDE.md", filepath.Join(repo, "CLAUDE.md")},
		{repo, "ldir/inner.md", filepath.Join(repo, "ldir", "inner.md")},
		{repo, "abs.md", filepath.Join(repo, "abs.md")},
		{repo, "notes/n.md", filepath.Join(repo, "notes", "n.md")},
		{repo, "./scripts/../ldir/inner.md", filepath.Join(repo, "ldir", "inner.md")},
	} {
		r := resolveOne(t, s, c.base, c.tok)
		got := wantOne(t, r, c.want, "exact")
		if got.Rel != strings.TrimPrefix(c.want, repo+"/") {
			t.Errorf("%s: rel = %q", c.tok, got.Rel)
		}
		servedByFileAPI(t, s, c.tok, got)
	}
	// The mtime is the target's, as the file API reports it.
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	setMtime(t, filepath.Join(repo, "AGENTS.md"), at)
	if got := wantOne(t, resolveOne(t, s, repo, "CLAUDE.md"), filepath.Join(repo, "CLAUDE.md"), "exact"); got.Mtime != at.Unix() {
		t.Errorf("mtime = %d, want %d", got.Mtime, at.Unix())
	}
	// The name index lists a link to a file but never walks a link to a folder: a bare name finds the file link, and
	// the real file below a folder link once, at its real path.
	wantOne(t, resolveOne(t, s, repo, "statusline.sh"), filepath.Join(repo, "scripts", "statusline.sh"), "name")
	wantOne(t, resolveOne(t, s, repo, "scripts/statusline.sh"), filepath.Join(repo, "scripts", "statusline.sh"), "exact")
	wantOne(t, resolveOne(t, s, repo, "inner.md"), filepath.Join(repo, "realdir", "inner.md"), "name")
	if r := resolveOne(t, s, repo, "n.md"); len(r.Candidates) != 0 {
		t.Errorf("a name below a folder link is not walked: %+v", r)
	}
	servedByFileAPI(t, s, "by name", wantOne(t, resolveOne(t, s, repo, "statusline.sh"), filepath.Join(repo, "scripts", "statusline.sh"), "name"))
}

// A link to a file in another served folder, or into a folder link, is the host's: followed, never walked into by name.
func TestResolveHostLinkedFolderNotWalked(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(h, "elsewhere", "deep", "only.md"))
	mustWrite(t, filepath.Join(h, "outside.md"))
	mustSymlink(t, filepath.Join(h, "elsewhere"), filepath.Join(repo, "lnk"))
	mustMkdirAll(t, filepath.Join(repo, "l"))
	mustSymlink(t, filepath.Join(h, "outside.md"), filepath.Join(repo, "l", "out.md"))
	for _, c := range []struct{ tok, want, match string }{
		{"lnk/deep/only.md", filepath.Join(repo, "lnk", "deep", "only.md"), "exact"},
		{"l/out.md", filepath.Join(repo, "l", "out.md"), "exact"},
		{"out.md", filepath.Join(repo, "l", "out.md"), "name"},
	} {
		got := wantOne(t, resolveOne(t, s, repo, c.tok), c.want, c.match)
		servedByFileAPI(t, s, c.tok, got)
	}
	for _, tok := range []string{"only.md", "deep/only.md"} {
		if r := resolveOne(t, s, repo, tok); len(r.Candidates) != 0 {
			t.Errorf("%s below a folder link was found by name: %+v", tok, r)
		}
	}
}

// A link inside another checkout is followed too (step 4), and detail's comparisons open the copies the same way.
func TestResolveHostFollowsLinksElsewhere(t *testing.T) {
	s, _, repo := hostLinkRepo(t)
	wts := altRepo(t, repo, "wt1", "wt2")
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, wt := range wts {
		mustWrite(t, filepath.Join(wt, "docs", "real.md"), "same\n")
		mustSymlink(t, "real.md", filepath.Join(wt, "docs", "lnk.md"))
		setMtime(t, filepath.Join(wt, "docs", "real.md"), at)
	}
	// Only in other checkouts, reached through a link: exact (elsewhere), merged when identical.
	r, _ := resolveDetail(t, s, repo, "docs/lnk.md")
	if !r.Elsewhere || len(r.Candidates) != 1 || r.Candidates[0].Same != 1 || r.Candidates[0].Match != "exact" {
		t.Fatalf("elsewhere: %+v", r)
	}
	servedByFileAPI(t, s, "elsewhere", r.Candidates...)
	// Different content in wt2 is not merged.
	if err := os.WriteFile(filepath.Join(wts[1], "docs", "real.md"), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, _ = resolveDetail(t, s, repo, "docs/lnk.md")
	if len(r.Candidates) != 2 || r.Candidates[0].Same != 0 {
		t.Fatalf("different copies: %+v", r)
	}
	// The session's own copy is a link; a newer, different copy in another checkout, itself a link, is offered.
	mustWrite(t, filepath.Join(repo, "docs", "real.md"), "mine\n")
	mustSymlink(t, "real.md", filepath.Join(repo, "docs", "lnk.md"))
	setMtime(t, filepath.Join(repo, "docs", "real.md"), at.Add(-time.Hour))
	r, _ = resolveDetail(t, s, repo, "docs/lnk.md")
	c := wantOne(t, r, filepath.Join(repo, "docs", "lnk.md"), "exact")
	if r.Elsewhere || len(c.Differ) != 2 {
		t.Fatalf("differ through links: %+v", r)
	}
}

// A boxed request never follows a link: the box chose where it leads (#364).
func TestResolveBoxedLinksStillRefused(t *testing.T) {
	s, h, ws := boxedServer(t)
	mainRepo(t, ws)
	mustWrite(t, filepath.Join(ws, "AGENTS.md"), "agents\n")
	mustSymlink(t, "AGENTS.md", filepath.Join(ws, "CLAUDE.md"))
	mustWrite(t, filepath.Join(ws, "realdir", "inner.md"))
	mustSymlink(t, "realdir", filepath.Join(ws, "ldir"))
	mustMkdirAll(t, filepath.Join(ws, "l"))
	mustSymlink(t, filepath.Join(ws, "AGENTS.md"), filepath.Join(ws, "l", "abs.md"))
	// Links out of the workspace, to a host file and to a host folder.
	mustWrite(t, filepath.Join(h, "outside.md"))
	mustWrite(t, filepath.Join(h, "outdir", "o.md"))
	mustSymlink(t, filepath.Join(h, "outside.md"), filepath.Join(ws, "l", "out.md"))
	mustSymlink(t, filepath.Join(h, "outdir"), filepath.Join(ws, "odir"))
	// A refused link answers byte for byte as a missing one.
	req := resolveBody{Base: ws, Tokens: []string{"CLAUDE.md", "ldir/inner.md", "l/abs.md", "l/out.md", "odir/o.md"}}
	got := resolveOK(t, s, req)
	for _, l := range []string{"CLAUDE.md", "ldir", "l/abs.md", "l/out.md", "odir"} {
		os.Remove(filepath.Join(ws, l))
	}
	s.nameIdx = nameCache{}
	if want := resolveOK(t, s, req); got != want || strings.Contains(got, `"path"`) {
		t.Fatalf("boxed links: %s\nmissing: %s", got, want)
	}
}

// A boxed workspace holding a link to a host file is the same: the host's own link-following never applies to a
// boxed base, and the detail comparisons keep the link-free open for it.
func TestSameFileFollowsHostLinksOnly(t *testing.T) {
	s, h, ws := boxedServer(t)
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(h, "a.txt")
	mustWrite(t, a, "x\n")
	mustSymlink(t, a, filepath.Join(h, "link.txt"))
	hostReq, err := p.resolve(h)
	if err != nil {
		t.Fatal(err)
	}
	if !sameFile(p, hostReq, a, filepath.Join(h, "link.txt")) {
		t.Error("a host link to the same content is the same")
	}
	b := filepath.Join(ws, "b.txt")
	mustWrite(t, b, "x\n")
	mustSymlink(t, b, filepath.Join(ws, "link.txt"))
	boxReq, err := p.resolve(ws)
	if err != nil {
		t.Fatal(err)
	}
	if !sameFile(p, boxReq, b, b) || sameFile(p, boxReq, b, filepath.Join(ws, "link.txt")) || sameFile(p, boxReq, filepath.Join(ws, "link.txt"), b) {
		t.Error("a boxed link is never opened")
	}
}

// Every way a host link can lead somewhere /api/fs/read refuses, or that is not a regular file, answers as a missing
// name. The control: a plain link beside them resolves, so the refusals are not a broken fixture.
func TestResolveHostLinksRefusedLikeMissing(t *testing.T) {
	s, h, ws := boxedServer(t)
	proj := filepath.Join(h, "proj")
	mainRepo(t, proj)
	mustWrite(t, filepath.Join(proj, "real.md"), "r\n")
	mustSymlink(t, "real.md", filepath.Join(proj, "ok.md"))
	// Into a denied folder, as a file and as a folder.
	mustSymlink(t, filepath.Join(h, "data", "cookie.secret"), filepath.Join(proj, "denied.md"))
	mustSymlink(t, filepath.Join(h, "data"), filepath.Join(proj, "ddir"))
	// Into a box workspace, as a file and as a folder.
	mustWrite(t, filepath.Join(ws, "inbox.md"))
	mustWrite(t, filepath.Join(ws, "sub", "s.md"))
	mustSymlink(t, filepath.Join(ws, "inbox.md"), filepath.Join(proj, "box.md"))
	mustSymlink(t, filepath.Join(ws, "sub"), filepath.Join(proj, "boxdir"))
	// Out of every served folder.
	out, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(out, "f.md"))
	mustWrite(t, filepath.Join(out, "d", "g.md"))
	mustSymlink(t, filepath.Join(out, "f.md"), filepath.Join(proj, "out.md"))
	mustSymlink(t, filepath.Join(out, "d"), filepath.Join(proj, "outdir"))
	// A relative link that climbs out of home.
	mustSymlink(t, "../../../../../../../../etc/hostname", filepath.Join(proj, "climb.md"))
	// Not a regular file, a loop, a dangling link, a link to a folder.
	mustSymlink(t, "loopb.md", filepath.Join(proj, "loopa.md"))
	mustSymlink(t, "loopa.md", filepath.Join(proj, "loopb.md"))
	mustSymlink(t, "nowhere.md", filepath.Join(proj, "dangling.md"))
	mustMkdirAll(t, filepath.Join(proj, "adir"))
	mustSymlink(t, "adir", filepath.Join(proj, "todir.md"))
	if err := syscall.Mkfifo(filepath.Join(proj, "fifo"), 0o644); err != nil {
		t.Skip(err)
	}
	mustSymlink(t, "fifo", filepath.Join(proj, "fifolink.md"))
	// A real file behind a link in a folder that links into the denied folder, and into the workspace.
	mustSymlink(t, "ddir/cookie.secret", filepath.Join(proj, "viadir.md"))
	mustSymlink(t, "boxdir/s.md", filepath.Join(proj, "viabox.md"))

	other := filepath.Join(h, "proj2")
	mainRepo(t, other)
	toks := []string{"denied.md", "ddir/cookie.secret", "viadir.md", "box.md", "boxdir/s.md", "viabox.md", "out.md", "outdir/g.md",
		"climb.md", "loopa.md", "dangling.md", "todir.md", "fifolink.md", "ddir", "boxdir"}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sameBodyAsMissing(t, s, "host links", resolveBody{Base: proj, Tokens: toks}, resolveBody{Base: other, Tokens: toks})
		sameBodyAsMissing(t, s, "host links, detail", resolveBody{Base: proj, Tokens: toks, Detail: true}, resolveBody{Base: other, Tokens: toks, Detail: true})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
	got := wantOne(t, resolveOne(t, s, proj, "ok.md"), filepath.Join(proj, "ok.md"), "exact")
	servedByFileAPI(t, s, "control", got)

	// The same links seen from another checkout of the repository (step 4) are refused as well.
	wts := altRepo(t, proj, "wt1")
	mustMkdirAll(t, filepath.Join(wts[0], "x"))
	mustSymlink(t, filepath.Join(h, "data", "cookie.secret"), filepath.Join(wts[0], "x", "denied.md"))
	mustSymlink(t, filepath.Join(ws, "inbox.md"), filepath.Join(wts[0], "x", "box.md"))
	mustSymlink(t, filepath.Join(out, "f.md"), filepath.Join(wts[0], "x", "out.md"))
	mustSymlink(t, "../../../../../../../../etc/hostname", filepath.Join(wts[0], "x", "climb.md"))
	elseToks := []string{"x/denied.md", "x/box.md", "x/out.md", "x/climb.md"}
	empty := filepath.Join(h, "proj3")
	altRepo(t, empty, "wt1")
	sameBodyAsMissing(t, s, "other checkout", resolveBody{Base: proj, Tokens: elseToks, Detail: true}, resolveBody{Base: empty, Tokens: elseToks, Detail: true})
}

// A folder link that leads out of every served folder is refused, as /api/fs/read refuses it.
func TestResolveHostLinkOutOfServedFoldersRefused(t *testing.T) {
	s, h, _ := hostLinkRepo(t)
	repo := filepath.Join(h, "repo")
	out, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(out, "f.md"))
	// A folder link inside the repo that leads out of home, then a file below it.
	mustSymlink(t, out, filepath.Join(repo, "esc"))
	if r := resolveOne(t, s, repo, "esc/f.md"); len(r.Candidates) != 0 {
		t.Fatalf("through a link out of the served folders: %+v", r)
	}
	if rr := fsGet(s.handleFsRead, "/api/fs/read", filepath.Join(repo, "esc", "f.md")); rr.Code == http.StatusOK {
		t.Fatalf("the file API serves it too (%d): this test is out of date", rr.Code)
	}
}

func TestPresentBelowGate(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(top, "a", "f.md"))
	mustSymlink(t, "a", filepath.Join(top, "l"))
	mustSymlink(t, "a/f.md", filepath.Join(top, "fl.md"))
	for _, c := range []struct {
		cand           string
		link, noFollow bool // verdict when links end the walk (host), and when they refuse (boxed)
	}{
		{"a/f.md", true, true},
		{"a/nope.md", false, false},
		{"nope/f.md", false, false},
		{"l/f.md", true, false},
		{"l/nope.md", true, false}, // a link ends the walk: the full check judges what follows
		{"fl.md", true, false},
	} {
		cand := filepath.Join(top, c.cand)
		if got := presentBelow(top, cand, true); got != c.link {
			t.Errorf("%s following links: %v, want %v", c.cand, got, c.link)
		}
		if got := presentBelow(top, cand, false); got != c.noFollow {
			t.Errorf("%s link-free: %v, want %v", c.cand, got, c.noFollow)
		}
	}
}

// A hover must not wander: a link whose text passes through a place outside every served folder (a network mount, an
// automount, anything), even one that comes back by ".." to a file inside, is judged from its text and refused before a
// single component there is touched, so a repository link cannot make a hover stall on a hung mount or trigger an
// automount. The ".." may sit in the link's own text or arrive from another link's text.
func TestResolveHostLinkTextOutsideRootsNeverWalked(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	out, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(out, "deep", "f.md"))
	rel, err := filepath.Rel(repo, out)
	if err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, out, filepath.Join(repo, "share"))
	mustSymlink(t, rel, filepath.Join(repo, "relup"))
	mustSymlink(t, "/", filepath.Join(repo, "root"))
	mustSymlink(t, "b", filepath.Join(repo, "a"))
	mustSymlink(t, out, filepath.Join(repo, "b"))
	// A link in a folder link, and in the middle of a longer path.
	mustMkdirAll(t, filepath.Join(repo, "d"))
	mustSymlink(t, filepath.Join(out, "deep"), filepath.Join(repo, "d", "x"))
	// ".." in a link's text is applied by the walk on the place it stands on, one component at a time: written so
	// that it cleans to a file inside the repository, it still passes through the outside folder on the way.
	mustWrite(t, filepath.Join(repo, "real.md"))
	mustSymlink(t, out+"/deep/../../"+filepath.Base(h)+"/repo/real.md", filepath.Join(repo, "dance"))
	// The ".." arrives from another link's text: hop leads to "/", and what follows hop in link l1 climbs from there.
	mustSymlink(t, "/", filepath.Join(repo, "hop"))
	mustSymlink(t, "hop/../"+strings.TrimPrefix(out, "/")+"/deep/f.md", filepath.Join(repo, "l1"))
	toks := []string{"share/deep/f.md", "relup/deep/f.md", "root/" + strings.TrimPrefix(out, "/") + "/deep/f.md", "a/deep/f.md", "d/x/f.md", "dance", "l1"}
	seen := []string{}
	old := resolveLstat
	resolveLstat = func(p string) (os.FileInfo, error) { seen = append(seen, p); return old(p) }
	t.Cleanup(func() { resolveLstat = old })
	got := resolveOK(t, s, resolveBody{Base: repo, Tokens: toks})
	if strings.Contains(got, `"path"`) {
		t.Fatalf("a link out of the served folders answered: %s", got)
	}
	noneUnder(t, "the host walk", seen, out)
	// Everything the walk touched is at, inside or above a served folder: nothing else was looked at.
	p, err := s.fsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range seen {
		if !p.linkMayLead("/", x) {
			t.Errorf("the walk touched %s, outside the served folders", x)
		}
	}
	// And it answers as a missing name.
	other := filepath.Join(h, "repo2")
	mainRepo(t, other)
	sameBodyAsMissing(t, s, "link text outside", resolveBody{Base: repo, Tokens: toks}, resolveBody{Base: other, Tokens: toks})
	// A link whose text stays inside the served folders is still followed.
	mustSymlink(t, "../real.md", filepath.Join(repo, "d", "ok.md"))
	wantOne(t, resolveOne(t, s, repo, "d/ok.md"), filepath.Join(repo, "d", "ok.md"), "exact")
}
