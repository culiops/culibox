package web

import (
	"strings"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/library"
)

// libraryUpdateDetail is the audit detail of an update or a go back (Words
// W39): "<source> @ <from> to <to>", each version as the short commit and,
// when it has one, " (<tag>)", the shape libraryAuditSource writes for one
// version. The store passes the entry as it is after the switch, with the
// version left as Previous (for a go back too, R37); with no Previous the
// commit gone back from names <from>. The source is cut to fit 200 bytes,
// never the versions.
func libraryUpdateDetail(e library.Entry) string {
	src := strings.TrimPrefix(e.Source.Repo, "https://")
	if e.Source.Path != "" {
		src += " " + e.Source.Path
	}
	var from string
	switch {
	case e.Previous != nil:
		from = libraryVersionShort(*e.Previous)
	case e.Update != nil:
		from = libraryVersionShort(library.Version{Commit: e.Update.WentBackFrom})
	}
	tail := " @ " + from + " to " + libraryVersionShort(e.Version)
	room := max(libraryMaxDetail-len(tail), 0)
	if len(src) > room {
		src = src[:room]
		for !utf8.ValidString(src) {
			src = src[:len(src)-1]
		}
	}
	return src + tail
}

// libraryVersionShort is a version as an audit row names it: the short
// commit and, when it has one, " (<tag>)".
func libraryVersionShort(v library.Version) string {
	s := v.Commit[:min(len(v.Commit), 7)]
	if v.Tag != "" {
		s += " (" + v.Tag + ")"
	}
	return s
}
