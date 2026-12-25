// Package faketg is a made-up Telegram Bot API server for tests and for trying
// the whole product without Telegram. It keeps to what the Bot API manual says
// (https://core.telegram.org/bots/api) and, where the manual is silent, to the
// published source of the Bot API server: how HTML becomes text, what an error
// says, what a second reader does to the first. It is never part of a product
// build.
package faketg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// Limits of the Bot API.
const (
	maxText     = 4096    // of a message, after the HTML is read
	maxRaw      = 1 << 15 // bytes of the text field as it is sent
	maxData     = 64      // bytes of a button's data
	maxToast    = 200
	maxLongPoll = 50 * time.Second
)

// Button is one button of a message.
type Button struct {
	Text string `json:"text"`
	Data string `json:"data,omitempty"`
	URL  string `json:"url,omitempty"`
}

// Message is a message the bot sent, as it stands now.
type Message struct {
	ID         int64      `json:"id"`
	Chat       int64      `json:"chat"`
	Text       string     `json:"text"` // what a person reads: the HTML without its tags
	HTML       string     `json:"html"` // the text field as it came
	Buttons    [][]Button `json:"buttons,omitempty"`
	ReplyTo    int64      `json:"reply_to,omitempty"`
	Edited     int        `json:"edited"`      // how often it was changed
	PreviewOff bool       `json:"preview_off"` // link_preview_options.is_disabled of the last text
}

// Call is one request as it came in, for tests that look at all of them.
type Call struct {
	Method string          `json:"method"`
	Body   json.RawMessage `json:"body"`
	Status int             `json:"status"` // what was answered; 0: the connection was cut
}

type stored struct {
	Message
	bot  bool // the bot sent it
	gone bool // the bot cannot read it any more
}

type update struct {
	id   int64
	body map[string]any
}

type fault struct {
	method, description string
	status, times       int
	after               bool // the request is carried out, only the answer is lost
}

// poll is a long poll that waits for something to happen.
type poll struct{ ended chan struct{} }

// Server is the made-up Bot API. It is safe for concurrent use.
type Server struct {
	token string
	botID int64

	mu      sync.Mutex
	wake    chan struct{} // closed and replaced when an update arrives
	msgs    []*stored
	chats   map[int64]string // chat id -> type; a bot cannot write to a chat it does not know
	names   map[int64]string
	updates []update
	nextUpd int64
	nextMsg int64
	taps    map[string]bool // callback query ids that wait for an answer
	nextTap int64
	toasts  []string
	calls   []Call
	faults  []*fault
	current *poll
	cmds    []string

	srv *http.Server
}

// New makes a server that takes one token. Its bot is @culibox_test_bot.
func New(token string) *Server {
	id, _ := strconv.ParseInt(strings.SplitN(token, ":", 2)[0], 10, 64)
	if id == 0 {
		id = 12345
	}
	return &Server{
		token: token, botID: id,
		wake: make(chan struct{}), chats: map[int64]string{}, names: map[int64]string{}, taps: map[string]bool{},
		nextUpd: 1000, nextMsg: 1,
	}
}

// Start listens on addr, which must be on this machine only ("127.0.0.1:0"
// picks a port), and returns the address to use as the Bot API's.
func (s *Server) Start(addr string) (string, error) {
	ln, err := listenLocal(addr)
	if err != nil {
		return "", err
	}
	s.srv = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.srv.Serve(ln) }()
	return "http://" + ln.Addr().String(), nil
}

// listenLocal listens on addr and refuses one that other machines can reach.
func listenLocal(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("%q is not an address of this machine only, use 127.0.0.1", addr)
	}
	return net.Listen("tcp", addr)
}

// Close ends every connection. Messages can still be read.
func (s *Server) Close() {
	if s.srv != nil {
		_ = s.srv.Close()
	}
}

// ---- what a person does

// Say sends text to the bot in the private chat of person from.
func (s *Server) Say(from int64, name, text string) { s.SayIn(from, "private", from, name, text) }

// SayIn sends text in any chat ("private", "group", "supergroup").
func (s *Server) SayIn(chat int64, chatType string, from int64, name, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names[from] = name
	s.chats[chat] = chatType
	m := s.addPerson(chat, text)
	s.push(map[string]any{"message": s.messageJSON(m, from, true)})
}

