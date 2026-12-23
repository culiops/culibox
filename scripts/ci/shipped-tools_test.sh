#!/usr/bin/env bash
# Offline test for scripts/ci/shipped-tools.sh: a fake pin table, a fake `gh`
# and a fake `curl` that answer from files and record every call, and a fake
# `sleep`. Nothing here reaches GitHub or Google.
# The hostile answers below are shell text meant literally.
# shellcheck disable=SC2016
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
script=$here/shipped-tools.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/api" "$tmp/ghconfig"

cat >"$tmp/bin/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$1 $2" >>"$FAKE/calls"
case "$1 $2" in
"api repos/"*)
  repo=${2#repos/}
  repo=${repo%/releases?per_page=30}
  cat "$FAKE/api/${repo//\//_}.json"
  ;;
"issue list")
  filter=""
  while [ "$#" -gt 0 ]; do
    case $1 in
    --jq) filter=$2 ;;
    --author) printf '%s' "$2" >"$FAKE/author" ;;
    esac
    shift
  done
  jq -r "$filter" "$FAKE/issues.json"
  ;;
"issue create" | "issue edit" | "issue close")
  [ "$2" = create ] || printf '%s' "$3" >"$FAKE/number"
  while [ "$#" -gt 0 ]; do
    case $1 in
    --title) printf '%s' "$2" >"$FAKE/title" ;;
    --body) printf '%s\n' "$2" >"$FAKE/body" ;;
    --comment) printf '%s\n' "$2" >"$FAKE/comment" ;;
    esac
    shift
  done
  ;;
*)
  echo "fake gh: unexpected call: $*" >&2
  exit 64
  ;;
esac
EOF
# The one address the script may fetch, with no other word after the flags it
# is known to use.
cat >"$tmp/bin/curl" <<'EOF2'
#!/usr/bin/env bash
set -euo pipefail
printf 'curl %s\n' "$*" >>"$FAKE/calls"
if [ "$*" != "-fsS --proto =https --max-time 60 --max-filesize 5000000 https://dl.google.com/dl/cloudsdk/channels/rapid/components-2.json" ]; then
  echo "fake curl: unexpected call: $*" >&2
  exit 64
fi
cat "$FAKE/api/gcloud.json"
EOF2
printf '#!/bin/sh\nexit 0\n' >"$tmp/bin/sleep"
chmod +x "$tmp/bin/gh" "$tmp/bin/curl" "$tmp/bin/sleep"
export FAKE=$tmp PATH="$tmp/bin:$PATH"
# Were the fake ever missed, the real gh would have no login to write with.
export GH_CONFIG_DIR=$tmp/ghconfig
unset GH_TOKEN GITHUB_TOKEN GH_REPO GITHUB_STEP_SUMMARY
[ "$(command -v gh)" = "$tmp/bin/gh" ] && [ "$(command -v curl)" = "$tmp/bin/curl" ] || {
  echo "FAIL: the fake gh and curl are not first on PATH" >&2
  exit 1
}

fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}
pass() { echo "ok:   $*"; }
reset() {
  rm -f "$tmp/calls" "$tmp/title" "$tmp/body" "$tmp/comment" "$tmp/number" "$tmp/author"
  printf '[]' >"$tmp/issues.json"
  : >"$tmp/calls"
}
run() { # ARGS...: sets rc; output in $tmp/out and $tmp/err
  rc=0
  bash "$script" "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
}
report() { run -i -f "$tmp/pins.go" -d 2026-12-22; }
expect_rc() { # WANT MESSAGE
  if [ "$rc" = "$1" ]; then pass "$2"; else
    fail "$2 (exit $rc)"
    sed 's/^/        | /' "$tmp/out" "$tmp/err" >&2
  fi
}
has() { # FILE TEXT MESSAGE
  if grep -qF -- "$2" "$tmp/$1" 2>/dev/null; then pass "$3"; else
    fail "$3 (no '$2' in $1)"
    [ ! -f "$tmp/$1" ] || sed 's/^/        | /' "$tmp/$1" >&2
  fi
}
lacks() { # FILE TEXT MESSAGE
  if grep -qF -- "$2" "$tmp/$1" 2>/dev/null; then fail "$3 ('$2' is in $1)"; else pass "$3"; fi
}
same() { # FILE WANT MESSAGE: the file is WANT, a last newline aside
  if [ -f "$tmp/$1" ] && [ "$(cat "$tmp/$1")" = "$2" ]; then pass "$3"; else
    fail "$3"
    diff <(printf '%s\n' "$2") "$tmp/$1" | sed 's/^/        | /' >&2 || true
  fi
}
untouched() { # MESSAGE: nothing was asked of or written to the issues
  if grep -q '^issue ' "$tmp/calls"; then fail "$1 ($(grep '^issue ' "$tmp/calls" | tr '\n' ' '))"; else pass "$1"; fi
}

