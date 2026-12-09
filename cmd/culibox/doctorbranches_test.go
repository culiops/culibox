package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
)

// branchesFix is a data root, a config with one clone profile "cl" whose
// clone_of is a real repo on main with box/old merged and box/feat ahead.
type branchesFix struct {
	cfg  config.Config
	home string
	data string
	repo string
	git  func(args ...string)
}

func newBranchesFix(t *testing.T) *branchesFix {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	f := &branchesFix{home: filepath.Join(root, "home"), data: filepath.Join(root, "data")}
	if err := os.MkdirAll(f.data, 0o700); err != nil {
		t.Fatal(err)
	}
	f.repo = gitRepo(t, filepath.Join(root, "repo"))
	f.git = func(args ...string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = f.repo
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	f.git("init", "-q", "-b", "main")
	f.git("commit", "-q", "--allow-empty", "-m", "base")
	f.git("branch", "box/old")
	f.git("checkout", "-q", "-b", "box/feat")
	f.git("commit", "-q", "--allow-empty", "-m", "one")
	f.git("checkout", "-q", "main")
	f.cfg = config.Config{DataDir: f.data, Agents: []config.AgentConfig{cloneProfile("cl", f.repo, filepath.Join(root, "copy"))}}
	return f
}

func (f *branchesFix) rows(t *testing.T) []doctor.Result {
	t.Helper()
	return cloneBranchRows(f.cfg, f.home)(context.Background())
}

func TestCloneBranchRowsCountsMergedAndPrintsThePrune(t *testing.T) {
	f := newBranchesFix(t)
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].Check != "clone-branches cl" || rows[0].Status != doctor.Pass {
		t.Fatalf("rows = %+v", rows)
	}
	d := rows[0].Detail
	if !strings.Contains(d, "1 box/* branch(es) in "+f.repo+" already merged into main") ||
		!strings.HasSuffix(d, "git branch -d box/old") || strings.Contains(d, "box/feat") || strings.Contains(d, " -C ") {
		t.Fatalf("detail = %q", d)
	}
}

