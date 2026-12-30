// #431: the shell dock belongs to its parent session, not to the pane. Runs on insertpage.js's page: the REAL tabs.js (Cell,
// its tabs and docks, openTerminal, moveToOwnPane, applyCap, the layout save and restore), the real layout.js and
// shelldock.js, and revealShell, spawnShellIn and spawnShellRun cut out of app.js. A reload is a second page booted on the
// same localStorage, as app.js's restoreBoot boots one; "two pages" are two pages on one localStorage.
//
// Each test is a row of the issue's table (measured at b207ce29) or an acceptance criterion: what the user did, then what
// the pane must show (its front tab, the docked shell on screen, the dock's side and size).
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { page } = require("./insertpage.js");

const STATIC = path.join(__dirname, "..", "static");
function fnSource(file, name) {
  const text = fs.readFileSync(path.join(STATIC, file), "utf8");
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(text);
  assert.ok(m, name + " is a top-level function of " + file);
  return text.slice(m.index, text.indexOf("\n}\n", m.index) + 2);
}

// One browser's localStorage, shared by every page booted on it.
function storage() {
  const m = new Map();
  return { m, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
}

// Sessions a and b; a has shells as1, as2, as3; b has bs1. `over` changes rows by id (an ended parent, say); null drops one.
function rows(over) {
  const base = { a: {}, b: {}, as1: { parent_id: "a" }, as2: { parent_id: "a" }, as3: { parent_id: "a" }, bs1: { parent_id: "b" } };
  for (const [id, o] of Object.entries(over || {})) base[id] = o === null ? null : Object.assign({}, base[id], o);
  return Object.entries(base).filter(([, o]) => o).map(([id, o]) => Object.assign({ id, name: id, activity: "idle", need: "" }, o));
}
const A = ["as1", "as2", "as3"]; // a's shells, in list order: opening a docks them all

// boot: a page loaded on `ls`, booted as restoreBoot does once the session list is in: the dock states first, then the grid.
function boot(ls, opts) {
  opts = opts || {};
  const timers = [];
  const p = page({ localStorage: ls, setTimeout: (fn) => { timers.push(fn); return timers.length; }, clearTimeout() {} }, { before: ["layout.js"] });
  p.ctx.lastSessions = rows(opts.over);
  p.run("cap = " + (opts.cap || 1) + ";");
  if (opts.width) p.width(opts.width);
  p.run(fnSource("app.js", "revealShell"));
  p.run("shellDocksRestore(lastSessions); restoreLayout(lastSessions);");
  const run = (code) => p.run(code);
  const q = JSON.stringify;
  const w = {
    p, run,
    open: (id, o) => run("openTerminal(" + q(id) + ", " + q(id) + (o ? ", " + q(o) : "") + ")"), // a session row
    reveal: (id) => run("revealShell(" + q(id) + ")"), // a shell's sidebar row
    cell: () => run("focusedCell"),
    cells: () => run("cells.length"),
    tab: (id) => run("terminalTabFor(" + q(id) + ")"),
    // What the focused pane shows: its front tab, the shell drawn under it, and that dock's side, size and shells.
    shown: (c) => {
      c = c || w.cell();
      const sh = c._shownShell();
      const d = c.dock;
      return JSON.parse(JSON.stringify({ main: c.activeTab ? c.activeTab.id : null, shell: sh ? sh.id : null, side: d ? d.placement : null, ratio: d ? d.ratio : null, ids: d ? d.ids : [] }));
    },
    // pagehide: the debounced writes go out now.
    flush: () => run("saveLayoutNow(); shellDocksSaveNow();"),
    // The window crosses the phone breakpoint, as app.js's matchMedia listener sees it.
    phone: () => { p.width(390); },
    desktop: () => { p.width(1280); run("dockAllLinkedShells(lastSessions)"); },
  };
  return w;
}

// ---- AC 1, table row 1: a dock is drawn only under its parent ----

test("one pane: A's dock (Right) is not drawn under B; B's first shell is B's own dock, Below; A in front again shows A's", () => {
  const w = boot(storage(), { over: { bs1: null } }); // B has no shell yet
  w.open("a"); // opening the parent docks its running shells
  w.cell().setDockPlacement("right");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.4, ids: A });
  w.open("b"); // the one-pane layout: B is a tab of the same pane
  assert.deepStrictEqual(w.shown(), { main: "b", shell: null, side: null, ratio: null, ids: [] }, "A's shells are never drawn under B");
  assert.ok(!/dock-(below|right)/.test(w.cell().body.className), "no dock half in B's body");
  assert.strictEqual(w.tab("as1").disposed, false, "A's shells stay attached behind A, like a background tab");
  assert.strictEqual(w.run("focusedTerminal()").id, "b", "the keyboard is B's");
  w.run('lastSessions = lastSessions.concat([{ id: "bs1", name: "bs1", parent_id: "b", activity: "idle", need: "" }])');
  w.reveal("bs1"); // B's new shell (+ Shell docks through the same dockShellBesideParent)
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bs1", side: "below", ratio: 0.4, ids: ["bs1"] }, "only B's shell, and B's own side");
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.4, ids: A });
});

