package broker

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
)

// A bound Host session runs on the host, so nothing is mounted: its shims,
// listings, aws-config and gh config dir sit in its own directory next to its
// broker socket, <state>/broker/h/<12 hex>/ (dir 0700, files 0600, shims and
// subdirs 0700). CuliBox never writes anywhere else for it: only this dir and
// the session's env (#360 D2). Paths written into aws-config, the git helper and
// the shims are single-quoted for the shell, since a data dir may hold spaces.
//
// aws-config has a parser of its own before the shell. The quotes cover a space,
// a quote, a $ or a backslash in the data dir's path there. They do not cover a
// # or a ; after a space or tab: the Go SDK (Terraform) takes the rest of the
// line for a comment, the aws CLI does not. Nor a newline: neither gets the
// command then.
//
// A box runs its credential helpers as node scripts, and its image has node. A
// Host session cannot count on node, so its shims run the same helpers from the
// culibox program (`culibox host-helper`, package hosthelper).

// HostDirEnv names a Host session's own dir in its env; the helpers read their
// listings from it (a box's are at BoxDir).
const HostDirEnv = "AGENTBOX_DIR"

// GHRealEnv names the real gh the gh wrapper runs. Set on Host only, when the
// session PATH has a gh; a box's wrapper runs the image's.
const GHRealEnv = "AGENTBOX_GH_REAL"

// The subdirs of a Host session's dir: the shims (Task 4 puts it first on the
// session PATH) and gh's config dir.
const (
	hostBinDir = "bin"
	hostGHDir  = "gh"
)

// hostCredName is the shim git and the AWS tools run. It is named by its path
// and is no command of the session, so it is not in bin/. git's command lives in
// the running session's env, which nothing can change later: it names this file,
// not the program, so a CuliBox that moved only has to write the file again.
const hostCredName = "cred"

// hostShims is the POSIX sh shim a Host session gets where a box gets a script
// (bindingFiles): its name in the dir, and the helper it runs.
var hostShims = map[string]struct{ name, kind string }{
	"agentbox-cred.js": {hostCredName, "cred"},
	"agentbox-env.js":  {hostBinDir + "/agentbox-env", "env"},
	"agentbox-gh.js":   {hostBinDir + "/gh", "gh"},
}

// hostOldCred is the script git ran in a Host session before the shims ran
// culibox (up to v0.87). A session from then still has the command in its env,
// so a dir that has the script keeps it until the session ends.
const hostOldCred = "agentbox-cred.js"

// hostFileNames is every file HostFor may write, or did before the shims ran
// culibox, relative to the dir: writing the dir again (the session is found after
// a restart, or its id is used again) removes the ones it no longer has.
var hostFileNames = []string{hostCredName, hostOldCred, "agentbox-env.js", "agentbox-gh.js", "aws-config", hostAWSCredsFile,
	AWSListFile, GitHubListFile, TokensFile, hostBinDir + "/agentbox-env", hostBinDir + "/gh"}

// hostAWSCredsFile is a Host session's AWS shared credentials file, always
// empty. The SDKs read the shared credentials file before credential_process,
// so the user's ~/.aws/credentials ([default], or a section named like a
// connection) would silently replace the broker (D3).
const hostAWSCredsFile = "aws-credentials"

// hostGitReset comes before the broker's git helper: an empty helper value
// clears every github.com credential helper git collected so far (the user's
// system and global osxkeychain/store/manager), so only the broker answers.
var hostGitReset = [][2]string{{"credential.https://github.com.helper", ""}}

// hostGitRewrites send a GitHub SSH remote over HTTPS, where the broker's git
// helper answers (D3: the user's own SSH key is not the session's login).
var hostGitRewrites = [][2]string{
	{"url.https://github.com/.insteadOf", "git@github.com:"},
	{"url.https://github.com/.insteadOf", "ssh://git@github.com/"},
}

// hostGitPushIndex is the git config index the clone push rewrite
// (session.withGitPushRewrite) takes after Host's entries; HostStripEnv
// reserves every index up to it, as StripGitHubEnv reserves the box's 2.
const hostGitPushIndex = 5

var hostDirNameRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// shq quotes s for a POSIX shell: in single quotes, each embedded single quote
// closed, backslash-escaped and reopened.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// hostCredCmd is the command that runs the cred shim of a Host session's dir.
func hostCredCmd(dir string) string { return shq(dir + "/" + hostCredName) }

// hostRel is the state-root-relative path of a Host session's dir.
func hostRel(sessionID string) string {
	return filepath.Join(filepath.FromSlash(hostsRel), HostDirName(sessionID))
}

// HostFor prepares a bound Host session: it takes a reference on the session's
// own broker socket, writes the session's files next to it and returns the env
// that points the session's AWS, GitHub and token tooling at them, and the dir.
// base is the spawn's base-role probe results (nil without AWS). realGH is the
// absolute path of the real gh on the session PATH ("" when there is none).
// The env holds no token and no PATH (the session layer owns PATH and adds
// TokenEnv). Every call that returns a nil error is paired with one
// ReleaseHost; on error no reference is held.
func (h Hooks) HostFor(sessionID string, bs config.Bindings, base map[string]awsprobe.Result, realGH string) (env []string, dir string, err error) {
	if err := validateBindings(bs); err != nil {
		return nil, "", err
	}
	if realGH != "" && !filepath.IsAbs(realGH) {
		// A bare name would resolve to the gh shim itself.
		return nil, "", fmt.Errorf("broker: the real gh must be an absolute path, not %q", realGH)
	}
	if !filepath.IsAbs(h.Program) {
		// The shims would run nothing, or another culibox on the session PATH.
		return nil, "", errors.New("broker: the culibox program path is not known")
	}
	if h.EP.Hosts == nil {
		return nil, "", errors.New("broker: host sockets are not available")
	}
	dir, err = h.EP.Hosts.Acquire(sessionID)
	if err != nil {
		return nil, "", err
	}
	written := bs // its hash below stays the session's: a refresh finds the dir by it
	written.AWSConns = h.listedConns(bs.AWSConns)
	if err := writeHostFiles(h.StateRoot, hostRel(sessionID), dir, h.Program, written, base); err != nil {
		h.EP.Hosts.Release(sessionID)
		return nil, "", err
	}
	h.EP.Hosts.setHash(sessionID, bs.Hash())
	return hostEnv(bs, dir, realGH), dir, nil
}

// writeHostFiles writes the binding's files into rel (dir, absolute), the
// session's existing socket dir, through an os.Root at stateRoot: a symlink
// planted at any name is replaced or refused, never followed. program is the
// culibox the shims run.
func writeHostFiles(stateRoot, rel, dir, program string, bs config.Bindings, base map[string]awsprobe.Result) error {
	root, err := os.OpenRoot(stateRoot)
	if err != nil {
		return fmt.Errorf("broker: opening state root: %w", err)
	}
	defer root.Close()
	if fi, err := root.Lstat(rel); err != nil || !fi.IsDir() {
		return fmt.Errorf("broker: %s is not a plain directory", rel)
	}
	subdirs := []string{hostBinDir}
	if bs.GitHub != nil {
		subdirs = append(subdirs, hostGHDir)
	}
	for _, d := range subdirs {
		p := filepath.Join(rel, d)
		if err := root.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("broker: %w", err)
		}
		if fi, err := root.Lstat(p); err != nil || !fi.IsDir() {
			return fmt.Errorf("broker: %s is not a plain directory", p)
		}
		if err := root.Chmod(p, 0o700); err != nil {
			return fmt.Errorf("broker: %w", err)
		}
	}
	written := map[string]bool{}
	write := func(name string, data []byte, perm os.FileMode) error {
		sub, file := path.Split(name)
		if err := replaceFileMode(root, filepath.Join(rel, sub), file, data, perm); err != nil {
			return fmt.Errorf("broker: writing %s: %w", name, err)
		}
		written[name] = true
		return nil
	}
	cred := hostCredCmd(dir)
	if bs.AWS != nil {
		// The line of the unnamed binding is this command alone. The Go SDK
		// (Terraform) takes a value that is one quoted word out of its quotes, and
		// a path with a space would then be two words.
		cred = "/bin/sh " + cred
	}
	files := bindingFiles(bs, base, cred)
	if bs.AWS != nil || len(bs.AWSConns) > 0 {
		files = append(files, bindingFile{hostAWSCredsFile, nil}) // empty: see hostAWSCredsFile
	}
	for _, f := range files {
		name, data, perm := f.name, f.data, os.FileMode(0o600)
		if s, ok := hostShims[f.name]; ok {
			name, perm = s.name, 0o700
			data = []byte("#!/bin/sh\nexec " + shq(program) + " host-helper " + s.kind + " \"$@\"\n")
		}
		if err := write(name, data, perm); err != nil {
			return err
		}
	}
	// Only where it already is (see hostOldCred): a new session's dir gets no
	// script. A symlink there becomes a file of its own, as at any other name.
	if fi, err := root.Lstat(filepath.Join(rel, hostOldCred)); err == nil && (fi.Mode().IsRegular() || fi.Mode()&fs.ModeSymlink != 0) {
		if err := write(hostOldCred, clientScript, 0o600); err != nil {
			return err
		}
	}
	for _, name := range hostFileNames {
		if written[name] {
			continue
		}
		if err := root.Remove(filepath.Join(rel, filepath.FromSlash(name))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("broker: removing stale %s: %w", name, err)
		}
	}
	return nil
}

