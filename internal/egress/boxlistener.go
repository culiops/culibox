package egress

import (
	"context"
	"net"
	"net/http"
)

// Each request has to say which box it comes from. There are two ways:
//
//   - Its listener. On Linux a box has no network, only a unix socket of its
//     own, so the socket a request arrives on names the box (boxListener). That
//     answer is final: no address, no docker call.
//   - Its address, for macOS (the relay's PROXY line) and for Linux boxes from
//     before the sockets, whose requests arrive on the TCP listener.
//
// A request with neither is refused.

// boxListener is the listener of one box's own socket.
type boxListener struct {
	net.Listener
	box string
}

type boxKey struct{}

// boxContext is http.Server.BaseContext: the box of the listener goes into the
// context of every request served from it.
func boxContext(l net.Listener) context.Context {
	if b, ok := l.(*boxListener); ok {
		return context.WithValue(context.Background(), boxKey{}, b.box)
	}
	return context.Background()
}

// listenerBox is the box whose own socket the request arrived on, "" for a
// request from the TCP listener.
func listenerBox(r *http.Request) string {
	b, _ := r.Context().Value(boxKey{}).(string)
	return b
}

// serveBox serves box's own socket until l or the proxy is closed.
func (p *Proxy) serveBox(l net.Listener, box string) error {
	return p.srv.Serve(&boxListener{Listener: l, box: box})
}

// knownSource: the request comes from a box's own socket, or from an address on
// the egress network.
func (p *Proxy) knownSource(r *http.Request) bool {
	return listenerBox(r) != "" || p.sourceAllowed(r.RemoteAddr)
}

// fromBox: the request comes from box itself. A box's own socket decides alone.
func (p *Proxy) fromBox(r *http.Request, box string) bool {
	if from := listenerBox(r); from != "" {
		return from == box
	}
	return p.boxSourceAllowed(r.Context(), box, r.RemoteAddr)
}
