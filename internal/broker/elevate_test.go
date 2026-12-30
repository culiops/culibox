package broker

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
)

const writeRole = "arn:aws:iam::123456789012:role/agentbox-agent-write"

type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped bool
}

func (t *fakeTimer) Stop() bool { was := !t.stopped; t.stopped = true; return was }

func withTimers(b *Broker) *[]*fakeTimer {
	ts := &[]*fakeTimer{}
	b.after = func(d time.Duration, f func()) stopper {
		t := &fakeTimer{d: d, f: f}
		*ts = append(*ts, t)
		return t
	}
	return ts
}

func elevBnd() *config.AWSBinding {
	b := binding()
	b.Label = "sandbox"
	b.Elevate = &config.AWSElevate{RoleARN: writeRole}
	return b
}

func liveElev() SessionView {
	return SessionView{Agent: "aws", Nonce: nonceA, Boxed: true, Live: true, Exclusive: true, AWS: elevBnd()}
}

func cookie(min int) ElevateRequest { return ElevateRequest{Minutes: min, Cred: CredCookie} }

func TestElevateGrantsAndAudits(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	v, err := b.Elevate("aws-1", ElevateRequest{Minutes: 60, Reason: "apply vpc", Cred: CredCookie})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Active || !v.Until.Equal(now.Add(time.Hour)) || !v.GrantedAt.Equal(*now) || v.Reason != "apply vpc" {
		t.Fatalf("view %+v", v)
	}
	if len(*ts) != 1 || (*ts)[0].d != time.Hour {
		t.Fatalf("timer %+v", *ts)
	}
	if len(rec.appr) != 1 {
		t.Fatalf("approvals %+v", rec.appr)
	}
	r := rec.appr[0]
	if r.Action != ActionGranted || r.Cred != CredCookie || r.Minutes != 60 || r.RoleARN != writeRole ||
		r.AccountID != "123456789012" || r.Profile != "aws" || !r.Until.Equal(v.Until) || r.Reason != "apply vpc" {
		t.Fatalf("row %+v", r)
	}
}

func TestElevateRefusals(t *testing.T) {
	notLive, host, unbound, noElev, shared, prod := liveElev(), liveElev(), liveElev(), liveElev(), liveElev(), liveElev()
	notLive.Live = false
	host.Boxed = false
	unbound.AWS = nil
	noElev.AWS = binding()
	shared.Exclusive = false
	prod.AWS = elevBnd()
	prod.AWS.Prod = true
	max30 := liveElev()
	max30.AWS = elevBnd()
	max30.AWS.Elevate.MaxMinutes = 30
	b, _, rec, now := setup(t, map[string]SessionView{"dead": notLive, "host": host, "plain": unbound,
		"noelev": noElev, "shared": shared, "prod": prod, "max30": max30, "ok": liveElev()})
	withTimers(b)
	cases := []struct {
		name, sid string
		req       ElevateRequest
		want      string
	}{
		{"bearer", "ok", ElevateRequest{Minutes: 60, Cred: CredBearer}, "signed-in browser"},
		{"unknown", "nope", cookie(60), "not running"},
		{"not live", "dead", cookie(60), "not running"},
		{"host tier", "host", cookie(60), "no AWS binding in a box"},
		{"unbound", "plain", cookie(60), "no AWS binding in a box"},
		{"no elevate", "noelev", cookie(60), "did not allow elevation"},
		{"shared box", "shared", cookie(60), "box is shared; restart it"},
		{"45 min", "ok", cookie(45), "30 or 60"},
		{"60 over max 30", "max30", cookie(60), "at most 30"},
		{"long reason", "ok", ElevateRequest{Minutes: 30, Cred: CredCookie, Reason: strings.Repeat("x", 201)}, "one line"},
		{"newline reason", "ok", ElevateRequest{Minutes: 30, Cred: CredCookie, Reason: "a\nb"}, "one line"},
		{"prod no label", "prod", cookie(30), "type the binding label"},
		{"prod wrong label", "prod", ElevateRequest{Minutes: 30, Cred: CredCookie, ConfirmLabel: "Sandbox"}, "type the binding label"},
	}
	for i, c := range cases {
		*now = now.Add(2 * time.Second) // step past the refusal throttle
		_, err := b.Elevate(c.sid, c.req)
		if !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if _, on := b.Elevation(c.sid); on {
			t.Errorf("%s: an overlay was set", c.name)
		}
		if got := rec.appr[len(rec.appr)-1]; got.Action != ActionRefused || got.Cred != c.req.Cred || !strings.Contains(got.Error, c.want) {
			t.Errorf("%s (#%d): refused row %+v", c.name, i, got)
		}
	}
	if _, err := b.Elevate("prod", ElevateRequest{Minutes: 30, Cred: CredCookie, ConfirmLabel: "sandbox"}); err != nil {
		t.Fatalf("the right label grants: %v", err)
	}
}

// A reason is counted in characters, not bytes: 200 Vietnamese characters are
// accepted, 201 are not, and the stored row keeps the whole valid reason.
func TestReasonIsCountedInCharactersAndStoredWhole(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1_800_000_000, 0)
	b := New(secret, withTestBox(func(string) (SessionView, bool) { return liveElev(), true }), &fakeMinter{now: func() time.Time { return now }}, auditRec{a})
	b.SetClaimCheck(func(string) error { return nil })
	b.SetPolicyReader((&fakeReader{docs: []string{guardrailDoc(t)}}).reader())
	b.now = func() time.Time { return now }
	withTimers(b)
	reason := strings.Repeat("ệ", 200) // 3 bytes each: 600 bytes
	if _, err := b.Elevate("aws-1", ElevateRequest{Minutes: 30, Cred: CredCookie, Reason: reason + "ệ"}); !errors.Is(err, ErrElevateRefused) {
		t.Fatalf("201 characters: %v", err)
	}
	now = now.Add(2 * time.Second)
	if _, err := b.Elevate("aws-1", ElevateRequest{Minutes: 30, Cred: CredCookie, Reason: reason}); err != nil {
		t.Fatalf("200 characters: %v", err)
	}
	var got string
	if err := a.db.QueryRow(`SELECT reason FROM approval_audit WHERE action = 'granted'`).Scan(&got); err != nil || got != reason {
		t.Fatalf("stored reason truncated: %d bytes, %v", len(got), err)
	}
}

// auditRec adapts the SQLite store to Recorder+ApprovalRecorder for the test above.
type auditRec struct{ *Audit }

func TestCredOnARowIsAlwaysAFixedLabel(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", ElevateRequest{Minutes: 30, Cred: "Bearer s3cr3t-token"})
	b.RefuseElevation("aws-1", "free text from a caller", "bad origin")
	b.Drop("aws-1", "x")
	for _, r := range rec.appr {
		if r.Cred != credNone && r.Cred != CredCookie && r.Cred != CredBearer {
			t.Fatalf("free text in cred: %+v", r)
		}
	}
	if len(rec.appr) != 1 || rec.appr[0].Cred != credNone {
		t.Fatalf("%+v", rec.appr)
	}
}

