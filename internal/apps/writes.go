package apps

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"strings"
	"sync"
	"syscall"

	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// The way every app changes infrastructure: it asks for one change (AskWrite),
// a person decides about exactly that plan (DecideWrite), and the app's runner
// carries it out once (RunWrite). Which tool a runner uses and where a person
// decides is not known here. An app without a runner can ask for nothing.
//
// None of these take the Service's lock: a runner may need minutes, and what
// decides (the state, the dates, the app on and not paused, the prints) is read
// by the store in the very write that acts on it.

// Audit actions of a write request. The detail starts with the request's id.
const (
	ActionWriteAsked    = "app_write_asked"
	ActionWriteApproved = "app_write_approved"
	ActionWriteRefused  = "app_write_refused" // the person said no
	ActionWriteUsed     = "app_write_used"    // the power was given to the runner
	ActionWriteVoid     = "app_write_void"
	ActionWriteEnded    = "app_write_ended" // approved, and not used within its day
)

var (
	ErrNoRunner = errors.New("this app cannot change anything: nothing is set up to carry changes out")
	// ErrNoPlace: nobody can decide there, or this project does not let them.
	ErrNoPlace      = errors.New("a decision made there does not count")
	ErrNoWrite      = errors.New("there is no such request for a change")
	ErrWriteOff     = errors.New("the app is off or paused, so it cannot change anything")
	ErrWriteDecided = errors.New("this request is not waiting for a decision any more")
	ErrSlipOver     = errors.New("this right to make a change is over")
	// ErrNotRedeemed: a runner ended without an error and without the power to
	// change anything, so nothing it says it did can be true.
	ErrNotRedeemed = errors.New("the change was not made: its runner never asked for the power to make it")
)

// writeErr gives a store error the words of this package.
func writeErr(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrNoWrite
	case errors.Is(err, store.ErrNotRunnable):
		return ErrWriteOff
	case errors.Is(err, store.ErrRequestChanged):
		return ErrWriteDecided
	}
	return err
}

// writeCore is what the write requests of a Service share.
type writeCore struct {
	mu      sync.Mutex
	runners map[string]permission.Runner // by app
	places  map[string]permission.Place  // by name
	mint    *permission.Mint             // never handed out: it makes the grants

	// rows is held while audit rows of closed and used requests are written, so
	// that no row is written twice. It comes after the Service's lock and before
	// a write of the store.
	rows sync.Mutex
}

func newWriteCore() writeCore {
	return writeCore{runners: map[string]permission.Runner{}, places: map[string]permission.Place{}, mint: permission.NewMint()}
}

// RegisterRunner sets who carries out the changes of an app. It is called while
// CuliBox starts; a second runner for the same app is a mistake in the code and
// panics, so that none silently takes the place of another.
func (s *Service) RegisterRunner(app string, r permission.Runner) {
	c := &s.writes
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, taken := c.runners[app]; taken || app == "" || r == nil {
		panic("apps: no app, no runner, or a second one for the app " + app)
	}
	c.runners[app] = r
}

// RegisterPlace adds a place where a person can decide, under its own name. As
// with RegisterRunner, a name that is taken panics.
func (s *Service) RegisterPlace(p permission.Place) {
	c, name := &s.writes, p.Name()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, taken := c.places[name]; taken || name == "" {
		panic("apps: a place of approval without a name, or a second one called " + name)
	}
	c.places[name] = p
}

func (s *Service) runner(app string) (permission.Runner, error) {
	c := &s.writes
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.runners[app]; ok {
		return r, nil
	}
	return nil, ErrNoRunner
}

// place is the registered place with this name, if a decision made there
// counts. Until a project can choose its place, only CuliBox's own page does.
func (s *Service) place(name string) (permission.Place, error) {
	c := &s.writes
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.places[name]; ok && name == permission.PlaceCuliBox {
		return p, nil
	}
	return nil, ErrNoPlace
}

// forRunner is r as a runner gets it: without the prints, which it must work
// out itself from what it is about to do.
func forRunner(r permission.Request) permission.Request {
	b := *r.Bound
	b.Prints = permission.Fingerprints{}
	r.Bound = &b
	return r
}

func (s *Service) recordWrite(action string, r permission.Request, actor, more string) error {
	return s.record(action, r.Project, r.App, actor, "request "+r.ID+" · "+more)
}

