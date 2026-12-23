package progcheck

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// elfHead is a 64-byte ELF header: only the fields Read looks at are set.
func elfHead(class elf.Class, data elf.Data, osabi elf.OSABI, machine elf.Machine) []byte {
	b := make([]byte, 64)
	copy(b, elf.ELFMAG)
	b[elf.EI_CLASS] = byte(class)
	b[elf.EI_DATA] = byte(data)
	b[elf.EI_OSABI] = byte(osabi)
	if data == elf.ELFDATA2MSB {
		binary.BigEndian.PutUint16(b[18:], uint16(machine))
	} else {
		binary.LittleEndian.PutUint16(b[18:], uint16(machine))
	}
	return b
}

// withZeros is start followed by zeros, 64 bytes in all.
func withZeros(start ...byte) []byte {
	return append(start, make([]byte, 64-len(start))...)
}

type headCase struct {
	name  string
	file  []byte
	want  Head
	amd64 string // Refusal on each processor
	arm64 string
}

func headCases() []headCase {
	const (
		c32, c64 = elf.ELFCLASS32, elf.ELFCLASS64
		le, be   = elf.ELFDATA2LSB, elf.ELFDATA2MSB
		sysv     = elf.ELFOSABI_NONE
		linux    = elf.ELFOSABI_LINUX
		freebsd  = elf.ELFOSABI_FREEBSD
		x86      = elf.EM_X86_64
		arm      = elf.EM_AARCH64
		arch     = "other_arch"
		system   = "other_system"
	)
	elfCase := func(name string, class elf.Class, data elf.Data, osabi elf.OSABI, m elf.Machine, amd64, arm64 string) headCase {
		return headCase{name, elfHead(class, data, osabi, m),
			Head{Kind: ELF, Machine: m, Class: class, Data: data, OSABI: osabi}, amd64, arm64}
	}
	script := func(name, text, interp string) headCase {
		return headCase{name, []byte(text), Head{Kind: Script, Interp: interp}, "", ""}
	}
	// env is a script whose interpreter env looks up on PATH.
	env := func(name, text, interp string) headCase {
		return headCase{name, []byte(text), Head{Kind: Script, Interp: interp, ViaEnv: true}, "", ""}
	}
	other := func(name string, file []byte) headCase {
		return headCase{name, file, Head{Kind: Other}, "", ""}
	}
	foreign := func(name string, kind Kind, file []byte) headCase {
		return headCase{name, file, Head{Kind: kind}, system, system}
	}

	// "#!/" and "\n" are 4 of the bytes of the longest line that is read.
	longest := strings.Repeat("a", maxRead-4)
	long := strings.Repeat("a", 300)
	noByteOrder := elfHead(c64, elf.ELFDATANONE, sysv, x86)

	return []headCase{
		elfCase("elf amd64", c64, le, sysv, x86, "", arch),
		elfCase("elf amd64, linux osabi", c64, le, linux, x86, "", arch),
		elfCase("elf arm64", c64, le, sysv, arm, arch, ""),
		elfCase("elf 386", c32, le, sysv, elf.EM_386, arch, arch),
		elfCase("elf x32: amd64 machine, 32-bit", c32, le, sysv, x86, arch, arch),
		elfCase("elf big-endian arm64", c64, be, sysv, arm, arch, arch),
		elfCase("elf big-endian s390x", c64, be, sysv, elf.EM_S390, arch, arch),
		elfCase("elf freebsd", c64, le, freebsd, x86, system, system),
		elfCase("elf freebsd arm64", c64, le, freebsd, arm, system, system),
		elfCase("elf no class", elf.ELFCLASSNONE, le, sysv, x86, arch, arch),
		{"elf no byte order", noByteOrder, Head{Kind: ELF, Class: c64}, arch, arch},
		{"elf 32-bit, 52 bytes", elfHead(c32, le, sysv, elf.EM_ARM)[:52],
			Head{Kind: ELF, Machine: elf.EM_ARM, Class: c32, Data: le}, arch, arch},
		other("elf 64-bit cut short", elfHead(c64, le, sysv, arm)[:63]),
		other("elf 32-bit cut short", elfHead(c32, le, sysv, elf.EM_ARM)[:51]),
		other("elf magic only", []byte(elf.ELFMAG)),

		foreign("macho 64-bit little-endian", MachO, withZeros(0xcf, 0xfa, 0xed, 0xfe)),
		foreign("macho 32-bit little-endian", MachO, withZeros(0xce, 0xfa, 0xed, 0xfe)),
		foreign("macho 64-bit big-endian", MachO, withZeros(0xfe, 0xed, 0xfa, 0xcf)),
		foreign("macho 32-bit big-endian", MachO, withZeros(0xfe, 0xed, 0xfa, 0xce)),
		foreign("macho fat, 2 parts", MachO, withZeros(0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 2)),
		foreign("macho fat, 30 parts", MachO, withZeros(0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 30)),
		other("macho fat, no parts", withZeros(0xca, 0xfe, 0xba, 0xbe)),
		other("java class, version 45", withZeros(0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 45)),
		other("java class, version 65", withZeros(0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 65)),
		other("macho thin cut short", withZeros(0xcf, 0xfa, 0xed, 0xfe)[:31]),
		other("macho fat cut short", []byte{0xca, 0xfe, 0xba, 0xbe, 0, 0, 0}),

		foreign("pe", PE, withZeros('M', 'Z')),
		other("cosmopolitan program", withZeros([]byte("MZqFpD='\n")...)),
		other("pe cut short", withZeros('M', 'Z')[:63]),

		script("path", "#!/bin/sh\necho hi\n", "/bin/sh"),
		script("path with an argument", "#!/bin/sh -e\n", "/bin/sh"),
		script("spaces and tabs", "#! \t/bin/sh\t-e\n", "/bin/sh"),
		script("no newline at the end", "#!/bin/sh", "/bin/sh"),
		env("CRLF", "#!/usr/bin/env python3\r\nprint()\r\n", "python3"),
		script("path, CRLF", "#!/bin/sh\r\n", "/bin/sh"),
		script("relative path stays as written", "#!bin/tool\n", "bin/tool"),
		env("env", "#!/usr/bin/env python3\n", "python3"),
		env("/bin/env", "#!/bin/env python3\n", "python3"),
		script("/bin/env alone", "#!/bin/env\n", "/bin/env"),
		// Linux hands env "python3 -u" as one word, so this script does not
		// start. Its interpreter is still python3.
		env("env with an argument, no -S", "#!/usr/bin/env python3 -u\n", "python3"),
		script("name without env", "#!python3\n", "python3"),
		script("env with a path", "#!/usr/bin/env /opt/x/python3\n", "/opt/x/python3"),
		env("env -S", "#!/usr/bin/env -S node --no-warnings\n", "node"),
		env("env -S, joined", "#!/usr/bin/env -Snode --no-warnings\n", "node"),
		env("env -S with a variable", "#!/usr/bin/env -S A=b node\n", "node"),
		env("env -S with two variables", "#!/usr/bin/env -S A=b C= node -x\n", "node"),
		// No name that is plain to see: env itself is what the system starts.
		script("env alone", "#!/usr/bin/env\n", "/usr/bin/env"),
		script("env -S alone", "#!/usr/bin/env -S\n", "/usr/bin/env"),
		script("env -S, only a variable", "#!/usr/bin/env -S A=b\n", "/usr/bin/env"),
		script("env -S with another option", "#!/usr/bin/env -S -i node\n", "/usr/bin/env"),
		script("env -S with a quoted variable", "#!/usr/bin/env -S A='b c' node\n", "/usr/bin/env"),
		script("env -S with a variable as the name", "#!/usr/bin/env -S ${SHELL}\n", "/usr/bin/env"),
		script("cut line, blank after the path", "#!/bin/sh "+long, "/bin/sh"),
		script("cut line, tab after the path", "#!/bin/sh\t"+long, "/bin/sh"),
		script("cut line, blank is the last byte read", "#!/"+longest+" "+long, "/"+longest),
		env("cut line, blank after env's program", "#!/usr/bin/env -S node "+long, "node"),
		script("cut line, env with another option", "#!/usr/bin/env -S -i node "+long, "/usr/bin/env"),
		other("cut line in env's program", []byte("#!/usr/bin/env "+long)),
		other("cut line in env's program, joined", []byte("#!/usr/bin/env -S"+long)),
		other("cut line, only blanks", []byte("#!"+strings.Repeat(" ", 300)+"/bin/sh\n")),
		script("longest line", "#!/"+longest+"\n", "/"+longest),

		other("line one byte too long", []byte("#!/"+longest+"a\n")),
		other("256 bytes with no line end", []byte("#!/"+longest+"a")),
		other("300-byte line", []byte("#!/"+strings.Repeat("a", 296)+"\n")),
		other("no interpreter", []byte("#!\necho hi\n")),
		other("no interpreter, spaces", []byte("#!  \r\n")),
		other("control character", []byte("#!/bin/\x1b[31msh\n")),
		other("control character after env", []byte("#!/usr/bin/env py\x00thon\n")),
		other("text direction character", []byte("#!/bin/\u202esh\n")),
		other("not UTF-8", []byte("#!/bin/\xffsh\n")),

		other("script with no first line", []byte("echo hi\n")),
		other("empty", nil),
		other("3 bytes", []byte{0x7f, 'E', 'L'}),
		other("1 byte", []byte("#")),
	}
}