func TestClaimCheckRefusesTheGrant(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetClaimCheck(func(sid string) error { return errors.New("another box (instance PROD) uses /w") })
	if _, err := b.Elevate("aws-1", cookie(60)); !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), "instance PROD") {
		t.Fatalf("got %v", err)
	}
	if rec.appr[0].Action != ActionRefused {
		t.Fatalf("%+v", rec.appr)
	}
}

func TestRefusedRowsAreThrottledPerSessionAndCred(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	for i := 0; i < 50; i++ {
		b.RefuseElevation("aws-1", CredBearer, "needs a browser session")
	}
	b.RefuseElevation("aws-1", "none", "needs a browser session")
	if len(rec.appr) != 2 {
		t.Fatalf("want one row per (session, cred) per second, got %d", len(rec.appr))
	}
}

func TestRefusalThrottleMapIsPrunedAndForgotten(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"a": liveElev(), "b": liveElev(), "c": liveElev(), "d": liveElev(), "e": liveElev()})
	for _, sid := range []string{"a", "b", "c", "d"} {
		b.RefuseElevation(sid, CredBearer, "x")
	}
	*now = now.Add(2 * time.Second)
	b.RefuseElevation("e", CredBearer, "x") // the sweep runs on the next refusal
	b.mu.Lock()
	n := len(b.refused)
	b.mu.Unlock()
	if n != 1 {
		t.Fatalf("throttle map holds %d keys after the sweep, want 1", n)
	}
	b.Forget("e")
	b.mu.Lock()
	n = len(b.refused)
	b.mu.Unlock()
	if n != 0 {
		t.Fatalf("Forget left %d throttle keys", n)
	}
}

func TestExtendMovesUntilKeepsGrantedAtAndRearms(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	first, _ := b.Elevate("aws-1", cookie(30))
	*now = now.Add(15 * time.Minute)
	v, err := b.Elevate("aws-1", cookie(60))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Until.Equal(now.Add(time.Hour)) || !v.GrantedAt.Equal(first.GrantedAt) {
		t.Fatalf("extend %+v (first %+v)", v, first)
	}
	if !(*ts)[0].stopped || (*ts)[1].stopped || (*ts)[1].d != time.Hour {
		t.Fatalf("timers %+v %+v", (*ts)[0], (*ts)[1])
	}
	if rec.appr[1].Action != ActionExtended {
		t.Fatalf("%+v", rec.appr)
	}
	(*ts)[0].f() // the old timer firing late must not end the new window
	if _, on := b.Elevation("aws-1"); !on {
		t.Fatal("a stale timer ended an extended window")
	}
}

func TestTimerExpiresTheWindowAndAudits(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	b.Elevate("aws-1", cookie(30))
	*now = now.Add(30 * time.Minute)
	(*ts)[0].f()
	if v, on := b.Elevation("aws-1"); on || v.Active {
		t.Fatalf("still elevated: %+v", v)
	}
	if got := rec.appr[len(rec.appr)-1]; got.Action != ActionExpired || got.Cred != "" {
		t.Fatalf("%+v", got)
	}
}

func TestDropReturnsLastValidAndAuditsTheCred(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	b.Elevate("aws-1", cookie(60))
	exp := now.Add(15 * time.Minute)
	b.mu.Lock()
	b.noteElevatedExp("aws-1", exp) // what a mint does (Task 11), under mu
	b.mu.Unlock()
	v, ok := b.Drop("aws-1", CredBearer)
	if !ok || v.Active || !v.LastValid.Equal(exp) || !(*ts)[0].stopped {
		t.Fatalf("drop %+v %v", v, ok)
	}
	if got := rec.appr[len(rec.appr)-1]; got.Action != ActionDropped || got.Cred != CredBearer {
		t.Fatalf("%+v", got)
	}
	if v, _ := b.Elevation("aws-1"); v.Active || !v.LastValid.Equal(exp) {
		t.Fatalf("after drop the view keeps last_valid until it passes: %+v", v)
	}
	*now = exp.Add(time.Second)
	if v, on := b.Elevation("aws-1"); on || !v.LastValid.IsZero() {
		t.Fatalf("a passed last_valid is gone: %+v", v)
	}
	if _, ok := b.Drop("aws-1", CredCookie); ok {
		t.Fatal("dropping nothing reports ok=false")
	}
}

func TestNoteElevatedExpOnlyRaises(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(60))
	hi, lo := now.Add(15*time.Minute), now.Add(5*time.Minute)
	b.mu.Lock()
	b.noteElevatedExp("aws-1", hi)
	b.noteElevatedExp("aws-1", lo)
	b.noteElevatedExp("nobody", hi) // no overlay: no effect, no panic
	got := b.elev["aws-1"].lastExp
	b.mu.Unlock()
	if !got.Equal(hi) {
		t.Fatalf("lastExp %v, want %v", got, hi)
	}
}

func TestExtendCarriesLastExpAndANewGrantClearsDropped(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(60))
	exp := now.Add(15 * time.Minute)
	b.mu.Lock()
	b.noteElevatedExp("aws-1", exp)
	b.mu.Unlock()
	b.Elevate("aws-1", cookie(30)) // extend
	b.Drop("aws-1", CredCookie)
	if v, _ := b.Elevation("aws-1"); !v.LastValid.Equal(exp) {
		t.Fatalf("an extend lost lastExp: %+v", v)
	}
	b.Elevate("aws-1", cookie(30)) // a new grant clears the dropped note
	if v, _ := b.Elevation("aws-1"); !v.Active || !v.LastValid.IsZero() {
		t.Fatalf("%+v", v)
	}
}

func TestForgetStopsTimerAndClearsEverything(t *testing.T) {
	b, _, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	b.Elevate("aws-1", cookie(60))
	b.Forget("aws-1")
	if !(*ts)[0].stopped {
		t.Fatal("Forget leaked the timer")
	}
	if _, on := b.Elevation("aws-1"); on {
		t.Fatal("Forget left the overlay")
	}
}

func TestUnauditedGrantDoesNotStand(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	rec.apprErr = errors.New("disk full")
	if _, err := b.Elevate("aws-1", cookie(60)); !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), "could not be audited") {
		t.Fatalf("got %v", err)
	}
	if _, on := b.Elevation("aws-1"); on || !(*ts)[0].stopped {
		t.Fatal("an unaudited grant stayed in force")
	}
}

// Plan correction 17 also covers an extend: the overlay is removed.
func TestUnauditedExtendRemovesTheOverlay(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	if _, err := b.Elevate("aws-1", cookie(30)); err != nil {
		t.Fatal(err)
	}
	rec.apprErr = errors.New("disk full")
	if _, err := b.Elevate("aws-1", cookie(60)); !errors.Is(err, ErrElevateRefused) {
		t.Fatalf("got %v", err)
	}
	if _, on := b.Elevation("aws-1"); on || !(*ts)[0].stopped || len(*ts) != 1 {
		t.Fatal("a failed extend left the window in force or a timer running")
	}
}

