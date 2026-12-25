package faketg

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

var token = "12345:" + strings.Repeat("A", 35)

type answer struct {
	OK          bool            `json:"ok"`
	Code        int             `json:"error_code"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

func post(t *testing.T, base, tok, method, body string) answer {
	t.Helper()
	r, err := http.Post(base+"/bot"+tok+"/"+method, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	defer r.Body.Close()
	var a answer
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return a
}

func start(t *testing.T) (*Server, string) {
	t.Helper()
	s := New(token)
	base, err := s.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, base
}

func TestHTML(t *testing.T) {
	for in, want := range map[string]string{
		"<b>a</b> &lt;x&gt; &amp;amp; &#33;":              "a <x> &amp; !",
		"<blockquote><pre>a\n  b</pre></blockquote>\nend": "a\n  b\nend",
		"a & b &nbsp;": "a & b &nbsp;",
	} {
		if got, err := parseHTML(in); err != nil || got != want {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"<b>a", "a</b>", "<b>a</i>", "<div>a</div>", "a < b", "<br>", "1 <2> 3"} {
		if got, err := parseHTML(in); err == nil {
			t.Errorf("%q is read as %q, want an error", in, got)
		}
	}
}

func TestRules(t *testing.T) {
	s, base := start(t)
	s.Say(7, "Ann", "hello")
	send := func(rest string) answer { return post(t, base, token, "sendMessage", `{"chat_id":7,`+rest+`}`) }
	for name, c := range map[string]struct{ rest, want string }{
		"broken HTML": {`"text":"<b>x","parse_mode":"HTML"`, "can't parse entities"},
		"empty":       {`"text":" \n"`, "message text is empty"},
		"too long":    {`"text":"` + strings.Repeat("x", 4097) + `"`, "message is too long"},
		"long data":   {`"text":"x","reply_markup":{"inline_keyboard":[[{"text":"1","callback_data":"` + strings.Repeat("d", 65) + `"}]]}`, "BUTTON_DATA_INVALID"},
		"local URL":   {`"text":"x","reply_markup":{"inline_keyboard":[[{"text":"1","url":"http://localhost:1"}]]}`, "Wrong HTTP URL"},
		"no message":  {`"text":"x","reply_parameters":{"message_id":99}`, "message to be replied not found"},
	} {
		if a := send(c.rest); a.OK || a.Code != 400 || !strings.Contains(a.Description, c.want) {
			t.Errorf("%s: %+v", name, a)
		}
	}
	if a := send(`"text":"` + strings.Repeat("x", 4096) + `"`); !a.OK {
		t.Errorf("4096 characters: %+v", a)
	}
	if a := post(t, base, "1:x", "getMe", ""); a.Code != 401 {
		t.Errorf("another token: %+v", a)
	}
	if a := post(t, base, token, "sendMessage", `{"chat_id":8,"text":"x"}`); a.OK {
		t.Error("the bot wrote to a chat that never wrote to it")
	}
}

func TestUpdates(t *testing.T) {
	s, base := start(t)
	first := make(chan answer, 1)
	go func() { first <- post(t, base, token, "getUpdates", `{"timeout":50}`) }()
	waitFor(t, s.Polling)
	second := make(chan answer, 1)
	go func() { second <- post(t, base, token, "getUpdates", `{"timeout":50,"allowed_updates":["message"]}`) }()
	if a := <-first; a.Code != 409 {
		t.Fatalf("the poll that waited: %+v", a)
	}
	waitFor(t, s.Polling)
	s.Edit(7, "Ann", "changed")
	s.Say(7, "Ann", "one")
	if a := <-second; !a.OK || !strings.Contains(string(a.Result), `"one"`) || strings.Contains(string(a.Result), "changed") {
		t.Fatalf("the second poll: %s", a.Result)
	}
	s.Say(7, "Ann", "two")
	s.Say(7, "Ann", "three")
	if a := post(t, base, token, "getUpdates", `{"offset":-1}`); strings.Contains(string(a.Result), "two") || !strings.Contains(string(a.Result), "three") {
		t.Fatalf("offset -1: %s", a.Result)
	}
	if n := s.Waiting(); n != 1 {
		t.Fatalf("%d updates wait after offset -1", n)
	}
	if a := post(t, base, token, "getUpdates", `{"offset":999999}`); !strings.Contains(string(a.Result), "three") {
		t.Fatalf("an offset ahead of the queue: %s", a.Result)
	}
}

func TestControl(t *testing.T) {
	s, base := start(t)
	ctl, stop, err := s.StartControl("127.0.0.1:0", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ask := func(method, path, body, token, host string) (int, string) {
		req, err := http.NewRequest(method, ctl+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set(ControlHeader, token)
		}
		if host != "" {
			req.Host = host
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	do := func(path, body string) {
		if code, b := ask("POST", path, body, "secret", ""); code != 204 {
			t.Fatalf("%s: %d %s", path, code, b)
		}
	}
	do("/say", `{"text":"hello"}`)
	post(t, base, token, "sendMessage", `{"chat_id":7,"text":"hi"}`)
	do("/reply", `{"msg":2,"text":"back"}`)
	do("/tap", `{"msg":2,"data":"d"}`)
	do("/tamper", `{"msg":2,"text":"other"}`)
	do("/fail", `{"method":"getMe","status":500,"description":"Internal Server Error"}`)
	if a := post(t, base, token, "getMe", ""); a.Code != 500 {
		t.Fatalf("a failure asked for: %+v", a)
	}
	if _, b := ask("GET", "/messages", "", "secret", "localhost"); !strings.Contains(b, `"text":"other"`) || s.Waiting() != 3 {
		t.Fatalf("messages %s, %d updates", b, s.Waiting())
	}

	// What a page of another site could try, and an address others can reach.
	for name, c := range map[string]struct{ token, host string }{
		"no token":        {"", ""},
		"a wrong token":   {"guess", ""},
		"another Host":    {"secret", "evil.example"},
		"a rebound Host":  {"secret", "127.0.0.1.evil.example:80"},
		"a network's own": {"secret", "192.0.2.1"},
	} {
		if code, _ := ask("POST", "/say", `{"text":"rm"}`, c.token, c.host); code != 403 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if s.Waiting() != 3 {
		t.Errorf("a refused request did something: %d updates", s.Waiting())
	}
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "[::]:0"} {
		if _, err := s.Start(addr); err == nil {
			t.Errorf("the Bot API listens on %q", addr)
		}
		if _, _, err := s.StartControl(addr, "secret"); err == nil {
			t.Errorf("the control API listens on %q", addr)
		}
	}
	if _, _, err := s.StartControl("127.0.0.1:0", ""); err == nil {
		t.Error("the control API runs without a token")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(end) {
			t.Fatal("it did not happen in 5 s")
		}
		time.Sleep(2 * time.Millisecond)
	}
}