test("one pane: A's shell row while B is in front brings A forward with its own dock and the keyboard in that shell", () => {
  const w = boot(storage());
  w.open("a");
  w.cell().setDockPlacement("right");
  w.open("b");
  w.reveal("as2");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as2", side: "right", ratio: 0.4, ids: A });
  assert.strictEqual(w.run("focusedTerminal()").id, "as2");
});

// ---- AC 2: side, size, active shell and Hide are the session's, through every everyday path ----

test("reload: side, size and active shell come back for the session", () => {
  const ls = storage();
  const w = boot(ls);
  w.open("a"); // opening the parent docks its running shells: as1, as2, as3
  w.cell().setDockPlacement("right");
  w.cell().setDockRatio(0.6);
  w.cell().activateShell("as2");
  w.flush();
  const w2 = boot(ls);
  assert.deepStrictEqual(w2.shown(), { main: "a", shell: "as2", side: "right", ratio: 0.6, ids: A });
});

test("Hide is kept through a reload; a shell row shows the dock again", () => {
  const ls = storage();
  const w = boot(ls);
  w.open("a");
  w.cell().setDockPlacement("right");
  w.cell().hideDock();
  w.flush();
  const w2 = boot(ls);
  assert.deepStrictEqual(w2.shown(), { main: "a", shell: null, side: "right", ratio: 0.4, ids: A }, "still hidden");
  assert.strictEqual(w2.tab("as1").disposed, false, "hidden, the shells are still attached");
  w2.reveal("as3");
  assert.deepStrictEqual(w2.shown(), { main: "a", shell: "as3", side: "right", ratio: 0.4, ids: A });
});

test("switching sessions inside one pane keeps each session's own side and size", () => {
  const w = boot(storage());
  w.open("a");
  w.cell().setDockPlacement("right");
  w.cell().setDockRatio(0.7);
  w.open("b");
  w.cell().setDockRatio(0.25); // B's own dock (bs1)
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bs1", side: "below", ratio: 0.25, ids: ["bs1"] });
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.7, ids: A });
  w.open("b");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bs1", side: "below", ratio: 0.25, ids: ["bs1"] });
});

test("a layout change (4 -> 1 -> 4) keeps each session's dock, sockets intact", () => {
  const w = boot(storage(), { cap: 4 });
  w.open("a");
  w.cell().setDockPlacement("right");
  const as1 = w.tab("as1");
  w.open("b");
  assert.strictEqual(w.cells(), 2);
  w.run("applyCap(1)");
  assert.strictEqual(w.cells(), 1);
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.4, ids: A });
  assert.strictEqual(w.tab("as1"), as1, "the same tab: folded with its pane, never re-attached");
  assert.strictEqual(as1.disposed, false);
  w.run("applyCap(4)");
  w.open("b");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bs1", side: "below", ratio: 0.4, ids: ["bs1"] });
});

test("moving a parent to a pane of its own carries its dock; the pane it left keeps none of it", () => {
  const w = boot(storage(), { cap: 1 });
  w.open("a");
  w.cell().setDockPlacement("right");
  w.open("b");
  const left = w.cell();
  w.run("applyCap(4)");
  w.open("a", { newPane: true });
  assert.strictEqual(w.cells(), 2);
  assert.notStrictEqual(w.cell(), left);
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.4, ids: A });
  assert.deepStrictEqual(w.shown(left), { main: "b", shell: "bs1", side: "below", ratio: 0.4, ids: ["bs1"] });
});

