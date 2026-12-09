package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/boxattest"
	"github.com/culiops/culibox/internal/boximagecheck"
)

// failLine is the whole "FAIL image: …" line for a failed provenance check: what
// went wrong, then the one step to take. The web page shows only the last FAIL line
// and at most boxSetupLineRunes runes of it, so the step comes last and the
// variable parts (a host, a minute count, a ref) are bounded.
//
// baked says the ref is the one built into the binary; pin is the ref that was
// checked; current is the ref to suggest instead (see currentPublished), used only
// when it is a published digest other than pin. The error's cause is never
// printed: the caller prints its bounded detail on its own line.
func failLine(err error, baked bool, pin, current string, now time.Time) string {
	const prefix = "FAIL image: "
	const checkFail = "could not check the image's build provenance: "
	const allow = "run `culibox box setup -allow-unverified-image`"

	subject := "this box_image"
	if baked {
		subject = "the published image"
	}
	retry := "retry later, or " + allow + " to go ahead without the check"

	var e *boxattest.Error
	if !errors.As(err, &e) {
		return prefix + checkFail + "unexpected answer from GitHub or Sigstore; " + retry
	}

	// What to do when the image itself is the problem: the three kinds that name
	// the image. Never the allow flag for a signer or a verify failure.
	imageStep := func(withAllow bool) string {
		switch {
		case baked:
			return "run `culibox box setup -rebuild` to build the image here instead"
		case boximage.ValidPublished(current) && current != pin:
			return fmt.Sprintf("set \"box_image\": \"%s\" in the config", current)
		case withAllow:
			return allow + " to pull it without the check"
		}
		return "remove box_image from the config to build the image here"
	}

	switch e.Kind {
	case boxattest.NoAttestation:
		what := "GitHub has no build provenance for " + subject
		if !baked {
			what += " (made before #356?)"
		}
		return prefix + what + "; " + imageStep(true)
	case boxattest.WrongSigner:
		return prefix + subject + "'s build provenance is not from culiops/culibox's box-image workflow on main; " + imageStep(false)
	case boxattest.Invalid:
		return prefix + subject + "'s build provenance does not verify; " + imageStep(false)
	case boxattest.Unreachable:
		return prefix + checkFail + hostName(e.Host) + " did not answer; " + retry
	case boxattest.RateLimited:
		what := "GitHub's API limit for this address is used up"
		if !e.Reset.IsZero() {
			// A wait of more than a day is not a count worth printing (and a far-future
			// Reset saturates Sub): the line then names no time.
			if d := e.Reset.Sub(now); d <= maxResetWait {
				n := int64(1)
				if d > 0 {
					n = int64(d / time.Minute)
					if d%time.Minute != 0 {
						n++
					}
				}
				unit := "minutes"
				if n == 1 {
					unit = "minute"
				}
				what += fmt.Sprintf(" for about %d more %s", n, unit)
			}
		}
		return prefix + checkFail + what + "; " + retry
	}
	return prefix + checkFail + "unexpected answer from GitHub or Sigstore; " + retry
}

// maxResetWait is the longest rate-limit wait that is printed as a count of minutes.
const maxResetWait = 24 * time.Hour

