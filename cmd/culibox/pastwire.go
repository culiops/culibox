package main

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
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

// pastKnown is what the list of past conversations may match a box folder with
// (session.Manager.SetPastKnown), asked at each look, so a project or a folder
// added since counts. A private copy is its project's own folder, and the folders
// of the record are the list's to add.
func pastKnown(projects func() []config.AgentConfig, roots, boxed func() []string, accounts func() []account.Resolved) func() ([]config.AgentConfig, []string, []string) {
	return func() ([]config.AgentConfig, []string, []string) {
		var names []string
		for _, a := range accounts() {
			names = append(names, a.Name)
		}
		return projects(), append(roots(), boxed()...), names
	}
}
