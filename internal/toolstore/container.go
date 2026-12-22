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

	removeTime = 30 * time.Second // one docker rm
	listTime   = 60 * time.Second // the listing at boot

	maxListBytes = 1 << 20
	maxHintBytes = 200 // docker's first error line, as shown in an error

	// dockerWaitDelay is how long the last output may take to be read after the
	// docker CLI has ended. The import hashes and writes while it reads, so it
	// gets longer than a step box's reader.
	dockerWaitDelay = 30 * time.Second
)

var (
	// dockerEnvNames is all the docker CLI gets of the server's environment:
	// what it needs to find its programs, its config and its daemon.
	dockerEnvNames = []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "XDG_RUNTIME_DIR"}

	toolEnvRE = regexp.MustCompile(`^CULIBOX_TOOL_[A-Z0-9][A-Z0-9_]*$`)
	imageIDRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Exec runs one docker CLI call. argv starts with the binary. env is the CLI's
// whole environment, not an addition to this process's own.
type Exec func(ctx context.Context, argv []string, env []string, stdin io.Reader, stdout, stderr io.Writer) error

// DockerExec is the Exec CuliBox runs with. The end of ctx kills the CLI only:
// a container it started runs on until it is removed by name.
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
	args := []string{"run", "--rm", "-i", "--init", "--pull=never", "--log-driver", "none",
		"--name", name,
		"--label", labelInstall + "=" + job,
		"--label", labelInstallInstance + "=" + instance,
		"--network", "none"}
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
// fails or ctx ends, the caller removes the container.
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

// removeContainer removes a container by name, with its volume. It runs on a
// context of its own: the job's has often ended, which is why it is called.
func (d dockerCLI) removeContainer(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTime)
	defer cancel()
	if _, err := d.output(ctx, []string{"rm", "-f", "-v", name}, maxListBytes); err != nil {
		return fmt.Errorf("toolstore: removing %s: %w", name, err)
	}
	return nil
}

// BootCleanup removes the containers a CuliBox that stopped mid-install left
// behind. jobs are the ids with a folder in this data root's tools/tmp, and only
// their containers go: DEV and PROD can share one docker daemon and one instance
// name, so a label alone does not say whose container it is. Call it before
// ClearTmp, which deletes those folders. No jobs, no docker call.
func (d dockerCLI) BootCleanup(ctx context.Context, instance string, jobs []string) error {
	if len(jobs) == 0 {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	out, err := d.output(lctx, []string{"ps", "-a", "--no-trunc",
		"--filter", "label=" + labelInstall,
		"--filter", "label=" + labelInstallInstance + "=" + instance,
		"--format", "{{.Names}}"}, maxListBytes)
	if err != nil {
		return fmt.Errorf("toolstore: listing install containers: %w", err)
	}
	there := strings.Split(string(out), "\n")
	var errs []error
	for _, job := range jobs {
		if name := containerName(job); slices.Contains(there, name) {
			errs = append(errs, d.removeContainer(ctx, name))
		}
	}
	return errors.Join(errs...)
}
