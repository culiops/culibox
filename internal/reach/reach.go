// Package reach names what a start of an agent can reach, one item per thing
// with a digest of its definition, so two starts can be compared and the
// difference said in words. It is pure: internal/session fills it
// (launchFacts). An item holds a name and a digest, never a value.
package reach

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strings"
	"unicode"
)

// The kinds of an Item, as they are written in a record.
const (
	AWS      = "aws"      // an AWS connection
	GitHub   = "github"   // the GitHub binding
	Token    = "token"    // a token entry
	Secret   = "secret"   // a secret, by name
	Env      = "env"      // the project's variables together
	Web      = "web"      // the websites a box reaches
	Folder   = "folder"   // a folder of this machine a box reads
	Copy     = "copy"     // the private copy a box works in
	Library  = "library"  // a Library entry
	Personal = "personal" // the user's own settings
	Program  = "program"  // what the project starts
	Option   = "option"   // a launch option that is on
)

// Account is the Name of the Personal item of a Host run. In a box it has none:
// there the settings go into the box, on Host into the account's own.
const Account = "account"

// Item is one thing a start can reach. Write is the wide form of it: a
// connection that can write, and for Web a box that reaches every website. Own
// is this machine's own login in place of an AWS or GitHub binding.
//
// Label is what a sentence calls it when that is not Name. It says nothing about
// which item it is, so two items that differ only there are the same.
type Item struct {
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Label  string `json:"label,omitempty"`
	Write  bool   `json:"write,omitempty"`
	Own    bool   `json:"own,omitempty"`
	Digest string `json:"digest"` // 12 hex, see Digest
}

// Set is the reach of a start, sorted by kind and name, one item for each. Build
// it with Of.
type Set []Item

// Of sorts items into a Set. Items of one kind and name become one that stands
// for all of them: it changes when any of them does. items is not changed.
func Of(items []Item) Set {
	s := slices.Clone(items)
	slices.SortFunc(s, func(a, b Item) int {
		if c := a.compare(b); c != 0 {
			return c
		}
		return strings.Compare(a.Digest, b.Digest)
	})
	var out Set
	for i := 0; i < len(s); {
		one, digests := s[i], []string{s[i].Digest}
		for i++; i < len(s) && s[i].compare(one) == 0; i++ {
			one.Write = one.Write || s[i].Write
			one.Own = one.Own || s[i].Own
			if s[i].Digest != digests[len(digests)-1] {
				digests = append(digests, s[i].Digest)
			}
		}
		if len(digests) > 1 {
			one.Digest = Digest(digests...)
		}
		out = append(out, one)
	}
	return out
}

func (i Item) compare(o Item) int {
	if c := strings.Compare(i.Kind, o.Kind); c != 0 {
		return c
	}
	return strings.Compare(i.Name, o.Name)
}

// same reports whether i and o are one thing, reached in one way.
func (i Item) same(o Item) bool {
	i.Label, o.Label = "", ""
	return i == o
}

// Digest is 12 hex over parts. Each part goes in with its length, so no two
// lists of parts are read as one.
func Digest(parts ...string) string {
	h := sha256.New()
	var n [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// Equal reports whether both are the same reach, whatever the order.
func (s Set) Equal(o Set) bool { return slices.EqualFunc(Of(s), Of(o), Item.same) }

// How serious a change is: the order Diff says them in.
const (
	gainedWrite = iota
	addedWrite
	added
	changed
	removed
)

// Diff is one sentence for each item that differs, the most serious first:
// gained write, added, changed, removed. It is nil exactly when the two are
// Equal.
func Diff(was, now Set) []string {
	more, gone := Changes(was, now)
	return append(more, gone...)
}

// Changes is Diff in two parts: what is new or another one, and what is gone.
func Changes(was, now Set) (more, gone []string) {
	was, now = Of(was), Of(now)
	type line struct {
		how  int
		text string
	}
	var lines []line
	add := func(how int, i Item) { lines = append(lines, line{how, i.sentence(how)}) }
	for len(was) > 0 || len(now) > 0 {
		c := 0
		switch {
		case len(was) == 0:
			c = 1
		case len(now) == 0:
			c = -1
		default:
			c = was[0].compare(now[0])
		}
		switch {
		case c < 0:
			add(removed, was[0])
			was = was[1:]
		case c > 0:
			if now[0].Write {
				add(addedWrite, now[0])
			} else {
				add(added, now[0])
			}
			now = now[1:]
		default:
			switch {
			case now[0].same(was[0]):
			case now[0].Write && !was[0].Write:
				add(gainedWrite, now[0])
			case was[0].Own && !now[0].Own:
				lines = append(lines, line{changed, was[0].sentence(removed)})
			default:
				add(changed, now[0])
			}
			was, now = was[1:], now[1:]
		}
	}
	slices.SortStableFunc(lines, func(a, b line) int { return a.how - b.how })
	for _, l := range lines {
		if l.how == removed {
			gone = append(gone, l.text)
		} else {
			more = append(more, l.text)
		}
	}
	return more, gone
}

// Clean makes a name safe to show in one line of text. A name can come from a
// config file or a record, and a control, bidi or other invisible character in
// it could hide or reorder what the sentence around it says.
func Clean(name string) string {
	s := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, name)), " ")
	if s == "" && name != "" {
		return "(no readable name)"
	}
	return s
}

// sentence says what happened to i. A kind this build does not know (a record of
// a newer CuliBox) still gets one.
func (i Item) sentence(how int) string {
	name := Clean(i.Name)
	if i.Label != "" {
		name = Clean(i.Label)
	}
	if i.Own {
		what := Clean(i.Kind)
		switch i.Kind {
		case AWS:
			what = "AWS"
		case GitHub:
			what = "GitHub"
		}
		if how == removed {
			return what + " no longer uses this machine's login"
		}
		return what + " now uses this machine's login"
	}
	thing := Clean(i.Kind) + " " + name
	switch i.Kind {
	case Env:
		return "The project's variables changed"
	case Program:
		return "The project starts another program"
	case Web:
		if how == gainedWrite || how == addedWrite {
			return "Websites: now open to all"
		}
		return "Websites changed"
	case Personal:
		if i.Name == Account {
			switch how {
			case changed, gainedWrite:
				return "Your own settings in this account's sessions changed"
			case removed:
				return "Your own settings no longer go into this account's sessions"
			}
			return "Your own settings now go into this account's sessions"
		}
		switch how {
		case changed, gainedWrite:
			return "What goes into the box of your own settings changed"
		case removed:
			return "Your own settings no longer go into the box"
		}
		return "Your own settings now go into the box"
	case Option:
		switch how {
		case changed, gainedWrite:
			return name + " changed"
		case removed:
			return name + " is now off"
		}
		return name + " is now on"
	case Copy:
		if how == changed || how == gainedWrite {
			return "The private copy's settings changed"
		}
		thing = "The private copy"
	case GitHub:
		if how == gainedWrite {
			return "GitHub can now write"
		}
		thing = "GitHub access"
	case AWS:
		thing = "An AWS connection"
		if name != "" {
			thing = "AWS connection " + name
		}
	case Token:
		thing = "Token " + name
	case Secret:
		thing = "Secret " + name
	case Folder:
		thing = "Shared folder " + name
	case Library:
		thing = "Library " + name
	}
	switch how {
	case gainedWrite:
		return thing + " can now write"
	case changed:
		return thing + " changed"
	case removed:
		return thing + " was removed"
	}
	return thing + " was added"
}
