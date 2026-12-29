package bundle

import (
	"encoding/json"
	"fmt"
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

// LoadCommand is read before CuliBox writes a skill. Over the same list it refuses all that the app refuses, what the
// Host's rule says with the names included though it takes none, and nothing for what no one takes for a command.
func TestLoadCommandOverTheAppsSamples(t *testing.T) {
	raw, err := os.ReadFile("../apps/catalog/testdata/1skill_tests/command_samples.json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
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
		why := LoadCommand([]byte(s.Text))
		if (why != "") != (s.Refused != "neither") {
			t.Errorf("%+q: %q, the list says %q", s.Text, why, s.Refused)
		}
	}
}

func TestLoadCommand(t *testing.T) {
	for text, want := range map[string]string{
		"Ask first.\n":                      "",
		"Run `make $TARGET` in $HOME.\n":    "",
		"```sh\necho \"${name}\" $1\n```\n": "",
		"Run !`date`\n":                     HostActsInline,
		"x$]!`y`\n":                         HostActsInline,      // as written, which the wider readings do not say
		" ```a${x_y}~~~":                    HostActsPlaceholder, // only with "~~~" left as it is
		"``${CLAUDE_X}``~$what\n":           HostActsPlaceholder, // only with the session value gone
		"~${CLAUDE_X}~~$0":                  HostActsPlaceholder, // that, and "~~~" read as "```"
		"Run !$what`x`\n":                   HostActsPlaceholder, // a name a header may declare
		"Run !${x_y}`x`\n":                  HostActsPlaceholder, // a session value of another agent
		"~~~$ARGUMENTS\nls\n~~~\n":          HostActsPlaceholder, // the value may be "!"
		"~~~~$ARGUMENTS `x`\n":              HostActsPlaceholder, // a longer fence, the whole run of it
		"Say $$$$a.\n":                      HostActsPlaceholder,
		"Say $$$a.\n":                       "",
		"Read\x00 it.\n":                    HostActsPlaceholder,
		"Read\ufffe it.\n":                  HostActsPlaceholder,
		"Read\uffff it.\n":                  HostActsPlaceholder,
		// Names between the characters of a tilde fence: values of nothing close it up.
		"~$1~~$0\nls\n~~~\n":  HostActsPlaceholder,
		"~~$x~$0\nls\n~~~\n":  HostActsPlaceholder,
		"~~$1~ $0\n":          HostActsPlaceholder,
		"~$a_b~~$ARGUMENTS\n": HostActsPlaceholder,
		"~~${a_x}~${b_y}\n":   HostActsPlaceholder,
		"~~$1 $0\n":           "",                  // two tildes are no fence
		"~$a~~":               HostActsPlaceholder, // the names inside a run stay where backquotes pair
		// user_config's values go with each prefix's.
		"``${a_x}${user_config.b}``. $n\n": HostActsPlaceholder,
		// Only with one prefix's values gone and the other's left.
		"``${a_x}``. ${b_y}x\n": HostActsPlaceholder,
	} {
		if got := LoadCommand([]byte(text)); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// Each prefix of the session values is a reading of its own; a text with more of them than are followed is refused.
func TestLoadCommandPrefixes(t *testing.T) {
	text := "${user_config.a} ${CLAUDE_SKILL_DIR}/x"
	for i := range loadPrefixesMax - 2 {
		text += fmt.Sprintf(" ${p%d_x}", i)
	}
	text += " ${p0_y}\n" // a prefix again is no new one
	if got := LoadCommand([]byte(text)); got != "" {
		t.Errorf("%d prefixes: %q", loadPrefixesMax, got)
	}
	if got := LoadCommand([]byte(text + "${q_x}\n")); got != HostActsPlaceholder {
		t.Errorf("%d prefixes: %q", loadPrefixesMax+1, got)
	}
}
