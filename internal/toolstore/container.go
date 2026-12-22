package toolstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// The throwaway container an install unpacks in. The archive it reads is
// hostile until proven otherwise, so the container has no network, no folder of
// this machine, no credential and no broker: the download comes in on stdin and
// the unpacked tool goes out on stdout.
const (
	containerPrefix = "culibox-tool-"

	// The labels are this feature's own, never box.LabelInstance: the session
	// layer lists, counts and stops boxes by that one, and would read an install
	// container as a session box (internal/apps/stepbox has the same rule).
	labelInstall         = "culibox.tool-install"          // the job
	labelInstallInstance = "culibox.tool-install.instance" // this CuliBox (DEV, PROD)

	// workVolume is where the work volume is mounted: a folder the image already
	// has and every user can write. Docker makes a mount point the image lacks
	// as root's, and the container runs as box.BoxUser() with no capabilities.
	workVolume = "/var/tmp"
	// workDir is the folder the unpack script makes and works in.
	workDir = workVolume + "/culibox-tool"

	removeTime = 30 * time.Second // the removal of one container, retries included
	listTime   = 60 * time.Second // one listing

	// After a killed docker CLI its container is looked for this long, this
	// often. What appears even later is Sweep's.
	lateTime  = 5 * time.Second
	latePause = 250 * time.Millisecond

	// createdLayout is how docker ps prints {{.CreatedAt}}.
	createdLayout = "2006-01-02 15:04:05 -0700 MST"

	maxListBytes = 1 << 20
	maxHintBytes = 200 // docker's first error line, as shown in an error
)

// sweepGrace is how old a container that is not running must be before Sweep
// takes it for a leftover: older than any docker CLI that could still start it.
// Docker counts the age from the start of the create, before the files and the
// volume are there, so after a slow create a container is already old when it
// first shows, just before its CLI starts it. A job's CLI ends with the job.
var sweepGrace = DefaultLimits().JobTime + 10*time.Minute

// dockerWaitDelay is how long the last output may take to be read after the
// docker CLI has ended. The import hashes and writes while it reads, so it gets
// longer than a step box's reader. A variable for the tests.
var dockerWaitDelay = 30 * time.Second

