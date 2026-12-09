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
// tree, through settleHeld and baseScripts below. Every doubt ends as a flag.

// MaxEditedRows is how many edited-script paths ListEditedScripts keeps; Count is the full number.
const MaxEditedRows = 200

// EditedScripts is the live list of the scripts a box only edited.
type EditedScripts struct {
	Paths []string // raw (the key the file viewer looks up), sorted, at most MaxEditedRows
	Count int      // how many in all
	Error string   // a sentence when the list could not be made; then Paths is empty and Count 0 means nothing
}

// baseScripts returns which of paths the base tip's tree holds as a regular
// 100755 blob that is a handback.PlainScript. Bounded: one streamed
// `ls-tree -r -z -l --full-tree <base>` filtered by the path set (box paths are
// never on argv), then one `cat-file --batch` of those blobs. A blob larger than
// maxBytes (the scan's per-file read cap) is not read and counts as absent. A
// path it cannot place is simply absent from the result; an error means the
// lookup failed and the caller must treat every path as absent.
func baseScripts(ctx context.Context, sg StreamGit, of, base string, paths []string, maxBytes int64) (map[string]bool, error) {
	out := map[string]bool{}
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
	idPaths := map[string][]string{} // blob id -> wanted paths the base holds as 100755 blobs
	var ids []string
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
		// "<mode> <type> <id> <size>": the size is padded with spaces, and "-" for a non-blob.
		f := strings.Fields(meta)
		if len(f) != 4 || f[0] != "100755" || f[1] != "blob" || !blobIDRE.MatchString(f[2]) {
			// not a 100755 blob: placed, but not a script
		} else if n, err := strconv.ParseInt(f[3], 10, 64); err == nil && n >= 0 && n <= maxBytes {
			if _, seen := idPaths[f[2]]; !seen {
				ids = append(ids, f[2])
			}
			idPaths[f[2]] = append(idPaths[f[2]], p)
		}
		if met == len(want) {
			return errStop // every wanted path is placed; the rest of the tree cannot matter
		}
		return nil
	}}
	err := streamGit(ctx, sg, of, nil, split, "ls-tree", "-r", "-z", "-l", "--full-tree", base)
	if errors.Is(err, errStop) {
		err = nil
	} else if err == nil {
		if split.close() != nil {
			err = errors.New("git ls-tree: output ended inside a token")
		}
	}
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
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
			for _, bp := range idPaths[id] {
				if handback.PlainScript(path.Base(bp), 0o755, head) {
					out[bp] = true
				}
			}
			head = nil
		},
		missing: func(string) {},
	}
	if err := streamGit(ctx, sg, of, strings.NewReader(strings.Join(ids, "\n")+"\n"), p, "cat-file", "--batch"); err != nil {
		return nil, err
	}
	return out, nil
}

// settleHeld splits the flags held back by done() in two: the paths the base
// tip already has as plain scripts (edited: raw, sorted, once each) and the
// held flags to offer as before (rest). Any failure, or no time left, puts
// every held flag in rest and returns the error.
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
		if !seen[h.path] {
			seen[h.path] = true
			paths = append(paths, h.path)
		}
	}
	have, err := baseScripts(s.ctx, s.sg, s.of, base, paths, s.lim.HashPerFile)
	if err == nil {
		err = s.ctx.Err() // a lookup that ended as time ran out is not trusted
	}
	if err != nil {
		if s.ctx.Err() == nil {
			log.Printf("clone: the base lookup of %s in %s failed, so its edited scripts stay flags: %v", base, s.of, err)
		}
		return nil, s.held, err
	}
	for _, h := range s.held {
		if have[h.path] {
			continue
		}
		rest = append(rest, h)
	}
	for _, p := range paths {
		if have[p] {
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
