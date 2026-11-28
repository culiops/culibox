package session

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/abduco"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// createFailBackend is the fake backend whose Create fails, as abduco's does when
// CheckSocketPath refuses the session id.
type createFailBackend struct {
	*fakeBackend
	err error
}

func (b createFailBackend) Create(id, cwd string, argv, env []string) error { return b.err }

// The web layer picks a fixed sentence by errors.Is; the sentinel must survive
// the backend's Create, startProcess and Spawn.
func TestSpawnKeepsTheSocketPathSentinel(t *testing.T) {
	cause := fmt.Errorf("abduco socket path for session %q is 120 bytes, over the 103-byte limit on darwin: %w", "bash-1", abduco.ErrSocketPathTooLong)
	m := NewManager(tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeHost},
		createFailBackend{newFakeBackend(), cause}, 1<<16, time.Minute)
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "bash", Runtime: config.RuntimeHost})
	if !errors.Is(err, abduco.ErrSocketPathTooLong) {
		t.Fatalf("Spawn: %v, want the socket-path sentinel to survive", err)
	}
}
