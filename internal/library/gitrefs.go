package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/egress"
)

// RemoteRef is one branch or tag a source lists. Name is its short name
// ("main", "v1.2.0"), as Follows.Name and Version.Tag hold it. Object is what
// the ref names; Commit is the peeled commit: the ^{} line of an annotated
// tag, else Object (a branch, or a lightweight tag). Commit is not checked to
// be a commit: a tag of a tree lists the tree, and the fetch's ^{commit}
// refuses it.
type RemoteRef struct {
	Name, Object, Commit string
}

// RemoteRefs is what one check of a source lists. HeadBranch is the short name
// of the branch HEAD points at ("" when the source names none) and Head the
// commit HEAD lists ("" for an empty repository). Heads is listed only when
// asked for.
type RemoteRefs struct {
	HeadBranch  string
	Head        string
	Heads, Tags []RemoteRef
}

// Refs lists the source a names through the same hardened fetch as Skills
// (begin: environment, flags, own repository, one-host proxy), without
// fetching anything: ls-remote --symref of HEAD, ls-remote --tags (without
// --refs, so an annotated tag prints its peeled line), and ls-remote --heads
// only when wantHeads. Each listing is bounded as Skills' are (ListTime,
// listMaxBytes, listMaxLines); past a cap, or past the proxy's FetchBytes,
// the answer is the too_large refusal.
func (f Fetcher) Refs(ctx context.Context, a Address, wantHeads bool) (RemoteRefs, error) {
	lim := f.Limits.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, lim.FetchTime)
	defer cancel()
	r, end, err := f.begin(ctx, a, lim)
	if err != nil {
		return RemoteRefs{}, err
	}
	defer end()

	refs, err := r.listRefs(ctx, wantHeads)
	if err != nil {
		return RemoteRefs{}, netErr(err, r.stopProxy, r.capRefusal)
	}
	if errors.Is(end(), egress.ErrTooLarge) {
		return RemoteRefs{}, refuseTooLarge(lim.AddSkills*lim.SkillFiles, lim.FetchBytes)
	}
	return refs, nil
}

func (r *fetchRun) listRefs(ctx context.Context, wantHeads bool) (RemoteRefs, error) {
	var refs RemoteRefs
	out, err := r.listRemote(ctx, []string{"--symref"}, "HEAD")
	if err != nil {
		return RemoteRefs{}, err
	}
	// The same reading of HEAD as pickRef's, so a check sees the default
	// branch an add saw.
	listed, symref := parseRemote(out)
	for _, h := range listed {
		if h.name == "HEAD" {
			refs.Head = h.sha
		}
	}
	refs.HeadBranch = strings.TrimPrefix(symref, "refs/heads/")

	if out, err = r.listRemote(ctx, []string{"--tags"}); err != nil {
		return RemoteRefs{}, err
	}
	refs.Tags = parseRefs(out, "refs/tags/", true)
	if wantHeads {
		if out, err = r.listRemote(ctx, []string{"--heads"}); err != nil {
			return RemoteRefs{}, err
		}
		refs.Heads = parseRefs(out, "refs/heads/", false)
	}
	return refs, nil
}

// parseRefs reads the refs under prefix of an ls-remote listing, in its
// order. A line counts only as <40|64 lower-case hex>\t<a name validRef
// accepts>; a name listed again is ignored (the first listing stands). With
// peel, a line <hex>\t<name>^{} sets Commit of the tag <name> only when it
// comes directly after the line that listed that tag (as git prints it) and
// its hash has the same length: a peeled line for a name not listed, one
// after any other line (another tag's, a repeated listing, a line that does
// not count), a second one, or one of another hash length is ignored.
func parseRefs(out, prefix string, peel bool) []RemoteRef {
	var refs []RemoteRef
	at := map[string]int{}
	last := -1 // the ref the previous line listed, or -1
	for _, line := range strings.Split(out, "\n") {
		prev := last
		last = -1
		sha, name, ok := strings.Cut(line, "\t")
		if !ok || !commitRE.MatchString(sha) {
			continue
		}
		if base, isPeel := strings.CutSuffix(name, "^{}"); isPeel {
			if i, listed := at[base]; peel && listed && i == prev && len(sha) == len(refs[i].Object) {
				refs[i].Commit = sha
			}
			continue
		}
		if _, dup := at[name]; dup || !validRef(name, prefix) {
			continue
		}
		at[name] = len(refs)
		last = len(refs)
		refs = append(refs, RemoteRef{Name: strings.TrimPrefix(name, prefix), Object: sha, Commit: sha})
	}
	return refs
}

