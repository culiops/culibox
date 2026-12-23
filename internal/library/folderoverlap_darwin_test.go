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
	for _, c := range []struct{ folder, place, how string }{
		{nfc, nfd, "is"},
		{nfc, nfd + "/ws", "holds"},
		{nfc + "/bin", nfd, "is inside"},
	} {
		// Not overlapsWritable: it also says yes when it cannot tell.
		o, err := findOverlap(c.folder, []WritablePlace{{c.place, "workspace"}}, noAlias{}, foldPaths)
		if err != nil || o.how != c.how || o.unsure != "" {
			t.Errorf("findOverlap(%+q, %+q) = %+v, %v; want %q", c.folder, c.place, o, err, c.how)
		}
	}
}
