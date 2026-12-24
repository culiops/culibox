package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/unattended"
)

const unattendedAcct = "123456789012"

func unattendedConn() config.AWSConnection {
	return config.AWSConnection{Name: "sandbox", AWSBinding: config.AWSBinding{SourceProfile: "sso", Region: "eu-west-1",
		RoleARN: "arn:aws:iam::" + unattendedAcct + ":role/agentbox-agent", Elevate: &config.AWSElevate{RoleARN: "arn:aws:iam::" + unattendedAcct + ":role/agentbox-agent-write"}}}
}

type unattendedRows struct{ rows []broker.CredEvent }

func (r *unattendedRows) RecordCred(e broker.CredEvent) error { r.rows = append(r.rows, e); return nil }

func unattendedTestDeps(t *testing.T, on bool) (unattendedDeps, *unattendedRows) {
	t.Helper()
	rows := &unattendedRows{}
	brk := broker.New(make([]byte, 32), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, noMinter{}, nil)
	return unattendedDeps{cfg: config.Config{AppsUnattended: on}, dataDir: t.TempDir(), audit: rows, boot: time.Now(),
		broker: &brokerService{Hooks: broker.Hooks{B: brk}, Minter: noMinter{}},
		conns:  func() []config.AWSConnection { return []config.AWSConnection{unattendedConn()} },
		list:   func() []session.Info { return nil },
		get:    func(string) (*session.Session, bool) { return nil, false }}, rows
}

// The setting decides, and its absence means off.
func TestUnattendedSetting(t *testing.T) {
	d, rows := unattendedTestDeps(t, false)
	if _, err := startUnattended(d).Start("sandbox", "web"); !errors.Is(err, unattended.ErrSettingOff) || len(rows.rows) != 0 {
		t.Errorf("%v, %+v", err, rows.rows)
	}
	d, rows = unattendedTestDeps(t, true)
	// The apps' records are not wired: the key is made, and nothing can be shown or
	// turned on.
	if _, err := startUnattended(d).Start("sandbox", "web"); !errors.Is(err, errApprovalsNotReady) {
		t.Errorf("%v", err)
	}
	if len(rows.rows) != 1 || rows.rows[0].Kind != unattendedKind || rows.rows[0].Name != "sandbox" || rows.rows[0].Actor != "web" {
		t.Errorf("%+v", rows.rows)
	}
}

// A credential from before this start may still be good, though the broker knows
// of no window.
func TestUnattendedWindowOpen(t *testing.T) {
	d, _ := unattendedTestDeps(t, true)
	c := unattendedConn()
	boot := d.boot
	for name, tc := range map[string]struct {
		s    *session.Session
		boot time.Time
		want bool
	}{
		"older session with a write role": {&session.Session{Created: boot.Add(-time.Hour), AWSConns: []config.AWSConnection{c}}, boot, true},
		"its project's own binding":       {&session.Session{Created: boot.Add(-time.Hour), AWS: &c.AWSBinding}, boot, true},
		"started since":                   {&session.Session{Created: boot.Add(time.Second), AWSConns: []config.AWSConnection{c}}, boot, false},
		"no write role":                   {&session.Session{Created: boot.Add(-time.Hour), AWSConns: []config.AWSConnection{{Name: "r"}}}, boot, false},
		"long after the start":            {&session.Session{Created: boot.Add(-9 * time.Hour), AWSConns: []config.AWSConnection{c}}, boot.Add(-8 * time.Hour), false},
	} {
		d := d
		d.boot = tc.boot
		d.list = func() []session.Info { return []session.Info{{ID: "s1"}} }
		d.get = func(string) (*session.Session, bool) { return tc.s, true }
		if got := d.windowOpen(unattendedAcct); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
		if d.windowOpen("111122223333") {
			t.Errorf("%s: open in another account", name)
		}
	}
	d.broker = nil
	if d.windowOpen(unattendedAcct) {
		t.Error("without a broker there is no window")
	}
}

func TestUnattendedRole(t *testing.T) {
	got := unattendedRole(&unattended.SignRole{Connection: "c", AnchorARN: "a", ProfileARN: "p", RoleARN: "r", Region: "eu-west-1", App: "x"})
	if *got != (broker.UnattendedRole{Connection: "c", AnchorARN: "a", ProfileARN: "p", RoleARN: "r", Region: "eu-west-1", App: "x"}) || unattendedRole(nil) != nil {
		t.Errorf("%+v", got)
	}
}

// Nobody signed in is an answer of the check, not a failure of the page.
func TestUnattendedAccountNeedsASignIn(t *testing.T) {
	d, _ := unattendedTestDeps(t, true)
	if _, err := d.account(t.Context(), unattendedConn()); err == nil || strings.Contains(err.Error(), "panic") {
		t.Errorf("%v", err)
	}
	d.broker = nil
	if _, err := d.account(t.Context(), unattendedConn()); err == nil {
		t.Error("no broker, and a reader")
	}
}
