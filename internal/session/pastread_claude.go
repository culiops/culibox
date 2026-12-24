package session

// What the list of past sessions shows about one conversation, read from its
// transcript. The file is written by an untrusted agent: reads are bounded, no
// link is followed, and every string returned is cleaned and masked. Nothing
// here chooses a path or how anything starts.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/mask"
)

const (
	pastHeadMax, pastTailMax = 1 << 20, 256 << 10
	pastLineMax              = 200      // runes of a one-line field
	pastFullMax              = 64 << 10 // bytes of FirstFull
	pastHeadTextMax          = 2 << 10  // bytes of Head; the list keeps up to pastTextsMax of them
	pastCwdMax               = 4096
	// pastRawMax is how much of a one-line field is cleaned and masked, and how
	// far past pastFullMax the full text is.
	pastRawMax = 8 << 10
)

// pastNoBranch is what Claude Code writes as the branch of a folder that is no git
// repository, or that is on no branch.
const pastNoBranch = "HEAD"

var (
	errNotThisConversation = errors.New("the file holds no record of this conversation")
	errPastUnreadable      = errors.New("the transcript cannot be read as a regular file")
)

// pastText is what the list shows. Head is the start of FirstFull, for a search.
// Branch is empty for a folder that was on none at the end. Last may be zero and Model empty when the
// last record is larger than the tail that is read. Started and Last are from
// the records, clamped to now: of a box's file they are the box's claims.
type pastText struct {
	Title, First, Head, FirstFull, Branch, Model, Cwd string
	Started, Last                                     time.Time
}

