package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// combineEvery is how often the worker looks again while something is left.
const combineEvery = 20 * time.Second

// The chats that moved are counted in the record at most this often while a run
// goes on, or when this many are not counted yet: each write is a file sync. A
// crash in between loses that part of the count, and the name of a side folder
// that one of those chats left behind: every start looks at the chats on disk.
const (
	combineSaveEvery = time.Second
	combineSaveChats = 50
)

// combineNamesMax caps the names of each kind the record keeps.
const combineNamesMax = 50

// combineSessions is the part of the session manager Combine needs.
type combineSessions interface {
	ChatsInUse(configDir string) (account.InUse, error)
	ChatMoved(sid string)
}

// combiner makes the claude-box account another name for default and then, in
// one goroutine, moves its Host chats and its memory over. Every step can be
// cut off: every start looks at what is left and goes on.
//
// Lock order: click, then the Store's lock. A mover's turn, then resMu, then the
// Store's lock; the sessions are told after resMu is free. Nothing here is held
// while the session manager or the usage data is asked.
type combiner struct {
	st   *account.Store
	sess combineSessions
	// live says whether a Host session runs in the account's folder: the memory
	// merge's own question (MergeHooks.Live).
	live  func(name string) bool
	audit func(broker.CredEvent) error
	// token is the store id default gets (combineToken).
	token func() string
	// kept names the projects whose kept folders of default are left aside. nil
	// without a box layer.
	kept func() ([]string, error)
	// paused is the usage data's pause (openUsage). Set before start.
	paused func(context.Context, func(move func(from, to string) error) error) error
	every  time.Duration
	// saveEvery is combineSaveEvery.
	saveEvery time.Duration
	step      func(string) // a test stops here

	click   sync.Mutex // one answer of the person at a time
	started atomic.Bool
	kick    chan struct{} // one slot: the worker has something to do
	ready   chan struct{} // closed when the run at start is over

	mu     sync.Mutex
	want   bool // kicked, and the run has not begun
	active bool
	failed bool
	said   map[string]string // the last cause logged, by what failed

	resMu     sync.Mutex
	unsaved   int       // chats moved that the record does not count yet
	savedAt   time.Time // when the record was last written
	notesLeft int       // projects whose notes are not merged, as last tried
	audited   string    // the counts of the last audit row

	// The worker's own.
	memory      memoryStep
	chatsFailed bool // in the last run
	looked      bool // the one more look after the work was done
}

// memoryStep is how far this process got with the memory merge.
type memoryStep int

const (
	memoryToDo memoryStep = iota
	memoryPostponed
	memoryDone
)

func newCombiner(st *account.Store, sess combineSessions, live func(string) bool, audit func(broker.CredEvent) error) *combiner {
	c := &combiner{st: st, sess: sess, live: live, audit: audit, every: combineEvery, saveEvery: combineSaveEvery,
		kick: make(chan struct{}, 1), ready: make(chan struct{}), said: map[string]string{}}
	p := st.Personal()
	c.audited, c.notesLeft = combineCounts(p.Done, p.Result), p.Result.NotesLeft
	return c
}

// sessionRestorer is the part of the session manager restoreSessions needs.
type sessionRestorer interface {
	combineSessions
	SetPersonal(session.PersonalHooks)
	Reconcile() error
	List() []session.Info
}

// restoreSessions brings the sessions of the last run back, in the order the
// parts rely on. mgr has its box layer already: the restore looks at the box
// folders with the hooks to find the account name a session's box is kept under.
// They are set before it, and so is where a box's notes go, since an exit return can bring a box's notes home as soon as a session is back.
// Split memory is merged after it, so that a Host session that survived the
// restart counts as live: a migration (#459), serve only and after the upgrade
// backup. From here on, inherit-on and a Host spawn merge too. The combiner's
// worker starts later (startWith); until then a Restart that needs a chat moved
// is refused.
func restoreSessions(mgr sessionRestorer, accts *account.Store, clones *cloneHooks, audit func(broker.CredEvent) error) *combiner {
	hooks := memoryMergeHooks(mgr.List, accountConfigDir(accts), audit)
	c := newCombiner(accts, mgr, hooks.Live, audit)
	mgr.SetPersonal(c.personalHooks())
	if clones != nil {
		clones.placeNotes = accts.WithMemory
	}
	if err := mgr.Reconcile(); err != nil {
		log.Printf("session reconcile: %v (continuing; some sessions may not have been recovered)", err)
	}
	accts.SetMemoryMerge(hooks)
	for _, o := range accts.MergeSplitMemory() {
		log.Print(o.LogLine())
	}
	return c
}

// usagePasses is the part of the usage data the worker starts with.
type usagePasses interface {
	HoldUntil(<-chan struct{})
	Start(context.Context)
}

