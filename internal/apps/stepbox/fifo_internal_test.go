package stepbox

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Review C round 2: a folder the walk was told about can be swapped for a FIFO
// by the box before the walk opens it. A plain open of a FIFO blocks until a
// writer comes, and Run waits for the poller with the instance lock held. The
// walks open folders so that a FIFO is refused at once.

// within fails the test, instead of hanging it, when fn does not return.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s blocked on a FIFO", what)
	}
}

func fifoIn(t *testing.T) (base, rel string) {
	t.Helper()
	base = t.TempDir()
	rel = filepath.Join("a", "swapped")
	if err := os.MkdirAll(filepath.Join(base, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(base, rel)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	// A writer, so a blocked open is released at the end and its goroutine ends.
	t.Cleanup(func() {
		if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
	return base, rel
}

func TestFolderOverDoesNotBlockOnAFifoWhereAFolderWas(t *testing.T) {
	base, rel := fifoIn(t)
	within(t, "folderOver", func() {
		if folderOver(context.Background(), base, rel, 10, 1000, 64) != overNone {
			t.Error("a FIFO has no bytes")
		}
	})
}

func TestOpenFoldersDoesNotBlockOnAFifoWhereAFolderWas(t *testing.T) {
	base, rel := fifoIn(t)
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	within(t, "openDir", func() {
		if f, err := openDir(root, rel); err == nil {
			f.Close()
			t.Error("a FIFO was opened as a folder")
		}
	})
	within(t, "openFolders", func() { openFolders(root, rel) })
}

func TestOpenDirRefusesALinkToAFolder(t *testing.T) {
	base := t.TempDir()
	os.Mkdir(filepath.Join(base, "real"), 0o700)
	os.Symlink("real", filepath.Join(base, "link"))
	root, _ := os.OpenRoot(base)
	defer root.Close()
	if f, err := openDir(root, "link"); err == nil {
		f.Close()
		t.Fatal("a link was followed")
	}
	f, err := openDir(root, "real")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}