func TestReadHead(t *testing.T) {
	for _, c := range headCases() {
		t.Run(c.name, func(t *testing.T) {
			got, err := Read(bytes.NewReader(c.file))
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("Read = %+v, want %+v", got, c.want)
			}
			if r := got.Refusal("amd64"); r != c.amd64 {
				t.Errorf("Refusal(amd64) = %q, want %q", r, c.amd64)
			}
			if r := got.Refusal("arm64"); r != c.arm64 {
				t.Errorf("Refusal(arm64) = %q, want %q", r, c.arm64)
			}
		})
	}
}

// An architecture this package does not know runs no ELF: a wrong "yes" would
// show a program as ready that cannot start.
func TestReadHeadRefusalUnknownArch(t *testing.T) {
	h := Head{Kind: ELF, Machine: elf.EM_X86_64, Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB}
	for _, arch := range []string{"", "x86_64", "riscv64"} {
		if r := h.Refusal(arch); r != "other_arch" {
			t.Errorf("Refusal(%q) = %q, want other_arch", arch, r)
		}
	}
}

// The made headers above could share a wrong offset with Read. This test's own
// program is a real one, and on Linux debug/elf says what it is.
func TestReadHeadRealProgram(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := Read(f)
	if err != nil {
		t.Fatal(err)
	}
	switch runtime.GOOS {
	case "linux":
		e, err := elf.NewFile(f)
		if err != nil {
			t.Fatal(err)
		}
		want := Head{Kind: ELF, Machine: e.Machine, Class: e.Class, Data: e.Data, OSABI: e.OSABI}
		if got != want {
			t.Errorf("Read = %+v, want %+v", got, want)
		}
		if r := got.Refusal(runtime.GOARCH); r != "" {
			t.Errorf("Refusal(%s) = %q, want none", runtime.GOARCH, r)
		}
	case "darwin":
		if got.Kind != MachO || got.Refusal(runtime.GOARCH) != "other_system" {
			t.Errorf("Read = %+v, want a refused Mach-O", got)
		}
	default:
		t.Skip("no expectation for " + runtime.GOOS)
	}
}

