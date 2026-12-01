package health

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/boxvm"
)

// colimaSSHTimeout bounds the one `colima ssh` of a sample (spec 4.1).
const colimaSSHTimeout = 5 * time.Second

// Fixed reasons for the box VM's reads (never an error's own text), beside
// unavailVMStopped and unavailVMUnknown (storage.go).
const (
	unavailVMNoAnswer   = "box VM did not answer"
	unavailVMIncomplete = "box VM answer incomplete"
	unavailVMRead       = "box VM memory not readable"
	unavailVMDisk       = "box VM disk not readable"
)

// VMScripter runs the fixed box-cgroups script in the box VM (*boxvm.VM).
type VMScripter interface {
	BoxCgroups(ctx context.Context, refs []boxvm.CgroupRef) (string, error)
}

// VMCgroups reads box cgroups on macOS, where the boxes run in CuliBox's
// colima VM: the same reads as LinuxCgroups, inside the VM through one
// `colima ssh` per sample, which also brings back the VM's cores, memory and
// docker-root disk. It never starts the VM: unless Gate knows the VM runs,
// nothing is run (a nil Gate is "box VM state unknown"). MemConfigured is the
// VM's configured memory in bytes.
type VMCgroups struct {
	Script        VMScripter
	Gate          *VMGate
	MemConfigured int64
}

// ReadBoxes implements BoxReader. With no refs it still asks the VM, for its
// own numbers. A box that is not running or carries no full id is never sent
// to the VM.
func (c VMCgroups) ReadBoxes(ctx context.Context, refs []BoxRef) (map[string]BoxRead, *VMRead, error) {
	out := make(map[string]BoxRead, len(refs))
	all := func(why string) (map[string]BoxRead, *VMRead, error) {
		for _, r := range refs {
			if _, done := out[r.Name]; !done {
				out[r.Name] = BoxRead{Unavailable: why}
			}
		}
		return out, &VMRead{MemConfigured: c.MemConfigured, Unavailable: why}, nil
	}
	if c.Gate == nil {
		// VMGate treats nil as Linux's "always running"; here it is a wiring
		// slip, and an unguarded colima ssh could meet a stopped VM.
		return all(unavailVMUnknown)
	}
	if running, known := c.Gate.Running(ctx); !running {
		if known {
			return all(unavailVMStopped)
		}
		return all(unavailVMUnknown)
	}
	var asked []boxvm.CgroupRef
	for _, r := range refs {
		switch {
		case r.Pid <= 0:
			out[r.Name] = BoxRead{Unavailable: unavailNotRunning}
		case !containerIDRe.MatchString(r.ID):
			out[r.Name] = BoxRead{Unavailable: unavailCgroupMismatch}
		default:
			asked = append(asked, boxvm.CgroupRef{Pid: r.Pid, ID: r.ID})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	sctx, cancel := context.WithTimeout(ctx, colimaSSHTimeout)
	defer cancel()
	raw, err := c.Script.BoxCgroups(sctx, asked)
	if err != nil {
		return all(unavailVMNoAnswer)
	}
	byID, vm := parseVMScript(raw)
	vm.MemConfigured = c.MemConfigured
	for _, r := range refs {
		if _, done := out[r.Name]; done {
			continue
		}
		if b, ok := byID[r.ID]; ok {
			out[r.Name] = b
		} else {
			out[r.Name] = BoxRead{Unavailable: unavailVMIncomplete}
		}
	}
	return out, vm, nil
}

// parseVMScript reads the box-cgroups script's answer (see boxvm.BoxCgroups):
// the boxes by container id, and the VM's own numbers. Lines outside the
// markers (colima and lima chatter) are ignored. An answer without its final
// `done` line makes every box and the VM "box VM answer incomplete"; a
// `cgroupv1` line makes every box "needs cgroup v2". Missing VM numbers give
// a reason, never a 0.
func parseVMScript(out string) (map[string]BoxRead, *VMRead) {
	boxes := map[string]BoxRead{}
	var (
		v1, done           bool
		cur                string // the id of the box being read
		files              cgroupFiles
		file               string
		nproc, df          string
		memTotal, memAvail string
	)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if cur != "" {
			switch {
			case line == "box "+cur+" end":
				if _, dup := boxes[cur]; !dup {
					boxes[cur] = BoxRead{Files: files}
				}
				cur = ""
			case strings.HasPrefix(line, "file ") && slices.Contains(cgroupFileNames, line[len("file "):]):
				file = line[len("file "):]
				files[file] = ""
			case file != "":
				files[file] += line + "\n"
			}
			continue
		}
		if line == "done" {
			done = true
			break
		}
		if line == "cgroupv1" {
			v1 = true
			continue
		}
		if f := strings.Fields(line); len(f) == 3 && f[0] == "box" && containerIDRe.MatchString(f[1]) {
			id := f[1]
			if _, dup := boxes[id]; dup {
				continue
			}
			switch f[2] {
			case "begin":
				cur, files, file = id, cgroupFiles{}, ""
			case "gone":
				boxes[id] = BoxRead{Unavailable: unavailNotRunning}
			case "mismatch":
				boxes[id] = BoxRead{Unavailable: unavailCgroupMismatch}
			case "unreadable":
				boxes[id] = BoxRead{Unavailable: unavailCgroupRead}
			case "nov2":
				boxes[id] = BoxRead{Unavailable: unavailCgroupV1}
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "nproc "); ok {
			nproc = v
		} else if v, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			memTotal = v
		} else if v, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
			memAvail = v
		} else if v, ok := strings.CutPrefix(line, "df "); ok {
			df = v
		}
	}
	if !done {
		for id := range boxes {
			boxes[id] = BoxRead{Unavailable: unavailVMIncomplete}
		}
		return boxes, &VMRead{Unavailable: unavailVMIncomplete}
	}
	if v1 {
		for id := range boxes {
			boxes[id] = BoxRead{Unavailable: unavailCgroupV1}
		}
	}
	return boxes, vmNumbers(nproc, memTotal, memAvail, df)
}

