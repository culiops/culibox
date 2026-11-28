#!/usr/bin/env bash
# Offline test for scripts/setup.sh: run it with `bash scripts/setup_test.sh`.
#
# setup.sh runs under dash (`sh`) with PATH reduced to a directory of stubs plus a
# directory of symlinks to the few real tools it may use, so the host's gh, go, git,
# curl and uname can never leak in. The stubs serve a fake release built here (real
# tar + sha256sum):
#   uname   STUB_OS / STUB_ARCH
#   curl    maps the GitHub release URLs onto $C/rel/<tag>/<file>; a miss fails like a 404
#   gh      optional (absent unless a case adds it); STUB_VIS, STUB_ATTEST_RC
#   git/go  optional; `git clone` writes a go.mod, `go build` writes a fake binary
# The fake culibox prints `culibox <tag> (abc)` for `version` and appends its arguments
# to $LOG as one line otherwise (`init`, `init -check`, `service restart`, `box setup`,
# `doctor`); STUB_CONFIGURED_RC, STUB_SERVICE_RC, STUB_BOX_RC and STUB_DOCTOR_RC set the
# exit codes of `init -check`, `service restart`, `box setup` and `doctor`. Everything lives under the mktemp dir, removed on exit. Nothing
# here touches the network or installs anything outside it.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
script=$here/setup.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
: >"$tmp/fails"
: >"$tmp/passes"

fail() {
  echo "FAIL: $*" >&2
  echo x >>"$tmp/fails"
}
pass() {
  echo "ok:   $*"
  echo x >>"$tmp/passes"
}
# Cases run in subshells (their exports stay theirs), so counts go through files.

SH=$(command -v sh)

# ---- the tools setup.sh may see ----------------------------------------------------
mkdir -p "$tmp/tools"
for t in awk cat chmod cmp cp cut dirname grep gzip head ls mkdir mktemp mv rm sed sh sha256sum tail tar tr wc; do
  p=$(command -v "$t") || {
    echo "setup_test: need $t on this machine" >&2
    exit 1
  }
  ln -s "$p" "$tmp/tools/$t"
done
sha256sum_real=$tmp/tools/sha256sum

# ---- stubs ---------------------------------------------------------------------------
mkdir -p "$tmp/stubdefs"
# mkfake VER OUT: a fake culibox binary (shell script).
cat >"$tmp/mkfake" <<'EOF'
#!/bin/sh
cat >"$2" <<FAKE
#!/bin/sh
if [ "\${1:-}" = version ]; then echo "culibox $1 (abc)"; exit 0; fi
echo "\$*" >>"\$LOG"
case "\$*" in
"init -check") exit "\${STUB_CONFIGURED_RC:-3}" ;;
"service restart") echo "stub service restart"; exit "\${STUB_SERVICE_RC:-3}" ;;
"box setup") exit "\${STUB_BOX_RC:-0}" ;;
doctor) exit "\${STUB_DOCTOR_RC:-0}" ;;
esac
FAKE
chmod 755 "$2"
EOF
cat >"$tmp/stubdefs/uname" <<'EOF'
#!/bin/sh
case "${1:-}" in
-s) echo "${STUB_OS:-Linux}" ;;
-m) echo "${STUB_ARCH:-x86_64}" ;;
*) echo "stub uname: unexpected call: $*" >&2; exit 1 ;;
esac
EOF
cat >"$tmp/stubdefs/curl" <<'EOF'
#!/bin/sh
out= url= fmt= failflag=
prev=
for a in "$@"; do
  [ "$prev" = -o ] && out=$a
  [ "$prev" = -w ] && fmt=$a
  case "$a" in -[a-zA-Z]*f*) failflag=1 ;; esac
  prev=$a
  url=$a
done
echo "curl $url" >>"$STUB_CALLS"
src=
case "$url" in
https://api.github.com/repos/culiops/culibox/releases/latest)
  echo "curl-api first-arg $1" >>"$STUB_CALLS"
  # Like the real curl: without -f an HTTP error is exit 0 and the status is only in -w's
  # output; with -f it is exit 22. A network failure is its own exit code either way.
  # STUB_API: net (DNS, exit 6), 403 (rate limit), 500, notag (200 without a tag_name).
  status=404 body='{"message":"Not Found"}'
  if [ -f "$STUB_REL/LATEST" ]; then
    status=200
    body=$(printf '{\n  "url": "x",\n  "tag_name": "%s",\n  "name": "n"\n}' "$(cat "$STUB_REL/LATEST")")
  fi
  case "${STUB_API:-}" in
  net) echo "curl: (6) Could not resolve host: api.github.com" >&2; exit 6 ;;
  403) status=403 body='{"message":"API rate limit exceeded for 203.0.113.9."}' ;;
  500) status=500 body='{"message":"Server Error"}' ;;
  notag) status=200 body='{"url":"x"}' ;;
  exit22) echo "curl: (22) The requested URL returned error: 404" >&2; exit 22 ;;
  esac
  if [ -n "$failflag" ] && [ "$status" -ge 400 ]; then
    echo "curl: (22) The requested URL returned error: $status" >&2
    exit 22
  fi
  printf '%s' "$body"
  if [ -n "$fmt" ]; then
    # shellcheck disable=SC2059
    printf "$(printf '%s' "$fmt" | sed "s/%{http_code}/$status/")"
  fi
  exit 0
  ;;
https://github.com/culiops/culibox/releases/download/*)
  rest=${url#https://github.com/culiops/culibox/releases/download/}
  src=$STUB_REL/$rest
  ;;
*) echo "stub curl: unexpected url: $url" >&2; exit 1 ;;
esac
if [ -z "$src" ] || [ ! -f "$src" ]; then
  echo "curl: (22) The requested URL returned error: 404" >&2
  exit 22
