"use strict";
// An .html file in the phone's viewer: the real viewer-tab.js and viewertoolbar.js; the page itself is a stand-in that records what is
// asked of it (pageview.test.js and pagebar.test.js run the real ones).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");
const { viewerToolbarModel } = require("../static/viewertoolbar.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const settle = async () => { for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r)); };

function rig(name, over) {
  const doc = { hidden: false, activeElement: null, addEventListener() {} };
  class El extends EvNode {
    append(...cs) { super.append(...cs.map((c) => (typeof c === "string" ? new Text(c) : c))); }
    getClientRects() { return st.shown ? [1] : []; }
  }
  doc.createElement = (t) => new El(t, doc);
  doc.createDocumentFragment = () => new El("frag", doc);
  doc.body = new El("body", doc);
  const st = { reads: [], pages: [], codes: 0, shown: true, timers: [], opened: [], unsaved: 0, text: "<p>one</p>", version: "v1", term: { id: "s1" } };
  const cell = { tabs: [] };
  const ctx = vm.createContext(Object.assign({
    document: doc, window: { addEventListener() {}, innerWidth: 390 }, console, Array, Object, Set, Map, Math, Number, JSON, String, Promise, Date, encodeURIComponent,
    requestAnimationFrame: (f) => f(), IS_MAC: false, shortcutHint: () => "", isViewerWrap: () => false, mobileActive: () => true,
    setInterval: (fn, ms) => { st.timers.push({ fn, ms, dead: false }); return st.timers.length; },
    clearInterval: (id) => { if (st.timers[id - 1]) st.timers[id - 1].dead = true; },
    clampScroll: (v) => (Number.isFinite(v) && v > 0 ? Math.floor(v) : 0),
    extOf: (p) => { const b = String(p).split("/").pop(); const i = b.lastIndexOf("."); return i < 0 ? "" : b.slice(i + 1).toLowerCase(); },
    IMAGE_EXTS: new Set(["png"]), markLayoutUnsaved: () => { st.unsaved++; }, showToast() {}, uiIcon: () => new El("svg", doc),
    ViewerFind: class { constructor() { this.el = new El("div", doc); this.isOpen = false; } refresh() {} close() {} open() { st.find = true; } },
    insertTargetFor: () => ({ ok: false, title: "" }), insertOffered: () => false, revealable: () => ({ ok: true }), relativeAvail: () => ({ ok: true }),
    readOnlyFrom: () => true, copyContentPlan: (res) => ({ action: "copy", text: res.data.content }), viewReplyPaints: (a, b) => a === b,
    fsRead: async (p, url) => { st.reads.push(url || p); const meta = /meta=1$/.test(url || ""); return { ok: true, status: 200, data: Object.assign({ kind: "text", version: st.version, lang: "html" }, meta ? {} : { content: st.text }) }; },
    boxFileURL: (sid, p) => "/box/" + sid + p, viewerPrefs: { getWrap: () => false },
    cells: [cell], cellTerminal: () => st.term, openTerminal: (id, n) => st.opened.push([id, n]), lastSessions: [{ id: "s1", name: "alpha" }],
    editorSyncMetaURL: (t) => "/read" + t.path + "&meta=1",
    AgentPage: class {
      constructor(o) { this.o = o; this.texts = []; this.scroll = 0; this.el = new El("div", doc); this.el.className = "pg"; st.pages.push(this); }
      setText(t) { this.texts.push(t); }
      dispose() { this.disposed = true; }
    },
  }, over));
  for (const f of ["viewertoolbar.js", "viewer-tab.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  vm.runInContext("this.ViewerTab = ViewerTab; ViewerTab.prototype.renderCode = function (t) { this.showingMsg = false; this.hasLines = true; const d = document.createElement('pre'); d.textContent = t; this.content.replaceChildren(d); };", ctx);
  const tab = new ctx.ViewerTab(name || "/w/options.html", {});
  cell.tabs.push(tab);
  const btn = (k) => tab.toolbar.querySelector('[data-k="' + k + '"]');
  const live = () => st.timers.filter((t) => !t.dead);
  return { ctx, st, tab, btn, live, doc };
}

test("an .html file opens on its page; the answer goes to the session of the pane it is open in", async () => {
  const r = rig();
  await settle();
  assert.equal(r.st.pages.length, 1);
  assert.deepEqual(r.st.pages[0].texts, ["<p>one</p>"]);
  assert.equal(r.tab.content.children[0], r.st.pages[0].el);
  assert.equal(r.st.pages[0].o.path, "/w/options.html");
  assert.equal(r.st.pages[0].o.sid(), "s1");
  r.st.term = null;
  assert.equal(r.st.pages[0].o.sid(), null);
  r.st.pages[0].o.show("s1");
  assert.deepEqual(r.st.opened, [["s1", "alpha"]], "Paste shows the terminal first");
});

test("the header has Page | Source; Source shows the text, and Page comes back as it was", async () => {
  const r = rig();
  await settle();
  assert.deepEqual([r.btn("page").textContent, r.btn("source").textContent], ["Page", "Source"]);
  assert.deepEqual([r.btn("page").getAttribute("aria-pressed"), r.btn("source").getAttribute("aria-pressed")], ["true", "false"]);
  assert.equal(r.btn("find").hidden, true);
  assert.equal(r.tab.toolbar.querySelector(".vt-path").hidden, true);
  assert.equal(r.tab.openFind("find"), false);
  r.btn("source").click();
  assert.equal(r.tab.content.children[0].textContent, "<p>one</p>");
  assert.equal(r.btn("source").getAttribute("aria-pressed"), "true");
  assert.equal(r.btn("find").hidden, false);
  r.btn("page").click();
  assert.equal(r.st.pages.length, 1);
  assert.equal(r.st.pages[0].texts.length, 1, "the same text is not drawn again");
  assert.equal(r.tab.content.children[0], r.st.pages[0].el);
  assert.equal(r.st.reads.length, 1, "and not read again");
});

test("a file that is not HTML has no switch", async () => {
  const r = rig("/w/a.go");
  await settle();
  assert.equal(r.btn("page").hidden, true);
  assert.equal(r.btn("source").hidden, true);
  assert.equal(r.st.pages.length, 0);
  assert.equal(r.live().length, 0);
});

test("a read of the same text draws nothing; a changed text is drawn in the same page", async () => {
  const r = rig();
  await settle();
  await r.tab.load(true);
  assert.equal(r.st.pages[0].texts.length, 1);
  r.st.text = "<p>two</p>";
  await r.tab.load(true);
  assert.deepEqual(r.st.pages[0].texts, ["<p>one</p>", "<p>two</p>"]);
});

test("the page follows its file by asking for the version, and reads the file only when that changed", async () => {
  const r = rig();
  r.tab.onAttach();
  await settle();
  assert.equal(r.live().length, 1);
  const tick = async () => { r.live()[0].fn(); await settle(); };
  await tick();
  assert.deepEqual(r.st.reads.slice(1), ["/read/w/options.html&meta=1"]);
  r.st.version = "v2"; r.st.text = "<p>two</p>";
  await tick();
  assert.deepEqual(r.st.pages[0].texts.at(-1), "<p>two</p>");
  const n = r.st.reads.length;
  r.st.shown = false; await tick();
  r.st.shown = true; r.doc.hidden = true; await tick();
  assert.equal(r.st.reads.length, n, "nothing is asked while nobody can see it");
  r.tab.onHide();
  assert.equal(r.live().length, 0);
  r.tab.onAttach();
  assert.equal(r.live().length, 1);
  r.tab.dispose();
  assert.equal(r.live().length, 0);
  assert.equal(r.st.pages[0].disposed, true);
});

test("the place in the page is the tab's place, for the layout that is stored", async () => {
  const r = rig();
  await settle();
  r.st.pages[0].scroll = 321;
  r.st.pages[0].o.onScroll(321);
  assert.equal(r.tab.scroll, 321);
  assert.ok(r.st.unsaved > 0);
  r.btn("source").click();
  assert.equal(r.tab.scroll, 0, "Source has its own");
  r.tab.scroll = 55;
  r.btn("page").click();
  assert.equal(r.tab.scroll, 321);
  r.btn("source").click();
  assert.equal(r.tab.scroll, 55);
});

test("toolbar model: what does nothing on a page is off, and says why", () => {
  const ok = { ok: true };
  const m = viewerToolbarModel({ path: "/a.html", lines: false, insert: ok, reveal: ok, rel: ok, pageFile: true, page: true });
  assert.equal(m.page.shown && m.page.pressed && m.source.shown && !m.source.pressed, true);
  assert.equal(m.find.shown, false);
  for (const k of ["wrap", "smaller", "bigger", "gotoLine"]) { assert.equal(m[k].enabled, false, k); assert.match(m[k].title, /Source/); }
  const s = viewerToolbarModel({ path: "/a.html", lines: true, insert: ok, reveal: ok, rel: ok, pageFile: true, page: false });
  assert.equal(s.find.shown && s.wrap.enabled && s.source.pressed, true);
  const e = viewerToolbarModel({ path: "/a.html", insert: ok, reveal: ok, rel: ok, pageFile: true, page: false, editing: true });
  assert.equal(e.page.shown || e.source.shown, false, "not while the file is edited");
});

test("a line asked for shows the source at that line, in a new tab and in one that shows its page", async () => {
  const r = rig();
  await settle();
  r.ctx.vmTargets = [];
  const seen = [];
  r.tab.markTarget = (l) => seen.push(l);
  r.tab.scrollTargetIntoView = () => {};
  r.ctx.clampLine = (l) => ({ line: l, clamped: false });
  r.tab.revealLine(1, 1);
  assert.equal(r.tab.pageShown(), false);
  assert.deepEqual(seen, [1]);
  const nt = new r.ctx.ViewerTab("/w/index.html", { line: 7 });
  assert.equal(nt.pageShown(), false);
  assert.equal(new r.ctx.ViewerTab("/w/index.html", {}).pageShown(), true);
});
