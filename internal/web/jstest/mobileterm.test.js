"use strict";
const test = require("node:test");
const assert = require("node:assert");
const m = require("../static/mobileterm.js");

test("keyByte maps the fixed keys to their wire bytes; unknown -> empty", () => {
  assert.equal(m.keyByte("esc"), "\x1b");
  assert.equal(m.keyByte("tab"), "\t");
  assert.equal(m.keyByte("up"), "\x1b[A");
  assert.equal(m.keyByte("down"), "\x1b[B");
  assert.equal(m.keyByte("right"), "\x1b[C");
  assert.equal(m.keyByte("left"), "\x1b[D");
  assert.equal(m.keyByte("enter"), "\r");
  assert.equal(m.keyByte("ctrl"), "");   // ctrl is a latch, not a byte
  assert.equal(m.keyByte("bogus"), "");
});

test("ctrlByte turns a letter into its control byte, case-insensitively", () => {
  assert.equal(m.ctrlByte("c"), "\x03"); // Ctrl-C / SIGINT
  assert.equal(m.ctrlByte("C"), "\x03");
  assert.equal(m.ctrlByte("a"), "\x01");
  assert.equal(m.ctrlByte("z"), "\x1a");
});

test("ctrlByte maps the classic non-letter control chars", () => {
  assert.equal(m.ctrlByte("["), "\x1b"); // Ctrl-[ == ESC
  assert.equal(m.ctrlByte("\\"), "\x1c");
  assert.equal(m.ctrlByte("]"), "\x1d");
  assert.equal(m.ctrlByte("_"), "\x1f");
});

test("ctrlByte returns empty for a char with no control meaning (send it literally instead)", () => {
  assert.equal(m.ctrlByte("1"), "");
  assert.equal(m.ctrlByte("é"), "");
  assert.equal(m.ctrlByte(""), "");
  assert.equal(m.ctrlByte("ab"), ""); // must be exactly one char
});

test("SNIPPETS: ^C is first, control kind, red, sends SIGINT; the rest are text/more", () => {
  assert.equal(m.SNIPPETS[0].key, "sigint");
  assert.equal(m.SNIPPETS[0].label, "^C");
  assert.equal(m.SNIPPETS[0].kind, "control");
  assert.equal(m.SNIPPETS[0].bytes, "\x03");
  assert.equal(m.SNIPPETS[0].danger, true);
  const byKey = Object.fromEntries(m.SNIPPETS.map((s) => [s.key, s]));
  assert.equal(byKey.continue.kind, "text");
  assert.equal(byKey.continue.text, "continue");
  assert.equal(byKey.more.kind, "more");
});

test("KEYBAR is exactly seven keys in the fixed order and never carries a bare ^C", () => {
  assert.deepEqual(m.KEYBAR, ["esc", "tab", "ctrl", "up", "down", "enter", "more"]);
  assert.equal(m.KEYBAR.length, 7);
  assert.equal(m.KEYBAR.includes("sigint"), false);
});

test("gestureAxis stays null until slop is crossed, then picks the dominant axis", () => {
  assert.equal(m.gestureAxis(3, 3, 8), null);       // inside slop
  assert.equal(m.gestureAxis(20, 4, 8), "horizontal");
  assert.equal(m.gestureAxis(4, 20, 8), "vertical");
  assert.equal(m.gestureAxis(-20, 4, 8), "horizontal"); // sign-independent
});

test("swipeIntent: drag left => next, drag right => prev, small => null", () => {
  assert.equal(m.swipeIntent(-60, 50), "next");
  assert.equal(m.swipeIntent(60, 50), "prev");
  assert.equal(m.swipeIntent(-10, 50), null);
});

test("keyboardOpen is true only when the viewport shrank past minDelta", () => {
  assert.equal(m.keyboardOpen(844, 544, 120), true);  // 300px shorter -> keyboard
  assert.equal(m.keyboardOpen(844, 800, 120), false); // 44px -> browser chrome, not a keyboard
  assert.equal(m.keyboardOpen(844, 844, 120), false);
});

