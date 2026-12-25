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
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/store"
	chat "github.com/culiops/culibox/internal/channel" // main has a variable channel
	"github.com/culiops/culibox/internal/mask"
)

const (
	// channelAppsFor is how long something an app has to tell is news.
	channelAppsFor = 24 * time.Hour
	// channelReport is the file a step keeps as the run's report.
	channelReport = "report.md"
	// channelReportRead is how much of a report is looked at for its first
	// words, and channelReportWords the most of them that is told, in characters.
	channelReportRead  = 64 << 10
	channelReportWords = 600
	// channelAppsPath: the web UI has no address for one app.
	channelAppsPath = "/"
)

// channelApps tells what the apps that are on have to say: a run that failed,
// an approval that ended, a report that is ready. Nothing of it waits for an
// answer. Entries reads only the apps store and holds CuliBox's own words; a
// word of an app's, or of an agent's in it, comes only through Read, masked.
type channelApps struct {
	eng *appsEngine
	now func() time.Time

	mu   sync.Mutex
	last []chat.Entry
	// report is, for each run that finished and is still news, whether it kept
	// a report. A finished run does not change.
	report map[string]bool
	said   logOnChange
}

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

// channelNewsID names exactly one piece of news. An approval that is renewed is
// another record.
func channelNewsID(n store.News) string {
	if n.RunID != "" {
		return n.RunID + ":" + n.State
	}
	return n.RequestID + ":ended:" + strconv.FormatInt(n.At.Unix(), 10)
}

// words says what happened; "" when there is nothing to tell: a run that
// finished without a report. c.mu is held.
func (c *channelApps) words(n store.News) string {
	switch {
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

// Read gives the words the app's page shows: why the run failed, that the
// approval ended, or how the report begins.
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
	case n.RunID == "":
		return chat.Content{Text: apps.EndedWords(n.At) + "."}, nil
	case n.State == store.StateFailed:
		run, err := c.eng.Store.GetRun(n.RunID)
		if errors.Is(err, store.ErrNotFound) {
			return chat.Content{}, chat.ErrGone
		}
		if err != nil {
			return chat.Content{}, fmt.Errorf("read the apps store: %w", err)
		}
		if run.Reason == "" {
			return chat.Content{Text: "CuliBox has no reason for it."}, nil
		}
		return chat.Content{Text: mask.Display(run.Reason)}, nil
	default:
		text := c.reportBegins(n)
		if text == "" {
			text = "Open CuliBox to read it."
		}
		return chat.Content{Text: text}, nil
	}
}

// reportBegins is the first paragraph of the run's report, masked; "" when it
// cannot be read. The report is read as the web page reads it: a plain file, no
// link followed (state.OpenPlain).
func (c *channelApps) reportBegins(n store.News) string {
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
		f, err := state.OpenPlain(root, filepath.Join("runs", n.RunID, st.Step, channelReport), state.MaxReportBytes)
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, channelReportRead))
		f.Close()
		if err != nil {
			return ""
		}
		// The mask runs before the cut, which could leave half of a secret.
		return firstParagraph(mask.Display(strings.ToValidUTF8(string(b), "")), channelReportWords)
	}
	return ""
}

// firstParagraph is the first lines of a markdown text that say something: no
// heading, table, picture, rule or code. A text of headings alone gives the
// first of them. It is cut at max characters.
func firstParagraph(md string, max int) string {
	var out []string
	heading, fence := "", ""
	for line := range strings.Lines(md) {
		line = strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(line, fence) {
				fence = ""
			}
			continue
		}
		skip := line == ""
		for _, p := range []string{"```", "~~~"} {
			if strings.HasPrefix(line, p) {
				fence, skip = p, true
			}
		}
		if strings.HasPrefix(line, "#") {
			skip = true
			if heading == "" {
				heading = strings.TrimSpace(strings.TrimLeft(line, "#"))
			}
		}
		if strings.HasPrefix(line, "|") || strings.HasPrefix(line, "![") || strings.HasPrefix(line, "<!--") || strings.Trim(line, "-=* ") == "" {
			skip = true
		}
		if !skip {
			out = append(out, line)
		} else if len(out) > 0 {
			break
		}
	}
	text := strings.Join(out, "\n")
	if text == "" {
		text = heading
	}
	if r := []rune(text); len(r) > max {
		text = strings.TrimSpace(string(r[:max])) + "…"
	}
	return text
}

// Answer: nothing an app tells waits for one.
func (c *channelApps) Answer(context.Context, string, string, chat.Answer) (string, error) {
	return "", &chat.Refusal{Reason: "There is nothing to answer here."}
}

func (c *channelApps) Arrived(string, string, string) bool { return false }
