package toolstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

// exitError is a docker CLI that ended with this code.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitError) ExitCode() int { return int(e) }

var errKilled = errors.New("signal: killed")

// containerRun is the one `docker run` of a job, as the fake daemon sees it.
type containerRun struct {
	ctx            context.Context
	job            string
	env            []string
	stdin          io.Reader
	stdout, stderr io.Writer
}

// jobDocker plays docker for whole jobs. It keeps the containers that are there,
// so a test sees which ones a job left.
type jobDocker struct {
	mu    sync.Mutex
	calls []string // "ps", "ps instance", "run <name>", "rm <name>"
	there map[string]bool
	envs  [][]string

	run   func(c containerRun) error // nil: sends out
	out   []byte
	psErr error
	rmErr error
}

func (d *jobDocker) exec(ctx context.Context, argv, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	last := argv[len(argv)-1]
	d.mu.Lock()
	switch argv[1] {
	case "ps":
		call := "ps"
		if strings.Contains(strings.Join(argv, " "), "label="+labelInstallInstance+"=") {
			call = "ps instance"
		}
		d.calls = append(d.calls, call)
		defer d.mu.Unlock()
		if d.psErr != nil {
			return d.psErr
		}
		if call == "ps" {
			for n := range d.there {
				fmt.Fprintln(stdout, n)
			}
		}
		return nil
	case "rm":
		defer d.mu.Unlock()
		d.calls = append(d.calls, "rm "+last)
		if d.rmErr != nil {
			return d.rmErr
		}
		if d.there[last] {
			delete(d.there, last)
			fmt.Fprintln(stdout, last)
		}
		return nil
	}
	name := argv[slices.Index(argv, "--name")+1]
	d.calls = append(d.calls, "run "+name)
	d.envs = append(d.envs, slices.Clone(env))
	d.there[name] = true
	run := d.run
	d.mu.Unlock()
	if run == nil {
		run = func(c containerRun) error {
			if _, err := io.Copy(io.Discard, c.stdin); err != nil {
				return err
			}
			_, err := c.stdout.Write(d.out)
			return err
		}
	}
	err := run(containerRun{ctx: ctx, job: strings.TrimPrefix(name, containerPrefix), env: env, stdin: stdin, stdout: stdout, stderr: stderr})
	// --rm removes a container that ended. One whose CLI was killed runs on.
	if ctx.Err() == nil && !errors.Is(err, errKilled) {
		d.mu.Lock()
		delete(d.there, name)
		d.mu.Unlock()
	}
	return err
}

func (d *jobDocker) seen(prefix string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (d *jobDocker) left() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.there)
}

// jobImage is the box image of a job. idHook and hasHook run inside a call.
type jobImage struct {
	programImage
	idHook, hasHook func()
}

func (f *jobImage) ImageID() (string, error) {
	if f.idHook != nil {
		f.idHook()
	}
	return testImageID, nil
}

func (f *jobImage) Has(names []string) (map[string]bool, error) {
	if f.hasHook != nil {
		f.hasHook()
	}
	return f.programImage.Has(names)
}

type jobRig struct {
	*Runner
	t      *testing.T
	dir    string // <data>/tools
	docker *jobDocker
	image  *jobImage

	mu   sync.Mutex
	rows []AuditEvent
}

const (
	jobURL  = "https://github.com/o/r/releases/download/v1.2.3/tool.tar.gz?sig=" + fetchMark
	jobBody = "the download"
)

// saveDownload is what a fake Fetch leaves: the file, private to this user.
func saveDownload(dst *os.Root, name string) (FetchResult, error) {
	f, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return FetchResult{}, err
	}
	_, err = io.WriteString(f, jobBody)
	return FetchResult{Size: int64(len(jobBody)), SHA256: importSum(jobBody)}, errors.Join(err, f.Close())
}

// jobTar is a container's output with these executable files.
func jobTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	entries := []importEntry{dirEntry("files/")}
	var names []string
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		e := fileEntry("files/"+n, files[n])
		e.mode = 0o755
		entries = append(entries, e)
	}
	return importTar(t, entries...)
}

func newJobRig(t *testing.T) *jobRig {
	t.Helper()
	s, dir := openStore(t)
	g := &jobRig{t: t, dir: dir,
		docker: &jobDocker{there: map[string]bool{}, out: jobTar(t, map[string]string{"bin/tool": programAMD64})},
		image:  &jobImage{programImage: programImage{have: []string{"sh"}}}}
	g.Runner = &Runner{Docker: "docker", Instance: "dev", Store: s, Exec: g.docker.exec, Facts: g.image,
		Fetch: func(_ context.Context, _, _ string, _ int64, dst *os.Root, name string, _ func(done, total int64)) (FetchResult, error) {
			return saveDownload(dst, name)
		},
		Audit: func(e AuditEvent) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.rows = append(g.rows, e)
			return nil
		},
		Now: func() time.Time { return testNow }}
	return g
}

func toolJob(entry string) Job {
	return Job{Entry: entry, Vid: "1.2.3", Version: "1.2.3", Arch: ArchAMD64, URL: jobURL, SHA256: importSum(jobBody), Format: "tar.gz",
		Programs: []Program{{Name: "tool", Path: "bin/tool"}}, Actor: "me"}
}

func checkJob() Job {
	j := toolJob("")
	j.Vid, j.Version, j.Programs, j.Check = "", "", nil, true
	return j
}

func (g *jobRig) submit(j Job) string {
	g.t.Helper()
	id, err := g.Submit(j)
	if err != nil {
		g.t.Fatal(err)
	}
	return id
}

