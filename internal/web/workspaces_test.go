package web

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
)

func TestListWorkspaces(t *testing.T) {
	home := t.TempDir()
	mustMkdir(t, filepath.Join(home, "projectB"))
	mustMkdir(t, filepath.Join(home, "projectA"))
	mustMkdir(t, filepath.Join(home, ".hidden"))
	if err := os.WriteFile(filepath.Join(home, "afile"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws := listWorkspaces(home, nil, nil)
	if len(ws) != 3 {
		t.Fatalf("want 3 (home + 2 non-hidden dirs), got %d: %+v", len(ws), ws)
	}
	if ws[0].Path != home {
		t.Fatalf("first entry should be home, got %+v", ws[0])
	}
	if ws[1].Label != "projectA" || ws[2].Label != "projectB" {
		t.Fatalf("subdirs should be sorted non-hidden: %+v", ws[1:])
	}
	for _, w := range ws {
		base := filepath.Base(w.Path)
		if base == ".hidden" || base == "afile" {
			t.Fatalf("hidden dir or file leaked into workspaces: %+v", w)
		}
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

// The workspace choice IS the containment boundary: it is the box's only
// writable mount. Offering home as a choice leads straight into a refused spawn,
// so the list has to say which entries can actually be contained.
func TestHomeIsListedButNotBoxable(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := listWorkspaces(home, nil, nil)
	if len(got) < 2 {
		t.Fatalf("expected home plus the project, got %+v", got)
	}
	if got[0].Path != home {
		t.Fatalf("home should still be listed first for host-tier use: %+v", got[0])
	}
	if got[0].Boxable {
		t.Fatal("home must be marked not boxable — a box there mounts the whole home")
	}
	if got[0].Reason == "" {
		t.Fatal("a non-boxable entry must say why, or the UI cannot explain it")
	}
	for _, w := range got[1:] {
		if !w.Boxable {
			t.Fatalf("a project directory must be boxable: %+v", w)
		}
	}
}

// The console must fail at boot, not once per spawn, when its default workspace
// can never be contained.
func TestDefaultCwdIsCheckedForBoxability(t *testing.T) {
	home := t.TempDir()
	if reason, ok := UnboxableDefaultCwd(home, home, nil, nil); !ok || reason == "" {
		t.Fatal("a default_cwd equal to home must be reported at startup")
	}
	proj := filepath.Join(home, "project")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := UnboxableDefaultCwd(proj, home, nil, nil); ok {
		t.Fatal("a project directory must pass")
	}
}

// The picker must not offer a directory the box will refuse: docker reads
// --mount as CSV, so a comma in the path is unboxable (box.MountUnsafe).
func TestWorkspaceWithMountMetacharactersIsNotBoxable(t *testing.T) {
	home := t.TempDir()
	mustMkdir(t, filepath.Join(home, "a,b"))
	mustMkdir(t, filepath.Join(home, "fine"))
	odd := []string{"nel\u0085x", "ls\u2028x", "ps\u2029x"}
	if runtime.GOOS != "darwin" { // APFS refuses a name that is not UTF-8
		odd = append(odd, "bad\xffutf8")
	}
	for _, n := range odd {
		mustMkdir(t, filepath.Join(home, n))
	}
	byLabel := map[string]Workspace{}
	for _, w := range listWorkspaces(home, nil, nil) {
		byLabel[w.Label] = w
	}
	if w := byLabel["a,b"]; w.Boxable || w.Reason == "" {
		t.Fatalf("a path with a comma must be unboxable with a reason: %+v", w)
	}
	for _, n := range odd {
		if w := byLabel[n]; w.Boxable || w.Reason == "" {
			t.Fatalf("%q must be unboxable with a reason: %+v", n, w)
		}
	}
	if !byLabel["fine"].Boxable {
		t.Fatalf("an ordinary directory must stay boxable: %+v", byLabel["fine"])
	}
	if reason, bad := UnboxableDefaultCwd(filepath.Join(home, "a,b"), home, nil, nil); !bad || reason == "" {
		t.Fatal("default_cwd with a comma must be reported at save/startup")
	}
}

// The picker and the save-time check mirror the daemon's data-root refusal
// (box.ProtectedOverlap): equal, ancestor, descendant and a symlink into it.
func TestDataRootOverlapIsNotBoxable(t *testing.T) {
	home := t.TempDir()
	parent := filepath.Join(home, "local")
	root := filepath.Join(parent, "ab")
	inside := filepath.Join(root, "vm")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "vmlink")
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, filepath.Join(home, "proj"))
	for name, dir := range map[string]string{
		"equal": root, "ancestor": parent, "descendant": inside, "symlink into it": link,
	} {
		if reason, bad := UnboxableDefaultCwd(dir, home, []box.ProtectedDir{box.DataDirProtected(root)}, nil); !bad || !strings.Contains(reason, "data directory") {
			t.Errorf("%s: want a data-root refusal, got %q %v", name, reason, bad)
		}
	}
	byLabel := map[string]Workspace{}
	for _, w := range listWorkspaces(home, []box.ProtectedDir{box.DataDirProtected(root)}, nil) {
		byLabel[w.Label] = w
	}
	for _, l := range []string{"local", "vmlink"} {
		if w := byLabel[l]; w.Boxable || !strings.Contains(w.Reason, "data directory") {
			t.Errorf("picker must mark %s unboxable: %+v", l, w)
		}
	}
	if !byLabel["proj"].Boxable {
		t.Fatalf("an unrelated project must stay boxable: %+v", byLabel["proj"])
	}
}

// A config directory outside the data root (the ~/.config fallback, -config)
// is protected too, and the reason says which directory it is.
func TestConfigDirOutsideDataRootIsNotBoxable(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "data")
	mustMkdir(t, root)
	mustMkdir(t, filepath.Join(home, "proj"))
	cfgDir := filepath.Join(home, "proj", "agent-box") // not created yet
	prot := []box.ProtectedDir{box.DataDirProtected(root), box.ConfigDirProtected(cfgDir)}
	reason, bad := UnboxableDefaultCwd(filepath.Join(home, "proj"), home, prot, nil)
	if !bad || !strings.Contains(reason, "config directory") {
		t.Fatalf("a workspace containing the config dir must be refused, got %q %v", reason, bad)
	}
	for _, w := range listWorkspaces(home, prot, nil) {
		if w.Label == "proj" && (w.Boxable || !strings.Contains(w.Reason, "config directory")) {
			t.Fatalf("picker must mark proj unboxable for the config dir: %+v", w)
		}
	}
}

// On macOS a directory the box VM does not share (read & write) is listed but
// not boxable, and the default_cwd check refuses it with the same reason.
func TestListWorkspacesDarwinMarksUnshared(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"shared", "other", "ro"} {
		mustMkdir(t, filepath.Join(home, d))
	}
	shares := func() (box.ShareView, error) {
		return box.ShareView{
			Applied: []box.VMShare{{Path: filepath.Join(home, "shared"), Writable: true}, {Path: filepath.Join(home, "ro")}},
			Home:    home,
		}, nil
	}
	got := map[string]Workspace{}
	for _, w := range listWorkspaces(home, nil, shares) {
		got[w.Label] = w
	}
	if w := got["shared"]; !w.Boxable || w.Reason != "" {
		t.Errorf("shared: %+v, want boxable", w)
	}
	want := "not shared with the box VM: add it in Settings › VM folders"
	if w := got["other"]; w.Boxable || w.Reason != want {
		t.Errorf("other: %+v, want unboxable with %q", w, want)
	}
	if w := got["ro"]; w.Boxable || !strings.Contains(w.Reason, "read-only") {
		t.Errorf("ro: %+v, want unboxable, shared read-only", w)
	}
	if reason, bad := UnboxableDefaultCwd(filepath.Join(home, "other"), home, nil, shares); !bad || reason != want {
		t.Errorf("default_cwd outside the shares: %q %v", reason, bad)
	}
	failing := func() (box.ShareView, error) { return box.ShareView{}, errors.New("boom") }
	if reason, bad := UnboxableDefaultCwd(filepath.Join(home, "shared"), home, nil, failing); !bad || !strings.Contains(reason, "folder list") {
		t.Errorf("a share read error must fail closed: %q %v", reason, bad)
	}
}

