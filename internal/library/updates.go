package library

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// The update rules of slice 1c (design §22.2). Pure code: no network, no
// files. The wait rule: offer the newest version that this CuliBox first saw
// at least wait ago and that is still at the source. Every version waits its
// own wait from its own first sighting; a newer version never resets an older
// one's clock, and an older one never lends its clock to a newer one. Nothing
// the source author controls (tag or commit dates, moving or re-adding a tag)
// can shorten a wait: a version that leaves the source and comes back, or a
// tag that moves, starts a new clock.
const (
	// DefaultUpdateWait is how long a version waits from its first sighting
	// before it is offered (F7). A constant, not a setting.
	DefaultUpdateWait = 14 * 24 * time.Hour
	// UnreachableAfter is how long without an answer from a source before its
	// row says it could not check for updates.
	UnreachableAfter = 7 * 24 * time.Hour
	// CheckEvery is how often a source is checked.
	CheckEvery = 24 * time.Hour
	// OfferFresh is how long after the last reached check an offer is still
	// shown: a version is offered only while the source was seen listing it
	// recently (two daily checks). Past it the row waits until the next
	// reached check confirms it again.
	OfferFresh = 2 * CheckEvery
	// clockSkew is how far the clock may step back, or a stored time lie
	// ahead, before it counts as a clock change.
	clockSkew = 10 * time.Minute
)

// ErrNoUpdate is a request for the update of a skill that has none on offer
// (nothing ready, its wait not over, or updates not checked).
var ErrNoUpdate = errors.New("library: there is no update on offer")

// Reach is what probing a source found. The zero value is no answer: a Reach
// this build does not know learns nothing, like ReachDown.
type Reach int

const (
	ReachOK    Reach = iota + 1 // the source answered at its address
	ReachMoved                  // the address now sends elsewhere
	ReachGone                   // the source answered that the repository is not there
	ReachDown                   // no answer: absence cannot be seen
	// ReachUnlisted is a source that answered at its address (ReachOK) but
	// whose listing was refused (over its cap, or a refused answer): it
	// was reached and listed nothing, so nothing it holds can be seen to
	// stay. A source can cause this itself (more tags than the cap), so it
	// never keeps a clock or an offer.
	ReachUnlisted
)

// The modes FollowsOf returns.
const (
	followTags   = "tags"
	followBranch = "branch"
	followFixed  = "fixed"
)

// Plan is the outcome of one check of one entry: its new bookkeeping, and what
// to fetch, if anything.
type Plan struct {
	Update Update
	Fetch  *FetchWant
}

// FetchWant is a version to fetch. Ref is fetched by name (never by commit
// id): the offered tag, or the followed branch. Object is what the listing
// gave for Ref (for an annotated tag, the tag object) and Commit its peeled
// commit (for a branch, its current head); the fetch must find both. Offer is
// the commit offered: Commit for a tag, a head the branch had earlier for a
// branch. Tag is the offered tag ("" for a branch). Ancestor is the pinned
// commit for a branch follower, which must be in Offer's history; "" for a
// tag.
type FetchWant struct {
	Ref, Object, Commit, Tag, Offer, Ancestor string
}

// State is what an entry's row shows, decided at read time with the current
// clock (never stored). State is "off", "none", "waiting", "offer", "blocked"
// or "source_changed". To is the version offered, blocked or next to be
// offered; OfferAt is when a waiting version is (or was) due; Review is set on
// an offer that gains power; Reason is the stored Blocked key; Unreachable is
// set when the source has not answered for UnreachableAfter.
type State struct {
	State       string
	To          *Version
	OfferAt     time.Time
	Review      bool
	Reason      string
	Unreachable bool
}

// FollowsOf is how an entry is checked. "tags": the release tag line (Follows
// kind "tag", or "ref" on a release tag); name is "" (the line has no name).
// "branch": a branch's head (kind "branch", or "ref" with no tag); name is the
// branch. "fixed": a tag that is not a release name; only a moved or deleted
// tag is watched; name is the tag. "": never checked (not a git entry, no
// Follows, or a Follows this build cannot read).
func FollowsOf(e Entry) (mode string, name string) {
	f := e.Source.Follows
	if e.Source.Type != "git" || f == nil {
		return "", ""
	}
	tag := e.Version.Tag
	switch {
	case (f.Kind == "tag" || f.Kind == "ref") && tag != "":
		if releaseTagRE.MatchString(tag) {
			return followTags, ""
		}
		return followFixed, tag
	case (f.Kind == "branch" || f.Kind == "ref") && f.Name != "" && tag == "":
		return followBranch, f.Name
	}
	return "", ""
}

