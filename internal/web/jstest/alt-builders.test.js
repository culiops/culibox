"use strict";
// The #53 "other checkouts hold this file" note and pick list are drawn in one place, viewer-tab.js (altNoteNodes,
// altPickNode), for both the phone's ViewerTab and the dock's EditorTab. The real functions run in a vm against the fake page
// (fakedom.js); the two classes are pinned to call them, so a second copy of the markup cannot come back.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const src = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");

function page() {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  const ctx = vm.createContext({ console, Array, Object, Set, Map, Math, Number, JSON, Date, document: doc, window: { addEventListener() {} } });
  for (const f of ["viewerpath.js", "viewer-tab.js"]) new vm.Script(src(f), { filename: f }).runInContext(ctx);
  return ctx;
}

const NOW = 1_700_000_000;
const items = [
  { path: "/r/wt-a/x.go", worktree: "wt-a", mtime: NOW - 120 },
  { path: "/r/x.go", worktree: "", mtime: 0 },
];

test("altPickNode: the title, what was not found, and a button per copy with its name and age", () => {
  const ctx = page();
  const real = Date.now;
  Date.now = () => NOW * 1000;
  let box;
  const picked = [];
  try { box = ctx.altPickNode(items, { base: "/r", rel: "x.go" }, (it) => picked.push(it)); } finally { Date.now = real; }
  assert.equal(box.className, "viewer-msg viewer-alts");
  assert.equal(box.children[0].className, "viewer-alts-title");
  assert.equal(box.children[0].textContent, "This file exists in 2 places");
  assert.equal(box.children[1].textContent, "x.go was not found here. Pick the copy to open:");
  const btns = box.children.slice(2);
  assert.equal(btns.length, 2);
  assert.deepEqual(btns.map((b) => b.title), ["/r/wt-a/x.go", "/r/x.go"]);
  assert.deepEqual(btns.map((b) => b.querySelector(".viewer-alt-name").textContent), ["wt-a", "main checkout"]);
  assert.equal(btns[0].querySelector(".viewer-alt-ago").textContent, "2 min ago");
  assert.equal(btns[1].querySelector(".viewer-alt-ago"), null, "no mtime, no age");
  btns[1].click();
  btns[0].click();
  assert.deepEqual(picked, [items[1], items[0]], "a press hands back the item it was drawn from");
});

test("altPickNode: names and paths are text, never markup", () => {
  const ctx = page();
  const evil = '<img src=x onerror="alert(1)">';
  const box = ctx.altPickNode([{ path: "/r/" + evil, worktree: evil, mtime: 0 }], { base: "/r", rel: evil }, () => {});
  const all = [];
  const walk = (n) => { all.push(n); n.children.forEach(walk); };
  walk(box);
  assert.ok(all.every((n) => ["div", "button", "span"].includes(n.tag)), "only the elements the builder makes: " + all.map((n) => n.tag).join(","));
  assert.ok(box.textContent.includes(evil), "the hostile name is shown as text");
});

test("altNoteNodes: the sentence for the main checkout, or with the worktree's name in <code>", () => {
  const ctx = page();
  const main = ctx.altNoteNodes("");
  assert.deepEqual(main, ["Opened from the main checkout — not found in this worktree."]);
  const wt = ctx.altNoteNodes("wt-a");
  assert.equal(wt.length, 3);
  assert.equal(wt[0], "Opened from worktree ");
  assert.equal(wt[1].tag, "code");
  assert.equal(wt[1].textContent, "wt-a");
  assert.equal(wt[2], " — not found here.");
  const evil = ctx.altNoteNodes("<b>x</b>");
  assert.equal(evil[1].textContent, "<b>x</b>");
  assert.equal(evil[1].children.length, 0, "a name with markup in it makes no element");
});

