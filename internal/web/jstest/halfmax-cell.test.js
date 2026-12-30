"use strict";
// A maximized half of a pane (UI slice A): the agent, or the shell docked with it, takes all the room and a strip stands in for
// the other. Runs on insertpage.js's page: the REAL tabs.js, layout.js, shelldock.js, halfmax.js, deskshell.js, attention.js,
// insertdecision.js, and the real Files dock beside them (filespage.js). Stood in: the terminals, the editor, and the header and
// dock-bar markup.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { page } = require("./insertpage.js");
const { addFiles, fnSource } = require("./filespage.js");
const src = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

function storage() {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
}
// What the strips read, in the page's own order; layout.js last, as tabs.js reads the stored layout while it loads.
const BEFORE = ["attention.js", "activity.js", "tier.js", "sessionrow.js", "claudemark.js", "shortcuts.js", "deskshell.js", "layout.js"];
const ROWS = () => [
  { id: "a", name: "alpha", activity: "working", need: "", claude: true, seat: "a@1" },
  { id: "b", name: "beta", activity: "working", need: "", claude: true, seat: "b@1" },
  { id: "as1", name: "as1", parent_id: "a", activity: "idle", need: "" },
];
const BS1 = { id: "bs1", name: "bs1", parent_id: "b", activity: "idle", need: "" };

// boot: a page on `ls`, restored as restoreBoot does. Session a has one shell, as1, which docks with it.
function boot(ls, opts) {
  const o = opts || {};
  const p = page({ localStorage: ls || storage(), setTimeout: () => 1, clearTimeout() {} }, { before: BEFORE });
  const files = addFiles(p, { width: o.width });
  // As the real TerminalTab: shown means fitted and given the keyboard. Counted, so a hidden half that is refitted is seen.
  p.run("TerminalTab.prototype.fit = function () { this.fits = (this.fits || 0) + 1; };"
    + "TerminalTab.prototype.onShow = function () { this.fit(); this.grabFocus(); };");
  if (o.dockStore) p.ctx.drawerStorage = () => ls;
  p.ctx.lastSessions = ROWS().concat(o.rows || []);
  p.run("cap = " + (o.cap || 4) + "; shellDocksRestore(lastSessions); dockRestore(lastSessions); restoreLayout(lastSessions);");
  if (o.files) files.open = true;
  const q = JSON.stringify;
  const w = {
    p, files, run: p.run,
    open: (id, x) => p.run("openTerminal(" + q(id) + ", " + q(id) + (x ? ", " + q(x) : "") + ")"),
    cell: () => p.run("focusedCell"),
    tab: (id) => p.run("terminalTabFor(" + q(id) + ")"),
    toggle: (half, c) => { p.ctx.__c = c || w.cell(); p.run("toggleHalf(__c, " + q(half) + ")"); },
    toggleMax: (c) => { p.ctx.__c = c || w.cell(); p.run("toggleMax(__c)"); },
    half: (c) => { p.ctx.__c = c || w.cell(); return p.run("halfOf(__c)"); },
    maxed: () => p.run("maximized"),
    strip: (c) => { const n = (c || w.cell())._halfEl; return n && n.isConnected ? n : null; },
    row: (id, patch) => { p.ctx.lastSessions = p.ctx.lastSessions.map((s) => (s.id === id ? Object.assign({}, s, patch) : s)); },
    visible: () => [...p.run("visibleSessionIds()")],
    // [agent on screen, shell on screen]
    seen: () => [w.tab("a").el.isConnected, !!w.tab("as1") && w.tab("as1").el.isConnected],
    flush: () => p.run("saveLayoutNow(); shellDocksSaveNow();"),
  };
  return w;
}
const opened = (o) => { const w = boot(null, o); w.open("a"); return w; };
const text = (n) => (n ? n.textContent : null);

test("the agent's half: it alone is drawn, the shell is a strip below it, Files is put aside, and the shell is not refitted", () => {
  const w = opened({ files: true });
  assert.deepStrictEqual(w.seen(), [true, true]);
  const fits = w.tab("as1").fits;
  w.toggle("agent");
  assert.strictEqual(w.half(), "agent");
  assert.deepStrictEqual(w.seen(), [true, false]);
  assert.strictEqual(w.files.open, false);
  assert.strictEqual(text(w.strip()), "shell 1 · runningShow both");
  assert.strictEqual(w.cell().body.children[1], w.strip(), "below: where the shell was");
  assert.ok(!/dock-(below|right)/.test(w.cell().body.className));
  w.run("fitAll()");
  assert.strictEqual(w.tab("as1").fits, fits, "the hidden half is not refitted, so its process sees no resize");
  assert.strictEqual(w.tab("as1").disposed, false, "and it keeps its socket");
  assert.strictEqual(w.run("focusedTerminal()").id, "a");
});

test("the shell's half: it alone is drawn under the agent's strip, with the keyboard; the agent is not on screen for the chip and the chime", () => {
  const w = opened();
  const fits = w.tab("a").fits;
  assert.deepStrictEqual(w.visible(), ["a"]);
  w.toggle("shell");
  assert.deepStrictEqual(w.seen(), [false, true]);
  assert.strictEqual(w.cell().body.children[0], w.strip(), "on top: where the agent was");
  assert.strictEqual(text(w.strip()), "alpha · workingShow both");
  assert.strictEqual(w.run("focusedTerminal()").id, "as1");
  assert.strictEqual(w.p.st.focused.at(-1), "as1");
  assert.deepStrictEqual(w.visible(), []);
  w.run("fitAll()");
  assert.strictEqual(w.tab("a").fits, fits);
});

test("a press on the strip, the write banner or anywhere but the shell never hands the keys to the hidden agent", () => {
  const w = opened();
  w.toggle("shell");
  w.cell()._noteDockFocus(w.strip());
  assert.strictEqual(w.run("focusedTerminal()").id, "as1");
  assert.match(w.p.decide(w.tab("a")).why, /alpha is hidden while its shell fills the pane; press Show both first/);
  assert.strictEqual(w.p.decide(w.tab("as1")).ok, true);
  w.toggle("shell");
  w.toggle("agent");
  assert.match(w.p.decide(w.tab("as1")).why, /as1 is hidden while its agent fills the pane; press Show both first/);
  assert.strictEqual(w.p.decide(w.tab("a")).ok, true);
});

test("Show both brings back the two halves, the dock's side and size, and Files if it was open", () => {
  for (const half of ["agent", "shell"]) for (const files of [true, false]) {
    const w = opened({ files });
    w.cell().setDockPlacement("right");
    w.cell().setDockRatio(0.6);
    w.toggle(half);
    w.strip().onclick({ stopPropagation() {} });
    assert.strictEqual(w.half(), null);
    assert.strictEqual(w.maxed(), null);
    assert.deepStrictEqual(w.seen(), [true, true]);
    assert.strictEqual(w.strip(), null);
    assert.ok(/dock-right/.test(w.cell().body.className));
    assert.strictEqual(w.cell().dock.ratio, 0.6);
    assert.strictEqual(w.files.open, files, half + " " + files);
  }
});

test("a pane maximized before its half returns to maximized, and then to the grid", () => {
  const w = opened({ files: true });
  w.open("b");
  w.open("a");
  const c = w.cell();
  w.toggleMax();
  assert.strictEqual(w.maxed(), c);
  assert.strictEqual(w.half(), null);
  assert.strictEqual(w.files.open, false, "maximizing the pane hides Files too");
  w.toggle("agent");
  assert.strictEqual(w.half(), "agent");
  w.toggle("agent");
  assert.strictEqual(w.maxed(), c, "still maximized as a pane");
  assert.strictEqual(w.half(), null);
  assert.strictEqual(w.files.open, false, "and Files stays away with it");
  w.toggleMax();
  assert.strictEqual(w.maxed(), null);
  assert.strictEqual(w.files.open, true);
});

test("four panes: a half takes all the room, and Restore brings the four back", () => {
  const w = opened();
  w.p.ctx.lastSessions = ROWS().concat([{ id: "c", name: "c", activity: "idle", need: "" }, { id: "d", name: "d", activity: "idle", need: "" }]);
  for (const id of ["b", "c", "d", "a"]) w.open(id);
  assert.strictEqual(w.p.grid.children.length, 4);
  w.toggle("shell");
  assert.strictEqual(w.p.grid.children.length, 1);
  w.toggle("shell");
  assert.strictEqual(w.p.grid.children.length, 4);
});

test("an agent that asks while hidden turns the strip amber and says what it asks; its ask strip is kept, not drawn", () => {
  const w = opened();
  w.toggle("shell");
  const btn = w.strip();
  assert.ok(!/need/.test(btn.className));
  w.cell()._strip = w.p.ctx.document.createElement("div");
  w.row("a", { activity: "waiting", need: "ask", attention: "block", ask: "Bash(terraform plan)" });
  w.cell().syncHalf();
  assert.strictEqual(w.strip(), btn, "the same button: a poll never replaces it under the pointer");
  assert.ok(/\bneed\b/.test(btn.className));
  assert.strictEqual(text(btn), "alpha asks to run terraform planShow both");
  assert.strictEqual(w.cell()._strip.hidden, true);
  btn.onclick({ stopPropagation() {} });
  assert.strictEqual(w.cell()._strip.hidden, false, "Show both: the ask can be answered as before");
});

test("the hidden half's session, opened from anywhere, shows both halves", () => {
  const w = opened();
  w.toggle("shell");
  w.open("a");
  assert.deepStrictEqual([w.half(), w.maxed(), ...w.seen()], [null, null, true, true]);
  assert.strictEqual(w.run("focusedTerminal()").id, "a");
  w.toggle("agent");
  w.open("as1");
  assert.deepStrictEqual([w.half(), w.maxed(), ...w.seen()], [null, null, true, true]);
  assert.strictEqual(w.run("focusedTerminal()").id, "as1");
  w.toggle("agent");
  w.open("a");
  assert.strictEqual(w.half(), "agent", "the half that is on screen: nothing to restore");
});

test("Activity or Access of the hidden agent, a new shell, and Below or Right show both halves", () => {
  const w = opened();
  w.toggle("shell");
  w.run('openPaneView("a", "activity")');
  assert.strictEqual(w.half(), null);
  assert.strictEqual(w.cell().view, "activity");
  w.toggle("agent");
  assert.strictEqual(w.half(), "agent", "a view is the agent's half too");
  assert.strictEqual(w.cell()._viewHost.isConnected, true);
  w.toggle("agent");
  w.toggle("shell");
  assert.strictEqual(w.cell()._viewHost.isConnected, false, "the view goes with its half");
  w.toggle("shell");
  assert.strictEqual(w.cell()._viewHost.isConnected, true, "and comes back with it");
  w.cell().setView("terminal");

  w.p.ctx.lastSessions = w.p.ctx.lastSessions.concat([{ id: "as2", name: "as2", parent_id: "a", activity: "idle", need: "" }]);
  w.toggle("agent");
  w.run('dockShellBesideParent({ id: "as2", name: "as2", parent_id: "a" })');
  assert.deepStrictEqual([w.half(), w.tab("as2").el.isConnected], [null, true]);
  for (const side of ["right", "below"]) {
    w.toggle("shell");
    w.cell().setDockPlacement(side);
    assert.deepStrictEqual([w.half(), w.cell().dock.placement], [null, side]);
  }
});

