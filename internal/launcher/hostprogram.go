package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// Program is the file a Host session of a project starts, and the PATH it gets.
type Program struct{ File, Path string }

// HostProgram is the program that a Host start of the project runs, found as argv
// finds it; false when it is not there, or when a login shell looks it up (its rc
// files set the PATH, and only a run of them would say).
func (l *AgentLauncher) HostProgram(agent string) (Program, bool) {
	cfg, ok := l.agent(agent)
	if !ok || cfg.BasePolicy() == config.BaseLogin {
		return Program{}, false
	}
	pathv, own := cfg.Env["PATH"]
	if !own {
		pathv = l.sessionBaseEnv(cfg.BasePolicy())["PATH"]
	}
	file, err := lookPathIn(cfg.Bin, pathv)
	if err != nil || !filepath.IsAbs(file) {
		return Program{}, false
	}
	return Program{File: file, Path: pathv}, true
}

const (
	versionWait = 5 * time.Second
	versionMax  = 4 << 10
)

// AgentVersion runs `p --version` and is the release it says, "" without one. The
// program runs under the name it has there: a shim looks at that. It gets nothing of
// CuliBox's own environment but where things are, and its process group ends with it.
func AgentVersion(p Program) string {
	ctx, cancel := context.WithTimeout(context.Background(), versionWait)
	defer cancel()
	out := &headBuffer{max: versionMax}
	cmd := exec.CommandContext(ctx, p.File, "--version")
	cmd.Dir, cmd.Stdout, cmd.Env = "/", out, []string{"PATH=" + p.Path}
	for _, k := range []string{"HOME", "LANG", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 500 * time.Millisecond // a child that left the group may hold the pipe
	if cmd.Start() != nil {
		return ""
	}
	err := cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err != nil {
		return ""
	}
	return claudeVersion(out.buf.Bytes())
}