// Decide is the entry's bookkeeping after one check of its source: reach is
// what the probe found and refs what the source listed (Heads needed only for
// a branch "ref"), at now. Fetch is set when a version has waited and is not
// stored, blocked or withdrawn. It never writes through e.
func Decide(e Entry, reach Reach, refs RemoteRefs, now time.Time, wait time.Duration) Plan {
	var u Update
	if e.Update != nil {
		u = *e.Update
		u.Sightings = slices.Clone(e.Update.Sightings)
	}
	mode, branch := FollowsOf(e)
	if mode == "" {
		// Never checked: the bookkeeping stays as it is.
		return Plan{Update: u}
	}
	lastCheck, lastReached := u.CheckedAt, u.LastReached
	if u.SourceChanged {
		// Sticky until the entry is added again.
		u.CheckedAt = now
		return Plan{Update: u}
	}
	// No answer, or an answer that cannot say whether the default branch was
	// renamed (a server that does not name its HEAD): a version cannot be
	// seen to leave, so nothing changes. CheckedAt keeps the later time, so a
	// clock that went back is still seen at the next answered check.
	unanswered := func() Plan {
		if now.After(lastCheck) {
			u.CheckedAt = now
		}
		return Plan{Update: u}
	}
	if reach == ReachOK || reach == ReachUnlisted {
		// The source answered at its address: an earlier "not there" answer
		// has passed.
		u.GoneSince = time.Time{}
	}
	switch reach {
	case ReachOK:
	case ReachUnlisted:
		// Reached, nothing listed: every waiting version and the offer go
		// (fail closed). Not sticky: the next listing starts new clocks.
		u.CheckedAt, u.LastReached = now, now
		u.Sightings = nil
		withdraw(&u)
		return Plan{Update: u}
	case ReachMoved:
		u.CheckedAt = now
		sourceChanged(&u)
		return Plan{Update: u}
	case ReachGone:
		// One "not there" answer can pass (a rate limit, a repository made
		// private for a while), so it marks the entry and otherwise counts
		// as no answer. A second one at a later daily check marks the
		// source changed; a check with no answer in between keeps the mark
		// (it fails closed), an answer at the address clears it. A mark
		// less than a day old (give or take clockSkew) is not a later daily
		// check; a mark ahead of the clock (the clock went back) starts
		// again now.
		if u.GoneSince.IsZero() || u.GoneSince.After(now.Add(clockSkew)) {
			u.GoneSince = now
		} else if now.Sub(u.GoneSince) >= CheckEvery-clockSkew {
			u.CheckedAt = now
			sourceChanged(&u)
			return Plan{Update: u}
		}
		return unanswered()
	default:
		return unanswered()
	}
	if mode == followBranch && e.Source.Follows.Kind == "branch" && refs.HeadBranch == "" {
		return unanswered()
	}
	u.CheckedAt, u.LastReached = now, now

	// The pinned version must still be at the source.
	var head, headObject string
	if mode == followBranch {
		h, ok := branchHead(e, refs, branch)
		if !ok {
			sourceChanged(&u)
			return Plan{Update: u}
		}
		head, headObject = h.Commit, h.Object
	} else if t, ok := listedRef(refs.Tags, e.Version.Tag); !ok || t.Commit != e.Version.Commit {
		sourceChanged(&u)
		return Plan{Update: u}
	}
	if mode == followFixed {
		u.Sightings = nil
		withdraw(&u)
		return Plan{Update: u}
	}

	// Clock rules on what is remembered: a lost or future first sighting
	// starts now; a clock that went back since the last check restarts every
	// wait and withdraws the offer. A clock moved forward is accepted (it
	// shortens a wait), unless the gap rule applies.
	//
	// The gap rule: a reached check more than OfferFresh after the last
	// reached one restarts the clock of every version still waiting when
	// a check in between did not reach the source (CheckedAt after
	// LastReached), or when no reached check is recorded. While a source is
	// not reached a version could leave it and come back unseen, and a
	// source can make itself unreachable (a listing that stalls past
	// ListTime). A gap with no check in between is CuliBox not running (or
	// the clock moved forward): nothing was missed that a check would have
	// seen, so the clocks stay. The stored offer, if any, keeps its clock:
	// StateOf already hides it until this check confirms it (OfferFresh).
	back := !lastCheck.IsZero() && now.Before(lastCheck.Add(-clockSkew))
	missed := lastCheck.After(lastReached)
	gap := lastReached.IsZero() || (missed && now.Sub(lastReached) > OfferFresh)
	stored := func(s Sighting) bool {
		return u.Ready != nil && s.Commit == u.Ready.Commit && s.Tag == u.Ready.Tag
	}
	for i := range u.Sightings {
		s := &u.Sightings[i]
		if back || s.FirstSeen.IsZero() || s.FirstSeen.After(now.Add(clockSkew)) || (gap && !stored(*s)) {
			s.FirstSeen = now
		}
	}
	if back {
		withdraw(&u)
	}

	var seen []Sighting
	if mode == followTags {
		seen = sightTags(e, u, refs.Tags, now)
	} else {
		seen = sightHead(e, u, head, now)
	}
	newer := newerFunc(mode)

	// The offer: the newest sighting whose wait is over.
	best := -1
	for i, s := range seen {
		if waited(s, now, wait) && (best < 0 || newer(seen, i, best)) {
			best = i
		}
	}
	if best < 0 {
		withdraw(&u)
		u.Sightings = bound(seen, -1, now, wait, newer)
		return Plan{Update: u}
	}
	o := seen[best]
	if o.Commit != u.Candidate || o.Tag != u.CandidateTag {
		// Another version takes over the offer; the stored one is withdrawn.
		u.Ready, u.Review, u.Blocked, u.ReadyHead = nil, false, "", ""
	}
	if mode == followBranch && u.Ready != nil && head != u.ReadyHead {
		// The branch moved since Ready was proven: the offered head may have
		// left it, or the pinned commit with it. Withdraw and prove again.
		u.Ready, u.Review, u.Blocked, u.ReadyHead = nil, false, "", ""
	}
	u.Candidate, u.CandidateTag, u.FirstSeen = o.Commit, o.Tag, o.FirstSeen
	// Older sightings will never be offered while a newer one has waited.
	var kept []Sighting
	offered := -1
	for i, s := range seen {
		if i == best {
			offered = len(kept)
		}
		if i == best || newer(seen, i, best) {
			kept = append(kept, s)
		}
	}
	u.Sightings = bound(kept, offered, now, wait, newer)

	var fetch *FetchWant
	if u.Ready == nil && u.Blocked == "" {
		if mode == followTags {
			t, _ := listedRef(refs.Tags, o.Tag)
			fetch = &FetchWant{Ref: "refs/tags/" + o.Tag, Object: t.Object, Commit: o.Commit, Tag: o.Tag, Offer: o.Commit}
		} else {
			fetch = &FetchWant{Ref: "refs/heads/" + branch, Object: headObject, Commit: head, Offer: o.Commit, Ancestor: e.Version.Commit}
		}
	}
	return Plan{Update: u, Fetch: fetch}
}

