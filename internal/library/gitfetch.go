package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/egress"
)

// Texts of a refusal the fetch makes. Each is one constant so the founder can
// change it in one place. All three are [Q6]: proposals waiting on the founder.
const (
	NoSkillText = "No skill was found at this address. A skill is a folder with a SKILL.md file."
	// TooLargeFormat takes the file count and the size in MB of the limit
	// that was passed.
	TooLargeFormat = "This is too large to add (limit: %d files, %d MB)."
	// UnsafeFormat takes one of the reason* texts below.
	UnsafeFormat = "CuliBox did not add this: %s."
)

// One plain reason per refused shape, for UnsafeFormat ([Q6]).
const (
	reasonSymlink    = "it contains a link to a file outside the skill"
	reasonGitlink    = "it contains a link to another repository"
	reasonOddFile    = "it contains a file of a kind CuliBox does not copy"
	reasonEscape     = "it contains a path that leads outside its folder"
	reasonGitDir     = "it contains a folder named .git"
	reasonCharacters = "it contains a file name with accented letters or other special characters"
	reasonBackslash  = "it contains a file name with a backslash"
	reasonCaseClash  = "it contains two files whose names differ only in capital letters"
	reasonAttributes = "it contains a .gitattributes file"
	reasonGitRefused = "it contains a file or folder name that git does not allow"
	// reasonCommit is for a browse address whose ref is a commit id
	// (controller ruling on Q13 for 1a).
	reasonCommit = "it names a commit, not a branch or a tag"
)

// Limits bound one check of a skill repository.
type Limits struct {
	SkillFiles, SkillBytes, FileBytes, AddSkills, AddBytes, FetchBytes int64
	// PluginFiles and PluginBytes bound one plugin folder (FileBytes bounds
	// each file of it, as for a skill); MarketBytes bounds marketplace.json.
	PluginFiles, PluginBytes, MarketBytes int64
	FetchTime, ListTime                   time.Duration
}

// DefaultLimits are the Library's limits (plan, Global Constraints; scaled
// from the bundle's own caps): per skill 200 files, 1 MiB per file and 4 MiB
// in all; per add 20 skills and 16 MiB; one fetch moves at most 64 MiB and
// runs at most 60 s; each ls-remote at most 15 s. A plugin holds at most 4000
// files (the inventory's and the bundle's own file cap: a real plugin repo,
// culiops-skills, holds 2833 with its test fixtures) and 16 MiB, and
// marketplace.json is at most 1 MiB (slice 2).
func DefaultLimits() Limits {
	return Limits{SkillFiles: 200, SkillBytes: 4 << 20, FileBytes: 1 << 20, AddSkills: 20,
		AddBytes: 16 << 20, FetchBytes: 64 << 20, FetchTime: 60 * time.Second, ListTime: 15 * time.Second,
		PluginFiles: inventoryMaxFiles, PluginBytes: 16 << 20, MarketBytes: marketMaxBytes}
}

// withDefaults is l with every field that is not positive taken from
// DefaultLimits, so a caller that sets one limit keeps the others.
func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	for _, p := range []struct{ v, def *int64 }{
		{&l.SkillFiles, &d.SkillFiles}, {&l.SkillBytes, &d.SkillBytes}, {&l.FileBytes, &d.FileBytes},
		{&l.AddSkills, &d.AddSkills}, {&l.AddBytes, &d.AddBytes}, {&l.FetchBytes, &d.FetchBytes},
		{&l.PluginFiles, &d.PluginFiles}, {&l.PluginBytes, &d.PluginBytes}, {&l.MarketBytes, &d.MarketBytes},
	} {
		if *p.v <= 0 {
			*p.v = *p.def
		}
	}
	if l.FetchTime <= 0 {
		l.FetchTime = d.FetchTime
	}
	if l.ListTime <= 0 {
		l.ListTime = d.ListTime
	}
	return l
}

const (
	// listMaxBytes and listMaxLines cap what one ls-remote may print.
	listMaxBytes = 1 << 20
	listMaxLines = 10000
	// treeMaxBytes caps the ls-tree listing of the fetched commit (the size
	// of clone.Git.Run's own stdout cap).
	treeMaxBytes = 16 << 20
	// skillMaxDepth is how many folders below the address's folder a
	// SKILL.md may be found.
	skillMaxDepth = 4
	// headerMaxLines is how far into SKILL.md the name is looked for (the
	// same bound Task 10 reads the front matter with).
	headerMaxLines = 200
	// fetchedRef is where the fetched ref lands in the fetch's own repository.
	fetchedRef = "refs/library/fetched"
)

// Fetcher reads skills out of an untrusted git repository on the host. Git
// runs only through Git (clone's gitexec), with fetchEnv and fetchFlags, in a
// new bare repository under TmpRoot; nothing from the repository is checked
// out or run, and only regular files inside a skill folder are read, as blobs.
type Fetcher struct {
	// Git must be a clone.ExecGit (or a pointer to one): it is run with
	// OwnGroup, so everything a git call starts dies with it. Any other Git,
	// a wrapper included, is refused, unless a test sets testAnyGit.
	Git clone.Git
	// TmpRoot is the folder the fetch works in (<data>/library/tmp), inside
	// the Library's root so the store can move a staged skill with
	// os.Root.Rename. Never the system temp folder.
	TmpRoot string
	Dialer  egress.PinnedDialer
	Limits  Limits

	// Test only: the address git reads instead of the https one, and
	// variables set over fetchEnv (the file transport).
	testURL func(Address) string
	testEnv []string
	// testAnyGit lets a test run the fetch through a fake or wrapping Git.
	testAnyGit bool
	// testDeepens, when positive, stands for maxDeepens: a test ends the
	// ancestry walk early instead of building a history past 64 MiB.
	testDeepens int
}

