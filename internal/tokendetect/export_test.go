package tokendetect

import "time"

// SetRequestTimeout shortens the per-request limit for a test and returns what
// puts it back.
func SetRequestTimeout(d time.Duration) (restore func()) {
	old := requestTimeout
	requestTimeout = d
	return func() { requestTimeout = old }
}
