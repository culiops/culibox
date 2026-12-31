package main

import (
	"log"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// spawnAudit writes the cred_audit rows of a spawn: a Host session that takes
// GitHub and/or AWS from this machine's own login (#375), and the env and
// secret names any session starts with (#414 D6). It satisfies
// session.SpawnAudit; the recorder bounds the detail.
type spawnAudit struct {
	rec interface{ RecordCred(broker.CredEvent) error }
}

func (a spawnAudit) RecordHostOwnLogin(r session.HostOwnLoginRecord) error {
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredHostOwnLogin, Kind: "session", Name: r.Profile, Actor: r.Actor,
		Detail: strings.Join(r.Kinds, ",") + " · " + r.SessionID + " · " + r.Cwd,
	})
}

// RecordHostAck writes host_bindings_ack: "<session id> · saved as Host ·
// keeps: AWS,GitHub", or "picked at start" when the project is not saved as Host
// or the run drops something ("· drops: context paths"). A list with nothing in
// it is left out. The
// session id is escaped and bounded as in spawn_env, so a profile name never
// forges a field. RecordCred cuts the detail at 200 bytes, so the source comes
// before the lists, and the drops come last because an option label is free
// text.
func (a spawnAudit) RecordHostAck(r session.HostAckRecord) error {
	source := "picked at start"
	if r.Saved {
		source = "saved as Host"
	}
	d := spawnEnvID(r.SessionID) + " · " + source
	if len(r.Keeps) > 0 {
		d += " · keeps: " + strings.Join(r.Keeps, ",")
	}
	if len(r.Drops) > 0 {
		d += " · drops: " + strings.Join(r.Drops, ",")
	}
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredHostBindingsAck, Kind: "session", Name: r.Profile, Actor: r.Actor, Detail: d,
	})
}

// RecordHostLogin writes host_login: "<session id> · account <name>".
func (a spawnAudit) RecordHostLogin(r session.HostLoginRecord) error {
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredHostLogin, Kind: "session", Name: r.Profile, Actor: r.Actor,
		Detail: spawnEnvID(r.SessionID) + " · account " + r.Account,
	})
}

// RecordLoginAside writes login_set_aside: "<session id> · account default".
func (a spawnAudit) RecordLoginAside(r session.LoginAsideRecord) error {
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredLoginSetAside, Kind: "session", Name: r.Profile, Actor: r.Actor,
		Detail: spawnEnvID(r.SessionID) + " · account " + account.Default,
	})
}

// LoginAsideOver writes login_taken_back when a check of the launcher finds that the
// person signed in again. The login is in use by then, so an error is only logged.
func (a spawnAudit) LoginAsideOver() {
	if err := a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredLoginTakenBack, Kind: "account", Name: account.Default, Actor: "culibox", Detail: broker.LoginBackNewLogin,
	}); err != nil {
		log.Printf("login_taken_back audit: %v", err)
	}
}

// RecordResume writes session_resume: "<session id> · <conversation id> · <place>".
func (a spawnAudit) RecordResume(r session.ResumeRecord) error {
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredSessionResume, Kind: "session", Name: r.Profile, Actor: r.Actor,
		Detail: spawnEnvID(r.SessionID) + " · " + spawnEnvID(r.AgentSessionID) + " · " + spawnEnvID(r.Place),
	})
}

// RecordSessionEndNotHome writes session_end_not_home: "<session id> · <N>
// branches not home[, <M> files not committed]". A count cut at a floor is
// written "M+".
func (a spawnAudit) RecordSessionEndNotHome(r session.SessionEndRecord) error {
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredSessionEndNotHome, Kind: "session", Name: r.Profile, Actor: r.Actor,
		Detail: sessionEndDetail(r),
	})
}

func sessionEndDetail(r session.SessionEndRecord) string {
	branches := "branches"
	if r.Branches == 1 {
		branches = "branch"
	}
	d := spawnEnvID(r.SessionID) + " · " + strconv.Itoa(r.Branches) + " " + branches + " not home"
	if r.Uncommitted > 0 {
		n := strconv.Itoa(r.Uncommitted)
		if r.UncommittedCut {
			n += "+"
		}
		files := "files"
		if r.Uncommitted == 1 && !r.UncommittedCut {
			files = "file"
		}
		d += ", " + n + " " + files + " not committed"
	}
	return d
}

