package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// windowCall posts /v1/aws/window as testBox's own socket would, unless ctx
// chooses another presenter.
func windowCall(b *Broker, tok string, ctx func(context.Context) context.Context) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/aws/window", nil)
	if ctx == nil {
		ctx = func(c context.Context) context.Context { return withBox(c, testBox) }
	}
	r = r.WithContext(ctx(r.Context()))
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	b.Handler().ServeHTTP(w, r)
	return w
}

func decodeWindow(t *testing.T, w *httptest.ResponseRecorder) windowReply {
	t.Helper()
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d type %q cache %q: %s", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"), w.Body)
	}
	var out windowReply
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return out
}

// windowSetup is setup with the broker's start well before the fake clock, so
// the restart hold is off unless a test turns it on.
func windowSetup(t *testing.T, sessions map[string]SessionView) (*Broker, *memRec, *time.Time) {
	t.Helper()
	b, _, rec, now := setup(t, sessions)
	b.started = now.Add(-24 * time.Hour)
	withTimers(b)
	return b, rec, now
}

func windowRows(t *testing.T, b *Broker, sid string) windowReply {
	t.Helper()
	return decodeWindow(t, windowCall(b, tokA(sid), nil))
}

func rowOf(t *testing.T, r windowReply, name string) windowRow {
	t.Helper()
	for _, row := range r.Connections {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("no row %q in %+v", name, r.Connections)
	return windowRow{}
}

func setExp(b *Broker, sid string, exp time.Time) {
	b.mu.Lock()
	b.noteElevatedExp(sid, exp)
	b.mu.Unlock()
}

func TestWindowOpenRow(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	if _, err := b.Elevate("c-1", connReq("a", 60)); err != nil {
		t.Fatal(err)
	}
	r := windowRows(t, b, "c-1")
	if !r.Now.Equal(*now) || len(r.Connections) != 2 || r.Connections[0].Name != "a" || r.Connections[1].Name != "b" {
		t.Fatalf("reply %+v", r)
	}
	a, bb := r.Connections[0], r.Connections[1]
	if a.Window != "open" || a.Role != "agentbox-a-write" || !a.Until.Equal(now.Add(60*time.Minute)) ||
		!a.WriteMintsUntil.Equal(now.Add(44*time.Minute)) || !a.WriteValidUntil.IsZero() {
		t.Fatalf("row a %+v", a)
	}
	if bb.Window != "none" || bb.Role != "" || !bb.Until.IsZero() || !bb.WriteMintsUntil.IsZero() || !bb.WriteValidUntil.IsZero() {
		t.Fatalf("row b %+v", bb)
	}
	setExp(b, "c-1", now.Add(15*time.Minute))
	a = rowOf(t, windowRows(t, b, "c-1"), "a")
	if !a.WriteValidUntil.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("row a after a mint %+v", a)
	}
}

func TestWindowTailBoundary(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	if _, err := b.Elevate("c-1", connReq("a", 30)); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(30*time.Minute - minElevatedRemaining) // exactly the last minting instant
	if !elevatedNow(b, "c-1", *now) {
		t.Fatal("not elevated at the last minting instant")
	}
	a := rowOf(t, windowRows(t, b, "c-1"), "a")
	if !a.WriteMintsUntil.Equal(*now) || a.Window != "open" {
		t.Fatalf("row a %+v at %v", a, *now)
	}
	*now = now.Add(time.Second)
	if elevatedNow(b, "c-1", *now) {
		t.Fatal("still elevated one second later")
	}
	a = rowOf(t, windowRows(t, b, "c-1"), "a")
	if !a.WriteMintsUntil.Before(*now) {
		t.Fatalf("write_mints_until %v is not past at %v", a.WriteMintsUntil, *now)
	}
}

