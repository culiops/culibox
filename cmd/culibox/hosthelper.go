package main

import (
	"os"

	"github.com/culiops/culibox/internal/hosthelper"
)

// hostHelper runs one credential helper of a Host session, for the shims in the
// session's folder (broker.Hooks.HostFor): host-helper <kind> [args...]. handled
// is false for every other command line.
//
// main asks it first, before the arguments are parsed, a data root is moved or a
// config is read: none of that may break or slow down a session that is running.
// It is in no usage text, because nobody types it.
func hostHelper(argv []string) (code int, handled bool) {
	if len(argv) == 0 || argv[0] != "host-helper" {
		return 0, false
	}
	kind, args := "", argv[1:]
	if len(args) > 0 {
		kind, args = args[0], args[1:]
	}
	return hosthelper.Main(kind, args, hosthelper.IO{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ()}), true
}
