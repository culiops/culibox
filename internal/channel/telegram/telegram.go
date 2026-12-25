// Package telegram is the Telegram side of package channel, over the Bot API
// (https://core.telegram.org/bots/api). CuliBox calls out and nothing calls in:
// messages and taps come over long polling.
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/channel"
)

// Options are for tests and demos; the zero value is the real service.
type Options struct {
	Base string       // address of the Bot API, "" for https://api.telegram.org
	HTTP *http.Client // nil for one of its own
}

// Driver connects bots of Telegram.
func Driver(opt Options) channel.Driver {
	return channel.Driver{Name: "telegram", Title: "Telegram",
		Open: func(ctx context.Context, token string, c channel.Cursor) (channel.Channel, error) {
			ch, err := open(ctx, opt, usual, token, c)
			if err != nil {
				return nil, err
			}
			return ch, nil
		}}
}

const (
	maxText  = 4096 // characters of a message, after its HTML is read
	lessText = 3500 // when that was still too long
	maxToast = 200
	maxData  = 64 // bytes of a button's data
	batch    = 25 // updates in one answer: 100 long ones could pass maxBody
)

// asked are the only kinds of update CuliBox hears of. An edited message is not
// among them.
var asked = []string{"message", "callback_query"}

// pace is how long things take. Tests have their own.
type pace struct {
	poll     time.Duration // a long poll; the service allows 50 s
	probe    time.Duration // the first poll after the network was away
	slack    time.Duration // more time for the answer of a poll
	call     time.Duration // any other call
	first    time.Duration // the first pause after an error, then twice as long each time
	longest  time.Duration
	taken    time.Duration // the pause when another program reads this bot's messages
	gap      time.Duration // between two messages to one chat
	patience time.Duration // the longest wait the service may ask for
	sleep    func(ctx context.Context, d time.Duration) error
}

var usual = pace{
	poll: 50 * time.Second, probe: time.Second, slack: 15 * time.Second, call: 30 * time.Second,
	first: time.Second, longest: time.Minute, taken: 30 * time.Second,
	gap: time.Second, patience: 5 * time.Minute,
	sleep: func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	},
}

// conn is one bot. The token is only in api, out of reach of a print.
type conn struct {
	api    *api
	pace   pace
	cursor channel.Cursor
	id     int64
	name   string // without the @

	queue sync.Mutex // held while the place in the queue moves
	drops int        // how often the queue was thrown away

	single int // so many updates more are asked for one at a time; only Run has it

	mu      sync.Mutex
	lines   map[int64]*line
	badHost string // a button with an address there was refused
}

// line lets one message at a time through to a chat.
type line struct {
	turn chan struct{}
	next time.Time // not before
}

var (
	// tokenForm keeps characters out that would break the address, and with it
	// make an error that quotes it.
	tokenForm = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)
	nameForm  = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
	command   = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
)

func open(ctx context.Context, opt Options, p pace, token string, c channel.Cursor) (*conn, error) {
	if !tokenForm.MatchString(token) {
		return nil, channel.ErrBadToken
	}
	a := newAPI(opt, token)
	var me struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	if err := a.call(ctx, "getMe", p.call, struct{}{}, &me); err != nil {
		return nil, err
	}
	if !nameForm.MatchString(me.Username) {
		return nil, errors.New("telegram getMe: the bot has no usable name")
	}
	// The menu of the bot. It works without.
	_ = a.call(ctx, "setMyCommands", p.call, map[string]any{"commands": []map[string]string{
		{"command": "status", "description": "What your agents are doing"},
		{"command": "pause", "description": "Stop everything until you resume it in CuliBox"},
		{"command": "help", "description": "How to answer"},
	}}, nil)
	return &conn{api: a, pace: p, cursor: c, id: me.ID, name: me.Username, lines: map[int64]*line{}}, nil
}

// Caps implements channel.Channel.
func (c *conn) Caps() channel.Caps {
	return channel.Caps{Buttons: true, Edit: true, Text: true, MaxText: maxText}
}

// About implements channel.Channel.
func (c *conn) About() channel.About {
	return channel.About{Name: "@" + c.name, URL: "https://t.me/" + c.name}
}

// PairLink implements channel.Channel. Telegram takes up to 64 characters
// A-Z a-z 0-9 _ - in a code.
func (c *conn) PairLink(code string) string {
	return "https://t.me/" + c.name + "?start=" + url.QueryEscape(code)
}