// #111: the toast names a desktop selection gesture (Shift+drag) that a touch
// screen does not have. touchPrimary is the one question: is the primary input a
// finger? It takes matchMedia as an argument so it runs without a window.
test("touchPrimary is true when the primary input cannot hover and is coarse", () => {
  const asked = [];
  const mm = (q) => { asked.push(q); return { matches: true }; };
  assert.equal(m.touchPrimary(mm), true);
  assert.deepEqual(asked, ["(hover: none) and (pointer: coarse)"]);
  assert.equal(m.touchPrimary(() => ({ matches: false })), false);
});

test("touchPrimary is false when matchMedia is missing or throws", () => {
  assert.equal(m.touchPrimary(undefined), false);
  assert.equal(m.touchPrimary(null), false);
  assert.equal(m.touchPrimary(() => { throw new Error("no matchMedia"); }), false);
  assert.equal(m.touchPrimary(() => undefined), false);
});

// --- Task 8 (phone kit): the Terminal header, the tabs and the key bars wear the kit; the keys hide under a file ---
const fs = require("node:fs");
const path = require("node:path");
const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (c) => c.replace(/\/\*[\s\S]*?\*\//g, "");
const phoneCss = stripComments(read("phone.css"));
// declared: `prop` in the last phone.css rule whose selector list contains `sel` exactly (any nesting depth), or null.
function declared(css, sel, prop) {
  let v = null;
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(css))) {
    if (!m[1].split(",").map((x) => x.trim()).includes(sel)) continue;
    const d = new RegExp("(?:^|[;\\s])" + prop + "\\s*:\\s*([^;]+)").exec(m[2]);
    if (d) v = d[1].trim();
  }
  return v;
}
// fnBody: the source of `function name(` up to the next top-level function.
function fnBody(src, name) {
  const i = src.indexOf("function " + name + "(");
  assert.ok(i >= 0, name + " exists");
  const j = src.indexOf("\nfunction ", i + 1);
  return src.slice(i, j < 0 ? undefined : j);
}
const appSrc = read("app.js");

