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
	"runtime/debug"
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

	// maxEndedJobs is how many ended jobs State still knows. Checks that wait for
	// their pick can make it more.
	maxEndedJobs = 32
	// blockedTime is how long Runner.Blocked may take.
	blockedTime = 10 * time.Second

	// maxFoundPrograms bounds what a check lists: a download decides how many
	// programs there are.
	maxFoundPrograms = 256

	// unpackGuess is how many times its own size a packed download is taken to
	// become. No limit: a tool that grows more meets the look at the disk while it
	// is unpacked.
	unpackGuess = 8
	// diskLookEvery is the pause between two such looks.
	diskLookEvery = time.Second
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
	// errDiskLow ends a container because the disk under it runs full.
	errDiskLow = errors.New("the free disk fell under the floor")
	// errPanic stands for a panic. Its value is not repeated: it can hold text of
	// a download.
	errPanic = errors.New("toolstore: an internal error")
)

// Job is one install, or one check of a download that is not a tool yet.
type Job struct {
	Entry, Vid string // of an install; a check has neither, and they are dropped
	Version    string // the label shown; empty is Vid
	Arch       Arch

	URL, SHA256 string
	Size        int64  // of the download, as declared; 0 when not known
	Format      string // "tar.gz", "tar.xz", "zip" or "bare"
	Strip       int    // the tar formats only, as Exclude
	Exclude     []string
	Wrapper     string // a WrapperCode
	Shipped     bool   // the pin is CuliBox's own, not a download a person added
	// Programs are the ones an install adds. A check may leave them out and gets
	// those it finds, but a "bare" file needs its one program named.
	Programs []Program

	// Check stops after the program check and leaves the tree staged in
	// tmp/<id>/, and the job is known until SubmitPick makes a tool of it or
	// Discard removes it. One of the two must follow.
	Check bool
	Actor string
}

