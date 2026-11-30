package boxvm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// ErrContextUnchecked wraps the error CheckUserDockerContext returns when the
// user's docker CLI could not be asked, so the answer is "unknown", not "fine".
var ErrContextUnchecked = errors.New("could not check your docker CLI's current context")

// CheckUserDockerContext fails if the USER's docker CLI (their env, their
// ~/.docker) points at agent-box's VM. colima's defaults would have switched
// it; StartArgs and autoActivate:false prevent that, and this proves it. When
// the CLI cannot be run the error wraps ErrContextUnchecked: callers that gate
// on it (setup) may proceed, but a report must not call that a pass.
func CheckUserDockerContext(ctx context.Context, dockerBin string) error {
	out, err := exec.CommandContext(ctx, dockerBin, "context", "show").Output()
	if err != nil {
		return fmt.Errorf("%w (docker context show: %v)", ErrContextUnchecked, err)
	}
	if strings.TrimSpace(string(out)) == "colima-"+Profile {
		return errors.New("your docker CLI's current context is CuliBox's box VM; run `docker context use default` (or your usual context)")
	}
	return nil
}

// MacOSMajor is the running macOS major version, or 0 when it cannot be read.
func MacOSMajor(ctx context.Context) int {
	out, err := exec.CommandContext(ctx, "/usr/bin/sw_vers", "-productVersion").Output()
	if err != nil {
		return 0
	}
	major, _, _ := strings.Cut(strings.TrimSpace(string(out)), ".")
	n, _ := strconv.Atoi(major)
	return n
}

// ColimaVersion parses `colima version` ("colima version 0.8.1 …"), "" when
// unknown. Colima runs with cfg's pinned environment, never the daemon's own:
// even a version query must not touch the user's ~/.colima. ctx should carry
// a deadline: `colima version` also asks lima.
func ColimaVersion(ctx context.Context, cfg Config) string {
	if cfg.Validate() != nil {
		return ""
	}
	cmd := exec.CommandContext(ctx, cfg.ColimaBin, "version")
	cmd.Env = cfg.Env(os.Environ())
	// colima uses COLIMA_HOME only when that folder exists; otherwise it
	// falls back to ~/.colima, creates it and asks the user's own VMs
	// (colima config/files.go, v0.8.1 to v0.10.3). Before the VM's folder
	// exists (a fresh init, a first box setup), ask from an empty folder of
	// the query's own instead.
	if _, err := os.Stat(cfg.ColimaHome()); err != nil {
		tmp, err := os.MkdirTemp("", "culibox-colima-version-")
		if err != nil {
			return ""
		}
		defer os.RemoveAll(tmp)
		for i, kv := range cmd.Env {
			if strings.HasPrefix(kv, "COLIMA_HOME=") {
				cmd.Env[i] = "COLIMA_HOME=" + tmp
			}
		}
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	f := strings.Fields(firstLine(string(out)))
	if len(f) >= 3 && f[0] == "colima" && f[1] == "version" {
		return strings.TrimPrefix(f[2], "v")
	}
	return ""
}

// MinColima is the oldest colima the box VM runs on (#368). colima 0.8.1
// through 0.10.1 add their own cache folder (~/Library/Caches/colima,
// read-only) to the VM whenever its mount list is not empty, and the folder
// check refuses that extra mount by design, so every boxed spawn would be
// refused. 0.10.2 stopped adding it (sourced: colima's
// environment/vm/lima/yaml.go across v0.8.1 to v0.10.3).
const MinColima = "0.10.2"

var minColima = [3]int{0, 10, 2}

// ColimaFloor reports whether colima version v is MinColima or newer. known is
// false when v is not a readable version ("" from a failed `colima version`
// included), so a caller can warn instead of passing it. A pre-release or
// build suffix (-rc1, +meta) is ignored.
func ColimaFloor(v string) (ok, known bool) {
	n, known := parseVersion(v)
	if !known {
		return false, false
	}
	for i := range n {
		if n[i] != minColima[i] {
			return n[i] > minColima[i], true
		}
	}
	return true, true
}

// parseVersion reads "major.minor[.patch]" with an optional leading v; a
// missing patch is 0.
func parseVersion(v string) ([3]int, bool) {
	var n [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return n, false
	}
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 {
			return n, false
		}
		n[i] = x
	}
	return n, true
}
