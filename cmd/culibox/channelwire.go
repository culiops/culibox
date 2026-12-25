package main

// Chat channels (internal/channel), wired to the rest of serve: the sessions and
// the apps that have something to tell, the encrypted store, the projects, and
// the audit log.

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/broker"
	chat "github.com/culiops/culibox/internal/channel" // main has a variable channel
	"github.com/culiops/culibox/internal/channel/telegram"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

const (
	// channelKind is the cred_audit kind of these rows (auditlog.channelParts).
	channelKind = "channel"
	// channelStopWait is the longest a stop of CuliBox waits for the channels.
	channelStopWait = 10 * time.Second
)

// uidemoTelegram is set only by the uidemo-tagged file: the address of a made-up
// Telegram server. nil in every normal build, which knows only the real one.
var uidemoTelegram func() string

// channelDeps is what serve hands the channels.
type channelDeps struct {
	dataDir  string
	sessions remoteSessions
	apps     *appsEngine                 // what the apps have to tell; nil: nothing
	projects func() []config.AgentConfig // web.ProfileManager.All
	secrets  chat.Secrets
	store    func() secretstore.Status
	audit    web.CredRecorder
	logf     func(string, ...any)
	drivers  []chat.Driver // tests only; nil: Telegram
}

// chatChannels is the service with what serve does to it. A nil one is no
// channels at all.
type chatChannels struct{ *chat.Service }

// newChannels opens the channels and starts nothing yet. A database that cannot
// be opened costs the channels only: the log has the reason and the rest of
// CuliBox runs.
func newChannels(d channelDeps) *chatChannels {
	drivers := d.drivers
	if drivers == nil {
		var opt telegram.Options
		if uidemoTelegram != nil {
			opt.Base = uidemoTelegram()
		}
		drivers = []chat.Driver{telegram.Driver(opt)}
	}
	svc, err := chat.New(chat.Deps{
		Path:    filepath.Join(d.dataDir, "channels.db"),
		Sources: []chat.Source{channelSessions{d.sessions}, newChannelApps(d.apps)},
		Drivers: drivers,
		Secrets: d.secrets,
		Store:   channelStoreState(d.store),
		Projects: func() []chat.Project {
			return channelProjects(d.projects(), func(project string) []chat.App { return channelAppsOf(d.apps, project) })
		},
		Audit: func(action, name, actor, detail string) error {
			return d.audit.RecordCred(broker.CredEvent{Kind: channelKind, Action: action, Name: name, Actor: actor, Detail: detail})
		},
		Logf: d.logf,
	})
	if err != nil {
		d.logf("chat channels are off: %v", err)
		return nil
	}
	return &chatChannels{svc}
}

// serveOn gives the web server the service, never a typed nil.
func (c *chatChannels) serveOn(srv *web.Server) {
	if c != nil {
		srv.Channels = c.Service
	}
}

// connected says whether a bot is connected: its token is in the store.
func (c *chatChannels) connected() bool {
	return c != nil && slices.ContainsFunc(c.View().Channels, func(v chat.ChannelView) bool { return v.State != chat.StateOff })
}

func (c *chatChannels) start() {
	if c != nil {
		c.Start(context.Background())
	}
}

// stop ends the channels and waits for an answer that is on its way into a
// session, but not for ever.
func (c *chatChannels) stop() {
	if c == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Stop()
	}()
	select {
	case <-done:
	case <-time.After(channelStopWait):
	}
}

// channelStoreState is the encrypted store as a channel needs to know it. Where
// the key is in the Keychain nobody can lock the store by hand, and each look
// starts a program: there, a store that was found open stays open.
func channelStoreState(status func() secretstore.Status) func() chat.StoreState {
	var mu sync.Mutex
	var open *chat.StoreState
	return func() chat.StoreState {
		mu.Lock()
		defer mu.Unlock()
		if open != nil {
			return *open
		}
		s := status()
		st := chat.StoreState{Ready: s.Initialized, Locked: s.Locked || s.Unavailable != nil, Until: s.ExpiresAt, Locks: s.PassphraseMode}
		if st.Ready && !st.Locked && !st.Locks {
			open = &st
		}
		return st
	}
}

// channelProjects are the projects as the settings page lists them, by name. A
// shell is no agent and has nothing to say.
func channelProjects(all []config.AgentConfig, appsOn func(string) []chat.App) []chat.Project {
	out := []chat.Project{}
	for _, p := range all {
		if launcher.AcceptsCommand(p.Bin) {
			continue
		}
		on := appsOn(p.Name)
		if on == nil {
			on = []chat.App{}
		}
		out = append(out, chat.Project{Name: p.Name, MayHost: config.HostBlock(p) == "", Known: session.RemoteCapable(p.Bin), Apps: on})
	}
	slices.SortFunc(out, func(a, b chat.Project) int { return strings.Compare(a.Name, b.Name) })
	return out
}
