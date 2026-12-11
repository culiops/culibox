package main

import (
	"net/http"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
)

const (
	// libraryUpdatesFirst is the wait before the first pass: a daemon restarted
	// in a loop must not ask every skill source each time.
	libraryUpdatesFirst = 5 * time.Minute
	// libraryUpdatesTick is how often the pass runs; each source is checked at
	// most once a day (library.CheckEvery), so most passes do nothing.
	libraryUpdatesTick = time.Hour
	// libraryUpdatesProbeTimeout bounds the client of one source probe, the
	// same bound ProbeSource puts on its request.
	libraryUpdatesProbeTimeout = 15 * time.Second
)

// startLibraryUpdates runs the daily check of the Library's git skills (design
// §22.2) in the background and returns the step that cancels it and waits
// (bounded) for it. f is the Library service's own fetcher (Service.Fetcher),
// so the pass uses the same git, fetch folder and dialer, and is off when
// adding skills from a repository is off. Its probe client pins the same
// dialer. Whether it may run is library_update_check, read at start.
func startLibraryUpdates(cfg config.Config, st *library.Store, f library.Fetcher, logf func(string, ...any)) (stop func()) {
	d := f.Dialer
	c := &library.Checker{
		Store:   st,
		Fetcher: f,
		Client: func(host string) *http.Client {
			return egress.PinnedClient(host, d, libraryUpdatesProbeTimeout)
		},
		Now:  time.Now,
		Wait: library.DefaultUpdateWait,
		On:   cfg.LibraryUpdateCheckOn,
		Logf: logf,
	}
	return runImageCheck(c.Pass, libraryUpdatesFirst, libraryUpdatesTick)
}
