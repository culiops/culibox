package awsprobe

import (
	"os"
	"strings"
	"testing"
)

// NonStandard and HarmlessMinting are reviewed for the session gate, and
// AppRead leans on both, so a row added there for sessions gives the action to
// apps as well. These two files list what apps get that way; a change of either
// table, or of the catalog, that gives apps one more fails here.
func TestAppReadPinsWhatTheGateTablesLetThrough(t *testing.T) {
	var notReadNamed, credentialNamed []string
	for _, a := range Expand("*") {
		if AppRead(a) != nil {
			continue
		}
		if !isReadVerb(a) {
			notReadNamed = append(notReadNamed, a)
		}
		if screened(a) {
			credentialNamed = append(credentialNamed, a)
		}
	}
	for _, c := range []struct {
		file, what string
		got        []string
	}{
		{"testdata/appread-not-read-named.txt", "is not named like a read, and passes through a row of NonStandard", notReadNamed},
		{"testdata/appread-credential-named.txt", "is named like one that returns a credential, and passes through a row of HarmlessMinting", credentialNamed},
	} {
		raw, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		pinned := map[string]bool{}
		for _, a := range strings.Fields(string(raw)) {
			pinned[a] = true
		}
		for _, a := range c.got {
			if !pinned[a] {
				t.Errorf("AppRead now lets apps have %s, which %s. Decide: if it is a harmless read for an app with nothing else behind the check, add it to %s; if only a session may have it, add it to appReadRefused.", a, c.what, c.file)
			}
			delete(pinned, a)
		}
		for a := range pinned {
			t.Errorf("%s lists %s, which AppRead refuses or the catalog no longer has: remove the line", c.file, a)
		}
	}
}
