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

// find is the file execvp would run for name with environ's PATH. (exec.LookPath
// reads this process's PATH, and a token's variables may set another.) The path
// is as seen from dir, the child's folder. The error is a syscall.Errno.
func find(name string, environ []string, dir string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	path, ok := lookupEnv(environ, "PATH")
	if !ok {
		path = "/bin:/usr/bin"
	}
	why := syscall.ENOENT
	for _, d := range strings.Split(path, ":") {
		if d == "" {
			d = "."
		}
		p := d + "/" + name // not filepath.Join: "./x" must keep its slash
		fi, err := os.Stat(at(dir, p))
		if errors.Is(err, syscall.EACCES) {
			why = syscall.EACCES
		}
		if err != nil {
			continue
		}
		if fi.IsDir() || unix.Access(at(dir, p), unix.X_OK) != nil {
			why = syscall.EACCES
			continue
		}
		return p, nil
	}
	return "", why
}

// start starts argv the way execvp does: found on environ's PATH, and a file the
// kernel does not know how to run (a script with no #! line) is run by sh.
func start(argv, environ []string, std IO) (*exec.Cmd, error) {
	file, err := find(argv[0], environ, std.Dir)
	if err != nil {
		return nil, err
	}
	try := func(file string, args []string) (*exec.Cmd, error) {
		cmd := &exec.Cmd{Path: file, Args: args, Env: childEnv(environ), Dir: std.Dir,
			Stdin: std.Stdin, Stdout: std.Stdout, Stderr: std.Stderr}
		return cmd, cmd.Start()
	}
	cmd, err := try(file, argv)
	if errors.Is(err, syscall.ENOEXEC) {
		return try("/bin/sh", append([]string{"/bin/sh", file}, argv[1:]...))
	}
	return cmd, err
}

// run runs argv in place of this helper: same streams, sigs forwarded. It returns
// the child's exit code, 128+n when signal n ended it. An error means it could
// not run, and the code is then 127.
func run(argv, environ []string, std IO, sigs ...os.Signal) (int, error) {
	// Before the start: the child can run, and be signalled, before start returns,
	// and a signal nobody catches would end this process and leave the child.
	caught := make(chan os.Signal, 8)
	signal.Notify(caught, sigs...)
	defer signal.Stop(caught)

	cmd, err := start(argv, environ, std)
	if err != nil {
		var no syscall.Errno
		if errors.As(err, &no) && unix.ErrnoName(no) != "" {
			err = errors.New("spawn " + argv[0] + " " + unix.ErrnoName(no))
		}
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
