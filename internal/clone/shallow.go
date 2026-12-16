package clone

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// maxShallowFile bounds a repo's shallow file: one commit id per line, one
// line per history cut.
const maxShallowFile = 4 << 20

// errShallowCut says the range's history is cut short by the repo's shallow
// file.
var errShallowCut = errors.New("the repository's shallow file cuts this branch's history short")

// shallowCut returns errShallowCut when a commit the repo's shallow file
// lists is in base..tip, nil when none is.
//
// A shallow file tells git to treat each commit it lists as having no
// parents, and git honours it whatever CleanEnv and hardenFlags say. One
// planted in the user's repo by a box that could write its .git (#422 review,
// measured on git 2.39.5) cuts a range just as a grafts file did: the hand-back
// scan saw only the tip, and missed a program its parent added. Turning the
// file off (GIT_SHALLOW_FILE) instead breaks a real shallow repo: git then
// fails on the parents it does not have. A real shallow clone cuts history
// behind its base, never inside a box branch made on top of it, so only a cut
// inside the range is refused, and a shallow clone_of keeps working.
//
// The cut commit itself is still listed by rev-list (only its parents are
// hidden), so any cut that shortens base..tip names a commit of the range.
func shallowCut(ctx context.Context, g Git, of, base, tip string) error {
	run := func(args ...string) (string, error) {
		out, err := g.Run(ctx, of, CleanEnv(), hardened(args...)...)
		return strings.TrimSpace(string(out)), err
	}
	is, err := run("rev-parse", "--is-shallow-repository")
	if err != nil {
		return fmt.Errorf("cannot tell whether the repository is shallow: %w", err)
	}
	if is == "false" {
		return nil
	}
	if is != "true" {
		return fmt.Errorf("cannot tell whether the repository is shallow: git said %q", sanitize(is))
	}
	p, err := run("rev-parse", "--path-format=absolute", "--git-path", "shallow")
	if err != nil {
		return fmt.Errorf("cannot find the repository's shallow file: %w", err)
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("cannot find the repository's shallow file: git said %q", sanitize(p))
	}
	root, err := os.OpenRoot(filepath.Dir(p))
	if err != nil {
		return fmt.Errorf("cannot read the repository's shallow file: %w", err)
	}
	defer root.Close()
	data, err := readBoxFile(root, filepath.Base(p), maxShallowFile)
	if errors.Is(err, fs.ErrNotExist) {
		// Gone since git looked: read the range again as git now would.
		return errShallowCut
	}
	if err != nil {
		return fmt.Errorf("cannot read the repository's shallow file: %w", err)
	}
	cut := map[string]bool{}
	for _, l := range strings.Fields(string(data)) {
		if !shaRE.MatchString(l) {
			return fmt.Errorf("the repository's shallow file holds %q, not a commit id", sanitize(l))
		}
		cut[l] = true
	}
	in, err := run("rev-list", "--end-of-options", base+".."+tip)
	if err != nil {
		return fmt.Errorf("cannot list the branch's commits: %w", err)
	}
	for _, c := range strings.Fields(in) {
		if cut[c] {
			return errShallowCut
		}
	}
	return nil
}
