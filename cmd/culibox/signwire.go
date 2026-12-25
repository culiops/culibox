package main

// How an app's step signs in when its approval names the role made for the app
// (internal/unattended): with CuliBox's own certificate, and nobody signed in.

import (
	"context"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// unattendedMinter is the broker's minter: Base for everything that signs in as the
// person, and the certificate for an app's own role.
type unattendedMinter struct {
	Base   broker.Minter
	Keys   unattended.Keys
	Client unattended.Client
}

func (m unattendedMinter) Mint(ctx context.Context, in broker.MintInput) (broker.Creds, error) {
	if in.Unattended == nil {
		return m.Base.Mint(ctx, in)
	}
	// From here on Base is out of it, whatever goes wrong.
	role := *in.Unattended
	ca, err := m.Keys.Load(role.Setup)
	if err != nil {
		return broker.Creds{}, err
	}
	now := time.Now()
	leaf, err := ca.Leaf(role.App, now)
	if err != nil {
		return broker.Creds{}, err
	}
	s, err := m.Client.CreateSession(ctx, unattended.SessionInput{Region: role.Region, AnchorARN: role.AnchorARN,
		ProfileARN: role.ProfileARN, RoleARN: role.RoleARN, Leaf: leaf}, now)
	if err != nil {
		return broker.Creds{}, err
	}
	// The end on this computer's clock: the broker and the box compare it with that.
	return broker.Creds{AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretAccessKey.Reveal(), SessionToken: s.SessionToken.Reveal(),
		Expiration: s.ExpiresHere, Principal: s.RoleARN, SessionName: s.Serial}, nil
}

// What the broker asks a minter for besides Mint is Base's to answer. Each of these
// is found by a type assertion, which fails without a word when it is missing here.
var _ broker.SourceKeyer = unattendedMinter{}

func (m unattendedMinter) SourceKey(ctx context.Context, profile string) (string, error) {
	if kr, ok := m.Base.(broker.SourceKeyer); ok {
		return kr.SourceKey(ctx, profile)
	}
	return profile, nil
}

// role is what a step of app signs in with for t, the target of its record
// (apps.Config.AppRole).
func (w *unattendedWire) role(t permission.Target, app string) (*broker.UnattendedRole, error) {
	if w == nil {
		return nil, unattended.ErrOff
	}
	r, err := w.Setup.Role(t, app)
	return unattendedRole(r), err
}