fi
if [ -n "$out" ]; then cp "$src" "$out"; else cat "$src"; fi
EOF
cat >"$tmp/stubdefs/gh" <<'EOF'
#!/bin/sh
echo "gh $*" >>"$STUB_CALLS"
case "$1 $2" in
"auth status") [ -z "${STUB_GH_UNAUTHED:-}" ] ;;
"release view")
  [ -z "${STUB_GH_VIEW_ERR:-}" ] || { echo "$STUB_GH_VIEW_ERR" >&2; exit 1; }
  [ -f "$STUB_REL/LATEST" ] || { echo "release not found" >&2; exit 1; }
  cat "$STUB_REL/LATEST"
  # A success can still print a notice on stderr, after the tag.
  [ -z "${STUB_GH_VIEW_NOTICE:-}" ] || echo "$STUB_GH_VIEW_NOTICE" >&2
  ;;
"release download")
  tag=$3 pat= dir=
  prev=
  for a in "$@"; do
    [ "$prev" = --pattern ] && pat=$a
    [ "$prev" = --dir ] && dir=$a
    prev=$a
  done
  [ -f "$STUB_REL/$tag/$pat" ] || { echo "no assets match" >&2; exit 1; }
  cp "$STUB_REL/$tag/$pat" "$dir/$pat"
  ;;
"repo view") echo "${STUB_VIS:-PUBLIC}" ;;
"attestation --help") [ -z "${STUB_GH_NO_ATTEST:-}" ] ;;
"attestation verify") exit "${STUB_ATTEST_RC:-0}" ;;
*) echo "stub gh: unexpected call: $*" >&2; exit 1 ;;
esac
EOF
cat >"$tmp/stubdefs/git" <<'EOF'
#!/bin/sh
echo "git $*" >>"$STUB_CALLS"
if [ "$1" = clone ]; then
  for a in "$@"; do dest=$a; done
  mkdir -p "$dest/cmd/culibox"
  printf 'module example.com/culibox\n\ngo %s\n' "${STUB_GOMOD:-1.26.5}" >"$dest/go.mod"
  # The clone's pinned abduco installer: a stub that "builds" one into <prefix>/bin.
  if [ -n "${STUB_ABDUCO_INSTALLER:-}" ]; then
    mkdir -p "$dest/scripts/ci"
    cat >"$dest/scripts/ci/install-abduco.sh" <<'INST'
#!/bin/sh
echo "install-abduco $*" >>"$STUB_CALLS"
[ -z "${STUB_ABDUCO_INSTALL_FAIL:-}" ] || exit 1
mkdir -p "$1/bin"
printf '#!/bin/sh\necho "abduco-0.6 built"\n' >"$1/bin/abduco"
chmod 755 "$1/bin/abduco"
INST
  fi
  exit 0
fi
if [ "$1" = -C ] && [ "$3" = rev-parse ]; then echo abc1234; exit 0; fi
echo "stub git: unexpected call: $*" >&2
exit 1
EOF
cat >"$tmp/stubdefs/go" <<'EOF'
#!/bin/sh
case "$1" in
env) echo "${STUB_GOVERSION:-go1.26.5}" ;;
version) echo "go version ${STUB_GOVERSION:-go1.26.5} linux/amd64" ;;
build)
  echo "go cgo=${CGO_ENABLED:-} cwd=$PWD $*" >>"$STUB_CALLS"
  out= flags= prev=
  for a in "$@"; do
    [ "$prev" = -o ] && out=$a
    [ "$prev" = -ldflags ] && flags=$a
    prev=$a
  done
  ver=$(echo "$flags" | sed 's/.*main\.version=\([^ ]*\).*/\1/')
  "$STUB_MKFAKE" "$ver" "$out"
  ;;