func (f Fetcher) maxDeepens() int {
	if f.testDeepens > 0 {
		return f.testDeepens
	}
	return maxDeepens
}

// Found is what a fetch read. Dir/<Name>/ holds each skill's files; Dir is
// inside TmpRoot and belongs to the caller (Task 10 moves it to staging).
type Found struct {
	Repo, Commit, Tag string
	Follows           Follows
	Skills            []FoundSkill
	Dir               string
}

// FoundSkill is one skill of a fetch. Path is its folder in the repository
// ("" for the repository's top). Inventory is left zero: BuildInventory
// (Task 10) makes it from the staged files.
type FoundSkill struct {
	Name, Path string
	Inventory  Inventory
	// Plugin is set for a plugin entry (Fetcher.Version): Path is the plugin's
	// folder and the fetch reads it by the plugin folder rule.
	Plugin bool
}

// errRefMoved is a ref that pointed elsewhere when it was fetched than when it
// was listed.
var errRefMoved = errors.New("library: the repository changed while it was read; try again")

// ErrFetchOff is what Fetcher.Skills answers when the fetch has no git or no
// temp folder (a host without git): adding skills from a repository is off, and
// nothing else is. Service.Check passes it through unchanged.
var ErrFetchOff = errors.New("library: adding skills from a repository is off: this host has no usable git or fetch folder")

// errNotGroupGit refuses a Git the fetch cannot run in its own process group.
var errNotGroupGit = errors.New("library: the fetch runs only clone.ExecGit, whose whole process group it can kill")

// errOverCap is what a capped writer returns to stop git.
var errOverCap = errors.New("library: git printed more than the limit")

func refuseNoSkill() *Refusal { return &Refusal{Code: "no_skill", Text: NoSkillText} }

func refuseTooLarge(files, bytes int64) *Refusal {
	return &Refusal{Code: "too_large", Text: fmt.Sprintf(TooLargeFormat, files, bytes>>20)}
}

// capRefusal is the too_large refusal for a fetch that ran past a transfer or
// listing cap: the skill cap, or for a plugin fetch (P39) the plugin's own
// limits of files and bytes.
func (r *fetchRun) capRefusal() *Refusal { return capRefusal(r.lim, r.plugin) }

func capRefusal(lim Limits, plugin bool) *Refusal {
	if plugin {
		return refuseTooLarge(lim.PluginFiles, lim.PluginBytes)
	}
	return refuseTooLarge(lim.AddSkills*lim.SkillFiles, lim.FetchBytes)
}

func refuseUnsafe(reason string) *Refusal {
	return &Refusal{Code: "unsafe_content", Text: fmt.Sprintf(UnsafeFormat, reason), reason: reason}
}

// fetchEnvExtra is what every fetch git call adds to clone.CleanEnv, whose
// GIT_ALLOW_PROTOCOL becomes "https" (read before any config, so no config can
// allow another transport). CleanEnv itself already sets GIT_NO_REPLACE_OBJECTS
// and GIT_GRAFT_FILE, so replace refs and grafts never change what is read.
//   - GIT_ATTR_NOSYSTEM, GIT_LFS_SKIP_SMUDGE, GIT_LITERAL_PATHSPECS: no system
//     attributes, no LFS download, no pathspec magic.
//   - GIT_ALLOC_LIMIT: no single allocation over 64 MiB, so an object that
//     inflates far past what was transferred (a zlib or delta bomb) ends git
//     instead of the host's memory. Measured, git 2.39.5: a 292 KB pack made
//     index-pack and unpack-objects allocate 300 MB; with the limit they
//     stopped at 10 MB. 64 MiB is the transfer cap: a real object larger than
//     that cannot arrive whole anyway.
var fetchEnvExtra = []string{
	"GIT_ATTR_NOSYSTEM=1",
	"GIT_LFS_SKIP_SMUDGE=1",
	"GIT_LITERAL_PATHSPECS=1",
	"GIT_ALLOC_LIMIT=64m",
}

// fetchEnv is the whole environment of every git call of a fetch.
func (f Fetcher) fetchEnv() []string {
	env := clone.CleanEnv()
	env = setEnv(env, "GIT_ALLOW_PROTOCOL=https")
	env = append(env, fetchEnvExtra...)
	for _, kv := range f.testEnv {
		env = setEnv(env, kv)
	}
	return env
}

// setEnv replaces the variable kv names in env, or appends kv.
func setEnv(env []string, kv string) []string {
	key, _, _ := strings.Cut(kv, "=")
	for i, e := range env {
		if k, _, _ := strings.Cut(e, "="); k == key {
			env[i] = kv
			return env
		}
	}
	return append(env, kv)
}

