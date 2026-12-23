package toolstore

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode"
)

// programELF is the header of a 64-bit Linux program for one processor, and
// nothing after it.
func programELF(m elf.Machine) string {
	b := make([]byte, 64)
	copy(b, elf.ELFMAG)
	b[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	b[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	binary.LittleEndian.PutUint16(b[18:], uint16(m))
	return string(b)
}

var (
	programAMD64 = programELF(elf.EM_X86_64)
	programARM64 = programELF(elf.EM_AARCH64)
	programMachO = "\xcf\xfa\xed\xfe" + strings.Repeat("\x00", 60)
	programPE    = "MZ" + strings.Repeat("\x00", 62)
)

// programImage is a box image as a list of what it has, and records what it is
// asked. Like the real one it answers no for anything it does not know.
type programImage struct {
	have     []string
	libs     []string
	nameErr  error
	pathErr  error
	libErr   error
	askNames [][]string
	askPaths [][]string
	askLibs  int
}

func (f *programImage) answer(asked []string) map[string]bool {
	m := map[string]bool{}
	for _, a := range asked {
		m[a] = slices.Contains(f.have, a)
	}
	return m
}

func (f *programImage) Has(names []string) (map[string]bool, error) {
	f.askNames = append(f.askNames, names)
	if f.nameErr != nil {
		return nil, f.nameErr
	}
	return f.answer(names), nil
}

func (f *programImage) HasPaths(paths []string) (map[string]bool, error) {
	f.askPaths = append(f.askPaths, paths)
	if f.pathErr != nil {
		return nil, f.pathErr
	}
	return f.answer(paths), nil
}

func (f *programImage) Libraries() (map[string]bool, error) {
	f.askLibs++
	if f.libErr != nil {
		return nil, f.libErr
	}
	m := map[string]bool{}
	for _, l := range f.libs {
		m[l] = true
	}
	return m, nil
}

// programDynamic is a whole 64-bit Linux program for amd64 that asks for this
// loader and these libraries.
func programDynamic(loader string, libs ...string) string {
	strtab := []byte{0}
	var dynamic []elf.Dyn64
	for _, l := range libs {
		dynamic = append(dynamic, elf.Dyn64{Tag: int64(elf.DT_NEEDED), Val: uint64(len(strtab))})
		strtab = append(append(strtab, l...), 0)
	}
	dynamic = append(dynamic, elf.Dyn64{})
	interp := []byte(loader + "\x00")

	// The header, one program header, the loader, the two tables, the sections.
	at := uint64(64 + 56)
	sections := []elf.Section64{{},
		{Type: uint32(elf.SHT_STRTAB), Off: at + uint64(len(interp)), Size: uint64(len(strtab))},
		{Type: uint32(elf.SHT_DYNAMIC), Link: 1, Size: uint64(16 * len(dynamic))},
	}
	sections[2].Off = sections[1].Off + sections[1].Size
	header := elf.Header64{Type: uint16(elf.ET_EXEC), Machine: uint16(elf.EM_X86_64), Version: 1,
		Ehsize: 64, Phoff: 64, Phentsize: 56, Phnum: 1,
		Shoff: sections[2].Off + sections[2].Size, Shentsize: 64, Shnum: 3}
	copy(header.Ident[:], elf.ELFMAG)
	header.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	header.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	header.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	phdr := elf.Prog64{Type: uint32(elf.PT_INTERP), Off: at, Filesz: uint64(len(interp))}

	var b bytes.Buffer
	for _, v := range []any{header, phdr, interp, strtab, dynamic, sections} {
		if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
			panic(err)
		}
	}
	return b.String()
}

// programRel is where programTree puts the tool under its root.
const programRel = "tmp/job/tree"

// programTree writes a tool's files, each executable, and returns the root to
// read them through and the host path of files/.
func programTree(t *testing.T, files map[string]string) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	at := filepath.Join(dir, programRel, filesDir)
	if err := os.MkdirAll(at, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		mustWrite(t, filepath.Join(at, name), content, 0o500)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, at
}

// programsNamed names each program after its file.
func programsNamed(paths ...string) []Program {
	var out []Program
	for _, p := range paths {
		out = append(out, Program{Name: filepath.Base(p), Path: p})
	}
	return out
}

// programRefused and programLacks are the facts wanted for the program at path.
func programRefused(path, code string) ProgramFact {
	return ProgramFact{Program: filepath.Base(path), Path: path, Refuse: code}
}

func programLacks(path, interp string) ProgramFact {
	return ProgramFact{Program: filepath.Base(path), Path: path, Interp: interp}
}

func programNeeds(path, library string) ProgramFact {
	return ProgramFact{Program: filepath.Base(path), Path: path, Library: library}
}

func wantProgramFacts(t *testing.T, root *os.Root, programs []Program, arch Arch, image Facts, want ...ProgramFact) {
	t.Helper()
	got, err := CheckPrograms(root, programRel, programs, string(arch), image)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("facts\n got %+v\nwant %+v", got, want)
	}
}

