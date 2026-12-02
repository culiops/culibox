//go:build uidemo

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/health"
)

// A UI demo for the Health tab and the disk banner (#256): fake disks and a
// fake docker with the mockup's numbers, so the page can be checked in a
// browser. Never part of a release build.
//
//	AB_UIDEMO_HEALTH = ok | low | critical | atcap
//	(low: 8.4 GiB free of the 96 GiB data disk; critical: 0.9 GiB; ok: 30 GiB;
//	atcap: ok disks, and the live sessions as the mockup's boxed-at-cap,
//	host and boxed ones, see uidemo_health_boxes.go)

func init() { uidemoHealth = uidemoHealthOptions }

const demoGiB = int64(1) << 30

// uidemoHealthOptions swaps the health service's sources for fakes. An unknown
// value leaves o as it is.
func uidemoHealthOptions(o *health.Options) {
	mode := os.Getenv("AB_UIDEMO_HEALTH")
	var free int64
	switch mode {
	case "":
		return
	case "ok", "atcap":
		free = 30 * demoGiB
	case "low":
		free = 84 * demoGiB / 10
	case "critical":
		free = 9 * demoGiB / 10
	default:
		log.Printf("uidemo: AB_UIDEMO_HEALTH=%q is not ok, low, critical or atcap; health left as it is", mode)
		return
	}
	if o.DataDir == "" {
		log.Print("uidemo: health demo needs a data folder")
		return
	}
	// Docker's root must pass DockerRootDir's own check (a real folder here).
	// The folders sit beside the data folder, never inside it (the guard in
	// paths_guard_test.go wants every location derived from the data root).
	root := filepath.Clean(o.DataDir) + "-uidemo-health"
	dockerRoot := filepath.Join(root, "docker")
	clones := filepath.Join(root, "clones")
	for _, d := range []string{dockerRoot, clones} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Printf("uidemo: %v", err)
			return
		}
	}
	o.Stat = func(path string) (int64, int64, uint64, error) {
		if p := filepath.Clean(path); p == clones || strings.HasPrefix(p, clones+string(filepath.Separator)) {
			return 212 * demoGiB, 458 * demoGiB, 2, nil
		}
		return free, 96 * demoGiB, 1, nil // the data folder and docker's root share one disk
	}
	o.CloneDirs = func() []string { return []string{clones} }
	dd := demoDocker{root: dockerRoot}
	if mode == "atcap" {
		boxes := newDemoBoxes()
		dd.boxes = boxes
		o.Boxes = boxes
		o.SessionBoxes = demoSessionBoxes(o.SessionBoxes, o.SessionPids)
	}
	o.Docker = dd
	o.DockerView = func(context.Context) (box.DaemonView, error) {
		return box.DaemonView{OperatingSystem: "Ubuntu", Name: "demo", Endpoint: "unix:///var/run/docker.sock"}, nil
	}
	log.Printf("uidemo: health demo %q (fake disks and docker)", mode)
}

// demoDocker answers the fixed argv the health service sends with the numbers
// of the mockup (docs/handover/box/256-130-mockup).
type demoDocker struct {
	root  string
	boxes *demoBoxes // non-nil (atcap): answers inspect and top
}

func (d demoDocker) Stdout(_ context.Context, args []string) (string, error) {
	if d.boxes != nil && len(args) > 0 {
		switch args[0] {
		case "inspect":
			return d.boxes.inspect(args)
		case "top":
			return d.boxes.top(args)
		}
	}
	key := strings.Join(args[:min(len(args), 2)], " ")
	switch key {
	case "info --format":
		return d.root + "\n", nil
	case "system df":
		return `{"Active":"3","Reclaimable":"14.5GB (66%)","Size":"21.7GB","TotalCount":"9","Type":"Images"}
{"Active":"1","Reclaimable":"0B (0%)","Size":"1.2GB","TotalCount":"2","Type":"Containers"}
{"Active":"2","Reclaimable":"0B (0%)","Size":"1.1GB","TotalCount":"4","Type":"Local Volumes"}
{"Active":"0","Reclaimable":"3.1GB","Size":"3.1GB","TotalCount":"40","Type":"Build Cache"}
`, nil
	case "image ls":
		return "aaa 5.2GB\nbbb 3GB\n", nil // CuliBox images: 8.2 GB
	case "ps -a":
		return "600MB (virtual 4GB)\n300MB (virtual 4GB)\n", nil // box containers: 0.9 GB
	}
	return "", fmt.Errorf("uidemo docker: unexpected call %q", key)
}