// fetchFlags go before the subcommand of every git call of a fetch: no hooks,
// fsmonitor, attributes, commit-graph or automatic maintenance; https only
// (and through proxy, the fetch's own one-host CONNECT proxy, which dials only
// public addresses of the address's host); no redirect, credential, prompt,
// submodule or bundle URI; no signature program; every received object
// checked by fsck; one thread for index-pack, so a crafted pack takes one
// core, not all of them; a received pack is always kept as a pack (an unpack
// limit of 1), never exploded into loose objects, so the disk it takes stays
// within the transfer cap on any git. Command-line config beats the fetch repository's
// own.
func fetchFlags(proxy string) []string {
	return []string{
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.attributesFile=/dev/null",
		"-c", "core.commitGraph=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "http.followRedirects=false",
		"-c", "http.proxy=" + proxy, "-c", "http.sslVerify=true", "-c", "credential.helper=",
		"-c", "core.askPass=", "-c", "submodule.recurse=false", "-c", "fetch.recurseSubmodules=false",
		"-c", "transfer.bundleURI=false", "-c", "fetch.bundleURI=", "-c", "log.showSignature=false",
		"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "-c", "pack.threads=1",
		"-c", "fetch.unpackLimit=1", "-c", "transfer.unpackLimit=1",
	}
}

// fetchRun is one fetch (a Skills, Refs or Version call), made by begin.
type fetchRun struct {
	g     clone.StreamGit
	env   []string
	flags []string
	url   string
	lim   Limits
	repo  string // the fetch's own bare repository; every call runs in it

	// plugin is set by Fetcher.Plugin: a refusal for a fetch past a cap then
	// names the plugin's limits (P39), not the skill cap.
	plugin bool

	tmpRoot   string   // TmpRoot, absolute
	tr        *os.Root // a Root on tmpRoot, open until end
	stopProxy func() error
}

func (r *fetchRun) args(args []string) []string {
	return append(append([]string{}, r.flags...), args...)
}

func (r *fetchRun) run(ctx context.Context, args ...string) ([]byte, error) {
	return r.g.Run(ctx, r.repo, r.env, r.args(args)...)
}

func (r *fetchRun) stream(ctx context.Context, w io.Writer, args ...string) error {
	return r.g.Stream(ctx, r.repo, r.env, nil, w, r.args(args)...)
}

// begin starts one fetch of the repository a names: it refuses a host without
// git (ErrFetchOff) and a git it cannot run in its own process group, makes
// the fetch's own repository under TmpRoot, starts the one-host CONNECT proxy
// git reaches the network through (at most lim.FetchBytes), and runs init
// --bare in it. ctx must already carry the run's time bound (the caller
// applies lim.FetchTime first): the proxy ends with ctx at the latest. end
// stops the proxy and returns its error (egress.ErrTooLarge stands for the
// too_large refusal), then removes the repository; calling it again does
// nothing more. On an error, begin leaves nothing behind.
func (f Fetcher) begin(ctx context.Context, a Address, lim Limits) (r *fetchRun, end func() error, err error) {
	if f.Git == nil || f.TmpRoot == "" {
		return nil, nil, ErrFetchOff
	}
	sg, ok := f.Git.(clone.StreamGit)
	if !ok {
		return nil, nil, errors.New("library: the fetch needs a git that can stream")
	}
	switch g := f.Git.(type) {
	case clone.ExecGit:
		g.OwnGroup = true
		sg = g
	case *clone.ExecGit:
		c := *g
		c.OwnGroup = true
		sg = c
	default:
		// Fail closed: a wrapper (even one embedding ExecGit) would run git
		// without the process group, and a crafted pack's index-pack could
		// outlive the fetch.
		if !f.testAnyGit {
			return nil, nil, errNotGroupGit
		}
	}
	if f.TmpRoot == "" || a.Host == "" {
		return nil, nil, errors.New("library: the fetch needs a temp folder and a host")
	}

	tmpRoot, err := filepath.Abs(f.TmpRoot)
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return nil, nil, err
	}
	tr, err := os.OpenRoot(tmpRoot)
	if err != nil {
		return nil, nil, err
	}
	repo, err := os.MkdirTemp(tmpRoot, "fetch-")
	if err != nil {
		tr.Close()
		return nil, nil, err
	}

	// The one-host CONNECT proxy git reaches the network through. It ends as
	// soon as the network part is over, and with ctx at the latest.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		removeTemp(tr, repo)
		tr.Close()
		return nil, nil, err
	}
	pctx, pcancel := context.WithCancel(ctx)
	perr := make(chan error, 1)
	go func() { perr <- egress.ServeConnect(pctx, ln, a.Host, 443, f.Dialer, lim.FetchBytes) }()
	proxyDone := false
	var proxyErr error
	stopProxy := func() error {
		if !proxyDone {
			pcancel()
			proxyErr = <-perr
			proxyDone = true
		}
		return proxyErr
	}
	ended := false
	end = func() error {
		err := stopProxy()
		if !ended {
			ended = true
			removeTemp(tr, repo)
			tr.Close()
		}
		return err
	}

	r = &fetchRun{g: sg, env: f.fetchEnv(), flags: fetchFlags("http://" + ln.Addr().String()),
		url: GitURL(a), lim: lim, repo: repo, tmpRoot: tmpRoot, tr: tr, stopProxy: stopProxy}
	if f.testURL != nil {
		r.url = f.testURL(a)
	}
	// The repository is made first so every later call, ls-remote included,
	// runs inside it and never reads a repository the daemon's working folder
	// may be in (its url.*.insteadOf and http.<url>.* would apply; measured).
	if _, err := r.run(ctx, "init", "--bare", "-q", repo); err != nil {
		end()
		return nil, nil, err
	}
	return r, end, nil
}

