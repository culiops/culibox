package account

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/culiops/culibox/internal/analytics"
)

const (
	chatA = "aaaaaaaa-0000-4000-8000-000000000001"
	chatB = "bbbbbbbb-0000-4000-8000-000000000002"
	chatC = "cccccccc-0000-4000-8000-000000000003"
)

var chatDay = time.Date(2026, 8, 5, 10, 0, 0, 0, time.UTC)

// mover is a combined install: src and dst are the two config folders, svc the
// usage data over both.
type mover struct {
	t        *testing.T
	s        *Store
	data     string
	src, dst string
	svc      *analytics.Service
	inUse    InUse
	moved    []string
	want     map[string]string // what the default folder must hold in the end
	usage    int64             // input tokens of every line written
}

func newMover(t *testing.T, extraRoots ...string) *mover {
	t.Helper()
	s, data := newStore(t)
	initShaped(t, s, false)
	if _, err := s.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	home := filepath.Dir(s.defaultDir)
	svc, err := analytics.New(filepath.Join(t.TempDir(), "a.db"), append(analytics.DefaultRoots(home, data), extraRoots...), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	svc.SetHome(home)
	svc.SetBoxState(filepath.Join(data, "boxstate"))
	return &mover{t: t, s: s, data: data, src: s.CombinedDir(), dst: s.defaultDir, svc: svc, want: map[string]string{}}
}

func (m *mover) hooks() MoveHooks {
	return MoveHooks{Paused: m.svc.Paused, InUse: func() (InUse, error) { return m.inUse, nil },
		Moved: func(sid string) { m.moved = append(m.moved, sid) }}
}

func (m *mover) run(only ...string) CombineResult {
	m.t.Helper()
	r, err := m.s.MoveHostChats(context.Background(), only, m.hooks())
	if err != nil {
		m.t.Fatal(err)
	}
	return r
}

func (m *mover) pass() {
	m.t.Helper()
	if _, err := m.svc.Ingest(); err != nil {
		m.t.Fatal(err)
	}
}

func (m *mover) total() int64 {
	m.t.Helper()
	rows, err := m.svc.ByDayModel("2026-08-01", "2026-08-31", analytics.Where{})
	if err != nil {
		m.t.Fatal(err)
	}
	var n int64
	for _, r := range rows {
		n += r.Input
	}
	return n
}

// file writes rel in the account folder, to be found in the default folder.
func (m *mover) file(rel, body string) {
	m.t.Helper()
	writeNote(m.t, filepath.Join(m.src, rel), body)
	m.want[rel] = body
}

// say appends n answers of 10 input tokens to the transcript rel.
func (m *mover) say(rel, sid string, n int) {
	m.t.Helper()
	body := m.want[rel]
	for i := range n {
		body += fmt.Sprintf(`{"sessionId":%q,"timestamp":"2026-08-05T10:00:00Z","message":{"role":"assistant","id":"msg_%s_%d_%d","model":"m1","usage":{"input_tokens":10,"output_tokens":1}}}`+"\n",
			sid, filepath.Base(rel), len(body), i)
	}
	m.usage += int64(n) * 10
	m.file(rel, body)
}

// chat writes a whole chat; a pass has read all but its last lines.
func (m *mover) chat(slug, sid string) {
	m.t.Helper()
	main := "projects/" + slug + "/" + sid + ".jsonl"
	sub := "projects/" + slug + "/" + sid + "/subagents/agent-1.jsonl"
	m.say(main, sid, 2)
	m.say(sub, sid, 1)
	m.file("projects/"+slug+"/"+sid+"/tool-results/r.txt", "result "+sid)
	m.file("file-history/"+sid+"/f@v1", "old text "+sid)
	m.pass()
	m.say(main, sid, 1)
	m.say(sub, sid, 1)
	if err := os.Chtimes(filepath.Join(m.src, main), chatDay, chatDay); err != nil {
		m.t.Fatal(err)
	}
}

// files is every file below dir, by its path in it. A link reads "-> target".
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			out[rel] = "-> " + l
			return err
		case !d.Type().IsRegular():
			out[rel] = d.Type().String()
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = string(b)
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return out
}

// chatFiles is files without the account's own provisioned ones.
func chatFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for rel, b := range files(t, dir) {
		if strings.HasPrefix(rel, "projects/") || strings.HasPrefix(rel, "file-history/") {
			out[rel] = b
		}
	}
	return out
}

func (m *mover) wantAllMoved() {
	m.t.Helper()
	if got := chatFiles(m.t, m.dst); !reflect.DeepEqual(got, m.want) {
		m.t.Fatalf("default folder = %q\nwant %q", got, m.want)
	}
	if got := chatFiles(m.t, m.src); len(got) != 0 {
		m.t.Fatalf("left in the account folder: %q", got)
	}
}

func (m *mover) wantTotal() {
	m.t.Helper()
	m.pass()
	m.pass()
	if got := m.total(); got != m.usage {
		m.t.Fatalf("usage = %d, want %d", got, m.usage)
	}
}

// setFS replaces calls of the mover for one test.
func setFS(t *testing.T, f func()) {
	t.Helper()
	old := chatFS
	t.Cleanup(func() { chatFS = old })
	f()
}

