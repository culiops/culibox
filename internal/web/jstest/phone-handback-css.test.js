"use strict";
// The review panel ("Flagged for your review", #handback-modal) and the session row's flagged line on a phone (#405): the
// rules are in phone.css (inside its one block, so the desktop is untouched), the controls wear the 44 px tap floor, long
// paths wrap and the sheet fits 390 px with no sideways scroll. Pure CSS text checks; the look itself is checked on screen.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");
const phone = stripComments(read("phone.css"));
const desk = stripComments(read("desktop.css"));

function ruleBodies(css, sel) {
  const out = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(css))) {
    if (m[1].split(",").map((x) => x.trim().replace(/^@media[^{]*$/, "")).includes(sel)) out.push(m[2]);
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

test("phone.css styles the panel's sheet: full width, capped height, flex column, a body that never scrolls sideways", () => {
  assert.ok(ruleBodies(phone, "#handback-modal").length > 0, "a #handback-modal rule");
  assert.strictEqual(declared(phone, "#handback-modal", "width"), "100%");
  assert.strictEqual(declared(phone, "#handback-modal", "max-width"), "100%");
  assert.match(declared(phone, "#handback-modal", "max-height"), /dvh|vh/);
  assert.strictEqual(declared(phone, "#handback-modal[open]", "display"), "flex");
  assert.strictEqual(declared(phone, "#handback-modal .dbd.pad", "overflow-x"), "hidden");
  assert.strictEqual(declared(phone, "#handback-modal .dbd.pad", "padding"), "14px 12px");
});

test("phone.css wraps every long string the panel shows: paths, reasons, details, the SHA, the sentences", () => {
  for (const sel of ["#handback-modal .hb-file", "#handback-modal .hb-hf", "#handback-modal .hb-open", "#handback-modal .hb-head", "#handback-modal .hb-host-err", "#handback-modal .hb-shav", "#handback-modal .hb-gsum", "#handback-modal .hb-detail", "#handback-modal .hb-why"]) {
    assert.strictEqual(declared(phone, sel, "overflow-wrap"), "anywhere", sel);
  }
  for (const sel of ["#handback-modal .hb-rec", "#handback-modal .hb-list", "#handback-modal .hb-file", "#handback-modal .hb-hf"]) {
    assert.strictEqual(declared(phone, sel, "min-width"), "0", sel + " may shrink below its content");
  }
});

test("phone.css gives the panel's row buttons, summaries and copy buttons the 44 px tap floor", () => {
  for (const sel of ["#handback-modal .hb-open", "#handback-modal .hb-gsum", "#handback-modal .hb-copy", "#handback-modal .hb-reviewed", "#sessions .drow .sub.hb-line"]) {
    assert.strictEqual(declared(phone, sel, "min-height"), "var(--tap)", sel);
  }
  assert.strictEqual(declared(phone, "#handback-modal .hb-open", "width"), "100%", "the whole row line is the tap target");
});

test("phone.css makes the session row's flagged line a warning-tone sub-line button, as the desktop does", () => {
  const sel = "#sessions .drow .sub.hb-line";
  assert.strictEqual(declared(phone, sel, "color"), "var(--warn-fg)");
  assert.strictEqual(declared(phone, sel, "text-align"), "left");
  assert.strictEqual(declared(phone, sel, "background"), "transparent");
  assert.strictEqual(declared(phone, sel, "border"), "0");
});

test("the panel's phone rules sit inside phone.css's one block, and the desktop panel keeps its own sheet width and body height", () => {
  // phone.css is one @media (max-width: 700px) block (phone-scope.test.js); the panel's rules are inside it.
  assert.ok(phone.trim().startsWith("@media (max-width: 700px) {"));
  assert.ok(phone.indexOf("#handback-modal") > phone.indexOf("@media"), "after the block opens");
  assert.ok(phone.lastIndexOf("#handback-modal") < phone.lastIndexOf("}"), "before it closes");
  // The desktop keeps its own look: 760px sheet and a 60vh body.
  assert.strictEqual(declared(desk, "#handback-modal", "width"), "760px");
  assert.strictEqual(declared(desk, "#handback-modal #hb-body", "max-height"), "60vh");
});

test("nothing in phone.css hides the panel or its line", () => {
  for (const sel of ["#handback-modal", "#sessions .drow .sub.hb-line", "#handback-modal .hb-host"]) {
    assert.notStrictEqual(declared(phone, sel, "display"), "none", sel);
  }
});

test("the edited-scripts row (.hb-ed, #420) is not in the amber flag rules: it says 'not flagged', so it wears a neutral bar and no tint", () => {
  for (const [name, css] of [["phone.css", phone], ["desktop.css", desk]]) {
    const amber = ruleBodies(css, "#handback-modal .hb-ed").some((b) => /var\(--warn|--warn-bg/.test(b));
    assert.ok(!amber, name + ": .hb-ed has a warn colour");
    assert.match(declared(css, "#handback-modal .hb-ed", "border-left"), /var\(--line\)/, name);
    assert.strictEqual(declared(css, "#handback-modal .hb-ed", "background"), "none", name);
    assert.strictEqual(declared(css, "#handback-modal .hb-ed", "overflow-wrap"), "anywhere", name + " keeps the wrapping");
    // flag rows and the host-run rows keep the amber look
    assert.match(declared(css, "#handback-modal .hb-hf", "border-left"), /var\(--warn\)/, name);
    assert.strictEqual(declared(css, "#handback-modal .hb-hf", "background"), "var(--warn-bg)", name);
  }
  assert.match(declared(phone, "#handback-modal .hb-file", "background"), /warn-bg/);
  assert.strictEqual(declared(phone, "#handback-modal .hb-ed", "min-width"), "0");
});

// #424: the session row's not-home line is a kit ghost button (btn btn-ghost btn-sm: inline-flex, centred, 24px min-height, no wrap)
// that has to read as the other sub-lines: left-aligned, no extra height on the desktop, the tap floor on the phone.
test("the row's not-home line: phone rule is left-aligned (not the kit's centred flex) and keeps the tap floor", () => {
  const sel = "#sessions .drow .sub.nh-line";
  assert.strictEqual(declared(phone, sel, "justify-content"), "flex-start");
  assert.strictEqual(declared(phone, sel, "text-align"), "left");
  assert.strictEqual(declared(phone, sel, "min-height"), "var(--tap)");
  assert.strictEqual(declared(phone, sel, "white-space"), "normal");
});

test("the row's not-home line: desktop rule is as tall as a sub-line (the kit's 24px min-height is cleared) and clips like one", () => {
  const sel = "#sessions .drow .sub.nh-line";
  assert.strictEqual(declared(desk, sel, "min-height"), "0");
  assert.strictEqual(declared(desk, sel, "height"), "auto");
  assert.strictEqual(declared(desk, sel, "text-align"), "left");
  assert.strictEqual(declared(desk, sel, "white-space"), "nowrap");
  assert.strictEqual(declared(desk, sel, "text-overflow"), "ellipsis");
});

test("the Access tab's not-home link wraps in the value column like the text line it replaced", () => {
  const sel = ".ac-kvs .ac-nh";
  assert.strictEqual(declared(desk, sel, "white-space"), "normal");
  assert.strictEqual(declared(desk, sel, "min-height"), "0");
  assert.strictEqual(declared(desk, sel, "text-align"), "left");
  assert.strictEqual(declared(desk, sel, "justify-content"), "flex-start");
  assert.strictEqual(declared(desk, sel, "padding"), "0");
  // The kit's ghost colour (muted) and .btn weight (500) beat .w-600, so the line keeps its prominence here.
  assert.strictEqual(declared(desk, sel, "color"), "var(--fg)");
  assert.strictEqual(declared(desk, sel, "font-weight"), "var(--w-semibold)");
  assert.strictEqual(declared(desk, sel + ":hover", "color"), "var(--fg)");
  assert.match(fs.readFileSync(path.join(STATIC, "accesstab.js"), "utf8"), /cls: "t-sm w-600 ac-nh"/);
});

// #424: the host-run link on a Came home row, the project page's Merge row's Review and the editor's Review are kit ghost buttons placed
// where a text line was; the kit's centred, 24px, no-wrap button has to be undone for the first, and the others sit on their own line.
test("Came home's host-run link reads as the text line it replaced: as tall as the text, left-aligned, wrapping", () => {
  const sel = "#page-host > #camehome-page.as-page .ch-meta .safety-home.ch-hostrun";
  assert.strictEqual(declared(desk, sel, "min-height"), "0");
  assert.strictEqual(declared(desk, sel, "height"), "auto");
  assert.strictEqual(declared(desk, sel, "padding"), "0");
  assert.strictEqual(declared(desk, sel, "border"), "0");
  assert.strictEqual(declared(desk, sel, "display"), "inline", "it runs on in the row's second line");
  assert.strictEqual(declared(desk, sel, "text-align"), "left");
  assert.strictEqual(declared(desk, sel, "white-space"), "normal");
  assert.strictEqual(declared(desk, sel, "color"), "var(--muted)", "grey: amber on nearly every row trained people to skip amber");
  assert.match(fs.readFileSync(path.join(STATIC, "camehome.js"), "utf8"), /safetyHomeLink\(r\.host\.text, "hostrun"/);
});

test("the Settings Merge row's Review is on its own line, as wide as its word; the editor's sits at the start of its flex column", () => {
  const sel = "#page-host > #settings-modal.as-page #pfv .pfv-id .pfv-merge-home";
  assert.strictEqual(declared(desk, sel, "display"), "flex");
  assert.strictEqual(declared(desk, sel, "width"), "fit-content");
  const app = stripComments(read("app.css"));
  assert.strictEqual(declared(app, "#pf-nothome .pf-nh-home", "align-self"), "flex-start");
});

// #424: the phone's "N files flagged" button is a .btn (white-space: nowrap): a long count wraps instead of overflowing 390 px.
test("the project page's flagged button wraps, is left-aligned and as tall as its text; its comment no longer says desktop only", () => {
  const app = stripComments(read("app.css"));
  const sel = "#pf-nothome .pf-flagged";
  assert.strictEqual(declared(app, sel, "white-space"), "normal");
  assert.strictEqual(declared(app, sel, "text-align"), "left");
  assert.strictEqual(declared(app, sel, "justify-content"), "flex-start");
  assert.strictEqual(declared(app, sel, "min-height"), "0");
  assert.ok(!/added on the desktop only/.test(read("app.css")), "the stale comment is gone");
});

// #424: "Share this folder…" (vmfolders.js vmShareLink) is a kit ghost button placed under a sentence in the copy dialog, the project page and
// New session's warning: on its own line, as wide as its word, left-aligned, wrapping (the kit's is centred and never wraps).
test("the Share this folder… link sits on its own line, left-aligned and wrapping; in New session's warning it sits beside the text", () => {
  const app = stripComments(read("app.css"));
  const sel = ".btn.vm-share-link";
  assert.strictEqual(declared(app, sel, "display"), "flex");
  assert.strictEqual(declared(app, sel, "width"), "fit-content");
  assert.strictEqual(declared(app, sel, "max-width"), "100%");
  assert.strictEqual(declared(app, sel, "justify-content"), "flex-start");
  assert.strictEqual(declared(app, sel, "text-align"), "left");
  assert.strictEqual(declared(app, sel, "white-space"), "normal");
  assert.strictEqual(declared(app, "#runtime-warn .btn.vm-share-link", "margin-top"), "0");
  assert.match(fs.readFileSync(path.join(STATIC, "vmfolders.js"), "utf8"), /cls: "vm-share-link"/);
  assert.notStrictEqual(declared(phone, sel, "display"), "none", "the phone shows it too");
});

// #428 Playwright pass: the link under a readable path was a muted ghost button, indented 8 px against its sentence and flush against the
// checkbox below it. It wears the accent of the other inline links, starts where the sentence starts, and leaves a gap below.
test("the link under a readable path the VM cannot see has the accent colour, no indent and a gap below", () => {
  const app = stripComments(read("app.css"));
  const sel = ".vmrp-lines .btn.vm-share-link";
  assert.strictEqual(declared(app, sel, "color"), "var(--accent)");
  assert.strictEqual(declared(app, sel, "padding"), "0");
  assert.strictEqual(declared(app, sel, "margin-bottom"), "8px", "a gap under it");
  assert.strictEqual(declared(app, sel + ":hover", "color"), "var(--fg)", "the kit's ghost hover colour still shows");
  assert.notStrictEqual(declared(phone, sel, "display"), "none");
});

// The cascade, not just the text: index.html loads app.css, then kit.css, then phone.css, then desktop.css. The kit's `.btn` / `.btn-sm` /
// `.btn-ghost` (0,1,0) set display, justify-content, white-space, min-height and padding, so a rule that re-sets them for a kit button used as a
// text link has to be heavier than 0,1,0 whatever file it sits in (a rule of the same weight in an earlier file loses; #424 review).
function specificity(sel) {
  let s = sel.replace(/\[[^\]]*\]/g, " [a] ").replace(/::[\w-]+/g, " :e ");
  const ids = (s.match(/#[\w-]+/g) || []).length;
  s = s.replace(/#[\w-]+/g, " ");
  const cls = (s.match(/\.[\w-]+|\[a\]|:(?!e\b)[\w-]+/g) || []).length;
  s = s.replace(/\.[\w-]+|\[a\]|:[\w-]+(\([^)]*\))?/g, " ");
  const els = (s.match(/(?:^|[\s>+~])[a-z][\w-]*/gi) || []).length;
  return [ids, cls, els];
}
const heavier = (a, b) => a[0] !== b[0] ? a[0] > b[0] : a[1] !== b[1] ? a[1] > b[1] : a[2] > b[2];

test("specificity helper: counts ids, classes and elements", () => {
  assert.deepStrictEqual(specificity(".btn"), [0, 1, 0]);
  assert.deepStrictEqual(specificity(".btn.vm-share-link"), [0, 2, 0]);
  assert.deepStrictEqual(specificity("#sessions .drow .sub.nh-line"), [1, 3, 0]);
  assert.deepStrictEqual(specificity("#a > #b.c #pfv .d .safety-home:hover"), [3, 4, 0]);
  assert.deepStrictEqual(specificity("ul li a.x"), [0, 1, 3]);
});

test("every rule that restyles a kit button as an inline link is heavier than the kit's .btn (0,1,0), in the file's own cascade position", () => {
  const app = stripComments(read("app.css"));
  const kit = stripComments(read("kit.css"));
  const places = [
    [app, ".btn.vm-share-link"], [app, "#runtime-warn .btn.vm-share-link"], [app, ".kv .v .btn.kv-home"], [app, "#pf-nothome .pf-flagged"],
    [desk, ".ac-kvs .ac-nh"], [desk, "#sessions .drow .sub.nh-line"], [phone, "#sessions .drow .sub.nh-line"],
    [desk, "#page-host > #camehome-page.as-page .ch-meta .safety-home.ch-hostrun"],
    [desk, "#page-host > #settings-modal.as-page #pfv .pfv-came-nh"], // the project page's "2 branches not home"
    [desk, "#page-host > #settings-modal.as-page #pfv .pfv-id .pfv-merge-home"],
    [app, "#pf-nothome .pf-nh-own"], // #426: the phone editor's Overwrite / Bring home anyway button wraps a long branch name
    [desk, "#page-host > #camehome-page.as-page .ch-own"], // and the Came home page's
    [app, "#spawn-err .spawn-next .btn"], // #425: the refused start's next-step control
    [kit, "#sessions .drow .hl-cap .btn.hl-end-box"], // #425: the dropped guard's End this box's sessions… button (kit.css loads after app.css)
    [desk, "#vmfolders .vmf-tbl .btn.vmf-use"], // #428: "Use in a project…" in the VM folders table
    [app, ".vmrp-lines .btn.vm-share-link"], // #428: the link under a readable path the box VM cannot see
    [desk, "#page-host > #settings-modal.as-page #pfv .lib-need .pfv-link"], // Library 1a: the fix link under a ticked MCP entry (the .pfv-link look at 12px)
    [desk, "#ask-modal .lib-kvs .link"], // Library 1a: View in step 2 of the add dialog (the kit's .link, restyled to the row's font)
    [desk, "#page-host > #settings-modal.as-page #library .ctab .c-sub .link"], // Library 1c: Go back to the previous version in a row's Name cell (the kit's .link at the sub-line's font)
    [desk, "#health .hl-v .hl-lib-link"], // Library 1c: Open Library in the Health tab's Library row (the kit's .link at the row's font)
    [phone, "#health .hl-v .hl-lib-link"], // and the phone's rule that hides it (a link to a tab the phone does not have)
    [phone, "#pf-apps-block .chip"], // Apps F2: the phone Apps block's state chip, restored as the Library block's is (next row)
    [phone, "#pf-lib-block .chip"], // Library 1a: the phone block's chip, restored from app.css's phone `.chip` (the terminal chip bar's 44px bordered one), which is not scoped
  ];
  for (const [css, sel] of places) {
    assert.ok(ruleBodies(css, sel).length > 0, sel + " has a rule");
    assert.ok(heavier(specificity(sel), [0, 1, 0]), sel + " " + JSON.stringify(specificity(sel)) + " must beat .btn / .btn-sm / .btn-ghost");
  }
  // The rule that was lost to the kit: a lone .vm-share-link has no rule left.
  assert.strictEqual(ruleBodies(app, ".vm-share-link").length, 0);
  const html = read("index.html");
  assert.ok(html.indexOf('href="/app.css"') < html.indexOf('href="/kit.css"'), "app.css is the earlier sheet: why the weight matters");
});

test("the dropped guard's End this box's sessions… button keeps the kit's height: on the phone that is the 44px tap floor (#425)", () => {
  const kit = stripComments(read("kit.css"));
  const sel = "#sessions .drow .hl-cap .btn.hl-end-box";
  assert.ok(ruleBodies(kit, sel).length > 0);
  for (const prop of ["height", "min-height", "max-height", "padding"]) assert.strictEqual(declared(kit, sel, prop), null, prop + " is the kit's");
  assert.strictEqual(declared(phone, ":root", "--h-sm"), "var(--tap)", "phone.css sets the kit's small control height to the tap floor");
  assert.notStrictEqual(declared(phone, sel, "display"), "none", "the phone shows it too");
});

test("the private-copy dialog's step buttons beat the kit's .btn, wrap their long path and keep the kit's height (#425)", () => {
  const app = stripComments(read("app.css"));
  const sel = "#ask-modal .cd-step .btn";
  assert.ok(ruleBodies(app, sel).length > 0);
  assert.ok(heavier(specificity(sel), [0, 1, 0]));
  assert.strictEqual(declared(app, sel, "white-space"), "normal");
  assert.strictEqual(declared(app, sel, "overflow-wrap"), "anywhere");
  for (const prop of ["height", "min-height", "max-height"]) assert.strictEqual(declared(app, sel, prop), null, prop + " is the kit's (the phone's tap floor)");
});

// Playwright pass at 42502235: the project editor's flagged button was 17 px tall on the phone (app.css min-height 0), and the desktop
// Branches row sat tight under the Folder block's copy-location text.
test("the project editor's flagged button wears the phone's 44px floor; its other buttons are kit .btn-sm and nothing shortens them", () => {
  const app = stripComments(read("app.css"));
  assert.strictEqual(declared(app, "#pf-nothome .pf-flagged", "min-height"), "0", "app.css keeps the desktop look");
  assert.strictEqual(declared(phone, "#pf-nothome .pf-flagged", "min-height"), "var(--tap)");
  assert.ok(phone.indexOf("#pf-nothome .pf-flagged") > phone.indexOf("@media"), "inside phone.css's one block");
  // phone.css loads after app.css, so the equal-specificity phone rule wins.
  const html = read("index.html");
  assert.ok(html.indexOf('href="/app.css"') < html.indexOf('href="/phone.css"'));
  const js = read("app.js");
  assert.match(js, /go\.className = "btn btn-sm pf-nh-act"/);
  assert.match(read("kit.css"), /\.btn-sm \{ min-height: var\(--h-sm\)/);
  assert.match(phone, /--h-sm: var\(--tap\)/);
  assert.match(js, /own\.className = "btn btn-sm pf-nh-own"/);
  assert.match(read("camehome.js"), /"btn btn-sm ch-own"/);
  for (const sel of ["#pf-nothome .pf-nh-act", "#pf-nothome .pf-nh-home", "#pf-nothome .pf-nh-own"]) {
    for (const css of [app, desk, phone]) {
      for (const prop of ["height", "min-height", "max-height"]) assert.strictEqual(declared(css, sel, prop), null, sel + " " + prop);
    }
  }
  // The Came home page's own button may grow with a wrapped name; the kit's floor stays.
  assert.strictEqual(declared(desk, "#page-host > #camehome-page.as-page .ch-own", "min-height"), null);
});

test("the desktop Merge and Flagged rows get the grid's 10px above them when they are the first row under a block's lines", () => {
  const sel = "#page-host > #settings-modal.as-page #pfv .pfv-rows > .pfv-home-row:first-child";
  assert.strictEqual(declared(desk, sel, "margin-top"), "10px");
  assert.strictEqual(declared(desk, "#page-host > #settings-modal.as-page #pfv .pfv-rows", "gap"), "10px", "the same 10px the rows already keep between each other");
  const js = read("profilepage.js");
  assert.match(js, /function pfvDrawFlagged[\s\S]*?pfvMk\("div", "pfv-row pfv-home-row"\)/);
  // The Merge row (clone_merge_home on) is the first row there too and sat flush under the red copy-location text.
  assert.match(js, /function pfvDrawRow[\s\S]*?r\.kind === "Merge" \? " pfv-home-row" : ""/);
});

test("phone.css and desktop.css style the Changes section (#426): rows that wrap and shrink, the file path keeps the 44 px button", () => {
  for (const css of [phone, desk]) {
    for (const sel of ["#handback-modal .hb-changes", "#handback-modal .hb-chg-h", "#handback-modal .hb-commit", "#handback-modal .hb-chg", "#handback-modal .hb-cid", "#handback-modal .hb-csub", "#handback-modal .hb-chg-st", "#handback-modal .hb-chg-empty", "#handback-modal .hb-chg-cut"]) {
      assert.ok(ruleBodies(css, sel).length > 0, sel);
    }
    assert.strictEqual(declared(css, "#handback-modal .hb-csub", "min-width"), "0");
    assert.strictEqual(declared(css, "#handback-modal .hb-chg .hb-path", "min-width"), "0");
  }
  assert.strictEqual(declared(phone, "#handback-modal .hb-open", "min-height"), "var(--tap)", "a changed file is a button with the tap floor");
  assert.strictEqual(declared(phone, "#handback-modal .hb-csub", "overflow-wrap"), "anywhere");
});

test("the phone Apps block's chip undoes app.css's phone .chip the same way the Library block's does (Apps F2)", () => {
  // app.css's phone `.chip` (min-height var(--tap), a border) is the terminal chip bar's and is not scoped: each block's chip restores it.
  const props = ["display", "align-items", "min-height", "height", "padding", "border", "border-radius", "font-size", "line-height"];
  for (const p of props) {
    assert.notStrictEqual(declared(phone, "#pf-lib-block .chip", p), null, "the Library rule sets " + p);
    assert.strictEqual(declared(phone, "#pf-apps-block .chip", p), declared(phone, "#pf-lib-block .chip", p), p);
    assert.strictEqual(declared(phone, "#app-runs-page .apprun-finding-head .chip", p), declared(phone, "#pf-lib-block .chip", p), "a finding's chip: " + p);
  }
});

test("Set aside of a run's findings opens at the tap height on the phone", () => {
  assert.strictEqual(declared(phone, "#app-runs-page .apprun-aside-sum", "min-height"), "var(--tap)");
  assert.strictEqual(declared(phone, "#app-runs-page .apprun-aside-sum", "box-sizing"), "border-box");
});
