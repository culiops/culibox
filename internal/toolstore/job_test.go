package toolstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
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
	idErr           error
}

func (f *jobImage) ImageID() (string, error) {
	if f.idHook != nil {
		f.idHook()
	}
	return testImageID, f.idErr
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
		out = append(out, strings.TrimRight(strings.Join([]string{e.Action, e.Entry, e.Code}, " "), " "))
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
		SourceHost: "github.com",
		Size:       int64(len(jobBody)), SHA256: importSum(jobBody), ImageID: testImageID, Files: 1, Bytes: 64,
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
		"entry":      func(j *Job) { j.Entry = "../x" },
		"vid":        func(j *Job) { j.Vid = "a/b" },
		"arch":       func(j *Job) { j.Arch = "riscv64" },
		"programs":   func(j *Job) { j.Programs = nil },
		"bare name":  func(j *Job) { j.Check, j.Format, j.Programs = true, "bare", nil },
		"wrapper":    func(j *Job) { j.Wrapper = "nobody" },
		"format":     func(j *Job) { j.Format = "rar" },
		"no format":  func(j *Job) { j.Format = "" },
		"strip":      func(j *Job) { j.Strip = -1 },
		"size":       func(j *Job) { j.Size = -1 },
		"zip strip":  func(j *Job) { j.Format, j.Strip = "zip", 1 },
		"zip excl":   func(j *Job) { j.Format, j.Exclude = "zip", []string{"a"} },
		"bare strip": func(j *Job) { j.Format, j.Strip = "bare", 1 },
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
				if slices.Contains(st.Log, "Placing it in the store") {
					t.Errorf("%s: it went on to the next step: %q", name, st.Log)
				}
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

	b, err := os.ReadFile(filepath.Join(g.dir, "logs/amd64/tofu/1.2.3.log"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if len(b) > 256<<10 || len(b) < 200<<10 {
		t.Errorf("the log is %d bytes", len(b))
	}
	if want := `| tar: bad\x1b[2J\u202egpj\u2028x\u009b\xff\ré` + "\n"; !strings.Contains(text, want) {
		t.Errorf("no line %q in\n%s", want, text[:600])
	}
	for _, want := range []string{"github.com/o/r/releases/download/v1.2.3/tool.tar.gz", "\n| line 0\n", "\n| line 39999\n", "left out"} {
		if !strings.Contains(text, want) {
			t.Errorf("the log has no %q", want)
		}
	}
	if strings.Contains(text, fetchMark) || strings.Contains(text, "?sig") {
		t.Error("the log holds the query of the address")
	}
	if len(st.Log) != 40 || !strings.HasPrefix(st.Log[0], "| line 399") {
		t.Errorf("%d log lines, first %q", len(st.Log), st.Log[0])
	}
	if s, err := g.Store.State(); err != nil || s.Failed["tofu"][ArchAMD64].Code != CodeContainer {
		t.Errorf("state.json %+v, %v", s, err)
	}
	if fi, err := os.Stat(filepath.Join(g.dir, "logs/amd64/tofu/1.2.3.log")); err != nil || fi.Mode().Perm() != 0o600 {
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
			io.WriteString(containerLog{l}, c.unit)
		}
		text := l.text()
		for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
			if !strings.HasPrefix(line, "| ") && !strings.HasSuffix(line, " bytes left out]") {
				t.Errorf("%s: the line %.40q could be CuliBox's own", c.name, line)
			}
		}
		if len(text) > 1000 || !utf8.ValidString(text) || (c.n == 10) != (text == "| "+strings.Repeat("x", 10)) {
			t.Errorf("%s: %d bytes, valid %v", c.name, len(text), utf8.ValidString(text))
		}
	}
	l := &jobLog{max: 1000}
	io.WriteString(containerLog{l}, "half\xc3")
	l.line("two\nlines")
	// The container's lines can never look like CuliBox's own.
	io.WriteString(containerLog{l}, "Done\n\n\xc3")
	l.line("end")
	if got, want := l.text(), "| half\\xc3\ntwo; lines\n| Done\n| \n| \\xc3\nend\n"; got != want {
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

// needOf is the ruled formula: the floor, and twice what the tool can take.
func needOf(lim Limits, size int64) int64 { return lim.FreeBytes + 2*min(lim.UnpackedBytes, 8*size) }

func TestJobDiskNeed(t *testing.T) {
	g := newJobRig(t)
	const gib = int64(1) << 30
	for _, c := range []struct {
		format     string
		size, want int64
	}{
		{"tar.gz", 0, 2 * gib}, {"tar.gz", 10 << 20, 2*gib + 160<<20}, {"zip", 256 << 20, 6 * gib},
		{"tar.xz", 1 << 62, 6 * gib}, {"bare", 100 << 20, 2*gib + 200<<20}, {"bare", 1 << 62, 4 * gib},
	} {
		if got := g.diskNeed(Job{Format: c.format}, c.size); got != c.want {
			t.Errorf("%s of %d bytes needs %d, want %d", c.format, c.size, got, c.want)
		}
	}
}

func TestJobDiskCheckedTwice(t *testing.T) {
	lim := DefaultLimits()
	const size = int64(len(jobBody))
	real := needOf(lim, size)
	for _, c := range []struct {
		name            string
		declared        int64 // Job.Size
		length          int64 // what the server says
		before, after   int64 // free disk
		fetched, copied bool
		limit           int64
	}{
		// Before the download, the file itself comes on top.
		{"declared size", 1 << 20, 0, needOf(lim, 1<<20) + 1<<20 - 1, 0, false, false, needOf(lim, 1<<20) + 1<<20},
		{"content length", 0, 1 << 20, needOf(lim, 1<<20) + 1<<20 - 1, 0, true, false, needOf(lim, 1<<20) + 1<<20},
		{"no size, floor", 0, 0, lim.FreeBytes - 1, 0, false, false, lim.FreeBytes},
		{"no size, second look", 0, 0, lim.FreeBytes, lim.FreeBytes, true, true, real},
		{"filled meanwhile", size, size, real + size, real - 1, true, true, real},
	} {
		g := newJobRig(t)
		free := uint64(c.before)
		g.Store.free = func(dir string) (uint64, error) {
			if dir != g.dir {
				t.Errorf("asked about %s", dir)
			}
			return free, nil
		}
		fetched, copied := false, false
		g.Fetch = func(ctx context.Context, _, _ string, _ int64, dst *os.Root, name string, progress func(done, total int64)) (FetchResult, error) {
			fetched = true
			progress(1, c.length)
			if ctx.Err() != nil {
				return FetchResult{}, &Refusal{Code: CodeDownload, Detail: "stopped"}
			}
			copied, free = true, uint64(c.after)
			return saveDownload(dst, name)
		}
		j := toolJob("tofu")
		j.Size = c.declared
		st := g.wantFailed(g.submit(j), CodeDisk)
		if fetched != c.fetched || copied != c.copied || st.Refusal.Limit != c.limit || g.docker.seen("run") != 0 {
			t.Errorf("%s: fetched %v copied %v limit %d (want %d), calls %q", c.name, fetched, copied, st.Refusal.Limit, c.limit, g.docker.calls)
		}
		g.wantNothing()
	}

	// Exactly enough is enough.
	g := newJobRig(t)
	g.Store.free = func(string) (uint64, error) { return uint64(real), nil }
	g.wantDone(g.submit(toolJob("tofu")))

	// The disk fills in the middle of a step: the same code, and a number that is
	// enough whatever the tool holds.
	most := lim.FreeBytes + 2*lim.UnpackedBytes
	g = newJobRig(t)
	g.Fetch = func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (FetchResult, error) {
		return FetchResult{}, fetchSaveRefusal(syscall.ENOSPC)
	}
	if st := g.wantFailed(g.submit(toolJob("tofu")), CodeDisk); st.Refusal.Limit != most {
		t.Errorf("limit %d, want %d", st.Refusal.Limit, most)
	}

	// The disk has room and the store has not.
	g = newJobRig(t)
	place(t, g.Store, g.dir, "amd64", "other", "1")
	g.Store.Limits.StoreBytes = 1
	st := g.wantFailed(g.submit(toolJob("tofu")), CodeStoreFull)
	if st.Refusal.Limit != 1 || g.docker.seen("run") != 0 {
		t.Errorf("limit %d, calls %q", st.Refusal.Limit, g.docker.calls)
	}
}

// Nothing bounds the work volume, so the disk is watched while the container and
// the import run.
func TestJobDiskWatched(t *testing.T) {
	for _, c := range []struct {
		format string
		limit  int64
	}{{"tar.gz", 6 << 30}, {"bare", 2<<30 + 2*int64(len(jobBody))}} {
		synctest.Test(t, func(t *testing.T) {
			g := newJobRig(t)
			var mu sync.Mutex
			free := uint64(10 << 30)
			g.Store.free = func(string) (uint64, error) { mu.Lock(); defer mu.Unlock(); return free, nil }
			g.docker.run = func(r containerRun) error {
				r.stdout.Write(g.docker.out[:700])
				time.Sleep(time.Minute)
				mu.Lock()
				free = 2<<30 - 1
				mu.Unlock()
				<-r.ctx.Done()
				return errKilled
			}
			j := toolJob("tofu")
			j.Format = c.format
			start := time.Now()
			st := g.wantFailed(g.submit(j), CodeDisk)
			if took := time.Since(start); took < time.Minute || took > time.Minute+5*time.Second {
				t.Errorf("%s: ended after %v", c.format, took)
			}
			if st.Refusal.Limit != c.limit {
				t.Errorf("%s: limit %d, want %d", c.format, st.Refusal.Limit, c.limit)
			}
			g.wantNothing()
		})
	}
}

// A server can leave its size out, and other work fills the disk too.
func TestJobDiskWatchedDuringTheDownload(t *testing.T) {
	for _, c := range []struct {
		format string
		length int64
		limit  int64
	}{{"tar.gz", 0, 6 << 30}, {"bare", 0, 4 << 30}, {"bare", 1 << 20, 2<<30 + 2<<20}} {
		synctest.Test(t, func(t *testing.T) {
			g := newJobRig(t)
			var mu sync.Mutex
			free := uint64(10 << 30)
			g.Store.free = func(string) (uint64, error) { mu.Lock(); defer mu.Unlock(); return free, nil }
			g.Fetch = func(ctx context.Context, _, _ string, _ int64, _ *os.Root, _ string, progress func(done, total int64)) (FetchResult, error) {
				progress(1, c.length)
				time.Sleep(time.Minute)
				mu.Lock()
				free = 2<<30 - 1
				mu.Unlock()
				<-ctx.Done()
				return FetchResult{}, &Refusal{Code: CodeDownload, Detail: "stopped"}
			}
			j := toolJob("tofu")
			j.Format = c.format
			start := time.Now()
			st := g.wantFailed(g.submit(j), CodeDisk)
			if took := time.Since(start); took < time.Minute || took > time.Minute+5*time.Second {
				t.Errorf("%s: ended after %v", c.format, took)
			}
			if st.Refusal.Limit != c.limit {
				t.Errorf("%s: limit %d, want %d", c.format, st.Refusal.Limit, c.limit)
			}
			g.wantNothing()
		})
	}
}

// Docker's data can be on another disk than the store's. It is looked at too,
// with the same floor and code, when its folder is known and can be read.
func TestJobDockersDiskBeforeTheStart(t *testing.T) {
	lim := DefaultLimits()
	need := needOf(lim, 1<<20) + 1<<20
	for name, c := range map[string]struct {
		folder  string
		free    int64
		err     error
		refused bool
	}{
		"too little":       {folder: "/docker-data", free: need - 1, refused: true},
		"just enough":      {folder: "/docker-data", free: need},
		"cannot be read":   {folder: "/docker-data", err: errors.New("statfs")},
		"folder not known": {},
	} {
		t.Run(name, func(t *testing.T) {
			g := newJobRig(t)
			asked := 0
			g.DockerData = func(context.Context) string { asked++; return c.folder }
			g.Store.free = func(dir string) (uint64, error) {
				switch dir {
				case g.dir:
					return 100 << 30, nil
				case "/docker-data":
					return uint64(c.free), c.err
				}
				t.Errorf("asked about %q", dir)
				return 0, errors.New("another folder")
			}
			j := toolJob("tofu")
			j.Size = 1 << 20
			if !c.refused {
				g.wantDone(g.submit(j))
			} else if st := g.wantFailed(g.submit(j), CodeDisk); st.Refusal.Limit != need || g.docker.seen("run") != 0 {
				t.Errorf("limit %d, want %d, calls %q", st.Refusal.Limit, need, g.docker.calls)
			}
			if asked != 1 {
				t.Errorf("the folder was asked for %d times", asked)
			}
		})
	}
}

// Only Docker's disk fills while the container runs.
func TestJobDockersDiskWatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		g.DockerData = func(context.Context) string { return "/docker-data" }
		var mu sync.Mutex
		free := uint64(10 << 30)
		g.Store.free = func(dir string) (uint64, error) {
			mu.Lock()
			defer mu.Unlock()
			if dir == g.dir {
				return 100 << 30, nil
			}
			return free, nil
		}
		g.docker.run = func(r containerRun) error {
			r.stdout.Write(g.docker.out[:700])
			time.Sleep(time.Minute)
			mu.Lock()
			free = 2<<30 - 1
			mu.Unlock()
			<-r.ctx.Done()
			return errKilled
		}
		start := time.Now()
		g.wantFailed(g.submit(toolJob("tofu")), CodeDisk)
		if took := time.Since(start); took < time.Minute || took > time.Minute+5*time.Second {
			t.Errorf("ended after %v", took)
		}
		g.wantNothing()
	})
}

