package clone

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain points TMPDIR at the resolved temp directory (#296). On macOS the
// default is under /var/folders, and /var is a symlink to /private/var: the
// product resolves paths, so a test comparing the path it made with the one the
// product reports would fail there for no product reason.
//
// It also isolates the whole run from the host's own git and Claude Code
// configuration once, here: mergeSystemGitConfig and mergeManagedSettings point at
// files that are not there, and XDG_CONFIG_HOME is empty. A test that runs in
// parallel cannot change a package variable or the environment, so none of them
// does; a test that needs its own value (it writes a managed-settings file, or
// points the system config at one) sets and restores it itself and does not call
// t.Parallel, and Go runs those before any parallel test starts.
//
// A test that writes an executable and runs it is not parallel either: a fork in
// another test's goroutine can hold the script's write descriptor open for an instant,
// and the exec then fails with "text file busy" (ETXTBSY), which a test that treats a
// missing marker as "this git cannot do that" turns into a silent skip. The tests that
// do it are the ones using writeScript, TestExecDockerPrependsArgs,
// TestExecDockerRunStreamExposesExitCode, TestExecDockerRemove and
// TestOnBaseNeverRunsGpgProgram.
//
// Nor is a test that swaps a process-wide setting (log.SetOutput and the like), or
// that depends on a short timeout (a context under about a second): load on the
// other parallel tests, or a log line from one of them, would change its result.
// TestFetchRefusesALinkedBoxRefsFolder is serial too: it is timing-flaky, and failed
// once under load when it ran in parallel. So is TestReturnAndRefreshDeadlines, which
// compares deadlines within a 5 s window.
func TestMain(m *testing.M) {
	if real, err := filepath.EvalSymlinks(os.TempDir()); err == nil && real != os.TempDir() {
		os.Setenv("TMPDIR", real)
	}
	iso, err := os.MkdirTemp("", "clone-iso")
	if err != nil {
		panic(err)
	}
	isoSystemGitConfig = filepath.Join(iso, "gitconfig")
	isoManagedSettings = filepath.Join(iso, "managed-settings.json")
	mergeSystemGitConfig = isoSystemGitConfig
	mergeManagedSettings = isoManagedSettings
	os.Setenv("XDG_CONFIG_HOME", "")
	code := m.Run()
	os.RemoveAll(iso)
	os.Exit(code)
}

// The files TestMain points the system git config and the managed Claude Code
// settings at: neither exists.
var isoSystemGitConfig, isoManagedSettings string

// Go starts the parallel tests only once every test that is not parallel has
// finished, so this one sees what the serial tests left behind. None of them may
// leave a changed package variable or environment variable for the parallel ones.
func TestIsolationSurvivesTheSerialTests(t *testing.T) {
	t.Parallel()
	if mergeSystemGitConfig != isoSystemGitConfig || mergeManagedSettings != isoManagedSettings || os.Getenv("XDG_CONFIG_HOME") != "" {
		t.Fatalf("a serial test left mergeSystemGitConfig=%q mergeManagedSettings=%q XDG_CONFIG_HOME=%q, want TestMain's values",
			mergeSystemGitConfig, mergeManagedSettings, os.Getenv("XDG_CONFIG_HOME"))
	}
}
