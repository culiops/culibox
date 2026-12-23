// The phone's Files screen wears the kit: a labelled Upload first in the header, the root picker as a kit field, the dock tree's
// look (colours, family icons, change tints) shared through kit.css, rows at the 44px floor, and no stopped-sessions banner above
// the tree. Pure CSS/HTML text checks; the look itself is proven on screen (evidence.md, Gate G3).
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
    const sels = m[1].split(",").map((x) => x.trim().replace(/^@media[^{]*$/, ""));
    if (sels.includes(sel)) out.push(m[2]);
  }
  return out;
}
const hasRule = (css, sel) => ruleBodies(css, sel).length > 0;
function declared(css, sel, prop) {
  let v = null;
  for (const b of ruleBodies(css, sel)) {
    const m = new RegExp("(?:^|[;\\s])" + prop + "\\s*:\\s*([^;]+)").exec(b);
    if (m) v = m[1].trim();
  }
  return v;
}

const html = read("index.html");
const kit = stripComments(read("kit.css"));
const desk = stripComments(read("desktop.css"));
const phone = stripComments(read("phone.css"));
const app = stripComments(read("app.css"));

// The header's markup: the opening tag of #files-phd to the </div> that closes it (it holds no nested div).
const phd = (() => {
  const at = html.indexOf('id="files-phd"');
  assert.ok(at > 0, "#files-phd");
  return html.slice(at, html.indexOf("</div>", at));
})();

test("#ft-upload is the first button of the Files header, a labelled Upload", () => {
  const buttons = [...phd.matchAll(/<button\b([^>]*)>([\s\S]*?)<\/button>/g)];
  const first = buttons.find((b) => /\bid="ft-upload"/.test(b[1]));
  assert.ok(first, "#ft-upload is in the header");
  assert.ok(buttons.indexOf(first) < buttons.findIndex((b) => /\bid="ft-palette"/.test(b[1])), "before #ft-palette");
  // The collapse caret is hidden on the phone, so "first" means before every other visible button.
  for (const id of ["ft-palette", "ft-newfile", "ft-newdir", "ft-refresh"]) {
    assert.ok(buttons.indexOf(first) < buttons.findIndex((b) => new RegExp('\\bid="' + id + '"').test(b[1])), "before #" + id);
  }
  assert.match(first[1], /aria-label="Upload files"/);
  assert.match(first[2], /<svg\b[^>]*data-uicon="upload"[^>]*aria-hidden="true"[^>]*><\/svg>/);
  assert.match(first[2], /<span class="ft-up-lbl">Upload<\/span>/);
  assert.equal(first[2].replace(/<[^>]*>/g, ""), "Upload", "its text is Upload");
  assert.ok(phd.includes('id="ft-upload-input"'), "the file input is still in the header");
});

test("the dock tree's look is in kit.css under #files-pane, and gone from desktop.css", () => {
  assert.equal(declared(kit, "#files-pane .ft-node > .ft-name", "color"), "var(--tree-file)");
  assert.equal(declared(kit, "#files-pane .ft-node.dir > .ft-name", "color"), "var(--tree-dir)");
  assert.equal(declared(kit, "#files-pane .ft-icon", "color"), "var(--tree-icon)");
  assert.equal(declared(kit, '#files-pane .ft-node[data-fam="tf"] > .ft-icon', "color"), "var(--fam-tf)");
  assert.ok(hasRule(kit, "#files-pane .ft-git"), "the git letter");
  assert.ok(hasRule(kit, "#files-pane .ft-ign:not(.ft-sel) > .ft-name"), "ignored rows");
  assert.ok(hasRule(kit, "#files-pane .ft-node:has(> .ft-chg)"), "the session bar");
  for (const sel of ["#drawer .ft-node > .ft-name", "#drawer .ft-node.dir > .ft-name", "#drawer .ft-icon", "#drawer .ft-git",
    "#drawer .ft-ign:not(.ft-sel) > .ft-name", "#drawer .ft-node:has(> .ft-chg)", "#drawer .ft-node.dir"]) {
    assert.ok(!hasRule(desk, sel), "desktop.css no longer has " + sel);
  }
  // The row's layout (guides, indent, chevrons, washes, the type) is shared too: the phone's tree draws the dock's rows.
  for (const sel of ["#files-pane #filetree", "#files-pane .ft-node", "#files-pane .ft-branch", "#files-pane .ft-chev", "#files-pane .ft-node::before",
    "#files-pane .ft-node > .ft-icon", "#files-pane .ft-node.ft-sel"]) {
    assert.ok(hasRule(kit, sel), "kit.css has " + sel);
    if (sel !== "#files-pane .ft-node") assert.ok(!hasRule(desk, sel.replace("#files-pane", "#drawer")), "desktop.css no longer has " + sel.replace("#files-pane", "#drawer"));
  }
  assert.match(declared(kit, "#files-pane .ft-node", "position"), /relative/, "the hidden dot spans are positioned against the row");
  assert.match(declared(kit, "#files-pane .ft-branch", "display"), /none/, "no ├ └ on either layout");
  // Only the off-screen row skip stays: it is held at the desktop's 22px row, the phone's rows are 44.
  assert.match(declared(desk, "#drawer .ft-node", "content-visibility"), /auto/);
  assert.equal(declared(kit, "#files-pane .ft-node", "content-visibility"), null);
});

