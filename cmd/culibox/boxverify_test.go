package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/boxattest"
	"github.com/culiops/culibox/internal/boximagecheck"
	"github.com/culiops/culibox/internal/boxregistry"
)

func verifyRef(c string) string {
	return boximage.PublishedRepo + "@sha256:" + strings.Repeat(c, 64)
}

var verifyNow = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)

const (
	stepRebuild    = "run `culibox box setup -rebuild` to build the image here instead"
	stepAllow      = "run `culibox box setup -allow-unverified-image` to pull it without the check"
	stepRemove     = "remove box_image from the config to build the image here"
	stepRetryLater = "retry later, or run `culibox box setup -allow-unverified-image` to go ahead without the check"
)

func TestFailLineSteps(t *testing.T) {
	pin, other := verifyRef("a"), verifyRef("b")
	now := verifyNow
	type row struct {
		name  string
		err   error
		baked bool
		cur   string
		want  []string // every one is a substring; the last one is the step and ends the line
		not   []string
	}
	subj := func(baked bool) string {
		if baked {
			return "the published image"
		}
		return "this box_image"
	}
	var rows []row
	for _, baked := range []bool{true, false} {
		for _, cur := range []string{"", other, pin} {
			name := fmt.Sprintf("baked=%v/cur=%.8s", baked, cur)
			s := subj(baked)
			step := func(k boxattest.Kind) string {
				switch {
				case baked:
					return stepRebuild
				case cur != "" && cur != pin:
					return fmt.Sprintf("set \"box_image\": \"%s\" in the config", cur)
				case k == boxattest.NoAttestation:
					return stepAllow
				}
				return stepRemove
			}
			na := "GitHub has no build provenance for " + s
			if !baked {
				na += " (made before #356?)"
			}
			rows = append(rows,
				row{name + "/no-attestation", &boxattest.Error{Kind: boxattest.NoAttestation}, baked, cur,
					[]string{"FAIL image: " + na, step(boxattest.NoAttestation)}, nil},
				row{name + "/wrong-signer", &boxattest.Error{Kind: boxattest.WrongSigner}, baked, cur,
					[]string{"FAIL image: " + s + "'s build provenance is not from culiops/culibox's box-image workflow on main", step(boxattest.WrongSigner)},
					[]string{"-allow-unverified-image"}},
				row{name + "/invalid", &boxattest.Error{Kind: boxattest.Invalid}, baked, cur,
					[]string{"FAIL image: " + s + "'s build provenance does not verify", step(boxattest.Invalid)},
					[]string{"-allow-unverified-image"}},
				row{name + "/unreachable", &boxattest.Error{Kind: boxattest.Unreachable, Host: "api.github.com:443"}, baked, cur,
					[]string{"FAIL image: could not check the image's build provenance: api.github.com:443 did not answer", stepRetryLater}, nil},
				row{name + "/rate-limited", &boxattest.Error{Kind: boxattest.RateLimited}, baked, cur,
					[]string{"FAIL image: could not check the image's build provenance: GitHub's API limit for this address is used up; " + stepRetryLater}, []string{"more minutes"}},
				row{name + "/rate-limited-reset", &boxattest.Error{Kind: boxattest.RateLimited, Reset: now.Add(90*time.Second + time.Nanosecond)}, baked, cur,
					[]string{"GitHub's API limit for this address is used up for about 2 more minutes; " + stepRetryLater}, nil},
				row{name + "/unexpected", &boxattest.Error{Kind: boxattest.Unexpected}, baked, cur,
					[]string{"FAIL image: could not check the image's build provenance: unexpected answer from GitHub or Sigstore; " + stepRetryLater}, nil},
				row{name + "/not-an-Error", fmt.Errorf("boom"), baked, cur,
					[]string{"FAIL image: could not check the image's build provenance: unexpected answer from GitHub or Sigstore; " + stepRetryLater}, []string{"boom"}},
			)
		}
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			got := failLine(r.err, r.baked, pin, r.cur, now)
			if !strings.HasPrefix(got, "FAIL image: ") {
				t.Errorf("no FAIL prefix: %q", got)
			}
			for _, w := range r.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q does not contain %q", got, w)
				}
			}
			if step := r.want[len(r.want)-1]; !strings.HasSuffix(got, step) {
				t.Errorf("%q does not end with the step %q", got, step)
			}
			if r.baked {
				for _, n := range []string{stepAllow, stepRemove} {
					if strings.Contains(got, n) {
						t.Errorf("baked line %q contains %q", got, n)
					}
				}
			}
			for _, n := range r.not {
				if strings.Contains(got, n) {
					t.Errorf("%q contains %q", got, n)
				}
			}
			if strings.Contains(got, "\n") {
				t.Errorf("more than one line: %q", got)
			}
		})
	}
}

func TestFailLineRoundsTheResetUpAndNeverBelowOne(t *testing.T) {
	for _, c := range []struct {
		reset time.Duration
		want  string
	}{
		{time.Minute, "for about 1 more minute; "},
		{time.Second, "for about 1 more minute; "},
		{-time.Hour, "for about 1 more minute; "},
		{61 * time.Second, "for about 2 more minutes; "},
		{59 * time.Minute, "for about 59 more minutes; "},
		{24 * time.Hour, "for about 1440 more minutes; "},
	} {
		line := failLine(&boxattest.Error{Kind: boxattest.RateLimited, Reset: verifyNow.Add(c.reset)}, true, verifyRef("a"), "", verifyNow)
		if !strings.Contains(line, c.want) {
			t.Errorf("reset %v: %q lacks %q", c.reset, line, c.want)
		}
	}
}

