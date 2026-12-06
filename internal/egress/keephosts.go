package egress

import (
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
)

// HostUse is one website a project's box sessions reached: how many allowed
// tunnels went to it and when the newest one was.
type HostUse struct {
	Host  string
	Count int
	Last  time.Time
}

// keepRowLimit bounds what one AllowedHostsFor query reads: distinct
// (session, host) pairs and distinct session ids in the window. A project that
// reached more than this is read as far as the limit.
const keepRowLimit = 100000

// SessionOfProfile reports whether session id id belongs to profile: ids are
// "<profile>-<n>" with n a positive decimal number and are never reissued, so
// profile "app" owns "app-3" but not "app2-3" (whose profile is "app2") and not
// "app-1-3" (profile "app-1").
func SessionOfProfile(id, profile string) bool {
	if profile == "" {
		return false
	}
	n, ok := strings.CutPrefix(id, profile+"-")
	if !ok || n == "" || n[0] == '0' {
		return false
	}
	for i := 0; i < len(n); i++ {
		if n[i] < '0' || n[i] > '9' {
			return false
		}
	}
	return true
}

// sessionRange is the half-open range of session ids that start with
// "<profile>-": [profile+"-", profile+"."), "." being the byte after "-". Bound
// as parameters, so a profile name is never read as a pattern, and it lets
// SQLite walk idx_egress_session for just this profile's rows.
func sessionRange(profile string) (lo, hi string) { return profile + "-", profile + "." }

// AllowedHostsFor reads the websites the sessions of profile reached through
// the egress proxy since the given time: rows that were allowed (allowed or
// allowed_private) on port 443, grouped by host, counts summed across the
// profile's sessions. history reports whether the profile has any row of any
// outcome since then, so a caller can tell "never used the network" from "only
// refused". Read-only.
func (a *Audit) AllowedHostsFor(profile string, since time.Time) (uses []HostUse, history bool, err error) {
	lo, hi := sessionRange(profile)
	rows, err := a.db.Query(`SELECT session_id, host, COUNT(*), MAX(ts) FROM egress_audit
		WHERE session_id >= ? AND session_id < ? AND ts >= ?
		AND outcome IN ('allowed','allowed_private') AND port = 443
		GROUP BY session_id, host LIMIT ?`, lo, hi, since.Unix(), keepRowLimit)
	if err != nil {
		return nil, false, err
	}
	byHost := map[string]*HostUse{}
	for rows.Next() {
		var id, host string
		var n int
		var last int64
		if err := rows.Scan(&id, &host, &n, &last); err != nil {
			rows.Close()
			return nil, false, err
		}
		if !SessionOfProfile(id, profile) {
			continue
		}
		u := byHost[host]
		if u == nil {
			u = &HostUse{Host: host}
			byHost[host] = u
		}
		u.Count += n
		if t := time.Unix(last, 0); t.After(u.Last) {
			u.Last = t
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, false, err
	}
	rows.Close()
	for _, u := range byHost {
		uses = append(uses, *u)
	}
	slices.SortFunc(uses, func(x, y HostUse) int { return strings.Compare(x.Host, y.Host) })

	ids, err := a.db.Query(`SELECT DISTINCT session_id FROM egress_audit
		WHERE session_id >= ? AND session_id < ? AND ts >= ? LIMIT ?`, lo, hi, since.Unix(), keepRowLimit)
	if err != nil {
		return nil, false, err
	}
	defer ids.Close()
	for ids.Next() && !history {
		var id string
		if err := ids.Scan(&id); err != nil {
			return nil, false, err
		}
		history = SessionOfProfile(id, profile)
	}
	if err := ids.Err(); err != nil {
		return nil, false, err
	}
	return uses, history, nil
}

// KeepCandidates picks, from the websites a project reached, the ones worth
// offering to keep reachable: the host is something HostAllowable offers, bs
// (the bindings the project is about to save, with its egress_allow) does not
// already reach it (the built-in list, the AWS and token hosts, GitHub's log
// shards when GitHub is bound, its own egress_allow), most used first (ties by
// host). At most room are kept; truncated says candidates were left out, which
// is always so when room <= 0 and there were any.
func KeepCandidates(uses []HostUse, bs config.Bindings, room int) (keep []HostUse, truncated bool) {
	allow := Effective(bs)
	for _, u := range uses {
		if !HostAllowable(u.Host) || hostmatch.Match(allow, u.Host) || (bs.GitHub != nil && GitHubResultsHost(u.Host)) {
			continue
		}
		keep = append(keep, u)
	}
	slices.SortFunc(keep, func(x, y HostUse) int {
		if x.Count != y.Count {
			return y.Count - x.Count
		}
		return strings.Compare(x.Host, y.Host)
	})
	if room <= 0 {
		return nil, len(keep) > 0
	}
	if len(keep) > room {
		return keep[:room], true
	}
	return keep, false
}
