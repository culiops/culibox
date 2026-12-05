#!/usr/bin/env sh
# Install the pinned Syft SBOM generator: scripts/ci/install-syft.sh <prefix>
# leaves <prefix>/bin/syft. The box-image workflow runs it to write an SBOM per
# published image.
#
# Downloaded and checked here instead of through a scanner's GitHub Action: on
# 2026-03-19 the tags of aquasecurity/trivy-action and the Trivy v0.69.4 binary
# were replaced with a credential stealer (CVE-2026-33634). A version pin plus a
# sha256 checked BEFORE unpacking runs no third-party CI code.
#
# Syft 1.57.2 (released 2026-11-16, at least two weeks old when pinned). The
# sum is the GitHub asset digest of syft_1.57.2_linux_amd64.tar.gz:
#   gh api repos/anchore/syft/releases/tags/v1.57.2 --jq '.assets[]|.name+" "+.digest'
# To bump: take a release at least two weeks old, compare the asset digest with
# the release's syft_<v>_checksums.txt, and update both lines below.
#
# linux/amd64 only: the CI jobs run on ubuntu-24.04 and read either image arch by
# --platform, so no other sum is pinned.
set -eu

SYFT_VERSION=1.57.2
SYFT_SHA256=ad92bd3ec1b94a3df01d4d0aec199afa9c42b72e86da436ff5f837914d32706b

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
  echo "usage: $0 <prefix>" >&2
  exit 2
fi
prefix=$1

uname=${INSTALL_SYFT_UNAME:-uname}
platform="$("$uname" -s)/$("$uname" -m)"
if [ "$platform" != Linux/x86_64 ]; then
  echo "install-syft: linux/amd64 only, this is $platform" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tarball="$work/syft.tar.gz"

"${INSTALL_SYFT_CURL:-curl}" -fsSL "https://github.com/anchore/syft/releases/download/v${SYFT_VERSION}/syft_${SYFT_VERSION}_linux_amd64.tar.gz" -o "$tarball"
got=$(sha256sum "$tarball" | cut -d ' ' -f 1)
if [ "$got" != "$SYFT_SHA256" ]; then
  echo "install-syft: sha256 mismatch: got $got, want $SYFT_SHA256" >&2
  exit 1
fi

tar -C "$work" -xzf "$tarball" syft
mkdir -p "$prefix/bin"
install -m 0755 "$work/syft" "$prefix/bin/syft"
SYFT_CHECK_FOR_APP_UPDATE=false "$prefix/bin/syft" version | grep -qF "$SYFT_VERSION"
echo "install-syft: installed $prefix/bin/syft (syft $SYFT_VERSION)"