// Pick is what a person chose of a check that is done: the tool it becomes and
// the programs of it to add.
type Pick struct {
	Check      string // the check's id
	Entry, Vid string
	Version    string // as Job's
	Programs   []Program
	Actor      string
	// Finish, when not nil, is called once the tool is in the store, and only when
	// it returns nil the job is done and has its row: that way nothing says the tool
	// was installed while what it is for is not there. An error takes the version out
	// again and uses the check up.
	Finish func() error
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

// The actions of an AuditEvent. A check has its own: nothing is installed by one.
const (
	AuditInstallStarted   = "install_started"
	AuditInstalled        = "installed"
	AuditInstallFailed    = "install_failed"
	AuditInstallCancelled = "install_cancelled"

	AuditCheckStarted   = "check_started"
	AuditChecked        = "checked"
	AuditCheckFailed    = "check_failed"
	AuditCheckCancelled = "check_cancelled"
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
	// DockerData is Docker's data folder on this machine, "" when not known. It can
	// be on another disk than the store, so a job looks at both. It is asked once
	// per job. May be nil.
	DockerData func(context.Context) string
	// Blocked is why docker or the box image cannot be used now, for people and with
	// the next step, or "" when nothing is known to be wrong. It is asked only when a
	// container or a question to docker has failed. May be nil.
	Blocked func(context.Context) string

	stream func(io.Reader) io.Reader // set by tests: around the container's output

	// Ids whose container could not be removed and whose folder says so. Only the
	// boot and the working job use it, which are never two at once.
	stuck []string

	mu      sync.Mutex
	busy    bool // the boot or a job is at it, and starts the next one when it ends
	jobs    map[string]*runnerJob
	waiting []*runnerJob
	ended   []string // ids, the oldest first
	endings int      // how many jobs have ended
}

// runnerJob is a job and its state. Its fields are under Runner.mu, except job,
// id and check, which do not change, log, which goes when the job ends, and rec,
// stays and dockerData, which only the working job uses.
type runnerJob struct {
	id     string
	job    Job
	log    *jobLog
	state  JobState
	ctx    context.Context // set when it starts to work, with cancel
	cancel context.CancelFunc
	// settled: how it ends is decided, and only the clean-up may be left.
	settled bool
	stays   bool // its container could not be removed

	done   chan struct{} // closed when the job has ended
	rec    Record        // what is known of the download, for install.json
	staged bool          // a check whose tree is there and that no pick has taken
	check  *runnerJob    // of a pick: the check it places
	finish func() error  // of a pick
	spent  bool          // of a pick: the check's tree is gone, however the pick ends
	// dockerData is DockerData's answer, set before the job's first look at the disk.
	dockerData string
}

// Submit queues a job and returns its id, which is also the name of its folder in
// tmp/. The id is random, because the containers of two data roots can meet in
// one docker daemon.
func (r *Runner) Submit(j Job) (string, error) {
	kind := "job-"
	if j.Check {
		kind = "check-"
		j.Entry, j.Vid = "", ""
	}
	if err := j.valid(); err != nil {
		return "", err
	}
	j.Exclude = slices.Clone(j.Exclude)
	return r.enqueue(kind, j, nil, nil)
}

// SubmitPick queues a job that makes a tool of a check that is done, without a
// second download: the programs are checked again, alone this time, and only they
// are added. It is a job like an install, with the same rules, but when it fails
// the check is as it was and can be picked again, and nothing is kept under the
// entry's name, which may not be the Library's yet. The caller must not remove the
// check's folder meanwhile. A check that is forgotten is ErrNoJob; one that has no
// tree, or is being placed, is ErrNotFound.
func (r *Runner) SubmitPick(p Pick) (string, error) {
	r.mu.Lock()
	check, ok := r.jobs[p.Check]
	r.mu.Unlock()
	if !ok || !check.job.Check {
		return "", ErrNoJob
	}
	j := check.job
	j.Check, j.Entry, j.Vid, j.Version, j.Programs, j.Actor = false, p.Entry, p.Vid, p.Version, p.Programs, p.Actor
	if err := j.valid(); err != nil {
		return "", err
	}
	return r.enqueue("pick-", j, check, p.Finish)
}

// Discard forgets a check nobody wants any more and removes its tree. One that
// waits or works is stopped first, and Discard waits for that. A check that a pick
// is placing is ErrInstalling.
func (r *Runner) Discard(id string) error {
	r.mu.Lock()
	rj, ok := r.jobs[id]
	r.mu.Unlock()
	if !ok || !rj.job.Check {
		return ErrNoJob
	}
	_ = r.Cancel(id) // an error says it had ended
	<-rj.done
	r.mu.Lock()
	held, done := r.held(id), rj.state.Status == JobDone
	if !held {
		rj.staged = false
		r.forget()
	}
	r.mu.Unlock()
	switch {
	case held:
		return ErrInstalling
	case !done:
		return nil // it has cleaned up itself
	}
	return r.Store.RemoveTmp(id)
}

// valid refuses a job that could only fail after its download.
func (j Job) valid() error {
	if !j.Check {
		if _, err := versionRel(string(j.Arch), j.Entry, j.Vid); err != nil {
			return err
		}
	}
	switch {
	case !ValidArch(j.Arch):
		return fmt.Errorf("toolstore: unknown processor %q", j.Arch)
	case !slices.Contains([]string{"tar.gz", "tar.xz", "zip", "bare"}, j.Format):
		return fmt.Errorf("toolstore: unknown format %q", j.Format)
	case !validWrapper(WrapperCode(j.Wrapper)):
		return fmt.Errorf("toolstore: no wrapper %q", j.Wrapper)
	case j.Strip < 0 || j.Size < 0:
		return errors.New("toolstore: a negative number")
	case !strings.HasPrefix(j.Format, "tar.") && (j.Strip != 0 || len(j.Exclude) > 0):
		return errors.New("toolstore: only a tar can lose folders")
	case len(j.Programs) == 0 && (!j.Check || j.Format == "bare"):
		return errors.New("toolstore: the job names no program")
	}
	return nil
}

// enqueue adds a job that is valid. check is the one a pick places, else nil, and
// finish is the pick's.
func (r *Runner) enqueue(kind string, j Job, check *runnerJob, finish func() error) (string, error) {
	j.Programs = slices.Clone(j.Programs)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !j.Check {
		if err := r.free(j); err != nil {
			return "", err
		}
	}
	if check != nil && !check.staged {
		return "", ErrNotFound
	}
	if len(r.waiting) >= r.Store.Limits.Waiting {
		return "", ErrQueueFull
	}
	var b [16]byte
	rand.Read(b[:])
	id := kind + hex.EncodeToString(b[:])
	rj := &runnerJob{id: id, job: j, check: check, finish: finish, done: make(chan struct{}), log: &jobLog{max: int(r.Store.Limits.LogBytes)}, state: JobState{ID: id, Status: JobWaiting}}
	if check != nil {
		check.staged = false
	}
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

// free refuses a job whose tool another job is installing or whose version is
// there already. The store is asked without mu, which State and Cancel need, so
// a job may start or end meanwhile: then it looks again. Callers hold mu.
func (r *Runner) free(j Job) error {
	for {
		if r.active(j.Entry, j.Arch) != nil {
			return ErrInstalling
		}
		endings := r.endings
		r.mu.Unlock()
		_, there := r.Store.Ready(string(j.Arch), j.Entry, j.Vid)
		r.mu.Lock()
		if there {
			return ErrExists
		}
		if r.endings == endings && r.active(j.Entry, j.Arch) == nil {
			return nil
		}
	}
}

// active is the job of an entry that waits or works, or nil. Callers hold mu.
func (r *Runner) active(entry string, arch Arch) *runnerJob {
	for _, o := range r.jobs {
		if o.state.EndedAt.IsZero() && !o.job.Check && o.job.Entry == entry && o.job.Arch == arch {
			return o
		}
	}
	return nil
}

// held reports whether a pick that waits or works places the check id: the check
// must still be known if that pick fails. Callers hold mu.
func (r *Runner) held(id string) bool {
	for _, o := range r.jobs {
		if o.check != nil && o.check.id == id && o.state.EndedAt.IsZero() {
			return true
		}
	}
	return false
}

// JobOf is the job of an entry for one processor: the one that waits or works,
// else the last that ended, as long as it is known, else JobUnknown. An ended job
// does not say what is installed now: ask the Store.
func (r *Runner) JobOf(entry string, arch Arch) JobState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rj := r.active(entry, arch); rj != nil {
		return r.stateOf(rj)
	}
	for _, id := range slices.Backward(r.ended) {
		if rj := r.jobs[id]; !rj.job.Check && rj.job.Entry == entry && rj.job.Arch == arch {
			return r.stateOf(rj)
		}
	}
	return JobState{}
}

// Cancel ends a job. One that waits has ended when Cancel returns. For one that
// works Cancel does not wait: State says when it has cleaned up. When a tool is
// just being made current, or the job's time has run out, it is too late, and the
// answer is ErrJobEnded.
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
		defer r.mu.Unlock()
		rj.cancel()
		// Whichever came first, the cancel or the deadline, is what the context says.
		if rj.ctx.Err() == context.DeadlineExceeded {
			return ErrJobEnded
		}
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
	return r.stateOf(rj)
}

