// Package permission holds the request record every CuliBox app gets its power
// through, and the rules that say whether a record allows something now.
//
// It knows no cloud and no tool: a provider's own words (an account, an
// identity, an action) are compared, never understood. What a provider or an
// app adds lives outside, so the package imports only the standard library.
//
// Every rule fails closed: a case it does not name is no approval.
package permission

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Mode says how often one approval may be used.
type Mode string

const (
	Reusable  Mode = "reusable"   // reads: until it ends
	SingleUse Mode = "single_use" // writes: one plan, once
)

// State is where a request is in its life.
type State string

const (
	Trial    State = "trial"    // reusable only: it may run trials and nothing else
	Waiting  State = "waiting"  // single use only: asked, not decided
	Approved State = "approved" // allowed, inside its dates
	Used     State = "used"     // single use only: its one use is spent
	Void     State = "void"     // what was approved is no longer what is asked
	Ended    State = "ended"    // its end date passed, or a newer approval replaced it
	Stopped  State = "stopped"  // the person ended it
	Refused  State = "refused"  // the person said no
)

// Narrowing says how a credential is limited to what its request names.
type Narrowing string

const (
	PerTask     Narrowing = "per_task"     // limited when it is made, to the actions of the task
	PremadeRole Narrowing = "premade_role" // the identity itself allows only those actions
	NotNarrowed Narrowing = "not_narrowed" // it can do all its identity can do
)

// Term is how long the person lets an approval last.
type Term string

const (
	Term90Days       Term = "90d"
	TermUntilStopped Term = "until_stopped"
)

// ProviderAWS is the Target.Provider of an AWS connection.
const ProviderAWS = "aws"

// ReadFormat is the Power.Format of what a reading app may do.
const ReadFormat = "culibox.read/1"

// ReadApprovalDays is how long a Term90Days approval lasts; from RenewDays
// before its end it can be renewed.
const ReadApprovalDays, RenewDays = 90, 14

// Why a request cannot be used now.
var (
	ErrEnded       = errors.New("the approval ended")
	ErrNotYet      = errors.New("the approval starts in the future")
	ErrNotApproved = errors.New("there is no approval for this")
	ErrTrialOnly   = errors.New("only a trial run is allowed until the trial is approved")
	ErrOtherPower  = errors.New("the approval is for something else")
)

// Target is one place a credential reaches. Account and Identity are the
// provider's own words. AWS: the account id, and the role ARN (for an
// sso_direct connection "AWSReservedSSO_<permission set>").
type Target struct {
	Provider   string    `json:"provider"`
	Connection string    `json:"connection"`
	Account    string    `json:"account"`
	Identity   string    `json:"identity"`
	Region     string    `json:"region,omitempty"` // shown, never compared
	NarrowedBy Narrowing `json:"narrowed_by"`
	Actions    []string  `json:"actions,omitempty"`
}

// PaidAPI is an API that costs money for each request, and its limits.
type PaidAPI struct {
	Name           string  `json:"name"`
	USDPerRequest  float64 `json:"usd_per_request"`
	PerMonthUSD    float64 `json:"per_month_usd"`
	PerRunRequests int     `json:"per_run_requests"`
}

// Power is all a request allows. Body holds what only the format understands;
// here it is compared as a whole.
type Power struct {
	Format   string          `json:"format"`
	Targets  []Target        `json:"targets,omitempty"`
	Hosts    []string        `json:"hosts,omitempty"` // exact names and *.suffix patterns
	PaidAPIs []PaidAPI       `json:"paid_apis,omitempty"`
	Body     json.RawMessage `json:"body,omitempty"`
}

// Fingerprints are the keyed hashes of what a single-use request is bound to,
// each 64 hex.
type Fingerprints struct {
	Plan    string `json:"plan"`
	Summary string `json:"summary"`
	Policy  string `json:"policy"`
}