test("opening a session in another pane ends the maximize, a half's and a pane's own, and Files comes back", () => {
  for (const start of ["agent", "shell", "pane"]) {
    const w = opened({ files: true });
    const c = w.cell();
    if (start === "pane") w.toggleMax(); else w.toggle(start);
    w.open("b"); // a pane of its own
    assert.strictEqual(w.maxed(), null, start);
    assert.strictEqual(w.tab("b").el.isConnected, true, start + ": the session that was opened is on screen");
    assert.strictEqual(c.el.isConnected, true);
    assert.deepStrictEqual(w.seen(), [true, true], start);
    assert.strictEqual(w.files.open, true, start);
    w.open("a"); // back: it fills the screen as it did
    assert.deepStrictEqual([w.maxed() === c, w.half(), w.files.open], [true, start === "pane" ? null : start, false], start);
    assert.strictEqual(w.run("focusedTerminal()").id, start === "shell" ? "as1" : "a");
    w.open("b"); // and one that is open already
    assert.strictEqual(w.maxed(), null, start);
    assert.strictEqual(w.tab("b").el.isConnected, true);
    w.open("a");
    if (start === "pane") w.toggleMax(); else w.toggle(start);
    assert.deepStrictEqual([w.maxed(), w.files.open], [null, true], "one press ends it, and Files is back");
    w.open("b");
    w.open("a");
    assert.strictEqual(w.maxed(), null, "ended by hand: it stays ended");
  }
});

test("two panes: each one that filled the screen does again when its session is opened; a press in a pane on screen never does that", () => {
  const w = boot(null, { rows: [BS1] });
  w.open("b");
  const b = w.cell();
  w.toggle("shell");
  w.open("a"); // a new pane
  const a = w.cell();
  w.toggleMax();
  w.toggle("agent");
  for (let i = 0; i < 2; i++) {
    w.open("b");
    assert.deepStrictEqual([w.maxed() === b, w.half()], [true, "shell"]);
    w.open("a");
    assert.deepStrictEqual([w.maxed() === a, w.half()], [true, "agent"]);
  }
  w.toggle("agent");
  assert.deepStrictEqual([w.maxed() === a, w.half()], [true, null], "its own pane was maximized before the half");
  w.toggleMax();
  w.open("b");
  w.open("a"); // both panes on screen again, b's shell remembered
  w.p.ctx.__c = b;
  w.run("setFocusedCell(__c)"); // the mouse in b's pane
  assert.strictEqual(w.maxed(), null);
  w.open("a");
  w.open("b");
  assert.strictEqual(w.maxed(), null, "the press settled it: the pane is as it was seen then");
});

test("Restore stands: a session brought back once does not fill the screen again on the next click of its row", () => {
  const w = boot(null, { rows: [BS1, { id: "c", name: "gamma", activity: "idle", need: "", claude: true }] });
  w.open("c");
  w.open("a");
  const a = w.cell();
  w.toggle("agent");
  w.open("b"); // a pane of its own
  w.cell().closeTab(w.tab("b")); // the keyboard goes to a's pane by itself
  assert.deepStrictEqual([w.run("focusedCell") === a, !w.maxed()], [true, true], "c is on screen too: closing b covers nothing");
  for (let i = 0; i < 2; i++) { w.open("a"); assert.ok(!w.maxed(), "click " + i); }
  w.toggle("agent");
  w.open("b");
  w.open("a");
  assert.strictEqual(w.half(a), "agent");
  w.toggle("agent"); // Restore
  for (let i = 0; i < 2; i++) { w.open("a"); assert.ok(!w.maxed(), "click after Restore " + i); }
});

test("the other pane closes, or one pane is picked: the session left alone is as it was, once", () => {
  for (const alone of [(w) => w.cell().closeTab(w.tab("b")), (w) => w.run("applyCap(1)")]) for (const half of ["agent", "shell"]) {
    const w = opened();
    w.toggle(half);
    w.open("b");
    assert.ok(!w.maxed());
    alone(w);
    assert.deepStrictEqual([w.run("cells.length"), w.half(), w.run("focusedTerminal()").id], [1, half, half === "shell" ? "as1" : "a"]);
    w.toggle(half);
    w.open("a");
    assert.deepStrictEqual([!w.maxed(), ...w.seen()], [true, true, true]);
  }
  const w = opened();
  w.toggleMax();
  w.open("b");
  w.cell().closeTab(w.tab("b"));
  w.open("a");
  assert.ok(!w.maxed(), "a whole pane alone fills the grid already");
});

test("two panes: called to act on the agent, the shell that filled the screen does not cover it", () => {
  const w = opened();
  w.toggle("shell");
  w.open("b");
  w.open("a", { agent: true });
  assert.deepStrictEqual([w.maxed(), ...w.seen(), w.run("focusedTerminal()").id], [null, true, true, "a"]);
  w.toggle("shell");
  w.open("b");
  w.p.ctx.__c = w.run("terminalTabFor('a')") && w.run("cells[0]");
  w.run('__c.removeShell("as1")');
  w.open("a");
  assert.deepStrictEqual([w.maxed(), w.tab("a").el.isConnected], [null, true], "its shell is gone: nothing half to bring back");
});

test("a session left with one half in full comes back so by way of another pane and of a tab in its own", () => {
  for (const half of ["agent", "shell"]) {
    const w = boot(null, { cap: 1, rows: [{ id: "c", name: "gamma", activity: "idle", need: "", claude: true }] });
    w.open("b");
    w.open("a"); // b is a tab behind it
    w.toggle(half);
    w.run("applyCap(2)");
    w.open("c", { newPane: true });
    assert.ok(!w.maxed());
    w.open("b");
    assert.ok(!w.maxed(), "b was not in full");
    w.open("a");
    assert.strictEqual(w.half(), half);
    w.toggle(half);
    w.open("a");
    assert.ok(!w.maxed());
  }
});

test("a press in a pane on screen is not covered by its session's Files coming back in Full mode", () => {
  const w = opened({ files: true });
  const a = w.cell();
  w.files.show("/work/a.go");
  w.files.full(true);
  w.open("b"); // a pane beside it, and no file: both panes are on screen
  assert.strictEqual(w.files.mode(), "");
  a._press();
  assert.deepStrictEqual([w.files.sid(), w.files.mode(), w.run("focusedTerminal()").id], ["a", "", "a"]);
  w.open("b");
  w.open("a");
  assert.strictEqual(w.files.mode(), "", "and that settled it");
});

test("one pane picked while a half waits in a pane that goes away: the session has it still", () => {
  for (const half of ["agent", "shell"]) {
    const w = boot();
    w.open("b");
    w.open("a"); // the second pane
    w.toggle(half);
    w.open("b");
    w.run("applyCap(1)");
    assert.ok(!w.maxed(), "b is in front");
    w.open("a");
    assert.strictEqual(w.half(), half);
  }
});

test("Activity and Access: a session comes back on the view it was left on, in one pane and in two", () => {
  for (const cap of [1, 4]) for (const kind of ["activity", "access"]) {
    const w = boot(null, { rows: [BS1], cap });
    w.open("b");
    w.open("a");
    const v = () => { const c = w.cell(); return [c.view, !!(c._viewHost && c._viewHost.isConnected), c.view === "terminal" ? "" : c._viewHost.dataset.view]; };
    w.cell().setView(kind);
    w.open("b");
    assert.strictEqual(w.cell().view, "terminal", "b has its own");
    w.open("a");
    assert.deepStrictEqual(v(), [kind, true, kind], cap + " " + kind);
    assert.strictEqual(w.run("document.activeElement") === w.cell()._viewHost, true, "the keys go to the view, not to the agent under it");
    w.open("a");
    assert.strictEqual(w.cell().view, "terminal", "opened while it is in front: its terminal");
    w.cell().setView(kind);
    w.open("b");
    w.open("a", { agent: true });
    assert.strictEqual(w.cell().view, "terminal", "its terminal, by name");
    w.open("b");
    w.open("a");
    assert.strictEqual(w.cell().view, "terminal");
  }
});

test("Activity and Access: a session's view is read where it was left, over a jump, a maximized shell and any redraw of the pane", () => {
  for (const cap of [1, 4]) {
    const w = boot(null, { rows: [BS1], cap });
    w.open("b");
    w.open("a");
    const host = () => { const h = w.cell()._viewHost; h.clientHeight = 300; return h; };
    const scroll = (y) => { const c = w.cell(); c._viewMoved(); host().scrollTop = y; c._viewScrolled(); }; // the user's wheel, then its scroll event
    const lost = () => { w.cell()._viewHost.scrollTop = 0; }; // what the browser does to an element that was out of the document
    w.cell().setView("activity");
    scroll(320);
    w.open("b");
    w.cell().setView("activity");
    assert.strictEqual(w.cell()._viewHost.scrollTop || 0, 0, "b's own, from the top");
    scroll(50);
    w.open("a");
    host();
    w.cell().updateView(); // its rows are in
    assert.strictEqual(w.cell()._viewHost.scrollTop, 320, "cap " + cap);
    lost();
    w.toggle("shell");
    w.toggle("shell");
    assert.strictEqual(w.cell()._viewHost.scrollTop, 320, "the shell filled the pane for a while");
    lost();
    w.cell().renderBody();
    assert.strictEqual(w.cell()._viewHost.scrollTop, 320);
    scroll(10);
    w.cell().updateView();
    assert.strictEqual(w.cell()._viewHost.scrollTop, 10, "the poll does not pull the user back");
    w.cell().setView("terminal");
    w.cell().setView("activity");
    host();
    w.cell().updateView();
    assert.strictEqual(w.cell()._viewHost.scrollTop, 0, "pressed anew: from the top");
  }
});

test("one pane: a view that was left is used once, also when the agent itself was asked for", () => {
  const w = opened({ cap: 1 });
  w.run('openPaneView("a", "activity")');
  assert.strictEqual(w.cell().view, "activity");
  w.open("b");
  w.open("a", { agent: true });
  assert.strictEqual(w.cell().view, "terminal");
  w.run("cap = 4");
  w.open("a", { newPane: true });
  assert.strictEqual(w.cell().view, "terminal", "Activity was read before the call, not since");
});

