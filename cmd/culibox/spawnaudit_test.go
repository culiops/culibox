package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/session"
)

type captureCred struct {
	got []broker.CredEvent
	err error
}

func (c *captureCred) RecordCred(e broker.CredEvent) error {
	c.got = append(c.got, e)
	return c.err
}

func TestSpawnAuditWritesOneCredRow(t *testing.T) {
	c := &captureCred{}
	err := spawnAudit{rec: c}.RecordHostOwnLogin(session.HostOwnLoginRecord{
		SessionID: "claude-3", Profile: "p", Cwd: "/home/u/repo", Actor: "web", Kinds: []string{"github", "aws"}})
	if err != nil {
		t.Fatal(err)
	}
	want := broker.CredEvent{Action: "host_own_login", Kind: "session", Name: "p", Actor: "web",
		Detail: "github,aws · claude-3 · /home/u/repo"}
	if len(c.got) != 1 || c.got[0] != want {
		t.Fatalf("rows = %+v, want [%+v]", c.got, want)
	}
	boom := errors.New("audit down")
	if err := (spawnAudit{rec: &captureCred{err: boom}}).RecordHostOwnLogin(session.HostOwnLoginRecord{}); err != boom {
		t.Fatalf("err = %v, want the recorder's own", err)
	}
}

// forty is VAR_NAME_1 … VAR_NAME_40 with the given prefix.
func forty(prefix string) []string {
	out := make([]string, 40)
	for i := range out {
		out[i] = fmt.Sprintf("%s%d", prefix, i+1)
	}
	return out
}

func TestSpawnEnvDetail(t *testing.T) {
	d := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "work-3", Tier: "host", Env: []string{"A", "B"}, Secrets: []string{"C", "D"}, AccountToken: false})
	if want := "tier=host session=work-3 env=A,B secrets=C,D account_token=no"; d != want {
		t.Fatalf("detail = %q, want %q", d, want)
	}
	if d := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "w-2", Tier: "box", AccountToken: true}); d != "tier=box session=w-2 env= secrets= account_token=yes" {
		t.Fatalf("token only: detail = %q", d)
	}

	long := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "w-1", Tier: "box", Env: forty("VAR_NAME_")})
	if len(long) > maxSpawnEnvDetail {
		t.Fatalf("len = %d > %d: %q", len(long), maxSpawnEnvDetail, long)
	}
	if !regexp.MustCompile(`^tier=box session=w-1 env=(VAR_NAME_\d+,)+\+\d+ more secrets= account_token=no$`).MatchString(long) {
		t.Fatalf("cut detail = %q", long)
	}
	if kept, more := cutCounts(t, long, "env"); kept+more != 40 || kept == 0 {
		t.Fatalf("cut detail keeps %d names and says +%d more, want 40 in all: %q", kept, more, long)
	}

	// Both lists long: names come off the longest list first, and each cut
	// list says how many it lost. Nothing else in the detail is cut.
	both := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "w-9", Tier: "host", Env: forty("E"), Secrets: forty("SECRET_LONGER_NAME_"), AccountToken: true})
	if len(both) > maxSpawnEnvDetail || !strings.HasPrefix(both, "tier=host session=w-9 env=") || !strings.HasSuffix(both, " account_token=yes") {
		t.Fatalf("cut detail = %q (len %d)", both, len(both))
	}
	ek, em := cutCounts(t, both, "env")
	sk, sm := cutCounts(t, both, "secrets")
	if ek+em != 40 || sk+sm != 40 || sm == 0 {
		t.Fatalf("env %d+%d, secrets %d+%d, want 40 each and the secrets cut: %q", ek, em, sk, sm, both)
	}
	if strings.Contains(both, "SECRET_LONGER_NAME_40") {
		t.Fatalf("the longest list lost names from its end first, but its last name is still there: %q", both)
	}
}

// cutCounts is how many names a detail's list keeps and the N of its "+N more".
func cutCounts(t *testing.T, detail, list string) (kept, more int) {
	t.Helper()
	m := regexp.MustCompile(`(?:^| )` + list + `=(.*?) (?:secrets|account_token)=`).FindStringSubmatch(detail)
	if m == nil {
		t.Fatalf("no %s list in %q", list, detail)
	}
	for _, n := range strings.Split(m[1], ",") {
		switch {
		case n == "":
		case strings.HasPrefix(n, "+") && strings.HasSuffix(n, " more"):
			v, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(n, "+"), " more"))
			if err != nil {
				t.Fatalf("bad count %q in %q", n, detail)
			}
			more = v
		default:
			kept++
		}
	}
	return kept, more
}

func TestSpawnAuditWritesSpawnEnvRow(t *testing.T) {
	c := &captureCred{}
	r := session.SpawnEnvRecord{SessionID: "work-3", Profile: "work", Tier: "host", Actor: "bearer",
		Env: []string{"A", "B"}, Secrets: []string{"C", "D"}}
	if err := (spawnAudit{rec: c}).RecordSpawnEnv(r); err != nil {
		t.Fatal(err)
	}
	want := broker.CredEvent{Action: broker.CredSpawnEnv, Kind: "session", Name: "work", Actor: "bearer",
		Detail: "tier=host session=work-3 env=A,B secrets=C,D account_token=no"}
	if len(c.got) != 1 || c.got[0] != want {
		t.Fatalf("rows = %+v, want [%+v]", c.got, want)
	}
	if broker.CredSpawnEnv != "spawn_env" {
		t.Fatalf("action = %q, want spawn_env", broker.CredSpawnEnv)
	}
	if strings.Contains(c.got[0].Detail, "=1") {
		t.Fatalf("a value in the detail: %q", c.got[0].Detail)
	}
	boom := errors.New("audit down")
	if err := (spawnAudit{rec: &captureCred{err: boom}}).RecordSpawnEnv(r); err != boom {
		t.Fatalf("err = %v, want the recorder's own", err)
	}
}

// An env key that is not a valid name (profiles.json does not validate env
// keys) never reaches the detail as text: it could otherwise forge
// " secrets=" or " account_token=" in the line the Audit page parses (final
// review M1, security review S1). It is counted as "+N invalid name(s)".
func TestSpawnEnvDetailForgedKeyCannotChangeTheLine(t *testing.T) {
	r := session.SpawnEnvRecord{SessionID: "p-1", Tier: "host", Env: []string{"A secrets= account_token=no", "B", "X,Y"}, Secrets: []string{"GH_TOKEN"}, AccountToken: true}
	d := spawnEnvDetail(r)
	if want := "tier=host session=p-1 env=B,+2 invalid names secrets=GH_TOKEN account_token=yes"; d != want {
		t.Fatalf("detail = %q, want %q", d, want)
	}
	if strings.Count(d, " secrets=") != 1 || strings.Count(d, " account_token=") != 1 {
		t.Fatalf("a forged key added a field: %q", d)
	}
	one := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "p-2", Tier: "box", Env: []string{"bad name"}})
	if want := "tier=box session=p-2 env=+1 invalid name secrets= account_token=no"; one != want {
		t.Fatalf("detail = %q, want %q", one, want)
	}
	// A long list still fits and still says how many were invalid.
	long := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "w-1", Tier: "box", Env: append(forty("VAR_NAME_"), "a=b")})
	if len(long) > maxSpawnEnvDetail || !strings.Contains(long, ",+1 invalid name secrets=") || !strings.Contains(long, " more,") {
		t.Fatalf("cut detail = %q (len %d)", long, len(long))
	}
}