// Binding is the one change a single-use request is for.
type Binding struct {
	Repo   string       `json:"repo,omitempty"`
	Change string       `json:"change,omitempty"`
	Commit string       `json:"commit"`
	Stack  string       `json:"stack,omitempty"`
	Prints Fingerprints `json:"prints"`
}

// Request is one record: who asks, for what power, and what was decided.
type Request struct {
	ID, Project, App, InstanceID, Task, Reason string

	Mode      Mode
	Power     Power
	NeedsHash string   // the needs the person was shown
	TrialRun  string   // the trial run the approval rests on
	Bound     *Binding // single use only
	Term      Term
	State     State

	ApprovedBy, ApprovedWhere string

	// EndsAt zero: until stopped, and only when Term says so.
	CreatedAt, ApprovedAt, StartsAt, EndsAt, UsedAt time.Time
}

// Covers reports whether approved allows all of live; why names the first
// thing it does not. Asking for less is covered. Another account, identity or
// way of narrowing is not, in either direction: those are other approvals.
func Covers(approved, live Power) (ok bool, why string) {
	if approved.Format == "" || live.Format == "" {
		return false, "the format of the approval is not known"
	}
	if approved.Format != live.Format {
		return false, fmt.Sprintf("the approval has the format %q, not %q", approved.Format, live.Format)
	}
	for _, t := range live.Targets {
		if ok, why := approved.CoversTarget(t); !ok {
			return false, why
		}
	}
	for _, h := range live.Hosts {
		if !slices.ContainsFunc(approved.Hosts, func(a string) bool { return hostCovers(a, h) }) {
			return false, fmt.Sprintf("the approval does not name the host %q", h)
		}
	}
	if ok, why := paidCovers(approved.PaidAPIs, live.PaidAPIs); !ok {
		return false, why
	}
	ab, aok := canonicalBody(approved.Body)
	lb, lok := canonicalBody(live.Body)
	if !aok || !lok || ab != lb {
		return false, "the details of the request are not the approved ones"
	}
	return true, ""
}

// CoversTarget reports whether p allows a credential for t: the same provider,
// connection, account, identity and narrowing, and no action p does not name.
// An account or identity that is not known, and a credential that names no
// action, are never covered. The region is not compared.
func (p Power) CoversTarget(t Target) (ok bool, why string) {
	switch {
	case t.Provider == "":
		return false, "the provider is not known"
	case t.Connection == "":
		return false, "the connection is not known"
	case t.Account == "":
		return false, fmt.Sprintf("the account of the connection %q is not known", t.Connection)
	case t.Identity == "":
		return false, fmt.Sprintf("the identity of the connection %q is not known", t.Connection)
	case !t.NarrowedBy.known():
		return false, fmt.Sprintf("it is not known how the connection %q is narrowed", t.Connection)
	case len(t.Actions) == 0:
		return false, fmt.Sprintf("no action is named for the connection %q", t.Connection)
	}
	var approved []string
	found := false
	why = fmt.Sprintf("the approval does not name the connection %q", t.Connection)
	for _, a := range p.Targets {
		switch {
		case a.Connection != t.Connection:
		case a.Provider != t.Provider:
			why = fmt.Sprintf("the connection %q has the provider %q, which the approval does not name", t.Connection, t.Provider)
		case a.Account != t.Account:
			why = fmt.Sprintf("the connection %q has another account than the approved one", t.Connection)
		case a.Identity != t.Identity:
			why = fmt.Sprintf("the connection %q has another identity than the approved one", t.Connection)
		case a.NarrowedBy != t.NarrowedBy:
			why = fmt.Sprintf("the connection %q is narrowed in another way than the approved one", t.Connection)
		default:
			found = true
			approved = append(approved, foldAll(a.Actions)...)
		}
	}
	if !found {
		return false, why
	}
	for _, a := range t.Actions {
		if !slices.Contains(approved, fold(a)) {
			return false, fmt.Sprintf("the approval does not name the action %q on the connection %q", a, t.Connection)
		}
	}
	return true, ""
}