func TestCloneBranchRowsSilentWithNothingMerged(t *testing.T) {
	f := newBranchesFix(t)
	f.git("branch", "-D", "box/old")
	if rows := f.rows(t); len(rows) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestCloneBranchRowsSkipABoxOwnedCloneOf(t *testing.T) {
	f := newBranchesFix(t)
	// clone_of is a directory agent-box made: a box could have written its .git.
	if err := os.WriteFile(filepath.Join(f.data, cloneDirsFile), []byte(f.repo+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := 0
	old := doctorGit
	doctorGit = func() (clone.Git, error) { ran++; return clone.NewExecGit() }
	t.Cleanup(func() { doctorGit = old })
	if rows := f.rows(t); len(rows) != 0 || ran != 0 {
		t.Fatalf("rows = %+v, git looked up %d times", rows, ran)
	}
}

func TestCloneBranchRowsWarnWhenGitFails(t *testing.T) {
	f := newBranchesFix(t)
	f.cfg.Agents[0].CloneOf = filepath.Join(filepath.Dir(f.repo), "gone")
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].Status != doctor.Warn || rows[0].Check != "clone-branches cl" ||
		!strings.HasPrefix(rows[0].Detail, "could not list box/* branches in "+f.cfg.Agents[0].CloneOf+": ") {
		t.Fatalf("rows = %+v", rows)
	}
}

// A box/* name ValidBranch refuses is never printed in a command to copy.
func TestCloneBranchRowsNeverPrintAnInvalidBranchName(t *testing.T) {
	f := newBranchesFix(t)
	f.git("branch", "box/a#b")
	d := f.rows(t)[0].Detail
	if !strings.Contains(d, "1 box/* branch(es)") || !strings.HasSuffix(d, "git branch -d box/old") || strings.Contains(d, "#") {
		t.Fatalf("detail = %q", d)
	}
}

// With more refs than the cap on a side, the count is a floor, never a total.
func TestCloneBranchRowsSayAtLeastWhenTheListIsCut(t *testing.T) {
	f := newBranchesFix(t)
	for i := 0; i <= maxDoctorBranches; i++ { // maxDoctorBranches+1 merged, plus box/old
		f.git("branch", fmt.Sprintf("box/m%03d", i))
	}
	d := f.rows(t)[0].Detail
	if !strings.Contains(d, fmt.Sprintf("at least %d box/* branch(es)", maxDoctorBranches)) {
		t.Fatalf("detail = %.200q", d)
	}
}

// The row counts merged names only: a cut on the not-merged side leaves the
// count exact.
func TestCloneBranchRowsCountIsExactWhenOnlyTheAheadSideIsCut(t *testing.T) {
	f := newBranchesFix(t) // box/old merged, box/feat ahead
	for i := 0; i <= maxDoctorBranches; i++ {
		f.git("branch", fmt.Sprintf("box/a%03d", i), "box/feat")
	}
	d := f.rows(t)[0].Detail
	if !strings.Contains(d, "1 box/* branch(es)") || strings.Contains(d, "at least") {
		t.Fatalf("detail = %.200q", d)
	}
}

// No git on PATH: one WARN naming the repo, never a silent pass.
func TestCloneBranchRowsWarnWhenGitIsMissing(t *testing.T) {
	f := newBranchesFix(t)
	old := doctorGit
	doctorGit = func() (clone.Git, error) { return nil, errors.New("git not found on PATH") }
	t.Cleanup(func() { doctorGit = old })
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].Status != doctor.Warn ||
		rows[0].Detail != "could not list box/* branches in "+f.repo+": git not found on PATH" {
		t.Fatalf("rows = %+v", rows)
	}
}

// A diagnostic creates nothing: an empty home has no data root, and the rows
// leave it that way.
func TestCloneBranchRowsCreateNoDataDir(t *testing.T) {
	home := t.TempDir()
	cfg := config.Config{} // data root resolves under home
	data := cfg.ResolvedDataDir(home)
	if rows := cloneBranchRows(cfg, home)(context.Background()); len(rows) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatalf("data dir %s exists after a doctor run: %v", data, err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("home gained %v", entries)
	}
}

// The clone-git row says whether the host git honours GIT_NO_LAZY_FETCH, and
// comes before the branch rows; a git that ignores it, or a probe that fails,
// is a WARN, never a silent pass; no git is no row (#372).
func TestCloneGitRow(t *testing.T) {
	probe := func(honoured, found bool, err error) {
		old := doctorLazyFetch
		doctorLazyFetch = func(context.Context) (bool, bool, error) { return honoured, found, err }
		t.Cleanup(func() { doctorLazyFetch = old })
	}
	home := t.TempDir()
	rows := func() []doctor.Result { return cloneDoctorRows(config.Config{}, home)(context.Background()) }

	probe(true, true, nil)
	if r := rows(); len(r) != 1 || r[0].Check != "clone-git" || r[0].Status != doctor.Pass {
		t.Errorf("honoured: rows = %+v", r)
	}
	probe(false, true, nil)
	if r := rows(); len(r) != 1 || r[0].Status != doctor.Warn || !strings.Contains(r[0].Detail, "ignores GIT_NO_LAZY_FETCH") ||
		!strings.Contains(r[0].Detail, "refuses as a copy's source") || !strings.Contains(r[0].Detail, "Upgrade git") {
		t.Errorf("ignored: rows = %+v", r)
	}
	probe(false, true, errors.New("boom"))
	if r := rows(); len(r) != 1 || r[0].Status != doctor.Warn || !strings.HasSuffix(r[0].Detail, ": boom") {
		t.Errorf("probe error: rows = %+v", r)
	}
	probe(false, false, nil)
	if r := rows(); len(r) != 0 {
		t.Errorf("no git: rows = %+v", r)
	}

	f := newBranchesFix(t)
	probe(false, true, nil)
	r := cloneDoctorRows(f.cfg, f.home)(context.Background())
	if len(r) != 2 || r[0].Check != "clone-git" || r[1].Check != "clone-branches cl" {
		t.Errorf("with a clone profile: rows = %+v, want clone-git then clone-branches cl", r)
	}
}

// The real probe on this host's git returns an answer, not an error.
func TestCloneGitRowRealProbe(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	_, found, err := doctorLazyFetch(context.Background())
	if !found || err != nil {
		t.Fatalf("doctorLazyFetch: found=%v err=%v", found, err)
	}
}

// An unreadable boxed record is a WARN: without it no clone_of can be told
// host-owned, and doctor has no other row for it.
func TestCloneBranchRowsWarnOnACorruptBoxedRecord(t *testing.T) {
	f := newBranchesFix(t)
	if err := os.WriteFile(filepath.Join(f.data, "boxed-workspaces.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].Status != doctor.Warn || rows[0].Check != "clone-branches" ||
		!strings.HasPrefix(rows[0].Detail, "could not read the boxed workspace record: ") {
		t.Fatalf("rows = %+v", rows)
	}
}
