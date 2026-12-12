//go:build !linux

package box

import "errors"

// lookUpNoFollow is Linux only, as the /proc the tables are read from is: off
// Linux the box VM looks the paths up (Options.MountTables, see
// readProcMountTables), so a lookup here is a check that could not run.
func lookUpNoFollow(string) error {
	return errors.New("looking up a host path for the mount check needs Linux; on macOS the box VM looks it up")
}