// ---- out

// params are the parameters of the methods that send or change a message.
type params struct {
	Chat    int64          `json:"chat_id"`
	Message int64          `json:"message_id,omitempty"`
	Text    string         `json:"text,omitempty"`
	Mode    string         `json:"parse_mode,omitempty"`
	Preview *preview       `json:"link_preview_options,omitempty"`
	Reply   *replyTo       `json:"reply_parameters,omitempty"`
	Markup  *inlineButtons `json:"reply_markup,omitempty"`
}

type preview struct {
	Disabled bool `json:"is_disabled"`
}

type replyTo struct {
	Message int64 `json:"message_id"`
	Without bool  `json:"allow_sending_without_reply"`
}

type inlineButtons struct {
	Rows [][]inlineButton `json:"inline_keyboard"`
}

type inlineButton struct {
	Text string `json:"text"`
	Data string `json:"callback_data,omitempty"`
	URL  string `json:"url,omitempty"`
}

var errMessage = errors.New("telegram: no such chat or message")

// Send implements channel.Channel. A message waits in line: at most one a
// second goes to a chat. A network error is returned and not tried again here,
// since the message may have arrived; Unsent on the error says it did not.
func (c *conn) Send(ctx context.Context, chat string, m channel.Message) (channel.Sent, error) {
	p := params{}
	var err error
	if p.Chat, err = strconv.ParseInt(chat, 10, 64); err != nil {
		return channel.Sent{}, errMessage
	}
	if m.ReplyTo != "" {
		id, err := strconv.ParseInt(m.ReplyTo, 10, 64)
		if err != nil {
			return channel.Sent{}, errMessage
		}
		p.Reply = &replyTo{Message: id, Without: true}
	}
	l := c.line(p.Chat)
	select {
	case l.turn <- struct{}{}:
		defer func() { <-l.turn }()
	case <-ctx.Done():
		return channel.Sent{}, &callError{method: "sendMessage", what: "stopped", unsent: true, cause: ctx.Err()}
	}
	if d := time.Until(l.next); d > 0 {
		if err := c.pace.sleep(ctx, d); err != nil {
			return channel.Sent{}, &callError{method: "sendMessage", what: "stopped", unsent: true, cause: err}
		}
	}
	defer func() { l.next = time.Now().Add(c.pace.gap) }()
	return c.put(ctx, "sendMessage", p, m)
}

func (c *conn) line(chat int64) *line {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.lines[chat]
	if l == nil {
		l = &line{turn: make(chan struct{}, 1)}
		c.lines[chat] = l
	}
	return l
}

// Edit implements channel.Channel.
func (c *conn) Edit(ctx context.Context, chat, id string, m channel.Message) (channel.Sent, error) {
	p, err := place(chat, id)
	if err != nil {
		return channel.Sent{}, err
	}
	return c.put(ctx, "editMessageText", p, m)
}

// SetButtons implements channel.Channel.
func (c *conn) SetButtons(ctx context.Context, chat, id string, rows [][]channel.Button) error {
	p, err := place(chat, id)
	if err != nil {
		return err
	}
	noURL := c.refusedURL(rows)
	for tries := 0; ; tries++ {
		if p.Markup, err = markup(rows, noURL); err != nil {
			return err
		}
		err := c.api.call(ctx, "editMessageReplyMarkup", c.pace.call, p, nil)
		var e *callError
		switch {
		case !errors.As(err, &e):
			return err
		case e.kind == kindSame:
			return nil
		case e.kind == kindURL && !noURL:
			noURL = true
			c.refuseURL(rows)
		case !c.waited(ctx, e, tries):
			return e
		}
	}
}

func place(chat, id string) (params, error) {
	c, err1 := strconv.ParseInt(chat, 10, 64)
	m, err2 := strconv.ParseInt(id, 10, 64)
	if err1 != nil || err2 != nil {
		return params{}, errMessage
	}
	return params{Chat: c, Message: m}, nil
}

