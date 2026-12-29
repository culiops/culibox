package skillruns

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// shipAt is the SKILL.md of the skill "ship" under a project's folder or a home.
func shipAt(base string) string { return filepath.Join(base, ".claude", "skills", "ship", "SKILL.md") }

// find is FindSkill, within a time no pipe would give.
func (w *world) find(p Project, name, whose string, accept ...string) (*SkillFile, error) {
	w.t.Helper()
	type found struct {
		f   *SkillFile
		err error
	}
	done := make(chan found, 1)
	go func() {
		f, err := w.c.FindSkill(context.Background(), p, name, whose, accept)
		done <- found{f, err}
	}()
	select {
	case got := <-done:
		if got.f != nil {
			w.t.Cleanup(func() { got.f.Close() })
		}
		return got.f, got.err
	case <-time.After(10 * time.Second):
		w.t.Fatal("FindSkill did not come back")
		return nil, nil
	}
}

// inHome is a project whose folder is the home, with content as its skill.
func inHome(content string) func(w *world, p *Project, project, person string) {
	return func(w *world, p *Project, _, person string) {
		p.Folder = w.home
		w.write(person, content)
	}
}

// folderMode writes project's words to the project's skill and person's to the home's ("" for none; both, when
// more is given, is the project's), and gives the folder of the first of them mode.
func folderMode(mode os.FileMode, projects, persons string, more ...string) func(w *world, p *Project, project, person string) {
	return func(w *world, _ *Project, project, person string) {
		if os.Getuid() == 0 {
			w.t.Skip("root writes it all the same")
		}
		if len(more) > 0 {
			w.write(project, more[0])
		}
		var shut string
		if projects != "" {
			w.write(project, projects)
			shut = filepath.Dir(project)
		}
		if persons != "" {
			w.write(person, persons)
			shut = filepath.Dir(person)
		}
		if err := os.Chmod(shut, mode); err != nil {
			w.t.Fatal(err)
		}
		w.t.Cleanup(func() { _ = os.Chmod(shut, 0o700) })
	}
}

// homeLinked is a project that keeps the home's skills, which are a link to it.
func homeLinked(content string) func(w *world, p *Project, project, person string) {
	return func(w *world, _ *Project, project, person string) {
		w.write(project, content)
		w.link(filepath.Dir(filepath.Dir(project)), filepath.Dir(filepath.Dir(person)))
	}
}