test("renderMobileChips toggles html.mobile-file-tab from mobileActive and mobileKeysHidden, and refits when it turns off", () => {
  const body = fnBody(appSrc, "renderMobileChips");
  assert.match(body, /classList\.toggle\("mobile-file-tab",[^;]*mobileActive\([^;]*mobileKeysHidden\(/);
  assert.match(body, /requestAnimationFrame\([^;]*focusedTerminal\(\)[^;]*fit\(\)/);
  assert.ok(body.includes("mobileAskSync()"), "the ask strip sync stays");
});

test("renderTermTopbar paints the kind logo and the row chips, and a viewer clears both", () => {
  const body = fnBody(appSrc, "renderTermTopbar");
  assert.ok(/deskKindEl\(s, \{ dot: deskDot\(s\) \}\)/.test(body), "the logo is the row's, with the state");
  assert.ok(body.includes("rowChipEls(s, true)"), "the chips are the phone row's");
  assert.ok(body.includes('"tt-kind"') && body.includes('"tt-chips"'));
});

test("index.html: #tt-kind (hidden) sits before #tt-dot and #tt-chips after #tt-name", () => {
  const h = read("index.html");
  const k = h.indexOf('id="tt-kind"'), d = h.indexOf('id="tt-dot"'), n = h.indexOf('id="tt-name"'), c = h.indexOf('id="tt-chips"');
  assert.ok(k > 0 && k < d && d < n && n < c);
  assert.match(h, /<span id="tt-kind"[^>]*hidden/);
});

test("phone.css: no keys under a file tab, the kit tab look, the kit key look, the red ^C", () => {
  assert.equal(declared(phoneCss, "html.mobile-screen-terminal.mobile-file-tab #term-input", "display"), "none");
  assert.equal(declared(phoneCss, "#term-chips .chip.on", "background"), "var(--raise)");
  assert.equal(declared(phoneCss, "#term-chips .chip", "border-radius"), "var(--r-ctl)");
  assert.equal(declared(phoneCss, "#term-keybar .key", "height"), "46px");
  assert.equal(declared(phoneCss, "#term-keybar .key", "background"), "var(--raise)");
  assert.equal(declared(phoneCss, "#term-keybar .key", "border-radius"), "var(--r-ctl)");
  assert.equal(declared(phoneCss, ".snip", "background"), "var(--raise)");
  assert.equal(declared(phoneCss, ".snip", "border-radius"), "var(--r-ctl)");
  assert.equal(declared(phoneCss, ".snip.dgr", "color"), "var(--red)");
  assert.equal(declared(phoneCss, ".snip.dgr", "border-color"), "var(--red)");
});

test("phone.css: the tab chips reach the tap floor both ways", () => {
  assert.equal(declared(phoneCss, "#term-chips .chip-main", "min-height"), "var(--tap)");
  assert.equal(declared(phoneCss, "#term-chips .chip-x", "min-width"), "var(--tap)");
  assert.equal(declared(phoneCss, "#term-chips .chip-x", "min-height"), "var(--tap)");
});

// V1 (verifier row 6): a long session name used to squeeze #tt-chips (overflow hidden, shrinkable) and clip a chip mid-glyph.
// The name gives way, never the chips; the full name stays reachable through a title.
test("phone.css: a long name ellipsizes and the header chips never shrink", () => {
  assert.equal(declared(phoneCss, "#tt-name", "min-width"), "0");
  assert.equal(declared(phoneCss, "#tt-name", "overflow"), "hidden");
  assert.equal(declared(phoneCss, "#tt-name", "text-overflow"), "ellipsis");
  assert.equal(declared(phoneCss, "#tt-name", "white-space"), "nowrap");
  assert.equal(declared(phoneCss, "#tt-chips", "flex"), "none");
  assert.equal(declared(phoneCss, "#tt-chips .dchip", "flex"), "none");
  assert.equal(declared(phoneCss, "#tt-chips .dchip", "white-space"), "nowrap");
});

test("renderTermTopbar carries the full name in #tt-name's title (session and viewer), by property only", () => {
  const body = fnBody(appSrc, "renderTermTopbar");
  assert.equal((body.match(/nm\.title = nm\.textContent;/g) || []).length, 2, "both the viewer and the session branch");
  assert.ok(!/innerHTML/.test(body), "no innerHTML");
});

// V2 (verifier row 5): an expanded 3 KB ask made the phone's strip 1500px tall, the terminal 0px and the key bars and nav fell below
// the fold. The SLOT is capped (never the command): the strip scrolls inside itself, Yes/No stay after the full command in it.
// 40% of the height (measured at 360x740: terminal + key bars keep 268px, 36% of the screen; 45% leaves 231px, under a third).
test("phone.css: an expanded ask scrolls inside the #term-ask slot (40% of the screen), the page never scrolls with it", () => {
  const sel = "html.mobile-screen-terminal #term-ask";
  assert.equal(declared(phoneCss, sel, "overflow-y"), "auto");
  assert.equal(declared(phoneCss, sel, "overscroll-behavior"), "contain");
  assert.match(phoneCss.replace(/\s+/g, " "), /html\.mobile-screen-terminal #term-ask \{[^}]*max-height: 40vh;[^}]*max-height: 40dvh;/, "40vh, then 40dvh where supported");
  // the command itself is never cut or clamped: no max-height or line-clamp on the strip's own text
  assert.equal(declared(phoneCss, "#term-ask .needstrip", "max-height"), null);
  assert.equal(declared(phoneCss, "#term-ask .needstrip .askfull", "max-height"), null);
});
