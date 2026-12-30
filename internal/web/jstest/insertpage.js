"use strict";
// insertpage.js: the page the insert tests run on (#337). Not a test itself (the runner takes *.test.js only).
//
// The REAL tabs.js runs here: Cell with its tabs, dock, views and renderBody, the cells array, renderGrid, toggleMax,
// currentMaximized, focusedTerminal, terminalTabFor. So do the real pagehost.js (currentPage), mobileshell.js (the phone
// breakpoint), shelldock.js, shellnest.js, paneview.js, editorref.js (insertGate), insertvisible.js and insertdecision.js. P1's hand-made
// fakes of the layout hid two of the bugs, so the layout is never faked here: a pane's tabs, its active tab, its view,
// its docked shells and which pane is maximized are what the real Cell makes of the calls a test makes. sessionseat.js is real too: a
// session that is started again goes on in its place, as on the page.
//
// What is stood in, and why it cannot matter to "is this terminal on screen": the DOM (fakedom.js plus a document tree,
// so an element is connected exactly when it hangs under the body), TerminalTab and ViewerTab (the real ones need xterm
// and a socket; Cell only needs their kind, id, element and lifecycle), the pane header and the dock's bar paint
// (renderBar, _renderDock: markup, no state) and the tree and rail followers (syncFocusedTree, renderSteerRail).
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const src = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// script: the text compiled once, however many pages of a test file run it.
const compiled = new Map();
function script(code, name) {
  const key = name + "\n" + code;
  if (!compiled.has(key)) compiled.set(key, new vm.Script(code, { filename: name }));
  return compiled.get(key);
}

// A fake element that knows where it hangs: connected when its chain of parents ends at the document body, and given a
// box (`rect`) only then. A test collapses a pane by setting rect on an element.
function makeNodeClass(doc) {
  return class DNode extends Node {
    constructor(tag) {
      super(tag, doc);
      Object.defineProperty(this, "isConnected", { get: () => { for (let n = this; n; n = n.parent) if (n === doc.body) return true; return false; } });
      this.rect = { width: 800, height: 600 };
      this.style = { setProperty() {}, removeProperty() {} };
      this.offsetWidth = 200;
      this.offsetHeight = 100;
      const cl = this.classList;
      cl.add = (c) => cl.toggle(c, true);
      cl.remove = (c) => cl.toggle(c, false);
    }
    addEventListener(type, fn) { this.heard = this.heard || {}; (this.heard[type] = this.heard[type] || []).push(fn); }
    // fire: the listeners of this very element run, as for an event on it.
    fire(type) { for (const fn of (this.heard && this.heard[type]) || []) fn({ target: this }); }
    blur() { if (doc.activeElement === this) doc.activeElement = doc.body; }
    getClientRects() { return this.getBoundingClientRect().width ? [1] : []; }
    // A box only while connected, and none inside an ancestor that has collapsed to nothing (a pane squeezed to zero) or that
    // the stylesheet hides (doc.hides, the phone's rules).
    getBoundingClientRect() {
      if (!this.isConnected) return { width: 0, height: 0 };
      for (let n = this; n; n = n.parent) {
        if (n.rect && (n.rect.width === 0 || n.rect.height === 0)) return { width: 0, height: 0 };
        if (doc.hides && doc.hides(n)) return { width: 0, height: 0 };
      }
      return this.rect;
    }
  };
}