// Skills fetches the repository a names, at the ref it names (or its highest
// release tag, or its default branch), and stages every skill found below
// a's folder in Found.Dir. A refusal (no skill, too large, unsafe content) is
// a *Refusal and leaves nothing behind; any other failure is a plain error and
// leaves nothing behind either.
func (f Fetcher) Skills(ctx context.Context, a Address) (found Found, err error) {
	lim := f.Limits.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, lim.FetchTime)
	defer cancel()
	r, end, err := f.begin(ctx, a, lim)
	if err != nil {
		return Found{}, err
	}
	defer end()
	p, commit, err := r.fetchCommit(ctx, a)
	if err != nil {
		return Found{}, err
	}

	tree, err := r.lsTree(ctx, commit)
	if err != nil {
		return Found{}, err
	}
	skills, err := r.chooseSkills(ctx, tree, p.path, a)
	if err != nil {
		return Found{}, err
	}

	dir, err := os.MkdirTemp(r.tmpRoot, "found-")
	if err != nil {
		return Found{}, err
	}
	defer func() {
		if err != nil {
			removeTemp(r.tr, dir)
		}
	}()
	if err := r.stage(ctx, dir, skills); err != nil {
		return Found{}, err
	}
	found = Found{Repo: repoAddress(a), Commit: commit, Tag: p.tag, Follows: p.follows, Dir: dir}
	for _, s := range skills {
		found.Skills = append(found.Skills, FoundSkill{Name: s.name, Path: s.dir})
	}
	return found, nil
}

// fetchCommit picks the ref a names and fetches it, shallow, into the run's
// repository: the one network step of every fetch (skills, a marketplace, a
// plugin). It returns the pick and the id of the fetched commit. A moved ref,
// a transfer past the byte cap, an object git cannot take: each is the error
// (or refusal) netErr makes of it.
func (r *fetchRun) fetchCommit(ctx context.Context, a Address) (refPick, string, error) {
	stopProxy := r.stopProxy
	p, err := r.pickRef(ctx, a)
	if err != nil {
		return refPick{}, "", netErr(err, stopProxy, r.capRefusal)
	}
	if _, err := r.run(ctx, "fetch", "--depth=1", "--no-tags", "--no-write-fetch-head",
		"--no-recurse-submodules", "--", r.url, "+"+p.ref+":"+fetchedRef); err != nil {
		return refPick{}, "", netErr(err, stopProxy, r.capRefusal)
	}
	if errors.Is(stopProxy(), egress.ErrTooLarge) {
		return refPick{}, "", r.capRefusal()
	}
	got, err := r.revParse(ctx, fetchedRef)
	if err != nil {
		return refPick{}, "", err
	}
	if got != p.sha {
		return refPick{}, "", errRefMoved
	}
	commit, err := r.revParse(ctx, fetchedRef+"^{commit}")
	if err != nil {
		return refPick{}, "", err
	}
	return p, commit, nil
}

// netErr turns a failed network step into the refusal it stands for: the
// proxy's byte cap, git's transfer fsck, or GIT_ALLOC_LIMIT. The two git
// texts are git 2.39.5's (measured); another git's wording only loses the
// specific words, never the refusal.
func netErr(err error, stopProxy func() error, tooLarge func() *Refusal) error {
	var ref *Refusal
	if errors.As(err, &ref) {
		return err
	}
	if errors.Is(stopProxy(), egress.ErrTooLarge) || strings.Contains(err.Error(), "attempting to allocate") {
		return tooLarge()
	}
	if strings.Contains(err.Error(), "fsck error") {
		return refuseUnsafe(reasonGitRefused)
	}
	return err
}

// removeTemp removes one of the fetch's own folders, a direct child of
// TmpRoot, through the Root on TmpRoot.
func removeTemp(tr *os.Root, dir string) {
	_ = tr.RemoveAll(filepath.Base(dir))
}

func (r *fetchRun) revParse(ctx context.Context, rev string) (string, error) {
	out, err := r.run(ctx, "rev-parse", "--verify", "--end-of-options", rev)
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out))
	if !commitRE.MatchString(sha) {
		return "", fmt.Errorf("library: rev-parse gave %q", sha)
	}
	return sha, nil
}

// refPick is the ref a fetch reads.
type refPick struct {
	ref, sha string // full ref name, and the id ls-remote gave for it
	tag      string // the tag's name when ref is a tag
	path     string // the folder to look in
	follows  Follows
}

// pickRef lists the remote's refs and picks the one to read: a browse
// address's longest branch or tag prefix, else the highest release tag, else
// the default branch.
func (r *fetchRun) pickRef(ctx context.Context, a Address) (refPick, error) {
	tags, _, err := r.lsRemote(ctx, []string{"--tags", "--refs"})
	if err != nil {
		return refPick{}, err
	}
	if a.Browse {
		heads, _, err := r.lsRemote(ctx, []string{"--heads"})
		if err != nil {
			return refPick{}, err
		}
		return browseRef(a.Remainder(), heads, tags)
	}
	if t, ok := highestRelease(tags); ok {
		name := strings.TrimPrefix(t.name, "refs/tags/")
		return refPick{ref: t.name, sha: t.sha, tag: name, follows: Follows{Kind: "tag", Name: name}}, nil
	}
	heads, symref, err := r.lsRemote(ctx, []string{"--symref"}, "HEAD")
	if err != nil {
		return refPick{}, err
	}
	var sha string
	for _, h := range heads {
		if h.name == "HEAD" {
			sha = h.sha
		}
	}
	if sha == "" {
		return refPick{}, refuseNoSkill() // an empty repository
	}
	if symref == "" {
		return refPick{}, errors.New("library: the repository does not name its default branch")
	}
	branch := strings.TrimPrefix(symref, "refs/heads/")
	return refPick{ref: symref, sha: sha, follows: Follows{Kind: "branch", Name: branch}}, nil
}

