"use strict";
// apprunedit.js (1skill slice 1, task 3): the exact words a finding would change, under its title on the run page, with a Copy button.
// The words may have been written by an agent in a box: every one is a text node, and a warn is never drawn or copied apart from them.
// The scripts run in a vm context with NO require, as the browser runs them.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const { appRunFindingsRows } = require("../static/apprunmodel.js");

// An element as apprunedit.js touches one. textContent is the only way text gets in; markup throws.
class Node {
  constructor(tag) { this.tag = tag; this.className = ""; this.children = []; this.own = ""; this.dataset = {}; this.focused = 0; }
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.children = []; this.own = String(v); }
  set innerHTML(v) { throw new Error("innerHTML written"); }
  set outerHTML(v) { throw new Error("outerHTML written"); }
  insertAdjacentHTML() { throw new Error("insertAdjacentHTML called"); }
  append(...cs) { for (const c of cs) { assert.ok(c instanceof Node, "only elements are appended"); this.children.push(c); } }
  focus() { this.focused++; }
  all(pred, out = []) { for (const c of this.children) { if (pred(c)) out.push(c); c.all(pred, out); } return out; }
}

function page(copyOk = true) {
  const copied = [], timers = [];
  const ctx = vm.createContext({
    document: { createElement: (tag) => new Node(tag) },
    copyText: (text, done) => { copied.push(text); done(copyOk); },
    setTimeout: (fn) => { timers.push(fn); return timers.length; },
  });
  for (const f of ["apprun.js", "apprunedit.js", "apprunuse.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { ctx, copied, timers, block: (edit) => ctx.apprunEditBlock(edit) };
}

const byCls = (root, cls) => root.all((n) => n.className.split(/\s+/).includes(cls));
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const copyBtn = (root) => root.all((n) => n.tag === "button")[0];

const EDIT = (over) => Object.assign({
  target: "review-notes",
  changes: [{ old: "Otherwise wait.", new: "Fix it on the spot.\n\tThen say so." }, { old: "", new: "Ask once." }],
  lines: ["Seen in: 2 runs", "Tested: in words only"],
  warn: "Removes a line.",
}, over);

test("each change shows the removed words before the new ones, each labelled in words", () => {
  const b = page().block(EDIT({ changes: [{ old: "one", new: "two" }, { old: "three", new: "" }, { old: "", new: "four" }] }));
  const parts = b.all((n) => /\bapprun-edit-(del|add)\b/.test(n.className)).map((n) =>
    [n.className.includes("apprun-edit-del") ? "del" : "add", ...n.children.map((c) => c.textContent)]);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(parts)), [
    ["del", "Remove", "one"], ["add", "Add", "two"], ["del", "Remove", "three"], ["add", "Add", "four"],
  ]);
  assert.deepStrictEqual(texts(b, "apprun-edit-target"), ["In review-notes"]);
  assert.strictEqual(byCls(b, "apprun-edit-change").length, 3, "the two halves of a change are held together");
});

test("an edit that only adds says Add to the target", () => {
  const b = page().block(EDIT({ target: "CLAUDE.md", changes: [{ old: "", new: "x" }, { old: "", new: "y" }] }));
  assert.deepStrictEqual(texts(b, "apprun-edit-target"), ["Add to CLAUDE.md"]);
  assert.strictEqual(byCls(b, "apprun-edit-del").length, 0);
});

test("every string is text: markup stays words", () => {
  const evil = "<img src=x onerror=alert(1)>";
  const b = page().block({ target: evil + "t", changes: [{ old: evil + "o\n  two  spaces", new: evil + "n" }], lines: [evil + "l"], warn: evil + "w" });
  assert.deepStrictEqual(texts(b, "apprun-edit-target"), ["In " + evil + "t"]);
  assert.deepStrictEqual(texts(b, "apprun-edit-text"), [evil + "o\n  two  spaces", evil + "n"]);
  assert.deepStrictEqual(texts(b, "apprun-edit-line"), [evil + "l"]);
  assert.deepStrictEqual(texts(b, "apprun-edit-warn"), [evil + "w"]);
  assert.strictEqual(b.all((n) => n.tag === "img").length, 0);
});

