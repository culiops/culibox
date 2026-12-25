package web

// The page's side of chat channels (internal/channel): one view, the presses of
// Settings › Telegram, and the page's word that somebody uses CuliBox. All of it
// is for this page's signed-in browser only, the view too: a holder of an API
// token (an agent among them) must not connect a bot, pair, or raise a level.
//
// The bot token passes through connect. It is in no answer and no log line.

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/culiops/culibox/internal/channel"
)

const (
	channelsPath           = "/api/channels"
	channelsSubPath        = "/api/channels/"
	presencePath           = "/api/presence"
	channelsBodyMax        = 64 << 10 // a level for each project
	channelsConnectBodyMax = 1 << 10  // one bot token
	// channelsCallMax is how long a press that asks the chat service may take.
	channelsCallMax        = 30 * time.Second
	channelsBrowserOnlyMsg = "chat channels need this page's signed-in browser session"
)

// ChannelsService is *channel.Service.
type ChannelsService interface {
	View() channel.View
	Touch()
	Connect(ctx context.Context, name, token, actor string) error
	Pair(name, actor string) (channel.PairCode, error)
	Test(ctx context.Context, name string) error
	Pause(name, actor string) error
	Resume(name, actor string) error
	Disconnect(name, actor string) error
	SetLevels(name string, levels map[string]channel.Level, actor string) error
	SetHostOK(name string, on bool, actor string) error
	SetSwitch(name, project, app string, on bool, actor string) error
	SetAddress(name, address, actor string) error
	SetAway(minutes int) error
	// Forget drops the levels and switches of a project that was deleted. It is
	// called under the ProfileManager's lock.
	Forget(project string)
}

// channelsGate says whether r may use a channels route, and answers it when not.
func (s *Server) channelsGate(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		// A same-origin GET carries no Origin, which browserOnly asks for.
		if credKindOf(r) != credCookie || !sameOrigin(r) {
			writeErr(w, http.StatusForbidden, channelsBrowserOnlyMsg)
			return false
		}
	} else if !browserOnly(w, r, channelsBrowserOnlyMsg) {
		return false
	}
	if s.Channels == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return false
	}
	return true
}

// handlePresence serves POST /api/presence: somebody uses this page, so nothing
// is sent to a phone for a while. It keeps no record.
func (s *Server) handlePresence(w http.ResponseWriter, r *http.Request) {
	if !s.channelsGate(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.Channels.Touch()
	w.WriteHeader(http.StatusNoContent)
}

// handleChannels serves GET /api/channels.
func (s *Server) handleChannels(w http.ResponseWriter, r *http.Request) {
	if !s.channelsGate(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, s.Channels.View())
}

// channelPairBody is the answer of pair: the link, and the same link as rows of
// QR modules ("1" is dark) without the quiet zone around them.
type channelPairBody struct {
	channel.PairCode
	QR []string `json:"qr"`
}

// handleChannel serves POST /api/channels/{name}/connect, /pair, /test, /pause,
// /resume and /disconnect, PUT /api/channels/{name}/levels, /host, /switch and
// /address, and PUT /api/channels/away. pair answers with the link; every other
// one with the new view.
func (s *Server) handleChannel(w http.ResponseWriter, r *http.Request) {
	if !s.channelsGate(w, r) {
		return
	}
	name, act, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), channelsSubPath), "/")
	name, err := url.PathUnescape(name)
	if err != nil || name == "" || act == "away" {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if name == "away" && act == "" { // of all channels, so no channel can have this name
		name, act = "", "away"
	}
	var body struct {
		Token   string                   `json:"token"`
		Levels  map[string]channel.Level `json:"levels"`
		On      bool                     `json:"on"`
		Project string                   `json:"project"`
		App     string                   `json:"app"`
		Address string                   `json:"address"`
		Minutes int                      `json:"minutes"`
	}
	limit := int64(channelsBodyMax)
	if act == "connect" {
		limit = channelsConnectBodyMax
	}
	if (r.Method == http.MethodPost || r.Method == http.MethodPut) && r.ContentLength != 0 && !decodeBodyMax(w, r, &body, limit) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), channelsCallMax)
	defer cancel()
	c := s.Channels
	switch r.Method + " " + act {
	case "POST connect":
		err = c.Connect(ctx, name, body.Token, storeActor)
	case "POST pair":
		var code channel.PairCode
		if code, err = c.Pair(name, storeActor); err == nil {
			writeJSON(w, http.StatusOK, channelPairBody{code, qrRows(code.Link)})
			return
		}
	case "POST test":
		err = c.Test(ctx, name)
	case "POST pause":
		err = c.Pause(name, storeActor)
	case "POST resume":
		err = c.Resume(name, storeActor)
	case "POST disconnect":
		err = c.Disconnect(name, storeActor)
	case "PUT levels":
		err = c.SetLevels(name, body.Levels, storeActor)
	case "PUT host":
		err = c.SetHostOK(name, body.On, storeActor)
	case "PUT switch":
		err = c.SetSwitch(name, body.Project, body.App, body.On, storeActor)
	case "PUT address":
		err = c.SetAddress(name, body.Address, storeActor)
	case "PUT away":
		err = c.SetAway(body.Minutes)
	default:
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeChannelErr(w, name, act, body.Token, err)
		return
	}
	writeJSON(w, http.StatusOK, c.View())
}