// otherDisk makes every link and folder rename fail as between two disks.
func otherDisk(t *testing.T) {
	setFS(t, func() {
		no := func(int, string, int, string) error { return unix.EXDEV }
		chatFS.link, chatFS.rename = no, no
	})
}

func wantCounts(t *testing.T, r CombineResult, chats, waiting int, taken ...string) {
	t.Helper()
	if r.Chats != chats || r.Waiting != waiting || !(len(r.Taken) == 0 && len(taken) == 0 || reflect.DeepEqual(r.Taken, taken)) {
		t.Fatalf("result = %+v; want %d moved, %d waiting, taken %q", r, chats, waiting, taken)
	}
}

func TestMoveChats(t *testing.T) {
	for _, disk := range []string{"one disk", "two disks"} {
		t.Run(disk, func(t *testing.T) {
			m := newMover(t)
			if disk == "two disks" {
				otherDisk(t)
			}
			m.chat("-p", chatA)
			m.chat("-q", chatB)
			m.say("projects/-p/agent-old.jsonl", chatA, 1)
			m.pass()
			m.say("projects/-p/agent-old.jsonl", chatA, 1)
			// Not chats: these stay.
			writeNote(t, filepath.Join(m.src, "projects/-p/memory/MEMORY.md"), "notes")
			writeNote(t, filepath.Join(m.src, "projects/-p/other.txt"), "x")
			writeNote(t, filepath.Join(m.src, "history.jsonl"), "x")
			// A chat of the default account in the same project.
			own := "projects/-p/" + chatC + ".jsonl"
			writeNote(t, filepath.Join(m.dst, own), "own\n")
			m.want[own] = "own\n"

			r := m.run()
			wantCounts(t, r, 2, 0)
			if !reflect.DeepEqual(m.moved, []string{chatA, chatB}) {
				t.Fatalf("Moved = %v", m.moved)
			}
			if got := chatFiles(t, m.dst); !reflect.DeepEqual(got, m.want) {
				t.Fatalf("default folder = %q\nwant %q", got, m.want)
			}
			if got := chatFiles(t, m.src); len(got) != 2 {
				t.Fatalf("account folder = %q, want memory and other.txt only", got)
			}
			if readStr(t, filepath.Join(m.src, "history.jsonl")) != "x" {
				t.Fatal("history.jsonl changed")
			}
			fi, err := os.Stat(filepath.Join(m.dst, "projects/-p", chatA+".jsonl"))
			if err != nil || !fi.ModTime().Equal(chatDay) || fi.Mode().Perm() != 0o600 {
				t.Fatalf("transcript = %v %v %v", fi.ModTime(), fi.Mode(), err)
			}
			if fi, err := os.Stat(filepath.Join(m.dst, "projects/-q")); err != nil || fi.Mode().Perm() != 0o700 {
				t.Fatalf("new folder = %v %v", fi, err)
			}
			if fi, err := os.Stat(filepath.Join(m.src, "projects/-q")); err != nil || !fi.IsDir() {
				t.Fatalf("the emptied project folder: %v", err)
			}
			m.wantTotal()

			before := files(t, m.dst)
			wantCounts(t, m.run(), 0, 0)
			if got := files(t, m.dst); !reflect.DeepEqual(got, before) {
				t.Fatalf("a second run changed the default folder: %q", got)
			}
			m.wantTotal()
		})
	}
}

func TestMoveNeedsCombinedAndInUse(t *testing.T) {
	s, _ := newStore(t)
	initShaped(t, s, false)
	free := func() (InUse, error) { return InUse{}, nil }
	if _, err := s.MoveHostChats(context.Background(), nil, MoveHooks{InUse: free}); err == nil {
		t.Fatal("moved chats of an account that is not combined")
	}
	m := newMover(t)
	m.chat("-p", chatA)
	if _, err := m.s.MoveHostChats(context.Background(), nil, MoveHooks{}); err == nil {
		t.Fatal("moved with no word on what is in use")
	}
	boom := errors.New("boom")
	h := m.hooks()
	h.InUse = func() (InUse, error) { return InUse{}, boom }
	if _, err := m.s.MoveHostChats(context.Background(), nil, h); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if got := chatFiles(t, m.dst); len(got) != 0 {
		t.Fatalf("moved %q", got)
	}
	// No usage data at all: the move is the same.
	r, err := m.s.MoveHostChats(context.Background(), nil, MoveHooks{InUse: free})
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, r, 1, 0)
	m.wantAllMoved()
}

func TestMoveOnly(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	m.chat("-p", chatB)
	wantCounts(t, m.run(chatB), 1, 0)
	if r, err := m.s.MoveHostChats(context.Background(), []string{}, m.hooks()); err != nil || r.Chats != 0 {
		t.Fatalf("no ids = %+v %v, want nothing moved", r, err)
	}
	if fileBytes(t, filepath.Join(m.src, "projects/-p", chatA+".jsonl")) == nil {
		t.Fatal("the other chat moved too")
	}
	wantCounts(t, m.run(), 1, 0)
	m.wantAllMoved()
	m.wantTotal()
}