// ---- AC 3, table row 3: closing and reopening the parent ----

test("closing the parent's tab closes its shells' views; opening it again docks them all, with side, size and active shell", () => {
  const w = boot(storage());
  w.open("a");
  w.cell().setDockPlacement("right");
  w.cell().setDockRatio(0.6);
  w.cell().activateShell("as2");
  const before = w.tab("as2");
  w.open("b");
  const c = w.cell();
  c.closeTab(c.tabs.find((t) => t.id === "a"));
  assert.strictEqual(before.disposed, true, "the view closed (the shell keeps running)");
  assert.strictEqual(w.tab("as2"), null);
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as2", side: "right", ratio: 0.6, ids: A });
});

test("closing the parent's pane, then opening the parent: the same dock comes back", () => {
  const w = boot(storage(), { cap: 4 });
  w.open("b");
  w.open("a");
  w.cell().setDockPlacement("right");
  w.run("removeCell(focusedCell)");
  assert.strictEqual(w.tab("as1"), null);
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.4, ids: A });
});

test("a shell closed from the dock stays closed when the parent opens again, until its row opens it", () => {
  const ls = storage();
  const w = boot(ls);
  w.open("a");
  w.run('closeTabEverywhere(terminalTabFor("as2"))'); // the shell bar's Close (an ended or taken-over shell)
  assert.deepStrictEqual(w.shown().ids, ["as1", "as3"]);
  w.cell().closeTab(w.cell().tabs.find((t) => t.id === "a"));
  w.open("a");
  assert.deepStrictEqual(w.shown().ids, ["as1", "as3"], "not docked again behind the user's back");
  w.flush();
  const w2 = boot(ls);
  assert.deepStrictEqual(w2.shown().ids, ["as1", "as3"], "nor after a reload");
  w2.reveal("as2");
  assert.deepStrictEqual(w2.shown(), { main: "a", shell: "as2", side: "below", ratio: 0.4, ids: ["as1", "as3", "as2"] });
  w2.flush();
  assert.deepStrictEqual(boot(ls).shown().ids, ["as1", "as3", "as2"]);
});

test("a shell open in a pane of its own stays there when its parent opens", () => {
  const w = boot(storage(), { cap: 4 });
  w.open("as1"); // its own pane, opened before the parent ("+ Shell in own pane", or a row with no parent open)
  const own = w.cell();
  w.open("a");
  assert.deepStrictEqual(w.shown().ids, ["as2", "as3"]);
  assert.deepStrictEqual(w.shown(own), { main: "as1", shell: null, side: null, ratio: null, ids: [] });
});

test("a kept shell opened in a pane of its own (Open in new pane) stays there when its parent opens again (review #1)", () => {
  const w = boot(storage(), { cap: 4 });
  w.open("a"); // docks as1..as3: all three are kept
  const c = w.cell();
  c.closeTab(c.tabs.find((t) => t.id === "a"));
  w.open("as1", { newPane: true });
  const own = w.cell();
  w.open("a");
  assert.deepStrictEqual(w.shown().ids, ["as2", "as3"]);
  assert.ok(w.run("cells").includes(own), "its pane is still there");
  assert.deepStrictEqual(w.shown(own).main, "as1");
  w.desktop(); // nor does a desktop-width pass take it
  assert.deepStrictEqual(w.shown(own).main, "as1");
});

test("dockShell and activateShell refuse a parent that is not a tab of the pane: nothing attached where it is never drawn", () => {
  const w = boot(storage(), { over: { bs1: null } });
  w.open("a");
  const c = w.cell();
  assert.strictEqual(c.dockShell("bs1x", "bs1x", "b"), null, "b is not a tab here");
  assert.strictEqual(w.tab("bs1x"), null);
  c._adoptShell(w.p.term("stray"), "b"); // a stray docked tab whose parent is elsewhere
  assert.strictEqual(c.activateShell("stray"), false);
  assert.strictEqual(w.run("focusedTerminal()").id, "a", "the keyboard stays with the session on screen");
});