// A wait of more than a day, or a Reset so far away that Sub saturates, is printed
// without a count: it must never read shorter than it is.
func TestFailLineLongResetNamesNoTime(t *testing.T) {
	for name, reset := range map[string]time.Time{
		"now+25h":  verifyNow.Add(25 * time.Hour),
		"year9e18": time.Unix(9e18, 0),
	} {
		for _, baked := range []bool{true, false} {
			line := failLine(&boxattest.Error{Kind: boxattest.RateLimited, Reset: reset}, baked, verifyRef("a"), verifyRef("b"), verifyNow)
			want := "FAIL image: could not check the image's build provenance: GitHub's API limit for this address is used up; " + stepRetryLater
			if line != want {
				t.Errorf("%s: %q, want %q", name, line, want)
			}
			if n := utf8.RuneCountInString(line); n > boxSetupLineRunes {
				t.Errorf("%s: %d runes", name, n)
			}
		}
	}
}

// The cause is never printed (B6 prints its bounded detail on its own line), and a
// host the network chose is only printed when it has the shape of a host.
func TestFailLineNeverPrintsTheCauseOrAStrangeHost(t *testing.T) {
	cause := fmt.Errorf("secret \x1b[31mcause\n::error::x")
	for _, k := range []boxattest.Kind{boxattest.NoAttestation, boxattest.WrongSigner, boxattest.Invalid, boxattest.Unreachable, boxattest.RateLimited, boxattest.Unexpected} {
		line := failLine(&boxattest.Error{Kind: k, Err: cause}, true, verifyRef("a"), "", verifyNow)
		if strings.Contains(line, "secret") || strings.Contains(line, "::") || strings.ContainsAny(line, "\x1b\n") {
			t.Errorf("%s: %q carries the cause", k, line)
		}
	}
	for _, host := range []string{"", "a b", "evil\n::error::", "\x1b[31m", strings.Repeat("a", 80), "host‮"} {
		line := failLine(&boxattest.Error{Kind: boxattest.Unreachable, Host: host}, true, verifyRef("a"), "", verifyNow)
		if !strings.Contains(line, "could not check the image's build provenance: ") || !strings.Contains(line, " did not answer; "+stepRetryLater) {
			t.Errorf("host %q: %q", host, line)
		}
		if host != "" && strings.Contains(line, host) {
			t.Errorf("host %q printed in %q", host, line)
		}
	}
}

// A current ref that is not a published digest (a cache the binary did not write)
// is never suggested.
func TestFailLineIgnoresAnUnusableCurrent(t *testing.T) {
	for _, cur := range []string{"x\n::error::y", "ghcr.io/evil/x@sha256:" + strings.Repeat("a", 64), verifyRef("A")} {
		line := failLine(&boxattest.Error{Kind: boxattest.WrongSigner}, false, verifyRef("a"), cur, verifyNow)
		if !strings.HasSuffix(line, stepRemove) || strings.Contains(line, "evil") || strings.Contains(line, "::") {
			t.Errorf("cur %q: %q", cur, line)
		}
	}
}

func TestFailLineFitsThePage(t *testing.T) {
	longest := verifyRef("a")
	errs := []*boxattest.Error{
		{Kind: boxattest.NoAttestation},
		{Kind: boxattest.WrongSigner},
		{Kind: boxattest.Invalid},
		{Kind: boxattest.Unreachable, Host: "tuf-repo-cdn.sigstore.dev"},
		{Kind: boxattest.Unreachable, Host: strings.Repeat("a", 63) + ":65535"}, // the longest host that is printed
		{Kind: boxattest.RateLimited, Reset: verifyNow.Add(59 * time.Minute)},
		{Kind: boxattest.Unexpected},
	}
	for _, e := range errs {
		for _, baked := range []bool{true, false} {
			for _, cur := range []string{"", longest} {
				line := failLine(e, baked, longest, cur, verifyNow)
				if n := utf8.RuneCountInString(line); n > boxSetupLineRunes {
					t.Errorf("%s baked=%v cur=%v: %d runes > %d: %q", e.Kind, baked, cur != "", n, boxSetupLineRunes, line)
				}
			}
			// The longest "set" line: a different current of the longest shape.
			line := failLine(e, baked, verifyRef("b"), longest, verifyNow)
			if n := utf8.RuneCountInString(line); n > boxSetupLineRunes {
				t.Errorf("%s baked=%v set: %d runes: %q", e.Kind, baked, n, line)
			}
		}
	}
}

func TestCurrentPublished(t *testing.T) {
	ref := verifyRef("c")
	if got := currentPublished(ref, ""); got != ref {
		t.Errorf("published set: %q", got)
	}
	if got := currentPublished("", ""); got != "" {
		t.Errorf("empty dataDir: %q", got)
	}
	dir := t.TempDir()
	if got := currentPublished("", dir); got != "" {
		t.Errorf("no cache: %q", got)
	}
	save := func(hash, r string) {
		t.Helper()
		c := &boximagecheck.Cache{Version: 1, CheckedAt: verifyNow, Hash: hash, Registry: &boxregistry.Index{Ref: r}}
		if err := boximagecheck.SaveCache(dir, c); err != nil {
			t.Fatal(err)
		}
	}
	save(boximage.Hash(), ref)
	if got := currentPublished("", dir); got != ref {
		t.Errorf("cache for this Dockerfile: %q, want %q", got, ref)
	}
	if got := currentPublished(verifyRef("d"), dir); got != verifyRef("d") {
		t.Errorf("published wins over the cache: %q", got)
	}
	save("000000000000", ref)
	if got := currentPublished("", dir); got != "" {
		t.Errorf("cache for another Hash: %q", got)
	}
}