test("ViewerTab and EditorTab both draw the note and the list through the shared builders, and nothing else spells that markup", () => {
  const vt = stripComments(src("viewer-tab.js"));
  const et = stripComments(src("editortab.js"));
  assert.match(vt, /this\.noteEl\.replaceChildren\(\.\.\.altNoteNodes\(worktree, o\)\)/);
  assert.match(vt, /altPickNode\(items, alt, \(it\) => this\.openAlternate\(it\.path, it\.worktree, line\)\)/);
  assert.match(et, /this\.altEl\.replaceChildren\(\.\.\.altNoteNodes\(worktree, o\)\)/);
  assert.match(et, /altPickNode\(items, alt, \(it\) => this\.openAlternate\(it\.path, it\.worktree, line\)\)/);
  const holders = fs.readdirSync(STATIC).filter((n) => n.endsWith(".js") && /viewer-alt-name/.test(stripComments(src(n))));
  assert.deepEqual(holders, ["viewer-tab.js"], "the pick list's markup is built in one file");
  assert.equal((stripComments(src("viewer-tab.js")).match(/viewer-alt-name/g) || []).length, 1, "and once in it");
});

// --- the open-mentioned-files picker, the short note and the different-version line (Task 9) ---------------------------

// shape: what a node draws, as data (tag, class, title, own text, children), to compare two builds of the same list.
const shape = (n) => (typeof n === "string" ? n : { tag: n.tag, cls: n.className, title: n.title, type: n.type, own: n.own, kids: n.children.map(shape) });
const at = (fn) => { const real = Date.now; Date.now = () => NOW * 1000; try { return fn(); } finally { Date.now = real; } };
const cand = (over) => Object.assign({ path: "/r/src/x.go", rel: "src/x.go", worktree: "", mtime: NOW - 120, same: 0 }, over);

test("altPickNode without options is unchanged", () => {
  const ctx = page();
  // Items as the resolver gives them, rel and same included: with no options none of it is drawn.
  const rich = [cand({ worktree: "wt-a", same: 2 }), cand({ path: "/r/x.go", rel: "x.go", mtime: 0 })];
  const plain = at(() => ctx.altPickNode(rich, { base: "/r", rel: "x.go" }, () => {}));
  const undef = at(() => ctx.altPickNode(rich, { base: "/r", rel: "x.go" }, () => {}, undefined));
  assert.deepStrictEqual(shape(undef), shape(plain));
  assert.deepStrictEqual(shape(plain), {
    tag: "div", cls: "viewer-msg viewer-alts", title: undefined, type: undefined, own: "", kids: [
      { tag: "div", cls: "viewer-alts-title", title: undefined, type: undefined, own: "This file exists in 2 places", kids: [] },
      { tag: "div", cls: "viewer-alts-sub", title: undefined, type: undefined, own: "x.go was not found here. Pick the copy to open:", kids: [] },
      { tag: "button", cls: "viewer-alt", title: "/r/src/x.go", type: "button", own: "", kids: [
        { tag: "span", cls: "viewer-alt-name", title: undefined, type: undefined, own: "wt-a", kids: [] },
        { tag: "span", cls: "viewer-alt-ago", title: undefined, type: undefined, own: "2 min ago", kids: [] },
      ] },
      { tag: "button", cls: "viewer-alt", title: "/r/x.go", type: "button", own: "", kids: [
        { tag: "span", cls: "viewer-alt-name", title: undefined, type: undefined, own: "main checkout", kids: [] },
      ] },
    ],
  });
});

test("picker titles for several in the checkout", () => {
  const ctx = page();
  const two = [cand({ path: "/r/a/index.html", rel: "a/index.html" }), cand({ path: "/r/b/index.html", rel: "b/index.html" })];
  const box = at(() => ctx.resolvePickNode({ token: "index.html", items: two, more: false, elsewhere: false }, null, () => {}));
  assert.equal(box.children[0].textContent, "index.html matches 2 files");
  assert.equal(box.children[1].textContent, "Pick the one to open:");
  // Several versions only in other checkouts: the #53 texts, unchanged.
  const wts = [cand({ path: "/r/w1/x.go", worktree: "w1" }), cand({ path: "/r/w2/x.go", worktree: "w2" })];
  const el = at(() => ctx.resolvePickNode({ token: "x.go", items: wts, more: false, elsewhere: true }, null, () => {}));
  assert.equal(el.children[0].textContent, "This file exists in 2 places");
  assert.equal(el.children[1].textContent, "x.go was not found here. Pick the copy to open:");
  // The "Show them" list (founder call 2).
  const d = at(() => ctx.differPickNode(wts, () => {}));
  assert.equal(d.children[0].textContent, "Different versions of this file");
  assert.equal(d.children[1].textContent, "Pick the one to open:");
});

