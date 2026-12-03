// The phone's Sessions screen wears the kit: the session-row rules (workspace header, compact row, its sub-lines)
// are shared (kit.css), the phone's own differences are in phone.css, and the old phone-only look in app.css that the
// grouped list made dead is gone. Pure CSS/HTML text checks; the look itself is proven on screen (evidence.md, Gate G2).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");

// ruleBodies: every body whose selector list, split on commas and trimmed, contains `sel` EXACTLY (one selector of the
// rule). Works at any nesting depth, so a rule inside the one phone @media block is found too. Comments must be stripped.
function ruleBodies(css, sel) {
  const out = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(css))) {
    const sels = m[1].split(",").map((x) => x.trim().replace(/^@media[^{]*$/, ""));
    if (sels.includes(sel)) out.push(m[2]);
  }
  return out;
}
const hasRule = (css, sel) => ruleBodies(css, sel).length > 0;
// declared: the value of `prop` in the LAST rule for `sel` that sets it, or null.
function declared(css, sel, prop) {
  let v = null;
  for (const b of ruleBodies(css, sel)) {
    const m = new RegExp("(?:^|[;\\s])" + prop + "\\s*:\\s*([^;]+)").exec(b);
    if (m) v = m[1].trim();
  }
  return v;
}

const kit = stripComments(read("kit.css"));
const desk = stripComments(read("desktop.css"));
const phone = stripComments(read("phone.css"));
const app = stripComments(read("app.css"));

test("the session-row rules live in kit.css under a fence, not in desktop.css", () => {
  assert.ok(read("kit.css").includes("/* === shared: session rows (desktop and phone) === */"), "the fence comment");
  for (const sel of ["#sessions .wsh", "#sessions .drow", "#sessions .drow .sub.amber", "#sessions .drow .hl-cap.hl-oom.is-new", "#sessions .wsh .wplus"]) {
    assert.ok(hasRule(kit, sel), "kit.css has " + sel);
    assert.ok(!hasRule(desk, sel), "desktop.css no longer has " + sel);
  }
});

test("#sessions, .grp and #hl-pop stay in desktop.css", () => {
  assert.ok(hasRule(desk, "#sessions"), "#sessions");
  assert.ok(hasRule(desk, ".grp"), ".grp");
  assert.ok(hasRule(desk, "#hl-pop"), "#hl-pop");
  assert.ok(!hasRule(kit, "#sessions"), "#sessions is not in the kit");
  assert.ok(!hasRule(kit, "#hl-pop"), "#hl-pop is not in the kit");
});