// A box reads its version's folder, so nothing there says more of the address
// than the host: an address can hold a secret in its path.
func TestJobAddressPathIsNotInTheVersionFolder(t *testing.T) {
	g := newJobRig(t)
	g.wantDone(g.submit(toolJob("tofu")))
	b, err := os.ReadFile(filepath.Join(g.dir, storeDir, "amd64", "tofu", "1.2.3", recordFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, not := range []string{"releases/download", "source_path"} {
		if bytes.Contains(b, []byte(not)) {
			t.Errorf("%s holds %q: %s", recordFile, not, b)
		}
	}
}

// A pick can wait behind a long install. Its check is needed again if it fails.
func TestRunnerKeepsTheCheckOfAPick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		check := g.wantDone(g.submit(checkJob()))
		_, letGo := g.blockingFetch()
		other := g.submit(toolJob("other"))
		p := pick(check.ID, Program{Name: "tool", Path: "bin/tool"})
		id, err := g.SubmitPick(p)
		if err != nil {
			t.Fatal(err)
		}
		for range maxEndedJobs + 3 {
			if err := g.Cancel(g.submit(toolJob("a"))); err != nil {
				t.Fatal(err)
			}
		}
		if g.State(check.ID).Status != JobDone {
			t.Error("the check is forgotten")
		}
		if err := g.Cancel(id); err != nil {
			t.Fatal(err)
		}
		if id, err = g.SubmitPick(p); err != nil {
			t.Fatal(err)
		}
		close(letGo)
		g.wantDone(other)
		g.wantDone(id)
		g.Fetch = func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (FetchResult, error) {
			return FetchResult{}, &Refusal{Code: CodeChecksum}
		}
		for range maxEndedJobs {
			g.wantFailed(g.submit(toolJob("a")), CodeChecksum)
		}
		if g.State(check.ID).Status != JobUnknown {
			t.Error("a check that nothing holds is still known")
		}
	})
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
	if g.rows[1] != (AuditEvent{Action: AuditChecked, Job: id, Arch: ArchAMD64, Actor: "me", Check: true}) {
		t.Errorf("row %+v", g.rows[1])
	}
	if err := g.Store.RemoveTmp(id); err != nil {
		t.Fatal(err)
	}

	g.docker.out = jobTar(t, map[string]string{"lib/deep/y": programAMD64})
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

