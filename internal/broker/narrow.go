package broker

// How an app step's sso_direct credential is limited to the actions the step
// declares: AWS narrows the credential of the permission set to the step's
// allow-list policy (Scoper). Whether it must be is what the step's permission
// request says when the credential is made (Approvals.Narrowing):
//
//   - not_narrowed: AWS is asked only when the connection may be (StepConn.MayScope).
//     When it narrows, the request says per_task from then on, before the
//     credential leaves; when it does not, the credential leaves as it was approved.
//   - per_task: only a narrowed credential leaves, whatever the setting says now.
//
// A session is never narrowed.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/permission"
)

// Codes of a NarrowingError that the person can do something about.
const (
	// CodeSessionTooShort is AWS's: the credential to narrow ends before the
	// 15 minutes asked for.
	CodeSessionTooShort = "InsufficientSessionLifetime"
	// CodeScopeTooLarge: the actions do not fit in a policy AWS takes; AWS's own
	// code for the same is CodePackedTooLarge.
	CodeScopeTooLarge  = "ScopeTooLarge"
	CodePackedTooLarge = "PackedPolicyTooLarge"

	// CodeScopeClock: the credential AWS gave has ended, or lasts too long, by this
	// computer's clock.
	CodeScopeClock = "ScopeAnswerClock"

	codeNoScoper = "ScopeUnavailable" // nothing here can ask AWS
)

// NarrowingError is why an app step got no credential: its permission request
// says that it is narrowed, and it could not be. The credential of the whole
// permission set is never given in its place.
type NarrowingError struct {
	Connection string
	Code       string // AWS's error code, or one of CuliBox: never AWS's text, which can name the person's sign-in
	Lost       bool   // AWS does not allow the call (ErrScopeNotAllowed); else it may work the next time
}

// Lasting reports whether the next try gets the same answer, until a person
// changes something: AWS does not allow the call, or the list of actions is too
// long for it.
func (e *NarrowingError) Lasting() bool {
	return e.Lost || e.Code == CodeScopeTooLarge || e.Code == CodePackedTooLarge
}

func (e *NarrowingError) Error() string {
	why := "the credential could not be limited to the app's reads"
	if e.Lost {
		why = "AWS does not allow CuliBox to limit the credential to the app's reads any more"
	}
	return fmt.Sprintf("%s (%s); it was not issued", why, e.Code)
}

// worstUnnarrowed is the one of the causes, by connection, that the person is
// told: one that stays (Lasting) before one the next run may not meet. Of equals
// it is the last by the name of the connection.
func worstUnnarrowed(why map[string]error) (worst error) {
	lasting := false
	for _, c := range slices.Sorted(maps.Keys(why)) {
		var e interface{ Lasting() bool } // *NarrowingError or *AppRoleError
		if stays := errors.As(why[c], &e) && e.Lasting(); stays || !lasting {
			worst, lasting = why[c], stays
		}
	}
	return worst
}

// boxNotNarrowed is what the box is told when it may ask again.
const boxNotNarrowed = "CuliBox could not limit this credential to what the app reads, so it was not issued; retry shortly (the reason is in the CuliBox audit log on the host)"

// narrowingOf is how sp's permission request says connection is narrowed now. An
// error is a refusal, kept for the run like one of allowed.
func (b *Broker) narrowingOf(sp *stepPrincipal, connection string) (permission.Narrowing, error) {
	n, err := askApprovals(b, sp, func(a Approvals) (permission.Narrowing, error) {
		return a.Narrowing(sp.approval.RequestID, connection)
	})
	if err != nil {
		b.noteNo(sp, connection, err)
	}
	return n, err
}

// cannotNarrow says why AWS cannot even be asked to narrow connection of sp; nil
// when it can.
func (b *Broker) cannotNarrow(sp *stepPrincipal, connection string) error {
	switch {
	case b.scoper == nil:
		return &NarrowingError{Connection: connection, Code: codeNoScoper}
	case sp.policy[connection] == "":
		return &NarrowingError{Connection: connection, Code: CodeScopeTooLarge}
	}
	return nil
}

// narrowed is the credential of step that may leave in the place of c, which the
// gate admitted as res, and how it is narrowed. An error means none may: a
// *NarrowingError, or why the request could not note that it is narrowed now.
func (b *Broker) narrowed(step *ssoStep, c Creds, res awsprobe.GateResult) (Creds, permission.Narrowing, error) {
	sp, conn := step.sp, step.conn.Name
	must := step.planned.NarrowedBy == permission.PerTask
	if !must && (!sp.mayScope[conn] || b.cannotNarrow(sp, conn) != nil) {
		b.noteUnnarrowed(sp, conn, nil) // from when the request asked for a limit
		return c, permission.NotNarrowed, nil
	}
	got, err := b.scope(step, c, res)
	switch {
	case err == nil && !must:
		_, err = askApprovals(b, sp, func(a Approvals) (struct{}, error) { return struct{}{}, a.Narrowed(sp.approval.RequestID, conn) })
		if err != nil {
			b.noteNo(sp, conn, err)
		}
	case err != nil && !must:
		var why *NarrowingError
		errors.As(err, &why)
		log.Printf("broker: AWS did not limit the credential of app connection %q (%s); it goes on as it was approved, not limited", conn, why.Code)
		b.noteUnnarrowed(sp, conn, nil)
		return c, permission.NotNarrowed, nil
	}
	b.noteUnnarrowed(sp, conn, err)
	if err != nil {
		return Creds{}, permission.PerTask, err
	}
	return got, permission.PerTask, nil
}

// scope asks AWS to narrow c to the step's allow-list. What comes back must be
// another credential than c, of the same role, that ends no later: this is judged
// here too, whatever Scoper is installed. The error is a *NarrowingError.
func (b *Broker) scope(step *ssoStep, c Creds, res awsprobe.GateResult) (Creds, error) {
	sp, conn := step.sp, step.conn.Name
	if err := b.cannotNarrow(sp, conn); err != nil {
		return Creds{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), ssoMintTimeout)
	defer cancel()
	got, err := b.scoper.Scope(ctx, c, step.conn.Region, sp.policy[conn], "CuliBox "+sp.actor+" "+sp.id)
	if err != nil {
		code, _ := mintCode(err)
		return Creds{}, &NarrowingError{Connection: conn, Code: code, Lost: errors.Is(err, ErrScopeNotAllowed)}
	}
	code, why := scopeAnswerRefusal(got, c, 1, b.now()) // the number of policies is known to the Scoper only
	if why == "" && !sameRole(got.Principal, res) {
		code, why = codeScopeAnswer, "credentials of another role"
	}
	if why != "" {
		log.Printf("broker: narrowing the credential of app connection %q gave %s", conn, why)
		return Creds{}, &NarrowingError{Connection: conn, Code: code}
	}
	return got, nil
}

// sameRole reports whether principal, a session's ARN, is a session of the very
// role the gate read: the account, the permission set and the suffix AWS gave it.
func sameRole(principal string, res awsprobe.GateResult) bool {
	at := strings.LastIndexByte(principal, '/') // the session name follows
	if at < 0 {
		return false
	}
	got, want := gateIdentityRe.FindStringSubmatch(principal[:at]), gateIdentityRe.FindStringSubmatch(gateARN(res))
	return got != nil && want != nil && got[2] != "" && got[2] == want[1]+want[2] && got[3] == want[3] && got[4] == want[4]
}