// A chat in use waits whole; the others move. A live session with no known
// chat holds its whole project.
func TestMoveWaitsForLiveChats(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	m.chat("-p", chatB)
	m.chat("-q", chatC)
	m.say("projects/-p/agent-old.jsonl", chatA, 1)
	m.inUse = InUse{IDs: map[string]bool{chatA: true}, Slugs: map[string]bool{"-q": true}}
	wantCounts(t, m.run(), 1, 2)
	left := chatFiles(t, m.src)
	if len(left) != 9 { // four files each for A and C, and the loose one
		t.Fatalf("left = %q", left)
	}
	// The live session goes on writing where it is.
	m.say("projects/-p/"+chatA+".jsonl", chatA, 1)
	m.wantTotal()
	m.inUse = InUse{}
	wantCounts(t, m.run(), 2, 0)
	m.wantAllMoved()
	m.wantTotal()

	// Only a loose file waits: the caller still has to come back.
	m.say("projects/-r/agent-old.jsonl", chatA, 1)
	m.inUse = InUse{Slugs: map[string]bool{"-r": true}}
	wantCounts(t, m.run(), 0, 1)
	m.inUse = InUse{}
	wantCounts(t, m.run(), 0, 0)
	m.wantAllMoved()
}

type crash struct{ step string }

// A crash after any step: the next run finishes, every byte is there once and
// is counted once, also when a usage pass ran in between.
func TestMoveInterrupted(t *testing.T) {
	for _, disk := range []string{"one disk", "file by file", "two disks"} {
		for _, passBetween := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, pass between %v", disk, passBetween), func(t *testing.T) {
				var steps []string
				for n := 1; ; n++ {
					m := newMover(t)
					m.chat("-p", chatA)
					m.say("projects/-p/"+chatB+".jsonl", chatB, 2)
					switch disk {
					case "file by file": // the target has the folder already
						mustDir(t, filepath.Join(m.dst, "projects/-p", chatA))
					case "two disks":
						otherDisk(t)
					}
					at, stopped := 0, ""
					setFS(t, func() {
						chatFS.step = func(s string) {
							if at++; at == n {
								panic(crash{s})
							}
						}
					})
					func() {
						defer func() {
							if r := recover(); r != nil {
								stopped = r.(crash).step
							}
						}()
						m.run()
					}()
					chatFS.step = nil
					if stopped == "" {
						m.wantAllMoved()
						if n < 8 {
							t.Fatalf("only %d steps: %v", n-1, steps)
						}
						t.Logf("%d steps: %s", n-1, strings.Join(steps, ", "))
						return
					}
					steps = append(steps, stopped)
					if passBetween {
						m.pass()
					}
					m.s = reopen(t, m.s, m.data)
					m.run()
					m.wantAllMoved()
					m.wantTotal()
					wantCounts(t, m.run(), 0, 0)
				}
			})
		}
	}
}

// The person went on with a chat whose move was cut off before its source was
// removed: the target holds the old bytes and more, so the source goes.
func TestMoveFinishesACopyWrittenSince(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	rel := "projects/-p/" + chatA + ".jsonl"
	m.want[rel] += "more\n"
	writeNote(t, filepath.Join(m.dst, rel), m.want[rel])
	wantCounts(t, m.run(), 1, 0)
	m.wantAllMoved()
}

func TestMoveNeverReplaces(t *testing.T) {
	for _, body := range []string{"another chat, longer than the one that would come here" + strings.Repeat(".", 2000), "short", ""} {
		m := newMover(t)
		m.chat("-p", chatA)
		m.chat("-p", chatB)
		m.say("projects/-p/agent-old.jsonl", chatB, 1)
		before := chatFiles(t, m.src)
		relA, relOld := "projects/-p/"+chatA+".jsonl", "projects/-p/agent-old.jsonl"
		writeNote(t, filepath.Join(m.dst, relA), body)
		writeNote(t, filepath.Join(m.dst, relOld), body)
		for range 2 {
			r := m.run()
			if !reflect.DeepEqual(r.Taken, []string{"-p/" + chatA + ".jsonl", "-p/agent-old.jsonl"}) {
				t.Fatalf("taken = %q", r.Taken)
			}
		}
		if readStr(t, filepath.Join(m.dst, relA)) != body || readStr(t, filepath.Join(m.dst, relOld)) != body {
			t.Fatal("a file of the default account was replaced")
		}
		// The chat that stays, stays whole.
		left := chatFiles(t, m.src)
		if len(left) != 5 {
			t.Fatalf("left = %q", left)
		}
		for rel, b := range left {
			if before[rel] != b {
				t.Fatalf("%s changed", rel)
			}
		}
	}
}

// A side file whose name is taken stays, is listed, and the rest still moves.
func TestMoveMergesASideFolder(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	res := "projects/-p/" + chatA + "/tool-results/r.txt"
	writeNote(t, filepath.Join(m.dst, res), "something else")
	wantCounts(t, m.run(), 1, 0, "-p/"+chatA)
	if got := chatFiles(t, m.src); len(got) != 1 || got[res] != m.want[res] {
		t.Fatalf("left = %q", got)
	}
	m.want[res] = "something else"
	if got := chatFiles(t, m.dst); !reflect.DeepEqual(got, m.want) {
		t.Fatalf("default folder = %q", got)
	}
	m.wantTotal()
}

