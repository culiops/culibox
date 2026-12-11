package library

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var updDay0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// at is day n (fractions allowed) after updDay0.
func at(n float64) time.Time { return updDay0.Add(time.Duration(n * float64(24*time.Hour))) }

// hexOf is a distinct full commit id per i.
func hexOf(i int) string { return fmt.Sprintf("%040x", 0x1000+i) }

const updWait = DefaultUpdateWait

func gitEntry(f *Follows, commit, tag string) Entry {
	return Entry{
		Name: "review", Kind: KindSkill, Origin: OriginAdded,
		Source:  Source{Type: "git", Repo: "github.com/o/r", Path: "skills/review", Follows: f},
		Version: Version{Commit: commit, Tag: tag},
		Added:   &Added{At: updDay0, By: "web"},
	}
}

// tagLine follows the release tags, pinned at tag on commit.
func tagLine(tag, commit string) Entry {
	return gitEntry(&Follows{Kind: "tag", Name: tag}, commit, tag)
}

// branchLine follows the default branch name, pinned at commit.
func branchLine(name, commit string) Entry {
	return gitEntry(&Follows{Kind: "branch", Name: name}, commit, "")
}

// lt lists lightweight tags: name, commit pairs.
func lt(pairs ...string) []RemoteRef {
	var out []RemoteRef
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, RemoteRef{Name: pairs[i], Object: pairs[i+1], Commit: pairs[i+1]})
	}
	return out
}

func withTags(tags ...RemoteRef) RemoteRefs {
	return RemoteRefs{HeadBranch: "main", Head: hexOf(999), Tags: tags}
}

func onHead(branch, head string) RemoteRefs { return RemoteRefs{HeadBranch: branch, Head: head} }

func sg(commit, tag string, first time.Time) Sighting {
	return Sighting{Commit: commit, Tag: tag, FirstSeen: first}
}

func withUpdate(e Entry, u Update) Entry { e.Update = &u; return e }

// lastObs is what the last step of an entry saw (step fills the days in
// between with it).
var lastObs = map[*Entry]struct {
	reach Reach
	refs  RemoteRefs
}{}

// step runs one check and stores its bookkeeping in e, as the pass does.
// The pass checks every day: when the last step reached the source and this
// one is more than OfferFresh after it, the days in between are checked
// first with what the last step saw (the source unchanged meanwhile), so a
// test that jumps days does not trip the gap rule. A test of the gap rule
// steps with ReachDown in between, or calls Decide itself.
func step(e *Entry, reach Reach, refs RemoteRefs, now time.Time) Plan {
	if prev, ok := lastObs[e]; ok && prev.reach == ReachOK && e.Update != nil {
		for t := e.Update.LastReached.Add(CheckEvery); now.Sub(e.Update.LastReached) > OfferFresh && t.Before(now); t = t.Add(CheckEvery) {
			u := Decide(*e, prev.reach, prev.refs, t, updWait).Update
			e.Update = &u
		}
	}
	lastObs[e] = struct {
		reach Reach
		refs  RemoteRefs
	}{reach, refs}
	p := Decide(*e, reach, refs, now, updWait)
	u := p.Update
	e.Update = &u
	return p
}

func tagsOf(ss []Sighting) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Tag)
	}
	return out
}

func commitsOf(ss []Sighting) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Commit)
	}
	return out
}

func noOffer(t *testing.T, u Update) {
	t.Helper()
	if u.Candidate != "" || u.CandidateTag != "" || !u.FirstSeen.IsZero() || u.Ready != nil || u.Review || u.Blocked != "" {
		t.Fatalf("offer not withdrawn: %+v", u)
	}
}

func readyOf(commit, tag string) *Version {
	return &Version{Commit: commit, Tag: tag, Inventory: &Inventory{}}
}