// Of two files with one name only one can be added: the one that starts.
func TestJobCheckTakesTheFileThatStarts(t *testing.T) {
	for _, c := range []struct {
		top, bin, want string
		facts          int
	}{
		{programMachO, programAMD64, "bin/tool", 0},
		{programAMD64, programMachO, "tool", 0},
		{programMachO, "#!/usr/bin/env python3\n", "bin/tool", 1},
		{"#!/usr/bin/env python3\n", programMachO, "tool", 1},
	} {
		g := newJobRig(t)
		g.docker.out = jobTar(t, map[string]string{"tool": c.top, "bin/tool": c.bin})
		res := g.wantDone(g.submit(checkJob())).Result
		if !slices.Equal(res.Programs, []Program{{"tool", c.want}}) || len(res.Facts) != c.facts {
			t.Errorf("programs %+v, facts %+v; want %s", res.Programs, res.Facts, c.want)
		}
		if c.facts == 1 && res.Facts[0].Path != c.want {
			t.Errorf("the fact is about %s", res.Facts[0].Path)
		}
	}
}

// Many publishers pack a tool in one folder, which often names the version. It is
// looked into only when the top holds nothing else.
func TestJobCheckLooksIntoALoneFolder(t *testing.T) {
	long := strings.Repeat("d", maxToolNamePart)
	prog := func(name string) importEntry {
		e := fileEntry("files/"+name, programAMD64)
		e.mode = 0o755
		return e
	}
	for name, c := range map[string]struct {
		entries []importEntry
		want    []Program
		code    string
	}{
		"helm": {entries: []importEntry{fileEntry("files/linux-amd64/README.md", "r"), prog("linux-amd64/helm")},
			want: []Program{{"helm", "linux-amd64/helm"}}},
		"gh": {entries: []importEntry{fileEntry("files/gh_2_linux_amd64/LICENSE", "l"), prog("gh_2_linux_amd64/bin/gh"), prog("gh_2_linux_amd64/share/x")},
			want: []Program{{"gh", "gh_2_linux_amd64/bin/gh"}}},
		"both places":             {entries: []importEntry{prog("d/bin/b"), prog("d/a")}, want: []Program{{"a", "d/a"}, {"b", "d/bin/b"}}},
		"no program":              {entries: []importEntry{fileEntry("files/d/README.md", "r")}, code: CodeNoProgram},
		"one level only":          {entries: []importEntry{prog("d/e/tool"), prog("d/e/bin/tool")}, code: CodeNoProgram},
		"an empty folder":         {entries: []importEntry{dirEntry("files/d/")}, code: CodeNoProgram},
		"a file beside it":        {entries: []importEntry{fileEntry("files/README.md", "r"), prog("d/tool")}, code: CodeNoProgram},
		"two folders":             {entries: []importEntry{prog("d/tool"), prog("e/tool")}, code: CodeNoProgram},
		"an empty one beside it":  {entries: []importEntry{prog("d/tool"), dirEntry("files/e/")}, code: CodeNoProgram},
		"a link beside it":        {entries: []importEntry{prog("d/tool"), linkEntry("files/l", "d")}, code: CodeNoProgram},
		"the folder is a link":    {entries: []importEntry{linkEntry("files/d", ".")}, code: CodeNoProgram},
		"a link out of the tool":  {entries: []importEntry{linkEntry("files/d", "../..")}, code: CodeLinkOut},
		"255 bytes":               {entries: []importEntry{prog(long + "/tool")}, want: []Program{{"tool", long + "/tool"}}},
		"256 bytes":               {entries: []importEntry{prog(long + "d/tool")}, code: CodeBadName},
		"a control character":     {entries: []importEntry{prog("d\x1b[31m/tool")}, code: CodeBadName},
		"a turn of the direction": {entries: []importEntry{prog("d\u202e/tool")}, code: CodeBadName},
		// As before: what the top or bin/ gives ends the search.
		"only bin":         {entries: []importEntry{prog("bin/tool"), prog("bin/bin/x")}, want: []Program{{"tool", "bin/tool"}}},
		"top and a folder": {entries: []importEntry{prog("tool"), prog("d/x")}, want: []Program{{"tool", "tool"}}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newJobRig(t)
			g.docker.out = importTar(t, append([]importEntry{dirEntry("files/")}, c.entries...)...)
			id := g.submit(checkJob())
			if c.code != "" {
				g.wantFailed(id, c.code)
				g.wantNothing()
				return
			}
			if got := g.wantDone(id).Result.Programs; !slices.Equal(got, c.want) {
				t.Errorf("programs %+v, want %+v", got, c.want)
			}
		})
	}
}

