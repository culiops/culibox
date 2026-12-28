package session

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

// modesRig is a manager over a backend that outlives it, and the session records.
type modesRig struct {
	fb   *fakeBackend
	path string
	id   string
	m    *Manager
}

func newModesRig(t *testing.T) *modesRig {
	t.Helper()
	r := &modesRig{fb: newFakeBackend(), path: filepath.Join(t.TempDir(), "sessions.json")}
	r.m = NewManager(launcher.New(nil, nil, nil), r.fb, 128, time.Minute)
	if err := r.m.SetSidecarPath(r.path); err != nil {
		t.Fatal(err)
	}
	r.id = "shell-1"
	r.fb.seedLive(r.id)
	r.m.sidecar.put(r.id, sessionMeta{Agent: "shell", Bin: "bash", Created: time.Now()})
	if err := r.m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(r.id) })
	return r
}

func (r *modesRig) prints(t *testing.T, out string) {
	t.Helper()
	s, ok := r.m.Get(r.id)
	if !ok {
		t.Fatal("no session")
	}
	s.mu.Lock()
	s.rb.append([]byte(out))
	s.mu.Unlock()
}

// again is a server that starts over the same sessions.
func (r *modesRig) again(t *testing.T) {
	t.Helper()
	r.m = NewManager(launcher.New(nil, nil, nil), r.fb, 128, time.Minute)
	if err := r.m.SetSidecarPath(r.path); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Reconcile(); err != nil {
		t.Fatal(err)
	}
}

// replay is the first frame a page gets.
func (r *modesRig) replay(t *testing.T) string {
	t.Helper()
	s, ok := r.m.Get(r.id)
	if !ok {
		t.Fatal("no session")
	}
	out, cancel, _ := s.Subscribe()
	defer cancel()
	return string(nextFrame(t, out, 2*time.Second))
}

// A program says its modes once, when it starts, and CuliBox keeps no output over
// its own restart: without them Paste was refused in every open session until its
// agent's next turn.
func TestARestartKeepsTheTerminalModes(t *testing.T) {
	const on, off, alt = "\x1b[?2004h", "\x1b[?2004l", "\x1b[?1049h"
	filler := strings.Repeat("x", 200) // more than the ring holds
	for _, c := range []struct{ name, out, want string }{
		{"at its prompt", on + "$ ", on},
		{"scrolled out of the ring", on + filler, on},
		{"running a program", on + "$ sleep\r\n" + off, on + off},
		{"vim in a shell", on + off + alt + on, alt + on},
		{"never said", "$ ", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newModesRig(t)
			r.prints(t, c.out)
			r.m.DetachAll()
			r.again(t)
			if got := r.replay(t); got != c.want {
				t.Fatalf("the replay after a restart starts %q, want %q", got, c.want)
			}
		})
	}
	t.Run("and the next one, with nothing said between", func(t *testing.T) {
		r := newModesRig(t)
		r.prints(t, on)
		for range 2 {
			r.m.DetachAll()
			r.again(t)
		}
		if got := r.replay(t); got != on {
			t.Fatalf("%q", got)
		}
	})
	t.Run("what the program says after the restart counts", func(t *testing.T) {
		r := newModesRig(t)
		r.prints(t, on)
		r.m.DetachAll()
		r.again(t)
		r.prints(t, off+filler)
		r.m.DetachAll()
		r.again(t)
		if got := r.replay(t); got != on+off {
			t.Fatalf("%q", got)
		}
	})
}

// The signal may be the last thing the server handles (a drain that is cut short),
// and a server that dies gets none.
func TestTheModesAreRecordedAtTheSignalAndWhileItRuns(t *testing.T) {
	want := &termModes{Paste: true, PasteSeen: true}
	for name, do := range map[string]func(m *Manager){
		"signal": (*Manager).BeginShutdown,
		"tick": func(m *Manager) {
			ctx, stop := context.WithCancel(context.Background())
			ended := make(chan struct{})
			go func() { m.PollConversations(ctx, time.Millisecond); close(ended) }()
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && m.sidecar.all()["shell-1"].TermModes == nil; {
				time.Sleep(time.Millisecond)
			}
			stop()
			<-ended
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newModesRig(t)
			r.prints(t, "\x1b[?2004h")
			do(r.m)
			if got := sidecarEntry(t, r.path, r.id).TermModes; !reflect.DeepEqual(got, want) {
				t.Fatalf("recorded %+v, want %+v", got, want)
			}
		})
	}
}

// The tick comes every few seconds for good: it writes when something changed, and
// never brings back a session that is gone.
func TestRecordingTheModesWritesOnlyAChange(t *testing.T) {
	r := newModesRig(t)
	sc := r.m.sidecar
	if sc.setTermModes(map[string]termModes{r.id: {}}) {
		t.Error("wrote for a session that said nothing")
	}
	on := map[string]termModes{r.id: {Paste: true, PasteSeen: true}}
	if !sc.setTermModes(on) || sc.setTermModes(on) {
		t.Error("want one write for one change")
	}
	if sc.setTermModes(map[string]termModes{"gone-1": {Paste: true}}) {
		t.Error("wrote a session that has no record")
	}
	if _, ok := sc.all()["gone-1"]; ok {
		t.Error("a session that is gone came back")
	}
}