// HostMCPFile is a Host session's own MCP config in its dir (0600, no secret:
// the servers it names run under agentbox-env, which fetches their tokens).
// It is not in hostFileNames on purpose: the session's agent was started with
// --mcp-config pointing here, and the HostFor of a re-attach after a daemon
// restart must not remove what that running agent still reads. It goes with
// the dir.
const HostMCPFile = "mcp.json"

// WriteHostMCP writes a Host session's MCP config into its dir, which HostFor
// made. Like the other files, through an os.Root: a symlink planted at the name
// is replaced, never followed. It returns the file's path.
func (h Hooks) WriteHostMCP(sessionID string, doc []byte) (string, error) {
	root, err := os.OpenRoot(h.StateRoot)
	if err != nil {
		return "", fmt.Errorf("broker: opening state root: %w", err)
	}
	defer root.Close()
	rel := hostRel(sessionID)
	if fi, err := root.Lstat(rel); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("broker: %s is not a plain directory", rel)
	}
	if err := replaceFile(root, rel, HostMCPFile, doc); err != nil {
		return "", fmt.Errorf("broker: writing %s: %w", HostMCPFile, err)
	}
	return filepath.Join(h.StateRoot, rel, HostMCPFile), nil
}

// hostEnv is a bound Host session's env for its dir: the broker socket and the
// dir, the AWS block of a box with the dir's aws-config, and GitHub's helper,
// the SSH-to-HTTPS rewrites and the dir's gh config.
func hostEnv(bs config.Bindings, dir, realGH string) []string {
	env := []string{"AGENTBOX_BROKER=unix://" + dir + "/" + hostSockName, HostDirEnv + "=" + dir}
	env = append(env, awsEnv(bs, dir+"/aws-config")...)
	if bs.AWS != nil || len(bs.AWSConns) > 0 {
		env = append(env, "AWS_SHARED_CREDENTIALS_FILE="+dir+"/"+hostAWSCredsFile, tfPlanNoLock)
	}
	if bs.GitHub != nil {
		env = append(env, gitHubEnv(*bs.GitHub, hostCredCmd(dir), dir+"/"+hostGHDir, hostGitReset, hostGitRewrites)...)
		if realGH != "" {
			env = append(env, GHRealEnv+"="+realGH)
		}
	}
	return env
}

