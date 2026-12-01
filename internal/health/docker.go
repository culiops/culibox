package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/box"
)

// Docker runs one docker CLI command and returns its stdout. box.CLIClient
// satisfies it and carries the global args (macOS pins --host and --config), so
// every health call reaches the daemon a box would. Callers pass only fixed
// argv: no text from a request or a session ever reaches docker.
type Docker interface {
	Stdout(ctx context.Context, args []string) (string, error)
}

// Docker call timeouts (spec 4.1, 5.3): `docker system df` is the slow one.
const (
	dockerInfoTimeout  = 5 * time.Second
	dockerDFTimeout    = 20 * time.Second
	dockerOtherTimeout = 10 * time.Second
)

// DockerStorage.Scope values.
const (
	ScopeMachine = "machine"
	ScopeCuliBox = "culibox"
)

// Fixed reasons (never docker's own error text, which can carry paths).
const (
	unavailDockerDesk   = "Docker Desktop: its disk is inside its own VM"
	unavailDockerRemote = "remote docker daemon"
	unavailDockerNoRoot = "docker's data folder is not on this machine"
	unavailDockerSilent = "docker did not answer"
)

// DockerRootDir is where the docker daemon keeps its data, when that folder is
// on this machine. Otherwise path is "" and unavailable says why (fixed text).
// The signals are those of doctor's docker-host check: Docker Desktop (its disk
// is inside its VM), a non-unix endpoint (a remote daemon), then `docker info`'s
// DockerRootDir, which must be a directory here.
func DockerRootDir(ctx context.Context, d Docker, view func(context.Context) (box.DaemonView, error)) (path, unavailable string) {
	vctx, cancel := context.WithTimeout(ctx, dockerInfoTimeout)
	v, err := view(vctx)
	cancel()
	if err != nil {
		return "", unavailDockerSilent
	}
	if strings.Contains(strings.ToLower(v.OperatingSystem), "docker desktop") || strings.EqualFold(v.Name, "docker-desktop") {
		return "", unavailDockerDesk
	}
	if remoteEndpoint(v.Endpoint) {
		return "", unavailDockerRemote
	}
	ictx, cancel := context.WithTimeout(ctx, dockerInfoTimeout)
	defer cancel()
	out, err := d.Stdout(ictx, []string{"info", "--format", "{{.DockerRootDir}}"})
	if err != nil {
		return "", unavailDockerSilent
	}
	p := strings.TrimSpace(out)
	if p == "" {
		return "", unavailDockerSilent
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		return "", unavailDockerNoRoot
	}
	return p, ""
}

// remoteEndpoint is true when the endpoint docker resolved is not a local unix
// socket. "" = could not be read: not called remote on a guess.
func remoteEndpoint(ep string) bool {
	ep = strings.TrimSpace(ep)
	if ep == "" {
		return false
	}
	if !strings.Contains(ep, "://") && strings.Contains(ep, ":") {
		ep = "tcp://" + ep // docker prints a scheme-less DOCKER_HOST as tcp://
	}
	u, err := url.Parse(ep)
	return err != nil || u.Scheme != "unix"
}

// MeasureDocker reads docker's disk use. `system df` is the machine-wide
// answer; on scope "machine" it adds the size of CuliBox's own images and box
// containers. Each call has its own timeout and a failure marks only its own
// part: `system df` failing sets Unavailable, the other two leave their
// pointer nil. The reasons are fixed text, never docker's error output.
func MeasureDocker(ctx context.Context, d Docker, instance, scope string) *DockerStorage {
	start := time.Now()
	ds := &DockerStorage{At: start, Scope: scope}

	out, err := dockerCall(ctx, d, dockerDFTimeout, "system", "df", "--format", "{{json .}}")
	if err == nil {
		ds.Images, ds.Containers, ds.Volumes, ds.BuildCache, err = parseSystemDF(out)
	}
	if err != nil {
		ds.Unavailable = dockerFailReason(ctx, err)
	}

	if scope == ScopeMachine {
		if out, err := dockerCall(ctx, d, dockerOtherTimeout, "image", "ls",
			"--filter", "label="+boximage.LabelHash, "--format", "{{.ID}} {{.Size}}"); err == nil {
			if n, ok := sumImages(out); ok {
				ds.CuliBoxImages = &n
			}
		}
		if out, err := dockerCall(ctx, d, dockerOtherTimeout, "ps", "-a", "--size",
			"--filter", "label="+box.LabelInstance+"="+instance, "--format", "{{.Size}}"); err == nil {
			if n, ok := sumContainerSizes(out); ok {
				ds.BoxContainers = &n
			}
		}
	}
	ds.TookMS = time.Since(start).Milliseconds()
	return ds
}

