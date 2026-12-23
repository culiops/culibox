// Package progcheck says what one program file is, from its first bytes: a
// program for Linux and which processor, a script and its interpreter, or a
// program for another system. The file is never run. Read follows no table
// inside it, so a hostile file can only be misnamed. Linked does follow tables,
// to name what a program links to, and reads no more of them than its limits.
package progcheck

import (
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxRead is how much of a file Read looks at. Linux reads the same 256 bytes
// to find a script's interpreter.
const maxRead = 256

// The least a real program of each format holds. A shorter file only happens
// to start with the same bytes.
const (
	elfHeader32   = 52
	elfHeader64   = 64
	machoHeader32 = 28
	machoHeader64 = 32
	fatHeader     = 8
	dosHeader     = 64
)

// maxFatParts tells a Mach-O file for several processors from a Java class:
// both start with 0xcafebabe, then the first has its number of parts and the
// second its version, which is 45 or more.
const maxFatParts = 30

// Kind is the format of a program file.
type Kind string

const (
	ELF    Kind = "elf"
	Script Kind = "script"
	MachO  Kind = "macho"
	PE     Kind = "pe"
	// Other is everything else. It may still run: a shell runs a script that
	// has no #! line.
	Other Kind = "other"
)

// Head is what the start of a program file says.
type Head struct {
	Kind Kind

	// Set for ELF. Machine stays 0 when Data names no byte order.
	Machine elf.Machine
	Class   elf.Class
	Data    elf.Data
	OSABI   elf.OSABI

	// Interp is set for Script and never empty there: the program that runs
	// the script, as the script names it. It is printable, but it is the
	// file's own text: escape it like any other.
	Interp string
	// ViaEnv says how to find Interp. Set: it is a name ("python3") that env
	// looks up, so ask PATH. Not set: it is a path, never ask PATH. Linux
	// takes one without a leading slash from the current folder, so "#!python3"
	// does not find the python3 on PATH. "#!/usr/bin/env /opt/x/python3" is a
	// path too.
	ViaEnv bool
}

// Read says what the program in r is from its first 256 bytes. An error is a
// failed read; a file of no known format is Other.
func Read(r io.ReaderAt) (Head, error) {
	buf := make([]byte, maxRead)
	n, err := r.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return Head{}, err
	}
	b := buf[:n]
	switch {
	case strings.HasPrefix(string(b), elf.ELFMAG):
		return readELF(b), nil
	case strings.HasPrefix(string(b), "#!"):
		if interp, viaEnv := interpreter(string(b[2:]), n == maxRead); interp != "" {
			return Head{Kind: Script, Interp: interp, ViaEnv: viaEnv}, nil
		}
	case isMachO(b):
		return Head{Kind: MachO}, nil
	case strings.HasPrefix(string(b), "MZqFpD"):
		// A Cosmopolitan program: one file that runs on Windows and on Linux.
	case strings.HasPrefix(string(b), "MZ") && n >= dosHeader:
		return Head{Kind: PE}, nil
	}
	return Head{Kind: Other}, nil
}

// readELF reads the header by hand: elf.NewFile also parses the tables the
// header points to, and its documentation says it is not hardened against
// hostile files.
func readELF(b []byte) Head {
	if len(b) < elfHeader32 || (elf.Class(b[elf.EI_CLASS]) == elf.ELFCLASS64 && len(b) < elfHeader64) {
		return Head{Kind: Other}
	}
	h := Head{
		Kind:  ELF,
		Class: elf.Class(b[elf.EI_CLASS]),
		Data:  elf.Data(b[elf.EI_DATA]),
		OSABI: elf.OSABI(b[elf.EI_OSABI]),
	}
	// e_machine is at the same place in both classes, after the 16 bytes of
	// e_ident and the 2 of e_type.
	const machine = elf.EI_NIDENT + 2
	switch h.Data {
	case elf.ELFDATA2LSB:
		h.Machine = elf.Machine(binary.LittleEndian.Uint16(b[machine:]))
	case elf.ELFDATA2MSB:
		h.Machine = elf.Machine(binary.BigEndian.Uint16(b[machine:]))
	}
	return h
}

func isMachO(b []byte) bool {
	if len(b) < fatHeader {
		return false
	}
	big, little := binary.BigEndian.Uint32(b), binary.LittleEndian.Uint32(b)
	switch {
	case big == macho.Magic32 || little == macho.Magic32:
		return len(b) >= machoHeader32
	case big == macho.Magic64 || little == macho.Magic64:
		return len(b) >= machoHeader64
	case big == macho.MagicFat:
		parts := binary.BigEndian.Uint32(b[4:])
		return parts >= 1 && parts <= maxFatParts
	}
	return false
}

// interpreter gives the program a script's first line names, or "" when it
// names none that can be shown, and whether env looks it up on PATH. s is the
// file after "#!"; cut says the file may go on after s.
func interpreter(s string, cut bool) (interp string, viaEnv bool) {
	line, _, ended := strings.Cut(s, "\n")
	if !ended && cut {
		// Linux runs a script with a longer line when the word it needs ends
		// before the cut. This mark sticks to a word that may go on, so the
		// check below refuses that word and no other.
		line += "\x00"
	}
	words := splitWords(strings.TrimSuffix(line, "\r"))
	if len(words) == 0 {
		return "", false
	}
	interp = words[0]
	if interp == "/usr/bin/env" || interp == "/bin/env" {
		if name := envProgram(words[1:]); name != "" {
			// env takes a name with a slash as a path.
			interp, viaEnv = name, !strings.Contains(name, "/")
		}
	}
	// The name is shown on screen. unicode.IsPrint also refuses characters
	// that turn the text direction around.
	notPrint := func(r rune) bool { return !unicode.IsPrint(r) }
	if !utf8.ValidString(interp) || strings.ContainsFunc(interp, notPrint) {
		return "", false
	}
	return interp, viaEnv
}

// envProgram gives the program that env starts with these words, or "" when
// that is not plain to see (another option, quotes, a variable). A wrong guess
// would be shown as a missing program.
func envProgram(words []string) string {
	if len(words) > 0 && strings.HasPrefix(words[0], "-S") {
		words = append(splitWords(words[0][len("-S"):]), words[1:]...)
	}
	for _, w := range words {
		if strings.HasPrefix(w, "-") || strings.ContainsAny(w, `'"\$#`) {
			return ""
		}
		if !strings.Contains(w, "=") {
			return w
		}
	}
	return ""
}

// splitWords splits at spaces and tabs only, as Linux does on this line. Any
// other blank stays in its word, where the check for printable text finds it.
func splitWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '\t' })
}

// Refusal says why the program cannot start on Linux on arch ("amd64" or
// "arm64"): "other_system", "other_arch", or "" when nothing speaks against
// it. Script and Other are never refused.
func (h Head) Refusal(arch string) string {
	switch h.Kind {
	case MachO, PE:
		return "other_system"
	case ELF:
		// The system first: for a FreeBSD arm64 program on amd64, "other_arch"
		// would send the user to the publisher's FreeBSD file for amd64.
		if h.OSABI != elf.ELFOSABI_NONE && h.OSABI != elf.ELFOSABI_LINUX {
			return "other_system"
		}
		if h.Class != elf.ELFCLASS64 || h.Data != elf.ELFDATA2LSB || !runs(arch, h.Machine) {
			return "other_arch"
		}
	}
	return ""
}

func runs(arch string, m elf.Machine) bool {
	switch arch {
	case "amd64":
		return m == elf.EM_X86_64
	case "arm64":
		return m == elf.EM_AARCH64
	}
	return false
}
