package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/culiops/culibox/internal/secretstore"
)

// TestMain points TMPDIR at the resolved temp directory (#296). On macOS the
// default is under /var/folders, and /var is a symlink to /private/var: the
// product resolves paths, so a test comparing the path it made with the one the
// product reports would fail there for no product reason.
func TestMain(m *testing.M) {
	if os.Getenv(mainVar) != "" { // a child that is the program (runMain)
		os.Unsetenv(mainVar)
		main()
		os.Exit(0)
	}
	if real, err := filepath.EvalSymlinks(os.TempDir()); err == nil && real != os.TempDir() {
		os.Setenv("TMPDIR", real)
	}
	// No test reaches Sigstore or api.github.com (#356): the provenance check is a
	// stub that passes. A test that cares replaces it with stubProvenance.
	imageProvenance = func(context.Context, string, string) error { return nil }
	// culibox env replaces its process with the command. In the test process that
	// would end the run, and could end it as a pass.
	envExec = refuseExec
	// The real store runs at a low scrypt work factor (#450): scrypt at age's
	// default costs seconds per wrap, and the slowest init tests wrap several times.
	secretstore.SetWorkFactorForTest(10)
	os.Exit(m.Run())
}

// stubProvenance makes the provenance check return err and record every ref it was
// asked about; the pointer reads the refs. The previous stub comes back on cleanup.
func stubProvenance(t *testing.T, err error) *[]string {
	t.Helper()
	old := imageProvenance
	t.Cleanup(func() { imageProvenance = old })
	refs := new([]string)
	imageProvenance = func(_ context.Context, ref, _ string) error {
		*refs = append(*refs, ref)
		return err
	}
	return refs
}
