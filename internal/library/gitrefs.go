package library

import (
	"context"
	"errors"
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
