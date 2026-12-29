package clone

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

func TestBoxNoteNames(t *testing.T) {
	data := t.TempDir()
	write := func(rel, content string) {
		path := filepath.Join(data, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	names := func(wantSure bool, want ...string) {
		t.Helper()
		got, sure := BoxNoteNames(data, func() bool { return false })
		var have []string
		for n := range got {
			have = append(have, n)
		}
		sort.Strings(have)
		sort.Strings(want)
		if sure != wantSure || !slices.Equal(have, want) {
			t.Errorf("BoxNoteNames = %q, %v; want %q, %v", have, sure, want, wantSure)
		}
	}

	// No clone ever: nothing came home.
	names(true)
	// A clone and no record at all: the records are lost.
	write("clone-dirs", "/copies/one\n")
	names(false)

	// Every record counts, whatever repository it is of, and an entry that owns
	// no host file too.
	write("memory-home/0a0a0a0a0a0a.json", `{"clone_dir":"/copies/one","slug":"-one","account":"work",
		"notes":{"a.md":{"host":"a.box.md","sha256":"0"},"b.md":{"host":"","sha256":"0"}}}`)
	write("memory-home/0b0b0b0b0b0b.json", `{"clone_dir":"/copies/two","slug":"-two"}`)
	write("memory-home/.tmp-0123.json", `half a rec`)
	// What a box's memory holds, a record that was started again knows nothing of.
	write("boxstate/.conversations/0b0b0b0b0b0b/-two/memory/c.md", "a note\n")
	write("boxstate/.conversations/0b0b0b0b0b0b/-two/memory/MEMORY.md", "the index\n")
	// Each name also as a merge of an account's memory folder would give it.
	all := []string{"a.md", "a.work.md", "a.box.md", "a.box.work.md", "b.md", "b.work.md", "c.md", "c.work.md"}
	names(true, all...)
	// A caller that does not wait gets no sure answer.
	if _, sure := BoxNoteNames(data, func() bool { return true }); sure {
		t.Errorf("sure of names it did not read")
	}

	write("memory-home/0c0c0c0c0c0c.json", `{`)
	names(false, all...)
	if err := os.Remove(filepath.Join(data, "memory-home/0c0c0c0c0c0c.json")); err != nil {
		t.Fatal(err)
	}
	write("memory-home/not-a-key.json", `{}`)
	names(false, all...)
	if err := os.Remove(filepath.Join(data, "memory-home/not-a-key.json")); err != nil {
		t.Fatal(err)
	}

	// A memory folder that cannot be listed hides what it holds.
	memory := filepath.Join(data, "boxstate/.conversations/0a0a0a0a0a0a/-one/memory")
	if err := os.MkdirAll(filepath.Dir(memory), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(data, memory); err != nil {
		t.Fatal(err)
	}
	names(false, all...)

	if got, sure := BoxNoteNames("", func() bool { return false }); sure || len(got) != 0 {
		t.Errorf("no data folder: %v %v", got, sure)
	}
}