func TestCheckProgramsRefusesOtherArch(t *testing.T) {
	root, _ := programTree(t, map[string]string{"bin/x86": programAMD64, "arm": programARM64})
	programs := programsNamed("bin/x86", "arm")
	image := &programImage{}
	wantProgramFacts(t, root, programs, ArchAMD64, image, programRefused("arm", CodeOtherArch))
	wantProgramFacts(t, root, programs, ArchARM64, image, programRefused("bin/x86", CodeOtherArch))
	if image.askNames != nil || image.askPaths != nil {
		t.Errorf("the image was asked %q %q for programs that need nothing", image.askNames, image.askPaths)
	}
}

func TestCheckProgramsRefusesMachO(t *testing.T) {
	root, _ := programTree(t, map[string]string{"mac": programMachO, "win.exe": programPE, "ok": programAMD64})
	wantProgramFacts(t, root, programsNamed("mac", "ok", "win.exe"), ArchAMD64, &programImage{},
		programRefused("mac", CodeOtherSystem),
		programRefused("win.exe", CodeOtherSystem))
}

func TestCheckProgramsUnknownInterpreterIsAFact(t *testing.T) {
	root, at := programTree(t, map[string]string{
		"a-env":    "#!/usr/bin/env ruby\n",
		"b-env":    "#!/usr/bin/env -S ruby -w\n",
		"c-path":   "#!/usr/local/bin/lua\n",
		"has-env":  "#!/usr/bin/env python3\n",
		"has-path": "#!/bin/sh\n",
		// The box's PATH has a python3, but Linux looks for this one in the
		// folder the agent happens to be in.
		"rel":     "#!python3\n",
		"rel-dir": "#!bin/tool\n",
		"plain":   "echo a shell runs this one\n",
	})
	if err := os.Symlink("a-env", filepath.Join(at, "link")); err != nil {
		t.Fatal(err)
	}
	image := &programImage{have: []string{"python3", "/bin/sh"}}
	wantProgramFacts(t, root,
		programsNamed("rel", "a-env", "has-env", "c-path", "has-path", "plain", "b-env", "rel-dir", "link"), ArchAMD64, image,
		programLacks("rel", "python3"),
		programLacks("a-env", "ruby"),
		programLacks("c-path", "/usr/local/bin/lua"),
		programLacks("b-env", "ruby"),
		programLacks("rel-dir", "bin/tool"),
		programLacks("link", "ruby"))
	// An ask starts a container, so there is one for all names and one for all
	// paths, each word once.
	if len(image.askNames) != 1 || !slices.Equal(image.askNames[0], []string{"python3", "ruby"}) {
		t.Errorf("asked for names %q", image.askNames)
	}
	if len(image.askPaths) != 1 || !slices.Equal(image.askPaths[0], []string{"/bin/sh", "/usr/local/bin/lua"}) {
		t.Errorf("asked for paths %q", image.askPaths)
	}
}