// StillLeft keeps the names a later run cannot say again: folders of chats that
// moved. Any other name a full run says itself.
func TestStillLeft(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	writeNote(t, filepath.Join(m.dst, "projects/-p/"+chatA+"/tool-results/r.txt"), "something else")
	writeNote(t, filepath.Join(m.dst, "file-history/"+chatA+"/f@v1"), "something else")
	r := m.run()
	side, hist := "-p/"+chatA, "file-history/"+chatA
	wantCounts(t, r, 1, 0, side, hist)
	writeNote(t, filepath.Join(m.src, "projects/-p/"+chatB+".jsonl"), "x")
	names := append(slices.Clone(r.Taken), "projects", "-p", "-p/"+chatB+".jsonl", "-p/"+chatC, "-gone/"+chatA, "../"+chatA, "")
	left := func(want ...string) {
		t.Helper()
		got, err := m.s.StillLeft(names)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("left = %q, %v; want %q", got, err, want)
		}
	}
	left(side, hist)
	if err := os.RemoveAll(filepath.Join(m.src, "file-history", chatA)); err != nil {
		t.Fatal(err)
	}
	left(side)
	if err := os.RemoveAll(m.src); err != nil {
		t.Fatal(err)
	}
	left()
}

func TestMoveTakenIsCapped(t *testing.T) {
	m := newMover(t)
	for i := range takenMax + 5 {
		rel := fmt.Sprintf("projects/-p/%08d-0000-4000-8000-000000000001.jsonl", i)
		writeNote(t, filepath.Join(m.src, rel), "a")
		writeNote(t, filepath.Join(m.dst, rel), "b")
	}
	// Listed last, and only this run can name it: it is not what the cap drops.
	m.chat("-z", chatA)
	writeNote(t, filepath.Join(m.dst, "projects/-z/"+chatA+"/tool-results/r.txt"), "something else")
	r := m.run()
	if len(r.Taken) != takenMax || !slices.Contains(r.Taken, "-z/"+chatA) {
		t.Fatalf("taken = %d names: %q", len(r.Taken), r.Taken)
	}
	many := make([]string, takenMax)
	for i := range many {
		many[i] = fmt.Sprintf("-a/%08d-0000-4000-8000-000000000001.jsonl", i)
	}
	if got := MergeTaken(many, []string{"-z/" + chatA, many[0]}); len(got) != takenMax || !slices.Contains(got, "-z/"+chatA) || !slices.IsSorted(got) {
		t.Fatalf("merged = %q", got)
	}
}

