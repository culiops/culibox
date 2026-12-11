package mcpfwd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// FuzzReplyPath runs the untrusted path of one exchange without the network:
// the box line through inspect, its stateless headers and refuseLine, then the
// reply bytes as a JSON reply (readJSON) or as an event stream (readSSE), with
// the body cut in two reads at split so a line or an event can straddle them.
// That covers the walkers, classify, check, deliver and withoutRepeats, the
// event parser and the token check. Properties: no panic and no endless loop;
// every line emitted is one valid JSON value with no raw CR or LF (the box's
// framing); no string in an emitted line, key or value, decoded, holds the
// token. A token split across strings or events, or encoded, is a known limit
// (docs/SECURITY.md) and is not what this checks. Seeds: testdata/fuzz.
func FuzzReplyPath(f *testing.F) {
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`), false, uint16(0))
	f.Fuzz(func(t *testing.T, boxLine, reply []byte, sse bool, split uint16) {
		if len(boxLine) > 64<<10 || len(reply) > 256<<10 {
			return
		}
		token := []byte(testToken)
		emit := func(b []byte) error {
			checkEmitted(t, b, token)
			return nil
		}
		msg, ok := inspect(boxLine)
		if ok {
			msg.mcpHeaders()
		}
		refuseLine(context.Background(), boxLine, OutcomeBadLine, errorMessage(textBadLine), emit)
		// As exchangeBy: the exchange is built on the line's ids either way.
		x := newExchange(Upstream{Token: token}, testHost, &State{}, emit, msg.ids)
		x.ctx = context.Background()
		if !ok {
			x.fail(OutcomeBadLine, textBadLine)
			return
		}
		if msg.initialize && len(msg.ids) == 1 {
			x.initIndex = 0
		}
		cut := int(split) % (len(reply) + 1)
		body := io.MultiReader(bytes.NewReader(reply[:cut]), bytes.NewReader(reply[cut:]))
		stopped := func(bool) (string, bool) { return "", false }
		if sse {
			x.readSSE(body, stopped)
			return
		}
		size := int64(len(reply))
		if split&1 == 1 {
			size = -1 // no Content-Length
		}
		x.readJSON(body, size, stopped)
	})
}

// checkEmitted holds a line the box would get to the fuzz properties.
func checkEmitted(t *testing.T, b, token []byte) {
	t.Helper()
	if !json.Valid(b) || bytes.ContainsAny(b, "\r\n") {
		t.Fatalf("emitted a line that is not one JSON line: %q", b)
	}
	if bytes.Contains(b, token) {
		t.Fatalf("emitted the token: %q", b)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err != nil {
			if err != io.EOF {
				t.Fatalf("emitted line %q does not decode: %v", b, err)
			}
			return
		}
		if s, ok := tok.(string); ok && strings.Contains(s, string(token)) {
			t.Fatalf("emitted a string that holds the token: %q", b)
		}
	}
}
