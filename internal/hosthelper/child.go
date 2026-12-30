package hosthelper

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// childEnv is environ for exec.Cmd, where nil would mean this process's own env.
func childEnv(environ []string) []string {
	return append([]string{}, environ...)
}

// startOnPath looks for argv[0] the way execvp does and starts it, by calling
// start with a file and its argv. A name with no slash is looked up on environ's
// PATH (exec.LookPath reads this process's PATH, and a token's variables may set
// another), as seen from dir, the child's folder. A file that is not there, may
// not be run or does not start (its interpreter is gone) does not end the search:
// the next one is tried, so a stale tool early on the PATH does not hide a good
// one. A file the kernel does not know how to run (a script with no #! line) is
// run by sh.
//
// It is not execvp to the letter. Only ENOENT, ENOTDIR and EACCES from a start go
// on to the next file; glibc also goes on after some errors of network disks.
//
// When nothing starts, the error is in the scripts' words: "spawn NAME EACCES"
// when any file was refused, else why the first one did not start, else ENOENT.
func startOnPath(argv, environ []string, dir string, start func(file string, argv []string) error) error {
	name := argv[0]
	try := func(file string) error {
		err := start(file, argv)
		if errors.Is(err, syscall.ENOEXEC) {
			err = start("/bin/sh", append([]string{"/bin/sh", file}, argv[1:]...))
		}
		return err
	}
	if strings.Contains(name, "/") {
		return spawnError(name, try(name))
	}
	path, ok := lookupEnv(environ, "PATH")
	if !ok {
		path = "/bin:/usr/bin"
	}
	denied := false
	var first error // why the first file that did not start did not
	for _, d := range strings.Split(path, ":") {
		if d == "" {
			d = "."
		}
		file := d + "/" + name // not filepath.Join: "./x" must keep its slash
		// Looked at first, so that a start (a fork) is not spent on every folder.
		fi, err := os.Stat(at(dir, file))
		if err != nil {
			denied = denied || errors.Is(err, syscall.EACCES)
			continue
		}
		if fi.IsDir() || unix.Access(at(dir, file), unix.X_OK) != nil {
			denied = true
			continue
		}
		switch err := try(file); {
		case errors.Is(err, syscall.EACCES):
			denied = true
		case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ENOTDIR):
			if first == nil {
				first = err
			}
		default: // it started, or no other file would do better (too long a list, say)
			return spawnError(name, err)
		}
	}
	switch {
	case denied:
		return spawnError(name, syscall.EACCES)
	case first != nil:
		return spawnError(name, first)
	}
	return spawnError(name, syscall.ENOENT)
}

// spawnError is err in the scripts' words when it is one of the system's.
func spawnError(name string, err error) error {
	var no syscall.Errno
	if errors.As(err, &no) && unix.ErrnoName(no) != "" {
		return errors.New("spawn " + name + " " + unix.ErrnoName(no))
	}
	return err
}

// run runs argv in place of this helper: same streams, sigs forwarded. It returns
// the child's exit code, 128+n when signal n ended it. An error means it could
// not run, and the code is then 127.
func run(argv, environ []string, std IO, sigs ...os.Signal) (int, error) {
	// Before the start: the child can run, and be signalled, before Start returns,
	// and a signal nobody catches would end this process and leave the child. An
	// uncaught SIGQUIT would also print a dump of Go's goroutines.
	caught := make(chan os.Signal, 8)
	for _, sig := range sigs {
		// One that was ignored on entry (nohup, a job in the background of a script)
		// stays so, here and in the child: catching it would give the child the
		// default, and it would die of it. Of those forwarded here that holds for
		// SIGHUP and SIGINT. The Go runtime takes over SIGQUIT and SIGTERM before
		// this can see that they were ignored, so those two reach the child anyway.
		if !signal.Ignored(sig) {
			signal.Notify(caught, sig)
		}
	}
	defer signal.Stop(caught)

	var cmd *exec.Cmd
	err := startOnPath(argv, environ, std.Dir, func(file string, argv []string) error {
		cmd = &exec.Cmd{Path: file, Args: argv, Env: childEnv(environ), Dir: std.Dir,
			Stdin: std.Stdin, Stdout: std.Stdout, Stderr: std.Stderr}
		return cmd.Start()
	})
	if err != nil {
		return 127, err
	}
	ended := make(chan struct{})
	defer close(ended)
	go func() {
		for {
			select {
			case s := <-caught:
				_ = cmd.Process.Signal(s) // it may have just ended
			case <-ended:
				return
			}
		}
	}()
	err = cmd.Wait()
	if cmd.ProcessState == nil {
		return 127, err // the wait itself failed
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return cmd.ProcessState.ExitCode(), nil
}
