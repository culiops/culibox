package toolstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// The two things a job makes in its folder. The folder has the job's id as
	// its name, and so has the container: BootCleanup finds one by the other.
	jobDownload = "download"
	jobTree     = "tree"

	installerRelease = "release" // Record.Installer: a file the publisher released

	// maxEndedJobs is how many ended jobs State still knows.
	maxEndedJobs = 32
	// maxFoundPrograms bounds what a check lists: a download decides how many
	// programs there are.
	maxFoundPrograms = 256
)

var (
	// ErrNoJob: no job has that id, or it ended long ago and is forgotten.
	ErrNoJob = errors.New("toolstore: no such job")
	// ErrJobEnded: the job has its result, so it cannot be cancelled any more.
	ErrJobEnded = errors.New("toolstore: that job has ended")
	// ErrQueueFull: as many jobs wait as may.
	ErrQueueFull = errors.New("toolstore: too many installs are waiting")
	// ErrInstalling: a job for that entry and processor runs or waits.
	ErrInstalling = errors.New("toolstore: that tool is being installed")

	// errContainerFailed ends the stream of a container that failed, so that
	// Import never takes what came so far for a whole tool.
	errContainerFailed = errors.New("the container failed")
)

// Job is one install, or one check of a download that is not a tool yet.
type Job struct {
	Entry, Vid string // of an install; a check has neither, and they are dropped
	Version    string // the label shown; empty is Vid
	Arch       Arch

	URL, SHA256, Format string
	Strip               int
	Exclude             []string
	Wrapper             string // a WrapperCode
	// Programs are the ones an install adds. A check may leave them out and gets
	// those it finds, but a "bare" file needs its one program named.
	Programs []Program

	// Check stops after the program check and leaves the tree staged in
	// tmp/<id>/. The caller removes it, with Store.RemoveTmp(id).
	Check bool
	Actor string
}

// JobStatus is where a job is.
type JobStatus string

const (
	JobUnknown JobStatus = "" // no such job, or a forgotten one
	JobWaiting JobStatus = "waiting"
	JobWorking JobStatus = "working"
	JobDone    JobStatus = "done"
	JobFailed  JobStatus = "failed" // cancelled too: Refusal says why
)

// JobState is a job as it is now. What it points to does not change any more and
// must not be changed.
type JobState struct {
	ID          string
	Status      JobStatus
	Done, Total int64      // bytes of the download; Total is 0 when not known
	Log         []string   // the last lines
	Refusal     *Refusal   // of a failed job
	Result      *JobResult // of a done one
	EndedAt     time.Time
}

// JobResult is what a job that is done found.
type JobResult struct {
	Size     int64  // of the download
	SHA256   string // of the download
	ImageID  string
	Files    int
	Bytes    int64
	Programs []Program     // the ones added, or for a check the ones found
	Facts    []ProgramFact // why some of Programs will not start in a box
	Tree     string        // a check's staged tree, below the store's folder
}

// The actions of an AuditEvent.
const (
	AuditInstallStarted   = "install_started"
	AuditInstalled        = "installed"
	AuditInstallFailed    = "install_failed"
	AuditInstallCancelled = "install_cancelled"
)

// AuditEvent is one step in a job's life worth a row. A check's rows have Check
// set and no entry.
type AuditEvent struct {
	Action     string
	Job        string
	Entry, Vid string
	Arch       Arch
	Code       string // why a job failed or was cancelled
	Actor      string
	Check      bool
}

// AuditFunc records an event. A job whose start cannot be recorded does not
// start; an error for a later event is only logged. It runs without the Runner's
// lock, so it may ask State.
type AuditFunc func(AuditEvent) error

// FetchFunc is Fetch with its dialer already given.
type FetchFunc func(ctx context.Context, rawURL, wantSHA string, limit int64, dst *os.Root, name string, progress func(done, total int64)) (FetchResult, error)

// Image is what a job asks about the box image. ImageFacts answers it.
type Image interface {
	Facts
	ImageID() (string, error)
}

var _ Image = (*ImageFacts)(nil)

