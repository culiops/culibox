#!/usr/bin/env sh
# Run every check: Go (server), the script tests, the darwin and uidemo builds, node --test
# (browser-side pure functions) and lint.sh (the page's cross-script references, which no
# test can reach).
#
# `go test ./...` is the long pole and depends on nothing the other stages make, so it runs
# in the background while the other stages run one after another in the foreground; the real
# upgrade test starts servers and a 230 MB build in /tmp (a 512 MB tmpfs in a box), so it runs
# after go test has finished and freed its own temp files. Every stage still must pass: a failing
# stage does not stop the run (so one run reports every failure), its output is held back and
# printed again, with its name, after the last stage, and the exit status is 1.
set -e
cd "$(dirname "$0")/.."
# First, because it is instant and a formatting diff buried under a test run is
# a diff nobody reads. gofmt -l names files rather than failing, so the check has
# to be built from its output.
unformatted=$(gofmt -l . 2>/dev/null || true)
if [ -n "$unformatted" ]; then
  echo "gofmt: these files are not formatted — run 'gofmt -w' on them:" >&2
  echo "$unformatted" | sed 's/^/  /' >&2
  exit 1
fi
# ---- the stages ---------------------------------------------------------------------------
# Each stage is a function, run by run_stage in a subshell with `set -e`, so a stage stops at
# its first failing command exactly as the old flat script did.

# The macOS verify script runs offline against stubs, so a change to it is caught here
# and not on the Mac. bash, because the script and its test are bash 3.2 code.
stage_macos_verify() {
  bash scripts/macos-verify_test.sh
}
# The prod deploy script (kept previous binary, rollback line), against a stub go and
# systemctl in a throwaway checkout.
stage_deploy_prod() {
  bash scripts/deploy-prod_test.sh
}
# The installer (checksum, provenance, .prev + rollback, from-source) against stub curl, gh,
# git, go and uname and a fake release dir; shellcheck runs when it is installed.
stage_setup() {
  bash scripts/setup_test.sh
}
# The upgrade test (#229): its resolver and build steps offline (the real run is the last
# stage, below). The test package carries the upgrade build tag, so neither go vet ./...
# nor the darwin vet reaches it: vet it here (a tagless clone SKIPs the real run and would
# never compile it).
stage_upgrade_offline() {
  bash scripts/upgrade-test_test.sh
  go vet -tags upgrade ./internal/upgradetest/
  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go vet -tags upgrade ./internal/upgradetest/
}
# The release abduco build's refusals (download, pin, outdir), against a stub curl,
# and the release packing (members, setup.sh, SHA256SUMS), against a stub go.
stage_release() {
  sh scripts/release/build-abduco_test.sh
  sh scripts/release/build_test.sh
}
# The CI secret-scan script, against a stub gitleaks and a throwaway repo.
stage_ci_scripts() {
  bash scripts/ci/secret-scan_test.sh
  # The pinned Grype install's refusals (platform, sum before unpacking), against a stub curl.
  sh scripts/ci/install-grype_test.sh
  # The pinned Syft install's refusals (platform, sum before unpacking), against a stub curl.
  sh scripts/ci/install-syft_test.sh
  # The scan report (counts, accepted findings and their expiry, sanitising), against fixtures.
  sh scripts/ci/image-scan-report_test.sh
}
# gitleaks for the rules test and the branch scan below, at CI's pinned version: the one
# on PATH when it reports that version, else the same version built from its
# checksum-verified module source (a box has no scanner in its image; the first build
# takes a few minutes, then it is cached). A failed build stops this stage here.
stage_gitleaks() {
  gitleaks_dir=$(bash scripts/ci/gitleaks-install.sh)
  PATH="$gitleaks_dir:$PATH"
  bash scripts/ci/gitleaks-install_test.sh
  bash scripts/ci/branch-scan_test.sh
  # The private-identifier gitleaks rules, proven on made-up values.
  bash scripts/ci/gitleaks-rules_test.sh
  # The commits this checkout has and origin/main lacks, and its uncommitted files, with
  # .gitleaks.toml, as the host's pre-push gate will scan them: a box finds a leak before its
  # branch comes home (#381).
  bash scripts/ci/branch-scan.sh
}
# macOS runs only on a laptop this box cannot reach, so the darwin build must
# fail here, not there.
stage_darwin_uidemo() {
  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go vet ./...
  go vet -tags uidemo ./cmd/culibox
  go test -tags uidemo -run UIDemo ./cmd/culibox
  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go vet -tags uidemo ./cmd/culibox
  CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o /dev/null ./cmd/culibox
}
# The glob is required: `node --test <dir>` is broken on Node >= 22.6, where a bare
# directory resolves to itself and is executed as a script — reporting a failure
# whether or not the tests pass.
stage_jstest() {
  node --test "internal/web/jstest/*.test.js"
}
# The slowest of the foreground stages and the one that can skip itself.
stage_lint() {
  ./scripts/lint.sh
}
# The real upgrade test: builds the previous release and upgrades a throwaway data root to
# this checkout (prints SKIP in a clone with no previous tag). It starts real servers and
# abduco and builds into a /tmp dir of about 230 MB (measured), so it runs after go test.
stage_upgrade() {
  bash scripts/upgrade-test.sh
}

