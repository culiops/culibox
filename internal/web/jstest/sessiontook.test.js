"use strict";
// #495: a session that was started again goes on where the old one was: the pane, the tab's place, the front tab, the focus, the sizes, the
// maximized half, the docked shells, the files. Runs on insertpage.js's page: the REAL sessionseat.js, tabs.js, layout.js, shelldock.js,
// halfmax.js, and the real Files dock (filespage.js). Stood in: the terminals (their own part is sessionterm.test.js) and the editor.
const test = require("node:test");
const assert = require("node:assert");
const { page } = require("./insertpage.js");
const { addFiles, fnSource } = require("./filespage.js");

const plain = (o) => JSON.parse(JSON.stringify(o));
const tick = () => new Promise((r) => setImmediate(r));
const BEFORE = ["attention.js", "activity.js", "tier.js", "sessionrow.js", "claudemark.js", "shortcuts.js", "deskshell.js", "layout.js"];

function storage() {
  const m = new Map();
  return { m, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
}

// What the page says on console.error: seatTry goes on after a part that fails, so a test would pass on a page that did half of it.
const errors = [];
test.afterEach(() => { assert.deepEqual(errors.splice(0), []); });
const said = Object.assign({}, console, { error: (...a) => { errors.push(a.map((x) => (x && x.stack) || String(x)).join(" ")); } });

const T0 = Date.parse("2026-12-30T08:00:00Z");
const row = (id, over) => Object.assign({ id, name: id, activity: "working", need: "", claude: true, seat: id + "@1", created: new Date(T0).toISOString() }, over);
const shell = (id, of, over) => row(id, Object.assign({ claude: false, activity: "idle", parent_id: of, parent_seat: of + "@1" }, over));
// again: the row of the session that `was` was started again as.
const again = (was, id, over) => Object.assign({}, was, { id, created: new Date(Date.parse(was.created) + 3600000).toISOString() }, over);
const A = row("a"), B = row("b"), C = row("c"), AS1 = shell("as1", "a"), AS2 = shell("as2", "a");
const A2 = again(A, "a2"), B2 = again(B, "b2");
const of = (s, p) => Object.assign({}, s, { parent_id: p });

// boot: a page loaded on `ls` with the session list `list`, as app.js's restoreBoot does it. poll(list): the next list.
function boot(ls, list, opts) {
  const o = opts || {};
  const p = page({ console: said, localStorage: ls, setTimeout: () => 1, clearTimeout() {} }, { before: BEFORE });
  const files = addFiles(p, { width: 1600 });
  p.ctx.drawerStorage = () => ls;
  p.run("TerminalTab.prototype.onShow = function () { this.grabFocus(); }; var replyDrafts = new Map();");
  const poll = (l) => { p.ctx.lastSessions = plain(l); p.run("seatSync(lastSessions)"); };
  p.run("cap = " + (o.cap || 4));
  if (o.phone) p.phone();
  poll(list);
  p.run("dockRestore(lastSessions); shellDocksRestore(lastSessions); restoreLayout(lastSessions); dockReopen();");
  const q = JSON.stringify;
  const w = {
    p, files, poll, run: p.run,
    open: (id, x) => p.run("openTerminal(" + q(id) + ", " + q(id) + (x ? ", " + q(x) : "") + ")"),
    cell: () => p.run("focusedCell"),
    tab: (id) => p.run("terminalTabFor(" + q(id) + ")"),
    toggle: (half) => p.run("toggleHalf(focusedCell, " + q(half) + ")"),
    flush: () => { files.flush(); p.run("saveLayoutNow(); shellDocksSaveNow(); if (typeof dockSaveNow === 'function') dockSaveNow();"); },
    // What is on the page: each pane's tabs (the front one starred), its docked shells, side and size; the pane in focus; what is maximized.
    now: () => plain(p.run(`({
      panes: cells.map((c) => c.tabs.map((t) => (t.kind === "terminal" ? t.id : t.path) + (t === c.activeTab ? "*" : "")).join(" ")),
      docks: cells.map((c) => (c.dock ? c.dock.ids.join(" ") + " " + c.dock.active + " " + c.dock.placement + " " + c.dock.ratio + (c.dock.hidden ? " hidden" : "") : "")),
      shown: cells.map((c) => (c._shownShell() || {}).id || ""),
      focus: cells.indexOf(focusedCell), keys: (focusedTerminal() || {}).id || null,
      max: maximized ? cells.indexOf(maximized) : null, half: cells.map((c) => halfOf(c) || "").join(","),
    })`)),
  };
  return w;
}
const renamed = (o, map) => JSON.parse(Object.entries(map).reduce((s, [a, b]) => s.replace(new RegExp("(?<=[\" ])" + a + "(?=[\" *])", "g"), b), JSON.stringify(o)));

// Three panes: b behind c in the first; a with its shells right of it, 0.6 wide, the second one in front; the third is the focused one or not.
function three(ls, list, o) {
  const w = boot(ls || storage(), list || [A, B, C, row("d"), AS1, AS2], o);
  w.open("b");
  w.open("a");
  w.cell().setDockPlacement("right");
  w.cell().setDockRatio(0.6);
  w.cell().activateShell("as2");
  w.open("d");
  return w;
}

test("a poll that names the new sessions: every pane, tab, size, dock and the focus stay, under the new numbers", () => {
  const w = three();
  const was = w.now();
  assert.deepStrictEqual(was, { panes: ["b*", "a*", "d*"], docks: ["", "as1 as2 as2 right 0.6", ""], shown: ["", "as2", ""], focus: 2, keys: "d", max: null, half: ",," });
  const tabs = ["a", "b", "as1", "as2"].map(w.tab);
  const cells = plain(w.run("cells.map((c, i) => (c.mark = i))"));
  w.poll([A2, B2, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual(w.now(), renamed(was, { a: "a2", b: "b2" }));
  assert.deepStrictEqual(plain(w.run("cells.map((c) => c.mark)")), cells, "the panes themselves are the same");
  assert.ok(["a2", "b2", "as1", "as2"].map(w.tab).every((t, i) => t === tabs[i] && !t.disposed), "and so are the terminals");
  assert.deepStrictEqual(plain(tabs.map((t) => t.went)), [["take a2", "on"], ["take b2", "on"], [], []], "each goes on once; a shell that kept running is left alone");
  assert.deepStrictEqual([w.tab("a"), w.tab("b")], [null, null]);
  // What is stored is under the new numbers too, so a reload shows the same.
  w.flush();
});

test("a reload after the restart shows what a page that stayed open shows, also when the page was away during it", () => {
  for (const away of [false, true]) {
    const ls = storage();
    const w = three(ls);
    const want = renamed(w.now(), { a: "a2", b: "b2" });
    const list = [A2, B2, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
    if (!away) w.poll(list);
    w.flush();
    assert.deepStrictEqual(boot(ls, list).now(), want, away ? "away" : "open");
  }
});

const ASKS = { activity: "waiting", need: "resume", attention: "block" };
const stop = (s, over) => Object.assign({}, s, { exited: true, status: "exited", activity: "stopped", stopped: true, need: "" }, over);
const LIST2 = [A2, B2, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];

test("a page loaded while every session is stopped keeps the panes, and shows them all again after Reopen all", () => {
  for (const half of ["", "agent", "shell"]) {
    const ls = storage();
    const w = three(ls);
    w.open("a");
    if (half) w.toggle(half);
    w.flush();
    const was = w.now();
    const stopped = [A, B, C, row("d"), AS1, AS2].map((s) => stop(s));
    const x = boot(ls, stopped);
    assert.deepStrictEqual(x.now(), was, "stopped, " + (half || "whole"));
    x.flush();
    const y = boot(ls, stopped); // and once more: what the first load stored is whole too
    assert.deepStrictEqual(y.now(), was, "a second load");
    // Reopen all: one after another, the shells after their agent.
    y.poll([A2, stop(B), stop(C), stop(row("d")), stop(of(AS1, "a2")), stop(of(AS2, "a2"))]);
    y.poll([A2, B2, again(C, "c2"), again(row("d"), "d2"), again(of(AS1, "a2"), "as7"), again(of(AS2, "a2"), "as8")]);
    assert.deepStrictEqual(y.now(), renamed(was, { a: "a2", b: "b2", d: "d2", as1: "as7", as2: "as8" }), "opened again, " + (half || "whole"));
  }
});

test("a session that could not be opened again keeps its place until it is opened or ended; one that ended by itself has none", () => {
  const ls = storage();
  const w = three(ls);
  w.flush();
  const list = [A2, stop(B), of(AS1, "a2"), of(AS2, "a2"), Object.assign(row("d"), { exited: true, status: "exited" })];
  const x = boot(ls, list);
  assert.deepStrictEqual(x.now().panes, ["b*", "a2*"], "b is stopped, d has exited");
  x.flush();
  const y = boot(ls, [A2, B2, of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual(y.now().panes, ["b2*", "a2*"]);
  y.flush();
  assert.deepStrictEqual(boot(ls, [A2, of(AS1, "a2"), of(AS2, "a2")]).now().panes, ["a2*"], "ended by the person: off the list");
});

test("a page load never puts what was maximized over a session that waits for an answer; Files comes back as without it", () => {
  const asks = { activity: "waiting", need: "ask", attention: "block" };
  const load = (how, list, files) => {
    const ls = storage();
    const w = three(ls);
    w.open("a");
    if (files) { w.files.open = true; w.files.show("/work/a.go"); }
    if (how.startsWith("pane")) w.run("toggleMax(focusedCell)");
    if (how !== "pane") w.toggle(how.replace("pane+", ""));
    w.flush();
    const x = boot(ls, list);
    return [x.now().max, x.now().half, x.files.open];
  };
  const waits = [Object.assign({}, A, asks), B, C, row("d"), AS1, AS2], other = [A, Object.assign({}, B, asks), C, row("d"), AS1, AS2], none = [A, B, C, row("d"), AS1, AS2];
  assert.deepStrictEqual(load("shell", none, true), [1, ",shell,", false], "nobody waits: as it was left");
  assert.deepStrictEqual(load("shell", waits, true), [null, ",,", true], "both halves, and Files beside them");
  assert.deepStrictEqual(load("shell", waits, false), [null, ",,", false]);
  assert.deepStrictEqual(load("agent", waits, false), [1, ",agent,", false], "the agent's own half hides nothing");
  assert.deepStrictEqual(load("pane", waits, false), [1, ",,", false]);
  assert.deepStrictEqual(load("pane+shell", waits, false), [1, ",,", false], "one step back: the pane as a whole");
  assert.deepStrictEqual(load("pane+shell", [waits[0], other[1], C, row("d"), AS1, AS2], false), [null, ",,", false], "both wait: both are on screen");
  for (const how of ["shell", "agent", "pane"]) assert.deepStrictEqual(load(how, other, true), [null, ",,", true], how + ": b's prompt would be off the screen");
});

test("a shell's half that came back gives way when its agent asks for the first time; one the person makes after that stays", () => {
  const asks = { activity: "waiting", need: "resume", attention: "block" };
  const list = (over) => [Object.assign({}, A2, over), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  const ls = storage();
  const w = three(ls);
  w.open("a");
  w.toggle("shell");
  w.flush();
  for (const x of [w, boot(ls, list())]) { // the page stayed open; it was loaded after Reopen all
    const ask = (over) => { x.poll(list(over)); x.run("keptAsk()"); return x.now().half; };
    const n = () => x.p.st.focused.length;
    assert.strictEqual(ask(), ",shell,");
    const was = n();
    assert.strictEqual(ask(asks), ",,", "it starts with a question");
    assert.strictEqual(n(), was, "the keyboard stays where it is");
    x.toggle("shell");
    assert.strictEqual(ask(asks), ",shell,", "made by hand now");
    ask({});
    assert.strictEqual(ask(asks), ",shell,");
  }
  // Made by hand again before the first question: the person's own.
  const y = boot(ls, list());
  y.toggle("shell"); // both
  y.toggle("shell");
  y.poll(list(asks));
  y.run("keptAsk()");
  assert.strictEqual(y.now().half, ",shell,");
});

test("a pane that a page load maximized while the others were stopped gives way to the first question of one of them", () => {
  const list = (b) => [A2, Object.assign({}, B2, b), C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  const load = (how) => {
    const ls = storage(), w = three(ls);
    w.open("a");
    if (how === "pane") w.run("toggleMax(focusedCell)"); else w.toggle(how);
    w.flush();
    return boot(ls, [A, B, C, row("d"), AS1, AS2].map((s) => stop(s)));
  };
  const ask = (x, b) => { x.poll(list(b)); x.run("keptAsk()"); return x.now().max; };
  for (const how of ["pane", "agent", "shell"]) {
    const x = load(how);
    assert.strictEqual(ask(x), 1, how);
    assert.strictEqual(ask(x, ASKS), null, how + ": b2 is on the screen");
    // The page was loaded while b ran, and did not wait: a question that comes later is said beside the panes, as always.
    const ls = storage(), z = three(ls);
    z.open("a");
    if (how === "pane") z.run("toggleMax(focusedCell)"); else z.toggle(how);
    z.flush();
    assert.strictEqual(ask(boot(ls, [A, B, C, row("d"), AS1, AS2]), ASKS), 1, how + ", loaded while it ran");
    // Made by hand since: the person's own.
    const y = load(how);
    ask(y);
    y.run("maxEnd(true); toggleMax(cells[1])");
    assert.strictEqual(ask(y, ASKS), 1, how + ", by hand");
  }
});

test("Files in Full mode gives way to the first question too, and only to that one", () => {
  const w = three(), list = (a) => [Object.assign({}, A2, a), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  w.files.full(true);
  const ask = (a) => { w.poll(list(a)); w.run("keptAsk()"); return [w.files.open, w.files.mode()]; };
  assert.deepStrictEqual(ask(), [true, "full"]);
  assert.deepStrictEqual(ask(ASKS), [true, ""], "beside the terminal");
  w.files.full(true);
  assert.deepStrictEqual(ask(ASKS), [true, "full"], "by hand");
});

test("Files that stands over the panes for want of room gives way to the first question when the person stops typing in it", () => {
  const w = three(), list = (a) => [Object.assign({}, A2, a), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  w.files.width = 700;
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  w.run("positionDrawer()");
  const ask = (a) => { w.poll(list(a)); w.run("keptAsk()"); return [w.files.open, w.files.mode()]; };
  const over = ask();
  assert.strictEqual(over[0], true);
  assert.match(over[1], /forced/);
  w.files.viewers.at(-1).focusReader();
  assert.strictEqual(w.run("filesHasKeys()"), true);
  assert.deepStrictEqual([ask(ASKS), ask(ASKS)], [over, over], "not under their hands");
  w.p.doc.activeElement = w.p.doc.body;
  assert.strictEqual(ask(ASKS)[0], false);
});

test("a first question that was answered before Files gave way is over: the next one is an ordinary one", () => {
  const w = three(), list = (a) => [Object.assign({}, A2, a), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  w.files.width = 700;
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  w.run("positionDrawer()");
  const ask = (a) => { w.poll(list(a)); w.run("keptAsk()"); return w.run("cells[1].view"); };
  ask();
  w.files.viewers.at(-1).focusReader();
  ask(ASKS);
  ask({}); // answered in another window
  w.p.doc.activeElement = w.p.doc.body;
  w.files.open = false;
  w.run('openPaneView("a2", "activity")');
  assert.deepStrictEqual([ask({}), ask(ASKS)], ["activity", "activity"]);
});

test("the keyboard is still where the person types after the panes are drawn again", () => {
  const w = three(), list = (a) => [Object.assign({}, A2, a), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  w.open("a");
  w.toggle("shell");
  // As in a browser: an element that is moved in the page loses the keyboard.
  const c = w.run("cells[1]"), doc = w.p.doc, shell = w.tab("as2").el;
  const put = c.body.replaceChildren.bind(c.body);
  let moved = 0;
  c.body.replaceChildren = (...kids) => { if (doc.activeElement === shell) { moved++; doc.activeElement = doc.body; } return put(...kids); };
  shell.focus = () => { doc.activeElement = shell; };
  shell.focus();
  w.poll(list());
  assert.strictEqual(doc.activeElement, shell, "the names changed");
  w.poll(list(ASKS));
  w.run("keptAsk()");
  assert.deepStrictEqual([w.now().half, moved > 0, doc.activeElement === shell], [",,", true, true]);
});

test("another page of the browser that only polls stores nothing over what this one has", () => {
  const ls = storage(), list = [A, B, C, row("d"), AS1, AS2], after = [A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  const other = boot(ls, list); // open in the background since before
  other.open("a");
  other.flush();
  const w = three(ls);
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  w.flush();
  w.poll(after);
  w.flush();
  const kept = [...ls.m];
  const armed = () => other.run("[unsaved, saveTimer !== null, shellDocksDirty.size, dockUnsaved]");
  assert.deepStrictEqual(plain(armed()), [false, false, 0, false], "nothing of its own to store");
  other.poll(after);
  assert.deepStrictEqual(plain(armed()), [false, false, 0, false], "nor after the list");
  assert.deepStrictEqual([...ls.m], kept);
  // A question in it, while nobody looks at it: what it draws for that is not stored either.
  other.run("toggleHalf(focusedCell, 'shell')");
  other.flush();
  other.p.doc.hidden = true;
  other.poll([Object.assign({}, A2, ASKS), ...after.slice(1)]);
  other.run("cells[0].activeTab._kept = true; keptAsk()");
  assert.deepStrictEqual([other.now().half, plain(armed())], ["", [false, false, 0, false]]);
});

test("a page that is not in use stores nothing for a question it draws: not its panes, not its files", () => {
  const before = [A, B, C, row("d"), AS1, AS2], after = (a) => [Object.assign({}, A2, a), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  const armed = (w) => plain(w.run("[unsaved, saveTimer !== null, shellDocksDirty.size, dockUnsaved, dockSaveTimer !== null]"));
  const quiet = [false, false, 0, false, false];
  for (const how of ["behind", "in another window", "scrolled"]) {
    const ls = storage(), other = three(ls);
    other.open("a");
    other.files.open = true;
    other.files.show("/work/old.go");
    other.toggle("shell"); // Files goes out of the way
    other.flush();
    const w = boot(ls, before); // the one in use
    w.run("maxEnd(true)");
    w.files.open = true;
    w.files.show("/work/new.go");
    w.flush();
    if (how === "behind") other.p.doc.hidden = true; else other.p.doc.hasFocus = () => false;
    if (how === "scrolled") other.run("dockUnsaved = true; markLayoutUnsaved()"); // written when the page goes, by no timer before that
    for (const x of [w, other]) x.poll(after());
    w.flush();
    const kept = [...ls.m];
    other.poll(after(ASKS));
    other.run("keptAsk()");
    assert.deepStrictEqual([other.now().half, other.files.open], [",,", true], how + ": the question is on its screen, Files is back");
    assert.deepStrictEqual(armed(other), how === "scrolled" ? [true, false, 0, true, false] : quiet, how);
    other.files.flush();
    assert.deepStrictEqual([...ls.m], kept, how);
  }
});

test("a change stored under the old number, after another page has moved it, is not lost", () => {
  const before = [A, B, C, row("d"), AS1, AS2], after = [A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  for (const between of [0, 2]) {
    const ls = storage(), w = three(ls);
    w.open("a");
    w.flush();
    const other = boot(ls, before);
    other.poll(after); // it hears of the new number first
    w.run("cells[1]").setDockRatio(0.3);
    w.flush();
    for (let i = 0; i < between; i++) w.poll(before); // asked for before the restart
    w.poll(after);
    w.flush();
    assert.match(boot(ls, after).now().docks[1], /right 0.3/, String(between));
  }
});

test("what this page had not stored yet is stored under the new number", () => {
  const ls = storage(), after = [A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  const w = three(ls);
  w.open("a");
  w.cell().setDockRatio(0.4);
  w.files.open = true;
  w.files.show("/work/a.go");
  assert.strictEqual(w.run("unsaved"), true);
  w.poll(after);
  assert.deepStrictEqual(plain(w.run("[unsaved, dockUnsaved, [...shellDocksDirty].sort()]")), [true, true, ["a", "a2"]]); // by a timer, or when the page goes
  w.flush();
  const x = boot(ls, after);
  assert.deepStrictEqual(x.now(), w.now());
  assert.match(x.now().docks[1], /right 0.4/);
  assert.match(ls.getItem("agent-box:dockTabs"), /"a2":.*a\.go/);
  for (const k of ["agent-box:layout", "agent-box:shellDocks", "agent-box:dockTabs"]) assert.doesNotMatch(ls.getItem(k), /"a"/, k);
});

test("a pane with tabs behind the front one keeps their order, and the one in front", () => {
  const w = boot(storage(), [A, B, C], { cap: 1 });
  for (const id of ["a", "b", "c", "b"]) w.open(id);
  assert.deepStrictEqual(w.now().panes, ["a b* c"]);
  w.poll([again(A, "a9"), B, again(C, "c9")]);
  assert.deepStrictEqual(w.now().panes, ["a9 b* c9"]);
  w.poll([again(A, "a9"), B2, again(C, "c9")]);
  assert.deepStrictEqual(w.now().panes, ["a9 b2* c9"]);
});

test("a docked shell that was started again stays in its dock: its place, in front, hidden or closed", () => {
  const w = three();
  w.open("a");
  const tab = w.tab("as2");
  w.poll([A, B, C, row("d"), AS1, again(AS2, "as9")]);
  assert.deepStrictEqual([w.now().docks[1], w.now().shown[1], w.tab("as9") === tab], ["as1 as9 as9 right 0.6", "as9", true]);
  // The parent and its shell at once.
  w.poll([A2, B, C, row("d"), of(AS1, "a2"), of(again(AS2, "as10", { created: "2026-12-30T11:00:00Z" }), "a2")]);
  assert.deepStrictEqual([w.now().panes[1], w.now().docks[1], w.tab("as10") === tab], ["a2*", "as1 as10 as10 right 0.6", true]);
  // Hidden stays hidden, and a shell the person closed is not docked again by its new number.
  const x = three();
  x.open("a");
  x.run("focusedCell.removeShell('as1', true); focusedCell.hideDock()");
  const was = x.now();
  assert.match(was.docks[1], /hidden/);
  x.poll([A2, B, C, row("d"), of(again(AS1, "as9"), "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual(x.now().docks[1], was.docks[1]);
  x.run("dockAllLinkedShells(lastSessions)");
  assert.ok(!x.now().docks[1].includes("as9"), "closed by the person before the restart: " + x.now().docks[1]);
});

test("a half that fills the pane still does, unless the agent it covers waits for an answer", () => {
  for (const half of ["agent", "shell"]) for (const waits of [false, true]) {
    const w = three();
    w.open("a");
    w.toggle(half);
    assert.strictEqual(w.now().half, "," + half + ",");
    w.poll([again(A, "a2", waits ? { activity: "waiting", need: "resume", attention: "block" } : {}), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
    const covered = half === "shell" && waits;
    assert.deepStrictEqual([w.now().half, w.now().shown[1]], [covered ? ",," : "," + half + ",", half === "agent" ? "" : "as2"], half + " " + waits);
    assert.strictEqual(w.tab("a2").el.isConnected, half === "agent" || covered);
  }
});

test("Activity over the terminal stays, unless the session waits for an answer", () => {
  for (const waits of [false, true]) {
    const w = three();
    w.run('openPaneView("a", "activity")');
    const list = (over) => [again(A, "a2", over), B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
    const n = w.p.st.focused.length;
    w.poll(list({}));
    assert.strictEqual(w.run("cells[1].view"), "activity");
    w.poll(list(waits ? { activity: "waiting", need: "resume", attention: "block" } : { activity: "idle" }));
    w.run("keptAsk()");
    assert.deepStrictEqual([w.run("cells[1].view"), w.p.st.focused.length], [waits ? "terminal" : "activity", n], "and nobody's keyboard moves");
    // Opened by the person after that question: a later one leaves it.
    w.run('cells[1].view = "activity"');
    w.poll(list({}));
    w.poll(list({ activity: "waiting", need: "ask", attention: "block" }));
    w.run("keptAsk()");
    assert.strictEqual(w.run("cells[1].view"), waits ? "activity" : "terminal", waits ? "" : "its first question");
  }
});

test("nobody's keyboard moves with a poll: not from a file, not from the pane the person is in, and not into one they are not in", () => {
  const w = three();
  w.open("a");
  w.tab("a").el.focus();
  const n = w.p.st.focused.length, at = w.p.doc.activeElement;
  w.poll([A2, B2, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual([w.p.st.focused.length - n, w.p.doc.activeElement === at, w.now().keys], [0, true, "a2"]);
});

test("the files go along: an edit that is not saved, a file read in the box and All changes are there under the new number", () => {
  const w = three();
  w.open("a");
  w.files.open = true;
  w.files.show("/work/a.go");
  w.files.type("/work/a.go");
  w.run('dockOpenFile("a", "/tmp/log", { box: "a" })');
  const edited = w.files.viewers.find((v) => v.path === "/work/a.go"), boxed = w.files.viewers.find((v) => v.path === "/tmp/log");
  assert.ok(edited && boxed);
  const tabs = () => plain(w.run("(dockStates.get(drawerState.sessionId) || { tabs: [] }).tabs.map((t) => [t.key, t.box])"));
  assert.deepStrictEqual(tabs(), [["v:/work/a.go", null], ["b:a:/tmp/log", "a"]]);
  w.poll([A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual([w.files.sid(), w.files.open, w.files.asks.length], ["a2", true, 0]);
  assert.deepStrictEqual(tabs(), [["v:/work/a.go", null], ["b:a2:/tmp/log", "a2"]]);
  assert.deepStrictEqual([w.files.dirty(), edited.disposed, boxed.disposed], [["/work/a.go"], false, true], "the box's file is read again: the old box is gone");
  assert.strictEqual(w.files.viewers.at(-1).box, "a2");
});

test("a number that is another session's now: the old terminal goes, and nothing of it is the new one's", () => {
  const w = three();
  w.open("a");
  const was = w.tab("a");
  const other = row("a", { seat: "a@2", created: "2026-12-30T12:00:00Z" });
  w.poll([other, B, C, row("d")]);
  assert.strictEqual(was.disposed, true);
  assert.strictEqual(w.tab("a"), null);
  assert.strictEqual(w.run('shellDockOf("a")') || null, null);
  assert.deepStrictEqual(w.now().panes, ["b*", "d*"]);
});

test("a page that shows the new session already: the old tab closes, and there is one", () => {
  const w = three();
  w.p.ctx.lastSessions = plain([A, B, C, row("d"), AS1, AS2, A2]); // named, and opened, before the seat was read
  w.open("a2");
  const was = w.tab("a");
  w.poll([A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual([was.disposed, w.now().panes.join(" ").split("a2").length - 1, w.tab("a")], [true, 1, null]);
});

// --- Restart, pressed on this page (app.js restartSessionRun) -------------------------------------------------------

function restarts(w) {
  w.run("var ACTION_SLOW_TIMEOUT_MS = 1, endedByMe = new Map(), restartedByMe = new Set(), keysSeq = 0;"
    + "endedMark = () => {}; restartNotice = () => ''; escOwnedBy = (el) => !!el && el !== document.body && !el.isButton;");
  for (const n of ["keysHeld", "restartSessionRun"]) w.run(fnSource("app.js", n));
  let answer = null;
  w.p.ctx.postSessionAction = () => new Promise((r) => { answer = (ns) => r({ ok: true, json: async () => plain(ns) }); });
  return async (was, ns, list, listFirst) => {
    w.p.ctx.refreshSessions = async () => { w.poll(list); w.files.flush(); await tick(); }; // a request: what waited for a timer has run
    w.p.ctx.__s = plain(was);
    const done = w.run("restartSessionRun(__s)");
    await tick();
    if (listFirst) w.poll(list);
    answer(ns);
    await done;
  };
}

test("Restart: one terminal, in its place, with the keyboard, whether the answer or a list is here first", async () => {
  for (const listFirst of [false, true]) {
    const w = three();
    w.open("a");
    const was = w.now(), tab = w.tab("a");
    await restarts(w)(A, A2, [A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")], listFirst);
    assert.deepStrictEqual(w.now(), renamed(was, { a: "a2" }), listFirst ? "list first" : "answer first");
    assert.deepStrictEqual([w.tab("a2") === tab, plain(tab.went)], [true, ["take a2", "on"]]);
    assert.strictEqual(w.p.st.focused.at(-1), "a2");
  }
});

test("Restart of the agent gives it the keyboard, also when the shell beside it had it", async () => {
  const w = three();
  w.open("a");
  w.cell().activateShell("as2");
  assert.strictEqual(w.now().keys, "as2");
  await restarts(w)(A, A2, [A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual([w.now().keys, w.p.st.focused.at(-1)], ["a2", "a2"]);
});

test("Restart leaves what is on the pane: a half that fills it, and Activity", async () => {
  const list = [A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  for (const listFirst of [false, true]) {
    for (const half of ["agent", "shell"]) {
      const w = three();
      w.open("a");
      w.toggle(half);
      const was = w.now();
      await restarts(w)(A, A2, list, listFirst);
      assert.deepStrictEqual(w.now(), renamed(was, { a: "a2" }), half);
      assert.strictEqual(w.p.st.focused.at(-1), half === "agent" ? "a2" : "as2");
    }
    const w = three();
    w.open("a");
    w.run('openPaneView("a", "activity")');
    await restarts(w)(A, A2, list, listFirst);
    assert.strictEqual(w.run("cells[1].view"), "activity");
    // It waits for an answer: its terminal is what to see.
    const x = three();
    x.open("a");
    x.toggle("shell");
    await restarts(x)(A, A2, [Object.assign({}, A2, ASKS), ...list.slice(1)], listFirst);
    assert.deepStrictEqual([x.now().half, x.p.st.focused.at(-1)], [",,", "a2"]);
  }
  // Behind another pane that fills the screen: it is opened, as from its row.
  const y = three();
  y.open("b");
  y.run("toggleMax(focusedCell)");
  await restarts(y)(A, A2, list);
  assert.deepStrictEqual([y.now().max, y.now().keys], [null, "a2"]);
});

// What Restart does with Files is what a press on the session's row does.
const listD = (a, d) => [a, B, C, Object.assign(row("d"), d), of(AS1, a.id), of(AS2, a.id)];
const filesAfter = async (make, how) => {
  const w = three();
  make(w);
  if (how === "restart") await restarts(w)(A, A2, listD(A2));
  else { w.poll(listD(A2)); w.open("a2"); }
  w.files.flush();
  const at = w.p.doc.activeElement, v = w.files.viewers.find((x) => x.el === at);
  return [w.files.open, w.files.mode(), w.files.sid(), w.run("!!drawerHeld"), w.files.asks.length, v ? v.path : at === w.tab("a2").el ? "a2" : "", w.p.st.focused.at(-1)];
};

test("Restart under Files in Full mode gives the keyboard to nothing that is covered", async () => {
  const full = (w) => { w.open("a"); w.files.open = true; w.files.show("/work/a.go"); w.files.full(true); };
  const forced = (w) => { w.files.width = 700; w.open("a"); w.files.open = true; w.files.show("/work/a.go"); w.run("positionDrawer()"); };
  for (const make of [full, forced]) {
    const row = await filesAfter(make, "row");
    assert.strictEqual(row[5], "/work/a.go", "the file has it");
    assert.deepStrictEqual(await filesAfter(make, "restart"), row, make.name);
  }
  // What is under Files stays: Activity, or a half that filled the pane.
  for (const under of ["activity", "agent", "shell"]) {
    const x = three();
    x.open("a");
    if (under !== "activity") x.toggle(under);
    x.files.open = true;
    x.files.show("/work/a.go");
    if (under === "activity") x.run('openPaneView("a", "activity")');
    x.files.full(true);
    const was = [x.run("cells[1].view"), x.now().half];
    await restarts(x)(A, A2, listD(A2));
    x.files.flush();
    assert.deepStrictEqual([x.run("cells[1].view"), x.now().half, x.files.mode()], [...was, "full"], under);
    assert.notStrictEqual(x.p.doc.activeElement, x.tab("a2").el, under + ": nobody types at a covered terminal");
  }
  // A shell in a pane of its own, asked for by name: Files does not stay over it.
  const w = three();
  w.run('openTerminal("as2", "as2", { newPane: true })');
  w.files.open = true;
  w.files.show("/work/s.go");
  w.files.full(true);
  const n = again(AS2, "as9");
  await restarts(w)(AS2, n, [A, B, C, row("d"), AS1, n]);
  assert.deepStrictEqual([w.files.mode(), w.now().keys, w.p.st.focused.at(-1)], ["", "as9", "as9"]);
});

test("Restart brings back Files that went out of the way with edits of that session", async () => {
  const held = (w) => {
    w.files.width = 700;
    w.open("a");
    w.files.open = true;
    w.files.show("/work/a.go");
    w.files.type("/work/a.go");
    w.run("positionDrawer()");
    w.poll(listD(A, ASKS));
    w.open("d");
    assert.deepStrictEqual([w.files.open, w.run("!!drawerHeld")], [false, true]);
    w.poll(listD(A));
  };
  const row = await filesAfter(held, "row");
  assert.deepStrictEqual([row[0], row[4]], [true, 0]);
  assert.deepStrictEqual(await filesAfter(held, "restart"), row);
});

test("Restart of a docked shell keeps it docked, in front and with the keyboard", async () => {
  const w = three();
  w.open("a");
  w.cell().activateShell("as2");
  const was = w.now();
  await restarts(w)(AS2, again(AS2, "as9"), [A, B, C, row("d"), AS1, again(AS2, "as9")]);
  assert.deepStrictEqual(w.now(), renamed(was, { as2: "as9" }));
  assert.strictEqual(w.p.st.focused.at(-1), "as9");
});

test("Restart pressed on a terminal another page had taken over connects here; a poll does not", async () => {
  const w = three();
  w.tab("a").parked = true;
  w.poll([A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual(plain(w.tab("a2").went), ["take a2", "on"], "goOn leaves it parked (sessionterm.test.js)");
  const x = three();
  x.tab("a").parked = true;
  await restarts(x)(A, A2, [A2, B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")]);
  assert.deepStrictEqual(plain(x.tab("a2").went), ["take a2", "on", "retry"]);
});

// The other page: it had a and its shells open, hears of the new numbers first and is on all three when this page's list comes.
const S1 = again(AS1, "as7", { parent_id: "a2", attached: true }), S2 = again(AS2, "as8", { parent_id: "a2", attached: true });
const THERE = [Object.assign({}, A2, { attached: true }), B, C, row("d"), S1, S2];

test("another page is on the new sessions first: a poll leaves them there", () => {
  const w = three();
  w.poll(THERE);
  assert.deepStrictEqual(["a2", "as7", "as8"].map((id) => plain(w.tab(id).went)), [["take a2", "gave way"], ["take as7", "gave way"], ["take as8", "gave way"]]);
});

test("Restart was pressed here: the agent and the shells that came back with it are this page's, whoever was faster", async () => {
  for (const listFirst of [false, true]) {
    const w = three();
    await restarts(w)(A, A2, THERE, listFirst);
    const went = ["a2", "as7", "as8"].map((id) => plain(w.tab(id).went));
    assert.deepStrictEqual(went, [listFirst ? ["take a2", "gave way", "retry"] : ["take a2", "on"], ["take as7", "gave way", "retry"], ["take as8", "gave way", "retry"]]);
    assert.ok(["a2", "as7", "as8"].every((id) => !w.tab(id).parked));
  }
});

test("Restart was pressed here: a shell that another page had before stays there, and so does what else it is on", async () => {
  const w = three();
  w.tab("as1").parked = true;
  await restarts(w)(A, A2, [THERE[0], Object.assign({}, B2, { attached: true }), C, row("d"), S1, of(AS2, "a2")]);
  assert.deepStrictEqual(["as7", "b2", "as2"].map((id) => [plain(w.tab(id).went), !!w.tab(id).parked]), [[["take as7", "on"], true], [["take b2", "gave way"], true], [[], false]]);
});

test("Restart was pressed here: shells that kept running on the other page stay there, and so does a session it has started again since", async () => {
  const w = three();
  w.poll(THERE); // the other page started a again; the person works there
  const A3 = again(A2, "a3"), kept = (s) => Object.assign({}, s, { parent_id: "a3" });
  await restarts(w)(A2, A3, [A3, B, C, row("d"), kept(S1), kept(S2)]);
  assert.deepStrictEqual(["a3", "as7", "as8"].map((id) => plain(w.tab(id).went).at(-1)), ["retry", "gave way", "gave way"]);
  const x = three();
  await restarts(x)(A, A2, [again(A2, "a3", { attached: true }), B, C, row("d"), of(AS1, "a3"), of(AS2, "a3")]);
  assert.deepStrictEqual(plain(x.tab("a3").went), ["take a2", "on", "take a3", "gave way"]);
});

test("Resume was pressed here: its terminal is this page's, whoever was faster", async () => {
  const list = [THERE[0], B, C, row("d"), of(AS1, "a2"), of(AS2, "a2")];
  for (const listFirst of [false, true]) {
    const w = three();
    w.run("var profiles = []; closePage = () => true; markHostNotHomeSeen = () => {}; cloneLevel = () => ''; toastDropsSuffix = () => ''; shortPath = (p) => p;");
    w.run(fnSource("app.js", "spawnSession"));
    w.p.ctx.api = async () => { if (listFirst) w.poll(list); return plain(A2); };
    w.p.ctx.refreshSessions = async () => { w.poll(list); };
    await w.run("spawnSession({ place: '/w', id: 'x' }, { resume: true, toast: false })");
    assert.deepStrictEqual(plain(w.tab("a2").went), ["take a2", "gave way", "retry"], listFirst ? "list first" : "answer first");
  }
});

test("Reopen all was pressed here: the sessions that were stopped then are this page's, and no other one", () => {
  const w = three();
  w.p.ctx.stoppedAskedHere = (s) => [A.seat, AS1.seat].includes(s.seat);
  w.poll([THERE[0], Object.assign({}, B2, { attached: true }), C, row("d"), S1, S2]);
  assert.deepStrictEqual(["a2", "as7", "as8", "b2"].map((id) => plain(w.tab(id).went)[1]), ["on", "on", "gave way", "gave way"]);
});

test("Restart from a row, with no terminal open, opens the new session", async () => {
  const w = boot(storage(), [A, B]);
  w.open("b");
  await restarts(w)(A, A2, [A2, B]);
  assert.deepStrictEqual(w.now().panes, ["b*", "a2*"]);
});

test("the phone: the session on screen goes on there", () => {
  const w = boot(storage(), [A, B, AS1], { cap: 1, phone: true });
  w.open("b");
  w.open("a");
  const tab = w.tab("a"), pic = w.run('new ViewerTab("/tmp/shot.png")'); // a file inside the box (viewer-tab.js)
  Object.assign(pic, { box: "a", id: "view:box:a:/tmp/shot.png" });
  w.cell().tabs.push(pic);
  w.poll([A2, B2, of(AS1, "a2")]);
  assert.deepStrictEqual([w.tab("a2") === tab, w.now().keys, w.now().panes], [true, "a2", ["b2 a2* /tmp/shot.png"]]);
  assert.deepStrictEqual([pic.box, pic.id], ["a2", "view:box:a2:/tmp/shot.png"], "read from the new session's box");
});
