"use strict";
// Task 13 (phone-kit plan): the breakage-only sweep of New session, Settings and login at 390 and 360, plus the last tap-floor
// offenders the earlier Parts carried. Every fix is one assertion here (selector + property + value, the repo's CSS-test style);
// the look itself is proven on screen (evidence.md, Gate G4). The floor is --tap (44px, tokens.css), both directions.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");

// ruleBodies: every body whose selector list, split on commas and trimmed, contains `sel` EXACTLY. Comments must be stripped.
function ruleBodies(css, sel) {
  const out = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(css))) {
    const sels = m[1].split(",").map((x) => x.trim());
    if (sels.includes(sel)) out.push(m[2]);
  }
  return out;
}
function declared(css, sel, prop) {
  let v = null;
  for (const b of ruleBodies(css, sel)) {
    const m = new RegExp("(?:^|[;\\s])" + prop + "\\s*:\\s*([^;]+)").exec(b);
    if (m) v = m[1].trim();
  }
  return v;
}

const phone = stripComments(read("phone.css"));
const TAP = "var(--tap)";

// The text of the first `@media (max-width: 700px) { ... }` block (balanced braces).
function phoneBlock(css) {
  const at = css.indexOf("@media (max-width: 700px)");
  assert.ok(at >= 0, "an @media (max-width: 700px) block");
  let depth = 0;
  for (let i = css.indexOf("{", at); i < css.length; i++) {
    if (css[i] === "{") depth++;
    else if (css[i] === "}" && --depth === 0) return css.slice(css.indexOf("{", at) + 1, i);
  }
  assert.fail("unbalanced @media block");
}

test("New session: the name and workspace fields are 44px tall (they were 32)", () => {
  assert.equal(declared(phone, "#sess-name", "min-height"), TAP);
  assert.equal(declared(phone, "#spawn-ws-input", "min-height"), TAP);
});

test("login: the password field and the Log in button are 44px tall, inside login.html's own phone block", () => {
  const html = stripComments(read("login.html"));
  const block = phoneBlock(html);
  assert.equal(declared(block, "input[type=password]", "min-height"), TAP);
  assert.equal(declared(block, "button", "min-height"), TAP);
  // login.html does not load phone.css (or app.css): the fix has to live in its own <style>.
  assert.doesNotMatch(html, /href="\/phone\.css"/);
});

test("the pane viewer's ⋯ menu items and the A-/A+ buttons wear the tap floor (app.css gave 36 and 32)", () => {
  assert.equal(declared(phone, ".vt-mi", "min-height"), TAP);
  assert.equal(declared(phone, ".vt-size .vt-mi", "min-height"), TAP);
  assert.equal(declared(phone, ".vt-size .vt-mi", "min-width"), TAP);
});

test("the Files tree git badge is not a tap target on a phone: its tap is the row's (open the file)", () => {
  assert.equal(declared(phone, "#files-pane .ft-git", "pointer-events"), "none");
});

test("the profile editor: the 'What's the difference?' summary and the egress checkbox's row are 44px tall", () => {
  assert.equal(declared(phone, "#pf-mode-diff summary", "min-height"), TAP);
  assert.equal(declared(phone, ".pf-check", "min-height"), TAP);
});

// #414 Task 14 (P1, spec §12): the phone's project editor says what the desktop says. Its credential blocks are no longer "boxed only"
// (a Host project given one is saved as Box in the same save, pfAutoBox), the tier is "New session opens on", and the hints that said the
// host tier refuses credentials or readable folders are gone with the refusal.
test("the phone editor no longer says boxed only, Default containment or that the host tier cannot contain credentials", () => {
  const html = read("index.html");
  for (const gone of ["(boxed only)", "Default containment", "The host tier cannot contain credentials", "needs runtime: box"]) {
    assert.ok(!html.includes(gone), "index.html still says " + gone);
  }
  for (const id of ["pf-awsc-hint", "pf-aws-hint", "pf-gh-hint", "pf-st-hint", "pf-context-hint"]) {
    assert.ok(!html.includes('id="' + id + '"'), id + " is gone");
    assert.ok(!read("app.js").includes('"' + id + '"'), "app.js no longer drives " + id);
    assert.ok(!read("app.css").includes("#" + id), "app.css no longer styles " + id);
  }
});

test("the phone editor's list groups and its D9 slot are styled inside the phone block", () => {
  assert.ok(declared(phone, ".plist-grp", "text-transform"), "the Projects / Templates heading of the list");
  assert.ok(declared(phone, "#pf-keep", "margin-top"), "the keep-websites question under AWS connections");
});
