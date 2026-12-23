package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
)

const sidE = "eeeeeeee-0000-4000-8000-000000000005"

var usageOff = config.AnalyticsConfig{Enabled: new(bool)}

// startAsServe starts the worker the way serve does it.
func (p *combineProc) startAsServe(boxPause func(box.Pause)) *combineProc {
	var passes usagePasses
	if p.svc != nil {
		passes = p.svc
	}
	p.stop = p.c.startWith(context.Background(), passes, p.moves.Paused, boxPause)
	return p
}

// wantCounted fails unless the usage page shows want in a daemon with usage on.
func (d *combineData) wantCounted(t *testing.T, want string) {
	t.Helper()
	p := d.open(t)
	defer p.close()
	if got := p.usage(t); got != want {
		t.Fatalf("usage changed\nwant %s\n got %s", want, got)
	}
}

func (d *combineData) counted(t *testing.T) string {
	t.Helper()
	p := d.open(t)
	defer p.close()
	return p.usage(t)
}

// The final review's scenario: usage data off, or not opened, while Combine
// moves the chats, and on again later. Every total stays, and what was written
// meanwhile counts once.
func TestCombineWithUsageOffCountsOnce(t *testing.T) {
	d := newCombineData(t)
	before := d.counted(t)

	// What is written while usage is off.
	same := newCombineData(t)
	for _, at := range []*combineData{d, same} {
		appendFile(t, at.oldChat(sidA), usageLine(sidA, 40))
	}
	want := same.counted(t)
	if want == before {
		t.Fatal("the new line does not count")
	}

	p := d.openWith(t, usageOff).startAsServe(nil)
	if p.svc != nil {
		t.Fatal("usage data is on")
	}
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	if r := p.st.Personal().Result; r.Chats != 2 || r.Blocked != "" {
		t.Fatalf("%+v", r)
	}
	p.close()
	d.wantCounted(t, want)
}

func (d *combineData) oldChat(sid string) string {
	return filepath.Join(d.old, "projects", slug, sid+".jsonl")
}

