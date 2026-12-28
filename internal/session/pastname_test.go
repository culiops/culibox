package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// A session can have many conversations: the name says which session it was, the
// title which conversation.
func TestPastRowHasNameAndTitle(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		p, id := r.ran(t, "auto")
		if w := r.row(t, id); w.Name != "" || w.Title != "Title of it" {
			t.Fatalf("nobody named it: %+v", w)
		}
		r.st.SetName(p, id, "the\nrelease")
		if w := r.row(t, id); w.Name != "the release" || w.Title != "Title of it" {
			t.Fatalf("row %+v", w)
		}
		for _, q := range []string{"release", "title of", "release title"} {
			if got, err := r.m.PastSessions(context.Background(), PastQuery{Text: q}); err != nil || len(got.Rows) != 1 {
				t.Fatalf("%q finds %+v, %v", q, got.Rows, err)
			}
		}
	})
}

// sessions.json says who named a session only since 0.78.0.
func TestOldNameWasGiven(t *testing.T) {
	long := strings.Repeat("x", maxNameLen)
	for name, c := range map[string]struct {
		name, base string
		want       bool
	}{
		"typed":                      {"ai-agent", "learning", true},
		"the folder's":               {"learning", "learning", false},
		"none":                       {"", "learning", false},
		"a second one of the folder": {"learning-2", "learning", false},
		"the twelfth":                {"learning-12", "learning", false},
		"one more of a second":       {"learning-2-3", "learning", false},
		"typed, with a date":         {"learning-2024-12-25", "learning", true},
		"typed, with a one":          {"learning-1", "learning", true},
		"typed, starts as a second":  {"learning-2b", "learning", true},
		"typed, with a part":         {"learning-prd", "learning", true},
		"typed, no number":           {"learning-", "learning", true},
		"a cut folder name":          {long, long + "yy", false},
		"a second of a cut one":      {long[:maxNameLen-2] + "-2", long + "yy", false},
	} {
		if got := nameWasGiven(sessionMeta{Name: c.name, Cwd: "/srv/" + c.base}, "claude-1"); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if !nameWasGiven(sessionMeta{Name: "learning", NameGiven: true, Cwd: "/srv/learning"}, "claude-1") {
		t.Error("the record says it was given")
	}
	if nameWasGiven(sessionMeta{Name: "claude-1"}, "claude-1") {
		t.Error("its own id")
	}
}

// A record made when the name was not known to be a person's gets it at the next start.
func TestOldNameReachesTheRecord(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			s := r.begin(t, "auto", givenID)
			md := sidecarEntry(t, r.sidecar, s.ID)
			md.Name, md.NameGiven, md.Created = "ai-agent", false, time.Now().Add(-time.Hour)
			if e := r.entry(t, s, s.givenID); e.Name != "" {
				t.Fatalf("recorded %+v", e)
			}
			_, back := r.restarted(t, s.ID, md)
			if e := r.entry(t, back, s.givenID); e.Name != "ai-agent" || e.Launch == nil {
				t.Fatalf("recorded %+v", e)
			}
			r.st.SetName(back.place(), s.givenID, "renamed there")
			_, back = r.restarted(t, s.ID, md)
			if e := r.entry(t, back, s.givenID); e.Name != "renamed there" {
				t.Fatalf("a name that is recorded is replaced: %+v", e)
			}
		})
	}
}
