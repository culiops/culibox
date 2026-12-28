"use strict";
// Task 9 of "open the file the agent mentioned": what the dock's EditorTab and the phone's ViewerTab do with the open options a
// terminal link (and Go to file, Task 10) passes: `pick` (several files fit a name: the list, no read), `from` (opened from another
// checkout: the note, after the read) and `differ` (another checkout holds a different version: one line above the file). The
// builders themselves (resolvePickNode, differNodes, differListNodes, altNoteNodes) are alt-builders.test.js's; here the dock's tab
// runs on editorpage.js's page with them stubbed, and the phone's ViewerTab runs for real with the real builders. Then the
// plumbing: openFile (phone), drawerShowFile and dockMount carry the options as they carry `alt`.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { page } = require("./editorpage.js");
const { Node, Text, EvNode } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const settle = async () => { for (let i = 0; i < 30; i++) await new Promise((r) => setImmediate(r)); };
const cand = (p, over) => Object.assign({ path: p, rel: p.split("/").slice(2).join("/"), worktree: "", mtime: 10, same: 0 }, over);

// The dock's page, with the Task 9 builders recorded: each returns a node whose clicks the test can drive.
function dockPage() {
  const rec = { picks: [], differs: [], differPicks: [], shows: [], notes: [] };
  const p = page({
    altNoteNodes: (wt, o) => { rec.notes.push([wt, o]); return ["note:" + wt + (o && o.differ ? ":short" : "")]; },
    resolvePickNode: (pick, line, onOpen) => { rec.picks.push({ pick, line, onOpen }); return "PICK"; },
    differNodes: (list, onOpen, onShow) => { rec.differs.push({ list, onOpen, onShow }); return ["DIFFER"]; },
    differListNodes: (list, onPick) => { rec.differPicks.push({ list, onPick }); return ["SENTENCE", "DIFFERPICK"]; },
    drawerShowFile: (p2, o) => { rec.shows.push([p2, o]); return true; },
  });
  // The page's fake takes strings in replaceChildren (editorpage's El); the stub nodes above are plain strings.
  return { p, rec };
}

test("EditorTab with pick renders the picker and reads nothing", async () => {
  const { p, rec } = dockPage();
  // As resolveOpenOpts gives them back: every field present.
  const differ = [{ path: "/w/wt/b/index.html", rel: "b/index.html", worktree: "wt", mtime: 30, same: 0 }];
  const items = [cand("/w/a/index.html"), cand("/w/b/index.html", { differ })];
  const tab = new p.EditorTab("/w/index.html", { host: p.host, line: 4, col: 2, pick: { token: "index.html", items, more: true, elsewhere: false } });
  await settle();
  assert.deepEqual(p.st.reads, [], "no read: the path is the name the agent printed, not a file");
  assert.equal(rec.picks.length, 1);
  const got = rec.picks[0];
  assert.equal(got.pick.token, "index.html");
  assert.equal(got.pick.more, true);
  assert.equal(got.pick.elsewhere, false);
  assert.deepEqual(got.pick.items.map((i) => [i.path, i.rel, i.worktree]), [["/w/a/index.html", "a/index.html", ""], ["/w/b/index.html", "b/index.html", ""]]);
  assert.deepEqual(got.pick.items[1].differ, differ);
  assert.deepEqual(got.line, { line: 4, col: 2 });
  assert.equal(tab.bodyEl.textContent, "PICK", "the list fills the body");
  // A row is picked: the tab is re-pointed at it and read, the link's line waits for the editor, and its different version shows.
  got.onOpen("/w/b/index.html", { line: 4, col: 2, from: undefined, differ });
  await settle();
  assert.equal(tab.path, "/w/b/index.html");
  assert.deepEqual(p.st.reads, ["/w/b/index.html"]);
  assert.deepEqual(tab.pendingLine, { line: 4, col: 2 });
  assert.equal(rec.differs.length, 1);
  assert.deepEqual(rec.differs[0].list, differ);
  assert.equal(tab.altEl.hidden, false);
  assert.equal(tab.altEl.textContent, "DIFFER");
  assert.equal(rec.notes.length, 0, "a file of the agent's own checkout has no from note");
});

