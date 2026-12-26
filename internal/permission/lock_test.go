package permission

import "testing"

func TestPowerDigestIsLocked(t *testing.T) {
	// What an approval of 1cost rests on. Another value here means the same
	// power no longer has the name it was approved under.
	want := "34f831586dbe0d870354c6b034751f2311ec6d7ab42bdf1e80047677a450bc0b"
	p := Power{
		Format: ReadFormat,
		Hosts:  []string{"ce.us-east-1.amazonaws.com"},
		Targets: []Target{{
			Provider: ProviderAWS, Connection: "main", Account: "111122223333",
			Identity: "arn:aws:iam::111122223333:role/agentbox-read", NarrowedBy: PerTask,
			Actions: []string{"ce:GetCostAndUsage"},
		}},
	}
	if got := p.Digest(); got != want {
		t.Errorf("power digest = %s, want %s", got, want)
	}
}