test("one pane: a view over a maximized agent comes back with it, and closing the tab in front does not hand its view to the next", () => {
  const w = stacked();
  w.cell().setView("activity");
  w.toggle("agent");
  w.open("b");
  assert.deepStrictEqual([w.half(), w.cell().view], [null, "terminal"]);
  w.open("a");
  assert.deepStrictEqual([w.half(), w.cell().view, w.cell()._viewHost.isConnected], ["agent", "activity", true]);
  w.open("b");
  w.cell().setView("access");
  w.run('closeTerminal("b")');
  assert.deepStrictEqual([w.half(), w.cell().view], ["agent", "activity"], "a's own");
  w.open("b");
  assert.strictEqual(w.cell().view, "terminal", "b was closed: it starts anew");
});

test("fewer panes: a session folded behind another keeps its half and its view", () => {
  const w = boot(null, { rows: [BS1] });
  w.open("b");
  w.open("a");
  w.cell().setView("activity");
  w.toggle("agent");
  w.run("applyCap(1)");
  assert.deepStrictEqual([w.maxed(), w.run("cells.length")], [null, 1]);
  w.open("b");
  w.open("a");
  assert.deepStrictEqual([w.half(), w.cell().view], ["agent", "activity"]);
});

test("hiding, closing or moving out the last docked shell ends the half's maximize", () => {
  const ends = {
    hide: (w) => w.cell().hideDock(),
    close: (w) => w.cell().removeShell("as1", true),
    killed: (w) => w.run('closeTerminal("as1")'),
    own: (w) => { w.p.ctx.__c = w.cell(); w.run('moveToOwnPane(__c, __c.dockTabFor("as1"))'); },
  };
  for (const [name, end] of Object.entries(ends)) for (const half of ["agent", "shell"]) {
    const w = opened({ files: true });
    const c = w.cell();
    w.toggle(half);
    end(w);
    assert.strictEqual(w.maxed(), null, name + " " + half);
    assert.strictEqual(c._halfEl && c._halfEl.isConnected, false, name + ": no strip is left");
    assert.strictEqual(w.tab("a").el.isConnected, true, name + ": the agent is on screen");
    assert.strictEqual(w.files.open, true, name);
  }
});

test("giving another pane's shell its own pane redraws the pane whose half was maximized", () => {
  for (const half of ["agent", "shell"]) {
    const w = boot(null, { rows: [BS1], files: true });
    w.open("b");
    const b = w.cell();
    w.open("a");
    const a = w.cell();
    w.toggle(half);
    w.p.ctx.__c = b;
    w.run('moveToOwnPane(__c, __c.dockTabFor("bs1"))');
    assert.strictEqual(w.maxed(), null);
    assert.deepStrictEqual(w.seen(), [true, true], half + ": both halves are drawn again");
    assert.strictEqual(w.strip(a), null, "and no strip is left");
    assert.strictEqual(w.tab("bs1").el.isConnected, true);
    assert.strictEqual(w.files.open, true);
  }
});

test("the tab in front ends while a half fills the pane: the next one comes whole, whatever dock it has", () => {
  for (const half of ["agent", "shell"]) for (const end of ["closeTerminal", "detach"]) {
    const w = boot(null, { rows: [BS1], cap: 1 });
    w.open("b");
    w.open("a");
    w.toggle(half);
    if (end === "detach") { w.p.ctx.__c = w.cell(); w.run('__c.detachTab(__c.activeTab)'); } else w.run('closeTerminal("a")');
    assert.deepStrictEqual([w.maxed(), w.half()], [null, null], half + " " + end);
    assert.deepStrictEqual([w.tab("b").el.isConnected, w.tab("bs1").el.isConnected], [true, true]);
  }
});

// Two sessions stacked in one pane, each with a shell: a is in front.
const stacked = (o) => { const w = boot(o && o.ls, Object.assign({ rows: [BS1], cap: 1 }, o)); w.open("b"); w.open("a"); return w; };
const seenB = (w) => [w.tab("b").el.isConnected, w.tab("bs1").el.isConnected];

test("one pane: a session left with one half maximized comes back that way, and the other session is as it was", () => {
  for (const half of ["agent", "shell"]) {
    const w = stacked({ files: true });
    w.toggle(half);
    const fits = [w.tab("a").fits, w.tab("as1").fits];
    w.open("b");
    assert.deepStrictEqual([w.maxed(), w.half(), ...seenB(w)], [null, null, true, true], "b has both its halves");
    assert.strictEqual(w.files.open, true, "and Files, which only a's maximize had put aside");
    w.open("a");
    assert.strictEqual(w.half(), half);
    assert.deepStrictEqual(w.seen(), [half === "agent", half === "shell"]);
    assert.strictEqual(w.files.open, false);
    assert.strictEqual(w.run("focusedTerminal()").id, half === "agent" ? "a" : "as1");
    assert.strictEqual(w.p.st.focused.at(-1), half === "agent" ? "a" : "as1");
    const hidden = half === "agent" ? "as1" : "a";
    assert.strictEqual(w.tab(hidden).fits, fits[half === "agent" ? 1 : 0], "the hidden half is not refitted on the way");
    w.strip().onclick({ stopPropagation() {} });
    assert.deepStrictEqual([w.maxed(), ...w.seen(), w.files.open], [null, true, true, true], "Show both, as ever");
    w.open("b");
    w.open("a");
    assert.strictEqual(w.half(), null, "and that is kept too");
  }
});

test("one pane: each session keeps its own half, through any number of jumps and through a click on its tab", () => {
  const w = stacked();
  w.toggle("shell");
  w.open("b");
  w.toggle("agent");
  for (let i = 0; i < 3; i++) {
    w.open("a");
    assert.deepStrictEqual([w.half(), ...w.seen()], ["shell", false, true]);
    w.cell().activate(w.tab("b"));
    assert.deepStrictEqual([w.half(), ...seenB(w)], ["agent", true, false]);
  }
});

test("one pane: a pane maximized before its half is that again after the jump, and Restore still goes one step at a time", () => {
  const w = stacked({ files: true });
  w.toggleMax();
  w.toggle("agent");
  w.open("b");
  assert.deepStrictEqual([w.maxed() === w.cell(), w.half(), w.files.open], [true, null, false]);
  w.open("a");
  assert.strictEqual(w.half(), "agent");
  w.toggle("agent");
  assert.deepStrictEqual([w.maxed() === w.cell(), w.half(), w.files.open], [true, null, false]);
  w.toggleMax();
  assert.deepStrictEqual([w.maxed(), w.files.open], [null, true]);
});

test("one pane: Files opened beside the half stays beside it after a jump", () => {
  const w = stacked();
  w.toggle("agent");
  w.files.open = true;
  w.run("maxFilesTaken()");
  w.open("b");
  w.open("a");
  assert.deepStrictEqual([w.half(), w.files.open], ["agent", true]);
  w.toggle("agent");
  assert.strictEqual(w.files.open, true, "and is no business of Restore");
});

test("one pane: closing the tab in front brings the next session back as it was left; a closed session forgets its half", () => {
  const w = stacked();
  w.toggle("shell");
  w.open("b");
  w.p.st.focused.length = 0;
  w.run('closeTerminal("b")');
  assert.deepStrictEqual([w.half(), ...w.seen()], ["shell", false, true]);
  assert.deepStrictEqual(w.p.st.focused, [], "a shell never gets the keyboard from a session that ended");
  w.open("b");
  w.run('closeTerminal("a")'); // from behind b
  w.open("a");
  assert.deepStrictEqual([w.half(), ...w.seen()], [null, true, true]);
  w.open("b");
  w.open("a");
  assert.strictEqual(w.half(), null);
});

test("one pane: what was asked for by name is on screen: the shell's row, the agent itself, a view, a pane of its own", () => {
  const left = (half, o) => { const w = stacked(o); w.toggle(half); w.open("b"); return w; };
  let w = left("agent");
  w.open("as1");
  assert.deepStrictEqual([w.half(), ...w.seen(), w.run("focusedTerminal()").id], [null, true, true, "as1"]);
  w = left("shell");
  w.open("as1");
  assert.deepStrictEqual([w.half(), w.run("focusedTerminal()").id], ["shell", "as1"], "it is what fills the pane");
  w = left("shell");
  w.open("a", { agent: true });
  assert.deepStrictEqual([w.half(), ...w.seen(), w.run("focusedTerminal()").id], [null, true, true, "a"]);
  w = left("agent");
  w.open("a", { agent: true });
  assert.strictEqual(w.half(), "agent", "it is on screen: nothing to end");
  w = left("shell");
  w.run('openPaneView("a", "activity")');
  assert.deepStrictEqual([w.half(), w.cell().view], [null, "activity"]);
  w = left("shell");
  w.run("cap = 2");
  w.open("a", { newPane: true });
  assert.deepStrictEqual([w.maxed(), w.p.grid.children.length, ...w.seen()], [null, 2, true, true]);
});

test("the shell ended while its session was behind: the agent comes whole, and a later shell does not find an old half", () => {
  const w = stacked();
  w.toggle("shell");
  w.open("b");
  w.cell().removeShell("as1");
  w.open("a");
  assert.deepStrictEqual([w.maxed(), w.half(), w.tab("a").el.isConnected], [null, null, true]);
  w.p.ctx.lastSessions = w.p.ctx.lastSessions.concat([{ id: "as2", name: "as2", parent_id: "a", activity: "idle", need: "" }]);
  w.run('dockShellBesideParent({ id: "as2", name: "as2", parent_id: "a" })');
  w.open("b");
  w.open("a");
  assert.strictEqual(w.half(), null);
});

test("a half kept long ago does not come back: what counts is how the session was left last", () => {
  const w = opened(); // two panes: b's pane has not the focus, so its session's kept half waits (halfBack)
  w.open("b");
  const kept = (h) => w.run('shellDockPut("a", keptHalf(shellDockOf("a"), ' + JSON.stringify(h) + ', false))');
  kept("shell");
  w.open("a"); // in front of its own pane already
  assert.deepStrictEqual([w.half(), ...w.seen()], [null, true, true]);
  w.run("applyCap(1)"); // b goes behind a, or a behind b: a is left whole
  w.open("b");
  w.open("a");
  assert.deepStrictEqual([w.half(), ...w.seen()], [null, true, true]);
});

test("a reload while another session is in front keeps the half of the one behind", () => {
  const ls = storage();
  const w = stacked({ ls });
  w.toggle("shell");
  w.open("b");
  w.flush();
  const x = boot(ls, { rows: [BS1], cap: 1 });
  assert.deepStrictEqual([x.maxed(), ...seenB(x)], [null, true, true]);
  x.open("a");
  assert.deepStrictEqual([x.half(), ...x.seen()], ["shell", false, true]);
});

test("a jump on the phone neither draws a half nor loses it", () => {
  const w = stacked();
  w.toggle("shell");
  w.open("b");
  w.p.phone("terminal");
  w.open("a");
  assert.deepStrictEqual([w.half(), w.tab("a").el.isConnected], [null, true]);
  w.open("b");
  w.p.width(1280);
  w.run("renderGrid()");
  w.open("a");
  assert.strictEqual(w.half(), "shell");
});