func appendFile(t *testing.T, p, body string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

// brokenDB swaps the usage database for a file that is none, until fix.
func (d *combineData) brokenDB(t *testing.T) (fix func()) {
	t.Helper()
	db := filepath.Join(d.data, "analytics.db")
	if err := os.Rename(db, db+".good"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(db+".good", db); err != nil {
			t.Fatal(err)
		}
	}
}

// With a database that does not open the chats wait and it is said why, with
// usage data on and off; nothing else stops. Once it opens they move, counted once.
func TestCombineWaitsForTheUsageDatabase(t *testing.T) {
	for name, usage := range map[string]config.AnalyticsConfig{"on": {}, "off": usageOff} {
		t.Run(name, func(t *testing.T) {
			d := newCombineData(t)
			before := d.counted(t)
			fix := d.brokenDB(t)
			p := d.openWith(t, usage)
			if p.svc != nil {
				t.Fatal("it opened")
			}
			p.startAsServe(nil)
			if err := p.c.Combine("web"); err != nil {
				t.Fatal(err)
			}
			combineEventually(t, "the reason", func() bool { return p.st.Personal().Result.Blocked != "" })
			r := p.st.Personal()
			if r.Done || r.Result.Chats != 0 || r.Result.Waiting != 2 || r.Result.Blocked != account.BlockedUsageData {
				t.Fatalf("%+v", r)
			}
			if !isThere(d.oldChat(sidA)) || isThere(filepath.Join(d.home, ".claude", "projects", slug, sidA+".jsonl")) {
				t.Fatal("a chat moved")
			}
			if err := p.c.moveNow(context.Background(), sidA); !errors.Is(err, account.ErrUsageData) {
				t.Fatalf("a restart is told %v", err)
			}
			if p.c.Status().Failed {
				t.Error("it says that something failed, next to the reason")
			}
			page := combinePage(t, p)
			if line := page("GET", "/api/accounts/combine").Body.String(); !strings.Contains(line, "the usage database cannot be opened") {
				t.Errorf("the row says %s", line)
			}
			if rows := usageDoctorRows(config.Config{}, d.data); len(rows) != 1 || rows[0].Status != doctor.Warn || !strings.Contains(rows[0].Detail, "analytics.db") {
				t.Errorf("doctor says %+v", rows)
			}
			fix()
			p.waitDone(t)
			if r := p.st.Personal().Result; r.Chats != 2 || r.Waiting != 0 || r.Blocked != "" {
				t.Fatalf("%+v", r)
			}
			if rows := usageDoctorRows(config.Config{}, d.data); len(rows) != 0 {
				t.Errorf("doctor still says %+v", rows)
			}
			p.close()
			d.wantCounted(t, before)
		})
	}
}

// No database: nothing was counted, so the chats move, and none is made.
func TestCombineWithNoUsageDatabase(t *testing.T) {
	d := newCombineData(t)
	for _, f := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(filepath.Join(d.data, "analytics.db"+f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	p := d.openWith(t, usageOff).startAsServe(nil)
	if err := p.c.Combine("web"); err != nil {
		t.Fatal(err)
	}
	p.waitDone(t)
	if r := p.st.Personal().Result; r.Chats != 2 {
		t.Fatalf("%+v", r)
	}
	if isThere(filepath.Join(d.data, "analytics.db")) {
		t.Error("a usage database was made")
	}
	if rows := usageDoctorRows(config.Config{}, d.data); len(rows) != 0 {
		t.Errorf("doctor says %+v", rows)
	}
}

func TestUsageDoctorRowsBeforeTheFirstStart(t *testing.T) {
	if rows := usageDoctorRows(config.Config{}, filepath.Join(t.TempDir(), "none")); len(rows) != 0 {
		t.Errorf("doctor says %+v", rows)
	}
}

// The box side of it, with a real box manager: a fold between two box folders,
// and the way a box home's chats are carried.
func TestBoxMovesWithUsageOffCountOnce(t *testing.T) {
	d := newCombineData(t)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	boxes, err := box.New(box.Options{DockerBin: "/bin/false", Image: "img", Instance: "TEST", IdleTTL: time.Hour, StateRoot: d.data, Client: &spawnClient{running: map[string]bool{}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := func(acct string) string {
		return box.ConversationsDir(d.data, boxes.ConversationsKeyFor(ws, acct, "p"))
	}
	from, to := filepath.Join(dir(account.Default), "-w", sidD+".jsonl"), filepath.Join(dir(account.BoxAccount), "-w", sidD+".jsonl")
	d.put(t, from, usageLine(sidD, 500))
	home := filepath.Join(d.data, "boxstate", "agentbox-old", ".claude", "projects", "-w", sidE+".jsonl")
	d.put(t, home, usageLine(sidE, 60))
	before := d.counted(t)
	if !strings.Contains(before, sidD) || !strings.Contains(before, sidE) {
		t.Fatalf("the box chats do not count: %s", before)
	}
	fold := func() error {
		return boxes.FoldConversations(context.Background(), ws, account.Default, account.BoxAccount, "p")
	}

	fix := d.brokenDB(t)
	p := d.openWith(t, usageOff).startAsServe(boxes.SetPause)
	if err := fold(); !errors.Is(err, account.ErrUsageData) || !isThere(from) || isThere(to) {
		t.Fatalf("with no way to carry: %v", err)
	}
	carry, done := p.moves.Adoption()
	if err := carry(home, home+"x"); !errors.Is(err, account.ErrUsageData) {
		t.Fatalf("the adoption is told %v", err)
	}
	done()
	fix()
	if err := fold(); err != nil || isThere(from) || !isThere(to) {
		t.Fatalf("not folded: %v", err)
	}
	// As adoptConversations does it: told, then moved.
	adopted := filepath.Join(dir(account.BoxAccount), "-w", sidE+".jsonl")
	carry, done = p.moves.Adoption()
	if err := carry(home, adopted); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(home, adopted); err != nil {
		t.Fatal(err)
	}
	done()
	p.close()
	d.wantCounted(t, before)
}

// An opening that hangs holds up neither the caller past its wait nor a second
// opening, and what opens too late is closed.
func TestUsageCarryBoundsTheOpening(t *testing.T) {
	db := filepath.Join(t.TempDir(), "a.db")
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	was := usageCarryWait
	usageCarryWait = 20 * time.Millisecond
	t.Cleanup(func() { usageCarryWait = was })
	opened, answer := make(chan bool, 9), make(chan struct{})
	u := &usageCarry{path: db, slot: make(chan struct{}, 1), open: func() (*analytics.Service, error) {
		opened <- true
		<-answer
		return analytics.OpenCarrier(db, nil)
	}}
	for range 2 {
		carry, done := u.Adoption()
		if err := carry("/a", "/b"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v", err)
		}
		done()
	}
	if len(opened) != 1 {
		t.Fatalf("%d openings at once", len(opened))
	}
	close(answer)
	usageCarryWait = 10 * time.Second
	carry, done := u.Adoption()
	defer done()
	if err := carry("/a", "/b"); err != nil {
		t.Fatal(err)
	}
}

// A box start waits for the adoption: it opens the database once however many
// chats move, not at all when none does, and closes it.
func TestUsageCarryOpensOncePerAdoption(t *testing.T) {
	db := filepath.Join(t.TempDir(), "a.db")
	var opened []*analytics.Service
	u := &usageCarry{path: db, slot: make(chan struct{}, 1), open: func() (*analytics.Service, error) {
		svc, err := analytics.OpenCarrier(db, nil)
		opened = append(opened, svc)
		return svc, err
	}}
	adopt := func(moves int) {
		t.Helper()
		carry, done := u.Adoption()
		defer done()
		for range moves {
			if err := carry("/a", "/b"); err != nil {
				t.Fatal(err)
			}
		}
	}
	adopt(3)
	if len(opened) != 0 || isThere(db) {
		t.Fatal("a database was made")
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	adopt(0)
	if len(opened) != 0 {
		t.Fatal("opened with nothing to move")
	}
	adopt(3)
	if len(opened) != 1 {
		t.Fatalf("opened %d times", len(opened))
	}
	if err := opened[0].CarryOffsets("/a", "/b"); err == nil {
		t.Fatal("it is still open")
	}
}

// The advice for a database that will not open is no use when its folder is
// missing: there is no file to move away.
func TestUsageDoctorRowsMissingFolder(t *testing.T) {
	data := t.TempDir()
	folder := filepath.Join(data, "disk")
	cfg := config.Config{Analytics: config.AnalyticsConfig{DBPath: filepath.Join(folder, "a.db")}}
	rows := usageDoctorRows(cfg, data)
	if len(rows) != 1 || rows[0].Status != doctor.Warn {
		t.Fatalf("doctor says %+v", rows)
	}
	for _, want := range []string{folder + " does not exist", "mount", "create", "analytics.db_path"} {
		if !strings.Contains(rows[0].Detail, want) {
			t.Errorf("%q is not in: %s", want, rows[0].Detail)
		}
	}
	if strings.Contains(rows[0].Detail, "-wal") {
		t.Errorf("it says to move files that are not there: %s", rows[0].Detail)
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if rows := usageDoctorRows(cfg, data); len(rows) != 0 {
		t.Errorf("with the folder: %+v", rows)
	}
}

// A missing file is "nothing was counted" only where it could be seen.
func TestUsageDBThere(t *testing.T) {
	dir := t.TempDir()
	gone, link := filepath.Join(dir, "a.db"), filepath.Join(dir, "link.db")
	if err := os.Symlink(filepath.Join(dir, "elsewhere.db"), link); err != nil {
		t.Fatal(err)
	}
	if there, err := usageDBThere(gone); there || err != nil {
		t.Errorf("no file: %v %v", there, err)
	}
	for _, p := range []string{link, filepath.Join(dir, "disk", "a.db")} {
		if there, err := usageDBThere(p); there || err == nil {
			t.Errorf("%s: %v %v, want an error", p, there, err)
		}
	}
	if there, err := usageDBThere(dir); !there || err != nil {
		t.Errorf("something is there: %v %v", there, err)
	}
}