// Reply sends text as a reply to message msgID, in that message's chat.
func (s *Server) Reply(from int64, msgID int64, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	chat := from
	if to := s.find(msgID); to != nil {
		chat = to.Chat
	}
	m := s.addPerson(chat, text)
	m.ReplyTo = msgID
	s.push(map[string]any{"message": s.messageJSON(m, from, true)})
}

// Photo sends a picture without words.
func (s *Server) Photo(from int64, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names[from] = name
	s.chats[from] = "private"
	m := s.addPerson(from, "")
	j := s.messageJSON(m, from, true)
	j["photo"] = []map[string]any{{"file_id": "x", "file_unique_id": "x", "width": 1, "height": 1}}
	s.push(map[string]any{"message": j})
}

// Tap presses a button. data need not be on the message: the manual warns that
// a tap may bring data the message no longer has.
func (s *Server) Tap(from int64, msgID int64, data string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextTap++
	id := "tap" + strconv.FormatInt(s.nextTap, 10)
	s.taps[id] = true
	q := map[string]any{"id": id, "from": s.userJSON(from), "chat_instance": "1", "data": data}
	if m := s.find(msgID); m != nil {
		if m.gone {
			q["message"] = map[string]any{"message_id": m.ID, "chat": s.chatJSON(m.Chat), "date": 0}
		} else {
			q["message"] = s.messageJSON(m, from, true)
		}
	}
	s.push(map[string]any{"callback_query": q})
}

// Edit changes a message of the person's to text. The bot hears of it only when
// it asks for edited messages.
func (s *Server) Edit(from int64, name, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names[from] = name
	m := s.addPerson(from, text)
	s.push(map[string]any{"edited_message": s.messageJSON(m, from, true)})
}

// ---- what a test looks at and breaks

// Messages is what the bot sent, oldest first.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Message{}
	for _, m := range s.msgs {
		if m.bot {
			out = append(out, m.Message)
		}
	}
	return out
}

// Toasts are the words shown beside a tap, one for each tap that was answered.
func (s *Server) Toasts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.toasts...)
}

// Calls are all requests with the right token, oldest first.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call{}, s.calls...)
}

// Commands are the names the bot put in its menu.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.cmds...)
}

// Waiting is how many updates the bot has not confirmed.
func (s *Server) Waiting() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.updates)
}

// Polling reports whether a long poll waits now.
func (s *Server) Polling() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current != nil
}

// Fail answers the next times calls of method with an error. Status 0 cuts the
// connection instead. "Too Many Requests: retry after 3" also sets retry_after.
// A times below 0 goes on until Heal.
func (s *Server) Fail(method string, status int, description string, times int) {
	s.addFault(&fault{method: strings.ToLower(method), status: status, description: description, times: times})
}

// Lose carries out the next times calls of method and cuts the connection
// before the answer, so the caller cannot know.
func (s *Server) Lose(method string, times int) {
	s.addFault(&fault{method: strings.ToLower(method), times: times, after: true})
}

func (s *Server) addFault(f *fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = append(s.faults, f)
	if f.method == "getupdates" && !f.after {
		s.endPoll() // a poll that waits already ends too
	}
}

// Heal takes back every Fail and Lose.
func (s *Server) Heal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = nil
}

// Tamper changes a sent message as someone else with the bot's token could.
func (s *Server) Tamper(msgID int64, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.find(msgID); m != nil {
		m.Text, m.HTML = text, text
	}
}

// Forget makes a message unreadable for the bot: a tap on it brings no text.
func (s *Server) Forget(msgID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.find(msgID); m != nil {
		m.gone = true
	}
}

// ---- inside, with the lock held

func (s *Server) find(id int64) *stored {
	for _, m := range s.msgs {
		if m.ID == id {
			return m
		}
	}
	return nil
}

func (s *Server) addPerson(chat int64, text string) *stored {
	m := &stored{Message: Message{ID: s.nextMsg, Chat: chat, Text: text, HTML: text}}
	s.nextMsg++
	s.msgs = append(s.msgs, m)
	return m
}

func (s *Server) push(body map[string]any) {
	s.updates = append(s.updates, update{id: s.nextUpd, body: body})
	s.nextUpd++
	close(s.wake)
	s.wake = make(chan struct{})
}