// accountLinked is homeLinked for an account's skills.
func accountLinked(content string) func(w *world, p *Project, project, person string) {
	return func(w *world, _ *Project, project, _ string) {
		w.write(project, content)
		w.link(filepath.Dir(filepath.Dir(project)), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
	}
}

// linkedProject is a project's skill that is a link, with content there and in
// the home.
func linkedProject(content string) func(w *world, p *Project, project, person string) {
	return func(w *world, _ *Project, project, person string) {
		away := filepath.Join(w.home, "kit", "ship")
		w.write(filepath.Join(away, "SKILL.md"), content)
		w.link(away, filepath.Dir(project))
		w.write(person, content)
	}
}

func TestFindSkill(t *testing.T) {
	body := skillFile("ship", "Ship it.")
	other := skillFile("ship", "Ship it later.")
	longest := body + strings.Repeat("y", maxLoadedBytes-len(body))
	mine, own := "~/proj/.claude/skills/ship", "~/.claude/skills/ship"
	for _, c := range []struct {
		name string
		// lay makes the files; project and person are where the two SKILL.md go.
		lay   func(w *world, p *Project, project, person string)
		text  string // the accepted text, body when ""
		whose string // whose the finding says the skill is; the project's when ""
		want  error
		place string
	}{
		{name: "project skill", place: mine, lay: func(w *world, _ *Project, project, _ string) { w.write(project, body) }},
		{name: "person skill", whose: WhosePerson, place: own, lay: func(w *world, _ *Project, _, person string) { w.write(person, body) }},
		{name: "account skill", whose: WhosePerson, place: "…/work/skills/ship", lay: func(w *world, _ *Project, _, _ string) {
			w.write(filepath.Join(w.data, "accounts", "work", "claude", "skills", "ship", "SKILL.md"), body)
		}},
		{name: "no project folder", whose: WhosePerson, place: own, lay: func(w *world, p *Project, _, person string) {
			p.Folder = ""
			w.write(person, body)
		}},
		{name: "other bytes", want: ErrSkillChanged, lay: func(w *world, _ *Project, project, _ string) { w.write(project, other) }},
		{name: "gone", want: ErrSkillChanged, lay: func(*world, *Project, string, string) {}},
		{name: "a file where the skill's folder was", want: ErrSkillChanged, lay: func(w *world, _ *Project, project, _ string) {
			w.write(filepath.Dir(project), body)
		}},
		{name: "the same bytes in two places", want: ErrSkillTwice, lay: func(w *world, _ *Project, project, person string) {
			w.write(project, body)
			w.write(person, body)
		}},
		{name: "the same bytes in the home and an account", whose: WhosePerson, want: ErrSkillTwice, lay: func(w *world,
			_ *Project, _, person string) {
			w.write(person, body)
			w.write(filepath.Join(w.data, "accounts", "work", "claude", "skills", "ship", "SKILL.md"), body)
		}},
		{name: "the same bytes in two places, asked as the person's", whose: WhosePerson, want: ErrSkillTwice,
			lay: func(w *world, _ *Project, project, person string) {
				w.write(project, body)
				w.write(person, body)
			}},
		// The home's skills are the person's, loaded by every project: never given as
		// one project's.
		{name: "the home as the project, asked as the project's", want: ErrSkillNotWritable, lay: inHome(body)},
		{name: "the home as the project, asked as the person's", whose: WhosePerson, place: own, lay: inHome(body)},
		{name: "the home as the project, edited, asked as the project's", want: ErrSkillNotWritable, lay: inHome(other)},
		{name: "the home as the project, edited, asked as the person's", whose: WhosePerson, want: ErrSkillChanged, lay: inHome(other)},
		{name: "the home links to the project's, asked as the project's", want: ErrSkillNotWritable, lay: homeLinked(body)},
		{name: "the home links to the project's, asked as the person's", whose: WhosePerson, want: ErrSkillNotWritable, lay: homeLinked(body)},
		{name: "an account links to the project's, asked as the project's", want: ErrSkillNotWritable, lay: accountLinked(body)},
		{name: "an account links to the project's, asked as the person's", whose: WhosePerson, want: ErrSkillNotWritable,
			lay: accountLinked(body)},
		{name: "other bytes in the project, ours in the home, the person's", whose: WhosePerson, place: own, lay: func(w *world,
			_ *Project, project, person string) {
			w.write(project, other)
			w.write(person, body)
		}},
		{name: "other bytes in the project, ours in the home, the project's", want: ErrSkillChanged, lay: func(w *world,
			_ *Project, project, person string) {
			w.write(project, other)
			w.write(person, body)
		}},
		{name: "a linked project skill, ours in the home, the project's", want: ErrSkillNotWritable, lay: linkedProject(body)},
		{name: "a linked project skill, ours in the home, the person's", whose: WhosePerson, place: own, lay: linkedProject(body)},
		{name: "a hard linked project skill, ours in the home, the project's", want: ErrSkillNotWritable, lay: func(w *world,
			_ *Project, project, person string) {
			w.write(project, body)
			if err := os.Link(project, filepath.Join(w.home, "second.md")); err != nil {
				w.t.Fatal(err)
			}
			w.write(person, body)
		}},
		// The other owner's refused file says nothing of whose.
		{name: "edited in the project, refused in the home, the project's", want: ErrSkillChanged, lay: func(w *world, _ *Project,
			project, person string) {
			w.write(project, other)
			w.write(person, "\ufeff"+body)
		}},
		{name: "edited in the home, linked in the project, the person's", whose: WhosePerson, want: ErrSkillChanged, lay: func(w *world,
			_ *Project, project, person string) {
			w.link(filepath.Join(w.home, "kit", "ship"), filepath.Dir(project))
			w.write(filepath.Join(w.home, "kit", "ship", "SKILL.md"), body)
			w.write(person, other)
		}},
		{name: "a refused one in the home, ours in the project", place: mine, lay: func(w *world, _ *Project, project, person string) {
			w.write(project, body)
			w.write(person, "\ufeff"+body)
		}},
		{name: "a refused one in the home, asked as the person's", whose: WhosePerson, want: ErrSkillNotWritable, lay: func(w *world,
			_ *Project, project, person string) {
			w.write(project, body)
			w.write(person, "\ufeff"+body)
		}},
		// An account that takes over the home's skills has a link to them.
		{name: "an account linked to the home", whose: WhosePerson, place: own, lay: func(w *world, _ *Project, _, person string) {
			w.write(person, body)
			w.link(filepath.Join(w.home, ".claude", "skills"), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
		}},
		{name: "an account linked to the home, edited there", whose: WhosePerson, want: ErrSkillChanged, lay: func(w *world,
			_ *Project, _, person string) {
			w.write(person, other)
			w.link(filepath.Join(w.home, ".claude", "skills"), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
		}},
		{name: "an account linked elsewhere", whose: WhosePerson, want: ErrSkillNotWritable, lay: func(w *world, _ *Project, _, person string) {
			w.write(person, other)
			w.write(filepath.Join(w.home, "kit", "ship", "SKILL.md"), body)
			w.link(filepath.Join(w.home, "kit"), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
		}},
		// Only an account's link is passed over, not the person's own nor a project's.
		{name: "the home links to an account's, edited there", whose: WhosePerson, want: ErrSkillNotWritable, lay: func(w *world,
			_ *Project, _, person string) {
			skills := filepath.Join(w.data, "accounts", "work", "claude", "skills")
			w.write(filepath.Join(skills, "ship", "SKILL.md"), other)
			w.link(skills, filepath.Dir(filepath.Dir(person)))
		}},
		{name: "a project skill linked to the home's", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, person string) {
			w.write(person, body)
			w.link(filepath.Dir(person), filepath.Dir(project))
		}},
		// The links that stay inside the project's folder: os.Root would follow them.
		{name: "the skill's folder is a link", want: ErrSkillNotWritable, lay: func(w *world, p *Project, project, _ string) {
			w.write(filepath.Join(p.Folder, "kept", "SKILL.md"), body)
			w.link("../../kept", filepath.Dir(project))
		}},
		{name: "SKILL.md is a link", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, _ string) {
			w.write(filepath.Join(filepath.Dir(project), "real.md"), body)
			w.link("real.md", project)
		}},
		{name: ".claude/skills is a link", want: ErrSkillNotWritable, lay: func(w *world, p *Project, _, _ string) {
			w.write(filepath.Join(p.Folder, "kept", "ship", "SKILL.md"), body)
			w.link("../kept", filepath.Join(p.Folder, ".claude", "skills"))
		}},
		{name: ".claude is a link", want: ErrSkillNotWritable, lay: func(w *world, p *Project, _, _ string) {
			w.write(filepath.Join(p.Folder, "kept", "skills", "ship", "SKILL.md"), body)
			w.link("kept", filepath.Join(p.Folder, ".claude"))
		}},
		{name: "a link out of the folder", want: ErrSkillNotWritable, lay: func(w *world, p *Project, _, _ string) {
			w.write(filepath.Join(w.home, "kit", "ship", "SKILL.md"), body)
			w.link(filepath.Join(w.home, "kit"), filepath.Join(p.Folder, ".claude", "skills"))
		}},
		{name: "a linked .claude without the skill", want: ErrSkillChanged, lay: func(w *world, p *Project, _, _ string) {
			w.mkdir(filepath.Join(p.Folder, "kept"))
			w.link("kept", filepath.Join(p.Folder, ".claude"))
		}},
		{name: "a hard link", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, _ string) {
			w.write(project, body)
			if err := os.Link(project, filepath.Join(w.home, "second.md")); err != nil {
				w.t.Fatal(err)
			}
		}},
		{name: "a pipe", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, _ string) {
			w.mkdir(filepath.Dir(project))
			if err := unix.Mkfifo(project, 0o600); err != nil {
				w.t.Fatal(err)
			}
		}},
		{name: "a pipe for the skill's folder", want: ErrSkillChanged, lay: func(w *world, _ *Project, project, _ string) {
			w.mkdir(filepath.Dir(filepath.Dir(project)))
			if err := unix.Mkfifo(filepath.Dir(project), 0o600); err != nil {
				w.t.Fatal(err)
			}
		}},
		{name: "protected by its mode", want: ErrSkillReadOnly, lay: func(w *world, _ *Project, project, _ string) {
			w.write(project, body)
			if err := os.Chmod(project, 0o444); err != nil {
				w.t.Fatal(err)
			}
		}},
		{name: "protected by its mode, other words", want: ErrSkillReadOnly, lay: func(w *world, _ *Project, project, _ string) {
			w.write(project, other)
			if err := os.Chmod(project, 0o444); err != nil {
				w.t.Fatal(err)
			}
		}},
		{name: "its folder may not be written", want: ErrSkillReadOnly, lay: folderMode(0o500, body, "")},
		// The owner may not, whatever the bits of the others say: the system is asked, not the bits.
		{name: "its folder may not be written by us", want: ErrSkillReadOnly, lay: folderMode(0o577, body, "")},
		{name: "a folder that may not be written, other words", want: ErrSkillChanged, lay: folderMode(0o500, other, "")},
		{name: "the person's, its folder may not be written", whose: WhosePerson, want: ErrSkillReadOnly,
			lay: folderMode(0o500, "", body)},
		// Read by an agent all the same, so it is a second file.
		{name: "the same bytes in the home's, its folder may not be written", want: ErrSkillTwice, lay: folderMode(0o500, "", body,
			body)},
		{name: "a folder named SKILL.md", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, _ string) { w.mkdir(project) }},
		{name: "a BOM", text: "\ufeff" + body, want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, _ string) {
			w.write(project, "\ufeff"+body)
		}},
		{name: "CRLF", text: strings.ReplaceAll(body, "\n", "\r\n"), want: ErrSkillNotWritable,
			lay: func(w *world, _ *Project, project, _ string) {
				w.write(project, strings.ReplaceAll(body, "\n", "\r\n"))
			}},
		{name: "the longest read", text: longest, place: mine, lay: func(w *world, _ *Project, project, _ string) { w.write(project, longest) }},
		{name: "one byte longer", text: longest + "y", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, _ string) {
			w.write(project, longest+"y")
		}},
		{name: "the project's folder is in a box's copy", want: ErrSkillNotWritable, lay: func(w *world, p *Project, project, _ string) {
			w.write(project, body)
			w.write(filepath.Join(w.data, "clone-dirs"), p.Folder+"\n")
		}},
		{name: "the person's own link to the project", place: mine, lay: func(w *world, p *Project, project, _ string) {
			w.write(project, body)
			p.Folder = filepath.Join(w.home, "short")
			w.link(w.proj, p.Folder)
		}},
		// A box in place in the folder above put a link where the project was.
		{name: "a box's link to the project", want: ErrSkillNotWritable, lay: func(w *world, p *Project, _, _ string) {
			mono := filepath.Join(w.home, "mono")
			w.boxedIn(mono)
			w.write(shipAt(filepath.Join(w.home, "elsewhere")), body)
			p.Folder = filepath.Join(mono, "svc")
			w.link(filepath.Join(w.home, "elsewhere"), p.Folder)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			p := w.project()
			c.lay(w, &p, shipAt(w.proj), shipAt(w.home))
			text := c.text
			if text == "" {
				text = body
			}
			f, err := w.find(p, "ship", cmp.Or(c.whose, WhoseProject), sha("not this"), sha(text))
			if !errors.Is(err, c.want) || (err == nil) != (f != nil) {
				t.Fatalf("got %v (file %v), want %v", err, f != nil, c.want)
			}
			if f != nil && (f.Text != text || f.SHA != sha(text) || f.Place != c.place) {
				t.Errorf("place %q, sha %s, %d bytes; want %q", f.Place, f.SHA, len(f.Text), c.place)
			}
			if err != nil && (strings.Contains(err.Error(), w.root) || strings.Contains(err.Error(), "Ship it")) {
				t.Errorf("the error says too much: %v", err)
			}
		})
	}
}