test("Activity or Access toggled while the agent's half is hidden opens it, even one that was open there", () => {
  for (const was of ["terminal", "activity"]) {
    const w = opened();
    w.cell().setView(was);
    w.toggle("shell");
    w.cell().toggleView("activity"); // the palette's command
    assert.deepStrictEqual([w.half(), w.cell().view, w.cell()._viewHost.isConnected], [null, "activity", true], was);
  }
});

test("closing the agent's pane, or another tab in front of it, leaves nothing maximized and nothing blank", () => {
  const w = opened({ files: true, cap: 1 });
  w.toggle("shell");
  w.open("b"); // one pane: b is a tab of the same pane
  assert.strictEqual(w.maxed(), null);
  assert.strictEqual(w.tab("b").el.isConnected, true);
  const x = opened({ files: true });
  x.open("b");
  x.open("a");
  x.toggle("shell");
  x.run('closeTerminal("a")');
  assert.strictEqual(x.maxed(), null);
  assert.strictEqual(x.tab("b").el.isConnected, true);
  assert.strictEqual(x.files.open, true);
});

test("Files opened while a half is maximized stays, and Restore does not touch it", () => {
  const w = opened({ files: true });
  w.toggle("agent");
  w.files.open = true;
  w.run("maxFilesTaken()"); // app.js applyDrawer, on every open
  assert.strictEqual(w.half(), "agent", "opening Files does not restore");
  w.files.open = false; // and the user closed it again
  w.toggle("agent");
  assert.strictEqual(w.files.open, false, "closed by hand: not brought back");
});

test("a reload brings the half back, and Restore still knows the pane and Files", () => {
  const ls = storage();
  const w = boot(ls, { files: true });
  w.open("b");
  w.open("a");
  w.toggleMax();
  w.toggle("shell");
  w.flush();
  const x = boot(ls);
  assert.strictEqual(x.half(), "shell");
  assert.deepStrictEqual(x.seen(), [false, true]);
  assert.strictEqual(x.run("focusedTerminal()").id, "as1");
  assert.strictEqual(x.files.open, false);
  x.toggle("shell");
  assert.strictEqual(x.maxed(), x.cell(), "the pane was maximized before");
  x.toggleMax();
  assert.strictEqual(x.files.open, true);
  assert.strictEqual(x.p.grid.children.length, 2);
});

test("a reload whose dock is gone draws the agent, not a strip", () => {
  const ls = storage();
  const w = boot(ls);
  w.open("a");
  w.toggle("shell");
  w.flush();
  const p = boot(ls);
  p.cell().removeShell("as1");
  assert.strictEqual(p.maxed(), null);
  const y = page({ localStorage: ls, setTimeout: () => 1, clearTimeout() {}, positionDrawer() {}, drawerBack() {}, drawerAside: () => null }, { before: BEFORE });
  y.ctx.lastSessions = ROWS().filter((s) => s.id !== "as1");
  y.run("shellDocksRestore(lastSessions); restoreLayout(lastSessions);");
  assert.strictEqual(y.run("maximized"), null);
  assert.strictEqual(y.run('terminalTabFor("a")').el.isConnected, true);
});

test("held at page load: Files is remembered for Restore of a plain maximized pane too", () => {
  const w = opened();
  w.toggleMax();
  w.run("maxHoldFiles()"); // filesdrawer.js dockReopen
  assert.strictEqual(w.files.open, false);
  w.toggleMax();
  assert.strictEqual(w.files.open, true);
});

test("on a phone nothing is half: the pane is drawn as ever, and the desktop has its half back", () => {
  const w = opened();
  w.toggle("shell");
  w.p.phone("terminal");
  w.run("renderGrid()");
  assert.strictEqual(w.half(), null);
  assert.strictEqual(w.cell().body.children[0], w.tab("a").el, "the agent, which a phone shows");
  assert.strictEqual(w.strip(), null);
  w.p.width(1280);
  w.run("renderGrid()");
  assert.strictEqual(w.half(), "shell");
  assert.deepStrictEqual(w.seen(), [false, true]);
});

test("a tab closed on the phone, or moved to a pane of its own, comes back whole on the desktop", () => {
  const ways = {
    closed: [1, (w) => { w.p.phone("terminal"); w.run('closeTerminal("a")'); w.open("a"); w.open("b"); }],
    moved: [2, (w) => { w.run("cap = 2"); w.run('moveToOwnPane(focusedCell, terminalTabFor("a"))'); w.p.phone("terminal"); w.open("c"); }],
    neither: [1, (w) => { w.p.phone("terminal"); w.open("a"); w.open("b"); }],
  };
  for (const [how, [cells, go]] of Object.entries(ways)) {
    const w = stacked({ rows: [BS1, { id: "c", name: "gamma", activity: "idle", need: "", claude: true }] });
    w.toggle("shell");
    w.open("b");
    go(w);
    w.p.width(1280);
    w.run("dockAllLinkedShells(lastSessions); renderGrid()"); // app.js, when the window is wide again
    w.open("a");
    assert.deepStrictEqual([w.run("cells").length, w.half()], [cells, how === "neither" ? "shell" : null], how);
  }
});

test("Mod+Shift+Enter: the half with the keyboard, and again for both; the whole pane without a dock; nothing on a phone", () => {
  const w = opened();
  const app = src("app.js");
  const at = app.indexOf('bindShortcut("pane.maximize"');
  let press;
  w.p.ctx.bindShortcut = (id, fn) => { press = fn; };
  w.p.ctx.cellVisible = (c) => !!c && c.el.isConnected;
  w.run(app.slice(at, app.indexOf("\n});", at) + 4));
  const key = (over) => press(Object.assign({ repeat: false }, over), { mobile: false });
  assert.strictEqual(key(), true);
  assert.strictEqual(w.half(), "agent");
  assert.strictEqual(key({ repeat: true }), true);
  assert.strictEqual(w.half(), "agent", "a held key does not flicker");
  key();
  assert.strictEqual(w.half(), null);
  w.cell()._noteDockFocus(w.cell()._dockBody);
  key();
  assert.strictEqual(w.half(), "shell");
  key();
  assert.strictEqual(w.run("focusedTerminal()").id, "as1", "the shell keeps the keyboard");
  w.cell().hideDock();
  key();
  assert.deepStrictEqual([w.maxed(), w.half()], [w.cell(), null]);
  assert.strictEqual(press({ repeat: false }, { mobile: true }), false);
});

test("the dock's bar has the shell's own Maximize, drawn as the way back while the shell fills the pane", () => {
  const w = opened();
  w.run("deskContainmentChip = () => null"); // the chip is not what is asked here
  const model = () => w.cell()._dockBarModel(w.tab("as1"));
  assert.strictEqual(model().full, false);
  w.toggle("shell");
  assert.strictEqual(model().full, true, "the model says so, or the bar would not be drawn again");
});

// ---- what comes back never hides what was asked for (#489) ----------------------------------------------------------
// Every need of the class "block", one this page does not know by name included, and a prompt known only by the activity.
const WAITS = [
  { activity: "waiting", need: "ask", attention: "block", ask: "Bash(terraform plan)" },
  { activity: "idle", need: "sso", attention: "block" },
  { activity: "idle", need: "store_locked", attention: "block" },
  { activity: "idle", need: "login", attention: "block" },
  { activity: "waiting", need: "" },
];
// What the person has in front of them: the agent's terminal with its ask strip, nothing over it.
const answerable = (w) => {
  const c = w.cell();
  return { front: c.activeTab.id, agent: w.tab("a").el.isConnected, half: w.half() === "shell" ? "shell" : "", view: c.view, files: w.files.mode() };
};
const ANSWER = { front: "a", agent: true, half: "", view: "terminal", files: "" };
// How session a is left, and how it is come back to.
const LEFT = {
  shell: (w) => w.toggle("shell"),
  "pane, then shell": (w) => { w.toggleMax(); w.toggle("shell"); },
  activity: (w) => w.cell().setView("activity"),
  access: (w) => w.cell().setView("access"),
  full: (w) => { w.files.open = true; w.files.show("/work/a.go"); w.files.full(true); },
};
const BACK = {
  "its row": (w) => w.open("a"),
  "its tab": (w) => { const c = w.run("cells").find((x) => x.tabs.includes(w.tab("a"))); w.p.ctx.__c = c; w.run("setFocusedCell(__c)"); c.activate(w.tab("a")); },
  "the other one ends": (w) => w.run('closeTerminal("b")'),
};
// left: a is left as LEFT says, with b in front (a tab of the same pane, or in a pane of its own).
function left(how, o) {
  const w = boot(null, Object.assign({ rows: [BS1] }, o));
  w.open("b");
  if (o.bFile) { w.files.open = true; w.files.show("/work/b.go"); }
  w.open("a");
  LEFT[how](w);
  w.open("b");
  w.files.flush(); // the keyboard has settled
  return w;
}

test("a session that waits for an answer comes back with its answer on screen, whatever it was left with", () => {
  for (const cap of [1, 4]) for (const how of Object.keys(LEFT)) for (const [by, back] of Object.entries(BACK)) {
    if (by === "the other one ends" && cap === 4 && ["activity", "access"].includes(how)) continue; // it was on screen all along, on the view the person chose
    for (const need of cap === 1 && by === "its row" ? WAITS : WAITS.slice(0, 1)) {
      const w = left(how, { cap });
      w.row("a", need);
      back(w);
      assert.deepStrictEqual(answerable(w), ANSWER, [cap, how, by, need.need].join(" · "));
    }
    const w = left(how, { cap });
    back(w);
    if (by !== "its tab" || cap === 1) assert.notDeepStrictEqual(answerable(w), ANSWER, "one that waits for nothing is as it was left: " + [cap, how, by].join(" · "));
  }
});