*) echo "stub go: unexpected call: $*" >&2; exit 1 ;;
esac
EOF
# docker is only ever looked up (`command -v docker`); a case that wants one adds `use docker`.
cat >"$tmp/stubdefs/docker" <<'EOF'
#!/bin/sh
echo "stub docker: unexpected call: $*" >&2
exit 1
EOF
# Without a working sha256sum on PATH, setup.sh must fall back to shasum -a 256.
cat >"$tmp/stubdefs/shasum" <<EOF
#!/bin/sh
[ "\$1" = -a ] && [ "\$2" = 256 ] || { echo "stub shasum: unexpected call: \$*" >&2; exit 1; }
shift 2
echo shasum >>"\$STUB_CALLS"
exec "$sha256sum_real" "\$@"
EOF
chmod +x "$tmp/mkfake" "$tmp"/stubdefs/*

# ---- case plumbing ---------------------------------------------------------------------
# newcase NAME: a fresh sandbox; sets C, PFX (the default install dir, not yet created).
newcase() {
  C=$tmp/$1
  rm -rf "$C"
  mkdir -p "$C/stubs" "$C/other" "$C/home" "$C/tmp" "$C/rel" "$C/tools"
  cp -P "$tmp"/tools/* "$C/tools/"
  PFX=$C/home/.local/bin
  : >"$C/calls"
  use uname
  use curl
  export STUB_REL=$C/rel STUB_CALLS=$C/calls LOG=$C/log STUB_MKFAKE=$tmp/mkfake
  echo "-- $1"
}
use() { # STUB...: put stubs on the case's PATH
  for s in "$@"; do ln -s "$tmp/stubdefs/$s" "$C/stubs/$s"; done
}
# mkrelease VER [latest]: a fake release for every platform, with a real SHA256SUMS.
mkrelease() {
  local ver=$1 n=${1#v} os arch
  mkdir -p "$C/rel/$ver" "$C/stage"
  "$tmp/mkfake" "$ver" "$C/stage/culibox"
  local members=culibox
  # MKREL_ABDUCO=1: the tarballs also carry an abduco; =symlink: an abduco symlink.
  case ${MKREL_ABDUCO:-} in
    1)
      printf '#!/bin/sh\necho "abduco-0.6 bundled"\n' >"$C/stage/abduco"
      chmod 755 "$C/stage/abduco"
      members="culibox abduco"
      ;;
    symlink)
      ln -s /bin/sh "$C/stage/abduco"
      members="culibox abduco"
      ;;
  esac
  for os in linux darwin; do
    for arch in amd64 arm64; do
      # shellcheck disable=SC2086 # members is a word list
      tar -C "$C/stage" -czf "$C/rel/$ver/culibox_${n}_${os}_${arch}.tar.gz" $members
    done
  done
  (cd "$C/rel/$ver" && sha256sum culibox_*.tar.gz >SHA256SUMS)
  if [ "${2:-}" = latest ]; then echo "$ver" >"$C/rel/LATEST"; fi
}
# installed VER [DIR]: a fake culibox already in the install dir.
installed() {
  mkdir -p "${2:-$PFX}"
  "$tmp/mkfake" "$1" "${2:-$PFX}/culibox"
}
# run_setup ARGS...: setup.sh under dash with the reduced PATH. Sets rc; output in $C/out.
run_setup() {
  rc=0
  env -i PATH="$C/stubs:$C/other:$C/tools${EXTRA_PATH:+:$EXTRA_PATH}" HOME="$C/home" TMPDIR="$C/tmp" \
    LOG="$LOG" STUB_REL="$STUB_REL" STUB_CALLS="$STUB_CALLS" STUB_MKFAKE="$STUB_MKFAKE" \
    STUB_OS="${STUB_OS:-Linux}" STUB_ARCH="${STUB_ARCH:-x86_64}" STUB_VIS="${STUB_VIS:-}" \
    STUB_ATTEST_RC="${STUB_ATTEST_RC:-0}" STUB_GOVERSION="${STUB_GOVERSION:-go1.26.5}" \
    STUB_GOMOD="${STUB_GOMOD:-1.26.5}" STUB_GH_UNAUTHED="${STUB_GH_UNAUTHED:-}" \
    STUB_GH_NO_ATTEST="${STUB_GH_NO_ATTEST:-}" STUB_ABDUCO_INSTALLER="${STUB_ABDUCO_INSTALLER:-}" \
    STUB_ABDUCO_INSTALL_FAIL="${STUB_ABDUCO_INSTALL_FAIL:-}" \
    STUB_API="${STUB_API:-}" STUB_GH_VIEW_ERR="${STUB_GH_VIEW_ERR:-}" \
    STUB_GH_VIEW_NOTICE="${STUB_GH_VIEW_NOTICE:-}" \
    STUB_CONFIGURED_RC="${STUB_CONFIGURED_RC:-3}" STUB_SERVICE_RC="${STUB_SERVICE_RC:-3}" \
    STUB_BOX_RC="${STUB_BOX_RC:-0}" STUB_DOCTOR_RC="${STUB_DOCTOR_RC:-0}" \
    "$SH" "$script" "$@" >"$C/out" 2>&1 </dev/null || rc=$?
}
show() { sed 's/^/        | /' "$C/out" | tail -12 >&2 || true; }

ok_rc() { # MESSAGE
  if [ "$rc" -eq 0 ]; then pass "$1"; else
    fail "$1 (exit $rc, want 0)"
    show
  fi
}
bad_rc() { # MESSAGE
  if [ "$rc" -ne 0 ]; then pass "$1"; else
    fail "$1 (exit 0, want nonzero)"
    show
  fi
}
says() { # PATTERN MESSAGE: the output matches the fixed string
  if grep -qF -- "$1" "$C/out"; then pass "$2"; else
    fail "$2 (output lacks '$1')"
    show
  fi
}
silent() { # PATTERN MESSAGE: the output does not match the fixed string
  if grep -qF -- "$1" "$C/out"; then fail "$2 (output has '$1')"; else pass "$2"; fi
}
nothing_installed() { # MESSAGE
  if [ -z "$(ls -A "$PFX" 2>/dev/null)" ]; then pass "$1"; else fail "$1 ($PFX holds: $(ls -A "$PFX"))"; fi
}
version_of() { # BINARY -> its version tag
  "$1" version | sed -n 's/^culibox \([^ ]*\) .*/\1/p'
}
installed_is() { # VER MESSAGE
  local got=none
  [ -x "$PFX/culibox" ] && got=$(version_of "$PFX/culibox")
  if [ "$got" = "$1" ]; then pass "$2"; else fail "$2 (installed is $got, want $1)"; fi
}
init_ran() { # MESSAGE: a line exactly `init` (not `init -check`)
  if grep -qx 'init' "$LOG" 2>/dev/null; then pass "$1"; else fail "$1 (no init line in $LOG: $(cat "$LOG" 2>/dev/null))"; show; fi
}
init_not_run() { # MESSAGE
  if grep -qx 'init' "$LOG" 2>/dev/null; then fail "$1 ($(cat "$LOG"))"; else pass "$1"; fi
}
ran() { # CMD MESSAGE: the fake culibox was run with exactly these arguments
  if grep -qxF -- "$1" "$LOG" 2>/dev/null; then pass "$2"; else fail "$2 (no '$1' line in $LOG: $(cat "$LOG" 2>/dev/null))"; show; fi
}
not_ran() { # CMD MESSAGE
  if grep -qxF -- "$1" "$LOG" 2>/dev/null; then fail "$2 ($(cat "$LOG"))"; else pass "$2"; fi
}
before() { # CMD1 CMD2 MESSAGE: both ran, and the first line of CMD1 comes before CMD2's
  local a b
  a=$(grep -nxF -- "$1" "$LOG" 2>/dev/null | head -1 | cut -d: -f1 || true)
  b=$(grep -nxF -- "$2" "$LOG" 2>/dev/null | head -1 | cut -d: -f1 || true)
  if [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]; then pass "$3"; else fail "$3 ('$1' at line ${a:-none}, '$2' at line ${b:-none})"; fi
}
called() { # PATTERN MESSAGE: a stub was called with this
  if grep -q -- "$1" "$C/calls"; then pass "$2"; else fail "$2 (no call matching '$1')"; fi
}
not_called() { # PATTERN MESSAGE
  if grep -q -- "$1" "$C/calls"; then fail "$2 ($(grep -- "$1" "$C/calls" | head -1))"; else pass "$2"; fi
}

