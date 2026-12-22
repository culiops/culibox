package progcheck

import (
	"bytes"
	"compress/zlib"
	"debug/elf"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The section numbers of a made program.
const (
	secStrings = iota + 1 // the dynamic string table
	secDynamic
	secNames // the section name table
)

// madeELF is a small 64-bit program with the tables Linked reads. A test
// changes its headers before it takes the bytes.
type madeELF struct {
	header   elf.Header64
	interp   elf.Prog64
	sections [4]elf.Section64
	body     []byte // everything between the program header and the sections
}

const madeBody = 64 + 56 // where body starts in the file

// newELF makes a program with the loader (none when empty), the dynamic string
// table and the dynamic entries as tag and value pairs.
func newELF(loader string, strtab []byte, dynamic ...uint64) *madeELF {
	m := &madeELF{}
	add := func(b []byte) (off, size uint64) {
		off = uint64(madeBody + len(m.body))
		m.body = append(m.body, b...)
		return off, uint64(len(b))
	}
	h := &m.header
	copy(h.Ident[:], elf.ELFMAG)
	h.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	h.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	h.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	h.Type, h.Machine, h.Version = uint16(elf.ET_EXEC), uint16(elf.EM_X86_64), uint32(elf.EV_CURRENT)
	h.Ehsize, h.Phoff, h.Phentsize, h.Phnum = 64, 64, 56, 1
	h.Shentsize, h.Shnum, h.Shstrndx = 64, uint16(len(m.sections)), secNames

	m.interp.Type = uint32(elf.PT_NULL)
	if loader != "" {
		m.interp.Type = uint32(elf.PT_INTERP)
		m.interp.Off, m.interp.Filesz = add([]byte(loader + "\x00"))
	}
	s := &m.sections[secStrings]
	s.Type = uint32(elf.SHT_STRTAB)
	s.Off, s.Size = add(strtab)
	var d []byte
	for _, v := range dynamic {
		d = binary.LittleEndian.AppendUint64(d, v)
	}
	s = &m.sections[secDynamic]
	s.Type, s.Link = uint32(elf.SHT_DYNAMIC), secStrings
	s.Off, s.Size = add(d)
	s = &m.sections[secNames]
	s.Type = uint32(elf.SHT_STRTAB)
	s.Off, s.Size = add([]byte("\x00"))
	h.Shoff = uint64(madeBody + len(m.body))
	return m
}

func (m *madeELF) bytes() []byte {
	var b bytes.Buffer
	for _, v := range []any{m.header, m.interp, m.body, m.sections} {
		if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
			panic(err)
		}
	}
	return b.Bytes()
}

// needs makes a program that asks for these libraries.
func needs(loader string, libs ...string) *madeELF {
	strtab := []byte{0}
	var dynamic []uint64
	for _, l := range libs {
		dynamic = append(dynamic, uint64(elf.DT_NEEDED), uint64(len(strtab)))
		strtab = append(append(strtab, l...), 0)
	}
	return newELF(loader, strtab, append(dynamic, uint64(elf.DT_NULL), 0)...)
}

const testLoader = "/lib64/ld-linux-x86-64.so.2"

func wantLinked(t *testing.T, file []byte, loader string, libs ...string) {
	t.Helper()
	gotLoader, gotLibs, ok := Linked(bytes.NewReader(file))
	if !ok || gotLoader != loader || !slices.Equal(gotLibs, libs) {
		t.Errorf("Linked = %q, %q, %v; want %q, %q", gotLoader, gotLibs, ok, loader, libs)
	}
}

func TestLinkedNamesLoaderAndLibraries(t *testing.T) {
	wantLinked(t, needs(testLoader, "libc.so.6", "libstdc++.so.6").bytes(),
		testLoader, "libc.so.6", "libstdc++.so.6")
	long := strings.Repeat("a", 128)
	wantLinked(t, needs("", long).bytes(), "", long)
	wantLinked(t, needs("/"+strings.Repeat("a", 255)).bytes(), "/"+strings.Repeat("a", 255))
	most := slices.Repeat([]string{"libx.so"}, 256)
	wantLinked(t, needs("", most...).bytes(), "", most...)
	// The loader stops reading the entries at DT_NULL, so nothing after it counts.
	strtab := []byte("\x00libx.so\x00")
	wantLinked(t, newELF("", strtab, uint64(elf.DT_NULL), 0, uint64(elf.DT_NEEDED), 1).bytes(), "")
}