test("Files in Full mode over another session's file, or in a window with no room for both, does not stand over a prompt either", () => {
  for (const cap of [1, 4]) {
    const w = left("full", { cap, bFile: true });
    assert.strictEqual(w.files.mode(), "full", "b has a file too: Full stays over it");
    w.row("a", WAITS[0]);
    w.open("a");
    assert.deepStrictEqual(answerable(w), ANSWER, "cap " + cap);
    w.open("b");
    assert.strictEqual(w.files.mode(), cap === 1 ? "full" : "", "b was left in Full, and is again, but not over the prompt beside it");
    if (cap === 4) {
      w.row("a", { activity: "working", need: "", attention: "", ask: "" });
      w.run("positionDrawer()");
      assert.strictEqual(w.files.mode(), "", "nor by itself, once a has its answer");
      w.row("a", WAITS[0]);
    }
    w.open("a");
    w.files.full(true); // pressed by the person, while it waits
    w.open("a");
    assert.deepStrictEqual(answerable(w), ANSWER, "its row pressed while it is in front");
  }
  for (const edit of [false, true]) {
    const w = boot(null, { rows: [BS1], width: 900 });
    w.open("b");
    w.open("a");
    w.files.open = true;
    w.files.show("/work/a.go");
    assert.strictEqual(w.files.mode(), "forced", "two panes and a file do not fit");
    if (edit) w.files.type("/work/a.go");
    const dirty = edit ? ["/work/a.go"] : [];
    w.row("a", WAITS[0]);
    w.open("a");
    assert.deepStrictEqual([answerable(w), w.files.open, w.files.dirty(), w.files.asks.length], [ANSWER, false, dirty, 0], "Files goes aside, with the edit");
    w.open("b"); // it has no file: there is room for its tree, unless Files holds the edit
    assert.deepStrictEqual([w.files.sid(), w.files.mode(), w.files.dirty(), w.files.asks.length], [edit ? null : "b", "", dirty, 0]);
    w.open("a");
    w.files.width = 1400;
    w.run("drawerBackLate()"); // the window grew
    assert.deepStrictEqual([w.files.sid(), w.files.mode(), w.files.dirty()], ["a", "", dirty]);
  }
  const w = boot(null, { rows: [BS1], width: 900 });
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  const a = w.cell();
  w.open("b");
  assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["b", ""], "both panes on screen, a asks in one of them");
  w.row("a", WAITS[0]);
  a._press(); // the mouse goes down on its Yes
  assert.deepStrictEqual(answerable(w), ANSWER);
});

test("a shell, a view or a new shell asked for by name is on screen, not under Files in Full mode, and has the keyboard", () => {
  const AS2 = { id: "as2", name: "as2", parent_id: "a", activity: "idle", need: "" };
  const asked = {
    "the shell's row": [(w) => w.open("as1"), "as1"],
    "a new shell": [(w) => { w.p.ctx.lastSessions = w.p.ctx.lastSessions.concat([AS2]); w.run('dockShellBesideParent({ id: "as2", name: "as2", parent_id: "a" })'); }, "as2"],
    "the agent": [(w) => w.open("a", { agent: true }), "a"],
    activity: [(w) => w.run('openPaneView("a", "activity")'), "view"],
    access: [(w) => w.run('openPaneView("a", "access")'), "view"],
  };
  for (const cap of [1, 4]) for (const bFile of [false, true]) for (const [what, [ask, keys]] of Object.entries(asked)) {
    const w = left("full", { cap, bFile });
    ask(w);
    w.files.flush();
    const at = w.run("document.activeElement");
    const has = keys === "view" ? at === w.cell()._viewHost : at === w.tab(keys).el;
    assert.deepStrictEqual([w.files.mode(), at.isConnected, has], ["", true, true], [cap, bFile, what].join(" · "));
    if (bFile) continue; // Full is still b's, and stays on over a jump from one file to another
    w.open("b");
    w.open("a");
    assert.strictEqual(w.files.mode(), "", what + ": it was left without Full");
  }
  const w = left("full", { cap: 1 });
  w.open("a");
  assert.strictEqual(w.files.mode(), "full");
  w.cell().toggleView("activity"); // the palette's command, from Full mode
  assert.deepStrictEqual([w.files.mode(), w.cell().view], ["", "activity"]);
  w.files.full(true);
  w.cell().toggleView("activity");
  assert.deepStrictEqual([w.files.mode(), w.cell().view], ["", "activity"], "nobody saw it there: the press opens it");
});

test("a pane of its own asked for by name is not under Files in Full mode either, though its session has a file too", () => {
  // a is in Full mode, and `sid` has a file of its own, so a jump there leaves Full standing.
  const both = (sid, cap, own) => {
    const w = boot(null, { rows: [BS1], cap });
    if (sid === "b") w.open("b");
    w.open("a");
    if (own) w.run('openTerminal("as1", "as1", { newPane: true })');
    w.open(sid);
    w.files.open = true;
    w.files.show("/work/" + sid + ".go");
    w.open("a");
    w.files.show("/work/a.go");
    w.files.full(true);
    return w;
  };
  let w = both("as1", 4, true);
  w.open("as1");
  assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["as1", ""], "the row of a shell that has its own pane");
  w = both("b", 1);
  w.run("cap = 4");
  w.run('openTerminal("b", "beta", { newPane: true })');
  assert.deepStrictEqual([w.run("cells").length, w.files.sid(), w.files.mode()], [2, "b", ""], "Open in new pane, of a tab that shared one");
  for (const opts of ["{ newPane: true }", "{ agent: true }"]) {
    w = both("b", 4);
    w.run('closeTerminal("b")');
    w.run('openTerminal("b", "beta", ' + opts + ")");
    assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["b", ""], "a session that was not open, " + opts);
  }
});

test("Files comes back in Full mode with its session: the keyboard is in the file, never in the terminal under it", () => {
  for (const cap of [1, 4]) for (const bFile of [false, true]) {
    const w = left("full", { cap, bFile });
    w.files.flush();
    w.open("a");
    w.files.flush();
    assert.deepStrictEqual([w.files.mode(), w.p.st.focused.at(-1)], ["full", "file:/work/a.go"], cap + " " + bFile);
    w.open("a");
    w.files.flush();
    assert.strictEqual(w.p.st.focused.at(-1), "file:/work/a.go", "its row again");
  }
  const w = left("shell", { cap: 1 });
  w.open("a");
  w.files.flush();
  assert.strictEqual(w.p.st.focused.at(-1), "as1", "beside the panes Files takes no keyboard");
});

test("an unsaved edit: coming back to its session asks nothing and shows it, however the other one was left", () => {
  for (const cap of [1, 4]) for (const files of [false, true]) for (const how of ["agent", "shell", "pane", "pane, then agent"]) {
    const w = boot(null, { rows: [BS1], cap, files });
    w.open("b");
    w.open("a");
    if (how.startsWith("pane")) w.toggleMax();
    if (how !== "pane") w.toggle(how.replace("pane, then ", ""));
    const label = [cap, files, how].join(" · ");
    w.open("b");
    if (cap === 1 && how.startsWith("pane")) w.toggleMax(); // the pane is maximized for both its sessions: Files is opened after that
    w.files.open = true;
    w.files.show("/work/b.go");
    w.files.type("/work/b.go");
    for (let i = 0; i < 2; i++) {
      if (!(cap === 1 && how === "pane")) w.open("a");
      assert.deepStrictEqual([w.files.asks.length, w.files.dirty()], [0, ["/work/b.go"]], label + ": there");
      w.open("b");
      assert.deepStrictEqual([w.files.asks.length, w.files.dirty(), w.files.sid()], [0, ["/work/b.go"], "b"], label + ": and back");
    }
    if (!(cap === 1 && how === "pane")) w.open("a");
    w.run('closeTerminal("a")');
    assert.deepStrictEqual([w.files.asks.length, w.files.dirty(), w.files.sid()], [0, ["/work/b.go"], "b"], label + ": the other one closed");
  }
});

test("an unsaved edit: both panes filled the screen in turn, or the one with the edit goes away: still nothing is asked", () => {
  const w = boot(null, { rows: [BS1] });
  w.open("a");
  w.toggle("agent");
  w.open("b");
  w.files.open = true;
  w.files.show("/work/b.go");
  w.files.type("/work/b.go");
  w.toggle("shell"); // Files goes aside with the edit
  for (let i = 0; i < 2; i++) {
    w.open("a");
    assert.deepStrictEqual([w.half(), w.files.open, w.files.asks.length], ["agent", false, 0]);
    w.open("b");
    assert.deepStrictEqual([w.half(), w.files.open, w.files.asks.length], ["shell", false, 0]);
  }
  w.toggle("shell");
  assert.deepStrictEqual([w.files.sid(), w.files.dirty(), w.files.asks.length], ["b", ["/work/b.go"], 0], "Show both: Files is back with it");
  w.toggle("shell");
  w.run('closeTerminal("b")'); // a is alone, as it was left
  assert.deepStrictEqual([w.half(), w.files.open, w.files.asks.length, w.files.dirty()], ["agent", false, 0, ["/work/b.go"]]);
});

test("the pane that filled the screen goes away, and the one left waits for an answer: its prompt is on screen, and Files is back", () => {
  const w = boot(null, { rows: [BS1] });
  w.open("a");
  w.toggle("shell");
  w.open("b");
  w.files.open = true;
  w.files.show("/work/b.go");
  w.files.type("/work/b.go");
  w.toggle("shell"); // Files goes aside with the edit
  w.row("a", WAITS[0]);
  w.run('closeTerminal("b")');
  assert.deepStrictEqual([answerable(w), w.files.open, w.files.dirty()], [ANSWER, true, ["/work/b.go"]]);
  assert.strictEqual(w.files.asks.length, 1, "it cannot follow to a without letting b's edit go, and says so");
});

test("an unsaved edit: going to a third session still asks, once, and Cancel keeps it", async () => {
  const w = boot(null, { rows: [BS1, { id: "c", name: "gamma", activity: "idle", need: "", claude: true }], cap: 1 });
  w.open("c");
  w.open("a");
  w.toggle("agent");
  w.open("b");
  w.files.open = true;
  w.files.show("/work/b.go");
  w.files.type("/work/b.go");
  w.open("a");
  w.files.answer = false;
  w.open("c");
  await new Promise((r) => setImmediate(r));
  assert.deepStrictEqual([w.files.asks.length, w.files.sid(), w.files.dirty()], [1, "b", ["/work/b.go"]], "Files cannot show c without letting the edit go");
  w.open("b");
  assert.deepStrictEqual([w.files.asks.length, w.files.dirty()], [1, ["/work/b.go"]]);
});

test("an unsaved edit in Full mode, and Cancel: going on to a third session leaves the keyboard in the file, not in what it covers", async () => {
  for (const cap of [1, 4]) for (const forced of [false, true]) for (const to of ["c", "a"]) {
    const w = boot(null, { rows: [BS1, { id: "c", name: "gamma", activity: "idle", need: "", shell_prompt: true }], cap, width: !forced ? undefined : cap === 1 ? 380 : 603 });
    const label = [cap, forced, to].join(" · ");
    for (const id of ["a", "c", "b"]) w.open(id);
    w.files.open = true;
    w.files.show("/work/b.go");
    if (!forced) w.files.full(true);
    w.files.type("/work/b.go");
    w.files.answer = false;
    w.open(to === "c" ? "a" : "c");
    await new Promise((r) => setImmediate(r));
    w.files.flush();
    w.open(to); // no second question
    w.files.flush();
    assert.deepStrictEqual([w.files.asks.length, w.files.mode() !== "", w.files.dirty(), keysAt(w)], [1, true, ["/work/b.go"], "file:/work/b.go"], label);
  }
});

// ---- what comes back takes no keyboard, covers no other prompt, and gives Files back (#489, second round) -----------------
// Where the keyboard is: a terminal's id, "file:<path>", or "" (nowhere: what held it has left the page).
const keysAt = (w) => {
  const at = w.p.doc.activeElement;
  if (!at || !at.isConnected || at === w.p.doc.body) return "";
  const v = w.files.viewers.find((x) => x.el === at);
  const t = ["a", "b", "c", "as1", "bs1"].find((id) => w.tab(id) && w.tab(id).el === at);
  return v ? "file:" + v.path : t || "?";
};
const BY = { "": () => {}, agent: (w) => w.toggle("agent"), shell: (w) => w.toggle("shell"), pane: (w) => w.toggleMax() };