func TestNoApprovalRecorderRefusesEveryGrant(t *testing.T) {
	b := New(secret, withTestBox(func(string) (SessionView, bool) { return liveElev(), true }), &fakeMinter{now: time.Now}, onlyRows{})
	b.SetClaimCheck(func(string) error { return nil })
	b.SetPolicyReader((&fakeReader{docs: []string{guardrailDoc(t)}}).reader())
	if _, err := b.Elevate("aws-1", cookie(60)); !errors.Is(err, ErrElevateRefused) {
		t.Fatalf("got %v", err)
	}
}

type onlyRows struct{}

func (onlyRows) Record(Row) error { return nil }

// blockRec holds RecordApproval until released, so a test can look at the
// broker while a grant's row is still being written.
type blockRec struct {
	*memRec
	entered chan struct{}
	release chan struct{}
}

func (r *blockRec) RecordApproval(a ApprovalRow) error {
	if a.Action == ActionGranted || a.Action == ActionExtended {
		r.entered <- struct{}{}
		<-r.release
	}
	return r.memRec.RecordApproval(a)
}

func blockedBroker(t *testing.T) (*Broker, *blockRec, *time.Time) {
	t.Helper()
	now := time.Unix(1_800_000_000, 0)
	rec := &blockRec{memRec: &memRec{}, entered: make(chan struct{}), release: make(chan struct{})}
	b := New(secret, withTestBox(func(string) (SessionView, bool) { return liveElev(), true }), &fakeMinter{now: func() time.Time { return now }}, rec)
	b.SetClaimCheck(func(string) error { return nil })
	b.SetPolicyReader((&fakeReader{docs: []string{guardrailDoc(t)}}).reader())
	b.now = func() time.Time { return now }
	withTimers(b)
	return b, rec, &now
}

func elevatedNow(b *Broker, sid string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.elevatedLocked(sid, now)
	return ok
}

// A grant is pending until its row is written: the mint predicate says no, the
// view reports no window, and a second grant is refused rather than racing it.
func TestPendingGrantIsNotElevatedUntilItsRowIsWritten(t *testing.T) {
	b, rec, now := blockedBroker(t)
	done := make(chan error, 1)
	go func() { _, err := b.Elevate("aws-1", cookie(60)); done <- err }()
	<-rec.entered
	b.mu.Lock()
	pending := b.elev["aws-1"] != nil && b.elev["aws-1"].pending
	b.mu.Unlock()
	if !pending || elevatedNow(b, "aws-1", *now) {
		t.Fatalf("pending=%v elevated=%v; want pending and not elevated", pending, elevatedNow(b, "aws-1", *now))
	}
	if v, on := b.Elevation("aws-1"); on || v.Active {
		t.Fatalf("a pending grant is reported as a window: %+v", v)
	}
	if _, err := b.Elevate("aws-1", cookie(30)); !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), "still being recorded") {
		t.Fatalf("a second grant while pending: %v", err)
	}
	rec.release <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !elevatedNow(b, "aws-1", *now) {
		t.Fatal("the written grant is not elevated")
	}
	if v, on := b.Elevation("aws-1"); !on || !v.Active {
		t.Fatalf("%+v", v)
	}
}

// An extend leaves the old window exactly as it was until the extended row is
// written; only then do the new until and generation apply.
func TestExtendTakesEffectOnlyAfterItsRowIsWritten(t *testing.T) {
	b, rec, now := blockedBroker(t)
	var wg sync.WaitGroup
	grant := func(min int) {
		wg.Add(1)
		go func() { defer wg.Done(); b.Elevate("aws-1", cookie(min)) }()
		<-rec.entered
	}
	grant(30)
	rec.release <- struct{}{}
	wg.Wait()
	first, _ := b.Elevation("aws-1")
	grant(60) // extend, blocked in the audit write
	if v, _ := b.Elevation("aws-1"); !v.Until.Equal(first.Until) || !elevatedNow(b, "aws-1", *now) {
		t.Fatalf("the old window changed before the extended row was written: %+v", v)
	}
	rec.release <- struct{}{}
	wg.Wait()
	if v, _ := b.Elevation("aws-1"); !v.Until.Equal(now.Add(time.Hour)) || !v.GrantedAt.Equal(first.GrantedAt) {
		t.Fatalf("after the row: %+v", v)
	}
}

// An extend's timer is armed for what is left after the approval write, not
// from the clock read before it.
func TestExtendTimerIsMeasuredAfterTheApprovalWrite(t *testing.T) {
	b, rec, now := blockedBroker(t)
	ts := withTimers(b)
	var wg sync.WaitGroup
	grant := func(min int) {
		wg.Add(1)
		go func() { defer wg.Done(); b.Elevate("aws-1", cookie(min)) }()
		<-rec.entered
	}
	grant(30)
	rec.release <- struct{}{}
	wg.Wait()
	grant(60) // extend: until = start+60m, then the row write takes 5 s
	*now = now.Add(5 * time.Second)
	rec.release <- struct{}{}
	wg.Wait()
	last := (*ts)[len(*ts)-1]
	if want := time.Hour - 5*time.Second; last.d != want {
		t.Fatalf("extend timer %v, want %v", last.d, want)
	}
	if v, _ := b.Elevation("aws-1"); !v.Until.Equal(now.Add(-5 * time.Second).Add(time.Hour)) {
		t.Fatalf("until moved: %+v", v)
	}
}

func TestElevatedPredicateNeedsSixteenMinutes(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(30))
	if !elevatedNow(b, "aws-1", now.Add(14*time.Minute)) || elevatedNow(b, "aws-1", now.Add(15*time.Minute)) {
		t.Fatal("elevated needs at least 16 minutes left: 30-14=16 yes, 30-15=15 no")
	}
	if elevatedNow(b, "nobody", *now) {
		t.Fatal("no window, elevated")
	}
}

// The check that no other box uses the folder is installed after the broker is
// built (SetClaimCheck). A broker without it grants nothing, whoever asks.
func TestNoClaimCheckNoWindow(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	b.SetClaimCheck(nil)
	_, err := b.Elevate("aws-1", cookie(30))
	if !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), "no check of the folder") {
		t.Fatalf("Elevate = %v, want a refusal that says why", err)
	}
	if v, ok := b.Elevation("aws-1"); ok {
		t.Fatalf("a window opened: %+v", v)
	}
	if len(rec.appr) != 1 || rec.appr[0].Action != ActionRefused {
		t.Errorf("approval rows %+v, want the refusal", rec.appr)
	}
	if len(fm.calls) != 0 {
		t.Errorf("mints: %d", len(fm.calls))
	}
}

// The window is measured from after the claim check, not before it.
func TestWindowStartsAfterTheClaimCheck(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	b.SetClaimCheck(func(string) error { *now = now.Add(10 * time.Second); return nil })
	start := *now
	v, err := b.Elevate("aws-1", cookie(30))
	if err != nil {
		t.Fatal(err)
	}
	want := start.Add(10*time.Second + 30*time.Minute)
	if !v.Until.Equal(want) || !v.GrantedAt.Equal(start.Add(10*time.Second)) || (*ts)[0].d != 30*time.Minute ||
		!rec.appr[0].Time.Equal(start.Add(10*time.Second)) {
		t.Fatalf("%+v timer %v row %v", v, (*ts)[0].d, rec.appr[0].Time)
	}
}