func dockerCall(ctx context.Context, d Docker, timeout time.Duration, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return d.Stdout(cctx, args)
}

func dockerFailReason(ctx context.Context, err error) string {
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return "docker took too long to answer"
	}
	return unavailDockerSilent
}

// parseDockerSize reads a size as docker's CLI prints it (go-units, decimal:
// 1 kB = 1000 B, 1 GB = 1e9 B), so the numbers match `docker system df`. The
// number may be in exponent form ("1e+03MB").
func parseDockerSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	// go-units prints %.3g, so a size in [999.5, 1000) of a unit is "1e+03MB".
	if i > 0 && i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && s[j] >= '0' && s[j] <= '9' {
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			i = j
		}
	}
	num, unit := s[:i], strings.TrimSpace(s[i:])
	mult := map[string]float64{
		"B": 1, "kB": 1e3, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "PB": 1e15,
	}[unit]
	f, err := strconv.ParseFloat(num, 64)
	if num == "" || err != nil || mult == 0 {
		return 0, fmt.Errorf("not a docker size: %q", s)
	}
	return int64(math.Round(f * mult)), nil
}

// parseSystemDF reads `docker system df --format '{{json .}}'`: one JSON object
// per line with Type, Size and Reclaimable ("14.5GB (66%)"). All four types
// must be present: a missing one is an error, never a zero.
func parseSystemDF(out string) (images, containers, volumes, cache DockerUse, err error) {
	var seen [4]bool
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row struct{ Type, Size, Reclaimable string }
		if err = json.Unmarshal([]byte(line), &row); err != nil {
			return images, containers, volumes, cache, fmt.Errorf("docker system df: %w", err)
		}
		var use DockerUse
		if use.Bytes, err = parseDockerSize(row.Size); err != nil {
			return images, containers, volumes, cache, err
		}
		recl, _, _ := strings.Cut(strings.TrimSpace(row.Reclaimable), " ")
		if use.Reclaimable, err = parseDockerSize(recl); err != nil {
			return images, containers, volumes, cache, err
		}
		switch row.Type {
		case "Images":
			images, seen[0] = use, true
		case "Containers":
			containers, seen[1] = use, true
		case "Local Volumes":
			volumes, seen[2] = use, true
		case "Build Cache":
			cache, seen[3] = use, true
		}
	}
	for _, ok := range seen {
		if !ok {
			return images, containers, volumes, cache, errors.New("docker system df: a row is missing")
		}
	}
	return images, containers, volumes, cache, nil
}

// sumImages totals `image ls --format "{{.ID}} {{.Size}}"`, once per image ID
// (an image with two tags lists twice). ok is false when any non-empty line is
// not "<id> <size>": the total would be silently low, so the caller reports it
// as unavailable instead.
func sumImages(out string) (total int64, ok bool) {
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		id, size, found := strings.Cut(line, " ")
		if !found || id == "" {
			return 0, false
		}
		n, err := parseDockerSize(size)
		if err != nil {
			return 0, false
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		total += n
	}
	return total, true
}

// sumContainerSizes totals `ps -a --size --format {{.Size}}`: each line is
// "12.3MB (virtual 4.5GB)", of which the first number is the container's own
// writable layer (the virtual part counts the shared image again). ok is false
// when any non-empty line does not start with a size.
func sumContainerSizes(out string) (total int64, ok bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		first, _, _ := strings.Cut(line, " ")
		n, err := parseDockerSize(first)
		if err != nil {
			return 0, false
		}
		total += n
	}
	return total, true
}
