package runner

// For an app with notify: needs_you, silence means "nothing new": a run is only
// ever green when its findings were read and what needs the person was noted.

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"

	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/state"
)

const (
	reasonFindingsUnread  = "the findings of this run cannot be read"
	reasonFindingsUnnoted = "what needs you in this run could not be recorded"
)

var errNoList = errors.New(`report.json has no "findings" list`)

// noteNeedsYou notes the findings of the run that need the person, and fails
// the run when it cannot. A run that already failed notes nothing, so what it
// found is told by a later one.
func (x *run) noteNeedsYou() {
	if x.app.Manifest.Notify != manifest.NotifyNeedsYou || x.failClass != "" {
		return
	}
	list, err := x.readFindings()
	if err != nil {
		log.Printf("apps: run %s: the findings: %v", x.row.ID, err)
		x.fail("", ClassCrash, reasonFindingsUnread)
		return
	}
	if err := x.r.cfg.Store.NoteNeedsYou(x.in.ID, x.row.ID, findings.NeedsYou(list), x.r.cfg.Now()); err != nil {
		log.Printf("apps: run %s: noting what needs the person: %v", x.row.ID, err)
		x.fail("", ClassCrash, reasonFindingsUnnoted)
	}
}

// readFindings reads the list the web shows for the run: the kept report.json
// of the last step that has one, through the same safe open and size cap. No
// such file, also because the manifest names none, or one with no "findings"
// key, is an error: none of them says that nothing needs the person.
func (x *run) readFindings() ([]findings.Finding, error) {
	for _, st := range slices.Backward(x.app.Manifest.Steps) {
		if !slices.Contains(st.Files, "report.json") {
			continue
		}
		b, err := x.readReport(st.ID)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		list, listed, err := findings.ParseListed(bytes.NewReader(b))
		if err == nil && !listed {
			err = errNoList
		}
		return list, err
	}
	return nil, fs.ErrNotExist
}

// readReport reads runs/<run>/<step>/report.json from the instance folder: a
// regular file with one link, no link followed, at most findings.MaxBytes.
func (x *run) readReport(step string) ([]byte, error) {
	root, err := os.OpenRoot(x.instDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := state.OpenPlain(root, filepath.Join("runs", x.row.ID, step, "report.json"), findings.MaxBytes)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, findings.MaxBytes+1)) // it can grow after the size check
	if err != nil {
		return nil, err
	}
	if len(b) > findings.MaxBytes {
		return nil, state.ErrTooLarge
	}
	return b, nil
}