func TestReasonRejectsSeparatorsAndFormatCharactersAndIsShownAsStored(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	for name, r := range map[string]string{"line sep": "a\u2028b", "para sep": "a\u2029b", "bidi override": "a\u202eb", "zero-width joiner": "a\u200db"} {
		*now = now.Add(2 * time.Second)
		if _, err := b.Elevate("aws-1", ElevateRequest{Minutes: 30, Cred: CredCookie, Reason: r}); !errors.Is(err, ErrElevateRefused) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	v, err := b.Elevate("aws-1", ElevateRequest{Minutes: 30, Cred: CredCookie, Reason: "  apply   the vpc  "})
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.appr[len(rec.appr)-1].Reason; v.Reason != "apply the vpc" || got != v.Reason {
		t.Fatalf("view %q, row %q", v.Reason, got)
	}
}

func TestDropAuditsAFixedLabelForFreeTextCred(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(30))
	if _, ok := b.Drop("aws-1", "Bearer s3cr3t free text"); !ok {
		t.Fatal("drop")
	}
	if got := rec.appr[len(rec.appr)-1]; got.Action != ActionDropped || got.Cred != credNone {
		t.Fatalf("%+v", got)
	}
}

// lastExpOf reads the overlay's lastExp (zero when there is no overlay); the
// active ElevationView does not expose it.
func lastExpOf(b *Broker, sid string) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.elev[sid]; e != nil {
		return e.lastExp
	}
	return time.Time{}
}

func mintOnce(t *testing.T, b *Broker) {
	t.Helper()
	if w := call(b, tokA("aws-1")); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
}

func TestElevatedMintUsesTheWriteRoleAndPolicy(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(60))
	fm.forget() // the grant's guardrail check minted the read role
	mintOnce(t, b)
	in := fm.calls[0]
	_, slim := policies(t) // the shared guardrail reader passes the check: the window is the slim one
	if in.RoleARN != writeRole || in.Duration != 15*time.Minute || in.SessionName != "agentbox-aws-1" ||
		in.Policy != slim {
		t.Fatalf("mint input %+v", in)
	}
	r := rec.rows[len(rec.rows)-1]
	if !r.Elevated || r.RoleARN != writeRole || r.Outcome != OutcomeMinted || r.ScopeHash != elevBnd().Hash() {
		t.Fatalf("audit %+v", r)
	}
	if got := lastExpOf(b, "aws-1"); !got.Equal(fm.calls0Exp()) {
		t.Fatalf("lastExp %v, want %v", got, fm.calls0Exp())
	}
}

// An elevated credential whose audit row fails is not handed out, and does not
// count toward the window's lastExp (it never left the host).
func TestUnauditedElevatedMintIsNotHandedOut(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(60))
	rec.recErr = errors.New("disk full")
	if w := call(b, tokA("aws-1")); w.Code != 503 || strings.Contains(w.Body.String(), "ASIAFAKE") {
		t.Fatalf("status %d body %s", w.Code, w.Body)
	}
	if got := lastExpOf(b, "aws-1"); !got.IsZero() {
		t.Fatalf("lastExp %v for a credential never handed out", got)
	}
}

// A drop that lands while the minted row is being written discards the
// elevated credential: the box gets read-only, and the audit says why.
func TestDropDuringTheAuditWriteDiscardsTheElevatedCredential(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(60))
	fm.forget() // the grant's guardrail check minted the read role
	rec.reset()
	hr := &hookRec{memRec: rec}
	b.rec = hr
	var dropView ElevationView
	hr.hook = func(r Row) {
		if r.Outcome == OutcomeMinted && r.Elevated {
			hr.hook = nil
			dropView, _ = b.Drop("aws-1", CredCookie)
		}
	}
	if w := call(b, tokA("aws-1")); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if len(fm.calls) != 2 || fm.calls[1].RoleARN == writeRole {
		t.Fatalf("expected a read-only fallback mint, calls %+v", fm.calls)
	}
	var discarded bool
	for _, r := range rec.rows {
		discarded = discarded || (r.Elevated && r.Outcome == OutcomeSTSError && strings.Contains(r.Error, "elevation changed"))
	}
	if !discarded {
		t.Fatalf("no discard row: %+v", rec.rows)
	}
	if !dropView.LastValid.IsZero() {
		t.Fatalf("drop reports write creds valid until %v, but none was handed out", dropView.LastValid)
	}
	if v, _ := b.Elevation("aws-1"); !v.LastValid.IsZero() || v.Active {
		t.Fatalf("after the discard: %+v", v)
	}
}

// hookRec runs hook (outside the inner recorder's lock) before each Record.
type hookRec struct {
	*memRec
	hook func(Row)
}

func (h *hookRec) Record(r Row) error {
	if h.hook != nil {
		h.hook(r)
	}
	return h.memRec.Record(r)
}

func TestReadOnlyWithoutAnOverlay(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	mintOnce(t, b)
	if fm.calls[0].RoleARN != elevBnd().RoleARN || strings.Contains(fm.calls[0].Policy, "AssumeRole") || rec.rows[0].Elevated {
		t.Fatalf("an elevatable but unelevated session must mint read-only: %+v", fm.calls[0])
	}
}

// Elevated iff at least 16 minutes remain (spec §5.2), even inside the window.
func TestElevatedOnlyWithSixteenMinutesLeft(t *testing.T) {
	b, fm, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(30))
	fm.forget() // the grant's guardrail check minted the read role
	start := *now
	*now = start.Add(14 * time.Minute) // exactly 16 left
	mintOnce(t, b)
	if fm.calls[0].RoleARN != writeRole {
		t.Fatal("16 min left must still mint write")
	}
	*now = start.Add(14*time.Minute + time.Second) // 15m59s left: the read-only key misses the elevated cache entry
	mintOnce(t, b)
	if fm.calls[1].RoleARN == writeRole {
		t.Fatal("under 16 min left must mint read-only")
	}
}

// The core guarantee: across grant, extend, drop and expiry, no elevated
// credential handed out expires after the window that was current when it
// was minted. Fetches every minute for two hours, with transitions.
func TestNoElevatedExpirationAfterUntil(t *testing.T) {
	b, fm, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	start := *now
	type minted struct{ exp, until time.Time }
	var got []minted
	for m := 0; m <= 120; m++ {
		*now = start.Add(time.Duration(m) * time.Minute)
		switch m {
		case 0:
			b.Elevate("aws-1", cookie(60))
		case 41:
			b.Elevate("aws-1", cookie(30)) // extend with 19 left
		case 60:
			b.Drop("aws-1", CredCookie)
		case 70:
			b.Elevate("aws-1", cookie(30))
		case 100: // the 70-minute grant's timer fires
			for _, tm := range *ts {
				if !tm.stopped {
					tm.f()
				}
			}
		}
		v, on := b.Elevation("aws-1")
		before := len(fm.calls)
		mintOnce(t, b)
		if len(fm.calls) > before && fm.calls[before].RoleARN == writeRole {
			if !on || !v.Active {
				t.Fatalf("minute %d: elevated mint without an active window", m)
			}
			got = append(got, minted{fm.expOf(before), v.Until})
		}
	}
	if len(got) < 4 {
		t.Fatalf("too few elevated mints to mean anything: %d", len(got))
	}
	for i, g := range got {
		if g.exp.After(g.until) {
			t.Fatalf("elevated credential %d expires %s, after its window %s", i, g.exp, g.until)
		}
	}
}

