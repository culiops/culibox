package toolstore

import (
	"strings"
	"testing"
)

// The script is handed to sh as one argument and its values by name. Nothing in
// it may be built from a value.
func TestUnpackScriptText(t *testing.T) {
	if !strings.HasPrefix(unpackScript, "set -eu\numask 022\n") {
		t.Errorf("the script begins %.40q", unpackScript)
	}
	for _, name := range []string{"DIR", "MAX_KB", "SHA256", "FORMAT", "STRIP", "EXCLUDE", "PROGRAM"} {
		if !strings.Contains(unpackScript, "CULIBOX_TOOL_"+name) {
			t.Errorf("the script does not read CULIBOX_TOOL_%s", name)
		}
	}
	for _, bad := range []string{"eval", "%!", "\r", "\x00"} {
		if strings.Contains(unpackScript, bad) {
			t.Errorf("the script holds %q", bad)
		}
	}
	// The fingerprint is checked before anything reads the file as an archive.
	if check, unpack := strings.Index(unpackScript, "sha256sum -c"), strings.Index(unpackScript, `unpack "$@"`); check < 0 || unpack < check {
		t.Errorf("sha256sum -c at %d, the unpack at %d", check, unpack)
	}
}
