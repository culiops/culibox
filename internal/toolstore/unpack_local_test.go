package toolstore

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests run the container's script with this machine's own sh and tools.
// What the container around it forbids is proven on the host, not here.

func needUnpackTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "tar", "gzip", "unzip", "sha256sum", "install", "du", "chmod", "setsid", "ps"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	// The box image has GNU tar; a Mac's own tar has other options.
	if out, _ := exec.Command("tar", "--version").Output(); !bytes.Contains(out, []byte("GNU tar")) {
		t.Skip("tar is not GNU tar")
	}
}

type unpackRun struct {
	dir    string
	stdout []byte
	stderr string
	code   int
}

// runUnpack runs the script on a download. env adds to, or replaces, the inputs a
// job sets.
func runUnpack(t *testing.T, download []byte, env map[string]string) unpackRun {
	t.Helper()
	needUnpackTools(t)
	dir := filepath.Join(t.TempDir(), "work")
	vars := map[string]string{
		"PATH":                 os.Getenv("PATH"),
		"CULIBOX_TOOL_DIR":     dir,
		"CULIBOX_TOOL_SHA256":  importSum(string(download)),
		"CULIBOX_TOOL_FORMAT":  "tar.gz",
		"CULIBOX_TOOL_STRIP":   "0",
		"CULIBOX_TOOL_EXCLUDE": "",
	}
	for _, e := range unpackLimitEnv(Limits{UnpackedBytes: 4 << 20, Files: 1000}) {
		k, v, _ := strings.Cut(e, "=")
		vars[k] = v
	}
	for k, v := range env {
		vars[k] = v
	}
	cmd := exec.Command("sh", "-c", unpackScript)
	for k, v := range vars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(download), &stdout, &stderr
	cmd.WaitDelay = 20 * time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("sh: %v\n%s", err, stderr.String())
	}
	return unpackRun{dir: dir, stdout: stdout.Bytes(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

// importRun puts a run's output through Import and returns the files' names.
func importRun(t *testing.T, r unpackRun) ([]string, *os.Root) {
	t.Helper()
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	root, _ := importRoot(t)
	inv, err := Import(bytes.NewReader(r.stdout), root, treeRel, DefaultLimits())
	if err != nil {
		t.Fatalf("import: %v\n%s", err, r.stderr)
	}
	var names []string
	for _, f := range inv.Files {
		name := f.Path
		if f.Exec {
			name += "*"
		}
		names = append(names, name)
	}
	return names, root
}

func unpackGzip(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func unpackZip(t *testing.T, entries ...importEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		h.SetMode(os.FileMode(e.mode))
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func programEntry(name string) importEntry {
	return importEntry{name: name, typ: tar.TypeReg, body: "program", mode: 0o755}
}

func TestUnpackScriptLocal(t *testing.T) {
	needUnpackTools(t)
	plain := importTar(t, dirEntry("t-1/"), programEntry("t-1/tofu"), fileEntry("t-1/doc/LICENSE", "text"), linkEntry("t-1/latest", "tofu"))

	t.Run("tar.gz", func(t *testing.T) {
		t.Parallel()
		r := runUnpack(t, unpackGzip(t, plain), nil)
		names, _ := importRun(t, r)
		if want := []string{"t-1/doc/LICENSE", "t-1/tofu*"}; !reflect.DeepEqual(names, want) {
			t.Errorf("files = %q, want %q", names, want)
		}
	})
	t.Run("tar.gz without its first folder", func(t *testing.T) {
		t.Parallel()
		names, root := importRun(t, runUnpack(t, unpackGzip(t, plain), map[string]string{"CULIBOX_TOOL_STRIP": "1"}))
		if want := []string{"doc/LICENSE", "tofu*"}; !reflect.DeepEqual(names, want) {
			t.Errorf("files = %q, want %q", names, want)
		}
		if err := MakeBin(root, treeRel, "", "", []Program{{"tofu", "latest"}}, WrapperNone); err != nil {
			t.Error(err)
		}
	})
	t.Run("tar.xz", func(t *testing.T) {
		t.Parallel()
		if _, err := exec.LookPath("xz"); err != nil {
			t.Skip("no xz here")
		}
		cmd := exec.Command("xz", "-c")
		cmd.Stdin = bytes.NewReader(plain)
		packed, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		names, _ := importRun(t, runUnpack(t, packed, map[string]string{"CULIBOX_TOOL_FORMAT": "tar.xz", "CULIBOX_TOOL_STRIP": "1"}))
		if want := []string{"doc/LICENSE", "tofu*"}; !reflect.DeepEqual(names, want) {
			t.Errorf("files = %q, want %q", names, want)
		}
	})
	t.Run("zip", func(t *testing.T) {
		t.Parallel()
		z := unpackZip(t, programEntry("tofu"), fileEntry("doc/LICENSE", "text"))
		names, _ := importRun(t, runUnpack(t, z, map[string]string{"CULIBOX_TOOL_FORMAT": "zip"}))
		if want := []string{"doc/LICENSE", "tofu*"}; !reflect.DeepEqual(names, want) {
			t.Errorf("files = %q, want %q", names, want)
		}
	})
	t.Run("bare", func(t *testing.T) {
		t.Parallel()
		names, _ := importRun(t, runUnpack(t, []byte("program"), map[string]string{"CULIBOX_TOOL_FORMAT": "bare", "CULIBOX_TOOL_PROGRAM": "bin/sops"}))
		if want := []string{"bin/sops*"}; !reflect.DeepEqual(names, want) {
			t.Errorf("files = %q, want %q", names, want)
		}
	})
	t.Run("excluded folders", func(t *testing.T) {
		t.Parallel()
		packed := unpackGzip(t, importTar(t, dirEntry("sdk/"), dirEntry("sdk/platform/"), dirEntry("sdk/platform/x/"),
			fileEntry("sdk/platform/x/A", "1"), fileEntry("sdk/platform/x/a", "2"), fileEntry("sdk/platform/xy/kept", "3"),
			fileEntry("sdk/lib/sdk/platform/x/kept", "4"), fileEntry("sdk/a b/gone", "5"), fileEntry("sdk/q/kept", "6")))
		names, _ := importRun(t, runUnpack(t, packed, map[string]string{
			"CULIBOX_TOOL_STRIP": "1", "CULIBOX_TOOL_EXCLUDE": "sdk/platform/x\nsdk/a b\nsdk/?"}))
		if want := []string{"lib/sdk/platform/x/kept", "platform/xy/kept", "q/kept"}; !reflect.DeepEqual(names, want) {
			t.Errorf("files = %q, want %q", names, want)
		}
	})
	t.Run("an exclude that matches nothing loosens nothing", func(t *testing.T) {
		t.Parallel()
		packed := unpackGzip(t, importTar(t, fileEntry("sdk/x/A", "1"), fileEntry("sdk/x/a", "2")))
		r := runUnpack(t, packed, map[string]string{"CULIBOX_TOOL_EXCLUDE": "sdk/old"})
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		root, _ := importRoot(t)
		_, err := Import(bytes.NewReader(r.stdout), root, treeRel, DefaultLimits())
		wantImportCode(t, err, CodeCaseClash)
	})
	t.Run("wrong fingerprint", func(t *testing.T) {
		t.Parallel()
		for _, sum := range []string{importSum("another file"), "", strings.Repeat("0", 63)} {
			r := runUnpack(t, unpackGzip(t, plain), map[string]string{"CULIBOX_TOOL_SHA256": sum})
			if r.code == 0 || r.code == unpackTooBigExit || len(r.stdout) != 0 {
				t.Errorf("%q: exit %d, %d bytes out\n%s", sum, r.code, len(r.stdout), r.stderr)
			}
			if _, err := os.Lstat(filepath.Join(r.dir, "files")); err == nil {
				t.Errorf("%q: something was unpacked", sum)
			}
		}
	})
	t.Run("what cannot be unpacked", func(t *testing.T) {
		t.Parallel()
		for name, env := range map[string]map[string]string{
			"not a tar.gz":        nil,
			"not a zip":           {"CULIBOX_TOOL_FORMAT": "zip"},
			"unknown format":      {"CULIBOX_TOOL_FORMAT": "rar"},
			"strip on a bare":     {"CULIBOX_TOOL_FORMAT": "bare", "CULIBOX_TOOL_PROGRAM": "x", "CULIBOX_TOOL_STRIP": "1"},
			"exclude on a bare":   {"CULIBOX_TOOL_FORMAT": "bare", "CULIBOX_TOOL_PROGRAM": "x", "CULIBOX_TOOL_EXCLUDE": "a"},
			"bare without a name": {"CULIBOX_TOOL_FORMAT": "bare"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := runUnpack(t, []byte("plain text"), env)
				if r.code == 0 || r.code == unpackTooBigExit || len(r.stdout) != 0 {
					t.Errorf("exit %d, %d bytes out\n%s", r.code, len(r.stdout), r.stderr)
				}
			})
		}
	})
}

// The volume the container unpacks into has no size limit, so the script is the
// only thing between a small archive and a full disk.
func TestUnpackScriptTooBig(t *testing.T) {
	needUnpackTools(t)
	small := map[string]string{"CULIBOX_TOOL_MAX_KB": "64"}
	with := func(k, v string) map[string]string {
		return map[string]string{"CULIBOX_TOOL_MAX_KB": "64", k: v}
	}
	many := make([]importEntry, 40)
	for i := range many {
		many[i] = fileEntry("f"+strconv.Itoa(i), strings.Repeat("0", 8<<10))
	}
	for name, c := range map[string]struct {
		download []byte
		env      map[string]string
	}{
		"one large file in a zip":    {unpackZip(t, fileEntry("big", strings.Repeat("0", 1<<20))), with("CULIBOX_TOOL_FORMAT", "zip")},
		"one large file in a tar.gz": {unpackGzip(t, importTar(t, fileEntry("big", strings.Repeat("0", 1<<20)))), small},
		"many files, each small":     {unpackGzip(t, importTar(t, many...)), small},
		"files in a folder du cannot read": {unpackGzip(t, importTar(t, append([]importEntry{{name: "d/", typ: tar.TypeDir, mode: 0}},
			importEntry{name: "d/e/", typ: tar.TypeDir, mode: 0}, fileEntry("d/e/a", strings.Repeat("0", 60<<10)), fileEntry("d/e/b", strings.Repeat("0", 60<<10)), fileEntry("after", "x"))...)), small},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if len(c.download) > 60<<10 {
				t.Fatalf("the download itself is %d bytes", len(c.download))
			}
			r := runUnpack(t, c.download, c.env)
			if r.code != unpackTooBigExit || len(r.stdout) != 0 {
				t.Errorf("exit %d, %d bytes out\n%s", r.code, len(r.stdout), r.stderr)
			}
		})
	}
	// The download is not part of the tool, so its own size is not held against it.
	t.Run("a large download is not a large tool", func(t *testing.T) {
		t.Parallel()
		body := strings.Repeat("0123456789abcdef", 48<<10/16)
		importRun(t, runUnpack(t, []byte(body), map[string]string{"CULIBOX_TOOL_FORMAT": "bare", "CULIBOX_TOOL_PROGRAM": "x", "CULIBOX_TOOL_MAX_KB": "64"}))
	})
}

// Empty files take no room that du -k sees, and a disk that is out of inodes is as
// full as one that is out of bytes. The script and Import draw the line at the same
// entry, folders and links included.
func TestUnpackScriptTooManyFiles(t *testing.T) {
	needUnpackTools(t)
	lim := DefaultLimits()
	lim.Files = 200
	env := map[string]string{}
	for _, e := range unpackLimitEnv(lim) {
		k, v, _ := strings.Cut(e, "=")
		env[k] = v
	}
	entries := []importEntry{dirEntry("d/"), linkEntry("l", "d")}
	for i := len(entries); i < lim.Files; i++ {
		entries = append(entries, fileEntry("d/f"+strconv.Itoa(i), ""))
	}
	t.Run("at the limit", func(t *testing.T) {
		t.Parallel()
		r := runUnpack(t, unpackGzip(t, importTar(t, entries...)), env)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s", r.code, r.stderr)
		}
		root, _ := importRoot(t)
		if _, err := Import(bytes.NewReader(r.stdout), root, treeRel, lim); err != nil {
			t.Error(err)
		}
	})
	t.Run("one more", func(t *testing.T) {
		t.Parallel()
		more := append(slices.Clone(entries), fileEntry("more", ""))
		r := runUnpack(t, unpackGzip(t, importTar(t, more...)), env)
		if r.code != unpackTooManyFilesExit || len(r.stdout) != 0 {
			t.Errorf("exit %d, %d bytes out\n%s", r.code, len(r.stdout), r.stderr)
		}
		// Import alone gives the same refusal.
		in := []importEntry{dirEntry("files/")}
		for _, e := range more {
			e.name = "files/" + e.name
			in = append(in, e)
		}
		root, _ := importRoot(t)
		_, err := Import(bytes.NewReader(importTar(t, in...)), root, treeRel, lim)
		if got := wantImportCode(t, err, CodeTooManyFiles); !reflect.DeepEqual(got, unpackRefusal(r.code, lim)) {
			t.Errorf("Import says %+v, the script %+v", got, unpackRefusal(r.code, lim))
		}
	})
}