func (s *Server) endPoll() {
	if s.current != nil {
		close(s.current.ended)
		s.current = nil
	}
}

func (s *Server) userJSON(id int64) map[string]any {
	if id == s.botID {
		return map[string]any{"id": id, "is_bot": true, "first_name": "CuliBox test", "username": botName}
	}
	name := s.names[id]
	if name == "" {
		name = "Somebody"
	}
	return map[string]any{"id": id, "is_bot": false, "first_name": name, "language_code": "en"}
}

func (s *Server) chatJSON(id int64) map[string]any {
	c := map[string]any{"id": id, "type": s.chats[id]}
	if s.chats[id] == "private" {
		c["first_name"] = s.names[id]
	} else {
		c["title"] = "A group"
	}
	return c
}

// messageJSON is the Message object. from is the person of the chat, used when
// the bot did not send it; deep adds the message it replies to.
func (s *Server) messageJSON(m *stored, from int64, deep bool) map[string]any {
	j := map[string]any{"message_id": m.ID, "date": time.Now().Unix(), "chat": s.chatJSON(m.Chat)}
	if m.bot {
		from = s.botID
	}
	j["from"] = s.userJSON(from)
	if m.Text != "" {
		j["text"] = m.Text
	}
	if m.Edited > 0 {
		j["edit_date"] = time.Now().Unix()
	}
	if len(m.Buttons) > 0 {
		rows := [][]map[string]any{}
		for _, r := range m.Buttons {
			row := []map[string]any{}
			for _, b := range r {
				k := map[string]any{"text": b.Text}
				if b.URL != "" {
					k["url"] = b.URL
				} else {
					k["callback_data"] = b.Data
				}
				row = append(row, k)
			}
			rows = append(rows, row)
		}
		j["reply_markup"] = map[string]any{"inline_keyboard": rows}
	}
	if deep && m.ReplyTo != 0 {
		if to := s.find(m.ReplyTo); to != nil {
			j["reply_to_message"] = s.messageJSON(to, from, false)
		}
	}
	return j
}

const botName = "culibox_test_bot"

// ---- the Bot API

// apiError is an answer with ok false.
type apiError struct {
	status      int
	description string
}

func bad(format string, a ...any) *apiError {
	return &apiError{400, "Bad Request: " + fmt.Sprintf(format, a...)}
}

var retryAfter = regexp.MustCompile(`retry after (\d+)`)

// ServeHTTP answers /bot<token>/<method>.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/bot")
	token, method, ok2 := strings.Cut(rest, "/")
	if !ok || !ok2 {
		writeError(w, &apiError{404, "Not Found"})
		return
	}
	if token != s.token {
		writeError(w, &apiError{401, "Unauthorized"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, bad("the request cannot be read"))
		return
	}
	if len(body) == 0 {
		body = []byte("{}")
	}
	method = strings.ToLower(method) // the manual: methods are case-insensitive

	f := s.takeFault(method)
	if f != nil && !f.after {
		s.log(method, body, f.status)
		if f.status == 0 {
			cut(w)
			return
		}
		writeError(w, &apiError{f.status, f.description})
		return
	}
	result, fail := s.call(r.Context(), method, body)
	switch {
	case f != nil:
		s.log(method, body, 0)
		cut(w)
	case fail != nil:
		s.log(method, body, fail.status)
		if fail.status == 0 {
			cut(w)
			return
		}
		writeError(w, fail)
	default:
		s.log(method, body, 200)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
	}
}

func (s *Server) takeFault(method string) *fault {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nextFault(method)
}

func (s *Server) nextFault(method string) *fault {
	for i, f := range s.faults {
		if f.method != method || f.times == 0 {
			continue
		}
		if f.times > 0 {
			f.times--
		}
		if f.times == 0 {
			s.faults = append(s.faults[:i:i], s.faults[i+1:]...)
		}
		return f
	}
	return nil
}

func (s *Server) log(method string, body []byte, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !json.Valid(body) {
		body, _ = json.Marshal(string(body))
	}
	s.calls = append(s.calls, Call{method, body, status})
}

