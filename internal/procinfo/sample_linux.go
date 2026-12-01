//go:build linux

package procinfo

import (
	"os"
	"strconv"
)

// Sample reads every process once from /proc/<pid>/stat. A process that exits
// mid-pass, or whose stat does not parse, is skipped.
func Sample() ([]Proc, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, err
	}
	btime, err := parseBtime(string(b))
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	page := int64(os.Getpagesize())
	out := make([]Proc, 0, len(ents))
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		s, err := stat(pid)
		if err != nil {
			continue
		}
		p, err := parseStat(s, btime, page)
		if err != nil {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}