// Two skills of one name are told apart, to a person by the folder that holds the skills folder, and to CuliBox by a
// digest of the file's path. The picker says the same words as the button, and neither names a whole path.
func TestFindSkillTellsTwoApart(t *testing.T) {
	w := newWorld(t)
	p := w.project()
	p.Folder = filepath.Join(w.root, "far", "shop")
	lay := map[string]struct{ whose, dir, place string }{
		"of the project": {WhoseProject, filepath.Join(p.Folder, ".claude", "skills", "ship"), "…/shop/.claude/skills/ship"},
		"of one account": {WhosePerson, filepath.Join(w.data, "accounts", "work", "claude", "skills", "ship"), "…/work/skills/ship"},
		"of another":     {WhosePerson, filepath.Join(w.data, "accounts", "own", "claude", "skills", "ship"), "…/own/skills/ship"},
	}
	for words, c := range lay {
		w.write(filepath.Join(c.dir, "SKILL.md"), skillFile("ship", words))
	}
	paths := map[string]bool{}
	for words, c := range lay {
		f, err := w.find(p, "ship", c.whose, sha(skillFile("ship", words)))
		if err != nil {
			t.Fatalf("%s: %v", words, err)
		}
		if want := sha(filepath.Join(c.dir, "SKILL.md")); f.Place != c.place || f.PathSHA != want {
			t.Errorf("%s: place %q, path digest %q; want %q, %q", words, f.Place, f.PathSHA, c.place, want)
		}
		paths[f.PathSHA] = true
	}
	if len(paths) != len(lay) {
		t.Errorf("%d digests of %d files", len(paths), len(lay))
	}
	if s := skillNamed(t, w.collect(p, "ship"), "ship"); s.Place != lay["of the project"].place {
		t.Errorf("the picker: %q", s.Place)
	}
}