func TestDecide(t *testing.T) {
	pin, x, y, z := hexOf(1), hexOf(2), hexOf(3), hexOf(4)
	now := at(20)
	tagE := tagLine("v1.2.0", pin)
	brE := branchLine("main", pin)
	refBranch := gitEntry(&Follows{Kind: "ref", Name: "dev"}, pin, "")
	fixed := gitEntry(&Follows{Kind: "ref", Name: "nightly"}, pin, "nightly")
	pinTags := lt("v1.2.0", pin)
	offered := Update{
		Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), CheckedAt: at(19), LastReached: at(19),
		Ready: readyOf(x, "v1.3.0"), Review: true,
		Sightings: []Sighting{sg(x, "v1.3.0", at(1)), sg(y, "v1.4.0", at(10))},
	}

	cases := []struct {
		name  string
		e     Entry
		reach Reach
		refs  RemoteRefs
		now   time.Time
		check func(t *testing.T, p Plan)
	}{
		// Reach.
		{"reach moved sets source changed, withdraws ready, clears sightings", withUpdate(tagE, offered), ReachMoved, RemoteRefs{}, now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged || p.Update.Sightings != nil || p.Fetch != nil {
					t.Fatalf("got %+v", p)
				}
				noOffer(t, p.Update)
				if !p.Update.CheckedAt.Equal(now) || !p.Update.LastReached.Equal(at(19)) {
					t.Fatalf("times %v %v", p.Update.CheckedAt, p.Update.LastReached)
				}
			}},
		{"one reach gone only marks the entry", withUpdate(brE, offered), ReachGone, RemoteRefs{}, now,
			func(t *testing.T, p Plan) {
				want := offered
				want.CheckedAt, want.GoneSince = now, now
				if !equalUpdate(p.Update, want) || p.Fetch != nil {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"reach gone a day after a pending one sets source changed", withUpdate(brE, func() Update { u := offered; u.GoneSince = at(19); return u }()), ReachGone, RemoteRefs{}, now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged || p.Update.Sightings != nil || p.Update.Ready != nil || !p.Update.GoneSince.IsZero() {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"source changed is sticky: only CheckedAt changes", withUpdate(tagE, Update{SourceChanged: true, CheckedAt: at(1), LastReached: at(1), WentBackFrom: z}),
			ReachOK, withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				want := Update{SourceChanged: true, CheckedAt: now, LastReached: at(1), WentBackFrom: z}
				if !equalUpdate(p.Update, want) || p.Fetch != nil {
					t.Fatalf("got %+v, want %+v", p.Update, want)
				}
			}},
		{"reach down changes only CheckedAt, not LastReached or sightings", withUpdate(tagE, offered), ReachDown, RemoteRefs{}, now,
			func(t *testing.T, p Plan) {
				want := offered
				want.CheckedAt = now
				if !equalUpdate(p.Update, want) || p.Fetch != nil {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"an unknown reach value learns nothing", withUpdate(tagE, offered), Reach(0), withTags(pinTags...), now,
			func(t *testing.T, p Plan) {
				want := offered
				want.CheckedAt = now
				if !equalUpdate(p.Update, want) || p.Fetch != nil {
					t.Fatalf("got %+v", p.Update)
				}
			}},

		{"an entry that follows nothing keeps its bookkeeping as it is", withUpdate(gitEntry(nil, pin, ""), Update{CheckedAt: at(3), Sightings: []Sighting{sg(x, "", at(1))}}),
			ReachOK, onHead("main", x), now,
			func(t *testing.T, p Plan) {
				want := Update{CheckedAt: at(3), Sightings: []Sighting{sg(x, "", at(1))}}
				if !equalUpdate(p.Update, want) || p.Fetch != nil {
					t.Fatalf("got %+v", p)
				}
			}},
		{"an entry that follows nothing and was never checked gets no bookkeeping", gitEntry(nil, pin, ""), ReachOK, onHead("main", x), now,
			func(t *testing.T, p Plan) {
				if !equalUpdate(p.Update, Update{}) || p.Fetch != nil {
					t.Fatalf("got %+v", p)
				}
			}},
		{"branch: a source that names no HEAD branch is like no answer", withUpdate(brE, offered), ReachOK, onHead("", z), now,
			func(t *testing.T, p Plan) {
				want := offered
				want.CheckedAt = now
				if !equalUpdate(p.Update, want) || p.Fetch != nil {
					t.Fatalf("got %+v, want %+v", p.Update, want)
				}
			}},

		// Pinned still there.
		{"tags: the pinned tag deleted sets source changed", withUpdate(tagE, offered), ReachOK, withTags(lt("v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged || p.Update.Sightings != nil || p.Fetch != nil {
					t.Fatalf("got %+v", p)
				}
				noOffer(t, p.Update)
				if !p.Update.LastReached.Equal(now) {
					t.Fatal("a reached check sets LastReached")
				}
			}},
		{"tags: the pinned tag moved sets source changed", tagE, ReachOK, withTags(lt("v1.2.0", z, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"tags: an annotated pinned tag compares its peeled commit", tagE, ReachOK,
			withTags(RemoteRef{Name: "v1.2.0", Object: z, Commit: pin}), now,
			func(t *testing.T, p Plan) {
				if p.Update.SourceChanged {
					t.Fatal("the peeled commit is the pinned one")
				}
			}},
		{"fixed: the pinned tag moved sets source changed", fixed, ReachOK, withTags(lt("nightly", x)...), now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"fixed: the pinned tag deleted sets source changed", fixed, ReachOK, withTags(), now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"fixed: release tags are never sighted", fixed, ReachOK, withTags(lt("nightly", pin, "v9.0.0", x)...), now,
			func(t *testing.T, p Plan) {
				if p.Update.SourceChanged || p.Update.Sightings != nil || p.Fetch != nil {
					t.Fatalf("got %+v", p)
				}
			}},
		{"branch: a renamed default branch sets source changed", withUpdate(brE, Update{Sightings: []Sighting{sg(x, "", at(1))}}), ReachOK, onHead("trunk", x), now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged || p.Update.Sightings != nil {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"branch: a source with no head commit sets source changed", brE, ReachOK, onHead("main", ""), now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"ref branch: a deleted branch sets source changed", refBranch, ReachOK,
			RemoteRefs{HeadBranch: "main", Head: z, Heads: lt("main", z)}, now,
			func(t *testing.T, p Plan) {
				if !p.Update.SourceChanged {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"ref branch: the listed branch's head is sighted, not HEAD's", refBranch, ReachOK,
			RemoteRefs{HeadBranch: "main", Head: z, Heads: lt("main", z, "dev", x)}, now,
			func(t *testing.T, p Plan) {
				if p.Update.SourceChanged || !slices.Equal(commitsOf(p.Update.Sightings), []string{x}) {
					t.Fatalf("got %+v", p.Update)
				}
			}},

		// Sightings, tags.
		{"tags: only release tags strictly newer than the pin are sighted, first seen now", tagE, ReachOK,
			withTags(lt("v1.1.9", z, "v1.2.0", pin, "1.2.0", y, "v1.10.0", x, "v1.3.0", y)...), now,
			func(t *testing.T, p Plan) {
				want := []Sighting{sg(y, "v1.3.0", now), sg(x, "v1.10.0", now)}
				if !slices.Equal(p.Update.Sightings, want) {
					t.Fatalf("got %+v, want %+v", p.Update.Sightings, want)
				}
			}},
		{"tags: the same tag on the same commit keeps its first sighting", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", at(10))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if !slices.Equal(p.Update.Sightings, []Sighting{sg(x, "v1.3.0", at(10))}) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"tags: a tag no longer listed is dropped", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", at(10)), sg(y, "v1.4.0", at(11))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.4.0", y)...), now,
			func(t *testing.T, p Plan) {
				if !slices.Equal(p.Update.Sightings, []Sighting{sg(y, "v1.4.0", at(11))}) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"tags: a tag moved to another commit is a new sighting with a new clock", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", at(1))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", y)...), now,
			func(t *testing.T, p Plan) {
				if !slices.Equal(p.Update.Sightings, []Sighting{sg(y, "v1.3.0", now)}) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
				noOffer(t, p.Update)
			}},
		{"tags: a tag on the commit gone back from is not sighted", withUpdate(tagE, Update{WentBackFrom: x}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x, "v1.3.1", x, "v1.4.0", y)...), now,
			func(t *testing.T, p Plan) {
				if !slices.Equal(tagsOf(p.Update.Sightings), []string{"v1.4.0"}) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"tags: a newer tag on the pinned commit is not sighted", tagE, ReachOK,
			withTags(lt("v1.2.0", pin, "v1.2.1", pin)...), now,
			func(t *testing.T, p Plan) {
				if p.Update.Sightings != nil {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},

		// Sightings, branch.
		{"branch: a new head is appended with first seen now", withUpdate(brE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", at(5))}}), ReachOK, onHead("main", y), now,
			func(t *testing.T, p Plan) {
				want := []Sighting{sg(x, "", at(5)), sg(y, "", now)}
				if !slices.Equal(p.Update.Sightings, want) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"branch: the newest remembered head again is not appended", withUpdate(brE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", at(15)), sg(y, "", at(16))}}), ReachOK, onHead("main", y), now,
			func(t *testing.T, p Plan) {
				want := []Sighting{sg(x, "", at(15)), sg(y, "", at(16))}
				if !slices.Equal(p.Update.Sightings, want) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"branch: an older remembered head as the head again is not appended twice", withUpdate(brE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", at(15)), sg(y, "", at(16))}}), ReachOK, onHead("main", x), now,
			func(t *testing.T, p Plan) {
				want := []Sighting{sg(x, "", at(15)), sg(y, "", at(16))}
				if !slices.Equal(p.Update.Sightings, want) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"branch: a head on the commit gone back from is not appended", withUpdate(brE, Update{WentBackFrom: x}), ReachOK, onHead("main", x), now,
			func(t *testing.T, p Plan) {
				if p.Update.Sightings != nil {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"branch: older remembered heads stay while only the head is listed", withUpdate(brE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", at(15)), sg(y, "", at(16))}}), ReachOK, onHead("main", z), now,
			func(t *testing.T, p Plan) {
				if !slices.Equal(commitsOf(p.Update.Sightings), []string{x, y, z}) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"branch: the head back on the pinned commit clears every sighting", withUpdate(brE, offered), ReachOK, onHead("main", pin), now,
			func(t *testing.T, p Plan) {
				if p.Update.Sightings != nil || p.Fetch != nil || p.Update.SourceChanged {
					t.Fatalf("got %+v", p)
				}
				noOffer(t, p.Update)
			}},

		// Which version is offered.
		{"tags: the waited sighting with the highest numbers is offered", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(y, "v1.10.0", at(2)), sg(x, "v1.9.0", at(1)), sg(z, "v1.11.0", at(10))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.9.0", x, "v1.10.0", y, "v1.11.0", z)...), now,
			func(t *testing.T, p Plan) {
				u := p.Update
				if u.Candidate != y || u.CandidateTag != "v1.10.0" || !u.FirstSeen.Equal(at(2)) {
					t.Fatalf("got %+v", u)
				}
				if !slices.Equal(tagsOf(u.Sightings), []string{"v1.10.0", "v1.11.0"}) {
					t.Fatalf("sightings %+v", u.Sightings)
				}
			}},
		{"tags: equal numbers go to the greater name, not the listing order", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(y, "v1.3.0", at(1)), sg(x, "1.3.0", at(1))}}), ReachOK,
			withTags(lt("v1.3.0", y, "v1.2.0", pin, "1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if p.Update.CandidateTag != "v1.3.0" || p.Update.Candidate != y {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"branch: the waited sighting seen last is offered", withUpdate(brE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", at(1)), sg(y, "", at(4)), sg(z, "", at(12))}}), ReachOK, onHead("main", z), now,
			func(t *testing.T, p Plan) {
				u := p.Update
				if u.Candidate != y || u.CandidateTag != "" || !u.FirstSeen.Equal(at(4)) {
					t.Fatalf("got %+v", u)
				}
				if !slices.Equal(commitsOf(u.Sightings), []string{y, z}) {
					t.Fatalf("older than the offered one stays: %+v", u.Sightings)
				}
			}},
		{"a newer waited version takes over: Ready, Review and Blocked go", withUpdate(tagE, Update{
			Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), Ready: readyOf(x, "v1.3.0"), Review: true, Blocked: "x", CheckedAt: at(19),
			Sightings: []Sighting{sg(x, "v1.3.0", at(1)), sg(y, "v1.4.0", at(5))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x, "v1.4.0", y)...), now,
			func(t *testing.T, p Plan) {
				u := p.Update
				if u.Candidate != y || u.CandidateTag != "v1.4.0" || !u.FirstSeen.Equal(at(5)) || u.Ready != nil || u.Review || u.Blocked != "" {
					t.Fatalf("got %+v", u)
				}
				if !slices.Equal(tagsOf(u.Sightings), []string{"v1.4.0"}) {
					t.Fatalf("the older sighting stays: %+v", u.Sightings)
				}
			}},
		{"the same offer keeps Ready, Review and Blocked", withUpdate(tagE, Update{
			Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), Ready: readyOf(x, "v1.3.0"), Review: true, CheckedAt: at(19),
			Sightings: []Sighting{sg(x, "v1.3.0", at(1))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				u := p.Update
				if u.Candidate != x || u.Ready == nil || !u.Review || p.Fetch != nil {
					t.Fatalf("got %+v", p)
				}
			}},
		{"the same commit under another tag is another offer", withUpdate(tagE, Update{
			Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), Ready: readyOf(x, "v1.3.0"), CheckedAt: at(19),
			Sightings: []Sighting{sg(x, "v1.3.0", at(1)), sg(x, "v1.3.1", at(2))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x, "v1.3.1", x)...), now,
			func(t *testing.T, p Plan) {
				u := p.Update
				if u.CandidateTag != "v1.3.1" || u.Ready != nil || p.Fetch == nil {
					t.Fatalf("got %+v", p)
				}
			}},
		{"no waited sighting: no candidate, Ready withdrawn", withUpdate(tagE, Update{
			Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), Ready: readyOf(x, "v1.3.0"), Blocked: "b", CheckedAt: at(19),
			Sightings: []Sighting{sg(x, "v1.3.0", at(1)), sg(y, "v1.4.0", at(10))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.4.0", y)...), now,
			func(t *testing.T, p Plan) {
				noOffer(t, p.Update)
				if p.Fetch != nil || !slices.Equal(tagsOf(p.Update.Sightings), []string{"v1.4.0"}) {
					t.Fatalf("got %+v", p)
				}
			}},
		{"a sighting is offered exactly when its wait ends, not a moment before", withUpdate(tagE, Update{CheckedAt: at(13), LastReached: at(13), Sightings: []Sighting{sg(x, "v1.3.0", at(0))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), at(14).Add(-time.Nanosecond),
			func(t *testing.T, p Plan) {
				noOffer(t, p.Update)
				p2 := Decide(withUpdate(tagE, Update{CheckedAt: at(13), LastReached: at(13), Sightings: []Sighting{sg(x, "v1.3.0", at(0))}}), ReachOK,
					withTags(lt("v1.2.0", pin, "v1.3.0", x)...), at(14), updWait)
				if p2.Update.Candidate != x {
					t.Fatalf("at day 14: %+v", p2.Update)
				}
			}},

		// Bound.
		{"bound: the offered, the oldest waiting and the 14 newest are kept", withUpdate(brE, Update{CheckedAt: at(19), Sightings: boundSightings()}), ReachOK, onHead("main", hexOf(119)), now,
			func(t *testing.T, p Plan) {
				got := commitsOf(p.Update.Sightings)
				if len(got) != MaxSightings {
					t.Fatalf("kept %d: %v", len(got), got)
				}
				// Offered: hexOf(100) (seen day 5, the last waited); oldest
				// waiting: hexOf(101) (day 6.1); newest 14: hexOf(106..119).
				want := []string{hexOf(100), hexOf(101)}
				for i := 106; i <= 119; i++ {
					want = append(want, hexOf(i))
				}
				if !slices.Equal(got, want) {
					t.Fatalf("kept %v\nwant %v", got, want)
				}
				if p.Update.Candidate != hexOf(100) || !p.Update.Sightings[1].FirstSeen.Equal(at(6.1)) {
					t.Fatalf("got %+v", p.Update)
				}
			}},

		// Clock.
		{"clock: a lost first sighting becomes now", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", time.Time{})}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if !slices.Equal(p.Update.Sightings, []Sighting{sg(x, "v1.3.0", now)}) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
				noOffer(t, p.Update)
			}},
		{"clock: a first sighting after now plus the skew becomes now", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", now.Add(clockSkew+time.Second)), sg(y, "v1.4.0", now.Add(clockSkew))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x, "v1.4.0", y)...), now,
			func(t *testing.T, p Plan) {
				want := []Sighting{sg(x, "v1.3.0", now), sg(y, "v1.4.0", now.Add(clockSkew))}
				if !slices.Equal(p.Update.Sightings, want) {
					t.Fatalf("got %+v", p.Update.Sightings)
				}
			}},
		{"clock: now before the last check minus the skew restarts every wait and withdraws the offer", withUpdate(tagE, Update{
			Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), Ready: readyOf(x, "v1.3.0"), CheckedAt: now.Add(clockSkew + time.Second),
			Sightings: []Sighting{sg(x, "v1.3.0", at(1)), sg(y, "v1.4.0", at(2))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x, "v1.4.0", y)...), now,
			func(t *testing.T, p Plan) {
				want := []Sighting{sg(x, "v1.3.0", now), sg(y, "v1.4.0", now)}
				if !slices.Equal(p.Update.Sightings, want) || p.Fetch != nil {
					t.Fatalf("got %+v", p)
				}
				noOffer(t, p.Update)
			}},
		{"clock: going back within the skew is not a clock change", withUpdate(tagE, Update{
			CheckedAt: now.Add(clockSkew), Sightings: []Sighting{sg(x, "v1.3.0", at(1))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if p.Update.Candidate != x || !p.Update.Sightings[0].FirstSeen.Equal(at(1)) {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"clock: a clock moved forward is accepted", withUpdate(tagE, Update{CheckedAt: at(1), Sightings: []Sighting{sg(x, "v1.3.0", at(1))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), at(300),
			func(t *testing.T, p Plan) {
				if p.Update.Candidate != x || !p.Update.FirstSeen.Equal(at(1)) {
					t.Fatalf("got %+v", p.Update)
				}
			}},

		// Fetch.
		{"fetch: a tag is fetched by name, its object and peeled commit", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", at(1))}}), ReachOK,
			withTags(RemoteRef{Name: "v1.2.0", Object: pin, Commit: pin}, RemoteRef{Name: "v1.3.0", Object: z, Commit: x}), now,
			func(t *testing.T, p Plan) {
				want := FetchWant{Ref: "refs/tags/v1.3.0", Object: z, Commit: x, Tag: "v1.3.0", Offer: x}
				if p.Fetch == nil || *p.Fetch != want {
					t.Fatalf("got %+v, want %+v", p.Fetch, want)
				}
			}},
		{"fetch: a branch is fetched by name at its head, offering an older head", withUpdate(brE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", at(1)), sg(y, "", at(15))}}), ReachOK, onHead("main", z), now,
			func(t *testing.T, p Plan) {
				want := FetchWant{Ref: "refs/heads/main", Object: z, Commit: z, Offer: x, Ancestor: pin}
				if p.Fetch == nil || *p.Fetch != want {
					t.Fatalf("got %+v, want %+v", p.Fetch, want)
				}
			}},
		{"fetch: a ref branch is fetched by its own name", withUpdate(refBranch, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", at(1))}}), ReachOK,
			RemoteRefs{HeadBranch: "main", Head: z, Heads: lt("main", z, "dev", x)}, now,
			func(t *testing.T, p Plan) {
				want := FetchWant{Ref: "refs/heads/dev", Object: x, Commit: x, Offer: x, Ancestor: pin}
				if p.Fetch == nil || *p.Fetch != want {
					t.Fatalf("got %+v, want %+v", p.Fetch, want)
				}
			}},
		{"fetch: none while Ready is stored", withUpdate(tagE, Update{Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), Ready: readyOf(x, "v1.3.0"), CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", at(1))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if p.Fetch != nil {
					t.Fatalf("got %+v", p.Fetch)
				}
			}},
		{"fetch: none while the offer is blocked", withUpdate(tagE, Update{Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), Blocked: "b", CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", at(1))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if p.Fetch != nil || p.Update.Blocked != "b" {
					t.Fatalf("got %+v", p)
				}
			}},
		{"fetch: none when nothing has waited", withUpdate(tagE, Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.3.0", at(10))}}), ReachOK,
			withTags(lt("v1.2.0", pin, "v1.3.0", x)...), now,
			func(t *testing.T, p Plan) {
				if p.Fetch != nil {
					t.Fatalf("got %+v", p.Fetch)
				}
			}},

		// Bookkeeping.
		{"a reached check sets CheckedAt and LastReached to now", withUpdate(tagE, Update{CheckedAt: at(3), LastReached: at(2)}), ReachOK,
			withTags(pinTags...), now,
			func(t *testing.T, p Plan) {
				if !p.Update.CheckedAt.Equal(now) || !p.Update.LastReached.Equal(now) {
					t.Fatalf("got %+v", p.Update)
				}
			}},
		{"an entry never checked starts its bookkeeping", tagE, ReachOK, withTags(pinTags...), now,
			func(t *testing.T, p Plan) {
				want := Update{CheckedAt: now, LastReached: now}
				if !equalUpdate(p.Update, want) {
					t.Fatalf("got %+v", p.Update)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if mode, _ := FollowsOf(c.e); mode != "" && c.e.Update != nil && c.e.Update.LastReached.IsZero() && len(c.e.Update.Sightings) > 0 {
				u := c.e.Update
				// These cases are about one daily check: their sightings were
				// seen at a check the day before (the gap rule has its own
				// tests).
				c.e = withUpdate(c.e, *cloneUpdate(u))
				c.e.Update.LastReached = c.now.Add(-CheckEvery)
			}
			before := cloneUpdate(c.e.Update)
			c.check(t, Decide(c.e, c.reach, c.refs, c.now, updWait))
			if !equalUpdatePtr(before, c.e.Update) {
				t.Fatal("Decide wrote through the entry's Update")
			}
		})
	}
}

// boundSightings is 20 remembered heads of one branch: hexOf(100) seen on
// day 5 (waited by day 20), then hexOf(101..119) from day 6.1 on, one every
// 0.7 days (still waiting on day 20), plus an older waited head hexOf(99).
func boundSightings() []Sighting {
	ss := []Sighting{sg(hexOf(99), "", at(4)), sg(hexOf(100), "", at(5))}
	for i := 101; i <= 118; i++ {
		ss = append(ss, sg(hexOf(i), "", at(6.1+0.7*float64(i-101))))
	}
	return ss
}

func cloneUpdate(u *Update) *Update {
	if u == nil {
		return nil
	}
	c := *u
	c.Sightings = slices.Clone(u.Sightings)
	if u.Ready != nil {
		r := *u.Ready
		c.Ready = &r
	}
	return &c
}

func equalUpdatePtr(a, b *Update) bool {
	if a == nil || b == nil {
		return a == b
	}
	return equalUpdate(*a, *b)
}

func equalUpdate(a, b Update) bool {
	if (a.Ready == nil) != (b.Ready == nil) || (a.Ready != nil && (a.Ready.Commit != b.Ready.Commit || a.Ready.Tag != b.Ready.Tag)) {
		return false
	}
	a.Ready, b.Ready = nil, nil
	as, bs := a.Sightings, b.Sightings
	a.Sightings, b.Sightings = nil, nil
	return a.Candidate == b.Candidate && a.CandidateTag == b.CandidateTag && a.FirstSeen.Equal(b.FirstSeen) &&
		a.SourceChanged == b.SourceChanged && a.CheckedAt.Equal(b.CheckedAt) && a.LastReached.Equal(b.LastReached) &&
		a.Review == b.Review && a.Blocked == b.Blocked && a.WentBackFrom == b.WentBackFrom && a.ReadyHead == b.ReadyHead &&
		a.GoneSince.Equal(b.GoneSince) && slices.Equal(as, bs)
}

func TestDecideTagSpellings(t *testing.T) {
	pin := hexOf(1)
	plain := []RemoteRef{
		{Name: "v1.2.3-rc1", Object: hexOf(10), Commit: hexOf(10)},
		{Name: "1.2.3rc1", Object: hexOf(11), Commit: hexOf(11)},
		{Name: "v1.2.3+build", Object: hexOf(12), Commit: hexOf(12)},
		{Name: "V1.2.3", Object: hexOf(13), Commit: hexOf(13)},
		{Name: "v1.2", Object: hexOf(14), Commit: hexOf(14)},
		{Name: "v1.2.3.4", Object: hexOf(15), Commit: hexOf(15)},
		{Name: "v１.2.3", Object: hexOf(16), Commit: hexOf(16)},
		{Name: "v01.02.03", Object: hexOf(17), Commit: hexOf(17)},
		{Name: "v1.2.3", Object: hexOf(18), Commit: hexOf(18)},
		{Name: "v1.0.0", Object: pin, Commit: pin},
	}
	for _, order := range []string{"listed", "reversed"} {
		t.Run(order, func(t *testing.T) {
			tags := slices.Clone(plain)
			if order == "reversed" {
				slices.Reverse(tags)
			}
			e := tagLine("v1.0.0", pin)
			step(&e, ReachOK, withTags(tags...), at(0))
			if got := tagsOf(e.Update.Sightings); !slices.Equal(got, []string{"v01.02.03", "v1.2.3"}) {
				t.Fatalf("sighted %v: only plain release names count", got)
			}
			p := step(&e, ReachOK, withTags(tags...), at(14))
			if e.Update.CandidateTag != "v1.2.3" || e.Update.Candidate != hexOf(18) || p.Fetch == nil || p.Fetch.Commit != hexOf(18) {
				t.Fatalf("offered %q %q: equal numbers go to the greater name", e.Update.CandidateTag, e.Update.Candidate)
			}
		})
	}
	t.Run("a 30-digit major is a release name and the highest", func(t *testing.T) {
		big := strings.Repeat("9", 30) + ".0.0"
		e := tagLine("v1.0.0", pin)
		tags := append(slices.Clone(plain), RemoteRef{Name: big, Object: hexOf(20), Commit: hexOf(20)})
		step(&e, ReachOK, withTags(tags...), at(0))
		step(&e, ReachOK, withTags(tags...), at(14))
		if e.Update.CandidateTag != big {
			t.Fatalf("offered %q", e.Update.CandidateTag)
		}
	})
}

func TestDecideNewerVersionNeverResetsOlder(t *testing.T) {
	pin, a, b := hexOf(1), hexOf(2), hexOf(3)
	e := tagLine("v1.3.0", pin)
	for d := 0; d <= 21; d++ {
		tags := lt("v1.3.0", pin, "v1.4.0", a)
		if d >= 7 {
			tags = append(tags, lt("v1.5.0", b)...)
		}
		step(&e, ReachOK, withTags(tags...), at(float64(d)))
		u := e.Update
		switch {
		case d < 14:
			if u.Candidate != "" {
				t.Fatalf("day %d: offered %q before its wait", d, u.CandidateTag)
			}
		case d < 21:
			if u.CandidateTag != "v1.4.0" || !u.FirstSeen.Equal(at(0)) {
				t.Fatalf("day %d: offered %q seen %v, want v1.4.0 seen day 0", d, u.CandidateTag, u.FirstSeen)
			}
		default:
			if u.CandidateTag != "v1.5.0" || !u.FirstSeen.Equal(at(7)) {
				t.Fatalf("day %d: offered %q seen %v, want v1.5.0 seen day 7", d, u.CandidateTag, u.FirstSeen)
			}
		}
	}
}

func TestDecideWeeklyReleasesStillOffered(t *testing.T) {
	pin := hexOf(1)
	e := tagLine("v1.0.0", pin)
	published := map[string]time.Time{}
	tags := lt("v1.0.0", pin)
	for d := 0; d <= 56; d++ {
		if d%7 == 0 {
			name := fmt.Sprintf("v1.%d.0", d/7+1)
			tags = append(tags, lt(name, hexOf(100+d))...)
			published[name] = at(float64(d))
		}
		now := at(float64(d))
		step(&e, ReachOK, withTags(tags...), now)
		u := e.Update
		if d < 14 {
			if u.Candidate != "" {
				t.Fatalf("day %d: offered %q too early", d, u.CandidateTag)
			}
			continue
		}
		if u.Candidate == "" {
			t.Fatalf("day %d: no offer", d)
		}
		if now.Sub(published[u.CandidateTag]) < updWait || now.Sub(u.FirstSeen) < updWait {
			t.Fatalf("day %d: offered %q first seen %v, waited less than 14 days", d, u.CandidateTag, u.FirstSeen)
		}
		if len(u.Sightings) > MaxSightings {
			t.Fatalf("day %d: %d sightings", d, len(u.Sightings))
		}
	}
}

func TestDecideTagDeletedThenBack(t *testing.T) {
	pin, x := hexOf(1), hexOf(2)
	e := tagLine("v1.0.0", pin)
	with := withTags(lt("v1.0.0", pin, "v1.1.0", x)...)
	without := withTags(lt("v1.0.0", pin)...)
	step(&e, ReachOK, with, at(0))
	step(&e, ReachOK, without, at(3))
	if e.Update.Sightings != nil {
		t.Fatalf("day 3: %+v", e.Update.Sightings)
	}
	step(&e, ReachOK, with, at(5))
	if got := e.Update.Sightings; len(got) != 1 || !got[0].FirstSeen.Equal(at(5)) {
		t.Fatalf("day 5: %+v, want first seen day 5", got)
	}
	step(&e, ReachOK, with, at(14))
	if e.Update.Candidate != "" {
		t.Fatal("day 14: offered with the clock of a version that left the source")
	}
	step(&e, ReachOK, with, at(19))
	if e.Update.Candidate != x {
		t.Fatal("day 19: not offered")
	}
}

func TestDecideTagMovedDuringWait(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	e := tagLine("v1.0.0", pin)
	step(&e, ReachOK, withTags(lt("v1.0.0", pin, "v1.1.0", x)...), at(0))
	moved := withTags(lt("v1.0.0", pin, "v1.1.0", y)...)
	step(&e, ReachOK, moved, at(10))
	if got := e.Update.Sightings; !slices.Equal(got, []Sighting{sg(y, "v1.1.0", at(10))}) {
		t.Fatalf("day 10: %+v", got)
	}
	step(&e, ReachOK, moved, at(14))
	if e.Update.Candidate != "" {
		t.Fatal("day 14: a moved tag kept the old commit's clock")
	}
	p := step(&e, ReachOK, moved, at(24))
	if e.Update.Candidate != y || p.Fetch == nil || p.Fetch.Commit != y {
		t.Fatalf("day 24: %+v", e.Update)
	}
}

func TestDecideShrinkThenGrow(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	e := tagLine("v1.3.0", pin)
	onX := withTags(lt("v1.3.0", pin, "v1.4.0", x)...)
	step(&e, ReachOK, onX, at(0))
	step(&e, ReachOK, onX, at(14))
	if e.Update.Candidate != x {
		t.Fatalf("day 14: %+v", e.Update)
	}
	e.Update.Ready = readyOf(x, "v1.4.0") // the pass fetched and stored it
	onY := withTags(lt("v1.3.0", pin, "v1.4.0", y)...)
	p := step(&e, ReachOK, onY, at(15))
	noOffer(t, *e.Update)
	if p.Fetch != nil || !slices.Equal(e.Update.Sightings, []Sighting{sg(y, "v1.4.0", at(15))}) {
		t.Fatalf("day 15: %+v %+v", e.Update, p.Fetch)
	}
	if s := StateOf(e, true, at(15), updWait); s.State != "waiting" || s.To.Commit != y || !s.OfferAt.Equal(at(29)) {
		t.Fatalf("day 15 state: %+v", s)
	}
	step(&e, ReachOK, onY, at(28.9))
	if e.Update.Candidate != "" {
		t.Fatal("day 28.9: offered before y waited")
	}
	step(&e, ReachOK, onY, at(29))
	if e.Update.Candidate != y {
		t.Fatal("day 29: y not offered")
	}
}

func TestDecideOfferMovesToNewerWaited(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	e := tagLine("v1.3.0", pin)
	step(&e, ReachOK, withTags(lt("v1.3.0", pin, "v1.4.0", x)...), at(0))
	both := withTags(lt("v1.3.0", pin, "v1.4.0", x, "v1.5.0", y)...)
	step(&e, ReachOK, both, at(3))
	step(&e, ReachOK, both, at(14))
	e.Update.Ready, e.Update.Review = readyOf(x, "v1.4.0"), true
	if s := StateOf(e, true, at(14), updWait); s.State != "offer" || s.To.Commit != x {
		t.Fatalf("day 14: %+v", s)
	}
	p := step(&e, ReachOK, both, at(17))
	u := e.Update
	if u.Candidate != y || u.Ready != nil || u.Review || !slices.Equal(tagsOf(u.Sightings), []string{"v1.5.0"}) {
		t.Fatalf("day 17: %+v", u)
	}
	if p.Fetch == nil || p.Fetch.Commit != y {
		t.Fatalf("day 17 fetch: %+v", p.Fetch)
	}
}

func TestDecideBranchOneHeadPerCheck(t *testing.T) {
	pin, a, b, c := hexOf(1), hexOf(2), hexOf(3), hexOf(4)
	e := branchLine("main", pin)
	for i, head := range []string{a, b, c, c} {
		step(&e, ReachOK, onHead("main", head), at(2).Add(time.Duration(i)*time.Hour))
	}
	want := []Sighting{sg(a, "", at(2)), sg(b, "", at(2).Add(time.Hour)), sg(c, "", at(2).Add(2*time.Hour))}
	if !slices.Equal(e.Update.Sightings, want) {
		t.Fatalf("got %+v\nwant %+v", e.Update.Sightings, want)
	}
}

func TestDecideBranchBackToPinnedClears(t *testing.T) {
	pin, a, b := hexOf(1), hexOf(2), hexOf(3)
	e := branchLine("main", pin)
	step(&e, ReachOK, onHead("main", a), at(0))
	step(&e, ReachOK, onHead("main", b), at(1))
	step(&e, ReachOK, onHead("main", b), at(14))
	if e.Update.Candidate != a {
		t.Fatalf("day 14: %+v", e.Update)
	}
	p := step(&e, ReachOK, onHead("main", pin), at(15))
	if e.Update.Sightings != nil || p.Fetch != nil || e.Update.SourceChanged {
		t.Fatalf("day 15: %+v", e.Update)
	}
	noOffer(t, *e.Update)
	step(&e, ReachOK, onHead("main", a), at(16))
	if !slices.Equal(e.Update.Sightings, []Sighting{sg(a, "", at(16))}) {
		t.Fatalf("day 16: a head seen again gets a new clock: %+v", e.Update.Sightings)
	}
}

func TestDecideFloodKeepsBound(t *testing.T) {
	pin := hexOf(1)
	e := tagLine("v1.0.0", pin)
	listed := lt("v1.0.0", pin)
	publishedAt := map[string]time.Time{}
	n := 0
	// 40 new tags in 14 days, checked every 6 hours: three new tags a day,
	// each check sees the tags published so far.
	for q := 0; q < 14*4; q++ {
		now := at(float64(q) / 4)
		if q%4 != 3 && n < 40 {
			n++
			name := fmt.Sprintf("v1.%d.0", n)
			listed = append(listed, lt(name, hexOf(100+n))...)
			publishedAt[name] = now
		}
		step(&e, ReachOK, withTags(listed...), now)
		ss := e.Update.Sightings
		if len(ss) > MaxSightings || (n > MaxSightings && len(ss) != MaxSightings) {
			t.Fatalf("check %d: %d sightings", q, len(ss))
		}
		if ss[0].Tag != "v1.1.0" || !ss[0].FirstSeen.Equal(at(0)) {
			t.Fatalf("check %d: the oldest waiting one was dropped or its clock moved: %+v", q, ss[0])
		}
		// The 14 newest keep their own clocks: a forgotten middle version,
		// sighted again with a new clock, never pushes a newer one out.
		kept := map[string]time.Time{}
		for _, s := range ss {
			kept[s.Tag] = s.FirstSeen
		}
		for k := max(1, n-13); k <= n; k++ {
			name := fmt.Sprintf("v1.%d.0", k)
			if first, ok := kept[name]; !ok || !first.Equal(publishedAt[name]) {
				t.Fatalf("check %d: %s kept %v first seen %v, published %v", q, name, ok, first, publishedAt[name])
			}
		}
	}
	if n != 40 {
		t.Fatalf("published %d", n)
	}
	// Day 14: the oldest is offered on time, from its own day-0 clock.
	step(&e, ReachOK, withTags(listed...), at(14))
	u := e.Update
	if u.CandidateTag != "v1.1.0" || !u.FirstSeen.Equal(at(0)) {
		t.Fatalf("day 14: offered %q seen %v", u.CandidateTag, u.FirstSeen)
	}
	if len(u.Sightings) != MaxSightings || u.Sightings[len(u.Sightings)-1].Tag != "v1.40.0" {
		t.Fatalf("day 14: kept %d, newest %+v", len(u.Sightings), u.Sightings[len(u.Sightings)-1])
	}
}

func TestDecideWentBackFromIsNeverOffered(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	t.Run("tags", func(t *testing.T) {
		e := withUpdate(tagLine("v1.3.0", pin), Update{WentBackFrom: x})
		refs := withTags(lt("v1.3.0", pin, "v1.4.0", x, "v1.4.1", x)...)
		for d := 0; d <= 30; d++ {
			if p := step(&e, ReachOK, refs, at(float64(d))); e.Update.Candidate != "" || p.Fetch != nil || e.Update.Sightings != nil {
				t.Fatalf("day %d: %+v", d, e.Update)
			}
		}
	})
	t.Run("branch", func(t *testing.T) {
		e := withUpdate(branchLine("main", pin), Update{WentBackFrom: x})
		for d := 0; d <= 30; d++ {
			if p := step(&e, ReachOK, onHead("main", x), at(float64(d))); e.Update.Candidate != "" || p.Fetch != nil || e.Update.Sightings != nil {
				t.Fatalf("day %d: %+v", d, e.Update)
			}
		}
	})
	t.Run("a remembered head that was gone back from is dropped", func(t *testing.T) {
		e := withUpdate(branchLine("main", pin), Update{WentBackFrom: x, CheckedAt: at(19), LastReached: at(19), Sightings: []Sighting{sg(x, "", at(1)), sg(y, "", at(2))}})
		step(&e, ReachOK, onHead("main", y), at(20))
		if e.Update.Candidate != y || !slices.Equal(commitsOf(e.Update.Sightings), []string{y}) {
			t.Fatalf("got %+v", e.Update)
		}
	})
}

func TestDecideClockBackwards(t *testing.T) {
	pin, x := hexOf(1), hexOf(2)
	refs := withTags(lt("v1.0.0", pin, "v1.1.0", x)...)
	t.Run("a first sighting in the future starts again now", func(t *testing.T) {
		e := withUpdate(tagLine("v1.0.0", pin), Update{Sightings: []Sighting{sg(x, "v1.1.0", at(30))}})
		step(&e, ReachOK, refs, at(20))
		if !e.Update.Sightings[0].FirstSeen.Equal(at(20)) || e.Update.Candidate != "" {
			t.Fatalf("got %+v", e.Update)
		}
	})
	t.Run("a check earlier than the last one restarts every wait", func(t *testing.T) {
		e := tagLine("v1.0.0", pin)
		step(&e, ReachOK, refs, at(0))
		step(&e, ReachOK, refs, at(14))
		e.Update.Ready = readyOf(x, "v1.1.0")
		if s := StateOf(e, true, at(14), updWait); s.State != "offer" {
			t.Fatalf("day 14: %+v", s)
		}
		// The clock goes back three days.
		step(&e, ReachOK, refs, at(11))
		noOffer(t, *e.Update)
		if !e.Update.Sightings[0].FirstSeen.Equal(at(11)) {
			t.Fatalf("got %+v", e.Update.Sightings)
		}
		step(&e, ReachOK, refs, at(24.9))
		if e.Update.Candidate != "" {
			t.Fatal("offered before 14 days from the restart")
		}
		step(&e, ReachOK, refs, at(25))
		if e.Update.Candidate != x {
			t.Fatal("not offered 14 days after the restart")
		}
	})
}

func TestDecideLostFirstSeen(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	t.Run("tags", func(t *testing.T) {
		e := withUpdate(tagLine("v1.0.0", pin), Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "v1.1.0", time.Time{})}})
		step(&e, ReachOK, withTags(lt("v1.0.0", pin, "v1.1.0", x)...), at(20))
		if !e.Update.Sightings[0].FirstSeen.Equal(at(20)) || e.Update.Candidate != "" {
			t.Fatalf("got %+v", e.Update)
		}
	})
	t.Run("branch", func(t *testing.T) {
		e := withUpdate(branchLine("main", pin), Update{CheckedAt: at(19), Sightings: []Sighting{sg(x, "", time.Time{})}})
		step(&e, ReachOK, onHead("main", y), at(20))
		want := []Sighting{sg(x, "", at(20)), sg(y, "", at(20))}
		if !slices.Equal(e.Update.Sightings, want) || e.Update.Candidate != "" {
			t.Fatalf("got %+v", e.Update)
		}
	})
}

func TestDecideUnreachableKeepsSightings(t *testing.T) {
	pin, x := hexOf(1), hexOf(2)
	e := tagLine("v1.0.0", pin)
	refs := withTags(lt("v1.0.0", pin, "v1.1.0", x)...)
	step(&e, ReachOK, refs, at(0))
	step(&e, ReachOK, refs, at(14))
	e.Update.Ready = readyOf(x, "v1.1.0")
	for d := 15; d <= 25; d++ {
		if p := step(&e, ReachDown, RemoteRefs{}, at(float64(d))); p.Fetch != nil {
			t.Fatalf("day %d: fetch %+v", d, p.Fetch)
		}
	}
	u := e.Update
	if !slices.Equal(u.Sightings, []Sighting{sg(x, "v1.1.0", at(0))}) || u.Candidate != x || u.Ready == nil ||
		!u.LastReached.Equal(at(14)) || !u.CheckedAt.Equal(at(25)) {
		t.Fatalf("got %+v", u)
	}
	// The bookkeeping stays, but the offer is shown only while the last
	// reached check is less than OfferFresh old: day 15 yes, day 16 on the
	// row waits with the same date (and says it could not check from day 21).
	if s := StateOf(e, true, at(15), updWait); s.State != "offer" {
		t.Fatalf("day 15: state %+v", s)
	}
	for _, d := range []float64{16, 25} {
		s := StateOf(e, true, at(d), updWait)
		if s.State != "waiting" || s.To == nil || s.To.Commit != x || !s.OfferAt.Equal(at(14)) || s.Unreachable != (d >= 21) {
			t.Fatalf("day %v: state %+v", d, s)
		}
	}
}

// An offer is shown only while the last reached check is less than
// OfferFresh old, and comes back at the next reached check.
func TestStateOfOfferNeedsARecentReachedCheck(t *testing.T) {
	pin, x := hexOf(1), hexOf(2)
	e := tagLine("v1.0.0", pin)
	refs := withTags(lt("v1.0.0", pin, "v1.1.0", x)...)
	step(&e, ReachOK, refs, at(0))
	step(&e, ReachOK, refs, at(14))
	e.Update.Ready = readyOf(x, "v1.1.0")
	for _, c := range []struct {
		now  time.Time
		want string
	}{
		{at(14), "offer"},
		{at(16).Add(-time.Second), "offer"},
		{at(16), "waiting"},
		{at(17), "waiting"},
	} {
		if s := StateOf(e, true, c.now, updWait); s.State != c.want {
			t.Errorf("at %v: state %+v, want %s", c.now, s, c.want)
		}
	}
	// A reached check confirms it again.
	step(&e, ReachOK, refs, at(17))
	if s := StateOf(e, true, at(17), updWait); s.State != "offer" || s.To.Commit != x {
		t.Fatalf("after a reached check: %+v", s)
	}
	// No reached check at all, or one stored ahead of the clock, confirms
	// nothing.
	for _, lr := range []time.Time{{}, at(17).Add(time.Hour)} {
		f := e.clone()
		f.Update.LastReached = lr
		if s := StateOf(f, true, at(17), updWait); s.State != "waiting" {
			t.Errorf("LastReached %v: state %+v, want waiting", lr, s)
		}
	}
}

// The gap rule: a reached check more than OfferFresh after the last reached
// one restarts the clock of every version still waiting, since a version
// could have left the source and come back unseen (and a source can stall
// its listing to stay unreached). A version seen on day 0, not reached on
// days 1-13, reached on day 14 is offered on day 28, not day 14.
func TestDecideGapRestartsWaitingClocks(t *testing.T) {
	pin, x := hexOf(1), hexOf(2)
	refs := withTags(lt("v1.0.0", pin, "v1.1.0", x)...)
	e := tagLine("v1.0.0", pin)
	step(&e, ReachOK, refs, at(0))
	for d := 1; d <= 13; d++ {
		step(&e, ReachDown, RemoteRefs{}, at(float64(d)))
	}
	if !slices.Equal(e.Update.Sightings, []Sighting{sg(x, "v1.1.0", at(0))}) {
		t.Fatalf("day 13: %+v", e.Update.Sightings)
	}
	step(&e, ReachOK, refs, at(14))
	if !slices.Equal(e.Update.Sightings, []Sighting{sg(x, "v1.1.0", at(14))}) || e.Update.Candidate != "" {
		t.Fatalf("day 14: %+v", e.Update)
	}
	if s := StateOf(e, true, at(14), updWait); s.State != "waiting" || !s.OfferAt.Equal(at(28)) {
		t.Fatalf("day 14: state %+v, want waiting until day 28", s)
	}
	for d := 15; d <= 27; d++ {
		if p := step(&e, ReachOK, refs, at(float64(d))); p.Fetch != nil || e.Update.Candidate != "" {
			t.Fatalf("day %d: %+v", d, p)
		}
	}
	if p := step(&e, ReachOK, refs, at(28)); p.Fetch == nil || e.Update.Candidate != x {
		t.Fatalf("day 28: %+v, want the version chosen and fetched", p)
	}
}

// The gap is measured from the last reached check, and counts only when a
// check in between did not reach the source (CheckedAt after LastReached):
// up to OfferFresh keeps the clocks (47 h, and 48 h exactly), more restarts
// them; the same gap with no check in between (CuliBox not running, or the
// clock moved forward) keeps them; none recorded restarts them; a stored
// offer keeps its clock (StateOf hides it until a reached check confirms it).
func TestDecideGapBoundary(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	refs := withTags(lt("v1.0.0", pin, "v1.1.0", x, "v1.2.0", y)...)
	last := at(20)
	base := func(lastReached time.Time, missed bool) Entry {
		checked := lastReached
		if missed {
			checked = last.Add(time.Hour) // a check that did not reach the source
		}
		return withUpdate(tagLine("v1.0.0", pin), Update{CheckedAt: checked, LastReached: lastReached,
			Sightings: []Sighting{sg(x, "v1.1.0", at(1)), sg(y, "v1.2.0", at(10))}})
	}
	for _, c := range []struct {
		name        string
		lastReached time.Time
		missed      bool
		gap         time.Duration
		restart     bool
	}{
		{"47 hours, a check missed", last, true, 47 * time.Hour, false},
		{"48 hours exactly, a check missed", last, true, OfferFresh, false},
		{"48 hours and a second, a check missed", last, true, OfferFresh + time.Second, true},
		{"48 hours and a second, no check in between", last, false, OfferFresh + time.Second, false},
		{"a forward clock jump of 30 days, no check in between", last, false, 30 * 24 * time.Hour, false},
		{"no reached check recorded", time.Time{}, true, time.Hour, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := last.Add(c.gap)
			u := Decide(base(c.lastReached, c.missed), ReachOK, refs, now, updWait).Update
			want := []Sighting{sg(x, "v1.1.0", at(1)), sg(y, "v1.2.0", at(10))}
			if c.restart {
				want = []Sighting{sg(x, "v1.1.0", now), sg(y, "v1.2.0", now)}
			}
			if c.gap == 30*24*time.Hour {
				// Both waited by the clock as it now is: the newer is chosen.
				want = []Sighting{sg(y, "v1.2.0", at(10))}
			}
			if !slices.Equal(u.Sightings, want) || !u.LastReached.Equal(now) {
				t.Fatalf("got %+v, want sightings %+v", u, want)
			}
		})
	}
	t.Run("a stored offer keeps its clock", func(t *testing.T) {
		e := base(last, true)
		e.Update.Candidate, e.Update.CandidateTag, e.Update.FirstSeen = x, "v1.1.0", at(1)
		e.Update.Ready = readyOf(x, "v1.1.0")
		now := last.Add(5 * 24 * time.Hour)
		if s := StateOf(e, true, now, updWait); s.State != "waiting" {
			t.Fatalf("before the check: %+v", s)
		}
		u := Decide(e, ReachOK, refs, now, updWait).Update
		e.Update = &u
		if !slices.Equal(u.Sightings, []Sighting{sg(x, "v1.1.0", at(1)), sg(y, "v1.2.0", now)}) || u.Ready == nil || u.Candidate != x {
			t.Fatalf("got %+v", u)
		}
		if s := StateOf(e, true, now, updWait); s.State != "offer" || s.To.Commit != x {
			t.Fatalf("after the check: %+v", s)
		}
	})
}

// A source that answers but whose listing is refused was reached and listed
// nothing: every waiting version and the offer go, not sticky.
func TestDecideUnlistedDropsSightingsAndOffer(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	e := tagLine("v1.0.0", pin)
	step(&e, ReachOK, withTags(lt("v1.0.0", pin, "v1.1.0", x)...), at(0))
	step(&e, ReachOK, withTags(lt("v1.0.0", pin, "v1.1.0", x, "v1.2.0", y)...), at(13))
	step(&e, ReachOK, withTags(lt("v1.0.0", pin, "v1.1.0", x, "v1.2.0", y)...), at(14))
	e.Update.Ready = readyOf(x, "v1.1.0")
	if s := StateOf(e, true, at(14), updWait); s.State != "offer" {
		t.Fatalf("day 14: %+v", s)
	}
	if p := step(&e, ReachUnlisted, RemoteRefs{}, at(15)); p.Fetch != nil {
		t.Fatalf("fetch %+v", p.Fetch)
	}
	u := e.Update
	if u.Sightings != nil || u.Candidate != "" || u.Ready != nil || !u.FirstSeen.IsZero() || u.SourceChanged ||
		!u.LastReached.Equal(at(15)) || !u.CheckedAt.Equal(at(15)) {
		t.Fatalf("got %+v", u)
	}
	if s := StateOf(e, true, at(15), updWait); s.State != "none" {
		t.Fatalf("state %+v", s)
	}
	// Listed again: new clocks from that check.
	step(&e, ReachOK, withTags(lt("v1.0.0", pin, "v1.1.0", x)...), at(16))
	if s := StateOf(e, true, at(16), updWait); s.State != "waiting" || !s.OfferAt.Equal(at(30)) {
		t.Fatalf("listed again: %+v", s)
	}
}

func TestFollowsOf(t *testing.T) {
	c := hexOf(1)
	cases := []struct {
		name       string
		e          Entry
		mode, want string
	}{
		{"tag", tagLine("v1.2.0", c), "tags", ""},
		{"ref on a release tag", gitEntry(&Follows{Kind: "ref", Name: "1.2.0"}, c, "1.2.0"), "tags", ""},
		{"ref on another tag", gitEntry(&Follows{Kind: "ref", Name: "nightly"}, c, "nightly"), "fixed", "nightly"},
		{"ref on a pre-release tag", gitEntry(&Follows{Kind: "ref", Name: "v1.2.0-rc1"}, c, "v1.2.0-rc1"), "fixed", "v1.2.0-rc1"},
		{"ref on a branch", gitEntry(&Follows{Kind: "ref", Name: "release/2"}, c, ""), "branch", "release/2"},
		{"branch", branchLine("main", c), "branch", "main"},
		{"no follows", gitEntry(nil, c, ""), "", ""},
		{"a branch with no name", branchLine("", c), "", ""},
		{"an unknown kind", gitEntry(&Follows{Kind: "commit", Name: "x"}, c, ""), "", ""},
		{"a tag kind with no tag", gitEntry(&Follows{Kind: "tag", Name: "v1.0.0"}, c, ""), "", ""},
		{"not git", func() Entry { e := tagLine("v1.2.0", c); e.Source.Type = "image"; return e }(), "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if mode, name := FollowsOf(tc.e); mode != tc.mode || name != tc.want {
				t.Fatalf("got %q %q, want %q %q", mode, name, tc.mode, tc.want)
			}
		})
	}
}

func TestStateOf(t *testing.T) {
	pin, x, y, z := hexOf(1), hexOf(2), hexOf(3), hexOf(4)
	tagE := tagLine("v1.0.0", pin)
	now := at(20)
	ready := Update{Candidate: x, CandidateTag: "v1.1.0", FirstSeen: at(1), Ready: readyOf(x, "v1.1.0"), Review: true,
		LastReached: at(19), CheckedAt: at(19),
		Sightings: []Sighting{sg(x, "v1.1.0", at(1)), sg(y, "v1.2.0", at(10))}}
	waitingTwo := Update{LastReached: at(19), CheckedAt: at(19),
		Sightings: []Sighting{sg(y, "v1.2.0", at(12)), sg(x, "v1.1.0", at(10)), sg(z, "v1.3.0", at(15))}}
	cases := []struct {
		name string
		e    Entry
		on   bool
		now  time.Time
		want State
	}{
		{"off", withUpdate(tagE, ready), false, now, State{State: "off"}},
		{"off hides unreachable", withUpdate(tagE, Update{LastReached: at(0)}), false, at(30), State{State: "off"}},
		{"never checked is none", tagE, true, at(2), State{State: "none"}},
		{"source changed", withUpdate(tagE, Update{SourceChanged: true, LastReached: at(19)}), true, now, State{State: "source_changed"}},
		{"offer, with review, hides a newer waiting version", withUpdate(tagE, ready), true, now,
			State{State: "offer", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(1)}, Review: true}},
		{"offer turns back into waiting when the clock goes back before its date", withUpdate(tagE, ready), true, at(14).Add(-time.Second),
			State{State: "waiting", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(1)}, OfferAt: at(15)}},
		{"ready for another commit is not an offer", withUpdate(tagE, func() Update { u := ready; u.Ready = readyOf(y, "v1.2.0"); return u }()), true, now,
			State{State: "waiting", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(1)}, OfferAt: at(15)}},
		{"ready under another tag than the candidate is not an offer", withUpdate(tagE, func() Update { u := ready; u.Ready = readyOf(x, "v1.1.1"); return u }()), true, now,
			State{State: "waiting", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(1)}, OfferAt: at(15)}},
		{"branch: ready proven at a head is an offer", withUpdate(branchLine("main", pin), Update{Candidate: x, FirstSeen: at(1), Ready: readyOf(x, ""), ReadyHead: y,
			LastReached: at(19), Sightings: []Sighting{sg(x, "", at(1)), sg(y, "", at(10))}}), true, now,
			State{State: "offer", To: &Version{Commit: x, Seen: at(1)}}},
		{"branch: ready with no proven head is not an offer", withUpdate(branchLine("main", pin), Update{Candidate: x, FirstSeen: at(1), Ready: readyOf(x, ""),
			LastReached: at(19), Sightings: []Sighting{sg(x, "", at(1)), sg(y, "", at(10))}}), true, now,
			State{State: "waiting", To: &Version{Commit: x, Seen: at(1)}, OfferAt: at(15)}},
		{"blocked, with its reason, hides a newer waiting version", withUpdate(tagE, Update{Candidate: x, CandidateTag: "v1.1.0", FirstSeen: at(1), Blocked: "too_large",
			LastReached: at(19), Sightings: []Sighting{sg(x, "v1.1.0", at(1)), sg(y, "v1.2.0", at(10))}}), true, now,
			State{State: "blocked", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(1)}, Reason: "too_large"}},
		{"waited but not fetched yet is waiting with a past date", withUpdate(tagE, func() Update { u := ready; u.Ready = nil; u.Review = false; return u }()), true, now,
			State{State: "waiting", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(1)}, OfferAt: at(15)}},
		{"waiting names the oldest waiting version", withUpdate(tagE, waitingTwo), true, now,
			State{State: "waiting", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(10)}, OfferAt: at(24)}},
		{"waiting on a branch names its oldest remembered head", withUpdate(branchLine("main", pin), Update{LastReached: at(19),
			Sightings: []Sighting{sg(x, "", at(11)), sg(y, "", at(12))}}), true, now,
			State{State: "waiting", To: &Version{Commit: x, Seen: at(11)}, OfferAt: at(25)}},
		{"none when nothing newer is seen", withUpdate(tagE, Update{LastReached: at(19), CheckedAt: at(19)}), true, now, State{State: "none"}},
		{"a version whose wait ended since the last check is waiting with a past date", withUpdate(tagE, func() Update { u := waitingTwo; u.LastReached = at(20); return u }()), true, at(26),
			State{State: "waiting", To: &Version{Commit: y, Tag: "v1.2.0", Seen: at(12)}, OfferAt: at(26)}},
		{"unreachable a week after the last reached check", withUpdate(tagE, func() Update { u := waitingTwo; u.LastReached = at(13); return u }()), true, now,
			State{State: "waiting", To: &Version{Commit: x, Tag: "v1.1.0", Seen: at(10)}, OfferAt: at(24), Unreachable: true}},
		{"not unreachable a moment before the week", withUpdate(tagE, Update{LastReached: at(19)}), true, at(26).Add(-time.Second), State{State: "none"}},
		{"unreachable with no reached check counts from the version's first sighting", tagE, true, at(7), State{State: "none", Unreachable: true}},
		{"unreachable counts from the version's own sighting when later", func() Entry { e := tagE; e.Version.Seen = at(5); return e }(), true, at(11), State{State: "none"}},
		{"source changed is never unreachable: checks stop there", withUpdate(tagE, Update{SourceChanged: true, LastReached: at(1)}), true, now,
			State{State: "source_changed"}},
		{"source changed after a move is never unreachable", withUpdate(tagE, Update{SourceChanged: true}), true, at(300),
			State{State: "source_changed"}},
		{"an entry that follows nothing is none and never unreachable", gitEntry(nil, pin, ""), true, at(300), State{State: "none"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := StateOf(c.e, c.on, c.now, updWait)
			if !equalState(got, c.want) {
				t.Fatalf("got %+v (to %+v)\nwant %+v (to %+v)", got, got.To, c.want, c.want.To)
			}
		})
	}
}

func equalState(a, b State) bool {
	if (a.To == nil) != (b.To == nil) {
		return false
	}
	if a.To != nil && (a.To.Commit != b.To.Commit || a.To.Tag != b.To.Tag || !a.To.Seen.Equal(b.To.Seen)) {
		return false
	}
	return a.State == b.State && a.OfferAt.Equal(b.OfferAt) && a.Review == b.Review && a.Reason == b.Reason && a.Unreachable == b.Unreachable
}

// proveReady stores Ready for the offered version as the pass does after a
// fetch (Task 6/8): for a branch, at the head the proof was made from.
func proveReady(e *Entry, head string) {
	e.Update.Ready = readyOf(e.Update.Candidate, e.Update.CandidateTag)
	e.Update.ReadyHead = head
}

func TestDecideBranchReadyHeadMoved(t *testing.T) {
	pin, x, w, y := hexOf(1), hexOf(2), hexOf(3), hexOf(4)
	t.Run("a force-push after Ready is stored withdraws the offer", func(t *testing.T) {
		e := branchLine("main", pin)
		step(&e, ReachOK, onHead("main", x), at(0))
		if p := step(&e, ReachOK, onHead("main", x), at(14)); p.Fetch == nil || p.Fetch.Offer != x {
			t.Fatalf("day 14: %+v", p.Fetch)
		}
		proveReady(&e, x)
		if s := StateOf(e, true, at(14), updWait); s.State != "offer" {
			t.Fatalf("day 14: %+v", s)
		}
		if p := step(&e, ReachOK, onHead("main", x), at(14.5)); p.Fetch != nil || e.Update.Ready == nil {
			t.Fatalf("day 14.5, same head: %+v", e.Update)
		}
		// Day 15: the branch is force-pushed to w, which does not hold x.
		for d := 15.0; d <= 17; d++ {
			p := step(&e, ReachOK, onHead("main", w), at(d))
			want := FetchWant{Ref: "refs/heads/main", Object: w, Commit: w, Offer: x, Ancestor: pin}
			if e.Update.Ready != nil || e.Update.ReadyHead != "" || p.Fetch == nil || *p.Fetch != want {
				t.Fatalf("day %v: %+v fetch %+v", d, e.Update, p.Fetch)
			}
			if s := StateOf(e, true, at(d), updWait); s.State == "offer" {
				t.Fatalf("day %v: still offered after a force-push: %+v", d, s)
			}
		}
	})
	t.Run("a head that moves on withdraws Ready until it is proven again", func(t *testing.T) {
		e := branchLine("main", pin)
		step(&e, ReachOK, onHead("main", x), at(0))
		step(&e, ReachOK, onHead("main", x), at(14))
		proveReady(&e, x)
		e.Update.Review = true
		// Day 15: y on top of x (x is still in the branch's history).
		p := step(&e, ReachOK, onHead("main", y), at(15))
		if e.Update.Ready != nil || e.Update.Review || e.Update.Candidate != x || p.Fetch == nil || p.Fetch.Commit != y || p.Fetch.Offer != x {
			t.Fatalf("day 15: %+v fetch %+v", e.Update, p.Fetch)
		}
		if s := StateOf(e, true, at(15), updWait); s.State != "waiting" || !s.OfferAt.Equal(at(14)) {
			t.Fatalf("day 15 state: %+v", s)
		}
		proveReady(&e, y)
		if s := StateOf(e, true, at(15), updWait); s.State != "offer" {
			t.Fatalf("day 15, proven again: %+v", s)
		}
		if p := step(&e, ReachOK, onHead("main", y), at(16)); p.Fetch != nil || e.Update.Ready == nil {
			t.Fatalf("day 16: %+v", e.Update)
		}
	})
	t.Run("a tag line ignores the ready head", func(t *testing.T) {
		e := tagLine("v1.0.0", pin)
		refs := withTags(lt("v1.0.0", pin, "v1.1.0", x)...)
		step(&e, ReachOK, refs, at(0))
		step(&e, ReachOK, refs, at(14))
		proveReady(&e, "")
		if p := step(&e, ReachOK, refs, at(15)); p.Fetch != nil || e.Update.Ready == nil {
			t.Fatalf("day 15: %+v", e.Update)
		}
	})
}

// Known limit (accepted 2026-12-11, review round 1, sequence B): a branch
// follower sees only the current head, so a commit removed by a force-push
// and later pushed back keeps its first clock; the removal is not seen
// unless a fetch happens in between. Documented in docs/SECURITY.md known
// limits (Task 15).
func TestDecideBranchRestoredHeadKeepsClockKnownLimit(t *testing.T) {
	pin, x, w := hexOf(1), hexOf(2), hexOf(3)
	e := branchLine("main", pin)
	step(&e, ReachOK, onHead("main", x), at(0))
	step(&e, ReachOK, onHead("main", w), at(3)) // force-pushed: x left
	step(&e, ReachOK, onHead("main", x), at(5)) // x pushed back
	if got := e.Update.Sightings; !slices.Equal(got, []Sighting{sg(x, "", at(0)), sg(w, "", at(3))}) {
		t.Fatalf("got %+v", got)
	}
	step(&e, ReachOK, onHead("main", x), at(14))
	if e.Update.Candidate != x || !e.Update.FirstSeen.Equal(at(0)) {
		t.Fatalf("day 14: %+v (the known limit: x keeps its day-0 clock)", e.Update)
	}
}

func TestDecideDownKeepsLaterCheckedAt(t *testing.T) {
	pin, x := hexOf(1), hexOf(2)
	refs := withTags(lt("v1.0.0", pin, "v1.1.0", x)...)
	e := tagLine("v1.0.0", pin)
	step(&e, ReachOK, refs, at(0))
	step(&e, ReachOK, refs, at(14))
	if e.Update.Candidate != x {
		t.Fatalf("day 14: %+v", e.Update)
	}
	// The clock goes back three days while the source does not answer.
	step(&e, ReachDown, RemoteRefs{}, at(11))
	if !e.Update.CheckedAt.Equal(at(14)) {
		t.Fatalf("CheckedAt = %v, want the later day 14", e.Update.CheckedAt)
	}
	// A source that names no HEAD branch keeps it too.
	b := withUpdate(branchLine("main", pin), Update{CheckedAt: at(14)})
	if p := Decide(b, ReachOK, onHead("", x), at(11), updWait); !p.Update.CheckedAt.Equal(at(14)) {
		t.Fatalf("no HEAD branch: CheckedAt = %v", p.Update.CheckedAt)
	}
	// The next answered check sees the clock went back.
	step(&e, ReachOK, refs, at(11.5))
	noOffer(t, *e.Update)
	if !e.Update.Sightings[0].FirstSeen.Equal(at(11.5)) {
		t.Fatalf("waits not restarted: %+v", e.Update.Sightings)
	}
	// A later time on no answer still moves CheckedAt on.
	step(&e, ReachDown, RemoteRefs{}, at(12))
	if !e.Update.CheckedAt.Equal(at(12)) {
		t.Fatalf("CheckedAt = %v", e.Update.CheckedAt)
	}
}

func TestDecideAndStateOfNeverPanicOnDamagedSightings(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	damaged := []Sighting{
		sg(x, "", at(1)), sg(x, "garbage", at(1)), sg(y, "v2", at(2)), sg(y, "v1.5.0-rc1", at(3)),
		sg(x, "v1.1.0", time.Time{}), sg("", "v1.2.0", at(1)), sg(y, "v1.3.0", at(15)),
	}
	for _, e := range []Entry{tagLine("v1.0.0", pin), branchLine("main", pin)} {
		mode, _ := FollowsOf(e)
		t.Run(mode, func(t *testing.T) {
			for _, now := range []time.Time{at(2), at(15), at(16), at(40)} {
				d := withUpdate(e, Update{Candidate: x, CandidateTag: "garbage", FirstSeen: at(1), Blocked: "b", Sightings: slices.Clone(damaged)})
				s := StateOf(d, true, now, updWait)
				if s.To != nil && s.State == "waiting" && (s.To.Commit == "" || (mode == "tags" && !releaseTagRE.MatchString(s.To.Tag))) {
					t.Fatalf("%v: a damaged sighting is reported: %+v", now, s.To)
				}
				d.Update.Blocked = ""
				if s := StateOf(d, true, now, updWait); s.State == "waiting" && (s.To.Commit == "" || (mode == "tags" && !releaseTagRE.MatchString(s.To.Tag)) || (mode == "branch" && s.To.Tag != "")) {
					t.Fatalf("%v: a damaged sighting is reported: %+v", now, s.To)
				}
				p := Decide(d, ReachOK, RemoteRefs{HeadBranch: "main", Head: y, Tags: lt("v1.0.0", pin, "v1.3.0", y)}, now, updWait)
				for _, sgt := range p.Update.Sightings {
					if !fits(mode, sgt) {
						t.Fatalf("%v: Decide kept a damaged sighting: %+v", now, sgt)
					}
				}
			}
		})
	}
	t.Run("cmpTags is total", func(t *testing.T) {
		for _, c := range []struct {
			a, b string
			want int
		}{
			{"", "v1.0.0", -1}, {"v1.0.0", "garbage", 1}, {"a", "b", -1}, {"", "", 0},
			{"v1.2.0", "v1.10.0", -1}, {"v1.2.3", "1.2.3", 1},
		} {
			if got := cmpTags(c.a, c.b); (got > 0) != (c.want > 0) || (got < 0) != (c.want < 0) {
				t.Errorf("cmpTags(%q, %q) = %d, want sign %d", c.a, c.b, got, c.want)
			}
		}
	})
}

func TestStoreLoadDropsNonReleaseSightingOnTagLine(t *testing.T) {
	e := skillEntry("x", 'a')
	e.Added = &Added{At: fixedNow, By: "web"}
	e.Version.Tag = "v1.0.0"
	e.Source.Follows = &Follows{Kind: "tag", Name: "v1.0.0"}
	e.Update = &Update{CheckedAt: fixedNow, Sightings: []Sighting{
		{Commit: commitOf('c'), Tag: "v1.1.0", FirstSeen: fixedNow},
		{Commit: commitOf('d'), Tag: "", FirstSeen: fixedNow},
		{Commit: commitOf('e'), Tag: "garbage", FirstSeen: fixedNow},
	}}
	s, _ := openRaw(t, `{"version":1,"entries":[`+rowOf(t, e)+`]}`)
	if s.LoadErr() != nil {
		t.Fatal(s.LoadErr())
	}
	g, _ := s.Get(KindSkill, "x")
	if g.Update == nil || !slices.Equal(tagsOf(g.Update.Sightings), []string{"v1.1.0"}) {
		t.Fatalf("got %+v", g.Update)
	}
	if got := s.LeftOut(); len(got) != 1 {
		t.Fatalf("LeftOut = %v", got)
	}
	// A branch follower's untagged sightings are kept.
	b := skillEntry("y", 'a')
	b.Source.Follows = &Follows{Kind: "branch", Name: "main"}
	b.Update = &Update{Sightings: []Sighting{{Commit: commitOf('c'), FirstSeen: fixedNow}}}
	s2, _ := openRaw(t, `{"version":1,"entries":[`+rowOf(t, b)+`]}`)
	if g, _ := s2.Get(KindSkill, "y"); g.Update == nil || len(g.Update.Sightings) != 1 || len(s2.LeftOut()) != 0 {
		t.Fatalf("got %+v, LeftOut %v", g.Update, s2.LeftOut())
	}
}

func TestFetchFailed(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	c, d := strings.Repeat("c", 40), strings.Repeat("d", 40)
	base := func() *Update {
		return &Update{Candidate: c, FirstSeen: at, CheckedAt: at, ReadyHead: d,
			Sightings: []Sighting{{Commit: c, FirstSeen: at}, {Commit: d, FirstSeen: at.Add(time.Hour)}}}
	}
	e := Entry{Name: "x", Kind: KindSkill, Origin: OriginAdded,
		Source:  Source{Type: "git", Follows: &Follows{Kind: "branch", Name: "main"}},
		Version: Version{Commit: strings.Repeat("a", 40)}}

	u := base()
	if !u.FetchFailed(fmt.Errorf("wrapped: %w", ErrNotProven)) {
		t.Fatal("ErrNotProven not handled")
	}
	if u.Blocked != BlockedNotProven || u.SourceChanged || u.Candidate != c || len(u.Sightings) != 2 || u.ReadyHead != "" {
		t.Errorf("not proven: %+v", u)
	}
	e.Update = u
	if st := StateOf(e, true, at.Add(DefaultUpdateWait), DefaultUpdateWait); st.State != "blocked" || st.Reason != BlockedNotProven {
		t.Errorf("not proven state = %+v, want blocked, never source_changed", st)
	}

	u = base()
	if !u.FetchFailed(ErrNotAncestor) || !u.SourceChanged || u.Candidate != "" || u.Sightings != nil {
		t.Errorf("not ancestor: %+v", u)
	}

	u = base()
	if !u.FetchFailed(ErrOfferGone) || u.SourceChanged || u.Blocked != "" || u.Candidate != "" ||
		len(u.Sightings) != 1 || u.Sightings[0].Commit != d {
		t.Errorf("offer gone: %+v, want the offered sighting dropped and the offer withdrawn", u)
	}

	u = base()
	if u.FetchFailed(&Refusal{Code: "too_large"}) || u.FetchFailed(errors.New("x")) || !reflect.DeepEqual(u, base()) {
		t.Errorf("another error changed %+v", u)
	}
	if NotProvenWords == "" || strings.HasSuffix(NotProvenWords, ".") {
		t.Error("NotProvenWords is a W14 reason: no final period")
	}
}

// ReachGone (a 401, 403 or 404 answer) marks the source changed only at the
// second daily check in a row that gets an answer. The first one marks the
// entry (GoneSince) and otherwise counts as no answer: CheckedAt only, the
// sightings and the offer stay, LastReached stays (it is not a reached check
// for the 48-hour rules). A check with no answer in between keeps the mark
// (fail closed); any answer at the address clears it. A second answer less
// than a day after the mark (the same day's hourly retry) does not count;
// a mark ahead of the clock (the clock went back) starts again now.
func TestDecideGoneNeedsTwoDailyAnswers(t *testing.T) {
	pin, x, y := hexOf(1), hexOf(2), hexOf(3)
	tagE := tagLine("v1.2.0", pin)
	listed := withTags(lt("v1.2.0", pin, "v1.3.0", x, "v1.4.0", y)...)
	offered := Update{
		Candidate: x, CandidateTag: "v1.3.0", FirstSeen: at(1), CheckedAt: at(19), LastReached: at(19),
		Ready:     readyOf(x, "v1.3.0"),
		Sightings: []Sighting{sg(x, "v1.3.0", at(1)), sg(y, "v1.4.0", at(10))},
	}
	type check struct {
		reach Reach
		now   time.Time
	}
	run := func(e Entry, u Update, checks ...check) Update {
		e.Update = &u
		for _, c := range checks {
			refs := RemoteRefs{}
			if c.reach == ReachOK {
				refs = listed
			}
			got := Decide(e, c.reach, refs, c.now, updWait).Update
			e.Update = &got
		}
		return *e.Update
	}
	changed := func(t *testing.T, u Update, checkedAt time.Time) {
		t.Helper()
		if !u.SourceChanged || u.Sightings != nil || !u.GoneSince.IsZero() || !u.CheckedAt.Equal(checkedAt) || !u.LastReached.Equal(at(19)) {
			t.Fatalf("want source changed: %+v", u)
		}
		noOffer(t, u)
	}
	pending := func(t *testing.T, u Update, since, checkedAt time.Time) {
		t.Helper()
		want := offered
		want.GoneSince, want.CheckedAt = since, checkedAt
		if !equalUpdate(u, want) {
			t.Fatalf("want a pending mark at %v:\n got %+v\nwant %+v", since, u, want)
		}
	}

	t.Run("one 404 then an answer: no warning, mark cleared", func(t *testing.T) {
		u := run(tagE, offered, check{ReachGone, at(20)})
		pending(t, u, at(20), at(20))
		// A pending mark hides the offer: the row waits, with the same date.
		if st := StateOf(withUpdate(tagE, u), true, at(20), updWait); st.State != "waiting" || st.To == nil || st.To.Commit != x ||
			!st.OfferAt.Equal(at(1).Add(updWait)) {
			t.Fatalf("a pending mark: %+v, want waiting for %s at %v", st, x, at(1).Add(updWait))
		}
		u = run(tagE, u, check{ReachOK, at(21)})
		if u.SourceChanged || !u.GoneSince.IsZero() || !u.LastReached.Equal(at(21)) || u.Ready == nil || u.Candidate != x {
			t.Fatalf("after an answer: %+v", u)
		}
		// The answer brings the offer back.
		if st := StateOf(withUpdate(tagE, u), true, at(21), updWait); st.State != "offer" || st.To == nil || st.To.Commit != x {
			t.Fatalf("after an answer: %+v, want the offer of %s", st, x)
		}
	})
	t.Run("two 404s on consecutive days", func(t *testing.T) {
		changed(t, run(tagE, offered, check{ReachGone, at(20)}, check{ReachGone, at(21)}), at(21))
	})
	t.Run("a 404, no answer, a 404: the check in between does not reset the pair", func(t *testing.T) {
		changed(t, run(tagE, offered, check{ReachGone, at(20)}, check{ReachDown, at(21)}, check{ReachGone, at(22)}), at(22))
		changed(t, run(tagE, offered, check{ReachGone, at(20)}, check{Reach(0), at(21)}, check{ReachGone, at(22)}), at(22))
	})
	t.Run("the same day's hourly retry does not count", func(t *testing.T) {
		u := run(tagE, offered, check{ReachGone, at(20)}, check{ReachGone, at(20).Add(time.Hour)})
		pending(t, u, at(20), at(20).Add(time.Hour))
		u = run(tagE, offered, check{ReachGone, at(20)}, check{ReachGone, at(20).Add(CheckEvery - clockSkew - time.Second)})
		pending(t, u, at(20), at(20).Add(CheckEvery-clockSkew-time.Second))
		changed(t, run(tagE, offered, check{ReachGone, at(20)}, check{ReachGone, at(20).Add(CheckEvery - clockSkew)}), at(20).Add(CheckEvery-clockSkew))
	})
	t.Run("a listing refused in between clears the mark", func(t *testing.T) {
		u := run(tagE, offered, check{ReachGone, at(20)}, check{ReachUnlisted, at(21)})
		if u.SourceChanged || !u.GoneSince.IsZero() {
			t.Fatalf("after a refused listing: %+v", u)
		}
		u = run(tagE, u, check{ReachGone, at(22)})
		if u.SourceChanged || !u.GoneSince.Equal(at(22)) {
			t.Fatalf("one 404 after a refused listing: %+v", u)
		}
	})
	t.Run("an answer that cannot name the default branch clears the mark", func(t *testing.T) {
		brE := branchLine("main", pin)
		bu := Update{CheckedAt: at(19), LastReached: at(19), GoneSince: at(19)}
		got := Decide(withUpdate(brE, bu), ReachOK, RemoteRefs{}, at(20), updWait).Update
		if got.SourceChanged || !got.GoneSince.IsZero() || !got.LastReached.Equal(at(19)) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a mark ahead of the clock starts again now", func(t *testing.T) {
		u := offered
		u.CheckedAt, u.GoneSince = at(20), at(20)
		got := run(tagE, u, check{ReachGone, at(15)})
		pending(t, got, at(15), at(20))
		changed(t, run(tagE, got, check{ReachGone, at(16)}), at(16))
	})
	t.Run("a redirect is still immediate", func(t *testing.T) {
		changed(t, run(tagE, offered, check{ReachMoved, at(20)}), at(20))
	})
}