// branchHead is the followed branch as the source lists it. A default-branch
// follower needs HEAD still on the same branch (a renamed default branch is
// a changed source) and a head commit; a "ref" branch must still be listed.
func branchHead(e Entry, refs RemoteRefs, branch string) (RemoteRef, bool) {
	if e.Source.Follows.Kind == "branch" {
		if refs.HeadBranch != branch || refs.Head == "" {
			return RemoteRef{}, false
		}
		return RemoteRef{Name: branch, Object: refs.Head, Commit: refs.Head}, true
	}
	return listedRef(refs.Heads, branch)
}

// listedRef is the first ref listed under name.
func listedRef(refs []RemoteRef, name string) (RemoteRef, bool) {
	i := slices.IndexFunc(refs, func(r RemoteRef) bool { return r.Name == name })
	if i < 0 {
		return RemoteRef{}, false
	}
	return refs[i], true
}

// sightTags is the release tags at the source now that are newer than the
// pinned tag, in version order. A tag on the same commit as remembered keeps
// its first sighting; any other (new, moved, or back after it left) starts
// now. A tag on the pinned commit or on the commit gone back from is not a
// newer version.
func sightTags(e Entry, u Update, tags []RemoteRef, now time.Time) []Sighting {
	pinned := releaseTagRE.FindStringSubmatch(e.Version.Tag)[1:]
	var out []Sighting
	for _, t := range tags {
		m := releaseTagRE.FindStringSubmatch(t.Name)
		if m == nil || cmpNums(m[1:], pinned) <= 0 || !commitRE.MatchString(t.Commit) ||
			t.Commit == e.Version.Commit || t.Commit == u.WentBackFrom ||
			slices.ContainsFunc(out, func(s Sighting) bool { return s.Tag == t.Name }) {
			continue
		}
		s := Sighting{Commit: t.Commit, Tag: t.Name, FirstSeen: now}
		if i := slices.IndexFunc(u.Sightings, func(o Sighting) bool { return o.Tag == t.Name && o.Commit == t.Commit }); i >= 0 {
			s.FirstSeen = u.Sightings[i].FirstSeen
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Sighting) int { return cmpTags(a.Tag, b.Tag) })
	return out
}

