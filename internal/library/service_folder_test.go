package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// svcFolders is a service that may check folders: a machine of its own, a guard
// that writes down what it is asked, and an image that has the programs in has.
type svcFolders struct {
	*svcEnv
	m folderTestEnv

	mu       sync.Mutex
	calls    []string
	has      []string
	probeErr error
	shared   error
	writable []WritablePlace
	disk     func(p string) error // runs before the real check of the disk
	probing  func()               // runs when the image is asked
}

func (f *svcFolders) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

// took is the calls since the last time it was asked.
func (f *svcFolders) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

// underLock marks a call made while the service is not locked: an add and a
// removal of one folder could then pass each other.
func (f *svcFolders) underLock(call string) string {
	if f.svcEnv.Service.mu.TryLock() {
		f.svcEnv.Service.mu.Unlock()
		return call + " (not locked)"
	}
	return call
}

func (f *svcFolders) Pending(p string) func() {
	f.note("pending " + filepath.Base(p))
	return func() { f.note("release " + filepath.Base(p)) }
}
func (f *svcFolders) Commit(p string) { f.note(f.underLock("commit " + filepath.Base(p))) }
func (f *svcFolders) Drop(p string)   { f.note(f.underLock("drop " + filepath.Base(p))) }

func newSvcFolders(t *testing.T, audit AuditFunc) *svcFolders {
	t.Helper()
	f := &svcFolders{svcEnv: newSvcEnvAudit(t, audit), m: newFolderTestEnv(t)}
	f.writable = f.m.Writable()
	f.SetFolderEnv(FolderEnv{
		Disk: func(p string) (*box.FileID, error) {
			f.note("disk")
			if f.disk != nil {
				if err := f.disk(p); err != nil {
					return nil, err
				}
			}
			return f.m.Disk(p)
		},
		Shared:   func(string) error { return f.shared },
		Writable: func() []WritablePlace { f.note("writable"); return f.writable },
	}, func(names []string) (map[string]bool, error) {
		if f.probing != nil {
			f.probing()
		}
		if f.probeErr != nil {
			return nil, f.probeErr
		}
		return finvImage(f.has)(names)
	}, f)
	return f
}

// tools makes a folder that passes, with one program.
func (f *svcFolders) tools(t *testing.T, elem ...string) string {
	t.Helper()
	p := filepath.Join(append([]string{f.m.base}, elem...)...)
	folderWrite(t, 0o755, p, "deploy.sh")
	return p
}

func (f *svcFolders) check(t *testing.T, p string) CheckResult {
	t.Helper()
	r, err := f.Check(context.Background(), CheckRequest{Address: p})
	if err != nil {
		t.Fatalf("Check(%q) = %v", p, err)
	}
	return r
}

func (f *svcFolders) add(id, name string) ([]Entry, error) {
	return f.Add(context.Background(), id, AddPick{Name: name}, "web")
}

func wantFolderRefusal(t *testing.T, what string, err error, code, text string) {
	t.Helper()
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Code != code || ref.Text != text {
		t.Errorf("%s = %#v, want %s %q", what, err, code, text)
	}
}

func TestCheckFolderRoutes(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	for _, a := range []string{dir, "  " + dir + "\n", dir + "/", dir + "//", "/no/such/folder", "/", "//", "/a/../b"} {
		r, err := f.Check(context.Background(), CheckRequest{Address: a})
		if err == nil && (r.Kind != KindFolder || r.Folder == nil || r.Folder.Path != dir) {
			t.Errorf("Check(%q) = %+v", a, r)
		}
	}
	if len(*f.probed) != 0 || len(f.fetchLog()) != 0 || len(*f.hosts) != 0 {
		t.Errorf("a folder reached the network: probed %v, fetched %v, clients for %v", *f.probed, f.fetchLog(), *f.hosts)
	}

	// Without the folder hooks a path is what it was: not an address.
	plain := newSvcEnv(t)
	_, before := ParseAddress(dir)
	_, err := plain.Check(context.Background(), CheckRequest{Address: dir})
	var got, want *Refusal
	if !errors.As(err, &got) || !errors.As(before, &want) || *got != *want {
		t.Errorf("Check without folder hooks = %v, want %v", err, before)
	}
}