test("a session ends while the person types in a file: the keyboard stays there, and so does the file, whatever comes back beside it", () => {
  for (const cap of [1, 4]) for (const [how, leave] of Object.entries(BY)) for (const end of ['closeTerminal("b")', "removeCell(focusedCell)"]) {
    if (cap === 1 && (how === "pane" || end !== 'closeTerminal("b")')) continue;
    const w = boot(null, { rows: [BS1], cap });
    w.open("b");
    w.open("a");
    leave(w);
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    w.files.type("/work/b.go");
    w.files.viewers.at(-1).focusReader();
    const n = w.p.st.focused.length;
    w.run(end);
    const label = [cap, how, end].join(" · ");
    assert.deepStrictEqual(w.p.st.focused.slice(n), [], label + ": nothing took it");
    assert.deepStrictEqual([keysAt(w), w.files.open, w.files.dirty()], ["file:/work/b.go", true, ["/work/b.go"]], label);
    if (how === "shell" || how === "agent") assert.strictEqual(w.half(), how, label + ": and the half is back beside it");
  }
});

test("a session ends with the keyboard in it: nobody has it until the next click, so what was typed at it does not go to the next one", () => {
  const ends = (how, at, next) => {
    const w = boot(null, { rows: [BS1].concat(next || []), cap: 1 });
    w.open("b");
    if (next) w.run('focusedCell.addTab(new TerminalTab("c", "c"))');
    else w.open("a");
    BY[how](w);
    w.open("b");
    if (at) w.open(at);
    const n = w.p.st.focused.length;
    w.run('closeTerminal("b")');
    return [w.cell().activeTab.id, w.half(), w.p.st.focused.slice(n)];
  };
  assert.deepStrictEqual(ends("", ""), ["a", null, []]);
  assert.deepStrictEqual(ends("", "bs1"), ["a", null, []], "in its docked shell");
  assert.deepStrictEqual(ends("agent", ""), ["a", "agent", []]);
  assert.deepStrictEqual(ends("shell", ""), ["a", "shell", []]);
  assert.deepStrictEqual(ends("shell", "bs1"), ["a", "shell", []]);
  assert.deepStrictEqual(ends("", "", { id: "c", name: "c", activity: "idle", need: "", shell_prompt: true }), ["c", null, []], "a shell with a tab of its own is next");
});

// The server answers seconds after a restart or a new shell was asked for. ask(): it is asked for, with the keyboard where it is;
// the returned answer() is the server's. Every press and key counts (keysHeld), as the page's own listener sees them.
function slowServer(w) {
  w.run("var shellSpawning = new WeakSet(), ACTION_SLOW_TIMEOUT_MS = 1, endedByMe = new Map(), restartedByMe = new Set(), replyDrafts = new Map(), keysSeq = 0; seatSync(lastSessions);"
    + "endedMark = () => {}; restartNotice = () => ''; escOwnedBy = (el) => !!el && el !== document.body && !el.isButton; resolveCellNeighbour = async (c) => ({ id: cellTerminal(c).id });"
    + "currentShellProfile = async () => 'bash'; shellSpawnPlan = () => ({ mode: 'spawn' }); pendingToast = () => () => {};");
  for (const n of ["keysHeld", "restartSessionRun", "spawnShellRun"]) w.run(fnSource("app.js", n));
  const answers = [];
  const slow = (made) => new Promise((r) => answers.push(() => { const s = made(); w.p.ctx.lastSessions = w.p.ctx.lastSessions.filter((x) => x.id !== s.was).concat([s]); r(s); }));
  w.p.ctx.postSessionAction = async (id) => { const s = await slow(() => Object.assign({}, w.p.ctx.lastSessions.find((x) => x.id === id), { id: id + "2", was: id })); return { ok: true, json: async () => s }; };
  w.p.ctx.api = async (url) => slow(() => ({ id: "new", name: "new", parent_id: url.split("/")[3], activity: "idle", need: "" }));
  return async (code, meanwhile) => {
    const done = w.run(code);
    await new Promise((r) => setImmediate(r));
    if (meanwhile) { w.run("keysSeq++"); meanwhile(); }
    const n = w.p.st.focused.length;
    answers.shift()();
    await done;
    return w.p.st.focused.slice(n);
  };
}
const RESTART_B = 'restartSessionRun({ id: "b", name: "beta" })';
const file = (w) => { w.files.open = true; w.files.show("/work/b.go"); w.files.type("/work/b.go"); w.files.flush(); return () => w.files.viewers.at(-1).focusReader(); };

test("a restart or a new shell that is there seconds later has the keyboard, unless the person is typing elsewhere by then", async () => {
  // Nothing was typed since: the new one is where the person wants to be.
  let w = boot(null, { cap: 1 });
  w.open("a");
  w.open("b");
  assert.deepStrictEqual((await slowServer(w)(RESTART_B)).at(-1), "b2");
  assert.strictEqual(w.p.doc.activeElement, w.tab("b2").el);
  w = opened();
  await slowServer(w)("spawnShellRun(focusedCell, 'dock', false)");
  assert.strictEqual(w.p.doc.activeElement, w.tab("new").el);
  assert.ok(!w.tab("new").keysAway, "its socket, when it opens, may give it the keyboard");
  // In a file: it stays there.
  for (const code of [RESTART_B, "spawnShellRun(focusedCell, 'dock', false)"]) {
    w = boot(null, { cap: 1 });
    w.open("a");
    w.open("b");
    const type = file(w);
    await slowServer(w)(code, type);
    assert.deepStrictEqual([keysAt(w), w.files.dirty()], ["file:/work/b.go", ["/work/b.go"]], code);
    assert.strictEqual(w.tab(code === RESTART_B ? "b2" : "new").keysAway, true, "nor does its socket take it when it opens (terminal-tab.js takesKeys)");
  }
  // In the agent beside the new shell: it stays there, and the pane knows it.
  w = opened();
  const agent = w.tab("a").el;
  await slowServer(w)("spawnShellRun(focusedCell, 'dock', false)", () => agent.focus());
  assert.deepStrictEqual([keysAt(w), w.run("focusedTerminal()").id, w.tab("new").el.isConnected], ["a", "a", true]);
  // In a terminal that the new one covers: nobody has it, so nothing typed there runs here.
  w = boot(null, { cap: 1 });
  w.open("b");
  await slowServer(w)(RESTART_B, () => w.open("a"));
  assert.deepStrictEqual([w.p.doc.activeElement === w.p.doc.body, w.tab("b2").el.isConnected, w.tab("a").el.isConnected], [true, true, false]);
  assert.strictEqual(w.tab("b2").keysAway, true);
  // In the ended terminal itself: the new one has taken its place.
  w = boot(null, { cap: 1 });
  w.open("a");
  w.open("b");
  await slowServer(w)(RESTART_B, () => w.tab("b").el.focus());
  assert.strictEqual(w.p.doc.activeElement, w.tab("b2").el);
});

// The "Discard unsaved changes?" question as the page shows it: a modal dialog, so nothing under it can take the keyboard, whose close
// gives it to the focused terminal (shell.js focusTerminal). answer(yes) closes it.
function realAsk(w) {
  const { doc, ctx } = w.p;
  let shut = null;
  const focus = ctx.__focus;
  ctx.__focus = (id) => { if (!shut) focus(id); };
  for (const n of ["shouldRefocusTerminal", "focusTerminal"]) w.run(fnSource("shell.js", n));
  ctx.askConfirm = (q) => new Promise((done) => {
    const d = doc.createElement("dialog");
    const button = doc.createElement("button");
    button.isButton = true;
    d.setAttribute("open", "");
    d.appendChild(button);
    doc.body.appendChild(d);
    w.files.asks.push(q);
    doc.activeElement = button;
    d.addEventListener("close", ctx.focusTerminal);
    shut = (yes) => { shut = null; d.remove(); doc.activeElement = doc.body; d.addEventListener("close", () => done(yes)); d.fire("close"); };
  });
  return async (yes) => { shut(yes); await new Promise((r) => setImmediate(r)); w.files.flush(); };
}

test("a session ends while the person types in its file: Cancel to the question about the edit goes back to the file, not to a terminal", async () => {
  for (const how of ["", "shell"]) for (const yes of [false, true]) {
    const w = boot(null, { rows: [BS1], width: 1600 });
    w.open("a");
    BY[how](w);
    w.open("b");
    const type = file(w);
    const answer = realAsk(w);
    type();
    w.run('closeTerminal("b")');
    const label = [how, yes].join(" · ");
    assert.strictEqual(w.files.asks.length, 1, label);
    await answer(yes);
    assert.deepStrictEqual(w.files.dirty(), yes ? [] : ["/work/b.go"], label);
    if (!yes) assert.strictEqual(keysAt(w), "file:/work/b.go", label);
    else assert.notStrictEqual(keysAt(w), "file:/work/b.go", label); // it has left the dock
  }
  // A restart asks nothing: its files go on with the session, the edit in them too (#495).
  for (const how of ["", "shell"]) {
    const w = boot(null, { rows: [BS1], width: 1600 });
    w.open("a");
    BY[how](w);
    w.open("b");
    const type = file(w), viewer = w.files.viewers.at(-1);
    realAsk(w);
    await slowServer(w)(RESTART_B, type);
    assert.deepStrictEqual([w.files.asks.length, w.files.sid(), w.files.dirty(), keysAt(w)], [0, "b2", ["/work/b.go"], "file:/work/b.go"], how);
    assert.deepStrictEqual([w.files.viewers.at(-1) === viewer, viewer.disposed], [true, false], how);
  }
  // Another session's file, which a restart of the one beside it makes the dock leave.
  let w = boot(null, { rows: [BS1], width: 1600 });
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  w.files.type("/work/a.go");
  w.files.flush();
  let answer = realAsk(w);
  await slowServer(w)('restartSessionRun({ id: "b", name: "beta" })', () => w.files.viewers.at(-1).focusReader());
  assert.strictEqual(w.files.asks.length, 1);
  await answer(false);
  assert.strictEqual(keysAt(w), "file:/work/a.go");
  // Going to another session is the person's own: Cancel keeps the edit, and the keyboard is where they went.
  w = boot(null, { rows: [BS1], width: 1600 });
  w.open("a");
  w.open("b");
  file(w)();
  answer = realAsk(w);
  w.open("a");
  assert.strictEqual(w.files.asks.length, 1);
  await answer(false);
  assert.strictEqual(keysAt(w), "a");
});

