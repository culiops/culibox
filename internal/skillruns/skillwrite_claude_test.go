package skillruns

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// shipAt is the SKILL.md of the skill "ship" under a project's folder or a home.
func shipAt(base string) string { return filepath.Join(base, ".claude", "skills", "ship", "SKILL.md") }

// find is FindSkill, within a time no pipe would give.
func (w *world) find(p Project, name string, accept ...string) (*SkillFile, error) {
	w.t.Helper()
	type found struct {
		f   *SkillFile
		err error
	}
	done := make(chan found, 1)
	go func() {
		f, err := w.c.FindSkill(context.Background(), p, name, accept)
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
		want  error
		place string
	}{
		{name: "project skill", place: mine, lay: func(w *world, _ *Project, project, _ string) { w.write(project, body) }},
		{name: "person skill", place: own, lay: func(w *world, _ *Project, _, person string) { w.write(person, body) }},
		{name: "account skill", place: "skills/ship", lay: func(w *world, _ *Project, _, _ string) {
			w.write(filepath.Join(w.data, "accounts", "work", "claude", "skills", "ship", "SKILL.md"), body)
		}},
		{name: "no project folder", place: own, lay: func(w *world, p *Project, _, person string) {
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
		{name: "the same bytes in the home and an account", want: ErrSkillTwice, lay: func(w *world, _ *Project, _, person string) {
			w.write(person, body)
			w.write(filepath.Join(w.data, "accounts", "work", "claude", "skills", "ship", "SKILL.md"), body)
		}},
		{name: "one folder by two names", place: own, lay: func(w *world, p *Project, _, person string) {
			p.Folder = w.home
			w.write(person, body)
		}},
		{name: "other bytes in the project, ours in the home", place: own, lay: func(w *world, _ *Project, project, person string) {
			w.write(project, other)
			w.write(person, body)
		}},
		{name: "a refused one in the project, ours in the home", place: own, lay: func(w *world, _ *Project, project, person string) {
			away := filepath.Join(w.home, "kit", "ship")
			w.write(filepath.Join(away, "SKILL.md"), body)
			w.link(away, filepath.Dir(project))
			w.write(person, body)
		}},
		{name: "a refused one in the home, ours in the project", place: mine, lay: func(w *world, _ *Project, project, person string) {
			w.write(project, body)
			w.write(person, "\ufeff"+body)
		}},
		// An account that takes over the home's skills has a link to them.
		{name: "an account linked to the home", place: own, lay: func(w *world, _ *Project, _, person string) {
			w.write(person, body)
			w.link(filepath.Join(w.home, ".claude", "skills"), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
		}},
		{name: "an account linked to the home, edited there", want: ErrSkillChanged, lay: func(w *world, _ *Project, _, person string) {
			w.write(person, other)
			w.link(filepath.Join(w.home, ".claude", "skills"), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
		}},
		{name: "an account linked elsewhere", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, _, person string) {
			w.write(person, other)
			w.write(filepath.Join(w.home, "kit", "ship", "SKILL.md"), body)
			w.link(filepath.Join(w.home, "kit"), filepath.Join(w.data, "accounts", "work", "claude", "skills"))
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
		{name: "what a box can write is not known", want: ErrSkillNotWritable, lay: func(w *world, _ *Project, project, _ string) {
			w.write(project, body)
			w.mkdir(filepath.Join(w.data, "clone-dirs"))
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
			f, err := w.find(p, "ship", sha("not this"), sha(text))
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

func TestFindSkillNames(t *testing.T) {
	w := newWorld(t)
	body := skillFile("ship", "Ship it.")
	w.write(shipAt(w.proj), body)
	w.write(filepath.Join(w.proj, ".claude", "skills", "a:b", "SKILL.md"), body)
	w.write(filepath.Join(w.proj, ".claude", "x", "SKILL.md"), body)
	w.write(filepath.Join(w.proj, ".claude", "skills", ".hidden", "SKILL.md"), body)
	w.write(filepath.Join(w.proj, ".claude", "skills", "SKILL.md"), body)
	for _, name := range []string{"a:b", "../x", "", ".", "..", ".hidden", "ship/", "x/../ship"} {
		if f, err := w.find(w.project(), name, sha(body)); !errors.Is(err, ErrSkillNotWritable) || f != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// No digest, or an empty one, is the digest of no file.
func TestFindSkillAcceptsNothingUnasked(t *testing.T) {
	w := newWorld(t)
	w.write(shipAt(w.proj), skillFile("ship", "Ship it."))
	w.write(shipAt(w.home), "")
	for _, accept := range [][]string{nil, {}, {""}} {
		if f, err := w.find(w.project(), "ship", accept...); !errors.Is(err, ErrSkillChanged) || f != nil {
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
	if f, err := w.c.FindSkill(ctx, w.project(), "ship", []string{sha(body)}); !errors.Is(err, context.Canceled) || f != nil {
		t.Errorf("%v", err)
	}
}

// A disk that folds case (macOS) gives an agent a Skill.md when it asks for
// SKILL.md, so that file is found; any other disk does not.
func TestFindSkillSpelledOtherwise(t *testing.T) {
	w := newWorld(t)
	body := skillFile("ship", "Ship it.")
	w.write(filepath.Join(w.proj, ".claude", "skills", "ship", "Skill.md"), body)
	f, err := w.find(w.project(), "ship", sha(body))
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
