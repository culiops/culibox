package session

import (
	"cmp"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// One look at every place that has past conversations: which places there are,
// where each keeps its files, and what is found in them.

// pastLook is one look at everything, for the whole list or for one conversation.
// It belongs to one goroutine; what others read of it is set before they start.
type pastLook struct {
	m        *Manager
	home     string
	stateDir string
	boxes    Boxes
	entries  []pastsessions.Entry
	unread   bool // the record
	projects map[string]config.AgentConfig
	order    []string // their names
	folders  []string
	accounts map[string]bool
	folderOK func(string) bool
	hidden   map[string]bool // conversations of sessions that are never listed, by pastKey
	locked   bool

	dirs     map[string]pastFolder
	takes    map[string]bool // folders a transcript names and New session takes
	facts    map[string]pastReach
	open     map[string]map[string]bool // by config folder: the conversations live processes have open
	confDirs map[string]string          // by account
	logins   func() []string
}

// pastFolder is what is known of a folder a conversation ran in. there and gone are
// both false when it could not be looked at.
type pastFolder struct {
	there, gone bool
	real        string   // what a box would mount
	forms       []string // cwdFormsOf
}

type pastReach struct {
	now   LaunchFacts
	known bool
	waits bool // for the locked store
}

func pastKey(p pastsessions.Place, id string) string { return string(p) + "\n" + id }

func (m *Manager) newPastLook() *pastLook {
	l := &pastLook{m: m, projects: map[string]config.AgentConfig{}, accounts: map[string]bool{account.Default: true}, hidden: map[string]bool{},
		dirs: map[string]pastFolder{}, takes: map[string]bool{}, facts: map[string]pastReach{}, open: map[string]map[string]bool{}, confDirs: map[string]string{},
		logins: sync.OnceValue(m.ownLogins)}
	m.withPast(func(st *pastsessions.Store) { l.entries, l.unread = st.List(), st.Err() != nil })
	m.past.mu.Lock()
	known := m.past.known
	l.folderOK = m.past.folderOK
	m.past.mu.Unlock()
	if known != nil {
		projects, folders, accounts := known()
		for _, p := range projects {
			if _, dup := l.projects[p.Name]; !dup {
				l.order = append(l.order, p.Name)
			}
			l.projects[p.Name] = p
			folders = append(folders, p.DefaultCwd) // of a private copy: the copy
		}
		for _, f := range folders {
			if filepath.IsAbs(f) && !slices.Contains(l.folders, f) {
				l.folders = append(l.folders, f)
			}
		}
		for _, a := range accounts {
			l.accounts[l.accountName(a)] = true
		}
	}
	m.mu.Lock()
	l.home, l.stateDir, l.boxes = m.home, m.stateDir, m.boxes
	locked := m.storeLocked
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.appOpen != nil || s.Login || s.ParentID != "" {
			l.hidden[pastKey(s.place(), strings.ToLower(s.conversationLocked()))] = true
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	l.locked = locked != nil && locked()
	return l
}

func (l *pastLook) accountName(name string) string {
	return cmp.Or(l.m.canonicalAccount(name), account.Default)
}

// lookAt fills l.dirs for paths: all at once, so that dead disks cost one wait.
func (l *pastLook) lookAt(paths []string) {
	var todo []string
	for _, p := range paths {
		if _, done := l.dirs[p]; !done && p != "" {
			l.dirs[p] = pastFolder{}
			todo = append(todo, p)
		}
	}
	got := make([]pastFolder, len(todo))
	var wg sync.WaitGroup
	for i, p := range todo {
		wg.Go(func() {
			got[i], _ = pastWithin(&l.m.past, "folder "+p, func() pastFolder { return lookAtDir(p) })
		})
	}
	wg.Wait()
	for i, p := range todo {
		l.dirs[p] = got[i]
	}
}

func lookAtDir(p string) pastFolder {
	fi, err := os.Stat(p)
	d := pastFolder{there: err == nil && fi.IsDir(), forms: cwdFormsOf(p), real: boxMountOf(p)}
	d.gone = err == nil && !fi.IsDir() || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
	return d
}

// pastRead is one conversation as it was found, not judged yet.
type pastRead struct {
	entry pastsessions.Entry
	known bool
	text  pastText
	found pastFound
	at    time.Time // of the file
	rel   string    // of the file, when nothing is recorded
}

// pastPlace is all there is to read of one place.
type pastPlace struct {
	place   pastsessions.Place
	roots   []pastRoot // to list, for what is not recorded
	entries []pastWhere
	guess   pastsessions.Entry // what a conversation without an entry was started with, as far as the place says
	count   bool               // nothing says whose it is: count its conversations
	first   []string           // project folders to list first
	listed  map[string]bool    // recorded here or in the other place of the same account
}

// pastWhere is a recorded conversation and where to look for it.
type pastWhere struct {
	entry pastsessions.Entry
	roots []pastRoot // the one it is moved away from first
	forms []string   // of its folder
	aside bool       // its project keeps, or may have kept, its conversations in a folder of its own
}

// pastPlaceRead is what reading one gave. gone are the entries surely without a
// conversation.
type pastPlaceRead struct {
	reads []pastRead
	gone  []string
	n     int
}

// build reads every place, one after another, and judges what it found.
func (l *pastLook) build() *pastBuilt {
	l.m.past.texts.next()
	b := &pastBuilt{unreadable: l.unread}
	places := l.places()
	gone := map[string]bool{}
	var reads []pastRead
	// One limit for all of them, so that several that hang do not add up. A place
	// whose turn did not come has it at the next look: that one does not wait again
	// for those that still hang.
	until := l.m.past.until()
	all, done := make([]pastPlaceRead, len(places)), make([]bool, len(places))
	inParallel(len(places), func(i int) {
		p := places[i]
		all[i], done[i] = pastUntil(&l.m.past, "place "+string(p.place), until, func() pastPlaceRead { return l.read(p) })
	})
	for i, p := range places {
		got := all[i]
		if !done[i] {
			b.partial = true
			log.Printf("past sessions: %s is slow to read, so its conversations are left out for now", p.place)
			continue
		}
		reads = append(reads, got.reads...)
		for _, id := range got.gone {
			gone[pastKey(p.place, id)] = true
		}
		b.unmatched += got.n
	}
	l.forget(gone)
	l.suggest(reads)
	seen := map[string]bool{}
	for _, r := range reads {
		if it, ok := l.judge(r); ok {
			b.items = append(b.items, it)
			if it.Project != "" && !seen[it.Project] {
				seen[it.Project] = true
				b.projects = append(b.projects, it.Project)
			}
		}
	}
	slices.Sort(b.projects)
	slices.SortStableFunc(b.items, func(a, b pastItem) int {
		return cmp.Or(b.LastActivity.Compare(a.LastActivity), b.claimed.Compare(a.claimed),
			cmp.Compare(a.Place, b.Place), cmp.Compare(a.ID, b.ID))
	})
	return b
}

// places is what there is to read: the places of the record, those of the
// accounts on Host, and every box folder on disk.
func (l *pastLook) places() []*pastPlace {
	paths := make([]string, 0, len(l.entries))
	for _, e := range l.entries {
		paths = append(paths, e.Cwd)
	}
	l.lookAt(paths)
	by := map[pastsessions.Place]*pastPlace{}
	var out []*pastPlace
	at := func(p pastsessions.Place) *pastPlace {
		if by[p] == nil {
			by[p] = &pastPlace{place: p, listed: map[string]bool{}}
			out = append(out, by[p])
		}
		return by[p]
	}
	for _, a := range slices.Sorted(maps.Keys(l.accounts)) {
		at(pastsessions.HostPlace(a)).guess = hostGuess(a)
	}
	for _, e := range l.entries { // the last active first
		p := at(e.Place)
		if len(p.entries) == 0 {
			p.guess = l.guessOf(e)
		}
		w := l.whereIs(e)
		p.entries = append(p.entries, w)
		for _, f := range w.forms {
			p.first = append(p.first, projectDirName(f))
		}
	}
	var keys []string
	for _, key := range pastBoxKeys(l.stateDir) {
		if by[pastsessions.BoxPlace(key)] == nil {
			keys = append(keys, key)
		}
	}
	made := l.madeOf(keys)
	for _, key := range keys {
		p := at(pastsessions.BoxPlace(key))
		p.guess, p.count = made[key], made[key].Project == ""
	}
	for _, p := range out {
		p.roots = l.rootsOf(p.place)
	}
	for _, e := range l.entries {
		for _, p := range l.placesOfEntry(e) {
			if by[p] != nil {
				by[p].listed[strings.ToLower(e.AgentSessionID)] = true
			}
		}
	}
	return out
}

// hostGuess is guessOf for account acct's Host conversations.
func hostGuess(acct string) pastsessions.Entry {
	return pastsessions.Entry{Place: pastsessions.HostPlace(acct), Runtime: config.RuntimeHost, Account: acct}
}

// guessOf is what a conversation in e's place that nobody recorded was started
// with: a box folder belongs to one project, folder and account.
func (l *pastLook) guessOf(e pastsessions.Entry) pastsessions.Entry {
	if e.Runtime != config.RuntimeBox {
		return pastsessions.Entry{Place: e.Place, Runtime: e.Runtime, Account: e.Account}
	}
	return pastsessions.Entry{Place: e.Place, Runtime: e.Runtime, Account: e.Account,
		Project: e.Project, Cwd: e.Cwd, Workspace: e.Workspace, CloneOf: e.CloneOf}
}

// madeOf says of box folder keys which project, folder and account made them, as
// far as they are among those CuliBox knows. A key says nothing itself.
func (l *pastLook) madeOf(keys []string) map[string]pastsessions.Entry {
	out := map[string]pastsessions.Entry{}
	if len(keys) == 0 {
		return out
	}
	folders := slices.Clone(l.folders)
	for _, e := range l.entries {
		if !slices.Contains(folders, e.Cwd) {
			folders = append(folders, e.Cwd)
		}
	}
	l.lookAt(folders)
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	accounts := slices.Sorted(maps.Keys(l.accounts))
	for _, f := range folders {
		real := l.dirs[f].real
		if real == "" {
			continue
		}
		for _, p := range l.order {
			for _, a := range accounts {
				for _, name := range l.accountNames(a) {
					key := derivedTranscriptKey(l.boxes, real, name, p)
					if _, done := out[key]; done || !want[key] {
						continue
					}
					e := pastsessions.Entry{Place: pastsessions.BoxPlace(key), Runtime: config.RuntimeBox, Project: p, Cwd: f, Workspace: real, Account: a}
					if c, err := l.copyOf(p); err == nil && c != nil && c.Dir == f {
						e.CloneOf = c.Of
					}
					out[key] = e
				}
			}
		}
	}
	return out
}

// accountNames is every name acct's state can be kept under, the one a chat is
// moved away from first.
func (l *pastLook) accountNames(acct string) []string {
	names := []string{l.accountName(acct)}
	if alias := l.m.personalAlias(); alias != "" && names[0] == account.Default {
		names = append(names, alias)
	}
	return names
}

func (l *pastLook) copyOf(project string) (*config.Clone, error) {
	p := l.projects[project]
	return p.Clone()
}

// keysOf is the places a box of e's project and account in folder real keeps its
// conversations in.
func (l *pastLook) keysOf(e pastsessions.Entry, real string) []pastsessions.Place {
	var out []pastsessions.Place
	for _, name := range l.accountNames(e.Account) {
		if key := derivedTranscriptKey(l.boxes, real, name, e.Project); key != "" {
			out = append(out, pastsessions.BoxPlace(key))
		}
	}
	return out
}

// placesOfEntry is every place the conversation of e can be in, the one it is
// moved away from first.
func (l *pastLook) placesOfEntry(e pastsessions.Entry) []pastsessions.Place {
	if e.Runtime != config.RuntimeBox {
		return []pastsessions.Place{e.Place}
	}
	places := l.keysOf(e, l.dirs[e.Cwd].real)
	if e.Workspace != "" && e.Workspace != l.dirs[e.Cwd].real { // its folder can be gone, or a link that points elsewhere now
		places = append(places, l.keysOf(e, e.Workspace)...)
	}
	if !slices.Contains(places, e.Place) {
		places = append(places, e.Place)
	}
	return places
}

// rootsOf is the folders p's conversations are in, in the same order; none when
// that is not known. On Host both are the default account's once two are one.
func (l *pastLook) rootsOf(p pastsessions.Place) []pastRoot {
	if key, ok := strings.CutPrefix(string(p), string(pastsessions.BoxPlace(""))); ok {
		if l.stateDir == "" || !box.ValidConversationsKey(key) {
			return nil
		}
		return []pastRoot{boxPastRoot(l.stateDir, key)}
	}
	name := strings.TrimPrefix(string(p), strings.TrimSuffix(string(pastsessions.HostPlace("")), account.Default))
	var out []pastRoot
	for _, dir := range l.configDirs(name) {
		out = append(out, hostPastRoot(dir))
	}
	return out
}

// configDirs is the config folders Host sessions of account name read their
// conversations in.
func (l *pastLook) configDirs(name string) []string {
	if name == account.Default {
		var out []string
		for _, d := range []string{l.m.personalDir(), l.m.defaultClaudeDir(l.home)} {
			if d != "" && !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
		return out
	}
	dir, known := l.confDirs[name]
	if !known {
		if r, ok := l.m.launcher.(AccountForResolver); ok && l.accounts[name] {
			for _, p := range l.order { // the account is the same for each that can run on it
				if a, err := r.AccountFor(launcher.SpawnSpec{Agent: p, Account: name}); err == nil && a.Name == name {
					dir = a.ConfigDir
					break
				}
			}
		}
		l.confDirs[name] = dir
	}
	if dir == "" {
		return nil
	}
	return []string{dir}
}

// whereIs is where to look for the conversation of e. Its folder was looked at.
func (l *pastLook) whereIs(e pastsessions.Entry) pastWhere {
	w := pastWhere{entry: e, forms: l.dirs[e.Cwd].forms}
	if w.forms == nil {
		w.forms = []string{filepath.Clean(e.Cwd)}
	}
	for _, p := range l.placesOfEntry(e) {
		w.roots = append(w.roots, l.rootsOf(p)...)
	}
	if e.Runtime == config.RuntimeBox || l.accountName(e.Account) != account.Default || e.Project == "" {
		return w
	}
	if _, there := l.projects[e.Project]; !there {
		w.aside = true // it can have had a config folder of its own
	} else if r, ok := l.m.launcher.(ConfigDirResolver); ok {
		dir := r.ConfigDirFor(l.spec(e))
		if root := hostPastRoot(dir); dir == "" {
			w.aside = true
		} else if !slices.Contains(w.roots, root) {
			w.roots = append(w.roots, root)
		}
	}
	return w
}

// find looks for the conversation of w. What is not found is only gone when it
// can be nowhere else.
func (w pastWhere) find(stateDir string, read func(root *os.Root, dir, rel string) (pastText, error)) (pastText, pastFound) {
	text, found := findPast(w.roots, w.forms, w.entry.AgentSessionID, read)
	if found == pastGone && (w.aside || w.entry.Runtime == config.RuntimeBox && inOldBoxHome(stateDir, w.forms, w.entry.AgentSessionID)) {
		found = pastBlank
	}
	return text, found
}

// read reads one place. It runs beside the look, which waits or has given up on
// it, so it takes of the look only what does not change.
func (l *pastLook) read(p *pastPlace) pastPlaceRead {
	past := &l.m.past
	if past.onRead != nil {
		for _, r := range p.roots {
			past.onRead(r.dir)
		}
	}
	var out pastPlaceRead
	if p.count {
		p.eachRoot(func(root *os.Root, _ string) { out.n += len(listPast(root, nil)) })
		return out
	}
	isBox := p.guess.Runtime == config.RuntimeBox
	reads := make([]pastRead, len(p.entries))
	inParallel(len(reads), func(i int) {
		e := p.entries[i].entry
		r := pastRead{entry: e, known: true}
		r.text, r.found = p.entries[i].find(l.stateDir, func(root *os.Root, dir, rel string) (pastText, error) {
			return past.texts.read(root, dir, rel, e.AgentSessionID, e.Runtime == config.RuntimeBox)
		})
		reads[i] = r
	})
	for _, r := range reads {
		if r.found == pastGone {
			out.gone = append(out.gone, r.entry.AgentSessionID)
		}
	}
	p.eachRoot(func(root *os.Root, dir string) {
		files := slices.DeleteFunc(listPast(root, p.first), func(f pastFile) bool {
			id := strings.ToLower(f.id)
			return p.listed[id] || l.hidden[pastKey(p.place, id)]
		})
		files = files[:min(len(files), pastExtraMax)]
		extra := make([]pastRead, len(files))
		inParallel(len(files), func(i int) {
			f := files[i]
			e := p.guess
			e.AgentSessionID = f.id
			text, err := past.texts.read(root, dir, f.rel, f.id, isBox)
			extra[i] = pastRead{entry: e, text: text, found: pastBlank, at: f.at, rel: f.rel}
			if err == nil {
				extra[i].found = pastThere
			}
		})
		for _, r := range extra {
			p.listed[strings.ToLower(r.entry.AgentSessionID)] = true
		}
		reads = append(reads, extra...)
	})
	out.reads = reads
	return out
}

func (p *pastPlace) eachRoot(f func(root *os.Root, dir string)) {
	for _, r := range p.roots {
		if root, err := os.OpenRoot(r.dir); err == nil {
			f(root, r.dir)
			root.Close()
		}
	}
}

func inParallel(n int, f func(i int)) {
	var wg sync.WaitGroup
	slot := make(chan struct{}, pastReaders)
	for i := range n {
		slot <- struct{}{}
		wg.Go(func() {
			defer func() { <-slot }()
			f(i)
		})
	}
	wg.Wait()
}

// forget removes the recorded conversations that are surely gone: seen once, and
// in no folder now, nor at a look some time ago.
func (l *pastLook) forget(gone map[string]bool) {
	past := &l.m.past
	now, missing := time.Now(), map[string]time.Time{}
	for _, e := range l.entries {
		k := pastKey(e.Place, e.AgentSessionID)
		if !gone[k] || !e.Seen {
			continue
		}
		since, again := past.missing[k]
		if !again {
			missing[k] = now
			continue
		}
		missing[k] = since
		if now.Sub(since) < cmp.Or(past.again, pastAgain) || l.inUse(e) != nil {
			continue
		}
		l.m.withPast(func(st *pastsessions.Store) {
			if cur, ok := st.Get(e.Place, e.AgentSessionID); ok && cur.LastActivity.Equal(e.LastActivity) {
				st.Remove(e.Place, e.AgentSessionID)
			}
		})
		delete(missing, k)
	}
	past.missing = missing
}
