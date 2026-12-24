package permission

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	writeT0  = time.Unix(1_800_000_000, 0)
	printKey = []byte(strings.Repeat("k", PrintKeyBytes))
)

func writePower() Power {
	return Power{Format: "example.write/1", Body: json.RawMessage(`{"allow":["db:Resize"]}`), Targets: []Target{{Provider: "example",
		Connection: "prod", Account: "a1", Identity: "writer", Region: "north", NarrowedBy: PerTask, Actions: []string{"db:Resize", "db:Read"}}}}
}

func prints(id string) Fingerprints {
	return Fingerprints{Plan: Print(printKey, id, PrintPlan, []byte("x")), Summary: Print(printKey, id, PrintSummary, []byte("x")),
		Policy: Print(printKey, id, PrintPolicy, PolicyContent(writePower()))}
}

// approvedWrite is a write request that can be carried out at writeT0.
func approvedWrite() Request {
	return Request{ID: "r1", Mode: SingleUse, State: Approved, Power: writePower(),
		Bound: &Binding{Commit: "c1", Prints: prints("r1")}, ApprovedBy: "you", ApprovedWhere: "culibox",
		CreatedAt: writeT0, ApprovedAt: writeT0, StartsAt: writeT0, EndsAt: WriteEnd(writeT0)}
}

func TestPrint(t *testing.T) {
	p := Print(printKey, "r1", PrintPlan, []byte("content"))
	if len(p) != 64 || !(Fingerprints{p, p, p}).Valid() {
		t.Fatalf("Print = %q, want 64 hex", p)
	}
	if p != Print(printKey, "r1", PrintPlan, []byte("content")) {
		t.Fatal("the same content has two prints")
	}
	plain := hmac.New(sha256.New, printKey)
	plain.Write([]byte("content"))
	if p == hex.EncodeToString(plain.Sum(nil)) {
		t.Fatal("the kind and the request are not in the print")
	}
	for what, other := range map[string]string{
		"key":           Print([]byte(strings.Repeat("j", PrintKeyBytes)), "r1", PrintPlan, []byte("content")),
		"request":       Print(printKey, "r2", PrintPlan, []byte("content")),
		"kind":          Print(printKey, "r1", PrintPolicy, []byte("content")),
		"content":       Print(printKey, "r1", PrintPlan, []byte("content.")),
		"moved border":  Print(printKey, "r1c", PrintPlan, []byte("ontent")),
		"moved border2": Print(printKey, "r", PrintPlan+"1", []byte("content")),
	} {
		if other == p || other == "" {
			t.Errorf("another %s gives the print %q", what, other)
		}
	}
	for what, none := range map[string]string{
		"no key":     Print(nil, "r1", PrintPlan, []byte("content")),
		"short key":  Print(printKey[1:], "r1", PrintPlan, []byte("content")),
		"no request": Print(printKey, "", PrintPlan, []byte("content")),
		"no kind":    Print(printKey, "r1", "", []byte("content")),
		"no content": Print(printKey, "r1", PrintPlan, nil),
	} {
		if none != "" {
			t.Errorf("%s gives the print %q, want none", what, none)
		}
	}
}

// Prints are compared only when both sides are prints: nothing else is equal to
// itself.
func TestMalformedPrintsNeverMatch(t *testing.T) {
	good := prints("r1")
	if err := (Binding{Commit: "c1", Prints: good}).Matches(good); err != nil {
		t.Fatalf("the approved prints: %v", err)
	}
	for _, bad := range []string{"", "abc", good.Plan[1:], good.Plan + "0", strings.ToUpper(good.Plan[:63]) + "A", strings.Repeat("g", 64), " " + good.Plan[1:]} {
		for i := range 3 {
			p := good
			*[]*string{&p.Plan, &p.Summary, &p.Policy}[i] = bad
			if err := (Binding{Commit: "c1", Prints: p}).Matches(p); !errors.Is(err, ErrBadBinding) {
				t.Errorf("print %d = %q on both sides: %v", i, bad, err)
			}
			if err := (Binding{Commit: "c1", Prints: good}).Matches(p); !errors.Is(err, ErrBadBinding) {
				t.Errorf("print %d = %q now: %v", i, bad, err)
			}
			if err := (Binding{Commit: "c1", Prints: p}).Matches(good); !errors.Is(err, ErrBadBinding) {
				t.Errorf("print %d = %q approved: %v", i, bad, err)
			}
		}
	}
	other := prints("r2")
	for i, name := range []string{"plan", "summary", "policy"} {
		p := good
		*[]*string{&p.Plan, &p.Summary, &p.Policy}[i] = other.Plan
		if err := (Binding{Commit: "c1", Prints: good}).Matches(p); !errors.Is(err, ErrOtherPlan) || !strings.Contains(err.Error(), name) {
			t.Errorf("another %s: %v", name, err)
		}
	}
}

