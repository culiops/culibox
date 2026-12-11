"use strict";

// Pure link tokenizing for terminal output: no DOM, no globals mutated, and the
// only xterm contact is a duck-typed `term` with .cols and .buffer.active.getLine.
// That is what makes the rule that matters: a URL outranks a file path over the
// same characters, something a test can pin down instead of something to trust.
//
// Loaded as a classic script, so every top-level name here is a shared global.
// Constants are LINK_-prefixed so a later file cannot collide: two classic scripts
// declaring the same top-level const is a SyntaxError that blanks the whole page.

// The scheme is mandatory. A bare `www.example.com` is deliberately NOT a link: it
// is indistinguishable from a relative file path and would fight LINK_PATH_RE for
// the same characters, which is the very bug this file exists to fix.
const LINK_URL_RE = /https?:\/\/[^\s<>"'`]+/gi;

// Copied verbatim from the original inline provider. It works; the conflict with
// URLs is resolved by precedence below, not by making this regex cleverer.
const LINK_PATH_RE = /(?:\/|~\/|\.{1,2}\/|[\w.\-]+\/)[\w./\-]+\.[A-Za-z0-9]{1,8}/g;

// LINK_PATH_AT_RE is the same pattern run sticky, at one position chosen by
// scanLinks. Run as the global regex over a whole line it is quadratic: every start
// position inside one long run of `[\w.\-]` re-scans the run looking for the slash,
// and `"a/".repeat(20000)` measured 2.3s. The shape is what makes one attempt per
// run enough. A match needs a prefix ending in the first slash at or after its
// start, then a body running to the LAST `.alnum` of the run, and that last dot does
// not depend on where the prefix starts. So if a run holds a match at all, it starts
// at the run's first character (or the `~` before a leading `/`): a later start
// reaches the same last dot from a first slash that is no earlier. One sticky
// attempt per run is therefore the same set of matches, in linear time.
const LINK_PATH_AT_RE = new RegExp(LINK_PATH_RE.source, "y");

// LINK_RUN_RE walks the maximal runs of characters a path token can be made of.
// Shapes (b) and (c) are read off a whole run with plain string checks instead of a
// regex, for the same reason as above.
const LINK_RUN_RE = /[\w.\-\/]+/g;

// The resolver (maxResolveToken in fsmention.go) refuses a token over 512 bytes, and
// a line of one such run would also push a batch over its request body limit. Shapes
// (b) and (c) are candidates for that resolver, so a longer run is not one.
const LINK_MAX_CANDIDATE = 512;

// LINK_DIR_TAIL_RE, run sticky at the end of a path match, sees whether that
// "extension" sat inside a directory name: `.claude/worktrees/x`, where Claude
// Code keeps worktrees, otherwise links as the directory `.claude`. The greedy
// match already ends at the LAST dot-extension of the whole run, so a directory
// after it means the run names no file at all and the match is dropped. Checked
// here and not as a lookahead in LINK_PATH_RE: the lookahead re-scans on every
// backtrack step, which measured 15s on one crafted 60k-character line.
const LINK_DIR_TAIL_RE = /[\w.\-]*\//y;

// LINK_LINE_RE, run sticky at the end of a path match, reads a `:line` or
// `:line:col` suffix (compiler errors, grep -n, stack traces). Sticky and not
// appended to LINK_PATH_RE for the same reason as LINK_DIR_TAIL_RE: the path
// regex's backtracking cost stays what it was. Numbers are 1..9999999 so a port,
// a timestamp or a PID is not read as a line. The lookahead rejects `:12abc` and
// `:3.5` but lets a sentence-ending period through
// (`a.go:12.`). When it rejects the col, the engine backtracks to the line alone,
// which is what makes `src/a.go:12:func x` link as line 12.
const LINK_LINE_RE = /:([1-9]\d{0,6})(?::([1-9]\d{0,6}))?(?!\w|\.\w)/y;

const LINK_TRAILING_PUNCT = ".,;:!?";
const LINK_CLOSERS = { ")": "(", "]": "[", "}": "{" };

// A scheme alone is not a link: prose like "use https:// not http://" would
// otherwise underline, and clicking it passes the scheme guard and opens a blank
// tab. Requiring one non-slash character after `//` is the whole test.
const LINK_HAS_HOST = /^https?:\/\/[^\s/]/i;

// trimUrl strips characters that belong to the surrounding prose rather than to
// the URL. A closing bracket is only dropped when it is unbalanced, so a URL that
// genuinely ends in one (`.../Foo_(bar)`) survives.
//
// Bracket counts are taken ONCE and decremented as characters come off. Counting by
// rescanning the string per stripped character is quadratic, and this runs on every
// hover row change over semi-trusted terminal output: 20k trailing `)` measured
// 2.3s that way, i.e. one crafted line freezes the tab on mouse-over.
function trimUrl(url) {
  const counts = Object.create(null);
  for (let i = 0; i < url.length; i++) counts[url[i]] = (counts[url[i]] || 0) + 1;
  let end = url.length;
  while (end > 0) {
    const c = url[end - 1];
    if (LINK_TRAILING_PUNCT.indexOf(c) >= 0) {
      counts[c]--;
      end--;
      continue;
    }
    const opener = LINK_CLOSERS[c];
    // Openers are never stripped, so their counts stay valid as `end` moves left.
    if (opener && counts[c] > (counts[opener] || 0)) {
      counts[c]--;
      end--;
      continue;
    }
    break;
  }
  return url.slice(0, end);
}

// An absolute, `~/` or `../` token keeps today's click path and never goes to the
// resolver; every other path token is a candidate for it.
function linkResolves(t) {
  return !(t.startsWith("/") || t.startsWith("~/") || t.startsWith("../"));
}

// linkIsExt: `ext` is 1 to 8 letters and digits, the extension LINK_PATH_RE accepts.
function linkIsExt(ext) {
  if (ext.length < 1 || ext.length > 8) return false;
  for (let i = 0; i < ext.length; i++) {
    const c = ext.charCodeAt(i);
    if (!((c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122))) return false;
  }
  return true;
}

function linkIsLetter(c) {
  return (c >= 65 && c <= 90) || (c >= 97 && c <= 122);
}

// linkBareShape classifies one run, already trimmed of trailing dots, as shape (b)
// (a bare name with an extension), shape (c) (a path with a slash and no extension)
// or neither. Plain checks only: it decides what is worth asking the resolver about,
// not whether the file exists.
function linkBareShape(tok) {
  if (tok.length > LINK_MAX_CANDIDATE) return "";
  const slash = tok.lastIndexOf("/");
  if (slash < 0) {
    // (b): `name.ext`, a non-empty stem, an extension holding a letter.
    const dot = tok.lastIndexOf(".");
    if (dot < 1) return "";
    const ext = tok.slice(dot + 1);
    if (!linkIsExt(ext)) return "";
    let letter = false;
    for (let i = 0; i < ext.length && !letter; i++) letter = linkIsLetter(ext.charCodeAt(i));
    if (!letter) return ""; // v0.17.0, 1.5
    // e.g, i.e: every dot-separated part is a single letter.
    let abbr = tok.length % 2 === 1;
    for (let i = 0; i < tok.length && abbr; i++) {
      abbr = i % 2 === 0 ? linkIsLetter(tok.charCodeAt(i)) : tok[i] === ".";
    }
    return abbr ? "" : "b";
  }
  // (c): a slash somewhere inside, and a last segment without an extension.
  // Absolute, `~/` and `../` tokens are not new shapes. A folder (trailing slash)
  // and an empty segment are not a file.
  if (slash === tok.length - 1 || tok[0] === "/" || tok.startsWith("../")) return "";
  if (tok.indexOf("//") >= 0) return "";
  const last = tok.slice(slash + 1);
  const dot = last.lastIndexOf(".");
  if (dot >= 0 && linkIsExt(last.slice(dot + 1))) return "";
  return "c";
}

// addBareCandidates appends shapes (b) and (c). `out` holds the URLs and shape (a)
// tokens, sorted: a run touching any of them is theirs (a host inside a URL, the
// digits of a `:12` suffix, the tail of a path) and is skipped whole, so no token
// ever overlaps another.
function addBareCandidates(text, out) {
  const taken = out.length;
  let j = 0;
  let lastEnd = 0;
  LINK_RUN_RE.lastIndex = 0;
  let rm;
  while ((rm = LINK_RUN_RE.exec(text)) !== null) {
    const s = rm.index;
    let e = s + rm[0].length;
    while (j < taken && out[j].end <= s) j++;
    if (j < taken && out[j].start < e) continue;
    if (s < lastEnd) continue; // the digits of a suffix just read
    // `~user/foo`, `$HOME/bin/tool`, `@scope/pkg`: the run is the tail of a home
    // directory, a variable or a package scope, not a path to look for. Shape (a)
    // is untouched.
    if (s > 0 && "~$@".indexOf(text[s - 1]) >= 0) continue;
    // A trailing dot is the sentence's, not the name's (`see main.go.`).
    while (e > s && text.charCodeAt(e - 1) === 46) e--;
    if (e <= s) continue;
    const word = text.slice(s, e);
    const shape = linkBareShape(word);
    if (!shape) continue;
    const tok = { start: s, end: e, kind: "path", text: word, shape, resolve: true };
    LINK_LINE_RE.lastIndex = e;
    const lm = LINK_LINE_RE.exec(text);
    // A shape (a) token may start on the suffix's own digits (`a.go:1/b.ts`); it
    // keeps them, as it always did, and this token goes without a line.
    if (lm && !(j < taken && out[j].start < e + lm[0].length)) {
      tok.end = e + lm[0].length;
      tok.line = Number(lm[1]);
      if (lm[2] !== undefined) tok.col = Number(lm[2]);
    }
    lastEnd = tok.end;
    out.push(tok);
  }
}

// scanLinks returns every clickable token in `text`, sorted by position and never
// overlapping. Two passes: URLs claim their span first, then any path match that
// intersects a claimed span is dropped. That single rule is the whole bug fix:
// `culiops.dev/learn/x.html` sits inside a URL and never becomes a path again.
function scanLinks(text) {
  const out = [];
  const claimed = [];
  let m;

  LINK_URL_RE.lastIndex = 0;
  while ((m = LINK_URL_RE.exec(text)) !== null) {
    const trimmed = trimUrl(m[0]);
    if (!trimmed || !LINK_HAS_HOST.test(trimmed)) continue;
    const start = m.index;
    const end = start + trimmed.length;
    claimed.push([start, end]);
    out.push({ start, end, kind: "url", text: trimmed });
  }

  // Shape (a): LINK_PATH_RE's shapes, one sticky attempt per run (see
  // LINK_PATH_AT_RE). The loop resumes inside a run after a match, which is how the
  // `a.go:1/b.ts` rule below keeps working.
  LINK_RUN_RE.lastIndex = 0;
  for (;;) {
    const from = LINK_RUN_RE.lastIndex;
    const rm = LINK_RUN_RE.exec(text);
    if (rm === null) break;
    let start = rm.index;
    // `~/` starts with a character the run does not hold.
    if (text.charCodeAt(start) === 47 && start > from && text.charCodeAt(start - 1) === 126) start--;
    LINK_PATH_AT_RE.lastIndex = start;
    m = LINK_PATH_AT_RE.exec(text);
    if (m === null) continue;
    const end = start + m[0].length;
    LINK_RUN_RE.lastIndex = end;
    if (claimed.some(([s, e]) => start < e && s < end)) continue;
    LINK_DIR_TAIL_RE.lastIndex = end;
    if (LINK_DIR_TAIL_RE.test(text)) continue;
    const tok = { start, end, kind: "path", text: m[0], shape: "a", resolve: linkResolves(m[0]) };
    LINK_LINE_RE.lastIndex = end;
    const lm = LINK_LINE_RE.exec(text);
    if (lm) {
      tok.end = end + lm[0].length;
      tok.line = Number(lm[1]);
      if (lm[2] !== undefined) tok.col = Number(lm[2]);
      // Resume after the suffix: its digits could otherwise start a second,
      // overlapping path match (`a.go:1/b.ts`), which xterm's linkifier forbids.
      LINK_RUN_RE.lastIndex = tok.end;
    }
    out.push(tok);
  }

  out.sort((a, b) => a.start - b.start);
  addBareCandidates(text, out);
  out.sort((a, b) => a.start - b.start);
  return out;
}

// The browser is never on the same machine as the terminal: this console is
// reached over Tailscale, so a `localhost:3030` printed by a dev server points at
// the viewer's own machine and reliably fails. Rewriting the host to whatever
// hostname the console is being viewed on is what the user actually meant.
// URL.hostname keeps the brackets on an IPv6 literal, so both spellings are listed.
const LINK_LOCAL_HOSTS = new Set(["localhost", "127.0.0.1", "0.0.0.0", "::1", "[::1]"]);

function rewriteLocalhost(raw, pageHost) {
  if (!pageHost || LINK_LOCAL_HOSTS.has(pageHost.toLowerCase())) return raw;
  let u;
  try {
    u = new URL(raw);
  } catch (_) {
    return raw;
  }
  // A URL carrying credentials is left alone. Rewriting `https://evil.com@localhost/`
  // would keep the userinfo while the toast reports only the (rewritten) host, so
  // the notice would hide the part of the URL that actually matters.
  if (u.username || u.password) return raw;
  if (!u.hostname || !LINK_LOCAL_HOSTS.has(u.hostname.toLowerCase())) return raw;
  u.hostname = pageHost;
  return u.toString();
}

// A token that wraps across rows used to linkify as a fragment, so a long path in a
// narrow pane opened a truncated path. Joining the wrapped rows fixes that for
// paths and URLs at once. 50 rows bounds the cost of a pathological line.
const LINK_MAX_WRAP_ROWS = 50;

// readLogicalLine joins the wrapped rows around 1-based row `y` into one string,
// and reports where each row's text begins (rowStarts). It does NOT assume a row
// translates to exactly `cols` characters: it does not for double-width or
// combining characters, which is why callers use rowStarts instead of dividing.
function readLogicalLine(term, y, maxRows) {
  const max = maxRows || LINK_MAX_WRAP_ROWS;
  const buf = term.buffer.active;
  const cols = term.cols;

  // Walk up while the current row is a continuation of the one above. The `> 1`
  // bound is load-bearing: the buffer is a circular list, so getLine(-1) returns a
  // real but unrelated evicted row rather than undefined, and row 1 is routinely
  // marked isWrapped once the ring has wrapped.
  let startY = y;
  for (let i = 1; i < max && startY > 1; i++) {
    const cur = buf.getLine(startY - 1);
    if (!cur || !cur.isWrapped) break;
    startY--;
  }

  let text = "";
  const rowStarts = [];
  let row = startY;
  for (let i = 0; i < max; i++) {
    const line = buf.getLine(row - 1);
    if (!line) break;
    rowStarts.push(text.length);
    // Clamp to the terminal's CURRENT width. A BufferLine keeps its allocated
    // width after the terminal shrinks (a 51-column terminal was observed holding
    // 138-wide lines), and an unclamped translateToString returns that stale width
    // space-padded, which splices a gap into the middle of the joined line and
    // truncates any token spanning the wrap at that gap.
    text += line.translateToString(false, 0, cols);
    const next = buf.getLine(row);
    if (!next || !next.isWrapped) break;
    row++;
  }
  return { text, startY, cols, rowStarts };
}

// cellFromIndex maps an index in the joined text to an absolute buffer cell. The
// row is always exact. The column can drift inside a row containing double-width or
// combining characters, because the public buffer API exposes no cell index for a
// translated offset; it is clamped to the terminal width so a link can never point
// off-row.
function cellFromIndex(index, rowStarts, startY, cols) {
  if (!rowStarts.length) return { x: 1, y: startY }; // unreachable via linksForRow
  let r = 0;
  while (r + 1 < rowStarts.length && rowStarts[r + 1] <= index) r++;
  const x = Math.min(cols, index - rowStarts[r] + 1);
  return { x: Math.max(1, x), y: startY + r };
}

// linksForRow is what the xterm provider asks for. The final filter is required by
// xterm's contract: Linkifier._removeIntersectingLinks(y, ...) assumes every link
// returned for row y intersects row y, and treats one lying above it as covering
// columns 0..end.x OF row y, which then evicts a real link at those columns.
function linksForRow(term, y, maxRows) {
  const { text, startY, cols, rowStarts } = readLogicalLine(term, y, maxRows);
  return scanLinks(text)
    .map((tok) => ({
      range: {
        start: cellFromIndex(tok.start, rowStarts, startY, cols),
        end: cellFromIndex(tok.end - 1, rowStarts, startY, cols),
      },
      text: tok.text,
      kind: tok.kind,
      shape: tok.shape,
      resolve: tok.resolve,
      line: tok.line,
      col: tok.col,
    }))
    .filter((l) => l.range.start.y <= y && l.range.end.y >= y);
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    scanLinks, trimUrl, rewriteLocalhost, readLogicalLine, cellFromIndex, linksForRow,
  };
}
