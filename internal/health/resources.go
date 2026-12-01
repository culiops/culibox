package health

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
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
// before the session's first list it answers Measuring.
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

// boxPrev is the previous good cgroup reading of a box, the base of its CPU
// rate and its at-cap "events rose" test.
type boxPrev struct {
	st cgroupStat
	at time.Time
}

// topPrev is the previous docker top list of a box, the base of its rows' CPU.
type topPrev struct {
	rows []topRow
	at   time.Time
}

// baseMaxAge is the oldest earlier reading that is still a base for a rate:
// one slow interval plus a margin (an hour-long average is not a rate).
const baseMaxAge = slowEvery + fastFloor

// sampleSessions fills out's sessions, boxes, VM, BoxTop and the watched
// sessions' lists. pids is the abduco server pid per session (pidsOK false:
// the lookup failed); tableOK false: the process table was not read.
func (s *Service) sampleSessions(out *sample, prev sample, pct map[int]float64, tableOK bool, pids map[string]int, pidsOK bool) {
	at := out.At
	// Which sessions are live, and which box each runs in.
	boxOf := map[string]string{}
	boxesOK := true
	switch {
	case s.o.SessionBoxes != nil:
		m, err := bounded(&s.boxesBusy, "session boxes", s.callMax, func(context.Context) (map[string]string, error) {
			return s.o.SessionBoxes(), nil
		})
		if err == nil {
			boxOf = m
		} else {
			boxesOK = false
			for id := range pids {
				boxOf[id] = ""
			}
		}
	default:
		for id := range pids {
			boxOf[id] = ""
		}
	}
	out.boxOf = boxOf
	out.known = boxesOK && (s.o.SessionBoxes != nil || s.o.SessionPids == nil || pidsOK)

	perBox := map[string]int{}
	for _, b := range boxOf {
		if b != "" && boxNameRe.MatchString(b) {
			perBox[b]++
		}
	}
	names := make([]string, 0, len(perBox))
	for b := range perBox {
		names = append(names, b)
	}
	slices.Sort(names)

	s.sampleBoxes(out, prev, names)
	byName := make(map[string]Box, len(out.Boxes))
	for _, b := range out.Boxes {
		byName[b.Name] = b
	}

	// docker top: the biggest process of each box at its cap, and the list of
	// each watched boxed session's box. Host lists need no call.
	watched := s.watches.live(at)
	var capped, listed []string
	for _, b := range out.Boxes {
		if b.AtCap {
			capped = append(capped, b.Name)
		}
	}
	for id := range watched {
		if b, live := boxOf[id]; live && boxesOK && b != "" && perBox[b] > 0 && !slices.Contains(listed, b) {
			listed = append(listed, b)
		}
	}
	slices.Sort(listed)
	tops := s.dockerTops(capped, listed)
	for _, b := range capped {
		if r, ok := tops[topKey{b, false}]; ok && r.err == nil {
			if t, ok := biggest(r.rows); ok {
				out.BoxTop = append(out.BoxTop, BoxTop{Box: b, Comm: t.Comm, RSS: t.RSS})
			}
		}
	}

	ids := make([]string, 0, len(boxOf))
	for id := range boxOf {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	idx := out.idx
	out.lists = map[string]ProcList{}
	out.tops = map[string]topPrev{}
	for _, id := range ids {
		u := SessionUsage{ID: id}
		box := boxOf[id]
		switch {
		case !boxesOK:
			u.Unavailable = unavailSessionsUncounted
		case box != "" && !boxNameRe.MatchString(box):
			u.Unavailable = unavailBoxName
		case box != "":
			u.Box, u.Shared = box, perBox[box] > 1
			b, read := byName[box]
			switch {
			case !read:
				u.Unavailable = unavailBoxNotRead
			case b.Unavailable != "":
				u.Unavailable = b.Unavailable
			default:
				mem := b.MemBytes
				u.RSS, u.CPUPercent = &mem, b.CPUPercent
			}
		case !tableOK:
			u.Unavailable = unavailTableNotRead
		case !pidsOK:
			u.Unavailable = unavailSessionsUncounted
		default:
			pid, ok := pids[id]
			tree := idx.descendants(pid)
			if !ok || len(tree) == 0 {
				u.Unavailable = unavailNoSessionProc
				break
			}
			us := sumUsage(tree, pct, s.cores)
			u.CPUPercent, u.Procs, u.Partial = us.CPUPercent, us.Procs, us.Partial
			if measured(tree) {
				u.RSS = &us.RSS
			} else {
				u.Unavailable = unavailMemNotMeasured
			}
		}
		out.Sessions = append(out.Sessions, u)

		if watched[id] {
			out.lists[id] = s.listOf(id, u, out, prev, tops, pct, tableOK, pids)
		}
	}
	for _, b := range listed {
		if r := tops[topKey{b, true}]; r.err == nil {
			out.tops[b] = topPrev{rows: r.rows, at: at}
		}
	}
}

// measured reports whether any process of ps has a known RSS.
func measured(ps []procinfo.Proc) bool {
	for _, p := range ps {
		if p.RSS >= 0 {
			return true
		}
	}
	return false
}

// listOf is a watched session's process list for this sample.
func (s *Service) listOf(id string, u SessionUsage, out *sample, prev sample, tops map[topKey]topResult,
	pct map[int]float64, tableOK bool, pids map[string]int) ProcList {
	at := out.At
	box := out.boxOf[id]
	var l ProcList
	switch {
	case u.Unavailable == unavailSessionsUncounted || u.Unavailable == unavailBoxName:
		l = ProcList{At: at, Boxed: box != "", Procs: []ProcRow{}, Unavailable: u.Unavailable}
	case u.Box != "":
		r := tops[topKey{u.Box, true}]
		if r.err != nil {
			l = ProcList{At: at, Boxed: true, Procs: []ProcRow{}, Unavailable: unavailBoxProcs}
			break
		}
		var base []topRow
		var wall time.Duration
		if p, ok := prev.tops[u.Box]; ok && at.Sub(p.at) <= baseMaxAge {
			base, wall = p.rows, at.Sub(p.at)
		}
		l = boxProcList(r.rows, base, wall, cpuBasis(out, u.Box, s.cores), at)
		l.Shared = u.Shared
	case !tableOK:
		l = ProcList{At: at, Procs: []ProcRow{}, Unavailable: unavailTableNotRead}
	default:
		pid, ok := pids[id]
		if !ok {
			l = ProcList{At: at, Procs: []ProcRow{}, Unavailable: unavailNoSessionProc}
			break
		}
		l = hostProcList(out.idx, pid, pct, s.cores, at)
	}
	l.ID = id
	return l
}

// cpuBasis is what 100 % of a box process's CPU is: the box's cpu.max cap,
// else its cores (the VM's on macOS); the host's cores when the box was not
// read.
func cpuBasis(out *sample, box string, cores int) float64 {
	for _, b := range out.Boxes {
		if b.Name != box || b.Unavailable != "" {
			continue
		}
		if b.CPUCap != nil {
			return *b.CPUCap
		}
		return float64(b.Cores)
	}
	return float64(max(cores, 1))
}

// sampleBoxes reads the named boxes (sorted, valid box names) and, on macOS
// with a fast lease, the box VM's own line even with no box. Docker and the
// reader are each one bounded call. A box that could not be read says why;
// its last good reading stays the base of the next rate.
func (s *Service) sampleBoxes(out *sample, prev sample, names []string) {
	at := out.At
	out.boxPrev = map[string]boxPrev{}
	vmLine := s.o.Darwin && s.sampler.fastLive()
	if len(names) == 0 && !vmLine {
		return
	}
	if s.o.Docker == nil || s.o.Boxes == nil {
		for _, n := range names {
			out.Boxes = append(out.Boxes, Box{Name: n, At: at, Unavailable: unavailBoxNotRead})
		}
		return
	}
	var refs []BoxRef
	var inspectErr error
	if len(names) > 0 {
		refs, inspectErr = bounded(&s.inspectBusy, "docker inspect", s.callMax, func(ctx context.Context) ([]BoxRef, error) {
			return inspectBoxes(ctx, s.o.Docker, names)
		})
	}
	type read struct {
		boxes map[string]BoxRead
		vm    *VMRead
	}
	var rd read
	var readErr error
	if len(refs) > 0 || vmLine {
		rd, readErr = bounded(&s.readBusy, "box reader", s.callMax, func(ctx context.Context) (read, error) {
			m, vm, err := s.o.Boxes.ReadBoxes(ctx, refs)
			return read{m, vm}, err
		})
	}
	switch {
	case rd.vm != nil:
		out.VM = vmOf(rd.vm, at)
	case readErr != nil && s.o.Darwin:
		out.VM = vmOf(&VMRead{Unavailable: unavailVMNoAnswer}, at)
	}
	cores := s.cores
	if rd.vm != nil && rd.vm.Cores > 0 {
		cores = rd.vm.Cores
	}
	refOf := make(map[string]BoxRef, len(refs))
	for _, r := range refs {
		refOf[r.Name] = r
	}
	for _, n := range names {
		b := Box{Name: n}
		ref, found := refOf[n]
		r, has := rd.boxes[n]
		switch {
		case inspectErr != nil:
			b.Unavailable = unavailInspect
		case !found:
			b.Unavailable = unavailNotRunning
		case readErr != nil || !has:
			b.Unavailable = unavailBoxNotRead
		}
		if b.Unavailable == "" {
			st, why := statOf(ref, r)
			if why != "" {
				b.Unavailable = why
			} else {
				var base *cgroupStat
				var wall time.Duration
				if p, ok := prev.boxPrev[n]; ok && at.Sub(p.at) <= baseMaxAge {
					base, wall = &p.st, at.Sub(p.at)
				}
				b = boxFrom(n, st, base, wall, cores)
				out.boxPrev[n] = boxPrev{st: st, at: at}
			}
		}
		if _, read := out.boxPrev[n]; !read {
			if p, ok := prev.boxPrev[n]; ok && at.Sub(p.at) <= baseMaxAge {
				out.boxPrev[n] = p // a failed read keeps the last good base
			}
		}
		b.At = at
		out.Boxes = append(out.Boxes, b)
	}
}

type topKey struct {
	box  string
	list bool // topArgs; false: topBiggestArgs
}

type topResult struct {
	rows []topRow
	err  error
}

// dockerTops runs docker top for the biggest process of each capped box and
// the list of each listed box, concurrently, each one bounded call with its
// own single-flight: a hung docker costs one stuck call per box and kind.
func (s *Service) dockerTops(capped, listed []string) map[topKey]topResult {
	var keys []topKey
	for _, b := range capped {
		keys = append(keys, topKey{b, false})
	}
	for _, b := range listed {
		keys = append(keys, topKey{b, true})
	}
	out := make(map[topKey]topResult, len(keys))
	if len(keys) == 0 {
		s.pruneTopFlights()
		return out
	}
	if s.topBusy == nil {
		s.topBusy = map[topKey]*flight{}
	}
	results := make([]topResult, len(keys))
	var wg sync.WaitGroup
	for i, k := range keys {
		f := s.topBusy[k]
		if f == nil {
			f = &flight{}
			s.topBusy[k] = f
		}
		args := topBiggestArgs(k.box)
		if k.list {
			args = topArgs(k.box)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, err := bounded(f, "docker top", s.callMax, func(ctx context.Context) (string, error) {
				return s.o.Docker.Stdout(ctx, args)
			})
			if err == nil {
				var rows []topRow
				rows, err = parseDockerTop(raw)
				results[i] = topResult{rows: rows, err: err}
				return
			}
			results[i] = topResult{err: err}
		}()
	}
	wg.Wait()
	for i, k := range keys {
		out[k] = results[i]
	}
	s.pruneTopFlights()
	return out
}

// pruneTopFlights forgets the flights of top calls that are not in flight,
// so boxes that come and go leave nothing behind. A stuck call keeps its
// entry: no second call for that box and kind starts while it hangs.
func (s *Service) pruneTopFlights() {
	for k, f := range s.topBusy {
		if !f.Load() {
			delete(s.topBusy, k)
		}
	}
}
