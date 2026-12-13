package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/secretstore"
)

// TestMain (main_test.go) lowers the scrypt work factor once (#450), so every
// real-store test in this package runs in milliseconds, not seconds. This pin
// fails if that call is lost, which would bring the slow suite back silently.
func TestStoresInThisSuiteUseALowWorkFactor(t *testing.T) {
	dir := t.TempDir()
	st := secretstore.Open(dir, secretstore.NewFakeKeeper(true), nil)
	if err := st.Init([]byte("correct horse battery"), "test"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "store", "identity.age"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 4 && f[0] == "->" && f[1] == "scrypt" {
			n, err := strconv.Atoi(f[3])
			if err != nil {
				t.Fatalf("bad logN %q", f[3])
			}
			if n > 12 {
				t.Fatalf("scrypt logN %d: the suite runs the store at age's default again", n)
			}
			return
		}
	}
	t.Fatal("no scrypt stanza in identity.age")
}
