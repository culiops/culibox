package stepbox_test

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// call is one docker call the fake saw: argv (after the binary), the env
// given to the docker CLI, what stdin carried, and whether ctx was already
// done when the call started.
type call struct {
	args     []string
	env      []string
	stdin    string
	ctxErr   error
	deadline time.Time // zero = none
}

// exitErr is what the docker CLI's exit status looks like to the runner.
type exitErr struct{ code int }

func (e exitErr) Error() string { return "exit status" }
func (e exitErr) ExitCode() int { return e.code }

// fakeDocker records every call. run serves `docker run`, ps serves
// `docker ps`, rm serves `docker rm -f <name>` (nil = success).
type fakeDocker struct {
	mu    sync.Mutex
	calls []call
	run   func(ctx context.Context, stdout io.Writer) error
	// stderr, when set, is what `docker run` writes to its stderr before run.
	stderr func(w io.Writer)
	ps     string
	rm     func(name string) error
}

func (f *fakeDocker) Run(ctx context.Context, args, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	c := call{args: append([]string(nil), args...), env: append([]string(nil), env...), ctxErr: ctx.Err()}
	c.deadline, _ = ctx.Deadline()
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		c.stdin = string(b)
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	switch sub(args) {
	case "run":
		if f.stderr != nil {
			f.stderr(stderr)
		}
		if f.run != nil {
			return f.run(ctx, stdout)
		}
	case "ps":
		_, _ = io.WriteString(stdout, f.ps)
	case "rm":
		if f.rm != nil {
			return f.rm(args[len(args)-1])
		}
	}
	return nil
}

func (f *fakeDocker) all() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

// byCmd is every call whose subcommand is cmd.
func (f *fakeDocker) byCmd(cmd string) []call {
	var out []call
	for _, c := range f.all() {
		if sub(c.args) == cmd {
			out = append(out, c)
		}
	}
	return out
}

// sub is the docker subcommand: the first of run, rm, ps in args (global flags
// such as --context come before it).
func sub(args []string) string {
	for _, a := range args {
		switch a {
		case "run", "rm", "ps":
			return a
		}
	}
	return ""
}

const (
	testNet = "agent-box-egress-test"
	runID   = "0123456789abcdef"
	appInst = "fedcba9876543210"
)

func newRunner(t *testing.T, f *fakeDocker, edit func(*stepbox.Options)) (*stepbox.Runner, string) {
	t.Helper()
	data := t.TempDir()
	o := stepbox.Options{
		Docker:   f,
		Image:    "culiops/agent-box:base",
		Instance: "TEST",
		DataDir:  data,
		Now:      time.Now,
	}
	if edit != nil {
		edit(&o)
	}
	r, err := stepbox.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return r, data
}

// pairValues is every value that follows flag in args.
func pairValues(args []string, flag string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			out = append(out, args[i+1])
		}
	}
	return out
}

func has(args []string, s string) bool {
	for _, a := range args {
		if a == s {
			return true
		}
	}
	return false
}

func containsRun(got, want []string) bool {
	for i := 0; i+len(want) <= len(got); i++ {
		if strings.Join(got[i:i+len(want)], "\x00") == strings.Join(want, "\x00") {
			return true
		}
	}
	return false
}