func TestCheckFolderResult(t *testing.T) {
	f := newSvcFolders(t, nil)
	f.has = []string{"jq", "sh"}
	dir := f.tools(t, "My Tools")
	folderWrite(t, 0o755, dir, "jq")
	r := f.check(t, dir)
	if r.Check == "" {
		t.Fatal("no check id")
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"check":"` + r.Check + `","kind":"folder","folder":{"path":"` + dir + `","name":"my-tools",` +
		`"programs":[{"name":"deploy.sh","interp":"/bin/sh","interp_in_box":false},{"name":"jq","interp":"/bin/sh","interp_in_box":false,"box_has":true}],` +
		`"links":[],"secrets":[],"probe_failed":false,"partial":false,"secrets_partial":false},"name":"my-tools"}`
	if string(b) != want {
		t.Errorf("json =\n%s\nwant\n%s", b, want)
	}

	// A name that cannot be made is sent empty, so the page asks for one.
	r = f.check(t, f.tools(t, ".hidden"))
	if b, _ := json.Marshal(r); r.Name != "" || !strings.Contains(string(b), `,"name":""}`) {
		t.Errorf("json without a usable name = %s", b)
	}

	// The image cannot be asked: said, not refused.
	f.probeErr = errors.New("no docker")
	if r := f.check(t, dir); !r.Folder.ProbeFailed {
		t.Error("a failed probe is not said")
	}
}

func TestFolderNamePrefill(t *testing.T) {
	for p, want := range map[string]string{
		"/srv/tools":                       "tools",
		"/srv/My Tools":                    "my-tools",
		"/srv/deploy.v2":                   "deploy-v2",
		"/srv/a_b-c":                       "a_b-c",
		"/srv/é":                           "",
		"/srv/.bin":                        "",
		"/srv/" + strings.Repeat("x", 100): strings.Repeat("x", 63),
	} {
		if got := folderName(p); got != want {
			t.Errorf("folderName(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestCheckFolderNotShared(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{&box.NotSharedError{Dir: dir}, `"not_shared":{"state":"not_shared"}`},
		{&box.NotSharedError{Dir: dir, Pending: true}, `"not_shared":{"state":"pending"}`},
	} {
		f.shared = c.err
		b, _ := json.Marshal(f.check(t, dir))
		if c.want == "" && strings.Contains(string(b), `"not_shared"`) || !strings.Contains(string(b), c.want) {
			t.Errorf("shared = %v: json %s", c.err, b)
		}
	}
}

// The words are the approved ones (W5-W8, W23, W24 of TestFolderWords), so they are
// written out here and not taken from the constants.
func TestCheckFolderRefusalWords(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	in := func(elem ...string) string { return filepath.Join(append([]string{f.m.base}, elem...)...) }
	inWS := f.tools(t, "ws", "bin")
	linked := in("linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	open := f.tools(t, "open")
	folderChmod(t, open, 0o777)
	into := f.tools(t, "into")
	if err := os.Symlink(filepath.Join(inWS, "deploy.sh"), filepath.Join(into, "x")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.add(f.check(t, dir).Check, "mine"); err != nil {
		t.Fatal(err)
	}
	unsafe := func(reason string) string { return "CuliBox cannot use this folder: " + reason + "." }
	for _, c := range []struct{ path, code, text string }{
		{dir + "/../tools", "folder_path", "Give the full path of a folder, starting with /."},
		{filepath.Join(dir, "deploy.sh"), "folder_file", "This is a file. Give the folder that holds it."},
		{in("nothing"), "folder_unsafe", unsafe("there is no folder at this path")},
		{linked, "folder_unsafe", unsafe("a part of its path is a link")},
		{f.m.home, "folder_unsafe", unsafe("it is your home folder")},
		{"/", "folder_unsafe", unsafe("it is a system folder or one boxes use for themselves")},
		{open, "folder_unsafe", unsafe("other users of this computer can change it")},
		{into, "folder_unsafe", unsafe("x in it is a link into the folder a box works in (" + f.m.ws + "), which a box can change")},
		{inWS, "folder_writable", "A box can change files here: this folder is inside the folder a box works in (" + f.m.ws +
			"). Copy the programs to a new folder no box works in, then add that one."},
		{dir, "folder_same", "The library already has this folder as mine."},
		{folderMkdir(t, dir, "sub"), "folder_overlap", "This folder overlaps mine, which is already in the library."},
	} {
		_, err := f.Check(context.Background(), CheckRequest{Address: c.path})
		wantFolderRefusal(t, "Check "+c.path, err, c.code, c.text)
	}
	// The other way round, and a folder that only starts with the same letters.
	outer := f.tools(t, "outer")
	r := f.check(t, folderMkdir(t, outer, "sub"))
	if _, err := f.add(r.Check, "inner"); err != nil {
		t.Fatal(err)
	}
	_, err := f.Check(context.Background(), CheckRequest{Address: outer})
	wantFolderRefusal(t, "a folder that holds one", err, "folder_overlap", "This folder overlaps inner, which is already in the library.")
	f.check(t, f.tools(t, "tools-2"))
}

// A check that could not be made refuses, whatever stopped it, and holds up
// neither the request nor the checks after it.
func TestCheckFolderNotMade(t *testing.T) {
	const text = "CuliBox could not check this folder. The full error is in the CuliBox log."
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	good := f.check(t, dir)

	f.writable = nil // a broken list
	_, err := f.Check(context.Background(), CheckRequest{Address: dir})
	wantFolderRefusal(t, "Check with no list", err, "folder_not_checked", text)
	_, err = f.add(good.Check, "tools")
	wantFolderRefusal(t, "Add with no list", err, "folder_not_checked", text)
	f.writable = f.m.Writable()

	f.disk = func(string) error { panic("boom") }
	_, err = f.Check(context.Background(), CheckRequest{Address: dir})
	wantFolderRefusal(t, "Check that panics", err, "folder_not_checked", text)

	hang := make(chan struct{})
	defer close(hang)
	f.disk = func(string) error { <-hang; return nil }
	f.took()
	for range maxChecksInFlight + 1 { // each gives its place back
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err = f.Check(ctx, CheckRequest{Address: dir})
		wantFolderRefusal(t, "Check of a folder that never answers", err, "folder_not_checked", text)
		_, err = f.Add(ctx, good.Check, AddPick{Name: "tools"}, "web")
		wantFolderRefusal(t, "Add of a folder that never answers", err, "folder_not_checked", text)
		cancel()
	}
	// Nothing ends a read that hangs, so the later ones waited for the first.
	if n := len(slices.DeleteFunc(f.took(), func(s string) bool { return s != "disk" })); n != 1 {
		t.Errorf("the hung folder was read %d times", n)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.Check(ctx, CheckRequest{Address: dir}); !errors.Is(err, context.Canceled) {
		t.Errorf("Check the caller ended = %v", err)
	}
	if _, ok := f.st.Get(KindFolder, "tools"); ok {
		t.Error("a folder that was not checked is in the Library")
	}
	if c := f.took(); slices.ContainsFunc(c, func(s string) bool { return strings.HasPrefix(s, "commit") }) {
		t.Errorf("calls = %q", c)
	}
}

// An add waits for a check of its folder that is running, and does not take its
// answer: that check may have read where boxes write before the add's Pending.
func TestAddFolderWaitsForARunningCheck(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	r := f.check(t, dir)
	inDisk, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.disk = func(string) error {
		once.Do(func() { close(inDisk); <-goOn })
		return nil
	}
	f.took()
	checked, added := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := f.Check(context.Background(), CheckRequest{Address: dir})
		checked <- err
	}()
	<-inDisk
	go func() { _, err := f.add(r.Check, "tools"); added <- err }()
	for pending := false; !pending; time.Sleep(time.Millisecond) {
		f.mu.Lock()
		pending = slices.Contains(f.calls, "pending tools")
		f.mu.Unlock()
	}
	close(goOn)
	if err := <-added; err != nil {
		t.Fatal(err)
	}
	<-checked // passed, or refused because the folder is in the Library by then
	c := f.took()
	if i := slices.Index(c, "pending tools"); !slices.Contains(c[i:], "disk") {
		t.Errorf("the add took the answer of an older check: %q", c)
	}
}

// folderLog is what is logged from now to the end of the test.
func folderLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := new(bytes.Buffer)
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return buf
}

func folderTurn(t *testing.T, d time.Duration) {
	t.Helper()
	was := folderTurnWait
	folderTurnWait = d
	t.Cleanup(func() { folderTurnWait = was })
}

func within(d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	context.AfterFunc(ctx, cancel)
	return ctx
}

// A read that never ends holds up its folder for some minutes, not until a
// restart, and a request that waits for it not at all long.
func TestFolderReadThatNeverEnds(t *testing.T) {
	const text = "CuliBox could not check this folder. The full error is in the CuliBox log."
	f := newSvcFolders(t, nil)
	folderTurn(t, 20*time.Millisecond)
	dir := f.tools(t, "tools")
	good := f.check(t, dir)
	hang := make(chan struct{})
	defer close(hang)
	var hung atomic.Bool
	f.disk = func(string) error {
		if !hung.Swap(true) {
			<-hang
		}
		return nil
	}
	_, err := f.Check(within(20*time.Millisecond), CheckRequest{Address: dir})
	wantFolderRefusal(t, "the read that hangs", err, "folder_not_checked", text)

	began := *f.now
	for _, after := range []time.Duration{time.Second, folderReadStale - time.Second} {
		*f.now = began.Add(after)
		out := folderLog(t)
		start := time.Now()
		_, err := f.Check(context.Background(), CheckRequest{Address: dir})
		wantFolderRefusal(t, "Check", err, "folder_not_checked", text)
		_, err = f.add(good.Check, "tools")
		wantFolderRefusal(t, "Add", err, "folder_not_checked", text)
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("two refusals took %v", took)
		}
		if n := strings.Count(out.String(), "has not ended since "+began.Format(time.RFC3339)); n != 2 {
			t.Errorf("the log says since when %d times, want 2:\n%s", n, out)
		}
	}
	*f.now = began.Add(folderReadStale)
	if _, err := f.add(good.Check, "tools"); err != nil {
		t.Errorf("Add once the old read is stale = %v", err)
	}
}

// However long a folder hangs and however often it is asked for, few reads of it
// are left behind, and all of them are forgotten when it answers.
func TestFolderStuckReadsAreFew(t *testing.T) {
	folderLog(t)
	f := newSvcFolders(t, nil)
	folderTurn(t, time.Millisecond)
	dir := f.tools(t, "tools")
	hang := make(chan struct{})
	f.disk = func(string) error { <-hang; return nil }
	reads := func() int {
		f.folderReads.mu.Lock()
		defer f.folderReads.mu.Unlock()
		return len(f.folderReads.running[dir])
	}
	for range 24 * 12 { // a day, asked every five minutes
		_, _ = f.Check(within(2*time.Millisecond), CheckRequest{Address: dir})
		*f.now = f.now.Add(5 * time.Minute)
	}
	if n := reads(); n != 9 {
		t.Errorf("%d reads after a day, want 9", n)
	}
	close(hang)
	for end := time.Now().Add(time.Minute); reads() > 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	if n := reads(); n != 0 {
		t.Errorf("%d reads are left once the folder answers", n)
	}
	folderTurn(t, time.Minute)
	f.check(t, dir)
}

// The box image can take minutes to answer, and needs nothing of the folder.
func TestFolderProbeLeavesTheFolderFree(t *testing.T) {
	f := newSvcFolders(t, nil)
	folderTurn(t, 200*time.Millisecond)
	dir := f.tools(t, "tools")
	r := f.check(t, dir)
	asked, goOn := make(chan struct{}), make(chan struct{})
	f.probing = func() { close(asked); <-goOn }
	checked := make(chan error, 1)
	go func() {
		_, err := f.Check(context.Background(), CheckRequest{Address: dir})
		checked <- err
	}()
	<-asked
	if b, err := f.StagedFile(context.Background(), r.Check, "deploy.sh"); err != nil || len(b) == 0 {
		t.Errorf("StagedFile while the image is asked = %q, %v", b, err)
	}
	close(goOn)
	if err := <-checked; err != nil {
		t.Error(err)
	}
}

func TestFolderPanicIsLogged(t *testing.T) {
	buf := folderLog(t)
	f := newSvcFolders(t, nil)
	f.disk = func(string) error { panic("boom\n") }
	_, _ = f.Check(context.Background(), CheckRequest{Address: f.tools(t, "tools")})
	c := FolderCounts{programs: func(string) ([]string, error) { panic("bang\n") }}
	for range 2 { // the count is over: the folder is asked again
		if got := c.Count([]string{"/srv/tools"}, time.Minute); len(got) != 0 {
			t.Errorf("Count that panics = %v, want no count", got)
		}
	}
	for what, want := range map[string]int{`"boom\n"`: 1, `"bang\n"`: 2, "service_folder_test.go:": 3} {
		if n := strings.Count(buf.String(), what); n < want {
			t.Errorf("the log has %d of %s, want %d:\n%s", n, what, want, buf.String())
		}
	}
}

func TestStagedFileFolderHangs(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "to\u202eols")
	r := f.check(t, dir)
	out := folderLog(t)
	hang := make(chan struct{})
	f.disk = func(string) error { <-hang; return nil }
	short := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 20*time.Millisecond)
	}
	ctx, cancel := short()
	defer cancel()
	_, _ = f.Check(ctx, CheckRequest{Address: dir}) // its read of the folder hangs
	ctx, cancel = short()
	defer cancel()
	if _, err := f.StagedFile(ctx, r.Check, "deploy.sh"); !errors.Is(err, ErrBadPath) {
		t.Errorf("StagedFile of a folder that hangs = %v", err)
	}
	folderTurn(t, time.Millisecond)
	if _, err := f.StagedFile(context.Background(), r.Check, "deploy.sh"); !errors.Is(err, ErrBadPath) {
		t.Errorf("StagedFile that waited its time = %v", err)
	}
	if n := strings.Count(out.String(), `to\u202eols": a file was not shown: `); n != 2 {
		t.Errorf("the log has %d of the views that ran out of time, want 2:\n%s", n, out)
	}
	// The user closed the page: nothing went wrong.
	gone, leave := context.WithCancel(context.Background())
	leave()
	folderTurn(t, time.Minute)
	was := out.Len()
	if _, err := f.StagedFile(gone, r.Check, "deploy.sh"); !errors.Is(err, ErrBadPath) || out.Len() != was {
		t.Errorf("StagedFile the caller ended = %v, log %s", err, out)
	}
	close(hang)
	if _, err := f.StagedFile(context.Background(), r.Check, "deploy.sh"); err != nil {
		t.Errorf("StagedFile once it answers = %v", err)
	}
}

