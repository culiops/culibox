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
	pastCwdMax               = 4096
)

var (
	errNotThisConversation = errors.New("the file holds no record of this conversation")
	errPastUnreadable      = errors.New("the transcript cannot be read as a regular file")
)

type pastText struct {
	Title, First, FirstFull, Branch, Model, Cwd string
	Started, Last                               time.Time // from the records, clamped to now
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
	Message          struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Model   string          `json:"model"`
	} `json:"message"`
}

// readPast reads conversation id from rel under root. box says a box wrote the
// file: its folder is then never returned. A file that is not there is an error
// matching fs.ErrNotExist; any other error that is not errNotThisConversation
// means the file could not be read, not that it is gone.
func readPast(root *os.Root, rel, id string, box bool) (pastText, error) {
	f, fi, ok := boxread.OpenIn(root, filepath.ToSlash(rel))
	if !ok {
		if _, err := root.Lstat(rel); err != nil {
			return pastText{}, fmt.Errorf("%w: %w", errPastUnreadable, err)
		}
		return pastText{}, errPastUnreadable
	}
	defer f.Close()
	return readPastFrom(f, fi.Size(), id, box)
}

// readPastFrom reads at most the first pastHeadMax and the last pastTailMax
// bytes of the size bytes in r.
func readPastFrom(r io.ReaderAt, size int64, id string, box bool) (pastText, error) {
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
	out.Title = pastOneLine(p.title)
	out.Branch = pastOneLine(p.branch)
	out.Model = pastOneLine(p.model)
	for _, ln := range strings.Split(p.first, "\n") {
		if out.First = pastOneLine(ln); out.First != "" {
			break
		}
	}
	out.FirstFull = pastCut(p.first, pastFullMax)
	if !box {
		out.Cwd = pastCwd(p.cwd)
	}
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
	// first is already cleaned and masked; title, branch, model and cwd are raw.
	title, first, branch, model, cwd string
	out                              pastText
}

// scan applies the lines of one chunk. head: the chunk starts the file; tail:
// it ends it. A small file is both.
func (p *pastParse) scan(data []byte, head, tail bool) {
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		var rec pastRec
		if json.Unmarshal(line, &rec) != nil || rec.SessionID != p.id {
			continue
		}
		p.matched = true
		if rec.Type == "ai-title" && rec.AITitle != "" {
			p.title = rec.AITitle
		}
		at, err := time.Parse(time.RFC3339, rec.Timestamp)
		if err != nil {
			at = time.Time{}
		} else if at.After(p.now) {
			at = p.now
		}
		if head {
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
		if tail && !rec.IsSidechain {
			if at.After(p.out.Last) {
				p.out.Last = at
			}
			if rec.GitBranch != "" {
				p.branch = rec.GitBranch
			}
			if m := rec.Message.Model; rec.Type == "assistant" && m != "" && m != "<synthetic>" {
				p.model = m
			}
		}
	}
}

// pastUserText is what a person wrote in a user record, cleaned and masked: a
// bare string or the text blocks, without Claude Code's command wrappers. A
// tool result is "".
func pastUserText(raw json.RawMessage) string {
	var parts []string
	var s string
	if json.Unmarshal(raw, &s) == nil {
		parts = []string{s}
	} else {
		var bs []tlBlock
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
next:
	for _, t := range parts {
		t = strings.TrimSpace(t)
		for _, pre := range tlSkipPrefixes {
			if strings.HasPrefix(t, pre) {
				continue next
			}
		}
		kept = append(kept, t)
	}
	text := strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return -1
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			return ' '
		}
		return r
	}, strings.Join(kept, "\n"))
	return mask.Display(strings.TrimSpace(text))
}

// pastOneLine makes s one masked printable line of at most pastLineMax runes.
// Cleaning runs first, so the mask sees what is shown.
func pastOneLine(s string) string {
	s = mask.Display(cleanArg(s))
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
	if len(s) > pastCwdMax || !filepath.IsAbs(s) || filepath.Clean(s) != s || mask.Display(s) != s ||
		strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }) {
		return ""
	}
	return s
}
