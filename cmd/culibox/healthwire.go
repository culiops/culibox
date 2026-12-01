package main

import (
	"context"
	"runtime"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/health"
	"github.com/culiops/culibox/internal/procinfo"
	"github.com/culiops/culibox/internal/web"
)

// newHealthService wires the health service (#256) to this daemon's sources.
// vmState must be the web API's cached VM-state answer (API.VMStateCached),
// never the raw colima hook. layer == nil (no box layer) = no docker and no VM.
// sessionPids lists each live session's abduco server pid (abduco.Adapter.SessionPids);
// start is when the daemon started. The clone folders are read from the profiles on
// each call (in memory).
func newHealthService(cfg config.Config, dataDir, version string, layer *boxLayer, pm *web.ProfileManager, vmState func(context.Context) string, sessionPids func() map[string]int, start time.Time) *health.Service {
	o := health.Options{
		DataDir:     dataDir,
		Version:     version,
		Instance:    cfg.BoxInstance(),
		AnalyticsDB: cfg.Analytics.DBPath,
		Darwin:      runtime.GOOS == "darwin",
		Procs:       procinfo.Sample,
		SessionPids: sessionPids,
		Start:       start,
		CloneDirs: func() []string {
			var dirs []string
			for _, a := range pm.All() {
				if a.CloneOf != "" && a.DefaultCwd != "" {
					dirs = append(dirs, a.DefaultCwd)
				}
			}
			return dirs
		},
	}
	if layer != nil {
		o.Docker = layer.cli
		o.DockerView = func(ctx context.Context) (box.DaemonView, error) { return layer.cli.DaemonView(ctx) }
		o.VMState = vmState
	}
	if uidemoHealth != nil {
		uidemoHealth(&o) // nil unless a `-tags uidemo` build asks for it
	}
	return health.New(o)
}