// pastRec is a transcript record as the list reads it: the timeline's, plus the
// fields only the list needs.
type pastRec struct {
	tlRec
	Type             string `json:"type"`
	SessionID        string `json:"sessionId"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	Cwd              string `json:"cwd"`
	GitBranch        string `json:"gitBranch"`
	AITitle          string `json:"aiTitle"`
	CustomTitle      string `json:"customTitle"` // the person's /rename
	Message          struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Model   string          `json:"model"`
	} `json:"message"`
}

// pastBlock is all the list reads of a content block; a tool's input and result
// are never decoded.
type pastBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// pastSkipPrefixes mark user text that nobody typed, beyond the timeline's.
var pastSkipPrefixes = []string{
	"<bash-input>", "<bash-stdout>", "<bash-stderr>",
	"<ide_opened_file>", "<ide_selection>", "[Request interrupted by user",
}

// pastEscapeRe matches the terminal escape sequences text really holds: CSI and
// OSC in their 7 and 8 bit forms, and a few short ones. The final bytes are
// listed, and none of them can start a secret the mask knows (A, F, I, a, g,
// s): taking the first letter of a key would leave the rest unmasked.
var pastEscapeRe = regexp.MustCompile(`(?:\x1b\[|\x{9b})[0-?]*[@B-EGHJ-MPSTXZ\x60dfhlmnr~]` +
	`|(?:\x1b\]|\x{9d})[^\x07\x1b\x{9c}\n]*(?:\x07|\x1b\\|\x{9c})?` +
	`|\x1b(?:[()][0B]|[78=>cDEHM])`)

// readPast reads conversation id from rel under root. box says a box wrote the
// file: its folder is then never returned. A file that is not there is an error
// matching fs.ErrNotExist; any other error that is not errNotThisConversation
// means the file could not be read, not that it is gone. A caller must test
// for fs.ErrNotExist first: that error matches errPastUnreadable too.
func readPast(root *os.Root, rel, id string, box bool) (pastText, error) {
	f, fi, ok := boxread.OpenIn(root, filepath.ToSlash(rel))
	if !ok {
		return pastText{}, pastRefused(root, rel)
	}
	defer f.Close()
	return readPastFrom(f, fi.Size(), id, box)
}

// pastRefused says why rel was not opened. It walks rel one name at a time:
// behind a link nothing is called missing, wherever the link points.
func pastRefused(root *os.Root, rel string) error {
	names := strings.Split(filepath.ToSlash(rel), "/")
	for i := range names {
		fi, err := root.Lstat(strings.Join(names[:i+1], "/"))
		if err != nil {
			return fmt.Errorf("%w: %w", errPastUnreadable, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			break
		}
	}
	return errPastUnreadable
}

// readPastFrom reads at most the first pastHeadMax and the last pastTailMax
// bytes of the size bytes in r.
func readPastFrom(r io.ReaderAt, size int64, id string, box bool) (pastText, error) {
	if id == "" {
		return pastText{}, errNotThisConversation
	}
	p := pastParse{id: id, now: time.Now()}
	if size <= pastHeadMax+pastTailMax {
		all, err := pastChunk(r, 0, size)
		if err != nil {
			return pastText{}, err
		}
		p.scan(all, true, true)
	} else {
		head, err := pastChunk(r, 0, pastHeadMax)
		if err != nil {
			return pastText{}, err
		}
		tail, err := pastChunk(r, size-pastTailMax, pastTailMax)
		if err != nil {
			return pastText{}, err
		}
		// Each cut leaves a part of a line, which is dropped.
		p.scan(head[:bytes.LastIndexByte(head, '\n')+1], true, false)
		_, tail, _ = bytes.Cut(tail, []byte{'\n'})
		p.scan(tail, false, true)
	}
	if !p.matched {
		return pastText{}, errNotThisConversation
	}
	out := p.out
	title := p.custom
	if title == "" {
		title = p.title
	}
	first := ""
	for _, ln := range strings.Split(p.first, "\n") {
		if first = pastOneLine(ln); first != "" {
			break
		}
	}
	cwd := ""
	if !box {
		cwd = pastCwd(p.cwd)
	}
	// Cloned: a short result must not keep the line it was cut from alive.
	out.Title = strings.Clone(title)
	out.First = strings.Clone(first)
	out.Head = strings.Clone(pastCut(p.first, pastHeadTextMax))
	out.FirstFull = strings.Clone(pastCut(p.first, pastFullMax))
	if p.branch != pastNoBranch {
		out.Branch = strings.Clone(pastOneLine(p.branch))
	}
	out.Model = strings.Clone(pastOneLine(p.model))
	out.Cwd = strings.Clone(cwd)
	return out, nil
}

func pastChunk(r io.ReaderAt, off, n int64) ([]byte, error) {
	b := make([]byte, n)
	got, err := r.ReadAt(b, off)
	if err != nil && !errors.Is(err, io.EOF) { // EOF: the file shrank
		return nil, err
	}
	return b[:got], nil
}

// pastParse gathers the raw fields; readPastFrom cleans the ones it keeps.
type pastParse struct {
	id      string
	now     time.Time
	matched bool
	decoded int // records
	// first and the titles are already cleaned and masked, so that a blank one
	// does not replace a good one; branch, model and cwd are raw.
	custom, title, first, branch, model, cwd string
	out                                      pastText
}

// scan applies the lines of one chunk. head: the chunk starts the file; tail:
// it ends it. A small file is both. Decoding is what a look costs, so a record is
// only decoded where it can still say something: from the start until the first
// message is known, from the end until the last branch and model are, and the
// titles.
func (p *pastParse) scan(data []byte, head, tail bool) {
	for rest := data; len(rest) > 0; {
		var line []byte
		line, rest, _ = bytes.Cut(rest, []byte{'\n'})
		start := head && (p.out.Started.IsZero() || p.cwd == "" || p.first == "")
		if !start && !bytes.Contains(line, []byte(`-title"`)) {
			continue
		}
		rec, at, ok := p.record(line)
		if !ok {
			continue
		}
		switch rec.Type {
		case "ai-title":
			if t := pastOneLine(rec.AITitle); t != "" {
				p.title = t
			}
		case "custom-title":
			if t := pastOneLine(rec.CustomTitle); t != "" {
				p.custom = t
			}
		}
		if !start {
			continue
		}
		if p.out.Started.IsZero() {
			p.out.Started = at
		}
		if p.cwd == "" {
			p.cwd = rec.Cwd
		}
		if p.first == "" && rec.Type == "user" && !rec.IsMeta && !rec.IsSidechain && !rec.IsCompactSummary {
			p.first = pastUserText(rec.Message.Content)
		}
	}
	for rest := data; tail && len(rest) > 0 && (p.out.Last.IsZero() || p.branch == "" || p.model == ""); {
		cut := bytes.LastIndexByte(rest, '\n')
		line := rest[cut+1:]
		rest = rest[:max(cut, 0)]
		rec, at, ok := p.record(line)
		if !ok || rec.IsSidechain {
			continue
		}
		if at.After(p.out.Last) {
			p.out.Last = at
		}
		if p.branch == "" {
			p.branch = rec.GitBranch
		}
		if m := rec.Message.Model; p.model == "" && rec.Type == "assistant" && m != "<synthetic>" {
			p.model = m
		}
	}
}