func TestCheckFolderBusy(t *testing.T) {
	f := newSvcFolders(t, nil)
	r := f.check(t, f.tools(t, "tools"))
	for f.takeSlot() {
	}
	_, err := f.Check(context.Background(), CheckRequest{Address: f.tools(t, "tools")})
	wantFolderRefusal(t, "Check", err, "busy", BusyText)
	f.took()
	_, err = f.add(r.Check, "tools")
	wantFolderRefusal(t, "Add", err, "busy", BusyText)
	if c := f.took(); len(c) != 0 {
		t.Errorf("a busy add did %q", c)
	}
}

func TestAddFolder(t *testing.T) {
	f := newSvcFolders(t, nil)
	f.has = []string{"deploy.sh", "Upper"}
	dir := f.tools(t, "tools")
	folderWrite(t, 0o755, dir, "Upper")
	r := f.check(t, dir)
	*f.now = f.now.Add(time.Minute)
	got, err := f.add(r.Check, "mine")
	if err != nil || len(got) != 1 {
		t.Fatalf("Add = %+v, %v", got, err)
	}
	e := got[0]
	if e.Name != "mine" || e.Kind != KindFolder || e.Origin != OriginAdded || e.Source.Type != SourceFolder || e.Source.Path != dir {
		t.Errorf("entry = %+v", e)
	}
	// What the check found, at the time it was made.
	if e.Facts == nil || !e.Facts.BoxAsked || !slices.Equal(e.Facts.BoxHas, []string{"deploy.sh"}) || !e.Facts.Checked.Equal(fixedNow) {
		t.Errorf("facts = %+v", e.Facts)
	}
	if _, err := f.add(r.Check, "again"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("a second add of one check = %v", err)
	}

	// The image could not be asked: nothing is claimed, the folder is added.
	f.probeErr = errors.New("no docker")
	got, err = f.add(f.check(t, f.tools(t, "other")).Check, "other")
	if err != nil || got[0].Facts == nil || got[0].Facts.BoxAsked || len(got[0].Facts.BoxHas) != 0 {
		t.Errorf("Add after a failed probe = %+v, %v", got, err)
	}
}