// Runner installs tools, one at a time. Set the fields and call Boot before the
// first Submit. A job runs on a context of its own, so it outlives the request
// that asked for it.
//
// mu is never held over a step. Store.place asks commit, which takes mu, while
// it holds the store's writers lock, so nothing here may call what takes writers
// with mu held.
type Runner struct {
	Docker   string   // the docker binary
	Args     []string // its global flags, which name the daemon
	Instance string   // this CuliBox (DEV, PROD), for the containers' label
	Store    *Store
	Exec     Exec
	Facts    Image
	Fetch    FetchFunc
	Audit    AuditFunc        // may be nil
	Now      func() time.Time // may be nil

	mu      sync.Mutex
	busy    bool // the boot or a job is at it, and starts the next one when it ends
	jobs    map[string]*runnerJob
	waiting []*runnerJob
	ended   []string // ids, the oldest first
}

// runnerJob is a job and its state. Its fields are under Runner.mu, except job,
// id and log, which do not change, and stays, which only the worker uses.
type runnerJob struct {
	id     string
	job    Job
	log    *jobLog
	state  JobState
	cancel context.CancelFunc // set while it works
	// settled: how it ends is decided, and only the clean-up may be left.
	settled bool
	stays   bool // its container could not be removed
}

// Submit queues a job and returns its id, which is also the name of its folder in
// tmp/. The id is random, because the containers of two data roots can meet in
// one docker daemon.
func (r *Runner) Submit(j Job) (string, error) {
	kind := "job-"
	if j.Check {
		kind = "check-"
		j.Entry, j.Vid = "", ""
	} else if _, err := versionRel(string(j.Arch), j.Entry, j.Vid); err != nil {
		return "", err
	}
	if !ValidArch(j.Arch) {
		return "", fmt.Errorf("toolstore: unknown processor %q", j.Arch)
	}
	if len(j.Programs) == 0 && (!j.Check || j.Format == "bare") {
		return "", errors.New("toolstore: the job names no program")
	}
	j.Exclude, j.Programs = slices.Clone(j.Exclude), slices.Clone(j.Programs)

	r.mu.Lock()
	defer r.mu.Unlock()
	if !j.Check {
		for _, o := range r.jobs {
			if o.state.EndedAt.IsZero() && !o.job.Check && o.job.Entry == j.Entry && o.job.Arch == j.Arch {
				return "", ErrInstalling
			}
		}
		// After the look at the jobs: one that has just ended has placed its tool.
		if _, ok := r.Store.Ready(string(j.Arch), j.Entry, j.Vid); ok {
			return "", ErrExists
		}
	}
	if len(r.waiting) >= r.Store.Limits.Waiting {
		return "", ErrQueueFull
	}
	var b [16]byte
	rand.Read(b[:])
	id := kind + hex.EncodeToString(b[:])
	rj := &runnerJob{id: id, job: j, log: &jobLog{max: int(r.Store.Limits.LogBytes)}, state: JobState{ID: id, Status: JobWaiting}}
	if r.jobs == nil {
		r.jobs = map[string]*runnerJob{}
	}
	r.jobs[id] = rj
	r.waiting = append(r.waiting, rj)
	if !r.busy {
		r.startNext()
	}
	return id, nil
}

// Cancel ends a job. One that waits has ended when Cancel returns. For one that
// works Cancel does not wait: State says when it has cleaned up. When a tool is
// just being made current it is too late, and the answer is ErrJobEnded.
func (r *Runner) Cancel(id string) error {
	r.mu.Lock()
	rj, ok := r.jobs[id]
	switch {
	case !ok:
		r.mu.Unlock()
		return ErrNoJob
	case rj.settled:
		r.mu.Unlock()
		return ErrJobEnded
	case rj.state.Status == JobWorking:
		rj.cancel()
		r.mu.Unlock()
		return nil
	}
	rj.settled = true
	r.waiting = slices.DeleteFunc(r.waiting, func(o *runnerJob) bool { return o == rj })
	r.mu.Unlock()
	// It never started, so there is nothing to clean up and no failed install.
	r.end(rj, nil, &Refusal{Code: CodeCancelled}, false)
	return nil
}

