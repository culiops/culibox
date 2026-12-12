package box

import "testing"

// #441: the codes that mean the probe never made its attempt. The two sides of
// the line are pinned: EAI_AGAIN is what a blocked DNS normally answers, and the
// others are what a closed or filtered network answers.
func TestProbeNoAttemptCodes(t *testing.T) {
	for _, c := range []string{"EADDRNOTAVAIL", "EADDRINUSE", "ENOBUFS", "ENOMEM", "EMFILE", "ENFILE", "EAGAIN", "EAI_MEMORY"} {
		if !ProbeNoAttempt(c) {
			t.Errorf("%s must mean the probe never tried", c)
		}
	}
	for _, c := range []string{"EAI_AGAIN", "ETIMEDOUT", "ENETUNREACH", "EHOSTUNREACH", "ECONNREFUSED", "ENOTFOUND", "EUNKNOWN", "", "undefined", "eagain"} {
		if ProbeNoAttempt(c) {
			t.Errorf("%s is a real answer, not a missing attempt", c)
		}
	}
	if len(ProbeNoAttemptCodes()) != 8 {
		t.Errorf("ProbeNoAttemptCodes = %v", ProbeNoAttemptCodes())
	}
}
