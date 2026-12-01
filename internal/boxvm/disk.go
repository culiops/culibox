package boxvm

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// keepDisk makes a start of an existing VM keep its disk size, for a VM that
// colima before 0.9 made (#368). It returns the flags to add to StartArgs: none
// for a VM that does not need them.
//
// How colima 0.10.x sizes lima's disk when it starts an existing VM (sourced:
// environment/vm/lima/lima.go resume and disk.go syncDiskSize and
// useRuntimeDisk; the same in v0.10.2, v0.10.3 and main):
//   - with a colima data disk (one made by colima 0.9 or newer), from
//     `rootDisk`, colima's default 20 when CuliBox sets none, the size such a VM
//     was made with (measured: 20 GiB). keepDisk leaves it alone.
//   - with none, from `disk` as colima's state file (<lima instance>/colima.yaml)
//     has it: syncDiskSize replaces any other value with the stored one unless
//     it can resize the data disk, and there is none. colima 0.8.1 stored
//     `disk: 0` while lima gave the VM its own 100 GiB default (measured), so
//     colima 0.10.3 asked lima for 0 GiB and lima refused to shrink.
//
// So keepDisk reads the size from the VM's disk file, sets the state file's
// `disk` to it, and passes the same size as --disk: colima then neither
// shrinks nor grows the disk, and stores the size again after the start
// (--save-config=false keeps it out of CuliBox's own colima.yaml, so the stamp
// does not move). A size it cannot read leaves the start as it was. The caller
// holds the start lock and the VM is stopped.
func (c Config) keepDisk() ([]string, error) {
	n := c.oldVMDiskGiB()
	if n == 0 {
		return nil, nil
	}
	if err := setStateDisk(filepath.Join(c.limaInstanceDir(), "colima.yaml"), n); err != nil {
		return nil, fmt.Errorf("keeping the box VM's disk at %d GiB: %w", n, err)
	}
	return []string{"--disk=" + strconv.Itoa(n)}, nil
}

// startArgsKeepingDisk is StartArgs plus keepDisk's flags.
func (c Config) startArgsKeepingDisk() ([]string, error) {
	keep, err := c.keepDisk()
	if err != nil {
		return nil, err
	}
	return append(c.StartArgs(), keep...), nil
}

func (c Config) limaInstanceDir() string {
	return filepath.Join(c.ColimaHome(), "_lima", "colima-"+Profile)
}

// oldVMDiskGiB is the size in GiB of the VM's disk when the VM exists and has
// no colima data disk (colima's limautil.HasDisk is a lima disk of the instance's
// name, in <lima home>/_disks); else 0. The file is the one lima compares the
// wanted size with before a start: `disk` (lima 2.x; a link to `diffdisk` in an
// instance an older lima made), else `diffdisk` (lima 1.x) (sourced: lima
// v2.3.0 pkg/instance/start.go prepareDisk, pkg/limatype/filenames). The VM is
// vz, whose disk lima keeps raw for a Linux guest, so the file's size is the
// disk's (sourced: lima v2.3.0 pkg/driver/vz). A qcow2 or ASIF header, or a size
// that is not whole GiB, is not a disk this was measured on: 0.
func (c Config) oldVMDiskGiB() int {
	_, err := os.Lstat(filepath.Join(c.ColimaHome(), "_lima", "_disks", "colima-"+Profile))
	if !errors.Is(err, fs.ErrNotExist) {
		return 0 // a data disk, or it cannot be told
	}
	for _, name := range []string{"disk", "diffdisk"} {
		size, err := rawDiskSize(filepath.Join(c.limaInstanceDir(), name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || size <= 0 || size%(1<<30) != 0 {
			return 0
		}
		return int(size >> 30)
	}
	return 0
}

var errNotRegular = errors.New("not a regular file")

// openRegular opens p for reading (links followed) and refuses anything but a
// regular file. It opens first and checks the open file, with O_NONBLOCK, so a
// FIFO put in its place never blocks a start that holds the VM lock; a read of
// a regular file ignores O_NONBLOCK.
func openRegular(p string) (*os.File, fs.FileInfo, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errNotRegular
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// rawDiskSize is the size of the raw disk image at p (links followed).
func rawDiskSize(p string) (int64, error) {
	f, fi, err := openRegular(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var head [4]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return 0, err
	}
	// The magic numbers lima's image reader (go-qcow2reader) knows them by.
	if h := string(head[:]); h == "QFI\xfb" || h == "shdw" {
		return 0, errors.New("not a raw image")
	}
	return fi.Size(), nil
}

// maxStateFile is past any state file colima writes for this VM: its commented
// template is 8472 bytes in v0.10.3, and the values it fills in carry CuliBox's
// provision script with every extra CA certificate (up to 32, internal/extraca);
// 32 RSA-4096 roots make a state file of about 80 KB, so 1 MiB leaves room.
const maxStateFile = 1 << 20

// setStateDisk sets the top-level `disk:` line of colima's state file to n.
// The file is left as it is when it already says n, when it is missing (colima
// then takes --disk as it is), and when it is not a file colima writes: not a
// regular file, larger than maxStateFile, or without such a line (colima's
// template always has one).
func setStateDisk(path string, n int) error {
	f, _, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotRegular) {
		return nil
	}
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxStateFile+1))
	f.Close()
	if err != nil {
		return err
	}
	if len(b) > maxStateFile {
		return nil
	}
	lines := strings.Split(string(b), "\n")
	for i, l := range lines {
		v, ok := strings.CutPrefix(l, "disk:")
		if !ok {
			continue // indented lines belong to other keys
		}
		if fields := strings.Fields(v); len(fields) > 0 && fields[0] == strconv.Itoa(n) {
			return nil
		}
		lines[i] = "disk: " + strconv.Itoa(n)
		return writeOwnerOnly(path, []byte(strings.Join(lines, "\n")))
	}
	return nil
}
