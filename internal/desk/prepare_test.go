package desk

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"

	"github.com/culiops/culibox/internal/box"
)

func TestPlaceholders(t *testing.T) {
	f := readyDesk(t)
	d := f.desk()
	// A user's own AGENTS.md and a CLAUDE.local.md that was deleted.
	if err := os.WriteFile(filepath.Join(d, "AGENTS.md"), []byte("my rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"CLAUDE.local.md", ".mcp.json"} {
		os.Remove(filepath.Join(d, n))
	}
	os.RemoveAll(filepath.Join(d, ".claude"))
	if p, err := f.d.Prepare(); err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := readFile(t, filepath.Join(d, "AGENTS.md")); got != "my rules\n" {
		t.Fatalf("AGENTS.md = %q, want it unchanged", got)
	}
	if got := readFile(t, filepath.Join(d, "CLAUDE.local.md")); got != "" {
		t.Fatalf("CLAUDE.local.md = %q", got)
	}
	if got := readFile(t, filepath.Join(d, ".mcp.json")); got != `{"mcpServers":{}}` {
		t.Fatalf(".mcp.json = %q", got)
	}
	if st, err := os.Lstat(filepath.Join(d, ".claude")); err != nil || !st.IsDir() {
		t.Fatalf(".claude = %v, %v", st, err)
	}
}

func TestPlaceholdersCreatedWithDesk(t *testing.T) {
	f := readyDesk(t)
	for _, n := range []string{"CLAUDE.local.md", "AGENTS.md", ".mcp.json"} {
		if st, err := os.Lstat(filepath.Join(f.desk(), n)); err != nil || !st.Mode().IsRegular() {
			t.Fatalf("%s after Create = %v, %v", n, st, err)
		}
	}
	if st, err := os.Lstat(filepath.Join(f.desk(), ".claude")); err != nil || !st.IsDir() {
		t.Fatalf(".claude after Create = %v, %v", st, err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, guideSet) {
		t.Fatalf("guides/ after Create = %v", got)
	}
}

func TestPlaceholdersNeverOverwriteOrFollow(t *testing.T) {
	f := readyDesk(t)
	d := f.desk()
	outside := t.TempDir()
	os.Remove(filepath.Join(d, ".mcp.json"))
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(d, ".mcp.json")); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(d, ".claude"))
	if err := os.WriteFile(filepath.Join(d, ".claude"), []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "target")); !os.IsNotExist(err) {
		t.Fatalf("a placeholder was written through a link: %v", err)
	}
	if got := readFile(t, filepath.Join(d, ".claude")); got != "a file" {
		t.Fatalf(".claude = %q", got)
	}
}