test("a running shell something else is showing (attached) and this browser never docked is not taken over; its row docks it", () => {
  const w = boot(storage(), { over: { as3: { attached: true } } });
  w.open("a");
  assert.deepStrictEqual(w.shown().ids, ["as1", "as2"], "as3 stays with the page or phone that shows it");
  assert.strictEqual(w.tab("as3"), null);
  w.reveal("as3"); // the user asks for it here: docked, and kept from now on
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as3", side: "below", ratio: 0.4, ids: A });
});

test("dockShellBesideParent says false when the pane cannot take the shell, so its caller's fallback runs", () => {
  const w = boot(storage(), { over: { bs1: null } });
  w.open("a");
  w.run("placeShell = () => ({ action: 'dock', cellIndex: 0 });"); // a pane that does not hold the parent
  assert.strictEqual(w.run('dockShellBesideParent({ id: "zz", name: "zz", parent_id: "b" })'), false);
  assert.strictEqual(w.tab("zz"), null);
});

test("the dock's Own pane takes the shell out of the session's dock; reopening the parent leaves it in its pane", () => {
  const w = boot(storage(), { cap: 4 });
  w.open("a");
  w.cell().activateShell("as2");
  w.run('moveToOwnPane(focusedCell, focusedCell.dockTabFor("as2"))');
  assert.strictEqual(w.cells(), 2);
  assert.strictEqual(w.cell().activeTab.id, "as2");
  w.open("a");
  assert.deepStrictEqual(w.shown().ids, ["as1", "as3"]);
});

// ---- AC 4, table row 2: the shortcut and the palette never change an existing side ----

function spawner(w) {
  w.run("var shellSpawning = new WeakSet(); var ACTION_SLOW_TIMEOUT_MS = 1; var keysSeq = 0;");
  for (const n of ["spawnShellIn", "spawnShellRun", "keysHeld", "keysBack"]) w.run(fnSource("app.js", n));
  w.run(`
    currentShellProfile = async () => "bash";
    resolveCellNeighbour = async (c) => ({ id: cellTerminal(c).id });
    shellSpawnPlan = () => ({ mode: "spawn" });
    pendingToast = () => () => {};
    var __n = 0;
    api = async (url) => {
      const parent = decodeURIComponent(url.split("/")[3]);
      const s = { id: parent + "-new" + (++__n), name: "shell", parent_id: parent, activity: "idle", need: "" };
      lastSessions = lastSessions.concat([s]);
      return s;
    };
  `);
  return (placement) => w.run("spawnShellIn(focusedCell, " + JSON.stringify(placement) + ")");
}

test("Ctrl+Shift+backtick (\"dock\") with a Right dock adds the shell to the right; a session with nothing kept gets Below", async () => {
  const w = boot(storage());
  const spawn = spawner(w);
  w.open("a");
  w.cell().setDockPlacement("right");
  await spawn("dock");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "a-new1", side: "right", ratio: 0.4, ids: ["as1", "as2", "as3", "a-new1"] });
  w.run("lastSessions = lastSessions.filter((s) => s.id !== 'bs1')"); // B has no shell and nothing kept
  w.open("b");
  await spawn("dock");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "b-new2", side: "below", ratio: 0.4, ids: ["b-new2"] });
});

test("spawnShellIn with no side named (the phone's +sh, any caller) docks at the kept side", async () => {
  const w = boot(storage());
  spawner(w);
  w.open("a");
  w.cell().setDockPlacement("right");
  await w.run("spawnShellIn(focusedCell)");
  assert.strictEqual(w.shown().side, "right");
});