func TestLinkedStaticHasNone(t *testing.T) {
	m := needs("")
	m.sections[secDynamic].Type = uint32(elf.SHT_PROGBITS)
	wantLinked(t, m.bytes(), "")

	// A program with its section table stripped off.
	m = needs("", "libx.so")
	m.header.Shoff, m.header.Shnum, m.header.Shstrndx = 0, 0, 0
	wantLinked(t, m.bytes(), "")
}

// zdebug makes a program whose dynamic section has a name debug/elf knows for a
// packed one. Unpacked, the section lists one good library. As it lies in the
// file, which is what the system's loader reads, its last entry is a bad one.
func zdebug() []byte {
	const size = 128
	m := needs("", "libx.so")
	list := make([]byte, size)
	binary.LittleEndian.PutUint64(list, uint64(elf.DT_NEEDED))
	binary.LittleEndian.PutUint64(list[8:], 1)
	var packed bytes.Buffer
	w := zlib.NewWriter(&packed)
	w.Write(list)
	w.Close()
	section := binary.BigEndian.AppendUint64([]byte("ZLIB"), size)
	section = append(section, packed.Bytes()...)
	// Not zeros: an entry of those would end the list.
	section = append(section, bytes.Repeat([]byte{0xff}, size-16-len(section))...)
	section = binary.LittleEndian.AppendUint64(section, uint64(elf.DT_NEEDED))
	section = binary.LittleEndian.AppendUint64(section, 1000)

	add := func(i int, b []byte) {
		m.sections[i].Off, m.sections[i].Size = uint64(madeBody+len(m.body)), uint64(len(b))
		m.body = append(m.body, b...)
		m.header.Shoff = uint64(madeBody + len(m.body))
	}
	add(secDynamic, section)
	add(secNames, []byte("\x00.zdebug_dynamic\x00"))
	m.sections[secDynamic].Name = 1
	return m.bytes()
}

// padded is a file that goes on with zeros for 2 GiB, so that no bound can rest
// on the file being short.
type padded []byte

