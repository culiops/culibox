package health

import (
	"sync"
	"time"
)

// SessionUsage is one live session's memory and CPU. A host session counts
// its abduco server tree: RSS summed, CPU a percent of the whole host, Procs
// the process count. A boxed session (Box set) shows its box's numbers: RSS
// is the box's memory.current, CPU a percent of the box's basis (Box.CPUOf),
// and Procs is absent (the box is not walked); Shared when more than one live
// session runs in that box. RSS is nil when not measured, never 0; Partial
// when some process's memory or CPU was skipped. Unavailable: no numbers.
type SessionUsage struct {
	ID          string   `json:"id"`
	Box         string   `json:"box,omitempty"`
	RSS         *int64   `json:"rss,omitempty"`
	CPUPercent  *float64 `json:"cpu_percent,omitempty"`
	Procs       int      `json:"procs,omitempty"`
	Shared      bool     `json:"shared"`
	Partial     bool     `json:"partial,omitempty"`
	Unavailable string   `json:"unavailable,omitempty"`
}

// Resources is the session list's view (GET /api/resources): each live
// session's numbers, its boxes, and the biggest process of each box at its
// memory cap. BoxTop carries process names; ProcList is never here.
// Measuring: no fresh sample yet (this part's own signal).
type Resources struct {
	Schema    int            `json:"schema"`
	At        time.Time      `json:"at"`
	Measuring bool           `json:"measuring"`
	Sessions  []SessionUsage `json:"sessions"`
	Boxes     []Box          `json:"boxes"`
	BoxTop    []BoxTop       `json:"box_top"`
}

// Fixed reasons for sessions and boxes.
const (
	unavailSessionsUncounted = "sessions not counted"
	unavailTableNotRead      = "process table not read"
	unavailMemNotMeasured    = "memory not measured"
	unavailBoxName           = "box name not recognised"
	unavailBoxNotRead        = "box numbers not read"
	unavailInspect           = "docker did not answer about the boxes"
)

// watchLease is how long one Procs call keeps a session's list sampled.
const watchLease = fastLease

// Resources is the latest per-session numbers; it renews the slow lease and
// never waits for a sample (Measuring before the first fresh one).
func (s *Service) Resources() Resources {
	r := Resources{Schema: Schema, At: s.now(), Sessions: []SessionUsage{}, Boxes: []Box{}, BoxTop: []BoxTop{}}
	if s.sampler == nil {
		return r
	}
	s.sampler.Touch(LeaseSlow)
	sm, at, ok := s.sampler.Latest()
	if !ok || r.At.Sub(at) > slowLease {
		r.Measuring = true
		return r
	}
	if sm.Sessions != nil {
		r.Sessions = sm.Sessions
	}
	if sm.Boxes != nil {
		r.Boxes = sm.Boxes
	}
	if sm.BoxTop != nil {
		r.BoxTop = sm.BoxTop
	}
	return r
}

// Procs is session id's latest process list. ok is false for an id that the
// latest fresh sample does not know. It renews the session's watch (the
// sampler lists only watched sessions) and the fast lease, and never waits:
// before the session's first list it answers Measuring, or "sessions not
// counted" once the live sessions have been unreadable for more than one
// sample.
func (s *Service) Procs(id string) (ProcList, bool) {
	if s.sampler == nil {
		return ProcList{}, false
	}
	now := s.now()
	sm, at, ok := s.sampler.Latest()
	fresh := ok && now.Sub(at) <= slowLease
	if fresh && sm.known {
		if _, live := sm.boxOf[id]; !live {
			return ProcList{}, false
		}
	}
	s.watches.renew(id, now.Add(watchLease))
	s.sampler.Touch(LeaseFast)
	if fresh {
		if l, has := sm.lists[id]; has {
			return l, true
		}
		if sm.unknownRuns > 1 {
			// The live sessions have not been readable for more than one
			// sample: say so rather than "measuring" for as long as it lasts.
			return ProcList{At: now, ID: id, Procs: []ProcRow{}, Unavailable: unavailSessionsUncounted}, true
		}
	}
	l := ProcList{At: now, ID: id, Measuring: true, Procs: []ProcRow{}}
	if fresh {
		l.Boxed = sm.boxOf[id] != ""
	}
	return l, true
}

// watchSet is the sessions whose process list someone looks at, each until
// a deadline.
type watchSet struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (w *watchSet) renew(id string, until time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.until == nil {
		w.until = map[string]time.Time{}
	}
	w.until[id] = until
}

// live returns the ids watched at now and forgets the lapsed ones.
func (w *watchSet) live(now time.Time) map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]bool{}
	for id, u := range w.until {
		if now.After(u) {
			delete(w.until, id)
			continue
		}
		out[id] = true
	}
	return out
}