test("rows carry rel, checkout name, age and same-count", () => {
  const ctx = page();
  const items = [cand({ path: "/r/w1/src/x.go", worktree: "w1", same: 2 }), cand({ path: "/r/src/x.go", mtime: NOW - 7200 })];
  const box = at(() => ctx.resolvePickNode({ token: "x.go", items, more: false, elsewhere: true }, null, () => {}));
  const rows = box.children.filter((c) => c.tag === "button");
  assert.equal(rows.length, 2);
  const cols = (b) => b.children.map((c) => [c.className, c.textContent]);
  assert.deepStrictEqual(cols(rows[0]), [
    ["viewer-alt-rel", "src/x.go"], ["viewer-alt-name", "w1"], ["viewer-alt-ago", "2 min ago"], ["viewer-alt-same", "same in 2 other worktrees"],
  ]);
  assert.deepStrictEqual(cols(rows[1]), [["viewer-alt-rel", "src/x.go"], ["viewer-alt-name", "main checkout"], ["viewer-alt-ago", "2 h ago"]], "no merged copies: no count");
  assert.equal(rows[0].title, "/r/w1/src/x.go");
  // The "Show them" rows are the same columns.
  const d = at(() => ctx.differPickNode([cand({ path: "/r/w1/src/x.go", worktree: "w1" })], () => {}));
  assert.deepStrictEqual(cols(d.children[2]), [["viewer-alt-rel", "src/x.go"], ["viewer-alt-name", "w1"], ["viewer-alt-ago", "2 min ago"]]);
});

test("footer appears only when more", () => {
  const ctx = page();
  const items = [cand({ path: "/r/a/x.go" }), cand({ path: "/r/b/x.go" })];
  const FOOT = "Showing the 20 most recently changed. Use Go to file for the rest.";
  const cut = at(() => ctx.resolvePickNode({ token: "x.go", items, more: true, elsewhere: false }, null, () => {}));
  const last = cut.children[cut.children.length - 1];
  assert.equal(last.tag, "div");
  assert.equal(last.textContent, FOOT);
  const whole = at(() => ctx.resolvePickNode({ token: "x.go", items, more: false, elsewhere: false }, null, () => {}));
  assert.ok(!whole.textContent.includes(FOOT));
  assert.equal(whole.children[whole.children.length - 1].tag, "button");
});

// text: the nodes a note element would hold, as the words a reader sees.
const text = (nodes) => nodes.map((n) => (typeof n === "string" ? n : n.textContent)).join("");

test("differNodes one and several", () => {
  const ctx = page();
  const opened = [];
  const shown = [];
  const wt = cand({ path: "/r/w1/src/x.go", worktree: "w1" });
  const one = at(() => ctx.differNodes([wt], (d) => opened.push(d), (l) => shown.push(l)));
  assert.equal(text(one), "A different version of this file is in worktree w1, changed 2 min ago. Open that one");
  const code = one.find((n) => typeof n !== "string" && n.tag === "code");
  assert.equal(code.textContent, "w1", "the name in <code>");
  const btn = one[one.length - 1];
  assert.deepStrictEqual([btn.tag, btn.type, btn.className, btn.textContent], ["button", "button", "link", "Open that one"]);
  btn.click();
  assert.deepStrictEqual(opened, [wt]);
  // The other copy is the main checkout (founder call 3).
  const main = at(() => ctx.differNodes([cand({ worktree: "" })], () => {}, () => {}));
  assert.equal(text(main), "A different version of this file is in the main checkout, changed 2 min ago. Open that one");
  // Several, one of them the main checkout: still the §6 sentence.
  const list = [wt, cand({ worktree: "" })];
  const many = at(() => ctx.differNodes(list, (d) => opened.push(d), (l) => shown.push(l)));
  assert.equal(text(many), "Different versions of this file are in 2 worktrees. Show them");
  const show = many[many.length - 1];
  assert.deepStrictEqual([show.tag, show.className, show.textContent], ["button", "link", "Show them"]);
  show.click();
  assert.equal(shown.length, 1);
  assert.deepStrictEqual(shown[0], list);
  assert.equal(opened.length, 1, "Show them opens nothing by itself");
  // A hostile worktree name stays text.
  const evil = at(() => ctx.differNodes([cand({ worktree: "<b>x</b>" })], () => {}, () => {}));
  assert.equal(evil.find((n) => typeof n !== "string" && n.tag === "code").children.length, 0);
});

