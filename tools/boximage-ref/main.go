// Command boximage-ref prints the published box image a release binary pulls by
// default: ghcr.io/culiops/culibox@<multi-arch index digest>, found under the tag
// dockerfile-<Hash> that box-image.yml adds, where Hash is this tree's
// docker/culibox Dockerfile hash (boximage.Hash). It fails when that image is
// missing or does not match (both arches, the Dockerfile label on each), and
// (#356) when that digest has no valid build provenance from box-image.yml on
// main: a release never bakes a digest every user's `box setup` would refuse.
// It prints the ref only after both checks pass. scripts/release/build.sh bakes
// the ref into the binary. A build/release helper, not shipped in tarballs.
// Anonymous: the package is public and so is the attestations API.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/boxattest"
	"github.com/culiops/culibox/internal/boxregistry"
)

// run resolves the ref, verifies its build provenance, and prints the ref on
// stdout only when both pass: release.yml captures stdout with ref=$(...), so on
// any failure stdout stays empty and the reason goes to stderr. A failure of
// verify prints only err.Error() (bounded and escaped), never the cause.
func run(ctx context.Context, resolve func(context.Context) (string, error), verify func(context.Context, string) error, stdout, stderr io.Writer) int {
	ref, err := resolve(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "boximage-ref:", err)
		return 1
	}
	if err := verify(ctx, ref); err != nil {
		fmt.Fprintf(stderr, "boximage-ref: %s has no valid build provenance from box-image.yml on main: %s\n", ref, err.Error())
		return 1
	}
	fmt.Fprintln(stdout, ref)
	return 0
}

func main() {
	registry := flag.String("registry", "https://ghcr.io", "registry base URL (tests only)")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := &http.Client{Timeout: time.Minute}
	v, err := boxattest.New("", time.Minute)
	if err != nil {
		fmt.Fprintln(os.Stderr, "boximage-ref:", err.Error())
		os.Exit(1)
	}
	resolve := func(ctx context.Context) (string, error) {
		idx, err := boxregistry.Resolve(ctx, c, *registry, "culiops/culibox", boximage.Hash())
		if err != nil {
			return "", err
		}
		return idx.Ref, nil
	}
	os.Exit(run(ctx, resolve, v.Verify, os.Stdout, os.Stderr))
}
