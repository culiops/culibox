#!/usr/bin/env sh
# Check the browser scripts for references that resolve to nothing at runtime.
#
# internal/web/static/*.js are classic <script> tags: they share ONE global
# scope and call each other's functions with no import, so nothing verifies that
# graph. A helper deleted from one file leaves working-looking call sites in the
# others, and `node --test` cannot see it — the modules it can require are only
# part of the page.
#
# So model the browser exactly: concatenate the scripts in the order index.html
# loads them, which IS that shared scope, and let eslint's no-undef read the
# result. One rule, no style opinions — this is a linker check, not a linter.
#
# eslint is installed with `npm ci --ignore-scripts` from scripts/lint/package.json and
# its lockfile: an exact version, every package checked against the lockfile's
# integrity hash, no install script run. (npx eslint@<range> would resolve the newest
# match and its dependencies fresh on each run, and CI runs this with the network.)
# The install needs the network, and this must not be the thing that stops you
# working on a train, so an unavailable eslint SKIPS loudly rather than failing.
set -e
cd "$(dirname "$0")/.."

STATIC=internal/web/static
WORK=$(mktemp -d)
tmp_dir=
cleanup() {
  rm -rf "$WORK"
  if [ -n "$tmp_dir" ]; then rm -rf "$tmp_dir"; fi
}
trap cleanup EXIT
# dash does not run the EXIT trap when a signal kills it, so a Ctrl-C during npm ci would leave
# the install dir in the cache root; turn the signal into an exit.
trap 'exit 130' INT
trap 'exit 143' TERM

# The load order is index.html's, not the directory's: a file that redefines a
# name must be linted in the position where it actually wins.
FILES=$(sed -n 's|.*<script src="/\([a-z-]*\.js\)".*|\1|p' "$STATIC/index.html")
if [ -z "$FILES" ]; then
  echo "lint: found no page scripts in $STATIC/index.html — has the markup changed?" >&2
  exit 1
fi

# Concatenate, recording where each file starts so an error can be reported
# against the file a human edits rather than a line in a temporary bundle.
: > "$WORK/bundle.js"
: > "$WORK/offsets.txt"
for f in $FILES; do
  echo "$f $(wc -l < "$WORK/bundle.js")" >> "$WORK/offsets.txt"
  cat "$STATIC/$f" >> "$WORK/bundle.js"
  echo >> "$WORK/bundle.js"
done

# Globals the page really has: the browser, plus the vendored libraries loaded
# from their own <script> tags, plus the CommonJS names the module.exports
# guards at the foot of each file test for.
cat > "$WORK/eslint.config.mjs" <<'EOF'
const names = [
  "window", "document", "location", "navigator", "console", "history", "screen",
  "localStorage", "sessionStorage", "matchMedia", "getComputedStyle",
  "setTimeout", "clearTimeout", "setInterval", "clearInterval",
  "requestAnimationFrame", "cancelAnimationFrame", "queueMicrotask",
  "fetch", "WebSocket", "XMLHttpRequest", "FormData", "Headers", "Request", "Response",
  "Blob", "File", "FileReader", "URL", "URLSearchParams", "AbortController", "AbortSignal",
  "TextEncoder", "TextDecoder", "atob", "btoa", "structuredClone", "performance",
  "Event", "CustomEvent", "KeyboardEvent", "MouseEvent", "WheelEvent", "DragEvent", "DataTransfer",
  "HTMLElement", "Element", "Node", "NodeList", "Image", "DOMParser",
  "ResizeObserver", "MutationObserver", "IntersectionObserver", "Notification",
  // alert/confirm/prompt are deliberately absent: the page uses its own dialogs
  // (shell.js askConfirm/askPrompt), so a bare call to one is now a no-undef
  // error here as well as a failure in no-native-dialogs.test.js.
  "getSelection", "CSS", "Highlight", "NodeFilter",
  // vendored, loaded from their own <script> tags
  "Terminal", "FitAddon", "WebglAddon", "marked", "hljs", "DOMPurify", "CodeMirror",
  // the CommonJS guard each file ends with, so node --test can require it
  "module", "exports", "require",
];
const globals = {};
for (const n of names) globals[n] = "readonly";
export default [{
  files: ["bundle.js"],
  languageOptions: { ecmaVersion: 2022, sourceType: "script", globals },
  // no-undef only. Style is not this check's business.
  rules: { "no-undef": "error" },
}];
EOF

if ! command -v npm >/dev/null 2>&1; then
  echo "lint: SKIPPED — npm not on PATH, so the page scripts were not checked" >&2
  exit 0
fi

# The installed eslint is cached under the hash of the two files npm ci installs from, so
# the ~16 s install happens once per lockfile, not once per run. The only way a cache dir
# gets its contents is `npm ci --ignore-scripts` from that lockfile into a temp dir that is
# then renamed into place; a dir is used only when its name carries the hash of the files in
# front of us now, and only when it holds the eslint binary. A cached eslint that cannot
# produce a report is thrown away and installed afresh, never taken for "eslint is down". No
# hash tool, no cache dir the user can write, or any doubt: install into the temp dir as before.
lint_hash() {
  if command -v sha256sum >/dev/null 2>&1; then
    cat scripts/lint/package.json scripts/lint/package-lock.json | sha256sum | cut -d' ' -f1
  elif command -v shasum >/dev/null 2>&1; then
    cat scripts/lint/package.json scripts/lint/package-lock.json | shasum -a 256 | cut -d' ' -f1
  fi
}
cache_root=
if [ -n "${XDG_CACHE_HOME:-}" ]; then
  cache_root=$XDG_CACHE_HOME/culibox