test("altNote's short form after Open that one (founder call 1)", () => {
  const ctx = page();
  const wt = ctx.altNoteNodes("w1", { differ: true });
  assert.equal(text(wt), "Opened from worktree w1.");
  assert.equal(wt[1].tag, "code");
  assert.deepEqual(ctx.altNoteNodes("", { differ: true }), ["Opened from the main checkout."]);
  assert.equal(text(ctx.altNoteNodes("w1")), "Opened from worktree w1 — not found here.", "without the flag: the #53 wording");
});

test("a picked row opens at the token's line", () => {
  const ctx = page();
  const differ = [{ path: "/r/w1/b/x.go", worktree: "w1", mtime: NOW }];
  const items = [cand({ path: "/r/a/x.go", rel: "a/x.go" }), cand({ path: "/r/b/x.go", rel: "b/x.go", differ })];
  const opens = [];
  const box = at(() => ctx.resolvePickNode({ token: "x.go", items, more: false, elsewhere: false }, { line: 42, col: 7 }, (p, o) => opens.push([p, o])));
  box.children[3].click();
  assert.deepEqual(opens, [["/r/b/x.go", { line: 42, col: 7, from: undefined, differ }]], "the agent's checkout: no from, its own differ");
  const wts = [cand({ path: "/r/w1/x.go", worktree: "w1" }), cand({ path: "/r/x.go", worktree: "" })];
  const el = at(() => ctx.resolvePickNode({ token: "x.go", items: wts, more: false, elsewhere: true }, { line: 3 }, (p, o) => opens.push([p, o])));
  el.children[3].click();
  assert.deepEqual(opens[1], ["/r/x.go", { line: 3, col: undefined, from: "", differ: undefined }], "elsewhere: from names the checkout, the main one as \"\"");
  const none = at(() => ctx.resolvePickNode({ token: "x.go", items: wts, more: false, elsewhere: true }, null, (p, o) => opens.push([p, o])));
  none.children[2].click();
  assert.deepEqual(opens[2], ["/r/w1/x.go", { line: undefined, col: undefined, from: "w1", differ: undefined }], "no line asked for: none given");
});

test("Show them keeps the sentence above a bounded, scrolling list", () => {
  const ctx = page();
  const list = [cand({ path: "/r/w1/src/x.go", worktree: "w1" }), cand({ worktree: "" })];
  const picked = [];
  const nodes = at(() => ctx.differListNodes(list, (d) => picked.push(d)));
  const scroll = nodes[nodes.length - 1];
  assert.equal(text(nodes.slice(0, -1)), "Different versions of this file are in 2 worktrees.", "the sentence stays, without its button");
  assert.equal(scroll.className, "viewer-alts-scroll");
  assert.equal(scroll.children.length, 1);
  assert.equal(scroll.children[0].className, "viewer-msg viewer-alts");
  assert.equal(scroll.children[0].children[0].textContent, "Different versions of this file");
  scroll.children[0].children[3].click();
  assert.deepStrictEqual(picked, [list[1]]);
  // The box is bounded and scrolls (the real rendering is the browser check's).
  const css = src("app.css");
  const rule = css.match(/\.viewer-alts-scroll \{([^}]*)\}/);
  assert.ok(rule, "app.css styles .viewer-alts-scroll");
  assert.match(rule[1], /max-height: \d+vh;/);
  assert.match(rule[1], /overflow: auto;/);
  // Both viewers draw it through the builder.
  assert.match(stripComments(src("viewer-tab.js")), /this\.noteEl\.replaceChildren\(\.\.\.differListNodes\(list, /);
  assert.match(stripComments(src("editortab.js")), /this\.altEl\.replaceChildren\(\.\.\.differListNodes\(list, /);
});
