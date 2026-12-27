package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// needsNews adds an app with notify: needs_you, approved at reqT0.
func needsNews(t *testing.T, s *Store, id, app string) Instance {
	t.Helper()
	clockAt(s, reqT0)
	in := inst(id, "proj", app)
	in.ConfirmedNeeds = `{"App":"` + app + `","Notify":"needs_you"}`
	insertApproved(t, s, in)
	return in
}

func allNews(t *testing.T, s *Store, now time.Time) []News {
	t.Helper()
	list, err := s.ListNews(now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestListNewsNeedsYou(t *testing.T) {
	s, _ := openTemp(t)
	in := needsNews(t, s, "i1", "cost")
	now := reqT0.Add(20 * time.Hour)
	newsRun(t, s, in, "r-ok", "schedule", StateSucceeded, now.Add(-10*time.Hour))
	if err := s.NoteNeedsYou(in.ID, "r-ok", []string{"a", "b"}, now); err != nil {
		t.Fatal(err)
	}
	newsRun(t, s, in, "r-fail", "schedule", StateFailed, now.Add(-9*time.Hour))
	newsRun(t, s, in, "r-fail2", "schedule", StateFailed, now.Add(-8*time.Hour))
	skip := Run{ID: "r-wait", InstanceID: in.ID, Trigger: "schedule", State: StateSkipped, Class: ClassSkippedReconf,
		AppVersion: "1.0.0", CreatedAt: now.Add(-7 * time.Hour)}
	if err := s.InsertRun(skip); err != nil {
		t.Fatal(err)
	}

	list := allNews(t, s, now)
	if len(list) != 4 {
		t.Fatalf("news %+v, want 4", list)
	}
	if n := list[0]; n.RunID != "r-ok" || n.NeedsYou != 2 || n.Again || n.Silent {
		t.Errorf("the success: %+v", n)
	}
	if n := list[1]; n.RunID != "r-fail" || n.Again {
		t.Errorf("the first failure: %+v", n)
	}
	if n := list[2]; n.RunID != "r-fail2" || !n.Again {
		t.Errorf("the second: %+v", n)
	}
	if n := list[3]; n.RunID != "r-wait" || n.State != StateSkipped || n.Again || !n.At.Equal(skip.CreatedAt) {
		t.Errorf("the wait: %+v", n)
	}

	// 24 hours after the success, and no failure in the 24 before: at the third.
	later := now.Add(-10*time.Hour + 72*time.Hour + time.Minute)
	list = allNews(t, s, later)
	if len(list) != 1 || !list[0].Silent || list[0].RunID != "" || list[0].RequestID != "" || list[0].App != "cost" ||
		!list[0].At.Equal(later.Add(-time.Minute)) {
		t.Errorf("silent: %+v", list)
	}
}

// The stored manifest is read once for each text of it, not on every question,
// and a change of notify alone is seen.
func TestListNewsReadsNotifyOnce(t *testing.T) {
	s, _ := openTemp(t)
	in := needsNews(t, s, "i1", "cost")
	now := reqT0.Add(25 * time.Hour)
	if list := allNews(t, s, now); len(list) != 1 || !list[0].Silent {
		t.Fatalf("news %+v, want silent", list)
	}
	// What that ask kept is changed by hand: an ask that read the text again would
	// not see it.
	kept := 0
	s.saidByConfirmed.Range(func(k, _ any) bool { kept++; s.saidByConfirmed.Store(k, confirmedApp{}); return true })
	if kept != 1 {
		t.Fatalf("%d texts kept, want one", kept)
	}
	if list := allNews(t, s, now); len(list) != 0 {
		t.Errorf("the same text was read again: %+v", list)
	}
	// Another text, with the same version and needs hash, is read.
	set := func(needs string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE instances SET confirmed_needs = ? WHERE id = ?`, needs, in.ID); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"App":"cost","Notify":"needs_you","Version":"1.0.1"}`)
	if list := allNews(t, s, now); len(list) != 1 || !list[0].Silent {
		t.Errorf("a new text was not read: %+v", list)
	}
	set(`{"App":"cost"}`)
	if list := allNews(t, s, now); len(list) != 0 {
		t.Errorf("notify is gone, and was not seen: %+v", list)
	}
}

func TestNewsNeedsYouUsesIndexes(t *testing.T) {
	s, _ := openTemp(t)
	for name, q := range map[string]struct {
		query string
		args  []any
	}{
		"before":    {newsBeforeQuery, []any{"r"}},
		"approvals": {newsApprovalsQuery, []any{"i"}},
		"newest":    {newsNewestQuery, []any{"i", 0}},
		"running":   {newsRunningQuery, []any{"i", 0}},
		"off":       {newsOffQuery, []any{"i"}},
		"success":   {newsSuccessQuery, []any{"i", 0}},
		"failing":   {newsFailingQuery, []any{"i", 0, 0, 1}},
	} {
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+q.query, q.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		// The steps of one run and the approval records of one app are few: their
		// order may be sorted.
		for _, line := range plan {
			if strings.HasPrefix(line, "SCAN ") && line != "SCAN CONSTANT ROW" ||
				name != "approvals" && name != "before" && strings.Contains(line, "TEMP B-TREE") {
				t.Errorf("%s does not go by an index:\n%s", name, strings.Join(plan, "\n"))
				break
			}
		}
		t.Logf("%s:\n%s", name, strings.Join(plan, "\n"))
	}
}

// silentOn says whether the app is reported as not looking.
func silentOn(t *testing.T, s *Store, now time.Time) bool {
	t.Helper()
	return slices.ContainsFunc(allNews(t, s, now), func(n News) bool { return n.Silent })
}

// Every way to turn an app off forgets what came before it, also with no live
// record to stop.
func TestListNewsAfterTurnedOff(t *testing.T) {
	off, on := false, true
	for name, turn := range map[string]func(s *Store, in Instance, to *bool) error{
		"SetEnabled": func(s *Store, in Instance, to *bool) error { return s.SetEnabled(in.ID, *to) },
		"UpdateInstance": func(s *Store, in Instance, to *bool) error {
			in.Enabled = *to
			return s.UpdateInstance(in)
		},
		"SetConfirmed": func(s *Store, in Instance, to *bool) error {
			return s.SetConfirmed(in.ID, Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds, NeedsHash: in.NeedsHash, Enabled: to})
		},
	} {
		s, _ := openTemp(t)
		in := needsNews(t, s, "i1", "cost")
		if err := s.ClearApproval(in.ID); err != nil { // no record is live
			t.Fatal(err)
		}
		now := reqT0.Add(48 * time.Hour)
		if !silentOn(t, s, now) {
			t.Fatalf("%s: not silent before, so this says nothing", name)
		}
		clockAt(s, now)
		if err := turn(s, in, &off); err != nil {
			t.Fatal(err)
		}
		if err := turn(s, in, &on); err != nil {
			t.Fatal(err)
		}
		if silentOn(t, s, now.Add(72*time.Hour)) {
			t.Errorf("%s: an approval from before the app was turned off still counts", name)
		}
		if err := s.DeleteInstance(in.ID, ""); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := s.db.QueryRow(`SELECT count(*) FROM meta WHERE key <> 'store_id'`).Scan(&left); err != nil || left != 0 {
			t.Errorf("%s: %d rows of the deleted app are left in meta (%v)", name, left, err)
		}
	}
}

// An older CuliBox turns an app off and leaves no time of it: the next start
// takes the time of that start.
func TestListNewsAfterTurnedOffElsewhere(t *testing.T) {
	s, path := openTemp(t)
	start := time.Now().Add(-72 * time.Hour)
	clockAt(s, start)
	in := inst("i1", "proj", "cost")
	in.ConfirmedNeeds = `{"App":"cost","Notify":"needs_you"}`
	insertApproved(t, s, in)
	if err := s.ClearApproval(in.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE instances SET enabled = 0 WHERE id = ?`, in.ID); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetEnabled(in.ID, true); err != nil {
		t.Fatal(err)
	}
	if silentOn(t, s, time.Now().Add(72*time.Hour)) {
		t.Error("the approval from before counts again")
	}
}

// A run that has been going for more than a day is not a look to wait for.
func TestListNewsSilentBesideAStuckRun(t *testing.T) {
	s, _ := openTemp(t)
	in := needsNews(t, s, "i1", "cost")
	now := reqT0.Add(48 * time.Hour)
	run := Run{ID: "r-now", InstanceID: in.ID, Trigger: "schedule", State: StateRunning, NeedsHash: in.NeedsHash,
		AppVersion: "1.0.0", CreatedAt: now.Add(-23 * time.Hour), StartedAt: now.Add(-23 * time.Hour)}
	if err := s.InsertRun(run); err != nil {
		t.Fatal(err)
	}
	if silentOn(t, s, now) {
		t.Error("silent beside a run of 23 hours")
	}
	if !silentOn(t, s, now.Add(2*time.Hour)) {
		t.Error("a run of 25 hours keeps the message away")
	}
}