// A refused add keeps the check, so the page can send it again.
func TestAddFolderKeepsTheCheck(t *testing.T) {
	f := newSvcFolders(t, nil)
	r := f.check(t, f.tools(t, "tools"))
	if _, err := f.add(f.check(t, f.tools(t, "other")).Check, "taken"); err != nil {
		t.Fatal(err)
	}
	f.took()
	_, err := f.add(r.Check, "Bad Name")
	wantFolderRefusal(t, "a bad name", err, "bad_name", BadNameText)
	_, err = f.add(r.Check, "taken")
	wantFolderRefusal(t, "a taken name", err, "name_taken", fmt.Sprintf(NameTakenFormat, "taken"))
	if c := f.took(); len(c) != 0 {
		t.Errorf("a refused name did %q", c)
	}
	f.writable = append(f.writable, WritablePlace{f.m.base, "workspace"})
	if _, err = f.add(r.Check, "tools"); err == nil {
		t.Fatal("added a folder a box can write")
	}
	f.writable = f.m.Writable()
	if _, err := f.add(r.Check, "tools"); err != nil {
		t.Errorf("Add after refusals = %v", err)
	}

	// Too old: the check is over.
	r = f.check(t, f.tools(t, "late"))
	*f.now = f.now.Add(checkTTL + time.Second)
	if _, err := f.add(r.Check, "late"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("Add of an old check = %v", err)
	}
}