// fakeTar puts a program named tar first on the PATH and gives its folder. It runs
// in the unpack's place, with the script's inputs, and may write its own files
// beside itself, in $here.
func fakeTar(t *testing.T, body string) (dir, path string) {
	t.Helper()
	needUnpackTools(t)
	dir = t.TempDir()
	script := "#!/bin/sh\nhere=${0%/*}\nfiles=$CULIBOX_TOOL_DIR/files\n" + body
	if err := os.WriteFile(filepath.Join(dir, "tar"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, dir + ":" + os.Getenv("PATH")
}

// pidIn is the process id a fake wrote.
func pidIn(t *testing.T, file string) int {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// wantUnpackerGone asks at once: the script waits for the unpacker before it ends,
// so not even an exited process that nobody has collected may be left.
func wantUnpackerGone(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the unpacker is still there: %v", err)
	}
}

// An unpack that would go on for long is stopped while it runs, not judged after,
// and what it started goes with it, as the gzip of a tar does.
func TestUnpackScriptStopsARunningUnpack(t *testing.T) {
	t.Parallel()
	bin, path := fakeTar(t, `echo $$ > "$here/pid"
(
	i=0
	while [ $i -lt 600 ]; do head -c 32768 /dev/zero > "$files/$i"; i=$((i+1)); sleep 0.05; done
) &
echo $! > "$here/child"
wait
`)
	start := time.Now()
	r := runUnpack(t, []byte("x"), map[string]string{"PATH": path, "CULIBOX_TOOL_MAX_KB": "256"})
	if r.code != unpackTooBigExit {
		t.Errorf("exit %d\n%s", r.code, r.stderr)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("it took %v", d)
	}
	wantUnpackerGone(t, pidIn(t, filepath.Join(bin, "pid")))
	// Its child belongs to init now, which collects it when it gets to it.
	child := pidIn(t, filepath.Join(bin, "child"))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(child)).Output()
		st := strings.TrimSpace(string(out))
		if st == "" || strings.HasPrefix(st, "Z") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the unpacker's child is still there: %s", st)
		}
	}
}

