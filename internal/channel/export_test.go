package channel

// Tick looks at everything once and waits until what it started is done.
func (s *Service) Tick() { s.tick(); s.jobs.Wait() }