# ---- fixtures ------------------------------------------------------------------------------

# The shape of internal/library/shipped_tools.go. alpha names its version in the
# file, beta does not, gcloud is not a GitHub release and has its own check.
tab=$(printf '\t')
pin() { # NAME VERSION URL_AMD64 URL_ARM64
  cat <<EOF
${tab}{
${tab}${tab}Name: "$1", Description: "A test tool",
${tab}${tab}Spec: ToolSpec{
${tab}${tab}${tab}Version: "$2",
${tab}${tab}${tab}Files: []ToolFile{
${tab}${tab}${tab}${tab}{Arch: "amd64", Format: "bare", Size: 1,
${tab}${tab}${tab}${tab}${tab}URL:    "$3",
${tab}${tab}${tab}${tab}${tab}SHA256: "00"},
${tab}${tab}${tab}${tab}{Arch: "arm64", Format: "bare", Size: 1,
${tab}${tab}${tab}${tab}${tab}URL:    "$4",
${tab}${tab}${tab}${tab}${tab}SHA256: "00"},
${tab}${tab}${tab}},
${tab}${tab}${tab}Programs: []ToolProgram{{Name: "$1", Path: "$1"}},
${tab}${tab}},
${tab}},
EOF
}
dl=https://github.com/acme
alpha=$(pin alpha 1.9.0 $dl/alpha/releases/download/v1.9.0/alpha_1.9.0_linux_x64.tar.gz \
  $dl/alpha/releases/download/v1.9.0/alpha_1.9.0_linux_arm64.tar.gz)
beta=$(pin beta 2.0.0 $dl/beta/releases/download/v2.0.0/beta_linux_amd64 \
  $dl/beta/releases/download/v2.0.0/beta_linux_arm64)
gdl=https://dl.google.com/dl/cloudsdk/channels/rapid/downloads
gcloud=$(pin gcloud 571.0.0 $gdl/google-cloud-cli-571.0.0-linux-x86_64.tar.gz \
  $gdl/google-cloud-cli-571.0.0-linux-arm.tar.gz)
table() { { echo 'var shippedTools = []shippedTool{'; printf '%s\n' "$@"; echo '}'; } >"$tmp/pins.go"; }

sha() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }
asset() { jq -cn --arg n "$1" --arg d "$2" '{name: $n, digest: (if $d == "" then null else $d end)}'; }
release() { # TAG PUBLISHED [ASSET...]; flags through DRAFT and PRE
  local tag=$1 at=$2
  shift 2
  printf '%s\n' "$@" | jq -cs --arg t "$tag" --arg at "$at" --argjson draft "${DRAFT:-false}" --argjson pre "${PRE:-false}" \
    '{tag_name: $t, published_at: $at, draft: $draft, prerelease: $pre,
      name: "UPSTREAM NAME $(id)", body: "UPSTREAM NOTES @someone ${{ secrets.X }}",
      html_url: "https://example.com/UPSTREAM", assets: .}'
}
releases() { # REPO RELEASE...: newest first, as GitHub lists them
  local repo=$1
  shift
  printf '%s\n' "$@" | jq -cs . >"$tmp/api/acme_$repo.json"
}
alpha_release() { # VERSION PUBLISHED
  release "v$1" "$2" "$(asset "alpha_$1_linux_x64.tar.gz" "sha256:$(sha "amd-$1")")" \
    "$(asset "alpha_$1_linux_arm64.tar.gz" "sha256:$(sha "arm-$1")")" "$(asset alpha_checksums.txt "")"
}
pinned_alpha=$(alpha_release 1.9.0 2026-10-01T10:00:00Z)
beta_current=$(release v2.0.0 2026-09-01T00:00:00Z "$(asset beta_linux_amd64 "sha256:$(sha b)")")
# The shape of Google's components manifest, as far as it is read.
manifest() { # VERSION
  jq -cn --arg v "$1" '{components: [{id: "core", data: {source: "UPSTREAM $(id)"}}], version: $v,
    revision: 20261217203511, post_processing_command: "UPSTREAM components post-process"}' >"$tmp/api/gcloud.json"
}
table "$alpha" "$beta" "$gcloud"
releases beta "$beta_current"
manifest 571.0.0