test("EditorTab with from shows the note after load", async () => {
  const { p, rec } = dockPage();
  let release;
  p.st.fullGate = new Promise((r) => { release = r; });
  p.serve("x\n");
  const tab = new p.EditorTab("/w/wt/x.go", { host: p.host, from: "wt" });
  await settle();
  assert.equal(tab.altEl.hidden, true, "nothing is said before the file is read");
  release();
  await settle();
  assert.deepEqual(p.st.reads, ["/w/wt/x.go"]);
  assert.equal(tab.altEl.hidden, false);
  assert.equal(tab.altEl.textContent, "note:wt", "the #53 wording");
  // The main checkout is from "", and `fromDiffer` (Open that one) asks for the short form.
  const { p: p2, rec: rec2 } = dockPage();
  const main = new p2.EditorTab("/w/x.go", { host: p2.host, from: "", fromDiffer: true });
  await settle();
  assert.equal(main.altEl.textContent, "note::short");
  assert.deepEqual(rec2.notes, [["", { differ: true }]]);
  // A failed read says nothing about where the file came from.
  const { p: p3 } = dockPage();
  p3.setRead({ ok: false, status: 404, data: { error: "not found" } });
  const gone = new p3.EditorTab("/w/wt/gone.go", { host: p3.host, from: "wt" });
  await settle();
  assert.equal(gone.altEl.hidden, true);
  assert.equal(rec.notes.length, 1);
});

test("EditorTab with differ shows the line", async () => {
  const { p, rec } = dockPage();
  const differ = [{ path: "/w/wt/x.md", rel: "x.md", worktree: "wt", mtime: 30, same: 0 }, { path: "/w/x.md", rel: "x.md", worktree: "", mtime: 20, same: 0 }];
  const tab = new p.EditorTab("/w/t/x.go", { host: p.host, line: 8, differ });
  await settle();
  assert.equal(tab.altEl.hidden, false);
  assert.equal(tab.altEl.textContent, "DIFFER");
  const d = rec.differs[0];
  assert.deepEqual(d.list, differ);
  // Open that one: the other copy opens in the dock, at the link's line, with the short note (founder call 1).
  d.onOpen(differ[0]);
  assert.deepEqual(rec.shows, [["/w/wt/x.md", { line: 8, col: undefined, from: "wt", fromDiffer: true }]]);
  // Show them: the list of the versions replaces the line; a pick opens that one the same way.
  d.onShow(differ);
  assert.equal(tab.altEl.textContent, "SENTENCEDIFFERPICK", "the sentence stays over the list");
  assert.deepEqual(rec.differPicks[0].list, differ);
  rec.differPicks[0].onPick(differ[1]);
  assert.deepEqual(rec.shows[1], ["/w/x.md", { line: 8, col: undefined, from: "", fromDiffer: true }]);
  // Options that are not the resolver's shape are dropped, not trusted.
  const { p: p2, rec: rec2 } = dockPage();
  const odd = new p2.EditorTab("/w/y.go", { host: p2.host, differ: [{ path: 3 }, null, "x"], from: 7, pick: { token: "y", items: [{}] } });
  await settle();
  assert.equal(odd.altEl.hidden, true);
  assert.equal(rec2.picks.length, 0);
  assert.deepEqual(p2.st.reads, ["/w/y.go"], "no valid list: an ordinary open");
});

// --- the phone's ViewerTab, real, with the real builders ---------------------------------------------------------------

