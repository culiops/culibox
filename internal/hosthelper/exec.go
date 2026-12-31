package hosthelper

import (
	"fmt"
	"slices"
	"strings"
)

// ExecWith is RunWith for a caller with nothing left to do: this process becomes
// argv, so its signals, job control, terminal and exit status are the command's
// own. A parent that stayed would take over a SIGHUP ignored by nohup, and would
// forward a Ctrl-C that the terminal has already given the command.
//
// Of the signals ignored on entry only SIGHUP, SIGINT and the terminal-stop ones
// (TSTP, TTIN, TTOU) stay ignored in the command. The Go runtime takes over the
// others (TERM, QUIT, PIPE, USR1), so they are back to their default there.
//
// The command keeps this process's folder and open files: io's Dir and streams
// are not used. exec is syscall.Exec; it, and so ExecWith, returns only when the
// command did not start: 1 when two tokens set one variable, 127 when it cannot
// run.
func ExecWith(prefix string, names []string, toks []Token, argv []string, io IO, exec func(path string, argv, env []string) error) int {
	environ, ok := withTokens(prefix, names, toks, io)
	if !ok {
		return 1
	}
	environ = lastOfEach(environ)
	err := startOnPath(argv, environ, "", func(file string, argv []string) error {
		return exec(file, argv, environ)
	})
	if err == nil {
		return 0 // a test's exec; the real one does not come back
	}
	fmt.Fprintf(io.Stderr, "%scannot run %s (%s)\n", prefix, argv[0], err)
	return 127
}

// lastOfEach keeps the last entry of each variable, as os/exec does for a child.
// The kernel passes doubles on, and C's getenv takes the first: an old key in the
// caller's env would win over the token's.
func lastOfEach(environ []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(environ))
	for _, kv := range slices.Backward(environ) {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, kv)
	}
	slices.Reverse(out)
	return out
}
