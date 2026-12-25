package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/channel"
)

// testBotToken is made up; joined, so that no scan of the repo takes it for a real one.
var testBotToken = "12345:" + strings.Repeat("A", 35)

// fakeChannels answers every press with err and notes it.
type fakeChannels struct {
	calls []string
	err   error
}

func (f *fakeChannels) note(s ...string) error {
	f.calls = append(f.calls, strings.Join(s, " "))
	return f.err
}

func (f *fakeChannels) View() channel.View {
	return channel.View{Channels: []channel.ChannelView{{Name: "telegram", Title: "Telegram", State: channel.StateOn}}, AwayMinutes: 10}
}
func (f *fakeChannels) Touch() { _ = f.note("touch") }
func (f *fakeChannels) Connect(ctx context.Context, name, token, actor string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("no end")
	}
	return f.note("connect", name, token, actor)
}
func (f *fakeChannels) Pair(name, actor string) (channel.PairCode, error) {
	return channel.PairCode{Link: "https://t.me/a_bot?start=" + strings.Repeat("x", 32), Expires: time.Unix(1, 0).UTC()}, f.note("pair", name, actor)
}
func (f *fakeChannels) Test(_ context.Context, name string) error { return f.note("test", name) }
func (f *fakeChannels) Pause(name, actor string) error            { return f.note("pause", name, actor) }
func (f *fakeChannels) Resume(name, actor string) error           { return f.note("resume", name, actor) }
func (f *fakeChannels) Disconnect(name, actor string) error {
	return f.note("disconnect", name, actor)
}
func (f *fakeChannels) SetLevels(name string, levels map[string]channel.Level, actor string) error {
	return f.note("levels", name, fmt.Sprint(levels), actor)
}
func (f *fakeChannels) SetHostOK(name string, on bool, actor string) error {
	return f.note("host", name, fmt.Sprint(on), actor)
}
func (f *fakeChannels) SetSwitch(name, project, app string, on bool, actor string) error {
	return f.note("switch", name, project, app, fmt.Sprint(on), actor)
}
func (f *fakeChannels) SetAddress(name, address, actor string) error {
	return f.note("address", name, address, actor)
}
func (f *fakeChannels) SetAway(minutes int) error { return f.note("away", fmt.Sprint(minutes)) }
func (f *fakeChannels) Forget(project string)     { _ = f.note("forget", project) }

// channelRoutes is every route of this file: a new one goes in here.
var channelRoutes = []struct{ method, path, body, call string }{
	{"GET", "/api/channels", "", ""},
	{"POST", "/api/channels/telegram/connect", `{"token":"` + testBotToken + `"}`, "connect telegram " + testBotToken + " web"},
	{"POST", "/api/channels/telegram/pair", "", "pair telegram web"},
	{"POST", "/api/channels/telegram/test", "{}", "test telegram"},
	{"POST", "/api/channels/telegram/pause", "", "pause telegram web"},
	{"POST", "/api/channels/telegram/resume", "", "resume telegram web"},
	{"POST", "/api/channels/telegram/disconnect", "", "disconnect telegram web"},
	{"PUT", "/api/channels/telegram/levels", `{"levels":{"a b":"read","c":"off"}}`, "levels telegram map[a b:read c:off] web"},
	{"PUT", "/api/channels/telegram/host", `{"on":true}`, "host telegram true web"},
	{"PUT", "/api/channels/telegram/switch", `{"project":"web","app":"1cost","on":true}`, "switch telegram web 1cost true web"},
	{"PUT", "/api/channels/telegram/address", `{"address":"https://culibox.example"}`, "address telegram https://culibox.example web"},
	{"PUT", "/api/channels/away", `{"minutes":15}`, "away 15"},
	{"POST", "/api/presence", "", "touch"},
}

// channelsDo gives the request to the handler of its path, as the server's mux does.
func channelsDo(srv *Server, method, path, body, origin string, kind credKind) *httptest.ResponseRecorder {
	h := srv.handleChannel
	switch path {
	case channelsPath:
		h = srv.handleChannels
	case presencePath:
		h = srv.handlePresence
	}
	return do(h, storeReq(method, path, body, origin, kind))
}