// State is a job as it is now; JobUnknown for an id that never was a job or is
// forgotten.
func (r *Runner) State(id string) JobState {
	r.mu.Lock()
	defer r.mu.Unlock()
	rj, ok := r.jobs[id]
	if !ok {
		return JobState{ID: id}
	}
	st := rj.state
	if st.EndedAt.IsZero() {
		st.Log = rj.log.last(r.Store.Limits.LogTail)
	}
	return st
}

// Boot removes what a CuliBox that stopped in the middle of a job left: its
// containers, and only when all of them are gone the folders in tmp/, which say
// whose the containers are. A job submitted meanwhile waits. Boot is refused once
// there was a job, because that job's folder would go too.
func (r *Runner) Boot(ctx context.Context) error {
	r.mu.Lock()
	if r.busy || len(r.jobs) > 0 {
		r.mu.Unlock()
		return errors.New("toolstore: the boot clean-up comes before the first job")
	}
	r.busy = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.startNext()
	}()

	jobs, err := r.Store.tmpJobs()
	if err == nil {
		err = r.docker().BootCleanup(ctx, jobs)
	}
	if err == nil {
		err = r.Store.ClearTmp()
	}
	r.sweep(ctx)
	return err
}

func (r *Runner) docker() dockerCLI { return dockerCLI{bin: r.Docker, args: r.Args, exec: r.Exec} }

func (r *Runner) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// sweep removes containers that never started. What it cannot remove now it finds
// again the next time, so an error stops nothing.
func (r *Runner) sweep(ctx context.Context) {
	if err := r.docker().Sweep(ctx, r.Instance, r.now()); err != nil && ctx.Err() == nil {
		log.Printf("toolstore: removing old install containers: %q", err)
	}
}

// startNext starts the job that waited longest, if there is one. It is working
// from here on and not only once its goroutine runs, or it would still take a
// place among those that wait. Callers hold mu and know that no job works.
func (r *Runner) startNext() {
	r.busy = len(r.waiting) > 0
	if !r.busy {
		return
	}
	rj := r.waiting[0]
	r.waiting = slices.Delete(r.waiting, 0, 1)
	ctx, cancel := context.WithTimeout(context.Background(), r.Store.Limits.JobTime)
	rj.cancel = cancel
	rj.state.Status = JobWorking
	go func() {
		defer cancel()
		r.do(ctx, rj)
	}()
}

// do is one job from its start to its end.
func (r *Runner) do(ctx context.Context, rj *runnerJob) {
	j := rj.job
	var res *JobResult
	err := r.audit(rj, AuditInstallStarted, "")
	if err != nil {
		err = fmt.Errorf("toolstore: the start could not be recorded: %w", err)
	} else {
		res, err = r.steps(ctx, rj)
	}
	ref := r.settle(ctx, rj, err)
	if ref != nil {
		res = nil
		rj.log.line("Stopped (" + ref.Code + ")")
		if err != nil {
			rj.log.line(err.Error())
		}
	} else {
		rj.log.line("Done")
	}

	// A check that is done keeps its folder: that is what it is for.
	if ref != nil || !j.Check {
		if err := r.Store.RemoveTmp(rj.id); err != nil {
			log.Printf("toolstore: removing the folder of %s: %q", rj.id, err)
		} else if rj.stays {
			// An empty folder, so that the next boot looks for the container.
			if _, err := r.Store.NewTmp(rj.id); err != nil {
				log.Printf("toolstore: keeping the folder of %s: %q", rj.id, err)
			}
		}
	}
	if !j.Check {
		if err := r.Store.saveLog(j.Entry, j.Vid, rj.log.text()); err != nil {
			log.Printf("toolstore: saving the log of %s %s: %q", j.Entry, j.Vid, err)
		}
		if ref != nil {
			if err := r.Store.SetFailed(string(j.Arch), j.Entry, j.Vid, ref.Code); err != nil {
				log.Printf("toolstore: recording the failed install of %s %s: %q", j.Entry, j.Vid, err)
			}
		}
	}
	r.end(rj, res, ref, true)
}