func TestMoveLeavesLinksAndSpecialFiles(t *testing.T) {
	m := newMover(t)
	out := filepath.Join(t.TempDir(), "outside")
	writeNote(t, filepath.Join(out, chatA+".jsonl"), "outside\n")
	link := func(target, rel string) {
		t.Helper()
		p := filepath.Join(m.src, rel)
		mustDir(t, filepath.Dir(p))
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	link(out, "projects/-linked")
	link(filepath.Join(out, chatA+".jsonl"), "projects/-p/"+chatA+".jsonl")
	if err := unix.Mkfifo(filepath.Join(m.src, "projects/-p", chatB+".jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A real chat with a link in its side folder, and a linked history folder.
	m.say("projects/-p/"+chatC+".jsonl", chatC, 1)
	m.file("projects/-p/"+chatC+"/a.txt", "a")
	link(out, "projects/-p/"+chatC+"/l")
	link(out, "file-history/"+chatC)

	r := m.run()
	wantCounts(t, r, 1, 0, "-linked", "-p/"+chatA+".jsonl", "-p/"+chatB+".jsonl", "-p/"+chatC, "file-history/"+chatC)
	if got := chatFiles(t, m.dst); !reflect.DeepEqual(got, m.want) {
		t.Fatalf("default folder = %q\nwant %q", got, m.want)
	}
	if got := chatFiles(t, m.src); len(got) != 5 {
		t.Fatalf("left = %q", got)
	}
	if got := files(t, out); len(got) != 1 || got[chatA+".jsonl"] != "outside\n" {
		t.Fatalf("outside = %q", got)
	}
}

// A project folder in ~/.claude/projects that is a link: nothing is written
// through it.
func TestMoveIntoALinkedProjectFolder(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	out := t.TempDir()
	mustDir(t, filepath.Join(m.dst, "projects"))
	if err := os.Symlink(out, filepath.Join(m.dst, "projects/-p")); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, m.run(), 0, 0, "-p/"+chatA+".jsonl")
	if got := files(t, out); len(got) != 0 {
		t.Fatalf("written through the link: %q", got)
	}
	if got := chatFiles(t, m.src); !reflect.DeepEqual(got, m.want) {
		t.Fatalf("account folder = %q", got)
	}
}

// ~/.claude/projects itself may be the person's own link, and may even lead
// into the account folder, where every chat is already in place.
func TestMoveIntoLinkedProjects(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	real := filepath.Join(t.TempDir(), "elsewhere")
	mustDir(t, real)
	if err := os.Symlink(real, filepath.Join(m.dst, "projects")); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, m.run(), 1, 0)
	if got := files(t, real)["-p/"+chatA+".jsonl"]; got != m.want["projects/-p/"+chatA+".jsonl"] {
		t.Fatalf("moved = %q", got)
	}

	m = newMover(t)
	m.chat("-p", chatA)
	for _, d := range []string{"projects", "file-history"} {
		if err := os.Symlink(filepath.Join(m.src, d), filepath.Join(m.dst, d)); err != nil {
			t.Fatal(err)
		}
	}
	wantCounts(t, m.run(), 0, 0)
	if got := chatFiles(t, m.src); !reflect.DeepEqual(got, m.want) {
		t.Fatalf("account folder = %q", got)
	}
}

type fullDisk struct {
	w    io.Writer
	left int
}

func (d *fullDisk) Write(p []byte) (int, error) {
	if len(p) > d.left {
		n, _ := d.w.Write(p[:d.left])
		d.left = 0
		return n, unix.ENOSPC
	}
	d.left -= len(p)
	return d.w.Write(p)
}

// A disk that fills half way through a copy: the source is whole, the target
// shows nothing, and the run stops.
func TestMoveOntoAFullDisk(t *testing.T) {
	m := newMover(t)
	otherDisk(t)
	m.say("projects/-p/"+chatA+".jsonl", chatA, 3)
	m.say("projects/-p/"+chatB+".jsonl", chatB, 3)
	copies := 0
	chatFS.out = func(f *os.File) io.Writer { copies++; return &fullDisk{f, 100} }
	r, err := m.s.MoveHostChats(context.Background(), nil, m.hooks())
	if !errors.Is(err, unix.ENOSPC) || r.Chats != 0 || copies != 1 {
		t.Fatalf("result = %+v, %v after %d copies", r, err, copies)
	}
	if got := chatFiles(t, m.dst); len(got) != 0 {
		t.Fatalf("left at the target: %q", got)
	}
	if got := chatFiles(t, m.src); !reflect.DeepEqual(got, m.want) {
		t.Fatalf("account folder = %q", got)
	}
	m.wantTotal()
}

// A source written to while it is copied is not in any known session: it stays
// and comes later.
func TestMoveSourceChangesDuringTheCopy(t *testing.T) {
	m := newMover(t)
	otherDisk(t)
	rel := "projects/-p/" + chatA + ".jsonl"
	m.say(rel, chatA, 3)
	chatFS.step = func(s string) {
		if s == "copied" {
			chatFS.step = nil
			m.say(rel, chatA, 1)
		}
	}
	wantCounts(t, m.run(), 0, 1)
	if got := chatFiles(t, m.dst); len(got) != 0 {
		t.Fatalf("left at the target: %q", got)
	}
	wantCounts(t, m.run(), 1, 0)
	m.wantAllMoved()
	m.wantTotal()
}

// When the source cannot be removed the new name goes again: a chat under two
// names would be counted twice from then on.
func TestMoveUndoneWhenTheSourceStays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes files from a read-only folder")
	}
	m := newMover(t)
	m.say("projects/-p/"+chatA+".jsonl", chatA, 1)
	m.say("projects/-q/"+chatB+".jsonl", chatB, 1)
	dir := filepath.Join(m.src, "projects/-p")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	r, err := m.s.MoveHostChats(context.Background(), nil, m.hooks())
	if !errors.Is(err, fs.ErrPermission) || r.Chats != 1 {
		t.Fatalf("result = %+v, %v; want the other chat moved and the error", r, err)
	}
	if fileBytes(t, filepath.Join(m.dst, "projects/-p", chatA+".jsonl")) != nil {
		t.Fatal("the chat has two names")
	}
	os.Chmod(dir, 0o700)
	wantCounts(t, m.run(), 1, 0)
	m.wantAllMoved()
	m.wantTotal()
}

// The move starts while a pass runs, and passes keep coming: totals hold.
func TestMoveBesideUsagePasses(t *testing.T) {
	m := newMover(t)
	for i := range 20 {
		sid := fmt.Sprintf("%08d-0000-4000-8000-000000000001", i)
		m.say("projects/-p/"+sid+".jsonl", sid, 50)
		m.say("projects/-p/"+sid+"/subagents/agent-1.jsonl", sid, 50)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	started := make(chan struct{})
	go func() {
		defer close(done)
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = m.svc.Ingest()
			}
		}
	}()
	<-started
	wantCounts(t, m.run(), 20, 0)
	close(stop)
	<-done
	m.wantAllMoved()
	m.wantTotal()
}

// Two calls at once: each chat is moved and counted by one of them. A spawn can
// ask the Store meanwhile.
func TestMoveTwoCallsAtOnce(t *testing.T) {
	m := newMover(t)
	const n = 40
	for i := range n {
		sid := fmt.Sprintf("%08d-0000-4000-8000-000000000001", i)
		m.say("projects/-p/"+sid+".jsonl", sid, 1)
	}
	h := m.hooks()
	h.Moved = func(string) { m.s.List() }
	h.InUse = func() (InUse, error) { m.s.Canonical(BoxAccount); return InUse{}, nil }
	type out struct {
		r   CombineResult
		err error
	}
	c := make(chan out, 2)
	for range 2 {
		go func() {
			r, err := m.s.MoveHostChats(context.Background(), nil, h)
			c <- out{r, err}
		}()
	}
	total := 0
	for range 2 {
		o := <-c
		if o.err != nil {
			t.Fatal(o.err)
		}
		total += o.r.Chats
	}
	if total != n {
		t.Fatalf("counted %d chats, want %d", total, n)
	}
	m.wantAllMoved()
	m.wantTotal()
}

