package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/store"
	chat "github.com/culiops/culibox/internal/channel" // main has a variable channel
	"github.com/culiops/culibox/internal/web"
)

const (
	// channelAppsFor is how long something an app has to tell is news.
	channelAppsFor = 24 * time.Hour
	// channelReport is the file a step keeps as the run's report.
	channelReport = "report.md"
	// channelFindingsMax is the largest report.json looked at, as on the card.
	channelFindingsMax = 4 << 20
	// channelAppsPath: the web UI has no address for one app.
	channelAppsPath = "/"
	// channelSilentSeen is how long CuliBox has to have seen that an app does
	// not look before it says so: a computer that just woke, and a run about to
	// start, get that long.
	channelSilentSeen = 30 * time.Minute
	// channelSilentGap is the longest time between two asks that still counts as
	// seeing it. A longer one is a computer that slept, or CuliBox off.
	channelSilentGap = 5 * time.Minute
)

// channelApps tells what the apps that are on have to say: a run that failed,
// an approval that ended, a report that is ready. An app with notify: needs_you
// has no ready report to tell: it says what needs the person, that it waits for
// a confirm, or that it has not looked for a day. Nothing of it waits for an
// answer. Entries reads only the apps store. No word of an app's, or of an
// agent's in it, is told, not in Read either: this text leaves the machine.
type channelApps struct {
	eng *appsEngine
	now func() time.Time

	mu   sync.Mutex
	last []chat.Entry
	// report is, for each run that finished and is still news, whether it kept
	// a report. A finished run does not change.
	report map[string]bool
	said   logOnChange
	// silent is, for each instance that does not look, since when that was so at
	// every ask. Wall clock times: Go's other clock stands still in a sleep.
	silent map[string]channelSilence
}

type channelSilence struct{ since, last time.Time }

// newChannelApps is the source of the engine's apps. An engine without a store
// (it could not be opened), or none, has nothing to tell.
func newChannelApps(eng *appsEngine) chat.Source {
	return &channelApps{eng: eng, now: time.Now, report: map[string]bool{}}
}

// channelAppsOf are the apps that are on in the project.
func channelAppsOf(eng *appsEngine, project string) []chat.App {
	if eng == nil || eng.Store == nil {
		return nil
	}
	names, err := eng.Store.AppsOn(project)
	if err != nil {
		eng.logf("channel: the apps of project %s could not be read: %v", project, err)
		return nil
	}
	var out []chat.App
	for _, n := range names {
		out = append(out, chat.App{Name: n, Title: n})
	}
	return out
}

func (c *channelApps) Name() string { return "apps" }

func (c *channelApps) news() ([]store.News, error) {
	if c.eng == nil || c.eng.Store == nil {
		return nil, nil
	}
	now := c.now()
	return c.eng.Store.ListNews(now.Add(-channelAppsFor), now)
}

// Entries is asked every few seconds: one query. When it fails, the entries are
// the last ones, so that a busy database does not look like news that is over.
func (c *channelApps) Entries() []chat.Entry {
	news, err := c.news()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if c.said.changed(err.Error()) {
			c.eng.logf("channel: what the apps have to tell could not be read: %v", err)
		}
		return slices.Clone(c.last)
	}
	c.said.changed("")
	c.watchSilent(news)
	c.last = nil
	for _, n := range news {
		if words := c.words(n); words != "" {
			c.last = append(c.last, chat.Entry{Ref: n.InstanceID, Prompt: channelNewsID(n), Kind: chat.KindNotice,
				Project: n.Project, Title: n.App + " · " + words, Switch: n.App, Since: n.At, Path: channelAppsPath})
		}
	}
	maps.DeleteFunc(c.report, func(run string, _ bool) bool {
		return !slices.ContainsFunc(news, func(n store.News) bool { return n.RunID == run })
	})
	return slices.Clone(c.last)
}