// settle decides how a job ends, once. That its context ended comes before any
// error: a killed docker CLI or a stopped download has only an error that does
// not say so. A tool that commit let through is past that.
func (r *Runner) settle(ctx context.Context, rj *runnerJob, err error) *Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !rj.settled {
		rj.settled = true
		switch ctx.Err() {
		case nil:
		case context.DeadlineExceeded:
			return &Refusal{Code: CodeTimeout, Limit: int64(r.Store.Limits.JobTime / time.Minute)}
		default:
			return &Refusal{Code: CodeCancelled}
		}
	}
	if err == nil {
		return nil
	}
	return r.refusal(err)
}

// commit is the last moment a job can be stopped: the store asks it right before
// the tool shows.
func (r *Runner) commit(ctx context.Context, rj *runnerJob) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	rj.settled = true
	return nil
}

// refusal is why a step said no. What is not the tool's fault and has no code of
// its own is CodeContainer: the install did not work here.
func (r *Runner) refusal(err error) *Refusal {
	ref := &Refusal{Code: CodeContainer, Detail: err.Error()}
	var as *Refusal
	switch {
	case errors.As(err, &as):
		c := *as
		ref = &c
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		ref.Code = CodeDisk
	}
	if ref.Code == CodeDisk && ref.Limit == 0 {
		ref.Limit = r.diskNeed(0)
	}
	return ref
}