func cut(w http.ResponseWriter) {
	if h, ok := w.(http.Hijacker); ok {
		if c, _, err := h.Hijack(); err == nil {
			_ = c.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

func writeError(w http.ResponseWriter, e *apiError) {
	out := map[string]any{"ok": false, "error_code": e.status, "description": e.description}
	if m := retryAfter.FindStringSubmatch(e.description); m != nil {
		n, _ := strconv.Atoi(m[1])
		out["parameters"] = map[string]any{"retry_after": n}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	_ = json.NewEncoder(w).Encode(out)
}

// request holds the parameters of every method this server knows.
type request struct {
	Offset      int64    `json:"offset"`
	Limit       int      `json:"limit"`
	Timeout     int      `json:"timeout"`
	Allowed     []string `json:"allowed_updates"`
	ChatID      int64    `json:"chat_id"`
	MessageID   int64    `json:"message_id"`
	Text        string   `json:"text"`
	ParseMode   string   `json:"parse_mode"`
	LinkPreview *struct {
		Disabled bool `json:"is_disabled"`
	} `json:"link_preview_options"`
	Reply *struct {
		MessageID int64 `json:"message_id"`
		Without   bool  `json:"allow_sending_without_reply"`
	} `json:"reply_parameters"`
	Markup *struct {
		Rows [][]struct {
			Text string  `json:"text"`
			Data *string `json:"callback_data"`
			URL  *string `json:"url"`
		} `json:"inline_keyboard"`
	} `json:"reply_markup"`
	QueryID  string `json:"callback_query_id"`
	Commands []struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	} `json:"commands"`
}

func (s *Server) call(ctx context.Context, method string, body []byte) (any, *apiError) {
	var q request
	if err := json.Unmarshal(body, &q); err != nil {
		return nil, bad("can't parse the request")
	}
	if method == "getupdates" {
		return s.getUpdates(ctx, q)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch method {
	case "getme":
		me := s.userJSON(s.botID)
		me["can_join_groups"] = true
		return me, nil
	case "setmycommands":
		return s.setCommands(q)
	case "sendmessage":
		return s.sendMessage(q)
	case "editmessagetext", "editmessagereplymarkup":
		return s.editMessage(q, method == "editmessagetext")
	case "answercallbackquery":
		if !s.taps[q.QueryID] {
			return nil, bad("query is too old and response timeout expired or query ID is invalid")
		}
		if units(q.Text) > maxToast {
			return nil, bad("MESSAGE_TOO_LONG")
		}
		delete(s.taps, q.QueryID)
		s.toasts = append(s.toasts, q.Text)
		return true, nil
	}
	return nil, &apiError{404, "Not Found: method not found"}
}

var commandName = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

func (s *Server) setCommands(q request) (any, *apiError) {
	names := []string{}
	for _, c := range q.Commands {
		if !commandName.MatchString(c.Command) || c.Description == "" || units(c.Description) > 256 {
			return nil, bad("BOT_COMMAND_INVALID")
		}
		names = append(names, c.Command)
	}
	s.cmds = names
	return true, nil
}

func (s *Server) sendMessage(q request) (any, *apiError) {
	if s.chats[q.ChatID] == "" {
		return nil, bad("chat not found")
	}
	text, fail := readText(q)
	if fail != nil {
		return nil, fail
	}
	rows, fail := buttons(q)
	if fail != nil {
		return nil, fail
	}
	m := &stored{bot: true, Message: Message{Chat: q.ChatID, Text: text, HTML: q.Text, Buttons: rows, PreviewOff: previewOff(q)}}
	if q.Reply != nil {
		to := s.find(q.Reply.MessageID)
		switch {
		case to != nil && to.Chat == q.ChatID:
			m.ReplyTo = to.ID
		case !q.Reply.Without:
			return nil, bad("message to be replied not found")
		}
	}
	m.ID = s.nextMsg
	s.nextMsg++
	s.msgs = append(s.msgs, m)
	return s.messageJSON(m, 0, true), nil
}

func (s *Server) editMessage(q request, withText bool) (any, *apiError) {
	m := s.find(q.MessageID)
	if m == nil || m.Chat != q.ChatID {
		return nil, bad("message to edit not found")
	}
	if !m.bot {
		return nil, bad("message can't be edited")
	}
	next := m.Message
	if withText {
		text, fail := readText(q)
		if fail != nil {
			return nil, fail
		}
		next.Text, next.HTML, next.PreviewOff = text, q.Text, previewOff(q)
	}
	rows, fail := buttons(q)
	if fail != nil {
		return nil, fail
	}
	next.Buttons = rows // no reply_markup takes the buttons away
	if next.HTML == m.HTML && next.Text == m.Text && fmt.Sprint(next.Buttons) == fmt.Sprint(m.Buttons) {
		return nil, bad("message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message")
	}
	next.Edited++
	m.Message = next
	return s.messageJSON(m, 0, true), nil
}

func previewOff(q request) bool { return q.LinkPreview != nil && q.LinkPreview.Disabled }

// buttons reads reply_markup and applies the manual's rules for a button.
func buttons(q request) ([][]Button, *apiError) {
	if q.Markup == nil {
		return nil, nil
	}
	var rows [][]Button
	for _, r := range q.Markup.Rows {
		var row []Button
		for _, b := range r {
			switch {
			case b.Text == "":
				return nil, bad("inline keyboard button text must be non-empty")
			case (b.Data == nil) == (b.URL == nil):
				return nil, bad("text buttons are unallowed in the inline keyboard")
			case b.Data != nil:
				if len(*b.Data) == 0 || len(*b.Data) > maxData {
					return nil, bad("BUTTON_DATA_INVALID")
				}
				row = append(row, Button{Text: b.Text, Data: *b.Data})
			default:
				if why := badURL(*b.URL); why != "" {
					return nil, bad("inline keyboard button URL '%s' is invalid: %s", *b.URL, why)
				}
				row = append(row, Button{Text: b.Text, URL: *b.URL})
			}
		}
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// badURL says why a button may not hold this address. A host without a dot
// ("localhost") is refused.
func badURL(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "tg"):
		return "Unsupported URL protocol"
	case u.Host == "":
		return "URL host is empty"
	case u.Scheme != "tg" && !strings.ContainsAny(u.Hostname(), ".:"):
		return "Wrong HTTP URL"
	}
	return ""
}

// getUpdates does what the published server does: a negative offset forgets all
// but the last ones, an offset confirms what is below it, an offset that is
// ahead of the queue starts at its head, and a poll that would wait ends
// another one that waits with 409.
func (s *Server) getUpdates(ctx context.Context, q request) (any, *apiError) {
	limit := q.Limit
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	wait := min(time.Duration(q.Timeout)*time.Second, maxLongPoll)
	s.mu.Lock()
	if q.Offset < 0 {
		if n := int64(len(s.updates)); -q.Offset < n {
			s.updates = s.updates[n+q.Offset:]
		}
	} else if q.Offset <= s.nextUpd {
		for len(s.updates) > 0 && s.updates[0].id < q.Offset {
			s.updates = s.updates[1:]
		}
	}
	batch := s.batch(limit, q.Allowed)
	if len(batch) > 0 || wait <= 0 {
		s.mu.Unlock()
		return batch, nil
	}
	s.endPoll()
	me := &poll{ended: make(chan struct{})}
	s.current = me
	done := time.NewTimer(wait)
	defer done.Stop()
	defer func() {
		s.mu.Lock()
		if s.current == me {
			s.current = nil
		}
		s.mu.Unlock()
	}()
	for {
		wake := s.wake
		s.mu.Unlock()
		select {
		case <-wake:
			s.mu.Lock()
			if batch = s.batch(limit, q.Allowed); len(batch) > 0 {
				s.mu.Unlock()
				return batch, nil
			}
		case <-me.ended:
			if f := s.takeFault("getupdates"); f != nil {
				return nil, &apiError{f.status, f.description}
			}
			return nil, &apiError{409, "Conflict: terminated by other getUpdates request; make sure that only one bot instance is running"}
		case <-done.C:
			return batch, nil
		case <-ctx.Done():
			return batch, nil
		}
	}
}

// batch is the first updates of the queue, without the kinds that were not
// asked for.
func (s *Server) batch(limit int, allowed []string) []json.RawMessage {
	out := []json.RawMessage{}
	kept := s.updates[:0:0]
	for _, u := range s.updates {
		if len(allowed) > 0 && !wants(u, allowed) {
			continue
		}
		kept = append(kept, u)
		if len(out) < limit {
			// The number comes first, as the service writes it.
			b, _ := json.Marshal(u.body)
			out = append(out, append(fmt.Appendf(nil, `{"update_id":%d,`, u.id), b[1:]...))
		}
	}
	s.updates = kept
	return out
}

func wants(u update, allowed []string) bool {
	for _, a := range allowed {
		if _, ok := u.body[a]; ok {
			return true
		}
	}
	return false
}

// readText turns the text field into what a person reads, with the errors the
// Bot API has for it.
func readText(q request) (string, *apiError) {
	if len(q.Text) > maxRaw {
		return "", bad("text is too long")
	}
	text := q.Text
	switch strings.ToLower(q.ParseMode) {
	case "":
	case "html":
		t, err := parseHTML(text)
		if err != nil {
			return "", bad("can't parse entities: %s", err)
		}
		text = t
	default:
		return "", bad("unsupported parse_mode")
	}
	text = clean(text)
	if text == "" {
		return "", bad("message text is empty")
	}
	if units(text) > maxText {
		return "", bad("message is too long")
	}
	return text, nil
}

// clean does to a text what the server does before it keeps it: control
// characters become spaces, line and direction marks go, the ends are trimmed.
func clean(t string) string {
	var b strings.Builder
	for _, r := range t {
		switch {
		case r == '\r' || (r >= 0x2028 && r <= 0x202e) || r == 0x333 || r == 0x33f || r == 0x30a:
		case r < ' ' && r != '\n':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), " \n")
}

func units(t string) int { return len(utf16.Encode([]rune(t))) }

var tags = map[string]bool{
	"a": true, "b": true, "strong": true, "i": true, "em": true, "s": true, "strike": true, "del": true, "u": true,
	"ins": true, "tg-spoiler": true, "tg-emoji": true, "tg-time": true, "span": true, "pre": true, "code": true, "blockquote": true,
}

// parseHTML reads the HTML the Bot API knows and returns the text without it.
// Anything it does not know is an error, as it is there.
func parseHTML(in string) (string, error) {
	var out strings.Builder
	var open []string
	for i := 0; i < len(in); {
		switch in[i] {
		case '&':
			if r, n := entity(in[i:]); n > 0 {
				out.WriteRune(r)
				i += n
				continue
			}
			out.WriteByte('&')
			i++
		case '<':
			end := strings.IndexByte(in[i:], '>')
			if end < 0 {
				return "", fmt.Errorf("Unclosed start tag at byte offset %d", i)
			}
			tag := in[i+1 : i+end]
			if name, closing := strings.CutPrefix(tag, "/"); closing {
				name = strings.ToLower(strings.TrimSpace(name))
				if len(open) == 0 {
					return "", fmt.Errorf("Unexpected end tag at byte offset %d", i)
				}
				last := open[len(open)-1]
				if name != "" && name != last {
					return "", fmt.Errorf("Unmatched end tag at byte offset %d, expected \"</%s>\", found \"</%s>\"", i, last, name)
				}
				open = open[:len(open)-1]
			} else {
				name := ""
				if f := strings.Fields(tag); len(f) > 0 {
					name = strings.ToLower(f[0])
				}
				if !tags[name] {
					return "", fmt.Errorf("Unsupported start tag \"%s\" at byte offset %d", name, i)
				}
				open = append(open, name)
			}
			i += end + 1
		default:
			out.WriteByte(in[i])
			i++
		}
	}
	if len(open) > 0 {
		return "", errors.New("Can't find end tag corresponding to start tag \"" + open[len(open)-1] + "\"")
	}
	return out.String(), nil
}

// entity reads one HTML entity: the four names the Bot API knows, and numbers.
func entity(t string) (rune, int) {
	for name, r := range map[string]rune{"&lt;": '<', "&gt;": '>', "&amp;": '&', "&quot;": '"'} {
		if strings.HasPrefix(t, name) {
			return r, len(name)
		}
	}
	end := strings.IndexByte(t, ';')
	if end < 3 || end > 10 || t[1] != '#' {
		return 0, 0
	}
	num, base := t[2:end], 10
	if num[0] == 'x' || num[0] == 'X' {
		num, base = num[1:], 16
	}
	n, err := strconv.ParseInt(num, base, 32)
	if err != nil || n <= 0 || n > 0x10ffff {
		return 0, 0
	}
	return rune(n), end + 1
}