# 1.10.0 is the newest old-enough one by version. 1.9.1 is a backport published
# after it, 2.0.0 and 3.0.0 are a draft and a prerelease, 1.11.0 is 13 days old.
# The tags from before the pin are not versions, as sops's old ones are not.
behind() {
  releases alpha \
    "$(alpha_release 1.11.0 2026-12-09T00:00:00Z)" \
    "$(PRE=true alpha_release 3.0.0 2026-11-20T00:00:00Z)" \
    "$(DRAFT=true alpha_release 2.0.0 2026-11-20T00:00:00Z)" \
    "$(alpha_release 1.9.1 2026-11-10T00:00:00Z)" \
    "$(alpha_release 1.10.0 2026-11-05T12:00:00Z)" \
    "$pinned_alpha" \
    "$(release 0.1 2019-01-01T00:00:00Z)"
}

want_body="A newer release is out for these pins of \`internal/library/shipped_tools.go\`. A GitHub release is listed once it is 14 days old; gcloud's age is not checked here.

## alpha 1.10.0

- pinned: 1.9.0
- offered: 1.10.0, released 2026-11-05
- amd64 \`alpha_1.10.0_linux_x64.tar.gz\`: \`sha256:$(sha amd-1.10.0)\`
- arm64 \`alpha_1.10.0_linux_arm64.tar.gz\`: \`sha256:$(sha arm-1.10.0)\`
- release notes: https://github.com/acme/alpha/releases/tag/v1.10.0

## To bump (a reviewed change, never automatic)

1. Read the release notes.
2. In \`internal/library/shipped_tools.go\` change the version, and for both files the URL, sha256 and size, then \`Published\`, \`Released\` and \`Checked\`. gitleaks moves together with \`scripts/ci/gitleaks-install.sh\` and \`.github/workflows/ci.yml\`.
3. Run \`go test ./internal/library/\`.

This issue is updated by the weekly shipped-tools workflow and closed once the pins catch up."

# ---- the report and the issue --------------------------------------------------------------

reset
behind
report
expect_rc 0 "a pin behind is not a failure"
same title "Shipped tools: 1 pin is behind" "the title counts one pin"
same body "$want_body" "the issue body"
has calls "issue create" "no open issue: one is created"
has author "app/github-actions" "only the bot's own issue is looked for"
lacks body UPSTREAM "no release name, notes or URL reaches the body"
lacks out UPSTREAM "no upstream text is printed"

reset
behind
jq -n '[{number: 4, title: "Shipped tools are great"}, {number: 7, title: "Shipped tools: 3 pins are behind"}]' >"$tmp/issues.json"
report
has calls "issue edit" "an open issue is updated"
lacks calls "issue create" "and no second one is created"
same number 7 "the one with the report's title"

reset
behind
run -f "$tmp/pins.go" -d 2026-12-22
expect_rc 0 "without -i"
untouched "without -i no issue is read or written"
has out "offered: 1.10.0" "without -i the report is printed"

reset
behind
GITHUB_STEP_SUMMARY=$tmp/summary report
has summary "offered: 1.10.0" "the report is in the run's summary"

# Exactly 14 days counts.
reset
releases alpha "$(alpha_release 1.10.0 2026-12-08T23:59:59Z)" "$pinned_alpha"
report
has body "offered: 1.10.0, released 2026-12-08" "a release 14 days old is offered"

# Two behind.
reset
behind
releases beta \
  "$(release v2.1.0 2026-10-01T00:00:00Z "$(asset beta_linux_amd64 "")")" \
  "$beta_current"
report
same title "Shipped tools: 2 pins are behind" "the title counts two pins"
has body "- amd64 \`beta_linux_amd64\`: GitHub gives no digest" "a file without a digest is said"
has body "- arm64 \`beta_linux_arm64\`: the release has no file of this name" "a missing file is said"
releases beta "$beta_current"

# All current.
reset
releases alpha "$pinned_alpha"
report
expect_rc 0 "every pin current"
lacks calls "issue create" "nothing to report: no issue"
lacks calls "issue close" "and none to close"

reset
jq -n '[{number: 7, title: "Shipped tools: 1 pin is behind", body: "## gcloud 572.0.0"}]' >"$tmp/issues.json"
report
has calls "issue close" "every pin caught up, gcloud too: the issue is closed"
same number 7 "the report's issue"
lacks comment "by hand" "no tool is left to check by hand"

# The pin has left the page GitHub gives: everything listed is newer.
reset
releases alpha "$(alpha_release 1.10.0 2026-11-05T12:00:00Z)"
report
has body "offered: 1.10.0" "a pin older than the page is still compared"

# A pin of a fix for an older line: the higher version was published before it.
reset
table "${alpha//1.9.0/1.9.1}" "$beta" "$gcloud"
releases alpha \
  "$(alpha_release 1.9.1 2026-11-10T00:00:00Z)" \
  "$(alpha_release 1.10.0 2026-11-05T12:00:00Z)" \
  "$(release 0.1 2019-01-01T00:00:00Z)"
report
expect_rc 0 "a higher version older than the pin is no failure"
has body "offered: 1.10.0, released 2026-11-05" "a higher version published before the pin is offered"
table "$alpha" "$beta" "$gcloud"

# A pin younger than 14 days (a security fix taken early) is simply not behind.
young=$(alpha_release 1.9.0 2026-12-15T00:00:00Z)
for also in "" "$(alpha_release 1.10.0 2026-12-20T00:00:00Z)" "$(alpha_release 1.8.0 2026-10-01T00:00:00Z)"; do
  reset
  releases alpha ${also:+"$also"} "$young"
  report
  expect_rc 0 "a young pin is no failure"
  has out "no pin is behind" "and is not behind"
  lacks out "Could not check" "and was checked"
done

# ---- gcloud: the newest version, from Google's components manifest ------------------------

# The pin is 571.0.0. Google releases about weekly, so gcloud is behind only at
# six major versions ahead.
reset
releases alpha "$pinned_alpha"
manifest 577.0.0
report
expect_rc 0 "gcloud behind is not a failure"
same title "Shipped tools: 1 pin is behind" "6 above: gcloud is counted like any other pin"
has body "## gcloud 577.0.0" "6 above: the newest version is listed"
has body "- pinned: 571.0.0" "beside the pinned one"
has body "choose one at least 14 days old" "the newest may be too young to pin"
has body "check its Python range against the image" "and what to check"
has body "- release notes: https://cloud.google.com/sdk/docs/release-notes" "with the release notes"
lacks body UPSTREAM "nothing but the version reaches the body"
lacks out UPSTREAM "nothing but the version is printed"
if [ "$(grep -c '^curl ' "$tmp/calls")" = 1 ]; then pass "one fetch"; else fail "want one curl"; fi

# 5 above, equal and lower are not behind, and an open issue may close. The
# distance counts major versions only, as numbers.
for v in 576.0.0 576.9.9 571.0.0 571.0.1 570.0.0 99.0.0; do
  reset
  manifest "$v"
  jq -n '[{number: 7, title: "Shipped tools: 1 pin is behind", body: "## gcloud 577.0.0"}]' >"$tmp/issues.json"
  report
  expect_rc 0 "manifest $v"
  has out "no pin is behind" "manifest $v: gcloud is not behind"
  lacks out "Could not check" "manifest $v: and was checked"
  has calls "issue close" "manifest $v: the open issue is closed"
done
for v in 577.9.9 1000.0.0 000577.0.0; do
  reset
  manifest "$v"
  report
  has body "## gcloud $v" "manifest $v: behind"
done
# A leading zero is not an octal number.
reset
table "$alpha" "$beta" "$(pin gcloud 008.0.0 $gdl/google-cloud-cli-008.0.0-linux-x86_64.tar.gz \
  $gdl/google-cloud-cli-008.0.0-linux-arm.tar.gz)"
manifest 014.0.0
report
expect_rc 0 "versions with leading zeros"
has body "## gcloud 014.0.0" "are read as decimal"
table "$alpha" "$beta" "$gcloud"

gfailing() { # a fresh run with gcloud's answer to come and nothing else behind
  reset
  releases alpha "$pinned_alpha"
  jq -n '[{number: 7, title: "Shipped tools: 1 pin is behind", body: "## gcloud 572.0.0"}]' >"$tmp/issues.json"
}
grefused() { # MESSAGE TEXT_IN_STDERR: gcloud fails, and is never taken as current
  expect_rc 1 "$1: the run fails"
  has err "$2" "$1: the log says why"
  has out "- gcloud: " "$1: the report says gcloud was not checked"
  has out "## Could not check" "$1: under its heading"
  lacks out "no pin is behind" "$1: and never that no pin is behind"
  untouched "$1: no issue is closed, rewritten or opened"
  lacks out UPSTREAM "$1: the answer is not printed"
  lacks err '$(id)' "$1: the answer is not echoed raw"
  if grep -q '^::add-mask' "$tmp/err" "$tmp/out"; then fail "$1: a forged workflow command"; else pass "$1: no forged workflow command"; fi
}
for v in '572.0.0; id' '572.0.0
::add-mask::x' '$(id)' '572.0' '572.0.0-rc1' ' 572.0.0' ''; do
  gfailing
  manifest "$v"
  report
  grefused "version $(printf '%q' "$v")" "gcloud: unexpected version"
done
for answer in '{"version": 572}' '{"version": ["572.0.0"]}' '{"revision": 1}' '[]' 'UPSTREAM not json' ''; do
  gfailing
  printf '%s' "$answer" >"$tmp/api/gcloud.json"
  report
  grefused "manifest $(printf '%q' "$answer")" "gcloud: the components manifest is not the expected JSON"
done
gfailing
rm "$tmp/api/gcloud.json"
report
grefused "the manifest cannot be read" "gcloud: cannot read Google's components manifest"
if [ "$(grep -c '^curl ' "$tmp/calls")" = 3 ]; then pass "the manifest is tried three times"; else fail "want 3 tries of the manifest"; fi

# Another tool behind: its issue is updated and says gcloud was not checked.
gfailing
releases beta "$(release v2.1.0 2026-10-01T00:00:00Z "$(asset beta_linux_amd64 "")")" "$beta_current"
report
expect_rc 1 "gcloud unread while another pin is behind"
has body "## beta 2.1.0" "the other pin is listed"
has body "- gcloud: cannot read Google's components manifest" "and gcloud is put under what was not checked"
lacks body "## gcloud" "never as a pin behind"
releases beta "$beta_current"
manifest 571.0.0

# A pin whose address is no download of the pinned version is not followed.
for moved_url in "https://example.com/google-cloud-cli-571.0.0-linux-x86_64.tar.gz" \
  "$gdl/google-cloud-cli-570.0.0-linux-x86_64.tar.gz" "$gdl/other-571.0.0-linux-x86_64.tar.gz"; do
  reset
  table "$alpha" "$beta" "$(pin gcloud 571.0.0 "$moved_url" $gdl/google-cloud-cli-571.0.0-linux-arm.tar.gz)"
  report
  expect_rc 1 "gcloud at $moved_url"
  has out "- gcloud: its download address is not a release of the pinned version" "$moved_url is a failed check"
done
table "$alpha" "$beta" "$gcloud"

# ---- one tool fails: the others are still reported -----------------------------------------

beta_behind=$(release v2.1.0 2026-10-01T00:00:00Z "$(asset beta_linux_amd64 "")")
failing() { # a fresh run in which beta is behind
  reset
  releases beta "$beta_behind" "$beta_current"
}
refused() { # MESSAGE TEXT_IN_STDERR: alpha fails, beta is behind
  expect_rc 1 "$1: the run fails"
  has err "$2" "$1: the log says why"
  has title "Shipped tools: 1 pin is behind" "$1: the other pin is still counted"
  has body "## beta 2.1.0" "$1: and listed"
  has body "## Could not check" "$1: the issue says what was not checked"
  has body "- alpha: " "$1: and names it"
  lacks calls "issue close" "$1: nothing is closed"
}
for tag in 'v1.10.0; id' 'v1.10.0
::add-mask::x' '$(id)' 'v1.10' 'v1.10.0-hotfix' 'www.example.test' ''; do
  failing
  releases alpha "$(release "$tag" 2026-11-05T00:00:00Z)" "$pinned_alpha"
  report
  refused "tag $(printf '%q' "$tag")" "alpha: unexpected release tag"
  lacks err '$(id)' "the tag is not echoed raw"
  [ -z "$tag" ] || lacks body "${tag:0:6}." "the tag stays out of the issue"
  lacks body 'www.' "no upstream word becomes a link in the issue"
  if grep -q '^::add-mask' "$tmp/err" "$tmp/out"; then fail "a tag forged a workflow command"; else pass "no forged workflow command"; fi
done

for digest in "sha256:$(sha x | cut -c1-63)" "sha256:$(sha x) \`id\`" "md5:abc" "sha256:$(sha x)
sha256:$(sha y)"; do
  failing
  releases alpha "$(release v1.10.0 2026-11-05T00:00:00Z "$(asset alpha_1.10.0_linux_x64.tar.gz "$digest")")" "$pinned_alpha"
  report
  refused "digest $(printf '%q' "${digest:0:20}")" "alpha: unexpected digest"
  lacks body "## alpha" "no half of alpha's section is listed"
done

failing
releases alpha "$(release v1.10.0 'yesterday $(id)' )" "$pinned_alpha"
report
refused "a date that is no timestamp" "alpha: unexpected release date"

failing
releases alpha
report
refused "no release at all" "alpha: no stable release"

failing
releases alpha "$(alpha_release 1.10.0 2026-12-20T00:00:00Z)"
report
refused "the pin gone and nothing old enough" "alpha: no stable release at least 14 days old"

failing
printf '{"message":"Not Found"}' >"$tmp/api/acme_alpha.json"
report
refused "an answer that is no list" "alpha: the release list is not the expected JSON"

failing
printf 'UPSTREAM not json' >"$tmp/api/acme_alpha.json"
report
refused "an answer that is no JSON" "alpha: the release list is not the expected JSON"
lacks err UPSTREAM "the answer is not echoed"

failing
rm "$tmp/api/acme_alpha.json"
GITHUB_STEP_SUMMARY=$tmp/summary report
refused "the API cannot be read" "alpha: cannot read the releases of acme/alpha"
has summary "## Could not check" "the run's summary says it too"
if [ "$(grep -c '^api repos/acme/alpha/' "$tmp/calls")" = 3 ]; then pass "tried three times"; else fail "want 3 tries"; fi
behind

# A command that fails inside one check must end that check: were set -e off
# there, a failed sort would read as "not behind".
failing
mkdir -p "$tmp/nosort"
printf '#!/bin/sh\nexit 1\n' >"$tmp/nosort/sort"
chmod +x "$tmp/nosort/sort"
releases beta "$beta_current"
PATH="$tmp/nosort:$PATH" report
expect_rc 1 "a command that fails inside a check: the run fails"
has out "- alpha: the check stopped on an unexpected error" "and the tool is not taken as current"

failing
table "${alpha//1.9.0\",/1.9\$(id)\",}" "$beta"
report
refused "a pinned version that is not x.y.z" "alpha: unexpected pinned version"

# Only gcloud has another source. Another pin the script cannot follow has failed.
mirror=$(pin mirror 1.0.0 https://example.com/mirror_amd64 https://example.com/mirror_arm64)
moved=$(pin moved 1.0.0 $dl/moved/releases/download/v0.9.0/moved_amd64 $dl/moved/releases/download/v0.9.0/moved_arm64)
failing
table "$mirror" "$moved" "$beta" "$gcloud"
report
expect_rc 1 "an address that is no release of the pin: the run fails"
has body "- mirror: its download address is not a release of the pinned version" "another host is a failed check"
has body "- moved: its download address is not a release of the pinned version" "so is another version's tag"
lacks body "- gcloud" "gcloud is current and not listed"
table "$alpha" "$beta" "$gcloud"

# Nothing behind and one failure: never closed, never called current.
reset
releases beta "$beta_current"
rm "$tmp/api/acme_alpha.json"
jq -n '[{number: 7, title: "Shipped tools: 1 pin is behind"}]' >"$tmp/issues.json"
report
expect_rc 1 "a failure with nothing behind"
untouched "no issue is closed, rewritten or opened"
has out "Shipped tools: 1 tool could not be checked" "the report says so"
lacks out "no pin is behind" "and never that no pin is behind"
lacks out "is current" "nor that the pins are current"

reset
rm "$tmp/api/acme_beta.json"
report
has out "Shipped tools: 2 tools could not be checked" "each failed tool is counted"
has out "- beta: cannot read the releases of acme/beta" "and listed"
releases beta "$beta_current"
behind

# ---- the whole run fails: nothing is written to the issues ---------------------------------

refused_all() { # MESSAGE TEXT_IN_STDERR
  expect_rc 1 "$1: refused"
  untouched "$1: no issue is read or written"
  has err "$2" "$1: says why"
}

# A table the reader no longer understands must not read as "all current".
reset
printf 'var shippedTools = []shippedTool{}\n' >"$tmp/pins.go"
report
refused_all "an empty table" "cannot read the pins"

reset
table "$alpha" "${tab}${tab}Name: \"nofiles\", Description: \"x\","
report
refused_all "a tool with no files" "cannot read the pins"

table "$alpha" "$beta" "$gcloud"
reset
run -f "$tmp/pins.go" -d '2026-13-99'
expect_rc 2 "a date that is none is bad usage"

if [ "$fails" -gt 0 ]; then
  echo "$fails failure(s)" >&2
  exit 1
fi
echo "all passed"
