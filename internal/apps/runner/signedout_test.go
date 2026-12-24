package runner

import (
	"slices"
	"testing"
)

// SignedOutConnections reads back what signedOutReason wrote, also in the words
// of a run, which name the step first.
func TestSignedOutConnections(t *testing.T) {
	for _, conns := range [][]string{{"sandbox"}, {"a", "b c", `d"e`}} {
		for _, prefix := range []string{"", "step collect: "} {
			if got := SignedOutConnections(prefix + signedOutReason(conns...)); !slices.Equal(got, conns) {
				t.Errorf("%q: %q", conns, got)
			}
		}
	}
	for _, s := range []string{"", "the agent account is not signed in", `the AWS sign-in of connection has expired`,
		`the AWS sign-in of connection "a`} {
		if got := SignedOutConnections(s); got != nil {
			t.Errorf("%q: %q", s, got)
		}
	}
}