func TestChannelsAPI(t *testing.T) {
	for _, c := range channelRoutes {
		f := &fakeChannels{}
		origin := ""
		if c.method != "GET" {
			origin = "http://" + host
		}
		w := channelsDo(&Server{Channels: f}, c.method, c.path, c.body, origin, credCookie)
		want, status := `"state":"on"`, 200
		switch {
		case c.path == presencePath:
			want, status = "", 204
		case strings.HasSuffix(c.path, "/pair"):
			want = `"link":"https://t.me/a_bot?start=`
		}
		if w.Code != status || !strings.Contains(w.Body.String(), want) || (c.call != "" && !slices.Equal(f.calls, []string{c.call})) {
			t.Errorf("%s %s: %d %s, calls %q", c.method, c.path, w.Code, w.Body, f.calls)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: kept by the browser", c.path)
		}
		if strings.Contains(w.Body.String(), testBotToken) {
			t.Errorf("%s: the answer holds the token", c.path)
		}
	}
}

// An API token, another page or no origin does nothing on any route, not even a look.
func TestChannelsAPIBrowserOnly(t *testing.T) {
	for _, c := range channelRoutes {
		for name, r := range map[string]struct {
			origin string
			kind   credKind
		}{
			"token":        {"http://" + host, credBearer},
			"other origin": {"http://evil.example", credCookie},
			"no origin":    {"", credCookie},
		} {
			if name == "no origin" && c.method == "GET" {
				continue // what a GET of the page looks like
			}
			f := &fakeChannels{}
			w := channelsDo(&Server{Channels: f}, c.method, c.path, c.body, r.origin, r.kind)
			if w.Code != 403 || len(f.calls) != 0 || strings.Contains(w.Body.String(), "Telegram") {
				t.Errorf("%s %s, %s: %d %s, calls %q", c.method, c.path, name, w.Code, w.Body, f.calls)
			}
		}
	}
}

