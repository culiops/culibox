"use strict";
// filespage.js: the Files dock, for real, on insertpage.js's page (the real tabs.js). Not a test itself (the runner takes *.test.js only).
//
// Real here: filesdrawer.js with its tab state, the parking of viewers and the ask about unsaved edits; docktabs.js, dockfit.js,
// drawerfiles.js, drawersize.js; and app.js's dock functions, cut out of the file (its boot code needs the whole page). So Files opens,
// follows the focus, is put aside by a maximize, comes back, asks, and goes into Full mode as on the page.
// Stood in: the editor (EditorTab needs Monaco), the explorer tree (where it was sent is recorded) and the dock's header markup.
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const src = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// fnSource: a top-level function of a page script, as text.
function fnSource(file, name) {
  const text = src(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(text);
  assert.ok(m, name + " is a top-level function of " + file);
  const eol = text.indexOf("\n", m.index);
  if (text[eol - 1] === "}") return text.slice(m.index, eol + 1); // written on one line
  const end = text.indexOf("\n}\n", m.index);
  assert.ok(end > m.index, name + " ends at column 0");
  return text.slice(m.index, end + 2);
}

const APP = ["drawerDesktop", "openDrawer", "closeDrawerFor", "applyDrawer", "drawerAside", "drawerHold", "drawerBack", "drawerBackLate", "drawerLiveSids",
  "drawerFollowFocus", "drawerTabClosed", "dockCols", "dockTreeShare", "dockMeasure", "paintDrawerLayout", "dockForcesFull", "positionDrawer", "paintDrawerMax",
  "setDrawerMax", "dockFullForget", "dockGiveWay", "dockUncover", "dockTakeKeys", "dockShowTerminal", "keysBack", "drawerRefTook", "drawerTook"];

// addFiles(p, opts) puts the dock on page `p`. opts.width: what the panes and the dock divide (983: a 1280 px window with the sidebar).
//   show(path)    a file is opened in the dock, as a click in the tree does
//   type(path)    the person types in it
//   full(on)      Full / Exit full
//   sid()         the session the dock is on, null while it is closed
//   mode()        "" beside the panes, "full" over them, "forced" when the window has no room for both
//   dirty()       the files that hold an edit, open or put aside
//   asks          the "Discard unsaved changes" asks; answer is what the person says (null: the ask stays open)
//   flush()       runs what was put off with setTimeout
function addFiles(p, opts) {
  const o = opts || {};
  const { ctx, doc, els } = p;
  const load = p.run;
  for (const id of ["layout", "drawer-body", "drawer-max", "drawer-max-label", "drawer-vhost", "dock-bar"]) {
    els[id] = new p.DNode("div");
    els[id].id = id;
    (id.startsWith("drawer-") ? els.drawer : doc.body).appendChild(els[id]);
  }
  const f = { asks: [], answer: null, timers: [], viewers: [], width: o.width || 983 };
  els.layout.getBoundingClientRect = () => ({ left: 0, right: 297 + f.width, width: 297 + f.width, height: 800 });
  els.grid.getBoundingClientRect = () => ({ left: 297, right: 297 + f.width, width: f.width, height: 800 });
  els.grid.getClientRects = () => [1];
  ctx.$ = (id) => els[id] || null;
  ctx.setTimeout = (fn, ms) => { f.timers.push({ fn, ms }); return f.timers.length; };
  ctx.clearTimeout = (id) => { if (f.timers[id - 1]) f.timers[id - 1].fn = null; };
  ctx.askConfirm = (q) => { f.asks.push(q); return f.answer === null ? new Promise(() => {}) : Promise.resolve(f.answer); };
  ctx.normalizePath = (x) => x;
  ctx.savedScroll = (v) => v.scroll || 0;
  ctx.TIER_BOX = "box";
  ctx.gitStatusCodeFor = () => "";
  ctx.ftRoot = () => "/work";
  ctx.drawerStorage = () => null;
  ctx.__editor = (v) => { f.viewers.push(v); };
  ctx.__trees = f.trees = [];
  // The keyboard is somewhere in the document: in a terminal of a pane, or in the file.
  ctx.__focus = (id) => { p.st.focused.push(id); const t = load("terminalTabFor(" + JSON.stringify(id) + ")"); if (t) doc.activeElement = t.el; };
  load(`
    class EditorTab {
      constructor(p, opts) {
        this.path = p; this.opts = opts || {}; this.box = this.opts.box || ""; this.name = p.split("/").pop();
        this.el = document.createElement("div"); this.scroll = 0; this.typed = false; this.gen = 1; this.disposed = false;
        this.toolbarApi = { paint() {} }; __editor(this);
      }
      dirty() { return this.typed; }
      generation() { return this.gen; }
      discardEdits() { this.typed = false; this.gen++; }
      crumbNote() { return ""; }
      leave() { return { of: this.path }; }
      onHide() {} onShow() {} onAttach() {} changed() {}
      focusReader() { __focus("file:" + this.path); document.activeElement = this.el; }
      dispose() { this.disposed = true; }
    }
    let drawerState = { open: null, sessionId: null, pinned: false }, dockTreeAsk = null, dockLingerTimer = 0, drawerHeld = null;
    let dockDrawn = { fold: "", avail: 0, dockW: 0, treeW: 0 };
  `, "files-standins");
  for (const file of ["drawersize.js", "dockfit.js", "docktabs.js", "dockcrumbs.js", "drawerfiles.js"]) load(src(file), file);
  load("let drawerSize = normalizeDrawerSize(null);" + (src("app.js").match(/^let dockFull\w+ = .*$/gm) || []).join("\n"), "files-state");
  for (const name of APP) load(fnSource("app.js", name), "app.js:" + name);
  load(src("filesdrawer.js"), "filesdrawer.js");
  load(fnSource("tabs.js", "syncFocusedTree"), "tabs.js:syncFocusedTree"); // insertpage.js took it out
  load(`
    function dockRefit() {} function moveIntoDrawer() {} function paintDrawerHead() {} function paintDrawerTabs() {} function paintDrawerSize() {}
    function drawerRootTree() {} function toastPlace() {} function dockTreeFold() {} function dockTreeReveal() {}
    function treeFollowTarget(t) { return t ? { root: t.cwd, key: "sess:" + t.id } : null; }
    function syncTreeToRoot(root, key) { __trees.push(key); }
  `, "files-stubs");
  const q = JSON.stringify;
  return Object.defineProperties(f, Object.getOwnPropertyDescriptors({ // not Object.assign: that reads a getter once
    get open() { return load("drawerState.open") === "files"; },
    set open(on) { load(on ? 'openDrawer("files", (cellTerminal(focusedCell) || { id: "a" }).id)' : "closeDrawerFor()"); },
    show: (file) => load("dockOpenFile(dockOpenSid(), " + q(file) + ", {})"),
    type: (file) => { const v = [...load("dockViewers").values()].find((x) => x.path === file); v.typed = true; v.gen++; },
    full: (on) => load("setDrawerMax(" + !!on + ")"),
    sid: () => load("drawerState.open ? drawerState.sessionId : null"),
    mode: () => (els.drawer.hidden || els.drawer.dataset.max !== "1" ? "" : els.drawer.dataset.forced === "1" ? "forced" : "full"),
    dirty: () => [...load("dockViewers").values()].filter((v) => v.dirty()).map((v) => v.path),
    flush: () => { for (const t of f.timers.splice(0)) if (t.fn) t.fn(); },
  }));
}

module.exports = { addFiles, fnSource };