// AskWrite asks for one change of an app: its runner works out what change b
// would do, and that plan then waits for a decision. b says which change it is;
// prints in it are ignored, they come from the runner. The runner's proposal
// must be for that same change, and the prints of its summary and its power must
// be of the summary and the power it proposes.
//
// The summary itself is not kept yet, only its print. The first app that asks
// for writes keeps it with the screen that shows it; the column extra of the
// record has the room.
func (s *Service) AskWrite(ctx context.Context, instanceID, task, reason string, b permission.Binding) (permission.Request, error) {
	none := permission.Request{}
	in, err := s.cfg.Store.GetInstance(instanceID)
	if errors.Is(err, store.ErrNotFound) {
		return none, ErrNoInstance
	}
	if err != nil {
		return none, err
	}
	run, err := s.runner(in.App)
	if err != nil {
		return none, err
	}
	if !in.Enabled || in.Paused != "" {
		return none, ErrWriteOff
	}
	if err := b.Named(); err != nil {
		return none, err
	}
	id, err := permission.NewID()
	if err != nil {
		return none, err
	}
	r := permission.Request{ID: id, Project: in.Project, App: in.App, InstanceID: in.ID, Task: task, Reason: reason,
		Mode: permission.SingleUse, State: permission.Waiting, NeedsHash: in.NeedsHash, Bound: &b}
	p, err := run.Propose(ctx, forRunner(r))
	if err != nil {
		return none, fmt.Errorf("apps: %s could not plan the change: %w", run.Name(), err)
	}
	if err := b.SameChange(p.Bound); err != nil {
		return none, err
	}
	key, err := writeKey(s.cfg.DataDir)
	if err != nil {
		return none, err
	}
	summary, err := printWith(key, id, permission.PrintSummary, []byte(p.Summary))
	if err != nil {
		return none, err
	}
	if p.Bound.Prints.Summary != summary {
		return none, fmt.Errorf("%w: the summary is not the one its print is of", permission.ErrBadBinding)
	}
	r.Power, r.Bound = p.Power, &p.Bound
	err = s.cfg.Store.InsertWrite(key, r, func() error {
		return s.recordWrite(ActionWriteAsked, r, systemActor, "commit "+b.Commit+" · planned by "+run.Name()+" · "+task)
	})
	if errors.Is(err, store.ErrNotFound) { // turned off and deleted meanwhile
		return none, ErrNoInstance
	}
	if err != nil {
		return none, writeErr(err)
	}
	return s.cfg.Store.GetRequest(id)
}

// DecideWrite takes a person's decision. place is the word of the caller, and
// nothing here can prove it: only the code of a place, which knows who the person
// is, may call this, and never a runner or an app. The first runner brings a test
// that reads the source and names the callers that are allowed.
//
// A yes lets the change be made once, within a day of it. A no needs only a
// place that counts and a name: it refuses a request that waits and voids one
// that is approved and not used, whatever else it says.
func (s *Service) DecideWrite(place string, d permission.Decision) error {
	p, err := s.place(place)
	if err != nil {
		return err
	}
	if strings.TrimSpace(d.By) == "" {
		return fmt.Errorf("%w: it does not say who decided", permission.ErrBadDecision)
	}
	if !d.Approve {
		return s.refuseWrite(place, d)
	}
	r, err := s.cfg.Store.GetRequest(d.RequestID)
	if err != nil {
		return writeErr(err)
	}
	if r.Mode != permission.SingleUse {
		return ErrNoWrite
	}
	if r.State != permission.Waiting {
		return ErrWriteDecided
	}
	// r is a copy: the store reads the request again and compares d with that.
	if err := p.Check(d, r); err != nil {
		return fmt.Errorf("%s does not accept this decision: %w", place, err)
	}
	key, err := writeKey(s.cfg.DataDir)
	if err != nil {
		return err
	}
	_, err = s.cfg.Store.ApproveWrite(key, d, place, func(r permission.Request) error {
		return s.recordWrite(ActionWriteApproved, r, d.By, "commit "+r.Bound.Commit+" · in "+place+" · once, within a day")
	})
	return writeErr(err)
}

func (s *Service) refuseWrite(place string, d permission.Decision) error {
	closed, err := s.cfg.Store.RefuseWrite(d.RequestID, d.By, "a no in "+place)
	if err != nil {
		return writeErr(err)
	}
	if !closed {
		return ErrWriteDecided
	}
	return s.tellWrites()
}

