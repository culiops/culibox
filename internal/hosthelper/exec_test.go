package hosthelper

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
)

type execCall struct {
	path      string
	argv, env []string
}

// execWith runs ExecWith with an exec that records its calls and answers them
// with fails, in turn, then with success.
func execWith(environ []string, names []string, toks []Token, argv []string, fails ...error) (code int, stderr string, calls []execCall) {
	var errb strings.Builder
	code = ExecWith("culibox env: ", names, toks, argv, IO{Stderr: &errb, Environ: environ}, func(path string, argv, env []string) error {
		calls = append(calls, execCall{path, argv, env})
		if len(calls) <= len(fails) {
			return fails[len(calls)-1]
		}
		return nil
	})
	return code, errb.String(), calls
}

func program(t *testing.T) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "prog")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

// The kernel passes an env on as it is, doubles and all, and C's getenv takes the
// first: what a token sets must be there once, with the token's value. The program
// is looked up on the PATH of that env.
func TestExecWithGivesTheCommandOneOfEachVariable(t *testing.T) {
	dir, path := program(t)
	environ := []string{"PATH=/nowhere", "K=old", "OTHER=1", "K=older", "BASE=old-base"}
	toks := []Token{{Value: "new value\n", Env: []string{"K"}, ConfigEnv: map[string]string{"BASE": "new-base", "PATH": dir}}}
	code, stderr, calls := execWith(environ, []string{"a"}, toks, []string{"prog", "-v", "--"})
	if code != 0 || stderr != "" || len(calls) != 1 {
		t.Fatalf("code %d, stderr %q, %d calls", code, stderr, len(calls))
	}
	if got := calls[0]; got.path != path || !reflect.DeepEqual(got.argv, []string{"prog", "-v", "--"}) {
		t.Errorf("path %q argv %q", got.path, got.argv)
	}
	got := slices.Sorted(slices.Values(calls[0].env))
	if want := []string{"BASE=new-base", "K=new value\n", "OTHER=1", "PATH=" + dir}; !reflect.DeepEqual(got, want) {
		t.Errorf("env %q, want %q", got, want)
	}
}

func TestExecWithReturnsOnlyWithAReason(t *testing.T) {
	dir, path := program(t)
	environ := []string{"PATH=" + dir}
	tok := Token{Value: "v", Env: []string{"K"}}

	code, stderr, calls := execWith(environ, []string{"a", "b"}, []Token{tok, tok}, []string{"prog"})
	if code != 1 || stderr != "culibox env: a and b both set K; name one\n" || len(calls) != 0 {
		t.Errorf("two on one variable: code %d, stderr %q, %d calls", code, stderr, len(calls))
	}
	code, stderr, calls = execWith(environ, []string{"a"}, []Token{tok}, []string{"no-such"})
	if code != 127 || stderr != "culibox env: cannot run no-such (spawn no-such ENOENT)\n" || len(calls) != 0 {
		t.Errorf("not found: code %d, stderr %q, %d calls", code, stderr, len(calls))
	}
	code, stderr, calls = execWith(environ, []string{"a"}, []Token{tok}, []string{"prog"}, syscall.EACCES)
	if code != 127 || stderr != "culibox env: cannot run prog (spawn prog EACCES)\n" || len(calls) != 1 {
		t.Errorf("refused by the kernel: code %d, stderr %q, %d calls", code, stderr, len(calls))
	}
	// A script with no #! line is run by sh, as execvp does.
	code, stderr, calls = execWith(environ, []string{"a"}, []Token{tok}, []string{"prog", "x"}, syscall.ENOEXEC)
	if code != 0 || stderr != "" || len(calls) != 2 {
		t.Fatalf("no #!: code %d, stderr %q, %d calls", code, stderr, len(calls))
	}
	if got := calls[1]; got.path != "/bin/sh" || !reflect.DeepEqual(got.argv, []string{"/bin/sh", path, "x"}) || !reflect.DeepEqual(got.env, calls[0].env) {
		t.Errorf("by sh: path %q argv %q env %q", got.path, got.argv, got.env)
	}
}
