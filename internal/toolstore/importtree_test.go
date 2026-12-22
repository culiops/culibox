package toolstore

import (
	"archive/tar"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

// treeRel is where the tests import: the job folder NewTmp makes, and tree in it.
const treeRel = "tmp/job1/tree"

// importEntry is one entry of a test stream.
type importEntry struct {
	name string
	typ  byte
	body string
	link string
	mode int64
}

func dirEntry(name string) importEntry {
	return importEntry{name: name, typ: tar.TypeDir, mode: 0o755}
}
func fileEntry(name, body string) importEntry {
	return importEntry{name: name, typ: tar.TypeReg, body: body, mode: 0o644}
}
func linkEntry(name, to string) importEntry {
	return importEntry{name: name, typ: tar.TypeSymlink, link: to, mode: 0o777}
}

func importTar(t *testing.T, entries ...importEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Mode: e.mode, Size: int64(len(e.body))}
		if err := w.WriteHeader(h); err != nil {
			t.Fatalf("header %q: %v", e.name, err)
		}
		if _, err := io.WriteString(w, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// retypeEntry makes the first entry of a stream another type. tar.Writer refuses to
// write some of the types a hostile stream can hold.
func retypeEntry(stream []byte, typ byte) []byte {
	b := bytes.Clone(stream)
	b[156] = typ
	copy(b[148:156], "        ")
	sum := 0
	for _, c := range b[:512] {
		sum += int(c)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

// importRoot is a <data>/tools folder with one job folder and one stored version.
func importRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"tmp/job1", "store/amd64/x/1"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "store/amd64/x/1/keep"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

// importListing is every path below dir with its mode and, for a file or a link, what
// it holds.
func importListing(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		line := fi.Mode().String() + " " + rel
		switch {
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			line += " = " + string(b)
		case fi.Mode()&fs.ModeSymlink != 0:
			to, err := os.Readlink(p)
			if err != nil {
				return err
			}
			line = "link " + rel + " -> " + to
		}
		out = append(out, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func importSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func wantImportCode(t *testing.T, err error, code string) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a refusal %q", err, code)
	}
	if r.Code != code {
		t.Fatalf("code = %q (%v), want %q", r.Code, err, code)
	}
	return r
}

func TestImportHappy(t *testing.T) {
	root, dir := importRoot(t)
	stream := importTar(t,
		dirEntry("files/"),
		dirEntry("files/bin/"),
		importEntry{name: "files/bin/tofu", typ: tar.TypeReg, body: "program", mode: 0o755},
		importEntry{name: "files/bin/setuid", typ: tar.TypeReg, body: "s", mode: 0o6755},
		importEntry{name: "files/bin/others", typ: tar.TypeReg, body: "o", mode: 0o001},
		importEntry{name: "files/open", typ: tar.TypeReg, body: "w", mode: 0o1666},
		importEntry{name: "files/share/", typ: tar.TypeDir, mode: 0o7777},
		fileEntry("files/share/empty", ""),
		// A link may come before what it names, and may go through another link.
		linkEntry("files/share/run", "../tofu"),
		linkEntry("files/tofu", "bin/tofu"),
		linkEntry("files/current", "share"),
		linkEntry("files/deep", "current/run"),
	)
	// One byte per read, as a slow container could write.
	inv, err := Import(iotest.OneByteReader(bytes.NewReader(stream)), root, treeRel, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	want := Inventory{Files: []InventoryFile{
		{Path: "bin/others", Size: 1, SHA256: importSum("o"), Exec: true},
		{Path: "bin/setuid", Size: 1, SHA256: importSum("s"), Exec: true},
		{Path: "bin/tofu", Size: 7, SHA256: importSum("program"), Exec: true},
		{Path: "open", Size: 1, SHA256: importSum("w")},
		{Path: "share/empty", Size: 0, SHA256: importSum("")},
	}}
	if !reflect.DeepEqual(inv, want) {
		t.Errorf("inventory = %+v\nwant %+v", inv, want)
	}
	wantTree := []string{
		"drwx------ files",
		"drwx------ files/bin",
		"-r-x------ files/bin/others = o",
		"-r-x------ files/bin/setuid = s",
		"-r-x------ files/bin/tofu = program",
		"link files/current -> share",
		"link files/deep -> current/run",
		"-r-------- files/open = w",
		"drwx------ files/share",
		"-r-------- files/share/empty = ",
		"link files/share/run -> ../tofu",
		"link files/tofu -> bin/tofu",
	}
	if got := importListing(t, filepath.Join(dir, treeRel)); !reflect.DeepEqual(got, wantTree) {
		t.Errorf("tree:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantTree, "\n"))
	}
}

// refusedStream is one stream Import must refuse.
type refusedStream struct {
	name   string
	stream []byte
	code   string
	lim    func(*Limits)
	// kept is the Limit of a refusal for the names: the entries taken so far.
	kept int
}

func refusedStreams(t *testing.T) []refusedStream {
	top := dirEntry("files/")
	of := func(e ...importEntry) []byte { return importTar(t, append([]importEntry{top}, e...)...) }
	special := func(typ byte) []byte { return of(importEntry{name: "files/x", typ: typ, mode: 0o644}) }

	// tar.Writer keeps the GNU.sparse names for itself, and a record is not under
	// the header's sum, so the name is put right afterwards.
	var sparse bytes.Buffer
	w := tar.NewWriter(&sparse)
	if err := w.WriteHeader(&tar.Header{Name: "files/hole", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5, PAXRecords: map[string]string{
		"GNU.sparXe.major": "0", "GNU.sparXe.minor": "1", "GNU.sparXe.numblocks": "1",
		"GNU.sparXe.map": "0,5", "GNU.sparXe.size": "100",
	}}); err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "12345")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	var chain []importEntry
	chain = append(chain, fileEntry("files/l0", "x"))
	for i := 1; i <= 9; i++ {
		chain = append(chain, linkEntry(fmt.Sprintf("files/l%d", i), fmt.Sprintf("l%d", i-1)))
	}
	whole := of(fileEntry("files/a", "x"))
	// Zeros at the end of the last content, of its padding or of a header are not
	// the end of the stream.
	zeros := func(n int) importEntry { return fileEntry("files/a", "x"+strings.Repeat("\x00", n-1)) }
	cut := func(e importEntry, after int) []byte { return of(e, fileEntry("files/b", "missing"))[:1024+after] }
	noName := append(of()[:512], retypeEntry(importTar(t, zeros(1024)), tar.TypeGNULongName)[:512]...)
	noName = append(noName, make([]byte, 1024)...)
	emptyName := append(of()[:512], retypeEntry(importTar(t, fileEntry("files/a", "")), tar.TypeGNULongName)[:512]...)
	emptyName = append(emptyName, make([]byte, 512)...)
	tooLongName := retypeEntry(importTar(t, fileEntry("files/a", strings.Repeat("a", 2<<20))), tar.TypeGNULongName)
	full := importTar(t, top, fileEntry("files/a", strings.Repeat("x", 600)))

	return []refusedStream{
		{name: "absolute name", stream: of(fileEntry("/etc/x", "x")), code: CodeBadName},
		{name: "absolute name under files", stream: of(fileEntry("/files/x", "x")), code: CodeBadName},
		{name: "dot dot name", stream: of(fileEntry("../x", "x")), code: CodeBadName},
		{name: "dot dot after files", stream: of(fileEntry("files/../../x", "x")), code: CodeBadName},
		{name: "dot dot that comes back", stream: of(fileEntry("files/a/../x", "x")), code: CodeBadName},
		{name: "dot dot folder", stream: of(dirEntry("files/../")), code: CodeBadName},
		{name: "dot part", stream: of(fileEntry("files/./x", "x")), code: CodeBadName},
		{name: "empty part", stream: of(fileEntry("files//x", "x")), code: CodeBadName},
		{name: "outside files", stream: of(fileEntry("bin/x", "x")), code: CodeBadName},
		{name: "beginning like files", stream: of(fileEntry("files2/x", "x")), code: CodeBadName},
		{name: "files is a file", stream: importTar(t, fileEntry("files", "x")), code: CodeBadName},
		{name: "files is a link", stream: importTar(t, linkEntry("files", "../../store")), code: CodeBadName},
		{name: "absolute link", stream: of(linkEntry("files/l", "/etc/passwd")), code: CodeLinkOut},
		{name: "absolute link into the box's tool folder", stream: of(linkEntry("files/l", "/opt/culibox-tools/x/1/files/a")), code: CodeLinkOut},
		{name: "link out", stream: of(linkEntry("files/l", "../x")), code: CodeLinkOut},
		{name: "link out from a folder", stream: of(dirEntry("files/a/"), linkEntry("files/a/l", "../../../store")), code: CodeLinkOut},
		{name: "link out and back", stream: of(fileEntry("files/x", "x"), linkEntry("files/l", "../files/x")), code: CodeLinkOut},
		{name: "chain out", stream: of(linkEntry("files/a", "b"), linkEntry("files/b", "../../x")), code: CodeLinkOut},
		{name: "chain out through a folder link", stream: of(dirEntry("files/s/"), dirEntry("files/s/t/"),
			linkEntry("files/d", "s/t"), linkEntry("files/l", "d/../../../x")), code: CodeLinkOut},
		{name: "link to nothing", stream: of(linkEntry("files/l", "gone")), code: CodeLinkOut},
		{name: "link to another case", stream: of(fileEntry("files/readme", "x"), linkEntry("files/l", "README")), code: CodeLinkOut},
		{name: "link to itself", stream: of(linkEntry("files/l", "l")), code: CodeLinkOut},
		{name: "link circle", stream: of(linkEntry("files/a", "b"), linkEntry("files/b", "a")), code: CodeLinkOut},
		{name: "link below a file", stream: of(fileEntry("files/f", "x"), linkEntry("files/l", "f/.")), code: CodeLinkOut},
		{name: "link chain longer than os.Root follows", stream: of(chain...), code: CodeLinkOut},
		{name: "link with a newline", stream: of(linkEntry("files/l", "a\nb")), code: CodeBadName},
		{name: "file through a link", stream: of(dirEntry("files/d/"), linkEntry("files/l", "d"), fileEntry("files/l/x", "x")), code: CodeBadName},
		{name: "file through a link to the store", stream: of(linkEntry("files/l", "../../../../store"), fileEntry("files/l/x", "x")), code: CodeLinkOut},
		{name: "file below a file", stream: of(fileEntry("files/f", "x"), fileEntry("files/f/x", "x")), code: CodeBadName},
		{name: "folder over a link", stream: of(dirEntry("files/d/"), linkEntry("files/l", "d"), dirEntry("files/l/")), code: CodeBadName},
		{name: "hard link", stream: of(fileEntry("files/a", "x"), importEntry{name: "files/b", typ: tar.TypeLink, link: "files/a"}), code: CodeHardLink},
		{name: "hard link out", stream: of(importEntry{name: "files/b", typ: tar.TypeLink, link: "/etc/passwd"}), code: CodeHardLink},
		{name: "char device", stream: special(tar.TypeChar), code: CodeDevice},
		{name: "block device", stream: special(tar.TypeBlock), code: CodeDevice},
		{name: "fifo", stream: special(tar.TypeFifo), code: CodeDevice},
		{name: "contiguous file", stream: retypeEntry(importTar(t, fileEntry("files/x", "")), tar.TypeCont), code: CodeContainer},
		{name: "old sparse file", stream: retypeEntry(importTar(t, fileEntry("files/x", "")), tar.TypeGNUSparse), code: CodeContainer},
		{name: "sparse file", stream: bytes.ReplaceAll(sparse.Bytes(), []byte("sparXe"), []byte("sparse")), code: CodeContainer},
		{name: "unknown type", stream: retypeEntry(importTar(t, fileEntry("files/x", "")), 'Z'), code: CodeContainer},
		{name: "duplicate file", stream: of(fileEntry("files/a", "x"), fileEntry("files/a", "y")), code: CodeBadName},
		{name: "duplicate folder", stream: of(dirEntry("files/a/"), dirEntry("files/a/")), code: CodeBadName},
		{name: "duplicate files", stream: of(top), code: CodeBadName},
		{name: "file then link of one name", stream: of(fileEntry("files/a", "x"), linkEntry("files/a", "b")), code: CodeBadName},
		{name: "case clash of files", stream: of(fileEntry("files/A", "x"), fileEntry("files/a", "x")), code: CodeCaseClash},
		{name: "case clash of folders", stream: of(fileEntry("files/Lib/x", "x"), fileEntry("files/lib/y", "x")), code: CodeCaseClash},
		{name: "case clash of a link and a file", stream: of(fileEntry("files/a", "x"), linkEntry("files/A", "a")), code: CodeCaseClash},
		{name: "case clash beyond ASCII", stream: of(fileEntry("files/É", "x"), fileEntry("files/é", "x")), code: CodeCaseClash},
		{name: "case clash of one letter with two capitals", stream: of(fileEntry("files/\u212a", "x"), fileEntry("files/k", "x")), code: CodeCaseClash},
		{name: "newline in a name", stream: of(fileEntry("files/a\nb", "x")), code: CodeBadName},
		{name: "escape in a name", stream: of(fileEntry("files/a\x1b[2J", "x")), code: CodeBadName},
		{name: "backslash", stream: of(fileEntry(`files/a\b`, "x")), code: CodeBadName},
		{name: "name that is not UTF-8", stream: of(fileEntry("files/\xff", "x")), code: CodeBadName},
		{name: "right-to-left mark in a name", stream: of(fileEntry("files/a\u202egpj.sh", "x")), code: CodeBadName},
		{name: "letter of no width in a name", stream: of(fileEntry("files/a\u200bb", "x")), code: CodeBadName},
		{name: "line separator in a name", stream: of(fileEntry("files/a\u2028b", "x")), code: CodeBadName},
		{name: "paragraph separator in a folder", stream: of(dirEntry("files/a\u2029b/")), code: CodeBadName},
		{name: "right-to-left mark in a link", stream: of(linkEntry("files/l", "a\u202eb")), code: CodeBadName},
		{name: "line separator in a link", stream: of(linkEntry("files/l", "a\u2028b")), code: CodeBadName},
		{name: "too many files", stream: of(fileEntry("files/a", "x"), fileEntry("files/b", "x"), fileEntry("files/c", "x")),
			code: CodeTooManyFiles, lim: func(l *Limits) { l.Files = 2 }},
		{name: "too many folders", stream: of(dirEntry("files/a/"), dirEntry("files/b/"), dirEntry("files/c/")),
			code: CodeTooManyFiles, lim: func(l *Limits) { l.Files = 2 }},
		{name: "too many folders in one name", stream: of(fileEntry("files/a/b/c", "x")),
			code: CodeTooManyFiles, lim: func(l *Limits) { l.Files = 2 }},
		{name: "file names too long together", stream: of(fileEntry("files/aaaaaa", "x"), fileEntry("files/bbbbbb", "x")),
			code: CodeTooManyFiles, lim: func(l *Limits) { l.NameBytes = 11 }, kept: 1},
		{name: "folder names too long together", stream: of(dirEntry("files/aaaa/"), dirEntry("files/bbbb/")),
			code: CodeTooManyFiles, lim: func(l *Limits) { l.NameBytes = 7 }, kept: 1},
		{name: "link targets too long together", stream: of(fileEntry("files/a", "x"), linkEntry("files/b", "./././a")),
			code: CodeTooManyFiles, lim: func(l *Limits) { l.NameBytes = 8 }, kept: 1},
		{name: "too deep", stream: of(fileEntry("files/"+strings.Repeat("d/", 49)+"x", "x")), code: CodeBadName},
		{name: "too deep folder", stream: of(dirEntry("files/" + strings.Repeat("d/", 49))), code: CodeBadName},
		{name: "too long path", stream: of(fileEntry("files/"+strings.Repeat(strings.Repeat("d", 200)+"/", 5)+strings.Repeat("e", 20), "x")), code: CodeBadName},
		{name: "too long name", stream: of(fileEntry("files/"+strings.Repeat("d", 256), "x")), code: CodeBadName},
		{name: "one file too large", stream: of(fileEntry("files/a", "12345678901")), code: CodeTooBigUnpacked,
			lim: func(l *Limits) { l.UnpackedBytes = 10 }},
		{name: "files too large together", stream: of(fileEntry("files/a", "123456"), fileEntry("files/b", "123456")), code: CodeTooBigUnpacked,
			lim: func(l *Limits) { l.UnpackedBytes = 10 }},
		{name: "endless long names", stream: longNames(t, 48<<10), code: CodeTooBigUnpacked,
			lim: func(l *Limits) { l.UnpackedBytes, l.Files = 1, 1 }},
		{name: "nothing", stream: nil, code: CodeContainer},
		{name: "an empty archive", stream: make([]byte, 1024), code: CodeContainer},
		{name: "not a tar", stream: bytes.Repeat([]byte("no tar "), 200), code: CodeContainer},
		{name: "cut inside a file", stream: full[:512+512+100], code: CodeContainer},
		{name: "cut between two entries", stream: whole[:512+1024], code: CodeContainer},
		{name: "cut after a file that ends in zeros", stream: cut(zeros(2048), 2048), code: CodeContainer},
		{name: "cut after the padding of a file that ends in zeros", stream: cut(zeros(1500), 1536), code: CodeContainer},
		{name: "cut inside the padding", stream: cut(zeros(1500), 1510), code: CodeContainer},
		{name: "cut after an empty file", stream: cut(fileEntry("files/a", ""), 0), code: CodeContainer},
		{name: "cut inside the end mark", stream: of(zeros(2048))[:1024+2048+512], code: CodeContainer},
		{name: "cut after the long name of an entry that is missing", stream: noName, code: CodeContainer},
		{name: "cut inside the end mark after an empty long name", stream: emptyName, code: CodeContainer},
		{name: "a name longer than archive/tar reads", stream: tooLongName, code: CodeContainer},
		{name: "something after the end", stream: append(bytes.Clone(whole), "more"...), code: CodeContainer},
		{name: "a second archive after the end", stream: append(bytes.Clone(whole), whole...), code: CodeContainer},
	}
}

// longNames is n bytes and more of GNU long-name records for one entry that never
// comes: archive/tar reads them all inside one Next.
func longNames(t *testing.T, n int) []byte {
	one := retypeEntry(importTar(t, importEntry{name: "files/x", typ: tar.TypeReg, body: strings.Repeat("a", 512)}), tar.TypeGNULongName)[:1024]
	return bytes.Repeat(one, n/len(one)+1)
}

func TestImportRefuses(t *testing.T) {
	for _, c := range refusedStreams(t) {
		t.Run(c.name, func(t *testing.T) {
			root, dir := importRoot(t)
			lim := DefaultLimits()
			if c.lim != nil {
				c.lim(&lim)
			}
			inv, err := Import(bytes.NewReader(c.stream), root, treeRel, lim)
			r := wantImportCode(t, err, c.code)
			switch c.code {
			case CodeTooManyFiles:
				if r.Limit != int64(cmp.Or(c.kept, lim.Files)) {
					t.Errorf("Limit = %d", r.Limit)
				}
			case CodeTooBigUnpacked:
				if r.Limit != lim.UnpackedBytes {
					t.Errorf("Limit = %d", r.Limit)
				}
			}
			if strings.ContainsAny(r.Detail, "\n\x1b\u202e\u2028") {
				t.Errorf("the detail holds a raw control character: %q", r.Detail)
			}
			if inv.Files != nil {
				t.Errorf("an inventory came with a refusal: %+v", inv)
			}
			if _, err := os.Lstat(filepath.Join(dir, treeRel)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the tree is still there: %v", err)
			}
		})
	}
}

// Whatever a refusal happened at, the job folder is as it was and no stored
// version changed.
func TestImportFailureLeavesNothing(t *testing.T) {
	for _, c := range refusedStreams(t) {
		t.Run(c.name, func(t *testing.T) {
			root, dir := importRoot(t)
			before := importListing(t, dir)
			lim := DefaultLimits()
			if c.lim != nil {
				c.lim(&lim)
			}
			if _, err := Import(bytes.NewReader(c.stream), root, treeRel, lim); err == nil {
				t.Fatal("accepted")
			}
			if after := importListing(t, dir); !reflect.DeepEqual(after, before) {
				t.Errorf("left behind:\n%s", strings.Join(after, "\n"))
			}
		})
	}
	t.Run("a read that fails", func(t *testing.T) {
		root, dir := importRoot(t)
		before := importListing(t, dir)
		broken := errors.New("the pipe broke")
		stream := importTar(t, dirEntry("files/"), fileEntry("files/a", "x"))
		_, err := Import(io.MultiReader(bytes.NewReader(stream[:1024]), iotest.ErrReader(broken)), root, treeRel, DefaultLimits())
		if !errors.Is(err, broken) {
			t.Errorf("err = %v", err)
		}
		if after := importListing(t, dir); !reflect.DeepEqual(after, before) {
			t.Errorf("left behind:\n%s", strings.Join(after, "\n"))
		}
	})
}

// A tree that was there before is not this import's to write into or to remove.
func TestImportLeavesAnOlderTreeAlone(t *testing.T) {
	root, dir := importRoot(t)
	if err := os.MkdirAll(filepath.Join(dir, treeRel, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := importListing(t, dir)
	if _, err := Import(bytes.NewReader(importTar(t, dirEntry("files/"))), root, treeRel, DefaultLimits()); err == nil {
		t.Fatal("imported over an older tree")
	}
	if after := importListing(t, dir); !reflect.DeepEqual(after, before) {
		t.Errorf("changed:\n%s", strings.Join(after, "\n"))
	}
}

// archive/tar gives a name or a link's text out of a PAX header as a piece of the
// whole header, which can be 1 MB of anything. Nothing the import keeps may hold
// on to it: the bound on the names would not count it.
func TestImportKeepsNoPAXHeader(t *testing.T) {
	const files, junk = 100, 256 << 10
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	pad := map[string]string{"CULIBOX.junk": strings.Repeat("j", junk)}
	for i := range files {
		// Text outside ASCII goes into the PAX header: the file's name, and of the
		// link only its target.
		for _, h := range []*tar.Header{
			{Name: fmt.Sprintf("files/\u00e9%d", i), Typeflag: tar.TypeReg, Mode: 0o644, PAXRecords: pad},
			{Name: fmt.Sprintf("files/l%d", i), Linkname: fmt.Sprintf("\u00e9%d", i), Typeflag: tar.TypeSymlink, Mode: 0o777, PAXRecords: pad},
		} {
			if err := w.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	liveHeap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}

	root, _ := importRoot(t)
	// read and not Import: the links are gone once Import returns.
	im := &treeImport{root: root, base: "tmp/job1", lim: DefaultLimits(), top: &importNode{kind: importDir}}
	stream := bytes.NewReader(buf.Bytes())
	before := liveHeap()
	if err := im.read(stream); err != nil {
		t.Fatal(err)
	}
	// The headers together are 50 MB; what is kept of 200 short names is far
	// below the margin.
	if grew := liveHeap() - before; grew > 5<<20 {
		t.Errorf("the import keeps %d bytes", grew)
	}
	runtime.KeepAlive(im)
	runtime.KeepAlive(stream)
}

// What stands exactly at a limit is still a tool.
func TestImportAtTheLimits(t *testing.T) {
	deep := "files/" + strings.Repeat("d/", 48) + "x"
	long := strings.Repeat(strings.Repeat("d", 200)+"/", 5) + strings.Repeat("e", 19)
	for name, c := range map[string]struct {
		entries []importEntry
		lim     func(*Limits)
	}{
		"depth": {entries: []importEntry{fileEntry(deep, "x")}},
		"path":  {entries: []importEntry{fileEntry("files/"+long, "x")}},
		"files": {entries: []importEntry{dirEntry("files/"), fileEntry("files/a", "x"), linkEntry("files/b", "a")}, lim: func(l *Limits) { l.Files = 2 }},
		"bytes": {entries: []importEntry{fileEntry("files/a", "12345"), fileEntry("files/b", "12345")}, lim: func(l *Limits) { l.UnpackedBytes = 10 }},
		"names": {entries: []importEntry{fileEntry("files/aaaaaa", "x"), linkEntry("files/b", "aaaaaa")}, lim: func(l *Limits) { l.NameBytes = 13 }},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := importRoot(t)
			lim := DefaultLimits()
			if c.lim != nil {
				c.lim(&lim)
			}
			if _, err := Import(bytes.NewReader(importTar(t, c.entries...)), root, treeRel, lim); err != nil {
				t.Error(err)
			}
		})
	}
}

// The link text is judged when an entry is read. The second look follows the
// links through the tree itself, so it must hold without the first.
func TestImportLinkWalkStandsAlone(t *testing.T) {
	top := &importNode{kind: importDir}
	im := &treeImport{lim: DefaultLimits(), top: top}
	node := func(parent *importNode, name string, kind importKind, target string) *importNode {
		n, err := im.add(parent, name, kind)
		if err != nil {
			t.Fatal(err)
		}
		n.target = target
		return n
	}
	a := node(top, "a", importDir, "")
	node(a, "b", importDir, "")
	node(top, "d", importLink, "a/b")
	in := node(top, "in", importLink, "d/..")
	out := node(top, "out", importLink, "d/../../..")
	if err := im.follow(in, 0); err != nil || in.end != a {
		t.Errorf("a link that climbs back inside: end %+v, %v", in.end, err)
	}
	wantImportCode(t, im.follow(out, 0), CodeLinkOut)
}

func TestSplitToolPath(t *testing.T) {
	for _, p := range []string{"", "/", "/a", "a/", "a//b", ".", "..", "a/..", "a/./b", "a\x00b", "a\nb", "a\x7fb", "a\u0085b", "a\u202eb", "a\u200db", "a\ufeffb", "a\u2028b", "a\u2029b", `a\b`, "a\xffb", strings.Repeat("a", 256)} {
		if parts, err := splitToolPath(p); err == nil {
			t.Errorf("splitToolPath(%q) = %q", p, parts)
		} else {
			wantImportCode(t, err, CodeBadName)
		}
	}
	for p, want := range map[string][]string{
		"a": {"a"}, "a/b c/é": {"a", "b c", "é"}, ".hidden/...": {".hidden", "..."}, "-rf": {"-rf"},
	} {
		if got, err := splitToolPath(p); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("splitToolPath(%q) = %q, %v", p, got, err)
		}
	}
}

// importedTool is a tree MakeBin can work on.
func importedTool(t *testing.T) (*os.Root, string) {
	t.Helper()
	root, dir := importRoot(t)
	_, err := Import(bytes.NewReader(importTar(t,
		dirEntry("files/"),
		importEntry{name: "files/pkg/tofu", typ: tar.TypeReg, body: "program", mode: 0o755},
		importEntry{name: "files/helper", typ: tar.TypeReg, body: "helper", mode: 0o755},
		fileEntry("files/README", "text"),
		linkEntry("files/latest", "pkg/tofu"),
		linkEntry("files/docs", "README"),
	)), root, treeRel, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(dir, treeRel)
}

func TestMakeBin(t *testing.T) {
	root, tree := importedTool(t)
	err := MakeBin(root, treeRel, "", "", []Program{{Name: "tofu", Path: "pkg/tofu"}, {Name: "tofu-latest", Path: "latest"}}, WrapperNone)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"link tofu -> ../files/pkg/tofu", "link tofu-latest -> ../files/latest"}
	if got := importListing(t, filepath.Join(tree, "bin")); !reflect.DeepEqual(got, want) {
		t.Errorf("bin = %q, want %q", got, want)
	}
	if b, err := os.ReadFile(filepath.Join(tree, "bin/tofu-latest")); err != nil || string(b) != "program" {
		t.Errorf("the program behind bin/tofu-latest = %q, %v", b, err)
	}
}

func TestMakeBinRefuses(t *testing.T) {
	good := Program{Name: "tofu", Path: "pkg/tofu"}
	for name, c := range map[string]struct {
		programs []Program
		code     string
	}{
		"none":                       {nil, CodeNoProgram},
		"missing":                    {[]Program{{"x", "gone"}}, CodeNoProgram},
		"not executable":             {[]Program{{"x", "README"}}, CodeNoProgram},
		"link to a plain file":       {[]Program{{"x", "docs"}}, CodeNoProgram},
		"a folder":                   {[]Program{{"x", "pkg"}}, CodeNoProgram},
		"below a file":               {[]Program{{"x", "helper/x"}}, CodeNoProgram},
		"a link out":                 {[]Program{{"x", "planted"}}, CodeNoProgram},
		"a link to its own tree":     {[]Program{{"x", "around"}}, CodeNoProgram},
		"second one missing":         {[]Program{good, {"x", "gone"}}, CodeNoProgram},
		"path that climbs":           {[]Program{{"x", "../outside"}}, CodeBadName},
		"absolute path":              {[]Program{{"x", "/bin/sh"}}, CodeBadName},
		"empty path":                 {[]Program{{"x", ""}}, CodeBadName},
		"path with a newline":        {[]Program{{"x", "a\nb"}}, CodeBadName},
		"path right to left":         {[]Program{{"x", "a\u202eb"}}, CodeBadName},
		"path with a line separator": {[]Program{{"x", "a\u2028b"}}, CodeBadName},
		"missing, with a quote":      {[]Program{{"x", `go"ne`}}, CodeNoProgram},
		"empty name":                 {[]Program{{"", "helper"}}, CodeBadName},
		"name with a folder":         {[]Program{{"../x", "helper"}}, CodeBadName},
		"name with a colon":          {[]Program{{"a:b", "helper"}}, CodeBadName},
		"name with a dash first":     {[]Program{{"-x", "helper"}}, CodeBadName},
		"name with a dot first":      {[]Program{{".x", "helper"}}, CodeBadName},
		"name with a newline":        {[]Program{{"x\n", "helper"}}, CodeBadName},
		"name of 65 letters":         {[]Program{{strings.Repeat("a", 65), "helper"}}, CodeBadName},
		"one name twice":             {[]Program{good, {"tofu", "helper"}}, CodeBadName},
		"names that differ in A,a":   {[]Program{good, {"Tofu", "helper"}}, CodeCaseClash},
	} {
		t.Run(name, func(t *testing.T) {
			root, tree := importedTool(t)
			// No import leaves such links; MakeBin must not lean on that.
			outside := filepath.Join(filepath.Dir(tree), "outside")
			if err := os.WriteFile(outside, []byte("x"), 0o700); err != nil {
				t.Fatal(err)
			}
			for link, to := range map[string]string{"planted": "../../outside", "around": "../files/helper"} {
				if err := os.Symlink(to, filepath.Join(tree, "files", link)); err != nil {
					t.Fatal(err)
				}
			}
			got := wantImportCode(t, MakeBin(root, treeRel, "", "", c.programs, WrapperNone), c.code)
			if strings.ContainsAny(got.Detail, "\n\u202e\u2028") || strings.Contains(got.Detail, `go"ne`) {
				t.Errorf("the detail holds raw text: %s", got.Detail)
			}
			if _, err := os.Lstat(filepath.Join(tree, "bin")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a bin folder was made: %v", err)
			}
		})
	}
}

// A wrapper is a template in this package. A code without one must not fall back
// to a plain link: the tool would run without what the wrapper sets.
func TestMakeBinUnknownWrapper(t *testing.T) {
	root, tree := importedTool(t)
	if err := MakeBin(root, treeRel, "tofu", "1.0.0", []Program{{"tofu", "pkg/tofu"}}, "nosuch"); err == nil {
		t.Fatal("an unknown wrapper was accepted")
	}
	if _, err := os.Lstat(filepath.Join(tree, "bin")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a bin folder was made: %v", err)
	}
}

// The programs of a fake google-cloud-sdk, each of which prints what it was
// started with.
func gcloudTree(t *testing.T) (*os.Root, string, []Program) {
	t.Helper()
	root, dir := importRoot(t)
	entries := []importEntry{dirEntry("files/"), dirEntry("files/bin/")}
	var programs []Program
	for _, name := range []string{"gcloud", "gsutil", "bq"} {
		body := "#!/bin/sh\necho ran=" + name + ` python="$CLOUDSDK_PYTHON" config="$CLOUDSDK_CONFIG"` +
			` reporting="$CLOUDSDK_CORE_DISABLE_USAGE_REPORTING" updates="$CLOUDSDK_COMPONENT_MANAGER_DISABLE_UPDATE_CHECK"` +
			` pycache="$PYTHONPYCACHEPREFIX"` + "\n" + `for a do echo "arg=$a"; done` + "\n"
		entries = append(entries, importEntry{name: "files/bin/" + name, typ: tar.TypeReg, body: body, mode: 0o755})
		programs = append(programs, Program{Name: name, Path: "bin/" + name})
	}
	if _, err := Import(bytes.NewReader(importTar(t, entries...)), root, treeRel, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(dir, treeRel), programs
}

func TestShippedGcloudWrapper(t *testing.T) {
	root, tree, programs := gcloudTree(t)
	if err := MakeBin(root, treeRel, "gcloud", "595.0.0", programs, WrapperGcloud); err != nil {
		t.Fatal(err)
	}
	const lines = `#!/bin/sh
export CLOUDSDK_PYTHON=/usr/bin/python3
export CLOUDSDK_CONFIG="${CLOUDSDK_CONFIG:-$HOME/.config/gcloud}"
export CLOUDSDK_CORE_DISABLE_USAGE_REPORTING=true
export CLOUDSDK_COMPONENT_MANAGER_DISABLE_UPDATE_CHECK=true
export PYTHONPYCACHEPREFIX="$HOME/.cache/culibox-tools/pycache"
`
	for _, p := range programs {
		at := filepath.Join(tree, "bin", p.Name)
		fi, err := os.Lstat(at)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o500 {
			t.Errorf("bin/%s: mode %v, want a file of 0500", p.Name, fi.Mode())
		}
		b, err := os.ReadFile(at)
		if err != nil {
			t.Fatal(err)
		}
		want := lines + "exec '/opt/culibox-tools/gcloud/595.0.0/files/bin/" + p.Name + `' "$@"` + "\n"
		if string(b) != want {
			t.Errorf("bin/%s =\n%s\nwant\n%s", p.Name, b, want)
		}

		// Run it, with the box's path to the version pointed at this tree.
		script := strings.Replace(string(b), "/opt/culibox-tools/gcloud/595.0.0", tree, 1)
		for _, c := range []struct{ preset, config string }{{"", "/nohome/.config/gcloud"}, {"/own/config", "/own/config"}} {
			cmd := exec.Command("sh", "-c", script, "sh", "a b", "$HOME", "")
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nohome", "CLOUDSDK_PYTHON=/elsewhere/python"}
			if c.preset != "" {
				cmd.Env = append(cmd.Env, "CLOUDSDK_CONFIG="+c.preset)
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("bin/%s: %v\n%s", p.Name, err, out)
			}
			want := "ran=" + p.Name + " python=/usr/bin/python3 config=" + c.config +
				" reporting=true updates=true pycache=/nohome/.cache/culibox-tools/pycache\narg=a b\narg=$HOME\narg=\n"
			if string(out) != want {
				t.Errorf("bin/%s printed\n%s\nwant\n%s", p.Name, out, want)
			}
		}
	}
}

// The path of a program is text in a shell script, so a quote in it must stay
// text.
func TestShippedGcloudWrapperQuotesThePath(t *testing.T) {
	root, dir := importRoot(t)
	const name = `it's $(id)/bin/x` // also in a folder of the archive
	if _, err := Import(bytes.NewReader(importTar(t, importEntry{name: "files/" + name, typ: tar.TypeReg, body: "#!/bin/sh\necho ran\n", mode: 0o755})), root, treeRel, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if err := MakeBin(root, treeRel, "gcloud", "1", []Program{{"x", name}}, WrapperGcloud); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, treeRel, "bin/x"))
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(string(b), "/opt/culibox-tools/gcloud/1", filepath.Join(dir, treeRel), 1)
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nohome"}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ran\n" {
		t.Errorf("the wrapper printed %q, %v", out, err)
	}
}

// The entry and the version id are part of the path the wrapper starts.
func TestMakeBinWrapperNeedsItsVersion(t *testing.T) {
	for name, at := range map[string]struct{ entry, vid string }{
		"no entry":               {"", "1"},
		"no version":             {"gcloud", ""},
		"an entry that climbs":   {"..", "1"},
		"a version with a quote": {"gcloud", "1'"},
	} {
		root, tree, programs := gcloudTree(t)
		if err := MakeBin(root, treeRel, at.entry, at.vid, programs, WrapperGcloud); err == nil {
			t.Errorf("%s: a wrapper was made", name)
		}
		if _, err := os.Lstat(filepath.Join(tree, "bin")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: a bin folder was made: %v", name, err)
		}
	}
}

// What Import and MakeBin leave is what the store takes, and a program still
// starts from where the version lies in the end.
func TestImportedToolIsPlaced(t *testing.T) {
	s, dir := openStore(t)
	tmp, err := s.NewTmp("job1")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rel := tmp + "/tree"
	stream := importTar(t, dirEntry("files/"), importEntry{name: "files/pkg/tofu", typ: tar.TypeReg, body: "program", mode: 0o755}, linkEntry("files/tofu", "pkg/tofu"))
	if _, err := Import(bytes.NewReader(stream), root, rel, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if err := MakeBin(root, rel, "", "", []Program{{"tofu", "tofu"}}, WrapperNone); err != nil {
		t.Fatal(err)
	}
	if err := s.Place("amd64", "opentofu", "1.0.0", rel, Record{}); err != nil {
		t.Fatal(err)
	}
	if b, err := root.ReadFile("store/amd64/opentofu/1.0.0/bin/tofu"); err != nil || string(b) != "program" {
		t.Errorf("bin/tofu = %q, %v", b, err)
	}
}

// os.Root follows eight links. A chain Import lets through must open everywhere in
// CuliBox, so the two agree on the number.
func TestImportLongestLinkChain(t *testing.T) {
	root, _ := importRoot(t)
	entries := []importEntry{{name: "files/l0", typ: tar.TypeReg, body: "program", mode: 0o755}}
	for i := 1; i <= 8; i++ {
		entries = append(entries, linkEntry(fmt.Sprintf("files/l%d", i), fmt.Sprintf("l%d", i-1)))
	}
	if _, err := Import(bytes.NewReader(importTar(t, entries...)), root, treeRel, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if err := MakeBin(root, treeRel, "", "", []Program{{"x", "l8"}}, WrapperNone); err != nil {
		t.Error(err)
	}
}

// readHook calls do once, when the reader is asked for more than first.
type readHook struct {
	first, rest io.Reader
	do          func()
}

func (h *readHook) Read(p []byte) (int, error) {
	if n, err := h.first.Read(p); err != io.EOF {
		return n, err
	}
	if h.do != nil {
		h.do()
		h.do = nil
	}
	return h.rest.Read(p)
}

// A file error of the disk reaches the log too, so it names no entry in its raw
// form.
func TestImportDiskErrorsHoldNoRawName(t *testing.T) {
	for name, e := range map[string]importEntry{
		"file":   fileEntry(`files/a"b`, "x"),
		"folder": dirEntry(`files/a"b/`),
		"link":   linkEntry(`files/a"b`, "."),
	} {
		t.Run(name, func(t *testing.T) {
			root, dir := importRoot(t)
			stream := importTar(t, dirEntry("files/"), e)
			// Something else makes the name first.
			hook := func() {
				if err := os.Mkdir(filepath.Join(dir, treeRel, "files", `a"b`), 0o700); err != nil {
					t.Error(err)
				}
			}
			_, err := Import(&readHook{first: bytes.NewReader(stream[:512]), rest: bytes.NewReader(stream[512:]), do: hook}, root, treeRel, DefaultLimits())
			if !errors.Is(err, fs.ErrExist) {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(err.Error(), `a"b`) {
				t.Errorf("the error holds the raw name: %v", err)
			}
		})
	}
}