// put sends or changes a message. What the service refuses is sent once more in
// a simpler form: without formatting, without the buttons that open a page (the
// address becomes a line), or shorter.
func (c *conn) put(ctx context.Context, method string, p params, m channel.Message) (channel.Sent, error) {
	f := form{limit: maxText, noURL: c.refusedURL(m.Buttons)}
	p.Mode, p.Preview = "HTML", &preview{Disabled: true}
	for tries := 0; ; tries++ {
		var shown string
		var err error
		p.Text, shown = render(m, f)
		if p.Markup, err = markup(m.Buttons, f.noURL); err != nil {
			return channel.Sent{}, err
		}
		var out struct {
			ID   int64   `json:"message_id"`
			Text *string `json:"text"`
		}
		err = c.api.call(ctx, method, c.pace.call, p, &out)
		if err == nil {
			if out.Text != nil {
				shown = *out.Text
			}
			return channel.Sent{ID: strconv.FormatInt(out.ID, 10), Text: shown}, nil
		}
		var e *callError
		switch {
		case !errors.As(err, &e):
			return channel.Sent{}, err
		case e.kind == kindSame && p.Message != 0:
			return channel.Sent{ID: strconv.FormatInt(p.Message, 10), Text: shown}, nil
		case e.kind == kindEntities && !f.plain:
			f.plain = true
		case e.kind == kindURL && !f.noURL:
			f.noURL = true
			c.refuseURL(m.Buttons)
		case e.kind == kindLong && f.limit > lessText:
			f.limit = lessText
		case !c.waited(ctx, e, tries):
			return channel.Sent{}, e
		}
	}
}

// waited waits when the service asked for it, and reports whether to try again.
func (c *conn) waited(ctx context.Context, e *callError, tries int) bool {
	if e.kind != kindWait || tries >= 6 || e.wait > c.pace.patience {
		return false
	}
	if end, ok := ctx.Deadline(); ok && time.Until(end) < e.wait {
		return false
	}
	return c.pace.sleep(ctx, e.wait) == nil
}

// refusedURL reports whether a button's address is on a host the service has
// refused, as it does one without a dot ("http://culibox:8899").
func (c *conn) refusedURL(rows [][]channel.Button) bool {
	host := buttonHost(rows)
	c.mu.Lock()
	defer c.mu.Unlock()
	return host != "" && host == c.badHost
}

func (c *conn) refuseURL(rows [][]channel.Button) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.badHost = buttonHost(rows)
}

func buttonHost(rows [][]channel.Button) string {
	for _, r := range rows {
		for _, b := range r {
			if u, err := url.Parse(b.URL); err == nil && b.URL != "" {
				return u.Host
			}
		}
	}
	return ""
}

// markup is the buttons as the service takes them, nil for none: that takes the
// buttons of an earlier version away.
func markup(rows [][]channel.Button, noURL bool) (*inlineButtons, error) {
	var out inlineButtons
	for _, r := range rows {
		var row []inlineButton
		for _, b := range r {
			switch {
			case b.URL != "" && !noURL:
				row = append(row, inlineButton{Text: words(b.Text, 64), URL: b.URL})
			case b.URL != "" || b.Data == "":
			case len(b.Data) > maxData:
				return nil, errors.New("telegram: the data of a button is over 64 bytes")
			default:
				row = append(row, inlineButton{Text: words(b.Text, 64), Data: b.Data})
			}
		}
		if len(row) > 0 {
			out.Rows = append(out.Rows, row)
		}
	}
	if out.Rows == nil {
		return nil, nil
	}
	return &out, nil
}

// ---- in

type getUpdates struct {
	Offset  int64    `json:"offset"`
	Limit   int      `json:"limit"`
	Timeout int      `json:"timeout"`
	Allowed []string `json:"allowed_updates"`
}

// Drop implements channel.Channel. It also takes back what a running Run has
// fetched and not handed over yet.
func (c *conn) Drop(ctx context.Context) error {
	c.queue.Lock()
	defer c.queue.Unlock()
	var last []struct {
		ID int64 `json:"update_id"`
	}
	// The manual: with a negative offset all updates before it are forgotten.
	if err := c.api.call(ctx, "getUpdates", c.pace.call, getUpdates{Offset: -1, Limit: 1, Allowed: asked}, &last); err != nil {
		id := oversized(err)
		if id == 0 {
			return err
		}
		last = append(last[:0], struct {
			ID int64 `json:"update_id"`
		}{id})
	}
	c.drops++
	if len(last) == 0 {
		return nil
	}
	return c.cursor.SetCursor(last[len(last)-1].ID + 1)
}