test("a restart never gives the keyboard to the session next to it, not even until the new one is there", async () => {
  for (const cap of [1, 4]) {
    const w = boot(null, { cap });
    w.open("a");
    w.open("b");
    const got = await slowServer(w)(RESTART_B);
    assert.deepStrictEqual(got.filter((id) => id !== "b2"), [], "cap " + cap);
    assert.strictEqual(w.p.doc.activeElement, w.tab("b2").el);
  }
});

test("coming back to a session that filled the screen does not hide another pane's prompt", () => {
  const C = { id: "c", name: "gamma", activity: "idle", need: "", claude: true };
  for (const how of ["agent", "shell", "pane"]) for (const who of ["b", "c", null]) {
    const w = boot(null, { rows: [BS1, C] });
    w.open("c");
    w.open("b");
    w.open("a");
    BY[how](w);
    w.open("b");
    if (who) w.row(who, WAITS[0]);
    w.open("a");
    const shown = ["a", "b", "c"].map((id) => w.tab(id).el.isConnected);
    assert.deepStrictEqual([!!w.maxed(), shown], who ? [false, [true, true, true]] : [true, [how !== "shell", false, false]], how + " · " + who);
  }
  // The same, back to a session by a tab of its pane, and when its neighbour there ends.
  for (const back of [(w) => w.cell().activate(w.tab("a")), (w) => w.run('closeTerminal("c")')]) for (const waits of [true, false]) {
    const w = boot(null, { rows: [BS1, C], cap: 1 });
    w.open("c");
    w.open("a");
    w.toggle("agent");
    w.open("c");
    w.run("cap = 4");
    w.open("b");
    w.open("c");
    if (waits) w.row("b", WAITS[0]);
    back(w);
    assert.deepStrictEqual([w.half(), w.tab("b").el.isConnected], waits ? [null, true] : ["agent", false], back + " " + waits);
  }
  // Filling the screen by hand may cover it: that is what was asked for.
  const w = boot(null, { rows: [BS1] });
  w.open("b");
  w.open("a");
  w.row("b", WAITS[0]);
  w.toggle("agent");
  assert.strictEqual(w.half(), "agent");
});

test("Open in new pane shows the agent, also when no pane is made, and when its view was left on Activity", () => {
  const leave = Object.assign({}, LEFT);
  for (const [how, set] of Object.entries(leave)) {
    const w = boot(null, { rows: [BS1], cap: 1 });
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    w.open("a");
    set(w);
    w.open("b");
    w.open("a", { newPane: true });
    assert.deepStrictEqual([w.run("cells").length, answerable(w)], [1, ANSWER], how + ": pane limit");
    assert.strictEqual(w.p.st.toasts.length, 1);
    w.open("b");
    w.run("cap = 4");
    set((w.open("a"), w));
    w.open("b");
    w.open("a", { newPane: true });
    assert.deepStrictEqual([w.run("cells").length, answerable(w)], [2, ANSWER], how + ": in its own pane");
  }
});

test("Files in forced Full mode is put aside for a prompt or something asked for by name: it asks nothing about its edits", () => {
  const AS2 = { id: "as2", name: "as2", parent_id: "a", activity: "idle", need: "" };
  const asked = {
    "a waits, its row": (w) => { w.row("a", WAITS[0]); w.open("a"); },
    "a waits, its tab": (w) => { w.row("a", WAITS[0]); w.p.ctx.__c = w.run("cells").find((c) => c.tabs.includes(w.tab("a"))); w.run('setFocusedCell(__c); __c.activate(terminalTabFor("a"))'); },
    "its shell's row": (w) => w.open("as1"),
    "a new shell": (w) => { w.p.ctx.lastSessions = w.p.ctx.lastSessions.concat([AS2]); w.run('dockShellBesideParent({ id: "as2", name: "as2", parent_id: "a" })'); },
    "its agent": (w) => w.open("a", { agent: true }),
    "Open in new pane": (w) => w.open("a", { newPane: true }),
    Activity: (w) => w.run('openPaneView("a", "activity")'),
  };
  for (const aFile of [false, true]) for (const [what, ask] of Object.entries(asked)) {
    const w = boot(null, { rows: [BS1, { id: "c", name: "gamma", activity: "idle", need: "", claude: true }], width: 603 }); // a 900 px window
    w.open("a");
    if (aFile) { w.files.open = true; w.files.show("/work/a.go"); w.files.open = false; }
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    w.files.type("/work/b.go");
    assert.strictEqual(w.files.mode(), "forced");
    ask(w);
    const label = what + " · " + aFile;
    assert.deepStrictEqual([w.files.asks, w.files.dirty(), w.files.mode()], [[], ["/work/b.go"], ""], label);
    assert.strictEqual(w.cell().activeTab.id, "a", label);
    w.files.width = 1400; // there is room now, and nobody asked to leave b's edit
    for (const again of ["drawerBackLate()", 'openTerminal("a")', 'openTerminal("c")']) {
      w.run(again);
      assert.deepStrictEqual([w.files.asks, w.files.dirty(), w.files.open], [[], ["/work/b.go"], false], label + ": still aside after " + again);
    }
    w.open("b");
    assert.deepStrictEqual([w.files.asks, w.files.dirty(), w.files.sid()], [[], ["/work/b.go"], "b"], label + ": back with its session when there is room");
  }
  const aside = (pin, then) => {
    const w = boot(null, { rows: [BS1], width: 603 });
    w.open("a");
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    w.files.type("/work/b.go");
    if (pin) w.run("drawerState.pinned = true");
    w.open("a", { agent: true });
    w.files.width = 1400;
    w.run(then + "drawerBackLate()");
    return [w.files.sid(), w.files.dirty(), w.files.asks.length];
  };
  assert.deepStrictEqual(aside(false, ""), [null, ["/work/b.go"], 0]);
  assert.deepStrictEqual(aside(true, ""), ["b", ["/work/b.go"], 0], "pinned to b: it stands beside a's pane without a question");
  assert.deepStrictEqual(aside(false, 'closeTerminal("b");'), ["b", ["/work/b.go"], 1], "b is closed: nothing else would bring the edit back, so now it is asked about");
  // b is gone and there is still no room: its edit comes back over the panes with the next session the person goes to, and is asked about.
  for (const last of ["a", "c"]) {
    const w = boot(null, { rows: [BS1, { id: "c", name: "gamma", activity: "idle", need: "", claude: true }], width: 603 });
    for (const id of ["c", "a", "b"]) w.open(id);
    w.files.open = true;
    w.files.show("/work/b.go");
    w.files.type("/work/b.go");
    w.row("a", WAITS[0]);
    w.open("a");
    w.run('closeTerminal("b")');
    w.open("a");
    assert.deepStrictEqual([answerable(w), w.files.open, w.files.dirty(), w.files.asks], [ANSWER, false, ["/work/b.go"], []], "not over a prompt");
    w.open("c");
    assert.deepStrictEqual([w.cell().activeTab.id, w.files.open], ["c", false], "nor over one beside the session the person goes to");
    w.row("a", { activity: "working", need: "", attention: "", ask: "" });
    w.run("drawerBackLate()");
    assert.strictEqual(w.files.open, false, "nor for a press in a pane");
    w.open(last);
    assert.deepStrictEqual([w.files.mode(), w.files.dirty(), w.files.asks.length], ["forced", ["/work/b.go"], 1], last);
  }
  // The same with b still open: going back to it while a waits beside it does not cover the prompt.
  const still = boot(null, { rows: [BS1], width: 603 });
  still.open("a");
  still.open("b");
  still.files.open = true;
  still.files.show("/work/b.go");
  still.files.type("/work/b.go");
  still.row("a", WAITS[0]);
  still.open("a");
  still.open("b");
  assert.deepStrictEqual([still.cell().activeTab.id, still.files.open, still.files.dirty(), still.files.asks], ["b", false, ["/work/b.go"], []]);
  still.row("a", { activity: "working", need: "", attention: "", ask: "" });
  still.open("b");
  assert.deepStrictEqual([still.files.mode(), still.files.dirty(), still.files.asks], ["forced", ["/work/b.go"], []], "and once a has its answer, it is back");
  // A shell that is docked now is in no pane of its own, so it never comes to the front: its edit does not wait for that.
  const sh = boot(null, { rows: [BS1, AS2], width: 603 });
  sh.open("a");
  sh.run('focusedCell.addTab(new TerminalTab("as2", "as2"))');
  sh.files.open = true;
  sh.files.show("/work/s.go");
  sh.files.type("/work/s.go");
  assert.strictEqual(sh.files.sid(), "as2");
  sh.open("a", { agent: true });
  sh.run('focusedCell.detachTab(terminalTabFor("as2")); dockShellBesideParent({ id: "as2", name: "as2", parent_id: "a" })');
  sh.files.width = 1400;
  sh.run("drawerBackLate()");
  assert.deepStrictEqual([sh.run('!!dockHolding("as2")'), sh.files.open, sh.files.dirty(), sh.files.asks.length], [true, true, ["/work/s.go"], 1]);
  // A session that is only opened, and shows its files there, still asks: they cannot be shown without letting the edit go.
  const w = boot(null, { rows: [BS1], width: 603 });
  w.open("a");
  w.open("b");
  w.files.open = true;
  w.files.show("/work/b.go");
  w.files.type("/work/b.go");
  w.open("a");
  assert.strictEqual(w.files.asks.length, 1);
});

test("Files put aside for a prompt counts as open: a reload in a window with room for it brings it back", () => {
  for (const edit of [false, true]) {
    const ls = storage();
    const w = boot(ls, { rows: [BS1], width: 603, dockStore: true });
    w.open("a");
    w.files.open = true;
    w.files.show("/work/a.go"); // so that Files needs the whole room on a too
    w.files.open = false;
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    if (edit) w.files.type("/work/b.go"); // dockGiveWay's way out; without one: dockUncover's
    w.row("a", WAITS[0]);
    w.open("a");
    assert.strictEqual(w.files.open, false);
    w.flush();
    w.run("dockSaveNow()");
    const w2 = boot(ls, { rows: [BS1], dockStore: true, width: 1400 });
    w2.run("dockReopen()");
    assert.strictEqual(w2.files.open, true, "edit: " + edit);
  }
});

test("Files put aside for a prompt is back with the next session that has room for it, by its row, its tab or a press in its pane", () => {
  const go = {
    row: (w, id) => w.open(id),
    tab: (w, id) => w.run("cells").find((c) => c.tabs.includes(w.tab(id))).pick(w.tab(id)),
    press: (w, id) => { const el = w.run("cells").find((c) => c.tabs.includes(w.tab(id))).el; el.fire("mousedown"); el.fire("click"); },
  };
  for (const cap of [1, 4]) for (const [by, to] of Object.entries(go)) {
    if (cap === 1 && by === "press") continue;
    const w = boot(null, { rows: [BS1], cap, width: cap === 1 ? 380 : 603 });
    w.open("a");
    w.files.open = true;
    w.files.show("/work/a.go");
    assert.strictEqual(w.files.mode(), "forced", "no room for both");
    w.open("b");
    assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["b", ""], "b has no file: its tree fits");
    w.row("a", WAITS[0]);
    to(w, "a");
    assert.deepStrictEqual([w.files.open, w.files.mode()], [false, ""], by);
    to(w, "b");
    assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["b", ""], cap + " · " + by + ": as b was left");
  }
});