func TestWindowPendingIsNone(t *testing.T) {
	// blockedBroker serves the legacy binding; this one grants on a connection.
	b, rec, now := blockedBroker(t)
	b.lookup = withTestBox(func(string) (SessionView, bool) { return elevConns(), true })
	b.started = now.Add(-24 * time.Hour)
	done := make(chan error, 1)
	go func() { _, err := b.Elevate("c-1", connReq("a", 60)); done <- err }()
	<-rec.entered
	b.mu.Lock()
	pending := b.elev["c-1"] != nil && b.elev["c-1"].pending
	b.mu.Unlock()
	if !pending {
		t.Fatal("grant is not pending")
	}
	r := b.windowState("c-1", elevConns())
	close(rec.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(r.Connections) != 2 {
		t.Fatalf("rows %+v", r.Connections)
	}
	for _, row := range r.Connections {
		if row.Window != "none" || row.Role != "" || !row.Until.IsZero() {
			t.Fatalf("pending grant shown as %+v", row)
		}
	}
	if a := rowOf(t, b.windowState("c-1", elevConns()), "a"); a.Window != "open" {
		t.Fatalf("after the row is written: %+v", a)
	}
}

// A re-grant of the same connection after a drop is pending while its row is
// written, and Elevate has already moved the drop leftover onto it. The row
// must still say that write credentials already issued stay valid.
func TestWindowPendingRegrantKeepsLeftover(t *testing.T) {
	b, rec, now := blockedBroker(t)
	b.lookup = withTestBox(func(string) (SessionView, bool) { return elevConns(), true })
	b.started = now.Add(-24 * time.Hour)
	first := make(chan error, 1)
	go func() { _, err := b.Elevate("c-1", connReq("a", 60)); first <- err }()
	<-rec.entered
	close(rec.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	valid := now.Add(10 * time.Minute)
	setExp(b, "c-1", valid)
	if _, ok := b.Drop("c-1", CredCookie); !ok {
		t.Fatal("no window to drop")
	}
	rec.release = make(chan struct{})
	second := make(chan error, 1)
	go func() { _, err := b.Elevate("c-1", connReq("a", 60)); second <- err }()
	<-rec.entered
	b.mu.Lock()
	pending := b.elev["c-1"] != nil && b.elev["c-1"].pending
	_, hasDrop := b.dropped["c-1"]
	b.mu.Unlock()
	if !pending || hasDrop {
		t.Fatalf("pending=%v hasDrop=%v; want the leftover moved onto a pending window", pending, hasDrop)
	}
	r := b.windowState("c-1", elevConns())
	close(rec.release)
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	a := rowOf(t, r, "a")
	if a.Window != "none" || a.Role != "agentbox-a-write" || !a.WriteValidUntil.Equal(valid) || !a.Until.IsZero() || !a.WriteMintsUntil.IsZero() {
		t.Fatalf("pending re-grant row a %+v; want none, the write role and write_valid_until %v", a, valid)
	}
	if bRow := rowOf(t, r, "b"); bRow.Window != "none" || !bRow.WriteValidUntil.IsZero() {
		t.Fatalf("row b %+v", bRow)
	}
	if a := rowOf(t, b.windowState("c-1", elevConns()), "a"); a.Window != "open" || !a.WriteValidUntil.Equal(valid) {
		t.Fatalf("after the row is written: %+v", a)
	}
}

func TestWindowDroppedLeftover(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	if _, err := b.Elevate("c-1", connReq("a", 60)); err != nil {
		t.Fatal(err)
	}
	setExp(b, "c-1", now.Add(10*time.Minute))
	if _, ok := b.Drop("c-1", CredCookie); !ok {
		t.Fatal("no window to drop")
	}
	r := windowRows(t, b, "c-1")
	a := rowOf(t, r, "a")
	if a.Window != "none" || a.Role != "agentbox-a-write" || !a.WriteValidUntil.Equal(now.Add(10*time.Minute)) || !a.Until.IsZero() {
		t.Fatalf("row a %+v", a)
	}
	if bb := rowOf(t, r, "b"); bb.Role != "" || !bb.WriteValidUntil.IsZero() {
		t.Fatalf("row b %+v", bb)
	}
	*now = now.Add(10 * time.Minute)
	a = rowOf(t, windowRows(t, b, "c-1"), "a")
	if !a.WriteValidUntil.IsZero() || a.Role != "" {
		t.Fatalf("row a at expiry %+v", a)
	}
	b.mu.Lock()
	_, kept := b.dropped["c-1"]
	b.mu.Unlock()
	if !kept {
		t.Fatal("the read pruned the drop leftover")
	}
}

func TestWindowExtendMovesUntil(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	if _, err := b.Elevate("c-1", connReq("a", 30)); err != nil {
		t.Fatal(err)
	}
	if a := rowOf(t, windowRows(t, b, "c-1"), "a"); !a.Until.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("row a %+v", a)
	}
	if _, err := b.Elevate("c-1", connReq("a", 60)); err != nil {
		t.Fatal(err)
	}
	a := rowOf(t, windowRows(t, b, "c-1"), "a")
	if !a.Until.Equal(now.Add(60*time.Minute)) || !a.WriteMintsUntil.Equal(now.Add(44*time.Minute)) {
		t.Fatalf("row a after extend %+v", a)
	}
}

func TestWindowExpiredIsNone(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	ts := withTimers(b)
	if _, err := b.Elevate("c-1", connReq("a", 30)); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(30 * time.Minute)
	(*ts)[0].f()
	a := rowOf(t, windowRows(t, b, "c-1"), "a")
	if a.Window != "none" || a.Role != "" || !a.Until.IsZero() || !a.WriteMintsUntil.IsZero() || !a.WriteValidUntil.IsZero() {
		t.Fatalf("row a %+v", a)
	}
}

func TestWindowNoElevateConnNeverHasRole(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": liveConns(), "c-2": elevConns()})
	check := func(when string) {
		t.Helper()
		if bb := rowOf(t, windowRows(t, b, "c-1"), "b"); bb.Window != "none" || bb.Role != "" {
			t.Fatalf("%s: row b %+v", when, bb)
		}
	}
	check("idle")
	// Another session's window must not show on this one.
	if _, err := b.Elevate("c-2", connReq("a", 60)); err != nil {
		t.Fatal(err)
	}
	check("other session open")
	// Even a leftover recorded against the name "b" (not reachable: a grant for b
	// is refused) shows no role: b has no elevate role to name.
	b.mu.Lock()
	b.dropped["c-1"] = droppedWin{conn: "b", lastValid: now.Add(5 * time.Minute)}
	b.mu.Unlock()
	check("leftover on b")
}

func TestWindowLegacyBindingHasNoRows(t *testing.T) {
	b, _, _ := windowSetup(t, map[string]SessionView{"aws-1": liveElev()})
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	w := windowCall(b, tokA("aws-1"), nil)
	decodeWindow(t, w)
	if !strings.Contains(w.Body.String(), `"connections":[]`) {
		t.Fatalf("body %s", w.Body)
	}
}

func TestWindowRestartHold(t *testing.T) {
	sv := elevConns()
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": sv})
	b.started = *now
	hold := now.Add(16 * time.Minute)

	r := windowRows(t, b, "c-1") // Started zero: may predate the broker
	if !r.RestartedAt.Equal(*now) || !r.RestartHoldUntil.Equal(hold) {
		t.Fatalf("zero Started: %+v", r)
	}

	sv.Started = now.Add(-time.Minute)
	b.lookup = withTestBox(func(string) (SessionView, bool) { return sv, true })
	if r = windowRows(t, b, "c-1"); !r.RestartedAt.Equal(*now) || !r.RestartHoldUntil.Equal(hold) {
		t.Fatalf("Started before the broker: %+v", r)
	}

	sv.Started = now.Add(time.Second)
	if r = windowRows(t, b, "c-1"); !r.RestartedAt.IsZero() || !r.RestartHoldUntil.IsZero() {
		t.Fatalf("Started after the broker: %+v", r)
	}

	sv.Started = time.Time{}
	*now = hold
	if r = windowRows(t, b, "c-1"); !r.RestartedAt.IsZero() || !r.RestartHoldUntil.IsZero() {
		t.Fatalf("at the end of the hold: %+v", r)
	}
}

func TestWindowReplyKeys(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	b.started = *now
	req := connReq("a", 60)
	req.Reason = "rotate the secret hush"
	if _, err := b.Elevate("c-1", req); err != nil {
		t.Fatal(err)
	}
	setExp(b, "c-1", now.Add(15*time.Minute))
	w := windowCall(b, tokA("c-1"), nil)
	decodeWindow(t, w)
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	top := map[string]bool{"now": true, "restarted_at": true, "restart_hold_until": true, "connections": true}
	for k := range m {
		if !top[k] {
			t.Fatalf("unexpected top-level key %q: %s", k, w.Body)
		}
	}
	rowKeys := map[string]bool{"name": true, "window": true, "role": true, "until": true, "write_mints_until": true, "write_valid_until": true}
	for _, row := range m["connections"].([]any) {
		for k := range row.(map[string]any) {
			if !rowKeys[k] {
				t.Fatalf("unexpected row key %q: %s", k, w.Body)
			}
		}
	}
	for _, leak := range []string{"prof-a", "prof-b", "source", "arn:", "reason", "bucket-a", "bucket-b", "hush", "sandbox", "company-prod"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Fatalf("body leaks %q: %s", leak, w.Body)
		}
	}
	if !strings.Contains(w.Body.String(), `"restarted_at"`) {
		t.Fatalf("restart hold not in the body: %s", w.Body)
	}
}

