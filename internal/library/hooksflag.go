package library

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"syscall"
)

// pluginHasHooks is the "has hooks" flag of a plugin folder in the host list
// (ruling R12), answered without the full inventory's hashing of every file.
// It uses the inventory's own rules for what declares a hook, so the answer
// matches BuildPluginInventory's Hooks and never says no where that says yes:
// plugin.json (an inline hooks value, or paths it names), hooks/hooks.json,
// and the header of a skill or command file (headerHooks). It lists the
// folder's names only and reads those files and nothing else; of a skill or
// command file only the front matter, up to headerHeadMax bytes (a header that
// does not close within them answers true: fail closed).
//
// It never under-reports on what it cannot classify: a link or any entry that
// is not a plain file or folder might be where a hook is read from, so it
// answers true on purpose (fail closed). The full inventory refuses such a
// plugin (a link or a special file is "not a file or folder"), so its row can
// still not be ticked: the answer only decides whether the chip shows. A manifest or hooks file that cannot be read, or a folder it
// cannot list, answers false, as the inventory's error did: the plugin's check
// refuses such a plugin, so nothing passes on that answer.
func pluginHasHooks(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	// The trailing slash: the open refuses anything but a folder (a named
	// pipe swapped in since the listing) instead of waiting on it, as an
	// os.Root opens its last component without O_DIRECTORY.
	root, err := os.OpenRoot(abs + "/")
	if err != nil {
		return false
	}
	defer root.Close()
	inv, unknown, err := listPluginNames(root)
	if err != nil {
		return false
	}
	if unknown {
		return true
	}
	b := newPluginBuilder(root, inv)
	b.headOnly = true
	man, err := readPluginManifest(root)
	if err != nil {
		return false
	}
	if b.components(man) != nil || b.hooks(man) != nil {
		return false
	}
	b.headerHooks()
	// A header that did not close within the read is not read with
	// certainty: fail closed, as for what the walk cannot classify.
	return len(b.out.Hooks) > 0 || b.unclosed
}

// errPluginTooManyNames is a plugin folder with more files than the inventory
// lists (inventoryMaxFiles; folders are not counted, as in the inventory).
var errPluginTooManyNames = errors.New("library: too many files to list")

// listPluginNames is an Inventory holding only the paths of the plugin's
// regular files (no size, no hash), found without opening any of them.
// unknown is true when an entry is neither a regular file nor a folder.
func listPluginNames(root *os.Root) (inv Inventory, unknown bool, err error) {
	inv.Files = []FileRec{}
	var walk func(rel string) error
	walk = func(rel string) error {
		// O_DIRECTORY|O_NONBLOCK: a pipe swapped in for a folder is refused,
		// never waited on.
		d, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		// Read in one go: a folder is bounded by the files the plugin may
		// hold, and an empty one ends with io.EOF, which is the end of the
		// listing, not a failure.
		ents, err := d.ReadDir(-1)
		d.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, ent := range ents {
			p := path.Join(rel, ent.Name())
			switch t := ent.Type(); {
			case t.IsDir():
				if err := walk(p); err != nil {
					return err
				}
			case t.IsRegular():
				if len(inv.Files) >= inventoryMaxFiles {
					return errPluginTooManyNames
				}
				inv.Files = append(inv.Files, FileRec{Path: p})
			default:
				unknown = true
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return Inventory{}, false, err
	}
	return inv, unknown, nil
}

// headerHeadMax is how many bytes of a skill or command file the flag reads to
// find its header: a header that does not close within it answers yes.
const headerHeadMax = 64 << 10