// wait returns the state a job ends in.
func (g *jobRig) wait(id string) JobState {
	g.t.Helper()
	pause := time.Millisecond
	for end := time.Now().Add(time.Hour); time.Now().Before(end); time.Sleep(pause) {
		pause = min(2*pause, time.Second)
		if st := g.State(id); st.Status == JobDone || st.Status == JobFailed {
			return st
		}
	}
	g.t.Fatalf("job %s did not end: %+v", id, g.State(id))
	return JobState{}
}

func (g *jobRig) wantFailed(id, code string) JobState {
	g.t.Helper()
	st := g.wait(id)
	if st.Status != JobFailed || st.Refusal == nil || st.Refusal.Code != code || st.Result != nil {
		g.t.Fatalf("state %+v, refusal %v; want failed with %s", st, st.Refusal, code)
	}
	return st
}

func (g *jobRig) wantDone(id string) JobState {
	g.t.Helper()
	st := g.wait(id)
	if st.Status != JobDone || st.Refusal != nil || st.Result == nil {
		g.t.Fatalf("state %+v, refusal %v; want done\n%s", st, st.Refusal, strings.Join(st.Log, "\n"))
	}
	return st
}

// wantNothing is what a job that failed leaves: no staged file and no version.
func (g *jobRig) wantNothing() {
	g.t.Helper()
	for _, d := range []string{tmpDir, storeDir} {
		if left := names(g.t, filepath.Join(g.dir, d)); len(left) != 0 {
			g.t.Errorf("%s/ holds %q", d, left)
		}
	}
	if n := g.docker.left(); n != 0 {
		g.t.Errorf("%d containers left", n)
	}
}

func (g *jobRig) actions() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, e := range g.rows {
		out = append(out, strings.TrimSuffix(strings.Join([]string{e.Action, e.Entry, e.Code}, " "), " "))
	}
	return out
}

// blockingFetch waits in the download until it is let go or its ctx ends. started
// gets the ctx of each download.
func (g *jobRig) blockingFetch() (started chan context.Context, letGo chan struct{}) {
	started, letGo = make(chan context.Context, 16), make(chan struct{})
	g.Fetch = func(ctx context.Context, _, _ string, _ int64, dst *os.Root, name string, _ func(done, total int64)) (FetchResult, error) {
		started <- ctx
		select {
		case <-letGo:
			return saveDownload(dst, name)
		case <-ctx.Done():
			return FetchResult{}, &Refusal{Code: CodeDownload, Detail: "stopped"}
		}
	}
	return started, letGo
}

func TestRunnerPlacesAReadyTool(t *testing.T) {
	g := newJobRig(t)
	j := toolJob("tofu")
	j.Version = "v1.2.3 (label)"
	j.Strip, j.Exclude = 1, []string{"a/b", "c"}
	id := g.submit(j)
	st := g.wantDone(id)

	rec, ok := g.Store.Ready("amd64", "tofu", "1.2.3")
	if !ok {
		t.Fatal("the version is not ready")
	}
	if rec.Inventory == "" {
		t.Error("the record has no digest of the file list")
	}
	rec.Inventory = ""
	want := Record{Entry: "tofu", Vid: "1.2.3", Arch: ArchAMD64, Installer: "release", Version: "v1.2.3 (label)",
		SourceHost: "github.com", SourcePath: "/o/r/releases/download/v1.2.3/tool.tar.gz",
		Size: int64(len(jobBody)), SHA256: importSum(jobBody), ImageID: testImageID, Files: 1, Bytes: 64,
		Programs: j.Programs, FinishedAt: testNow, Actor: "me"}
	if !reflect.DeepEqual(rec, want) {
		t.Errorf("record\n got %+v\nwant %+v", rec, want)
	}
	if v := current(t, g.Store, "amd64", "tofu"); v != "1.2.3" {
		t.Errorf("current = %q", v)
	}
	if left := names(t, filepath.Join(g.dir, tmpDir)); len(left) != 0 {
		t.Errorf("tmp/ holds %q", left)
	}
	if to, err := os.Readlink(filepath.Join(g.dir, "store/amd64/tofu/1.2.3/bin/tool")); err != nil || to != "../files/bin/tool" {
		t.Errorf("bin/tool -> %q, %v", to, err)
	}
	res := JobResult{Size: int64(len(jobBody)), SHA256: importSum(jobBody), ImageID: testImageID, Files: 1, Bytes: 64, Programs: j.Programs, Facts: []ProgramFact{}}
	if !reflect.DeepEqual(*st.Result, res) {
		t.Errorf("result %+v, want %+v", *st.Result, res)
	}
	if !st.EndedAt.Equal(testNow) {
		t.Errorf("ended at %v", st.EndedAt)
	}
	// A container that ended by itself is docker's to remove.
	if g.docker.seen("rm") != 0 {
		t.Errorf("calls %q", g.docker.calls)
	}
	// The limits are the ones Import has, and every input arrives.
	for _, e := range append(unpackLimitEnv(g.Store.Limits), "CULIBOX_TOOL_DIR="+workDir, "CULIBOX_TOOL_SHA256="+importSum(jobBody),
		"CULIBOX_TOOL_FORMAT=tar.gz", "CULIBOX_TOOL_STRIP=1", "CULIBOX_TOOL_EXCLUDE=a/b\nc") {
		if !slices.Contains(g.docker.envs[0], e) {
			t.Errorf("the container has no %q", e)
		}
	}
	if got, want := g.actions(), []string{"install_started tofu", "installed tofu"}; !slices.Equal(got, want) {
		t.Errorf("audit %q, want %q", got, want)
	}
	if e := g.rows[1]; e != (AuditEvent{Action: AuditInstalled, Job: id, Entry: "tofu", Vid: "1.2.3", Arch: ArchAMD64, Actor: "me"}) {
		t.Errorf("row %+v", e)
	}
	// The one version is there: a second click must not turn it into a failure.
	if _, err := g.Submit(j); !errors.Is(err, ErrExists) {
		t.Errorf("a version that is there: %v", err)
	}
}

