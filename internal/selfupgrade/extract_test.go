package selfupgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tent is one tar entry for a test archive.
type tent struct {
	name string
	typ  byte
	body string
	link string
}

func reg(name, body string) tent { return tent{name: name, typ: tar.TypeReg, body: body} }

func buildTarball(t *testing.T, ents ...tent) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range ents {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o755, Linkname: e.link}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func releaseEnts(bin, abduco string) []tent {
	return []tent{reg("culibox", bin), reg("abduco", abduco), reg("LICENSE", "l"), reg("LICENSE.abduco", "la"), reg("README.md", "r")}
}

func lowerCaps(t *testing.T, entry, tarball, sums int64) {
	t.Helper()
	e, tb, s := maxEntry, maxTarball, maxSums
	t.Cleanup(func() { maxEntry, maxTarball, maxSums = e, tb, s })
	if entry > 0 {
		maxEntry = entry
	}
	if tarball > 0 {
		maxTarball = tarball
	}
	if sums > 0 {
		maxSums = sums
	}
}

func TestExtract(t *testing.T) {
	big := strings.Repeat("x", 2048)
	cases := []struct {
		name      string
		ents      []tent
		wantErr   string // "" = success
		wantNames []string
		abduco    bool
	}{
		{"release shape", releaseEnts("BIN", "ABD"), "", []string{"abduco", "culibox"}, true},
		{"missing abduco is fine", []tent{reg("culibox", "BIN"), reg("README.md", "r")}, "", []string{"culibox"}, false},
		{"symlink culibox", []tent{{name: "culibox", typ: tar.TypeSymlink, link: "/bin/sh"}}, "not a regular file", nil, false},
		{"hard link culibox", []tent{reg("abduco", "A"), {name: "culibox", typ: tar.TypeLink, link: "abduco"}}, "not a regular file", nil, false},
		{"directory culibox", []tent{{name: "culibox", typ: tar.TypeDir}}, "not a regular file", nil, false},
		{"fifo culibox", []tent{{name: "culibox", typ: tar.TypeFifo}}, "not a regular file", nil, false},
		{"symlink abduco", []tent{reg("culibox", "B"), {name: "abduco", typ: tar.TypeSymlink, link: "/bin/sh"}}, "not a regular file", nil, false},
		{"duplicate culibox", []tent{reg("culibox", "one"), reg("culibox", "two")}, "twice", nil, false},
		{"duplicate abduco", []tent{reg("culibox", "one"), reg("abduco", "a"), reg("abduco", "b")}, "twice", nil, false},
		{"oversize culibox", []tent{reg("culibox", big)}, "larger than", nil, false},
		{"oversize abduco", []tent{reg("culibox", "ok"), reg("abduco", big)}, "larger than", nil, false},
		{"only ../culibox and x/culibox", []tent{reg("../culibox", "evil"), reg("x/culibox", "evil"), reg("./culibox", "evil"), reg("/culibox", "evil")}, "no culibox", nil, false},
		{"paths ignored beside a real one", []tent{reg("../culibox", "evil"), reg("culibox", "good"), reg("x/abduco", "evil")}, "", []string{"culibox"}, false},
		{"skipped entry may be oversize", []tent{reg("big.bin", big), reg("culibox", "ok")}, "", []string{"culibox"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lowerCaps(t, 1024, 0, 0)
			dir := t.TempDir()
			outside := filepath.Join(filepath.Dir(dir), "culibox")
			hasAbduco, err := extractRelease(bytes.NewReader(buildTarball(t, tc.ents...)), dir)
			if tc.wantErr != "" {
				wantKind(t, err, Extract)
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if hasAbduco != tc.abduco {
				t.Fatalf("hasAbduco = %v", hasAbduco)
			}
			ents, _ := os.ReadDir(dir)
			var got []string
			for _, e := range ents {
				got = append(got, e.Name())
				info, _ := e.Info()
				if info.Mode().Perm() != 0o755 {
					t.Errorf("%s mode %v, want 0755", e.Name(), info.Mode().Perm())
				}
			}
			if strings.Join(got, ",") != strings.Join(tc.wantNames, ",") {
				t.Fatalf("extracted %v, want %v", got, tc.wantNames)
			}
			if _, err := os.Lstat(outside); err == nil {
				t.Fatalf("%s was written outside the directory", outside)
			}
		})
	}
}

func TestExtractContent(t *testing.T) {
	dir := t.TempDir()
	if _, err := extractRelease(bytes.NewReader(buildTarball(t, releaseEnts("BINARY", "ABDUCO")...)), dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"culibox": "BINARY", "abduco": "ABDUCO"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(b) != want {
			t.Fatalf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
}

func TestExtractNotGzipOrTar(t *testing.T) {
	_, err := extractRelease(strings.NewReader("not a gzip"), t.TempDir())
	wantKind(t, err, Extract)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte("this is not a tar archive, just text padded out......"))
	zw.Close()
	_, err = extractRelease(&buf, t.TempDir())
	wantKind(t, err, Extract)
}

func TestExtractRefusesExistingTarget(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("keep"), 0o600)
	if err := os.Symlink(secret, filepath.Join(dir, "culibox")); err != nil {
		t.Fatal(err)
	}
	_, err := extractRelease(bytes.NewReader(buildTarball(t, reg("culibox", "new"))), dir)
	wantKind(t, err, Extract)
	if b, _ := os.ReadFile(secret); string(b) != "keep" {
		t.Fatalf("a file behind a symlink was written: %q", b)
	}
}

func TestExtractBombIsCapped(t *testing.T) {
	lowerCaps(t, 1024, 0, 0)
	// A skipped entry far beyond 2*maxEntry plus the slack must not be read to the end.
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	n := int64(unpackSlack) + 4096
	tw.WriteHeader(&tar.Header{Name: "junk", Typeflag: tar.TypeReg, Size: n, Mode: 0o644})
	tw.Write(make([]byte, n))
	// A good culibox after the junk: without the cap this archive would extract.
	tw.WriteHeader(&tar.Header{Name: "culibox", Typeflag: tar.TypeReg, Size: 3, Mode: 0o755})
	tw.Write([]byte("bin"))
	tw.Close()
	zw.Close()
	_, err := extractRelease(&buf, t.TempDir())
	wantKind(t, err, Extract)
	if !strings.Contains(err.Error(), "unpacks to more than") {
		t.Fatalf("err = %v, want the cap message", err)
	}
}