// vmNumbers builds the VM's read from the script's nproc, meminfo and df
// values. Cores and memory come together or not at all; the disk alone can
// be missing (no docker root yet).
func vmNumbers(nproc, memTotal, memAvail, df string) *VMRead {
	vm := &VMRead{}
	cores, err := strconv.Atoi(strings.TrimSpace(nproc))
	total, tok := parseKB(memTotal)
	avail, aok := parseKB(memAvail)
	if err != nil || cores < 1 || !tok || !aok || avail > total {
		vm.Unavailable = unavailVMRead
		return vm
	}
	vm.Cores, vm.MemTotal, vm.MemAvailable = cores, total, avail
	f := strings.Fields(df)
	if len(f) != 2 {
		vm.DiskUnavailable = unavailVMDisk
		return vm
	}
	size, sok := parseCount(f[0])
	free, fok := parseCount(f[1])
	if !sok || !fok || free > size {
		vm.DiskUnavailable = unavailVMDisk
		return vm
	}
	vm.DiskTotal, vm.DiskFree = size, free
	return vm
}

// parseKB parses the value of a /proc/meminfo line, "<n> kB", into bytes.
func parseKB(s string) (int64, bool) {
	f := strings.Fields(s)
	if len(f) != 2 || f[1] != "kB" {
		return 0, false
	}
	v, ok := parseCount(f[0])
	if !ok || v > (1<<63-1)/1024 {
		return 0, false
	}
	return v * 1024, true
}

// vmOf is the snapshot's VM part from a reader's VMRead, read at at.
func vmOf(r *VMRead, at time.Time) *VM {
	if r == nil {
		return nil
	}
	vm := &VM{At: at, MemConfigured: r.MemConfigured, Unavailable: r.Unavailable}
	if r.Unavailable != "" {
		return vm
	}
	vm.MemUsed = r.MemTotal - r.MemAvailable
	vm.DiskTotal, vm.DiskFree, vm.DiskUnavailable = r.DiskTotal, r.DiskFree, r.DiskUnavailable
	return vm
}
