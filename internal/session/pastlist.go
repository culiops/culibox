package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/pastsessions"
)

// The list of past sessions: the conversations of the record (pastrecord.go) and
// those only found on disk, each with what a click on it would do.
//
// How a conversation goes on (its folder, project, account, tier) is the host's
// to say: from its entry, or from what its place was made of. A box writes its
// transcripts, so those give words to show and nothing else, not even a time. On
// Host the agent runs as the person, and still a transcript only suggests a
// folder, one New session would take.
//
// Disks are slow or gone, so nothing here waits long for one, and no lock of the
// manager is held while one is read.

const (
	pastKeep  = 5 * time.Second  // how long a list is shown without another look
	pastPart  = time.Second      // and one that lacks a place
	pastWait  = 2 * time.Second  // how long all places together, or the folders, may take
	pastAgain = 10 * time.Second // between two looks that both miss a conversation
)

// ErrPastNotListed answers for a conversation that is not one of the list.
var ErrPastNotListed = errors.New("This conversation is not in the list of past sessions.")

// ErrPastSlow answers for one whose disk did not answer in time.
var ErrPastSlow = errors.New("CuliBox cannot read this conversation now. Try again.")

// PastRow is one conversation of the list. Name is the one a person gave its
// session, "" for none; a session can have had many conversations. Title, Branch and, of a Host
// conversation that is not recorded, Cwd come from its transcript.
type PastRow struct {
	Place        string    `json:"place"`
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Name         string    `json:"name,omitempty"`
	Project      string    `json:"project"`
	Tier         string    `json:"tier"` // "box", "copy" or "host"
	Cwd          string    `json:"cwd"`
	Account      string    `json:"-"`
	Branch       string    `json:"-"`
	LastActivity time.Time `json:"last_activity"` // zero: not known
	State        string    `json:"state"`
	Reason       string    `json:"reason,omitempty"`
	SessionID    string    `json:"session_id,omitempty"` // open: the session to go to; ready: its row in the sidebar, to restart
	CanNew       bool      `json:"can_new,omitempty"`    // off, and a new session can start in Cwd
}

// PastQuery is what the page asks for. A row has each word of Text in its name, title,
// first message, project, folder or branch. Limit 0 is all.
type PastQuery struct {
	Text, Project string
	Limit, Offset int
}

// PastPage is one page of the list. Projects are those of the whole list.
// Unmatched counts the box conversations whose project cannot be told, which are
// not listed. Partial: a place was not read in time, so conversations are missing
// that another look may have. Unreadable: the record could not be read, so this is what is on disk.
type PastPage struct {
	Rows       []PastRow `json:"rows"`
	Total      int       `json:"total"`
	Projects   []string  `json:"projects"`
	Unmatched  int       `json:"unmatched"`
	Partial    bool      `json:"partial"`
	Unreadable bool      `json:"unreadable"`
}

// PastStart is how a conversation goes on when a person looks first: what New
// session is filled in with. Without AgentLocked its project is not known.
type PastStart struct {
	Agent       string         `json:"agent"`
	AgentLocked bool           `json:"agent_locked"`
	Cwd         string         `json:"cwd"`
	Runtime     string         `json:"runtime"`
	Clone       bool           `json:"clone"`
	Account     string         `json:"account"`
	Options     map[string]any `json:"options"`
	Replyable   *bool          `json:"replyable,omitempty"` // as it was; nil: not known
	Name        string         `json:"name"`
	Reason      string         `json:"reason"`
}

// PastDetail is one conversation, opened. Form is nil when it cannot go on.
type PastDetail struct {
	PastRow
	FirstMessage string     `json:"first_message"`
	Branch       string     `json:"branch"`
	Model        string     `json:"model"`
	Permission   string     `json:"permission"` // of the last start, when it is known
	Account      string     `json:"account"`
	Started      time.Time  `json:"started"`
	Form         *PastStart `json:"form,omitempty"`
}

// SetPastKnown sets what the list may match with a box conversation that is not
// recorded: the projects, the folders CuliBox knows of and the accounts. It also
// says which projects and accounts still are.
func (m *Manager) SetPastKnown(f func() (projects []config.AgentConfig, folders, accounts []string)) {
	m.past.mu.Lock()
	defer m.past.mu.Unlock()
	m.past.known = f
}

// SetPastFolder sets whether New session takes a folder (web.Server.SessionFolder).
// Without it no folder a transcript names is offered.
func (m *Manager) SetPastFolder(f func(path string) bool) {
	m.past.mu.Lock()
	defer m.past.mu.Unlock()
	m.past.folderOK = f
}

// pastLooks is what the list keeps between two requests.
type pastLooks struct {
	mu       sync.Mutex
	known    func() ([]config.AgentConfig, []string, []string)
	folderOK func(string) bool
	last     *pastBuilt
	building chan struct{} // closed when the build that runs is done; nil when none does
	builds   int
	busy     map[string]bool // what an earlier look still waits for
	late     int             // counts those that came after all
	texts    pastTexts
	missing  map[string]time.Time // recorded conversations no look finds, since when; the build's own

	keep, keepPart, wait, again time.Duration // tests; 0 is the const
	onRead                      func(dir string)
}