// Wait is State when the job has ended, or as it is when ctx ends first.
func (r *Runner) Wait(ctx context.Context, id string) JobState {
	r.mu.Lock()
	rj, ok := r.jobs[id]
	r.mu.Unlock()
	if !ok {
		return JobState{ID: id}
	}
	select {
	case <-rj.done:
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stateOf(rj)
}

// stateOf is a job's state with its log so far. Callers hold mu.
func (r *Runner) stateOf(rj *runnerJob) JobState {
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
		if err = r.docker().BootCleanup(ctx, jobs); err != nil {
			r.stuck = jobs
		}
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

// unstick tries again to remove the containers that could not be, with the folders
// that stand for them. All of them together get the time of one: a docker that
// does not answer must not take the job's.
func (r *Runner) unstick(ctx context.Context) {
	if len(r.stuck) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, removeTime)
	defer cancel()
	r.stuck = slices.DeleteFunc(r.stuck, func(id string) bool {
		_, err := r.docker().remove(ctx, "-f", "-v", containerName(id))
		if err == nil {
			err = r.Store.RemoveTmp(id)
		}
		if err != nil {
			log.Printf("toolstore: an install container that stayed: %q", err)
		}
		return err == nil
	})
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
	rj.ctx, rj.cancel = ctx, cancel
	rj.state.Status = JobWorking
	go func() {
		defer cancel()
		r.do(ctx, rj)
	}()
}

// guarded runs f and makes an error of a panic. A job reads what a stranger
// packed, and a fault in that must fail the job and not end the server. The log
// gets the kind of the panic and where it was, never its value.
func guarded(what string, f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("toolstore: %s stopped with an internal error (%T)\n%s", what, p, debug.Stack())
			err = errPanic
		}
	}()
	return f()
}

