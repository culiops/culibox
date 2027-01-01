package netlimit

import (
	"errors"
	"net"
	"testing"
	"time"
)

// dialAll opens one connection to each listener and keeps it open.
func dialHold(t *testing.T, l net.Listener) net.Conn {
	t.Helper()
	c, err := net.Dial(l.Addr().Network(), l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func listenTCP(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

type acceptResult struct {
	c   net.Conn
	err error
}

// acceptOne accepts once in the background.
func acceptOne(l net.Listener) <-chan acceptResult {
	ch := make(chan acceptResult, 1)
	go func() {
		c, err := l.Accept()
		ch <- acceptResult{c, err}
	}()
	return ch
}

func TestSharedCountsOverTwoListeners(t *testing.T) {
	s := NewShared(1)
	a, b := s.Listener(listenTCP(t)), s.Listener(listenTCP(t))

	dialHold(t, a)
	first := <-acceptOne(a)
	if first.err != nil {
		t.Fatal(first.err)
	}
	dialHold(t, b)
	second := acceptOne(b)
	select {
	case got := <-second:
		t.Fatalf("the second listener served a connection past the shared limit: %v", got)
	case <-time.After(200 * time.Millisecond):
	}
	first.c.Close()
	first.c.Close() // a second Close gives back no second place
	select {
	case got := <-second:
		if got.err != nil {
			t.Fatal(got.err)
		}
		defer got.c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("closing a connection on one listener did not free a place for the other")
	}
	dialHold(t, a)
	select {
	case got := <-acceptOne(a):
		t.Fatalf("a place was given back twice: %v", got)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestSharedIdleListenerHoldsNoPlace(t *testing.T) {
	s := NewShared(1)
	idle, busy := s.Listener(listenTCP(t)), s.Listener(listenTCP(t))
	acceptOne(idle) // waits in Accept, as the server does on every box's socket
	time.Sleep(50 * time.Millisecond)
	dialHold(t, busy)
	select {
	case got := <-acceptOne(busy):
		if got.err != nil {
			t.Fatal(got.err)
		}
		got.c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("a listener nobody connects to holds a place")
	}
}

func TestSharedCloseEndsTheWait(t *testing.T) {
	s := NewShared(1)
	a, b := s.Listener(listenTCP(t)), s.Listener(listenTCP(t))
	dialHold(t, a)
	if got := <-acceptOne(a); got.err != nil {
		t.Fatal(got.err)
	}
	client := dialHold(t, b)
	waiting := acceptOne(b)
	time.Sleep(50 * time.Millisecond)
	b.Close()
	select {
	case got := <-waiting:
		if !errors.Is(got.err, net.ErrClosed) {
			t.Fatalf("Accept = %v, want net.ErrClosed", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing the listener did not end an Accept that waits for a place")
	}
	client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("the connection that waited was not closed")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("the connection that waited was left open")
	}
}

func TestSharedForwardsHalfClose(t *testing.T) {
	l := NewShared(1).Listener(listenTCP(t))
	dialHold(t, l)
	got := <-acceptOne(l)
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.c.Close()
	cw, ok := got.c.(interface{ CloseWrite() error })
	if !ok || cw.CloseWrite() != nil {
		t.Fatal("the half-close is hidden by the wrapper")
	}
}
