package box

import (
	"errors"
	"fmt"
	"testing"
)

// wantNext asserts the next step a refusal carries, and that the tag left the
// refusal an ErrBoxUnavailable.
func wantNext(t *testing.T, err error, want NextStep, wantCmd string) {
	t.Helper()
	if !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrBoxUnavailable", err)
	}
	n, cmd, ok := NextOf(err)
	if !ok || n != want || cmd != wantCmd {
		t.Fatalf("NextOf(%v) = %q, %q, %v; want %q, %q", err, n, cmd, ok, want, wantCmd)
	}
}

func TestWithNextKeepsTextAndIs(t *testing.T) {
	base := fmt.Errorf("%w: x", ErrBoxUnavailable)
	err := WithNext(base, NextRetry)
	if !errors.Is(err, ErrBoxUnavailable) {
		t.Fatal("a tagged refusal must still be ErrBoxUnavailable")
	}
	if err.Error() != base.Error() {
		t.Fatalf("text changed: %q != %q", err.Error(), base.Error())
	}
	if errors.Unwrap(err) != base {
		t.Fatal("Unwrap must give the wrapped error")
	}
	if WithNext(nil, NextRetry) != nil || WithNextCommand(nil, "x") != nil {
		t.Fatal("a nil error stays nil")
	}
}

func TestNextOfSeccomp(t *testing.T) {
	wantNext(t, ErrSeccompOff, NextSeccompDoc, "")
	wantNext(t, fmt.Errorf("start: %w", ErrSeccompOff), NextSeccompDoc, "")
}

func TestNextOfLiveSessions(t *testing.T) {
	const sentence = "box ab-box-1 mounts a broker socket directory that is not its own and still runs 2 session(s); end them, then spawn again"
	old := fmt.Errorf("%w: "+sentence, ErrBoxUnavailable)
	err := error(liveSessions("ab-box-1", 2, "box %s mounts a broker socket directory that is not its own and still runs %d session(s); end them, then spawn again", "ab-box-1", 2))
	if err.Error() != old.Error() {
		t.Fatalf("text = %q, want the old sentence %q", err.Error(), old.Error())
	}
	wantNext(t, fmt.Errorf("spawn: %w", err), NextEndSessions, "")
	var le *LiveSessionsError
	if !errors.As(err, &le) || le.Box != "ab-box-1" || le.N != 2 {
		t.Fatalf("errors.As = %+v", le)
	}
	if errors.Unwrap(err) != ErrBoxUnavailable {
		t.Fatal("Unwrap must give ErrBoxUnavailable")
	}
}

func TestLiveSessionsErrorKeepsItsCause(t *testing.T) {
	cause := wsChanged("/w", "its recorded identities cannot be read")
	err := &LiveSessionsError{Box: "b", N: 1, cause: cause, Msg: "(box b still runs 1 session(s))"}
	if want := cause.Error() + " (box b still runs 1 session(s))"; err.Error() != want {
		t.Fatalf("text = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, ErrWorkspaceMountChanged) || !errors.Is(err, ErrBoxUnavailable) {
		t.Fatal("the cause's identities must stay visible")
	}
}

func TestNextOfCommand(t *testing.T) {
	err := WithNextCommand(fmt.Errorf("%w: disk", ErrBoxUnavailable), "culibox box setup -recreate -force")
	wantNext(t, err, NextCopy, "culibox box setup -recreate -force")
	if err.Error() != "containment unavailable: disk" {
		t.Fatalf("text = %q", err.Error())
	}
}

func TestNextOfNone(t *testing.T) {
	for _, err := range []error{nil, errors.New("x"), fmt.Errorf("%w: plain", ErrBoxUnavailable)} {
		if n, cmd, ok := NextOf(err); ok || n != "" || cmd != "" {
			t.Errorf("NextOf(%v) = %q, %q, %v; want none", err, n, cmd, ok)
		}
	}
}

// The outermost tag wins over the kind the error implies.
func TestNextOfOutermostTagWins(t *testing.T) {
	err := WithNext(liveSessions("b", 1, "x"), NextRetry)
	wantNext(t, err, NextRetry, "")
}