// end records a job's end and makes it the job's state. The row comes first: who
// sees the end finds it. worked says that the job was the working one, so the
// next can start.
func (r *Runner) end(rj *runnerJob, res *JobResult, ref *Refusal, worked bool) {
	action, code := AuditInstalled, ""
	if ref != nil {
		action, code = AuditInstallFailed, ref.Code
		if code == CodeCancelled {
			action = AuditInstallCancelled
		}
	}
	if err := r.audit(rj, action, code); err != nil {
		log.Printf("toolstore: recording the end of %s: %q", rj.id, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rj.state.Status = JobDone
	if ref != nil {
		rj.state.Status = JobFailed
	}
	rj.state.Result, rj.state.Refusal, rj.state.EndedAt = res, ref, r.now()
	rj.state.Log = rj.log.last(r.Store.Limits.LogTail)
	rj.log = nil
	r.ended = append(r.ended, rj.id)
	if len(r.ended) > maxEndedJobs {
		delete(r.jobs, r.ended[0])
		r.ended = slices.Delete(r.ended, 0, 1)
	}
	if worked {
		r.startNext()
	}
}

func (r *Runner) audit(rj *runnerJob, action, code string) error {
	if r.Audit == nil {
		return nil
	}
	j := rj.job
	return r.Audit(AuditEvent{Action: action, Job: rj.id, Entry: j.Entry, Vid: j.Vid, Arch: j.Arch, Code: code, Actor: j.Actor, Check: j.Check})
}

// diskNeed is the free disk a job may need: the floor, the unpacked tool twice (in
// the work volume, which has no limit of its own, and in tmp/), and the volume's
// copy of a download of size bytes.
func (r *Runner) diskNeed(size int64) int64 {
	lim := r.Store.Limits
	return lim.FreeBytes + 2*lim.UnpackedBytes + size
}

// space refuses a job the disk or the store has no room for. It looks at the
// store's disk, which is often docker's too.
func (r *Runner) space(size int64) error {
	free, err := r.Store.free(r.Store.dir)
	if err != nil {
		return err
	}
	if need := r.diskNeed(size); free < uint64(need) {
		return &Refusal{Code: CodeDisk, Detail: "not enough free disk", Limit: need}
	}
	// How large the tool is nobody knows yet: Place holds it to the bound.
	return r.Store.Room(0)
}

// steps does the work. On an error it leaves only the job's folder.
func (r *Runner) steps(ctx context.Context, rj *runnerJob) (*JobResult, error) {
	j, lim := rj.job, r.Store.Limits
	r.sweep(ctx)
	if err := r.space(0); err != nil {
		return nil, err
	}
	tmp, err := r.Store.NewTmp(rj.id)
	if err != nil {
		return nil, err
	}
	root, err := r.Store.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, tree := path.Join(tmp, jobDownload), path.Join(tmp, jobTree)

	// Never the address itself: a signed one carries its key in the query.
	var host, hostPath string
	if u, ok := fetchParse(j.URL); ok {
		host, hostPath = u.Host, u.EscapedPath()
	}
	rj.log.line("Downloading " + host + hostPath)
	got, err := r.Fetch(ctx, j.URL, j.SHA256, lim.DownloadBytes, root, file, func(done, total int64) {
		r.mu.Lock()
		defer r.mu.Unlock()
		rj.state.Done, rj.state.Total = done, total
	})
	if err != nil {
		return nil, err
	}
	rj.log.line(fmt.Sprintf("Downloaded %d bytes. The fingerprint matches.", got.Size))
	if err := r.space(got.Size); err != nil {
		return nil, err
	}

	rj.log.line("Unpacking")
	inv, imageID, err := r.unpack(ctx, rj, root, file, tree, got.SHA256)
	if err != nil {
		return nil, err
	}
	if err := root.Remove(file); err != nil {
		return nil, err
	}
	res := &JobResult{Size: got.Size, SHA256: got.SHA256, ImageID: imageID, Files: len(inv.Files), Programs: j.Programs}
	for _, f := range inv.Files {
		res.Bytes += f.Size
	}

	rj.log.line("Checking the programs")
	if len(res.Programs) == 0 {
		if res.Programs = findPrograms(inv); len(res.Programs) == 0 {
			return nil, &Refusal{Code: CodeNoProgram, Detail: "no program at the top or in bin/"}
		}
	}
	if res.Facts, err = CheckPrograms(root, tree, res.Programs, string(j.Arch), imageWithin{ctx, r.Facts}); err != nil {
		return nil, err
	}
	refused := slices.DeleteFunc(slices.Clone(res.Facts), func(f ProgramFact) bool { return f.Refuse == "" })
	// An install adds every program it names. After a check the user still picks,
	// so one that can run is enough.
	if len(refused) > 0 && (!j.Check || len(refused) == len(res.Programs)) {
		return nil, &Refusal{Code: refused[0].Refuse, Detail: quoteToolName(refused[0].Path)}
	}
	if j.Check {
		res.Tree = tree
		return res, nil
	}

	if err := MakeBin(root, tree, j.Programs, WrapperCode(j.Wrapper)); err != nil {
		return nil, err
	}
	rj.log.line("Placing it in the store")
	rec := Record{Installer: installerRelease, Version: j.Version, SourceHost: host, SourcePath: hostPath,
		Size: got.Size, SHA256: got.SHA256, ImageID: imageID, Files: res.Files, Bytes: res.Bytes,
		Inventory: inventoryDigest(inv), Programs: j.Programs, FinishedAt: r.now().UTC(), Actor: j.Actor}
	if rec.Version == "" {
		rec.Version = j.Vid
	}
	return res, r.Store.place(string(j.Arch), j.Entry, j.Vid, tree, rec, func() error { return r.commit(ctx, rj) })
}

// unpack runs the job's container on the download and imports what it writes. On
// an error the container is gone, or rj.stays is set.
func (r *Runner) unpack(ctx context.Context, rj *runnerJob, root *os.Root, file, tree, sha string) (Inventory, string, error) {
	j, lim, d := rj.job, r.Store.Limits, r.docker()
	imageID, err := unlessEnded(ctx, r.Facts.ImageID)
	if err != nil {
		return Inventory{}, "", err
	}
	in, err := root.Open(file)
	if err != nil {
		return Inventory{}, "", err
	}
	defer in.Close()
	env := append(unpackLimitEnv(lim),
		"CULIBOX_TOOL_DIR="+workDir,
		"CULIBOX_TOOL_SHA256="+sha,
		"CULIBOX_TOOL_FORMAT="+j.Format,
		"CULIBOX_TOOL_STRIP="+strconv.Itoa(j.Strip),
		"CULIBOX_TOOL_EXCLUDE="+strings.Join(j.Exclude, "\n"))
	if j.Format == "bare" {
		env = append(env, "CULIBOX_TOOL_PROGRAM="+j.Programs[0].Path)
	}

	run, stop := context.WithCancel(ctx)
	defer stop()
	pr, pw := io.Pipe()
	ran := make(chan error, 1)
	go func() {
		err := d.runInstall(run, rj.id, r.Instance, imageID, unpackScript, env, in, pw, rj.log)
		ran <- err // before the stream ends, so Import's caller finds it there
		if err != nil {
			err = errContainerFailed
		}
		pw.CloseWithError(err) // nil is a plain end
	}()
	inv, impErr := Import(pr, root, tree, lim)
	// A container that still writes gets an error now, and does not wait for ever.
	pr.Close()
	var runErr error
	select {
	case runErr = <-ran:
	default:
		// It has not ended, so Import refused what it wrote. It may be at anything,
		// so its CLI is ended too.
		stop()
		runErr = <-ran
	}
	if runErr == nil && impErr == nil {
		return inv, imageID, nil
	}
	if runErr != nil {
		rj.log.line("The container: " + runErr.Error())
	}
	// run and not ctx: it has also ended when the CLI was killed just above, and
	// an ended one is what makes the removal look for a late container.
	if err := d.removeContainer(run, containerName(rj.id)); err != nil {
		rj.stays = true
		log.Printf("toolstore: %q", err)
	}
	var exit interface{ ExitCode() int }
	if errors.As(runErr, &exit) {
		if ref := unpackRefusal(exit.ExitCode(), lim); ref != nil {
			return Inventory{}, "", ref
		}
	}
	if impErr != nil && !errors.Is(impErr, errContainerFailed) {
		return Inventory{}, "", impErr
	}
	return Inventory{}, "", &Refusal{Code: CodeContainer, Detail: "the container failed: " + runErr.Error()}
}

// findPrograms is the programs of a download nobody has named yet: the files that
// can be run at its top or in its bin/ folder. Of two with one name only the
// first can be added.
func findPrograms(inv Inventory) []Program {
	var out []Program
	seen := map[string]bool{}
	// The top before bin/, whatever the order of the paths.
	for _, dir := range []string{"", binDir + "/"} {
		for _, f := range inv.Files {
			name, ok := strings.CutPrefix(f.Path, dir)
			if !ok || !f.Exec || !ValidProgramName(name) || seen[name] {
				continue
			}
			if len(out) == maxFoundPrograms {
				return out
			}
			seen[name] = true
			out = append(out, Program{Name: name, Path: f.Path})
		}
	}
	return out
}

// inventoryDigest is one fingerprint for the whole list of files.
func inventoryDigest(inv Inventory) string {
	b, _ := json.Marshal(inv) // strings, numbers and bools: it cannot fail
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// unlessEnded is f's answer, or ctx's error when that ends first. The calls about the
// image take no context and can last a minute; one that is left behind ends by
// itself and touches nothing of the job.
func unlessEnded[T any](ctx context.Context, f func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	got := make(chan answer, 1)
	go func() {
		v, err := f()
		got <- answer{v, err}
	}()
	select {
	case a := <-got:
		return a.v, a.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

// imageWithin is a box image whose answers do not outlast ctx.
type imageWithin struct {
	ctx context.Context
	Facts
}

func (f imageWithin) Has(names []string) (map[string]bool, error) {
	return unlessEnded(f.ctx, func() (map[string]bool, error) { return f.Facts.Has(names) })
}

func (f imageWithin) HasPaths(paths []string) (map[string]bool, error) {
	return unlessEnded(f.ctx, func() (map[string]bool, error) { return f.Facts.HasPaths(paths) })
}

func (f imageWithin) Libraries() (map[string]bool, error) {
	return unlessEnded(f.ctx, f.Facts.Libraries)
}

// tmpJobs is the ids of the jobs with a folder in tmp/.
func (s *Store) tmpJobs() ([]string, error) {
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	ents, err := readDir(root, tmpDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range ents {
		if ValidName(d.Name()) { // not what a removal left
			ids = append(ids, d.Name())
		}
	}
	return ids, nil
}

// saveLog writes logs/<entry>/<vid>.log, in place of the one of an earlier try.
func (s *Store) saveLog(entry, vid, text string) error {
	if !ValidName(entry) || !ValidVid(vid) {
		return fmt.Errorf("toolstore: no log for %q %q", entry, vid)
	}
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	dir := path.Join(logsDir, entry)
	for _, d := range []string{logsDir, dir} {
		if err := mkdir(root, d); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	if _, err := realDirs(root, dir); err != nil {
		return err
	}
	return s.writeFile(root, path.Join(dir, vid+".log"), []byte(text), 0o600)
}