// The files stay where the archive has them, and the version's bin/ leads there.
func TestJobPicksOutOfALoneFolder(t *testing.T) {
	g := newJobRig(t)
	g.docker.out = jobTar(t, map[string]string{"gh_2_linux_amd64/bin/gh": programAMD64})
	res := g.wantDone(g.submit(checkJob()))
	id, err := g.SubmitPick(pick(res.ID, res.Result.Programs...))
	if err != nil {
		t.Fatal(err)
	}
	g.wantDone(id)
	var link string
	err = filepath.WalkDir(filepath.Join(g.dir, storeDir), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "gh" && d.Type()&fs.ModeSymlink != 0 {
			link = p
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if to, err := os.Readlink(link); err != nil || to != "../files/gh_2_linux_amd64/bin/gh" {
		t.Errorf("bin/gh is a link to %q, %v", to, err)
	}
	if b, err := os.ReadFile(link); err != nil || string(b) != programAMD64 {
		t.Errorf("through bin/gh: %d bytes, %v", len(b), err)
	}
}

func TestRunnerWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		_, letGo := g.blockingFetch()
		id := g.submit(toolJob("tofu"))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if st := g.Wait(ctx, id); st.Status != JobWorking {
			t.Errorf("before the end: %+v", st)
		}
		time.AfterFunc(time.Minute, func() { close(letGo) })
		if st := g.Wait(t.Context(), id); st.Status != JobDone || st.Result == nil {
			t.Errorf("after the end: %+v", st)
		}
		if st := g.Wait(t.Context(), "job-0"); st.Status != JobUnknown {
			t.Errorf("no such job: %+v", st)
		}
	})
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

// The digest is that of the list's JSON, whether or not the JSON is built whole.
func TestJobInventoryDigest(t *testing.T) {
	a := InventoryFile{Path: "a", Size: 1, SHA256: importSum("a")}
	odd := InventoryFile{Path: "bin/<a&b>\u00e9", Size: 2, SHA256: importSum("b"), Exec: true}
	for _, inv := range []Inventory{
		{},
		{Files: []InventoryFile{}},
		{Files: []InventoryFile{a}},
		{Files: []InventoryFile{a, odd, a}, Folder: "not part of it"},
	} {
		b, err := json.Marshal(inv)
		if err != nil {
			t.Fatal(err)
		}
		if got := inventoryDigest(inv); got != importSum(string(b)) {
			t.Errorf("digest %q of %s", got, b)
		}
	}
}

func (g *jobRig) wantInternalError(id string) {
	g.t.Helper()
	st := g.wantFailed(id, CodeContainer)
	if all := st.Refusal.Detail + strings.Join(st.Log, ""); strings.Contains(all, "raw value") {
		g.t.Errorf("the panic's value is shown: %s", all)
	}
	g.wantNothing()
}

// A panic in a job is a failed install and not the end of the server.
func TestJobPanic(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	for name, setUp := range map[string]func(g *jobRig, on *bool){
		"import": func(g *jobRig, on *bool) {
			g.stream = func(r io.Reader) io.Reader {
				if *on {
					return readerFunc(func([]byte) (int, error) { panic("raw value") })
				}
				return r
			}
			// It writes on for ever, and does not look at its context.
			g.docker.run = func(c containerRun) error {
				if !*on {
					io.Copy(io.Discard, c.stdin)
					_, err := c.stdout.Write(g.docker.out)
					return err
				}
				for {
					if _, err := c.stdout.Write(make([]byte, 512)); err != nil {
						return err
					}
				}
			}
		},
		"exec": func(g *jobRig, on *bool) {
			real := g.Exec
			g.Exec = func(ctx context.Context, argv, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
				if *on && argv[1] == "run" {
					g.docker.mu.Lock()
					g.docker.there[argv[slices.Index(argv, "--name")+1]] = true
					g.docker.mu.Unlock()
					panic("raw value")
				}
				return real(ctx, argv, env, stdin, stdout, stderr)
			}
		},
		"image": func(g *jobRig, on *bool) {
			g.image.idHook = func() {
				if *on {
					panic("raw value")
				}
			}
		},
		"download": func(g *jobRig, on *bool) {
			real := g.Fetch
			g.Fetch = func(ctx context.Context, u, sha string, limit int64, dst *os.Root, name string, progress func(done, total int64)) (FetchResult, error) {
				if *on {
					panic("raw value")
				}
				return real(ctx, u, sha, limit, dst, name, progress)
			}
		},
	} {
		g := newJobRig(t)
		on := true
		setUp(g, &on)
		g.wantInternalError(g.submit(toolJob("tofu")))
		if got, want := g.actions(), []string{"install_started tofu", "install_failed tofu container"}; !slices.Equal(got, want) {
			t.Errorf("%s: audit %q, want %q", name, got, want)
		}
		if s, err := g.Store.State(); err != nil || s.Failed["tofu"][ArchAMD64].Code != CodeContainer {
			t.Errorf("%s: state.json %+v, %v", name, s, err)
		}
		if _, err := g.Store.Log("amd64", "tofu", "1.2.3"); err != nil {
			t.Errorf("%s: no log: %v", name, err)
		}
		on = false
		g.wantDone(g.submit(toolJob("tofu")))
	}
	if !strings.Contains(out.String(), "internal error") || strings.Contains(out.String(), "raw value") {
		t.Errorf("the server's log:\n%s", out.String())
	}

	// The audit hook is the caller's code. The queue goes on all the same.
	g := newJobRig(t)
	record := g.Audit
	g.Audit = func(AuditEvent) error { panic("raw value") }
	g.wantFailed(g.submit(toolJob("tofu")), CodeContainer)
	g.Audit = record
	g.wantDone(g.submit(toolJob("tofu")))
}

