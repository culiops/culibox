package handback

import (
	"encoding/binary"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// pad extends b with zeros to n bytes, like the rest of a real file head.
func pad(b []byte, n int) []byte {
	if len(b) >= n {
		return b
	}
	return append(b, make([]byte, n-len(b))...)
}

func elfHead(order binary.ByteOrder, etype uint16) []byte {
	h := make([]byte, 64)
	copy(h, "\x7fELF")
	h[4] = 2 // 64-bit
	if order == binary.LittleEndian {
		h[5] = 1
	} else {
		h[5] = 2
	}
	h[6] = 1
	order.PutUint16(h[16:], etype)
	return h
}

// elfIdent sets the e_ident bytes at the given offsets of h to v.
func elfIdent(h []byte, v byte, at ...int) []byte {
	for _, i := range at {
		h[i] = v
	}
	return h
}

func machoHead(magicLE bool, magic, ftype uint32) []byte {
	h := make([]byte, 32)
	if magicLE {
		binary.LittleEndian.PutUint32(h, magic)
		binary.LittleEndian.PutUint32(h[12:], ftype)
	} else {
		binary.BigEndian.PutUint32(h, magic)
		binary.BigEndian.PutUint32(h[12:], ftype)
	}
	return h
}

// swappedMachoHead writes the magic as the constant reads (big-endian), which
// puts cf fa ed fe on disk, and the rest little-endian: a real LE Mach-O.
func swappedMachoHead(magic, ftype uint32) []byte {
	h := make([]byte, 32)
	binary.BigEndian.PutUint32(h, magic)
	binary.LittleEndian.PutUint32(h[12:], ftype)
	return h
}

func fatHead(magic, second uint32) []byte {
	h := make([]byte, 64)
	binary.BigEndian.PutUint32(h, magic)
	binary.BigEndian.PutUint32(h[4:], second)
	return h
}

func peHead(lfanew uint32, withSig bool) []byte {
	h := make([]byte, 0x100)
	copy(h, "MZ")
	binary.LittleEndian.PutUint32(h[0x3c:], lfanew)
	if withSig {
		copy(h[lfanew:], "PE\x00\x00")
	}
	return h
}

func tarHead() []byte {
	h := make([]byte, 512)
	copy(h[257:], "ustar")
	return h
}

func TestClassify(t *testing.T) {
	le, be := binary.LittleEndian, binary.BigEndian
	const (
		mm = ClassMismatch
		ex = ClassExecutable
		sc = ClassScript
		ar = ClassArchive
		si = ClassSetID

		noShebang = "exec bit and no #! line: a shell runs it as a script"
	)
	tests := []struct {
		name       string
		file       string
		mode       fs.FileMode
		head       []byte
		want       []Class
		detailHas  string // substring; "" skips
		detailWant string // exact; "" skips
	}{
		{name: "ELF ET_EXEC", file: "a.out", mode: 0o755, head: elfHead(le, 2), want: []Class{ex}, detailHas: "ELF"},
		{name: "ELF ET_DYN", file: "a.out", mode: 0o755, head: elfHead(le, 3), want: []Class{ex}, detailWant: "ELF shared object"},
		{name: "ELF ET_REL", file: "a.out", mode: 0o644, head: elfHead(le, 1), want: []Class{ex}, detailHas: "ELF"},
		{name: "ELF big-endian", file: "a.out", mode: 0o644, head: elfHead(be, 2), want: []Class{ex}, detailHas: "ELF"},
		{name: "ELF ET_CORE is not flagged", file: "core", mode: 0o644, head: elfHead(le, 4), want: nil},
		// Linux reads e_type in its own byte order and none of e_ident after the
		// magic (measured: a copy of echo runs with any value in bytes 4 to 15), so
		// neither does the flag.
		{name: "ELF byte-order byte 0", file: "a.out", mode: 0o644, head: elfIdent(elfHead(le, 2), 0, 5), want: []Class{ex}, detailWant: "ELF executable"},
		{name: "ELF byte-order byte says big-endian", file: "a.out", mode: 0o644, head: elfIdent(elfHead(le, 2), 2, 5), want: []Class{ex}, detailWant: "ELF executable"},
		{name: "ELF byte-order byte junk", file: "a.out", mode: 0o644, head: elfIdent(elfHead(le, 3), 255, 5), want: []Class{ex}, detailWant: "ELF shared object"},
		{name: "ELF every ident byte junk", file: "a.out", mode: 0o755, head: elfIdent(elfHead(le, 2), 255, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15), want: []Class{ex}, detailWant: "ELF executable"},
		{name: "big-endian ELF that says little-endian", file: "a.out", mode: 0o644, head: elfIdent(elfHead(be, 2), 1, 5), want: []Class{ex}, detailWant: "ELF executable"},
		{name: "ELF junk byte-order byte as pdf", file: "report.pdf", mode: 0o644, head: elfIdent(elfHead(le, 2), 0, 5), want: []Class{mm, ex}, detailWant: "ELF executable, extension says PDF"},
		{name: "ELF ET_CORE with a junk byte-order byte", file: "core", mode: 0o644, head: elfIdent(elfHead(le, 4), 0, 5), want: nil},
		{name: "ELF ET_NONE", file: "a.out", mode: 0o644, head: elfHead(le, 0), want: nil},
		{name: "ELF cut short", file: "a.out", mode: 0o644, head: []byte("\x7fELF\x02\x01"), want: nil},
		{name: "ELF as pdf", file: "report.pdf", mode: 0o644, head: elfHead(le, 2), want: []Class{mm, ex}, detailWant: "ELF executable, extension says PDF"},
		{name: "ELF as pdf with trailing space", file: "report.pdf ", mode: 0o644, head: elfHead(le, 2), want: []Class{mm, ex}, detailWant: "ELF executable, extension says PDF"},
		{name: "ELF as pdf with trailing dot", file: "report.pdf.", mode: 0o644, head: elfHead(le, 2), want: []Class{mm, ex}, detailWant: "ELF executable, extension says PDF"},
		{name: "ELF as pdf with dots and spaces", file: "report.pdf. .\t", mode: 0o644, head: elfHead(le, 2), want: []Class{mm, ex}},
		{name: "ELF as uppercase PDF", file: "REPORT.PDF", mode: 0o644, head: elfHead(le, 2), want: []Class{mm, ex}, detailWant: "ELF executable, extension says PDF"},

		{name: "Mach-O 64 LE", file: "tool", mode: 0o755, head: machoHead(true, 0xfeedfacf, 2), want: []Class{ex}, detailWant: "Mach-O executable"},
		{name: "Mach-O 64 byte-swapped", file: "tool", mode: 0o755, head: swappedMachoHead(0xcffaedfe, 2), want: []Class{ex}, detailWant: "Mach-O executable"},
		{name: "Mach-O 32 byte-swapped", file: "tool", mode: 0o755, head: swappedMachoHead(0xcefaedfe, 2), want: []Class{ex}},
		{name: "Mach-O 32 LE", file: "tool", mode: 0o755, head: machoHead(true, 0xfeedface, 2), want: []Class{ex}},
		{name: "Mach-O 64 BE", file: "tool", mode: 0o755, head: machoHead(false, 0xfeedfacf, 2), want: []Class{ex}},
		{name: "Mach-O dylib", file: "x.dylib", mode: 0o644, head: machoHead(true, 0xfeedfacf, 6), want: []Class{ex}, detailWant: "Mach-O dynamic library"},
		{name: "Mach-O bundle", file: "x.bundle", mode: 0o644, head: machoHead(true, 0xfeedfacf, 8), want: []Class{ex}, detailWant: "Mach-O bundle"},
		{name: "Mach-O object", file: "x.o", mode: 0o644, head: machoHead(true, 0xfeedfacf, 1), want: []Class{ex}, detailWant: "Mach-O object"},
		{name: "Mach-O cut short", file: "tool", mode: 0o755, head: []byte{0xcf, 0xfa, 0xed, 0xfe, 7, 0, 0, 1}, want: nil},
		{name: "Mach-O filetype 0x99", file: "tool", mode: 0o755, head: machoHead(true, 0xfeedfacf, 0x99), want: nil},
		{name: "Mach-O filetype 0", file: "tool", mode: 0o755, head: machoHead(true, 0xfeedfacf, 0), want: nil},
		{name: "Mach-O filetype 13", file: "tool", mode: 0o755, head: machoHead(true, 0xfeedfacf, 13), want: nil},
		{name: "Mach-O filetype 12", file: "tool", mode: 0o755, head: machoHead(true, 0xfeedfacf, 12), want: []Class{ex}, detailWant: "Mach-O file"},
		{name: "Mach-O as png", file: "logo.png", mode: 0o644, head: machoHead(true, 0xfeedfacf, 2), want: []Class{mm, ex}, detailWant: "Mach-O executable, extension says PNG"},
		{name: "fat Mach-O 2 archs", file: "tool", mode: 0o755, head: fatHead(0xcafebabe, 2), want: []Class{ex}, detailWant: "Mach-O universal binary"},
		{name: "fat Mach-O 29 archs", file: "tool", mode: 0o755, head: fatHead(0xcafebabe, 29), want: []Class{ex}},
		{name: "fat Mach-O 0 archs", file: "tool", mode: 0o755, head: fatHead(0xcafebabe, 0), want: nil},
		{name: "fat Mach-O 30 archs", file: "tool", mode: 0o755, head: fatHead(0xcafebabe, 30), want: nil},
		{name: "fat Mach-O 64", file: "tool", mode: 0o755, head: fatHead(0xcafebabf, 2), want: []Class{ex}},
		{name: "Java class major 61", file: "A.class", mode: 0o644, head: fatHead(0xcafebabe, 61), want: nil},
		{name: "Java class major 45", file: "A.class", mode: 0o644, head: fatHead(0xcafebabe, 45), want: nil},
		{name: "Java class with minor", file: "A.class", mode: 0o644, head: fatHead(0xcafebabe, 3<<16|52), want: nil},
		{name: "Java class renamed pdf", file: "x.pdf", mode: 0o644, head: fatHead(0xcafebabe, 61), want: nil},

		{name: "PE", file: "setup.exe", mode: 0o644, head: peHead(0x80, true), want: []Class{ex}, detailWant: "PE executable"},
		{name: "PE as doc", file: "cv.docx", mode: 0o644, head: peHead(0x80, true), want: []Class{mm, ex}, detailWant: "PE executable, extension says DOCX"},
		{name: "MZ e_lfanew beyond head", file: "x.exe", mode: 0o644, head: peHead(0x80, false)[:0x40+0x20], want: nil},
		{name: "MZ e_lfanew huge", file: "x.exe", mode: 0o644, head: func() []byte { h := peHead(0x80, false); binary.LittleEndian.PutUint32(h[0x3c:], 0xffffffff); return h }(), want: nil},
		{name: "MZ without PE signature", file: "x.exe", mode: 0o644, head: peHead(0x80, false), want: nil},
		{name: "MZ too short", file: "x.exe", mode: 0o644, head: []byte("MZ"), want: nil},

		{name: "script with exec bit", file: "run", mode: 0o755, head: []byte("#!/bin/sh\necho hi\n"), want: []Class{sc}, detailWant: "script with exec bit"},
		{name: "script without exec bit", file: "run", mode: 0o644, head: []byte("#!/bin/sh\necho hi\n"), want: nil},
		{name: "script group exec only", file: "run", mode: 0o710, head: []byte("#!/bin/sh\n"), want: []Class{sc}},
		{name: "script named txt", file: "notes.txt", mode: 0o755, head: []byte("#!/bin/sh\n"), want: []Class{mm, sc}, detailWant: "script with exec bit, extension says TXT"},
		{name: "script named txt without exec bit", file: "notes.txt", mode: 0o644, head: []byte("#!/bin/sh\n"), want: nil},

		{name: "zip", file: "x.zip", mode: 0o644, head: pad([]byte("PK\x03\x04"), 64), want: []Class{ar}, detailWant: "zip archive"},
		{name: "zip as pdf", file: "doc.pdf", mode: 0o644, head: pad([]byte("PK\x03\x04"), 64), want: []Class{mm, ar}, detailWant: "zip archive, extension says PDF"},
		{name: "zip as docx", file: "a.docx", mode: 0o644, head: pad([]byte("PK\x03\x04"), 64), want: nil},
		{name: "zip as xlsx", file: "a.xlsx", mode: 0o644, head: pad([]byte("PK\x03\x04"), 64), want: nil},
		{name: "zip as jar", file: "a.jar", mode: 0o644, head: pad([]byte("PK\x03\x04"), 64), want: nil},
		{name: "zip as apk", file: "a.apk", mode: 0o644, head: pad([]byte("PK\x03\x04"), 64), want: nil},
		{name: "zip as epub", file: "a.epub", mode: 0o644, head: pad([]byte("PK\x03\x04"), 64), want: nil},
		{name: "gzip as docx is a mismatch", file: "a.docx", mode: 0o644, head: []byte("\x1f\x8b\x08\x00"), want: []Class{mm, ar}},
		{name: "gzip", file: "x.gz", mode: 0o644, head: []byte("\x1f\x8b\x08\x00"), want: []Class{ar}, detailWant: "gzip archive"},
		{name: "bzip2", file: "x.bz2", mode: 0o644, head: []byte("BZh91AY"), want: []Class{ar}},
		{name: "text starting with BZh", file: "a.txt", mode: 0o644, head: []byte("BZhello world"), want: nil},
		{name: "BZh0 is not bzip2", file: "a.bz2", mode: 0o644, head: []byte("BZh0"), want: nil},
		{name: "BZh9", file: "a.bz2", mode: 0o644, head: []byte("BZh9"), want: []Class{ar}},
		{name: "BZh alone", file: "a.bz2", mode: 0o644, head: []byte("BZh"), want: nil},
		{name: "xz", file: "x.xz", mode: 0o644, head: []byte("\xfd7zXZ\x00\x00"), want: []Class{ar}},
		{name: "zstd", file: "x.zst", mode: 0o644, head: []byte("\x28\xb5\x2f\xfd\x00"), want: []Class{ar}},
		{name: "7z", file: "x.7z", mode: 0o644, head: []byte("7z\xbc\xaf\x27\x1c\x00"), want: []Class{ar}},
		{name: "rar", file: "x.rar", mode: 0o644, head: []byte("Rar!\x1a\x07\x00"), want: []Class{ar}},
		{name: "tar", file: "x.tar", mode: 0o644, head: tarHead(), want: []Class{ar}, detailWant: "tar archive"},
		{name: "tar marker too early", file: "x.txt", mode: 0o644, head: func() []byte { h := make([]byte, 512); copy(h[256:], "ustar"); return h }(), want: nil},
		{name: "tar head too short for the marker", file: "x.tar", mode: 0o644, head: make([]byte, 260), want: nil},

		{name: "setuid text file", file: "x.txt", mode: fs.ModeSetuid | 0o755, head: []byte("hello"), want: []Class{sc, si}, detailWant: noShebang + "; setuid bit"},
		{name: "setgid text file", file: "x.txt", mode: fs.ModeSetgid | 0o755, head: []byte("hello"), want: []Class{sc, si}, detailWant: noShebang + "; setgid bit"},
		{name: "setuid and setgid", file: "x.txt", mode: fs.ModeSetuid | fs.ModeSetgid | 0o755, head: []byte("hello"), want: []Class{sc, si}, detailWant: noShebang + "; setuid and setgid bits"},
		{name: "setuid text file nobody can run", file: "x.txt", mode: fs.ModeSetuid | 0o644, head: []byte("hello"), want: []Class{si}, detailWant: "setuid bit"},
		{name: "setuid ELF", file: "su", mode: fs.ModeSetuid | 0o755, head: elfHead(le, 2), want: []Class{ex, si}, detailWant: "ELF executable; setuid bit"},
		{name: "setuid ELF as pdf", file: "x.pdf", mode: fs.ModeSetuid | 0o755, head: elfHead(le, 2), want: []Class{mm, ex, si}, detailWant: "ELF executable, extension says PDF; setuid bit"},

		{name: "plain text", file: "a.txt", mode: 0o644, head: []byte("hello\n"), want: nil},
		{name: "empty", file: "a.txt", mode: 0o644, head: nil, want: nil},
		{name: "png", file: "a.png", mode: 0o644, head: []byte("\x89PNG\r\n\x1a\n"), want: nil},
		{name: "jpeg", file: "a.jpg", mode: 0o644, head: []byte("\xff\xd8\xff\xe0"), want: nil},
		{name: "pdf", file: "a.pdf", mode: 0o644, head: []byte("%PDF-1.7\n"), want: nil},
		{name: "no extension", file: "Makefile", mode: 0o644, head: []byte("all:\n"), want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, detail := Classify(tt.file, tt.mode, tt.head)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("classes = %v, want %v (detail %q)", got, tt.want, detail)
			}
			if tt.detailHas != "" && !strings.Contains(detail, tt.detailHas) {
				t.Errorf("detail = %q, want it to contain %q", detail, tt.detailHas)
			}
			if tt.detailWant != "" && detail != tt.detailWant {
				t.Errorf("detail = %q, want %q", detail, tt.detailWant)
			}
			if len(got) == 0 && detail != "" {
				t.Errorf("no classes but detail %q", detail)
			}
		})
	}
}