// The unpack stands still during a look, whatever makes that look slow.
func TestUnpackScriptPausesForALook(t *testing.T) {
	t.Parallel()
	bin, path := fakeTar(t, `i=0
while [ $i -lt 400 ]; do echo x > "$files/w$i"; i=$((i+1)); sleep 0.05; done
`)
	// A look takes six seconds once there is a file.
	du := "#!/bin/sh\n[ \"$2\" != --inodes ] || [ ! -e \"$CULIBOX_TOOL_DIR/files/w0\" ] || sleep 6\nPATH=${PATH#*:} exec du \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "du"), []byte(du), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runUnpack(t, []byte("x"), map[string]string{"PATH": path, "CULIBOX_TOOL_MAX_FILES": "3"})
	if r.code != unpackTooManyFilesExit {
		t.Errorf("exit %d\n%s", r.code, r.stderr)
	}
	written, err := filepath.Glob(filepath.Join(r.dir, "files", "w*"))
	if err != nil {
		t.Fatal(err)
	}
	// At most 20 files a second: the paused unpack has one second, not seven.
	if len(written) > 60 {
		t.Errorf("%d files were written", len(written))
	}
}

// An archive of very many unreadable folders made each look take a process for
// every one of them, and wrote on meanwhile.
func TestUnpackScriptManyUnreadableFolders(t *testing.T) {
	t.Parallel()
	// At most 5 MB a second, and 60 MB in all if nothing stops it.
	_, path := fakeTar(t, `cd "$files" && seq 1 8000 | xargs mkdir -m 0
i=0
while [ $i -lt 240 ]; do head -c 262144 /dev/zero > "w$i"; i=$((i+1)); sleep 0.05; done
sleep 60
`)
	r := runUnpack(t, []byte("x"), map[string]string{"PATH": path, "CULIBOX_TOOL_MAX_KB": "1024", "CULIBOX_TOOL_MAX_FILES": "100000"})
	if r.code != unpackTooBigExit {
		t.Errorf("exit %d\n%s", r.code, r.stderr)
	}
	written, err := filepath.Glob(filepath.Join(r.dir, "files", "w*"))
	if err != nil {
		t.Fatal(err)
	}
	if mb := len(written) / 4; mb > 20 {
		t.Errorf("%d MB were written", mb)
	}
}