// El: the shared fake, taking strings in replaceChildren and append as a browser does (the note's sentence is one).
const nodes = (cs) => cs.map((c) => (typeof c === "string" ? new Text(c) : c));
class El extends EvNode {
  replaceChildren(...cs) { super.replaceChildren(...nodes(cs)); }
  append(...cs) { super.append(...nodes(cs)); }
}
function viewerPage() {
  const doc = { activeElement: null };
  doc.createElement = (t) => { const n = new El(t, doc); n.style.setProperty = (k, v) => { n.style[k] = v; }; return n; };
  doc.createDocumentFragment = () => new El("frag", doc);
  const log = { reads: [], repoints: [], opens: [] };
  const state = { res: { ok: true, status: 200, data: { kind: "text", content: "a\nb\n", version: "v1" } } };
  const ctx = vm.createContext({
    document: doc, window: { addEventListener() {} }, console, Array, Object, Set, Map, Math, Number, JSON, String, Promise, Date,
    requestAnimationFrame: (f) => f(), setInterval: () => 1, clearInterval() {},
    normalizePath: (p) => p,
    clampScroll: (v) => (Number.isFinite(v) && v > 0 ? Math.floor(v) : 0),
    extOf: (p) => { const b = String(p).split("/").pop(); const i = b.lastIndexOf("."); return i < 0 ? "" : b.slice(i + 1).toLowerCase(); },
    IMAGE_EXTS: new Set(["png"]),
    MD_EXTS: new Set(["md"]), PAGE_EXTS: new Set(["html"]),
    markLayoutUnsaved() {},
    showToast() {},
    ViewerFind: class { constructor() { this.el = new El("div", doc); this.isOpen = false; } refresh() {} close() {} },
    buildViewerToolbar: () => ({ el: new El("div", doc), paint() {}, closeMenus() {} }),
    fsRead: async (p) => { log.reads.push(p); return state.res; },
    copyContentPlan: (res) => (res.ok ? { action: "copy", text: res.data.content } : { action: "refuse", reason: "error" }),
    readOnlyFrom: () => false,
    repointViewer: (tab, p2, line) => { log.repoints.push([p2, line]); tab.path = p2; return true; },
    openFile: (p2, o) => log.opens.push([p2, o]),
    closeTabEverywhere() {},
    viewerPrefs: { getWrap: () => false },
  });
  for (const f of ["viewerpath.js", "viewerdiff.js", "viewer-tab.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  vm.runInContext("this.ViewerTab = ViewerTab;", ctx);
  // The read view's own drawing is not what is tested here: it records the text it was given.
  ctx.ViewerTab.prototype.renderCode = function (text) { this.showingMsg = false; this.content.replaceChildren(); this.drawn = text; };
  ctx.ViewerTab.prototype.renderMarkdown = ctx.ViewerTab.prototype.renderCode;
  ctx.ViewerTab.prototype.revealLine = function (line, col) { this.revealed = [line, col]; };
  return { ctx, log, state };
}
const buttons = (n) => n.querySelectorAll("button");

test("ViewerTab handles the same three options", async () => {
  // pick: the list in the pane, nothing read; a row opens re-pointed, at the link's line, and its different version shows.
  const v = viewerPage();
  const differ = [{ path: "/w/wt/b/x.go", worktree: "wt", mtime: 30, rel: "b/x.go" }];
  const t = new v.ctx.ViewerTab("/w/x.go", { line: 6, pick: { token: "x.go", items: [cand("/w/a/x.go"), cand("/w/b/x.go", { differ })], more: false, elsewhere: false } });
  await settle();
  assert.deepEqual(v.log.reads, []);
  assert.match(t.content.textContent, /^x\.go matches 2 files/);
  // Reload and the auto-reload have nothing to read in a pick pane: the list stays.
  await t.reload();
  await t.load(true);
  assert.deepEqual(v.log.reads, [], "the name the link printed is never read as a file");
  assert.match(t.content.textContent, /^x\.go matches 2 files/);
  const rows = buttons(t.content);
  assert.equal(rows.length, 2);
  rows[1].click();
  await settle();
  assert.deepEqual(v.log.repoints, [["/w/b/x.go", { line: 6, col: undefined }]]);
  assert.deepEqual(v.log.reads, ["/w/b/x.go"]);
  await t.reload();
  assert.deepEqual(v.log.reads, ["/w/b/x.go", "/w/b/x.go"], "the picked file reloads as any file does");
  assert.deepEqual(t.revealed, [6, undefined], "the token's line is revealed in the picked file");
  assert.equal(t.noteEl.hidden, false);
  assert.match(t.noteEl.textContent, /^A different version of this file is in worktree wt, changed .+\. Open that one$/);
  // Open that one: openFile, at the link's line, with the short note.
  buttons(t.noteEl)[0].click();
  assert.deepEqual(v.log.opens, [["/w/wt/b/x.go", { line: 6, col: undefined, from: "wt", fromDiffer: true }]]);

  // from: the note after the read.
  const f = viewerPage();
  const ft = new f.ctx.ViewerTab("/w/wt/x.go", { from: "wt" });
  await settle();
  assert.equal(ft.noteEl.textContent, "Opened from worktree wt \u2014 not found here.");
  const short = new f.ctx.ViewerTab("/w/x.go", { from: "", fromDiffer: true });
  await settle();
  assert.equal(short.noteEl.textContent, "Opened from the main checkout.");

  // differ, several: Show them lists them in place of the line; a pick opens it with the short note.
  const d = viewerPage();
  const two = [{ path: "/w/w1/x.go", worktree: "w1", mtime: 30, rel: "x.go" }, { path: "/w/x.go", worktree: "", mtime: 20, rel: "x.go" }];
  const dt = new d.ctx.ViewerTab("/w/t/x.go", { line: 2, col: 4, differ: two });
  await settle();
  assert.equal(dt.noteEl.textContent, "Different versions of this file are in 2 worktrees. Show them");
  buttons(dt.noteEl)[0].click();
  assert.match(dt.noteEl.textContent, /^Different versions of this file are in 2 worktrees\.Different versions of this filePick the one to open:/, "the sentence stays, the list under it");
  assert.equal(dt.noteEl.children[dt.noteEl.children.length - 1].className, "viewer-alts-scroll", "in the bounded scroll box");
  const picks = buttons(dt.noteEl);
  assert.equal(picks.length, 2);
  picks[1].click();
  assert.deepEqual(d.log.opens, [["/w/x.go", { line: 2, col: 4, from: "", fromDiffer: true }]]);
  assert.equal(dt.drawn, "a\nb\n", "the file stays on screen under the list");
});

// --- the plumbing ------------------------------------------------------------------------------------------------------

function fn(file, name) {
  const text = read(file);
  const i = text.search(new RegExp("^(async )?function " + name + "\\(", "m"));
  assert.ok(i >= 0, name + " is in " + file);
  return text.slice(i, text.indexOf("\n}\n", i) + 2);
}
const OPTS = { pick: { token: "x", items: [], more: false, elsewhere: false }, from: "", fromDiffer: true, differ: [{ path: "/a" }] };

test("the phone's openFile hands pick, from, fromDiffer and differ to the new ViewerTab, and leaves out what was not given", () => {
  const made = [];
  const cell = { addTab() {}, tabs: [] };
  const ctx = vm.createContext({
    Object, window: { innerWidth: 390 }, mobileActive: () => true, normalizePath: (p) => p, cells: [],
    ViewerTab: class { constructor(p, o) { made.push([p, o]); } focusReader() {} },
    focusedCellOrCreate: () => cell, renderGrid() {}, closeDrawerFor() {}, setMobileScreen() {}, renderMobileChips() {},
  });
  for (const name of ["opensInDock", "openFile"]) new vm.Script(fn("tabs.js", name)).runInContext(ctx);
  ctx.openFile("/w/x", { line: 2, ...OPTS });
  ctx.openFile("/w/y", { line: 3 });
  assert.deepEqual(made, [["/w/x", { line: 2, col: undefined, ...OPTS }], ["/w/y", { line: 3, col: undefined }]]);
});

test("drawerShowFile and dockMount carry the options to the EditorTab of the tab that was asked for, and only to it", () => {
  const shown = [];
  const made = [];
  const ctx = vm.createContext({
    normalizePath: (p) => p,
    drawerState: { sessionId: "s" },
    dockTabKey: (p) => "k:" + p,
    dockStateOf: () => ({}),
    dockOpen: (st) => st,
    dockRemoved: () => [],
    dockViewersSid: null,
    dockViewers: new Map(),
    dockCommit() {}, dockLeftTake: () => undefined,
    dockShow: (o) => shown.push(o),
    dockTreeFold() {},
    dockPin: (st) => st,
    dockDirtyKey: () => false,
    EditorTab: class { constructor(p, o) { made.push([p, o]); } },
    drawerToolbarHost: {},
    drawerPaint() {},
  });
  for (const name of ["drawerShowFile", "dockMount"]) new vm.Script(fn("filesdrawer.js", name)).runInContext(ctx);
  ctx.drawerShowFile("/w/x", { line: 1, ...OPTS });
  const o = shown[0];
  assert.deepEqual([o.pick, o.from, o.fromDiffer, o.differ], [OPTS.pick, "", true, OPTS.differ]);
  ctx.dockMount("s", { key: "k:/w/x", path: "/w/x" }, o);
  ctx.dockMount("s", { key: "k:/w/other", path: "/w/other" }, o);
  const [asked, other] = made.map((m) => m[1]);
  assert.deepEqual([asked.pick, asked.from, asked.fromDiffer, asked.differ], [OPTS.pick, "", true, OPTS.differ]);
  assert.deepEqual([other.pick, other.from, other.fromDiffer, other.differ], [undefined, undefined, undefined, undefined], "a tab nobody asked for now gets none");
});
