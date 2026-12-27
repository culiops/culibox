package telegram

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/channel"
)

const (
	apiBase = "https://api.telegram.org"
	maxBody = 8 << 20 // of an answer
)

// api calls methods of the Bot API. The token is a part of every address, so it
// lives in a closure, where no print of a struct finds it, and no error of
// net/http leaves this file: a *url.Error holds the whole address.
type api struct {
	client *http.Client
	url    func(method string) string
	most   int64 // maxBody; less in a test
}

func newAPI(opt Options, token string) *api {
	base := strings.TrimRight(opt.Base, "/")
	if base == "" {
		base = apiBase
	}
	var c http.Client
	if opt.HTTP != nil {
		c = *opt.HTTP
	} else {
		c.Transport = transport()
	}
	// A redirect would carry the address, token and all, to another host in the
	// Referer header.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &api{client: &c, url: func(method string) string { return base + "/bot" + token + "/" + method }, most: maxBody}
}

// transport is Go's own, with HTTP/1.1 only: there a call that runs out of time
// closes its connection. An HTTP/2 connection that died while a laptop slept is
// used again for the next call, which then hangs too.
func transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	t.ForceAttemptHTTP2 = false
	// The clone still offers HTTP/2 while it signs on (its TLS settings come with
	// it), and the service then speaks it to a client that cannot read it.
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = new(tls.Config)
	}
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	t.IdleConnTimeout = 30 * time.Second
	return t
}

// kind is what an error means for the caller.
type kind int

const (
	kindOther    kind = iota
	kindSame          // the message is like that already
	kindEntities      // the HTML was refused
	kindURL           // the address of a button was refused
	kindLong          // the message is too long
	kindWait          // too many requests
	kindLarge         // the answer is over maxBody
)

// callError is a call that failed, in words of this package only: what the
// service or net/http said may hold the token or a word of a message.
type callError struct {
	method string
	what   string
	kind   kind
	wait   time.Duration // kindWait: how long
	update int64         // kindLarge: the first update in the answer, or 0
	unsent bool
	cause  error // one of the errors of channel or context, or nil
}

func (e *callError) Error() string { return "telegram " + e.method + ": " + e.what }
func (e *callError) Unwrap() error { return e.cause }

// Unsent reports that the service certainly did not carry out the call, so
// trying again cannot do it twice.
func (e *callError) Unsent() bool { return e.unsent }

// call sends in to a method and reads its result into out.
func (a *api) call(ctx context.Context, method string, timeout time.Duration, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return &callError{method: method, what: "the request cannot be written", unsent: true}
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, a.url(method), bytes.NewReader(body))
	if err != nil {
		return &callError{method: method, what: "the address of the service is not valid", unsent: true}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return netError(ctx, method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, a.most+1))
	if err != nil {
		return netError(ctx, method, err)
	}
	if int64(len(data)) > a.most {
		return &callError{method: method, what: "the answer is too large", kind: kindLarge, update: firstUpdate(data)}
	}
	var ans struct {
		OK          *bool           `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	// Something between here and the service (a proxy, a sign-in page of a
	// network) may answer instead. Only an answer in the service's own form
	// counts, a 401 above all.
	if json.Unmarshal(data, &ans) != nil || ans.OK == nil {
		return &callError{method: method, what: fmt.Sprintf("status %d, and the answer is not one of the service", resp.StatusCode)}
	}
	if !*ans.OK {
		return refusal(method, resp.StatusCode, ans.Description, ans.Parameters.RetryAfter)
	}
	if out != nil && json.Unmarshal(ans.Result, out) != nil {
		return &callError{method: method, what: "the answer cannot be read"}
	}
	return nil
}

// updateHead is the start of an answer of getUpdates. The service writes the
// number of an update before its content, so no words of a person come first.
var updateHead = regexp.MustCompile(`^\s*\{\s*"ok"\s*:\s*true\s*,\s*"result"\s*:\s*\[\s*\{\s*"update_id"\s*:\s*([0-9]{1,18})\s*,`)

func firstUpdate(data []byte) int64 {
	m := updateHead.FindSubmatch(data[:min(len(data), 512)])
	if m == nil {
		return 0
	}
	id, _ := strconv.ParseInt(string(m[1]), 10, 64)
	return id
}

// refusal sorts an answer with ok false. The description is looked at, never
// repeated: it can quote the message.
func refusal(method string, status int, description string, retryAfter int) error {
	e := &callError{method: method, what: fmt.Sprintf("refused with status %d", status), unsent: status < 500}
	d := strings.ToLower(description)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(d, w) {
				return true
			}
		}
		return false
	}
	switch {
	case status == http.StatusUnauthorized, status == http.StatusNotFound && method == "getMe":
		e.what, e.cause = channel.ErrToken.Error(), channel.ErrToken
	case status == http.StatusConflict:
		e.what, e.cause = channel.ErrTaken.Error(), channel.ErrTaken
	case status == http.StatusTooManyRequests:
		e.kind, e.what, e.wait = kindWait, "too many requests", time.Duration(max(retryAfter, 1))*time.Second
	case status == http.StatusForbidden:
		e.what = "the bot may not write to this chat, the person may have blocked it"
	case status != http.StatusBadRequest:
	case has("message is not modified"):
		e.kind, e.what = kindSame, "the message is like that already"
	case has("parse entities"):
		e.kind, e.what = kindEntities, "the formatting was refused"
	case has("button url", "button_url", "http url"):
		e.kind, e.what = kindURL, "the address of a button was refused"
	case has("message is too long", "text is too long", "message_too_long"):
		e.kind, e.what = kindLong, "the message is too long"
	case has("chat not found"):
		e.what = "the chat was not found"
	case has("message to edit not found", "message can't be edited"):
		e.what = "the message cannot be changed any more"
	}
	return e
}

// netError says what broke without the words of net/http.
func netError(ctx context.Context, method string, err error) error {
	e := &callError{method: method, what: "the connection broke"}
	var dns *net.DNSError
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	var timeout net.Error
	switch {
	case ctx.Err() != nil:
		e.what, e.cause = "stopped", ctx.Err()
	case errors.As(err, &dns):
		e.what, e.unsent = "the name of the service cannot be resolved", true
	case errors.As(err, &cert):
		e.what, e.unsent = "the certificate of the service was not accepted", true
	case errors.As(err, &op) && op.Op == "dial":
		e.what, e.unsent = "no connection to the service", true
	case errors.As(err, &timeout) && timeout.Timeout():
		e.what = "no answer in time"
	}
	return e
}