func TestCacheKeyChangesOnGrantExtendDrop(t *testing.T) {
	b, fm, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	mintOnce(t, b)                 // 0: read-only
	mintOnce(t, b)                 //    cache hit
	b.Elevate("aws-1", cookie(60)) // 1: the grant's guardrail check (read role)
	mintOnce(t, b)                 // 2: elevated
	mintOnce(t, b)                 //    cache hit
	*now = now.Add(time.Minute)
	b.Elevate("aws-1", cookie(60)) // extend: new Until; 3: its guardrail check
	mintOnce(t, b)                 // 4: elevated again
	b.Drop("aws-1", CredCookie)
	mintOnce(t, b) // 5: read-only
	if len(fm.calls) != 6 || fm.calls[2].RoleARN != writeRole || fm.calls[4].RoleARN != writeRole || fm.calls[5].RoleARN == writeRole {
		t.Fatalf("mints %d: %+v", len(fm.calls), fm.calls)
	}
}

func TestBackstopDiscardsAnOverlongElevatedCredential(t *testing.T) {
	b, fm, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(30))
	fm.forget() // the grant's guardrail check minted the read role
	rec.reset()
	fm.exp = func(in MintInput) time.Time { return now.Add(31 * time.Minute) } // a lying or skewed STS
	w := call(b, tokA("aws-1"))
	if w.Code != 200 || len(fm.calls) != 2 || fm.calls[1].RoleARN == writeRole {
		t.Fatalf("want a read-only re-mint, got %d calls %+v", len(fm.calls), fm.calls)
	}
	var discarded bool
	for _, r := range rec.rows {
		discarded = discarded || (r.Outcome == OutcomeSTSError && r.Elevated && strings.Contains(r.Error, "outlive"))
	}
	if !discarded {
		t.Fatalf("the discarded credential must be audited: %+v", rec.rows)
	}
	if got := lastExpOf(b, "aws-1"); !got.IsZero() {
		t.Fatalf("a discarded credential must not count as handed out: %v", got)
	}
}

func TestWindowChangeDuringMintFallsBackToReadOnly(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(60))
	fm.forget() // the grant's guardrail check minted the read role
	rec.reset()
	fm.hook = func(in MintInput) {
		if in.RoleARN == writeRole {
			b.Drop("aws-1", CredCookie)
		}
	}
	w := call(b, tokA("aws-1"))
	if w.Code != 200 || len(fm.calls) != 2 || fm.calls[1].RoleARN == writeRole {
		t.Fatalf("calls %+v", fm.calls)
	}
	if v, _ := b.Elevation("aws-1"); !v.LastValid.IsZero() {
		t.Fatalf("a discarded credential must not count as handed out: %+v", v)
	}
	if len(rec.rows) != 2 {
		t.Fatalf("want a discard row and a read-only mint row, got %+v", rec.rows)
	}
	d, m := rec.rows[0], rec.rows[1]
	if d.Outcome != OutcomeSTSError || !d.Elevated || d.RoleARN != writeRole || !strings.Contains(d.Error, "changed during the mint") {
		t.Fatalf("discard row %+v", d)
	}
	if m.Outcome != OutcomeMinted || m.Elevated || m.RoleARN == writeRole {
		t.Fatalf("fallback row %+v", m)
	}
}

// A replaced overlay (an extend, here) is a different window even though one
// still exists: the credential minted under the old one is discarded.
func TestExtendDuringMintFallsBackToReadOnly(t *testing.T) {
	b, fm, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(60))
	fm.forget() // the grant's guardrail check minted the read role
	rec.reset()
	fm.hook = func(in MintInput) {
		if in.RoleARN == writeRole {
			*now = now.Add(time.Second)
			b.Elevate("aws-1", cookie(60))
		}
	}
	// calls: the write mint, the extend's guardrail check (read role), the read-only fallback.
	if w := call(b, tokA("aws-1")); w.Code != 200 || len(fm.calls) != 3 || fm.calls[2].RoleARN == writeRole {
		t.Fatalf("calls %+v", fm.calls)
	}
	if d := rec.rows[1]; d.Outcome != OutcomeSTSError || !d.Elevated || !strings.Contains(d.Error, "changed during the mint") {
		t.Fatalf("discard row %+v", d)
	}
	if got := lastExpOf(b, "aws-1"); !got.IsZero() {
		t.Fatalf("a discarded credential must not count as handed out: %v", got)
	}
}

// Drop leaves the cache alone; a later window that ends in the same second as
// the dropped one must not be served the dropped window's credential.
func TestNewWindowWithTheSameEndDoesNotReuseTheDroppedCredential(t *testing.T) {
	b, fm, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	start := *now
	b.Elevate("aws-1", cookie(60)) // ends start+60m
	*now = start.Add(30 * time.Minute)
	mintOnce(t, b) // valid until start+45m, so still fresh in the cache after the drop
	b.Drop("aws-1", CredCookie)
	b.Elevate("aws-1", cookie(30)) // also ends start+60m
	mintOnce(t, b)
	// calls: 0 the first grant's guardrail check, 1 its elevated mint, 2 the
	// second grant's check, 3 the new window's elevated mint.
	if len(fm.calls) != 4 || fm.calls[3].RoleARN != writeRole {
		t.Fatalf("want a fresh elevated mint for the new window, got %d calls", len(fm.calls))
	}
	if got := lastExpOf(b, "aws-1"); !got.Equal(fm.expOf(3)) {
		t.Fatalf("lastExp %v, want %v", got, fm.expOf(3))
	}
}

// A zero Expiration (sts.go maps a nil one to it) proves nothing about the bound.
func TestBackstopDiscardsAnElevatedCredentialWithoutAnExpiration(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.Elevate("aws-1", cookie(30))
	fm.forget() // the grant's guardrail check minted the read role
	rec.reset()
	fm.exp = func(in MintInput) time.Time {
		if in.RoleARN == writeRole {
			return time.Time{}
		}
		return fm.now().Add(in.Duration)
	}
	if w := call(b, tokA("aws-1")); w.Code != 200 || len(fm.calls) != 2 || fm.calls[1].RoleARN == writeRole {
		t.Fatalf("want a read-only re-mint, got %d calls", len(fm.calls))
	}
	if d := rec.rows[0]; d.Outcome != OutcomeSTSError || !d.Elevated || !strings.Contains(d.Error, "expiration") {
		t.Fatalf("discard row %+v", d)
	}
	if got := lastExpOf(b, "aws-1"); !got.IsZero() {
		t.Fatalf("lastExp %v", got)
	}
}

