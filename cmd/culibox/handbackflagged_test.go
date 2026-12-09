package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/handback"
)

// okAudit is an audit callback that always succeeds.
func okAudit(handback.Record) error { return nil }

func TestFlaggedViewCounts(t *testing.T) {
	h := newStubHandback(t, nil)
	v := newFlaggedView(h.store, func(broker.CredEvent) error { return nil })
	at := time.Unix(100, 0).UTC()
	two := handback.Report{Flags: []handback.Flag{{Path: "a"}, {Path: "b"}}}
	merge := func(key string, base handback.Record, rep handback.Report) handback.Record {
		rec, err := h.store.Merge(key, base, at, rep)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	of := "/home/u/repo"
	merge(handback.CloneKey(of, "x"), handback.Record{Kind: handback.KindClone, CloneOf: of, Branch: "box/x"}, two)
	merge(handback.CloneKey(of, "y"), handback.Record{Kind: handback.KindClone, CloneOf: of, Branch: "box/y"}, handback.Report{Flags: []handback.Flag{{Path: "c"}}})
	ip := merge(handback.InPlaceKey("/ws"), handback.Record{Kind: handback.KindInPlace, Workspace: "/ws"}, two)
	merge(handback.InPlaceKey("/cut"), handback.Record{Kind: handback.KindInPlace, Workspace: "/cut"}, handback.Report{Truncated: "cap"})

	if got := v.Count(of, ""); got != 3 {
		t.Errorf("clone count = %d, want 3 (both branches)", got)
	}
	if got := v.Count("", "/ws"); got != 2 {
		t.Errorf("in-place count = %d, want 2", got)
	}
	if got := v.Count("", "/cut"); got != 0 {
		t.Errorf("a cut-short scan with no flags counts %d, want 0 (a count of flags)", got)
	}
	if got := v.Count("/other", ""); got != 0 || v.Count("", "") != 0 {
		t.Errorf("unrelated asks must count 0")
	}
	// A clone's of never matches an in-place workspace of the same text, and vice versa.
	if got := v.Count("/ws", ""); got != 0 {
		t.Errorf("clone ask matched an in-place record: %d", got)
	}

	// Reviewed through the view drops the cache at once.
	if err := v.Reviewed(ip.ID, ip.Revision, "you"); err != nil {
		t.Fatal(err)
	}
	if got := v.Count("", "/ws"); got != 0 {
		t.Errorf("after Reviewed the count is %d, want 0", got)
	}
}

func TestFlaggedViewCachesBetweenAsks(t *testing.T) {
	h := newStubHandback(t, nil)
	v := newFlaggedView(h.store, nil)
	clock := time.Unix(1000, 0)
	v.now = func() time.Time { return clock }
	if _, err := h.store.Merge(handback.InPlaceKey("/ws"), handback.Record{Kind: handback.KindInPlace, Workspace: "/ws"}, clock, handback.Report{Flags: []handback.Flag{{Path: "a"}}}); err != nil {
		t.Fatal(err)
	}
	if v.Count("", "/ws") != 1 {
		t.Fatal("first read")
	}
	// Written behind the cache's back (a scan): not seen until the TTL passes.
	if err := h.store.Reviewed(handback.RecordID(handback.InPlaceKey("/ws")), 1, okAudit); err != nil {
		t.Fatal(err)
	}
	if v.Count("", "/ws") != 1 {
		t.Error("a second ask inside the TTL must reuse the read")
	}
	clock = clock.Add(flaggedCountTTL)
	if v.Count("", "/ws") != 0 {
		t.Error("after the TTL the store is read again")
	}
}

func TestReviewedDetailCountsAndCut(t *testing.T) {
	flags := []handback.Flag{
		{Path: "a.sh", Classes: []handback.Class{handback.ClassScript}},
		{Path: "b.sh", Classes: []handback.Class{handback.ClassScript}},
		{Path: "c.sh", Classes: []handback.Class{handback.ClassScript}},
		{Path: "d.zip", Classes: []handback.Class{handback.ClassArchive}},
	}
	rec := handback.Record{Kind: handback.KindClone, Branch: "box/x", Flags: flags}
	if got, want := reviewedDetail(rec), "4 flags exec-script=3 archive=1 box/x"; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
	// Rank order, not alphabetical: a mismatch comes before a script even
	// though "extension-mismatch" sorts after "exec-script"; a two-class flag
	// counts in each class.
	rec = handback.Record{Kind: handback.KindClone, Branch: "box/y", Flags: []handback.Flag{
		{Path: "a", Classes: []handback.Class{handback.ClassScript, handback.ClassMismatch}},
		{Path: "b", Classes: []handback.Class{handback.ClassArchive}},
	}}
	if got, want := reviewedDetail(rec), "2 flags extension-mismatch=1 exec-script=1 archive=1 box/y"; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
	long := handback.Record{Kind: handback.KindInPlace, Workspace: "/" + strings.Repeat("w", 300), Flags: flags}
	got := reviewedDetail(long)
	if len(got) > 200 || !strings.HasPrefix(got, "4 flags exec-script=3 archive=1 /www") {
		t.Errorf("long workspace: len %d %q", len(got), got)
	}
	multi := handback.Record{Kind: handback.KindInPlace, Workspace: "/" + strings.Repeat("é", 150)}
	if got := reviewedDetail(multi); len(got) > 200 || strings.ContainsRune(got, '\ufffd') {
		t.Errorf("a cut must not split a character: len %d", len(got))
	}
	if got := reviewedDetail(handback.Record{Kind: handback.KindInPlace, Workspace: "/ws"}); got != "0 flags /ws" {
		t.Errorf("no flags = %q", got)
	}
}

func TestFlaggedViewReviewedWritesTheRow(t *testing.T) {
	h := newStubHandback(t, nil)
	rec, err := h.store.Merge(handback.CloneKey("/r", "box/x"), handback.Record{Kind: handback.KindClone, CloneOf: "/r", Branch: "box/x"}, time.Unix(100, 0).UTC(),
		handback.Report{Flags: []handback.Flag{{Path: "a.sh", Classes: []handback.Class{handback.ClassScript}}}})
	if err != nil {
		t.Fatal(err)
	}
	var rows []broker.CredEvent
	v := newFlaggedView(h.store, func(e broker.CredEvent) error { rows = append(rows, e); return nil })
	if err := v.Reviewed(rec.ID, rec.Revision, broker.CredBearer); err != nil {
		t.Fatal(err)
	}
	want := broker.CredEvent{Action: "handback_reviewed", Kind: "clone", Name: rec.ID, Actor: broker.CredBearer, Detail: "1 flags exec-script=1 box/x"}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("rows = %+v, want [%+v]", rows, want)
	}
	if got, _ := h.store.Pending(); len(got) != 0 {
		t.Errorf("still pending: %+v", got)
	}
}

func TestFlaggedViewReviewedWithoutSinkOrRowKeepsFlags(t *testing.T) {
	h := newStubHandback(t, nil)
	rec, err := h.store.Merge(handback.InPlaceKey("/ws"), handback.Record{Kind: handback.KindInPlace, Workspace: "/ws"}, time.Unix(100, 0).UTC(),
		handback.Report{Flags: []handback.Flag{{Path: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, sink := range map[string]func(broker.CredEvent) error{
		"no sink":     nil,
		"sink failed": func(broker.CredEvent) error { return errors.New("audit store: disk full") },
	} {
		v := newFlaggedView(h.store, sink)
		if err := v.Reviewed(rec.ID, rec.Revision, "you"); !errors.Is(err, handback.ErrReviewNotRecorded) {
			t.Errorf("%s: err = %v, want ErrReviewNotRecorded", name, err)
		}
		if got, _ := h.store.Pending(); len(got) != 1 || len(got[0].Flags) != 1 {
			t.Errorf("%s: flags did not stay: %+v", name, got)
		}
	}
}
