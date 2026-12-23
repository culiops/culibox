package library

import (
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// finvWrite makes a file of the folder with exactly this mode (the umask does
// not apply).
func finvWrite(t *testing.T, dir, rel, body string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

// inventoryFolder is readFolder and inventory of the folder p in one.
func inventoryFolder(p string, probe func(names []string) (map[string]bool, error), arch string) (FolderInventory, error) {
	d, err := readFolder(p)
	if err != nil {
		return d.inv, err
	}
	return d.inventory(probe, arch), nil
}

// finvRun is inventoryFolder of dir for an amd64 box whose image has nothing.
func finvRun(t *testing.T, dir string) FolderInventory {
	t.Helper()
	inv, err := inventoryFolder(dir, finvImage(nil), "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// finvImage is a probe of an image that resolves only these names.
func finvImage(has []string) func([]string) (map[string]bool, error) {
	return func(names []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, n := range names {
			out[n] = slices.Contains(has, n)
		}
		return out, nil
	}
}

func finvProgram(t *testing.T, inv FolderInventory, name string) Program {
	t.Helper()
	for _, p := range inv.Programs {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no program %q in %+v", name, inv.Programs)
	return Program{}
}

func TestInventoryPrograms(t *testing.T) {
	dir := t.TempDir()
	finvWrite(t, dir, "run", "#!/bin/sh\n", 0o755)
	finvWrite(t, dir, "group-only", "x", 0o610)
	finvWrite(t, dir, ".hidden", "x", 0o700)
	finvWrite(t, dir, "notes.txt", "x", 0o644)
	finvWrite(t, dir, "sub/deeper", "x", 0o755)
	if err := os.Symlink("run", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []string{".hidden", "group-only", "run"}

	var got []string
	for _, p := range finvRun(t, dir).Programs {
		got = append(got, p.Name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("inventoryFolder programs = %q, want %q", got, want)
	}
	names, err := FolderPrograms(dir)
	if err != nil || !slices.Equal(names, want) {
		t.Errorf("FolderPrograms = %q, %v, want %q", names, err, want)
	}
}

func TestInventoryEmptyAndMissing(t *testing.T) {
	dir := t.TempDir()
	inv, err := inventoryFolder(dir, func([]string) (map[string]bool, error) {
		t.Error("the image was asked about an empty folder")
		return nil, nil
	}, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"programs":[],"links":[],"secrets":[],"probe_failed":false,"partial":false,"secrets_partial":false}`; string(b) != want {
		t.Errorf("json = %s, want %s", b, want)
	}
	if names, err := FolderPrograms(dir); err != nil || names == nil || len(names) != 0 {
		t.Errorf("FolderPrograms of an empty folder = %#v, %v", names, err)
	}

	gone := filepath.Join(dir, "gone")
	if _, err := inventoryFolder(gone, nil, "linux/amd64"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("inventoryFolder of a missing folder: %v", err)
	}
	if _, err := FolderPrograms(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("FolderPrograms of a missing folder: %v", err)
	}
}

func TestInventoryInterp(t *testing.T) {
	long := strings.Repeat("a", 300)
	cases := []struct{ name, body, interp string }{
		{"plain", "#!/bin/bash\necho\n", "/bin/bash"},
		{"spaced", "#! /usr/bin/python3 -u\n", "/usr/bin/python3"},
		{"env", "#!/usr/bin/env python3\n", "python3"},
		{"env-s", "#!/usr/bin/env -S node --no-warnings\n", "node"},
		{"crlf", "#!/bin/sh\r\necho\r\n", "/bin/sh"},
		{"none", "echo hello\n", ""},
		{"long-args", "#!/bin/sh " + long + "\n", "/bin/sh"},
		{"long-word", "#!/" + long + "\n", ""},
	}
	dir := t.TempDir()
	for _, c := range cases {
		finvWrite(t, dir, c.name, c.body, 0o755)
	}
	inv := finvRun(t, dir)
	for _, c := range cases {
		p := finvProgram(t, inv, c.name)
		if p.Interp != c.interp {
			t.Errorf("%s: interp = %q, want %q", c.name, p.Interp, c.interp)
		}
		if c.interp == "" && p.InterpInBox != nil {
			t.Errorf("%s: claims %v about no interpreter", c.name, *p.InterpInBox)
		}
	}
}

// finvELF is the header of a 64-bit little-endian ELF program for m.
func finvELF(m elf.Machine) string {
	b := make([]byte, 64)
	copy(b, elf.ELFMAG)
	b[elf.EI_CLASS], b[elf.EI_DATA] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB)
	binary.LittleEndian.PutUint16(b[18:], uint16(m))
	return string(b)
}

func TestInventoryOtherSystem(t *testing.T) {
	pad := func(head string) string { return head + strings.Repeat("\x00", 64-len(head)) }
	dir := t.TempDir()
	finvWrite(t, dir, "amd", finvELF(elf.EM_X86_64), 0o755)
	finvWrite(t, dir, "arm", finvELF(elf.EM_AARCH64), 0o755)
	finvWrite(t, dir, "macho", pad("\xcf\xfa\xed\xfe"), 0o755)
	finvWrite(t, dir, "fat", pad("\xca\xfe\xba\xbe\x00\x00\x00\x02"), 0o755)
	finvWrite(t, dir, "java", pad("\xca\xfe\xba\xbe\x00\x00\x00\x41"), 0o755)
	finvWrite(t, dir, "pe", pad("MZ"), 0o755)
	finvWrite(t, dir, "script", "#!/bin/sh\n", 0o755)

	for _, c := range []struct {
		arch  string
		other []string
	}{
		{"linux/amd64", []string{"arm", "fat", "macho", "pe"}},
		{"linux/arm64", []string{"amd", "fat", "macho", "pe"}},
		// An image of unknown architecture: nothing is claimed.
		{"", nil},
		{"linux/riscv64", nil},
	} {
		inv, err := inventoryFolder(dir, finvImage(nil), c.arch)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range inv.Programs {
			if p.OtherSystem {
				got = append(got, p.Name)
			}
		}
		if !slices.Equal(got, c.other) {
			t.Errorf("%q: other system = %q, want %q", c.arch, got, c.other)
		}
	}
}

func TestInventoryLinks(t *testing.T) {
	dir := t.TempDir()
	finvWrite(t, dir, "real", "x", 0o755)
	links := map[string]string{
		"a-inside":     "real",
		"b-dots":       "sub/../real",
		"c-outside":    "../elsewhere",
		"d-absolute":   "/etc/hostname",
		"e-abs-inside": filepath.Join(dir, "real"),
		"f-sibling":    dir + "-other/real",
		"g-self":       ".",
		"h-parent":     "..",
		"i-dot-name":   "..hidden",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	outside := map[string]bool{"c-outside": true, "d-absolute": true, "f-sibling": true, "h-parent": true}

	got := finvRun(t, dir).Links
	if len(got) != len(links) {
		t.Fatalf("links = %+v", got)
	}
	if !sort.SliceIsSorted(got, func(i, j int) bool { return got[i].Name < got[j].Name }) {
		t.Errorf("links are not sorted: %+v", got)
	}
	// Where a link inside the folder leads, to open it by.
	file := map[string]string{"a-inside": "real", "b-dots": "real", "e-abs-inside": "real", "g-self": ".", "i-dot-name": "..hidden"}
	for _, l := range got {
		if want := (Link{Name: l.Name, Target: links[l.Name], Outside: outside[l.Name], File: file[l.Name]}); l != want {
			t.Errorf("link = %+v, want %+v", l, want)
		}
	}
}

// finvToken is built at run time so no scanner reads it in this file.
func finvToken() string { return "gh" + "p_" + strings.Repeat("a", 36) }

func finvSecrets(t *testing.T, dir string) map[string][2]bool {
	t.Helper()
	got := map[string][2]bool{}
	for _, s := range finvRun(t, dir).Secrets {
		if s.File != s.Path {
			t.Errorf("secret %q: file %q", s.Path, s.File)
		}
		got[s.Path] = [2]bool{s.ByName, s.ByContent}
	}
	return got
}

func TestInventorySecrets(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	finvWrite(t, outside, "hidden.txt", finvToken(), 0o644)

	finvWrite(t, dir, ".env", "A=1\n", 0o644)
	finvWrite(t, dir, "deploy.sh", "#!/bin/sh\nTOKEN_IS="+finvToken()+"\n", 0o755)
	finvWrite(t, dir, "credentials", finvToken(), 0o600)
	finvWrite(t, dir, "sub/key.pem", "x", 0o644)
	finvWrite(t, dir, "sub/conf", "see "+finvToken(), 0o644)
	finvWrite(t, dir, "sub/two/deeper.pem", finvToken(), 0o644)
	finvWrite(t, dir, "plain", "nothing here\n", 0o644)
	// Only the first 1 MiB of a file is read.
	finvWrite(t, dir, "early", strings.Repeat(" ", 1<<19)+finvToken(), 0o644)
	finvWrite(t, dir, "late", strings.Repeat(" ", 1<<20)+finvToken(), 0o644)
	// Links are never read, to a file or to a folder.
	if err := os.Symlink(filepath.Join(outside, "hidden.txt"), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "linked-folder")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.pem"), 0o644); err != nil {
		t.Fatal(err)
	}

	want := map[string][2]bool{
		".env":        {true, false},
		"credentials": {true, true},
		"deploy.sh":   {false, true},
		"early":       {false, true},
		"sub/conf":    {false, true},
		"sub/key.pem": {true, false},
	}
	got := finvSecrets(t, dir)
	for path, by := range want {
		if got[path] != by {
			t.Errorf("%s: by name, by content = %v, want %v", path, got[path], by)
		}
	}
	for path := range got {
		if _, ok := want[path]; !ok {
			t.Errorf("%s is listed", path)
		}
	}
}

func TestInventorySecretsLimits(t *testing.T) {
	dir := t.TempDir()
	// The files of the folder itself come before those one level below.
	finvWrite(t, dir, "a-sub/x.pem", "x", 0o644)
	for i := range 25 {
		finvWrite(t, dir, "b"+string(rune('a'+i))+".pem", "x", 0o644)
	}
	got := finvRun(t, dir).Secrets
	if len(got) != 20 || got[0].Path != "ba.pem" || got[19].Path != "bt.pem" {
		t.Errorf("%d secrets, %+v", len(got), got)
	}

	old := secretsMaxTotal
	t.Cleanup(func() { secretsMaxTotal = old })
	secretsMaxTotal = 100
	dir = t.TempDir()
	finvWrite(t, dir, "a", strings.Repeat(" ", 100), 0o644)
	finvWrite(t, dir, "b", finvToken(), 0o644)
	// A name still tells once nothing more may be read.
	finvWrite(t, dir, "c.pem", "x", 0o644)
	if got := finvSecrets(t, dir); len(got) != 1 || got["c.pem"] != [2]bool{true, false} {
		t.Errorf("past the total: %v", got)
	}
}

func TestInventoryProbe(t *testing.T) {
	dir := t.TempDir()
	finvWrite(t, dir, "git", "#!/bin/sh\n", 0o755)
	finvWrite(t, dir, "kctx", "#!/usr/bin/env ruby\n", 0o755)
	finvWrite(t, dir, "relative", "#!python3\n", 0o755)
	finvWrite(t, dir, "env-path", "#!/usr/bin/env tools/python3\n", 0o755)
	finvWrite(t, dir, "tool", "echo\n", 0o755)

	var asked []string
	calls := 0
	inv, err := inventoryFolder(dir, func(names []string) (map[string]bool, error) {
		calls++
		asked = slices.Clone(names)
		return finvImage([]string{"git", "/bin/sh", "python3"})(names)
	}, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(asked)
	// Each name once, and a relative path never.
	if want := []string{"/bin/sh", "env-path", "git", "kctx", "relative", "ruby", "tool"}; calls != 1 || !slices.Equal(asked, want) {
		t.Errorf("%d calls, asked %q, want %q", calls, asked, want)
	}
	if inv.ProbeFailed {
		t.Error("ProbeFailed")
	}
	for name, want := range map[string]string{"git": "true", "kctx": "false", "relative": "false", "env-path": "false", "tool": "-"} {
		p := finvProgram(t, inv, name)
		if got := finvClaim(p.InterpInBox); got != want {
			t.Errorf("%s: InterpInBox = %s, want %s", name, got, want)
		}
		if p.BoxHas != (name == "git") {
			t.Errorf("%s: BoxHas = %v", name, p.BoxHas)
		}
	}

	down := func(names []string) (map[string]bool, error) {
		// What a failed probe returns is not believed.
		return map[string]bool{"git": true, "/bin/sh": true}, errors.New("docker is down")
	}
	for _, probe := range []func([]string) (map[string]bool, error){down, nil} {
		inv, err := inventoryFolder(dir, probe, "linux/amd64")
		if err != nil {
			t.Fatal(err)
		}
		if !inv.ProbeFailed || len(inv.Programs) != 5 {
			t.Errorf("probe failed = %v, programs %+v", inv.ProbeFailed, inv.Programs)
		}
		for name, want := range map[string]string{"git": "-", "kctx": "-", "relative": "false"} {
			p := finvProgram(t, inv, name)
			if got := finvClaim(p.InterpInBox); got != want || p.BoxHas {
				t.Errorf("failed probe, %s: InterpInBox = %s (want %s), BoxHas = %v", name, got, want, p.BoxHas)
			}
		}
	}
}

func finvClaim(b *bool) string {
	switch {
	case b == nil:
		return "-"
	case *b:
		return "true"
	}
	return "false"
}

func TestInventoryUnreadableProgram(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	dir := t.TempDir()
	finvWrite(t, dir, "sealed", "#!/bin/sh\n", 0o111)
	p := finvProgram(t, finvRun(t, dir), "sealed")
	if p.Interp != "" || p.InterpInBox != nil || p.OtherSystem {
		t.Errorf("claims about a file that cannot be read: %+v", p)
	}
}

func TestInventoryNamesEscaped(t *testing.T) {
	dir := t.TempDir()
	// A byte that is no UTF-8 cannot name a file on macOS, so it is asked of
	// the function alone. A real U+FFFD is an ordinary character.
	if got := shownName("a\xffb\ufffd"); got != `a\xffb`+"\ufffd" {
		t.Errorf("shownName of a bad byte = %q", got)
	}
	// A newline, an escape sequence and a character that turns the text around.
	raw := "a\nb\x1b[1m\u202eé"
	shown := `a\x0ab\x1b[1m\xe2\x80\xaeé`
	long := strings.Repeat("é", 125)
	// The cut never splits an escape.
	edge := strings.Repeat("e", 118) + "\n"
	for _, name := range []string{raw, long, edge} {
		finvWrite(t, dir, name, "x", 0o755)
	}
	finvWrite(t, dir, "sub/\n.pem", "x", 0o644)
	if err := os.Symlink("x\ny", filepath.Join(dir, "l\n")); err != nil {
		t.Fatal(err)
	}
	finvWrite(t, dir, "interp", "#!/"+strings.Repeat("i", 200)+"\n", 0o755)

	inv := finvRun(t, dir)
	finvProgram(t, inv, shown)
	finvProgram(t, inv, strings.Repeat("é", 59)+"…"+strings.Repeat("é", 60))
	finvProgram(t, inv, strings.Repeat("e", 59)+"…"+strings.Repeat("e", 56)+`\x0a`)
	if got, want := finvProgram(t, inv, "interp").Interp, "/"+strings.Repeat("i", 58)+"…"+strings.Repeat("i", 60); got != want {
		t.Errorf("interp = %q", got)
	}
	if len(inv.Links) != 1 || inv.Links[0].Name != `l\x0a` || inv.Links[0].Target != `x\x0ay` {
		t.Errorf("links = %+v", inv.Links)
	}
	// File stays the real name, so the file can still be opened.
	if len(inv.Secrets) != 1 || inv.Secrets[0].Path != `sub/\x0a.pem` || inv.Secrets[0].File != "sub/\n.pem" {
		t.Errorf("secrets = %+v", inv.Secrets)
	}
	// The spawn gets the names as they are.
	names, err := FolderPrograms(dir)
	if err != nil || !slices.Contains(names, raw) || !slices.Contains(names, long) {
		t.Errorf("FolderPrograms = %q, %v", names, err)
	}
}

// A long text is cut in the middle, so what it ends with can still be read: the
// whole stays within the limit, and no character or escape is split.
func TestShownNameCut(t *testing.T) {
	e := func(n int) string { return strings.Repeat("e", n) }
	f := func(n int) string { return strings.Repeat("f", n) }
	for _, c := range []struct{ in, want string }{
		{e(120), e(120)},
		{e(60) + f(61), e(59) + "…" + f(60)},
		{e(200) + "-the-end", e(59) + "…" + e(52) + "-the-end"},
		{strings.Repeat("é", 120), strings.Repeat("é", 120)},
		{strings.Repeat("é", 121), strings.Repeat("é", 59) + "…" + strings.Repeat("é", 60)},
		// An escape is four characters: it is there whole or not at all, on
		// both sides of the cut. What the head leaves, the tail gets.
		{e(56) + "\n" + f(100), e(56) + "…" + f(63)},
		{e(57) + "\n" + f(100), e(57) + "…" + f(62)},
		{e(100) + "\n" + f(56), e(59) + "…" + `\x0a` + f(56)},
		{e(100) + "\n" + f(57), e(59) + "…" + f(57)},
	} {
		got := shownName(c.in)
		if got != c.want {
			t.Errorf("shownName(%q) = %q, want %q", c.in, got, c.want)
		}
		if n := utf8.RuneCountInString(got); n > 120 || !utf8.ValidString(got) {
			t.Errorf("shownName(%q) has %d characters, valid %v", c.in, n, utf8.ValidString(got))
		}
	}
}

func TestInventorySecretsCompiled(t *testing.T) {
	pad := func(head string) string { return head + strings.Repeat("\x00", 64-len(head)) + finvToken() }
	dir := t.TempDir()
	finvWrite(t, dir, "elf", finvELF(elf.EM_X86_64)+finvToken(), 0o755)
	finvWrite(t, dir, "macho", pad("\xcf\xfa\xed\xfe"), 0o755)
	finvWrite(t, dir, "pe.exe", pad("MZ"), 0o644)
	finvWrite(t, dir, "sub/elf", finvELF(elf.EM_AARCH64)+finvToken(), 0o755)
	// The name still tells.
	finvWrite(t, dir, "elf.key", finvELF(elf.EM_X86_64)+finvToken(), 0o644)
	// A Java class starts like a Mach-O file and is not one.
	finvWrite(t, dir, "Main.class", pad("\xca\xfe\xba\xbe\x00\x00\x00\x41"), 0o644)

	got := finvSecrets(t, dir)
	want := map[string][2]bool{"Main.class": {false, true}, "elf.key": {true, false}}
	if !maps.Equal(got, want) {
		t.Errorf("secrets = %v, want %v", got, want)
	}

	// A compiled program takes nothing from the bytes that may be read.
	old := secretsMaxTotal
	t.Cleanup(func() { secretsMaxTotal = old })
	secretsMaxTotal = 100
	dir = t.TempDir()
	finvWrite(t, dir, "a", finvELF(elf.EM_X86_64)+strings.Repeat(" ", 200), 0o755)
	finvWrite(t, dir, "b", finvToken(), 0o644)
	if got := finvSecrets(t, dir); got["b"] != [2]bool{false, true} {
		t.Errorf("after a compiled program: %v", got)
	}
}

func TestInventoryInterpInFolder(t *testing.T) {
	dir := t.TempDir()
	finvWrite(t, dir, "myrun", "x", 0o755)
	finvWrite(t, dir, "lib/interp", "x", 0o755)
	finvWrite(t, dir, "lib/noexec", "x", 0o644)
	cases := []struct{ name, line, want string }{
		{"abs-program", filepath.Join(dir, "myrun"), "true"},
		{"abs-below", dir + "/lib/interp", "true"},
		{"env-program", "/usr/bin/env myrun", "true"},
		{"abs-noexec", dir + "/lib/noexec", "false"},
		{"abs-folder", dir + "/lib", "false"},
		{"abs-gone", dir + "/gone", "false"},
		// A path that is not clean is neither followed nor asked.
		{"abs-unclean", dir + "/../myrun", "-"},
		{"abs-beside", filepath.Dir(dir) + "/myrun", "false"},
		// Only the programs directly in the folder are on the path.
		{"env-below", "/usr/bin/env interp", "false"},
		// env would find this script again, not an interpreter.
		{"python3", "/usr/bin/env python3", "false"},
	}
	for _, c := range cases {
		finvWrite(t, dir, c.name, "#!"+c.line+"\n", 0o755)
	}

	var asked []string
	inv, err := inventoryFolder(dir, func(names []string) (map[string]bool, error) {
		asked = slices.Clone(names)
		return finvImage(nil)(names)
	}, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := finvClaim(finvProgram(t, inv, c.name).InterpInBox); got != c.want {
			t.Errorf("%s: InterpInBox = %s, want %s", c.name, got, c.want)
		}
	}
	for _, path := range []string{filepath.Join(dir, "myrun"), dir + "/lib/interp"} {
		if slices.Contains(asked, path) {
			t.Errorf("the image was asked for %s", path)
		}
	}

	// What comes with the folder is known without the image.
	inv = finvDown(t, dir)
	for name, want := range map[string]string{"abs-program": "true", "abs-below": "true", "env-program": "true", "abs-gone": "-", "env-below": "-"} {
		if got := finvClaim(finvProgram(t, inv, name).InterpInBox); got != want {
			t.Errorf("failed probe, %s: InterpInBox = %s, want %s", name, got, want)
		}
	}
}

// finvDown is inventoryFolder of dir when the image cannot be asked.
func finvDown(t *testing.T, dir string) FolderInventory {
	t.Helper()
	inv, err := inventoryFolder(dir, nil, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// The probe hands each name to "command -v", which answers yes to its own
// options.
func TestInventoryProbeAsksOnlyNames(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"-p", "-v", "--", "Upper", "has space", "a..b", "ok.sh"} {
		finvWrite(t, dir, name, "x", 0o755)
	}
	for name, line := range map[string]string{
		"env-upper":    "/usr/bin/env Rscript",
		"abs-doubled":  "/usr//bin/x",
		"abs-nonascii": "/opt/\u00e9/x",
		"abs-plain":    "/opt/x",
		"env-plain":    "/usr/bin/env python3.11",
	} {
		finvWrite(t, dir, name, "#!"+line+"\n", 0o755)
	}
	var asked []string
	inv, err := inventoryFolder(dir, func(names []string) (map[string]bool, error) {
		asked = slices.Clone(names)
		return finvImage(names)(names) // yes to everything
	}, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/opt/x", "abs-doubled", "abs-nonascii", "abs-plain", "env-plain", "env-upper", "ok.sh", "python3.11"}
	if !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	for _, name := range []string{"-p", "-v", "--", "Upper", "has space", "a..b"} {
		if finvProgram(t, inv, name).BoxHas {
			t.Errorf("%q: BoxHas, though the image was not asked", name)
		}
	}
	for name, want := range map[string]string{"env-upper": "-", "abs-doubled": "-", "abs-nonascii": "-", "abs-plain": "true", "env-plain": "true"} {
		if got := finvClaim(finvProgram(t, inv, name).InterpInBox); got != want {
			t.Errorf("%s: InterpInBox = %s, want %s", name, got, want)
		}
	}
}

// finvLinked is a folder with a file one level below, a link to that file and
// a link to its folder, both inside the folder.
func finvLinked(t *testing.T) *os.Root {
	t.Helper()
	dir := t.TempDir()
	finvWrite(t, dir, "sub/real", "x", 0o644)
	for link, target := range map[string]string{"link": "sub/real", "linksub": "sub"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

// An entry can be swapped for a link between the listing and the open.
func TestInventoryOpenRegularRefusesLinks(t *testing.T) {
	root := finvLinked(t)
	for _, rel := range []string{"link", "linksub/real", "pipe", "sub"} {
		if f, err := openRegular(root, rel); err == nil {
			f.Close()
			t.Errorf("openRegular(%q) opened it", rel)
		}
	}
	f, err := openRegular(root, "sub/real")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestInventoryInterpLink(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	finvWrite(t, outside, "far", "x", 0o755)
	finvWrite(t, dir, "python3.12", "x", 0o755)
	finvWrite(t, dir, "lib/interp", "x", 0o755)
	finvWrite(t, dir, "wrapped.12", "#!/usr/bin/env wrapped\n", 0o755)
	for link, target := range map[string]string{
		"python3": "python3.12", "lib/alias": "interp", "far": filepath.Join(outside, "far"), "wrapped": "wrapped.12",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct{ name, line, want string }{
		{"env-link", "/usr/bin/env python3", "true"},
		{"abs-link", dir + "/lib/alias", "true"},
		{"env-leaving", "/usr/bin/env far", "false"},
		{"abs-leaving", dir + "/far", "false"},
	}
	for _, c := range cases {
		finvWrite(t, dir, c.name, "#!"+c.line+"\n", 0o755)
	}
	inv := finvRun(t, dir)
	for _, c := range append(cases, struct{ name, line, want string }{"wrapped.12", "", "false"}) {
		if got := finvClaim(finvProgram(t, inv, c.name).InterpInBox); got != c.want {
			t.Errorf("%s: InterpInBox = %s, want %s", c.name, got, c.want)
		}
	}
}

func TestInventoryNotAFolder(t *testing.T) {
	dir := t.TempDir()
	finvWrite(t, dir, "file", "x", 0o755)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(dir, "file"), filepath.Join(dir, "pipe"), ""} {
		done := make(chan [2]error, 1)
		go func() {
			_, a := inventoryFolder(p, nil, "linux/amd64")
			_, b := FolderPrograms(p)
			done <- [2]error{a, b}
		}()
		select {
		case errs := <-done:
			if errs[0] == nil || errs[1] == nil {
				t.Errorf("%q: errors = %v", p, errs)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: still waiting", p)
		}
	}
}

func TestInventorySecretsMZText(t *testing.T) {
	dir := t.TempDir()
	// A text file that starts like a program for Windows is still searched.
	finvWrite(t, dir, "mz", "MZ_TOKEN="+finvToken()+strings.Repeat("\n", 64), 0o644)
	if got := finvSecrets(t, dir); got["mz"] != [2]bool{false, true} {
		t.Errorf("secrets = %v", got)
	}
}

func TestInventorySecretsNeverHeld(t *testing.T) {
	dir := t.TempDir()
	finvWrite(t, dir, "run", "#!/bin/sh\nTOKEN_IS="+finvToken()+"\n", 0o755)
	finvWrite(t, dir, "interp", "#!/usr/bin/env -S x TOKEN="+finvToken()+"\n", 0o755)
	finvWrite(t, dir, "sealed/x.pem", "x", 0o644)
	finvWrite(t, dir, "open/conf", finvToken(), 0o644)
	sealed := filepath.Join(dir, "sealed")
	if err := os.Chmod(sealed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sealed, 0o755) })

	inv := finvRun(t, dir)
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), finvToken()) {
		t.Errorf("the answer holds the token: %s", b)
	}
	if !strings.Contains(string(b), "open/conf") {
		t.Errorf("the other folder was not searched: %s", b)
	}
}

func TestInventoryListRefusesLinks(t *testing.T) {
	root := finvLinked(t)
	for _, rel := range []string{"linksub", "link", "pipe", "sub/real"} {
		if ents, _, err := listFolder(root, rel, 10); err == nil {
			t.Errorf("listFolder(%q) = %v", rel, ents)
		}
	}
	if ents, partial, err := listFolder(root, "sub", 10); err != nil || partial || len(ents) != 1 {
		t.Errorf("listFolder(sub) = %v, %v, %v", ents, partial, err)
	}
}

func TestInventoryListingCap(t *testing.T) {
	dir := t.TempDir()
	for i := range listedEntriesMax {
		finvWrite(t, dir, fmt.Sprintf("p%04d", i), "", 0o755)
	}
	names, err := FolderPrograms(dir)
	if err != nil || len(names) != listedEntriesMax {
		t.Fatalf("at the cap: %d names, %v", len(names), err)
	}
	if inv := finvRun(t, dir); inv.Partial || inv.SecretsPartial {
		t.Errorf("at the cap: partial = %v, secrets partial = %v", inv.Partial, inv.SecretsPartial)
	}

	finvWrite(t, dir, "one-more", "", 0o755)
	names, err = FolderPrograms(dir)
	if !errors.Is(err, ErrFolderPartial) || len(names) != listedEntriesMax || !slices.IsSorted(names) {
		t.Errorf("past the cap: %d names, %v", len(names), err)
	}
	inv := finvRun(t, dir)
	if !inv.Partial || !inv.SecretsPartial || len(inv.Programs) != listedEntriesMax {
		t.Errorf("past the cap: partial = %v, secrets partial = %v, %d programs", inv.Partial, inv.SecretsPartial, len(inv.Programs))
	}
}

func TestInventorySecretsPartial(t *testing.T) {
	check := func(name string, want bool, make func(dir string)) {
		t.Helper()
		dir := t.TempDir()
		make(dir)
		inv := finvRun(t, dir)
		if inv.SecretsPartial != want || inv.Partial {
			t.Errorf("%s: secrets partial = %v (want %v), partial = %v", name, inv.SecretsPartial, want, inv.Partial)
		}
	}
	results := func(dir string, n int) {
		for i := range n {
			finvWrite(t, dir, fmt.Sprintf("k%02d.pem", i), "x", 0o644)
		}
	}
	check("small files", false, func(dir string) {
		finvWrite(t, dir, "a", "x", 0o644)
		finvWrite(t, dir, "sub/b", "x", 0o644)
		// Deeper than the search goes, by design.
		finvWrite(t, dir, "sub/two/c", "x", 0o644)
	})
	check("a large compiled program", false, func(dir string) {
		finvWrite(t, dir, "a", finvELF(elf.EM_X86_64)+strings.Repeat(" ", 2<<20), 0o755)
	})
	check("a file of 1 MiB", false, func(dir string) { finvWrite(t, dir, "a", strings.Repeat(" ", 1<<20), 0o644) })
	check("a file over 1 MiB", true, func(dir string) { finvWrite(t, dir, "a", strings.Repeat(" ", 1<<20+1), 0o644) })
	check("as many results as are listed", false, func(dir string) { results(dir, 20) })
	check("a file after the last result", true, func(dir string) { results(dir, 21) })
	check("a folder after the last result", true, func(dir string) {
		results(dir, 20)
		finvWrite(t, dir, "sub/a", "x", 0o644)
	})
	if os.Geteuid() != 0 {
		check("a file that cannot be read", true, func(dir string) { finvWrite(t, dir, "a", "x", 0) })
		check("a folder that cannot be read", true, func(dir string) {
			finvWrite(t, dir, "sub/a", "x", 0o644)
			sub := filepath.Join(dir, "sub")
			if err := os.Chmod(sub, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(sub, 0o755) })
		})
	}

	oldTotal, oldEntries := secretsMaxTotal, secretsMaxEntries
	t.Cleanup(func() { secretsMaxTotal, secretsMaxEntries = oldTotal, oldEntries })
	secretsMaxTotal = 100
	check("up to the total", false, func(dir string) { finvWrite(t, dir, "a", strings.Repeat(" ", 100), 0o644) })
	check("past the total", true, func(dir string) {
		finvWrite(t, dir, "a", strings.Repeat(" ", 100), 0o644)
		finvWrite(t, dir, "b", "x", 0o644)
	})
	secretsMaxTotal, secretsMaxEntries = oldTotal, 2
	check("as many entries below as are read", false, func(dir string) {
		finvWrite(t, dir, "s/a", "x", 0o644)
		finvWrite(t, dir, "t/b", "x", 0o644)
	})
	check("more entries below", true, func(dir string) {
		finvWrite(t, dir, "s/a", "x", 0o644)
		finvWrite(t, dir, "s/b", "x", 0o644)
		finvWrite(t, dir, "t/c", "x", 0o644)
	})
}