// HostStripEnv is every variable a bound Host session must not inherit before
// HostFor's env is added: the AWS family (unless keepAWS: the session takes AWS
// from this machine's login), the broker's own names, StripGitHubEnv and the
// SSH rewrites' git config pair when there is a GitHub binding, and the names
// only Host sets.
func (h Hooks) HostStripEnv(bs config.Bindings, keepAWS bool) []string {
	var s []string
	if !keepAWS {
		s = awsStripEnv()
	}
	s = append(s, "AGENTBOX_BROKER", TokenEnv)
	if bs.GitHub != nil {
		s = append(s, StripGitHubEnv()...)
		// StripGitHubEnv covers 0..2; Host uses up to the push rewrite's index.
		for i := 3; i <= hostGitPushIndex; i++ {
			n := strconv.Itoa(i)
			s = append(s, "GIT_CONFIG_KEY_"+n, "GIT_CONFIG_VALUE_"+n)
		}
	}
	return append(s, HostDirEnv, GHRealEnv)
}

// ReleaseHost drops the reference HostFor took. remove deletes the session's
// dir once no reference is left (the session ended); without it the dir stays
// for the session to be found again (daemon shutdown).
func (h Hooks) ReleaseHost(sessionID string, remove bool) {
	if h.EP.Hosts == nil {
		return
	}
	if h.EP.Hosts.release(sessionID) || !remove {
		return
	}
	removeHostDir(h.StateRoot, HostDirName(sessionID))
}

// SweepHostDirs deletes every session dir under broker/h that belongs to no
// session in keep and to no session holding its socket: what a crash or an
// ended session left. Run at daemon start, after the live sessions are found
// again. Only names shaped like HostDirName are touched.
func (h Hooks) SweepHostDirs(keep []string) {
	root, err := os.OpenRoot(h.StateRoot)
	if err != nil {
		log.Printf("broker: sweeping host session dirs: %v", err)
		return
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(hostsRel))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("broker: sweeping host session dirs: %v", err)
		return
	}
	ents, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		log.Printf("broker: sweeping host session dirs: %v", err)
		return
	}
	live := map[string]bool{}
	if h.EP.Hosts != nil {
		live = h.EP.Hosts.held()
	}
	for _, id := range keep {
		live[HostDirName(id)] = true
	}
	for _, e := range ents {
		if name := e.Name(); hostDirNameRe.MatchString(name) && !live[name] {
			removeHostDirIn(root, name)
		}
	}
}

func removeHostDir(stateRoot, name string) {
	root, err := os.OpenRoot(stateRoot)
	if err != nil {
		log.Printf("broker: removing host session dir %s: %v", name, err)
		return
	}
	defer root.Close()
	removeHostDirIn(root, name)
}

// removeHostDirIn removes broker/h/<name> through root (RemoveAll never
// follows a symlink out of it).
func removeHostDirIn(root *os.Root, name string) {
	if err := root.RemoveAll(filepath.FromSlash(path.Join(hostsRel, name))); err != nil {
		log.Printf("broker: removing host session dir %s: %v", name, err)
	}
}

// writeAWSListingHosts rewrites a box's listing in the binding dir when that
// exists, and aws.json (of hostConns) in each live Host dir of the same binding
// (names): there is no script there to bring up to date. A dir that is gone (its
// session ended meanwhile) is skipped.
func writeAWSListingHosts(stateRoot string, bs config.Bindings, hostConns []config.AWSConnection, base map[string]awsprobe.Result, names []string) error {
	if err := validateBindings(bs); err != nil {
		return err
	}
	root, err := os.OpenRoot(stateRoot)
	if err != nil {
		return fmt.Errorf("broker: opening state root: %w", err)
	}
	defer root.Close()
	write := func(rel string, files ...bindingFile) error {
		if _, err := root.Lstat(rel); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return replaceFilesIn(root, rel, files...)
	}
	errs := []error{write(filepath.Join("broker", "binding-"+bs.Hash()), boxAWSListing(bs, base)...)}
	for _, n := range names {
		errs = append(errs, write(filepath.Join(filepath.FromSlash(hostsRel), n), bindingFile{AWSListFile, AWSListing(hostConns, base)}))
	}
	return errors.Join(errs...)
}