// What Version answers when a branch follower's history does not prove the
// offer. ErrNotAncestor is a rewritten history, said only after the whole
// history was read (the warning, sticky until the entry is added again).
// ErrOfferGone drops that sighting, with no warning. ErrNotProven is a walk
// that ended (transfer cap, time, step bound) before it proved anything
// either way: never a warning (Update.FetchFailed blocks the candidate with
// BlockedNotProven, which a newer candidate clears).
var (
	ErrNotAncestor = errors.New("library: the pinned version is not in the new version's history")
	ErrOfferGone   = errors.New("library: the offered version is no longer in the branch's history")
	ErrNotProven   = errors.New("library: the new version's history could not be read far enough to check it")
)

// The codes of the refusals Version adds to the fetch's own (a *Refusal, so a
// candidate that has them is blocked, not retried). The words the Library
// shows for them are the web's blocked reasons (Words W14), not Text.
const (
	RefusalSkillMoved   = "skill_moved"
	RefusalSkillRenamed = "skill_renamed"
	// RefusalPluginMoved, RefusalPluginRenamed and RefusalPluginElsewhere are
	// the plugin's: its folder is gone or the marketplace points elsewhere, its
	// name is another, or the marketplace now keeps it in another repository.
	RefusalPluginMoved     = "plugin_moved"
	RefusalPluginRenamed   = "plugin_renamed"
	RefusalPluginElsewhere = "plugin_elsewhere"
	// RefusalPluginUnlisted: the plugin's marketplace no longer lists it and its
	// folder has no plugin.json of its own.
	RefusalPluginUnlisted = "plugin_unlisted"
)

// The ancestry walk of a branch follower deepens the fetch in growing steps
// (deepenStep: 100, 200, 400, ... 6400, then 6400 each) until both commits
// are proven, the whole history is read, or the run's FetchBytes (64 MiB) or
// FetchTime (60 s) ends it; maxDeepens only bounds the loop. The plan's
// 500-commit bound was replaced (controller ruling, Task 6 review): measured,
// 612 commits of obra/superpowers cost 4.1 MiB (design §22.7 item 1b), while
// a busy repository (pbakaus/impeccable, about 71 commits a day) puts a
// 14-day-old sighting about 1000 commits deep. The byte and time caps are
// what bound the cost.
const maxDeepens = 32

func deepenStep(i int) int { return 100 << min(i, 6) }

