package session

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// spawnTimer times the phases of one Spawn and words the single log line the
// spawn writes when it returns (#411). It keeps nothing past that line: no
// metric, no stored data. A Spawn runs on one goroutine, so it needs no lock.
type spawnTimer struct {
	now     func() time.Time
	begun   time.Time
	id      string
	profile string
	runtime string
	phases  []spawnPhase // first-run order
	last    string       // the last phase that started
}

type spawnPhase struct {
	name string
	d    time.Duration
}

// newSpawnTimer starts the total clock now. now is time.Now outside tests.
func newSpawnTimer(now func() time.Time) *spawnTimer {
	return &spawnTimer{now: now, begun: now()}
}

func (t *spawnTimer) setID(id string)     { t.id = id }
func (t *spawnTimer) setProfile(p string) { t.profile = p }
func (t *spawnTimer) setRuntime(r string) { t.runtime = r }

// mark starts the phase name and returns the func that ends it. A phase that
// runs again adds to its first entry. Calling the stop func twice counts once.
func (t *spawnTimer) mark(name string) func() {
	t.last = name
	from := t.now()
	done := false
	return func() {
		if done {
			return
		}
		done = true
		d := t.now().Sub(from)
		for i := range t.phases {
			if t.phases[i].name == name {
				t.phases[i].d += d
				return
			}
		}
		t.phases = append(t.phases, spawnPhase{name, d})
	}
}

// line words the spawn's one log line. err is the spawn's error, nil on
// success. The error text itself is not repeated: the caller has it.
func (t *spawnTimer) line(err error) string {
	or := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	total := t.now().Sub(t.begun)
	var b strings.Builder
	// The profile is the caller's string, logged before it is validated: quoted,
	// so a newline in it cannot start a line of its own.
	profile := "-"
	if t.profile != "" {
		profile = strconv.Quote(t.profile)
	}
	fmt.Fprintf(&b, "session %s (profile %s, %s): ", or(t.id), profile, or(t.runtime))
	switch {
	case err == nil:
		fmt.Fprintf(&b, "spawn took %.2fs", total.Seconds())
	case t.last == "":
		fmt.Fprintf(&b, "spawn failed before any phase in %.2fs", total.Seconds())
	default:
		fmt.Fprintf(&b, "spawn failed after %s in %.2fs", t.last, total.Seconds())
	}
	for i, p := range t.phases {
		if i == 0 {
			b.WriteString(": ")
		} else {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s=%.2fs", p.name, p.d.Seconds())
	}
	return b.String()
}