func TestFindSkillNames(t *testing.T) {
	w := newWorld(t)
	body := skillFile("ship", "Ship it.")
	w.write(shipAt(w.proj), body)
	w.write(filepath.Join(w.proj, ".claude", "skills", "a:b", "SKILL.md"), body)
	w.write(filepath.Join(w.proj, ".claude", "x", "SKILL.md"), body)
	w.write(filepath.Join(w.proj, ".claude", "skills", ".hidden", "SKILL.md"), body)
	w.write(filepath.Join(w.proj, ".claude", "skills", "SKILL.md"), body)
	for _, name := range []string{"a:b", "../x", "", ".", "..", ".hidden", "ship/", "x/../ship"} {
		if f, err := w.find(w.project(), name, WhoseProject, sha(body)); !errors.Is(err, ErrSkillNotWritable) || f != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// The skill is the project's or the person's: no other one is written.
func TestFindSkillWhose(t *testing.T) {
	w := newWorld(t)
	body := skillFile("ship", "Ship it.")
	w.write(shipAt(w.proj), body)
	for _, whose := range []string{"", WhoseLinked, WhoseLibrary, WhosePlugin, WhoseMissing, "Project"} {
		if f, err := w.find(w.project(), "ship", whose, sha(body)); !errors.Is(err, ErrSkillNotWritable) || f != nil {
			t.Errorf("%q: %v", whose, err)
		}
	}
}

// What could not be read says nothing of the skill: an error that is none of the
// three, and holds no path.
func TestFindSkillNotRead(t *testing.T) {
	body := skillFile("ship", "Ship it.")
	for _, c := range []struct {
		name string
		lay  func(t *testing.T, w *world, p *Project)
		is   error // nil: any that is none of the three
	}{
		{"the time ran out", func(_ *testing.T, w *world, _ *Project) { w.clock(1, time.Hour) }, errLate},
		{"the time ran out at a link to the project", func(_ *testing.T, w *world, p *Project) {
			p.Folder = filepath.Join(w.home, "short")
			w.link(w.proj, p.Folder)
			w.clock(2, time.Hour)
		}, errLate},
		{"no file left to open", failOpen(syscall.EMFILE), syscall.EMFILE},
		{"a failing disk", failOpen(syscall.EIO), syscall.EIO},
		{"a dead mount", failOpen(syscall.ENOTCONN), syscall.ENOTCONN},
		{"not allowed", failOpen(syscall.EACCES), syscall.EACCES},
		{"a folder on the way that may not be opened", func(t *testing.T, w *world, _ *Project) {
			locked(t, filepath.Join(w.data, "accounts", "work", "claude"), 0o000)
		}, syscall.EACCES},
		// The link is refused for its form, but where it leads is what tells whose
		// the project's skill is.
		{"an account links into a folder that may not be opened", func(t *testing.T, w *world, _ *Project) {
			kit := filepath.Join(w.home, "kit")
			w.link(filepath.Join(kit, "skills"), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
			locked(t, kit, 0o000)
		}, syscall.EACCES},
		// The person's own link to the project is judged with the records of the
		// boxes' work.
		{"the records of box work cannot be read", func(_ *testing.T, w *world, p *Project) {
			p.Folder = filepath.Join(w.home, "short")
			w.link(w.proj, p.Folder)
			w.write(filepath.Join(w.data, "clone-imports"), "")
		}, errUntold},
		{"the list of box folders cannot be read", func(_ *testing.T, w *world, _ *Project) {
			w.mkdir(filepath.Join(w.data, "clone-dirs"))
		}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.write(shipAt(w.proj), body)
			p := w.project()
			c.lay(t, w, &p)
			f, err := w.find(p, "ship", WhoseProject, sha(body))
			if f != nil || err == nil || c.is != nil && !errors.Is(err, c.is) || noneOfThree(err) != true {
				t.Fatalf("got %v (file %v)", err, f != nil)
			}
			if strings.Contains(err.Error(), w.root) {
				t.Errorf("the error holds a path: %v", err)
			}
		})
	}

	// What says that the name is another thing is the file's own state.
	for _, errno := range []syscall.Errno{syscall.ELOOP, syscall.ENOTDIR, syscall.ENXIO} {
		t.Run("another form: "+errno.Error(), func(t *testing.T) {
			w := newWorld(t)
			w.write(shipAt(w.proj), body)
			failOpen(errno)(t, w, nil)
			if _, err := w.find(w.project(), "ship", WhoseProject, sha(body)); !errors.Is(err, ErrSkillNotWritable) {
				t.Errorf("%v", err)
			}
		})
	}
}

// locked gives path the mode, until the test ends.
func locked(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root opens it all the same")
	}
	if err := errors.Join(os.MkdirAll(path, 0o755), os.Chmod(path, mode)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o755) })
}

