package apps

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// The role CuliBox makes for one app on a connection that runs without a sign-in.
// The approval names it, and what signs in is then that role or nothing: neither a
// setup that broke nor one that was turned off gives the app the person's sign-in.

// OwnRole.State.
const (
	OwnRoleOn         = "on"
	OwnRoleNotCovered = "not_covered" // the file that is applied has no role for it
	OwnRoleOff        = "off"         // turned off, and the approval still names the role
	OwnRoleBroken     = "broken"
)

// OwnRole is how one connection stands that an app signs in to with its own role.
type OwnRole struct {
	Connection string `json:"connection"`
	State      string `json:"state"`
	Text       string `json:"text,omitempty"` // why it does not work, and what to press; "" when on
}

// SignsAsOwnRole reports whether what p says of connection is the app's own role, so
// that nobody has to sign in to it.
func SignsAsOwnRole(p *permission.Power, connection string) bool {
	t := targetOf(p, connection)
	return t != nil && t.NarrowedBy == permission.PremadeRole
}

// OwnRoles are the connections of p that app signs in to with its own role, as they
// stand now.
func (s *Service) OwnRoles(app string, p permission.Power) []OwnRole {
	var out []OwnRole
	for _, t := range p.Targets {
		if t.NarrowedBy != permission.PremadeRole {
			continue
		}
		o := OwnRole{Connection: t.Connection, State: OwnRoleOn}
		if _, err := s.ownRole(t, app); err != nil {
			switch o.State = OwnRoleBroken; {
			case errors.Is(err, unattended.ErrNotCovered):
				o.State = OwnRoleNotCovered
			case errors.Is(err, unattended.ErrOff):
				o.State = OwnRoleOff
			}
			o.Text = ownRoleWords(err)
		}
		out = append(out, o)
	}
	return out
}

// OwnRoleTrouble is the first reason why an own role in p cannot be used by app now,
// "" for none.
func (s *Service) OwnRoleTrouble(app string, p permission.Power) string {
	for _, o := range s.OwnRoles(app, p) {
		if o.Text != "" {
			return o.Text
		}
	}
	return ""
}

// ownRole is what a step of app signs in with for t, the target of its record. Every
// error is a *broker.AppRoleError.
func (s *Service) ownRole(t permission.Target, app string) (*broker.UnattendedRole, error) {
	if s.cfg.AppRole == nil {
		return nil, &broker.AppRoleError{Connection: t.Connection, Err: unattended.ErrOff}
	}
	r, err := s.cfg.AppRole(t, app)
	switch {
	case err != nil:
		return nil, &broker.AppRoleError{Connection: t.Connection, Err: err}
	case r == nil || r.Connection != t.Connection || r.RoleARN != t.Identity || r.App != app:
		return nil, &broker.AppRoleError{Connection: t.Connection, Err: fmt.Errorf("%w: it answered with another role", unattended.ErrNotCovered)}
	}
	return r, nil
}

// AppRole is the role that the record says connection signs in with, nil when that is
// the person's sign-in.
func (a approvals) AppRole(requestID, connection string) (*broker.UnattendedRole, error) {
	r, err := a.request(requestID)
	if err != nil {
		return nil, Refused(err, time.Time{})
	}
	now := a.s.cfg.Now()
	if closedWhy(r) != nil {
		return nil, Refused(a.closedWhy(r, now), endedAt(r, now))
	}
	n, err := narrowingOf(r, connection)
	if err != nil || n != permission.PremadeRole {
		return nil, Refused(err, time.Time{})
	}
	role, err := a.s.ownRole(*targetOf(&r.Power, connection), r.App)
	return role, Refused(err, time.Time{})
}

// signingWords say why it is not known how an app signs in, or what it may read on
// GitHub.
func signingWords(err error) string {
	if words := ownRoleWords(err); words != "" {
		return words
	}
	if errors.Is(err, errGitHubPower) {
		return ReasonGitHubUnknown
	}
	return ReasonSigningUnknown
}

// ownRoleWords say why the app's own role gives nothing, and what to press; "" for an
// error that is not about one. What AWS or the disk said is for the audit row.
func ownRoleWords(err error) string {
	var e *broker.AppRoleError
	if !errors.As(err, &e) {
		return ""
	}
	conn := e.Connection
	switch {
	case errors.Is(err, unattended.ErrNotCovered):
		return fmt.Sprintf("The AWS file that is applied does not cover this app on the connection %q: apply the updated file, then press Check and Turn on, or press Turn off", conn)
	case errors.Is(err, unattended.ErrOff):
		return fmt.Sprintf("Running without a sign-in is off for the connection %q, but this app is still approved for it: press Turn off again, or confirm the app", conn)
	case errors.Is(err, unattended.ErrTurningOn), errors.Is(err, unattended.ErrStopping):
		return upperFirst(e.Err.Error())
	case errors.Is(err, unattended.ErrRefused):
		return fmt.Sprintf("AWS did not let this app in on the connection %q without a sign-in: press Fix or Turn off for it under Credentials", conn)
	case errors.Is(err, unattended.ErrClock):
		return fmt.Sprintf("This computer's clock is wrong, so AWS did not let this app in on the connection %q: set the date and time, then run the app again", conn)
	case errors.Is(err, unattended.ErrNoKey):
		return fmt.Sprintf("CuliBox's key for the connection %q is not on this computer any more: press Fix or Turn off for it under Credentials", conn)
	case errors.Is(err, unattended.ErrBroken), errors.Is(err, unattended.ErrLost):
		return fmt.Sprintf("%s. Press Fix or Turn off for the connection %q under Credentials", strings.TrimRight(upperFirst(e.Err.Error()), "."), conn)
	}
	return fmt.Sprintf("AWS could not be asked for this app's access to the connection %q just now: run the app again, or press Turn off for it under Credentials", conn)
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
