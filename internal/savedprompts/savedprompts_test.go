package savedprompts

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/launcher"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "saved-prompts.json")
	return New(p), p
}

func item(kind Kind, name, project, text string) Item {
	return Item{Kind: kind, Name: name, Project: project, Text: text}
}

func add(t *testing.T, s *Store, it Item) Item {
	t.Helper()
	got, err := s.Add(it, nil)
	if err != nil {
		t.Fatalf("Add(%q): %v", it.Name, err)
	}
	return got
}

func list(t *testing.T, s *Store) []Item {
	t.Helper()
	got, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return got
}

func read(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// refused asserts err is a *BadError whose sentence repeats nothing of marker.
func refused(t *testing.T, label string, err error, marker string) {
	t.Helper()
	var bad *BadError
	if !errors.As(err, &bad) {
		t.Errorf("%s: err = %v, want *BadError", label, err)
		return
	}
	if marker != "" && strings.Contains(err.Error(), marker) {
		t.Errorf("%s: the error repeats the input: %q", label, err)
	}
}

func TestCheckCommand(t *testing.T) {
	for _, ok := range []string{"git status -s", "  ls  ", "ls\n", "echo 'ü 漢字'", strings.Repeat("a", 2<<10)} {
		if err := Check(item(Command, "n", "", ok)); err != nil {
			t.Errorf("Check(%.30q) = %v, want nil", ok, err)
		}
	}
	const m = "zzmarker"
	for label, text := range map[string]string{
		"empty":       "",
		"blank":       "  \n ",
		"two lines":   m + "\n" + m,
		"inner CR":    m + "\r" + m,
		"tab":         m + "\t" + m,
		"paste end":   "\x1b[201~" + m,
		"bidi":        m + "\u202e",
		"zero width":  m + "\u200b" + m,
		"line sep":    m + "\u2028" + m,
		"para sep":    m + "\u2029" + m,
		"tag":         m + "\U000E0041",
		"NUL":         m + "\x00",
		"C1":          m + "\u009b",
		"bad utf8":    m + "\xff",
		"too long":    m + strings.Repeat("a", 2<<10+1-len(m)),
		"leading VT":  "\v" + m,
		"trailing FF": m + "\f",
		"leading NEL": "\u0085" + m,
		"trailing LS": m + "\u2028",
		"leading BOM": "\ufeff" + m,
	} {
		refused(t, label, Check(item(Command, "n", "", text)), m)
	}
}

func TestCheckPrompt(t *testing.T) {
	for _, ok := range []string{"line one\nline\ttwo", "continue", strings.Repeat("a", 8<<10)} {
		if err := Check(item(Prompt, "n", "", ok)); err != nil {
			t.Errorf("Check(%.30q) = %v, want nil", ok, err)
		}
	}
	if launcher.ValidatePrompt("continue") == nil {
		t.Error("ValidatePrompt(continue) passes: the one-word rule is gone")
	}
	const m = "zzmarker"
	for label, text := range map[string]string{
		"empty":       " \n\t",
		"ESC":         m + " \x1b[201~",
		"inner CR":    m + "\r" + m,
		"bidi":        m + "\u202e",
		"leading VT":  "\v" + m,
		"trailing FF": m + "\f",
		"leading BOM": "\ufeff" + m,
		"too long":    m + strings.Repeat("a", 8<<10+1-len(m)),
		"bad utf8":    m + "\xff",
	} {
		refused(t, label, Check(item(Prompt, "n", "", text)), m)
	}
}

func TestCheckNameKindProject(t *testing.T) {
	if err := Check(item(Prompt, strings.Repeat("ü", 80), "my project", "x y")); err != nil {
		t.Errorf("80 characters: %v", err)
	}
	const m = "zzmarker"
	for _, name := range []string{"", "  ", strings.Repeat("a", 81), m + "\n" + m, m + "\u200b", m + "\u2028" + m, m + "\x1b", m + "\xff", "\v" + m} {
		refused(t, fmt.Sprintf("name %q", name), Check(item(Prompt, name, "", "x y")), m)
	}
	refused(t, "kind", Check(item("zzmarker", "n", "", "x")), m)
	refused(t, "project", Check(item(Prompt, "n", m+"\n", "x")), m)
}

func TestAddListUpdateDelete(t *testing.T) {
	s, _ := newStore(t)
	if got := list(t, s); got == nil || len(got) != 0 {
		t.Fatalf("missing file: %#v, want an empty list", got)
	}
	a := add(t, s, Item{ID: "chosen", Rev: 9, Kind: Prompt, Name: " Review ", Project: "web", Text: "  review it\n"})
	if len(a.ID) != 12 || strings.Trim(a.ID, "0123456789abcdef") != "" || a.Rev != 1 || a.Name != "Review" || a.Text != "review it" || a.Updated.IsZero() {
		t.Fatalf("added = %+v", a)
	}
	b := add(t, s, item(Command, "Status", "", "git status"))
	if a.ID == b.ID {
		t.Fatal("two items share an id")
	}
	// The page sends no kind.
	edit := Item{ID: a.ID, Rev: 1, Name: "Review all", Text: "review all of it"}
	var was, now Item
	got, err := s.Update(edit, func(w, n Item) error { was, now = w, n; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if got.Rev != 2 || got.Kind != Prompt || got.Project != "" || got.Name != "Review all" || was.Name != "Review" || now != got {
		t.Fatalf("updated = %+v, was = %+v", got, was)
	}
	// Another store on the same file sees the same items.
	l := list(t, New(s.path))
	if len(l) != 2 || l[0].Text != "review all of it" || !l[0].Updated.Equal(got.Updated) || l[1].ID != b.ID {
		t.Fatalf("reread = %+v", l)
	}
	var gone Item
	if err := s.Delete(b.ID, func(it Item) error { gone = it; return nil }); err != nil {
		t.Fatal(err)
	}
	if gone.ID != b.ID || len(list(t, s)) != 1 {
		t.Fatalf("delete: before got %+v, list %+v", gone, list(t, s))
	}
	if err := s.Delete(b.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v", err)
	}
	if _, err := s.Update(Item{ID: b.ID, Rev: 1, Name: "n", Text: "x"}, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of a gone item = %v", err)
	}
}

func TestRefusedChangeWritesNothing(t *testing.T) {
	s, p := newStore(t)
	a := add(t, s, item(Command, "n", "", "ls"))
	old := read(t, p)
	_, err := s.Add(item(Command, "n", "", "a\nb"), nil)
	refused(t, "add", err, "")
	_, err = s.Update(Item{ID: a.ID, Rev: 1, Name: "n", Text: "a\x1bb"}, nil)
	refused(t, "update", err, "")
	if !bytes.Equal(old, read(t, p)) {
		t.Fatal("a refused change wrote the file")
	}
}

func TestUpdateOldRev(t *testing.T) {
	s, p := newStore(t)
	a := add(t, s, item(Prompt, "n", "", "first text"))
	if _, err := s.Update(Item{ID: a.ID, Rev: 1, Name: "n", Text: "second text"}, nil); err != nil {
		t.Fatal(err)
	}
	old := read(t, p)
	for _, rev := range []int{0, 1, 3} {
		if _, err := s.Update(Item{ID: a.ID, Rev: rev, Name: "n", Text: "third text"}, nil); !errors.Is(err, ErrChanged) {
			t.Errorf("rev %d: %v, want ErrChanged", rev, err)
		}
	}
	if !bytes.Equal(old, read(t, p)) {
		t.Fatal("an old save changed the file")
	}
}

func TestUpdateCannotChangeKind(t *testing.T) {
	s, p := newStore(t)
	a := add(t, s, item(Prompt, "n", "", "ls"))
	old := read(t, p)
	_, err := s.Update(Item{ID: a.ID, Rev: 1, Kind: Command, Name: "n", Text: "ls"}, nil)
	refused(t, "kind", err, "")
	if !bytes.Equal(old, read(t, p)) {
		t.Fatal("the file changed")
	}
}

// seed writes n items of a project straight to the file.
func seed(t *testing.T, p, project, text string, n int) {
	t.Helper()
	var b strings.Builder
	b.WriteString(`{"version":1,"items":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":"%012x","kind":"prompt","name":"n","project":%q,"text":%q,"rev":1,"updated":"2026-01-02T03:04:05Z"}`, i, project, text)
	}
	b.WriteString(`]}`)
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLimits(t *testing.T) {
	for _, full := range []string{"web", ""} {
		s, p := newStore(t)
		seed(t, p, full, "x", 100)
		if _, err := s.Add(item(Command, "n", full, "ls"), nil); !errors.Is(err, ErrFull) || errors.Is(err, ErrFullText) {
			t.Errorf("101st in %q: %v, want ErrFull", full, err)
		}
		other := add(t, s, item(Command, "n", "other", "ls"))
		old := read(t, p)
		if _, err := s.Update(Item{ID: other.ID, Rev: 1, Name: "n", Project: full, Text: "ls"}, nil); !errors.Is(err, ErrFull) || errors.Is(err, ErrFullText) {
			t.Errorf("move into full %q: %v, want ErrFull", full, err)
		}
		if !bytes.Equal(old, read(t, p)) {
			t.Error("a refused move wrote the file")
		}
		// An item of the full place can still be edited.
		if _, err := s.Update(Item{ID: "000000000000", Rev: 1, Name: "m", Project: full, Text: "y"}, nil); err != nil {
			t.Errorf("edit in full %q: %v", full, err)
		}
	}
}

func TestTextLimitInAll(t *testing.T) {
	s, p := newStore(t)
	text := strings.Repeat("a", 8<<10)
	seed(t, p, "web", text, 512) // 4 MiB exactly
	if _, err := s.Add(item(Command, "n", "other", "l"), nil); !errors.Is(err, ErrFullText) || !errors.Is(err, ErrFull) {
		t.Errorf("past 4 MiB: %v, want ErrFullText, which is an ErrFull", err)
	}
	if _, err := s.Update(Item{ID: "000000000000", Rev: 1, Name: "n", Project: "web", Text: "shorter"}, nil); err != nil {
		t.Errorf("shrinking: %v", err)
	}
}

func TestAuditFirst(t *testing.T) {
	s, p := newStore(t)
	a := add(t, s, item(Prompt, "n", "web", "review it"))
	old := read(t, p)
	no := errors.New("no audit")
	_, addErr := s.Add(item(Command, "n", "", "ls"), func(Item) error { return no })
	_, updErr := s.Update(Item{ID: a.ID, Rev: 1, Name: "m", Text: "x"}, func(_, _ Item) error { return no })
	delErr := s.Delete(a.ID, func(Item) error { return no })
	n, projErr := s.DeleteProject("web", func([]Item) error { return no })
	for label, err := range map[string]error{"add": addErr, "update": updErr, "delete": delErr, "project": projErr} {
		if !errors.Is(err, no) {
			t.Errorf("%s: %v, want the audit error", label, err)
		}
	}
	if n != 0 || !bytes.Equal(old, read(t, p)) {
		t.Fatalf("n = %d; the file must be unchanged", n)
	}
}

func TestWriteFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only folder")
	}
	s, p := newStore(t)
	a := add(t, s, item(Prompt, "n", "web", "review it"))
	old := read(t, p)
	dir := filepath.Dir(p)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, addErr := s.Add(item(Command, "n", "", "ls"), nil)
	_, updErr := s.Update(Item{ID: a.ID, Rev: 1, Name: "m", Text: "x"}, nil)
	delErr := s.Delete(a.ID, nil)
	n, projErr := s.DeleteProject("web", nil)
	for label, err := range map[string]error{"add": addErr, "update": updErr, "delete": delErr, "project": projErr} {
		if err == nil {
			t.Errorf("%s: no error", label)
		}
	}
	if n != 0 || !bytes.Equal(old, read(t, p)) {
		t.Fatalf("n = %d; the old file must stay", n)
	}
}

func TestUnreadable(t *testing.T) {
	good := `{"id":"0123456789ab","kind":"prompt","name":"n","text":"review it","rev":1,"updated":"2026-01-02T03:04:05Z"}`
	one := func(from, to string) string {
		return `{"version":1,"items":[` + strings.Replace(good, from, to, 1) + `]}`
	}
	cases := map[string]string{
		"empty":            "",
		"broken":           `{"version":1,"items":[`,
		"null":             "null",
		"no version":       `{"items":[]}`,
		"version 2":        `{"version":2,"items":[]}`,
		"newer shape":      `{"version":2,"items":{"a":1}}`,
		"trailing":         `{"version":1,"items":[]} {}`,
		"unknown field":    `{"version":1,"items":[],"zzmarker":1}`,
		"unknown in item":  one(`"rev":1`, `"rev":1,"zzmarker":1`),
		"ESC by hand":      one(`review it`, `zzmarker \u001b[201~`),
		"format by hand":   one(`review it`, "zzmarker\u200b"),
		"untrimmed":        one(`review it`, ` zzmarker`),
		"bad utf8":         one(`review it`, "zzmarker\xff"),
		"bad id":           one(`0123456789ab`, `zzmarker`),
		"bad kind":         one(`"prompt"`, `"zzmarker"`),
		"rev 0":            one(`"rev":1`, `"rev":0`),
		"same id twice":    `{"version":1,"items":[` + good + `,` + good + `]}`,
		"too large a file": `{"version":1,"items":[]}` + strings.Repeat(" ", maxFile),
	}
	for label, content := range cases {
		s, p := newStore(t)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		called := false
		saw := func() error { called = true; return nil }
		_, listErr := s.List()
		_, addErr := s.Add(item(Command, "n", "", "ls"), func(Item) error { return saw() })
		_, updErr := s.Update(Item{ID: "0123456789ab", Rev: 1, Name: "n", Text: "x"}, func(_, _ Item) error { return saw() })
		delErr := s.Delete("0123456789ab", func(Item) error { return saw() })
		_, projErr := s.DeleteProject("web", func([]Item) error { return saw() })
		for op, err := range map[string]error{"list": listErr, "add": addErr, "update": updErr, "delete": delErr, "project": projErr} {
			if !errors.Is(err, ErrUnreadable) {
				t.Errorf("%s/%s: %v, want ErrUnreadable", label, op, err)
			} else if strings.Contains(err.Error(), "zzmarker") {
				t.Errorf("%s/%s: the error repeats the file: %v", label, op, err)
			}
		}
		if called || string(read(t, p)) != content {
			t.Errorf("%s: audited = %v, or the file changed", label, called)
		}
	}
}

func TestUnreadableFileMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	s, p := newStore(t)
	add(t, s, item(Command, "n", "", "ls"))
	old := read(t, p)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(item(Command, "n", "", "ls"), nil); !errors.Is(err, ErrUnreadable) {
		t.Errorf("Add = %v, want ErrUnreadable", err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(old, read(t, p)) {
		t.Fatal("the file changed")
	}
}

func TestDeleteProjectOnlyItsOwn(t *testing.T) {
	s, p := newStore(t)
	add(t, s, item(Command, "one", "a", "ls"))
	add(t, s, item(Command, "all", "", "ls"))
	add(t, s, item(Command, "near", "a-b", "ls"))
	add(t, s, item(Prompt, "two", "a", "review it"))
	old := read(t, p)
	for _, name := range []string{"", "gone"} {
		n, err := s.DeleteProject(name, func([]Item) error { t.Errorf("before called for %q", name); return nil })
		if n != 0 || err != nil {
			t.Errorf("DeleteProject(%q) = %d, %v", name, n, err)
		}
	}
	if !bytes.Equal(old, read(t, p)) {
		t.Fatal("nothing to delete, yet the file changed")
	}
	var names []string
	n, err := s.DeleteProject("a", func(its []Item) error {
		for _, it := range its {
			names = append(names, it.Name)
		}
		return nil
	})
	if n != 2 || err != nil || strings.Join(names, ",") != "one,two" {
		t.Fatalf("DeleteProject = %d, %v, %v", n, err, names)
	}
	left := list(t, s)
	if len(left) != 2 || left[0].Name != "all" || left[1].Name != "near" {
		t.Fatalf("left = %+v", left)
	}
}

func TestMode0600(t *testing.T) {
	s, p := newStore(t)
	// A file that was made readable is replaced, not written in place.
	if err := os.WriteFile(p, []byte(`{"version":1,"items":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	add(t, s, item(Command, "n", "", "ls"))
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", fi.Mode().Perm())
	}
}

func TestNewTouchesNothing(t *testing.T) {
	_, p := newStore(t)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("New made the file: %v", err)
	}
}

func TestConcurrentAdds(t *testing.T) {
	s, _ := newStore(t)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			if _, err := s.Add(item(Command, fmt.Sprint(i), "", "ls"), nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(list(t, s)); n != 50 {
		t.Fatalf("items = %d, want 50", n)
	}
}