func (p padded) ReadAt(b []byte, off int64) (int, error) {
	const size = 2 << 30
	if off < 0 || off >= size {
		return 0, io.EOF
	}
	n := int(min(int64(len(b)), size-off))
	clear(b[:n])
	if off < int64(len(p)) {
		copy(b[:n], p[off:])
	}
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

func TestLinkedHostileFileIsNoFact(t *testing.T) {
	// Each case changes one thing in a program that is otherwise read.
	good := func() *madeELF { return needs(testLoader, "libc.so.6") }
	wantLinked(t, good().bytes(), testLoader, "libc.so.6")
	changed := func(change func(m *madeELF)) []byte {
		m := good()
		change(m)
		return m.bytes()
	}
	sec := func(i int, change func(s *elf.Section64)) []byte {
		return changed(func(m *madeELF) { change(&m.sections[i]) })
	}
	names := func(n ...string) []byte { return needs("", n...).bytes() }
	entry := func(value uint64, strtab string) []byte {
		return newELF("", []byte(strtab), uint64(elf.DT_NEEDED), value).bytes()
	}
	// One long name asked for many times: a copy for each would be 6 MB.
	long := append(bytes.Repeat([]byte("a"), 30000), 0)
	var again []uint64
	for range 200 {
		again = append(again, uint64(elf.DT_NEEDED), 0)
	}

	for name, file := range map[string][]byte{
		"program headers":     changed(func(m *madeELF) { m.header.Phnum = 0xffff }),
		"program header size": changed(func(m *madeELF) { m.header.Phentsize = 0xffff }),
		"sections":            changed(func(m *madeELF) { m.header.Shnum = 0xfff0 }),
		"section header size": changed(func(m *madeELF) { m.header.Shentsize = 0xffff }),
		// The count then comes from the first section header, with no limit.
		"extended section count": changed(func(m *madeELF) {
			m.header.Shnum, m.header.Shstrndx = 0, 0
			m.sections[0].Size = 1 << 24
		}),
		"section offset":    changed(func(m *madeELF) { m.header.Shoff = 1 << 63 }),
		"name table number": changed(func(m *madeELF) { m.header.Shstrndx = 0xfffe }),
		"name table size":   sec(secNames, func(s *elf.Section64) { s.Size = 1 << 30 }),
		"name table packed": changed(func(m *madeELF) {
			// Its real size is in a header of its own, inside the section.
			m.sections[secNames].Flags = uint64(elf.SHF_COMPRESSED)
			m.sections[secNames].Off, m.sections[secNames].Size = uint64(madeBody+len(m.body)), 24
			b := binary.LittleEndian.AppendUint64(nil, uint64(elf.COMPRESS_ZLIB))
			b = binary.LittleEndian.AppendUint64(b, 1<<30)
			m.body = append(m.body, binary.LittleEndian.AppendUint64(b, 1)...)
			m.header.Shoff = uint64(madeBody + len(m.body))
		}),
		"dynamic named packed": zdebug(),
		"dynamic size":         sec(secDynamic, func(s *elf.Section64) { s.Size = 1 << 30 }),
		"dynamic size odd":     sec(secDynamic, func(s *elf.Section64) { s.Size-- }),
		"dynamic packed":       sec(secDynamic, func(s *elf.Section64) { s.Flags = uint64(elf.SHF_COMPRESSED) }),
		"dynamic past end":     sec(secDynamic, func(s *elf.Section64) { s.Off = 1 << 40 }),
		"no string table":      sec(secDynamic, func(s *elf.Section64) { s.Link = 0 }),
		"string table number":  sec(secDynamic, func(s *elf.Section64) { s.Link = 0xffffffff }),
		"not a string table":   sec(secStrings, func(s *elf.Section64) { s.Type = uint32(elf.SHT_PROGBITS) }),
		"string table packed":  sec(secStrings, func(s *elf.Section64) { s.Flags = uint64(elf.SHF_COMPRESSED) }),
		"loader size":          changed(func(m *madeELF) { m.interp.Filesz = 1 << 30 }),
		"loader empty":         changed(func(m *madeELF) { m.interp.Filesz = 0 }),
		"loader past end":      changed(func(m *madeELF) { m.interp.Off = 1 << 40 }),
		"loader not ended":     changed(func(m *madeELF) { m.interp.Filesz-- }),
		"loader relative":      needs("ld.so").bytes(),
		"loader with escape":   needs("/lib/\x1b[31mld.so").bytes(),
		"loader with blank":    needs("/lib/ld so").bytes(),
		"loader too long":      needs("/" + strings.Repeat("a", 256)).bytes(),
		"name with a folder":   names("libc.so.6", "/lib/x.so"),
		"name with escape":     names("lib\x1b[31m.so"),
		"name with newline":    names("lib\nx.so"),
		"name with variable":   names("$ORIGIN.so"),
		"name turns text":      names("lib\u202e.so"),
		"name empty":           names(""),
		"name too long":        names(strings.Repeat("a", 129)),
		"name not ended":       entry(0, "libx.so"),
		"name past the table":  entry(100, "libx.so\x00"),
		"name far past":        entry(1<<63, "libx.so\x00"),
		"one long name":        newELF("", long, again...).bytes(),
		"too many names":       names(slices.Repeat([]string{"libx.so"}, 257)...),
		"32-bit":               changed(func(m *madeELF) { m.header.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS32) }),
		"big-endian":           changed(func(m *madeELF) { m.header.Ident[elf.EI_DATA] = byte(elf.ELFDATA2MSB) }),
		"not ELF":              []byte("#!/bin/sh\n"),
		"empty":                nil,
		"header only":          good().bytes()[:64],
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			loader, libs, ok := Linked(padded(file))
			runtime.ReadMemStats(&after)
			if ok || loader != "" || libs != nil {
				t.Errorf("Linked = %q, %q, %v; want no fact", loader, libs, ok)
			}
			// The sizes are checked before the parse, so none of them is made.
			if used := after.TotalAlloc - before.TotalAlloc; used > 1<<20 {
				t.Errorf("used %d bytes of memory", used)
			}
		})
	}
}

