// A click on a nested shell's sidebar row shows the shell AND its parent session, every time, not only the first.
//
// Runs on insertpage.js's page: the REAL tabs.js (Cell, its tabs and dock, openTerminal, dockShellBesideParent), the real
// shelldock.js (placeShell, revealPlan) and the real revealShell cut out of app.js, which is what sessionRowAction calls for a
// nested row. The founder's sequence: view A, click B's shell, view another session, click a shell row again.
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

// Sessions a, b, c, d; b and d each have a shell nested under them (bsh, dsh). `cap` panes before opens stack as tabs:
// 1 is the one-pane layout, where every session after the first is a tab of the same pane.
function world(cap) {
  const p = page();
  p.sessions("a", "b", "c", "d", p.sess("bsh", { parent_id: "b" }), p.sess("dsh", { parent_id: "d" }));
  p.run("cap = " + cap + ";");
  p.run(fnSource("app.js", "revealShell"));
  // Every pane-tab activation, by session id: a click that need not bring a tab forward makes none.
  p.run("Cell.prototype.activate = (function (orig) { return function (t) { __activated.push(t && t.id); return orig.call(this, t); }; })(Cell.prototype.activate);");
  const activated = [];
  p.ctx.__activated = activated;
  const open = (id) => p.run("openTerminal(" + JSON.stringify(id) + ", " + JSON.stringify(id) + ")"); // a plain session row
  const reveal = (id) => p.run("revealShell(" + JSON.stringify(id) + ")"); // a nested shell row (sessionRowAction)
  // A shell-row click with no page in the way: the keyboard ends in that shell (focusedTerminal, what paste and insert reach).
  const clickShell = (id) => {
    reveal(id);
    const k = p.run("focusedTerminal()");
    assert.strictEqual(k && k.id, id, "the keyboard is in " + id + " after its row is clicked");
  };
  // What the focused pane shows: its tab (the main pane) and the docked shell under it.
  const shown = () => {
    const c = p.run("focusedCell"); // a top-level let of tabs.js: not on the context object
    const sh = c && c._shownShell();
    return { main: c && c.activeTab ? c.activeTab.id : null, shell: sh ? sh.id : null };
  };
  return { p, open, reveal, clickShell, shown, activated };
}

test("one pane: the first click on B's shell row shows B with its shell", () => {
  const w = world(1);
  w.open("a");
  w.clickShell("bsh");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
});

test("one pane: after viewing another session, clicking B's shell row again shows B, not that session", () => {
  const w = world(1);
  w.open("a");
  w.clickShell("bsh");
  w.open("c");
  assert.deepStrictEqual(w.shown().main, "c");
  w.clickShell("bsh");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" }, "the shell's parent comes to the front with it");
  w.open("a");
  w.clickShell("bsh");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" }, "and again from A");
});

test("one pane: a second shell row (D's) after B's shows D; clicking it again from another session still shows D", () => {
  const w = world(1);
  w.open("a");
  w.clickShell("bsh");
  w.open("c");
  w.clickShell("dsh");
  assert.deepStrictEqual(w.shown(), { main: "d", shell: "dsh" }, "first click on D's shell");
  w.open("a");
  w.clickShell("dsh");
  assert.deepStrictEqual(w.shown(), { main: "d", shell: "dsh" }, "second click on D's shell");
  w.clickShell("bsh");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" }, "then B's shell, docked in the same pane");
});

test("one pane: a shell whose dock view was closed docks again beside its parent and shows that parent", () => {
  const w = world(1);
  w.open("a");
  w.clickShell("bsh");
  w.p.run("focusedCell").removeShell("bsh"); // the dock's × : the view closes, the session keeps running
  w.open("a");
  assert.deepStrictEqual(w.shown(), { main: "a", shell: null });
  w.clickShell("bsh");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
});

test("four panes: B's shell row focuses B's own pane, the first time and after viewing others", () => {
  const w = world(4);
  w.open("a");
  w.clickShell("bsh");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
  w.open("c");
  assert.strictEqual(w.shown().main, "c");
  w.clickShell("bsh");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
  assert.strictEqual(w.p.run("cells.length"), 3, "no pane is opened twice");
});

test("one pane: with the parent already in front, a shell row activates no tab", () => {
  const w = world(1);
  w.open("a");
  w.clickShell("bsh");
  w.activated.length = 0;
  w.clickShell("bsh"); // docked, B in front: "open"
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
  assert.deepStrictEqual(w.activated, [], "B is not brought forward again");
  w.p.run("focusedCell").removeShell("bsh");
  w.activated.length = 0;
  w.clickShell("bsh"); // not docked, B in front: "dock"
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
  assert.deepStrictEqual(w.activated, [], "nor when the shell docks again");
});

// A page with unsaved changes (the profile page) asks once before the panes come back. Its hook stands in for askDialog,
// busy guard included: a second ask while the first is open comes back as Keep editing (shell.js askDialog).
function dirtyPage(w) {
  const asks = { n: 0, discard: null };
  let open = false;
  w.p.ctx.__hook = () => {
    asks.n++;
    if (open) return Promise.resolve(false);
    open = true;
    return new Promise((res) => { asks.discard = () => { open = false; res(true); }; });
  };
  w.p.ctx.__dlg = new w.p.DNode("dialog");
  w.p.ctx.__dlg.id = "settings-modal";
  w.p.ctx.__mark = new w.p.DNode("span");
  w.p.run("pageNow = { dlg: __dlg, mark: __mark }; pageLeaveHook = __hook;");
  return asks;
}
const tick = () => new Promise((r) => setTimeout(r, 0));

test("one pane, a page with unsaved changes: one ask, then Discard shows B with the keyboard in its shell", async () => {
  const w = world(1);
  w.open("a");
  w.clickShell("bsh");
  w.open("c");
  const asks = dirtyPage(w);
  w.reveal("bsh");
  assert.strictEqual(asks.n, 1, "asked once");
  // C in front draws no dock: B's shell is B's (#431), never drawn under C.
  assert.deepStrictEqual(w.shown(), { main: "c", shell: null }, "nothing moves behind the question");
  asks.discard();
  await tick();
  assert.strictEqual(w.p.run("pageNow"), null, "the page is shut");
  assert.strictEqual(asks.n, 1, "the shown panes ask nothing more");
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
  assert.strictEqual(w.p.run("focusedTerminal()").id, "bsh", "the keyboard is in the shell, not the parent");
});

test("a page with unsaved changes, parent not open yet: one ask, then Discard opens B with its shell", async () => {
  const w = world(1);
  w.open("a");
  const asks = dirtyPage(w);
  w.reveal("bsh");
  assert.strictEqual(asks.n, 1, "asked once");
  asks.discard();
  await tick();
  assert.strictEqual(asks.n, 1);
  assert.deepStrictEqual(w.shown(), { main: "b", shell: "bsh" });
  assert.strictEqual(w.p.run("focusedTerminal()").id, "bsh");
});
