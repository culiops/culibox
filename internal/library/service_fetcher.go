package library

// Fetcher is the fetcher the service was made with, so the daily check
// (Checker) uses the same git, fetch folder and dialer, and is off when
// adding skills from a repository is off.
func (s *Service) Fetcher() Fetcher { return s.f }