// watchSilent keeps since when each silent app has been silent, and forgets the
// others. c.mu is held.
func (c *channelApps) watchSilent(news []store.News) {
	now := c.now().Round(0)
	held := map[string]channelSilence{}
	for _, n := range news {
		if !n.Silent || !slotDue(n, now) {
			continue
		}
		h, ok := c.silent[n.InstanceID]
		if !ok || now.Sub(h.last).Abs() > channelSilentGap {
			h.since = now
		}
		h.last = now
		held[n.InstanceID] = h
	}
	c.silent = held
}

// slotDue reports whether the app's schedule had a slot since it last looked: a
// weekly app has nothing to look at in between. A schedule that cannot be read
// counts as due.
func slotDue(n store.News, now time.Time) bool {
	next, err := schedule.NextSlot(n.Schedule, n.TimeOfDay, n.LastLook, now.Location())
	return err != nil || !next.After(now)
}

// channelNewsID names exactly one piece of news. An approval that is renewed is
// another record, and each further 24 hours without a look is another time.
func channelNewsID(n store.News) string {
	if n.Silent {
		return n.InstanceID + ":silent:" + strconv.FormatInt(n.At.Unix(), 10)
	}
	if n.RunID != "" {
		return n.RunID + ":" + n.State
	}
	return n.RequestID + ":ended:" + strconv.FormatInt(n.At.Unix(), 10)
}

// words says what happened; "" when there is nothing to tell: a run that
// finished without a report, or, with notify: needs_you, with nothing new that
// needs the person; and a failure or a wait that was told already. c.mu is held.
func (c *channelApps) words(n store.News) string {
	switch {
	case n.Again:
		return ""
	case n.Silent:
		if h := c.silent[n.InstanceID]; h.last.Sub(h.since) < channelSilentSeen {
			return ""
		}
		return "has not looked for 24 hours"
	case n.State == store.StateSkipped:
		return "waiting for you to confirm it"
	case n.NeedsYou == 1:
		return "1 thing needs you"
	case n.NeedsYou > 1:
		return strconv.Itoa(n.NeedsYou) + " things need you"
	case n.RunID == "":
		return "approval ended"
	case n.State == store.StateFailed:
		return "run failed"
	}
	kept, known := c.report[n.RunID]
	if !known {
		var err error
		if kept, err = c.keptReport(n); err != nil {
			return "" // asked again the next time
		}
		c.report[n.RunID] = kept
	}
	if kept {
		return "report ready"
	}
	return ""
}

// keptReport says whether the finished run kept a report, from the store alone:
// the app as the person confirmed it names the step that writes the file, and a
// step that did not write what it names has failed.
func (c *channelApps) keptReport(n store.News) (bool, error) {
	in, err := c.eng.Store.GetInstance(n.InstanceID)
	if err != nil {
		return false, err
	}
	m, err := apps.ConfirmedManifest(in)
	if err != nil {
		return false, nil // it stays unreadable
	}
	if m.Notify == manifest.NotifyNeedsYou {
		return false, nil // it is heard only when something needs the person
	}
	steps, err := c.eng.Store.ListSteps(n.RunID)
	if err != nil {
		return false, err
	}
	for _, st := range m.Steps {
		if slices.Contains(st.Files, channelReport) && slices.ContainsFunc(steps, func(s store.Step) bool {
			return s.Step == st.ID && s.State == store.StateSucceeded
		}) {
			return true, nil
		}
	}
	return false, nil
}

// channelRunWords is how a run failed, by class, in the words of the app's card
// (APPS_CLASS_WORDS in appsmodel.js).
var channelRunWords = map[runner.Class]string{
	runner.ClassAuth:          "stopped, the AWS sign-in had ended",
	runner.ClassDeniedTool:    "stopped, the agent asked for a tool it may not use",
	runner.ClassBudgetHit:     "stopped, a spending cap was reached",
	runner.ClassQuota:         "stopped, the agent account's usage limit is used up",
	runner.ClassSchemaInvalid: "failed, the agent's answer had the wrong shape",
	runner.ClassMissingFile:   "failed, a step did not write a file it promised",
	runner.ClassCrash:         "failed, a step stopped with an error",
	runner.ClassTimeout:       "failed, a step ran past its time limit",
	runner.ClassNeedUnmet:     "did not run, something it needs is missing",
	runner.ClassCheckFailed:   "finished, but the check of the agent's answer failed",
}

