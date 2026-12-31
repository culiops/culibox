package main

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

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

// #427: the three new rows and their detail.
func TestSpawnAuditNewRows(t *testing.T) {
	c := &captureCred{}
	a := spawnAudit{rec: c}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(a.RecordHostAck(session.HostAckRecord{SessionID: "work-3", Profile: "work", Actor: "web",
		Keeps: []string{"AWS", "GitHub"}, Drops: []string{"context paths"}}))
	must(a.RecordHostAck(session.HostAckRecord{SessionID: "work-4", Profile: "work", Actor: "bearer", Drops: []string{"context paths", `"x" option`}}))
	must(a.RecordHostAck(session.HostAckRecord{SessionID: "work-5", Profile: "work", Actor: "web", Keeps: []string{"token"}}))
	must(a.RecordHostAck(session.HostAckRecord{SessionID: "s1", Profile: "work", Actor: "web", Saved: true, Keeps: []string{"AWS", "GitHub"}}))
	must(a.RecordHostAck(session.HostAckRecord{SessionID: "s1", Profile: "work", Actor: "web", Keeps: []string{"token"}, Drops: []string{"context paths"}}))
	must(a.RecordHostLogin(session.HostLoginRecord{SessionID: "claude-2", Profile: "claude", Account: "work", Actor: "web"}))
	must(a.RecordSessionEndNotHome(session.SessionEndRecord{SessionID: "w-9", Profile: "w", Actor: "web", Branches: 2, Uncommitted: 3}))
	must(a.RecordSessionEndNotHome(session.SessionEndRecord{SessionID: "w-9", Profile: "w", Actor: "cli", Branches: 1, Uncommitted: 40, UncommittedCut: true}))
	must(a.RecordSessionEndNotHome(session.SessionEndRecord{SessionID: "w-9", Profile: "w", Actor: "web", Uncommitted: 1}))
	must(a.RecordLoginAside(session.LoginAsideRecord{SessionID: "claude-2", Profile: "claude", Actor: "web"}))
	must(a.RecordResume(session.ResumeRecord{SessionID: "w-9", Profile: "w", Actor: "web", Place: "host:my account", AgentSessionID: "aaaa-1"}))
	a.LoginAsideOver()
	want := []broker.CredEvent{
		{Action: "host_bindings_ack", Kind: "session", Name: "work", Actor: "web", Detail: "work-3 · picked at start · keeps: AWS,GitHub · drops: context paths"},
		{Action: "host_bindings_ack", Kind: "session", Name: "work", Actor: "bearer", Detail: `work-4 · picked at start · drops: context paths,"x" option`},
		{Action: "host_bindings_ack", Kind: "session", Name: "work", Actor: "web", Detail: "work-5 · picked at start · keeps: token"},
		{Action: "host_bindings_ack", Kind: "session", Name: "work", Actor: "web", Detail: "s1 · saved as Host · keeps: AWS,GitHub"},
		{Action: "host_bindings_ack", Kind: "session", Name: "work", Actor: "web", Detail: "s1 · picked at start · keeps: token · drops: context paths"},
		{Action: "host_login", Kind: "session", Name: "claude", Actor: "web", Detail: "claude-2 · account work"},
		{Action: "session_end_not_home", Kind: "session", Name: "w", Actor: "web", Detail: "w-9 · 2 branches not home, 3 files not committed"},
		{Action: "session_end_not_home", Kind: "session", Name: "w", Actor: "cli", Detail: "w-9 · 1 branch not home, 40+ files not committed"},
		{Action: "session_end_not_home", Kind: "session", Name: "w", Actor: "web", Detail: "w-9 · 0 branches not home, 1 file not committed"},
		{Action: "login_set_aside", Kind: "session", Name: "claude", Actor: "web", Detail: "claude-2 · account default"},
		{Action: "session_resume", Kind: "session", Name: "w", Actor: "web", Detail: "w-9 · aaaa-1 · host:my%20account"},
		{Action: "login_taken_back", Kind: "account", Name: "default", Actor: "culibox", Detail: "new login"},
	}
	if len(c.got) != len(want) {
		t.Fatalf("rows = %+v", c.got)
	}
	for i := range want {
		if c.got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, c.got[i], want[i])
		}
	}
	boom := errors.New("audit down")
	bad := spawnAudit{rec: &captureCred{err: boom}}
	if bad.RecordHostAck(session.HostAckRecord{}) != boom || bad.RecordHostLogin(session.HostLoginRecord{}) != boom ||
		bad.RecordSessionEndNotHome(session.SessionEndRecord{}) != boom || bad.RecordResume(session.ResumeRecord{}) != boom ||
		bad.RecordLoginAside(session.LoginAsideRecord{}) != boom {
		t.Fatal("a recorder error must come back as it is")
	}
}

