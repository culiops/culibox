package clone

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// TrackedShare is one clone_share entry that the repo's HEAD already tracks.
type TrackedShare struct {
	// Path is the clone_share entry as written.
	Path string `json:"path"`
	// Files is how many tracked paths of HEAD are at or under it.
	Files int `json:"files"`
}

// TrackedShares says which of shares (clean relative paths, as config.ParseShare
// leaves them) the HEAD of the repo of already tracks, and how many tracked
// files each holds. A tracked path is a copy the clone carries, and a read-only
// share over it is not what the user expects. The result is in the order of
// shares; an entry that matches no tracked path is left out. A repo with no
// commit, or no shares, gives nil.
//
// An entry matches a tracked path that equals it or lies under it, by whole
// path components ("doc" does not match "docs/x"). fold compares both sides
// lower-cased, for a copy location whose file system folds case. git runs as in
// treeBytes: hardened, with the clean environment, and the listing is read as
// it streams (-z: no quoting of odd names, no glob).
func TrackedShares(ctx context.Context, g Git, of string, shares []string, fold bool) ([]TrackedShare, error) {
	if len(shares) == 0 {
		return nil, nil
	}
	if _, err := g.Run(ctx, of, CleanEnv(), hardened("rev-parse", "--verify", "--quiet", "HEAD")...); err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return nil, nil // --quiet: exit 1 and no message is "no such commit"
		}
		return nil, fmt.Errorf("reading HEAD of %s: %w", of, err)
	}
	m := &shareMatcher{shares: shares, fold: fold, counts: make([]int, len(shares)), want: make([]string, len(shares))}
	for i, s := range shares {
		m.want[i] = m.norm(s)
	}
	args := hardened("ls-tree", "-r", "-z", "--name-only", "--full-tree", "HEAD")
	if sg, ok := g.(StreamGit); ok {
		// A big repo lists more than Run's 16 MiB cap; the names are matched as
		// they come.
		if err := sg.Stream(ctx, of, CleanEnv(), nil, m, args...); err != nil {
			return nil, fmt.Errorf("listing HEAD of %s: %w", of, err)
		}
	} else {
		out, err := g.Run(ctx, of, CleanEnv(), args...)
		if err != nil {
			return nil, fmt.Errorf("listing HEAD of %s: %w", of, err)
		}
		m.Write(out)
	}
	m.flush()
	var res []TrackedShare
	for i, n := range m.counts {
		if n > 0 {
			res = append(res, TrackedShare{Path: shares[i], Files: n})
		}
	}
	return res, nil
}

// maxTrackedName bounds the unfinished record kept between writes; a path is
// well under it (PATH_MAX is 4096 on the platforms that matter), and a longer
// record is skipped whole rather than grown.
const maxTrackedName = 8 << 10

// shareMatcher counts, per share, the NUL-separated paths written to it.
type shareMatcher struct {
	shares []string
	want   []string // shares, folded when fold
	counts []int
	fold   bool
	rest   []byte // the unfinished last record
	skip   bool   // the current record outgrew maxTrackedName: drop it
}

func (m *shareMatcher) norm(s string) string {
	if m.fold {
		return strings.ToLower(s)
	}
	return s
}

func (m *shareMatcher) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, 0)
		if i < 0 {
			if !m.skip {
				if len(m.rest)+len(p) > maxTrackedName {
					m.skip, m.rest = true, nil
				} else {
					m.rest = append(m.rest, p...)
				}
			}
			break
		}
		rec := p[:i]
		switch {
		case m.skip:
			m.skip = false
		case len(m.rest)+i > maxTrackedName:
			// too long, whole or split across writes: dropped the same way
		case len(m.rest) > 0:
			m.match(string(append(m.rest, rec...)))
		default:
			m.match(string(rec))
		}
		m.rest = nil
		p = p[i+1:]
	}
	return n, nil
}

func (m *shareMatcher) flush() {
	if len(m.rest) > 0 && !m.skip {
		m.match(string(m.rest))
	}
	m.rest, m.skip = nil, false
}

func (m *shareMatcher) match(f string) {
	if f == "" {
		return
	}
	f = m.norm(f)
	for i, s := range m.want {
		if f == s || strings.HasPrefix(f, s+"/") {
			m.counts[i]++
		}
	}
}
