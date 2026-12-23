package analytics

import (
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/boxread"
)

// IngestStats summarises one ingest pass for logging / the API response.
type IngestStats struct {
	Files     int   `json:"files"`     // transcripts with new bytes ingested
	Scanned   int   `json:"scanned"`   // transcripts examined
	BytesRead int64 `json:"bytesRead"` // new bytes parsed this pass
	Errors    int   `json:"errors"`
}

// projectFromRel derives the project slug from a transcript path relative to its
// root: the FIRST path segment. This is the top-level `<slug>` dir even for a
// nested subagent file (`<slug>/<uuid>/subagents/agent-*.jsonl`), so subagent
// usage is attributed to the same project as its parent session.
func projectFromRel(rel string) string {
	rel = filepath.ToSlash(rel)
	if i := strings.IndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return "" // a file directly in the root (no slug) — skipped by the caller
}

// stemSessionID is the fallback session id for very old transcripts that predate
// the `sessionId` record field: the filename without its .jsonl extension.
func stemSessionID(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// infoOf is where a transcript path ran, from the root it sits under; a nil
// classifier, or a path under no known root, gives the zero RootInfo.
func infoOf(cl classifier, path string) RootInfo {
	if cl == nil {
		return RootInfo{}
	}
	if info, _, ok := cl(path); ok {
		return info
	}
	return RootInfo{}
}

// ingestFile reads the new bytes of one transcript (from the recorded offset to
// EOF) and applies the resulting rollup deltas. Incremental and idempotent:
//   - size == offset  → nothing new, no-op.
//   - size  > offset  → parse [offset, last-newline], advance the offset.
//   - size  < offset  → the file shrank (rotation/rewrite — should not happen for
//     append-only transcripts). Rollups are additive with no path dimension to
//     reverse, so re-reading from 0 would DOUBLE-count. Instead clamp the offset
//     down to the new size and do not re-add; log it so a real rotation is visible.
func ingestFile(s *Store, path, project string, info RootInfo, st *IngestStats) error {
	return ingestFileMax(s, path, project, info, st, 0)
}

// ingestFileMax is ingestFile that reads at most maxRead bytes, when > 0.
func ingestFileMax(s *Store, path, project string, info RootInfo, st *IngestStats, maxRead int64) error {
	return ingestOpened(s, path, project, info, st, maxRead, func() (*os.File, error) {
		return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	})
}

// boxMaxReadPerPass caps the bytes read from one box-written transcript in one
// pass. A box can `truncate -s 1T`; without a cap a single pass would hold the
// serialized ingest for minutes. The offset advances by what was consumed, so
// the following passes continue where this one stopped. A var so a test can
// lower it.
var boxMaxReadPerPass int64 = 1 << 30

// Paths below a box home are chosen by the box, newlines included, so every log
// line here quotes them (%q), and an error that wraps one is quoted whole.

// ingestOpened is ingestFile with the open supplied by the caller, so a box
// tree can be opened through an os.Root. path is only the store key and log
// label; it is never opened here. maxRead > 0 caps the bytes read this pass.
func ingestOpened(s *Store, path, project string, info RootInfo, st *IngestStats, maxRead int64, open func() (*os.File, error)) error {
	// Open first, then decide from the fd: roots may include box-written trees,
	// so a FIFO must not block the open and a symlink must not redirect it.
	// Size and mtime come from the opened fd, never from a separate path stat.
	f, err := open()
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	size, mtime := fi.Size(), fi.ModTime().Unix()

	_, offset, known, seen, backfilled, err := s.State(path)
	if err != nil {
		return err
	}
	// A file counted before schema v3 has no session or driver data for the
	// bytes already read. Parse them once, with a fresh dedupe, and store only
	// the dims and drivers: session_rollup must not see these bytes again.
	if known && !backfilled && offset > 0 {
		if err := backfillOpened(s, f, path, project, info, size, offset, maxRead); err != nil {
			return err
		}
	}
	if size == offset {
		return nil
	}
	if size < offset {
		log.Printf("analytics: %q shrank (%d < %d); clamping offset, not re-ingesting", path, size, offset)
		return s.Apply("", project, path, info, newParsed(), false, size, size, mtime, seen)
	}

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	var src io.Reader = f
	if maxRead > 0 && size-offset > maxRead {
		src = io.LimitReader(f, maxRead)
	}
	parsed, sessionID, consumed, overlongTail, seen, err := parseTranscript(src, seen)
	if err != nil {
		return err
	}
	if overlongTail {
		log.Printf("analytics: %q: unterminated line over %d bytes skipped to EOF", path, boxread.MaxLineBytes)
	}
	if sessionID == "" {
		sessionID = stemSessionID(path)
	}
	st.BytesRead += consumed
	if consumed > 0 { // a size bump that was only a partial trailing line isn't a "file ingested"
		st.Files++
	}
	return s.Apply(sessionID, project, path, info, parsed, offset == 0, size, offset+consumed, mtime, seen)
}

// backfillOpened parses the bytes of the already-open file that an earlier
// version counted, [0, min(offset, size, cap)), and stores their session dims and
// cost drivers. Box files are read through the same opened descriptor, never by
// path. It leaves the file position at 0: the caller seeks before it reads on.
func backfillOpened(s *Store, f *os.File, path, project string, info RootInfo, size, offset, maxRead int64) error {
	n := min(offset, size)
	if maxRead > 0 {
		n = min(n, maxRead)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	p, sessionID, _, _, _, err := parseTranscript(io.LimitReader(f, n), nil)
	if err != nil {
		return err
	}
	if sessionID == "" {
		sessionID = stemSessionID(path)
	}
	return s.ApplyBackfill(sessionID, project, path, info, p)
}

// ingestRoot walks one root recursively and ingests every *.jsonl under a slug
// dir. Errors on individual files are counted and logged, never fatal — one
// unreadable transcript must not stop the pass.
func ingestRoot(s *Store, root string, cl classifier, st *IngestStats) {
	ingestRootMax(s, root, 0, cl, st)
}

// ingestRootMax is ingestRoot that reads at most maxRead bytes of each file,
// when > 0; the next pass goes on from there.
func ingestRootMax(s *Store, root string, maxRead int64, cl classifier, st *IngestStats) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			st.Errors++
			return nil // skip unreadable dir/file, keep walking
		}
		if d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		project := projectFromRel(rel)
		if project == "" {
			return nil // a jsonl directly in the root, not under a project slug
		}
		st.Scanned++
		if err := ingestFileMax(s, path, project, infoOf(cl, path), st, maxRead); err != nil {
			st.Errors++
			log.Printf("analytics: ingest %q: %q", path, err.Error())
		}
		return nil
	})
}

