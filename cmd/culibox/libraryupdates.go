package main

import (
	"fmt"
	"net/http"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/web"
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

// libraryUpdates puts the store and the service behind web.LibraryUpdateService:
// the update state of a row, the update view, the two switches and the files of
// a stored version, all with the host's clock, library.DefaultUpdateWait and
// the config's switch for the daily check. This file is the one place that
// calls Store.Switch (TestSwitchIsCalledOnlyFromTheUpdateAdapter).
type libraryUpdates struct {
	st   *library.Store
	svc  *library.Service
	now  func() time.Time
	wait time.Duration
	on   func() bool
}

func newLibraryUpdates(cfg config.Config, st *library.Store, svc *library.Service) libraryUpdates {
	return libraryUpdates{st: st, svc: svc, now: time.Now, wait: library.DefaultUpdateWait, on: cfg.LibraryUpdateCheckOn}
}

var _ web.LibraryUpdateService = libraryUpdates{}

func (u libraryUpdates) State(e library.Entry) library.State {
	return library.StateOf(e, u.on(), u.now(), u.wait)
}

func (u libraryUpdates) On() bool { return u.on() }

// UpdateView is the entry whose ready version is on offer now, with what that
// version changes (library.Compare of the two stored copies). A shipped entry
// is ErrShipped, a name not added ErrNotFound, one with nothing on offer
// ErrNoUpdate.
func (u libraryUpdates) UpdateView(k library.Kind, name string) (library.Entry, library.Changes, error) {
	e, ok := u.st.Get(k, name)
	switch {
	case k != library.KindSkill && k != library.KindPlugin:
		return library.Entry{}, library.Changes{}, fmt.Errorf("%w: a %s has no updates", library.ErrNotFound, k)
	case !ok:
		return library.Entry{}, library.Changes{}, fmt.Errorf("%w: %s %s", library.ErrNotFound, k, name)
	case e.Origin == library.OriginShipped:
		return library.Entry{}, library.Changes{}, fmt.Errorf("%w: %s", library.ErrShipped, name)
	}
	if u.State(e).State != "offer" || e.Update == nil || e.Update.Ready == nil {
		return library.Entry{}, library.Changes{}, fmt.Errorf("%w: %s %s", library.ErrNoUpdate, k, name)
	}
	ready := e.Update.Ready
	if e.Version.Inventory == nil || ready.Inventory == nil {
		return library.Entry{}, library.Changes{}, fmt.Errorf("library: %s %s has no inventory to compare", k, name)
	}
	cur, err := u.st.VersionDir(k, name, e.Version.Commit)
	if err != nil {
		return library.Entry{}, library.Changes{}, err
	}
	next, err := u.st.VersionDir(k, name, ready.Commit)
	if err != nil {
		return library.Entry{}, library.Changes{}, err
	}
	ch, err := library.Compare(*e.Version.Inventory, *ready.Inventory, cur, next)
	if err != nil {
		return library.Entry{}, library.Changes{}, err
	}
	return e, ch, nil
}

// Switch updates to the ready version or goes back to the previous one, on the
// user's click (the web's two browser-only routes call it), and returns the
// entry afterwards.
func (u libraryUpdates) Switch(k library.Kind, name string, how library.SwitchKind, to string, review bool, actor string) (library.Entry, error) {
	if _, _, err := u.st.Switch(k, name, how, to, review, actor, u.now(), u.wait, u.on()); err != nil {
		return library.Entry{}, err
	}
	e, ok := u.st.Get(k, name)
	if !ok {
		return library.Entry{}, fmt.Errorf("%w: %s %s", library.ErrNotFound, k, name)
	}
	return e, nil
}

// Decline records that the user closed "What is new" without updating (the
// web's browser-only declined route calls it): one audit row, no switch.
func (u libraryUpdates) Decline(k library.Kind, name, to, actor string) error {
	return u.st.Decline(k, name, to, actor, u.now(), u.wait, u.on())
}

func (u libraryUpdates) FileAt(k library.Kind, name, commit, rel string) ([]byte, error) {
	return u.svc.FileAt(k, name, commit, rel)
}

// Health is the Library's part of GET /api/health: whether updates are
// checked, the added git skills and plugins with an update on offer, the
// added git skills that need a look (the source changed, or not reached for a
// week) and the added git skills and plugins in all. offers and look are
// counted independently, each from the row's state; an offer needs a reached
// check within library.OfferFresh, so today no row is in both. With updates off
// nothing is on offer or needs a look. The look line says "skills" (Words W35),
// so only a skill is counted there; a plugin that needs a look is on its own row
// of the Library tab.
func (u libraryUpdates) Health() (on bool, offers, look, entries int) {
	on = u.on()
	for _, e := range u.st.List() {
		if e.Origin != library.OriginAdded || (e.Kind != library.KindSkill && e.Kind != library.KindPlugin) || e.Source.Type != "git" {
			continue
		}
		entries++
		st := u.State(e)
		if st.State == "offer" {
			offers++
		}
		if e.Kind == library.KindSkill && (st.State == "source_changed" || st.Unreachable) {
			look++
		}
	}
	return on, offers, look, entries
}