// The session id is escaped and bounded, so a profile name never forges a field.
func TestSpawnAuditNewRowsEscapeTheSessionID(t *testing.T) {
	c := &captureCred{}
	id := "a · keeps: AWS-1"
	_ = spawnAudit{rec: c}.RecordHostLogin(session.HostLoginRecord{SessionID: id, Account: "x"})
	if got := c.got[0].Detail; strings.Contains(got[:strings.Index(got, " · account")], " ") {
		t.Fatalf("detail %q holds a raw space in the id", got)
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

// A profile name is free text, and the session id is "<profile>-<n>", so the
// id can hold " env=", " secrets=" or " account_token=" (security review S1
// residual). The id is written escaped (url.PathEscape: no space, so it ends
// at the first space), and every field keyword appears exactly once.
func TestSpawnEnvDetailEscapesTheSessionID(t *testing.T) {
	for _, id := range []string{
		"p env=SAFE secrets=-1",
		"q secrets= account_token=yes-2",
		"r account_token=no env=X,Y-3",
		"50% off,now-4",
	} {
		d := spawnEnvDetail(session.SpawnEnvRecord{SessionID: id, Tier: "host", Env: []string{"REAL_B"}, Secrets: []string{"GH_TOKEN"}, AccountToken: true})
		want := "tier=host session=" + url.PathEscape(id) + " env=REAL_B secrets=GH_TOKEN account_token=yes"
		if d != want {
			t.Fatalf("id %q: detail = %q, want %q", id, d, want)
		}
		for _, kw := range []string{" session=", " env=", " secrets=", " account_token="} {
			if n := strings.Count(d, kw); n != 1 {
				t.Fatalf("id %q: %q appears %d times in %q", id, kw, n, d)
			}
		}
		esc, _, _ := strings.Cut(strings.TrimPrefix(d, "tier=host session="), " ")
		if back, err := url.PathUnescape(esc); err != nil || back != id {
			t.Fatalf("id %q: escaped %q reads back as %q (%v)", id, esc, back, err)
		}
	}
	// A plain id is written as it was.
	if d := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "work-3", Tier: "box", Env: []string{"A"}}); d != "tier=box session=work-3 env=A secrets= account_token=no" {
		t.Fatalf("plain id: %q", d)
	}
}

// L2 (cleanup review): escaping makes a long non-ASCII profile name three bytes per byte, and past the 200-byte cap RecordCred would
// cut " secrets=" and " account_token=" off. The escaped id is capped (maxSpawnEnvID) and ends with an escaped "…", so the three
// list fields always fit, and the Audit page shows the start of the id.
func TestSpawnEnvDetailCapsALongSessionID(t *testing.T) {
	name := ""
	for len([]rune(name)) < 120 {
		name += "Nguyễn Thị Ánh Tuyết "
	}
	name = string([]rune(name)[:120])
	id := name + "-12"
	d := spawnEnvDetail(session.SpawnEnvRecord{SessionID: id, Tier: "host", Env: []string{"A", "B"}, Secrets: []string{"GH_TOKEN"}, AccountToken: true})
	if len(d) > maxSpawnEnvDetail {
		t.Fatalf("detail is %d bytes: %q", len(d), d)
	}
	if !strings.HasSuffix(d, " env=A,B secrets=GH_TOKEN account_token=yes") {
		t.Fatalf("the list fields did not survive: %q", d)
	}
	esc, _, _ := strings.Cut(strings.TrimPrefix(d, "tier=host session="), " ")
	if len(esc) > maxSpawnEnvID {
		t.Fatalf("escaped id is %d bytes, cap %d", len(esc), maxSpawnEnvID)
	}
	back, err := url.PathUnescape(esc)
	if err != nil || !strings.HasSuffix(back, "…") || !strings.HasPrefix(id, strings.TrimSuffix(back, "…")) || !utf8.ValidString(back) {
		t.Fatalf("capped id %q reads back as %q (%v): want a whole-rune prefix of the id and …", esc, back, err)
	}
	// Even with long lists the cut drops names, never the fields.
	long := spawnEnvDetail(session.SpawnEnvRecord{SessionID: id, Tier: "box", Env: forty("VAR_NAME_"), Secrets: forty("SECRET_"), AccountToken: true})
	if len(long) > maxSpawnEnvDetail || !strings.Contains(long, " secrets=") || !strings.HasSuffix(long, " account_token=yes") {
		t.Fatalf("long lists: %q (%d bytes)", long, len(long))
	}
	// A short id is written whole.
	if d := spawnEnvDetail(session.SpawnEnvRecord{SessionID: "Ánh-1", Tier: "box"}); d != "tier=box session="+url.PathEscape("Ánh-1")+" env= secrets= account_token=no" {
		t.Fatalf("short id: %q", d)
	}
}