// record is line when it is a record of this conversation, with its time, which is
// never after now.
func (p *pastParse) record(line []byte) (rec pastRec, at time.Time, ok bool) {
	if !bytes.Contains(line, []byte(p.id)) {
		return rec, at, false // spares decoding what cannot be this conversation's
	}
	p.decoded++
	if json.Unmarshal(line, &rec) != nil || rec.SessionID != p.id {
		return rec, at, false
	}
	p.matched = true
	if t, err := time.Parse(time.RFC3339, rec.Timestamp); err == nil {
		at = t
		if at.After(p.now) {
			at = p.now
		}
	}
	return rec, at, true
}

// pastUserText is what a person wrote in a user record, cleaned and masked: a
// bare string or the text blocks, without Claude Code's wrappers. Of a slash
// command it is the words after the command. A tool result is "".
func pastUserText(raw json.RawMessage) string {
	var parts []string
	var s string
	if json.Unmarshal(raw, &s) == nil {
		parts = []string{s}
	} else {
		var bs []pastBlock
		if json.Unmarshal(raw, &bs) != nil {
			return ""
		}
		for _, b := range bs {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
	}
	var kept []string
	for _, t := range parts {
		if t = pastTyped(strings.TrimSpace(t)); t != "" {
			kept = append(kept, t)
		}
	}
	text := pastBound(strings.Join(kept, "\n"), pastFullMax+pastRawMax)
	// A lone CR ends a line too: removing it would join a key to the word before.
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			return ' '
		}
		return r
	}, pastStrip(text))
	return mask.Display(strings.TrimSpace(text))
}

// pastTyped is the part of one text a person typed, or "".
func pastTyped(t string) string {
	for _, pre := range tlSkipPrefixes {
		if !strings.HasPrefix(t, pre) {
			continue
		}
		if !strings.HasPrefix(t, "<command-") {
			return ""
		}
		_, args, ok := strings.Cut(t, "<command-args>")
		end := strings.LastIndex(args, "</command-args>")
		if !ok || end < 0 {
			return ""
		}
		return strings.TrimSpace(args[:end])
	}
	for _, pre := range pastSkipPrefixes {
		if strings.HasPrefix(t, pre) {
			return ""
		}
	}
	return t
}

// pastBound cuts raw text to at most n bytes before it is cleaned and masked,
// back to the last white space: the mask would not know half a key.
func pastBound(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = pastCut(s, n)
	return s[:max(strings.LastIndexFunc(s, unicode.IsSpace), 0)]
}

// pastStrip removes what a reader cannot see and what would split a key for the
// mask: escape sequences, variation selectors and the blank-looking characters.
func pastStrip(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Variation_Selector, r) || r == 0x034f || r == 0x2800 || r == 0x3164 {
			return -1
		}
		return r
	}, pastEscapeRe.ReplaceAllString(s, ""))
}

// pastOneLine makes s one masked printable line of at most pastLineMax runes,
// "" when nothing in it can be seen. Cleaning runs first, so the mask sees what
// is shown.
func pastOneLine(s string) string {
	s = mask.Display(cleanArg(pastStrip(pastBound(s, pastRawMax))))
	if utf8.RuneCountInString(s) <= pastLineMax {
		return s
	}
	return string([]rune(s)[:pastLineMax-1]) + "…"
}

// pastCut cuts s to at most n bytes at a rune boundary.
func pastCut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// pastCwd is s when it is a clean absolute path that would be shown unchanged,
// else "": a folder is offered whole or not at all.
func pastCwd(s string) string {
	if len(s) > pastCwdMax || !filepath.IsAbs(s) || filepath.Clean(s) != s || mask.Display(s) != s || pastStrip(s) != s ||
		strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }) {
		return ""
	}
	return s
}