// readerFunc calls itself for each read.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// The answer of a cancel is never a promise the job does not keep.
func TestRunnerCancelAfterTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		g.docker.run = func(c containerRun) error {
			<-c.ctx.Done()
			// Never there: the removal looks for it for some seconds.
			g.docker.mu.Lock()
			defer g.docker.mu.Unlock()
			delete(g.docker.there, containerName(c.job))
			return errKilled
		}
		id := g.submit(toolJob("tofu"))
		time.Sleep(20*time.Minute + time.Second)
		if st := g.State(id); st.Status != JobWorking {
			t.Fatalf("not cleaning up any more: %+v", st)
		}
		if err := g.Cancel(id); !errors.Is(err, ErrJobEnded) {
			t.Errorf("a cancel after the deadline: %v", err)
		}
		g.wantFailed(id, CodeTimeout)

		// A second cancel in the clean-up of the first one is as good as the first.
		id = g.submit(toolJob("tofu"))
		time.Sleep(time.Second)
		for range 2 {
			if err := g.Cancel(id); err != nil {
				t.Error(err)
			}
			time.Sleep(time.Second)
		}
		g.wantFailed(id, CodeCancelled)
	})
}

// A name out of the archive is quoted in every error of a walk, and is there once.
func TestJobWalkErrorHoldsNoRawName(t *testing.T) {
	const bad = "x\u202egpj"
	g := newJobRig(t)
	root, err := g.Store.openRoot()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	mustWrite(t, filepath.Join(g.dir, tmpDir, "a", bad, bad), "x", 0o600)
	tree, err := root.OpenRoot(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	for _, typ := range []bool{true, false} { // at a folder, at a file in it
		err = walk(tree, "", nil, func(parent *os.Root, name string, _ os.FileMode) error {
			if fi, _ := parent.Lstat(name); name == bad && fi.IsDir() == typ {
				return &os.PathError{Op: "chmod", Path: "p/" + name, Err: syscall.EPERM}
			}
			return nil
		})
		if err == nil || !errors.Is(err, syscall.EPERM) || strings.Contains(err.Error(), "\u202e") || strings.Contains(err.Error(), "p/") {
			t.Errorf("err = %q", fmt.Sprint(err))
		}
	}
	// A folder that cannot be read, on its own error.
	if os.Getuid() != 0 {
		if err := os.Chmod(filepath.Join(g.dir, tmpDir, "a", bad), 0); err != nil {
			t.Fatal(err)
		}
		err = walk(tree, "", nil, func(*os.Root, string, os.FileMode) error { return nil })
		if err == nil || strings.Contains(err.Error(), "\u202e") {
			t.Errorf("err = %q", fmt.Sprint(err))
		}
	}
}

func TestJobStoppedDockerFailsBeforeTheDownload(t *testing.T) {
	g := newJobRig(t)
	g.image.idErr = errors.New("cannot connect to docker")
	g.Fetch = func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (FetchResult, error) {
		t.Error("the download started")
		return FetchResult{}, errors.New("no")
	}
	g.wantFailed(g.submit(toolJob("tofu")), CodeContainer)
	g.wantNothing()
}

// When docker or the box image is what stops a job, the job says so in the words it
// is given, and they stay for the page that asks later.
func TestJobSaysWhyDockerCannotBeUsed(t *testing.T) {
	const why = "Docker is not running. Start it."
	g := newJobRig(t)
	asked, say := 0, why
	g.Blocked = func(ctx context.Context) string {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("asked without an end")
		}
		asked++
		return say
	}
	want := func(id, code, text string, times int) {
		t.Helper()
		st := g.wantFailed(id, code)
		if st.Refusal.Text != text || asked != times {
			t.Errorf("text %q, asked %d times; want %q, %d", st.Refusal.Text, asked, text, times)
		}
		if s, err := g.Store.State(); err != nil || s.Failed["tofu"][ArchAMD64].Code != code || s.Failed["tofu"][ArchAMD64].Text != text {
			t.Errorf("state.json %+v, %v", s, err)
		}
		asked = 0
	}
	g.image.idErr = errors.New("cannot connect to docker")
	want(g.submit(toolJob("tofu")), CodeBoxUnavailable, why, 1)
	if got := g.actions(); !slices.Equal(got, []string{"install_started tofu", "install_failed tofu box_unavailable"}) {
		t.Errorf("audit %q", got)
	}
	// It stops between the first look and the container.
	g.image.idErr = nil
	g.docker.run = func(containerRun) error { return exitError(125) }
	want(g.submit(toolJob("tofu")), CodeBoxUnavailable, why, 1)
	// Nothing is known to be wrong with docker.
	say = ""
	want(g.submit(toolJob("tofu")), CodeContainer, "", 1)
	// The download's own fault: nobody asks.
	say = why
	g.docker.run = nil
	g.docker.out = jobTar(t, map[string]string{"readme": "x"})
	want(g.submit(toolJob("tofu")), CodeNoProgram, "", 0)
	g.wantNothing()
}