// Whose a project's skill is, and whether there is a second copy, is told from
// the accounts too: without their list nothing is.
func TestFindSkillAccountsNotListed(t *testing.T) {
	body := skillFile("ship", "Ship it.")
	// moved puts path elsewhere and a link to it in its place.
	moved := func(w *world, path string) {
		away := filepath.Join(w.root, "away")
		if err := os.Rename(path, away); err != nil {
			w.t.Fatal(err)
		}
		w.link(away, path)
	}
	for _, c := range []struct {
		name string
		lay  func(t *testing.T, w *world, accounts string)
	}{
		{"not to be opened", func(t *testing.T, _ *world, accounts string) { locked(t, accounts, 0o000) }},
		{"listed but not looked into", func(t *testing.T, _ *world, accounts string) { locked(t, accounts, 0o400) }},
		{"a link", func(_ *testing.T, w *world, accounts string) { moved(w, accounts) }},
		{"an account that is a link", func(_ *testing.T, w *world, accounts string) { moved(w, filepath.Join(accounts, "work")) }},
		{"more than are listed", func(t *testing.T, w *world, accounts string) {
			was := maxAccountEntries
			t.Cleanup(func() { maxAccountEntries = was })
			maxAccountEntries = 1
			w.mkdir(filepath.Join(accounts, "second"))
		}},
	} {
		for _, asked := range []struct {
			whose string
			lay   func(w *world, p *Project, project, person string)
		}{
			// An account's own skill, as it was.
			{WhosePerson, func(w *world, _ *Project, _, _ string) {
				w.write(filepath.Join(w.data, "accounts", "work", "claude", "skills", "ship", "SKILL.md"), body)
			}},
			// The project's skill, which an account's skills are a link to.
			{WhoseProject, accountLinked(body)},
		} {
			t.Run(c.name+", "+asked.whose, func(t *testing.T) {
				w := newWorld(t)
				p := w.project()
				asked.lay(w, &p, shipAt(w.proj), shipAt(w.home))
				c.lay(t, w, filepath.Join(w.data, "accounts"))
				f, err := w.find(p, "ship", asked.whose, sha(body))
				if f != nil || err == nil || !noneOfThree(err) {
					t.Fatalf("got %v (file %v)", err, f != nil)
				}
				if strings.Contains(err.Error(), w.root) {
					t.Errorf("the error holds a path: %v", err)
				}
			})
		}
	}
}

