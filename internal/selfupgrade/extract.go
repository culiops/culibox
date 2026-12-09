package selfupgrade

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
)

// Caps on what a downloaded archive may make this process read or write. They are
// variables so a test can lower them; production never changes them.
var (
	maxTarball = int64(256 << 20) // the downloaded .tar.gz
	maxEntry   = int64(128 << 20) // one extracted file
	maxSums    = int64(64 << 10)  // SHA256SUMS
)

// unpackSlack is the room for tar headers and the files this installer skips on top
// of the two files it keeps, when bounding everything read out of the gzip stream.
const unpackSlack = 16 << 20

// extractRelease reads a release tarball and writes the wanted regular files into
// dir as mode 0755. Only the entries named exactly "culibox" and "abduco" are
// taken: a name with a directory part is not one of them and is skipped like
// LICENSE and README.md. A wanted name that is not a regular file, appears twice,
// or is larger than maxEntry is refused. A missing abduco is fine (hasAbduco
// false); a missing culibox is not. Every failure is an Extract *Error.
func extractRelease(r io.Reader, dir string) (hasAbduco bool, err error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return false, fail(Extract, "the archive is not a gzip file")
	}
	defer zr.Close()
	// A decompression bomb of skipped entries must not be read to its end.
	limit := 2*maxEntry + unpackSlack
	cr := &capReader{r: zr, left: limit}
	tr := tar.NewReader(cr)

	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, errCap) {
				return false, fail(Extract, "the archive unpacks to more than %d bytes", limit)
			}
			return false, fail(Extract, "the archive cannot be read")
		}
		if hdr.Name != "culibox" && hdr.Name != "abduco" {
			continue
		}
		name := hdr.Name
		switch {
		case hdr.Typeflag != tar.TypeReg:
			return false, fail(Extract, "%q in the archive is not a regular file", name)
		case seen[name]:
			return false, fail(Extract, "%q appears twice in the archive", name)
		case hdr.Size < 0 || hdr.Size > maxEntry:
			return false, fail(Extract, "%q in the archive is larger than %d bytes", name, maxEntry)
		}
		seen[name] = true
		if err := writeEntry(filepath.Join(dir, name), tr); err != nil {
			return false, err
		}
	}
	if !seen["culibox"] {
		return false, fail(Extract, "no culibox in the archive")
	}
	return seen["abduco"], nil
}

// writeEntry copies one tar entry to path, created exclusively, never through a
// symlink, mode 0755, and fsynced.
func writeEntry(path string, src io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o755)
	if err != nil {
		return fail(Extract, "cannot create %s: %v", filepath.Base(path), underlying(err))
	}
	n, err := io.Copy(f, io.LimitReader(src, maxEntry+1))
	if err == nil && n > maxEntry {
		err = fmt.Errorf("larger than %d bytes", maxEntry)
	}
	if err == nil {
		err = f.Chmod(0o755) // the umask may have cut the create mode
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fail(Extract, "cannot write %s: %v", filepath.Base(path), underlying(err))
	}
	return nil
}

// underlying is the cause without the URL a *url.Error carries (a signed
// release-assets URL is longer than the message bound, so it would push the cause
// out of the message) or the path a *os.PathError carries.
func underlying(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

var errCap = errors.New("size cap reached")

// capReader fails with errCap once more than left bytes are read.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errCap
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}
