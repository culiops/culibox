package progcheck

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"io"
	"regexp"
)

// The most Linked reads of a file. A real program has a few dozen headers and
// sections and a few hundred bytes of section names.
const (
	maxProgramHeaders = 128
	maxSections       = 1024
	// elf.NewFile keeps a copy of a name for every section, so this and
	// maxSections bound what it keeps: 16 MiB.
	maxSectionNames = 16 << 10
	maxDynamic      = 64 << 10 // 4096 entries
	maxLoader       = 4096     // Linux takes no longer path
	maxLibraries    = 256
	maxLibraryName  = 128
)

var (
	libraryRE = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,128}$`)
	pathRE    = regexp.MustCompile(`^/[A-Za-z0-9._/+-]{1,255}$`)
)

// ValidLibrary reports whether s is a library name that may be compared and
// shown.
func ValidLibrary(s string) bool { return libraryRE.MatchString(s) }

// ValidPath reports whether s is a path that may be asked about and shown. Such
// a path is a downloaded file's own text: a program's loader, a script's
// interpreter.
func ValidPath(s string) bool { return pathRE.MatchString(s) }

// Linked says which loader a 64-bit little-endian program asks for and which
// shared libraries it needs. A static program has neither. The file is never
// run.
//
// ok is false, and nothing else is given, for any other file, for one past the
// limits above and for a loader or a library with an odd name: there is no fact
// about such a file. The names are the file's own text, held to a pattern that
// is safe to show.
func Linked(r io.ReaderAt) (loader string, libs []string, ok bool) {
	// A last resort only, for debug/elf is not hardened against hostile files.
	// The limits are checked before anything of their size is read.
	defer func() {
		if recover() != nil {
			loader, libs, ok = "", nil, false
		}
	}()
	if !bounded(r) {
		return "", nil, false
	}
	f, err := elf.NewFile(r)
	if err != nil {
		return "", nil, false
	}
	if loader, ok = loaderOf(f); !ok {
		return "", nil, false
	}
	if libs, ok = librariesOf(f); !ok {
		return "", nil, false
	}
	return loader, libs, true
}

// bounded reports whether elf.NewFile can read r within the limits: how many
// program headers and sections it lists, and how large the one table it loads
// by itself is, the section names.
func bounded(r io.ReaderAt) bool {
	var h elf.Header64
	if binary.Read(io.NewSectionReader(r, 0, 64), binary.LittleEndian, &h) != nil {
		return false
	}
	if string(h.Ident[:4]) != elf.ELFMAG || elf.Class(h.Ident[elf.EI_CLASS]) != elf.ELFCLASS64 ||
		elf.Data(h.Ident[elf.EI_DATA]) != elf.ELFDATA2LSB {
		return false
	}
	if h.Phnum > maxProgramHeaders || (h.Phnum > 0 && h.Phentsize != 56) {
		return false
	}
	// No count and a table all the same: the count is then in the first section
	// header, where it has no limit of its own.
	if h.Shnum == 0 {
		return h.Shoff == 0
	}
	if h.Shnum > maxSections || h.Shentsize != 64 || h.Shoff > 1<<62 || h.Shstrndx >= h.Shnum {
		return false
	}
	if h.Shstrndx == 0 {
		return true // no names
	}
	var names elf.Section64
	at := int64(h.Shoff) + int64(h.Shstrndx)*64
	if binary.Read(io.NewSectionReader(r, at, 64), binary.LittleEndian, &names) != nil {
		return false
	}
	// A compressed table holds its real size inside, and can be far larger.
	return elf.SectionFlag(names.Flags)&elf.SHF_COMPRESSED == 0 && names.Size <= maxSectionNames
}

// loaderOf is the loader the program names, "" when it names none. Linux takes
// the first one.
func loaderOf(f *elf.File) (string, bool) {
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		if p.Filesz == 0 || p.Filesz > maxLoader {
			return "", false
		}
		b := make([]byte, p.Filesz)
		if _, err := io.ReadFull(p.Open(), b); err != nil {
			return "", false
		}
		name, _, ended := bytes.Cut(b, []byte{0})
		if !ended || !ValidPath(string(name)) {
			return "", false
		}
		return string(name), true
	}
	return "", true
}

// librariesOf is what f.ImportedLibraries gives, read with limits. That one
// loads the whole string table and copies every name up to its end, however
// long and however often asked for, so a small file can cost gigabytes.
func librariesOf(f *elf.File) ([]string, bool) {
	dyn := f.SectionByType(elf.SHT_DYNAMIC)
	if dyn == nil {
		return nil, true
	}
	if dyn.Flags&elf.SHF_COMPRESSED != 0 || dyn.Size > maxDynamic || dyn.Size%16 != 0 ||
		dyn.Link == 0 || uint64(dyn.Link) >= uint64(len(f.Sections)) {
		return nil, false
	}
	strtab := f.Sections[dyn.Link]
	if strtab.Type != elf.SHT_STRTAB || strtab.Flags&elf.SHF_COMPRESSED != 0 {
		return nil, false
	}
	// The bytes as they lie in the file, which is what the system's loader
	// reads. Not dyn.Open: that inflates a section by its name (".zdebug").
	entries := make([]byte, dyn.Size)
	if n, _ := dyn.ReadAt(entries, 0); n != len(entries) {
		return nil, false
	}
	var libs []string
	name := make([]byte, maxLibraryName+1) // a name and its end
	for ; len(entries) > 0; entries = entries[16:] {
		switch elf.DynTag(binary.LittleEndian.Uint64(entries)) {
		case elf.DT_NULL:
			return libs, true
		case elf.DT_NEEDED:
			if len(libs) == maxLibraries {
				return nil, false
			}
			// An offset past the table reads nothing, and then has no end.
			n, _ := strtab.ReadAt(name, int64(binary.LittleEndian.Uint64(entries[8:])))
			lib, _, ended := bytes.Cut(name[:n], []byte{0})
			if !ended || !libraryRE.Match(lib) {
				return nil, false
			}
			libs = append(libs, string(lib))
		}
	}
	return libs, true
}
