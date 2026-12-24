#!/usr/bin/env bash
# Report the shipped tool pins that are behind:
#   scripts/ci/shipped-tools.sh [-i] [-d YYYY-MM-DD] [-f shipped_tools.go]
#   scripts/ci/shipped-tools.sh -p [-f shipped_tools.go]
#
# For each pin that is a GitHub release it asks for the latest stable release at
# least 14 days old, the box image's rule. gcloud is no GitHub release: it is
# behind when the newest version in Google's components manifest is far enough
# ahead (gcloud_majors), and the reader picks one old enough. -i also keeps one
# issue up to date: opened or updated while a pin is behind, closed once none is.
# -p only prints the pins it read.
#
# It REPORTS: it never edits a file and never downloads a release file. A tool
# whose answer it cannot read or does not expect is listed under "Could not
# check", the others are still reported, and it exits 1 at the end; while one
# has failed the issue is never closed. It also exits 1, before it touches the
# issue, when it cannot read the pins, and 2 on bad usage.
#
# Every value from GitHub or Google is matched against a strict pattern before it
# reaches a command or the report. Release names and notes are never read, and of
# the manifest only the version.
set -euo pipefail
export LC_ALL=C

min_age_days=14
# Google releases gcloud about weekly and its manifest names only the newest
# version, with no release date. By any date rule the pin would nearly always be
# behind and the issue never close. So gcloud is reported only when the newest
# major version is this many above the pinned one: about six weeks, so a newer
# version at least min_age_days old surely exists.
gcloud_majors=6
# Not 100: opentofu's releases carry so many files that GitHub answers 504.
per_page=30
prefix="Shipped tools:"

version_re='^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$'
tag_re='^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$'
stamp_re='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$'
digest_re='^sha256:[0-9a-f]{64}$'
name_re='^[a-z0-9][a-z0-9-]{0,63}$'
github_re='^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/releases/download/v([0-9.]+)/([A-Za-z0-9_.-]+)$'
gcloud_re='^https://dl\.google\.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-([0-9.]+)-linux-[a-z0-9_]+\.tar\.gz$'
gcloud_manifest=https://dl.google.com/dl/cloudsdk/channels/rapid/components-2.json

usage() {
  echo "usage: $0 [-i] [-p] [-d YYYY-MM-DD] [-f shipped_tools.go]" >&2
  exit 2
}
die() {
  echo "shipped-tools: $*" >&2
  exit 1
}
# A refused value is shown cut short and reduced to harmless characters: a log
# line that starts with :: is a command to the runner.
clean() { printf '%s' "${1:0:40}" | tr -c '0-9A-Za-z._-' '?'; }
# One tool's check fails: refuse WHY [VALUE]. It runs in check's subshell. The
# log gets the refused value; the report gets the fixed words only, so nothing
# from upstream reaches the issue.
refuse() {
  local shown=""
  [ "$#" -lt 2 ] || shown=" '$(clean "$2")'"
  echo "shipped-tools: $(clean "$name"): $1$shown" >&2
  echo "$1"
  exit 1
}

# The pins, read from the Go table itself so there is one list of them: a line
# `name version arch url` for each file. internal/library's tests compare this
# with the table.
pins() {
  awk '
    function close_tool() { if (name != "" && files == 0) bad = 1 }
    /^\t\tName: "/   { close_tool(); split($0, q, "\""); name = q[2]; version = ""; files = 0; tools++ }
    /^\t+Version: "/ { split($0, q, "\""); version = q[2] }
    /^\t+[{]Arch: "/ { split($0, q, "\""); arch = q[2] }
    /^\t+URL: +"/ {
      split($0, q, "\"")
      if (name == "" || version == "" || arch == "") bad = 1
      printf "%s\t%s\t%s\t%s\n", name, version, arch, q[2]
      files++
      arch = ""
    }
    END { close_tool(); exit (bad || tools == 0) }
  ' "$pins_file"
}

pins_file=$(dirname "$0")/../../internal/library/shipped_tools.go
today=$(date -u +%F)
keep_issue="" print_pins=""
while getopts ipd:f: opt; do
  case $opt in
  i) keep_issue=1 ;;
  p) print_pins=1 ;;
  d) today=$OPTARG ;;
  f) pins_file=$OPTARG ;;
  *) usage ;;
  esac
done
shift $((OPTIND - 1))
[ "$#" -eq 0 ] || usage

rows=$(pins) || die "cannot read the pins in $pins_file"
if [ -n "$print_pins" ]; then
  printf '%s\n' "$rows"
  exit 0
fi