// Version fetches the version w names and stages the skills of want (each an
// entry's name and folder) in Found.Dir/<name>/, as Skills stages them. w.Ref
// is fetched by name, shallow, through the same hardened fetch as Skills;
// nothing is ever fetched by commit id. The fetched ref must name w.Object and
// peel to w.Commit, else errRefMoved.
//
// For a branch follower (w.Ancestor set) the history is then read from that
// head, deeper step by step, until merge-base shows w.Offer in the head's
// history and w.Ancestor in w.Offer's. Only the walk from the branch's head
// brings commits in, and both are proven through the parents of the listed
// head, so a commit of a fork network cannot stand in; a commit object the
// remote sent that is not in the head's history counts as not there. Once
// the whole history is read (wholeHistoryVerdict): w.Ancestor not in the
// head's history (the offer may have left with it) is ErrNotAncestor; else
// w.Offer not in it, or older than w.Ancestor, is ErrOfferGone, and w.Offer
// on a side line without w.Ancestor is ErrNotAncestor. w.Offer not there is
// ErrOfferGone earlier too, as soon as the history read is enough to say so:
// w.Ancestor in the head's history and every commit not read yet older than
// it, so no newer commit is missing. A
// walk ended by the transfer cap, the time limit or maxDeepens with either
// commit unproven is ErrNotProven.
//
// The tree read is w.Offer's. Each wanted folder must still hold exactly one
// skill, whose name is the entry's: else a *Refusal with Code
// RefusalSkillMoved or RefusalSkillRenamed. Every refusal of an add (unsafe
// content, too large) applies as it is. Only Name, Path and Plugin of want are
// read; Inventory is ignored. A want of plugins (Plugin set, none of them a
// skill) reads each folder by the plugin rule (chooseEntryPlugin). A refusal
// or an error leaves nothing behind.
func (f Fetcher) Version(ctx context.Context, a Address, w FetchWant, want []FoundSkill) (found Found, err error) {
	lim := f.Limits.withDefaults()
	if err := checkWant(w, want, lim); err != nil {
		return Found{}, err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, lim.FetchTime)
	defer cancel()
	r, end, err := f.begin(ctx, a, lim)
	if err != nil {
		return Found{}, err
	}
	defer end()
	plugins := slices.ContainsFunc(want, func(ws FoundSkill) bool { return ws.Plugin })
	r.plugin = plugins

	if err := r.fetchWant(ctx, w, "--depth=1"); err != nil {
		return Found{}, err
	}
	if w.Ancestor != "" {
		if err := r.proveHistory(ctx, parent, w, f.maxDeepens()); err != nil {
			return Found{}, err
		}
	}
	if errors.Is(r.stopProxy(), egress.ErrTooLarge) {
		return Found{}, r.capRefusal()
	}

	tree, err := r.lsTree(ctx, w.Offer)
	if err != nil {
		return Found{}, err
	}
	idx := indexTree(tree)
	var skills []skillDir
	var total int64
	for _, ws := range want {
		var s skillDir
		var err error
		if plugins {
			s, err = r.chooseEntryPlugin(ctx, tree, idx, ws, a)
		} else {
			s, err = r.chooseEntrySkill(ctx, tree, ws, a)
		}
		if err != nil {
			return Found{}, err
		}
		skills = append(skills, s)
		for _, e := range s.files {
			total += e.size
		}
	}
	// A plugin is bounded by its own limits (chooseEntryPlugin), one by one.
	if !plugins && total > lim.AddBytes {
		return Found{}, refuseTooLarge(lim.AddSkills*lim.SkillFiles, lim.AddBytes)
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
	found = Found{Repo: repoAddress(a), Commit: w.Offer, Tag: w.Tag, Dir: dir}
	for _, s := range skills {
		found.Skills = append(found.Skills, FoundSkill{Name: s.name, Path: s.dir})
	}
	return found, nil
}

// checkWant refuses, before any git runs, a want whose parts would not go
// into a git command as they are: a ref outside refs/heads/ or refs/tags/ or
// one validRef refuses, an id that is not a full commit id, a tag want whose
// offer is not its commit or that names a pinned commit, a branch want with
// no pinned commit, and wanted skills that are none, too many, a name or a
// folder twice, a bad name or a folder pathShape refuses.
func checkWant(w FetchWant, want []FoundSkill, lim Limits) error {
	bad := func(why string) error { return fmt.Errorf("library: a version to fetch %s", why) }
	ids := []string{w.Object, w.Commit, w.Offer}
	if w.Ancestor != "" {
		ids = append(ids, w.Ancestor)
	}
	for _, id := range ids {
		if !commitRE.MatchString(id) {
			return bad("names an id that is not a full commit id")
		}
	}
	switch {
	case validRef(w.Ref, "refs/tags/"):
		if w.Tag != strings.TrimPrefix(w.Ref, "refs/tags/") || w.Ancestor != "" || w.Offer != w.Commit {
			return bad("is a tag that does not offer its own commit")
		}
	case validRef(w.Ref, "refs/heads/"):
		if w.Tag != "" || w.Ancestor == "" || w.Ancestor == w.Offer {
			return bad("is a branch head with no pinned commit to prove")
		}
	default:
		return bad("names no branch or tag")
	}
	if len(want) == 0 || int64(len(want)) > lim.AddSkills {
		return bad("wants no skill, or too many")
	}
	if n := countPlugins(want); n != 0 && n != len(want) {
		return bad("wants a plugin and a skill together")
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for _, s := range want {
		if !ValidName(s.Name) || (s.Path != "" && pathShape(s.Path) != "") || names[s.Name] || paths[s.Path] {
			return bad("wants a skill with a bad or repeated name or folder")
		}
		names[s.Name], paths[s.Path] = true, true
	}
	return nil
}

func countPlugins(want []FoundSkill) int {
	n := 0
	for _, ws := range want {
		if ws.Plugin {
			n++
		}
	}
	return n
}

// fetchWant fetches w.Ref by name into fetchedRef (depth is --depth=1 or a
// --deepen step) and checks it still names w.Object and peels to w.Commit:
// the walk only ever reads from the listed head.
func (r *fetchRun) fetchWant(ctx context.Context, w FetchWant, depth string) error {
	if _, err := r.run(ctx, "fetch", depth, "--no-tags", "--no-write-fetch-head",
		"--no-recurse-submodules", "--", r.url, "+"+w.Ref+":"+fetchedRef); err != nil {
		return netErr(err, r.stopProxy, r.capRefusal)
	}
	got, err := r.revParse(ctx, fetchedRef)
	if err != nil {
		return err
	}
	if got != w.Object {
		return errRefMoved
	}
	if got, err = r.revParse(ctx, fetchedRef+"^{commit}"); err != nil {
		return err
	}
	if got != w.Commit {
		return errRefMoved
	}
	return nil
}

// proveHistory deepens the fetch of w.Ref step by step until w.Offer is in
// the head's history and w.Ancestor in w.Offer's, or until the history read
// answers otherwise (see Version). A deepen step ended by the run's time
// limit or transfer cap, or the last of steps, is ErrNotProven; parent
// cancelled (a shutdown) is parent's error, never a verdict.
func (r *fetchRun) proveHistory(ctx, parent context.Context, w FetchWant, steps int) error {
	for i := 0; ; i++ {
		offerIn, ancestorThere, ancestorIn, err := r.inHistory(ctx, w)
		if err != nil {
			return err
		}
		if offerIn && ancestorIn {
			return nil
		}
		shallow, err := r.isShallow(ctx)
		if err != nil {
			return err
		}
		if !shallow {
			return r.wholeHistoryVerdict(ctx, w, offerIn, ancestorThere)
		}
		if !offerIn && ancestorThere {
			gone, err := r.nothingNewerMissing(ctx, w)
			if err != nil {
				return err
			}
			if gone {
				return ErrOfferGone
			}
		}
		if i >= steps {
			return ErrNotProven
		}
		if err := r.fetchWant(ctx, w, fmt.Sprintf("--deepen=%d", deepenStep(i))); err != nil {
			var ref *Refusal
			switch {
			case parent.Err() != nil:
				return parent.Err()
			case ctx.Err() != nil, errors.As(err, &ref) && ref.Code == "too_large":
				return ErrNotProven
			}
			return err
		}
	}
}

// wholeHistoryVerdict is the answer once the whole history was read and the
// offer is not proven. The pinned commit not in the head's history is a
// rewritten history: ErrNotAncestor. With the pin in the head's history,
// the history is intact, and an offer that is not in it, or is in the pin's
// own history (older than the pin), is ErrOfferGone: the same answer the
// walk gives earlier when a long history is cut below the pin
// (nothingNewerMissing), so the verdict does not depend on the history's
// length. An offer in the head's history beside the pin (a side line merged
// later) has a history without the pin: ErrNotAncestor.
func (r *fetchRun) wholeHistoryVerdict(ctx context.Context, w FetchWant, offerIn, ancestorThere bool) error {
	switch {
	case !ancestorThere:
		return ErrNotAncestor
	case !offerIn:
		return ErrOfferGone
	}
	older, err := r.isAncestor(ctx, w.Offer, w.Ancestor)
	if err != nil {
		return err
	}
	if older {
		return ErrOfferGone
	}
	return ErrNotAncestor
}

// nothingNewerMissing reports whether no commit newer than w.Ancestor can be
// missing from what was read: w.Ancestor is in the head's history and every
// shallow boundary (the commits whose parents were not read) is w.Ancestor
// or in its history, so everything not read is older than it. Then an offer
// that is a later head of the branch would have been read. More than
// maxBoundaries boundaries answers false (read deeper instead).
func (r *fetchRun) nothingNewerMissing(ctx context.Context, w FetchWant) (bool, error) {
	if in, err := r.isAncestor(ctx, w.Ancestor, w.Commit); err != nil || !in {
		return false, err
	}
	f, err := r.tr.Open(filepath.Base(r.repo) + "/shallow")
	if err != nil {
		return false, err
	}
	b, err := io.ReadAll(io.LimitReader(f, (maxBoundaries+1)*66))
	f.Close()
	if err != nil {
		return false, err
	}
	lines := strings.Fields(string(b))
	if len(lines) == 0 || len(lines) > maxBoundaries {
		return false, nil
	}
	for _, c := range lines {
		if !commitRE.MatchString(c) {
			return false, nil
		}
		if in, err := r.isAncestor(ctx, c, w.Ancestor); err != nil || !in {
			return false, err
		}
	}
	return true, nil
}

// maxBoundaries bounds the merge-base calls of nothingNewerMissing: a linear
// history has one boundary.
const maxBoundaries = 16

// inHistory reports, in what was fetched so far: w.Offer in the head's
// history; w.Ancestor in the head's history; w.Ancestor in w.Offer's
// history. A commit object that is there but not in the head's history (a
// remote may send an unreferenced copy of the pin) counts as not there.
func (r *fetchRun) inHistory(ctx context.Context, w FetchWant) (offerIn, ancestorThere, ancestorIn bool, err error) {
	if offerIn, err = r.inHead(ctx, w, w.Offer); err != nil {
		return
	}
	if ancestorThere, err = r.inHead(ctx, w, w.Ancestor); err != nil || !ancestorThere || !offerIn {
		return
	}
	ancestorIn, err = r.isAncestor(ctx, w.Ancestor, w.Offer)
	return
}

// inHead reports whether the commit c is in the fetched repository and in
// the history of the head w.Commit (or is it).
func (r *fetchRun) inHead(ctx context.Context, w FetchWant, c string) (bool, error) {
	there, err := r.hasCommit(ctx, c)
	if err != nil || !there || c == w.Commit {
		return there, err
	}
	return r.isAncestor(ctx, c, w.Commit)
}

// hasCommit reports whether the commit c (a full commit id) is in the fetch's
// repository.
func (r *fetchRun) hasCommit(ctx context.Context, c string) (bool, error) {
	out, err := r.run(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", c+"^{commit}")
	if exitOne(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == c, nil
}

// isAncestor reports whether commit a is in b's history (or is b), both full
// commit ids, by the parents fetched so far.
//
// A newer git ends merge-base with status 128 ("Could not read <id>") when a
// walk meets a commit whose parent is not in the repository and is not a
// shallow boundary, which is what an unreferenced copy of a commit that the
// remote sent looks like; an older git says "no" (status 1). Both mean a is
// not in b's history. So a status 128 is asked again by listing b's history
// alone (every commit there has its parents, or is a shallow boundary) and
// looking for a in it, read as a stream that stops git at the line of a, so
// the listing has no size of its own (the run's time limit bounds it). A
// status 128 that the listing does not clear (a bad id, a broken repository)
// stays the error it was.
func (r *fetchRun) isAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := r.run(ctx, "merge-base", "--is-ancestor", a, b)
	if exitOne(err) {
		return false, nil
	}
	if exitCode(err) != 128 {
		return err == nil, err
	}
	f := &lineFinder{want: a}
	switch lerr := r.stream(ctx, f, "rev-list", b); {
	case errors.Is(lerr, errLineFound):
		return true, nil
	case lerr != nil:
		return false, err
	}
	return f.lastIs(), nil
}

// errLineFound is what a lineFinder's Write answers once its line went by:
// the stream stops git and returns it.
var errLineFound = errors.New("library: the line was found")

// lineFinder looks for one line in a stream, keeping at most the part of a
// line not ended yet.
type lineFinder struct {
	want string
	tail []byte
}

func (l *lineFinder) Write(p []byte) (int, error) {
	data := append(l.tail, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		if string(data[:i]) == l.want {
			return len(p), errLineFound
		}
		data = data[i+1:]
	}
	l.tail = append([]byte(nil), data...)
	return len(p), nil
}

// lastIs reports whether the last line, which no newline ended, is the one.
func (l *lineFinder) lastIs() bool { return string(l.tail) == l.want }

// isShallow reports whether the fetch's repository still lacks some of the
// history (false once the walk has read all of it).
func (r *fetchRun) isShallow(ctx context.Context) (bool, error) {
	out, err := r.run(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(out)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("library: rev-parse --is-shallow-repository gave %q", out)
}

// exitOne reports git ending with status 1 (git's "no" for rev-parse --verify
// --quiet and merge-base --is-ancestor).
func exitOne(err error) bool { return exitCode(err) == 1 }

// exitCode is the exit status of a git that ran and failed, else -1.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// chooseEntrySkill is the skill of one entry in the fetched tree: the folder
// must hold exactly one skill (chooseSkills, every refusal of an add) and its
// name must be the entry's.
func (r *fetchRun) chooseEntrySkill(ctx context.Context, tree []treeEntry, want FoundSkill, a Address) (skillDir, error) {
	moved := &Refusal{Code: RefusalSkillMoved, Text: "library: the skill " + want.Name + " is no longer in the folder it was added from"}
	renamed := &Refusal{Code: RefusalSkillRenamed, Text: "library: the skill " + want.Name + " has another name now"}
	skills, err := r.chooseSkills(ctx, tree, want.Path, a)
	var ref *Refusal
	if errors.As(err, &ref) && ref.Code == "no_skill" {
		// chooseSkills keeps no skill with a name that is not valid.
		md := joinRepo(want.Path, "SKILL.md")
		if slices.ContainsFunc(tree, func(e treeEntry) bool { return e.path == md }) {
			return skillDir{}, renamed
		}
		return skillDir{}, moved
	}
	if err != nil {
		return skillDir{}, err
	}
	if len(skills) != 1 || skills[0].dir != want.Path {
		return skillDir{}, moved
	}
	if skills[0].name != want.Name {
		return skillDir{}, renamed
	}
	return skills[0], nil
}

// chooseEntryPlugin is the plugin of one entry in the fetched tree, read by the
// rule of Fetcher.Plugin: the folder must still hold the plugin's files and its
// name must be the entry's. When the repository's top holds a marketplace that
// lists the entry's name, the listing decides first: the same folder and no
// reason (another repository, parts it adds, a source CuliBox cannot read, a
// name it cannot use) or the update is refused. A marketplace that does not
// list the name leaves the folder to its own plugin.json (the entry may have
// been added from the folder's address, or the marketplace dropped it). Refusals
// carry RefusalPluginMoved, RefusalPluginRenamed or RefusalPluginElsewhere; the
// shapes and limits are an add's, with the plugin's own caps.
func (r *fetchRun) chooseEntryPlugin(ctx context.Context, tree []treeEntry, idx map[string]treeEntry, want FoundSkill, a Address) (skillDir, error) {
	moved := &Refusal{Code: RefusalPluginMoved, Text: "library: the plugin " + want.Name + " is no longer in the folder it was added from"}
	renamed := &Refusal{Code: RefusalPluginRenamed, Text: "library: the plugin " + want.Name + " has another name now"}
	listed := false
	if _, ok := idx[marketPath]; ok {
		_, plugins, err := r.readMarket(ctx, idx)
		if err != nil {
			return skillDir{}, err
		}
		var mp *MarketPlugin
		folderTaken := false
		for i := range plugins {
			switch {
			case plugins[i].Name == want.Name:
				mp = &plugins[i]
			case plugins[i].local && plugins[i].Reason == "" && plugins[i].Dir == want.Path:
				folderTaken = true
			}
		}
		switch {
		case mp != nil && mp.Reason != "" && mp.other:
			return skillDir{}, &Refusal{Code: RefusalPluginElsewhere, Text: mp.Reason}
		case mp != nil && mp.Reason != "":
			return skillDir{}, refuseUnsafe(mp.plain)
		case mp != nil && mp.Dir != want.Path:
			return skillDir{}, moved
		case mp != nil:
			listed = true
		case folderTaken:
			return skillDir{}, renamed
		}
	}
	files := entriesUnder(tree, want.Path)
	if len(files) == 0 {
		return skillDir{}, moved
	}
	if _, ok := idx[path.Join(want.Path, pluginJSONPath)]; !ok && !listed {
		if _, market := idx[marketPath]; market {
			return skillDir{}, &Refusal{Code: RefusalPluginUnlisted, Text: "library: the plugin " + want.Name + " is no longer listed in its marketplace"}
		}
		return skillDir{}, moved
	}
	if reason := treeShape(want.Path, files); reason != "" {
		return skillDir{}, refuseUnsafe(reason)
	}
	var total int64
	for _, e := range files {
		total += e.size
		if e.size > r.lim.FileBytes {
			return skillDir{}, refuseTooLarge(r.lim.PluginFiles, r.lim.FileBytes)
		}
	}
	if int64(len(files)) > r.lim.PluginFiles || total > r.lim.PluginBytes {
		return skillDir{}, refuseTooLarge(r.lim.PluginFiles, r.lim.PluginBytes)
	}
	name, err := r.pluginName(ctx, idx, want.Path, want.Name, a)
	var ref *Refusal
	if errors.As(err, &ref) && ref.Code == "unsafe_content" && (ref.reason == reasonPluginMismatch || ref.reason == reasonPluginName) {
		return skillDir{}, renamed
	}
	if err != nil {
		return skillDir{}, err
	}
	return skillDir{dir: want.Path, name: name, files: files}, nil
}
