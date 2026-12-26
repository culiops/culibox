package clone

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/handback"
)

// A script the base tip already has as a plain exec-bit script, and that a box
// only edited, is not a new file coming home (#420). The scan (InspectBranch)
// holds its flag back and the live list (ListEditedScripts) shows exactly that
// set. Both judge the same input: the base..tip raw log against the base tip's
// tree, through settleHeld below. Every doubt ends as a flag.
//
// A script here is any file a shell would run as one: with a "#!" line, or with
// the exec bit and none (#423). Both are listed and counted as edited. Gaining or
// losing the "#!" line is a flag: it changes what runs the file. A base script that
// is empty, or looks like binary data, after the edit is neither flagged nor listed:
// a shell refuses such a file, though execvp (make, env) can still hand it to
// /bin/sh (handback.shellText; SECURITY.md, Known limits).

// logEdited writes one counts-only line when a scan held back edited scripts, so how often the rule fires
// can be measured (no paths: they are box-written). source is a fixed word, "return" or "merge", so the
// scan of a return and the scan of its merge are counted apart.
func logEdited(rep handback.Report, ref, source string) {
	if n := len(rep.Edited); n > 0 {
		log.Printf("hand-back (%s): %d scripts the base has were only edited (not flagged) on %q", source, n, sanitizeN(ref, 200))
	}
}

// MaxEditedRows is how many edited-script paths ListEditedScripts keeps; Count is the full number.
const MaxEditedRows = 200

// EditedScripts is the live list of the scripts a box only edited, with and
// without a "#!" line.
type EditedScripts struct {
	Paths []string // raw (the key the file viewer looks up), sorted, at most MaxEditedRows
	Count int      // how many in all
	Error string   // a sentence when the list could not be made; then Paths is empty and Count 0 means nothing
}