func TestSameChange(t *testing.T) {
	asked := Binding{Repo: "repo", Change: "7", Commit: "c1", Stack: "net"}
	if err := asked.SameChange(Binding{Repo: "repo", Change: "7", Commit: "c1", Stack: "net", Prints: prints("r1")}); err != nil {
		t.Fatalf("the same change with prints: %v", err)
	}
	if err := (Binding{Commit: "c1"}).SameChange(Binding{Commit: "c1"}); err != nil {
		t.Fatalf("a change with no repository: %v", err)
	}
	for what, b := range map[string]Binding{
		"repo":   {Repo: "other", Change: "7", Commit: "c1", Stack: "net"},
		"change": {Repo: "repo", Change: "8", Commit: "c1", Stack: "net"},
		"commit": {Repo: "repo", Change: "7", Commit: "c2", Stack: "net"},
		"stack":  {Repo: "repo", Change: "7", Commit: "c1", Stack: "dns"},
	} {
		if err := asked.SameChange(b); !errors.Is(err, ErrOtherPlan) {
			t.Errorf("another %s: %v", what, err)
		}
	}
	for _, c := range []string{"", " ", "\t\n"} {
		if err := (Binding{Commit: c}).SameChange(Binding{Commit: c}); !errors.Is(err, ErrBadBinding) {
			t.Errorf("commit %q on both sides: %v", c, err)
		}
	}
}

func TestRedeemable(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Request)
		at   time.Time
		want error
	}{
		{"approved", func(*Request) {}, writeT0, nil},
		{"last second", func(*Request) {}, writeT0.Add(24*time.Hour - time.Second), nil},
		{"after a day", func(*Request) {}, writeT0.Add(24 * time.Hour), ErrEnded},
		{"clock set back", func(*Request) {}, writeT0.Add(-time.Second), ErrNotYet},
		{"reusable", func(r *Request) { r.Mode = Reusable }, writeT0, ErrNotApproved},
		{"no mode", func(r *Request) { r.Mode = "" }, writeT0, ErrNotApproved},
		{"with a term", func(r *Request) { r.Term = TermUntilStopped }, writeT0, ErrNotApproved},
		{"no start", func(r *Request) { r.StartsAt = time.Time{} }, writeT0, ErrNotApproved},
		{"no end", func(r *Request) { r.EndsAt = time.Time{} }, writeT0, ErrNotApproved},
		{"longer than a day", func(r *Request) { r.EndsAt = r.EndsAt.Add(time.Second) }, writeT0, ErrNotApproved},
		{"nobody approved", func(r *Request) { r.ApprovedBy = "" }, writeT0, ErrNotApproved},
		{"approved nowhere", func(r *Request) { r.ApprovedWhere = "" }, writeT0, ErrNotApproved},
		{"bound to nothing", func(r *Request) { r.Bound = nil }, writeT0, ErrNotApproved},
		{"no commit", func(r *Request) { r.Bound.Commit = "" }, writeT0, ErrBadBinding},
		{"no format", func(r *Request) { r.Power.Format = "" }, writeT0, ErrNotApproved},
		{"waiting", func(r *Request) { r.State = Waiting }, writeT0, ErrNotApproved},
		{"trial", func(r *Request) { r.State = Trial }, writeT0, ErrNotApproved},
		{"used", func(r *Request) { r.State = Used }, writeT0, ErrUsed},
		{"void", func(r *Request) { r.State = Void }, writeT0, ErrNotApproved},
		{"ended", func(r *Request) { r.State = Ended }, writeT0, ErrEnded},
		{"stopped", func(r *Request) { r.State = Stopped }, writeT0, ErrNotApproved},
		{"refused", func(r *Request) { r.State = Refused }, writeT0, ErrNotApproved},
		{"unknown state", func(r *Request) { r.State = "x" }, writeT0, ErrNotApproved},
	} {
		r := approvedWrite()
		c.edit(&r)
		if err := r.Redeemable(c.at); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if err := r.Usable(false, c.at); r.Mode == SingleUse && err == nil {
			t.Errorf("%s: a write request passes as a reusable approval", c.name)
		}
	}
}

