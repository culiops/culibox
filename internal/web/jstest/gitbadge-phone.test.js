"use strict";
// On a phone the viewer is read-only (no Changes to enter, founder ruling 2026-12-03, design 6.2.5): a tree git badge opens the file
// as its name does, and its label says so. On a desktop the badge opens the file's Changes as before.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "static", "gitstatus.js"), "utf8");
function fn(name) {
  const i = SRC.search(new RegExp("^(async )?function " + name + "\\(", "m"));
  assert.ok(i >= 0, name + " is in gitstatus.js");
  return SRC.slice(i, SRC.indexOf("\n}\n", i) + 2);
}

function el(tag) {
  const e = { tag, attrs: {}, dataset: {}, className: "", children: [] };
  e.setAttribute = (k, v) => { e.attrs[k] = v; };
  e.after = () => {}; e.remove = () => {};
  return e;
}

function harness(width, { owns = false } = {}) {
  const calls = [];
  const ctx = {
    window: { innerWidth: width },
    mobileActive: (w) => Number(w) <= 700,
    drawerOwnsFileClicks: () => owns,
    drawerShowFile: (p, o) => calls.push(["dock", p, o]),
    openFile: (p, o) => calls.push(["pane", p, o]),
    gitCurrentMarks: () => new Map([["/r/a.go", { code: "M", title: "Modified", dir: false, untracked: false }]]),
    gitNameTitle: () => {},
    document: { createElement: (t) => el(t) },
  };
  vm.createContext(ctx);
  vm.runInContext(fn("gitPhone") + "\n" + fn("gitOpenChanges") + "\n" + fn("gitMarkRow") + "\nthis.__api = { gitOpenChanges, gitMarkRow };", ctx);
  const row = { querySelector: () => null, append(b) { row.badge = b; } };
  const nameEl = el(); nameEl.after = (b) => { row.badge = b; };
  row.querySelector = (sel) => (sel === ":scope > .ft-name" ? nameEl : null);
  return { calls, api: ctx.__api, row, ctx };
}

test("phone: a badge tap opens the file with no Changes view, in the pane viewer", () => {
  const h = harness(390);
  h.api.gitOpenChanges("/r/a.go");
  assert.equal(h.calls.length, 1);
  assert.equal(h.calls[0][0], "pane");
  assert.equal(h.calls[0][1], "/r/a.go");
  assert.ok(!h.calls[0][2] || h.calls[0][2].view !== "changes", "no view: changes on a phone");
});

test("desktop: a badge tap still asks for Changes (the dock when it owns the tree, else openFile)", () => {
  const a = harness(1280);
  a.api.gitOpenChanges("/r/a.go");
  assert.deepEqual(a.calls, [["pane", "/r/a.go", { view: "changes" }]]);
  const b = harness(1280, { owns: true });
  b.api.gitOpenChanges("/r/a.go");
  assert.deepEqual(b.calls, [["dock", "/r/a.go", { view: "changes" }]]);
});

test("phone: the badge is a plain mark (a span, no button role, no click handler); desktop: a button that opens changes", () => {
  const p = harness(390);
  p.api.gitMarkRow(p.row, "/r/a.go");
  assert.equal(p.row.badge.tag, "span", "not a button: it is not focusable and not a tap target of its own");
  assert.equal(p.row.badge.attrs.role, "img");
  assert.equal(p.row.badge.attrs["aria-label"], "Modified");
  assert.equal(p.row.badge.onclick, undefined, "the row's own handler takes the tap");
  const d = harness(1280);
  d.api.gitMarkRow(d.row, "/r/a.go");
  assert.equal(d.row.badge.tag, "button");
  assert.match(d.row.badge.attrs["aria-label"], /open changes$/);
});

test("a badge built on one side of the phone edge is rebuilt on the other (the cache key carries the edge)", () => {
  const h = harness(1280);
  h.api.gitMarkRow(h.row, "/r/a.go");
  const first = h.row.badge;
  h.row.querySelector = (sel) => (sel === ":scope > .ft-git, :scope > .ft-git-dot" ? first : sel === ":scope > .ft-name" ? { after: (b) => { h.row.badge = b; } } : null);
  h.ctx.window.innerWidth = 390;
  h.api.gitMarkRow(h.row, "/r/a.go");
  assert.notEqual(h.row.badge, first);
  assert.equal(h.row.badge.tag, "span");
});

// The cache key only helps if something repaints the rows when the window crosses the edge: status is watch-driven (no poll), so
// without a repaint on the crossing a desktop keeps the phone's span badges (no Changes button) until the next agent edit.
test("the 700px crossing handler repaints the tree rows (gitRepaintRows, guarded by typeof)", () => {
  const src = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");
  const at = src.indexOf('window.matchMedia(mobileMediaQuery()).addEventListener("change"');
  assert.ok(at >= 0, "the crossing handler is in app.js");
  const end = src.indexOf("\n  });\n}", at);
  assert.ok(end > at, "the handler's end");
  assert.match(src.slice(at, end), /typeof gitRepaintRows === "function"\) gitRepaintRows\(\)/);
});

test("gitRepaintRows rebuilds a row's badge on the other side of the edge (button on desktop, span on a phone)", () => {
  const h = harness(1280);
  const row = { classList: { contains: () => false, toggle() {} } };
  let cur = null;
  const nameEl = el("span"); nameEl.after = (b) => { cur = b; };
  row.querySelector = (sel) => (sel === ":scope > .ft-name" ? nameEl : cur);
  const ctx = h.ctx;
  ctx.ftTreeEl = { querySelectorAll: () => [row] };
  ctx.ftRowPaths = new Map([[row, "/r/a.go"]]);
  ctx.gitIgnoreRow = () => {}; ctx.gitPaintNote = () => {};
  vm.runInContext(fn("gitRepaintRows") + "\nthis.__rep = gitRepaintRows;", ctx);
  ctx.__rep();
  assert.equal(cur.tag, "button");
  ctx.window.innerWidth = 390; ctx.__rep();
  assert.equal(cur.tag, "span");
  ctx.window.innerWidth = 1280; ctx.__rep();
  assert.equal(cur.tag, "button");
});