func TestCheckProgramsInterpreterInTreeIsNoFact(t *testing.T) {
	const own = "/opt/culibox-tools/mytool/1.2.3-0a1b/files/"
	root, at := programTree(t, map[string]string{
		"venv/bin/python3": programAMD64,
		"myrun":            programAMD64,
		"macrun":           programMachO,
		"by-path":          "#!" + own + "venv/bin/python3\n",
		"by-link":          "#!" + own + "py\n",
		"by-name":          "#!/usr/bin/env myrun\n",
		"by-refused":       "#!/usr/bin/env macrun\n",
		"py-arm":           programARM64,
		"by-arm":           "#!" + own + "py-arm\n",
		"by-mac":           "#!" + own + "macrun\n",
		"not-there":        "#!" + own + "venv/bin/python9\n",
		"a-folder":         "#!" + own + "venv\n",
		"no-exec":          "#!" + own + "data\n",
		"climbs":           "#!" + own + "../../../../out\n",
		"link-out":         "#!" + own + "out\n",
		"not-files":        "#!/opt/culibox-tools/mytool/1.2.3-0a1b/bin/myrun\n",
		"bad-vid":          "#!/opt/culibox-tools/mytool/.x/files/myrun\n",
	})
	mustWrite(t, filepath.Join(at, "data"), "x", 0o400)
	// A file that can run beside the tool: neither spelling may reach it.
	mustWrite(t, filepath.Join(at, "../../../../out"), programAMD64, 0o500)
	for name, target := range map[string]string{"py": "venv/bin/python3", "out": "../../../../out"} {
		if err := os.Symlink(target, filepath.Join(at, name)); err != nil {
			t.Fatal(err)
		}
	}
	missing := func(program, rest string) ProgramFact {
		return programLacks(program, own+rest)
	}
	wantProgramFacts(t, root,
		programsNamed("by-name", "by-path", "by-link", "myrun", "macrun", "by-refused", "by-arm", "by-mac", "not-there", "a-folder",
			"no-exec", "climbs", "link-out", "not-files", "bad-vid"), ArchAMD64, &programImage{},
		programRefused("macrun", CodeOtherSystem),
		// A refused program is never added, so nothing can run through it.
		programLacks("by-refused", "macrun"),
		missing("by-arm", "py-arm"),
		missing("by-mac", "macrun"),
		missing("not-there", "venv/bin/python9"),
		missing("a-folder", "venv"),
		missing("no-exec", "data"),
		missing("climbs", "../../../../out"),
		missing("link-out", "out"),
		programLacks("not-files", "/opt/culibox-tools/mytool/1.2.3-0a1b/bin/myrun"),
		programLacks("bad-vid", "/opt/culibox-tools/mytool/.x/files/myrun"))
}

func TestCheckProgramsFactsErrorIsNoFact(t *testing.T) {
	root, _ := programTree(t, map[string]string{
		"env":  "#!/usr/bin/env ruby\n",
		"path": "#!/usr/bin/lua\n",
		"rel":  "#!python3\n",
		"mac":  programMachO,
		"lib":  programDynamic(programLoader, "libgone.so.1"),
	})
	programs := programsNamed("env", "path", "rel", "mac", "lib")
	// These two need no answer from the image.
	rel := programLacks("rel", "python3")
	mac := programRefused("mac", CodeOtherSystem)
	down := errors.New("docker is away\nsaid \x1b[31m\u202e")
	for _, c := range []struct {
		name  string
		image *programImage
		want  []ProgramFact
	}{
		{"all", &programImage{nameErr: down, pathErr: down, libErr: down}, []ProgramFact{rel, mac}},
		{"names", &programImage{nameErr: down, have: []string{programLoader}},
			[]ProgramFact{programLacks("path", "/usr/bin/lua"), rel, mac, programNeeds("lib", "libgone.so.1")}},
		// The loader goes unchecked, the libraries do not.
		{"paths", &programImage{pathErr: down},
			[]ProgramFact{programLacks("env", "ruby"), rel, mac, programNeeds("lib", "libgone.so.1")}},
		{"libraries", &programImage{libErr: down, have: []string{programLoader}},
			[]ProgramFact{programLacks("env", "ruby"), programLacks("path", "/usr/bin/lua"), rel, mac}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			log.SetOutput(&out)
			defer log.SetOutput(os.Stderr)
			wantProgramFacts(t, root, programs, ArchAMD64, c.image, c.want...)
			if text := strings.TrimSuffix(out.String(), "\n"); !programPlain(text) || !strings.Contains(out.String(), "docker is away") {
				t.Errorf("log = %q, want one line with the reason", out.String())
			}
		})
	}
}

