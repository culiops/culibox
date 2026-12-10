package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
)

type fakeCloneReview struct {
	mu      sync.Mutex
	view    CloneReviewView
	file    CloneReviewFile
	err     error
	reviews []CloneReviewSel
	files   []CloneReviewSel
	paths   []string
	changes CloneReviewChanges
	asked   []CloneReviewSel
}

func (f *fakeCloneReview) Review(_ context.Context, sel CloneReviewSel) (CloneReviewView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reviews = append(f.reviews, sel)
	return f.view, f.err
}

func (f *fakeCloneReview) File(_ context.Context, sel CloneReviewSel, path string) (CloneReviewFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append(f.files, sel)
	f.paths = append(f.paths, path)
	return f.file, f.err
}

func (f *fakeCloneReview) Changes(_ context.Context, sel CloneReviewSel) (CloneReviewChanges, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, sel)
	return f.changes, f.err
}

func cloneReviewSrv(svc CloneReviewService) *Server {
	s := cameHomeSrv(nil)
	if svc != nil {
		s.CloneReview = svc
	}
	return s
}

func q(kv ...string) string {
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v.Encode()
}

func crGet(s *Server, route string, query string) (int, string) {
	w := do(s.handleCloneReview, storeReq("GET", route+"?"+query, "", "http://"+host, credCookie))
	return w.Code, w.Body.String()
}

func TestCloneReviewNeedsTheBrowserSession(t *testing.T) {
	f := &fakeCloneReview{}
	s := cloneReviewSrv(f)
	for _, route := range []string{"/api/clone-review", "/api/clone-review/file", "/api/clone-review/changes"} {
		p := route + "?" + q("profile", "cl", "branch", "b", "path", "x")
		if w := do(s.handleCloneReview, storeReq("GET", p, "", "", credBearer)); w.Code != 403 {
			t.Fatalf("%s bearer: %d %s", route, w.Code, w.Body)
		}
		if w := do(s.handleCloneReview, storeReq("GET", p, "", "https://evil.example", credCookie)); w.Code != 403 {
			t.Fatalf("%s cross-origin: %d %s", route, w.Code, w.Body)
		}
		if w := do(s.handleCloneReview, storeReq("POST", p, "", "http://"+host, credCookie)); w.Code != 405 || w.Header().Get("Allow") != "GET" {
			t.Fatalf("%s POST: %d allow %q", route, w.Code, w.Header().Get("Allow"))
		}
	}
	if len(f.reviews)+len(f.files)+len(f.asked) != 0 {
		t.Fatalf("a refused request reached the service: %v %v", f.reviews, f.files)
	}
	if code, _ := crGet(cloneReviewSrv(nil), "/api/clone-review", q("profile", "cl", "branch", "b")); code != 404 {
		t.Errorf("no service: %d, want 404", code)
	}
	if code, _ := crGet(s, "/api/clone-review/other", q("profile", "cl", "branch", "b")); code != 404 {
		t.Errorf("unknown route: %d, want 404", code)
	}
}

func TestCloneReviewViewShape(t *testing.T) {
	f := &fakeCloneReview{view: CloneReviewView{Profile: "cl", Branch: "b", Base: "main"}}
	s := cloneReviewSrv(f)
	code, body := crGet(s, "/api/clone-review", q("profile", "cl", "branch", "b"))
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["rows"]) != "[]" || string(raw["more"]) != "0" || string(raw["base"]) != `"main"` ||
		string(raw["profile"]) != `"cl"` || string(raw["branch"]) != `"b"` {
		t.Fatalf("shape: %s", body)
	}
	if _, ok := raw["error"]; ok {
		t.Errorf("error is present on a good list: %s", body)
	}
	if len(f.reviews) != 1 || f.reviews[0] != (CloneReviewSel{Profile: "cl", Branch: "b"}) {
		t.Fatalf("selection = %+v", f.reviews)
	}

	// The error sentence rides in a 200 with the rows empty, never as an empty list alone.
	f.view = CloneReviewView{Profile: "cl", Branch: "b", Base: "main", Error: "cannot list the files host tools run: x"}
	_, body = crGet(s, "/api/clone-review", q("profile", "cl", "branch", "b"))
	if !strings.Contains(body, `"error":"cannot list the files host tools run: x"`) || !strings.Contains(body, `"rows":[]`) {
		t.Fatalf("error view: %s", body)
	}

	f.view = CloneReviewView{Rows: []clone.HostFile{{Path: ".mcp.json", Kind: clone.KindMCP}}, More: 2}
	_, body = crGet(s, "/api/clone-review", q("record", "abc"))
	if !strings.Contains(body, `"rows":[{"path":".mcp.json","kind":"mcp"}]`) || !strings.Contains(body, `"more":2`) {
		t.Fatalf("rows: %s", body)
	}
	if got := f.reviews[len(f.reviews)-1]; got != (CloneReviewSel{Record: "abc"}) {
		t.Fatalf("selection = %+v", got)
	}
}