// RunWrite has the app's runner carry out an approved change. It returns when
// the runner does. An error does not say that nothing changed: once the runner
// had the power, the request is used, also when the change failed half way.
//
// It does not ask who starts the change and does not record it: the audit rows
// name who approved it. A caller with a person at the button writes that row.
func (s *Service) RunWrite(ctx context.Context, requestID string) error {
	key, err := writeKey(s.cfg.DataDir)
	if err != nil {
		return err
	}
	r, err := s.cfg.Store.WriteReady(key, requestID)
	if err != nil {
		return s.closedErr(r, err)
	}
	run, err := s.runner(r.App)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	sl := &slip{s: s, id: r.ID, run: ctx, cancel: cancel}
	defer sl.end() // also when the runner panics
	if err := run.Apply(ctx, forRunner(r), sl); err != nil {
		return fmt.Errorf("apps: %s did not finish the change: %w", run.Name(), err)
	}
	if !sl.end() {
		return ErrNotRedeemed
	}
	return nil
}

// closedErr is the words for err, with the audit row of r when the store closed
// it for that reason.
func (s *Service) closedErr(r permission.Request, err error) error {
	err = writeErr(err)
	if r.State == permission.Void || r.State == permission.Ended {
		return errors.Join(err, s.tellWrites())
	}
	return err
}

// slip is the permission.Slip of one RunWrite.
type slip struct {
	s  *Service
	id string
	// run is the context of this RunWrite. It ends with the Apply or when the
	// caller cancels, and the slip and its grant end with it, whatever context
	// the runner has.
	run    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	over, used bool
}

// end makes the slip and its grant worthless and reports whether it was used.
func (p *slip) end() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.over = true
	p.cancel()
	return p.used
}

func (p *slip) Redeem(ctx context.Context, live permission.Fingerprints) (permission.WriteGrant, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	none := permission.WriteGrant{}
	if p.over {
		return none, ErrSlipOver
	}
	if err := cmp.Or(p.run.Err(), ctx.Err()); err != nil {
		return none, err
	}
	key, err := writeKey(p.s.cfg.DataDir)
	if err != nil {
		return none, err
	}
	r, err := p.redeem(key, live)
	if err != nil {
		return none, p.s.closedErr(r, err)
	}
	p.used = true
	return p.s.writes.mint.Grant(p.run, r.ID, r.Power), nil
}

// redeem is RedeemWrite with its audit row, and the note that the row is there.
func (p *slip) redeem(key []byte, live permission.Fingerprints) (permission.Request, error) {
	p.s.writes.rows.Lock()
	defer p.s.writes.rows.Unlock()
	st := p.s.cfg.Store
	r, err := st.RedeemWrite(key, p.id, live, func(r permission.Request) error {
		return p.s.recordWrite(ActionWriteUsed, r, systemActor, usedDetail(r))
	})
	if err == nil {
		if err := st.WriteRecorded(r.ID); err != nil { // the row is there, and comes once more
			log.Printf("apps: the audit row of request %s is not noted: %v", r.ID, err)
		}
	}
	return r, err
}

// VoidWrite takes back a request that waits or is approved and not used; why is
// for the audit row. One that is closed already is left alone, and one that was
// used gives permission.ErrUsed: that change was let go.
func (s *Service) VoidWrite(requestID, why string) error {
	if closed, err := s.cfg.Store.VoidWrite(requestID, systemActor, why); err != nil || !closed {
		return writeErr(err)
	}
	return s.tellWrites()
}

// endWrite ends an approved request that nobody used in its time.
func (s *Service) endWrite(requestID string) error {
	closed, err := s.cfg.Store.EndWrite(requestID, "approved, and not used in time")
	if errors.Is(err, permission.ErrUsed) || (err == nil && !closed) {
		return nil // it was used or closed since the caller looked
	}
	if err != nil {
		return err
	}
	return s.tellWrites()
}

var closedActions = map[permission.State]string{
	permission.Refused: ActionWriteRefused,
	permission.Void:    ActionWriteVoid,
	permission.Ended:   ActionWriteEnded,
	permission.Used:    ActionWriteUsed,
}

