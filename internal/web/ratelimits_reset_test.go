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
// The host's own statusLine names no model, and weekly resets_at are whole hours:
// here the new one is the reset's hour rounded down, so the last pre-reset
// reading, ten minutes before the reset, is after the computed week start. An
// hour of slack drops it (founder 2026-12-09, review round 2).
func TestReadRateLimits_resetWithANewWeekDropsThePreResetReading(t *testing.T) {
	now := time.Unix(1_800_000_000, 0) // a whole hour
	pre := now.Add(-12*time.Hour + 40*time.Minute)
	oldWeek := now.Add(44 * time.Hour).Unix()
	newWeek := now.Add(-12*time.Hour + 7*24*time.Hour).Unix() // reset at -11h10m, rounded down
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
	writeRLBody(t, f, fmt.Sprintf(`{"updated_at":%d,"model_family":"opus","seven_day":{"used_percentage":1,"resets_at":%d},`+
		`"by_model":{"opus":{"updated_at":%d,"seven_day":{"used_percentage":1,"resets_at":%d}},`+
		`"haiku":{"updated_at":%d,"seven_day":{"used_percentage":95,"resets_at":%d}}}}`,
		now.Unix(), newWeek, now.Unix(), newWeek, pre.Unix(), oldWeek))
	rl, _ := readRateLimitsAt(f, now)
	if got := seenWeek(rl); len(got) != 1 || got[newWeek] != 1 {
		t.Fatalf("seen week readings = %v, want only the new window {%d:1}", got, newWeek)
	}
}

