package clone

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// LazyFetchHonoured reports whether the host git g honours GIT_NO_LAZY_FETCH,
// measured rather than read from its version: maintenance and distribution
// builds of older lines carry the variable (git 2.39.5 honours it, measured),
// so a version number cannot tell.
//
// The probe is a scratch repo in a new temp dir whose only remote is a promisor
// with an uploadpack command that creates a file, and whose URL is a path over
// the file transport, which the probe allows. A read of an object the repo
// lacks, with GIT_NO_LAZY_FETCH=1, runs that command only on a git that ignores
// the variable. When it does not run, a control read with GIT_NO_LAZY_FETCH=0
// must run it, or the probe returns an error ("cannot tell") rather than
// "honoured": a marker missing for another reason never passes as a safe git.
// The command is the probe's own and touches only the temp dir (0700, made by
// MkdirTemp), which is removed after; every call has the clean environment.
//
// On a git that ignores it, CuliBox's two host calls that read a copy's source
// through the file transport (fileOnlyEnv) could lazy-fetch from a promisor
// remote that source's config declares; checkOf then refuses such a source, and
// doctor says why.
func LazyFetchHonoured(ctx context.Context, g Git) (bool, error) {
	dir, err := os.MkdirTemp("", "culibox-lazyprobe-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	marker := filepath.Join(dir, "fetched")
	if strings.ContainsAny(marker, "'\n") {
		return false, fmt.Errorf("the temp dir %s has a character the probe cannot quote", dir)
	}
	repo := filepath.Join(dir, "repo")
	env := fileOnlyEnv()
	if _, err := g.Run(ctx, "", env, "init", "-q", "--template=", repo); err != nil {
		return false, err
	}
	for _, kv := range [][2]string{
		{"remote.origin.url", filepath.Join(dir, "none")},
		{"remote.origin.promisor", "true"},
		{"remote.origin.uploadpack", "touch '" + marker + "'; false"},
	} {
		if _, err := g.Run(ctx, repo, env, hardened("config", kv[0], kv[1])...); err != nil {
			return false, err
		}
	}
	// A missing object exits non-zero whether or not a fetch was tried; only
	// the marker tells.
	fetched := func(env []string) (bool, error) {
		_, _ = g.Run(ctx, repo, env, hardened("cat-file", "-e", strings.Repeat("0", 39)+"1")...)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		switch _, err := os.Lstat(marker); {
		case err == nil:
			return true, nil
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		default:
			return false, err
		}
	}
	switch did, err := fetched(env); {
	case err != nil:
		return false, err
	case did:
		return false, nil
	}
	// The control: the same read with lazy fetching on must run the command.
	// If it does not either (a git build that never fetches here, a marker that
	// cannot be written), a missing marker above proves nothing, and the probe
	// says it cannot tell rather than "honoured" (#372).
	on := slices.Clone(env)
	for i, kv := range on {
		if kv == "GIT_NO_LAZY_FETCH=1" {
			on[i] = "GIT_NO_LAZY_FETCH=0"
		}
	}
	switch did, err := fetched(on); {
	case err != nil:
		return false, err
	case !did:
		return false, errors.New("the probe's control run, with lazy fetching on, fetched nothing either, so this git's handling of GIT_NO_LAZY_FETCH cannot be told")
	}
	return true, nil
}