func TestOutsideRoot(t *testing.T) {
	for _, tt := range []struct {
		link, target string
		want         bool
	}{
		{"a/l", "/etc/passwd", true},
		{"a/l", "../../x", true},
		{"a/l", "../b", false},
		{"l", "b/c", false},
		{"l", "..", true},
		{"l", "../x", true},
		{"a/l", "..", false},
		{"a/b/l", "../../..", true},
		{"a/l", "./b/../c", true}, // b may be a link: "b/.." is wherever b leads
		{"a/l", "b/../../../x", true},
		{"l", "", false},
		{"l", "/", true},
		// Host review 2026-11-23: "a/s -> .." is the root, so "a/t -> s/.." is
		// the root's parent, though its text stays inside.
		{"a/s", "..", false},
		{"a/t", "s/..", true},
		{"a/t", "s/../b", true},
		{"a/b/t", "../../s/..", true},
		{"a/b/t", "../c/d", false},
		{"a/b/t", "../../c", false},
		{"t", "x/./y", false},
		{"t", "x//y", false},
	} {
		if got := OutsideRoot(tt.link, tt.target); got != tt.want {
			t.Errorf("OutsideRoot(%q, %q) = %v, want %v", tt.link, tt.target, got, tt.want)
		}
	}
}

func TestClimbsThroughName(t *testing.T) {
	for _, tt := range []struct {
		target string
		want   bool
	}{
		{"..", false}, {"../..", false}, {"../x", false}, {"./../x", false},
		{"x/..", true}, {"../x/..", true}, {"x/./..", true}, {"x//../y", true},
		{"x", false}, {"", false}, {"x/y/z", false},
	} {
		if got := ClimbsThroughName(tt.target); got != tt.want {
			t.Errorf("ClimbsThroughName(%q) = %v, want %v", tt.target, got, tt.want)
		}
	}
}

