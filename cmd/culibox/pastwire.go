package main

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/culiops/culibox/internal/pastsessions"
)

// pastSessionsName is the record of past conversations in the data folder.
const pastSessionsName = "past-sessions.json"

// openPastSessions reads the record. One that cannot be read is no reason not to
// start: past conversations then ask again before they go on.
func openPastSessions(dataDir string) *pastsessions.Store {
	st := pastsessions.Open(filepath.Join(dataDir, pastSessionsName))
	if err := st.Err(); err != nil {
		log.Printf("%v; past conversations are listed from what is on disk", err)
	}
	return st
}

// runPastSessions writes the record as it changes. stop writes it once more and
// waits for that, but not for a disk that hangs.
func runPastSessions(st *pastsessions.Store) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		st.Run(ctx)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(retentionStopWait):
		}
	}
}
