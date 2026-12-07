//go:build dockerit

package clone

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestSpawnPassInARealContainer runs the spawn pass in a real network-less
// container: its one container lists a new box branch, which then comes home,
// and fast-forwards the clone's main to the host's.
func TestSpawnPassInARealContainer(t *testing.T) {
	e := citNewRefreshEnv(t)
	citMustGit(t, e.dir, "checkout", "-q", "-b", "feat/x")
	citWrite(t, filepath.Join(e.dir, "feat.txt"), "feat\n")
	citMustGit(t, e.dir, "add", "-A")
	citMustGit(t, e.dir, "commit", "-q", "-m", "feat in the box")
	featTip := citMustGit(t, e.dir, "rev-parse", "HEAD")
	citMustGit(t, e.dir, "checkout", "-q", "main")
	citWrite(t, filepath.Join(e.dir, "untracked.txt"), "new\n")
	hostTip := e.hostCommit(t, "new.txt")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rr := ReturnRequest{Clone: e.c, Mode: ReturnAuto, Image: e.image, Instance: citInstance,
		TempDir: filepath.Join(e.data, "clone-fetch"), Home: e.home, DataDir: e.data}
	fr := RefreshRequest{Clone: e.c, Image: e.image, Instance: citInstance, DataDir: e.data}
	ret, ref := ReturnAndRefresh(ctx, time.Minute, e.g, e.d, rr, fr)
	t.Logf("Return: %+v", ret)
	t.Logf("Refresh: %+v", ref)

	if ret.Error != "" || len(ret.NotHome) != 0 || ret.Base != "main" {
		t.Fatalf("return = %+v", ret)
	}
	if want := []string{"box/feat/x"}; !slices.Equal(ret.Home, want) {
		t.Errorf("Home = %q, want %q", ret.Home, want)
	}
	if got := citMustGit(t, e.of, "rev-parse", "refs/heads/box/feat/x"); got != featTip {
		t.Errorf("box/feat/x = %s, want the clone's %s", got, featTip)
	}
	if ret.Uncommitted == nil || *ret.Uncommitted != 1 || ret.UncommittedCut {
		t.Errorf("Uncommitted = %v cut=%v, want 1", ret.Uncommitted, ret.UncommittedCut)
	}
	citWantRefreshed(t, ref)
	if ref.Report.FFFrom != e.oldTip || ref.Report.FFTo != hostTip || ref.Report.FFCount != 1 || ref.Branch != "main" {
		t.Errorf("Report = %+v, want a fast-forward %s..%s of 1 on main", ref.Report, e.oldTip, hostTip)
	}
	if got := citMustGit(t, e.dir, "rev-parse", "HEAD"); got != hostTip {
		t.Errorf("clone HEAD = %s, want the host tip %s", got, hostTip)
	}
	if ref.HeadInHost == nil || !*ref.HeadInHost {
		t.Errorf("HeadInHost = %v, want true", ref.HeadInHost)
	}
	if left := citLeftovers(t, e.d.Bin); len(left) != 0 {
		t.Errorf("containers left behind: %v", left)
	}
}