// readerAt records how far a caller reads, and can fail.
type readerAt struct {
	r   io.ReaderAt
	end int64
	err error
}

func (r *readerAt) ReadAt(p []byte, off int64) (int, error) {
	r.end = max(r.end, off+int64(len(p)))
	if r.err != nil {
		return 0, r.err
	}
	return r.r.ReadAt(p, off)
}

func TestReadHeadReadsOnlyTheStart(t *testing.T) {
	r := &readerAt{r: bytes.NewReader(bytes.Repeat([]byte("#!/bin/sh "), 1000))}
	if _, err := Read(r); err != nil {
		t.Fatal(err)
	}
	if r.end > 256 {
		t.Errorf("read up to byte %d, want at most 256", r.end)
	}
}

func TestReadHeadError(t *testing.T) {
	bad := errors.New("disk error")
	if _, err := Read(&readerAt{err: bad}); !errors.Is(err, bad) {
		t.Errorf("err = %v, want %v", err, bad)
	}
}

func FuzzReadHead(f *testing.F) {
	for _, c := range headCases() {
		f.Add(c.file)
	}
	f.Fuzz(func(t *testing.T, file []byte) {
		h, err := Read(bytes.NewReader(file))
		if err != nil {
			t.Fatal(err)
		}
		if (h.Kind == Script) != (h.Interp != "") {
			t.Errorf("Kind %q with Interp %q", h.Kind, h.Interp)
		}
		notPrint := func(r rune) bool { return !unicode.IsPrint(r) }
		if !utf8.ValidString(h.Interp) || strings.ContainsFunc(h.Interp, notPrint) {
			t.Errorf("Interp %q is not printable UTF-8", h.Interp)
		}
		if h.ViaEnv && (h.Interp == "" || strings.Contains(h.Interp, "/")) {
			t.Errorf("ViaEnv with Interp %q, which is not a name", h.Interp)
		}
		for _, arch := range []string{"amd64", "arm64"} {
			r := h.Refusal(arch)
			switch h.Kind {
			case Script, Other:
				if r != "" {
					t.Errorf("Kind %q refused: %q", h.Kind, r)
				}
			case MachO, PE:
				if r != "other_system" {
					t.Errorf("Kind %q: Refusal = %q", h.Kind, r)
				}
			case ELF:
				if r != "" && r != "other_arch" && r != "other_system" {
					t.Errorf("Refusal = %q", r)
				}
			default:
				t.Errorf("Kind %q", h.Kind)
			}
		}
	})
}