test("app.js wiring: boot reads the dock states before the grid; a widened window docks again; a restart keeps the state", () => {
  const app = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const at = app.indexOf("(async function restoreBoot(");
  const boot2 = app.slice(at, app.indexOf("\n})();\n", at));
  assert.ok(boot2.indexOf("shellDocksRestore(sessions)") > 0 && boot2.indexOf("shellDocksRestore(sessions)") < boot2.indexOf("restoreLayout(sessions)"),
    "the states are read before the grid that docks them");
  const listener = app.slice(app.indexOf("window.matchMedia(mobileMediaQuery()).addEventListener"), app.indexOf("\n});\n", app.indexOf("window.matchMedia(mobileMediaQuery()).addEventListener")));
  assert.ok(listener.indexOf("dockAllLinkedShells(lastSessions)") > 0, "the breakpoint crossing docks again");
  assert.ok(listener.indexOf("dockAllLinkedShells(") < listener.indexOf("renderGrid()"), "before the grid is laid out");
  const restart = fnSource("app.js", "restartSessionRun");
  assert.ok(restart.indexOf("seatTook(ns)") > 0 && restart.indexOf("seatTook(ns)") < restart.lastIndexOf("refreshSessions()") && !restart.includes("closeTerminal"),
    "what is kept moves to the new id at once, and no tab closes (sessiontook.test.js)");
});

test("\"+ Shell right\" still sets the side it names", async () => {
  const w = boot(storage());
  const spawn = spawner(w);
  w.open("a");
  await spawn("right");
  assert.strictEqual(w.shown().side, "right");
});

test("the Ctrl+Shift+backtick handler, the palette's + Shell below, the dock's + and the header's + Shell ask for \"dock\"", () => {
  const app = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const at = app.indexOf('bindShortcut("shell.below"');
  assert.ok(at > 0);
  const handler = app.slice(app.indexOf("(e) =>", at), app.indexOf("\n});\n", at) + 2);
  const asked = [];
  const fn = new Function("cellVisible", "focusedCell", "spawnShellIn", "return " + handler);
  assert.strictEqual(fn(() => true, { id: "cell" }, (c, pl) => asked.push(pl))({ repeat: false }), true);
  assert.deepStrictEqual(asked, ["dock"]);
  const { paletteShellSpawn } = require("../static/palette.js");
  const got = [];
  for (const c of paletteShellSpawn(false, true, (pl) => got.push(pl))) c.run();
  assert.deepStrictEqual(got, ["dock", "right", "own"], "+ Shell below, + Shell right, + Shell in own pane");
  const tabs = fs.readFileSync(path.join(STATIC, "tabs.js"), "utf8");
  assert.ok(!/spawnShellIn\(this, this\.dock \?/.test(tabs), "no + reads the pane's dock to pick a side");
  assert.strictEqual((tabs.match(/spawnShellIn\(this, "dock"/g) || []).length, 2, "the dock's + and the header's + Shell");
});

// ---- AC 5, table row 4: the phone ----

test("phone width: a docked shell opens as a tab; back at desktop width it is docked again where it was, socket intact", () => {
  const w = boot(storage());
  w.open("a");
  w.cell().setDockPlacement("right");
  const as2 = w.tab("as2");
  w.phone();
  w.open("as2"); // its row on the phone: a tab, as before docks existed
  assert.ok(w.cell().tabs.includes(as2), "a pane tab on the phone");
  w.desktop();
  assert.ok(!w.cell().tabs.includes(as2), "not a pane tab any more");
  w.open("a");
  w.cell().activateShell("as2");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as2", side: "right", ratio: 0.4, ids: A });
  assert.strictEqual(w.tab("as2"), as2);
  assert.strictEqual(as2.disposed, false);
});

test("phone width, tap the docked shell, then a reload at desktop width: docked again, never a plain tab", () => {
  const ls = storage();
  const w = boot(ls);
  w.open("a");
  w.cell().setDockPlacement("right");
  w.phone();
  w.open("as1");
  w.flush(); // the layout now holds as1 as a pane tab
  const w2 = boot(ls);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(w2.cell().tabs.map((t) => t.id))), ["a"]);
  assert.deepStrictEqual(w2.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.4, ids: A });
});

test("phone width: a shell of an open parent opened as a new tab is docked when the window widens", () => {
  const w = boot(storage(), { width: 390 });
  w.open("a");
  assert.deepStrictEqual(w.shown().ids, [], "the phone attaches no dock");
  w.open("as3");
  w.desktop();
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as3", side: "below", ratio: 0.4, ids: ["as3", "as1", "as2"] });
});

