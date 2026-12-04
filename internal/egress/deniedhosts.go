package egress

import (
	"strings"
	"time"

	"github.com/culiops/culibox/internal/hostmatch"
)

// maxDeniedHosts bounds the refused hosts kept per session.
const maxDeniedHosts = 10

// DeniedHost is a host the proxy refused as not allowlisted, for one session.
type DeniedHost struct {
	Host      string
	Count     int
	Last      time.Time
	Allowable bool // a name the user could put in a profile's allowlist (see HostAllowable)
}

// localSuffixes are names that only resolve inside a LAN or tailnet: never
// offered for allowing, because the proxy would refuse them as private anyway.
// Without the leading dot, so a name is matched as a whole trailing label run.
var localZones = []string{"ts.net", "local", "localhost", "internal", "home.arpa", "lan"}

// HostAllowable reports whether h, a host as the proxy stores it, is something
// to offer for the allowlist: a public-looking DNS name in normal form. IP
// literals in any spelling, single labels, wildcards, non-ASCII or non-normal
// spellings and local or tailnet-only names are not.
func HostAllowable(h string) bool {
	if h == "" || strings.Contains(h, "*") {
		return false
	}
	if n, ok := hostmatch.Normalize(h); !ok || n != h {
		return false
	}
	for _, z := range localZones {
		if h == z || strings.HasSuffix(h, "."+z) {
			return false
		}
	}
	return true
}

// deniedName is the host as it is kept for naming: the normal form when the
// proxy could read the host, otherwise the cleaned CONNECT host, ASCII-lowered.
func deniedName(raw, normal string, ok bool) string {
	if ok {
		return normal
	}
	b := []byte(auditHost(raw))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// noteDeniedLocked records a refusal of host for the session, newest first,
// at most maxDeniedHosts. p.mu must be held.
func (s *Stats) noteDeniedLocked(host string, now time.Time) {
	for i := range s.DeniedHosts {
		if s.DeniedHosts[i].Host == host {
			d := s.DeniedHosts[i]
			d.Count++
			d.Last = now
			copy(s.DeniedHosts[1:i+1], s.DeniedHosts[:i])
			s.DeniedHosts[0] = d
			return
		}
	}
	d := DeniedHost{Host: host, Count: 1, Last: now, Allowable: HostAllowable(host)}
	if len(s.DeniedHosts) < maxDeniedHosts {
		s.DeniedHosts = append(s.DeniedHosts, DeniedHost{})
	}
	copy(s.DeniedHosts[1:], s.DeniedHosts)
	s.DeniedHosts[0] = d
}
