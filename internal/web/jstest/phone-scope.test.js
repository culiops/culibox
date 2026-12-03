// phone.css is the ONE place the phone's overrides of the shared kit live, and every rule in it must sit inside a
// single (max-width: 700px) block. kit.css carries no width media (kit-scope.test.js), desktop.css's one block is
// min-width 701px: a phone rule outside this block would leak onto the desktop, whose screenshots are byte-gated.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { MOBILE_MAX_PX } = require("../static/mobileshell.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");

// scopeProblems: why `css` (comments already stripped, trimmed) is not one phone block, or [] when it is.
// No nested @media is allowed: the phone has one width and nothing else to branch on.
function scopeProblems(css) {
  const out = [];
  const open = "@media (max-width: " + MOBILE_MAX_PX + "px) {";
  if (!css.startsWith(open)) out.push("must open with " + open);
  let depth = 0;
  const zeroAt = [];
  for (let i = 0; i < css.length; i++) {
    if (css[i] === "{") depth++;
    else if (css[i] === "}") {
      depth--;
      if (depth < 0) { out.push("unbalanced } at " + i); break; }
      if (depth === 0) zeroAt.push(i);
    }
  }
  if (depth !== 0) out.push("braces must balance");
  if (zeroAt.length !== 1 || zeroAt[0] !== css.length - 1) out.push("depth may return to 0 only at the last character");
  const medias = (css.match(/@media[^{]*/g) || []).map((m) => m.trim());
  if (medias.length !== 1) out.push("exactly one @media, found " + medias.length);
  return out;
}

// The rules of the block's own level (depth 1): selector text and body, in order.
function rules(css) {
  const inner = css.slice(css.indexOf("{") + 1, css.lastIndexOf("}"));
  const out = [];
  let depth = 0, start = 0, sel = "";
  for (let i = 0; i < inner.length; i++) {
    if (inner[i] === "{") { if (depth === 0) sel = inner.slice(start, i).trim(); depth++; }
    else if (inner[i] === "}") { depth--; if (depth === 0) { out.push({ sel, body: inner.slice(sel ? inner.indexOf(sel, start) + sel.length + 1 : start, i) }); start = i + 1; } }
  }
  return out;
}
const bodyOf = (css, sel) => { const r = rules(css).filter((x) => x.sel === sel); assert.equal(r.length, 1, "one rule for " + sel + ", found " + r.length); return r[0].body; };

test("phone.css is one @media (max-width: 700px) block and nothing else", () => {
  assert.deepStrictEqual(scopeProblems(stripComments(read("phone.css")).trim()), []);
});

test("the scope check rejects a top-level rule, a second @media and a nested @media", () => {
  const block = "@media (max-width: 700px) { .a { color: red; } }";
  assert.deepStrictEqual(scopeProblems(block), []);
  assert.ok(scopeProblems(block + " .b { color: red; }").length > 0, "rule after the block");
  assert.ok(scopeProblems(".b { color: red; } " + block).length > 0, "rule before the block");
  assert.ok(scopeProblems(block + " @media (max-width: 700px) { .b { color: red; } }").length > 0, "second block");
  assert.ok(scopeProblems("@media (max-width: 700px) { @media (hover: none) { .a { color: red; } } }").length > 0, "nested @media");
  assert.ok(scopeProblems("@media (max-width: 701px) { .a { color: red; } }").length > 0, "wrong edge");
});

test("the media edge is mobileshell.js's MOBILE_MAX_PX", () => {
  assert.equal(MOBILE_MAX_PX, 700);
  assert.ok(stripComments(read("phone.css")).trim().startsWith("@media (max-width: " + MOBILE_MAX_PX + "px) {"));
});

test("phone.css :root sets the four control heights to the tap floor and leaves the table row alone", () => {
  const css = stripComments(read("phone.css")).trim();
  const root = bodyOf(css, ":root");
  for (const t of ["--h-sm", "--h-ctl", "--h-lg", "--h-menu"]) {
    assert.match(root, new RegExp(t + ":\\s*var\\(--tap\\)\\s*;"), t + " is var(--tap)");
  }
  assert.doesNotMatch(root, /--h-row/, "--h-row (tables) is untouched");
});

test("the tap floor reaches the controls whose size does not come from a height token", () => {
  const css = stripComments(read("phone.css")).trim();
  assert.match(bodyOf(css, ".btn"), /min-width:\s*var\(--tap\)/);
  assert.match(bodyOf(css, ".check"), /min-height:\s*var\(--tap\)/);
});

test("--tap is a token tokens.css defines, so the floor never falls back to nothing", () => {
  assert.match(stripComments(read("tokens.css")), /--tap:\s*44px/);
});

test("index.html links phone.css after kit.css and before desktop.css", () => {
  const html = read("index.html");
  const at = ["/kit.css", "/phone.css", "/desktop.css"].map((h) => html.indexOf('href="' + h + '"'));
  at.forEach((i) => assert.ok(i >= 0, "all linked"));
  assert.ok(at[0] < at[1] && at[1] < at[2], "order kit, phone, desktop: " + at);
});