func (n Narrowing) known() bool { return n == PerTask || n == PremadeRole || n == NotNarrowed }

// hostCovers reports whether the approved entry admits host. An entry admits
// itself, and *.suffix admits every name and narrower pattern below suffix,
// but not suffix itself.
func hostCovers(approved, host string) bool {
	if approved == host {
		return true
	}
	suffix, wild := strings.CutPrefix(approved, "*.")
	return wild && suffix != "" && strings.HasSuffix(strings.TrimPrefix(host, "*."), "."+suffix)
}

// paidCovers matches every live paid API with an approved one of its own, so
// one approved limit is never counted twice. Both sides go in one fixed order,
// smallest first: the same list always matches itself.
func paidCovers(approved, live []PaidAPI) (bool, string) {
	left := sortedPaid(approved)
	for _, l := range sortedPaid(live) {
		why := fmt.Sprintf("the approval does not name the paid API %q", l.Name)
		at := slices.IndexFunc(left, func(a PaidAPI) bool {
			// Written as "not at most", so that a value that is no number refuses.
			switch {
			case a.Name != l.Name:
				return false
			case !(l.USDPerRequest <= a.USDPerRequest):
				why = fmt.Sprintf("the price of the paid API %q is higher than approved", l.Name)
			case !(l.PerRunRequests <= a.PerRunRequests):
				why = fmt.Sprintf("the paid API %q may make more requests in a run than approved", l.Name)
			case !(l.PerMonthUSD <= a.PerMonthUSD):
				why = fmt.Sprintf("the limit for a month of the paid API %q is higher than approved", l.Name)
			default:
				return true
			}
			return false
		})
		if at < 0 {
			return false, why
		}
		left = slices.Delete(left, at, at+1)
	}
	return true, ""
}

func sortedPaid(in []PaidAPI) []PaidAPI {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b PaidAPI) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.USDPerRequest, b.USDPerRequest),
			cmp.Compare(a.PerRunRequests, b.PerRunRequests), cmp.Compare(a.PerMonthUSD, b.PerMonthUSD))
	})
	return out
}