func TestMoveEndsWithItsContext(t *testing.T) {
	m := newMover(t)
	m.say("projects/-p/"+chatA+".jsonl", chatA, 1)
	m.s.chatMove <- struct{}{} // another mover
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.s.MoveHostChats(ctx, nil, m.hooks()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	<-m.s.chatMove
	wantCounts(t, m.run(), 1, 0)
}

// The real thing across two disks, where this machine has them.
func TestMoveAcrossRealDisks(t *testing.T) {
	m := newMover(t)
	m.chat("-p", chatA)
	mustDir(t, m.dst)
	var a, b unix.Stat_t
	real, err := os.MkdirTemp("/dev/shm", "culibox-move-test-")
	if err != nil {
		t.Skipf("no second disk: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(real) })
	if unix.Stat(real, &a) != nil || unix.Stat(m.src, &b) != nil || a.Dev == b.Dev {
		t.Skip("no second disk")
	}
	if err := os.Symlink(real, filepath.Join(m.dst, "projects")); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, m.run(), 1, 0)
	if got := files(t, real)["-p/"+chatA+".jsonl"]; got != m.want["projects/-p/"+chatA+".jsonl"] {
		t.Fatalf("moved = %q", got)
	}
	if got := chatFiles(t, m.src); len(got) != 0 {
		t.Fatalf("left = %q", got)
	}
}

func TestMoveManyChats(t *testing.T) {
	m := newMover(t)
	const n = 5000
	for i := range n {
		sid := fmt.Sprintf("%08d-0000-4000-8000-000000000001", i)
		slug := fmt.Sprintf("-p%d", i%20)
		m.file("projects/"+slug+"/"+sid+".jsonl", "a chat\n")
		m.file("projects/"+slug+"/"+sid+"/tool-results/r.txt", "r")
	}
	start := time.Now()
	h := m.hooks()
	h.Paused = nil // with usage data each carry waits for the disk, about 3 ms
	r, err := m.s.MoveHostChats(context.Background(), nil, h)
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, r, n, 0)
	took := time.Since(start)
	t.Logf("%d chats in %s", n, took)
	if took > time.Minute {
		t.Fatalf("took %s", took)
	}
	m.wantAllMoved()
}

// at runs f once, at the first step of that name.
func at(t *testing.T, step string, f func()) {
	t.Helper()
	setFS(t, func() {})
	chatFS.step = func(s string) {
		if s == step {
			chatFS.step = nil
			f()
		}
	}
}

// A writer nobody knows of appends after the copy has its name: the source
// stays, the copy goes, and each line is there and counted once.
func TestMoveSourceWrittenAfterPublish(t *testing.T) {
	m := newMover(t)
	otherDisk(t)
	rel := "projects/-p/" + chatA + ".jsonl"
	m.say(rel, chatA, 2)
	at(t, "published", func() { m.say(rel, chatA, 1) })
	wantCounts(t, m.run(), 0, 1)
	if got := chatFiles(t, m.src); !reflect.DeepEqual(got, m.want) {
		t.Fatalf("account folder = %q, want %q", got, m.want)
	}
	if got := chatFiles(t, m.dst); len(got) != 0 {
		t.Fatalf("left at the target: %q", got)
	}
	m.wantTotal()
	wantCounts(t, m.run(), 1, 0)
	m.wantAllMoved()
	m.wantTotal()
}

// Both sides written after the copy has its name: neither may go.
func TestMoveBothWrittenAfterPublish(t *testing.T) {
	m := newMover(t)
	otherDisk(t)
	rel := "projects/-p/" + chatA + ".jsonl"
	m.say(rel, chatA, 2)
	old := m.want[rel]
	at(t, "published", func() {
		writeNote(t, filepath.Join(m.src, rel), old+"at the source\n")
		writeNote(t, filepath.Join(m.dst, rel), old+"at the target\n")
	})
	wantCounts(t, m.run(), 0, 0, "-p/"+chatA+".jsonl")
	if a, b := readStr(t, filepath.Join(m.src, rel)), readStr(t, filepath.Join(m.dst, rel)); a != old+"at the source\n" || b != old+"at the target\n" {
		t.Fatalf("source %q, target %q", a, b)
	}
	m.wantTotal()
}

func TestMoveSourceWrittenWhileFinishing(t *testing.T) {
	m := newMover(t)
	rel := "projects/-p/" + chatA + ".jsonl"
	m.say(rel, chatA, 2)
	writeNote(t, filepath.Join(m.dst, rel), m.want[rel])
	at(t, "target synced", func() { m.say(rel, chatA, 1) })
	wantCounts(t, m.run(), 0, 1)
	if got := fileBytes(t, filepath.Join(m.src, rel)); string(got) != m.want[rel] {
		t.Fatalf("source = %q, want %q", got, m.want[rel])
	}
}

// The source is gone when it is to be removed: the target is the only copy.
func TestMoveSourceVanishes(t *testing.T) {
	for _, step := range []string{"linked", "published"} {
		t.Run(step, func(t *testing.T) {
			m := newMover(t)
			if step == "published" {
				otherDisk(t)
			}
			rel := "projects/-p/" + chatA + ".jsonl"
			m.say(rel, chatA, 2)
			at(t, step, func() {
				if err := os.Remove(filepath.Join(m.src, rel)); err != nil {
					t.Fatal(err)
				}
			})
			r, err := m.s.MoveHostChats(context.Background(), nil, m.hooks())
			if got := chatFiles(t, m.dst); !reflect.DeepEqual(got, m.want) {
				t.Fatalf("default folder = %q (%v)", got, err)
			}
			if err != nil {
				t.Fatal(err)
			}
			wantCounts(t, r, 1, 0)
			m.wantTotal()
		})
	}
}

// The source cannot be removed on two disks, and holds something else by then:
// the copy is the only one with the old lines.
func TestMoveUndoKeepsTheOnlyCopy(t *testing.T) {
	m := newMover(t)
	otherDisk(t)
	rel := "projects/-p/" + chatA + ".jsonl"
	m.say(rel, chatA, 2)
	old := m.want[rel]
	at(t, "published", func() { writeNote(t, filepath.Join(m.src, rel), "x\n") })
	wantCounts(t, m.run(), 0, 0, "-p/"+chatA+".jsonl")
	if got := readStr(t, filepath.Join(m.dst, rel)); got != old {
		t.Fatalf("target = %q, want %q", got, old)
	}
	if got := readStr(t, filepath.Join(m.src, rel)); got != "x\n" {
		t.Fatalf("source = %q", got)
	}
}

// Where the rename can replace a name, one taken while the offsets were
// carried is still seen, and its own usage is counted from the start.
func TestMoveNameTakenDuringTheCarry(t *testing.T) {
	for _, disk := range []string{"one disk", "two disks"} {
		seen := 0
		for n := 1; ; n++ {
			m := newMover(t)
			setFS(t, func() {})
			if disk == "two disks" {
				otherDisk(t)
				chatFS.name = unix.Renameat
			}
			rel := "projects/-p/" + chatA + ".jsonl"
			m.say(rel, chatA, 1)
			mine := m.want[rel]
			m.say(rel, chatA, 3) // what the default account has there, all different
			theirs := strings.TrimPrefix(m.want[rel], mine)
			writeNote(t, filepath.Join(m.src, rel), mine)
			carries := 0
			chatFS.step = func(s string) {
				if s != "carried" {
					return
				}
				if carries++; carries == n {
					writeNote(t, filepath.Join(m.dst, rel), theirs)
				}
			}
			r := m.run()
			if carries < n {
				break // the move was over before
			}
			seen++
			wantCounts(t, r, 0, 0, "-p/"+chatA+".jsonl")
			if got := readStr(t, filepath.Join(m.dst, rel)); got != theirs {
				t.Fatalf("%s, carry %d: target = %q, want %q", disk, n, got, theirs)
			}
			if got := readStr(t, filepath.Join(m.src, rel)); got != mine {
				t.Fatalf("%s, carry %d: source = %q", disk, n, got)
			}
			m.wantTotal()
		}
		if want := map[string]int{"one disk": 1, "two disks": 3}[disk]; seen < want {
			t.Fatalf("%s: the name was taken at %d carries, want at least %d", disk, seen, want)
		}
	}
}

// On a disk that ignores letter case the target can have the project under
// another case: usage is keyed by the name a pass will list.
func TestMoveKeysByTheListedName(t *testing.T) {
	m := newMover(t)
	m.say("projects/-p/"+chatA+".jsonl", chatA, 1)
	mustDir(t, filepath.Join(m.dst, "projects/-p"))
	setFS(t, func() {
		list := chatFS.list
		chatFS.list = func(d folder) ([]string, error) {
			l, err := list(d)
			if d.path == filepath.Join(m.dst, "projects") {
				for i := range l {
					l[i] = strings.ToUpper(l[i])
				}
			}
			return l, err
		}
	})
	var to string
	h := m.hooks()
	h.Paused = func(ctx context.Context, fn func(func(from, to string) error) error) error {
		return fn(func(_, t string) error { to = t; return nil })
	}
	if _, err := m.s.MoveHostChats(context.Background(), nil, h); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(m.dst, "projects/-P", chatA+".jsonl"); to != want {
		t.Fatalf("carried to %s, want %s", to, want)
	}
	m.wantAllMoved()
}

// The target must be on disk before the source goes, its content included.
func TestMoveFinishSyncsTheTargetFile(t *testing.T) {
	m := newMover(t)
	rel := "projects/-p/" + chatA + ".jsonl"
	m.say(rel, chatA, 1)
	writeNote(t, filepath.Join(m.dst, rel), m.want[rel])
	setFS(t, func() {
		chatFS.sync = func(f *os.File) error {
			if strings.HasSuffix(f.Name(), ".jsonl") {
				return unix.EIO
			}
			return f.Sync()
		}
	})
	if _, err := m.s.MoveHostChats(context.Background(), nil, m.hooks()); !errors.Is(err, unix.EIO) {
		t.Errorf("err = %v, want the failed sync", err)
	}
	if got := fileBytes(t, filepath.Join(m.src, rel)); string(got) != m.want[rel] {
		t.Fatalf("source = %q", got)
	}
}

// The account's own projects, or file-history, is a link: nothing is read
// through it, and the result says so.
func TestMoveFromLinkedAccountFolders(t *testing.T) {
	m := newMover(t)
	out := t.TempDir()
	writeNote(t, filepath.Join(out, "-p", chatA+".jsonl"), "outside\n")
	if err := os.RemoveAll(filepath.Join(m.src, "projects")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"projects", "file-history"} {
		if err := os.Symlink(out, filepath.Join(m.src, d)); err != nil {
			t.Fatal(err)
		}
	}
	wantCounts(t, m.run(), 0, 0, "projects")
	os.Remove(filepath.Join(m.src, "projects"))
	m.say("projects/-p/"+chatA+".jsonl", chatA, 1)
	wantCounts(t, m.run(), 1, 0, "file-history")
	if got := files(t, out); len(got) != 1 {
		t.Fatalf("outside = %q", got)
	}
}

// ~/.claude/projects is the person's own link: the moved history is counted
// once, and what is written there later is counted too.
func TestMoveIntoLinkedProjectsKeepsCounting(t *testing.T) {
	m := newMover(t)
	real := t.TempDir()
	if err := os.Symlink(real, filepath.Join(m.dst, "projects")); err != nil {
		t.Fatal(err)
	}
	m.chat("-p", chatA)
	wantCounts(t, m.run(), 1, 0)
	m.wantTotal()
	src := m.src
	m.src = m.dst // the next line is written where the chat is now
	m.say("projects/-p/"+chatA+".jsonl", chatA, 1)
	m.src = src
	m.wantTotal()
}

// ~/.claude/projects is a link into a folder that a pass reads as another
// root: the moved history stays counted once, and new writing counts once.
func TestMoveIntoProjectsAnotherRootReads(t *testing.T) {
	config := t.TempDir()
	for name, target := range map[string]func(m *mover) string{
		"another account": func(m *mover) string { return filepath.Join(m.data, "accounts", "work", "claude", "projects") },
		"below a config root": func(*mover) string {
			return filepath.Join(config, "deep", "projects")
		},
	} {
		for _, disk := range []string{"one disk", "two disks"} {
			t.Run(name+", "+disk, func(t *testing.T) {
				m := newMover(t, config)
				if disk == "two disks" {
					otherDisk(t)
				}
				real := target(m)
				mustDir(t, real)
				t.Cleanup(func() { os.RemoveAll(real) })
				if err := os.Symlink(real, filepath.Join(m.dst, "projects")); err != nil {
					t.Fatal(err)
				}
				m.chat("-p", chatA)
				m.pass()
				wantCounts(t, m.run(), 1, 0)
				m.wantTotal()
				src := m.src
				m.src = m.dst
				m.say("projects/-p/"+chatA+".jsonl", chatA, 1)
				m.src = src
				m.wantTotal()
			})
		}
	}
}

// Across disks each chat gets new folders at the target. Listing their parent
// for every chat would take the square of the number of chats.
func TestMoveListsTheTargetOnce(t *testing.T) {
	m := newMover(t)
	otherDisk(t)
	const n = 30
	for i := range n {
		sid := fmt.Sprintf("%08d-0000-4000-8000-000000000001", i)
		m.file("projects/-p/"+sid+".jsonl", "a chat\n")
		m.file("projects/-p/"+sid+"/r.txt", "r")
		m.file("file-history/"+sid+"/f@v1", "f")
	}
	list, lists := chatFS.list, map[string]int{}
	chatFS.list = func(d folder) ([]string, error) { lists[d.path]++; return list(d) }
	wantCounts(t, m.run(), n, 0)
	for _, d := range []string{"projects", "projects/-p", "file-history"} {
		if got := lists[filepath.Join(m.dst, d)]; got > 2 {
			t.Errorf("%s was listed %d times for %d chats", d, got, n)
		}
	}
	m.wantAllMoved()
}

// A name swapped between the look and the move for something that is no chat: it
// does not stay in the default folder, and the chat, back in place, moves and
// counts once.
func TestMoveTakesASwappedNameBack(t *testing.T) {
	main := "projects/-p/" + chatA + ".jsonl"
	side := "projects/-p/" + chatA
	puts := map[string]func(p string) error{
		"link": func(p string) error { return os.Symlink("/etc/hosts", p) },
		"fifo": func(p string) error { return unix.Mkfifo(p, 0o600) },
	}
	for name, c := range map[string]struct {
		rel  string // what is swapped
		side bool   // the chat has a side folder, which goes first
	}{
		"the transcript":            {main, false},
		"the side folder":           {side, true},
		"a file in the side folder": {side + "/subagents/agent-1.jsonl", true},
	} {
		for kind, put := range puts {
			t.Run(name+", "+kind, func(t *testing.T) {
				m := newMover(t)
				if c.side {
					m.chat("-p", chatA)
				} else {
					m.say(main, chatA, 2)
					m.pass()
				}
				was, aside := filepath.Join(m.src, c.rel), filepath.Join(t.TempDir(), "aside")
				at(t, "carried", func() {
					if err := errors.Join(os.Rename(was, aside), put(was)); err != nil {
						t.Error(err)
					}
				})
				before := chatFiles(t, m.src)
				wantCounts(t, m.run(), 0, 1)
				if got := chatFiles(t, m.dst); len(got) != 0 {
					t.Fatalf("in the default folder: %q", got)
				}
				if got := chatFiles(t, m.src); len(got) == 0 || len(got) > len(before) {
					t.Fatalf("in the account folder: %q", got)
				}
				if err := errors.Join(os.Remove(was), os.Rename(aside, was)); err != nil {
					t.Fatal(err)
				}
				wantCounts(t, m.run(), 1, 0)
				m.wantAllMoved()
				m.wantTotal()
			})
		}
	}
}
