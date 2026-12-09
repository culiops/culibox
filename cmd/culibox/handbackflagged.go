package main

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/handback"
)

// flaggedCountTTL is how long the profile list reuses one read of the pending
// records. Building the list asks once per profile; the records are files, so
// they are read once per burst, not once per profile.
const flaggedCountTTL = 2 * time.Second

// flaggedView is the web layer's view of the handback store: the pending
// records for GET /api/handback and the per-profile flag counts for the
// profile list, both from one cached read of the store the hooks write.
// Marking a record reviewed drops the cache, so the count the page fetches
// next never still shows what the user just reviewed.
type flaggedView struct {
	store handback.Store
	now   func() time.Time
	// audit writes the cred_audit row Mark reviewed needs (#420); nil refuses
	// the review, as clone_bring_home does without an audit store.
	audit func(broker.CredEvent) error

	mu    sync.Mutex
	at    time.Time
	recs  []handback.Record
	valid bool
}

func newFlaggedView(store handback.Store, audit func(broker.CredEvent) error) *flaggedView {
	return &flaggedView{store: store, now: time.Now, audit: audit}
}

// Pending is the store's Pending (good records plus an error naming bad
// files), uncached: the list a user is about to review is always current.
func (v *flaggedView) Pending() ([]handback.Record, error) { return v.store.Pending() }

// Reviewed marks a record reviewed (when it is still at the revision the page
// listed) and forgets the cached counts. One handback_reviewed row is written
// first, under the store lock; without a sink or when the row cannot be
// written, the flags stay (#420).
func (v *flaggedView) Reviewed(id string, revision int64, actor string) error {
	var audit func(handback.Record) error
	if v.audit != nil {
		audit = func(rec handback.Record) error {
			return v.audit(broker.CredEvent{Action: "handback_reviewed", Kind: rec.Kind, Name: rec.ID, Actor: actor, Detail: reviewedDetail(rec)})
		}
	}
	err := v.store.Reviewed(id, revision, audit)
	v.mu.Lock()
	v.valid = false
	v.mu.Unlock()
	return err
}

// reviewedDetailMax is the longest detail a handback_reviewed row keeps; the
// broker cuts at 200 bytes too, and the counts come first so a cut loses only
// the tail of the path.
const reviewedDetailMax = 200

// reviewedDetail is "<n> flags <class>=<k> ... <branch or workspace>": the
// number of flags, then each class with how many flags carry it (a flag with
// two classes counts in both) in SortFlags rank order, then the branch of a
// clone record or the workspace of an in-place one. Cut to 200 bytes on a
// character boundary.
func reviewedDetail(rec handback.Record) string {
	counts := map[handback.Class]int{}
	for _, f := range rec.Flags {
		seen := map[handback.Class]bool{}
		for _, c := range f.Classes {
			if !seen[c] {
				seen[c] = true
				counts[c]++
			}
		}
	}
	// SortFlags order: sort one stand-in flag per class by the same rank.
	stand := make([]handback.Flag, 0, len(counts))
	for c := range counts {
		stand = append(stand, handback.Flag{Path: string(c), Classes: []handback.Class{c}})
	}
	handback.SortFlags(stand)
	var b strings.Builder
	fmt.Fprintf(&b, "%d flags", len(rec.Flags))
	for _, f := range stand {
		fmt.Fprintf(&b, " %s=%d", f.Classes[0], counts[f.Classes[0]])
	}
	where := rec.Branch
	if rec.Kind == handback.KindInPlace {
		where = rec.Workspace
	}
	if where != "" {
		b.WriteString(" " + where)
	}
	return cutBytes(b.String(), reviewedDetailMax)
}

// cutBytes cuts s to at most n bytes without splitting a UTF-8 character.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Count sums the pending flags of the records of a clone's repo (of set) or of
// an in-place workspace (workspace set). A record holding only a note about a
// cut-short scan counts 0: the count is of flags.
func (v *flaggedView) Count(of, workspace string) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.valid || v.now().Sub(v.at) >= flaggedCountTTL {
		recs, err := v.store.Pending()
		if err != nil {
			log.Printf("handback: some records could not be read for the profile counts: %v", err)
		}
		v.recs, v.at, v.valid = recs, v.now(), true
	}
	n := 0
	for _, r := range v.recs {
		switch {
		case of != "" && r.Kind == handback.KindClone && r.CloneOf == of,
			workspace != "" && r.Kind == handback.KindInPlace && r.Workspace == workspace:
			n += len(r.Flags)
		}
	}
	return n
}
