package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/culiops/culibox/internal/clone"
)

// countCats counts the cat-file processes a fetch starts.
type countCats struct {
	real clone.Git
	n    atomic.Int32
}

func (g *countCats) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return g.real.Run(ctx, dir, env, args...)
}

func (g *countCats) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if subcommand(args) == "cat-file" {
		g.n.Add(1)
	}
	return g.real.(clone.StreamGit).Stream(ctx, dir, env, stdin, stdout, args...)
}

// #478: a plugin at the file limit was read with one git process per file, which
// passed the 60 s of a fetch on a slow Mac. The number of processes does not
// depend on the number of files.
func TestFetchReadsAllFilesWithOneGit(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
	fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
	want := map[string]string{"empty.txt": "", "no-newline.txt": "a", "looks-like-a-header.txt": strings.Repeat("0", 40) + " blob 3\nabc\n"}
	for i := range 60 {
		want[fmt.Sprintf("f/%02d.txt", i)] = strings.Repeat("line\n", i%7) + fmt.Sprint(i%5) // some files share one blob
	}
	for name, body := range want {
		fx.write("plugins/x/"+name, body, 0o644)
	}
	fx.write("plugins/x/run.sh", "#!/bin/sh\n", 0o755)
	fx.commit("one")
	f := newFetcher(t, fx)
	g := &countCats{real: execGit(t)}
	f.Git, f.testAnyGit = g, true
	found, err := f.Plugin(context.Background(), plainAddr, "x")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range want {
		got, err := os.ReadFile(filepath.Join(found.Dir, "x", name))
		if err != nil || string(got) != body {
			t.Errorf("%s = %q, %v; want %q", name, got, err, body)
		}
	}
	if st, err := os.Stat(filepath.Join(found.Dir, "x", "run.sh")); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("run.sh: %v %v, want 0700", st, err)
	}
	if n := g.n.Load(); n > 3 { // the marketplace, plugin.json, and one for every file
		t.Errorf("%d cat-file processes for %d files, want 3 at most", n, len(want)+2)
	}
}

// The answer of cat-file --batch is parsed against the listing: whatever does not
// match it exactly refuses the read, wherever the writes happen to be cut.
func TestBlobWriterRefusesWhatTheListingDidNotSay(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	files := []stagedFile{{dst: "x/one", e: treeEntry{mode: "100644", oid: a, path: "one", size: 3}}, {dst: "x/d/two", e: treeEntry{mode: "100755", oid: b, path: "d/two", size: 0}}}
	good := a + " blob 3\n1\n3\n" + b + " blob 0\n\n"
	for _, tc := range []struct {
		name, out string
		ok        bool
	}{
		{"exact", good, true},
		{"nothing", "", false},
		{"one file only", a + " blob 3\n1\n3\n", false},
		{"cut in a body", a + " blob 3\n1", false},
		{"cut before the last newline", good[:len(good)-1], false},
		{"more after the last file", good + "x", false},
		{"missing", a + " missing\n", false},
		{"another object", b + " blob 3\n1\n3\n" + b + " blob 0\n\n", false},
		{"another type", a + " tree 3\n1\n3\n" + b + " blob 0\n\n", false},
		{"longer than listed", a + " blob 4\n1\n34\n" + b + " blob 0\n\n", false},
		{"body runs over", a + " blob 3\n1\n34\n" + b + " blob 0\n\n", false},
		{"a header with no end", strings.Repeat("a", 1<<20), false},
	} {
		for _, step := range []int{1, 7, len(tc.out) + 1} {
			if step == 1 && len(tc.out) > 1<<10 {
				continue
			}
			t.Run(fmt.Sprintf("%s in pieces of %d", tc.name, step), func(t *testing.T) {
				dir := t.TempDir()
				root, err := os.OpenRoot(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				w := &blobWriter{root: root, files: files}
				var werr error
				for i := 0; i < len(tc.out) && werr == nil; i += step {
					_, werr = w.Write([]byte(tc.out[i:min(i+step, len(tc.out))]))
				}
				if err := w.finish(werr); (err == nil) != tc.ok {
					t.Fatalf("finish = %v, want ok %v", err, tc.ok)
				}
				if w.out != nil {
					t.Error("a file is still open")
				}
				if !tc.ok {
					return
				}
				one, err1 := os.ReadFile(filepath.Join(dir, "x/one"))
				two, err2 := os.Stat(filepath.Join(dir, "x/d/two"))
				if err1 != nil || string(one) != "1\n3" || err2 != nil || two.Size() != 0 || two.Mode().Perm() != 0o700 {
					t.Errorf("one = %q %v, two = %v %v", one, err1, two, err2)
				}
			})
		}
	}
}

// What stage is asked to read is checked before git starts.
func TestStageRefusesBeforeGit(t *testing.T) {
	good := treeEntry{mode: "100644", typ: "blob", oid: strings.Repeat("a", 40), path: "x", size: 1}
	for name, change := range map[string]func(*treeEntry){
		"over the file limit":  func(e *treeEntry) { e.size = DefaultLimits().FileBytes + 1 },
		"no size":              func(e *treeEntry) { e.size = -1 },
		"a second line":        func(e *treeEntry) { e.oid += "\nHEAD" },
		"a name, not an id":    func(e *treeEntry) { e.oid = "HEAD" },
		"an empty id":          func(e *treeEntry) { e.oid = "" },
		"an id with an option": func(e *treeEntry) { e.oid = "--batch-all-objects" },
	} {
		t.Run(name, func(t *testing.T) {
			e := good
			change(&e)
			g := &countCats{real: execGit(t)}
			r := &fetchRun{g: g, lim: DefaultLimits()}
			err := r.stage(context.Background(), t.TempDir(), []skillDir{{name: "s", files: []treeEntry{e}}})
			if err == nil || g.n.Load() != 0 {
				t.Fatalf("stage = %v after %d git processes, want a refusal before any", err, g.n.Load())
			}
			if name == "over the file limit" && !errors.Is(err, errOverCap) {
				t.Errorf("%v is not errOverCap", err)
			}
		})
	}
}

// The same through a real git: a listing that is wrong on the first of many files
// ends the read there, with nothing after it written.
func TestStageStopsAtTheFirstWrongFile(t *testing.T) {
	fx := newFixture(t, "main")
	for i := range 40 {
		fx.write(fmt.Sprintf("s/%02d.bin", i), strings.Repeat(string(rune('a'+i%26)), 200<<10), 0o644)
	}
	fx.commit("one")
	r := &fetchRun{g: clone.ExecGit{Bin: "git", OwnGroup: true}, env: os.Environ(), repo: fx.dir, lim: DefaultLimits()}
	tree, err := r.lsTree(context.Background(), "HEAD")
	if err != nil || len(tree) != 40 {
		t.Fatalf("lsTree = %d, %v", len(tree), err)
	}
	stage := func() (string, error) {
		dir := t.TempDir()
		return dir, r.stage(context.Background(), dir, []skillDir{{dir: "s", name: "s", files: tree}})
	}
	if dir, err := stage(); err != nil {
		t.Fatal(err)
	} else if got, _ := os.ReadDir(filepath.Join(dir, "s")); len(got) != 40 {
		t.Fatalf("%d files, want 40", len(got))
	}
	tree[0].size--
	dir, err := stage()
	if err == nil || !strings.Contains(err.Error(), tree[0].path) {
		t.Fatalf("stage = %v, want an error that names %s", err, tree[0].path)
	}
	if got, _ := os.ReadDir(filepath.Join(dir, "s")); len(got) != 0 {
		t.Errorf("%d files were written after the wrong one", len(got))
	}
}