// The whole job with the container's real script, run by this machine's sh.
func TestRunnerWithTheRealScript(t *testing.T) {
	needUnpackTools(t)
	entry := fileEntry("top/bin/tool", programAMD64)
	entry.mode = 0o755
	for _, c := range []struct {
		format, download string
		strip            int
	}{
		{"tar.gz", string(unpackGzip(t, importTar(t, dirEntry("top/"), dirEntry("top/bin/"), entry))), 1},
		{"bare", programAMD64, 0},
	} {
		g := newJobRig(t)
		g.Store.Limits.UnpackedBytes = 4 << 20
		g.Fetch = func(_ context.Context, _, _ string, _ int64, dst *os.Root, name string, _ func(done, total int64)) (FetchResult, error) {
			err := dst.WriteFile(name, []byte(c.download), 0o600)
			return FetchResult{Size: int64(len(c.download)), SHA256: importSum(c.download)}, err
		}
		work := filepath.Join(t.TempDir(), "work")
		g.docker.run = func(r containerRun) error {
			cmd := exec.CommandContext(r.ctx, "sh", "-c", unpackScript)
			// The last of two equal names counts.
			cmd.Env = append(slices.Clone(r.env), "PATH="+os.Getenv("PATH"), "CULIBOX_TOOL_DIR="+work)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = r.stdin, r.stdout, r.stderr
			return cmd.Run()
		}
		j := toolJob("tofu")
		j.Format, j.Strip = c.format, c.strip
		g.wantDone(g.submit(j))
		b, err := os.ReadFile(filepath.Join(g.dir, "store/amd64/tofu/1.2.3/bin/tool"))
		if err != nil || string(b) != programAMD64 {
			t.Errorf("%s: bin/tool = %q, %v", c.format, b, err)
		}
	}
}

func TestRunnerOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		started, letGo := g.blockingFetch()
		a, b, c := g.submit(toolJob("a")), g.submit(toolJob("b")), g.submit(checkJob())
		if a == b || !strings.HasPrefix(a, "job-") || !strings.HasPrefix(c, "check-") || !ValidName(a) || !ValidName(c) {
			t.Errorf("ids %q %q %q", a, b, c)
		}
		synctest.Wait()
		if len(started) != 1 || g.State(a).Status != JobWorking || g.State(b).Status != JobWaiting || g.State(c).Status != JobWaiting {
			t.Fatalf("%d started; %+v %+v %+v", len(started), g.State(a), g.State(b), g.State(c))
		}
		letGo <- struct{}{}
		g.wantDone(a)
		synctest.Wait()
		if g.State(b).Status != JobWorking || g.State(c).Status != JobWaiting {
			t.Errorf("after the first: %+v %+v", g.State(b), g.State(c))
		}
		close(letGo)
		g.wantDone(b)
		g.wantDone(c)
		// The queue was empty for a while: the next one starts again.
		time.Sleep(time.Minute)
		g.wantDone(g.submit(toolJob("d")))
	})
}

func TestRunnerQueueCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		_, letGo := g.blockingFetch()
		var ids []string
		for i := range 9 {
			ids = append(ids, g.submit(toolJob(fmt.Sprintf("t%d", i))))
			// Working at once, or it would take one of the eight places too.
			if st := g.State(ids[i]).Status; (st == JobWorking) != (i == 0) {
				t.Errorf("job %d is %s", i, st)
			}
		}
		if _, err := g.Submit(toolJob("one-more")); !errors.Is(err, ErrQueueFull) {
			t.Errorf("a ninth waiting job: %v", err)
		}
		// A cancelled one gives its place back.
		if err := g.Cancel(ids[4]); err != nil {
			t.Fatal(err)
		}
		ids[4] = g.submit(toolJob("one-more"))
		close(letGo)
		for _, id := range ids {
			g.wantDone(id)
		}
	})
}

func TestRunnerSameEntryOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		_, letGo := g.blockingFetch()
		g.submit(toolJob("a"))
		b := g.submit(toolJob("b"))
		other := toolJob("a")
		other.Vid = "2"
		for _, j := range []Job{toolJob("a"), toolJob("b"), other} { // running, waiting, another version
			if _, err := g.Submit(j); !errors.Is(err, ErrInstalling) {
				t.Errorf("%s %s again: %v", j.Entry, j.Vid, err)
			}
		}
		arm := toolJob("a")
		arm.Arch = ArchARM64
		armID := g.submit(arm)
		// A check has no entry, so two of them never stand in each other's way.
		checks := []string{g.submit(checkJob()), g.submit(checkJob())}
		if err := g.Cancel(b); err != nil {
			t.Fatal(err)
		}
		b = g.submit(toolJob("b"))
		close(letGo)
		g.wantFailed(armID, CodeOtherArch)
		for _, id := range append(checks, b) {
			g.wantDone(id)
		}
	})
}