// A pick runs no container, so docker is not why it failed.
func TestPickThatFailsDoesNotBlameDocker(t *testing.T) {
	g := newJobRig(t)
	id := g.wantDone(g.submit(checkJob())).ID
	g.Blocked = func(context.Context) string { t.Error("asked"); return "Docker is not running." }
	pick, err := g.SubmitPick(Pick{Check: id, Entry: "mine", Vid: "1", Programs: []Program{{Name: "tool", Path: "bin/tool"}}, Finish: func() error { return errors.New("the list is damaged") }})
	if err != nil {
		t.Fatal(err)
	}
	g.wantFailed(pick, CodeContainer)
}

func TestJobStuckContainerIsTriedAgain(t *testing.T) {
	g := newJobRig(t)
	g.docker.rmErr = errors.New("exit status 1")
	g.docker.run = func(c containerRun) error { io.Copy(io.Discard, c.stdin); return errKilled }
	id := g.submit(toolJob("a"))
	g.wantFailed(id, CodeContainer)
	g.docker.run = nil
	b := g.wantDone(g.submit(toolJob("b"))) // still stuck, and no reason to fail
	if g.docker.left() != 1 || !slices.Equal(names(t, filepath.Join(g.dir, tmpDir)), []string{id}) {
		t.Errorf("%d containers, tmp/ %q, after %s", g.docker.left(), names(t, filepath.Join(g.dir, tmpDir)), b.ID)
	}
	g.docker.rmErr = nil
	g.wantDone(g.submit(toolJob("c")))
	if left := names(t, filepath.Join(g.dir, tmpDir)); g.docker.left() != 0 || len(left) != 0 {
		t.Errorf("%d containers, tmp/ %q", g.docker.left(), left)
	}
	n := g.docker.seen("rm")
	g.wantDone(g.submit(toolJob("d")))
	if g.docker.seen("rm") != n {
		t.Error("one that is gone is tried again")
	}

	// The same for one that a boot could not remove.
	g = newJobRig(t)
	stage(t, g.Store, g.dir, "job-00ff")
	g.docker.there[containerName("job-00ff")] = true
	g.docker.rmErr = errors.New("exit status 1")
	if err := g.Boot(context.Background()); err == nil {
		t.Fatal("no error")
	}
	g.docker.rmErr = nil
	g.wantDone(g.submit(toolJob("tofu")))
	if left := names(t, filepath.Join(g.dir, tmpDir)); g.docker.left() != 0 || len(left) != 0 {
		t.Errorf("%d containers, tmp/ %q", g.docker.left(), left)
	}
}

// A look at the store's disk must not hold up State and Cancel.
func TestRunnerSubmitDoesNotHoldTheLock(t *testing.T) {
	g := newJobRig(t)
	g.Store.mu.Lock()
	done := make(chan string, 1)
	go func() { id, _ := g.Submit(toolJob("tofu")); done <- id }()
	time.Sleep(50 * time.Millisecond)
	_, ok := within(5*time.Second, func() { g.State("x") })
	g.Store.mu.Unlock()
	if !ok {
		t.Error("State waited for the disk")
	}
	g.wantDone(<-done)
}

func TestRunnerCheckAuditWords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		_, letGo := g.blockingFetch()
		a, b := g.submit(checkJob()), g.submit(checkJob())
		synctest.Wait()
		g.Cancel(b)
		close(letGo)
		g.wantDone(a)
		g.docker.out = jobTar(t, map[string]string{"tool": programMachO})
		g.wantFailed(g.submit(checkJob()), CodeOtherSystem)
		want := []string{"check_started", "check_cancelled  cancelled", "checked", "check_started", "check_failed  other_system"}
		if got := g.actions(); !slices.Equal(got, want) {
			t.Errorf("audit %q, want %q", got, want)
		}
	})
}

func TestRunnerJobOf(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		_, letGo := g.blockingFetch()
		if st := g.JobOf("a", ArchAMD64); st.Status != JobUnknown {
			t.Errorf("%+v", st)
		}
		a, b := g.submit(toolJob("a")), g.submit(toolJob("b"))
		g.submit(checkJob())
		if st := g.JobOf("a", ArchAMD64); st.ID != a || st.Status != JobWorking {
			t.Errorf("%+v", st)
		}
		if st := g.JobOf("b", ArchAMD64); st.ID != b || st.Status != JobWaiting {
			t.Errorf("%+v", st)
		}
		if st := g.JobOf("a", ArchARM64); st.Status != JobUnknown {
			t.Errorf("another processor: %+v", st)
		}
		if st := g.JobOf("", ArchAMD64); st.Status != JobUnknown {
			t.Errorf("a check has no entry: %+v", st)
		}
		// The one that is not over comes before the ended ones, then the newest.
		if err := g.Cancel(b); err != nil {
			t.Fatal(err)
		}
		b2 := g.submit(toolJob("b"))
		if st := g.JobOf("b", ArchAMD64); st.ID != b2 {
			t.Errorf("%+v, want %s", st, b2)
		}
		close(letGo)
		g.wantDone(b2)
		if st := g.JobOf("b", ArchAMD64); st.ID != b2 || st.Status != JobDone {
			t.Errorf("%+v, want %s", st, b2)
		}
	})
}

func pick(check string, programs ...Program) Pick {
	return Pick{Check: check, Entry: "tofu", Vid: "1", Version: "v1", Programs: programs, Actor: "you"}
}

