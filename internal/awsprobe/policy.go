package awsprobe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// MatchAction reports whether the IAM action pattern (with * and ? globs)
// matches action. Matching ignores case, as IAM does for action names. A "*"
// in the pattern is always a glob, even when action itself holds a "*" (the
// guardrail check matches one pattern against another's text).
func MatchAction(pattern, action string) bool {
	p, a := []rune(strings.ToLower(pattern)), []rune(strings.ToLower(action))
	pi, ai := 0, 0
	star, mark := -1, 0
	for ai < len(a) {
		switch {
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ai
			pi++
		case pi < len(p) && (p[pi] == '?' || p[pi] == a[ai]):
			pi++
			ai++
		case star >= 0:
			pi = star + 1
			mark++
			ai = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// literal is the part of a pattern before its first wildcard.
func literal(pattern string) string {
	if i := strings.IndexAny(pattern, "*?"); i >= 0 {
		return pattern[:i]
	}
	return pattern
}

// statement is the part of an IAM policy statement the analyser reads. The
// has* fields record a key's presence, whatever its value.
type statement struct {
	effect                   string
	sid                      string
	condition                json.RawMessage
	action, notAction        []string
	resource                 []string
	hasAction, hasNotAction  bool
	hasNotResource, hasCondn bool
}

// parseDoc decodes one policy document, plain or URL-encoded (as GetRolePolicy
// and GetPolicyVersion return it). Statement may be an object or a list;
// Action, NotAction and Resource may be a string or a list. Key names are
// matched ignoring case, so an oddly-cased key is never silently skipped.
func parseDoc(doc string) ([]statement, error) {
	doc = strings.TrimSpace(doc)
	if !strings.HasPrefix(doc, "{") {
		dec, err := url.PathUnescape(doc)
		if err != nil {
			return nil, fmt.Errorf("policy document is neither JSON nor URL-encoded JSON: %w", err)
		}
		doc = strings.TrimSpace(dec)
	}
	top, err := lowerObject([]byte(doc))
	if err != nil {
		return nil, fmt.Errorf("policy document: %w", err)
	}
	raw, ok := top["statement"]
	if !ok {
		return nil, errors.New("policy document has no Statement")
	}
	var list []json.RawMessage
	if strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		list = []json.RawMessage{raw}
	} else if err := json.Unmarshal(raw, &list); err != nil {
		return nil, errors.New("policy Statement is neither an object nor a list")
	}
	out := make([]statement, 0, len(list))
	for _, r := range list {
		f, err := lowerObject(r)
		if err != nil {
			return nil, fmt.Errorf("policy statement: %w", err)
		}
		var s statement
		if err := json.Unmarshal(f["effect"], &s.effect); err != nil {
			return nil, errors.New("policy statement has no string Effect")
		}
		if raw, ok := f["sid"]; ok {
			if json.Unmarshal(raw, &s.sid) != nil {
				s.sid = "" // a Sid that is not a string names nothing
			}
		}
		if s.action, s.hasAction, err = stringOrList(f, "action"); err != nil {
			return nil, err
		}
		if s.notAction, s.hasNotAction, err = stringOrList(f, "notaction"); err != nil {
			return nil, err
		}
		if s.resource, _, err = stringOrList(f, "resource"); err != nil {
			return nil, err
		}
		if s.hasAction && s.hasNotAction {
			return nil, errors.New("policy statement has both Action and NotAction")
		}
		_, s.hasNotResource = f["notresource"]
		s.condition, s.hasCondn = f["condition"]
		out = append(out, s)
	}
	return out, nil
}

// lowerObject unmarshals a JSON object with lowercased keys. Two keys that are
// equal, or differ only in case, are an error: encoding/json would keep the last
// one without a word, and AWS may go by the other.
func lowerObject(b []byte) (map[string]json.RawMessage, error) {
	errNot := errors.New("not a JSON object")
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') || !json.Valid(b) {
		return nil, errNot
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		k, ok := t.(string)
		if err != nil || !ok {
			return nil, errNot
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, errNot
		}
		lk := strings.ToLower(k)
		if _, dup := out[lk]; dup {
			return nil, fmt.Errorf("duplicate key %q", k)
		}
		out[lk] = v
	}
	return out, nil
}

// stringOrList reads key as a string or a list of strings. present is false
// only when the key is absent or null.
func stringOrList(f map[string]json.RawMessage, key string) (vals []string, present bool, err error) {
	raw, ok := f[key]
	if !ok || string(raw) == "null" {
		return nil, false, nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, true, nil
	}
	if err := json.Unmarshal(raw, &vals); err != nil {
		return nil, false, fmt.Errorf("policy %s is neither a string nor a list of strings", key)
	}
	return vals, true, nil
}

// unconditionalAll reports whether a Deny applies to every request: no
// Condition (even an empty one), no NotResource, and Resource includes "*".
func (s statement) unconditionalAll() bool {
	return !s.hasCondn && !s.hasNotResource && slices.Contains(s.resource, "*")
}

// onlyCondition is the values of a statement whose whole Condition is operator op
// on the one key, both given in lower case, on every resource. Another operator or
// a second key narrows a Deny or means something this code does not read: none.
func (s statement) onlyCondition(op, key string) []string {
	if !s.hasCondn || s.hasNotResource || !slices.Contains(s.resource, "*") {
		return nil
	}
	ops, err := lowerObject(s.condition)
	if err != nil || len(ops) != 1 {
		return nil
	}
	keys, err := lowerObject(ops[op])
	if err != nil || len(keys) != 1 {
		return nil
	}
	vals, _, err := stringOrList(keys, key)
	if err != nil {
		return nil
	}
	return vals
}

// keptPolicies is every policy ARN a Deny keeps on its role: the Deny holds
// iam:DetachRolePolicy on every resource, and its Condition is StringEquals on
// iam:PolicyARN and nothing else.
func (s statement) keptPolicies() []string {
	if !slices.ContainsFunc(s.action, func(p string) bool { return MatchAction(p, detachRolePolicy) }) {
		return nil
	}
	return s.onlyCondition("stringequals", "iam:policyarn")
}

// denyCovers reports whether Deny pattern d provably covers every action Allow
// pattern a can match: d is "*", equal to a, or a single trailing * whose
// prefix starts a's literal part. Anything else (a broader allow, a deny with
// an inner wildcard) does not cover.
func denyCovers(d, a string) bool {
	d, a = strings.ToLower(d), strings.ToLower(a)
	if d == "*" || d == a {
		return true
	}
	pre, ok := strings.CutSuffix(d, "*")
	return ok && !strings.ContainsAny(pre, "*?") && strings.HasPrefix(literal(a), pre)
}

// notActionCovers reports whether a Deny with NotAction exempt covers Allow
// pattern a: a names one service and no exempt entry can name that service.
// An exempt entry without a service, or one whose service glob matches, shares
// it; so does an Allow with a wildcard service.
func notActionCovers(exempt []string, a string) bool {
	svc, _, ok := strings.Cut(strings.ToLower(a), ":")
	if !ok || svc == "" || strings.ContainsAny(svc, "*?") || len(exempt) == 0 {
		return false
	}
	for _, e := range exempt {
		esvc, _, ok := strings.Cut(e, ":")
		if !ok || MatchAction(esvc, svc) {
			return false
		}
	}
	return true
}

// The Allow shapes Residual refuses: well-formed policy, not read-only. Other
// Residual errors mean the document could not be read.
var (
	errAllowNotAction = errors.New("an Allow with NotAction grants everything it does not list")
	errAllowNoAction  = errors.New("an Allow without Action")
)

// Residual returns the Allow action patterns across the permission set's
// policy documents that no unconditional Resource "*" Deny provably covers
// (gate step 4). Patterns are deduplicated ignoring case and sorted. Read
// verbs are kept: later gate steps expand them. An Allow with NotAction, an
// Allow without Action, or an unparseable document is an error.
func Residual(docs []string) ([]string, error) {
	allows, ds, err := analyse(docs, true)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, a := range allows {
		k := strings.ToLower(a)
		if seen[k] || covered(a, ds.actions, ds.exempts) {
			continue
		}
		seen[k] = true
		out = append(out, a)
	}
	slices.SortFunc(out, func(x, y string) int { return strings.Compare(strings.ToLower(x), strings.ToLower(y)) })
	return out, nil
}

// DenySet is the permission set's unconditional Deny statements: no
// Condition, no NotResource, Resource includes "*". Only these prove an
// action denied for every request; a conditional or resource-scoped Deny, or
// one in an SCP or permissions boundary, is not in it.
type DenySet struct {
	actions [][]string // each: the Action list of one Deny
	exempts [][]string // each: the NotAction list of one Deny
	sids    []string   // the Sid of every Deny statement, conditional or resource-scoped included
	// scoped is every Deny with Action, no Condition, no NotAction and no
	// NotResource, whatever its Resource: what DeniesResources reads.
	scoped []scopedDeny
	// kept is every policy ARN that a Deny of iam:DetachRolePolicy on every
	// resource names in its only condition: what DeniesDetach reads.
	kept []string
	// bounded is every Deny with Action on every resource whose only condition
	// is that a permissions boundary other than the one named is asked for: what
	// DeniesWithoutBoundary reads.
	bounded []boundedDeny
}

const detachRolePolicy = "iam:DetachRolePolicy"

type scopedDeny struct{ actions, resources []string }

type boundedDeny struct {
	actions  []string
	boundary string
}

// HasSid reports whether a Deny statement of the documents carries Sid sid,
// whatever its Action, Resource or Condition (the opted-out marker is a
// resource-scoped Deny). Matching is exact, as Sids are case-sensitive. An
// Allow's Sid is never collected.
func (d DenySet) HasSid(sid string) bool {
	return sid != "" && slices.Contains(d.sids, sid)
}

// UnconditionalDenies collects the DenySet of the policy documents. It fails
// on the same documents Residual does.
func UnconditionalDenies(docs []string) (DenySet, error) {
	_, ds, err := analyse(docs, true)
	return ds, err
}

// DenyStatements collects the DenySet of the policy documents without the
// read-only gate's Allow checks: every Allow is ignored, whatever its shape
// (PowerUserAccess allows NotAction). An unparseable document, a statement
// without a string Effect or with an Effect other than Allow and Deny, or one
// with both Action and NotAction, is still an error.
func DenyStatements(docs []string) (DenySet, error) {
	_, ds, err := analyse(docs, false)
	return ds, err
}

// Covers reports whether the set provably denies every action the entry can
// match. A literal entry is covered when Denies holds. An entry with a
// wildcard is covered only by an Action pattern without "?" that matches the
// entry's own text (a "*" in the pattern then absorbs the entry's wildcard,
// and no literal character of the pattern can equal it), or by a non-empty
// NotAction list that exempts nothing in the entry's service. When unsure it
// is not covered.
func (d DenySet) Covers(entry string) bool {
	if !strings.ContainsAny(entry, "*?") {
		return d.Denies(entry)
	}
	for _, ds := range d.actions {
		for _, p := range ds {
			if !strings.Contains(p, "?") && MatchAction(p, entry) {
				return true
			}
		}
	}
	for _, ex := range d.exempts {
		if len(ex) > 0 && notActionCovers(ex, entry) {
			return true
		}
	}
	return false
}

// CoversOn reports whether the set provably denies every action the entry can
// match on every resource the ARN can name; both may hold wildcards. Covers on
// every resource is enough, and the only proof for resource "*". Otherwise one
// Deny without Condition, NotAction or NotResource must hold an Action pattern
// that covers the entry, as in Covers, and a Resource that covers the ARN. When
// unsure it is not covered.
func (d DenySet) CoversOn(action, resource string) bool {
	if d.Covers(action) {
		return resource != ""
	}
	// Each wildcard asked for is any text, which only a "*" can match.
	covers, ok := arnCover(strings.NewReplacer("*", string(anyPart), "?", string(anyPart)).Replace(resource))
	if !ok {
		return false
	}
	return slices.ContainsFunc(d.scoped, func(s scopedDeny) bool {
		return (DenySet{actions: [][]string{s.actions}}).Covers(action) && slices.ContainsFunc(s.resources, covers)
	})
}

// DeniesDetach reports whether the set denies taking the managed policy off
// every role: iam:DetachRolePolicy denied on every resource, without a condition
// or with the one condition StringEquals iam:PolicyARN naming policyARN.
func (d DenySet) DeniesDetach(policyARN string) bool {
	return policyARN != "" && (d.Denies(detachRolePolicy) || slices.Contains(d.kept, policyARN))
}

// DeniesWithoutBoundary reports whether the set denies the concrete action on
// every resource unless it names boundaryARN as the permissions boundary: denied
// always, or with the one condition StringNotEquals iam:PermissionsBoundary and
// that one ARN. AWS counts a missing key as not equal, so asking for no boundary
// is denied too.
func (d DenySet) DeniesWithoutBoundary(action, boundaryARN string) bool {
	return boundaryARN != "" && (d.Denies(action) || slices.ContainsFunc(d.bounded, func(b boundedDeny) bool {
		return b.boundary == boundaryARN && slices.ContainsFunc(b.actions, func(p string) bool { return MatchAction(p, action) })
	}))
}

// Denies reports whether a statement in the set denies the concrete action:
// an Action entry matches it, or a NotAction list is non-empty and no entry
// matches it. Matching ignores case.
func (d DenySet) Denies(action string) bool {
	for _, ds := range d.actions {
		for _, p := range ds {
			if MatchAction(p, action) {
				return true
			}
		}
	}
	for _, ex := range d.exempts {
		if len(ex) > 0 && !slices.ContainsFunc(ex, func(e string) bool { return MatchAction(e, action) }) {
			return true
		}
	}
	return false
}

// anyPart stands for a template's variable part (region, id) in the static
// proof. It is a Unicode noncharacter, so no Resource text holds it and only a
// "*" can match it: a literal or a "?" never stands for every value.
const anyPart = '\uFFFF'

// DeniesResources reports whether the set's unconditional Denies (Action, no
// Condition, no NotAction, no NotResource; any Resource) deny the concrete
// action on every resource each ARN template can name in partition. A Deny
// counts for a template when an Action entry matches action (as Denies does)
// and a Resource entry covers the template with ${Partition} filled in and
// every other ${...} free; several statements may cover different templates.
//
// A Resource entry covers a template when it is exactly "*", or when it
// starts with the literal "arn:<partition>:<service>:" of the template and
// matchResource matches the rest. No wildcard is accepted in the partition or
// service segment: AWS forbids one in the service segment, and a strict prefix
// can only make the proof refuse more, never pass more.
//
// It is the static half of the resource-scoped proof; the gate also checks it
// against a live simulation, which catches a matcher that disagrees with AWS.
func (d DenySet) DeniesResources(action, partition string, templates []string) bool {
	if len(templates) == 0 || partition == "" || strings.ContainsAny(partition, "*?:") {
		return false
	}
	for _, t := range templates {
		covers, ok := arnCover(fillTemplate(t, partition, string(anyPart)))
		if !ok {
			return false
		}
		if !slices.ContainsFunc(d.scoped, func(s scopedDeny) bool {
			return slices.ContainsFunc(s.actions, func(p string) bool { return MatchAction(p, action) }) &&
				slices.ContainsFunc(s.resources, covers)
		}) {
			return false
		}
	}
	return true
}

// arnCover is the test whether a Resource entry covers arn, in which an anyPart
// stands for any text: the entry is exactly "*", or it starts with arn's literal
// "arn:<partition>:<service>:" and matchResource matches the rest. ok is false
// when arn has no such literal start.
func arnCover(arn string) (covers func(entry string) bool, ok bool) {
	seg := strings.SplitN(arn, ":", 4)
	if len(seg) != 4 || seg[0] != "arn" || seg[1] == "" || seg[2] == "" || strings.ContainsRune(seg[1]+seg[2], anyPart) {
		return nil, false
	}
	prefix := "arn:" + seg[1] + ":" + seg[2] + ":"
	return func(p string) bool {
		return p == "*" || (strings.HasPrefix(p, prefix) && matchResource(p[len(prefix):], arn[len(prefix):]))
	}, true
}

// matchResource reports whether the IAM Resource pattern p matches arn,
// stricter than AWS and never looser: "*" is any run of characters other than
// ":", "?" is one character other than ":", and anything else matches itself,
// case-sensitively. AWS lets a wildcard work within an ARN segment, and a "*"
// that ends a segment "can expand to match beyond the colon boundaries" (IAM
// User Guide, Resource element, read 2026-12-16). That last rule is documented
// vaguely, so it is not modelled: no wildcard here ever crosses ":", not even
// a trailing "*". The proof's templates hold no ":" after the resource path,
// so the documented Deny forms still match. An anyPart in arn matches only
// inside a "*", and a pattern holding anyPart matches nothing.
func matchResource(p, arn string) bool {
	pr, ar := []rune(p), []rune(arn)
	if slices.Contains(pr, anyPart) {
		return false
	}
	pi, ai := 0, 0
	star, mark := -1, 0
	for ai < len(ar) {
		switch {
		case pi < len(pr) && pr[pi] == '*':
			star, mark = pi, ai
			pi++
		case pi < len(pr) && ar[ai] != anyPart && ((pr[pi] == '?' && ar[ai] != ':') || pr[pi] == ar[ai]):
			pi++
			ai++
		case star >= 0 && ar[mark] != ':': // the "*" absorbs one more character, never a ":"
			pi = star + 1
			mark++
			ai = mark
		default:
			return false
		}
	}
	for pi < len(pr) && pr[pi] == '*' {
		pi++
	}
	return pi == len(pr)
}

// analyse parses every document once and returns the Allow action patterns
// and the unconditional Denies. With strictAllow false, Allow statements are
// skipped unchecked and allows is nil.
func analyse(docs []string, strictAllow bool) (allows []string, ds DenySet, err error) {
	for i, d := range docs {
		stmts, err := parseDoc(d)
		if err != nil {
			return nil, DenySet{}, fmt.Errorf("document %d: %w", i+1, err)
		}
		for _, s := range stmts {
			switch {
			case strings.EqualFold(s.effect, "Allow"):
				if !strictAllow {
					continue
				}
				if s.hasNotAction {
					return nil, DenySet{}, fmt.Errorf("document %d: %w", i+1, errAllowNotAction)
				}
				if !s.hasAction {
					return nil, DenySet{}, fmt.Errorf("document %d: %w", i+1, errAllowNoAction)
				}
				allows = append(allows, s.action...)
			case s.effect == "Deny":
				if s.sid != "" {
					ds.sids = append(ds.sids, s.sid)
				}
				if s.hasAction && !s.hasCondn && !s.hasNotResource {
					ds.scoped = append(ds.scoped, scopedDeny{actions: s.action, resources: s.resource})
				}
				ds.kept = append(ds.kept, s.keptPolicies()...)
				if arns := s.onlyCondition("stringnotequals", "iam:permissionsboundary"); s.hasAction && len(arns) == 1 {
					ds.bounded = append(ds.bounded, boundedDeny{actions: s.action, boundary: arns[0]})
				}
				if !s.unconditionalAll() {
					continue
				}
				if s.hasNotAction {
					ds.exempts = append(ds.exempts, s.notAction)
				} else if s.hasAction {
					ds.actions = append(ds.actions, s.action)
				}
			default:
				return nil, DenySet{}, fmt.Errorf("document %d: unknown Effect %q", i+1, s.effect)
			}
		}
	}
	return allows, ds, nil
}

func covered(a string, denies, exempts [][]string) bool {
	for _, ds := range denies {
		for _, d := range ds {
			if denyCovers(d, a) {
				return true
			}
		}
	}
	for _, ex := range exempts {
		if notActionCovers(ex, a) {
			return true
		}
	}
	return false
}

// Verdict names a residual pattern the gate refuses, and why.
type Verdict struct {
	Pattern string `json:"pattern"`
	Why     string `json:"why"`
}

// Classified is the outcome of gate step 5 (before the credential-minting
// screen). Refused lists every refusing pattern, not just the first, so an
// admin can fix them all at once. SideEffect maps a pattern to the concrete
// actions the simulation must show denied.
type Classified struct {
	Refused    []Verdict
	SideEffect map[string][]string
}

// ClassifyResidual classifies each residual pattern: a NonStandard entry
// decides first (so the table can only tighten), then a read verb passes, and
// anything else refuses.
func ClassifyResidual(residual []string) Classified {
	c := Classified{SideEffect: map[string][]string{}}
	for _, p := range residual {
		if e, ok := NonStandard[strings.ToLower(p)]; ok {
			if len(e.SideEffect) > 0 {
				c.SideEffect[p] = slices.Clone(e.SideEffect)
			}
			continue
		}
		if isReadVerb(p) {
			continue
		}
		c.Refused = append(c.Refused, Verdict{Pattern: p, Why: refuseWhy(p)})
	}
	return c
}

func refuseWhy(p string) string {
	low := strings.ToLower(p)
	if strings.Trim(low, "*?") == "" {
		return "grants every action"
	}
	svc, verb, ok := strings.Cut(low, ":")
	switch {
	case !ok || svc == "":
		return "is not a service:action pattern"
	case strings.ContainsAny(svc, "*?"):
		return "has a wildcard in the service name"
	case literal(verb) == "":
		return "grants every " + svc + " action"
	}
	return "its verb is neither a read verb nor in the reviewed non-standard table"
}
