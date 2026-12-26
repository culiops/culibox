package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
)

const unreadableFindings = "the findings of this run cannot be read"

func findingJSON(id, extra string) string {
	return `{"id":"` + id + `","group":"g","title":"t",` + extra + `"options":[{"id":"ok","label":"OK"}]}`
}

var twoNeedYou = `{"findings":[` + findingJSON("a", `"needs_you":true,`) + `,` + findingJSON("b", `"needs_you":true,`) + `,` +
	findingJSON("c", ``) + `]}`

// reports makes the report step write this report.json.
func (r *runRig) reports(doc string) {
	r.play["report"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		r.out(f, "report.md", "# Report\n")
		r.out(f, "report.json", doc)
		return stepbox.Result{}, nil
	}
}

func newNeedsYouRig(t *testing.T) *runRig {
	t.Helper()
	r := newRunRig(t)
	r.app.Manifest.Notify = manifest.NotifyNeedsYou
	r.confirm()
	return r
}

func (r *runRig) newNeedsYou(runID string) int {
	r.t.Helper()
	n, err := r.st.NewNeedsYou(runID)
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

// toldAtEnd notes, when a run row is written ended, what was told by then.
type toldAtEnd struct {
	RunStore
	st      *store.Store
	noteErr error
	states  []string
	told    []int
}

func (s *toldAtEnd) UpdateRun(run store.Run) error {
	n, err := s.st.NewNeedsYou(run.ID)
	if err != nil {
		return err
	}
	s.states, s.told = append(s.states, run.State), append(s.told, n)
	return s.RunStore.UpdateRun(run)
}

func (s *toldAtEnd) NoteNeedsYou(instanceID, runID string, ids []string, now time.Time) error {
	if s.noteErr != nil {
		return s.noteErr
	}
	return s.RunStore.NoteNeedsYou(instanceID, runID, ids, now)
}

func TestRunNotesBeforeItEnds(t *testing.T) {
	t.Run("the rows are there before the run says succeeded", func(t *testing.T) {
		r := newNeedsYouRig(t)
		r.reports(twoNeedYou)
		seen := &toldAtEnd{RunStore: r.st, st: r.st}
		r.runner.cfg.Store = seen
		row := r.runNow()
		wantRun(t, row, store.StateSucceeded, ClassOK)
		if len(seen.states) != 1 || seen.states[0] != store.StateSucceeded || seen.told[0] != 2 {
			t.Fatalf("at the end of the run: states %v, told %v", seen.states, seen.told)
		}
		if n := r.newNeedsYou(r.runNow().ID); n != 0 {
			t.Fatalf("the same findings again: %d new", n)
		}
	})

	t.Run("a trial's findings count as seen", func(t *testing.T) {
		r := newNeedsYouRig(t)
		putInTrial(t, r.st, testInst, r.power())
		r.reports(twoNeedYou)
		trial, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: store.TriggerTrial})
		if err != nil {
			t.Fatal(err)
		}
		wantRun(t, trial, store.StateSucceeded, ClassOK)
		if n := r.newNeedsYou(trial.ID); n != 2 {
			t.Fatalf("the trial noted %d", n)
		}
		r.approve()
		row := r.runNow()
		wantRun(t, row, store.StateSucceeded, ClassOK)
		if n := r.newNeedsYou(row.ID); n != 0 {
			t.Fatalf("after the trial: %d new", n)
		}
	})

	t.Run("a list with no findings succeeds", func(t *testing.T) {
		r := newNeedsYouRig(t)
		r.reports(`{"findings":[]}`)
		wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
	})

	// after runs on the report step's folder once its files are kept, and
	// changes the kept report.json.
	after := func(r *runRig, change func(kept string)) {
		r.box.onRemove = func(f *stepbox.Folder) {
			if filepath.Base(f.Dir()) != "report" {
				return
			}
			kept := filepath.Join(r.inst, "runs", filepath.Base(filepath.Dir(f.Dir())), "report", "report.json")
			if _, err := os.Lstat(kept); err != nil {
				r.t.Errorf("no kept report to change: %v", err)
				return
			}
			change(kept)
		}
	}
	for name, spoil := range map[string]func(r *runRig){
		"refused": func(r *runRig) {
			r.reports(`{"findings":[` + findingJSON("a", `"needs_you":true,`) + `,` + findingJSON("Odd id", ``) + `]}`)
		},
		"not JSON":        func(r *runRig) { r.reports(`nothing`) },
		"no findings key": func(r *runRig) { r.reports(`{}`) },
		"a misspelled findings key": func(r *runRig) {
			r.reports(`{"finding":[` + findingJSON("a", `"needs_you":true,`) + `]}`)
		},
		"over the size the web reads": func(r *runRig) {
			r.reports(`{"findings":[],"pad":"` + strings.Repeat("x", findings.MaxBytes) + `"}`)
		},
		"skipped step, so no report": func(r *runRig) {
			r.app.Manifest.Steps[3].When = "collect.count > 100"
			r.reports(twoNeedYou)
		},
		"the kept file is gone": func(r *runRig) {
			r.reports(twoNeedYou)
			after(r, func(kept string) { os.Remove(kept) })
		},
		"the kept file is a link": func(r *runRig) {
			r.reports(twoNeedYou)
			other := filepath.Join(r.data, "other.json")
			if err := os.WriteFile(other, []byte(twoNeedYou), 0o600); err != nil {
				r.t.Fatal(err)
			}
			after(r, func(kept string) {
				os.Remove(kept)
				if err := os.Symlink(other, kept); err != nil {
					r.t.Error(err)
				}
			})
		},
		"the kept file has a second name": func(r *runRig) {
			r.reports(twoNeedYou)
			after(r, func(kept string) {
				if err := os.Link(kept, kept+".2"); err != nil {
					r.t.Error(err)
				}
			})
		},
	} {
		t.Run("needs_you, "+name, func(t *testing.T) {
			r := newRunRig(t)
			r.app.Manifest.Notify = manifest.NotifyNeedsYou
			spoil(r)
			r.confirm()
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassCrash)
			if row.Reason != unreadableFindings {
				t.Fatalf("reason %q", row.Reason)
			}
			if n := r.newNeedsYou(row.ID); n != 0 {
				t.Fatalf("noted %d from a list that was not read", n)
			}
		})
		t.Run("no notify, "+name, func(t *testing.T) {
			r := newRunRig(t)
			spoil(r)
			r.confirm()
			row := r.runNow()
			wantRun(t, row, store.StateSucceeded, ClassOK)
			if n := r.newNeedsYou(row.ID); n != 0 {
				t.Fatalf("an app without notify noted %d", n)
			}
		})
	}

	t.Run("no notify notes nothing", func(t *testing.T) {
		r := newRunRig(t)
		r.reports(twoNeedYou)
		row := r.runNow()
		wantRun(t, row, store.StateSucceeded, ClassOK)
		if n := r.newNeedsYou(row.ID); n != 0 {
			t.Fatalf("noted %d", n)
		}
	})

	// The manifest check refuses such an app, but a confirmed manifest is not
	// checked again.
	t.Run("an app that names no report.json has no list, so it is never green", func(t *testing.T) {
		r := newNeedsYouRig(t)
		r.reports(twoNeedYou)
		r.app.Manifest.Steps[3].Files = []string{"report.md"}
		r.confirm()
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassCrash)
		if row.Reason != unreadableFindings {
			t.Fatalf("reason %q", row.Reason)
		}
	})

	t.Run("a run that failed notes nothing", func(t *testing.T) {
		r := newNeedsYouRig(t)
		r.reports(twoNeedYou)
		r.play["check"] = r.verdicts(`{"check":"fail","message":""}`)
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassCheckFailed)
		if n := r.newNeedsYou(row.ID); n != 0 {
			t.Fatalf("noted %d", n)
		}
	})

	t.Run("what needs you cannot be written", func(t *testing.T) {
		r := newNeedsYouRig(t)
		r.reports(twoNeedYou)
		r.runner.cfg.Store = &toldAtEnd{RunStore: r.st, st: r.st, noteErr: errors.New("disk I/O error")}
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassCrash)
		if row.Reason != "what needs you in this run could not be recorded" {
			t.Fatalf("reason %q", row.Reason)
		}
		wantRun(t, r.stored(row.ID), store.StateFailed, ClassCrash)
	})
}