func TestRunnerSubmitRefuses(t *testing.T) {
	g := newJobRig(t)
	for name, change := range map[string]func(*Job){
		"entry":     func(j *Job) { j.Entry = "../x" },
		"vid":       func(j *Job) { j.Vid = "a/b" },
		"arch":      func(j *Job) { j.Arch = "riscv64" },
		"programs":  func(j *Job) { j.Programs = nil },
		"bare name": func(j *Job) { j.Check, j.Format, j.Programs = true, "bare", nil },
	} {
		j := toolJob("a")
		change(&j)
		if id, err := g.Submit(j); err == nil || id != "" {
			t.Errorf("%s: %q, %v", name, id, err)
		}
	}
	if len(g.actions()) != 0 {
		t.Errorf("audit %q", g.actions())
	}
}

// A cancel and the time limit end a job in whatever step it is in.
func TestRunnerTimeoutAndCancelRemoveTheContainer(t *testing.T) {
	inContainer := func(g *jobRig, _ chan struct{}) {
		g.docker.run = func(c containerRun) error {
			c.stdout.Write(g.docker.out[:700])
			<-c.ctx.Done()
			return errKilled
		}
	}
	steps := map[string]func(g *jobRig, letGo chan struct{}){
		"download":  func(g *jobRig, _ chan struct{}) { g.blockingFetch() },
		"container": inContainer,
		"late container": func(g *jobRig, _ chan struct{}) {
			// Docker finishes the create a second after its CLI was killed.
			g.docker.run = func(c containerRun) error {
				<-c.ctx.Done()
				g.docker.mu.Lock()
				defer g.docker.mu.Unlock()
				delete(g.docker.there, containerName(c.job))
				time.AfterFunc(time.Second, func() {
					g.docker.mu.Lock()
					defer g.docker.mu.Unlock()
					g.docker.there[containerName(c.job)] = true
				})
				return errKilled
			}
		},
		// These two calls cannot be ended. The job does not wait for them.
		"image ID": func(g *jobRig, letGo chan struct{}) { g.image.idHook = func() { <-letGo } },
		"image programs": func(g *jobRig, letGo chan struct{}) {
			g.docker.out = jobTar(g.t, map[string]string{"bin/tool": "#!/usr/bin/env python3\n"})
			g.image.hasHook = func() { <-letGo }
		},
	}
	for name, setUp := range steps {
		for _, code := range []string{CodeCancelled, CodeTimeout} {
			synctest.Test(t, func(t *testing.T) {
				g := newJobRig(t)
				letGo := make(chan struct{})
				setUp(g, letGo)
				id := g.submit(toolJob("tofu"))
				start := time.Now()
				time.Sleep(time.Minute)
				synctest.Wait()
				if g.State(id).Status != JobWorking {
					t.Fatalf("%s: %+v", name, g.State(id))
				}
				if code == CodeCancelled {
					if err := g.Cancel(id); err != nil {
						t.Fatal(err)
					}
				}
				st := g.wantFailed(id, code)
				took := time.Since(start)
				if code == CodeTimeout && (took < 20*time.Minute || took > 21*time.Minute || st.Refusal.Limit != 20) {
					t.Errorf("%s: timed out after %v with the limit %d", name, took, st.Refusal.Limit)
				}
				if code == CodeCancelled && took > time.Minute+10*time.Second {
					t.Errorf("%s: the cancel took %v", name, took-time.Minute)
				}
				g.wantNothing()
				if removed := g.docker.seen("rm") > 0; removed != strings.HasSuffix(name, "container") {
					t.Errorf("%s: docker calls %q", name, g.docker.calls)
				}
				if s, err := g.Store.State(); err != nil || s.Failed["tofu"][ArchAMD64].Code != code {
					t.Errorf("%s: state.json %+v, %v", name, s, err)
				}
				last := AuditInstallFailed
				if code == CodeCancelled {
					last = AuditInstallCancelled
				}
				if got, want := g.actions(), []string{"install_started tofu", last + " tofu " + code}; !slices.Equal(got, want) {
					t.Errorf("%s: audit %q, want %q", name, got, want)
				}
				close(letGo)
				synctest.Wait()
			})
		}
	}
}

func TestRunnerCancelWaitingEndedUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		started, letGo := g.blockingFetch()
		a, b := g.submit(toolJob("a")), g.submit(toolJob("b"))
		synctest.Wait()
		if err := g.Cancel(b); err != nil {
			t.Fatal(err)
		}
		// It ends at once, without its turn.
		if st := g.State(b); st.Status != JobFailed || st.Refusal.Code != CodeCancelled {
			t.Errorf("a cancelled waiting job: %+v", st)
		}
		close(letGo)
		g.wantDone(a)
		synctest.Wait()
		if len(started) != 1 {
			t.Errorf("%d downloads, want one", len(started))
		}
		// It never started, so the tool has no failed install.
		if s, err := g.Store.State(); err != nil || len(s.Failed) != 0 {
			t.Errorf("state.json %+v, %v", s, err)
		}
		if got, want := g.actions(), []string{"install_started a", "install_cancelled b cancelled", "installed a"}; !slices.Equal(got, want) {
			t.Errorf("audit %q, want %q", got, want)
		}
		for _, id := range []string{a, b} {
			before := g.State(id)
			if err := g.Cancel(id); !errors.Is(err, ErrJobEnded) {
				t.Errorf("cancel of an ended job: %v", err)
			}
			if !reflect.DeepEqual(g.State(id), before) {
				t.Errorf("the cancel changed %+v to %+v", before, g.State(id))
			}
		}
		if err := g.Cancel("job-0"); !errors.Is(err, ErrNoJob) {
			t.Errorf("cancel of an unknown job: %v", err)
		}
		if st := g.State("job-0"); st.Status != JobUnknown {
			t.Errorf("an unknown job: %+v", st)
		}
	})
}