// An editor saves by renaming a new file over the old one. That gives the file
// another number while it is looked for, and changes nothing of whose it is.
func TestFindSkillSavedMeanwhile(t *testing.T) {
	body := skillFile("ship", "Ship it.")
	linked := func(w *world, _ *Project, project, person string) {
		w.write(project, body)
		w.link(project, person)
	}
	for _, c := range []struct {
		name  string
		lay   func(w *world, p *Project, project, person string)
		at    int // the open of a skill's file before which it is saved
		whose string
		want  error
	}{
		{"the home as the project, at the first open", inHome(body), 1, WhoseProject, ErrSkillNotWritable},
		{"the home as the project, at the second open", inHome(body), 2, WhoseProject, ErrSkillNotWritable},
		{"the home as the project, the person's, at the first open", inHome(body), 1, WhosePerson, nil},
		{"the home as the project, the person's, at the second open", inHome(body), 2, WhosePerson, nil},
		{"the home's file is a link to the project's", linked, 1, WhoseProject, ErrSkillNotWritable},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			p := w.project()
			c.lay(w, &p, shipAt(w.proj), shipAt(w.home))
			saved := shipAt(p.Folder)
			was, opens := openSkillFile, 0
			t.Cleanup(func() { openSkillFile = was })
			openSkillFile = func(root *os.Root, name string, flag int, mode fs.FileMode) (*os.File, error) {
				if opens++; opens == c.at {
					if err := os.Rename(w.write(saved+".swp", body), saved); err != nil {
						t.Error(err)
					}
				}
				return was(root, name, flag, mode)
			}
			f, err := w.find(p, "ship", c.whose, sha(body))
			if opens < c.at || !errors.Is(err, c.want) || (err == nil) != (f != nil) {
				t.Errorf("got %v (file %v) after %d opens, want %v", err, f != nil, opens, c.want)
			}
		})
	}
}