test("the warn stands directly above Copy; the lines come before it", () => {
  const b = page().block(EDIT());
  const kids = b.children.map((n) => n.className);
  const at = kids.findIndex((c) => c.includes("apprun-edit-copy"));
  assert.strictEqual(at, kids.length - 1, "Copy is last");
  assert.strictEqual(b.children[at - 1].textContent, "Removes a line.");
  assert.match(kids[at - 1], /\bapprun-edit-warn\b/);
  assert.deepStrictEqual(texts(b, "apprun-edit-line"), ["Seen in: 2 runs", "Tested: in words only"]);
  assert.ok(kids.findIndex((c) => c.includes("apprun-edit-lines")) < at - 1);
  const btn = b.children[at];
  assert.deepStrictEqual([btn.tag, btn.textContent, btn.type], ["button", "Copy", "button"]);
});

test("no warn and no lines: nothing stands for them", () => {
  const b = page().block({ target: "x", changes: [{ old: "a", new: "b" }] });
  assert.strictEqual(byCls(b, "apprun-edit-warn").length + byCls(b, "apprun-edit-lines").length, 0);
});

test("Copy gives the words with where they go, the warn first", () => {
  const p = page();
  copyBtn(p.block(EDIT())).onclick();
  assert.deepStrictEqual(p.copied, ["Removes a line.\n\n" +
    "In review-notes, replace:\nOtherwise wait.\n\nwith:\nFix it on the spot.\n\tThen say so.\n\n" +
    "Add to review-notes:\nAsk once."]);
  const q = page();
  copyBtn(q.block({ target: "CLAUDE.md", changes: [{ old: "", new: "Ask once." }] })).onclick();
  assert.deepStrictEqual(q.copied, ["Add to CLAUDE.md:\nAsk once."]);
});

test("a removal with nothing added is copied as a removal, not as a replacement by nothing", () => {
  const p = page();
  copyBtn(p.block({ target: "review-notes", changes: [{ old: "Ask every time.", new: "" }, { old: "a", new: "b" }], warn: "Removes a line." })).onclick();
  assert.deepStrictEqual(p.copied, ["Removes a line.\n\nIn review-notes, remove:\nAsk every time.\n\nIn review-notes, replace:\na\n\nwith:\nb"]);
});

test("Copy says whether it worked, keeps the keyboard and comes back", () => {
  for (const [ok, said] of [[true, "Copied"], [false, "Could not copy"]]) {
    const p = page(ok);
    const btn = copyBtn(p.block(EDIT()));
    btn.onclick();
    assert.strictEqual(btn.textContent, said);
    assert.strictEqual(btn.focused, 1, "the fallback copy takes the focus away; it comes back");
    p.timers.forEach((fn) => fn());
    assert.strictEqual(btn.textContent, "Copy");
  }
});

test("a finding's row carries its edit; a row without one is as it was", () => {
  const f = { id: "a", group: "g", title: "t", options: [{ id: "ok", label: "OK" }], answer: null };
  const rows = appRunFindingsRows({ findings: [Object.assign({ edit: EDIT() }, f), Object.assign({}, f, { id: "b" })] });
  assert.deepStrictEqual(rows.open[0].edit, EDIT());
  assert.deepStrictEqual(Object.keys(rows.open[1]), ["id", "group", "title", "options", "answer", "needs"]);
});

test("apprunedit.js writes no markup, and index.html loads it with the run page", () => {
  const src = read("apprunedit.js").replace(/^\s*\/\/.*$/gm, "");
  for (const bad of [/\.innerHTML\b/, /\.outerHTML\b/, /insertAdjacentHTML/, /DOMParser/, /document\.write/, /createContextualFragment/]) assert.doesNotMatch(src, bad);
  const html = read("index.html");
  assert.ok(html.includes('<script src="/apprunedit.js"></script>'));
});

test("the words wrap, and Copy is at the tap height on the phone", () => {
  const rule = (file, sel) => {
    const css = read(file).replace(/\/\*[\s\S]*?\*\//g, "");
    const m = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].find((r) => r[1].trim() === sel);
    assert.ok(m, file + ": " + sel);
    return m[2];
  };
  assert.match(rule("app.css", "#app-runs-page .apprun-edit-text"), /white-space: pre-wrap; overflow-wrap: anywhere;/);
  // The report's blocks hold the same words (before and after, a saved note): a phone must not cut a line off at its edge.
  assert.match(rule("app.css", "#app-runs-page .apprun-report pre"), /white-space: pre-wrap; overflow-wrap: anywhere;/);
  assert.match(rule("phone.css", "#app-runs-page .apprun-edit-copy"), /min-height: var\(--tap\);/);
});