// tellWrites writes the audit rows of all requests that were closed and have
// none yet: by the press that calls it, or because their app was turned off,
// paused, confirmed for something else or lost its approval. The store closed
// them whatever happens here; a row that cannot be written is told, and tried
// again the next time. A used request is among them only when CuliBox stopped,
// or the store failed, right after it let the change go.
func (s *Service) tellWrites() error {
	s.writes.rows.Lock()
	defer s.writes.rows.Unlock()
	list, err := s.cfg.Store.UnrecordedWrites()
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range list {
		action, more := closedActions[v.State], v.Why
		if v.State == permission.Used {
			more = "recorded again after a stop, the change was let go once"
			if r, err := s.cfg.Store.GetRequest(v.ID); err == nil && r.Bound != nil {
				more = usedDetail(r) + " · " + more
			}
		}
		if err := s.recordWrite(action, v.Request, cmp.Or(v.Actor, systemActor), more); err != nil {
			log.Printf("apps: %s of request %s has no audit row: %v", action, v.ID, err)
			errs = append(errs, fmt.Errorf("the request %s is %s, but the audit row could not be written: %w", v.ID, v.State, err))
			continue
		}
		errs = append(errs, s.cfg.Store.WriteRecorded(v.ID))
	}
	return errors.Join(errs...)
}

func usedDetail(r permission.Request) string {
	return "commit " + r.Bound.Commit + " · approved by " + r.ApprovedBy
}

// Printer makes the prints of requests with the key. A runner or a place gets
// this function and never the Service, which can decide and carry out.
func (s *Service) Printer() permission.Printer {
	dir := s.cfg.DataDir
	return func(requestID, kind string, content []byte) (string, error) {
		key, err := writeKey(dir)
		if err != nil {
			return "", err
		}
		return printWith(key, requestID, kind, content)
	}
}

func printWith(key []byte, requestID, kind string, content []byte) (string, error) {
	p := permission.Print(key, requestID, kind, content)
	if p == "" {
		return "", fmt.Errorf("%w: there is no %s to make a print of", permission.ErrBadBinding, kind)
	}
	return p, nil
}

// writeKeyFile is the key of the prints, in the data folder. No backup has it
// (the backup copies only the files it names). Without it the requests that are
// open match nothing any more and have to be asked again.
const writeKeyFile = "permission.key"

// writeKey reads the key, and makes it when there is none. A file that is not
// what CuliBox puts there is refused and never replaced: somebody else may know
// or have chosen what is in it.
func writeKey(dataDir string) ([]byte, error) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, fmt.Errorf("apps: the key %s: %w", writeKeyFile, err)
	}
	defer root.Close()
	key, err := readWriteKey(root)
	if errors.Is(err, fs.ErrNotExist) {
		if err = makeWriteKey(root); err == nil {
			key, err = readWriteKey(root)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("apps: the key %s in the data folder is not used (move it aside and CuliBox makes a new one; changes that were asked for then have to be asked again): %w", writeKeyFile, err)
	}
	return key, nil
}

func readWriteKey(root *os.Root) ([]byte, error) {
	was, err := root.Lstat(writeKeyFile)
	if err != nil {
		return nil, err
	}
	if !was.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file (a link is refused)")
	}
	// A pipe or a link put there after the Lstat must not block or be followed.
	f, err := root.OpenFile(writeKeyFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(was, fi) {
		return nil, errors.New("it changed while it was opened")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return nil, errors.New("it belongs to another user")
	}
	if p := fi.Mode().Perm(); p&0o077 != 0 {
		return nil, fmt.Errorf("its mode %04o lets other users in", p)
	}
	key, err := io.ReadAll(io.LimitReader(f, permission.PrintKeyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(key) != permission.PrintKeyBytes {
		return nil, fmt.Errorf("it does not hold %d bytes", permission.PrintKeyBytes)
	}
	return key, nil
}

// makeWriteKey writes a whole key under a name of its own and links it to its
// place. The link fails when there is a key already, so of two starts at once
// one wins, both read that one, and nobody sees half a key.
func makeWriteKey(root *os.Root) error {
	b := make([]byte, permission.PrintKeyBytes+8)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	key, name := b[:permission.PrintKeyBytes], writeKeyFile+".new"+hex.EncodeToString(b[permission.PrintKeyBytes:])
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(name) //nolint:errcheck // a file that stays is as private as the key
	_, err = f.Write(key)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := root.Link(name, writeKeyFile); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}
