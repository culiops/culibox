package runner

import (
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/stepbox"
)

// ErrConvCap is a conversation over the entry, file or total cap (ConvCaps).
var ErrConvCap = errConvCap

// ConvCaps are the caps a conversation folder is kept and opened under: the
// most entries (files and folders), the biggest file and all files together.
// They are the caps keepConv holds a conversation to, so a folder that was
// kept always opens, and one over them never does.
func ConvCaps() (entries int, file, total int64) { return maxConvEntries, maxConvFile, maxConvTotal }

// OpenCopy is a fresh copy of a run's kept conversation, made for one "Open
// session" (F6): the folder a session mounts as its conversations folder.
type OpenCopy struct {
	// ID is the copy's folder id (16 hex).
	ID string
	// Dir is the host path of the copy's conversations folder, under the step
	// root (<data>/boxstate/.appsteps/open-<ID>/conv): inside the VM shares on
	// macOS as for a step folder, and never the project's ConversationsKey
	// folder, so a session over it never shows up in /resume.
	Dir     string
	dataDir string
}

// Remove removes the copy (stepbox.RemoveOpenFolder). It is the end of the
// session that mounted it; a copy nobody removes stays until then.
func (c *OpenCopy) Remove() error { return stepbox.RemoveOpenFolder(c.dataDir, c.ID) }

var openRunRE = regexp.MustCompile(`^[0-9a-f]{16}$`)
var openStepRE = regexp.MustCompile(manifest.NamePattern)

// CopyKeptConv copies the conversation a step kept (runs/<run>/<step>/conv in
// instDir, the app instance's folder under <dataDir>/apps) into a fresh
// per-open folder. The kept folder came out of a box (and on macOS a VM that
// can write its share), so it is read as untrusted once more, with the
// runner's own reader: real folders only, regular files with one link opened
// without following, within ConvCaps. A link, a FIFO or anything else that is
// not a plain file or folder refuses the open (state.ErrNotRegular); a cap
// refuses it too (ErrConvCap); a conv/ that is not there is fs.ErrNotExist.
// Nothing is left behind on an error. The kept folder is never mounted and
// never changed.
func CopyKeptConv(dataDir, instDir, run, step string) (*OpenCopy, error) {
	if !openRunRE.MatchString(run) || !openStepRE.MatchString(step) {
		return nil, fmt.Errorf("runner: bad run or step id")
	}
	list, err := readConv(instDir, filepath.Join("runs", run, step, keptConvDir))
	if err != nil {
		return nil, err
	}
	id, dir, err := stepbox.NewOpenFolder(dataDir)
	if err != nil {
		return nil, err
	}
	c := &OpenCopy{ID: id, Dir: filepath.Join(dir, keptConvDir), dataDir: dataDir}
	// writeConv writes under the share root (<data>/boxstate), the base the
	// step folders are made under, so no component of the path is followed.
	base := filepath.Dir(filepath.Dir(dir))
	rel, err := filepath.Rel(base, c.Dir)
	if err == nil {
		err = writeConv(base, rel, list, "")
	}
	if err != nil {
		_ = c.Remove()
		return nil, err
	}
	return c, nil
}