// pastBuilt is one built list.
type pastBuilt struct {
	n          int // the build it is from
	sig        string
	at         time.Time
	items      []pastItem
	projects   []string
	unmatched  int
	partial    bool
	unreadable bool
}

// PastSessions is one page of the list, the last active first.
func (m *Manager) PastSessions(ctx context.Context, q PastQuery) (PastPage, error) {
	b, err := m.pastBuild(ctx)
	if err != nil {
		return PastPage{}, err
	}
	out := PastPage{Rows: []PastRow{}, Projects: append([]string{}, b.projects...), Unmatched: b.unmatched, Partial: b.partial, Unreadable: b.unreadable}
	words := strings.Fields(strings.ToLower(q.Text))
	for _, it := range b.items {
		if q.Project != "" && it.Project != q.Project ||
			slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(it.words, w) }) {
			continue
		}
		if out.Total >= max(q.Offset, 0) && (q.Limit <= 0 || len(out.Rows) < q.Limit) {
			out.Rows = append(out.Rows, it.PastRow)
		}
		out.Total++
	}
	return out, nil
}

// pastBuild is the list as it is now: the last one while it holds, else a new
// one. One build runs at a time, for every caller that waits.
func (m *Manager) pastBuild(ctx context.Context) (*pastBuilt, error) {
	l := &m.past
	from := -1
	for {
		sig := m.pastSignature()
		l.mu.Lock()
		if from < 0 {
			from = l.builds // a build that began before may have missed what the caller just did
		}
		if b := l.last; b != nil && (b.n > from || b.sig == sig && time.Since(b.at) < l.keeps(b)) {
			l.mu.Unlock()
			return b, nil
		}
		done := l.building
		if done == nil {
			done = make(chan struct{})
			l.building = done
			l.builds++
			go m.pastRebuild(l.builds, sig, done)
		}
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
	}
}

// keeps is how long b is shown without another look.
func (l *pastLooks) keeps(b *pastBuilt) time.Duration {
	if b.partial {
		return cmp.Or(l.keepPart, pastPart)
	}
	return cmp.Or(l.keep, pastKeep)
}

func (m *Manager) pastRebuild(n int, sig string, done chan struct{}) {
	b := m.newPastLook().build()
	b.n, b.sig, b.at = n, sig, time.Now()
	l := &m.past
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last, l.building = b, nil
	close(done)
}

// pastSignature is another string once a session starts, ends, is removed or
// moves to another conversation, once the record changes, and once a slow place
// has answered after all.
func (m *Manager) pastSignature() string {
	h := fnv.New128a()
	m.withPast(func(st *pastsessions.Store) { fmt.Fprint(h, st.Generation()) })
	m.mu.Lock()
	for _, id := range slices.Sorted(maps.Keys(m.sessions)) {
		s := m.sessions[id]
		s.mu.Lock()
		fmt.Fprintf(h, "\x00%s\x00%s\x00%v\x00%s\x00%s", id, s.status, s.restarting, s.conversationLocked(), s.lastConversationLocked())
		s.mu.Unlock()
	}
	for _, c := range m.claims {
		fmt.Fprintf(h, "\x01%s\x00%v", c.id, c.places)
	}
	m.mu.Unlock()
	m.past.mu.Lock()
	fmt.Fprintf(h, "\x02%d", m.past.late)
	m.past.mu.Unlock()
	return string(h.Sum(nil))
}

// pastWithin runs f, which reads a disk, and waits for it a while. false when it
// took longer: it goes on, once per key, and the list is made again after it.
func pastWithin[T any](l *pastLooks, key string, f func() T) (T, bool) {
	return pastUntil(l, key, l.until(), f)
}

// until is when a look that starts now stops waiting.
func (l *pastLooks) until() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Now().Add(cmp.Or(l.wait, pastWait))
}

// pastUntil is pastWithin for one of several looks that share their time.
func pastUntil[T any](l *pastLooks, key string, until time.Time, f func() T) (T, bool) {
	var none T
	l.mu.Lock()
	busy := l.busy[key]
	l.mu.Unlock()
	if busy || !time.Now().Before(until) {
		return none, false
	}
	got, gone := make(chan T, 1), false
	go func() {
		v := f()
		l.mu.Lock()
		defer l.mu.Unlock()
		if gone {
			delete(l.busy, key)
			l.late++
			return
		}
		got <- v
	}()
	t := time.NewTimer(time.Until(until))
	defer t.Stop()
	select {
	case v := <-got:
		return v, true
	case <-t.C:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case v := <-got:
		return v, true
	default:
	}
	gone = true
	if l.busy == nil {
		l.busy = map[string]bool{}
	}
	l.busy[key] = true
	return none, false
}