// startWith starts the worker, then the usage passes (nil without usage data).
// A chat moves, on the host and between two box folders (boxPause, nil without a
// box layer), only in paused: while no pass runs, and with its read offsets. The
// first pass waits for the worker's first look: it would count a half moved chat
// under both names. stop ends the worker: before the usage data closes, since a
// move carries read offsets in it.
func (c *combiner) startWith(ctx context.Context, passes usagePasses, paused box.Pause, boxPause func(box.Pause)) (stop func()) {
	c.paused = paused
	if passes != nil {
		passes.HoldUntil(c.ready)
	}
	if boxPause != nil {
		boxPause(paused)
	}
	stop = c.start(ctx)
	if passes != nil {
		go passes.Start(ctx)
	}
	return stop
}

// personalHooks is what the session manager asks about the combined account.
func (c *combiner) personalHooks() session.PersonalHooks {
	return session.PersonalHooks{
		Alias:     func() (string, bool) { return account.BoxAccount, c.st.CombinedDir() != "" },
		Canonical: c.st.Canonical,
		Dir:       c.st.CombinedDir,
		Default:   c.st.DefaultDir,
		MoveNow:   c.moveNow,
	}
}

func (c *combiner) at(step string) {
	if c.step != nil {
		c.step(step)
	}
}

// Combine is web.Combiner's: the audit row, the record, then the worker.
func (c *combiner) Combine(actor string) error {
	c.click.Lock()
	defer c.click.Unlock()
	if c.st.Personal().Combined {
		return nil
	}
	if c.st.CombineOffer() == "" {
		return web.ErrNothingToCombine
	}
	if err := c.row("account_combine", actor, ""); err != nil {
		return err
	}
	c.at("audited")
	if _, err := c.st.RecordCombined(c.token()); err != nil {
		return err
	}
	c.at("recorded")
	c.wake()
	return nil
}

// KeepSeparate is web.Combiner's.
func (c *combiner) KeepSeparate(actor string) error {
	c.click.Lock()
	defer c.click.Unlock()
	switch c.st.CombineOffer() {
	case "":
		return web.ErrNothingToCombine
	case "separate":
		return nil
	}
	if err := c.row("account_keep_separate", actor, ""); err != nil {
		return err
	}
	return c.st.KeepSeparate()
}

func (c *combiner) row(action, actor, detail string) error {
	return c.audit(broker.CredEvent{Action: action, Kind: "account", Name: account.BoxAccount, Actor: actor, Detail: detail})
}

// Status is web.Combiner's.
func (c *combiner) Status() web.CombineStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return web.CombineStatus{Running: c.want || c.active, Failed: c.failed}
}

// wake has the worker run soon.
func (c *combiner) wake() {
	c.mu.Lock()
	c.want = true
	c.mu.Unlock()
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// start runs the worker until ctx ends. stop ends it and waits, bounded, for a
// step in flight. The caller has set paused, and tells nobody before this that
// a chat can be moved (moveNow refuses until then).
func (c *combiner) start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	c.started.Store(true)
	// Also when the record says done: an older build can have run since and made
	// chats there. With nothing left the look is a few folder reads.
	first := c.st.Personal().Combined
	if first {
		c.mu.Lock()
		c.want = true
		c.mu.Unlock()
	} else {
		close(c.ready)
	}
	go func() {
		defer close(done)
		again := false
		if first {
			again = c.run(ctx)
			if ctx.Err() == nil {
				close(c.ready)
			}
		}
		for {
			var tick <-chan time.Time
			if again {
				tick = time.After(c.every)
			}
			select {
			case <-ctx.Done():
				return
			case <-c.kick:
			case <-tick:
			}
			again = c.run(ctx)
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(retentionStopWait): // a disk that hangs must not hold the shutdown
		}
	}
}

// run does what can be done now, and says whether something is left.
func (c *combiner) run(ctx context.Context) (again bool) {
	c.mu.Lock()
	c.want, c.active = false, true
	c.mu.Unlock()
	failed := false
	defer func() {
		c.mu.Lock()
		c.active, c.failed = false, failed
		c.mu.Unlock()
	}()
	was := c.st.Personal()
	if ctx.Err() != nil || !was.Combined {
		return false
	}
	// Asked first: a session that ends during the move can leave a chat that was
	// not there when the move looked.
	live := c.live(account.BoxAccount)
	res, err := c.st.MoveHostChats(ctx, nil, c.hooks())
	if ctx.Err() != nil {
		c.save(was.Done && res.Waiting == 0, res, nil, false)
		return false
	}
	c.resMu.Lock()
	if c.unsaved > 0 { // the merge below can take a while
		c.countLocked(res.Taken)
	}
	c.resMu.Unlock()
	failed = c.told("moving the chats", err)
	live = c.mergeMemory(res.Chats > 0, failed, live)
	c.at("memory")
	var aside []string
	if c.kept != nil && !was.Done { // else they are named already
		var kerr error
		aside, kerr = c.kept()
		c.told("reading the kept folders", kerr) // what was read is named; it holds nothing up
	}
	again = failed || res.Waiting > 0 || live
	if !c.save(!again && c.notesLeft == 0, res, aside, !failed) {
		failed = true
		return true
	}
	c.at("saved")
	if !again && !c.looked {
		// One look more, a while later: a session that found its account just
		// before the click can register, and end, after this one.
		c.looked = true
		return true
	}
	return again
}