func TestLinkedCutFileIsNoFact(t *testing.T) {
	file := needs(testLoader, "libc.so.6").bytes()
	for n := range len(file) {
		if loader, libs, ok := Linked(bytes.NewReader(file[:n])); ok || loader != "" || libs != nil {
			t.Fatalf("cut at %d: Linked = %q, %q, %v", n, loader, libs, ok)
		}
	}
}

type panics struct{}

func (panics) ReadAt([]byte, int64) (int, error) { panic("broken reader") }

func TestLinkedRecovers(t *testing.T) {
	if loader, libs, ok := Linked(panics{}); ok || loader != "" || libs != nil {
		t.Errorf("Linked = %q, %q, %v", loader, libs, ok)
	}
}

// The made programs could share a mistake with Linked. This machine's sh is a
// real one.
func TestLinkedRealProgram(t *testing.T) {
	path, err := exec.LookPath("sh")
	if runtime.GOOS != "linux" || err != nil {
		t.Skip("no Linux sh")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	e, err := elf.NewFile(f)
	if err != nil {
		t.Skip("sh is not an ELF program")
	}
	want, err := e.ImportedLibraries()
	if err != nil || len(want) == 0 {
		t.Skip("sh needs no library")
	}
	loader, libs, ok := Linked(f)
	if !ok || !strings.HasPrefix(loader, "/") || !slices.Equal(libs, want) {
		t.Errorf("Linked = %q, %q, %v; want libraries %q", loader, libs, ok, want)
	}
}

func TestValidLibrary(t *testing.T) {
	for name, want := range map[string]bool{
		"libc.so.6": true, "libstdc++.so.6": true, "ld-linux-x86-64.so.2": true, "A_b+c-1": true,
		"": false, "a b": false, "a/b": false, "a\n": false, "é.so": false, strings.Repeat("a", 129): false,
	} {
		if got := ValidLibrary(name); got != want {
			t.Errorf("ValidLibrary(%q) = %v", name, got)
		}
	}
}

func FuzzLinked(f *testing.F) {
	f.Add(needs(testLoader, "libc.so.6", "libssl.so.3").bytes())
	f.Add(needs("").bytes())
	m := needs("", "libx.so")
	m.sections[secNames].Flags = uint64(elf.SHF_COMPRESSED)
	f.Add(m.bytes())
	for _, c := range headCases() {
		f.Add(c.file)
	}
	f.Fuzz(func(t *testing.T, file []byte) {
		loader, libs, ok := Linked(bytes.NewReader(file))
		if !ok {
			if loader != "" || libs != nil {
				t.Errorf("no fact, but %q and %q", loader, libs)
			}
			return
		}
		if loader != "" && !ValidPath(loader) {
			t.Errorf("loader %q", loader)
		}
		if len(libs) > 256 {
			t.Errorf("%d libraries", len(libs))
		}
		for _, l := range libs {
			if !ValidLibrary(l) {
				t.Errorf("library %q", l)
			}
		}
	})
}

func TestValidPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/bin/sh": true, testLoader: true, "/usr/bin/g++": true, "/" + strings.Repeat("a", 255): true,
		"": false, "/": false, "bin/sh": false, "/a b": false, "/a\n": false, "/$x": false,
		"/" + strings.Repeat("a", 256): false,
	} {
		if got := ValidPath(path); got != want {
			t.Errorf("ValidPath(%q) = %v", path, got)
		}
	}
}