func TestWindowRefusals(t *testing.T) {
	stale := liveConns()
	stale.Nonce = nonceB
	dead := liveConns()
	dead.Live = false
	b, rec, _ := windowSetup(t, map[string]SessionView{"ok": liveConns(), "stale": stale, "dead": dead})
	badMAC := tokA("ok")
	badMAC = badMAC[:len(badMAC)-1] + map[bool]string{true: "0", false: "1"}[badMAC[len(badMAC)-1] != '0']

	denied := deniedReply(liveConns(), kindAWS)
	errOf := func(w *httptest.ResponseRecorder) string {
		var e struct{ Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		return e.Error
	}

	get := httptest.NewRequest(http.MethodGet, "/v1/aws/window", nil)
	get = get.WithContext(withBox(get.Context(), testBox))
	get.Header.Set("Authorization", "Bearer "+tokA("ok"))
	gw := httptest.NewRecorder()
	b.Handler().ServeHTTP(gw, get)
	if gw.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: status %d", gw.Code)
	}

	cases := []struct {
		name   string
		tok    string
		ctx    func(context.Context) context.Context
		status int
	}{
		{"no bearer", "", nil, 401},
		{"bad MAC", badMAC, nil, 401},
		{"stale nonce", tokA("stale"), nil, 403},
		{"not live", tokA("dead"), nil, 403},
		{"unknown session", tokA("nobody"), nil, 403},
		{"other box", tokA("ok"), func(c context.Context) context.Context { return withBox(c, "other") }, 403},
		{"host socket of another session", tokA("ok"), func(c context.Context) context.Context { return withHost(c, "x") }, 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := windowCall(b, tc.tok, tc.ctx)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if tc.status == 403 && errOf(w) != denied {
				t.Fatalf("body %q, want %q", errOf(w), denied)
			}
		})
	}
	if rows := rec.snapshot(); len(rows) != 0 {
		t.Fatalf("refusals wrote audit rows: %+v", rows)
	}
	rec.mu.Lock()
	appr := len(rec.appr)
	rec.mu.Unlock()
	if appr != 0 {
		t.Fatalf("refusals wrote approval rows: %d", appr)
	}

	// The shared socket (boxes from before the per-box sockets) serves nothing.
	if w := windowCall(b, tokA("ok"), withShared); w.Code == 200 {
		t.Fatalf("shared socket served: %s", w.Body)
	}
}

