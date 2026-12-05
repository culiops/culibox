package main

import (
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/broker"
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

func (a spawnAudit) RecordSpawnEnv(r session.SpawnEnvRecord) error {
	return a.rec.RecordCred(broker.CredEvent{
		Action: broker.CredSpawnEnv, Kind: "session", Name: r.Profile, Actor: r.Actor,
		Detail: spawnEnvDetail(r),
	})
}

// maxSpawnEnvDetail is the spawn_env detail's size in bytes, the cred_audit
// cap (RecordCred's own cut stays the backstop).
const maxSpawnEnvDetail = 200

// spawnEnvDetail is "tier=<box|host> session=<id> env=A,B secrets=C,D
// account_token=<yes|no>": names only. Over maxSpawnEnvDetail it drops whole
// names from the end of the longest list until it fits, and that list ends
// with "+N more" ("env=A,B,+3 more"), so a cut never splits a name.
func spawnEnvDetail(r session.SpawnEnvRecord) string {
	lists := [2]cutList{{names: r.Env}, {names: r.Secrets}}
	token := "no"
	if r.AccountToken {
		token = "yes"
	}
	for {
		d := "tier=" + r.Tier + " session=" + r.SessionID + " env=" + lists[0].String() +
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

// cutList is a list of names with the count of those dropped from its end.
type cutList struct {
	names []string
	more  int
}

func (l cutList) String() string {
	s := strings.Join(l.names, ",")
	if l.more == 0 {
		return s
	}
	if s != "" {
		s += ","
	}
	return s + "+" + strconv.Itoa(l.more) + " more"
}
