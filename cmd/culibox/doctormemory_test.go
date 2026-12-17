package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/session"
)

func TestDoctorListsSplitMemory(t *testing.T) {
	data := t.TempDir()
	if rows := memorySplitRows(data); len(rows) != 0 {
		t.Fatalf("no status file: rows = %+v", rows)
	}
	write := func(s string) {
		p := filepath.Join(data, "memory-merge-status.json")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"version":1,"split":{}}`)
	if rows := memorySplitRows(data); len(rows) != 0 {
		t.Fatalf("nothing split: rows = %+v", rows)
	}
	write(`{"version":1,"split":{"work/-home-u-repo":{"reason":"a host session of this account is running","at":"2026-12-17T10:00:00Z"}}}`)
	rows := memorySplitRows(data)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.Status != doctor.Warn || r.Check != "memory-split" {
		t.Fatalf("row = %+v", r)
	}
	for _, want := range []string{`"work"`, "-home-u-repo", "a host session of this account is running"} {
		if !strings.Contains(r.Detail, want) {
			t.Errorf("detail %q lacks %q", r.Detail, want)
		}
	}
	write(`not json`)
	if rows := memorySplitRows(data); len(rows) != 1 || rows[0].Status != doctor.Warn || rows[0].Check != "memory-split" {
		t.Fatalf("unreadable status: rows = %+v", rows)
	}
}

// The serve hooks: only a host-tier session of that account that has not
// exited is live; the audit row is memory_merge / account / culibox.
func TestMemoryMergeHooks(t *testing.T) {
	infos := []session.Info{
		{Account: "work", Runtime: config.RuntimeBox},
		{Account: "work", Runtime: config.RuntimeHost, Exited: true},
		{Account: "other", Runtime: config.RuntimeHost},
	}
	var got []broker.CredEvent
	h := memoryMergeHooks(func() []session.Info { return infos }, func(e broker.CredEvent) error { got = append(got, e); return nil })
	if h.Live("work") {
		t.Fatal("boxed or exited sessions made the account live")
	}
	if !h.Live("other") {
		t.Fatal("a running host session is live")
	}
	infos = append(infos, session.Info{Account: "work"}) // an old record with no runtime runs on the host
	if !h.Live("work") {
		t.Fatal("a session with no runtime is a host session")
	}
	if err := h.Audit("work", "s: 2 notes"); err != nil {
		t.Fatal(err)
	}
	want := broker.CredEvent{Action: "memory_merge", Kind: "account", Name: "work", Actor: "culibox", Detail: "s: 2 notes"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("audit = %+v", got)
	}
}
