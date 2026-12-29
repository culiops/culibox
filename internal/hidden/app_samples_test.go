package hidden

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// The shipped app 1skill drops, in Python, the words In would refuse later: one list of what is unseen, tested on
// both sides.
func TestTheAppsSampleList(t *testing.T) {
	raw, err := os.ReadFile("../apps/catalog/testdata/1skill_tests/hidden_samples.json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Hidden     []string `json:"hidden"`
		Pictograph []string `json:"pictograph"`
		Samples    []struct {
			Text   string `json:"text"`
			Except string `json:"except"`
			Hidden bool   `json:"hidden"`
		} `json:"samples"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	set := func(ranges []string) map[rune]bool {
		out := map[rune]bool{}
		for _, pair := range ranges {
			lo, hi, ok := strings.Cut(pair, "-")
			a, errA := strconv.ParseUint(lo, 16, 32)
			b, errB := strconv.ParseUint(hi, 16, 32)
			if !ok || errA != nil || errB != nil {
				t.Fatalf("bad range %q", pair)
			}
			for r := rune(a); r <= rune(b); r++ {
				out[r] = true
			}
		}
		return out
	}
	unseen, pictograph := set(list.Hidden), set(list.Pictograph)
	wrong := 0
	for r := rune(0); r <= unicode.MaxRune && wrong < 10; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		if got := In(string(r), ""); got != unseen[r] {
			wrong++
			t.Errorf("U+%04X: In = %v, the list says %v", r, got, unseen[r])
		}
		if r >= utf8.RuneSelf && !unseen[r] {
			if got := !In(string(r)+"\ufe0f", ""); got != pictograph[r] {
				wrong++
				t.Errorf("U+%04X with U+FE0F: passes = %v, the list says %v", r, got, pictograph[r])
			}
		}
	}
	if len(list.Samples) < 20 {
		t.Fatalf("%d samples", len(list.Samples))
	}
	for _, s := range list.Samples {
		if got := In(s.Text, s.Except); got != s.Hidden {
			t.Errorf("In(%+q, %+q) = %v, want %v", s.Text, s.Except, got, s.Hidden)
		}
	}
}