// While a tool is being placed a cancel still counts, up to the moment it is made
// current. From then on it is refused, so its answer is never wrong.
func TestJobCancelWhileItIsPlaced(t *testing.T) {
	g := newJobRig(t)
	id := make(chan string, 1)
	var once sync.Once
	var err error
	g.Store.visit = func(rel string) {
		if rel == "files/bin/tool" { // the walk of the staged tree, in Place
			once.Do(func() { err = g.Cancel(<-id) })
		}
	}
	job := g.submit(toolJob("tofu"))
	id <- job
	g.wantFailed(job, CodeCancelled)
	if err != nil {
		t.Errorf("cancel in the walk: %v", err)
	}
	g.wantNothing()

	g = newJobRig(t)
	rename := g.Store.rename
	g.Store.rename = func(root *os.Root, from, to string) error {
		if strings.HasPrefix(to, storeDir+"/") {
			err = g.Cancel(<-id)
		}
		return rename(root, from, to)
	}
	job = g.submit(toolJob("tofu"))
	id <- job
	g.wantDone(job)
	if !errors.Is(err, ErrJobEnded) {
		t.Errorf("cancel at the rename: %v", err)
	}
	if _, ok := g.Store.Ready("amd64", "tofu", "1.2.3"); !ok {
		t.Error("the tool is not there")
	}
}

func TestRunnerForgetsOldJobs(t *testing.T) {
	g := newJobRig(t)
	g.Fetch = func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (FetchResult, error) {
		return FetchResult{}, &Refusal{Code: CodeChecksum}
	}
	var ids []string
	for range maxEndedJobs + 3 {
		id := g.submit(toolJob("a"))
		g.wantFailed(id, CodeChecksum)
		ids = append(ids, id)
	}
	for i, id := range ids {
		if known := g.State(id).Status != JobUnknown; known != (i >= 3) {
			t.Errorf("job %d known = %v", i, known)
		}
	}
	if err := g.Cancel(ids[0]); !errors.Is(err, ErrNoJob) {
		t.Errorf("cancel of a forgotten job: %v", err)
	}
}

func TestRunnerLogCapAndNoQuery(t *testing.T) {
	g := newJobRig(t)
	g.docker.run = func(c containerRun) error {
		// A name that could turn the line round, clear a terminal or start a line
		// of its own; its runes arrive in pieces.
		for _, b := range []byte("tar: bad\x1b[2J\u202egpj\u2028x\u009b\xff\r\u00e9\n") {
			c.stderr.Write([]byte{b})
		}
		for i := range 40000 {
			fmt.Fprintf(c.stderr, "line %d\n", i)
		}
		return exitError(1)
	}
	st := g.wantFailed(g.submit(toolJob("tofu")), CodeContainer)

	b, err := os.ReadFile(filepath.Join(g.dir, "logs/tofu/1.2.3.log"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if len(b) > 256<<10 || len(b) < 200<<10 {
		t.Errorf("the log is %d bytes", len(b))
	}
	if want := `tar: bad\x1b[2J\u202egpj\u2028x\u009b\xff\ré` + "\n"; !strings.Contains(text, want) {
		t.Errorf("no line %q in\n%s", want, text[:600])
	}
	for _, want := range []string{"github.com/o/r/releases/download/v1.2.3/tool.tar.gz", "\nline 0\n", "\nline 39999\n", "left out"} {
		if !strings.Contains(text, want) {
			t.Errorf("the log has no %q", want)
		}
	}
	if strings.Contains(text, fetchMark) || strings.Contains(text, "?sig") {
		t.Error("the log holds the query of the address")
	}
	if len(st.Log) != 40 || !strings.HasPrefix(st.Log[0], "line 399") {
		t.Errorf("%d log lines, first %q", len(st.Log), st.Log[0])
	}
	if s, err := g.Store.State(); err != nil || s.Failed["tofu"][ArchAMD64].Code != CodeContainer {
		t.Errorf("state.json %+v, %v", s, err)
	}
	if fi, err := os.Stat(filepath.Join(g.dir, "logs/tofu/1.2.3.log")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("log mode %v, %v", fi.Mode(), err)
	}
	g.wantNothing()
}

func TestJobLogBounds(t *testing.T) {
	for _, c := range []struct {
		name, unit string
		n          int
	}{{"one line without an end", "\u00e9", 5000}, {"escaped", "\x01", 5000}, {"lines", "ab\n", 5000}, {"small", "x", 10}} {
		l := &jobLog{max: 1000}
		for range c.n {
			io.WriteString(l, c.unit)
		}
		text := l.text()
		if len(text) > 1000 || !utf8.ValidString(text) || (c.n == 10) != (text == strings.Repeat("x", 10)) {
			t.Errorf("%s: %d bytes, valid %v", c.name, len(text), utf8.ValidString(text))
		}
	}
	l := &jobLog{max: 1000}
	io.WriteString(l, "half\xc3")
	l.line("two\nlines")
	if got, want := l.text(), "half\\xc3\ntwo; lines\n"; got != want {
		t.Errorf("text %q, want %q", got, want)
	}
}

func TestRunnerOutlivesTheRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		started, letGo := g.blockingFetch()
		request, end := context.WithCancel(context.Background())
		ids := make(chan string, 1)
		go func() {
			ids <- g.submit(toolJob("tofu"))
			<-request.Done()
		}()
		id, ctx := <-ids, <-started
		end()
		synctest.Wait()
		if ctx.Err() != nil || g.State(id).Status != JobWorking {
			t.Errorf("the job ended with its request: %v, %+v", ctx.Err(), g.State(id))
		}
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > 20*time.Minute {
			t.Errorf("deadline %v %v", d, ok)
		}
		close(letGo)
		g.wantDone(id)
	})
}

func TestRunnerStateCarriesDownloadProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		next := make(chan struct{})
		g.Fetch = func(_ context.Context, _, _ string, limit int64, dst *os.Root, name string, progress func(done, total int64)) (FetchResult, error) {
			if limit != g.Store.Limits.DownloadBytes {
				t.Errorf("limit %d", limit)
			}
			progress(3, 12)
			<-next
			progress(12, 12)
			<-next
			return saveDownload(dst, name)
		}
		id := g.submit(toolJob("tofu"))
		synctest.Wait()
		if st := g.State(id); st.Status != JobWorking || st.Done != 3 || st.Total != 12 {
			t.Errorf("state %+v", st)
		}
		next <- struct{}{}
		synctest.Wait()
		if st := g.State(id); st.Done != 12 || st.Total != 12 {
			t.Errorf("state %+v", st)
		}
		next <- struct{}{}
		g.wantDone(id)
	})
}

func TestStoreNeverHalfVisibleDuringAJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		next := make(chan struct{})
		g.docker.run = func(c containerRun) error {
			for part := range slices.Chunk(g.docker.out, 512) {
				if _, err := c.stdout.Write(part); err != nil {
					return err
				}
				<-next
			}
			return nil
		}
		id := g.submit(toolJob("tofu"))
		parts := 0
		for range slices.Chunk(g.docker.out, 512) {
			synctest.Wait()
			if left := names(t, filepath.Join(g.dir, storeDir)); len(left) != 0 {
				t.Errorf("part %d: store/ holds %q", parts, left)
			}
			if got := names(t, filepath.Join(g.dir, tmpDir)); !slices.Equal(got, []string{id}) {
				t.Errorf("part %d: tmp/ holds %q, want the job's own id", parts, got)
			}
			if _, ok := g.Store.Ready("amd64", "tofu", "1.2.3"); ok {
				t.Errorf("part %d: the tool is ready", parts)
			}
			parts++
			next <- struct{}{}
		}
		g.wantDone(id)
	})
}

func TestRunnerBootOrder(t *testing.T) {
	const old = "job-00ff"
	leftover := func(t *testing.T) *jobRig {
		g := newJobRig(t)
		stage(t, g.Store, g.dir, old)
		if err := os.Mkdir(filepath.Join(g.dir, tmpDir, ".del-1"), 0o700); err != nil {
			t.Fatal(err)
		}
		g.docker.there[containerName(old)] = true
		g.docker.there[containerName("job-of-another")] = true
		return g
	}

	g := leftover(t)
	if err := g.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ps", "rm " + containerName(old), "ps instance"}; !slices.Equal(g.docker.calls, want) {
		t.Errorf("docker calls %q, want %q", g.docker.calls, want)
	}
	if left := names(t, filepath.Join(g.dir, tmpDir)); len(left) != 0 {
		t.Errorf("tmp/ holds %q", left)
	}

	// The folder is all that says whose the container is, so it stays with it.
	g = leftover(t)
	g.docker.rmErr = errors.New("exit status 1")
	if err := g.Boot(context.Background()); err == nil {
		t.Error("a container that stays is not an error")
	}
	if left := names(t, filepath.Join(g.dir, tmpDir)); !slices.Contains(left, old) {
		t.Errorf("tmp/ holds %q, want %s still", left, old)
	}
	if g.docker.seen("ps instance") != 1 {
		t.Errorf("no sweep: %q", g.docker.calls)
	}

	// The sweep's own error is logged and no more.
	g = newJobRig(t)
	g.docker.psErr = errors.New("exit status 1")
	if err := g.Boot(context.Background()); err != nil || g.docker.seen("ps instance") != 1 {
		t.Errorf("boot: %v, calls %q", err, g.docker.calls)
	}
	g.wantDone(g.submit(toolJob("tofu"))) // the sweep before a job fails too
	if g.docker.seen("ps instance") != 2 {
		t.Errorf("calls %q, want a sweep before the job", g.docker.calls)
	}
	// A boot clears tmp/, so it is refused once there may be a job's folder.
	check := g.wantDone(g.submit(checkJob()))
	if err := g.Boot(context.Background()); err == nil {
		t.Error("a boot after a job is not refused")
	}
	if _, err := os.Stat(filepath.Join(g.dir, check.Result.Tree)); err != nil {
		t.Error(err)
	}
}

// A job that comes in while the boot still cleans up waits for it.
func TestRunnerBootHoldsJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		inSweep, letGo := make(chan struct{}), make(chan struct{})
		real := g.Exec
		var once sync.Once
		g.Exec = func(ctx context.Context, argv, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
			once.Do(func() { close(inSweep); <-letGo })
			return real(ctx, argv, env, stdin, stdout, stderr)
		}
		booted := make(chan error, 1)
		go func() { booted <- g.Boot(context.Background()) }()
		<-inSweep
		id := g.submit(toolJob("tofu"))
		synctest.Wait()
		if st := g.State(id); st.Status != JobWaiting {
			t.Errorf("state %+v during the boot", st)
		}
		close(letGo)
		if err := <-booted; err != nil {
			t.Error(err)
		}
		g.wantDone(id)
	})
}

