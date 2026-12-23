// Task 9b: the explorer's top row, the Changes section and New file are markup, a stylesheet and wiring a node test cannot
// render. These are source pins for them (dock-changes-dom.test.js runs the real dockchanges.js against a fake page, and
// changesmodel.test.js the pure half; the visual check proves the look): the Changes section sits in the explorer column
// ahead of the tree, reads its rows from changesRows and its counts from /api/git/numstat, every desktop rule is the
// desktop's, and New file goes through the name prompt and POST /api/fs/newfile.
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
const html = read("index.html");
// The explorer column's own markup: from its opening tag to the folded strip that follows it.
const tree = html.slice(html.indexOf('id="drawer-tree"'), html.indexOf('id="drawer-strip"'));

test("dockchanges.js builds the section from changesRows and asks /api/git/numstat and /api/git/base", () => {
  const js = stripComments(read("dockchanges.js"));
  assert.match(js, /changesView\(/, "the section's model is the pure changesView");
  assert.match(read("changesmodel.js"), /changesRows\(/, "which is built on changesRows");
  assert.match(js, /\/api\/git\/numstat/);
  assert.match(js, /\/api\/git\/base/);
  // The client never names a ref: the base body is the path alone, the numstat body the path, a scope and fresh.
  assert.doesNotMatch(js, /baseRef|mergeBase/, "no ref is read or sent from here");
  assert.match(js, /\bdockScope\b/);
  assert.match(js, /\bgitBaseFor\b/);
  assert.match(js, /agent-box:changesScope|DKC_SCOPE_KEY|CHANGES_SCOPE_KEY/);
});

test("#dock-changes is in the explorer column, ahead of the root header and of the tree that is moved in after it", () => {
  assert.ok(tree.includes('id="dock-changes"'), "#dock-changes is inside #drawer-tree");
  const at = (s) => tree.indexOf(s);
  assert.ok(at('class="dr-goto"') >= 0 && at('class="dr-goto"') < at('id="dock-changes"'), "under the top row");
  assert.ok(at('id="dock-changes"') < at('id="dock-root"'), "ahead of the root header");
  assert.ok(at('id="dock-root"') < at('class="dr-tnote"'), "and of the note");
  // The tree is the existing #files-pane, moved in by appendChild: it lands after everything the column holds.
  assert.ok(html.indexOf('id="files-pane"') < html.indexOf('id="drawer-tree"'), "#files-pane starts in the sidebar");
  assert.match(stripComments(read("app.js")), /moveIntoDrawer\(\$\("files-pane"\), \$\("drawer-tree"\) \|\| body\)/);
  assert.match(stripComments(read("app.js")), /body\.appendChild\(node\)/);
});

test("the top row has Go to file with its chord, New file and a ⋯ menu; the section has its scope toggle, branch row and Review", () => {
  const top = tree.slice(0, tree.indexOf('id="dock-changes"'));
  assert.match(top, /id="drawer-goto-in"/);
  assert.match(top, /id="dock-newfile"[^>]*aria-label="New file"/);
  assert.match(top, /id="dock-more"[^>]*aria-haspopup="menu"/);
  const sec = tree.slice(tree.indexOf('id="dock-changes"'), tree.indexOf('id="dock-root"'));
  assert.match(sec, /class="seg dk-scope"/);
  assert.match(sec, /data-scope="head"[^>]*>Uncommitted</);
  assert.match(sec, /data-scope="branch"[^>]*>Branch</);
  assert.match(sec, /class="dk-branch"/);
  assert.match(sec, /id="dock-review"/);
});

test("the dock's explorer hides the old toolbar, and every new rule is inside the desktop block", () => {
  const css = stripComments(read("desktop.css"));
  assert.match(css, /#drawer #files-phd\s*\{[^}]*display:\s*none/);
  for (const sel of [".dk-scope", ".dk-branch", ".dk-mine", ".dk-row", "#dock-changes", ".dk-prov"]) {
    assert.ok(css.includes(sel), sel + " is styled in desktop.css (the one desktop block)");
  }
  assert.doesNotMatch(stripComments(read("app.css")), /\.dk-(row|scope|branch|mine|prov)|#dock-changes/, "app.css (the phone) knows none of it");
});

test("dockchanges.js loads after filesdrawer.js and before app.js; the tree and the status call into it behind typeof guards", () => {
  const order = [...html.matchAll(/<script src="\/([^"]+)"/g)].map((m) => m[1]);
  assert.ok(order.indexOf("dockchanges.js") > order.indexOf("filesdrawer.js"), "after filesdrawer.js");
  assert.ok(order.indexOf("dockchanges.js") < order.indexOf("app.js"), "before app.js");
  assert.match(stripComments(read("gitstatus.js")), /typeof dockChangesOnStatus === "function"/);
  assert.match(stripComments(read("gitstatus.js")), /typeof dockChangesRender === "function"/);
});

test("New file: the name prompt, then POST /api/fs/newfile, then a pinned tab, then the tree refresh; 409 is the 'name already exists' toast", () => {
  assert.match(stripComments(read("fsops.js")), /function fsNewFile\(dir, name\)\s*\{\s*return fsPost\("\/api\/fs\/newfile", \{ dir, name \}\);/);
  const text = read("filetree.js");
  const start = text.indexOf("async function promptNewFile(");
  assert.ok(start >= 0, "promptNewFile is in filetree.js");
  const body = stripComments(text.slice(start, text.indexOf("\n}\n", start) + 2));
  const at = (s) => body.indexOf(s);
  assert.ok(at("askPrompt(") >= 0 && at("askPrompt(") < at("fsNewFile("), "the prompt comes first");
  assert.ok(at("fsNewFile(") < at("drawerShowFile("), "then the create, then the file");
  assert.ok(at("drawerShowFile(") < at("ftLoadRoot("), "the tree's listing, slow or not, does not hold the file back");
  assert.match(body, /preview: false/);
  assert.match(body, /res\.status === 409/);
  assert.match(body, /name already exists/);
});

test("a removed count is the same red as the deleted and conflict letters (--danger), an added one the green of A and U (--ok)", () => {
  const css = stripComments(read("desktop.css"));
  assert.match(css, /\.dk-del\s*\{\s*color:\s*var\(--danger\);\s*\}/);
  assert.match(css, /\.dk-st-c,\s*\.dk-st-d\s*\{\s*color:\s*var\(--danger\);\s*\}/);
  assert.match(css, /\.dk-add\s*\{\s*color:\s*var\(--ok\);\s*\}/);
});

// rulesFor: the declaration text of every rule whose selector list holds exactly `sel`, in source order.
function rulesFor(src, sel) {
  const out = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(src))) {
    if (m[1].split(/,(?![^(]*\))/).map((x) => x.trim()).includes(sel)) out.push(m[2].replace(/\s+/g, " ").trim());
  }
  return out.join(" ");
}

test("a tall tree never takes the Changes section's height: the tree's basis is 0 and the section does not shrink (45% cap, its list scrolls)", () => {
  const css = stripComments(read("desktop.css"));
  // Both used to shrink by their content basis, so a tree taller than the column took the section's rows (3 of 4 shown, then
  // none, with the Uncommitted/Branch toggle painted over the root header). Basis 0 gives the tree only what is left.
  assert.match(rulesFor(css, "#drawer .dr-tree #files-pane"), /flex:\s*1 1 0(px)?[;\s]/, "the tree takes the leftover, whatever its content");
  assert.match(rulesFor(css, "#drawer .dr-tree #files-pane"), /min-height:\s*0/, "and can scroll inside it");
  const sec = rulesFor(css, "#dock-changes");
  assert.match(sec, /flex:\s*0 0 auto/, "the section keeps its content height");
  assert.match(sec, /max-height:\s*min\(var\(--dk-chg-max,\s*45%\)/, "up to 45% of the column, or the share the divider set");
  assert.match(rulesFor(css, ".dk-list"), /overflow-y:\s*auto/, "past which its list scrolls");
  assert.match(rulesFor(css, ".dk-list"), /min-height:\s*0/);
});

test("fix wave: a section body is a stacking context under the sticky header, and a narrow Changes list keeps the file names", () => {
  const css = stripComments(read("desktop.css"));
  const rule = (sel) => { const m = css.match(new RegExp("(?:^|\\n)\\s*" + sel.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + "\\s*\\{([^}]*)\\}")); return m ? m[1] : ""; };
  assert.match(rule(".dk-sec-b"), /position:\s*relative;\s*z-index:\s*0/, "Monaco's overview ruler cannot paint over the header's Open button");
  assert.match(rule(".dk-chg-head"), /flex-wrap:\s*wrap/, "the header wraps instead of cutting 'reviewed n of m'");
  assert.match(rule(".dk-chg-sub"), /min-width:\s*max-content/);
  assert.match(rule(".dk-list"), /container:\s*dklist/);
  assert.match(css, /@container dklist \(max-width: 300px\)\s*\{[\s\S]*?\.dk-nt::before\s*\{[^}]*attr\(data-n\)/, "the chip shrinks to its number");
  assert.match(css, /@container dklist \(max-width: 240px\)\s*\{\s*\.dk-row \.dk-ct\s*\{\s*display:\s*none/, "then the counts go");
});
