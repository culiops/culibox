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

// A file that does not start does not end the search: the next one on the PATH is
// tried, as execvp does.
func TestExecWithGoesOnToTheNextFile(t *testing.T) {
	dir1, path1 := program(t)
	dir2, path2 := program(t)
	environ := []string{"PATH=" + dir1 + ":/nowhere:" + dir2}
	for _, c := range []struct {
		fails  []error
		paths  []string
		code   int
		stderr string
	}{
		{[]error{syscall.ENOENT}, []string{path1, path2}, 0, ""},
		{[]error{syscall.ENOTDIR}, []string{path1, path2}, 0, ""},
		{[]error{syscall.EACCES}, []string{path1, path2}, 0, ""},
		{[]error{syscall.ENOENT, syscall.ENOEXEC}, []string{path1, path2, "/bin/sh"}, 0, ""},
		{[]error{syscall.ENOEXEC}, []string{path1, "/bin/sh"}, 0, ""},
		{[]error{syscall.ENOENT, syscall.ENOENT}, []string{path1, path2}, 127, "ENOENT"},
		{[]error{syscall.EACCES, syscall.ENOENT}, []string{path1, path2}, 127, "EACCES"},
		{[]error{syscall.ENOTDIR, syscall.ENOENT}, []string{path1, path2}, 127, "ENOTDIR"},
		{[]error{syscall.E2BIG}, []string{path1}, 127, "E2BIG"}, // no other file would do better
	} {
		if c.stderr != "" {
			c.stderr = "culibox env: cannot run prog (spawn prog " + c.stderr + ")\n"
		}
		code, stderr, calls := execWith(environ, nil, nil, []string{"prog"}, c.fails...)
		var paths []string
		for _, call := range calls {
			paths = append(paths, call.path)
		}
		if code != c.code || stderr != c.stderr || !slices.Equal(paths, c.paths) {
			t.Errorf("%v: code %d, stderr %q, tried %q", c.fails, code, stderr, paths)
		}
	}
	// A path is run as it is, or not at all.
	code, stderr, calls := execWith(environ, nil, nil, []string{path1}, syscall.ENOENT)
	if want := "culibox env: cannot run " + path1 + " (spawn " + path1 + " ENOENT)\n"; code != 127 || stderr != want || len(calls) != 1 {
		t.Errorf("a path: code %d, stderr %q, %d calls", code, stderr, len(calls))
	}
}
