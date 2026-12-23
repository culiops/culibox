package toolstore

import (
	"reflect"
	"strings"
	"testing"
)

// The script is handed to sh as one argument and its values by name. Nothing in
// it may be built from a value.
func TestUnpackScriptText(t *testing.T) {
	if !strings.HasPrefix(unpackScript, "set -eu\numask 022\n") {
		t.Errorf("the script begins %.40q", unpackScript)
	}
	for _, name := range []string{"DIR", "MAX_KB", "MAX_FILES", "SHA256", "FORMAT", "STRIP", "EXCLUDE", "PROGRAM"} {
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

// The script and Import are told the same limits, and say the same when one is
// passed.
func TestUnpackLimitsAreTheImports(t *testing.T) {
	lim := Limits{UnpackedBytes: 3 << 20, Files: 7}
	if got, want := unpackLimitEnv(lim), []string{"CULIBOX_TOOL_MAX_KB=3072", "CULIBOX_TOOL_MAX_FILES=7"}; !reflect.DeepEqual(got, want) {
		t.Errorf("unpackLimitEnv = %q, want %q", got, want)
	}
	for code, want := range map[int]*Refusal{
		0: nil, 1: nil, 137: nil,
		unpackTooBigExit:       {Code: CodeTooBigUnpacked, Limit: 3 << 20},
		unpackTooManyFilesExit: {Code: CodeTooManyFiles, Limit: 7},
	} {
		if got := unpackRefusal(code, lim); !reflect.DeepEqual(got, want) {
			t.Errorf("unpackRefusal(%d) = %+v, want %+v", code, got, want)
		}
	}
}
