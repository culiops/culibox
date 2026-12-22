package library

import (
	"os"
	"path/filepath"
	"testing"
)

// APFS takes the two Unicode forms of a name for one folder. No letters say so:
// only the identity on disk does.
func TestFolderOverlapUnicodeForms(t *testing.T) {
	base := folderBase(t)
	nfc := folderMkdir(t, base, "R\u00e9po")
	nfd := filepath.Join(base, "Re\u0301po")
	if _, err := os.Stat(nfd); err != nil {
		t.Skip("the volume tells the two forms apart: they are two folders")
	}
	for _, c := range []struct{ folder, place string }{
		{nfc, nfd},
		{nfc, nfd + "/ws"},
		{nfc + "/bin", nfd},
	} {
		if _, over := OverlapsWritable(c.folder, []WritablePlace{{c.place, "workspace"}}); !over {
			t.Errorf("OverlapsWritable(%+q, %+q) = false", c.folder, c.place)
		}
	}
}