func TestDefaultCwdForbidden(t *testing.T) {
	home := t.TempDir()
	reason, ok := UnboxableDefaultCwd("/etc", home, nil, nil)
	if !ok || !strings.Contains(reason, "system folder") {
		t.Fatalf("UnboxableDefaultCwd(/etc) = %q, %v; want (system folder reason, true)", reason, ok)
	}
}

// The picker and the folder check read the live list on every request and give
// the reason a project save gives (#437).
func TestWorkspaceRoutesMarkCwdOverToolsFolder(t *testing.T) {
	g := newRootsAPIRig(t)
	work := filepath.Join(g.home, "zz-work")
	tools := filepath.Join(work, "tools")
	mustMkdir(t, work)
	mustMkdir(t, tools)
	s, plain := routedServer(t)
	g.s.AllowedHosts, g.s.Session, g.s.Tokens, g.s.API, g.s.Terminal = s.AllowedHosts, s.Session, s.Tokens, s.API, s.Terminal
	var live []box.ProtectedDir
	g.s.LiveProtected = func() []box.ProtectedDir { return live }

	listed := func() Workspace {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/workspaces", nil)
		r.Header.Set("Authorization", "Bearer "+plain)
		w := httptest.NewRecorder()
		g.s.Handler().ServeHTTP(w, r)
		var ws []Workspace
		if err := json.Unmarshal(w.Body.Bytes(), &ws); err != nil {
			t.Fatalf("GET /api/workspaces = %d %s", w.Code, w.Body)
		}
		for _, x := range ws {
			if x.Path == work {
				return x
			}
		}
		t.Fatalf("%s is not listed: %+v", work, ws)
		return Workspace{}
	}
	checked := func(p string) (ok bool, reason, code string) {
		t.Helper()
		w := g.check(p)
		var v struct {
			Box struct {
				OK           bool
				Reason, Code string
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatalf("check %s = %d %s", p, w.Code, w.Body)
		}
		return v.Box.OK, v.Box.Reason, v.Box.Code
	}

	if w := listed(); !w.Boxable {
		t.Fatalf("with no %s: %+v", box.ToolFolderKind, w)
	}
	if ok, reason, _ := checked(tools); !ok {
		t.Fatalf("with no %s the check refuses: %s", box.ToolFolderKind, reason)
	}
	live = []box.ProtectedDir{box.ToolsDirProtected(tools)}
	want, _ := UnboxableDefaultCwd(work, g.home, live, nil)
	if w := listed(); w.Boxable || w.Reason != want || !strings.Contains(want, box.ToolFolderKind) {
		t.Errorf("picker: %+v, want not boxable with %q", w, want)
	}
	if ok, reason, code := checked(work); ok || reason != want || code != "unboxable" {
		t.Errorf("check: %v %q %q, want %q", ok, reason, code, want)
	}
}

// The picker asks about every folder of the home, and reads the mount table once
// for all of them, and again at the next request.
func TestWorkspacePickerReadsTheMountTableOnce(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"a", "b", "c", "tools"} {
		mustMkdir(t, filepath.Join(home, d))
	}
	tools := []box.ProtectedDir{box.ToolsDirProtected(filepath.Join(home, "tools"))}
	old, reads := readHostMounts, 0
	t.Cleanup(func() { readHostMounts = old })
	var fail error
	readHostMounts = func() (box.HostMounts, error) {
		if reads++; fail != nil {
			return box.HostMounts{}, fail
		}
		return old()
	}
	for request := 1; request <= 2; request++ {
		boxable := 0
		for _, w := range listWorkspaces(home, tools, nil) {
			if w.Boxable {
				boxable++
			}
		}
		if boxable != 3 || reads != request {
			t.Errorf("request %d: %d folders boxable, %d reads; want 3 and %d", request, boxable, reads, request)
		}
	}
	// A failed read is the answer for every folder, not asked again for each.
	reads, fail = 0, errors.New("denied")
	for _, w := range listWorkspaces(home, tools, nil) {
		if w.Boxable || w.Label != "~ (home)" && w.Label != "tools" && !strings.Contains(w.Reason, "denied") {
			t.Errorf("without a mount table: %+v", w)
		}
	}
	if reads != 1 {
		t.Errorf("without a mount table: %d reads, want 1", reads)
	}
	// The home and the credential folders are compared so too.
	reads, fail = 0, nil
	listWorkspaces(home, nil, nil)
	if reads != 1 {
		t.Errorf("without a %s: %d reads, want 1", box.ToolFolderKind, reads)
	}
}