// sightHead is a branch's remembered heads, one per reached check, oldest
// first. The listing shows only the current head, so an older remembered head
// stays until a fetch proves it left the branch (Task 6). A head back on the
// pinned commit clears them all: everything newer left the branch.
func sightHead(e Entry, u Update, head string, now time.Time) []Sighting {
	if head == e.Version.Commit {
		return nil
	}
	out := slices.DeleteFunc(u.Sightings, func(s Sighting) bool {
		return s.Tag != "" || !commitRE.MatchString(s.Commit) || s.Commit == e.Version.Commit || s.Commit == u.WentBackFrom
	})
	if commitRE.MatchString(head) && head != u.WentBackFrom &&
		!slices.ContainsFunc(out, func(s Sighting) bool { return s.Commit == head }) {
		out = append(out, Sighting{Commit: head, FirstSeen: now})
	}
	return out
}

// newerFunc orders sightings from oldest to newest: for tags by version
// numbers (equal numbers by the greater name, never the listing order), for
// a branch by first sighting, then by the order seen.
func newerFunc(mode string) func(ss []Sighting, i, j int) bool {
	if mode == followTags {
		return func(ss []Sighting, i, j int) bool { return cmpTags(ss[i].Tag, ss[j].Tag) > 0 }
	}
	return func(ss []Sighting, i, j int) bool {
		a, b := ss[i].FirstSeen, ss[j].FirstSeen
		return a.After(b) || (a.Equal(b) && i > j)
	}
}

// cmpTags compares two tag names: release names by their numbers, then by
// name; a name that is not a release name ranks below every release name,
// and two such names compare as strings. It never panics on stored names.
func cmpTags(a, b string) int {
	ma, mb := releaseTagRE.FindStringSubmatch(a), releaseTagRE.FindStringSubmatch(b)
	switch {
	case ma == nil && mb == nil:
		return strings.Compare(a, b)
	case ma == nil:
		return -1
	case mb == nil:
		return 1
	}
	if c := cmpNums(ma[1:], mb[1:]); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func waited(s Sighting, now time.Time, wait time.Duration) bool {
	return !now.Before(s.FirstSeen.Add(wait))
}

// bound keeps at most MaxSightings, in their order: the offered one (index
// offered, or -1), the oldest one still waiting (the next to be offered, so
// dropping it would delay offers), then the newest. Only middle versions are
// forgotten. Basis: a branch gets one sighting per daily check, so 14 within
// one wait plus the offered one, plus one for a second check on the same day.
// For tags "newest" is by version: a forgotten tag is sighted again with a new
// clock at the next check, and ranking by first sighting would let it push a
// newer version out, which would then lose its clock in turn.
func bound(ss []Sighting, offered int, now time.Time, wait time.Duration, newer func([]Sighting, int, int) bool) []Sighting {
	if len(ss) <= MaxSightings {
		if len(ss) == 0 {
			return nil
		}
		return ss
	}
	keep := make([]bool, len(ss))
	kept := 0
	take := func(i int) {
		if i >= 0 && !keep[i] {
			keep[i] = true
			kept++
		}
	}
	take(offered)
	take(oldestWaiting(ss, now, wait, newer))
	order := make([]int, len(ss))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int {
		switch {
		case newer(ss, i, j):
			return -1
		case newer(ss, j, i):
			return 1
		}
		return 0
	})
	for _, i := range order {
		if kept == MaxSightings {
			break
		}
		take(i)
	}
	out := make([]Sighting, 0, MaxSightings)
	for i, s := range ss {
		if keep[i] {
			out = append(out, s)
		}
	}
	return out
}

