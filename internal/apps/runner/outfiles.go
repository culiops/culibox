package runner

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/apps/state"
)

// MaxDeclaredFile is the largest declared out/ file (a report) the runner
// reads or keeps, the same cap state.Export applies to a kept report.
const MaxDeclaredFile = state.MaxReportBytes

// stepOut is the real OutFiles over one step's out/ folder (R11). The folder
// is written by the step box (an agent step is a prompt-injection target, and
// on macOS the VM can write the share too), so nothing in it is trusted: the
// folder is reached by state's checked descent (no component followed as a
// link), and every file is opened through the os.Root with Lstat-regular,
// O_NOFOLLOW|O_NONBLOCK, one hard link and a size cap (state.OpenPlain). A
// name with folders in it must have real folders at every level.
type stepOut struct{ root *os.Root }

// openStepOut opens <base>/<rel>/out, rel being the step folder below base.
func openStepOut(base, rel string) (*stepOut, error) {
	root, err := state.OpenStepRoot(base, filepath.Join(rel, "out"))
	if err != nil {
		return nil, err
	}
	return &stepOut{root: root}, nil
}

// Close closes the folder.
func (o *stepOut) Close() error { return o.root.Close() }

// checkOutName refuses a name that is not a clean path relative to out/: empty,
// absolute, or one with a "." or ".." or empty part.
func checkOutName(name string) error {
	if name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name || name == "." ||
		name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
		return fmt.Errorf("out/%s: not a clean relative name: %w", name, state.ErrNotRegular)
	}
	return nil
}

// open opens out/<name> under the checks above.
func (o *stepOut) open(name string, max int64) (*os.File, error) {
	if err := checkOutName(name); err != nil {
		return nil, err
	}
	parts := strings.Split(name, string(filepath.Separator))
	for i := 1; i < len(parts); i++ {
		dir := filepath.Join(parts[:i]...)
		st, err := o.root.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() { // Lstat: a link is not a folder here
			return nil, fmt.Errorf("out/%s: %w", dir, state.ErrNotRegular)
		}
	}
	return state.OpenPlain(o.root, name, max)
}

// Has reports whether out/<name> is there as a plain file within the size
// cap. A missing file is (false, nil); anything unsafe is (false, err).
func (o *stepOut) Has(name string) (bool, error) {
	f, err := o.open(name, MaxDeclaredFile)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	f.Close()
	return true, nil
}

// Read returns out/<name>: ErrOutputTooLarge over max, an error wrapping
// fs.ErrNotExist when it is not there.
func (o *stepOut) Read(name string, max int64) ([]byte, error) {
	f, err := o.open(name, max)
	if errors.Is(err, state.ErrTooLarge) {
		return nil, ErrOutputTooLarge
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1)) // it can grow after the size check
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, ErrOutputTooLarge
	}
	return b, nil
}

// unreadableOut stands in when out/ itself could not be opened safely (the
// step folder was swapped for a link): every question is "could not be sure".
type unreadableOut struct{ err error }

func (u unreadableOut) Has(string) (bool, error)           { return false, u.err }
func (u unreadableOut) Read(string, int64) ([]byte, error) { return nil, u.err }