// ingestBoxRoot is ingestRoot for a root inside a box-controlled tree. root is
// <boxStateDir>/<box>/<sub...>, where sub is where the box keeps transcripts.
// Everything below <boxStateDir>/<box> was written by the contained agent, so
// the box dir is opened as an os.Root and nothing is resolved outside it: the
// box dir itself, every component of sub, and every directory walked must be a
// real directory, never a symlink (a symlinked `.claude` or `projects` would
// make the daemon ingest another box's, or the host's, transcripts under new
// path keys and double-count them). Each file is opened through the root with
// O_NOFOLLOW|O_NONBLOCK and then fstat'd, like ingestFile. The store key stays
// the plain absolute path, so existing offsets remain valid.
func ingestBoxRoot(s *Store, boxStateDir, root string, cl classifier, st *IngestStats) {
	rel, err := filepath.Rel(boxStateDir, root)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	boxDir := filepath.Join(boxStateDir, parts[0])
	sub := "."
	if len(parts) > 1 {
		sub = strings.Join(parts[1:], "/")
	}
	if fi, err := os.Lstat(boxDir); err != nil || !fi.IsDir() {
		return // missing, a file, or a symlink to somewhere the box chose
	}
	br, err := os.OpenRoot(boxDir)
	if err != nil {
		return
	}
	defer br.Close()
	if sub != "." {
		cur := ""
		for _, c := range strings.Split(sub, "/") {
			cur = filepath.Join(cur, c)
			fi, err := br.Lstat(cur)
			if err != nil || !fi.IsDir() {
				return // absent, or a symlink / non-directory component
			}
		}
	}
	_ = fs.WalkDir(br.FS(), sub, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			st.Errors++
			return nil
		}
		if d.IsDir() {
			return nil // fs.WalkDir does not descend a symlink: its type is not dir
		}
		if !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		inSub, err := filepath.Rel(sub, p)
		if err != nil {
			return nil
		}
		project := projectFromRel(inSub)
		if project == "" {
			return nil
		}
		path := filepath.Join(boxDir, filepath.FromSlash(p))
		st.Scanned++
		err = ingestOpened(s, path, project, infoOf(cl, path), st, boxMaxReadPerPass, func() (*os.File, error) {
			// os.Root follows a symlink that stays inside the root even with
			// O_NOFOLLOW, so the final component is checked explicitly.
			if fi, lerr := br.Lstat(p); lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
				return nil, errors.New("symlink or unreadable")
			}
			return br.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		})
		if err != nil {
			st.Errors++
			log.Printf("analytics: ingest %q: %q", path, err.Error())
		}
		return nil
	})
}