// browseRef splits a browse address's remainder ("<ref>/<path>") at its
// longest prefix that is a branch or a tag (a branch first, as the host's
// tree page does). A remainder whose first part looks like a commit id, full
// or abbreviated (and is no branch or tag), is refused, never fetched: a host such as github.com serves
// any commit of a fork network through the parent's address, so its content
// could show under the wrong repository's name. Any other remainder that
// starts with no ref finds no skill.
func browseRef(rem string, heads, tags []remoteRef) (refPick, error) {
	find := func(refs []remoteRef, prefix, name string) (remoteRef, bool) {
		for _, x := range refs {
			if x.name == prefix+name {
				return x, true
			}
		}
		return remoteRef{}, false
	}
	for end := len(rem); end > 0; end = strings.LastIndexByte(rem[:end], '/') {
		name, folder := rem[:end], strings.TrimPrefix(rem[end:], "/")
		if h, ok := find(heads, "refs/heads/", name); ok {
			return refPick{ref: h.name, sha: h.sha, path: folder, follows: Follows{Kind: "ref", Name: name}}, nil
		}
		if t, ok := find(tags, "refs/tags/", name); ok {
			return refPick{ref: t.name, sha: t.sha, tag: name, path: folder, follows: Follows{Kind: "ref", Name: name}}, nil
		}
	}
	if first, _, _ := strings.Cut(rem, "/"); commitLikeRE.MatchString(first) {
		return refPick{}, refuseUnsafe(reasonCommit)
	}
	return refPick{}, refuseNoSkill()
}

type remoteRef struct{ name, sha string }

// lsRemote runs one ls-remote (listRemote) and returns the refs it printed
// (only well-formed ones) and the target of a HEAD symref.
func (r *fetchRun) lsRemote(ctx context.Context, opts []string, patterns ...string) ([]remoteRef, string, error) {
	out, err := r.listRemote(ctx, opts, patterns...)
	if err != nil {
		return nil, "", err
	}
	refs, symref := parseRemote(out)
	return refs, symref, nil
}

// listRemote runs one ls-remote, at most ListTime long, and returns what it
// printed, at most listMaxBytes and listMaxLines; past either cap it is the
// too_large refusal.
func (r *fetchRun) listRemote(ctx context.Context, opts []string, patterns ...string) (string, error) {
	lctx, cancel := context.WithTimeout(ctx, r.lim.ListTime)
	defer cancel()
	args := append(append(append([]string{"ls-remote"}, opts...), "--", r.url), patterns...)
	out := &capWriter{max: listMaxBytes, maxLines: listMaxLines}
	if err := r.stream(lctx, out, args...); err != nil {
		if errors.Is(err, errOverCap) {
			return "", r.capRefusal()
		}
		return "", fmt.Errorf("library: listing the repository: %w", err)
	}
	return out.buf.String(), nil
}

// parseRemote reads an ls-remote listing: the well-formed refs (HEAD, a
// branch or a tag; never a peeled ^{} line, which validRef refuses) and the
// target of a HEAD symref.
func parseRemote(out string) ([]remoteRef, string) {
	var refs []remoteRef
	var symref string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "ref: "); ok {
			if target, name, _ := strings.Cut(rest, "\t"); name == "HEAD" && validRef(target, "refs/heads/") {
				symref = target
			}
			continue
		}
		sha, name, ok := strings.Cut(line, "\t")
		if !ok || !commitRE.MatchString(sha) {
			continue
		}
		if name == "HEAD" || validRef(name, "refs/heads/") || validRef(name, "refs/tags/") {
			refs = append(refs, remoteRef{name: name, sha: sha})
		}
	}
	return refs, symref
}