# The latest day a release may have been published on and be offered.
cutoff=$(jq -rn --arg d "$today" --argjson age "$min_age_days" '
  ($d + "T00:00:00Z" | fromdateiso8601) as $t
  | if ($t | strftime("%Y-%m-%d")) != $d then error("no such day") else $t - $age * 86400 | strftime("%Y-%m-%d") end
' 2>/dev/null) || usage

# check_gcloud PIN FILES: check's work for gcloud, run from inside it, so refuse
# knows the name.
check_gcloud() {
  local pin=$1 url try json latest
  while IFS=$'\t' read -r _ _ _ url; do
    [[ $url =~ $gcloud_re ]] && [ "${BASH_REMATCH[1]}" = "$pin" ] ||
      refuse "its download address is not a release of the pinned version"
  done <<<"$2"

  for try in 1 2 3; do
    if json=$(curl -fsS --proto =https --max-time 60 --max-filesize 5000000 "$gcloud_manifest"); then break; fi
    [ "$try" -lt 3 ] || refuse "cannot read Google's components manifest"
    sleep $((try * 10))
  done
  latest=$(printf '%s' "$json" | jq -ers 'if length == 1 then .[0].version | strings else error("") end' 2>/dev/null) ||
    refuse "the components manifest is not the expected JSON"
  [[ $latest =~ $version_re ]] || refuse "unexpected version in the components manifest" "$latest"
  # 10#: a leading zero would make bash read the number as octal.
  ((10#${latest%%.*} - 10#${pin%%.*} >= gcloud_majors)) || return 0

  printf '%s\n' "## gcloud $latest" "" \
    "- pinned: $pin" \
    "- newest: $latest, in Google's components manifest. Do not take it as it is: choose one at least $min_age_days days old." \
    "- both files: the manifest gives no digest, so download each and hash it" \
    "- check its Python range against the image (PythonMin and PythonMax in the pin)" \
    "- release notes: https://cloud.google.com/sdk/docs/release-notes"
}

# check NAME: prints nothing for a current pin, or the tool's "## " section for
# one that is behind.
check() {
  local name=$1 files pin repo="" url arch try json stable list since tag published day v top best="" best_day="" pinned=""
  [[ $name =~ $name_re ]] || refuse "unexpected tool name"
  files=$(printf '%s\n' "$rows" | awk -F '\t' -v n="$name" '$1 == n')
  pin=$(printf '%s\n' "$files" | awk -F '\t' 'NR == 1 { print $2 }')
  [[ $pin =~ $version_re ]] || refuse "unexpected pinned version" "$pin"
  if [ "$name" = gcloud ]; then
    check_gcloud "$pin" "$files"
    return 0
  fi

  while IFS=$'\t' read -r _ _ arch url; do
    if [[ $url =~ $github_re ]] && [ "${BASH_REMATCH[2]}" = "$pin" ] &&
      { [ -z "$repo" ] || [ "$repo" = "${BASH_REMATCH[1]}" ]; }; then
      repo=${BASH_REMATCH[1]}
    else
      refuse "its download address is not a release of the pinned version"
    fi
  done <<<"$files"

  for try in 1 2 3; do
    if json=$(gh api "repos/$repo/releases?per_page=$per_page"); then break; fi
    [ "$try" -lt 3 ] || refuse "cannot read the releases of $repo"
    sleep $((try * 10))
  done

  # Every version is compared, whenever it was published: a pin may be a fix for
  # an older line. But some publishers' old tags are not versions, and those must
  # not fail the run for ever, so each tag is marked as published since the
  # pinned one or not. The letters in front keep a field from being empty, which
  # `read` would skip.
  stable=$(printf '%s' "$json" | jq -c '
    if type != "array" then error("no list") else map(select(.draft == false and .prerelease == false)) end
  ' 2>/dev/null) || refuse "the release list is not the expected JSON"
  list=$(printf '%s' "$stable" | jq -r --arg tag "v$pin" '
    (map(select(.tag_name == $tag)) | .[0].published_at // "") as $since
    | .[] | [if .published_at >= $since then "new" else "old" end, "d\(.published_at // "")", "t\(.tag_name // "")"] | @tsv
  ' 2>/dev/null) || refuse "the release list is not the expected JSON"
  [ -n "$list" ] || refuse "no stable release in the list of $repo"

  while IFS=$'\t' read -r since published tag; do
    published=${published#d} tag=${tag#t}
    if ! [[ $tag =~ $tag_re ]]; then
      [ "$since" = old ] && continue
      refuse "unexpected release tag" "$tag"
    fi
    [[ $published =~ $stamp_re ]] || refuse "unexpected release date" "$published"
    v=${tag#v}
    [ "$v" != "$pin" ] || pinned=1
    day=${published:0:10}
    [[ $day > $cutoff ]] && continue
    # The highest version, not the newest release: a fix for an older line may
    # be published later. sort stands alone, so that set -e sees it fail.
    top=$(printf '%s\n%s\n' "$best" "$v" | sort -V | tail -n 1)
    if [ "$top" = "$v" ]; then best=$v best_day=$day; fi
  done <<<"$list"
  if [ -z "$best" ]; then
    # A pin younger than the rule, with nothing older listed, is not behind.
    [ -z "$pinned" ] || return 0
    refuse "no stable release at least $min_age_days days old in the list of $repo"
  fi
  top=$(printf '%s\n%s\n' "$pin" "$best" | sort -V | tail -n 1)
  [ "$best" != "$pin" ] && [ "$top" = "$best" ] || return 0

  local section file digest
  section="## $name $best"$'\n\n'"- pinned: $pin"$'\n'"- offered: $best, released $best_day"$'\n'
  while IFS=$'\t' read -r _ _ arch url; do
    [[ $arch =~ $name_re ]] || refuse "unexpected processor" "$arch"
    # The new file is named as the pinned one, with the new version.
    file=${url##*/}
    file=${file//"$pin"/$best}
    digest=$(printf '%s' "$stable" | jq -r --arg tag "v$best" --arg file "$file" '
      [.[] | select(.tag_name == $tag) | .assets[] | select(.name == $file) | .digest // "none"] | .[0] // "missing"
    ' 2>/dev/null) || refuse "the release list is not the expected JSON"
    case $digest in
    missing) digest="the release has no file of this name" ;;
    none) digest="GitHub gives no digest" ;;
    *)
      [[ $digest =~ $digest_re ]] || refuse "unexpected digest" "$digest"
      digest="\`$digest\`"
      ;;
    esac
    section+="- $arch \`$file\`: $digest"$'\n'
  done <<<"$files"
  section+="- release notes: https://github.com/$repo/releases/tag/v$best"
  printf '%s\n' "$section"
}

behind=0 failed=0 sections="" unchecked=""
names=$(printf '%s\n' "$rows" | cut -f 1 | uniq)
for name in $names; do
  # A subshell, so that a failure ends this tool's check and no other. Not
  # `check ... || ...` or `if check`: bash turns set -e off inside those.
  set +e
  result=$(
    set -e
    check "$name"
  )
  status=$?
  set -e
  if [ "$status" -ne 0 ]; then
    unchecked+="- $(clean "$name"): ${result:-the check stopped on an unexpected error}"$'\n'
    failed=$((failed + 1))
    continue
  fi
  case $result in
  "## "*)
    sections+=$'\n'"$result"$'\n'
    behind=$((behind + 1))
    ;;
  esac
done

[ -z "$unchecked" ] || unchecked=$'## Could not check\n\n'"$unchecked"
if [ "$behind" -gt 0 ]; then
  if [ "$behind" -eq 1 ]; then title="$prefix 1 pin is behind"; else title="$prefix $behind pins are behind"; fi
  body="A newer release is out for these pins of \`internal/library/shipped_tools.go\`. A GitHub release is listed once it is $min_age_days days old; gcloud's age is not checked here."$'\n'
  body+="$sections"
  [ -z "$unchecked" ] || body+=$'\n'"$unchecked"
  body+=$'\n'"## To bump (a reviewed change, never automatic)

1. Read the release notes.
2. In \`internal/library/shipped_tools.go\` change the version, and for both files the URL, sha256 and size, then \`Published\`, \`Released\` and \`Checked\`. gitleaks moves together with \`scripts/ci/gitleaks-install.sh\` and \`.github/workflows/ci.yml\`.
3. Run \`go test ./internal/library/\`.

This issue is updated by the weekly shipped-tools workflow and closed once the pins catch up."
elif [ "$failed" -gt 0 ]; then
  if [ "$failed" -eq 1 ]; then title="$prefix 1 tool could not be checked"; else title="$prefix $failed tools could not be checked"; fi
  body=${unchecked%$'\n'}
else
  title="$prefix no pin is behind"
  body="Every pin is current."
fi

printf '%s\n\n%s\n' "$title" "$body"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || printf '## %s\n\n%s\n' "$title" "$body" >>"$GITHUB_STEP_SUMMARY"
# Keeps the one issue. With nothing behind and a tool unchecked there is nothing
# to say there: closing would call that pin current.
keep() {
  [ "$behind" -gt 0 ] || [ "$failed" -eq 0 ] || return 0
  # Search by title (the repo has more open issues than one page holds) and only
  # ever touch the bot's own issue, never a human one with the same title.
  local open
  open=$(gh issue list --state open --author app/github-actions --limit 20 \
    --search 'in:title "Shipped tools:"' --json number,title \
    --jq '[.[] | select(.title | test("^Shipped tools: [0-9]+ pins? (is|are) behind$"))][0].number // empty')
  if [ "$behind" -gt 0 ]; then
    if [ -n "$open" ]; then
      gh issue edit "$open" --title "$title" --body "$body"
    else
      gh issue create --title "$title" --body "$body" --label work:host --label priority:medium
    fi
  elif [ -n "$open" ]; then
    gh issue close "$open" --comment "$body"$'\n\n'"Closed by the weekly check."
  fi
}
if [ -n "$keep_issue" ]; then keep; fi
[ "$failed" -eq 0 ] || exit 1
