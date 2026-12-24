package main

// Apps that run without a sign-in (internal/unattended), wired to the rest of
// serve: the connections, a connection's read role for what the check reads,
// the write windows, and the audit log.

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/unattended"
	"github.com/culiops/culibox/internal/web"
)

// unattendedKind is the cred_audit kind of these rows (auditlog.unattendedParts).
const unattendedKind = "unattended"

// unattendedReadTTL is how long the read credential of a check lives: the
// shortest STS gives, and longer than a check may take.
const unattendedReadTTL = 15 * time.Minute

// unattendedDeps is what serve hands the setup. broker is nil when it did not
// start.
type unattendedDeps struct {
	cfg     config.Config
	dataDir string
	broker  *brokerService
	conns   func() []config.AWSConnection // web.ProfileManager.AWSBindings
	audit   web.CredRecorder
	list    func() []session.Info
	get     func(id string) (*session.Session, bool)
	boot    time.Time
}

// errApprovalsNotReady is what stands in for the apps' records until they are
// wired.
var errApprovalsNotReady = errors.New("this CuliBox cannot write the apps' approvals for this yet")

// unattendedApprovals is NOT READY. It is the one part that needs the apps'
// approval records:
//   - apps lists the apps that are turned on and use a connection, each with the
//     role its live record names (AppsOn.Role);
//   - resign is the apps service's Resign: a new record for every app of the
//     connection, in one write.
//
// Until both are real nothing can be turned on, and the state cannot be shown.
// With them also belong here: Setup.Recheck in the hourly pass of the apps
// service, and unattendedRole where a step asks for its sign-in.
func unattendedApprovals() (apps func(connection string) ([]unattended.AppsOn, error), resign func(connection, actor, why string) error) {
	return func(string) ([]unattended.AppsOn, error) { return nil, errApprovalsNotReady },
		func(string, string, string) error { return errApprovalsNotReady }
}

// startUnattended builds the setup, tells the broker which accounts need their
// trust left alone, and finishes what the last stop cut off. Call it after the
// apps engine, and before the server takes a request: a write window granted
// earlier would not have been checked.
func startUnattended(d unattendedDeps) *unattended.Setup {
	apps, resign := unattendedApprovals()
	s := unattended.New(unattended.Deps{
		Keys:       unattended.NewKeys(d.dataDir),
		Dir:        d.dataDir,
		Enabled:    func() bool { return d.cfg.AppsUnattended },
		Conns:      d.conns,
		Apps:       apps,
		Resign:     resign,
		Account:    d.account,
		WindowOpen: d.windowOpen,
		Audit: func(action, name, actor, detail string) error {
			return d.audit.RecordCred(broker.CredEvent{Action: action, Kind: unattendedKind, Name: name, Actor: actor, Detail: detail})
		},
	})
	if d.broker != nil {
		// Also with the setting off: what was turned on is still in AWS.
		d.broker.Hooks.B.SetTrustNeeded(s.TrustNeeded)
	}
	if err := s.Recover(); err != nil {
		log.Printf("running without a sign-in: what was cut off could not be finished: %v", err)
	}
	return s
}

// account reads AWS with the read role of a connection, in a session made the
// way a session's own credential is.
func (d unattendedDeps) account(ctx context.Context, c config.AWSConnection) (unattended.AccountReader, error) {
	if d.broker == nil {
		return nil, errBrokerListen
	}
	policy, err := awsscope.SessionPolicy(awsscope.PartitionOf(c.RoleARN), c.S3Read)
	if err != nil {
		return nil, err
	}
	m, err := d.broker.Minter.Mint(ctx, broker.MintInput{SourceProfile: c.SourceProfile, Region: c.Region, RoleARN: c.RoleARN,
		SessionName: awsscope.SessionName("unattended"), Policy: policy, Duration: unattendedReadTTL})
	if err != nil {
		return nil, err
	}
	return unattended.NewAccountReader(ctx, aws.Credentials{AccessKeyID: m.AccessKeyID, SecretAccessKey: m.SecretAccessKey,
		SessionToken: m.SessionToken, Source: "culibox-unattended"}, c.Region, c.SourceProfile)
}

// windowOpen reports whether a session may hold write credentials of the
// account. The broker knows of every window since this start; a session from
// before it may still hold a credential of a window nobody remembers.
func (d unattendedDeps) windowOpen(account string) bool {
	if d.broker == nil {
		return false
	}
	brk := d.broker.Hooks.B
	if brk.WriteOpenIn(account) {
		return true
	}
	for _, in := range d.list() {
		s, ok := d.get(in.ID)
		if !ok || s == nil || !writesIn(s, account) {
			continue
		}
		if start := s.KnownStart(); (start.IsZero() || start.Before(d.boot)) && brk.WriteHold(in.ID, d.boot) != "" {
			return true
		}
	}
	return false
}

// writesIn reports whether a session can be given write access to the account.
func writesIn(s *session.Session, account string) bool {
	in := func(b config.AWSBinding) bool {
		return b.Elevate != nil && awsscope.AccountOf(b.Elevate.RoleARN) == account
	}
	return s.AWS != nil && in(*s.AWS) || slices.ContainsFunc(s.AWSConns, func(c config.AWSConnection) bool { return in(c.AWSBinding) })
}

// unattendedRole is what a step signs in with, as the broker takes it. The two
// packages cannot share the type: the broker uses unattended.
func unattendedRole(r *unattended.SignRole) *broker.UnattendedRole {
	if r == nil {
		return nil
	}
	return (*broker.UnattendedRole)(r)
}