func TestAddFolderRechecks(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	r := f.check(t, dir)
	f.writable = append(f.writable, WritablePlace{dir, "workspace"}) // a box started there since
	_, err := f.add(r.Check, "tools")
	wantFolderRefusal(t, "Add", err, "folder_writable", fmt.Sprintf(FolderWritableFormat, "is the folder a box works in ("+dir+")"))
	if _, ok := f.st.Get(KindFolder, "tools"); ok {
		t.Error("the folder is in the Library")
	}
}

// Two checks of one folder, or of nested ones, can both be open; one is added.
func TestAddFolderSameTwice(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	one, two, sub := f.check(t, dir), f.check(t, dir), f.check(t, folderMkdir(t, dir, "sub"))
	if _, err := f.add(one.Check, "one"); err != nil {
		t.Fatal(err)
	}
	f.took()
	_, err := f.add(two.Check, "two")
	wantFolderRefusal(t, "the same folder", err, "folder_same", fmt.Sprintf(FolderSameFormat, "one"))
	_, err = f.add(sub.Check, "sub")
	wantFolderRefusal(t, "a folder in it", err, "folder_overlap", fmt.Sprintf(FolderOverlapFormat, "one"))
	// Drop would let go of the folder that is in the Library.
	if c := f.took(); slices.ContainsFunc(c, func(s string) bool { return strings.HasPrefix(s, "drop") || strings.HasPrefix(s, "commit") }) {
		t.Errorf("calls = %q", c)
	}
}

// The check goes while its folder is checked again: another add of it was first.
func TestAddFolderCheckGoneMeanwhile(t *testing.T) {
	f := newSvcFolders(t, nil)
	r := f.check(t, f.tools(t, "tools"))
	f.disk = func(string) error {
		f.svcEnv.Service.mu.Lock()
		defer f.svcEnv.Service.mu.Unlock()
		delete(f.checks, r.Check)
		return nil
	}
	if _, err := f.add(r.Check, "tools"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("Add = %v, want ErrCheckExpired", err)
	}
	if _, ok := f.st.Get(KindFolder, "tools"); ok {
		t.Error("the folder is in the Library")
	}
}

func TestAddFolderUsesGuardOrder(t *testing.T) {
	var f *svcFolders
	var auditErr error
	f = newSvcFolders(t, func(action string, e Entry, _ string) error {
		f.note(action + " " + string(e.Kind) + "/" + e.Name)
		return auditErr
	})
	r := f.check(t, f.tools(t, "tools"))
	f.took()

	auditErr = errors.New("disk full")
	if _, err := f.add(r.Check, "mine"); !errors.Is(err, auditErr) {
		t.Fatalf("Add with no audit row = %v", err)
	}
	want := []string{"pending tools", "disk", "writable", "created folder/mine", "release tools"}
	if c := f.took(); !slices.Equal(c, want) {
		t.Errorf("a failed add did %q, want %q", c, want)
	}

	auditErr = nil
	if _, err := f.add(r.Check, "mine"); err != nil {
		t.Fatal(err)
	}
	want = []string{"pending tools", "disk", "writable", "created folder/mine", "commit tools", "release tools"}
	if c := f.took(); !slices.Equal(c, want) {
		t.Errorf("an add did %q, want %q", c, want)
	}
}