// programPlain reports whether text is safe in a log: one line, no control or
// text-direction character.
func programPlain(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) })
}

// A path comes from the download, and Go's file errors hold it as it is.
func TestCheckProgramsErrorsHoldNoRawPath(t *testing.T) {
	const bad = "x\ny\x1b[31m\u202ez"
	root, at := programTree(t, map[string]string{"ok": programAMD64, "shut" + bad: programAMD64})
	if err := os.Mkdir(filepath.Join(at, "dir"+bad), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../out", filepath.Join(at, "link"+bad)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(at, "shut"+bad), 0); err != nil {
		t.Fatal(err)
	}
	check := func(what, rel string, p Program) {
		t.Helper()
		_, err := CheckPrograms(root, rel, []Program{p}, "amd64", &programImage{})
		if err == nil {
			t.Errorf("%s: no error", what)
			return
		}
		var r *Refusal
		if errors.As(err, &r) && !programPlain(r.Detail) {
			t.Errorf("%s: Detail = %q", what, r.Detail)
		}
		if !programPlain(err.Error()) {
			t.Errorf("%s: error = %q", what, err.Error())
		}
	}
	check("missing", programRel, Program{Name: "x", Path: "gone" + bad})
	check("folder", programRel, Program{Name: "x", Path: "dir" + bad})
	check("link out", programRel, Program{Name: "x", Path: "link" + bad})
	check("name", programRel, Program{Name: bad, Path: "ok"})
	check("tree", "tmp/"+bad, Program{Name: "x", Path: "ok"})
	if os.Geteuid() != 0 { // root reads any file
		check("not readable", programRel, Program{Name: "x", Path: "shut" + bad})
	}
}

func TestCheckProgramsReadErrorHoldsNoRawPath(t *testing.T) {
	name := "x\n\x1b\u202e"
	err := programFileError(&fs.PathError{Op: "read", Path: name, Err: syscall.EIO})
	if !errors.Is(err, syscall.EIO) || !programPlain(err.Error()) {
		t.Errorf("err = %q", err)
	}
}

func TestCheckProgramsInterpreterChain(t *testing.T) {
	env := func(name string) string { return "#!/usr/bin/env " + name + "\n" }
	root, _ := programTree(t, map[string]string{
		"a": env("b"), "b": env("c"), "c": env("ruby"), // ruby is not in the box
		"d": env("e"), "e": env("f"), "f": env("python3"),
		"self":   env("self"),
		"ping":   env("pong"),
		"pong":   env("ping"),
		"bash":   env("bash"),
		"twin":   env("twin"),
		"o/twin": programAMD64,
		"by-mac": env("mac"), "by-by-mac": env("by-mac"), "mac": programMachO,
		"by-gone": env("gone"), "gone": "#!/usr/bin/lua\n",
	})
	image := func() *programImage { return &programImage{have: []string{"python3", "bash"}} }
	for _, order := range [][]string{{"a", "b", "c"}, {"c", "b", "a"}, {"b", "c", "a"}} {
		interp := map[string]string{"a": "b", "b": "c", "c": "ruby"}
		var want []ProgramFact
		for _, p := range order {
			want = append(want, programLacks(p, interp[p]))
		}
		wantProgramFacts(t, root, programsNamed(order...), ArchAMD64, image(), want...)
	}
	wantProgramFacts(t, root, programsNamed("d", "e", "f"), ArchAMD64, image())
	wantProgramFacts(t, root, programsNamed("f", "e", "d"), ArchAMD64, image())

	wantProgramFacts(t, root, programsNamed("self"), ArchAMD64, image(), programLacks("self", "self"))
	wantProgramFacts(t, root, programsNamed("ping", "pong"), ArchAMD64, image(),
		programLacks("ping", "pong"), programLacks("pong", "ping"))
	// The box has a bash, so this one does not need itself.
	wantProgramFacts(t, root, programsNamed("bash"), ArchAMD64, image())
	// Only one of the two can be added as "twin", and that must not be the
	// one the script would then run through.
	wantProgramFacts(t, root, programsNamed("twin", "o/twin"), ArchAMD64, image(), programLacks("twin", "twin"))

	wantProgramFacts(t, root, programsNamed("by-by-mac", "by-mac", "mac"), ArchAMD64, image(),
		programLacks("by-by-mac", "by-mac"), programLacks("by-mac", "mac"), programRefused("mac", CodeOtherSystem))
	wantProgramFacts(t, root, programsNamed("by-gone", "gone"), ArchAMD64, image(),
		programLacks("by-gone", "gone"), programLacks("gone", "/usr/bin/lua"))
}

