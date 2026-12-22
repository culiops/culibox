package toolstore

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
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
	wantProgramFacts(t, root, programs, ArchAMD64, image, ProgramFact{Program: "arm", Refuse: CodeOtherArch})
	wantProgramFacts(t, root, programs, ArchARM64, image, ProgramFact{Program: "x86", Refuse: CodeOtherArch})
	if image.askNames != nil || image.askPaths != nil {
		t.Errorf("the image was asked %q %q for programs that need nothing", image.askNames, image.askPaths)
	}
}

func TestCheckProgramsRefusesMachO(t *testing.T) {
	root, _ := programTree(t, map[string]string{"mac": programMachO, "win.exe": programPE, "ok": programAMD64})
	wantProgramFacts(t, root, programsNamed("mac", "ok", "win.exe"), ArchAMD64, &programImage{},
		ProgramFact{Program: "mac", Refuse: CodeOtherSystem},
		ProgramFact{Program: "win.exe", Refuse: CodeOtherSystem})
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
		ProgramFact{Program: "rel", Interp: "python3"},
		ProgramFact{Program: "a-env", Interp: "ruby"},
		ProgramFact{Program: "c-path", Interp: "/usr/local/bin/lua"},
		ProgramFact{Program: "b-env", Interp: "ruby"},
		ProgramFact{Program: "rel-dir", Interp: "bin/tool"},
		ProgramFact{Program: "link", Interp: "ruby"})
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
		return ProgramFact{Program: program, Interp: own + rest}
	}
	wantProgramFacts(t, root,
		programsNamed("by-name", "by-path", "by-link", "myrun", "macrun", "by-refused", "not-there", "a-folder",
			"no-exec", "climbs", "link-out", "not-files", "bad-vid"), ArchAMD64, &programImage{},
		ProgramFact{Program: "macrun", Refuse: CodeOtherSystem},
		// A refused program is never added, so nothing can run through it.
		ProgramFact{Program: "by-refused", Interp: "macrun"},
		missing("not-there", "venv/bin/python9"),
		missing("a-folder", "venv"),
		missing("no-exec", "data"),
		missing("climbs", "../../../../out"),
		missing("link-out", "out"),
		ProgramFact{Program: "not-files", Interp: "/opt/culibox-tools/mytool/1.2.3-0a1b/bin/myrun"},
		ProgramFact{Program: "bad-vid", Interp: "/opt/culibox-tools/mytool/.x/files/myrun"})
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
	rel := ProgramFact{Program: "rel", Interp: "python3"}
	mac := ProgramFact{Program: "mac", Refuse: CodeOtherSystem}
	down := errors.New("docker is away")
	for _, c := range []struct {
		name  string
		image *programImage
		want  []ProgramFact
	}{
		{"both", &programImage{nameErr: down, pathErr: down}, []ProgramFact{rel, mac}},
		{"names", &programImage{nameErr: down}, []ProgramFact{{Program: "path", Interp: "/usr/bin/lua"}, rel, mac}},
		{"paths", &programImage{pathErr: down}, []ProgramFact{{Program: "env", Interp: "ruby"}, rel, mac}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			log.SetOutput(&out)
			defer log.SetOutput(os.Stderr)
			wantProgramFacts(t, root, programs, ArchAMD64, c.image, c.want...)
			if strings.Count(out.String(), "\n") != 1 || !strings.Contains(out.String(), "docker is away") {
				t.Errorf("log = %q, want one line with the reason", out.String())
			}
		})
	}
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