# MIN_VERSION is read from the script, so bumping it on tagging does not break the test.
min=$(sed -n 's/^MIN_VERSION="\(v[0-9.]*\)".*/\1/p' "$script" 2>/dev/null || true)
min=${min:-v0.35.0}
mmaj=${min#v}
mmaj=${mmaj%%.*}
mmin=${min#v*.}
mmin=${mmin%%.*}
newer=v$mmaj.$((mmin + 1)).0

# ---- cases -----------------------------------------------------------------------------
case_happy() {
  newcase happy
  mkrelease "$min" latest
  run_setup
  ok_rc "default run succeeds"
  installed_is "$min" "the newest release is installed in the default prefix"
  init_ran "init is exec'd"
  says "==> " "each step is announced with ==>"
}
case_default_prefix() {
  newcase default_prefix
  mkrelease "$min" latest
  run_setup
  if [ -x "$C/home/.local/bin/culibox" ]; then pass "default prefix is \$HOME/.local/bin"; else
    fail "default prefix is \$HOME/.local/bin (not installed there)"
    show
  fi
}
case_tampered() {
  newcase tampered
  mkrelease "$min" latest
  printf 'X' | dd of="$C/rel/$min/culibox_${min#v}_linux_amd64.tar.gz" bs=1 seek=24 conv=notrunc 2>/dev/null
  run_setup
  bad_rc "a tampered tarball is refused"
  nothing_installed "nothing is installed after a checksum failure"
  says "checksum" "the failure names the checksum"
  init_not_run "init does not run"
}
case_missing_sum_entry() {
  newcase missing_sum
  mkrelease "$min" latest
  grep -v linux_amd64 "$C/rel/$min/SHA256SUMS" >"$C/sums" || true
  cp "$C/sums" "$C/rel/$min/SHA256SUMS"
  run_setup
  bad_rc "a SHA256SUMS without the tarball is refused"
  nothing_installed "nothing is installed without a checksum entry"
  says "checksum" "the failure names the checksum"
}
case_no_release() {
  newcase no_release
  run_setup
  bad_rc "no published release fails"
  says "No published CuliBox release yet" "a 404 is reported as no release"
  says "Use --from-source" "the message points at --from-source"
  says "a pushed tag >= $min" "and says which tag a --from-source build needs"
  silent "404" "no raw 404 reaches the user"
}
# Anything but a 404 is not "no release": say what failed and how to go on.
case_api_rate_limit() {
  newcase api_rate_limit
  mkrelease "$min" latest
  STUB_API=403
  run_setup
  bad_rc "a rate-limited releases/latest call fails"
  says "HTTP 403" "the message names the status"
  says "rate limit" "and the likely cause"
  says "--version vX.Y.Z" "and points at --version"
  silent "No published CuliBox release" "a 403 is not reported as no release"
  nothing_installed "nothing is installed"
}
case_api_network_failure() {
  newcase api_network
  mkrelease "$min" latest
  STUB_API=net
  run_setup
  bad_rc "an unreachable GitHub fails"
  says "curl exit 6" "the message names the curl exit code"
  says "--version vX.Y.Z" "and points at --version"
  silent "No published CuliBox release" "a network failure is not reported as no release"
  silent "Use --from-source" "and does not steer to a from-source build"
}
case_api_server_error() {
  newcase api_server_error
  STUB_API=500
  run_setup
  bad_rc "a GitHub 500 fails"
  says "HTTP 500" "the message names the status"
  silent "No published CuliBox release" "a 500 is not reported as no release"
}
case_api_reply_without_tag() {
  newcase api_notag
  STUB_API=notag
  run_setup
  bad_rc "a 200 reply with no tag_name fails"
  says "no tag_name" "the message says the reply had no tag"
  silent "No published CuliBox release" "and is not reported as no release"
}
case_api_pinned_version_skips_api_failure() {
  newcase api_pinned
  mkrelease "$min" latest
  STUB_API=403
  run_setup --version "$min"
  ok_rc "--version installs even when the releases/latest call would be rate limited"
  not_called "releases/latest" "and never makes it"
}
case_gh_no_release() {
  newcase gh_no_release
  use gh
  run_setup
  bad_rc "an authed gh with no release fails"
  says "No published CuliBox release yet" "gh's release-not-found is reported as no release"
}
case_gh_success_with_stderr_notice() {
  newcase gh_notice
  mkrelease "$min" latest
  use gh
  STUB_VIS=PRIVATE STUB_GH_VIEW_NOTICE="A new release of gh is available: 2.99.0"
  run_setup
  ok_rc "a gh that succeeds but prints a notice on stderr still installs"
  installed_is "$min" "the tag is gh's stdout, not its stderr"
  silent "A new release of gh" "and the notice is not taken for the tag"
}
case_api_curl_ignores_curlrc() {
  newcase api_curlrc
  mkrelease "$min" latest
  run_setup
  ok_rc "the lookup succeeds"
  called "curl-api first-arg -q" "and curl gets -q first, so a ~/.curlrc cannot change the lookup"
}
case_api_http_error_exit() {
  newcase api_exit22
  STUB_API=exit22
  run_setup
  bad_rc "a curl that fails with exit 22 fails"
  says "curl exit 22" "the message names the exit code"
  silent "No published CuliBox release" "and a curlrc-made 22 is not reported as no release"
}
case_gh_view_failure() {
  newcase gh_view_failure
  mkrelease "$min" latest
  use gh
  STUB_GH_VIEW_ERR="error connecting to api.github.com"
  run_setup
  bad_rc "a failing gh fails"
  says "error connecting to api.github.com" "gh's own message is shown"
  says "--version vX.Y.Z" "and points at --version"
  silent "No published CuliBox release" "a gh failure is not reported as no release"
}
case_below_min() {
  newcase below_min
  mkrelease v0.9.0 latest
  run_setup
  bad_rc "a release below MIN_VERSION is refused"
  says "predates" "the message says the release predates init"
  nothing_installed "nothing is installed"
  not_called "releases/download" "nothing is downloaded"
}
case_numeric_version_compare() {
  newcase numeric_compare
  mkrelease v0.100.0 latest
  run_setup
  ok_rc "v0.100.0 is not below $min (numeric, not string, comparison)"
  installed_is v0.100.0 "v0.100.0 is installed"
}
case_explicit_version() {
  newcase explicit_version
  mkrelease "$min" latest
  mkrelease "$newer"
  run_setup --version "$min"
  ok_rc "--version installs that release"
  installed_is "$min" "the pinned version is installed, not the newest"
  not_called "releases/latest" "a pinned version asks no one for the newest"
}
case_bad_version_format() {
  newcase bad_version
  mkrelease "$min" latest
  run_setup --version 0.34
  bad_rc "a malformed --version is refused"
  says "vX.Y.Z" "the message shows the format"
  nothing_installed "nothing is installed"
}
case_same_version() {
  newcase same_version
  mkrelease "$min" latest
  installed "$min"
  run_setup
  ok_rc "an up-to-date install is fine"
  not_called "releases/download" "the tarball is not downloaded again"
  init_ran "init is still exec'd"
  if [ -e "$PFX/culibox.prev" ]; then fail "no .prev for the same version"; else pass "no .prev for the same version"; fi
}
case_upgrade_keeps_prev() {
  newcase upgrade
  mkrelease "$min" latest
  installed v0.0.1
  run_setup
  ok_rc "an upgrade succeeds"
  installed_is "$min" "the new version is installed"
  if [ -x "$PFX/culibox.prev" ] && [ "$(version_of "$PFX/culibox.prev")" = v0.0.1 ]; then
    pass "the old binary is kept as culibox.prev"
  else fail "the old binary is kept as culibox.prev"; fi
  says "rollback: mv -f" "the rollback line is printed"
  says "$PFX/culibox.prev" "the rollback line names the .prev path"
  says "docs/UPGRADING.md" "the rollback points at the data restore"
  if [ -e "$PFX/culibox.new" ]; then fail "no culibox.new is left behind"; else pass "no culibox.new is left behind"; fi
}
# ---- upgrade: restart and check, not init -------------------------------------------------
# An install that is already set up (`init -check` says 0) keeps its answers: init does not
# run; the service restarts, the box image is brought up to date on Linux, doctor runs.
case_upgrade_configured_restarts_service() {
  newcase upgrade_service
  mkrelease "$min" latest
  installed v0.0.1
  use docker
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=0 run_setup
  ok_rc "an upgrade of a set-up install succeeds"
  installed_is "$min" "the new version is installed"
  init_not_run "init does not run on an upgrade"
  ran "service restart" "the service is restarted"
  ran "doctor" "doctor runs"
  ran "box setup" "the box image step runs (Linux, docker present)"
  before "service restart" "box setup" "the restart comes before the box image step"
  before "box setup" "doctor" "the box image step comes before doctor"
  says "already set up" "it says why init did not run"
  says "backs up the data root" "it says the restart takes the backup"
  says "stub service restart" "the restart's own output is shown, not swallowed"
  silent "culibox service install" "no install hint after a restart that worked"
}
case_upgrade_configured_no_service() {
  newcase upgrade_no_service
  mkrelease "$min" latest
  installed v0.0.1
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=3 run_setup
  ok_rc "an upgrade without an installed service succeeds"
  init_not_run "init does not run"
  ran "service restart" "the restart was tried"
  says "Restart CuliBox to use $min" "it says to restart, with the new version"
  says "culibox serve" "it prints the serve line"
  says "Ctrl-C" "it says how to stop the running one"
  says "backs up the data root" "it says the first start takes the backup"
  ran "doctor" "doctor runs"
}
case_upgrade_configured_restart_fails() {
  newcase upgrade_restart_fails
  mkrelease "$min" latest
  installed v0.0.1
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=1 run_setup
  ok_rc "a restart that fails does not fail the upgrade"
  says "the service did not restart cleanly (see above)" "it says the service did not restart cleanly"
  says "check its log" "it points at the service log"
  says "$C/home/.local/bin/culibox\" service install" "it prints the install hint with the installed binary path"
  init_not_run "init does not run"
  ran "doctor" "doctor runs"
}
case_upgrade_init_flag() {
  newcase upgrade_init_flag
  mkrelease "$min" latest
  installed v0.0.1
  use docker
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=0 run_setup --init
  ok_rc "--init on a set-up install succeeds"
  init_ran "--init runs init"
  not_ran "service restart" "--init does not restart the service"
  not_ran "doctor" "--init leaves doctor to init"
  not_ran "box setup" "--init leaves the box image to init"
  not_ran "init -check" "--init does not ask whether it is set up"
}
case_upgrade_old_binary_runs_init() {
  newcase upgrade_old_binary
  mkrelease "$min" latest
  installed v0.0.1
  use docker
  STUB_CONFIGURED_RC=2 run_setup
  ok_rc "a binary without init -check falls back to init"
  init_ran "init runs when -check cannot answer"
  not_ran "service restart" "no restart"
  not_ran "box setup" "init owns the box image"
}
case_upgrade_check_error_runs_init() {
  newcase upgrade_check_error
  mkrelease "$min" latest
  installed v0.0.1
  use docker
  STUB_CONFIGURED_RC=1 run_setup
  ok_rc "a config that does not load falls back to init"
  init_ran "init runs when -check errors"
  not_ran "service restart" "no restart"
  not_ran "box setup" "init owns the box image"
}
case_same_version_configured() {
  newcase same_version_configured
  mkrelease "$min" latest
  installed "$min"
  use docker
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=0 run_setup
  ok_rc "an up-to-date set-up install is fine"
  init_not_run "init does not run"
  not_ran "service restart" "nothing is restarted when the version did not change"
  not_ran "box setup" "no box image step when the version did not change"
  ran "doctor" "doctor runs"
  says "nothing to restart" "it says nothing was restarted"
  says "already installed" "it says the version was already there"
}
case_doctor_exit_code_is_setups() {
  newcase doctor_rc
  mkrelease "$min" latest
  installed v0.0.1
  STUB_CONFIGURED_RC=0 STUB_DOCTOR_RC=1 run_setup
  if [ "$rc" -eq 1 ]; then pass "setup.sh exits with doctor's code"; else fail "setup.sh exits with doctor's code (exit $rc, want 1)"; show; fi
  ran "doctor" "doctor ran"
}
case_fresh_install_runs_init() {
  newcase fresh_init
  mkrelease "$min" latest
  use docker
  STUB_CONFIGURED_RC=3 run_setup
  ok_rc "a fresh install succeeds"
  init_ran "a fresh install runs init"
  not_ran "service restart" "nothing to restart on a fresh install"
  not_ran "doctor" "setup.sh does not run doctor itself (init does)"
  not_ran "box setup" "init owns the box image"
  silent "already set up" "it does not claim the install was set up"
}
case_upgrade_linux_updates_image() {
  newcase upgrade_linux_image
  mkrelease "$min" latest
  installed v0.0.1
  use docker
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=3 run_setup
  ok_rc "a Linux upgrade with Docker succeeds"
  ran "box setup" "the box image is updated also when the service is not installed"
  before "service restart" "box setup" "the image step comes after the restart attempt"
  before "box setup" "doctor" "the image step comes before doctor"
  says "updating the box image" "the step is announced"
  silent "did not finish" "no failure note when it worked"
  silent "if culibox doctor below" "the macOS line is not printed on Linux"
}
case_upgrade_linux_image_fails() {
  newcase upgrade_linux_image_fails
  mkrelease "$min" latest
  installed v0.0.1
  use docker
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=0 STUB_BOX_RC=1 run_setup
  ok_rc "a box setup that fails does not fail the upgrade"
  ran "box setup" "box setup was tried"
  says "box setup did not finish (see above)" "it says it did not finish"
  says "run: culibox box setup" "it says how to retry"
  ran "doctor" "doctor still runs"
}
case_upgrade_linux_no_docker() {
  newcase upgrade_linux_no_docker
  mkrelease "$min" latest
  installed v0.0.1
  STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=0 run_setup
  ok_rc "an upgrade without Docker succeeds"
  not_ran "box setup" "box setup is not run without docker on PATH"
  silent "box image" "and nothing is said about the box image"
  silent "box setup" "no box setup noise either"
  ran "doctor" "doctor runs"
}
case_upgrade_darwin_prints_box_setup() {
  newcase upgrade_darwin
  mkrelease "$min" latest
  installed v0.0.1
  use docker
  STUB_OS=Darwin STUB_CONFIGURED_RC=0 STUB_SERVICE_RC=0 run_setup
  ok_rc "a macOS upgrade succeeds"
  not_ran "box setup" "box setup is never run on macOS (it can start or change the VM)"
  says "run: culibox box setup" "the line is printed"
  says "so it is not run for you" "it says why it is not run"
  ran "service restart" "the service restart still runs"
  ran "doctor" "doctor runs"
}
case_upgrade_darwin_same_version_silent() {
  newcase same_version_darwin
  mkrelease "$min" latest
  installed "$min"
  STUB_OS=Darwin STUB_CONFIGURED_RC=0 run_setup
  ok_rc "a macOS same-version run succeeds"
  silent "run: culibox box setup" "the box setup line is not printed when the version did not change"
}
case_unsupported_arch() {
  newcase arch
  mkrelease "$min" latest
  STUB_ARCH=riscv64
  run_setup
  bad_rc "an unsupported architecture is refused"
  says "unsupported" "the message says unsupported"
  nothing_installed "nothing is installed"
}
case_unsupported_os() {
  newcase os
  mkrelease "$min" latest
  STUB_OS=FreeBSD
  run_setup
  bad_rc "an unsupported OS is refused"
  says "unsupported" "the message says unsupported"
}
case_arch_names() {
  newcase arch_names
  mkrelease "$min" latest
  STUB_OS=Darwin STUB_ARCH=arm64
  run_setup
  ok_rc "darwin/arm64 resolves"
  called "culibox_${min#v}_darwin_arm64.tar.gz" "the darwin_arm64 tarball is the one fetched"
  newcase arch_names2
  mkrelease "$min" latest
  STUB_OS=Linux STUB_ARCH=aarch64
  run_setup
  ok_rc "linux/aarch64 resolves"
  called "culibox_${min#v}_linux_arm64.tar.gz" "aarch64 maps to arm64"
}
case_prefix() {
  newcase prefix
  mkrelease "$min" latest
  run_setup --prefix "$C/bin2"
  ok_rc "--prefix is accepted"
  if [ -x "$C/bin2/culibox" ]; then pass "installed under --prefix"; else fail "installed under --prefix"; fi
  if [ -e "$PFX" ]; then fail "nothing is written to the default prefix"; else pass "nothing is written to the default prefix"; fi
}
case_shadowed_on_path() {
  newcase shadowed
  mkrelease "$min" latest
  installed v9.9.9 "$C/other"
  EXTRA_PATH=$PFX
  run_setup
  ok_rc "the install succeeds"
  says "$C/other/culibox" "the shadowing culibox on PATH is named"
}
case_prefix_not_on_path() {
  newcase not_on_path
  mkrelease "$min" latest
  run_setup
  says "export PATH=\"$PFX:\$PATH\"" "a PATH hint is printed when the prefix is not on PATH"
  newcase on_path
  mkrelease "$min" latest
  EXTRA_PATH=$PFX
  run_setup
  silent "export PATH=" "no PATH hint when the prefix is on PATH"
}
case_shasum_fallback() {
  newcase shasum
  mkrelease "$min" latest
  use shasum
  rm "$C/tools/sha256sum"
  run_setup
  ok_rc "shasum -a 256 is used when sha256sum is missing"
  called shasum "shasum was the hash tool"
  installed_is "$min" "the tarball verified and installed"
}
case_no_hash_tool() {
  newcase nohash
  mkrelease "$min" latest
  rm "$C/tools/sha256sum"
  run_setup
  bad_rc "no hash tool at all fails closed"
  nothing_installed "nothing is installed"
}
case_from_source() {
  newcase from_source
  use git go
  run_setup --from-source --version "$min"
  ok_rc "--from-source builds and installs"
  installed_is "$min" "the built binary is installed"
  init_ran "init is exec'd"
  if grep -q "^go cgo=0 cwd=$C/tmp/[^ ]*/src .*-trimpath .*main.version=$min .*main.commit=abc1234 .*-o $C/tmp/[^/ ]*/culibox ./cmd/culibox" "$C/calls"; then
    pass "go build: CGO off, trimpath, version and clone commit stamped, output in the work dir"
  else
    fail "go build line is wrong: $(grep '^go ' "$C/calls" || echo none)"
  fi
  called "clone .*--depth 1 .*--branch $min" "a shallow clone of the tag"
  if ls -d "$C/tmp"/* >/dev/null 2>&1; then fail "the work dir is removed on exit ($(ls "$C/tmp"))"; else pass "the work dir is removed on exit"; fi
}
case_from_source_resolves_version() {
  newcase from_source_latest
  use git go
  mkrelease "$min" latest
  run_setup --from-source
  ok_rc "--from-source without --version uses the newest release"
  installed_is "$min" "that version is built"
  newcase from_source_below_min
  use git go
  mkrelease v0.9.0 latest
  run_setup --from-source
  bad_rc "--from-source honours MIN_VERSION"
  says "predates" "and says why"
  not_called "^git clone" "nothing is cloned"
}
case_from_source_no_go_linux() {
  newcase no_go
  use git
  run_setup --from-source --version "$min"
  bad_rc "no go on linux fails"
  says "https://go.dev/dl/" "the official Go link is printed"
  nothing_installed "nothing is installed"
}
case_from_source_old_go() {
  newcase old_go
  use git go
  STUB_GOVERSION=go1.20.1
  run_setup --from-source --version "$min"
  bad_rc "a go older than go.mod asks for is refused"
  says "https://go.dev/dl/" "the official Go link is printed"
  says "1.26.5" "the needed version is named"
  nothing_installed "nothing is installed"
}
case_from_source_no_git() {
  newcase no_git
  use go
  run_setup --from-source --version "$min"
  bad_rc "no git fails"
  says "git" "git is named"
}
case_from_source_darwin_no_go_no_tty() {
  newcase darwin_no_go
  use git
  cat >"$C/stubs/brew" <<'EOF'
#!/bin/sh
echo "brew $*" >>"$STUB_CALLS"
EOF
  chmod +x "$C/stubs/brew"
  STUB_OS=Darwin STUB_ARCH=arm64
  if ! command -v setsid >/dev/null 2>&1; then
    echo "SKIP darwin brew prompt without a terminal (no setsid)"
    return 0
  fi
  # A new session has no controlling terminal, so /dev/tty cannot be opened: an answer
  # that cannot be read must count as no.
  rc=0
  setsid -w env -i PATH="$C/stubs:$C/other:$C/tools" HOME="$C/home" TMPDIR="$C/tmp" LOG="$LOG" \
    STUB_REL="$STUB_REL" STUB_CALLS="$STUB_CALLS" STUB_MKFAKE="$STUB_MKFAKE" STUB_OS=Darwin STUB_ARCH=arm64 \
    "$SH" "$script" --from-source --version "$min" >"$C/out" 2>&1 </dev/null || rc=$?
  bad_rc "darwin without go and without a terminal stops"
  not_called "^brew" "brew is never run without a typed y"
  says "brew install go" "the exact command is printed"
}
case_from_source_darwin_no_go_no_brew() {
  newcase darwin_no_brew
  use git
  STUB_OS=Darwin STUB_ARCH=arm64
  run_setup --from-source --version "$min"
  bad_rc "darwin without go and without brew stops"
  says '/bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"' "the official Homebrew line is printed"
  says "https://brew.sh" "with the brew.sh link"
  not_called "^brew" "brew is never run"
  not_called "^curl" "curl is never run"
  nothing_installed "nothing is installed"
}
case_attest_public_fail() {
  newcase attest_fail
  mkrelease "$min" latest
  use gh
  STUB_VIS=PUBLIC STUB_ATTEST_RC=1
  run_setup
  bad_rc "a failed attestation on a public repo is fatal"
  says "rejected culibox_${min#v}_linux_amd64.tar.gz;" "the message names the rejected tarball"
  nothing_installed "nothing is installed"
  called "attestation verify .*--repo culiops/culibox" "gh attestation verify ran against the repo"
  init_not_run "init does not run"
}
case_attest_public_pass() {
  newcase attest_pass
  mkrelease "$min" latest
  use gh
  STUB_VIS=PUBLIC STUB_ATTEST_RC=0
  run_setup
  ok_rc "a verified attestation installs"
  installed_is "$min" "installed"
  silent "provenance not checked" "no 'not checked' line when it was checked"
}
case_attest_private_skips() {
  newcase attest_private
  mkrelease "$min" latest
  use gh
  STUB_VIS=PRIVATE
  run_setup
  ok_rc "a private repo installs"
  says "skipped: attestations" "the skip is printed"
  installed_is "$min" "installed"
  called "release download $min" "gh release download fetched the files"
  not_called "^curl .*releases/download" "curl was not used for the files"
  not_called "attestation verify" "no attestation check on a private repo"
}
case_attest_public_no_gh() {
  newcase attest_no_gh
  mkrelease "$min" latest
  run_setup
  ok_rc "no gh: the checksum alone installs"
  says "provenance not checked" "the missing provenance check is visible"
  says "only the checksum was checked" "the line says what was checked"
  installed_is "$min" "installed"
}
case_gh_unauthed_is_absent() {
  newcase gh_unauthed
  mkrelease "$min" latest
  use gh
  STUB_GH_UNAUTHED=1
  run_setup
  ok_rc "an unauthenticated gh is treated as absent"
  says "provenance not checked" "and the missing provenance check is visible"
  not_called "release download" "files come from curl"
  not_called "attestation verify" "no attestation call"
}
case_gh_without_attestation() {
  newcase gh_old
  mkrelease "$min" latest
  use gh
  STUB_GH_NO_ATTEST=1 STUB_VIS=PUBLIC
  run_setup
  ok_rc "a gh without the attestation command installs on the checksum"
  says "provenance not checked" "and says so"
  not_called "attestation verify" "no attestation call"
}
case_gh_resolves_latest() {
  newcase gh_latest
  mkrelease "$min" latest
  use gh
  STUB_VIS=PRIVATE
  run_setup
  called "release view --repo culiops/culibox --json tagName" "an authed gh resolves the newest release"
  not_called "api.github.com" "no api.github.com call when gh did it"
}
# ---- bundled abduco (#317) -------------------------------------------------------------
# A file that just exists, for cc and make.
tool_stub() { # NAME...: a no-op tool in $C/other
  for n in "$@"; do
    printf '#!/bin/sh\nexit 0\n' >"$C/other/$n"
    chmod 755 "$C/other/$n"
  done
}
case_abduco_bundled() {
  newcase abduco_bundled
  MKREL_ABDUCO=1 mkrelease "$min" latest
  run_setup
  ok_rc "a tarball with abduco installs"
  if [ -x "$PFX/abduco" ] && "$PFX/abduco" | grep -q bundled; then pass "the bundled abduco is installed next to culibox"; else
    fail "the bundled abduco is installed next to culibox"
    show
  fi
  says "installing $PFX/abduco" "the abduco install is announced"
  if [ -e "$PFX/abduco.new" ]; then fail "no abduco.new is left behind"; else pass "no abduco.new is left behind"; fi
}
case_abduco_absent() {
  newcase abduco_absent
  mkrelease "$min" latest
  run_setup
  ok_rc "a tarball without abduco still installs"
  if [ -e "$PFX/abduco" ]; then fail "no abduco appears from nowhere"; else pass "no abduco appears from nowhere"; fi
  says "culibox init checks for abduco" "the output says init will check for abduco"
}
case_abduco_absent_on_path() {
  newcase abduco_absent_on_path
  mkrelease "$min" latest
  tool_stub abduco
  run_setup
  ok_rc "a tarball without abduco installs when abduco is on PATH"
  silent "does not include abduco" "no abduco note when one is on PATH"
}
case_abduco_identical() {
  newcase abduco_identical
  MKREL_ABDUCO=1 mkrelease "$min" latest
  mkdir -p "$PFX"
  cp -p "$C/stage/abduco" "$PFX/abduco"
  run_setup
  ok_rc "an identical abduco is fine"
  if [ -e "$PFX/abduco.prev" ]; then fail "no abduco.prev for an identical file"; else pass "no abduco.prev for an identical file"; fi
}
case_abduco_keeps_prev() {
  newcase abduco_keeps_prev
  MKREL_ABDUCO=1 mkrelease "$min" latest
  mkdir -p "$PFX"
  printf '#!/bin/sh\necho mine\n' >"$PFX/abduco"
  chmod 755 "$PFX/abduco"
  run_setup
  ok_rc "replacing a different abduco succeeds"
  if "$PFX/abduco" | grep -q bundled; then pass "the bundled abduco replaces it"; else fail "the bundled abduco replaces it"; fi
  if [ -f "$PFX/abduco.prev" ] && grep -q mine "$PFX/abduco.prev"; then pass "the old abduco is kept as abduco.prev"; else
    fail "the old abduco is kept as abduco.prev"
    show
  fi
  says "$PFX/abduco.prev" "the output names abduco.prev"
}
case_abduco_symlink_member() {
  newcase abduco_symlink
  MKREL_ABDUCO=symlink mkrelease "$min" latest
  run_setup
  bad_rc "a tarball whose abduco is a symlink is refused"
  nothing_installed "nothing is installed"
  says "does not hold a regular file named abduco" "the failure names abduco"
  init_not_run "init does not run"
}
case_from_source_builds_abduco() {
  newcase from_source_abduco
  use git go
  tool_stub cc make
  export STUB_ABDUCO_INSTALLER=1
  run_setup --from-source --version "$min"
  ok_rc "--from-source with cc and make succeeds"
  called "install-abduco $C/tmp/" "the clone's pinned abduco installer runs in the work dir"
  if [ -x "$PFX/abduco" ] && "$PFX/abduco" | grep -q built; then pass "the built abduco is installed next to culibox"; else
    fail "the built abduco is installed next to culibox"
    show
  fi
}
case_from_source_abduco_on_path() {
  newcase from_source_abduco_on_path
  use git go
  tool_stub cc make abduco
  export STUB_ABDUCO_INSTALLER=1
  run_setup --from-source --version "$min"
  ok_rc "--from-source with abduco on PATH succeeds"
  not_called "install-abduco" "abduco is not built when one is on PATH"
  if [ -e "$PFX/abduco" ]; then fail "nothing is installed for abduco"; else pass "nothing is installed for abduco"; fi
}
case_from_source_no_cc() {
  newcase from_source_no_cc
  use git go
  export STUB_ABDUCO_INSTALLER=1
  run_setup --from-source --version "$min"
  ok_rc "--from-source without cc still installs culibox"
  not_called "install-abduco" "abduco is not built without cc"
  says "install abduco" "the output says how to get abduco"
  says "needs cc and make" "the output names the missing tools"
}
case_from_source_abduco_build_fails() {
  newcase from_source_abduco_fails
  use git go
  tool_stub cc make
  export STUB_ABDUCO_INSTALLER=1 STUB_ABDUCO_INSTALL_FAIL=1
  run_setup --from-source --version "$min"
  ok_rc "a failed abduco build does not stop the culibox install"
  installed_is "$min" "culibox is installed"
  says "could not build abduco" "the failure is reported"
}

case_no_sudo() {
  newcase hygiene
  if grep -En '(^|[^[:alnum:]_.-])sudo([^[:alnum:]_-]|$)' "$script" | grep -v '^[0-9]*:[[:space:]]*#' | grep -v 'no sudo' >"$C/hits"; then
    fail "setup.sh mentions sudo outside comments: $(head -1 "$C/hits")"
  else pass "setup.sh never runs sudo"; fi
}
case_shellcheck() {
  if command -v shellcheck >/dev/null 2>&1; then
    if shellcheck -s sh "$script" >"$tmp/sc.out" 2>&1; then pass "shellcheck -s sh is clean"; else
      fail "shellcheck -s sh found problems"
      sed 's/^/        | /' "$tmp/sc.out" | head -30 >&2
    fi
  else
    echo "SKIP shellcheck (not installed)"
  fi
}

for c in $(declare -F | awk '$3 ~ /^case_/ {print $3}'); do
  echo "== $c"
  # A subshell: a case's exports (STUB_*, EXTRA_PATH) must not leak into the next.
  ( "$c" ) || fail "$c aborted"
done

nfail=$(wc -l <"$tmp/fails" | tr -d ' ')
npass=$(wc -l <"$tmp/passes" | tr -d ' ')
echo
if [ "$nfail" -ne 0 ]; then
  echo "setup_test: $nfail failed, $npass passed" >&2
  exit 1
fi
echo "setup_test: all $npass checks passed"
