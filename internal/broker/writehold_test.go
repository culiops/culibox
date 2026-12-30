package broker

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// #325: WriteHold is what the box layer asks before letting another box into
// an exclusive session's folder. It holds from before the grant's claim check
// (so a spawn racing the grant is refused, or is seen by the check) through the
// window and any write credentials still valid after a drop.
func TestWriteHoldFollowsTheWindow(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("no window: %q", why)
	}
	var atClaim string
	b.SetClaimCheck(func(sid string) error { atClaim, _ = b.WriteHold(sid, time.Time{}); return nil })
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(atClaim, "opening a write window") {
		t.Fatalf("the hold must be visible when the claim check runs: %q", atClaim)
	}
	until := now.Add(time.Hour).Local().Format("15:04")
	if why, _ := b.WriteHold("aws-1", time.Time{}); !strings.Contains(why, "write window open until "+until) {
		t.Fatalf("open window: %q", why)
	}
	// A write credential handed out, then a drop: it stays valid for a while.
	b.mu.Lock()
	b.noteElevatedExp("aws-1", now.Add(10*time.Minute))
	b.mu.Unlock()
	b.Drop("aws-1", CredCookie)
	// The STS expiry is AWS's clock: the hold runs a minute past it.
	last := now.Add(11 * time.Minute).Local().Format("15:04")
	if why, _ := b.WriteHold("aws-1", time.Time{}); !strings.Contains(why, "stay valid until "+last) {
		t.Fatalf("after a drop: %q", why)
	}
	*now = now.Add(10 * time.Minute)
	b.Elevation("aws-1") // the panel's poll forgets an expired leftover; not inside the margin
	if why, _ := b.WriteHold("aws-1", time.Time{}); why == "" {
		t.Fatal("at the credentials' expiry the clock-skew minute still holds the folder")
	}
	*now = now.Add(time.Minute - time.Second)
	b.Elevation("aws-1")
	if why, _ := b.WriteHold("aws-1", time.Time{}); why == "" {
		t.Fatal("inside the clock-skew minute the folder is still held")
	}
	*now = now.Add(time.Second)
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("the dropped window's credentials have expired, margin included: %q", why)
	}
	b.Elevation("aws-1")
	b.mu.Lock()
	left := len(b.dropped)
	b.mu.Unlock()
	if left != 0 {
		t.Fatal("the leftover is forgotten once the margin has passed")
	}
	// A new window, then its timer.
	if _, err := b.Elevate("aws-1", cookie(30)); err != nil {
		t.Fatal(err)
	}
	(*ts)[len(*ts)-1].f()
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("after expiry: %q", why)
	}
	// The session ends: the broker forgets it.
	if _, err := b.Elevate("aws-1", cookie(30)); err != nil {
		t.Fatal(err)
	}
	b.Forget("aws-1")
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("after Forget: %q", why)
	}
}

// A grant the claim check refuses leaves no hold behind, so spawns work again.
func TestRefusedGrantReleasesTheHold(t *testing.T) {
	b, _, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetClaimCheck(func(string) error {
		return errors.New(`session "sh:proj" (sh-1) uses this folder from another box; end it first`)
	})
	if _, err := b.Elevate("aws-1", cookie(60)); !errors.Is(err, ErrElevateRefused) || !strings.Contains(err.Error(), `session "sh:proj"`) {
		t.Fatalf("got %v", err)
	}
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("a refused grant left a hold: %q", why)
	}
}

// A grant refused before the claim check never holds the folder either, and
// a failed audit write withdraws the window and its hold.
func TestHoldIsReleasedOnEveryRefusal(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetClaimCheck(func(sid string) error { return nil })
	if _, err := b.Elevate("aws-1", cookie(45)); !errors.Is(err, ErrElevateRefused) {
		t.Fatalf("got %v", err)
	}
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("a refused grant left a hold: %q", why)
	}
	rec.apprErr = errors.New("disk full")
	if _, err := b.Elevate("aws-1", cookie(30)); !errors.Is(err, ErrElevateRefused) {
		t.Fatalf("got %v", err)
	}
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("an unaudited grant left a hold: %q", why)
	}
}

// After a restart the broker knows of no window, but a credential issued just
// before it may still be valid: a box adopted less than a credential's life
// ago is held until then.
func TestWriteHoldCoversCredentialsFromBeforeARestart(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	adopted := *now
	b.started = adopted
	until := adopted.Add(minElevatedRemaining).Local().Format("15:04")
	if why, _ := b.WriteHold("aws-1", adopted); !strings.Contains(why, "restarted") || !strings.Contains(why, until) {
		t.Fatalf("just adopted: %q", why)
	}
	*now = adopted.Add(minElevatedRemaining)
	if why, _ := b.WriteHold("aws-1", adopted); why != "" {
		t.Fatalf("every credential from before the restart has expired: %q", why)
	}
}

