package permission

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A write request is good for one plan, once. The core asks a runner what the
// change would do (Propose), a person says yes to exactly that at a place of
// approval, and the runner carries it out (Apply): it works out again what it
// is about to do, and the slip gives the write power only when that is still
// what was approved.
//
// Runners and places are written later and know one tool or one channel each.
// What the core needs from them is only what this file names.

// WriteHours is how long an approved write may wait before it is carried out.
const WriteHours = 24

// WriteEnd is when a write approved at start ends.
func WriteEnd(start time.Time) time.Time { return start.Add(WriteHours * time.Hour) }

// PlaceCuliBox is the name of CuliBox's own page as a place of approval.
const PlaceCuliBox = "culibox"

// Why a write request is refused, beside the reasons a reusable one has.
var (
	ErrUsed        = errors.New("the approval was used; it is good for one change, once")
	ErrOtherPlan   = errors.New("what would be changed now is not what was asked for or approved")
	ErrBadBinding  = errors.New("it is not known exactly which change this is")
	ErrBadDecision = errors.New("this decision cannot count")
)

// Proposal is what a runner would do for a request: the power it needs, the
// change it planned with the prints of it, and the words for the person. The
// core checks two of the prints: Summary is of Proposal.Summary, and Policy is
// of PolicyContent(Power), so nobody approves another power than the one given.
type Proposal struct {
	Power   Power
	Bound   Binding
	Summary string
}

// Decision is what a person decided, as the place where they did brings it.
// Prints and Commit are of what they were shown. The place itself is not in
// it. At is the person's own time there, never ahead of the clock of this
// machine: a place whose clock runs ahead must not pass on such a time, since a
// decision from the future is refused. A no needs only RequestID and By.
type Decision struct {
	RequestID string
	Approve   bool
	By        string
	At        time.Time
	Prints    Fingerprints
	Commit    string
}

// Slip is the right to carry out one approved request. Redeem compares the
// prints of what is about to be done with the approved ones, marks the request
// used and only then gives the grant. It works once, and only during the Apply
// it was handed to; the grant ends with that Apply too, or as soon as the run is
// cancelled.
//
// Used says that the power was given. It does not say whether the change was
// finished, or made at all.
type Slip interface {
	Redeem(ctx context.Context, live Fingerprints) (WriteGrant, error)
}

// Printer makes the prints of a request (Print) with the core's key. It is all a
// runner or a place gets of the core: neither the key nor the service.
type Printer func(requestID, kind string, content []byte) (string, error)

// Runner carries out changes with one tool. The request it gets never has the
// approved prints: a runner works out its own, from what it is about to do and
// not from what it proposed.
type Runner interface {
	Name() string
	// Propose works out what the change would do. It changes nothing.
	Propose(ctx context.Context, r Request) (Proposal, error)
	// Apply carries the change out, with the power s gives and no other. Right
	// before Redeem it checks that the change is still at the commit of r: the
	// place was asked when the person decided, which may be a day ago. What it
	// carries out is the very content the prints of Redeem are of (a saved plan,
	// for example), never a plan made again after them.
	Apply(ctx context.Context, r Request, s Slip) error
	// Stop ends the Apply of the request with this id. The core does not call
	// it, also not when the app is turned off: whether a change may be
	// interrupted half way is for the first app that makes one to decide.
	Stop(ctx context.Context, id string) error
}

// Place is where a person decides. Check says whether a yes of theirs may count
// for r: who may decide there, and whatever else that place knows. It is asked
// once, when the decision arrives, and not again before the change is made.
//
// It is not asked about a no, which always counts: a place brings one only from
// somebody who may decide there.
type Place interface {
	Name() string
	Check(d Decision, r Request) error
}

// The kinds of a request's prints.
const PrintPlan, PrintSummary, PrintPolicy = "plan", "summary", "policy"

// PrintKeyBytes is the length of the key of Print.
const PrintKeyBytes = 32