func TestSortFlags(t *testing.T) {
	flags := []Flag{
		{Path: "z.zip", Classes: []Class{ClassArchive}},
		{Path: "b.sh", Classes: []Class{ClassScript}},
		{Path: "a.bin", Classes: []Class{ClassExecutable}},
		{Path: "ln", Classes: []Class{ClassSymlinkOut}},
		{Path: "su", Classes: []Class{ClassExecutable, ClassSetID}},
		{Path: "y.pdf", Classes: []Class{ClassMismatch, ClassExecutable}},
		{Path: "a.pdf", Classes: []Class{ClassMismatch, ClassArchive}},
		{Path: "a.zip", Classes: []Class{ClassArchive}},
	}
	SortFlags(flags)
	var got []string
	for _, f := range flags {
		got = append(got, f.Path)
	}
	want := []string{"a.pdf", "y.pdf", "su", "ln", "a.bin", "b.sh", "a.zip", "z.zip"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestDefaultLimits(t *testing.T) {
	l := DefaultLimits()
	if l.Entries != 500_000 || l.Depth != 64 || l.Candidates != 50_000 || l.MaxFlags != 5_000 ||
		l.Budget.Seconds() != 30 || l.HashPerFile != 64<<20 || l.HashTotal != 512<<20 {
		t.Fatalf("DefaultLimits() = %+v", l)
	}
	if HeadBytes != 8192 {
		t.Fatalf("HeadBytes = %d", HeadBytes)
	}
}

func TestEditedScript(t *testing.T) {
	sh := []byte("#!/bin/sh\necho hi\n")
	sh2 := []byte("#!/bin/sh\necho changed\n")
	crlf := []byte("#!/bin/sh\r\necho hi\r\n")
	elf := elfHead(binary.LittleEndian, 2)
	zip := append([]byte("PK\x03\x04"), make([]byte, 60)...)
	const x = fs.FileMode(0o755)
	tests := []struct {
		name     string
		file     string
		baseMode fs.FileMode
		baseHead []byte
		newMode  fs.FileMode
		newHead  []byte
		want     bool
	}{
		{"both scripts 0755", "run.sh", x, sh, x, sh2, true},
		{"no extension", "run", x, sh, x, sh2, true},
		{"CRLF shebang both", "run.sh", x, crlf, x, crlf, true},
		{"base 0644", "run.sh", 0o644, sh, x, sh2, false},
		{"new 0644", "run.sh", x, sh, 0o644, sh2, false},
		{"base 0775", "run.sh", 0o775, sh, x, sh2, false},
		{"new 0775", "run.sh", x, sh, 0o775, sh2, false},
		{"base ELF, new script", "run.sh", x, elf, x, sh, false},
		{"new ELF, base script", "run.sh", x, sh, x, elf, false},
		{"mismatch extension both", "notes.txt", x, sh, x, sh2, false},
		{"base symlink", "run.sh", fs.ModeSymlink, sh, x, sh2, false},
		{"new symlink", "run.sh", x, sh, fs.ModeSymlink | 0o755, sh2, false},
		{"base setuid 0o4755", "run.sh", 0o4755, sh, x, sh2, false},
		{"base ModeSetuid", "run.sh", fs.ModeSetuid | x, sh, x, sh2, false},
		{"new ModeSetuid", "run.sh", x, sh, fs.ModeSetuid | x, sh2, false},
		{"new ModeSetgid", "run.sh", x, sh, fs.ModeSetgid | x, sh2, false},
		{"base not a script", "run.sh", x, []byte("hello\n"), x, sh, false},
		{"new not a script", "run.sh", x, sh, x, []byte("hello\n"), false},
		{"empty heads", "run.sh", x, nil, x, nil, false},
		{"new zip under a .sh name", "run.sh", x, sh, x, zip, false},
		{"base zip under a .sh name", "run.sh", x, zip, x, sh, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EditedScript(tc.file, tc.baseMode, tc.baseHead, tc.newMode, tc.newHead); got != tc.want {
				t.Errorf("EditedScript = %v, want %v", got, tc.want)
			}
		})
	}
	if !PlainScript("run.sh", x, sh) || PlainScript("run.sh", 0o644, sh) || PlainScript("run.sh", x, elf) {
		t.Error("PlainScript wrong on its basic cases")
	}
}

// A file with the exec bit that the kernel refuses is still run: by bash and
// dash themselves, and by /bin/sh for zsh and POSIX execvp. So a text file needs
// no "#!" line to run (#423).
func TestClassifyExecWithoutShebang(t *testing.T) {
	const why = "exec bit and no #! line: a shell runs it as a script"
	line := func(nulAt int) []byte { // a comment line with a NUL at index nulAt, then a command
		return []byte("#" + strings.Repeat("a", nulAt-1) + "\x00\necho ran\n")
	}
	midRune := func() []byte { // the head ends inside a two-byte rune
		h := []byte("echo " + strings.Repeat("é", HeadBytes))
		return h[:HeadBytes]
	}
	cases := []struct {
		name string
		file string
		mode fs.FileMode
		head []byte
		want bool
	}{
		{"shell commands", "run", 0o755, []byte("echo hi\n"), true},
		{"owner exec only", "run", 0o700, []byte("echo hi\n"), true},
		{"group exec only", "run", 0o610, []byte("echo hi\n"), true},
		{"others exec only", "run", 0o601, []byte("echo hi\n"), true},
		{"no exec bit", "run", 0o644, []byte("echo hi\n"), false},
		{"one byte, no newline", "run", 0o755, []byte("x"), true},
		{"only a newline", "run", 0o755, []byte("\n"), true},
		{"a shebang that does not start the file", "run", 0o755, []byte(" #!/bin/sh\necho hi\n"), true},
		{"CRLF", "run.bat", 0o755, []byte("echo hi\r\n"), true},
		{"UTF-8 BOM", "run", 0o755, []byte("\xef\xbb\xbf\necho hi\n"), true},
		{"UTF-8 BOM before a shebang", "run", 0o755, []byte("\xef\xbb\xbf#!/bin/sh\necho hi\n"), true},
		{"UTF-16 little-endian with BOM", "run", 0o755, []byte("\xff\xfee\x00c\x00h\x00o\x00\n\x00"), true},
		{"UTF-16 big-endian with BOM", "run", 0o755, []byte("\xfe\xff\x00e\x00c\x00h\x00o\x00\n"), true},
		{"not UTF-8 (Latin-1)", "run", 0o755, []byte("# caf\xe9\necho hi\n"), true},
		{"head cut in the middle of a rune", "run", 0o755, midRune(), true},
		{"NUL after the first line", "run", 0o755, []byte("echo hi\nexit 0\n\x00\x00\x00"), true},
		{"NUL after an empty first line", "run", 0o755, []byte("\n\x00\necho hi\n"), true},
		{"NUL on the first line, past what a shell samples", "run", 0o755, line(80), true},
		{"NUL on the first line, the last byte a shell samples", "run", 0o755, line(79), false},
		{"NUL first", "run", 0o755, []byte("\x00\necho hi\n"), false},
		{"JPEG", "a.jpg", 0o755, []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00"), false},
		{"zip by design", "a.docx", 0o755, pad([]byte("PK\x03\x04\x14\x00"), 64), false},
		// The zip magic alone must not hide shell text under an office name.
		{"zip magic and text under an office name", "a.docx", 0o755, []byte("PK\x03\x04\necho hi\n"), true},
		// A text extension on text is no disguise, so no mismatch.
		{"text named md", "README.md", 0o755, []byte("# Title\n"), true},
		{"text named pdf", "a.pdf", 0o755, []byte("echo hi\n"), true},
		// /bin/sh runs nothing from an empty file.
		{"empty", "run", 0o755, nil, false},
		{"empty, zero length", "run", 0o755, []byte{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classes, detail := Classify(tc.file, tc.mode, tc.head)
			var want []Class
			wantDetail := ""
			if tc.want {
				want, wantDetail = []Class{ClassScript}, why
			}
			if !reflect.DeepEqual(classes, want) || detail != wantDetail {
				t.Errorf("Classify = %v %q, want %v %q", classes, detail, want, wantDetail)
			}
		})
	}
}

// The "edited script the base has" rule (#420) covers a file with no "#!" line
// too (founder decision on #423), but never a file that gained or lost the line.
func TestEditedScriptAndTheShebangLine(t *testing.T) {
	sh, bare := []byte("#!/bin/sh\necho hi\n"), []byte("echo hi\n")
	const x = fs.FileMode(0o755)
	if PlainScript("run", x, bare) {
		t.Error("a file with no #! line is a plain #! script")
	}
	if !EditedScript("run", x, bare, x, bare) || !EditedScript("run", x, sh, x, sh) {
		t.Error("an edit that leaves the #! line as it was is not an edit")
	}
	if EditedScript("run", x, sh, x, bare) || EditedScript("run", x, bare, x, sh) {
		t.Error("gaining or losing the #! line counts as an edit")
	}
	if !RunsAsScript("run", x, bare) || !RunsAsScript("run", x, sh) {
		t.Error("RunsAsScript refuses a plain 0755 script")
	}
	for name, no := range map[string]bool{
		"0644":              RunsAsScript("run", 0o644, bare),
		"0775":              RunsAsScript("run", 0o775, bare),
		"symlink":           RunsAsScript("run", fs.ModeSymlink|x, bare),
		"setuid":            RunsAsScript("run", fs.ModeSetuid|x, bare),
		"empty":             RunsAsScript("run", x, nil),
		"ELF":               RunsAsScript("run", x, elfHead(binary.LittleEndian, 2)),
		"disguised shebang": RunsAsScript("notes.txt", x, sh),
	} {
		if no {
			t.Errorf("RunsAsScript(%s) = true", name)
		}
	}
}

// A PNG or a PDF that says so twice, by signature and by name, is data: an exec
// bit on it (a disk or an archive that sets it on everything) is not worth a
// flag. Nothing else is taken on a name or a signature alone: SVG and CSV are
// text a shell does run, and a name is the box's choice.
func TestClassifyNamedBinaryWithExecBit(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00")
	pdf := []byte("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n1 0 obj\n")
	cases := []struct {
		name string
		file string
		head []byte
		want bool // flagged as a script a shell runs
	}{
		{"PNG", "a.png", png, false},
		{"PNG, name in capitals", "A.PNG", png, false},
		{"PNG, trailing dot and space", "a.png. ", png, false},
		{"PDF", "a.pdf", pdf, false},
		{"PNG under another name", "a.txt", png, true},
		{"PNG with no extension", "run", png, true},
		{"PNG named pdf", "a.pdf", png, true},
		{"PDF named png", "a.png", pdf, true},
		{"PDF under another name", "run.sh", pdf, true},
		{"text named png", "a.png", []byte("echo hi\n"), true},
		{"text named pdf", "a.pdf", []byte("echo hi\n"), true},
		{"PNG signature, no IHDR", "a.png", []byte("\x89PNG\r\n\x1a\necho hi\n"), true},
		{"PNG signature and IHDR of another length", "a.png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0eIHDR\necho hi\n"), true},
		{"PNG signature cut short", "a.png", png[:15], true},
		{"a signature that does not start the file", "a.pdf", append([]byte("\n"), pdf...), true},
		{"PDF without the dash", "a.pdf", []byte("%PDF\necho hi\n"), true},
		{"SVG", "a.svg", []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>\n"), true},
		{"CSV", "a.csv", []byte("a,b\n1,2\n"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classes, detail := Classify(tc.file, 0o755, tc.head)
			if got := slices.Equal(classes, []Class{ClassScript}); got != tc.want || (!tc.want && (classes != nil || detail != "")) {
				t.Errorf("Classify = %v %q, want flagged %v", classes, detail, tc.want)
			}
		})
	}
	// A set-id bit on such a file is still its own reason.
	if classes, _ := Classify("a.png", fs.ModeSetuid|0o755, png); !reflect.DeepEqual(classes, []Class{ClassSetID}) {
		t.Errorf("setuid PNG = %v, want the set-id class alone", classes)
	}
}