// oldestWaiting is the index of the sighting still waiting whose wait ends
// first (on a tie, the one that would be offered), or -1.
func oldestWaiting(ss []Sighting, now time.Time, wait time.Duration, newer func([]Sighting, int, int) bool) int {
	best := -1
	for i, s := range ss {
		if waited(s, now, wait) {
			continue
		}
		if best < 0 || s.FirstSeen.Before(ss[best].FirstSeen) ||
			(s.FirstSeen.Equal(ss[best].FirstSeen) && newer(ss, i, best)) {
			best = i
		}
	}
	return best
}

// withdraw clears the offer: the chosen version, its stored copy and the
// flags about it.
func withdraw(u *Update) {
	u.Candidate, u.CandidateTag, u.FirstSeen = "", "", time.Time{}
	u.Ready, u.Review, u.Blocked, u.ReadyHead = nil, false, "", ""
}

// sourceChanged marks the source as changed (history rewritten, a moved or
// deleted pinned tag, a renamed default branch, a moved or deleted
// repository): no offer, nothing remembered, until the entry is added again.
func sourceChanged(u *Update) {
	u.SourceChanged = true
	u.Sightings = nil
	u.GoneSince = time.Time{}
	withdraw(u)
}

// StateOf is what e's row shows at now, with updates checked (on) or not.
// "offer" needs the stored copy of the chosen version, its wait over by
// this clock, and a reached check less than OfferFresh ago
// (Update.LastReached) and no pending "not there" answer (Update.GoneSince);
// a clock set back before that date, no reached check for OfferFresh, or a
// pending "not there" answer turns it back into "waiting" with the same
// OfferAt (the next reached check confirms it again, or clears the mark).
// With an offer or a blocked version, a newer waiting version is not
// reported. "waiting" names the next version to be offered: one whose wait
// is over but that is not stored yet (OfferAt in the past), else the one
// still waiting whose wait ends first.
func StateOf(e Entry, on bool, now time.Time, wait time.Duration) State {
	if !on {
		return State{State: "off"}
	}
	mode, _ := FollowsOf(e)
	if mode == "" {
		return State{State: "none"}
	}
	var u Update
	if e.Update != nil {
		u = *e.Update
	}
	if u.SourceChanged {
		// Never "could not check": checks stop at a changed source (and a
		// moved or gone source did answer).
		return State{State: "source_changed"}
	}
	st := State{State: "none", Unreachable: unreachable(e, u, now)}
	switch {
	case u.Ready != nil && u.Candidate != "" && u.Ready.Commit == u.Candidate && u.Ready.Tag == u.CandidateTag &&
		!u.FirstSeen.IsZero() && !now.Before(u.FirstSeen.Add(wait)) && (mode != followBranch || u.ReadyHead != ""):
		// The date the version carries once installed is Ready.Seen (Switch puts Ready in place), so the offer names that one; FirstSeen
		// can be reset by a clock that went back, and a ready version stored with no date falls back to it.
		st.To = &Version{Commit: u.Ready.Commit, Tag: u.Ready.Tag, Seen: u.Ready.Seen}
		if st.To.Seen.IsZero() {
			st.To.Seen = u.FirstSeen
		}
		if !reachedRecently(u, now) || !u.GoneSince.IsZero() {
			// Not confirmed at the source for OfferFresh, or the source
			// last said it is not there: the row waits for the next
			// reached check, with the same date.
			st.State, st.OfferAt = "waiting", u.FirstSeen.Add(wait)
			break
		}
		st.State, st.Review = "offer", u.Review
	case u.Blocked != "":
		st.State, st.Reason = "blocked", u.Blocked
		if u.Candidate != "" {
			st.To = &Version{Commit: u.Candidate, Tag: u.CandidateTag, Seen: u.FirstSeen}
		}
	default:
		ss := slices.DeleteFunc(slices.Clone(u.Sightings), func(s Sighting) bool { return !fits(mode, s) })
		if i := nextOffered(ss, mode, now, wait); i >= 0 {
			s := ss[i]
			st.State, st.OfferAt = "waiting", s.FirstSeen.Add(wait)
			st.To = &Version{Commit: s.Commit, Tag: s.Tag, Seen: s.FirstSeen}
		}
	}
	return st
}