// do is one job from its start to its end.
func (r *Runner) do(ctx context.Context, rj *runnerJob) {
	j := rj.job
	var res *JobResult
	err := r.audit(rj, AuditInstallStarted, AuditCheckStarted, "")
	started := err == nil
	if !started {
		err = fmt.Errorf("toolstore: the start could not be recorded: %w", err)
	} else {
		err = guarded("job "+rj.id, func() (err error) {
			if rj.check != nil {
				res, err = r.placeStaged(ctx, rj)
			} else {
				res, err = r.steps(ctx, rj)
			}
			return err
		})
	}
	ref := r.settle(ctx, rj, err)
	if started && rj.check == nil && ref != nil && ref.Code == CodeContainer { // a pick has nothing to do with docker
		if text := r.WhyBlocked(); text != "" {
			ref = &Refusal{Code: CodeBoxUnavailable, Detail: ref.Detail, Text: text}
		}
	}
	if ref != nil {
		res = nil
		rj.log.line("Stopped (" + ref.Code + ")")
		if err != nil {
			rj.log.line(err.Error())
		}
	} else {
		rj.log.line("Done")
	}
	if ref != nil && (ref.Code == CodeContainer || ref.Code == CodeBoxUnavailable) && err != nil {
		// Not the tool's fault, and a check leaves no log of its own.
		log.Printf("toolstore: %s failed: %q", rj.id, err)
	}
	// Each on its own, so that a panic in one does not cost the other.
	_ = guarded("the clean-up of "+rj.id, func() error { r.cleanUp(rj, ref); return nil })
	_ = guarded("the record of "+rj.id, func() error {
		if !j.Check && (ref == nil || rj.check == nil) {
			if err := r.Store.saveLog(string(j.Arch), j.Entry, j.Vid, rj.log.text()); err != nil {
				log.Printf("toolstore: saving the log of %s %s: %q", j.Entry, j.Vid, err)
			}
		}
		if ref != nil && !j.Check && rj.check == nil {
			if err := r.Store.SetFailure(string(j.Arch), j.Entry, Failure{Vid: j.Vid, Code: ref.Code, Text: ref.Text, Shipped: j.Shipped}); err != nil {
				log.Printf("toolstore: recording the failed install of %s %s: %q", j.Entry, j.Vid, err)
			}
		}
		return nil
	})
	r.end(rj, res, ref, true)
}

// WhyBlocked asks Blocked, for a bounded time.
func (r *Runner) WhyBlocked() (text string) {
	if r.Blocked == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), blockedTime)
	defer cancel()
	_ = guarded("the question why docker does not work", func() error { text = r.Blocked(ctx); return nil })
	return text
}

// cleanUp removes the folder a job worked in. Two stay: that of a check that is
// done, which is what the check is for, and that of a check whose pick failed
// before it took the tree.
func (r *Runner) cleanUp(rj *runnerJob, ref *Refusal) {
	id := rj.id
	switch {
	case rj.check != nil && ref != nil && !rj.spent, rj.job.Check && ref == nil:
		return
	case rj.check != nil:
		id = rj.check.id
	}
	if err := r.Store.RemoveTmp(id); err != nil {
		log.Printf("toolstore: removing the folder of %s: %q", id, err)
	}
	if rj.stays {
		// An empty folder, so that the next boot looks for the container if no job
		// comes before it.
		r.stuck = append(r.stuck, id)
		if _, err := r.Store.NewTmp(id); err != nil && !errors.Is(err, fs.ErrExist) {
			log.Printf("toolstore: keeping the folder of %s: %q", id, err)
		}
	}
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
		// The guess was not enough, so the number is one that is.
		ref.Limit = r.diskNeed(Job{}, r.Store.Limits.UnpackedBytes)
	}
	return ref
}