// validRef reports a full ref name under prefix that git would accept and
// that is plain ASCII, so it can go into a refspec as it is.
func validRef(name, prefix string) bool {
	short, ok := strings.CutPrefix(name, prefix)
	if !ok || short == "" || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c <= ' ' || c >= 0x7f || strings.IndexByte(`~^:?*[\`, c) >= 0 {
			return false
		}
	}
	for _, comp := range strings.Split(short, "/") {
		if strings.HasPrefix(comp, ".") || strings.HasSuffix(comp, ".lock") {
			return false
		}
	}
	return true
}

// commitLikeRE is a full or abbreviated commit id, as a browse address can
// name one.
var commitLikeRE = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

var releaseTagRE = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)$`)

// highestRelease is the tag whose name is a release version (v1.2.3 or 1.2.3,
// no pre-release part) with the highest numbers; equal numbers go to the
// greater name, so the pick never depends on the listing's order.
func highestRelease(tags []remoteRef) (remoteRef, bool) {
	var best remoteRef
	var bestNums []string
	for _, t := range tags {
		m := releaseTagRE.FindStringSubmatch(strings.TrimPrefix(t.name, "refs/tags/"))
		if m == nil {
			continue
		}
		if bestNums == nil || cmpNums(m[1:], bestNums) > 0 || (cmpNums(m[1:], bestNums) == 0 && t.name > best.name) {
			best, bestNums = t, m[1:]
		}
	}
	return best, bestNums != nil
}

// cmpNums compares version parts as numbers of any length.
func cmpNums(a, b []string) int {
	for i := range a {
		x, y := strings.TrimLeft(a[i], "0"), strings.TrimLeft(b[i], "0")
		if len(x) != len(y) {
			return len(x) - len(y)
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return 0
}

// treeEntry is one line of ls-tree -r -l.
type treeEntry struct {
	mode, typ, oid, path string
	size                 int64 // -1 for a gitlink
}

// lsTree lists every entry of the commit, with blob sizes.
func (r *fetchRun) lsTree(ctx context.Context, commit string) ([]treeEntry, error) {
	out := &capWriter{max: treeMaxBytes}
	if err := r.stream(ctx, out, "ls-tree", "-r", "-z", "-l", "--full-tree", commit); err != nil {
		if errors.Is(err, errOverCap) {
			return nil, r.capRefusal()
		}
		return nil, fmt.Errorf("library: listing the fetched files: %w", err)
	}
	var entries []treeEntry
	for _, rec := range strings.Split(out.buf.String(), "\x00") {
		if rec == "" {
			continue
		}
		meta, p, ok := strings.Cut(rec, "\t")
		fs := strings.Fields(meta)
		if !ok || len(fs) != 4 {
			return nil, fmt.Errorf("library: ls-tree printed %q", rec)
		}
		size := int64(-1)
		if fs[3] != "-" {
			n, err := strconv.ParseInt(fs[3], 10, 64)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("library: ls-tree printed %q", rec)
			}
			size = n
		}
		entries = append(entries, treeEntry{mode: fs[0], typ: fs[1], oid: fs[2], path: p, size: size})
	}
	return entries, nil
}

// skillDir is one skill folder found in the tree, with its entries.
type skillDir struct {
	dir   string // the folder's repository path, "" for the top
	name  string
	files []treeEntry
}

// chooseSkills finds the skill folders below base, refuses the whole check if
// any of them holds an unsafe shape or passes a limit, names them, and keeps
// those with a valid name no other skill shares.
//
// One bad folder refuses the whole check, including folders that would not
// have been offered (controller ruling, recorded for the founder): it is the
// safer rule, the refusal names the reason, and a user who wants the good
// skills can point a browse address at one of their folders.
func (r *fetchRun) chooseSkills(ctx context.Context, tree []treeEntry, base string, a Address) ([]skillDir, error) {
	dirs, err := findSkillDirs(ctx, tree, base, r.lim)
	if err != nil {
		return nil, err
	}
	var skills []skillDir
	for _, d := range dirs {
		s := skillDir{dir: d, files: entriesUnder(tree, d)}
		if reason := treeShape(s.dir, s.files); reason != "" {
			return nil, refuseUnsafe(reason)
		}
		var n, total int64
		for _, e := range s.files {
			n++
			total += e.size
			if e.size > r.lim.FileBytes {
				return nil, refuseTooLarge(r.lim.SkillFiles, r.lim.FileBytes)
			}
		}
		if n > r.lim.SkillFiles || total > r.lim.SkillBytes {
			return nil, refuseTooLarge(r.lim.SkillFiles, r.lim.SkillBytes)
		}
		skills = append(skills, s)
	}
	count := map[string]int{}
	for i := range skills {
		name, err := r.skillName(ctx, skills[i], a)
		if err != nil {
			return nil, err
		}
		skills[i].name = name
		count[name]++
	}
	var keep []skillDir
	var total int64
	for _, s := range skills {
		if !ValidName(s.name) || count[s.name] > 1 {
			continue
		}
		keep = append(keep, s)
		for _, e := range s.files {
			total += e.size
		}
	}
	if len(keep) == 0 {
		return nil, refuseNoSkill()
	}
	if total > r.lim.AddBytes {
		return nil, refuseTooLarge(r.lim.AddSkills*r.lim.SkillFiles, r.lim.AddBytes)
	}
	return keep, nil
}

// findSkillDirs lists the folders at most skillMaxDepth below base that hold
// an entry named SKILL.md (exact case, any mode: a linked SKILL.md is a skill
// the shape check then refuses). A folder inside another skill folder is part
// of that skill: the outermost wins. More than lim.AddSkills outermost folders
// is too_large, said as soon as the next one is found. Linear in the tree:
// each candidate looks up at most skillMaxDepth folders above it in the set of
// folders already taken (outermost first), and ctx is checked as it goes.
func findSkillDirs(ctx context.Context, tree []treeEntry, base string, lim Limits) ([]string, error) {
	type cand struct {
		rel   string // relative to base, "." for base itself
		depth int
	}
	var cands []cand
	for i, e := range tree {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		rel, ok := relTo(e.path, base)
		if !ok || path.Base(rel) != "SKILL.md" {
			continue
		}
		d := path.Dir(rel)
		depth := 0
		if d != "." {
			depth = strings.Count(d, "/") + 1
		}
		if depth <= skillMaxDepth {
			cands = append(cands, cand{d, depth})
		}
	}
	// Outermost first, so a folder is only ever inside one taken before it.
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].depth != cands[j].depth {
			return cands[i].depth < cands[j].depth
		}
		return cands[i].rel < cands[j].rel
	})
	taken := map[string]bool{}
	var out []string
	for i, c := range cands {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		inside := taken["."]
		for p := c.rel; !inside && p != "." && strings.Contains(p, "/"); {
			p = path.Dir(p)
			inside = taken[p]
		}
		if inside || taken[c.rel] {
			continue
		}
		taken[c.rel] = true
		out = append(out, joinRepo(base, c.rel))
		if int64(len(out)) > lim.AddSkills {
			return nil, refuseTooLarge(lim.AddSkills*lim.SkillFiles, lim.AddBytes)
		}
	}
	return out, nil
}

