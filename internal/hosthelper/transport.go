package hosthelper

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// errKind says what went wrong with a request to the broker.
type errKind int

const (
	badAddress errKind = iota // AGENTBOX_BROKER is not one
	tooLarge                  // the reply is over maxText
	noReply                   // no reply, or half of one
)

// brokerError is why a request has no reply. text never holds the session token
// or anything from the reply.
type brokerError struct {
	kind errKind
	text string
}

func (e *brokerError) Error() string {
	if e.kind == noReply {
		return "CuliBox broker unreachable (" + e.text + ")"
	}
	return e.text
}

// noSession is true when environ names no broker or no token to it.
func noSession(environ []string) bool {
	return getenv(environ, "AGENTBOX_BROKER") == "" || getenv(environ, "AGENTBOX_BROKER_TOKEN") == ""
}

// brokerAddr splits AGENTBOX_BROKER into what to dial and the Host header.
func brokerAddr(ep string) (network, addr, host string, err error) {
	if sock, ok := strings.CutPrefix(ep, "unix://"); ok {
		return "unix", sock, "localhost", nil
	}
	bad := &brokerError{badAddress, "bad AGENTBOX_BROKER " + quote(ep)}
	u, perr := url.Parse(ep)
	if perr != nil || u.Scheme == "" {
		return "", "", "", bad
	}
	if u.Scheme != "http" {
		return "", "", "", &brokerError{badAddress, "AGENTBOX_BROKER must be unix:// or http://"}
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil || u.Hostname() == "" {
		return "", "", "", bad
	}
	return "tcp", net.JoinHostPort(u.Hostname(), port), u.Host, nil
}

// post sends one POST to the session's broker, with its token, and returns the
// reply. body "" is a request without one. timeout is how long the broker may be
// silent, not how long the reply may take. An error is a *brokerError.
//
// It is a bare round trip on a transport of its own, not an http.Client: a
// redirect is a reply like any other, and a proxy from the env is not used. The
// token goes to the broker and nowhere else.
func post(environ []string, path, body string, timeout time.Duration) (status int, text string, err error) {
	network, addr, host, err := brokerAddr(getenv(environ, "AGENTBOX_BROKER"))
	if err != nil {
		return 0, "", err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	silence := time.AfterFunc(timeout, func() {
		cancel(errors.New("timed out after " + quote(timeout.Seconds()) + "s"))
	})
	defer silence.Stop()
	heard := func() { silence.Reset(timeout) }

	failed := func(err error) (int, string, error) {
		why := wireText(err)
		if cause := context.Cause(ctx); cause != nil {
			why = cause.Error() // the timeout
		}
		return 0, "", &brokerError{noReply, why}
	}
	var payload io.Reader
	if body != "" {
		payload = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+host+path, payload)
	if err != nil {
		return failed(err)
	}
	req.Header.Set("Authorization", "Bearer "+getenv(environ, "AGENTBOX_BROKER_TOKEN"))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			heard()
			return heardConn{c, heard}, nil
		},
		DisableKeepAlives:  true,
		DisableCompression: true,
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return failed(err)
	}
	defer resp.Body.Close()
	var got []byte
	chunk := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(chunk)
		got = append(got, chunk[:n]...)
		if tooLong(got) {
			return 0, "", &brokerError{tooLarge, "broker reply too large"}
		}
		if err == io.EOF {
			return resp.StatusCode, string(got), nil
		}
		if err != nil {
			return failed(err)
		}
	}
}

// heardConn tells when bytes moved, which is what a timeout on silence needs.
type heardConn struct {
	net.Conn
	heard func()
}

func (c heardConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.heard()
	}
	return n, err
}

func (c heardConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.heard()
	}
	return n, err
}

// wireText is a transport error as the scripts show it for the two a user meets
// (no socket there, nobody listening), and Go's own text for a connection that
// broke in another way. Anything else is about bytes that are not HTTP, and Go
// quotes those bytes: they can hold a credential, so they are not shown.
func wireText(err error) string {
	var op *net.OpError
	switch {
	case errors.As(err, &op):
		for _, no := range []syscall.Errno{syscall.ENOENT, syscall.ECONNREFUSED} {
			if op.Op == "dial" && op.Addr != nil && errors.Is(err, no) {
				return "connect " + unix.ErrnoName(no) + " " + op.Addr.String()
			}
		}
		return op.Error()
	case errors.Is(err, io.ErrUnexpectedEOF):
		return io.ErrUnexpectedEOF.Error()
	case errors.Is(err, io.EOF):
		return io.EOF.Error()
	}
	return "the request or the reply is not valid HTTP"
}

// brokerMessage is what a reply that is not 200 says: its error field, else its
// text, else its status.
func brokerMessage(text string, status int) string {
	msg := strings.TrimSpace(text)
	if v, ok := parseJSON(text); ok {
		msg = strOr(field(v, "error"), msg)
	}
	if msg == "" {
		msg = "broker returned HTTP " + strconv.Itoa(status)
	}
	return msg
}