// A paused unpack goes on after each look, also after one that failed in part.
func TestUnpackScriptGoesOnAfterALook(t *testing.T) {
	for name, chmod := range map[string]string{"": "", "chmod fails": "#!/bin/sh\nexit 1\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin, path := fakeTar(t, `case " $* " in *" -cf "*) PATH=${PATH#*:} exec tar "$@" ;; esac
for i in 1 2 3 4 5; do echo "$i" > "$files/$i"; sleep 0.5; done
`)
			if chmod != "" {
				if err := os.WriteFile(filepath.Join(bin, "chmod"), []byte(chmod), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			names, _ := importRun(t, runUnpack(t, []byte("x"), map[string]string{"PATH": path}))
			if want := []string{"1", "2", "3", "4", "5"}; !reflect.DeepEqual(names, want) {
				t.Errorf("files = %q, want %q", names, want)
			}
		})
	}
}

// A look that cannot measure ends the unpack instead of leaving it paused.
func TestUnpackScriptLookThatCannotMeasure(t *testing.T) {
	t.Parallel()
	bin, path := fakeTar(t, `echo $$ > "$here/pid"
sleep 60
`)
	// du answers until the unpack runs.
	du := "#!/bin/sh\n[ ! -e \"${0%/*}/pid\" ] || exit 1\necho 1\n"
	if err := os.WriteFile(filepath.Join(bin, "du"), []byte(du), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runUnpack(t, []byte("x"), map[string]string{"PATH": path})
	if r.code != unpackTooBigExit {
		t.Errorf("exit %d\n%s", r.code, r.stderr)
	}
	wantUnpackerGone(t, pidIn(t, filepath.Join(bin, "pid")))
}