func TestJobOtherArchLeavesNothing(t *testing.T) {
	g := newJobRig(t)
	g.docker.out = jobTar(t, map[string]string{"bin/tool": programARM64, "bin/good": programAMD64})
	j := toolJob("tofu")
	j.Programs = append(j.Programs, Program{Name: "good", Path: "bin/good"})
	g.wantFailed(g.submit(j), CodeOtherArch)
	g.wantNothing()

	g.docker.out = jobTar(t, map[string]string{"bin/tool": programARM64, "tool2": programARM64})
	g.wantFailed(g.submit(checkJob()), CodeOtherArch)
	g.wantNothing()
}

func TestJobMachOLeavesNothing(t *testing.T) {
	g := newJobRig(t)
	g.docker.out = jobTar(t, map[string]string{"bin/tool": programMachO})
	g.wantFailed(g.submit(toolJob("tofu")), CodeOtherSystem)
	g.wantNothing()
	g.wantFailed(g.submit(checkJob()), CodeOtherSystem)
	g.wantNothing()
}

func TestJobDiskCheckedTwice(t *testing.T) {
	g := newJobRig(t)
	lim := g.Store.Limits
	const size = int64(len(jobBody))
	// What the volume and the imported tree can both take, and the floor.
	need := lim.FreeBytes + 2*lim.UnpackedBytes
	var free uint64
	g.Store.free = func(dir string) (uint64, error) {
		if dir != g.dir {
			t.Errorf("asked about %s", dir)
		}
		return free, nil
	}
	fetched := 0
	g.Fetch = func(_ context.Context, _, _ string, _ int64, dst *os.Root, name string, _ func(done, total int64)) (FetchResult, error) {
		fetched++
		free = uint64(need+size) - 1 // something else filled the disk meanwhile
		return saveDownload(dst, name)
	}

	free = uint64(need) - 1
	st := g.wantFailed(g.submit(toolJob("tofu")), CodeDisk)
	if fetched != 0 || st.Refusal.Limit != need {
		t.Errorf("%d downloads, limit %d, want none and %d", fetched, st.Refusal.Limit, need)
	}
	free = uint64(need)
	st = g.wantFailed(g.submit(toolJob("tofu")), CodeDisk)
	if fetched != 1 || g.docker.seen("run") != 0 || st.Refusal.Limit != need+size {
		t.Errorf("%d downloads, calls %q, limit %d, want %d", fetched, g.docker.calls, st.Refusal.Limit, need+size)
	}
	g.wantNothing()

	// The disk fills in the middle of a step: the same code, and a number.
	free = 1 << 40
	g.Fetch = func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (FetchResult, error) {
		return FetchResult{}, fetchSaveRefusal(syscall.ENOSPC)
	}
	if st := g.wantFailed(g.submit(toolJob("tofu")), CodeDisk); st.Refusal.Limit != need {
		t.Errorf("limit %d, want %d", st.Refusal.Limit, need)
	}
	if ref := g.refusal(fmt.Errorf("toolstore: import a tool: %w", syscall.ENOSPC)); ref.Code != CodeDisk || ref.Limit != need {
		t.Errorf("a full disk in the import: %+v", ref)
	}

	// The disk has room and the store has not.
	place(t, g.Store, g.dir, "amd64", "other", "1")
	g.Store.Limits.StoreBytes = 1
	st = g.wantFailed(g.submit(toolJob("tofu")), CodeStoreFull)
	if st.Refusal.Limit != 1 || g.docker.seen("run") != 0 {
		t.Errorf("limit %d, calls %q", st.Refusal.Limit, g.docker.calls)
	}
}

// Import says nothing about how the container ended.
func TestJobContainerExit(t *testing.T) {
	for _, c := range []struct {
		err   error
		code  string
		limit int64
	}{
		{exitError(unpackTooBigExit), CodeTooBigUnpacked, DefaultLimits().UnpackedBytes},
		{exitError(unpackTooManyFilesExit), CodeTooManyFiles, int64(DefaultLimits().Files)},
		{exitError(1), CodeContainer, 0},
		{exec.ErrWaitDelay, CodeContainer, 0},
	} {
		for _, whole := range []bool{true, false} {
			g := newJobRig(t)
			g.docker.run = func(r containerRun) error {
				if whole {
					r.stdout.Write(g.docker.out)
				}
				return c.err
			}
			st := g.wantFailed(g.submit(toolJob("tofu")), c.code)
			if st.Refusal.Limit != c.limit {
				t.Errorf("%v: limit %d, want %d", c.err, st.Refusal.Limit, c.limit)
			}
			g.wantNothing()
			if g.docker.seen("rm") != 1 {
				t.Errorf("%v: calls %q, want one removal", c.err, g.docker.calls)
			}
		}
	}
	// Exit 0 and half a tool.
	g := newJobRig(t)
	g.docker.out = g.docker.out[:1024]
	g.wantFailed(g.submit(toolJob("tofu")), CodeContainer)
	g.wantNothing()
}

// A container that would write on for ever is ended when its stream is refused.
func TestJobImportRefusalEndsTheContainer(t *testing.T) {
	for name, afterwards := range map[string]func(c containerRun) error{
		"it sees the closed stream": func(c containerRun) error {
			for {
				if _, err := c.stdout.Write(make([]byte, 512)); err != nil {
					return err
				}
			}
		},
		"it does not write again": func(c containerRun) error { <-c.ctx.Done(); return errKilled },
	} {
		synctest.Test(t, func(t *testing.T) {
			g := newJobRig(t)
			hard := retypeEntry(jobTar(t, map[string]string{"x": ""})[512:], '1')
			g.docker.run = func(c containerRun) error {
				c.stdout.Write(hard)
				return afterwards(c)
			}
			start := time.Now()
			g.wantFailed(g.submit(toolJob("tofu")), CodeHardLink)
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("%s: it took %v", name, took)
			}
			g.wantNothing()
		})
	}
}

