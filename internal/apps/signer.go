package apps

import "github.com/culiops/culibox/internal/permission"

// Signer says how an app's step on a connection gets its credential now: the
// account and identity it signs in as, and how the credential is narrowed to
// actions. prev is the target of the app's latest record for that connection
// (nil: none).
type Signer interface {
	Target(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error)
}