func (a spawnAudit) RecordSpawnEnv(r session.SpawnEnvRecord) error {
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredSpawnEnv, Kind: "session", Name: r.Profile, Actor: r.Actor,
		Detail: spawnEnvDetail(r),
	})
}

// maxSpawnEnvDetail is the spawn_env detail's size in bytes, the cred_audit
// cap (RecordCred's own cut stays the backstop).
const maxSpawnEnvDetail = 200

// maxSpawnEnvID caps the escaped session id in the detail, so a long profile
// name (escaping makes a non-ASCII byte three) never pushes " secrets=" and
// " account_token=" past maxSpawnEnvDetail: with the cap, the fixed fields
// take at most 18+64+32 bytes, and the list cut has the rest (#414 L2).
const maxSpawnEnvID = 64

// spawnEnvEllipsis is "…" as the escaped id ends when it was cut.
var spawnEnvEllipsis = url.PathEscape("…")

// spawnEnvID is the session id as the detail writes it: url.PathEscape'd and,
// over maxSpawnEnvID, cut at a whole character and ended with an escaped "…".
func spawnEnvID(id string) string {
	esc := url.PathEscape(id)
	if len(esc) <= maxSpawnEnvID {
		return esc
	}
	out := ""
	for _, r := range id {
		next := out + url.PathEscape(string(r))
		if len(next)+len(spawnEnvEllipsis) > maxSpawnEnvID {
			break
		}
		out = next
	}
	return out + spawnEnvEllipsis
}

// spawnEnvDetail is "tier=<box|host> session=<id> env=A,B secrets=C,D
// account_token=<yes|no>": names only. Over maxSpawnEnvDetail it drops whole
// names from the end of the longest list until it fits, and that list ends
// with "+N more" ("env=A,B,+3 more"), so a cut never splits a name. A name
// that is not a valid environment variable name (profiles.json does not check
// env keys) is never written: it could hold " secrets=" or a comma and change
// how the Audit page reads the line. Its list ends with "+N invalid name(s)".
// The tier and the session id are escaped (url.PathEscape), so neither holds a
// space: the session id is "<profile>-<n>", and a profile name is free text
// that could hold " env=" or " secrets=" (auditlog spawnEnvID reads it back).
// A plain id ("work-3") is written as it is; a long one is cut (spawnEnvID).
func spawnEnvDetail(r session.SpawnEnvRecord) string {
	env, envBad := validEnvNames(r.Env)
	secrets, secretsBad := validEnvNames(r.Secrets)
	lists := [2]cutList{{names: env, invalid: envBad}, {names: secrets, invalid: secretsBad}}
	token := "no"
	if r.AccountToken {
		token = "yes"
	}
	sid := spawnEnvID(r.SessionID)
	for {
		d := "tier=" + url.PathEscape(r.Tier) + " session=" + sid + " env=" + lists[0].String() +
			" secrets=" + lists[1].String() + " account_token=" + token
		if len(d) <= maxSpawnEnvDetail {
			return d
		}
		longest := -1
		for i := range lists {
			if len(lists[i].names) > 0 && (longest < 0 || len(lists[i].String()) > len(lists[longest].String())) {
				longest = i
			}
		}
		if longest < 0 {
			return d // no name left to drop; RecordCred cuts the rest
		}
		l := &lists[longest]
		l.names = l.names[:len(l.names)-1]
		l.more++
	}
}

// validEnvNames splits names into the valid environment variable names
// (config.ValidEnvName), in order, and the count of the others.
func validEnvNames(names []string) ([]string, int) {
	var ok []string
	bad := 0
	for _, n := range names {
		if config.ValidEnvName(n) {
			ok = append(ok, n)
		} else {
			bad++
		}
	}
	return ok, bad
}

// cutList is a list of names with the count of those dropped from its end and
// of those left out as invalid.
type cutList struct {
	names   []string
	more    int
	invalid int
}

func (l cutList) String() string {
	parts := slices.Clone(l.names)
	if l.more > 0 {
		parts = append(parts, "+"+strconv.Itoa(l.more)+" more")
	}
	switch {
	case l.invalid == 1:
		parts = append(parts, "+1 invalid name")
	case l.invalid > 1:
		parts = append(parts, "+"+strconv.Itoa(l.invalid)+" invalid names")
	}
	return strings.Join(parts, ",")
}
