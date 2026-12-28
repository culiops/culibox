package bundle

import (
	"encoding/json"
	"os"
	"testing"
)

// The shipped app 1skill refuses, in Python, an edit of a skill that would run a command while it loads. It must
// refuse all that the Host's rule refuses: one list of texts, tested on both sides.
func TestTheAppsCommandSamples(t *testing.T) {
	raw, err := os.ReadFile("../apps/catalog/testdata/1skill_tests/command_samples.json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Names   []string `json:"names"`
		Samples []struct {
			Text    string `json:"text"`
			Refused string `json:"refused"`
		} `json:"samples"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Samples) < 90 {
		t.Fatalf("%d samples", len(list.Samples))
	}
	for _, s := range list.Samples {
		why := claudeInlineCommand([]byte(s.Text), list.Names)
		if s.Refused != "both" && s.Refused != "app" && s.Refused != "neither" {
			t.Fatalf("%+q: refused = %q", s.Text, s.Refused)
		}
		if got := why != ""; got != (s.Refused == "both") {
			t.Errorf("%+q: the Host's rule says %q, the list says %q", s.Text, why, s.Refused)
		}
	}
}