func TestCloneReviewSelectionErrors(t *testing.T) {
	f := &fakeCloneReview{}
	s := cloneReviewSrv(f)
	for name, query := range map[string]string{
		"nothing":            "",
		"profile only":       q("profile", "cl"),
		"branch only":        q("branch", "b"),
		"record and profile": q("record", "r", "profile", "cl", "branch", "b"),
		"record and branch":  q("record", "r", "branch", "b"),
	} {
		if code, body := crGet(s, "/api/clone-review", query); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
	if code, _ := crGet(s, "/api/clone-review", q("profile", "nope", "branch", "b")); code != 404 {
		t.Errorf("unknown profile: %d, want 404", code)
	}
	if len(f.reviews) != 0 {
		t.Fatalf("a bad selection reached the service: %v", f.reviews)
	}
	for err, want := range map[error]int{
		ErrCloneReviewNotFound:                   404,
		ErrCloneReviewBadInput:                   400,
		ErrCameHomeNotClone:                      409,
		&CameHomeUnavailable{Reason: "no git"}:   503,
		errors.New("secret path /home/x failed"): 500,
	} {
		f.err = err
		code, body := crGet(s, "/api/clone-review", q("profile", "cl", "branch", "b"))
		if code != want {
			t.Errorf("%v: %d %s, want %d", err, code, body, want)
		}
		if want == 500 && strings.Contains(body, "/home/x") {
			t.Errorf("an internal error text reached the client: %s", body)
		}
	}
}

func TestCloneReviewFileShapes(t *testing.T) {
	f := &fakeCloneReview{}
	s := cloneReviewSrv(f)
	size, yes, no := int64(12), true, false
	for _, c := range []struct {
		file clone.BranchFile
		want string
	}{
		{clone.BranchFile{Kind: clone.FileText, Diff: "", Truncated: false}, `{"kind":"text","diff":"","truncated":false}`},
		{clone.BranchFile{Kind: clone.FileText, Diff: "+a\n", Truncated: true, Mode: "100644"}, `{"kind":"text","diff":"+a\n","truncated":true}`},
		{clone.BranchFile{Kind: clone.FileBinary, Size: &size, Mode: "100755", Exec: &yes, SHA256: "ab"}, `{"kind":"binary","size":12,"sha256":"ab","mode":"100755","exec":true}`},
		{clone.BranchFile{Kind: clone.FileBinary, Size: &size, Mode: "100644", Exec: &no, Note: "too big"}, `{"kind":"binary","size":12,"mode":"100644","exec":false,"note":"too big"}`},
		{clone.BranchFile{Kind: clone.FileSymlink, Size: &size, Mode: "120000", Target: "../x"}, `{"kind":"symlink","size":12,"mode":"120000","target":"../x"}`},
		{clone.BranchFile{Kind: clone.FileGitlink, Mode: "160000", Target: "abc"}, `{"kind":"gitlink","mode":"160000","target":"abc"}`},
		{clone.BranchFile{Kind: clone.FileDeleted}, `{"kind":"deleted"}`},
	} {
		f.file = CloneReviewFile{BranchFile: c.file}
		code, body := crGet(s, "/api/clone-review/file", q("profile", "cl", "branch", "b", "path", "p/q"))
		if code != 200 || strings.TrimSpace(body) != c.want {
			t.Errorf("%s: %d %s, want %s", c.file.Kind, code, body, c.want)
		}
	}
}

// The path goes to the service whole and untouched (it is a query value, not a
// route), and a path the service does not know is a 404 with no detail.
func TestCloneReviewFilePathHandling(t *testing.T) {
	f := &fakeCloneReview{file: CloneReviewFile{BranchFile: clone.BranchFile{Kind: clone.FileDeleted}}}
	s := cloneReviewSrv(f)
	for _, p := range []string{"--output=x", ":(glob)*", "../x", "a b/c\td", "dir/файл.txt", "x\ny"} {
		if code, body := crGet(s, "/api/clone-review/file", q("record", "r", "path", p)); code != 200 {
			t.Fatalf("%q: %d %s", p, code, body)
		}
		if got := f.paths[len(f.paths)-1]; got != p {
			t.Errorf("path %q reached the service as %q", p, got)
		}
	}
	for name, query := range map[string]string{
		"no path":     q("record", "r"),
		"empty path":  q("record", "r", "path", ""),
		"NUL":         q("record", "r", "path", "a\x00b"),
		"long":        q("record", "r", "path", strings.Repeat("a", 4097)),
		"two paths":   q("record", "r", "path", "a") + "&path=b",
		"no selector": q("path", "a"),
	} {
		if code, body := crGet(s, "/api/clone-review/file", query); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
	f.err = ErrCloneReviewNotFound
	if code, body := crGet(s, "/api/clone-review/file", q("record", "r", "path", "zzz")); code != 404 || strings.Contains(body, "zzz") {
		t.Errorf("not in the change: %d %s", code, body)
	}
}

// Every file answer says where it was read (repo, profile, base, tip), so the page can name the diff it shows (#405).
func TestCloneReviewFileSaysWhereItWasRead(t *testing.T) {
	size := int64(3)
	at := CloneReviewFile{Repo: "/h/repo", Profile: "cl", Base: "main", Tip: "0123abcd"}
	f := &fakeCloneReview{}
	s := cloneReviewSrv(f)
	for _, c := range []struct {
		bf   clone.BranchFile
		want string
	}{
		{clone.BranchFile{Kind: clone.FileText, Diff: "+a\n"}, `{"kind":"text","diff":"+a\n","truncated":false,"repo":"/h/repo","profile":"cl","base":"main","tip":"0123abcd"}`},
		{clone.BranchFile{Kind: clone.FileBinary, Size: &size}, `{"kind":"binary","size":3,"repo":"/h/repo","profile":"cl","base":"main","tip":"0123abcd"}`},
	} {
		f.file = at
		f.file.BranchFile = c.bf
		code, body := crGet(s, "/api/clone-review/file", q("record", "r", "path", "p"))
		if code != 200 || strings.TrimSpace(body) != c.want {
			t.Errorf("%s: %d %s, want %s", c.bf.Kind, code, body, c.want)
		}
	}
	if got := ShortCommit("0123456789abcdef"); got != "01234567" {
		t.Errorf("ShortCommit = %q", got)
	}
	if got := ShortCommit("abc"); got != "abc" {
		t.Errorf("ShortCommit short = %q", got)
	}
}

// Edited.Rows is [] on the wire, never null, whatever the service returned (#420).
func TestCloneReviewViewEditedRowsNeverNull(t *testing.T) {
	f := &fakeCloneReview{view: CloneReviewView{Profile: "cl", Branch: "b", Base: "main",
		Edited: &CloneEdited{Count: 0, Error: "could not list the edited scripts: x"}}}
	s := cloneReviewSrv(f)
	_, body := crGet(s, "/api/clone-review", q("profile", "cl", "branch", "b"))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	var ed map[string]json.RawMessage
	if err := json.Unmarshal(raw["edited"], &ed); err != nil {
		t.Fatalf("edited missing: %s", body)
	}
	if string(ed["rows"]) != "[]" || string(ed["count"]) != "0" || string(ed["error"]) != `"could not list the edited scripts: x"` {
		t.Fatalf("edited shape: %s", raw["edited"])
	}
	// A good list keeps its rows; no edited block at all stays absent.
	f.view = CloneReviewView{Edited: &CloneEdited{Rows: []string{"scripts/x.sh"}, Count: 1}}
	_, body = crGet(s, "/api/clone-review", q("profile", "cl", "branch", "b"))
	if !strings.Contains(body, `"edited":{"rows":["scripts/x.sh"],"count":1}`) {
		t.Fatalf("rows: %s", body)
	}
	f.view = CloneReviewView{}
	_, body = crGet(s, "/api/clone-review", q("profile", "cl", "branch", "b"))
	if strings.Contains(body, `"edited"`) {
		t.Fatalf("edited present with none read: %s", body)
	}
}

// The changes route answers the shape the page reads: both lists are [] on the
// wire, never null; a path and a subject go out as the service gave them; the
// selection is the sibling route's (profile and branch, or a record).
func TestCloneReviewChangesShape(t *testing.T) {
	f := &fakeCloneReview{changes: CloneReviewChanges{Base: "main"}}
	s := cloneReviewSrv(f)
	code, body := crGet(s, "/api/clone-review/changes", q("profile", "cl", "branch", "b"))
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if want := `{"base":"main","commits":[],"commits_cut":false,"files":[],"files_cut":false}`; strings.TrimSpace(body) != want {
		t.Fatalf("empty shape: %s, want %s", body, want)
	}
	if len(f.asked) != 1 || f.asked[0] != (CloneReviewSel{Profile: "cl", Branch: "b"}) {
		t.Fatalf("selection = %+v", f.asked)
	}
	if len(f.reviews)+len(f.files) != 0 {
		t.Fatalf("the changes route called another read: %v %v", f.reviews, f.files)
	}
	f.changes = CloneReviewChanges{Base: "master",
		Commits:    []CloneChangeCommit{{ID: "abc", Subject: "<img src=x onerror=alert(1)>"}},
		CommitsCut: true,
		Files:      []CloneChangeFile{{Path: "a b/<x>.go", Status: "M"}},
		FilesCut:   true}
	_, body = crGet(s, "/api/clone-review/changes", q("record", "r1"))
	var got CloneReviewChanges
	if err := json.Unmarshal([]byte(body), &got); err != nil || got.Base != "master" || !got.CommitsCut || !got.FilesCut ||
		len(got.Commits) != 1 || got.Commits[0].Subject != "<img src=x onerror=alert(1)>" ||
		len(got.Files) != 1 || got.Files[0] != (CloneChangeFile{Path: "a b/<x>.go", Status: "M"}) {
		t.Fatalf("answer: %s (%v)", body, err)
	}
	if got := f.asked[len(f.asked)-1]; got != (CloneReviewSel{Record: "r1"}) {
		t.Fatalf("selection = %+v", got)
	}
}

func TestCloneReviewChangesErrors(t *testing.T) {
	f := &fakeCloneReview{}
	s := cloneReviewSrv(f)
	for name, query := range map[string]string{
		"nothing":      "",
		"profile only": q("profile", "cl"),
		"both forms":   q("record", "r", "profile", "cl", "branch", "b"),
		"repeated":     q("profile", "cl", "branch", "b") + "&branch=c",
		"long":         q("profile", "cl", "branch", strings.Repeat("a", 513)),
	} {
		if code, body := crGet(s, "/api/clone-review/changes", query); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
	if code, _ := crGet(s, "/api/clone-review/changes", q("profile", "nope", "branch", "b")); code != 404 {
		t.Errorf("unknown profile: %d, want 404", code)
	}
	if len(f.asked) != 0 {
		t.Fatalf("a bad selection reached the service: %v", f.asked)
	}
	if code, _ := crGet(cloneReviewSrv(nil), "/api/clone-review/changes", q("profile", "cl", "branch", "b")); code != 404 {
		t.Errorf("no service: %d, want 404", code)
	}
	for err, want := range map[error]int{
		ErrCloneReviewNotFound:                   404,
		ErrCloneReviewBadInput:                   400,
		ErrCameHomeNotClone:                      409,
		&CameHomeUnavailable{Reason: "no git"}:   503,
		errors.New("secret path /home/x failed"): 500,
	} {
		f.err = err
		code, body := crGet(s, "/api/clone-review/changes", q("profile", "cl", "branch", "b"))
		if code != want {
			t.Errorf("%v: %d %s, want %d", err, code, body, want)
		}
		if want == 500 && strings.Contains(body, "/home/x") {
			t.Errorf("an internal error text reached the client: %s", body)
		}
	}
}

// The changes read is bounded by the same 30 s as its siblings.
func TestCloneReviewChangesHasATimeout(t *testing.T) {
	var dl time.Time
	var ok bool
	f := &deadlineCloneReview{fakeCloneReview: &fakeCloneReview{}, seen: func(ctx context.Context) { dl, ok = ctx.Deadline() }}
	start := time.Now()
	if code, body := crGet(cloneReviewSrv(f), "/api/clone-review/changes", q("profile", "cl", "branch", "b")); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if !ok || dl.Sub(start) > cloneReviewTimeout+time.Second || dl.Sub(start) < cloneReviewTimeout-time.Second {
		t.Errorf("deadline %v (set %v), want about %v out", dl.Sub(start), ok, cloneReviewTimeout)
	}
}

type deadlineCloneReview struct {
	*fakeCloneReview
	seen func(context.Context)
}

func (d *deadlineCloneReview) Changes(ctx context.Context, sel CloneReviewSel) (CloneReviewChanges, error) {
	d.seen(ctx)
	return d.fakeCloneReview.Changes(ctx, sel)
}
