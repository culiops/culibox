package session

import (
	"path"
	"strings"
	"unicode"
)

// maxPageName is the longest name of a page List hands out, in bytes: the resolver
// (web.maxResolveToken) takes no longer one.
const maxPageName = 512

// lastPageOf is the page an agent shows at the end of its turn: text is its last
// message, written the .html files it wrote in the turn, oldest first. It is the
// last file text names that is also one of written, else the last file text names,
// else the last of written; "" when there is none. A name is the agent's own words:
// nobody looked whether the file exists, or where it is. So when it is one that text
// names and the agent did not write, spare is the last of written, to try next.
func lastPageOf(text string, written []string) (page, spare string) {
	named := pagesIn(text)
	for i := len(named) - 1; i >= 0; i-- {
		for j := len(written) - 1; j >= 0; j-- {
			if isPageName(written[j]) && samePage(written[j], named[i]) {
				return written[j], ""
			}
		}
	}
	last := ""
	for i := len(written) - 1; i >= 0 && last == ""; i-- {
		if isPageName(written[i]) {
			last = written[i]
		}
	}
	if len(named) > 0 {
		return named[len(named)-1], last
	}
	return last, ""
}

// samePage reports whether name, as a message has it, can be the file at written.
func samePage(written, name string) bool {
	name = path.Clean(name)
	return written == name || strings.HasSuffix(written, "/"+strings.TrimLeft(name, "/"))
}

// pagesIn is the .html and .htm files text names, in its order. An address of the
// web is not a file; one of a file is.
func pagesIn(text string) []string {
	var out []string
	for _, tok := range strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("\"'`<>()[]{}|*,;", r)
	}) {
		tok = strings.TrimPrefix(tok, "file://")
		if strings.Contains(tok, "://") {
			continue
		}
		if i := strings.IndexAny(tok, "#?"); i >= 0 {
			tok = tok[:i]
		}
		if i := strings.LastIndexByte(tok, ':'); i > 0 && strings.Trim(tok[i+1:], "0123456789") == "" {
			tok = tok[:i] // a line
		}
		tok = strings.TrimRight(tok, ".:!_")
		if isPageName(tok) {
			out = append(out, tok)
		}
	}
	return out
}

// isPageName reports whether p can be handed out as the name of a page.
func isPageName(p string) bool {
	if len(p) > maxPageName {
		return false
	}
	ext := path.Ext(p)
	if l := strings.ToLower(ext); l != ".html" && l != ".htm" || path.Base(p) == ext {
		return false
	}
	return strings.IndexFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}
