"use strict";
// The Files dock's layout and pin logic in app.js and filesdrawer.js, run for real in a vm against a minimal fake page:
// the real functions are cut out of their files (as closepage-callers.test.js does), the real dockfit.js and docktabs.js
// are loaded, and only the DOM is a stand-in. dock-layout-css.test.js pins the markup and stylesheet; the visual check
// proves the result on screen.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { splitAria, clampExplorer, normalizeDrawerSize } = require("../static/drawersize.js");

const STATIC = path.join(__dirname, "..", "static");
const src = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

function fnSource(file, name) {
  const text = src(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(text);
  assert.ok(m, name + " is a top-level function of " + file);
  const end = text.indexOf("\n}\n", m.index);
  assert.ok(end > m.index, name + " ends at column 0");
  return text.slice(m.index, end + 2);
}

// A fake element: just what the dock code reads and writes.
function fake(id) {
  const props = {};
  const attrs = {};
  return {
    id, dataset: {}, hidden: false, disabled: false, textContent: "", className: "", title: "",
    style: { setProperty: (k, v) => { props[k] = v; }, removeProperty: (k) => { delete props[k]; } },
    props, attrs,
    setAttribute: (k, v) => { attrs[k] = String(v); },
    getAttribute: (k) => attrs[k],
  };
}

const IDS = ["drawer", "drawer-body", "drawer-max", "drawer-max-label", "drawer-title", "drawer-sess", "drawer-sess-dot", "drawer-sess-name", "drawer-hint", "drawer-pin"];

// page: a context with the real dock code. `st` is what the test changes: panes (cell count), the focused pane's session,
// the session list, and the stored sizes.
function page(over) {
  const els = Object.fromEntries(IDS.map((id) => [id, fake(id)]));
  els.drawer.hidden = false;
  const st = { cells: 1, maximized: false, focusSid: "a", calls: [], roots: [], timers: [] };
  const ctx = vm.createContext(Object.assign({
    console, Array, Object, Set, Math, Number, JSON,
    setTimeout: (f, ms) => { st.timers.push([f, ms]); return st.timers.length; }, clearTimeout: (n) => { if (st.timers[n - 1]) st.timers[n - 1][0] = () => {}; },
    $: (id) => els[id] || null,
    gridCols: () => Math.min(Math.max(st.cells, 1), 4),
    currentMaximized: () => (st.maximized ? {} : null),
    halfOf: () => st.half || null, // tabs.js: which half of the pane is maximized
    maxEnd: () => { st.half = null; st.calls.push(["maxEnd"]); },
    TREE_ONLY_MIN: 200, TREE_ONLY_MAX: 480, splitAria, clampExplorer, normalizeDrawerSize, // drawersize.js
    cellTerminal: () => (st.focusSid ? { id: st.focusSid } : null),
    focusedCell: {},
    lastSessions: [{ id: "a", name: "alpha" }, { id: "b", name: "beta" }],
    deskDot: (s) => ({ cls: "dot working", title: s.id }),
    drawerDesktop: () => true,
    toastPlace: () => {},
    drawerHoldOnFollow: () => false,
    drawerFilesApply: (prev, next) => st.calls.push(["apply", prev.sessionId, next.sessionId]),
    drawerFocusSame: () => st.calls.push(["same"]),
  }, over));
  const load = (code, name) => new vm.Script(code, { filename: name }).runInContext(ctx);
  load(src("dockfit.js"), "dockfit.js");
  load(src("docktabs.js"), "docktabs.js");
  load('const TREE_DEFAULT = 0.4; let drawerSize = { width: null, tree: 0.4 };' +
    'let drawerState = { open: "files", sessionId: "a", pinned: false }; let dockTreeAsk = null; let dockFullAt = null; let dockFullLeft = null; let dockFullFrom = null;' +
    'let dockLingerTimer = 0; const DOCK_LINGER_MS = 500; let drawerHeld = null; let dockDrawn = { fold: "", avail: 0, dockW: 0, treeW: 0 }; let drawerOrigins = new Map();', "state");
  for (const [file, name] of [
    ["app.js", "dockCols"], ["app.js", "dockTreeShare"], ["app.js", "drawerLiveSids"], ["app.js", "paintDrawerMax"], ["app.js", "paintDrawerLayout"],
    ["app.js", "dockTreeReveal"], ["app.js", "dockTreeFold"], ["app.js", "drawerFollowFocus"], ["app.js", "toggleDrawerPin"],
    ["app.js", "paintDrawerHead"], ["app.js", "drawerSessionName"], ["app.js", "paintDrawerTabs"], ["app.js", "positionDrawer"],
    ["app.js", "dockMeasure"], ["app.js", "dockForcesFull"], ["app.js", "applyDrawer"], ["app.js", "drawerPinCheck"], ["filesdrawer.js", "drawerKeepsTree"],
    ["app.js", "setDrawerMax"], ["app.js", "dockFullForget"], ["app.js", "dockTakeKeys"], ["tabs.js", "tabWaits"], ["app.js", "closeDrawerFor"], ["app.js", "dockShowTerminal"], ["app.js", "openDrawer"],
    ["app.js", "drawerAside"], ["app.js", "drawerBack"], ["app.js", "drawerBackLate"], ["app.js", "paintDrawerSize"], ["app.js", "setSplitAria"], ["app.js", "dockOnlyTree"], ["app.js", "drawnShare"],
    ["app.js", "dockOpenFromTree"], ["app.js", "dockPartsAs"], ["app.js", "dockExplorerChoose"], ["app.js", "dockTreeFoldPress"], ["app.js", "dockSizeWith"],
    ["tabs.js", "syncFocusedTree"], ["tabs.js", "hidesPrompt"], ["tabs.js", "paneHasTab"],
  ]) load(fnSource(file, name), file + ":" + name);
  // Stand-ins for what these call into and the tests do not look at. The real positionDrawer is replaced by a spy: the
  // tests that care about it load it again (see the phone test).
  load("const cells = []; function dockRefit() {} function moveIntoDrawer() {} function drawerRootTree() {}", "stubs");
  // The tree: treeFollowTarget names a root for the focused session's tab, syncTreeToRoot records where the tree was sent.
  ctx.focusedTab = () => (st.focusSid ? { id: st.focusSid } : null);
  ctx.treeFollowTarget = (t) => (t ? { root: "/work/" + t.id, key: "k:" + t.id } : null);
  ctx.syncTreeToRoot = (root, key) => { st.roots.push([root, key]); };
  ctx.drawerOwnsFileClicks = () => true;
  ctx.drawerHasUnsaved = () => false;
  ctx.dockTreeOnly = () => !!st.treeOnly; // filesdrawer.js: no file open (dock-tabs-dom.test.js has the real one)
  ctx.positionDrawer = () => st.calls.push(["position"]);
  return { els, st, ctx, run: (code) => load(code, "test"), sessions: (list) => { ctx.lastSessions = list; } };
}

const dockProps = (p) => ({ dock: p.els.drawer.props["--dock-w"], tree: p.els["drawer-body"].props["--dr-tree"] });

// --- layout ---------------------------------------------------------------------------------------------------

test("a wide window: the dock gets dockLayout's width and the explorer its column, nothing is full or folded", () => {
  const p = page();
  p.run("paintDrawerLayout(1623)");
  assert.deepEqual(dockProps(p), { dock: "1043px", tree: "248px" });
  assert.equal(p.els.drawer.dataset.max, undefined);
  assert.equal(p.els.drawer.dataset.forced, undefined);
  assert.equal(p.els.drawer.dataset.folded, undefined);
  assert.equal(p.els.drawer.props["--grid-w"], "1623px", "Full mode's width is the pane area's");
  assert.deepEqual(p.run("dockDrawn"), { fold: "open", avail: 1623, dockW: 1043, treeW: 248 });
});

test("the pushed width is also set on #layout, so the grid beside the dock can reserve it in Full mode (a custom property only reaches descendants)", () => {
  const p = page();
  p.els.layout = fake("layout");
  p.run("paintDrawerLayout(1190)");
  assert.equal(p.els.drawer.props["--dock-w"], "693px");
  assert.equal(p.els.layout.props["--dock-w"], "693px", "#grid is the dock's sibling: it reads --dock-w from their parent");
  p.run("paintDrawerMax(true, false)");
  p.run("paintDrawerLayout(1190)");
  assert.equal(p.els.layout.props["--dock-w"], "693px", "still the pushed width in Full mode that is not forced: that is what the grid keeps");
  // Forced Full has no pushed dock: the value is left as it was and the margin rule does not apply (data-forced).
  p.st.cells = 2;
  p.run("paintDrawerLayout(975)");
  assert.equal(p.els.drawer.dataset.forced, "1");
  assert.equal(p.els.layout.props["--dock-w"], "693px");
  // No #layout (a test page, a page that is not the app): nothing to write, nothing thrown.
  const q = page();
  assert.doesNotThrow(() => q.run("paintDrawerLayout(1190)"));
});

test("two panes at 1280 with the sidebar open: the explorer folds to its strip", () => {
  const p = page();
  p.st.cells = 2;
  p.run("paintDrawerLayout(983)"); // the founder's case: 1280 minus the 297 sidebar (box ruling R12: it folds, it is not Full)
  assert.equal(p.els.drawer.dataset.folded, "1");
  assert.deepEqual(dockProps(p), { dock: "436px", tree: "36px" });
  assert.equal(p.els.drawer.dataset.max, undefined, "pushed, not Full mode");
  assert.equal(p.els.drawer.dataset.forced, undefined);
});

test("a window made so narrow at once that the grid is 0 px wide is measured (the dock gives the room back); a grid a page hides is not", () => {
  const p = page();
  p.els.layout = Object.assign(fake("layout"), { getBoundingClientRect: () => ({ right: 1280 }) });
  const grid = (width, drawn) => { p.els.grid = Object.assign(fake("grid"), { getBoundingClientRect: () => ({ left: drawn ? 297 : 0, width }), getClientRects: () => (drawn ? [1] : []) }); };
  grid(0, true); // 2560 -> 1280 in one step: the dock is still 1103 px wide
  assert.deepEqual(p.run("dockMeasure()"), { avail: 983, left: 297 });
  grid(0, false); // display: none
  assert.equal(p.run("dockMeasure()"), null);
});

test("a maximized pane is one column on screen, so two cells do not make the dock narrower", () => {
  const p = page();
  p.st.cells = 2;
  p.st.maximized = true;
  assert.equal(p.run("dockCols()"), 1);
  p.st.maximized = false;
  assert.equal(p.run("dockCols()"), 2);
  p.st.cells = 1;
  assert.equal(p.run("dockCols()"), 1);
});

test("1100 wide with 2 panes cannot keep the terminal floors: Full mode is forced, and Esc leaves it alone", () => {
  const p = page();
  p.st.cells = 2;
  p.run("paintDrawerLayout(800)");
  assert.equal(p.els.drawer.dataset.max, "1");
  assert.equal(p.els.drawer.dataset.forced, "1");
  assert.equal(p.els["drawer-max-label"].textContent, "Show terminal", "forced Full mode has no pushed dock to go back to: the toggle closes the dock");
  assert.equal(p.els.drawer.props["--grid-w"], "800px");
  assert.equal(p.els["drawer-body"].props["--dr-tree"], "36px", "Full mode divides the pane area as dockFullLayout says: 800 leaves the editor under 80 columns, so the explorer folds");
  assert.equal(p.els.drawer.props["--dock-w"], undefined, "a zero dock width is never written");
});

test("forced Full mode ends when there is room again, and takes a Full pressed meanwhile with it", () => {
  const p = page();
  p.st.cells = 2;
  p.run("paintDrawerLayout(800)");
  p.run("paintDrawerLayout(1400)");
  assert.equal(p.els.drawer.dataset.max, undefined);
  assert.equal(p.els.drawer.dataset.forced, undefined);
  assert.equal(p.els["drawer-max-label"].textContent, "Full");
  assert.equal(p.els.drawer.props["--dock-w"], "680px", "min(440 + 5 + 248, 1400 - 2 * 360)");
});

test("a Full pressed by the user is not forced: it stays through a layout pass and is laid out over the pane area", () => {
  const p = page();
  p.run("paintDrawerMax(true, false)");
  p.run("paintDrawerLayout(1190)");
  assert.equal(p.els.drawer.dataset.max, "1");
  assert.equal(p.els.drawer.dataset.forced, undefined);
  assert.deepEqual(p.run("dockDrawn"), { fold: "folded", avail: 1190, dockW: 1190, treeW: 300 }, "the explorer's default in Full mode is capped at 300 (35% would be 417)");
  assert.equal(p.els["drawer-body"].props["--dr-tree"], "300px");
});

test("in Full mode an explorer share the user dragged is honoured, not capped (the splitter still widens it)", () => {
  const p = page();
  p.run("paintDrawerMax(true, false)");
  p.run("drawerSize = { width: null, tree: 0.5, explorer: 'open' }");
  p.run("paintDrawerLayout(1190)");
  assert.equal(p.els["drawer-body"].props["--dr-tree"], "595px");
  p.run("paintDrawerLayout(1190, { explorerPx: 714 })"); // a drag in progress
  assert.equal(p.els["drawer-body"].props["--dr-tree"], "714px");
  p.run("drawerSize = { width: null, tree: TREE_DEFAULT }"); // a double-click on the splitter: back to the default
  p.run("paintDrawerLayout(1190)");
  assert.equal(p.els["drawer-body"].props["--dr-tree"], "300px");
});

test("a dragged share is used for the pass but never stored, and an unset explorer share is the dock's default", () => {
  const p = page();
  p.run("paintDrawerLayout(1190, { dockShare: 0.9 })");
  assert.equal(p.els.drawer.props["--dock-w"], "830px", "min(.9 of 1190, 1190 - 360)");
  assert.equal(p.run("drawerSize.width"), null);
  assert.equal(p.run("dockTreeShare()"), null, "TREE_DEFAULT means never dragged: the explorer's own px apply");
  p.run("drawerSize = { width: null, tree: 0.5 }");
  assert.equal(p.run("dockTreeShare()"), 0.5);
});

// --- the folded explorer opened from the strip ------------------------------------------------------------------

test("the strip opens the explorer as a column that pushes the terminals, and a fold change spends the ask", () => {
  const p = page();
  p.st.cells = 2;
  p.run("paintDrawerLayout(1030)");
  assert.equal(p.els.drawer.dataset.folded, "1");
  p.run("positionDrawer = () => paintDrawerLayout(1030)");
  p.run("dockTreeReveal()");
  assert.equal(p.run("dockTreeAsk"), "folded");
  assert.equal(p.els.drawer.dataset.folded, undefined, "the column is open");
  assert.equal(p.els["drawer-body"].props["--dr-tree"], "200px");
  assert.equal(p.els.drawer.props["--dock-w"], "490px", "the terminals gave, down to their 270 floor each: 1030 - 490 = 540");
  // The window gets wider until the explorer unfolds by itself: the transient ask is spent.
  p.run("paintDrawerLayout(2100)");
  assert.equal(p.run("dockTreeAsk"), null);
  // And narrower again: it must not reopen.
  p.run("paintDrawerLayout(1030)");
  assert.equal(p.els.drawer.dataset.folded, "1");
});

test("dockTreeFold folds it again; with nothing opened, or no dock, it and dockTreeReveal change nothing", () => {
  const p = page();
  p.st.cells = 2;
  p.run("positionDrawer = () => paintDrawerLayout(1030)");
  p.run("paintDrawerLayout(1030)");
  p.run("dockTreeReveal()");
  assert.equal(p.els.drawer.dataset.folded, undefined);
  p.run("dockTreeFold()");
  assert.equal(p.run("dockTreeAsk"), null);
  assert.equal(p.els.drawer.dataset.folded, "1");
  p.run("dockTreeFold()"); // nothing to fold
  const open = page();
  open.run("paintDrawerLayout(1623)");
  open.run("dockTreeReveal()"); // not folded: nothing to open
  assert.equal(open.run("dockTreeAsk"), null);
  const shut = page();
  shut.els.drawer.hidden = true;
  shut.run("dockTreeReveal()");
  assert.equal(shut.run("dockTreeAsk"), null);
});

test("when the column cannot push (the editor beside it would be under 260) the ask lands in forced Full mode", () => {
  const p = page();
  p.st.cells = 2;
  p.run("positionDrawer = () => paintDrawerLayout(1000)");
  p.run("paintDrawerLayout(1000)");
  assert.equal(p.els.drawer.dataset.folded, "1");
  p.run("dockTreeReveal()");
  assert.equal(p.els.drawer.dataset.forced, "1");
  assert.equal(p.run("dockTreeAsk"), "folded", "kept: Full mode's explorer is the column too");
});

// --- the user's choice for the explorer (#483) -------------------------------------------------------------------

// live: a page whose measured width is `avail` and whose setDrawerSize stores and repaints, as the real one does.
function live(avail) {
  const p = page();
  p.run("var __avail = " + avail + "; dockMeasure = () => ({ avail: __avail, left: 0 });" +
    "function setDrawerSize(n) { drawerSize = normalizeDrawerSize(n); positionDrawer(); } positionDrawer = () => paintDrawerLayout(__avail);");
  p.els["drawer-strip-tree"] = Object.assign(fake("drawer-strip-tree"), { getClientRects: () => [1], focus() { p.st.calls.push(["focus-strip"]); } });
  p.els["drawer-tree-fold"] = fake("drawer-tree-fold");
  p.run("positionDrawer()");
  p.width = (w) => p.run("__avail = " + w + "; positionDrawer()");
  p.ctx.__st = p.st;
  p.folded = () => p.els.drawer.dataset.folded === "1";
  p.choice = () => p.run("drawerSize.explorer");
  return p;
}

test("the strip opens the explorer for good where the window holds it: opening a file leaves it, and the fold control ends it", () => {
  const p = live(1143); // 1440 with the sidebar
  assert.equal(p.folded(), true, "by itself it folds: the editor has 80 columns");
  p.run("dockExplorerChoose(true); dockTreeReveal()"); // dockStripOpen
  assert.deepEqual([p.folded(), p.choice(), p.run("dockTreeAsk")], [false, "open", null]);
  assert.equal(p.els.drawer.dataset.treeOpen, undefined, "not the transient column");
  p.run("dockTreeFold()"); // what opening a file does
  assert.equal(p.folded(), false);
  p.run("dockTreeFoldPress()");
  assert.deepEqual([p.folded(), p.choice()], [true, undefined], "folding is what this window does by itself, so nothing is kept");
  assert.deepEqual(p.st.calls.filter((c) => c[0] === "focus-strip").length, 1);
  p.width(1623);
  assert.equal(p.folded(), false, "and a wide window shows it again");
});

test("folded by hand in a wide window it stays folded, and the strip brings the window's own layout back", () => {
  const p = live(1623);
  assert.equal(p.folded(), false);
  p.run("dockTreeFoldPress()");
  assert.deepEqual([p.folded(), p.choice()], [true, "folded"]);
  p.width(2263);
  assert.equal(p.folded(), true);
  p.run("dockExplorerChoose(true)");
  assert.deepEqual([p.folded(), p.choice()], [false, undefined]);
});

test("a window that cannot hold the explorer opens it for the moment and keeps no choice; Go to file never keeps one", () => {
  const p = live(960); // the dock is 600: under the explorer's minimum and the editor's floor
  p.run("dockExplorerChoose(true); dockTreeReveal()");
  assert.deepEqual([p.folded(), p.choice(), p.run("dockTreeAsk")], [false, undefined, "folded"]);
  assert.equal(p.els["drawer-tree-fold"].title, "Fold the explorer (Esc)");
  p.run("dockTreeFoldPress()");
  assert.deepEqual([p.folded(), p.choice()], [true, undefined]);
  const q = live(1143);
  q.run("dockTreeReveal()"); // Go to file, Reveal in tree
  assert.deepEqual([q.folded(), q.choice(), q.els.drawer.dataset.treeOpen], [false, undefined, "1"]);
  q.run("dockTreeFold()"); // Esc, or the file opened
  assert.equal(q.folded(), true);
  assert.equal(q.els["drawer-tree-fold"].title, "Fold the explorer");
});

test("the first file opened from the tree leaves the explorer in place for a double-click, then folds it; the terminals do not move", () => {
  const open = (avail) => {
    const p = live(avail);
    p.st.treeOnly = true;
    p.run("positionDrawer()");
    p.els["drawer-tree"] = { contains: () => true };
    p.ctx.document = { activeElement: {} };
    p.run("dockOpenFromTree(() => { __st.treeOnly = false; positionDrawer(); dockTreeFold(); })");
    return p;
  };
  const p = open(1143);
  assert.deepEqual([p.folded(), p.run("dockDrawn.dockW"), p.run("dockDrawn.treeW")], [false, 693, 248]);
  assert.equal(p.st.timers.at(-1)[1], 500);
  p.st.timers.at(-1)[0]();
  assert.deepEqual([p.folded(), p.run("dockDrawn.dockW"), p.choice()], [true, 693, undefined]);
  assert.equal(p.st.calls.filter((c) => c[0] === "focus-strip").length, 1, "the row's keyboard focus goes to the strip");
  const q = open(1143);
  q.run("dockTreeFold(); dockTreeReveal()"); // folded, then Go to file, all within the half second
  q.st.timers.at(-1)[0]();
  assert.equal(q.folded(), false, "what the user asked for is not taken away");
  const r = open(1143); // a second file within the half second: folded at once, and the keyboard is not lost
  r.run("dockOpenFromTree(() => dockTreeFold())");
  assert.deepEqual([r.folded(), r.st.calls.filter((c) => c[0] === "focus-strip").length], [true, 1]);
  assert.equal(open(960).folded(), true, "no room for both: at once");
  assert.equal(open(1623).st.timers.length, 0, "it does not fold here");
});

test("in Full mode one press of the fold control folds a column that Go to file opened before Full, and it stays folded", () => {
  const p = live(1143);
  p.run("dockTreeReveal(); paintDrawerMax(true, false); positionDrawer()");
  assert.equal(p.folded(), false);
  p.run("dockTreeFoldPress()");
  assert.deepEqual([p.folded(), p.choice()], [true, "folded"]);
});

test("with no file open the choice is neither made nor used: the explorer is the whole dock", () => {
  const p = live(1190);
  p.st.treeOnly = true;
  p.run('drawerSize = { width: null, tree: 0.4, explorer: "folded" }; positionDrawer()');
  assert.equal(p.folded(), false);
  p.run("dockExplorerChoose(true)");
  assert.equal(p.choice(), "folded");
});

test("a dragged splitter keeps the explorer as it was drawn: wider than the editor's 80 columns allow is a choice", () => {
  const p = live(1660);
  assert.equal(p.run("dockDrawn.dockW"), 1080);
  p.run('setDrawerSize(dockSizeWith("tree", 324, 0))');
  assert.deepEqual([p.run("dockDrawn.treeW"), p.choice()], [324, undefined], "both fit: no choice needed");
  p.run('setDrawerSize(dockSizeWith("tree", 540, 0))');
  assert.deepEqual([p.run("dockDrawn.treeW"), p.run("dockDrawn.dockW"), p.choice()], [540, 1080, "open"], "and the dock keeps its width");
  p.run('setDrawerSize(dockSizeWith("tree", 2000, 0))'); // End, or a pointer far past the floor
  assert.equal(p.run("drawerSize.explorerPx"), 675, "kept as drawn: 1080 - 5 - 400");
  p.run('setDrawerSize(dockSizeWith("tree", null, 0))');
  assert.equal(p.run("dockDrawn.treeW"), 248);
});

test("a folded explorer that Go to file opened for the moment stays when its splitter is dragged", () => {
  const p = live(1623);
  p.run("dockTreeFoldPress(); dockTreeReveal()");
  assert.equal(p.choice(), "folded");
  p.run('paintDrawerLayout(1623, { explorerPx: 300, explorer: "open" })'); // the drag
  p.run('setDrawerSize(dockSizeWith("tree", 300, 0))');
  assert.deepEqual([p.folded(), p.run("dockDrawn.treeW")], [false, 300]);
  assert.notEqual(p.choice(), "folded");
});

test("a dragged dock edge makes the editor wider, never an explorer whose width the user had set, folded in between or not", () => {
  const p = live(1660);
  const edge = (px) => p.run('setDrawerSize(dockSizeWith("width", ' + px / 1660 + ', drawerSize.explorerPx ? 0 : dockDrawn.treeW))');
  p.run('setDrawerSize(dockSizeWith("tree", 300, 0))');
  edge(1245);
  assert.equal(p.run("dockDrawn.treeW"), 300);
  edge(700);
  assert.equal(p.folded(), true);
  edge(1100);
  assert.equal(p.run("dockDrawn.treeW"), 300);
  // Stored by an older version, as a share of the dock: kept at the px it was drawn at.
  const q = live(1660);
  q.run("setDrawerSize({ width: null, tree: 0.3 })");
  assert.equal(q.run("dockDrawn.treeW"), 324);
  q.run('setDrawerSize(dockSizeWith("width", 0.75, 324))');
  assert.deepEqual([q.run("dockDrawn.dockW"), q.run("dockDrawn.treeW")], [1245, 324]);
});

test("while the edge or the splitter is dragged positionDrawer waits, so a pointer at rest does not bring the stored width back", () => {
  const p = page();
  new vm.Script(fnSource("app.js", "positionDrawer")).runInContext(p.ctx); // the real one, over page()'s spy
  p.run("dockMeasure = () => ({ avail: 1660, left: 0 }); var paintDrawerSize = () => {}; paintDrawerLayout(1660, { dockShare: 0.75 })");
  for (const id of ["drawer-edge", "drawer-split"]) {
    let dragging = true;
    p.els[id] = Object.assign(fake(id), { classList: { contains: () => dragging } });
    p.run("paintDrawerLayout(1660, { dockShare: 0.75 }); positionDrawer()");
    assert.equal(p.run("dockDrawn.dockW"), 1245, id);
    dragging = false;
    p.run("positionDrawer()");
    assert.equal(p.run("dockDrawn.dockW"), 1080, id);
  }
});

// --- the pin -----------------------------------------------------------------------------------------------------

test("focus moves: an unpinned dock follows, a pinned one on a live session stays", () => {
  const p = page();
  p.st.focusSid = "b";
  p.run("drawerFollowFocus()");
  assert.equal(p.run("drawerState.sessionId"), "b");
  assert.deepEqual(p.st.calls.find((c) => c[0] === "apply"), ["apply", "a", "b"]);

  const q = page();
  q.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  q.st.focusSid = "b";
  q.run("drawerFollowFocus()");
  assert.equal(q.run("drawerState.sessionId"), "a");
  assert.equal(q.run("drawerState.pinned"), true);
  assert.ok(!q.st.calls.some((c) => c[0] === "apply"), "nothing was re-applied");
});

test("a pinned session that has ended is unpinned and the dock follows focus", () => {
  const p = page();
  p.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  p.st.focusSid = "b";
  p.sessions([{ id: "a", name: "alpha", exited: true }, { id: "b", name: "beta" }]);
  p.run("drawerFollowFocus()");
  assert.equal(p.run("drawerState.sessionId"), "b");
  assert.equal(p.run("drawerState.pinned"), false);
  // Gone from the list altogether is gone too.
  const q = page();
  q.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  q.st.focusSid = "b";
  q.sessions([{ id: "b", name: "beta" }]);
  q.run("drawerFollowFocus()");
  assert.deepEqual(q.run("({ s: drawerState.sessionId, p: drawerState.pinned })"), { s: "b", p: false });
});

test("a pinned session that ended while it is the focused one is unpinned in place", () => {
  const p = page();
  p.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  p.sessions([{ id: "a", name: "alpha", exited: true }]);
  p.run("drawerFollowFocus()");
  assert.deepEqual(p.run("({ s: drawerState.sessionId, p: drawerState.pinned })"), { s: "a", p: false });
});

test("a focused pane with no session leaves the dock on the last session it showed", () => {
  const p = page();
  p.st.focusSid = null;
  p.run("drawerFollowFocus()");
  assert.equal(p.run("drawerState.sessionId"), "a");
});

test("the dirty-buffer gate still holds a follow: a refused hold leaves the dock where it was", () => {
  const p = page({ drawerHoldOnFollow: () => true });
  p.st.focusSid = "b";
  p.run("drawerFollowFocus()");
  assert.equal(p.run("drawerState.sessionId"), "a");
});

test("the pin toggles, shows in the header, and unpinning follows focus at once", () => {
  const p = page();
  p.st.cells = 2;
  p.st.focusSid = "b"; // focus is on another session while the dock shows a
  p.run("toggleDrawerPin()");
  assert.equal(p.run("drawerState.pinned"), true);
  assert.equal(p.els["drawer-pin"].attrs["aria-pressed"], "true");
  assert.equal(p.els["drawer-hint"].textContent, "pinned");
  assert.equal(p.run("drawerState.sessionId"), "a", "pinning moves nothing");
  p.run("toggleDrawerPin()");
  assert.equal(p.run("drawerState.pinned"), false);
  assert.equal(p.run("drawerState.sessionId"), "b", "unpinned: the dock follows the focused pane");
  assert.equal(p.els["drawer-hint"].textContent, "follows the focused pane");
});

// The tree is held while pinned (drawerKeepsTree), so when the pin ends it has to be sent to the focused session: the header and
// the viewer move through drawerFilesApply, which does not re-root it.
test("unpinning re-roots the tree at the focused session, which the pin was holding back", () => {
  const p = page();
  p.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  p.st.focusSid = "b";
  p.run("syncFocusedTree()"); // focus moved to b while pinned to a: the tree stays
  assert.deepEqual(p.st.roots, [], "held by the pin");
  assert.equal(p.run("drawerState.sessionId"), "a");
  p.run("toggleDrawerPin()");
  assert.equal(p.run("drawerState.pinned"), false);
  assert.equal(p.run("drawerState.sessionId"), "b", "header and viewer follow");
  assert.deepEqual(p.st.roots, [["/work/b", "k:b"]], "and so does the tree");
});

test("a pinned session that ends: the poll re-roots the tree at the focused session; a live pin leaves everything alone", () => {
  const p = page();
  p.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  p.st.focusSid = "b";
  p.run("drawerPinCheck()"); // a is live
  assert.deepEqual(p.st.roots, []);
  assert.equal(p.run("drawerState.pinned"), true);
  p.sessions([{ id: "a", name: "alpha", exited: true }, { id: "b", name: "beta" }]);
  p.run("drawerPinCheck()");
  assert.deepEqual(p.run("({ s: drawerState.sessionId, p: drawerState.pinned })"), { s: "b", p: false });
  assert.deepEqual(p.st.roots, [["/work/b", "k:b"]]);
  // Gone from the list altogether is gone too.
  const g = page();
  g.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  g.st.focusSid = "b";
  g.sessions([{ id: "b", name: "beta" }]);
  g.run("drawerPinCheck()");
  assert.deepEqual(g.st.roots, [["/work/b", "k:b"]]);
  // Nothing pinned: nothing to check, whatever the list says.
  const q = page();
  q.st.focusSid = "b";
  q.sessions([{ id: "a", exited: true }]);
  q.run("drawerPinCheck()");
  assert.deepEqual(q.st.roots, []);
});

test("the Explorer button on the strip puts focus inside the column: a tree row, else the Go to file field, else Close", () => {
  const strip = (hasRow, gotoShown) => {
    const focused = [];
    const mk = (id, shown) => ({ id, getClientRects: () => (shown ? [1] : []), focus() { focused.push(id); } });
    const row = hasRow ? mk("row", true) : null;
    const els = { "drawer-tree": { querySelector: () => row }, "drawer-goto-in": mk("goto", gotoShown), "drawer-x": mk("x", true) };
    const ctx = vm.createContext({ $: (id) => els[id], dockTreeReveal() {}, dockExplorerChoose() {} });
    new vm.Script(fnSource("app.js", "dockStripOpen")).runInContext(ctx);
    ctx.dockStripOpen();
    return focused;
  };
  assert.deepEqual(strip(true, true), ["row"], "a loaded tree: its row");
  assert.deepEqual(strip(false, true), ["goto"], "the tree has not loaded: the field keeps keyboard users in the dock");
  assert.deepEqual(strip(false, false), ["x"], "a workspace the fs API refuses hides the field too: Close");
});

test("there is nothing to pin without a session or a dock", () => {
  const p = page();
  p.run('drawerState = { open: "files", sessionId: null, pinned: false }');
  p.run("toggleDrawerPin()");
  assert.equal(p.run("drawerState.pinned"), false);
  const q = page();
  q.run('drawerState = { open: null, sessionId: "a", pinned: false }');
  q.run("toggleDrawerPin()");
  assert.equal(q.run("drawerState.pinned"), false);
});

test("the header: one pane draws FILES alone; two or more add the chip, the hint and the pin", () => {
  const p = page();
  p.run("paintDrawerHead()");
  assert.equal(p.els["drawer-sess"].hidden, true);
  assert.equal(p.els["drawer-hint"].hidden, true);
  assert.equal(p.els["drawer-pin"].hidden, true);
  p.st.cells = 2;
  p.run("paintDrawerHead()");
  assert.equal(p.els["drawer-sess"].hidden, false);
  assert.equal(p.els["drawer-sess-name"].textContent, "alpha");
  assert.equal(p.els["drawer-sess-dot"].className, "dot working");
  assert.equal(p.els["drawer-hint"].hidden, false);
  assert.equal(p.els["drawer-pin"].hidden, false);
  assert.equal(p.els["drawer-pin"].disabled, false);
  p.run('drawerState = { open: "files", sessionId: null, pinned: false }');
  p.run("paintDrawerHead()");
  assert.equal(p.els["drawer-sess"].hidden, true, "no session, no chip");
  assert.equal(p.els["drawer-pin"].disabled, true);
});

test("a pin holds the tree too, so the explorer never names another session than the editor", () => {
  const live = (p) => p.run("drawerOwnsFileClicks = () => true; drawerHasUnsaved = () => false");
  const p = page();
  live(p);
  p.st.focusSid = "b";
  assert.equal(p.run("drawerKeepsTree()"), false, "unpinned and clean: the tree follows focus");
  p.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  assert.equal(p.run("drawerKeepsTree()"), true, "pinned to a live session: the tree stays");
  p.sessions([{ id: "a", name: "alpha", exited: true }, { id: "b", name: "beta" }]);
  assert.equal(p.run("drawerKeepsTree()"), false, "the pin is on a dead session: the dock is about to follow, and so does the tree");
  p.sessions([{ id: "a" }, { id: "b" }]);
  p.st.focusSid = "a";
  assert.equal(p.run("drawerKeepsTree()"), false, "focus is on the dock's own session");
  p.run('drawerState = { open: "files", sessionId: "a", pinned: false }; drawerHasUnsaved = () => true');
  p.st.focusSid = "b";
  assert.equal(p.run("drawerKeepsTree()"), true, "a dirty buffer still holds it, as before");
});

test("applyDrawer carries the pin only while the same session stays open", () => {
  const apply = (p, next) => p.run("applyDrawer(" + JSON.stringify(next) + ")");
  const pinned = () => ({ open: "files", sessionId: "a", pinned: true });
  const p = page();
  p.run("drawerState = " + JSON.stringify(pinned()));
  apply(p, { open: "files", sessionId: "a" }); // a header press for the same session
  assert.equal(p.run("drawerState.pinned"), true);
  apply(p, { open: "files", sessionId: "b" }); // an explicit open of another session
  assert.deepEqual(p.run("({ s: drawerState.sessionId, p: drawerState.pinned })"), { s: "b", p: false });
  const q = page();
  q.run("drawerState = " + JSON.stringify(pinned()));
  apply(q, { open: null, sessionId: "a" }); // closed
  assert.equal(q.run("drawerState.pinned"), false);
  assert.equal(q.run("drawerState.open"), null);
  apply(q, { open: "files", sessionId: "a" }); // reopened: a fresh dock
  assert.equal(q.run("drawerState.pinned"), false);
});

test("left and back: a jump to a session with no file open ends Full only while that one is shown", () => {
  const p = page();
  const max = () => p.els.drawer.dataset.max;
  const show = (sid, only) => { p.st.treeOnly = only; p.run('drawerState = { open: "files", sessionId: ' + JSON.stringify(sid) + ', pinned: false }; paintDrawerLayout(1190);'); };
  show("a", false);
  p.run("setDrawerMax(true); paintDrawerLayout(1190);");
  show("b", true);
  assert.equal(max(), undefined, "only the tree: there is nothing to show in full");
  show("b", false);
  assert.equal(max(), undefined, "a file opened there opens beside the terminal: Full was never asked for in it");
  show("a", false);
  assert.equal(max(), "1");
  show("a", true); // its last file closed
  show("a", false);
  assert.equal(max(), undefined, "that ends it");
  p.run("setDrawerMax(true); paintDrawerLayout(1190);");
  show("b", true);
  p.run("setDrawerMax(false);");
  show("a", false);
  assert.equal(max(), undefined, "a press on Exit full elsewhere stands");
  p.run("setDrawerMax(true); paintDrawerLayout(1190);");
  show("b", true);
  p.run('dockFullForget("b")');
  show("a", false);
  assert.equal(max(), "1", "another session's pane was pressed");
  show("b", true);
  p.run('dockFullForget("a")'); // Cell._press
  show("a", false);
  assert.equal(max(), undefined, "its pane was pressed: Full would cover it");
});

test("closing the dock ends Full mode and the explorer opened from the strip, and hides the dock", () => {
  const p = page();
  p.run("paintDrawerMax(true, false); dockTreeAsk = 'folded'");
  p.run('applyDrawer({ open: null, sessionId: "a" })');
  assert.equal(p.els.drawer.hidden, true);
  assert.equal(p.els.drawer.dataset.max, undefined);
  assert.equal(p.run("dockTreeAsk"), null);
});

test("a pin ends when the panes are down to one: it is not drawn then, so it could not be undone", () => {
  const p = page();
  p.st.cells = 2;
  p.els.drawer.dataset.multi = "1";
  p.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  p.run("dockMeasure = () => ({ avail: 1190, left: 300 }); var paintDrawerSize = () => {}");
  new vm.Script(fnSource("app.js", "positionDrawer")).runInContext(p.ctx); // the real one, over page()'s spy
  p.st.cells = 1;
  p.run("positionDrawer()");
  assert.equal(p.run("drawerState.pinned"), false);
  assert.equal(p.run("drawerState.sessionId"), "a", "the session it shows is unchanged");
  assert.equal(p.els["drawer-pin"].hidden, true);
  assert.equal(p.els["drawer-pin"].attrs["aria-pressed"], "false");
});

test("the Go to file list stays on screen: the field is at the window's right edge now, so the list slides left", () => {
  const go = (rect, innerWidth) => {
    const input = { getBoundingClientRect: () => rect };
    const list = { style: {} };
    const ctx = vm.createContext({ Math, window: { innerWidth }, drawerEl: (id) => (id === "drawer-goto-in" ? input : list) });
    new vm.Script(fnSource("filesdrawer.js", "drawerGoPosition")).runInContext(ctx);
    ctx.drawerGoPosition();
    return { ...list.style };
  };
  assert.deepEqual(go({ left: 1244, bottom: 70, width: 188 }, 1440), { left: "1092px", top: "72px", width: "340px" });
  assert.deepEqual(go({ left: 100, bottom: 70, width: 200 }, 1440), { left: "100px", top: "72px", width: "340px" }, "room beside the field: unchanged");
  assert.deepEqual(go({ left: 100, bottom: 70, width: 500 }, 1440), { left: "100px", top: "72px", width: "500px" }, "a wide field keeps its width");
  assert.equal(go({ left: 5, bottom: 70, width: 188 }, 390).width, "340px", "never wider than the window less its margins");
});

// --- phone ------------------------------------------------------------------------------------------------------

test("positionDrawer measures nothing and paints nothing on a phone or with the dock closed", () => {
  const run = (hidden, desktop) => {
    const p = page({ drawerDesktop: () => desktop });
    p.els.drawer.hidden = hidden;
    p.run("var measured = 0; dockMeasure = () => { measured++; return null; };");
    new vm.Script(fnSource("app.js", "positionDrawer")).runInContext(p.ctx); // the real one, over page()'s spy
    p.run("positionDrawer()");
    return p.run("measured");
  };
  assert.equal(run(true, true), 0, "closed");
  assert.equal(run(false, false), 0, "phone");
  assert.equal(run(false, true), 1, "open on desktop: it measures");
});

// --- would the dock force Full mode? (the boot reopen asks before it opens) --------------------------------------------

test("dockForcesFull answers what the first paint of an open dock would: fits beside the panes, or Full mode", () => {
  const p = page();
  const asks = (avail, cells) => { p.st.cells = cells; p.run("dockMeasure = () => ({ avail: " + avail + ", left: 0 })"); return p.run("dockForcesFull()"); };
  assert.equal(asks(1190, 1), false, "one pane, plenty of room");
  assert.equal(asks(1030, 2), false, "two panes at the founder's 1030: the explorer folds, nothing is covered");
  assert.equal(asks(983, 2), false, "the founder's own window, 1280 with the sidebar open: the explorer folds (box ruling R12)");
  assert.equal(asks(976, 2), false, "the floors just fit");
  assert.equal(asks(975, 2), true, "one pixel short: the same cliff the layout has (forced Full below 1273 px with the sidebar open, 297 px)");
  assert.equal(asks(800, 2), true);
  // The answer is the layout's own: what it says here is what paintDrawerLayout then draws.
  p.st.cells = 2;
  p.run("paintDrawerLayout(975)");
  assert.equal(p.els.drawer.dataset.forced, "1");
});

test("dockForcesFull: a grid that cannot be measured is a yes, and a stored dock width is honoured", () => {
  const p = page();
  p.run("dockMeasure = () => null");
  assert.equal(p.run("dockForcesFull()"), true, "not knowing is not a reason to cover the terminals");
  p.st.cells = 2;
  p.run("dockMeasure = () => ({ avail: 1030, left: 0 })");
  p.run("drawerSize = { width: 0.9, tree: 0.4 }");
  assert.equal(p.run("dockForcesFull()"), false, "a wide stored share is held to the terminal floors, not forced Full");
});

// --- Task 8b: Full mode's toggle, the strip's sync, applyDrawer's `after`, and Show terminal -----------------------------------

test("the Full toggle says what it does: Full, Exit full, and in forced Full mode Show terminal; each change syncs the agent strip", () => {
  const p = page();
  let syncs = 0;
  p.ctx.dockAgentSync = () => { syncs++; };
  const label = () => p.els["drawer-max-label"].textContent;
  p.run("paintDrawerMax(false, false)");
  assert.equal(label(), "Full");
  assert.equal(p.els["drawer-max"].title, "Expand the dock over the panes");
  p.run("paintDrawerMax(true, false)");
  assert.equal(label(), "Exit full");
  assert.equal(p.els.drawer.dataset.max, "1");
  assert.equal(p.els.drawer.dataset.forced, undefined);
  p.run("paintDrawerMax(true, true)");
  assert.equal(label(), "Show terminal", "forced Full mode has no pushed dock to go back to");
  assert.equal(p.els.drawer.dataset.forced, "1");
  assert.equal(p.els["drawer-max"].title, "Close the dock to see the terminal");
  assert.equal(syncs, 3, "the strip is told on every change");
  assert.equal(p.els["drawer-max"].attrs["aria-pressed"], undefined, "the label is the name: no pressed state next to it");
});

test("Show terminal: out of Full mode it puts the pushed dock back; in forced Full mode it closes the dock; the pane's terminal takes the keyboard", () => {
  const term = { id: "a", grabFocus() { this.grabbed = (this.grabbed || 0) + 1; } };
  const cell = { tabs: [term] };
  const focused = [];
  const mk = () => {
    const p = page({ terminalTabFor: (sid) => (sid === "a" ? term : null), setFocusedCell: (c) => focused.push(c), cellTerminal: () => term });
    p.ctx.__cell = cell;
    p.run("cells.push(__cell)"); // the page's `cells` is a const array: the test's pane goes into it
    p.run("dockRefit = () => {}");
    return p;
  };
  // Not in Full mode: not ours, so the key is left alone.
  const none = mk();
  assert.equal(none.run("dockShowTerminal()"), false);
  assert.equal(focused.length, 0);
  // Full mode (the toggle), not forced: back to the pushed dock, which stays open.
  const full = mk();
  full.run("paintDrawerMax(true, false)");
  assert.equal(full.run("dockShowTerminal()"), true);
  assert.equal(full.els.drawer.dataset.max, undefined, "Full mode is over");
  assert.equal(full.run("drawerState.open"), "files", "the dock stays, beside the panes");
  assert.deepEqual(focused, [cell], "the pane that shows the session is focused");
  assert.equal(term.grabbed, 1, "and its terminal takes the keyboard");
  // Forced Full mode: there is no pushed dock to go back to, so the dock closes.
  const forced = mk();
  forced.run("paintDrawerMax(true, true)");
  assert.equal(forced.run("dockShowTerminal()"), true);
  assert.equal(forced.run("drawerState.open"), null);
  assert.equal(forced.els.drawer.hidden, true);
  assert.equal(forced.els.drawer.dataset.max, undefined);
  assert.equal(term.grabbed, 2);
  // A hidden dock is not in Full mode, whatever the flag says.
  const hidden = mk();
  hidden.run("paintDrawerMax(true, false)");
  hidden.els.drawer.hidden = true;
  assert.equal(hidden.run("dockShowTerminal()"), false);
});

test("Show terminal with the session's terminal not on a pane (an ended or parked one) still leaves Full mode and throws nothing", () => {
  const p = page({ terminalTabFor: () => null, setFocusedCell: () => assert.fail("no pane to focus") });
  p.run("dockRefit = () => {}");
  p.run("paintDrawerMax(true, false)");
  assert.equal(p.run("dockShowTerminal()"), true);
  assert.equal(p.els.drawer.dataset.max, undefined);
});

test("applyDrawer runs `after` once, after the drawer is applied, and with the new state already in place", () => {
  const p = page();
  const seen = [];
  p.ctx.after = () => seen.push(p.run("drawerState.sessionId") + ":" + p.els.drawer.hidden);
  p.run('applyDrawer({ open: "files", sessionId: "b" }, { after })');
  assert.deepEqual(seen, ["b:false"]);
  p.run('applyDrawer({ open: "files", sessionId: "b" }, { explicitRoot: true })'); // no `after`: nothing to run, nothing breaks
  assert.equal(seen.length, 1);
});

test("a dirty buffer holds applyDrawer: `after` waits for Discard and never runs after Cancel", async () => {
  const run = async (answer) => {
    const p = page();
    const seen = [];
    p.ctx.after = () => seen.push(p.run("drawerState.sessionId"));
    p.ctx.asked = 0;
    p.run("drawerWouldDiscard = (prev, next) => next.sessionId === 'b' && !asked++ ; drawerConfirmLeave = async () => " + answer + "; drawerDiscard = () => {}");
    p.run('applyDrawer({ open: "files", sessionId: "b" }, { after })');
    assert.deepEqual(seen, [], "held: nothing yet, the dock still on a");
    assert.equal(p.run("drawerState.sessionId"), "a");
    await new Promise((r) => setImmediate(r));
    return seen;
  };
  assert.deepEqual(await run("true"), ["b"], "Discard: the dock moved, then the file");
  assert.deepEqual(await run("false"), [], "Cancel: the file is not opened in the session the dock was kept on");
});

test("openDrawer hands its opts through a page that has to close first, so `after` survives it", () => {
  const p = page();
  const calls = [];
  let again = null;
  p.ctx.closePageHolds = (fn) => { again = fn; return true; }; // a page asked: the caller stops until it is answered
  p.ctx.after = () => calls.push("after");
  p.run('openDrawer("files", "b", { after })');
  assert.deepEqual(calls, [], "held by the page");
  p.ctx.closePageHolds = () => false; // the user discarded the page: the retry goes on
  again();
  assert.deepEqual(calls, ["after"]);
  assert.equal(p.run("drawerState.sessionId"), "b");
});

test("Show terminal in forced Full mode with an edit open: the keyboard moves only once the dock really closed (Discard), never after Cancel", async () => {
  const run = async (answer) => {
    const term = { id: "a", grabFocus() { this.grabbed = (this.grabbed || 0) + 1; } };
    const focused = [];
    const p = page({ terminalTabFor: () => term, setFocusedCell: (c) => focused.push(c), cellTerminal: () => term });
    p.ctx.__cell = { tabs: [term] };
    p.run("cells.push(__cell)");
    p.run("dockRefit = () => {}");
    p.run("paintDrawerMax(true, true)");
    // A dirty tab holds the close behind its discard ask (applyDrawer's gate, as in the test above).
    p.run("drawerWouldDiscard = (prev, next) => !next.open; drawerConfirmLeave = async () => " + answer + "; drawerDiscard = () => {}");
    assert.equal(p.run("dockShowTerminal()"), true, "the press was ours either way");
    assert.deepEqual(focused, [], "held by the ask: nothing has moved yet");
    assert.equal(term.grabbed, undefined);
    await new Promise((r) => setImmediate(r));
    return { open: p.run("drawerState.open"), focused: focused.length, grabbed: term.grabbed || 0, forced: p.els.drawer.dataset.forced };
  };
  assert.deepEqual(await run("true"), { open: null, focused: 1, grabbed: 1, forced: undefined }, "Discard: the dock closed, then the terminal took the keyboard");
  const kept = await run("false");
  assert.equal(kept.open, "files", "Cancel: the forced dock stays up");
  assert.equal(kept.forced, "1");
  assert.equal(kept.focused, 0, "and its focus is not pulled out from behind it");
  assert.equal(kept.grabbed, 0);
});

// --- tree only (no file open) ---------------------------------------------------------------------------------------

test("no file open: the dock is only the tree, 248 px or the width the user gave it, and a file opens the editor beside it", () => {
  const p = page();
  p.st.treeOnly = true;
  p.run("paintDrawerLayout(1190)");
  assert.equal(p.els.drawer.dataset.only, "1");
  assert.deepEqual(dockProps(p), { dock: "248px", tree: "248px" });
  p.run("drawerSize = { width: 0.6, tree: 0.4, only: 300 }; paintDrawerLayout(1190)");
  assert.equal(p.els.drawer.props["--dock-w"], "300px", "its own width, not the one stored for the dock with a file");
  p.st.treeOnly = false;
  p.run("paintDrawerLayout(1190)");
  assert.equal(p.els.drawer.dataset.only, undefined);
  assert.equal(p.els.drawer.props["--dock-w"], "714px", "the width set for the dock with a file still applies");
});

test("tree only never opens in Full mode: a narrow window folds it, and closing the last file in Full mode ends Full", () => {
  const p = page();
  p.st.cells = 2;
  p.st.treeOnly = true;
  p.run("paintDrawerLayout(700)");
  assert.equal(p.els.drawer.dataset.max, undefined);
  assert.equal(p.els.drawer.dataset.folded, "1");
  assert.equal(p.els.drawer.props["--dock-w"], "36px");
  const q = page();
  q.run("paintDrawerMax(true, false); paintDrawerLayout(1190)");
  assert.equal(q.els.drawer.dataset.max, "1");
  q.st.treeOnly = true;
  q.run("paintDrawerLayout(1190)");
  assert.equal(q.els.drawer.dataset.max, undefined);
  assert.equal(q.els.drawer.props["--dock-w"], "248px");
});

test("the edge says its width in px while the dock is only the tree", () => {
  const p = page();
  p.els["drawer-edge"] = fake("drawer-edge");
  p.st.treeOnly = true;
  p.run("paintDrawerLayout(1190); paintDrawerSize()");
  const a = p.els["drawer-edge"].attrs;
  assert.deepEqual([a["aria-valuenow"], a["aria-valuemin"], a["aria-valuemax"], a["aria-valuetext"]], ["248", "200", "480", "248 pixels"]);
  p.st.treeOnly = false;
  p.run("paintDrawerLayout(1190); paintDrawerSize()");
  assert.equal(a["aria-valuemax"], "92");
  assert.equal(a["aria-valuetext"], "58%");
});

// --- put aside while a pane or half of one is maximized ----------------------------------------------------------------

test("drawerAside closes the dock without the unsaved ask and says what was open; drawerBack opens it again", () => {
  const asks = [];
  const p = page({ drawerWouldDiscard: () => true, drawerConfirmLeave: () => { asks.push(1); return Promise.resolve(false); } });
  p.run("var dockViewersSid = null; dockForcesFull = () => false; dockMeasure = () => ({ avail: 1190, left: 0 })");
  p.st.calls.length = 0;
  p.run('drawerState = { open: "files", sessionId: "a", pinned: true }');
  assert.deepEqual(JSON.parse(p.run("JSON.stringify(drawerAside())")), { sid: "a", pinned: true });
  assert.equal(p.run("drawerState.open"), null);
  assert.equal(p.els.drawer.hidden, true);
  assert.equal(asks.length, 0, "nothing is discarded, so nothing is asked");
  assert.equal(p.run("drawerAside()"), null, "closed: nothing to put aside");
  p.ctx.drawerWouldDiscard = () => false;
  p.st.focusSid = "b";
  p.run('drawerBack({ sid: "a", pinned: true })');
  assert.deepEqual(p.run("({ o: drawerState.open, s: drawerState.sessionId, p: drawerState.pinned })"), { o: "files", s: "a", p: true }, "a pinned dock comes back on its session");
});

test("drawerBack: an unpinned dock comes back on the focused pane; one with edits on its own session; none when it would cover the panes", () => {
  const mk = () => { const p = page({ drawerWouldDiscard: () => false }); p.run("var dockViewersSid = 'a'; dockForcesFull = () => false; dockMeasure = () => ({ avail: 1190, left: 0 }); applyDrawer({ open: null, sessionId: 'a' })"); p.st.focusSid = "b"; return p; };
  const p = mk();
  p.run('drawerBack({ sid: "a", pinned: false })');
  assert.equal(p.run("drawerState.sessionId"), "b");
  const q = mk();
  q.ctx.drawerHasUnsaved = () => true;
  q.run("drawerFollowFocus = () => {}");
  q.run('drawerBack({ sid: "a", pinned: false })');
  assert.equal(q.run("drawerState.sessionId"), "a", "the edits are on a: the usual follow then asks about them");
  const r = mk();
  r.run("dockForcesFull = () => true");
  r.run("drawerBack(true)");
  assert.equal(r.run("drawerState.open"), null);
  const s = mk();
  s.run("drawerBack(null)");
  assert.equal(s.run("drawerState.open"), null, "Files was not open");
  s.run("drawerBack(true)");
  assert.equal(s.run("drawerState.sessionId"), "b", "after a reload only 'it was open' is known");
});

test("Show terminal while the shell's half fills the pane shows both halves first: the terminal asked for is the agent's", () => {
  const order = [];
  const term = { id: "a", grabFocus: () => order.push("keys") };
  const p = page({ terminalTabFor: () => term, setFocusedCell() {}, cellTerminal: () => term });
  p.ctx.__cell = { tabs: [term] };
  p.run("cells.push(__cell); dockRefit = () => {}; paintDrawerMax(true, false)");
  p.st.half = "shell";
  p.ctx.maxEnd = () => { p.st.half = null; order.push("both"); };
  assert.equal(p.run("dockShowTerminal()"), true);
  assert.deepEqual(order, ["both", "keys"]);
});

test("drawerBack that cannot draw the dock now (a page is open, or the window is phone-wide) keeps it for when it can", () => {
  for (const why of ["page", "phone"]) {
    const kept = [];
    let blocked = true;
    const p = page({ drawerWouldDiscard: () => false, dockKeepOpen: () => kept.push(1), drawerDesktop: () => !(why === "phone" && blocked) });
    p.run("var dockViewersSid = null; drawerState = { open: null, sessionId: 'a', pinned: false }; var __measure = dockMeasure");
    if (why === "page") p.ctx.dockMeasure = () => (blocked ? null : { avail: 1190, left: 0 });
    else p.ctx.dockMeasure = () => ({ avail: 1190, left: 0 });
    p.run("drawerBack({ sid: 'a', pinned: false }); drawerBackLate()");
    assert.equal(p.run("drawerState.open"), null, why);
    assert.equal(kept.length > 0, true, "a reload meanwhile opens it too");
    blocked = false;
    p.st.maximized = true;
    p.run("drawerBackLate()");
    assert.equal(p.run("drawerState.open"), null, "not beside a maximized pane");
    assert.deepEqual(JSON.parse(p.run("JSON.stringify(drawerAside())")), { sid: "a", pinned: false }, "that one takes it over");
    p.st.maximized = false;
    p.run("drawerBack({ sid: 'a', pinned: false })");
    assert.equal(p.run("drawerState.open"), "files");
    p.run("applyDrawer({ open: null, sessionId: 'a' }); drawerBackLate()");
    assert.equal(p.run("drawerState.open"), null, "closed by hand: nothing is held any more");
  }
});

test("drawerBack held at phone width comes back however the window is widened: too narrow for the file keeps holding it", () => {
  const p = page({ drawerWouldDiscard: () => false, dockKeepOpen() {} });
  let avail = 441;
  p.ctx.dockMeasure = () => ({ avail, left: 0 });
  p.run("var dockViewersSid = null; drawerState = { open: null, sessionId: 'a', pinned: false }; drawerBack({ sid: 'a', pinned: false })");
  for (avail of [441, 700]) { p.run("drawerBackLate()"); assert.equal(p.run("drawerState.open"), null, avail + ": the terminals are not covered"); }
  avail = 1190;
  p.run("drawerBackLate()");
  assert.equal(p.run("drawerState.open"), "files");
});
