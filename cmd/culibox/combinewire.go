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

// combineNamesMax caps the names of each kind the record keeps.
const combineNamesMax = 50

// combineSessions is the part of the session manager Combine needs.
type combineSessions interface {
	ChatsInUse(configDir string) (account.InUse, error)
	ChatMoved(sid string)
}

// combiner makes the claude-box account another name for default and then, in
// one goroutine, moves its Host chats and its memory over. Every step can be
// cut off: the record in personal-account.json says whether the work is done,
// and the next start goes on with it.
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
	// paused is the usage data's pause; nil without it. Set before start.
	paused func(context.Context, func(move func(from, to string) error) error) error
	every  time.Duration
	step   func(string) // a test stops here

	click   sync.Mutex // one answer of the person at a time
	started atomic.Bool
	kick    chan struct{} // one slot: the worker has something to do
	ready   chan struct{} // closed when the run at start is over

	mu     sync.Mutex
	want   bool // kicked, and the run has not begun
	active bool
	failed bool
	said   map[string]string // the last cause logged, by what failed

	resMu   sync.Mutex
	unsaved int    // chats moved that the record does not count yet
	audited string // the counts of the last audit row

	memory memoryStep // the worker's own
}

// memoryStep is how far this process got with the memory merge.
type memoryStep int

const (
	memoryToDo memoryStep = iota
	memoryPostponed
	memoryDone
)

func newCombiner(st *account.Store, sess combineSessions, live func(string) bool, audit func(broker.CredEvent) error) *combiner {
	c := &combiner{st: st, sess: sess, live: live, audit: audit, every: combineEvery,
		kick: make(chan struct{}, 1), ready: make(chan struct{}), said: map[string]string{}}
	p := st.Personal()
	c.audited = combineCounts(p.Done, p.Result)
	return c
}

// personalHooks is what the session manager asks about the combined account.
func (c *combiner) personalHooks() session.PersonalHooks {
	return session.PersonalHooks{
		Alias:     func() (string, bool) { return account.BoxAccount, c.st.CombinedDir() != "" },
		Canonical: c.st.Canonical,
		Dir:       c.st.CombinedDir,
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

// unfinished says whether the run at start has something to do. A live session
// of the old folder can still make chats there, also when the record is done.
func (c *combiner) unfinished() bool {
	p := c.st.Personal()
	return p.Combined && (!p.Done || c.live(account.BoxAccount))
}

// start runs the worker until ctx ends. stop ends it and waits, bounded, for a
// step in flight. The caller has set paused, and tells nobody before this that
// a chat can be moved (moveNow refuses until then).
func (c *combiner) start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	c.started.Store(true)
	first := c.unfinished()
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
	if ctx.Err() != nil || !c.st.Personal().Combined {
		return false
	}
	// Asked first: a session that ends during the move can leave a chat that was
	// not there when the move looked.
	live := c.live(account.BoxAccount)
	res, err := c.st.MoveHostChats(ctx, nil, c.hooks())
	if ctx.Err() != nil {
		c.save(false, res.Waiting, res.Taken, nil)
		return false
	}
	failed = c.told("moving the chats", err)
	c.mergeMemory()
	c.at("memory")
	var aside []string
	if c.kept != nil {
		var kerr error
		aside, kerr = c.kept()
		c.told("reading the kept folders", kerr) // what was read is named; it holds nothing up
	}
	done := err == nil && res.Waiting == 0 && !live
	if !c.save(done, res.Waiting, res.Taken, aside) {
		failed = true
		return true
	}
	c.at("saved")
	return !done
}

// mergeMemory merges the memory of the old account into default's. While a
// session runs in the old folder it is postponed; that is recorded once, for
// doctor. No session can start there any more, so after one merge without a
// live session only the next start tries again what stayed split.
func (c *combiner) mergeMemory() {
	if c.memory == memoryDone {
		return
	}
	live := c.live(account.BoxAccount)
	if live && c.memory == memoryPostponed {
		return
	}
	c.st.MergeCombinedMemory()
	c.memory = memoryDone
	if live {
		c.memory = memoryPostponed
	}
}

func (c *combiner) hooks() account.MoveHooks {
	return account.MoveHooks{
		Paused: c.paused,
		InUse:  func() (account.InUse, error) { return c.sess.ChatsInUse(c.st.CombinedDir()) },
		Moved:  c.moved,
	}
}

// moved counts one chat in the record as soon as it moved, so a run that is cut
// off keeps its count. The session layer is told after that.
func (c *combiner) moved(sid string) {
	c.resMu.Lock()
	c.unsaved++
	p := c.st.Personal()
	c.saveLocked(p.Done, p.Result.Waiting, nil, nil)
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
	if len(res.Taken) > 0 {
		// Only this call names them: the worker does not see that chat again.
		c.resMu.Lock()
		p := c.st.Personal()
		c.saveLocked(p.Done, p.Result.Waiting, res.Taken, nil)
		c.resMu.Unlock()
	}
	if res.Chats > 0 {
		c.wake() // fewer chats wait now
	}
	return err
}

// save adds a run to the record and, when its counts changed, writes one audit
// row with them. False when the record could not be written.
func (c *combiner) save(done bool, waiting int, taken, aside []string) bool {
	c.resMu.Lock()
	defer c.resMu.Unlock()
	next := c.merged(waiting, taken, aside)
	if counts := combineCounts(done, next); counts != c.audited {
		// The chats have moved: a row that cannot be written undoes nothing, and
		// the next run writes it.
		if err := c.row("account_combine_result", "culibox", counts); !c.told("writing the audit row", err) {
			c.audited = counts
		}
	}
	return c.saveLocked(done, waiting, taken, aside)
}

// merged is the record with one more run: chats add up, waiting is the last
// run's, and a name once said stays.
func (c *combiner) merged(waiting int, taken, aside []string) account.CombineResult {
	r := c.st.Personal().Result
	r.Chats += c.unsaved
	r.Waiting = waiting
	r.Taken = addNames(r.Taken, taken)
	r.KeptAside = addNames(r.KeptAside, aside)
	return r
}

func (c *combiner) saveLocked(done bool, waiting int, taken, aside []string) bool {
	p, r := c.st.Personal(), c.merged(waiting, taken, aside)
	if p.Done == done && p.Result.Chats == r.Chats && p.Result.Waiting == r.Waiting &&
		slices.Equal(p.Result.Taken, r.Taken) && slices.Equal(p.Result.KeptAside, r.KeptAside) {
		return !c.told("saving the result", nil)
	}
	r.At = time.Now().UTC()
	if c.told("saving the result", c.st.SaveCombineResult(done, r)) {
		return false
	}
	c.unsaved = 0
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
	return fmt.Sprintf("chats=%d waiting=%d taken=%d kept_aside=%d done=%t", r.Chats, r.Waiting, len(r.Taken), len(r.KeptAside), done)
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
func combineToken(presence func(account.Account) (secretchain.Presence, error), saved func(account.Account) (time.Time, bool)) string {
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
	switch {
	case box && !(def && defAt.After(boxAt)):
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
