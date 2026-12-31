package session

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// What a click on a past conversation would do. The same judgement makes the list
// and, asked afresh, one conversation of it (pastFind).

// States of a row.
const (
	PastReady = "ready" // starts as it was
	PastForm  = "form"  // starts from New session, filled in: something changed or is not known
	PastOpen  = "open"  // an agent is on it
	PastOff   = "off"   // cannot go on
)

// Why a row is not ready.
const (
	pastElsewhere  = "Open in a terminal or another CuliBox"
	pastFolderGone = "The folder this ran in is gone"
	pastCopyGone   = "The private copy is gone"
	pastFolderHung = "The folder this ran in cannot be read now"
	pastMoved      = "The folder or project was renamed or moved, so its conversation cannot be continued"
	pastKeptAway   = "The project does not keep its conversations there now, so this one cannot be continued"
	pastNoFolder   = "CuliBox cannot tell which folder this ran in"
	pastNotTaken   = "New session does not take the folder this ran in"
	pastNotRead    = "CuliBox cannot read this conversation now"
	pastNoEntry    = "CuliBox has no record of how this was started, so check the settings first"
	pastReported   = "CuliBox did not start this one itself, so check the settings first"
	pastNoReach    = "CuliBox cannot tell what this project can reach now, so check the settings first"
	pastLocked     = "The credential store is locked"
)

// pastItem is a conversation as it was judged. entry is how it was started; of
// one that is not recorded (known false) it is what its place says, without
// options. facts is what that start could reach, for resumePlan.Expect, nil when
// not known.
type pastItem struct {
	PastRow
	entry pastsessions.Entry
	// start goes on with it as it was (pastLook.spec), places is where it can be:
	// of pastFind only.
	start   launcher.SpawnSpec
	places  []pastsessions.Place
	inUse   error  // why no agent can start on it, when State is PastOpen
	noCwd   string // why its folder is not known, when its transcript names one
	known   bool
	facts   *LaunchFacts
	text    pastText
	claimed time.Time // what a file says of its time, for rows without another
	words   string    // what a search looks in
}

// StoreWaiter is implemented by launchers that know whether a start waits for the
// locked credential store (launcher.WaitsForStore). Optional, like BinResolver:
// without it the start itself says so.
type StoreWaiter interface {
	WaitsForStore(spec launcher.SpawnSpec) bool
}

var _ StoreWaiter = (*launcher.AgentLauncher)(nil)

