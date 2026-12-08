package selfupgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Installer replaces a release install of CuliBox with a newer release. The server
// job and `culibox upgrade` both build one and call Install.
type Installer struct {
	Client  *http.Client // nil: a default client; HTTPS-only redirects are enforced either way
	API     string       // the GitHub API root; DefaultAPI in production
	Current string       // the running version tag
	Release bool         // the running binary is a release build
	Exe     string       // the binary to replace, already resolved (not a symlink)
	GOOS    string
	GOARCH  string
	// Want is the tag the user confirmed, or "" for whatever is latest (the CLI).
	Want string
	// Verify checks the build provenance of the tarball with this digest
	// ("sha256:<hex>") for tag. Nothing downloaded is executed before it returns nil.
	Verify func(ctx context.Context, tag, digest string) error
	// Exec runs a command and returns its combined output.
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	Step func(string)
	Logf func(string, ...any)
}

// Result is a finished install.
type Result struct {
	From, To string
	Exe      string
	Prev     string   // the previous binary kept for rollback
	Notes    []string // plain lines about abduco and anything else worth telling
}

// smokeTimeout bounds the new binary's `version` run.
var smokeTimeout = 15 * time.Second

// defaultDownloadWait bounds a download when the caller passes no client; the
// caller's context bounds the whole job.
const defaultDownloadWait = 15 * time.Minute

// Install runs the upgrade: refuse early, look up the latest release, download and
// check it, verify its provenance, extract and smoke-test it, then replace the binary
// by rename. Every failure is an *Error; NothingChanged is true when the installed
// binary was not replaced.
func (in *Installer) Install(ctx context.Context) (Result, error) {
	res, err := in.run(ctx)
	if err != nil {
		in.logf("upgrade stopped: %v", err)
	}
	return res, err
}

func (in *Installer) step(s string) {
	in.logf("step: %s", s)
	if in.Step != nil {
		in.Step(s)
	}
}

func (in *Installer) logf(format string, a ...any) {
	if in.Logf != nil {
		in.Logf(format, a...)
	}
}

// untouched is a refusal or failure before the binary was replaced.
func untouched(k Kind, format string, a ...any) error {
	return &Error{Kind: k, NothingChanged: true, Err: fmt.Errorf(format, a...)}
}

func (in *Installer) run(ctx context.Context) (Result, error) {
	// (a) Refusals that need no request.
	if !in.Release {
		return Result{}, untouched(NotRelease, "this CuliBox was not built from a release")
	}
	if in.Exe == "" || in.Verify == nil || in.Exec == nil {
		return Result{}, untouched(Unexpected, "the installer is not set up")
	}
	fi, err := os.Lstat(in.Exe)
	switch {
	case err != nil:
		return Result{}, untouched(Unexpected, "cannot look at the installed binary: %v", underlying(err))
	case fi.Mode()&os.ModeSymlink != 0:
		return Result{}, untouched(Unexpected, "the installed binary path is a symlink")
	case !fi.Mode().IsRegular():
		return Result{}, untouched(Unexpected, "the installed binary is not a regular file")
	}
	if in.Want != "" && !ValidTag(in.Want) {
		return Result{}, untouched(Unexpected, "the requested version is not a release tag")
	}
	if ok, reason := Installable(in.Exe); !ok {
		return Result{}, untouched(NotWritable, "%s", reason)
	}

	client := in.safeClient()
	dir := filepath.Dir(in.Exe)
	base := filepath.Base(in.Exe)

	// (b) One fresh lookup.
	in.step("checking")
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	rel, err := Latest(lctx, client, in.API, in.GOOS, in.GOARCH)
	cancel()
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			c := *e
			c.NothingChanged = true
			return Result{}, &c
		}
		return Result{}, untouched(Unexpected, "the release lookup failed")
	}
	// (c) Refusals that need the answer, before any download.
	if in.Want != "" && rel.Tag != in.Want {
		return Result{}, untouched(Stale, "the latest release is %s, not the confirmed %s", rel.Tag, in.Want)
	}
	if !Newer(in.Current, rel.Tag) {
		return Result{}, untouched(NotNewer, "%s is not newer than the running %s", rel.Tag, in.Current)
	}
	res := Result{From: in.Current, To: rel.Tag, Exe: in.Exe, Prev: in.Exe + ".prev"}

	tmp, err := os.MkdirTemp(dir, "."+base+"-upgrade-")
	if err != nil {
		return Result{}, untouched(NotWritable, "cannot make a work directory in %s: %v", dir, underlying(err))
	}
	defer os.RemoveAll(tmp)

	in.step("downloading")
	tarPath := filepath.Join(tmp, "release.tar.gz")
	sum, err := download(ctx, client, rel.Tarball.URL, tarPath)
	if err != nil {
		return Result{}, err
	}
	sums, err := fetchSums(ctx, client, rel.Sums.URL)
	if err != nil {
		return Result{}, err
	}

	in.step("verifying")
	want, err := sumsLine(sums, rel.Tarball.Name)
	if err != nil {
		return Result{}, err
	}
	got := hex.EncodeToString(sum)
	if !strings.EqualFold(want, got) {
		return Result{}, untouched(Checksum, "the download does not match SHA256SUMS")
	}
	if !strings.EqualFold(strings.TrimPrefix(rel.Tarball.Digest, "sha256:"), got) {
		return Result{}, untouched(Checksum, "the download does not match the release's published digest")
	}
	in.logf("checksums match")
	if err := in.Verify(ctx, rel.Tag, "sha256:"+got); err != nil {
		return Result{}, &Error{Kind: Provenance, NothingChanged: true, Err: err}
	}
	in.logf("provenance verified")

	hasAbduco, err := in.unpack(tarPath, tmp)
	if err != nil {
		return Result{}, err
	}
	newExe := filepath.Join(tmp, "culibox")
	if err := in.smoke(ctx, newExe, rel.Tag); err != nil {
		return Result{}, err
	}

	in.step("installing")
	_, statErr := os.Lstat(res.Prev)
	prevExisted := statErr == nil
	if err := in.keepPrev(tmp, res.Prev); err != nil {
		return Result{}, err
	}
	if err := os.Rename(newExe, in.Exe); err != nil {
		if !prevExisted {
			os.Remove(res.Prev) // the binary is unchanged, so leave no rollback copy behind
		}
		return Result{}, untouched(Install, "cannot replace %s: %v", in.Exe, underlying(err))
	}
	// The commit point: from here the new binary is installed.
	syncDir(dir)
	in.logf("installed %s over %s", rel.Tag, in.Exe)
	if hasAbduco {
		res.Notes = in.installAbduco(filepath.Join(tmp, "abduco"), filepath.Join(dir, "abduco"), tmp)
	}
	for _, n := range res.Notes {
		in.logf("note: %s", n)
	}
	return res, nil
}