func TestCheckProgramsRefusesABadProgram(t *testing.T) {
	root, at := programTree(t, map[string]string{"ok": programAMD64, "dir/x": programAMD64})
	mustWrite(t, filepath.Join(at, "../../../../out"), programAMD64, 0o500)
	if err := os.Symlink("../../../../out", filepath.Join(at, "link-out")); err != nil {
		t.Fatal(err)
	}
	// Opening a FIFO to read waits for a writer: it must not be opened.
	if err := syscall.Mkfifo(filepath.Join(at, "fifo"), 0o500); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		p    Program
		code string
	}{
		{Program{Name: "a b", Path: "ok"}, CodeBadName},
		{Program{Name: "../ok", Path: "ok"}, CodeBadName},
		{Program{Name: "", Path: "ok"}, CodeBadName},
		{Program{Name: "x", Path: "missing"}, CodeNoProgram},
		{Program{Name: "x", Path: "dir"}, CodeNoProgram},
		{Program{Name: "x", Path: "../../../../out"}, CodeNoProgram},
		{Program{Name: "x", Path: "link-out"}, CodeNoProgram},
		{Program{Name: "x", Path: "fifo"}, CodeNoProgram},
	} {
		got, err := CheckPrograms(root, programRel, []Program{{Name: "ok", Path: "ok"}, c.p}, "amd64", &programImage{})
		if refusedCode(err) != c.code || got != nil {
			t.Errorf("%+v: %v, %v; want code %s", c.p, got, err, c.code)
		}
	}
}

// An image that could not be asked for its processor must not turn into "built
// for another kind of processor".
func TestCheckProgramsUnknownArchIsAnError(t *testing.T) {
	root, _ := programTree(t, map[string]string{"ok": programAMD64})
	for _, arch := range []string{"", "x86_64"} {
		got, err := CheckPrograms(root, programRel, programsNamed("ok"), arch, &programImage{})
		if err == nil || refusedCode(err) != "" || got != nil {
			t.Errorf("arch %q: %v, %v; want an error that is no refusal", arch, got, err)
		}
	}
}

const programLoader = "/lib64/ld-linux-x86-64.so.2"