# ---- the runner ---------------------------------------------------------------------------
work=$(mktemp -d)
failed=
gopid=
stagepid=
t_run=$(date +%s)

stamp() { echo "test.sh: $(date +%H:%M:%S) $*"; }

# Only the PIDs this script started are ever signalled: go test's wrapper (which stops its own
# go test child) and the stage in flight.
cleanup() {
  for p in $gopid $stagepid; do
    kill "$p" 2>/dev/null || true
  done
  rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# note_done NAME RC SECS: print the stage's output, or hold it back for the end if it failed.
note_done() {
  if [ "$2" -eq 0 ]; then
    echo "----- $1"
    cat "$work/$1.log"
    stamp "$1 done in $3s"
  else
    failed="$failed $1"
    echo "$2" > "$work/$1.rc"
    stamp "$1 FAILED (exit $2) after $3s; its output is printed at the end"
  fi
}

# run_stage NAME FUNCTION: run FUNCTION as a stage, output to its own log. It runs as an
# async subshell that is waited for at once, not as a plain `( ... )`: `set -e` is ignored
# inside anything whose status is tested, and an untested async subshell keeps it.
run_stage() {
  stamp "$1 start"
  s=$(date +%s)
  rc=0
  ( set -e; "$2" ) >"$work/$1.log" 2>&1 &
  stagepid=$!
  wait "$stagepid" || rc=$?
  stagepid=
  note_done "$1" "$rc" "$(( $(date +%s) - s ))"
}

# go test ./... in the background. The wrapper subshell stops its go child when it is
# signalled and records the time go test really took (not the time the wait ended).
stamp "go-test start (background)"
(
  t0=$(date +%s)
  go test ./... >"$work/go-test.log" 2>&1 &
  g=$!
  trap 'kill "$g" 2>/dev/null' TERM HUP
  rc=0
  wait "$g" || rc=$?
  echo "$rc $(( $(date +%s) - t0 ))" > "$work/go-test.done"
  exit "$rc"
) &
gopid=$!

run_stage macos-verify stage_macos_verify
run_stage deploy-prod stage_deploy_prod
run_stage setup stage_setup
run_stage upgrade-offline stage_upgrade_offline
run_stage release stage_release
run_stage ci-scripts stage_ci_scripts
run_stage gitleaks stage_gitleaks
run_stage darwin-uidemo stage_darwin_uidemo
run_stage jstest stage_jstest
run_stage lint stage_lint

stamp "go-test: waiting for it (the foreground stages are done)"
rc=0
wait "$gopid" || rc=$?
gopid=
read -r _ gosecs < "$work/go-test.done" || gosecs=$(( $(date +%s) - t_run ))
note_done go-test "$rc" "$gosecs"

run_stage upgrade stage_upgrade

if [ -n "$failed" ]; then
  echo >&2
  echo "==================== test.sh: FAILED STAGES:$failed ====================" >&2
  for n in $failed; do
    echo >&2
    echo "-------------------- $n (exit $(cat "$work/$n.rc")) --------------------" >&2
    cat "$work/$n.log" >&2
  done
  echo >&2
  echo "test.sh: FAILED:$failed (total $(( $(date +%s) - t_run ))s)" >&2
  exit 1
fi
stamp "all stages passed in $(( $(date +%s) - t_run ))s"
