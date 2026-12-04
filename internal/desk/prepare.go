package desk

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"github.com/culiops/culibox/internal/box"
)

// ErrNotReady: Desk is not Ours, so there is nothing to prepare. The error
// that wraps it says why and also matches ErrForeign or ErrInvalid when that is
// the reason.
var ErrNotReady = errors.New("Desk is not ready")

// Prepared is what a Desk spawn needs: the read-only mounts, and a Notice for
// the user (empty when all went well).
type Prepared struct {
	Mounts []box.Mount
	Notice string
	// HasGit: Desk's folder holds a .git (a folder, a gitdir file, anything).
	// CuliBox never makes one, so someone else did, possibly a boxed agent, and
	// git run there on the host would follow its config (hooks, fsmonitor). A
	// spawn in Desk's folder refuses it (GitInDeskError); Prepare touches nothing.
	HasGit bool
}

// ReplacedMsg is what a refused Desk mount says when its box was running while
// the folder or the marker was replaced (a Repair gives the marker a new inode):
// box.Mount.ReplacedMsg of both Desk mounts.
const ReplacedMsg = "Desk was repaired or changed while its box was running; end the Desk sessions and start again."

// placeholders are created when missing, never overwritten, so the in-place
// guard (which binds only files that exist) can make them read-only in a box.
var placeholders = []struct{ name, text string }{
	{"CLAUDE.local.md", ""},
	{"AGENTS.md", ""},
	{".mcp.json", `{"mcpServers":{}}`},
}

// Prepare gets Desk ready for a spawn: guides/ is made a real folder holding
// exactly the guides set, the placeholders exist, and the mounts that keep
// guides/ and the marker read-only in a box are returned. It runs under the
// same lock as Create and Repair. It needs Desk to be Ours (ErrNotReady) and
// never creates Desk. A refresh that fails with guides/ still a real folder is
// a Notice, not an error; the error is for a guides/ that cannot be a real
// folder.
func (d *Desk) Prepare() (Prepared, error) {
	path := d.Path()
	if _, err := check(path, d.opts.Home, d.opts.DataDir, d.opts.Protected); err != nil {
		return Prepared{}, notReady(State{Kind: Invalid, Path: path, Reason: err.Error()}, err)
	}
	unlock, err := d.lock()
	if err != nil {
		return Prepared{}, notReady(State{Kind: Invalid, Path: path, Reason: err.Error()}, err)
	}
	defer unlock()
	path = d.Path()
	in := d.inspect(path)
	defer in.close()
	if in.kind != Ours {
		return Prepared{}, notReady(in.state(), in.err())
	}
	return d.prepareIn(&in)
}

func notReady(st State, cause error) error {
	msg := fmt.Sprintf("Desk is not ready (%s).", st.Kind)
	if st.Reason != "" {
		msg = "Desk is not ready: " + st.Reason
	}
	return &deskError{kind: ErrNotReady, cause: cause, msg: msg}
}

// prepareIn is Prepare for an inspection of an Ours Desk; the caller holds the
// lock. Everything goes through in.root.
func (d *Desk) prepareIn(in *inspection) (Prepared, error) {
	gr, err := ensureGuidesDir(in.root, in.rp)
	if err != nil {
		return Prepared{}, err
	}
	defer gr.Close()
	var p Prepared
	pl, err := d.guidesSource().plan()
	if err == nil {
		err = syncGuides(gr, pl)
	}
	if err != nil {
		log.Printf("desk: guides refresh: %v", err)
		p.Notice = fmt.Sprintf("Guides could not be refreshed: %v. This session sees the previous copy.", err)
	}
	for _, ph := range placeholders {
		if _, err := writeIfAbsent(in.root, ph.name, ph.text); err != nil {
			p.Notice = joinNotice(p.Notice, fmt.Sprintf("Desk could not create %s: %v. An agent could write it.", ph.name, err))
		}
	}
	// An existing .claude (a folder, or anything else the user put there) stays.
	if _, err := in.root.Lstat(".claude"); errors.Is(err, fs.ErrNotExist) {
		if err := in.root.Mkdir(".claude", 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			p.Notice = joinNotice(p.Notice, fmt.Sprintf("Desk could not create .claude: %v. An agent could write it.", err))
		}
	} else if err != nil {
		p.Notice = joinNotice(p.Notice, fmt.Sprintf("Desk could not look at .claude: %v.", err))
	}
	if _, err := in.root.Lstat(".git"); err == nil {
		p.HasGit = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Prepared{}, invalidf("CuliBox cannot look at .git in %s (%v). Try again.", in.path, err)
	}
	// The identity of the folders just verified, so the box compares what docker
	// mounted with them (box.Mount.ID).
	gst, gerr := gr.Stat(".")
	mst, merr := in.root.Lstat(MarkerName)
	if gerr != nil || merr != nil || !mst.Mode().IsRegular() {
		return Prepared{}, invalidf("CuliBox cannot confirm %s and %s in %s any more. Try again.", GuidesDir, MarkerName, in.path)
	}
	for _, m := range []struct {
		name string
		fi   fs.FileInfo
	}{{GuidesDir, gst}, {MarkerName, mst}} {
		host := filepath.Join(in.rp, m.name)
		// With its birth time: a Repair's new marker can get the old one's inode
		// number back, and only the birth time tells them apart (#400).
		id, err := box.MountID(host, m.fi)
		if err != nil {
			return Prepared{}, invalidf("CuliBox cannot confirm %s and %s in %s any more. Try again.", GuidesDir, MarkerName, in.path)
		}
		p.Mounts = append(p.Mounts, box.Mount{Host: host, Box: host, ID: id, CheckID: true, ReplacedMsg: ReplacedMsg})
	}
	return p, nil
}

