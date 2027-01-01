package netlimit

import (
	"net"
	"sync"
)

// Shared is one limit on open connections over several listeners.
//
// Listener takes its place before it accepts, so every listener that waits for
// a connection holds one. That is right for one listener and wrong for many:
// with one socket for each box, quiet boxes would use up the places of busy
// ones. Shared takes the place after the accept, so at most one connection for
// each listener waits beyond the limit, accepted but not yet handed on.
type Shared struct{ sem chan struct{} }

// NewShared is a limit of n connections.
func NewShared(n int) *Shared { return &Shared{sem: make(chan struct{}, n)} }

// Listener returns l under the limit. Closing it also ends an Accept that waits
// for a place, and closes the connection that waited.
func (s *Shared) Listener(l net.Listener) net.Listener {
	return &sharedListener{Listener: l, sem: s.sem, done: make(chan struct{})}
}

type sharedListener struct {
	net.Listener
	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func (l *sharedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	select {
	case l.sem <- struct{}{}:
		return &limitedConn{Conn: c, release: func() { <-l.sem }}, nil
	case <-l.done:
		c.Close()
		return nil, net.ErrClosed
	}
}

func (l *sharedListener) Close() error {
	err := l.Listener.Close()
	l.closeOnce.Do(func() { close(l.done) })
	return err
}