func TestWindowHostSessionOnItsSocket(t *testing.T) {
	sv := elevConns()
	sv.Host, sv.Boxed = true, false
	b, _, _ := windowSetup(t, map[string]SessionView{"h-1": sv})
	w := windowCall(b, tokA("h-1"), func(c context.Context) context.Context { return withHost(c, "h-1") })
	if r := decodeWindow(t, w); len(r.Connections) != 2 {
		t.Fatalf("rows %+v", r.Connections)
	}
	w = windowCall(b, tokA("h-1"), nil) // withBox(testBox): a Host session has no box
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Host session") {
		t.Fatalf("via a box: %d %s", w.Code, w.Body)
	}
}

// No build tag: this is the macOS path and must compile and run on darwin vet.
func TestWindowMacOSSourceCheck(t *testing.T) {
	b, _, _ := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	allowed := false
	src := &fakeBoxSource{ok: func(box string, _ netip.Addr) bool { return allowed && box == testBox }}
	b.SetBoxSource(src)
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/aws/window", nil)
		r.RemoteAddr = "192.168.64.5:5555"
		r.Header.Set("Authorization", "Bearer "+tokA("c-1"))
		w := httptest.NewRecorder()
		b.Handler().ServeHTTP(w, r)
		return w
	}
	allowed = true
	decodeWindow(t, post())
	allowed = false
	if w := post(); w.Code != http.StatusForbidden {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if calls := src.calls(); len(calls) != 2 || calls[0].box != testBox {
		t.Fatalf("source asks %+v", calls)
	}
}