// safeClient is a copy of the caller's client (or a default one) that follows at
// most 10 redirects and only to https URLs. The redirect host is not pinned: a
// release download redirects to a storage host, and the digests and provenance are
// what make the bytes trusted.
func (in *Installer) safeClient() *http.Client {
	var c http.Client
	if in.Client != nil {
		c = *in.Client
	} else {
		c.Timeout = defaultDownloadWait
	}
	prev := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "https" {
			return errors.New("refused a redirect to a non-https URL")
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	return &c
}

// get starts a GET for an asset. The caller closes the body.
func get(ctx context.Context, c *http.Client, url string, limit int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, untouched(Download, "cannot build the download request")
	}
	// No transparent decompression: the digest is over the bytes as published.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := c.Do(req)
	if err != nil {
		return nil, untouched(Download, "the download failed: %v", underlying(err))
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, untouched(Download, "the download answered HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		resp.Body.Close()
		return nil, untouched(Download, "the download is larger than %d bytes", limit)
	}
	return resp, nil
}

// readCapped copies body to w, refusing more than limit bytes and a body shorter
// than its declared length.
func readCapped(resp *http.Response, w io.Writer, limit int64) error {
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	switch {
	case err != nil:
		return untouched(Download, "the download was cut short: %v", underlying(err))
	case n > limit:
		return untouched(Download, "the download is larger than %d bytes", limit)
	case resp.ContentLength >= 0 && n != resp.ContentLength:
		return untouched(Download, "the download was cut short")
	}
	return nil
}

// download saves url to path (created exclusively) and returns its SHA-256.
func download(ctx context.Context, c *http.Client, url, path string) ([]byte, error) {
	resp, err := get(ctx, c, url, maxTarball)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, untouched(Download, "cannot save the download: %v", underlying(err))
	}
	h := sha256.New()
	err = readCapped(resp, io.MultiWriter(f, h), maxTarball)
	if err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, untouched(Download, "cannot save the download: %v", underlying(err))
	}
	return h.Sum(nil), nil
}

// fetchSums downloads SHA256SUMS (at most maxSums bytes) into memory.
func fetchSums(ctx context.Context, c *http.Client, url string) ([]byte, error) {
	resp, err := get(ctx, c, url, maxSums)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if err := readCapped(resp, &buf, maxSums); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// sumsLine is the hex digest SHA256SUMS lists for name. A line is
// "<64 hex><space><space or *><name>"; exactly one line must name the file, and a
// line that mentions the file but is not that shape is a Checksum failure.
func sumsLine(sums []byte, name string) (string, error) {
	var found string
	count := 0
	for _, line := range strings.Split(string(sums), "\n") {
		if len(line) > 66 && isHex64(line[:64]) && line[64] == ' ' && (line[65] == ' ' || line[65] == '*') {
			if line[66:] == name {
				found = line[:64]
				count++
			}
			continue
		}
		if strings.Contains(line, name) {
			return "", untouched(Checksum, "SHA256SUMS has a malformed line for %s", name)
		}
	}
	if count != 1 {
		return "", untouched(Checksum, "SHA256SUMS lists %s %d times, want once", name, count)
	}
	return found, nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// unpack extracts the tarball into dir.
func (in *Installer) unpack(tarPath, dir string) (hasAbduco bool, err error) {
	f, err := os.Open(tarPath)
	if err != nil {
		return false, untouched(Extract, "cannot read the download: %v", underlying(err))
	}
	defer f.Close()
	hasAbduco, err = extractRelease(f, dir)
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			c := *e
			c.NothingChanged = true
			return false, &c
		}
		return false, untouched(Extract, "cannot unpack the download")
	}
	in.logf("unpacked culibox (abduco: %v)", hasAbduco)
	return hasAbduco, nil
}