// relTo is p relative to the folder dir ("" for the top), and whether p is
// inside it.
func relTo(p, dir string) (string, bool) {
	if dir == "" {
		return p, true
	}
	rel, ok := strings.CutPrefix(p, dir+"/")
	return rel, ok && rel != ""
}

func joinRepo(base, d string) string {
	if d == "." {
		return base
	}
	if base == "" {
		return d
	}
	return base + "/" + d
}

func entriesUnder(tree []treeEntry, dir string) []treeEntry {
	var out []treeEntry
	for _, e := range tree {
		if leftOutFile(e.path) {
			continue
		}
		if _, ok := relTo(e.path, dir); ok {
			out = append(out, e)
		}
	}
	return out
}

// modeReason is the reason an entry of this mode is refused, or "" for a regular
// file.
func modeReason(mode string) string {
	switch mode {
	case "100644", "100755":
		return ""
	case "120000":
		return reasonSymlink
	case "160000":
		return reasonGitlink
	}
	return reasonOddFile
}

// leftOutFile is whether a file at this path is left out of what the Library
// copies, without refusing the skill or plugin: a .gitattributes (any case).
// It means nothing to the agent, and a copy that does not hold one cannot set
// git attributes (a filter, say) for any git that later reads the folder. Many
// real repositories hold one at their top (obra/superpowers does), so refusing
// it refused them whole.
func leftOutFile(p string) bool {
	return strings.EqualFold(path.Base(p), ".gitattributes")
}

// treeShape is the reason the folder dir (a skill's or a plugin's; "" for the
// top) with these entries is refused, or "": an entry that is not a regular
// file (a symlink, a gitlink, any other mode), a path shape pathShape refuses,
// a .gitattributes, or two paths (files or the folders above them) equal after
// lowercasing.
func treeShape(dir string, files []treeEntry) string {
	seen := map[string]string{}
	for _, e := range files {
		if reason := modeReason(e.mode); reason != "" {
			return reason
		}
		if reason := pathShape(e.path); reason != "" {
			return reason
		}
		rel, _ := relTo(e.path, dir)
		for p := rel; p != "."; p = path.Dir(p) {
			low := strings.ToLower(p)
			if o, ok := seen[low]; ok && o != p {
				return reasonCaseClash
			}
			seen[low] = p
		}
	}
	return ""
}

// pathShape is the reason a repository path is refused, or "": a backslash; a
// byte that is not printable ASCII; an empty, "." or ".." component; a
// component that is .git in any case (also with trailing dots or spaces, or
// its 8.3 short name), which a case- or dot-folding file system would read as
// git's own folder.
func pathShape(p string) string {
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '\\':
			return reasonBackslash
		case c < ' ' || c >= 0x7f:
			return reasonCharacters
		}
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return reasonEscape
		}
		low := strings.ToLower(strings.TrimRight(comp, ". "))
		if low == ".git" || low == "git~1" || strings.HasPrefix(low, ".git:") {
			return reasonGitDir
		}
	}
	return ""
}

// skillName is the name in SKILL.md's header, or else the folder's name (the
// repository's for a skill at the top).
func (r *fetchRun) skillName(ctx context.Context, s skillDir, a Address) (string, error) {
	var md treeEntry
	for _, e := range s.files {
		if rel, _ := relTo(e.path, s.dir); rel == "SKILL.md" {
			md = e
		}
	}
	var buf bytes.Buffer
	if err := r.stream(ctx, &limitWriter{w: &buf, max: r.lim.FileBytes}, "cat-file", "blob", md.oid); err != nil {
		return "", fmt.Errorf("library: reading %s: %w", md.path, err)
	}
	if name, ok := headerName(buf.Bytes()); ok {
		return name, nil
	}
	if s.dir != "" {
		return path.Base(s.dir), nil
	}
	return path.Base(strings.TrimSuffix(GitURL(a), ".git")), nil
}

// headerName is the name in a SKILL.md header, unquoted, read by frontMatter
// (the same reading the inventory takes its Extra settings from). A header
// that cannot be read, or has no name, gives none: the folder name is used,
// and BuildInventory then refuses an unreadable header.
func headerName(b []byte) (string, bool) {
	v, err := headerNameOf(b)
	return v, err == nil && v != ""
}

// headerNameOf is headerName with frontMatter's error: "" with no error is a
// header without a name.
func headerNameOf(b []byte) (string, error) {
	fields, err := frontMatter(b)
	if err != nil {
		return "", err
	}
	v := fields["name"]
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		v = v[1 : len(v)-1]
	}
	return v, nil
}

