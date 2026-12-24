package apps

import (
	"errors"
	"fmt"
	"slices"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// ConnectionApp is an app that is on and uses an AWS connection.
type ConnectionApp struct {
	Project, App string
	Actions      []string // sorted, each once
	// Live: its record is one that Resign looks at, an approval in force or a
	// trial, and names this connection.
	Live bool
	// Role is the role that record names, "" when it signs in another way.
	Role string
	// Gone: its project does not exist any more. It cannot run, and nothing else
	// is said about it.
	Gone bool
}

// LiveRoles are the apps whose newest record is live and names a role of its own.
// Beside an error there can be some: those that could be read.
//
// It takes no lock of the service. A write window asks this, and whoever holds
// that lock may be reading a project from a folder that hangs. The store answers
// by itself: it waits at most 5 seconds for another writer (busy_timeout), and it
// lies in the data folder, where a window writes its audit row anyway.
func (s *Service) LiveRoles() ([]unattended.LiveRole, error) {
	list, err := s.cfg.Store.ListInstances()
	errs := []error{err}
	var out []unattended.LiveRole
	for _, in := range list {
		r, err := s.latest(in.ID)
		if err != nil || isLive(r) && damaged(r) {
			errs = append(errs, fmt.Errorf("the record of the app %s in the project %s cannot be read", in.App, in.Project))
			continue
		}
		if !isLive(r) {
			continue
		}
		for _, t := range r.Power.Targets {
			if t.NarrowedBy == permission.PremadeRole {
				out = append(out, unattended.LiveRole{Project: in.Project, App: in.App, Connection: t.Connection, Account: t.Account})
			}
		}
	}
	return out, errors.Join(errs...)
}

// OnConnection returns the apps that are on and use an AWS connection. An
// approved app counts with the actions of its approval, any other with those of
// its confirmed choices as the project gives them now. One of which that cannot
// be read is an error that names it: whoever sets up a sign-in for the apps must
// not miss one without a word. That is so only in a project that has the
// connection, or that cannot be read either: in any other the app cannot use it.
//
// An app whose project is gone is no such error, or it would keep every
// connection from being set up and checked. It is Gone, unless its newest record
// says that it does not use this connection.
func (s *Service) OnConnection(connection string) ([]ConnectionApp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now()
	var out []ConnectionApp
	for _, in := range list {
		if !in.Enabled {
			continue
		}
		bad := func(err error) error {
			return fmt.Errorf("what the app %s in the project %s needs cannot be read: %w", in.App, in.Project, err)
		}
		latest, err := s.latest(in.ID)
		if err != nil {
			return nil, bad(err)
		}
		a := ConnectionApp{Project: in.Project, App: in.App}
		var had *permission.Target
		approved := false
		if !damaged(latest) {
			approved = held(in, latest, now)
			if approved || isTrialOf(in, latest) {
				had = targetOf(&latest.Power, connection)
			}
		}
		if had != nil {
			a.Live, a.Actions = true, slices.Clone(had.Actions)
			if had.NarrowedBy == permission.PremadeRole {
				a.Role = had.Identity
			}
		}
		p, err := s.cfg.Project(in.Project)
		if errors.Is(err, ErrNoProject) {
			if latest == nil || damaged(latest) || targetOf(&latest.Power, connection) != nil {
				out = append(out, ConnectionApp{Project: in.Project, App: in.App, Gone: true})
			}
			continue
		}
		if err != nil && !approved {
			return nil, bad(err)
		}
		if !approved && slices.ContainsFunc(p.AWSConnections, func(c needs.AWSConn) bool { return c.Name == connection }) {
			m, err := ConfirmedManifest(in)
			if err != nil {
				return nil, bad(err)
			}
			res, _, err := LiveNeeds(m, p, in)
			if err != nil {
				return nil, bad(err)
			}
			var needed []string
			for _, st := range res.Sources {
				if src := m.Sources[st.Name]; st.On && st.AWS && src.AWS != nil && st.Connection == connection {
					needed = append(needed, src.AWS.Actions...)
				}
			}
			if len(needed) > 0 {
				a.Actions = needed
			}
		}
		if len(a.Actions) == 0 {
			continue // it does not use the connection
		}
		slices.Sort(a.Actions)
		a.Actions = slices.Compact(a.Actions)
		out = append(out, a)
	}
	return out, nil
}