// Run implements channel.Channel.
func (c *conn) Run(ctx context.Context, in channel.Inbox) error {
	const fine, away, taken = 0, 1, 2
	told, pause := fine, c.pace.first
	for {
		poll := c.pace.poll
		if told == away {
			poll = c.pace.probe // so that "it works again" does not take a whole poll
		}
		began := time.Now()
		n, err := c.round(ctx, in, poll)
		wait := time.Duration(0)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, channel.ErrToken):
			return channel.ErrToken
		case err == nil:
			if told != fine {
				in.Trouble(nil)
			}
			told, pause = fine, c.pace.first
			if n > 0 || time.Since(began) >= poll/2 {
				continue
			}
			wait = pause // an empty answer that did not wait: never ask in a tight loop
		case errors.Is(err, channel.ErrTaken):
			if told != taken {
				in.Trouble(channel.ErrTaken)
			}
			told, wait = taken, c.pace.taken
		default:
			if told != away {
				in.Trouble(err)
			}
			told, wait = away, pause
			pause = min(2*pause, c.pace.longest)
			var e *callError
			if errors.As(err, &e) && e.wait > wait {
				wait = min(e.wait, c.pace.patience)
			}
		}
		if err := c.pace.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// oversized is the update that alone makes an answer too large, or 0.
func oversized(err error) int64 {
	var e *callError
	if errors.As(err, &e) && e.kind == kindLarge {
		return e.update
	}
	return 0
}

// round fetches updates once and hands them over. It says how many came. When
// they are too large together they are fetched one by one, and one that is too
// large alone is passed over: else a stranger's messages could block the queue
// for the 24 hours the service keeps them.
func (c *conn) round(ctx context.Context, in channel.Inbox, poll time.Duration) (int, error) {
	c.queue.Lock()
	drops := c.drops
	offset, err := c.cursor.Cursor()
	c.queue.Unlock()
	if err != nil {
		return 0, err
	}
	var raw []json.RawMessage
	q := getUpdates{Offset: offset, Limit: batch, Timeout: int(poll / time.Second), Allowed: asked}
	if c.single > 0 {
		q.Limit = 1
	}
	if err := c.api.call(ctx, "getUpdates", poll+c.pace.slack, q, &raw); err != nil {
		var e *callError
		switch id := oversized(err); {
		case errors.As(err, &e) && e.kind == kindLarge && q.Limit > 1:
			c.single = batch
			return c.round(ctx, in, poll)
		case id > 0:
			_, err = c.move(drops, id+1)
			return 1, err
		}
		return 0, err
	}
	if c.single--; c.single < 0 || len(raw) == 0 {
		c.single = 0
	}
	for _, r := range raw {
		if ctx.Err() != nil {
			return len(raw), ctx.Err()
		}
		var id struct {
			ID *int64 `json:"update_id"`
		}
		if json.Unmarshal(r, &id) != nil || id.ID == nil {
			return 0, &callError{method: "getUpdates", what: "the answer cannot be read"}
		}
		if ok, err := c.move(drops, *id.ID+1); !ok || err != nil {
			return len(raw), err
		}
		c.hand(ctx, in, r)
	}
	return len(raw), nil
}

// move saves the place in the queue, unless the queue was thrown away since the
// updates were fetched. The place can go down: the service starts from a random
// number after a week without updates.
func (c *conn) move(drops int, to int64) (bool, error) {
	c.queue.Lock()
	defer c.queue.Unlock()
	if c.drops != drops {
		return false, nil
	}
	return true, c.cursor.SetCursor(to)
}

type user struct {
	ID       int64  `json:"id"`
	IsBot    bool   `json:"is_bot"`
	First    string `json:"first_name"`
	Last     string `json:"last_name"`
	Username string `json:"username"`
}