func TestRefuseElevationIgnoresUnknownSessions(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	b.RefuseElevation("made-up-1", CredBearer, "x")
	b.RefuseElevation("made-up-2", CredBearer, "x")
	b.mu.Lock()
	n := len(b.refused)
	b.mu.Unlock()
	if len(rec.appr) != 0 || n != 0 {
		t.Fatalf("unknown ids wrote %d rows and %d throttle keys", len(rec.appr), n)
	}
	b.RefuseElevation("aws-1", CredBearer, "x")
	if len(rec.appr) != 1 || rec.appr[0].SessionID != "aws-1" || rec.appr[0].Action != ActionRefused {
		t.Fatalf("a known id writes one row: %+v", rec.appr)
	}
}

const connWriteB = "arn:aws:iam::222222222222:role/agentbox-b-write"

// elevConns is a session with two write-capable connections: a (sandbox) and
// b (production, its own label).
func elevConns() SessionView {
	sv := liveConns()
	sv.AWSConns[0].Label = "sandbox-a"
	sv.AWSConns[1].Label, sv.AWSConns[1].Prod = "company-prod", true
	sv.AWSConns[1].Elevate = &config.AWSElevate{RoleARN: connWriteB}
	return sv
}

func connReq(name string, min int) ElevateRequest {
	return ElevateRequest{Minutes: min, Name: name, Cred: CredCookie}
}

func lastAppr(rec *memRec) ApprovalRow {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.appr[len(rec.appr)-1]
}

func TestElevateConnRequiresName(t *testing.T) {
	noElev := liveConns() // b has no elevate role
	b, _, rec, now := setup(t, map[string]SessionView{"c-1": elevConns(), "c-2": noElev, "aws-1": liveElev()})
	withTimers(b)
	cases := []struct {
		name, sid string
		req       ElevateRequest
		want      string
		entry     string
	}{
		{"no name", "c-1", connReq("", 30), "name the connection to elevate", ""},
		{"unbound name", "c-1", connReq("zzz", 30), "no AWS connection named \"zzz\"", "zzz"},
		{"invalid name", "c-1", connReq("Bad Name!", 30), "not a valid connection name", invalidEntry},
		{"no elevate on b", "c-2", connReq("b", 30), "did not allow elevation", "b"},
		{"legacy with a name", "aws-1", connReq("a", 30), "no named AWS connections", "a"},
	}
	for _, c := range cases {
		*now = now.Add(2 * time.Second) // step past the refusal throttle
		_, err := b.Elevate(c.sid, c.req)
		if !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if strings.Contains(err.Error(), "Bad Name") {
			t.Errorf("%s: a malformed name is echoed: %v", c.name, err)
		}
		if _, on := b.Elevation(c.sid); on {
			t.Errorf("%s: a window was set", c.name)
		}
		if got := lastAppr(rec); got.Action != ActionRefused || got.Entry != c.entry {
			t.Errorf("%s: refused row %+v", c.name, got)
		}
	}
	*now = now.Add(2 * time.Second)
	v, err := b.Elevate("c-1", connReq("a", 30))
	if err != nil || !v.Active || v.Name != "a" {
		t.Fatalf("naming a write-capable connection grants: %+v %v", v, err)
	}
	if got := lastAppr(rec); got.Action != ActionGranted || got.Entry != "a" || got.RoleARN != connWriteA || got.AccountID != "111111111111" {
		t.Fatalf("grant row %+v", got)
	}
}

func TestElevateConnProdLabelIsPerConn(t *testing.T) {
	sv := elevConns()
	sv.AWSConns[0].Elevate.MaxMinutes = 30
	b, _, rec, now := setup(t, map[string]SessionView{"c-1": sv})
	withTimers(b)
	refused := func(what string, req ElevateRequest, want string) {
		t.Helper()
		*now = now.Add(2 * time.Second)
		if _, err := b.Elevate("c-1", req); !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", what, err)
		}
		if got := lastAppr(rec); got.Action != ActionRefused || got.Entry != req.Name {
			t.Fatalf("%s: row %+v", what, got)
		}
	}
	refused("prod b without a label", connReq("b", 30), "type the binding label")
	other := connReq("b", 30)
	other.ConfirmLabel = "sandbox-a" // a's label does not open b
	refused("prod b with a's label", other, "type the binding label")
	refused("a over its own max", connReq("a", 60), "at most 30")
	ok := connReq("b", 60) // b's max is the default, not a's 30
	ok.ConfirmLabel = "company-prod"
	*now = now.Add(2 * time.Second)
	if v, err := b.Elevate("c-1", ok); err != nil || v.Name != "b" {
		t.Fatalf("b's own label grants: %+v %v", v, err)
	}
	if got := lastAppr(rec); got.RoleARN != connWriteB || got.AccountID != "222222222222" || got.Entry != "b" {
		t.Fatalf("grant row %+v", got)
	}
}

func TestElevateOtherConnWhileLiveRefused(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"c-1": elevConns()})
	withTimers(b)
	if _, err := b.Elevate("c-1", connReq("a", 30)); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	req := connReq("b", 30)
	req.ConfirmLabel = "company-prod"
	_, err := b.Elevate("c-1", req)
	if !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), "drop a first") {
		t.Fatalf("got %v", err)
	}
	if got := lastAppr(rec); got.Action != ActionRefused || got.Entry != "b" {
		t.Fatalf("row %+v", got)
	}
	if v, on := b.Elevation("c-1"); !on || v.Name != "a" {
		t.Fatalf("a's window must stand: %+v", v)
	}
}

func TestElevateSameConnExtends(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"c-1": elevConns()})
	withTimers(b)
	first, err := b.Elevate("c-1", connReq("a", 30))
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(10 * time.Minute)
	v, err := b.Elevate("c-1", connReq("a", 60))
	if err != nil || v.Name != "a" || !v.Until.Equal(now.Add(time.Hour)) || !v.GrantedAt.Equal(first.GrantedAt) {
		t.Fatalf("extend %+v %v", v, err)
	}
	if got := lastAppr(rec); got.Action != ActionExtended || got.Entry != "a" {
		t.Fatalf("row %+v", got)
	}
}