test("phone width: opening a kept shell as a new tab changes nothing kept, the active shell included (Playwright O1)", () => {
  const w = boot(storage());
  w.open("a");
  w.cell().activateShell("as3"); // as3 is the session's active shell
  const c = w.cell();
  c.closeTab(c.tabs.find((t) => t.id === "a")); // the shells' views close; the state stays
  w.phone();
  w.open("a");
  w.open("as2"); // a new tab on the phone
  w.desktop();
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as3", side: "below", ratio: 0.4, ids: A },
    "back at desktop width the dock is as it was: as3 in front, as2 docked again");
});

// ---- AC 6, table row 5: an ended parent ----

test("the parent ended, reload: its shells are never docked under the pane's other session", () => {
  const ls = storage();
  const w = boot(ls, { over: { bs1: null } });
  w.open("a");
  w.reveal("as1"); // the issue's repro: A's shell docked Right, B a tab of the same pane
  w.cell().setDockPlacement("right");
  w.open("b");
  w.flush();
  const w2 = boot(ls, { over: { a: { exited: true }, bs1: null } });
  assert.deepStrictEqual(w2.shown(), { main: "b", shell: null, side: null, ratio: null, ids: [] });
  assert.strictEqual(w2.tab("as1"), null);
});

// ---- AC 7: a snapshot written before #431 still loads ----

const oldSnapshot = (dock) => JSON.stringify({ v: 1, cap: 1, focused: 0, maximized: null, cells: [{ tabs: [{ id: "a" }, { id: "b" }], active: 1, dock }] });

test("an old snapshot's pane dock goes to the parent of each shell it held, with its side, size and active shell", () => {
  const ls = storage();
  ls.setItem("agent-box:layout", oldSnapshot({ placement: "right", ids: ["as1", "bs1"], active: "bs1", ratio: 0.6 }));
  const w = boot(ls);
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bs1", side: "right", ratio: 0.6, ids: ["bs1"] });
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.6, ids: A });
  w.flush();
  assert.ok(!("dock" in JSON.parse(ls.getItem("agent-box:layout")).cells[0]), "the next snapshot holds no dock");
  assert.strictEqual(JSON.parse(ls.getItem("agent-box:shellDocks")).s.a.placement, "right");
});

test("an old snapshot whose dock hangs off a session that ended: nothing is docked under the other one", () => {
  const ls = storage();
  ls.setItem("agent-box:layout", oldSnapshot({ placement: "right", ids: ["as1"], active: "as1", ratio: 0.6 }));
  const w = boot(ls, { over: { a: { exited: true }, bs1: { exited: true } } });
  assert.deepStrictEqual(w.shown(), { main: "b", shell: null, side: null, ratio: null, ids: [] });
  assert.strictEqual(w.tab("as1"), null);
});

// ---- AC 8: two pages on one origin ----

test("two pages: one page saving does not undo the other page's dock settings for a different session", () => {
  const ls = storage();
  const x = boot(ls);
  const y = boot(ls);
  x.open("a");
  x.cell().setDockPlacement("right");
  x.flush();
  y.open("b");
  y.cell().setDockRatio(0.7);
  y.flush(); // y booted before x's write: its own copy knows nothing of a
  const z = boot(ls);
  z.open("a");
  assert.deepStrictEqual(z.shown(), { main: "a", shell: "as1", side: "right", ratio: 0.4, ids: A });
  z.open("b");
  assert.deepStrictEqual(z.shown(), { main: "b", shell: "bs1", side: "below", ratio: 0.7, ids: ["bs1"] });
});

test("boot drops the state of a session that is gone; a page with storage turned off still docks", () => {
  const ls = storage();
  ls.setItem("agent-box:shellDocks", JSON.stringify({ v: 1, s: { gone: { placement: "right" }, a: { placement: "right" } } }));
  const w = boot(ls);
  w.flush();
  assert.deepStrictEqual(Object.keys(JSON.parse(ls.getItem("agent-box:shellDocks")).s), ["a"]);
  const off = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); }, removeItem() {} };
  const w2 = boot(off);
  w2.open("a");
  assert.deepStrictEqual(w2.shown().ids, A);
  assert.doesNotThrow(() => w2.flush());
});
