//go:build upgrade

package upgradetest

import (
	"reflect"
	"strings"
	"testing"
)

// On macOS S1 and S2 skip before any serve starts, naming why (M229-B1):
// store init under the throwaway HOME waits on a "Keychain Not Found" dialog.
// Elsewhere they run.
func TestStoreScenariosSkipOnDarwin(t *testing.T) {
	why := storeScenarioSkip("darwin")
	for _, w := range []string{"SKIP", "macOS", "throwaway HOME", "Keychain Not Found", "store init"} {
		if !strings.Contains(why, w) {
			t.Errorf("darwin skip %q lacks %q", why, w)
		}
	}
	if why := storeScenarioSkip("linux"); why != "" {
		t.Errorf("linux skips: %q", why)
	}
}

func TestKeychainCleanupArgs(t *testing.T) {
	got := keychainCleanupArgs([]string{"a", "b", "a", ""})
	want := [][]string{
		{"delete-generic-password", "-s", "agent-box-store", "-a", "a"},
		{"delete-generic-password", "-s", "agent-box-store", "-a", "b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestDarwinSocketDirs(t *testing.T) {
	got := darwinSocketDirs([]string{"/tmp/abupX/h/r", "/tmp/abupX/h/r", ""}, 501)
	if len(got) != 1 || !strings.HasPrefix(got[0], "/tmp/agent-box-501-") {
		t.Fatalf("got %v", got)
	}
}