// Through the whole server: the login stands before every route, a bearer token
// gets in and is refused by the route, and without the service each is a 404.
func TestChannelsAPIRoutes(t *testing.T) {
	s, bearer := routedServer(t)
	s.AllowedHosts = []string{host}
	iw := httptest.NewRecorder()
	s.Session.Issue(iw, false)
	cookie := iw.Result().Cookies()[0]
	for _, on := range []bool{true, false} {
		if s.Channels = nil; on {
			s.Channels = &fakeChannels{}
		}
		h := s.Handler()
		for _, c := range channelRoutes {
			send := func(cred string) int {
				r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
				r.Host = host
				if c.method != "GET" {
					r.Header.Set("Origin", "http://"+host)
				}
				switch cred {
				case "cookie":
					r.AddCookie(cookie)
				case "bearer":
					r.Header.Set("Authorization", "Bearer "+bearer)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w.Code
			}
			want := 404
			if on {
				if want = 200; c.path == presencePath {
					want = 204
				}
			}
			if got := send("cookie"); got != want {
				t.Errorf("%s %s, service %v: %d, want %d", c.method, c.path, on, got, want)
			}
			if got := send("bearer"); got != 403 {
				t.Errorf("%s %s with an API token: %d", c.method, c.path, got)
			}
			if got := send(""); got != 401 && got/100 != 3 {
				t.Errorf("%s %s without a login: %d", c.method, c.path, got)
			}
		}
	}
}

// callErr is a driver's error of a call to its service.
type callErr struct{}

func (callErr) Error() string { return "no connection" }
func (callErr) Unsent() bool  { return true }

func TestChannelsAPIErrors(t *testing.T) {
	var logged bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(old) })
	secret := errors.New("Post https://api.example/bot" + testBotToken + "/getMe: no such file")
	for _, c := range []struct {
		act    string
		err    error
		status int
		code   string
	}{
		{"pair", channel.ErrNoChannel, 404, "no_channel"},
		{"test", channel.ErrNotConnected, 409, "not_connected"},
		{"connect", channel.ErrConnected, 409, "connected"},
		{"test", channel.ErrNotPaired, 409, "not_paired"},
		{"connect", channel.ErrNoStore, 409, "no_store"},
		{"connect", fmt.Errorf("kept: %w", channel.ErrStoreLocked), 423, "store_locked"},
		{"connect", channel.ErrBadLevel, 400, "bad_level"},
		{"connect", channel.ErrBadProject, 400, "bad_project"},
		{"connect", channel.ErrBadAddress, 400, "bad_address"},
		{"connect", channel.ErrBadAway, 400, "bad_away"},
		{"connect", channel.ErrBadToken, 400, "bad_token"},
		{"connect", channel.ErrToken, 400, "token_refused"},
		{"connect", &net.OpError{Op: "dial", Err: errors.New("no route " + testBotToken)}, 502, "unreachable"},
		{"connect", context.DeadlineExceeded, 502, "unreachable"},
		{"test", callErr{}, 502, "unreachable"},
		{"test", channel.ErrTaken, 409, "failed"},
		{"pair", channel.ErrUnreachable, 502, "unreachable"},
		{"pause", errors.New("the audit log is full"), 500, "failed"},
		{"connect", secret, 500, "failed"},
	} {
		w := channelsDo(&Server{Channels: &fakeChannels{err: c.err}}, "POST", "/api/channels/telegram/"+c.act, `{"token":" `+testBotToken+` "}`, "http://"+host, credCookie)
		var got struct{ Error, Code string }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != c.status || got.Code != c.code || !strings.HasSuffix(got.Error, ".") {
			t.Errorf("%s with %v: %d %s", c.act, c.err, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), testBotToken) {
			t.Errorf("%s with %v: the answer holds the token", c.act, c.err)
		}
	}
	if !strings.Contains(logged.String(), "bot(token)/getMe") || strings.Contains(logged.String(), testBotToken) {
		t.Errorf("the log: %s", logged.String())
	}

	// What is no request of the page never gets to the service, and is not repeated.
	for _, c := range [][3]string{
		{"POST", "telegram/connect", "{"},
		{"POST", "telegram/connect", `{"token":"` + testBotToken + `","more":1}`},
		{"POST", "telegram/connect", `{"token":"` + strings.Repeat("x", channelsConnectBodyMax) + `"}`},
		{"PUT", "telegram/levels", `{"levels":["read"]}`},
		{"PUT", "away", `{"minutes":"15"}`},
		{"PUT", "telegram/connect", `{"token":"` + testBotToken + `"}`},
		{"POST", "telegram/levels", "{}"},
		{"PUT", "telegram/away", `{"minutes":15}`},
		{"POST", "telegram/nothing", "{}"},
		{"POST", "telegram", "{}"},
		{"GET", "telegram", ""},
		{"DELETE", "telegram", ""},
		{"POST", "", ""},
	} {
		f := &fakeChannels{}
		w := channelsDo(&Server{Channels: f}, c[0], channelsSubPath+c[1], c[2], "http://"+host, credCookie)
		if w.Code/100 != 4 || len(f.calls) != 0 || strings.Contains(w.Body.String()+logged.String(), testBotToken) {
			t.Errorf("%s %s %.30q: %d %s, calls %q", c[0], c[1], c[2], w.Code, w.Body, f.calls)
		}
	}
}

// The rows are the QR code itself: square, with the three finder squares in its
// corners and nothing around them.
func TestChannelsQR(t *testing.T) {
	rows := qrRows("https://t.me/my_culibox_bot?start=" + strings.Repeat("aB-_", 8))
	n := len(rows)
	if n < 21 || slices.ContainsFunc(rows, func(r string) bool { return len(r) != n || strings.Trim(r, "01") != "" }) {
		t.Fatalf("not a square of modules: %q", rows)
	}
	if e := "1111111"; !strings.HasPrefix(rows[0], e) || !strings.HasSuffix(rows[0], e) || !strings.HasPrefix(rows[n-1], e) || strings.HasSuffix(rows[n-1], e) {
		t.Errorf("no finder squares: %q", rows)
	}
	if rows = qrRows(strings.Repeat("x", 5000)); rows == nil || len(rows) != 0 {
		t.Errorf("a text that does not fit: %q", rows)
	}
}