func TestRemoveFolderDropsGuard(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	if _, err := f.add(f.check(t, dir).Check, "mine"); err != nil {
		t.Fatal(err)
	}
	// A list edited by hand can hold one folder twice.
	twin := folderEntryAt("twin", dir)
	if err := f.st.Add(twin, "", "web"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Add(mcpEntry("docs"), "", "web"); err != nil {
		t.Fatal(err)
	}
	f.took()
	steps := []struct {
		kind Kind
		name string
		err  error
		want []string
	}{
		{KindMCP, "docs", nil, nil},
		{KindFolder, "nothing", ErrNotFound, nil},
		{KindFolder, "twin", nil, nil}, // "mine" still holds it
		{KindFolder, "mine", nil, []string{"drop tools"}},
	}
	for _, s := range steps {
		if err := f.Remove(s.kind, s.name, "web"); !errors.Is(err, s.err) {
			t.Errorf("Remove %s = %v, want %v", s.name, err, s.err)
		}
		if c := f.took(); !slices.Equal(c, s.want) {
			t.Errorf("Remove %s did %q, want %q", s.name, c, s.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "deploy.sh")); err != nil {
		t.Errorf("the user's folder was touched: %v", err)
	}

	// Not removed: the folder stays protected.
	failing := newSvcFolders(t, func(action string, _ Entry, _ string) error {
		if action == "deleted" {
			return errors.New("disk full")
		}
		return nil
	})
	if _, err := failing.add(failing.check(t, failing.tools(t, "tools")).Check, "mine"); err != nil {
		t.Fatal(err)
	}
	failing.took()
	if err := failing.Remove(KindFolder, "mine", "web"); err == nil {
		t.Error("removed with no audit row")
	}
	if c := failing.took(); len(c) != 0 {
		t.Errorf("a failed removal did %q", c)
	}
}

func folderEntryAt(name, path string) Entry {
	return Entry{Name: name, Kind: KindFolder, Origin: OriginAdded, Source: Source{Type: SourceFolder, Path: path}}
}

func TestStagedFileFolderOnlyListed(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	put := func(rel, body string, mode os.FileMode) {
		t.Helper()
		folderWrite(t, mode, dir, rel)
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("n", 130)
	put(".env", "a secret", 0o600)
	put("conf/id_rsa", "a key file", 0o600)
	put("odd\x01.pem", "an odd name", 0o600)
	put("notes.txt", "not listed", 0o644)
	put("lib/deep/run", "a link leads here", 0o644)
	put("big.pem", strings.Repeat("x", MaxViewBytes+1), 0o600)
	put(long+"1", "one", 0o755)
	put(long+"2", "two", 0o755)
	put("later.pem", "x", 0o600)
	put("sub/later.pem", "x", 0o600)
	put("gone.pem", "x", 0o600)
	outside := folderWrite(t, 0o644, f.m.base, "elsewhere", "file")
	link("./lib/deep/run", "inside")
	link(filepath.Join(dir, "lib/deep/run"), "inside-abs")
	link(outside, "out")
	link("lib", "to-folder")
	r := f.check(t, dir)

	for rel, want := range map[string]string{
		"deploy.sh":                         "#!/bin/sh\n",
		".env":                              "a secret",
		"conf/id_rsa":                       "a key file",
		`odd\x01.pem`:                       "an odd name",
		"./lib/deep/run":                    "a link leads here",
		filepath.Join(dir, "/lib/deep/run"): "a link leads here",
	} {
		if b, err := f.StagedFile(context.Background(), r.Check, rel); err != nil || string(b) != want {
			t.Errorf("StagedFile(%q) = %q, %v, want %q", rel, b, err, want)
		}
	}
	// Live: what is there now is shown.
	put(".env", "changed", 0o600)
	if b, err := f.StagedFile(context.Background(), r.Check, ".env"); err != nil || string(b) != "changed" {
		t.Errorf("StagedFile of a changed file = %q, %v", b, err)
	}

	// Swapped for links after the check: the file, its folder.
	swap := func(name, target string) {
		t.Helper()
		if err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, name+".old")); err != nil {
			t.Fatal(err)
		}
		link(target, name)
	}
	swap("later.pem", "notes.txt")
	swap("sub", "sub.old")
	swap("lib", "lib.old")
	if err := os.Remove(filepath.Join(dir, "gone.pem")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"", ".", "..", "notes.txt", "lib/deep/run", "../elsewhere/file", outside, "out", "inside", "lib", "odd\x01.pem",
		strings.Repeat("n", 120), "later.pem", "sub/later.pem", "gone.pem", "./lib/deep/run", "conf/../.env", filepath.Join(dir, ".env")} {
		if b, err := f.StagedFile(context.Background(), r.Check, rel); !errors.Is(err, ErrBadPath) {
			t.Errorf("StagedFile(%q) = %q, %v, want ErrBadPath", rel, b, err)
		}
	}
	if _, err := f.StagedFile(context.Background(), r.Check, "big.pem"); !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("a big file = %v", err)
	}

	// The folder itself, or one above it, is a link now.
	moved := dir + ".old"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	if b, err := f.StagedFile(context.Background(), r.Check, ".env"); !errors.Is(err, ErrBadPath) {
		t.Errorf("through a folder that is a link now = %q, %v", b, err)
	}
	below := f.tools(t, "above", "tools")
	under := f.check(t, below)
	above := filepath.Dir(below)
	if err := os.Rename(above, above+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(above+".old", above); err != nil {
		t.Fatal(err)
	}
	if b, err := f.StagedFile(context.Background(), under.Check, "deploy.sh"); !errors.Is(err, ErrBadPath) {
		t.Errorf("below a folder that is a link now = %q, %v", b, err)
	}
	*f.now = f.now.Add(checkTTL + time.Second)
	if _, err := f.StagedFile(context.Background(), r.Check, ".env"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("an old check = %v", err)
	}
}

// Nothing of a folder is kept, so it has no file, no version and no update.
func TestFolderHasNoVersionsNorUpdates(t *testing.T) {
	f := newSvcFolders(t, nil)
	got, err := f.add(f.check(t, f.tools(t, "tools")).Check, "mine")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.File(KindFolder, "mine", "deploy.sh"); !errors.Is(err, ErrNotFound) {
		t.Errorf("File = %v", err)
	}
	if _, err := f.FileAt(KindFolder, "mine", testCommit, "deploy.sh"); !errors.Is(err, ErrNotFound) {
		t.Errorf("FileAt = %v", err)
	}
	if (&Checker{}).due(got[0], *f.now) {
		t.Error("the daily check of sources takes a folder")
	}
}

func TestFolderCounts(t *testing.T) {
	base := folderBase(t)
	full, empty, gone, file := folderMkdir(t, base, "full"), folderMkdir(t, base, "empty"), filepath.Join(base, "gone"), folderWrite(t, 0o755, base, "file")
	folderWrite(t, 0o755, full, "a")
	folderWrite(t, 0o755, full, "b")
	folderWrite(t, 0o644, full, "notes.txt")
	big := folderMkdir(t, base, "big")
	for i := range listedEntriesMax + 5 {
		folderWrite(t, 0o755, big, fmt.Sprintf("p%d", i))
	}
	var c FolderCounts
	got := c.Count([]string{full, empty, gone, file, big, full}, time.Minute)
	for p, want := range map[string]int{full: 2, empty: 0, gone: -1, file: -1, big: listedEntriesMax} {
		if n, ok := got[p]; !ok || n != want {
			t.Errorf("Count %s = %d, %v, want %d", filepath.Base(p), n, ok, want)
		}
	}

	// A folder that does not answer keeps nobody waiting, and is asked once.
	hang := make(chan struct{})
	var asked atomic.Int32
	c.programs = func(p string) ([]string, error) {
		if p == "/hung" {
			asked.Add(1)
			<-hang
		}
		if p == "/sick" {
			return nil, syscall.EIO
		}
		return []string{"x"}, nil
	}
	for range 3 {
		got = c.Count([]string{"/hung", "/sick", full}, 500*time.Millisecond)
		if _, ok := got["/hung"]; ok || got[full] != 1 {
			t.Errorf("Count with a hung folder = %v", got)
		}
		if _, ok := got["/sick"]; ok {
			t.Errorf("a folder that cannot be read has a count: %v", got)
		}
	}
	close(hang)
	// The next list after the end of that read counts again.
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		if got = c.Count([]string{"/hung"}, time.Minute); got["/hung"] == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("Count once it answers = %v", got)
		}
	}
	if n := asked.Load(); n > 2 { // the one that hung, and maybe one after it ended
		t.Errorf("the hung folder was asked %d times", n)
	}
}