// Print is the print of one part (kind) of a request: a keyed hash, 64 hex,
// since a plan can hold secrets and a plain hash of a short one can be guessed.
// Kind and request are in it, so a print is good for nothing else. With a key
// of another length, or with nothing to print, it is "", which no request
// accepts: two things that could not be read must not look the same.
func Print(key []byte, requestID, kind string, content []byte) string {
	if len(key) != PrintKeyBytes || requestID == "" || kind == "" || len(content) == 0 {
		return ""
	}
	h := hmac.New(sha256.New, key)
	// Each part goes in after its length, so that no byte can move from one
	// part to the next.
	for _, part := range [][]byte{[]byte("culibox.print/1"), []byte(kind), []byte(requestID), content} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PolicyContent is what the policy's print is of: all of the power, with the
// regions, which Digest leaves out. So each region goes in with the digest of
// what may be done there; one digest and a list of regions would not say which
// action belongs to which. The order in p does not matter.
func PolicyContent(p Power) []byte {
	in := map[string][]Target{}
	for _, t := range p.Targets {
		in[t.Region] = append(in[t.Region], t)
	}
	out := []byte(p.Digest())
	for _, region := range slices.Sorted(maps.Keys(in)) {
		out = strconv.AppendQuote(append(out, '\n'), region)
		out = append(append(out, ' '), Power{Targets: in[region]}.Digest()...)
	}
	return out
}

// PowerPrinted is nil when the power of r is the one its policy's print is of.
func (r Request) PowerPrinted(key []byte) error {
	if r.Bound == nil || !isPrint(r.Bound.Prints.Policy) {
		return fmt.Errorf("%w: the print of its power is missing or malformed", ErrBadBinding)
	}
	if !hmac.Equal([]byte(r.Bound.Prints.Policy), []byte(Print(key, r.ID, PrintPolicy, PolicyContent(r.Power)))) {
		return fmt.Errorf("%w: its power is not the one the policy's print is of", ErrOtherPlan)
	}
	return nil
}

// Valid reports whether every print is one that Print makes.
func (f Fingerprints) Valid() bool {
	return isPrint(f.Plan) && isPrint(f.Summary) && isPrint(f.Policy)
}

func isPrint(s string) bool {
	return len(s) == 2*sha256.Size && strings.Trim(s, "0123456789abcdef") == ""
}

// Matches is nil when live are the prints b was approved with. Prints that are
// none (empty, malformed) match nothing, also not each other.
func (b Binding) Matches(live Fingerprints) error {
	if !b.Prints.Valid() || !live.Valid() {
		return fmt.Errorf("%w: a print is missing or malformed", ErrBadBinding)
	}
	for _, p := range []struct{ name, approved, live string }{
		{"plan", b.Prints.Plan, live.Plan},
		{"summary", b.Prints.Summary, live.Summary},
		{"policy", b.Prints.Policy, live.Policy},
	} {
		if !hmac.Equal([]byte(p.approved), []byte(p.live)) {
			return fmt.Errorf("%w: the %s is another one", ErrOtherPlan, p.name)
		}
	}
	return nil
}

// Named is nil when b says which change it is. A repository, a change id and a
// stack are optional: not every tool or project has them.
func (b Binding) Named() error {
	if strings.TrimSpace(b.Commit) == "" {
		return fmt.Errorf("%w: no commit is named", ErrBadBinding)
	}
	return nil
}

// SameChange is nil when b and other name the same change. The prints are not
// compared (Matches).
func (b Binding) SameChange(other Binding) error {
	if err := errors.Join(b.Named(), other.Named()); err != nil {
		return err
	}
	for _, p := range []struct{ name, one, two string }{
		{"repository", b.Repo, other.Repo},
		{"change", b.Change, other.Change},
		{"commit", b.Commit, other.Commit},
		{"stack", b.Stack, other.Stack},
	} {
		if p.one != p.two {
			return fmt.Errorf("%w: the %s is another one", ErrOtherPlan, p.name)
		}
	}
	return nil
}

// Fits is nil when d is the yes of a named person to exactly r, given after r
// was asked and not after now. It does not look at the state of r.
func (d Decision) Fits(r Request, now time.Time) error {
	switch {
	case !d.Approve:
		return fmt.Errorf("%w: it is a no", ErrBadDecision)
	case r.Bound == nil:
		return fmt.Errorf("%w: the request is bound to nothing", ErrBadBinding)
	case d.RequestID != r.ID:
		return fmt.Errorf("%w: the decision is for another request", ErrOtherPlan)
	case strings.TrimSpace(d.By) == "":
		return fmt.Errorf("%w: it does not say who decided", ErrBadDecision)
	case d.At.IsZero(), d.At.Before(r.CreatedAt):
		return fmt.Errorf("%w: it is older than the request", ErrBadDecision)
	case d.At.After(now):
		return fmt.Errorf("%w: it is dated in the future", ErrBadDecision)
	}
	shown := *r.Bound
	shown.Commit = d.Commit
	if err := r.Bound.SameChange(shown); err != nil {
		return err
	}
	return r.Bound.Matches(d.Prints)
}

// Redeemable is nil when a single-use request may be carried out now: approved
// by somebody somewhere, bound to one change, and inside its one day. A
// reusable request is never redeemable, as a single-use one is never Usable.
func (r Request) Redeemable(now time.Time) error {
	if r.Mode != SingleUse {
		return ErrNotApproved
	}
	switch r.State {
	case Used:
		return ErrUsed
	case Ended:
		return ErrEnded
	case Approved:
	default:
		return ErrNotApproved
	}
	switch {
	case r.Term != "", r.Bound == nil, r.Power.Format == "", r.ApprovedBy == "", r.ApprovedWhere == "":
		return ErrNotApproved
	case r.StartsAt.IsZero(), r.EndsAt.IsZero(), r.EndsAt.After(WriteEnd(r.StartsAt)):
		return ErrNotApproved
	case now.Before(r.StartsAt):
		return ErrNotYet
	case !now.Before(r.EndsAt):
		return ErrEnded
	}
	return r.Bound.Named()
}

// WriteGrant is write power that was given: the only thing a call that makes a
// write credential accepts. Nothing can be read from it; the mint that made it
// opens it, as long as the run it was made for goes on.
type WriteGrant struct {
	mint      *Mint
	run       context.Context // not for passing on: its end is the end of the grant and of every copy
	requestID string
	power     Power
}

// Mint makes grants and tells its own from any other. The core keeps its mint
// to itself, so a runner cannot make a grant without redeeming its slip.
type Mint struct{ _ byte } // not empty: two empty ones could share an address

// NewMint is a mint no other one shares grants with.
func NewMint() *Mint { return new(Mint) }

// Grant is the power of the request with this id, until run ends.
func (m *Mint) Grant(run context.Context, requestID string, p Power) WriteGrant {
	return WriteGrant{mint: m, run: run, requestID: requestID, power: p}
}

// Open gives what g grants, and ok false for a grant this mint did not make or
// whose run is over. Whoever makes a credential asks it each time, and gives the
// credential an end of its own: one that is out cannot be called back.
func (m *Mint) Open(g WriteGrant) (requestID string, p Power, ok bool) {
	if m == nil || g.mint != m || g.run.Err() != nil {
		return "", Power{}, false
	}
	return g.requestID, g.power, true
}