// Review Focus 2: after A is dropped, its write credentials stay valid until
// their LastValid; B is refused until then, A may be granted again at once, and
// dropping A again must not lose the time A's old credentials still run.
func TestGrantOtherConnBlockedByLeftover(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"c-1": elevConns()})
	withTimers(b)
	t0 := *now
	reqB := connReq("b", 30)
	reqB.ConfirmLabel = "company-prod"
	if _, err := b.Elevate("c-1", connReq("a", 30)); err != nil {
		t.Fatal(err)
	}
	lv := t0.Add(12 * time.Minute)
	b.mu.Lock()
	b.noteElevatedExp("c-1", lv)
	b.mu.Unlock()
	if v, ok := b.Drop("c-1", CredCookie); !ok || !v.LastValid.Equal(lv) || v.Name != "a" {
		t.Fatalf("drop %+v %v", v, ok)
	}
	if got := lastAppr(rec); got.Action != ActionDropped || got.Entry != "a" {
		t.Fatalf("drop row %+v", got)
	}

	*now = t0.Add(time.Minute)
	want := "a's write credentials stay valid until " + lv.Local().Format("15:04") + " — b can be granted then"
	_, err := b.Elevate("c-1", reqB)
	if !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), want) {
		t.Fatalf("B within A's leftover: %v (want %q)", err, want)
	}
	if got := lastAppr(rec); got.Action != ActionRefused || got.Entry != "b" {
		t.Fatalf("refused row %+v", got)
	}
	if v, _ := b.Elevation("c-1"); !v.LastValid.Equal(lv) || v.Name != "a" {
		t.Fatalf("a refused grant erased A's leftover: %+v", v)
	}

	if v, err := b.Elevate("c-1", connReq("a", 30)); err != nil || v.Name != "a" {
		t.Fatalf("re-granting A is allowed at once: %+v %v", v, err)
	}
	*now = t0.Add(2 * time.Minute)
	if v, ok := b.Drop("c-1", CredCookie); !ok || !v.LastValid.Equal(lv) {
		t.Fatalf("the second drop lost A's earlier leftover: %+v", v)
	}
	*now = t0.Add(3 * time.Minute)
	if _, err := b.Elevate("c-1", reqB); !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), want) {
		t.Fatalf("B after A's second drop, before LastValid: %v", err)
	}

	*now = t0.Add(13 * time.Minute)
	if v, err := b.Elevate("c-1", reqB); err != nil || v.Name != "b" {
		t.Fatalf("B once A's leftover passed: %+v %v", v, err)
	}
}

// A drop carries no name: it ends the session's one window, whatever
// connection it is for, and lowering power never fails over a name.
func TestDropIgnoresName(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"c-1": elevConns()})
	ts := withTimers(b)
	if _, err := b.Elevate("c-1", connReq("a", 30)); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Drop("c-1", CredBearer); !ok || !(*ts)[0].stopped {
		t.Fatal("drop of a connection's window")
	}
	if got := lastAppr(rec); got.Action != ActionDropped || got.Entry != "a" || got.Cred != CredBearer {
		t.Fatalf("drop row %+v", got)
	}
}

func TestApprovalRowsCarryEntry(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"c-1": elevConns(), "aws-1": liveElev()})
	ts := withTimers(b)
	b.Elevate("c-1", connReq("a", 30))
	*now = now.Add(time.Minute)
	b.Elevate("c-1", connReq("a", 60))
	b.Drop("c-1", CredCookie)
	b.Elevate("c-1", connReq("a", 30))
	*now = now.Add(30 * time.Minute)
	(*ts)[len(*ts)-1].f()
	var got []string
	for _, r := range rec.appr {
		got = append(got, string(r.Action)+"/"+r.Entry)
	}
	want := "granted/a extended/a dropped/a granted/a expired/a"
	if strings.Join(got, " ") != want {
		t.Fatalf("rows %v, want %s", got, want)
	}
	n := len(rec.appr)
	b.Elevate("aws-1", cookie(30)) // legacy rows carry no entry
	b.Drop("aws-1", CredCookie)
	for _, r := range rec.appr[n:] {
		if r.Entry != "" {
			t.Fatalf("legacy row with an entry: %+v", r)
		}
	}
}

// D8 (#360): a Host session may be granted write access exactly as a box may:
// same request, same approval row. A session that is neither is still refused.
func TestElevateAllowedForHostSession(t *testing.T) {
	hostView := func() SessionView {
		v := liveElev()
		// As Spawn builds it: a Host session has no box, so no Exclusive and no Box.
		v.Boxed, v.Host, v.Exclusive, v.Box = false, true, false, ""
		return v
	}
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev(), "host-1": hostView()})
	withTimers(b)
	want, err := b.Elevate("aws-1", ElevateRequest{Minutes: 30, Reason: "apply", Cred: CredCookie})
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.Elevate("host-1", ElevateRequest{Minutes: 30, Reason: "apply", Cred: CredCookie})
	if err != nil {
		t.Fatalf("Host session refused: %v", err)
	}
	if got.Active != want.Active || !got.Until.Equal(want.Until) {
		t.Fatalf("host view %+v, box view %+v", got, want)
	}
	if len(rec.appr) != 2 || rec.appr[1].Action != ActionGranted || rec.appr[1].SessionID != "host-1" {
		t.Fatalf("approval rows %+v", rec.appr)
	}

	neither := liveElev()
	neither.Boxed = false
	b2, _, rec2, _ := setup(t, map[string]SessionView{"s": neither})
	_, err = b2.Elevate("s", ElevateRequest{Minutes: 30, Reason: "apply", Cred: CredCookie})
	if err == nil || err.Error() != ErrElevateRefused.Error()+": this session has no AWS binding in a box" {
		t.Fatalf("neither boxed nor host: err = %v", err)
	}
	if len(rec2.appr) != 1 || rec2.appr[0].Action != ActionRefused {
		t.Fatalf("approval rows %+v", rec2.appr)
	}
}

// D8 (#360): what a Host session's write window mints is audited as elevated,
// with the tier "host".
func TestHostElevatedMintIsAuditedAsHost(t *testing.T) {
	v := liveElev()
	v.Boxed, v.Host, v.Exclusive, v.Box = false, true, false, ""
	b, _, rec, _ := setup(t, map[string]SessionView{"host-1": v})
	withTimers(b)
	if _, err := b.Elevate("host-1", cookie(30)); err != nil {
		t.Fatal(err)
	}
	if w := present(b, credPaths[0], tokA("host-1"), onHostSocket("host-1")); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	r := rec.rows[len(rec.rows)-1]
	if !r.Elevated || r.RoleARN != writeRole || r.Outcome != OutcomeMinted || r.Tier != TierHost || r.SessionID != "host-1" {
		t.Fatalf("audit %+v", r)
	}
}

// --- accounts that let apps run without a sign-in ----------------------------

// needFor is a SetTrustNeeded function that is true for account. It asks the
// broker something itself, which would hang if it were called under its lock.
func needFor(b *Broker, account string) func(string) (bool, string) {
	return func(a string) (bool, string) {
		b.GrantConflict("aws-1", "")
		return a == account, ""
	}
}

func TestGrantNeedsTrustKept(t *testing.T) {
	for name, c := range trustCases(t) {
		sv := liveElev()
		sv.AWS.Elevate.AllowIAM = c.allowIAM
		b, fm, rec, now := setup(t, map[string]SessionView{"aws-1": sv})
		withTimers(b)
		fr := &fakeReader{attached: c.role, boundaryDoc: c.boundary}
		b.SetPolicyReader(fr.reader())

		// Before the account uses the feature, every one of them gets a window.
		v, err := b.Elevate("aws-1", cookie(60))
		if err != nil {
			t.Errorf("%s: not needed: %v", name, err)
			continue
		}
		reads := len(fr.names) + len(fr.managed)

		// Now it does: extending asks the same as opening one.
		b.SetTrustNeeded(needFor(b, testAccount))
		*now = now.Add(5 * time.Minute)
		_, err = b.Elevate("aws-1", cookie(60))
		if got := len(fr.names) + len(fr.managed); got != 2*reads {
			t.Errorf("%s: the check made %d reads, want the %d a grant makes anyway", name, got-reads, reads)
		}
		if c.missing == "" {
			if err != nil {
				t.Errorf("%s: extend: %v", name, err)
			}
			continue
		}
		// With allow_iam only the agent-role module helps: the file of the
		// feature holds neither the guardrail nor the boundary.
		want := "This account lets apps run without a sign-in, and this write role can still change that. Apply the current AWS file first (Credentials, Manage)."
		if c.allowIAM {
			want = "This account lets apps run without a sign-in, and this connection's guardrail or boundary is an older one that can still change that. Run terraform apply in docs/aws/agent-role again, then open the window again."
		}
		if got := refusalOf(t, err); got != want {
			t.Errorf("%s: extend refused with %q", name, got)
		}
		if r := lastApproval(rec); r.Action != ActionRefused || r.Error != want {
			t.Errorf("%s: row %+v", name, r)
		}
		windowStillOpen(t, b, v)

		b.Drop("aws-1", CredCookie)
		*now = now.Add(time.Minute)
		fm.calls = nil
		if _, err = b.Elevate("aws-1", cookie(60)); refusalOf(t, err) != want {
			t.Errorf("%s: grant refused with %v", name, err)
		}
		noWriteMint(t, b, fm)
	}
}