// #333: removing a session (Kill, Restart: both Forget it) does not end the
// folder hold while write credentials it was given are still valid. A dropped
// window keeps its leftover, and a window still open at removal is ended like a
// drop: the credentials it issued outlive the session.
func TestForgetKeepsTheHoldOfIssuedWriteCredentials(t *testing.T) {
	for _, tc := range []struct {
		name          string
		drop, restart bool // dropped before the removal; removed by Restart (a replacement runs)
	}{
		{"kill after a drop", true, false},
		{"kill with the window open", false, false},
		{"restart after a drop", true, true},
		{"restart with the window open", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := map[string]SessionView{"aws-1": liveElev()}
			b, _, _, now := setup(t, sessions)
			ts := withTimers(b)
			if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
				t.Fatal(err)
			}
			b.mu.Lock()
			b.noteElevatedExp("aws-1", now.Add(10*time.Minute))
			b.mu.Unlock()
			if tc.drop {
				b.Drop("aws-1", CredCookie)
			}
			if tc.restart {
				// Restart spawns the replacement first, then removes the old one.
				sessions["aws-2"] = liveElev()
			}
			delete(sessions, "aws-1")
			b.Forget("aws-1")
			if !(*ts)[0].stopped {
				t.Fatal("Forget leaked the window's timer")
			}
			last := now.Add(11 * time.Minute).Local().Format("15:04")
			if why, _ := b.WriteHold("aws-1", time.Time{}); !strings.Contains(why, "stay valid until "+last) {
				t.Fatalf("after the session was removed: %q", why)
			}
			*now = now.Add(11*time.Minute - time.Second)
			if why, _ := b.WriteHold("aws-1", time.Time{}); why == "" {
				t.Fatal("inside the clock-skew minute the folder is still held")
			}
			*now = now.Add(time.Second)
			if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
				t.Fatalf("the credentials have expired, margin included: %q", why)
			}
		})
	}
}

// A window with no write credentials issued leaves nothing to hold when its
// session is removed.
func TestForgetOfAWindowThatIssuedNothingHoldsNothing(t *testing.T) {
	b, _, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	b.Forget("aws-1")
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("nothing was issued: %q", why)
	}
	b.mu.Lock()
	n := len(b.dropped)
	b.mu.Unlock()
	if n != 0 {
		t.Fatalf("Forget kept %d leftovers for a window that issued nothing", n)
	}
}

// The leftover a removed session keeps is pruned once it has expired, margin
// included, even though nobody asks about that session again.
func TestRetainedLeftoverIsPruned(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev(), "aws-2": liveElev()})
	withTimers(b)
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.noteElevatedExp("aws-1", now.Add(10*time.Minute))
	b.mu.Unlock()
	b.Forget("aws-1")
	b.mu.Lock()
	n := len(b.dropped)
	b.mu.Unlock()
	if n != 1 {
		t.Fatalf("want the leftover kept, got %d", n)
	}
	*now = now.Add(11 * time.Minute)
	b.Forget("aws-2") // any later removal sweeps what has expired
	b.mu.Lock()
	n = len(b.dropped)
	b.mu.Unlock()
	if n != 0 {
		t.Fatalf("an expired leftover of a removed session was kept: %d", n)
	}
}

// A window that ends (drop, removal, its own timer) when its last credential's
// STS expiry has just passed on the local clock still holds the folder for the
// clock-skew minute: AWS's clock may be behind ours (#333).
func TestWindowEndKeepsTheSkewMinute(t *testing.T) {
	for _, end := range []string{"drop", "forget", "expire"} {
		t.Run(end, func(t *testing.T) {
			b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
			ts := withTimers(b)
			if _, err := b.Elevate("aws-1", cookie(30)); err != nil {
				t.Fatal(err)
			}
			until := now.Add(30 * time.Minute)
			last := until.Add(-30 * time.Second) // expired on our clock when the window ends
			b.mu.Lock()
			b.noteElevatedExp("aws-1", last)
			b.mu.Unlock()
			*now = until
			switch end {
			case "drop":
				if v, _ := b.Drop("aws-1", CredCookie); !v.LastValid.IsZero() {
					t.Fatalf("a credential already past its expiry is not shown as still valid: %+v", v)
				}
			case "forget":
				b.Forget("aws-1")
			case "expire":
				(*ts)[len(*ts)-1].f()
			}
			if why, _ := b.WriteHold("aws-1", time.Time{}); why == "" {
				t.Fatal("inside the clock-skew minute the folder is still held")
			}
			*now = last.Add(dropHoldSkew)
			if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
				t.Fatalf("past the margin: %q", why)
			}
		})
	}
}