func joinNotice(a, b string) string {
	if a == "" {
		return b
	}
	return a + " " + b
}

// HasGit reports whether Desk's folder at path holds a .git (a folder, a gitdir
// file, anything), read through os.Root as Prepare reads it, with nothing
// touched. A folder that is not there holds none. It is the cheap check for a
// spawn that does not go through Prepare (a Host session in a folder inside
// Desk): git run there walks up to Desk's .git.
func HasGit(path string) (bool, error) {
	root, err := os.OpenRoot(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, invalidf("CuliBox cannot look at .git in %s (%v). Try again.", path, err)
	}
	defer root.Close()
	if _, err := root.Lstat(".git"); err == nil {
		return true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, invalidf("CuliBox cannot look at .git in %s (%v). Try again.", path, err)
	}
	return false, nil
}

// GitFolder is the folder that holds the .git git would find from cwd inside
// Desk: the first one from cwd up to and including Desk's folder (git walks up
// and stops at the first), "" when there is none. A .git below cwd is not seen,
// and one above Desk is not Desk's to refuse. cwd is Desk's folder or inside it;
// anything else is read as Desk's folder. By identity as in Below, lexical only
// when Desk's identity cannot be read. Each folder is read with HasGit.
//
// Git walks the physical folders (it starts from getcwd), so cwd as resolved is
// walked first and names the folder git would use; the spelling is walked too
// (#404). A folder of Desk whose real path is outside Desk is refused: git there
// walks folders a box may have chosen, which are not Desk's to check. A folder
// that exists but cannot be resolved (a real path too long, a link loop) is
// refused too: only its spelling could be walked, not the folders git walks. A
// folder that does not exist yet is walked as spelled.
func GitFolder(deskPath, cwd string, fold bool) (string, error) {
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// The cause only: the path in the error is the resolved one, which can
		// be thousands of bytes long.
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return cwd, GitUnresolvedError(cwd, err)
	}
	dst := statOf(deskPath)
	// toDesk is p and each parent of it up to Desk's folder, nil when they
	// never reach it.
	toDesk := func(p string) []string {
		var chain []string
		for _, a := range ancestors(p) {
			chain = append(chain, a)
			if dst != nil {
				if st := statOf(a); st != nil && os.SameFile(st, dst) {
					return chain
				}
			} else if sameWithin(a, filepath.Clean(deskPath), fold) {
				return chain
			}
		}
		return nil
	}
	spelled := toDesk(cwd)
	var chains [][]string
	switch {
	case real == "":
		chains = [][]string{spelled}
	case toDesk(real) == nil && spelled != nil:
		return cwd, GitOutsideDeskError(cwd)
	case real == filepath.Clean(cwd):
		chains = [][]string{spelled}
	default:
		chains = [][]string{toDesk(real), spelled}
	}
	reached := false
	for _, chain := range chains {
		if chain == nil {
			continue
		}
		reached = true
		for _, d := range chain {
			if git, err := HasGit(d); err != nil || git {
				return d, err
			}
		}
	}
	if reached {
		return "", nil
	}
	if git, err := HasGit(deskPath); err != nil || git {
		return deskPath, err
	}
	return "", nil
}