type message struct {
	ID   int64 `json:"message_id"`
	Date int64 `json:"date"` // 0: the bot cannot read this message any more
	From *user `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Text     *string  `json:"text"`
	ReplyTo  *message `json:"reply_to_message"`
	Business string   `json:"business_connection_id"`
	// Words of somebody else that the person passed on.
	Forward json.RawMessage `json:"forward_origin"`
	ViaBot  *user           `json:"via_bot"`
}

// hand gives one update to the inbox. One that cannot be read is left out: it
// would come again for ever. So is what another bot does: a bot is no person.
func (c *conn) hand(ctx context.Context, in channel.Inbox, raw json.RawMessage) {
	var u struct {
		Message json.RawMessage `json:"message"`
		Tap     *struct {
			ID      string   `json:"id"`
			From    *user    `json:"from"`
			Message *message `json:"message"`
			Data    string   `json:"data"`
		} `json:"callback_query"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return
	}
	if t := u.Tap; t != nil {
		if t.From == nil || t.From.IsBot {
			return
		}
		e := channel.Event{Kind: channel.EventTap, Data: t.Data}
		e.From, e.Private = sender(t.From, t.Message)
		show(&e, t.Message)
		toast := in.Take(ctx, e)
		// The phone shows the button as busy until this comes.
		_ = c.api.call(ctx, "answerCallbackQuery", c.pace.call,
			map[string]string{"callback_query_id": t.ID, "text": words(toast, maxToast)}, nil)
		return
	}
	var m message
	if u.Message == nil || json.Unmarshal(u.Message, &m) != nil || m.From == nil || m.From.IsBot {
		return
	}
	if e, ok := c.event(&m, u.Message); ok {
		in.Take(ctx, e)
	}
}

// media are the fields of a message that a person sent without text. The rest
// without text are notes of the service ("pinned a message"): nobody said them.
var media = []string{"animation", "audio", "checklist", "contact", "dice", "document", "game", "live_photo", "location",
	"paid_media", "photo", "poll", "rich_message", "sticker", "story", "venue", "video", "video_note", "voice"}

// event is what a message of a person means.
func (c *conn) event(m *message, raw json.RawMessage) (channel.Event, bool) {
	e := channel.Event{Kind: channel.EventText, OwnID: strconv.FormatInt(m.ID, 10)}
	e.From, e.Private = sender(m.From, m)
	if m.Text == nil {
		var has map[string]json.RawMessage
		_ = json.Unmarshal(raw, &has)
		for _, f := range media {
			if _, ok := has[f]; ok {
				return e, true
			}
		}
		return e, false
	}
	if m.Forward != nil || m.ViaBot != nil {
		return e, true // not words of their own: never an answer or a command
	}
	e.Text = *m.Text
	if name, arg, ok := c.command(e.Text); ok {
		e.Kind, e.Text = channel.EventCommand, name
		if name == "start" && arg != "" {
			e.Kind, e.Text = channel.EventPair, arg
		}
		return e, true
	}
	if to := m.ReplyTo; to != nil && to.From != nil && to.From.ID == c.id {
		e.Kind = channel.EventReply
		show(&e, to)
	}
	return e, true
}

// command reads "/name", "/name@bot" and "/name words". A path such as
// "/etc/hosts" is text.
func (c *conn) command(t string) (name, arg string, ok bool) {
	rest, ok := strings.CutPrefix(t, "/")
	if !ok {
		return "", "", false
	}
	word := rest
	if i := strings.IndexAny(rest, " \t\n"); i >= 0 {
		word, arg = rest[:i], strings.TrimSpace(rest[i:])
	}
	name, bot, at := strings.Cut(word, "@")
	if !command.MatchString(name) || (at && !strings.EqualFold(bot, c.name)) {
		return "", "", false
	}
	return strings.ToLower(name), arg, true
}

// sender is who did it, as the service states it, and whether that was in the
// chat of only this person and the bot. m is the message it is about.
func sender(u *user, m *message) (channel.Person, bool) {
	name := words(u.First+" "+u.Last, 64)
	switch {
	case name == "" && nameForm.MatchString(u.Username):
		name = "@" + u.Username
	case nameForm.MatchString(u.Username):
		name += " (@" + u.Username + ")"
	}
	p := channel.Person{ID: strconv.FormatInt(u.ID, 10), Name: name}
	if m == nil {
		return p, false
	}
	p.Chat = strconv.FormatInt(m.Chat.ID, 10)
	return p, m.Chat.Type == "private" && m.Chat.ID == u.ID && m.Business == ""
}

// show puts the message an event is about into it, with the text the service
// holds now. A message the bot cannot read any more has no text.
func show(e *channel.Event, m *message) {
	if m == nil {
		return
	}
	e.ID = strconv.FormatInt(m.ID, 10)
	if m.Text != nil && m.Date != 0 {
		e.Shown, e.HasText = *m.Text, true
	}
}