// opts.before: more files to load just ahead of tabs.js (layout.js, for a test that saves and restores the grid: tabs.js
// reads the stored layout as it loads). Pass a `localStorage` and the timers in `over` for that.
function page(over, opts) {
  const doc = { hidden: false, activeElement: null, hasFocus: () => true };
  const DNode = makeNodeClass(doc);
  doc.body = new DNode("body");
  doc.createElement = (t) => new DNode(t);
  const els = {};
  const mount = (id, parent) => { const n = new DNode("div"); n.id = id; els[id] = n; (parent || doc.body).appendChild(n); return n; };
  const grid = mount("grid");
  const drawer = mount("drawer");
  drawer.hidden = true; // the Files dock starts closed
  doc.getElementById = (id) => els[id] || null;
  doc.addEventListener = () => {};
  doc.querySelectorAll = (sel) => doc.body.querySelectorAll(sel); // applyCap paints the layout buttons it finds (none here)

  // The phone's stylesheet, as far as it decides whether a terminal has a box (app.css, max-width 700px): the Files and Sessions
  // screens hide #grid; on the Terminal screen every cell but the focused one is display:none; the dock is never drawn.
  // Nothing hides on a desktop width. `screen` is the phone's current screen.
  const phoneCss = { screen: "terminal" };
  doc.hides = (n) => {
    if (!(ctx.window.innerWidth <= 700)) return false;
    if (n.id === "grid") return phoneCss.screen !== "terminal";
    if (n.className.split(" ").includes("cell")) { const f = ctx.run_("focusedCell"); return !f || f.el !== n; }
    return n.className === "dock";
  };

  const st = { toasts: [], sent: {}, focused: [], refreshes: 0 };
  const ctx = vm.createContext(Object.assign({
    console, Array, Object, Set, Map, Math, Number, JSON, String, Error, Date, RegExp, Promise,
    document: doc,
    window: { innerWidth: 1280, addEventListener() {}, shellProfile: "bash" },
    requestAnimationFrame: () => 0,
    renderSteerRail() {},
    showToast: (m, opt) => { st.toasts.push([m, !!(opt && opt.error)]); },
    refreshSessions: () => { st.refreshes++; },
    uiIcon: () => new DNode("svg"), // svgicon.js: markup
    // A maximize puts the Files dock aside (app.js); these tests open it by hand where they need it (p.drawer).
    drawerAside: () => null,
    drawerBack() {},
    drawerHold() {},
    drawerBackLate() {},
    lastSessions: [],
  }, over));
  const load = (code, name) => script(code, name).runInContext(ctx);
  ctx.run_ = (code) => load(code, "css");

  // The stand-in tabs: the surface Cell and the insert glue read.
  load(`
    class TerminalTab {
      constructor(id, name) {
        this.kind = "terminal"; this.id = id; this.name = name || id; this.went = []; this.el = document.createElement("div");
        this.el.className = "tab-body"; this.cwd = "/work/" + id; this.disposed = false;
        this.term = { focus: () => __focus(this.id) };
      }
      title() { return this.name; }
      setTitle(n) { this.name = n; }
      status() { return this.parked ? "taken over" : "connected"; }
      take(id, s, asked) { // sessionterm.test.js runs the real ones: a tab that finds another page there gives way, and says so
        this.went.push("take " + id); this.id = id; this.name = (s && s.name) || id;
        this.elsewhere = !this.parked && !asked && !!s && s.attached === true;
      }
      goOn() { this.went.push(this.elsewhere ? "gave way" : "on"); if (this.elsewhere) this.parked = true; }
      retryNow() { this.went.push("retry"); this.parked = this.elsewhere = false; }
      sendText(t) { return __send(this.id, t); }
      grabFocus() { __focus(this.id); }
      onShow() {} onHide() {} onAttach() {} fit() {} dispose() { this.disposed = true; }
    }
    class ViewerTab {
      constructor(p) { this.kind = "viewer"; this.path = p; this.name = p.split("/").pop(); this.el = document.createElement("div"); this.el.className = "tab-body"; }
      title() { return this.name; }
      onShow() {} onHide() {} onAttach() {} dispose() {}
    }
  `, "tabs-standins");
  ctx.__send = (id, t) => { (st.sent[id] = st.sent[id] || []).push(t); return true; };
  ctx.__focus = (id) => { st.focused.push(id); };

  const before = (opts && opts.before) || [];
  for (const f of ["mobileshell.js", "shelldock.js", "sessionseat.js", "shellnest.js", "paneview.js", "pagehost.js", "iconmap.js", "halfmax.js", ...before, "tabs.js", "editorref.js", "insertvisible.js", "insertdecision.js"]) load(src(f), f);
  // The header and the dock's bar are markup; the tree and the rail follow focus, which is not what is asked here.
  load(`
    Cell.prototype.renderBar = function () {};
    Cell.prototype._renderDockBar = function () {};
    Cell.prototype._renderDock = function (shell) {
      if (!this._dockEl) {
        this._dockEl = document.createElement("div");
        this._dockEl.className = "dock";
        this._dockBody = document.createElement("div");
        this._dockEl.append(this._dockBody);
        this._dockSplit = document.createElement("div");
      }
      if (this._dockBody.firstChild !== shell.el) this._dockBody.replaceChildren(shell.el);
    };
    syncFocusedTree = function () {};
  `, "tabs-stubs");
  const run = (code) => load(code, "test");
  const sess = (id, over2) => Object.assign({ id, name: id, activity: "idle", need: "" }, over2);
  const p = {
    ctx, st, doc, els, grid, drawer, run, DNode,
    sessions: (...rows) => { ctx.lastSessions = rows.map((r) => (typeof r === "string" ? sess(r) : r)); },
    sess,
    // Rows named as the user sees the sessions: names({a: "alpha"}) is one idle session "alpha".
    names: (map) => { ctx.lastSessions = Object.entries(map).map(([id, name]) => sess(id, { name })); },
    term: (id, name) => { ctx.__a = [id, name || id]; return run("new TerminalTab(__a[0], __a[1])"); },
    viewer: (p2) => { ctx.__a = p2; return run("new ViewerTab(__a)"); },
    // A pane holding these tabs (the last one active, as addTab leaves it), laid out in the grid.
    pane: (...tabs) => {
      const cell = run("new Cell()");
      ctx.__c = cell;
      run("cells.push(__c)");
      for (const t of tabs) cell.addTab(t);
      run("renderGrid()");
      return cell;
    },
    focus: (cell) => { ctx.__c = cell; run("setFocusedCellRaw(__c)"); },
    maximize: (cell) => { ctx.__c = cell; run("toggleMax(__c)"); },
    // The Files dock in Full mode (what paintDrawerMax writes), open or closed.
    full: (on) => { drawer.hidden = !on; if (on) drawer.dataset.max = "1"; else delete drawer.dataset.max; },
    // A page view open (Settings, Analytics, Audit): pagehost.js's own currentPage() reads this.
    openPage: (id) => { ctx.__d = { id }; run("pageNow = { dlg: __d, mark: null }"); },
    closePage: () => { run("pageNow = null"); },
    width: (w) => { ctx.window.innerWidth = w; },
    // The phone: 390 wide, on one of its screens ("terminal", "files", "sessions").
    phone: (screen) => { ctx.window.innerWidth = 390; phoneCss.screen = screen || "terminal"; },
    // Through JSON: an object made inside the vm has the vm's Object.prototype, which deepStrictEqual does not take for ours.
    decide: (term) => JSON.parse(JSON.stringify(ctx.insertDecision(term))),
  };
  return p;
}

module.exports = { page };