test("phone.css: Upload is a kit button, first in the header", () => {
  const sel = "html.mobile-screen-files #files-phd #ft-upload";
  assert.equal(declared(phone, sel, "background"), "var(--raise)");
  assert.equal(declared(phone, sel, "border"), "1px solid transparent");
  assert.equal(declared(phone, sel, "border-radius"), "var(--r-ctl)");
  assert.equal(declared(phone, sel, "font-size"), "var(--t-md)");
  assert.equal(declared(phone, sel, "font-weight"), "var(--w-medium)");
  assert.equal(declared(phone, sel, "min-height"), "var(--tap)");
  assert.equal(declared(phone, sel, "padding"), "0 12px");
  assert.equal(declared(phone, sel, "gap"), "6px");
  assert.equal(declared(phone, sel, "color"), "var(--fg)");
  assert.equal(declared(phone, sel, "display"), "inline-flex", "it still shows when the desktop collapse toggle recorded closed");
});

test("app.css's icon-button rules no longer cover #ft-upload", () => {
  assert.ok(!/html\.mobile-screen-files #files-phd #ft-upload/.test(app), "no phone rule for #ft-upload in app.css");
  assert.ok(/html\.mobile-screen-files #files-phd #ft-refresh/.test(app), "the other icon buttons keep theirs");
});

test("phone.css: the root picker is a kit field", () => {
  const sel = "html.mobile-screen-files .ft-row";
  assert.equal(declared(phone, sel, "border"), "1px solid var(--faint)");
  assert.equal(declared(phone, sel, "border-radius"), "var(--r-ctl)");
  assert.equal(declared(phone, sel, "background"), "var(--bg)");
  assert.equal(declared(phone, sel, "min-height"), "var(--tap)");
  assert.equal(declared(phone, sel + ":focus-within", "border-color"), "var(--accent)");
  assert.equal(declared(phone, sel + ":focus-within", "box-shadow"), "0 0 0 1px var(--accent)");
  assert.equal(declared(phone, "html.mobile-screen-files #ft-root-input", "min-height"), "var(--tap)", "the audited control is the input");
  // The "root" prefix and the ▾ stay (app.css draws them).
  assert.match(app, /\.ft-row::before \{[^}]*content: "root"/);
  assert.match(app, /\.ft-row::after \{[^}]*content: "\\25be"/);
});

test("phone.css: tree rows and the row menu reach the 44px floor", () => {
  assert.equal(declared(phone, "#files-pane .ft-node", "min-height"), "var(--tap)");
  assert.equal(declared(phone, "#files-pane .ft-more", "min-height"), "var(--tap)");
  assert.equal(declared(phone, "#files-pane .ft-more", "min-width"), "var(--tap)");
  assert.equal(declared(phone, "#ft-menu button", "min-height"), "var(--tap)");
});

test("phone.css: the stopped-sessions banner is not shown on the Files screen", () => {
  assert.equal(declared(phone, "html.mobile-screen-files #stopped-banner-slot", "display"), "none");
});

test("the phone's Files bar has New file beside New folder, at the tap floor, and a read-only listing hides it (#481)", () => {
  const at = (id) => phd.indexOf('id="' + id + '"');
  assert.ok(at("ft-newfile") > at("ft-palette") && at("ft-newfile") < at("ft-newdir"), "before the +");
  assert.match(phd, /<button id="ft-newfile"[^>]*aria-label="New file"[^>]*><svg data-uicon="file-plus"/);
  const app = fs.readFileSync(path.join(__dirname, "..", "static", "app.css"), "utf8");
  assert.match(app, /html\.mobile-screen-files #files-phd #ft-newfile,\s*html\.mobile-screen-files #files-phd #ft-newdir,/);
  assert.match(app, /#files-phd #ft-newfile\[hidden\], #files-phd #ft-newdir\[hidden\]/);
});