// A re-grant inside the skew minute of a dropped window (#333, host review):
// the dropped record is cleared, so its credentials' expiry moves onto the new
// window, and dropping that one at once still holds the folder until the old
// credentials' expiry plus the margin.
func TestRegrantInsideTheSkewMinuteKeepsTheOldExpiry(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	if _, err := b.Elevate("aws-1", cookie(30)); err != nil {
		t.Fatal(err)
	}
	last := now.Add(10 * time.Minute)
	b.mu.Lock()
	b.noteElevatedExp("aws-1", last)
	b.mu.Unlock()
	if _, ok := b.Drop("aws-1", CredCookie); !ok {
		t.Fatal("drop")
	}
	*now = last.Add(30 * time.Second) // expired on our clock, inside the margin
	if _, err := b.Elevate("aws-1", cookie(30)); err != nil {
		t.Fatalf("re-grant: %v", err)
	}
	if _, ok := b.Drop("aws-1", CredCookie); !ok { // nothing minted in the new window
		t.Fatal("drop of the new window")
	}
	if why, _ := b.WriteHold("aws-1", time.Time{}); why == "" {
		t.Fatal("the old credentials' skew minute was lost by the re-grant")
	}
	*now = last.Add(dropHoldSkew)
	if why, _ := b.WriteHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("past the margin: %q", why)
	}
}

// WriteOpenIn follows a window from before its first check until the last write
// credential it handed out has expired, also when its session is gone.
func TestWriteOpenIn(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	const other = "111122223333"
	if b.WriteOpenIn(testAccount) {
		t.Fatal("no window")
	}
	// In the order of turning the feature on: the answer becomes yes, then it
	// asks here. The grant that did not see the yes has to be seen.
	seen := false
	b.SetTrustNeeded(func(string) (bool, string) { seen = b.WriteOpenIn(testAccount); return false, "" })
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Error("a grant asks whether the trust is needed before it counts as open")
	}
	if !b.WriteOpenIn(testAccount) || b.WriteOpenIn(other) {
		t.Error("the window is open in its account and in no other")
	}
	b.mu.Lock()
	b.noteElevatedExp("aws-1", now.Add(10*time.Minute))
	b.mu.Unlock()
	b.Forget("aws-1")
	if !b.WriteOpenIn(testAccount) || b.WriteOpenIn(other) {
		t.Error("its credentials are still valid")
	}
	*now = now.Add(11 * time.Minute)
	if b.WriteOpenIn(testAccount) {
		t.Error("its credentials have expired")
	}
	if _, err := b.Elevate("aws-1", ElevateRequest{Minutes: 7}); err == nil || b.WriteOpenIn(testAccount) {
		t.Errorf("a refused grant stays open: %v", err)
	}
}

// The last minute of a dropped window, kept for clocks that differ, stays with
// its own account when the session opens a window in another one.
func TestWriteOpenInKeepsTheOldAccount(t *testing.T) {
	conn := func(name, account string) config.AWSConnection {
		return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: "p",
			RoleARN: "arn:aws:iam::" + account + ":role/agentbox-" + name, Region: "us-east-1",
			Elevate: &config.AWSElevate{RoleARN: "arn:aws:iam::" + account + ":role/agentbox-" + name + "-write"}}}
	}
	sv := liveConns()
	sv.AWSConns = []config.AWSConnection{conn("first", testAccount), conn("next", otherAccount)}
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": sv})
	withTimers(b)
	if _, err := b.Elevate("aws-1", connReq("first", 60)); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.noteElevatedExp("aws-1", now.Add(10*time.Minute))
	b.mu.Unlock()
	b.Drop("aws-1", CredCookie)
	*now = now.Add(10*time.Minute + dropHoldSkew/2)
	if _, err := b.Elevate("aws-1", connReq("next", 60)); err != nil {
		t.Fatal(err)
	}
	if !b.WriteOpenIn(testAccount) || !b.WriteOpenIn(otherAccount) {
		t.Errorf("first %v, next %v; both are open", b.WriteOpenIn(testAccount), b.WriteOpenIn(otherAccount))
	}
	if why, _ := b.WriteHold("aws-1", time.Time{}); why == "" {
		t.Error("the folder is not held")
	}
	*now = now.Add(dropHoldSkew)
	if b.WriteOpenIn(testAccount) {
		t.Error("the old account is still counted after the minute")
	}
}