func TestRunnerPlacesAStagedCheck(t *testing.T) {
	g := newJobRig(t)
	g.docker.out = jobTar(t, map[string]string{"a": programAMD64, "bin/b": "#!/usr/bin/env python3\n", "mac": programMachO})
	check := g.wantDone(g.submit(checkJob()))
	tmp := func() []string { return names(t, filepath.Join(g.dir, tmpDir)) }

	// A pick that cannot be placed leaves the check as it was.
	for code, p := range map[string]Program{
		CodeOtherSystem: {Name: "mac", Path: "mac"}, CodeNoProgram: {Name: "x", Path: "x"},
	} {
		id, err := g.SubmitPick(pick(check.ID, Program{Name: "a", Path: "a"}, p))
		if err != nil {
			t.Fatal(err)
		}
		g.wantFailed(id, code)
		if !slices.Equal(tmp(), []string{check.ID}) || len(names(t, filepath.Join(g.dir, storeDir))) != 0 {
			t.Errorf("%s: tmp/ %q", code, tmp())
		}
	}
	// The entry is not in the Library yet, so nothing may be kept under its name.
	if s, err := g.Store.State(); err != nil || len(s.Failed) != 0 || len(names(t, filepath.Join(g.dir, logsDir))) != 0 {
		t.Errorf("state.json %+v, %v; logs/ %q", s, err, names(t, filepath.Join(g.dir, logsDir)))
	}

	id, err := g.SubmitPick(pick(check.ID, Program{Name: "bee", Path: "bin/b"}))
	if err != nil {
		t.Fatal(err)
	}
	st := g.wantDone(id)
	if want := []ProgramFact{{Program: "bee", Path: "bin/b", Interp: "python3"}}; !slices.Equal(st.Result.Facts, want) || st.Result.Tree != "" {
		t.Errorf("result %+v", st.Result)
	}
	rec, ok := g.Store.Ready("amd64", "tofu", "1")
	if !ok || rec.Inventory == "" || rec.Version != "v1" || rec.Actor != "you" || rec.SHA256 != check.Result.SHA256 || rec.SourceHost != "github.com" ||
		rec.ImageID != testImageID || rec.Files != 3 || !slices.Equal(rec.Programs, []Program{{"bee", "bin/b"}}) {
		t.Errorf("record %+v, %v", rec, ok)
	}
	if got := names(t, filepath.Join(g.dir, "store/amd64/tofu/1/bin")); !slices.Equal(got, []string{"bee"}) {
		t.Errorf("bin/ holds %q, want the picked program only", got)
	}
	if len(tmp()) != 0 || current(t, g.Store, "amd64", "tofu") != "1" {
		t.Errorf("tmp/ %q", tmp())
	}
	if g.docker.seen("run") != 1 {
		t.Errorf("calls %q, want no second container", g.docker.calls)
	}
	// What the download and the container said is in the entry's log.
	if text, err := g.Store.Log("amd64", "tofu", "1"); err != nil || !strings.Contains(text, "Downloading github.com") || strings.Contains(text, fetchMark) {
		t.Errorf("log %q, %v", text, err)
	}
	if e := g.rows[len(g.rows)-1]; e != (AuditEvent{Action: AuditInstalled, Job: id, Entry: "tofu", Vid: "1", Arch: ArchAMD64, Actor: "you"}) {
		t.Errorf("row %+v", e)
	}

	again := pick(check.ID, Program{Name: "a", Path: "a"})
	again.Vid = "2"
	if _, err := g.SubmitPick(again); !errors.Is(err, ErrNotFound) {
		t.Errorf("a check that was placed: %v", err)
	}
	if _, err := g.SubmitPick(pick(id, Program{Name: "a", Path: "a"})); !errors.Is(err, ErrNoJob) {
		t.Errorf("not a check: %v", err)
	}
	if _, err := g.SubmitPick(pick("check-0", Program{Name: "a", Path: "a"})); !errors.Is(err, ErrNoJob) {
		t.Errorf("an unknown check: %v", err)
	}
}

// What a pick is for comes between the placing and its row. When that fails the
// version goes again, alone, and the check is used up.
func TestRunnerPickFinish(t *testing.T) {
	g := newJobRig(t)
	place(t, g.Store, g.dir, "amd64", "tofu", "0")
	do := func(finish func() error) (check string, st JobState) {
		t.Helper()
		g.rows = nil
		check = g.submit(checkJob())
		g.wantDone(check)
		p := pick(check, Program{Name: "tool", Path: "bin/tool"})
		p.Finish = finish
		id, err := g.SubmitPick(p)
		if err != nil {
			t.Fatal(err)
		}
		return check, g.wait(id)
	}
	for name, finish := range map[string]func() error{
		"an error": func() error { return errors.New("no entry") },
		"a panic":  func() error { panic("raw value") },
	} {
		log.SetOutput(io.Discard)
		check, st := do(finish)
		log.SetOutput(os.Stderr)
		if st.Status != JobFailed || st.Refusal.Code != CodeContainer {
			t.Errorf("%s: %+v", name, st)
		}
		if got := g.actions(); got[len(got)-1] != "install_failed tofu container" || slices.Contains(got, "installed tofu") {
			t.Errorf("%s: rows %q", name, got)
		}
		if got := names(t, filepath.Join(g.dir, "store/amd64/tofu")); !slices.Equal(got, []string{"0"}) {
			t.Errorf("%s: store/ holds %q", name, got)
		}
		if got := names(t, filepath.Join(g.dir, tmpDir)); len(got) != 0 {
			t.Errorf("%s: tmp/ holds %q", name, got)
		}
		if _, err := g.SubmitPick(pick(check, Program{Name: "tool", Path: "bin/tool"})); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: the check again: %v", name, err)
		}
	}
	_, st := do(func() error {
		if _, ok := g.Store.Ready("amd64", "tofu", "1"); !ok {
			t.Error("called before the version is there")
		}
		if got := g.actions(); got[len(got)-1] != "install_started tofu" {
			t.Errorf("rows %q", got)
		}
		return nil
	})
	if st.Status != JobDone || g.actions()[len(g.actions())-1] != "installed tofu" {
		t.Errorf("%+v, rows %q", st, g.actions())
	}
}

// A page can show a check as ready for a long time. It is forgotten only once it
// was added or discarded.
func TestRunnerKeepsACheckThatWaits(t *testing.T) {
	g := newJobRig(t)
	check := g.submit(checkJob())
	g.wantDone(check)
	other := g.submit(checkJob())
	g.wantDone(other)
	fetch := g.Fetch
	failing := func(context.Context, string, string, int64, *os.Root, string, func(done, total int64)) (FetchResult, error) {
		return FetchResult{}, &Refusal{Code: CodeChecksum}
	}
	many := func() {
		t.Helper()
		g.Fetch = failing
		for range maxEndedJobs + 3 {
			g.wantFailed(g.submit(toolJob("a")), CodeChecksum)
		}
		g.Fetch = fetch
	}
	many()
	id, err := g.SubmitPick(pick(check, Program{Name: "tool", Path: "bin/tool"}))
	if err != nil {
		t.Fatal(err)
	}
	g.wantDone(id)
	if err := g.Discard(other); err != nil {
		t.Fatal(err)
	}
	if got := names(t, filepath.Join(g.dir, tmpDir)); len(got) != 0 {
		t.Errorf("tmp/ holds %q", got)
	}
	p := pick(other, Program{Name: "tool", Path: "bin/tool"})
	p.Vid = "2"
	if _, err := g.SubmitPick(p); !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrNoJob) {
		t.Errorf("a discarded check: %v", err)
	}
	many()
	g.Runner.mu.Lock()
	defer g.Runner.mu.Unlock()
	if len(g.Runner.jobs) > maxEndedJobs+1 {
		t.Errorf("%d jobs are remembered", len(g.Runner.jobs))
	}
	if g.Runner.jobs[check] != nil || g.Runner.jobs[other] != nil {
		t.Error("a check that is over is still known")
	}
}