// A look that failed is told apart from one that found a box's link.
func TestBoxTurnSaysWhenItCouldNotLook(t *testing.T) {
	w := newWorld(t)
	shut := filepath.Join(w.home, "shut")
	w.mkdir(filepath.Join(shut, "in"))
	locked(t, shut, 0o000)
	r, err := w.c.newReading(context.Background(), w.project())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path   string
		untold bool
	}{{filepath.Join(shut, "in"), true}, {filepath.Join(w.home, "gone", "in"), false}} {
		r.untold = false
		if _, ok := r.boxTurn(c.path, c.path); ok || r.untold != c.untold {
			t.Errorf("%s: ok %v, untold %v", filepath.Base(filepath.Dir(c.path)), ok, r.untold)
		}
	}
}

func noneOfThree(err error) bool {
	return !errors.Is(err, ErrSkillChanged) && !errors.Is(err, ErrSkillTwice) && !errors.Is(err, ErrSkillNotWritable)
}

// failOpen makes every open of a skill's file fail with errno, until the test ends.
func failOpen(errno syscall.Errno) func(t *testing.T, w *world, p *Project) {
	return func(t *testing.T, w *world, _ *Project) {
		was := openSkillFile
		t.Cleanup(func() { openSkillFile = was })
		openSkillFile = func(*os.Root, string, int, fs.FileMode) (*os.File, error) {
			return nil, &fs.PathError{Op: "openat", Path: filepath.Join(w.root, "SKILL.md"), Err: errno}
		}
	}
}