// end records a job's end and makes it the job's state. The row comes first: who
// sees the end finds it. worked says that the job was the working one, so the
// next can start.
func (r *Runner) end(rj *runnerJob, res *JobResult, ref *Refusal, worked bool) {
	install, check, code := AuditInstalled, AuditChecked, ""
	if ref != nil {
		install, check, code = AuditInstallFailed, AuditCheckFailed, ref.Code
		if code == CodeCancelled {
			install, check = AuditInstallCancelled, AuditCheckCancelled
		}
	}
	if err := r.audit(rj, install, check, code); err != nil {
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
	rj.staged = rj.job.Check && ref == nil
	r.endings++
	r.ended = append(r.ended, rj.id)
	if rj.check != nil && ref != nil && !rj.spent {
		rj.check.staged = true // it can be picked again
	}
	r.forget()
	close(rj.done)
	if worked {
		r.startNext()
	}
}

// forget drops the oldest ended jobs past maxEndedJobs. A check whose tree waits for
// a pick stays, because a page shows it as ready: whoever made it discards it. So
// does one that a pick is placing. Callers hold mu.
func (r *Runner) forget() {
	for len(r.ended) > maxEndedJobs {
		i := slices.IndexFunc(r.ended, func(id string) bool { return !r.jobs[id].staged && !r.held(id) })
		if i < 0 {
			return
		}
		delete(r.jobs, r.ended[i])
		r.ended = slices.Delete(r.ended, i, i+1)
	}
}

// audit records install, or for a check check.
func (r *Runner) audit(rj *runnerJob, install, check, code string) error {
	if r.Audit == nil {
		return nil
	}
	j := rj.job
	e := AuditEvent{Action: install, Job: rj.id, Entry: j.Entry, Vid: j.Vid, Arch: j.Arch, Code: code, Actor: j.Actor, Check: j.Check}
	if j.Check {
		e.Action = check
	}
	return guarded("the audit of "+rj.id, func() error { return r.Audit(e) })
}

// diskNeed is the free disk a job with a download of size bytes needs: the floor,
// and twice the unpacked tool, which is in the work volume and in tmp/ at the same
// time. A bare file does not grow. With size 0, not known, it is the floor alone.
func (r *Runner) diskNeed(j Job, size int64) int64 {
	lim := r.Store.Limits
	size = min(size, lim.DownloadBytes)
	if j.Format != "bare" {
		size = min(lim.UnpackedBytes, unpackGuess*size)
	}
	return lim.FreeBytes + 2*size
}

// freeDisk is the free space of the store's disk, or of Docker's when that has
// less. A Docker folder that cannot be read says nothing.
func (r *Runner) freeDisk(rj *runnerJob) (uint64, error) {
	free, err := r.Store.free(r.Store.dir)
	if err != nil || rj.dockerData == "" {
		return free, err
	}
	if docker, err := r.Store.free(rj.dockerData); err == nil {
		free = min(free, docker)
	}
	return free, nil
}

// disk refuses a job when less than need is free on a disk it fills.
func (r *Runner) disk(rj *runnerJob, need int64) error {
	free, err := r.freeDisk(rj)
	if err != nil {
		return err
	}
	if free < uint64(need) {
		return &Refusal{Code: CodeDisk, Detail: "not enough free disk", Limit: need}
	}
	return nil
}

// beforeDownload is what a job needs while its download is not on the disk yet:
// the file comes on top of the rest.
func (r *Runner) beforeDownload(j Job, size int64) int64 {
	return r.diskNeed(j, size) + min(size, r.Store.Limits.DownloadBytes)
}

// lowDisk is the refusal of a job that met the floor on its way. The guess before
// it was not enough, or something else fills the disk: the number is one that is
// enough whatever the tool holds. size is the download's, 0 when not known.
func (r *Runner) lowDisk(j Job, size int64) *Refusal {
	need := r.diskNeed(j, r.Store.Limits.UnpackedBytes)
	if j.Format == "bare" && size > 0 {
		need = r.diskNeed(j, size)
	}
	return &Refusal{Code: CodeDisk, Detail: errDiskLow.Error(), Limit: need}
}

// space is disk, and refuses when the store is full. How large the tool is nobody
// knows yet: Place holds it to the store's bound.
func (r *Runner) space(rj *runnerJob, need int64) error {
	if err := r.disk(rj, need); err != nil {
		return err
	}
	return r.Store.Room(0)
}

// watchDisk calls low once when the free disk is under the floor. It returns when
// ctx ends.
func (r *Runner) watchDisk(ctx context.Context, rj *runnerJob, low func()) {
	tick := time.NewTicker(diskLookEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if free, err := r.freeDisk(rj); err == nil && free < uint64(r.Store.Limits.FreeBytes) {
			low()
			return
		}
	}
}

// download fetches the job's file. The server's word on the size comes with the
// first bytes, so without a declared size that is when the disk is looked at. The
// disk is watched all along: a server may say no size, and other work shares it.
func (r *Runner) download(ctx context.Context, rj *runnerJob, root *os.Root, file string) (FetchResult, error) {
	j := rj.job
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go r.watchDisk(ctx, rj, func() { stop(errDiskLow) })
	looked, size := j.Size > 0, j.Size
	var noRoom error
	got, err := r.Fetch(ctx, j.URL, j.SHA256, r.Store.Limits.DownloadBytes, root, file, func(done, total int64) {
		r.mu.Lock()
		rj.state.Done, rj.state.Total = done, total
		r.mu.Unlock()
		if total > 0 && !looked {
			looked, size = true, total
			if noRoom = r.disk(rj, r.beforeDownload(j, total)); noRoom != nil {
				stop(noRoom)
			}
		}
	})
	switch {
	case noRoom != nil:
		return FetchResult{}, noRoom
	case err != nil && context.Cause(ctx) == errDiskLow:
		return FetchResult{}, r.lowDisk(j, size)
	}
	return got, err
}

// steps does the work of an install or a check. On an error it leaves only the
// job's folder.
func (r *Runner) steps(ctx context.Context, rj *runnerJob) (*JobResult, error) {
	j := rj.job
	r.unstick(ctx)
	r.sweep(ctx)
	if r.DockerData != nil {
		rj.dockerData = r.DockerData(ctx)
	}
	if err := r.space(rj, r.beforeDownload(j, j.Size)); err != nil {
		return nil, err
	}
	// Only to know that docker answers, before a long download for nothing. The
	// container takes the image as it is then.
	if _, err := unlessEnded(ctx, r.Facts.ImageID); err != nil {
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
	got, err := r.download(ctx, rj, root, file)
	if err != nil {
		return nil, err
	}
	rj.log.line(fmt.Sprintf("Downloaded %d bytes. The fingerprint matches.", got.Size))
	if err := r.space(rj, r.diskNeed(j, got.Size)); err != nil {
		return nil, err
	}

	rj.log.line("Unpacking")
	imageID, err := unlessEnded(ctx, r.Facts.ImageID)
	if err != nil {
		return nil, err
	}
	inv, err := r.unpack(ctx, rj, root, file, tree, imageID, got)
	if err != nil {
		return nil, err
	}
	if err := root.Remove(file); err != nil {
		return nil, err
	}
	rj.rec = Record{Installer: installerRelease, SourceHost: host, Size: got.Size, SHA256: got.SHA256,
		ImageID: imageID, Files: len(inv.Files), Inventory: inventoryDigest(inv)}
	for _, f := range inv.Files {
		rj.rec.Bytes += f.Size
	}
	if !j.Check {
		return r.finish(ctx, rj, root, tree)
	}

	rj.log.line("Checking the programs")
	res := rj.result()
	found := len(res.Programs) == 0
	if found {
		if res.Programs = findPrograms(inv); len(res.Programs) == 0 {
			return nil, &Refusal{Code: CodeNoProgram, Detail: "no program at the top, in bin/, or there in the one folder that holds it all"}
		}
	}
	if res.Facts, err = CheckPrograms(root, tree, res.Programs, string(j.Arch), imageWithin{ctx, r.Facts}); err != nil {
		return nil, err
	}
	if found {
		res.Programs, res.Facts = oneOfEachName(res.Programs, res.Facts)
	}
	// The user still picks, so one that can run is enough.
	if refused := refusedPrograms(res.Facts); len(refused) == len(res.Programs) {
		return nil, programRefusal(refused)
	}
	res.Tree = tree
	return res, nil
}

// placeStaged is the work of a pick: the tree is there, the rest is as in an
// install.
func (r *Runner) placeStaged(ctx context.Context, rj *runnerJob) (*JobResult, error) {
	root, err := r.Store.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	r.mu.Lock()
	said, tree := rj.check.state.Log, rj.check.state.Result.Tree
	r.mu.Unlock()
	for _, l := range said {
		rj.log.line(l)
	}
	// What an earlier pick that failed has made.
	if err := removeTree(root, path.Join(tree, binDir), nil); err != nil {
		return nil, err
	}
	rj.rec = rj.check.rec
	return r.finish(ctx, rj, root, tree)
}

// finish makes a tool of an unpacked tree: every program it adds must be able to
// run, then it is placed. rj.rec holds what is known of the download.
func (r *Runner) finish(ctx context.Context, rj *runnerJob, root *os.Root, tree string) (*JobResult, error) {
	j := rj.job
	rj.log.line("Checking the programs")
	res := rj.result()
	var err error
	if res.Facts, err = CheckPrograms(root, tree, j.Programs, string(j.Arch), imageWithin{ctx, r.Facts}); err != nil {
		return nil, err
	}
	if refused := refusedPrograms(res.Facts); len(refused) > 0 {
		return nil, programRefusal(refused)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := MakeBin(root, tree, j.Entry, j.Vid, j.Programs, WrapperCode(j.Wrapper)); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rj.log.line("Placing it in the store")
	rec := rj.rec
	rec.Version, rec.Programs, rec.FinishedAt, rec.Actor, rec.Shipped = j.Version, j.Programs, r.now().UTC(), j.Actor, j.Shipped
	if rec.Version == "" {
		rec.Version = j.Vid
	}
	if err := r.Store.place(string(j.Arch), j.Entry, j.Vid, tree, rec, func() error { return r.commit(ctx, rj) }); err != nil {
		return nil, err
	}
	rj.spent = true
	if rj.finish != nil {
		if err := guarded("the end of "+rj.id, rj.finish); err != nil {
			if rmErr := r.Store.Remove(string(j.Arch), j.Entry, j.Vid); rmErr != nil {
				log.Printf("toolstore: taking %s %s out again: %q", j.Entry, j.Vid, rmErr)
			}
			return nil, err
		}
	}
	return res, nil
}

// result is the part of a job's result that its download decides.
func (rj *runnerJob) result() *JobResult {
	return &JobResult{Size: rj.rec.Size, SHA256: rj.rec.SHA256, ImageID: rj.rec.ImageID, Files: rj.rec.Files, Bytes: rj.rec.Bytes,
		Programs: rj.job.Programs}
}

func refusedPrograms(facts []ProgramFact) []ProgramFact {
	return slices.DeleteFunc(slices.Clone(facts), func(f ProgramFact) bool { return f.Refuse == "" })
}

func programRefusal(refused []ProgramFact) *Refusal {
	return &Refusal{Code: refused[0].Refuse, Detail: quoteToolName(refused[0].Path)}
}

// unpack runs the job's container on the download and imports what it writes. On
// an error, and after a panic, the container is gone, or rj.stays is set.
func (r *Runner) unpack(ctx context.Context, rj *runnerJob, root *os.Root, file, tree, imageID string, got FetchResult) (inv Inventory, err error) {
	j, lim, d := rj.job, r.Store.Limits, r.docker()
	in, err := root.Open(file)
	if err != nil {
		return Inventory{}, err
	}
	defer in.Close()
	env := append(unpackLimitEnv(lim),
		"CULIBOX_TOOL_DIR="+workDir,
		"CULIBOX_TOOL_SHA256="+got.SHA256,
		"CULIBOX_TOOL_FORMAT="+j.Format,
		"CULIBOX_TOOL_STRIP="+strconv.Itoa(j.Strip),
		"CULIBOX_TOOL_EXCLUDE="+strings.Join(j.Exclude, "\n"))
	if j.Format == "bare" {
		env = append(env, "CULIBOX_TOOL_PROGRAM="+j.Programs[0].Path)
	}

	run, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go r.watchDisk(run, rj, func() { stop(errDiskLow) })
	pr, pw := io.Pipe()
	ran := make(chan error, 1)
	go func() {
		err := guarded("the container of "+rj.id, func() error {
			return d.runInstall(run, rj.id, r.Instance, imageID, unpackScript, env, in, pw, containerLog{rj.log})
		})
		ran <- err // before the stream ends, so Import's caller finds it there
		if err != nil {
			err = errContainerFailed
		}
		pw.CloseWithError(err) // nil is a plain end
	}()

	imported := false
	// Deferred, because a panic in Import must not leave the container either.
	defer func() {
		// A container that still writes gets an error now, and does not wait for ever.
		pr.Close()
		var runErr error
		select {
		case runErr = <-ran:
		default:
			// It has not ended, so Import did not take what it wrote. It may be at
			// anything, so its CLI is ended too.
			stop(nil)
			runErr = <-ran
		}
		if runErr == nil && imported {
			return
		}
		if runErr != nil {
			rj.log.line("The container: " + runErr.Error())
		}
		// run and not ctx: it has also ended when the CLI was killed just above, and
		// an ended one is what makes the removal look for a late container.
		if rmErr := d.removeContainer(run, containerName(rj.id)); rmErr != nil {
			rj.stays = true
			log.Printf("toolstore: %q", rmErr)
		}
		inv = Inventory{}
		if context.Cause(run) == errDiskLow {
			err = r.lowDisk(j, got.Size)
			return
		}
		err = unpackError(runErr, err, lim)
	}()
	var out io.Reader = pr
	if r.stream != nil {
		out = r.stream(pr)
	}
	inv, err = Import(out, root, tree, lim)
	imported = err == nil
	return inv, err
}

// unpackError is why an unpack failed: runErr is how the container ended, impErr
// what Import said, and at least one of them is set, unless Import panicked.
func unpackError(runErr, impErr error, lim Limits) error {
	var exit interface{ ExitCode() int }
	if errors.As(runErr, &exit) {
		if ref := unpackRefusal(exit.ExitCode(), lim); ref != nil {
			return ref
		}
	}
	if runErr == nil || impErr != nil && !errors.Is(impErr, errContainerFailed) {
		return impErr
	}
	return &Refusal{Code: CodeContainer, Detail: "the container failed: " + runErr.Error()}
}

// findPrograms is the programs of a download nobody has named yet: the files that
// can be run at its top or in its bin/ folder. Two can have one name. When there
// are none and one folder holds the whole download, as many publishers pack it, the
// same two places in that folder are looked at, and nothing deeper. Nothing is
// moved: a path keeps the folder.
func findPrograms(inv Inventory) []Program {
	out := programsIn(inv, "")
	if len(out) == 0 && inv.Folder != "" {
		out = programsIn(inv, inv.Folder+"/")
	}
	return out
}

// programsIn is the programs right in the folder at, "" or with a slash at its
// end, and in the bin/ folder there.
func programsIn(inv Inventory, at string) []Program {
	var out []Program
	// The top before bin/, whatever the order of the paths.
	for _, dir := range []string{at, at + binDir + "/"} {
		for _, f := range inv.Files {
			name, ok := strings.CutPrefix(f.Path, dir)
			if !ok || !f.Exec || !ValidProgramName(name) {
				continue
			}
			if len(out) == maxFoundPrograms {
				return out
			}
			out = append(out, Program{Name: name, Path: f.Path})
		}
	}
	return out
}

// oneOfEachName leaves out all but one of the programs with one name, because only
// one can be added: the one that starts, else one that only lacks something, else
// the first. Names that differ only in capitals are one name, as in ToolSpec. A
// fact about a program that is left out goes too.
func oneOfEachName(programs []Program, facts []ProgramFact) ([]Program, []ProgramFact) {
	against := map[string]int{} // by path: how much speaks against the program
	for _, f := range facts {
		against[f.Path] = 1
		if f.Refuse != "" {
			against[f.Path] = 2
		}
	}
	var out []Program
	at := map[string]int{}
	for _, p := range programs {
		name := foldToolName(p.Name)
		i, seen := at[name]
		switch {
		case !seen:
			at[name] = len(out)
			out = append(out, p)
		case against[p.Path] < against[out[i].Path]:
			out[i] = p
		}
	}
	facts = slices.DeleteFunc(facts, func(f ProgramFact) bool {
		return !slices.ContainsFunc(out, func(p Program) bool { return p.Path == f.Path })
	})
	return out, facts
}

// inventoryDigest is one fingerprint for the whole list of files: the SHA-256 of
// the Inventory's JSON. It is fed row by row, because the JSON of a list of very
// long names would be as large again as the list.
func inventoryDigest(inv Inventory) string {
	h := sha256.New()
	start, end := `{"files":[`, `]}`
	if inv.Files == nil {
		start, end = `{"files":null`, `}`
	}
	io.WriteString(h, start)
	for i, f := range inv.Files {
		if i > 0 {
			io.WriteString(h, ",")
		}
		b, _ := json.Marshal(f) // strings, numbers and bools: it cannot fail
		h.Write(b)
	}
	io.WriteString(h, end)
	return hex.EncodeToString(h.Sum(nil))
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
		var a answer
		a.err = guarded("a question about the box image", func() (err error) { a.v, err = f(); return err })
		got <- a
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
