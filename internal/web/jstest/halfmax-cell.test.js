"use strict";
// A maximized half of a pane (UI slice A): the agent, or the shell docked with it, takes all the room and a strip stands in for
// the other. Runs on insertpage.js's page: the REAL tabs.js, layout.js, shelldock.js, halfmax.js, deskshell.js, attention.js,
// insertdecision.js. Stood in: the terminals, the header and dock-bar markup, and the Files dock, which here is a flag with the
// two calls tabs.js makes of it (drawerAside / drawerBack; dock-layout.test.js and dock-tabs-dom.test.js run the real ones).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { page } = require("./insertpage.js");
const src = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

function storage() {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
}
// What the strips read, in the page's own order; layout.js last, as tabs.js reads the stored layout while it loads.
const BEFORE = ["attention.js", "activity.js", "tier.js", "sessionrow.js", "claudemark.js", "shellnest.js", "shortcuts.js", "deskshell.js", "layout.js"];
const ROWS = () => [
  { id: "a", name: "alpha", activity: "working", need: "", claude: true },
  { id: "b", name: "beta", activity: "working", need: "", claude: true },
  { id: "as1", name: "as1", parent_id: "a", activity: "idle", need: "" },
];
const BS1 = { id: "bs1", name: "bs1", parent_id: "b", activity: "idle", need: "" };

// boot: a page on `ls`, restored as restoreBoot does. Session a has one shell, as1, which docks with it.
function boot(ls, opts) {
  const o = opts || {};
  const files = { open: !!o.files, sid: "a", back: [] };
  const p = page({
    localStorage: ls || storage(), setTimeout: () => 1, clearTimeout() {},
    drawerAside: () => { if (!files.open) return null; files.open = false; return { sid: files.sid, pinned: false }; },
    drawerBack: (f) => { files.back.push(f); if (f) files.open = true; },
    positionDrawer() {},
  }, { before: BEFORE });
  // As the real TerminalTab: shown means fitted and given the keyboard. Counted, so a hidden half that is refitted is seen.
  p.run("TerminalTab.prototype.fit = function () { this.fits = (this.fits || 0) + 1; };"
    + "TerminalTab.prototype.onShow = function () { this.fit(); this.grabFocus(); };");
  p.ctx.lastSessions = ROWS().concat(o.rows || []);
  p.run("cap = " + (o.cap || 4) + "; shellDocksRestore(lastSessions); restoreLayout(lastSessions);");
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
    w.open("a");
    if (start === "pane") w.toggleMax(); else w.toggle(start);
    w.open("b"); // and one that is open already
    assert.strictEqual(w.maxed(), null, start);
    assert.strictEqual(w.tab("b").el.isConnected, true);
  }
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
  w.toggleMax();
  assert.deepStrictEqual(w.files.back, [true]);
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
