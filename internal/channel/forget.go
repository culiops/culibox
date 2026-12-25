package channel

import (
	"maps"
	"sync"
)

// forgotten are projects that were deleted and whose levels are still in the
// database. It has a mutex of its own: Forget is called under a lock that
// Deps.Projects takes too, so it must not wait for Service.mu.
type forgotten struct {
	mu  sync.Mutex
	set map[string]bool
}

func (f *forgotten) add(project string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.set == nil {
		f.set = map[string]bool{}
	}
	f.set[project] = true
}

func (f *forgotten) remove(project string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.set, project)
}

func (f *forgotten) all() map[string]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.set)
}

// Forget takes away what a deleted project was allowed, on every channel, so a
// new project of the same name starts at Off. It counts at once and returns at
// once; the records go a moment later.
func (s *Service) Forget(project string) {
	s.gone.add(project)
	go func() { // not a job: Stop may be waiting for those, and does this itself
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.closed {
			s.forgetNow()
		}
	}()
}

// forgetNow removes the records of the forgotten projects. One that cannot be
// removed stays Off and is tried again at the next tick. s.mu is held.
func (s *Service) forgetNow() {
	for p := range s.gone.all() {
		ids, err := s.db.forgetProject(p, s.d.Now())
		s.report("forget a project", err)
		if err != nil {
			continue
		}
		for _, id := range ids {
			delete(s.own, id)
			delete(s.misses, id)
		}
		s.gone.remove(p)
	}
}

// levels is what a channel may do, without the projects that are forgotten.
// s.mu is held.
func (s *Service) levels(channel string) (map[string]Level, error) {
	l, err := s.db.levels(channel)
	for p := range s.gone.all() {
		delete(l, p)
	}
	return l, err
}

// switches is the same for the apps that may tell.
func (s *Service) switches(channel string) (switches, error) {
	sw, err := s.db.switches(channel)
	for p := range s.gone.all() {
		delete(sw, p)
	}
	return sw, err
}
