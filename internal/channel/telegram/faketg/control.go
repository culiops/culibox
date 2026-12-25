package faketg

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"
)

// ControlHeader carries the token of the control API. A page of another site
// can send a request to this machine, but not one with this header.
const ControlHeader = "X-Faketg-Token"

// StartControl listens on addr, on this machine only, with a small JSON API to
// play the person: GET /messages, /toasts, /calls and POST /say, /reply, /tap,
// /photo, /tamper, /forget, /fail, /lose, /heal. What is said there can end up
// typed into a real agent's session, so every request needs token in
// ControlHeader and a Host of this machine.
func (s *Server) StartControl(addr, token string) (string, func(), error) {
	if token == "" {
		return "", nil, errors.New("the control API needs a token")
	}
	ln, err := listenLocal(addr)
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: guard(token, s.control()), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return "http://" + ln.Addr().String(), func() { _ = srv.Close() }, nil
}

// guard lets a request through that names this machine as its Host and has the
// token.
func guard(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localHost(r.Host) {
			http.Error(w, "the Host is not this machine", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(ControlHeader)), []byte(token)) != 1 {
			http.Error(w, "send the control token in "+ControlHeader, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func localHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func (s *Server) control() http.Handler {
	type body struct {
		From        int64  `json:"from"`
		Name        string `json:"name"`
		Msg         int64  `json:"msg"`
		Text        string `json:"text"`
		Data        string `json:"data"`
		Method      string `json:"method"`
		Status      int    `json:"status"`
		Description string `json:"description"`
		Times       int    `json:"times"`
	}
	mux := http.NewServeMux()
	get := func(path string, f func() any) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(f())
		})
	}
	post := func(path string, f func(b body)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			b := body{From: 7, Name: "Ann", Times: 1}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil && r.ContentLength != 0 {
				http.Error(w, "the body must be JSON", http.StatusBadRequest)
				return
			}
			f(b)
			w.WriteHeader(http.StatusNoContent)
		})
	}
	get("/messages", func() any { return s.Messages() })
	get("/toasts", func() any { return s.Toasts() })
	get("/calls", func() any { return s.Calls() })
	post("/say", func(b body) { s.Say(b.From, b.Name, b.Text) })
	post("/reply", func(b body) { s.Reply(b.From, b.Msg, b.Text) })
	post("/tap", func(b body) { s.Tap(b.From, b.Msg, b.Data) })
	post("/photo", func(b body) { s.Photo(b.From, b.Name) })
	post("/tamper", func(b body) { s.Tamper(b.Msg, b.Text) })
	post("/forget", func(b body) { s.Forget(b.Msg) })
	post("/fail", func(b body) { s.Fail(b.Method, b.Status, b.Description, b.Times) })
	post("/lose", func(b body) { s.Lose(b.Method, b.Times) })
	post("/heal", func(body) { s.Heal() })
	return mux
}