func TestPrepareNotReady(t *testing.T) {
	f := newFixture(t, true)
	p, err := f.d.Prepare()
	if !errors.Is(err, ErrNotReady) || len(p.Mounts) != 0 {
		t.Fatalf("Prepare on Absent = %+v, %v", p, err)
	}
	if _, serr := os.Lstat(f.desk()); !os.IsNotExist(serr) {
		t.Fatalf("Prepare made %s: %v", f.desk(), serr)
	}
	// A folder that is not ours is not ready, and is left alone.
	if err := os.Mkdir(f.desk(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.desk(), "mine.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Prepare(); !errors.Is(err, ErrNotReady) || !errors.Is(err, ErrForeign) {
		t.Fatalf("Prepare on Foreign = %v", err)
	}
	if got := listFiles(t, f.desk()); !sameList(got, []string{"mine.txt"}) {
		t.Fatalf("Prepare touched a foreign folder: %v", got)
	}
}

func TestPrepareInvalidMarker(t *testing.T) {
	f := readyDesk(t)
	if err := os.Remove(filepath.Join(f.desk(), ".culibox-desk")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Prepare(); !errors.Is(err, ErrNotReady) {
		t.Fatalf("Prepare = %v", err)
	}
}

func TestMountsReadOnlyPair(t *testing.T) {
	f := readyDesk(t)
	p, err := f.d.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Mounts) != 2 {
		t.Fatalf("mounts = %+v", p.Mounts)
	}
	want := []string{f.guides(), filepath.Join(f.desk(), ".culibox-desk")}
	for i, m := range p.Mounts {
		if m.ReplacedMsg != ReplacedMsg {
			t.Fatalf("mount %d ReplacedMsg = %q, want Desk's text", i, m.ReplacedMsg)
		}
		if m.Host != want[i] || m.Box != want[i] || !m.CheckID || m.Optional || m.Yield {
			t.Fatalf("mount %d = %+v, want %s with CheckID", i, m, want[i])
		}
		if runtime.GOOS == "linux" {
			// The identity the box compares is the folder Prepare just verified.
			var st syscall.Stat_t
			if err := syscall.Stat(want[i], &st); err != nil {
				t.Fatal(err)
			}
			if m.ID == nil || m.ID.Ino != uint64(st.Ino) || m.ID.Dev != uint64(st.Dev) {
				t.Fatalf("mount %d ID = %+v, want ino %d", i, m.ID, st.Ino)
			}
			// With its birth time (#400): a Repair's new marker can get the old
			// one's inode number back.
			fi, err := os.Lstat(want[i])
			if err != nil {
				t.Fatal(err)
			}
			if id, err := box.MountID(want[i], fi); err != nil || m.ID.Birth != id.Birth {
				t.Fatalf("mount %d birth = %d, want %+v (%v)", i, m.ID.Birth, id, err)
			}
		} else if m.ID != nil {
			t.Fatalf("mount %d has a host ID off Linux: %+v", i, m.ID)
		}
	}
}

// One Create races several Prepares on a fresh fixture. A Prepare that wins the
// lock first finds no Desk (ErrNotReady, nothing made); one that comes after
// finds it complete. None may see a half-made Desk or fail otherwise.
func TestCreateRacesPrepare(t *testing.T) {
	f := newFixture(t, true)
	f.d.SetGuides(guideSrc(), "v9.9.9", "abc123")
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	start := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		_, err := f.d.Create("")
		errs <- err
	}()
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			p, err := f.d.Prepare()
			switch {
			case errors.Is(err, ErrNotReady):
				err = nil
			case err == nil && p.Notice != "":
				err = errors.New(p.Notice)
			case err == nil && len(p.Mounts) != 2:
				err = errors.New("Prepare returned no mounts")
			}
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if p, err := f.d.Prepare(); err != nil || p.Notice != "" {
		t.Fatalf("Prepare after the race = %+v, %v", p, err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, guideSet) {
		t.Fatalf("guides/ = %v", got)
	}
}

func TestPrepareChangesNothingElse(t *testing.T) {
	f := readyDesk(t)
	before := readFile(t, filepath.Join(f.data, FileName))
	m1 := readFile(t, filepath.Join(f.desk(), ".culibox-desk"))
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(f.data, FileName)) != before || readFile(t, filepath.Join(f.desk(), ".culibox-desk")) != m1 {
		t.Fatal("Prepare rewrote desk.json or the marker")
	}
}

// Desk never makes a .git. One there (a folder or a gitdir file) was made by
// someone else, possibly a boxed agent, and Prepare says so for the spawn to
// refuse; it touches nothing.
func TestPrepareReportsAGitItDidNotMake(t *testing.T) {
	f := readyDesk(t)
	p, err := f.d.Prepare()
	if err != nil || p.HasGit {
		t.Fatalf("plain Desk: HasGit=%v err=%v", p.HasGit, err)
	}
	g := filepath.Join(f.desk(), ".git")
	if err := os.Mkdir(g, 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err = f.d.Prepare(); err != nil || !p.HasGit {
		t.Fatalf(".git folder: HasGit=%v err=%v", p.HasGit, err)
	}
	if err := os.Remove(g); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g, []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, err = f.d.Prepare(); err != nil || !p.HasGit {
		t.Fatalf(".git file: HasGit=%v err=%v", p.HasGit, err)
	}
	if b, _ := os.ReadFile(g); string(b) != "gitdir: /elsewhere\n" {
		t.Fatal("Prepare changed the .git file")
	}
}