func TestJobContainerThatStays(t *testing.T) {
	g := newJobRig(t)
	g.docker.rmErr = errors.New("exit status 1")
	g.docker.run = func(containerRun) error { return exitError(125) }
	id := g.submit(toolJob("tofu"))
	g.wantFailed(id, CodeContainer)
	// The next boot finds the container by the job's folder; what was in it goes.
	if left := names(t, filepath.Join(g.dir, tmpDir)); !slices.Equal(left, []string{id}) {
		t.Fatalf("tmp/ holds %q, want %q", left, id)
	}
	if left := names(t, filepath.Join(g.dir, tmpDir, id)); len(left) != 0 {
		t.Errorf("the job's folder holds %q", left)
	}
}

func TestJobCheckStages(t *testing.T) {
	g := newJobRig(t)
	g.docker.out = jobTar(t, map[string]string{
		"bin/tool": programAMD64, "mac": programMachO, "script": "#!/usr/bin/env python3\n",
		"tool": programAMD64, "bin/deep/x": programAMD64, "lib/y": programAMD64, "a b": programAMD64,
	})
	id := g.submit(checkJob())
	st := g.wantDone(id)
	res := st.Result
	if res.Tree != "tmp/"+id+"/tree" {
		t.Errorf("tree %q", res.Tree)
	}
	// Of two files with one name only one can be added.
	want := []Program{{"mac", "mac"}, {"script", "script"}, {"tool", "tool"}}
	if !slices.Equal(res.Programs, want) {
		t.Errorf("programs %+v, want %+v", res.Programs, want)
	}
	if want := []ProgramFact{programRefused("mac", CodeOtherSystem), programLacks("script", "python3")}; !slices.Equal(res.Facts, want) {
		t.Errorf("facts %+v, want %+v", res.Facts, want)
	}
	// Only files/: the programs a user picks make bin/ later.
	if got := names(t, filepath.Join(g.dir, res.Tree)); !slices.Equal(got, []string{filesDir}) {
		t.Errorf("the staged tree holds %q", got)
	}
	if got := names(t, filepath.Join(g.dir, tmpDir, id)); !slices.Equal(got, []string{"tree"}) {
		t.Errorf("the job's folder holds %q", got)
	}
	if left := names(t, filepath.Join(g.dir, storeDir)); len(left) != 0 {
		t.Errorf("store/ holds %q", left)
	}
	if left := names(t, filepath.Join(g.dir, logsDir)); len(left) != 0 {
		t.Errorf("logs/ holds %q", left)
	}
	if g.rows[1] != (AuditEvent{Action: AuditInstalled, Job: id, Arch: ArchAMD64, Actor: "me", Check: true}) {
		t.Errorf("row %+v", g.rows[1])
	}
	if err := g.Store.RemoveTmp(id); err != nil {
		t.Fatal(err)
	}

	g.docker.out = jobTar(t, map[string]string{"lib/y": programAMD64})
	g.wantFailed(g.submit(checkJob()), CodeNoProgram)
	g.wantNothing()
}

func TestJobFactsAreInTheResult(t *testing.T) {
	g := newJobRig(t)
	g.docker.out = jobTar(t, map[string]string{"bin/tool": "#!/usr/bin/env python3\n"})
	st := g.wantDone(g.submit(toolJob("tofu")))
	if want := []ProgramFact{{Program: "tool", Path: "bin/tool", Interp: "python3"}}; !slices.Equal(st.Result.Facts, want) {
		t.Errorf("facts %+v, want %+v", st.Result.Facts, want)
	}
}

func TestJobUnknownWrapper(t *testing.T) {
	g := newJobRig(t)
	j := toolJob("tofu")
	j.Wrapper = "gcloud"
	g.wantFailed(g.submit(j), CodeContainer)
	g.wantNothing()
}

// An install that cannot be recorded does not start, as a Library change does not.
func TestRunnerAuditFailure(t *testing.T) {
	g := newJobRig(t)
	g.Audit = func(AuditEvent) error { return errors.New("no audit") }
	g.Fetch = func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (FetchResult, error) {
		t.Error("the download started")
		return FetchResult{}, errors.New("no")
	}
	g.wantFailed(g.submit(toolJob("tofu")), CodeContainer)
	g.wantNothing()
}

// The size of one state is bounded: a hostile archive decides how many programs
// there are.
func TestJobCheckBoundsThePrograms(t *testing.T) {
	inv := Inventory{}
	for i := range maxFoundPrograms + 5 {
		inv.Files = append(inv.Files, InventoryFile{Path: fmt.Sprintf("p%d", i), Exec: true})
	}
	if n := len(findPrograms(inv)); n != maxFoundPrograms {
		t.Errorf("%d programs", n)
	}
	if got := findPrograms(Inventory{Files: []InventoryFile{{Path: "readme"}, {Path: "bin/ab", Exec: true}, {Path: "bin/AB", Exec: true}}}); len(got) != 2 {
		t.Errorf("programs %+v", got)
	}
}

func TestJobInventoryDigest(t *testing.T) {
	inv := Inventory{Files: []InventoryFile{{Path: "a", Size: 1, SHA256: importSum("a")}}}
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if got := inventoryDigest(inv); got != importSum(string(bytes.TrimSpace(b))) {
		t.Errorf("digest %q", got)
	}
}
