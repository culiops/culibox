package apps

import (
	"errors"
	"fmt"
	"slices"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/permission"
)

// Signer says how an app's step on a connection gets its credential now: the
// account and identity it signs in as, and how the credential is narrowed to
// actions. prev is the target of the app's latest record for that connection
// (nil: none).
type Signer interface {
	Target(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error)
}

// ProjectSigner is the Signer of the person's own sign-in: the identity the
// project's connection has now. A role is narrowed when it is assumed. A
// connection that uses its SSO rights directly is not narrowed, unless prev
// says AWS already narrowed it for this same account and identity: that is
// never taken back by itself.
func ProjectSigner(project func(string) (needs.Project, error)) Signer {
	return projectSigner{project}
}

type projectSigner struct {
	project func(string) (needs.Project, error)
}

func (s projectSigner) Target(project, connection, _ string, actions []string, prev *permission.Target) (permission.Target, error) {
	if s.project == nil {
		return permission.Target{}, errors.New("apps: no project reader")
	}
	p, err := s.project(project)
	if err != nil {
		return permission.Target{}, err
	}
	at := slices.IndexFunc(p.AWSConnections, func(c needs.AWSConn) bool { return c.Name == connection })
	if at < 0 {
		return permission.Target{}, fmt.Errorf("apps: the project has no connection %q", connection)
	}
	c := p.AWSConnections[at]
	if c.AccountID == "" || c.Identity == "" {
		return permission.Target{}, fmt.Errorf("apps: the account or the identity of the connection %q cannot be read", connection)
	}
	t := permission.Target{Provider: permission.ProviderAWS, Connection: c.Name, Account: c.AccountID, Identity: c.Identity,
		Region: c.Region, Actions: slices.Clone(actions)}
	switch c.Kind {
	case needs.KindAssumeRole:
		t.NarrowedBy = permission.PerTask
	case needs.KindSSODirect:
		t.NarrowedBy = permission.NotNarrowed
		if prev != nil && prev.NarrowedBy == permission.PerTask && prev.Provider == t.Provider &&
			prev.Account == t.Account && prev.Identity == t.Identity {
			t.NarrowedBy = permission.PerTask
		}
	default:
		return permission.Target{}, fmt.Errorf("apps: the connection %q has a kind that is not known", connection)
	}
	return t, nil
}