// hostShape is what a host:port may look like to be printed. Host is the host of the
// configured API or TUF mirror URL (api.go, trust.go), not a string the network
// chose; production values are api.github.com and tuf-repo-cdn.sigstore.dev. The
// pattern is a bound on the line's length, and "the server" is only for an odd
// configured host (an IPv6 literal, an underscore).
var hostShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,62}(:[0-9]{1,5})?$`)

func hostName(host string) string {
	if hostShape.MatchString(host) {
		return host
	}
	return "the server"
}

// currentPublished is the ref a failed check may suggest in place of the configured
// one: published when the binary carries one, else the registry ref the daily image
// check cached for this binary's Dockerfile, else "". Whoever prints it checks it
// with boximage.ValidPublished first (failLine does).
func currentPublished(published, dataDir string) string {
	if published != "" {
		return published
	}
	if dataDir == "" {
		return ""
	}
	c, err := boximagecheck.LoadCache(dataDir)
	if err != nil || c == nil || c.Hash != boximage.Hash() || c.Registry == nil {
		return ""
	}
	if !boximage.ValidPublished(c.Registry.Ref) {
		return ""
	}
	return c.Registry.Ref
}

// imageTrust is what the provenance check needs besides the ref: the one switch that
// skips it (-allow-unverified-image, never a config key), the data root that holds
// the Sigstore trust cache, and the ref to suggest when a pinned one fails (see
// currentPublished). The zero value checks, with no cache and no suggestion.
type imageTrust struct {
	allowUnverified bool
	dataDir         string
	current         string
}

const (
	// provenanceClientTimeout bounds each request the verifier makes (GitHub, TUF).
	provenanceClientTimeout = 30 * time.Second
	// provenanceTimeout bounds the whole check.
	provenanceTimeout = 2 * time.Minute
)

// newVerifier is boxattest.New; a variable so a test can make it fail.
var newVerifier = boxattest.New

// realImageProvenance checks ref's build provenance with boxattest.New's verifier:
// its client, API and trust root are never replaced. The Sigstore trust root is
// cached in <dataDir>/sigstore-tuf (no cache without a data root). A verifier that
// cannot be built is a failed check, reported like any other.
func realImageProvenance(ctx context.Context, ref, dataDir string) error {
	cacheDir := ""
	if dataDir != "" {
		cacheDir = filepath.Join(dataDir, "sigstore-tuf")
	}
	v, err := newVerifier(cacheDir, provenanceClientTimeout)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, provenanceTimeout)
	defer cancel()
	return v.Verify(ctx, ref)
}

// imageProvenance is the check verifyBeforePin runs: nil only when ref is published
// build provenance of this repository's box-image workflow. A variable so tests
// never reach the network (main_test.go replaces it).
var imageProvenance = realImageProvenance

// verifyBeforePin is the gate every path that would pin a published digest passes:
// it returns true when the image may be pulled or tagged, and false after printing
// why not. ref is the published digest (PublishedRepo@sha256:<hex>); baked says it
// is the one built into the binary, not a box_image the config chose.
//
// -allow-unverified-image skips the check, loudly. Any other outcome but a pass,
// whatever the cause, is false: the caller neither pulls nor tags nor builds.
//
// What the failure line may carry: the error's own bounded text (boxattest.Error's
// Error(), never its cause) through %q on a line of its own, cut to
// boxSetupLineRunes; then the FAIL line, which names the step and not the cause.
func verifyBeforePin(ctx context.Context, ref string, baked bool, t imageTrust, w io.Writer) bool {
	if t.allowUnverified {
		fmt.Fprintf(w, "WARN image: -allow-unverified-image: using %s without checking its build provenance\n", ref)
		return true
	}
	err := imageProvenance(ctx, ref, t.dataDir)
	if err == nil {
		fmt.Fprintf(w, "PASS image: %s has build provenance from culiops/culibox's box-image workflow on main\n", ref)
		return true
	}
	detail := fmt.Sprintf("image provenance: %q", err.Error())
	if r := []rune(detail); len(r) > boxSetupLineRunes {
		detail = string(r[:boxSetupLineRunes])
	}
	fmt.Fprintln(w, detail)
	fmt.Fprintln(w, failLine(err, baked, ref, t.current, time.Now()))
	return false
}

// newReleaseVerifier is boxattest.NewRelease; a variable so a test can see the
// arguments without a network.
var newReleaseVerifier = boxattest.NewRelease

// realReleaseProvenance checks that the release tarball with this digest
// ("sha256:<hex>") is build provenance of this repository's release workflow at tag.
// The Sigstore trust root is cached in <dataDir>/sigstore-tuf. The selfupgrade
// installer wraps whatever this returns as a provenance failure.
func realReleaseProvenance(ctx context.Context, tag, digest, dataDir string) error {
	v, err := newReleaseVerifier(filepath.Join(dataDir, "sigstore-tuf"), provenanceClientTimeout, tag)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, provenanceTimeout)
	defer cancel()
	return v.VerifyDigest(ctx, digest)
}