// channelErrs are the errors of a press: the status, the code the page acts on,
// and the sentence it shows.
var channelErrs = []struct {
	err    error
	status int
	code   string
	text   string
}{
	{channel.ErrNoChannel, http.StatusNotFound, "no_channel", "There is no such channel."},
	{channel.ErrNotConnected, http.StatusConflict, "not_connected", "No bot is connected."},
	{channel.ErrConnected, http.StatusConflict, "connected", "A bot is connected already. Disconnect it first."},
	{channel.ErrNotPaired, http.StatusConflict, "not_paired", "Nobody is paired with the bot yet."},
	{channel.ErrNoStore, http.StatusConflict, "no_store", "The encrypted store is not set up: the token has to be kept in it."},
	{channel.ErrStoreLocked, http.StatusLocked, "store_locked", "The encrypted store is locked. Unlock it and try again."},
	{channel.ErrBadLevel, http.StatusBadRequest, "bad_level", "There is no such level."},
	{channel.ErrBadProject, http.StatusBadRequest, "bad_project", "There is no such project."},
	{channel.ErrBadAddress, http.StatusBadRequest, "bad_address", "The address must start with http:// or https:// and name a host."},
	{channel.ErrBadAway, http.StatusBadRequest, "bad_away", "Away must be 1 to 240 minutes."},
	{channel.ErrBadToken, http.StatusBadRequest, "bad_token", "This is not a bot token. Copy the whole token."},
	{channel.ErrToken, http.StatusBadRequest, "token_refused", "The token was refused. Copy it again, or make a new one."},
	{channel.ErrTaken, http.StatusConflict, "failed", "Another program uses this bot. Give CuliBox a bot of its own."},
}

// writeChannelErr answers a press that did not work. What it does not know by
// name goes to the log only, with the token cut out: the driver keeps it out of
// its errors, and this is the last place that could tell.
func writeChannelErr(w http.ResponseWriter, name, act, token string, err error) {
	for _, e := range channelErrs {
		if errors.Is(err, e.err) {
			writeErrCode(w, e.status, e.text, e.code)
			return
		}
	}
	log.Printf("channel %q: %q: %s", name, act, withoutToken(err.Error(), token))
	if unreachable(err) {
		writeErrCode(w, http.StatusBadGateway, "The chat service cannot be reached, or did not take it. Check this machine's network and try again. The CuliBox log has the reason.", "unreachable")
		return
	}
	writeErrCode(w, http.StatusInternalServerError, "That did not work: the CuliBox log has the reason.", "failed")
}

// withoutToken cuts the token out of a text, also as it stands in an address.
func withoutToken(text, token string) string {
	if token = strings.TrimSpace(token); token == "" {
		return text
	}
	return strings.NewReplacer(token, "(token)", url.PathEscape(token), "(token)", url.QueryEscape(token), "(token)").Replace(text)
}

// unreachable reports whether err is of a call to the chat service, and not of
// this machine's store or audit log. A driver's own call errors say whether the
// call was carried out (Unsent); that they can say it is what tells them apart.
func unreachable(err error) bool {
	var call interface{ Unsent() bool }
	var n net.Error
	return errors.Is(err, channel.ErrUnreachable) || errors.As(err, &call) || errors.As(err, &n)
}

// qrRows is text as a QR code, one string of "0" and "1" for each row; empty
// when it does not fit in one, and then the link is all there is.
func qrRows(text string) []string {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return []string{}
	}
	rows := make([]string, c.Size)
	for y := range rows {
		row := make([]byte, c.Size)
		for x := range row {
			row[x] = '0'
			if c.Black(x, y) {
				row[x] = '1'
			}
		}
		rows[y] = string(row)
	}
	return rows
}