// A count that never ends costs one list its wait, not every list, and the
// folder is counted again some minutes later.
func TestFolderCountThatNeverEnds(t *testing.T) {
	folderLog(t)
	const wait = 300 * time.Millisecond
	hang := make(chan struct{})
	defer close(hang)
	var hung atomic.Bool
	var asked atomic.Int32
	hung.Store(true)
	now := fixedNow
	c := FolderCounts{now: func() time.Time { return now }, programs: func(p string) ([]string, error) {
		if p == "/hung" {
			asked.Add(1)
			if hung.Load() {
				<-hang
			}
		}
		return []string{"x"}, nil
	}}
	list := func(what string, waits, known bool, reads int32) {
		t.Helper()
		start := time.Now()
		got := c.Count([]string{"/hung", "/srv/tools"}, wait)
		if took := time.Since(start); (took >= wait) != waits {
			t.Errorf("%s took %v, want a wait: %v", what, took, waits)
		}
		if _, ok := got["/hung"]; ok != known || got["/srv/tools"] != 1 {
			t.Errorf("%s = %v, want the hung folder known: %v", what, got, known)
		}
		if n := asked.Load(); n != reads {
			t.Errorf("%s: %d reads so far, want %d", what, n, reads)
		}
	}
	list("the first list", true, false, 1)
	list("the second", false, false, 1)
	now = now.Add(folderReadStale - time.Second)
	list("one before the read is stale", false, false, 1)
	now = now.Add(time.Second)
	list("one with a new read that hangs too", true, false, 2)
	list("the one after it", false, false, 2)
	now = now.Add(2*folderReadStale - time.Second)
	hung.Store(false) // the disk is well again; the two reads never end
	list("one before the second read is stale", false, false, 2)
	now = now.Add(time.Second)
	list("one with a read that answers", false, true, 3)
	list("the list after that", false, true, 4)
}

// slowCounts counts folders with reads the test answers: reads[i] is what the
// i-th read waits for (nil: nothing), and it finds i+1 programs. Later reads
// answer at once.
type slowCounts struct {
	FolderCounts
	at    time.Time // the clock; set only between lists
	began atomic.Int32
}

func newSlowCounts(reads ...chan struct{}) *slowCounts {
	s := &slowCounts{at: fixedNow}
	s.programs = func(string) ([]string, error) {
		i := int(s.began.Add(1))
		if i <= len(reads) && reads[i-1] != nil {
			<-reads[i-1]
		}
		return make([]string, i), nil
	}
	s.now = func() time.Time { return s.at }
	return s
}

func (s *slowCounts) unended(p string) int {
	if f := s.byPath[p]; f != nil {
		return len(f.running)
	}
	return 0
}

// settled waits until only n reads of p have not ended.
func (s *slowCounts) settled(t *testing.T, p string, n int) {
	t.Helper()
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		left := s.unended(p)
		s.mu.Unlock()
		if left == n {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d reads of %s have not ended, want %d", left, p, n)
		}
	}
}

// A healthy folder whose count always takes longer than a list waits: its count
// shows on a later list, and only the first list waits.
func TestFolderCountSlow(t *testing.T) {
	const wait, p = 200 * time.Millisecond, "/slow"
	for _, spaced := range []bool{false, true} {
		var reads atomic.Int32
		c := &slowCounts{}
		c.programs = func(string) ([]string, error) {
			i := int(reads.Add(1))
			time.Sleep(wait + wait/2)
			return make([]string, i), nil
		}
		if n, ok := c.Count([]string{p}, wait)[p]; ok {
			t.Fatalf("spaced %v: the first list has %d", spaced, n)
		}
		first, was := 0, 0
		for list := 1; list <= 100 && (first == 0 || list < first+12); list++ {
			if spaced {
				c.settled(t, p, 0)
			} else {
				time.Sleep(wait / 10)
			}
			start := time.Now()
			n, ok := c.Count([]string{p}, wait)[p]
			if took := time.Since(start); took >= wait {
				t.Errorf("spaced %v: list %d took %v", spaced, list, took)
			}
			switch {
			case ok && first == 0:
				first = list
			case !ok && first > 0:
				t.Errorf("spaced %v: list %d lost the count", spaced, list)
			}
			if n < was || spaced && n != list {
				t.Errorf("spaced %v: list %d has %d after %d", spaced, list, n, was)
			}
			was = n
		}
		if first == 0 || spaced && first != 1 {
			t.Errorf("spaced %v: the count first shows on list %d", spaced, first)
		}
		c.settled(t, p, 0)
	}
}