// The box script tests for a key, not a zero time: an absent value must be
// absent from the JSON, not "0001-01-01T00:00:00Z".
func TestWindowAbsentKeysAreAbsent(t *testing.T) {
	b, _, _ := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	if _, err := b.Elevate("c-1", connReq("a", 60)); err != nil { // open, no write credential issued yet
		t.Fatal(err)
	}
	w := windowCall(b, tokA("c-1"), nil)
	decodeWindow(t, w)
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"restarted_at", "restart_hold_until"} {
		if _, has := m[k]; has {
			t.Fatalf("no restart hold, yet top-level %q is present: %s", k, w.Body)
		}
	}
	if _, has := m["now"]; !has {
		t.Fatalf("now is missing: %s", w.Body)
	}
	rows := map[string]map[string]any{}
	for _, r := range m["connections"].([]any) {
		row := r.(map[string]any)
		rows[row["name"].(string)] = row
	}
	absent := func(row map[string]any, keys ...string) {
		t.Helper()
		for _, k := range keys {
			if v, has := row[k]; has {
				t.Fatalf("row %v: key %q present (%v), want absent: %s", row["name"], k, v, w.Body)
			}
		}
	}
	absent(rows["b"], "role", "until", "write_mints_until", "write_valid_until")
	if rows["b"]["window"] != "none" {
		t.Fatalf("row b %v", rows["b"])
	}
	absent(rows["a"], "write_valid_until")
	for _, k := range []string{"role", "until", "write_mints_until"} {
		if _, has := rows["a"][k]; !has || rows["a"]["window"] != "open" {
			t.Fatalf("open row a lacks %q: %v", k, rows["a"])
		}
	}

	// After the window ends with nothing issued, row a goes back to bare.
	if _, ok := b.Drop("c-1", CredCookie); !ok {
		t.Fatal("no window to drop")
	}
	w = windowCall(b, tokA("c-1"), nil)
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, r := range m["connections"].([]any) {
		absent(r.(map[string]any), "role", "until", "write_mints_until", "write_valid_until")
	}
}