elif [ -n "${HOME:-}" ]; then
  cache_root=$HOME/.cache/culibox
fi
lock_hash=$(lint_hash || true)
cache_dir=
case $lock_hash in
  *[!0-9a-f]* | '') ;;
  *) if [ -n "$cache_root" ]; then cache_dir=$cache_root/lint-$lock_hash; fi ;;
esac

# install_eslint: npm ci into a fresh dir, then publish that dir as the cache dir. Sets npm_dir
# (where node_modules is) and install_rc. The copy and the mkdirs run under `set -e`: a failed
# one fails the run.
install_eslint() {
  if [ -n "$tmp_dir" ]; then rm -rf "$tmp_dir"; fi
  tmp_dir=
  # A cache dir that is here but was not usable (no eslint binary in it) is damaged: clear it, or
  # the rename below could never take its place.
  if [ -n "$cache_dir" ] && [ -e "$cache_dir" ]; then rm -rf "$cache_dir"; fi
  # Install beside the cache dir when there can be one (the same filesystem), else in WORK.
  if [ -n "$cache_dir" ] && mkdir -p "$cache_root" 2>/dev/null; then
    # A run killed hard (SIGKILL) leaves its install dir behind. Clear those over an hour old: a
    # fresher one may belong to a run in another lane that shares this cache.
    find "$cache_root" -maxdepth 1 -type d -name '.lint-tmp.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true
    tmp_dir=$(mktemp -d "$cache_root/.lint-tmp.XXXXXX" 2>/dev/null) || tmp_dir=
  fi
  if [ -n "$tmp_dir" ]; then
    npm_dir=$tmp_dir
  else
    npm_dir=$WORK/npm
    mkdir "$npm_dir"
  fi
  cp scripts/lint/package.json scripts/lint/package-lock.json "$npm_dir/"
  set +e
  (cd "$npm_dir" && npm ci --ignore-scripts --no-audit --no-fund) >"$WORK/npm.log" 2>&1
  install_rc=$?
  set -e
  if [ "$install_rc" -eq 0 ] && [ -n "$tmp_dir" ]; then
    # rename(2) of a directory fails when the target is a directory with something in it, so
    # a run that lost the race to another one does not nest its install inside the winner's
    # (which `mv` would do). It then uses its own dir for this run; tmp_dir is removed on exit.
    if python3 -c 'import os, sys; os.rename(sys.argv[1], sys.argv[2])' "$tmp_dir" "$cache_dir" 2>/dev/null; then
      npm_dir=$cache_dir
      tmp_dir=
      # Only the current lockfile's install is worth keeping.
      for old in "$cache_root"/lint-*; do
        if [ -d "$old" ] && [ "$old" != "$cache_dir" ]; then rm -rf "$old"; fi
      done
    fi
  fi
}

# run_eslint: lint the bundle with the eslint in npm_dir; sets eslint_rc. Runs from the bundle's
# own directory: eslint refuses to lint a file outside the base path it derives from the
# working directory.
run_eslint() {
  rm -f "$WORK/report.json"
  set +e
  (cd "$WORK" && "$npm_dir/node_modules/.bin/eslint" --no-config-lookup -c eslint.config.mjs \
    -f json -o report.json bundle.js) >>"$WORK/npm.log" 2>&1
  eslint_rc=$?
  set -e
}

install_rc=0
eslint_rc=0
if [ -n "$cache_dir" ] && [ -x "$cache_dir/node_modules/.bin/eslint" ]; then
  npm_dir=$cache_dir
  echo "lint: eslint from the cache $cache_dir" >"$WORK/npm.log"
  run_eslint
  # eslint exits 1 for lint errors and 2 for its own failures; a cached install that gives no
  # report or exits 2 is damaged: drop it and install afresh below.
  if [ ! -s "$WORK/report.json" ] || [ "$eslint_rc" -ge 2 ]; then
    echo "lint: the cached eslint in $cache_dir failed (exit $eslint_rc); installing afresh" >&2
    rm -rf "$cache_dir"
    install_eslint
    if [ "$install_rc" -eq 0 ]; then run_eslint; fi
  fi
else
  install_eslint
  if [ "$install_rc" -eq 0 ]; then run_eslint; fi
fi
OUT="$WORK/report.json"

# eslint exits 1 for lint errors and 2 for its own failures; only the latter,
# or a missing report, means the check could not run.
if [ ! -s "$OUT" ]; then
  echo "lint: SKIPPED — could not run eslint (offline?), page scripts unchecked" >&2
  sed 's/^/lint:   /' "$WORK/npm.log" >&2
  exit 0
fi

python3 - "$OUT" "$WORK/offsets.txt" <<'PY'
import json, sys, bisect

report, offsets = sys.argv[1], sys.argv[2]
starts, names = [], []
for line in open(offsets):
    name, off = line.rsplit(" ", 1)
    names.append(name)
    starts.append(int(off))

msgs = [m for f in json.load(open(report)) for m in f.get("messages", [])]
if not msgs:
    print("lint: page scripts OK — every reference resolves")
    sys.exit(0)

for m in msgs:
    line = m.get("line", 0)
    i = max(0, bisect.bisect_right(starts, line - 1) - 1)
    print("%s:%d:%d  %s  (%s)" % (
        names[i], line - starts[i], m.get("column", 0),
        m.get("message", ""), m.get("ruleId") or "fatal"))

n = len(msgs)
print("\nlint: %d reference%s to nothing at runtime — each is a ReferenceError"
      % (n, " resolves" if n == 1 else "s resolve"))
print("the browser will throw and no test can see.")
sys.exit(1)
PY
