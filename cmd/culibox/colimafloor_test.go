package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/boxvm"
)

// box setup refuses colima below the floor and warns on an unreadable
// version (#368).
func TestBoxSetupColimaFloor(t *testing.T) {
	for _, c := range []struct {
		v      string
		ok     bool
		prefix string
	}{
		{"0.8.1", false, "FAIL colima"},
		{"0.10.1", false, "FAIL colima"},
		{"0.10.2", true, ""},
		{"0.10.3", true, ""},
		{"", true, "WARN colima"},
		{"garbage", true, "WARN colima"},
	} {
		var b bytes.Buffer
		if got := boxSetupColimaFloor(c.v, false, &b); got != c.ok {
			t.Errorf("%q: ok = %v, want %v (%s)", c.v, got, c.ok, b.String())
		}
		if c.prefix == "" && b.Len() != 0 {
			t.Errorf("%q: want no line, got %q", c.v, b.String())
		}
		if c.prefix != "" && !strings.HasPrefix(b.String(), c.prefix) {
			t.Errorf("%q: want %q, got %q", c.v, c.prefix, b.String())
		}
		if !c.ok && !strings.Contains(b.String(), "brew upgrade colima") {
			t.Errorf("%q: the refusal must say how to fix it: %q", c.v, b.String())
		}
	}
}

func TestBoxSetupColimaFloorNamesTheRecreateForASetUpVM(t *testing.T) {
	var b bytes.Buffer
	boxSetupColimaFloor("0.8.1", true, &b)
	if !strings.Contains(b.String(), "box setup -recreate") {
		t.Fatalf("got %q", b.String())
	}
	b.Reset()
	boxSetupColimaFloor("0.8.1", false, &b)
	if strings.Contains(b.String(), "-recreate") {
		t.Fatalf("no VM yet, no recreate: %q", b.String())
	}
}

// The Settings apply job shows CuliBox's own sentence for the two #368
// failures, never colima's lines (#235).
func TestApplyErrorTextNamesTheColimaFailures(t *testing.T) {
	raw := errors.New(`level=fatal msg="raw colima"`)
	for _, c := range []struct {
		step string
		err  error
		want error
	}{
		{"start", fmt.Errorf("starting the box VM: %w: %w", raw, boxvm.ErrVMDiskShrink), boxvm.ErrVMDiskShrink},
		{"check", fmt.Errorf("%w (x): %w", boxvm.ErrMountsMismatch, boxvm.ErrColimaCacheMount), boxvm.ErrColimaCacheMount},
	} {
		if got := applyErrorText(c.step, c.err); got != c.want.Error() {
			t.Errorf("%s: got %q, want %q", c.step, got, c.want.Error())
		}
	}
}

// Every failure whose sentence names a recreate offers exactly that command
// on the card's terminal line (#368). The cache-folder sentence names the
// colima upgrade first and the recreate last; the recreate is the CuliBox
// command. A failure that names no command keeps the card's own line.
func TestApplyErrorCommandIsTheOneItsSentenceNames(t *testing.T) {
	raw := errors.New(`level=fatal msg="raw colima"`)
	for name, c := range map[string]struct {
		step string
		err  error
		want string
	}{
		"disk shrink":     {"start", fmt.Errorf("starting the box VM: %w: %w", raw, boxvm.ErrVMDiskShrink), "culibox box setup -recreate -force"},
		"other drift":     {"stop", boxvm.ErrNeedsRecreate, "culibox box setup -recreate"},
		"cache folder":    {"check", fmt.Errorf("%w (x): %w", boxvm.ErrMountsMismatch, boxvm.ErrColimaCacheMount), "culibox box setup -recreate"},
		"start failed":    {"start", fmt.Errorf("starting the box VM: %w", raw), ""},
		"mounts differ":   {"check", fmt.Errorf("%w: x", boxvm.ErrMountsMismatch), ""},
		"start timed out": {"start", boxvm.ErrStartTimeout, ""},
	} {
		got := applyErrorCommand(c.err)
		if got != c.want {
			t.Errorf("%s: command %q, want %q", name, got, c.want)
			continue
		}
		if text := applyErrorText(c.step, c.err); got != "" && !strings.Contains(text, "`"+got+"`") {
			t.Errorf("%s: the sentence %q does not name %q", name, text, got)
		}
	}
}

// The failed card's terminal line is the command its sentence names: the
// disk-shrink sentence says to recreate, so the card must not offer
// `box share apply`, which fails the same way (#368). Any other failure keeps
// the page's own line (Command empty).
func TestApplyFailedCardOffersTheCommandItsSentenceNames(t *testing.T) {
	shortenApplyTimeouts(t, 5*time.Second, time.Second)
	for name, c := range map[string]struct {
		err      error
		wantText string
		wantCmd  string
	}{
		"disk shrink": {fmt.Errorf(`colima start: level=fatal msg="raw": %w`, boxvm.ErrVMDiskShrink),
			boxvm.ErrVMDiskShrink.Error(), "culibox box setup -recreate -force"},
		"other start failure": {errors.New(`colima start: level=fatal msg="raw"`), "The VM did not start.", ""},
	} {
		t.Run(name, func(t *testing.T) {
			l, fc, _ := applyLayer(t)
			fc.startErr = c.err
			svc := realSvc(t, l)
			if _, err := svc.Apply("web"); err != nil {
				t.Fatal(err)
			}
			j := waitJob(t, svc)
			if j.State != "failed" || j.Error != c.wantText || j.Command != c.wantCmd {
				t.Fatalf("error %q command %q, want %q %q", j.Error, j.Command, c.wantText, c.wantCmd)
			}
			if c.wantCmd != "" && !strings.Contains(j.Error, "`"+c.wantCmd+"`") {
				t.Fatalf("the sentence %q does not name %q", j.Error, c.wantCmd)
			}
		})
	}
}
