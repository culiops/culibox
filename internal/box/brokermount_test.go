package box

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bound box mounts its OWN broker socket directory, and the broker takes the
// box for whoever's socket the request arrives on. A box that mounts another
// box's directory would be taken for that box, so the manager never creates one
// and never reuses one.

const otherBroker = "ab-box-ffffffffffff"

// brokerManager is a manager whose boxes may be bound (fenced).
func brokerManager(t *testing.T) (*Manager, *fakeClient) {
	t.Helper()
	m, f := newTestManagerWithFake(t)
	m.SetEgress(Egress{Network: "agentbox-egress-TEST", Verify: okVerify})
	return m, f
}

// ownBrokerMount is the mount the broker hands a bound spawn for box name; its
// directory exists, as the broker creates it before the box starts.
func ownBrokerMount(t *testing.T, m *Manager, name string) Mount {
	t.Helper()
	dir := BrokerDir(m.opts.StateRoot, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return Mount{Host: dir, Box: BrokerMountDest}
}

func TestBrokerDirIsPerBoxUnderTheStateRoot(t *testing.T) {
	got := BrokerDir("/s", "ab-box-0123456789ab")
	if want := filepath.Join("/s", "broker", "b", "0123456789ab"); got != want {
		t.Fatalf("BrokerDir = %q, want %q", got, want)
	}
	if BrokerMountDest != "/opt/agentbox-broker" {
		t.Fatalf("BrokerMountDest = %q", BrokerMountDest)
	}
}

// The reviewer's flip: the session layer named the box N and prepared N's broker
// directory, then a symlink on the workspace path was repointed, so Wrap names
// another box M. It must refuse BEFORE anything is created: M with N's directory
// mounted would be taken for N from then on.
func TestWrapRefusesToCreateABoxWithAnotherBoxsBrokerDir(t *testing.T) {
	for _, tc := range []struct {
		name   string
		expect bool // the session layer passes the name it planned
	}{{"planned name passed", true}, {"mount host alone", false}} {
		t.Run(tc.name, func(t *testing.T) {
			m, f := brokerManager(t)
			dirA, dirB := t.TempDir(), t.TempDir()
			link := filepath.Join(t.TempDir(), "ws")
			if err := os.Symlink(dirA, link); err != nil {
				t.Fatal(err)
			}
			key := BoxKey{Binding: "h1"}
			planned, err := m.BoxName(link, key)
			if err != nil {
				t.Fatal(err)
			}
			mount := ownBrokerMount(t, m, planned)
			if err := os.Remove(link); err != nil { // the flip
				t.Fatal(err)
			}
			if err := os.Symlink(dirB, link); err != nil {
				t.Fatal(err)
			}
			flipped, err := m.BoxName(link, key)
			if err != nil || flipped == planned {
				t.Fatalf("the flip did not change the name: %s %s %v", planned, flipped, err)
			}
			if tc.expect {
				key.Expect = planned
			}
			_, _, _, err = m.Wrap(context.Background(), link, "s", key, []string{"bash"}, nil, []Mount{mount})
			if !errors.Is(err, ErrBoxUnavailable) {
				t.Fatalf("err = %v, want ErrBoxUnavailable", err)
			}
			if tc.expect {
				wantNext(t, err, NextRetry, "") // the planned name moved: a fresh start re-plans it
				// Expect is set for unbound spawns too (their Library folder), so
				// the words name no broker.
				if msg := err.Error(); strings.Contains(msg, "broker") || !strings.Contains(msg, "which this spawn was prepared for") {
					t.Fatalf("err = %v", err)
				}
			}
			if f.runs() != 0 || f.stops() != 0 {
				t.Fatalf("a container was created or removed: runs=%d stops=%d", f.runs(), f.stops())
			}
			if _, err := os.Stat(m.stateDir(flipped)); !os.IsNotExist(err) {
				t.Fatalf("the refused box's home was prepared: %v", err)
			}
		})
	}
}

func TestWrapKeepsABoxItsOwnBrokerDir(t *testing.T) {
	m, f := brokerManager(t)
	dir := t.TempDir()
	key := BoxKey{Binding: "h1"}
	name, err := m.BoxName(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	key.Expect = name
	_, _, got, err := m.Wrap(context.Background(), dir, "s", key, []string{"bash"}, nil, []Mount{ownBrokerMount(t, m, name)})
	if err != nil || got != name {
		t.Fatalf("Wrap = %s, %v, want %s", got, err, name)
	}
	last := f.runArgs[len(f.runArgs)-1]
	if !strings.Contains(strings.Join(last, " "), "src="+BrokerDir(m.opts.StateRoot, name)+",dst="+BrokerMountDest) {
		t.Fatalf("the box was not created with its own broker dir: %v", last)
	}
}

// A symlinked spelling of the state root is still the box's own directory.
func TestWrapAcceptsASymlinkedSpellingOfItsOwnBrokerDir(t *testing.T) {
	m, _ := brokerManager(t)
	dir := t.TempDir()
	key := BoxKey{Binding: "h1"}
	name, err := m.BoxName(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	own := ownBrokerMount(t, m, name)
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(m.opts.StateRoot, link); err != nil {
		t.Fatal(err)
	}
	spelled := Mount{Host: BrokerDir(link, name), Box: BrokerMountDest}
	if _, _, _, err := m.Wrap(context.Background(), dir, "s", key, []string{"bash"}, nil, []Mount{spelled}); err != nil {
		t.Fatalf("a symlinked spelling of the box's own dir was refused (%s vs %s): %v", spelled.Host, own.Host, err)
	}
}

func TestWrapRefusesAnotherBoxsBrokerDirOnAnyBox(t *testing.T) {
	m, f := brokerManager(t)
	dir := t.TempDir()
	mount := Mount{Host: BrokerDir(m.opts.StateRoot, otherBroker), Box: BrokerMountDest}
	if err := os.MkdirAll(mount.Host, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Wrap(context.Background(), dir, "s", BoxKey{Binding: "h1"}, []string{"bash"}, nil, []Mount{mount}); !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrBoxUnavailable", err)
	}
	if f.runs() != 0 {
		t.Fatalf("a box was created with another box's broker dir: runs=%d", f.runs())
	}
}

// A box that already exists with another box's broker directory (made by a
// build that allowed it) is never trusted: idle, it is removed and recreated
// with its own; live, the spawn is refused with the remedy.
func TestReusedBoxWithAnotherBoxsBrokerDir(t *testing.T) {
	setup := func(t *testing.T) (*Manager, *fakeClient, string, []Mount, string) {
		m, f := brokerManager(t)
		dir := t.TempDir()
		key := BoxKey{Binding: "h1"}
		name, err := m.BoxName(dir, key)
		if err != nil {
			t.Fatal(err)
		}
		mounts := []Mount{ownBrokerMount(t, m, name)}
		if _, _, _, err := m.Wrap(context.Background(), dir, "s1", key, []string{"bash"}, nil, mounts); err != nil {
			t.Fatal(err)
		}
		f.sources[name][BrokerMountDest] = BrokerDir(m.opts.StateRoot, otherBroker) // as an older build could have made it
		return m, f, name, mounts, dir
	}
	key := BoxKey{Binding: "h1"}

	t.Run("idle: removed and recreated with its own", func(t *testing.T) {
		m, f, name, mounts, dir := setup(t)
		m.ReleaseBox(name)
		if _, _, got, err := m.Wrap(context.Background(), dir, "s2", key, []string{"bash"}, nil, mounts); err != nil || got != name {
			t.Fatalf("Wrap = %s, %v", got, err)
		}
		if f.stops() != 1 || f.runs() != 2 {
			t.Fatalf("want the idle box removed and recreated: stops=%d runs=%d", f.stops(), f.runs())
		}
		if src := f.sources[name][BrokerMountDest]; src != BrokerDir(m.opts.StateRoot, name) {
			t.Fatalf("the recreated box mounts %q, want its own %q", src, BrokerDir(m.opts.StateRoot, name))
		}
	})

	t.Run("live: refused with the remedy, never removed", func(t *testing.T) {
		m, f, _, mounts, dir := setup(t)
		_, _, _, err := m.Wrap(context.Background(), dir, "s2", key, []string{"bash"}, nil, mounts)
		if !errors.Is(err, ErrBoxUnavailable) {
			t.Fatalf("err = %v, want ErrBoxUnavailable", err)
		}
		if !strings.Contains(err.Error(), "broker") || !strings.Contains(err.Error(), "end them") {
			t.Fatalf("the refusal must say what is wrong and what to do: %v", err)
		}
		wantNext(t, err, NextEndSessions, "")
		var le *LiveSessionsError
		if !errors.As(err, &le) || le.N != 1 || le.Box != boundBoxName(t, m, dir) {
			t.Fatalf("the refusal must name its box and count: %+v", le)
		}
		if f.stops() != 0 || f.runs() != 1 {
			t.Fatalf("a live box must never be removed or replaced: stops=%d runs=%d", f.stops(), f.runs())
		}
		m.mu.Lock()
		live := m.active[boundBoxName(t, m, dir)]
		m.mu.Unlock()
		if live != 1 {
			t.Fatalf("the refused spawn must not count as a session: active=%d", live)
		}
	})

	t.Run("its own dir: reused", func(t *testing.T) {
		m, f, name, mounts, dir := setup(t)
		f.sources[name][BrokerMountDest] = BrokerDir(m.opts.StateRoot, name)
		if _, _, _, err := m.Wrap(context.Background(), dir, "s2", key, []string{"bash"}, nil, mounts); err != nil {
			t.Fatal(err)
		}
		if f.stops() != 0 || f.runs() != 1 {
			t.Fatalf("a box with its own dir must be reused: stops=%d runs=%d", f.stops(), f.runs())
		}
	})
}

// boundBoxName is the box name for dir with the test key.
func boundBoxName(t *testing.T, m *Manager, dir string) string {
	t.Helper()
	n, err := m.BoxName(dir, BoxKey{Binding: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Fail closed: when docker cannot say where a running box's broker mount comes
// from, the box is neither reused nor removed. Idle or live, the spawn is
// refused and the box is left as it is (an idle one keeps its timer).
func TestBoxWhoseBrokerMountCannotBeReadIsNeitherReusedNorRemoved(t *testing.T) {
	for _, live := range []bool{false, true} {
		name := "idle"
		if live {
			name = "live"
		}
		t.Run(name, func(t *testing.T) {
			m, f := brokerManager(t)
			dir := t.TempDir()
			key := BoxKey{Binding: "h1"}
			boxName, err := m.BoxName(dir, key)
			if err != nil {
				t.Fatal(err)
			}
			mounts := []Mount{ownBrokerMount(t, m, boxName)}
			if _, _, _, err := m.Wrap(context.Background(), dir, "s1", key, []string{"bash"}, nil, mounts); err != nil {
				t.Fatal(err)
			}
			if !live {
				m.ReleaseBox(boxName)
			}
			f.bindErr = errors.New("docker inspect: daemon unreachable")
			_, _, _, err = m.Wrap(context.Background(), dir, "s2", key, []string{"bash"}, nil, mounts)
			if !errors.Is(err, ErrBoxUnavailable) || !strings.Contains(err.Error(), "daemon unreachable") {
				t.Fatalf("err = %v, want ErrBoxUnavailable naming the cause", err)
			}
			if f.stops() != 0 || f.runs() != 1 {
				t.Fatalf("the box must be left alone: stops=%d runs=%d", f.stops(), f.runs())
			}
			m.mu.Lock()
			_, armed := m.timers[boxName]
			active := m.active[boxName]
			m.mu.Unlock()
			if live && active != 1 {
				t.Fatalf("the refused spawn must not count as a session: active=%d", active)
			}
			if !live && !armed {
				t.Fatal("an idle box refused for this must keep its idle timer")
			}
		})
	}
}

// A key with Library grants names a box of its own, apart from the plain box
// and from a binding's, and a pre-existing name is unchanged. It is not a
// binding: without egress control the box still starts.
func TestBoxNameLibrary(t *testing.T) {
	m, _ := newTestManagerWithFake(t)
	dir := t.TempDir()
	name := func(k BoxKey) string {
		t.Helper()
		n, err := m.BoxName(dir, k)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	plain, lib, lib2 := name(BoxKey{}), name(BoxKey{Library: "g1"}), name(BoxKey{Library: "g2"})
	bound, boundLib := name(BoxKey{Binding: "g1"}), name(BoxKey{Binding: "h1", Library: "g1"})
	all := map[string]bool{plain: true, lib: true, lib2: true, bound: true, boundLib: true, name(BoxKey{Binding: "h1"}): true}
	if len(all) != 6 {
		t.Fatalf("names collide: plain %s lib %s lib2 %s bound %s bound+lib %s", plain, lib, lib2, bound, boundLib)
	}
	if lib != name(BoxKey{Library: "g1"}) {
		t.Fatal("the same grants name another box")
	}
	real, _ := filepath.EvalSymlinks(dir)
	sum := sha256.Sum256([]byte("TEST\x00" + real))
	if want := namePrefix + hex.EncodeToString(sum[:6]); plain != want {
		t.Fatalf("BoxKey{} name %s, pre-change formula gives %s", plain, want)
	}
	key := BoxKey{Library: "g1", Expect: lib}
	if _, _, got, err := m.Wrap(context.Background(), dir, "s", key, []string{"bash"}, nil, []Mount{optionalBrokerMount(t, m, lib)}); err != nil || got != lib {
		t.Fatalf("Wrap = %s, %v: a Library key is not fenced like a binding", got, err)
	}
}

func optionalBrokerMount(t *testing.T, m *Manager, name string) Mount {
	t.Helper()
	mt := ownBrokerMount(t, m, name)
	mt.Optional = true
	return mt
}

// The reviewer's sequence on one workspace: a session without grants, one with
// (the broker socket, optional), one without again. Each lands in its own box,
// every box keeps the mounts it was made with, and nothing is recreated, live
// or idle.
func TestLibraryGrantsBoxNeverFlaps(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	dir := t.TempDir()
	plainKey, grantsKey := BoxKey{}, BoxKey{Library: "g1"}
	plain, err := m.BoxName(dir, plainKey)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := m.BoxName(dir, grantsKey)
	if err != nil || grants == plain {
		t.Fatalf("grants box %s, plain %s, %v", grants, plain, err)
	}
	plainKey.Expect, grantsKey.Expect = plain, grants
	sock := optionalBrokerMount(t, m, grants)
	wrap := func(id string, k BoxKey, ms []Mount, want string) {
		t.Helper()
		if _, _, got, err := m.Wrap(context.Background(), dir, id, k, []string{"bash"}, nil, ms); err != nil || got != want {
			t.Fatalf("%s: Wrap = %s, %v; want %s", id, got, err, want)
		}
	}
	for round := range 2 {
		wrap("plain-1", plainKey, nil, plain)
		wrap("bearer-1", grantsKey, []Mount{sock}, grants)
		wrap("plain-2", plainKey, nil, plain)
		if f.runs() != 2 || f.stops() != 0 {
			t.Fatalf("round %d: runs=%d stops=%d, want the two boxes made once and never recreated", round, f.runs(), f.stops())
		}
		// Idle the boxes for the next round: an idle box is recreated on any
		// mount difference, so this is where a flap would show.
		m.ReleaseBox(plain)
		m.ReleaseBox(grants)
		m.ReleaseBox(plain)
	}
}