// baseTree returns, for each of paths that the base tip's tree holds as a
// regular 100755 blob, that blob's id. One streamed `ls-tree -r -z --full-tree
// <base>` filtered by the path set (box paths are never on argv); it stops once
// every wanted path is placed. A path the base does not have, or has as
// anything else, is absent. An error means the lookup failed: the caller must
// treat every path as absent. The map is never nil without an error.
func baseTree(ctx context.Context, sg StreamGit, of, base string, paths []string) (map[string]string, error) {
	out := map[string]string{}
	if len(paths) == 0 {
		return out, nil
	}
	if base == "" || strings.HasPrefix(base, "-") {
		return nil, errors.New("no base to look in")
	}
	want := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		want[p] = struct{}{}
	}
	met := 0
	split := &nulSplitter{max: maxRawToken, fn: func(tok []byte, over bool) error {
		if over {
			return nil // too long to be one of the wanted paths (they are at most maxStoredPath)
		}
		meta, p, ok := strings.Cut(string(tok), "\t")
		if !ok {
			return nil
		}
		if _, wanted := want[p]; !wanted {
			return nil
		}
		met++
		// "<mode> <type> <id>"
		if f := strings.Fields(meta); len(f) == 3 && f[0] == "100755" && f[1] == "blob" && blobIDRE.MatchString(f[2]) {
			out[p] = f[2]
		}
		if met == len(want) {
			return errStop // every wanted path is placed; the rest of the tree cannot matter
		}
		return nil
	}}
	err := streamGit(ctx, sg, of, nil, split, "ls-tree", "-r", "-z", "--full-tree", base)
	if errors.Is(err, errStop) {
		err = nil
	} else if err == nil && split.close() != nil {
		err = errors.New("git ls-tree: output ended inside a token")
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// baseHeads returns which of the paths in tree (path -> blob id of a 100755
// blob) hold a handback.RunsAsScript, mapped to whether it is a
// handback.PlainScript. A blob larger than maxBytes (the scan's
// per-file read cap) is not read and counts as absent: its size comes from one
// `cat-file --batch-check` of these ids only, its head from one
// `cat-file --batch` of the rest. An error means the lookup failed.
func baseHeads(ctx context.Context, sg StreamGit, of string, tree map[string]string, maxBytes int64) (map[string]bool, error) {
	out := map[string]bool{}
	idPaths := map[string][]string{}
	var ids []string
	for p, id := range tree {
		if _, seen := idPaths[id]; !seen {
			ids = append(ids, id)
		}
		idPaths[id] = append(idPaths[id], p)
	}
	if len(ids) == 0 {
		return out, nil
	}
	slices.Sort(ids)
	sizes := &capBuffer{max: maxGitStdout}
	if err := streamGit(ctx, sg, of, strings.NewReader(strings.Join(ids, "\n")+"\n"), sizes, "cat-file", "--batch-check"); err != nil {
		return nil, err
	}
	if sizes.over {
		return nil, errors.New("cat-file --batch-check: output too large")
	}
	var small, large []string
	for _, line := range strings.Split(sizes.buf.String(), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[1] != "blob" || idPaths[f[0]] == nil {
			continue // "<id> missing", not a blob, or an id that was not asked for
		}
		switch n, err := strconv.ParseInt(f[2], 10, 64); {
		case err != nil || n < 0 || n > maxBytes:
		case n > listBatchMax:
			large = append(large, f[0])
		default:
			small = append(small, f[0])
		}
	}
	judge := func(id string, head []byte) {
		for _, bp := range idPaths[id] {
			if name := path.Base(bp); handback.RunsAsScript(name, 0o755, head) {
				out[bp] = handback.PlainScript(name, 0o755, head)
			}
		}
	}
	// A big blob is read by its own cat-file that stops after the head: 8 KiB, not up to the whole read cap.
	for _, id := range large {
		head, err := headOnly(ctx, sg, of, id)
		if err != nil {
			return nil, err
		}
		judge(id, head)
	}
	if len(small) == 0 {
		return out, nil
	}
	var head []byte
	p := &batchParser{
		start: func(_ string, size int64) { head = make([]byte, 0, min(size, int64(handback.HeadBytes))) },
		data: func(b []byte) {
			if room := handback.HeadBytes - len(head); room > 0 {
				head = append(head, b[:min(room, len(b))]...)
			}
		},
		end: func(id string) {
			judge(id, head)
			head = nil
		},
		missing: func(string) {},
	}
	if err := streamGit(ctx, sg, of, strings.NewReader(strings.Join(small, "\n")+"\n"), p, "cat-file", "--batch"); err != nil {
		return nil, err
	}
	return out, nil
}

// headOnly reads the first handback.HeadBytes of blob id with one cat-file that
// is stopped once it has them.
func headOnly(ctx context.Context, sg StreamGit, of, id string) ([]byte, error) {
	var head []byte
	w := writerFunc(func(p []byte) (int, error) {
		head = append(head, p[:min(len(p), handback.HeadBytes-len(head))]...)
		if len(head) >= handback.HeadBytes {
			return len(p), errStop
		}
		return len(p), nil
	})
	err := streamGit(ctx, sg, of, nil, w, "cat-file", "blob", id)
	if err != nil && !errors.Is(err, errStop) {
		return nil, err
	}
	return head, nil
}

// keepInBase is the live list's first step: of the 0o755 entries it keeps only
// those whose path the base tip holds as a 100755 blob, because no other entry
// can be held back. The scan reads every head; the list reads only these. It
// reports false, with a reason on the scan, when the lookup failed (the list
// then says so; it never shows a short list as complete).
func (s *branchScan) keepInBase(base string) bool {
	seen := map[string]bool{}
	var paths []string
	for _, e := range s.entries {
		if !e.cut && !seen[e.path] {
			seen[e.path] = true
			paths = append(paths, e.path)
		}
	}
	tree, err := baseTree(s.ctx, s.sg, s.of, base, paths)
	if err != nil {
		if !s.stopped() {
			s.reasons = append(s.reasons, "could not read the base: "+err.Error())
		}
		return false
	}
	s.baseTree = tree
	s.keepEntries(func(e branchEntry) bool { _, ok := tree[e.path]; return ok && !e.cut })
	return true
}

// settleHeld splits the entries held back by done() in two: the paths of the
// scripts the base tip already has in the same form, with a "#!" line or with
// none (edited: raw, sorted, once each), and the held entries to flag as before
// (rest). Any failure, or no time left, puts every held entry in rest and
// returns the error.
func (s *branchScan) settleHeld(base string) (edited []string, rest []heldFlag, err error) {
	if len(s.held) == 0 {
		return nil, nil, nil
	}
	if err := s.ctx.Err(); err != nil {
		return nil, s.held, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, h := range s.held {
		if p := s.entries[h.i].path; !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	tree := s.baseTree // the live list looked the base tree up already
	if tree == nil {
		tree, err = baseTree(s.ctx, s.sg, s.of, base, paths)
	}
	var have map[string]bool
	if err == nil {
		sub := make(map[string]string, len(paths))
		for _, p := range paths {
			if id, ok := tree[p]; ok {
				sub[p] = id
			}
		}
		have, err = baseHeads(s.ctx, s.sg, s.of, sub, s.lim.HashPerFile)
	}
	if err == nil {
		err = s.ctx.Err() // a lookup that ended as time ran out is not trusted
	}
	if err != nil {
		if s.ctx.Err() == nil {
			log.Printf("clone: the base lookup of %s in %s failed, so its edited scripts stay flags: %v", base, s.of, err)
		}
		return nil, s.held, err
	}
	listed := map[string]bool{}
	for _, h := range s.held {
		p := s.entries[h.i].path
		switch shebang, ok := have[p]; {
		case !ok || h.shebang != shebang:
			rest = append(rest, h)
		case !listed[p]:
			listed[p] = true
			edited = append(edited, p)
		}
	}
	slices.Sort(edited)
	return edited, rest, nil
}

// ListEditedScripts lists the scripts the commits baseSha..tip only edited:
// the entries of the same raw log the scan reads (every commit, --no-renames)
// with mode 100755 whose head is a plain script, kept when baseSha's tree has
// that path as a plain script too. It is the scan's held-back set, by the same
// code. A path counts once. It never returns a wrong short list: when it could
// not finish (a git failure, the deadline, a cap) it says so in Error.
func ListEditedScripts(ctx context.Context, g Git, of, baseSha, tip string) (res EditedScripts) {
	const fail = "could not list the edited scripts"
	defer func() {
		if p := recover(); p != nil {
			log.Printf("clone: listing the edited scripts of %s in %s stopped with an internal error: %v", tip, of, p)
			res = EditedScripts{Paths: []string{}, Error: fail + ": internal error"}
		}
	}()
	res = EditedScripts{Paths: []string{}}
	sg, ok := g.(StreamGit)
	if !ok {
		res.Error = fail + ": inspection unavailable"
		return res
	}
	if !shaRE.MatchString(baseSha) || !shaRE.MatchString(tip) {
		res.Error = fail + ": it needs two commit ids"
		return res
	}
	lim := handback.DefaultLimits().WithDefaults()
	ctx, cancel := context.WithTimeout(ctx, lim.Budget)
	defer cancel()
	s := &branchScan{ctx: ctx, sg: sg, of: of, lim: lim, blobs: map[string]*blobInfo{}, listOnly: true,
		flags: handback.NewFlagSet(1)} // hashLeft 0: heads only, nothing is hashed
	s.run(baseSha, tip)
	if len(s.reasons) > 0 {
		res.Error = fail + ": " + strings.Join(s.reasons, "; ")
		return res
	}
	edited, _, err := s.settleHeld(baseSha)
	if err != nil {
		if ctx.Err() != nil {
			res.Error = fail + ": ran out of time or was cancelled before it finished"
		} else {
			res.Error = fmt.Sprintf("%s: could not read the base: %v", fail, err)
		}
		return res
	}
	res.Count = len(edited)
	res.Paths = edited[:min(len(edited), MaxEditedRows)]
	if res.Paths == nil {
		res.Paths = []string{}
	}
	return res
}