test("phone.css shows the row's ⋯ and the group's + without hover, at the tap size", () => {
  assert.equal(declared(phone, "#sessions .drow .kbtn", "opacity"), "1");
  assert.equal(declared(phone, "#sessions .drow .kbtn", "width"), "var(--tap)");
  assert.equal(declared(phone, "#sessions .drow .kbtn", "height"), "var(--tap)");
  assert.equal(declared(phone, "#sessions .wsh .wplus", "opacity"), "1");
  assert.equal(declared(phone, "#sessions .wsh .wplus", "width"), "var(--tap)");
  assert.equal(declared(phone, "#sessions .wsh .wplus", "height"), "var(--tap)");
  assert.ok(!/@media\s*\(\s*hover/.test(phone), "not inside a (hover: none) query: Android has no hover, Playwright's Chromium does");
});

test("phone.css gives the group toggle and the row name the tap floor", () => {
  assert.equal(declared(phone, "#sessions .wsh .wtog", "min-height"), "var(--tap)");
  assert.equal(declared(phone, "#sessions .drow .nm", "min-height"), "var(--tap)");
});

test("phone.css: the account chip is quiet, the nav pip is amber", () => {
  assert.equal(declared(phone, "#sessions .dchip.acct", "border-color"), "transparent");
  assert.equal(declared(phone, "#sessions .dchip.acct", "color"), "var(--muted)");
  assert.equal(declared(phone, "#mobile-nav .mn-pip", "background"), "var(--amber)");
  assert.equal(declared(phone, "#mobile-nav .mn-pip", "color"), "var(--on-fill)");
});

test("phone.css: the sheet's action rows are the kit menu look", () => {
  assert.equal(declared(phone, "#sheet-modal .arow", "min-height"), "var(--tap)");
  assert.equal(declared(phone, "#sheet-modal .arow", "font-size"), "var(--t-md)");
  assert.equal(declared(phone, "#sheet-modal .arow .gl", "width"), "16px");
  assert.equal(declared(phone, "#sheet-modal .arow.dgr", "color"), "var(--red)");
  assert.equal(declared(phone, "#sheet-modal .arow.dgr .gl", "color"), "var(--red)");
});

test("app.css has none of the old phone list's classes", () => {
  for (const sel of [".mhd", ".mhd .count", ".mhd.needs", ".card .hdr", ".card .msg", ".card .qk", ".card .qk .btn", ".card .wide", ".card .wide .btn",
    "#sessions .smeta", "#sessions .sright", "#sessions .pct", "#sessions .summary", "#sessions .summary.placeholder"]) {
    assert.ok(!hasRule(app, sel), "app.css still has " + sel);
  }
  assert.doesNotMatch(app, /\.mhd\b/);
});

test("app.css's stopped banner sets no border and no background, so the kit's .banner.is-needs shows", () => {
  const bodies = ruleBodies(app, "#stopped-banner-slot .banner");
  assert.ok(bodies.length > 0, "the rule is still there (flex column, margin, overflow-wrap)");
  for (const b of bodies) {
    assert.doesNotMatch(b, /(^|[;\s])border(-[a-z]+)*\s*:/, "no border");
    assert.doesNotMatch(b, /(^|[;\s])background(-[a-z]+)*\s*:/, "no background");
  }
  assert.equal(ruleBodies(app, "#stopped-banner-slot .banner-acts .btn").length, 0, "no button-flex override");
  assert.match(app, /#stopped-banner-slot \.banner p \{[^}]*overflow-wrap:\s*anywhere/);
});

test("the spawn button reads + New session", () => {
  const html = read("index.html");
  const m = /<button id="spawn-go-mobile"[^>]*>([^<]*)<\/button>/.exec(html);
  assert.ok(m, "#spawn-go-mobile");
  assert.equal(m[1], "+ New session");
});

test("the spawn row's buttons take the kit's button size, not an app.css font and height of their own", () => {
  assert.equal(declared(app, "#spawn-row-mobile > .btn", "min-height"), null);
  assert.equal(declared(app, "#spawn-row-mobile > .btn", "font-size"), null);
  assert.equal(declared(app, "#spawn-go-mobile", "font-size"), null);
});

test("phone.css: the banner row and its title button reach the tap floor; .banner-more hides unless .open (design §2.3)", () => {
  for (const slot of ["#disk-banner-slot", "#stopped-banner-slot"]) {
    assert.equal(declared(phone, slot + " .banner-row", "display"), "flex", slot + " row is a flex row");
    assert.equal(declared(phone, slot + " .banner-row", "min-height"), "var(--tap)", slot + " row");
    assert.equal(declared(phone, slot + " .banner-row", "align-items"), "center", slot + " row");
    assert.equal(declared(phone, slot + " .banner-tog", "min-height"), "var(--tap)", slot + " title button");
    assert.equal(declared(phone, slot + " .banner-tog", "flex"), "1 1 auto", slot + " the title takes the row's room");
    assert.equal(declared(phone, slot + " .banner-tog", "min-width"), "0", slot + " the title can shrink and wrap");
    assert.equal(declared(phone, slot + " .banner-more", "display"), "none", slot + " the rest is hidden");
    assert.equal(declared(phone, slot + " .banner.open .banner-more", "display"), "flex", slot + " the rest shows when open");
  }
  // Nothing that hides the rest may live outside the phone block: the desktop build has no .banner-more at all.
  assert.ok(!/\.banner-(more|row|tog)/.test(stripComments(read("desktop.css")) + stripComments(read("kit.css")) + app), "no desktop-side banner-more rules");
});