// mergeMemory merges the memory of the old account into default's, and says
// whether that waits. While a session runs in the old folder it does: that is
// recorded once, for doctor. What fails for another reason is not tried at every
// look, since a try can write a backup: once at each start, once more when the
// chats move again after they could not, and when chats just moved, whose session
// can have left notes too.
func (c *combiner) mergeMemory(moved, failed, live bool) (waits bool) {
	if moved || live && c.memory == memoryDone || c.chatsFailed && !failed && c.st.Personal().Result.NotesLeft > 0 {
		c.memory = memoryToDo
	}
	c.chatsFailed = failed
	if c.memory == memoryDone || live && c.memory == memoryPostponed {
		return live
	}
	outs, err := c.st.MergeCombinedMemory()
	if c.told("merging the memory", err) {
		return true // nothing was tried: its folder could not be read
	}
	left := 0
	c.memory = memoryDone
	for _, o := range outs {
		if o.Reason == account.ReasonLive {
			c.memory = memoryPostponed
		}
		if o.Reason != "" && !o.Merged {
			left++
		}
	}
	c.resMu.Lock()
	c.notesLeft = left
	c.resMu.Unlock()
	return live || c.memory == memoryPostponed
}

func (c *combiner) hooks() account.MoveHooks {
	return account.MoveHooks{
		Paused: c.paused,
		InUse:  func() (account.InUse, error) { return c.sess.ChatsInUse(c.st.CombinedDir()) },
		Moved:  c.moved,
	}
}

// moved counts one chat and, now and then, writes the count, so a run that is
// cut off keeps nearly all of it. The end of the moves writes the rest.
func (c *combiner) moved(sid string) {
	c.resMu.Lock()
	c.unsaved++
	if c.unsaved >= combineSaveChats || time.Since(c.savedAt) >= c.saveEvery {
		c.countLocked(nil)
	}
	c.resMu.Unlock()
	c.sess.ChatMoved(sid)
	c.at("chat")
}

// moveNow moves the chat a Restart waits for.
func (c *combiner) moveNow(ctx context.Context, sid string) error {
	if !c.started.Load() {
		return errors.New("CuliBox is still starting")
	}
	res, err := c.st.MoveHostChats(ctx, []string{sid}, c.hooks())
	if len(res.Taken) > 0 || res.Chats > 0 {
		// A folder of a chat that moved is named by this call only.
		c.resMu.Lock()
		c.countLocked(res.Taken)
		c.resMu.Unlock()
	}
	if res.Chats > 0 || len(res.Taken) > 0 {
		c.wake() // fewer chats wait now; and a look under way has not seen the names
	}
	if err == nil && res.Blocked == account.BlockedUsageData {
		return account.ErrUsageData
	}
	return err
}

// save adds a run to the record and, when its counts changed, writes one audit
// row with them. full says that the run saw every chat. False when the record
// could not be written.
func (c *combiner) save(done bool, run account.CombineResult, aside []string, full bool) bool {
	c.resMu.Lock()
	defer c.resMu.Unlock()
	next := c.merged(run, aside, full)
	if counts := combineCounts(done, next); counts != c.audited {
		// The chats have moved: a row that cannot be written undoes nothing, and
		// the next run writes it.
		if err := c.row("account_combine_result", "culibox", counts); !c.told("writing the audit row", err) {
			c.audited = counts
		}
	}
	return c.saveLocked(done, next)
}

// merged is the record with one more run: chats add up (unsaved, not run's),
// what waits and why is the last run's, and so are the names of what stays when
// the run was full, with those only an earlier run could say. After any other run
// a name once said stays.
func (c *combiner) merged(run account.CombineResult, aside []string, full bool) account.CombineResult {
	r := c.st.Personal().Result
	r.Chats += c.unsaved
	r.Waiting, r.Blocked, r.NotesLeft = run.Waiting, run.Blocked, c.notesLeft
	if full {
		if left, err := c.st.StillLeft(r.Taken); !c.told("looking at what stays", err) {
			r.Taken = left
		}
	}
	r.Taken = account.MergeTaken(r.Taken, run.Taken)
	r.KeptAside = addNames(r.KeptAside, aside)
	return r
}