func TestRunnerDiscard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		started, _ := g.blockingFetch()
		id := g.submit(checkJob())
		<-started
		if err := g.Discard(id); err != nil { // one that works is stopped first
			t.Fatal(err)
		}
		if st := g.State(id); st.Status != JobFailed || st.Refusal.Code != CodeCancelled {
			t.Errorf("%+v", st)
		}
		if err := g.Discard("check-0"); !errors.Is(err, ErrNoJob) {
			t.Errorf("no such check: %v", err)
		}
	})
	// One that a pick places is not taken from under it.
	g := newJobRig(t)
	check := g.submit(checkJob())
	g.wantDone(check)
	p := pick(check, Program{Name: "tool", Path: "bin/tool"})
	p.Finish = func() error {
		if err := g.Discard(check); !errors.Is(err, ErrInstalling) {
			t.Errorf("discarded while it is placed: %v", err)
		}
		return nil
	}
	id, err := g.SubmitPick(p)
	if err != nil {
		t.Fatal(err)
	}
	g.wantDone(id)
}

func TestRunnerPickWaitsAndCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newJobRig(t)
		check := g.wantDone(g.submit(checkJob()))
		_, letGo := g.blockingFetch()
		other := g.submit(toolJob("other"))
		p := pick(check.ID, Program{Name: "tool", Path: "bin/tool"})
		if _, err := g.SubmitPick(pick(check.ID)); err == nil {
			t.Error("a pick of nothing")
		}
		id, err := g.SubmitPick(p)
		if err != nil {
			t.Fatal(err)
		}
		if st := g.JobOf("tofu", ArchAMD64); st.ID != id || st.Status != JobWaiting {
			t.Errorf("%+v", st)
		}
		if _, err := g.SubmitPick(p); !errors.Is(err, ErrInstalling) {
			t.Errorf("twice: %v", err)
		}
		q := p
		q.Entry = "elsewhere"
		if _, err := g.SubmitPick(q); !errors.Is(err, ErrNotFound) {
			t.Errorf("one check for two entries: %v", err)
		}
		// Cancelled while it waits: the check can be picked again.
		if err := g.Cancel(id); err != nil {
			t.Fatal(err)
		}
		if id, err = g.SubmitPick(p); err != nil {
			t.Fatal(err)
		}
		close(letGo)
		g.wantDone(other)
		g.wantDone(id)
		if _, err := g.SubmitPick(p); !errors.Is(err, ErrExists) {
			t.Errorf("a version that is there: %v", err)
		}
	})
	// Cancelled while it is placed.
	g := newJobRig(t)
	check := g.wantDone(g.submit(checkJob()))
	id := make(chan string, 1)
	var once sync.Once
	g.Store.visit = func(rel string) {
		if rel == "files/bin/tool" {
			once.Do(func() { g.Cancel(<-id) })
		}
	}
	p := pick(check.ID, Program{Name: "tool", Path: "bin/tool"})
	job, err := g.SubmitPick(p)
	if err != nil {
		t.Fatal(err)
	}
	id <- job
	g.wantFailed(job, CodeCancelled)
	if job, err = g.SubmitPick(p); err != nil {
		t.Fatal(err)
	}
	g.wantDone(job)
}

func TestStoreLog(t *testing.T) {
	s, dir := openStore(t)
	if _, err := s.Log("amd64", "tofu", "1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no log: %v", err)
	}
	if err := s.saveLog("amd64", "tofu", "1", "one\n"); err != nil {
		t.Fatal(err)
	}
	if err := s.saveLog("arm64", "tofu", "1", "arm\n"); err != nil {
		t.Fatal(err)
	}
	if text, err := s.Log("amd64", "tofu", "1"); err != nil || text != "one\n" {
		t.Errorf("%q, %v", text, err)
	}
	for _, bad := range [][3]string{{"../x", "tofu", "1"}, {"amd64", "..", "1"}, {"amd64", "tofu", "a/b"}} {
		if _, err := s.Log(bad[0], bad[1], bad[2]); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v", bad, err)
		}
		if err := s.saveLog(bad[0], bad[1], bad[2], "x"); err == nil {
			t.Errorf("%q was saved", bad)
		}
	}
	// Larger than a log can be: its end, from a whole line on.
	s.Limits.LogBytes = 10
	mustWrite(t, filepath.Join(dir, "logs/amd64/tofu/2.log"), "aaaa\nbbbb\ncccc\n", 0o600)
	if text, err := s.Log("amd64", "tofu", "2"); err != nil || text != "cccc\n" {
		t.Errorf("%q, %v", text, err)
	}
	// Never through a link.
	mustWrite(t, filepath.Join(dir, "outside"), "x", 0o600)
	if err := os.Symlink("../../../outside", filepath.Join(dir, "logs/amd64/tofu/3.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("tofu", filepath.Join(dir, "logs/amd64/link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]string{{"tofu", "3"}, {"link", "1"}} {
		if text, err := s.Log("amd64", p[0], p[1]); err == nil {
			t.Errorf("%q through a link: %q", p, text)
		}
	}
}

// The wrapper starts the program where a box sees this entry and version.
func TestRunnerWrapsGcloud(t *testing.T) {
	g := newJobRig(t)
	j := toolJob("gcloud")
	j.Wrapper = string(WrapperGcloud)
	g.wantDone(g.submit(j))
	b, err := os.ReadFile(filepath.Join(g.dir, "store/amd64/gcloud/1.2.3/bin/tool"))
	if err != nil || !strings.HasSuffix(string(b), "exec '/opt/culibox-tools/gcloud/1.2.3/files/bin/tool' \"$@\"\n") {
		t.Errorf("bin/tool = %q, %v", b, err)
	}
}
