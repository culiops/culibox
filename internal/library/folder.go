package library

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// This file holds the pure rules of a folder of the user's own programs
// (KindFolder) and the types its checks, its add and its spawn share.

// FolderFacts is what was learnt about a folder when it was added. The folder
// is live, so nothing about its files is kept.
type FolderFacts struct {
	// BoxHas are the folder's program names the box image resolved by itself.
	BoxHas []string `json:"box_has,omitempty"`
	// BoxAsked: the box image answered. Without it an empty BoxHas says nothing:
	// the box may have some of the programs.
	BoxAsked bool      `json:"box_asked,omitempty"`
	Checked  time.Time `json:"checked"`
}

// programNameRE is the entry name rule plus a dot inside, so deploy.sh is a
// name.
var programNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidProgramName reports whether s may be named to an agent as a program. It
// is narrow on purpose: the name of a file reaches the start note.
func ValidProgramName(s string) bool {
	return programNameRE.MatchString(s) && !strings.Contains(s, "..")
}

// validateFolder checks a folder source: the user added it, the path has the
// shape a box can mount, and nothing else is stored.
func (e Entry) validateFolder() error {
	s := e.Source
	if e.Origin != OriginAdded {
		return errors.New("library: a folder is added by the user, it is never shipped")
	}
	if s.Repo != "" || s.URL != "" || s.Command != "" || len(s.Args) > 0 || s.Follows != nil {
		return errors.New("library: a folder source has a path only")
	}
	if e.Description != "" {
		return errors.New("library: a folder has no description")
	}
	if err := config.CheckToolFolderShape(s.Path); err != nil {
		return fmt.Errorf("library: %w", err)
	}
	if e.Version != (Version{}) || e.Previous != nil || e.Update != nil {
		return errors.New("library: a folder has no version")
	}
	if !reflect.ValueOf(e.Needs).IsZero() || e.EveryBox {
		return errors.New("library: a folder needs nothing and is not in every box")
	}
	if e.Facts != nil {
		for _, n := range e.Facts.BoxHas {
			if !ValidProgramName(n) {
				return fmt.Errorf("library: %q is not a program name", n)
			}
		}
	}
	return nil
}

// WritablePlace is a place on this machine that a box can write. What is
// "workspace", "copy" (a private copy of a repository) or "data" (CuliBox's
// own folders).
type WritablePlace struct {
	Path, What string
}

// FolderWritableFormat refuses a folder a box can write. It takes how the
// folder lies to the place, as in FolderVerdict.Reason. It says copy, not move:
// a moved file is still the same file, so a box that has it open, or the folder
// it was in, can go on writing it.
const FolderWritableFormat = "A box can change files here: this folder %s. Copy the programs to a new folder no box works in, then add that one."

// FolderEnv is what the checks of a folder ask of this machine.
type FolderEnv struct {
	// Disk checks the folder itself on disk and returns its identity.
	Disk func(p string) (*box.FileID, error)
	// Shared reports, as a *box.NotSharedError, a folder the box VM cannot
	// see; nil without a VM.
	Shared func(p string) error
	// Writable lists the places a box can write.
	Writable func() []WritablePlace
}

// FolderVerdict is the answer of the checks of one folder. Reason and Code are
// empty when it passed. NotShared is not a refusal.
type FolderVerdict struct {
	ID        *box.FileID
	NotShared *box.NotSharedError
	Reason    string
	Code      string
}