// Read says how the run failed, that the approval ended, or how many findings of
// the report are open; for what needs the person, a wait for a confirm and a day
// without a look, only where to see it. All of it is in CuliBox's own words: a
// stored reason can end in a program's output that was cut before it was stored,
// and the mask does not know half a secret. The same can be true of any line of a
// report.
func (c *channelApps) Read(ref, prompt string) (chat.Content, error) {
	news, err := c.news()
	if err != nil {
		return chat.Content{}, fmt.Errorf("read the apps store: %w", err)
	}
	i := slices.IndexFunc(news, func(n store.News) bool { return n.InstanceID == ref && channelNewsID(n) == prompt })
	if i < 0 {
		return chat.Content{}, chat.ErrGone
	}
	switch n := news[i]; {
	case n.Silent || n.State == store.StateSkipped || n.NeedsYou > 0:
		return chat.Content{Text: "Open CuliBox to see what it is."}, nil
	case n.RunID == "":
		return chat.Content{Text: apps.EndedWords(n.At) + "."}, nil
	case n.State == store.StateFailed:
		return c.failed(n)
	default:
		return chat.Content{Text: c.findings(n) + "Open CuliBox to read the report."}, nil
	}
}

func (c *channelApps) failed(n store.News) (chat.Content, error) {
	run, err := c.eng.Store.GetRun(n.RunID)
	if errors.Is(err, store.ErrNotFound) {
		return chat.Content{}, chat.ErrGone
	}
	if err != nil {
		return chat.Content{}, fmt.Errorf("read the apps store: %w", err)
	}
	steps, err := c.eng.Store.ListSteps(n.RunID)
	if err != nil {
		return chat.Content{}, fmt.Errorf("read the apps store: %w", err)
	}
	words := channelRunWords[runner.Class(run.Class)]
	switch {
	case run.CutOff():
		words = "failed, CuliBox stopped during the run"
	case run.Class == string(runner.ClassAuth) && run.Reason != "" && !strings.Contains(run.Reason, "AWS"):
		words = "stopped, the agent account is not signed in" // the card tells the two apart the same way
	case words == "":
		words = "failed"
	}
	text := strings.ToUpper(words[:1]) + words[1:] + "."
	for _, st := range steps {
		if strings.HasPrefix(run.Reason, "step "+st.Step+": ") {
			text += " Step: " + st.Step + "."
			break
		}
	}
	return chat.Content{Text: text + "\nOpen CuliBox to read the whole reason."}, nil
}

// findings counts the open findings of the run's report, as the card does; ""
// when there is no list or it cannot be read. The file is read as the web page
// reads it: a plain file, no link followed (state.OpenPlain).
func (c *channelApps) findings(n store.News) string {
	dir, err := apps.InstanceDir(c.eng.deps.dataDir, n.InstanceID)
	if err != nil {
		return ""
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	steps, err := c.eng.Store.ListSteps(n.RunID)
	if err != nil {
		return ""
	}
	for _, st := range slices.Backward(steps) {
		f, err := state.OpenPlain(root, filepath.Join("runs", n.RunID, st.Step, "report.json"), channelFindingsMax)
		if err != nil {
			continue
		}
		open, err := web.OpenFindings(io.LimitReader(f, channelFindingsMax))
		f.Close()
		switch {
		case err != nil:
			return ""
		case open == 0:
			return "No open findings. "
		case open == 1:
			return "1 open finding. "
		}
		return strconv.Itoa(open) + " open findings. "
	}
	return ""
}

// Answer: nothing an app tells waits for one.
func (c *channelApps) Answer(context.Context, string, string, chat.Answer) (string, error) {
	return "", &chat.Refusal{Reason: "There is nothing to answer here."}
}

func (c *channelApps) Arrived(string, string, string) bool { return false }
