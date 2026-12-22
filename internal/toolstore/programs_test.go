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
	nameErr  error
	pathErr  error
	askNames [][]string
	askPaths [][]string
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
	return nil, errors.New("not asked for by a header check")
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
	})
	programs := programsNamed("env", "path", "rel", "mac")
	// These two need no answer from the image.
	rel := programLacks("rel", "python3")
	mac := programRefused("mac", CodeOtherSystem)
	down := errors.New("docker is away\nsaid \x1b[31m\u202e")
	for _, c := range []struct {
		name  string
		image *programImage
		want  []ProgramFact
	}{
		{"both", &programImage{nameErr: down, pathErr: down}, []ProgramFact{rel, mac}},
		{"names", &programImage{nameErr: down}, []ProgramFact{programLacks("path", "/usr/bin/lua"), rel, mac}},
		{"paths", &programImage{pathErr: down}, []ProgramFact{programLacks("env", "ruby"), rel, mac}},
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