func TestDecisionFits(t *testing.T) {
	r := approvedWrite()
	r.State = Waiting
	good := Decision{RequestID: "r1", Approve: true, By: "you", At: writeT0, Prints: r.Bound.Prints, Commit: "c1"}
	now := writeT0.Add(time.Hour)
	if err := good.Fits(r, now); err != nil {
		t.Fatalf("a good decision: %v", err)
	}
	for what, c := range map[string]struct {
		edit func(*Decision)
		want error
	}{
		"another request":    {func(d *Decision) { d.RequestID = "r2" }, ErrOtherPlan},
		"another commit":     {func(d *Decision) { d.Commit = "c2" }, ErrOtherPlan},
		"no commit":          {func(d *Decision) { d.Commit = "" }, ErrBadBinding},
		"another plan":       {func(d *Decision) { d.Prints.Plan = d.Prints.Policy }, ErrOtherPlan},
		"no print":           {func(d *Decision) { d.Prints.Summary = "" }, ErrBadBinding},
		"a no":               {func(d *Decision) { d.Approve = false }, ErrBadDecision},
		"nobody":             {func(d *Decision) { d.By = " " }, ErrBadDecision},
		"no time":            {func(d *Decision) { d.At = time.Time{} }, ErrBadDecision},
		"before the request": {func(d *Decision) { d.At = writeT0.Add(-time.Second) }, ErrBadDecision},
		"in the future":      {func(d *Decision) { d.At = now.Add(time.Second) }, ErrBadDecision},
	} {
		d := good
		c.edit(&d)
		if err := d.Fits(r, now); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
	}
	r.Bound = nil
	if err := good.Fits(r, now); !errors.Is(err, ErrBadBinding) {
		t.Errorf("a request bound to nothing: %v", err)
	}
}

// The policy's print is of the power itself: nothing in it can change under it.
func TestThePolicyPrintIsOfThePower(t *testing.T) {
	r := approvedWrite()
	if err := r.PowerPrinted(printKey); err != nil {
		t.Fatalf("the approved power: %v", err)
	}
	r.Power.Targets[0].Actions = []string{"db:Read", "db:Resize"}
	if err := r.PowerPrinted(printKey); err != nil {
		t.Errorf("the same power in another order: %v", err)
	}
	for what, edit := range map[string]func(*Power){
		"body":     func(p *Power) { p.Body = json.RawMessage(`{"allow":["*"]}`) },
		"no body":  func(p *Power) { p.Body = nil },
		"format":   func(p *Power) { p.Format = "example.write/2" },
		"action":   func(p *Power) { p.Targets[0].Actions = append(p.Targets[0].Actions, "db:Delete") },
		"account":  func(p *Power) { p.Targets[0].Account = "a2" },
		"identity": func(p *Power) { p.Targets[0].Identity = "admin" },
		"region":   func(p *Power) { p.Targets[0].Region = "south" },
		"host":     func(p *Power) { p.Hosts = []string{"example.com"} },
		"target":   func(p *Power) { p.Targets = append(p.Targets, Target{Connection: "other"}) },
	} {
		r := approvedWrite()
		edit(&r.Power)
		if err := r.PowerPrinted(printKey); !errors.Is(err, ErrOtherPlan) {
			t.Errorf("another %s: %v", what, err)
		}
	}
	// The regions of one connection: which action belongs to which one.
	in := func(region, action string) Target {
		t := approvedWrite().Power.Targets[0]
		t.Region, t.Actions = region, []string{action}
		return t
	}
	two := approvedWrite()
	two.Power.Targets = []Target{in("north", "db:Delete"), in("south", "db:Read")}
	two.Bound.Prints.Policy = Print(printKey, two.ID, PrintPolicy, PolicyContent(two.Power))
	slices.Reverse(two.Power.Targets)
	if err := two.PowerPrinted(printKey); err != nil {
		t.Errorf("the same targets in another order: %v", err)
	}
	two.Power.Targets = []Target{in("north", "db:Read"), in("south", "db:Delete")}
	if err := two.PowerPrinted(printKey); !errors.Is(err, ErrOtherPlan) {
		t.Errorf("the regions are swapped: %v", err)
	}
	for what, key := range map[string][]byte{"no key": nil, "another key": []byte(strings.Repeat("j", PrintKeyBytes))} {
		r := approvedWrite()
		if err := r.PowerPrinted(key); err == nil {
			t.Errorf("%s: accepted", what)
		}
		r.Bound.Prints.Policy = ""
		if err := r.PowerPrinted(key); err == nil {
			t.Errorf("%s and no print: accepted", what)
		}
	}
	r.Bound = nil
	if err := r.PowerPrinted(printKey); err == nil {
		t.Error("bound to nothing: accepted")
	}
}

// Only the mint that made a grant opens it, and only while its run goes on.
func TestOnlyItsMintOpensAGrant(t *testing.T) {
	a, b := NewMint(), NewMint()
	p := writePower()
	run, end := context.WithCancel(t.Context())
	g := a.Grant(run, "r1", p)
	kept := g
	if id, got, ok := a.Open(g); !ok || id != "r1" || got.Digest() != p.Digest() {
		t.Fatalf("Open = %q %v %v", id, got, ok)
	}
	none := func(what string, m *Mint, g WriteGrant) {
		t.Helper()
		if id, got, ok := m.Open(g); ok || id != "" || got.Format != "" {
			t.Errorf("%s: %q %v %v", what, id, got, ok)
		}
	}
	none("another mint", b, g)
	none("an empty grant", a, WriteGrant{})
	none("no mint", nil, g)
	none("no mint, empty grant", nil, WriteGrant{})
	end()
	none("after the run", a, g)
	none("a copy after the run", a, kept)
}
