package toolstore

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestValidArch(t *testing.T) {
	for _, a := range []Arch{"amd64", "arm64"} {
		if !ValidArch(a) {
			t.Errorf("ValidArch(%q) = false", a)
		}
	}
	for _, a := range []Arch{"", "386", "arm", "AMD64", "amd64/..", "x86_64"} {
		if ValidArch(a) {
			t.Errorf("ValidArch(%q) = true", a)
		}
	}
}

// A vid and a name become one folder of the store and one piece of the box's
// ":"-joined tool path, so neither may hold "/" or ":".
func TestStoreVidRule(t *testing.T) {
	for _, v := range []string{"1", "1.2.3", "v0.233.0", "2026-12-01_x+build.5", "A", strings.Repeat("a", 64)} {
		if !ValidVid(v) {
			t.Errorf("ValidVid(%q) = false", v)
		}
	}
	for _, v := range []string{"", ".", "..", ".hidden", "-1", "_x", "+x", "a/b", "a:b", "a b", "a\n", "1\x00", "é", strings.Repeat("a", 65)} {
		if ValidVid(v) {
			t.Errorf("ValidVid(%q) = true", v)
		}
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"tofu", "a", "0x", "google-cloud_cli", strings.Repeat("a", 63)} {
		if !ValidName(n) {
			t.Errorf("ValidName(%q) = false", n)
		}
	}
	for _, n := range []string{"", "..", "Tofu", "-a", "_a", "a.b", "a/b", "a:b", "a\n", strings.Repeat("a", 64)} {
		if ValidName(n) {
			t.Errorf("ValidName(%q) = true", n)
		}
	}
}

func TestDefaultLimits(t *testing.T) {
	want := Limits{
		DownloadBytes: 1 << 30,
		UnpackedBytes: 2 << 30,
		Files:         200000,
		PathBytes:     1024,
		Depth:         48,
		StoreBytes:    20 << 30,
		FreeBytes:     2 << 30,
		JobTime:       20 * time.Minute,
		Waiting:       8,
		CheckTTL:      15 * time.Minute,
		LogBytes:      256 << 10,
		LogTail:       40,
		Memory:        "2g",
		PidsLimit:     256,
		TmpSize:       "256m",
		NameBytes:     32 << 20,
	}
	if got := DefaultLimits(); got != want {
		t.Errorf("DefaultLimits() = %+v\nwant %+v", got, want)
	}
}

// A real tool is far inside the bound on the names. gcloud 595.0.0, counted
// from its archive: 32,537 entries, 1,869,883 bytes of paths and link targets.
func TestNameBytesHoldsGcloud(t *testing.T) {
	if got := DefaultLimits().NameBytes; got < 10*1869883 {
		t.Errorf("the bound is %d bytes, less than ten times what gcloud needs", got)
	}
}

func TestRefusalIsAnError(t *testing.T) {
	err := fmt.Errorf("install: %w", &Refusal{Code: CodeTooLarge, Limit: 7})
	var r *Refusal
	if !errors.As(err, &r) || r.Code != "too_large" || r.Limit != 7 {
		t.Fatalf("errors.As = %+v", r)
	}
	if got := r.Error(); got != "toolstore: too_large" {
		t.Errorf("Error() = %q", got)
	}
	d := &Refusal{Code: CodeBadName, Detail: "a name leaves the tool"}
	if got := d.Error(); got != "toolstore: bad_name: a name leaves the tool" {
		t.Errorf("Error() = %q", got)
	}
}

// The codes are stored in state.json and turned into words by their value.
func TestRefusalCodes(t *testing.T) {
	got := []string{
		CodeDownload, CodeTooLarge, CodeRedirect, CodeChecksum, CodeAddress, CodeLinkOut, CodeHardLink,
		CodeDevice, CodeCaseClash, CodeTooManyFiles, CodeTooBigUnpacked, CodeBadName, CodeNoProgram,
		CodeOtherArch, CodeOtherSystem, CodeDisk, CodeTimeout, CodeCancelled, CodeContainer, CodeBoxUnavailable,
	}
	want := "download too_large redirect checksum address link_out hard_link device case_clash " +
		"too_many_files too_big_unpacked bad_name no_program other_arch other_system disk timeout cancelled container box_unavailable"
	if strings.Join(got, " ") != want {
		t.Errorf("codes = %q\nwant %q", strings.Join(got, " "), want)
	}
}

func TestValidProgramName(t *testing.T) {
	for _, s := range []string{"tofu", "ops-cli", "A.b_c+d", "7z", strings.Repeat("a", 64)} {
		if !ValidProgramName(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", ".", "..", ".x", "-x", "a/b", "a:b", "a b", "a\n", "é", strings.Repeat("a", 65)} {
		if ValidProgramName(s) {
			t.Errorf("%q accepted", s)
		}
	}
}