func TestCheckProgramsMissingLibraryIsAFact(t *testing.T) {
	const musl = "/lib/ld-musl-x86_64.so.1"
	env := func(name string) string { return "#!/usr/bin/env " + name + "\n" }
	root, at := programTree(t, map[string]string{
		"fine": programDynamic(programLoader, "libc.so.6", "libz.so.1"),
		// Only the first of the two it lacks is named.
		"ssl": programDynamic(programLoader, "libc.so.6", "libssl.so.3", "libcrypto.so.3"),
		// The loader comes before any library.
		"musl":    programDynamic(musl, "libc.musl-x86_64.so.1"),
		"shared":  programDynamic(programLoader, "libssl.so.3"),
		"static":  programAMD64,
		"a-env":   env("ssl"),
		"b-env":   env("a-env"),
		"c-env":   env("shared"),
		"d-env":   env("fine"),
		"arm-lib": programARM64,
	})
	// A file that can run is what a loader of the tool's own must be.
	mustWrite(t, filepath.Join(at, "o-ssl"), programDynamic(programLoader, "libssl.so.3"), 0o500)
	image := &programImage{have: []string{programLoader, "shared"}, libs: []string{"libc.so.6", "libz.so.1"}}
	wantProgramFacts(t, root,
		programsNamed("fine", "ssl", "musl", "shared", "static", "a-env", "b-env", "c-env", "d-env", "arm-lib", "o-ssl"),
		ArchAMD64, image,
		programNeeds("ssl", "libssl.so.3"),
		programNeeds("musl", musl),
		programNeeds("shared", "libssl.so.3"),
		// A script cannot run through a program that will not start. c-env can:
		// the box has a "shared" of its own.
		programLacks("a-env", "ssl"),
		programLacks("b-env", "a-env"),
		programRefused("arm-lib", CodeOtherArch),
		programNeeds("o-ssl", "libssl.so.3"))
	// One ask for all paths, loaders among them, and one for the libraries.
	if len(image.askPaths) != 1 || !slices.Equal(image.askPaths[0], []string{musl, programLoader}) {
		t.Errorf("asked for paths %q", image.askPaths)
	}
	if image.askLibs != 1 {
		t.Errorf("asked %d times for the libraries", image.askLibs)
	}
}

func TestCheckProgramsOwnLibraryIsNoFact(t *testing.T) {
	const own = "/opt/culibox-tools/mytool/1.2.3-0a1b/files/"
	root, at := programTree(t, map[string]string{
		"run":                  programDynamic(programLoader, "libdeep.so.1", "liblink.so.2"),
		"by-own-loader":        programDynamic(own+"lib/ld.so", "libdeep.so.1"),
		"a/b/libdeep.so.1":     "x",
		"lib/ld.so":            programAMD64,
		"real/liblink.so.2.0":  "x",
		"dir.so.3/placeholder": "x",
	})
	if err := os.Symlink("liblink.so.2.0", filepath.Join(at, "real/liblink.so.2")); err != nil {
		t.Fatal(err)
	}
	image := &programImage{have: []string{programLoader}}
	wantProgramFacts(t, root, programsNamed("run", "by-own-loader"), ArchAMD64, image)
	// The tool has them all, so there is nothing to ask the image about.
	if image.askLibs != 0 || len(image.askPaths) != 1 || !slices.Equal(image.askPaths[0], []string{programLoader}) {
		t.Errorf("asked %d times for the libraries, and for paths %q", image.askLibs, image.askPaths)
	}

	// A folder of that name is no library, and nothing behind a link is in the
	// tool.
	mustWrite(t, filepath.Join(at, "needs"), programDynamic(programLoader, "dir.so.3"), 0o500)
	mustWrite(t, filepath.Join(at, "far"), programDynamic(programLoader, "libfar.so.4"), 0o500)
	out := filepath.Join(at, "../../../../outside")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(out, "libfar.so.4"), "x", 0o400)
	if err := os.Symlink("../../../../outside", filepath.Join(at, "out")); err != nil {
		t.Fatal(err)
	}
	wantProgramFacts(t, root, programsNamed("needs", "far"), ArchAMD64, image,
		programNeeds("needs", "dir.so.3"), programNeeds("far", "libfar.so.4"))
}

