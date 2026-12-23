package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/memhome"
	"github.com/culiops/culibox/internal/session"
)

// notesProc is a daemon next to a private-copy box that started on claude-box:
// the box's record names that account's memory folder.
type notesProc struct {
	*homeFx
	st   *account.Store
	old  string // claude-box's memory folder of the project
	def  string // the default account's
	live bool
}

func newNotesProc(t *testing.T) *notesProc {
	t.Helper()
	p := &notesProc{homeFx: newHomeFx(t)}
	p.def = p.source
	p.start()
	if _, err := p.st.Create(account.Account{Name: account.BoxAccount, Provider: account.ProviderClaude,
		TokenSecret: account.TokenID(account.BoxAccount)}); err != nil {
		t.Fatal(err)
	}
	p.old = filepath.Join(p.st.Root(account.BoxAccount), "claude", "projects", memhome.ClaudeProjectSlug(p.of), "memory")
	recs, err := filepath.Glob(filepath.Join(p.data, "memory-home", "*.json"))
	if err != nil || len(recs) != 1 {
		t.Fatalf("records: %v, %v", recs, err)
	}
	b, err := os.ReadFile(recs[0])
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	rec["source"], rec["account"] = p.old, account.BoxAccount
	if b, err = json.Marshal(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recs[0], b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// start is a daemon's start: the store read anew, the hooks as serve sets them.
func (p *notesProc) start() {
	p.t.Helper()
	if p.st != nil {
		p.st.Close()
	}
	st, err := account.Open(filepath.Join(p.data, "accounts.json"), p.data, filepath.Join(filepath.Dir(p.of), "claude"))
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { st.Close() })
	st.SetMemoryMerge(account.MergeHooks{Live: func(string) bool { return p.live }, Now: time.Now})
	p.st, p.h.placeNotes, p.h.homeErrs = st, st.WithMemory, nil
}

func (p *notesProc) record() {
	p.t.Helper()
	if _, err := p.st.RecordCombined(""); err != nil {
		p.t.Fatal(err)
	}
}

func (p *notesProc) merge() {
	p.t.Helper()
	if _, err := p.st.MergeCombinedMemory(); err != nil {
		p.t.Fatal(err)
	}
}

func (p *notesProc) note(name, body string) { write0644(p.t, filepath.Join(p.conv, name), body) }

// home brings home and wants n notes to come.
func (p *notesProc) comes(n int) {
	p.t.Helper()
	got := p.h.bringHome(context.Background(), p.c)
	if got == nil {
		got = &session.HomeCopy{}
	}
	if got.Error != "" || got.Notes != n {
		p.t.Fatalf("%d notes came home, %q; want %d", got.Notes, got.Error, n)
	}
}

// holds wants exactly these notes, "name=text", in the default memory, each with
// one line in the index.
func (p *notesProc) holds(want ...string) {
	p.t.Helper()
	ents, err := os.ReadDir(p.def)
	if err != nil {
		p.t.Fatal(err)
	}
	index, _ := os.ReadFile(filepath.Join(p.def, "MEMORY.md"))
	var got []string
	for _, e := range ents {
		if e.Name() == "MEMORY.md" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(p.def, e.Name()))
		if err != nil {
			p.t.Fatal(err)
		}
		got = append(got, e.Name()+"="+string(b))
		if n := strings.Count(string(index), "("+e.Name()+")"); n != 1 {
			p.t.Errorf("%s has %d lines in the index:\n%s", e.Name(), n, index)
		}
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		p.t.Fatalf("the default memory holds %q, want %q", got, want)
	}
}

// A box that started on claude-box goes on after Combine: what it saves lands in
// the memory the person's sessions read, once, also after a daemon restart.
func TestCombineBoxNotesComeHome(t *testing.T) {
	for name, before := range map[string][]string{"with old notes": {"a.md=1", "b.md=x"}, "without": {"b.md=x"}} {
		t.Run(name, func(t *testing.T) {
			p := newNotesProc(t)
			if len(before) == 2 {
				p.note("a.md", "1")
				p.comes(1)
			}
			p.record()
			p.merge()
			p.note("b.md", "x")
			p.comes(1)
			p.holds(before...)
			p.comes(0)

			p.start()
			p.merge()
			p.comes(0)
			p.note("b.md", "y")
			p.note("c.md", "z")
			p.comes(2)
			before[len(before)-1] = "b.md=y"
			p.holds(append(before, "c.md=z")...)
		})
	}
}

// Restarted between the record and the merge, before anything came home.
func TestCombineBoxNotesAfterARestart(t *testing.T) {
	p := newNotesProc(t)
	p.note("a.md", "1")
	p.comes(1)
	p.record()
	p.start()
	p.note("a.md", "2")
	p.note("b.md", "x")
	p.comes(2)
	p.holds("a.md=2", "b.md=x")
	p.merge()
	p.holds("a.md=2", "b.md=x")
	p.comes(0)
}

// While a Host session still runs in the old folder its memory waits, and the
// box goes on: nothing it changes comes home a second time with the merge.
func TestCombineBoxNotesWhileTheMergeWaits(t *testing.T) {
	p := newNotesProc(t)
	p.note("a.md", "1")
	p.comes(1)
	p.live = true
	p.record()
	p.merge()
	for _, v := range []string{"2", "3"} {
		p.note("a.md", v)
		p.comes(1)
		p.holds("a.md=" + v)
	}
	p.live = false
	p.merge()
	p.holds("a.md=3")
	p.note("a.md", "4")
	p.comes(1)
	p.holds("a.md=4")
}

// The click and the merge arrive while a note is on its way into the old folder.
func TestCombineBoxNotesOverlapTheMerge(t *testing.T) {
	p := newNotesProc(t)
	p.note("a.md", "1")
	p.comes(1)
	p.note("a.md", "2")
	p.note("b.md", "x")
	merged := make(chan struct{})
	p.h.placeNotes = func(source string, write func(dir, old string) error) error {
		return p.st.WithMemory(source, func(dir, old string) error {
			p.record()
			go func() { defer close(merged); _, _ = p.st.MergeCombinedMemory() }()
			time.Sleep(30 * time.Millisecond)
			return write(dir, old)
		})
	}
	p.comes(2)
	<-merged
	p.h.placeNotes = p.st.WithMemory
	p.holds("a.md=2", "b.md=x")
	p.comes(0)
	p.note("a.md", "3")
	p.comes(1)
	p.holds("a.md=3", "b.md=x")
}