// reachedRecently reports a last reached check less than OfferFresh before
// now (one not after now: a stored time ahead of the clock beyond clockSkew
// confirms nothing).
func reachedRecently(u Update, now time.Time) bool {
	r := u.LastReached
	return !r.IsZero() && !r.After(now.Add(clockSkew)) && now.Sub(r) < OfferFresh
}

// fits reports a stored sighting this mode can read: a full commit id, and a
// release tag name on a tag line or no tag on a branch.
func fits(mode string, s Sighting) bool {
	if !commitRE.MatchString(s.Commit) {
		return false
	}
	switch mode {
	case followTags:
		return releaseTagRE.MatchString(s.Tag)
	case followBranch:
		return s.Tag == ""
	}
	return true
}

// nextOffered is the index of the sighting that is offered next: the one the
// next check offers when a wait is already over, else the one still waiting
// whose wait ends first; -1 when there is none.
func nextOffered(ss []Sighting, mode string, now time.Time, wait time.Duration) int {
	if mode == followFixed {
		return -1
	}
	newer := newerFunc(mode)
	best := -1
	for i, s := range ss {
		if !s.FirstSeen.IsZero() && waited(s, now, wait) && (best < 0 || newer(ss, i, best)) {
			best = i
		}
	}
	if best >= 0 {
		return best
	}
	return oldestWaiting(ss, now, wait, newer)
}

// unreachable reports a source that has not answered for UnreachableAfter,
// counted from the last reached check or, when later, from when this CuliBox
// first saw the current version (an entry not checked yet).
func unreachable(e Entry, u Update, now time.Time) bool {
	base := u.LastReached
	if s := e.SeenOf(e.Version); s.After(base) {
		base = s
	}
	return !base.IsZero() && now.Sub(base) >= UnreachableAfter
}

// BlockedNotProven is the Update.Blocked key of a candidate whose history
// could not be read far enough to prove it follows the pinned version
// (ErrNotProven). Like every Blocked key it stops fetches of that candidate
// until a newer one is chosen (Decide clears Blocked then): not sticky.
const BlockedNotProven = "not_proven"

// NotProvenWords is the <reason> of Words W14 ("<label> cannot be offered:
// <reason>.") for BlockedNotProven; the web's blocked reasons use this
// constant.
// draft (founder): proposed by the controller in the Task 6 review, shaped
// as W14's other reasons; the founder has not seen it.
const NotProvenWords = "CuliBox could not check how it connects to the one you have"

// FetchFailed applies to u what a failed Fetcher.Version of its offered
// candidate means, and reports whether err was one of the history answers:
//   - ErrNotProven: the candidate is blocked with BlockedNotProven (never a
//     warning).
//   - ErrNotAncestor: the source changed (sticky until the entry is added
//     again).
//   - ErrOfferGone: the offered sighting is dropped and the offer withdrawn;
//     the next check offers the next waited one, if any.
//
// Any other error leaves u as it is and answers false: a *Refusal is the
// caller's to map to its Blocked key, anything else is tried again later.
func (u *Update) FetchFailed(err error) bool {
	switch {
	case errors.Is(err, ErrNotProven):
		u.Ready, u.Review, u.ReadyHead = nil, false, ""
		u.Blocked = BlockedNotProven
	case errors.Is(err, ErrNotAncestor):
		sourceChanged(u)
	case errors.Is(err, ErrOfferGone):
		c, tag := u.Candidate, u.CandidateTag
		u.Sightings = slices.DeleteFunc(u.Sightings, func(s Sighting) bool { return s.Commit == c && s.Tag == tag })
		if len(u.Sightings) == 0 {
			u.Sightings = nil
		}
		withdraw(u)
	default:
		return false
	}
	return true
}