// A tree with more in it than a tool may hold is not walked to its end, and then
// nobody knows what it carries.
func TestCheckProgramsTreeTooBigIsNoFact(t *testing.T) {
	root, _ := programTree(t, map[string]string{
		"run": programDynamic(programLoader, "libgone.so.1"), "b": "x", "c": "x",
	})
	image := &programImage{have: []string{programLoader}}
	defer func(n int) { maxTreeNames = n }(maxTreeNames)
	maxTreeNames = 3
	wantProgramFacts(t, root, programsNamed("run"), ArchAMD64, image, programNeeds("run", "libgone.so.1"))

	maxTreeNames = 2
	image.askLibs = 0
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	wantProgramFacts(t, root, programsNamed("run"), ArchAMD64, image)
	if text := strings.TrimSuffix(out.String(), "\n"); !strings.Contains(text, "more than 2 files") || !programPlain(text) || image.askLibs != 0 {
		t.Errorf("log = %q, asked %d times; want one line and no ask", out.String(), image.askLibs)
	}
	// No file name of the tool, which is the download's own text.
	if strings.Contains(out.String(), "run") {
		t.Errorf("log = %q names a file of the tool", out.String())
	}
}

// A name with anything odd in it is no fact, and is printed nowhere.
func TestCheckProgramsHostileLibraryNameIsNoFact(t *testing.T) {
	root, _ := programTree(t, map[string]string{
		"run":    programDynamic(programLoader, "libgone.so.1", "x\n\x1b[31m\u202e"),
		"loader": programDynamic("/lib/x\x1b[31m", "libgone.so.1"),
	})
	image := &programImage{}
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	wantProgramFacts(t, root, programsNamed("run", "loader"), ArchAMD64, image)
	if out.Len() != 0 || image.askPaths != nil || image.askLibs != 0 {
		t.Errorf("log %q, paths %q, %d asks for libraries", out.String(), image.askPaths, image.askLibs)
	}
}

// The walk is a plain function: a look through a tree needs no store.
func TestWalkNeedsNoStore(t *testing.T) {
	root, at := programTree(t, map[string]string{"a/b": "x"})
	if err := os.Symlink("a", filepath.Join(at, "link")); err != nil {
		t.Fatal(err)
	}
	files, err := root.OpenRoot(programRel + "/" + filesDir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	var visited, called []string
	err = walk(files, "top", func(rel string) { visited = append(visited, rel) },
		func(_ *os.Root, name string, _ fs.FileMode) error {
			called = append(called, name)
			return nil
		})
	slices.Sort(visited)
	slices.Sort(called)
	if err != nil || !slices.Equal(visited, []string{"top/a", "top/a/b", "top/link"}) || !slices.Equal(called, []string{"a", "b", "link"}) {
		t.Errorf("visited %q, called %q, %v", visited, called, err)
	}
}

// However many programs a download has, one check keeps only so many names.
func TestCheckProgramsBoundsTheNamesItKeeps(t *testing.T) {
	root, _ := programTree(t, map[string]string{
		// With the loader, which counts too: 2, 3 and 2 names.
		"a": programDynamic(programLoader, "liba.so"),
		"b": programDynamic(programLoader, "libb1.so", "libb2.so"),
		"c": programDynamic(programLoader, "libc1.so"),
		"s": "#!/usr/bin/env ruby\n",
	})
	programs := programsNamed("a", "b", "c", "s")
	a, b := programNeeds("a", "liba.so"), programNeeds("b", "libb1.so")
	c, s := programNeeds("c", "libc1.so"), programLacks("s", "ruby")
	defer func(n int) { maxLinkedNames = n }(maxLinkedNames)
	for _, tc := range []struct {
		budget int
		want   []ProgramFact
		logged bool
	}{
		{7, []ProgramFact{a, b, c, s}, false},
		{5, []ProgramFact{a, b, s}, true},
		// c would fit in what is left, but nothing after the one that did not is
		// read.
		{4, []ProgramFact{a, s}, true},
		{0, []ProgramFact{s}, true},
	} {
		maxLinkedNames = tc.budget
		var out bytes.Buffer
		log.SetOutput(&out)
		image := &programImage{have: []string{programLoader}}
		wantProgramFacts(t, root, programs, ArchAMD64, image, tc.want...)
		log.SetOutput(os.Stderr)
		text := strings.TrimSuffix(out.String(), "\n")
		if (text != "") != tc.logged || (tc.logged && (!strings.Contains(text, "the rest are not checked") || !programPlain(text))) {
			t.Errorf("budget %d: log = %q", tc.budget, out.String())
		}
	}
}
