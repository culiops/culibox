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

// Item is one thing a start can reach. Write is the wide form of it: a
// connection that can write, and for Web a box that reaches every website.
type Item struct {
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Write  bool   `json:"write,omitempty"`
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
func (s Set) Equal(o Set) bool { return slices.Equal(Of(s), Of(o)) }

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
			if now[0].Write && !was[0].Write {
				add(gainedWrite, now[0])
			} else if now[0] != was[0] {
				add(changed, now[0])
			}
			was, now = was[1:], now[1:]
		}
	}
	slices.SortStableFunc(lines, func(a, b line) int { return a.how - b.how })
	var out []string
	for _, l := range lines {
		out = append(out, l.text)
	}
	return out
}

// sentence says what happened to i. A kind this build does not know (a record of
// a newer CuliBox) still gets one.
func (i Item) sentence(how int) string {
	thing := i.Kind + " " + i.Name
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
			return i.Name + " changed"
		case removed:
			return i.Name + " is now off"
		}
		return i.Name + " is now on"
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
		thing = "AWS connection " + i.Name
	case Token:
		thing = "Token " + i.Name
	case Secret:
		thing = "Secret " + i.Name
	case Folder:
		thing = "Shared folder " + i.Name
	case Library:
		thing = "Library " + i.Name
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