// A folder that was slow once is counted freshly again when it is fast.
func TestFolderCountFastAgain(t *testing.T) {
	const p = "/once"
	slow := make(chan struct{})
	c := newSlowCounts(slow)
	c.Count([]string{p}, 20*time.Millisecond)
	close(slow)
	c.settled(t, p, 0)
	for i, want := range []int{1, 3, 4} { // the second read is the one behind the first answer
		if n := c.Count([]string{p}, time.Minute)[p]; n != want {
			t.Errorf("list %d = %d, want %d", i+2, n, want)
		}
		c.settled(t, p, 0)
	}
}

func TestFolderCountOlderEndsLast(t *testing.T) {
	folderLog(t)
	const p, wait = "/hung", 20 * time.Millisecond
	for _, slow := range []bool{true, false} { // the newer count
		older, newer := make(chan struct{}), make(chan struct{})
		c := newSlowCounts(older, newer)
		c.Count([]string{p}, wait)
		c.at = c.at.Add(folderReadStale)
		want := 2 // kept
		if slow {
			c.Count([]string{p}, wait)
			close(newer)
		} else {
			want = 3 // nothing is kept, so the next list counts
			close(newer)
			if n := c.Count([]string{p}, time.Minute)[p]; n != 2 {
				t.Fatalf("the newer count = %d", n)
			}
		}
		c.settled(t, p, 1)
		close(older)
		c.settled(t, p, 0)
		if n := c.Count([]string{p}, time.Minute)[p]; n != want {
			t.Errorf("newer slow %v: %d once the older count ended, want %d", slow, n, want)
		}
	}
}

// A folder that left the list and came back shows nothing from before.
func TestFolderCountForgets(t *testing.T) {
	const p, wait = "/back", 20 * time.Millisecond
	first, second := make(chan struct{}), make(chan struct{})
	c := newSlowCounts(first, second)
	c.Count([]string{p}, wait)
	close(first)
	c.settled(t, p, 0) // its answer is kept
	c.Count(nil, wait) // removed
	if n, ok := c.Count([]string{p}, wait)[p]; ok {
		t.Errorf("added again = %d, from before it was removed", n)
	}
	close(second)
	c.settled(t, p, 0)
	if n := c.Count([]string{p}, wait)[p]; n != 2 {
		t.Errorf("the list after that = %d, want 2", n)
	}
}

func TestFolderCountForgetsARunningOne(t *testing.T) {
	const p, wait = "/back", 20 * time.Millisecond
	first := make(chan struct{})
	c := newSlowCounts(first)
	c.Count([]string{p}, wait)
	c.Count(nil, wait) // removed while its count runs
	start := time.Now()
	if n, ok := c.Count([]string{p}, time.Minute)[p]; ok || time.Since(start) > 30*time.Second {
		t.Errorf("added again, with the old count running = %d, %v after %v", n, ok, time.Since(start))
	}
	close(first)
	c.settled(t, p, 0)
	if n := c.Count([]string{p}, time.Minute)[p]; n != 2 {
		t.Errorf("added again = %d, want a count of its own", n)
	}
}

// A path that is not a full one is told so, and is never taken for an address:
// no address and no git source starts like that.
func TestCheckFolderRelativePath(t *testing.T) {
	f := newSvcFolders(t, nil)
	for _, a := range []string{"~/ops/bin", "./bin", "../ops/bin", "  ~/ops/bin\n", "~/github.com/owner/repo", "~", "..", " ~\n"} {
		_, err := f.Check(context.Background(), CheckRequest{Address: a})
		wantFolderRefusal(t, "Check "+a, err, "folder_path", "Give the full path of a folder, starting with /.")
		if _, err := ParseAddress(a); err == nil {
			t.Errorf("ParseAddress(%q) accepts it: the folder refusal would hide an address", a)
		}
	}
	if calls := f.took(); len(calls) != 0 {
		t.Errorf("a path that is not full was looked at: %v", calls)
	}
}

// View finds a listed file by its shown text, a cut one included. A cut keeps
// the end, so names that end differently look different.
func TestStagedFileOfACutName(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	a, k := func(n int) string { return strings.Repeat("s", n) }, strings.Repeat("k", 70)
	target := filepath.Join("sub", strings.Repeat("t", 150)+"-end")
	folderWrite(t, 0o644, dir, a(150)+"-one.key")
	folderWrite(t, 0o644, dir, a(150)+"-two.key")
	folderWrite(t, 0o644, dir, target)
	if err := os.Symlink(target, filepath.Join(dir, "far")); err != nil {
		t.Fatal(err)
	}
	// Two that differ only where they are cut: neither is read.
	for _, middle := range []string{"a", "b"} {
		folderWrite(t, 0o644, dir, k+middle+k+".key")
	}
	r := f.check(t, dir)
	for _, shown := range []string{
		a(59) + "…" + a(52) + "-one.key",
		a(59) + "…" + a(52) + "-two.key",
		"sub/" + strings.Repeat("t", 55) + "…" + strings.Repeat("t", 56) + "-end",
	} {
		if b, err := f.StagedFile(context.Background(), r.Check, shown); err != nil || len(b) == 0 {
			t.Errorf("StagedFile(%q) = %q, %v", shown, b, err)
		}
	}
	same := strings.Repeat("k", 59) + "…" + strings.Repeat("k", 56) + ".key"
	if _, err := f.StagedFile(context.Background(), r.Check, same); !errors.Is(err, ErrBadPath) {
		t.Errorf("StagedFile of a text two files have = %v", err)
	}
}