// countLocked writes the chats counted so far, and taken, next to what the last
// run said.
func (c *combiner) countLocked(taken []string) {
	p := c.st.Personal()
	c.saveLocked(p.Done, c.merged(account.CombineResult{Waiting: p.Result.Waiting, Blocked: p.Result.Blocked, Taken: taken}, nil, false))
}

func (c *combiner) saveLocked(done bool, r account.CombineResult) bool {
	p := c.st.Personal()
	if p.Done == done && p.Result.Chats == r.Chats && p.Result.Waiting == r.Waiting && p.Result.Blocked == r.Blocked && p.Result.NotesLeft == r.NotesLeft &&
		slices.Equal(p.Result.Taken, r.Taken) && slices.Equal(p.Result.KeptAside, r.KeptAside) {
		return !c.told("saving the result", nil)
	}
	r.At = time.Now().UTC()
	if c.told("saving the result", c.st.SaveCombineResult(done, r)) {
		return false
	}
	c.unsaved, c.savedAt = 0, time.Now()
	return true
}

func addNames(have, more []string) []string {
	if len(more) == 0 {
		return have
	}
	out := append(slices.Clone(have), more...)
	slices.Sort(out)
	out = slices.Compact(out)
	return out[:min(len(out), combineNamesMax)]
}

// combineCounts is the worker's audit detail: counts only, no name.
func combineCounts(done bool, r account.CombineResult) string {
	return fmt.Sprintf("chats=%d waiting=%d taken=%d kept_aside=%d notes_left=%d done=%t", r.Chats, r.Waiting, len(r.Taken), len(r.KeptAside), r.NotesLeft, done)
}

// told logs err unless the same cause was the last one said for what, since the
// worker comes back every 20 s. It says whether there was an error.
func (c *combiner) told(what string, err error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		delete(c.said, what)
		return false
	}
	if c.said[what] != err.Error() {
		c.said[what] = err.Error()
		log.Printf("accounts: combining claude-box with default: %s: %v", what, err)
	}
	return true
}

// combineToken is the store id of the token the combined account uses: the one
// saved last, by the store's own times, when both accounts have one, else the
// one there is. Presence and times need no unlocked store and decrypt nothing.
// A token that cannot be checked counts as there. "" when there is none.
//
// claimed says whether an entry other than self reads a store id. What is under
// default's id is then that entry's secret, not a token, and is never used.
// Claude-box's boxes sign in with what is under its id already, so a claim there
// only makes default's own the better one.
func combineToken(presence func(account.Account) (secretchain.Presence, error), saved func(account.Account) (time.Time, bool),
	claimed func(id, self string) bool) string {
	look := func(name string) (id string, there bool, at time.Time) {
		a := account.Account{Name: name, Provider: account.ProviderClaude, TokenSecret: account.TokenID(name)}
		if p, err := presence(a); err == nil && p == secretchain.Absent {
			return a.TokenSecret, false, at
		}
		at, _ = saved(a)
		return a.TokenSecret, true, at
	}
	defID, def, defAt := look(account.Default)
	boxID, box, boxAt := look(account.BoxAccount)
	others := func(id, name string) bool { return claimed(id, "accounts/"+name+".token_secret") }
	def = def && !others(defID, account.Default)
	switch {
	case box && !(def && (defAt.After(boxAt) || others(boxID, account.BoxAccount))):
		return boxID
	case def:
		return defID
	}
	return ""
}

// combineKeptAside names the projects that have kept folders under default and
// box state under claude-box in one workspace: their boxes go on with the
// latter, and the former stay on disk.
func combineKeptAside(stateRoot, instance string, hasState func(workspace, account, profile string) bool) func() ([]string, error) {
	return func() ([]string, error) {
		views, err := box.ReadKeptStores(stateRoot, instance)
		var out []string
		for _, v := range views {
			if v.Profile != "" && len(v.Kept) > 0 && (v.Account == "" || v.Account == account.Default) &&
				hasState(v.Workspace, account.BoxAccount, v.Profile) {
				out = append(out, v.Profile)
			}
		}
		return addNames(nil, out), err
	}
}

// otherAccountName is the second name of an account on a combined install, for
// the keys made with the first one; "" when it has none.
func otherAccountName(canonical func(string) string) func(string) string {
	return func(name string) string {
		switch {
		case canonical(account.BoxAccount) != account.Default:
			return ""
		case name == account.BoxAccount:
			return account.Default
		case name == "" || name == account.Default:
			return account.BoxAccount
		}
		return ""
	}
}

// accountConfigDir is the config folder of a named account.
func accountConfigDir(st *account.Store) func(name string) string {
	return func(name string) string { return filepath.Join(st.Root(name), "claude") }
}