var (
	// dockerEnvNames is all the docker CLI gets of the server's environment:
	// what it needs to find its programs, its config and its daemon.
	dockerEnvNames = []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG",
		"DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "XDG_RUNTIME_DIR"}

	toolEnvRE = regexp.MustCompile(`^CULIBOX_TOOL_[A-Z0-9][A-Z0-9_]*$`)
	imageIDRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Exec runs one docker CLI call. argv starts with the binary. env is the CLI's
// whole environment, not an addition to this process's own.
type Exec func(ctx context.Context, argv []string, env []string, stdin io.Reader, stdout, stderr io.Writer) error

// DockerExec is the Exec CuliBox runs with. The end of ctx kills the CLI only:
// a container it started runs on until it is removed by name. The error is then
// "signal: killed" and not the context's, so a caller that wants to know whether
// a job was cancelled or ran out of time asks ctx.Err().
func DockerExec(ctx context.Context, argv []string, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// Never nil: os/exec reads a nil Env as "this process's own".
	cmd.Env = append([]string{}, env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.WaitDelay = dockerWaitDelay
	// exec.ErrWaitDelay stays an error, unlike in a step box: the output is the
	// tool itself, and a cut one must not pass for a whole one.
	return cmd.Run()
}

// dockerCLI is how this package reaches docker: the binary, the global flags
// that name the daemon, and the Exec that runs it.
type dockerCLI struct {
	bin  string
	args []string
	exec Exec
}

// run is one docker call. toolEnv (NAME=VALUE) joins the CLI's environment.
func (d dockerCLI) run(ctx context.Context, args, toolEnv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	argv := slices.Concat([]string{d.bin}, d.args, args)
	return d.exec(ctx, argv, append(dockerEnv(), toolEnv...), stdin, stdout, stderr)
}

// output is one short docker call: its stdout, which may be at most limit bytes.
// Docker's first error line goes into the error, or a failure says nothing.
func (d dockerCLI) output(ctx context.Context, args []string, limit int) ([]byte, error) {
	out, hint := &cappedOutput{max: limit}, &cappedOutput{max: maxHintBytes}
	if err := d.run(ctx, args, nil, nil, out, hint); err != nil {
		line, _, _ := bytes.Cut(bytes.TrimSpace(hint.b), []byte("\n"))
		if len(line) == 0 {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %q", err, line)
	}
	if out.cut {
		return nil, fmt.Errorf("docker answered more than %d bytes", limit)
	}
	return out.b, nil
}

// cappedOutput keeps the first max bytes and drops the rest, so what writes to
// it never blocks and never fills the memory.
type cappedOutput struct {
	max int
	b   []byte
	cut bool
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	keep := min(len(p), w.max-len(w.b))
	w.b = append(w.b, p[:keep]...)
	w.cut = w.cut || keep < len(p)
	return len(p), nil
}

// dockerEnv is the docker CLI's environment, built from nothing. The CLI needs
// no credential, token or proxy of the server, so it is not given one.
func dockerEnv() []string {
	var env []string
	for _, n := range dockerEnvNames {
		if v, ok := os.LookupEnv(n); ok {
			env = append(env, n+"="+v)
		}
	}
	return env
}

// containerName is the name of a job's container.
func containerName(job string) string { return containerPrefix + job }

// identityArgs is a container's name and labels: what BootCleanup and Sweep find
// it by.
func identityArgs(name, job, instance string) []string {
	return []string{"--name", name,
		"--label", labelInstall + "=" + job,
		"--label", labelInstallInstance + "=" + instance}
}

// installHardening is what every container of this package gets: the hardening
// of a session box, with an install's own caps, and empty proxy variables.
//
// The docker CLI puts the "proxies" of its config.json into the environment of
// every container it runs, and such an address can hold a password. It leaves
// out a name the command line sets, and looks at the upper and the lower case
// name apart (docker/cli, configfile.ParseProxyConfig), so both are set, to
// nothing.
func installHardening() []string {
	lim := DefaultLimits()
	args := box.HardeningArgs(box.Hardening{PidsLimit: lim.PidsLimit, TmpSize: lim.TmpSize, Memory: lim.Memory})
	for _, n := range []string{"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "ALL_PROXY", "NO_PROXY"} {
		args = append(args, "-e", n+"=", "-e", strings.ToLower(n)+"=")
	}
	return args
}

// installArgs is the `docker run` of one install, without the global docker
// flags. The script's inputs go in by name: ps shows argv to every user of the
// host. There is no bind mount. The one mount is a volume with no name, which
// --rm deletes with the container.
func installArgs(name, job, instance, imageID, script string, envNames []string) []string {
	// --log-driver none: the tool comes out on stdout, and docker would keep a
	// second copy of it on the host's disk.
	args := []string{"run", "--rm", "-i", "--init", "--pull=never", "--log-driver", "none"}
	args = append(args, identityArgs(name, job, instance)...)
	args = append(args, "--network", "none")
	args = append(args, installHardening()...)
	args = append(args, "--mount", "type=volume,dst="+workVolume)
	for _, n := range envNames {
		args = append(args, "-e", n)
	}
	return append(args, "--entrypoint", "sh", imageID, "-c", script)
}

// runInstall runs script in a job's container, from the exact image. env holds
// the script's inputs as NAME=VALUE, CULIBOX_TOOL_* names only: any other name
// could steer the docker CLI or carry something of the server's in. When it
// fails or ctx ends, the caller removes the container, with the same ctx.
func (d dockerCLI) runInstall(ctx context.Context, job, instance, imageID, script string, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if !ValidName(job) {
		return fmt.Errorf("toolstore: bad job id %q", job)
	}
	if !imageIDRE.MatchString(imageID) {
		return fmt.Errorf("toolstore: %q is not an image ID", imageID)
	}
	var names []string
	for _, kv := range env {
		n, _, ok := strings.Cut(kv, "=")
		if !ok || !toolEnvRE.MatchString(n) {
			return errors.New("toolstore: an install input is not CULIBOX_TOOL_<NAME>=<value>")
		}
		names = append(names, n)
	}
	args := installArgs(containerName(job), job, instance, imageID, script, names)
	return d.run(ctx, args, env, stdin, stdout, stderr)
}

// removeContainer removes a container by name, with its volume. ctx is the job's,
// and the removal runs on a context of its own, because the job's has often
// ended. That it has ended also says the docker CLI was killed, maybe while it
// was creating the container: docker then finishes on its own, and the container
// is there only after a first rm has found nothing. So "no such container" means
// "not yet" for a few seconds. A CLI that ended by itself leaves nothing to wait
// for.
func (d dockerCLI) removeContainer(ctx context.Context, name string) error {
	killed := ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTime)
	defer cancel()
	for end := time.Now().Add(lateTime); ; time.Sleep(latePause) {
		found, err := d.remove(ctx, "-f", "-v", name)
		if err != nil || found || !killed || time.Now().After(end) {
			return err
		}
	}
}

// remove is one docker rm; the last of args is the container's name. found is
// false when docker has no such container, which is not an error.
func (d dockerCLI) remove(ctx context.Context, args ...string) (found bool, err error) {
	name := args[len(args)-1]
	out, err := d.output(ctx, append([]string{"rm"}, args...), maxListBytes)
	switch {
	case err == nil:
		// With -f docker exits 0 for a container it does not have, too. Only the
		// name of one it removed is on stdout.
		return slices.Contains(strings.Split(string(out), "\n"), name), nil
	case strings.Contains(err.Error(), "is already in progress"): // --rm was first
		return true, nil
	case strings.Contains(err.Error(), "No such container"):
		return false, nil
	}
	return false, fmt.Errorf("toolstore: removing %s: %w", name, err)
}

// list is docker ps -a over this package's containers, one line each.
func (d dockerCLI) list(ctx context.Context, format string, filters ...string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	args := []string{"ps", "-a", "--no-trunc", "--filter", "label=" + labelInstall}
	for _, f := range filters {
		args = append(args, "--filter", f)
	}
	out, err := d.output(ctx, append(args, "--format", format), maxListBytes)
	if err != nil {
		return nil, fmt.Errorf("toolstore: listing install containers: %w", err)
	}
	return strings.Split(string(out), "\n"), nil
}

// BootCleanup removes the containers a CuliBox that stopped mid-install left
// behind, running or not. jobs are the ids with a folder in this data root's
// tools/tmp, and only their containers go: DEV and PROD can share one docker
// daemon and one instance name, so a label does not say whose container it is.
// Those folders are all that says it, so ClearTmp must not run when this
// returned an error. No jobs, no docker call.
func (d dockerCLI) BootCleanup(ctx context.Context, jobs []string) error {
	if len(jobs) == 0 {
		return nil
	}
	there, err := d.list(ctx, "{{.Names}}")
	if err != nil {
		return err
	}
	var errs []error
	for _, job := range jobs {
		if name := containerName(job); slices.Contains(there, name) {
			errs = append(errs, d.removeContainer(ctx, name))
		}
	}
	return errors.Join(errs...)
}

// Sweep removes this instance's containers that are not running and are older
// than sweepGrace: --rm removes one that ran, so these never started (their
// docker CLI was killed while it created them) or could not be removed. Call it
// at boot and before a job. Another instance's are never touched. Where two
// CuliBoxes share an instance name, the state and the age are what keep it off
// the other's work: the CLI that could start a container that old has ended.
func (d dockerCLI) Sweep(ctx context.Context, instance string, now time.Time) error {
	rows, err := d.list(ctx, "{{.Names}}\t{{.State}}\t{{.CreatedAt}}\t{{.Label \""+labelInstallInstance+"\"}}",
		"label="+labelInstallInstance+"="+instance)
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range rows {
		f := strings.Split(row, "\t")
		if len(f) != 4 || !strings.HasPrefix(f[0], containerPrefix) || f[3] != instance ||
			!slices.Contains([]string{"created", "exited", "dead"}, f[1]) {
			continue
		}
		created, err := time.Parse(createdLayout, f[2])
		if err != nil || now.Sub(created) < sweepGrace {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, removeTime)
		// Without -f: docker refuses one that has started since the listing.
		_, err = d.remove(rctx, "-v", f[0])
		cancel()
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
