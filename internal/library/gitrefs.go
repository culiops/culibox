package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
		return RemoteRefs{}, netErr(err, r.stopProxy, lim)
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
// peel, a line <hex>\t<name>^{} sets Commit of the tag <name> only when that
// tag was listed before it and has no peeled line yet: a peeled line for a
// name not listed, before its tag, or a second one is ignored.
func parseRefs(out, prefix string, peel bool) []RemoteRef {
	var refs []RemoteRef
	at := map[string]int{}
	peeled := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		sha, name, ok := strings.Cut(line, "\t")
		if !ok || !commitRE.MatchString(sha) {
			continue
		}
		if base, isPeel := strings.CutSuffix(name, "^{}"); isPeel {
			if i, listed := at[base]; peel && listed && !peeled[base] {
				refs[i].Commit = sha
				peeled[base] = true
			}
			continue
		}
		if _, dup := at[name]; dup || !validRef(name, prefix) {
			continue
		}
		at[name] = len(refs)
		refs = append(refs, RemoteRef{Name: strings.TrimPrefix(name, prefix), Object: sha, Commit: sha})
	}
	return refs
}

// What Version answers when a branch follower's history does not prove the
// offer: ErrNotAncestor is a rewritten history (the warning, sticky until the
// entry is added again); ErrOfferGone drops that sighting, with no warning.
var (
	ErrNotAncestor = errors.New("library: the pinned version is not in the new version's history")
	ErrOfferGone   = errors.New("library: the offered version is no longer in the branch's history")
)

// The codes of the refusals Version adds to the fetch's own (a *Refusal, so a
// candidate that has them is blocked, not retried). The words the Library
// shows for them are the web's blocked reasons (Words W14), not Text.
const (
	RefusalSkillMoved   = "skill_moved"
	RefusalSkillRenamed = "skill_renamed"
)

// The ancestry walk of a branch follower reads at most ancestryMaxDepth
// commits from the fetched head, in steps of ancestrySteps (the last one cut
// to the bound), all within the one fetch's FetchTime and FetchBytes.
// Measured (design §22.7 item 1b): 500 commits of obra/superpowers cost
// 4.1 MiB in four fetches of about 1 to 1.6 s each.
const ancestryMaxDepth = 500

var ancestrySteps = []int{100, 200, 200}

// Version fetches the version w names and stages the skills of want (each an
// entry's name and folder) in Found.Dir/<name>/, as Skills stages them. w.Ref
// is fetched by name, shallow, through the same hardened fetch as Skills;
// nothing is ever fetched by commit id. The fetched ref must name w.Object and
// peel to w.Commit, else errRefMoved.
//
// For a branch follower (w.Ancestor set) the history is then read from that
// head, at most ancestryMaxDepth commits, until merge-base shows w.Offer in
// the head's history and w.Ancestor in w.Offer's. Only the walk from the
// branch's head brings commits in, and both are proven through the parents of
// the listed head, so a commit of a fork network cannot stand in. The pinned
// commit is judged first: w.Ancestor not found (the offer may have left with
// it), or not in w.Offer's history, is ErrNotAncestor; then w.Offer not found
// within the bound is ErrOfferGone. A walk that hits its bound is no proof.
//
// The tree read is w.Offer's. Each wanted folder must still hold exactly one
// skill, whose name is the entry's: else a *Refusal with Code
// RefusalSkillMoved or RefusalSkillRenamed. Every refusal of an add (unsafe
// content, too large) applies as it is. A refusal or an error leaves nothing
// behind.
func (f Fetcher) Version(ctx context.Context, a Address, w FetchWant, want []FoundSkill) (found Found, err error) {
	lim := f.Limits.withDefaults()
	if err := checkWant(w, want, lim); err != nil {
		return Found{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, lim.FetchTime)
	defer cancel()
	r, end, err := f.begin(ctx, a, lim)
	if err != nil {
		return Found{}, err
	}
	defer end()

	if err := r.fetchWant(ctx, w, "--depth=1"); err != nil {
		return Found{}, err
	}
	if w.Ancestor != "" {
		if err := r.proveHistory(ctx, w); err != nil {
			return Found{}, err
		}
	}
	if errors.Is(r.stopProxy(), egress.ErrTooLarge) {
		return Found{}, refuseTooLarge(lim.AddSkills*lim.SkillFiles, lim.FetchBytes)
	}

	tree, err := r.lsTree(ctx, w.Offer)
	if err != nil {
		return Found{}, err
	}
	var skills []skillDir
	var total int64
	for _, ws := range want {
		s, err := r.chooseEntrySkill(ctx, tree, ws, a)
		if err != nil {
			return Found{}, err
		}
		skills = append(skills, s)
		for _, e := range s.files {
			total += e.size
		}
	}
	if total > lim.AddBytes {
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
	names, paths := map[string]bool{}, map[string]bool{}
	for _, s := range want {
		if !ValidName(s.Name) || (s.Path != "" && pathShape(s.Path) != "") || names[s.Name] || paths[s.Path] {
			return bad("wants a skill with a bad or repeated name or folder")
		}
		names[s.Name], paths[s.Path] = true, true
	}
	return nil
}

// fetchWant fetches w.Ref by name into fetchedRef (depth is --depth=1 or a
// --deepen step) and checks it still names w.Object and peels to w.Commit:
// the walk only ever reads from the listed head.
func (r *fetchRun) fetchWant(ctx context.Context, w FetchWant, depth string) error {
	if _, err := r.run(ctx, "fetch", depth, "--no-tags", "--no-write-fetch-head",
		"--no-recurse-submodules", "--", r.url, "+"+w.Ref+":"+fetchedRef); err != nil {
		return netErr(err, r.stopProxy, r.lim)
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
// the head's history and w.Ancestor in w.Offer's, at most ancestryMaxDepth
// commits, or until the whole history is read.
func (r *fetchRun) proveHistory(ctx context.Context, w FetchWant) error {
	depth, steps := 1, ancestrySteps
	for {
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
		if !shallow || depth >= ancestryMaxDepth || len(steps) == 0 {
			switch {
			case !ancestorThere:
				return ErrNotAncestor
			case !offerIn:
				return ErrOfferGone
			}
			return ErrNotAncestor
		}
		step := min(steps[0], ancestryMaxDepth-depth)
		steps = steps[1:]
		if err := r.fetchWant(ctx, w, fmt.Sprintf("--deepen=%d", step)); err != nil {
			return err
		}
		depth += step
	}
}

// inHistory reports, in what was fetched so far: w.Offer in the head's
// history; w.Ancestor there at all; w.Ancestor in w.Offer's history.
func (r *fetchRun) inHistory(ctx context.Context, w FetchWant) (offerIn, ancestorThere, ancestorIn bool, err error) {
	if offerIn, err = r.hasCommit(ctx, w.Offer); err != nil {
		return
	}
	if offerIn && w.Offer != w.Commit {
		if offerIn, err = r.isAncestor(ctx, w.Offer, w.Commit); err != nil {
			return
		}
	}
	if ancestorThere, err = r.hasCommit(ctx, w.Ancestor); err != nil || !ancestorThere || !offerIn {
		return
	}
	ancestorIn, err = r.isAncestor(ctx, w.Ancestor, w.Offer)
	return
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
func (r *fetchRun) isAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := r.run(ctx, "merge-base", "--is-ancestor", a, b)
	if exitOne(err) {
		return false, nil
	}
	return err == nil, err
}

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
func exitOne(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 1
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
