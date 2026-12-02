//go:build !linux

package box

import "io/fs"

// leafID is Linux only: off Linux the host records no identity, because inode
// numbers on the host (a Mac's APFS) are not the ones the box sees through the
// box VM's file share. On macOS the box layer reads the identity inside the VM
// instead (Options.VMIDs, Mount.CheckID), so the in-box comparison is still made.
func leafID(string) (*FileID, error) { return nil, nil }

// workspaceID and fileInfoID are Linux only for the same reason: the workspace's
// identity on macOS is read in the VM (Options.VMIDs), never on the host. The
// host's own reading (workspace.HostID, hostWorkspaceID) exists on every OS but
// is only ever compared with another host reading.
func workspaceID(string) (*FileID, error) { return nil, nil }

func fileInfoID(fs.FileInfo) *FileID { return nil }

// MountID is Linux only too: off Linux the box VM reads the identity.
func MountID(string, fs.FileInfo) (*FileID, error) { return nil, nil }

// hostChanged is Linux only: off Linux the host records no identity (see
// leafID), so there is nothing to compare and nothing is reported.
func hostChanged(string, FileID) (changed, known bool) { return false, true }
