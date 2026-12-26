package store

import (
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

// The notify of an app is read once for each confirmed version, not on every
// question.
func TestListNewsReadsNotifyOnce(t *testing.T) {
	s, _ := openTemp(t)
	in := needsNews(t, s, "i1", "cost")
	now := reqT0.Add(25 * time.Hour)
	if list := allNews(t, s, now); len(list) != 1 || !list[0].Silent {
		t.Fatalf("news %+v, want silent", list)
	}
	set := func(version string) {
		if _, err := s.db.Exec(`UPDATE instances SET confirmed_needs = '{}', version = ? WHERE id = ?`, version, in.ID); err != nil {
			t.Fatal(err)
		}
	}
	set(in.Version)
	if list := allNews(t, s, now); len(list) != 1 {
		t.Errorf("the same version was read again: %+v", list)
	}
	set("1.1.0")
	if list := allNews(t, s, now); len(list) != 0 {
		t.Errorf("a new version was not read: %+v", list)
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
		"newest":    {newsNewestQuery, []any{"i"}},
		"running":   {newsRunningQuery, []any{"i"}},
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