// Two connections of one account, each with its own write role: the feature was
// set up for sandbox, and a window on the other one is held to the same rule.
func TestSecondConnectionSameAccount(t *testing.T) {
	conn := func(name, account string) config.AWSConnection {
		return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: "p",
			RoleARN: "arn:aws:iam::" + account + ":role/agentbox-" + name, Region: "us-east-1",
			Elevate: &config.AWSElevate{RoleARN: "arn:aws:iam::" + account + ":role/agentbox-" + name + "-write"}}}
	}
	sv := liveConns()
	sv.AWSConns = []config.AWSConnection{conn("sandbox", testAccount), conn("second", testAccount), conn("elsewhere", otherAccount)}
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": sv})
	withTimers(b)
	b.SetTrustNeeded(needFor(b, testAccount))
	b.SetPolicyReader((&fakeReader{byRole: map[string][]awsprobe.RolePolicy{
		"agentbox-sandbox-write":   pols(guardPolicy(t, older), appTrustPolicy(t)),
		"agentbox-second-write":    pols(guardPolicy(t, older)),
		"agentbox-elsewhere-write": pols(guardPolicy(t, older)),
	}}).reader())

	_, err := b.Elevate("aws-1", connReq("second", 60))
	if got := refusalOf(t, err); got != "This account lets apps run without a sign-in, and this write role can still change that. Apply the current AWS file first (Credentials, second, Manage)." {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Entry != "second" || r.AccountID != testAccount {
		t.Fatalf("row %+v", r)
	}
	for _, name := range []string{"sandbox", "elsewhere"} {
		if _, err := b.Elevate("aws-1", connReq(name, 60)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		b.Drop("aws-1", CredCookie)
		*now = now.Add(time.Minute)
	}
}

// A write role that comes after the feature was turned on, and a person who
// takes the policy off again.
func TestWriteRoleAddedLater(t *testing.T) {
	readOnly := liveElev()
	readOnly.AWS = binding()
	sessions := map[string]SessionView{"aws-1": readOnly}
	b, _, _, now := setup(t, sessions)
	withTimers(b)
	b.SetTrustNeeded(needFor(b, testAccount))
	fr := &fakeReader{attached: pols(guardPolicy(t, older))}
	b.SetPolicyReader(fr.reader())
	if _, err := b.Elevate("aws-1", cookie(60)); err == nil {
		t.Fatal("a window without a write role")
	}
	sessions["aws-1"] = liveElev()
	if _, err := b.Elevate("aws-1", cookie(60)); refusalOf(t, err) != trustRefusal("", false, "") {
		t.Fatalf("the new role is bare: %v", err)
	}
	fr.attached = pols(guardPolicy(t, older), appTrustPolicy(t))
	v, err := b.Elevate("aws-1", cookie(60))
	if err != nil {
		t.Fatal(err)
	}
	fr.attached = pols(guardPolicy(t, older))
	*now = now.Add(5 * time.Minute)
	if _, err := b.Elevate("aws-1", cookie(60)); refusalOf(t, err) != trustRefusal("", false, "") {
		t.Fatalf("the policy was taken off: %v", err)
	}
	windowStillOpen(t, b, v)
}

// The yes of an account nobody can know about comes with its reason, and the
// refusal is that reason, never a file that would not help.
func TestTrustNotKnown(t *testing.T) {
	const why = "The folder has mode 0755: set it to 0700."
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetTrustNeeded(func(string) (bool, string) { return true, why })
	b.SetPolicyReader((&fakeReader{attached: pols(guardPolicy(t, older))}).reader())
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); !strings.HasSuffix(got, why) || !strings.HasPrefix(got, "CuliBox cannot read whether") || strings.Contains(got, "Apply") {
		t.Errorf("%q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || !strings.Contains(r.Error, why) {
		t.Errorf("row %+v", r)
	}
	if got := trustRefusal("sandbox", true, why); !strings.HasSuffix(got, why) || strings.Contains(got, "terraform") {
		t.Errorf("%q", got)
	}
}

func TestOtherAccountsUnaffected(t *testing.T) {
	for name, set := range map[string]func(*Broker){
		"another account": func(b *Broker) { b.SetTrustNeeded(needFor(b, otherAccount)) },
		"nothing set":     func(b *Broker) {},
		"set to nil":      func(b *Broker) { b.SetTrustNeeded(nil) },
	} {
		b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
		withTimers(b)
		set(b)
		b.SetPolicyReader((&fakeReader{attached: pols(guardPolicy(t, older))}).reader())
		for _, want := range []Action{ActionGranted, ActionExtended} {
			if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if r := lastApproval(rec); r.Action != want || r.Guardrail != "attached" {
				t.Errorf("%s: row %+v", name, r)
			}
		}
	}
}

// Documents that cannot be read: an extend may go ahead on the window's own last
// check only while the account does not use the feature.
func TestTrustUnreadable(t *testing.T) {
	for _, needed := range []bool{false, true} {
		fr := &fakeReader{attached: pols(guardPolicy(t, current))}
		b, rec, now, v := grantedWindow(t, liveElev(), fr)
		if needed {
			b.SetTrustNeeded(needFor(b, testAccount))
		}
		fr.docsErr = errors.New("boom")
		_, err := b.Elevate("aws-1", cookie(60))
		if !needed {
			if err != nil || lastApproval(rec).Guardrail != "attached_last_verified" {
				t.Fatalf("not needed: %v, row %+v", err, lastApproval(rec))
			}
		} else {
			if got := refusalOf(t, err); !strings.HasPrefix(got, msgGuardrailUnverifiedLead) {
				t.Fatalf("extend refused with %q", got)
			}
			if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
				t.Fatalf("row %+v", r)
			}
			windowStillOpen(t, b, v)
		}
		b.Drop("aws-1", CredCookie)
		*now = now.Add(time.Minute)
		if _, err := b.Elevate("aws-1", cookie(60)); !strings.HasPrefix(refusalOf(t, err), msgGuardrailUnverifiedLead) {
			t.Fatalf("a first grant, needed %v: %v", needed, err)
		}
	}
}