// A box in the folder above the project's can put a link where the project is,
// after it was judged and before it is opened, and take it away again.
func TestFindSkillBaseSwapped(t *testing.T) {
	for _, back := range []bool{true, false} {
		t.Run(fmt.Sprintf("put back %v", back), func(t *testing.T) {
			w := newWorld(t)
			body := skillFile("ship", "Ship it.")
			mono, away := filepath.Join(w.home, "mono"), filepath.Join(w.home, "elsewhere")
			svc := filepath.Join(mono, "svc")
			w.boxedIn(mono)
			w.write(shipAt(svc), body)
			w.write(shipAt(away), body)
			p := w.project()
			p.Folder = svc
			was, swaps := openBase, 0
			t.Cleanup(func() { openBase = was })
			openBase = func(name string) (*os.Root, error) {
				if swaps > 0 || !strings.HasPrefix(name, svc+"/") {
					return was(name)
				}
				swaps++
				if err := os.Rename(svc, svc+".kept"); err != nil {
					t.Error(err)
				}
				w.link(away, svc)
				dir, err := was(name)
				if back {
					if err := errors.Join(os.Remove(svc), os.Rename(svc+".kept", svc)); err != nil {
						t.Error(err)
					}
				}
				return dir, err
			}
			f, err := w.find(p, "ship", WhoseProject, sha(body))
			if swaps != 1 || !errors.Is(err, ErrSkillNotWritable) || f != nil {
				t.Fatalf("got %v (file %v), %d swaps", err, f != nil, swaps)
			}
		})
	}
}

// No digest, or an empty one, is the digest of no file.
func TestFindSkillAcceptsNothingUnasked(t *testing.T) {
	w := newWorld(t)
	w.write(shipAt(w.proj), skillFile("ship", "Ship it."))
	w.write(shipAt(w.home), "")
	for _, accept := range [][]string{nil, {}, {""}} {
		if f, err := w.find(w.project(), "ship", WhoseProject, accept...); !errors.Is(err, ErrSkillChanged) || f != nil {
			t.Errorf("%q: %v", accept, err)
		}
	}
}

func TestFindSkillStopped(t *testing.T) {
	w := newWorld(t)
	body := skillFile("ship", "Ship it.")
	w.write(shipAt(w.proj), body)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if f, err := w.c.FindSkill(ctx, w.project(), "ship", WhoseProject, []string{sha(body)}); !errors.Is(err, context.Canceled) || f != nil {
		t.Errorf("%v", err)
	}
}

// A disk that folds case (macOS) gives an agent a Skill.md when it asks for
// SKILL.md, so that file is found; any other disk does not.
func TestFindSkillSpelledOtherwise(t *testing.T) {
	w := newWorld(t)
	body := skillFile("ship", "Ship it.")
	w.write(filepath.Join(w.proj, ".claude", "skills", "ship", "Skill.md"), body)
	f, err := w.find(w.project(), "ship", WhoseProject, sha(body))
	if _, folds := os.Stat(shipAt(w.proj)); folds == nil {
		if err != nil || f.Text != body {
			t.Errorf("on a disk that folds case: %v", err)
		}
	} else if !errors.Is(err, ErrSkillChanged) {
		t.Errorf("on a disk that does not: %v", err)
	}
}

// Collect gives the digest of the bytes of the file, of the same read as Text,
// and none without Text.
func TestSkillFileSHA(t *testing.T) {
	w := newWorld(t)
	raw := "\ufeff" + strings.ReplaceAll(skillFile("ship", "Ship it."), "\n", "\r\n")
	w.write(shipAt(w.proj), raw)
	token := "gh" + "p_" + strings.Repeat("a1B2c3", 6)
	w.write(filepath.Join(w.home, ".claude", "skills", "leaks", "SKILL.md"), skillFile("leaks", "Use "+token+" here."))
	in := w.collect(w.project(), "ship", "leaks", "gone")
	if s := skillNamed(t, in, "ship"); s.Text != skillFile("ship", "Ship it.") || s.FileSHA != sha(raw) {
		t.Errorf("ship: %+v, want the sha %s", s, sha(raw))
	}
	for _, name := range []string{"leaks", "gone"} {
		if s := skillNamed(t, in, name); s.Text != "" || s.FileSHA != "" {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
