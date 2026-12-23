package library

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
)

// What a Mac does with a program folder, run on every system.

// Row M1: a folder the box VM does not share yet is added all the same.
func TestMacFolderNotSharedCanBeAdded(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	f.shared = &box.NotSharedError{Dir: dir}
	r := f.check(t, dir)
	if ns := r.Folder.NotShared; ns == nil || ns.State != "not_shared" {
		t.Fatalf("not shared = %+v, want the check to say so", ns)
	}
	got, err := f.add(r.Check, "tools")
	if err != nil || len(got) != 1 || got[0].Source.Path != dir {
		t.Fatalf("add = %+v, %v; want the folder in the Library", got, err)
	}
}

// Row M3: a Mac program is flagged for the platform the service asks about, and
// a script beside it is not.
func TestMacProgramIsFlaggedByTheCheck(t *testing.T) {
	f := newSvcFolders(t, nil)
	dir := f.tools(t, "tools")
	// The header of a 64-bit arm64 program.
	finvWrite(t, dir, "mac-true", "\xcf\xfa\xed\xfe\x0c\x00\x00\x01"+strings.Repeat("\x00", 56), 0o755)
	other := map[string]bool{}
	for _, p := range f.check(t, dir).Folder.Programs {
		other[p.Name] = p.OtherSystem
	}
	if flagged, listed := other["deploy.sh"]; !listed || flagged {
		t.Fatalf("other system = %v, want deploy.sh listed and not flagged", other)
	}
	if !other["mac-true"] {
		t.Fatalf("other system = %v, want the Mac program flagged", other)
	}
}

// Row M5: a folder and a place that are not there yet differ in case only. They
// are one on a Mac, and neither the disk nor BoxOwned can say so.
func TestMacFolderOverlapIgnoresCase(t *testing.T) {
	base := folderBase(t)
	folder := filepath.Join(base, "later", "tools")
	place := WritablePlace{filepath.Join(base, "LATER", "Tools", "ws"), "workspace"}
	mac := runtime.GOOS == "darwin"
	if _, over := overlapsWritable(folder, []WritablePlace{place}); over != mac {
		t.Errorf("overlapsWritable on %s = %v", runtime.GOOS, over)
	}
	if words := WritableRefusal(folder, place); (words != "") != mac {
		t.Errorf("WritableRefusal on %s = %q", runtime.GOOS, words)
	}
}