// canonicalBody is b without the spacing that JSON does not count; no body and
// null are the same. ok is false for text that is not JSON.
func canonicalBody(b json.RawMessage) (body string, ok bool) {
	if len(b) == 0 {
		return "null", true
	}
	out, err := json.Marshal(b)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// fold makes the spelling of an action comparable. ASCII only: a letter from
// another alphabet must not become the one it looks like. Byte by byte, so that
// text that is not UTF-8 keeps its own bytes.
func fold(action string) string {
	b := []byte(action)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func foldAll(actions []string) []string {
	out := make([]string, len(actions))
	for i, a := range actions {
		out[i] = fold(a)
	}
	return out
}

// Digest names the power: 64 hex, the same for the same power in any order,
// another one when anything Covers compares differs. The region is not in it.
// Text goes in quoted: JSON writes every byte that is not UTF-8 as the same
// character, and two values would share a digest.
func (p Power) Digest() string {
	type target struct {
		Provider, Connection, Account, Identity, NarrowedBy string
		Actions                                             []string
	}
	type paid struct{ Name, USDPerRequest, PerMonthUSD, PerRunRequests string }
	doc := struct {
		V, Format string
		Targets   []target
		Hosts     []string
		Paid      []paid
		Body      string
		BadBody   bool
	}{V: "power/1", Format: strconv.Quote(p.Format), Hosts: quoteAll(sortedUnique(p.Hosts))}

	for _, t := range p.Targets {
		n := target{Provider: strconv.Quote(t.Provider), Connection: strconv.Quote(t.Connection), Account: strconv.Quote(t.Account),
			Identity: strconv.Quote(t.Identity), NarrowedBy: strconv.Quote(string(t.NarrowedBy))}
		// Actions of one target written in two parts are one list, as in CoversTarget.
		at := slices.IndexFunc(doc.Targets, func(o target) bool {
			return o.Provider == n.Provider && o.Connection == n.Connection && o.Account == n.Account &&
				o.Identity == n.Identity && o.NarrowedBy == n.NarrowedBy
		})
		if at < 0 {
			at = len(doc.Targets)
			doc.Targets = append(doc.Targets, n)
		}
		doc.Targets[at].Actions = append(doc.Targets[at].Actions, foldAll(t.Actions)...)
	}
	for i := range doc.Targets {
		doc.Targets[i].Actions = quoteAll(sortedUnique(doc.Targets[i].Actions))
	}
	slices.SortFunc(doc.Targets, func(a, b target) int {
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Connection, b.Connection), cmp.Compare(a.Account, b.Account),
			cmp.Compare(a.Identity, b.Identity), cmp.Compare(a.NarrowedBy, b.NarrowedBy))
	})
	for _, a := range sortedPaid(p.PaidAPIs) {
		doc.Paid = append(doc.Paid, paid{strconv.Quote(a.Name), number(a.USDPerRequest), number(a.PerMonthUSD), strconv.Itoa(a.PerRunRequests)})
	}
	body, ok := canonicalBody(p.Body)
	if !ok {
		body, doc.BadBody = string(p.Body), true
	}
	doc.Body = strconv.Quote(body)

	b, err := json.Marshal(doc)
	if err != nil {
		panic("permission: encoding the digest input: " + err.Error()) // strings and bools only: cannot fail
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// number is f as text: JSON has no form for a value that is no number.
func number(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

// quoteAll keeps nil as nil.
func quoteAll(in []string) []string {
	var out []string
	for _, s := range in {
		out = append(out, strconv.Quote(s))
	}
	return out
}

// sortedUnique is nil for an empty list too: JSON writes the two differently.
func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// Usable is nil when a reusable request allows a run now: a trial run (trial)
// in state Trial, any other run in state Approved inside its dates. A
// single-use request is never usable here; it has its own way.
func (r Request) Usable(trial bool, now time.Time) error {
	if r.Mode != Reusable {
		return ErrNotApproved
	}
	if r.State == Ended {
		return ErrEnded
	}
	if r.Term != Term90Days && r.Term != TermUntilStopped {
		return ErrNotApproved
	}
	switch r.State {
	case Trial:
		if !trial {
			return ErrTrialOnly
		}
		return nil
	case Approved:
		switch {
		case trial:
			return ErrNotApproved
		case r.StartsAt.IsZero():
			return ErrNotApproved
		case r.Term == Term90Days && (r.EndsAt.IsZero() || r.EndsAt.After(r.Term.End(r.StartsAt))):
			// An end that got lost must not read as "until stopped", nor a wrong
			// one as a longer approval.
			return ErrNotApproved
		case now.Before(r.StartsAt):
			return ErrNotYet
		case !r.EndsAt.IsZero() && !now.Before(r.EndsAt):
			return ErrEnded
		}
		return nil
	}
	return ErrNotApproved
}

// RenewDue reports whether the dates of r call for a renewal: it ends within
// RenewDays, it ended, or it starts in the future (the clock was wrong when it
// was approved). It reads the dates only; the caller checks the state.
func (r Request) RenewDue(now time.Time) bool {
	if now.Before(r.StartsAt) {
		return true
	}
	return !r.EndsAt.IsZero() && !now.Before(r.EndsAt.UTC().AddDate(0, 0, -RenewDays))
}

// End is when an approval that starts at start ends; zero is no end. A term
// that is not known gives zero too, and Usable refuses such a request. Days are
// counted in UTC: in local time a clock change would move the end, and the same
// start read back in another zone would have another one.
func (t Term) End(start time.Time) time.Time {
	if t == Term90Days {
		return start.UTC().AddDate(0, 0, ReadApprovalDays)
	}
	return time.Time{}
}

// NewID is a fresh request id, 16 hex.
func NewID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("permission: making a request id: %w", err)
	}
	return hex.EncodeToString(b), nil
}
