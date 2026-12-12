package box

// probeNoAttempt are the error codes a probe's connect or lookup reports when
// the attempt itself was never made: the box ran out of ephemeral ports, buffers,
// memory or file descriptors. The agent shares the box's network namespace and
// memory limit, so it could use those up on purpose so that a check dies before
// it dials, and a check that reads any error as "blocked" would pass a box nobody
// tested (#441). Both the egress probe and the loopback probe treat these as
// "could not try", never as "blocked".
//
// EAI_AGAIN is not here: it is what a blocked DNS normally answers. Neither are
// ETIMEDOUT, ENETUNREACH, EHOSTUNREACH, ECONNREFUSED, ENOTFOUND or EUNKNOWN,
// which a real block produces. Lives in this package because both internal/egress
// and internal/boxvm already import it.
var probeNoAttempt = []string{
	"EADDRNOTAVAIL", "EADDRINUSE", "ENOBUFS", "ENOMEM", "EMFILE", "ENFILE", "EAGAIN", "EAI_MEMORY",
}

// ProbeNoAttemptCodes returns a copy of the codes that mean a probe never made
// its attempt.
func ProbeNoAttemptCodes() []string { return append([]string(nil), probeNoAttempt...) }

// ProbeNoAttempt reports whether code means the probe never made its attempt.
func ProbeNoAttempt(code string) bool {
	for _, c := range probeNoAttempt {
		if c == code {
			return true
		}
	}
	return false
}