test("a window with no room for both: a session that Files stood over is so again when the person goes back to it, not for a press in its pane", () => {
  const ways = { // what puts Files aside on a
    asks: (w) => w.row("a", WAITS[0]),
    half: (w) => w.toggle("agent"),
    pane: (w) => w.toggleMax(),
  };
  const go = {
    row: (w, id) => w.open(id),
    tab: (w, id) => w.run("cells").find((c) => c.tabs.includes(w.tab(id))).pick(w.tab(id)),
  };
  for (const cap of [1, 4]) for (const [why, leave] of Object.entries(ways)) for (const [by, to] of Object.entries(go)) for (const edit of [false, true]) {
    if (by === "tab" && (cap === 4 || edit) && why !== "asks") continue; // a press in its pane fills no screen
    if (cap === 1 && why === "pane") continue;
    const w = boot(null, { rows: [BS1], cap, width: cap === 1 ? 380 : 603 });
    const label = [cap, why, by, edit].join(" · ");
    w.open("a");
    w.files.open = true;
    w.files.show("/work/a.go");
    w.files.open = false;
    if (why !== "asks") leave(w);
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    if (edit) w.files.type("/work/b.go");
    assert.strictEqual(w.files.mode(), "forced", label);
    w.files.flush();
    if (why === "asks") leave(w);
    if (by === "tab" && edit) w.open("a"); else to(w, "a"); // a tab in front of an edit is asked about, as ever, unless a waits
    assert.deepStrictEqual([w.files.open, w.files.asks], [false, []], label);
    if (why === "asks") { // a has its answer, and its row is clicked again: nothing comes up over it
      w.row("a", { activity: "working", need: "", attention: "", ask: "" });
      w.open("a");
      assert.strictEqual(w.files.open, false, label);
      if (cap === 4) { // a press in b's pane is one on its terminal
        const el = w.run("cells").find((c) => c.tabs.includes(w.tab("b"))).el;
        el.fire("mousedown");
        el.fire("click");
        w.run("drawerBackLate()"); // the window changed size, and there is still no room
        assert.deepStrictEqual([w.cell().activeTab.id, w.files.open], ["b", false], label);
        w.open("a");
      }
    }
    w.files.flush();
    to(w, "b");
    assert.deepStrictEqual([w.files.sid(), w.files.mode(), w.files.dirty(), w.files.asks], ["b", "forced", edit ? ["/work/b.go"] : [], []], label);
    w.files.flush();
    assert.strictEqual(w.p.st.focused.at(-1), "file:/work/b.go", label + ": with the keyboard, not the terminal under it");
  }
  assert.match(src("app.js"), /addEventListener\("resize", \(\) => drawerBackLate\(\)\)/, "never with the event for `went`");
  // Asked for by name, or waiting itself: its terminal stays on screen.
  for (const last of [(w) => w.open("b", { agent: true }), (w) => { w.row("b", WAITS[0]); w.open("b"); }, (w) => w.open("bs1")]) {
    const w = boot(null, { rows: [BS1], width: 603 });
    w.open("a");
    w.toggle("agent");
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    w.open("a");
    last(w);
    assert.strictEqual(w.files.mode(), "");
  }
  // Aside for a's prompt already when c, which had filled the screen, is gone back to: c does not cover the prompt, and neither does Files.
  const w = boot(null, { rows: [BS1, { id: "c", name: "gamma", activity: "idle", need: "", claude: true }], width: 603 });
  for (const id of ["a", "c", "b"]) {
    w.open(id);
    w.files.open = true;
    w.files.show(`/work/${id}.go`);
    if (id === "b") break;
    w.files.open = false;
    if (id === "c") w.toggleMax();
  }
  assert.strictEqual(w.files.mode(), "forced");
  w.row("a", WAITS[0]);
  w.open("a");
  assert.strictEqual(w.files.open, false, "aside for a");
  w.open("c");
  assert.deepStrictEqual([w.cell().activeTab.id, w.run("!!currentMaximized()"), w.files.open], ["c", false, false]);
});

test("Full mode is back with its session after one that fills the screen was visited, and never by Restore", () => {
  for (const cap of [1, 4]) for (const how of ["agent", "shell", "pane"]) {
    if (cap === 1 && how === "pane") continue;
    const w = boot(null, { rows: [BS1], cap });
    w.open("a");
    BY[how](w);
    w.open("b");
    w.files.open = true;
    w.files.show("/work/b.go");
    w.files.full(true);
    for (let i = 0; i < 2; i++) {
      w.open("a");
      assert.deepStrictEqual([!!w.maxed(), w.files.open], [true, false], [cap, how, i].join(" · "));
      w.open("b");
      assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["b", "full"], [cap, how, i].join(" · "));
    }
    w.open("a");
    if (how === "pane") w.toggleMax(); else w.toggle(how); // Restore, on a
    assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["a", ""]);
    w.open("b");
    assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["b", "full"], "it is b that was in Full mode");
  }
  const w = boot(null, { rows: [BS1] });
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  w.files.full(true);
  w.toggle("agent"); // the shortcut, from Full mode
  w.toggle("agent");
  assert.deepStrictEqual([w.files.sid(), w.files.mode()], ["a", ""], "filled the screen by hand: Restore shows the panes");
  // A press in the pane while Files waits for room: Full does not come back over it.
  for (const press of [false, true]) {
    const n = boot(null, { rows: [BS1], width: 1400 });
    n.open("a");
    n.files.open = true;
    n.files.show("/work/a.go"); // which needs the room too
    n.files.open = false;
    n.toggle("agent");
    n.open("b");
    n.files.open = true;
    n.files.show("/work/b.go");
    n.files.full(true);
    n.open("a");
    n.files.width = 603;
    n.toggle("agent");
    n.run('setFocusedCell(cells.find((c) => cellTerminal(c).id === "b"))');
    assert.strictEqual(n.files.open, false, "no room for it");
    if (press) n.cell()._press();
    n.files.width = 1400;
    n.run("drawerBackLate()");
    assert.deepStrictEqual([n.files.sid(), n.files.mode()], ["b", press ? "" : "full"], "press " + press);
  }
});

test("a dialog that closes gives the keyboard to the file that covers the panes, not to the terminal under it", () => {
  const w = opened();
  for (const f of ["shouldRefocusTerminal", "focusTerminal"]) w.run(fnSource("shell.js", f));
  w.files.open = true;
  w.files.show("/work/a.go");
  w.files.flush();
  w.run("focusTerminal()");
  w.files.flush();
  assert.strictEqual(w.p.st.focused.at(-1), "a", "Files is beside it");
  w.files.full(true);
  w.run("focusTerminal()");
  w.files.flush();
  assert.strictEqual(w.p.st.focused.at(-1), "file:/work/a.go");
});

test("a phone paints its header, chips and answer strip again as soon as another session is in front, however that came about", () => {
  const w = boot(null, { rows: [BS1] });
  w.open("b");
  w.open("a"); // two panes, from a wide window
  w.p.phone("terminal");
  const seen = [];
  w.p.ctx.renderMobileChips = () => { const t = w.run("focusedTab()"); seen.push(t ? t.id : null); };
  const painted = (what, id, does) => {
    seen.length = 0;
    does();
    assert.strictEqual(seen.at(-1), id, what);
    assert.strictEqual(w.run("focusedTab()").id, id, what);
  };
  painted("its row", "b", () => w.open("b"));
  painted("its shell's row", "as1", () => w.open("as1"));
  painted("a session that was not open", "bs1", () => w.open("bs1"));
  painted("the one in front ends", "b", () => w.run('closeTerminal("bs1")'));
  painted("one pane is picked", "b", () => w.run("applyCap(1)"));
  w.p.width(1280);
  seen.length = 0;
  w.open("a");
  assert.deepStrictEqual(seen, [], "the desktop has none of the three");
});

// ---- looked at (UI slice B) -------------------------------------------------------------------------------------
test("lookedAtIds: only a session really shown in a focused, visible window; a file over the terminal hides it", () => {
  const w = opened();
  const doc = w.p.ctx.document;
  doc.hasFocus = () => true;
  const looked = () => [...w.run("lookedAtIds()")];
  assert.deepStrictEqual(looked(), ["a"]);
  doc.hasFocus = () => false;
  assert.deepStrictEqual(looked(), [], "a window in the background looks at nothing");
  doc.hasFocus = () => true;
  doc.hidden = true;
  assert.deepStrictEqual(looked(), []);
  doc.hidden = false;
  w.p.ctx.currentPage = () => "settings";
  assert.deepStrictEqual(looked(), []);
  delete w.p.ctx.currentPage;
  w.toggle("shell");
  assert.deepStrictEqual(looked(), [], "behind its strip");
  w.toggle("shell");
  w.toggle("agent");
  assert.deepStrictEqual(looked(), ["a"]);
  w.toggle("agent");
  // A file viewer tab is in front: the chime and the chip still count the pane's agent, the unread mark does not.
  w.run("focusedCell.activeTab = { kind: 'viewer', el: document.createElement('div') }; focusedCell._lastTerm = terminalTabFor('a');");
  assert.deepStrictEqual(w.visible(), ["a"]);
  assert.deepStrictEqual(looked(), []);
});

test("lookedAtIds: Files in Full mode covers the panes, so nothing behind it is looked at; leaving Full mode looks again", () => {
  const w = opened();
  const doc = w.p.ctx.document;
  doc.hasFocus = () => true;
  const looked = () => [...w.run("lookedAtIds()")];
  const get = doc.getElementById;
  const dr = { hidden: false, dataset: { max: "1" } };
  doc.getElementById = (id) => (id === "drawer" ? dr : get.call(doc, id));
  assert.deepStrictEqual(looked(), []);
  delete dr.dataset.max;
  assert.deepStrictEqual(looked(), ["a"], "beside the panes it hides nothing");
  dr.dataset.max = "1"; dr.hidden = true;
  assert.deepStrictEqual(looked(), ["a"], "closed");
  doc.getElementById = get;

  const app = src("app.js");
  const from = app.indexOf("function paintDrawerMax(");
  let n = 0;
  const box = { $: (id) => (id === "drawer" ? dr : null), seenLooked: () => n++ };
  require("node:vm").runInNewContext(app.slice(from, app.indexOf("\n}", from) + 2), box);
  delete dr.dataset.max;
  box.paintDrawerMax(false, false);
  assert.strictEqual(n, 0, "it was not in Full mode");
  box.paintDrawerMax(true, false);
  assert.strictEqual(n, 0);
  box.paintDrawerMax(false, false);
  assert.strictEqual(n, 1);
});
