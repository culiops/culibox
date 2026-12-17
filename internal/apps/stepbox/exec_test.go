package stepbox_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// R6: the real runner is os/exec. Values reach the child through its env
// (names only ever in argv), stdin and stdout are wired through, and the exit
// status comes back as the exit code. /bin/sh stands in for docker.
func TestExecPassesEnvStdinAndExitCode(t *testing.T) {
	var out, errOut bytes.Buffer
	err := stepbox.Exec{Bin: "/bin/sh"}.Run(context.Background(),
		[]string{"-c", `printf '%s|' "$STEP_SECRET"; cat; echo oops >&2; exit 3`},
		[]string{"STEP_SECRET=v1"}, strings.NewReader("in"), &out, &errOut)
	var ec interface{ ExitCode() int }
	if !errors.As(err, &ec) || ec.ExitCode() != 3 {
		t.Fatalf("err = %v, want exit status 3", err)
	}
	if out.String() != "v1|in" || strings.TrimSpace(errOut.String()) != "oops" {
		t.Fatalf("stdout %q stderr %q", out.String(), errOut.String())
	}
}

// A cancelled context kills the client promptly.
func TestExecKilledOnContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := stepbox.Exec{Bin: "/bin/sh"}.Run(ctx, []string{"-c", "exec sleep 30"}, nil, nil, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}
