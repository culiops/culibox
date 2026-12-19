package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/culiops/culibox/internal/apps/state"
)

const (
	openRun  = "00000000000000a1"
	openStep = "think"
	openInst = "00000000000000b2"
)

// keptConvFile plants one file of a step's kept conversation, as the runner
// keeps it: <data>/apps/<inst>/runs/<run>/<step>/conv/<rel>.
func keptConvFile(t *testing.T, data, rel, body string) string {
	t.Helper()
	p := filepath.Join(data, "apps", openInst, "runs", openRun, openStep, "conv", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func copyOpen(data string) (*OpenCopy, error) {
	return CopyKeptConv(data, filepath.Join(data, "apps", openInst), openRun, openStep)
}

func openFolders(t *testing.T, data string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(data, "boxstate", ".appsteps"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestCopyKeptConvMakesAFreshPlainCopy(t *testing.T) {
	data := t.TempDir()
	keptConvFile(t, data, "-work/a.jsonl", `{"type":"user"}`)
	keptConvFile(t, data, "-work/sub/b.jsonl", "b")
	c, err := copyOpen(data)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(data, "boxstate", ".appsteps", "open-"+c.ID, "conv"); c.Dir != want {
		t.Fatalf("Dir %q, want %q", c.Dir, want)
	}
	got, err := os.ReadFile(filepath.Join(c.Dir, "-work", "a.jsonl"))
	if err != nil || string(got) != `{"type":"user"}` {
		t.Fatalf("copy: %q %v", got, err)
	}
	if st, err := os.Stat(filepath.Join(c.Dir, "-work", "sub")); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("subfolder: %v %v", st, err)
	}
	if st, err := os.Stat(filepath.Join(c.Dir, "-work", "a.jsonl")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", st, err)
	}
	// The kept folder is only read: the copy is its own file, not a link or
	// a hard link to it.
	k, _ := os.Stat(filepath.Join(data, "apps", openInst, "runs", openRun, openStep, "conv", "-work", "a.jsonl"))
	cp, _ := os.Stat(filepath.Join(c.Dir, "-work", "a.jsonl"))
	if os.SameFile(k, cp) {
		t.Fatal("the copy is the kept file")
	}
	// A second open is another folder: what the first session writes is not
	// seen by the second.
	c2, err := copyOpen(data)
	if err != nil || c2.ID == c.ID || c2.Dir == c.Dir {
		t.Fatalf("second open: %v %v", c2, err)
	}
	if err := os.WriteFile(filepath.Join(c.Dir, "-work", "a.jsonl"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(c2.Dir, "-work", "a.jsonl")); string(b) != `{"type":"user"}` {
		t.Fatalf("second copy %q", b)
	}
	if err := c.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(c.Dir)); !os.IsNotExist(err) {
		t.Fatalf("the first copy is still there: %v", err)
	}
	if _, err := os.Lstat(c2.Dir); err != nil {
		t.Fatalf("the second copy went with the first: %v", err)
	}
}

// The kept conv/ came out of a box (and, on macOS, a VM that can write the
// share) before it was kept: it is read as untrusted once more. A link, a
// FIFO or anything else that is not a plain file or folder refuses the whole
// open and leaves no folder behind.
func TestCopyKeptConvRefusesWhatIsNotPlain(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(secret, []byte("aws_secret_access_key = x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// parentLink moves the folder at inst/<parts...> aside and puts a link to it in its place.
	parentLink := func(parts ...string) func(t *testing.T, data string) {
		return func(t *testing.T, data string) {
			keptConvFile(t, data, "-work/a.jsonl", "a")
			dir := filepath.Join(append([]string{data, "apps", openInst}, parts...)...)
			if err := os.Rename(dir, dir+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(dir)+".real", dir); err != nil { // relative: os.Root itself follows it inside the folder
				t.Fatal(err)
			}
		}
	}
	cases := map[string]func(t *testing.T, data string){
		"file link": func(t *testing.T, data string) {
			p := keptConvFile(t, data, "-work/a.jsonl", "a")
			os.Remove(p)
			if err := os.Symlink(secret, p); err != nil {
				t.Fatal(err)
			}
		},
		"folder link": func(t *testing.T, data string) {
			keptConvFile(t, data, "-work/a.jsonl", "a")
			if err := os.Symlink(filepath.Dir(secret), filepath.Join(data, "apps", openInst, "runs", openRun, openStep, "conv", "-work2")); err != nil {
				t.Fatal(err)
			}
		},
		"fifo": func(t *testing.T, data string) {
			keptConvFile(t, data, "-work/a.jsonl", "a")
			if err := syscall.Mkfifo(filepath.Join(data, "apps", openInst, "runs", openRun, openStep, "conv", "-work", "pipe"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"hard link": func(t *testing.T, data string) {
			p := keptConvFile(t, data, "-work/a.jsonl", "a")
			if err := os.Link(secret, p+".2"); err != nil {
				t.Skipf("no hard link across these folders: %v", err)
			}
		},
		// F6 review m2: a link at any parent of conv/ is refused too (runs/, runs/<run>, runs/<run>/<step>).
		"runs a link":        parentLink("runs"),
		"run folder a link":  parentLink("runs", openRun),
		"step folder a link": parentLink("runs", openRun, openStep),
		"conv itself a link": func(t *testing.T, data string) {
			keptConvFile(t, data, "-work/a.jsonl", "a")
			conv := filepath.Join(data, "apps", openInst, "runs", openRun, openStep, "conv")
			if err := os.Rename(conv, conv+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(conv)+".real", conv); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			plant(t, data)
			c, err := copyOpen(data)
			if err == nil {
				t.Fatalf("opened: %+v", c)
			}
			if errors.Is(err, ErrConvCap) {
				t.Fatalf("a link is no size problem: %v", err)
			}
			if got := openFolders(t, data); len(got) != 0 {
				t.Fatalf("left behind: %v", got)
			}
		})
	}
}

func TestCopyKeptConvMissingConv(t *testing.T) {
	data := t.TempDir()
	if _, err := copyOpen(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err %v", err)
	}
	if got := openFolders(t, data); len(got) != 0 {
		t.Fatalf("left behind: %v", got)
	}
}

// The cap is the one the runner keeps a conversation under: a folder that
// was kept always opens, and one that is over it never does. Evidence: keepConv
// (agentstep.go) refuses a conversation over these before it is kept.
func TestOpenCapsAreTheKeepCaps(t *testing.T) {
	e, f, tot := ConvCaps()
	if e != 500 || f != 16<<20 || tot != 32<<20 {
		t.Fatalf("caps %d %d %d", e, f, tot)
	}
	if e != maxConvEntries || f != maxConvFile || tot != maxConvTotal {
		t.Fatal("ConvCaps is not the keep caps")
	}
}

func TestCopyKeptConvOverACapRefusesWithNothingLeft(t *testing.T) {
	cases := map[string]struct {
		plant func(t *testing.T, data string)
		caps  func()
	}{
		"too many entries": {plant: func(t *testing.T, data string) {
			for _, n := range []string{"a", "b", "c", "d", "e"} {
				keptConvFile(t, data, "-work/"+n+".jsonl", "x")
			}
		}, caps: func() { maxConvEntries = 4 }},
		"file too big": {plant: func(t *testing.T, data string) {
			keptConvFile(t, data, "-work/a.jsonl", strings.Repeat("x", 11))
		}, caps: func() { maxConvFile = 10 }},
		"total too big": {plant: func(t *testing.T, data string) {
			keptConvFile(t, data, "-work/a.jsonl", strings.Repeat("x", 8))
			keptConvFile(t, data, "-work/b.jsonl", strings.Repeat("x", 8))
		}, caps: func() { maxConvTotal = 10 }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, f, tot := maxConvEntries, maxConvFile, maxConvTotal
			t.Cleanup(func() { maxConvEntries, maxConvFile, maxConvTotal = e, f, tot })
			c.caps()
			data := t.TempDir()
			c.plant(t, data)
			_, err := copyOpen(data)
			if !errors.Is(err, ErrConvCap) {
				t.Fatalf("err %v, want ErrConvCap", err)
			}
			if got := openFolders(t, data); len(got) != 0 {
				t.Fatalf("left behind: %v", got)
			}
		})
	}
}

// A non-regular file is told apart from a size problem.
func TestCopyKeptConvNotPlainIsStateErrNotRegular(t *testing.T) {
	data := t.TempDir()
	p := keptConvFile(t, data, "-work/a.jsonl", "a")
	os.Remove(p)
	if err := os.Symlink("/etc/passwd", p); err != nil {
		t.Fatal(err)
	}
	if _, err := copyOpen(data); !errors.Is(err, state.ErrNotRegular) {
		t.Fatalf("err %v", err)
	}
}
