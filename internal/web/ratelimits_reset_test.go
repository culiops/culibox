package web

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/session"
)

// #417: after a usage reset the meter kept the pre-reset weekly percent, because
// the daemon remembered the highest reading per window. A reset either keeps
// resets_at and zeroes the counters (so the newest reading of a resets_at is the
// one kept), or starts a new window with a later resets_at (so a reading taken
// before a newer reading's window began is dropped).

func seenFive(rl RateLimits) map[int64]float64 {
	out := map[int64]float64{}
	if rl.Seen != nil {
		for _, r := range rl.Seen.FiveHour {
			out[r.ResetsAt] = r.UsedPercentage
		}
	}
	return out
}

func writeRLBody(t *testing.T, f, body string) {
	t.Helper()
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The founder's case (2026-12-09): weekly 95% with 1d 20h left, then a reset that
// started a new week. Twelve hours later the meter still showed 95%, "12h old".
func TestReadRateLimits_resetWithANewWeekDropsThePreResetReading(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	pre := now.Add(-12 * time.Hour)
	reset := pre.Add(5 * time.Minute)
	oldWeek := now.Add(44 * time.Hour).Unix()
	newWeek := reset.Add(7 * 24 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRL(t, f, pre.Unix(), 40, pre.Add(2*time.Hour).Unix(), 95, oldWeek)
	readRateLimitsAt(f, pre)
	writeRL(t, f, now.Unix(), 1, now.Add(4*time.Hour+44*time.Minute).Unix(), 1, newWeek)
	rl, ok := readRateLimitsAt(f, now)
	if !ok {
		t.Fatal("read failed")
	}
	if got := seenWeek(rl); len(got) != 1 || got[newWeek] != 1 {
		t.Fatalf("seen week readings = %v, want only the new window {%d:1}", got, newWeek)
	}
}

// The same for the five-hour window when the reset comes before it ends.
func TestReadRateLimits_resetWithANewFiveHourWindowDropsThePreResetReading(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	pre := now.Add(-time.Hour)
	oldFive := now.Add(3 * time.Hour).Unix()
	reset := pre.Add(5 * time.Minute)
	newFive := reset.Add(5 * time.Hour).Unix()
	week := now.Add(3 * 24 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRL(t, f, pre.Unix(), 80, oldFive, 30, week)
	readRateLimitsAt(f, pre)
	writeRL(t, f, now.Unix(), 2, newFive, 30, week)
	rl, _ := readRateLimitsAt(f, now)
	if got := seenFive(rl); len(got) != 1 || got[newFive] != 2 {
		t.Fatalf("seen five-hour readings = %v, want only the new window {%d:2}", got, newFive)
	}
}

// A model bucket nobody has used since the reset still holds the pre-reset
// reading of the old window; the file's newer top level began a new one.
func TestReadRateLimits_resetDropsAnUnusedBucketsPreResetReading(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	pre := now.Add(-12 * time.Hour)
	oldWeek := now.Add(44 * time.Hour).Unix()
	newWeek := pre.Add(5*time.Minute + 7*24*time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRLBody(t, f, fmt.Sprintf(`{"updated_at":%d,"seven_day":{"used_percentage":1,"resets_at":%d},`+
		`"by_model":{"opus":{"updated_at":%d,"seven_day":{"used_percentage":1,"resets_at":%d}},`+
		`"haiku":{"updated_at":%d,"seven_day":{"used_percentage":95,"resets_at":%d}}}}`,
		now.Unix(), newWeek, now.Unix(), newWeek, pre.Unix(), oldWeek))
	rl, _ := readRateLimitsAt(f, now)
	if got := seenWeek(rl); len(got) != 1 || got[newWeek] != 1 {
		t.Fatalf("seen week readings = %v, want only the new window {%d:1}", got, newWeek)
	}
}

// One write can carry the top level and a bucket with the same resets_at and the
// same updated_at but different numbers: the higher one is kept.
func TestReadRateLimits_seenTieOnTimeKeepsTheHigher(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	week := now.Add(3 * 24 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRLBody(t, f, fmt.Sprintf(`{"updated_at":%d,"seven_day":{"used_percentage":70,"resets_at":%d},`+
		`"by_model":{"opus":{"updated_at":%d,"seven_day":{"used_percentage":77,"resets_at":%d}}}}`,
		now.Unix(), week, now.Unix(), week))
	rl, _ := readRateLimitsAt(f, now)
	if got := seenWeek(rl)[week]; got != 77 {
		t.Fatalf("remembered %v, want the higher of two equally new readings (77)", got)
	}
}

// #78 (measured): two model buckets on one token report weekly windows that reset
// hours apart. Neither reading was taken before the other's window began, so both
// stay, whichever wrote the file last, and the client still shows the higher one.
func TestReadRateLimits_twoBucketsHoursApartBothStay(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	weekH := now.Add(3 * 24 * time.Hour).Unix()           // haiku-like, began 4d ago
	weekO := now.Add(3*24*time.Hour + 6*time.Hour).Unix() // opus-like, began 6h later
	fiveR := now.Add(2 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRL(t, f, now.Unix()-3600, 0, fiveR, 94, weekH)
	readRateLimitsAt(f, now)
	writeRL(t, f, now.Unix(), 9, fiveR, 76, weekO)
	readRateLimitsAt(f, now)
	writeRL(t, f, now.Unix()+5, 0, fiveR, 94, weekH)
	rl, _ := readRateLimitsAt(f, now)
	if got := seenWeek(rl); len(got) != 2 || got[weekH] != 94 || got[weekO] != 76 {
		t.Fatalf("seen week readings = %v, want both buckets {%d:94 %d:76}", got, weekH, weekO)
	}
	writeRL(t, f, now.Unix()+10, 9, fiveR, 77, weekO)
	rl, _ = readRateLimitsAt(f, now)
	if got := seenWeek(rl); len(got) != 2 || got[weekH] != 94 || got[weekO] != 77 {
		t.Fatalf("seen week readings = %v, want both buckets {%d:94 %d:77}", got, weekH, weekO)
	}
}

// The price of the rule (#417): a reading taken in the hours between two buckets'
// window starts cannot be told from a pre-reset one, so it is dropped once the
// later bucket reports, until its own model reports again.
func TestReadRateLimits_bucketReadingFromBeforeTheOtherBucketsWeekIsDroppedUntilItReportsAgain(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	weekH := now.Add(3 * 24 * time.Hour).Unix()           // began now-4d
	weekO := now.Add(3*24*time.Hour + 6*time.Hour).Unix() // began now-4d+6h
	fiveR := now.Add(2 * time.Hour).Unix()
	gap := now.Add(-4*24*time.Hour + 3*time.Hour).Unix() // after weekH began, before weekO did
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRL(t, f, gap, 0, fiveR, 30, weekH)
	readRateLimitsAt(f, now)
	writeRL(t, f, now.Unix(), 9, fiveR, 20, weekO)
	rl, _ := readRateLimitsAt(f, now)
	if got := seenWeek(rl); len(got) != 1 || got[weekO] != 20 {
		t.Fatalf("seen week readings = %v, want only {%d:20}", got, weekO)
	}
	writeRL(t, f, now.Unix()+5, 0, fiveR, 31, weekH)
	rl, _ = readRateLimitsAt(f, now)
	if got := seenWeek(rl); len(got) != 2 || got[weekH] != 31 || got[weekO] != 20 {
		t.Fatalf("seen week readings = %v, want both again {%d:31 %d:20}", got, weekH, weekO)
	}
}

// A non-default account pools its host file and its boxes. The host file can
// still hold the pre-reset numbers while a box already reports the new window;
// every poll feeds both into one memory, and the old reading must not come back.
func TestMergeBoxRateLimits_resetInABoxDropsTheHostFilesPreResetReading(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	pre := now.Add(-12 * time.Hour)
	oldWeek := now.Add(44 * time.Hour).Unix()
	newWeek := pre.Add(5*time.Minute + 7*24*time.Hour).Unix()
	five := now.Add(4 * time.Hour).Unix()
	acct := "acct417-" + t.Name()
	s := &Server{BoxFiles: boxFilesOf(session.BoxFile{Box: "box417-" + t.Name(), Account: acct, Data: rlBody(now.Unix(), 1, five, 1, newWeek)})}
	var got RateLimits
	for range 2 {
		out := map[string]RateLimits{acct: rlSnap(pre.Unix(), 40, five, 95, oldWeek)}
		s.mergeBoxRateLimits(out, now)
		got = out[acct]
	}
	if w := seenWeek(got); len(w) != 1 || w[newWeek] != 1 {
		t.Fatalf("pooled seen week readings = %v, want only the new window {%d:1}", w, newWeek)
	}
	if got.SevenDay == nil || got.SevenDay.UsedPercentage != 1 {
		t.Fatalf("top level = %+v, want the box's post-reset reading", got.SevenDay)
	}
}