// smoke runs the new binary's `version` and checks it names the target tag. It runs
// only after Verify returned nil.
func (in *Installer) smoke(ctx context.Context, exe, tag string) error {
	sctx, cancel := context.WithTimeout(ctx, smokeTimeout)
	defer cancel()
	out, err := in.Exec(sctx, exe, "version")
	if err != nil {
		return untouched(Smoke, "the new binary did not run: %v", err)
	}
	if !strings.HasPrefix(string(out), "culibox "+tag+" (") {
		return untouched(Smoke, "the new binary does not report %s", tag)
	}
	in.logf("smoke test passed")
	return nil
}

// keepPrev copies the installed binary to prev by temp file and rename, so a failure
// leaves nothing beside it. The copy is made inside work (same directory tree, so the
// same filesystem), which the caller removes.
func (in *Installer) keepPrev(work, prev string) error {
	tmp := filepath.Join(work, "prev.tmp")
	if err := copyFile(in.Exe, tmp); err != nil {
		return untouched(Install, "cannot keep the previous binary: %v", underlying(err))
	}
	if err := os.Rename(tmp, prev); err != nil {
		return untouched(Install, "cannot keep the previous binary: %v", underlying(err))
	}
	in.logf("kept the previous binary as %s", prev)
	return nil
}

// copyFile copies src to dst (created exclusively), mode 0755, fsynced.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(0o755)
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// sameContent is true when both files hold the same bytes.
func sameContent(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	ia, errA := fa.Stat()
	ib, errB := fb.Stat()
	if errA != nil || errB != nil || ia.Size() != ib.Size() {
		return false
	}
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		na, ea := io.ReadFull(fa, bufA)
		nb, eb := io.ReadFull(fb, bufB)
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false
		}
		if ea != nil || eb != nil {
			return ea == eb || (isEOF(ea) && isEOF(eb))
		}
	}
}

func isEOF(err error) bool {
	return err == io.EOF || err == io.ErrUnexpectedEOF
}

// installAbduco puts the new abduco next to the binary, as setup.sh's install_abduco
// does. It never fails the upgrade: every problem is a note. The bundled abduco goes
// only to dest; one on PATH or from a package manager is never touched.
func (in *Installer) installAbduco(newPath, dest, work string) []string {
	fi, err := os.Lstat(dest)
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return []string{fmt.Sprintf("%s could not be checked, so the bundled abduco was not installed: %v", dest, underlying(err))}
	case err == nil && fi.IsDir():
		return []string{fmt.Sprintf("%s is a directory, so the bundled abduco was not installed", dest)}
	case err == nil && fi.Mode()&os.ModeSymlink != 0:
		if sameContent(newPath, dest) {
			return []string{dest + " is a link to this abduco already"}
		}
		// A rename replaces the link itself; what it points at is not written.
		if err := os.Rename(newPath, dest); err != nil {
			return []string{fmt.Sprintf("%s is a link and the bundled abduco could not replace it: %v", dest, underlying(err))}
		}
		return []string{dest + " was a link; it now holds the bundled abduco and the file it pointed at is untouched (no .prev kept for a link)"}
	case err == nil && !fi.Mode().IsRegular():
		return []string{dest + " is not a regular file, so the bundled abduco was not installed"}
	}
	var notes []string
	if err == nil {
		if sameContent(newPath, dest) {
			return []string{dest + " is already this abduco"}
		}
		tmp := filepath.Join(work, "abduco.prev.tmp")
		if err := copyFile(dest, tmp); err != nil {
			return []string{fmt.Sprintf("could not keep %s.prev, so the bundled abduco was not installed: %v", dest, underlying(err))}
		}
		if err := os.Rename(tmp, dest+".prev"); err != nil {
			return []string{fmt.Sprintf("could not keep %s.prev, so the bundled abduco was not installed: %v", dest, underlying(err))}
		}
		notes = append(notes, "kept the previous abduco as "+dest+".prev")
	}
	if err := os.Rename(newPath, dest); err != nil {
		return append(notes, fmt.Sprintf("the bundled abduco could not be installed at %s: %v", dest, underlying(err)))
	}
	return notes
}

// syncDir flushes a directory entry change; best effort.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}