// One write can carry the top level and its own bucket with the same resets_at
// and updated_at but different numbers: the higher one is kept.
func TestReadRateLimits_seenTieOnTimeKeepsTheHigher(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	week := now.Add(3 * 24 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRLBody(t, f, fmt.Sprintf(`{"updated_at":%d,"model_family":"opus","seven_day":{"used_percentage":70,"resets_at":%d},`+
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

// seenBy is the remembered readings of window i (0 five_hour, 1 seven_day) keyed
// "bucket@resets_at".
func seenBy(rl RateLimits, i int) map[string]float64 {
	out := map[string]float64{}
	if rl.Seen != nil {
		for _, r := range [][]SeenReading{rl.Seen.FiveHour, rl.Seen.SevenDay}[i] {
			out[fmt.Sprintf("%s@%d", r.Bucket, r.ResetsAt)] = r.UsedPercentage
		}
	}
	return out
}

// abWeek writes an agent-box-shaped snapshot: the top level is the writing
// session's family, by_model carries every family's latest weekly reading.
func abWeek(t *testing.T, f string, updated int64, fam string, buckets map[string][3]int64) {
	t.Helper()
	top := buckets[fam]
	body := fmt.Sprintf(`{"updated_at":%d,"model_family":%q,"seven_day":{"used_percentage":%d,"resets_at":%d},"by_model":{`, updated, fam, top[1], top[2])
	first := true
	for name, b := range buckets { // b = updated_at, percent, resets_at
		if !first {
			body += ","
		}
		first = false
		body += fmt.Sprintf(`%q:{"updated_at":%d,"seven_day":{"used_percentage":%d,"resets_at":%d}}`, name, b[0], b[1], b[2])
	}
	writeRLBody(t, f, body+"}}")
}

// Two model buckets can share one weekly resets_at. The page shows the newest of
// them (acctCurrentReadings, #486); the daemon keeps both, because the hour of
// slack that drops a pre-reset reading works within one bucket (predates), and
// only that bucket's own newer reading can trigger it.
func TestReadRateLimits_twoNamedBucketsSharingAResetBothStay(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := now.Add(3 * 24 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	t0 := now.Unix()
	abWeek(t, f, t0, "opus", map[string][3]int64{"opus": {t0, 76, r}})
	readRateLimitsAt(f, now)
	abWeek(t, f, t0+20, "haiku", map[string][3]int64{"opus": {t0, 76, r}, "haiku": {t0 + 20, 94, r}})
	readRateLimitsAt(f, now)
	abWeek(t, f, t0+50, "opus", map[string][3]int64{"opus": {t0 + 50, 77, r}, "haiku": {t0 + 20, 94, r}})
	rl, _ := readRateLimitsAt(f, now)
	want := map[string]float64{fmt.Sprintf("opus@%d", r): 77, fmt.Sprintf("haiku@%d", r): 94}
	if got := seenBy(rl, 1); len(got) != 2 || got[fmt.Sprintf("opus@%d", r)] != 77 || got[fmt.Sprintf("haiku@%d", r)] != 94 {
		t.Fatalf("seen week readings = %v, want %v", got, want)
	}
}

// #486, measured 2026-12-24: a usage reset kept resets_at, and Fable was not used
// after it. The page gets both models' readings, each with its own age, also from
// the first read after a restart, and shows the newest (quotabest.test.js, #486).
func TestReadRateLimits_resetSeenByOneModelKeepsEachModelsReadingWithItsAge(t *testing.T) {
	at := func(day, hour, minute int) int64 {
		return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC).Unix()
	}
	week, fableAt, opusAt := at(25, 13, 0), at(22, 5, 16), at(24, 2, 18)
	const fable = "claude-fable-5-2"
	f := filepath.Join(t.TempDir(), "rl.json")
	abWeek(t, f, opusAt, "opus", map[string][3]int64{fable: {fableAt, 78, week}, "opus": {opusAt, 28, week}})
	for i := range 2 {
		rl, ok := readRateLimitsAt(f, time.Unix(opusAt+60, 0))
		if !ok || rl.Seen == nil || len(rl.Seen.SevenDay) != 2 {
			t.Fatalf("read %d: ok=%v seen=%+v, want both models", i, ok, rl.Seen)
		}
		for _, r := range rl.Seen.SevenDay {
			want := SeenReading{UsedPercentage: 28, ResetsAt: week, UpdatedAt: opusAt, Bucket: "opus"}
			if r.Bucket == fable {
				want = SeenReading{UsedPercentage: 78, ResetsAt: week, UpdatedAt: fableAt, Bucket: fable}
			}
			if r != want {
				t.Fatalf("read %d: seen %+v, want %+v", i, r, want)
			}
		}
	}
}

// Review of #486: an idle box still holds haiku's reading from the reset's own
// clock hour. Haiku's newer reading, from another box, drops it through the hour
// of slack; it must do so even when opus has reported the new week since, in
// whichever order the sources are read (the box list has none).
func TestMergeBoxRateLimits_anIdleBoxsReadingFromTheResetsHourStaysDropped(t *testing.T) {
	weekStart := time.Unix(1_800_000_000, 0) // a whole hour; the reset came at 00:50 and was rounded down
	oldWeek, newWeek := weekStart.Add(2*24*time.Hour).Unix(), weekStart.Add(7*24*time.Hour).Unix()
	now := weekStart.Add(3 * time.Hour)
	snap := func(at time.Duration, fam string, pct, week int64) []byte {
		u := weekStart.Add(at).Unix()
		return fmt.Appendf(nil, `{"updated_at":%d,"model_family":%q,"seven_day":{"used_percentage":%d,"resets_at":%d},"by_model":{%q:{"updated_at":%d,"seven_day":{"used_percentage":%d,"resets_at":%d}}}}`,
			u, fam, pct, week, fam, u, pct, week)
	}
	for _, idleFirst := range []bool{true, false} {
		acct := fmt.Sprintf("acct486-%s-%v", t.Name(), idleFirst)
		idle := session.BoxFile{Box: "idle-" + acct, Account: acct, Data: snap(10*time.Minute, "haiku", 95, oldWeek)}
		busy := session.BoxFile{Box: "busy-" + acct, Account: acct, Data: snap(2*time.Hour, "haiku", 3, newWeek)}
		files := []session.BoxFile{busy, idle}
		if idleFirst {
			files = []session.BoxFile{idle, busy}
		}
		s := &Server{BoxFiles: boxFilesOf(files...)}
		for poll := range 3 {
			week := &RateLimitWindow{UsedPercentage: 3, ResetsAt: newWeek}
			out := map[string]RateLimits{acct: {UpdatedAt: now.Unix(), ModelFamily: "opus", SevenDay: week,
				ByModel: map[string]BucketLimits{"opus": {UpdatedAt: now.Unix(), SevenDay: week}}}}
			s.mergeBoxRateLimits(out, now)
			if got := seenBy(out[acct], 1); len(got) != 2 || got[fmt.Sprintf("haiku@%d", newWeek)] != 3 || got[fmt.Sprintf("opus@%d", newWeek)] != 3 {
				t.Fatalf("idle box first=%v, poll %d: seen week readings = %v, want only the new week's", idleFirst, poll, got)
			}
		}
	}
}

// Review M-1: Claude's resets_at are whole hours. When the new window's resets_at
// is rounded down, the pre-reset reading taken earlier in the reset's own hour is
// after the computed window start; within one named bucket an hour of slack drops
// it. Across buckets there is no slack (it would bring back #78's flip), so
// another bucket's reading from that hour stays until that bucket reports.
func TestReadRateLimits_resetWithAWholeHourResetDropsTheSameBucketsReadingFromThatHour(t *testing.T) {
	now := time.Unix(1_800_000_000, 0) // a whole hour
	pre := now.Unix() + 2400           // 00:40
	reset := now.Unix() + 3000         // 00:50
	oldR := now.Add(44 * time.Hour).Unix()
	newR := now.Add(7 * 24 * time.Hour).Unix() // the reset's hour, rounded down, + 7d
	f := filepath.Join(t.TempDir(), "rl.json")
	abWeek(t, f, pre, "opus", map[string][3]int64{"opus": {pre, 95, oldR}, "haiku": {pre - 60, 40, oldR}})
	readRateLimitsAt(f, time.Unix(pre, 0))
	at := reset + 600
	abWeek(t, f, at, "opus", map[string][3]int64{"opus": {at, 1, newR}, "haiku": {pre - 60, 40, oldR}})
	rl, _ := readRateLimitsAt(f, time.Unix(at, 0))
	got := seenBy(rl, 1)
	if _, have := got[fmt.Sprintf("opus@%d", oldR)]; have || got[fmt.Sprintf("opus@%d", newR)] != 1 {
		t.Fatalf("seen week readings = %v, want opus's pre-reset reading gone and the new one kept", got)
	}
	if got[fmt.Sprintf("haiku@%d", oldR)] != 40 {
		t.Fatalf("seen week readings = %v, want haiku's reading from the reset's hour kept (no slack across buckets)", got)
	}
}

// Known limit (review I-2b): a reset that keeps resets_at does not reach a bucket
// with another resets_at (another quota, #78): its pre-reset reading stays until
// that bucket reports or its own window ends.
func TestReadRateLimits_resetKeepingResetsAtShowsOnlyInBucketsThatReport(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rH, rO := now.Add(2*24*time.Hour).Unix(), now.Add(3*24*time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	t0 := now.Unix()
	abWeek(t, f, t0, "opus", map[string][3]int64{"opus": {t0, 76, rO}, "haiku": {t0 - 3600, 94, rH}})
	readRateLimitsAt(f, now)
	abWeek(t, f, t0+600, "opus", map[string][3]int64{"opus": {t0 + 600, 1, rO}, "haiku": {t0 - 3600, 94, rH}})
	rl, _ := readRateLimitsAt(f, time.Unix(t0+600, 0))
	if got := seenBy(rl, 1); got[fmt.Sprintf("opus@%d", rO)] != 1 || got[fmt.Sprintf("haiku@%d", rH)] != 94 {
		t.Fatalf("seen week readings = %v, want opus 1 (reset) and haiku 94 (not reported since)", got)
	}
	abWeek(t, f, t0+900, "haiku", map[string][3]int64{"opus": {t0 + 600, 1, rO}, "haiku": {t0 + 900, 0, rH}})
	rl, _ = readRateLimitsAt(f, time.Unix(t0+900, 0))
	if got := seenBy(rl, 1); got[fmt.Sprintf("haiku@%d", rH)] != 0 {
		t.Fatalf("seen week readings = %v, want haiku's own post-reset reading", got)
	}
}

// Review I-1: once the newest reading of a window wins, a host file stamped in
// the future would outrank every real reading until that time, and a top-level
// window resetting further away than its length would date its window's start
// after every real reading. Neither is taken from a host file.
func TestReadRateLimits_hostStampFromTheFutureDoesNotPinTheMeter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := now.Add(3 * 24 * time.Hour).Unix()
	fiveR := now.Add(2 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRL(t, f, now.Add(400*24*time.Hour).Unix(), 1, fiveR, 5, r)
	if _, ok := readRateLimitsAt(f, now); ok {
		t.Fatal("a snapshot stamped 400 days ahead was served")
	}
	later := now.Add(time.Minute)
	writeRL(t, f, later.Unix(), 1, fiveR, 90, r)
	rl, ok := readRateLimitsAt(f, later)
	if got := seenWeek(rl); !ok || len(got) != 1 || got[r] != 90 {
		t.Fatalf("seen week readings = %v ok=%v, want the real reading {%d:90}", got, ok, r)
	}
}

func TestReadRateLimits_hostTopLevelResettingBeyondItsLengthIsDropped(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fiveR := now.Add(2 * time.Hour).Unix()
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRL(t, f, now.Unix(), 3, fiveR, 0, now.Add(30*24*time.Hour).Unix())
	rl, ok := readRateLimitsAt(f, now)
	if !ok || rl.SevenDay != nil || rl.FiveHour == nil || rl.FiveHour.UsedPercentage != 3 {
		t.Fatalf("got %+v ok=%v, want the weekly window dropped and the five-hour one kept", rl, ok)
	}
}

// Review round 2, M-2: model_family was ignored before #417; a value that is not
// a string must not make the whole file unreadable now that it is read.
func TestReadRateLimits_oddModelFamilyDoesNotBreakTheFile(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	f := filepath.Join(t.TempDir(), "rl.json")
	writeRLBody(t, f, fmt.Sprintf(`{"updated_at":%d,"model_family":{"x":1},"seven_day":{"used_percentage":12,"resets_at":%d}}`,
		now.Unix(), now.Add(24*time.Hour).Unix()))
	rl, ok := readRateLimitsAt(f, now)
	if !ok || rl.SevenDay == nil || rl.SevenDay.UsedPercentage != 12 || rl.ModelFamily != "" {
		t.Fatalf("got %+v ok=%v, want the reading with no model family", rl, ok)
	}
}

// The cost of the weekly slack for unnamed readings (founder 2026-12-09): one host
// file fed by two models whose weeks begin at different times drops the other
// model's reading from the first hour of the newer reading's week, until that
// model writes again after the newer reading. The five-hour window has no such
// slack for unnamed readings.
func TestReadRateLimits_unnamedWeeklySlackDropsAReadingFromTheFirstHourOfANewerWeek(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	weekA := now.Add(5 * 24 * time.Hour).Unix() // began now-2d
	weekB := now.Add(6 * 24 * time.Hour).Unix() // began now-1d
	f := filepath.Join(t.TempDir(), "rl.json")
	firstHour := now.Add(-24*time.Hour + 30*time.Minute).Unix()
	writeRL(t, f, firstHour, 0, now.Add(time.Hour).Unix(), 30, weekA)
	readRateLimitsAt(f, now)
	writeRL(t, f, now.Unix(), 0, now.Add(time.Hour).Unix(), 20, weekB)
	rl, _ := readRateLimitsAt(f, now)
	if got := seenWeek(rl); len(got) != 1 || got[weekB] != 20 {
		t.Fatalf("seen week readings = %v, want only {%d:20}", got, weekB)
	}
	fiveA, fiveB := now.Add(2*time.Hour).Unix(), now.Add(4*time.Hour).Unix() // began now-3h, now-1h
	writeRL(t, f, now.Add(-time.Hour+30*time.Minute).Unix(), 30, fiveA, 20, weekB)
	readRateLimitsAt(f, now)
	writeRL(t, f, now.Unix()+1, 10, fiveB, 20, weekB)
	rl, _ = readRateLimitsAt(f, now)
	if got := seenFive(rl); got[fiveA] != 30 || got[fiveB] != 10 {
		t.Fatalf("seen five-hour readings = %v, want both: no slack on the five-hour window", got)
	}
}