// suggest looks at the folders that Host transcripts name and nobody recorded.
func (l *pastLook) suggest(reads []pastRead) {
	type answer struct {
		pastFolder
		ok bool
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	asked := map[string]bool{}
	for _, r := range reads {
		cwd := l.named(r)
		if cwd == "" || asked[cwd] || l.folderOK == nil {
			continue
		}
		asked[cwd] = true
		wg.Go(func() {
			a, ok := pastWithin(&l.m.past, "new session "+cwd, func() answer { return answer{lookAtDir(cwd), l.folderOK(cwd)} })
			if !ok {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			l.dirs[cwd], l.takes[cwd] = a.pastFolder, a.ok && a.there
		})
	}
	wg.Wait()
}

// named is the folder the transcript of r, a Host one nobody recorded, says it ran
// in, "" when its place on disk says otherwise.
func (l *pastLook) named(r pastRead) string {
	folder, _, _ := strings.Cut(r.rel, "/")
	if r.known || r.entry.Runtime == config.RuntimeBox || r.found != pastThere || !ranIn(folder, r.text.Cwd) {
		return ""
	}
	return r.text.Cwd
}

// folderOf is the folder that nobody recorded for r, once suggest has looked, or why
// it is not known.
func (l *pastLook) folderOf(r pastRead) (cwd, why string) {
	cwd = l.named(r)
	if cwd == "" || l.folderOK == nil {
		return "", pastNoFolder
	}
	takes, looked := l.takes[cwd]
	d := l.dirs[cwd]
	switch {
	case takes:
		return cwd, ""
	case d.gone:
		return "", pastFolderGone
	case !looked || !d.there:
		return "", pastFolderHung
	}
	return "", pastNotTaken
}

// judge makes r a row. false: it is none that is listed.
func (l *pastLook) judge(r pastRead) (pastItem, bool) {
	e := r.entry
	boxed := e.Runtime == config.RuntimeBox
	// One that cannot be read is listed when it was there once: it may be again.
	if r.found != pastThere && !(r.found == pastUnread && e.Seen) {
		return pastItem{}, false
	}
	noCwd := ""
	if !r.known && !boxed {
		if l.stateDir != "" && within(r.text.Cwd, l.stateDir) {
			return pastItem{}, false // a login's, or another of CuliBox's own
		}
		e.Cwd, noCwd = l.folderOf(r)
	}
	it := pastItem{entry: e, known: r.known, noCwd: noCwd, text: r.text, PastRow: PastRow{
		Place: string(e.Place), ID: e.AgentSessionID, Project: e.Project, Tier: "box", Cwd: e.Cwd,
		Title: cmp.Or(r.text.Title, r.text.First, pastOneLine(e.Name)), Name: pastOneLine(e.Name),
		Account: l.accountName(e.Account), Branch: r.text.Branch,
	}}
	now := time.Now()
	early := func(t time.Time) time.Time {
		if t.After(now) {
			return now
		}
		return t
	}
	switch {
	case r.known:
		it.LastActivity = e.LastActivity
		if it.LastActivity.IsZero() {
			it.LastActivity = e.Started
		}
	case boxed:
		it.claimed = early(r.at) // never shown: a box sets the time of its files
	case r.text.Last.IsZero():
		it.LastActivity = early(r.at)
	default:
		it.LastActivity = early(r.text.Last)
	}
	switch {
	case !boxed:
		it.Tier = "host"
	case e.CloneOf != "":
		it.Tier = "copy"
	}
	short := e.Cwd
	if rest, ok := strings.CutPrefix(e.Cwd, l.home); ok && l.home != "" {
		short = "~" + rest
	}
	it.words = strings.ToLower(strings.Join([]string{it.Name, it.Title, r.text.First, r.text.Head, e.Project, e.Cwd, short, r.text.Branch}, "\n"))
	l.decide(&it, r.found)
	return it, true
}

// decide sets what a click on it does: the first that holds.
func (l *pastLook) decide(it *pastItem, found pastFound) {
	e := it.entry
	if err := l.inUse(e); err != nil {
		it.State, it.inUse = PastOpen, err
		var oe *OpenError
		if !errors.As(err, &oe) {
			it.Reason = err.Error() // a start has it, no session yet
		} else if it.SessionID = oe.SessionID; it.SessionID == "" {
			it.Reason = pastElsewhere
		}
		return
	}
	if it.Reason, it.CanNew = l.off(e, found); it.Reason != "" {
		if e.Cwd == "" {
			it.Reason = cmp.Or(it.noCwd, it.Reason)
		}
		it.State = PastOff
		return
	}
	if it.known && !e.Reported {
		var f LaunchFacts
		if json.Unmarshal(e.Launch, &f) == nil && f.V == launchFactsV {
			it.facts = &f
		}
	}
	if it.Reason = l.ask(it); it.Reason != "" {
		it.State = PastForm
		return
	}
	it.State, it.SessionID = PastReady, l.rowOf(e, *it.facts)
}

// inUse is why no agent can start on the conversation of e, nil when one can.
func (l *pastLook) inUse(e pastsessions.Entry) error {
	places := l.placesOfEntry(e)
	l.m.mu.Lock()
	err := l.m.inUseLocked(places, e.AgentSessionID, nil)
	l.m.mu.Unlock()
	if err != nil || e.Runtime == config.RuntimeBox {
		return err
	}
	dirs := l.configDirs(l.accountName(e.Account))
	for _, r := range l.whereIs(e).roots {
		if !slices.Contains(dirs, r.base) {
			dirs = append(dirs, r.base)
		}
	}
	for _, dir := range dirs {
		ids, asked := l.open[dir]
		if !asked {
			ids = map[string]bool{}
			l.m.mu.Lock()
			procStart := l.m.procStart
			l.m.mu.Unlock()
			byPid, _ := registrySessions(dir, procStart)
			for _, id := range byPid {
				ids[strings.ToLower(id)] = true
			}
			l.open[dir] = ids
		}
		if ids[strings.ToLower(e.AgentSessionID)] {
			return &OpenError{}
		}
	}
	return nil
}

// off is why the conversation of e cannot go on, "" when it can. canNew: a new
// session can start in its folder; in a private copy only its own project's can.
func (l *pastLook) off(e pastsessions.Entry, found pastFound) (reason string, canNew bool) {
	if e.Project == "" && e.Cwd == "" {
		return pastNoFolder, false
	}
	d, copied := l.dirs[e.Cwd], e.CloneOf != ""
	if _, there := l.projects[e.Project]; e.Project != "" && !there {
		return "The project " + e.Project + " is gone", d.there && !copied
	}
	switch {
	case d.gone && copied:
		return pastCopyGone, false
	case d.gone:
		return pastFolderGone, false
	case !d.there:
		return pastFolderHung, false
	}
	if acct := l.accountName(e.Account); !l.accounts[acct] {
		return "The account " + acct + " is gone", true
	}
	if e.Runtime == config.RuntimeBox && l.boxes != nil && !slices.Contains(l.keysOf(e, d.real), e.Place) {
		return pastKeptAway, !copied
	}
	if copied {
		if c, err := l.copyOf(e.Project); err == nil && (c == nil || c.Of != e.CloneOf || c.Dir != e.Cwd) {
			return pastMoved, false
		}
	}
	if found == pastUnread {
		return pastNotRead, true
	}
	return "", false
}

// ask is why a person looks before the conversation goes on, "" when it can start
// as it was.
func (l *pastLook) ask(it *pastItem) string {
	e := it.entry
	switch {
	case e.Reported:
		return pastReported
	case !it.known:
		return pastNoEntry
	case it.facts == nil:
		return noLaunchFacts
	}
	reach := l.reach(e)
	if !reach.known {
		return pastNoReach
	}
	if diff := it.facts.changes(reach.now); len(diff) > 0 {
		switch more := len(diff) - 1; more {
		case 0:
			return diff[0]
		case 1:
			return diff[0] + ", and 1 more change"
		default:
			return fmt.Sprintf("%s, and %d more changes", diff[0], more)
		}
	}
	if r, ok := l.m.launcher.(HostBlockResolver); ok && e.Runtime != config.RuntimeBox {
		if why, err := r.HostBlockFor(e.Project); err != nil || why != "" {
			return e.Project + " no longer runs on Host"
		}
	}
	if e.HostAckSaved && e.Runtime != config.RuntimeBox && !l.m.savedAsHost(e.Project) {
		if why := l.m.unknownSaved(e.Project); why != "" {
			return why
		}
		return e.Project + " is no longer saved as Host"
	}
	if dr, ok := l.m.launcher.(HostDropsResolver); ok && !e.HostAckSaved && e.HostAckKinds != nil && e.Runtime != config.RuntimeBox {
		if guard, err := dr.HostGuardrailFor(e.Project); err != nil || (addsKinds(guard, e.HostAckKinds) && !l.m.savedAsHost(e.Project)) {
			return e.Project + " now has credentials this session did not start with"
		}
	}
	if reach.waits {
		return pastLocked
	}
	for _, kind := range l.spec(e).HostOwnLogin {
		if !slices.Contains(l.logins(), kind) {
			return "This machine is no longer signed in to " + map[string]string{launcher.OwnLoginGitHub: "GitHub", launcher.OwnLoginAWS: "AWS"}[kind]
		}
	}
	return ""
}

// spec is the start that goes on with e as it was. Resume, Name, HostDropsAck and
// the actor are the caller's.
func (l *pastLook) spec(e pastsessions.Entry) launcher.SpawnSpec {
	s := launcher.SpawnSpec{Agent: e.Project, Cwd: e.Cwd, Runtime: e.Runtime, Options: maps.Clone(e.Options), Account: l.accountName(e.Account)}
	// In place, never in a copy the project has by now; or in the copy, and not at
	// all when the project has none.
	s.Clone = boolPtr(e.CloneOf != "")
	if e.Runtime != config.RuntimeBox {
		if s.HostOwnLogin = l.m.ownLoginStillBound(e.Project, e.HostOwnLogin); len(s.HostOwnLogin) > 0 {
			s.OwnLoginActor = e.HostOwnActor
		}
	}
	return s
}

// reach is what a start as e's would reach now, asked once for all alike.
func (l *pastLook) reach(e pastsessions.Entry) pastReach {
	spec := l.spec(e)
	key, err := json.Marshal([]any{spec.Agent, spec.Runtime, spec.Account, spec.Clone, spec.Options, spec.HostOwnLogin})
	if err != nil {
		return pastReach{}
	}
	r, asked := l.facts[string(key)]
	if asked {
		return r
	}
	if now, err := l.m.launchFacts(spec); err == nil {
		r = pastReach{now: now, known: true, waits: l.locked && l.waits(spec)}
	}
	l.facts[string(key)] = r
	return r
}

// waits reports whether a start of spec needs a value of the locked store.
func (l *pastLook) waits(spec launcher.SpawnSpec) bool {
	if r, ok := l.m.launcher.(StoreWaiter); ok && r.WaitsForStore(spec) {
		return true
	}
	l.m.mu.Lock()
	brk := l.m.broker
	l.m.mu.Unlock()
	r, ok := l.m.launcher.(GitHubResolver)
	if !ok || brk == nil || slices.Contains(spec.HostOwnLogin, launcher.OwnLoginGitHub) {
		return false
	}
	g := r.GitHubFor(spec.Agent)
	return g != nil && errors.Is(brk.CheckGitHub(*g), credref.ErrLocked)
}

// rowOf is the ended session whose Restart is the start that facts describe, ""
// when there is none: it goes on with this very conversation, which the host
// vouches for, and can reach what the record says.
func (l *pastLook) rowOf(e pastsessions.Entry, facts LaunchFacts) string {
	places := l.placesOfEntry(e)
	id := ""
	var at time.Time
	l.m.mu.Lock()
	defer l.m.mu.Unlock()
	for sid, s := range l.m.sessions {
		s.mu.Lock()
		ok := s.status == statusExited && !s.restarting && s.appOpen == nil && !s.Login && s.ParentID == "" && s.Agent == e.Project &&
			slices.Contains(places, s.place()) && strings.EqualFold(s.lastConversationLocked(), e.AgentSessionID) &&
			s.vouched(s.lastConversationLocked()) && s.launch != nil && s.launch.same(facts)
		s.mu.Unlock()
		if ok && (id == "" || s.Created.After(at)) {
			id, at = sid, s.Created
		}
	}
	return id
}

// pastFind is conversation id of place p as it is now, read afresh, with its whole
// first message. ErrPastNotListed: the list would not have it. p and id are a
// request's: neither names a path before it is known to be one of CuliBox's.
func (m *Manager) pastFind(p pastsessions.Place, id string) (pastItem, error) {
	if !sessionIDRe.MatchString(id) {
		return pastItem{}, ErrPastNotListed
	}
	l := m.newPastLook()
	r := pastRead{known: true}
	i := slices.IndexFunc(l.entries, func(e pastsessions.Entry) bool { return e.Place == p && e.AgentSessionID == id })
	if i >= 0 {
		r.entry = l.entries[i]
	} else if guess, ok := l.placeGuess(p); ok && !l.hidden[pastKey(p, strings.ToLower(id))] {
		r.entry, r.known = guess, false
		r.entry.AgentSessionID = id
	} else {
		return pastItem{}, ErrPastNotListed
	}
	w := pastWhere{entry: r.entry, roots: l.rootsOf(p)}
	if r.entry.Cwd != "" {
		l.lookAt([]string{r.entry.Cwd})
		w = l.whereIs(r.entry)
	}
	r, ok := pastWithin(&m.past, "conversation "+pastKey(p, id), func() pastRead {
		r := r
		r.text, r.found = w.find(l.stateDir, func(root *os.Root, _, rel string) (pastText, error) {
			r.rel = rel
			if fi, err := root.Lstat(rel); err == nil {
				r.at = fi.ModTime()
			}
			return readPast(root, rel, id, r.entry.Runtime == config.RuntimeBox)
		})
		return r
	})
	if !ok {
		return pastItem{}, ErrPastSlow
	}
	l.suggest([]pastRead{r})
	it, ok := l.judge(r)
	if !ok {
		return pastItem{}, ErrPastNotListed
	}
	it.start, it.places = l.spec(it.entry), l.placesOfEntry(it.entry)
	return it, nil
}

// placeGuess is guessOf for a place that was asked for: one of an account, or a
// box folder that is there and whose project is known.
func (l *pastLook) placeGuess(p pastsessions.Place) (pastsessions.Entry, bool) {
	for a := range l.accounts {
		if g := hostGuess(a); p == g.Place {
			return g, true
		}
	}
	for _, key := range pastBoxKeys(l.stateDir) {
		if p != pastsessions.BoxPlace(key) {
			continue
		}
		for _, e := range l.entries {
			if e.Place == p {
				return l.guessOf(e), true
			}
		}
		e := l.madeOf([]string{key})[key]
		return e, e.Project != ""
	}
	return pastsessions.Entry{}, false
}

// PastItem is one conversation of the list with what an open row shows: its first
// message, and the form when a person can go on with it. ErrPastNotListed and
// ErrPastSlow are its errors.
func (m *Manager) PastItem(p pastsessions.Place, id string) (PastDetail, error) {
	it, err := m.pastFind(p, id)
	if err != nil {
		return PastDetail{}, err
	}
	d := PastDetail{PastRow: it.PastRow, FirstMessage: it.text.FirstFull, Branch: it.Branch, Model: it.text.Model, Account: it.Account, Form: it.form()}
	switch {
	case it.known:
		d.Started = it.entry.Started
	case it.entry.Runtime != config.RuntimeBox:
		d.Started = it.text.Started
	}
	if it.facts != nil {
		d.Permission = it.facts.Permission
	}
	return d, nil
}

// form is what New session starts from. A ready one has it too: its start can
// still be refused for something the form has a step for.
func (it pastItem) form() *PastStart {
	if it.State != PastReady && it.State != PastForm {
		return nil
	}
	e := it.entry
	f := &PastStart{Agent: e.Project, AgentLocked: e.Project != "", Cwd: e.Cwd, Runtime: e.Runtime, Clone: e.CloneOf != "",
		Account: it.Account, Options: e.Options, Replyable: e.Replyable, Name: e.Name, Reason: it.Reason}
	if f.Options == nil {
		f.Options = map[string]any{}
	}
	return f
}