// stage writes every kept skill's files into dir/<name>/, as blobs, through an
// os.Root on dir: folders 0700, files 0600 (0700 when the mode was 100755),
// each file created new (O_EXCL, O_NOFOLLOW) and checked against its listed
// size. Nothing else is ever made: no link and no special file.
//
// One git reads every file (cat-file --batch): one process per file took a
// plugin at the file limit past FetchTime on a slow Mac (#478).
func (r *fetchRun) stage(ctx context.Context, dir string, skills []skillDir) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var files []stagedFile
	var ids strings.Builder
	for _, s := range skills {
		if err := root.Mkdir(s.name, 0o700); err != nil {
			return err
		}
		for _, e := range s.files {
			// The callers have checked both; an id goes to git as a line of its
			// input, so nothing but an id may be in it.
			if e.size > r.lim.FileBytes {
				return fmt.Errorf("library: reading %s: %w", e.path, errOverCap)
			}
			if e.size < 0 || !commitRE.MatchString(e.oid) {
				return fmt.Errorf("library: reading %s: not a file of the listing", e.path)
			}
			rel, _ := relTo(e.path, s.dir)
			files = append(files, stagedFile{dst: s.name + "/" + rel, e: e})
			ids.WriteString(e.oid + "\n")
		}
	}
	if len(files) == 0 {
		return nil
	}
	w := &blobWriter{root: root, files: files}
	return w.finish(r.g.Stream(ctx, r.repo, r.env, strings.NewReader(ids.String()), w, r.args([]string{"cat-file", "--batch", "--buffer"})...))
}

// stagedFile is one file stage writes: dst below the staging folder, and its
// entry in the tree.
type stagedFile struct {
	dst string
	e   treeEntry
}

// blobWriter reads the answer of `git cat-file --batch` for files, in their
// order, and writes each to its place below root. For every file the answer must
// be the line "<oid> blob <size>" of its listing, exactly that many bytes, and a
// newline; anything else is an error, which stops git. So no more is ever
// written than the listing said, whose sizes the limits were checked with.
type blobWriter struct {
	root  *os.Root
	files []stagedFile

	next int      // the file being read
	head []byte   // its header line so far
	out  *os.File // open while its bytes are being read
	left int64    // bytes of it still to come
	end  bool     // its bytes are done: the newline comes next
}

func (w *blobWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if w.next == len(w.files) {
			return 0, errors.New("git sent more than the files it was asked for")
		}
		f := w.files[w.next]
		switch {
		case w.end:
			if p[0] != '\n' {
				return 0, errors.New("git sent more bytes than its listing said")
			}
			p, w.end, w.head = p[1:], false, w.head[:0]
			w.next++
		case w.out == nil:
			want := fmt.Sprintf("%s blob %d\n", f.e.oid, f.e.size)
			k := min(len(p), len(want)-len(w.head))
			w.head = append(w.head, p[:k]...)
			p = p[k:]
			if !strings.HasPrefix(want, string(w.head)) {
				return 0, fmt.Errorf("git answered %q, its listing said %q", w.head, want)
			}
			if len(w.head) < len(want) {
				continue
			}
			if err := w.open(f); err != nil {
				return 0, err
			}
			w.left = f.e.size
			if w.left == 0 {
				if err := w.close(); err != nil {
					return 0, err
				}
			}
		default:
			k := min(int64(len(p)), w.left)
			if _, err := w.out.Write(p[:k]); err != nil {
				return 0, err
			}
			p, w.left = p[k:], w.left-k
			if w.left == 0 {
				if err := w.close(); err != nil {
					return 0, err
				}
			}
		}
	}
	return n, nil
}

func (w *blobWriter) open(f stagedFile) error {
	if err := w.root.MkdirAll(path.Dir(f.dst), 0o700); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if f.e.mode == "100755" {
		mode = 0o700
	}
	out, err := w.root.OpenFile(f.dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	w.out = out
	return err
}

// close ends the file being written; its newline is still to come.
func (w *blobWriter) close() error {
	err := w.out.Close()
	w.out, w.end = nil, true
	return err
}

// finish is the result of the whole read: err, what git's run returned, or an
// error when git ended before the last file was whole. It names the file that
// was being read, and leaves none open.
func (w *blobWriter) finish(err error) error {
	if w.out != nil {
		w.out.Close()
		w.out = nil
	}
	if w.next == len(w.files) {
		if err != nil {
			return fmt.Errorf("library: reading the files: %w", err)
		}
		return nil
	}
	if err == nil {
		err = fmt.Errorf("git ended after %d of %d files", w.next, len(w.files))
	}
	return fmt.Errorf("library: reading %s: %w", w.files[w.next].e.path, err)
}

// capWriter keeps what git prints, up to max bytes and (when set) maxLines
// lines; past either it returns errOverCap, which stops git.
type capWriter struct {
	buf      bytes.Buffer
	max      int
	maxLines int
	lines    int
}

func (c *capWriter) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		return 0, errOverCap
	}
	if c.maxLines > 0 {
		if c.lines += bytes.Count(p, []byte{'\n'}); c.lines > c.maxLines {
			return 0, errOverCap
		}
	}
	return c.buf.Write(p)
}

// limitWriter passes at most max bytes to w; past that it returns errOverCap,
// which stops git.
type limitWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n+int64(len(p)) > l.max {
		return 0, errOverCap
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}
