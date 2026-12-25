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
const { addFiles } = require("./filespage.js");
const src = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

function storage() {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
}
// What the strips read, in the page's own order; layout.js last, as tabs.js reads the stored layout while it loads.
const BEFORE = ["attention.js", "activity.js", "tier.js", "sessionrow.js", "claudemark.js", "shortcuts.js", "deskshell.js", "layout.js"];
const ROWS = () => [
  { id: "a", name: "alpha", activity: "working", need: "", claude: true },
  { id: "b", name: "beta", activity: "working", need: "", claude: true },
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
  w.run('closeTerminal("b")');
  assert.deepStrictEqual([w.half(), ...w.seen()], ["shell", false, true]);
  assert.strictEqual(w.p.st.focused.at(-1), "as1");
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
    assert.strictEqual(w.files.mode(), "full", "b was left in Full, and is again");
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
